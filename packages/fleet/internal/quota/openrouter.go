package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// DefaultOpenRouterCreditsEndpoint is the OpenRouter credits balance endpoint.
const DefaultOpenRouterCreditsEndpoint = "https://openrouter.ai/api/v1/credits"

// maxOpenRouterBodyBytes caps how many bytes are read from the credits response.
const maxOpenRouterBodyBytes = 64 * 1024

type openRouterCreditsPayload struct {
	Data *struct {
		TotalCredits *float64 `json:"total_credits"`
		TotalUsage   *float64 `json:"total_usage"`
	} `json:"data"`
}

// FetchOpenRouterBalance fetches OpenRouter account credits over HTTP and
// returns a balance-kind ProviderBudgetSnapshot alongside its four-state
// verdict (StateAbsent, StateOK, or StateUnknown).
//
// A missing or whitespace-only apiKey returns StateAbsent without issuing an
// HTTP request. Any request, HTTP 4xx/5xx, read, or JSON parse failure returns
// StateUnknown and never leaks apiKey in Detail.
func FetchOpenRouterBalance(ctx context.Context, endpoint, apiKey string, now time.Time, maxAge time.Duration) (ProviderBudgetSnapshot, string) {
	if now.IsZero() {
		now = time.Now().UTC()
	}

	snap := ProviderBudgetSnapshot{
		Provider:  "openrouter",
		Harness:   "opencode",
		Kind:      BudgetKindBalance,
		State:     StateUnknown,
		CheckedAt: now,
		MaxAge:    maxAge,
	}

	key := strings.TrimSpace(apiKey)
	if key == "" {
		snap.State = StateAbsent
		snap.Detail = "openrouter api key absent"
		return snap, snap.State
	}

	target := strings.TrimSpace(endpoint)
	if target == "" {
		target = DefaultOpenRouterCreditsEndpoint
	}

	if ctx == nil {
		ctx = context.Background()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		snap.Detail = "openrouter request build failed: " + redactSecret(err.Error(), key)
		return snap, snap.State
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: ProbeTimeout}
	resp, err := client.Do(req)
	if err != nil {
		snap.Detail = "openrouter credits request failed: " + redactSecret(err.Error(), key)
		return snap, snap.State
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		snap.Detail = fmt.Sprintf("openrouter credits request returned status %d", resp.StatusCode)
		return snap, snap.State
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenRouterBodyBytes))
	if err != nil {
		snap.Detail = "openrouter credits read failed: " + redactSecret(err.Error(), key)
		return snap, snap.State
	}

	var payload openRouterCreditsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		snap.Detail = "openrouter credits json parse failed: " + redactSecret(err.Error(), key)
		return snap, snap.State
	}
	if payload.Data == nil || payload.Data.TotalCredits == nil || payload.Data.TotalUsage == nil {
		snap.Detail = "openrouter credits payload missing data.total_credits or data.total_usage"
		return snap, snap.State
	}

	totalCredits := *payload.Data.TotalCredits
	totalUsage := *payload.Data.TotalUsage
	if math.IsNaN(totalCredits) || math.IsInf(totalCredits, 0) ||
		math.IsNaN(totalUsage) || math.IsInf(totalUsage, 0) {
		snap.Detail = "openrouter credits payload contains non-finite numbers"
		return snap, snap.State
	}

	remaining := totalCredits - totalUsage
	snap.State = StateOK
	snap.RemainingAmount = &remaining
	snap.SpendCap = &totalCredits
	snap.Currency = "USD"
	return snap, snap.State
}

func redactSecret(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[REDACTED]")
}
