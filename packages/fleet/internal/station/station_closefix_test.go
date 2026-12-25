package station

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
)

// warnIdleClose drives the env to the warned state: idle tracking started,
// advisory appended, close_warned_at stamped. Returns the tick timestamp of
// the advisory stamp.
func warnIdleClose(t *testing.T, env *closeEnv) {
	t.Helper()
	if err := env.tick(0); err != nil {
		t.Fatalf("idle-start tick: %v", err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("advisory tick: %v", err)
	}
	if st := env.state(t); st.CloseWarnedAt == nil {
		t.Fatalf("close_warned_at not stamped after advisory tick")
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories = %d, want 1", len(adv))
	}
}

// TestIdleClose_MidGateBusyBlocksClose is the wave-8 review F1 red: a
// 'fleet busy' issued while the close gate is still evaluating (its hc.List /
// hc.Get window) must block the close at the end of that tick, and so must a
// report appended into the mailbox mid-gate. The injection fires from inside
// fakeRunner's ls case — hasLiveChildren is the gate's list call and the only
// one between the state snapshot and closeFunc in a direct evaluateIdleClose.
func TestIdleClose_MidGateBusyBlocksClose(t *testing.T) {
	t.Parallel()

	snap := BudgetSnapshot{
		Address: "tLeaf",
		Name:    "fl2-coder-1",
		Lineage: "lin-leaf",
		Status:  "idle",
		Lane:    "fleet-coder",
		Gen:     "1",
		Cwd:     "/tmp/whatever",
	}

	t.Run("busy-defers-close", func(t *testing.T) {
		env := newIdleCloseEnv(t, nil, nil, nil)
		// Warned, ready-to-close past any dwell: pre-fix this closes
		// unconditionally once the gate passes.
		old := env.now.Add(-time.Hour)
		env.srv.budgetMu.Lock()
		env.srv.respawnStates["lin-leaf"] = RespawnState{CloseWarnedAt: &old, ReadyToClose: true}
		env.srv.budgetMu.Unlock()

		// Mid-gate, the child runs the equivalent of `fleet busy` (sets the
		// lease and clears ready_to_close, as POST /respawn/busy does).
		env.runner.onList = func() {
			env.srv.budgetMu.Lock()
			defer env.srv.budgetMu.Unlock()
			until := env.now.Add(10 * time.Minute)
			st := env.srv.respawnStates["lin-leaf"]
			st.BusyUntil = &until
			st.BusyReason = "mid-gate busy"
			st.ReadyToClose = false
			env.srv.respawnStates["lin-leaf"] = st
		}

		env.srv.evaluateIdleClose(context.Background(), snap, "lin-leaf", env.now)

		if len(env.closed) != 0 {
			t.Fatalf("close fired despite mid-gate busy: closed = %v", env.closed)
		}
		if st := env.state(t); st.BusyUntil == nil || st.ReadyToClose {
			t.Fatalf("mid-gate busy state not preserved: %+v", st)
		}
	})

	t.Run("mid-gate-mail-blocks-close", func(t *testing.T) {
		env := newIdleCloseEnv(t, nil, nil, nil)
		old := env.now.Add(-time.Hour)
		env.srv.budgetMu.Lock()
		env.srv.respawnStates["lin-leaf"] = RespawnState{CloseWarnedAt: &old, ReadyToClose: true}
		env.srv.budgetMu.Unlock()

		// Mid-gate, a peer report lands in the mailbox (gate (b) TOCTOU).
		env.runner.onList = func() {
			if _, err := mail.Append(env.stateDir, "lin-leaf", mail.Message{
				From: "fl1-orchestrator-1",
				To:   "lin-leaf",
				Body: "please verify the merge before closing",
			}); err != nil {
				t.Errorf("mid-gate mail.Append: %v", err)
			}
		}

		env.srv.evaluateIdleClose(context.Background(), snap, "lin-leaf", env.now)

		if len(env.closed) != 0 {
			t.Fatalf("close fired despite mid-gate mail: closed = %v", env.closed)
		}
		msgs, err := mail.Inbox(env.stateDir, "lin-leaf", true)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("mid-gate report missing from mailbox: %+v", msgs)
		}
	})
}

// TestIdleClose_FailedAdvisoryAppendFailsClosed is the wave-8 review F3 red:
// when the advisory append fails, close_warned_at must not be stamped and the
// close must not fire — the session keeps its one guaranteed chance to defer
// once the mailbox is writable again.
func TestIdleClose_FailedAdvisoryAppendFailsClosed(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)

	if err := env.tick(0); err != nil {
		t.Fatalf("idle-start tick: %v", err)
	}

	// Make the mailbox unwritable while still readable: an empty 0400 mailbox
	// reads back empty (gate (b) passes) but Append cannot open it for write.
	mboxPath, err := mail.Path(env.stateDir, "lin-leaf")
	if err != nil {
		t.Fatalf("mail.Path: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(mboxPath), 0o700); err != nil {
		t.Fatalf("mkdir mail dir: %v", err)
	}
	if err := os.WriteFile(mboxPath, nil, 0o400); err != nil {
		t.Fatalf("write empty mailbox: %v", err)
	}

	// Grace elapsed: the advisory append fails, so nothing may be stamped and
	// no close may fire (pre-fix stamped close_warned_at before sending).
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("failed-append tick: %v", err)
	}
	if st := env.state(t); st.CloseWarnedAt != nil {
		t.Fatalf("close_warned_at stamped despite failed advisory append: %+v", st)
	}
	if len(env.closed) != 0 {
		t.Fatalf("close fired despite failed advisory append: closed = %v", env.closed)
	}

	// Repair the mailbox: the advisory cycle restarts and completes normally.
	if err := os.Chmod(mboxPath, 0o600); err != nil {
		t.Fatalf("chmod mailbox writable: %v", err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("recovered advisory tick: %v", err)
	}
	if st := env.state(t); st.CloseWarnedAt == nil {
		t.Fatalf("close_warned_at not stamped after advisory append recovered")
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories after recovery = %d, want 1", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("close fired during advisory tick: closed = %v", env.closed)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("close tick: %v", err)
	}
	if len(env.closed) != 1 {
		t.Fatalf("closed after recovery = %v, want exactly one close", env.closed)
	}
}

// TestIdleClose_FailedCloseBacksOff is the wave-8 review F4 red: a failing
// closeFunc must not be retried on every budget tick once the dwell has
// elapsed; retries are bounded by per-peer backoff.
func TestIdleClose_FailedCloseBacksOff(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)
	closeErr := errors.New("hc: terminal vanished")
	env.srv.closeFunc = func(_ context.Context, addr string) error {
		env.closed = append(env.closed, addr)
		return closeErr
	}

	warnIdleClose(t, env)

	// Dwell elapsed: first close attempt fails and arms the backoff.
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("first close attempt tick: %v", err)
	}
	if len(env.closed) != 1 {
		t.Fatalf("close attempts = %d, want 1", len(env.closed))
	}
	st := env.state(t)
	if st.CloseBackoffStep != 1 || st.CloseBackoffUntil == nil {
		t.Fatalf("backoff not armed after failed close: step=%d until=%v", st.CloseBackoffStep, st.CloseBackoffUntil)
	}

	// One second later (dwell long elapsed): the backoff must hold the close
	// back — pre-fix this retried immediately on every tick.
	if err := env.tick(time.Second); err != nil {
		t.Fatalf("backoff tick: %v", err)
	}
	if len(env.closed) != 1 {
		t.Fatalf("close retried inside backoff window: closed = %v", env.closed)
	}

	// Past the step-1 delay (1m): exactly one retry, backoff advances to step 2.
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("retry tick: %v", err)
	}
	if len(env.closed) != 2 {
		t.Fatalf("close attempts after backoff expiry = %d, want 2", len(env.closed))
	}
	if st := env.state(t); st.CloseBackoffStep != 2 {
		t.Fatalf("CloseBackoffStep = %d, want 2 (backoff advances per attempt)", st.CloseBackoffStep)
	}

	// Once the close succeeds, per-peer close state resets entirely.
	env.srv.closeFunc = func(_ context.Context, addr string) error {
		env.closed = append(env.closed, addr)
		return nil
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("successful close tick: %v", err)
	}
	if len(env.closed) != 3 {
		t.Fatalf("close attempts = %d, want 3", len(env.closed))
	}
	if st := env.state(t); st != (RespawnState{}) {
		t.Fatalf("state after successful close = %+v, want zero value", st)
	}
}

// TestIdleCloseBackoffDelay_Bounded pins the backoff curve: base doubled per
// step, capped at the max, never zero for a positive step.
func TestIdleCloseBackoffDelay_Bounded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		step int
		want time.Duration
	}{
		{1, time.Minute},
		{2, 2 * time.Minute},
		{3, 4 * time.Minute},
		{5, 16 * time.Minute},
		{6, 30 * time.Minute}, // cap
		{20, 30 * time.Minute},
		{0, time.Minute}, // clamped
	}
	for _, tc := range cases {
		if got := idleCloseBackoffDelay(tc.step); got != tc.want {
			t.Errorf("idleCloseBackoffDelay(%d) = %v, want %v", tc.step, got, tc.want)
		}
	}
}
