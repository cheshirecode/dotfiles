package serve

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/pending"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/servicehb"
	"github.com/cheshirecode/fleet/internal/startqueue"
	"github.com/cheshirecode/fleet/internal/station"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

// ErrStationNotFound indicates the station daemon responded 404 for an optional
// endpoint (such as GET /quota before ADR-0028 wires it into station).
var ErrStationNotFound = errors.New("station: endpoint not found")

// StationSource abstracts station daemon queries for testability.
type StationSource interface {
	Health(ctx context.Context) (station.HealthResponse, error)
	Peers(ctx context.Context, opts station.PeersOptions) ([]station.Peer, error)
	Budgets(ctx context.Context) ([]station.BudgetSnapshot, error)
	Quota(ctx context.Context) (quota.QuotaSnapshot, error)
}

// TerminalLister abstracts `hc ls` fallback when station is unavailable.
type TerminalLister interface {
	List(ctx context.Context) ([]hc.Terminal, error)
}

type unixStationSource struct {
	socketPath string
	client     *station.Client
	httpClient *http.Client
}

// NewUnixStationSource constructs a StationSource talking over station.sock.
func NewUnixStationSource(socketPath string) StationSource {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &unixStationSource{
		socketPath: socketPath,
		client:     station.NewClient(socketPath),
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   5 * time.Second,
		},
	}
}

func (u *unixStationSource) Health(ctx context.Context) (station.HealthResponse, error) {
	return u.client.Health(ctx)
}

func (u *unixStationSource) Peers(ctx context.Context, opts station.PeersOptions) ([]station.Peer, error) {
	return u.client.Peers(ctx, opts)
}

func (u *unixStationSource) Budgets(ctx context.Context) ([]station.BudgetSnapshot, error) {
	return u.client.Budgets(ctx)
}

func (u *unixStationSource) Quota(ctx context.Context) (quota.QuotaSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://station/quota", nil)
	if err != nil {
		return quota.QuotaSnapshot{}, fmt.Errorf("station quota request: %w", err)
	}
	resp, err := u.httpClient.Do(req)
	if err != nil {
		if isStationUnavailable(err) {
			return quota.QuotaSnapshot{}, fmt.Errorf("station quota %s: %w", u.socketPath, station.ErrUnavailable)
		}
		return quota.QuotaSnapshot{}, fmt.Errorf("station quota: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return quota.QuotaSnapshot{}, ErrStationNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return quota.QuotaSnapshot{}, fmt.Errorf("station quota: http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var snap quota.QuotaSnapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&snap); err != nil {
		return quota.QuotaSnapshot{}, fmt.Errorf("station quota decode: %w", err)
	}
	return snap, nil
}

func isStationUnavailable(err error) bool {
	if errors.Is(err, station.ErrUnavailable) ||
		errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return opErr.Op == "dial"
	}
	return false
}

// CollectorOptions configures SnapshotCollector.
type CollectorOptions struct {
	StateDir     string
	SocketPath   string
	BuildID      string
	SessionToken string
	Station      StationSource
	HC           TerminalLister
	Getenv       func(string) string
	QuotaRunner  quota.Runner
	Now          func() time.Time
}

// SnapshotCollector builds read-only DashboardSnapshots with strict zero-mutation
// file reads and station-first quota probing (Council D2 & D3).
type SnapshotCollector struct {
	stateDir     string
	socketPath   string
	buildID      string
	sessionToken string
	station      StationSource
	hc           TerminalLister
	getenv       func(string) string
	quotaRunner  quota.Runner
	now          func() time.Time

	quotaMu       sync.RWMutex
	quotaView     QuotaView
	quotaHasValue bool

	eventMu   sync.RWMutex
	eventView EventSourceView
}

// NewSnapshotCollector constructs a SnapshotCollector.
func NewSnapshotCollector(opts CollectorOptions) *SnapshotCollector {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	st := opts.Station
	if st == nil && strings.TrimSpace(opts.SocketPath) != "" {
		st = NewUnixStationSource(opts.SocketPath)
	}
	return &SnapshotCollector{
		stateDir:     opts.StateDir,
		socketPath:   opts.SocketPath,
		buildID:      opts.BuildID,
		sessionToken: opts.SessionToken,
		station:      st,
		hc:           opts.HC,
		getenv:       getenv,
		quotaRunner:  opts.QuotaRunner,
		now:          nowFn,
		quotaView: QuotaView{
			State:             StateUnknown,
			Source:            "unprobed",
			FailoverThreshold: quota.FailoverThreshold,
			HandbackThreshold: quota.HandbackThreshold,
			Buckets:           []quota.Bucket{},
		},
		eventView: EventSourceView{
			State: StateUnknown,
			Mode:  "init",
		},
	}
}

// SetEventSource updates the event stream status reported in snapshots.
func (c *SnapshotCollector) SetEventSource(view EventSourceView) {
	c.eventMu.Lock()
	c.eventView = view
	c.eventMu.Unlock()
}

// EventSourceState returns the current event source state string.
func (c *SnapshotCollector) EventSourceState() string {
	c.eventMu.RLock()
	defer c.eventMu.RUnlock()
	return c.eventView.State
}

// PollQuota probes account quota using Council D3 station-first order:
// try station GET /quota first; fall back to local quota.ProbeGeminiQuota
// ONLY when station is unavailable (ErrUnavailable) or lacks /quota (404).
// Returns true if the cached QuotaView changed.
func (c *SnapshotCollector) PollQuota(ctx context.Context) bool {
	var qSnap quota.QuotaSnapshot
	useLocal := false

	if c.station != nil {
		sSnap, err := c.station.Quota(ctx)
		if err == nil {
			qSnap = sSnap
		} else if errors.Is(err, station.ErrUnavailable) || errors.Is(err, ErrStationNotFound) {
			useLocal = true
		} else {
			qSnap = quota.QuotaSnapshot{
				When:   c.now().UTC(),
				Source: "station-quota",
				State:  quota.StateBroken,
				Detail: err.Error(),
			}
		}
	} else {
		useLocal = true
	}

	if useLocal {
		qSnap = quota.ProbeGeminiQuota(ctx, c.getenv, c.quotaRunner)
	}

	buckets := qSnap.GeminiBuckets
	if buckets == nil {
		buckets = []quota.Bucket{}
	}
	var checkedAt *time.Time
	if !qSnap.When.IsZero() {
		t := qSnap.When.UTC()
		checkedAt = &t
	}
	next := QuotaView{
		State:             defaultState(qSnap.State),
		Source:            qSnap.Source,
		CheckedAt:         checkedAt,
		GeminiMinFraction: qSnap.GeminiMinFraction,
		FailoverThreshold: quota.FailoverThreshold,
		HandbackThreshold: quota.HandbackThreshold,
		Buckets:           buckets,
		Detail:            qSnap.Detail,
	}

	c.quotaMu.Lock()
	prev := c.quotaView
	had := c.quotaHasValue
	c.quotaView = next
	c.quotaHasValue = true
	c.quotaMu.Unlock()

	return !had || !quotaViewEqual(prev, next)
}

func quotaViewEqual(a, b QuotaView) bool {
	if a.State != b.State || a.Source != b.Source || a.Detail != b.Detail ||
		a.GeminiMinFraction != b.GeminiMinFraction || len(a.Buckets) != len(b.Buckets) {
		return false
	}
	for i := range a.Buckets {
		if a.Buckets[i] != b.Buckets[i] {
			return false
		}
	}
	return true
}

func (c *SnapshotCollector) currentQuota() QuotaView {
	c.quotaMu.RLock()
	defer c.quotaMu.RUnlock()
	out := c.quotaView
	if out.Buckets == nil {
		out.Buckets = []quota.Bucket{}
	}
	return out
}

func (c *SnapshotCollector) currentEventSource() EventSourceView {
	c.eventMu.RLock()
	defer c.eventMu.RUnlock()
	return c.eventView
}

// Collect gathers a complete, redacted, zero-mutation DashboardSnapshot.
func (c *SnapshotCollector) Collect(ctx context.Context) (*DashboardSnapshot, error) {
	now := c.now().UTC()
	snap := &DashboardSnapshot{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now,
		BuildID:       c.buildID,
		EventSource:   c.currentEventSource(),
		Quota:         c.currentQuota(),
		Sessions:      []SessionView{},
	}

	// 1. Read zero-mutation keeper files (storm.json, stops.json, mail/*.jsonl).
	stormStopped, stormState, stormDetail := readStormReadOnly(c.stateDir)
	stops, stopsState, stopsDetail := readStopsReadOnly(c.stateDir)
	mailCounts := readMailSummaryReadOnly(c.stateDir)

	stormSet := make(map[string]bool, len(stormStopped))
	for _, lin := range stormStopped {
		stormSet[lin] = true
	}
	stopsByLineage := make(map[string][]station.StopRecord)
	for _, rec := range stops {
		stopsByLineage[rec.Lineage] = append(stopsByLineage[rec.Lineage], rec)
	}

	snap.KeeperSummary = KeeperSummaryView{
		StormState:           stormState,
		StormStoppedLineages: stormStopped,
		StopsState:           stopsState,
		ActiveStops:          stops,
		Detail:               joinNonEmpty(stormDetail, stopsDetail),
	}

	// 2. Query station (primary) or fall back to direct hc + respawn/state.json.
	stationView, peers, budgets := c.collectStationAndPeers(ctx)
	snap.Station = stationView

	budgetByAddr := make(map[string]station.BudgetSnapshot, len(budgets))
	budgetByLineage := make(map[string]station.BudgetSnapshot, len(budgets))
	for _, b := range budgets {
		if b.Address != "" {
			budgetByAddr[b.Address] = b
		}
		if b.Lineage != "" {
			budgetByLineage[b.Lineage] = b
		}
	}

	var diskRespawn map[string]station.RespawnState
	if stationView.State != StateOK {
		diskRespawn = readRespawnStateReadOnly(c.stateDir)
	}

	sessions := make([]SessionView, 0, len(peers))
	for _, p := range peers {
		sv := SessionView{
			RowID:         p.Address,
			Address:       p.Address,
			Name:          p.Name,
			Lineage:       p.Lineage,
			Parent:        p.Parent,
			ParentLineage: p.ParentLineage,
			Gen:           p.Gen,
			Lane:          p.Lane,
			Harness:       p.Harness,
			Scope:         p.Scope,
			Space:         p.Space,
			Lifecycle:     p.Lifecycle,
			DieWithParent: p.DieWithParent,
			State:         p.State,
			Status:        p.Status,
			PID:           p.PID,
			Keeper: KeeperView{
				StopReasons: []string{},
			},
		}

		// Attach telemetry & keeper respawn state from station budget or disk fallback.
		if b, ok := budgetByAddr[p.Address]; ok {
			sv.Telemetry = b.Telemetry
			applyBudgetKeeper(&sv.Keeper, b)
		} else if p.Lineage != "" {
			if b, ok := budgetByLineage[p.Lineage]; ok {
				sv.Telemetry = b.Telemetry
				applyBudgetKeeper(&sv.Keeper, b)
			}
		}
		if stationView.State != StateOK && len(diskRespawn) > 0 {
			for _, key := range []string{p.Lineage, p.Address, p.Name} {
				if key == "" {
					continue
				}
				if rs, ok := diskRespawn[key]; ok {
					applyRespawnState(&sv.Keeper, rs)
					break
				}
			}
		}

		// Attach storm & hold stops.
		linKey := p.Lineage
		if linKey == "" {
			linKey = p.Name
		}
		if stormSet[linKey] {
			sv.Keeper.StormStopped = true
		}
		if recs := stopsByLineage[linKey]; len(recs) > 0 {
			reasons := make([]string, 0, len(recs))
			details := make([]string, 0, len(recs))
			for _, rec := range recs {
				reasons = append(reasons, rec.Reason)
				if strings.TrimSpace(rec.Detail) != "" {
					details = append(details, rec.Detail)
				}
			}
			sv.Keeper.StopReasons = reasons
			sv.Keeper.HoldDetail = strings.Join(details, "; ")
		}

		// Attach cycle history (read-only os.ReadFile).
		if linKey != "" && strings.TrimSpace(c.stateDir) != "" {
			if hist, err := lineage.ReadHistory(c.stateDir, linKey); err == nil && len(hist) > 0 {
				sv.Keeper.CycleCount = len(hist)
				last := hist[len(hist)-1]
				if ts, err := time.Parse(time.RFC3339, last.Timestamp); err == nil {
					t := ts.UTC()
					sv.Keeper.LastCycledAt = &t
				}
			}
		}

		// Attach mail unread/open_asks summary.
		if linKey != "" {
			if mc, ok := mailCounts[linKey]; ok {
				sv.Mail = mc
			}
		}

		sessions = append(sessions, sv)
	}

	snap.Sessions = orderSessionsTree(sessions)

	// 3. Read zero-mutation kanban board, pending summary, and station heartbeat.
	snap.Board = readBoardReadOnly(c.stateDir)
	snap.Pending = readPendingReadOnly(c.stateDir)
	snap.StationHeartbeat = readStationHeartbeatReadOnly(c.stateDir, now)

	// 4. Scrub secrets before hashing/emitting.
	RedactSnapshot(snap, c.sessionToken)

	hash, err := snap.CanonicalHash()
	if err != nil {
		return nil, fmt.Errorf("serve: hash snapshot: %w", err)
	}
	snap.Hash = hash
	return snap, nil
}

func (c *SnapshotCollector) collectStationAndPeers(ctx context.Context) (StationView, []station.Peer, []station.BudgetSnapshot) {
	sv := StationView{
		State:  StateAbsent,
		Socket: c.socketPath,
	}

	if c.station != nil {
		health, err := c.station.Health(ctx)
		if err == nil && health.OK {
			sv.State = StateOK
			sv.PID = health.PID
			if health.Socket != "" {
				sv.Socket = health.Socket
			}
			sv.Peers = health.Peers
			sv.BuildID = health.BuildID
			sv.BuildMismatch = c.buildID != "" && health.BuildID != "" && c.buildID != health.BuildID

			peers, perr := c.station.Peers(ctx, station.PeersOptions{All: true})
			budgets, berr := c.station.Budgets(ctx)
			if perr != nil || berr != nil {
				sv.Detail = joinNonEmpty(errStr(perr), errStr(berr))
			}
			if peers != nil {
				return sv, peers, budgets
			}
		} else if err != nil && !errors.Is(err, station.ErrUnavailable) {
			sv.State = StateBroken
			sv.Detail = err.Error()
		} else if err == nil && !health.OK {
			sv.State = StateBroken
			sv.Detail = "station health returned ok=false"
		}
	}

	// Fallback to direct hc ls when station is absent or failed.
	if c.hc == nil {
		return sv, nil, nil
	}
	terms, err := c.hc.List(ctx)
	if err != nil {
		sv.Detail = joinNonEmpty(sv.Detail, "hc fallback: "+err.Error())
		return sv, nil, nil
	}
	peers := make([]station.Peer, 0, len(terms))
	for _, t := range terms {
		if !isFleetTerminal(t) {
			continue
		}
		// Security: Foreground.Argv is intentionally never copied or serialized.
		peers = append(peers, terminalToPeer(t))
	}
	return sv, peers, nil
}

func isFleetTerminal(t hc.Terminal) bool {
	if strings.HasPrefix(t.Name, "fl") {
		return true
	}
	for k := range t.Labels {
		if strings.HasPrefix(k, "fleet.") {
			return true
		}
	}
	return false
}

func terminalToPeer(t hc.Terminal) station.Peer {
	labels := t.Labels
	lin := strings.TrimSpace(labels["fleet.lineage"])
	if lin == "" {
		lin = t.Name
	}
	status := ""
	if t.Status != nil && strings.TrimSpace(t.Status.State) != "" {
		status = strings.TrimSpace(t.Status.State)
	} else if s := strings.TrimSpace(labels["fleet.status"]); s != "" {
		status = s
	}
	dieWithParent := t.DiesWithParent()
	return station.Peer{
		Address:       t.Address,
		Name:          t.Name,
		Parent:        t.Parent,
		ParentLineage: strings.TrimSpace(labels["fleet.parent_lineage"]),
		Lineage:       lin,
		Gen:           strings.TrimSpace(labels["fleet.gen"]),
		Lane:          strings.TrimSpace(labels["fleet.lane"]),
		Harness:       telemetry.InferHarness(t),
		Scope:         strings.TrimSpace(labels["fleet.scope"]),
		Space:         strings.TrimSpace(labels["herdr.space"]),
		Lifecycle:     station.DeriveLifecycle(labels, dieWithParent),
		DieWithParent: dieWithParent,
		State:         t.State,
		Status:        status,
		PID:           t.PID,
	}
}

func applyBudgetKeeper(k *KeeperView, b station.BudgetSnapshot) {
	k.BusyUntil = b.BusyUntil
	k.BusyReason = b.BusyReason
	k.ReadyFlag = b.ReadyFlag
	k.ReadyToClose = b.ReadyToClose
	k.NextEligibleAt = b.NextEligibleAt
	k.BackoffStep = b.BackoffStep
	k.WarnedAt = b.WarnedAt
	k.CloseWarnedAt = b.CloseWarnedAt
	k.LastError = b.LastError
}

func applyRespawnState(k *KeeperView, rs station.RespawnState) {
	k.BusyUntil = rs.BusyUntil
	k.BusyReason = rs.BusyReason
	k.ReadyFlag = rs.ReadyFlag
	k.ReadyToClose = rs.ReadyToClose
	k.NextEligibleAt = rs.NextEligibleAt
	k.BackoffStep = rs.BackoffStep
	k.WarnedAt = rs.WarnedAt
	k.CloseWarnedAt = rs.CloseWarnedAt
	k.LastError = rs.LastError
}

// orderSessionsTree sorts sessions in deterministic parent/child DFS order
// matching `fleet tree` (parent_lineage primary, parent address fallback).
func orderSessionsTree(in []SessionView) []SessionView {
	if len(in) == 0 {
		return []SessionView{}
	}
	sorted := make([]SessionView, len(in))
	copy(sorted, in)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return sorted[i].Address < sorted[j].Address
	})

	byAddr := make(map[string]SessionView, len(sorted))
	byLineage := make(map[string]SessionView, len(sorted))
	for _, s := range sorted {
		if s.Address != "" {
			byAddr[s.Address] = s
		}
		if s.Lineage != "" {
			byLineage[s.Lineage] = s
		}
	}

	children := make(map[string][]SessionView)
	roots := make([]SessionView, 0, len(sorted))
	for _, s := range sorted {
		parentAddr := ""
		if s.ParentLineage != "" {
			if p, ok := byLineage[s.ParentLineage]; ok && p.Address != s.Address {
				parentAddr = p.Address
			}
		}
		if parentAddr == "" && s.Parent != "" {
			if p, ok := byAddr[s.Parent]; ok && p.Address != s.Address {
				parentAddr = p.Address
			}
		}
		if parentAddr != "" {
			s.TreeParentID = parentAddr
			children[parentAddr] = append(children[parentAddr], s)
		} else {
			roots = append(roots, s)
		}
	}

	out := make([]SessionView, 0, len(sorted))
	visited := make(map[string]bool, len(sorted))
	var walk func(s SessionView, depth int)
	walk = func(s SessionView, depth int) {
		if visited[s.Address] {
			return
		}
		visited[s.Address] = true
		s.Depth = depth
		out = append(out, s)
		for _, ch := range children[s.Address] {
			walk(ch, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	// Include any cycle remnants deterministically so no live session is dropped.
	for _, s := range sorted {
		if !visited[s.Address] {
			walk(s, 0)
		}
	}
	return out
}

// readStormReadOnly reads <stateDir>/storm.json via raw os.ReadFile with zero
// lockfiles or directory creation (Council D2).
func readStormReadOnly(stateDir string) ([]string, string, string) {
	if strings.TrimSpace(stateDir) == "" {
		return []string{}, StateUnknown, "empty state dir"
	}
	path := filepath.Join(stateDir, "storm.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, StateAbsent, ""
		}
		return []string{}, StateBroken, fmt.Sprintf("read storm.json: %v", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return []string{}, StateOK, ""
	}
	var raw map[string]struct {
		Stopped bool `json:"stopped"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return []string{}, StateBroken, fmt.Sprintf("parse storm.json: %v", err)
	}
	stopped := make([]string, 0)
	for lin, rec := range raw {
		if rec.Stopped {
			stopped = append(stopped, lin)
		}
	}
	sort.Strings(stopped)
	return stopped, StateOK, ""
}

// readStopsReadOnly reads <stateDir>/respawn/stops.json via raw os.ReadFile.
func readStopsReadOnly(stateDir string) ([]station.StopRecord, string, string) {
	if strings.TrimSpace(stateDir) == "" {
		return []station.StopRecord{}, StateUnknown, "empty state dir"
	}
	path := station.StopsPath(stateDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []station.StopRecord{}, StateAbsent, ""
		}
		return []station.StopRecord{}, StateBroken, fmt.Sprintf("read stops.json: %v", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return []station.StopRecord{}, StateOK, ""
	}
	var recs []station.StopRecord
	if err := json.Unmarshal(data, &recs); err != nil {
		return []station.StopRecord{}, StateBroken, fmt.Sprintf("parse stops.json: %v", err)
	}
	if recs == nil {
		recs = []station.StopRecord{}
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Lineage != recs[j].Lineage {
			return recs[i].Lineage < recs[j].Lineage
		}
		return recs[i].Reason < recs[j].Reason
	})
	return recs, StateOK, ""
}

// readRespawnStateReadOnly reads <stateDir>/respawn/state.json via raw os.ReadFile.
func readRespawnStateReadOnly(stateDir string) map[string]station.RespawnState {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	path := filepath.Join(stateDir, "respawn", "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var loaded map[string]station.RespawnState
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil
	}
	return loaded
}

// readMailSummaryReadOnly scans existing <stateDir>/mail/*.jsonl files via raw
// os.ReadFile without creating directories or lockfiles (Council D2).
func readMailSummaryReadOnly(stateDir string) map[string]MailSummaryView {
	out := make(map[string]MailSummaryView)
	if strings.TrimSpace(stateDir) == "" {
		return out
	}
	mailDir := filepath.Join(stateDir, "mail")
	entries, err := os.ReadDir(mailDir)
	if err != nil {
		return out
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		lin := strings.TrimSuffix(ent.Name(), ".jsonl")
		data, err := os.ReadFile(filepath.Join(mailDir, ent.Name()))
		if err != nil {
			continue
		}
		var summary MailSummaryView
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var msg mail.Message
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			if !msg.Acked {
				summary.Unread++
				if strings.EqualFold(strings.TrimSpace(msg.Kind), "ask") {
					summary.OpenAsks++
				}
			}
		}
		out[lin] = summary
	}
	return out
}

// readBoardReadOnly reads board.json strictly through board.ReadSnapshotOnly.
func readBoardReadOnly(stateDir string) BoardView {
	counts := make(map[string]int, len(board.Columns))
	for _, col := range board.Columns {
		counts[col] = 0
	}
	bv := BoardView{
		State:          StateAbsent,
		SchemaVersion:  board.SchemaVersion,
		Swimlanes:      append([]string(nil), board.Swimlanes...),
		Columns:        append([]string(nil), board.Columns...),
		CountsByColumn: counts,
		Cards:          []BoardCardView{},
	}

	snap, state, err := board.ReadSnapshotOnly(stateDir)
	bv.State = string(state)
	if err != nil {
		bv.Detail = err.Error()
		return bv
	}
	if snap == nil {
		return bv
	}

	bv.SchemaVersion = snap.SchemaVersion
	if !snap.UpdatedAt.IsZero() {
		t := snap.UpdatedAt.UTC()
		bv.UpdatedAt = &t
	}

	rawCards := make([]board.Card, 0, len(snap.Cards))
	for _, card := range snap.Cards {
		rawCards = append(rawCards, card)
		counts[card.Column]++
	}
	sortBoardCards(rawCards)

	cards := make([]BoardCardView, 0, len(rawCards))
	for _, card := range rawCards {
		deps := card.DependsOn
		if deps == nil {
			deps = []string{}
		}
		blockers := card.Blockers
		if blockers == nil {
			blockers = []string{}
		}
		cards = append(cards, BoardCardView{
			ID:            card.ID,
			Title:         card.Title,
			Swimlane:      card.Swimlane,
			Column:        card.Column,
			Priority:      card.Priority,
			Impact:        card.Impact,
			OwnerLineage:  card.OwnerLineage,
			ADRRef:        card.ADRRef,
			WorklogSlug:   card.WorklogSlug,
			DependsOn:     deps,
			DepsSatisfied: boardDepsSatisfied(card, snap.Cards),
			Blockers:      blockers,
			CreatedAt:     card.CreatedAt,
			UpdatedAt:     card.UpdatedAt,
		})
	}
	bv.Cards = cards
	return bv
}

func boardDepsSatisfied(card board.Card, all map[string]board.Card) bool {
	for _, depID := range card.DependsOn {
		dep, ok := all[depID]
		if !ok || dep.Column != board.ColumnDone {
			return false
		}
	}
	return true
}

func sortBoardCards(cards []board.Card) {
	rank := map[string]int{
		board.PriorityP0: 0,
		board.PriorityP1: 1,
		board.PriorityP2: 2,
	}
	sort.Slice(cards, func(i, j int) bool {
		ri, rj := rank[cards[i].Priority], rank[cards[j].Priority]
		if ri != rj {
			return ri < rj
		}
		if cards[i].Impact != cards[j].Impact {
			return cards[i].Impact > cards[j].Impact
		}
		if !cards[i].CreatedAt.Equal(cards[j].CreatedAt) {
			return cards[i].CreatedAt.Before(cards[j].CreatedAt)
		}
		return cards[i].ID < cards[j].ID
	})
}

const stationHeartbeatMaxAge = 2 * time.Minute

func readStationHeartbeatReadOnly(stateDir string, now time.Time) ServiceHeartbeatView {
	st := servicehb.CheckHeartbeat(stateDir, "station", stationHeartbeatMaxAge, now)
	view := ServiceHeartbeatView{
		Service: st.Service,
		State:   defaultState(string(st.State)),
	}
	if !st.UpdatedAt.IsZero() {
		t := st.UpdatedAt.UTC()
		view.UpdatedAt = &t
	}
	if st.State == servicehb.StateOK || st.State == servicehb.StateStale {
		view.AgeMs = st.Age.Milliseconds()
	}
	if st.Err != nil {
		view.Detail = st.Err.Error()
	}
	return view
}

func readPendingReadOnly(stateDir string) PendingView {
	if strings.TrimSpace(stateDir) == "" {
		s := pending.Scan(stateDir)
		return PendingView{
			State:  StateUnknown,
			Errors: s.Errors,
		}
	}
	s := pending.Scan(stateDir)
	state := StateOK
	if len(s.Errors) > 0 {
		state = StateUnknown
	} else if !hasAnyPendingStore(stateDir) {
		state = StateAbsent
	}
	return PendingView{
		State:        state,
		BoardReady:   s.BoardReady,
		QueuedStarts: s.QueuedStarts,
		QueuedMerges: s.QueuedMerges,
		Total:        s.Total,
		Reason:       s.Reason,
		Errors:       s.Errors,
	}
}

func hasAnyPendingStore(stateDir string) bool {
	paths := []string{
		filepath.Join(stateDir, board.SnapshotFilename),
		startqueue.Dir(stateDir),
		filepath.Join(stateDir, "merge-queue"),
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func defaultState(s string) string {
	if strings.TrimSpace(s) == "" {
		return StateUnknown
	}
	return s
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func joinNonEmpty(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "; ")
}
