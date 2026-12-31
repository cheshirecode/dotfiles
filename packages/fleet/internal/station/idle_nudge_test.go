package station

import (
	"strings"
	"testing"
	"time"
)

func TestIdleCoordinatorNudger_ThresholdBoundaryAndLanes(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	nudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled: true,
		HasPendingWork: func() (bool, string) {
			return true, "2 ready board cards"
		},
	})

	obs := []IdleCoordinatorObservation{
		{Addr: "tOrch", Name: "fl1-orchestrator-1", Lineage: "lin-orch", Lane: "fleet-orchestrator", State: "live", Status: "idle"},
		{Addr: "tCoord", Name: "fl1-coord-1", Lineage: "lin-coord", Lane: "fleet-coordinator", State: "live", Status: "done"},
		{Addr: "tWorker", Name: "fl1-coder-1", Lineage: "lin-coder", Lane: "fleet-coder", State: "live", Status: "idle"},
		{Addr: "tExited", Name: "fl1-old-orch", Lineage: "lin-old", Lane: "fleet-orchestrator", State: "exited", Status: "idle"},
	}

	// First tick starts idle timers; no nudge yet.
	if got := nudger.Observe(obs, base); len(got) != 0 {
		t.Fatalf("initial Observe() = %+v, want none", got)
	}

	// Just before default 2m threshold: no nudge.
	if got := nudger.Observe(obs, base.Add(DefaultIdleCoordinatorNudgeAfter-time.Second)); len(got) != 0 {
		t.Fatalf("at 1m59s Observe() = %+v, want none", got)
	}

	// At exact 2m threshold: both live coordinators (orchestrator + coordinator) nudged; worker and exited ignored.
	got := nudger.Observe(obs, base.Add(DefaultIdleCoordinatorNudgeAfter))
	if len(got) != 2 {
		t.Fatalf("at 2m Observe() got %d nudges (%+v), want 2", len(got), got)
	}
	if got[0].Addr != "tOrch" || got[0].Attempt != 1 || got[0].MaxNudges != 3 || got[0].Reason != "2 ready board cards" {
		t.Fatalf("got[0] = %+v, want tOrch attempt 1/3 with reason", got[0])
	}
	if got[1].Addr != "tCoord" || got[1].Attempt != 1 || got[1].MaxNudges != 3 || got[1].Status != "done" {
		t.Fatalf("got[1] = %+v, want tCoord done attempt 1/3", got[1])
	}
	body := got[0].Body()
	if !strings.Contains(body, "2 ready board cards") || !strings.Contains(body, "nudge 1/3") || !strings.Contains(body, "tOrch") {
		t.Fatalf("Body() = %q, missing expected fields", body)
	}
}

func TestIdleCoordinatorNudger_ZeroPendingWorkSilence(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	obs := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle"},
	}

	// Nil HasPendingWork fails closed.
	nilNudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{Enabled: true})
	nilNudger.Observe(obs, base)
	if got := nilNudger.Observe(obs, base.Add(10*time.Minute)); len(got) != 0 {
		t.Fatalf("nil HasPendingWork Observe() = %+v, want none", got)
	}

	// False HasPendingWork emits zero nudges.
	quietNudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled:        true,
		HasPendingWork: func() (bool, string) { return false, "" },
	})
	quietNudger.Observe(obs, base)
	if got := quietNudger.Observe(obs, base.Add(10*time.Minute)); len(got) != 0 {
		t.Fatalf("false HasPendingWork Observe() = %+v, want none", got)
	}
}

func TestIdleCoordinatorNudger_ActiveChildSilence(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	nudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled:   true,
		IdleAfter: 1 * time.Minute,
		HasPendingWork: func() (bool, string) {
			return true, "1 queued merge"
		},
	})

	withChild := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle", LiveChildren: 1},
	}
	noChild := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle", LiveChildren: 0},
	}

	// Never nudges while a live child exists.
	nudger.Observe(withChild, base)
	if got := nudger.Observe(withChild, base.Add(5*time.Minute)); len(got) != 0 {
		t.Fatalf("with live child Observe() = %+v, want none", got)
	}

	// Once child finishes, a fresh idle window begins.
	tClear := base.Add(6 * time.Minute)
	if got := nudger.Observe(noChild, tClear); len(got) != 0 {
		t.Fatalf("just after child exited Observe() = %+v, want none", got)
	}
	if got := nudger.Observe(noChild, tClear.Add(59*time.Second)); len(got) != 0 {
		t.Fatalf("before threshold after child exited = %+v, want none", got)
	}
	if got := nudger.Observe(noChild, tClear.Add(1*time.Minute)); len(got) != 1 {
		t.Fatalf("at threshold after child exited = %+v, want 1 nudge", got)
	}
}

func TestIdleCoordinatorNudger_DebounceAndMaxNudgeCap(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	nudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled:   true,
		IdleAfter: 2 * time.Minute,
		Debounce:  3 * time.Minute,
		MaxNudges: 3,
		HasPendingWork: func() (bool, string) {
			return true, "queued start"
		},
	})
	obs := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle"},
	}

	// Start idle episode.
	if got := nudger.Observe(obs, base); len(got) != 0 {
		t.Fatalf("t=0 Observe() = %+v, want none", got)
	}

	// Nudge 1 fires at 2m.
	got := nudger.Observe(obs, base.Add(2*time.Minute))
	if len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("t=2m Observe() = %+v, want attempt 1", got)
	}

	// Debounced for the next 3m window.
	if got := nudger.Observe(obs, base.Add(2*time.Minute+10*time.Second)); len(got) != 0 {
		t.Fatalf("t=2m10s Observe() = %+v, want none (debounced)", got)
	}
	if got := nudger.Observe(obs, base.Add(5*time.Minute-time.Second)); len(got) != 0 {
		t.Fatalf("t=4m59s Observe() = %+v, want none (debounced)", got)
	}

	// Nudge 2 fires at 5m.
	got = nudger.Observe(obs, base.Add(5*time.Minute))
	if len(got) != 1 || got[0].Attempt != 2 {
		t.Fatalf("t=5m Observe() = %+v, want attempt 2", got)
	}

	// Nudge 3 fires at 8m.
	got = nudger.Observe(obs, base.Add(8*time.Minute))
	if len(got) != 1 || got[0].Attempt != 3 {
		t.Fatalf("t=8m Observe() = %+v, want attempt 3", got)
	}

	// Anti-storm cap reached: zero further nudges without progress.
	for _, offset := range []time.Duration{11 * time.Minute, 20 * time.Minute, 60 * time.Minute} {
		if got := nudger.Observe(obs, base.Add(offset)); len(got) != 0 {
			t.Fatalf("t=%s Observe() = %+v, want none (capped at 3)", offset, got)
		}
	}
}

func TestIdleCoordinatorNudger_ProgressResets(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hasWork := true
	nudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled:   true,
		IdleAfter: 1 * time.Minute,
		Debounce:  1 * time.Minute,
		MaxNudges: 2,
		HasPendingWork: func() (bool, string) {
			return hasWork, "ready card"
		},
	})
	idle := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle"},
	}
	working := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "working"},
	}
	spawned := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle", LiveChildren: 1},
	}

	// Exhaust cap (2/2 nudges).
	nudger.Observe(idle, base)
	if got := nudger.Observe(idle, base.Add(1*time.Minute)); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("initial nudge 1 = %+v, want attempt 1", got)
	}
	if got := nudger.Observe(idle, base.Add(2*time.Minute)); len(got) != 1 || got[0].Attempt != 2 {
		t.Fatalf("initial nudge 2 = %+v, want attempt 2", got)
	}
	if got := nudger.Observe(idle, base.Add(5*time.Minute)); len(got) != 0 {
		t.Fatalf("capped observe = %+v, want none", got)
	}

	// 1) Reset on working status.
	nudger.Observe(working, base.Add(6*time.Minute))
	nudger.Observe(idle, base.Add(7*time.Minute))
	if got := nudger.Observe(idle, base.Add(8*time.Minute)); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("after working reset nudge = %+v, want fresh attempt 1", got)
	}

	// 2) Reset on spawning a child.
	nudger.Observe(spawned, base.Add(9*time.Minute))
	nudger.Observe(idle, base.Add(10*time.Minute))
	if got := nudger.Observe(idle, base.Add(11*time.Minute)); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("after spawn reset nudge = %+v, want fresh attempt 1", got)
	}

	// 3) Reset on work drained.
	hasWork = false
	if got := nudger.Observe(idle, base.Add(12*time.Minute)); len(got) != 0 {
		t.Fatalf("while work drained = %+v, want none", got)
	}
	hasWork = true
	nudger.Observe(idle, base.Add(13*time.Minute))
	if got := nudger.Observe(idle, base.Add(14*time.Minute)); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("after work-drained reset nudge = %+v, want fresh attempt 1", got)
	}
}

func TestIdleCoordinatorNudger_DefaultOffAndEnvOptIn(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	obs := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle"},
	}

	// Default config (Enabled omitted/false) must emit zero nudges even when all conditions hold.
	defaultOff := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		IdleAfter: 1 * time.Minute,
		HasPendingWork: func() (bool, string) {
			return true, "ready card"
		},
	})
	if got := defaultOff.Observe(obs, base); len(got) != 0 {
		t.Fatalf("default-off t=0 Observe() = %+v, want none", got)
	}
	if got := defaultOff.Observe(obs, base.Add(10*time.Minute)); len(got) != 0 {
		t.Fatalf("default-off t=10m Observe() = %+v, want none", got)
	}

	// Env helper is strictly opt-in for "1".
	for _, tc := range []struct {
		val  string
		want bool
	}{
		{"", false},
		{"0", false},
		{"true", false},
		{"yes", false},
		{"1", true},
		{" 1 ", true},
	} {
		got := IdleCoordinatorNudgeEnabledFromEnv(func(k string) string {
			if k == IdleCoordinatorNudgeEnv {
				return tc.val
			}
			return ""
		})
		if got != tc.want {
			t.Fatalf("IdleCoordinatorNudgeEnabledFromEnv(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}

	// Opt-in via env helper emits normally when conditions hold.
	optedIn := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled: IdleCoordinatorNudgeEnabledFromEnv(func(k string) string {
			if k == IdleCoordinatorNudgeEnv {
				return "1"
			}
			return ""
		}),
		IdleAfter: 1 * time.Minute,
		HasPendingWork: func() (bool, string) {
			return true, "queued merge"
		},
	})
	if got := optedIn.Observe(obs, base); len(got) != 0 {
		t.Fatalf("opt-in t=0 Observe() = %+v, want none", got)
	}
	if got := optedIn.Observe(obs, base.Add(1*time.Minute)); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("opt-in t=1m Observe() = %+v, want 1 nudge attempt 1", got)
	}
}

func TestIdleCoordinatorNudger_OverrideAndBusyHoldSuppress(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	nudger := NewIdleCoordinatorNudger(IdleCoordinatorConfig{
		Enabled:   true,
		IdleAfter: 1 * time.Minute,
		HasPendingWork: func() (bool, string) {
			return true, "ready card"
		},
	})

	// 1) Explicit Suppress/override flag blocks nudges and resets timer.
	suppressed := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle", Suppress: true},
	}
	idle := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle"},
	}
	nudger.Observe(suppressed, base)
	if got := nudger.Observe(suppressed, base.Add(5*time.Minute)); len(got) != 0 {
		t.Fatalf("suppressed Observe() = %+v, want none", got)
	}
	// Clearing override starts a fresh IdleAfter window.
	tClear := base.Add(6 * time.Minute)
	if got := nudger.Observe(idle, tClear); len(got) != 0 {
		t.Fatalf("just after override cleared Observe() = %+v, want none", got)
	}
	if got := nudger.Observe(idle, tClear.Add(1*time.Minute)); len(got) != 1 {
		t.Fatalf("after override cleared + threshold Observe() = %+v, want 1 nudge", got)
	}

	// 2) Active BusyUntil hold suppresses nudges until expiry.
	busyUntil := base.Add(15 * time.Minute)
	busy := []IdleCoordinatorObservation{
		{Addr: "tOrch", Lane: "fleet-orchestrator", State: "live", Status: "idle", BusyUntil: &busyUntil},
	}
	if got := nudger.Observe(busy, base.Add(10*time.Minute)); len(got) != 0 {
		t.Fatalf("active BusyUntil Observe() = %+v, want none", got)
	}
	if got := nudger.Observe(busy, busyUntil.Add(-time.Second)); len(got) != 0 {
		t.Fatalf("just before BusyUntil expiry Observe() = %+v, want none", got)
	}
	// At expiry, a fresh IdleAfter window starts.
	if got := nudger.Observe(busy, busyUntil); len(got) != 0 {
		t.Fatalf("at BusyUntil expiry Observe() = %+v, want none", got)
	}
	if got := nudger.Observe(busy, busyUntil.Add(1*time.Minute)); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("after BusyUntil expiry + threshold Observe() = %+v, want 1 nudge attempt 1", got)
	}
}
