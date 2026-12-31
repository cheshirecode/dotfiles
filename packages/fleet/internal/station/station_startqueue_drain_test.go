package station

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

type drainTestRunner struct {
	peer       hc.Terminal
	spawnCalls atomic.Int32
}

func (r *drainTestRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && (args[0] == "new" || args[0] == "spawn" || args[0] == "start") {
		r.spawnCalls.Add(1)
	}
	if len(args) > 0 && args[0] == "ls" {
		b, _ := json.Marshal(struct {
			Terminals []hc.Terminal `json:"terminals"`
		}{Terminals: []hc.Terminal{r.peer}})
		return b, nil, 0, nil
	}
	if len(args) > 1 && args[0] == "get" && args[1] == r.peer.Address {
		b, _ := json.Marshal(r.peer)
		return b, nil, 0, nil
	}
	return []byte("{}"), nil, 0, nil
}

func intPtr(n int) *int { return &n }

func testGetenvWithFiles(limitsPath, budgetsPath string) func(string) string {
	return func(k string) string {
		switch k {
		case "HERDR_FLEET_LIMITS":
			return limitsPath
		case "HERDR_FLEET_BUDGETS":
			return budgetsPath
		default:
			return ""
		}
	}
}

func TestStartQueueDrainer_FIFOOrderAndDebounce(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	d := NewStartQueueDrainer(StartQueueDrainConfig{Debounce: 5 * time.Minute})
	bLocal := startqueue.BucketLocalTabs("team/a")
	bChild := startqueue.BucketChildren("lin-parent")

	entries := []startqueue.Entry{
		{ID: "q-1", Seq: 1, Buckets: []string{bLocal, bChild}, Parent: "lin-parent", Task: "oldest"},
		{ID: "q-2", Seq: 2, Buckets: []string{bLocal}, Lineage: "lin-req", Task: "second"},
		{ID: "q-3", Seq: 3, Buckets: []string{bChild}, Parent: "lin-parent", Task: "third"},
	}

	// Head entry q-1 is blocked on children:lin-parent even though local_tabs has room.
	// Both q-2 (shares bLocal) and q-3 (shares bChild) must wait behind q-1.
	slotsChildFull := SlotSnapshot{
		TotalLive:   1,
		ScopeCounts: map[string]int{"team/a": 1, "team": 1},
		ChildCounts: map[string]int{"lin-parent": 2},
	}
	limits := config.Limits{LocalTabs: intPtr(3), Children: intPtr(2)}
	if got := d.Plan(entries, slotsChildFull, limits, config.Budgets{}, t0); len(got) != 0 {
		t.Fatalf("expected FIFO head-of-line hold when oldest entry is blocked, got %+v", got)
	}

	// Free one child slot: only oldest entry q-1 is selected.
	slotsFree := SlotSnapshot{
		TotalLive:   1,
		ScopeCounts: map[string]int{"team/a": 1, "team": 1},
		ChildCounts: map[string]int{"lin-parent": 1},
	}
	got := d.Plan(entries, slotsFree, limits, config.Budgets{}, t0)
	if len(got) != 1 || got[0].Entry.ID != "q-1" || got[0].Recipient != "lin-parent" {
		t.Fatalf("got %+v, want single decision for q-1 -> lin-parent", got)
	}

	// Inside debounce window: remaining entries sharing bLocal/bChild wait.
	rem := entries[1:]
	if got := d.Plan(rem, slotsFree, limits, config.Budgets{}, t0.Add(2*time.Minute)); len(got) != 0 {
		t.Fatalf("expected debounce silence inside window, got %+v", got)
	}

	// After debounce window: q-2 (bLocal) and q-3 (bChild) share no buckets so both drain.
	got = d.Plan(rem, slotsFree, limits, config.Budgets{}, t0.Add(5*time.Minute))
	if len(got) != 2 || got[0].Entry.ID != "q-2" || got[0].Recipient != "lin-req" || got[1].Entry.ID != "q-3" {
		t.Fatalf("after debounce got %+v, want [q-2->lin-req, q-3->lin-parent]", got)
	}
}

func TestStartQueueDrain_SlotFullSilence(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		bucket  string
		slots   SlotSnapshot
		limits  config.Limits
		budgets config.Budgets
	}{
		{
			name:   "local_tabs cap full",
			bucket: startqueue.BucketLocalTabs("team/a"),
			slots:  SlotSnapshot{TotalLive: 2},
			limits: config.Limits{LocalTabs: intPtr(2)},
		},
		{
			name:    "total_local_tabs cap full",
			bucket:  startqueue.BucketLocalTabs("root"),
			slots:   SlotSnapshot{TotalLive: 3},
			budgets: config.Budgets{TotalLocalTabs: intPtr(3)},
		},
		{
			name:    "ancestor scope budget full",
			bucket:  startqueue.BucketLocalTabs("team/a"),
			slots:   SlotSnapshot{TotalLive: 2, ScopeCounts: map[string]int{"team": 2, "team/a": 1}},
			budgets: config.Budgets{Scopes: map[string]int{"team": 2}},
		},
		{
			name:   "children cap full",
			bucket: startqueue.BucketChildren("lin-p"),
			slots:  SlotSnapshot{TotalLive: 1, ChildCounts: map[string]int{"lin-p": 1}},
			limits: config.Limits{Children: intPtr(1)},
		},
		{
			name:   "unknown bucket fails closed",
			bucket: "memory:1024",
			slots:  SlotSnapshot{TotalLive: 0},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if BucketHasRoom(tc.bucket, tc.slots, tc.limits, tc.budgets) {
				t.Fatalf("BucketHasRoom(%q) = true, want false", tc.bucket)
			}
			d := NewStartQueueDrainer(StartQueueDrainConfig{})
			entries := []startqueue.Entry{{ID: "q-1", Seq: 1, Buckets: []string{tc.bucket}, Parent: "lin-p"}}
			if got := d.Plan(entries, tc.slots, tc.limits, tc.budgets, time.Now()); len(got) != 0 {
				t.Fatalf("Plan returned %+v, want empty", got)
			}
		})
	}
}

func TestCheckBudgets_StartQueueDrain_PopNotifyAndCorruptSafety(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	stateDir := filepath.Join(tmpDir, "state")
	limitsPath := filepath.Join(tmpDir, "limits.toml")
	budgetsPath := filepath.Join(tmpDir, "budgets.toml")
	if err := os.WriteFile(limitsPath, []byte("local_tabs = 2\nchildren = 2\n"), 0o600); err != nil {
		t.Fatalf("write limits.toml: %v", err)
	}
	if err := os.WriteFile(budgetsPath, []byte("scope:team = 2\n"), 0o600); err != nil {
		t.Fatalf("write budgets.toml: %v", err)
	}

	store := startqueue.NewStore(stateDir)
	bLocal := startqueue.BucketLocalTabs("team/a")
	e1, err := store.Enqueue(startqueue.Entry{
		ID:      "q-first",
		Buckets: []string{bLocal},
		Lane:    "fleet-coder",
		Parent:  "lin-orch",
		Lineage: "lin-caller",
		Task:    "first queued start",
	})
	if err != nil {
		t.Fatalf("Enqueue e1: %v", err)
	}
	e2, err := store.Enqueue(startqueue.Entry{
		ID:      "q-second",
		Buckets: []string{bLocal},
		Lane:    "fleet-coder",
		Parent:  "lin-orch",
		Task:    "second queued start",
	})
	if err != nil {
		t.Fatalf("Enqueue e2: %v", err)
	}

	// Plant corrupt and invalid JSON files in the queue directory.
	qDir := startqueue.Dir(stateDir)
	badJSON := filepath.Join(qDir, "00000000000000000001-bad.json")
	if err := os.WriteFile(badJSON, []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write badJSON: %v", err)
	}
	invalidJSON := filepath.Join(qDir, "00000000000000000002-invalid.json")
	if err := os.WriteFile(invalidJSON, []byte(`{"id":"","buckets":[]}`), 0o600); err != nil {
		t.Fatalf("write invalidJSON: %v", err)
	}

	// Track whether station ever attempts to spawn/create a terminal.
	peer := hc.Terminal{
		Address: "tLive1",
		Name:    "fl1-coder-1",
		State:   "live",
		Status:  &hc.Status{State: "working"},
		Labels: map[string]string{
			"fleet":                "1",
			"fleet.lineage":        "lin-w1",
			"fleet.parent_lineage": "lin-orch",
			"fleet.scope":          "team/a",
		},
	}
	runner := &drainTestRunner{peer: peer}

	now := time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(tmpDir, "station.sock"),
		StateDir:   stateDir,
		HC:         hc.New(runner),
		Options: ServerOptions{
			Getenv: testGetenvWithFiles(limitsPath, budgetsPath),
			Now:    func() time.Time { return now },
		},
	})

	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets: %v", err)
	}

	// Must never auto-spawn blindly inside station.
	if runner.spawnCalls.Load() != 0 {
		t.Fatalf("expected 0 spawn calls inside station, got %d", runner.spawnCalls.Load())
	}

	// Corrupt files quarantined safely; only e2 remains in queue.
	if _, err := os.Stat(badJSON); !os.IsNotExist(err) {
		t.Errorf("expected badJSON to be quarantined, stat err=%v", err)
	}
	if _, err := os.Stat(invalidJSON); !os.IsNotExist(err) {
		t.Errorf("expected invalidJSON to be quarantined, stat err=%v", err)
	}
	res, err := store.List(bLocal)
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != e2.ID {
		t.Fatalf("remaining entries = %+v, want only %s", res.Entries, e2.ID)
	}

	// Advisory mail delivered to parent lineage for oldest entry e1.
	msgs, err := mail.Inbox(stateDir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d inbox messages, want 1 (%+v)", len(msgs), msgs)
	}
	m := msgs[0]
	if m.From != "station" || m.Kind != systemNoticeKind || m.PeerRef != e1.ID {
		t.Fatalf("unexpected mail header: %+v", m)
	}
	if !strings.Contains(m.Body, e1.ID) || !strings.Contains(m.Body, "not auto-spawned") {
		t.Fatalf("unexpected mail body: %q", m.Body)
	}

	// Immediate second tick is debounced: e2 stays queued, no duplicate mail.
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("second CheckBudgets: %v", err)
	}
	res, err = store.List(bLocal)
	if err != nil {
		t.Fatalf("second store.List: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != e2.ID {
		t.Fatalf("debounced tick modified queue: %+v", res.Entries)
	}
	msgs, err = mail.Inbox(stateDir, "lin-orch", false)
	if err != nil {
		t.Fatalf("second mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("debounced tick sent extra mail: %+v", msgs)
	}
}

func TestCountSlots_ExcludesNonLivePeers(t *testing.T) {
	t.Parallel()

	snaps := []BudgetSnapshot{
		{Address: "t1", State: "live", Scope: "team/a", ParentLineage: "lin-p"},
		{Address: "t2", State: "", Scope: "team/b", ParentLineage: "lin-p"},
		{Address: "t3", State: "exited", Scope: "team/a", ParentLineage: "lin-p"},
	}
	got := CountSlots(snaps)
	if got.TotalLive != 2 {
		t.Fatalf("TotalLive = %d, want 2", got.TotalLive)
	}
	if got.ScopeCounts["team"] != 2 || got.ScopeCounts["team/a"] != 1 || got.ScopeCounts["team/b"] != 1 {
		t.Fatalf("unexpected ScopeCounts: %+v", got.ScopeCounts)
	}
	if got.ChildCounts["lin-p"] != 2 {
		t.Fatalf("ChildCounts[lin-p] = %d, want 2", got.ChildCounts["lin-p"])
	}
}
