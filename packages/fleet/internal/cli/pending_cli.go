package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/pending"
)

const usagePending = `usage: fleet pending [--json]

Read-only summary of pending work across the board, start queue, and merge queue.`

func cmdPending(args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usagePending)
	}
	jsonOut := false
	for _, arg := range args {
		switch arg {
		case "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: pending: unknown option %s\n", arg)
			return 2
		}
	}

	sum := pending.Scan(config.StateDir(deps.Getenv))
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		if err := enc.Encode(sum); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: pending: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	reason := sum.Reason
	if reason == "" {
		reason = "none"
	}
	_, _ = fmt.Fprintf(deps.Stdout, "board_ready: %d\nqueued_starts: %d\nqueued_merges: %d\ntotal: %d\nreason: %s\n",
		sum.BoardReady, sum.QueuedStarts, sum.QueuedMerges, sum.Total, reason)
	if len(sum.Errors) > 0 {
		_, _ = fmt.Fprintln(deps.Stdout, "errors:")
		for _, e := range sum.Errors {
			_, _ = fmt.Fprintf(deps.Stdout, "  - %s\n", e)
		}
	}
	return 0
}

// doctorPending surfaces pending.Scan errors in `fleet doctor` with an explicit
// ok/broken distinction so unreadable or corrupt board/queue stores never fail
// silently.
func doctorPending(stateDir string, out io.Writer) (string, bool) {
	sum := pending.Scan(stateDir)
	if len(sum.Errors) > 0 {
		_, _ = fmt.Fprintf(out, "pending: broken (%s)\n", strings.Join(sum.Errors, "; "))
		return fmt.Sprintf("; pending: broken (%d error(s))", len(sum.Errors)), true
	}
	return fmt.Sprintf("; pending: ok (%d)", sum.Total), false
}
