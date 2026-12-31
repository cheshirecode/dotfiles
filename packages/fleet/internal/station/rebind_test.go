package station

import (
	"strings"
	"testing"
	"time"
)

func TestSessionRebindTracker_NormalRebind(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewSessionRebindTracker(30 * time.Second)

	// Initial bind attaches the watched terminal to sess-1.
	res := tracker.Observe(SessionObservation{
		TerminalKey:    "term-1",
		LiveSessionIDs: []string{" sess-1 ", "sess-1", ""},
		Now:            now,
	})
	if res.State != SessionBound || res.Hold || res.Reason != "" {
		t.Fatalf("initial bind = %+v, want bound without hold", res)
	}
	if !res.Rebound || res.Cleared || res.SessionID != "sess-1" || res.PreviousSessionID != "" {
		t.Fatalf("initial bind fields = %+v, want Rebound=true Cleared=false SessionID=sess-1", res)
	}
	if !tracker.IsWatched("term-1") {
		t.Fatal("expected term-1 to remain watched")
	}

	// Steady state with same session ID does not rebind.
	res = tracker.Observe(SessionObservation{
		TerminalKey:    "term-1",
		LiveSessionIDs: []string{"sess-1"},
		Now:            now.Add(5 * time.Second),
	})
	if res.State != SessionBound || res.Hold || res.Rebound || res.SessionID != "sess-1" {
		t.Fatalf("steady state = %+v, want bound unchanged", res)
	}

	// Resume into sess-2 rebinds without dropping term-1.
	res = tracker.Observe(SessionObservation{
		TerminalKey:    "term-1",
		LiveSessionIDs: []string{"sess-2"},
		Now:            now.Add(10 * time.Second),
	})
	if res.State != SessionBound || res.Hold || !res.Rebound || res.Cleared {
		t.Fatalf("resume rebind = %+v, want bound rebound without clear", res)
	}
	if res.PreviousSessionID != "sess-1" || res.SessionID != "sess-2" {
		t.Fatalf("resume IDs = prev:%q cur:%q, want sess-1 -> sess-2", res.PreviousSessionID, res.SessionID)
	}
	if got, ok := tracker.BoundSession("term-1"); !ok || got != "sess-2" {
		t.Fatalf("BoundSession = (%q, %v), want (sess-2, true)", got, ok)
	}
}

func TestSessionRebindTracker_ClearTransition(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewSessionRebindTracker(30 * time.Second)

	tracker.Observe(SessionObservation{
		TerminalKey:    "term-clear",
		LiveSessionIDs: []string{"sess-old"},
		Now:            now,
	})

	// /clear while the stale pre-clear session ID is still reported holds as session_pending.
	res := tracker.Observe(SessionObservation{
		TerminalKey:    "term-clear",
		LiveSessionIDs: []string{"sess-old"},
		ClearEvent:     true,
		Now:            now.Add(1 * time.Second),
	})
	if res.State != SessionPending || !res.Hold || !strings.Contains(res.Reason, HoldSessionPending) {
		t.Fatalf("stale after /clear = %+v, want held session_pending", res)
	}
	if !tracker.IsWatched("term-clear") {
		t.Fatal("watched terminal must not be dropped during /clear")
	}

	// Next observation with the new session ID completes the /clear rebind.
	res = tracker.Observe(SessionObservation{
		TerminalKey:    "term-clear",
		LiveSessionIDs: []string{"sess-new"},
		Now:            now.Add(5 * time.Second),
	})
	if res.State != SessionBound || res.Hold || !res.Rebound || !res.Cleared {
		t.Fatalf("/clear completion = %+v, want bound rebound cleared", res)
	}
	if res.PreviousSessionID != "sess-old" || res.SessionID != "sess-new" {
		t.Fatalf("/clear IDs = prev:%q cur:%q, want sess-old -> sess-new", res.PreviousSessionID, res.SessionID)
	}
}

func TestSessionRebindTracker_PendingGraceWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewSessionRebindTracker(0) // falls back to DefaultSessionPendingGrace

	tracker.Observe(SessionObservation{
		TerminalKey:    "term-grace",
		LiveSessionIDs: []string{"sess-a"},
		Now:            now,
	})

	// Missing live session enters session_pending and retains last known session.
	res := tracker.Observe(SessionObservation{
		TerminalKey: "term-grace",
		Now:         now.Add(1 * time.Second),
	})
	if res.State != SessionPending || !res.Hold || res.SessionID != "sess-a" {
		t.Fatalf("enter pending = %+v, want session_pending keeping sess-a", res)
	}

	// Just inside grace boundary: still session_pending.
	res = tracker.Observe(SessionObservation{
		TerminalKey: "term-grace",
		Now:         now.Add(1*time.Second + DefaultSessionPendingGrace - time.Nanosecond),
	})
	if res.State != SessionPending || !res.Hold || !strings.Contains(res.Reason, HoldSessionPending) {
		t.Fatalf("inside grace = %+v, want session_pending", res)
	}

	// At exact grace boundary: escalates to session_unknown fail-closed.
	res = tracker.Observe(SessionObservation{
		TerminalKey: "term-grace",
		Now:         now.Add(1*time.Second + DefaultSessionPendingGrace),
	})
	if res.State != SessionUnknown || !res.Hold || !strings.Contains(res.Reason, HoldSessionUnknown) {
		t.Fatalf("at grace expiry = %+v, want session_unknown", res)
	}
	if !tracker.IsWatched("term-grace") {
		t.Fatal("watched terminal must remain tracked after grace expiry")
	}

	// When a live session finally returns, it recovers cleanly to bound.
	res = tracker.Observe(SessionObservation{
		TerminalKey:    "term-grace",
		LiveSessionIDs: []string{"sess-b"},
		Now:            now.Add(1*time.Second + DefaultSessionPendingGrace + 5*time.Second),
	})
	if res.State != SessionBound || res.Hold || !res.Rebound || res.SessionID != "sess-b" {
		t.Fatalf("recovery bind = %+v, want bound rebound to sess-b", res)
	}
}

func TestSessionRebindTracker_SessionUnknownFailClosed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewSessionRebindTracker(20 * time.Second)

	// Empty terminal key fails closed without watching anything.
	res := tracker.Observe(SessionObservation{
		TerminalKey:    "   ",
		LiveSessionIDs: []string{"sess-1"},
		Now:            now,
	})
	if res.State != SessionUnknown || !res.Hold || !strings.Contains(res.Reason, HoldSessionUnknown) {
		t.Fatalf("empty terminal key = %+v, want held session_unknown", res)
	}

	tracker.Observe(SessionObservation{
		TerminalKey:    "term-ambig",
		LiveSessionIDs: []string{"sess-1"},
		Now:            now,
	})

	// Ambiguous multiple candidates must hold as session_unknown and never guess.
	res = tracker.Observe(SessionObservation{
		TerminalKey:    "term-ambig",
		LiveSessionIDs: []string{"sess-1", "sess-2"},
		Now:            now.Add(2 * time.Second),
	})
	if res.State != SessionUnknown || !res.Hold || !strings.Contains(res.Reason, HoldSessionUnknown) {
		t.Fatalf("ambiguous candidates = %+v, want held session_unknown", res)
	}
	if res.SessionID != "sess-1" {
		t.Fatalf("ambiguous hold changed bound session to %q, want sess-1", res.SessionID)
	}

	// Unreadable probe with zero clock fails closed as session_unknown.
	res = tracker.Observe(SessionObservation{
		TerminalKey:    "term-ambig",
		LiveSessionIDs: []string{"sess-2"},
		Unreadable:     true,
		Now:            time.Time{},
	})
	if res.State != SessionUnknown || !res.Hold || !strings.Contains(res.Reason, "clock unavailable") {
		t.Fatalf("unreadable zero clock = %+v, want held session_unknown clock unavailable", res)
	}

	// Unreadable probe with backward clock while pending fails closed as session_unknown.
	res = tracker.Observe(SessionObservation{
		TerminalKey: "term-ambig",
		Unreadable:  true,
		Now:         now.Add(10 * time.Second),
	})
	if res.State != SessionPending || !res.Hold {
		t.Fatalf("unreadable initial = %+v, want session_pending", res)
	}
	res = tracker.Observe(SessionObservation{
		TerminalKey: "term-ambig",
		Unreadable:  true,
		Now:         now.Add(5 * time.Second),
	})
	if res.State != SessionUnknown || !res.Hold || !strings.Contains(res.Reason, "clock skew") {
		t.Fatalf("backward clock = %+v, want held session_unknown clock skew", res)
	}
}

func TestSessionRebindTracker_Reset(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewSessionRebindTracker(30 * time.Second)

	tracker.Observe(SessionObservation{
		TerminalKey:    "term-reset",
		LiveSessionIDs: []string{"sess-1"},
		Now:            now,
	})
	tracker.Observe(SessionObservation{
		TerminalKey: "term-reset",
		ClearEvent:  true,
		Now:         now.Add(1 * time.Second),
	})

	tracker.Reset("term-reset")
	if tracker.IsWatched("term-reset") {
		t.Fatal("expected term-reset to be unwatched after Reset")
	}
	if _, ok := tracker.BoundSession("term-reset"); ok {
		t.Fatal("expected no bound session after Reset")
	}

	// Re-observing after Reset behaves as a fresh initial bind without stale ClearEvent/PreviousSessionID.
	res := tracker.Observe(SessionObservation{
		TerminalKey:    "term-reset",
		LiveSessionIDs: []string{"sess-fresh"},
		Now:            now.Add(2 * time.Minute),
	})
	if res.State != SessionBound || res.Hold || !res.Rebound || res.Cleared || res.PreviousSessionID != "" || res.SessionID != "sess-fresh" {
		t.Fatalf("post-reset bind = %+v, want fresh bound sess-fresh", res)
	}
}
