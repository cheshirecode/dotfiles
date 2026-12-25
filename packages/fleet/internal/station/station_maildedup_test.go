package station

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

// TestFlushPending_NeverRedeliversDeliveredMail pins delivery idempotency per
// (lineage, message id): once a message has been pasted into the live session
// and marked Delivered, no later flush pass may paste it again — not after
// new unrelated mail arrives, and not after a station restart rebuilds the
// in-memory re-ring state. Incident 2026-12-24: coordinator completion mails
// replayed hours apart with identical ids because the delivered-but-unacked
// re-ring branch restarted its escalation schedule on every station restart.
func TestFlushPending_NeverRedeliversDeliveredMail(t *testing.T) {
	t.Parallel()

	newPeerRunner := func() *fakeRunner {
		return &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tP", Name: "fl0-coord-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{"fleet": "1", "fleet.lineage": "lin-coord"},
				},
			},
		}
	}
	countSent := func(t *testing.T, runner *fakeRunner, needle string) int {
		t.Helper()
		hits := 0
		for _, s := range runner.sentMessages() {
			if strings.Contains(s[1], needle) {
				hits++
			}
		}
		return hits
	}

	t.Run("new mail does not flush older delivered mail", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		runner := newPeerRunner()
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})

		if _, err := mail.Append(stateDir, "lin-coord", mail.Message{From: "lin-w1", To: "lin-coord", Body: "mail-A-body", Kind: "done"}); err != nil {
			t.Fatalf("append A: %v", err)
		}
		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #1: %v", err)
		}
		if got := countSent(t, runner, "mail-A-body"); got != 1 {
			t.Fatalf("after first flush A delivered %d times, want 1", got)
		}
		inbox, err := mail.Inbox(stateDir, "lin-coord", false)
		if err != nil || len(inbox) != 1 || !inbox[0].Delivered {
			t.Fatalf("A must be marked Delivered in the store (inbox=%v err=%v)", inbox, err)
		}

		// Hours later, unrelated new mail arrives and is delivered; the older
		// delivered message must stay delivered exactly once.
		now = now.Add(10 * time.Hour)
		if _, err := mail.Append(stateDir, "lin-coord", mail.Message{From: "lin-w2", To: "lin-coord", Body: "mail-B-body", Kind: "note"}); err != nil {
			t.Fatalf("append B: %v", err)
		}
		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #2: %v", err)
		}
		if got := countSent(t, runner, "mail-A-body"); got != 1 {
			t.Fatalf("A redelivered %d times after new mail arrived, want exactly 1: %+v", got, runner.sentMessages())
		}
		if got := countSent(t, runner, "mail-B-body"); got != 1 {
			t.Fatalf("B delivered %d times, want exactly 1: %+v", got, runner.sentMessages())
		}
	})

	t.Run("station restart does not replay the delivered backlog", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		runner1 := newPeerRunner()
		srv1 := NewServer(ServerConfig{
			HC:       hc.New(runner1),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})
		if _, err := mail.Append(stateDir, "lin-coord", mail.Message{From: "lin-w1", To: "lin-coord", Body: "mail-A-body", Kind: "done"}); err != nil {
			t.Fatalf("append A: %v", err)
		}
		if err := srv1.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #1: %v", err)
		}
		if got := countSent(t, runner1, "mail-A-body"); got != 1 {
			t.Fatalf("after first flush A delivered %d times, want 1", got)
		}

		// The station process restarts: fresh in-memory ring state, same store.
		now = now.Add(2 * time.Hour)
		runner2 := newPeerRunner()
		srv2 := NewServer(ServerConfig{
			HC:       hc.New(runner2),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})
		if err := srv2.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending after restart: %v", err)
		}
		// Past the first re-ring delay of the restarted schedule.
		now = now.Add(5 * time.Minute)
		if err := srv2.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending after restart +5m: %v", err)
		}
		if got := countSent(t, runner2, "mail-A-body"); got != 0 {
			t.Fatalf("restarted station replayed delivered mail %d times, want 0: %+v", got, runner2.sentMessages())
		}
	})
}
