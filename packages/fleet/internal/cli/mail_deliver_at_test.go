package cli

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
)

func TestMailSend_DeliverAtAndInFlags(t *testing.T) {
	t.Parallel()

	t.Run("in 30m sets future DeliverAt", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		runtimeDir := shortRuntimeDir(t)
		stateDir := filepath.Join(stateHome, "herdr-fleet")
		envMap := map[string]string{
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": runtimeDir,
			"HC_TERMINAL_ID":  "t1",
		}

		before := time.Now().UTC()
		deps, _, stderr := testDeps(newMockHC(), envMap, nil)
		rc := cmdMailSend(context.Background(), []string{"--from", "lin-from", "--in", "30m", "personal-tasks", "scheduled-in"}, deps)
		after := time.Now().UTC()
		if rc != 0 {
			t.Fatalf("cmdMailSend --in 30m rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		msgs, err := mail.Inbox(stateDir, "personal-tasks", false)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("expected 1 message, got len=%d err=%v", len(msgs), err)
		}
		if msgs[0].DeliverAt == nil {
			t.Fatalf("expected DeliverAt to be set for --in 30m")
		}
		minWant := before.Add(30 * time.Minute).Add(-time.Second)
		maxWant := after.Add(30 * time.Minute).Add(time.Second)
		if msgs[0].DeliverAt.Before(minWant) || msgs[0].DeliverAt.After(maxWant) {
			t.Fatalf("DeliverAt=%v outside [%v, %v]", msgs[0].DeliverAt, minWant, maxWant)
		}
	})

	t.Run("deliver-at RFC3339 sets exact DeliverAt", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		runtimeDir := shortRuntimeDir(t)
		stateDir := filepath.Join(stateHome, "herdr-fleet")
		envMap := map[string]string{
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": runtimeDir,
			"HC_TERMINAL_ID":  "t1",
		}

		want := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
		deps, _, stderr := testDeps(newMockHC(), envMap, nil)
		rc := cmdMailSend(context.Background(), []string{"--from", "lin-from", "--deliver-at", want.Format(time.RFC3339), "worklog", "scheduled-at"}, deps)
		if rc != 0 {
			t.Fatalf("cmdMailSend --deliver-at rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		msgs, err := mail.Inbox(stateDir, "worklog", false)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("expected 1 message, got len=%d err=%v", len(msgs), err)
		}
		if msgs[0].DeliverAt == nil || !msgs[0].DeliverAt.Equal(want) {
			t.Fatalf("DeliverAt=%v, want %v", msgs[0].DeliverAt, want)
		}
	})

	t.Run("mutually exclusive flags exit 2", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		runtimeDir := shortRuntimeDir(t)
		envMap := map[string]string{
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": runtimeDir,
			"HC_TERMINAL_ID":  "t1",
		}
		deps, _, _ := testDeps(newMockHC(), envMap, nil)
		rc := cmdMailSend(context.Background(), []string{
			"--from", "lin-from",
			"--in", "30m",
			"--deliver-at", "2026-12-31T09:00:00Z",
			"worklog", "conflict",
		}, deps)
		if rc != 2 {
			t.Fatalf("cmdMailSend mutual exclusion rc=%d, want 2", rc)
		}
	})

	t.Run("invalid duration exits 2", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		runtimeDir := shortRuntimeDir(t)
		envMap := map[string]string{
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": runtimeDir,
			"HC_TERMINAL_ID":  "t1",
		}
		deps, _, _ := testDeps(newMockHC(), envMap, nil)
		rc := cmdMailSend(context.Background(), []string{
			"--from", "lin-from",
			"--in", "notaduration",
			"worklog", "bad-in",
		}, deps)
		if rc != 2 {
			t.Fatalf("cmdMailSend invalid --in rc=%d, want 2", rc)
		}
	})

	t.Run("invalid deliver-at exits 2", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		runtimeDir := shortRuntimeDir(t)
		envMap := map[string]string{
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": runtimeDir,
			"HC_TERMINAL_ID":  "t1",
		}
		deps, _, _ := testDeps(newMockHC(), envMap, nil)
		rc := cmdMailSend(context.Background(), []string{
			"--from", "lin-from",
			"--deliver-at", "not-a-timestamp",
			"worklog", "bad-at",
		}, deps)
		if rc != 2 {
			t.Fatalf("cmdMailSend invalid --deliver-at rc=%d, want 2", rc)
		}
	})
}
