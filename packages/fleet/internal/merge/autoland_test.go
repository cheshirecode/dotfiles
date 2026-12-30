package merge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func addWorkerWorktree(t *testing.T, repo, branch string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "wt-"+strings.ReplaceAll(branch, "/", "-"))
	gitMust(t, repo, "worktree", "add", "-b", branch, wt, "main")
	t.Cleanup(func() {
		_, _, _, _ = runGit(context.Background(), repo, "worktree", "remove", "--force", wt)
	})
	return wt
}

func withGitAuthorEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

func TestCommitWorktree_RefusesMainAndMasterAndDetachedHead(t *testing.T) {
	withGitAuthorEnv(t)
	ctx := context.Background()

	t.Run("main", func(t *testing.T) {
		repo := initTestRepo(t)
		if err := os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := CommitWorktree(ctx, repo, "", CommitOptions{})
		if !errors.Is(err, ErrProtectedBranch) {
			t.Fatalf("expected ErrProtectedBranch on main, got %v", err)
		}
	})

	t.Run("master", func(t *testing.T) {
		repo := initTestRepo(t)
		gitMust(t, repo, "checkout", "-b", "master")
		if err := os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := CommitWorktree(ctx, repo, "", CommitOptions{})
		if !errors.Is(err, ErrProtectedBranch) {
			t.Fatalf("expected ErrProtectedBranch on master, got %v", err)
		}
	})

	t.Run("detached HEAD", func(t *testing.T) {
		repo := initTestRepo(t)
		gitMust(t, repo, "checkout", "--detach", "HEAD")
		if err := os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := CommitWorktree(ctx, repo, "", CommitOptions{})
		if !errors.Is(err, ErrDetachedHead) {
			t.Fatalf("expected ErrDetachedHead, got %v", err)
		}
	})
}

func TestCommitWorktree_CleanTreeReturnsSkipped(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	wt := addWorkerWorktree(t, repo, "fleet/clean-1")
	beforeSHA := gitMust(t, wt, "rev-parse", "HEAD")

	res, err := CommitWorktree(context.Background(), wt, "", CommitOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.State != AutolandSkipped {
		t.Fatalf("expected state=%s, got %q", AutolandSkipped, res.State)
	}
	if res.Branch != "fleet/clean-1" {
		t.Fatalf("expected branch=fleet/clean-1, got %q", res.Branch)
	}
	if res.CommitSHA != "" || res.FilesChanged != 0 {
		t.Fatalf("expected no commit and 0 files, got %+v", res)
	}
	afterSHA := gitMust(t, wt, "rev-parse", "HEAD")
	if afterSHA != beforeSHA {
		t.Fatalf("expected HEAD unchanged (%s), got %s", beforeSHA, afterSHA)
	}
}

func TestCommitAndEnqueue_DirtyWorkerExcludesLocalResidueAndEnqueues(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	queueDir := t.TempDir()
	wt := addWorkerWorktree(t, repo, "fleet/worker-1")
	ctx := context.Background()

	// Real worker change.
	if err := os.WriteFile(filepath.Join(wt, "feature.txt"), []byte("hello world\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Untracked test residue that must be excluded.
	residueDir := filepath.Join(wt, "packages", "fleet", "internal", "cli", ".local")
	if err := os.MkdirAll(residueDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(residueDir, "state.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := CommitAndEnqueue(ctx, queueDir, wt, "main", "", CommitOptions{})
	if err != nil {
		t.Fatalf("CommitAndEnqueue failed: %v", err)
	}
	if got.Commit.State != AutolandCommitted {
		t.Fatalf("expected state=%s, got %q", AutolandCommitted, got.Commit.State)
	}
	if got.Commit.Branch != "fleet/worker-1" {
		t.Fatalf("expected branch=fleet/worker-1, got %q", got.Commit.Branch)
	}
	if got.Commit.FilesChanged != 1 {
		t.Fatalf("expected FilesChanged=1 (excluding .local residue), got %d", got.Commit.FilesChanged)
	}
	if got.Commit.CommitSHA == "" {
		t.Fatalf("expected non-empty CommitSHA")
	}
	if got.Commit.Message != "chore(fleet): save worker-1 worktree changes" {
		t.Fatalf("unexpected default commit message: %q", got.Commit.Message)
	}

	// Verify residue was not committed.
	committedFiles := gitMust(t, wt, "show", "--name-only", "--pretty=format:", got.Commit.CommitSHA)
	if strings.TrimSpace(committedFiles) != "feature.txt" {
		t.Fatalf("expected only feature.txt committed, got %q", committedFiles)
	}

	// Verify queue entry.
	items, err := List(queueDir, repo)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 queued item, got %d (%+v)", len(items), items)
	}
	if items[0].Branch != "fleet/worker-1" || items[0].Status != StatusQueued {
		t.Fatalf("unexpected queue item: %+v", items[0])
	}
	if len(items[0].Files) != 1 || items[0].Files[0] != "feature.txt" {
		t.Fatalf("unexpected queue files: %+v", items[0].Files)
	}
}

func TestCommitAndEnqueue_FailingLeakGuardFailsClosed(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	queueDir := t.TempDir()
	wt := addWorkerWorktree(t, repo, "fleet/worker-leak")
	beforeSHA := gitMust(t, wt, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(wt, "secret.txt"), []byte("bad token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(wt, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := filepath.Join(binDir, "leak-guard.sh")
	if err := os.WriteFile(guard, []byte("#!/bin/sh\necho \"leak detected\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := CommitAndEnqueue(context.Background(), queueDir, wt, "main", "feat: add secret", CommitOptions{})
	if !errors.Is(err, ErrLeakGuardFailed) {
		t.Fatalf("expected ErrLeakGuardFailed, got %v", err)
	}
	if !strings.Contains(err.Error(), "leak detected") {
		t.Fatalf("expected leak-guard stderr in error, got: %v", err)
	}

	afterSHA := gitMust(t, wt, "rev-parse", "HEAD")
	if afterSHA != beforeSHA {
		t.Fatalf("expected no commit when leak-guard fails: before=%s after=%s", beforeSHA, afterSHA)
	}
	staged := gitMust(t, wt, "diff", "--cached", "--name-only")
	if staged != "" {
		t.Fatalf("expected index unstaged after leak-guard failure, got: %q", staged)
	}
	items, err := List(queueDir, repo)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected nothing enqueued after leak-guard failure, got %+v", items)
	}
}

func TestCommitWorktree_OnlyExcludedResidueReturnsSkipped(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	wt := addWorkerWorktree(t, repo, "fleet/residue-only")
	beforeSHA := gitMust(t, wt, "rev-parse", "HEAD")

	residueDir := filepath.Join(wt, "packages", "fleet", "internal", "cli", ".local")
	if err := os.MkdirAll(residueDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(residueDir, "tmp.txt"), []byte("residue\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := CommitWorktree(context.Background(), wt, "", CommitOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.State != AutolandSkipped {
		t.Fatalf("expected state=%s when only excluded residue exists, got %q", AutolandSkipped, res.State)
	}
	afterSHA := gitMust(t, wt, "rev-parse", "HEAD")
	if afterSHA != beforeSHA {
		t.Fatalf("expected HEAD unchanged (%s), got %s", beforeSHA, afterSHA)
	}
}

func TestCommitAndEnqueue_ExcludesBuiltFleetBinary(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	queueDir := t.TempDir()
	wt := addWorkerWorktree(t, repo, "fleet/binary-guard")
	ctx := context.Background()

	// A worker that builds without -o leaves the binary at the default
	// repo-relative path. It must never be staged or committed.
	binPath := filepath.Join(wt, "packages", "fleet", "fleet")
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, []byte("fake elf binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "feature.txt"), []byte("real change\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := CommitAndEnqueue(ctx, queueDir, wt, "main", "", CommitOptions{})
	if err != nil {
		t.Fatalf("CommitAndEnqueue failed: %v", err)
	}
	if got.Commit.FilesChanged != 1 {
		t.Fatalf("expected FilesChanged=1 (binary excluded), got %d", got.Commit.FilesChanged)
	}
	committedFiles := gitMust(t, wt, "show", "--name-only", "--pretty=format:", got.Commit.CommitSHA)
	if strings.TrimSpace(committedFiles) != "feature.txt" {
		t.Fatalf("expected only feature.txt committed, got %q", committedFiles)
	}
	if _, statErr := os.Stat(binPath); statErr != nil {
		t.Fatalf("exclusion must not delete the binary from the worktree: %v", statErr)
	}
	staged := gitMust(t, wt, "diff", "--cached", "--name-only")
	if staged != "" {
		t.Fatalf("expected clean index after commit, got %q", staged)
	}
}

func TestCommitAndEnqueue_RefusesOversizedFile(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	queueDir := t.TempDir()
	wt := addWorkerWorktree(t, repo, "fleet/big-file")
	beforeSHA := gitMust(t, wt, "rev-parse", "HEAD")
	ctx := context.Background()

	bigPath := filepath.Join(wt, "big.bin")
	big := bytes.Repeat([]byte{0x41}, 6*1024*1024) // 6 MiB > MaxAutolandFileBytes
	if err := os.WriteFile(bigPath, big, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := CommitAndEnqueue(ctx, queueDir, wt, "main", "feat: add big blob", CommitOptions{})
	if !errors.Is(err, ErrLargeFile) {
		t.Fatalf("expected ErrLargeFile, got %v", err)
	}
	if !strings.Contains(err.Error(), "big.bin") {
		t.Fatalf("expected offending path in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprint(len(big))) {
		t.Fatalf("expected offending size in error, got: %v", err)
	}
	afterSHA := gitMust(t, wt, "rev-parse", "HEAD")
	if afterSHA != beforeSHA {
		t.Fatalf("expected no commit when file too large: before=%s after=%s", beforeSHA, afterSHA)
	}
	staged := gitMust(t, wt, "diff", "--cached", "--name-only")
	if staged != "" {
		t.Fatalf("expected index unstaged after size refusal, got: %q", staged)
	}
	if _, statErr := os.Stat(bigPath); statErr != nil {
		t.Fatalf("refusal must not delete the file: %v", statErr)
	}
	items, listErr := List(queueDir, repo)
	if listErr != nil {
		t.Fatalf("List failed: %v", listErr)
	}
	if len(items) != 0 {
		t.Fatalf("expected nothing enqueued after size refusal, got %+v", items)
	}
}

func TestCommitWorktree_FileSizeBoundary(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	ctx := context.Background()

	t.Run("exactly MaxAutolandFileBytes commits", func(t *testing.T) {
		wt := addWorkerWorktree(t, repo, "fleet/boundary-ok")
		atLimit := bytes.Repeat([]byte{0x42}, MaxAutolandFileBytes)
		if err := os.WriteFile(filepath.Join(wt, "at-limit.bin"), atLimit, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := CommitWorktree(ctx, wt, "feat: at limit", CommitOptions{})
		if err != nil {
			t.Fatalf("expected file at exact limit to commit, got %v", err)
		}
		if res.State != AutolandCommitted || res.FilesChanged != 1 {
			t.Fatalf("expected committed 1 file, got %+v", res)
		}
	})

	t.Run("one byte over refuses with ErrLargeFile", func(t *testing.T) {
		wt := addWorkerWorktree(t, repo, "fleet/boundary-over")
		over := bytes.Repeat([]byte{0x43}, MaxAutolandFileBytes+1)
		if err := os.WriteFile(filepath.Join(wt, "over.bin"), over, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := CommitWorktree(ctx, wt, "feat: over limit", CommitOptions{})
		if !errors.Is(err, ErrLargeFile) {
			t.Fatalf("expected ErrLargeFile, got %v", err)
		}
		staged := gitMust(t, wt, "diff", "--cached", "--name-only")
		if staged != "" {
			t.Fatalf("expected index unstaged after size refusal, got: %q", staged)
		}
	})
}

func TestCommitWorktree_SmallSourceFileStillCommits(t *testing.T) {
	withGitAuthorEnv(t)
	repo := initTestRepo(t)
	wt := addWorkerWorktree(t, repo, "fleet/small-src")
	beforeSHA := gitMust(t, wt, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(wt, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := CommitWorktree(context.Background(), wt, "feat: small source", CommitOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.State != AutolandCommitted || res.FilesChanged != 1 {
		t.Fatalf("expected committed 1 file, got %+v", res)
	}
	afterSHA := gitMust(t, wt, "rev-parse", "HEAD")
	if afterSHA == beforeSHA {
		t.Fatalf("expected HEAD to advance, stayed at %s", beforeSHA)
	}
}
