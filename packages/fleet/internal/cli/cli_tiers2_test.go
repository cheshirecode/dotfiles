package cli

// Red-proof tests for the ADR-0025 spawn-path wiring: `fleet new`,
// `fleet cycle`, and `fleet agent-exec` consult router.Resolve and carry the
// resolved model (fleet.model label; --model on argv for agy). Written FIRST
// against the unwired code; every failing assertion is recorded in
// /tmp/opencode/router-tiers2-redproof.md before the fix ships.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// emptyCfgPath returns a path to an empty fleet config file.
func emptyCfgPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "empty.cfg")
	if err := os.WriteFile(path, []byte(""), 0o600); err != nil {
		t.Fatalf("write empty config: %v", err)
	}
	return path
}

// TestNew_RoutesLaneDefaultTier proves `fleet new` without explicit
// harness/model consults the router and stamps the resolved tier as the
// fleet.harness/fleet.model labels the child's agent-exec will honor.
func TestNew_RoutesLaneDefaultTier(t *testing.T) {
	mock := newMockHC()
	mock.runJSON = `{"address":"t1","name":"fl1-coder-1","state":"live"}`
	deps, out, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfgPath(t)}, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{
		"new", "--name", "fl1-coder-1", "--lane", "coder", "--json", "--", "fix the typo in the parser",
	}, deps)
	if rc != 0 {
		t.Fatalf("got rc %d, stderr=%s", rc, stderr.String())
	}
	var rec struct {
		Harness string `json:"harness"`
		Model   string `json:"model"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("invalid json %q: %v", out.String(), err)
	}
	if rec.Harness != "agy" {
		t.Errorf("harness = %q, want agy (router lane default)", rec.Harness)
	}
	if rec.Model != "Gemini Helium (Medium)" {
		t.Errorf("model = %q, want Gemini Helium (Medium) (router lane default)", rec.Model)
	}
	runArgs := strings.Join(mock.findCall("run"), " ")
	for _, want := range []string{
		"--label fleet.harness=agy",
		"--label fleet.model=Gemini Helium (Medium)",
	} {
		if !strings.Contains(runArgs, want) {
			t.Errorf("run args %q missing %q", runArgs, want)
		}
	}
}

// TestNew_OcRouterModelEscalation proves `fleet new --harness oc` carries the
// router's lane-determined oc model (heavy coding escalation -> GLM 5.2).
func TestNew_OcRouterModelEscalation(t *testing.T) {
	mock := newMockHC()
	mock.runJSON = `{"address":"t1","name":"fl1-coder-1","state":"live"}`
	deps, out, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfgPath(t)}, map[string]bool{"hc": true, "opencode": true})
	rc := Run(context.Background(), []string{
		"new", "--name", "fl1-coder-1", "--lane", "coder", "--harness", "oc", "--json", "--", "refactor the router package",
	}, deps)
	if rc != 0 {
		t.Fatalf("got rc %d, stderr=%s", rc, stderr.String())
	}
	var rec struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("invalid json %q: %v", out.String(), err)
	}
	if rec.Model != "openrouter/z-ai/glm-5.2" {
		t.Errorf("model = %q, want openrouter/z-ai/glm-5.2 (heavy coding escalation)", rec.Model)
	}
	runArgs := strings.Join(mock.findCall("run"), " ")
	if !strings.Contains(runArgs, "--label fleet.model=openrouter/z-ai/glm-5.2") {
		t.Errorf("run args %q missing fleet.model=openrouter/z-ai/glm-5.2", runArgs)
	}
}

// TestAgentExec_RoutesLaneDefaultModel proves `fleet agent-exec --lane
// <lane>` with no explicit model resolves the router lane default and, for
// agy, passes it as --model on argv.
func TestAgentExec_RoutesLaneDefaultModel(t *testing.T) {
	deps, out, stderr := testDeps(newMockHC(), map[string]string{"HERDR_FLEET_CONFIG": emptyCfgPath(t)}, map[string]bool{"agy": true})
	rc := Run(context.Background(), []string{
		"agent-exec", "--lane", "mechanic", "--harness", "agy", "--print-cmd",
	}, deps)
	if rc != 0 {
		t.Fatalf("got rc %d, stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(out.String(), "--model 'Gemini Hydrogen (Medium)'") && !strings.Contains(out.String(), "--model Gemini Hydrogen (Medium)") {
		t.Errorf("print-cmd output %q missing --model Gemini Hydrogen (Medium)", out.String())
	}
}

// TestCycle_CarriesRouterModelForOc proves `fleet cycle` consults the router
// for the replacement when the old terminal had no fleet.model label.
func TestCycle_CarriesRouterModelForOc(t *testing.T) {
	mock := newMockHC()
	mock.getByID["t4"] = `{"address":"t4","name":"fl1-coder-1","state":"idle","labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-w","fleet.harness":"opencode"}}`
	mock.lsJSON = `{"terminals":[{"address":"t4","name":"fl1-coder-1","state":"live"}]}`
	mock.runJSON = `{"address":"t5","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
	// XDG_STATE_HOME pins the fleet state tree: without it (and HOME) in this
	// env map, config.StateDir(getenv) resolves RELATIVE (.local/state/herdr-fleet)
	// and the forced cycle wrote lineage lin-w state into the repo tree
	// (packages/fleet/internal/cli/.local — t106 cycle-2 report §6).
	deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfgPath(t), "XDG_STATE_HOME": t.TempDir()}, map[string]bool{"hc": true, "opencode": true})
	rc := Run(context.Background(), []string{"cycle", "t4", "--force"}, deps)
	if rc != 0 {
		t.Fatalf("got rc %d, stderr=%s", rc, stderr.String())
	}
	runArgs := strings.Join(mock.findCall("run"), " ")
	if !strings.Contains(runArgs, "--label fleet.model=openrouter/deepseek/deepseek-v4.1-flash#low") {
		t.Errorf("run args %q missing router-resolved oc model label", runArgs)
	}
}
