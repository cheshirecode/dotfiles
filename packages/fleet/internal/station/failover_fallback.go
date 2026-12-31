package station

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// FailoverCandidatePhase tracks the lifecycle of a single failover candidate.
// Transport delivery receipt (FailoverPhaseDelivered) is intentionally distinct
// from verified provider execution health (FailoverPhaseHealthy) so a stand-in
// that accepts the first message and then fails post-delivery does not retire
// the predecessor or halt the fallback chain (ADR-0016, ADR-0028 F2).
type FailoverCandidatePhase string

const (
	FailoverPhasePending   FailoverCandidatePhase = "pending"
	FailoverPhaseDelivered FailoverCandidatePhase = "delivered"
	FailoverPhaseHealthy   FailoverCandidatePhase = "healthy"
	FailoverPhaseFailed    FailoverCandidatePhase = "failed"
)

// ErrNoFailoverState is returned when a failover transition is recorded for a
// lineage with no active fallback state.
var ErrNoFailoverState = errors.New("station: no active failover fallback state")

// FailoverCandidate records the attempt state for one stand-in candidate.
type FailoverCandidate struct {
	Addr      string                 `json:"addr,omitempty"`
	Harness   string                 `json:"harness"`
	Model     string                 `json:"model,omitempty"`
	Phase     FailoverCandidatePhase `json:"phase"`
	Delivered bool                   `json:"delivered"`
	Healthy   bool                   `json:"healthy"`
	Error     string                 `json:"error,omitempty"`
	UpdatedAt time.Time              `json:"updated_at,omitempty"`
}

// FailoverFallbackState tracks an in-progress failover attempt chain for one
// lineage. Complete becomes true only when a candidate reaches
// FailoverPhaseHealthy; transport delivery alone leaves Complete false and
// preserves RollbackAddr/RollbackHarness and remaining fallback candidates.
type FailoverFallbackState struct {
	Lineage         string              `json:"lineage"`
	RollbackAddr    string              `json:"rollback_addr,omitempty"`
	RollbackHarness string              `json:"rollback_harness,omitempty"`
	Candidates      []FailoverCandidate `json:"candidates,omitempty"`
	CurrentIndex    int                 `json:"current_index"`
	Exhausted       bool                `json:"exhausted"`
	Complete        bool                `json:"complete"`
	UpdatedAt       time.Time           `json:"updated_at,omitempty"`
}

// BuildFailoverCandidates constructs ordered failover candidates from order
// (HARNESS_ORDER), skipping empty entries, duplicates, and currentHarness.
// opencode receives QuotaFailoverModel; other harnesses get an empty model so
// no vendor model string leaks across harnesses.
func BuildFailoverCandidates(order []string, currentHarness string) []FailoverCandidate {
	cur := strings.ToLower(strings.TrimSpace(currentHarness))
	seen := make(map[string]bool, len(order))
	if cur != "" {
		seen[cur] = true
	}
	var out []FailoverCandidate
	for _, raw := range order {
		h := strings.ToLower(strings.TrimSpace(raw))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		model := ""
		if h == QuotaFailoverHarness {
			model = QuotaFailoverModel
		}
		out = append(out, FailoverCandidate{
			Harness: h,
			Model:   model,
			Phase:   FailoverPhasePending,
		})
	}
	return out
}

// NewFailoverFallbackState initializes a fallback chain preserving the
// predecessor as the rollback target. No candidate is marked healthy or
// complete at creation time.
func NewFailoverFallbackState(lineage, rollbackAddr, rollbackHarness string, candidates []FailoverCandidate, now time.Time) *FailoverFallbackState {
	copied := make([]FailoverCandidate, len(candidates))
	for i, c := range candidates {
		if c.Phase == "" {
			c.Phase = FailoverPhasePending
		}
		c.Harness = strings.ToLower(strings.TrimSpace(c.Harness))
		c.Addr = strings.TrimSpace(c.Addr)
		copied[i] = c
	}
	cur := -1
	if len(copied) > 0 {
		cur = 0
	}
	return &FailoverFallbackState{
		Lineage:         strings.TrimSpace(lineage),
		RollbackAddr:    strings.TrimSpace(rollbackAddr),
		RollbackHarness: strings.ToLower(strings.TrimSpace(rollbackHarness)),
		Candidates:      copied,
		CurrentIndex:    cur,
		Exhausted:       len(copied) == 0,
		Complete:        false,
		UpdatedAt:       now.UTC(),
	}
}

// clone returns a deep copy safe to expose outside s.quotaMu.
func (fs *FailoverFallbackState) clone() FailoverFallbackState {
	cp := *fs
	if fs.Candidates != nil {
		cp.Candidates = make([]FailoverCandidate, len(fs.Candidates))
		copy(cp.Candidates, fs.Candidates)
	}
	return cp
}

// CurrentCandidate returns the currently active candidate, if any.
func (fs *FailoverFallbackState) CurrentCandidate() (FailoverCandidate, bool) {
	if fs == nil || fs.CurrentIndex < 0 || fs.CurrentIndex >= len(fs.Candidates) {
		return FailoverCandidate{}, false
	}
	return fs.Candidates[fs.CurrentIndex], true
}

// CanRetirePredecessor reports whether the stand-in has been verified healthy
// and the predecessor may safely be retired. Transport delivery alone returns
// false.
func (fs *FailoverFallbackState) CanRetirePredecessor() bool {
	if fs == nil {
		return false
	}
	return fs.Complete && !fs.Exhausted
}

// EligibleForNextFallback reports whether at least one pending candidate
// remains to try after the current attempt.
func (fs *FailoverFallbackState) EligibleForNextFallback() bool {
	if fs == nil || fs.Complete || fs.Exhausted {
		return false
	}
	for i := range fs.Candidates {
		if i != fs.CurrentIndex && fs.Candidates[i].Phase == FailoverPhasePending {
			return true
		}
	}
	return false
}

// RollbackTarget returns the preserved predecessor address/harness.
func (fs *FailoverFallbackState) RollbackTarget() (addr, harness string, ok bool) {
	if fs == nil {
		return "", "", false
	}
	if fs.RollbackAddr == "" && fs.RollbackHarness == "" {
		return "", "", false
	}
	return fs.RollbackAddr, fs.RollbackHarness, true
}

func (fs *FailoverFallbackState) findCandidateIndex(addr, harness string) (int, error) {
	a := strings.TrimSpace(addr)
	h := strings.ToLower(strings.TrimSpace(harness))
	if fs.CurrentIndex >= 0 && fs.CurrentIndex < len(fs.Candidates) {
		cur := fs.Candidates[fs.CurrentIndex]
		if (a == "" || cur.Addr == "" || cur.Addr == a) && (h == "" || cur.Harness == h) {
			return fs.CurrentIndex, nil
		}
	}
	for i, c := range fs.Candidates {
		if a != "" && c.Addr == a {
			return i, nil
		}
		if h != "" && c.Harness == h && c.Phase != FailoverPhaseFailed {
			return i, nil
		}
	}
	return -1, fmt.Errorf("station: failover candidate (addr=%q harness=%q) not found in lineage %q", a, h, fs.Lineage)
}

// RecordDelivered records transport first-message delivery receipt for a
// candidate. It deliberately leaves Healthy=false and Complete=false so the
// predecessor is not retired and fallback eligibility remains open.
func (fs *FailoverFallbackState) RecordDelivered(addr, harness string, now time.Time) error {
	if fs == nil {
		return ErrNoFailoverState
	}
	idx, err := fs.findCandidateIndex(addr, harness)
	if err != nil {
		return err
	}
	c := &fs.Candidates[idx]
	if a := strings.TrimSpace(addr); a != "" {
		c.Addr = a
	}
	c.Delivered = true
	c.Healthy = false
	c.Phase = FailoverPhaseDelivered
	c.Error = ""
	c.UpdatedAt = now.UTC()
	fs.CurrentIndex = idx
	fs.Complete = false
	fs.Exhausted = false
	fs.UpdatedAt = now.UTC()
	return nil
}

// RecordHealthy confirms provider execution success for a candidate, marking
// failover complete.
func (fs *FailoverFallbackState) RecordHealthy(addr, harness string, now time.Time) error {
	if fs == nil {
		return ErrNoFailoverState
	}
	idx, err := fs.findCandidateIndex(addr, harness)
	if err != nil {
		return err
	}
	c := &fs.Candidates[idx]
	if a := strings.TrimSpace(addr); a != "" {
		c.Addr = a
	}
	c.Healthy = true
	c.Phase = FailoverPhaseHealthy
	c.Error = ""
	c.UpdatedAt = now.UTC()
	fs.CurrentIndex = idx
	fs.Complete = true
	fs.Exhausted = false
	fs.UpdatedAt = now.UTC()
	return nil
}

// RecordFailed marks a candidate failed (whether pre-delivery or post-delivery)
// and advances to the next pending candidate when available. If all candidates
// are exhausted, Exhausted becomes true while RollbackAddr/RollbackHarness
// remain preserved for caller rollback.
func (fs *FailoverFallbackState) RecordFailed(addr, harness, reason string, now time.Time) (FailoverCandidate, bool, error) {
	if fs == nil {
		return FailoverCandidate{}, false, ErrNoFailoverState
	}
	idx, err := fs.findCandidateIndex(addr, harness)
	if err != nil {
		return FailoverCandidate{}, false, err
	}
	c := &fs.Candidates[idx]
	if a := strings.TrimSpace(addr); a != "" {
		c.Addr = a
	}
	c.Phase = FailoverPhaseFailed
	c.Healthy = false
	c.Error = strings.TrimSpace(reason)
	c.UpdatedAt = now.UTC()
	fs.Complete = false
	fs.UpdatedAt = now.UTC()

	for i := range fs.Candidates {
		if fs.Candidates[i].Phase == FailoverPhasePending {
			fs.CurrentIndex = i
			fs.Exhausted = false
			return fs.Candidates[i], true, nil
		}
	}
	fs.Exhausted = true
	return FailoverCandidate{}, false, nil
}

// BeginFailoverFallback starts (or replaces) a candidate failover chain for
// lineage on the server, preserving the predecessor as rollback target.
func (s *Server) BeginFailoverFallback(lineage, rollbackAddr, rollbackHarness string, candidates []FailoverCandidate) FailoverFallbackState {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quotaPeerFallbacks == nil {
		s.quotaPeerFallbacks = map[string]*FailoverFallbackState{}
	}
	fs := NewFailoverFallbackState(lineage, rollbackAddr, rollbackHarness, candidates, s.nowFunc().UTC())
	s.quotaPeerFallbacks[lineage] = fs
	return fs.clone()
}

// ConfirmFailoverDelivered records transport first-message delivery receipt for
// a candidate without marking failover complete or retiring the predecessor.
func (s *Server) ConfirmFailoverDelivered(lineage, addr, harness string) error {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	fs := s.quotaPeerFallbacks[lineage]
	if fs == nil {
		return ErrNoFailoverState
	}
	return fs.RecordDelivered(addr, harness, s.nowFunc().UTC())
}

// RecordFailoverFailure marks a candidate failed (including post-delivery
// provider failures) and returns the next pending fallback candidate if one
// exists. Exhausted chains keep the rollback target intact.
func (s *Server) RecordFailoverFailure(lineage, addr, harness, reason string) (FailoverCandidate, bool, error) {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	fs := s.quotaPeerFallbacks[lineage]
	if fs == nil {
		return FailoverCandidate{}, false, ErrNoFailoverState
	}
	return fs.RecordFailed(addr, harness, reason, s.nowFunc().UTC())
}

// ConfirmFailoverHealthy confirms verified provider execution success for a
// candidate and clears the active fallback state for lineage.
func (s *Server) ConfirmFailoverHealthy(lineage, addr, harness string) error {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	fs := s.quotaPeerFallbacks[lineage]
	if fs == nil {
		return ErrNoFailoverState
	}
	if err := fs.RecordHealthy(addr, harness, s.nowFunc().UTC()); err != nil {
		return err
	}
	delete(s.quotaPeerFallbacks, lineage)
	return nil
}

// FailoverFallbackSnapshot returns a copy of the active fallback state for
// lineage, if present.
func (s *Server) FailoverFallbackSnapshot(lineage string) (FailoverFallbackState, bool) {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	fs := s.quotaPeerFallbacks[lineage]
	if fs == nil {
		return FailoverFallbackState{}, false
	}
	return fs.clone(), true
}

// ClearFailoverFallback removes fallback state for lineage (or all lineages
// when lineage is empty).
func (s *Server) ClearFailoverFallback(lineage string) {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if lineage == "" {
		s.quotaPeerFallbacks = map[string]*FailoverFallbackState{}
		return
	}
	delete(s.quotaPeerFallbacks, lineage)
}
