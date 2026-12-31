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

func TestAttach(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	trees := filepath.Join(base, "trees")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.email", "test@example.com")
	runGit(repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")

	wt, err := Create(context.Background(), repo, trees, "fl0-coder-1")
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}

	// Make both tracked and untracked uncommitted edits in the worktree.
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("dirty edit\n"), 0o644); err != nil {
		t.Fatalf("modify README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatalf("write untracked: %v", err)
	}

	regularFile := filepath.Join(base, "plain.txt")
	if err := os.WriteFile(regularFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write plain file: %v", err)
	}
	nonGitDir := t.TempDir()

	tests := []struct {
		name    string
		path    string
		want    string
		wantErr string
	}{
		{name: "dirty worktree attaches cleanly", path: wt, want: wt},
		{name: "empty path rejected", path: "", wantErr: "empty path"},
		{name: "missing path rejected", path: filepath.Join(base, "missing"), wantErr: "attach"},
		{name: "file path rejected", path: regularFile, wantErr: "not a directory"},
		{name: "non-git dir rejected", path: nonGitDir, wantErr: "not inside a git worktree"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Attach(context.Background(), tc.path)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Attach(%q) err = %v, want substring %q", tc.path, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Attach(%q) unexpected error: %v", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("Attach(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}

	// Verify uncommitted edits survived Attach untouched.
	gotReadme, err := os.ReadFile(filepath.Join(wt, "README.md"))
	if err != nil || string(gotReadme) != "dirty edit\n" {
		t.Fatalf("tracked edit lost: content=%q err=%v", string(gotReadme), err)
	}
	gotUntracked, err := os.ReadFile(filepath.Join(wt, "untracked.txt"))
	if err != nil || string(gotUntracked) != "wip\n" {
		t.Fatalf("untracked file lost: content=%q err=%v", string(gotUntracked), err)
	}
}

func TestOccupiedNames(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	trees := filepath.Join(base, "trees")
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
	runGit("branch", "fleet/fl2-coder-1")
	runGit("branch", "other/fl2-coder-9")

	staleDir := filepath.Join(trees, filepath.Base(repo), "fl2-coder-2")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatalf("mkdir stale dir: %v", err)
	}

	got := OccupiedNames(context.Background(), repo, trees)
	if !got["fl2-coder-1"] {
		t.Fatalf("expected fleet branch fl2-coder-1 to be occupied: %v", got)
	}
	if !got["fl2-coder-2"] {
		t.Fatalf("expected stale worktree dir fl2-coder-2 to be occupied: %v", got)
	}
	if got["fl2-coder-9"] {
		t.Fatalf("did not expect non-fleet branch fl2-coder-9 to be occupied: %v", got)
	}
	if got := OccupiedNames(context.Background(), t.TempDir(), trees); len(got) != 0 {
		t.Fatalf("expected empty map outside git repo, got %v", got)
	}
}
