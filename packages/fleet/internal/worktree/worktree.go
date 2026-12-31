// Package worktree manages isolated git worktrees for fleet sessions.
package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Create creates a git worktree on branch fleet/<name> under treeRoot/<repo>/<name>.
func Create(ctx context.Context, cwd, treeRoot, name string) (string, error) {
	repo, err := gitOutput(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("worktree: not inside a git repo: %w", err)
	}
	repo = strings.TrimSpace(repo)
	dest := filepath.Join(treeRoot, filepath.Base(repo), name)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("worktree: create parent dir: %w", err)
	}

	// Pass --quiet so git does not emit "Preparing worktree..." noise into caller logs.
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "worktree", "add", "--quiet", "-b", "fleet/"+name, dest, "HEAD")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("worktree: git worktree add: %s: %w", msg, err)
		}
		return "", fmt.Errorf("worktree: git worktree add: %w", err)
	}
	return dest, nil
}

// Attach validates that path is an existing directory inside a git worktree
// without creating a new branch or modifying any uncommitted edits.
func Attach(ctx context.Context, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("worktree: attach: empty path")
	}
	cleaned := filepath.Clean(path)
	info, err := os.Stat(cleaned)
	if err != nil {
		return "", fmt.Errorf("worktree: attach %s: %w", cleaned, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("worktree: attach %s: not a directory", cleaned)
	}
	out, err := gitOutput(ctx, cleaned, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return "", fmt.Errorf("worktree: attach %s: not inside a git worktree: %w", cleaned, err)
	}
	if strings.TrimSpace(out) != "true" {
		return "", fmt.Errorf("worktree: attach %s: not inside a git worktree", cleaned)
	}
	return cleaned, nil
}

// OccupiedNames returns fleet names already occupied by existing fleet/<name>
// git branches in the repo containing cwd, or by entries under treeRoot/<repo>.
// Best-effort: returns an empty map when cwd is not inside a git repo so Create
// can surface the real error.
func OccupiedNames(ctx context.Context, cwd, treeRoot string) map[string]bool {
	occupied := map[string]bool{}
	repo, err := gitOutput(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return occupied
	}
	repo = strings.TrimSpace(repo)

	if out, err := gitOutput(ctx, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/fleet/"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if name, ok := strings.CutPrefix(line, "fleet/"); ok && name != "" {
				occupied[name] = true
			}
		}
	}

	if treeRoot != "" {
		repoTrees := filepath.Join(treeRoot, filepath.Base(repo))
		if entries, err := os.ReadDir(repoTrees); err == nil {
			for _, e := range entries {
				occupied[e.Name()] = true
			}
		}
	}

	return occupied
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%s: %w", msg, err)
		}
		return "", err
	}
	return stdout.String(), nil
}
