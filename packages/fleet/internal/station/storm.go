package station

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Default storm guard tuning: 4 respawns for one lineage inside a sliding
// 3600s window latches the lineage as storm-stopped (never auto-expires).
// DefaultStormMaxKeys bounds the number of tracked keys in memory/state so
// unbounded dynamic namespaces (e.g. ci:<branch>, run:<parent_lineage>)
// cannot leak memory.
const (
	DefaultStormWindow  = time.Hour
	DefaultStormLimit   = 4
	DefaultStormMaxKeys = 256

	// Standard key namespaces for StormKey. Bare lineage keys remain valid for
	// backwards compatibility with existing storm.json state files.
	StormNamespaceRespawn = "respawn"
	StormNamespaceCI      = "ci"
	StormNamespaceRun     = "run"
)

// StormKey formats a namespaced storm guard key as "<namespace>:<id>".
func StormKey(namespace, id string) string {
	return strings.TrimSpace(namespace) + ":" + strings.TrimSpace(id)
}

// StormGuardOptions configures a StormGuard. Zero Window/Limit/MaxKeys fall
// back to the defaults. An empty StatePath keeps the guard in memory only.
type StormGuardOptions struct {
	Window    time.Duration
	Limit     int
	MaxKeys   int
	StatePath string
	Now       func() time.Time
}

// stormRecord is the persisted per-lineage state.
type stormRecord struct {
	Events   []time.Time `json:"events"`
	Stopped  bool        `json:"stopped"`
	WaivedAt *time.Time  `json:"waived_at,omitempty"`
}

// StormGuard is a sliding-window respawn storm guard: DefaultStormLimit
// respawns for one lineage inside a sliding window of DefaultStormWindow
// latch the lineage as stopped until an explicit ClearStorm waiver. Stopped
// lineages never auto-expire.
type StormGuard struct {
	mu      sync.Mutex
	window  time.Duration
	limit   int
	maxKeys int
	now     func() time.Time
	path    string
	states  map[string]*stormRecord
	lastErr error
}

// NewStormGuard constructs a StormGuard, loading persisted state from
// StatePath when set.
func NewStormGuard(opts StormGuardOptions) *StormGuard {
	if opts.Window <= 0 {
		opts.Window = DefaultStormWindow
	}
	if opts.Limit <= 0 {
		opts.Limit = DefaultStormLimit
	}
	if opts.MaxKeys <= 0 {
		opts.MaxKeys = DefaultStormMaxKeys
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	g := &StormGuard{
		window:  opts.Window,
		limit:   opts.Limit,
		maxKeys: opts.MaxKeys,
		now:     now,
		path:    opts.StatePath,
		states:  map[string]*stormRecord{},
	}
	g.mu.Lock()
	_ = g.withFileLockLocked(syscall.LOCK_SH, false, func() error {
		return g.loadLocked()
	})
	g.mu.Unlock()
	return g
}

// Err returns the most recent storm state load or save error, if any.
func (g *StormGuard) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lastErr
}

// Allow reports whether a respawn may proceed for lineage. A storm-stopped
// lineage is refused until ClearStorm waives it. When backed by StatePath,
// Allow reloads from disk under a cross-process flock so external waivers
// (such as `fleet cycle --clear`) are immediately visible, and fails closed
// (returns false) if storm.json is corrupt or unreadable.
func (g *StormGuard) Allow(lineage string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.path != "" {
		if err := g.withFileLockLocked(syscall.LOCK_SH, false, g.loadLocked); err != nil {
			g.setErrLocked(err)
			return false
		}
	}
	rec := g.states[lineage]
	return rec == nil || !rec.Stopped
}

// Stopped reports whether lineage is currently storm-stopped.
func (g *StormGuard) Stopped(lineage string) bool {
	return !g.Allow(lineage)
}

// StoppedLineages returns the sorted lineage keys currently storm-stopped
// (ADR-0016 item 3: the fleet doctor storm row reads exactly these).
func (g *StormGuard) StoppedLineages() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.path != "" {
		if err := g.withFileLockLocked(syscall.LOCK_SH, false, g.loadLocked); err != nil {
			g.setErrLocked(err)
		}
	}
	return sortedStoppedLineages(g.states)
}

// LoadStoppedLineages reads path and returns the sorted lineage keys currently
// storm-stopped. A missing file returns an empty slice and nil error; read or
// JSON decode failures are returned so callers (such as fleet doctor) can
// report unknown instead of ok (0).
func LoadStoppedLineages(path string) ([]string, error) {
	var loaded map[string]*stormRecord
	err := withPathLock(path, syscall.LOCK_SH, false, func() error {
		var rerr error
		loaded, rerr = readStormState(path)
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return sortedStoppedLineages(loaded), nil
}

func sortedStoppedLineages(states map[string]*stormRecord) []string {
	out := make([]string, 0, len(states))
	for lin, rec := range states {
		if rec != nil && rec.Stopped {
			out = append(out, lin)
		}
	}
	sort.Strings(out)
	return out
}

// Record logs one respawn attempt for lineage at time at (zero means the
// guard's clock). Once DefaultStormLimit attempts fall inside the sliding
// window the lineage is latched as storm-stopped. When backed by StatePath,
// the read-modify-write runs under a cross-process exclusive flock and refuses
// to overwrite a corrupt state file.
func (g *StormGuard) Record(lineage string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if at.IsZero() {
		at = g.now()
	}
	update := func() error {
		if g.path != "" {
			if err := g.loadLocked(); err != nil {
				return err
			}
		}
		rec := g.states[lineage]
		if rec == nil {
			rec = &stormRecord{}
			g.states[lineage] = rec
		}
		rec.Events = append(rec.Events, at)
		g.prune(rec, at)
		if len(rec.Events) >= g.limit {
			rec.Stopped = true
		}
		g.evictLocked(lineage)
		if g.path != "" {
			return g.saveLocked()
		}
		return nil
	}
	var err error
	if g.path != "" {
		err = g.withFileLockLocked(syscall.LOCK_EX, true, update)
	} else {
		err = update()
	}
	if err != nil {
		g.setErrLocked(err)
	}
}

// ClearStorm grants a one-time waiver for lineage: the stop latch is released
// and the waiver timestamp is recorded, while up to limit-1 recent in-window
// events are retained so the very next respawn inside the window re-latches
// the lineage instead of granting a full fresh retry budget. When backed by
// StatePath, the read-modify-write runs under a cross-process exclusive flock
// and refuses to overwrite a corrupt state file.
func (g *StormGuard) ClearStorm(lineage string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	update := func() error {
		if g.path != "" {
			if err := g.loadLocked(); err != nil {
				return err
			}
		}
		rec := g.states[lineage]
		if rec == nil {
			rec = &stormRecord{}
			g.states[lineage] = rec
		}
		g.prune(rec, now)
		if keep := g.limit - 1; len(rec.Events) > keep {
			if keep <= 0 {
				rec.Events = nil
			} else {
				rec.Events = append([]time.Time(nil), rec.Events[len(rec.Events)-keep:]...)
			}
		}
		rec.Stopped = false
		rec.WaivedAt = &now
		if g.path != "" {
			return g.saveLocked()
		}
		return nil
	}
	var err error
	if g.path != "" {
		err = g.withFileLockLocked(syscall.LOCK_EX, true, update)
	} else {
		err = update()
	}
	if err != nil {
		g.setErrLocked(err)
	}
}

// prune drops events older than the sliding window (the stop latch itself is
// never auto-expired by time).
func (g *StormGuard) prune(rec *stormRecord, now time.Time) {
	kept := rec.Events[:0]
	for _, ts := range rec.Events {
		if now.Sub(ts) < g.window {
			kept = append(kept, ts)
		}
	}
	rec.Events = kept
}

// evictLocked bounds g.states to g.maxKeys entries so dynamic namespaced keys
// (e.g. ci:<branch>, run:<parent_lineage>) cannot grow memory unbounded.
// Non-stopped keys are evicted before stopped keys; within each tier the key
// with the oldest last-activity timestamp (lexicographic key tiebreak) is
// dropped. protectKey is never evicted by the call that just recorded it.
func (g *StormGuard) evictLocked(protectKey string) {
	if g.maxKeys <= 0 {
		return
	}
	for len(g.states) > g.maxKeys {
		var (
			victimKey     string
			victimStopped bool
			victimTime    time.Time
			haveVictim    bool
		)
		for k, rec := range g.states {
			if k == protectKey {
				continue
			}
			stopped := rec != nil && rec.Stopped
			at := stormLastActivity(rec)
			if !haveVictim ||
				(victimStopped && !stopped) ||
				(victimStopped == stopped && (at.Before(victimTime) || (at.Equal(victimTime) && k < victimKey))) {
				victimKey = k
				victimStopped = stopped
				victimTime = at
				haveVictim = true
			}
		}
		if !haveVictim {
			break
		}
		delete(g.states, victimKey)
	}
}

func stormLastActivity(rec *stormRecord) time.Time {
	if rec == nil {
		return time.Time{}
	}
	var latest time.Time
	for _, ts := range rec.Events {
		if ts.After(latest) {
			latest = ts
		}
	}
	if rec.WaivedAt != nil && rec.WaivedAt.After(latest) {
		latest = *rec.WaivedAt
	}
	return latest
}

func (g *StormGuard) setErrLocked(err error) {
	if err == nil {
		g.lastErr = nil
		return
	}
	if g.lastErr == nil || g.lastErr.Error() != err.Error() {
		_, _ = fmt.Fprintf(os.Stderr, "station: storm guard (%s): %v\n", g.path, err)
	}
	g.lastErr = err
}

func (g *StormGuard) withFileLockLocked(how int, createDir bool, fn func() error) error {
	if g.path == "" {
		return fn()
	}
	return withPathLock(g.path, how, createDir, fn)
}

func withPathLock(path string, how int, createDir bool, fn func() error) error {
	if path == "" {
		return fn()
	}
	if createDir {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("station: create storm state dir: %w", err)
		}
	}
	lockPath := path + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		if !createDir && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT)) {
			// Parent directory does not exist yet: nothing persisted to lock.
			return fn()
		}
		if !createDir && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EROFS)) {
			// Read-only directory: still attempt the atomic read so corrupt
			// or stopped state is reported rather than masked by lock error.
			return fn()
		}
		return fmt.Errorf("station: open storm lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("station: flock storm %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func (g *StormGuard) loadLocked() error {
	if g.path == "" {
		return nil
	}
	loaded, err := readStormState(g.path)
	if err != nil {
		g.setErrLocked(err)
		return err
	}
	if loaded == nil {
		g.states = map[string]*stormRecord{}
	} else {
		g.states = loaded
	}
	g.lastErr = nil
	return nil
}

type stormFileEnvelope struct {
	SchemaVersion *int                    `json:"schema_version"`
	States        map[string]*stormRecord `json:"states"`
}

func readStormState(path string) (map[string]*stormRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("station: read storm state: %w", err)
	}
	var env stormFileEnvelope
	if err := json.Unmarshal(data, &env); err == nil && env.SchemaVersion != nil {
		if *env.SchemaVersion != SchemaVersion {
			return nil, fmt.Errorf("station: storm state unsupported schema_version %d (want %d)", *env.SchemaVersion, SchemaVersion)
		}
		return env.States, nil
	}
	// A version-less or wrong-version envelope — a JSON object carrying a
	// top-level "states" key but no matching schema_version — must be rejected
	// explicitly (ADR-0027 §5) rather than silently falling through to the
	// legacy bare-map shape, where "states" would be misparsed as a lineage id.
	if env.States != nil {
		return nil, fmt.Errorf("station: storm state missing schema_version (want %d)", SchemaVersion)
	}
	var loaded map[string]*stormRecord
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil, fmt.Errorf("station: parse storm state: %w", err)
	}
	return loaded, nil
}

func (g *StormGuard) saveLocked() error {
	if g.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(g.path), 0o755); err != nil {
		return fmt.Errorf("station: create storm dir: %w", err)
	}
	ver := SchemaVersion
	payload, err := json.MarshalIndent(stormFileEnvelope{
		SchemaVersion: &ver,
		States:        g.states,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("station: marshal storm state: %w", err)
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(g.path), "storm.*.tmp")
	if err != nil {
		return fmt.Errorf("station: temp storm state: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: write storm state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: sync storm state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: close storm state: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: chmod storm state: %w", err)
	}
	if err := os.Rename(tmpPath, g.path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: rename storm state: %w", err)
	}
	return nil
}

// ReRingSchedule is the escalating re-ring delay schedule for unacked mail:
// 5m, 10m, 20m, 40m, then stop (0).
var ReRingSchedule = []time.Duration{
	5 * time.Minute,
	10 * time.Minute,
	20 * time.Minute,
	40 * time.Minute,
}

// ReRingDelay returns the delay before re-ring attempt number attempt
// (0-based): 5m, 10m, 20m, 40m, then 0 meaning stop re-ringing. Negative
// attempts are clamped to 0.
func ReRingDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(ReRingSchedule) {
		return 0
	}
	return ReRingSchedule[attempt]
}

// ShouldRingKind implements mechanical mail triage: note/ask/answer/system
// ring immediately; status/done are filed quietly unless the owning subtree
// is otherwise quiet (nothing else competing for attention) or a digest is
// due. Unknown kinds ring rather than being silently filed.
func ShouldRingKind(kind string, subtreeQuiet bool, digestDue bool) bool {
	switch normalizeKind(kind) {
	case "note", "ask", "answer", "system":
		return true
	case "status", "done":
		return subtreeQuiet || digestDue
	default:
		return true
	}
}

func normalizeKind(kind string) string {
	return strings.ToLower(strings.TrimSpace(kind))
}
