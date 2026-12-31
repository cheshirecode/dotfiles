package station

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestCheckCmdDeadlines_AdvisoryAndExclusion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	deadline := base.Add(5 * time.Minute)
	now := base

	closed := false
	cycled := false
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Now: func() time.Time { return now },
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

	cmdTerm := hc.Terminal{
		Address: "tCmd1",
		Name:    "go-test",
		State:   "live",
		Labels: map[string]string{
			"fleet.kind":           "cmd",
			"fleet.parent_lineage": "lin-orch",
			"fleet.deadline_ms":    strconv.FormatInt(deadline.UnixMilli(), 10),
		},
	}
	exitedCmd := hc.Terminal{
		Address: "tCmdExited",
		Name:    "old-test",
		State:   "closed",
		Labels: map[string]string{
			"fleet.kind":           "cmd",
			"fleet.parent_lineage": "lin-orch",
			"fleet.deadline_ms":    strconv.FormatInt(base.Add(-1*time.Minute).UnixMilli(), 10),
		},
	}
	noParentCmd := hc.Terminal{
		Address: "tCmdOrphan",
		Name:    "orphan",
		State:   "live",
		Labels: map[string]string{
			"fleet.kind":        "cmd",
			"fleet.deadline_ms": strconv.FormatInt(base.Add(-1*time.Minute).UnixMilli(), 10),
		},
	}
	fleetWorker := hc.Terminal{
		Address: "tW1",
		Name:    "fl1-coder-1",
		State:   "live",
		Labels: map[string]string{
			"fleet":                "1",
			"fleet.lineage":        "lin-w1",
			"fleet.parent_lineage": "lin-orch",
		},
	}

	// Verify cmd tabs stay excluded from isFleetPeer and collectBudgetsFromSnapshot.
	if isFleetPeer(cmdTerm) {
		t.Fatalf("isFleetPeer(cmdTerm) = true, want false")
	}
	ts := &tickSnapshot{
		terms:      []hc.Terminal{cmdTerm, exitedCmd, noParentCmd, fleetWorker},
		byAddr:     map[string]hc.Terminal{"tCmd1": cmdTerm, "tCmdExited": exitedCmd, "tCmdOrphan": noParentCmd, "tW1": fleetWorker},
		lifecycles: map[string]string{"tCmd1": "independent", "tCmdExited": "independent", "tCmdOrphan": "independent", "tW1": "independent"},
	}
	snaps := srv.collectBudgetsFromSnapshot(context.Background(), ts)
	if len(snaps) != 1 || snaps[0].Address != "tW1" {
		t.Fatalf("collectBudgetsFromSnapshot() = %+v, want only tW1 (cmd tabs excluded)", snaps)
	}

	// Before deadline: no advisory mail.
	srv.checkCmdDeadlines(ts, now)
	msgs, err := mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("before deadline msgs = %d, want 0 (%+v)", len(msgs), msgs)
	}

	// At/after deadline: sends ONE debounced system advisory mail.
	now = deadline
	srv.checkCmdDeadlines(ts, now)
	msgs, err = mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("after deadline msgs = %d, want 1 (%+v)", len(msgs), msgs)
	}
	if msgs[0].Kind != systemNoticeKind {
		t.Fatalf("msg.Kind = %q, want %q", msgs[0].Kind, systemNoticeKind)
	}
	if msgs[0].PeerRef != "tCmd1" {
		t.Fatalf("msg.PeerRef = %q, want tCmd1", msgs[0].PeerRef)
	}
	if !strings.Contains(msgs[0].Body, "tCmd1") || !strings.Contains(msgs[0].Body, "deadline") {
		t.Fatalf("msg.Body = %q, want addr and deadline", msgs[0].Body)
	}

	// Second tick past deadline: debounced, still only 1 mail.
	srv.checkCmdDeadlines(ts, deadline.Add(1*time.Minute))
	msgs, err = mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("second tick msgs = %d, want 1 (debounced)", len(msgs))
	}

	if closed {
		t.Fatalf("checkCmdDeadlines must not close cmd tab")
	}
	if cycled {
		t.Fatalf("checkCmdDeadlines must not respawn cmd tab")
	}
}
