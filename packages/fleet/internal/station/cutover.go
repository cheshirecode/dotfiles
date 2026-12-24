package station

import (
	"errors"
	"fmt"
	"strings"

	"github.com/cheshirecode/fleet/internal/hc"
)

// WorkProbeResult classifies an ActiveWorkProbe outcome.
type WorkProbeResult string

const (
	// WorkRunning means a non-trivial child tool subprocess is alive under
	// the terminal PID; the tab must never be auto-cycled in this state.
	WorkRunning WorkProbeResult = "work_running"
	// NoWork means only trivial processes (resting shells, zombies) were found.
	NoWork WorkProbeResult = "no_work"
	// NoProcessView means the platform exposes no process view, so active
	// work cannot be verified.
	NoProcessView WorkProbeResult = "no_process_view"
)

// ErrNoProcessView is returned by probes on platforms without a usable
// process view (e.g. non-Linux systems).
var ErrNoProcessView = errors.New("station: no process view available on this platform")

// ActiveWorkProbe detects non-trivial child tool subprocesses under a
// terminal PID. Implementations must be safe for concurrent use.
type ActiveWorkProbe interface {
	Probe(pid int) (WorkProbeResult, error)
}

// TerminalSnapshot is the two-phase cutover state verified with
// VerifyCutoverUnchanged: turn identity, status, active work, and live bound
// children must all be unchanged while a replacement is spawned.
type TerminalSnapshot struct {
	Turn              string `json:"turn"`
	Status            string `json:"status"`
	ActiveWork        bool   `json:"active_work"`
	LiveBoundChildren bool   `json:"live_bound_children"`
}

// SnapshotTerminal builds a TerminalSnapshot from a terminal record.
// Turn is derived from the foreground process (name:pid) when present.
func SnapshotTerminal(t hc.Terminal, activeWork, liveBoundChildren bool) TerminalSnapshot {
	turn := ""
	if t.Foreground != nil {
		turn = fmt.Sprintf("%s:%d", t.Foreground.Name, t.Foreground.PID)
	}
	return TerminalSnapshot{
		Turn:              turn,
		Status:            peerStatus(t),
		ActiveWork:        activeWork,
		LiveBoundChildren: liveBoundChildren,
	}
}

// VerifyCutoverUnchanged is the two-phase cutover recheck helper: it verifies
// that turn, status, active work, and live bound children did not change
// between the pre-spawn and post-spawn snapshots. A non-nil error names every
// changed dimension so the caller can roll back the cutover.
func VerifyCutoverUnchanged(before, after TerminalSnapshot) error {
	var changed []string
	if before.Turn != after.Turn {
		changed = append(changed, "turn")
	}
	if before.Status != after.Status {
		changed = append(changed, "status")
	}
	if before.ActiveWork != after.ActiveWork {
		changed = append(changed, "active work")
	}
	if before.LiveBoundChildren != after.LiveBoundChildren {
		changed = append(changed, "live bound children")
	}
	if len(changed) > 0 {
		return fmt.Errorf("station: cutover aborted, state changed during replacement: %s", strings.Join(changed, ", "))
	}
	return nil
}
