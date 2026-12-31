package station

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestCheckQuota_MultiOrchestrator(t *testing.T) {
	t.Run("skips non-agy peer without masking agy peer on failover", func(t *testing.T) {
		t.Setenv("HERDR_HARNESS_ORDER", "agy opencode claude")
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOrch1", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "personal-tasks",
						"fleet.harness": "claude",
					},
				},
				{
					Address: "tOrch2", Name: "fl0-orchestrator-2", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "worklog-orchestrator",
						"fleet.harness": "agy",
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
			t.Fatalf("cycles = %+v, want 1 (only tOrch2 on agy)", got)
		}
		if got[0].addr != "tOrch2" {
			t.Fatalf("cycled addr = %q, want tOrch2", got[0].addr)
		}
		if got[0].harness != "opencode" {
			t.Fatalf("cycled harness = %q, want opencode", got[0].harness)
		}
	})

	t.Run("fails over and hands back all live agy orchestrators", func(t *testing.T) {
		t.Setenv("HERDR_HARNESS_ORDER", "agy opencode")
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOrch1", Name: "fl0-orchestrator-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "orch-a",
						"fleet.harness": "agy",
					},
				},
				{
					Address: "tOrch2", Name: "fl0-orchestrator-2", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.gen":     "0",
						"fleet.lane":    "fleet-orchestrator",
						"fleet.lineage": "orch-b",
						"fleet.harness": "agy",
					},
				},
			},
		}
		var mu sync.Mutex
		var got []quotaCycleCall
		now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
		frac := 0.05
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				Now: func() time.Time { return now },
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: frac}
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
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("failover CheckQuota: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("failover cycles = %+v, want 2", got)
		}
		if !srv.quotaFailedOver {
			t.Fatalf("expected aggregate quotaFailedOver=true")
		}

		got = nil
		frac = 0.50
		now = now.Add(DefaultQuotaCooldown)
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("handback CheckQuota: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("handback cycles = %+v, want 2", got)
		}
		if srv.quotaFailedOver {
			t.Fatalf("expected aggregate quotaFailedOver=false after both handed back")
		}
	})
}
