package quota

import (
	"testing"
	"time"
)

func TestSnapshotToProviderBudget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		snap       QuotaSnapshot
		wantState  string
		wantFrac   float64
		wantReset  string
		wantDetail string
	}{
		{
			name: "ok picks earliest non-empty reset across buckets",
			snap: QuotaSnapshot{
				GeminiMinFraction: 0.42,
				State:             StateOK,
				GeminiBuckets: []Bucket{
					{ID: "gemini-2.5-flash", ResetTime: "2026-01-02T00:00:00Z"},
					{ID: "gemini-2.5-pro", ResetTime: ""}, // empty entries never win
					{ID: "gemini-3-flash", ResetTime: "2026-01-01T12:00:00Z"},
				},
			},
			wantState: StateOK,
			wantFrac:  0.42,
			wantReset: "2026-01-01T12:00:00Z",
		},
		{
			name: "ok with only empty reset times yields empty reset",
			snap: QuotaSnapshot{
				GeminiMinFraction: 0.90,
				State:             StateOK,
				GeminiBuckets: []Bucket{
					{ID: "gemini-2.5-flash"},
					{ID: "gemini-2.5-pro", ResetTime: "   "},
				},
			},
			wantState: StateOK,
			wantFrac:  0.90,
			wantReset: "",
		},
		{
			name:       "absent maps state and detail, no reset",
			snap:       QuotaSnapshot{Source: "absent", State: StateAbsent, Detail: "exec: agy: executable file not found"},
			wantState:  StateAbsent,
			wantFrac:   0,
			wantReset:  "",
			wantDetail: "exec: agy: executable file not found",
		},
		{
			name:       "broken maps state and detail, no reset",
			snap:       QuotaSnapshot{Source: "agy-usage-json", State: StateBroken, Detail: "exit status 1"},
			wantState:  StateBroken,
			wantReset:  "",
			wantDetail: "exit status 1",
		},
		{
			name:       "unknown maps state, no reset",
			snap:       QuotaSnapshot{Source: "unknown", State: StateUnknown, Detail: "no gemini buckets in agy usage payload"},
			wantState:  StateUnknown,
			wantReset:  "",
			wantDetail: "no gemini buckets in agy usage payload",
		},
		{
			name:      "empty state falls back to unknown",
			snap:      QuotaSnapshot{},
			wantState: StateUnknown,
			wantReset: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SnapshotToProviderBudget(tc.snap)
			if got.Provider != "gemini" {
				t.Errorf("Provider = %q, want %q", got.Provider, "gemini")
			}
			if got.Harness != "agy" {
				t.Errorf("Harness = %q, want %q", got.Harness, "agy")
			}
			if got.State != tc.wantState {
				t.Errorf("State = %q, want %q", got.State, tc.wantState)
			}
			if got.RemainingFraction != tc.wantFrac {
				t.Errorf("RemainingFraction = %v, want %v", got.RemainingFraction, tc.wantFrac)
			}
			if got.ResetTime != tc.wantReset {
				t.Errorf("ResetTime = %q, want %q", got.ResetTime, tc.wantReset)
			}
			if got.Detail != tc.wantDetail {
				t.Errorf("Detail = %q, want %q", got.Detail, tc.wantDetail)
			}
		})
	}
}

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

func TestProviderBudgetSnapshot_Staleness(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	order := []string{"opencode", "agy", "claude"}

	t.Run("snapshot without CheckedAt or MaxAge is never stale", func(t *testing.T) {
		t.Parallel()
		if (ProviderBudgetSnapshot{State: StateOK, RemainingFraction: 0.02}).IsStale(now) {
			t.Fatal("unset CheckedAt/MaxAge must not be stale")
		}
		if (ProviderBudgetSnapshot{State: StateOK, CheckedAt: now.Add(-time.Hour)}).IsStale(now) {
			t.Fatal("unset MaxAge must not be stale")
		}
		if (ProviderBudgetSnapshot{State: StateOK, MaxAge: time.Minute}).IsStale(now) {
			t.Fatal("unset CheckedAt must not be stale")
		}
	})

	t.Run("stale current snapshot treated as unknown and never switches or defers", func(t *testing.T) {
		t.Parallel()
		snaps := map[string]ProviderBudgetSnapshot{
			"agy": {
				Provider:          "gemini",
				Harness:           "agy",
				State:             StateOK,
				RemainingFraction: 0.01,
				CheckedAt:         now.Add(-6 * time.Minute),
				MaxAge:            5 * time.Minute,
			},
			"opencode": {
				Provider:          "openrouter",
				Harness:           "opencode",
				State:             StateOK,
				RemainingFraction: 0.90,
				CheckedAt:         now.Add(-time.Minute),
				MaxAge:            5 * time.Minute,
			},
		}
		dec := EvaluateBudgetSwitchAt(order, "agy", snaps, BudgetModeEnforce, now)
		if dec.Action != ActionHold || dec.ToHarness != "agy" {
			t.Fatalf("stale current must hold, got %+v", dec)
		}
		if reason, exhausted := BudgetExhaustedReason(dec, snaps, now); exhausted {
			t.Fatalf("stale current must not report exhausted, got %q", reason)
		}
	})

	t.Run("stale fallback candidate is skipped as unknown", func(t *testing.T) {
		t.Parallel()
		snaps := map[string]ProviderBudgetSnapshot{
			"agy": {
				Provider:          "gemini",
				Harness:           "agy",
				State:             StateOK,
				RemainingFraction: 0.02,
				CheckedAt:         now.Add(-time.Minute),
				MaxAge:            5 * time.Minute,
			},
			"opencode": {
				Provider:          "openrouter",
				Harness:           "opencode",
				State:             StateOK,
				RemainingFraction: 0.95,
				CheckedAt:         now.Add(-10 * time.Minute),
				MaxAge:            5 * time.Minute,
			},
			"claude": {
				Provider:          "anthropic",
				Harness:           "claude",
				State:             StateOK,
				RemainingFraction: 0.50,
				CheckedAt:         now.Add(-time.Minute),
				MaxAge:            5 * time.Minute,
			},
		}
		dec := EvaluateBudgetSwitchAt(order, "agy", snaps, BudgetModeEnforce, now)
		if dec.Action != ActionSwitch || dec.ToHarness != "claude" {
			t.Fatalf("expected skip of stale opencode and switch to claude, got %+v", dec)
		}
	})

	t.Run("SnapshotToProviderBudget carries CheckedAt from When", func(t *testing.T) {
		t.Parallel()
		ts := now.Add(-30 * time.Second)
		got := SnapshotToProviderBudget(QuotaSnapshot{When: ts, State: StateOK, GeminiMinFraction: 0.5})
		if !got.CheckedAt.Equal(ts) {
			t.Fatalf("CheckedAt = %v, want %v", got.CheckedAt, ts)
		}
	})
}

func TestBudgetExhaustedReason(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	order := []string{"agy", "opencode"}

	exhaustedSnaps := map[string]ProviderBudgetSnapshot{
		"agy": {
			Provider:          "gemini",
			Harness:           "agy",
			State:             StateOK,
			RemainingFraction: 0.02,
			CheckedAt:         now,
			MaxAge:            5 * time.Minute,
		},
		"opencode": {
			Provider:          "openrouter",
			Harness:           "opencode",
			State:             StateOK,
			RemainingFraction: 0.05,
			CheckedAt:         now,
			MaxAge:            5 * time.Minute,
		},
	}

	if r, ok := BudgetExhaustedReason(EvaluateBudgetSwitchAt(order, "agy", exhaustedSnaps, BudgetModeOff, now), exhaustedSnaps, now); ok {
		t.Fatalf("off mode must not report exhausted, got %q", r)
	}
	if r, ok := BudgetExhaustedReason(EvaluateBudgetSwitchAt(order, "agy", exhaustedSnaps, BudgetModeShadow, now), exhaustedSnaps, now); ok {
		t.Fatalf("shadow mode must not report exhausted, got %q", r)
	}
	dec := EvaluateBudgetSwitchAt(order, "agy", exhaustedSnaps, BudgetModeEnforce, now)
	if r, ok := BudgetExhaustedReason(dec, exhaustedSnaps, now); !ok || r != "provider_budget_exhausted:gemini" {
		t.Fatalf("enforce exhausted with no fallback = (%q, %v), want (provider_budget_exhausted:gemini, true)", r, ok)
	}

	withFallback := map[string]ProviderBudgetSnapshot{
		"agy": exhaustedSnaps["agy"],
		"opencode": {
			Provider:          "openrouter",
			Harness:           "opencode",
			State:             StateOK,
			RemainingFraction: 0.80,
		},
	}
	decSwitch := EvaluateBudgetSwitchAt(order, "agy", withFallback, BudgetModeEnforce, now)
	if r, ok := BudgetExhaustedReason(decSwitch, withFallback, now); ok {
		t.Fatalf("switch decision must not report exhausted, got %q", r)
	}
}
