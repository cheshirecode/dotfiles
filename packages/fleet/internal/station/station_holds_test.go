package station

import (
	"strings"
	"testing"
	"time"
)

func TestCheckSendInFlight(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		ts         string
		now        time.Time
		window     time.Duration
		wantHeld   bool
		wantSubstr string
	}{
		{
			name:     "empty timestamp is clear",
			ts:       "",
			now:      now,
			window:   30 * time.Second,
			wantHeld: false,
		},
		{
			name:     "whitespace timestamp is clear",
			ts:       "   \t\n ",
			now:      now,
			window:   30 * time.Second,
			wantHeld: false,
		},
		{
			name:       "active send within default window holds",
			ts:         now.Add(-5 * time.Second).Format(time.RFC3339),
			now:        now,
			window:     0, // falls back to DefaultSendInFlightWindow
			wantHeld:   true,
			wantSubstr: "held: send_in_flight (active send 5s ago)",
		},
		{
			name:       "active send with RFC3339Nano holds",
			ts:         now.Add(-500 * time.Millisecond).Format(time.RFC3339Nano),
			now:        now,
			window:     2 * time.Second,
			wantHeld:   true,
			wantSubstr: "held: send_in_flight (active send 0s ago)",
		},
		{
			name:       "send just inside boundary holds",
			ts:         now.Add(-DefaultSendInFlightWindow + time.Nanosecond).Format(time.RFC3339Nano),
			now:        now,
			window:     DefaultSendInFlightWindow,
			wantHeld:   true,
			wantSubstr: "send_in_flight",
		},
		{
			name:     "send at exact boundary expires",
			ts:       now.Add(-DefaultSendInFlightWindow).Format(time.RFC3339),
			now:      now,
			window:   DefaultSendInFlightWindow,
			wantHeld: false,
		},
		{
			name:     "send past window expires",
			ts:       now.Add(-2 * time.Minute).Format(time.RFC3339),
			now:      now,
			window:   DefaultSendInFlightWindow,
			wantHeld: false,
		},
		{
			name:       "unparseable timestamp holds fail-closed",
			ts:         "not-a-timestamp",
			now:        now,
			window:     DefaultSendInFlightWindow,
			wantHeld:   true,
			wantSubstr: "held: send_in_flight (unreadable send timestamp)",
		},
		{
			name:       "zero RFC3339 timestamp holds fail-closed",
			ts:         (time.Time{}).Format(time.RFC3339),
			now:        now,
			window:     DefaultSendInFlightWindow,
			wantHeld:   true,
			wantSubstr: "held: send_in_flight (unreadable send timestamp)",
		},
		{
			name:       "zero clock holds fail-closed",
			ts:         now.Format(time.RFC3339),
			now:        time.Time{},
			window:     DefaultSendInFlightWindow,
			wantHeld:   true,
			wantSubstr: "held: send_in_flight (clock unavailable)",
		},
		{
			name:       "future send timestamp holds fail-closed",
			ts:         now.Add(10 * time.Second).Format(time.RFC3339),
			now:        now,
			window:     DefaultSendInFlightWindow,
			wantHeld:   true,
			wantSubstr: "held: send_in_flight (clock skew",
		},
		{
			name:     "negative window uses default and expires old send",
			ts:       now.Add(-DefaultSendInFlightWindow).Format(time.RFC3339),
			now:      now,
			window:   -10 * time.Second,
			wantHeld: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held, reason := CheckSendInFlight(tc.ts, tc.now, tc.window)
			if held != tc.wantHeld {
				t.Fatalf("CheckSendInFlight(%q) held = %v, want %v (reason=%q)", tc.ts, held, tc.wantHeld, reason)
			}
			if tc.wantSubstr != "" && !strings.Contains(reason, tc.wantSubstr) {
				t.Fatalf("CheckSendInFlight(%q) reason = %q, want substring %q", tc.ts, reason, tc.wantSubstr)
			}
			if !tc.wantHeld && reason != "" {
				t.Fatalf("CheckSendInFlight(%q) expected empty reason when not held, got %q", tc.ts, reason)
			}
		})
	}
}

func TestCheckSendInFlightAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	if held, reason := CheckSendInFlightAt(time.Time{}, now, 30*time.Second); held || reason != "" {
		t.Fatalf("zero sendAt = (%v, %q), want (false, \"\")", held, reason)
	}
	if held, reason := CheckSendInFlightAt(now.Add(-time.Second), now, 30*time.Second); !held || !strings.Contains(reason, "send_in_flight") {
		t.Fatalf("active sendAt = (%v, %q), want held send_in_flight", held, reason)
	}
	if held, reason := CheckSendInFlightAt(now.Add(-30*time.Second), now, 30*time.Second); held || reason != "" {
		t.Fatalf("expired sendAt = (%v, %q), want (false, \"\")", held, reason)
	}
	if held, reason := CheckSendInFlightAt(now.Add(time.Second), now, 30*time.Second); !held || !strings.Contains(reason, "clock skew") {
		t.Fatalf("future sendAt = (%v, %q), want fail-closed clock skew", held, reason)
	}
	if held, reason := CheckSendInFlightAt(now, time.Time{}, 30*time.Second); !held || !strings.Contains(reason, "clock unavailable") {
		t.Fatalf("zero now = (%v, %q), want fail-closed clock unavailable", held, reason)
	}
}

func TestCheckLongTurn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		status     string
		start      time.Time
		now        time.Time
		threshold  time.Duration
		wantHeld   bool
		wantSubstr string
	}{
		{
			name:     "idle status does not hold",
			status:   "idle",
			start:    now.Add(-30 * time.Minute),
			now:      now,
			wantHeld: false,
		},
		{
			name:     "done status does not hold",
			status:   "done",
			start:    now.Add(-30 * time.Minute),
			now:      now,
			wantHeld: false,
		},
		{
			name:     "working with zero start is clear",
			status:   "working",
			start:    time.Time{},
			now:      now,
			wantHeld: false,
		},
		{
			name:     "working below threshold does not hold",
			status:   "working",
			start:    now.Add(-DefaultLongTurnThreshold + time.Nanosecond),
			now:      now,
			wantHeld: false,
		},
		{
			name:       "working at exact default threshold holds",
			status:     "working",
			start:      now.Add(-DefaultLongTurnThreshold),
			now:        now,
			threshold:  0,
			wantHeld:   true,
			wantSubstr: "held: long_turn (working 15m0s >= 15m0s)",
		},
		{
			name:       "working past custom threshold holds case-insensitively",
			status:     "  Working ",
			start:      now.Add(-6 * time.Minute),
			now:        now,
			threshold:  5 * time.Minute,
			wantHeld:   true,
			wantSubstr: "held: long_turn (working 6m0s >= 5m0s)",
		},
		{
			name:       "zero clock holds fail-closed while working",
			status:     "working",
			start:      now,
			now:        time.Time{},
			wantHeld:   true,
			wantSubstr: "held: long_turn (clock unavailable)",
		},
		{
			name:       "future turn start holds fail-closed while working",
			status:     "working",
			start:      now.Add(5 * time.Second),
			now:        now,
			wantHeld:   true,
			wantSubstr: "held: long_turn (clock skew",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held, reason := CheckLongTurn(tc.status, tc.start, tc.now, tc.threshold)
			if held != tc.wantHeld {
				t.Fatalf("CheckLongTurn(%q) held = %v, want %v (reason=%q)", tc.status, held, tc.wantHeld, reason)
			}
			if tc.wantSubstr != "" && !strings.Contains(reason, tc.wantSubstr) {
				t.Fatalf("CheckLongTurn(%q) reason = %q, want substring %q", tc.status, reason, tc.wantSubstr)
			}
			if !tc.wantHeld && reason != "" {
				t.Fatalf("CheckLongTurn(%q) expected empty reason when not held, got %q", tc.status, reason)
			}
		})
	}
}

func TestLongTurnTracker(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	tracker := NewLongTurnTracker(15 * time.Minute)

	// Empty key is ignored.
	if held, _ := tracker.Observe("", "working", now); held {
		t.Fatal("empty key must not hold")
	}

	// First working observation starts the timer without holding.
	if held, _ := tracker.Observe("lin-1", "working", now); held {
		t.Fatal("initial working observation must not hold")
	}
	// Just before 15m boundary: still not held.
	if held, _ := tracker.Observe("lin-1", "working", now.Add(15*time.Minute-time.Second)); held {
		t.Fatal("working 1s before threshold must not hold")
	}
	// At exact 15m boundary: held.
	held, reason := tracker.Observe("lin-1", "working", now.Add(15*time.Minute))
	if !held || !strings.Contains(reason, "held: long_turn") {
		t.Fatalf("at threshold = (%v, %q), want held: long_turn", held, reason)
	}

	// Leaving working clears the timer.
	if held, reason := tracker.Observe("lin-1", "idle", now.Add(16*time.Minute)); held || reason != "" {
		t.Fatalf("idle = (%v, %q), want cleared", held, reason)
	}
	// Restarting working starts a fresh clock from 17m.
	if held, _ := tracker.Observe("lin-1", "working", now.Add(17*time.Minute)); held {
		t.Fatal("restarted working turn must not inherit old start")
	}
	// Backward clock while working fails closed.
	if held, reason := tracker.Observe("lin-1", "working", now.Add(16*time.Minute)); !held || !strings.Contains(reason, "clock skew") {
		t.Fatalf("backward clock = (%v, %q), want fail-closed clock skew", held, reason)
	}
	// Zero clock while working fails closed.
	if held, reason := tracker.Observe("lin-1", "working", time.Time{}); !held || !strings.Contains(reason, "clock unavailable") {
		t.Fatalf("zero clock = (%v, %q), want fail-closed clock unavailable", held, reason)
	}

	// Explicit Clear resets state.
	tracker.Clear("lin-1")
	if held, _ := tracker.Observe("lin-1", "working", now.Add(2*time.Hour)); held {
		t.Fatal("after Clear, first working observation must not hold")
	}
}
