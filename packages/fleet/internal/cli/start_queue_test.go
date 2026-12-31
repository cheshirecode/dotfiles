package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

func TestCmdNewStartQueueAndNoQueueFlag(t *testing.T) {
	t.Parallel()

	t.Run("local_tabs limit enqueues entry with receipt", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stateHome := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)
		limFile := filepath.Join(dir, "limits.toml")
		_ = os.WriteFile(limFile, []byte("local_tabs = 0\n"), 0o600)

		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limFile,
			"XDG_STATE_HOME":     stateHome,
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"new", "--scope", "team/a", "--", "queued task"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "queued as ") || !strings.Contains(stderr.String(), "local_tabs:team/a") {
			t.Fatalf("stderr missing queue receipt: %q", stderr.String())
		}

		store := startqueue.NewStore(config.StateDir(deps.Getenv))
		res, err := store.List(startqueue.BucketLocalTabs("team/a"))
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(res.Entries) != 1 {
			t.Fatalf("queued entries = %d, want 1", len(res.Entries))
		}
		if res.Entries[0].Task != "queued task" || res.Entries[0].Reason != "local_tabs" {
			t.Fatalf("unexpected entry: %+v", res.Entries[0])
		}
	})

	t.Run("children limit enqueues under children:<lineage>", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stateHome := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)
		limFile := filepath.Join(dir, "limits.toml")
		_ = os.WriteFile(limFile, []byte("children = 1\n"), 0o600)

		mock := newMockHC()
		mock.getByID["tP"] = `{"address":"tP","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-p"}}`
		mock.lsJSON = `{"terminals":[{"address":"tC1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.parent_lineage":"lin-p"}}]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limFile,
			"HC_TERMINAL_ID":     "tP",
			"XDG_STATE_HOME":     stateHome,
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"new", "--", "child task"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "children:lin-p") {
			t.Fatalf("stderr missing children bucket: %q", stderr.String())
		}

		store := startqueue.NewStore(config.StateDir(deps.Getenv))
		res, err := store.List(startqueue.BucketChildren("lin-p"))
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(res.Entries) != 1 || res.Entries[0].Reason != "children" {
			t.Fatalf("unexpected children queue entries: %+v", res.Entries)
		}
	})

	t.Run("--no-queue bypasses queuing on slot limit", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stateHome := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)
		limFile := filepath.Join(dir, "limits.toml")
		_ = os.WriteFile(limFile, []byte("local_tabs = 0\n"), 0o600)

		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limFile,
			"XDG_STATE_HOME":     stateHome,
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"new", "--no-queue", "--", "bypass task"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "queue bypassed via --no-queue") {
			t.Fatalf("stderr missing bypass notice: %q", stderr.String())
		}

		store := startqueue.NewStore(config.StateDir(deps.Getenv))
		res, err := store.List("")
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(res.Entries) != 0 {
			t.Fatalf("expected 0 queued entries with --no-queue, got %d", len(res.Entries))
		}
	})

	t.Run("hard limit depth never queues", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stateHome := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)
		limFile := filepath.Join(dir, "limits.toml")
		_ = os.WriteFile(limFile, []byte("depth = 0\n"), 0o600)

		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limFile,
			"XDG_STATE_HOME":     stateHome,
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"new", "--", "hard refused"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if strings.Contains(stderr.String(), "queued as ") {
			t.Fatalf("hard limit must never queue, stderr=%q", stderr.String())
		}
		store := startqueue.NewStore(config.StateDir(deps.Getenv))
		res, err := store.List("")
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(res.Entries) != 0 {
			t.Fatalf("expected 0 queued entries for hard limit, got %d", len(res.Entries))
		}
	})
}
