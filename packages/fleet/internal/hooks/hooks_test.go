package hooks

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- Payload adapters ----

func TestParseInput_AllHarnesses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		harness   string
		payload   string
		wantTool  string
		wantKey   string // key expected in parsed args
		wantValue string
	}{
		{
			name:      "agy protojson camelCase toolCall",
			harness:   "agy",
			payload:   `{"toolCall":{"name":"edit_file","args":{"filePath":"/repo/a.go","old":"x","new":"y"}}}`,
			wantTool:  "edit_file",
			wantKey:   "filePath",
			wantValue: "/repo/a.go",
		},
		{
			name:      "agy string-encoded args",
			harness:   "agy",
			payload:   `{"toolCall":{"name":"run_command","args":"{\"command\":\"ls /tmp\"}"}}`,
			wantTool:  "run_command",
			wantKey:   "command",
			wantValue: "ls /tmp",
		},
		{
			name:      "claude tool_name tool_input",
			harness:   "claude",
			payload:   `{"tool_name":"Edit","tool_input":{"file_path":"/repo/b.txt","old_string":"a","new_string":"b"}}`,
			wantTool:  "Edit",
			wantKey:   "file_path",
			wantValue: "/repo/b.txt",
		},
		{
			name:      "gemini BeforeTool payload",
			harness:   "gemini",
			payload:   `{"tool_name":"write_file","tool_input":{"file_path":"/tmp/c.md","content":"hi"}}`,
			wantTool:  "write_file",
			wantKey:   "file_path",
			wantValue: "/tmp/c.md",
		},
		{
			name:      "opencode tool args",
			harness:   "opencode",
			payload:   `{"tool":"bash","args":{"command":"git status"}}`,
			wantTool:  "bash",
			wantKey:   "command",
			wantValue: "git status",
		},
		{
			name:      "opencode tool_name fallback",
			harness:   "opencode",
			payload:   `{"tool_name":"edit","tool_input":{"path":"/repo/d"}}`,
			wantTool:  "edit",
			wantKey:   "path",
			wantValue: "/repo/d",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in, err := ParseInput(tc.harness, []byte(tc.payload))
			if err != nil {
				t.Fatalf("ParseInput() error: %v", err)
			}
			if in.Tool != tc.wantTool {
				t.Fatalf("tool = %q, want %q", in.Tool, tc.wantTool)
			}
			if got := in.Args[tc.wantKey]; got != tc.wantValue {
				t.Fatalf("args[%s] = %v, want %q", tc.wantKey, got, tc.wantValue)
			}
		})
	}

	t.Run("empty payload yields empty tool (fails closed for orchestrator)", func(t *testing.T) {
		t.Parallel()
		in, err := ParseInput("claude", nil)
		if err != nil {
			t.Fatalf("ParseInput() error: %v", err)
		}
		if in.Tool != "" {
			t.Fatalf("tool = %q, want empty", in.Tool)
		}
	})

	t.Run("invalid JSON errors", func(t *testing.T) {
		t.Parallel()
		if _, err := ParseInput("claude", []byte("{not json")); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})
}

func TestFormatOutput_AllHarnesses(t *testing.T) {
	t.Parallel()
	deny := Decision{Decision: DecisionDeny, Reason: "delegated work required"}

	if got := FormatOutput("agy", deny); !strings.Contains(got, `"decision":"deny"`) || !strings.Contains(got, "delegated") {
		t.Fatalf("agy deny output = %s", got)
	}
	if got := FormatOutput("gemini", deny); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("gemini deny output = %s", got)
	}
	if got := FormatOutput("opencode", deny); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("opencode deny output = %s", got)
	}

	claudeDeny := FormatOutput("claude", deny)
	if !strings.Contains(claudeDeny, `"hookEventName":"PreToolUse"`) ||
		!strings.Contains(claudeDeny, `"permissionDecision":"deny"`) ||
		!strings.Contains(claudeDeny, `"permissionDecisionReason":"delegated work required"`) {
		t.Fatalf("claude deny output = %s", claudeDeny)
	}
	if got := FormatOutput("claude", Decision{Decision: DecisionAllow}); got != "{}" {
		t.Fatalf("claude allow output = %s, want {}", got)
	}

	var generic map[string]any
	if err := json.Unmarshal([]byte(FormatOutput("agy", Decision{Decision: DecisionAllow})), &generic); err != nil {
		t.Fatalf("agy allow output not JSON: %v", err)
	}
	if generic["decision"] != DecisionAllow {
		t.Fatalf("agy allow output = %v", generic)
	}
}

// ---- Policy evaluation ----

func evalWith(t *testing.T, in Input, envMap map[string]string, lookup func(ctx context.Context, termID string) (string, error)) Decision {
	t.Helper()
	return Evaluate(context.Background(), in, PolicyEnv{
		Getenv:     func(k string) string { return envMap[k] },
		LaneLookup: lookup,
	})
}

func TestEvaluate_Passthrough(t *testing.T) {
	t.Parallel()
	writeHome := Input{Tool: "Write", Args: map[string]any{"file_path": "/srv/x/repo/main.go"}}

	t.Run("FLEET_ALLOW_DIRECT=1 bypasses guard", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{EnvLane: LaneOrchestrator, EnvAllowDirect: "1"}
		d := evalWith(t, writeHome, env, nil)
		if d.Decision != DecisionAllow {
			t.Fatalf("decision = %+v, want allow", d)
		}
	})

	t.Run("non-orchestrator lane allows with zero lookups", func(t *testing.T) {
		t.Parallel()
		lookups := 0
		lookup := func(context.Context, string) (string, error) {
			lookups++
			return LaneOrchestrator, nil
		}
		env := map[string]string{EnvLane: "fleet-coder", EnvTerminalID: "t1"}
		d := evalWith(t, writeHome, env, lookup)
		if d.Decision != DecisionAllow {
			t.Fatalf("decision = %+v, want allow", d)
		}
		if lookups != 0 {
			t.Fatalf("LaneLookup called %d times for a settled lane, want 0", lookups)
		}
	})

	t.Run("unset lane without terminal or lookup allows", func(t *testing.T) {
		t.Parallel()
		d := evalWith(t, writeHome, map[string]string{}, nil)
		if d.Decision != DecisionAllow {
			t.Fatalf("decision = %+v, want allow", d)
		}
	})

	t.Run("lane resolved via lookup marks orchestrator", func(t *testing.T) {
		t.Parallel()
		lookup := func(_ context.Context, termID string) (string, error) {
			if termID != "t1" {
				t.Fatalf("lookup termID = %q, want t1", termID)
			}
			return LaneOrchestrator, nil
		}
		env := map[string]string{EnvTerminalID: "t1"}
		d := evalWith(t, writeHome, env, lookup)
		if d.Decision != DecisionDeny {
			t.Fatalf("decision = %+v, want deny", d)
		}
	})

	t.Run("lookup failure allows (fail-open on discovery only)", func(t *testing.T) {
		t.Parallel()
		lookup := func(context.Context, string) (string, error) { return "", context.DeadlineExceeded }
		env := map[string]string{EnvTerminalID: "t1"}
		d := evalWith(t, writeHome, env, lookup)
		if d.Decision != DecisionAllow {
			t.Fatalf("decision = %+v, want allow", d)
		}
	})

	t.Run("non-guarded tool in orchestrator passes", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{EnvLane: LaneOrchestrator}
		// A genuinely unclassified tool (not edit/shell/read/web) passes through
		// as kindOther. read_file is now kindRead (B1) and is path-scoped.
		d := evalWith(t, Input{Tool: "some_unknown_info_tool", Args: map[string]any{"query": "x"}}, env, nil)
		if d.Decision != DecisionAllow {
			t.Fatalf("decision = %+v, want allow", d)
		}
	})

	t.Run("unparseable tool name in orchestrator fails closed", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{EnvLane: LaneOrchestrator}
		d := evalWith(t, Input{}, env, nil)
		if d.Decision != DecisionDeny || !strings.Contains(d.Reason, "could not parse the tool name") {
			t.Fatalf("decision = %+v, want fail-closed deny", d)
		}
	})
}

func TestEvaluate_OrchestratorEdits(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}

	tests := []struct {
		name  string
		tool  string
		args  map[string]any
		allow bool
	}{
		{name: "tmp file", tool: "write_file", args: map[string]any{"file_path": "/tmp/scratch/x.md"}, allow: true},
		{name: "fleet state dir", tool: "write", args: map[string]any{"file_path": "/srv/x/.local/state/herdr-fleet/bridge/lin.md"}, allow: true},
		{name: "antigravity brain", tool: "edit_file", args: map[string]any{"filePath": "/srv/x/.gemini/antigravity-1/brain/notes.md"}, allow: true},
		{name: "repo file denied", tool: "edit_file", args: map[string]any{"filePath": "/srv/x/repo/main.go"}, allow: false},
		{name: "notebook denied", tool: "NotebookEdit", args: map[string]any{"notebook_path": "/repo/n.ipynb"}, allow: false},
		{name: "tmp outside", tool: "edit", args: map[string]any{"path": "/var/tmp/evil"}, allow: false},
		{name: "agy capital Path tmp allowed", tool: "write_file", args: map[string]any{"Path": "/tmp/note.md"}, allow: true},
		{name: "agy capital Path repo denied", tool: "edit_file", args: map[string]any{"Path": "/srv/x/repo/main.go"}, allow: false},
		{name: "agy capital TargetFile tmp allowed", tool: "write_to_file", args: map[string]any{"TargetFile": "/tmp/target.md"}, allow: true},
		{name: "missing path fails closed", tool: "edit", args: map[string]any{"old_string": "a"}, allow: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: tc.tool, Args: tc.args}, env, nil)
			if tc.allow && d.Decision != DecisionAllow {
				t.Fatalf("decision = %+v, want allow", d)
			}
			if !tc.allow && d.Decision != DecisionDeny {
				t.Fatalf("decision = %+v, want deny", d)
			}
			if !tc.allow {
				for _, want := range []string{"fleet new", "fleet send", "FLEET_ALLOW_DIRECT=1"} {
					if !strings.Contains(d.Reason, want) {
						t.Fatalf("deny reason %q missing %q", d.Reason, want)
					}
				}
				if tc.name == "agy capital Path repo denied" && strings.Contains(d.Reason, "could not determine the target path") {
					t.Fatalf("deny reason %q failed closed instead of recognizing capital Path", d.Reason)
				}
			}
		})
	}
}

func TestEvaluate_OrchestratorShell(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}

	tests := []struct {
		name    string
		command string
		allow   bool
	}{
		{name: "git status", command: "git status", allow: true},
		{name: "git read-only chain", command: "git log --oneline -5 && git diff --stat", allow: true},
		{name: "git commit denied", command: "git commit -m x", allow: false},
		{name: "git push denied", command: "git push origin main", allow: false},
		{name: "git add chained denied", command: "git status && git add -A", allow: false},
		{name: "raw hc denied", command: "hc get t1", allow: false},
		{name: "go test denied", command: "go test ./...", allow: false},
		{name: "pytest denied", command: "pytest -q", allow: false},
		{name: "make denied", command: "make all", allow: false},
		{name: "rm denied", command: "rm -rf /", allow: false},
		{name: "sed -i denied", command: "sed -i s/a/b/ file", allow: false},
		{name: "docker ps allowed", command: "docker ps -a", allow: true},
		{name: "docker logs allowed", command: "docker logs fl0", allow: true},
		{name: "docker run denied", command: "docker run -it alpine", allow: false},
		{name: "docker rm denied", command: "docker rm fl0", allow: false},
		{name: "fleet orchestration allowed", command: "fleet new --role coder -- go fix it", allow: true},
		{name: "fleet + git chain", command: "fleet ls --all; git branch -a", allow: true},
		{name: "read-only pipe", command: "cat /tmp/os-release | wc -l", allow: true},
		{name: "grep pipe", command: "grep -r TODO /tmp/scratch | head -3", allow: true},
		{name: "redirect to tmp", command: "git diff > /tmp/diff.txt", allow: true},
		{name: "append to tmp", command: "ls >> /tmp/list.txt", allow: true},
		{name: "redirect to devnull", command: "cat /tmp/os-release > /dev/null", allow: true},
		{name: "redirect outside tmp denied", command: "git diff > /repo/diff.txt", allow: false},
		{name: "second redirect denied", command: "git diff > /tmp/a.txt && git status > /repo/b.txt", allow: false},
		{name: "or-chain mutation denied", command: "git status || rm -rf /tmp/x", allow: false},
		{name: "piped into mutation denied", command: "cat list | tee /repo/other", allow: false},
		{name: "env assignment prefix ok", command: "FOO=1 ls /tmp", allow: true},
		{name: "test builtin", command: "test -f /tmp/x && echo yes", allow: true},
		{name: "unknown command denied", command: "curl http://evil", allow: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": tc.command}}, env, nil)
			if tc.allow && d.Decision != DecisionAllow {
				t.Fatalf("decision = %+v, want allow", d)
			}
			if !tc.allow && d.Decision != DecisionDeny {
				t.Fatalf("decision = %+v, want deny", d)
			}
			if !tc.allow && !strings.Contains(d.Reason, "FLEET_ALLOW_DIRECT=1") {
				t.Fatalf("deny reason %q missing bypass hint", d.Reason)
			}
		})
	}

	t.Run("unparseable command fails closed", func(t *testing.T) {
		t.Parallel()
		d := evalWith(t, Input{Tool: "bash", Args: map[string]any{}}, env, nil)
		if d.Decision != DecisionDeny {
			t.Fatalf("decision = %+v, want deny", d)
		}
	})
}

// ---- Installer ----

func TestInstall_AndCheck_Lifecycle(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	opts := Options{Home: home, Stdout: io.Discard}

	// Check before install: absent everywhere, codex unsupported.
	res, err := Check(opts)
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	byHarness := map[string]CheckResult{}
	for _, r := range res {
		byHarness[r.Harness] = r
	}
	for _, h := range []string{"agy", "claude", "gemini", "opencode"} {
		if byHarness[h].State != StateAbsent {
			t.Fatalf("%s pre-install state = %s, want absent", h, byHarness[h].State)
		}
	}
	if byHarness["codex"].State != StateUnsupported {
		t.Fatalf("codex state = %s, want unsupported", byHarness["codex"].State)
	}

	// Install writes all supported configs.
	if err := Install(opts); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	res, err = Check(opts)
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	for _, r := range res {
		want := StateOK
		if r.Harness == "codex" {
			want = StateUnsupported
		}
		if r.State != want {
			t.Fatalf("%s post-install state = %s (%s), want %s", r.Harness, r.State, r.Detail, want)
		}
	}

	// Second install is a no-op.
	snapshot := snapshotTree(t, home)
	if err := Install(opts); err != nil {
		t.Fatalf("second Install() error: %v", err)
	}
	if snap2 := snapshotTree(t, home); snap2 != snapshot {
		t.Fatalf("second Install mutated the tree:\nfirst:\n%s\nsecond:\n%s", snapshot, snap2)
	}
}

func TestInstall_PreservesUserSettings(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existing := `{
  "model": "sonnet",
  "hooks": {
    "PreToolUse": [
      {"matcher": "Grep", "hooks": [{"type": "command", "command": "user-own-hook"}]}
    ]
  },
  "customKey": {"nested": true}
}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Install(Options{Home: home, Stderr: io.Discard}); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("merged settings not JSON: %v", err)
	}
	if doc["model"] != "sonnet" {
		t.Fatalf("user setting 'model' lost: %v", doc["model"])
	}
	if _, ok := doc["customKey"]; !ok {
		t.Fatal("user setting 'customKey' lost")
	}
	hooksArr := doc["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(hooksArr) != 2 {
		t.Fatalf("PreToolUse entries = %d, want 2 (user entry preserved + guard)", len(hooksArr))
	}
	first := hooksArr[0].(map[string]any)
	if first["matcher"] != "Grep" {
		t.Fatalf("user hook entry clobbered: %v", first)
	}

	// Idempotent merge: a second install adds no duplicate entry.
	before := string(raw)
	if err := Install(Options{Home: home}); err != nil {
		t.Fatalf("second Install() error: %v", err)
	}
	raw2, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	if string(raw2) != before {
		t.Fatalf("second Install rewrote settings:\n%s\nvs\n%s", before, string(raw2))
	}
	if strings.Count(string(raw2), "fleet hook pre-tool --harness claude") != 1 {
		t.Fatalf("guard entry duplicated:\n%s", raw2)
	}
}

func TestInstall_BrokenConfigsRefuseAndReport(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := Check(Options{Home: home})
	if err != nil {
		t.Fatalf("Check() error: %v", err)
	}
	var claudeRes CheckResult
	for _, r := range res {
		if r.Harness == "claude" {
			claudeRes = r
		}
	}
	if claudeRes.State != StateBroken {
		t.Fatalf("claude state = %s, want broken", claudeRes.State)
	}

	if err := Install(Options{Home: home}); err == nil {
		t.Fatal("Install() on broken config should error, got nil")
	}

	// Foreign opencode plugin file is never clobbered.
	ocDir := filepath.Join(home, ".config", "opencode", "plugins")
	if err := os.MkdirAll(ocDir, 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(ocDir, "fleet-orchestrator-guard.js")
	if err := os.WriteFile(foreign, []byte("// someone else's plugin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Install(Options{Home: home}); err == nil {
		t.Fatal("Install() over foreign plugin should error, got nil")
	}
	raw, _ := os.ReadFile(foreign)
	if string(raw) != "// someone else's plugin\n" {
		t.Fatal("foreign plugin content was clobbered")
	}
}

func TestInstall_DryRunMutatesNothing(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := Install(Options{Home: home, DryRun: true}); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("dry-run created files: %v", names)
	}
}

func TestInstall_RequiresHome(t *testing.T) {
	t.Parallel()
	if err := Install(Options{}); err == nil {
		t.Fatal("Install() without Home should error")
	}
	if _, err := Check(Options{}); err == nil {
		t.Fatal("Check() without Home should error")
	}
}

func TestPathAllowed(t *testing.T) {
	t.Parallel()
	allowed := []string{
		"/tmp/x",
		"/tmp",
		"/srv/u/.local/state/herdr-fleet/bridge/lin.md",
		"/srv/u/.local/state/herdr-fleet",
		"/srv/u/.gemini/antigravity-1/brain/notes.md",
		"/srv/u/.gemini/antigravity/brain/x",
	}
	denied := []string{
		"/var/tmp/x",
		"/tmpx/y",
		"/srv/u/.local/state/other/x",
		"/srv/u/.gemini/antigravity-1/notbrain/x",
		"repo/main.go",
		"/srv/u/.local/state/herdr-fleetx/y",
	}
	for _, p := range allowed {
		if !pathAllowed(p) {
			t.Errorf("pathAllowed(%q) = false, want true", p)
		}
	}
	for _, p := range denied {
		if pathAllowed(p) {
			t.Errorf("pathAllowed(%q) = true, want false", p)
		}
	}
}

// snapshotTree renders a deterministic file-name + content digest of home.
func snapshotTree(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		sb.WriteString(rel + "\n")
		if !info.IsDir() {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sb.WriteString(string(raw) + "\n---\n")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return sb.String()
}

func TestEvaluate_OrchestratorShellParsing(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}
	eval := func(command string) Decision {
		return evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": command}}, env, nil)
	}

	t.Run("newline-separated commands are each checked", func(t *testing.T) {
		t.Parallel()
		// Regression (HIGH): multi-line payloads previously allowed the second
		// statement because only &&/||/;/| split.
		if d := eval("git status\ngit push origin main"); d.Decision != DecisionDeny {
			t.Fatalf("newline-separated mutation: %+v, want deny", d)
		}
		if d := eval("git status\nls /tmp"); d.Decision != DecisionAllow {
			t.Fatalf("newline-separated read-only: %+v, want allow", d)
		}
		if d := eval("ls /tmp\r\ngit add -A"); d.Decision != DecisionDeny {
			t.Fatalf("CRLF-separated mutation: %+v, want deny", d)
		}
	})

	t.Run("command substitution denied outside single quotes", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"echo $(rm -rf /tmp/x)",
			"echo `rm -rf /tmp/x`",
			`echo "$(rm -rf /tmp/x)"`,
			"echo \"it's alive $(rm -rf /tmp/x)\"",
			"cat /tmp/a; echo $(git push)",
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
		// Literal content inside single quotes is inert.
		if d := eval(`echo '$(rm -rf x)'`); d.Decision != DecisionAllow {
			t.Fatalf("single-quoted substitution: %+v, want allow", d)
		}
	})

	t.Run("process substitution denied outside single quotes", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"cat <(rm -rf /tmp/x)",
			"cat >(rm -rf /tmp/x)",
			`diff <(git status) <(git status) > /dev/null`,
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
	})

	t.Run("fd duplication allowed, file redirects still checked", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"git status 2>&1",
			"ls 1>&2",
			"ls >&2",
			"git diff > /tmp/d.txt 2>&1",
			"cat /tmp/os-release 2>/dev/null 1>&2",
			"ls /tmp &> /tmp/both.txt",
			"ls /tmp &>> /tmp/both.txt",
		} {
			if d := eval(cmd); d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		}
		for _, cmd := range []string{
			"ls &> /etc/both.txt",
			"git status 2>&1 > /etc/x",
			"ls > /etc/x 2>&1",
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
	})

	t.Run("find mutating primaries denied", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"find . -name scratch -delete",
			"find . -name x -exec rm {} \\;",
			"find . -execdir sh -c 'rm' \\;",
			"find /tmp -name a -ok rm {} \\;",
			"find /tmp -name a -okdir rm {} \\;",
			"find /tmp -name a -fprint /etc/f",
			"find /tmp -name a -fprint0 /etc/f",
			"find /tmp -name a -fprintf /etc/f %p",
			"find /tmp -name a -fls /etc/f",
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
		if d := eval("find /tmp -name a -print"); d.Decision != DecisionAllow {
			t.Fatalf("read-only find: %+v, want allow", d)
		}
	})

	t.Run("git branch limited to read-only invocations", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"git branch",
			"git branch -a",
			"git branch --all",
			"git branch -r",
			"git branch --remotes",
			"git branch -v",
			"git branch -vv",
			"git branch --list",
			"git branch --show-current",
			"git branch --contains abc123",
			"git branch --merged",
			"git branch --no-merged main",
			"git branch --format='%(refname:short)'",
			"git branch --sort=-committerdate",
		} {
			if d := eval(cmd); d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		}
		for _, cmd := range []string{
			"git branch -D feature-x",
			"git branch -d feature-x",
			"git branch -m old new",
			"git branch -M main",
			"git branch -c copy orig",
			"git branch -C a b",
			"git branch --delete feature-x",
			"git branch --move old new",
			"git branch --copy a b",
			"git branch --set-upstream-to=origin/x",
			"git branch -u origin/x",
			"git branch --unset-upstream",
			"git branch new-branch",
			"git branch --unknown-flag",
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
	})

	t.Run("opencode plugin gate covers unset lane with terminal", func(t *testing.T) {
		t.Parallel()
		// Cleanup item: the installed plugin must invoke the hook when
		// FLEET_LANE is unset but HC_TERMINAL_ID is present, matching the
		// other harnesses' hc-lookup path.
		want := `lane !== "fleet-orchestrator" && (lane || !process.env.HC_TERMINAL_ID)`
		if !strings.Contains(opencodePlugin, want) {
			t.Fatalf("opencode plugin gate missing condition %s", want)
		}
	})
}

func TestEvaluate_BackslashEscapes(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}
	eval := func(command string) Decision {
		return evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": command}}, env, nil)
	}

	t.Run("escaped quote does not defeat quote tracking", func(t *testing.T) {
		t.Parallel()
		// Regression (HIGH, round 2): bash treats \' outside quotes as a
		// literal quote; the scanner previously toggled inSingle on it, so the
		// substitution after it was considered inert while bash executed it.
		for _, cmd := range []string{
			`echo \'$(id -u)\'`,
			`echo \' && git push`,
			`echo \\$(id -u)`,   // \\ is a literal backslash; $(...) executes
			`echo \"$(id -u)\"`, // \" is a literal quote; $(...) still executes
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
	})

	t.Run("ANSI-C quoting fails closed against escaped-quote bypasses", func(t *testing.T) {
		t.Parallel()
		// Regression (HIGH, round 3): inside $'...', bash honors \' as an
		// escaped quote. Failing closed on $'...' blocks all three r3 bypass
		// payloads before substitution scanning or segment splitting.
		for _, cmd := range []string{
			`echo $'it\'s' $(id -u)`,
			"echo $'a\\'b' `id -u`",
			`echo $'x\'y' && git push origin main`,
		} {
			d := eval(cmd)
			if d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
			if !strings.Contains(d.Reason, "ANSI-C quoting") {
				t.Fatalf("%q: deny reason %q missing ANSI-C quoting", cmd, d.Reason)
			}
		}
	})

	t.Run("splitSegments stays synced on ANSI-C quoting and escaped quotes", func(t *testing.T) {
		t.Parallel()
		segs := splitSegments(`echo $'x\'y' && git push origin main`)
		if len(segs) != 2 || segs[1] != "git push origin main" {
			t.Fatalf("splitSegments(ANSI-C) = %#v, want [echo $'x\\'y', git push origin main]", segs)
		}
		segs2 := splitSegments(`echo \' && git push origin main`)
		if len(segs2) != 2 || segs2[1] != "git push origin main" {
			t.Fatalf("splitSegments(escaped quote) = %#v, want [echo \\', git push origin main]", segs2)
		}
	})

	t.Run("legitimately quoted literals stay allowed", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			`echo 'it'\''s fine'`,          // embedding idiom: $(...) absent
			`echo 'literal $(id -u) here'`, // substitution inert inside single quotes
			`echo a\&b`,                    // \& is a literal &, not a separator
			`echo a\;b`,                    // \; is a literal ;, not a separator
			`echo a\>b`,                    // \> is a literal >, not a redirect
		} {
			if d := eval(cmd); d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		}
	})

	t.Run("agy CommandLine arg key is parsed, not failed closed", func(t *testing.T) {
		t.Parallel()
		in, err := ParseInput("agy", []byte(`{"toolCall":{"name":"run_command","args":{"CommandLine":"git status"}}}`))
		if err != nil {
			t.Fatalf("ParseInput() error: %v", err)
		}
		if got := argCommand(in.Args); got != "git status" {
			t.Fatalf("argCommand = %q, want %q", got, "git status")
		}
		d := evalWith(t, in, env, nil)
		if d.Decision != DecisionAllow {
			t.Fatalf("agy CommandLine read-only: %+v, want allow", d)
		}
	})

	t.Run("agy capital Path arg key is parsed from protojson, not failed closed", func(t *testing.T) {
		t.Parallel()
		in, err := ParseInput("agy", []byte(`{"toolCall":{"name":"write_file","args":{"Path":"/tmp/note.md"}}}`))
		if err != nil {
			t.Fatalf("ParseInput() error: %v", err)
		}
		if got := argPath(in.Args); got != "/tmp/note.md" {
			t.Fatalf("argPath = %q, want %q", got, "/tmp/note.md")
		}
		d := evalWith(t, in, env, nil)
		if d.Decision != DecisionAllow {
			t.Fatalf("agy capital Path tmp write: %+v, want allow", d)
		}
	})
}

func TestInstall_AgyHookNameNesting(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := Install(Options{Home: home, Stdout: io.Discard, Stderr: io.Discard}); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".gemini", "config", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// Antigravity hooks.json schema: each top-level key is a hook group name
	// mapping to its event configuration, not a bare event key.
	group, ok := doc["fleet-orchestrator-guard"].(map[string]any)
	if !ok {
		t.Fatalf("hooks.json missing fleet-orchestrator-guard group: %s", raw)
	}
	arr, ok := group["PreToolUse"].([]any)
	if !ok {
		t.Fatalf("fleet-orchestrator-guard.PreToolUse missing: %s", raw)
	}
	entry, ok := arr[0].(map[string]any)
	if !ok {
		t.Fatalf("entry not an object: %s", raw)
	}
	if entry["matcher"] != "write_file|edit_file|replace_file_content|multi_replace_file_content|write_to_file|run_command|search_web|read_url_content" {
		t.Fatalf("matcher = %v", entry["matcher"])
	}
	hook := entry["hooks"].([]any)[0].(map[string]any)
	if hook["command"] != "fleet hook pre-tool --harness agy" {
		t.Fatalf("command = %v", hook["command"])
	}

	// Idempotent: a second install must not duplicate the group entry.
	before := string(raw)
	if err := Install(Options{Home: home}); err != nil {
		t.Fatalf("second Install() error: %v", err)
	}
	raw2, _ := os.ReadFile(filepath.Join(home, ".gemini", "config", "hooks.json"))
	if string(raw2) != before {
		t.Fatalf("second Install rewrote agy hooks.json:\n%s\nvs\n%s", before, raw2)
	}
}

func TestEvaluate_OrchestratorFleetAndNonBlocking(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}

	tests := []struct {
		name       string
		command    string
		allow      bool
		wantSubstr string
	}{
		// Allowed zero-LLM command tabs (ADR-0021).
		{
			name:    "fleet run --help allowed",
			command: "fleet run --help",
			allow:   true,
		},
		{
			name:    "fleet run -- echo hi allowed",
			command: "fleet run -- echo hi",
			allow:   true,
		},
		{
			name:    "fleet run with flags and cmd allowed",
			command: "fleet run --tab-name tests -- go test ./...",
			allow:   true,
		},
		{
			name:    "fleet run bash python command tab allowed",
			command: `fleet run -- bash -lc "python3 -c 'print(1)'"`,
			allow:   true,
		},
		// Adjacent direct commands stay denied.
		{
			name:       "bare bash denied",
			command:    `bash -lc "python3 -c 'print(1)'"`,
			allow:      false,
			wantSubstr: "not on the orchestrator read-only allowlist",
		},
		{
			name:       "bare go test denied",
			command:    "go test ./...",
			allow:      false,
			wantSubstr: "build/test commands are hands-on work",
		},
		{
			name:       "bare env denied",
			command:    "env",
			allow:      false,
			wantSubstr: "not on the orchestrator read-only allowlist",
		},
		// Denied fleet subcommands (fail-closed + tailored nudges).
		{
			name:       "fleet await denied with async-yield nudge",
			command:    "fleet await t2k --timeout 60",
			allow:      false,
			wantSubstr: "fleet await blocks the coordinator turn; dispatch async with fleet new/send and yield the turn so fleet report wakes you",
		},
		{
			name:       "fleet agent-exec denied",
			command:    "fleet agent-exec --role coder",
			allow:      false,
			wantSubstr: "starts an interactive agent session directly",
		},
		{
			name:       "fleet setup denied",
			command:    "fleet setup",
			allow:      false,
			wantSubstr: "not allowed",
		},
		{
			name:    "fleet station serve allowed",
			command: "fleet station serve",
			allow:   true,
		},
		{
			name:       "fleet hook denied",
			command:    "fleet hook pre-tool --harness agy",
			allow:      false,
			wantSubstr: "not an orchestrator control command",
		},
		{
			name:       "bare fleet denied fail-closed",
			command:    "fleet",
			allow:      false,
			wantSubstr: "not on the orchestrator fast/async allowlist",
		},
		{
			name:       "unknown fleet subcommand denied fail-closed",
			command:    "fleet unknown",
			allow:      false,
			wantSubstr: `fleet subcommand "unknown" is not on the orchestrator fast/async allowlist`,
		},
		{
			name:    "fleet --help allowed",
			command: "fleet --help",
			allow:   true,
		},
		{
			name:    "fleet -h allowed",
			command: "fleet -h",
			allow:   true,
		},
		{
			name:       "fleet --help with extra arg denied",
			command:    "fleet --help ls",
			allow:      false,
			wantSubstr: `fleet flags before subcommand ("--help") are not allowed on the orchestrator allowlist`,
		},
		{
			name:       "fleet short flag before subcommand denied",
			command:    "fleet -v ls",
			allow:      false,
			wantSubstr: `fleet flags before subcommand ("-v") are not allowed on the orchestrator allowlist`,
		},

		// Allowed fast async control commands.
		{name: "fleet new allowed", command: "fleet new --role coder -- fix it", allow: true},
		{name: "fleet send allowed", command: "fleet send t2k status?", allow: true},
		{name: "fleet ls allowed", command: "fleet ls --all", allow: true},
		{name: "fleet mail inbox allowed", command: "fleet mail inbox --unread", allow: true},
		{name: "fleet busy allowed", command: "fleet busy --ttl 10m", allow: true},
		{name: "fleet report allowed", command: "fleet report done", allow: true},
		{name: "fleet ready-to-cycle allowed", command: "fleet ready-to-cycle --note ok", allow: true},
		{name: "fleet ready-to-close allowed", command: "fleet ready-to-close --note done", allow: true},
		{name: "fleet merge enqueue allowed", command: "fleet merge enqueue --commit /tmp/wt --base main --json", allow: true},
		{name: "fleet merge list allowed", command: "fleet merge list", allow: true},
		{name: "fleet merge run allowed", command: "fleet merge run", allow: true},
		{name: "fleet layout new-space allowed", command: "fleet layout new-space work", allow: true},
		{name: "fleet merge chained with shell mutation denied", command: "fleet merge list && touch /tmp/x", allow: false, wantSubstr: "file creation is hands-on work"},
		{name: "fleet ready-to-close chained with edit denied", command: "fleet ready-to-close && sed -i 's/a/b/' file.go", allow: false, wantSubstr: "in-place text editing"},

		// tail following flags denied; non-following allowed.
		{name: "tail -f denied", command: "tail -f /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail -Fn 20 denied", command: "tail -Fn 20 /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail -nf denied", command: "tail -nf /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail --follow denied", command: "tail --follow /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail --follow=descriptor denied", command: "tail --follow=descriptor /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail single-quoted -f denied", command: "tail '-f' /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail double-quoted --follow denied", command: `tail "--follow" /tmp/x`, allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail single-quoted -Fn denied", command: "tail '-Fn' 20 /tmp/x", allow: false, wantSubstr: "blocks the coordinator turn"},
		{name: "tail -n 20 allowed", command: "tail -n 20 /tmp/x", allow: true},
		{name: "tail -- -f allowed", command: "tail -- -f", allow: true},

		// Foreground wait commands denied with async-yield nudge.
		{
			name:       "sleep denied",
			command:    "sleep 5",
			allow:      false,
			wantSubstr: "foreground waits block the coordinator turn — dispatch async via fleet new/send and yield the turn",
		},
		{
			name:       "watch denied",
			command:    "watch fleet ls",
			allow:      false,
			wantSubstr: "foreground waits block the coordinator turn — dispatch async via fleet new/send and yield the turn",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": tc.command}}, env, nil)
			if tc.allow && d.Decision != DecisionAllow {
				t.Fatalf("command %q: decision = %+v, want allow", tc.command, d)
			}
			if !tc.allow {
				if d.Decision != DecisionDeny {
					t.Fatalf("command %q: decision = %+v, want deny", tc.command, d)
				}
				if tc.wantSubstr != "" && !strings.Contains(d.Reason, tc.wantSubstr) {
					t.Fatalf("command %q: reason %q missing %q", tc.command, d.Reason, tc.wantSubstr)
				}
				if !strings.Contains(d.Reason, "FLEET_ALLOW_DIRECT=1") {
					t.Fatalf("command %q: deny reason %q missing bypass hint", tc.command, d.Reason)
				}
			}
		})
	}
}

func TestEvaluate_OrchestratorWebResearchTools(t *testing.T) {
	t.Parallel()
	orchEnv := map[string]string{EnvLane: LaneOrchestrator}
	bypassEnv := map[string]string{EnvLane: LaneOrchestrator, EnvAllowDirect: "1"}
	workerEnv := map[string]string{EnvLane: "fleet-coder"}

	tools := []string{
		"search_web",
		"WebSearch",
		"WebFetch",
		"read_url_content",
		"web_search",
		"web_fetch",
	}

	for _, tool := range tools {
		t.Run("deny_"+tool, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: tool, Args: map[string]any{"query": "test"}}, orchEnv, nil)
			if d.Decision != DecisionDeny {
				t.Fatalf("tool %q in orchestrator: decision = %+v, want deny", tool, d)
			}
			for _, want := range []string{"web-research", "fleet new", "fleet send", "FLEET_ALLOW_DIRECT=1"} {
				if !strings.Contains(d.Reason, want) {
					t.Fatalf("tool %q deny reason %q missing %q", tool, d.Reason, want)
				}
			}
		})

		t.Run("bypass_"+tool, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: tool, Args: map[string]any{"query": "test"}}, bypassEnv, nil)
			if d.Decision != DecisionAllow {
				t.Fatalf("tool %q with FLEET_ALLOW_DIRECT=1: decision = %+v, want allow", tool, d)
			}
		})

		t.Run("worker_allow_"+tool, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: tool, Args: map[string]any{"query": "test"}}, workerEnv, nil)
			if d.Decision != DecisionAllow {
				t.Fatalf("tool %q in worker lane: decision = %+v, want allow", tool, d)
			}
		})
	}

	t.Run("case_and_whitespace_normalized", func(t *testing.T) {
		t.Parallel()
		for _, tool := range []string{"SEARCH_WEB", "  WebFetch  ", "READ_URL_CONTENT"} {
			if d := evalWith(t, Input{Tool: tool, Args: map[string]any{}}, orchEnv, nil); d.Decision != DecisionDeny {
				t.Fatalf("tool %q: decision = %+v, want deny", tool, d)
			}
		}
	})

	t.Run("fleet_station_and_run_allowed_while_direct_cmds_remain_blocked", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"fleet station reload",
			"fleet station serve",
			"fleet station status",
			"fleet run --help",
			"fleet run -- echo hi",
		} {
			if d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": cmd}}, orchEnv, nil); d.Decision != DecisionAllow {
				t.Fatalf("command %q: decision = %+v, want allow", cmd, d)
			}
		}
		for _, cmd := range []string{"git commit -m test", "bash -c true", "go test ./...", "env"} {
			if d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": cmd}}, orchEnv, nil); d.Decision != DecisionDeny {
				t.Fatalf("command %q: decision = %+v, want deny", cmd, d)
			}
		}
	})
}

// ---- Read-only inspection + route + git read-only commands ----

func TestEvaluate_OrchestratorReads(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}

	t.Run("kindRead allows direct inspection across /tmp, config, and repo", func(t *testing.T) {
		t.Parallel()
		tools := []string{"read_file", "read", "readfile", "grep", "glob", "search", "view_file", "view", "cat_file"}
		paths := []struct{ label, path string }{
			{"tmp", "/tmp/scratch/notes.md"},
			{"tmp opencode", "/tmp/opencode/brief.md"},
			{"local config", "~/.config/opencode/opencode.json"},
			{"gemini config", "~/.gemini/config/hooks.json"},
			{"fleet state", "/srv/x/.local/state/herdr-fleet/bridge/lin.md"},
			{"brain", "/srv/x/.gemini/antigravity-1/brain/notes.md"},
			{"repo file", "/srv/repo/main.go"},
		}
		for _, tool := range tools {
			for _, p := range paths {
				t.Run(tool+"_"+p.label, func(t *testing.T) {
					t.Parallel()
					in := Input{Tool: tool, Args: map[string]any{"file_path": p.path}}
					d := evalWith(t, in, env, nil)
					if d.Decision != DecisionAllow {
						t.Fatalf("tool %q read %q: %+v, want allow", tool, p.path, d)
					}
				})
			}
		}
	})

	t.Run("kindRead allows query-only search without explicit path", func(t *testing.T) {
		t.Parallel()
		for _, tool := range []string{"grep", "glob", "search"} {
			in := Input{Tool: tool, Args: map[string]any{"query": "x"}}
			d := evalWith(t, in, env, nil)
			if d.Decision != DecisionAllow {
				t.Fatalf("tool %q query-only: %+v, want allow", tool, d)
			}
		}
	})

	t.Run("writes stay blocked outside scratch", func(t *testing.T) {
		t.Parallel()
		for _, p := range []string{
			"/srv/repo/main.go",
			"~/.config/opencode/opencode.json",
			"~/.gemini/config/hooks.json",
		} {
			in := Input{Tool: "write_file", Args: map[string]any{"file_path": p, "content": "x"}}
			d := evalWith(t, in, env, nil)
			if d.Decision != DecisionDeny {
				t.Fatalf("write_file %q: %+v, want deny", p, d)
			}
		}
	})
}

func TestEvaluate_OrchestratorShellReadScoping(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}
	eval := func(command string) Decision {
		return evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": command}}, env, nil)
	}

	t.Run("read-only shell tools allow /tmp, config, and repo paths", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name, cmd string
		}{
			{"cat tmp", "cat /tmp/scratch/x.md"},
			{"cat local config", "cat ~/.config/opencode/opencode.json"},
			{"cat gemini config", "cat ~/.gemini/config/hooks.json"},
			{"cat fleet state", "cat /srv/x/.local/state/herdr-fleet/bridge/lin.md"},
			{"cat repo file", "cat /srv/repo/main.go"},
			{"rg tmp", "rg TODO /tmp/scratch/"},
			{"rg repo dir", "rg TODO /srv/repo/packages/"},
			{"zg query repo", "zg query --rg TODO /srv/repo/"},
			{"zg bare repo", "zg TODO /srv/repo/"},
			{"zg tmp", "zg TODO /tmp/scratch/"},
			{"zg local config", "zg foo ~/.config/"},
			{"zg status", "zg status"},
			{"find tmp", "find /tmp -name '*.go'"},
			{"find repo dir", "find /srv/repo -name '*.go'"},
			{"find dot", "find . -name '*.go'"},
			{"grep tmp", "grep TODO /tmp/scratch/file"},
			{"grep repo dir", "grep -r TODO /srv/repo/"},
			{"head tmp", "head -5 /tmp/scratch/file"},
			{"head repo file", "head -5 /srv/repo/main.go"},
			{"tail repo file", "tail -n 20 /srv/repo/main.go"},
			{"wc repo file", "wc -l /srv/repo/main.go"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if d := eval(tc.cmd); d.Decision != DecisionAllow {
					t.Fatalf("%q: %+v, want allow", tc.cmd, d)
				}
			})
		}
	})

	t.Run("mutating or blocking variants stay denied", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name, cmd string
		}{
			{"zg index", "zg index"},
			{"tail follow", "tail -f /tmp/scratch/log"},
			{"find delete", "find /tmp -name '*.tmp' -delete"},
			{"find exec", "find /srv/repo -exec rm {} +"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if d := eval(tc.cmd); d.Decision != DecisionDeny {
					t.Fatalf("%q: %+v, want deny", tc.cmd, d)
				}
			})
		}
	})
}

func TestEvaluate_OrchestratorGitPathArgs(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}
	eval := func(command string) Decision {
		return evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": command}}, env, nil)
	}

	t.Run("git read-only including ls-files and path args allowed", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name, cmd string
		}{
			{"git ls-files", "git ls-files"},
			{"git ls-files path", "git ls-files packages/fleet/"},
			{"git show colon path", "git show HEAD:bin/leak-guard.sh"},
			{"git show repo file", "git show HEAD:packages/fleet/internal/hooks/hooks.go"},
			{"git diff path", "git diff HEAD~1 -- packages/"},
			{"git log path", "git log -- packages/"},
			{"git show rev", "git show HEAD"},
			{"git log oneline", "git log --oneline -5"},
			{"git diff", "git diff"},
			{"git status", "git status"},
			{"git branch -a", "git branch -a"},
			{"git diff stat", "git diff --stat"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if d := eval(tc.cmd); d.Decision != DecisionAllow {
					t.Fatalf("%q: %+v, want allow", tc.cmd, d)
				}
			})
		}
	})
}

func TestEvaluate_OrchestratorFleetRoute(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}
	cases := []string{
		"fleet route --lane coder",
		"fleet route --lane coder --task 'refactor it'",
		"fleet route --lane mechanic",
		"fleet route --lane coder --json",
	}
	for _, cmd := range cases {
		t.Run(cmd, func(t *testing.T) {
			t.Parallel()
			d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": cmd}}, env, nil)
			if d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		})
	}
}

func TestEvaluate_WorkerLanes_UnrestrictedReads(t *testing.T) {
	t.Parallel()
	workerLanes := []string{"fleet-coder", "fleet-mechanic", "fleet-reviewer"}
	for _, lane := range workerLanes {
		t.Run(lane, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{EnvLane: lane}
			in := Input{Tool: "read_file", Args: map[string]any{"file_path": "/srv/repo/main.go"}}
			d := evalWith(t, in, env, nil)
			if d.Decision != DecisionAllow {
				t.Fatalf("worker lane %q read_file: %+v, want allow", lane, d)
			}
		})
	}
}

// ---- P0-1 + P2-12: allowlist, redirect stripping, git -C, argPath audit ----

func TestEvaluate_OrchestratorP0HooksHardening(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}
	eval := func(command string) Decision {
		return evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": command}}, env, nil)
	}

	t.Run("board and help allowed", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"fleet board ls",
			"fleet board next --swimlane station-core",
			"fleet board ls --json",
			"fleet help",
			"fleet help ls",
			"fleet --help",
			"fleet -h",
			"fleet --help 2>&1",
			"fleet -h 2>/dev/null",
		} {
			if d := eval(cmd); d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		}
	})

	t.Run("fd redirects stripped before subcommand extraction", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"fleet 2>/dev/null ls",
			"fleet 2>/dev/null board ls",
			"fleet 2>&1 help",
			"fleet ls 2>&1 1>&2",
			"git -C /repo status 2>&1",
			"git 2>/dev/null -C /repo diff --stat",
		} {
			if d := eval(cmd); d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		}

		// Bare fleet with fd redirect is still denied as bare fleet, not subcommand "2>&1".
		d := eval("fleet 2>&1")
		if d.Decision != DecisionDeny {
			t.Fatalf("fleet 2>&1: %+v, want deny", d)
		}
		if strings.Contains(d.Reason, `"2>&1"`) {
			t.Fatalf("fleet 2>&1: reason %q parsed redirect as subcommand", d.Reason)
		}
		if !strings.Contains(d.Reason, `fleet subcommand ""`) {
			t.Fatalf("fleet 2>&1: reason %q missing bare fleet subcommand error", d.Reason)
		}
	})

	t.Run("git -C read-only allowed, mutating still denied", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"git -C /repo status",
			"git -C /repo log --oneline -5",
			"git -C /repo diff --stat",
			"git -C /repo show HEAD",
			"git -C /repo branch -a",
			"git -C /repo -C subdir status",
			"git -C /repo rev-parse HEAD",
			"git -C /repo ls-files",
			"git -C /repo show HEAD:packages/fleet/internal/hooks/hooks.go",
			"git -C /repo diff HEAD~1 -- packages/",
			"git -C /repo log -- packages/",
		} {
			if d := eval(cmd); d.Decision != DecisionAllow {
				t.Fatalf("%q: %+v, want allow", cmd, d)
			}
		}
		for _, cmd := range []string{
			"git -C /repo commit -m x",
			"git -C /repo push origin main",
			"git -C /repo -C sub add -A",
			"git -C /repo branch -D feat",
			"git -C",
			"git -C /repo",
			"git -c core.pager=cat status",
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
	})

	t.Run("negative regressions stay denied", func(t *testing.T) {
		t.Parallel()
		for _, cmd := range []string{
			"fleet board add --title $(id)",
			"fleet board ls $(rm -rf /tmp/x)",
			"fleet 2>/etc/passwd",
			"fleet ls 2>/etc/passwd",
			"fleet --version",
			"fleet --help run",
			"fleet -v ls",
		} {
			if d := eval(cmd); d.Decision != DecisionDeny {
				t.Fatalf("%q: %+v, want deny", cmd, d)
			}
		}
	})
}

func TestEvaluate_AgyArgPathShapes(t *testing.T) {
	t.Parallel()
	env := map[string]string{EnvLane: LaneOrchestrator}

	cases := []struct {
		name    string
		payload string
		allow   bool
	}{
		{
			name:    "edit_file Path single edit scratch",
			payload: `{"toolCall":{"name":"edit_file","args":{"Path":"/tmp/a.go","Target":"x","Replacement":"y"}}}`,
			allow:   true,
		},
		{
			name:    "edit_file Path multi Edits repo denied with path",
			payload: `{"toolCall":{"name":"edit_file","args":{"Path":"/srv/repo/a.go","Edits":[{"Target":"x","Replacement":"y"}]}}}`,
			allow:   false,
		},
		{
			name:    "write_file Path Append scratch",
			payload: `{"toolCall":{"name":"write_file","args":{"Path":"/tmp/log.md","Content":"hi","Append":true}}}`,
			allow:   true,
		},
		{
			name:    "write_file Path Overwrite repo denied with path",
			payload: `{"toolCall":{"name":"write_file","args":{"Path":"/srv/repo/a.go","Content":"hi","Overwrite":true}}}`,
			allow:   false,
		},
		{
			name:    "replace_file_content TargetFile repo denied with path",
			payload: `{"toolCall":{"name":"replace_file_content","args":{"TargetFile":"/srv/repo/b.go"}}}`,
			allow:   false,
		},
		{
			name:    "multi_replace_file_content TargetFile scratch allowed",
			payload: `{"toolCall":{"name":"multi_replace_file_content","args":{"TargetFile":"/tmp/b.go"}}}`,
			allow:   true,
		},
		{
			name:    "read_file Path scratch allowed",
			payload: `{"toolCall":{"name":"read_file","args":{"Path":"/tmp/a.md","StartLine":1,"EndLine":20}}}`,
			allow:   true,
		},
		{
			name:    "read_file Path repo allowed",
			payload: `{"toolCall":{"name":"read_file","args":{"Path":"/srv/repo/a.go"}}}`,
			allow:   true,
		},
		{
			name:    "edit_file file_path repo denied with path",
			payload: `{"toolCall":{"name":"edit_file","args":{"file_path":"/srv/repo/c.go"}}}`,
			allow:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in, err := ParseInput("agy", []byte(tc.payload))
			if err != nil {
				t.Fatalf("ParseInput() error: %v", err)
			}
			d := evalWith(t, in, env, nil)
			if tc.allow && d.Decision != DecisionAllow {
				t.Fatalf("%s: %+v, want allow", tc.name, d)
			}
			if !tc.allow {
				if d.Decision != DecisionDeny {
					t.Fatalf("%s: %+v, want deny", tc.name, d)
				}
				if strings.Contains(d.Reason, "could not determine the target path") {
					t.Fatalf("%s: failed closed instead of extracting path: %s", tc.name, d.Reason)
				}
			}
		})
	}
}

// TestOrchestratorTemplateMatchesGuard prevents drift between the orchestrator
// lane prompt (templates/fleet-orchestrator.md) and the pre-tool guard policy:
// deterministic zero-LLM shell tasks use `fleet run` (allowed by the guard),
// while `mechanic` is reserved for LLM-assisted tasks and direct hands-on
// commands remain blocked.
func TestOrchestratorTemplateMatchesGuard(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "templates", "fleet-orchestrator.md"))
	if err != nil {
		t.Fatalf("read fleet-orchestrator.md: %v", err)
	}
	doc := string(raw)

	// Guard against "never run ... `fleet run`" reappearing in the template.
	if idx := strings.Index(doc, "never run"); idx >= 0 {
		section := doc[idx:]
		if end := strings.Index(section, "\n- "); end >= 0 {
			section = section[:end]
		}
		if strings.Contains(section, "fleet run") {
			t.Fatalf("fleet-orchestrator.md still forbids `fleet run` under 'never run': %q", section)
		}
	}

	// Verify the template states the zero-LLM `fleet run` vs LLM `mechanic` contract.
	if !strings.Contains(doc, "fleet run -- <cmd...>") || !strings.Contains(strings.ToLower(doc), "zero-llm") {
		t.Fatalf("fleet-orchestrator.md missing zero-LLM `fleet run -- <cmd...>` guidance")
	}
	if !strings.Contains(doc, "mechanic") {
		t.Fatalf("fleet-orchestrator.md missing `mechanic` role guidance for LLM tasks")
	}

	env := map[string]string{EnvLane: LaneOrchestrator}
	for _, cmd := range []string{
		"fleet run --help",
		"fleet run -- echo hi",
		"fleet run --tab-name tests -- go test ./...",
	} {
		if d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": cmd}}, env, nil); d.Decision != DecisionAllow {
			t.Fatalf("command %q: decision = %+v, want allow", cmd, d)
		}
	}
	for _, cmd := range []string{
		"bash -c true",
		"go test ./...",
		"env",
		"git commit -m test",
	} {
		if d := evalWith(t, Input{Tool: "Bash", Args: map[string]any{"command": cmd}}, env, nil); d.Decision != DecisionDeny {
			t.Fatalf("command %q: decision = %+v, want deny", cmd, d)
		}
	}
}
