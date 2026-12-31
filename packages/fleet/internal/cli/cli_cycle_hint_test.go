package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
)

func TestCycleBriefHint_IncludesTitleStatusAndLastReport(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	deps, _, _ := testDeps(newMockHC(), map[string]string{"XDG_STATE_HOME": stateHome}, nil)
	stateDir := config.StateDir(deps.Getenv)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	records := []trackRecord{
		{Event: "report", Lineage: "lin-other", Status: "failed", Kind: "status"},
		{Event: "report", Lineage: "lin-hint", Status: "progress", Kind: "status"},
		{Event: "cycle", Lineage: "lin-hint", Status: "ok", Kind: "auto"},
		{Event: "report", Lineage: "lin-hint", Status: "blocked", Kind: "ask"},
	}
	var buf strings.Builder
	for _, rec := range records {
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(stateDir, "track.jsonl"), []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	target := &hc.Terminal{
		Address: "t42",
		Status: &hc.Status{
			State: "working",
			Title: "  fix auth   retry loop \n with backoff  ",
		},
		Labels: map[string]string{
			"fleet.status": "verifying",
		},
	}

	brief := buildCycleBriefWithTarget(context.Background(), "lin-hint", "", "", target, nil, 0, deps)
	want := "Recent task/status hint: title: fix auth retry loop with backoff; status: verifying; last report: blocked (ask)"
	if !strings.Contains(brief, want) {
		t.Fatalf("brief missing expected hint line:\nwant: %q\ngot:  %q", want, brief)
	}
	if strings.Contains(brief, "lin-other") || strings.Contains(brief, "failed") || strings.Contains(brief, "progress") {
		t.Fatalf("brief leaked stale or foreign report hint: %q", brief)
	}
}

func TestCycleBriefHint_RedactsSecrets(t *testing.T) {
	// Not parallel: uses t.Setenv for deterministic credential-shaped env value.
	const envName = "FLEET_CYCLE_HINT_API_TOKEN"
	const secretVal = "sk-hint-secret-value-1234567890"
	t.Setenv(envName, secretVal)

	stateHome := t.TempDir()
	deps, _, _ := testDeps(newMockHC(), map[string]string{"XDG_STATE_HOME": stateHome}, nil)

	target := &hc.Terminal{
		Address: "t43",
		Status: &hc.Status{
			State: "working",
			Title: "debug with " + secretVal + " and $" + envName,
		},
		Labels: map[string]string{
			"fleet.status": "token=" + secretVal,
		},
	}

	brief := buildCycleBriefWithTarget(context.Background(), "lin-secret", "", "", target, nil, 0, deps)
	if strings.Contains(brief, secretVal) {
		t.Fatalf("cycle brief leaked secret value: %q", brief)
	}
	for _, want := range []string{
		"Recent task/status hint:",
		"[REDACTED:" + envName + "]",
		"[REDACTED-ENV-REF:" + envName + "]",
	} {
		if !strings.Contains(brief, want) {
			t.Fatalf("cycle brief missing %q: %q", want, brief)
		}
	}
}

func TestCycleBriefHint_TruncatesToBound(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	deps, _, _ := testDeps(newMockHC(), map[string]string{"XDG_STATE_HOME": stateHome}, nil)

	longTitle := strings.Repeat("é", maxCycleHintBytes)
	target := &hc.Terminal{
		Address: "t44",
		Status: &hc.Status{
			State: "working",
			Title: longTitle,
		},
	}

	brief := buildCycleBriefWithTarget(context.Background(), "lin-bound", "", "", target, nil, 0, deps)
	var hintLine string
	for _, line := range strings.Split(brief, "\n") {
		if strings.HasPrefix(line, "Recent task/status hint: ") {
			hintLine = strings.TrimPrefix(line, "Recent task/status hint: ")
			break
		}
	}
	if hintLine == "" {
		t.Fatalf("missing hint line in brief: %q", brief)
	}
	if len(hintLine) > maxCycleHintBytes {
		t.Fatalf("hint length = %d, want <= %d: %q", len(hintLine), maxCycleHintBytes, hintLine)
	}
	if !strings.HasSuffix(hintLine, "...") {
		t.Fatalf("truncated hint should end with ellipsis, got %q", hintLine)
	}
	if !utf8.ValidString(hintLine) {
		t.Fatalf("truncated hint is not valid UTF-8: %q", hintLine)
	}
}

func TestCycleBriefHint_AbsentOmittedCleanly(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		target *hc.Terminal
	}{
		{name: "nil target", target: nil},
		{name: "bare idle status", target: &hc.Terminal{Address: "t45", Status: &hc.Status{State: "idle"}}},
		{name: "whitespace title and status", target: &hc.Terminal{Address: "t46", Status: &hc.Status{State: "done", Title: "   \n\t  "}, Labels: map[string]string{"fleet.status": "  "}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateHome := t.TempDir()
			deps, _, _ := testDeps(newMockHC(), map[string]string{"XDG_STATE_HOME": stateHome}, nil)

			brief := buildCycleBriefWithTarget(context.Background(), "lin-absent", "", "", tc.target, nil, 0, deps)
			if strings.Contains(brief, "Recent task/status hint") {
				t.Fatalf("expected absent hint to be omitted cleanly, got %q", brief)
			}
		})
	}
}
