package station

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultIdleCoordinatorNudgeAfter is the default continuous idle/done
	// duration before an idle coordinator with zero live children and pending
	// work receives a nudge.
	DefaultIdleCoordinatorNudgeAfter = 2 * time.Minute

	// DefaultIdleCoordinatorMaxNudges caps consecutive nudges emitted for an
	// idle coordinator without working, spawning a child, or draining work.
	DefaultIdleCoordinatorMaxNudges = 3

	// IdleCoordinatorNudgeEnv is the opt-in environment variable that enables
	// idle-coordinator auto-nudging when set to "1".
	IdleCoordinatorNudgeEnv = "IDLE_COORDINATOR_NUDGE"
)

// IdleCoordinatorNudgeEnabledFromEnv reports whether idle-coordinator
// auto-nudging is explicitly opted in via IDLE_COORDINATOR_NUDGE=1.
func IdleCoordinatorNudgeEnabledFromEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return strings.TrimSpace(getenv(IdleCoordinatorNudgeEnv)) == "1"
}

// IdleCoordinatorPendingWorkFunc reports whether pending work exists (e.g.
// ready board cards, queued merges, or queued starts) and returns a concise
// human-readable reason.
type IdleCoordinatorPendingWorkFunc func() (hasWork bool, reason string)

// IdleCoordinatorConfig configures IdleCoordinatorNudger.
// Auto-nudging is opt-in: Enabled defaults to false and must be set true
// (e.g. via IdleCoordinatorNudgeEnabledFromEnv) to emit nudges.
// Non-positive IdleAfter falls back to DefaultIdleCoordinatorNudgeAfter.
// Non-positive MaxNudges falls back to DefaultIdleCoordinatorMaxNudges.
// Non-positive Debounce falls back to the resolved IdleAfter duration.
type IdleCoordinatorConfig struct {
	Enabled        bool
	IdleAfter      time.Duration
	MaxNudges      int
	Debounce       time.Duration
	HasPendingWork IdleCoordinatorPendingWorkFunc
}

// IdleCoordinatorObservation is one tick's snapshot of a coordinator peer.
type IdleCoordinatorObservation struct {
	Addr         string
	Name         string
	Lineage      string
	Lane         string
	Scope        string
	Space        string
	Cwd          string
	State        string
	Status       string
	LiveChildren int
	// Suppress marks a dedicated task override or pause flag for this
	// coordinator. When true, nudges are suppressed and the idle timer resets.
	Suppress bool
	// BusyUntil reflects an active busy hold lease (e.g. RespawnState.BusyUntil).
	// While now.Before(*BusyUntil), nudges are suppressed and the idle timer resets.
	BusyUntil *time.Time
}

// IdleCoordinatorNudge describes one bounded, debounced nudge emitted for an
// idle coordinator with zero live children and pending work.
type IdleCoordinatorNudge struct {
	Addr      string
	Name      string
	Lineage   string
	Lane      string
	Status    string
	Since     time.Time
	Elapsed   time.Duration
	Attempt   int
	MaxNudges int
	Reason    string
}

// Body formats the advisory nudge message for coordinator system mail.
func (n IdleCoordinatorNudge) Body() string {
	label := n.Addr
	if n.Name != "" {
		label = fmt.Sprintf("%s (%s)", n.Name, n.Addr)
	}
	reason := strings.TrimSpace(n.Reason)
	if reason == "" {
		reason = "pending work"
	}
	return fmt.Sprintf(
		"coordinator %s idle for %s with no live children and pending work (%s) [nudge %d/%d]",
		label, n.Elapsed.Truncate(time.Second), reason, n.Attempt, n.MaxNudges,
	)
}

type idleCoordinatorEntry struct {
	idleSince   time.Time
	lastNudgeAt time.Time
	nudgeCount  int
}

// IdleCoordinatorNudger is a pure, deterministic tracker that emits bounded,
// debounced nudges to live coordinators (fleet-orchestrator or
// fleet-coordinator) that stay idle/done with zero live children while
// caller-reported pending work exists. It performs no I/O and is not
// internally synchronized; callers sharing it across goroutines must hold
// their own lock.
type IdleCoordinatorNudger struct {
	enabled        bool
	idleAfter      time.Duration
	maxNudges      int
	debounce       time.Duration
	hasPendingWork IdleCoordinatorPendingWorkFunc
	entries        map[string]idleCoordinatorEntry
}

// NewIdleCoordinatorNudger constructs an IdleCoordinatorNudger with default
// bounds for any non-positive threshold or cap in cfg.
func NewIdleCoordinatorNudger(cfg IdleCoordinatorConfig) *IdleCoordinatorNudger {
	idleAfter := cfg.IdleAfter
	if idleAfter <= 0 {
		idleAfter = DefaultIdleCoordinatorNudgeAfter
	}
	maxNudges := cfg.MaxNudges
	if maxNudges <= 0 {
		maxNudges = DefaultIdleCoordinatorMaxNudges
	}
	debounce := cfg.Debounce
	if debounce <= 0 {
		debounce = idleAfter
	}
	return &IdleCoordinatorNudger{
		enabled:        cfg.Enabled,
		idleAfter:      idleAfter,
		maxNudges:      maxNudges,
		debounce:       debounce,
		hasPendingWork: cfg.HasPendingWork,
		entries:        map[string]idleCoordinatorEntry{},
	}
}

func isCoordinatorLane(lane string) bool {
	switch strings.ToLower(strings.TrimSpace(lane)) {
	case "fleet-orchestrator", "fleet-coordinator":
		return true
	default:
		return false
	}
}

func normalizeScopeToken(s string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(s), "/"))
}

func isDotfilesScopeToken(s string) bool {
	s = normalizeScopeToken(s)
	if s == "" {
		return false
	}
	return s == "dotfiles" || strings.HasPrefix(s, "dotfiles/") ||
		s == "fleet" || strings.HasPrefix(s, "fleet/")
}

func isDotfilesSpace(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "dotfiles", "sp_dotfiles", "fleet", "sp_fleet":
		return true
	default:
		return false
	}
}

func isDotfilesCwd(cwd string) bool {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return false
	}
	slash := filepath.ToSlash(filepath.Clean(cwd))
	for _, seg := range strings.Split(strings.ToLower(slash), "/") {
		if seg == "dotfiles" || seg == "herdr-fleet" {
			return true
		}
	}
	return false
}

// isDotfilesScopedCoordinator reports whether a coordinator observation is
// scoped to global fleet/dotfiles pending work (board, merge-queue, startqueue).
// Explicit Scope takes precedence, then Space, then Cwd. Observations with all
// three empty remain eligible so legacy/unscoped fixtures preserve behavior.
func isDotfilesScopedCoordinator(o IdleCoordinatorObservation) bool {
	if scope := strings.TrimSpace(o.Scope); scope != "" {
		return isDotfilesScopeToken(scope)
	}
	if space := strings.TrimSpace(o.Space); space != "" {
		return isDotfilesSpace(space)
	}
	if cwd := strings.TrimSpace(o.Cwd); cwd != "" {
		return isDotfilesCwd(cwd)
	}
	return true
}

// Observe advances the tracker for one tick and returns at most one nudge per
// eligible live coordinator. A nudge is emitted only when ALL hold:
//   - Enabled is true (opt-in; default disabled),
//   - the peer is a live coordinator (fleet-orchestrator | fleet-coordinator),
//   - no override/pause flag (Suppress) or active busy hold (BusyUntil) is set,
//   - its status is idle or done continuously for at least IdleAfter,
//   - it has zero live children,
//   - HasPendingWork reports pending work,
//   - consecutive nudges without progress have not reached MaxNudges, and
//   - at least Debounce has elapsed since the previous nudge in this episode.
//
// Any working/non-idle status, override/busy hold, live child, drained work,
// or peer exit resets the coordinator's idle timer and consecutive nudge
// counter immediately.
func (n *IdleCoordinatorNudger) Observe(obs []IdleCoordinatorObservation, now time.Time) []IdleCoordinatorNudge {
	if n == nil {
		return nil
	}
	if n.entries == nil {
		n.entries = map[string]idleCoordinatorEntry{}
	}

	// Opt-in only: default-off emits zero nudges and clears tracked state.
	if !n.enabled {
		clear(n.entries)
		return nil
	}

	// Fail closed when no pending-work checker is configured.
	if n.hasPendingWork == nil {
		clear(n.entries)
		return nil
	}

	hasCandidate := false
	for _, o := range obs {
		if strings.TrimSpace(o.Addr) == "" {
			continue
		}
		termState := strings.ToLower(strings.TrimSpace(o.State))
		if termState != "" && termState != "live" {
			continue
		}
		if isCoordinatorLane(o.Lane) && isDotfilesScopedCoordinator(o) {
			hasCandidate = true
			break
		}
	}
	if !hasCandidate {
		clear(n.entries)
		return nil
	}

	hasWork, reason := n.hasPendingWork()
	if !hasWork {
		clear(n.entries)
		return nil
	}
	reason = strings.TrimSpace(reason)

	seen := make(map[string]bool, len(obs))
	var nudges []IdleCoordinatorNudge
	for _, o := range obs {
		addr := strings.TrimSpace(o.Addr)
		if addr == "" {
			continue
		}
		termState := strings.ToLower(strings.TrimSpace(o.State))
		if termState != "" && termState != "live" {
			continue
		}
		if !isCoordinatorLane(o.Lane) || !isDotfilesScopedCoordinator(o) {
			continue
		}
		seen[addr] = true

		if !isIdleStatus(o.Status) || o.LiveChildren > 0 || o.Suppress || (o.BusyUntil != nil && now.Before(*o.BusyUntil)) {
			delete(n.entries, addr)
			continue
		}

		entry, ok := n.entries[addr]
		if !ok {
			n.entries[addr] = idleCoordinatorEntry{idleSince: now}
			continue
		}
		if entry.nudgeCount >= n.maxNudges {
			continue
		}
		if entry.nudgeCount == 0 {
			if now.Sub(entry.idleSince) < n.idleAfter {
				continue
			}
		} else if now.Sub(entry.lastNudgeAt) < n.debounce {
			continue
		}

		entry.nudgeCount++
		entry.lastNudgeAt = now
		n.entries[addr] = entry
		nudges = append(nudges, IdleCoordinatorNudge{
			Addr:      addr,
			Name:      strings.TrimSpace(o.Name),
			Lineage:   strings.TrimSpace(o.Lineage),
			Lane:      strings.TrimSpace(o.Lane),
			Status:    strings.ToLower(strings.TrimSpace(o.Status)),
			Since:     entry.idleSince,
			Elapsed:   now.Sub(entry.idleSince),
			Attempt:   entry.nudgeCount,
			MaxNudges: n.maxNudges,
			Reason:    reason,
		})
	}
	for addr := range n.entries {
		if !seen[addr] {
			delete(n.entries, addr)
		}
	}
	return nudges
}
