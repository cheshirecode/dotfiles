package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/bridge"
)

// TestNew_LineageCollisionGuard pins B2: a non-orchestrator spawn whose
// explicit --lineage collides with a LIVE fleet-orchestrator peer's
// fleet.lineage is refused. Without the guard a worker is born onto the
// orchestrator's lineage key and silently re-routes every bridge write and
// budget mail to the orchestrator's mailbox (incident 2026-12-24).
func TestNew_LineageCollisionGuard(t *testing.T) {
	t.Parallel()

	t.Run("refuses worker spawn onto a live orchestrator lineage", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"fl0-orchestrator-1","fleet.harness":"agy"}}]}`
		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     t.TempDir(),
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		var stderr strings.Builder
		deps.Stderr = &stderr
		rc := Run(context.Background(), []string{
			"new", "--lane", "coder", "--lineage", "fl0-orchestrator-1",
			"--name", "fl1-coder-1", "--harness", "claude", "--model", "sonnet",
			"--", "do work",
		}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "refused") || !strings.Contains(stderr.String(), "fl0-orchestrator-1") {
			t.Fatalf("stderr=%q, want refused + the colliding lineage", stderr.String())
		}
		if n := mock.countCmd("run"); n != 0 {
			t.Fatalf("mock run count=%d, want 0 (spawn must not fire on refusal)", n)
		}
	})

	t.Run("allows worker spawn with its own (non-colliding) lineage", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"fl0-orchestrator-1","fleet.harness":"agy"}}]}`
		mock.getByID["t9"] = `{"address":"t9","name":"fl1-coder-1","state":"live","first_message":{"sent":true},"labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"fl1-coder-1","fleet.harness":"claude"}}`
		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     t.TempDir(),
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{
			"new", "--lane", "coder", "--lineage", "fl1-coder-1",
			"--name", "fl1-coder-1", "--harness", "claude", "--model", "sonnet",
			"--", "do work",
		}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (non-colliding spawn must proceed)", rc)
		}
		if n := mock.countCmd("run"); n != 1 {
			t.Fatalf("mock run count=%d, want 1 (spawn fires when no collision)", n)
		}
	})

	t.Run("allows default lineage (lineage == name never collides)", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"fl0-orchestrator-1","fleet.harness":"agy"}}]}`
		mock.getByID["t9"] = `{"address":"t9","name":"fl1-coder-1","state":"live","first_message":{"sent":true},"labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"fl1-coder-1","fleet.harness":"claude"}}`
		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     t.TempDir(),
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		// No --lineage: defaults to the child name (fl1-coder-1), which never
		// matches the orchestrator's lineage.
		rc := Run(context.Background(), []string{
			"new", "--lane", "coder", "--name", "fl1-coder-1",
			"--harness", "claude", "--model", "sonnet", "--", "do work",
		}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (default lineage must proceed)", rc)
		}
	})
}

// TestBridgeWrite_OrchestratorClobberGuard pins B2: a worker running
// `fleet bridge write --lineage <orch-lineage>` is refused when that lineage
// is a LIVE orchestrator's bridge lineage and the caller is not that
// orchestrator. Only the orchestrator itself may write its own note
// (incident 2026-12-24 clobber half).
func TestBridgeWrite_OrchestratorClobberGuard(t *testing.T) {
	t.Parallel()

	t.Run("refuses non-self write to a live orchestrator bridge", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"agy"}}]}`
		mock.getByID["tWorker"] = `{"address":"tWorker","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-worker","fleet.harness":"claude"}}`
		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     stateDir,
			"HC_TERMINAL_ID":     "tWorker",
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		var stderr strings.Builder
		deps.Stderr = &stderr
		rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-orch", "clobber"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "refused") || !strings.Contains(stderr.String(), "lin-orch") {
			t.Fatalf("stderr=%q, want refused + lin-orch", stderr.String())
		}
		// The orchestrator's bridge note must be untouched (no clobber).
		if _, _, err := bridge.Read(stateDirForEnv(stateDir), "lin-orch"); err == nil {
			t.Fatalf("bridge note for lin-orch was written (clobber not prevented)")
		}
	})

	t.Run("allows the orchestrator to write its own bridge note", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"agy"}}]}`
		mock.getByID["tOrch"] = mock.lsJSON[strings.Index(mock.lsJSON, `{`) : strings.LastIndex(mock.lsJSON, `}`)+1]
		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     stateDir,
			"HC_TERMINAL_ID":     "tOrch",
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-orch", "handoff body"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (orchestrator may write its own note)", rc)
		}
		content, _, err := bridge.Read(stateDirForEnv(stateDir), "lin-orch")
		if err != nil {
			t.Fatalf("bridge read after self-write: %v", err)
		}
		if !strings.Contains(content, "handoff body") {
			t.Fatalf("bridge content=%q, want handoff body", content)
		}
	})

	t.Run("allows a worker to write its own (non-orchestrator) lineage", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"agy"}}]}`
		mock.getByID["tWorker"] = `{"address":"tWorker","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-worker","fleet.harness":"claude"}}`
		env := map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     stateDir,
			"HC_TERMINAL_ID":     "tWorker",
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-worker", "my own note"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (worker may write its own lineage)", rc)
		}
		content, _, err := bridge.Read(stateDirForEnv(stateDir), "lin-worker")
		if err != nil {
			t.Fatalf("bridge read: %v", err)
		}
		if !strings.Contains(content, "my own note") {
			t.Fatalf("bridge content=%q, want my own note", content)
		}
	})
}

// stateDirForEnv mirrors config.StateDir: <XDG_STATE_HOME>/herdr-fleet.
func stateDirForEnv(xdg string) string {
	return filepath.Join(xdg, "herdr-fleet")
}
