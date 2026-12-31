package station

import (
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultSendInFlightWindow is the ADR-0016 send_in_flight hold window:
	// an active send recorded within this window holds auto-respawn so a
	// replacement cannot interrupt an in-progress delivery.
	DefaultSendInFlightWindow = 30 * time.Second

	// DefaultLongTurnThreshold is the ADR-0016 long_turn threshold: a turn
	// running continuously in "working" at or above this duration skips as
	// long_turn and waits for the turn boundary.
	DefaultLongTurnThreshold = 15 * time.Minute
)

// CheckSendInFlight reports the ADR-0016 send_in_flight hold for an RFC3339
// (or RFC3339Nano) send timestamp string. An empty/whitespace timestamp means
// no active send is recorded and does not hold. Invalid timestamps, zero parsed
// times, a zero clock, or a future timestamp (clock skew) hold fail-closed.
func CheckSendInFlight(sendTimestamp string, now time.Time, window time.Duration) (bool, string) {
	ts := strings.TrimSpace(sendTimestamp)
	if ts == "" {
		return false, ""
	}
	if now.IsZero() {
		return true, "held: send_in_flight (clock unavailable)"
	}
	parsed, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil || parsed.IsZero() {
		return true, "held: send_in_flight (unreadable send timestamp)"
	}
	return CheckSendInFlightAt(parsed, now, window)
}

// CheckSendInFlightAt reports the ADR-0016 send_in_flight hold for a parsed
// send timestamp. A zero sendAt means no active send is recorded and does not
// hold. A zero now clock or a sendAt in the future holds fail-closed.
// Non-positive window values fall back to DefaultSendInFlightWindow.
func CheckSendInFlightAt(sendAt, now time.Time, window time.Duration) (bool, string) {
	if sendAt.IsZero() {
		return false, ""
	}
	if window <= 0 {
		window = DefaultSendInFlightWindow
	}
	if now.IsZero() {
		return true, "held: send_in_flight (clock unavailable)"
	}
	d := now.Sub(sendAt)
	if d < 0 {
		return true, "held: send_in_flight (clock skew: send timestamp in future)"
	}
	if d < window {
		return true, fmt.Sprintf("held: send_in_flight (active send %s ago)", d.Truncate(time.Second))
	}
	return false, ""
}

// CheckLongTurn reports the ADR-0016 long_turn hold for a single observation of
// a turn status and start timestamp. Only a "working" turn can hold as
// long_turn; any other status or a zero turnStartedAt clears the hold. A zero
// now clock or a turnStartedAt in the future holds fail-closed. Non-positive
// threshold values fall back to DefaultLongTurnThreshold.
func CheckLongTurn(status string, turnStartedAt, now time.Time, threshold time.Duration) (bool, string) {
	if !strings.EqualFold(strings.TrimSpace(status), "working") {
		return false, ""
	}
	if threshold <= 0 {
		threshold = DefaultLongTurnThreshold
	}
	if now.IsZero() {
		return true, "held: long_turn (clock unavailable)"
	}
	if turnStartedAt.IsZero() {
		return false, ""
	}
	d := now.Sub(turnStartedAt)
	if d < 0 {
		return true, "held: long_turn (clock skew: turn start in future)"
	}
	if d >= threshold {
		return true, fmt.Sprintf("held: long_turn (working %s >= %s)", d.Truncate(time.Second), threshold.Truncate(time.Second))
	}
	return false, ""
}

// LongTurnTracker tracks continuous "working" turns per lineage/terminal key
// and reports ADR-0016 long_turn holds without performing I/O. It is not
// internally synchronized; callers sharing it across goroutines must hold
// their own lock.
type LongTurnTracker struct {
	threshold time.Duration
	startedAt map[string]time.Time
}

// NewLongTurnTracker constructs a LongTurnTracker with DefaultLongTurnThreshold
// when threshold <= 0.
func NewLongTurnTracker(threshold time.Duration) *LongTurnTracker {
	if threshold <= 0 {
		threshold = DefaultLongTurnThreshold
	}
	return &LongTurnTracker{
		threshold: threshold,
		startedAt: map[string]time.Time{},
	}
}

// Observe updates the continuous-working state for key and returns whether the
// ADR-0016 long_turn hold applies. Leaving "working" clears the tracked start.
// A zero or backward clock while "working" holds fail-closed.
func (t *LongTurnTracker) Observe(key, status string, now time.Time) (bool, string) {
	if strings.TrimSpace(key) == "" {
		return false, ""
	}
	if !strings.EqualFold(strings.TrimSpace(status), "working") {
		delete(t.startedAt, key)
		return false, ""
	}
	if now.IsZero() {
		return true, "held: long_turn (clock unavailable)"
	}
	start, ok := t.startedAt[key]
	if !ok {
		t.startedAt[key] = now
		return false, ""
	}
	return CheckLongTurn(status, start, now, t.threshold)
}

// Clear removes any tracked turn start timestamp for key.
func (t *LongTurnTracker) Clear(key string) {
	delete(t.startedAt, key)
}
