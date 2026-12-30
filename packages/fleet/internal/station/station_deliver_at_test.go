package station

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestFlushPending_RespectsDeliverAt(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	deliverAt := now.Add(30 * time.Minute)

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tPT", Name: "pt-coord-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "personal-tasks",
					"herdr.space":   "personal-tasks",
				},
			},
			{
				Address: "tWL", Name: "wl-coord-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "worklog",
					"herdr.space":   "worklog",
				},
			},
		},
	}

	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: stateDir,
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})

	if _, err := mail.Append(stateDir, "personal-tasks", mail.Message{
		From:      "lin-sched",
		To:        "personal-tasks",
		Body:      "future-personal-tasks-run",
		DeliverAt: &deliverAt,
	}); err != nil {
		t.Fatalf("append personal-tasks: %v", err)
	}
	if _, err := mail.Append(stateDir, "worklog", mail.Message{
		From:      "lin-sched",
		To:        "worklog",
		Body:      "future-worklog-run",
		DeliverAt: &deliverAt,
	}); err != nil {
		t.Fatalf("append worklog: %v", err)
	}

	// Before DeliverAt: both stay queued on disk and undelivered.
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatalf("FlushPending before DeliverAt: %v", err)
	}
	if sent := runner.sentMessages(); len(sent) != 0 {
		t.Fatalf("expected 0 deliveries before DeliverAt, got %+v", sent)
	}
	for _, space := range []string{"personal-tasks", "worklog"} {
		inbox, err := mail.Inbox(stateDir, space, false)
		if err != nil || len(inbox) != 1 || inbox[0].Delivered {
			t.Fatalf("%s mail must stay queued before DeliverAt (inbox=%+v err=%v)", space, inbox, err)
		}
	}

	// Once now >= DeliverAt: each space receives only its own message.
	now = deliverAt
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatalf("FlushPending at DeliverAt: %v", err)
	}
	sent := runner.sentMessages()
	if len(sent) != 2 {
		t.Fatalf("expected 2 deliveries at DeliverAt, got %d: %+v", len(sent), sent)
	}
	gotPT := 0
	gotWL := 0
	for _, s := range sent {
		switch s[0] {
		case "tPT":
			if !strings.Contains(s[1], "future-personal-tasks-run") || strings.Contains(s[1], "future-worklog-run") {
				t.Fatalf("unexpected delivery to personal-tasks (%s): %q", s[0], s[1])
			}
			gotPT++
		case "tWL":
			if !strings.Contains(s[1], "future-worklog-run") || strings.Contains(s[1], "future-personal-tasks-run") {
				t.Fatalf("unexpected delivery to worklog (%s): %q", s[0], s[1])
			}
			gotWL++
		default:
			t.Fatalf("unexpected target address %q: %q", s[0], s[1])
		}
	}
	if gotPT != 1 || gotWL != 1 {
		t.Fatalf("gotPT=%d gotWL=%d, want 1 each", gotPT, gotWL)
	}
}
