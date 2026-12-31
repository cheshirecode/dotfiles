package cli

import (
	"fmt"
	"strings"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

// handleSlotLimitRefusal prints the refusal message for a slot-limit hit
// (children, local_tabs, total_local_tabs, or scope budget). Unless --no-queue
// is set, it also persists a FIFO entry under <stateDir>/queue/ keyed by the
// given resource bucket and reports the queue receipt on stderr.
func handleSlotLimitRefusal(deps Deps, opts newOptions, bucket, reason, refMsg, scope, lineage, task string) int {
	if opts.noQueue {
		_, _ = fmt.Fprintf(deps.Stderr, "%s (queue bypassed via --no-queue)\n", refMsg)
		return 3
	}
	stateDir := config.StateDir(deps.Getenv)
	store := startqueue.NewStore(stateDir)
	entry, err := store.Enqueue(startqueue.Entry{
		Buckets: []string{bucket},
		Reason:  reason,
		Lane:    opts.lane,
		Scope:   scope,
		Lineage: lineage,
		Parent:  strings.TrimSpace(opts.parent),
		Task:    task,
	})
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "%s (enqueue failed: %v)\n", refMsg, err)
		return 3
	}
	_, _ = fmt.Fprintf(deps.Stderr, "%s (queued as %s in %s; pass --no-queue to bypass)\n", refMsg, entry.ID, bucket)
	return 3
}

func localTabsBucket(scope string) string {
	return startqueue.BucketLocalTabs(scope)
}

func childrenBucket(lineage string) string {
	return startqueue.BucketChildren(lineage)
}
