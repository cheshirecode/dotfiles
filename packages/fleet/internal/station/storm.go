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
	"time"
)

// Default storm guard tuning: 4 respawns for one lineage inside a sliding
// 3600s window latches the lineage as storm-stopped (never auto-expires).
const (
	DefaultStormWindow = time.Hour
	DefaultStormLimit  = 4
)

// StormGuardOptions configures a StormGuard. Zero Window/Limit fall back to
// the defaults. An empty StatePath keeps the guard in memory only.
type StormGuardOptions struct {
	Window    time.Duration
	Limit     int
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
	mu     sync.Mutex
	window time.Duration
	limit  int
	now    func() time.Time
	path   string
	states map[string]*stormRecord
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
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	g := &StormGuard{
		window: opts.Window,
		limit:  opts.Limit,
		now:    now,
		path:   opts.StatePath,
		states: map[string]*stormRecord{},
	}
	g.load()
	return g
}

// Allow reports whether a respawn may proceed for lineage. A storm-stopped
// lineage is refused until ClearStorm waives it.
func (g *StormGuard) Allow(lineage string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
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
	return sortedStoppedLineages(g.states)
}

// LoadStoppedLineages reads path and returns the sorted lineage keys currently
// storm-stopped. A missing file returns an empty slice and nil error; read or
// JSON decode failures are returned so callers (such as fleet doctor) can
// report unknown instead of ok (0).
func LoadStoppedLineages(path string) ([]string, error) {
	loaded, err := readStormState(path)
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
// window the lineage is latched as storm-stopped.
func (g *StormGuard) Record(lineage string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if at.IsZero() {
		at = g.now()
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
	g.save()
}

// ClearStorm resets lineage with an explicit waiver: events are dropped, the
// stop latch is released, and the waiver timestamp is recorded.
func (g *StormGuard) ClearStorm(lineage string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	rec := g.states[lineage]
	if rec == nil {
		rec = &stormRecord{}
		g.states[lineage] = rec
	}
	rec.Events = nil
	rec.Stopped = false
	rec.WaivedAt = &now
	g.save()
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

func (g *StormGuard) load() {
	if g.path == "" {
		return
	}
	loaded, err := readStormState(g.path)
	if err == nil && loaded != nil {
		g.states = loaded
	}
}

func readStormState(path string) (map[string]*stormRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("station: read storm state: %w", err)
	}
	var loaded map[string]*stormRecord
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil, fmt.Errorf("station: parse storm state: %w", err)
	}
	return loaded, nil
}

func (g *StormGuard) save() {
	if g.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(g.path), 0o755); err != nil {
		return
	}
	payload, err := json.MarshalIndent(g.states, "", "  ")
	if err != nil {
		return
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(g.path), "storm.*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	_ = os.Chmod(tmpPath, 0o600)
	if err := os.Rename(tmpPath, g.path); err != nil {
		_ = os.Remove(tmpPath)
	}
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
