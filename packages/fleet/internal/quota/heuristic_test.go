package quota

import "testing"

func TestParseBudgetMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want BudgetMode
	}{
		{"", BudgetModeOff},
		{"0", BudgetModeOff},
		{"off", BudgetModeOff},
		{"false", BudgetModeOff},
		{"  SHADOW ", BudgetModeShadow},
		{"shadow", BudgetModeShadow},
		{"1", BudgetModeEnforce},
		{" 1 ", BudgetModeEnforce},
		{"TRUE", BudgetModeEnforce},
		{"On", BudgetModeEnforce},
		{"unknown-mode", BudgetModeOff},
	}
	for _, c := range cases {
		if got := ParseBudgetMode(c.raw); got != c.want {
			t.Errorf("ParseBudgetMode(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestEvaluateBudgetSwitch(t *testing.T) {
	t.Parallel()

	order := []string{"opencode", "agy", "claude", "codex"}

	snap := func(provider, harness, state string, frac float64) ProviderBudgetSnapshot {
		return ProviderBudgetSnapshot{
			Provider:          provider,
			Harness:           harness,
			State:             state,
			RemainingFraction: frac,
		}
	}

	cases := []struct {
		name       string
		current    string
		mode       BudgetMode
		snaps      map[string]ProviderBudgetSnapshot
		wantMode   BudgetMode
		wantAction string
		wantTo     string
		wantFrac   float64
	}{
		{
			name:    "mode off always holds even when exhausted",
			current: "agy",
			mode:    BudgetModeOff,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateOK, 0.02),
				"opencode": snap("openrouter", "opencode", StateOK, 0.80),
			},
			wantMode:   BudgetModeOff,
			wantAction: ActionHold,
			wantTo:     "agy",
		},
		{
			name:    "missing current probe fails safe to hold",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": snap("openrouter", "opencode", StateOK, 0.80),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionHold,
			wantTo:     "agy",
		},
		{
			name:    "absent current probe fails safe to hold",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateAbsent, 0.0),
				"opencode": snap("openrouter", "opencode", StateOK, 0.80),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionHold,
			wantTo:     "agy",
		},
		{
			name:    "broken current probe fails safe to hold",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateBroken, 0.0),
				"opencode": snap("openrouter", "opencode", StateOK, 0.80),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionHold,
			wantTo:     "agy",
		},
		{
			name:    "unknown current probe fails safe to hold",
			current: "agy",
			mode:    BudgetModeShadow,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateUnknown, 0.0),
				"opencode": snap("openrouter", "opencode", StateOK, 0.80),
			},
			wantMode:   BudgetModeShadow,
			wantAction: ActionHold,
			wantTo:     "agy",
		},
		{
			name:    "healthy current holds",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateOK, 0.50),
				"opencode": snap("openrouter", "opencode", StateOK, 0.90),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionHold,
			wantTo:     "agy",
			wantFrac:   0.50,
		},
		{
			name:    "exhausted in shadow mode emits shadow_switch",
			current: "agy",
			mode:    BudgetModeShadow,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateOK, 0.10),
				"opencode": snap("openrouter", "opencode", StateOK, 0.40),
			},
			wantMode:   BudgetModeShadow,
			wantAction: ActionShadowSwitch,
			wantTo:     "opencode",
			wantFrac:   0.10,
		},
		{
			name:    "exhausted in enforce mode emits switch",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateOK, 0.05),
				"opencode": snap("openrouter", "opencode", StateOK, 0.40),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionSwitch,
			wantTo:     "opencode",
			wantFrac:   0.05,
		},
		{
			name:    "multi-rung order scan skips non-ok and below-handback candidates",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateOK, 0.04),
				"opencode": snap("openrouter", "opencode", StateBroken, 0.95),
				"claude":   snap("anthropic", "claude", StateOK, 0.15), // exactly on HandbackThreshold, not >
				"codex":    snap("openai", "codex", StateOK, 0.16),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionSwitch,
			wantTo:     "codex",
			wantFrac:   0.04,
		},
		{
			name:    "exhausted with no qualifying target holds",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      snap("gemini", "agy", StateOK, 0.03),
				"opencode": snap("openrouter", "opencode", StateAbsent, 0.90),
				"claude":   snap("anthropic", "claude", StateOK, 0.12),
				"codex":    snap("openai", "codex", StateUnknown, 0.80),
			},
			wantMode:   BudgetModeEnforce,
			wantAction: ActionHold,
			wantTo:     "agy",
			wantFrac:   0.03,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := EvaluateBudgetSwitch(order, tc.current, tc.snaps, tc.mode)
			if got.Mode != tc.wantMode {
				t.Errorf("Mode = %q, want %q", got.Mode, tc.wantMode)
			}
			if got.Action != tc.wantAction {
				t.Errorf("Action = %q, want %q (reason=%q)", got.Action, tc.wantAction, got.Reason)
			}
			if got.FromHarness != tc.current {
				t.Errorf("FromHarness = %q, want %q", got.FromHarness, tc.current)
			}
			if got.ToHarness != tc.wantTo {
				t.Errorf("ToHarness = %q, want %q", got.ToHarness, tc.wantTo)
			}
			if got.Reason == "" {
				t.Errorf("Reason must be non-empty")
			}
			if tc.wantFrac != 0 && got.RemainingFraction != tc.wantFrac {
				t.Errorf("RemainingFraction = %v, want %v", got.RemainingFraction, tc.wantFrac)
			}
		})
	}
}

func TestEvaluateBudgetSwitch_HysteresisSequence(t *testing.T) {
	t.Parallel()
	order := []string{"opencode", "agy"}
	// 0.14 -> 0.155 -> 0.14 must all hold (never trip failover at <= 0.10 edge).
	seq := []float64{0.14, 0.155, 0.14}
	for i, frac := range seq {
		snaps := map[string]ProviderBudgetSnapshot{
			"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: frac},
			"opencode": {Provider: "openrouter", Harness: "opencode", State: StateOK, RemainingFraction: 0.90},
		}
		got := EvaluateBudgetSwitch(order, "agy", snaps, BudgetModeEnforce)
		if got.Action != ActionHold {
			t.Errorf("step %d (frac=%v): Action = %q, want %q (reason=%q)", i, frac, got.Action, ActionHold, got.Reason)
		}
		if got.ToHarness != "agy" {
			t.Errorf("step %d (frac=%v): ToHarness = %q, want agy", i, frac, got.ToHarness)
		}
	}
}
