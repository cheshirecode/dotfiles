package merge

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitMust(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitMust(t, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitMust(t, dir, "add", "shared.txt")
	gitMust(t, dir, "commit", "-m", "initial")
	return dir
}

func makeBranch(t *testing.T, repo, branch, file, content string) {
	t.Helper()
	gitMust(t, repo, "checkout", "-b", branch, "main")
	if err := os.WriteFile(filepath.Join(repo, file), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	gitMust(t, repo, "add", file)
	gitMust(t, repo, "commit", "-m", "commit on "+branch)
	gitMust(t, repo, "checkout", "main")
}

func assertNoLeftoverWorktrees(t *testing.T, repo string) {
	t.Helper()
	out := gitMust(t, repo, "worktree", "list", "--porcelain")
	count := strings.Count(out, "worktree ")
	if count != 1 {
		t.Fatalf("expected only 1 primary worktree, got %d:\n%s", count, out)
	}
}

func TestRun_DisjointTwoBranchesOneGateRun(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "feat-a", "a.txt", "alpha\n")
	makeBranch(t, repo, "feat-b", "b.txt", "beta\n")

	if _, err := Enqueue(ctx, repo, stateDir, "feat-a", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, repo, stateDir, "feat-b", "main"); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "test -f a.txt && test -f b.txt",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !res.Disjoint || res.GateRuns != 1 || len(res.Merged) != 2 || len(res.Isolated) != 0 {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(repo, "a.txt")); err != nil {
		t.Fatalf("expected a.txt on checked-out main after --ff-only: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatalf("expected b.txt on checked-out main after --ff-only: %v", err)
	}
	items, err := List(stateDir, repo)
	if err != nil || len(items) != 0 {
		t.Fatalf("expected empty queue after merge, got %+v err=%v", items, err)
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_OverlappingNonConflictingHunksOneGateRun(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "hunk-top", "shared.txt", "LINE1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n")
	makeBranch(t, repo, "hunk-bot", "shared.txt", "line1\nline2\nline3\nline4\nline5\nline6\nline7\nLINE8\n")

	if _, err := Enqueue(ctx, repo, stateDir, "hunk-top", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, repo, stateDir, "hunk-bot", "main"); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "grep -q LINE1 shared.txt && grep -q LINE8 shared.txt",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.Disjoint {
		t.Fatalf("expected Disjoint=false for overlapping file edits")
	}
	if res.GateRuns != 1 || len(res.Merged) != 2 || len(res.Isolated) != 0 {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_ConflictingBranchIsolatedCleanLands(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "conflict-1", "shared.txt", "CONFLICT-A\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n")
	makeBranch(t, repo, "conflict-2", "shared.txt", "CONFLICT-B\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n")
	makeBranch(t, repo, "clean-ok", "clean.txt", "ok\n")

	for _, b := range []string{"conflict-1", "conflict-2", "clean-ok"} {
		if _, err := Enqueue(ctx, repo, stateDir, b, "main"); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "test -f clean.txt",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if len(res.Merged) != 2 || len(res.Isolated) != 1 {
		t.Fatalf("expected 2 merged (conflict-1, clean-ok) and 1 isolated (conflict-2), got %+v", res)
	}
	if res.Isolated[0].Branch != "conflict-2" || res.Isolated[0].Status != StatusConflicted {
		t.Fatalf("unexpected isolated item: %+v", res.Isolated[0])
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_FailingCheckBisectsAndLandsGreen(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "good", "good.txt", "good\n")
	makeBranch(t, repo, "bad", "bad.txt", "fail\n")

	if _, err := Enqueue(ctx, repo, stateDir, "good", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, repo, stateDir, "bad", "main"); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "test ! -f bad.txt",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if len(res.Merged) != 1 || res.Merged[0] != "good" {
		t.Fatalf("expected [good] merged, got %+v", res)
	}
	if len(res.Isolated) != 1 || res.Isolated[0].Branch != "bad" || res.Isolated[0].Status != StatusFailed {
		t.Fatalf("expected [bad] isolated as failed, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(repo, "good.txt")); err != nil {
		t.Fatalf("expected good.txt landed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "bad.txt")); !os.IsNotExist(err) {
		t.Fatalf("bad.txt must not land on main")
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_UncheckedOutBaseAndDirtyCheckedOutBase(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	// Unchecked-out main advances via update-ref CAS.
	makeBranch(t, repo, "feat-cas", "cas.txt", "cas\n")
	gitMust(t, repo, "checkout", "--detach", "HEAD")

	if _, err := Enqueue(ctx, repo, stateDir, "feat-cas", "main"); err != nil {
		t.Fatal(err)
	}
	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "test -f cas.txt",
	})
	if err != nil {
		t.Fatalf("Run (detached) error: %v", err)
	}
	if len(res.Merged) != 1 || res.NewHead == "" {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	if mainSHA := gitMust(t, repo, "rev-parse", "refs/heads/main"); mainSHA != res.NewHead {
		t.Fatalf("refs/heads/main=%s, want %s", mainSHA, res.NewHead)
	}

	// Dirty checked-out main refuses cleanly without mutating repo or queue.
	gitMust(t, repo, "checkout", "main")
	makeBranch(t, repo, "feat-dirty", "dirty.txt", "dirty\n")
	if _, err := Enqueue(ctx, repo, stateDir, "feat-dirty", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "uncommitted.txt"), []byte("wip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeSHA := gitMust(t, repo, "rev-parse", "main")
	_, err = Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "true",
	})
	if !errors.Is(err, ErrDirtyBase) {
		t.Fatalf("expected ErrDirtyBase, got %v", err)
	}
	if afterSHA := gitMust(t, repo, "rev-parse", "main"); afterSHA != beforeSHA {
		t.Fatalf("dirty base mutated: before=%s after=%s", beforeSHA, afterSHA)
	}
	assertNoLeftoverWorktrees(t, repo)
}
