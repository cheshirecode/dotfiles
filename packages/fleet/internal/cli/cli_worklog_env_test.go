package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/sweep"
)

func TestCmdSweepWorklogEnvFallback(t *testing.T) {
	t.Parallel()

	writeBig := func(t *testing.T, dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x", 17000)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	runSweep := func(t *testing.T, env map[string]string, extraArgs ...string) sweep.Report {
		t.Helper()
		stateHome := t.TempDir()
		merged := map[string]string{"XDG_STATE_HOME": stateHome}
		for k, v := range env {
			merged[k] = v
		}
		deps, out, stderr := testDeps(newMockHC(), merged, map[string]bool{"hc": true})
		emptyCwd := t.TempDir()
		deps.Getwd = func() (string, error) { return emptyCwd, nil }
		args := append([]string{"sweep", "--dry-run", "--json"}, extraArgs...)
		if rc := Run(context.Background(), args, deps); rc != 0 {
			t.Fatalf("sweep rc=%d stderr=%q", rc, stderr.String())
		}
		var rep sweep.Report
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal sweep report: %v (raw=%s)", err, out.String())
		}
		return rep
	}

	t.Run("prefers WORKLOG_REPO over WORKLOG_DIR", func(t *testing.T) {
		t.Parallel()
		repoDir := t.TempDir()
		dirFallback := t.TempDir()
		writeBig(t, repoDir, "repo-1.md")
		writeBig(t, dirFallback, "alt-1.md")
		writeBig(t, dirFallback, "alt-2.md")

		rep := runSweep(t, map[string]string{
			"WORKLOG_REPO": repoDir,
			"WORKLOG_DIR":  dirFallback,
		})
		if rep.WorklogOverCap != 1 {
			t.Fatalf("WorklogOverCap=%d, want 1 (from WORKLOG_REPO=%s)", rep.WorklogOverCap, repoDir)
		}
	})

	t.Run("falls back to WORKLOG_DIR when WORKLOG_REPO is unset or empty", func(t *testing.T) {
		t.Parallel()
		dirFallback := t.TempDir()
		writeBig(t, dirFallback, "alt-1.md")

		for name, env := range map[string]map[string]string{
			"unset":      {"WORKLOG_DIR": dirFallback},
			"empty":      {"WORKLOG_REPO": "", "WORKLOG_DIR": dirFallback},
			"whitespace": {"WORKLOG_REPO": "   ", "WORKLOG_DIR": dirFallback},
		} {
			t.Run(name, func(t *testing.T) {
				rep := runSweep(t, env)
				if rep.WorklogOverCap != 1 {
					t.Fatalf("WorklogOverCap=%d, want 1 (from WORKLOG_DIR=%s)", rep.WorklogOverCap, dirFallback)
				}
			})
		}
	})

	t.Run("flag --worklog-dir overrides env vars", func(t *testing.T) {
		t.Parallel()
		repoDir := t.TempDir()
		flagDir := t.TempDir()
		writeBig(t, repoDir, "repo-1.md")
		writeBig(t, flagDir, "flag-1.md")
		writeBig(t, flagDir, "flag-2.md")

		rep := runSweep(t, map[string]string{
			"WORKLOG_REPO": repoDir,
		}, "--worklog-dir", flagDir)
		if rep.WorklogOverCap != 2 {
			t.Fatalf("WorklogOverCap=%d, want 2 (from --worklog-dir=%s)", rep.WorklogOverCap, flagDir)
		}
	})
}
