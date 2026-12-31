package station

import (
	"context"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestCheckQuota_F3_PreservesExplicitNonAgyPin(t *testing.T) {
	t.Setenv("HERDR_HARNESS_ORDER", "agy opencode claude")

	cases := []struct {
		name string
		frac float64
	}{
		{name: "healthy gemini does not hand back explicit claude", frac: 0.50},
		{name: "hysteresis band does not infer latch for explicit claude", frac: 0.12},
		{name: "exhausted gemini does not fail over explicit claude", frac: 0.05},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{
				terms: []hc.Terminal{
					{
						Address: "tClaude", Name: "fl0-orchestrator-1", State: "live",
						Status: &hc.Status{State: "idle"},
						Labels: map[string]string{
							"fleet":         "1",
							"fleet.gen":     "0",
							"fleet.lane":    "fleet-orchestrator",
							"fleet.lineage": "lin-claude",
							"fleet.harness": "claude",
						},
					},
				},
			}
			var cycles []quotaCycleCall
			preflightCalled := false
			srv := NewServer(ServerConfig{
				HC:       hc.New(runner),
				StateDir: t.TempDir(),
				Options: ServerOptions{
					QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
						return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: tc.frac}
					},
					QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
						cycles = append(cycles, quotaCycleCall{addr, harness, model})
						return nil
					},
					HandbackPreflight: func(ctx context.Context) error {
						preflightCalled = true
						return nil
					},
				},
			})
			if err := srv.CheckQuota(context.Background()); err != nil {
				t.Fatalf("CheckQuota: %v", err)
			}
			if preflightCalled {
				t.Fatalf("handback preflight must not be called for explicit claude without failover latch")
			}
			if len(cycles) != 0 {
				t.Fatalf("cycles = %+v, want 0 (explicit claude preserved)", cycles)
			}
			failedOver, entries := srv.QuotaFailoverSnapshot()
			if failedOver || len(entries) != 0 {
				t.Fatalf("failover snapshot = (%v, %+v), want (false, empty)", failedOver, entries)
			}
		})
	}
}

func TestCheckQuota_F4_FlappingCooldownSuppressesRepeatedCutovers(t *testing.T) {
	t.Setenv("HERDR_HARNESS_ORDER", "agy opencode")
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	frac := 0.09

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOrch", Name: "fl0-orchestrator-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.gen":     "0",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.lineage": "lin-flap",
					"fleet.harness": "agy",
				},
			},
		},
	}

	var cycles []quotaCycleCall
	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: dir,
		Options: ServerOptions{
			Now: func() time.Time { return now },
			QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
				return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: frac}
			},
			QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
				cycles = append(cycles, quotaCycleCall{addr, harness, model})
				runner.terms[0].Labels["fleet.harness"] = harness
				return nil
			},
			HandbackPreflight: func(ctx context.Context) error { return nil },
		},
	})

	// Alternating 9% -> 16% -> 9% -> 16% within the default 10m cooldown
	// must only cut over once (initial failover).
	sequence := []struct {
		offset time.Duration
		frac   float64
	}{
		{0 * time.Minute, 0.09},
		{2 * time.Minute, 0.16},
		{4 * time.Minute, 0.09},
		{6 * time.Minute, 0.16},
	}
	base := now
	for _, step := range sequence {
		now = base.Add(step.offset)
		frac = step.frac
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota at +%v (frac=%.2f): %v", step.offset, step.frac, err)
		}
	}
	if len(cycles) != 1 {
		t.Fatalf("cycles within cooldown = %d (%+v), want 1", len(cycles), cycles)
	}
	if cycles[0].harness != "opencode" {
		t.Fatalf("initial failover harness = %q, want opencode", cycles[0].harness)
	}
	if !srv.quotaFailedOver {
		t.Fatalf("expected latch to remain true while handback is suppressed by cooldown")
	}

	// Simulate restart within cooldown window: persisted cooldown must still hold.
	now = base.Add(9 * time.Minute)
	frac = 0.16
	srvRestarted := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: dir,
		Options: ServerOptions{
			Now: func() time.Time { return now },
			QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
				return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: frac}
			},
			QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
				cycles = append(cycles, quotaCycleCall{addr, harness, model})
				runner.terms[0].Labels["fleet.harness"] = harness
				return nil
			},
			HandbackPreflight: func(ctx context.Context) error { return nil },
		},
	})
	if err := srvRestarted.CheckQuota(context.Background()); err != nil {
		t.Fatalf("restarted CheckQuota within cooldown: %v", err)
	}
	if len(cycles) != 1 {
		t.Fatalf("restarted server bypassed cooldown: cycles = %d (%+v), want 1", len(cycles), cycles)
	}

	// Once cooldown elapses (10m), 16% triggers handback (2nd cutover).
	now = base.Add(DefaultQuotaCooldown)
	if err := srvRestarted.CheckQuota(context.Background()); err != nil {
		t.Fatalf("CheckQuota after cooldown: %v", err)
	}
	if len(cycles) != 2 || cycles[1].harness != "agy" {
		t.Fatalf("after cooldown, cycles = %+v, want 2nd cycle to agy", cycles)
	}

	// Immediate drop back to 9% after handback is suppressed by cooldown.
	now = base.Add(DefaultQuotaCooldown + time.Minute)
	frac = 0.09
	if err := srvRestarted.CheckQuota(context.Background()); err != nil {
		t.Fatalf("CheckQuota immediate re-drop: %v", err)
	}
	if len(cycles) != 2 {
		t.Fatalf("immediate re-drop after handback was not suppressed: cycles = %+v", cycles)
	}
}

func TestCheckQuota_F4_ConfigurableCooldown(t *testing.T) {
	t.Setenv("HERDR_HARNESS_ORDER", "agy opencode")
	now := time.Date(2026, 12, 31, 13, 0, 0, 0, time.UTC)
	base := now
	frac := 0.05

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOrch", Name: "fl0-orchestrator-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.gen":     "0",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.lineage": "lin-custom",
					"fleet.harness": "agy",
				},
			},
		},
	}

	var cycles []quotaCycleCall
	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			Now:           func() time.Time { return now },
			QuotaCooldown: 2 * time.Minute,
			QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
				return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: frac}
			},
			QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
				cycles = append(cycles, quotaCycleCall{addr, harness, model})
				runner.terms[0].Labels["fleet.harness"] = harness
				return nil
			},
			HandbackPreflight: func(ctx context.Context) error { return nil },
		},
	})

	if err := srv.CheckQuota(context.Background()); err != nil {
		t.Fatalf("failover CheckQuota: %v", err)
	}
	if len(cycles) != 1 {
		t.Fatalf("cycles = %d, want 1", len(cycles))
	}

	now = base.Add(90 * time.Second)
	frac = 0.50
	if err := srv.CheckQuota(context.Background()); err != nil {
		t.Fatalf("CheckQuota inside custom cooldown: %v", err)
	}
	if len(cycles) != 1 {
		t.Fatalf("expected suppression at 90s with 2m cooldown, cycles = %+v", cycles)
	}

	now = base.Add(2 * time.Minute)
	if err := srv.CheckQuota(context.Background()); err != nil {
		t.Fatalf("CheckQuota after custom cooldown: %v", err)
	}
	if len(cycles) != 2 || cycles[1].harness != "agy" {
		t.Fatalf("expected handback at 2m with 2m cooldown, cycles = %+v", cycles)
	}
}
