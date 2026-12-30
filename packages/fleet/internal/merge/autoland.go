package merge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Autoland outcome states returned by CommitWorktree.
const (
	AutolandCommitted = "committed"
	AutolandSkipped   = "skipped"
)

// DefaultAutolandExcludes lists repo-relative paths excluded from autoland staging.
var DefaultAutolandExcludes = []string{
	"packages/fleet/internal/cli/.local/",
	// A worker that runs `go build ./cmd/fleet` without -o leaves the binary
	// here; it is 10+ MB and must never reach the merge queue.
	"packages/fleet/fleet",
}

// MaxAutolandFileBytes is the largest single regular file autoland will commit
// (5 MiB). Larger staged files are refused; big build artifacts belong outside
// the queue even when their path is not excluded.
const MaxAutolandFileBytes = 5 * 1024 * 1024

// DefaultProtectedBranches lists branch names that autoland refuses to commit onto.
var DefaultProtectedBranches = []string{
	"main",
	"master",
}

// Sentinel errors returned by CommitWorktree.
var (
	ErrProtectedBranch = errors.New("refusing to autoland on protected branch")
	ErrDetachedHead    = errors.New("refusing to autoland on detached HEAD")
	ErrLeakGuardFailed = errors.New("leak-guard check failed")
	ErrLargeFile       = errors.New("refusing to autoland oversized file")
)

// CommitOptions configures CommitWorktree and CommitAndEnqueue.
type CommitOptions struct {
	// Exclude lists repo-relative path prefixes to exclude from staging.
	// When nil, DefaultAutolandExcludes is used. Pass an empty non-nil slice
	// to disable default exclusions.
	Exclude []string
	// ProtectedBranches lists branch names to refuse committing onto.
	// When nil, DefaultProtectedBranches is used.
	ProtectedBranches []string
	// LeakGuardPath overrides the leak-guard script path.
	// When empty, <worktreePath>/bin/leak-guard.sh is used if present.
	LeakGuardPath string
	// SkipLeakGuard disables running the leak-guard check.
	SkipLeakGuard bool
	// CardID optionally links the enqueued item to a board card ID.
	CardID string
}

// CommitResult summarizes the outcome of CommitWorktree.
type CommitResult struct {
	Branch       string `json:"branch"`
	CommitSHA    string `json:"commit_sha,omitempty"`
	FilesChanged int    `json:"files_changed"`
	State        string `json:"state"`
	Message      string `json:"message,omitempty"`
}

// CommitAndEnqueueResult summarizes the outcome of CommitAndEnqueue.
type CommitAndEnqueueResult struct {
	Commit CommitResult `json:"commit"`
	Item   Item         `json:"item"`
}

func defaultCommitMessage(branch string) string {
	name := strings.TrimPrefix(branch, "fleet/")
	name = strings.TrimSpace(name)
	if name == "" {
		name = branch
	}
	return fmt.Sprintf("chore(fleet): save %s worktree changes", name)
}

func isProtectedBranch(branch string, protected []string) bool {
	if protected == nil {
		protected = DefaultProtectedBranches
	}
	for _, p := range protected {
		if branch == strings.TrimSpace(p) {
			return true
		}
	}
	return false
}

func normalizeExcludeSpecs(excludes []string) []string {
	if excludes == nil {
		excludes = DefaultAutolandExcludes
	}
	specs := make([]string, 0, len(excludes))
	for _, ex := range excludes {
		ex = strings.TrimSpace(ex)
		ex = strings.TrimSuffix(ex, "/")
		if ex == "" {
			continue
		}
		specs = append(specs, ":(exclude)"+ex)
	}
	return specs
}

func runLeakGuard(ctx context.Context, worktreePath, scriptPath string) error {
	info, err := os.Stat(scriptPath)
	if err != nil {
		return fmt.Errorf("merge: %w: stat %s: %v", ErrLeakGuardFailed, scriptPath, err)
	}
	var cmd *exec.Cmd
	if info.Mode()&0o111 != 0 {
		cmd = exec.CommandContext(ctx, scriptPath, "--staged")
	} else {
		cmd = exec.CommandContext(ctx, "bash", scriptPath, "--staged")
	}
	cmd.Dir = worktreePath
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	err = cmd.Run()
	if err == nil {
		return nil
	}
	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	detail := strings.TrimSpace(combined.String())
	if detail == "" {
		detail = err.Error()
	}
	return fmt.Errorf("merge: %w (exit %d): %s", ErrLeakGuardFailed, exitCode, detail)
}

func parseNonEmptyLines(out string) []string {
	raw := strings.Split(strings.TrimSpace(out), "\n")
	lines := make([]string, 0, len(raw))
	for _, line := range raw {
		if s := strings.TrimSpace(line); s != "" {
			lines = append(lines, s)
		}
	}
	return lines
}

// findOversizedStagedFile stats each staged regular file in wt and returns the
// first one exceeding MaxAutolandFileBytes. Staged deletions are skipped (their
// paths do not exist in the worktree); renames and copies are checked at their
// destination path.
func findOversizedStagedFile(ctx context.Context, wt string) (string, int64, error) {
	out, stderr, code, err := runGit(ctx, wt, "diff", "--cached", "--name-status", "-z")
	if err != nil {
		return "", 0, err
	}
	if code != 0 {
		return "", 0, fmt.Errorf("merge: git diff --cached --name-status in %s: %s", wt, strings.TrimSpace(stderr))
	}
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); {
		status := fields[i]
		if status == "" {
			i++
			continue
		}
		if i+1 >= len(fields) {
			break
		}
		path := fields[i+1]
		i += 2
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			// Rename/copy records carry a second path: the destination.
			if i < len(fields) {
				path = fields[i]
				i++
			}
		}
		if strings.HasPrefix(status, "D") {
			continue // deletion: nothing on disk to stat
		}
		info, statErr := os.Lstat(filepath.Join(wt, path))
		if statErr != nil {
			continue // vanished between staging and stat; git commit surfaces it
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > MaxAutolandFileBytes {
			return path, info.Size(), nil
		}
	}
	return "", 0, nil
}

// CommitWorktree stages non-excluded changes in worktreePath, refuses staged
// regular files larger than MaxAutolandFileBytes, runs the staged leak-guard
// check if present, and commits them onto the worktree's current non-protected
// branch. If the worktree is clean (after exclusions), it returns
// State == AutolandSkipped without creating an empty commit.
func CommitWorktree(ctx context.Context, worktreePath, message string, opts CommitOptions) (CommitResult, error) {
	wt := strings.TrimSpace(worktreePath)
	if wt == "" {
		return CommitResult{}, errors.New("merge: empty worktree path")
	}
	wt = filepath.Clean(wt)
	if resolved, err := filepath.EvalSymlinks(wt); err == nil {
		wt = resolved
	}
	info, err := os.Stat(wt)
	if err != nil || !info.IsDir() {
		return CommitResult{}, fmt.Errorf("merge: worktree path %q is not a directory", wt)
	}

	branchOut, branchErr, branchCode, err := runGit(ctx, wt, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return CommitResult{}, err
	}
	if branchCode != 0 {
		return CommitResult{}, fmt.Errorf("merge: resolve branch in %s: %s", wt, strings.TrimSpace(branchErr))
	}
	branch := strings.TrimSpace(branchOut)
	if branch == "" || branch == "HEAD" {
		return CommitResult{}, fmt.Errorf("merge: %w in %s", ErrDetachedHead, wt)
	}
	if isProtectedBranch(branch, opts.ProtectedBranches) {
		return CommitResult{Branch: branch}, fmt.Errorf("merge: %w %q", ErrProtectedBranch, branch)
	}

	addArgs := []string{"add", "-A", "--", "."}
	addArgs = append(addArgs, normalizeExcludeSpecs(opts.Exclude)...)
	if _, stderr, code, err := runGit(ctx, wt, addArgs...); err != nil {
		return CommitResult{Branch: branch}, err
	} else if code != 0 {
		return CommitResult{Branch: branch}, fmt.Errorf("merge: git add in %s failed: %s", wt, strings.TrimSpace(stderr))
	}

	stagedOut, stagedErr, stagedCode, err := runGit(ctx, wt, "diff", "--cached", "--name-only")
	if err != nil {
		return CommitResult{Branch: branch}, err
	}
	if stagedCode != 0 {
		return CommitResult{Branch: branch}, fmt.Errorf("merge: git diff --cached --name-only in %s: %s", wt, strings.TrimSpace(stagedErr))
	}
	stagedFiles := parseNonEmptyLines(stagedOut)
	if len(stagedFiles) == 0 {
		return CommitResult{
			Branch: branch,
			State:  AutolandSkipped,
		}, nil
	}

	if path, size, err := findOversizedStagedFile(ctx, wt); err != nil {
		return CommitResult{Branch: branch, FilesChanged: len(stagedFiles)}, err
	} else if path != "" {
		// Fail closed: unstage so no oversized blob lingers in the index.
		_, _, _, _ = runGit(ctx, wt, "reset")
		return CommitResult{
			Branch:       branch,
			FilesChanged: len(stagedFiles),
		}, fmt.Errorf("merge: %w: %s is %d bytes (max %d)", ErrLargeFile, path, size, MaxAutolandFileBytes)
	}

	if !opts.SkipLeakGuard {
		scriptPath := strings.TrimSpace(opts.LeakGuardPath)
		shouldRun := false
		if scriptPath != "" {
			shouldRun = true
		} else {
			candidate := filepath.Join(wt, "bin", "leak-guard.sh")
			if st, statErr := os.Stat(candidate); statErr == nil && !st.IsDir() {
				scriptPath = candidate
				shouldRun = true
			}
		}
		if shouldRun {
			if err := runLeakGuard(ctx, wt, scriptPath); err != nil {
				// Fail closed: unstage so no bad state lingers in the index.
				_, _, _, _ = runGit(ctx, wt, "reset")
				return CommitResult{
					Branch:       branch,
					FilesChanged: len(stagedFiles),
				}, err
			}
		}
	}

	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = defaultCommitMessage(branch)
	}
	if out, stderr, code, err := runGit(ctx, wt, "commit", "-m", msg); err != nil {
		return CommitResult{Branch: branch, FilesChanged: len(stagedFiles)}, err
	} else if code != 0 {
		return CommitResult{Branch: branch, FilesChanged: len(stagedFiles)}, fmt.Errorf("merge: git commit in %s failed: %s", wt, strings.TrimSpace(out+"\n"+stderr))
	}

	shaOut, shaErr, shaCode, err := runGit(ctx, wt, "rev-parse", "HEAD")
	if err != nil {
		return CommitResult{Branch: branch, FilesChanged: len(stagedFiles)}, err
	}
	if shaCode != 0 {
		return CommitResult{Branch: branch, FilesChanged: len(stagedFiles)}, fmt.Errorf("merge: rev-parse HEAD in %s: %s", wt, strings.TrimSpace(shaErr))
	}

	return CommitResult{
		Branch:       branch,
		CommitSHA:    strings.TrimSpace(shaOut),
		FilesChanged: len(stagedFiles),
		State:        AutolandCommitted,
		Message:      msg,
	}, nil
}

// CommitAndEnqueue commits pending non-excluded edits in worktreePath via
// CommitWorktree and then enqueues the worktree into queueDir targeting base.
// If CommitWorktree fails (e.g. protected branch, detached HEAD, or failed
// leak guard), nothing is enqueued.
func CommitAndEnqueue(ctx context.Context, queueDir, worktreePath, base, message string, opts CommitOptions) (CommitAndEnqueueResult, error) {
	cr, err := CommitWorktree(ctx, worktreePath, message, opts)
	if err != nil {
		return CommitAndEnqueueResult{Commit: cr}, err
	}
	item, err := EnqueueWithCard(ctx, worktreePath, queueDir, worktreePath, base, opts.CardID)
	if err != nil {
		return CommitAndEnqueueResult{Commit: cr}, err
	}
	return CommitAndEnqueueResult{
		Commit: cr,
		Item:   item,
	}, nil
}
