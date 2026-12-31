package station

import (
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultCandidateReadinessTimeout is the ADR-0016 §2 window in which a
	// newly started replacement candidate must emit its first status. If no
	// first status arrives within this timeout, the candidate must be retired
	// and the lineage enters retry backoff.
	DefaultCandidateReadinessTimeout = 60 * time.Second

	// DefaultCutoverRetryBackoff is the ADR-0016 §2 retry backoff window
	// applied to a lineage after a failed, rolled-back, or slow (timed-out)
	// respawn candidate so the keeper never spin-retries paid starts.
	DefaultCutoverRetryBackoff = 10 * time.Minute
)

// CandidateState classifies the cutover candidate/backoff state for a lineage.
type CandidateState string

const (
	// CandidateIdle means no replacement candidate is waiting and no retry
	// backoff is active; the lineage is eligible to start a candidate.
	CandidateIdle CandidateState = "idle"
	// CandidateWaiting means a replacement candidate has started and is
	// awaiting first status or phase-two cutover completion.
	CandidateWaiting CandidateState = "waiting"
	// CandidateBackoff means a prior candidate failed, rolled back, or timed
	// out and retries are suppressed until the backoff window expires.
	CandidateBackoff CandidateState = "backoff"
)

// CutoverBackoffDecision reports the state and eligibility decision returned
// by CutoverBackoffTracker methods.
type CutoverBackoffDecision struct {
	State           CandidateState
	Allowed         bool
	Ready           bool
	RetireCandidate bool
	Deadline        time.Time
	BackoffUntil    time.Time
	RetryAfter      time.Duration
	Reason          string
}

type cutoverBackoffEntry struct {
	candidateStartedAt time.Time
	candidateReady     bool
	failedAt           time.Time
	backoffUntil       time.Time
	lastReason         string
}

func (e *cutoverBackoffEntry) clearCandidate() {
	e.candidateStartedAt = time.Time{}
	e.candidateReady = false
}

func (e *cutoverBackoffEntry) inBackoff() bool {
	return !e.backoffUntil.IsZero()
}

// CutoverBackoffTracker tracks per-lineage ADR-0016 §2 candidate-readiness
// timeouts (60 s default) and retry-backoff windows (10 m default) after a
// failed or slow respawn candidate.
//
// It performs no I/O and is not internally synchronized; callers sharing it
// across goroutines must hold their own lock.
type CutoverBackoffTracker struct {
	readinessTimeout time.Duration
	retryBackoff     time.Duration
	entries          map[string]*cutoverBackoffEntry
}

// NewCutoverBackoffTracker constructs a CutoverBackoffTracker using
// DefaultCandidateReadinessTimeout when readinessTimeout <= 0 and
// DefaultCutoverRetryBackoff when retryBackoff <= 0.
func NewCutoverBackoffTracker(readinessTimeout, retryBackoff time.Duration) *CutoverBackoffTracker {
	if readinessTimeout <= 0 {
		readinessTimeout = DefaultCandidateReadinessTimeout
	}
	if retryBackoff <= 0 {
		retryBackoff = DefaultCutoverRetryBackoff
	}
	return &CutoverBackoffTracker{
		readinessTimeout: readinessTimeout,
		retryBackoff:     retryBackoff,
		entries:          map[string]*cutoverBackoffEntry{},
	}
}

// CanRetry reports whether lineage is currently eligible to start a new
// respawn candidate at now without mutating tracker state.
func (t *CutoverBackoffTracker) CanRetry(lineage string, now time.Time) CutoverBackoffDecision {
	key, errDecision, ok := t.validateInputs(lineage, now)
	if !ok {
		return errDecision
	}
	e := t.entries[key]
	if e == nil {
		return CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: true,
		}
	}
	if e.inBackoff() {
		if !e.failedAt.IsZero() && now.Before(e.failedAt) {
			return CutoverBackoffDecision{
				State:        CandidateBackoff,
				Allowed:      false,
				BackoffUntil: e.backoffUntil,
				Reason:       "cutover backoff: clock skew (now before failure timestamp)",
			}
		}
		if now.Before(e.backoffUntil) {
			return t.backoffDecision(e, now, false)
		}
		return CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: true,
		}
	}
	if !e.candidateStartedAt.IsZero() {
		if e.candidateReady {
			return CutoverBackoffDecision{
				State:   CandidateWaiting,
				Allowed: false,
				Ready:   true,
				Reason:  "cutover waiting: candidate ready, awaiting cutover",
			}
		}
		if now.Before(e.candidateStartedAt) {
			return CutoverBackoffDecision{
				State:   CandidateWaiting,
				Allowed: false,
				Reason:  "cutover waiting: clock skew (now before candidate start)",
			}
		}
		elapsed := now.Sub(e.candidateStartedAt)
		if elapsed >= t.readinessTimeout {
			return CutoverBackoffDecision{
				State:           CandidateBackoff,
				Allowed:         false,
				RetireCandidate: true,
				Reason:          fmt.Sprintf("cutover timeout: no first status after %s", elapsed.Truncate(time.Second)),
			}
		}
		return CutoverBackoffDecision{
			State:    CandidateWaiting,
			Allowed:  false,
			Deadline: e.candidateStartedAt.Add(t.readinessTimeout),
			Reason:   "cutover waiting: candidate awaiting first status",
		}
	}
	return CutoverBackoffDecision{
		State:   CandidateIdle,
		Allowed: true,
	}
}

// StartCandidate attempts to register a newly started replacement candidate
// for lineage at now. It refuses while in retry backoff or while another
// candidate is already waiting, and transitions a timed-out waiting candidate
// straight into backoff instead of spin-retrying.
func (t *CutoverBackoffTracker) StartCandidate(lineage string, now time.Time) CutoverBackoffDecision {
	key, errDecision, ok := t.validateInputs(lineage, now)
	if !ok {
		return errDecision
	}
	e := t.entries[key]
	if e != nil {
		if e.inBackoff() {
			if !e.failedAt.IsZero() && now.Before(e.failedAt) {
				return CutoverBackoffDecision{
					State:        CandidateBackoff,
					Allowed:      false,
					BackoffUntil: e.backoffUntil,
					Reason:       "cutover backoff: clock skew (now before failure timestamp)",
				}
			}
			if now.Before(e.backoffUntil) {
				return t.backoffDecision(e, now, false)
			}
			// Backoff window expired; allow starting a fresh candidate.
			e.failedAt = time.Time{}
			e.backoffUntil = time.Time{}
			e.lastReason = ""
		} else if !e.candidateStartedAt.IsZero() {
			if e.candidateReady {
				return CutoverBackoffDecision{
					State:   CandidateWaiting,
					Allowed: false,
					Ready:   true,
					Reason:  "cutover waiting: candidate ready, awaiting cutover",
				}
			}
			if now.Before(e.candidateStartedAt) {
				return CutoverBackoffDecision{
					State:   CandidateWaiting,
					Allowed: false,
					Reason:  "cutover waiting: clock skew (now before candidate start)",
				}
			}
			if now.Sub(e.candidateStartedAt) >= t.readinessTimeout {
				return t.enterBackoff(e, now, "readiness timeout", true)
			}
			return CutoverBackoffDecision{
				State:    CandidateWaiting,
				Allowed:  false,
				Deadline: e.candidateStartedAt.Add(t.readinessTimeout),
				Reason:   "cutover waiting: candidate already in flight",
			}
		}
	} else {
		e = &cutoverBackoffEntry{}
		t.entries[key] = e
	}
	e.candidateStartedAt = now
	e.candidateReady = false
	return CutoverBackoffDecision{
		State:    CandidateWaiting,
		Allowed:  true,
		Deadline: now.Add(t.readinessTimeout),
	}
}

// ObserveReadiness records whether a waiting candidate for lineage has emitted
// its first status by now. If the readiness timeout (>= 60 s by default) has
// elapsed without timely first status, the tracker retires the candidate and
// enters the retry backoff window (10 m by default).
func (t *CutoverBackoffTracker) ObserveReadiness(lineage string, firstStatusReceived bool, now time.Time) CutoverBackoffDecision {
	key, errDecision, ok := t.validateInputs(lineage, now)
	if !ok {
		return errDecision
	}
	e := t.entries[key]
	if e == nil {
		return CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: true,
		}
	}
	if e.inBackoff() {
		if !e.failedAt.IsZero() && now.Before(e.failedAt) {
			return CutoverBackoffDecision{
				State:        CandidateBackoff,
				Allowed:      false,
				BackoffUntil: e.backoffUntil,
				Reason:       "cutover backoff: clock skew (now before failure timestamp)",
			}
		}
		if now.Before(e.backoffUntil) {
			return t.backoffDecision(e, now, false)
		}
		e.failedAt = time.Time{}
		e.backoffUntil = time.Time{}
		e.lastReason = ""
		return CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: true,
		}
	}
	if e.candidateStartedAt.IsZero() {
		return CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: true,
		}
	}
	if e.candidateReady {
		return CutoverBackoffDecision{
			State:   CandidateWaiting,
			Allowed: false,
			Ready:   true,
			Reason:  "cutover waiting: candidate ready, awaiting cutover",
		}
	}
	if now.Before(e.candidateStartedAt) {
		return CutoverBackoffDecision{
			State:   CandidateWaiting,
			Allowed: false,
			Reason:  "cutover waiting: clock skew (now before candidate start)",
		}
	}
	elapsed := now.Sub(e.candidateStartedAt)
	if elapsed >= t.readinessTimeout {
		reason := fmt.Sprintf("readiness timeout after %s", elapsed.Truncate(time.Second))
		if firstStatusReceived {
			reason = fmt.Sprintf("slow candidate first status after %s", elapsed.Truncate(time.Second))
		}
		return t.enterBackoff(e, now, reason, true)
	}
	if firstStatusReceived {
		e.candidateReady = true
		return CutoverBackoffDecision{
			State:    CandidateWaiting,
			Allowed:  false,
			Ready:    true,
			Deadline: e.candidateStartedAt.Add(t.readinessTimeout),
			Reason:   "candidate ready for phase-two recheck",
		}
	}
	return CutoverBackoffDecision{
		State:    CandidateWaiting,
		Allowed:  false,
		Deadline: e.candidateStartedAt.Add(t.readinessTimeout),
		Reason:   "cutover waiting: candidate awaiting first status",
	}
}

// RecordFailure retires any active candidate for lineage and starts the retry
// backoff window at now.
func (t *CutoverBackoffTracker) RecordFailure(lineage string, now time.Time, reason string) CutoverBackoffDecision {
	key, errDecision, ok := t.validateInputs(lineage, now)
	if !ok {
		return errDecision
	}
	e := t.entries[key]
	if e == nil {
		e = &cutoverBackoffEntry{}
		t.entries[key] = e
	}
	return t.enterBackoff(e, now, strings.TrimSpace(reason), true)
}

// RecordSuccess clears any waiting candidate or retry backoff state for lineage
// after a verified successful cutover.
func (t *CutoverBackoffTracker) RecordSuccess(lineage string) {
	key := strings.TrimSpace(lineage)
	if key == "" {
		return
	}
	delete(t.entries, key)
}

// Reset manually clears any waiting candidate or retry backoff state for
// lineage so it becomes immediately eligible again.
func (t *CutoverBackoffTracker) Reset(lineage string) {
	key := strings.TrimSpace(lineage)
	if key == "" {
		return
	}
	delete(t.entries, key)
}

func (t *CutoverBackoffTracker) validateInputs(lineage string, now time.Time) (string, CutoverBackoffDecision, bool) {
	key := strings.TrimSpace(lineage)
	if key == "" {
		return "", CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: false,
			Reason:  "cutover backoff: empty lineage",
		}, false
	}
	if now.IsZero() {
		return "", CutoverBackoffDecision{
			State:   CandidateIdle,
			Allowed: false,
			Reason:  "cutover backoff: clock unavailable",
		}, false
	}
	return key, CutoverBackoffDecision{}, true
}

func (t *CutoverBackoffTracker) enterBackoff(e *cutoverBackoffEntry, now time.Time, reason string, retire bool) CutoverBackoffDecision {
	e.clearCandidate()
	e.failedAt = now
	e.backoffUntil = now.Add(t.retryBackoff)
	if reason == "" {
		reason = "candidate failed"
	}
	e.lastReason = reason
	return t.backoffDecision(e, now, retire)
}

func (t *CutoverBackoffTracker) backoffDecision(e *cutoverBackoffEntry, now time.Time, retire bool) CutoverBackoffDecision {
	retryAfter := e.backoffUntil.Sub(now)
	if retryAfter < 0 {
		retryAfter = 0
	}
	reason := fmt.Sprintf("cutover backoff: retry suppressed for %s", retryAfter.Truncate(time.Second))
	if e.lastReason != "" {
		reason = fmt.Sprintf("%s (%s)", reason, e.lastReason)
	}
	return CutoverBackoffDecision{
		State:           CandidateBackoff,
		Allowed:         false,
		RetireCandidate: retire,
		BackoffUntil:    e.backoffUntil,
		RetryAfter:      retryAfter,
		Reason:          reason,
	}
}
