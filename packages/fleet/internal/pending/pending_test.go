package pending

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeRaw(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestScan_EmptyAndAbsentStateDir(t *testing.T) {
	t.Run("absent directory returns zero without errors", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		got := Scan(missing)
		if got.BoardReady != 0 || got.QueuedStarts != 0 || got.QueuedMerges != 0 || got.Total != 0 {
			t.Fatalf("unexpected counts for absent dir: %+v", got)
		}
		if got.Reason != "" {
			t.Fatalf("expected empty Reason, got %q", got.Reason)
		}
		if len(got.Errors) != 0 {
			t.Fatalf("expected no errors, got %v", got.Errors)
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("Scan must not create absent stateDir, stat err=%v", err)
		}
	})

	t.Run("empty directory returns zero without errors", func(t *testing.T) {
		dir := t.TempDir()
		got := Scan(dir)
		if got.BoardReady != 0 || got.QueuedStarts != 0 || got.QueuedMerges != 0 || got.Total != 0 {
			t.Fatalf("unexpected counts for empty dir: %+v", got)
		}
		if got.Reason != "" {
			t.Fatalf("expected empty Reason, got %q", got.Reason)
		}
		if len(got.Errors) != 0 {
			t.Fatalf("expected no errors, got %v", got.Errors)
		}
	})

	t.Run("blank stateDir string records error", func(t *testing.T) {
		got := Scan("   ")
		if got.Total != 0 {
			t.Fatalf("expected zero Total, got %d", got.Total)
		}
		if len(got.Errors) != 1 {
			t.Fatalf("expected 1 error, got %v", got.Errors)
		}
	})
}

func TestScan_CombinedCountsAcrossAllStores(t *testing.T) {
	dir := t.TempDir()

	// Board: 2 ready+unblocked, 1 ready with blocker, 1 ready with unmet dep, 1 done, 1 backlog.
	writeJSON(t, filepath.Join(dir, board.SnapshotFilename), board.Snapshot{
		SchemaVersion: board.SchemaVersion,
		Cards: map[string]board.Card{
			"b-done": {
				ID:     "b-done",
				Column: board.ColumnDone,
			},
			"b-ready-1": {
				ID:     "b-ready-1",
				Column: board.ColumnReady,
			},
			"b-ready-2": {
				ID:        "b-ready-2",
				Column:    board.ColumnReady,
				DependsOn: []string{"b-done"},
				Blockers:  []string{"  "},
			},
			"b-blocked": {
				ID:       "b-blocked",
				Column:   board.ColumnReady,
				Blockers: []string{"waiting on review"},
			},
			"b-unmet-dep": {
				ID:        "b-unmet-dep",
				Column:    board.ColumnReady,
				DependsOn: []string{"b-backlog"},
			},
			"b-backlog": {
				ID:     "b-backlog",
				Column: board.ColumnBacklog,
			},
		},
	})

	// Start queue: 2 valid entries, 1 hidden temp file, 1 non-json file, 1 file inside corrupt/.
	qDir := startqueue.Dir(dir)
	writeJSON(t, filepath.Join(qDir, "0001-q-1.json"), startqueue.Entry{
		ID:      "q-1",
		Seq:     1,
		Buckets: []string{"local_tabs:root"},
	})
	writeJSON(t, filepath.Join(qDir, "0002-q-2.json"), startqueue.Entry{
		ID:      "q-2",
		Seq:     2,
		Buckets: []string{"children:lin-1"},
	})
	writeRaw(t, filepath.Join(qDir, ".tmp-hidden.json"), "{invalid")
	writeRaw(t, filepath.Join(qDir, "README.txt"), "ignore me")
	writeRaw(t, filepath.Join(qDir, startqueue.CorruptSubdir, "bad.json"), "{corrupt")

	// Merge queue: across 2 repo files -> 2 queued + 1 merging counted; merged/conflicted/failed ignored.
	mqDir := filepath.Join(dir, "merge-queue")
	writeJSON(t, filepath.Join(mqDir, "repo-a.json"), []merge.Item{
		{ID: "m-1", Status: merge.StatusQueued},
		{ID: "m-2", Status: merge.StatusMerging},
		{ID: "m-3", Status: merge.StatusMerged},
	})
	writeJSON(t, filepath.Join(mqDir, "repo-b.json"), []merge.Item{
		{ID: "m-4", Status: merge.StatusQueued},
		{ID: "m-5", Status: merge.StatusConflicted},
		{ID: "m-6", Status: merge.StatusFailed},
	})
	writeRaw(t, filepath.Join(mqDir, "repo-empty.json"), "   \n")
	writeRaw(t, filepath.Join(mqDir, "repo-a.lock"), "")

	got := Scan(dir)
	if got.BoardReady != 2 {
		t.Errorf("BoardReady = %d, want 2", got.BoardReady)
	}
	if got.QueuedStarts != 2 {
		t.Errorf("QueuedStarts = %d, want 2", got.QueuedStarts)
	}
	if got.QueuedMerges != 3 {
		t.Errorf("QueuedMerges = %d, want 3", got.QueuedMerges)
	}
	if got.Total != 7 {
		t.Errorf("Total = %d, want 7", got.Total)
	}
	if got.Reason != "board:2,starts:2,merges:3" {
		t.Errorf("Reason = %q, want %q", got.Reason, "board:2,starts:2,merges:3")
	}
	if len(got.Errors) != 0 {
		t.Errorf("expected no errors, got %v", got.Errors)
	}
}

func TestScan_CorruptFilesReportedWithoutMutation(t *testing.T) {
	dir := t.TempDir()

	// Corrupt board.json.
	boardPath := filepath.Join(dir, board.SnapshotFilename)
	writeRaw(t, boardPath, "{not-json")

	// Start queue: 1 valid, 1 corrupt JSON, 1 invalid (missing buckets).
	qDir := startqueue.Dir(dir)
	writeJSON(t, filepath.Join(qDir, "0001-ok.json"), startqueue.Entry{
		ID:      "q-ok",
		Seq:     1,
		Buckets: []string{"local_tabs:root"},
	})
	badStartPath := filepath.Join(qDir, "0002-bad.json")
	writeRaw(t, badStartPath, "{bad-start")
	writeJSON(t, filepath.Join(qDir, "0003-empty-buckets.json"), startqueue.Entry{
		ID: "q-no-buckets",
	})

	// Merge queue: 1 valid, 1 corrupt JSON.
	mqDir := filepath.Join(dir, "merge-queue")
	writeJSON(t, filepath.Join(mqDir, "aaa-ok.json"), []merge.Item{
		{ID: "m-1", Status: merge.StatusQueued},
	})
	badMergePath := filepath.Join(mqDir, "bbb-bad.json")
	writeRaw(t, badMergePath, "[not-json")

	got := Scan(dir)
	if got.BoardReady != 0 {
		t.Errorf("BoardReady = %d, want 0", got.BoardReady)
	}
	if got.QueuedStarts != 1 {
		t.Errorf("QueuedStarts = %d, want 1", got.QueuedStarts)
	}
	if got.QueuedMerges != 1 {
		t.Errorf("QueuedMerges = %d, want 1", got.QueuedMerges)
	}
	if got.Total != 2 {
		t.Errorf("Total = %d, want 2", got.Total)
	}
	if got.Reason != "starts:1,merges:1" {
		t.Errorf("Reason = %q, want %q", got.Reason, "starts:1,merges:1")
	}

	if len(got.Errors) != 4 {
		t.Fatalf("expected 4 errors (board, bad start, invalid start, bad merge), got %d: %v", len(got.Errors), got.Errors)
	}
	for _, want := range []string{"board:", "0002-bad.json", "0003-empty-buckets.json", "bbb-bad.json"} {
		found := false
		for _, e := range got.Errors {
			if strings.Contains(e, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected error mentioning %q in %v", want, got.Errors)
		}
	}

	// Verify read-only: corrupt startqueue file must NOT have been quarantined or removed.
	if _, err := os.Stat(badStartPath); err != nil {
		t.Errorf("corrupt startqueue file must remain untouched, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(qDir, startqueue.CorruptSubdir)); !os.IsNotExist(err) {
		t.Errorf("Scan must not create corrupt/ subdir, stat err=%v", err)
	}
	if _, err := os.Stat(badMergePath); err != nil {
		t.Errorf("corrupt merge-queue file must remain untouched, stat err=%v", err)
	}
}

func TestFormatReason_DeterministicOrder(t *testing.T) {
	tests := []struct {
		name   string
		board  int
		starts int
		merges int
		want   string
	}{
		{name: "all zero", want: ""},
		{name: "board only", board: 3, want: "board:3"},
		{name: "starts only", starts: 1, want: "starts:1"},
		{name: "merges only", merges: 2, want: "merges:2"},
		{name: "board and merges", board: 1, merges: 4, want: "board:1,merges:4"},
		{name: "all three", board: 2, starts: 5, merges: 1, want: "board:2,starts:5,merges:1"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatReason(tc.board, tc.starts, tc.merges); got != tc.want {
				t.Errorf("formatReason(%d,%d,%d) = %q, want %q", tc.board, tc.starts, tc.merges, got, tc.want)
			}
		})
	}
}
