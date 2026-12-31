package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readTrackRecords(t *testing.T, xdgState string) []map[string]any {
	t.Helper()
	trackPath := filepath.Join(xdgState, "herdr-fleet", "track.jsonl")
	data, err := os.ReadFile(trackPath)
	if err != nil {
		t.Fatalf("read track.jsonl at %s: %v", trackPath, err)
	}
	rawLines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(rawLines) == 1 && rawLines[0] == "" {
		return nil
	}
	out := make([]map[string]any, 0, len(rawLines))
	for i, line := range rawLines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal track line %d (%q): %v", i, line, err)
		}
		out = append(out, rec)
	}
	return out
}

func TestNew_AppendsStartTrackRecord(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")
	mock := newMockHC()

	deps, _, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME":     xdgState,
		"HERDR_FLEET_CONFIG": emptyCfg,
	}, map[string]bool{"hc": true, "claude": true})

	rc := Run(context.Background(), []string{
		"new", "--name", "fl1-coder-9", "--role", "coder",
		"--harness", "claude", "--model", "sonnet",
		"--lineage", "lin-start-9",
		"--", "implement track start event",
	}, deps)
	if rc != 0 {
		t.Fatalf("new rc=%d, stderr=%s", rc, stderr.String())
	}

	recs := readTrackRecords(t, xdgState)
	if len(recs) != 1 {
		t.Fatalf("track records = %d, want 1 (%v)", len(recs), recs)
	}
	rec := recs[0]
	if rec["event"] != "start" {
		t.Fatalf("event = %v, want %q", rec["event"], "start")
	}
	if rec["lineage"] != "lin-start-9" {
		t.Fatalf("lineage = %v, want %q", rec["lineage"], "lin-start-9")
	}
	if rec["target"] != "fl1-coder-9" {
		t.Fatalf("target = %v, want %q", rec["target"], "fl1-coder-9")
	}
	if rec["lane"] != "fleet-coder" {
		t.Fatalf("lane = %v, want %q", rec["lane"], "fleet-coder")
	}
	if rec["harness"] != "claude" {
		t.Fatalf("harness = %v, want %q", rec["harness"], "claude")
	}
	if rec["model"] != "sonnet" {
		t.Fatalf("model = %v, want %q", rec["model"], "sonnet")
	}
	if addr, _ := rec["addr"].(string); addr == "" {
		t.Fatalf("expected non-empty addr: %v", rec)
	}
	if ts, _ := rec["ts"].(string); ts == "" {
		t.Fatalf("expected non-empty ts: %v", rec)
	}
}

func TestReport_AppendsReportTrackRecord(t *testing.T) {
	t.Parallel()
	cases := []struct {
		verb     string
		wantKind string
	}{
		{"progress", "status"},
		{"blocked", "ask"},
		{"done", "done"},
		{"failed", "status"},
	}

	for _, tc := range cases {
		t.Run(tc.verb, func(t *testing.T) {
			t.Parallel()
			xdgState := t.TempDir()
			mock := newMockHC()
			mock.getByID["t7"] = `{"address":"t7","name":"fl1-coder-7","parent":"t1","labels":{"fleet.lineage":"lin-rep-7","fleet.gen":"1","fleet.lane":"fleet-coder"}}`

			deps, _, stderr := testDeps(mock, map[string]string{
				"XDG_STATE_HOME": xdgState,
				"HC_TERMINAL_ID": "t7",
			}, map[string]bool{"hc": true})

			rc := Run(context.Background(), []string{"report", tc.verb, "unit test payload"}, deps)
			if rc != 0 {
				t.Fatalf("report %s rc=%d, stderr=%s", tc.verb, rc, stderr.String())
			}

			recs := readTrackRecords(t, xdgState)
			if len(recs) != 1 {
				t.Fatalf("track records = %d, want 1 (%v)", len(recs), recs)
			}
			rec := recs[0]
			if rec["event"] != "report" {
				t.Fatalf("event = %v, want %q", rec["event"], "report")
			}
			if rec["lineage"] != "lin-rep-7" {
				t.Fatalf("lineage = %v, want %q", rec["lineage"], "lin-rep-7")
			}
			if rec["addr"] != "t7" {
				t.Fatalf("addr = %v, want %q", rec["addr"], "t7")
			}
			if rec["parent"] != "t1" {
				t.Fatalf("parent = %v, want %q", rec["parent"], "t1")
			}
			if rec["status"] != tc.verb {
				t.Fatalf("status = %v, want %q", rec["status"], tc.verb)
			}
			if rec["kind"] != tc.wantKind {
				t.Fatalf("kind = %v, want %q", rec["kind"], tc.wantKind)
			}
			if ts, _ := rec["ts"].(string); ts == "" {
				t.Fatalf("expected non-empty ts: %v", rec)
			}
		})
	}
}

func TestReport_LineageQueuedAppendsTrackRecord(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	mock := newMockHC()
	mock.lsJSON = `{"terminals":[]}`
	mock.getByID["t8"] = `{"address":"t8","name":"fl1-coder-8","labels":{"fleet.lineage":"lin-rep-8","fleet.parent_lineage":"lin-parent-1","fleet.lifecycle":"independent"}}`

	deps, _, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": xdgState,
		"HC_TERMINAL_ID": "t8",
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{"report", "blocked", "waiting on review"}, deps)
	if rc != 0 {
		t.Fatalf("report blocked (queued) rc=%d, stderr=%s", rc, stderr.String())
	}

	recs := readTrackRecords(t, xdgState)
	if len(recs) != 1 {
		t.Fatalf("track records = %d, want 1 (%v)", len(recs), recs)
	}
	rec := recs[0]
	if rec["event"] != "report" || rec["parent"] != "lin-parent-1" || rec["status"] != "blocked" || rec["kind"] != "ask" {
		t.Fatalf("unexpected track record: %v", rec)
	}
}

func TestAppendTrackEvent_NonFatalOnWriteFailure(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	// Create a directory where track.jsonl should live so AppendTrack fails.
	badTrackPath := filepath.Join(xdgState, "herdr-fleet", "track.jsonl")
	if err := os.MkdirAll(badTrackPath, 0o755); err != nil {
		t.Fatalf("mkdir track.jsonl: %v", err)
	}
	mock := newMockHC()
	mock.getByID["t9"] = `{"address":"t9","name":"fl1-coder-9","parent":"t1","labels":{"fleet.lineage":"lin-rep-9"}}`

	deps, _, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": xdgState,
		"HC_TERMINAL_ID": "t9",
	}, map[string]bool{"hc": true})

	if rc := Run(context.Background(), []string{"report", "done", "ok"}, deps); rc != 0 {
		t.Fatalf("expected non-fatal track failure to still exit 0, got %d stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "warning: append track:") {
		t.Fatalf("expected warning on stderr, got %q", stderr.String())
	}
}

func TestAppendTrackEvent_RedactsSecrets(t *testing.T) {
	const secretVal = "supersecrettrackvalue123"
	t.Setenv("FLEET_TRACK_TEST_SECRET", secretVal)

	xdgState := t.TempDir()
	mock := newMockHC()
	deps, _, _ := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": xdgState,
	}, map[string]bool{"hc": true})

	appendTrackEvent(deps, "test", trackRecord{
		Event:   "report",
		Lineage: "lin-" + secretVal,
		Status:  "done",
		Kind:    "done",
	})

	trackPath := filepath.Join(xdgState, "herdr-fleet", "track.jsonl")
	raw, err := os.ReadFile(trackPath)
	if err != nil {
		t.Fatalf("read track.jsonl: %v", err)
	}
	if strings.Contains(string(raw), secretVal) {
		t.Fatalf("track.jsonl leaked secret value: %s", string(raw))
	}
	if !strings.Contains(string(raw), "[REDACTED:FLEET_TRACK_TEST_SECRET]") {
		t.Fatalf("expected redacted placeholder in track.jsonl, got %s", string(raw))
	}
}

func TestTrackLifecycle_StartReportEnd(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")
	mock := newMockHC()

	deps, out, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME":     xdgState,
		"HERDR_FLEET_CONFIG": emptyCfg,
	}, map[string]bool{"hc": true, "claude": true})

	if rc := Run(context.Background(), []string{
		"new", "--name", "fl1-coder-11", "--role", "coder",
		"--harness", "claude", "--lineage", "lin-lc-11",
		"--json", "--", "lifecycle check",
	}, deps); rc != 0 {
		t.Fatalf("new rc=%d, stderr=%s", rc, stderr.String())
	}
	var spawned struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(out.Bytes(), &spawned); err != nil {
		t.Fatalf("unmarshal new json: %v (%s)", err, out.String())
	}
	addr := spawned.Address

	mock.lsJSON = `{"terminals":[{"address":"` + addr + `","name":"fl1-coder-11","state":"live"}]}`
	mock.getByID[addr] = `{"address":"` + addr + `","name":"fl1-coder-11","parent":"t1","labels":{"fleet":"1","fleet.lineage":"lin-lc-11","fleet.gen":"1","fleet.lane":"fleet-coder"}}`

	repDeps, _, repStderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": xdgState,
		"HC_TERMINAL_ID": addr,
	}, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"report", "done", "all green"}, repDeps); rc != 0 {
		t.Fatalf("report rc=%d, stderr=%s", rc, repStderr.String())
	}

	closeDeps, _, closeStderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": xdgState,
	}, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"close", addr}, closeDeps); rc != 0 {
		t.Fatalf("close rc=%d, stderr=%s", rc, closeStderr.String())
	}

	recs := readTrackRecords(t, xdgState)
	if len(recs) != 3 {
		t.Fatalf("track records = %d, want 3 (%v)", len(recs), recs)
	}
	wantEvents := []string{"start", "report", "end"}
	for i, want := range wantEvents {
		if recs[i]["event"] != want {
			t.Fatalf("record[%d].event = %v, want %q", i, recs[i]["event"], want)
		}
		if recs[i]["lineage"] != "lin-lc-11" {
			t.Fatalf("record[%d].lineage = %v, want %q", i, recs[i]["lineage"], "lin-lc-11")
		}
	}
}
