package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreate_WithSpacesInPaths(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	base := t.TempDir()
	repo := filepath.Join(base, "repo with spaces")
	trees := filepath.Join(base, "trees dir")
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
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	dest, err := Create(context.Background(), repo, trees, "fl0-coder-1")
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	want := filepath.Join(trees, "repo with spaces", "fl0-coder-1")
	if dest != want {
		t.Fatalf("got dest %q, want %q", dest, want)
	}
	if _, err := os.Stat(filepath.Join(dest, "README.md")); err != nil {
		t.Fatalf("expected README.md in worktree: %v", err)
	}
}

func TestCreate_OutsideGitRepo(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	_, err := Create(context.Background(), t.TempDir(), t.TempDir(), "fl0-coder-1")
	if err == nil || !strings.Contains(err.Error(), "not inside a git repo") {
		t.Fatalf("got err %v, want not inside a git repo", err)
	}
}
