package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
)

type stubRunner struct {
	stdout string
	code   int
}

func (s stubRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
	return []byte(s.stdout), nil, s.code, nil
}

func TestParseOpenCodeFooter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		screen    string
		threshold int
		wantState string
		wantTok   int
		wantHas   bool
		wantCycle bool
	}{
		{
			name:      "below threshold K",
			screen:    "~/projects/dotfiles:main   18.0K (2%) · $0.00 · 98% cache",
			threshold: 150000,
			wantState: "ok",
			wantTok:   18000,
			wantHas:   true,
			wantCycle: false,
		},
		{
			name:      "above threshold K",
			screen:    "footer line\n152.3K (15%) · $0.12",
			threshold: 150000,
			wantState: "ok",
			wantTok:   152300,
			wantHas:   true,
			wantCycle: true,
		},
		{
			name:      "megabyte metric",
			screen:    "1.2M (60%)",
			threshold: 150000,
			wantState: "ok",
			wantTok:   1200000,
			wantHas:   true,
			wantCycle: true,
		},
		{
			name:      "plain integer metric",
			screen:    "850 (0%)",
			threshold: 150000,
			wantState: "ok",
			wantTok:   850,
			wantHas:   true,
			wantCycle: false,
		},
		{
			name:      "missing footer stays unknown",
			screen:    "plain shell output without footer",
			threshold: 150000,
			wantState: "unknown",
			wantTok:   0,
			wantHas:   false,
			wantCycle: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseOpenCodeFooter(tc.screen, Caps{Tokens: tc.threshold})
			if got.State != tc.wantState || got.Tokens != tc.wantTok || got.HasTokens != tc.wantHas || got.NeedsCycle != tc.wantCycle {
				t.Fatalf("got %+v, want state=%s tok=%d has=%v cycle=%v", got, tc.wantState, tc.wantTok, tc.wantHas, tc.wantCycle)
			}
		})
	}
}

func TestParseAgyStatus(t *testing.T) {
	t.Parallel()
	gotIdle := ParseAgyStatus("abc123  4096  idle  now", 150000)
	if gotIdle.State != "unknown" || gotIdle.HasTokens || gotIdle.Idle == nil || !*gotIdle.Idle {
		t.Fatalf("unexpected idle result: %+v", gotIdle)
	}
	gotActive := ParseAgyStatus("abc123  4096  active  now", 150000)
	if gotActive.State != "unknown" || gotActive.HasTokens || gotActive.Idle == nil || *gotActive.Idle {
		t.Fatalf("unexpected active result: %+v", gotActive)
	}
}

func TestProbe_DispatchesByHarness(t *testing.T) {
	t.Parallel()
	ocClient := hc.New(stubRunner{stdout: "18.0K (2%) · $0.00"})
	gotOC := Probe(context.Background(), ocClient, "t1", "oc", Caps{Tokens: 150000})
	if gotOC.State != "ok" || gotOC.Tokens != 18000 || gotOC.Harness != "opencode" {
		t.Fatalf("unexpected oc probe: %+v", gotOC)
	}

	gotAgy := Probe(context.Background(), ocClient, "t2", "agy", Caps{Tokens: 150000})
	if gotAgy.State != "unknown" || gotAgy.HasTokens || gotAgy.NeedsCycle {
		t.Fatalf("unexpected agy probe: %+v", gotAgy)
	}
}

func TestInferHarness(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		term hc.Terminal
		want string
	}{
		{
			name: "label wins over foreground and status",
			term: hc.Terminal{
				Labels:     map[string]string{"fleet.harness": "oc"},
				Foreground: &hc.Foreground{Name: "claude"},
				Status:     &hc.Status{App: "antigravity"},
			},
			want: "opencode",
		},
		{
			name: "foreground name when label missing",
			term: hc.Terminal{
				Foreground: &hc.Foreground{Name: "codex"},
				Status:     &hc.Status{App: "antigravity"},
			},
			want: "codex",
		},
		{
			name: "status app antigravity maps to agy",
			term: hc.Terminal{
				Status: &hc.Status{App: "antigravity"},
			},
			want: "agy",
		},
		{
			name: "foreground antigravity maps to agy",
			term: hc.Terminal{
				Foreground: &hc.Foreground{Name: "Antigravity"},
			},
			want: "agy",
		},
		{
			name: "empty returns empty",
			term: hc.Terminal{},
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := InferHarness(tc.term); got != tc.want {
				t.Fatalf("InferHarness() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseAgyTranscript(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	writeFile := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}

	normalPath := writeFile("normal.jsonl", strings.Join([]string{
		`{"type":"start","created_at":"2026-12-23T14:00:00Z"}`,
		`{"type":"turn","input_tokens":10000,"cache_read_tokens":20000}`,
		`{"type":"note","text":"no token fields here"}`,
	}, "\n")+"\n")

	highPath := writeFile("high.jsonl", strings.Join([]string{
		`{"type":"turn","input_tokens":50000,"cache_read_tokens":10000}`,
		`{"type":"turn","input_tokens":120000,"cache_read_tokens":45000}`,
	}, "\n")+"\n")

	emptyPath := writeFile("empty.jsonl", "")
	noMetricPath := writeFile("nometric.jsonl", `{"type":"start","created_at":"2026-12-23T14:00:00Z"}`+"\n")

	tests := []struct {
		name      string
		path      string
		convID    string
		threshold int
		wantState string
		wantTok   int
		wantHas   bool
		wantCycle bool
	}{
		{
			name:      "normal below threshold",
			path:      normalPath,
			convID:    "conv-1",
			threshold: 150000,
			wantState: "ok",
			wantTok:   30000,
			wantHas:   true,
			wantCycle: false,
		},
		{
			name:      "high over threshold picks latest metric",
			path:      highPath,
			convID:    "conv-2",
			threshold: 150000,
			wantState: "ok",
			wantTok:   165000,
			wantHas:   true,
			wantCycle: true,
		},
		{
			name:      "missing file stays unknown",
			path:      filepath.Join(dir, "missing.jsonl"),
			convID:    "conv-missing",
			threshold: 150000,
			wantState: "unknown",
			wantTok:   0,
			wantHas:   false,
			wantCycle: false,
		},
		{
			name:      "empty file stays unknown",
			path:      emptyPath,
			convID:    "conv-empty",
			threshold: 150000,
			wantState: "unknown",
			wantTok:   0,
			wantHas:   false,
			wantCycle: false,
		},
		{
			name:      "no metrics stays unknown",
			path:      noMetricPath,
			convID:    "conv-none",
			threshold: 150000,
			wantState: "unknown",
			wantTok:   0,
			wantHas:   false,
			wantCycle: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseAgyTranscript(tc.path, tc.convID, Caps{Tokens: tc.threshold})
			if got.State != tc.wantState || got.Tokens != tc.wantTok || got.HasTokens != tc.wantHas || got.NeedsCycle != tc.wantCycle {
				t.Fatalf("got %+v, want state=%s tok=%d has=%v cycle=%v", got, tc.wantState, tc.wantTok, tc.wantHas, tc.wantCycle)
			}
			if got.Source != "agy-transcript" {
				t.Fatalf("Source = %q, want agy-transcript", got.Source)
			}
			if tc.wantHas && (!strings.Contains(got.Detail, tc.convID) || !strings.Contains(got.Detail, "000")) {
				t.Fatalf("expected Detail to cite convID and tokens, got %q", got.Detail)
			}
		})
	}
}

func TestResolveAgyConversationID(t *testing.T) {
	t.Parallel()
	appDir := t.TempDir()
	baseTime := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)

	writeTranscript := func(convID string, createdAt time.Time, tokens int) {
		logDir := filepath.Join(appDir, "brain", convID, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", logDir, err)
		}
		content := `{"created_at":"` + createdAt.Format(time.RFC3339Nano) + `"}` + "\n"
		if tokens > 0 {
			content += `{"input_tokens":` + "160000" + `,"cache_read_tokens":5000}` + "\n"
		}
		if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(content), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
	}

	writeTranscript("single-match", baseTime.Add(10*time.Second), 165000)
	writeTranscript("ambig-1", baseTime.Add(5*time.Minute), 0)
	writeTranscript("ambig-2", baseTime.Add(5*time.Minute+5*time.Second), 0)

	getenv := func(k string) string {
		switch k {
		case "ANTIGRAVITY_APP_DATA_DIR":
			return appDir
		case "ANTIGRAVITY_CONVERSATION_ID":
			return "env-conv"
		case "HC_TERMINAL_ID":
			return "t-self"
		default:
			return ""
		}
	}

	tests := []struct {
		name string
		term hc.Terminal
		want string
	}{
		{
			name: "label fleet.conversation wins",
			term: hc.Terminal{
				Address:    "t-self",
				Labels:     map[string]string{"fleet.conversation": "lbl-conv"},
				Foreground: &hc.Foreground{Argv: []string{"agy", "--resume", "argv-conv"}},
			},
			want: "lbl-conv",
		},
		{
			name: "argv --resume separate",
			term: hc.Terminal{
				Foreground: &hc.Foreground{Argv: []string{"agy", "--resume", "argv-resume"}},
			},
			want: "argv-resume",
		},
		{
			name: "argv -r separate",
			term: hc.Terminal{
				Foreground: &hc.Foreground{Argv: []string{"agy", "-r", "argv-short"}},
			},
			want: "argv-short",
		},
		{
			name: "argv --conversation=value",
			term: hc.Terminal{
				Foreground: &hc.Foreground{Argv: []string{"agy", "--conversation=argv-eq"}},
			},
			want: "argv-eq",
		},
		{
			name: "env self matches HC_TERMINAL_ID",
			term: hc.Terminal{
				Address: "t-self",
			},
			want: "env-conv",
		},
		{
			name: "env ignored for non-self terminal",
			term: hc.Terminal{
				Address: "t-other",
			},
			want: "",
		},
		{
			name: "single unambiguous created_ms match",
			term: hc.Terminal{
				Address:   "t-match",
				CreatedMS: baseTime.UnixMilli(),
			},
			want: "single-match",
		},
		{
			name: "ambiguous created_ms returns empty",
			term: hc.Terminal{
				Address:   "t-ambig",
				CreatedMS: baseTime.Add(5 * time.Minute).UnixMilli(),
			},
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ResolveAgyConversationID(tc.term, getenv); got != tc.want {
				t.Fatalf("ResolveAgyConversationID() = %q, want %q", got, tc.want)
			}
		})
	}

	// Verify ProbeTerminal end-to-end with created_ms match.
	res := ProbeTerminal(context.Background(), hc.New(stubRunner{}), hc.Terminal{
		Address:   "t-match",
		CreatedMS: baseTime.UnixMilli(),
		Status:    &hc.Status{App: "antigravity"},
	}, Caps{Tokens: 150000}, getenv)
	if res.Harness != "agy" || res.State != "ok" || res.Tokens != 165000 || !res.NeedsCycle {
		t.Fatalf("ProbeTerminal(agy) = %+v, want ok/165000/needs_cycle=true", res)
	}
}

func TestAgyConversationBinding_RecordReadAndResolve(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	stateDir := filepath.Join(stateHome, "herdr-fleet")

	// Empty inputs are no-ops.
	if err := RecordAgyConversation("", "t20", "conv-1"); err != nil {
		t.Fatalf("empty stateDir error: %v", err)
	}
	if err := RecordAgyConversation(stateDir, "", "conv-1"); err != nil {
		t.Fatalf("empty addr error: %v", err)
	}
	if err := RecordAgyConversation(stateDir, "t20", "   "); err != nil {
		t.Fatalf("empty convID error: %v", err)
	}

	// Unsafe addr values are rejected.
	for _, bad := range []string{"../t1", "a/b", `a\b`, "t..1"} {
		if got := ConvBindingPath(stateDir, bad); got != "" {
			t.Fatalf("ConvBindingPath(%q) = %q, want empty", bad, got)
		}
		if err := RecordAgyConversation(stateDir, bad, "conv-1"); err != nil {
			t.Fatalf("RecordAgyConversation(%q) error: %v", bad, err)
		}
	}

	// Round-trip write and read.
	if err := RecordAgyConversation(stateDir, "t20", "  conv-abc-123  "); err != nil {
		t.Fatalf("RecordAgyConversation error: %v", err)
	}
	if got := ReadAgyConversation(stateDir, "t20"); got != "conv-abc-123" {
		t.Fatalf("ReadAgyConversation = %q, want conv-abc-123", got)
	}
	path := ConvBindingPath(stateDir, "t20")
	info1, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info1.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info1.Mode().Perm())
	}

	// Idempotent rewrite does not replace the file.
	if err := RecordAgyConversation(stateDir, "t20", "conv-abc-123"); err != nil {
		t.Fatalf("idempotent RecordAgyConversation error: %v", err)
	}
	info2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(info1, info2) {
		t.Fatalf("expected idempotent skip to keep the same file")
	}

	// ResolveAgyConversationID uses persisted binding for a remote terminal
	// even when HC_TERMINAL_ID differs and CreatedMS has no transcript match.
	getenv := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return stateHome
		case "HC_TERMINAL_ID":
			return "t99"
		case "ANTIGRAVITY_CONVERSATION_ID":
			return "other-conv"
		case "HOME":
			return t.TempDir()
		}
		return ""
	}
	got := ResolveAgyConversationID(hc.Terminal{
		Address:   "t20",
		CreatedMS: 123456,
	}, getenv)
	if got != "conv-abc-123" {
		t.Fatalf("ResolveAgyConversationID(remote) = %q, want conv-abc-123", got)
	}
}

// TestParseAgyTranscriptStepsAndStepCap proves PLANNER_RESPONSE steps are
// counted across the whole transcript (not just the latest token line) and act
// as a secondary OR-cap: the step ceiling fires while tokens stay below the
// token ceiling, and the token ceiling still fires when steps are below.
func TestParseAgyTranscriptStepsAndStepCap(t *testing.T) {
	t.Parallel()

	// Three complete PLANNER_RESPONSE lines, interleaved with a non-JSON line,
	// an empty line, and a trailing truncated JSON line. The last complete
	// PLANNER_RESPONSE (2000+1000) carries the latest token total.
	content := strings.Join([]string{
		`{"type":"USER_INPUT","step_index":0}`,
		`{"type":"PLANNER_RESPONSE","step_index":1,"input_tokens":3000,"cache_read_tokens":1000}`,
		`garbage line that is not json`,
		``,
		`{"type":"PLANNER_RESPONSE","step_index":2,"input_tokens":2500,"cache_read_tokens":2500}`,
		`{"type":"PLANNER_RESPONSE","step_index":3,"input_tokens":2000,"cache_read_tokens":1000}`,
		`{"type":"PLANNER_RESPONSE"`,
	}, "\n") + "\n"

	path := filepath.Join(t.TempDir(), "steps.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	tests := []struct {
		name       string
		caps       Caps
		wantSteps  int
		wantTok    int
		wantCycle  bool
		wantReason string
	}{
		{
			name:       "counts steps and stays healthy below both caps",
			caps:       Caps{Tokens: 150000, Steps: 10},
			wantSteps:  3,
			wantTok:    3000,
			wantCycle:  false,
			wantReason: "",
		},
		{
			name:       "step cap fires while tokens below token cap",
			caps:       Caps{Tokens: 150000, Steps: 3},
			wantSteps:  3,
			wantTok:    3000,
			wantCycle:  true,
			wantReason: "steps",
		},
		{
			name:       "token cap fires while steps below step cap",
			caps:       Caps{Tokens: 2500, Steps: 10},
			wantSteps:  3,
			wantTok:    3000,
			wantCycle:  true,
			wantReason: "tokens",
		},
		{
			name:       "neither fires below both caps",
			caps:       Caps{Tokens: 5000, Steps: 10},
			wantSteps:  3,
			wantTok:    3000,
			wantCycle:  false,
			wantReason: "",
		},
		{
			name:       "zero step cap disables the step check",
			caps:       Caps{Tokens: 150000, Steps: 0},
			wantSteps:  3,
			wantTok:    3000,
			wantCycle:  false,
			wantReason: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseAgyTranscript(path, "conv-steps", tc.caps)
			if got.Steps != tc.wantSteps || !got.HasSteps {
				t.Fatalf("Steps = %d HasSteps = %v, want %d/true", got.Steps, got.HasSteps, tc.wantSteps)
			}
			if got.Tokens != tc.wantTok || !got.HasTokens {
				t.Fatalf("Tokens = %d HasTokens = %v, want %d/true", got.Tokens, got.HasTokens, tc.wantTok)
			}
			if got.StepsThreshold != tc.caps.Steps {
				t.Fatalf("StepsThreshold = %d, want %d", got.StepsThreshold, tc.caps.Steps)
			}
			if got.NeedsCycle != tc.wantCycle || got.Reason != tc.wantReason {
				t.Fatalf("NeedsCycle = %v Reason = %q, want %v/%q", got.NeedsCycle, got.Reason, tc.wantCycle, tc.wantReason)
			}
		})
	}
}

// TestParseAgyTranscriptMalformedLinesDoNotPanic feeds only malformed,
// empty, and truncated lines (no trailing newline) and requires a clean
// unknown result with no steps, tokens, or cycle.
func TestParseAgyTranscriptMalformedLinesDoNotPanic(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "malformed.jsonl")
	content := "not json at all\n\n[1,2,3]\n" + `{"type":"PLANNER_RESPONSE"`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := ParseAgyTranscript(path, "conv-bad", Caps{Tokens: 100, Steps: 1})
	if got.State != "unknown" || got.HasTokens || got.HasSteps || got.NeedsCycle {
		t.Fatalf("malformed transcript = %+v, want unknown/no tokens/no steps/no cycle", got)
	}
}

// TestProbeTerminalOpenCodeTurnCap proves the opencode `hc get` turn count is a
// secondary OR-cap: the turn ceiling fires while tokens stay below RESPAWN_TOKENS,
// the token ceiling still fires when turns are below, and zero disables turns.
func TestProbeTerminalOpenCodeTurnCap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		footer     string
		turn       int
		caps       Caps
		wantCycle  bool
		wantReason string
	}{
		{
			name:       "turn cap fires while tokens below",
			footer:     "18.0K (2%) · $0.00 · 98% cache\n",
			turn:       25,
			caps:       Caps{Tokens: 150000, Turns: 25},
			wantCycle:  true,
			wantReason: "turns",
		},
		{
			name:       "token cap fires while turns below",
			footer:     "160.0K (16%) · $0.10\n",
			turn:       3,
			caps:       Caps{Tokens: 150000, Turns: 25},
			wantCycle:  true,
			wantReason: "tokens",
		},
		{
			name:       "neither fires below both caps",
			footer:     "18.0K (2%) · $0.00 · 98% cache\n",
			turn:       3,
			caps:       Caps{Tokens: 150000, Turns: 25},
			wantCycle:  false,
			wantReason: "",
		},
		{
			name:       "tokens keep reason priority when both fire",
			footer:     "160.0K (16%) · $0.10\n",
			turn:       40,
			caps:       Caps{Tokens: 150000, Turns: 25},
			wantCycle:  true,
			wantReason: "tokens",
		},
		{
			name:       "zero turn cap disables the turn check",
			footer:     "18.0K (2%) · $0.00 · 98% cache\n",
			turn:       999,
			caps:       Caps{Tokens: 150000, Turns: 0},
			wantCycle:  false,
			wantReason: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := hc.New(stubRunner{stdout: tc.footer})
			term := hc.Terminal{
				Address: "t1",
				Turn:    tc.turn,
				Labels:  map[string]string{"fleet.harness": "opencode"},
			}
			got := ProbeTerminal(context.Background(), client, term, tc.caps, func(string) string { return "" })
			if got.NeedsCycle != tc.wantCycle || got.Reason != tc.wantReason {
				t.Fatalf("ProbeTerminal() = %+v, want cycle=%v reason=%q", got, tc.wantCycle, tc.wantReason)
			}
			if got.Turns != tc.turn {
				t.Fatalf("Turns = %d, want %d", got.Turns, tc.turn)
			}
			if tc.caps.Turns > 0 && !got.HasTurns {
				t.Fatalf("HasTurns = false, want true when a turn cap is configured")
			}
			if got.TurnsThreshold != tc.caps.Turns {
				t.Fatalf("TurnsThreshold = %d, want %d", got.TurnsThreshold, tc.caps.Turns)
			}
		})
	}
}

// TestProbeTerminalOpenCodeDBWiring proves ProbeTerminal prefers OpenCodeTurnCount
// when opencode.db + sqlite3 are available (ok), falls back to term.Turn on
// absent/unknown, and does not mask broken.
func TestProbeTerminalOpenCodeDBWiring(t *testing.T) {
	footer := "18.0K (2%) · $0.00 · 98% cache\n"
	client := hc.New(stubRunner{stdout: footer})

	writeFakeSQLite := func(t *testing.T, dir, script string) {
		t.Helper()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			t.Fatalf("mkdir bin: %v", err)
		}
		path := filepath.Join(binDir, "sqlite3")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatalf("write fake sqlite3: %v", err)
		}
		t.Setenv("PATH", binDir)
	}

	writeDummyDB := func(t *testing.T, xdgData string) {
		t.Helper()
		dbDir := filepath.Join(xdgData, "opencode")
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			t.Fatalf("mkdir opencode: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dbDir, "opencode.db"), []byte{}, 0o600); err != nil {
			t.Fatalf("write opencode.db: %v", err)
		}
	}

	t.Run("ok prefers opencode.db count over term.Turn", func(t *testing.T) {
		dir := t.TempDir()
		writeDummyDB(t, dir)
		writeFakeSQLite(t, dir, "echo 27")
		getenv := func(k string) string {
			if k == "XDG_DATA_HOME" {
				return dir
			}
			return ""
		}
		term := hc.Terminal{
			Address: "t1",
			Turn:    3,
			Labels: map[string]string{
				"fleet.harness": "opencode",
				"fleet.session": "ses_real_27",
			},
		}
		got := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 150000, Turns: 25}, getenv)
		if got.State != "ok" {
			t.Fatalf("State = %q, want ok (detail=%q)", got.State, got.Detail)
		}
		if got.Turns != 27 || !got.HasTurns {
			t.Fatalf("Turns = %d HasTurns = %v, want 27/true (got=%+v)", got.Turns, got.HasTurns, got)
		}
		if !got.NeedsCycle || got.Reason != "turns" {
			t.Fatalf("NeedsCycle = %v Reason = %q, want true/turns", got.NeedsCycle, got.Reason)
		}
	})

	t.Run("absent db falls back to term.Turn", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeSQLite(t, dir, "echo 99")
		getenv := func(k string) string {
			if k == "XDG_DATA_HOME" {
				return dir
			}
			return ""
		}
		term := hc.Terminal{
			Address: "t1",
			Turn:    6,
			Labels: map[string]string{
				"fleet.harness": "opencode",
				"fleet.session": "ses_missing_db",
			},
		}
		got := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 150000, Turns: 25}, getenv)
		if got.State != "ok" || got.Turns != 6 || !got.HasTurns || got.NeedsCycle {
			t.Fatalf("absent fallback got %+v, want ok/turns=6/has=true/cycle=false", got)
		}
	})

	t.Run("unknown empty session id falls back to term.Turn", func(t *testing.T) {
		dir := t.TempDir()
		writeDummyDB(t, dir)
		writeFakeSQLite(t, dir, "echo 99")
		getenv := func(k string) string {
			if k == "XDG_DATA_HOME" {
				return dir
			}
			return ""
		}
		term := hc.Terminal{
			Address: "t1",
			Turn:    4,
			Labels:  map[string]string{"fleet.harness": "opencode"},
		}
		got := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 150000, Turns: 25}, getenv)
		if got.State != "ok" || got.Turns != 4 || !got.HasTurns || got.NeedsCycle {
			t.Fatalf("unknown fallback got %+v, want ok/turns=4/has=true/cycle=false", got)
		}
	})

	t.Run("broken sqlite query is not masked by term.Turn", func(t *testing.T) {
		dir := t.TempDir()
		writeDummyDB(t, dir)
		writeFakeSQLite(t, dir, "echo 'Error: corrupt' >&2; exit 1")
		getenv := func(k string) string {
			if k == "XDG_DATA_HOME" {
				return dir
			}
			return ""
		}
		term := hc.Terminal{
			Address: "t1",
			Turn:    2,
			Labels: map[string]string{
				"fleet.harness": "opencode",
				"fleet.session": "ses_broken",
			},
		}
		got := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 150000, Turns: 25}, getenv)
		if got.State != "broken" {
			t.Fatalf("State = %q, want broken (must not mask broken probe; got=%+v)", got.State, got)
		}
		if got.HasTurns || got.Turns != 0 {
			t.Fatalf("Turns = %d HasTurns = %v, want 0/false on broken probe", got.Turns, got.HasTurns)
		}
		if !strings.Contains(got.Detail, "sqlite3") {
			t.Fatalf("Detail = %q, want mention of sqlite3 failure", got.Detail)
		}
	})
}

func TestProbeTerminal_AgyUsesTranscriptCache(t *testing.T) {
	// Mutates process-wide DefaultAgyTranscriptCache; do not run in parallel.
	DefaultAgyTranscriptCache.Clear()
	t.Cleanup(DefaultAgyTranscriptCache.Clear)

	appData := t.TempDir()
	convID := "conv-cache-wire"
	logDir := filepath.Join(appData, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatalf("mkdir log dir: %v", err)
	}
	transcriptPath := filepath.Join(logDir, "transcript.jsonl")
	content := `{"type":"PLANNER_RESPONSE","input_tokens":120,"cache_read_tokens":30}` + "\n" +
		`{"type":"PLANNER_RESPONSE","input_tokens":200,"cache_read_tokens":50}` + "\n"
	if err := os.WriteFile(transcriptPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	getenv := func(k string) string {
		if k == "ANTIGRAVITY_APP_DATA_DIR" {
			return appData
		}
		return ""
	}
	term := hc.Terminal{
		Address: "t-agy-cache",
		Labels: map[string]string{
			"fleet.harness":      "agy",
			"fleet.conversation": convID,
		},
	}
	client := hc.New(stubRunner{})

	first := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 500, Steps: 10}, getenv)
	if first.State != StateOK.String() || first.Tokens != 250 || !first.HasTokens || first.Steps != 2 || !first.HasSteps {
		t.Fatalf("first probe got %+v, want ok tokens=250 steps=2", first)
	}
	if first.CacheHit {
		t.Fatalf("first probe got CacheHit=true, want false")
	}
	if first.NeedsCycle {
		t.Fatalf("first probe unexpectedly tripped NeedsCycle: %+v", first)
	}

	// Second probe on unchanged file must hit cache and still evaluate OR-combined caps.
	second := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 250, Steps: 10}, getenv)
	if !second.CacheHit {
		t.Fatalf("second probe got CacheHit=false, want true")
	}
	if second.State != StateOK.String() || second.Tokens != 250 || second.Steps != 2 {
		t.Fatalf("second probe metrics got %+v, want ok tokens=250 steps=2", second)
	}
	if !second.NeedsCycle || second.Reason != ReasonTokens {
		t.Fatalf("second probe token cap got NeedsCycle=%v Reason=%q, want true/%s", second.NeedsCycle, second.Reason, ReasonTokens)
	}

	// Third probe trips step cap while still hitting cache.
	third := ProbeTerminal(context.Background(), client, term, Caps{Tokens: 500, Steps: 2}, getenv)
	if !third.CacheHit || !third.NeedsCycle || third.Reason != ReasonSteps {
		t.Fatalf("third probe step cap got %+v, want CacheHit=true NeedsCycle=true Reason=%s", third, ReasonSteps)
	}

	// Missing transcript translates ErrAgyTranscriptAbsent to StateUnknown.
	missingTerm := hc.Terminal{
		Address: "t-agy-missing",
		Labels: map[string]string{
			"fleet.harness":      "agy",
			"fleet.conversation": "conv-does-not-exist",
		},
	}
	missing := ProbeTerminal(context.Background(), client, missingTerm, Caps{Tokens: 500, Steps: 10}, getenv)
	if missing.State != StateUnknown.String() || missing.HasTokens || missing.HasSteps || missing.NeedsCycle || missing.CacheHit {
		t.Fatalf("missing transcript got %+v, want unknown/no metrics/no cycle/no cache hit", missing)
	}
}
