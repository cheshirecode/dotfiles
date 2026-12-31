package station

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/router"
)

// TestHarnessOrder_ConfigMatchesRouter guards against HARNESS_ORDER split-brain
// between config.DefaultHarnessOrder (used by cli.go and agent.go) and
// router.DefaultHarnessOrder (used by router.go level-6 fallback).
func TestHarnessOrder_ConfigMatchesRouter(t *testing.T) {
	t.Parallel()

	if !slices.Equal(config.DefaultHarnessOrder, router.DefaultHarnessOrder) {
		t.Fatalf("HARNESS_ORDER split-brain: config.DefaultHarnessOrder = %v, router.DefaultHarnessOrder = %v",
			config.DefaultHarnessOrder, router.DefaultHarnessOrder)
	}
	for _, h := range []string{QuotaFailoverHarness, QuotaHandbackHarness} {
		if !slices.Contains(config.DefaultHarnessOrder, h) {
			t.Fatalf("DefaultHarnessOrder %v missing station quota harness %q", config.DefaultHarnessOrder, h)
		}
	}
}

// TestQuotaFailoverModel_MatchesRouterOrchestratorLane ensures the station's
// failover stand-in model matches router.OpenCodeModelForLane("orchestrator", "")
// so a tier rename or model retirement cannot introduce silent 401/404 deaths
// during failover.
func TestQuotaFailoverModel_MatchesRouterOrchestratorLane(t *testing.T) {
	t.Parallel()

	want := router.OpenCodeModelForLane("orchestrator", "")
	if want == "" {
		t.Fatal("router.OpenCodeModelForLane(\"orchestrator\", \"\") returned empty model")
	}
	if strings.Contains(QuotaFailoverModel, "glm-flash-latest") {
		t.Fatalf("QuotaFailoverModel = %q uses retired alias glm-flash-latest", QuotaFailoverModel)
	}
	if QuotaFailoverModel != want {
		t.Fatalf("QuotaFailoverModel = %q, want %q (router.OpenCodeModelForLane(\"orchestrator\", \"\"))",
			QuotaFailoverModel, want)
	}
}

// TestCheckQuota_FullSeamlessLifecycle exercises the complete
// healthy -> failover -> hysteresis-hold -> preflight-blocked -> handback -> post-handback-hold
// cycle (0.98 -> 0.08 -> 0.12 -> 0.14 -> 0.16 -> 0.14) without touching live
// terminals, and asserts router re-resolution after handback to agy.
func TestCheckQuota_FullSeamlessLifecycle(t *testing.T) {
	t.Parallel()

	type step struct {
		name         string
		frac         float64
		preflightErr error
		wantCycles   int
		wantHarness  string
		wantModel    string
		wantLatch    bool
		wantPFCall   bool
	}

	steps := []step{
		{
			name:       "healthy 98% stays on agy",
			frac:       0.98,
			wantCycles: 0,
			wantLatch:  false,
			wantPFCall: false,
		},
		{
			name:        "drop to 8% fails over to opencode stand-in",
			frac:        0.08,
			wantCycles:  1,
			wantHarness: QuotaFailoverHarness,
			wantModel:   QuotaFailoverModel,
			wantLatch:   true,
			wantPFCall:  false,
		},
		{
			name:       "partial recovery 12% holds on opencode (hysteresis)",
			frac:       0.12,
			wantCycles: 0,
			wantLatch:  true,
			wantPFCall: false,
		},
		{
			name:       "partial recovery 14% holds on opencode (hysteresis)",
			frac:       0.14,
			wantCycles: 0,
			wantLatch:  true,
			wantPFCall: false,
		},
		{
			name:         "refill 16% blocked by failing preflight holds on opencode",
			frac:         0.16,
			preflightErr: errPreflight,
			wantCycles:   0,
			wantLatch:    true,
			wantPFCall:   true,
		},
		{
			name:        "refill 16% with passing preflight hands back to agy",
			frac:        0.16,
			wantCycles:  1,
			wantHarness: QuotaHandbackHarness,
			wantModel:   "",
			wantLatch:   false,
			wantPFCall:  true,
		},
		{
			name:       "dip to 14% after handback holds on agy (no flap)",
			frac:       0.14,
			wantCycles: 0,
			wantLatch:  false,
			wantPFCall: false,
		},
	}

	var mu sync.Mutex
	now := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	currentFrac := 0.98
	currentHarness := QuotaHandbackHarness
	var currentPFErr error
	pfCalled := false
	var cycles []quotaCycleCall

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOrch",
				Name:    "fl0-orchestrator-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.gen":     "0",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.lineage": "lin-orch",
					"fleet.harness": currentHarness,
				},
			},
		},
	}

	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			Now: func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			},
			QuotaFunc: func(_ context.Context) quota.QuotaSnapshot {
				mu.Lock()
				defer mu.Unlock()
				return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: currentFrac}
			},
			QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
				mu.Lock()
				defer mu.Unlock()
				cycles = append(cycles, quotaCycleCall{addr: addr, harness: harness, model: model})
				currentHarness = harness
				runner.terms[0].Labels["fleet.harness"] = harness
				return nil
			},
			HandbackPreflight: func(_ context.Context) error {
				mu.Lock()
				defer mu.Unlock()
				pfCalled = true
				return currentPFErr
			},
		},
	})

	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			mu.Lock()
			now = now.Add(DefaultQuotaCooldown)
			currentFrac = st.frac
			currentPFErr = st.preflightErr
			pfCalled = false
			cycles = nil
			mu.Unlock()

			if err := srv.CheckQuota(context.Background()); err != nil {
				t.Fatalf("CheckQuota(frac=%.2f): %v", st.frac, err)
			}

			mu.Lock()
			gotCycles := append([]quotaCycleCall(nil), cycles...)
			gotPF := pfCalled
			mu.Unlock()

			if gotPF != st.wantPFCall {
				t.Fatalf("preflight called = %v, want %v", gotPF, st.wantPFCall)
			}
			if len(gotCycles) != st.wantCycles {
				t.Fatalf("cycles = %v (len %d), want %d", gotCycles, len(gotCycles), st.wantCycles)
			}
			if st.wantCycles > 0 {
				c := gotCycles[0]
				if c.addr != "tOrch" || c.harness != st.wantHarness || c.model != st.wantModel {
					t.Fatalf("cycle = %+v, want {addr:tOrch harness:%q model:%q}", c, st.wantHarness, st.wantModel)
				}
			}
			if srv.quotaFailedOver != st.wantLatch {
				t.Fatalf("quotaFailedOver = %v, want %v", srv.quotaFailedOver, st.wantLatch)
			}
		})
	}

	// After handback leaves model empty, verify router re-resolves the agy
	// orchestrator lane to Gemini Helium (Medium).
	res, err := router.Resolve(context.Background(), router.Request{
		Lane:    "orchestrator",
		Harness: QuotaHandbackHarness,
	}, router.Env{
		Getenv: func(string) string { return "" },
		LookPath: func(bin string) (string, error) {
			return "/usr/bin/" + bin, nil
		},
		Config: config.NewEmpty(),
	})
	if err != nil {
		t.Fatalf("router.Resolve post-handback: %v", err)
	}
	if res.Harness != "agy" || res.Model != "Gemini Helium (Medium)" {
		t.Fatalf("post-handback resolve = {harness:%q model:%q}, want {harness:\"agy\" model:\"Gemini Helium (Medium)\"}",
			res.Harness, res.Model)
	}
}

// TestCheckQuota_NonOKStatesFailSafe verifies that absent, broken, and unknown
// quota probes never trigger failover or handback, in either latch state.
func TestCheckQuota_NonOKStatesFailSafe(t *testing.T) {
	t.Parallel()

	states := []string{quota.StateAbsent, quota.StateBroken, quota.StateUnknown}
	for _, state := range states {
		for _, failedOver := range []bool{false, true} {
			frac := 0.01
			label := "pre-failover"
			if failedOver {
				frac = 0.99
				label = "post-failover"
			}
			t.Run(state+"_"+label, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var got []quotaCycleCall
				pfCalled := false
				srv := NewServer(ServerConfig{
					HC:       hc.New(quotaRunner()),
					StateDir: t.TempDir(),
					Options: ServerOptions{
						QuotaFunc: func(_ context.Context) quota.QuotaSnapshot {
							return quota.QuotaSnapshot{State: state, GeminiMinFraction: frac}
						},
						QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
							mu.Lock()
							got = append(got, quotaCycleCall{addr, harness, model})
							mu.Unlock()
							return nil
						},
						HandbackPreflight: func(_ context.Context) error {
							pfCalled = true
							return nil
						},
					},
				})
				srv.quotaFailedOver = failedOver

				if err := srv.CheckQuota(context.Background()); err != nil {
					t.Fatalf("CheckQuota: %v", err)
				}
				if len(got) != 0 {
					t.Fatalf("state=%s failedOver=%v: got cycles %v, want 0", state, failedOver, got)
				}
				if pfCalled {
					t.Fatalf("state=%s failedOver=%v: preflight must not run on non-ok probe", state, failedOver)
				}
				if srv.quotaFailedOver != failedOver {
					t.Fatalf("state=%s: quotaFailedOver flipped %v -> %v", state, failedOver, srv.quotaFailedOver)
				}
			})
		}
	}
}

// TestCheckQuota_HandbackPreflightRefusesRealBrokenBridge runs the real
// bin/handback-preflight.sh script against temp fixtures so CheckQuota cannot
// silently pass handback when a real orchestrator bridge note is clobbered.
func TestCheckQuota_HandbackPreflightRefusesRealBrokenBridge(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "bin", "handback-preflight.sh"))
	if err != nil {
		t.Fatalf("abs script path: %v", err)
	}
	if _, err := os.Stat(scriptPath); err != nil {
		t.Fatalf("handback-preflight.sh missing at %s: %v", scriptPath, err)
	}

	t.Run("clobbered real bridge blocks handback", func(t *testing.T) {
		tmp := t.TempDir()
		bridge := filepath.Join(tmp, "fl0-orchestrator-1.md")
		if err := os.WriteFile(bridge, []byte("done — one-line clobber\n"), 0o600); err != nil {
			t.Fatalf("write bridge: %v", err)
		}
		fleetLS := filepath.Join(tmp, "fleet-ls.json")
		if err := os.WriteFile(fleetLS, []byte(`[{"address":"t1","name":"fl0-orchestrator-1","state":"live"}]`), 0o600); err != nil {
			t.Fatalf("write fleet-ls: %v", err)
		}

		t.Setenv("HERDR_HANDBACK_PREFLIGHT", scriptPath)
		t.Setenv("HANDBACK_BRIDGE_PATH", bridge)
		t.Setenv("HANDBACK_PROCEDURE_FILE", filepath.Join(tmp, "handback-procedure.md"))
		t.Setenv("HC_AUTOMATIONS_JSON", "")
		t.Setenv("FLEET_LS_JSON", fleetLS)

		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(quotaRunner()),
			StateDir: tmp,
			Options: ServerOptions{
				QuotaFunc: func(_ context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.90}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					got = append(got, quotaCycleCall{addr, harness, model})
					return nil
				},
			},
		})
		srv.quotaFailedOver = true

		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("clobbered bridge allowed handback cycles: %v", got)
		}
		if !srv.quotaFailedOver {
			t.Fatalf("quotaFailedOver cleared despite broken real bridge file")
		}
	})

	t.Run("healthy real bridge allows handback", func(t *testing.T) {
		tmp := t.TempDir()
		bridge := filepath.Join(tmp, "fl0-orchestrator-1.md")
		validBridge := strings.Join([]string{
			"## COMMITS",
			"all clean",
			"## OWNER DIRECTIVE",
			"hand back when ready",
			"## HANDBACK",
			"t1 fl0-orchestrator-1",
			"## PERSONAL-TASKS",
			"none",
			"## WINDOWS",
			"none",
			"",
		}, "\n")
		if err := os.WriteFile(bridge, []byte(validBridge), 0o600); err != nil {
			t.Fatalf("write bridge: %v", err)
		}
		fleetLS := filepath.Join(tmp, "fleet-ls.json")
		if err := os.WriteFile(fleetLS, []byte(`[{"address":"t1","name":"fl0-orchestrator-1","state":"live"}]`), 0o600); err != nil {
			t.Fatalf("write fleet-ls: %v", err)
		}

		t.Setenv("HERDR_HANDBACK_PREFLIGHT", scriptPath)
		t.Setenv("HANDBACK_BRIDGE_PATH", bridge)
		t.Setenv("HANDBACK_PROCEDURE_FILE", filepath.Join(tmp, "handback-procedure.md"))
		t.Setenv("HC_AUTOMATIONS_JSON", "")
		t.Setenv("FLEET_LS_JSON", fleetLS)

		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(quotaRunner()),
			StateDir: tmp,
			Options: ServerOptions{
				QuotaFunc: func(_ context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.90}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					got = append(got, quotaCycleCall{addr, harness, model})
					return nil
				},
			},
		})
		srv.quotaFailedOver = true

		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 1 || got[0].harness != QuotaHandbackHarness || got[0].model != "" {
			t.Fatalf("valid bridge cycles = %v, want single handback to %s with empty model", got, QuotaHandbackHarness)
		}
		if srv.quotaFailedOver {
			t.Fatalf("quotaFailedOver not cleared after valid real bridge handback")
		}
	})
}

// TestRouter_DynamicFallbackAllRungs proves that router.Resolve walks
// HARNESS_ORDER dynamically through every rung (opencode, agy, claude, codex,
// gemini) when earlier rungs are unavailable on PATH, honors custom
// HARNESS_ORDER values, and fails closed with an explicit error when no rung
// is available.
func TestRouter_DynamicFallbackAllRungs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		order      string
		available  []string
		wantH      string
		wantSource string
		wantErr    bool
	}{
		{
			name:       "primary agy available routes directly",
			available:  []string{"opencode", "agy", "claude", "codex", "gemini"},
			wantH:      "agy",
			wantSource: router.SourceRouter,
		},
		{
			name:       "agy unavailable falls back to opencode (rung 1)",
			available:  []string{"opencode", "claude", "codex", "gemini"},
			wantH:      "opencode",
			wantSource: router.SourceFallback,
		},
		{
			name:       "opencode+agy unavailable falls back to claude (rung 3)",
			available:  []string{"claude", "codex", "gemini"},
			wantH:      "claude",
			wantSource: router.SourceFallback,
		},
		{
			name:       "opencode+agy+claude unavailable falls back to codex (rung 4)",
			available:  []string{"codex", "gemini"},
			wantH:      "codex",
			wantSource: router.SourceFallback,
		},
		{
			name:       "only gemini available falls back to gemini (rung 5)",
			available:  []string{"gemini"},
			wantH:      "gemini",
			wantSource: router.SourceFallback,
		},
		{
			name:       "custom HARNESS_ORDER selects codex before claude",
			order:      "codex claude gemini opencode agy",
			available:  []string{"claude", "codex", "gemini"},
			wantH:      "codex",
			wantSource: router.SourceFallback,
		},
		{
			name:      "no harness on PATH returns explicit error",
			available: []string{},
			wantErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			avail := make(map[string]bool, len(tc.available))
			for _, h := range tc.available {
				avail[h] = true
			}
			envMap := map[string]string{}
			if tc.order != "" {
				envMap["HERDR_HARNESS_ORDER"] = tc.order
			}
			res, err := router.Resolve(context.Background(), router.Request{
				Lane: "orchestrator",
			}, router.Env{
				Getenv: func(k string) string { return envMap[k] },
				LookPath: func(bin string) (string, error) {
					if avail[bin] {
						return "/usr/bin/" + bin, nil
					}
					return "", exec.ErrNotFound
				},
				Config: config.NewEmpty(),
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error with no harness on PATH, got %+v", res)
				}
				return
			}
			if err != nil {
				t.Fatalf("router.Resolve: %v", err)
			}
			if res.Harness != tc.wantH {
				t.Fatalf("harness = %q, want %q", res.Harness, tc.wantH)
			}
			if res.Source != tc.wantSource {
				t.Fatalf("source = %q, want %q", res.Source, tc.wantSource)
			}
		})
	}
}

// dynamicCandidate models one harness rung's live health/quota reading for the
// target HARNESS_ORDER-driven selector contract documented in
// /tmp/fleet-quota-seamless-report.md.
type dynamicCandidate struct {
	available bool
	quota     quota.QuotaSnapshot
}

// selectDynamicHarness is the reference contract for dynamic selection from
// HARNESS_ORDER + live quota snapshots + health + hysteresis (never hardcoding
// "always agy" or "always opencode"):
//   - If current's probe is non-ok (absent/broken/unknown): hold current.
//   - If current is ok and remaining > HandbackThreshold (0.15): stay/ok.
//   - If current is ok and FailoverThreshold < remaining <= HandbackThreshold:
//     hold current (hysteresis gap, zero flap).
//   - If current is ok and remaining <= FailoverThreshold (0.10) OR unhealthy:
//     pick the first available rung in order whose probe is ok and > 0.15.
//     If none qualify, hold current (no blind switch).
func selectDynamicHarness(order []string, current string, state map[string]dynamicCandidate) string {
	cur, hasCur := state[current]
	if hasCur && cur.available {
		switch cur.quota.State {
		case quota.StateAbsent, quota.StateBroken, quota.StateUnknown:
			return current // fail-safe: never switch blindly on unverifiable probe
		case quota.StateOK:
			if cur.quota.GeminiMinFraction > quota.FailoverThreshold {
				return current // healthy (>0.15) or hysteresis hold (0.10, 0.15]
			}
		}
	}
	for _, h := range order {
		if h == current {
			continue
		}
		cand, ok := state[h]
		if !ok || !cand.available {
			continue
		}
		if cand.quota.State == quota.StateOK && cand.quota.GeminiMinFraction > quota.HandbackThreshold {
			return h
		}
	}
	return current
}

// TestDynamicHarnessSelection_BothDirectionsAndAllRungs exercises the dynamic
// HARNESS_ORDER + live quota + health contract across every rung and both
// failover/recovery directions.
func TestDynamicHarnessSelection_BothDirectionsAndAllRungs(t *testing.T) {
	t.Parallel()

	order := config.DefaultHarnessOrder // opencode, agy, claude, codex, gemini

	okSnap := func(f float64) quota.QuotaSnapshot {
		return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: f}
	}
	badSnap := func(s string, f float64) quota.QuotaSnapshot {
		return quota.QuotaSnapshot{State: s, GeminiMinFraction: f}
	}

	cases := []struct {
		name    string
		current string
		state   map[string]dynamicCandidate
		want    string
	}{
		{
			name:    "agy healthy 98% stays on agy",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.90)},
				"agy":      {available: true, quota: okSnap(0.98)},
			},
			want: "agy",
		},
		{
			name:    "agy exhausted 8% switches dynamically to first healthy rung (opencode)",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.90)},
				"agy":      {available: true, quota: okSnap(0.08)},
				"claude":   {available: true, quota: okSnap(0.80)},
			},
			want: "opencode",
		},
		{
			name:    "agy exhausted 8% with opencode exhausted skips to claude",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.05)},
				"agy":      {available: true, quota: okSnap(0.08)},
				"claude":   {available: true, quota: okSnap(0.80)},
				"codex":    {available: true, quota: okSnap(0.75)},
			},
			want: "claude",
		},
		{
			name:    "agy+opencode+claude exhausted switches dynamically to codex",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.05)},
				"agy":      {available: true, quota: okSnap(0.08)},
				"claude":   {available: false, quota: okSnap(0.80)},
				"codex":    {available: true, quota: okSnap(0.75)},
				"gemini":   {available: true, quota: okSnap(0.70)},
			},
			want: "codex",
		},
		{
			name:    "only gemini healthy switches dynamically to gemini",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.05)},
				"agy":      {available: true, quota: okSnap(0.08)},
				"claude":   {available: true, quota: badSnap(quota.StateBroken, 0.90)},
				"codex":    {available: true, quota: badSnap(quota.StateUnknown, 0.90)},
				"gemini":   {available: true, quota: okSnap(0.60)},
			},
			want: "gemini",
		},
		{
			name:    "hysteresis 12% holds current stand-in (no flap)",
			current: "opencode",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.12)},
				"agy":      {available: true, quota: okSnap(0.95)},
			},
			want: "opencode",
		},
		{
			name:    "stand-in exhausted 8% recovers dynamically back to healthy agy",
			current: "opencode",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.08)},
				"agy":      {available: true, quota: okSnap(0.95)},
			},
			want: "agy",
		},
		{
			name:    "non-ok probe (broken) holds current without blind switch",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.95)},
				"agy":      {available: true, quota: badSnap(quota.StateBroken, 0.01)},
			},
			want: "agy",
		},
		{
			name:    "non-ok probe (absent) holds current without blind switch",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.95)},
				"agy":      {available: true, quota: badSnap(quota.StateAbsent, 0.01)},
			},
			want: "agy",
		},
		{
			name:    "non-ok probe (unknown) holds current without blind switch",
			current: "agy",
			state: map[string]dynamicCandidate{
				"opencode": {available: true, quota: okSnap(0.95)},
				"agy":      {available: true, quota: badSnap(quota.StateUnknown, 0.01)},
			},
			want: "agy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := selectDynamicHarness(order, tc.current, tc.state)
			if got != tc.want {
				t.Fatalf("selectDynamicHarness(current=%q) = %q, want %q", tc.current, got, tc.want)
			}
		})
	}
}
