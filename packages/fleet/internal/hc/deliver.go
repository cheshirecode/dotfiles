// Guarded task delivery per ADR-0015: a pre-read gate on top of hc send that
// refuses blocked terminals and non-agent shells, retries transient
// "unavailable" errors, and preserves ADR-0003 status-silent TUI delivery.
package hc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Errors returned by Deliver's pre-read gate and retry loop.
var (
	// ErrTargetBlocked means the terminal is blocked (e.g. showing a dialog
	// or awaiting confirmation) and must not receive a pasted task.
	ErrTargetBlocked = errors.New("hc deliver: target terminal is blocked")
	// ErrNotAnAgent means the terminal is not a fleet=1 agent tab. Pass
	// DeliverOptions.AllowNonFleet to override.
	ErrNotAnAgent = errors.New("hc deliver: target is not a fleet agent shell")
)

const (
	// deliverMaxAttempts is the total number of send attempts allowed on
	// transient "unavailable" errors.
	deliverMaxAttempts = 3
	// DefaultRetryDelay is the wait between send attempts when
	// DeliverOptions.RetryDelay is unset. Keep it short in tests.
	DefaultRetryDelay = time.Second
	// DefaultWaitInterval is the default poll interval for WaitForTurn when
	// interval <= 0.
	DefaultWaitInterval = 250 * time.Millisecond
)

// TerminalGetter reads a terminal's current state by address.
// *Client satisfies this interface.
type TerminalGetter interface {
	Get(ctx context.Context, target string) (Terminal, []byte, error)
}

// WaitForTurn polls getter.Get(ctx, addr) until term.Turn > baselineTurn or
// ctx is done. It returns the observed turn when it advances, or ctx.Err()
// when the context expires or is canceled.
func WaitForTurn(ctx context.Context, getter TerminalGetter, addr string, baselineTurn int, interval time.Duration) (int, error) {
	if interval <= 0 {
		interval = DefaultWaitInterval
	}
	for {
		term, _, err := getter.Get(ctx, addr)
		if err != nil {
			if ctx.Err() != nil {
				return term.Turn, ctx.Err()
			}
			return term.Turn, fmt.Errorf("hc wait-turn %s: %w", addr, err)
		}
		if term.Turn > baselineTurn {
			return term.Turn, nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return term.Turn, ctx.Err()
		case <-timer.C:
		}
	}
}

// knownHarnesses are the agent TUIs fleet launches. A fleet=1 tab running one
// of these with an empty or unknown status is a status-silent TUI (ADR-0003)
// and stays deliverable.
var knownHarnesses = map[string]bool{
	"agy":         true,
	"antigravity": true,
	"claude":      true,
	"codex":       true,
	"gemini":      true,
	"opencode":    true,
}

// DeliverOptions tunes Deliver.
type DeliverOptions struct {
	// AllowNonFleet permits delivery to terminals without the fleet=1 label.
	AllowNonFleet bool
	// RetryDelay is the wait between send attempts when hc reports a
	// transient "unavailable" error. Zero means DefaultRetryDelay.
	RetryDelay time.Duration
}

// DeliverResult reports what Deliver learned about the target.
type DeliverResult struct {
	// BaselineTurn is the terminal's turn at delivery time. When the target
	// was idle/done/blocked/error the turn counts completed work, so the
	// baseline is the reported turn; for any other state (working, live,
	// unknown) the in-flight turn increments it.
	BaselineTurn int
}

// Deliver pastes text into target and presses enter after a guarded pre-read.
// It refuses blocked terminals (ErrTargetBlocked) and non-fleet=1 shells
// (ErrNotAnAgent) unless opts.AllowNonFleet is set, and retries transient
// "unavailable" send errors up to deliverMaxAttempts times.
func (c *Client) Deliver(ctx context.Context, addr, text string, opts DeliverOptions) (DeliverResult, error) {
	term, _, err := c.Get(ctx, addr)
	if err != nil {
		return DeliverResult{}, fmt.Errorf("hc deliver %s: %w", addr, err)
	}

	res := DeliverResult{BaselineTurn: baselineTurn(term)}
	if effectiveAgentState(term) == "blocked" {
		return res, fmt.Errorf("hc deliver %s: %w", addr, ErrTargetBlocked)
	}
	if term.Labels["fleet"] != "1" && !opts.AllowNonFleet {
		return res, fmt.Errorf("hc deliver %s: %w", addr, ErrNotAnAgent)
	}

	delay := opts.RetryDelay
	if delay <= 0 {
		delay = DefaultRetryDelay
	}
	var lastErr error
	for attempt := 1; attempt <= deliverMaxAttempts; attempt++ {
		lastErr = c.Send(ctx, addr, text)
		if lastErr == nil {
			return res, nil
		}
		if !isTransientUnavailable(lastErr) {
			return res, lastErr
		}
		if attempt == deliverMaxAttempts {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return res, fmt.Errorf("hc deliver %s: %w", addr, ctx.Err())
		case <-timer.C:
		}
	}
	return res, lastErr
}

// EffectiveAgentState extracts the agent lifecycle state from an hc Terminal.
func EffectiveAgentState(term Terminal) string {
	return effectiveAgentState(term)
}

// BaselineTurn implements the ADR-0015 turn math for a terminal snapshot.
func BaselineTurn(term Terminal) int {
	return baselineTurn(term)
}

// effectiveAgentState extracts the agent lifecycle state from an hc Terminal.
// Real `hc get --json` puts "live"/"exited" in term.State and the agent status
// ("idle", "done", "blocked", "working", "error") in term.Status.State.
func effectiveAgentState(term Terminal) string {
	if term.Status != nil {
		if s := strings.ToLower(strings.TrimSpace(term.Status.State)); s != "" {
			return s
		}
	}
	if s := strings.ToLower(strings.TrimSpace(term.State)); s != "" && s != "live" && s != "exited" {
		return s
	}
	return ""
}

// baselineTurn implements the ADR-0015 turn math: settled states (idle, done,
// blocked, error) report completed turns; anything else has a turn in flight.
func baselineTurn(term Terminal) int {
	switch effectiveAgentState(term) {
	case "idle", "done", "blocked", "error":
		return term.Turn
	default:
		return term.Turn + 1
	}
}

// isTransientUnavailable reports whether an hc error is the transient
// "terminal unavailable" condition worth retrying.
func isTransientUnavailable(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unavailable")
}

// KnownHarness reports whether name is one of the harness TUIs fleet launches.
func KnownHarness(name string) bool {
	return knownHarnesses[strings.ToLower(strings.TrimSpace(name))]
}
