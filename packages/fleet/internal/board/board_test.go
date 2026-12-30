package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustOpen(t *testing.T) (*Board, string) {
	t.Helper()
	dir := t.TempDir()
	b, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	return b, dir
}

func TestOpenEmptyStateDir(t *testing.T) {
	b, dir := mustOpen(t)
	cards, err := b.List(Filter{})
	if err != nil {
		t.Fatalf("List empty board: %v", err)
	}
	if len(cards) != 0 {
		t.Fatalf("expected 0 cards, got %d", len(cards))
	}
	// board.json must exist and have schema_version == SchemaVersion.
	data, err := os.ReadFile(filepath.Join(dir, SnapshotFilename))
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.SchemaVersion != SchemaVersion {
		t.Fatalf("expected schema_version %d, got %d", SchemaVersion, snap.SchemaVersion)
	}
}

func TestOpenInvalidStateDir(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal("expected error for empty stateDir")
	} else {
		var verr *ValidationError
		if !errors.As(err, &verr) {
			t.Fatalf("expected *ValidationError, got %T: %v", err, err)
		}
	}
}

func TestCRUDAndDefaults(t *testing.T) {
	b, dir := mustOpen(t)

	c1, err := b.Add(Card{
		Title:        "Wire board CLI",
		Swimlane:     SwimlaneBoardPlanning,
		Impact:       4,
		OwnerLineage: "fl1-coder",
		ADRRef:       "ADR-0026",
		WorklogSlug:  "fleet-board-mvp",
		Blockers:     []string{"waiting on Wave 12"},
	})
	if err != nil {
		t.Fatalf("Add c1: %v", err)
	}
	if c1.ID != "b-0001" {
		t.Fatalf("expected auto ID b-0001, got %q", c1.ID)
	}
	if c1.Column != ColumnBacklog {
		t.Fatalf("expected default column %q, got %q", ColumnBacklog, c1.Column)
	}
	if c1.Priority != PriorityP2 {
		t.Fatalf("expected default priority %q, got %q", PriorityP2, c1.Priority)
	}
	if c1.CreatedAt.IsZero() || c1.UpdatedAt.IsZero() {
		t.Fatalf("expected non-zero timestamps: created=%v updated=%v", c1.CreatedAt, c1.UpdatedAt)
	}

	// Duplicate explicit ID must fail with ErrDuplicate.
	if _, err := b.Add(Card{
		ID:       c1.ID,
		Title:    "Duplicate",
		Swimlane: SwimlaneBoardPlanning,
		Priority: PriorityP1,
		Impact:   3,
	}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate, got %v", err)
	}

	// Move c1 -> ready.
	moved, err := b.Move(c1.ID, ColumnReady)
	if err != nil {
		t.Fatalf("Move c1: %v", err)
	}
	if moved.Column != ColumnReady {
		t.Fatalf("expected column %q, got %q", ColumnReady, moved.Column)
	}
	if moved.UpdatedAt.Before(c1.UpdatedAt) {
		t.Fatalf("expected UpdatedAt >= previous: %v < %v", moved.UpdatedAt, c1.UpdatedAt)
	}

	// Update selected fields via Patch without clobbering others.
	newPrio := PriorityP0
	newImpact := 5
	emptyBlockers := []string{}
	newDeps := []string{"b-0000"}
	updated, err := b.Update(c1.ID, Patch{
		Priority:  &newPrio,
		Impact:    &newImpact,
		Blockers:  &emptyBlockers,
		DependsOn: &newDeps,
	})
	if err != nil {
		t.Fatalf("Update c1: %v", err)
	}
	if updated.Priority != PriorityP0 || updated.Impact != 5 || len(updated.Blockers) != 0 {
		t.Fatalf("unexpected updated card: %+v", updated)
	}
	if updated.Title != c1.Title || updated.ADRRef != c1.ADRRef || updated.WorklogSlug != c1.WorklogSlug {
		t.Fatalf("patch clobbered untouched fields: %+v", updated)
	}
	if len(updated.DependsOn) != 1 || updated.DependsOn[0] != "b-0000" {
		t.Fatalf("expected depends_on [b-0000], got %v", updated.DependsOn)
	}

	// Verify caller mutating returned slice does not mutate persisted snapshot.
	updated.DependsOn[0] = "mutated"
	listed, err := b.List(Filter{Swimlane: SwimlaneBoardPlanning, Column: ColumnReady, OwnerLineage: "fl1-coder"})
	if err != nil {
		t.Fatalf("List filtered: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("expected 1 card, got %d", len(listed))
	}
	if listed[0].DependsOn[0] != "b-0000" {
		t.Fatalf("slice mutation leaked into snapshot: %v", listed[0].DependsOn)
	}

	// Unknown ID on Move and Update must return ErrNotFound.
	if _, err := b.Move("b-9999", ColumnDone); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Move unknown: expected ErrNotFound, got %v", err)
	}
	if _, err := b.Update("b-9999", Patch{Title: strPtr("x")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update unknown: expected ErrNotFound, got %v", err)
	}

	// Event log must contain 3 valid NDJSON lines (add, move, update).
	raw, err := os.ReadFile(filepath.Join(dir, LogFilename))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 NDJSON events, got %d", len(lines))
	}
	wantOps := []string{"add", "move", "update"}
	for i, line := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unmarshal event %d: %v", i, err)
		}
		if ev.Op != wantOps[i] {
			t.Fatalf("event %d op: want %q, got %q", i, wantOps[i], ev.Op)
		}
		if ev.SchemaVersion != SchemaVersion {
			t.Fatalf("event %d schema_version: want %d, got %d", i, SchemaVersion, ev.SchemaVersion)
		}
		if ev.EventID == "" || ev.CardID != c1.ID || ev.TS.IsZero() {
			t.Fatalf("event %d missing required fields: %+v", i, ev)
		}
	}
}

func TestValidationErrors(t *testing.T) {
	b, _ := mustOpen(t)

	invalidCards := []struct {
		name  string
		card  Card
		field string
	}{
		{
			name:  "empty title",
			card:  Card{Swimlane: SwimlaneStationCore, Priority: PriorityP1, Impact: 3},
			field: "title",
		},
		{
			name:  "invalid swimlane",
			card:  Card{Title: "bad lane", Swimlane: "nope", Priority: PriorityP1, Impact: 3},
			field: "swimlane",
		},
		{
			name:  "invalid column",
			card:  Card{Title: "bad col", Swimlane: SwimlaneStationCore, Column: "archive", Priority: PriorityP1, Impact: 3},
			field: "column",
		},
		{
			name:  "invalid priority",
			card:  Card{Title: "bad prio", Swimlane: SwimlaneStationCore, Priority: "P3", Impact: 3},
			field: "priority",
		},
		{
			name:  "impact too low",
			card:  Card{Title: "impact 0", Swimlane: SwimlaneStationCore, Priority: PriorityP1, Impact: 0},
			field: "impact",
		},
		{
			name:  "impact too high",
			card:  Card{Title: "impact 6", Swimlane: SwimlaneStationCore, Priority: PriorityP1, Impact: 6},
			field: "impact",
		},
	}

	for _, tc := range invalidCards {
		t.Run(tc.name, func(t *testing.T) {
			_, err := b.Add(tc.card)
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("expected *ValidationError for %s, got %T: %v", tc.name, err, err)
			}
			if verr.Field != tc.field {
				t.Fatalf("expected error field %q, got %q", tc.field, verr.Field)
			}
		})
	}

	good, err := b.Add(Card{Title: "valid", Swimlane: SwimlaneUpdatesDX, Priority: PriorityP1, Impact: 3})
	if err != nil {
		t.Fatalf("Add valid: %v", err)
	}

	if _, err := b.Move(good.ID, "invalid-col"); !isValidationField(err, "column") {
		t.Fatalf("Move invalid column: got %v", err)
	}
	if _, err := b.Update(good.ID, Patch{Swimlane: strPtr("bad")}); !isValidationField(err, "swimlane") {
		t.Fatalf("Update invalid swimlane: got %v", err)
	}
	if _, err := b.Update(good.ID, Patch{Priority: strPtr("P9")}); !isValidationField(err, "priority") {
		t.Fatalf("Update invalid priority: got %v", err)
	}
	if _, err := b.Update(good.ID, Patch{Impact: intPtr(0)}); !isValidationField(err, "impact") {
		t.Fatalf("Update invalid impact: got %v", err)
	}
	if _, err := b.Update(good.ID, Patch{Title: strPtr("   ")}); !isValidationField(err, "title") {
		t.Fatalf("Update empty title: got %v", err)
	}
	if _, err := b.List(Filter{Swimlane: "bad"}); !isValidationField(err, "swimlane") {
		t.Fatalf("List invalid swimlane: got %v", err)
	}
	if _, err := b.List(Filter{Column: "bad"}); !isValidationField(err, "column") {
		t.Fatalf("List invalid column: got %v", err)
	}
	if _, err := b.List(Filter{Priority: "bad"}); !isValidationField(err, "priority") {
		t.Fatalf("List invalid priority: got %v", err)
	}
	if _, _, err := b.Next("bad"); !isValidationField(err, "swimlane") {
		t.Fatalf("Next invalid swimlane: got %v", err)
	}
}

func TestNextDeterministicOrderingAndDependencies(t *testing.T) {
	b, _ := mustOpen(t)
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	add := func(id, lane, col, prio string, impact int, offset time.Duration, deps ...string) {
		t.Helper()
		_, err := b.Add(Card{
			ID:        id,
			Title:     "card " + id,
			Swimlane:  lane,
			Column:    col,
			Priority:  prio,
			Impact:    impact,
			DependsOn: deps,
			CreatedAt: base.Add(offset),
		})
		if err != nil {
			t.Fatalf("Add %s: %v", id, err)
		}
	}

	// Dependency card in progress (blocks dep-ready).
	add("dep-wip", SwimlaneStationCore, ColumnInProgress, PriorityP0, 5, 0)
	// Done dependency card (unblocks unblocked-ready).
	add("dep-done", SwimlaneStationCore, ColumnDone, PriorityP2, 1, time.Minute)
	// Blocked by unmet dep -> must be skipped by Next().
	add("b-blocked", SwimlaneStationCore, ColumnReady, PriorityP0, 5, 2*time.Minute, "dep-wip")
	// Backlog card -> must be skipped by Next().
	add("b-backlog", SwimlaneStationCore, ColumnBacklog, PriorityP0, 5, 3*time.Minute)
	// P1 card in station-core.
	add("b-p1-hi", SwimlaneStationCore, ColumnReady, PriorityP1, 5, 4*time.Minute)
	// Two P0 cards with different impact.
	add("b-p0-i3", SwimlaneStationCore, ColumnReady, PriorityP0, 3, 5*time.Minute)
	add("b-p0-i5-new", SwimlaneStationCore, ColumnReady, PriorityP0, 5, 7*time.Minute, "dep-done")
	add("b-p0-i5-old", SwimlaneStationCore, ColumnReady, PriorityP0, 5, 6*time.Minute, "dep-done")
	// Different swimlane card.
	add("d-p0-i5", SwimlaneDashboard, ColumnReady, PriorityP0, 5, 1*time.Minute)

	// Swimlane-specific Next on dashboard.
	got, ok, err := b.Next(SwimlaneDashboard)
	if err != nil || !ok || got.ID != "d-p0-i5" {
		t.Fatalf("Next(dashboard): got=(%s,%v,%v), want d-p0-i5", got.ID, ok, err)
	}

	// Swimlane-specific Next on empty swimlane returns ok=false.
	if _, ok, err := b.Next(SwimlaneRoutingCost); err != nil || ok {
		t.Fatalf("Next(routing-cost): expected (false, nil), got (%v, %v)", ok, err)
	}

	// Global Next picks d-p0-i5 (oldest P0 impact 5 across all lanes).
	got, ok, err = b.Next("")
	if err != nil || !ok || got.ID != "d-p0-i5" {
		t.Fatalf("Next(all): got=(%s,%v,%v), want d-p0-i5", got.ID, ok, err)
	}

	// station-core order: b-p0-i5-old -> b-p0-i5-new -> b-p0-i3 -> b-p1-hi.
	wantOrder := []string{"b-p0-i5-old", "b-p0-i5-new", "b-p0-i3", "b-p1-hi"}
	for _, wantID := range wantOrder {
		got, ok, err := b.Next(SwimlaneStationCore)
		if err != nil || !ok || got.ID != wantID {
			t.Fatalf("Next(station-core): got=(%s,%v,%v), want %s", got.ID, ok, err, wantID)
		}
		if _, err := b.Move(got.ID, ColumnInProgress); err != nil {
			t.Fatalf("Move %s: %v", got.ID, err)
		}
	}

	// Still blocked because dep-wip is not done.
	if got, ok, err := b.Next(SwimlaneStationCore); err != nil || ok {
		t.Fatalf("expected no ready card while dep-wip in_progress, got (%s,%v,%v)", got.ID, ok, err)
	}

	// Once dep-wip reaches done, b-blocked becomes selectable.
	if _, err := b.Move("dep-wip", ColumnDone); err != nil {
		t.Fatalf("Move dep-wip done: %v", err)
	}
	got, ok, err = b.Next(SwimlaneStationCore)
	if err != nil || !ok || got.ID != "b-blocked" {
		t.Fatalf("Next(station-core) after dep done: got=(%s,%v,%v), want b-blocked", got.ID, ok, err)
	}
}

func TestAutoRebuildSnapshot(t *testing.T) {
	b, dir := mustOpen(t)
	c1, err := b.Add(Card{Title: "First", Swimlane: SwimlaneGuardsHygiene, Priority: PriorityP0, Impact: 5})
	if err != nil {
		t.Fatalf("Add c1: %v", err)
	}
	if _, err := b.Move(c1.ID, ColumnReady); err != nil {
		t.Fatalf("Move c1: %v", err)
	}
	c2, err := b.Add(Card{Title: "Second", Swimlane: SwimlaneGuardsHygiene, Priority: PriorityP1, Impact: 3})
	if err != nil {
		t.Fatalf("Add c2: %v", err)
	}

	snapPath := filepath.Join(dir, SnapshotFilename)

	cases := []struct {
		name   string
		mutate func(t *testing.T)
	}{
		{
			name: "missing snapshot",
			mutate: func(t *testing.T) {
				if err := os.Remove(snapPath); err != nil {
					t.Fatalf("remove snapshot: %v", err)
				}
			},
		},
		{
			name: "truncated snapshot",
			mutate: func(t *testing.T) {
				if err := os.WriteFile(snapPath, []byte(`{"schema_version":1,"cards":{"b-`), 0o600); err != nil {
					t.Fatalf("write truncated: %v", err)
				}
			},
		},
		{
			name: "corrupt json",
			mutate: func(t *testing.T) {
				if err := os.WriteFile(snapPath, []byte("not-json-at-all"), 0o600); err != nil {
					t.Fatalf("write corrupt: %v", err)
				}
			},
		},
		{
			name: "wrong schema version",
			mutate: func(t *testing.T) {
				wrong := `{"schema_version":99,"updated_at":"2026-12-24T00:00:00Z","next_seq":1,"cards":{}}`
				if err := os.WriteFile(snapPath, []byte(wrong), 0o600); err != nil {
					t.Fatalf("write wrong schema: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.mutate(t)

			cards, err := b.List(Filter{})
			if err != nil {
				t.Fatalf("List after %s: %v", tc.name, err)
			}
			if len(cards) != 2 {
				t.Fatalf("expected 2 rebuilt cards, got %d", len(cards))
			}
			got, ok, err := b.Next(SwimlaneGuardsHygiene)
			if err != nil || !ok || got.ID != c1.ID {
				t.Fatalf("Next after %s: got=(%s,%v,%v), want %s", tc.name, got.ID, ok, err, c1.ID)
			}
			// Verify c2 preserved and rebuilt snapshot on disk is valid.
			foundC2 := false
			for _, c := range cards {
				if c.ID == c2.ID && c.Column == ColumnBacklog {
					foundC2 = true
				}
			}
			if !foundC2 {
				t.Fatalf("card %s missing after rebuild: %+v", c2.ID, cards)
			}
			raw, err := os.ReadFile(snapPath)
			if err != nil {
				t.Fatalf("read rebuilt snapshot: %v", err)
			}
			var snap Snapshot
			if err := json.Unmarshal(raw, &snap); err != nil {
				t.Fatalf("rebuilt snapshot invalid json: %v", err)
			}
			if snap.SchemaVersion != SchemaVersion {
				t.Fatalf("rebuilt snapshot schema_version=%d, want %d", snap.SchemaVersion, SchemaVersion)
			}
		})
	}
}

func TestIdempotentEventReplay(t *testing.T) {
	b, dir := mustOpen(t)
	c, err := b.Add(Card{Title: "Replay me", Swimlane: SwimlaneStationCore, Priority: PriorityP1, Impact: 4})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := b.Move(c.ID, ColumnReady); err != nil {
		t.Fatalf("Move: %v", err)
	}

	logPath := filepath.Join(dir, LogFilename)
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	// Duplicate every event line in board.jsonl and delete board.json to force replay.
	duplicated := string(raw) + string(raw)
	if err := os.WriteFile(logPath, []byte(duplicated), 0o600); err != nil {
		t.Fatalf("write duplicated log: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, SnapshotFilename)); err != nil {
		t.Fatalf("remove snapshot: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("Open replay: %v", err)
	}
	cards, err := reopened.List(Filter{})
	if err != nil {
		t.Fatalf("List replay: %v", err)
	}
	if len(cards) != 1 {
		t.Fatalf("expected 1 card after idempotent replay, got %d", len(cards))
	}
	if cards[0].ID != c.ID || cards[0].Column != ColumnReady || cards[0].Impact != 4 {
		t.Fatalf("unexpected replayed card: %+v", cards[0])
	}

	// Next generated ID must still advance past c.ID without colliding.
	c2, err := reopened.Add(Card{Title: "After replay", Swimlane: SwimlaneStationCore, Priority: PriorityP2, Impact: 2})
	if err != nil {
		t.Fatalf("Add after replay: %v", err)
	}
	if c2.ID == c.ID {
		t.Fatalf("expected new ID distinct from %s", c.ID)
	}
}

func TestConcurrentStress(t *testing.T) {
	b, dir := mustOpen(t)
	const workers = 8
	const perWorker = 15
	total := workers * perWorker

	var wg sync.WaitGroup
	errCh := make(chan error, total*2)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := fmt.Sprintf("w%d-c%02d", worker, i)
				if _, err := b.Add(Card{
					ID:       id,
					Title:    fmt.Sprintf("Worker %d Card %d", worker, i),
					Swimlane: Swimlanes[(worker+i)%len(Swimlanes)],
					Priority: PriorityP1,
					Impact:   (i % 5) + 1,
				}); err != nil {
					errCh <- fmt.Errorf("add %s: %w", id, err)
					return
				}
				if _, err := b.Move(id, ColumnReady); err != nil {
					errCh <- fmt.Errorf("move %s: %w", id, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent op failed: %v", err)
	}

	cards, err := b.List(Filter{})
	if err != nil {
		t.Fatalf("List after stress: %v", err)
	}
	if len(cards) != total {
		t.Fatalf("expected %d cards, got %d", total, len(cards))
	}
	for _, c := range cards {
		if c.Column != ColumnReady {
			t.Fatalf("card %s expected ready, got %s", c.ID, c.Column)
		}
	}

	// Verify log line count matches exact number of events (add + move per card).
	raw, err := os.ReadFile(filepath.Join(dir, LogFilename))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != total*2 {
		t.Fatalf("expected %d events, got %d", total*2, len(lines))
	}

	// Verify fresh rebuild from log produces identical count.
	if err := os.Remove(filepath.Join(dir, SnapshotFilename)); err != nil {
		t.Fatalf("remove snapshot: %v", err)
	}
	rebuilt, err := b.List(Filter{})
	if err != nil {
		t.Fatalf("List rebuild after stress: %v", err)
	}
	if len(rebuilt) != total {
		t.Fatalf("expected %d rebuilt cards, got %d", total, len(rebuilt))
	}
}

func TestCompactRetentionAndRebuild(t *testing.T) {
	b, dir := mustOpen(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clock := now.Add(-45 * 24 * time.Hour)
	b.now = func() time.Time { return clock }

	// Old backlog card (must remain in log and snapshot).
	cBacklog, err := b.Add(Card{
		ID:       "b-0001",
		Title:    "Old backlog",
		Swimlane: SwimlaneBoardPlanning,
		Column:   ColumnBacklog,
		Priority: PriorityP2,
		Impact:   2,
	})
	if err != nil {
		t.Fatalf("Add backlog: %v", err)
	}

	// Old ready card (must remain in log and snapshot).
	cReady, err := b.Add(Card{
		ID:       "b-0002",
		Title:    "Old ready",
		Swimlane: SwimlaneStationCore,
		Column:   ColumnReady,
		Priority: PriorityP0,
		Impact:   5,
	})
	if err != nil {
		t.Fatalf("Add ready: %v", err)
	}

	// Old done card: add + move to done 45d ago (events must be removed).
	cOldDone, err := b.Add(Card{
		ID:       "b-0003",
		Title:    "Old done",
		Swimlane: SwimlaneUpdatesDX,
		Column:   ColumnReady,
		Priority: PriorityP1,
		Impact:   3,
	})
	if err != nil {
		t.Fatalf("Add old done: %v", err)
	}
	if _, err := b.Move(cOldDone.ID, ColumnDone); err != nil {
		t.Fatalf("Move old done: %v", err)
	}

	// Recent done card: added 45d ago, moved to done 5d ago (all events kept).
	cRecentDone, err := b.Add(Card{
		ID:       "b-0004",
		Title:    "Recent done",
		Swimlane: SwimlaneDashboard,
		Column:   ColumnReady,
		Priority: PriorityP1,
		Impact:   4,
	})
	if err != nil {
		t.Fatalf("Add recent done: %v", err)
	}
	clock = now.Add(-5 * 24 * time.Hour)
	if _, err := b.Move(cRecentDone.ID, ColumnDone); err != nil {
		t.Fatalf("Move recent done: %v", err)
	}

	// Advance clock to "now".
	clock = now

	// Negative duration must fail validation.
	if _, err := b.Compact(-time.Hour); !isValidationField(err, "keep_done") {
		t.Fatalf("Compact negative duration: expected ValidationError(keep_done), got %v", err)
	}

	// Snapshot non-done (and recent done) cards before compaction via log rebuild.
	beforeRebuild, err := b.rebuildFromLogLocked()
	if err != nil {
		t.Fatalf("rebuildFromLogLocked before compact: %v", err)
	}

	// Run compaction with 30d retention window.
	removed, err := b.Compact(DefaultKeepDone)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if removed != 2 {
		t.Fatalf("Compact removed=%d, want 2 (add+move for %s)", removed, cOldDone.ID)
	}

	// (a) Check board.jsonl contents: old done removed, backlog/ready/recent done kept in order.
	rawLog, err := os.ReadFile(filepath.Join(dir, LogFilename))
	if err != nil {
		t.Fatalf("read compacted log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 remaining events in log, got %d:\n%s", len(lines), string(rawLog))
	}
	wantLog := []struct {
		cardID string
		op     string
	}{
		{cBacklog.ID, opAdd},
		{cReady.ID, opAdd},
		{cRecentDone.ID, opAdd},
		{cRecentDone.ID, opMove},
	}
	for i, line := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unmarshal event %d: %v", i, err)
		}
		if ev.CardID != wantLog[i].cardID || ev.Op != wantLog[i].op {
			t.Fatalf("event %d = (%s,%s), want (%s,%s)", i, ev.CardID, ev.Op, wantLog[i].cardID, wantLog[i].op)
		}
	}

	// Latest snapshot (board.json) must remain intact with all 4 cards including old done.
	snapCards, err := b.List(Filter{})
	if err != nil {
		t.Fatalf("List from snapshot after compact: %v", err)
	}
	if len(snapCards) != 4 {
		t.Fatalf("expected snapshot to retain 4 cards, got %d", len(snapCards))
	}

	// Second compact is a no-op.
	removed2, err := b.Compact(DefaultKeepDone)
	if err != nil {
		t.Fatalf("second Compact: %v", err)
	}
	if removed2 != 0 {
		t.Fatalf("second Compact removed=%d, want 0", removed2)
	}

	// (b) & (c) Corrupt snapshot after compact; rebuild must still work and match
	// pre-compact state for all non-done cards (and recent done).
	snapPath := filepath.Join(dir, SnapshotFilename)
	if err := os.WriteFile(snapPath, []byte("{corrupt-snapshot"), 0o600); err != nil {
		t.Fatalf("corrupt snapshot: %v", err)
	}
	rebuiltCards, err := b.List(Filter{})
	if err != nil {
		t.Fatalf("List rebuild after corrupt snapshot post-compact: %v", err)
	}
	if len(rebuiltCards) != 3 {
		t.Fatalf("expected 3 rebuilt cards after compact, got %d: %+v", len(rebuiltCards), rebuiltCards)
	}
	gotByID := make(map[string]Card, len(rebuiltCards))
	for _, c := range rebuiltCards {
		gotByID[c.ID] = c
	}
	if _, exists := gotByID[cOldDone.ID]; exists {
		t.Fatalf("old done card %s should not exist after log rebuild", cOldDone.ID)
	}
	for _, id := range []string{cBacklog.ID, cReady.ID, cRecentDone.ID} {
		want := beforeRebuild.Cards[id]
		got, ok := gotByID[id]
		if !ok {
			t.Fatalf("card %s missing after post-compact rebuild", id)
		}
		if got.ID != want.ID || got.Title != want.Title || got.Swimlane != want.Swimlane ||
			got.Column != want.Column || got.Priority != want.Priority || got.Impact != want.Impact ||
			!got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) {
			t.Fatalf("card %s mismatch after compact rebuild:\ngot:  %+v\nwant: %+v", id, got, want)
		}
	}

	// Corrupt log line during Compact must fail without clobbering existing log.
	logPath := filepath.Join(dir, LogFilename)
	corruptLog := string(rawLog) + "{not-json\n"
	if err := os.WriteFile(logPath, []byte(corruptLog), 0o600); err != nil {
		t.Fatalf("write corrupt log: %v", err)
	}
	if _, err := b.Compact(DefaultKeepDone); err == nil {
		t.Fatal("expected error when compacting corrupt event log")
	}
}

func TestReadSnapshotOnly_ZeroMutation(t *testing.T) {
	t.Run("missing stateDir is absent and never created", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		snap, state, err := ReadSnapshotOnly(missing)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if state != ReadStateAbsent {
			t.Fatalf("state = %q, want %q", state, ReadStateAbsent)
		}
		if snap != nil {
			t.Fatalf("expected nil snap, got %+v", snap)
		}
		if _, statErr := os.Stat(missing); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("missing stateDir should not be created, stat err = %v", statErr)
		}
	})

	t.Run("empty stateDir is unknown", func(t *testing.T) {
		snap, state, err := ReadSnapshotOnly("   ")
		if err == nil {
			t.Fatal("expected error for empty stateDir")
		}
		if state != ReadStateUnknown {
			t.Fatalf("state = %q, want %q", state, ReadStateUnknown)
		}
		if snap != nil {
			t.Fatalf("expected nil snap, got %+v", snap)
		}
	})

	t.Run("non-regular board.json is unknown", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, SnapshotFilename), 0o755); err != nil {
			t.Fatal(err)
		}
		snap, state, err := ReadSnapshotOnly(dir)
		if err == nil {
			t.Fatal("expected error for directory board.json")
		}
		if state != ReadStateUnknown {
			t.Fatalf("state = %q, want %q", state, ReadStateUnknown)
		}
		if snap != nil {
			t.Fatalf("expected nil snap, got %+v", snap)
		}
	})

	t.Run("corrupt board.json with valid board.jsonl is broken and untouched", func(t *testing.T) {
		b, dir := mustOpen(t)
		if _, err := b.Add(Card{
			Title:    "Keep intact",
			Swimlane: SwimlaneDashboard,
			Impact:   3,
		}); err != nil {
			t.Fatalf("Add: %v", err)
		}
		snapPath := filepath.Join(dir, SnapshotFilename)
		lockPath := snapPath + ".lock"
		_ = os.Remove(lockPath)

		corrupt := []byte("{corrupt json")
		if err := os.WriteFile(snapPath, corrupt, 0o600); err != nil {
			t.Fatalf("write corrupt board.json: %v", err)
		}
		beforeInfo, err := os.Stat(snapPath)
		if err != nil {
			t.Fatalf("stat before: %v", err)
		}

		snap, state, err := ReadSnapshotOnly(dir)
		if err == nil {
			t.Fatal("expected error for corrupt board.json")
		}
		if state != ReadStateBroken {
			t.Fatalf("state = %q, want %q", state, ReadStateBroken)
		}
		if snap != nil {
			t.Fatalf("expected nil snap, got %+v", snap)
		}
		afterBytes, err := os.ReadFile(snapPath)
		if err != nil {
			t.Fatalf("read after: %v", err)
		}
		if string(afterBytes) != string(corrupt) {
			t.Fatalf("board.json mutated: got %q, want %q", string(afterBytes), string(corrupt))
		}
		afterInfo, err := os.Stat(snapPath)
		if err != nil {
			t.Fatalf("stat after: %v", err)
		}
		if !os.SameFile(beforeInfo, afterInfo) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
			t.Fatalf("board.json metadata changed: before=%v after=%v", beforeInfo.ModTime(), afterInfo.ModTime())
		}
		if _, lockErr := os.Stat(lockPath); !errors.Is(lockErr, os.ErrNotExist) {
			t.Fatalf("board.json.lock must not be created, stat err = %v", lockErr)
		}
	})

	t.Run("wrong schema_version is broken and untouched", func(t *testing.T) {
		dir := t.TempDir()
		snapPath := filepath.Join(dir, SnapshotFilename)
		raw := []byte(`{"schema_version":99,"cards":{}}`)
		if err := os.WriteFile(snapPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		snap, state, err := ReadSnapshotOnly(dir)
		if err == nil {
			t.Fatal("expected error for wrong schema_version")
		}
		if state != ReadStateBroken {
			t.Fatalf("state = %q, want %q", state, ReadStateBroken)
		}
		if snap != nil {
			t.Fatalf("expected nil snap, got %+v", snap)
		}
		gotRaw, _ := os.ReadFile(snapPath)
		if string(gotRaw) != string(raw) {
			t.Fatalf("board.json mutated")
		}
	})

	t.Run("valid board.json in 0555 read-only dir returns ok without lockfile", func(t *testing.T) {
		b, dir := mustOpen(t)
		card, err := b.Add(Card{
			Title:    "Read-only check",
			Swimlane: SwimlaneDashboard,
			Impact:   4,
		})
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		lockPath := filepath.Join(dir, SnapshotFilename+".lock")
		_ = os.Remove(lockPath)

		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatalf("chmod 0555: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		snap, state, err := ReadSnapshotOnly(dir)
		if err != nil {
			t.Fatalf("ReadSnapshotOnly in 0555 dir: %v", err)
		}
		if state != ReadStateOK {
			t.Fatalf("state = %q, want %q", state, ReadStateOK)
		}
		if snap == nil || len(snap.Cards) != 1 || snap.Cards[card.ID].Title != "Read-only check" {
			t.Fatalf("unexpected snap: %+v", snap)
		}
		if _, lockErr := os.Stat(lockPath); !errors.Is(lockErr, os.ErrNotExist) {
			t.Fatalf("lockfile must not exist in 0555 dir: %v", lockErr)
		}
	})
}

func isValidationField(err error, wantField string) bool {
	var verr *ValidationError
	return errors.As(err, &verr) && verr.Field == wantField
}

func strPtr(s string) *string { return &s }
func intPtr(i int) *int       { return &i }
