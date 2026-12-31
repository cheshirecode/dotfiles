package cli

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/router"
	"github.com/cheshirecode/fleet/internal/station"
)

func startFakeQuotaStation(t *testing.T, resp station.QuotaResponse) (xdgRuntimeDir string, calls *int) {
	t.Helper()
	dir, err := os.MkdirTemp("", "flb-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockDir := filepath.Join(dir, "herdr-fleet")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	sockPath := filepath.Join(sockDir, "station.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var n int
	calls = &n
	mux := http.NewServeMux()
	mux.HandleFunc("/quota", func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return dir, calls
}

func exhaustedWithFallbackSnaps() map[string]quota.ProviderBudgetSnapshot {
	return map[string]quota.ProviderBudgetSnapshot{
		"agy": quota.SnapshotToProviderBudget(quota.QuotaSnapshot{
			When:              time.Now().UTC(),
			State:             quota.StateOK,
			GeminiMinFraction: 0.05,
			Source:            "agy-usage-json",
		}),
		"opencode": {
			Provider:          "openrouter",
			Harness:           "opencode",
			State:             quota.StateOK,
			RemainingFraction: 0.80,
		},
	}
}

func TestRouteBudgetOffSkipsFetcher(t *testing.T) {
	for _, raw := range []string{"", "0", "off"} {
		t.Run("mode="+raw, func(t *testing.T) {
			fetchCalls := 0
			deps, out, stderr := routeDeps(t, map[string]string{
				"BUDGET_AWARE_HEURISTIC": raw,
			}, map[string]bool{"hc": true, "agy": true, "opencode": true})
			deps.FetchBudgetSnapshots = func(context.Context) map[string]quota.ProviderBudgetSnapshot {
				fetchCalls++
				return exhaustedWithFallbackSnaps()
			}

			rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
			if rc != 0 {
				t.Fatalf("cmdRoute rc=%d stderr=%q", rc, stderr.String())
			}
			if fetchCalls != 0 {
				t.Fatalf("cmdRoute called FetchBudgetSnapshots %d times when off, want 0", fetchCalls)
			}
			if strings.Contains(out.String(), "budget_") {
				t.Fatalf("cmdRoute JSON leaked budget fields when off: %s", out.String())
			}

			cfg, err := config.Load(emptyCfgPath(t))
			if err != nil {
				t.Fatalf("config.Load: %v", err)
			}
			h, _ := routeSpawn(context.Background(), "coder", "", "", "", cfg, deps)
			if h != "agy" {
				t.Fatalf("routeSpawn harness=%q, want agy", h)
			}
			if fetchCalls != 0 {
				t.Fatalf("routeSpawn called FetchBudgetSnapshots %d times when off, want 0", fetchCalls)
			}
		})
	}
}

func TestRouteBudgetShadowPreservesChoice(t *testing.T) {
	fetchCalls := 0
	deps, out, stderr := routeDeps(t, map[string]string{
		"BUDGET_AWARE_HEURISTIC": "shadow",
	}, map[string]bool{"hc": true, "agy": true, "opencode": true})
	deps.FetchBudgetSnapshots = func(context.Context) map[string]quota.ProviderBudgetSnapshot {
		fetchCalls++
		return exhaustedWithFallbackSnaps()
	}

	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("cmdRoute rc=%d stderr=%q", rc, stderr.String())
	}
	if fetchCalls != 1 {
		t.Fatalf("cmdRoute called FetchBudgetSnapshots %d times, want 1", fetchCalls)
	}
	var res router.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("json.Unmarshal: %v (body=%s)", err, out.String())
	}
	if res.Harness != "agy" {
		t.Fatalf("Harness=%q, want agy (shadow must not mutate choice)", res.Harness)
	}
	if res.Fallback {
		t.Fatalf("Fallback=true, want false in shadow mode")
	}
	if res.BudgetProvider != "gemini" || res.BudgetProbeState != quota.StateOK || res.BudgetState != "exhausted" || res.BudgetAction != quota.ActionShadowSwitch {
		t.Fatalf("unexpected budget fields: %+v", res)
	}
	if !strings.Contains(res.Reason, "shadow recommendation opencode") {
		t.Fatalf("Reason=%q missing shadow recommendation", res.Reason)
	}

	cfg, err := config.Load(emptyCfgPath(t))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	stderr.Reset()
	h, _ := routeSpawn(context.Background(), "coder", "", "", "", cfg, deps)
	if h != "agy" {
		t.Fatalf("routeSpawn harness=%q, want agy in shadow mode", h)
	}
	if fetchCalls != 2 {
		t.Fatalf("routeSpawn total fetchCalls=%d, want 2", fetchCalls)
	}
	if !strings.Contains(stderr.String(), "fleet: budget shadow:") {
		t.Fatalf("routeSpawn stderr=%q missing shadow advisory", stderr.String())
	}
}

func TestRouteBudgetEnforceSwitchesExhaustedProvider(t *testing.T) {
	fetchCalls := 0
	deps, out, stderr := routeDeps(t, map[string]string{
		"BUDGET_AWARE_HEURISTIC": "1",
	}, map[string]bool{"hc": true, "agy": true, "opencode": true})
	deps.FetchBudgetSnapshots = func(context.Context) map[string]quota.ProviderBudgetSnapshot {
		fetchCalls++
		return exhaustedWithFallbackSnaps()
	}

	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("cmdRoute rc=%d stderr=%q", rc, stderr.String())
	}
	if fetchCalls != 1 {
		t.Fatalf("cmdRoute called FetchBudgetSnapshots %d times, want 1", fetchCalls)
	}
	var res router.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("json.Unmarshal: %v (body=%s)", err, out.String())
	}
	if res.Harness != "opencode" {
		t.Fatalf("Harness=%q, want opencode (enforce must switch away from exhausted agy)", res.Harness)
	}
	if !res.Fallback || res.BudgetAction != quota.ActionSwitch {
		t.Fatalf("expected Fallback=true BudgetAction=switch, got %+v", res)
	}
	if res.BudgetProvider != "gemini" || res.BudgetState != "exhausted" {
		t.Fatalf("expected pre-switch gemini/exhausted budget metadata, got %+v", res)
	}

	cfg, err := config.Load(emptyCfgPath(t))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	h, m := routeSpawn(context.Background(), "coder", "", "", "", cfg, deps)
	if h != "opencode" {
		t.Fatalf("routeSpawn harness=%q, want opencode", h)
	}
	if m == "" || strings.Contains(m, "Gemini") {
		t.Fatalf("routeSpawn model=%q, want opencode model", m)
	}
}

func TestRouteBudgetStationHTTPIntegration(t *testing.T) {
	t.Run("fresh ok snapshot converts via SnapshotToProviderBudget", func(t *testing.T) {
		xdg, calls := startFakeQuotaStation(t, station.QuotaResponse{
			SchemaVersion: station.SchemaVersion,
			Gemini: &quota.QuotaSnapshot{
				When:              time.Now().UTC(),
				State:             quota.StateOK,
				GeminiMinFraction: 0.05,
				Source:            "agy-usage-json",
			},
			BudgetMode: quota.BudgetModeShadow,
		})
		deps, out, stderr := routeDeps(t, map[string]string{
			"BUDGET_AWARE_HEURISTIC": "shadow",
			"XDG_RUNTIME_DIR":        xdg,
		}, map[string]bool{"hc": true, "agy": true, "opencode": true})

		rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		if *calls != 1 {
			t.Fatalf("station /quota calls=%d, want 1", *calls)
		}
		var res router.Result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if res.Harness != "agy" {
			t.Fatalf("Harness=%q, want agy", res.Harness)
		}
		if res.BudgetProvider != "gemini" || res.BudgetProbeState != quota.StateOK || res.BudgetState != "exhausted" {
			t.Fatalf("unexpected budget fields from station /quota: %+v", res)
		}
	})

	t.Run("non-ok probe preserves four-state without fabricating ok", func(t *testing.T) {
		xdg, calls := startFakeQuotaStation(t, station.QuotaResponse{
			SchemaVersion: station.SchemaVersion,
			Gemini: &quota.QuotaSnapshot{
				When:   time.Now().UTC(),
				State:  quota.StateAbsent,
				Source: "station",
				Detail: "quota loop not configured",
			},
		})
		deps, out, stderr := routeDeps(t, map[string]string{
			"BUDGET_AWARE_HEURISTIC": "1",
			"XDG_RUNTIME_DIR":        xdg,
		}, map[string]bool{"hc": true, "agy": true, "opencode": true})

		rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		if *calls != 1 {
			t.Fatalf("station /quota calls=%d, want 1", *calls)
		}
		var res router.Result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if res.Harness != "agy" || res.Fallback {
			t.Fatalf("absent probe must not switch harness: %+v", res)
		}
		if res.BudgetProbeState != quota.StateAbsent || res.BudgetState != "" {
			t.Fatalf("expected probe_state=absent and empty budget_state, got %+v", res)
		}
	})

	t.Run("stale snapshot is ignored safely", func(t *testing.T) {
		xdg, calls := startFakeQuotaStation(t, station.QuotaResponse{
			SchemaVersion: station.SchemaVersion,
			Gemini: &quota.QuotaSnapshot{
				When:              time.Now().UTC().Add(-(budgetSnapshotMaxAge + time.Minute)),
				State:             quota.StateOK,
				GeminiMinFraction: 0.01,
				Source:            "agy-usage-json",
			},
		})
		deps, out, stderr := routeDeps(t, map[string]string{
			"BUDGET_AWARE_HEURISTIC": "1",
			"XDG_RUNTIME_DIR":        xdg,
		}, map[string]bool{"hc": true, "agy": true, "opencode": true})

		rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		if *calls != 1 {
			t.Fatalf("station /quota calls=%d, want 1", *calls)
		}
		if strings.Contains(out.String(), "budget_") {
			t.Fatalf("stale snapshot should be dropped, got %s", out.String())
		}
	})

	t.Run("unreachable station does not error or block routing", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "no-station")
		deps, out, stderr := routeDeps(t, map[string]string{
			"BUDGET_AWARE_HEURISTIC": "1",
			"XDG_RUNTIME_DIR":        missingDir,
		}, map[string]bool{"hc": true, "agy": true, "opencode": true})

		rc := Run(context.Background(), []string{"route", "--lane", "coder", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("unreachable station must not fail cmdRoute: rc=%d stderr=%q", rc, stderr.String())
		}
		var res router.Result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if res.Harness != "agy" || res.BudgetProbeState != "" {
			t.Fatalf("unexpected result with unreachable station: %+v", res)
		}
	})
}

func TestCmdCycle_DefersOnProviderBudgetExhausted(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=agy\nHARNESS_ORDER=agy opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	termJSON := `{"address":"t200","name":"fl1-coder-1","template":"fleet-coder","state":"live","status":"idle","cwd":"` + cwd + `","labels":{"fleet.lane":"fleet-coder","fleet.lineage":"lin-cyc-budget","fleet.gen":"1","fleet.harness":"agy","fleet.lifecycle":"independent"}}`
	mock := newMockHC()
	mock.getByID["fl1-coder-1"] = termJSON
	mock.getByID["t200"] = termJSON
	mock.lsJSON = `{"terminals":[` + termJSON + `]}`

	exhaustedOnly := map[string]quota.ProviderBudgetSnapshot{
		"agy": {
			Provider:          "gemini",
			Harness:           "agy",
			State:             quota.StateOK,
			RemainingFraction: 0.02,
			CheckedAt:         time.Now().UTC(),
			MaxAge:            5 * time.Minute,
		},
	}

	t.Run("enforce defers cleanly with provider_budget_exhausted", func(t *testing.T) {
		env := map[string]string{
			"HERDR_FLEET_CONFIG":     cfgPath,
			"XDG_STATE_HOME":         stateHome,
			"BUDGET_AWARE_HEURISTIC": "1",
		}
		deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
		deps.FetchBudgetSnapshots = func(context.Context) map[string]quota.ProviderBudgetSnapshot {
			return exhaustedOnly
		}
		rc := Run(context.Background(), []string{"cycle", "fl1-coder-1", "--allow-below-threshold"}, deps)
		if rc != 3 {
			t.Fatalf("cycle rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "provider_budget_exhausted:gemini") {
			t.Fatalf("stderr = %q, want provider_budget_exhausted:gemini", stderr.String())
		}
	})

	t.Run("default off leaves cycle unaffected", func(t *testing.T) {
		env := map[string]string{
			"HERDR_FLEET_CONFIG":     cfgPath,
			"XDG_STATE_HOME":         stateHome,
			"BUDGET_AWARE_HEURISTIC": "0",
		}
		deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
		fetchCalls := 0
		deps.FetchBudgetSnapshots = func(context.Context) map[string]quota.ProviderBudgetSnapshot {
			fetchCalls++
			return exhaustedOnly
		}
		_ = Run(context.Background(), []string{"cycle", "fl1-coder-1", "--allow-below-threshold", "--dry-run"}, deps)
		if fetchCalls != 0 {
			t.Fatalf("default off must not fetch snapshots, got %d calls", fetchCalls)
		}
		if strings.Contains(stderr.String(), "provider_budget_exhausted") {
			t.Fatalf("default off must not defer, got stderr=%q", stderr.String())
		}
	})
}
