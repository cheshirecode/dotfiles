package serve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/servicehb"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

func TestCollectPendingStates(t *testing.T) {
	t.Parallel()

	t.Run("empty state dir is unknown", func(t *testing.T) {
		t.Parallel()
		col := newTestCollector(t, func(o *CollectorOptions) {
			o.StateDir = ""
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Pending.State != StateUnknown {
			t.Fatalf("pending.state = %q, want %q", snap.Pending.State, StateUnknown)
		}
		if len(snap.Pending.Errors) == 0 {
			t.Fatalf("pending.errors = empty, want error for empty stateDir")
		}
	})

	t.Run("absent stores report absent without failing", func(t *testing.T) {
		t.Parallel()
		col := newTestCollector(t, nil)
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Pending.State != StateAbsent {
			t.Fatalf("pending.state = %q, want %q", snap.Pending.State, StateAbsent)
		}
		if snap.Pending.Total != 0 || len(snap.Pending.Errors) != 0 {
			t.Fatalf("pending = %+v, want zero counts and no errors", snap.Pending)
		}
	})

	t.Run("populated stores report ok counts", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

		// Board: 1 ready unblocked card, 1 ready blocked card (excluded).
		bBytes, err := json.Marshal(&board.Snapshot{
			SchemaVersion: board.SchemaVersion,
			UpdatedAt:     now,
			Cards: map[string]board.Card{
				"b-0001": {ID: "b-0001", Title: "ready", Swimlane: board.SwimlaneDashboard, Column: board.ColumnReady, Priority: board.PriorityP1},
				"b-0002": {ID: "b-0002", Title: "blocked", Swimlane: board.SwimlaneDashboard, Column: board.ColumnReady, Priority: board.PriorityP1, Blockers: []string{"wait"}},
			},
		})
		if err != nil {
			t.Fatalf("marshal board snapshot: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, board.SnapshotFilename), bBytes, 0o600); err != nil {
			t.Fatalf("write board snapshot: %v", err)
		}

		// Start queue: 1 valid entry.
		qDir := startqueue.Dir(dir)
		if err := os.MkdirAll(qDir, 0o700); err != nil {
			t.Fatalf("mkdir startqueue: %v", err)
		}
		entry := startqueue.Entry{ID: "sq-1", Buckets: []string{"default"}}
		eBytes, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("marshal startqueue entry: %v", err)
		}
		if err := os.WriteFile(filepath.Join(qDir, "sq-1.json"), eBytes, 0o600); err != nil {
			t.Fatalf("write startqueue entry: %v", err)
		}

		// Merge queue: 1 queued item + 1 merged item (excluded).
		mqDir := filepath.Join(dir, "merge-queue")
		if err := os.MkdirAll(mqDir, 0o700); err != nil {
			t.Fatalf("mkdir merge-queue: %v", err)
		}
		items := []merge.Item{
			{ID: "m-1", Status: merge.StatusQueued},
			{ID: "m-2", Status: merge.StatusMerged},
		}
		mBytes, err := json.Marshal(items)
		if err != nil {
			t.Fatalf("marshal merge-queue: %v", err)
		}
		if err := os.WriteFile(filepath.Join(mqDir, "repo.json"), mBytes, 0o600); err != nil {
			t.Fatalf("write merge-queue: %v", err)
		}

		col := newTestCollector(t, func(o *CollectorOptions) {
			o.StateDir = dir
			o.Now = func() time.Time { return now }
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Pending.State != StateOK {
			t.Fatalf("pending.state = %q, want %q (errors=%v)", snap.Pending.State, StateOK, snap.Pending.Errors)
		}
		if snap.Pending.BoardReady != 1 || snap.Pending.QueuedStarts != 1 || snap.Pending.QueuedMerges != 1 || snap.Pending.Total != 3 {
			t.Fatalf("pending = %+v, want board=1 starts=1 merges=1 total=3", snap.Pending)
		}
		if snap.Pending.Reason != "board:1,starts:1,merges:1" {
			t.Fatalf("pending.reason = %q, want %q", snap.Pending.Reason, "board:1,starts:1,merges:1")
		}
	})

	t.Run("corrupt store reports unknown with errors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		qDir := startqueue.Dir(dir)
		if err := os.MkdirAll(qDir, 0o700); err != nil {
			t.Fatalf("mkdir startqueue: %v", err)
		}
		if err := os.WriteFile(filepath.Join(qDir, "bad.json"), []byte("{not-json"), 0o600); err != nil {
			t.Fatalf("write bad startqueue entry: %v", err)
		}
		col := newTestCollector(t, func(o *CollectorOptions) {
			o.StateDir = dir
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.Pending.State != StateUnknown {
			t.Fatalf("pending.state = %q, want %q", snap.Pending.State, StateUnknown)
		}
		if len(snap.Pending.Errors) == 0 {
			t.Fatalf("pending.errors = empty, want parse error")
		}
	})
}

func TestCollectStationHeartbeatStates(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	t.Run("absent", func(t *testing.T) {
		t.Parallel()
		col := newTestCollector(t, func(o *CollectorOptions) {
			o.Now = func() time.Time { return now }
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.StationHeartbeat.Service != "station" || snap.StationHeartbeat.State != StateAbsent {
			t.Fatalf("station_heartbeat = %+v, want service=station state=absent", snap.StationHeartbeat)
		}
	})

	t.Run("ok", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := servicehb.RecordHeartbeat(dir, "station", now.Add(-15*time.Second)); err != nil {
			t.Fatalf("RecordHeartbeat: %v", err)
		}
		col := newTestCollector(t, func(o *CollectorOptions) {
			o.StateDir = dir
			o.Now = func() time.Time { return now }
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.StationHeartbeat.State != StateOK {
			t.Fatalf("station_heartbeat = %+v, want state=ok", snap.StationHeartbeat)
		}
		if snap.StationHeartbeat.AgeMs != 15000 {
			t.Fatalf("station_heartbeat.age_ms = %d, want 15000", snap.StationHeartbeat.AgeMs)
		}
		if snap.StationHeartbeat.UpdatedAt == nil {
			t.Fatalf("station_heartbeat.updated_at = nil, want timestamp")
		}
	})

	t.Run("stale", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := servicehb.RecordHeartbeat(dir, "station", now.Add(-3*time.Minute)); err != nil {
			t.Fatalf("RecordHeartbeat: %v", err)
		}
		col := newTestCollector(t, func(o *CollectorOptions) {
			o.StateDir = dir
			o.Now = func() time.Time { return now }
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.StationHeartbeat.State != StateStale {
			t.Fatalf("station_heartbeat = %+v, want state=stale", snap.StationHeartbeat)
		}
		if snap.StationHeartbeat.AgeMs != 180000 {
			t.Fatalf("station_heartbeat.age_ms = %d, want 180000", snap.StationHeartbeat.AgeMs)
		}
	})

	t.Run("unknown on corrupt file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		hbPath, err := servicehb.Path(dir, "station")
		if err != nil {
			t.Fatalf("servicehb.Path: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(hbPath), 0o700); err != nil {
			t.Fatalf("mkdir heartbeats: %v", err)
		}
		if err := os.WriteFile(hbPath, []byte("{corrupt"), 0o600); err != nil {
			t.Fatalf("write corrupt heartbeat: %v", err)
		}
		col := newTestCollector(t, func(o *CollectorOptions) {
			o.StateDir = dir
			o.Now = func() time.Time { return now }
		})
		snap, err := col.Collect(context.Background())
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if snap.StationHeartbeat.State != StateUnknown {
			t.Fatalf("station_heartbeat = %+v, want state=unknown", snap.StationHeartbeat)
		}
		if snap.StationHeartbeat.Detail == "" {
			t.Fatalf("station_heartbeat.detail = empty, want parse error")
		}
	})
}

func TestCanonicalHashIgnoresHeartbeatAgeTick(t *testing.T) {
	t.Parallel()
	base := DashboardSnapshot{
		SchemaVersion: SchemaVersion,
		StationHeartbeat: ServiceHeartbeatView{
			Service: "station",
			State:   StateOK,
			AgeMs:   1000,
		},
	}
	later := base
	later.StationHeartbeat.AgeMs = 5000

	h1, err := base.CanonicalHash()
	if err != nil {
		t.Fatalf("CanonicalHash base: %v", err)
	}
	h2, err := later.CanonicalHash()
	if err != nil {
		t.Fatalf("CanonicalHash later: %v", err)
	}
	if h1 != h2 {
		t.Fatalf("CanonicalHash changed on AgeMs tick: %s != %s", h1, h2)
	}

	stale := base
	stale.StationHeartbeat.State = StateStale
	h3, err := stale.CanonicalHash()
	if err != nil {
		t.Fatalf("CanonicalHash stale: %v", err)
	}
	if h1 == h3 {
		t.Fatalf("CanonicalHash did not change on State transition")
	}
}

func TestRedactSnapshotPendingAndHeartbeat(t *testing.T) {
	t.Parallel()
	const tok = "secret-session-token-1234"
	snap := &DashboardSnapshot{
		Pending: PendingView{
			State:  StateUnknown,
			Reason: "Bearer supersecretvalue12345",
			Errors: []string{"token=" + tok},
		},
		StationHeartbeat: ServiceHeartbeatView{
			Service: "station",
			State:   StateUnknown,
			Detail:  "failed with " + tok,
		},
	}
	RedactSnapshot(snap, tok)
	if strings.Contains(snap.Pending.Reason, "supersecretvalue12345") {
		t.Fatalf("Pending.Reason leaked bearer token: %q", snap.Pending.Reason)
	}
	if strings.Contains(snap.Pending.Errors[0], tok) {
		t.Fatalf("Pending.Errors leaked session token: %q", snap.Pending.Errors[0])
	}
	if strings.Contains(snap.StationHeartbeat.Detail, tok) {
		t.Fatalf("StationHeartbeat.Detail leaked session token: %q", snap.StationHeartbeat.Detail)
	}
}
