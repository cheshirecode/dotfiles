package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/worktree"
)

func TestNextName_SkipsLiveAndOccupied(t *testing.T) {
	t.Parallel()
	live := []hc.Terminal{{Name: "fl2-coder-2"}}
	occupied := map[string]bool{"fl2-coder-1": true, "fl2-coder-3": false}

	if got := nextName(2, "coder", live, occupied); got != "fl2-coder-3" {
		t.Fatalf("nextName() = %q, want fl2-coder-3", got)
	}
	if got := nextName(2, "coder", live, nil); got != "fl2-coder-1" {
		t.Fatalf("nextName(nil occupied) = %q, want fl2-coder-1", got)
	}
}

func initTempRepo(t *testing.T) (repo, trees string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	repo = filepath.Join(base, "repo")
	trees = filepath.Join(base, "trees")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return repo, trees
}

func TestNew_WorktreeSkipsExistingBranchAndWorktreeDir(t *testing.T) {
	t.Parallel()

	t.Run("skips existing fleet branch and live terminal", func(t *testing.T) {
		t.Parallel()
		repo, trees := initTempRepo(t)
		// Simulate a previous fl1-coder-1 whose branch was left behind after close.
		cmd := exec.Command("git", "-C", repo, "branch", "fleet/fl1-coder-1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git branch failed: %v\n%s", err, out)
		}

		mock := newMockHC()
		// Live terminal occupies fl1-coder-2.
		mock.lsJSON = `{"terminals":[{"address":"t2","name":"fl1-coder-2","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"fl1-coder-2","fleet.harness":"claude"}}]}`
		mock.getByID["t9"] = `{"address":"t9","name":"fl1-coder-3","state":"live","first_message":{"sent":true},"labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"fl1-coder-3","fleet.harness":"claude"}}`

		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     t.TempDir(),
			"HERDR_FLEET_TREES":  trees,
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		var stderr strings.Builder
		deps.Stderr = &stderr
		deps.Getwd = func() (string, error) { return repo, nil }
		deps.Worktree = worktree.Create

		rc := Run(context.Background(), []string{
			"new", "--lane", "coder", "--worktree",
			"--harness", "claude", "--model", "sonnet",
			"--", "do work",
		}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}

		wantWT := filepath.Join(trees, filepath.Base(repo), "fl1-coder-3")
		if _, err := os.Stat(wantWT); err != nil {
			t.Fatalf("expected worktree %s to be created: %v", wantWT, err)
		}
	})

	t.Run("skips existing worktree directory without branch", func(t *testing.T) {
		t.Parallel()
		repo, trees := initTempRepo(t)
		staleDir := filepath.Join(trees, filepath.Base(repo), "fl1-coder-1")
		if err := os.MkdirAll(staleDir, 0o755); err != nil {
			t.Fatalf("mkdir stale dir: %v", err)
		}

		mock := newMockHC()
		mock.lsJSON = `{"terminals":[]}`
		mock.getByID["t9"] = `{"address":"t9","name":"fl1-coder-2","state":"live","first_message":{"sent":true},"labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"fl1-coder-2","fleet.harness":"claude"}}`

		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     t.TempDir(),
			"HERDR_FLEET_TREES":  trees,
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		var stderr strings.Builder
		deps.Stderr = &stderr
		deps.Getwd = func() (string, error) { return repo, nil }
		deps.Worktree = worktree.Create

		rc := Run(context.Background(), []string{
			"new", "--lane", "coder", "--worktree",
			"--harness", "claude", "--model", "sonnet",
			"--", "do work",
		}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}

		wantWT := filepath.Join(trees, filepath.Base(repo), "fl1-coder-2")
		if _, err := os.Stat(wantWT); err != nil {
			t.Fatalf("expected worktree %s to be created: %v", wantWT, err)
		}
	})
}
