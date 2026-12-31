package station

import (
	"fmt"
	"strings"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

// DefaultStartQueueDrainDebounce is the minimum interval between repeated
// start-queue slot-free advisories for the same bucket.
const DefaultStartQueueDrainDebounce = 5 * time.Minute

// StartQueueDrainConfig configures StartQueueDrainer.
// Non-positive durations fall back to DefaultStartQueueDrainDebounce.
type StartQueueDrainConfig struct {
	Debounce time.Duration
}

// SlotSnapshot summarizes live fleet tab counts relevant to ADR-0018 §3
// queue buckets.
type SlotSnapshot struct {
	TotalLive   int
	ScopeCounts map[string]int
	ChildCounts map[string]int
}

// CountSlots computes live local_tabs, scope:<path>, and children:<lineage>
// counts from station BudgetSnapshot records. Non-live peers are excluded.
func CountSlots(snaps []BudgetSnapshot) SlotSnapshot {
	out := SlotSnapshot{
		ScopeCounts: map[string]int{},
		ChildCounts: map[string]int{},
	}
	for _, snap := range snaps {
		termState := strings.ToLower(strings.TrimSpace(snap.State))
		if termState != "" && termState != "live" {
			continue
		}
		out.TotalLive++
		if norm, err := config.NormalizeScope(snap.Scope); err == nil && norm != "" {
			for _, prefix := range scopePrefixes(norm) {
				out.ScopeCounts[prefix]++
			}
		}
		if parentLin := strings.TrimSpace(snap.ParentLineage); parentLin != "" {
			out.ChildCounts[parentLin]++
		}
	}
	return out
}

// scopePrefixes returns norm and each ancestor scope prefix from most specific
// to least specific (matching internal/cli).
func scopePrefixes(norm string) []string {
	if norm == "" {
		return nil
	}
	parts := strings.Split(norm, "/")
	out := make([]string, 0, len(parts))
	for i := len(parts); i >= 1; i-- {
		out = append(out, strings.Join(parts[:i], "/"))
	}
	return out
}

// BucketHasRoom reports whether a single startqueue bucket currently has room
// under person-owned limits and budgets. Unknown bucket prefixes fail closed.
func BucketHasRoom(bucket string, slots SlotSnapshot, limits config.Limits, budgets config.Budgets) bool {
	bucket = strings.TrimSpace(bucket)
	switch {
	case strings.HasPrefix(bucket, "children:"):
		lineage := strings.TrimSpace(strings.TrimPrefix(bucket, "children:"))
		if limits.Children != nil && slots.ChildCounts[lineage] >= *limits.Children {
			return false
		}
		return true
	case strings.HasPrefix(bucket, "local_tabs:"):
		rawScope := strings.TrimSpace(strings.TrimPrefix(bucket, "local_tabs:"))
		norm := ""
		if rawScope != "" && rawScope != "root" {
			var err error
			norm, err = config.NormalizeScope(rawScope)
			if err != nil {
				return false
			}
		}
		if limits.LocalTabs != nil && slots.TotalLive >= *limits.LocalTabs {
			return false
		}
		if budgets.TotalLocalTabs != nil && slots.TotalLive >= *budgets.TotalLocalTabs {
			return false
		}
		if norm != "" && len(budgets.Scopes) > 0 {
			for _, prefix := range scopePrefixes(norm) {
				if capVal, ok := budgets.Scopes[prefix]; ok && slots.ScopeCounts[prefix] >= capVal {
					return false
				}
			}
		}
		return true
	default:
		return false
	}
}

// StartQueueDrainDecision describes the oldest eligible FIFO queue entry to
// pop and notify when all of its resource buckets have room.
type StartQueueDrainDecision struct {
	Entry     startqueue.Entry
	Recipient string
	Buckets   []string
}

// Body formats the advisory mail sent to the requester/parent lineage.
func (d StartQueueDrainDecision) Body() string {
	var parts []string
	parts = append(parts, fmt.Sprintf("start queue slot open for %s", d.Entry.ID))
	if len(d.Buckets) > 0 {
		parts = append(parts, fmt.Sprintf("buckets=[%s]", strings.Join(d.Buckets, ", ")))
	}
	if lane := strings.TrimSpace(d.Entry.Lane); lane != "" {
		parts = append(parts, fmt.Sprintf("lane=%s", lane))
	}
	if task := strings.TrimSpace(d.Entry.Task); task != "" {
		parts = append(parts, fmt.Sprintf("task=%q", task))
	}
	return strings.Join(parts, " ") + " (popped from FIFO queue; not auto-spawned — retry fleet new)"
}

func startQueueRecipient(e startqueue.Entry) string {
	if parent := strings.TrimSpace(e.Parent); parent != "" {
		return parent
	}
	return strings.TrimSpace(e.Lineage)
}

// StartQueueDrainer is a pure, deterministic planner for ADR-0018 §3 FIFO
// start-queue draining. It performs no I/O and is not internally synchronized;
// callers sharing it across goroutines must hold their own lock (Server uses
// budgetMu).
type StartQueueDrainer struct {
	debounce     time.Duration
	lastNotified map[string]time.Time
}

// NewStartQueueDrainer constructs a StartQueueDrainer with DefaultStartQueueDrainDebounce
// when cfg.Debounce is non-positive.
func NewStartQueueDrainer(cfg StartQueueDrainConfig) *StartQueueDrainer {
	debounce := cfg.Debounce
	if debounce <= 0 {
		debounce = DefaultStartQueueDrainDebounce
	}
	return &StartQueueDrainer{
		debounce:     debounce,
		lastNotified: map[string]time.Time{},
	}
}

// Plan returns at most one oldest FIFO entry per resource bucket whose required
// buckets all currently have room and are not inside the debounce window.
// Entries waiting behind an older entry sharing a bucket are held in FIFO order.
func (d *StartQueueDrainer) Plan(entries []startqueue.Entry, slots SlotSnapshot, limits config.Limits, budgets config.Budgets, now time.Time) []StartQueueDrainDecision {
	if d == nil || len(entries) == 0 {
		return nil
	}
	if d.lastNotified == nil {
		d.lastNotified = map[string]time.Time{}
	}
	blocked := map[string]bool{}
	var decisions []StartQueueDrainDecision

	for _, e := range entries {
		if len(e.Buckets) == 0 {
			continue
		}
		if anyBlocked(e.Buckets, blocked) {
			markBlocked(e.Buckets, blocked)
			continue
		}
		hasRoom := true
		for _, b := range e.Buckets {
			if !BucketHasRoom(b, slots, limits, budgets) {
				hasRoom = false
				break
			}
		}
		if !hasRoom {
			markBlocked(e.Buckets, blocked)
			continue
		}
		if d.isDebounced(e.Buckets, now) {
			markBlocked(e.Buckets, blocked)
			continue
		}
		for _, b := range e.Buckets {
			d.lastNotified[b] = now
		}
		markBlocked(e.Buckets, blocked)
		decisions = append(decisions, StartQueueDrainDecision{
			Entry:     e,
			Recipient: startQueueRecipient(e),
			Buckets:   append([]string(nil), e.Buckets...),
		})
	}
	return decisions
}

// ClearNotified releases debounce latches for buckets so a transient mail or
// queue-remove failure can be retried on the next tick.
func (d *StartQueueDrainer) ClearNotified(buckets []string) {
	if d == nil || d.lastNotified == nil {
		return
	}
	for _, b := range buckets {
		delete(d.lastNotified, b)
	}
}

func (d *StartQueueDrainer) isDebounced(buckets []string, now time.Time) bool {
	for _, b := range buckets {
		if last, ok := d.lastNotified[b]; ok && now.Sub(last) < d.debounce {
			return true
		}
	}
	return false
}

func anyBlocked(buckets []string, blocked map[string]bool) bool {
	for _, b := range buckets {
		if blocked[b] {
			return true
		}
	}
	return false
}

func markBlocked(buckets []string, blocked map[string]bool) {
	for _, b := range buckets {
		blocked[b] = true
	}
}
