package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/merge"
)

func mergeEscTestDeps(repo, xdgState string, extraEnv map[string]string) (Deps, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	deps := Deps{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string {
			if v, ok := extraEnv[k]; ok {
				return v
			}
			switch k {
			case "XDG_STATE_HOME":
				return xdgState
			case "XDG_RUNTIME_DIR":
				return filepath.Join(xdgState, "run")
			case "FLEET_STATION_SOCKET":
				return filepath.Join(xdgState, "nonexistent-station.sock")
			default:
				return ""
			}
		},
		Getwd: func() (string, error) { return repo, nil },
	}
	return deps, &stdout, &stderr
}

func fleetStateDir(xdgState string) string {
	return filepath.Join(xdgState, "herdr-fleet")
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func TestMergeRunEscalationMail_CleanMergeSendsZeroMail(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)
	if err := os.WriteFile(filepath.Join(wt, "clean.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "clean.txt")
	runGitCmd(t, wt, "commit", "-m", "feat: clean change")

	if _, err := merge.Enqueue(context.Background(), repo, stateDir, wt, "main"); err != nil {
		t.Fatal(err)
	}

	deps, stdout, stderr := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeRun(context.Background(), []string{"--base", "main", "--check=true", "--notify", "orch-alpha", "--space", "alpha", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("expected rc=0, got %d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}
	msgs, err := mail.Inbox(stateDir, "orch-alpha", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("expected 0 mails on clean merge, got %d: %+v", len(msgs), msgs)
	}
}

func TestMergeRunEscalationMail_FailingCheckNotifiesOnlyTargetSpace(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)
	if err := os.WriteFile(filepath.Join(wt, "bad.txt"), []byte("fail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "bad.txt")
	runGitCmd(t, wt, "commit", "-m", "feat: failing gate")

	if _, err := merge.Enqueue(context.Background(), repo, stateDir, wt, "main"); err != nil {
		t.Fatal(err)
	}

	deps, stdout, stderr := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeRun(context.Background(), []string{
		"--base", "main",
		"--check", "echo gate-boom >&2; exit 7",
		"--notify", "orch-beta",
		"--space", "beta",
		"--json",
	}, deps)
	if rc != 3 {
		t.Fatalf("expected rc=3, got %d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}

	betaMsgs, err := mail.Inbox(stateDir, "orch-beta", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(betaMsgs) != 1 {
		t.Fatalf("expected 1 mail in orch-beta, got %d: %+v", len(betaMsgs), betaMsgs)
	}
	m := betaMsgs[0]
	if m.Kind != "ask" {
		t.Fatalf("expected kind=ask, got %q", m.Kind)
	}
	for _, want := range []string{
		"[merge-escalate][beta]",
		"branch=fleet/cli-wt-1",
		"status=failed",
		"base_sha:",
		"worktree:",
		"check_cmd: echo gate-boom >&2; exit 7",
		"exit_code: 7",
		"output_tail:",
		"gate-boom",
		"suggested_prompt:",
	} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("expected mail body to contain %q, got:\n%s", want, m.Body)
		}
	}

	otherMsgs, err := mail.Inbox(stateDir, "orch-alpha", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(otherMsgs) != 0 {
		t.Fatalf("expected 0 mails in orch-alpha, got %d", len(otherMsgs))
	}
}

func TestMergeRunEscalationMail_ConflictIncludesConflictFiles(t *testing.T) {
	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)

	// Conflicting edit on main.
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("main-change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repo, "add", "README.md")
	runGitCmd(t, repo, "commit", "-m", "main edit")

	// Conflicting edit on branch worktree.
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("branch-change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "README.md")
	runGitCmd(t, wt, "commit", "-m", "branch conflict edit")

	if _, err := merge.Enqueue(context.Background(), repo, stateDir, wt, "main"); err != nil {
		t.Fatal(err)
	}

	deps, stdout, stderr := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeRun(context.Background(), []string{
		"--base", "main",
		"--check=true",
		"--notify", "orch-gamma",
		"--space", "gamma",
		"--json",
	}, deps)
	if rc != 3 {
		t.Fatalf("expected rc=3, got %d stdout=%s stderr=%s", rc, stdout.String(), stderr.String())
	}

	gammaMsgs, err := mail.Inbox(stateDir, "orch-gamma", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(gammaMsgs) != 1 {
		t.Fatalf("expected 1 mail in orch-gamma, got %d: %+v", len(gammaMsgs), gammaMsgs)
	}
	m := gammaMsgs[0]
	if m.Kind != "ask" {
		t.Fatalf("expected kind=ask, got %q", m.Kind)
	}
	for _, want := range []string{
		"[merge-escalate][gamma]",
		"branch=fleet/cli-wt-1",
		"status=conflicted",
		"conflict_files: README.md",
		"base_sha:",
		"worktree:",
		"suggested_prompt:",
	} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("expected mail body to contain %q, got:\n%s", want, m.Body)
		}
	}

	betaMsgs, err := mail.Inbox(stateDir, "orch-beta", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(betaMsgs) != 0 {
		t.Fatalf("expected 0 mails in orch-beta, got %d", len(betaMsgs))
	}
}

func TestMergeRunEscalationMail_EnvFallbackAndNoNotifySilent(t *testing.T) {
	if got := resolveMergeNotifyLineage("", func(k string) string {
		if k == "HERDR_FLEET_NOTIFY_LINEAGE" {
			return "orch-herdr"
		}
		return ""
	}); got != "orch-herdr" {
		t.Fatalf("expected HERDR_FLEET_NOTIFY_LINEAGE fallback, got %q", got)
	}
	if got := resolveMergeNotifyLineage("", func(k string) string {
		if k == "FLEET_NOTIFY_LINEAGE" {
			return "orch-fleet"
		}
		if k == "HERDR_FLEET_NOTIFY_LINEAGE" {
			return "orch-herdr"
		}
		return ""
	}); got != "orch-fleet" {
		t.Fatalf("expected FLEET_NOTIFY_LINEAGE to win over HERDR_*, got %q", got)
	}
	if got := resolveMergeNotifyLineage("orch-flag", func(string) string { return "orch-env" }); got != "orch-flag" {
		t.Fatalf("expected explicit flag to win, got %q", got)
	}

	repo, wt, xdgState := initCLITestRepo(t)
	stateDir := fleetStateDir(xdgState)
	if err := os.WriteFile(filepath.Join(wt, "f.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, wt, "add", "f.txt")
	runGitCmd(t, wt, "commit", "-m", "feat: fail")
	if _, err := merge.Enqueue(context.Background(), repo, stateDir, wt, "main"); err != nil {
		t.Fatal(err)
	}

	// No notify flag or env var => zero mail files created.
	deps, _, _ := mergeEscTestDeps(repo, xdgState, nil)
	rc := cmdMergeRun(context.Background(), []string{"--base", "main", "--check", "exit 1", "--json"}, deps)
	if rc != 3 {
		t.Fatalf("expected rc=3, got %d", rc)
	}
	entries, _ := os.ReadDir(filepath.Join(stateDir, "mail"))
	if len(entries) != 0 {
		t.Fatalf("expected no mail files when notify unset, got %v", entries)
	}
}
