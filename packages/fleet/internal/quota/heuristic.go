package quota

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// BudgetMode controls whether EvaluateBudgetSwitch is bypassed, runs in
// advisory shadow mode, or enforces failover switches.
type BudgetMode string

const (
	// BudgetModeOff disables the opt-in budget heuristic (default).
	BudgetModeOff BudgetMode = "0"
	// BudgetModeShadow computes advisory shadow_switch decisions without
	// mutating the caller's selected harness.
	BudgetModeShadow BudgetMode = "shadow"
	// BudgetModeEnforce emits actionable switch decisions when current is
	// exhausted and an eligible fallback exceeds HandbackThreshold.
	BudgetModeEnforce BudgetMode = "1"
)

// Action values reported by BudgetDecision.Action.
const (
	ActionHold         = "hold"
	ActionSwitch       = "switch"
	ActionShadowSwitch = "shadow_switch"
)

// ExhaustedReasonPrefix prefixes the deferral reason emitted when a provider
// budget is exhausted with no qualifying fallback (ADR-0028 §3).
const ExhaustedReasonPrefix = "provider_budget_exhausted:"

// BudgetKind values for ProviderBudgetSnapshot.Kind (ADR-0028 §1).
// An empty Kind defaults to BudgetKindPercent for backward compatibility.
const (
	BudgetKindPercent = "percent"
	BudgetKindBalance = "balance"
)

// BudgetState values for ProviderBudgetSnapshot.BudgetState (ADR-0028 §1).
// Valid only when probe State == StateOK and the snapshot is not stale.
const (
	BudgetStateOK        = "ok"
	BudgetStateLow       = "low"
	BudgetStateExhausted = "exhausted"
)

// ProviderBudgetSnapshot is a provider-agnostic quota/budget snapshot keyed
// by harness. Named to avoid colliding with station.BudgetSnapshot.
type ProviderBudgetSnapshot struct {
	Provider          string        `json:"provider"`
	Harness           string        `json:"harness"`
	Kind              string        `json:"kind,omitempty"`             // "percent" (default) | "balance"
	State             string        `json:"state"`                      // ok | broken | absent | unknown
	BudgetState       string        `json:"budget_state,omitempty"`     // ok | low | exhausted (valid when State == ok)
	RemainingFraction float64       `json:"remaining_fraction"`
	RemainingAmount   *float64      `json:"remaining_amount,omitempty"` // balance unit (nil = unset)
	SpendCap          *float64      `json:"spend_cap,omitempty"`        // optional spend cap for balance unit
	Currency          string        `json:"currency,omitempty"`         // e.g. "USD"
	PeriodReset       string        `json:"period_reset,omitempty"`     // optional RFC3339 or period reset label
	MinBalance        *float64      `json:"min_balance,omitempty"`      // balance failover/exhausted edge (opt-in)
	RefillBalance     *float64      `json:"refill_balance,omitempty"`   // balance refill/handback edge (opt-in)
	ResetTime         string        `json:"reset_time,omitempty"`
	Detail            string        `json:"detail,omitempty"`
	CheckedAt         time.Time     `json:"checked_at,omitempty"`
	MaxAge            time.Duration `json:"max_age,omitempty"`
}

// EffectiveKind returns the normalized budget kind, defaulting empty values
// to BudgetKindPercent for backward compatibility with percent/Gemini snapshots.
func (s ProviderBudgetSnapshot) EffectiveKind() string {
	if strings.EqualFold(strings.TrimSpace(s.Kind), BudgetKindBalance) {
		return BudgetKindBalance
	}
	return BudgetKindPercent
}

// ComputeBudgetState classifies a fresh StateOK snapshot as ok, low, or
// exhausted using kind-specific hysteresis edges (ADR-0028 §§1-2). Non-ok or
// stale probes, and balance snapshots missing remaining_amount or either
// hysteresis threshold, return "" so callers never treat unconfigured or
// broken probes as healthy or exhausted.
func (s ProviderBudgetSnapshot) ComputeBudgetState(now time.Time) string {
	if s.effectiveState(now) != StateOK {
		return ""
	}
	if s.EffectiveKind() == BudgetKindBalance {
		if s.RemainingAmount == nil || s.MinBalance == nil || s.RefillBalance == nil {
			return ""
		}
		amt := *s.RemainingAmount
		switch {
		case amt <= *s.MinBalance:
			return BudgetStateExhausted
		case amt <= *s.RefillBalance:
			return BudgetStateLow
		default:
			return BudgetStateOK
		}
	}
	switch {
	case s.RemainingFraction <= FailoverThreshold:
		return BudgetStateExhausted
	case s.RemainingFraction <= HandbackThreshold:
		return BudgetStateLow
	default:
		return BudgetStateOK
	}
}

// ProviderForHarnessModel maps a (harness, model) pair to its logical budget
// provider/pool (ADR-0028 §1). Empty or unrecognized inputs return "".
// Single-provider harnesses ("agy", "claude", "codex") always map to their
// own pool; "opencode" and unknown/empty harnesses inspect explicit model
// prefixes before falling back to the harness default.
func ProviderForHarnessModel(harness, model string) string {
	h := strings.ToLower(strings.TrimSpace(harness))
	m := strings.ToLower(strings.TrimSpace(model))

	switch h {
	case "agy", "gemini":
		return "gemini"
	case "claude":
		return "anthropic"
	case "codex":
		return "openai"
	}

	if m != "" {
		switch {
		case strings.HasPrefix(m, "openrouter/"):
			return "openrouter"
		case strings.HasPrefix(m, "anthropic/"), strings.HasPrefix(m, "claude-"):
			return "anthropic"
		case strings.HasPrefix(m, "openai/"), strings.HasPrefix(m, "gpt-"),
			strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
			return "openai"
		case strings.HasPrefix(m, "google/"), strings.HasPrefix(m, "gemini-"), strings.HasPrefix(m, "gemini/"):
			return "gemini"
		}
	}

	if h == "opencode" {
		return "openrouter"
	}
	return ""
}

// IsStale reports whether the snapshot has both a non-zero CheckedAt and a
// positive MaxAge and now is strictly past CheckedAt + MaxAge. Snapshots
// without CheckedAt or MaxAge are never treated as stale (opt-in staleness).
func (s ProviderBudgetSnapshot) IsStale(now time.Time) bool {
	if s.CheckedAt.IsZero() || s.MaxAge <= 0 {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return now.Sub(s.CheckedAt) > s.MaxAge
}

// effectiveState returns the snapshot's four-state verdict, degrading stale
// snapshots to StateUnknown so callers never trigger false failover on old data.
func (s ProviderBudgetSnapshot) effectiveState(now time.Time) string {
	if s.State == "" {
		return StateUnknown
	}
	if s.IsStale(now) {
		return StateUnknown
	}
	return s.State
}

// SnapshotToProviderBudget maps a Gemini QuotaSnapshot onto the
// provider-agnostic ProviderBudgetSnapshot envelope consumed by
// EvaluateBudgetSwitch (ADR-0028 §1). RemainingFraction carries
// snap.GeminiMinFraction and is only meaningful when State == StateOK; the
// envelope keeps the snapshot's four-state discipline rather than collapsing
// a non-ok probe into ok. ResetTime is the earliest non-empty bucket reset
// across the snapshot (or "").
func SnapshotToProviderBudget(snap QuotaSnapshot) ProviderBudgetSnapshot {
	state := snap.State
	if state == "" {
		state = StateUnknown
	}
	return ProviderBudgetSnapshot{
		Provider:          "gemini",
		Harness:           "agy",
		State:             state,
		RemainingFraction: snap.GeminiMinFraction,
		ResetTime:         earliestResetTime(snap.GeminiBuckets),
		Detail:            snap.Detail,
		CheckedAt:         snap.When,
	}
}

// earliestResetTime returns the earliest non-empty ResetTime across buckets,
// or "" when none carries one. RFC3339-parseable values compare
// chronologically (so mixed UTC offsets still order by wall time); otherwise
// strings fall back to lexicographic order so a malformed payload still
// yields a deterministic pick.
func earliestResetTime(buckets []Bucket) string {
	earliest := ""
	var earliestAt time.Time
	for _, b := range buckets {
		rt := strings.TrimSpace(b.ResetTime)
		if rt == "" {
			continue
		}
		if earliest == "" {
			earliest, earliestAt = rt, parseResetTime(rt)
			continue
		}
		if ts := parseResetTime(rt); !ts.IsZero() {
			if earliestAt.IsZero() || ts.Before(earliestAt) {
				earliest, earliestAt = rt, ts
			}
		} else if earliestAt.IsZero() && rt < earliest {
			earliest = rt
		}
	}
	return earliest
}

// parseResetTime parses an RFC3339 reset timestamp, returning the zero time
// for anything unparseable.
func parseResetTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// BudgetDecision is the deterministic outcome of EvaluateBudgetSwitch.
type BudgetDecision struct {
	Mode              BudgetMode `json:"mode"`
	Action            string     `json:"action"` // hold | switch | shadow_switch
	FromHarness       string     `json:"from_harness"`
	ToHarness         string     `json:"to_harness"`
	Reason            string     `json:"reason"`
	RemainingFraction float64    `json:"remaining_fraction"`
}

// ParseBudgetMode parses a raw BUDGET_AWARE_HEURISTIC value into a BudgetMode.
// Unknown or empty values safely default to BudgetModeOff.
func ParseBudgetMode(raw string) BudgetMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "shadow":
		return BudgetModeShadow
	case "1", "true", "on":
		return BudgetModeEnforce
	default:
		return BudgetModeOff
	}
}

// EvaluateBudgetSwitch evaluates whether to hold on current, emit an advisory
// shadow_switch, or switch to the first eligible harness in order using the
// current UTC time for staleness checks.
func EvaluateBudgetSwitch(order []string, current string, snaps map[string]ProviderBudgetSnapshot, mode BudgetMode) BudgetDecision {
	return EvaluateBudgetSwitchAt(order, current, snaps, mode, time.Now().UTC())
}

// EvaluateBudgetSwitchAt evaluates whether to hold on current, emit an advisory
// shadow_switch, or switch to the first eligible harness in order at now.
//
// Fail-safe rules:
//   - BudgetModeOff (or any unrecognized mode) always returns hold.
//   - Missing, absent, broken, unknown, or stale probe for current always
//     returns hold.
//   - current ok with RemainingFraction > FailoverThreshold returns hold
//     (covering both healthy and the (FailoverThreshold, HandbackThreshold]
//     hysteresis band).
//   - current ok with RemainingFraction <= FailoverThreshold scans order for
//     the first h != current with fresh State == StateOK and
//     RemainingFraction > HandbackThreshold.
func EvaluateBudgetSwitchAt(order []string, current string, snaps map[string]ProviderBudgetSnapshot, mode BudgetMode, now time.Time) BudgetDecision {
	if mode != BudgetModeShadow && mode != BudgetModeEnforce {
		return BudgetDecision{
			Mode:        BudgetModeOff,
			Action:      ActionHold,
			FromHarness: current,
			ToHarness:   current,
			Reason:      "budget heuristic disabled",
		}
	}

	cur, ok := snaps[current]
	if !ok {
		return BudgetDecision{
			Mode:        mode,
			Action:      ActionHold,
			FromHarness: current,
			ToHarness:   current,
			Reason:      "missing probe snapshot for " + current,
		}
	}

	state := cur.effectiveState(now)
	if state != StateOK {
		reason := "current probe state " + state + " is not actionable"
		if cur.IsStale(now) {
			reason = "current probe snapshot stale (treated as unknown)"
		}
		return BudgetDecision{
			Mode:              mode,
			Action:            ActionHold,
			FromHarness:       current,
			ToHarness:         current,
			Reason:            reason,
			RemainingFraction: cur.RemainingFraction,
		}
	}

	curBudgetState := cur.ComputeBudgetState(now)
	if cur.EffectiveKind() == BudgetKindBalance && curBudgetState == "" {
		return BudgetDecision{
			Mode:              mode,
			Action:            ActionHold,
			FromHarness:       current,
			ToHarness:         current,
			Reason:            "current balance thresholds unset; not actionable",
			RemainingFraction: cur.RemainingFraction,
		}
	}
	if curBudgetState != BudgetStateExhausted {
		reason := "current remaining fraction above failover threshold"
		if cur.EffectiveKind() == BudgetKindBalance {
			reason = "current remaining balance above failover threshold"
			if curBudgetState == BudgetStateLow {
				reason = "current remaining balance in hysteresis band"
			}
		} else if curBudgetState == BudgetStateLow {
			reason = "current remaining fraction in hysteresis band"
		}
		return BudgetDecision{
			Mode:              mode,
			Action:            ActionHold,
			FromHarness:       current,
			ToHarness:         current,
			Reason:            reason,
			RemainingFraction: cur.RemainingFraction,
		}
	}

	for _, h := range order {
		if h == current {
			continue
		}
		cand, exists := snaps[h]
		if !exists || cand.ComputeBudgetState(now) != BudgetStateOK {
			continue
		}
		action := ActionSwitch
		reason := "current exhausted; switching to " + h
		if mode == BudgetModeShadow {
			action = ActionShadowSwitch
			reason = "current exhausted; shadow recommendation " + h
		}
		return BudgetDecision{
			Mode:              mode,
			Action:            action,
			FromHarness:       current,
			ToHarness:         h,
			Reason:            reason,
			RemainingFraction: cur.RemainingFraction,
		}
	}

	return BudgetDecision{
		Mode:              mode,
		Action:            ActionHold,
		FromHarness:       current,
		ToHarness:         current,
		Reason:            "current exhausted but no qualifying fallback above handback threshold",
		RemainingFraction: cur.RemainingFraction,
	}
}

// BudgetExhaustedReason reports whether decision represents an exhausted
// current provider with no qualifying fallback in BudgetModeEnforce. When
// true, it returns ("provider_budget_exhausted:<provider>", true). Stale or
// non-ok snapshots, shadow/off modes, and switch decisions always return false.
func BudgetExhaustedReason(decision BudgetDecision, snaps map[string]ProviderBudgetSnapshot, now time.Time) (string, bool) {
	if decision.Mode != BudgetModeEnforce || decision.Action != ActionHold {
		return "", false
	}
	cur, ok := snaps[decision.FromHarness]
	if !ok || cur.ComputeBudgetState(now) != BudgetStateExhausted {
		return "", false
	}
	provider := strings.TrimSpace(cur.Provider)
	if provider == "" {
		provider = strings.TrimSpace(decision.FromHarness)
	}
	if provider == "" {
		return "", false
	}
	return ExhaustedReasonPrefix + provider, true
}

// DefaultBudgetMaxAge is the default snapshot freshness window (ADR-0028 §1).
const DefaultBudgetMaxAge = 2 * time.Minute

// ProviderBudgetConfig holds per-provider budget threshold and freshness
// settings resolved from environment variables (ADR-0028 §4).
// Failover and Handback are nil when unset (required for opt-in balance
// providers so absent thresholds are never fabricated into a dollar floor).
type ProviderBudgetConfig struct {
	Provider string        `json:"provider"`
	Failover *float64      `json:"failover,omitempty"`
	Handback *float64      `json:"handback,omitempty"`
	MaxAge   time.Duration `json:"max_age,omitempty"`
}

// ProviderBudgetConfigFromEnv parses optional per-provider ADR-0028 §4 env
// keys:
//   - BUDGET_<PROVIDER>_FAILOVER
//   - BUDGET_<PROVIDER>_HANDBACK
//   - BUDGET_<PROVIDER>_MAX_AGE
//
// The provider token is normalized case-insensitively (non-alphanumeric
// separators collapse to single underscores). Defaults match ADR-0028 §§1-2:
// MaxAge defaults to DefaultBudgetMaxAge; "gemini" (percent) defaults to
// FailoverThreshold / HandbackThreshold; other providers leave Failover and
// Handback nil until explicitly configured. Invalid, non-finite, negative,
// out-of-range (percent > 1), non-positive duration, or inverted
// (failover > handback) overrides are ignored cleanly.
func ProviderBudgetConfigFromEnv(provider string, getenv func(string) string) ProviderBudgetConfig {
	rawProvider := strings.ToLower(strings.TrimSpace(provider))
	token := normalizeProviderToken(provider)
	isPercent := rawProvider == "gemini"

	var defaultFailover, defaultHandback *float64
	if isPercent {
		f := FailoverThreshold
		h := HandbackThreshold
		defaultFailover = &f
		defaultHandback = &h
	}

	cfg := ProviderBudgetConfig{
		Provider: rawProvider,
		Failover: defaultFailover,
		Handback: defaultHandback,
		MaxAge:   DefaultBudgetMaxAge,
	}
	if getenv == nil || token == "" {
		return cfg
	}

	prefix := "BUDGET_" + token + "_"

	failoverSet := false
	handbackSet := false
	if v, ok := parseBudgetThreshold(getenv(prefix+"FAILOVER"), isPercent); ok {
		cfg.Failover = &v
		failoverSet = true
	}
	if v, ok := parseBudgetThreshold(getenv(prefix+"HANDBACK"), isPercent); ok {
		cfg.Handback = &v
		handbackSet = true
	}
	if cfg.Failover != nil && cfg.Handback != nil && *cfg.Failover > *cfg.Handback {
		// Reject inverted hysteresis edges cleanly, restoring defaults so
		// callers never observe Failover > Handback.
		if failoverSet || handbackSet {
			cfg.Failover = defaultFailover
			cfg.Handback = defaultHandback
		}
	}

	if raw := strings.TrimSpace(getenv(prefix + "MAX_AGE")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			cfg.MaxAge = d
		}
	}
	return cfg
}

func normalizeProviderToken(provider string) string {
	s := strings.ToUpper(strings.TrimSpace(provider))
	if s == "" {
		return ""
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.TrimRight(b.String(), "_")
}

func parseBudgetThreshold(raw string, isPercent bool) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	if isPercent && v > 1 {
		return 0, false
	}
	return v, true
}
