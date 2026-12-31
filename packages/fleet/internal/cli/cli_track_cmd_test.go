package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTrackFixture(t *testing.T, xdgState string, lines []string) string {
	t.Helper()
	dir := filepath.Join(xdgState, "herdr-fleet")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	trackPath := filepath.Join(dir, "track.jsonl")
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	if err := os.WriteFile(trackPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", trackPath, err)
	}
	return trackPath
}

func TestTrack_Help(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"-h", "--help"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
				"XDG_STATE_HOME": t.TempDir(),
			}, nil)
			rc := Run(context.Background(), []string{"track", flag}, deps)
			if rc != 0 {
				t.Fatalf("track %s rc=%d, stderr=%s", flag, rc, stderr.String())
			}
			out := stdout.String()
			if !strings.HasPrefix(out, "usage: fleet track") {
				t.Fatalf("expected usage header, got %q", out)
			}
			if !strings.Contains(out, "--lineage") || !strings.Contains(out, "--event") || !strings.Contains(out, "--limit") || !strings.Contains(out, "--json") {
				t.Fatalf("help missing expected flags: %q", out)
			}
		})
	}
}

func TestTrack_AbsentFile(t *testing.T) {
	t.Parallel()
	t.Run("text", func(t *testing.T) {
		t.Parallel()
		xdgState := t.TempDir()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track"}, deps)
		if rc != 0 {
			t.Fatalf("track rc=%d, stderr=%s", rc, stderr.String())
		}
		if !strings.Contains(stdout.String(), "absent") {
			t.Fatalf("expected absent indicator, got %q", stdout.String())
		}
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		xdgState := t.TempDir()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("track --json rc=%d, stderr=%s", rc, stderr.String())
		}
		var out trackQueryOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal json: %v (raw=%q)", err, stdout.String())
		}
		if !out.Absent {
			t.Fatalf("expected absent=true, got %+v", out)
		}
		if out.Events == nil || len(out.Events) != 0 {
			t.Fatalf("expected empty non-nil events slice, got %#v", out.Events)
		}
		if out.Total != 0 {
			t.Fatalf("expected total=0, got %d", out.Total)
		}
	})
}

func TestTrack_EmptyFile(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	writeTrackFixture(t, xdgState, nil)

	deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
		"XDG_STATE_HOME": xdgState,
	}, nil)
	rc := Run(context.Background(), []string{"track", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("track --json rc=%d, stderr=%s", rc, stderr.String())
	}
	var out trackQueryOutput
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal json: %v (raw=%q)", err, stdout.String())
	}
	if out.Absent {
		t.Fatalf("expected absent=false for empty existing file")
	}
	if out.Events == nil || len(out.Events) != 0 || out.Total != 0 {
		t.Fatalf("expected empty result, got %+v", out)
	}
}

func TestTrack_FilterAndNewestFirstOrder(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	writeTrackFixture(t, xdgState, []string{
		`{"ts":"2026-12-31T10:00:00Z","event":"start","lineage":"lin-a","target":"fl1-coder-1","addr":"t1","lane":"fleet-coder"}`,
		`{"ts":"2026-12-31T10:01:00Z","event":"start","lineage":"lin-b","target":"fl1-coder-2","addr":"t2","lane":"fleet-coder"}`,
		`{"ts":"2026-12-31T10:02:00Z","event":"report","lineage":"lin-a","addr":"t1","kind":"done"}`,
		`{"ts":"2026-12-31T10:03:00Z","event":"end","lineage":"lin-a","addr":"t1"}`,
		`{"ts":"2026-12-31T10:04:00Z","event":"end","lineage":"lin-b","addr":"t2"}`,
	})

	t.Run("filter lineage json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--lineage", "lin-a", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
		}
		var out trackQueryOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if out.Total != 3 || len(out.Events) != 3 {
			t.Fatalf("got total=%d len=%d, want 3", out.Total, len(out.Events))
		}
		// Newest first.
		wantEvents := []string{"end", "report", "start"}
		for i, want := range wantEvents {
			if out.Events[i].Event != want || out.Events[i].Lineage != "lin-a" {
				t.Fatalf("events[%d] = %+v, want event=%q lineage=lin-a", i, out.Events[i], want)
			}
		}
	})

	t.Run("filter event and lineage combined", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--lineage=lin-a", "--event=report", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
		}
		var out trackQueryOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if out.Total != 1 || len(out.Events) != 1 || out.Events[0].Kind != "done" {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("filter event text", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--event", "end"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
		}
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d lines, want 2: %q", len(lines), stdout.String())
		}
		if !strings.Contains(lines[0], "lin-b") || !strings.Contains(lines[1], "lin-a") {
			t.Fatalf("expected newest-first lin-b then lin-a, got %q", stdout.String())
		}
	})
}

func TestTrack_LimitAndValidation(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	lines := make([]string, 0, 25)
	for i := 1; i <= 25; i++ {
		lines = append(lines, fmt.Sprintf(`{"ts":"2026-12-31T10:%02d:00Z","event":"report","lineage":"lin-seq","addr":"t%d"}`, i, i))
	}
	writeTrackFixture(t, xdgState, lines)

	t.Run("default limit 20 newest first", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
		}
		var out trackQueryOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(out.Events) != 20 || out.Total != 25 || out.Truncated != 5 {
			t.Fatalf("got len=%d total=%d truncated=%d, want 20/25/5", len(out.Events), out.Total, out.Truncated)
		}
		if out.Events[0].Addr != "t25" || out.Events[19].Addr != "t6" {
			t.Fatalf("got first=%s last=%s, want t25/t6", out.Events[0].Addr, out.Events[19].Addr)
		}
	})

	t.Run("custom limit text footer", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--limit", "3"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
		}
		outStr := stdout.String()
		if !strings.Contains(outStr, "showing 3 of 25 newest-first") {
			t.Fatalf("expected truncation footer, got %q", outStr)
		}
	})

	t.Run("limit 0 returns all", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": xdgState,
		}, nil)
		rc := Run(context.Background(), []string{"track", "--limit=0", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
		}
		var out trackQueryOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(out.Events) != 25 || out.Truncated != 0 {
			t.Fatalf("got len=%d truncated=%d, want 25/0", len(out.Events), out.Truncated)
		}
	})

	t.Run("invalid limit and unknown flag exit 2", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"track", "--limit", "-1"},
			{"track", "--limit=abc"},
			{"track", "--bogus"},
		} {
			deps, _, _ := testDeps(newMockHC(), map[string]string{
				"XDG_STATE_HOME": xdgState,
			}, nil)
			if rc := Run(context.Background(), args, deps); rc != 2 {
				t.Fatalf("args=%v rc=%d, want 2", args, rc)
			}
		}
	})
}

func TestTrack_SkipsMalformedLines(t *testing.T) {
	t.Parallel()
	xdgState := t.TempDir()
	writeTrackFixture(t, xdgState, []string{
		`{"ts":"2026-12-31T10:00:00Z","event":"start","lineage":"lin-ok","addr":"t1"}`,
		`{not valid json`,
		``,
		`{"ts":"2026-12-31T10:01:00Z","event":"end","lineage":"lin-ok","addr":"t1"}`,
	})
	deps, stdout, stderr := testDeps(newMockHC(), map[string]string{
		"XDG_STATE_HOME": xdgState,
	}, nil)
	rc := Run(context.Background(), []string{"track", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("rc=%d, stderr=%s", rc, stderr.String())
	}
	var out trackQueryOutput
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Events) != 2 {
		t.Fatalf("got %d events, want 2", len(out.Events))
	}
	if !strings.Contains(stderr.String(), "skipped 1 malformed line") {
		t.Fatalf("expected malformed warning on stderr, got %q", stderr.String())
	}
}
