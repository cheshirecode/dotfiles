package station

import (
	"context"
	"strings"
	"time"

	"github.com/cheshirecode/fleet/internal/quota"
)

const (
	openRouterAPIKeyEnv   = "OPENROUTER_API_KEY"
	openRouterEndpointEnv = "OPENROUTER_CREDITS_ENDPOINT"
)

// defaultBudgetSnapshots builds the default multi-provider budget snapshot map
// for station when ServerOptions.BudgetSnapsFunc is nil. It wires the cached
// Gemini snapshot (when present) and OpenRouter account credits using
// per-provider thresholds and max-age settings from ProviderBudgetConfigFromEnv.
//
// When OPENROUTER_API_KEY is absent or whitespace-only, OpenRouter is reported
// as quota.StateAbsent without issuing any HTTP request. The API key is never
// printed or logged.
func (s *Server) defaultBudgetSnapshots(ctx context.Context, geminiSnap *quota.QuotaSnapshot, now time.Time) map[string]quota.ProviderBudgetSnapshot {
	snaps := collectDefaultBudgetSnapshots(ctx, geminiSnap, now, s.getenv)
	s.cacheBudgetSnapshots(snaps)
	return snaps
}

func collectDefaultBudgetSnapshots(ctx context.Context, geminiSnap *quota.QuotaSnapshot, now time.Time, getenv func(string) string) map[string]quota.ProviderBudgetSnapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}

	snaps := make(map[string]quota.ProviderBudgetSnapshot, 2)

	if geminiSnap != nil {
		gemCfg := quota.ProviderBudgetConfigFromEnv("gemini", getenv)
		pb := quota.SnapshotToProviderBudget(*geminiSnap)
		pb.MaxAge = gemCfg.MaxAge
		pb.BudgetState = pb.ComputeBudgetState(now)
		snaps[pb.Harness] = pb
	}

	var apiKey, endpoint string
	if getenv != nil {
		apiKey = strings.TrimSpace(getenv(openRouterAPIKeyEnv))
		endpoint = strings.TrimSpace(getenv(openRouterEndpointEnv))
	}
	orCfg := quota.ProviderBudgetConfigFromEnv("openrouter", getenv)
	orSnap, _ := quota.FetchOpenRouterBalance(ctx, endpoint, apiKey, now, orCfg.MaxAge)
	orSnap.MinBalance = orCfg.Failover
	orSnap.RefillBalance = orCfg.Handback
	orSnap.BudgetState = orSnap.ComputeBudgetState(now)
	snaps[orSnap.Harness] = orSnap

	return snaps
}
