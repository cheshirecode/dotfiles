package station

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
)

func TestChildSupervisor_ThresholdsAndDebounce(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sup := NewChildSupervisor(ChildSupervisionConfig{})

	obs := []ChildObservation{
		{Addr: "tWork", Name: "fl1-coder-1", ParentLineage: "lin-orch", State: "live", Status: "working"},
		{Addr: "tBlock", Name: "fl1-coder-2", ParentLineage: "lin-orch", State: "live", Status: "blocked"},
	}

	// First observation starts timers; no advisory yet.
	if got := sup.Observe(obs, base); len(got) != 0 {
		t.Fatalf("initial Observe() = %+v, want none", got)
	}

	// Just before blocked threshold (15m): no advisory.
	if got := sup.Observe(obs, base.Add(15*time.Minute-time.Second)); len(got) != 0 {
		t.Fatalf("at 14m59s Observe() = %+v, want none", got)
	}

	// At blocked threshold (15m): emits ONE "needs you" advisory for tBlock only.
	got := sup.Observe(obs, base.Add(15*time.Minute))
	if len(got) != 1 || got[0].Addr != "tBlock" || got[0].Status != "blocked" || got[0].Reason != "needs you" {
		t.Fatalf("at 15m Observe() = %+v, want 1 blocked needs-you advisory for tBlock", got)
	}
	if !strings.Contains(got[0].Body(), "needs you") || !strings.Contains(got[0].Body(), "tBlock") {
		t.Fatalf("blocked Body() = %q, want 'needs you' and addr", got[0].Body())
	}

	// Just before working threshold (20m): tBlock is debounced, tWork not yet due.
	if got := sup.Observe(obs, base.Add(20*time.Minute-time.Second)); len(got) != 0 {
		t.Fatalf("at 19m59s Observe() = %+v, want none", got)
	}

	// At working threshold (20m): emits ONE "stuck working" advisory for tWork only.
	got = sup.Observe(obs, base.Add(20*time.Minute))
	if len(got) != 1 || got[0].Addr != "tWork" || got[0].Status != "working" || got[0].Reason != "stuck working" {
		t.Fatalf("at 20m Observe() = %+v, want 1 stuck-working advisory for tWork", got)
	}
	if !strings.Contains(got[0].Body(), "stuck working") || !strings.Contains(got[0].Body(), "tWork") {
		t.Fatalf("working Body() = %q, want 'stuck working' and addr", got[0].Body())
	}

	// Subsequent ticks past both thresholds remain debounced (single-fire).
	if got := sup.Observe(obs, base.Add(30*time.Minute)); len(got) != 0 {
		t.Fatalf("at 30m Observe() = %+v, want none (debounced)", got)
	}
}

func TestChildSupervisor_ConfigurableThresholds(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sup := NewChildSupervisor(ChildSupervisionConfig{
		StuckWorkingAfter: 5 * time.Minute,
		BlockedAfter:      2 * time.Minute,
	})
	obs := []ChildObservation{
		{Addr: "tW", ParentLineage: "lin-p", State: "live", Status: "working"},
		{Addr: "tB", ParentLineage: "lin-p", State: "live", Status: "blocked"},
	}

	if got := sup.Observe(obs, base); len(got) != 0 {
		t.Fatalf("initial Observe() = %+v, want none", got)
	}
	got := sup.Observe(obs, base.Add(2*time.Minute))
	if len(got) != 1 || got[0].Addr != "tB" {
		t.Fatalf("at 2m Observe() = %+v, want tB", got)
	}
	got = sup.Observe(obs, base.Add(5*time.Minute))
	if len(got) != 1 || got[0].Addr != "tW" {
		t.Fatalf("at 5m Observe() = %+v, want tW", got)
	}
}

func TestChildSupervisor_StateResetAndClearWarned(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sup := NewChildSupervisor(ChildSupervisionConfig{
		StuckWorkingAfter: 10 * time.Minute,
		BlockedAfter:      5 * time.Minute,
	})

	// Warn once on working.
	work := []ChildObservation{{Addr: "t1", ParentLineage: "lin-p", State: "live", Status: "working"}}
	sup.Observe(work, base)
	if got := sup.Observe(work, base.Add(10*time.Minute)); len(got) != 1 {
		t.Fatalf("first working edge = %+v, want 1", got)
	}

	// ClearWarned allows retry on next tick for the same state.
	sup.ClearWarned("t1", "working")
	if got := sup.Observe(work, base.Add(11*time.Minute)); len(got) != 1 {
		t.Fatalf("after ClearWarned = %+v, want 1", got)
	}

	// Transition to idle clears latch.
	sup.Observe([]ChildObservation{{Addr: "t1", ParentLineage: "lin-p", State: "live", Status: "idle"}}, base.Add(12*time.Minute))

	// Re-entering working starts a fresh 10m timer.
	tStart := base.Add(13 * time.Minute)
	if got := sup.Observe(work, tStart); len(got) != 0 {
		t.Fatalf("re-enter working = %+v, want none", got)
	}
	if got := sup.Observe(work, tStart.Add(9*time.Minute)); len(got) != 0 {
		t.Fatalf("at 9m after reset = %+v, want none", got)
	}
	if got := sup.Observe(work, tStart.Add(10*time.Minute)); len(got) != 1 {
		t.Fatalf("at 10m after reset = %+v, want 1", got)
	}

	// Switching directly from working to blocked resets timer to blocked threshold.
	blocked := []ChildObservation{{Addr: "t1", ParentLineage: "lin-p", State: "live", Status: "blocked"}}
	tBlock := tStart.Add(11 * time.Minute)
	if got := sup.Observe(blocked, tBlock); len(got) != 0 {
		t.Fatalf("switch to blocked = %+v, want none", got)
	}
	if got := sup.Observe(blocked, tBlock.Add(5*time.Minute)); len(got) != 1 || got[0].Status != "blocked" {
		t.Fatalf("at 5m blocked = %+v, want 1 blocked advisory", got)
	}
}

func TestChildSupervisor_SkipsParentlessAndFinished(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sup := NewChildSupervisor(ChildSupervisionConfig{
		StuckWorkingAfter: 5 * time.Minute,
		BlockedAfter:      5 * time.Minute,
	})

	obs := []ChildObservation{
		{Addr: "tNoParent", ParentLineage: "", State: "live", Status: "working"},
		{Addr: "tClosed", ParentLineage: "lin-p", State: "closed", Status: "blocked"},
		{Addr: "tExited", ParentLineage: "lin-p", State: "exited", Status: "working"},
		{Addr: "", ParentLineage: "lin-p", State: "live", Status: "working"},
		{Addr: "tLive", ParentLineage: "lin-p", State: "live", Status: "working"},
	}

	sup.Observe(obs, base)
	got := sup.Observe(obs, base.Add(10*time.Minute))
	if len(got) != 1 || got[0].Addr != "tLive" {
		t.Fatalf("Observe() = %+v, want only tLive", got)
	}

	// When tLive disappears (closed/removed), its latch is cleared.
	sup.Observe(nil, base.Add(11*time.Minute))

	// If tLive appears again later, it gets a fresh threshold window.
	tReturn := base.Add(12 * time.Minute)
	if got := sup.Observe(obs[4:], tReturn); len(got) != 0 {
		t.Fatalf("returning tLive = %+v, want none", got)
	}
	if got := sup.Observe(obs[4:], tReturn.Add(5*time.Minute)); len(got) != 1 || got[0].Addr != "tLive" {
		t.Fatalf("returning tLive past threshold = %+v, want 1", got)
	}
}

func TestServerCheckChildSupervision_SendsDebouncedParentMail(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	closed := false
	cycled := false

	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Now: func() time.Time { return base },
			CloseFunc: func(context.Context, string) error {
				closed = true
				return nil
			},
			CycleFunc: func(context.Context, string) error {
				cycled = true
				return nil
			},
		},
	})

	snaps := []BudgetSnapshot{
		{
			Address:       "tChildW",
			Name:          "fl1-coder-w",
			ParentLineage: "lin-orch",
			State:         "live",
			Status:        "working",
		},
		{
			Address:       "tChildB",
			Name:          "fl1-coder-b",
			ParentLineage: "lin-orch",
			State:         "live",
			Status:        "blocked",
		},
		{
			Address:       "tNoParent",
			Name:          "fl1-root",
			ParentLineage: "",
			State:         "live",
			Status:        "working",
		},
		{
			Address:       "tExited",
			Name:          "fl1-old",
			ParentLineage: "lin-orch",
			State:         "exited",
			Status:        "blocked",
		},
	}

	srv.checkChildSupervision(snaps, base)
	srv.checkChildSupervision(snaps, base.Add(15*time.Minute))
	msgs, err := mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("at 15m msgs = %d, want 1 (%+v)", len(msgs), msgs)
	}
	if msgs[0].Kind != systemNoticeKind || msgs[0].PeerRef != "tChildB" {
		t.Fatalf("blocked msg = %+v, want kind=%q peerRef=tChildB", msgs[0], systemNoticeKind)
	}
	if !strings.Contains(msgs[0].Body, "needs you") {
		t.Fatalf("blocked msg body = %q, want 'needs you'", msgs[0].Body)
	}

	srv.checkChildSupervision(snaps, base.Add(20*time.Minute))
	srv.checkChildSupervision(snaps, base.Add(25*time.Minute))
	msgs, err = mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("at 25m msgs = %d, want 2 (%+v)", len(msgs), msgs)
	}
	if msgs[1].Kind != systemNoticeKind || msgs[1].PeerRef != "tChildW" {
		t.Fatalf("working msg = %+v, want kind=%q peerRef=tChildW", msgs[1], systemNoticeKind)
	}
	if !strings.Contains(msgs[1].Body, "stuck working") {
		t.Fatalf("working msg body = %q, want 'stuck working'", msgs[1].Body)
	}

	if closed || cycled {
		t.Fatalf("checkChildSupervision must not close (%v) or cycle (%v) children", closed, cycled)
	}
}
