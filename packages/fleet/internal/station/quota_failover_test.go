package station

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestQuotaFailoverLatch_PersistsAndClearsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)

	srv1 := NewServer(ServerConfig{
		StateDir: dir,
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})
	if failedOver, entries := srv1.QuotaFailoverSnapshot(); failedOver || len(entries) != 0 {
		t.Fatalf("fresh server latch = (%v, %+v), want (false, empty)", failedOver, entries)
	}

	// Use generic provider/harness names to verify no vendor hardcoding.
	want := QuotaFailoverEntry{
		Provider:    "provider-x",
		FromHarness: "harness-a",
		ToHarness:   "harness-b",
		Reason:      "quota_exhausted",
	}
	if err := srv1.SetQuotaFailover("orch-alpha", want); err != nil {
		t.Fatalf("SetQuotaFailover: %v", err)
	}
	if err := srv1.SetQuotaFailover("orch-beta", QuotaFailoverEntry{
		Provider:    "provider-y",
		FromHarness: "harness-c",
		ToHarness:   "harness-d",
	}); err != nil {
		t.Fatalf("SetQuotaFailover beta: %v", err)
	}

	// Simulate restart: new Server backed by the same StateDir.
	srv2 := NewServer(ServerConfig{StateDir: dir})
	failedOver, entries := srv2.QuotaFailoverSnapshot()
	if !failedOver {
		t.Fatalf("restarted server quotaFailedOver = false, want true")
	}
	if len(entries) != 2 {
		t.Fatalf("restarted entries len = %d, want 2", len(entries))
	}
	gotAlpha := entries["orch-alpha"]
	if !gotAlpha.FailedOver || gotAlpha.Provider != "provider-x" ||
		gotAlpha.FromHarness != "harness-a" || gotAlpha.ToHarness != "harness-b" ||
		gotAlpha.Reason != "quota_exhausted" || !gotAlpha.UpdatedAt.Equal(now) {
		t.Fatalf("orch-alpha entry = %+v, want provider-x harness-a->harness-b at %v", gotAlpha, now)
	}
	if resp := srv2.quotaResponse(); !resp.FailedOver {
		t.Fatalf("GET /quota FailedOver = false after restart, want true")
	}

	// Clearing one lineage keeps aggregate latch true while another remains.
	if err := srv2.ClearQuotaFailover("orch-alpha"); err != nil {
		t.Fatalf("ClearQuotaFailover(orch-alpha): %v", err)
	}
	srv3 := NewServer(ServerConfig{StateDir: dir})
	failedOver, entries = srv3.QuotaFailoverSnapshot()
	if !failedOver {
		t.Fatalf("after clearing one peer, aggregate latch = false, want true")
	}
	if _, ok := entries["orch-alpha"]; ok {
		t.Fatalf("orch-alpha still present after clear")
	}
	if _, ok := entries["orch-beta"]; !ok {
		t.Fatalf("orch-beta missing after clearing only orch-alpha")
	}

	// Clearing all lineages resets aggregate and per-peer state across restart.
	if err := srv3.ClearQuotaFailover(""); err != nil {
		t.Fatalf("ClearQuotaFailover(all): %v", err)
	}
	srv4 := NewServer(ServerConfig{StateDir: dir})
	failedOver, entries = srv4.QuotaFailoverSnapshot()
	if failedOver || len(entries) != 0 {
		t.Fatalf("after full clear + restart, got (%v, %+v), want (false, empty)", failedOver, entries)
	}
}

func TestCheckQuota_PersistsFailoverAndHandbackAcrossRestart(t *testing.T) {
	t.Setenv("HERDR_HARNESS_ORDER", "agy opencode")
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOrch1", Name: "fl0-orchestrator-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.gen":     "0",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.lineage": "orch-main",
					"fleet.harness": "agy",
				},
			},
		},
	}

	srv1 := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: dir,
		Options: ServerOptions{
			Now: func() time.Time { return now },
			QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
				return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: 0.05}
			},
			QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
				return nil
			},
			HandbackPreflight: func(ctx context.Context) error { return nil },
		},
	})
	if err := srv1.CheckQuota(context.Background()); err != nil {
		t.Fatalf("failover CheckQuota: %v", err)
	}

	// Restart while quota is still exhausted; new server must remember latch
	// even if live label hasn't flipped yet.
	var cycles []quotaCycleCall
	srv2 := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: dir,
		Options: ServerOptions{
			Now: func() time.Time { return now },
			QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
				return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: 0.05}
			},
			QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
				cycles = append(cycles, quotaCycleCall{addr, harness, model})
				return nil
			},
			HandbackPreflight: func(ctx context.Context) error { return nil },
		},
	})
	if !srv2.quotaFailedOver {
		t.Fatalf("restarted server did not restore quotaFailedOver=true")
	}
	if err := srv2.CheckQuota(context.Background()); err != nil {
		t.Fatalf("post-restart CheckQuota: %v", err)
	}
	if len(cycles) != 0 {
		t.Fatalf("restarted server double-failed-over: cycles=%+v, want 0", cycles)
	}

	// Refill past hysteresis after cooldown elapses triggers handback and persists cleared latch.
	now = now.Add(DefaultQuotaCooldown)
	srv2.quotaFunc = func(ctx context.Context) quota.QuotaSnapshot {
		return quota.QuotaSnapshot{State: quota.StateOK, Source: "agy-usage", GeminiMinFraction: 0.50}
	}
	if err := srv2.CheckQuota(context.Background()); err != nil {
		t.Fatalf("handback CheckQuota: %v", err)
	}
	if len(cycles) != 1 || cycles[0].harness != "agy" {
		t.Fatalf("handback cycles = %+v, want 1 cycle to agy", cycles)
	}

	srv3 := NewServer(ServerConfig{StateDir: dir})
	if failedOver, entries := srv3.QuotaFailoverSnapshot(); failedOver || len(entries) != 0 {
		t.Fatalf("after handback + restart, got (%v, %+v), want (false, empty)", failedOver, entries)
	}
}

func TestQuotaFailoverLatch_RejectsUnsupportedSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "quota", "failover.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"schema_version":99,"failed_over":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ServerConfig{StateDir: dir})
	if srv.quotaFailedOver {
		t.Fatalf("unsupported schema_version must not load failed_over=true")
	}
}
