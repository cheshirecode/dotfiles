package station

import (
	"strings"
	"testing"
	"time"
)

func TestCutoverBackoffDefaults(t *testing.T) {
	tracker := NewCutoverBackoffTracker(0, 0)
	if tracker.readinessTimeout != DefaultCandidateReadinessTimeout {
		t.Fatalf("readinessTimeout = %v, want %v", tracker.readinessTimeout, DefaultCandidateReadinessTimeout)
	}
	if tracker.retryBackoff != DefaultCutoverRetryBackoff {
		t.Fatalf("retryBackoff = %v, want %v", tracker.retryBackoff, DefaultCutoverRetryBackoff)
	}
	if DefaultCandidateReadinessTimeout != 60*time.Second {
		t.Fatalf("DefaultCandidateReadinessTimeout = %v, want 60s", DefaultCandidateReadinessTimeout)
	}
	if DefaultCutoverRetryBackoff != 10*time.Minute {
		t.Fatalf("DefaultCutoverRetryBackoff = %v, want 10m", DefaultCutoverRetryBackoff)
	}
}

func TestCutoverBackoffReadinessTimeoutBoundary(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)

	t.Run("just before 60s stays waiting", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		start := tracker.StartCandidate("lin-a", t0)
		if !start.Allowed || start.State != CandidateWaiting {
			t.Fatalf("StartCandidate = %+v, want allowed+waiting", start)
		}
		if !start.Deadline.Equal(t0.Add(60 * time.Second)) {
			t.Fatalf("Deadline = %v, want %v", start.Deadline, t0.Add(60*time.Second))
		}

		check := tracker.ObserveReadiness("lin-a", false, t0.Add(60*time.Second-time.Nanosecond))
		if check.State != CandidateWaiting || check.RetireCandidate || check.Ready {
			t.Fatalf("ObserveReadiness(60s-1ns, false) = %+v, want waiting/no-retire/not-ready", check)
		}
	})

	t.Run("first status just before 60s marks ready", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.StartCandidate("lin-a", t0)

		ready := tracker.ObserveReadiness("lin-a", true, t0.Add(59*time.Second))
		if !ready.Ready || ready.RetireCandidate || ready.State != CandidateWaiting {
			t.Fatalf("ObserveReadiness(59s, true) = %+v, want ready/no-retire/waiting", ready)
		}
		// Once ready, advancing past 60s must not retire it as a slow candidate.
		later := tracker.ObserveReadiness("lin-a", true, t0.Add(65*time.Second))
		if !later.Ready || later.RetireCandidate || later.State != CandidateWaiting {
			t.Fatalf("ObserveReadiness(65s, after ready) = %+v, want still ready/no-retire", later)
		}
	})

	t.Run("at 60s without status retires and enters 10m backoff", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.StartCandidate("lin-a", t0)

		at := t0.Add(60 * time.Second)
		dec := tracker.ObserveReadiness("lin-a", false, at)
		if dec.State != CandidateBackoff || dec.Allowed || !dec.RetireCandidate {
			t.Fatalf("ObserveReadiness(60s, false) = %+v, want backoff/disallowed/retire", dec)
		}
		wantUntil := at.Add(10 * time.Minute)
		if !dec.BackoffUntil.Equal(wantUntil) {
			t.Fatalf("BackoffUntil = %v, want %v", dec.BackoffUntil, wantUntil)
		}
		if dec.RetryAfter != 10*time.Minute {
			t.Fatalf("RetryAfter = %v, want 10m", dec.RetryAfter)
		}
	})

	t.Run("at 60s with late first status still retires as slow candidate", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.StartCandidate("lin-a", t0)

		at := t0.Add(60 * time.Second)
		dec := tracker.ObserveReadiness("lin-a", true, at)
		if dec.State != CandidateBackoff || dec.Ready || !dec.RetireCandidate {
			t.Fatalf("ObserveReadiness(60s, true) = %+v, want backoff/not-ready/retire", dec)
		}
	})
}

func TestCutoverBackoffSuppressionAndPostBackoffEligibility(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	tracker := NewCutoverBackoffTracker(0, 0)

	// Trigger failure at t0 -> backoff until t0 + 10m.
	fail := tracker.RecordFailure("lin-a", t0, "spawn exited")
	if fail.State != CandidateBackoff || fail.Allowed || !fail.RetireCandidate {
		t.Fatalf("RecordFailure = %+v, want backoff/disallowed/retire", fail)
	}
	wantUntil := t0.Add(10 * time.Minute)

	// Suppressed throughout the 10m window without extending backoffUntil.
	for _, offset := range []time.Duration{0, 1 * time.Minute, 5 * time.Minute, 10*time.Minute - time.Nanosecond} {
		at := t0.Add(offset)
		can := tracker.CanRetry("lin-a", at)
		if can.Allowed || can.State != CandidateBackoff {
			t.Fatalf("CanRetry(+%v) = %+v, want disallowed+backoff", offset, can)
		}
		start := tracker.StartCandidate("lin-a", at)
		if start.Allowed || start.State != CandidateBackoff {
			t.Fatalf("StartCandidate(+%v) = %+v, want disallowed+backoff", offset, start)
		}
		if !start.BackoffUntil.Equal(wantUntil) {
			t.Fatalf("StartCandidate(+%v) BackoffUntil = %v, want unchanged %v", offset, start.BackoffUntil, wantUntil)
		}
	}

	// Other lineages are unaffected.
	other := tracker.CanRetry("lin-b", t0.Add(time.Minute))
	if !other.Allowed || other.State != CandidateIdle {
		t.Fatalf("CanRetry(lin-b) = %+v, want allowed+idle", other)
	}

	// Exactly at 10m, retry is eligible again.
	eligibleAt := t0.Add(10 * time.Minute)
	can := tracker.CanRetry("lin-a", eligibleAt)
	if !can.Allowed || can.State != CandidateIdle {
		t.Fatalf("CanRetry(10m) = %+v, want allowed+idle", can)
	}
	retry := tracker.StartCandidate("lin-a", eligibleAt)
	if !retry.Allowed || retry.State != CandidateWaiting {
		t.Fatalf("StartCandidate(10m) = %+v, want allowed+waiting", retry)
	}
	if !retry.Deadline.Equal(eligibleAt.Add(60 * time.Second)) {
		t.Fatalf("retry Deadline = %v, want %v", retry.Deadline, eligibleAt.Add(60*time.Second))
	}
}

func TestCutoverBackoffNoSpinRetryWhileWaitingOrTimedOut(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	tracker := NewCutoverBackoffTracker(0, 0)

	if dec := tracker.StartCandidate("lin-a", t0); !dec.Allowed {
		t.Fatalf("initial StartCandidate = %+v, want allowed", dec)
	}
	// Second start while waiting must not start another candidate.
	dup := tracker.StartCandidate("lin-a", t0.Add(15*time.Second))
	if dup.Allowed || dup.State != CandidateWaiting {
		t.Fatalf("duplicate StartCandidate = %+v, want disallowed+waiting", dup)
	}
	// Start after readiness timeout transitions into backoff instead of spinning.
	lateStart := tracker.StartCandidate("lin-a", t0.Add(60*time.Second))
	if lateStart.Allowed || lateStart.State != CandidateBackoff || !lateStart.RetireCandidate {
		t.Fatalf("timed-out StartCandidate = %+v, want backoff/disallowed/retire", lateStart)
	}
}

func TestCutoverBackoffSuccessAndResetClear(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)

	t.Run("RecordSuccess clears active backoff", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.RecordFailure("lin-a", t0, "recheck mismatch")
		if dec := tracker.CanRetry("lin-a", t0.Add(time.Minute)); dec.Allowed {
			t.Fatalf("expected backoff suppression before RecordSuccess, got %+v", dec)
		}
		tracker.RecordSuccess("lin-a")
		dec := tracker.CanRetry("lin-a", t0.Add(time.Minute))
		if !dec.Allowed || dec.State != CandidateIdle {
			t.Fatalf("CanRetry after RecordSuccess = %+v, want allowed+idle", dec)
		}
	})

	t.Run("RecordSuccess clears waiting candidate", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.StartCandidate("lin-a", t0)
		tracker.RecordSuccess("lin-a")
		dec := tracker.CanRetry("lin-a", t0.Add(5*time.Second))
		if !dec.Allowed || dec.State != CandidateIdle {
			t.Fatalf("CanRetry after RecordSuccess = %+v, want allowed+idle", dec)
		}
	})

	t.Run("Reset clears active backoff", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.RecordFailure("lin-a", t0, "timeout")
		tracker.Reset("lin-a")
		dec := tracker.CanRetry("lin-a", t0.Add(time.Minute))
		if !dec.Allowed || dec.State != CandidateIdle {
			t.Fatalf("CanRetry after Reset = %+v, want allowed+idle", dec)
		}
	})

	t.Run("Reset clears waiting candidate", func(t *testing.T) {
		tracker := NewCutoverBackoffTracker(0, 0)
		tracker.StartCandidate("lin-a", t0)
		tracker.Reset("lin-a")
		dec := tracker.CanRetry("lin-a", t0.Add(5*time.Second))
		if !dec.Allowed || dec.State != CandidateIdle {
			t.Fatalf("CanRetry after Reset = %+v, want allowed+idle", dec)
		}
	})
}

func TestCutoverBackoffFailClosedInputsAndClockSkew(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	tracker := NewCutoverBackoffTracker(0, 0)

	if dec := tracker.CanRetry("  ", t0); dec.Allowed || !strings.Contains(dec.Reason, "empty lineage") {
		t.Fatalf("empty lineage CanRetry = %+v, want disallowed empty lineage", dec)
	}
	if dec := tracker.StartCandidate("lin-a", time.Time{}); dec.Allowed || !strings.Contains(dec.Reason, "clock unavailable") {
		t.Fatalf("zero clock StartCandidate = %+v, want disallowed clock unavailable", dec)
	}

	// Clock skew during backoff fails closed.
	tracker.RecordFailure("lin-a", t0, "boom")
	if dec := tracker.CanRetry("lin-a", t0.Add(-time.Second)); dec.Allowed || !strings.Contains(dec.Reason, "clock skew") {
		t.Fatalf("clock skew CanRetry during backoff = %+v, want disallowed clock skew", dec)
	}
}
