// Package board implements the internal fleet kanban board (ADR-0026) backed
// by an append-only NDJSON event log (board.jsonl) and a flock-protected
// atomic materialized snapshot (board.json). Pure Go stdlib only, zero CGo.
package board

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// SchemaVersion is the current wire and on-disk schema version for both
	// board.jsonl events and the board.json materialized snapshot.
	SchemaVersion = 1

	// LogFilename is the append-only NDJSON event log name inside stateDir.
	LogFilename = "board.jsonl"

	// SnapshotFilename is the atomic materialized snapshot name inside stateDir.
	SnapshotFilename = "board.json"

	// DefaultKeepDone is the default retention window for done card events
	// aligned with ADR-0019 (30 days / 720h).
	DefaultKeepDone = 30 * 24 * time.Hour
)

// Swimlane constants defined by ADR-0026.
const (
	SwimlaneStationCore   = "station-core"
	SwimlaneUpdatesDX     = "updates-dx"
	SwimlaneGuardsHygiene = "guards-hygiene"
	SwimlaneRoutingCost   = "routing-cost"
	SwimlaneBoardPlanning = "board-planning"
	SwimlaneDashboard     = "dashboard"
)

// Column constants defined by ADR-0026.
const (
	ColumnBacklog    = "backlog"
	ColumnReady      = "ready"
	ColumnInProgress = "in_progress"
	ColumnReview     = "review"
	ColumnBlocked    = "blocked"
	ColumnDone       = "done"
)

// Priority constants defined by ADR-0026.
const (
	PriorityP0 = "P0"
	PriorityP1 = "P1"
	PriorityP2 = "P2"
)

const (
	opAdd    = "add"
	opMove   = "move"
	opUpdate = "update"
)

// Swimlanes lists all valid board swimlanes in canonical order.
var Swimlanes = []string{
	SwimlaneStationCore,
	SwimlaneUpdatesDX,
	SwimlaneGuardsHygiene,
	SwimlaneRoutingCost,
	SwimlaneBoardPlanning,
	SwimlaneDashboard,
}

// Columns lists all valid board columns in workflow order.
var Columns = []string{
	ColumnBacklog,
	ColumnReady,
	ColumnInProgress,
	ColumnReview,
	ColumnBlocked,
	ColumnDone,
}

// Priorities lists all valid card priorities from highest to lowest.
var Priorities = []string{
	PriorityP0,
	PriorityP1,
	PriorityP2,
}

var (
	validSwimlanes = map[string]struct{}{
		SwimlaneStationCore:   {},
		SwimlaneUpdatesDX:     {},
		SwimlaneGuardsHygiene: {},
		SwimlaneRoutingCost:   {},
		SwimlaneBoardPlanning: {},
		SwimlaneDashboard:     {},
	}
	validColumns = map[string]struct{}{
		ColumnBacklog:    {},
		ColumnReady:      {},
		ColumnInProgress: {},
		ColumnReview:     {},
		ColumnBlocked:    {},
		ColumnDone:       {},
	}
	priorityRank = map[string]int{
		PriorityP0: 0,
		PriorityP1: 1,
		PriorityP2: 2,
	}
)

// ValidationError is returned when a board input fails schema validation.
type ValidationError struct {
	Field   string
	Value   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("board: invalid %s %q: %s", e.Field, e.Value, e.Message)
	}
	return fmt.Sprintf("board: invalid %s %q", e.Field, e.Value)
}

var (
	// ErrNotFound is returned when a referenced card ID does not exist.
	ErrNotFound = errors.New("board: card not found")
	// ErrDuplicate is returned when Add receives an explicit ID that already exists.
	ErrDuplicate = errors.New("board: card already exists")
)

// Card is a single kanban execution card.
type Card struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Swimlane     string    `json:"swimlane"`
	Column       string    `json:"column"`
	Priority     string    `json:"priority"`
	Impact       int       `json:"impact"`
	OwnerLineage string    `json:"owner_lineage,omitempty"`
	ADRRef       string    `json:"adr_ref,omitempty"`
	WorklogSlug  string    `json:"worklog_slug,omitempty"`
	DependsOn    []string  `json:"depends_on,omitempty"`
	Blockers     []string  `json:"blockers,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Patch holds optional fields for Update; nil fields are left untouched.
type Patch struct {
	Title        *string   `json:"title,omitempty"`
	Swimlane     *string   `json:"swimlane,omitempty"`
	Column       *string   `json:"column,omitempty"`
	Priority     *string   `json:"priority,omitempty"`
	Impact       *int      `json:"impact,omitempty"`
	OwnerLineage *string   `json:"owner_lineage,omitempty"`
	ADRRef       *string   `json:"adr_ref,omitempty"`
	WorklogSlug  *string   `json:"worklog_slug,omitempty"`
	DependsOn    *[]string `json:"depends_on,omitempty"`
	Blockers     *[]string `json:"blockers,omitempty"`
	ActorLineage string    `json:"actor_lineage,omitempty"`
}

// Filter restricts cards returned by List. Empty fields match any value.
type Filter struct {
	Swimlane     string
	Column       string
	Priority     string
	OwnerLineage string
}

// Event is one append-only NDJSON record in board.jsonl (ADR-0026 section 2).
type Event struct {
	EventID       string          `json:"event_id"`
	TS            time.Time       `json:"ts"`
	Op            string          `json:"op"`
	CardID        string          `json:"card_id"`
	ActorLineage  string          `json:"actor_lineage,omitempty"`
	Payload       json.RawMessage `json:"payload"`
	SchemaVersion int             `json:"schema_version"`
}

type movePayload struct {
	Column string `json:"column"`
}

// Snapshot is the materialized board state persisted atomically to board.json.
type Snapshot struct {
	SchemaVersion int             `json:"schema_version"`
	UpdatedAt     time.Time       `json:"updated_at"`
	NextSeq       int             `json:"next_seq"`
	Cards         map[string]Card `json:"cards"`
}

// Board manages the persistent kanban board under a state directory.
type Board struct {
	mu       sync.Mutex
	stateDir string
	logPath  string
	snapPath string
	now      func() time.Time
}

// ReadState reports the four-state outcome of a zero-mutation snapshot read.
type ReadState string

const (
	ReadStateOK      ReadState = "ok"
	ReadStateAbsent  ReadState = "absent"
	ReadStateBroken  ReadState = "broken"
	ReadStateUnknown ReadState = "unknown"
)

// ReadSnapshotOnly reads board.json under stateDir without creating
// directories, acquiring lockfiles, replaying board.jsonl, or writing to disk.
// It is safe for read-only observers such as `fleet serve` (ADR-0026 §4).
func ReadSnapshotOnly(stateDir string) (*Snapshot, ReadState, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, ReadStateUnknown, &ValidationError{
			Field:   "state_dir",
			Value:   stateDir,
			Message: "must not be empty",
		}
	}
	path := filepath.Join(stateDir, SnapshotFilename)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ReadStateAbsent, nil
		}
		return nil, ReadStateBroken, err
	}
	if !info.Mode().IsRegular() {
		return nil, ReadStateUnknown, fmt.Errorf("board: snapshot %s is not a regular file", path)
	}
	snap, err := readSnapshot(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ReadStateAbsent, nil
		}
		return nil, ReadStateBroken, err
	}
	return snap, ReadStateOK, nil
}

// Open opens or initializes a Board backed by stateDir. If board.json is
// missing, truncated, corrupt, or has an unexpected schema_version, it is
// rebuilt deterministically from board.jsonl under an exclusive flock.
func Open(stateDir string) (*Board, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, &ValidationError{
			Field:   "state_dir",
			Value:   stateDir,
			Message: "must not be empty",
		}
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, fmt.Errorf("board: create state dir: %w", err)
	}
	b := &Board{
		stateDir: stateDir,
		logPath:  filepath.Join(stateDir, LogFilename),
		snapPath: filepath.Join(stateDir, SnapshotFilename),
		now:      time.Now,
	}
	if _, err := b.loadOrRebuild(); err != nil {
		return nil, err
	}
	return b, nil
}

// Add validates card, appends an add event to board.jsonl, and atomically
// updates board.json. Empty Column defaults to backlog; empty Priority
// defaults to P2; empty ID is auto-assigned sequentially (e.g. b-0001).
func (b *Board) Add(card Card) (Card, error) {
	card.ID = strings.TrimSpace(card.ID)
	card.Title = strings.TrimSpace(card.Title)
	card.Swimlane = strings.TrimSpace(card.Swimlane)
	card.Column = strings.TrimSpace(card.Column)
	card.Priority = strings.TrimSpace(card.Priority)
	card.OwnerLineage = strings.TrimSpace(card.OwnerLineage)
	card.ADRRef = strings.TrimSpace(card.ADRRef)
	card.WorklogSlug = strings.TrimSpace(card.WorklogSlug)
	card.Blockers = cloneStrings(card.Blockers)
	card.DependsOn = cloneStrings(card.DependsOn)

	if card.Column == "" {
		card.Column = ColumnBacklog
	}
	if card.Priority == "" {
		card.Priority = PriorityP2
	}
	if err := validateCard(card); err != nil {
		return Card{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	var created Card
	err := b.withLock(syscall.LOCK_EX, func() error {
		snap, err := b.loadOrRebuildLocked()
		if err != nil {
			return err
		}
		if card.ID == "" {
			if snap.NextSeq < 1 {
				snap.NextSeq = 1
			}
			for {
				candidate := fmt.Sprintf("b-%04d", snap.NextSeq)
				snap.NextSeq++
				if _, exists := snap.Cards[candidate]; !exists {
					card.ID = candidate
					break
				}
			}
		} else {
			if _, exists := snap.Cards[card.ID]; exists {
				return fmt.Errorf("%w: %s", ErrDuplicate, card.ID)
			}
			if n, ok := parseSeqSuffix(card.ID, "b-"); ok && n >= snap.NextSeq {
				snap.NextSeq = n + 1
			}
		}

		now := b.now().UTC()
		if card.CreatedAt.IsZero() {
			card.CreatedAt = now
		} else {
			card.CreatedAt = card.CreatedAt.UTC()
		}
		card.UpdatedAt = now
		if card.UpdatedAt.Before(card.CreatedAt) {
			card.UpdatedAt = card.CreatedAt
		}

		payload, err := json.Marshal(card)
		if err != nil {
			return fmt.Errorf("board: marshal add payload: %w", err)
		}
		ev := Event{
			EventID:       newEventID(snap.NextSeq, now),
			TS:            now,
			Op:            opAdd,
			CardID:        card.ID,
			ActorLineage:  card.OwnerLineage,
			Payload:       payload,
			SchemaVersion: SchemaVersion,
		}
		if err := b.appendEventLocked(ev); err != nil {
			return err
		}

		snap.Cards[card.ID] = cloneCard(card)
		snap.UpdatedAt = now
		if err := b.saveSnapshotLocked(snap); err != nil {
			return err
		}
		created = cloneCard(card)
		return nil
	})
	if err != nil {
		return Card{}, err
	}
	return created, nil
}

// Move moves card id to column, appends a move event to board.jsonl, and
// atomically updates board.json.
func (b *Board) Move(id, column string) (Card, error) {
	id = strings.TrimSpace(id)
	column = strings.TrimSpace(column)
	if id == "" {
		return Card{}, &ValidationError{Field: "id", Value: id, Message: "must not be empty"}
	}
	if err := validateColumn(column); err != nil {
		return Card{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	var moved Card
	err := b.withLock(syscall.LOCK_EX, func() error {
		snap, err := b.loadOrRebuildLocked()
		if err != nil {
			return err
		}
		card, ok := snap.Cards[id]
		if !ok {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}

		now := b.now().UTC()
		card.Column = column
		card.UpdatedAt = now

		payload, err := json.Marshal(movePayload{Column: column})
		if err != nil {
			return fmt.Errorf("board: marshal move payload: %w", err)
		}
		ev := Event{
			EventID:       newEventID(snap.NextSeq, now),
			TS:            now,
			Op:            opMove,
			CardID:        card.ID,
			ActorLineage:  card.OwnerLineage,
			Payload:       payload,
			SchemaVersion: SchemaVersion,
		}
		if err := b.appendEventLocked(ev); err != nil {
			return err
		}

		snap.Cards[id] = cloneCard(card)
		snap.UpdatedAt = now
		if err := b.saveSnapshotLocked(snap); err != nil {
			return err
		}
		moved = cloneCard(card)
		return nil
	})
	if err != nil {
		return Card{}, err
	}
	return moved, nil
}

// Update applies non-nil fields from patch to card id, appends an update event
// to board.jsonl, and atomically updates board.json.
func (b *Board) Update(id string, patch Patch) (Card, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Card{}, &ValidationError{Field: "id", Value: id, Message: "must not be empty"}
	}
	if err := validatePatch(patch); err != nil {
		return Card{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	var updated Card
	err := b.withLock(syscall.LOCK_EX, func() error {
		snap, err := b.loadOrRebuildLocked()
		if err != nil {
			return err
		}
		card, ok := snap.Cards[id]
		if !ok {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}

		applyPatch(&card, patch)
		now := b.now().UTC()
		card.UpdatedAt = now

		payload, err := json.Marshal(patch)
		if err != nil {
			return fmt.Errorf("board: marshal update payload: %w", err)
		}
		actor := strings.TrimSpace(patch.ActorLineage)
		if actor == "" {
			actor = card.OwnerLineage
		}
		ev := Event{
			EventID:       newEventID(snap.NextSeq, now),
			TS:            now,
			Op:            opUpdate,
			CardID:        card.ID,
			ActorLineage:  actor,
			Payload:       payload,
			SchemaVersion: SchemaVersion,
		}
		if err := b.appendEventLocked(ev); err != nil {
			return err
		}

		snap.Cards[id] = cloneCard(card)
		snap.UpdatedAt = now
		if err := b.saveSnapshotLocked(snap); err != nil {
			return err
		}
		updated = cloneCard(card)
		return nil
	})
	if err != nil {
		return Card{}, err
	}
	return updated, nil
}

// List returns cards matching filter ordered deterministically by priority
// (P0 < P1 < P2), impact (highest first), created_at (oldest first), and id.
func (b *Board) List(filter Filter) ([]Card, error) {
	filter.Swimlane = strings.TrimSpace(filter.Swimlane)
	filter.Column = strings.TrimSpace(filter.Column)
	filter.Priority = strings.TrimSpace(filter.Priority)
	filter.OwnerLineage = strings.TrimSpace(filter.OwnerLineage)

	if filter.Swimlane != "" {
		if err := validateSwimlane(filter.Swimlane); err != nil {
			return nil, err
		}
	}
	if filter.Column != "" {
		if err := validateColumn(filter.Column); err != nil {
			return nil, err
		}
	}
	if filter.Priority != "" {
		if err := validatePriority(filter.Priority); err != nil {
			return nil, err
		}
	}

	snap, err := b.loadOrRebuild()
	if err != nil {
		return nil, err
	}

	out := make([]Card, 0, len(snap.Cards))
	for _, card := range snap.Cards {
		if filter.Swimlane != "" && card.Swimlane != filter.Swimlane {
			continue
		}
		if filter.Column != "" && card.Column != filter.Column {
			continue
		}
		if filter.Priority != "" && card.Priority != filter.Priority {
			continue
		}
		if filter.OwnerLineage != "" && card.OwnerLineage != filter.OwnerLineage {
			continue
		}
		out = append(out, cloneCard(card))
	}
	sortCards(out)
	return out, nil
}

// Next returns the highest-priority unblocked card in column "ready" (optionally
// restricted to swimlane). A card is unblocked when every ID in depends_on
// exists on the board and is in column "done". Ordering is priority (P0 < P1 < P2),
// highest impact first, oldest created_at first, then lexicographical id.
func (b *Board) Next(swimlane string) (Card, bool, error) {
	swimlane = strings.TrimSpace(swimlane)
	if swimlane != "" {
		if err := validateSwimlane(swimlane); err != nil {
			return Card{}, false, err
		}
	}

	snap, err := b.loadOrRebuild()
	if err != nil {
		return Card{}, false, err
	}

	candidates := make([]Card, 0)
	for _, card := range snap.Cards {
		if card.Column != ColumnReady {
			continue
		}
		if swimlane != "" && card.Swimlane != swimlane {
			continue
		}
		if !depsSatisfied(card, snap.Cards) {
			continue
		}
		candidates = append(candidates, cloneCard(card))
	}
	if len(candidates) == 0 {
		return Card{}, false, nil
	}
	sortCards(candidates)
	return candidates[0], true, nil
}

func depsSatisfied(card Card, all map[string]Card) bool {
	for _, depID := range card.DependsOn {
		dep, ok := all[depID]
		if !ok || dep.Column != ColumnDone {
			return false
		}
	}
	return true
}

func sortCards(cards []Card) {
	sort.Slice(cards, func(i, j int) bool {
		pi := priorityRank[cards[i].Priority]
		pj := priorityRank[cards[j].Priority]
		if pi != pj {
			return pi < pj
		}
		if cards[i].Impact != cards[j].Impact {
			return cards[i].Impact > cards[j].Impact
		}
		if !cards[i].CreatedAt.Equal(cards[j].CreatedAt) {
			return cards[i].CreatedAt.Before(cards[j].CreatedAt)
		}
		return cards[i].ID < cards[j].ID
	})
}

// loadOrRebuild uses the zero-lock fast path when board.json is present and
// valid. If board.json is missing, truncated, corrupt, or has the wrong
// schema_version, it acquires LOCK_EX and rebuilds deterministically from
// board.jsonl.
func (b *Board) loadOrRebuild() (*Snapshot, error) {
	snap, err := readSnapshot(b.snapPath)
	if err == nil {
		return snap, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	var rebuilt *Snapshot
	lockErr := b.withLock(syscall.LOCK_EX, func() error {
		var rerr error
		rebuilt, rerr = b.loadOrRebuildLocked()
		return rerr
	})
	if lockErr != nil {
		return nil, lockErr
	}
	return rebuilt, nil
}

func (b *Board) loadOrRebuildLocked() (*Snapshot, error) {
	snap, err := readSnapshot(b.snapPath)
	if err == nil {
		return snap, nil
	}
	rebuilt, rerr := b.rebuildFromLogLocked()
	if rerr != nil {
		return nil, rerr
	}
	if serr := b.saveSnapshotLocked(rebuilt); serr != nil {
		return nil, serr
	}
	return rebuilt, nil
}

func readSnapshot(path string) (*Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, err
	}
	if snap.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("board: snapshot schema_version=%d, want %d", snap.SchemaVersion, SchemaVersion)
	}
	if snap.Cards == nil {
		snap.Cards = map[string]Card{}
	}
	if snap.NextSeq < 1 {
		snap.NextSeq = 1
	}
	return &snap, nil
}

func (b *Board) rebuildFromLogLocked() (*Snapshot, error) {
	snap := &Snapshot{
		SchemaVersion: SchemaVersion,
		UpdatedAt:     b.now().UTC(),
		NextSeq:       1,
		Cards:         map[string]Card{},
	}

	f, err := os.Open(b.logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap, nil
		}
		return nil, fmt.Errorf("board: open event log: %w", err)
	}
	defer func() { _ = f.Close() }()

	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(f)
	// Allow lines up to 1 MiB for cards with long metadata.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("board: parse event log line %d: %w", lineNo, err)
		}
		if ev.SchemaVersion != SchemaVersion {
			return nil, fmt.Errorf("board: event log line %d schema_version=%d, want %d", lineNo, ev.SchemaVersion, SchemaVersion)
		}
		if ev.EventID != "" {
			if _, dup := seen[ev.EventID]; dup {
				continue
			}
			seen[ev.EventID] = struct{}{}
		}
		if err := applyEvent(snap, ev); err != nil {
			return nil, fmt.Errorf("board: replay event log line %d (%s): %w", lineNo, ev.Op, err)
		}
		if n, ok := parseSeqSuffix(ev.CardID, "b-"); ok && n >= snap.NextSeq {
			snap.NextSeq = n + 1
		}
		if !ev.TS.IsZero() && ev.TS.After(snap.UpdatedAt) {
			snap.UpdatedAt = ev.TS.UTC()
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("board: scan event log: %w", err)
	}
	return snap, nil
}

func applyEvent(snap *Snapshot, ev Event) error {
	switch ev.Op {
	case opAdd:
		var card Card
		if err := json.Unmarshal(ev.Payload, &card); err != nil {
			return err
		}
		if card.ID == "" {
			card.ID = ev.CardID
		}
		snap.Cards[card.ID] = cloneCard(card)
	case opMove:
		var p movePayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		card, ok := snap.Cards[ev.CardID]
		if !ok {
			return fmt.Errorf("%w: %s", ErrNotFound, ev.CardID)
		}
		card.Column = p.Column
		if !ev.TS.IsZero() {
			card.UpdatedAt = ev.TS.UTC()
		}
		snap.Cards[ev.CardID] = card
	case opUpdate:
		var p Patch
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return err
		}
		card, ok := snap.Cards[ev.CardID]
		if !ok {
			return fmt.Errorf("%w: %s", ErrNotFound, ev.CardID)
		}
		applyPatch(&card, p)
		if !ev.TS.IsZero() {
			card.UpdatedAt = ev.TS.UTC()
		}
		snap.Cards[ev.CardID] = card
	default:
		return fmt.Errorf("board: unknown event op %q", ev.Op)
	}
	return nil
}

func (b *Board) appendEventLocked(ev Event) error {
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("board: marshal event: %w", err)
	}
	line = append(line, '\n')
	f, err := os.OpenFile(b.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("board: open event log for append: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("board: append event: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("board: sync event log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("board: close event log: %w", err)
	}
	return nil
}

// Compact rewrites board.jsonl under an exclusive flock to drop events for
// cards whose current column is done and whose updated_at is older than
// keepDone relative to now. Deterministic event ordering is preserved,
// board.jsonl is replaced atomically via temp file + sync + rename, and the
// materialized snapshot (board.json) is left intact.
func (b *Board) Compact(keepDone time.Duration) (int, error) {
	if keepDone < 0 {
		return 0, &ValidationError{
			Field:   "keep_done",
			Value:   keepDone.String(),
			Message: "must be non-negative",
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	var removed int
	err := b.withLock(syscall.LOCK_EX, func() error {
		var cerr error
		removed, cerr = b.compactLocked(keepDone)
		return cerr
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

func (b *Board) compactLocked(keepDone time.Duration) (int, error) {
	snap, err := b.loadOrRebuildLocked()
	if err != nil {
		return 0, err
	}

	cutoff := b.now().UTC().Add(-keepDone)
	dropCards := make(map[string]struct{})
	for id, card := range snap.Cards {
		if card.Column == ColumnDone && card.UpdatedAt.Before(cutoff) {
			dropCards[id] = struct{}{}
		}
	}

	f, err := os.Open(b.logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("board: open event log: %w", err)
	}
	defer func() { _ = f.Close() }()

	kept := make([]string, 0)
	removed := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		raw := scanner.Text()
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return 0, fmt.Errorf("board: parse event log line %d: %w", lineNo, err)
		}
		if ev.SchemaVersion != SchemaVersion {
			return 0, fmt.Errorf("board: event log line %d schema_version=%d, want %d", lineNo, ev.SchemaVersion, SchemaVersion)
		}
		if _, drop := dropCards[ev.CardID]; drop {
			removed++
			continue
		}
		kept = append(kept, line)
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("board: scan event log: %w", err)
	}

	if removed == 0 {
		return 0, nil
	}
	if err := b.writeLogLocked(kept); err != nil {
		return 0, err
	}
	return removed, nil
}

func (b *Board) writeLogLocked(lines []string) error {
	if err := os.MkdirAll(b.stateDir, 0o755); err != nil {
		return fmt.Errorf("board: create state dir: %w", err)
	}
	var sb strings.Builder
	for _, line := range lines {
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	tmp, err := os.CreateTemp(b.stateDir, "board.jsonl.*.tmp")
	if err != nil {
		return fmt.Errorf("board: temp event log: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(sb.String()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: write event log: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: sync event log: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: close event log: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: chmod event log: %w", err)
	}
	if err := os.Rename(tmpPath, b.logPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: rename event log: %w", err)
	}
	return nil
}

func (b *Board) saveSnapshotLocked(snap *Snapshot) error {
	if err := os.MkdirAll(b.stateDir, 0o755); err != nil {
		return fmt.Errorf("board: create state dir: %w", err)
	}
	payload, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("board: marshal snapshot: %w", err)
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(b.stateDir, "board.*.tmp")
	if err != nil {
		return fmt.Errorf("board: temp snapshot: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: write snapshot: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: sync snapshot: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: close snapshot: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: chmod snapshot: %w", err)
	}
	if err := os.Rename(tmpPath, b.snapPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("board: rename snapshot: %w", err)
	}
	return nil
}

func (b *Board) withLock(how int, fn func() error) error {
	if err := os.MkdirAll(b.stateDir, 0o755); err != nil {
		return fmt.Errorf("board: create state dir: %w", err)
	}
	lockPath := b.snapPath + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("board: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("board: flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func validateCard(card Card) error {
	if card.Title == "" {
		return &ValidationError{Field: "title", Value: card.Title, Message: "must not be empty"}
	}
	if err := validateSwimlane(card.Swimlane); err != nil {
		return err
	}
	if err := validateColumn(card.Column); err != nil {
		return err
	}
	if err := validatePriority(card.Priority); err != nil {
		return err
	}
	if err := validateImpact(card.Impact); err != nil {
		return err
	}
	return nil
}

func validatePatch(p Patch) error {
	if p.Title != nil && strings.TrimSpace(*p.Title) == "" {
		return &ValidationError{Field: "title", Value: *p.Title, Message: "must not be empty"}
	}
	if p.Swimlane != nil {
		if err := validateSwimlane(strings.TrimSpace(*p.Swimlane)); err != nil {
			return err
		}
	}
	if p.Column != nil {
		if err := validateColumn(strings.TrimSpace(*p.Column)); err != nil {
			return err
		}
	}
	if p.Priority != nil {
		if err := validatePriority(strings.TrimSpace(*p.Priority)); err != nil {
			return err
		}
	}
	if p.Impact != nil {
		if err := validateImpact(*p.Impact); err != nil {
			return err
		}
	}
	return nil
}

func validateSwimlane(s string) error {
	if _, ok := validSwimlanes[s]; !ok {
		return &ValidationError{
			Field:   "swimlane",
			Value:   s,
			Message: fmt.Sprintf("must be one of %s", strings.Join(Swimlanes, ", ")),
		}
	}
	return nil
}

func validateColumn(c string) error {
	if _, ok := validColumns[c]; !ok {
		return &ValidationError{
			Field:   "column",
			Value:   c,
			Message: fmt.Sprintf("must be one of %s", strings.Join(Columns, ", ")),
		}
	}
	return nil
}

func validatePriority(p string) error {
	if _, ok := priorityRank[p]; !ok {
		return &ValidationError{
			Field:   "priority",
			Value:   p,
			Message: fmt.Sprintf("must be one of %s", strings.Join(Priorities, ", ")),
		}
	}
	return nil
}

func validateImpact(impact int) error {
	if impact < 1 || impact > 5 {
		return &ValidationError{
			Field:   "impact",
			Value:   strconv.Itoa(impact),
			Message: "must be between 1 and 5",
		}
	}
	return nil
}

func applyPatch(card *Card, p Patch) {
	if p.Title != nil {
		card.Title = strings.TrimSpace(*p.Title)
	}
	if p.Swimlane != nil {
		card.Swimlane = strings.TrimSpace(*p.Swimlane)
	}
	if p.Column != nil {
		card.Column = strings.TrimSpace(*p.Column)
	}
	if p.Priority != nil {
		card.Priority = strings.TrimSpace(*p.Priority)
	}
	if p.Impact != nil {
		card.Impact = *p.Impact
	}
	if p.OwnerLineage != nil {
		card.OwnerLineage = strings.TrimSpace(*p.OwnerLineage)
	}
	if p.ADRRef != nil {
		card.ADRRef = strings.TrimSpace(*p.ADRRef)
	}
	if p.WorklogSlug != nil {
		card.WorklogSlug = strings.TrimSpace(*p.WorklogSlug)
	}
	if p.DependsOn != nil {
		card.DependsOn = cloneStrings(*p.DependsOn)
	}
	if p.Blockers != nil {
		card.Blockers = cloneStrings(*p.Blockers)
	}
}

func cloneCard(c Card) Card {
	c.DependsOn = cloneStrings(c.DependsOn)
	c.Blockers = cloneStrings(c.Blockers)
	return c
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func parseSeqSuffix(id, prefix string) (int, bool) {
	if !strings.HasPrefix(id, prefix) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(id, prefix))
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

func newEventID(seq int, now time.Time) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("ev-%d-%d-%s", now.UnixNano(), seq, hex.EncodeToString(buf[:]))
}
