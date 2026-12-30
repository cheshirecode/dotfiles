package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/merge"
)

// TestDoctor_MergeQueueRow pins the `doctor` merge-queue row: it reuses the
// merge queue's loading API (merge.Inspect) read-only from the consumer's
// vantage (the current working directory, the same repoDir `fleet merge list`
// reads) and reports the four-state verdict. Absent never reads as ok and
// never fails doctor by itself; broken fails doctor so a silently-broken queue
// file surfaces; conflicted/failed counts read as a non-fatal attention row.
func TestDoctor_MergeQueueRow(t *testing.T) {
	t.Parallel()

	// mergeQueueEnv returns a doctor-safe env whose XDG_STATE_HOME doubles as
	// the merge queue state root, plus the derived fleet state dir.
	mergeQueueEnv := func() (map[string]string, string) {
		tmp := t.TempDir()
		env := map[string]string{
			"HOME":               tmp,
			"HERDR_FLEET_CONFIG": filepath.Join(tmp, "empty.cfg"),
			"XDG_STATE_HOME":     tmp,
			"HERDR_OPENCODE_LOG": filepath.Join(tmp, "no-opencode.log"),
		}
		return env, filepath.Join(tmp, "herdr-fleet")
	}

	runDoctor := func(env map[string]string, repoDir string) (int, string) {
		mock := newMockHC()
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		deps.Getwd = func() (string, error) { return repoDir, nil }
		var out strings.Builder
		deps.Stdout = &out
		rc := Run(context.Background(), []string{"doctor"}, deps)
		return rc, out.String()
	}

	t.Run("absent for a git repo without a queue file", func(t *testing.T) {
		env, _ := mergeQueueEnv()
		repo := filepath.Join(t.TempDir(), "repo")
		initGitRepo(t, repo)
		rc, out := runDoctor(env, repo)
		if rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on absent merge queue (out=%s)", rc, out)
		}
		if !strings.Contains(out, "; merge-queue: absent") {
			t.Fatalf("expected merge-queue: absent, got %s", out)
		}
		if strings.Contains(out, "merge-queue: broken") {
			t.Fatalf("absent must not read as broken: %s", out)
		}
	})

	t.Run("absent for a non-git working directory", func(t *testing.T) {
		env, _ := mergeQueueEnv()
		plain := t.TempDir()
		rc, out := runDoctor(env, plain)
		if rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on absent (out=%s)", rc, out)
		}
		if !strings.Contains(out, "; merge-queue: absent") {
			t.Fatalf("expected merge-queue: absent, got %s", out)
		}
	})

	t.Run("ok reports the queued count", func(t *testing.T) {
		env, stateDir := mergeQueueEnv()
		repo := filepath.Join(t.TempDir(), "repo")
		initGitRepo(t, repo)
		for i := 0; i < 2; i++ {
			if _, err := merge.Enqueue(context.Background(), repo, stateDir, "main", "main"); err != nil {
				t.Fatalf("enqueue %d: %v", i, err)
			}
		}
		rc, out := runDoctor(env, repo)
		if rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on ok queue (out=%s)", rc, out)
		}
		if !strings.Contains(out, "; merge-queue: ok (2 queued)") {
			t.Fatalf("expected merge-queue: ok (2 queued), got %s", out)
		}
	})

	t.Run("ok with an empty queue file stays ok, not absent", func(t *testing.T) {
		env, stateDir := mergeQueueEnv()
		repo := filepath.Join(t.TempDir(), "repo")
		initGitRepo(t, repo)
		item, err := merge.Enqueue(context.Background(), repo, stateDir, "main", "main")
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		if err := merge.Drop(stateDir, repo, item.ID); err != nil {
			t.Fatalf("drop: %v", err)
		}
		// Sanity: the file must still exist after the drop, otherwise this
		// subtest would pin the absent state instead of ok-with-zero-items.
		if path, err := queueJSONPath(t, stateDir); err != nil || path == "" {
			t.Fatalf("queue file should exist after drop (path=%q err=%v)", path, err)
		}
		rc, out := runDoctor(env, repo)
		if rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on empty queue (out=%s)", rc, out)
		}
		if !strings.Contains(out, "; merge-queue: ok (0 queued)") {
			t.Fatalf("expected merge-queue: ok (0 queued), got %s", out)
		}
		if strings.Contains(out, "; merge-queue: absent") {
			t.Fatalf("existing-but-empty queue must not read as absent: %s", out)
		}
	})

	t.Run("attention reports conflicted and failed counts without failing doctor", func(t *testing.T) {
		env, stateDir := mergeQueueEnv()
		repo := filepath.Join(t.TempDir(), "repo")
		initGitRepo(t, repo)
		for i := 0; i < 2; i++ {
			if _, err := merge.Enqueue(context.Background(), repo, stateDir, "main", "main"); err != nil {
				t.Fatalf("enqueue %d: %v", i, err)
			}
		}
		setQueueStatuses(t, stateDir, merge.StatusConflicted, merge.StatusFailed)
		rc, out := runDoctor(env, repo)
		if rc != 0 {
			t.Fatalf("attention is a non-fatal warning, want rc 0 (out=%s)", out)
		}
		if !strings.Contains(out, "merge-queue: 1 conflicted, 1 failed (inspect with fleet merge list)") {
			t.Fatalf("expected attention detail line, got %s", out)
		}
		if !strings.Contains(out, "; merge-queue: attention (1 conflicted, 1 failed)") {
			t.Fatalf("expected merge-queue: attention row, got %s", out)
		}
	})

	t.Run("broken fails doctor with a detail line", func(t *testing.T) {
		env, stateDir := mergeQueueEnv()
		repo := filepath.Join(t.TempDir(), "repo")
		initGitRepo(t, repo)
		if _, err := merge.Enqueue(context.Background(), repo, stateDir, "main", "main"); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		path, err := queueJSONPath(t, stateDir)
		if err != nil {
			t.Fatalf("queue file: %v", err)
		}
		if err := os.WriteFile(path, []byte("not json\n"), 0o644); err != nil {
			t.Fatalf("write corrupt queue: %v", err)
		}
		rc, out := runDoctor(env, repo)
		if rc != 1 {
			t.Fatalf("broken merge queue must fail doctor, want rc 1 (out=%s)", out)
		}
		if !strings.Contains(out, "merge-queue: broken") {
			t.Fatalf("expected merge-queue: broken, got %s", out)
		}
		if !strings.Contains(out, "parse queue") {
			t.Fatalf("broken detail should name the parse failure, got %s", out)
		}
	})
}

// initGitRepo creates a minimal git repository with one commit on main so
// doctor's repo resolution and merge.Enqueue have a real ref to read.
func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "test@example.invalid")
	run("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "seed")
}

// queueJSONPath locates the repo's queue file inside a fresh test state dir by
// globbing (the state dir hosts exactly one repo's queue) and asserts the
// file exists.
func queueJSONPath(t *testing.T, stateDir string) (string, error) {
	t.Helper()
	paths, gerr := filepath.Glob(filepath.Join(stateDir, "merge-queue", "*.json"))
	if gerr != nil {
		t.Fatalf("glob queue dir: %v", gerr)
	}
	if len(paths) != 1 {
		t.Fatalf("expected exactly one queue json under %s, got %v", stateDir, paths)
	}
	if _, err := os.Stat(paths[0]); err != nil {
		return "", err
	}
	return paths[0], nil
}

// setQueueStatuses rewrites the queued items' statuses to the given values so
// the doctor row can be pinned against a queue carrying conflicts and
// failures. It writes through encoding/json directly (the queue file is a
// test fixture here, not something doctor may mutate).
func setQueueStatuses(t *testing.T, stateDir string, statuses ...string) {
	t.Helper()
	path, err := queueJSONPath(t, stateDir)
	if err != nil {
		t.Fatalf("queue file: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	var items []merge.Item
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatalf("unmarshal queue: %v", err)
	}
	if len(items) != len(statuses) {
		t.Fatalf("queue has %d items, want %d", len(items), len(statuses))
	}
	for i, s := range statuses {
		items[i].Status = s
	}
	out, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		t.Fatalf("marshal queue: %v", err)
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
		t.Fatalf("write queue: %v", err)
	}
}
