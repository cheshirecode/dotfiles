package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/bridge"
	"github.com/cheshirecode/fleet/internal/config"
)

func cycleCheckpointFixture(t *testing.T) (Deps, *mockHC, string, string) {
	t.Helper()
	tmp := t.TempDir()
	stateHome := filepath.Join(tmp, "state")
	cfgPath := filepath.Join(tmp, "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHC()
	termJSON := `{"address":"t10","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-ck","fleet.harness":"opencode"}}`
	mock.getByID["t10"] = termJSON
	mock.getByID["t11"] = `{"address":"t11","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
	mock.lsJSON = `{"terminals":[` + termJSON + `]}`
	mock.readByID["t10"] = "assistant reply\n160k (95%)\n"
	mock.runJSON = `{"address":"t11","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`

	env := map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateHome,
	}
	deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "opencode": true})
	return deps, mock, config.StateDir(deps.Getenv), "lin-ck"
}

func TestCmdCycle_MissingCheckpointRefusesAndPreservesPredecessor(t *testing.T) {
	t.Parallel()

	t.Run("missing bridge note and no --brief refuses with exit 3", func(t *testing.T) {
		t.Parallel()
		deps, mock, _, _ := cycleCheckpointFixture(t)
		var stderr strings.Builder
		deps.Stderr = &stderr

		rc := Run(context.Background(), []string{"cycle", "t10"}, deps)
		if rc != 3 {
			t.Fatalf("cycle rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "missing bridge checkpoint") {
			t.Fatalf("stderr = %q, want missing bridge checkpoint message", stderr.String())
		}
		if mock.findCall("run") != nil {
			t.Fatalf("expected no hc run when checkpoint is missing, calls=%v", mock.calls)
		}
		if mock.findCall("kill") != nil {
			t.Fatalf("expected predecessor not to be killed when checkpoint is missing, calls=%v", mock.calls)
		}
	})

	t.Run("empty bridge note refuses with exit 3", func(t *testing.T) {
		t.Parallel()
		deps, mock, stateDir, lineageID := cycleCheckpointFixture(t)
		var stderr strings.Builder
		deps.Stderr = &stderr

		notePath, err := bridge.Path(stateDir, lineageID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(notePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(notePath, []byte("   \n\t  "), 0o600); err != nil {
			t.Fatal(err)
		}

		rc := Run(context.Background(), []string{"cycle", "t10"}, deps)
		if rc != 3 {
			t.Fatalf("cycle rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "bridge note is empty") {
			t.Fatalf("stderr = %q, want empty bridge note reason", stderr.String())
		}
		if mock.findCall("run") != nil || mock.findCall("kill") != nil {
			t.Fatalf("expected no run/kill for empty bridge note, calls=%v", mock.calls)
		}
	})

	t.Run("oversized bridge note refuses with exit 3", func(t *testing.T) {
		t.Parallel()
		deps, mock, stateDir, lineageID := cycleCheckpointFixture(t)
		var stderr strings.Builder
		deps.Stderr = &stderr

		notePath, err := bridge.Path(stateDir, lineageID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(notePath), 0o755); err != nil {
			t.Fatal(err)
		}
		oversized := strings.Repeat("x", bridge.MaxBytes+10)
		if err := os.WriteFile(notePath, []byte(oversized), 0o600); err != nil {
			t.Fatal(err)
		}

		rc := Run(context.Background(), []string{"cycle", "t10"}, deps)
		if rc != 3 {
			t.Fatalf("cycle rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "exceeds") {
			t.Fatalf("stderr = %q, want oversized bridge note reason", stderr.String())
		}
		if mock.findCall("run") != nil || mock.findCall("kill") != nil {
			t.Fatalf("expected no run/kill for oversized bridge note, calls=%v", mock.calls)
		}
	})
}

func TestCmdCycle_ValidCheckpointAllowed(t *testing.T) {
	t.Parallel()

	t.Run("valid bridge note allows cycle", func(t *testing.T) {
		t.Parallel()
		deps, mock, stateDir, lineageID := cycleCheckpointFixture(t)
		var stderr strings.Builder
		deps.Stderr = &stderr

		if _, err := bridge.Write(stateDir, lineageID, "task-slug", "deadbeef", "continue fixing F1"); err != nil {
			t.Fatalf("bridge.Write: %v", err)
		}

		rc := Run(context.Background(), []string{"cycle", "t10"}, deps)
		if rc != 0 {
			t.Fatalf("cycle rc = %d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.findCall("run") == nil {
			t.Fatalf("expected hc run for valid bridge note")
		}
		if mock.findCall("kill") == nil {
			t.Fatalf("expected predecessor kill after valid bridge note cycle")
		}
	})

	t.Run("explicit --brief allows cycle without bridge note", func(t *testing.T) {
		t.Parallel()
		deps, mock, _, _ := cycleCheckpointFixture(t)
		var stderr strings.Builder
		deps.Stderr = &stderr

		briefPath := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(briefPath, []byte("Continue task from explicit brief"), 0o600); err != nil {
			t.Fatal(err)
		}

		rc := Run(context.Background(), []string{"cycle", "t10", "--brief", briefPath}, deps)
		if rc != 0 {
			t.Fatalf("cycle rc = %d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.findCall("run") == nil {
			t.Fatalf("expected hc run for explicit --brief")
		}
		if mock.findCall("kill") == nil {
			t.Fatalf("expected predecessor kill after explicit --brief cycle")
		}
	})

	t.Run("explicit --force overrides missing checkpoint", func(t *testing.T) {
		t.Parallel()
		deps, mock, _, _ := cycleCheckpointFixture(t)
		var stderr strings.Builder
		deps.Stderr = &stderr

		rc := Run(context.Background(), []string{"cycle", "t10", "--force"}, deps)
		if rc != 0 {
			t.Fatalf("cycle rc = %d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.findCall("run") == nil {
			t.Fatalf("expected hc run with --force")
		}
		if mock.findCall("kill") == nil {
			t.Fatalf("expected predecessor kill with --force")
		}
	})
}
