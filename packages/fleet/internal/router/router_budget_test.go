package router

// Red-proof tests for the ADR-0028 §3 opt-in budget heuristic wired into
// router.Resolve. Written FIRST against the unwired Resolve: every assertion
// below targets one requirement bullet, and the red run is recorded in
// /tmp/opencode/router-budget-redproof.md before the wiring ships.
//
// The heuristic is cache-fed and pure: snapshots arrive on Env, Resolve never
// probes live, and off mode must leave Result byte-identical to pre-0028
// output (omitempty budget fields blank).

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/quota"
)

// budgetSnap builds one provider budget snapshot keyed by harness.
func budgetSnap(harness, provider, state string, fraction float64) quota.ProviderBudgetSnapshot {
	return quota.ProviderBudgetSnapshot{
		Provider:          provider,
		Harness:           harness,
		State:             state,
		RemainingFraction: fraction,
	}
}

// budgetStdSnaps is the canonical fixture: agy (gemini) drained to fraction,
// opencode (openrouter) healthy at 0.80 — above the 0.15 handback edge, so
// opencode is the only eligible fallback in the canonical order.
func budgetStdSnaps(aggyFraction float64) map[string]quota.ProviderBudgetSnapshot {
	return map[string]quota.ProviderBudgetSnapshot{
		"agy":      budgetSnap("agy", "gemini", quota.StateOK, aggyFraction),
		"opencode": budgetSnap("opencode", "openrouter", quota.StateOK, 0.80),
	}
}

// budgetEnv builds a closed Env with the budget fields set; getenv keys stay
// closed unless the test passes overrides.
func budgetEnv(mode quota.BudgetMode, snaps map[string]quota.ProviderBudgetSnapshot, getenv map[string]string, available ...string) Env {
	env := testEnv(envGet(getenv), lookPathFor(available...))
	env.BudgetMode = mode
	env.BudgetSnapshots = snaps
	return env
}

// assertBlankBudgetFields pins zero behavior change: off/inactive heuristic
// leaves every omitempty budget field blank.
func assertBlankBudgetFields(t *testing.T, res Result) {
	t.Helper()
	if res.BudgetProvider != "" || res.BudgetState != "" || res.BudgetProbeState != "" || res.BudgetAction != "" {
		t.Fatalf("budget fields must stay blank when the heuristic is inactive: provider=%q state=%q probe=%q action=%q",
			res.BudgetProvider, res.BudgetState, res.BudgetProbeState, res.BudgetAction)
	}
	if strings.Contains(res.Reason, "budget") {
		t.Errorf("Reason mentions budget while the heuristic is inactive: %q", res.Reason)
	}
}

// TestResolveBudgetOffIgnoresExhaustedSnapshot proves the default: an
// explicitly off mode never acts on an exhausted snapshot — no switch, no
// fallback, no budget fields.
func TestResolveBudgetOffIgnoresExhaustedSnapshot(t *testing.T) {
	env := budgetEnv(quota.BudgetModeOff, budgetStdSnaps(0.05), nil, "agy", "opencode")

	res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Harness != "agy" {
		t.Errorf("Harness = %q, want agy (off mode must ignore the exhausted snapshot)", res.Harness)
	}
	if res.Model != "Gemini Helium (Medium)" {
		t.Errorf("Model = %q, want the agy coder default (no budget rewrite)", res.Model)
	}
	if res.Fallback {
		t.Errorf("Fallback = true, want false in off mode")
	}
	assertBlankBudgetFields(t, res)
}

// TestResolveBudgetShadowKeepsHarnessAndRecordsAction proves shadow mode:
// agy at 0.05 stays selected, but the advisory shadow_switch action and the
// snapshot fields are recorded on the result.
func TestResolveBudgetShadowKeepsHarnessAndRecordsAction(t *testing.T) {
	env := budgetEnv(quota.BudgetModeShadow, budgetStdSnaps(0.05), nil, "agy", "opencode")

	res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Harness != "agy" {
		t.Errorf("Harness = %q, want agy (shadow never mutates the choice)", res.Harness)
	}
	if res.Model != "Gemini Helium (Medium)" {
		t.Errorf("Model = %q, want the agy coder default (shadow never mutates the model)", res.Model)
	}
	if res.Fallback || res.FallbackReason != "" {
		t.Errorf("Fallback=%v FallbackReason=%q, want false/empty in shadow mode", res.Fallback, res.FallbackReason)
	}
	// Fields describe the SELECTED (pre-switch) harness snapshot.
	if res.BudgetProvider != "gemini" {
		t.Errorf("BudgetProvider = %q, want gemini", res.BudgetProvider)
	}
	if res.BudgetProbeState != quota.StateOK {
		t.Errorf("BudgetProbeState = %q, want ok", res.BudgetProbeState)
	}
	if res.BudgetState != "exhausted" {
		t.Errorf("BudgetState = %q, want exhausted at fraction 0.05", res.BudgetState)
	}
	if res.BudgetAction != quota.ActionShadowSwitch {
		t.Errorf("BudgetAction = %q, want shadow_switch", res.BudgetAction)
	}
	if !strings.Contains(res.Reason, "shadow recommendation opencode") {
		t.Errorf("Reason = %q, want the shadow recommendation hint for opencode", res.Reason)
	}
}

// TestResolveBudgetEnforceSwitchesLowLevels proves enforce mode switches the
// non-explicit levels (3 config, 4 env, 5 router, 6 HARNESS_ORDER fallback)
// from an exhausted agy (0.05) to a healthy opencode (0.80), marking the
// result as a fallback with the heuristic's reason. Level 6 is reached via a
// loopback classifier naming claude (off PATH) so the order rung lands on agy
// first — a rules-selected agy returns at level 5 before level 6 can run.
func TestResolveBudgetEnforceSwitchesLowLevels(t *testing.T) {
	wantModel := ocFlashModel + "#low"
	wantSwitchReason := "current exhausted; switching to opencode"

	cases := []struct {
		name       string
		setup      func(t *testing.T) (Request, Env)
		wantSource string
	}{
		{
			name:       "level 3 config harness",
			wantSource: SourceConfig,
			setup: func(t *testing.T) (Request, Env) {
				env := budgetEnv(quota.BudgetModeEnforce, budgetStdSnaps(0.05), nil, "agy", "opencode")
				env.ConfigPath = writeConfig(t, "LANE_CODER_HARNESS=agy")
				return Request{Lane: "coder"}, env
			},
		},
		{
			name:       "level 4 env harness",
			wantSource: SourceEnv,
			setup: func(t *testing.T) (Request, Env) {
				env := budgetEnv(quota.BudgetModeEnforce, budgetStdSnaps(0.05), map[string]string{"HERDR_HARNESS": "agy"}, "agy", "opencode")
				return Request{Lane: "coder"}, env
			},
		},
		{
			name:       "level 5 router rules",
			wantSource: SourceRouter,
			setup: func(t *testing.T) (Request, Env) {
				return Request{Lane: "coder"}, budgetEnv(quota.BudgetModeEnforce, budgetStdSnaps(0.05), nil, "agy", "opencode")
			},
		},
		{
			name:       "level 6 harness_order fallback",
			wantSource: SourceFallback,
			setup: func(t *testing.T) (Request, Env) {
				env := budgetEnv(quota.BudgetModeEnforce, budgetStdSnaps(0.05), map[string]string{"FLEET_ROUTER_LOCAL_URL": "http://127.0.0.1:1"}, "agy", "opencode")
				env.ConfigPath = writeConfig(t, "HARNESS_ORDER=agy opencode")
				env.HTTPClient = &http.Client{Transport: &countingTransport{handler: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, `{"harness":"claude","model":"claude-model","confidence":1.0,"reason":"local says claude"}`)
				}}}
				return Request{Lane: "coder"}, env
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, env := tc.setup(t)
			res, err := Resolve(context.Background(), req, env)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.Source != tc.wantSource {
				t.Errorf("Source = %q, want %q (case must exercise its own level)", res.Source, tc.wantSource)
			}
			if res.Harness != "opencode" {
				t.Errorf("Harness = %q, want opencode (enforce switch from exhausted agy)", res.Harness)
			}
			if res.Model != wantModel {
				t.Errorf("Model = %q, want %q (model re-resolved for the switched harness)", res.Model, wantModel)
			}
			if !res.Fallback {
				t.Errorf("Fallback = false, want true after a budget switch")
			}
			if res.FallbackReason != wantSwitchReason {
				t.Errorf("FallbackReason = %q, want %q", res.FallbackReason, wantSwitchReason)
			}
			if res.BudgetAction != quota.ActionSwitch {
				t.Errorf("BudgetAction = %q, want switch", res.BudgetAction)
			}
			// Budget fields describe the FROM harness (selected pre-switch).
			if res.BudgetProvider != "gemini" || res.BudgetProbeState != quota.StateOK || res.BudgetState != "exhausted" {
				t.Errorf("budget fields = (%q, %q, %q), want (gemini, ok, exhausted) from the from-harness snapshot",
					res.BudgetProvider, res.BudgetProbeState, res.BudgetState)
			}
		})
	}
}

// TestResolveBudgetEnforceNeverOverridesFlagOrLabel proves levels 1-2 always
// win: an explicit --harness flag or fleet.harness label on the exhausted
// harness is kept, with the switch recorded as a non-fatal warning instead.
func TestResolveBudgetEnforceNeverOverridesFlagOrLabel(t *testing.T) {
	cases := []struct {
		name   string
		req    Request
		labels map[string]string
	}{
		{name: "level 1 flag wins", req: Request{Lane: "coder", Harness: "agy"}},
		{name: "level 2 label wins", req: Request{Lane: "coder"}, labels: map[string]string{"fleet.lane": "coder", "fleet.harness": "agy"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := budgetEnv(quota.BudgetModeEnforce, budgetStdSnaps(0.05), nil, "agy", "opencode")
			env.Labels = tc.labels

			res, err := Resolve(context.Background(), tc.req, env)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.Harness != "agy" {
				t.Errorf("Harness = %q, want agy (explicit choice must win over the budget switch)", res.Harness)
			}
			if res.Model != "Gemini Helium (Medium)" {
				t.Errorf("Model = %q, want the agy coder default (explicit choice must win)", res.Model)
			}
			if res.Fallback || res.FallbackReason != "" {
				t.Errorf("Fallback=%v FallbackReason=%q, want false/empty when the explicit choice wins", res.Fallback, res.FallbackReason)
			}
			if res.BudgetAction != quota.ActionSwitch {
				t.Errorf("BudgetAction = %q, want switch (recorded, not applied)", res.BudgetAction)
			}
			if !strings.Contains(res.Reason, "budget warning") {
				t.Errorf("Reason = %q, want a budget warning appended", res.Reason)
			}
			if res.BudgetProvider != "gemini" || res.BudgetProbeState != quota.StateOK || res.BudgetState != "exhausted" {
				t.Errorf("budget fields = (%q, %q, %q), want the exhausted agy snapshot recorded",
					res.BudgetProvider, res.BudgetProbeState, res.BudgetState)
			}
		})
	}
}

// TestResolveBudgetNonOKProbeDoesNotSwitch proves the safe default on
// non-ok probes: absent, broken, and unknown never trigger a switch, and the
// fraction-derived budget state stays blank (a diagnostic must separate
// absent from ok).
func TestResolveBudgetNonOKProbeDoesNotSwitch(t *testing.T) {
	for _, state := range []string{quota.StateAbsent, quota.StateBroken, quota.StateUnknown} {
		t.Run(state, func(t *testing.T) {
			snaps := budgetStdSnaps(0.05)
			snaps["agy"] = budgetSnap("agy", "gemini", state, 0.05)
			env := budgetEnv(quota.BudgetModeEnforce, snaps, nil, "agy", "opencode")

			res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.Harness != "agy" {
				t.Errorf("Harness = %q, want agy (a %s probe never triggers a switch)", res.Harness, state)
			}
			if res.Model != "Gemini Helium (Medium)" {
				t.Errorf("Model = %q, want the agy coder default", res.Model)
			}
			if res.Fallback {
				t.Errorf("Fallback = true on a %s probe", state)
			}
			if res.BudgetProvider != "gemini" {
				t.Errorf("BudgetProvider = %q, want gemini", res.BudgetProvider)
			}
			if res.BudgetProbeState != state {
				t.Errorf("BudgetProbeState = %q, want %q", res.BudgetProbeState, state)
			}
			if res.BudgetState != "" {
				t.Errorf("BudgetState = %q, want blank for a non-ok probe", res.BudgetState)
			}
			if res.BudgetAction != "" {
				t.Errorf("BudgetAction = %q, want blank (no actionable decision)", res.BudgetAction)
			}
		})
	}
}

// TestResolveBudgetHysteresisBandHolds proves the hysteresis band: agy at
// 0.12 sits in (0.10, 0.15], so enforce mode holds on agy and records the
// low state without switching.
func TestResolveBudgetHysteresisBandHolds(t *testing.T) {
	env := budgetEnv(quota.BudgetModeEnforce, budgetStdSnaps(0.12), nil, "agy", "opencode")

	res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Harness != "agy" {
		t.Errorf("Harness = %q, want agy (hysteresis band holds)", res.Harness)
	}
	if res.Model != "Gemini Helium (Medium)" {
		t.Errorf("Model = %q, want the agy coder default", res.Model)
	}
	if res.Fallback {
		t.Errorf("Fallback = true inside the hysteresis band")
	}
	if res.BudgetProvider != "gemini" || res.BudgetProbeState != quota.StateOK {
		t.Errorf("budget fields = (%q, %q), want (gemini, ok)", res.BudgetProvider, res.BudgetProbeState)
	}
	if res.BudgetState != "low" {
		t.Errorf("BudgetState = %q, want low at fraction 0.12", res.BudgetState)
	}
	if res.BudgetAction != "" {
		t.Errorf("BudgetAction = %q, want blank (hold inside the band)", res.BudgetAction)
	}
}

// TestResolveBudgetModeDefaultsFromEnv pins the opt-in contract on Env: a
// zero BudgetMode parses BUDGET_AWARE_HEURISTIC (unset means off), and an
// empty snapshot map disables the heuristic even in shadow mode.
func TestResolveBudgetModeDefaultsFromEnv(t *testing.T) {
	t.Run("unset var defaults to off", func(t *testing.T) {
		env := budgetEnv("", budgetStdSnaps(0.05), nil, "agy", "opencode")
		res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Harness != "agy" {
			t.Errorf("Harness = %q, want agy", res.Harness)
		}
		assertBlankBudgetFields(t, res)
	})

	t.Run("empty mode parses BUDGET_AWARE_HEURISTIC=shadow", func(t *testing.T) {
		env := budgetEnv("", budgetStdSnaps(0.05), map[string]string{"BUDGET_AWARE_HEURISTIC": "shadow"}, "agy", "opencode")
		res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Harness != "agy" {
			t.Errorf("Harness = %q, want agy (shadow keeps the choice)", res.Harness)
		}
		if res.BudgetAction != quota.ActionShadowSwitch {
			t.Errorf("BudgetAction = %q, want shadow_switch via env-parsed mode", res.BudgetAction)
		}
		if res.BudgetState != "exhausted" {
			t.Errorf("BudgetState = %q, want exhausted", res.BudgetState)
		}
	})

	t.Run("empty snapshots disable even in shadow", func(t *testing.T) {
		env := budgetEnv(quota.BudgetModeShadow, nil, nil, "agy", "opencode")
		res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Harness != "agy" {
			t.Errorf("Harness = %q, want agy", res.Harness)
		}
		assertBlankBudgetFields(t, res)
	})
}
