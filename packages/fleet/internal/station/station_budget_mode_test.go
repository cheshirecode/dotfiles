package station

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestQuotaEndpoint_ExposesBudgetMode(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want quota.BudgetMode
	}{
		{name: "unset defaults to off", raw: "", want: quota.BudgetModeOff},
		{name: "0 is off", raw: "0", want: quota.BudgetModeOff},
		{name: "shadow is shadow", raw: "shadow", want: quota.BudgetModeShadow},
		{name: "1 is enforce", raw: "1", want: quota.BudgetModeEnforce},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := NewServer(ServerConfig{
				SocketPath: filepath.Join(t.TempDir(), "station.sock"),
				StateDir:   t.TempDir(),
				HC:         hc.New(&fakeRunner{}),
				Options: ServerOptions{
					Getenv: func(k string) string {
						if k == "BUDGET_AWARE_HEURISTIC" {
							return tc.raw
						}
						return ""
					},
				},
			})
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /quota status=%d body=%s", rec.Code, rec.Body.String())
			}
			var resp QuotaResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
			}
			if resp.SchemaVersion != SchemaVersion {
				t.Fatalf("schema_version=%d, want %d", resp.SchemaVersion, SchemaVersion)
			}
			if resp.BudgetMode != tc.want {
				t.Fatalf("budget_mode=%q, want %q (body=%s)", resp.BudgetMode, tc.want, rec.Body.String())
			}
			// Preserve T8/D5: QuotaFunc == nil stays absent.
			if resp.Gemini == nil || resp.Gemini.State != quota.StateAbsent {
				t.Fatalf("gemini=%+v, want absent when QuotaFunc is nil", resp.Gemini)
			}
		})
	}
}

func TestCheckQuota_ShadowModeAdvisoryOnly(t *testing.T) {
	t.Parallel()

	t.Run("records shadow_switch without cycling harness or latching failover", func(t *testing.T) {
		t.Parallel()
		runner := quotaRunner() // live orchestrator on agy
		cycled := 0
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				Getenv: func(k string) string {
					if k == "BUDGET_AWARE_HEURISTIC" {
						return "shadow"
					}
					if k == "HERDR_HARNESS_ORDER" {
						return "opencode agy claude"
					}
					return ""
				},
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{
						State:             quota.StateOK,
						GeminiMinFraction: 0.05,
						Source:            "agy-usage-json",
					}
				},
				BudgetSnapsFunc: func(ctx context.Context) map[string]quota.ProviderBudgetSnapshot {
					return map[string]quota.ProviderBudgetSnapshot{
						"agy":      {Provider: "gemini", Harness: "agy", State: quota.StateOK, RemainingFraction: 0.05},
						"opencode": {Provider: "openrouter", Harness: "opencode", State: quota.StateOK, RemainingFraction: 0.80},
					}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					cycled++
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if cycled != 0 {
			t.Fatalf("shadow mode called QuotaCycleFunc %d times, want 0", cycled)
		}
		if srv.quotaFailedOver {
			t.Fatalf("shadow mode mutated quotaFailedOver latch to true, want false")
		}
		srv.quotaMu.Lock()
		got := srv.quotaShadowDecision
		srv.quotaMu.Unlock()
		if got == nil {
			t.Fatalf("expected recorded shadow decision, got nil")
		}
		if got.Action != quota.ActionShadowSwitch {
			t.Fatalf("decision.Action=%q, want %q", got.Action, quota.ActionShadowSwitch)
		}
		if got.FromHarness != "agy" || got.ToHarness != "opencode" {
			t.Fatalf("decision from=%q to=%q, want agy -> opencode", got.FromHarness, got.ToHarness)
		}
		if got.Mode != quota.BudgetModeShadow {
			t.Fatalf("decision.Mode=%q, want %q", got.Mode, quota.BudgetModeShadow)
		}
	})

	t.Run("QuotaFunc nil remains off even when shadow mode set", func(t *testing.T) {
		t.Parallel()
		cycled := 0
		srv := NewServer(ServerConfig{
			HC:       hc.New(quotaRunner()),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				Getenv: func(k string) string {
					if k == "BUDGET_AWARE_HEURISTIC" {
						return "shadow"
					}
					return ""
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					cycled++
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if cycled != 0 {
			t.Fatalf("QuotaFunc nil called QuotaCycleFunc %d times, want 0", cycled)
		}
		srv.quotaMu.Lock()
		got := srv.quotaShadowDecision
		srv.quotaMu.Unlock()
		if got != nil {
			t.Fatalf("expected nil shadow decision when QuotaFunc is nil, got %+v", got)
		}
	})
}

func TestCanStartAutoCycle_DefersOnProviderBudgetExhausted(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	newTestServer := func(mode string, snaps map[string]quota.ProviderBudgetSnapshot) (*Server, *StormGuard, *tickSnapshot) {
		dir := t.TempDir()
		term := hc.Terminal{
			Address: "tWorker1",
			Name:    "fl1-coder-1",
			State:   "live",
			Status:  &hc.Status{State: "idle"},
			Labels: map[string]string{
				"fleet":         "1",
				"fleet.gen":     "1",
				"fleet.lane":    "fleet-coder",
				"fleet.lineage": "lin-budget",
				"fleet.harness": "agy",
			},
		}
		storm := NewStormGuard(StormGuardOptions{
			StatePath: filepath.Join(dir, "storm.json"),
			Limit:     DefaultStormLimit,
			Window:    DefaultStormWindow,
		})
		srv := NewServer(ServerConfig{
			HC:       hc.New(&fakeRunner{terms: []hc.Terminal{term}}),
			StateDir: dir,
			Options: ServerOptions{
				Now:        func() time.Time { return now },
				StormGuard: storm,
				Getenv: func(k string) string {
					switch k {
					case "BUDGET_AWARE_HEURISTIC":
						return mode
					case "HERDR_HARNESS_ORDER":
						return "agy opencode"
					default:
						return ""
					}
				},
				BudgetSnapsFunc: func(ctx context.Context) map[string]quota.ProviderBudgetSnapshot {
					return snaps
				},
			},
		})
		ts := &tickSnapshot{
			terms:  []hc.Terminal{term},
			byAddr: map[string]hc.Terminal{term.Address: term},
		}
		return srv, storm, ts
	}

	exhaustedNoFallback := map[string]quota.ProviderBudgetSnapshot{
		"agy": {
			Provider:          "gemini",
			Harness:           "agy",
			State:             quota.StateOK,
			RemainingFraction: 0.02,
			CheckedAt:         now.Add(-time.Minute),
			MaxAge:            5 * time.Minute,
		},
		"opencode": {
			Provider:          "openrouter",
			Harness:           "opencode",
			State:             quota.StateOK,
			RemainingFraction: 0.05,
			CheckedAt:         now.Add(-time.Minute),
			MaxAge:            5 * time.Minute,
		},
	}

	t.Run("enforce defers without advancing backoff or tripping storm guard", func(t *testing.T) {
		t.Parallel()
		srv, storm, ts := newTestServer("1", exhaustedNoFallback)
		ok, inFlight, reason := srv.canStartAutoCycle(context.Background(), "tWorker1", "lin-budget", now, 0, ts)
		if ok || inFlight || reason != "provider_budget_exhausted:gemini" {
			t.Fatalf("canStartAutoCycle = (%v, %v, %q), want (false, false, provider_budget_exhausted:gemini)", ok, inFlight, reason)
		}
		srv.budgetMu.Lock()
		st := srv.respawnStates["lin-budget"]
		srv.budgetMu.Unlock()
		if st.BackoffStep != 0 || st.NextEligibleAt != nil {
			t.Fatalf("backoff must not advance on budget deferral, got step=%d next=%v", st.BackoffStep, st.NextEligibleAt)
		}
		if st.LastError != "provider_budget_exhausted:gemini" {
			t.Fatalf("LastError = %q, want provider_budget_exhausted:gemini", st.LastError)
		}
		if !storm.Allow("lin-budget") {
			t.Fatalf("budget deferral must not trip StormGuard")
		}
	})

	t.Run("default off and shadow modes do not defer", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"", "0", "shadow"} {
			srv, _, ts := newTestServer(mode, exhaustedNoFallback)
			ok, _, reason := srv.canStartAutoCycle(context.Background(), "tWorker1", "lin-budget", now, 0, ts)
			if !ok {
				t.Fatalf("mode=%q unexpectedly deferred: reason=%q", mode, reason)
			}
		}
	})

	t.Run("stale exhausted snapshot does not defer", func(t *testing.T) {
		t.Parallel()
		stale := map[string]quota.ProviderBudgetSnapshot{
			"agy": {
				Provider:          "gemini",
				Harness:           "agy",
				State:             quota.StateOK,
				RemainingFraction: 0.01,
				CheckedAt:         now.Add(-10 * time.Minute),
				MaxAge:            5 * time.Minute,
			},
		}
		srv, _, ts := newTestServer("1", stale)
		ok, _, reason := srv.canStartAutoCycle(context.Background(), "tWorker1", "lin-budget", now, 0, ts)
		if !ok {
			t.Fatalf("stale snapshot must not defer, got reason=%q", reason)
		}
	})

	t.Run("exhausted current with healthy fallback does not defer", func(t *testing.T) {
		t.Parallel()
		withFallback := map[string]quota.ProviderBudgetSnapshot{
			"agy": exhaustedNoFallback["agy"],
			"opencode": {
				Provider:          "openrouter",
				Harness:           "opencode",
				State:             quota.StateOK,
				RemainingFraction: 0.80,
				CheckedAt:         now,
				MaxAge:            5 * time.Minute,
			},
		}
		srv, _, ts := newTestServer("1", withFallback)
		ok, _, reason := srv.canStartAutoCycle(context.Background(), "tWorker1", "lin-budget", now, 0, ts)
		if !ok {
			t.Fatalf("healthy fallback available must not defer, got reason=%q", reason)
		}
	})
}
