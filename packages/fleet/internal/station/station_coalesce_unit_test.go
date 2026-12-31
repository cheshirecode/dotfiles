package station

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestCoalesceState_WindowsAndMaxHold(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)

	t.Run("lone ask uses DefaultAskCoalesce (250ms)", func(t *testing.T) {
		t.Parallel()
		var cs coalesceState
		got := cs.schedule(t0, mail.CoalesceWindow("ask"), DefaultMaxCoalesceHold)
		if got != mail.DefaultAskCoalesce {
			t.Fatalf("delay = %v, want %v", got, mail.DefaultAskCoalesce)
		}
		if !cs.active() {
			t.Fatal("expected coalesceState to be active")
		}
	})

	t.Run("status arriving after ask does not push out ask deadline", func(t *testing.T) {
		t.Parallel()
		var cs coalesceState
		_ = cs.schedule(t0, mail.CoalesceWindow("ask"), DefaultMaxCoalesceHold)
		got := cs.schedule(t0.Add(100*time.Millisecond), mail.CoalesceWindow("ask"), DefaultMaxCoalesceHold)
		want := 150 * time.Millisecond
		if got != want {
			t.Fatalf("delay after second notify = %v, want %v (original ask deadline preserved)", got, want)
		}
	})

	t.Run("burst status/done extends up to DefaultMaxCoalesceHold (3000ms) without starvation", func(t *testing.T) {
		t.Parallel()
		var cs coalesceState
		if got := cs.schedule(t0, mail.CoalesceWindow("status"), DefaultMaxCoalesceHold); got != mail.DefaultBurstCoalesce {
			t.Fatalf("t=0 delay = %v, want %v", got, mail.DefaultBurstCoalesce)
		}
		// At t=300ms: 300ms + 2500ms = 2800ms <= 3000ms -> remaining 2500ms.
		if got := cs.schedule(t0.Add(300*time.Millisecond), mail.CoalesceWindow("status"), DefaultMaxCoalesceHold); got != mail.DefaultBurstCoalesce {
			t.Fatalf("t=300ms delay = %v, want %v", got, mail.DefaultBurstCoalesce)
		}
		// At t=800ms: 800ms + 2500ms = 3300ms > 3000ms -> capped at 3000ms (remaining 2200ms).
		if got := cs.schedule(t0.Add(800*time.Millisecond), mail.CoalesceWindow("done"), DefaultMaxCoalesceHold); got != 2200*time.Millisecond {
			t.Fatalf("t=800ms delay = %v, want 2200ms (capped at 3000ms max hold)", got)
		}
		// At t=2900ms: still capped at 3000ms -> remaining 100ms.
		if got := cs.schedule(t0.Add(2900*time.Millisecond), mail.CoalesceWindow("system"), DefaultMaxCoalesceHold); got != 100*time.Millisecond {
			t.Fatalf("t=2900ms delay = %v, want 100ms", got)
		}
		// At t=3050ms: past max hold -> immediate flush (0).
		if got := cs.schedule(t0.Add(3050*time.Millisecond), mail.CoalesceWindow("status"), DefaultMaxCoalesceHold); got != 0 {
			t.Fatalf("t=3050ms delay = %v, want 0 (immediate flush)", got)
		}
	})

	t.Run("urgent ask arriving during status burst pulls deadline in to 250ms", func(t *testing.T) {
		t.Parallel()
		var cs coalesceState
		_ = cs.schedule(t0, mail.CoalesceWindow("status"), DefaultMaxCoalesceHold)
		got := cs.schedule(t0.Add(100*time.Millisecond), mail.CoalesceWindow("ask"), DefaultMaxCoalesceHold)
		if got != mail.DefaultAskCoalesce {
			t.Fatalf("delay after ask = %v, want %v", got, mail.DefaultAskCoalesce)
		}
	})
}

func TestRunFlushLoop_DeterministicFakeTimer(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tCoord",
				Name:    "fl0-coord-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-coord"},
			},
		},
	}

	type fakeTimer struct {
		delay time.Duration
		ch    chan time.Time
	}
	timers := make(chan fakeTimer, 16)

	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		Options:       ServerOptions{Now: getNow},
	})
	srv.newTimer = func(d time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		timers <- fakeTimer{delay: d, ch: ch}
		return ch, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		srv.runFlushLoop(ctx)
	}()

	// 1. Append a status message and notify -> must arm 2500ms timer.
	if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
		From: "lin-w1", To: "lin-coord", Kind: "status", Body: "step 1",
	}); err != nil {
		t.Fatalf("append status 1: %v", err)
	}
	srv.triggerMailNotify()
	t1 := <-timers
	if t1.delay != mail.DefaultBurstCoalesce {
		t.Fatalf("first status timer delay = %v, want %v", t1.delay, mail.DefaultBurstCoalesce)
	}
	if got := len(runner.sentMessages()); got != 0 {
		t.Fatalf("delivered before timer fired: %d", got)
	}

	// 2. Advance 800ms, append done, notify -> capped at 3000ms max hold => 2200ms remaining.
	advanceNow(800 * time.Millisecond)
	if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
		From: "lin-w2", To: "lin-coord", Kind: "done", Body: "finished",
	}); err != nil {
		t.Fatalf("append done: %v", err)
	}
	srv.triggerMailNotify()
	t2 := <-timers
	if t2.delay != 2200*time.Millisecond {
		t.Fatalf("second burst timer delay = %v, want 2200ms", t2.delay)
	}

	// 3. Fire timer -> single coalesced digest delivered containing both messages.
	advanceNow(2200 * time.Millisecond)
	t2.ch <- getNow()

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if len(runner.sentMessages()) >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	sent := runner.sentMessages()
	if len(sent) != 1 {
		t.Fatalf("Deliver count = %d, want 1", len(sent))
	}
	if !strings.Contains(sent[0][1], "[fleet-mail digest:") || !strings.Contains(sent[0][1], "2 unread") {
		t.Fatalf("payload = %q, want digest with 2 unread", sent[0][1])
	}

	// 4. Append a lone ask -> must arm 250ms timer.
	if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
		From: "lin-w3", To: "lin-coord", Kind: "ask", Body: "approve?",
	}); err != nil {
		t.Fatalf("append ask: %v", err)
	}
	srv.triggerMailNotify()
	t3 := <-timers
	if t3.delay != mail.DefaultAskCoalesce {
		t.Fatalf("lone ask timer delay = %v, want %v", t3.delay, mail.DefaultAskCoalesce)
	}

	cancel()
	<-loopDone
}

// shiftWallSeconds adjusts t's wall-clock seconds while leaving its monotonic
// clock reading unchanged, simulating an NTP or VM clock step.
func shiftWallSeconds(t time.Time, deltaSec int64) time.Time {
	const (
		hasMonotonic = uint64(1) << 63
		nsecMask     = (uint64(1) << 30) - 1
		secMask      = (uint64(1) << 33) - 1
		nsecShift    = 30
	)
	type rawTime struct {
		wall uint64
		ext  int64
		loc  *time.Location
	}
	raw := *(*rawTime)(unsafe.Pointer(&t))
	if raw.wall&hasMonotonic == 0 {
		panic("shiftWallSeconds requires a time.Time with a monotonic reading")
	}
	sec := int64((raw.wall >> nsecShift) & secMask)
	sec += deltaSec
	raw.wall = hasMonotonic | (uint64(sec) << nsecShift) | (raw.wall & nsecMask)
	return *(*time.Time)(unsafe.Pointer(&raw))
}

func TestRunFlushLoop_MonotonicClockIgnoresBackwardWallJump(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	t0 := time.Now()
	if !strings.Contains(t0.String(), " m=") {
		t.Fatalf("time.Now() missing monotonic reading: %q", t0.String())
	}
	// Monotonic advances +800ms while wall clock jumps backward by 10s (net -9.2s wall).
	t1 := shiftWallSeconds(t0.Add(800*time.Millisecond), -10)
	if !t1.Round(0).Before(t0.Round(0)) {
		t.Fatalf("expected wall clock to jump backward: t0=%v t1=%v", t0.Round(0), t1.Round(0))
	}
	if got := t1.Sub(t0); got != 800*time.Millisecond {
		t.Fatalf("expected monotonic delta 800ms, got %v", got)
	}

	var nowMu sync.Mutex
	now := t0
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	setNow := func(next time.Time) {
		nowMu.Lock()
		now = next
		nowMu.Unlock()
	}

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tCoord",
				Name:    "fl0-coord-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-coord"},
			},
		},
	}

	type fakeTimer struct {
		delay time.Duration
		ch    chan time.Time
	}
	timers := make(chan fakeTimer, 8)

	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		FlushInterval: time.Hour,
		Options:       ServerOptions{Now: getNow},
	})
	srv.newTimer = func(d time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		timers <- fakeTimer{delay: d, ch: ch}
		return ch, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		srv.runFlushLoop(ctx)
	}()

	if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
		From: "lin-w1", To: "lin-coord", Kind: "status", Body: "step 1",
	}); err != nil {
		t.Fatalf("append status 1: %v", err)
	}
	srv.triggerMailNotify()
	first := <-timers
	if first.delay != mail.DefaultBurstCoalesce {
		t.Fatalf("first status timer delay = %v, want %v", first.delay, mail.DefaultBurstCoalesce)
	}

	// Backward wall-clock jump with +800ms monotonic elapsed: maxHold (3000ms)
	// must cap the remaining delay at 2200ms. If runFlushLoop strips the
	// monotonic clock via .UTC(), this returns 2500ms instead.
	setNow(t1)
	if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
		From: "lin-w2", To: "lin-coord", Kind: "done", Body: "finished",
	}); err != nil {
		t.Fatalf("append done: %v", err)
	}
	srv.triggerMailNotify()
	second := <-timers
	if second.delay != 2200*time.Millisecond {
		t.Fatalf("second timer delay after backward wall jump = %v, want 2200ms (monotonic maxHold violated)", second.delay)
	}

	cancel()
	<-loopDone
}
