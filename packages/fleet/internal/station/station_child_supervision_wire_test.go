package station

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func waitForTicks(t *testing.T, calls *atomic.Int64, want int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d Now() ticks (got %d)", want, calls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func childAdvisories(t *testing.T, stateDir, lineage string) []mail.Message {
	t.Helper()
	msgs, err := mail.Inbox(stateDir, lineage, false)
	if err != nil {
		t.Fatalf("mail.Inbox(%q): %v", lineage, err)
	}
	var out []mail.Message
	for _, m := range msgs {
		if m.Kind == systemNoticeKind && strings.HasPrefix(m.Body, "child ") {
			out = append(out, m)
		}
	}
	return out
}

func waitForAdvisoryCount(t *testing.T, stateDir, lineage string, want int) []mail.Message {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		msgs := childAdvisories(t, stateDir, lineage)
		if len(msgs) >= want {
			return msgs
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d child advisories in %s inbox (got %d: %+v)", want, lineage, len(msgs), msgs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLiveTick_ChildSupervision_DebouncedAdvisories(t *testing.T) {
	t.Parallel()

	tmpDir, err := os.MkdirTemp("/tmp", "fl-cs-wire-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	stateDir := filepath.Join(tmpDir, "state")
	sockPath := filepath.Join(tmpDir, "station.sock")

	childBlocked := hc.Terminal{
		Address: "tBlock",
		Name:    "fl1-coder-b",
		State:   "live",
		Status:  &hc.Status{State: "blocked"},
		Labels: map[string]string{
			"fleet":                "1",
			"fleet.lineage":        "lin-child-b",
			"fleet.parent_lineage": "lin-orch",
			"fleet.lane":           "fleet-coder",
		},
	}
	childWorking := hc.Terminal{
		Address: "tWork",
		Name:    "fl1-coder-w",
		State:   "live",
		Status:  &hc.Status{State: "working"},
		Labels: map[string]string{
			"fleet":                "1",
			"fleet.lineage":        "lin-child-w",
			"fleet.parent_lineage": "lin-orch",
			"fleet.lane":           "fleet-coder",
		},
	}

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	var nowUnixNano atomic.Int64
	nowUnixNano.Store(base.UnixNano())
	var nowCalls atomic.Int64
	var closed, cycled atomic.Bool

	srv := NewServer(ServerConfig{
		HC:         hc.New(&fakeRunner{terms: []hc.Terminal{childBlocked, childWorking}}),
		StateDir:   stateDir,
		SocketPath: sockPath,
		Options: ServerOptions{
			AutoRespawn:    true,
			BudgetInterval: 10 * time.Millisecond,
			Now: func() time.Time {
				nowCalls.Add(1)
				return time.Unix(0, nowUnixNano.Load()).UTC()
			},
			CloseFunc: func(context.Context, string) error {
				closed.Store(true)
				return nil
			},
			CycleFunc: func(context.Context, string) error {
				cycled.Store(true)
				return nil
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()

	// Initial observation at t=0.
	waitForTicks(t, &nowCalls, 2)
	if msgs := childAdvisories(t, stateDir, "lin-orch"); len(msgs) != 0 {
		t.Fatalf("at t=0 got %d advisories (%+v), want 0", len(msgs), msgs)
	}

	// Just before blocked threshold (14m59s): still silent.
	nowUnixNano.Store(base.Add(15*time.Minute - time.Second).UnixNano())
	waitForTicks(t, &nowCalls, nowCalls.Load()+3)
	if msgs := childAdvisories(t, stateDir, "lin-orch"); len(msgs) != 0 {
		t.Fatalf("at 14m59s got %d advisories (%+v), want 0", len(msgs), msgs)
	}

	// At blocked threshold (15m): single "needs you" advisory for tBlock.
	nowUnixNano.Store(base.Add(15 * time.Minute).UnixNano())
	msgs := waitForAdvisoryCount(t, stateDir, "lin-orch", 1)
	if len(msgs) != 1 || msgs[0].Kind != systemNoticeKind || msgs[0].PeerRef != "tBlock" {
		t.Fatalf("at 15m got %+v, want 1 system advisory for tBlock", msgs)
	}
	if !strings.Contains(msgs[0].Body, "needs you") {
		t.Fatalf("blocked advisory body = %q, want 'needs you'", msgs[0].Body)
	}

	// Just before working threshold (19m59s): tBlock debounced, tWork not due.
	nowUnixNano.Store(base.Add(20*time.Minute - time.Second).UnixNano())
	waitForTicks(t, &nowCalls, nowCalls.Load()+3)
	if msgs := childAdvisories(t, stateDir, "lin-orch"); len(msgs) != 1 {
		t.Fatalf("at 19m59s got %d advisories (%+v), want 1 (debounced)", len(msgs), msgs)
	}

	// At working threshold (20m): single "stuck working" advisory for tWork.
	nowUnixNano.Store(base.Add(20 * time.Minute).UnixNano())
	msgs = waitForAdvisoryCount(t, stateDir, "lin-orch", 2)
	if len(msgs) != 2 || msgs[1].Kind != systemNoticeKind || msgs[1].PeerRef != "tWork" {
		t.Fatalf("at 20m got %+v, want 2 system advisories ending with tWork", msgs)
	}
	if !strings.Contains(msgs[1].Body, "stuck working") {
		t.Fatalf("working advisory body = %q, want 'stuck working'", msgs[1].Body)
	}

	// Past both thresholds (30m): remain debounced over multiple ticks.
	nowUnixNano.Store(base.Add(30 * time.Minute).UnixNano())
	waitForTicks(t, &nowCalls, nowCalls.Load()+5)
	if msgs := childAdvisories(t, stateDir, "lin-orch"); len(msgs) != 2 {
		t.Fatalf("at 30m got %d advisories (%+v), want 2 (debounced)", len(msgs), msgs)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if closed.Load() || cycled.Load() {
		t.Fatalf("child supervision must not close (%v) or cycle (%v) children", closed.Load(), cycled.Load())
	}
}

func TestHasPendingQueueWork_ReadyBoardCards(t *testing.T) {
	t.Parallel()

	t.Run("non-ready cards only", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		b, err := board.Open(dir)
		if err != nil {
			t.Fatalf("board.Open: %v", err)
		}
		if _, err := b.Add(board.Card{
			Title:    "Backlog task",
			Swimlane: board.SwimlaneStationCore,
			Column:   board.ColumnBacklog,
			Impact:   3,
		}); err != nil {
			t.Fatalf("board.Add: %v", err)
		}
		if _, err := b.Add(board.Card{
			Title:    "Done task",
			Swimlane: board.SwimlaneStationCore,
			Column:   board.ColumnDone,
			Impact:   3,
		}); err != nil {
			t.Fatalf("board.Add: %v", err)
		}

		has, reason := hasPendingQueueWork(dir)
		if has || reason != "" {
			t.Fatalf("got (%v, %q), want (false, \"\")", has, reason)
		}
	})

	t.Run("counts ready cards read-only", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		b, err := board.Open(dir)
		if err != nil {
			t.Fatalf("board.Open: %v", err)
		}
		for _, title := range []string{"Ready A", "Ready B"} {
			if _, err := b.Add(board.Card{
				Title:    title,
				Swimlane: board.SwimlaneStationCore,
				Column:   board.ColumnReady,
				Impact:   3,
			}); err != nil {
				t.Fatalf("board.Add: %v", err)
			}
		}

		has, reason := hasPendingQueueWork(dir)
		if !has {
			t.Fatalf("got has=false, want true")
		}
		if !strings.Contains(reason, "2 ready board card(s)") {
			t.Fatalf("reason = %q, want '2 ready board card(s)'", reason)
		}
	})
}
