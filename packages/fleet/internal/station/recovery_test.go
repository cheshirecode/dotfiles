package station

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLoopSupervisorHealthySilence(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	sup := NewLoopSupervisor()
	restarts := 0

	if err := sup.Register(LoopSpec{
		Name:     "mail-relay",
		MaxStall: 30 * time.Second,
		OnRestart: func(ev RecoveryEvent) error {
			restarts++
			return nil
		},
	}, t0); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Silence up to and including maxStall is healthy.
	if evs := sup.Check(t0.Add(30 * time.Second)); len(evs) != 0 {
		t.Fatalf("Check at maxStall = %+v, want none", evs)
	}
	if restarts != 0 {
		t.Fatalf("restarts = %d, want 0", restarts)
	}

	// Tick extends the healthy window.
	if !sup.RecordTick("mail-relay", t0.Add(25*time.Second)) {
		t.Fatal("RecordTick returned false for registered loop")
	}
	if evs := sup.Check(t0.Add(55 * time.Second)); len(evs) != 0 {
		t.Fatalf("Check within maxStall after tick = %+v, want none", evs)
	}
	if restarts != 0 {
		t.Fatalf("restarts = %d, want 0", restarts)
	}
}

func TestLoopSupervisorStallDetection(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	sup := NewLoopSupervisor()
	var got []RecoveryEvent

	if err := sup.Register(LoopSpec{
		Name:        "queue-drain",
		MaxStall:    30 * time.Second,
		MaxRestarts: 3,
		BaseBackoff: 10 * time.Second,
		OnRestart: func(ev RecoveryEvent) error {
			got = append(got, ev)
			return nil
		},
	}, t0); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// One second past maxStall triggers a stall restart.
	evs := sup.Check(t0.Add(31 * time.Second))
	if len(evs) != 1 {
		t.Fatalf("len(evs) = %d, want 1 (%+v)", len(evs), evs)
	}
	ev := evs[0]
	if ev.Action != ActionRestarted || ev.Reason != ReasonStall {
		t.Fatalf("event = %+v, want restarted/stall", ev)
	}
	if ev.RestartCount != 1 || ev.Backoff != 10*time.Second {
		t.Fatalf("event count/backoff = %d/%v, want 1/10s", ev.RestartCount, ev.Backoff)
	}
	if !strings.Contains(ev.Detail, "stalled") {
		t.Fatalf("event detail = %q, want stalled substring", ev.Detail)
	}
	if len(got) != 1 {
		t.Fatalf("callback calls = %d, want 1", len(got))
	}

	// Successful restart resets lastTick, so checking shortly after is healthy.
	if evs := sup.Check(t0.Add(45 * time.Second)); len(evs) != 0 {
		t.Fatalf("Check right after restart = %+v, want none", evs)
	}
}

func TestLoopSupervisorPanicExitRestart(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	sup := NewLoopSupervisor()
	var called int

	if err := sup.Register(LoopSpec{
		Name:        "capacity-notice",
		MaxStall:    time.Minute,
		MaxRestarts: 3,
		BaseBackoff: 5 * time.Second,
		OnRestart: func(ev RecoveryEvent) error {
			called++
			return nil
		},
	}, t0); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ev, panicked := sup.RunWithRecover("capacity-notice", t0.Add(5*time.Second), func() {
		panic("boom: nil pointer")
	})
	if !panicked {
		t.Fatal("expected panicked=true")
	}
	if ev.Action != ActionRestarted || ev.Reason != ReasonPanic {
		t.Fatalf("event = %+v, want restarted/panic", ev)
	}
	if !strings.Contains(ev.Detail, "boom: nil pointer") {
		t.Fatalf("detail = %q, want panic message", ev.Detail)
	}
	if called != 1 {
		t.Fatalf("callback calls = %d, want 1", called)
	}

	snap, ok := sup.Snapshot("capacity-notice")
	if !ok {
		t.Fatal("Snapshot returned ok=false")
	}
	if snap.RestartCount != 1 || snap.LastReason != ReasonPanic {
		t.Fatalf("snapshot = %+v, want RestartCount=1 LastReason=panic", snap)
	}
}

func TestLoopSupervisorBackoffProgression(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	sup := NewLoopSupervisor()
	var restarts []time.Duration

	if err := sup.Register(LoopSpec{
		Name:        "keeper",
		MaxStall:    10 * time.Second,
		MaxRestarts: 5,
		BaseBackoff: 5 * time.Second,
		MaxBackoff:  15 * time.Second,
		OnRestart: func(ev RecoveryEvent) error {
			restarts = append(restarts, ev.Backoff)
			return nil
		},
	}, t0); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Attempt 1: 5s backoff.
	ev := sup.RecordExit("keeper", ReasonExit, "exited 1", t0)
	if ev.Action != ActionRestarted || ev.Backoff != 5*time.Second {
		t.Fatalf("attempt 1 = %+v, want restarted with 5s backoff", ev)
	}

	// Before backoff elapses, restart is deferred.
	ev = sup.RecordExit("keeper", ReasonExit, "exited 1", t0.Add(4*time.Second))
	if ev.Action != ActionBackoff {
		t.Fatalf("during backoff = %+v, want backoff", ev)
	}

	// Attempt 2 at +5s: 10s backoff.
	ev = sup.RecordExit("keeper", ReasonExit, "exited 1", t0.Add(5*time.Second))
	if ev.Action != ActionRestarted || ev.Backoff != 10*time.Second {
		t.Fatalf("attempt 2 = %+v, want restarted with 10s backoff", ev)
	}

	// Attempt 3 at +15s: capped at MaxBackoff (15s).
	ev = sup.RecordExit("keeper", ReasonExit, "exited 1", t0.Add(15*time.Second))
	if ev.Action != ActionRestarted || ev.Backoff != 15*time.Second {
		t.Fatalf("attempt 3 = %+v, want restarted with 15s backoff", ev)
	}

	// Attempt 4 at +30s: still capped at MaxBackoff (15s).
	ev = sup.RecordExit("keeper", ReasonExit, "exited 1", t0.Add(30*time.Second))
	if ev.Action != ActionRestarted || ev.Backoff != 15*time.Second {
		t.Fatalf("attempt 4 = %+v, want restarted with 15s backoff", ev)
	}

	want := []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second, 15 * time.Second}
	if len(restarts) != len(want) {
		t.Fatalf("restarts = %v, want %v", restarts, want)
	}
	for i := range want {
		if restarts[i] != want[i] {
			t.Fatalf("restarts[%d] = %v, want %v", i, restarts[i], want[i])
		}
	}
}

func TestLoopSupervisorMaxRestartStormCap(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	sup := NewLoopSupervisor()
	called := 0
	restartErr := errors.New("start failed")

	if err := sup.Register(LoopSpec{
		Name:        "stormy",
		MaxStall:    10 * time.Second,
		MaxRestarts: 2,
		BaseBackoff: 5 * time.Second,
		OnRestart: func(ev RecoveryEvent) error {
			called++
			return restartErr
		},
	}, t0); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ev1 := sup.RecordExit("stormy", ReasonPanic, "crash 1", t0)
	if ev1.Action != ActionRestarted || !errors.Is(ev1.Err, restartErr) {
		t.Fatalf("ev1 = %+v, want restarted with restartErr", ev1)
	}

	ev2 := sup.RecordExit("stormy", ReasonPanic, "crash 2", t0.Add(10*time.Second))
	if ev2.Action != ActionRestarted || ev2.RestartCount != 2 {
		t.Fatalf("ev2 = %+v, want restarted count=2", ev2)
	}

	// Third failure hits the storm cap; callback must not run.
	ev3 := sup.RecordExit("stormy", ReasonPanic, "crash 3", t0.Add(60*time.Second))
	if ev3.Action != ActionCapped || ev3.RestartCount != 2 {
		t.Fatalf("ev3 = %+v, want capped count=2", ev3)
	}
	if called != 2 {
		t.Fatalf("callback calls = %d, want 2", called)
	}

	snap, ok := sup.Snapshot("stormy")
	if !ok || !snap.Capped {
		t.Fatalf("snapshot = %+v (ok=%v), want Capped=true", snap, ok)
	}
}

func TestLoopSupervisorHealthyWindowReset(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	sup := NewLoopSupervisor()
	called := 0

	if err := sup.Register(LoopSpec{
		Name:          "relay",
		MaxStall:      30 * time.Second,
		MaxRestarts:   2,
		BaseBackoff:   5 * time.Second,
		HealthyWindow: 2 * time.Minute,
		OnRestart: func(ev RecoveryEvent) error {
			called++
			return nil
		},
	}, t0); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Burn through one restart.
	ev := sup.RecordExit("relay", ReasonPanic, "transient", t0)
	if ev.Action != ActionRestarted || ev.RestartCount != 1 {
		t.Fatalf("initial restart = %+v, want count=1", ev)
	}

	// Healthy ticks before HealthyWindow expires keep RestartCount at 1.
	sup.RecordTick("relay", t0.Add(60*time.Second))
	snap, _ := sup.Snapshot("relay")
	if snap.RestartCount != 1 {
		t.Fatalf("RestartCount before HealthyWindow = %d, want 1", snap.RestartCount)
	}

	// Healthy ticks at or past HealthyWindow reset RestartCount and backoff.
	sup.RecordTick("relay", t0.Add(2*time.Minute))
	snap, _ = sup.Snapshot("relay")
	if snap.RestartCount != 0 || snap.Backoff != 0 || snap.Capped {
		t.Fatalf("snapshot after HealthyWindow = %+v, want reset", snap)
	}

	// Subsequent failure starts fresh at count=1 and base backoff.
	ev2 := sup.RecordExit("relay", ReasonExit, "later exit", t0.Add(2*time.Minute+5*time.Second))
	if ev2.Action != ActionRestarted || ev2.RestartCount != 1 || ev2.Backoff != 5*time.Second {
		t.Fatalf("post-reset restart = %+v, want count=1 backoff=5s", ev2)
	}
	if called != 2 {
		t.Fatalf("callback calls = %d, want 2", called)
	}
}
