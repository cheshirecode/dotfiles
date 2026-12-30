package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/merge"
)

// doctorMergeQueue reports the repo's optimistic batch merge queue status
// (ADR-0012) from the consumer's vantage: the current working directory, the
// same repoDir `fleet merge list` reads. It reuses the merge queue's loading
// API (merge.Inspect) strictly read-only -- doctor never takes the queue
// lock, never prunes, never mutates queue state -- so a diagnostic cannot
// fabricate the state it reports on.
//
// Four states, never conflating absent with ok:
//   - absent: no merge queue file for this repo (or the cwd is not a repo) --
//     never fails doctor by itself
//   - ok: queue file readable with 0 conflicted and 0 failed -- never fails
//   - broken: queue file unreadable or corrupt JSON -- fails doctor so a
//     silently-broken queue file surfaces
//   - attention: conflicted or failed items -- a non-fatal warning with a
//     detail line naming `fleet merge list` for inspection
func doctorMergeQueue(deps Deps, out io.Writer) (string, bool) {
	repoDir, err := deps.Getwd()
	if err != nil || strings.TrimSpace(repoDir) == "" {
		return "; merge-queue: absent", false
	}
	items, exists, err := merge.Inspect(config.StateDir(deps.Getenv), repoDir)
	if err != nil {
		if errors.Is(err, merge.ErrNoRepo) {
			return "; merge-queue: absent", false
		}
		_, _ = fmt.Fprintf(out, "merge-queue: broken (%s)\n", strings.TrimSpace(err.Error()))
		return "; merge-queue: broken", true
	}
	if !exists {
		return "; merge-queue: absent", false
	}
	conflicted, failed := 0, 0
	for _, it := range items {
		switch it.Status {
		case merge.StatusConflicted:
			conflicted++
		case merge.StatusFailed:
			failed++
		}
	}
	if conflicted > 0 || failed > 0 {
		_, _ = fmt.Fprintf(out, "merge-queue: %d conflicted, %d failed (inspect with fleet merge list)\n", conflicted, failed)
		return fmt.Sprintf("; merge-queue: attention (%d conflicted, %d failed)", conflicted, failed), false
	}
	return fmt.Sprintf("; merge-queue: ok (%d queued)", len(items)), false
}
