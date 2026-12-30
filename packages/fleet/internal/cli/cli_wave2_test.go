// ADR-0029 Wave 2 CLI tests (P0-2 mail inbox defaults, P0-3 route isolation,
// P1-10 uniform --help, P1-13 bridge soft warning). Isolated from cli_test.go
// to keep concurrent cli.go work conflict-free. All state lives under
// t.TempDir() via XDG_STATE_HOME / XDG_RUNTIME_DIR.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/bridge"
	"github.com/cheshirecode/fleet/internal/mail"
)

// wave2Env returns a fresh offline state env: no station daemon (empty
// XDG_RUNTIME_DIR), no HC_TERMINAL_ID unless the caller adds one. The second
// return is the fleet state dir under XDG_STATE_HOME.
func wave2Env(t *testing.T) (map[string]string, string) {
	t.Helper()
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "herdr-fleet")
	env := map[string]string{
		"XDG_STATE_HOME":  tmp,
		"XDG_RUNTIME_DIR": tmp,
	}
	return env, stateDir
}

func seedWave2Mailbox(t *testing.T, stateDir string, acked, unread int) []mail.Message {
	t.Helper()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var out []mail.Message
	for i := 0; i < acked; i++ {
		m, err := mail.Append(stateDir, "lin-w2", mail.Message{
			From:      "orch",
			To:        "lin-w2",
			Body:      fmt.Sprintf("acked %02d", i),
			CreatedAt: now.Add(-time.Duration(i+1) * time.Hour).UTC().Format(time.RFC3339),
			Delivered: true,
			Acked:     true,
		})
		if err != nil {
			t.Fatalf("seed acked: %v", err)
		}
		out = append(out, m)
	}
	for i := 0; i < unread; i++ {
		m, err := mail.Append(stateDir, "lin-w2", mail.Message{
			From:      "orch",
			To:        "lin-w2",
			Body:      fmt.Sprintf("unread %02d", i),
			CreatedAt: now.Add(-time.Duration(i+1) * time.Minute).UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("seed unread: %v", err)
		}
		out = append(out, m)
	}
	return out
}

// TestMailInbox_DefaultsUnreadAndLimit20 (ADR-0029 P0-2): bare `fleet mail
// inbox` shows the oldest 20 unread only; --limit 0 is unbounded; --all
// includes acked; a negative or invalid --limit exits 2; the truncation
// footer names the remaining count on non-JSON views only.
func TestMailInbox_DefaultsUnreadAndLimit20(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, args ...string) (int, string, string) {
		t.Helper()
		env, _ := wave2Env(t)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), append([]string{"mail", "inbox"}, args...), deps)
		return rc, out.String(), errOut.String()
	}

	t.Run("bare command: 20 unread, footer counts the rest", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seedWave2Mailbox(t, stateDir, 5, 25)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-w2", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		var resp struct {
			Messages []mail.Message `json:"messages"`
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (%q)", err, out.String())
		}
		if len(resp.Messages) != 20 {
			t.Fatalf("messages = %d, want 20 (default limit)", len(resp.Messages))
		}
		for _, m := range resp.Messages {
			if m.Acked {
				t.Fatalf("default view returned acked message %s, want unread only", m.ID)
			}
		}
	})

	t.Run("table mode footer counts hidden messages", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seedWave2Mailbox(t, stateDir, 5, 25)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-w2"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		if got := out.String(); !strings.Contains(got, "5 more messages hidden") || !strings.Contains(got, "--limit 0") {
			t.Fatalf("table output missing truncation footer in %q", got)
		}
	})

	t.Run("--limit 0 shows every unread", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seedWave2Mailbox(t, stateDir, 5, 25)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-w2", "--limit", "0", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		var resp struct {
			Messages []mail.Message `json:"messages"`
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Messages) != 25 {
			t.Fatalf("messages = %d, want 25 (limit 0 unbounded)", len(resp.Messages))
		}
	})

	t.Run("--all --limit 0 includes acked", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seedWave2Mailbox(t, stateDir, 5, 25)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-w2", "--all", "--limit", "0", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		var resp struct {
			Messages []mail.Message `json:"messages"`
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		acked := 0
		for _, m := range resp.Messages {
			if m.Acked {
				acked++
			}
		}
		if len(resp.Messages) != 30 || acked != 5 {
			t.Fatalf("messages=%d acked=%d, want 30/5 (--all with limit 0)", len(resp.Messages), acked)
		}
	})

	t.Run("--all bounded by the default limit", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seedWave2Mailbox(t, stateDir, 5, 25)
		deps, out, _ := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-w2", "--all", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		var resp struct {
			Messages []mail.Message `json:"messages"`
		}
		_ = json.Unmarshal(out.Bytes(), &resp)
		if len(resp.Messages) != 20 {
			t.Fatalf("messages = %d, want 20 (--all still bounded by the default limit)", len(resp.Messages))
		}
	})

	t.Run("negative and invalid --limit exit 2", func(t *testing.T) {
		t.Parallel()
		for _, bad := range [][]string{{"--limit", "-1"}, {"--limit=abc"}, {"--limit", ""}} {
			rc, _, stderr := run(t, append([]string{"--lineage", "lin-w2"}, bad...)...)
			if rc != 2 {
				t.Fatalf("--limit %v: rc = %d, want 2 (stderr=%q)", bad, rc, stderr)
			}
			if !strings.Contains(stderr, "invalid --limit") {
				t.Fatalf("stderr %q missing `invalid --limit`", stderr)
			}
		}
	})

	t.Run("json output stays footer-free", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		seedWave2Mailbox(t, stateDir, 0, 25)
		deps, out, _ := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-w2", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if strings.Contains(out.String(), "more messages hidden") {
			t.Fatalf("--json output must stay pure JSON without a footer: %q", out.String())
		}
	})
}

// TestRouteCLI_CrossLaneIgnoresOrchestratorLabels (ADR-0029 P0-3 through the
// CLI): an orchestrator terminal probing `fleet route --lane mechanic` gets
// the mechanic default, not its own labeled model; probing its own lane keeps
// the label.
func TestRouteCLI_CrossLaneIgnoresOrchestratorLabels(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"HERDR_FLEET_CONFIG": emptyCfgPath(t),
		"HC_TERMINAL_ID":     "t9r",
	}
	mock := newMockHC()
	mock.getByID["t9r"] = `{"address":"t9r","name":"t10r","state":"live","labels":{` +
		`"fleet.lane":"fleet-orchestrator","fleet.harness":"agy","fleet.model":"Orchestrator (Neon)"}}`

	run := func(t *testing.T, lane string) map[string]any {
		t.Helper()
		deps, out, errOut := testDeps(mock, env, map[string]bool{"hc": true, "agy": true, "opencode": true})
		rc := Run(context.Background(), []string{"route", "--lane", lane, "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q stdout=%q)", rc, errOut.String(), out.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("decode route json: %v (%q)", err, out.String())
		}
		return doc
	}

	t.Run("mechanic resolves the mechanic default", func(t *testing.T) {
		t.Parallel()
		doc := run(t, "mechanic")
		if doc["source"] != "router" {
			t.Fatalf("source = %v, want router (orchestrator labels must not leak onto mechanic)", doc["source"])
		}
		if doc["model"] != "Gemini Hydrogen (Medium)" {
			t.Fatalf("model = %v, want Gemini Hydrogen (Medium) (NOT the orchestrator label model)", doc["model"])
		}
		if doc["harness"] != "agy" {
			t.Fatalf("harness = %v, want agy", doc["harness"])
		}
	})

	t.Run("own lane keeps the label", func(t *testing.T) {
		t.Parallel()
		doc := run(t, "orchestrator")
		if doc["source"] != "label" {
			t.Fatalf("source = %v, want label (same-lane labels still apply)", doc["source"])
		}
		if doc["model"] != "Orchestrator (Neon)" {
			t.Fatalf("model = %v, want Orchestrator (Neon)", doc["model"])
		}
	})
}

// TestSweepCLI_ReportsCompactedMail proves the summary line carries the new
// counter from a real (non-dry) sweep run.
func TestSweepCLI_ReportsCompactedMail(t *testing.T) {
	t.Parallel()
	env, stateDir := wave2Env(t)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		if _, err := mail.Append(stateDir, "lin-w2", mail.Message{
			From:      "orch",
			To:        "lin-w2",
			Body:      "done",
			CreatedAt: now.Add(-30 * time.Hour).UTC().Format(time.RFC3339),
			Delivered: true,
			Acked:     true,
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
	rc := Run(context.Background(), []string{"sweep"}, deps)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
	}
	if !strings.Contains(out.String(), "compacted_mail=5") {
		t.Fatalf("sweep summary %q missing compacted_mail=5", out.String())
	}
}

// TestAllSubcommands_SupportHelpAndListAlias (ADR-0029 P1-10): every
// user-facing command answers -h and --help with exit 0, a "usage:" line on
// stdout, and an empty stderr; `fleet list` aliases `fleet ls`; `fleet new --
// --help` treats the flag as task text; `fleet status` gets the actionable
// hint. The table length guard keeps the list honest when commands are added.
func TestAllSubcommands_SupportHelpAndListAlias(t *testing.T) {
	t.Parallel()
	cases := []string{
		// top-level
		"doctor", "setup", "hook", "new", "run", "ls", "list", "get", "read",
		"send", "await", "tree", "telemetry", "cycle", "stop", "close",
		"report", "gen", "agent-exec", "route", "station", "mail", "who",
		"discover", "ready-to-cycle", "ready-to-close", "busy", "bridge",
		"merge", "layout", "sweep", "board",
		// nested subcommands
		"station start",
		"mail send", "mail inbox", "mail ack",
		"bridge write", "bridge read", "bridge check",
		"merge enqueue", "merge list", "merge run", "merge drop",
		"layout new-space", "layout rename", "layout pin-left",
		"board add", "board move", "board update", "board ls", "board next",
		"board compact", "board seed-hint",
	}
	if len(cases) < 52 {
		t.Fatalf("help table has %d cases, want >= 52 (inert-lane guard: the inventory shrank)", len(cases))
	}

	for _, name := range cases {
		for _, flag := range []string{"-h", "--help"} {
			args := append(strings.Fields(name), flag)
			env, _ := wave2Env(t)
			deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
			rc := Run(context.Background(), args, deps)
			if rc != 0 {
				t.Errorf("fleet %s %s: rc = %d, want 0 (stdout=%q stderr=%q)", name, flag, rc, out.String(), errOut.String())
				continue
			}
			if !strings.Contains(out.String(), "usage:") {
				t.Errorf("fleet %s %s: stdout %q missing usage:", name, flag, out.String())
			}
			if errOut.Len() != 0 {
				t.Errorf("fleet %s %s: stderr = %q, want empty", name, flag, errOut.String())
			}
		}
	}

	t.Run("fleet new -- --help keeps the flag as task text", func(t *testing.T) {
		t.Parallel()
		env, _ := wave2Env(t)
		deps, out, _ := testDeps(newMockHC(), env, map[string]bool{})
		_ = Run(context.Background(), []string{"new", "--", "--help"}, deps)
		if strings.Contains(out.String(), "usage:") {
			t.Fatalf("`fleet new -- --help` printed usage; text after -- is task body, not a flag")
		}
	})

	t.Run("fleet status names the real commands", func(t *testing.T) {
		t.Parallel()
		env, _ := wave2Env(t)
		deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"status"}, deps)
		if rc != 2 {
			t.Fatalf("fleet status rc = %d, want 2", rc)
		}
		got := errOut.String()
		if !strings.Contains(got, "fleet ls") || !strings.Contains(got, "fleet station status") {
			t.Fatalf("status hint %q missing the real command names", got)
		}
	})
}

// TestListAliasMatchesLS proves `fleet list` and `fleet ls` hit the same
// handler with identical output.
func TestListAliasMatchesLS(t *testing.T) {
	t.Parallel()
	env, _ := wave2Env(t)
	depsLS, outLS, errLS := testDeps(newMockHC(), env, map[string]bool{})
	rcLS := Run(context.Background(), []string{"ls"}, depsLS)
	depsList, outList, errList := testDeps(newMockHC(), env, map[string]bool{})
	rcList := Run(context.Background(), []string{"list"}, depsList)
	if rcLS != rcList || rcLS != 0 {
		t.Fatalf("rc ls=%d list=%d, want both 0 (err %q / %q)", rcLS, rcList, errLS.String(), errList.String())
	}
	if outLS.String() != outList.String() {
		t.Fatalf("stdout differs between `fleet ls` (%q) and `fleet list` (%q)", outLS.String(), outList.String())
	}
}

// TestBridgeCLI_SoftWarnAt80PercentAndHints (ADR-0011 §3-4 through the CLI):
// a 2,457 B note warns non-fatally on write/check (exit stays 0), --json
// carries near_cap, an over-cap check exits 3 with the distillation hint, and
// ready-to-cycle names `fleet station start` when the daemon is down.
func TestBridgeCLI_SoftWarnAt80PercentAndHints(t *testing.T) {
	t.Run("bridge write warns at 2457 bytes, exit 0", func(t *testing.T) {
		t.Parallel()
		env, _ := wave2Env(t)
		const gitHead = "abc1234"
		header := bridge.Format("lin-w2", "", gitHead, "", time.Now())
		body := strings.Repeat("a", bridge.SoftWarnBytes-len(header)-2)
		if len(body) <= 0 {
			t.Fatalf("fixture: header %d leaves no body room", len(header))
		}
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		// Pin git rev-parse so the formatted note size is deterministic.
		deps.ExecCmd = func(_ context.Context, name string, _ ...string) ([]byte, []byte, int, error) {
			if name != "git" {
				return nil, nil, 1, fmt.Errorf("unexpected exec %q", name)
			}
			return []byte(gitHead), nil, 0, nil
		}
		rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-w2", body}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (stderr=%q)", rc, errOut.String())
		}
		got := errOut.String()
		if !strings.Contains(got, "80%") || !strings.Contains(got, "worklog-memory") {
			t.Fatalf("stderr %q missing the 80%% soft warning", got)
		}
		if !strings.Contains(out.String(), "bridge: wrote lin-w2") {
			t.Fatalf("stdout %q missing the write line", out.String())
		}
	})

	t.Run("bridge write under the threshold stays silent", func(t *testing.T) {
		t.Parallel()
		env, _ := wave2Env(t)
		deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-small", "tiny note"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if errOut.Len() != 0 {
			t.Fatalf("stderr = %q, want empty below the soft threshold", errOut.String())
		}
	})

	t.Run("bridge check near cap warns on stderr and json carries near_cap", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		header := bridge.Format("lin-w2", "", "", "", time.Now())
		body := strings.Repeat("a", bridge.SoftWarnBytes-len(header)-2)
		if _, err := bridge.Write(stateDir, "lin-w2", "", "", body); err != nil {
			t.Fatalf("seed note: %v", err)
		}
		deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"bridge", "check", "--lineage", "lin-w2"}, deps)
		if rc != 0 {
			t.Fatalf("rc = %d, want 0 (near-cap is non-fatal)", rc)
		}
		if !strings.Contains(errOut.String(), "worklog-memory") {
			t.Fatalf("stderr %q missing the near-cap warning", errOut.String())
		}
		depsJSON, out, _ := testDeps(newMockHC(), env, map[string]bool{})
		if rc := Run(context.Background(), []string{"bridge", "check", "--lineage", "lin-w2", "--json"}, depsJSON); rc != 0 {
			t.Fatalf("json rc = %d, want 0", rc)
		}
		if !strings.Contains(out.String(), `"near_cap": true`) {
			t.Fatalf("json output %q missing near_cap", out.String())
		}
	})

	t.Run("bridge check over cap exits 3 with the distillation hint", func(t *testing.T) {
		t.Parallel()
		env, stateDir := wave2Env(t)
		overPath := filepath.Join(stateDir, "bridge", "lin-over.md")
		if err := os.MkdirAll(filepath.Dir(overPath), 0o755); err != nil {
			t.Fatalf("mkdir bridge dir: %v", err)
		}
		if err := os.WriteFile(overPath, []byte(strings.Repeat("a", bridge.MaxBytes+1)), 0o600); err != nil {
			t.Fatalf("seed over-cap file: %v", err)
		}
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"bridge", "check", "--lineage", "lin-over"}, deps)
		if rc != 3 {
			t.Fatalf("rc = %d, want 3 (over cap)", rc)
		}
		got := errOut.String()
		if !strings.Contains(got, "worklog-memory") || !strings.Contains(got, "fleet sweep") {
			t.Fatalf("stderr %q missing the over-cap hint", got)
		}
		if strings.Contains(out.String(), "warning") {
			t.Fatalf("stdout %q must keep the tabwriter clean", out.String())
		}
	})

	t.Run("ready-to-cycle with the daemon down names fleet station start", func(t *testing.T) {
		t.Parallel()
		env, _ := wave2Env(t)
		env["FLEET_LINEAGE"] = "lin-w2"
		deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"ready-to-cycle", "--note", "handoff"}, deps)
		if rc != 1 {
			t.Fatalf("rc = %d, want 1 (station unavailable)", rc)
		}
		if !strings.Contains(errOut.String(), "fleet station start") {
			t.Fatalf("stderr %q missing the actionable hint", errOut.String())
		}
	})
}
