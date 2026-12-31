package merge

import (
	"context"
	"encoding/json"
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

func TestRun_RefusesUngatedNonDryRun(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "feat-a", "a.txt", "alpha\n")
	if _, err := Enqueue(ctx, repo, stateDir, "feat-a", "main"); err != nil {
		t.Fatal(err)
	}

	beforeSHA := gitMust(t, repo, "rev-parse", "main")
	_, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
	})
	if !errors.Is(err, ErrNoCheckCmd) {
		t.Fatalf("expected ErrNoCheckCmd for non-dry-run with empty CheckCmd, got %v", err)
	}
	if afterSHA := gitMust(t, repo, "rev-parse", "main"); afterSHA != beforeSHA {
		t.Fatalf("ungated refusal must not mutate main: before=%s after=%s", beforeSHA, afterSHA)
	}
	items, lerr := List(stateDir, repo)
	if lerr != nil || len(items) != 1 || items[0].Status != StatusQueued {
		t.Fatalf("item must stay queued after ungated refusal, got %+v err=%v", items, lerr)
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

func TestRun_BaseCheckedOutInLinkedWorktree(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "feat-linked", "linked.txt", "linked\n")
	// Detach primary repo so main can be checked out in a linked worktree.
	gitMust(t, repo, "checkout", "--detach", "HEAD")

	linkedWT := filepath.Join(t.TempDir(), "linked-main")
	gitMust(t, repo, "worktree", "add", linkedWT, "main")
	t.Cleanup(func() {
		_, _, _, _ = runGit(context.Background(), repo, "worktree", "remove", "--force", linkedWT)
	})

	// (a) Clean linked worktree advances its working tree and index via --ff-only.
	if _, err := Enqueue(ctx, repo, stateDir, "feat-linked", "main"); err != nil {
		t.Fatal(err)
	}
	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "test -f linked.txt",
	})
	if err != nil {
		t.Fatalf("Run (clean linked worktree) error: %v", err)
	}
	if len(res.Merged) != 1 || res.Merged[0] != "feat-linked" || res.NewHead == "" {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(linkedWT, "linked.txt")); err != nil {
		t.Fatalf("expected linked.txt in linked worktree after --ff-only: %v", err)
	}
	if status := gitMust(t, linkedWT, "status", "--porcelain"); status != "" {
		t.Fatalf("linked worktree index/tree not clean after --ff-only: %q", status)
	}
	if head := gitMust(t, linkedWT, "rev-parse", "HEAD"); head != res.NewHead {
		t.Fatalf("linked worktree HEAD=%s, want %s", head, res.NewHead)
	}

	// (b) Dirty linked worktree refuses with ErrDirtyBase without mutating refs.
	gitMust(t, repo, "branch", "feat-linked-dirty", "main")
	dirtySrc := filepath.Join(t.TempDir(), "dirty-wt")
	gitMust(t, repo, "worktree", "add", dirtySrc, "feat-linked-dirty")
	if err := os.WriteFile(filepath.Join(dirtySrc, "dirty-branch.txt"), []byte("change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitMust(t, dirtySrc, "add", "dirty-branch.txt")
	gitMust(t, dirtySrc, "commit", "-m", "feat-linked-dirty")
	gitMust(t, repo, "worktree", "remove", "--force", dirtySrc)

	if _, err := Enqueue(ctx, repo, stateDir, "feat-linked-dirty", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linkedWT, "uncommitted.txt"), []byte("wip\n"), 0o600); err != nil {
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
		t.Fatalf("expected ErrDirtyBase for dirty linked worktree, got %v", err)
	}
	if afterSHA := gitMust(t, repo, "rev-parse", "main"); afterSHA != beforeSHA {
		t.Fatalf("dirty linked base mutated main: before=%s after=%s", beforeSHA, afterSHA)
	}
}

func TestRun_SingleItemCheckFailure(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "solo-fail", "solo.txt", "boom\n")
	if _, err := Enqueue(ctx, repo, stateDir, "solo-fail", "main"); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "echo gate-failed && exit 1",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if len(res.Merged) != 0 {
		t.Fatalf("expected 0 merged, got %+v", res.Merged)
	}
	if len(res.Isolated) != 1 || res.Isolated[0].Branch != "solo-fail" || res.Isolated[0].Status != StatusFailed {
		t.Fatalf("expected solo-fail isolated as failed, got %+v", res.Isolated)
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_InteractionPeel(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "inter-a", "a.txt", "alpha\n")
	makeBranch(t, repo, "inter-b", "b.txt", "beta\n")

	if _, err := Enqueue(ctx, repo, stateDir, "inter-a", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, repo, stateDir, "inter-b", "main"); err != nil {
		t.Fatal(err)
	}

	// Each branch passes alone; together they fail.
	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "! (test -f a.txt && test -f b.txt)",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if len(res.Merged) != 1 || res.Merged[0] != "inter-a" {
		t.Fatalf("expected [inter-a] merged, got %+v", res.Merged)
	}
	if len(res.Isolated) != 1 || res.Isolated[0].Branch != "inter-b" || res.Isolated[0].Status != StatusFailed {
		t.Fatalf("expected [inter-b] isolated as failed, got %+v", res.Isolated)
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_DryRun(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "dry-a", "a.txt", "alpha\n")
	makeBranch(t, repo, "dry-b", "b.txt", "beta\n")
	beforeSHA := gitMust(t, repo, "rev-parse", "main")

	if _, err := Enqueue(ctx, repo, stateDir, "dry-a", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, repo, stateDir, "dry-b", "main"); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "exit 99",
		DryRun:   true,
	})
	if err != nil {
		t.Fatalf("Run (dry-run) error: %v", err)
	}
	if !res.DryRun || res.GateRuns != 0 || len(res.Merged) != 2 || len(res.Isolated) != 0 {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	if afterSHA := gitMust(t, repo, "rev-parse", "main"); afterSHA != beforeSHA {
		t.Fatalf("dry-run mutated main: before=%s after=%s", beforeSHA, afterSHA)
	}
	items, err := List(stateDir, repo)
	if err != nil || len(items) != 2 {
		t.Fatalf("expected queue untouched with 2 items, got %+v err=%v", items, err)
	}
	for _, it := range items {
		if it.Status != StatusQueued {
			t.Fatalf("expected item %s to remain queued, got %s", it.Branch, it.Status)
		}
	}
	assertNoLeftoverWorktrees(t, repo)
}

func TestRun_MergeTreeFatalError(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "feat-fatal", "f.txt", "fatal\n")
	if _, err := Enqueue(ctx, repo, stateDir, "feat-fatal", "main"); err != nil {
		t.Fatal(err)
	}

	// Wrap git so only `merge-tree --write-tree` exits 128.
	binDir := t.TempDir()
	wrapper := filepath.Join(binDir, "git")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"merge-tree\" ] && [ \"$2\" = \"--write-tree\" ]; then\n" +
		"  echo \"fatal: simulated merge-tree failure\" >&2\n" +
		"  exit 128\n" +
		"fi\n" +
		"exec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "true",
	})
	if err == nil {
		t.Fatalf("expected fatal error on merge-tree exit 128, got nil (res=%+v)", res)
	}
	if !strings.Contains(err.Error(), "128") {
		t.Fatalf("expected error to mention exit code 128, got: %v", err)
	}
	if len(res.Isolated) != 0 {
		t.Fatalf("fatal merge-tree error must not be laundered into isolated conflict: %+v", res.Isolated)
	}
}

func makeWorktreeBranch(t *testing.T, repo, branch, file, content string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), strings.ReplaceAll(branch, "/", "-"))
	gitMust(t, repo, "worktree", "add", "-b", branch, wt, "main")
	if err := os.WriteFile(filepath.Join(wt, file), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return wt
}

func TestRun_CleanZeroLLMCommitEnqueueRunFFOnly(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	baseSHA := gitMust(t, repo, "rev-parse", "main")
	wt := makeWorktreeBranch(t, repo, "fleet/clean-1", "clean.txt", "ok\n")

	ce, err := CommitAndEnqueue(ctx, stateDir, wt, "main", "feat: clean change", CommitOptions{SkipLeakGuard: true})
	if err != nil {
		t.Fatalf("CommitAndEnqueue error: %v", err)
	}
	if ce.Commit.State != "committed" || ce.Commit.CommitSHA == "" {
		t.Fatalf("unexpected commit result: %+v", ce.Commit)
	}
	if got := gitMust(t, repo, "rev-parse", "main"); got != baseSHA {
		t.Fatalf("main moved before Run: got %s want %s", got, baseSHA)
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
	if len(res.Merged) != 1 || res.Merged[0] != "fleet/clean-1" {
		t.Fatalf("expected fleet/clean-1 merged, got %+v", res)
	}
	if len(res.Isolated) != 0 {
		t.Fatalf("expected no isolated items on clean merge, got %+v", res.Isolated)
	}
	if res.NewHead != ce.Commit.CommitSHA {
		t.Fatalf("expected ff-only NewHead=%s, got %s", ce.Commit.CommitSHA, res.NewHead)
	}

	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if v, ok := payload["escalation_required"]; ok && v == true {
		t.Fatalf("clean zero-LLM merge must NOT set escalation_required=true: %s", string(raw))
	}
	if strings.Contains(string(raw), "escalate_to_llm") {
		t.Fatalf("clean zero-LLM merge must NOT emit escalation hint: %s", string(raw))
	}
}

func TestRun_FailingCheckIsolatedWithDiagnosticsAndEscalation(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	baseSHA := gitMust(t, repo, "rev-parse", "main")
	wt := makeWorktreeBranch(t, repo, "fleet/fail-check", "feature.txt", "boom\n")
	if _, err := CommitAndEnqueue(ctx, stateDir, wt, "main", "feat: fail check", CommitOptions{SkipLeakGuard: true}); err != nil {
		t.Fatalf("CommitAndEnqueue error: %v", err)
	}

	checkCmd := "echo check-stdout-line; echo check-stderr-line >&2; exit 42"
	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: checkCmd,
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if got := gitMust(t, repo, "rev-parse", "main"); got != baseSHA {
		t.Fatalf("main must remain untouched on failing gate: got %s want %s", got, baseSHA)
	}
	if len(res.Merged) != 0 || len(res.Isolated) != 1 {
		t.Fatalf("expected 0 merged and 1 isolated, got %+v", res)
	}

	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		EscalationRequired bool             `json:"escalation_required"`
		Isolated           []map[string]any `json:"isolated"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.EscalationRequired {
		t.Fatalf("expected escalation_required=true on failing gate, got JSON: %s", string(raw))
	}
	iso := payload.Isolated[0]
	if iso["base_sha"] != baseSHA {
		t.Fatalf("expected isolated base_sha=%s, got %v", baseSHA, iso["base_sha"])
	}
	if iso["worktree"] == nil || !strings.Contains(iso["worktree"].(string), "fleet-fail-check") {
		t.Fatalf("expected isolated worktree path, got %v", iso["worktree"])
	}
	if iso["check_cmd"] != checkCmd {
		t.Fatalf("expected isolated check_cmd=%q, got %v", checkCmd, iso["check_cmd"])
	}
	if code, ok := iso["exit_code"].(float64); !ok || int(code) != 42 {
		t.Fatalf("expected isolated exit_code=42, got %v", iso["exit_code"])
	}
	if st, ok := iso["stdout_tail"].(string); !ok || !strings.Contains(st, "check-stdout-line") {
		t.Fatalf("expected stdout_tail containing check-stdout-line, got %v", iso["stdout_tail"])
	}
	if se, ok := iso["stderr_tail"].(string); !ok || !strings.Contains(se, "check-stderr-line") {
		t.Fatalf("expected stderr_tail containing check-stderr-line, got %v", iso["stderr_tail"])
	}
	esc, ok := iso["escalation"].(map[string]any)
	if !ok || esc["action"] != "escalate_to_llm" || esc["reason"] != "check_failed" {
		t.Fatalf("expected escalation hint with action=escalate_to_llm reason=check_failed, got %v", iso["escalation"])
	}
	if sp, ok := esc["suggested_prompt"].(string); !ok || !strings.Contains(sp, "fleet/fail-check") {
		t.Fatalf("expected suggested_prompt naming branch, got %v", esc["suggested_prompt"])
	}
}

func TestRun_MergeConflictIsolatedWithConflictFilesAndEscalation(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	// Advance main on shared.txt line1, then conflict from a worker worktree branched at base.
	origBase := gitMust(t, repo, "rev-parse", "main")
	wt := filepath.Join(t.TempDir(), "fleet-conflict")
	gitMust(t, repo, "worktree", "add", "-b", "fleet/conflict", wt, origBase)
	if err := os.WriteFile(filepath.Join(wt, "shared.txt"), []byte("worker-line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("main-line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitMust(t, repo, "add", "shared.txt")
	gitMust(t, repo, "commit", "-m", "main edits shared.txt")
	mainSHA := gitMust(t, repo, "rev-parse", "main")

	if _, err := CommitAndEnqueue(ctx, stateDir, wt, "main", "feat: conflicting edit", CommitOptions{SkipLeakGuard: true}); err != nil {
		t.Fatalf("CommitAndEnqueue error: %v", err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "true",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if got := gitMust(t, repo, "rev-parse", "main"); got != mainSHA {
		t.Fatalf("main must remain untouched on merge conflict: got %s want %s", got, mainSHA)
	}
	if len(res.Merged) != 0 || len(res.Isolated) != 1 {
		t.Fatalf("expected 0 merged and 1 isolated, got %+v", res)
	}

	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		EscalationRequired bool             `json:"escalation_required"`
		Isolated           []map[string]any `json:"isolated"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.EscalationRequired {
		t.Fatalf("expected escalation_required=true on merge conflict, got JSON: %s", string(raw))
	}
	iso := payload.Isolated[0]
	if iso["base_sha"] != mainSHA {
		t.Fatalf("expected isolated base_sha=%s, got %v", mainSHA, iso["base_sha"])
	}
	if iso["worktree"] == nil || !strings.Contains(iso["worktree"].(string), "fleet-conflict") {
		t.Fatalf("expected isolated worktree path, got %v", iso["worktree"])
	}
	cf, ok := iso["conflict_files"].([]any)
	if !ok || len(cf) != 1 || cf[0] != "shared.txt" {
		t.Fatalf("expected conflict_files=[shared.txt], got %v (json=%s)", iso["conflict_files"], string(raw))
	}
	esc, ok := iso["escalation"].(map[string]any)
	if !ok || esc["action"] != "escalate_to_llm" || esc["reason"] != "merge_conflict" {
		t.Fatalf("expected escalation hint with action=escalate_to_llm reason=merge_conflict, got %v", iso["escalation"])
	}
	if sp, ok := esc["suggested_prompt"].(string); !ok || !strings.Contains(sp, "shared.txt") {
		t.Fatalf("expected suggested_prompt naming conflicting file, got %v", esc["suggested_prompt"])
	}
}

func TestEnqueue_TipSHA(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "feat-tip", "tip.txt", "tip\n")
	wantSHA := gitMust(t, repo, "rev-parse", "feat-tip")

	item, err := Enqueue(ctx, repo, stateDir, "feat-tip", "main")
	if err != nil {
		t.Fatalf("Enqueue error: %v", err)
	}
	if item.TipSHA != wantSHA {
		t.Fatalf("item.TipSHA=%q, want %q", item.TipSHA, wantSHA)
	}

	items, err := List(stateDir, repo)
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 queued item, got %d", len(items))
	}
	if items[0].TipSHA != wantSHA {
		t.Fatalf("persisted items[0].TipSHA=%q, want %q", items[0].TipSHA, wantSHA)
	}
}

func TestRun_TransitionsCleanItemsToMerging(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "feat-merging", "merging.txt", "ok\n")
	if _, err := Enqueue(ctx, repo, stateDir, "feat-merging", "main"); err != nil {
		t.Fatal(err)
	}

	jsonPath, _, err := queuePaths(ctx, stateDir, repo)
	if err != nil {
		t.Fatal(err)
	}
	snapshotPath := filepath.Join(t.TempDir(), "queue-during-gate.json")
	checkCmd := `cp "` + jsonPath + `" "` + snapshotPath + `"`

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: checkCmd,
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if len(res.Merged) != 1 || res.Merged[0] != "feat-merging" {
		t.Fatalf("unexpected RunResult: %+v", res)
	}

	data, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var during []Item
	if err := json.Unmarshal(data, &during); err != nil {
		t.Fatalf("parse snapshot: %v", err)
	}
	if len(during) != 1 || during[0].Status != StatusMerging {
		t.Fatalf("expected item status %q during gate, got %+v", StatusMerging, during)
	}

	after, err := List(stateDir, repo)
	if err != nil || len(after) != 0 {
		t.Fatalf("expected empty queue after merge, got %+v err=%v", after, err)
	}
}

func TestIsAncestor(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	ctx := context.Background()

	makeBranch(t, repo, "fleet/unmerged", "unmerged.txt", "u\n")
	if !IsAncestor(ctx, repo, "main", "main") {
		t.Fatalf("expected main to be ancestor of main")
	}
	if IsAncestor(ctx, repo, "fleet/unmerged", "main") {
		t.Fatalf("expected fleet/unmerged NOT to be ancestor of main")
	}
	if IsAncestor(ctx, repo, "fleet/does-not-exist", "main") {
		t.Fatalf("expected missing branch NOT to be ancestor of main")
	}

	gitMust(t, repo, "merge", "--no-edit", "fleet/unmerged")
	if !IsAncestor(ctx, repo, "fleet/unmerged", "main") {
		t.Fatalf("expected merged fleet/unmerged to be ancestor of main")
	}
}

func TestPruneMerged_RemovesStalePreservesUnmerged(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	// fleet/x is merged into main (ancestor of main).
	makeBranch(t, repo, "fleet/x", "x.txt", "x\n")
	xSHA := gitMust(t, repo, "rev-parse", "fleet/x")
	gitMust(t, repo, "merge", "--no-edit", "fleet/x")

	// fleet/x-dup is NOT an ancestor of main, but has a newer merged entry in queue.
	makeBranch(t, repo, "fleet/x-dup", "xdup.txt", "xdup\n")
	xDupSHA := gitMust(t, repo, "rev-parse", "fleet/x-dup")

	// fleet/y and fleet/z are genuinely unmerged.
	makeBranch(t, repo, "fleet/y", "y.txt", "y\n")
	ySHA := gitMust(t, repo, "rev-parse", "fleet/y")
	makeBranch(t, repo, "fleet/z", "z.txt", "z\n")
	zSHA := gitMust(t, repo, "rev-parse", "fleet/z")

	jsonPath, _, err := queuePaths(ctx, stateDir, repo)
	if err != nil {
		t.Fatal(err)
	}
	seed := []Item{
		{ID: "mq-x-conflicted", Branch: "fleet/x", Base: "main", TipSHA: xSHA, AddedAt: "2026-12-30T10:00:00Z", Status: StatusConflicted},
		{ID: "mq-x-failed", Branch: "fleet/x", Base: "main", TipSHA: xSHA, AddedAt: "2026-12-30T10:01:00Z", Status: StatusFailed},
		{ID: "mq-x-queued", Branch: "fleet/x", Base: "main", TipSHA: xSHA, AddedAt: "2026-12-30T10:02:00Z", Status: StatusQueued},
		{ID: "mq-xdup-stale", Branch: "fleet/x-dup", Base: "main", TipSHA: xDupSHA, AddedAt: "2026-12-30T10:03:00Z", Status: StatusConflicted},
		{ID: "mq-xdup-merged", Branch: "fleet/x-dup", Base: "main", TipSHA: xDupSHA, AddedAt: "2026-12-30T10:04:00Z", Status: StatusMerged},
		{ID: "mq-y-real", Branch: "fleet/y", Base: "main", TipSHA: ySHA, AddedAt: "2026-12-30T10:05:00Z", Status: StatusConflicted},
		{ID: "mq-z-real", Branch: "fleet/z", Base: "main", TipSHA: zSHA, AddedAt: "2026-12-30T10:06:00Z", Status: StatusFailed},
	}
	if err := writeItems(jsonPath, seed); err != nil {
		t.Fatal(err)
	}

	pruned, err := PruneMerged(ctx, stateDir, repo, "main")
	if err != nil {
		t.Fatalf("PruneMerged error: %v", err)
	}
	if pruned != 4 {
		t.Fatalf("expected 4 pruned items, got %d", pruned)
	}

	remaining, err := List(stateDir, repo)
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	gotIDs := make([]string, 0, len(remaining))
	for _, it := range remaining {
		gotIDs = append(gotIDs, it.ID)
	}
	want := []string{"mq-xdup-merged", "mq-y-real", "mq-z-real"}
	if strings.Join(gotIDs, ",") != strings.Join(want, ",") {
		t.Fatalf("remaining IDs=%v, want %v", gotIDs, want)
	}
}

func TestRun_PrunesStaleConflictedBeforeMerge(t *testing.T) {
	t.Parallel()
	repo := initTestRepo(t)
	stateDir := t.TempDir()
	ctx := context.Background()

	makeBranch(t, repo, "fleet/stale", "stale.txt", "stale\n")
	staleSHA := gitMust(t, repo, "rev-parse", "fleet/stale")
	gitMust(t, repo, "merge", "--no-edit", "fleet/stale")

	makeBranch(t, repo, "fleet/real-conflict", "rc.txt", "rc\n")
	rcSHA := gitMust(t, repo, "rev-parse", "fleet/real-conflict")

	makeBranch(t, repo, "fleet/good", "good.txt", "good\n")

	jsonPath, _, err := queuePaths(ctx, stateDir, repo)
	if err != nil {
		t.Fatal(err)
	}
	seed := []Item{
		{ID: "mq-stale", Branch: "fleet/stale", Base: "main", TipSHA: staleSHA, AddedAt: "2026-12-30T10:00:00Z", Status: StatusConflicted},
		{ID: "mq-rc", Branch: "fleet/real-conflict", Base: "main", TipSHA: rcSHA, AddedAt: "2026-12-30T10:01:00Z", Status: StatusConflicted},
	}
	if err := writeItems(jsonPath, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, repo, stateDir, "fleet/good", "main"); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, RunOptions{
		RepoDir:  repo,
		StateDir: stateDir,
		Base:     "main",
		CheckCmd: "test -f good.txt",
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if len(res.Merged) != 1 || res.Merged[0] != "fleet/good" {
		t.Fatalf("expected fleet/good merged, got %+v", res)
	}

	remaining, err := List(stateDir, repo)
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID != "mq-rc" {
		t.Fatalf("expected only mq-rc remaining after Run prune, got %+v", remaining)
	}
}
