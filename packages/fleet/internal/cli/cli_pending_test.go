package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/pending"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

func pendingTestEnv(t *testing.T) (map[string]string, string) {
	t.Helper()
	tmp := t.TempDir()
	env := map[string]string{
		"HOME":               tmp,
		"HERDR_FLEET_CONFIG": filepath.Join(tmp, "empty.cfg"),
		"XDG_STATE_HOME":     tmp,
		"HERDR_OPENCODE_LOG": filepath.Join(tmp, "no-opencode.log"),
	}
	return env, filepath.Join(tmp, "herdr-fleet")
}

func writePendingJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestPending_HelpAndBadFlag(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"-h", "--help"} {
		t.Run(flag, func(t *testing.T) {
			env, _ := pendingTestEnv(t)
			deps, out, errBuf := testDeps(newMockHC(), env, nil)
			rc := Run(context.Background(), []string{"pending", flag}, deps)
			if rc != 0 {
				t.Fatalf("rc=%d, want 0 (stderr=%s)", rc, errBuf.String())
			}
			if !strings.HasPrefix(out.String(), "usage: fleet pending") {
				t.Fatalf("stdout=%q, want prefix %q", out.String(), "usage: fleet pending")
			}
		})
	}

	t.Run("unknown flag exits 2", func(t *testing.T) {
		env, _ := pendingTestEnv(t)
		deps, _, errBuf := testDeps(newMockHC(), env, nil)
		rc := Run(context.Background(), []string{"pending", "--bogus"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if !strings.Contains(errBuf.String(), "unknown option --bogus") {
			t.Fatalf("stderr=%q, want unknown option", errBuf.String())
		}
	})
}

func TestPending_EmptyAndPopulated(t *testing.T) {
	t.Parallel()

	t.Run("empty state dir text and json", func(t *testing.T) {
		env, _ := pendingTestEnv(t)

		deps, out, _ := testDeps(newMockHC(), env, nil)
		if rc := Run(context.Background(), []string{"pending"}, deps); rc != 0 {
			t.Fatalf("text rc=%d, want 0", rc)
		}
		for _, want := range []string{
			"board_ready: 0",
			"queued_starts: 0",
			"queued_merges: 0",
			"total: 0",
			"reason: none",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("text output %q missing %q", out.String(), want)
			}
		}

		deps, out, _ = testDeps(newMockHC(), env, nil)
		if rc := Run(context.Background(), []string{"pending", "--json"}, deps); rc != 0 {
			t.Fatalf("json rc=%d, want 0", rc)
		}
		var got pending.Summary
		if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
			t.Fatalf("unmarshal json: %v (raw=%s)", err, out.String())
		}
		if got.BoardReady != 0 || got.QueuedStarts != 0 || got.QueuedMerges != 0 || got.Total != 0 || got.Reason != "" || len(got.Errors) != 0 {
			t.Fatalf("unexpected empty summary: %+v", got)
		}
	})

	t.Run("counts across board, start queue, and merge queue", func(t *testing.T) {
		env, stateDir := pendingTestEnv(t)
		writePendingJSON(t, filepath.Join(stateDir, board.SnapshotFilename), board.Snapshot{
			SchemaVersion: board.SchemaVersion,
			Cards: map[string]board.Card{
				"b-1": {ID: "b-1", Column: board.ColumnReady},
				"b-2": {ID: "b-2", Column: board.ColumnReady, Blockers: []string{"wait"}},
			},
		})
		writePendingJSON(t, filepath.Join(startqueue.Dir(stateDir), "s-1.json"), startqueue.Entry{
			ID:      "s-1",
			Buckets: []string{"b"},
		})
		writePendingJSON(t, filepath.Join(stateDir, "merge-queue", "repo.json"), []merge.Item{
			{ID: "m-1", Status: merge.StatusQueued},
			{ID: "m-2", Status: merge.StatusMerged},
		})

		deps, out, _ := testDeps(newMockHC(), env, nil)
		if rc := Run(context.Background(), []string{"pending", "--json"}, deps); rc != 0 {
			t.Fatalf("json rc=%d, want 0", rc)
		}
		var got pending.Summary
		if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
			t.Fatalf("unmarshal json: %v", err)
		}
		if got.BoardReady != 1 || got.QueuedStarts != 1 || got.QueuedMerges != 1 || got.Total != 3 {
			t.Fatalf("unexpected counts: %+v", got)
		}
		if got.Reason != "board:1,starts:1,merges:1" {
			t.Fatalf("reason=%q, want board:1,starts:1,merges:1", got.Reason)
		}
		if len(got.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", got.Errors)
		}

		deps, out, _ = testDeps(newMockHC(), env, nil)
		if rc := Run(context.Background(), []string{"pending"}, deps); rc != 0 {
			t.Fatalf("text rc=%d, want 0", rc)
		}
		for _, want := range []string{
			"board_ready: 1",
			"queued_starts: 1",
			"queued_merges: 1",
			"total: 3",
			"reason: board:1,starts:1,merges:1",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("text output %q missing %q", out.String(), want)
			}
		}
	})
}

func TestPending_SurfacesErrorsInCLIAndDoctor(t *testing.T) {
	t.Parallel()
	env, stateDir := pendingTestEnv(t)
	corrupt := filepath.Join(startqueue.Dir(stateDir), "broken.json")
	if err := os.MkdirAll(filepath.Dir(corrupt), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}

	// Text output includes errors section.
	deps, out, _ := testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"pending"}, deps); rc != 0 {
		t.Fatalf("text rc=%d, want 0", rc)
	}
	if !strings.Contains(out.String(), "errors:") || !strings.Contains(out.String(), "broken.json") {
		t.Fatalf("expected error in text output, got %q", out.String())
	}

	// JSON output includes errors slice.
	deps, out, _ = testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"pending", "--json"}, deps); rc != 0 {
		t.Fatalf("json rc=%d, want 0", rc)
	}
	var got pending.Summary
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Errors) != 1 || !strings.Contains(got.Errors[0], "broken.json") {
		t.Fatalf("expected broken.json error, got %v", got.Errors)
	}

	// Doctor fails with pending: broken.
	deps, out, _ = testDeps(newMockHC(), env, map[string]bool{"hc": true, "claude": true})
	deps.Getwd = func() (string, error) { return t.TempDir(), nil }
	rc := Run(context.Background(), []string{"doctor"}, deps)
	if rc != 1 {
		t.Fatalf("doctor rc=%d, want 1 on corrupt pending store (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "pending: broken (") {
		t.Fatalf("expected pending: broken in doctor output, got %q", out.String())
	}

	// Doctor reports pending: ok when clean.
	cleanEnv, _ := pendingTestEnv(t)
	deps, out, _ = testDeps(newMockHC(), cleanEnv, map[string]bool{"hc": true, "claude": true})
	deps.Getwd = func() (string, error) { return t.TempDir(), nil }
	rc = Run(context.Background(), []string{"doctor"}, deps)
	if rc != 0 {
		t.Fatalf("doctor rc=%d, want 0 on clean state (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "; pending: ok (0)") {
		t.Fatalf("expected '; pending: ok (0)' in doctor output, got %q", out.String())
	}
}
