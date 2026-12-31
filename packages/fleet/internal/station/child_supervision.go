package station

import (
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultChildStuckWorkingAfter is the default continuous "working"
	// duration before the supervisor sends one advisory mail to the parent
	// lineage (ADR-0018 §4).
	DefaultChildStuckWorkingAfter = 20 * time.Minute
	// DefaultChildBlockedAfter is the default continuous "blocked" duration
	// before the supervisor sends one "needs you" advisory mail to the parent
	// lineage (ADR-0018 §4).
	DefaultChildBlockedAfter = 15 * time.Minute
)

// ChildSupervisionConfig configures the thresholds for ChildSupervisor.
// Non-positive durations fall back to DefaultChildStuckWorkingAfter and
// DefaultChildBlockedAfter.
type ChildSupervisionConfig struct {
	StuckWorkingAfter time.Duration
	BlockedAfter      time.Duration
}

// ChildObservation is one tick's snapshot of a child peer for supervision.
type ChildObservation struct {
	Addr          string
	Name          string
	ParentLineage string
	State         string
	Status        string
}

// ChildAdvisory describes a single debounced stuck-working or blocked-needs-you
// advisory edge emitted by ChildSupervisor.
type ChildAdvisory struct {
	Addr          string
	Name          string
	ParentLineage string
	Status        string
	Since         time.Time
	Elapsed       time.Duration
	Reason        string
}

// Body formats the advisory message for parent-lineage system mail.
func (a ChildAdvisory) Body() string {
	label := a.Addr
	if a.Name != "" {
		label = fmt.Sprintf("%s (%s)", a.Name, a.Addr)
	}
	if a.Status == "blocked" {
		return fmt.Sprintf(
			"child %s needs you: blocked for %s (since %s)",
			label, a.Elapsed.Truncate(time.Second), a.Since.UTC().Format(time.RFC3339),
		)
	}
	return fmt.Sprintf(
		"child %s stuck working for %s (since %s)",
		label, a.Elapsed.Truncate(time.Second), a.Since.UTC().Format(time.RFC3339),
	)
}

type childSupervisionEntry struct {
	status string
	since  time.Time
	warned bool
}

// ChildSupervisor is a pure, deterministic tracker for ADR-0018 §4 child
// stuck-working and blocked-needs-you advisories. It performs no I/O and is
// not internally synchronized; callers sharing it across goroutines must hold
// their own lock (Server uses budgetMu).
type ChildSupervisor struct {
	stuckWorkingAfter time.Duration
	blockedAfter      time.Duration
	entries           map[string]childSupervisionEntry
}

// NewChildSupervisor constructs a ChildSupervisor with default thresholds for
// any non-positive field in cfg.
func NewChildSupervisor(cfg ChildSupervisionConfig) *ChildSupervisor {
	stuckAfter := cfg.StuckWorkingAfter
	if stuckAfter <= 0 {
		stuckAfter = DefaultChildStuckWorkingAfter
	}
	blockedAfter := cfg.BlockedAfter
	if blockedAfter <= 0 {
		blockedAfter = DefaultChildBlockedAfter
	}
	return &ChildSupervisor{
		stuckWorkingAfter: stuckAfter,
		blockedAfter:      blockedAfter,
		entries:           map[string]childSupervisionEntry{},
	}
}

// Observe advances the tracker for one tick and returns at most one advisory
// per child edge that has remained continuously "working" or "blocked" at or
// past its threshold. Parentless, empty-address, and non-live children are
// skipped and their prior latches are cleared.
func (c *ChildSupervisor) Observe(obs []ChildObservation, now time.Time) []ChildAdvisory {
	if c == nil {
		return nil
	}
	if c.entries == nil {
		c.entries = map[string]childSupervisionEntry{}
	}
	seen := make(map[string]bool, len(obs))
	var advisories []ChildAdvisory
	for _, o := range obs {
		addr := strings.TrimSpace(o.Addr)
		if addr == "" {
			continue
		}
		termState := strings.ToLower(strings.TrimSpace(o.State))
		if termState != "" && termState != "live" {
			continue
		}
		parentLin := strings.TrimSpace(o.ParentLineage)
		if parentLin == "" {
			continue
		}
		seen[addr] = true

		status := strings.ToLower(strings.TrimSpace(o.Status))
		if status != "working" && status != "blocked" {
			delete(c.entries, addr)
			continue
		}

		prev, ok := c.entries[addr]
		if !ok || prev.status != status {
			c.entries[addr] = childSupervisionEntry{
				status: status,
				since:  now,
				warned: false,
			}
			continue
		}
		if prev.warned {
			continue
		}

		threshold := c.stuckWorkingAfter
		reason := "stuck working"
		if status == "blocked" {
			threshold = c.blockedAfter
			reason = "needs you"
		}
		elapsed := now.Sub(prev.since)
		if elapsed < threshold {
			continue
		}

		prev.warned = true
		c.entries[addr] = prev
		advisories = append(advisories, ChildAdvisory{
			Addr:          addr,
			Name:          strings.TrimSpace(o.Name),
			ParentLineage: parentLin,
			Status:        status,
			Since:         prev.since,
			Elapsed:       elapsed,
			Reason:        reason,
		})
	}
	for addr := range c.entries {
		if !seen[addr] {
			delete(c.entries, addr)
		}
	}
	return advisories
}

// ClearWarned releases the debounce latch for addr while it remains in status,
// allowing the next tick to retry after a transient mail append failure.
func (c *ChildSupervisor) ClearWarned(addr, status string) {
	if c == nil || c.entries == nil {
		return
	}
	addr = strings.TrimSpace(addr)
	status = strings.ToLower(strings.TrimSpace(status))
	prev, ok := c.entries[addr]
	if !ok || prev.status != status {
		return
	}
	prev.warned = false
	c.entries[addr] = prev
}
