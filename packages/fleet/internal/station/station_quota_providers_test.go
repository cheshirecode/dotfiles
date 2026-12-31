package station

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestQuotaEndpoint_ProviderBudgetSnapshots(t *testing.T) {
	t.Parallel()

	t.Run("omits provider_budget_snapshots when absent", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   t.TempDir(),
			HC:         hc.New(&fakeRunner{}),
		})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /quota status=%d body=%s", rec.Code, rec.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw: %v (body=%s)", err, rec.Body.String())
		}
		if _, exists := raw["provider_budget_snapshots"]; exists {
			t.Fatalf("expected provider_budget_snapshots omitted when absent, got body=%s", rec.Body.String())
		}
		var resp QuotaResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
		}
		if len(resp.ProviderBudgetSnapshots) != 0 {
			t.Fatalf("expected empty ProviderBudgetSnapshots, got %+v", resp.ProviderBudgetSnapshots)
		}
	})

	t.Run("returns cached OpenRouter and Gemini snapshots without leaking API key", func(t *testing.T) {
		t.Parallel()
		const secretKey = "sk-or-test-f6-secret-never-leak"
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"total_credits":20.0,"total_usage":5.5}}`))
		}))
		defer ts.Close()

		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   t.TempDir(),
			HC:         hc.New(&fakeRunner{}),
			Options: ServerOptions{
				Now: func() time.Time { return now },
				Getenv: func(k string) string {
					switch k {
					case openRouterAPIKeyEnv:
						return secretKey
					case openRouterEndpointEnv:
						return ts.URL
					default:
						return ""
					}
				},
			},
		})

		gemini := &quota.QuotaSnapshot{
			State:             quota.StateOK,
			GeminiMinFraction: 0.65,
			Source:            "agy-usage-json",
			When:              now,
		}
		_ = srv.defaultBudgetSnapshots(context.Background(), gemini, now)

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /quota status=%d body=%s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, secretKey) {
			t.Fatalf("API key leaked in GET /quota response body")
		}
		var resp QuotaResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, body)
		}
		orSnap, ok := resp.ProviderBudgetSnapshots["opencode"]
		if !ok {
			t.Fatalf("expected opencode snapshot in ProviderBudgetSnapshots, got %+v", resp.ProviderBudgetSnapshots)
		}
		if orSnap.Provider != "openrouter" || orSnap.State != quota.StateOK {
			t.Fatalf("unexpected opencode snapshot: %+v", orSnap)
		}
		if orSnap.RemainingAmount == nil || *orSnap.RemainingAmount != 14.5 {
			t.Fatalf("expected opencode remaining_amount=14.5, got %v", orSnap.RemainingAmount)
		}
		gemSnap, ok := resp.ProviderBudgetSnapshots["agy"]
		if !ok {
			t.Fatalf("expected agy snapshot in ProviderBudgetSnapshots, got %+v", resp.ProviderBudgetSnapshots)
		}
		if gemSnap.Provider != "gemini" || gemSnap.State != quota.StateOK || gemSnap.RemainingFraction != 0.65 {
			t.Fatalf("unexpected agy snapshot: %+v", gemSnap)
		}

		// Mutating the returned map must not mutate server state.
		resp.ProviderBudgetSnapshots["injected"] = quota.ProviderBudgetSnapshot{Provider: "fake"}
		resp2 := srv.quotaResponse()
		if _, leaked := resp2.ProviderBudgetSnapshots["injected"]; leaked {
			t.Fatalf("mutating QuotaResponse.ProviderBudgetSnapshots mutated cached server state")
		}
	})

	t.Run("caches BudgetSnapsFunc output without re-probing in GET /quota handler", func(t *testing.T) {
		t.Parallel()
		calls := 0
		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   t.TempDir(),
			HC:         hc.New(quotaRunner()),
			Options: ServerOptions{
				Getenv: func(k string) string {
					if k == "BUDGET_AWARE_HEURISTIC" {
						return "shadow"
					}
					return ""
				},
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.42, Source: "agy-usage-json"}
				},
				BudgetSnapsFunc: func(ctx context.Context) map[string]quota.ProviderBudgetSnapshot {
					calls++
					rem := 12.0
					return map[string]quota.ProviderBudgetSnapshot{
						"opencode": {
							Provider:        "openrouter",
							Harness:         "opencode",
							Kind:            quota.BudgetKindBalance,
							State:           quota.StateOK,
							RemainingAmount: &rem,
							Currency:        "USD",
						},
					}
				},
			},
		})

		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if calls != 1 {
			t.Fatalf("BudgetSnapsFunc calls=%d, want 1", calls)
		}

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /quota status=%d body=%s", rec.Code, rec.Body.String())
		}
		if calls != 1 {
			t.Fatalf("BudgetSnapsFunc calls=%d after GET /quota, want 1 (handler must never probe)", calls)
		}
		var resp QuotaResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
		}
		orSnap, ok := resp.ProviderBudgetSnapshots["opencode"]
		if !ok || orSnap.Provider != "openrouter" || orSnap.RemainingAmount == nil || *orSnap.RemainingAmount != 12.0 {
			t.Fatalf("unexpected opencode snapshot: %+v", orSnap)
		}
	})
}
