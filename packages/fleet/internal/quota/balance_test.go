package quota

import (
	"encoding/json"
	"testing"
	"time"
)

func floatPtr(v float64) *float64 { return &v }

func TestProviderForHarnessModel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		harness string
		model   string
		want    string
	}{
		{name: "agy default", harness: "agy", model: "", want: "gemini"},
		{name: "agy with gemini model", harness: "agy", model: "gemini-2.5-pro", want: "gemini"},
		{name: "agy stays gemini even with 3p model name", harness: "agy", model: "claude-sonnet-4", want: "gemini"},
		{name: "gemini alias", harness: "GEMINI", model: "", want: "gemini"},
		{name: "claude default", harness: "claude", model: "", want: "anthropic"},
		{name: "claude with model", harness: "claude", model: "claude-sonnet-4", want: "anthropic"},
		{name: "codex default", harness: "codex", model: "", want: "openai"},
		{name: "codex with gpt model", harness: "codex", model: "gpt-5", want: "openai"},
		{name: "opencode default", harness: "opencode", model: "", want: "openrouter"},
		{name: "opencode openrouter prefix", harness: "opencode", model: "openrouter/deepseek/deepseek-v4.1-flash", want: "openrouter"},
		{name: "opencode openrouter wrapped anthropic", harness: "opencode", model: "openrouter/anthropic/claude-sonnet-4", want: "openrouter"},
		{name: "opencode direct anthropic prefix", harness: "opencode", model: "anthropic/claude-sonnet-4", want: "anthropic"},
		{name: "opencode direct openai prefix", harness: "opencode", model: "openai/gpt-4.1", want: "openai"},
		{name: "opencode direct google prefix", harness: "opencode", model: "google/gemini-2.5-pro", want: "gemini"},
		{name: "opencode unrecognized model falls back to openrouter", harness: "opencode", model: "local/custom", want: "openrouter"},
		{name: "empty harness with claude model", harness: "", model: "claude-3-7-sonnet", want: "anthropic"},
		{name: "empty harness with o3 model", harness: "", model: "o3-mini", want: "openai"},
		{name: "empty harness with gemini model", harness: "", model: "gemini-2.5-flash", want: "gemini"},
		{name: "unknown harness and empty model", harness: "unknown", model: "", want: ""},
		{name: "both empty", harness: "  ", model: "  ", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ProviderForHarnessModel(tc.harness, tc.model); got != tc.want {
				t.Errorf("ProviderForHarnessModel(%q, %q) = %q, want %q", tc.harness, tc.model, got, tc.want)
			}
		})
	}
}

func TestBalanceSnapshot_ComputeBudgetState(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		snap ProviderBudgetSnapshot
		want string
	}{
		{
			name: "exhausted below min_balance",
			snap: ProviderBudgetSnapshot{
				Provider:        "openrouter",
				Harness:         "opencode",
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(2.50),
				SpendCap:        floatPtr(50.00),
				Currency:        "USD",
				PeriodReset:     "2027-01-01T00:00:00Z",
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
				CheckedAt:       now,
				MaxAge:          2 * time.Minute,
			},
			want: BudgetStateExhausted,
		},
		{
			name: "exhausted exactly at min_balance edge",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(5.00),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
			},
			want: BudgetStateExhausted,
		},
		{
			name: "zero remaining with zero min_balance is exhausted",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(0),
				MinBalance:      floatPtr(0),
				RefillBalance:   floatPtr(5.00),
			},
			want: BudgetStateExhausted,
		},
		{
			name: "low in hysteresis band between min and refill",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(7.50),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
			},
			want: BudgetStateLow,
		},
		{
			name: "low exactly at refill_balance edge",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(10.00),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
			},
			want: BudgetStateLow,
		},
		{
			name: "ok strictly above refill_balance",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(10.01),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
			},
			want: BudgetStateOK,
		},
		{
			name: "unset thresholds never report ok or exhausted",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(0.01),
			},
			want: "",
		},
		{
			name: "unset refill_balance never reports ok or exhausted",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(0.01),
				MinBalance:      floatPtr(5.00),
			},
			want: "",
		},
		{
			name: "unset remaining_amount never reports ok or exhausted",
			snap: ProviderBudgetSnapshot{
				Kind:          BudgetKindBalance,
				State:         StateOK,
				MinBalance:    floatPtr(5.00),
				RefillBalance: floatPtr(10.00),
			},
			want: "",
		},
		{
			name: "stale balance snapshot returns empty budget state",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateOK,
				RemainingAmount: floatPtr(0.50),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
				CheckedAt:       now.Add(-3 * time.Minute),
				MaxAge:          2 * time.Minute,
			},
			want: "",
		},
		{
			name: "broken balance snapshot returns empty budget state",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateBroken,
				RemainingAmount: floatPtr(0.00),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
			},
			want: "",
		},
		{
			name: "absent balance snapshot returns empty budget state",
			snap: ProviderBudgetSnapshot{
				Kind:            BudgetKindBalance,
				State:           StateAbsent,
				RemainingAmount: floatPtr(0.00),
				MinBalance:      floatPtr(5.00),
				RefillBalance:   floatPtr(10.00),
			},
			want: "",
		},
		{
			name: "percent kind default ok",
			snap: ProviderBudgetSnapshot{
				State:             StateOK,
				RemainingFraction: 0.50,
			},
			want: BudgetStateOK,
		},
		{
			name: "percent kind default low",
			snap: ProviderBudgetSnapshot{
				State:             StateOK,
				RemainingFraction: 0.12,
			},
			want: BudgetStateLow,
		},
		{
			name: "percent kind default exhausted",
			snap: ProviderBudgetSnapshot{
				State:             StateOK,
				RemainingFraction: 0.10,
			},
			want: BudgetStateExhausted,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.snap.ComputeBudgetState(now); got != tc.want {
				t.Errorf("ComputeBudgetState() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEvaluateBudgetSwitchAt_BalanceHysteresisAndStaleness(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	order := []string{"opencode", "agy", "claude"}

	balSnap := func(harness, provider, state string, amt, minB, refillB float64, checkedAt time.Time) ProviderBudgetSnapshot {
		return ProviderBudgetSnapshot{
			Provider:        provider,
			Harness:         harness,
			Kind:            BudgetKindBalance,
			State:           state,
			RemainingAmount: floatPtr(amt),
			SpendCap:        floatPtr(100),
			Currency:        "USD",
			PeriodReset:     "2027-01-01T00:00:00Z",
			MinBalance:      floatPtr(minB),
			RefillBalance:   floatPtr(refillB),
			CheckedAt:       checkedAt,
			MaxAge:          2 * time.Minute,
		}
	}

	cases := []struct {
		name          string
		current       string
		mode          BudgetMode
		snaps         map[string]ProviderBudgetSnapshot
		wantAction    string
		wantTo        string
		wantExhausted bool
		wantReason    string
	}{
		{
			name:    "exhausted balance switches to healthy percent fallback",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": balSnap("opencode", "openrouter", StateOK, 4.00, 5.00, 10.00, now),
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.60, CheckedAt: now, MaxAge: 2 * time.Minute},
			},
			wantAction: ActionSwitch,
			wantTo:     "agy",
		},
		{
			name:    "exhausted balance skips low balance fallback and picks healthy fallback",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": balSnap("opencode", "openrouter", StateOK, 5.00, 5.00, 10.00, now),
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.14, CheckedAt: now, MaxAge: 2 * time.Minute},
				"claude":   balSnap("claude", "anthropic", StateOK, 12.00, 5.00, 10.00, now),
			},
			wantAction: ActionSwitch,
			wantTo:     "claude",
		},
		{
			name:    "balance in hysteresis band holds",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": balSnap("opencode", "openrouter", StateOK, 7.50, 5.00, 10.00, now),
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.90, CheckedAt: now, MaxAge: 2 * time.Minute},
			},
			wantAction: ActionHold,
			wantTo:     "opencode",
		},
		{
			name:    "balance at refill edge still holds (must exceed refill_balance)",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": balSnap("opencode", "openrouter", StateOK, 10.00, 5.00, 10.00, now),
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.90, CheckedAt: now, MaxAge: 2 * time.Minute},
			},
			wantAction: ActionHold,
			wantTo:     "opencode",
		},
		{
			name:    "exhausted balance with no qualifying fallback reports exhausted reason",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": balSnap("opencode", "openrouter", StateOK, 1.00, 5.00, 10.00, now),
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.10, CheckedAt: now, MaxAge: 2 * time.Minute},
				"claude":   balSnap("claude", "anthropic", StateOK, 9.00, 5.00, 10.00, now),
			},
			wantAction:    ActionHold,
			wantTo:        "opencode",
			wantExhausted: true,
			wantReason:    "provider_budget_exhausted:openrouter",
		},
		{
			name:    "stale balance snapshot holds and does not report exhausted",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": balSnap("opencode", "openrouter", StateOK, 0.50, 5.00, 10.00, now.Add(-5*time.Minute)),
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.90, CheckedAt: now, MaxAge: 2 * time.Minute},
			},
			wantAction: ActionHold,
			wantTo:     "opencode",
		},
		{
			name:    "unset balance thresholds hold and do not report exhausted",
			current: "opencode",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"opencode": {
					Provider:        "openrouter",
					Harness:         "opencode",
					Kind:            BudgetKindBalance,
					State:           StateOK,
					RemainingAmount: floatPtr(0.50),
					CheckedAt:       now,
					MaxAge:          2 * time.Minute,
				},
				"agy": {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.90, CheckedAt: now, MaxAge: 2 * time.Minute},
			},
			wantAction: ActionHold,
			wantTo:     "opencode",
		},
		{
			name:    "stale balance fallback is skipped",
			current: "agy",
			mode:    BudgetModeEnforce,
			snaps: map[string]ProviderBudgetSnapshot{
				"agy":      {Provider: "gemini", Harness: "agy", State: StateOK, RemainingFraction: 0.05, CheckedAt: now, MaxAge: 2 * time.Minute},
				"opencode": balSnap("opencode", "openrouter", StateOK, 50.00, 5.00, 10.00, now.Add(-5*time.Minute)),
				"claude":   balSnap("claude", "anthropic", StateOK, 20.00, 5.00, 10.00, now),
			},
			wantAction: ActionSwitch,
			wantTo:     "claude",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dec := EvaluateBudgetSwitchAt(order, tc.current, tc.snaps, tc.mode, now)
			if dec.Action != tc.wantAction || dec.ToHarness != tc.wantTo {
				t.Fatalf("decision = (%s -> %s), want (%s -> %s) (reason=%q)", dec.Action, dec.ToHarness, tc.wantAction, tc.wantTo, dec.Reason)
			}
			gotReason, gotExhausted := BudgetExhaustedReason(dec, tc.snaps, now)
			if gotExhausted != tc.wantExhausted || gotReason != tc.wantReason {
				t.Fatalf("BudgetExhaustedReason = (%q, %v), want (%q, %v)", gotReason, gotExhausted, tc.wantReason, tc.wantExhausted)
			}
		})
	}
}

func TestProviderBudgetSnapshot_JSONBackwardCompat(t *testing.T) {
	t.Parallel()

	percentSnap := ProviderBudgetSnapshot{
		Provider:          "gemini",
		Harness:           "agy",
		State:             StateOK,
		RemainingFraction: 0.42,
	}
	b, err := json.Marshal(percentSnap)
	if err != nil {
		t.Fatalf("marshal percent: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("unmarshal percent: %v", err)
	}
	for _, omitted := range []string{"kind", "budget_state", "remaining_amount", "spend_cap", "currency", "period_reset", "min_balance", "refill_balance"} {
		if _, exists := raw[omitted]; exists {
			t.Errorf("percent snapshot JSON unexpectedly included %q: %s", omitted, b)
		}
	}

	balanceSnap := ProviderBudgetSnapshot{
		Provider:        "openrouter",
		Harness:         "opencode",
		Kind:            BudgetKindBalance,
		State:           StateOK,
		BudgetState:     BudgetStateLow,
		RemainingAmount: floatPtr(7.25),
		SpendCap:        floatPtr(50.00),
		Currency:        "USD",
		PeriodReset:     "2027-01-01T00:00:00Z",
		MinBalance:      floatPtr(5.00),
		RefillBalance:   floatPtr(10.00),
	}
	bb, err := json.Marshal(balanceSnap)
	if err != nil {
		t.Fatalf("marshal balance: %v", err)
	}
	var roundtrip ProviderBudgetSnapshot
	if err := json.Unmarshal(bb, &roundtrip); err != nil {
		t.Fatalf("unmarshal balance: %v", err)
	}
	if roundtrip.Kind != BudgetKindBalance || roundtrip.BudgetState != BudgetStateLow ||
		roundtrip.Currency != "USD" || roundtrip.PeriodReset != "2027-01-01T00:00:00Z" ||
		roundtrip.RemainingAmount == nil || *roundtrip.RemainingAmount != 7.25 ||
		roundtrip.SpendCap == nil || *roundtrip.SpendCap != 50.00 ||
		roundtrip.MinBalance == nil || *roundtrip.MinBalance != 5.00 ||
		roundtrip.RefillBalance == nil || *roundtrip.RefillBalance != 10.00 {
		t.Fatalf("balance roundtrip mismatch: %+v", roundtrip)
	}
}
