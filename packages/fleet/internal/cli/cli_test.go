package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/agent"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/worktree"
)

type mockHC struct {
	calls     [][]string
	templates string
	lsJSON    string
	getByID   map[string]string
	readByID  map[string]string
	runJSON   string
}

func newMockHC() *mockHC {
	return &mockHC{
		templates: `{"templates":[{"name":"fleet-coder"},{"name":"fleet-mechanic"},{"name":"fleet-reviewer"},{"name":"fleet-orchestrator"}]}`,
		lsJSON:    `{"terminals":[]}`,
		getByID:   map[string]string{},
		readByID:  map[string]string{},
		runJSON:   `{"address":"t9","name":"x","state":"live"}`,
	}
}

func (m *mockHC) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	m.calls = append(m.calls, append([]string{}, args...))
	if len(args) == 0 {
		return nil, []byte("no args"), 2, nil
	}
	switch args[0] {
	case "server":
		return []byte(`{"version":"0.1.23-mock"}`), nil, 0, nil
	case "templates":
		return []byte(m.templates), nil, 0, nil
	case "ls":
		return []byte(m.lsJSON), nil, 0, nil
	case "get":
		if body, ok := m.getByID[args[1]]; ok {
			return []byte(body), nil, 0, nil
		}
		return []byte(`{"address":"t9","state":"live","first_message":{"sent":true}}`), nil, 0, nil
	case "run":
		return []byte(m.runJSON), nil, 0, nil
	case "read":
		if len(args) > 1 {
			if body, ok := m.readByID[args[1]]; ok {
				return []byte(body), nil, 0, nil
			}
		}
		return []byte("screen ok\n"), nil, 0, nil
	case "send", "interrupt", "kill", "rm", "wait":
		return []byte("screen ok\n"), nil, 0, nil
	default:
		return nil, []byte("unhandled " + args[0]), 64, nil
	}
}

func (m *mockHC) countCmd(name string) int {
	n := 0
	for _, c := range m.calls {
		if len(c) > 0 && c[0] == name {
			n++
		}
	}
	return n
}

func (m *mockHC) findCall(name string) []string {
	for _, c := range m.calls {
		if len(c) > 0 && c[0] == name {
			return c
		}
	}
	return nil
}

func testDeps(mock *mockHC, envMap map[string]string, bins map[string]bool) (Deps, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	getenv := func(k string) string { return envMap[k] }
	lookPath := func(name string) (string, error) {
		if bins[name] {
			return "/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	deps := Deps{
		Client:   hc.New(mock),
		Stdout:   &stdout,
		Stderr:   &stderr,
		Getenv:   getenv,
		LookPath: lookPath,
		Sleep:    func(time.Duration) {},
		AgentEnv: agent.Env{
			Getenv:   getenv,
			LookPath: lookPath,
			Client:   hc.New(mock),
			Stderr:   &stderr,
		},
	}
	return deps, &stdout, &stderr
}

func TestDoctor(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")

	t.Run("passes with single claude harness", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := testDeps(newMockHC(), map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("got rc %d, out=%s", rc, out.String())
		}
		if !strings.Contains(out.String(), "harnesses: claude") {
			t.Fatalf("unexpected output: %s", out.String())
		}
	})

	t.Run("fails with zero harnesses", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := testDeps(newMockHC(), map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc == 0 {
			t.Fatalf("expected failure, got out=%s", out.String())
		}
	})

	t.Run("fails when templates missing", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.templates = `{"templates":[{"name":"fleet-coder"}]}`
		deps, out, _ := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true, "gemini": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc == 0 || !strings.Contains(out.String(), "fleet-reviewer") {
			t.Fatalf("expected missing template failure, rc=%d out=%s", rc, out.String())
		}
	})
}

func TestNew_AtomicLabelsBriefAliasAndFallbacks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	emptyCfg := filepath.Join(dir, "empty.cfg")
	briefPath := filepath.Join(dir, "task.md")
	if err := os.WriteFile(briefPath, []byte("## Goal\nFix bug 42\n"), 0o600); err != nil {
		t.Fatalf("write brief: %v", err)
	}

	t.Run("atomic labels and brief with --json", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, out, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{
			"new", "--name", "fl0-coder-1", "--role", "reviewer",
			"--harness", "claude", "--model", "sonnet",
			"--brief", briefPath, "--cwd", "/repo", "--json",
		}, deps)
		if rc != 0 {
			t.Fatalf("got rc %d, stderr=%s", rc, stderr.String())
		}
		var rec struct {
			Address  string `json:"address"`
			Lane     string `json:"lane"`
			Harness  string `json:"harness"`
			Model    string `json:"model"`
			TaskSent string `json:"task_sent"`
		}
		if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
			t.Fatalf("invalid json %q: %v", out.String(), err)
		}
		if rec.Lane != "fleet-reviewer" || rec.Harness != "claude" || rec.Model != "sonnet" || rec.TaskSent != "auto" {
			t.Fatalf("unexpected record: %+v", rec)
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		for _, want := range []string{
			"--label fleet=1",
			"--label fleet.gen=1",
			"--label fleet.lane=fleet-reviewer",
			"--label fleet.harness=claude",
			"--label fleet.model=sonnet",
			"Fix bug 42",
			"fleet report",
		} {
			if !strings.Contains(runArgs, want) {
				t.Errorf("run args %q missing %q", runArgs, want)
			}
		}
	})

	t.Run("gen-cap refuses with exit 3", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","labels":{"fleet.gen":"2"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"new", "--", "task"}, deps)
		if rc != 3 || !strings.Contains(stderr.String(), "generation 2 reached cap") {
			t.Fatalf("got rc=%d stderr=%q", rc, stderr.String())
		}
	})

	t.Run("max-tabs refuses with exit 3", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl0-coder-1","state":"live"}]}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"new", "--max-tabs", "1", "--", "task"}, deps)
		if rc != 3 || !strings.Contains(stderr.String(), "--max-tabs 1") {
			t.Fatalf("got rc=%d stderr=%q", rc, stderr.String())
		}
	})

	t.Run("status-silent fallback sends exactly once", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t9"] = `{"address":"t9","state":"live","first_message":{"sent":false}}`
		deps, out, _ := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HERDR_FLEET_SETTLE": "2"}, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"new", "--json", "--", "silent task"}, deps)
		if rc != 0 || !strings.Contains(out.String(), `"task_sent":"fallback"`) {
			t.Fatalf("got rc=%d out=%s", rc, out.String())
		}
		if got := mock.countCmd("send"); got != 1 {
			t.Fatalf("expected 1 fallback send, got %d", got)
		}
	})

	t.Run("duplicate-send guard skips fallback when task is already on screen", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t9"] = `{"address":"t9","state":"live","first_message":{"sent":false}}`
		deps, out, _ := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HERDR_FLEET_SETTLE": "0"}, map[string]bool{"hc": true})
		// mock read returns "screen ok\n"; match that fingerprint on screen.
		rc := Run(context.Background(), []string{"new", "--json", "--", "screen ok"}, deps)
		if rc != 0 || !strings.Contains(out.String(), `"task_sent":"delivered-unreported"`) {
			t.Fatalf("got rc=%d out=%s", rc, out.String())
		}
		if got := mock.countCmd("send"); got != 0 {
			t.Fatalf("expected 0 fallback sends when fingerprint present, got %d", got)
		}
	})

	t.Run("worklog-context and --lineage wire labels and brief", func(t *testing.T) {
		t.Parallel()
		ctxPath := filepath.Join(dir, "wl.json")
		if err := os.WriteFile(ctxPath, []byte(`{"slug":"demo","summary":"Fix hydration","next_action":"Run tests"}`), 0o600); err != nil {
			t.Fatalf("write wl.json: %v", err)
		}
		mock := newMockHC()
		deps, out, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"new", "--lineage", "lin-42", "--worklog-context", ctxPath, "--json"}, deps)
		if rc != 0 {
			t.Fatalf("got rc=%d stderr=%s", rc, stderr.String())
		}
		if !strings.Contains(out.String(), `"lineage":"lin-42"`) {
			t.Fatalf("missing lineage in json: %s", out.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if !strings.Contains(runArgs, "--label fleet.lineage=lin-42") || !strings.Contains(runArgs, "Fix hydration") {
			t.Fatalf("unexpected run args: %s", runArgs)
		}
	})

	t.Run("inherits herdr.space from parent terminal", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","labels":{"fleet.gen":"0","herdr.space":"sp123"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HC_TERMINAL_ID": "t16"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "task"}, deps); rc != 0 {
			t.Fatalf("got rc=%d stderr=%s", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if !strings.Contains(runArgs, "--label herdr.space=sp123") {
			t.Fatalf("expected inherited herdr.space label, got: %s", runArgs)
		}
	})

	t.Run("--no-space suppresses herdr.space inheritance", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","labels":{"fleet.gen":"0","herdr.space":"sp123"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HC_TERMINAL_ID": "t16"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--no-space", "--", "task"}, deps); rc != 0 {
			t.Fatalf("got rc=%d stderr=%s", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if strings.Contains(runArgs, "herdr.space") {
			t.Fatalf("expected herdr.space suppressed, got: %s", runArgs)
		}
	})

	t.Run("explicit --label herdr.space is not duplicated", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","labels":{"fleet.gen":"0","herdr.space":"sp123"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HC_TERMINAL_ID": "t16"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--label", "herdr.space=sp999", "--", "task"}, deps); rc != 0 {
			t.Fatalf("got rc=%d stderr=%s", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if got := strings.Count(runArgs, "herdr.space="); got != 1 || !strings.Contains(runArgs, "herdr.space=sp999") {
			t.Fatalf("expected single explicit herdr.space=sp999, got: %s", runArgs)
		}
	})

	t.Run("early exit returns exit 4", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t9"] = `{"address":"t9","state":"exited","first_message":{"sent":false}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg, "HERDR_FLEET_SETTLE": "2"}, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"new", "--", "bad"}, deps)
		if rc != 4 || !strings.Contains(stderr.String(), "exited before readiness") {
			t.Fatalf("got rc=%d stderr=%q", rc, stderr.String())
		}
	})
}

func TestListReportStopCloseAndSetup(t *testing.T) {
	t.Parallel()

	t.Run("ls filters fleet names and enriches labels", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"shell","state":"live"},{"address":"t2","name":"fl0-coder-1","state":"live"}]}`
		mock.getByID["t2"] = `{"address":"t2","labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.harness":"claude","fleet.model":"sonnet"}}`
		deps, out, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"ls"}, deps); rc != 0 {
			t.Fatalf("ls rc=%d", rc)
		}
		if strings.Contains(out.String(), "shell") {
			t.Fatalf("ls leaked non-fleet terminal: %s", out.String())
		}
		if !strings.Contains(out.String(), "fl0-coder-1") || !strings.Contains(out.String(), "claude") || !strings.Contains(out.String(), "sonnet") {
			t.Fatalf("ls missing columns: %s", out.String())
		}
	})

	t.Run("report sends to parent and refuses parentless", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","parent":"t1"}`
		deps, _, _ := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "done", "ok"}, deps); rc != 0 {
			t.Fatalf("report rc=%d", rc)
		}
		sendArgs := mock.findCall("send")
		if len(sendArgs) != 3 || sendArgs[1] != "t1" || sendArgs[2] != "done ok" {
			t.Fatalf("unexpected send call: %v", sendArgs)
		}

		mock.getByID["t7"] = `{"address":"t7","parent":""}`
		if rc := Run(context.Background(), []string{"report", "x"}, deps); rc != 3 {
			t.Fatalf("parentless report got rc=%d, want 3", rc)
		}
	})

	t.Run("stop interrupts and close kills then removes", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"stop", "fl0-coder-1"}, deps); rc != 0 {
			t.Fatalf("stop rc=%d", rc)
		}
		if mock.countCmd("interrupt") != 1 {
			t.Fatalf("expected interrupt call")
		}
		if rc := Run(context.Background(), []string{"close", "fl0-coder-1"}, deps); rc != 0 {
			t.Fatalf("close rc=%d", rc)
		}
		if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 {
			t.Fatalf("expected kill and rm calls")
		}
	})

	t.Run("setup links templates idempotently", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		src := filepath.Join(base, "src")
		dst := filepath.Join(base, "dst")
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatalf("mkdir src: %v", err)
		}
		for _, name := range requiredTemplates {
			if err := os.WriteFile(filepath.Join(src, name+".md"), []byte("# "+name+"\n"), 0o644); err != nil {
				t.Fatalf("write template: %v", err)
			}
		}
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_TEMPLATE_SRC": src,
			"HERDR_TEMPLATE_DIR": dst,
		}, map[string]bool{})

		if rc := Run(context.Background(), []string{"setup", "--dry-run"}, deps); rc != 0 {
			t.Fatalf("dry-run rc=%d", rc)
		}
		if _, err := os.Stat(dst); err == nil {
			t.Fatalf("dry-run should not create dst")
		}
		out.Reset()
		if rc := Run(context.Background(), []string{"setup"}, deps); rc != 0 {
			t.Fatalf("setup rc=%d", rc)
		}
		out.Reset()
		if rc := Run(context.Background(), []string{"setup"}, deps); rc != 0 || out.Len() != 0 {
			t.Fatalf("second setup should be idempotent, rc=%d out=%q", rc, out.String())
		}
	})
}

func TestAwaitTreeAndTelemetry(t *testing.T) {
	t.Parallel()

	t.Run("await forwards hc wait args", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"await", "--children", "any", "--timeout", "5"}, deps); rc != 0 {
			t.Fatalf("await rc=%d", rc)
		}
		waitArgs := mock.findCall("wait")
		if len(waitArgs) != 5 || waitArgs[1] != "--children" || waitArgs[2] != "any" {
			t.Fatalf("unexpected wait args: %v", waitArgs)
		}
	})

	t.Run("await --pr invokes gh pr checks --watch", func(t *testing.T) {
		t.Parallel()
		var gotBin string
		var gotArgs []string
		deps, _, _ := testDeps(newMockHC(), map[string]string{}, map[string]bool{})
		deps.ExecCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			gotBin = name
			gotArgs = args
			return []byte("all green\n"), nil, 0, nil
		}
		if rc := Run(context.Background(), []string{"await", "--pr", "42", "--repo", "o/r"}, deps); rc != 0 {
			t.Fatalf("await --pr rc=%d", rc)
		}
		if gotBin != "gh" || strings.Join(gotArgs, " ") != "pr checks 42 --watch --repo o/r" {
			t.Fatalf("got %s %v", gotBin, gotArgs)
		}
	})

	t.Run("tree renders parent child hierarchy", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl0-orchestrator-1","state":"live"},{"address":"t2","name":"fl1-coder-1","state":"live"}]}`
		mock.getByID["t1"] = `{"address":"t1","labels":{"fleet.gen":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"root-lin","fleet.harness":"opencode"}}`
		mock.getByID["t2"] = `{"address":"t2","parent":"t1","labels":{"fleet.gen":"2","fleet.lane":"fleet-coder","fleet.lineage":"root-lin","fleet.harness":"agy"}}`
		deps, out, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"tree"}, deps); rc != 0 {
			t.Fatalf("tree rc=%d", rc)
		}
		lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "fl0-orchestrator-1") || !strings.HasPrefix(lines[1], "  fl1-coder-1") {
			t.Fatalf("unexpected tree output:\n%s", out.String())
		}
	})

	t.Run("telemetry returns unknown for agy", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t2"] = `{"address":"t2","labels":{"fleet.harness":"agy"}}`
		deps, out, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"telemetry", "t2", "--json"}, deps); rc != 0 {
			t.Fatalf("telemetry rc=%d", rc)
		}
		if !strings.Contains(out.String(), `"state":"unknown"`) || !strings.Contains(out.String(), `"has_tokens":false`) {
			t.Fatalf("unexpected telemetry json: %s", out.String())
		}
	})
}

func TestCycle_RefusalsAndDryRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	emptyCfg := filepath.Join(dir, "empty.cfg")

	tests := []struct {
		name           string
		args           []string
		setupMock      func(m *mockHC)
		holdLock       string
		wantRC         int
		wantErrSubstr  string
		wantOutSubstr  string
		wantKillCount  int
		wantRunCount   int
		wantStateClean bool
	}{
		{
			name: "refuses unknown telemetry (agy) without --force",
			args: []string{"cycle", "fl0-coder-1"},
			setupMock: func(m *mockHC) {
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-agy","fleet.harness":"agy"}}`
			},
			wantRC:         3,
			wantErrSubstr:  "state=unknown",
			wantKillCount:  0,
			wantRunCount:   0,
			wantStateClean: true,
		},
		{
			name: "refuses below-threshold opencode without --force",
			args: []string{"cycle", "fl0-coder-1"},
			setupMock: func(m *mockHC) {
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-oc","fleet.harness":"opencode"}}`
				m.readByID["t4"] = "18.0K (2%) · $0.00\n"
			},
			wantRC:         3,
			wantErrSubstr:  "does not need cycle",
			wantKillCount:  0,
			wantRunCount:   0,
			wantStateClean: true,
		},
		{
			name: "dry-run --json prints plan without touching terminals or state",
			args: []string{"cycle", "fl0-coder-1", "--dry-run", "--json"},
			setupMock: func(m *mockHC) {
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-dry","fleet.harness":"opencode","fleet.model":"m1","herdr.space":"sp7"}}`
				m.readByID["t4"] = "160.0K (16%) · $0.10\n"
			},
			wantRC:         0,
			wantOutSubstr:  `"dry_run":true`,
			wantKillCount:  0,
			wantRunCount:   0,
			wantStateClean: true,
		},
		{
			name: "lock contention refuses with exit 3",
			args: []string{"cycle", "fl0-coder-1", "--force"},
			setupMock: func(m *mockHC) {
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-locked","fleet.harness":"agy"}}`
			},
			holdLock:      "lin-locked",
			wantRC:        3,
			wantErrSubstr: "already locked",
			wantKillCount: 0,
			wantRunCount:  0,
		},
		{
			name: "duplicate live lineage refuses with exit 3",
			args: []string{"cycle", "fl0-coder-1", "--force"},
			setupMock: func(m *mockHC) {
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-dup","fleet.harness":"agy"}}`
				m.lsJSON = `{"terminals":[{"address":"t4","name":"fl0-coder-1","state":"live"},{"address":"t5","name":"fl0-coder-2","state":"live"}]}`
				m.getByID["t5"] = `{"address":"t5","name":"fl0-coder-2","labels":{"fleet.lineage":"lin-dup"}}`
			},
			wantRC:        3,
			wantErrSubstr: "already carries lineage lin-dup",
			wantKillCount: 0,
			wantRunCount:  0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateBase := t.TempDir()
			if tc.holdLock != "" {
				unlock, err := lineage.Lock(filepath.Join(stateBase, "herdr-fleet"), tc.holdLock)
				if err != nil {
					t.Fatalf("pre-lock: %v", err)
				}
				defer unlock()
			}
			mock := newMockHC()
			tc.setupMock(mock)
			deps, out, stderr := testDeps(mock, map[string]string{
				"HERDR_FLEET_CONFIG": emptyCfg,
				"XDG_STATE_HOME":     stateBase,
			}, map[string]bool{"hc": true})
			deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
				return nil, nil, 128, nil
			}

			rc := Run(context.Background(), tc.args, deps)
			if rc != tc.wantRC {
				t.Fatalf("got rc=%d, want %d (stdout=%q stderr=%q)", rc, tc.wantRC, out.String(), stderr.String())
			}
			if tc.wantErrSubstr != "" && !strings.Contains(stderr.String(), tc.wantErrSubstr) {
				t.Errorf("stderr %q missing %q", stderr.String(), tc.wantErrSubstr)
			}
			if tc.wantOutSubstr != "" && !strings.Contains(out.String(), tc.wantOutSubstr) {
				t.Errorf("stdout %q missing %q", out.String(), tc.wantOutSubstr)
			}
			if got := mock.countCmd("kill"); got != tc.wantKillCount {
				t.Errorf("kill count = %d, want %d", got, tc.wantKillCount)
			}
			if got := mock.countCmd("run"); got != tc.wantRunCount {
				t.Errorf("run count = %d, want %d", got, tc.wantRunCount)
			}
			if tc.wantStateClean {
				if _, err := os.Stat(filepath.Join(stateBase, "herdr-fleet", "lineage")); err == nil {
					t.Errorf("expected no lineage state directory to be created")
				}
			}
		})
	}
}

func TestCycle_ForcePreservesMetadataWorktreeAndRecordsHistory(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	trees := filepath.Join(base, "trees")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.email", "test@example.com")
	runGit(repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")

	wt, err := worktree.Create(context.Background(), repo, trees, "fl0-coder-1")
	if err != nil {
		t.Fatalf("worktree.Create: %v", err)
	}
	// Dirty tracked file to verify worktree.Attach preserves edits and git status/diff appear in handoff.
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("dirty change\n"), 0o644); err != nil {
		t.Fatalf("modify README: %v", err)
	}

	briefPath := filepath.Join(base, "handoff.md")
	if err := os.WriteFile(briefPath, []byte("## Goal\nContinue widget refactor\n"), 0o600); err != nil {
		t.Fatalf("write brief: %v", err)
	}
	stateBase := filepath.Join(base, "state")
	emptyCfg := filepath.Join(base, "empty.cfg")

	mock := newMockHC()
	mock.runJSON = `{"address":"t12","name":"fl0-coder-1","state":"live"}`
	mock.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":` +
		mustJSONString(t, wt) + `,"labels":{"fleet.gen":"2","fleet.lane":"fleet-coder","fleet.lineage":"lin-99","fleet.harness":"agy","fleet.model":"gemini-helium-medium","fleet.worktree":` +
		mustJSONString(t, wt) + `,"herdr.space":"sp42"}}`
	mock.getByID["t12"] = `{"address":"t12","state":"live","first_message":{"sent":true}}`
	mock.lsJSON = `{"terminals":[{"address":"t4","name":"fl0-coder-1","state":"live"}]}`

	deps, out, stderr := testDeps(mock, map[string]string{
		"HERDR_FLEET_CONFIG": emptyCfg,
		"XDG_STATE_HOME":     stateBase,
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{
		"cycle", "fl0-coder-1", "--force", "--brief", briefPath, "--json",
	}, deps)
	if rc != 0 {
		t.Fatalf("cycle rc=%d, stdout=%q, stderr=%q", rc, out.String(), stderr.String())
	}

	var rec struct {
		OldAddress string `json:"old_address"`
		NewAddress string `json:"new_address"`
		Name       string `json:"name"`
		Lane       string `json:"lane"`
		Lineage    string `json:"lineage"`
		Gen        int    `json:"gen"`
		Parent     string `json:"parent"`
		Space      string `json:"space"`
		Harness    string `json:"harness"`
		Model      string `json:"model"`
		Worktree   string `json:"worktree"`
		Reason     string `json:"reason"`
		TaskSent   string `json:"task_sent"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("unmarshal cycle json %q: %v", out.String(), err)
	}
	if rec.OldAddress != "t4" || rec.NewAddress != "t12" || rec.Gen != 2 || rec.Parent != "t1" ||
		rec.Space != "sp42" || rec.Lineage != "lin-99" || rec.Harness != "agy" ||
		rec.Model != "gemini-helium-medium" || rec.Worktree != wt || rec.Reason != "forced" || rec.TaskSent != "auto" {
		t.Fatalf("unexpected cycle record: %+v", rec)
	}

	// Verify old terminal was killed and removed before spawning replacement.
	if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 || mock.countCmd("run") != 1 {
		t.Fatalf("expected 1 kill, 1 rm, 1 run; calls=%v", mock.calls)
	}

	runArgs := strings.Join(mock.findCall("run"), " ")
	for _, want := range []string{
		"--name fl0-coder-1",
		"--cwd " + wt,
		"--parent t1",
		"--label fleet=1",
		"--label fleet.gen=2",
		"--label fleet.lane=fleet-coder",
		"--label fleet.lineage=lin-99",
		"--label fleet.harness=agy",
		"--label fleet.model=gemini-helium-medium",
		"--label fleet.worktree=" + wt,
		"--label herdr.space=sp42",
		"Continuing lineage lin-99",
		"Continue widget refactor",
		"M README.md",
	} {
		if !strings.Contains(runArgs, want) {
			t.Errorf("run args missing %q:\n%s", want, runArgs)
		}
	}

	// Verify dirty edit in worktree survived untouched.
	gotReadme, err := os.ReadFile(filepath.Join(wt, "README.md"))
	if err != nil || string(gotReadme) != "dirty change\n" {
		t.Fatalf("worktree edit did not survive cycle: %q err=%v", string(gotReadme), err)
	}

	// Verify cycle history was recorded in <stateDir>/lineage/<id>.json.
	entries, err := lineage.ReadHistory(filepath.Join(stateBase, "herdr-fleet"), "lin-99")
	if err != nil {
		t.Fatalf("ReadHistory: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d history entries, want 1", len(entries))
	}
	if entries[0].OldAddress != "t4" || entries[0].NewAddress != "t12" || entries[0].Reason != "forced" || entries[0].Worktree != wt {
		t.Fatalf("unexpected history entry: %+v", entries[0])
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal(%q): %v", s, err)
	}
	return string(b)
}
