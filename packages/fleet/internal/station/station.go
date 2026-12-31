// Package station implements the dumb Unix-socket mail & discovery daemon (ADR-0009).
package station

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/bridge"
	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/pending"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/router"
	"github.com/cheshirecode/fleet/internal/servicehb"
	"github.com/cheshirecode/fleet/internal/startqueue"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

const (
	// MaxSocketPathLen keeps station.sock safely below Linux's 107-byte sun_path limit.
	MaxSocketPathLen = 100

	// DefaultFlushInterval is how often the station retries queued mail deliveries.
	DefaultFlushInterval = 2 * time.Second

	// DefaultMaxCoalesceHold caps how long continuous mail bursts may extend
	// the coalescing window from the first pending notification so delivery
	// never starves (ADR-0029 Pillar A).
	DefaultMaxCoalesceHold = 3000 * time.Millisecond

	mailDeliveryTimeout = 20 * time.Second

	// ShutdownTimeout allows an in-flight mail delivery to finish and be
	// recorded before a replacement station reads the mailbox.
	ShutdownTimeout = mailDeliveryTimeout + 3*time.Second

	// DefaultBudgetInterval is how often the station checks peer context budgets.
	DefaultBudgetInterval = 15 * time.Second

	// DefaultDigestInterval is how often suppressed status/done mail becomes due for a digest ring.
	DefaultDigestInterval = 15 * time.Minute

	// DefaultBusyTTL is the default lease duration for POST /respawn/busy.
	DefaultBusyTTL = 10 * time.Minute

	// DefaultMailInFlightWindow is the ADR-0016 mail_in_flight hold window: a
	// ring delivered to or a new unread message appended for the lineage
	// within this window holds auto-respawn so a replacement cannot start
	// mid-delivery.
	DefaultMailInFlightWindow = 30 * time.Second

	// MaxBusyTTL is the maximum allowed lease duration for POST /respawn/busy.
	// 2026-12-30 amendment (ADR-0024; t106 cycle-2 report §6/§8): 60m -> 4h.
	// Handback fire windows observed up to 4h (busy hold set ~16:40Z, retry
	// automations expiring ~20:40Z) exceeded the 1h cap and forced repeated
	// one-shot re-arm automations mid-window — the same dead-session
	// silent-no-delivery class the lease exists to avoid. A single lease now
	// covers one handback window; 24h was rejected because it unbounds the
	// stuck-lineage deferral the maximum exists to bound.
	MaxBusyTTL = 4 * time.Hour

	// DefaultIdleCloseGrace is the default continuous-idle duration before the
	// ADR-0024 idle-close gate may send its one-shot advisory, and again before
	// the automatic close fires after the advisory (two grace periods total).
	DefaultIdleCloseGrace = 10 * time.Minute

	// DefaultRespawnIdleGrace is the default continuous-idle dwell required
	// before ADR-0010 auto-respawn fires (RESPAWN_IDLE_GRACE).
	DefaultRespawnIdleGrace = 10 * time.Second

	// DefaultWakeDebounceWindow is the minimum interval between repeated
	// parent wake-up notifications for the same terminal remaining in the same
	// blocked/error state.
	DefaultWakeDebounceWindow = 2 * time.Minute

	// DefaultQuotaInterval is how often the station probes account-level
	// Gemini quota and considers a coordinator failover/handback edge. Long
	// enough to avoid hammering `agy usage`; short enough to fail over soon
	// after Gemini exhausts and hand back soon after it refills.
	DefaultQuotaInterval = 60 * time.Second

	// DefaultQuotaCooldown is the minimum per-lineage interval between
	// quota-triggered cutovers (failover or handback) to suppress flapping
	// across repeated full threshold crossings (ADR-0028 F4).
	DefaultQuotaCooldown = 10 * time.Minute

	// idleCloseAdvisoryKind is the mail kind used for idle-close advisories.
	idleCloseAdvisoryKind = "system"

	// systemNoticeKind is the mail kind the station uses for operator notices
	// that are not idle-close advisories (e.g. the ADR-0016 storm notice).
	systemNoticeKind = "system"

	// idleCloseAdvisoryPrefix marks a message as the station's idle-close
	// advisory. Gate (b) excludes exactly these station-issued advisories from
	// the mailbox-emptiness check so the advisory cannot deadlock the gate.
	idleCloseAdvisoryPrefix = "idle close eligible:"

	socketFilename = "station.sock"
	pidFilename    = "station.pid"
	lockFilename   = "station.lock"
	dirName        = "herdr-fleet"
)

var respawnBackoffSchedule = []time.Duration{
	30 * time.Second,
	60 * time.Second,
	120 * time.Second,
	300 * time.Second,
}

func backoffDuration(step int) time.Duration {
	if step < 0 {
		step = 0
	}
	if step >= len(respawnBackoffSchedule) {
		return respawnBackoffSchedule[len(respawnBackoffSchedule)-1]
	}
	return respawnBackoffSchedule[step]
}

// peerStatus extracts runtime status strictly per ADR-0010:
// detail.Status.State primary, detail.Labels["fleet.status"] fallback.
// Bare detail.Labels["status"] is explicitly ignored.
func peerStatus(term hc.Terminal) string {
	if term.Status != nil && strings.TrimSpace(term.Status.State) != "" {
		return strings.TrimSpace(term.Status.State)
	}
	if term.Labels != nil {
		if s := strings.TrimSpace(term.Labels["fleet.status"]); s != "" {
			return s
		}
	}
	return ""
}

// isIdleStatus implements ADR-0010's fail-closed idle-only gate.
func isIdleStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "idle", "done":
		return true
	default:
		return false
	}
}

// respawnKey returns the canonical state key for respawn backoff/lease tracking.
// lineage wins over address when both are supplied.
func respawnKey(lineageID, addr, fallbackName string) string {
	if v := strings.TrimSpace(lineageID); v != "" {
		return v
	}
	if v := strings.TrimSpace(addr); v != "" {
		return v
	}
	return strings.TrimSpace(fallbackName)
}

// RespawnState holds per-lineage mechanical backoff, lease, and ready state (ADR-0010),
// extended with ADR-0024 idle-close advisory deduplication and the close-ready flag.
type RespawnState struct {
	NextEligibleAt *time.Time `json:"next_eligible_at,omitempty"`
	BackoffStep    int        `json:"backoff_step"`
	BusyUntil      *time.Time `json:"busy_until,omitempty"`
	BusyReason     string     `json:"busy_reason,omitempty"`
	ReadyFlag      bool       `json:"ready_flag,omitempty"`
	WarnedAt       *time.Time `json:"warned_at,omitempty"`
	IdleSince      *time.Time `json:"idle_since,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	CloseWarnedAt  *time.Time `json:"close_warned_at,omitempty"`
	// CloseBackoffUntil/CloseBackoffStep bound the retry rate of a failed
	// automatic close (ADR-0024): a closeFunc error advances a per-peer
	// exponential backoff so the close is not retried on every budget tick.
	CloseBackoffUntil *time.Time `json:"close_backoff_until,omitempty"`
	CloseBackoffStep  int        `json:"close_backoff_step,omitempty"`
	ReadyToClose      bool       `json:"ready_to_close,omitempty"`
}

const maxLastErrorLen = 240

func truncateLastError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxLastErrorLen {
		return s[:maxLastErrorLen]
	}
	return s
}

// ErrUnavailable indicates the station Unix-socket daemon is not running or unreachable.
var ErrUnavailable = errors.New("station daemon unavailable")

// ErrBadRequest marks an HTTP 400 from the station: invalid request or policy
// rejection (ADR-0010 exit code 2 territory).
var ErrBadRequest = errors.New("station: bad request")

// ErrAlreadyRunning indicates another station daemon already holds station.lock.
var ErrAlreadyRunning = errors.New("station daemon already running")

// Peer describes a live terminal indexed by the station discovery directory.
type Peer struct {
	Address       string `json:"address"`
	Name          string `json:"name"`
	Parent        string `json:"parent,omitempty"`
	ParentLineage string `json:"parent_lineage,omitempty"`
	Lineage       string `json:"lineage,omitempty"`
	Gen           string `json:"gen,omitempty"`
	Lane          string `json:"lane,omitempty"`
	Harness       string `json:"harness,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Space         string `json:"space,omitempty"`
	Lifecycle     string `json:"lifecycle,omitempty"`
	DieWithParent bool   `json:"die_with_parent,omitempty"`
	State         string `json:"state,omitempty"`
	Status        string `json:"status,omitempty"`
	PID           int    `json:"pid,omitempty"`
}

// DeriveLifecycle returns "bound", "legacy-bound", or "independent" per ADR-0014.
func DeriveLifecycle(labels map[string]string, dieWithParent bool) string {
	switch strings.ToLower(strings.TrimSpace(labels["fleet.lifecycle"])) {
	case "bound":
		return "bound"
	case "independent":
		return "independent"
	}
	if dieWithParent {
		return "legacy-bound"
	}
	return "independent"
}

// SchemaVersion is the current wire and state schema version for station HTTP
// JSON payloads and persisted state files (ADR-0027 §5).
const SchemaVersion = 1

// CheckSchemaVersion validates a decoded wire/state schema_version.
// Version 0 (omitted by an older peer during rollover) is tolerated; any
// non-zero version != SchemaVersion is rejected explicitly.
func CheckSchemaVersion(v int) error {
	if v == 0 || v == SchemaVersion {
		return nil
	}
	return fmt.Errorf("station: unsupported schema_version %d (want %d)", v, SchemaVersion)
}

// BuildID identifies the running station binary build (ADR-0027).
// Overridden via main.go / ldflags in release builds.
var BuildID = "dev"

// HealthResponse is returned by GET /health.
type HealthResponse struct {
	SchemaVersion int    `json:"schema_version"`
	OK            bool   `json:"ok"`
	PID           int    `json:"pid"`
	Socket        string `json:"socket"`
	Peers         int    `json:"peers"`
	BuildID       string `json:"build_id"`
}

// ReloadResponse is returned by POST /reload.
type ReloadResponse struct {
	SchemaVersion   int    `json:"schema_version"`
	OK              bool   `json:"ok"`
	PID             int    `json:"pid"`
	BuildID         string `json:"build_id"`
	ConfigPath      string `json:"config_path,omitempty"`
	AutoRespawn     bool   `json:"auto_respawn"`
	RespawnTokens   int    `json:"respawn_tokens"`
	RespawnTurns    int    `json:"respawn_turns"`
	RespawnSteps    int    `json:"respawn_steps"`
	CheckInterval   string `json:"respawn_check_interval"`
	IdleGrace                 string `json:"respawn_idle_grace"`
	IdleCloseGrace            string `json:"idle_close_grace"`
	IdleCoordinatorNudge      bool   `json:"idle_coordinator_nudge"`
	IdleCoordinatorNudgeAfter string `json:"idle_coordinator_nudge_after"`
	RestartRequired           bool   `json:"restart_required,omitempty"`
	RestartReason   string `json:"restart_reason,omitempty"`
}

// PeersResponse is returned by GET /peers.
type PeersResponse struct {
	SchemaVersion int    `json:"schema_version"`
	Peers         []Peer `json:"peers"`
}

// BudgetsResponse is returned by GET /budgets.
type BudgetsResponse struct {
	SchemaVersion int              `json:"schema_version"`
	Budgets       []BudgetSnapshot `json:"budgets"`
}

// QuotaResponse is returned by GET /quota (ADR-0028): the station's most
// recent cached provider-quota snapshot plus the failover latch. The snapshot
// is whatever the quota loop last cached — never a live probe inside the
// handler. Four-state honesty carries through: an unconfigured quota loop
// (ServerOptions.QuotaFunc nil — the explicit opt-in default) reports an
// `absent` gemini snapshot; a configured loop that has not probed yet reports
// `unknown`. station.BudgetSnapshot / GET /budgets remain the per-terminal
// context-budget telemetry; this endpoint is the provider account-quota view.
type QuotaResponse struct {
	SchemaVersion           int                                     `json:"schema_version"`
	Gemini                  *quota.QuotaSnapshot                    `json:"gemini"`
	FailedOver              bool                                    `json:"failed_over,omitempty"`
	BudgetMode              quota.BudgetMode                        `json:"budget_mode,omitempty"`
	ProviderBudgetSnapshots map[string]quota.ProviderBudgetSnapshot `json:"provider_budget_snapshots,omitempty"`
}

// BudgetSnapshot holds one live fleet peer's context-budget telemetry snapshot.
type BudgetSnapshot struct {
	Address       string `json:"address"`
	Name          string `json:"name"`
	Lineage       string `json:"lineage,omitempty"`
	ParentLineage string `json:"parent_lineage,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Space         string `json:"space,omitempty"`
	Lifecycle     string `json:"lifecycle,omitempty"`
	// State mirrors the hc terminal state ("live"/"exited"), distinct from
	// the agent Status (ADR-0029 §1.3 wake guard reads it). Additive;
	// unknown/empty means undetermined.
	State          string           `json:"state,omitempty"`
	Status         string           `json:"status,omitempty"`
	Telemetry      telemetry.Result `json:"telemetry"`
	PID            int              `json:"pid,omitempty"`
	NextEligibleAt *time.Time       `json:"next_eligible_at,omitempty"`
	BackoffStep    int              `json:"backoff_step,omitempty"`
	BusyUntil      *time.Time       `json:"busy_until,omitempty"`
	BusyReason     string           `json:"busy_reason,omitempty"`
	ReadyFlag      bool             `json:"ready_flag,omitempty"`
	WarnedAt       *time.Time       `json:"warned_at,omitempty"`
	LastError      string           `json:"last_error,omitempty"`
	Gen            string           `json:"gen,omitempty"`
	Lane           string           `json:"lane,omitempty"`
	Cwd            string           `json:"cwd,omitempty"`
	CloseWarnedAt  *time.Time       `json:"close_warned_at,omitempty"`
	ReadyToClose   bool             `json:"ready_to_close,omitempty"`
}

// ReadyRequest is the JSON body accepted by POST /respawn/ready.
type ReadyRequest struct {
	Lineage string `json:"lineage,omitempty"`
	Address string `json:"address,omitempty"`
	Note    string `json:"note,omitempty"`
	Force   bool   `json:"force,omitempty"`
}

// ReadyResponse is returned by POST /respawn/ready.
type ReadyResponse struct {
	SchemaVersion  int    `json:"schema_version"`
	OK             bool   `json:"ok"`
	Key            string `json:"key"`
	ReadyFlag      bool   `json:"ready_flag"`
	CycleTriggered bool   `json:"cycle_triggered"`
	InFlight       bool   `json:"in_flight,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// BusyRequest is the JSON body accepted by POST /respawn/busy.
type BusyRequest struct {
	Lineage string `json:"lineage,omitempty"`
	Address string `json:"address,omitempty"`
	TTL     string `json:"ttl,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Clear   bool   `json:"clear,omitempty"`
}

// BusyResponse is returned by POST /respawn/busy.
type BusyResponse struct {
	SchemaVersion int        `json:"schema_version"`
	OK            bool       `json:"ok"`
	Key           string     `json:"key"`
	BusyUntil     *time.Time `json:"busy_until,omitempty"`
	BusyReason    string     `json:"busy_reason,omitempty"`
}

// ReadyCloseRequest is the JSON body accepted by POST /respawn/ready-close (ADR-0024).
type ReadyCloseRequest struct {
	Lineage string `json:"lineage,omitempty"`
	Address string `json:"address,omitempty"`
	Note    string `json:"note,omitempty"`
}

// ReadyCloseResponse is returned by POST /respawn/ready-close.
type ReadyCloseResponse struct {
	SchemaVersion int    `json:"schema_version"`
	OK            bool   `json:"ok"`
	Key           string `json:"key"`
	ReadyToClose  bool   `json:"ready_to_close"`
}

// SendMailRequest is the JSON body accepted by POST /mail/send.
type SendMailRequest struct {
	From      string     `json:"from"`
	To        string     `json:"to"`
	Body      string     `json:"body"`
	Kind      string     `json:"kind,omitempty"`
	Options   []string   `json:"options,omitempty"`
	ReplyTo   string     `json:"reply_to,omitempty"`
	By        string     `json:"by,omitempty"`
	BodyRef   string     `json:"body_ref,omitempty"`
	DeliverAt *time.Time `json:"deliver_at,omitempty"`
}

// SendMailResponse is returned by POST /mail/send.
type SendMailResponse struct {
	SchemaVersion int          `json:"schema_version"`
	Message       mail.Message `json:"message"`
	Delivered     bool         `json:"delivered"`
	TargetAddress string       `json:"target_address,omitempty"`
}

// InboxResponse is returned by GET /mail/inbox.
type InboxResponse struct {
	SchemaVersion int            `json:"schema_version"`
	Lineage       string         `json:"lineage"`
	Messages      []mail.Message `json:"messages"`
}

// AckResponse is returned by POST /mail/ack.
type AckResponse struct {
	SchemaVersion int    `json:"schema_version"`
	OK            bool   `json:"ok"`
	Lineage       string `json:"lineage"`
	ID            string `json:"id"`
}

// AckRequest is the JSON body accepted by POST /mail/ack.
type AckRequest struct {
	Lineage string `json:"lineage"`
	ID      string `json:"id"`
}

// NotifyMailRequest is the optional JSON body accepted by POST /mail/notify (ADR-0029).
type NotifyMailRequest struct {
	Lineage string `json:"lineage,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

// NotifyMailResponse is returned by POST /mail/notify (ADR-0029).
type NotifyMailResponse struct {
	SchemaVersion int  `json:"schema_version"`
	OK            bool `json:"ok"`
}

// PeersOptions configures directory filtering for Client.Peers and FilterPeers.
type PeersOptions struct {
	Caller    string
	All       bool
	Role      string
	Lifecycle string
	Query     string
}

// RuntimeDir uses the explicit runtime directory where possible. The short
// fallback is scoped to the user and Fleet state directory.
func RuntimeDir(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if base := strings.TrimSpace(getenv("XDG_RUNTIME_DIR")); filepath.IsAbs(base) {
		dir := filepath.Join(base, dirName)
		if len(filepath.Join(dir, socketFilename)) < MaxSocketPathLen && usableRuntimeDir(dir) {
			return dir
		}
	}
	state := config.StateDir(getenv)
	if absolute, err := filepath.Abs(state); err == nil {
		state = absolute
	}
	sum := sha256.Sum256([]byte(state))
	return filepath.Join("/tmp", fmt.Sprintf("%s-%d-%x", dirName, os.Geteuid(), sum[:16]))
}

// The runtime directory may be created by station start. Check the first
// existing ancestor without creating paths in commands that only read mail.
func usableRuntimeDir(dir string) bool {
	for {
		info, err := os.Stat(dir)
		if err == nil {
			return info.IsDir() && syscall.Access(dir, 3) == nil // write and search
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		dir = filepath.Dir(dir)
	}
}

// SocketPath returns the Unix socket path inside RuntimeDir.
func SocketPath(getenv func(string) string) string {
	return filepath.Join(RuntimeDir(getenv), socketFilename)
}

// PIDPath returns the PID file path inside RuntimeDir.
func PIDPath(getenv func(string) string) string {
	return filepath.Join(RuntimeDir(getenv), pidFilename)
}

// FilterScope enforces ADR-0009 default subtree visibility:
//   - If all is true or callerAddr is empty, all peers are returned.
//   - If caller has any direct children (p.Parent == caller.Address),
//     coordinator view returns direct children only.
//   - Else if caller has a Parent, worker view returns the parent and direct
//     siblings (excluding caller).
//   - Else (standalone peer with no parent and no children), an empty slice is returned.
func FilterScope(peers []Peer, callerAddr string, all bool) []Peer {
	if all || strings.TrimSpace(callerAddr) == "" {
		out := make([]Peer, len(peers))
		copy(out, peers)
		return out
	}

	callerIdx := -1
	for i, p := range peers {
		if p.Address == callerAddr || (p.Name != "" && p.Name == callerAddr) {
			callerIdx = i
			break
		}
	}
	if callerIdx == -1 {
		return []Peer{}
	}
	caller := peers[callerIdx]

	if strings.TrimSpace(caller.Scope) != "" {
		out := []Peer{}
		for _, p := range peers {
			if p.Address == caller.Address {
				continue
			}
			if CanReachScope(caller, p) {
				out = append(out, p)
			}
		}
		return out
	}

	children := []Peer{}
	for _, p := range peers {
		if p.Address == caller.Address {
			continue
		}
		if isChildPeer(p, caller) {
			children = append(children, p)
		}
	}
	if len(children) > 0 {
		return children
	}

	if caller.ParentLineage != "" || caller.Parent != "" {
		out := []Peer{}
		var parentPeer Peer
		hasParent := false
		for _, p := range peers {
			if p.Address == caller.Address {
				continue
			}
			if isChildPeer(caller, p) {
				parentPeer = p
				hasParent = true
				out = append(out, p)
				break
			}
		}
		for _, p := range peers {
			if p.Address == caller.Address || (hasParent && p.Address == parentPeer.Address) {
				continue
			}
			if sameLogicalParent(p, caller) || (hasParent && isChildPeer(p, parentPeer)) {
				out = append(out, p)
			}
		}
		return out
	}

	return []Peer{}
}

// CanReachScope reports whether caller may see or reach target under ADR-0018
// hierarchical fleet.scope rules. Root callers (empty/invalid normalized scope)
// reach everything; scoped callers reach targets in S or under S/, their direct
// parent one hop up, and coordinators (fleet-orchestrator or gen 0).
func CanReachScope(caller, target Peer) bool {
	s, err := config.NormalizeScope(caller.Scope)
	if err != nil || s == "" {
		return true
	}
	t, err := config.NormalizeScope(target.Scope)
	if err != nil {
		t = ""
	}
	if t == s || strings.HasPrefix(t, s+"/") {
		return true
	}
	if isChildPeer(caller, target) {
		return true
	}
	if target.Lane == "fleet-orchestrator" || target.Gen == "0" {
		return true
	}
	return false
}

func isChildPeer(child, parent Peer) bool {
	if child.Lifecycle == "bound" && parent.Address != "" && child.Parent == parent.Address {
		return true
	}
	if child.ParentLineage != "" {
		key := parent.Lineage
		if key == "" {
			key = PeerLineageKey(parent)
		}
		return key != "" && child.ParentLineage == key
	}
	return parent.Address != "" && child.Parent == parent.Address
}

func sameLogicalParent(a, b Peer) bool {
	if a.Lifecycle == "bound" && b.Lifecycle == "bound" && a.Parent != "" && a.Parent == b.Parent {
		return true
	}
	if a.ParentLineage != "" || b.ParentLineage != "" {
		return a.ParentLineage != "" && a.ParentLineage == b.ParentLineage
	}
	return a.Parent != "" && a.Parent == b.Parent
}

// FilterPeers applies scope, optional role (lane or short lane), optional
// lifecycle ("independent", "bound", "legacy-bound"), and optional
// case-insensitive query filters across peers.
func FilterPeers(peers []Peer, opts PeersOptions) []Peer {
	scoped := FilterScope(peers, opts.Caller, opts.All)
	role := strings.ToLower(strings.TrimSpace(opts.Role))
	lifecycle := strings.ToLower(strings.TrimSpace(opts.Lifecycle))
	query := strings.ToLower(strings.TrimSpace(opts.Query))
	if role == "" && lifecycle == "" && query == "" {
		return scoped
	}

	out := make([]Peer, 0, len(scoped))
	for _, p := range scoped {
		if role != "" {
			laneLower := strings.ToLower(p.Lane)
			shortLane := strings.TrimPrefix(laneLower, "fleet-")
			if laneLower != role && shortLane != role {
				continue
			}
		}
		if lifecycle != "" && strings.ToLower(p.Lifecycle) != lifecycle {
			continue
		}
		if query != "" && !peerMatchesQuery(p, query) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func peerMatchesQuery(p Peer, query string) bool {
	fields := []string{p.Name, p.Address, p.Lineage, p.Lane, p.Harness, p.Space}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), query) {
			return true
		}
	}
	return false
}

// ListPeers lists live hc terminals enriched with their labels.
// When hc get fails for a terminal whose lifecycle cannot be determined from
// the ls payload, its lifecycle is reported as "unknown" (never silently
// misclassified as "independent").
func ListPeers(ctx context.Context, client *hc.Client) ([]Peer, error) {
	if client == nil {
		return nil, errors.New("station: nil hc client")
	}
	terms, err := client.List(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("station: list terminals: %w", err)
	}
	peers := make([]Peer, 0, len(terms))
	for _, t := range terms {
		detail := t
		var getErr error
		if full, _, err := client.Get(ctx, t.Address); err == nil {
			detail = full
		} else {
			getErr = err
		}
		if detail.Labels == nil {
			detail.Labels = map[string]string{}
		}
		labels := detail.Labels
		if t.Parent == "" {
			t.Parent = detail.Parent
		}
		if t.State == "" {
			t.State = detail.State
		}
		status := peerStatus(detail)
		dwp := detail.DiesWithParent()
		var lifecycle string
		if getErr != nil && strings.TrimSpace(labels["fleet.lifecycle"]) == "" && !dwp {
			lifecycle = "unknown"
			_, _ = fmt.Fprintf(os.Stderr, "station: hc get %s failed (%v): lifecycle unknown\n", t.Address, getErr)
		} else {
			lifecycle = DeriveLifecycle(labels, dwp)
		}
		peers = append(peers, Peer{
			Address:       t.Address,
			Name:          t.Name,
			Parent:        t.Parent,
			ParentLineage: labels["fleet.parent_lineage"],
			Lineage:       labels["fleet.lineage"],
			Gen:           labels["fleet.gen"],
			Lane:          labels["fleet.lane"],
			Harness:       labels["fleet.harness"],
			Scope:         labels["fleet.scope"],
			Space:         labels["herdr.space"],
			Lifecycle:     lifecycle,
			DieWithParent: dwp,
			State:         t.State,
			Status:        status,
			PID:           detail.PID,
		})
	}
	return peers, nil
}

// ResolvePeer finds a peer matching target by fleet.lineage, terminal name, or address.
func ResolvePeer(peers []Peer, target string) (Peer, bool) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Peer{}, false
	}
	for _, p := range peers {
		if p.Lineage != "" && p.Lineage == target {
			return p, true
		}
	}
	for _, p := range peers {
		if p.Name != "" && p.Name == target {
			return p, true
		}
	}
	for _, p := range peers {
		if p.Address != "" && p.Address == target {
			return p, true
		}
	}
	return Peer{}, false
}

// PeerLineageKey returns the stable mailbox key for a peer.
func PeerLineageKey(p Peer) string {
	if p.Lineage != "" {
		return p.Lineage
	}
	if p.Name != "" {
		return p.Name
	}
	return p.Address
}

// FormatNotice formats the compact terminal notification sent for queued mail.
func FormatNotice(msg mail.Message) string {
	from := msg.From
	if from == "" {
		from = "unknown"
	}
	return fmt.Sprintf("[mail from %s id=%s] %s", from, msg.ID, msg.Body)
}

// ServerOptions configures optional background budget monitoring and auto-respawn.
type ServerOptions struct {
	AutoRespawn   bool
	RespawnTokens int
	// RespawnTurns is the opencode `hc get` turn ceiling, a secondary OR-cap
	// alongside RespawnTokens. Zero disables the turn cap (config supplies
	// config.DefaultRespawnTurns).
	RespawnTurns int
	// RespawnSteps is the agy PLANNER_RESPONSE step ceiling, a secondary OR-cap
	// alongside RespawnTokens. Zero disables the step cap (config supplies
	// config.DefaultRespawnSteps).
	RespawnSteps   int
	BudgetInterval time.Duration
	DigestInterval time.Duration
	Getenv         func(string) string
	CycleFunc      func(ctx context.Context, addr string) error
	StateDir       string
	Now            func() time.Time
	// ActiveWorkProbe, when set, holds auto-cycling while a non-trivial tool
	// subprocess is alive under the terminal PID.
	ActiveWorkProbe ActiveWorkProbe
	// StormGuard, when set, latches lineages after DefaultStormLimit
	// respawns inside the sliding window and refuses further auto-cycles
	// until an explicit ClearStorm waiver.
	StormGuard *StormGuard
	// IdleGrace is the continuous-idle dwell required before ADR-0010
	// auto-respawn fires (RESPAWN_IDLE_GRACE). Zero disables the dwell for
	// instant test overrides; `fleet station serve` supplies config's default
	// (10s) or parsed RESPAWN_IDLE_GRACE.
	IdleGrace time.Duration
	// IdleCloseGrace is the continuous-idle duration the ADR-0024 idle-close
	// gate requires before its advisory and again before the close. Non-positive
	// selects DefaultIdleCloseGrace.
	IdleCloseGrace time.Duration
	// CloseFunc closes the terminal at addr (ADR-0024 automatic close).
	// Defaults to running `fleet close <addr>`.
	CloseFunc func(ctx context.Context, addr string) error
	// WorktreeDirty reports whether the git worktree containing the peer's cwd
	// has an uncommitted diff (ADR-0024 gate (d)). A nil probe, an empty cwd,
	// or any probe error fails closed.
	WorktreeDirty func(cwd string) (bool, error)
	// WakeDebounceWindow sets the minimum interval between repeated parent
	// wake-up notifications for the same terminal staying in blocked/error.
	// Non-positive selects DefaultWakeDebounceWindow.
	WakeDebounceWindow time.Duration
	// ChildStuckWorkingAfter and ChildBlockedAfter configure the ADR-0018 §4
	// child supervision advisory thresholds. Non-positive values select
	// DefaultChildStuckWorkingAfter (20m) and DefaultChildBlockedAfter (15m).
	ChildStuckWorkingAfter time.Duration
	ChildBlockedAfter      time.Duration
	// QuotaInterval is how often the station probes account-level Gemini
	// quota and evaluates a coordinator failover/handback edge. Non-positive
	// selects DefaultQuotaInterval. The quota loop only spawns when QuotaFunc
	// is also non-nil — an explicit opt-in (T8/D5: nil=off); `fleet station
	// serve` wires it only under HERDR_QUOTA_LOOP=1.
	QuotaInterval time.Duration
	// QuotaCooldown is the minimum per-lineage interval between
	// quota-triggered cutovers (failover or handback) to suppress flapping
	// across repeated full threshold crossings (ADR-0028 F4). Zero selects
	// DefaultQuotaCooldown (10m); negative disables cooldown gating.
	QuotaCooldown time.Duration
	// QuotaFunc probes account-level Gemini quota (internal/quota). When set
	// and QuotaInterval > 0, Serve spawns a third background loop that may
	// fail the agy coordinator over to the opencode stand-in (Gemini <= 10%
	// remaining) and hand it back (Gemini > 15% remaining + preflight passes).
	// Injectable for hermetic tests so the loop never triggers a live
	// failover from inside a test.
	QuotaFunc func(ctx context.Context) quota.QuotaSnapshot
	// BudgetSnapsFunc optionally supplies multi-provider budget snapshots for
	// quota.EvaluateBudgetSwitch in shadow mode. When nil, CheckQuota builds
	// an honest single-provider map containing only "agy" from QuotaFunc so
	// unprobed providers are never reported as ok.
	BudgetSnapsFunc func(ctx context.Context) map[string]quota.ProviderBudgetSnapshot
	// QuotaCycleFunc cycles the orchestrator terminal at addr to (harness,
	// model). Defaults to `fleet cycle <addr> --harness <h> [--model <m>]
	// --allow-below-threshold --json`. Injectable for tests so the loop
	// records the call instead of spawning a real cycle.
	QuotaCycleFunc func(ctx context.Context, addr, harness, model string) error
	// HandbackPreflight gates the agy handback: it must exit nil before the
	// station hands the coordinator back to agy. Defaults to running
	// bin/handback-preflight.sh, which already guards orchestrator bridge
	// clobber, board staleness, stand-in outage, and tz drift. Injectable for
	// tests.
	HandbackPreflight func(ctx context.Context) error
}

// ServerConfig configures a station Server.
type ServerConfig struct {
	HC            *hc.Client
	StateDir      string
	SocketPath    string
	FlushInterval time.Duration
	Options       ServerOptions
}

// Server is the dumb HTTP-over-Unix-socket station daemon.
type Server struct {
	hc             *hc.Client
	stateDir       string
	socketPath     string
	flushInterval  time.Duration
	autoRespawn    bool
	respawnCaps    telemetry.Caps
	budgetInterval time.Duration
	getenv         func(string) string
	cycleFunc      func(ctx context.Context, addr string) error
	nowFunc        func() time.Time
	mux            *http.ServeMux
	mu             sync.Mutex
	budgetMu       sync.Mutex
	cycleInFlight  map[string]bool
	respawnStates  map[string]RespawnState
	workProbe      ActiveWorkProbe
	storm          *StormGuard
	digestInterval time.Duration
	lastDigest     map[string]time.Time
	idleGrace      time.Duration
	idleCloseGrace time.Duration
	closeFunc      func(ctx context.Context, addr string) error
	worktreeDirty  func(cwd string) (bool, error)
	closeIdleSince map[string]time.Time
	closeLastGen   map[string]string
	// mailRings records, per lineage key, the last time the station delivered
	// (rang) a mail notice to that lineage (ADR-0016 mail_in_flight hold).
	mailRings map[string]time.Time
	// sendInFlight records, per lineage key, the last active send timestamp
	// (ADR-0016 send_in_flight hold).
	sendInFlight map[string]time.Time
	// longTurnTracker tracks continuous "working" turns per key (ADR-0016
	// long_turn hold).
	longTurnTracker       *LongTurnTracker
	wakeDebounceWindow    time.Duration
	wakeStates            map[string]wakeTrack
	cmdDeadlineWarned     map[string]int64
	childSupervisor       *ChildSupervisor
	loopSupervisor        *LoopSupervisor
	loopCappedWarned      map[string]bool
	loopAdvisoryLog       func(format string, args ...any)
	idleCoordinatorNudger *IdleCoordinatorNudger
	startQueueDrainer     *StartQueueDrainer
	// lastLifecycles caches the last verified lifecycle per terminal address
	// so transient hc get failures preserve known bound/legacy-bound state
	// instead of silently misclassifying a terminal as independent.
	lastLifecycles map[string]string
	// quotaLoop state: the Gemini quota failover/handback loop.
	quotaInterval        time.Duration
	quotaCooldown        time.Duration
	quotaFunc            func(ctx context.Context) quota.QuotaSnapshot
	budgetSnapsFunc      func(ctx context.Context) map[string]quota.ProviderBudgetSnapshot
	quotaCycleFunc       func(ctx context.Context, addr, harness, model string) error
	handbackPreflight    func(ctx context.Context) error
	quotaMu              sync.Mutex
	quotaFailedOver      bool                          // aggregate latch: true if any live orchestrator peer is failed over
	quotaPeerFailedOver  map[string]bool               // per-lineage failover latch for multi-orchestrator CheckQuota
	quotaPeerEntries     map[string]QuotaFailoverEntry    // per-lineage persisted failover metadata (ADR-0028)
	quotaPeerLastCutover map[string]time.Time             // per-lineage last cutover timestamp for cooldown gating (ADR-0028 F4)
	quotaPeerFallbacks   map[string]*FailoverFallbackState // per-lineage candidate failover attempt state (ADR-0028 F2)
	// quotaSnapshot caches the quota loop's most recent probe (any four-state
	// verdict, not just ok) for GET /quota; nil until the first probe.
	quotaSnapshot *quota.QuotaSnapshot
	// quotaBudgetSnapshots caches the latest generic multi-provider budget
	// snapshots (including OpenRouter when present) for GET /quota.
	quotaBudgetSnapshots map[string]quota.ProviderBudgetSnapshot
	// quotaShadowDecision records the latest advisory decision emitted when
	// BUDGET_AWARE_HEURISTIC=shadow (never mutates harness or latches).
	quotaShadowDecision *quota.BudgetDecision
	// serverCtx is the lifetime context of Serve(ctx), used for background
	// cycle goroutines spawned by async HTTP handlers.
	serverCtx context.Context
	// notifyCh is a 1-slot non-blocking wake signal triggered by POST /mail/notify
	// and internal station mail appends so pending mail enters the coalesce window
	// without waiting for flushInterval.
	notifyCh chan struct{}
	// budgetReloadCh wakes the budget loop when ReloadConfig changes budgetInterval.
	budgetReloadCh   chan struct{}
	budgetLoopActive bool
	nudgeLoopActive  bool
	// maxCoalesceHold caps burst coalescing from first pending arrival; non-positive
	// defaults to DefaultMaxCoalesceHold.
	maxCoalesceHold time.Duration
	// newTimer creates a one-shot coalesce timer (channel + stop func). Nil uses
	// defaultNewTimer (time.NewTimer); tests inject a deterministic timer.
	newTimer func(d time.Duration) (<-chan time.Time, func())
}

// tickSnapshot holds one tick's fetched hc terminal details so respawn,
// idle-close, and mail flush passes reuse Terminal info instead of issuing
// O(N^2) hc get subprocesses per tick.
type tickSnapshot struct {
	terms      []hc.Terminal
	byAddr     map[string]hc.Terminal
	getErr     map[string]error
	lifecycles map[string]string
}

type wakeTrack struct {
	lastState string
	lastWake  time.Time
}

// NewServer constructs a station Server.
func NewServer(cfg ServerConfig) *Server {
	interval := cfg.FlushInterval
	if interval <= 0 {
		interval = DefaultFlushInterval
	}
	budgetInterval := cfg.Options.BudgetInterval
	if budgetInterval <= 0 {
		budgetInterval = DefaultBudgetInterval
	}
	digestInterval := cfg.Options.DigestInterval
	if digestInterval <= 0 {
		digestInterval = DefaultDigestInterval
	}
	stateDir := cfg.StateDir
	if cfg.Options.StateDir != "" {
		stateDir = cfg.Options.StateDir
	}
	getenv := cfg.Options.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	cycleFunc := cfg.Options.CycleFunc
	if cycleFunc == nil {
		cycleFunc = defaultCycleFunc
	}
	nowFunc := cfg.Options.Now
	if nowFunc == nil {
		nowFunc = time.Now
	}
	idleGrace := cfg.Options.IdleGrace
	if idleGrace == 0 {
		if raw := strings.TrimSpace(getenv("RESPAWN_IDLE_GRACE")); raw != "" {
			if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
				idleGrace = d
			} else if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
				idleGrace = time.Duration(secs) * time.Second
			}
		}
	}
	if idleGrace < 0 {
		idleGrace = 0
	}
	idleCloseGrace := cfg.Options.IdleCloseGrace
	if idleCloseGrace <= 0 {
		idleCloseGrace = DefaultIdleCloseGrace
	}
	closeFunc := cfg.Options.CloseFunc
	if closeFunc == nil {
		closeFunc = defaultCloseFunc
	}
	worktreeDirty := cfg.Options.WorktreeDirty
	if worktreeDirty == nil {
		worktreeDirty = GitWorktreeDirty
	}
	wakeDebounceWindow := cfg.Options.WakeDebounceWindow
	if wakeDebounceWindow <= 0 {
		wakeDebounceWindow = DefaultWakeDebounceWindow
	}
	quotaInterval := cfg.Options.QuotaInterval
	if quotaInterval <= 0 {
		quotaInterval = DefaultQuotaInterval
	}
	quotaCooldown := cfg.Options.QuotaCooldown
	if quotaCooldown == 0 {
		quotaCooldown = DefaultQuotaCooldown
	}
	quotaFunc := cfg.Options.QuotaFunc
	quotaCycleFunc := cfg.Options.QuotaCycleFunc
	if quotaCycleFunc == nil {
		quotaCycleFunc = defaultQuotaCycleFunc
	}
	handbackPreflight := cfg.Options.HandbackPreflight
	if handbackPreflight == nil {
		handbackPreflight = defaultHandbackPreflight
	}
	// OR-combined respawn ceilings: RESPAWN_TOKENS (ADR-0008) plus the opencode
	// turn and agy step secondary caps, all evaluated in telemetry.ProbeTerminal.
	respawnCaps := telemetry.Caps{
		Tokens: cfg.Options.RespawnTokens,
		Turns:  cfg.Options.RespawnTurns,
		Steps:  cfg.Options.RespawnSteps,
	}
	var initialCfg *config.Config
	if cfgPath := config.ConfigFile(getenv); cfgPath != "" {
		if loaded, err := config.Load(cfgPath); err == nil {
			initialCfg = loaded
		}
	}
	s := &Server{
		hc:                 cfg.HC,
		stateDir:           stateDir,
		socketPath:         cfg.SocketPath,
		flushInterval:      interval,
		autoRespawn:        cfg.Options.AutoRespawn,
		respawnCaps:        respawnCaps,
		budgetInterval:     budgetInterval,
		getenv:             getenv,
		cycleFunc:          cycleFunc,
		nowFunc:            nowFunc,
		mux:                http.NewServeMux(),
		cycleInFlight:      map[string]bool{},
		respawnStates:      map[string]RespawnState{},
		workProbe:          cfg.Options.ActiveWorkProbe,
		storm:              cfg.Options.StormGuard,
		digestInterval:     digestInterval,
		lastDigest:         map[string]time.Time{},
		idleGrace:          idleGrace,
		idleCloseGrace:     idleCloseGrace,
		closeFunc:          closeFunc,
		worktreeDirty:      worktreeDirty,
		closeIdleSince:     map[string]time.Time{},
		closeLastGen:       map[string]string{},
		mailRings:          map[string]time.Time{},
		sendInFlight:       map[string]time.Time{},
		longTurnTracker:    NewLongTurnTracker(DefaultLongTurnThreshold),
		wakeDebounceWindow: wakeDebounceWindow,
		wakeStates:         map[string]wakeTrack{},
		cmdDeadlineWarned:  map[string]int64{},
		childSupervisor: NewChildSupervisor(ChildSupervisionConfig{
			StuckWorkingAfter: cfg.Options.ChildStuckWorkingAfter,
			BlockedAfter:      cfg.Options.ChildBlockedAfter,
		}),
		loopSupervisor:        NewLoopSupervisor(),
		loopCappedWarned:      map[string]bool{},
		idleCoordinatorNudger: newIdleCoordinatorNudgerFromConfig(initialCfg, getenv, stateDir),
		lastLifecycles:        map[string]string{},
		quotaInterval:         quotaInterval,
		quotaCooldown:         quotaCooldown,
		quotaFunc:             quotaFunc,
		budgetSnapsFunc:       cfg.Options.BudgetSnapsFunc,
		quotaCycleFunc:        quotaCycleFunc,
		handbackPreflight:     handbackPreflight,
		notifyCh:              make(chan struct{}, 1),
		budgetReloadCh:        make(chan struct{}, 1),
	}
	s.loadRespawnStatesLocked()
	s.quotaMu.Lock()
	s.loadQuotaFailoverLocked()
	s.quotaMu.Unlock()
	s.routes()
	return s
}

func resolveFleetBinary() (string, error) {
	return resolveFleetBinaryWith(exec.LookPath, os.Executable)
}

func resolveFleetBinaryWith(lookPath func(string) (string, error), osExe func() (string, error)) (string, error) {
	if p, err := lookPath("fleet"); err == nil && p != "" {
		return p, nil
	}
	exe, err := osExe()
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(exe, " (deleted)") {
		return "", fmt.Errorf("fleet not found on PATH and executable was deleted: %s", exe)
	}
	return exe, nil
}

func defaultCycleFunc(ctx context.Context, addr string) error {
	exe, err := resolveFleetBinary()
	if err != nil {
		return fmt.Errorf("station: locate executable for cycle: %w", err)
	}
	cmd := exec.CommandContext(ctx, exe, "cycle", addr, "--json")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("station: auto-cycle %s: %w (%s)", addr, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultCloseFunc(ctx context.Context, addr string) error {
	exe, err := resolveFleetBinary()
	if err != nil {
		return fmt.Errorf("station: locate executable for close: %w", err)
	}
	cmd := exec.CommandContext(ctx, exe, "close", addr)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("station: idle-close %s: %w (%s)", addr, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// QuotaFailoverHarness and QuotaFailoverModel are the stand-in the station
// fails the agy coordinator over to when Gemini quota exhausts. The model is
// the existing opencode fallback ladder level-6 rung (router.go); the
// harness is opencode. The router re-resolves the model for the orchestrator
// lane on the next spawn.
//
// QuotaFailoverModel is DERIVED from the router's own orchestrator-lane rung
// (router.OpenCodeModelForLane) instead of duplicating a second hardcoded
// model constant here, so a router-side retier or retirement can never drift
// from the station's failover target (TestQuotaFailoverModelMatchesRouter
// proves the wiring and guards the retired ids).
const (
	QuotaFailoverHarness = "opencode"
	// QuotaHandbackHarness is the harness the station hands the coordinator
	// back to after Gemini refills and the preflight passes. The model is left
	// empty so routeSpawn re-resolves it to the router default for the
	// orchestrator lane on agy (Gemini Helium (Medium)).
	QuotaHandbackHarness = "agy"
)

// QuotaFailoverModel mirrors router.OpenCodeModelForLane("orchestrator", "")
// (openrouter/deepseek/deepseek-v4.1-flash#low today). A var, not a const:
// it is computed from the router package at init so the two packages share
// one source of truth.
var QuotaFailoverModel = router.OpenCodeModelForLane("orchestrator", "")

// defaultQuotaCycleFunc cycles the orchestrator terminal at addr to
// (harness, model) via
// `fleet cycle <addr> --harness <h> [--model <m>] --allow-below-threshold --json`.
// The quota probe is the failover trigger, so the cycle must not be refused
// for being below the token threshold; --allow-below-threshold bypasses only
// that check and never the ADR-0010 fail-closed idle-only gate. An empty
// model is omitted so routeSpawn re-resolves it for the lane.
func defaultQuotaCycleFunc(ctx context.Context, addr, harness, model string) error {
	exe, err := resolveFleetBinary()
	if err != nil {
		return fmt.Errorf("station: locate executable for quota cycle: %w", err)
	}
	args := []string{"cycle", addr, "--harness", harness}
	if strings.TrimSpace(model) != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "--allow-below-threshold", "--json")
	cmd := exec.CommandContext(ctx, exe, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("station: quota cycle %s -> %s/%s: %w (%s)", addr, harness, model, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// defaultHandbackPreflight runs bin/handback-preflight.sh, the existing gate
// that already guards orchestrator bridge clobber, board staleness, stand-in
// outage, and tz drift (incidents 1-6 in its header). The quota probe is the
// trigger; the preflight is the gate — never hand back without it
// (diagnostic-from-wrong-vantage for handover staleness).
//
// The script path is resolved by handbackPreflightScript: HERDR_HANDBACK_PREFLIGHT
// wins, then LookPath, then ~/.local/bin, then a repo-relative walk from the
// fleet executable. A missing script returns an explicit `absent` error that
// names every path searched — a diagnostic must separate absent from broken
// (a found-but-failing script is broken and carries its output).
func defaultHandbackPreflight(ctx context.Context) error {
	script, err := handbackPreflightScript(exec.LookPath, os.Getenv, os.UserHomeDir, defaultPreflightExeDir)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "bash", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("station: handback preflight %s: %w (%s)", script, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// defaultPreflightExeDir returns the directory of the running fleet binary
// (via resolveFleetBinary, so HERDR_FLEET_BIN-style PATH resolution and the
// deleted-executable guard apply).
func defaultPreflightExeDir() (string, error) {
	exe, err := resolveFleetBinary()
	if err != nil {
		return "", fmt.Errorf("station: locate executable for handback preflight: %w", err)
	}
	return filepath.Dir(exe), nil
}

// handbackPreflightScript resolves the handback-preflight script path.
// Resolution order (first existing candidate wins):
//
//  1. HERDR_HANDBACK_PREFLIGHT — explicit override, honored as-is (even when
//     missing, so the operator's explicit choice fails loudly as `broken`).
//  2. `handback-preflight.sh` on PATH (lookPath).
//  3. <home>/bin/handback-preflight.sh (the ~/.local/bin user-install
//     location when fleet itself is installed there).
//  4. Repo-relative: walk up from exeDir looking for bin/handback-preflight.sh
//     (covers `go build` output inside a repo checkout).
//
// The returned error is an explicit `absent` verdict listing every path
// searched; it is never silently swallowed into a wrong-path exec failure.
func handbackPreflightScript(
	lookPath func(string) (string, error),
	getenv func(string) string,
	home func() (string, error),
	exeDir func() (string, error),
) (string, error) {
	const scriptRel = "bin/handback-preflight.sh"
	if override := strings.TrimSpace(getenv("HERDR_HANDBACK_PREFLIGHT")); override != "" {
		return override, nil
	}
	var searched []string
	if p, err := lookPath("handback-preflight.sh"); err == nil && p != "" {
		return p, nil
	}
	searched = append(searched, "PATH:handback-preflight.sh")
	if homeDir, err := home(); err == nil && strings.TrimSpace(homeDir) != "" {
		p := filepath.Join(homeDir, scriptRel)
		if fileExists(p) {
			return p, nil
		}
		searched = append(searched, p)
	}
	if exeDir != nil {
		if dir, err := exeDir(); err == nil && strings.TrimSpace(dir) != "" {
			dir = filepath.Clean(dir)
			for {
				p := filepath.Join(dir, scriptRel)
				if fileExists(p) {
					return p, nil
				}
				searched = append(searched, p)
				parent := filepath.Dir(dir)
				if parent == dir {
					break
				}
				dir = parent
			}
		}
	}
	return "", fmt.Errorf("station: handback preflight absent: handback-preflight.sh not found (searched %s); set HERDR_HANDBACK_PREFLIGHT to the script path", strings.Join(searched, ", "))
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

type orchestratorPeer struct {
	addr    string
	lineage string
	harness string
}

// findOrchestratorPeers returns all live fleet-orchestrator peers' address,
// lineage, and current fleet.harness label. An unverifiable list returns nil
// so the loop skips this tick (never triggers a live failover on ambiguous
// state).
func (s *Server) findOrchestratorPeers(ctx context.Context) []orchestratorPeer {
	if s.hc == nil {
		return nil
	}
	terms, err := s.hc.List(ctx, false)
	if err != nil {
		return nil
	}
	var peers []orchestratorPeer
	for _, t := range terms {
		if !strings.EqualFold(strings.TrimSpace(t.State), "live") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(t.Labels["fleet.lane"]), "fleet-orchestrator") {
			continue
		}
		lin := strings.TrimSpace(t.Labels["fleet.lineage"])
		if lin == "" {
			lin = t.Address
		}
		peers = append(peers, orchestratorPeer{
			addr:    t.Address,
			lineage: lin,
			harness: strings.TrimSpace(t.Labels["fleet.harness"]),
		})
	}
	return peers
}

// quotaHarnessOrder returns the active HARNESS_ORDER for quota failover and
// handback selection: HERDR_HARNESS_ORDER if set, otherwise
// config.DefaultHarnessOrder.
func quotaHarnessOrder() []string {
	if envOrder := strings.Fields(os.Getenv("HERDR_HARNESS_ORDER")); len(envOrder) > 0 {
		return envOrder
	}
	return config.DefaultHarnessOrder
}

// resolveQuotaFailoverTarget selects the stand-in (harness, model) to fail
// away from currentHarness using order (HARNESS_ORDER). It skips
// currentHarness and picks the first alternative rung, supplying
// QuotaFailoverModel only for opencode and "" for all other harnesses so a
// model string from one harness never leaks onto another.
func resolveQuotaFailoverTarget(order []string, currentHarness string) (harness, model string) {
	cur := strings.ToLower(strings.TrimSpace(currentHarness))
	for _, cand := range order {
		h := strings.ToLower(strings.TrimSpace(cand))
		if h == "" || h == cur {
			continue
		}
		if h == QuotaFailoverHarness {
			return h, QuotaFailoverModel
		}
		return h, ""
	}
	return QuotaFailoverHarness, QuotaFailoverModel
}

// resolveQuotaHandbackTarget selects the primary harness to hand back to when
// quota recovers, driven by order (HARNESS_ORDER). If QuotaHandbackHarness is
// in order it is returned with an empty model so the router re-resolves the
// lane default; otherwise the first alternative rung in order is selected.
func resolveQuotaHandbackTarget(order []string, currentHarness string) (harness, model string) {
	for _, cand := range order {
		if strings.EqualFold(strings.TrimSpace(cand), QuotaHandbackHarness) {
			return QuotaHandbackHarness, ""
		}
	}
	cur := strings.ToLower(strings.TrimSpace(currentHarness))
	for _, cand := range order {
		h := strings.ToLower(strings.TrimSpace(cand))
		if h == "" || h == cur {
			continue
		}
		return h, ""
	}
	return QuotaHandbackHarness, ""
}

// CheckQuota probes account-level Gemini quota and applies the
// failover/handback edges:
//
//   - Failover edge: state ok AND GeminiMinFraction <= 0.10 AND not already
//     failed over AND peer is on the primary handback harness (or unlabeled)
//     AND outside the per-lineage cooldown -> cycle the orchestrator to the
//     first alternative harness in HARNESS_ORDER (opencode gets
//     QuotaFailoverModel; others get ""). Set the latch and record cooldown.
//   - Handback edge: state ok AND GeminiMinFraction > 0.15 (5pt hysteresis)
//     AND an explicit failover latch exists for this lineage AND outside the
//     per-lineage cooldown -> run bin/handback-preflight.sh; if it exits 0,
//     cycle the orchestrator back to the handback target (model "" so the
//     router re-resolves the lane default). Clear the latch and record
//     cooldown.
//
// Never infers failover or handback solely from a live non-primary harness
// label when no explicit failover latch exists (ADR-0028 F3).
// Never triggers when state != ok (absent/broken/unknown): a broken probe
// never fails over nor hands back (absent: no agy = no Gemini quota to drain;
// broken/unknown: do not act on unverifiable quota). The 5pt hysteresis plus
// per-lineage cooldown (DefaultQuotaCooldown) bound flapping across repeated
// full threshold crossings (ADR-0028 F4).
func (s *Server) CheckQuota(ctx context.Context) error {
	if s.quotaFunc == nil {
		return nil
	}
	snap := s.quotaFunc(ctx)
	s.quotaMu.Lock()
	cached := snap
	s.quotaSnapshot = &cached
	s.quotaMu.Unlock()
	if snap.State != quota.StateOK {
		return nil
	}
	peers := s.findOrchestratorPeers(ctx)
	if len(peers) == 0 {
		return nil
	}
	order := quotaHarnessOrder()
	mode := s.budgetMode()
	now := s.nowFunc().UTC()
	var firstErr error
	anyFailedOver := false

	for _, peer := range peers {
		if mode == quota.BudgetModeShadow {
			snaps := s.budgetSnapshots(ctx, snap)
			decision := quota.EvaluateBudgetSwitch(order, peer.harness, snaps, mode)
			s.quotaMu.Lock()
			d := decision
			s.quotaShadowDecision = &d
			s.quotaMu.Unlock()
			_, _ = fmt.Fprintf(os.Stderr, "station: budget shadow decision: action=%s from=%s to=%s reason=%s (remaining=%.2f)\n",
				decision.Action, decision.FromHarness, decision.ToHarness, decision.Reason, decision.RemainingFraction)
			continue
		}

		failoverHarness, failoverModel := resolveQuotaFailoverTarget(order, peer.harness)
		handbackHarness, handbackModel := resolveQuotaHandbackTarget(order, peer.harness)

		curNorm := strings.ToLower(strings.TrimSpace(peer.harness))
		handbackNorm := strings.ToLower(strings.TrimSpace(handbackHarness))
		s.quotaMu.Lock()
		if s.quotaPeerFailedOver == nil {
			s.quotaPeerFailedOver = map[string]bool{}
		}
		if s.quotaPeerEntries == nil {
			s.quotaPeerEntries = map[string]QuotaFailoverEntry{}
		}
		if s.quotaPeerLastCutover == nil {
			s.quotaPeerLastCutover = map[string]time.Time{}
		}
		failedOver, tracked := s.quotaPeerFailedOver[peer.lineage]
		// Preserve single-peer callers/tests that pre-set s.quotaFailedOver directly.
		if !tracked && s.quotaFailedOver && len(peers) == 1 {
			failedOver = true
			s.quotaPeerFailedOver[peer.lineage] = true
		}
		inCooldown := false
		if s.quotaCooldown > 0 {
			if last, ok := s.quotaPeerLastCutover[peer.lineage]; ok && !last.IsZero() && now.Sub(last) < s.quotaCooldown {
				inCooldown = true
			}
		}
		s.quotaMu.Unlock()

		// F3: Do NOT infer failover or handback solely from a live non-primary
		// harness label when no explicit failover latch exists for this
		// lineage. Preserve explicit non-primary selections (e.g. Claude) on
		// both healthy and exhausted Gemini snapshots.
		if !failedOver && curNorm != "" && curNorm != handbackNorm {
			continue
		}

		// Failover edge: Gemini exhausted and this orchestrator is still on the
		// primary harness (not on a stand-in).
		if !failedOver && snap.GeminiMinFraction <= quota.FailoverThreshold {
			if inCooldown {
				continue
			}
			if err := s.quotaCycleFunc(ctx, peer.addr, failoverHarness, failoverModel); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			failedOver = true
			s.quotaMu.Lock()
			s.quotaPeerFailedOver[peer.lineage] = true
			s.quotaPeerEntries[peer.lineage] = QuotaFailoverEntry{
				FailedOver:  true,
				Provider:    snap.Source,
				FromHarness: peer.harness,
				ToHarness:   failoverHarness,
				Reason:      "quota_exhausted",
				UpdatedAt:   now,
			}
			s.quotaPeerLastCutover[peer.lineage] = now
			s.quotaFailedOver = true
			_ = s.saveQuotaFailoverLocked()
			s.quotaMu.Unlock()
		} else if failedOver && snap.GeminiMinFraction > quota.HandbackThreshold {
			// Handback edge: already failed over and Gemini refilled past the 5pt
			// hysteresis gap. The preflight is the gate; the quota probe is the
			// trigger. Never hand back without the preflight.
			if inCooldown {
				anyFailedOver = true
				continue
			}
			if err := s.handbackPreflight(ctx); err != nil {
				anyFailedOver = true
				continue // preflight failed: hold this peer on the stand-in
			}
			if err := s.quotaCycleFunc(ctx, peer.addr, handbackHarness, handbackModel); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				anyFailedOver = true
				continue
			}
			failedOver = false
			s.quotaMu.Lock()
			s.quotaPeerFailedOver[peer.lineage] = false
			delete(s.quotaPeerEntries, peer.lineage)
			s.quotaPeerLastCutover[peer.lineage] = now
			_ = s.saveQuotaFailoverLocked()
			s.quotaMu.Unlock()
		}

		if failedOver {
			anyFailedOver = true
		}
	}

	if mode != quota.BudgetModeShadow {
		s.quotaMu.Lock()
		changed := s.quotaFailedOver != anyFailedOver
		s.quotaFailedOver = anyFailedOver
		if changed {
			_ = s.saveQuotaFailoverLocked()
		}
		s.quotaMu.Unlock()
	}
	return firstErr
}

// GitWorktreeDirty reports whether the git worktree containing cwd has an
// uncommitted diff (ADR-0024 gate (d)). An empty cwd or any git failure fails
// closed with an error.
func GitWorktreeDirty(cwd string) (bool, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return false, errors.New("station: empty cwd")
	}
	out, err := exec.Command("git", "-C", cwd, "status", "--porcelain").Output()
	if err != nil {
		return false, fmt.Errorf("station: git status %s: %w", cwd, err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// Handler returns the HTTP handler backing the station server.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("POST /reload", s.handleReload)
	s.mux.HandleFunc("GET /peers", s.handlePeers)
	s.mux.HandleFunc("GET /budgets", s.handleBudgets)
	s.mux.HandleFunc("GET /quota", s.handleQuota)
	s.mux.HandleFunc("POST /respawn/ready", s.handleRespawnReady)
	s.mux.HandleFunc("POST /respawn/busy", s.handleRespawnBusy)
	s.mux.HandleFunc("POST /respawn/ready-close", s.handleRespawnReadyClose)
	s.mux.HandleFunc("POST /mail/send", s.handleMailSend)
	s.mux.HandleFunc("POST /mail/notify", s.handleMailNotify)
	s.mux.HandleFunc("GET /mail/inbox", s.handleMailInbox)
	s.mux.HandleFunc("POST /mail/ack", s.handleMailAck)
}

func (s *Server) respawnStatePath() string {
	if strings.TrimSpace(s.stateDir) == "" {
		return ""
	}
	return filepath.Join(s.stateDir, "respawn", "state.json")
}

type respawnStateEnvelope struct {
	SchemaVersion *int                    `json:"schema_version"`
	States        map[string]RespawnState `json:"states"`
}

func (s *Server) loadRespawnStatesLocked() {
	p := s.respawnStatePath()
	if p == "" {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var env respawnStateEnvelope
	if err := json.Unmarshal(data, &env); err == nil && env.SchemaVersion != nil {
		if *env.SchemaVersion != SchemaVersion {
			_, _ = fmt.Fprintf(os.Stderr, "station: respawn state %s unsupported schema_version %d (want %d)\n", p, *env.SchemaVersion, SchemaVersion)
			return
		}
		if env.States != nil {
			s.respawnStates = env.States
		}
		return
	}
	// A version-less or wrong-version envelope — a JSON object carrying a
	// top-level "states" key but no matching schema_version — must be rejected
	// explicitly (ADR-0027 §5) rather than silently falling through to the
	// legacy bare-map shape, where "states" would be misparsed as a lineage id.
	if env.States != nil {
		_, _ = fmt.Fprintf(os.Stderr, "station: respawn state %s missing schema_version (want %d)\n", p, SchemaVersion)
		return
	}
	var loaded map[string]RespawnState
	if err := json.Unmarshal(data, &loaded); err == nil && loaded != nil {
		s.respawnStates = loaded
	}
}

func (s *Server) saveRespawnStatesLocked() error {
	p := s.respawnStatePath()
	if p == "" {
		return nil
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		err = fmt.Errorf("station: create respawn state dir %s: %w", dir, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	ver := SchemaVersion
	payload, err := json.MarshalIndent(respawnStateEnvelope{
		SchemaVersion: &ver,
		States:        s.respawnStates,
	}, "", "  ")
	if err != nil {
		err = fmt.Errorf("station: marshal respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(dir, "state.*.tmp")
	if err != nil {
		err = fmt.Errorf("station: temp respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		err = fmt.Errorf("station: write respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		err = fmt.Errorf("station: sync respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		err = fmt.Errorf("station: close respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		err = fmt.Errorf("station: chmod respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	if err := os.Rename(tmpPath, p); err != nil {
		_ = os.Remove(tmpPath)
		err = fmt.Errorf("station: rename respawn state %s: %w", p, err)
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		return err
	}
	return nil
}

func acquireLock(dir string) (*os.File, error) {
	lockPath := filepath.Join(dir, lockFilename)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("station: open lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("station: lock %s: %w", lockPath, ErrAlreadyRunning)
		}
		return nil, fmt.Errorf("station: flock %s: %w", lockPath, err)
	}
	return f, nil
}

// WaitForShutdown waits for the serving process to release the socket lock.
func WaitForShutdown(ctx context.Context, socketPath string) error {
	lock, err := os.Open(filepath.Join(filepath.Dir(socketPath), lockFilename))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// Serve creates the Unix socket, starts the background mail flush loop (and
// optional budget auto-respawn loop), and serves HTTP requests until ctx is canceled.
func (s *Server) Serve(ctx context.Context) error {
	if strings.TrimSpace(s.socketPath) == "" {
		return errors.New("station: empty socket path")
	}
	dir := filepath.Dir(s.socketPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("station: create runtime dir %s: %w", dir, err)
	}
	lockFile, err := acquireLock(dir)
	if err != nil {
		return err
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}()

	if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("station: remove stale socket %s: %w", s.socketPath, err)
	}

	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("station: listen unix %s: %w", s.socketPath, err)
	}
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.socketPath)
		return fmt.Errorf("station: chmod socket %s: %w", s.socketPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(s.socketPath)
	}()

	s.budgetMu.Lock()
	s.serverCtx = ctx
	s.budgetMu.Unlock()
	startTime := s.nowFunc().UTC()
	s.recordHeartbeat(startTime)
	defer func() {
		s.budgetMu.Lock()
		s.serverCtx = nil
		s.budgetMu.Unlock()
	}()

	httpSrv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	var wg sync.WaitGroup
	s.registerLoop(loopNameFlush, s.flushInterval, startTime)
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runFlushLoop(ctx)
	}()

	s.budgetMu.Lock()
	startBudgetLoop := s.autoRespawn
	interval := s.budgetInterval
	if startBudgetLoop {
		s.budgetLoopActive = true
	}
	s.budgetMu.Unlock()
	if startBudgetLoop {
		s.registerLoop(loopNameBudget, interval, startTime)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				s.budgetMu.Lock()
				s.budgetLoopActive = false
				s.budgetMu.Unlock()
			}()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-s.budgetReloadCh:
					s.budgetMu.Lock()
					nextInterval := s.budgetInterval
					s.budgetMu.Unlock()
					if nextInterval > 0 && nextInterval != interval {
						interval = nextInterval
						ticker.Reset(interval)
					}
				case <-ticker.C:
					s.budgetMu.Lock()
					enabled := s.autoRespawn
					s.budgetMu.Unlock()
					if enabled {
						_ = s.CheckBudgets(ctx)
					} else {
						now := s.nowFunc().UTC()
						s.recordHeartbeat(now)
						s.recordLoopTick(loopNameBudget, now)
						s.checkLoopSupervision(now)
					}
				}
			}
		}()
	}

	// Gemini quota failover/handback loop (Part A). Only spawns when QuotaFunc
	// is wired so tests that don't care about quota never run the loop and
	// never trigger a live failover.
	if s.quotaFunc != nil && s.quotaInterval > 0 {
		s.registerLoop(loopNameQuota, s.quotaInterval, startTime)
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(s.quotaInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := s.CheckQuota(ctx); err == nil {
						s.recordLoopTick(loopNameQuota, s.nowFunc().UTC())
					}
				}
			}
		}()
	}

	// Opt-in idle-coordinator nudge fallback loop: when autoRespawn is enabled,
	// CheckBudgets runs checkIdleCoordinators directly using the shared tick
	// snapshot. When autoRespawn is disabled but IDLE_COORDINATOR_NUDGE=1 is
	// explicitly set, run a dedicated ticker so live Serve still nudges.
	s.budgetMu.Lock()
	startNudgeLoop := !startBudgetLoop && s.idleCoordinatorNudger != nil && s.idleCoordinatorNudger.enabled && s.hc != nil && interval > 0
	if startNudgeLoop {
		s.nudgeLoopActive = true
	}
	s.budgetMu.Unlock()
	if startNudgeLoop {
		wg.Add(1)
		go func() {
			defer func() {
				s.budgetMu.Lock()
				s.nudgeLoopActive = false
				s.budgetMu.Unlock()
				wg.Done()
			}()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					s.checkIdleCoordinatorsTick(ctx)
				}
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		wg.Wait()
		return nil
	case err := <-errCh:
		wg.Wait()
		return err
	}
}

func isFleetPeer(term hc.Terminal) bool {
	if strings.HasPrefix(term.Name, "fl") && len(term.Name) > 2 && term.Name[2] >= '0' && term.Name[2] <= '9' {
		return true
	}
	return term.Labels["fleet"] == "1" || term.Labels["fleet.lineage"] != ""
}

// resolveLifecycleLocked determines a terminal's lifecycle while preserving
// the last known lifecycle on hc get errors (or returning "unknown" when no
// prior lifecycle was observed), never silently defaulting to "independent".
// Caller must hold s.budgetMu.
func (s *Server) resolveLifecycleLocked(addr string, detail hc.Terminal, getErr error) string {
	dwp := detail.DiesWithParent()
	explicit := strings.TrimSpace(detail.Labels["fleet.lifecycle"])
	if getErr != nil && explicit == "" && !dwp {
		if prev, ok := s.lastLifecycles[addr]; ok && prev != "" && prev != "unknown" {
			_, _ = fmt.Fprintf(os.Stderr, "station: hc get %s failed (%v): preserving last known lifecycle %q\n", addr, getErr, prev)
			return prev
		}
		_, _ = fmt.Fprintf(os.Stderr, "station: hc get %s failed (%v): lifecycle unknown\n", addr, getErr)
		return "unknown"
	}
	lc := DeriveLifecycle(detail.Labels, dwp)
	if addr != "" {
		s.lastLifecycles[addr] = lc
	}
	return lc
}

// captureTickSnapshot lists live terminals once and calls hc get at most once
// per terminal, caching results and lifecycles for reuse within a tick.
func (s *Server) captureTickSnapshot(ctx context.Context) (*tickSnapshot, error) {
	if s.hc == nil {
		return nil, errors.New("station: nil hc client")
	}
	terms, err := s.hc.List(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("station: list terminals: %w", err)
	}
	ts := &tickSnapshot{
		terms:      make([]hc.Terminal, 0, len(terms)),
		byAddr:     make(map[string]hc.Terminal, len(terms)),
		getErr:     map[string]error{},
		lifecycles: make(map[string]string, len(terms)),
	}
	seen := make(map[string]bool, len(terms))
	for _, t := range terms {
		detail := t
		var getErr error
		if full, _, err := s.hc.Get(ctx, t.Address); err == nil {
			detail = full
		} else {
			getErr = err
			ts.getErr[t.Address] = err
		}
		if detail.Labels == nil {
			detail.Labels = map[string]string{}
		}
		if detail.Parent == "" {
			detail.Parent = t.Parent
		}
		if detail.State == "" {
			detail.State = t.State
		}
		if detail.Name == "" {
			detail.Name = t.Name
		}
		if detail.Address == "" {
			detail.Address = t.Address
		}
		s.budgetMu.Lock()
		lc := s.resolveLifecycleLocked(detail.Address, detail, getErr)
		s.budgetMu.Unlock()
		ts.terms = append(ts.terms, detail)
		ts.byAddr[detail.Address] = detail
		ts.lifecycles[detail.Address] = lc
		seen[detail.Address] = true
	}
	s.budgetMu.Lock()
	for addr := range s.lastLifecycles {
		if !seen[addr] {
			delete(s.lastLifecycles, addr)
		}
	}
	s.budgetMu.Unlock()
	return ts, nil
}

func (s *Server) peersFromSnapshot(ts *tickSnapshot) []Peer {
	if ts == nil {
		return []Peer{}
	}
	peers := make([]Peer, 0, len(ts.terms))
	for _, detail := range ts.terms {
		labels := detail.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		peers = append(peers, Peer{
			Address:       detail.Address,
			Name:          detail.Name,
			Parent:        detail.Parent,
			ParentLineage: labels["fleet.parent_lineage"],
			Lineage:       labels["fleet.lineage"],
			Gen:           labels["fleet.gen"],
			Lane:          labels["fleet.lane"],
			Harness:       labels["fleet.harness"],
			Scope:         labels["fleet.scope"],
			Space:         labels["herdr.space"],
			Lifecycle:     ts.lifecycles[detail.Address],
			DieWithParent: detail.DiesWithParent(),
			State:         detail.State,
			Status:        peerStatus(detail),
			PID:           detail.PID,
		})
	}
	return peers
}

func (s *Server) collectBudgetsFromSnapshot(ctx context.Context, ts *tickSnapshot) []BudgetSnapshot {
	snaps := make([]BudgetSnapshot, 0, len(ts.terms))
	for _, detail := range ts.terms {
		if detail.Labels == nil {
			detail.Labels = map[string]string{}
		}
		if !isFleetPeer(detail) {
			continue
		}
		status := peerStatus(detail)
		s.budgetMu.Lock()
		caps := s.respawnCaps
		s.budgetMu.Unlock()
		res := telemetry.ProbeTerminal(ctx, s.hc, detail, caps, s.getenv)
		key := respawnKey(detail.Labels["fleet.lineage"], detail.Address, detail.Name)
		s.budgetMu.Lock()
		st := s.respawnStates[key]
		s.budgetMu.Unlock()
		snaps = append(snaps, BudgetSnapshot{
			Address:        detail.Address,
			Name:           detail.Name,
			Lineage:        detail.Labels["fleet.lineage"],
			ParentLineage:  detail.Labels["fleet.parent_lineage"],
			Scope:          detail.Labels["fleet.scope"],
			Space:          detail.Labels["herdr.space"],
			Lifecycle:      ts.lifecycles[detail.Address],
			State:          detail.State,
			Status:         status,
			Telemetry:      res,
			PID:            detail.PID,
			NextEligibleAt: st.NextEligibleAt,
			BackoffStep:    st.BackoffStep,
			BusyUntil:      st.BusyUntil,
			BusyReason:     st.BusyReason,
			ReadyFlag:      st.ReadyFlag,
			WarnedAt:       st.WarnedAt,
			LastError:      st.LastError,
			Gen:            detail.Labels["fleet.gen"],
			Lane:           detail.Labels["fleet.lane"],
			Cwd:            detail.Cwd,
			CloseWarnedAt:  st.CloseWarnedAt,
			ReadyToClose:   st.ReadyToClose,
		})
	}
	return snaps
}

func (s *Server) collectBudgets(ctx context.Context) ([]BudgetSnapshot, error) {
	ts, err := s.captureTickSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return s.collectBudgetsFromSnapshot(ctx, ts), nil
}

// CheckBudgets probes live fleet peers and triggers auto-respawn ONLY when
// status is explicitly "idle" or "done" (fail-closed per ADR-0010), applying
// mechanical exponential backoff and bounded busy leases.
func (s *Server) CheckBudgets(ctx context.Context) error {
	if s.hc == nil {
		return nil
	}
	now := s.nowFunc().UTC()
	s.recordHeartbeat(now)
	s.recordLoopTick(loopNameBudget, now)
	s.checkLoopSupervision(now)
	ts, err := s.captureTickSnapshot(ctx)
	if err != nil {
		return err
	}
	snaps := s.collectBudgetsFromSnapshot(ctx, ts)
	s.reapClosedBoundMailboxes(ctx, snaps, ts)
	retiredCache := map[string]map[string]bool{}
	// ADR-0024: evaluate the fail-closed idle-close gate before the respawn
	// loop, so a finished leaf worker is closed rather than respawned.
	s.evaluateIdleClosesWithSnapshot(ctx, snaps, now, ts)
	// Evaluate non-LLM command-tab deadlines separately so fleet.kind=cmd tabs
	// remain excluded from isFleetPeer, LLM budgets, idle-close, and auto-respawn.
	s.checkCmdDeadlines(ts, now)
	// ADR-0018 §4: emit one debounced advisory per edge when a live child stays
	// continuously working (20m) or blocked (15m) past threshold.
	s.checkChildSupervision(snaps, now)
	// ADR-0018 §6: advisory-only mechanical auto-close and orphaned-ask checks.
	s.checkCoordinatorMechAdvisories(snaps, now)
	// Opt-in (IDLE_COORDINATOR_NUDGE=1): emit debounced advisory nudges to live
	// coordinators that stay idle/done with zero live children and pending work.
	s.checkIdleCoordinators(snaps, now)
	// ADR-0018 §3: pop and send debounced advisory mail for the oldest FIFO
	// startqueue entry when its local_tabs/children slot buckets free up.
	// Never auto-spawns inside station.
	s.checkStartQueueDrain(snaps, now)
	for _, snap := range snaps {
		if snap.Address == "" {
			continue
		}
		key := respawnKey(snap.Lineage, snap.Address, snap.Name)
		longTurnHeld, longTurnWhy := s.longTurnHeld(key, snap.Status, now)
		s.maybeNotifyPeerState(snap, key, now)
		// ADR-0014: bound sub-agents and peers with unknown lifecycle (hc get
		// error) are never auto-cycled.
		if snap.Lifecycle == "bound" || snap.Lifecycle == "unknown" {
			continue
		}
		if !snap.Telemetry.NeedsCycle {
			s.resetRespawnOnHealthy(key, now)
			continue
		}
		if s.stateDir != "" && snap.Lineage != "" {
			retired, cached := retiredCache[snap.Lineage]
			if !cached {
				if r, err := lineage.RetiredAddresses(s.stateDir, snap.Lineage); err == nil {
					retired = r
				}
				retiredCache[snap.Lineage] = retired
			}
			if retired[snap.Address] {
				continue
			}
		}

		// Handle busy lease expiry and active leases.
		s.budgetMu.Lock()
		st := s.respawnStates[key]
		changed := false
		if st.BusyUntil != nil && !now.Before(*st.BusyUntil) {
			st.BusyUntil = nil
			st.BusyReason = ""
			st.WarnedAt = nil
			changed = true
		}
		leased := st.BusyUntil != nil && now.Before(*st.BusyUntil)
		if (leased || !isIdleStatus(snap.Status)) && st.IdleSince != nil {
			st.IdleSince = nil
			changed = true
		}
		if changed {
			s.respawnStates[key] = st
			s.saveRespawnStatesLocked()
		}
		s.budgetMu.Unlock()

		if longTurnHeld {
			s.recordAutoCycleHold(snap.Address, key, longTurnWhy)
			continue
		}
		if leased || !isIdleStatus(snap.Status) {
			s.warnOverBudget(snap, key, now)
			s.advanceBackoffIfDue(key, now)
			continue
		}

		s.budgetMu.Lock()
		st = s.respawnStates[key]
		if st.IdleSince == nil {
			t := now
			st.IdleSince = &t
			s.respawnStates[key] = st
			s.saveRespawnStatesLocked()
		}
		idleGraceHold := s.idleGrace > 0 && now.Sub(*st.IdleSince) < s.idleGrace
		deferred := !st.ReadyFlag && st.NextEligibleAt != nil && now.Before(*st.NextEligibleAt)
		s.budgetMu.Unlock()
		if idleGraceHold || deferred {
			continue
		}

		s.tryAutoCycleWithSnapshot(ctx, snap.Address, key, now, snap.PID, snap.ParentLineage, ts)
	}
	return nil
}

// ---- ADR-0024: fail-closed zero-LLM idle-close gate and unified deferral ----

// isIdleCloseAdvisory reports whether m is the station's own idle-close
// advisory. Gate (b) excludes exactly these from the mailbox-emptiness check
// so the advisory mail cannot deadlock the gate it announces.
func isIdleCloseAdvisory(m mail.Message) bool {
	return m.From == "station" &&
		m.Kind == idleCloseAdvisoryKind &&
		strings.HasPrefix(m.Body, idleCloseAdvisoryPrefix)
}

// Idle-close failure backoff (ADR-0024): a failed automatic close is retried
// only after a per-peer exponential delay (base doubled per attempt), capped at
// the max, so a persistently failing close does not retry on every tick.
const (
	idleCloseBackoffBase = time.Minute
	idleCloseBackoffMax  = 30 * time.Minute
)

// idleCloseBackoffDelay returns the delay before close retry attempt step
// (1-based): the base doubled per step, capped at idleCloseBackoffMax.
func idleCloseBackoffDelay(step int) time.Duration {
	if step < 1 {
		step = 1
	}
	d := idleCloseBackoffBase
	for i := 1; i < step && d < idleCloseBackoffMax; i++ {
		d *= 2
	}
	if d > idleCloseBackoffMax {
		d = idleCloseBackoffMax
	}
	return d
}

// evaluateIdleCloses runs the ADR-0024 idle-close gate over live fleet peers.
// Bound sub-agents and unknown-lifecycle peers are never auto-closed.
func (s *Server) evaluateIdleCloses(ctx context.Context, snaps []BudgetSnapshot, now time.Time) {
	s.evaluateIdleClosesWithSnapshot(ctx, snaps, now, nil)
}

func (s *Server) evaluateIdleClosesWithSnapshot(ctx context.Context, snaps []BudgetSnapshot, now time.Time, ts *tickSnapshot) {
	for _, snap := range snaps {
		if snap.Address == "" || snap.Lifecycle == "bound" || snap.Lifecycle == "unknown" {
			continue
		}
		key := respawnKey(snap.Lineage, snap.Address, snap.Name)
		if key == "" {
			continue
		}
		s.evaluateIdleCloseWithSnapshot(ctx, snap, key, now, ts)
	}
}

// evaluateIdleClose applies the gate to one candidate and, when eligible,
// emits the one-shot advisory and then the automatic close.
func (s *Server) evaluateIdleClose(ctx context.Context, snap BudgetSnapshot, key string, now time.Time) {
	s.evaluateIdleCloseWithSnapshot(ctx, snap, key, now, nil)
}

func (s *Server) evaluateIdleCloseWithSnapshot(ctx context.Context, snap BudgetSnapshot, key string, now time.Time, ts *tickSnapshot) {
	idle := isIdleStatus(snap.Status)
	gen := strings.TrimSpace(snap.Gen)

	s.budgetMu.Lock()
	st := s.respawnStates[key]
	changed := false
	// (e) lease expiry: while still idle, re-arm both the ADR-0010 respawn
	// warning and the ADR-0024 close advisory.
	if st.BusyUntil != nil && !now.Before(*st.BusyUntil) {
		st.BusyUntil = nil
		st.BusyReason = ""
		st.WarnedAt = nil
		st.CloseWarnedAt = nil
		st.CloseBackoffUntil = nil
		st.CloseBackoffStep = 0
		changed = true
	}
	// Close-failure backoff expiry: the dwell has long since elapsed, so let
	// the close retry on this and later ticks. CloseBackoffStep persists so
	// the delay keeps escalating across retries until a close succeeds.
	if st.CloseBackoffUntil != nil && !now.Before(*st.CloseBackoffUntil) {
		st.CloseBackoffUntil = nil
		changed = true
	}
	// Generation rotation re-arms the advisory.
	if last := s.closeLastGen[key]; last != "" && gen != "" && last != gen && st.CloseWarnedAt != nil {
		st.CloseWarnedAt = nil
		changed = true
	}
	if gen != "" {
		s.closeLastGen[key] = gen
	}
	// Returning to working re-arms the advisory.
	if !idle && strings.EqualFold(strings.TrimSpace(snap.Status), "working") && st.CloseWarnedAt != nil {
		st.CloseWarnedAt = nil
		st.CloseBackoffUntil = nil
		st.CloseBackoffStep = 0
		changed = true
	}
	if !idle {
		delete(s.closeIdleSince, key)
	} else if _, ok := s.closeIdleSince[key]; !ok {
		s.closeIdleSince[key] = now
	}
	idleSince := s.closeIdleSince[key]
	if changed {
		s.respawnStates[key] = st
		s.saveRespawnStatesLocked()
	}
	leased := st.BusyUntil != nil && now.Before(*st.BusyUntil)
	backedOff := st.CloseBackoffUntil != nil && now.Before(*st.CloseBackoffUntil)
	ready := st.ReadyToClose
	idleCloseGrace := s.idleCloseGrace
	s.budgetMu.Unlock()

	if leased || backedOff || !idle {
		return
	}

	// (a) explicit idle status held past grace; ready_to_close bypasses the
	// grace wait only, never gate (b)-(f).
	if !ready && now.Sub(idleSince) < idleCloseGrace {
		return
	}

	ok, _ := s.idleCloseGateWithSnapshot(ctx, snap, key, st, ts)
	if !ok {
		return
	}

	s.budgetMu.Lock()
	st = s.respawnStates[key]
	if st.CloseWarnedAt == nil {
		// (F3 fail-closed) append the advisory before stamping
		// close_warned_at: if the append fails, the session was never given
		// its one guaranteed chance to defer, so neither stamp the warning
		// nor allow the close to fire on this or any later tick until the
		// advisory is durably in the mailbox.
		s.budgetMu.Unlock()
		if err := s.sendIdleCloseAdvisory(key); err != nil {
			return
		}
		s.budgetMu.Lock()
		st = s.respawnStates[key]
		if st.CloseWarnedAt == nil {
			ts := now
			st.CloseWarnedAt = &ts
			s.respawnStates[key] = st
			s.saveRespawnStatesLocked()
		}
		s.budgetMu.Unlock()
		return
	}
	warned := *st.CloseWarnedAt
	s.budgetMu.Unlock()

	// ready_to_close bypasses the post-advisory dwell; otherwise wait one more
	// grace period so the session has a guaranteed chance to run fleet busy.
	if !ready && now.Sub(warned) < idleCloseGrace {
		return
	}

	// (F1 fail-closed) idleCloseGate performs network calls (hc.List plus a
	// hc.Get per unclassifiable terminal), so its inputs can go stale. A
	// 'fleet busy' issued, a ready_to_close retraction, or a report appended
	// while the gate runs must block the close at the end of this tick.
	s.budgetMu.Lock()
	st = s.respawnStates[key]
	busyNow := st.BusyUntil != nil
	readyNow := st.ReadyToClose
	s.budgetMu.Unlock()
	if busyNow || (ready && !readyNow) {
		return
	}
	if !s.idleMailboxEmpty(key) {
		return
	}

	if err := s.closeFunc(ctx, snap.Address); err != nil {
		s.budgetMu.Lock()
		st := s.respawnStates[key]
		st.LastError = truncateLastError("idle-close: " + err.Error())
		// (F4) bounded per-peer backoff: a failing close (missing terminal,
		// hc error) must not be retried on every budget tick once the dwell
		// has elapsed.
		step := st.CloseBackoffStep + 1
		until := now.Add(idleCloseBackoffDelay(step))
		st.CloseBackoffStep = step
		st.CloseBackoffUntil = &until
		s.respawnStates[key] = st
		s.saveRespawnStatesLocked()
		s.budgetMu.Unlock()
		return
	}
	s.budgetMu.Lock()
	delete(s.closeIdleSince, key)
	delete(s.closeLastGen, key)
	s.respawnStates[key] = RespawnState{}
	s.saveRespawnStatesLocked()
	s.budgetMu.Unlock()
}

// sendIdleCloseAdvisory appends the one-shot idle-close advisory to the peer's
// mailbox. An error means the advisory was NOT delivered; the caller must fail
// closed (no close_warned_at stamp, no close) so the session keeps its one
// guaranteed chance to defer.
func (s *Server) sendIdleCloseAdvisory(key string) error {
	if s.stateDir == "" {
		return errors.New("idle-close: state dir unset; advisory unverifiable")
	}
	if _, err := mail.Append(s.stateDir, key, mail.Message{
		From: "station",
		To:   key,
		Kind: idleCloseAdvisoryKind,
		Body: idleCloseAdvisoryPrefix +
			" this leaf is close-eligible (idle past grace, empty mailbox, no live children, no open TODOs). " +
			"Run 'fleet busy --ttl 10m --reason \"...\"' to defer close, or 'fleet ready-to-close' when the final " +
			"report is sent and durable context is recorded.",
	}); err != nil {
		return fmt.Errorf("idle-close: append advisory: %w", err)
	}
	s.triggerMailNotify()
	return nil
}

// idleMailboxEmpty reports gate (b): the peer's mailbox holds no unacked
// non-advisory items. An empty or unreadable mailbox fails closed (false).
func (s *Server) idleMailboxEmpty(key string) bool {
	if strings.TrimSpace(s.stateDir) == "" {
		return false
	}
	msgs, err := mail.Inbox(s.stateDir, key, true)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if isIdleCloseAdvisory(m) {
			continue
		}
		return false
	}
	return true
}

// idleCloseGate evaluates ADR-0024 conditions (b)-(f) plus the (e) lease. The
// caller enforces (a)'s explicit idle status and grace. Any unknown, missing,
// ambiguous, or unreadable input fails closed with a reason string.
func (s *Server) idleCloseGate(ctx context.Context, snap BudgetSnapshot, key string, st RespawnState) (bool, string) {
	return s.idleCloseGateWithSnapshot(ctx, snap, key, st, nil)
}

func (s *Server) idleCloseGateWithSnapshot(ctx context.Context, snap BudgetSnapshot, key string, st RespawnState, ts *tickSnapshot) (bool, string) {
	// (e) no active deferral lease.
	if st.BusyUntil != nil {
		return false, "lease-active"
	}

	// (b) empty mailbox (unread/pending items; ADR-0022 two-phase included).
	if !s.idleMailboxEmpty(key) {
		return false, "mailbox-not-empty-or-unverifiable"
	}

	// (c) zero live children; inspection errors fail closed.
	if s.hasLiveChildrenWithSnapshot(ctx, snap.Address, key, ts) {
		return false, "live-children-or-unverifiable"
	}

	// (d) zero open TODOs: bridge note must exist, be readable, and carry no
	// unchecked task; the peer's git worktree must be clean.
	content, _, err := bridge.Read(s.stateDir, key)
	if err != nil {
		return false, "bridge-missing-or-unreadable"
	}
	if strings.Contains(content, "- [ ]") {
		return false, "bridge-open-todos"
	}
	if s.worktreeDirty == nil {
		return false, "worktree-unverifiable"
	}
	dirty, err := s.worktreeDirty(snap.Cwd)
	if err != nil {
		return false, "worktree-state-unknown"
	}
	if dirty {
		return false, "dirty-worktree"
	}

	// (f) role/depth guard: never auto-close gen 0 or fleet-orchestrator.
	if strings.EqualFold(strings.TrimSpace(snap.Lane), "fleet-orchestrator") {
		return false, "orchestrator-role"
	}
	genNum, err := strconv.Atoi(strings.TrimSpace(snap.Gen))
	if err != nil || genNum <= 0 {
		return false, "gen-guard"
	}
	return true, ""
}

// hasLiveChildren reports whether any live terminal resolves to the candidate
// as parent (direct parent or fleet.parent_lineage), per ADR-0024 gate (c).
// Unverifiable terminals fail closed (true).
func (s *Server) hasLiveChildren(ctx context.Context, ownerAddr, ownerKey string) bool {
	return s.hasLiveChildrenWithSnapshot(ctx, ownerAddr, ownerKey, nil)
}

func (s *Server) hasLiveChildrenWithSnapshot(ctx context.Context, ownerAddr, ownerKey string, ts *tickSnapshot) bool {
	if s.hc == nil || ownerAddr == "" {
		return true
	}
	var terms []hc.Terminal
	if ts != nil {
		terms = ts.terms
	} else {
		var err error
		terms, err = s.hc.List(ctx, false)
		if err != nil {
			return true
		}
	}
	for _, t := range terms {
		if t.Address == ownerAddr {
			continue
		}
		detail := t
		if detail.Labels == nil {
			detail.Labels = map[string]string{}
		}
		if detail.Parent == "" || detail.Labels["fleet.parent_lineage"] == "" {
			if ts != nil {
				if ts.getErr[t.Address] != nil {
					// Cannot classify this terminal; assume a live child.
					return true
				}
			} else {
				full, _, getErr := s.hc.Get(ctx, t.Address)
				if getErr != nil {
					// Cannot classify this terminal; assume a live child.
					return true
				}
				detail = full
				if detail.Labels == nil {
					detail.Labels = map[string]string{}
				}
			}
		}
		if detail.Parent == ownerAddr {
			return true
		}
		if pl := detail.Labels["fleet.parent_lineage"]; pl != "" && ownerKey != "" && pl == ownerKey {
			return true
		}
	}
	return false
}

func (s *Server) resetRespawnOnHealthy(key string, now time.Time) {
	s.budgetMu.Lock()
	defer s.budgetMu.Unlock()
	st, ok := s.respawnStates[key]
	if !ok {
		return
	}
	changed := false
	if st.BackoffStep != 0 || st.NextEligibleAt != nil || st.WarnedAt != nil || st.IdleSince != nil || st.LastError != "" {
		st.BackoffStep = 0
		st.NextEligibleAt = nil
		st.WarnedAt = nil
		st.IdleSince = nil
		st.LastError = ""
		changed = true
	}
	if st.BusyUntil != nil && !now.Before(*st.BusyUntil) {
		st.BusyUntil = nil
		st.BusyReason = ""
		changed = true
	}
	if changed {
		s.respawnStates[key] = st
		s.saveRespawnStatesLocked()
	}
}

func (s *Server) advanceBackoffIfDue(key string, now time.Time) {
	s.budgetMu.Lock()
	defer s.budgetMu.Unlock()
	st := s.respawnStates[key]
	if st.NextEligibleAt != nil && now.Before(*st.NextEligibleAt) {
		return
	}
	next := now.Add(backoffDuration(st.BackoffStep))
	st.NextEligibleAt = &next
	st.BackoffStep++
	s.respawnStates[key] = st
	s.saveRespawnStatesLocked()
}

func (s *Server) warnOverBudget(snap BudgetSnapshot, key string, now time.Time) {
	s.budgetMu.Lock()
	st := s.respawnStates[key]
	if st.WarnedAt != nil {
		s.budgetMu.Unlock()
		return
	}
	ts := now
	st.WarnedAt = &ts
	s.respawnStates[key] = st
	s.saveRespawnStatesLocked()
	s.budgetMu.Unlock()

	if s.stateDir == "" {
		return
	}
	// B3 budget-mail cooldown: the WarnedAt latch is reset by
	// resetRespawnOnHealthy whenever telemetry swings back to healthy, so
	// telemetry oscillation (NeedsCycle T->F->T) re-arms the latch and appends
	// a NEW "context budget exceeded" mail on every over-budget tick — 42
	// mails over ~10 minutes observed (incident 2026-12-24). The mailbox is
	// the durable record of what was actually sent and is NOT reset by
	// telemetry oscillation, so it is the right vantage: if an unacked
	// budget-exceeded mail from station already exists within the cooldown
	// window, skip the append (the latch stays armed) so oscillation cannot
	// spam duplicate context-budget mails. Fail open for notification: an
	// unreadable mailbox returns false (Append fires) so a storm guard
	// failure never silently suppresses a real over-budget notice.
	if s.hasRecentBudgetMail(key, now, DefaultBudgetMailCooldown) {
		return
	}
	cur, lim, metric := snap.Telemetry.Tokens, snap.Telemetry.Threshold, telemetry.ReasonTokens
	switch snap.Telemetry.Reason {
	case telemetry.ReasonTurns:
		cur, lim, metric = snap.Telemetry.Turns, snap.Telemetry.TurnsThreshold, telemetry.ReasonTurns
	case telemetry.ReasonSteps:
		cur, lim, metric = snap.Telemetry.Steps, snap.Telemetry.StepsThreshold, telemetry.ReasonSteps
	}
	body := fmt.Sprintf(
		"context budget exceeded (%d/%d %s); run 'fleet ready-to-cycle' when at a safe boundary or 'fleet busy --ttl 10m --reason \"...\"' to defer respawn",
		cur,
		lim,
		metric,
	)
	if _, err := mail.Append(s.stateDir, key, mail.Message{
		From: "station",
		To:   key,
		Body: body,
	}); err == nil {
		s.triggerMailNotify()
	}
}

// DefaultBudgetMailCooldown bounds duplicate "context budget exceeded"
// mails to one per window even under telemetry oscillation. The cooldown
// (5m) exceeds budgetInterval (15s) so at most one mail fires per 5 minutes.
const DefaultBudgetMailCooldown = 5 * time.Minute

// hasRecentBudgetMail reports an unacked station mail whose body starts with
// the budget-exceeded prefix and whose CreatedAt is within cooldown. The
// mailbox is the durable record of what was actually sent (it is not reset by
// telemetry oscillation, unlike the in-memory WarnedAt latch), so it is the
// right vantage for the storm guard. An unreadable mailbox or unparseable
// timestamp returns false (fail open for notification — the storm guard only
// suppresses when it can confirm a recent prior mail, never silently).
func (s *Server) hasRecentBudgetMail(key string, now time.Time, cooldown time.Duration) bool {
	if strings.TrimSpace(s.stateDir) == "" || strings.TrimSpace(key) == "" {
		return false
	}
	msgs, err := mail.Inbox(s.stateDir, key, true) // unread only
	if err != nil {
		return false
	}
	cutoff := now.Add(-cooldown)
	for _, m := range msgs {
		if m.Acked {
			continue
		}
		if m.From != "station" {
			continue
		}
		if !strings.HasPrefix(m.Body, "context budget exceeded") {
			continue
		}
		ts, perr := time.Parse(time.RFC3339, m.CreatedAt)
		if perr != nil {
			continue // unparseable => not a dedup hit
		}
		if ts.After(cutoff) {
			return true
		}
	}
	return false
}

func (s *Server) hasLiveBoundChildren(ctx context.Context, ownerAddr string) bool {
	return s.hasLiveBoundChildrenWithSnapshot(ctx, ownerAddr, nil)
}

func (s *Server) hasLiveBoundChildrenWithSnapshot(ctx context.Context, ownerAddr string, ts *tickSnapshot) bool {
	// ADR-0014 review F1: every unverifiable path fails CLOSED (reports live
	// bound children and defers the auto-cycle) instead of failing open.
	if s.hc == nil || ownerAddr == "" {
		return true
	}
	var terms []hc.Terminal
	if ts != nil {
		terms = ts.terms
	} else {
		var err error
		terms, err = s.hc.List(ctx, false)
		if err != nil {
			return true
		}
	}
	for _, t := range terms {
		if t.Address == ownerAddr {
			continue
		}
		detail := t
		if detail.Parent == "" || (detail.Parent == ownerAddr && detail.Labels["fleet.lifecycle"] == "") {
			if ts != nil {
				if ts.getErr[t.Address] != nil {
					// Cannot classify this child; assume a live bound child.
					return true
				}
			} else {
				full, _, getErr := s.hc.Get(ctx, t.Address)
				if getErr != nil {
					// Cannot classify this child; assume a live bound child.
					return true
				}
				detail = full
			}
		}
		lc := DeriveLifecycle(detail.Labels, detail.DiesWithParent())
		if ts != nil {
			if cached, ok := ts.lifecycles[t.Address]; ok && cached != "" {
				lc = cached
			}
		}
		if detail.Parent == ownerAddr && lc == "bound" {
			return true
		}
	}
	return false
}

// reapClosedBoundMailboxes prunes ephemeral mailboxes for bound sub-agents
// that are no longer live (ADR-0014 §4).
func (s *Server) reapClosedBoundMailboxes(ctx context.Context, liveSnaps []BudgetSnapshot, ts *tickSnapshot) {
	if s.stateDir == "" || s.hc == nil {
		return
	}
	liveBound := map[string]bool{}
	for _, snap := range liveSnaps {
		if snap.Lifecycle == "bound" && snap.Lineage != "" {
			liveBound[snap.Lineage] = true
		}
	}
	allTerms, err := s.hc.List(ctx, true)
	if err != nil {
		return
	}
	for _, t := range allTerms {
		if strings.EqualFold(t.State, "live") {
			continue
		}
		detail := t
		getFailed := false
		if ts != nil {
			if cached, ok := ts.byAddr[t.Address]; ok {
				detail = cached
				getFailed = ts.getErr[t.Address] != nil
			} else if detail.Labels["fleet.lifecycle"] == "" && t.Address != "" {
				if full, _, getErr := s.hc.Get(ctx, t.Address); getErr == nil {
					detail = full
				} else {
					getFailed = true
				}
			}
		} else if detail.Labels["fleet.lifecycle"] == "" && t.Address != "" {
			if full, _, getErr := s.hc.Get(ctx, t.Address); getErr == nil {
				detail = full
			} else {
				getFailed = true
			}
		}
		if getFailed && detail.Labels["fleet.lifecycle"] == "" && !detail.DiesWithParent() {
			continue
		}
		if DeriveLifecycle(detail.Labels, detail.DiesWithParent()) != "bound" {
			continue
		}
		lin := detail.Labels["fleet.lineage"]
		if lin == "" {
			lin = detail.Name
		}
		if lin == "" || liveBound[lin] {
			continue
		}
		_ = mail.Remove(s.stateDir, lin)
	}
}

func (s *Server) canStartAutoCycle(ctx context.Context, addr, key string, now time.Time, pid int, ts *tickSnapshot) (bool, bool, string) {
	// ADR-0014 §3: dedicated pre-check for live bound children skips
	// auto-cycling without incrementing ADR-0010 respawn backoff. Fails
	// closed (defers the cycle) when verification is impossible.
	if s.hasLiveBoundChildrenWithSnapshot(ctx, addr, ts) {
		return false, false, "live_bound_children"
	}
	// Active work hold: a resting tab running a non-trivial tool subprocess
	// is never auto-cycled. A probe without a process view (error or
	// NoProcessView) cannot verify activity and defers to the status-based
	// gate above rather than disabling auto-respawn outright.
	if s.workProbe != nil && pid > 0 {
		if res, err := s.workProbe.Probe(pid); err == nil && res == WorkRunning {
			reason := fmt.Sprintf("held: active tool subprocess (pid %d)", pid)
			s.recordAutoCycleHold(addr, key, reason)
			return false, false, reason
		}
	}
	// ADR-0016 mail_in_flight hold: a ring delivered to or a new unread
	// message appended for the lineage within the last window means mail is
	// mid-delivery; respawning now would strand it. An unverifiable mailbox
	// holds fail-closed.
	if held, why := s.mailInFlight(key, now); held {
		s.recordAutoCycleHold(addr, key, why)
		return false, false, why
	}
	// ADR-0016 send_in_flight hold: an active send within
	// DefaultSendInFlightWindow holds auto-respawn so a replacement cannot
	// interrupt an in-progress delivery.
	if held, why := s.sendInFlightHeld(key, now); held {
		s.recordAutoCycleHold(addr, key, why)
		return false, false, why
	}
	// ADR-0016 long_turn hold: if the key is tracked in a continuous working
	// turn at or past threshold, hold without advancing backoff.
	if held, why := s.longTurnHeldIfActive(key, now); held {
		s.recordAutoCycleHold(addr, key, why)
		return false, false, why
	}
	// ADR-0028 §3: when BUDGET_AWARE_HEURISTIC=enforce, defer auto-cycling on
	// provider_budget_exhausted:<provider> without advancing backoff or
	// tripping StormGuard. Default off and shadow modes are unaffected.
	if why := s.providerBudgetHold(ctx, addr, now, ts); why != "" {
		s.recordAutoCycleHold(addr, key, why)
		return false, false, why
	}
	// Storm guard: a lineage that hit the sliding-window respawn limit is
	// stopped and never auto-expires until an explicit ClearStorm waiver.
	if s.storm != nil && !s.storm.Allow(key) {
		return false, false, "storm_stopped"
	}
	s.budgetMu.Lock()
	if s.cycleInFlight[key] {
		s.budgetMu.Unlock()
		return false, true, "cycle_in_flight"
	}
	s.cycleInFlight[key] = true
	s.budgetMu.Unlock()
	return true, false, ""
}

func (s *Server) runAutoCycle(ctx context.Context, addr, key string, now time.Time, parentLineage string) {
	err := s.cycleFunc(ctx, addr)
	if s.storm != nil {
		s.storm.Record(key, now)
		if !s.storm.Allow(key) {
			// The lineage just tripped the storm guard (it was allowed
			// above), so this is the one transition: emit the one-shot
			// notice to the parent lineage, else the lineage's own mailbox.
			s.notifyStormTripped(key, parentLineage)
		}
	}

	s.budgetMu.Lock()
	defer s.budgetMu.Unlock()
	delete(s.cycleInFlight, key)
	if err == nil {
		s.respawnStates[key] = RespawnState{}
		s.saveRespawnStatesLocked()
		return
	}
	st := s.respawnStates[key]
	next := now.Add(backoffDuration(st.BackoffStep))
	st.NextEligibleAt = &next
	st.BackoffStep++
	st.ReadyFlag = false
	st.LastError = truncateLastError(err.Error())
	s.respawnStates[key] = st
	s.saveRespawnStatesLocked()
}

func (s *Server) tryAutoCycle(ctx context.Context, addr, key string, now time.Time, pid int, parentLineage string) {
	s.tryAutoCycleWithSnapshot(ctx, addr, key, now, pid, parentLineage, nil)
}

func (s *Server) tryAutoCycleWithSnapshot(ctx context.Context, addr, key string, now time.Time, pid int, parentLineage string, ts *tickSnapshot) {
	ok, _, _ := s.canStartAutoCycle(ctx, addr, key, now, pid, ts)
	if !ok {
		return
	}
	s.runAutoCycle(ctx, addr, key, now, parentLineage)
}

func (s *Server) startAutoCycleAsync(ctx context.Context, addr, key string, now time.Time, pid int, parentLineage string, ts *tickSnapshot) (launched bool, inFlight bool, reason string) {
	ok, inFlight, reason := s.canStartAutoCycle(ctx, addr, key, now, pid, ts)
	if !ok {
		return false, inFlight, reason
	}
	s.budgetMu.Lock()
	bgCtx := s.serverCtx
	s.budgetMu.Unlock()
	if bgCtx == nil {
		bgCtx = context.Background()
	}
	go s.runAutoCycle(bgCtx, addr, key, now, parentLineage)
	return true, false, ""
}

// recordAutoCycleHold stamps a hold reason into the lineage's respawn state
// and echoes it to stderr, without advancing ADR-0010 respawn backoff.
func (s *Server) recordAutoCycleHold(addr, key, reason string) {
	s.budgetMu.Lock()
	st := s.respawnStates[key]
	st.LastError = truncateLastError(reason)
	s.respawnStates[key] = st
	s.saveRespawnStatesLocked()
	s.budgetMu.Unlock()
	_, _ = fmt.Fprintf(os.Stderr, "station: auto-cycle %s (%s) %s\n", addr, key, reason)
}

// noteMailRing records that a mail notice was just delivered (rung) to the
// lineage key, arming the ADR-0016 mail_in_flight hold.
func (s *Server) noteMailRing(key string, at time.Time) {
	if strings.TrimSpace(key) == "" {
		return
	}
	s.budgetMu.Lock()
	s.mailRings[key] = at
	s.budgetMu.Unlock()
}

// noteSendInFlight records that a send to the lineage key started at at,
// arming the ADR-0016 send_in_flight hold.
func (s *Server) noteSendInFlight(key string, at time.Time) {
	if strings.TrimSpace(key) == "" {
		return
	}
	s.budgetMu.Lock()
	if s.sendInFlight == nil {
		s.sendInFlight = map[string]time.Time{}
	}
	s.sendInFlight[key] = at
	s.budgetMu.Unlock()
}

// sendInFlightHeld reports the ADR-0016 send_in_flight hold for key using
// CheckSendInFlightAt.
func (s *Server) sendInFlightHeld(key string, now time.Time) (bool, string) {
	s.budgetMu.Lock()
	lastSend, ok := s.sendInFlight[key]
	s.budgetMu.Unlock()
	if !ok {
		return false, ""
	}
	return CheckSendInFlightAt(lastSend, now, DefaultSendInFlightWindow)
}

// longTurnHeld updates and queries the ADR-0016 LongTurnTracker for key.
func (s *Server) longTurnHeld(key, status string, now time.Time) (bool, string) {
	s.budgetMu.Lock()
	if s.longTurnTracker == nil {
		s.longTurnTracker = NewLongTurnTracker(DefaultLongTurnThreshold)
	}
	held, why := s.longTurnTracker.Observe(key, status, now)
	s.budgetMu.Unlock()
	return held, why
}

// longTurnHeldIfActive checks whether key currently has an active tracked
// working turn at or past the long_turn threshold without mutating state.
func (s *Server) longTurnHeldIfActive(key string, now time.Time) (bool, string) {
	s.budgetMu.Lock()
	t := s.longTurnTracker
	if t == nil {
		s.budgetMu.Unlock()
		return false, ""
	}
	start, ok := t.startedAt[key]
	threshold := t.threshold
	s.budgetMu.Unlock()
	if !ok {
		return false, ""
	}
	return CheckLongTurn("working", start, now, threshold)
}

// mailInFlight reports the ADR-0016 mail_in_flight hold: a ring delivered to
// the lineage, or an unacked message created for it, within the last
// DefaultMailInFlightWindow. An unreadable mailbox or an unreadable message
// timestamp holds fail-closed.
func (s *Server) mailInFlight(key string, now time.Time) (bool, string) {
	s.budgetMu.Lock()
	lastRing, hasRing := s.mailRings[key]
	s.budgetMu.Unlock()
	if hasRing && !lastRing.IsZero() {
		if d := now.Sub(lastRing); d >= 0 && d < DefaultMailInFlightWindow {
			return true, fmt.Sprintf("held: mail_in_flight (ring %s ago)", d.Truncate(time.Second))
		}
	}
	if strings.TrimSpace(s.stateDir) == "" {
		return false, ""
	}
	msgs, err := mail.Inbox(s.stateDir, key, true)
	if err != nil {
		return true, "held: mail_in_flight (mailbox unverifiable)"
	}
	for _, m := range msgs {
		ts, perr := time.Parse(time.RFC3339, m.CreatedAt)
		if perr != nil {
			return true, "held: mail_in_flight (unreadable message timestamp)"
		}
		if d := now.Sub(ts); d >= 0 && d < DefaultMailInFlightWindow {
			return true, fmt.Sprintf("held: mail_in_flight (new mail %s ago id=%s)", d.Truncate(time.Second), m.ID)
		}
	}
	return false, ""
}

// notifyStormTripped sends the ADR-0016 one-shot storm notice: to the parent
// lineage when known, else to the lineage's own mailbox. The body names the
// clear command. Delivery failure is reported on stderr, never fatal: the
// storm latch itself is already durable in storm.json.
func (s *Server) notifyStormTripped(key, parentLineage string) {
	if strings.TrimSpace(s.stateDir) == "" {
		return
	}
	target := strings.TrimSpace(parentLineage)
	if target == "" {
		target = key
	}
	body := fmt.Sprintf(
		"respawn storm: lineage %s hit the storm limit (%d respawns in %s); auto-respawn is stopped for this lineage until a person runs 'fleet cycle --clear %s'",
		key, DefaultStormLimit, DefaultStormWindow, key,
	)
	if _, err := mail.Append(s.stateDir, target, mail.Message{
		From: "station",
		To:   target,
		Kind: systemNoticeKind,
		Body: body,
	}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "station: storm notice to %s failed: %v\n", target, err)
		return
	}
	s.triggerMailNotify()
}

// canDeliverStatus reports whether delivery may ring a peer in status.
// Peers that are working, blocked, error, unknown, or missing status are
// skipped so queued notices wait until the terminal is ready.
func canDeliverStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "working", "blocked", "error", "unknown", "":
		return false
	default:
		return true
	}
}

// mailTriageState computes the ShouldRingKind inputs for lineageKey given its
// mailbox snapshot msgs and the current time now. Caller must hold s.mu.
func (s *Server) mailTriageState(lineageKey string, msgs []mail.Message, now time.Time) (subtreeQuiet, digestDue bool) {
	subtreeQuiet = true
	for _, m := range msgs {
		if m.Acked || !mail.IsDue(m, now) {
			continue
		}
		k := normalizeKind(m.Kind)
		if k != "status" && k != "done" {
			subtreeQuiet = false
			break
		}
	}
	last := s.lastDigest[lineageKey]
	digestDue = !last.IsZero() && !now.Before(last.Add(s.digestInterval))
	return subtreeQuiet, digestDue
}

// shouldWake gates parent wake-up notifications for blocked/error states so
// repeated spinner/permission ticks on the same terminal only wake once per
// state edge or debounce window. Non-alert states clear the tracked state so
// the next transition back into blocked/error wakes immediately.
func (s *Server) shouldWake(key, status string, now time.Time) bool {
	norm := strings.ToLower(strings.TrimSpace(status))
	s.budgetMu.Lock()
	defer s.budgetMu.Unlock()
	if norm != "blocked" && norm != "error" {
		delete(s.wakeStates, key)
		return false
	}
	prev, ok := s.wakeStates[key]
	if !ok || prev.lastState != norm {
		s.wakeStates[key] = wakeTrack{lastState: norm, lastWake: now}
		return true
	}
	if now.Sub(prev.lastWake) >= s.wakeDebounceWindow {
		s.wakeStates[key] = wakeTrack{lastState: norm, lastWake: now}
		return true
	}
	return false
}

// wakeAbsentStates are the terminal states proving a peer is not live
// (ADR-0029 §1.3): an exited/closed/absent terminal cannot act on a wake
// notice, so notifying its parent would raise a ghost alert. Unknown and
// empty are deliberately absent from this set — a state the probe could not
// determine must never silence a blocked/error alert (fail open).
var wakeAbsentStates = map[string]struct{}{
	"exited": {},
	"closed": {},
	"absent": {},
}

// peerAbsentForWake reports whether snap proves the peer cannot act on a
// wake notice: its terminal state is explicitly non-live, or its address was
// retired by a later lineage cycle (a replacement owns the address). Errors
// reading lineage history fail open — an unreadable record must not silence
// a real peer's alert (ADR-0029 §1.3).
func (s *Server) peerAbsentForWake(snap BudgetSnapshot) bool {
	if _, gone := wakeAbsentStates[strings.ToLower(strings.TrimSpace(snap.State))]; gone {
		return true
	}
	addr := strings.TrimSpace(snap.Address)
	lineageID := strings.TrimSpace(snap.Lineage)
	if addr == "" || lineageID == "" || strings.TrimSpace(s.stateDir) == "" {
		return false
	}
	retired, err := lineage.RetiredAddresses(s.stateDir, lineageID)
	if err != nil {
		return false
	}
	return retired[addr]
}

// checkCmdDeadlines emits one debounced system advisory mail to
// fleet.parent_lineage when a live fleet.kind=cmd tab reaches or passes its
// fleet.deadline_ms label. It never closes or respawns the tab, and stays
// outside isFleetPeer so cmd tabs remain excluded from LLM budgets, idle-close,
// and auto-respawn.
func (s *Server) checkCmdDeadlines(ts *tickSnapshot, now time.Time) {
	if ts == nil {
		return
	}
	nowMs := now.UnixMilli()
	seen := make(map[string]bool, len(ts.terms))
	type notice struct {
		addr      string
		name      string
		parentLin string
		deadline  int64
	}
	var pending []notice

	s.budgetMu.Lock()
	if s.cmdDeadlineWarned == nil {
		s.cmdDeadlineWarned = map[string]int64{}
	}
	for _, detail := range ts.terms {
		addr := strings.TrimSpace(detail.Address)
		if addr == "" {
			continue
		}
		if detail.State != "" && detail.State != "live" {
			continue
		}
		if detail.Labels["fleet.kind"] != "cmd" {
			continue
		}
		seen[addr] = true
		parentLin := strings.TrimSpace(detail.Labels["fleet.parent_lineage"])
		if parentLin == "" {
			continue
		}
		rawDeadline := strings.TrimSpace(detail.Labels["fleet.deadline_ms"])
		if rawDeadline == "" {
			continue
		}
		deadlineMs, err := strconv.ParseInt(rawDeadline, 10, 64)
		if err != nil || deadlineMs <= 0 || nowMs < deadlineMs {
			continue
		}
		if warned, ok := s.cmdDeadlineWarned[addr]; ok && warned == deadlineMs {
			continue
		}
		pending = append(pending, notice{
			addr:      addr,
			name:      strings.TrimSpace(detail.Name),
			parentLin: parentLin,
			deadline:  deadlineMs,
		})
	}
	for addr := range s.cmdDeadlineWarned {
		if !seen[addr] {
			delete(s.cmdDeadlineWarned, addr)
		}
	}
	s.budgetMu.Unlock()

	if len(pending) == 0 || strings.TrimSpace(s.stateDir) == "" {
		return
	}
	notified := false
	for _, n := range pending {
		label := n.addr
		if n.name != "" {
			label = fmt.Sprintf("%s (%s)", n.name, n.addr)
		}
		body := fmt.Sprintf("cmd tab %s exceeded deadline (fleet.deadline_ms=%d)", label, n.deadline)
		if _, err := mail.Append(s.stateDir, n.parentLin, mail.Message{
			From:    "station",
			To:      n.parentLin,
			Kind:    systemNoticeKind,
			Body:    body,
			PeerRef: n.addr,
		}); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "station: cmd deadline advisory for %s to %s failed: %v\n", n.addr, n.parentLin, err)
			continue
		}
		s.budgetMu.Lock()
		s.cmdDeadlineWarned[n.addr] = n.deadline
		s.budgetMu.Unlock()
		notified = true
	}
	if notified {
		s.triggerMailNotify()
	}
}

// checkCoordinatorMechAdvisories evaluates ADR-0018 §6 mechanical auto-close
// and orphaned-ask helpers in advisory/log-only mode during CheckBudgets. It
// never closes terminals or mutates mail.
func (s *Server) checkCoordinatorMechAdvisories(snaps []BudgetSnapshot, now time.Time) {
	candidates := make([]ChildCloseCandidate, 0, len(snaps))
	liveAddrs := make(map[string]bool, len(snaps))
	lineages := make(map[string]bool, len(snaps))

	s.budgetMu.Lock()
	for _, snap := range snaps {
		if snap.Address == "" {
			continue
		}
		if !s.peerAbsentForWake(snap) {
			liveAddrs[snap.Address] = true
		}
		if lin := strings.TrimSpace(snap.Lineage); lin != "" {
			lineages[lin] = true
		}
		if parent := strings.TrimSpace(snap.ParentLineage); parent != "" {
			lineages[parent] = true
		}
		key := respawnKey(snap.Lineage, snap.Address, snap.Name)
		st := s.respawnStates[key]
		keepHeld := st.BusyUntil != nil && now.Before(*st.BusyUntil)
		reported := strings.EqualFold(strings.TrimSpace(snap.Status), "done")
		candidates = append(candidates, ChildCloseCandidate{
			Addr:          snap.Address,
			Name:          snap.Name,
			ParentLineage: snap.ParentLineage,
			State:         snap.State,
			Status:        snap.Status,
			Reported:      reported,
			KeepHeld:      keepHeld,
		})
	}
	s.budgetMu.Unlock()

	for _, d := range EligibleAutoClose(candidates) {
		_, _ = fmt.Fprintf(os.Stderr, "station: advisory auto-close eligible %s (%s): %s\n", d.Addr, d.Name, d.Reason)
	}

	if strings.TrimSpace(s.stateDir) == "" {
		return
	}
	var asks []AskEntry
	for lin := range lineages {
		msgs, err := mail.Inbox(s.stateDir, lin, true)
		if err != nil {
			continue
		}
		for _, m := range msgs {
			if !strings.EqualFold(strings.TrimSpace(m.Kind), "ask") {
				continue
			}
			target := strings.TrimSpace(m.PeerRef)
			if target == "" {
				continue
			}
			asks = append(asks, AskEntry{
				ID:         m.ID,
				TargetAddr: target,
				SenderAddr: m.From,
			})
		}
	}
	for _, o := range FindOrphanedAsks(asks, liveAddrs) {
		_, _ = fmt.Fprintf(os.Stderr, "station: advisory orphaned ask %s target=%s sender=%s: %s\n", o.ID, o.TargetAddr, o.SenderAddr, o.Reason)
	}
}

// checkChildSupervision runs the ADR-0018 §4 child stuck/blocked tracker over
// live fleet peer snapshots and emits one debounced system advisory mail per
// threshold edge to fleet.parent_lineage. It never closes or respawns children.
func (s *Server) checkChildSupervision(snaps []BudgetSnapshot, now time.Time) {
	obs := make([]ChildObservation, 0, len(snaps))
	for _, snap := range snaps {
		if s.peerAbsentForWake(snap) {
			continue
		}
		obs = append(obs, ChildObservation{
			Addr:          snap.Address,
			Name:          snap.Name,
			ParentLineage: snap.ParentLineage,
			State:         snap.State,
			Status:        snap.Status,
		})
	}
	s.budgetMu.Lock()
	if s.childSupervisor == nil {
		s.childSupervisor = NewChildSupervisor(ChildSupervisionConfig{})
	}
	advisories := s.childSupervisor.Observe(obs, now)
	s.budgetMu.Unlock()

	if len(advisories) == 0 || strings.TrimSpace(s.stateDir) == "" {
		return
	}
	notified := false
	for _, a := range advisories {
		if _, err := mail.Append(s.stateDir, a.ParentLineage, mail.Message{
			From:    "station",
			To:      a.ParentLineage,
			Kind:    systemNoticeKind,
			Body:    a.Body(),
			PeerRef: a.Addr,
		}); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "station: child supervision advisory for %s to %s failed: %v\n", a.Addr, a.ParentLineage, err)
			s.budgetMu.Lock()
			s.childSupervisor.ClearWarned(a.Addr, a.Status)
			s.budgetMu.Unlock()
			continue
		}
		notified = true
	}
	if notified {
		s.triggerMailNotify()
	}
}

// checkStartQueueDrain pops and sends debounced advisory mail for the oldest
// FIFO entry in internal/startqueue whose required local_tabs/children buckets
// have room. It never auto-spawns inside station (ADR-0018 §3).
func (s *Server) checkStartQueueDrain(snaps []BudgetSnapshot, now time.Time) {
	if strings.TrimSpace(s.stateDir) == "" {
		return
	}
	store := startqueue.NewStore(s.stateDir)
	res, err := store.List("")
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "station: startqueue scan failed: %v\n", err)
		return
	}
	if len(res.Corrupt) > 0 {
		_, _ = fmt.Fprintf(os.Stderr, "station: startqueue quarantined %d corrupt entry file(s)\n", len(res.Corrupt))
	}
	if len(res.Entries) == 0 {
		return
	}

	limits, _, _ := config.LoadLimits(config.LimitsFile(s.getenv))
	budgets, _, _ := config.LoadBudgets(config.BudgetsFile(s.getenv))
	slots := CountSlots(snaps)

	s.budgetMu.Lock()
	if s.startQueueDrainer == nil {
		s.startQueueDrainer = NewStartQueueDrainer(StartQueueDrainConfig{})
	}
	decisions := s.startQueueDrainer.Plan(res.Entries, slots, limits, budgets, now)
	s.budgetMu.Unlock()

	if len(decisions) == 0 {
		return
	}

	notified := false
	for _, dec := range decisions {
		if dec.Recipient != "" {
			if _, err := mail.Append(s.stateDir, dec.Recipient, mail.Message{
				From:    "station",
				To:      dec.Recipient,
				Kind:    systemNoticeKind,
				Body:    dec.Body(),
				PeerRef: dec.Entry.ID,
			}); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "station: startqueue drain advisory for %s to %s failed: %v\n", dec.Entry.ID, dec.Recipient, err)
				s.budgetMu.Lock()
				s.startQueueDrainer.ClearNotified(dec.Buckets)
				s.budgetMu.Unlock()
				continue
			}
			notified = true
		}
		if err := store.Remove(dec.Entry.ID); err != nil && !errors.Is(err, startqueue.ErrNotFound) {
			_, _ = fmt.Fprintf(os.Stderr, "station: startqueue remove %s failed: %v\n", dec.Entry.ID, err)
			s.budgetMu.Lock()
			s.startQueueDrainer.ClearNotified(dec.Buckets)
			s.budgetMu.Unlock()
			continue
		}
	}
	if notified {
		s.triggerMailNotify()
	}
}

// IdleCoordinatorNudgeAfterEnv configures the continuous idle/done threshold
// before an opted-in IdleCoordinatorNudger emits a nudge.
const IdleCoordinatorNudgeAfterEnv = "IDLE_COORDINATOR_NUDGE_AFTER"

func resolveIdleCoordinatorNudgeConfig(cfg *config.Config, getenv func(string) string) (bool, time.Duration) {
	enabled := false
	envEnabled := ""
	envAfter := ""
	if getenv != nil {
		envEnabled = strings.TrimSpace(getenv(IdleCoordinatorNudgeEnv))
		envAfter = strings.TrimSpace(getenv(IdleCoordinatorNudgeAfterEnv))
	}
	if envEnabled != "" {
		enabled = envEnabled == "1"
	} else if cfg != nil {
		enabled = strings.TrimSpace(cfg.Get(IdleCoordinatorNudgeEnv)) == "1"
	}

	idleAfter := DefaultIdleCoordinatorNudgeAfter
	rawAfter := envAfter
	if rawAfter == "" && cfg != nil {
		rawAfter = strings.TrimSpace(cfg.Get(IdleCoordinatorNudgeAfterEnv))
	}
	if rawAfter != "" {
		if d, err := time.ParseDuration(rawAfter); err == nil && d > 0 {
			idleAfter = d
		}
	}
	return enabled, idleAfter
}

func newIdleCoordinatorNudgerFromConfig(cfg *config.Config, getenv func(string) string, stateDir string) *IdleCoordinatorNudger {
	enabled, idleAfter := resolveIdleCoordinatorNudgeConfig(cfg, getenv)
	return NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled:   enabled,
		IdleAfter: idleAfter,
		HasPendingWork: func() (bool, string) {
			return hasPendingQueueWork(stateDir)
		},
	})
}

// hasPendingQueueWork reports whether ready board cards, queued merges, or
// queued starts exist under stateDir via the unified read-only pending.Scan
// feed (ADR-0034). Any scan errors are logged to stderr and surfaced in the
// reason when pending work is present so they are never silently dropped.
func hasPendingQueueWork(stateDir string) (bool, string) {
	return hasPendingQueueWorkWithLog(stateDir, func(format string, args ...any) {
		_, _ = fmt.Fprintf(os.Stderr, format, args...)
	})
}

func hasPendingQueueWorkWithLog(stateDir string, logf func(format string, args ...any)) (bool, string) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return false, ""
	}
	summary := pending.Scan(stateDir)
	if len(summary.Errors) > 0 && logf != nil {
		logf("station: pending scan errors in %s: %s\n", stateDir, strings.Join(summary.Errors, "; "))
	}

	var reasons []string
	if summary.QueuedMerges > 0 {
		reasons = append(reasons, fmt.Sprintf("%d queued merge(s)", summary.QueuedMerges))
	}
	if summary.QueuedStarts > 0 {
		reasons = append(reasons, fmt.Sprintf("%d queued start(s)", summary.QueuedStarts))
	}
	if summary.BoardReady > 0 {
		reasons = append(reasons, fmt.Sprintf("%d ready board card(s)", summary.BoardReady))
	}
	if len(reasons) == 0 {
		return false, ""
	}
	if len(summary.Errors) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d scan error(s): %s", len(summary.Errors), strings.Join(summary.Errors, "; ")))
	}
	return true, strings.Join(reasons, ", ")
}

func (s *Server) checkIdleCoordinatorsTick(ctx context.Context) {
	if s.hc == nil {
		return
	}
	ts, err := s.captureTickSnapshot(ctx)
	if err != nil {
		return
	}
	snaps := s.collectBudgetsFromSnapshot(ctx, ts)
	s.checkIdleCoordinators(snaps, s.nowFunc().UTC())
}

// checkIdleCoordinators runs the opt-in IdleCoordinatorNudger over live peer
// snapshots and emits debounced system advisory mail when a coordinator stays
// idle/done with zero live children, no active busy hold, and pending work.
func (s *Server) checkIdleCoordinators(snaps []BudgetSnapshot, now time.Time) {
	s.budgetMu.Lock()
	if s.idleCoordinatorNudger == nil || !s.idleCoordinatorNudger.enabled {
		s.budgetMu.Unlock()
		return
	}
	s.budgetMu.Unlock()

	liveChildrenByLineage := make(map[string]int, len(snaps))
	for _, snap := range snaps {
		if s.peerAbsentForWake(snap) {
			continue
		}
		if pl := strings.TrimSpace(snap.ParentLineage); pl != "" {
			if pl != strings.TrimSpace(snap.Lineage) {
				liveChildrenByLineage[pl]++
			}
		}
	}

	s.budgetMu.Lock()
	obs := make([]IdleCoordinatorObservation, 0, len(snaps))
	for _, snap := range snaps {
		if s.peerAbsentForWake(snap) {
			continue
		}
		key := respawnKey(snap.Lineage, snap.Address, snap.Name)
		var busyUntil *time.Time
		if bu := s.respawnStates[key].BusyUntil; bu != nil {
			cp := *bu
			busyUntil = &cp
		}
		linKey := strings.TrimSpace(snap.Lineage)
		if linKey == "" {
			linKey = key
		}
		obs = append(obs, IdleCoordinatorObservation{
			Addr:         snap.Address,
			Name:         snap.Name,
			Lineage:      snap.Lineage,
			Lane:         snap.Lane,
			Scope:        snap.Scope,
			Space:        snap.Space,
			Cwd:          snap.Cwd,
			State:        snap.State,
			Status:       snap.Status,
			LiveChildren: liveChildrenByLineage[linKey],
			BusyUntil:    busyUntil,
		})
	}
	nudges := s.idleCoordinatorNudger.Observe(obs, now)
	s.budgetMu.Unlock()

	if len(nudges) == 0 || strings.TrimSpace(s.stateDir) == "" {
		return
	}
	notified := false
	for _, n := range nudges {
		target := respawnKey(n.Lineage, n.Addr, n.Name)
		if target == "" {
			continue
		}
		if _, err := mail.Append(s.stateDir, target, mail.Message{
			From:    "station",
			To:      target,
			Kind:    systemNoticeKind,
			Body:    n.Body(),
			PeerRef: n.Addr,
		}); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "station: idle coordinator nudge for %s to %s failed: %v\n", n.Addr, target, err)
			continue
		}
		notified = true
	}
	if notified {
		s.triggerMailNotify()
	}
}

// maybeNotifyPeerState emits a debounced parent notification when a peer
// enters or remains past the debounce window in blocked/error state.
// ADR-0029 §1.3: peers proven not live — exited/closed/absent terminal
// state, or an address retired by a later lineage cycle — never enqueue a
// notice (ghost-alert guard), and the guard runs before the debounce edge is
// consumed so a ghost cannot delay its live replacement's wake (both share
// the lineage respawn key). The appended message stamps PeerRef with the
// respawn key so parents can correlate wakes with peers.
func (s *Server) maybeNotifyPeerState(snap BudgetSnapshot, key string, now time.Time) {
	if strings.TrimSpace(key) == "" {
		return
	}
	if s.peerAbsentForWake(snap) {
		return
	}
	if !s.shouldWake(key, snap.Status, now) {
		return
	}
	target := strings.TrimSpace(snap.ParentLineage)
	if target == "" || strings.TrimSpace(s.stateDir) == "" {
		return
	}
	state := strings.ToLower(strings.TrimSpace(snap.Status))
	body := fmt.Sprintf("peer %s (%s) is %s", snap.Name, key, state)
	if _, err := mail.Append(s.stateDir, target, mail.Message{
		From:    "station",
		To:      target,
		Kind:    systemNoticeKind,
		Body:    body,
		PeerRef: key,
	}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "station: wake notice for %s to %s failed: %v\n", key, target, err)
		return
	}
	s.triggerMailNotify()
}

// A mail record is already durable when Core is asked to paste its notice.
// Keep waiting for Core's acknowledgment even if the send client disconnects
// or a reload starts. Core can paste before it returns from Deliver.
func (s *Server) deliverMail(ctx context.Context, address, notice string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deliveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mailDeliveryTimeout)
	defer cancel()
	_, err := s.hc.Deliver(deliveryCtx, address, notice, hc.DeliverOptions{AllowNonFleet: true})
	return err
}

// FlushPending attempts to deliver undelivered, unacked queued messages to
// live peers whose status permits delivery, applying ShouldRingKind triage.
// Delivery is idempotent per (lineage, message id): a message already marked
// Delivered was pasted into the live session and is never re-sent — not when
// later mail arrives, and not after a station restart rebuilds in-memory ring
// state (incident 2026-12-24: delivered completion mails replayed hours apart
// with identical ids).
func (s *Server) FlushPending(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.hc == nil {
		return nil
	}
	ts, err := s.captureTickSnapshot(ctx)
	if err != nil {
		return err
	}
	peers := s.peersFromSnapshot(ts)
	now := s.nowFunc().UTC()
	for _, p := range peers {
		if p.Address == "" {
			continue
		}
		ready := canDeliverStatus(p.Status)
		term := ts.byAddr[p.Address]
		status := strings.ToLower(strings.TrimSpace(p.Status))
		silent := (status == "" || status == "unknown") && ts.getErr[p.Address] == nil &&
			p.State == "live" && term.Labels["fleet"] == "1" && hc.KnownHarness(p.Harness)
		if !ready && !silent {
			continue
		}
		lineageKey := PeerLineageKey(p)
		if lineageKey == "" {
			continue
		}
		msgs, err := mail.Inbox(s.stateDir, lineageKey, true)
		if err != nil {
			continue
		}
		subtreeQuiet, digestDue := s.mailTriageState(lineageKey, msgs, now)
		var batch []mail.Message
		for _, m := range msgs {
			// Acked mail is read; delivered mail was already pasted into the
			// live session. Neither is ever re-sent: delivery is idempotent
			// per (lineage, message id) using the durable Delivered flag, so
			// a station restart cannot replay the delivered backlog.
			if m.Acked || m.Delivered {
				continue
			}
			// Scheduled mail opts into the same guarded input path used by
			// a direct send to managed terminals that do not report status.
			if (!ready && m.DeliverAt == nil) || !mail.IsDue(m, now) {
				continue
			}
			if !ShouldRingKind(m.Kind, subtreeQuiet, digestDue) {
				if s.lastDigest[lineageKey].IsZero() {
					s.lastDigest[lineageKey] = now
				}
				continue
			}
			batch = append(batch, m)
		}
		if len(batch) == 0 {
			continue
		}
		notice := FormatNotice(batch[0])
		if len(batch) > 1 {
			notice = mail.FormatDigest(batch)
		}
		if err := s.deliverMail(ctx, p.Address, notice); err != nil {
			// Leave queued for the next flush tick.
			continue
		}
		s.noteMailRing(lineageKey, now)
		for _, m := range batch {
			if err := mail.MarkDelivered(s.stateDir, lineageKey, m.ID); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "station: record mail delivery %s: %v\n", m.ID, err)
			}
			if digestDue || normalizeKind(m.Kind) == "status" || normalizeKind(m.Kind) == "done" {
				s.lastDigest[lineageKey] = now
			}
		}
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	peerCount := 0
	if s.hc != nil {
		if peers, err := ListPeers(r.Context(), s.hc); err == nil {
			peerCount = len(peers)
		}
	}
	writeJSON(w, http.StatusOK, HealthResponse{
		SchemaVersion: SchemaVersion,
		OK:            true,
		PID:           os.Getpid(),
		Socket:        s.socketPath,
		Peers:         peerCount,
		BuildID:       BuildID,
	})
}

// ReloadConfig validates cfgPath before atomically applying runtime config
// settings without closing the Unix socket or dropping live peers.
func (s *Server) ReloadConfig(cfgPath string) (ReloadResponse, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return ReloadResponse{}, fmt.Errorf("station: reload config: %w", err)
	}
	return s.applyConfig(cfg, cfgPath), nil
}

func (s *Server) applyConfig(cfg *config.Config, cfgPath string) ReloadResponse {
	caps := telemetry.Caps{
		Tokens: cfg.RespawnTokens(),
		Turns:  cfg.RespawnTurns(),
		Steps:  cfg.RespawnSteps(),
	}
	autoRespawn := cfg.AutoRespawn()
	checkInterval := cfg.RespawnCheckInterval()
	idleGrace := cfg.RespawnIdleGrace()
	idleCloseGrace := cfg.IdleCloseGrace()
	nudgeEnabled, nudgeIdleAfter := resolveIdleCoordinatorNudgeConfig(cfg, s.getenv)

	s.budgetMu.Lock()
	prevAutoRespawn := s.autoRespawn
	prevInterval := s.budgetInterval
	s.autoRespawn = autoRespawn
	s.respawnCaps = caps
	s.budgetInterval = checkInterval
	s.idleGrace = idleGrace
	s.idleCloseGrace = idleCloseGrace
	prevNudgeEnabled := s.idleCoordinatorNudger != nil && s.idleCoordinatorNudger.enabled
	if s.idleCoordinatorNudger == nil {
		s.idleCoordinatorNudger = NewIdleCoordinatorNudger(IdleCoordinatorConfig{
			Enabled:   nudgeEnabled,
			IdleAfter: nudgeIdleAfter,
			HasPendingWork: func() (bool, string) {
				return hasPendingQueueWork(s.stateDir)
			},
		})
	} else if s.idleCoordinatorNudger.enabled != nudgeEnabled || s.idleCoordinatorNudger.idleAfter != nudgeIdleAfter {
		s.idleCoordinatorNudger.enabled = nudgeEnabled
		s.idleCoordinatorNudger.idleAfter = nudgeIdleAfter
		s.idleCoordinatorNudger.debounce = nudgeIdleAfter
		if !nudgeEnabled {
			clear(s.idleCoordinatorNudger.entries)
		}
	}
	loopActive := s.budgetLoopActive
	nudgeLoopActive := s.nudgeLoopActive
	s.budgetMu.Unlock()

	if loopActive && checkInterval != prevInterval {
		select {
		case s.budgetReloadCh <- struct{}{}:
		default:
		}
	}

	resp := ReloadResponse{
		SchemaVersion:             SchemaVersion,
		OK:                        true,
		PID:                       os.Getpid(),
		BuildID:                   BuildID,
		ConfigPath:                cfgPath,
		AutoRespawn:               autoRespawn,
		RespawnTokens:             caps.Tokens,
		RespawnTurns:              caps.Turns,
		RespawnSteps:              caps.Steps,
		CheckInterval:             checkInterval.String(),
		IdleGrace:                 idleGrace.String(),
		IdleCloseGrace:            idleCloseGrace.String(),
		IdleCoordinatorNudge:      nudgeEnabled,
		IdleCoordinatorNudgeAfter: nudgeIdleAfter.String(),
	}
	var restartReasons []string
	if autoRespawn && !prevAutoRespawn && !loopActive {
		restartReasons = append(restartReasons, "auto_respawn loop was not started; run fleet station restart")
	}
	if nudgeEnabled && !prevNudgeEnabled && !loopActive && !nudgeLoopActive {
		restartReasons = append(restartReasons, "idle_coordinator_nudge loop was not started; run fleet station restart")
	}
	if len(restartReasons) > 0 {
		resp.RestartRequired = true
		resp.RestartReason = strings.Join(restartReasons, "; ")
	}
	return resp
}

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	cfgPath := config.ConfigFile(s.getenv)
	resp, err := s.ReloadConfig(cfgPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"schema_version": SchemaVersion,
			"ok":             false,
			"error":          err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePeers(w http.ResponseWriter, r *http.Request) {
	if s.hc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hc client not configured"})
		return
	}
	peers, err := ListPeers(r.Context(), s.hc)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	q := r.URL.Query()
	allFlag := parseBoolQuery(q.Get("all"))
	filtered := FilterPeers(peers, PeersOptions{
		Caller:    q.Get("caller"),
		All:       allFlag,
		Role:      q.Get("role"),
		Lifecycle: q.Get("lifecycle"),
		Query:     q.Get("query"),
	})
	writeJSON(w, http.StatusOK, PeersResponse{SchemaVersion: SchemaVersion, Peers: filtered})
}

func (s *Server) handleBudgets(w http.ResponseWriter, r *http.Request) {
	if s.hc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hc client not configured"})
		return
	}
	snaps, err := s.collectBudgets(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, BudgetsResponse{
		SchemaVersion: SchemaVersion,
		Budgets:       snaps,
	})
}

// handleQuota serves the cached quota snapshot (GET /quota, ADR-0028). It
// never probes inside the handler: an unconfigured loop reports `absent`, a
// configured loop that has not probed yet reports `unknown`.
func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.quotaResponse())
}

func (s *Server) budgetMode() quota.BudgetMode {
	if s.getenv == nil {
		return quota.BudgetModeOff
	}
	return quota.ParseBudgetMode(s.getenv("BUDGET_AWARE_HEURISTIC"))
}

const defaultQuotaSnapshotMaxAge = 5 * time.Minute

func (s *Server) providerBudgetHold(ctx context.Context, addr string, now time.Time, ts *tickSnapshot) string {
	if s.budgetMode() != quota.BudgetModeEnforce {
		return ""
	}
	var snaps map[string]quota.ProviderBudgetSnapshot
	if s.budgetSnapsFunc != nil {
		snaps = s.budgetSnapsFunc(ctx)
		s.cacheBudgetSnapshots(snaps)
	} else {
		s.quotaMu.Lock()
		cached := s.quotaSnapshot
		s.quotaMu.Unlock()
		snaps = s.defaultBudgetSnapshots(ctx, cached, now)
	}
	if len(snaps) == 0 {
		return ""
	}
	harness := ""
	if ts != nil {
		if term, ok := ts.byAddr[addr]; ok {
			harness = strings.ToLower(strings.TrimSpace(telemetry.InferHarness(term)))
		}
	}
	if harness == "" {
		return ""
	}
	order := quotaHarnessOrder()
	if s.getenv != nil {
		if envOrder := strings.Fields(s.getenv("HERDR_HARNESS_ORDER")); len(envOrder) > 0 {
			order = envOrder
		}
	}
	decision := quota.EvaluateBudgetSwitchAt(order, harness, snaps, quota.BudgetModeEnforce, now)
	if reason, exhausted := quota.BudgetExhaustedReason(decision, snaps, now); exhausted {
		return reason
	}
	return ""
}

func (s *Server) budgetSnapshots(ctx context.Context, snap quota.QuotaSnapshot) map[string]quota.ProviderBudgetSnapshot {
	if s.budgetSnapsFunc != nil {
		snaps := s.budgetSnapsFunc(ctx)
		s.cacheBudgetSnapshots(snaps)
		return snaps
	}
	return s.defaultBudgetSnapshots(ctx, &snap, s.nowFunc().UTC())
}

func (s *Server) cacheBudgetSnapshots(snaps map[string]quota.ProviderBudgetSnapshot) {
	cloned := cloneBudgetSnapshots(snaps)
	s.quotaMu.Lock()
	s.quotaBudgetSnapshots = cloned
	s.quotaMu.Unlock()
}

func cloneBudgetSnapshots(snaps map[string]quota.ProviderBudgetSnapshot) map[string]quota.ProviderBudgetSnapshot {
	if len(snaps) == 0 {
		return nil
	}
	out := make(map[string]quota.ProviderBudgetSnapshot, len(snaps))
	for k, v := range snaps {
		out[k] = v
	}
	return out
}

func (s *Server) quotaResponse() QuotaResponse {
	mode := s.budgetMode()
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	resp := QuotaResponse{
		SchemaVersion:           SchemaVersion,
		Gemini:                  s.quotaSnapshot,
		FailedOver:              s.quotaFailedOver,
		BudgetMode:              mode,
		ProviderBudgetSnapshots: cloneBudgetSnapshots(s.quotaBudgetSnapshots),
	}
	if resp.Gemini == nil {
		state := quota.StateUnknown
		detail := "quota loop configured; first probe has not completed yet"
		if s.quotaFunc == nil {
			state = quota.StateAbsent
			detail = "quota loop not configured (opt in with HERDR_QUOTA_LOOP=1 on `fleet station serve`)"
		}
		resp.Gemini = &quota.QuotaSnapshot{State: state, Source: "station", Detail: detail}
	}
	return resp
}

func (s *Server) handleRespawnReady(w http.ResponseWriter, r *http.Request) {
	var req ReadyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	key := respawnKey(req.Lineage, req.Address, "")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'lineage' or 'address'"})
		return
	}

	s.budgetMu.Lock()
	st := s.respawnStates[key]
	st.ReadyFlag = true
	st.BusyUntil = nil
	st.BusyReason = ""
	st.NextEligibleAt = nil
	st.BackoffStep = 0
	s.respawnStates[key] = st
	if err := s.saveRespawnStatesLocked(); err != nil {
		s.budgetMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.budgetMu.Unlock()

	cycleTriggered := false
	inFlight := false
	reason := ""
	if s.hc != nil {
		if ts, err := s.captureTickSnapshot(r.Context()); err == nil {
			peers := s.peersFromSnapshot(ts)
			if peer, ok := ResolvePeer(peers, key); ok && peer.Address != "" {
				shouldCycle := req.Force
				pid := peer.PID
				parentLineage := peer.ParentLineage
				if !shouldCycle {
					for _, snap := range s.collectBudgetsFromSnapshot(r.Context(), ts) {
						if snap.Address == peer.Address && snap.Telemetry.NeedsCycle {
							shouldCycle = true
							pid = snap.PID
							parentLineage = snap.ParentLineage
							break
						}
					}
				}
				if shouldCycle {
					cycleTriggered, inFlight, reason = s.startAutoCycleAsync(r.Context(), peer.Address, key, s.nowFunc().UTC(), pid, parentLineage, ts)
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, ReadyResponse{
		SchemaVersion:  SchemaVersion,
		OK:             true,
		Key:            key,
		ReadyFlag:      true,
		CycleTriggered: cycleTriggered,
		InFlight:       inFlight,
		Reason:         reason,
	})
}

func (s *Server) handleRespawnReadyClose(w http.ResponseWriter, r *http.Request) {
	var req ReadyCloseRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	key := respawnKey(req.Lineage, req.Address, "")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'lineage' or 'address'"})
		return
	}

	s.budgetMu.Lock()
	st := s.respawnStates[key]
	st.ReadyToClose = true
	s.respawnStates[key] = st
	if err := s.saveRespawnStatesLocked(); err != nil {
		s.budgetMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.budgetMu.Unlock()

	writeJSON(w, http.StatusOK, ReadyCloseResponse{
		SchemaVersion: SchemaVersion,
		OK:            true,
		Key:           key,
		ReadyToClose:  true,
	})
}

func (s *Server) handleRespawnBusy(w http.ResponseWriter, r *http.Request) {
	var req BusyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	key := respawnKey(req.Lineage, req.Address, "")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'lineage' or 'address'"})
		return
	}

	if req.Clear {
		s.budgetMu.Lock()
		st := s.respawnStates[key]
		st.BusyUntil = nil
		st.BusyReason = ""
		st.ReadyToClose = false
		s.respawnStates[key] = st
		if err := s.saveRespawnStatesLocked(); err != nil {
			s.budgetMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		s.budgetMu.Unlock()
		writeJSON(w, http.StatusOK, BusyResponse{SchemaVersion: SchemaVersion, OK: true, Key: key})
		return
	}

	ttl := DefaultBusyTTL
	if strings.TrimSpace(req.TTL) != "" {
		parsed, err := time.ParseDuration(strings.TrimSpace(req.TTL))
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid 'ttl' duration"})
			return
		}
		if parsed > MaxBusyTTL {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("'ttl' exceeds max %s", MaxBusyTTL)})
			return
		}
		ttl = parsed
	}

	until := s.nowFunc().UTC().Add(ttl)
	reason := strings.TrimSpace(req.Reason)
	s.budgetMu.Lock()
	st := s.respawnStates[key]
	st.BusyUntil = &until
	st.BusyReason = reason
	st.ReadyFlag = false
	st.ReadyToClose = false
	s.respawnStates[key] = st
	if err := s.saveRespawnStatesLocked(); err != nil {
		s.budgetMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.budgetMu.Unlock()

	writeJSON(w, http.StatusOK, BusyResponse{
		SchemaVersion: SchemaVersion,
		OK:            true,
		Key:           key,
		BusyUntil:     &until,
		BusyReason:    reason,
	})
}

func (s *Server) handleMailSend(w http.ResponseWriter, r *http.Request) {
	var req SendMailRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	to := strings.TrimSpace(req.To)
	if to == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'to'"})
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'body'"})
		return
	}

	var targetPeer Peer
	var live bool
	if s.hc != nil {
		if peers, err := ListPeers(r.Context(), s.hc); err == nil {
			targetPeer, live = ResolvePeer(peers, to)
		}
	}

	var lineageID string
	if live {
		lineageID = PeerLineageKey(targetPeer)
	} else {
		var err error
		lineageID, err = lineage.SanitizeID(to)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}

	candidate := mail.Message{
		From:      strings.TrimSpace(req.From),
		To:        lineageID,
		Body:      req.Body,
		Kind:      strings.TrimSpace(req.Kind),
		Options:   req.Options,
		ReplyTo:   strings.TrimSpace(req.ReplyTo),
		By:        strings.TrimSpace(req.By),
		BodyRef:   strings.TrimSpace(req.BodyRef),
		DeliverAt: req.DeliverAt,
	}
	if err := mail.Validate(candidate); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	msg, err := mail.Append(s.stateDir, lineageID, candidate)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	delivered := false
	targetAddr := ""
	needNotify := false
	// Serialize with FlushPending (which holds s.mu for its whole pass) so the
	// immediate delivery here and a flush tick cannot both deliver the same
	// message. A concurrent flush pass may have delivered it between Append
	// and this lock, so re-check the mailbox before delivering.
	s.mu.Lock()
	if live && targetPeer.Address != "" {
		targetAddr = targetPeer.Address
		now := s.nowFunc().UTC()
		if !canDeliverStatus(targetPeer.Status) {
			needNotify = true
		} else if s.hc != nil && mail.IsDue(msg, now) {
			deliverNow := true
			flushDelivered := false
			digestDue := false
			if cur, err := mail.Inbox(s.stateDir, lineageID, false); err == nil {
				for _, m := range cur {
					if m.ID == msg.ID && m.Delivered {
						deliverNow = false
						flushDelivered = true
						break
					}
				}
				if deliverNow {
					var subtreeQuiet bool
					subtreeQuiet, digestDue = s.mailTriageState(lineageID, cur, now)
					if !ShouldRingKind(msg.Kind, subtreeQuiet, digestDue) {
						if s.lastDigest[lineageID].IsZero() {
							s.lastDigest[lineageID] = now
						}
						deliverNow = false
						needNotify = true
					}
				}
			} else {
				// Unverifiable mailbox state: leave the message queued for the
				// flush loop instead of risking a duplicate delivery.
				deliverNow = false
				needNotify = true
			}
			if deliverNow {
				if err := s.deliverMail(r.Context(), targetPeer.Address, FormatNotice(msg)); err == nil {
					if err := mail.MarkDelivered(s.stateDir, lineageID, msg.ID); err == nil {
						msg.Delivered = true
						delivered = true
						s.noteMailRing(lineageID, now)
						if digestDue || normalizeKind(msg.Kind) == "status" || normalizeKind(msg.Kind) == "done" {
							s.lastDigest[lineageID] = now
						}
					} else {
						_, _ = fmt.Fprintf(os.Stderr, "station: record mail delivery %s: %v\n", msg.ID, err)
					}
				} else {
					needNotify = true
				}
			} else if flushDelivered {
				// A flush tick delivered it between Append and this lock.
				msg.Delivered = true
				delivered = true
			}
		}
	}
	s.mu.Unlock()
	if needNotify {
		s.triggerMailNotify()
	}

	writeJSON(w, http.StatusOK, SendMailResponse{
		SchemaVersion: SchemaVersion,
		Message:       msg,
		Delivered:     delivered,
		TargetAddress: targetAddr,
	})
}

func (s *Server) handleMailInbox(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lineageID := strings.TrimSpace(q.Get("lineage"))
	if lineageID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'lineage'"})
		return
	}
	unreadOnly := parseBoolQuery(q.Get("unread"))
	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid 'limit'"})
			return
		}
		limit = n
	}
	msgs, err := mail.Inbox(s.stateDir, lineageID, unreadOnly)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[:limit]
	}
	writeJSON(w, http.StatusOK, InboxResponse{
		SchemaVersion: SchemaVersion,
		Lineage:       lineageID,
		Messages:      msgs,
	})
}

func (s *Server) handleMailAck(w http.ResponseWriter, r *http.Request) {
	var req AckRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	lineageID := strings.TrimSpace(req.Lineage)
	id := strings.TrimSpace(req.ID)
	if lineageID == "" || id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'lineage' or 'id'"})
		return
	}
	if err := mail.Ack(s.stateDir, lineageID, id); err != nil {
		if errors.Is(err, mail.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, AckResponse{
		SchemaVersion: SchemaVersion,
		OK:            true,
		Lineage:       lineageID,
		ID:            id,
	})
}

func (s *Server) handleMailNotify(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
	}
	s.triggerMailNotify()
	writeJSON(w, http.StatusOK, NotifyMailResponse{
		SchemaVersion: SchemaVersion,
		OK:            true,
	})
}

func (s *Server) triggerMailNotify() {
	if s.notifyCh == nil {
		return
	}
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

type coalesceState struct {
	firstPending time.Time
	deadline     time.Time
	urgent       bool
}

// schedule computes the remaining coalesce delay for a notification arriving at
// now with message-kind window and bounded maxHold from the first pending arrival.
// An already-scheduled urgent deadline (ask/blocked) is never pushed out by
// subsequent arrivals; a later urgent arrival pulls in an active burst deadline.
func (c *coalesceState) schedule(now time.Time, window, maxHold time.Duration) time.Duration {
	if window <= 0 {
		c.reset()
		return 0
	}
	if c.firstPending.IsZero() {
		c.firstPending = now
	}
	target := now.Add(window)
	if maxHold > 0 {
		maxDeadline := c.firstPending.Add(maxHold)
		if target.After(maxDeadline) {
			target = maxDeadline
		}
	}
	isUrgent := window <= mail.DefaultAskCoalesce
	if c.urgent && !c.deadline.IsZero() && target.After(c.deadline) {
		target = c.deadline
	}
	if isUrgent {
		c.urgent = true
	}
	c.deadline = target
	delay := target.Sub(now)
	if delay < 0 {
		return 0
	}
	return delay
}

func (c *coalesceState) active() bool {
	return !c.firstPending.IsZero()
}

func (c *coalesceState) reset() {
	c.firstPending = time.Time{}
	c.deadline = time.Time{}
	c.urgent = false
}

func defaultNewTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() {
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
	}
}

// pendingCoalesceWindow inspects unacked, undelivered, due messages across
// mailboxes under stateDir and returns the shortest mail.CoalesceWindow among
// them, or 0 when none are pending.
func (s *Server) pendingCoalesceWindow(now time.Time) time.Duration {
	if strings.TrimSpace(s.stateDir) == "" {
		return 0
	}
	entries, err := os.ReadDir(filepath.Join(s.stateDir, "mail"))
	if err != nil {
		return 0
	}
	var minWindow time.Duration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		lineageID := strings.TrimSuffix(entry.Name(), ".jsonl")
		msgs, err := mail.Inbox(s.stateDir, lineageID, true)
		if err != nil {
			continue
		}
		for _, m := range msgs {
			if m.Acked || m.Delivered || !mail.IsDue(m, now) {
				continue
			}
			w := mail.CoalesceWindow(m.Kind)
			if minWindow == 0 || w < minWindow {
				minWindow = w
				if minWindow <= mail.DefaultAskCoalesce {
					return minWindow
				}
			}
		}
	}
	return minWindow
}

const (
	loopNameFlush  = "flush"
	loopNameBudget = "budget"
	loopNameQuota  = "quota"
)

func loopMaxStall(interval time.Duration) time.Duration {
	if interval <= 0 {
		return DefaultLoopMaxStall
	}
	if d := interval * 3; d > DefaultLoopMaxStall {
		return d
	}
	return DefaultLoopMaxStall
}

func (s *Server) registerLoop(name string, interval time.Duration, now time.Time) {
	s.budgetMu.Lock()
	if s.loopSupervisor == nil {
		s.loopSupervisor = NewLoopSupervisor()
	}
	if s.loopCappedWarned == nil {
		s.loopCappedWarned = map[string]bool{}
	}
	delete(s.loopCappedWarned, name)
	sup := s.loopSupervisor
	s.budgetMu.Unlock()
	_ = sup.Register(LoopSpec{
		Name:     name,
		MaxStall: loopMaxStall(interval),
	}, now)
}

func (s *Server) recordLoopTick(name string, now time.Time) {
	s.budgetMu.Lock()
	sup := s.loopSupervisor
	s.budgetMu.Unlock()
	if sup == nil {
		return
	}
	if sup.RecordTick(name, now) {
		if snap, ok := sup.Snapshot(name); ok && !snap.Capped {
			s.budgetMu.Lock()
			delete(s.loopCappedWarned, name)
			s.budgetMu.Unlock()
		}
	}
}

// checkLoopSupervision evaluates registered background loops with LoopSupervisor
// (ADR-0018 §5), logging structured reasons and emitting bounded advisories
// without busy-looping on backoff or repeated storm-cap ticks.
func (s *Server) checkLoopSupervision(now time.Time) []RecoveryEvent {
	s.budgetMu.Lock()
	sup := s.loopSupervisor
	logf := s.loopAdvisoryLog
	s.budgetMu.Unlock()
	if sup == nil {
		return nil
	}
	if logf == nil {
		logf = func(format string, args ...any) {
			_, _ = fmt.Fprintf(os.Stderr, format, args...)
		}
	}

	events := sup.Check(now)
	var emitted []RecoveryEvent
	for _, ev := range events {
		switch ev.Action {
		case ActionRestarted:
			logf("station: loop recovery loop=%s reason=%s action=%s restart_count=%d max_restarts=%d backoff=%s detail=%q\n",
				ev.Loop, ev.Reason, ev.Action, ev.RestartCount, ev.MaxRestarts, ev.Backoff, ev.Detail)
			emitted = append(emitted, ev)
		case ActionCapped:
			s.budgetMu.Lock()
			if s.loopCappedWarned == nil {
				s.loopCappedWarned = map[string]bool{}
			}
			alreadyWarned := s.loopCappedWarned[ev.Loop]
			if !alreadyWarned {
				s.loopCappedWarned[ev.Loop] = true
			}
			s.budgetMu.Unlock()
			if !alreadyWarned {
				logf("station: loop recovery loop=%s reason=%s action=%s restart_count=%d max_restarts=%d backoff=%s detail=%q\n",
					ev.Loop, ev.Reason, ev.Action, ev.RestartCount, ev.MaxRestarts, ev.Backoff, ev.Detail)
				emitted = append(emitted, ev)
			}
		case ActionBackoff:
			// Suppress repeated logs during exponential backoff deferral.
		}
	}
	return emitted
}

// recordHeartbeat writes the station service heartbeat atomically under
// <stateDir>/heartbeats/station.json when stateDir is configured (ADR-0018 §5).
func (s *Server) recordHeartbeat(now time.Time) {
	if strings.TrimSpace(s.stateDir) == "" {
		return
	}
	_ = servicehb.RecordHeartbeat(s.stateDir, "station", now)
}

// runFlushLoop drives coalesced mail delivery on notifyCh wakes and periodic
// flushInterval retries when no coalesce timer is active.
func (s *Server) runFlushLoop(ctx context.Context) {
	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()

	newTimer := s.newTimer
	if newTimer == nil {
		newTimer = defaultNewTimer
	}
	maxHold := s.maxCoalesceHold
	if maxHold <= 0 {
		maxHold = DefaultMaxCoalesceHold
	}

	var (
		cs         coalesceState
		coalesceCh <-chan time.Time
		stopTimer  func()
	)
	clearTimer := func() {
		if stopTimer != nil {
			stopTimer()
			stopTimer = nil
		}
		coalesceCh = nil
	}
	defer clearTimer()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.notifyCh:
			// Keep monotonic clock reading for coalesce deadline math;
			// Time.UTC() strips it and exposes maxHold to wall-clock steps.
			now := s.nowFunc()
			window := s.pendingCoalesceWindow(now.UTC())
			delay := cs.schedule(now, window, maxHold)
			clearTimer()
			if delay <= 0 {
				cs.reset()
				if err := s.FlushPending(ctx); err == nil {
					s.recordLoopTick(loopNameFlush, s.nowFunc().UTC())
				}
			} else {
				coalesceCh, stopTimer = newTimer(delay)
			}
		case <-coalesceCh:
			clearTimer()
			cs.reset()
			if err := s.FlushPending(ctx); err == nil {
				s.recordLoopTick(loopNameFlush, s.nowFunc().UTC())
			}
		case <-ticker.C:
			tickNow := s.nowFunc().UTC()
			s.recordLoopTick(loopNameFlush, tickNow)
			if cs.active() {
				continue
			}
			s.recordHeartbeat(tickNow)
			_ = s.FlushPending(ctx)
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func parseBoolQuery(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// Client talks to a running station daemon over its Unix domain socket.
type Client struct {
	socketPath string
	httpClient *http.Client
}

// NewClient constructs a Unix-socket Client targeting socketPath.
func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		socketPath: socketPath,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   5 * time.Second,
		},
	}
}

// Health queries GET /health.
func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	var resp HealthResponse
	if err := c.doJSON(ctx, http.MethodGet, "/health", nil, &resp); err != nil {
		return HealthResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return HealthResponse{}, err
	}
	return resp, nil
}

// Peers queries GET /peers.
func (c *Client) Peers(ctx context.Context, opts PeersOptions) ([]Peer, error) {
	q := url.Values{}
	if opts.Caller != "" {
		q.Set("caller", opts.Caller)
	}
	if opts.All {
		q.Set("all", "1")
	}
	if opts.Role != "" {
		q.Set("role", opts.Role)
	}
	if opts.Lifecycle != "" {
		q.Set("lifecycle", opts.Lifecycle)
	}
	if opts.Query != "" {
		q.Set("query", opts.Query)
	}
	path := "/peers"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp PeersResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return nil, err
	}
	if resp.Peers == nil {
		return []Peer{}, nil
	}
	return resp.Peers, nil
}

// Budgets queries GET /budgets.
func (c *Client) Budgets(ctx context.Context) ([]BudgetSnapshot, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/budgets", nil, &raw); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var snaps []BudgetSnapshot
		if err := json.Unmarshal(trimmed, &snaps); err != nil {
			return nil, fmt.Errorf("station client: decode legacy budgets: %w", err)
		}
		if snaps == nil {
			return []BudgetSnapshot{}, nil
		}
		return snaps, nil
	}
	var resp BudgetsResponse
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return nil, fmt.Errorf("station client: decode budgets: %w", err)
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return nil, err
	}
	if resp.Budgets == nil {
		return []BudgetSnapshot{}, nil
	}
	return resp.Budgets, nil
}

// Quota queries GET /quota (ADR-0028): the station's cached provider-quota
// snapshot plus the failover latch.
func (c *Client) Quota(ctx context.Context) (QuotaResponse, error) {
	var resp QuotaResponse
	if err := c.doJSON(ctx, http.MethodGet, "/quota", nil, &resp); err != nil {
		return QuotaResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return QuotaResponse{}, err
	}
	return resp, nil
}

// ReadyToCycle posts to POST /respawn/ready.
func (c *Client) ReadyToCycle(ctx context.Context, req ReadyRequest) (ReadyResponse, error) {
	var resp ReadyResponse
	if err := c.doJSON(ctx, http.MethodPost, "/respawn/ready", req, &resp); err != nil {
		return ReadyResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return ReadyResponse{}, err
	}
	return resp, nil
}

// SetBusy posts to POST /respawn/busy.
func (c *Client) SetBusy(ctx context.Context, req BusyRequest) (BusyResponse, error) {
	var resp BusyResponse
	if err := c.doJSON(ctx, http.MethodPost, "/respawn/busy", req, &resp); err != nil {
		return BusyResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return BusyResponse{}, err
	}
	return resp, nil
}

// ReadyToClose posts to POST /respawn/ready-close (ADR-0024).
func (c *Client) ReadyToClose(ctx context.Context, req ReadyCloseRequest) (ReadyCloseResponse, error) {
	var resp ReadyCloseResponse
	if err := c.doJSON(ctx, http.MethodPost, "/respawn/ready-close", req, &resp); err != nil {
		return ReadyCloseResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return ReadyCloseResponse{}, err
	}
	return resp, nil
}

// SendMail posts to POST /mail/send.
func (c *Client) SendMail(ctx context.Context, req SendMailRequest) (SendMailResponse, error) {
	var resp SendMailResponse
	if err := c.doJSON(ctx, http.MethodPost, "/mail/send", req, &resp); err != nil {
		return SendMailResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return SendMailResponse{}, err
	}
	return resp, nil
}

// Inbox queries GET /mail/inbox.
func (c *Client) Inbox(ctx context.Context, lineageID string, unreadOnly bool) (InboxResponse, error) {
	q := url.Values{}
	q.Set("lineage", lineageID)
	if unreadOnly {
		q.Set("unread", "1")
	}
	var resp InboxResponse
	if err := c.doJSON(ctx, http.MethodGet, "/mail/inbox?"+q.Encode(), nil, &resp); err != nil {
		return InboxResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return InboxResponse{}, err
	}
	if resp.Messages == nil {
		resp.Messages = []mail.Message{}
	}
	return resp, nil
}

// InboxWithLimit queries GET /mail/inbox with an optional server-side limit.
// limit <= 0 means unbounded. It is an additive sibling of Inbox (ADR-0029
// P0-2); Inbox keeps its exact signature and body for existing callers and
// concurrent b-0005 work, so this method intentionally repeats the decode and
// schema check instead of delegating.
func (c *Client) InboxWithLimit(ctx context.Context, lineageID string, unreadOnly bool, limit int) (InboxResponse, error) {
	q := url.Values{}
	q.Set("lineage", lineageID)
	if unreadOnly {
		q.Set("unread", "1")
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var resp InboxResponse
	if err := c.doJSON(ctx, http.MethodGet, "/mail/inbox?"+q.Encode(), nil, &resp); err != nil {
		return InboxResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return InboxResponse{}, err
	}
	if resp.Messages == nil {
		resp.Messages = []mail.Message{}
	}
	return resp, nil
}

// Ack posts to POST /mail/ack.
func (c *Client) Ack(ctx context.Context, lineageID, id string) error {
	return c.doJSON(ctx, http.MethodPost, "/mail/ack", AckRequest{
		Lineage: lineageID,
		ID:      id,
	}, nil)
}

// NotifyMail posts to POST /mail/notify to wake the station mail flush loop
// immediately (ADR-0029). Returns ErrUnavailable if the station is down.
func (c *Client) NotifyMail(ctx context.Context) error {
	var resp NotifyMailResponse
	if err := c.doJSON(ctx, http.MethodPost, "/mail/notify", nil, &resp); err != nil {
		return err
	}
	return CheckSchemaVersion(resp.SchemaVersion)
}

// Reload posts to POST /reload to validate and apply station config in place
// without dropping the Unix socket or live peers.
func (c *Client) Reload(ctx context.Context) (ReloadResponse, error) {
	var resp ReloadResponse
	if err := c.doJSON(ctx, http.MethodPost, "/reload", nil, &resp); err != nil {
		return ReloadResponse{}, err
	}
	if err := CheckSchemaVersion(resp.SchemaVersion); err != nil {
		return ReloadResponse{}, err
	}
	return resp, nil
}

// connRefusedBackoffs defines bounded retries for transient ECONNREFUSED
// errors during a brief station reload window (~225ms total).
var connRefusedBackoffs = []time.Duration{
	50 * time.Millisecond,
	75 * time.Millisecond,
	100 * time.Millisecond,
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("station client: marshal request: %w", err)
		}
	}

	var resp *http.Response
	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if data != nil {
			reader = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://station"+path, reader)
		if err != nil {
			return fmt.Errorf("station client: build request: %w", err)
		}
		if data != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err = c.httpClient.Do(req)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.ECONNREFUSED) && attempt < len(connRefusedBackoffs) {
			timer := time.NewTimer(connRefusedBackoffs[attempt])
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("station client %s: %w", c.socketPath, ctx.Err())
			case <-timer.C:
			}
			continue
		}
		if isUnavailableErr(err) {
			return fmt.Errorf("station client %s: %w", c.socketPath, ErrUnavailable)
		}
		return fmt.Errorf("station client %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errDoc struct {
			Error string `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusBadRequest {
			if json.Unmarshal(raw, &errDoc) == nil && errDoc.Error != "" {
				return fmt.Errorf("%w: %s", ErrBadRequest, errDoc.Error)
			}
			return ErrBadRequest
		}
		if json.Unmarshal(raw, &errDoc) == nil && errDoc.Error != "" {
			return fmt.Errorf("station: %s", errDoc.Error)
		}
		return fmt.Errorf("station: http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("station client: decode response: %w", err)
	}
	return nil
}

func isUnavailableErr(err error) bool {
	if errors.Is(err, os.ErrNotExist) ||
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
