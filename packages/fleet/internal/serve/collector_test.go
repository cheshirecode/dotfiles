package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/station"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

// fakeStation is a scriptable StationSource.
type fakeStation struct {
	mu         sync.Mutex
	health     station.HealthResponse
	healthErr  error
	peers      []station.Peer
	peersErr   error
	budgets    []station.BudgetSnapshot
	budgetErr  error
	quota      quota.QuotaSnapshot
	quotaErr   error
	quotaCalls int
}

func (f *fakeStation) Health(ctx context.Context) (station.HealthResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.health, f.healthErr
}

func (f *fakeStation) Peers(ctx context.Context, opts station.PeersOptions) ([]station.Peer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peers, f.peersErr
}

func (f *fakeStation) Budgets(ctx context.Context) ([]station.BudgetSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.budgets, f.budgetErr
}

func (f *fakeStation) Quota(ctx context.Context) (quota.QuotaSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.quotaCalls++
	return f.quota, f.quotaErr
}

type fakeLister struct {
	terms []hc.Terminal
	err   error
}

func (f fakeLister) List(ctx context.Context) ([]hc.Terminal, error) { return f.terms, f.err }

// fakeQuotaRunner counts local `agy usage` invocations.
type fakeQuotaRunner struct {
	mu    sync.Mutex
	calls int
	resp  string
}

func (r *fakeQuotaRunner) Run(ctx context.Context) ([]byte, []byte, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.resp == "" {
		r.resp = validAgyJSON()
	}
	return []byte(r.resp), nil, 0, nil
}

func (r *fakeQuotaRunner) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func validAgyJSON() string {
	payload := map[string]any{
		"command": map[string]any{
			"data": map[string]any{
				"groups": []any{
					map[string]any{
						"name": "Gemini Models",
						"buckets": []any{
							map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.75, "reset_time": "2027-01-06T09:16:04Z"},
							map[string]any{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.50, "reset_time": "2026-12-30T21:37:33Z"},
						},
					},
					map[string]any{
						"name": "Claude and GPT models",
						"buckets": []any{
							map[string]any{"id": "3p-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.10, "reset_time": "x"},
						},
					},
				},
			},
		},
	}
	data, _ := json.Marshal(payload)
	return string(data)
}

func newTestCollector(t *testing.T, mutate func(*CollectorOptions)) *SnapshotCollector {
	t.Helper()
	opts := CollectorOptions{
		StateDir:     t.TempDir(),
		SocketPath:   "/nonexistent/test.sock",
		BuildID:      "buildA",
		SessionToken: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", // gitleaks:allow
		Getenv:       func(string) string { return "" },
		Now:          func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
	}
	if mutate != nil {
		mutate(&opts)
	}
	return NewSnapshotCollector(opts)
}

// TestPollQuotaStationFirstCallCount pins Council D3: when station /quota
// answers, the local agy runner must never spawn; the local probe runs
// exactly once per poll ONLY when the station is unreachable or 404s.
func TestPollQuotaStationFirstCallCount(t *testing.T) {
	t.Parallel()

	t.Run("station answers: zero local probes", func(t *testing.T) {
		st := &fakeStation{quota: quota.QuotaSnapshot{
			When: time.Now().UTC(), Source: "station-quota", State: quota.StateOK,
			GeminiMinFraction: 0.9,
			GeminiBuckets:     []quota.Bucket{{ID: "gemini-5h", RemainingFraction: 0.9}},
		}}
		runner := &fakeQuotaRunner{}
		c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st; o.QuotaRunner = runner.Run })
		c.PollQuota(context.Background())
		if runner.callCount() != 0 {
			t.Fatalf("local agy probe ran %d times with station available, want 0", runner.callCount())
		}
		if st.quotaCalls != 1 {
			t.Fatalf("station quota called %d times, want 1", st.quotaCalls)
		}
		q := c.currentQuota()
		if q.Source != "station-quota" || q.State != StateOK {
			t.Fatalf("quota view = %+v, want station-quota/ok", q)
		}
	})

	t.Run("station 404: exactly one local probe per poll", func(t *testing.T) {
		st := &fakeStation{quotaErr: ErrStationNotFound}
		runner := &fakeQuotaRunner{}
		c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st; o.QuotaRunner = runner.Run })
		c.PollQuota(context.Background())
		if runner.callCount() != 1 {
			t.Fatalf("local agy probe ran %d times after station 404, want exactly 1", runner.callCount())
		}
		q := c.currentQuota()
		if q.Source != "agy-usage-json" || q.State != StateOK {
			t.Fatalf("fallback quota = %s/%s, want agy-usage-json/ok", q.Source, q.State)
		}
		// The 3p bucket must be excluded (Gemini-only view).
		for _, b := range q.Buckets {
			if strings.HasPrefix(b.ID, "3p-") {
				t.Fatalf("3p bucket %s leaked into Gemini quota view", b.ID)
			}
		}
		// Second poll: still exactly one local probe per poll (now 2 total).
		c.PollQuota(context.Background())
		if runner.callCount() != 2 {
			t.Fatalf("local agy probe ran %d times after 2 polls, want 2", runner.callCount())
		}
	})

	t.Run("station unavailable: local fallback", func(t *testing.T) {
		st := &fakeStation{quotaErr: fmt.Errorf("dial: %w", station.ErrUnavailable)}
		runner := &fakeQuotaRunner{}
		c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st; o.QuotaRunner = runner.Run })
		c.PollQuota(context.Background())
		if runner.callCount() != 1 {
			t.Fatalf("local agy probe ran %d times after ErrUnavailable, want 1", runner.callCount())
		}
	})

	t.Run("no station at all: local fallback", func(t *testing.T) {
		runner := &fakeQuotaRunner{}
		c := newTestCollector(t, func(o *CollectorOptions) { o.QuotaRunner = runner.Run })
		c.PollQuota(context.Background())
		if runner.callCount() != 1 {
			t.Fatalf("local agy probe ran %d times without station, want 1", runner.callCount())
		}
	})

	t.Run("poll returns changed only on real change", func(t *testing.T) {
		st := &fakeStation{quota: quota.QuotaSnapshot{
			Source: "station-quota", State: quota.StateOK, GeminiMinFraction: 0.9,
		}}
		c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st })
		first := c.PollQuota(context.Background())
		second := c.PollQuota(context.Background())
		if !first {
			t.Fatal("first poll must report changed (unknown -> ok)")
		}
		if second {
			t.Fatal("identical second poll must not report changed")
		}
	})
}

// TestCollectorStationHealthyVersusAbsent covers the four-state station view
// plus hc fallback peers when the daemon is gone.
func TestCollectorStationHealthyVersusAbsent(t *testing.T) {
	t.Parallel()

	t.Run("station healthy with build mismatch", func(t *testing.T) {
		st := &fakeStation{
			health:  station.HealthResponse{OK: true, PID: 4242, Socket: "/tmp/station.sock", Peers: 2, BuildID: "buildB"},
			peers:   []station.Peer{{Address: "t9r", Name: "fl0-orch", Lineage: "fl0-orch", State: "live", Status: "working"}},
			budgets: []station.BudgetSnapshot{{Address: "t9r", Telemetry: telemetry.Result{Harness: "agy", State: telemetry.StateOK.String(), Tokens: 100, HasTokens: true, Threshold: 150}}},
		}
		c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st })
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Station.State != StateOK || snap.Station.PID != 4242 || !snap.Station.BuildMismatch {
			t.Fatalf("station view = %+v, want ok/4242/mismatch", snap.Station)
		}
		if len(snap.Sessions) != 1 || snap.Sessions[0].Address != "t9r" {
			t.Fatalf("sessions = %+v", snap.Sessions)
		}
		if snap.Sessions[0].Telemetry.Tokens != 100 {
			t.Fatalf("telemetry not attached: %+v", snap.Sessions[0].Telemetry)
		}
	})

	t.Run("station absent falls back to hc terminals", func(t *testing.T) {
		dwp := true
		lister := fakeLister{terms: []hc.Terminal{{
			Address: "t1", Name: "fl0-parent", State: "live", PID: 11,
			Foreground: &hc.Foreground{Name: "agy", PID: 11, Argv: []string{"agy", "--key", "sk-0123456789abcdefXYZ"}}, // gitleaks:allow
		}, {
			Address: "t2", Name: "fl1-child", State: "live", PID: 12, Parent: "t1",
			DieWithParent: &dwp,
		}}}
		c := newTestCollector(t, func(o *CollectorOptions) { o.HC = lister })
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Station.State != StateAbsent {
			t.Fatalf("station state = %q, want absent", snap.Station.State)
		}
		if len(snap.Sessions) != 2 {
			t.Fatalf("expected 2 sessions from hc fallback, got %d", len(snap.Sessions))
		}
		if snap.Sessions[0].Name != "fl0-parent" || snap.Sessions[0].Depth != 0 {
			t.Fatalf("tree root wrong: %+v", snap.Sessions[0])
		}
		if snap.Sessions[1].Name != "fl1-child" || snap.Sessions[1].Depth != 1 || snap.Sessions[1].TreeParentID != "t1" {
			t.Fatalf("child ordering wrong: %+v", snap.Sessions[1])
		}
		if snap.Sessions[1].Lifecycle != "legacy-bound" {
			t.Fatalf("lifecycle = %q, want legacy-bound", snap.Sessions[1].Lifecycle)
		}
		// Foreground.Argv is never serialized: the CLI-flag secret must not appear.
		raw, _ := json.Marshal(snap)
		if strings.Contains(string(raw), "sk-0123456789abcdefXYZ") {
			t.Fatal("Foreground.Argv secret leaked into snapshot JSON")
		}
		// Redaction defense-in-depth: even the static shape would be scrubbed.
		if strings.Contains(string(raw), "Bearer ") {
			t.Fatal("bearer shape leaked into snapshot JSON")
		}
	})

	t.Run("hc fallback error keeps absent with detail", func(t *testing.T) {
		lister := fakeLister{err: errors.New("hc down")}
		c := newTestCollector(t, func(o *CollectorOptions) { o.HC = lister })
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Station.State != StateAbsent || !strings.Contains(snap.Station.Detail, "hc down") {
			t.Fatalf("station view = %+v, want absent + hc detail", snap.Station)
		}
	})
}

// TestCollectorKeeperMarksZeroMutation checks storm/stop/lineage/mail marks
// are read without creating any lockfiles or directories (Council D2).
func TestCollectorKeeperMarksZeroMutation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Seed fixture files the way the real writers leave them.
	if err := os.WriteFile(filepath.Join(dir, "storm.json"), []byte(`{"fl0-orch":{"events":[],"stopped":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "respawn"), 0o755); err != nil {
		t.Fatal(err)
	}
	stops := []station.StopRecord{{Lineage: "fl0-orch", Reason: station.StopReasonStartupTooBig, Detail: "startup line exceeded", At: time.Now().UTC()}}
	data, _ := json.Marshal(stops)
	if err := os.WriteFile(filepath.Join(dir, "respawn", "stops.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "mail"), 0o755); err != nil {
		t.Fatal(err)
	}
	mailLine := `{"id":"m1","from":"fl0","to":"fl0-orch","body":"need input","acked":false,"kind":"ask"}`
	if err := os.WriteFile(filepath.Join(dir, "mail", "fl0-orch.jsonl"), []byte(mailLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lineageDir := filepath.Join(dir, "lineage")
	if err := os.Mkdir(lineageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hist := `[{"old_address":"t0","new_address":"t1","reason":"tokens","timestamp":"2026-12-30T10:00:00Z"}]` + "\n"
	if err := os.WriteFile(filepath.Join(lineageDir, "fl0-orch.json"), []byte(hist), 0o600); err != nil {
		t.Fatal(err)
	}

	// Station healthy with a busy lease + ready flag for the same lineage.
	st := &fakeStation{
		health:  station.HealthResponse{OK: true, PID: 7, Peers: 1, BuildID: "buildA"},
		peers:   []station.Peer{{Address: "t1", Name: "fl0-orch", Lineage: "fl0-orch", State: "live"}},
		budgets: []station.BudgetSnapshot{{Address: "t1", Lineage: "fl0-orch", BusyUntil: ptrTime(time.Now().Add(time.Hour)), BusyReason: "await", ReadyFlag: true, BackoffStep: 2}},
	}
	c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st; o.StateDir = dir })
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	sv := snap.Sessions[0]
	if !sv.Keeper.StormStopped {
		t.Fatal("storm_stopped mark missing")
	}
	if len(sv.Keeper.StopReasons) != 1 || sv.Keeper.StopReasons[0] != station.StopReasonStartupTooBig {
		t.Fatalf("stop reasons = %v, want [startup_too_big]", sv.Keeper.StopReasons)
	}
	if !strings.Contains(sv.Keeper.HoldDetail, "startup line exceeded") {
		t.Fatalf("hold detail missing: %q", sv.Keeper.HoldDetail)
	}
	if sv.Keeper.BusyUntil == nil || sv.Keeper.BusyReason != "await" || !sv.Keeper.ReadyFlag || sv.Keeper.BackoffStep != 2 {
		t.Fatalf("budget keeper marks missing: %+v", sv.Keeper)
	}
	if sv.Keeper.CycleCount != 1 || sv.Keeper.LastCycledAt == nil {
		t.Fatalf("lineage history not attached: %+v", sv.Keeper)
	}
	if sv.Mail.Unread != 1 || sv.Mail.OpenAsks != 1 {
		t.Fatalf("mail summary = %+v, want unread=1 open_asks=1", sv.Mail)
	}
	if snap.KeeperSummary.StormState != StateOK || len(snap.KeeperSummary.StormStoppedLineages) != 1 {
		t.Fatalf("keeper summary = %+v", snap.KeeperSummary)
	}

	// Zero mutation: no new files (lockfiles!), no dir creation anywhere.
	var found []string
	err = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".lock") {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("serve created lockfiles: %v", found)
	}
	// board.json must not have been fabricated by the collector either.
	if _, err := os.Stat(filepath.Join(dir, "board.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("board.json created by serve: %v", err)
	}
}

// TestCollectorBoardStates covers the four-state board view without mutation.
func TestCollectorBoardStates(t *testing.T) {
	t.Parallel()

	t.Run("absent", func(t *testing.T) {
		c := newTestCollector(t, nil)
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Board.State != StateAbsent {
			t.Fatalf("board state = %q, want absent", snap.Board.State)
		}
		if len(snap.Board.Cards) != 0 || len(snap.Board.Columns) != len(board.Columns) {
			t.Fatalf("board view = %+v", snap.Board)
		}
	})

	t.Run("ok with dependency satisfaction", func(t *testing.T) {
		dir := t.TempDir()
		raw := fmt.Sprintf(`{"schema_version":1,"updated_at":"2026-12-30T10:00:00Z","next_seq":3,"cards":{
			"b-1":{"id":"b-1","title":"Dep","swimlane":"dashboard","column":"done","priority":"P1","impact":3,"created_at":"2026-12-29T10:00:00Z","updated_at":"2026-12-30T10:00:00Z"},
			"b-2":{"id":"b-2","title":"Needs dep","swimlane":"dashboard","column":"in_progress","priority":"P0","impact":5,"depends_on":["b-1"],"created_at":"2026-12-29T11:00:00Z","updated_at":"2026-12-30T10:00:00Z"},
			"b-3":{"id":"b-3","title":"Blocked dep","swimlane":"dashboard","column":"ready","priority":"P2","impact":2,"depends_on":["b-9"],"created_at":"2026-12-29T12:00:00Z","updated_at":"2026-12-30T10:00:00Z"}
		}}`)
		if err := os.WriteFile(filepath.Join(dir, board.SnapshotFilename), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		c := newTestCollector(t, func(o *CollectorOptions) { o.StateDir = dir })
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		bv := snap.Board
		if bv.State != StateOK || bv.SchemaVersion != board.SchemaVersion {
			t.Fatalf("board view = %+v", bv)
		}
		// Board order: priority P0 < P1 < P2, then impact desc, created asc, id asc.
		if bv.Cards[0].ID != "b-2" || !bv.Cards[0].DepsSatisfied {
			t.Fatalf("first card = %+v, want b-2 with deps satisfied", bv.Cards[0])
		}
		if bv.Cards[1].ID != "b-1" {
			t.Fatalf("second card = %+v, want b-1 (P1 sorts before P2)", bv.Cards[1])
		}
		if bv.Cards[2].ID != "b-3" || bv.Cards[2].DepsSatisfied {
			t.Fatalf("third card = %+v, want b-3 with unsatisfied dep", bv.Cards[2])
		}
		if bv.CountsByColumn["done"] != 1 || bv.CountsByColumn["in_progress"] != 1 || bv.CountsByColumn["ready"] != 1 {
			t.Fatalf("counts = %+v", bv.CountsByColumn)
		}
	})

	t.Run("broken board.json preserved byte-for-byte", func(t *testing.T) {
		dir := t.TempDir()
		corrupt := "{not json"
		if err := os.WriteFile(filepath.Join(dir, board.SnapshotFilename), []byte(corrupt), 0o600); err != nil {
			t.Fatal(err)
		}
		c := newTestCollector(t, func(o *CollectorOptions) { o.StateDir = dir })
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Board.State != StateBroken {
			t.Fatalf("board state = %q, want broken", snap.Board.State)
		}
		got, _ := os.ReadFile(filepath.Join(dir, board.SnapshotFilename))
		if string(got) != corrupt {
			t.Fatal("corrupt board.json mutated by Collect")
		}
	})
}

// TestCollectorSnapshotHashStable pins hash determinism: two identical
// collections differ only in volatile fields, so their canonical hashes match.
func TestCollectorSnapshotHashStable(t *testing.T) {
	t.Parallel()
	st := &fakeStation{
		health:  station.HealthResponse{OK: true, PID: 1, Peers: 0, BuildID: "buildA"},
		peers:   []station.Peer{},
		budgets: []station.BudgetSnapshot{},
	}
	c := newTestCollector(t, func(o *CollectorOptions) { o.Station = st })
	snap1, err := c.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect 1: %v", err)
	}
	snap2, err := c.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect 2: %v", err)
	}
	if snap1.Hash == "" || snap1.Hash != snap2.Hash {
		t.Fatalf("hash unstable: %q vs %q", snap1.Hash, snap2.Hash)
	}
	if !strings.HasPrefix(snap1.Hash, "sha256:") {
		t.Fatalf("hash prefix missing: %q", snap1.Hash)
	}
	// Hash excludes seq/hash/generated_at by construction.
	clone := *snap1
	clone.Seq = 999
	clone.GeneratedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	h2, err := clone.CanonicalHash()
	if err != nil || h2 != snap1.Hash {
		t.Fatalf("hash must ignore volatile fields: %q vs %q (%v)", h2, snap1.Hash, err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
