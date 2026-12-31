package station

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/quota"
)

func envLookup(m map[string]string) func(string) string {
	return func(k string) string {
		return m[k]
	}
}

func TestDefaultBudgetSnapshots_OpenRouterAbsentNoHTTP(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		key  string
	}{
		{name: "unset", key: ""},
		{name: "whitespace", key: "   \t\n  "},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()

			snaps := collectDefaultBudgetSnapshots(context.Background(), nil, now, envLookup(map[string]string{
				openRouterAPIKeyEnv:   tc.key,
				openRouterEndpointEnv: ts.URL,
			}))

			if got := hits.Load(); got != 0 {
				t.Fatalf("expected 0 HTTP requests when key absent, got %d", got)
			}
			orSnap, ok := snaps["opencode"]
			if !ok {
				t.Fatalf("expected opencode entry in snaps, got %+v", snaps)
			}
			if orSnap.State != quota.StateAbsent {
				t.Fatalf("opencode State=%q, want %q", orSnap.State, quota.StateAbsent)
			}
			if orSnap.BudgetState != "" {
				t.Fatalf("opencode BudgetState=%q, want empty", orSnap.BudgetState)
			}
			if _, hasAgy := snaps["agy"]; hasAgy {
				t.Fatalf("unexpected agy entry when geminiSnap is nil: %+v", snaps["agy"])
			}
		})
	}
}

func TestDefaultBudgetSnapshots_OpenRouterValidResponse(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	const secretKey = "sk-or-test-secret-do-not-leak"

	var hits atomic.Int32
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total_credits":25.0,"total_usage":7.5}}`))
	}))
	defer ts.Close()

	snaps := collectDefaultBudgetSnapshots(context.Background(), nil, now, envLookup(map[string]string{
		openRouterAPIKeyEnv:   secretKey,
		openRouterEndpointEnv: ts.URL,
	}))

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP request, got %d", got)
	}
	if gotAuth != "Bearer "+secretKey {
		t.Fatalf("Authorization header mismatch: got %q", gotAuth)
	}

	orSnap, ok := snaps["opencode"]
	if !ok {
		t.Fatalf("expected opencode entry in snaps, got %+v", snaps)
	}
	if orSnap.State != quota.StateOK {
		t.Fatalf("opencode State=%q, want %q (detail=%q)", orSnap.State, quota.StateOK, orSnap.Detail)
	}
	if orSnap.Kind != quota.BudgetKindBalance {
		t.Fatalf("opencode Kind=%q, want %q", orSnap.Kind, quota.BudgetKindBalance)
	}
	if orSnap.Currency != "USD" {
		t.Fatalf("opencode Currency=%q, want USD", orSnap.Currency)
	}
	if orSnap.RemainingAmount == nil || *orSnap.RemainingAmount != 17.5 {
		t.Fatalf("opencode RemainingAmount=%v, want 17.5", orSnap.RemainingAmount)
	}
	if orSnap.SpendCap == nil || *orSnap.SpendCap != 25.0 {
		t.Fatalf("opencode SpendCap=%v, want 25.0", orSnap.SpendCap)
	}
	if orSnap.MaxAge != quota.DefaultBudgetMaxAge {
		t.Fatalf("opencode MaxAge=%v, want %v", orSnap.MaxAge, quota.DefaultBudgetMaxAge)
	}
	if orSnap.MinBalance != nil || orSnap.RefillBalance != nil {
		t.Fatalf("expected nil thresholds when unset, got min=%v refill=%v", orSnap.MinBalance, orSnap.RefillBalance)
	}
	if orSnap.BudgetState != "" {
		t.Fatalf("expected empty BudgetState when balance thresholds unset, got %q", orSnap.BudgetState)
	}
	if strings.Contains(orSnap.Detail, secretKey) {
		t.Fatalf("secret key leaked in snapshot Detail")
	}
}

func TestDefaultBudgetSnapshots_PerProviderEnvThresholds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gemini := &quota.QuotaSnapshot{
		State:             quota.StateOK,
		GeminiMinFraction: 0.75,
		When:              now,
	}

	cases := []struct {
		name           string
		credits        string
		usage          string
		failover       string
		handback       string
		orMaxAge       string
		geminiMaxAge   string
		wantORState    string
		wantORMaxAge   time.Duration
		wantGemMaxAge  time.Duration
		wantGemState   string
	}{
		{
			name:          "exhausted openrouter and custom max ages",
			credits:       "10.0",
			usage:         "8.0",
			failover:      "2.5",
			handback:      "6.0",
			orMaxAge:      "3m",
			geminiMaxAge:  "4m",
			wantORState:   quota.BudgetStateExhausted,
			wantORMaxAge:  3 * time.Minute,
			wantGemMaxAge: 4 * time.Minute,
			wantGemState:  quota.BudgetStateOK,
		},
		{
			name:          "low hysteresis band",
			credits:       "10.0",
			usage:         "6.0",
			failover:      "2.5",
			handback:      "6.0",
			orMaxAge:      "90s",
			geminiMaxAge:  "",
			wantORState:   quota.BudgetStateLow,
			wantORMaxAge:  90 * time.Second,
			wantGemMaxAge: quota.DefaultBudgetMaxAge,
			wantGemState:  quota.BudgetStateOK,
		},
		{
			name:          "ok above refill threshold",
			credits:       "20.0",
			usage:         "5.0",
			failover:      "2.5",
			handback:      "6.0",
			orMaxAge:      "",
			geminiMaxAge:  "5m",
			wantORState:   quota.BudgetStateOK,
			wantORMaxAge:  quota.DefaultBudgetMaxAge,
			wantGemMaxAge: 5 * time.Minute,
			wantGemState:  quota.BudgetStateOK,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"total_credits":` + tc.credits + `,"total_usage":` + tc.usage + `}}`))
			}))
			defer ts.Close()

			snaps := collectDefaultBudgetSnapshots(context.Background(), gemini, now, envLookup(map[string]string{
				openRouterAPIKeyEnv:          "sk-or-test-key",
				openRouterEndpointEnv:        ts.URL,
				"BUDGET_OPENROUTER_FAILOVER": tc.failover,
				"BUDGET_OPENROUTER_HANDBACK": tc.handback,
				"BUDGET_OPENROUTER_MAX_AGE":  tc.orMaxAge,
				"BUDGET_GEMINI_MAX_AGE":      tc.geminiMaxAge,
			}))

			orSnap := snaps["opencode"]
			if orSnap.State != quota.StateOK {
				t.Fatalf("opencode State=%q, want ok", orSnap.State)
			}
			if orSnap.BudgetState != tc.wantORState {
				t.Fatalf("opencode BudgetState=%q, want %q", orSnap.BudgetState, tc.wantORState)
			}
			if orSnap.MaxAge != tc.wantORMaxAge {
				t.Fatalf("opencode MaxAge=%v, want %v", orSnap.MaxAge, tc.wantORMaxAge)
			}

			gemSnap := snaps["agy"]
			if gemSnap.State != quota.StateOK {
				t.Fatalf("agy State=%q, want ok", gemSnap.State)
			}
			if gemSnap.MaxAge != tc.wantGemMaxAge {
				t.Fatalf("agy MaxAge=%v, want %v", gemSnap.MaxAge, tc.wantGemMaxAge)
			}
			if gemSnap.BudgetState != tc.wantGemState {
				t.Fatalf("agy BudgetState=%q, want %q", gemSnap.BudgetState, tc.wantGemState)
			}
		})
	}
}
