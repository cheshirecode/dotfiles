package station

import (
	"context"
	"sync"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestCheckQuota_DynamicHarnessOrderSelection(t *testing.T) {
	t.Run("failover uses first alternative in HERDR_HARNESS_ORDER without leaking opencode model", func(t *testing.T) {
		t.Setenv("HERDR_HARNESS_ORDER", "claude opencode agy")
		runner := quotaRunner() // live orchestrator on agy
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.05}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("cycles = %v, want 1", got)
		}
		if got[0].harness != "claude" {
			t.Fatalf("failover harness = %q, want %q from HERDR_HARNESS_ORDER", got[0].harness, "claude")
		}
		if got[0].model != "" {
			t.Fatalf("failover model = %q, want empty for claude", got[0].model)
		}
	})

	t.Run("handback uses HERDR_HARNESS_ORDER when default handback harness is absent", func(t *testing.T) {
		t.Setenv("HERDR_HARNESS_ORDER", "claude codex")
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOrch", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "lin-orch",
						"fleet.harness": "claude",
					},
				},
			},
		}
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.50}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
				HandbackPreflight: func(ctx context.Context) error { return nil },
			},
		})
		srv.quotaFailedOver = true
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("cycles = %v, want 1", got)
		}
		if got[0].harness != "codex" {
			t.Fatalf("handback harness = %q, want %q from HERDR_HARNESS_ORDER", got[0].harness, "codex")
		}
		if got[0].model != "" {
			t.Fatalf("handback model = %q, want empty", got[0].model)
		}
	})
}

func TestCheckQuota_ReconcilesLatchAfterRestart(t *testing.T) {
	t.Parallel()

	t.Run("restart on non-primary harness without latch does not infer failover", func(t *testing.T) {
		t.Parallel()
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOrch", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "lin-orch",
						"fleet.harness": "opencode",
					},
				},
			},
		}
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.12}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					got = append(got, quotaCycleCall{addr, harness, model})
					return nil
				},
			},
		})
		if srv.quotaFailedOver {
			t.Fatal("precondition: fresh server must start with quotaFailedOver=false")
		}
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("cycles = %v, want 0 without explicit latch", got)
		}
		if srv.quotaFailedOver {
			t.Fatalf("quotaFailedOver = true, want false (must not infer failover solely from live label)")
		}
	})

	t.Run("restart on stand-in with persisted latch and quota refilled >15% hands back automatically", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOrch", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "lin-orch",
						"fleet.harness": "opencode",
					},
				},
			},
		}
		preflightCalled := false
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: dir,
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.25}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					got = append(got, quotaCycleCall{addr, harness, model})
					return nil
				},
				HandbackPreflight: func(ctx context.Context) error {
					preflightCalled = true
					return nil
				},
			},
		})
		if err := srv.SetQuotaFailover("lin-orch", QuotaFailoverEntry{
			Provider:    "agy-usage",
			FromHarness: "agy",
			ToHarness:   "opencode",
			Reason:      "quota_exhausted",
		}); err != nil {
			t.Fatalf("SetQuotaFailover: %v", err)
		}
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if !preflightCalled {
			t.Fatal("handback preflight was not called after restart recovery")
		}
		if len(got) != 1 {
			t.Fatalf("cycles = %v, want 1 handback cycle", got)
		}
		if got[0].harness != QuotaHandbackHarness {
			t.Fatalf("handback harness = %q, want %q", got[0].harness, QuotaHandbackHarness)
		}
		if got[0].model != "" {
			t.Fatalf("handback model = %q, want empty", got[0].model)
		}
		if srv.quotaFailedOver {
			t.Fatal("quotaFailedOver latch should be cleared after handback")
		}
	})
}
