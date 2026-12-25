package cli

// Wave 15 red-proof tests (ADR-0025 §2/§4): the operator-facing `fleet route`
// subcommand and the `fleet doctor` router row. Written FIRST against the
// unwired code; every failing assertion is recorded in
// /tmp/opencode/wave15-redproof.md before the fix ships.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// routeDeps builds Deps for fleet route tests: empty config, chosen bins on
// PATH, no terminal labels (HC_TERMINAL_ID unset).
func routeDeps(t *testing.T, env map[string]string, bins map[string]bool) (Deps, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	full := map[string]string{"HERDR_FLEET_CONFIG": emptyCfgPath(t)}
	for k, v := range env {
		full[k] = v
	}
	mock := newMockHC()
	deps, out, errOut := testDeps(mock, full, bins)
	return deps, out, errOut
}

// TestRoute_LaneDefaultResolution proves `fleet route --lane LANE` resolves
// the lane-default tier with zero LLM calls and prints the human-readable
// fields (harness, model, backend, reason).
func TestRoute_LaneDefaultResolution(t *testing.T) {
	deps, out, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{"route", "--lane", "coder"}, deps)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (stdout=%q stderr=%q)", rc, out.String(), stderr.String())
	}
	for _, want := range []string{
		"lane: coder",
		"harness: agy",
		"model: Gemini Helium (Medium)",
		"backend: rules",
		"reason: default coder tier on primary agy",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout %q missing %q", out.String(), want)
		}
	}
}

// TestRoute_TaskKeywordEscalation proves --task text escalates the tier
// through the deterministic rules backend.
func TestRoute_TaskKeywordEscalation(t *testing.T) {
	deps, out, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--task", "refactor the concurrency layer"}, deps)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(out.String(), "model: Gemini Neon (Medium)") {
		t.Errorf("stdout %q missing escalated model", out.String())
	}
}

// TestRoute_TaskFile proves --task-file feeds the task text from a file, and
// an unreadable --task-file is a usage error (exit 2, named error state).
func TestRoute_TaskFile(t *testing.T) {
	dir := t.TempDir()
	taskPath := filepath.Join(dir, "task.txt")
	if err := os.WriteFile(taskPath, []byte("refactor the concurrency layer"), 0o600); err != nil {
		t.Fatalf("write task file: %v", err)
	}
	deps, out, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--task-file", taskPath}, deps)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(out.String(), "model: Gemini Neon (Medium)") {
		t.Errorf("stdout %q missing escalated model from --task-file", out.String())
	}

	// Unreadable task file: named usage error, never a silent empty task.
	deps, _, stderr = routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
	rc = Run(context.Background(), []string{"route", "--lane", "coder", "--task-file", filepath.Join(dir, "missing.txt")}, deps)
	if rc != 2 {
		t.Fatalf("missing --task-file rc = %d, want 2", rc)
	}
	if !strings.Contains(stderr.String(), "route: error:") {
		t.Errorf("stderr %q missing named error state", stderr.String())
	}
}

// TestRoute_JSONShape proves --json emits the stable machine shape
// (router.Result per ADR-0025 §4).
func TestRoute_JSONShape(t *testing.T) {
	deps, out, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{"route", "--lane", "mechanic", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}
	var rec struct {
		Lane     string  `json:"lane"`
		Harness  string  `json:"harness"`
		Model    string  `json:"model"`
		Source   string  `json:"source"`
		Backend  string  `json:"backend"`
		Fallback bool    `json:"fallback"`
		Reason   string  `json:"reason"`
		Latency  float64 `json:"latency_ms"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("invalid json %q: %v", out.String(), err)
	}
	if rec.Lane != "mechanic" || rec.Harness != "agy" || rec.Model != "Gemini Hydrogen (Medium)" {
		t.Errorf("unexpected record: %+v", rec)
	}
	if rec.Backend != "rules" || rec.Fallback {
		t.Errorf("backend = %q fallback = %v, want rules/false", rec.Backend, rec.Fallback)
	}
	if rec.Source == "" || rec.Reason == "" {
		t.Errorf("source/reason must be non-empty: %+v", rec)
	}
}

// TestRoute_FourStates proves the named four-state error reporting:
//   - error  (usage problems)      -> exit 2
//   - absent (lane unknown)        -> exit 2
//   - unknown (config unparseable) -> exit 1
func TestRoute_FourStates(t *testing.T) {
	t.Run("missing --lane is a usage error", func(t *testing.T) {
		deps, _, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
		rc := Run(context.Background(), []string{"route"}, deps)
		if rc != 2 {
			t.Fatalf("rc = %d, want 2", rc)
		}
		if !strings.Contains(stderr.String(), "route: error: --lane is required") {
			t.Errorf("stderr %q missing named --lane error", stderr.String())
		}
	})

	t.Run("unknown option is a usage error", func(t *testing.T) {
		deps, _, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
		rc := Run(context.Background(), []string{"route", "--lane", "coder", "--bogus"}, deps)
		if rc != 2 {
			t.Fatalf("rc = %d, want 2", rc)
		}
		if !strings.Contains(stderr.String(), "route: error: unknown option --bogus") {
			t.Errorf("stderr %q missing named unknown-option error", stderr.String())
		}
	})

	t.Run("task and task-file are mutually exclusive", func(t *testing.T) {
		deps, _, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
		rc := Run(context.Background(), []string{"route", "--lane", "coder", "--task", "x", "--task-file", "y"}, deps)
		if rc != 2 {
			t.Fatalf("rc = %d, want 2", rc)
		}
		if !strings.Contains(stderr.String(), "route: error:") {
			t.Errorf("stderr %q missing named error state", stderr.String())
		}
	})

	t.Run("unknown lane is absent", func(t *testing.T) {
		deps, _, stderr := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
		rc := Run(context.Background(), []string{"route", "--lane", "bogus-lane"}, deps)
		if rc != 2 {
			t.Fatalf("rc = %d, want 2", rc)
		}
		if !strings.Contains(stderr.String(), `route: absent: unknown lane "bogus-lane"`) {
			t.Errorf("stderr %q missing named absent state", stderr.String())
		}
	})

	t.Run("unknown lane json carries the state", func(t *testing.T) {
		deps, out, _ := routeDeps(t, nil, map[string]bool{"hc": true, "agy": true})
		rc := Run(context.Background(), []string{"route", "--lane", "bogus-lane", "--json"}, deps)
		if rc != 2 {
			t.Fatalf("rc = %d, want 2", rc)
		}
		var rec struct {
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
			t.Fatalf("invalid json %q: %v", out.String(), err)
		}
		if rec.State != "absent" || !strings.Contains(rec.Error, "unknown lane") {
			t.Errorf("unexpected error record: %+v", rec)
		}
	})

	t.Run("unparseable config is unknown", func(t *testing.T) {
		// A directory as config path: open succeeds, reading fails.
		cfgDir := t.TempDir()
		deps, _, stderr := routeDeps(t, map[string]string{"HERDR_FLEET_CONFIG": cfgDir}, map[string]bool{"hc": true, "agy": true})
		rc := Run(context.Background(), []string{"route", "--lane", "coder"}, deps)
		if rc != 1 {
			t.Fatalf("rc = %d, want 1 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "route: unknown:") {
			t.Errorf("stderr %q missing named unknown state", stderr.String())
		}
	})
}

// TestRoute_HelpStatesZeroLLM proves --help states the zero-LLM boundary.
func TestRoute_HelpStatesZeroLLM(t *testing.T) {
	deps, out, _ := routeDeps(t, nil, map[string]bool{"hc": true})
	rc := Run(context.Background(), []string{"route", "--help"}, deps)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if !strings.Contains(strings.ToLower(out.String()), "zero llm") {
		t.Errorf("--help %q must state the zero-LLM boundary", out.String())
	}
}

// TestUsageListsRoute proves the top-level usage text lists the route
// subcommand.
func TestUsageListsRoute(t *testing.T) {
	mock := newMockHC()
	deps, stdout, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"--help"}, deps); rc != 0 {
		t.Fatalf("--help rc=%d", rc)
	}
	if !strings.Contains(stdout.String(), "route --lane") {
		t.Fatalf("usage missing route subcommand: %s", stdout.String())
	}
}

// TestDoctor_RouterRow proves the doctor router row: ok when the router
// resolves a sample lane and the tier table loads; broken when resolution
// fails; unknown when the config is unparseable.
func TestDoctor_RouterRow(t *testing.T) {
	t.Run("ok with a harness on PATH", func(t *testing.T) {
		stateBase := t.TempDir()
		deps, out, _ := w9DoctorDeps(t, stateBase)
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc = %d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; router: ok") {
			t.Fatalf("output %q missing ok router row", out.String())
		}
	})

	t.Run("broken when no harness resolves", func(t *testing.T) {
		cfgPath := emptyCfgPath(t)
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 1 {
			t.Fatalf("doctor rc = %d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "router: broken") {
			t.Fatalf("output %q missing broken router row", out.String())
		}
		if strings.Contains(out.String(), "; router: ok") {
			t.Fatalf("output %q must not report ok router row when broken", out.String())
		}
	})

	t.Run("unknown when config unparseable", func(t *testing.T) {
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": t.TempDir(), // a directory: unreadable config
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 1 {
			t.Fatalf("doctor rc = %d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "router: unknown") {
			t.Fatalf("output %q missing unknown router row", out.String())
		}
	})
}

// TestRouterRowState unit-proves the four-state verdict helper, including the
// absent state (router tier table yields no standard lanes) that the compiled
// binary cannot reach on its own.
func TestRouterRowState(t *testing.T) {
	allLanes := append([]string(nil), routerStandardLanes...)
	partial := allLanes[:2]
	cases := []struct {
		name        string
		cfgErr      error
		missingLans []string
		resolveErr  error
		wantState   string
		wantBroken  bool
	}{
		{"ok", nil, nil, nil, "ok", false},
		{"absent empty tier table", nil, allLanes, nil, "absent", false},
		{"broken partial tier table", nil, partial, nil, "broken", true},
		{"broken resolve failure", nil, nil, context.DeadlineExceeded, "broken", true},
		{"unknown config failure", context.DeadlineExceeded, nil, nil, "unknown", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, broken := routerRowState(tc.cfgErr, tc.missingLans, tc.resolveErr)
			if state != tc.wantState {
				t.Errorf("state = %q, want %q", state, tc.wantState)
			}
			if broken != tc.wantBroken {
				t.Errorf("broken = %v, want %v", broken, tc.wantBroken)
			}
		})
	}
}
