package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClose_AppendsTrackRecord(t *testing.T) {
	t.Parallel()

	xdgState := t.TempDir()
	mock := newMockHC()
	mock.lsJSON = `{"terminals":[{"address":"t42","name":"fl1-coder-7","state":"live"}]}`
	mock.getByID["t42"] = `{"address":"t42","name":"fl1-coder-7","labels":{"fleet":"1","fleet.lineage":"lin-track-42","fleet.gen":"1","fleet.lane":"fleet-coder"}}`

	deps, _, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": xdgState,
	}, map[string]bool{"hc": true})

	if rc := Run(context.Background(), []string{"close", "t42"}, deps); rc != 0 {
		t.Fatalf("close rc=%d, stderr=%s", rc, stderr.String())
	}

	trackPath := filepath.Join(xdgState, "herdr-fleet", "track.jsonl")
	data, err := os.ReadFile(trackPath)
	if err != nil {
		t.Fatalf("expected track.jsonl at %s: %v", trackPath, err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("track.jsonl lines = %d, want 1 (%q)", len(lines), string(data))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal track line %q: %v", lines[0], err)
	}
	if rec["event"] != "end" {
		t.Fatalf("event = %v, want %q", rec["event"], "end")
	}
	if rec["lineage"] != "lin-track-42" {
		t.Fatalf("lineage = %v, want %q", rec["lineage"], "lin-track-42")
	}
	if rec["addr"] != "t42" {
		t.Fatalf("addr = %v, want %q", rec["addr"], "t42")
	}
	if ts, _ := rec["ts"].(string); ts == "" {
		t.Fatalf("expected non-empty ts in track record: %v", rec)
	}
}
