package station

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultLoopMaxStall is the default maximum silence between ticks before
	// a background loop is treated as hung/stalled (ADR-0018 §5).
	DefaultLoopMaxStall = 2 * time.Minute

	// DefaultLoopMaxRestarts is the default cap on consecutive restarts before
	// the supervisor suppresses further restarts to prevent a restart storm.
	DefaultLoopMaxRestarts = 5

	// DefaultLoopBaseBackoff is the initial restart backoff duration.
	DefaultLoopBaseBackoff = 5 * time.Second

	// DefaultLoopMaxBackoff caps exponential restart backoff.
	DefaultLoopMaxBackoff = 5 * time.Minute

	// DefaultLoopHealthyWindow is the continuous healthy uptime required to
	// reset a loop's restartCount and storm-cap state.
	DefaultLoopHealthyWindow = 10 * time.Minute
)

// RecoveryReason classifies why a background loop required recovery.
type RecoveryReason string

const (
	// ReasonStall indicates a loop exceeded its maxStall window without ticking.
	ReasonStall RecoveryReason = "stall"
	// ReasonPanic indicates a loop exited via a recovered panic.
	ReasonPanic RecoveryReason = "panic"
	// ReasonExit indicates a loop exited unexpectedly without panicking.
	ReasonExit RecoveryReason = "exit"
)

// RecoveryAction describes the supervisor decision for a loop.
type RecoveryAction string

const (
	// ActionNone means the loop is healthy and no recovery was triggered.
	ActionNone RecoveryAction = "none"
	// ActionRestarted means the restart callback was invoked.
	ActionRestarted RecoveryAction = "restarted"
	// ActionBackoff means recovery is needed but deferred by restart backoff.
	ActionBackoff RecoveryAction = "backoff"
	// ActionCapped means recovery is suppressed because maxRestarts was reached.
	ActionCapped RecoveryAction = "capped"
)

// RecoveryEvent is the structured record emitted when a restart is triggered,
// deferred by backoff, or capped to prevent a restart storm.
type RecoveryEvent struct {
	Loop         string         `json:"loop"`
	Reason       RecoveryReason `json:"reason"`
	Detail       string         `json:"detail,omitempty"`
	Action       RecoveryAction `json:"action"`
	RestartCount int            `json:"restart_count"`
	MaxRestarts  int            `json:"max_restarts"`
	Backoff      time.Duration  `json:"backoff,omitempty"`
	At           time.Time      `json:"at"`
	Err          error          `json:"-"`
}

// LoopSpec configures a named background loop tracked by LoopSupervisor.
// Non-positive durations or counts fall back to package defaults.
type LoopSpec struct {
	Name          string
	MaxStall      time.Duration
	MaxRestarts   int
	BaseBackoff   time.Duration
	MaxBackoff    time.Duration
	HealthyWindow time.Duration
	OnRestart     func(RecoveryEvent) error
}

// LoopSnapshot is an immutable view of a tracked loop's supervision state.
type LoopSnapshot struct {
	Name          string         `json:"name"`
	LastTick      time.Time      `json:"last_tick"`
	MaxStall      time.Duration  `json:"max_stall"`
	RestartCount  int            `json:"restart_count"`
	MaxRestarts   int            `json:"max_restarts"`
	Backoff       time.Duration  `json:"backoff"`
	NextRestartAt time.Time      `json:"next_restart_at,omitempty"`
	HealthySince  time.Time      `json:"healthy_since,omitempty"`
	LastReason    RecoveryReason `json:"last_reason,omitempty"`
	LastDetail    string         `json:"last_detail,omitempty"`
	Capped        bool           `json:"capped"`
}

type loopEntry struct {
	name          string
	lastTick      time.Time
	maxStall      time.Duration
	restartCount  int
	maxRestarts   int
	baseBackoff   time.Duration
	maxBackoff    time.Duration
	backoff       time.Duration
	healthyWindow time.Duration
	healthySince  time.Time
	nextRestartAt time.Time
	lastReason    RecoveryReason
	lastDetail    string
	capped        bool
	onRestart     func(RecoveryEvent) error
}

// LoopSupervisor is a pure, bounded tracker for ADR-0018 §5 background-loop
// recovery. It tracks per-loop heartbeat freshness, triggers bounded restart
// callbacks on stall or panic/exit with exponential backoff, caps consecutive
// restarts to prevent restart storms, and resets restart counts after a
// sustained healthy uptime window.
type LoopSupervisor struct {
	mu    sync.Mutex
	loops map[string]*loopEntry
}

// NewLoopSupervisor constructs an empty LoopSupervisor.
func NewLoopSupervisor() *LoopSupervisor {
	return &LoopSupervisor{
		loops: make(map[string]*loopEntry),
	}
}

// Register adds or replaces a named background loop specification.
// An empty name returns an error.
func (s *LoopSupervisor) Register(spec LoopSpec, now time.Time) error {
	if s == nil {
		return fmt.Errorf("station: loop supervisor is nil")
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return fmt.Errorf("station: loop name is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	maxStall := spec.MaxStall
	if maxStall <= 0 {
		maxStall = DefaultLoopMaxStall
	}
	maxRestarts := spec.MaxRestarts
	if maxRestarts <= 0 {
		maxRestarts = DefaultLoopMaxRestarts
	}
	baseBackoff := spec.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = DefaultLoopBaseBackoff
	}
	maxBackoff := spec.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = DefaultLoopMaxBackoff
	}
	if maxBackoff < baseBackoff {
		maxBackoff = baseBackoff
	}
	healthyWindow := spec.HealthyWindow
	if healthyWindow <= 0 {
		healthyWindow = DefaultLoopHealthyWindow
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loops == nil {
		s.loops = make(map[string]*loopEntry)
	}
	s.loops[name] = &loopEntry{
		name:          name,
		lastTick:      now,
		maxStall:      maxStall,
		maxRestarts:   maxRestarts,
		baseBackoff:   baseBackoff,
		maxBackoff:    maxBackoff,
		healthyWindow: healthyWindow,
		healthySince:  now,
		onRestart:     spec.OnRestart,
	}
	return nil
}

// RecordTick records a healthy heartbeat for name at now. If the loop has
// remained healthy for at least its HealthyWindow since the last start or
// restart, its restartCount, backoff, and storm-cap state are reset.
func (s *LoopSupervisor) RecordTick(name string, now time.Time) bool {
	if s == nil {
		return false
	}
	name = strings.TrimSpace(name)
	if now.IsZero() {
		now = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.loops[name]
	if !ok {
		return false
	}
	e.lastTick = now
	if e.healthySince.IsZero() || now.Before(e.healthySince) {
		e.healthySince = now
	}
	s.maybeResetHealthyLocked(e, now)
	return true
}

// RecordExit notifies the supervisor that name exited unexpectedly or panicked
// and triggers bounded recovery according to its maxRestarts and backoff.
func (s *LoopSupervisor) RecordExit(name string, reason RecoveryReason, detail string, now time.Time) RecoveryEvent {
	if s == nil {
		return RecoveryEvent{Loop: strings.TrimSpace(name), Reason: reason, Detail: detail, Action: ActionNone}
	}
	name = strings.TrimSpace(name)
	if now.IsZero() {
		now = time.Now()
	}
	if reason == "" {
		reason = ReasonExit
	}
	event, cb := s.decideRecovery(name, reason, strings.TrimSpace(detail), now)
	if cb != nil {
		event.Err = cb(event)
		if event.Err == nil {
			s.mu.Lock()
			if e, ok := s.loops[name]; ok {
				e.lastTick = now
				e.healthySince = now
			}
			s.mu.Unlock()
		}
	}
	return event
}

// RunWithRecover executes fn for the named loop and converts any panic into a
// bounded RecordExit(name, ReasonPanic, ...) recovery event. Returns the
// recovery event and true if a panic was recovered.
func (s *LoopSupervisor) RunWithRecover(name string, now time.Time, fn func()) (ev RecoveryEvent, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			ev = s.RecordExit(name, ReasonPanic, fmt.Sprint(r), now)
		}
	}()
	fn()
	return RecoveryEvent{}, false
}

// Check inspects every registered loop at now. Loops still within maxStall
// remain healthy (and reset restartCount once HealthyWindow elapses). Loops
// past maxStall trigger bounded restart recovery subject to backoff and
// maxRestarts. Restart callbacks are invoked outside the internal lock.
func (s *LoopSupervisor) Check(now time.Time) []RecoveryEvent {
	if s == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}

	type pendingCall struct {
		name  string
		event RecoveryEvent
		cb    func(RecoveryEvent) error
	}

	s.mu.Lock()
	var calls []pendingCall
	var passive []RecoveryEvent
	names := make([]string, 0, len(s.loops))
	for name := range s.loops {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		e := s.loops[name]
		elapsed := now.Sub(e.lastTick)
		if elapsed <= e.maxStall {
			s.maybeResetHealthyLocked(e, now)
			continue
		}
		detail := fmt.Sprintf("stalled %s > %s", elapsed.Truncate(time.Second), e.maxStall)
		ev, cb := s.decideRecoveryLocked(e, ReasonStall, detail, now)
		if cb != nil {
			calls = append(calls, pendingCall{name: name, event: ev, cb: cb})
		} else {
			passive = append(passive, ev)
		}
	}
	s.mu.Unlock()

	events := make([]RecoveryEvent, 0, len(calls)+len(passive))
	events = append(events, passive...)
	for _, call := range calls {
		call.event.Err = call.cb(call.event)
		if call.event.Err == nil {
			s.mu.Lock()
			if e, ok := s.loops[call.name]; ok {
				e.lastTick = now
				e.healthySince = now
			}
			s.mu.Unlock()
		}
		events = append(events, call.event)
	}
	return events
}

// Snapshot returns a copy of the tracked state for name.
func (s *LoopSupervisor) Snapshot(name string) (LoopSnapshot, bool) {
	if s == nil {
		return LoopSnapshot{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.loops[strings.TrimSpace(name)]
	if !ok {
		return LoopSnapshot{}, false
	}
	return snapshotFromEntry(e), true
}

// Snapshots returns copies of all tracked loop states sorted by loop name.
func (s *LoopSupervisor) Snapshots() []LoopSnapshot {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.loops))
	for name := range s.loops {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]LoopSnapshot, 0, len(names))
	for _, name := range names {
		out = append(out, snapshotFromEntry(s.loops[name]))
	}
	return out
}

func (s *LoopSupervisor) decideRecovery(name string, reason RecoveryReason, detail string, now time.Time) (RecoveryEvent, func(RecoveryEvent) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.loops[name]
	if !ok {
		return RecoveryEvent{
			Loop:   name,
			Reason: reason,
			Detail: detail,
			Action: ActionNone,
			At:     now,
		}, nil
	}
	return s.decideRecoveryLocked(e, reason, detail, now)
}

func (s *LoopSupervisor) decideRecoveryLocked(e *loopEntry, reason RecoveryReason, detail string, now time.Time) (RecoveryEvent, func(RecoveryEvent) error) {
	e.lastReason = reason
	e.lastDetail = detail

	if e.restartCount >= e.maxRestarts {
		e.capped = true
		return RecoveryEvent{
			Loop:         e.name,
			Reason:       reason,
			Detail:       detail,
			Action:       ActionCapped,
			RestartCount: e.restartCount,
			MaxRestarts:  e.maxRestarts,
			Backoff:      e.backoff,
			At:           now,
		}, nil
	}

	if !e.nextRestartAt.IsZero() && now.Before(e.nextRestartAt) {
		return RecoveryEvent{
			Loop:         e.name,
			Reason:       reason,
			Detail:       detail,
			Action:       ActionBackoff,
			RestartCount: e.restartCount,
			MaxRestarts:  e.maxRestarts,
			Backoff:      e.backoff,
			At:           now,
		}, nil
	}

	e.restartCount++
	delay := computeLoopBackoff(e.baseBackoff, e.maxBackoff, e.restartCount)
	e.backoff = delay
	e.nextRestartAt = now.Add(delay)
	e.capped = false

	ev := RecoveryEvent{
		Loop:         e.name,
		Reason:       reason,
		Detail:       detail,
		Action:       ActionRestarted,
		RestartCount: e.restartCount,
		MaxRestarts:  e.maxRestarts,
		Backoff:      delay,
		At:           now,
	}
	return ev, e.onRestart
}

func (s *LoopSupervisor) maybeResetHealthyLocked(e *loopEntry, now time.Time) {
	if e.restartCount == 0 && !e.capped && e.backoff == 0 && e.nextRestartAt.IsZero() {
		return
	}
	if e.healthySince.IsZero() || now.Sub(e.healthySince) < e.healthyWindow {
		return
	}
	e.restartCount = 0
	e.backoff = 0
	e.nextRestartAt = time.Time{}
	e.capped = false
	e.lastReason = ""
	e.lastDetail = ""
}

func computeLoopBackoff(base, max time.Duration, attempt int) time.Duration {
	if attempt <= 1 {
		return base
	}
	delay := base
	for i := 1; i < attempt; i++ {
		if delay >= max/2 {
			return max
		}
		delay *= 2
	}
	if delay > max {
		return max
	}
	return delay
}

func snapshotFromEntry(e *loopEntry) LoopSnapshot {
	return LoopSnapshot{
		Name:          e.name,
		LastTick:      e.lastTick,
		MaxStall:      e.maxStall,
		RestartCount:  e.restartCount,
		MaxRestarts:   e.maxRestarts,
		Backoff:       e.backoff,
		NextRestartAt: e.nextRestartAt,
		HealthySince:  e.healthySince,
		LastReason:    e.lastReason,
		LastDetail:    e.lastDetail,
		Capped:        e.capped,
	}
}
