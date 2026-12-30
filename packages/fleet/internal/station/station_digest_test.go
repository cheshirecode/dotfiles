package station

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestFlushPending_CoalescesBatchIntoDigest(t *testing.T) {
	t.Parallel()

	newPeerRunner := func(sendErr error) *fakeRunner {
		return &fakeRunner{
			sendErr: sendErr,
			terms: []hc.Terminal{
				{
					Address: "tP", Name: "fl0-coord-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{"fleet": "1", "fleet.lineage": "lin-coord"},
				},
			},
		}
	}

	t.Run("5 duplicate status + 1 done delivered as single digest", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
		runner := newPeerRunner(nil)
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})

		ids := make([]string, 0, 6)
		for i := 0; i < 5; i++ {
			m, err := mail.Append(stateDir, "lin-coord", mail.Message{
				From: "lin-w1", To: "lin-coord", Kind: "status", Body: "working on slice",
			})
			if err != nil {
				t.Fatalf("append status %d: %v", i, err)
			}
			ids = append(ids, m.ID)
		}
		doneMsg, err := mail.Append(stateDir, "lin-coord", mail.Message{
			From: "lin-w2", To: "lin-coord", Kind: "done", Body: "slice complete",
		})
		if err != nil {
			t.Fatalf("append done: %v", err)
		}
		ids = append(ids, doneMsg.ID)

		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #1: %v", err)
		}

		sent := runner.sentMessages()
		if len(sent) != 1 {
			t.Fatalf("Deliver called %d times, want 1: %+v", len(sent), sent)
		}
		if sent[0][0] != "tP" {
			t.Fatalf("Deliver target = %q, want %q", sent[0][0], "tP")
		}
		payload := sent[0][1]
		if !strings.Contains(payload, "[fleet-mail digest:") {
			t.Fatalf("payload missing digest header: %q", payload)
		}
		if !strings.Contains(payload, "(x5)") {
			t.Fatalf("payload missing duplicate fold marker (x5): %q", payload)
		}
		if len(payload) > mail.MaxDigestBytes {
			t.Fatalf("payload length = %d, want <= %d", len(payload), mail.MaxDigestBytes)
		}

		inbox, err := mail.Inbox(stateDir, "lin-coord", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		deliveredByID := make(map[string]bool, len(inbox))
		for _, m := range inbox {
			deliveredByID[m.ID] = m.Delivered
		}
		for _, id := range ids {
			if !deliveredByID[id] {
				t.Fatalf("message %s not marked Delivered after digest send", id)
			}
		}

		// Subsequent flush must remain idempotent and not re-deliver.
		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending #2: %v", err)
		}
		if got := len(runner.sentMessages()); got != 1 {
			t.Fatalf("after second flush Deliver count = %d, want 1", got)
		}
	})

	t.Run("single eligible message preserves FormatNotice", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
		runner := newPeerRunner(nil)
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})

		m, err := mail.Append(stateDir, "lin-coord", mail.Message{
			From: "lin-w1", To: "lin-coord", Kind: "done", Body: "solo done",
		})
		if err != nil {
			t.Fatalf("append: %v", err)
		}

		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending: %v", err)
		}

		sent := runner.sentMessages()
		if len(sent) != 1 {
			t.Fatalf("Deliver called %d times, want 1: %+v", len(sent), sent)
		}
		want := FormatNotice(m)
		if sent[0][1] != want {
			t.Fatalf("single payload = %q, want FormatNotice %q", sent[0][1], want)
		}
	})

	t.Run("deliver failure leaves entire batch undelivered", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
		runner := newPeerRunner(errors.New("hc down"))
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})

		for i := 0; i < 3; i++ {
			if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
				From: "lin-w1", To: "lin-coord", Kind: "status", Body: "retry me",
			}); err != nil {
				t.Fatalf("append %d: %v", i, err)
			}
		}

		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending: %v", err)
		}

		inbox, err := mail.Inbox(stateDir, "lin-coord", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(inbox) != 3 {
			t.Fatalf("inbox len = %d, want 3", len(inbox))
		}
		for _, m := range inbox {
			if m.Delivered {
				t.Fatalf("message %s marked Delivered despite Deliver error", m.ID)
			}
		}
	})
}
