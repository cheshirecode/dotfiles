package quota

import (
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

// ProviderBudgetSnapshot is a provider-agnostic quota/budget snapshot keyed
// by harness. Named to avoid colliding with station.BudgetSnapshot.
type ProviderBudgetSnapshot struct {
	Provider          string        `json:"provider"`
	Harness           string        `json:"harness"`
	State             string        `json:"state"` // ok | broken | absent | unknown
	RemainingFraction float64       `json:"remaining_fraction"`
	ResetTime         string        `json:"reset_time,omitempty"`
	Detail            string        `json:"detail,omitempty"`
	CheckedAt         time.Time     `json:"checked_at,omitempty"`
	MaxAge            time.Duration `json:"max_age,omitempty"`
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

	if cur.RemainingFraction > FailoverThreshold {
		reason := "current remaining fraction above failover threshold"
		if cur.RemainingFraction <= HandbackThreshold {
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
		if !exists || cand.effectiveState(now) != StateOK {
			continue
		}
		if cand.RemainingFraction > HandbackThreshold {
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
	if !ok || cur.effectiveState(now) != StateOK || cur.RemainingFraction > FailoverThreshold {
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
