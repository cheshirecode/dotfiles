package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
)

func TestMailInbox_HidesFutureScheduled(t *testing.T) {
	t.Parallel()

	seed := func(t *testing.T, stateDir string) {
		t.Helper()
		now := time.Now().UTC()
		past := now.Add(-10 * time.Minute)
		future := now.Add(1 * time.Hour)
		items := []mail.Message{
			{
				From:      "orch",
				To:        "lin-sched",
				Body:      "past-due",
				CreatedAt: now.Add(-15 * time.Minute).Format(time.RFC3339),
				DeliverAt: &past,
			},
			{
				From:      "orch",
				To:        "lin-sched",
				Body:      "immediate",
				CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
			},
			{
				From:      "orch",
				To:        "lin-sched",
				Body:      "future-1h",
				CreatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
				DeliverAt: &future,
			},
		}
		for _, m := range items {
			if _, err := mail.Append(stateDir, "lin-sched", m); err != nil {
				t.Fatalf("seed %s: %v", m.Body, err)
			}
		}
	}

	decode := func(t *testing.T, raw string) []mail.Message {
		t.Helper()
		var resp struct {
			Messages []mail.Message `json:"messages"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			t.Fatalf("decode json: %v (%q)", err, raw)
		}
		return resp.Messages
	}

	t.Run("default inbox hides future scheduled message", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seed(t, stateDir)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-sched", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		msgs := decode(t, out.String())
		if len(msgs) != 2 {
			t.Fatalf("got %d messages, want 2 (hide future +1h): %+v", len(msgs), msgs)
		}
		for _, m := range msgs {
			if m.Body == "future-1h" {
				t.Fatalf("default inbox leaked future-scheduled message %s", m.ID)
			}
		}
	})

	t.Run("default table view prints hidden scheduled footer", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seed(t, stateDir)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-sched"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		got := out.String()
		if strings.Contains(got, "future-1h") {
			t.Fatalf("default table view leaked future-1h: %q", got)
		}
		if !strings.Contains(got, "1 scheduled future message(s) hidden") || !strings.Contains(got, "--include-scheduled") {
			t.Fatalf("default table view missing scheduled footer: %q", got)
		}
	})

	t.Run("--include-scheduled shows all 3 messages", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seed(t, stateDir)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-sched", "--include-scheduled", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		msgs := decode(t, out.String())
		if len(msgs) != 3 {
			t.Fatalf("got %d messages, want 3 with --include-scheduled: %+v", len(msgs), msgs)
		}
	})

	t.Run("--all shows all 3 messages", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seed(t, stateDir)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-sched", "--all", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		msgs := decode(t, out.String())
		if len(msgs) != 3 {
			t.Fatalf("got %d messages, want 3 with --all: %+v", len(msgs), msgs)
		}
	})
}
