package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/merge"
)

func initCLITestRepo(t *testing.T) (repo, wt, stateDir string) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	repo = t.TempDir()
	stateDir = t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "initial")

	wt = filepath.Join(t.TempDir(), "wt-autoland")
	runGit(repo, "worktree", "add", "-b", "fleet/cli-wt-1", wt, "main")
	t.Cleanup(func() {
		cmd := exec.Command("git", "worktree", "remove", "--force", wt)
		cmd.Dir = repo
		_ = cmd.Run()
	})
	return repo, wt, stateDir
}

func TestParseMergeEnqueueArgs(t *testing.T) {
	opts, err := parseMergeEnqueueArgs([]string{"--commit", "--message", "feat: ok", "--base", "main", "--json", "/tmp/wt"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !opts.commit || opts.message != "feat: ok" || opts.base != "main" || !opts.jsonOut || opts.target != "/tmp/wt" {
		t.Fatalf("unexpected opts: %+v", opts)
	}

	if _, err := parseMergeEnqueueArgs([]string{"--message", "orphan", "/tmp/wt"}); err == nil {
		t.Fatalf("expected error when --message is passed without --commit")
	}
}

func TestRunMergeEnqueueWithAutoland_CommitJSON(t *testing.T) {
	_, wt, stateDir := initCLITestRepo(t)
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	deps := Deps{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string {
			if k == "FLEET_STATE_DIR" || k == "XDG_STATE_HOME" {
				return stateDir
			}
			return ""
		},
		Getwd: func() (string, error) { return wt, nil },
	}

	rc := runMergeEnqueueWithAutoland(context.Background(), []string{"--commit", "--message", "feat(fleet): cli test", "--json", wt}, deps)
	if rc != 0 {
		t.Fatalf("expected rc=0, got %d stderr=%q stdout=%q", rc, stderr.String(), stdout.String())
	}
	var got merge.CommitAndEnqueueResult
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode json: %v (raw=%q)", err, stdout.String())
	}
	if got.Commit.State != merge.AutolandCommitted || got.Commit.Message != "feat(fleet): cli test" {
		t.Fatalf("unexpected commit result: %+v", got.Commit)
	}
	if !strings.EqualFold(got.Item.Branch, "fleet/cli-wt-1") || got.Item.Status != merge.StatusQueued {
		t.Fatalf("unexpected queue item: %+v", got.Item)
	}
}
