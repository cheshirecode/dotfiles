package station

import (
	"errors"
	"testing"
	"time"
)

func TestFailoverFallback_DeliveryWithoutHealthDoesNotComplete(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: t.TempDir(),
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})

	cands := BuildFailoverCandidates([]string{"agy", "opencode", "claude"}, "agy")
	if len(cands) != 2 || cands[0].Harness != "opencode" || cands[1].Harness != "claude" {
		t.Fatalf("candidates = %+v, want [opencode, claude]", cands)
	}
	if cands[0].Model != QuotaFailoverModel || cands[1].Model != "" {
		t.Fatalf("candidate models = (%q, %q), want (%q, \"\")", cands[0].Model, cands[1].Model, QuotaFailoverModel)
	}

	srv.BeginFailoverFallback("orch-main", "tAgy1", "agy", cands)
	if err := srv.ConfirmFailoverDelivered("orch-main", "tOpen1", "opencode"); err != nil {
		t.Fatalf("ConfirmFailoverDelivered: %v", err)
	}

	snap, ok := srv.FailoverFallbackSnapshot("orch-main")
	if !ok {
		t.Fatalf("expected active fallback state after delivery receipt")
	}
	if snap.Complete {
		t.Fatalf("delivery receipt must NOT mark failover Complete")
	}
	if snap.CanRetirePredecessor() {
		t.Fatalf("delivery receipt without health must NOT allow retiring predecessor")
	}
	if !snap.EligibleForNextFallback() {
		t.Fatalf("expected next fallback to remain eligible after delivery-only receipt")
	}
	cur, ok := snap.CurrentCandidate()
	if !ok {
		t.Fatalf("missing current candidate")
	}
	if cur.Phase != FailoverPhaseDelivered || !cur.Delivered || cur.Healthy || cur.Addr != "tOpen1" {
		t.Fatalf("current candidate = %+v, want delivered=true healthy=false addr=tOpen1 phase=delivered", cur)
	}
	rbAddr, rbHarness, hasRB := snap.RollbackTarget()
	if !hasRB || rbAddr != "tAgy1" || rbHarness != "agy" {
		t.Fatalf("rollback target = (%q, %q, %v), want (tAgy1, agy, true)", rbAddr, rbHarness, hasRB)
	}
}

func TestFailoverFallback_PostDeliveryFailureTriggersNextFallback(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 5, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: t.TempDir(),
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})

	cands := BuildFailoverCandidates([]string{"agy", "opencode", "claude"}, "agy")
	srv.BeginFailoverFallback("orch-main", "tAgy1", "agy", cands)

	// First stand-in accepts first-message delivery, then fails post-delivery with exhausted credits.
	if err := srv.ConfirmFailoverDelivered("orch-main", "tOpen1", "opencode"); err != nil {
		t.Fatalf("ConfirmFailoverDelivered(opencode): %v", err)
	}
	next, hasNext, err := srv.RecordFailoverFailure("orch-main", "tOpen1", "opencode", "insufficient_credits")
	if err != nil {
		t.Fatalf("RecordFailoverFailure(opencode): %v", err)
	}
	if !hasNext {
		t.Fatalf("expected second fallback candidate after post-delivery failure")
	}
	if next.Harness != "claude" || next.Phase != FailoverPhasePending {
		t.Fatalf("next candidate = %+v, want pending claude", next)
	}

	snap, ok := srv.FailoverFallbackSnapshot("orch-main")
	if !ok {
		t.Fatalf("fallback state unexpectedly cleared on post-delivery failure")
	}
	if snap.Complete || snap.Exhausted {
		t.Fatalf("state after first post-delivery failure = (complete=%v, exhausted=%v), want (false, false)", snap.Complete, snap.Exhausted)
	}
	if first := snap.Candidates[0]; first.Phase != FailoverPhaseFailed || !first.Delivered || first.Healthy || first.Error != "insufficient_credits" {
		t.Fatalf("failed candidate = %+v, want phase=failed delivered=true healthy=false error=insufficient_credits", first)
	}
	if cur, ok := snap.CurrentCandidate(); !ok || cur.Harness != "claude" {
		t.Fatalf("current candidate after failure = (%+v, %v), want claude", cur, ok)
	}
}

func TestFailoverFallback_ExhaustedCandidatesPreserveRollbackTarget(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 10, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: t.TempDir(),
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})

	cands := BuildFailoverCandidates([]string{"agy", "opencode", "claude"}, "agy")
	srv.BeginFailoverFallback("orch-main", "tAgy1", "agy", cands)

	// Exhaust candidate 1 (post-delivery failure).
	if err := srv.ConfirmFailoverDelivered("orch-main", "tOpen1", "opencode"); err != nil {
		t.Fatalf("ConfirmFailoverDelivered(opencode): %v", err)
	}
	if _, hasNext, err := srv.RecordFailoverFailure("orch-main", "tOpen1", "opencode", "credits_exhausted"); err != nil || !hasNext {
		t.Fatalf("first failure = (hasNext=%v, err=%v), want (true, nil)", hasNext, err)
	}

	// Exhaust candidate 2 (post-delivery failure).
	if err := srv.ConfirmFailoverDelivered("orch-main", "tClaude1", "claude"); err != nil {
		t.Fatalf("ConfirmFailoverDelivered(claude): %v", err)
	}
	_, hasNext, err := srv.RecordFailoverFailure("orch-main", "tClaude1", "claude", "rate_limited")
	if err != nil {
		t.Fatalf("RecordFailoverFailure(claude): %v", err)
	}
	if hasNext {
		t.Fatalf("expected no further fallback candidates after exhaustion")
	}

	snap, ok := srv.FailoverFallbackSnapshot("orch-main")
	if !ok {
		t.Fatalf("expected exhausted fallback state to remain available for rollback")
	}
	if !snap.Exhausted || snap.Complete {
		t.Fatalf("exhausted state = (exhausted=%v, complete=%v), want (true, false)", snap.Exhausted, snap.Complete)
	}
	if snap.CanRetirePredecessor() {
		t.Fatalf("exhausted chain must NOT allow retiring predecessor")
	}
	if snap.EligibleForNextFallback() {
		t.Fatalf("exhausted chain must NOT report EligibleForNextFallback")
	}
	rbAddr, rbHarness, hasRB := snap.RollbackTarget()
	if !hasRB || rbAddr != "tAgy1" || rbHarness != "agy" {
		t.Fatalf("rollback target = (%q, %q, %v), want (tAgy1, agy, true)", rbAddr, rbHarness, hasRB)
	}
}

func TestFailoverFallback_HealthyConfirmClearsFallbackState(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 15, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: t.TempDir(),
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})

	cands := BuildFailoverCandidates([]string{"agy", "opencode", "claude"}, "agy")
	srv.BeginFailoverFallback("orch-main", "tAgy1", "agy", cands)

	if err := srv.ConfirmFailoverDelivered("orch-main", "tOpen1", "opencode"); err != nil {
		t.Fatalf("ConfirmFailoverDelivered(opencode): %v", err)
	}
	if _, hasNext, err := srv.RecordFailoverFailure("orch-main", "tOpen1", "opencode", "credits_exhausted"); err != nil || !hasNext {
		t.Fatalf("first failure = (hasNext=%v, err=%v), want (true, nil)", hasNext, err)
	}
	if err := srv.ConfirmFailoverDelivered("orch-main", "tClaude1", "claude"); err != nil {
		t.Fatalf("ConfirmFailoverDelivered(claude): %v", err)
	}
	if err := srv.ConfirmFailoverHealthy("orch-main", "tClaude1", "claude"); err != nil {
		t.Fatalf("ConfirmFailoverHealthy(claude): %v", err)
	}

	if snap, ok := srv.FailoverFallbackSnapshot("orch-main"); ok {
		t.Fatalf("expected fallback state to be cleared on healthy confirmation, got %+v", snap)
	}
	if err := srv.ConfirmFailoverHealthy("orch-main", "tClaude1", "claude"); !errors.Is(err, ErrNoFailoverState) {
		t.Fatalf("second ConfirmFailoverHealthy err = %v, want ErrNoFailoverState", err)
	}

	// Unit-level state check: RecordHealthy marks Complete and allows retiring predecessor.
	fs := NewFailoverFallbackState("orch-unit", "tAgy1", "agy", cands, now)
	if err := fs.RecordDelivered("tOpen1", "opencode", now); err != nil {
		t.Fatalf("RecordDelivered: %v", err)
	}
	if fs.CanRetirePredecessor() {
		t.Fatalf("CanRetirePredecessor must be false before healthy confirmation")
	}
	if err := fs.RecordHealthy("tOpen1", "opencode", now); err != nil {
		t.Fatalf("RecordHealthy: %v", err)
	}
	if !fs.Complete || !fs.CanRetirePredecessor() {
		t.Fatalf("after RecordHealthy: complete=%v canRetire=%v, want (true, true)", fs.Complete, fs.CanRetirePredecessor())
	}
}
