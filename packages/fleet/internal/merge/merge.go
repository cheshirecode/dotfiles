// Package merge implements the optimistic speculative batch merge queue (ADR-0012).
package merge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Queue item statuses.
const (
	StatusQueued     = "queued"
	StatusMerging    = "merging"
	StatusMerged     = "merged"
	StatusConflicted = "conflicted"
	StatusFailed     = "failed"
)

// DefaultBase is the default target branch for enqueue and run.
const DefaultBase = "main"

// ErrNotFound is returned when Drop targets an unknown queue item ID.
var ErrNotFound = errors.New("merge queue item not found")

// ErrDirtyBase is returned when the checked-out target branch has uncommitted changes.
var ErrDirtyBase = errors.New("checked-out base branch has uncommitted changes")
var ErrNoCheckCmd = errors.New("merge: non-dry-run batch with empty CheckCmd would merge ungated; pass --check \"...\"")

// Item represents one queued branch or worktree entry.
type Item struct {
	ID       string   `json:"id"`
	Branch   string   `json:"branch"`
	Worktree string   `json:"worktree,omitempty"`
	Base     string   `json:"base"`
	TipSHA   string   `json:"tip_sha,omitempty"`
	CardID   string   `json:"card_id,omitempty"`
	Files    []string `json:"files,omitempty"`
	AddedAt  string   `json:"added_at"`
	Status   string   `json:"status"`
	Detail   string   `json:"detail,omitempty"`
}

// EscalationHint advises how to resolve an isolated conflict or failing gate
// via an LLM lane. It is emitted ONLY when Run isolates an item; clean
// zero-LLM merges never emit an escalation hint.
type EscalationHint struct {
	Action          string   `json:"action"`
	Reason          string   `json:"reason"`
	Branch          string   `json:"branch"`
	BaseSHA         string   `json:"base_sha,omitempty"`
	Worktree        string   `json:"worktree,omitempty"`
	ConflictFiles   []string `json:"conflict_files,omitempty"`
	CheckCmd        string   `json:"check_cmd,omitempty"`
	ExitCode        *int     `json:"exit_code,omitempty"`
	OutputTail      string   `json:"output_tail,omitempty"`
	SuggestedPrompt string   `json:"suggested_prompt"`
}

// IsolatedItem reports a branch isolated as conflicted or failed during Run.
type IsolatedItem struct {
	ID            string          `json:"id"`
	Branch        string          `json:"branch"`
	CardID        string          `json:"card_id,omitempty"`
	BaseSHA       string          `json:"base_sha,omitempty"`
	Worktree      string          `json:"worktree,omitempty"`
	Status        string          `json:"status"`
	CheckCmd      string          `json:"check_cmd,omitempty"`
	ExitCode      *int            `json:"exit_code,omitempty"`
	StdoutTail    string          `json:"stdout_tail,omitempty"`
	StderrTail    string          `json:"stderr_tail,omitempty"`
	ConflictFiles []string        `json:"conflict_files,omitempty"`
	Detail        string          `json:"detail,omitempty"`
	Escalation    *EscalationHint `json:"escalation,omitempty"`
}

// RunOptions configures one batch merge queue execution.
type RunOptions struct {
	RepoDir  string
	StateDir string
	Base     string
	CheckCmd string
	DryRun   bool
}

// RunResult summarizes the outcome of one batch merge queue execution.
type RunResult struct {
	Base               string         `json:"base"`
	DryRun             bool           `json:"dry_run,omitempty"`
	Merged             []string       `json:"merged"`
	MergedItems        []Item         `json:"merged_items,omitempty"`
	Isolated           []IsolatedItem `json:"isolated"`
	GateRuns           int            `json:"gate_runs"`
	NewHead            string         `json:"new_head,omitempty"`
	Disjoint           bool           `json:"disjoint"`
	EscalationRequired bool           `json:"escalation_required,omitempty"`
}

func runGit(ctx context.Context, dir string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.String(), stderr.String(), exitErr.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), -1, fmt.Errorf("exec git %s: %w", strings.Join(args, " "), err)
}

func runShell(ctx context.Context, dir, script string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.String(), stderr.String(), exitErr.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), -1, fmt.Errorf("exec sh -c: %w", err)
}

const (
	diagTailMaxLines = 40
	diagTailMaxBytes = 2048
)

func tailOutput(s string, maxLines, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	out := strings.Join(lines, "\n")
	if maxBytes > 0 && len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return strings.TrimSpace(out)
}

func parseConflictFiles(output string) []string {
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		// git merge-tree --write-tree stage lines: "<mode> <oid> <stage>\t<path>"
		if idx := strings.IndexByte(line, '\t'); idx > 0 {
			fields := strings.Fields(line[:idx])
			if len(fields) == 3 && (fields[2] == "1" || fields[2] == "2" || fields[2] == "3") {
				path := strings.TrimSpace(line[idx+1:])
				if path != "" {
					seen[path] = true
				}
			}
			continue
		}
		// git merge / merge-tree conflict messages: "CONFLICT (...): ... in <path>"
		if strings.HasPrefix(line, "CONFLICT (") {
			if inIdx := strings.LastIndex(line, " in "); inIdx >= 0 {
				path := strings.TrimSpace(line[inIdx+4:])
				if path != "" {
					seen[path] = true
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	files := make([]string, 0, len(seen))
	for f := range seen {
		files = append(files, f)
	}
	sort.Strings(files)
	return files
}

func buildIsolatedItem(
	it Item,
	baseSHA, status, checkCmd string,
	exitCode *int,
	stdout, stderr string,
	conflictFiles []string,
	detail string,
) IsolatedItem {
	stdoutTail := tailOutput(stdout, diagTailMaxLines, diagTailMaxBytes)
	stderrTail := tailOutput(stderr, diagTailMaxLines, diagTailMaxBytes)
	if len(conflictFiles) == 0 && status == StatusConflicted {
		conflictFiles = parseConflictFiles(detail)
	}

	reason := "check_failed"
	outputTail := stderrTail
	if outputTail == "" {
		outputTail = stdoutTail
	}
	if outputTail == "" {
		outputTail = tailOutput(detail, diagTailMaxLines, diagTailMaxBytes)
	}

	var prompt string
	if status == StatusConflicted {
		reason = "merge_conflict"
		filesDesc := strings.Join(conflictFiles, ", ")
		if filesDesc == "" {
			filesDesc = "conflicting files listed in detail"
		}
		prompt = fmt.Sprintf(
			"Resolve merge conflict on branch %s (base %s, worktree %s) affecting: %s. Rebase or merge onto base, verify checks pass, and re-enqueue.",
			it.Branch, baseSHA, it.Worktree, filesDesc,
		)
	} else {
		codeStr := "unknown"
		if exitCode != nil {
			codeStr = fmt.Sprintf("%d", *exitCode)
		}
		prompt = fmt.Sprintf(
			"Fix failing merge gate on branch %s (base %s, worktree %s): `%s` exited %s. Inspect stdout/stderr tail, fix on branch, and re-enqueue.",
			it.Branch, baseSHA, it.Worktree, checkCmd, codeStr,
		)
	}

	return IsolatedItem{
		ID:            it.ID,
		Branch:        it.Branch,
		CardID:        it.CardID,
		BaseSHA:       baseSHA,
		Worktree:      it.Worktree,
		Status:        status,
		CheckCmd:      checkCmd,
		ExitCode:      exitCode,
		StdoutTail:    stdoutTail,
		StderrTail:    stderrTail,
		ConflictFiles: conflictFiles,
		Detail:        detail,
		Escalation: &EscalationHint{
			Action:          "escalate_to_llm",
			Reason:          reason,
			Branch:          it.Branch,
			BaseSHA:         baseSHA,
			Worktree:        it.Worktree,
			ConflictFiles:   conflictFiles,
			CheckCmd:        checkCmd,
			ExitCode:        exitCode,
			OutputTail:      outputTail,
			SuggestedPrompt: prompt,
		},
	}
}

func repoKey(ctx context.Context, repoDir string) (string, error) {
	if strings.TrimSpace(repoDir) == "" {
		return "", errors.New("merge: empty repo dir")
	}
	out, stderr, code, err := runGit(ctx, repoDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	commonDir := strings.TrimSpace(out)
	if code != 0 || commonDir == "" {
		return "", fmt.Errorf("merge: resolve git common dir for %s: %s", repoDir, strings.TrimSpace(stderr))
	}
	if resolved, err := filepath.EvalSymlinks(commonDir); err == nil {
		commonDir = resolved
	} else {
		commonDir = filepath.Clean(commonDir)
	}
	sum := sha256.Sum256([]byte(commonDir))
	return hex.EncodeToString(sum[:8]), nil
}

func queuePaths(ctx context.Context, stateDir, repoDir string) (jsonPath, lockPath string, err error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", "", errors.New("merge: empty state dir")
	}
	key, err := repoKey(ctx, repoDir)
	if err != nil {
		return "", "", err
	}
	dir := filepath.Join(stateDir, "merge-queue")
	return filepath.Join(dir, key+".json"), filepath.Join(dir, key+".lock"), nil
}

func withQueueLock(lockPath string, fn func() error) error {
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("merge: create queue dir %s: %w", dir, err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("merge: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("merge: flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func readItems(jsonPath string) ([]Item, error) {
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Item{}, nil
		}
		return nil, fmt.Errorf("merge: read queue %s: %w", jsonPath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return []Item{}, nil
	}
	var items []Item
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("merge: parse queue %s: %w", jsonPath, err)
	}
	if items == nil {
		return []Item{}, nil
	}
	return items, nil
}

func writeItems(jsonPath string, items []Item) error {
	dir := filepath.Dir(jsonPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("merge: create queue dir %s: %w", dir, err)
	}
	if items == nil {
		items = []Item{}
	}
	payload, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return fmt.Errorf("merge: marshal queue: %w", err)
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(dir, "queue.*.tmp")
	if err != nil {
		return fmt.Errorf("merge: create temp queue: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("merge: write temp queue: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("merge: sync temp queue: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("merge: close temp queue: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("merge: chmod temp queue: %w", err)
	}
	if err := os.Rename(tmpPath, jsonPath); err != nil {
		return fmt.Errorf("merge: rename queue %s: %w", jsonPath, err)
	}
	cleanup = false
	return nil
}

func changedFiles(ctx context.Context, repoDir, baseRef, branchRef string) ([]string, error) {
	out, stderr, code, err := runGit(ctx, repoDir, "diff", "--name-only", baseRef+"..."+branchRef)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("merge: git diff --name-only %s...%s: %s", baseRef, branchRef, strings.TrimSpace(stderr))
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	files := make([]string, 0, len(lines))
	for _, line := range lines {
		if f := strings.TrimSpace(line); f != "" {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	return files, nil
}

// Enqueue resolves target (a worktree directory or branch name), records its
// changed files against base, and appends it to the repo's queue under flock.
func Enqueue(ctx context.Context, repoDir, stateDir, target, base string) (Item, error) {
	return EnqueueWithCard(ctx, repoDir, stateDir, target, base, "")
}

// EnqueueWithCard is like Enqueue and optionally links the queue item to a
// board card ID (empty string leaves CardID unset).
func EnqueueWithCard(ctx context.Context, repoDir, stateDir, target, base, cardID string) (Item, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Item{}, errors.New("merge: empty enqueue target")
	}
	if strings.TrimSpace(base) == "" {
		base = DefaultBase
	}
	if _, stderr, code, err := runGit(ctx, repoDir, "rev-parse", "--verify", base+"^{commit}"); err != nil {
		return Item{}, err
	} else if code != 0 {
		return Item{}, fmt.Errorf("merge: base ref %q not found: %s", base, strings.TrimSpace(stderr))
	}

	branch := target
	wtPath := ""
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		wtPath = filepath.Clean(target)
		if resolved, err := filepath.EvalSymlinks(wtPath); err == nil {
			wtPath = resolved
		}
		out, stderr, code, err := runGit(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			return Item{}, err
		}
		if code != 0 {
			return Item{}, fmt.Errorf("merge: resolve worktree %s branch: %s", wtPath, strings.TrimSpace(stderr))
		}
		b := strings.TrimSpace(out)
		if b == "HEAD" || b == "" {
			shaOut, shaErr, shaCode, err := runGit(ctx, wtPath, "rev-parse", "HEAD")
			if err != nil {
				return Item{}, err
			}
			if shaCode != 0 {
				return Item{}, fmt.Errorf("merge: resolve worktree %s HEAD: %s", wtPath, strings.TrimSpace(shaErr))
			}
			b = strings.TrimSpace(shaOut)
		}
		branch = b
	}

	tipOut, stderr, code, err := runGit(ctx, repoDir, "rev-parse", "--verify", branch+"^{commit}")
	if err != nil {
		return Item{}, err
	} else if code != 0 {
		return Item{}, fmt.Errorf("merge: branch/ref %q not found: %s", branch, strings.TrimSpace(stderr))
	}
	tipSHA := strings.TrimSpace(tipOut)

	files, err := changedFiles(ctx, repoDir, base, branch)
	if err != nil {
		return Item{}, err
	}

	jsonPath, lockPath, err := queuePaths(ctx, stateDir, repoDir)
	if err != nil {
		return Item{}, err
	}

	var item Item
	err = withQueueLock(lockPath, func() error {
		items, err := readItems(jsonPath)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		item = Item{
			ID:       fmt.Sprintf("mq-%x", now.UnixNano()),
			Branch:   branch,
			Worktree: wtPath,
			Base:     base,
			TipSHA:   tipSHA,
			CardID:   strings.TrimSpace(cardID),
			Files:    files,
			AddedAt:  now.Format(time.RFC3339),
			Status:   StatusQueued,
		}
		items = append(items, item)
		return writeItems(jsonPath, items)
	})
	if err != nil {
		return Item{}, err
	}
	return item, nil
}

// List returns all items in the repo's merge queue.
func List(stateDir, repoDir string) ([]Item, error) {
	jsonPath, lockPath, err := queuePaths(context.Background(), stateDir, repoDir)
	if err != nil {
		return nil, err
	}
	var items []Item
	err = withQueueLock(lockPath, func() error {
		var rerr error
		items, rerr = readItems(jsonPath)
		return rerr
	})
	return items, err
}

// ErrNoRepo reports that repoDir did not resolve to a git repository, so no
// merge queue can exist for it (diagnostics classify this as "absent", never
// as broken).
var ErrNoRepo = errors.New("merge: repo not resolvable")

// Inspect reads the repo's merge queue read-only for diagnostics: it resolves
// the queue file, reports whether it exists, and returns its items without
// taking the queue lock and without creating, pruning, or mutating anything
// (unlike List, whose lock file would create queue state as a side effect).
// A repoDir that does not resolve to a git repository is reported via
// ErrNoRepo; a queue file that exists but cannot be read or parsed surfaces
// as a plain error with exists=true (the diagnostic "broken" state).
func Inspect(stateDir, repoDir string) (items []Item, exists bool, err error) {
	jsonPath, _, err := queuePaths(context.Background(), stateDir, repoDir)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrNoRepo, err)
	}
	items, err = readItems(jsonPath)
	if err != nil {
		return nil, true, err
	}
	if _, statErr := os.Stat(jsonPath); errors.Is(statErr, fs.ErrNotExist) {
		return nil, false, nil
	}
	return items, true, nil
}

// Drop removes an item by ID from the repo's merge queue without modifying git refs.
func Drop(stateDir, repoDir, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("merge: empty queue item id")
	}
	jsonPath, lockPath, err := queuePaths(context.Background(), stateDir, repoDir)
	if err != nil {
		return err
	}
	return withQueueLock(lockPath, func() error {
		items, err := readItems(jsonPath)
		if err != nil {
			return err
		}
		kept := make([]Item, 0, len(items))
		found := false
		for _, it := range items {
			if it.ID == id {
				found = true
				continue
			}
			kept = append(kept, it)
		}
		if !found {
			return fmt.Errorf("merge: %w: %s", ErrNotFound, id)
		}
		return writeItems(jsonPath, kept)
	})
}

func arePairwiseDisjoint(fileSets [][]string) bool {
	seen := map[string]int{}
	for idx, files := range fileSets {
		for _, f := range files {
			if prev, exists := seen[f]; exists && prev != idx {
				return false
			}
			seen[f] = idx
		}
	}
	return true
}

func findCheckedOutWorktree(ctx context.Context, repoDir, branch string) (string, bool, error) {
	out, stderr, code, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, err
	}
	if code != 0 {
		return "", false, fmt.Errorf("merge: git worktree list --porcelain: %s", strings.TrimSpace(stderr))
	}
	wantRef := "refs/heads/" + branch
	curPath := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			curPath = ""
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			curPath = strings.TrimPrefix(line, "worktree ")
		} else if line == "branch "+wantRef && curPath != "" {
			return curPath, true, nil
		}
	}
	return "", false, nil
}

func isWorktreeClean(ctx context.Context, repoDir string) (bool, error) {
	out, stderr, code, err := runGit(ctx, repoDir, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	if code != 0 {
		return false, fmt.Errorf("merge: git status --porcelain: %s", strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(out) == "", nil
}

// IsAncestor reports whether branch (or commit SHA) is an ancestor of base.
func IsAncestor(ctx context.Context, repoRoot, branch, base string) bool {
	branch = strings.TrimSpace(branch)
	base = strings.TrimSpace(base)
	if branch == "" || base == "" {
		return false
	}
	_, _, code, err := runGit(ctx, repoRoot, "merge-base", "--is-ancestor", branch, base)
	return err == nil && code == 0
}

func isPrunableStatus(status string) bool {
	return status == StatusConflicted || status == StatusFailed || status == StatusQueued
}

func parseItemTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func hasNewerMergedEntry(items []Item, idx int) bool {
	target := items[idx]
	targetTime, targetHasTime := parseItemTime(target.AddedAt)
	for j, other := range items {
		if j == idx || other.Status != StatusMerged || other.Branch != target.Branch {
			continue
		}
		otherTime, otherHasTime := parseItemTime(other.AddedAt)
		if targetHasTime && otherHasTime {
			if otherTime.After(targetTime) {
				return true
			}
			if otherTime.Equal(targetTime) && j > idx {
				return true
			}
			continue
		}
		if j > idx {
			return true
		}
	}
	return false
}

func pruneMergedLocked(ctx context.Context, jsonPath, repoRoot, base string) (int, error) {
	items, err := readItems(jsonPath)
	if err != nil {
		return 0, err
	}
	if len(items) == 0 {
		return 0, nil
	}
	if strings.TrimSpace(base) == "" {
		base = DefaultBase
	}
	kept := make([]Item, 0, len(items))
	pruned := 0
	for i, it := range items {
		if isPrunableStatus(it.Status) {
			alreadyMerged := hasNewerMergedEntry(items, i)
			if !alreadyMerged && repoRoot != "" {
				alreadyMerged = IsAncestor(ctx, repoRoot, it.Branch, base) ||
					(strings.TrimSpace(it.TipSHA) != "" && IsAncestor(ctx, repoRoot, it.TipSHA, base))
			}
			if alreadyMerged {
				pruned++
				continue
			}
		}
		kept = append(kept, it)
	}
	if pruned > 0 {
		if err := writeItems(jsonPath, kept); err != nil {
			return 0, err
		}
	}
	return pruned, nil
}

// PruneMerged removes conflicted, failed, and queued items whose branch is
// already an ancestor of base or has a newer merged entry for the same branch
// in the queue. It returns the number of removed items.
func PruneMerged(ctx context.Context, queueDir, repoRoot, base string) (int, error) {
	if strings.TrimSpace(base) == "" {
		base = DefaultBase
	}
	jsonPath, lockPath, err := queuePaths(ctx, queueDir, repoRoot)
	if err != nil {
		return 0, err
	}
	var pruned int
	err = withQueueLock(lockPath, func() error {
		var perr error
		pruned, perr = pruneMergedLocked(ctx, jsonPath, repoRoot, base)
		return perr
	})
	return pruned, err
}

// Run executes Stages 1-5 of the optimistic speculative batch merge pipeline under flock.
func Run(ctx context.Context, opts RunOptions) (RunResult, error) {
	base := strings.TrimSpace(opts.Base)
	if base == "" {
		base = DefaultBase
	}
	res := RunResult{
		Base:     base,
		DryRun:   opts.DryRun,
		Merged:   []string{},
		Isolated: []IsolatedItem{},
		Disjoint: true,
	}

	jsonPath, lockPath, err := queuePaths(ctx, opts.StateDir, opts.RepoDir)
	if err != nil {
		return res, err
	}

	err = withQueueLock(lockPath, func() error {
		if !opts.DryRun {
			if _, err := pruneMergedLocked(ctx, jsonPath, opts.RepoDir, base); err != nil {
				return err
			}
		}
		items, err := readItems(jsonPath)
		if err != nil {
			return err
		}

		queued := make([]Item, 0, len(items))
		for _, it := range items {
			if it.Status == StatusQueued {
				queued = append(queued, it)
			}
		}
		if len(queued) == 0 {
			return nil
		}
		if !opts.DryRun && strings.TrimSpace(opts.CheckCmd) == "" {
			return ErrNoCheckCmd
		}

		baseOut, baseErr, baseCode, err := runGit(ctx, opts.RepoDir, "rev-parse", "--verify", base+"^{commit}")
		if err != nil {
			return err
		}
		if baseCode != 0 {
			return fmt.Errorf("merge: base ref %q not found: %s", base, strings.TrimSpace(baseErr))
		}
		baseSHA := strings.TrimSpace(baseOut)

		// Stage 1: disjoint-file fast-path check.
		fileSets := make([][]string, len(queued))
		for i, it := range queued {
			files, err := changedFiles(ctx, opts.RepoDir, baseSHA, it.Branch)
			if err != nil {
				return err
			}
			fileSets[i] = files
		}
		res.Disjoint = arePairwiseDisjoint(fileSets)

		// Stage 2: zero-checkout cumulative conflict probe via git merge-tree --write-tree.
		clean := make([]Item, 0, len(queued))
		isolatedByID := map[string]IsolatedItem{}
		accumCommit := baseSHA
		for _, it := range queued {
			out, stderr, code, err := runGit(ctx, opts.RepoDir, "merge-tree", "--write-tree", accumCommit, it.Branch)
			if err != nil {
				return err
			}
			if code == 1 {
				detail := strings.TrimSpace(out + "\n" + stderr)
				exitCode := code
				iso := buildIsolatedItem(it, baseSHA, StatusConflicted, "", &exitCode, out, stderr, parseConflictFiles(detail), detail)
				res.Isolated = append(res.Isolated, iso)
				isolatedByID[it.ID] = iso
				continue
			}
			if code != 0 {
				return fmt.Errorf("merge: git merge-tree --write-tree %s %s exited %d: %s", accumCommit, it.Branch, code, strings.TrimSpace(out+"\n"+stderr))
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
				return fmt.Errorf("merge: merge-tree returned empty tree oid for %s", it.Branch)
			}
			treeOID := strings.TrimSpace(lines[0])
			bOut, bErr, bCode, err := runGit(ctx, opts.RepoDir, "rev-parse", "--verify", it.Branch+"^{commit}")
			if err != nil {
				return err
			}
			if bCode != 0 {
				return fmt.Errorf("merge: resolve %s: %s", it.Branch, strings.TrimSpace(bErr))
			}
			branchSHA := strings.TrimSpace(bOut)
			cOut, cErr, cCode, err := runGit(ctx, opts.RepoDir, "commit-tree", treeOID, "-p", accumCommit, "-p", branchSHA, "-m", "fleet-merge-probe "+it.Branch)
			if err != nil {
				return err
			}
			if cCode != 0 {
				return fmt.Errorf("merge: commit-tree probe for %s: %s", it.Branch, strings.TrimSpace(cErr))
			}
			accumCommit = strings.TrimSpace(cOut)
			clean = append(clean, it)
		}

		if opts.DryRun {
			for _, it := range clean {
				res.Merged = append(res.Merged, it.Branch)
			}
			return nil
		}

		if len(clean) == 0 {
			return persistQueueUpdates(jsonPath, items, map[string]bool{}, isolatedByID)
		}

		// Check whether <base> is checked out in any worktree; if so, require clean working tree BEFORE running gates.
		coWorktree, isCheckedOut, err := findCheckedOutWorktree(ctx, opts.RepoDir, base)
		if err != nil {
			return err
		}
		if isCheckedOut {
			cleanWT, err := isWorktreeClean(ctx, coWorktree)
			if err != nil {
				return err
			}
			if !cleanWT {
				return fmt.Errorf("merge: %w (%s in %s)", ErrDirtyBase, base, coWorktree)
			}
		}

		// Transition selected clean items to StatusMerging before Stage 3-5 execution.
		cleanIDs := make(map[string]bool, len(clean))
		for _, it := range clean {
			cleanIDs[it.ID] = true
		}
		for i := range items {
			if cleanIDs[items[i].ID] {
				items[i].Status = StatusMerging
			}
		}
		if err := writeItems(jsonPath, items); err != nil {
			return err
		}
		revertMerging := func() {
			for i := range items {
				if cleanIDs[items[i].ID] {
					items[i].Status = StatusQueued
				}
			}
			_ = writeItems(jsonPath, items)
		}

		// Stage 3 & Stage 5: single-pass O(1) batch verification with bisect isolation on failure.
		landed, integrationSHA, err := verifyAndBisect(ctx, opts.RepoDir, baseSHA, clean, opts.CheckCmd, &res.GateRuns, isolatedByID, &res.Isolated)
		if err != nil {
			revertMerging()
			return err
		}

		mergedIDs := map[string]bool{}
		if len(landed) > 0 {
			// Stage 4: atomic fast-forward.
			if isCheckedOut {
				cleanWT, err := isWorktreeClean(ctx, coWorktree)
				if err != nil {
					revertMerging()
					return err
				}
				if !cleanWT {
					revertMerging()
					return fmt.Errorf("merge: %w (%s in %s)", ErrDirtyBase, base, coWorktree)
				}
				if _, stderr, code, err := runGit(ctx, coWorktree, "merge", "--ff-only", integrationSHA); err != nil {
					revertMerging()
					return err
				} else if code != 0 {
					revertMerging()
					return fmt.Errorf("merge: git merge --ff-only %s failed: %s", integrationSHA, strings.TrimSpace(stderr))
				}
			} else {
				if _, stderr, code, err := runGit(ctx, opts.RepoDir, "update-ref", "refs/heads/"+base, integrationSHA, baseSHA); err != nil {
					revertMerging()
					return err
				} else if code != 0 {
					revertMerging()
					return fmt.Errorf("merge: git update-ref refs/heads/%s failed: %s", base, strings.TrimSpace(stderr))
				}
			}
			res.NewHead = integrationSHA
			for _, it := range landed {
				res.Merged = append(res.Merged, it.Branch)
				res.MergedItems = append(res.MergedItems, it)
				mergedIDs[it.ID] = true
			}
		}

		return persistQueueUpdates(jsonPath, items, mergedIDs, isolatedByID)
	})
	if len(res.Isolated) > 0 {
		res.EscalationRequired = true
	}
	return res, err
}

func persistQueueUpdates(jsonPath string, items []Item, mergedIDs map[string]bool, isolatedByID map[string]IsolatedItem) error {
	updated := make([]Item, 0, len(items))
	for _, it := range items {
		if mergedIDs[it.ID] {
			continue
		}
		if iso, ok := isolatedByID[it.ID]; ok {
			it.Status = iso.Status
			it.Detail = iso.Detail
		}
		updated = append(updated, it)
	}
	return writeItems(jsonPath, updated)
}

type subsetTestResult struct {
	passed        bool
	headSHA       string
	conflictIdx   int
	detail        string
	checkCmd      string
	exitCode      *int
	stdout        string
	stderr        string
	conflictFiles []string
}

func testSubset(ctx context.Context, repoDir, baseSHA string, subset []Item, checkCmd string, gateRuns *int) (subsetTestResult, error) {
	wtDir, err := os.MkdirTemp("", "fleet-merge-*")
	if err != nil {
		return subsetTestResult{}, fmt.Errorf("merge: create temp worktree dir: %w", err)
	}
	// Remove the empty placeholder so git worktree add can create it cleanly.
	if err := os.RemoveAll(wtDir); err != nil {
		return subsetTestResult{}, fmt.Errorf("merge: clear temp worktree dir: %w", err)
	}

	if _, stderr, code, err := runGit(ctx, repoDir, "worktree", "add", "--detach", wtDir, baseSHA); err != nil {
		return subsetTestResult{}, err
	} else if code != 0 {
		return subsetTestResult{}, fmt.Errorf("merge: git worktree add: %s", strings.TrimSpace(stderr))
	}
	defer func() {
		_, _, _, _ = runGit(context.Background(), repoDir, "worktree", "remove", "--force", wtDir)
		_ = os.RemoveAll(wtDir)
	}()

	for i, it := range subset {
		out, stderr, code, err := runGit(ctx, wtDir, "merge", "--no-edit", it.Branch)
		if err != nil {
			return subsetTestResult{}, err
		}
		if code != 0 {
			exitCode := code
			detail := strings.TrimSpace(out + "\n" + stderr)
			uOut, _, uCode, uErr := runGit(ctx, wtDir, "diff", "--name-only", "--diff-filter=U")
			var conflictFiles []string
			if uErr == nil && uCode == 0 {
				for _, line := range strings.Split(strings.TrimSpace(uOut), "\n") {
					if f := strings.TrimSpace(line); f != "" {
						conflictFiles = append(conflictFiles, f)
					}
				}
				sort.Strings(conflictFiles)
			}
			if len(conflictFiles) == 0 {
				conflictFiles = parseConflictFiles(detail)
			}
			return subsetTestResult{
				passed:        false,
				conflictIdx:   i,
				detail:        detail,
				exitCode:      &exitCode,
				stdout:        out,
				stderr:        stderr,
				conflictFiles: conflictFiles,
			}, nil
		}
	}

	if strings.TrimSpace(checkCmd) != "" {
		*gateRuns++
		stdout, stderr, code, err := runShell(ctx, wtDir, checkCmd)
		if err != nil {
			return subsetTestResult{}, err
		}
		if code != 0 {
			exitCode := code
			detail := strings.TrimSpace(strings.TrimSpace(stdout) + "\n" + strings.TrimSpace(stderr))
			return subsetTestResult{
				passed:      false,
				conflictIdx: -1,
				detail:      strings.TrimSpace(detail),
				checkCmd:    checkCmd,
				exitCode:    &exitCode,
				stdout:      stdout,
				stderr:      stderr,
			}, nil
		}
	}

	headOut, headErr, headCode, err := runGit(ctx, wtDir, "rev-parse", "HEAD")
	if err != nil {
		return subsetTestResult{}, err
	}
	if headCode != 0 {
		return subsetTestResult{}, fmt.Errorf("merge: rev-parse integration HEAD: %s", strings.TrimSpace(headErr))
	}
	return subsetTestResult{
		passed:      true,
		headSHA:     strings.TrimSpace(headOut),
		conflictIdx: -1,
	}, nil
}

func verifyAndBisect(
	ctx context.Context,
	repoDir, baseSHA string,
	clean []Item,
	checkCmd string,
	gateRuns *int,
	isolatedByID map[string]IsolatedItem,
	isolatedOut *[]IsolatedItem,
) ([]Item, string, error) {
	tr, err := testSubset(ctx, repoDir, baseSHA, clean, checkCmd, gateRuns)
	if err != nil {
		return nil, "", err
	}
	if tr.passed {
		return clean, tr.headSHA, nil
	}

	recordIso := func(it Item, status string, r subsetTestResult) {
		iso := buildIsolatedItem(it, baseSHA, status, r.checkCmd, r.exitCode, r.stdout, r.stderr, r.conflictFiles, r.detail)
		isolatedByID[it.ID] = iso
		*isolatedOut = append(*isolatedOut, iso)
	}

	if tr.conflictIdx >= 0 && tr.conflictIdx < len(clean) {
		bad := clean[tr.conflictIdx]
		recordIso(bad, StatusConflicted, tr)
		rest := make([]Item, 0, len(clean)-1)
		rest = append(rest, clean[:tr.conflictIdx]...)
		rest = append(rest, clean[tr.conflictIdx+1:]...)
		if len(rest) == 0 {
			return nil, "", nil
		}
		return verifyAndBisect(ctx, repoDir, baseSHA, rest, checkCmd, gateRuns, isolatedByID, isolatedOut)
	}

	if len(clean) == 1 {
		recordIso(clean[0], StatusFailed, tr)
		return nil, "", nil
	}

	// Bisect into two halves to isolate failing branch(es).
	var bisect func(group []Item) ([]Item, string, error)
	bisect = func(group []Item) ([]Item, string, error) {
		if len(group) == 0 {
			return nil, "", nil
		}
		if len(group) == 1 {
			r, err := testSubset(ctx, repoDir, baseSHA, group, checkCmd, gateRuns)
			if err != nil {
				return nil, "", err
			}
			if r.passed {
				return group, r.headSHA, nil
			}
			st := StatusFailed
			if r.conflictIdx >= 0 {
				st = StatusConflicted
			}
			recordIso(group[0], st, r)
			return nil, "", nil
		}
		mid := len(group) / 2
		left := group[:mid]
		right := group[mid:]

		var kept []Item
		var lastHead string

		lRes, err := testSubset(ctx, repoDir, baseSHA, left, checkCmd, gateRuns)
		if err != nil {
			return nil, "", err
		}
		if lRes.passed {
			kept = append(kept, left...)
			lastHead = lRes.headSHA
		} else {
			lk, lh, err := bisect(left)
			if err != nil {
				return nil, "", err
			}
			kept = append(kept, lk...)
			if lh != "" {
				lastHead = lh
			}
		}

		rRes, err := testSubset(ctx, repoDir, baseSHA, right, checkCmd, gateRuns)
		if err != nil {
			return nil, "", err
		}
		if rRes.passed {
			kept = append(kept, right...)
			lastHead = rRes.headSHA
		} else {
			rk, rh, err := bisect(right)
			if err != nil {
				return nil, "", err
			}
			kept = append(kept, rk...)
			if rh != "" {
				lastHead = rh
			}
		}

		if len(kept) == 0 {
			return nil, "", nil
		}
		// If items from both halves survived, verify their combination once.
		if len(kept) > 1 {
			comb, err := testSubset(ctx, repoDir, baseSHA, kept, checkCmd, gateRuns)
			if err != nil {
				return nil, "", err
			}
			if comb.passed {
				return kept, comb.headSHA, nil
			}
			// Pairwise interaction failure: peel off from the end until green.
			for len(kept) > 1 {
				drop := kept[len(kept)-1]
				kept = kept[:len(kept)-1]
				recordIso(drop, StatusFailed, comb)
				re, err := testSubset(ctx, repoDir, baseSHA, kept, checkCmd, gateRuns)
				if err != nil {
					return nil, "", err
				}
				if re.passed {
					return kept, re.headSHA, nil
				}
				comb = re
			}
			if len(kept) == 1 {
				last, err := testSubset(ctx, repoDir, baseSHA, kept, checkCmd, gateRuns)
				if err != nil {
					return nil, "", err
				}
				if last.passed {
					return kept, last.headSHA, nil
				}
				recordIso(kept[0], StatusFailed, last)
				return nil, "", nil
			}
		}
		return kept, lastHead, nil
	}

	return bisect(clean)
}
