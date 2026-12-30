package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/merge"
)

func mustGetCard(t *testing.T, b *board.Board, id string) board.Card {
	t.Helper()
	cards, err := b.List(board.Filter{})
	if err != nil {
		t.Fatalf("board list: %v", err)
	}
	for _, c := range cards {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("board card %s not found", id)
	return board.Card{}
}

func TestParseMergeEnqueueArgs_Card(t *testing.T) {
	opts, err := parseMergeEnqueueArgs([]string{"--card", "b-0042", "--base", "main", "/tmp/wt"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opts.cardID != "b-0042" {
		t.Fatalf("expected cardID=b-0042, got %q", opts.cardID)
	}

	optsEq, err := parseMergeEnqueueArgs([]string{"--card=b-0099", "--commit", "/tmp/wt"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if optsEq.cardID != "b-0099" || !optsEq.commit {
		t.Fatalf("unexpected optsEq: %+v", optsEq)
	}
}

func TestMergeEnqueueAndRun_CardMovesToDoneAndPrunesWorktree(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)

	b, err := board.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	card, err := b.Add(board.Card{Title: "Link merge queue", Swimlane: "board-planning", Impact: 3, Column: board.ColumnInProgress})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(wt, "linked.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "linked.txt")
	runGitCmd(t, wt, "commit", "-m", "feat: linked change")

	deps, stdout, stderr := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeEnqueue(context.Background(), []string{"--card", card.ID, "--base", "main", "--json", wt}, deps)
	if rc != 0 {
		t.Fatalf("enqueue rc=%d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}
	var item merge.Item
	if err := json.Unmarshal(stdout.Bytes(), &item); err != nil {
		t.Fatalf("unmarshal item: %v (raw=%q)", err, stdout.String())
	}
	if item.CardID != card.ID {
		t.Fatalf("expected item.CardID=%q, got %q", card.ID, item.CardID)
	}

	stdout.Reset()
	stderr.Reset()
	rc = cmdMergeRun(context.Background(), []string{"--base", "main", "--prune-worktree", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("merge run rc=%d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}

	// Board card must move to done.
	gotCard := mustGetCard(t, b, card.ID)
	if gotCard.Column != board.ColumnDone {
		t.Fatalf("expected card %s in %q, got %q", card.ID, board.ColumnDone, gotCard.Column)
	}

	// Merged worktree must be pruned.
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("expected merged worktree %s to be removed, stat err=%v", wt, err)
	}
}

func TestMergeEnqueueCommit_CardAndConflictMovesToBlockedAndPreservesWorktree(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)

	b, err := board.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	card, err := b.Add(board.Card{Title: "Conflicting work", Swimlane: "board-planning", Impact: 3, Column: board.ColumnInProgress})
	if err != nil {
		t.Fatal(err)
	}

	// Conflicting edit on main.
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("main-v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repo, "add", "README.md")
	runGitCmd(t, repo, "commit", "-m", "main edit")

	// Uncommitted conflicting edit on branch worktree (enqueue --commit).
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("branch-v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps, stdout, stderr := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeEnqueue(context.Background(), []string{
		"--commit", "--message", "feat: conflict", "--card", card.ID, "--base", "main", "--json", wt,
	}, deps)
	if rc != 0 {
		t.Fatalf("enqueue --commit rc=%d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}
	var ce merge.CommitAndEnqueueResult
	if err := json.Unmarshal(stdout.Bytes(), &ce); err != nil {
		t.Fatalf("unmarshal commit+enqueue: %v (raw=%q)", err, stdout.String())
	}
	if ce.Item.CardID != card.ID {
		t.Fatalf("expected ce.Item.CardID=%q, got %q", card.ID, ce.Item.CardID)
	}

	stdout.Reset()
	stderr.Reset()
	rc = cmdMergeRun(context.Background(), []string{
		"--base", "main",
		"--notify", "orch-card",
		"--space", "card-test",
		"--prune-worktree",
		"--json",
	}, deps)
	if rc != 3 {
		t.Fatalf("expected rc=3 on conflict, got %d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}

	// Board card must move to blocked.
	gotCard := mustGetCard(t, b, card.ID)
	if gotCard.Column != board.ColumnBlocked {
		t.Fatalf("expected card %s in %q, got %q", card.ID, board.ColumnBlocked, gotCard.Column)
	}

	// Escalation mail must include card_id.
	msgs, err := mail.Inbox(stateDir, "orch-card", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 escalation mail, got %d", len(msgs))
	}
	if !strings.Contains(msgs[0].Body, "card_id="+card.ID) {
		t.Fatalf("expected escalation mail body to contain card_id=%s, got:\n%s", card.ID, msgs[0].Body)
	}

	// Conflicted worktree must be preserved even with --prune-worktree.
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("expected conflicted worktree %s to be preserved, stat err=%v", wt, err)
	}
}

func TestMergeRun_CardAbsentBoardIsHarmless(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)

	if err := os.WriteFile(filepath.Join(wt, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "ok.txt")
	runGitCmd(t, wt, "commit", "-m", "feat: ok")

	deps, stdout, stderr := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeEnqueue(context.Background(), []string{"--card", "b-9999", "--base", "main", "--json", wt}, deps)
	if rc != 0 {
		t.Fatalf("enqueue rc=%d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	rc = cmdMergeRun(context.Background(), []string{"--base", "main", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("expected rc=0 even with absent board, got %d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "board") {
		t.Errorf("expected warning mentioning board on stderr, got %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(stateDir, board.LogFilename)); !os.IsNotExist(err) {
		t.Errorf("expected absent board.jsonl not to be created, err=%v", err)
	}
}

func TestMergeRun_PruneWorktreeSkipsMainCheckout(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)
	_ = stateDir

	if err := os.WriteFile(filepath.Join(wt, "m.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "m.txt")
	runGitCmd(t, wt, "commit", "-m", "feat: m")

	// Pretend a merged item points at repo (main checkout).
	var stderr strings.Builder
	pruneMergedWorktrees(context.Background(), repo, []merge.Item{
		{ID: "mq-main", Branch: "fleet/main-test", Worktree: repo},
		{ID: "mq-empty", Branch: "fleet/empty-wt", Worktree: ""},
		{ID: "mq-absent", Branch: "fleet/absent-wt", Worktree: filepath.Join(t.TempDir(), "does-not-exist")},
	}, &stderr)

	if _, err := os.Stat(repo); err != nil {
		t.Fatalf("main checkout must not be removed: %v", err)
	}
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git worktree list failed: %v", err)
	}
	if !strings.Contains(string(out), repo) {
		t.Fatalf("main checkout missing from worktree list:\n%s", string(out))
	}
}
