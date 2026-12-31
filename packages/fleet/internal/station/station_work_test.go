package station

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

// --- mail triage ---

func TestShouldRingKind_Triage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		kind         string
		subtreeQuiet bool
		digestDue    bool
		want         bool
	}{
		{"note", false, false, true},
		{"ask", false, false, true},
		{"answer", false, false, true},
		{"system", false, false, true},
		{"status", false, false, false},
		{"done", false, false, false},
		{"status", true, false, true},
		{"status", false, true, true},
		{"done", true, true, true},
		{"NOTE", false, false, true},
		{"Done", false, false, false},
		{"unknown-kind", false, false, true},
		{"", false, false, true},
	}
	for _, tc := range tests {
		if got := ShouldRingKind(tc.kind, tc.subtreeQuiet, tc.digestDue); got != tc.want {
			t.Errorf("ShouldRingKind(%q, %v, %v) = %v, want %v", tc.kind, tc.subtreeQuiet, tc.digestDue, got, tc.want)
		}
	}
}

func TestReRingDelay_Schedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute}
	for i, w := range want {
		if got := ReRingDelay(i); got != w {
			t.Errorf("ReRingDelay(%d) = %v, want %v", i, got, w)
		}
	}
	if got := ReRingDelay(4); got != 0 {
		t.Errorf("ReRingDelay(4) = %v, want 0 (stop)", got)
	}
	if got := ReRingDelay(99); got != 0 {
		t.Errorf("ReRingDelay(99) = %v, want 0 (stop)", got)
	}
	if got := ReRingDelay(-1); got != want[0] {
		t.Errorf("ReRingDelay(-1) = %v, want %v", got, want[0])
	}
}

// --- two-phase cutover recheck ---

func TestVerifyCutoverUnchanged(t *testing.T) {
	t.Parallel()
	before := TerminalSnapshot{
		Turn:              "agent:4242",
		Status:            "idle",
		ActiveWork:        false,
		LiveBoundChildren: false,
	}
	if err := VerifyCutoverUnchanged(before, before); err != nil {
		t.Fatalf("identical snapshots: %v", err)
	}
	tests := []struct {
		name  string
		after TerminalSnapshot
		want  string
	}{
		{"turn changed", TerminalSnapshot{Turn: "agent:4243", Status: "idle"}, "turn"},
		{"status changed", TerminalSnapshot{Turn: "agent:4242", Status: "working"}, "status"},
		{"active work started", TerminalSnapshot{Turn: "agent:4242", Status: "idle", ActiveWork: true}, "active work"},
		{"bound children appeared", TerminalSnapshot{Turn: "agent:4242", Status: "idle", LiveBoundChildren: true}, "live bound children"},
	}
	for _, tc := range tests {
		err := VerifyCutoverUnchanged(before, tc.after)
		if err == nil {
			t.Fatalf("%s: want error, got nil", tc.name)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error %q, want it to cite %q", tc.name, err.Error(), tc.want)
		}
	}
}

// --- storm guard ---

func TestStormGuard_WindowLatchAndClear(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewStormGuard(StormGuardOptions{
		Window: time.Hour,
		Limit:  4,
		Now:    func() time.Time { return now },
	})

	lin := "lin-storm"
	// Events older than the window do not count toward the limit.
	for i := 0; i < 3; i++ {
		g.Record(lin, now.Add(-2*time.Hour))
	}
	if g.Stopped(lin) {
		t.Fatalf("stopped before 4 events inside the window")
	}
	for i := 0; i < 3; i++ {
		g.Record(lin, now)
	}
	if g.Stopped(lin) {
		t.Fatalf("stopped at 3 events inside the window")
	}
	g.Record(lin, now)
	if !g.Stopped(lin) {
		t.Fatalf("not stopped after 4 respawns inside the window")
	}
	if g.Allow(lin) {
		t.Fatalf("Allow() must refuse a storm-stopped lineage")
	}

	// Stopped lineages never auto-expire, even long after the window.
	g.Record(lin, now.Add(10*time.Hour))
	if !g.Stopped(lin) {
		t.Fatalf("storm stop must never auto-expire")
	}

	// ClearStorm waives the stop.
	g.ClearStorm(lin)
	if g.Stopped(lin) {
		t.Fatalf("ClearStorm must reset the stop latch")
	}
	if !g.Allow(lin) {
		t.Fatalf("Allow() must accept after ClearStorm")
	}

	// A different lineage is unaffected.
	if g.Stopped("lin-other") {
		t.Fatalf("unrelated lineage must not be stopped")
	}
}

func TestStormGuard_ClearStormIsOneTimeWaiver(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewStormGuard(StormGuardOptions{
		Window: time.Hour,
		Limit:  4,
		Now:    func() time.Time { return now },
	})

	lin := "lin-one-shot"
	for i := 0; i < 4; i++ {
		g.Record(lin, now)
	}
	if !g.Stopped(lin) {
		t.Fatalf("expected %s to be stopped after 4 records", lin)
	}

	// ClearStorm grants a single waiver (not 4 fresh retries).
	g.ClearStorm(lin)
	if !g.Allow(lin) {
		t.Fatalf("expected Allow() true immediately after ClearStorm")
	}

	// The very next respawn inside the window re-latches the lineage.
	g.Record(lin, now.Add(time.Minute))
	if !g.Stopped(lin) {
		t.Fatalf("expected %s to re-latch after 1 post-waiver respawn inside window (got fresh retries instead of 1-time waiver)", lin)
	}
}

func TestStormGuard_PersistedAndInMemory(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := now
	nowFn := func() time.Time { return clock }

	path := t.TempDir() + "/storm/state.json"
	g1 := NewStormGuard(StormGuardOptions{StatePath: path, Now: nowFn})
	for i := 0; i < 4; i++ {
		g1.Record("lin-persist", clock)
	}
	if !g1.Stopped("lin-persist") {
		t.Fatalf("g1 not stopped after 4 records")
	}

	// A fresh guard loading the same state stays stopped.
	g2 := NewStormGuard(StormGuardOptions{StatePath: path, Now: nowFn})
	if !g2.Stopped("lin-persist") {
		t.Fatalf("persisted storm stop lost across guard instances")
	}
	g2.ClearStorm("lin-persist")

	// The waiver persists too.
	g3 := NewStormGuard(StormGuardOptions{StatePath: path, Now: nowFn})
	if g3.Stopped("lin-persist") {
		t.Fatalf("waived stop must stay waived across instances")
	}

	// In-memory guards work without a path.
	g4 := NewStormGuard(StormGuardOptions{Now: nowFn})
	g4.Record("lin-mem", clock)
	g4.Record("lin-mem", clock)
	g4.Record("lin-mem", clock)
	g4.Record("lin-mem", clock)
	if !g4.Stopped("lin-mem") {
		t.Fatalf("in-memory guard must latch storms")
	}
}

func TestStormGuard_NamespacedCIFailLatchAndEviction(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	g := NewStormGuard(StormGuardOptions{
		Window:  time.Hour,
		Limit:   DefaultStormLimit,
		MaxKeys: 3,
		Now:     func() time.Time { return now },
	})

	ciMain := StormKey(StormNamespaceCI, "main")
	ciFeat := StormKey(StormNamespaceCI, "feat/x")
	runRoot := StormKey(StormNamespaceRun, "root-lin")

	// 4 consecutive ci-fail events latch ci:main stopped so the 5th is refused.
	for i := 0; i < 4; i++ {
		if !g.Allow(ciMain) {
			t.Fatalf("ci:main refused early at attempt %d", i+1)
		}
		g.Record(ciMain, now.Add(time.Duration(i)*time.Minute))
	}
	if g.Allow(ciMain) || !g.Stopped(ciMain) {
		t.Fatalf("expected ci:main latched stopped after 4 failures (5th refused)")
	}
	// Other namespaces remain independent.
	if !g.Allow(ciFeat) || !g.Allow(runRoot) {
		t.Fatalf("unrelated namespaces must remain allowed")
	}

	// Fill remaining slots with non-stopped keys.
	g.Record(ciFeat, now.Add(5*time.Minute))
	g.Record(runRoot, now.Add(6*time.Minute))
	if got := len(g.states); got != 3 {
		t.Fatalf("len(states) = %d, want 3", got)
	}

	// Adding a 4th key evicts the oldest non-stopped key (ci:feat/x) and
	// preserves the stopped ci:main latch.
	ciHotfix := StormKey(StormNamespaceCI, "hotfix")
	g.Record(ciHotfix, now.Add(7*time.Minute))
	if got := len(g.states); got != 3 {
		t.Fatalf("len(states) = %d after eviction, want <= 3", got)
	}
	if !g.Stopped(ciMain) {
		t.Fatalf("stopped key ci:main should not be evicted while non-stopped keys exist")
	}
	if _, ok := g.states[ciFeat]; ok {
		t.Fatalf("expected oldest non-stopped key %q to be evicted", ciFeat)
	}

	// Even when all keys are stopped, bounded eviction caps memory at MaxKeys.
	for _, k := range []string{runRoot, ciHotfix} {
		for i := 0; i < 4; i++ {
			g.Record(k, now.Add(10*time.Minute))
		}
	}
	ciOverflow := StormKey(StormNamespaceCI, "overflow")
	g.Record(ciOverflow, now.Add(20*time.Minute))
	if got := len(g.states); got != 3 {
		t.Fatalf("len(states) = %d under all-stopped overflow, want <= 3", got)
	}
	if _, ok := g.states[ciOverflow]; !ok {
		t.Fatalf("newly recorded key %q must remain present after eviction", ciOverflow)
	}
}

// --- server integration: work_running hold and storm stop ---

type fakeProbe struct {
	res WorkProbeResult
	err error
}

func (f *fakeProbe) Probe(int) (WorkProbeResult, error) { return f.res, f.err }

func workHoldRunner() *fakeRunner {
	return &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOwner", Name: "fl1-coder-1", State: "live", PID: 4242,
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-owner",
					"fleet.harness": "opencode",
				},
			},
		},
		readByID: map[string]string{"tOwner": "160.0K (16%)"},
	}
}

func newWorkHoldServer(t *testing.T, runner *fakeRunner, probe ActiveWorkProbe, guard *StormGuard) *Server {
	t.Helper()
	var mu sync.Mutex
	runner.cycleRecord = &mu
	return NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			AutoRespawn:     true,
			RespawnTokens:   150000,
			ActiveWorkProbe: probe,
			StormGuard:      guard,
			CycleFunc: func(_ context.Context, addr string) error {
				runner.recordCycle(addr)
				return nil
			},
		},
	})
}

func TestServer_WorkRunningHoldsAutoCycle(t *testing.T) {
	t.Parallel()

	t.Run("work_running holds the cycle", func(t *testing.T) {
		runner := workHoldRunner()
		srv := newWorkHoldServer(t, runner, &fakeProbe{res: WorkRunning}, nil)
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none while work_running", got)
		}
		srv.budgetMu.Lock()
		lastErr := srv.respawnStates["lin-owner"].LastError
		srv.budgetMu.Unlock()
		if !strings.Contains(lastErr, "active tool subprocess") {
			t.Fatalf("LastError = %q, want hold reason mentioning active tool subprocess", lastErr)
		}
	})

	t.Run("no_work lets the cycle proceed", func(t *testing.T) {
		runner := workHoldRunner()
		srv := newWorkHoldServer(t, runner, &fakeProbe{res: NoWork}, nil)
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		got := runner.cycledList()
		if len(got) != 1 || got[0] != "tOwner" {
			t.Fatalf("cycled = %v, want [tOwner]", got)
		}
	})

	t.Run("no_process_view defers to the status gate", func(t *testing.T) {
		runner := workHoldRunner()
		srv := newWorkHoldServer(t, runner, &fakeProbe{res: NoProcessView, err: ErrNoProcessView}, nil)
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		got := runner.cycledList()
		if len(got) != 1 || got[0] != "tOwner" {
			t.Fatalf("cycled = %v, want [tOwner] (no process view must not block the status-based gate)", got)
		}
	})
}

func TestServer_StormGuardStopsAutoCycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	t.Run("stopped lineage is never auto-cycled", func(t *testing.T) {
		runner := workHoldRunner()
		guard := NewStormGuard(StormGuardOptions{Limit: 4, Window: time.Hour, Now: func() time.Time { return now }})
		for i := 0; i < 4; i++ {
			guard.Record("lin-owner", now)
		}
		srv := newWorkHoldServer(t, runner, nil, guard)
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none for storm-stopped lineage", got)
		}
	})

	t.Run("ClearStorm waiver re-enables cycling", func(t *testing.T) {
		runner := workHoldRunner()
		guard := NewStormGuard(StormGuardOptions{Limit: 4, Window: time.Hour, Now: func() time.Time { return now }})
		for i := 0; i < 4; i++ {
			guard.Record("lin-owner", now)
		}
		guard.ClearStorm("lin-owner")
		srv := newWorkHoldServer(t, runner, nil, guard)
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		got := runner.cycledList()
		if len(got) != 1 || got[0] != "tOwner" {
			t.Fatalf("cycled = %v, want [tOwner] after waiver", got)
		}
	})

	t.Run("cycles are recorded toward the storm limit", func(t *testing.T) {
		runner := workHoldRunner()
		guard := NewStormGuard(StormGuardOptions{Limit: 2, Window: time.Hour, Now: func() time.Time { return now }})
		srv := newWorkHoldServer(t, runner, nil, guard)
		// First cycle: allowed and recorded.
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() #1 error: %v", err)
		}
		if len(runner.cycledList()) != 1 {
			t.Fatalf("first CheckBudgets must cycle once: %v", runner.cycledList())
		}
		// Second cycle: allowed and recorded; limit reached.
		runner.resetCycles()
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() #2 error: %v", err)
		}
		// Third cycle must be storm-stopped.
		runner.resetCycles()
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() #3 error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none once the storm limit is reached", got)
		}
		if !guard.Stopped("lin-owner") {
			t.Fatalf("guard must be stopped after reaching the limit")
		}
	})
}

func TestFlushPending_ShouldRingKindAndReRingDelay(t *testing.T) {
	t.Parallel()

	t.Run("ShouldRingKind suppresses status while ask is unacked until digestDue", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "t1", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{"fleet": "1", "fleet.lineage": "lin-orch"},
				},
			},
		}
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options: ServerOptions{
				DigestInterval: 15 * time.Minute,
				Now:            func() time.Time { return now },
			},
		})
		if _, err := mail.Append(stateDir, "lin-orch", mail.Message{From: "w1", To: "lin-orch", Body: "need help", Kind: "ask"}); err != nil {
			t.Fatalf("append ask: %v", err)
		}
		if _, err := mail.Append(stateDir, "lin-orch", mail.Message{From: "w2", To: "lin-orch", Body: "still working", Kind: "status"}); err != nil {
			t.Fatalf("append status: %v", err)
		}

		// First flush: ask rings immediately; status is suppressed because subtreeQuiet=false.
		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #1: %v", err)
		}
		runner.mu.Lock()
		sent1 := len(runner.sent)
		firstMsg := ""
		if sent1 > 0 {
			firstMsg = runner.sent[0][1]
		}
		runner.mu.Unlock()
		if sent1 != 1 || !strings.Contains(firstMsg, "need help") {
			t.Fatalf("flush #1 sent %d msgs (first=%q), want 1 (ask only)", sent1, firstMsg)
		}

		// After DigestInterval elapses, digestDue=true so status rings.
		now = now.Add(15 * time.Minute)
		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #2: %v", err)
		}
		runner.mu.Lock()
		gotStatus := false
		for _, s := range runner.sent {
			if strings.Contains(s[1], "still working") {
				gotStatus = true
			}
		}
		runner.mu.Unlock()
		if !gotStatus {
			t.Fatalf("expected status digest to ring once digestDue=true; sent=%v", runner.sent)
		}
	})

	t.Run("Delivered mail is never re-sent as time passes", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "t1", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{"fleet": "1", "fleet.lineage": "lin-orch"},
				},
			},
		}
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options: ServerOptions{
				Now: func() time.Time { return now },
			},
		})
		if _, err := mail.Append(stateDir, "lin-orch", mail.Message{From: "w1", To: "lin-orch", Body: "ping", Kind: "note"}); err != nil {
			t.Fatalf("append note: %v", err)
		}
		sentCount := func() int {
			runner.mu.Lock()
			defer runner.mu.Unlock()
			return len(runner.sent)
		}

		// Initial delivery at t=0 -> 1.
		_ = srv.FlushPending(context.Background())
		if got := sentCount(); got != 1 {
			t.Fatalf("t=0 sent=%d, want 1", got)
		}
		// Delivery is idempotent per (lineage, message id): no re-ring
		// escalation may ever re-paste a delivered message, however long the
		// recipient stays unacked (unacked sessions get replays only by
		// reading the mailbox, never from the flush loop).
		for _, step := range []struct {
			d time.Duration
			l string
		}{
			{5 * time.Minute, "t=5m"},
			{10 * time.Minute, "t=15m"},
			{20 * time.Minute, "t=35m"},
			{40 * time.Minute, "t=75m"},
			{5 * time.Hour, "t=5h+"},
		} {
			now = now.Add(step.d)
			_ = srv.FlushPending(context.Background())
			if got := sentCount(); got != 1 {
				t.Fatalf("%s sent=%d, want 1 (delivered mail is never re-sent)", step.l, got)
			}
		}
	})
}
