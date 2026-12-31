package station

import (
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultSessionPendingGrace is the ADR-0016 §5 grace window during which
	// a missing or unreadable live session ID holds as session_pending before
	// escalating to session_unknown.
	DefaultSessionPendingGrace = 30 * time.Second

	// HoldSessionPending is the ADR-0016 §5 hold reason while the live session
	// ID is temporarily absent or awaiting a /clear/resume transition.
	HoldSessionPending = "session_pending"

	// HoldSessionUnknown is the ADR-0016 §5 fail-closed hold reason when the
	// live session ID is ambiguous, unreadable past grace, or unverifiable.
	HoldSessionUnknown = "session_unknown"
)

// SessionState classifies the tracked binding state for a watched terminal.
type SessionState string

const (
	// SessionBound means a single unambiguous live session ID is bound.
	SessionBound SessionState = "bound"
	// SessionPending means the live session ID is missing/unreadable or still
	// stale after /clear within the grace window.
	SessionPending SessionState = "session_pending"
	// SessionUnknown means the live session ID cannot be safely determined
	// (ambiguous candidates, expired grace window, clock error, or invalid key).
	SessionUnknown SessionState = "session_unknown"
)

// SessionObservation describes one live session lookup for a watched terminal.
type SessionObservation struct {
	TerminalKey    string
	LiveSessionIDs []string
	ClearEvent     bool
	Unreadable     bool
	Now            time.Time
}

// SessionRebindResult reports the binding state and hold decision produced by
// SessionRebindTracker.Observe.
type SessionRebindResult struct {
	State             SessionState
	SessionID         string
	PreviousSessionID string
	Rebound           bool
	Cleared           bool
	Hold              bool
	Reason            string
}

type rebindEntry struct {
	sessionID     string
	pendingSince  time.Time
	awaitingClear bool
}

// SessionRebindTracker tracks the live session ID bound to each watched
// terminal across /clear and resume transitions without dropping the terminal
// (ADR-0016 §5). It holds fail-closed as session_pending or session_unknown
// whenever the live session cannot be unambiguously read, and never guesses.
//
// It performs no I/O and is not internally synchronized; callers sharing it
// across goroutines must hold their own lock.
type SessionRebindTracker struct {
	grace   time.Duration
	entries map[string]*rebindEntry
}

// NewSessionRebindTracker constructs a SessionRebindTracker using
// DefaultSessionPendingGrace when grace <= 0.
func NewSessionRebindTracker(grace time.Duration) *SessionRebindTracker {
	if grace <= 0 {
		grace = DefaultSessionPendingGrace
	}
	return &SessionRebindTracker{
		grace:   grace,
		entries: map[string]*rebindEntry{},
	}
}

// Observe updates the live binding state for obs.TerminalKey and returns the
// resulting state and ADR-0016 §5 hold decision.
func (t *SessionRebindTracker) Observe(obs SessionObservation) SessionRebindResult {
	key := strings.TrimSpace(obs.TerminalKey)
	if key == "" {
		return SessionRebindResult{
			State:  SessionUnknown,
			Hold:   true,
			Reason: "held: session_unknown (empty terminal key)",
		}
	}

	entry, ok := t.entries[key]
	if !ok {
		entry = &rebindEntry{}
		t.entries[key] = entry
	}

	if obs.ClearEvent {
		entry.awaitingClear = true
	}

	if obs.Unreadable {
		return t.holdMissing(entry, obs.Now, "live session unreadable")
	}

	ids := uniqueTrimmedIDs(obs.LiveSessionIDs)
	switch len(ids) {
	case 0:
		return t.holdMissing(entry, obs.Now, "live session missing")
	case 1:
		live := ids[0]
		if entry.sessionID == "" {
			entry.sessionID = live
			entry.pendingSince = time.Time{}
			cleared := entry.awaitingClear
			entry.awaitingClear = false
			return SessionRebindResult{
				State:     SessionBound,
				SessionID: live,
				Rebound:   true,
				Cleared:   cleared,
			}
		}
		if entry.sessionID == live {
			if entry.awaitingClear {
				return t.holdMissing(entry, obs.Now, "stale session after /clear")
			}
			entry.pendingSince = time.Time{}
			return SessionRebindResult{
				State:     SessionBound,
				SessionID: live,
			}
		}
		prev := entry.sessionID
		cleared := entry.awaitingClear
		entry.sessionID = live
		entry.pendingSince = time.Time{}
		entry.awaitingClear = false
		return SessionRebindResult{
			State:             SessionBound,
			SessionID:         live,
			PreviousSessionID: prev,
			Rebound:           true,
			Cleared:           cleared,
		}
	default:
		// Ambiguous candidates: never guess and never drop the watched terminal.
		return SessionRebindResult{
			State:     SessionUnknown,
			SessionID: entry.sessionID,
			Hold:      true,
			Reason:    fmt.Sprintf("held: session_unknown (ambiguous live sessions: %d candidates)", len(ids)),
		}
	}
}

func (t *SessionRebindTracker) holdMissing(entry *rebindEntry, now time.Time, cause string) SessionRebindResult {
	if now.IsZero() {
		return SessionRebindResult{
			State:     SessionUnknown,
			SessionID: entry.sessionID,
			Hold:      true,
			Reason:    fmt.Sprintf("held: session_unknown (%s; clock unavailable)", cause),
		}
	}
	if entry.pendingSince.IsZero() {
		entry.pendingSince = now
		return SessionRebindResult{
			State:     SessionPending,
			SessionID: entry.sessionID,
			Hold:      true,
			Reason:    fmt.Sprintf("held: session_pending (%s; grace %s)", cause, t.grace.Truncate(time.Second)),
		}
	}
	elapsed := now.Sub(entry.pendingSince)
	if elapsed < 0 {
		return SessionRebindResult{
			State:     SessionUnknown,
			SessionID: entry.sessionID,
			Hold:      true,
			Reason:    fmt.Sprintf("held: session_unknown (%s; clock skew)", cause),
		}
	}
	if elapsed < t.grace {
		return SessionRebindResult{
			State:     SessionPending,
			SessionID: entry.sessionID,
			Hold:      true,
			Reason:    fmt.Sprintf("held: session_pending (%s; %s/%s)", cause, elapsed.Truncate(time.Second), t.grace.Truncate(time.Second)),
		}
	}
	return SessionRebindResult{
		State:     SessionUnknown,
		SessionID: entry.sessionID,
		Hold:      true,
		Reason:    fmt.Sprintf("held: session_unknown (%s; grace %s exceeded)", cause, t.grace.Truncate(time.Second)),
	}
}

// BoundSession returns the last bound session ID for terminalKey, if any.
func (t *SessionRebindTracker) BoundSession(terminalKey string) (string, bool) {
	entry, ok := t.entries[strings.TrimSpace(terminalKey)]
	if !ok || entry.sessionID == "" {
		return "", false
	}
	return entry.sessionID, true
}

// IsWatched reports whether terminalKey is currently tracked. A terminal stays
// watched through session_pending and session_unknown holds until Reset.
func (t *SessionRebindTracker) IsWatched(terminalKey string) bool {
	_, ok := t.entries[strings.TrimSpace(terminalKey)]
	return ok
}

// Reset removes tracked binding state for terminalKey.
func (t *SessionRebindTracker) Reset(terminalKey string) {
	delete(t.entries, strings.TrimSpace(terminalKey))
}

func uniqueTrimmedIDs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
