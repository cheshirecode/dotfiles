package quota

import (
	"testing"
	"time"
)

func mapGetenv(env map[string]string) func(string) string {
	return func(k string) string {
		if env == nil {
			return ""
		}
		return env[k]
	}
}

func floatPtrEq(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func ptrFloat(v float64) *float64 {
	return &v
}

func TestProviderBudgetConfigFromEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider string
		env      map[string]string
		nilEnv   bool
		want     ProviderBudgetConfig
	}{
		{
			name:     "gemini defaults with empty env",
			provider: "gemini",
			env:      map[string]string{},
			want: ProviderBudgetConfig{
				Provider: "gemini",
				Failover: ptrFloat(FailoverThreshold),
				Handback: ptrFloat(HandbackThreshold),
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "gemini defaults with nil getenv",
			provider: "gemini",
			nilEnv:   true,
			want: ProviderBudgetConfig{
				Provider: "gemini",
				Failover: ptrFloat(FailoverThreshold),
				Handback: ptrFloat(HandbackThreshold),
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "openrouter defaults leave thresholds unset",
			provider: "openrouter",
			env:      map[string]string{},
			want: ProviderBudgetConfig{
				Provider: "openrouter",
				Failover: nil,
				Handback: nil,
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "empty provider returns safe defaults without reading env",
			provider: "   ",
			env: map[string]string{
				"BUDGET__FAILOVER": "0.2",
				"BUDGET__MAX_AGE":  "5m",
			},
			want: ProviderBudgetConfig{
				Provider: "",
				Failover: nil,
				Handback: nil,
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "valid gemini overrides with mixed case and whitespace",
			provider: " Gemini ",
			env: map[string]string{
				"BUDGET_GEMINI_FAILOVER": " 0.20 ",
				"BUDGET_GEMINI_HANDBACK": "0.35",
				"BUDGET_GEMINI_MAX_AGE":  "90s",
			},
			want: ProviderBudgetConfig{
				Provider: "gemini",
				Failover: ptrFloat(0.20),
				Handback: ptrFloat(0.35),
				MaxAge:   90 * time.Second,
			},
		},
		{
			name:     "valid openrouter balance overrides",
			provider: "openrouter",
			env: map[string]string{
				"BUDGET_OPENROUTER_FAILOVER": "2.5",
				"BUDGET_OPENROUTER_HANDBACK": "10.0",
				"BUDGET_OPENROUTER_MAX_AGE":  "3m",
			},
			want: ProviderBudgetConfig{
				Provider: "openrouter",
				Failover: ptrFloat(2.5),
				Handback: ptrFloat(10.0),
				MaxAge:   3 * time.Minute,
			},
		},
		{
			name:     "provider token normalization collapses separators",
			provider: "Open-Router.ai",
			env: map[string]string{
				"BUDGET_OPEN_ROUTER_AI_FAILOVER": "1.25",
				"BUDGET_OPEN_ROUTER_AI_HANDBACK": "5",
				"BUDGET_OPEN_ROUTER_AI_MAX_AGE":  "45s",
			},
			want: ProviderBudgetConfig{
				Provider: "open-router.ai",
				Failover: ptrFloat(1.25),
				Handback: ptrFloat(5),
				MaxAge:   45 * time.Second,
			},
		},
		{
			name:     "invalid values fall back to gemini defaults",
			provider: "gemini",
			env: map[string]string{
				"BUDGET_GEMINI_FAILOVER": "not-a-number",
				"BUDGET_GEMINI_HANDBACK": "NaN",
				"BUDGET_GEMINI_MAX_AGE":  "soon",
			},
			want: ProviderBudgetConfig{
				Provider: "gemini",
				Failover: ptrFloat(FailoverThreshold),
				Handback: ptrFloat(HandbackThreshold),
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "negative inf and out-of-range percent values ignored",
			provider: "gemini",
			env: map[string]string{
				"BUDGET_GEMINI_FAILOVER": "-0.1",
				"BUDGET_GEMINI_HANDBACK": "1.5",
				"BUDGET_GEMINI_MAX_AGE":  "-10s",
			},
			want: ProviderBudgetConfig{
				Provider: "gemini",
				Failover: ptrFloat(FailoverThreshold),
				Handback: ptrFloat(HandbackThreshold),
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "zero duration max age ignored",
			provider: "openrouter",
			env: map[string]string{
				"BUDGET_OPENROUTER_FAILOVER": "Inf",
				"BUDGET_OPENROUTER_HANDBACK": "-1",
				"BUDGET_OPENROUTER_MAX_AGE":  "0s",
			},
			want: ProviderBudgetConfig{
				Provider: "openrouter",
				Failover: nil,
				Handback: nil,
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "inverted hysteresis edges revert gemini to defaults",
			provider: "gemini",
			env: map[string]string{
				"BUDGET_GEMINI_FAILOVER": "0.40",
				"BUDGET_GEMINI_HANDBACK": "0.20",
			},
			want: ProviderBudgetConfig{
				Provider: "gemini",
				Failover: ptrFloat(FailoverThreshold),
				Handback: ptrFloat(HandbackThreshold),
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "inverted hysteresis edges revert balance provider to unset",
			provider: "openrouter",
			env: map[string]string{
				"BUDGET_OPENROUTER_FAILOVER": "20",
				"BUDGET_OPENROUTER_HANDBACK": "5",
			},
			want: ProviderBudgetConfig{
				Provider: "openrouter",
				Failover: nil,
				Handback: nil,
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "equal failover and handback allowed",
			provider: "openrouter",
			env: map[string]string{
				"BUDGET_OPENROUTER_FAILOVER": "0",
				"BUDGET_OPENROUTER_HANDBACK": "0",
			},
			want: ProviderBudgetConfig{
				Provider: "openrouter",
				Failover: ptrFloat(0),
				Handback: ptrFloat(0),
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
		{
			name:     "multi-provider isolation ignores sibling env keys",
			provider: "anthropic",
			env: map[string]string{
				"BUDGET_GEMINI_FAILOVER":     "0.25",
				"BUDGET_GEMINI_HANDBACK":     "0.50",
				"BUDGET_GEMINI_MAX_AGE":      "4m",
				"BUDGET_OPENROUTER_FAILOVER": "3",
				"BUDGET_OPENROUTER_HANDBACK": "8",
				"BUDGET_OPENROUTER_MAX_AGE":  "10m",
			},
			want: ProviderBudgetConfig{
				Provider: "anthropic",
				Failover: nil,
				Handback: nil,
				MaxAge:   DefaultBudgetMaxAge,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var getenv func(string) string
			if !tc.nilEnv {
				getenv = mapGetenv(tc.env)
			}
			got := ProviderBudgetConfigFromEnv(tc.provider, getenv)
			if got.Provider != tc.want.Provider {
				t.Errorf("Provider = %q, want %q", got.Provider, tc.want.Provider)
			}
			if !floatPtrEq(got.Failover, tc.want.Failover) {
				t.Errorf("Failover = %v, want %v", formatOptFloat(got.Failover), formatOptFloat(tc.want.Failover))
			}
			if !floatPtrEq(got.Handback, tc.want.Handback) {
				t.Errorf("Handback = %v, want %v", formatOptFloat(got.Handback), formatOptFloat(tc.want.Handback))
			}
			if got.MaxAge != tc.want.MaxAge {
				t.Errorf("MaxAge = %v, want %v", got.MaxAge, tc.want.MaxAge)
			}
		})
	}
}

func formatOptFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
