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
			got := ParseOpenCodeFooter(tc.screen, tc.threshold)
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
	gotOC := Probe(context.Background(), ocClient, "t1", "oc", 150000)
	if gotOC.State != "ok" || gotOC.Tokens != 18000 || gotOC.Harness != "opencode" {
		t.Fatalf("unexpected oc probe: %+v", gotOC)
	}

	gotAgy := Probe(context.Background(), ocClient, "t2", "agy", 150000)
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
			got := ParseAgyTranscript(tc.path, tc.convID, tc.threshold)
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
	}, 150000, getenv)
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
