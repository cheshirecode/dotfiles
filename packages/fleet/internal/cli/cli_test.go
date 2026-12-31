package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cheshirecode/fleet/internal/agent"
	"github.com/cheshirecode/fleet/internal/bridge"
	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/hooks"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/station"
	"github.com/cheshirecode/fleet/internal/worktree"
)

type mockHC struct {
	mu        sync.Mutex
	calls     [][]string
	templates string
	lsJSON    string
	getByID   map[string]string
	readByID  map[string]string
	runJSON   string
	connectFn func(stdin []byte) ([]byte, []byte, int, error)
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

func (m *mockHC) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	return m.RunWithInput(ctx, dir, nil, args...)
}

func (m *mockHC) RunWithInput(_ context.Context, _ string, stdin []byte, args ...string) ([]byte, []byte, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, append([]string{}, args...))
	if len(args) == 0 {
		return nil, []byte("no args"), 2, nil
	}
	switch args[0] {
	case "connect":
		if m.connectFn != nil {
			return m.connectFn(stdin)
		}
		return nil, []byte("connect not mocked"), 1, nil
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
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":false}}`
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
		if len(sendArgs) != 3 || sendArgs[1] != "t1" || sendArgs[2] != "[done] ok" {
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
		mock.getByID["fl0-coder-1"] = `{"address":"t9","name":"fl0-coder-1","state":"live","labels":{"fleet":"1"}}`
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
			"HOME":               filepath.Join(base, "home"),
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
		// Hooks install prints their own status lines every run; idempotence
		// for the template half means no further "linked template" lines.
		if rc := Run(context.Background(), []string{"setup"}, deps); rc != 0 || strings.Contains(out.String(), "linked template") {
			t.Fatalf("second setup should link nothing new, rc=%d out=%q", rc, out.String())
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
		deps.Getwd = func() (string, error) { return t.TempDir(), nil }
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

	t.Run("await --run passes --exit-status to gh run watch", func(t *testing.T) {
		t.Parallel()
		var gotBin string
		var gotArgs []string
		deps, _, _ := testDeps(newMockHC(), map[string]string{}, map[string]bool{})
		deps.Getwd = func() (string, error) { return t.TempDir(), nil }
		deps.ExecCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			gotBin = name
			gotArgs = args
			return nil, nil, 1, nil
		}
		if rc := Run(context.Background(), []string{"await", "--run", "98765", "--repo", "o/r"}, deps); rc != 1 {
			t.Fatalf("await --run rc=%d, want 1 (propagated from --exit-status)", rc)
		}
		if gotBin != "gh" || strings.Join(gotArgs, " ") != "run watch 98765 --exit-status --repo o/r" {
			t.Fatalf("got %s %v", gotBin, gotArgs)
		}
	})

	t.Run("await --run wraps gh with direnv exec . when .envrc exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".envrc"), []byte("export FOO=bar\n"), 0o600); err != nil {
			t.Fatalf("write .envrc: %v", err)
		}
		var gotBin string
		var gotArgs []string
		deps, _, _ := testDeps(newMockHC(), map[string]string{}, map[string]bool{})
		deps.Getwd = func() (string, error) { return dir, nil }
		deps.ExecCmd = func(_ context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			gotBin = name
			gotArgs = args
			return []byte("ok\n"), nil, 0, nil
		}
		if rc := Run(context.Background(), []string{"await", "--run", "12345", "--repo", "o/r"}, deps); rc != 0 {
			t.Fatalf("await --run with .envrc rc=%d", rc)
		}
		if gotBin != "direnv" || strings.Join(gotArgs, " ") != "exec . gh run watch 12345 --exit-status --repo o/r" {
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

	t.Run("telemetry text output includes reason turns and steps", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t3"] = `{"address":"t3","turn":30,"labels":{"fleet.harness":"opencode"}}`
		mock.readByID["t3"] = "18.0K (2%) · $0.00\n"
		deps, out, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"telemetry", "t3"}, deps); rc != 0 {
			t.Fatalf("telemetry text rc=%d", rc)
		}
		got := out.String()
		for _, want := range []string{"reason=turns", "turns=30", "steps=unknown"} {
			if !strings.Contains(got, want) {
				t.Fatalf("telemetry text output %q missing %q", got, want)
			}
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
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-agy","fleet.harness":"agy"}}`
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
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-oc","fleet.harness":"opencode"}}`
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
				m.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-dry","fleet.harness":"opencode","fleet.model":"m1","herdr.space":"sp7"}}`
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

	// Verify old terminal was killed and removed AFTER spawning replacement.
	if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 || mock.countCmd("run") != 1 {
		t.Fatalf("expected 1 kill, 1 rm, 1 run; calls=%v", mock.calls)
	}
	runIdx, killIdx, rmIdx := -1, -1, -1
	for i, c := range mock.calls {
		if len(c) == 0 {
			continue
		}
		switch c[0] {
		case "run":
			runIdx = i
		case "kill":
			killIdx = i
		case "rm":
			rmIdx = i
		}
	}
	if runIdx < 0 || killIdx < runIdx || rmIdx < runIdx {
		t.Fatalf("expected spawn-first order (run before kill/rm); runIdx=%d killIdx=%d rmIdx=%d calls=%v", runIdx, killIdx, rmIdx, mock.calls)
	}

	runArgs := strings.Join(mock.findCall("run"), " ")
	if strings.Contains(runArgs, "--parent ") {
		t.Errorf("expected cycle run to omit --parent, got:\n%s", runArgs)
	}
	for _, want := range []string{
		"--name fl2-coder-1",
		"--cwd " + wt,
		"--no-parent",
		"--outlive-parent",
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

type failingSendHC struct {
	*mockHC
	sendErr error
}

func (f *failingSendHC) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && args[0] == "send" && f.sendErr != nil {
		return nil, []byte(f.sendErr.Error()), 1, nil
	}
	return f.mockHC.Run(ctx, dir, args...)
}

func TestSettleAndDeliver_SendError(t *testing.T) {
	t.Parallel()
	mock := newMockHC()
	mock.getByID["t7"] = `{"address":"t7","state":"live","first_message":{"sent":false}}`
	mock.readByID["t7"] = "booting..."
	runner := &failingSendHC{mockHC: mock, sendErr: errors.New("terminal busy")}

	deps, _, stderr := testDeps(mock, map[string]string{}, map[string]bool{})
	deps.Client = hc.New(runner)

	method, ok := settleAndDeliver(context.Background(), "t7", "claude", config.NewEmpty(), "do work", "do work\nreport", deps)
	if ok || method != "" {
		t.Fatalf("settleAndDeliver() = (%q, %v), want (\"\", false)", method, ok)
	}
	if !strings.Contains(stderr.String(), "fallback send to t7 failed") {
		t.Fatalf("expected stderr error message, got %q", stderr.String())
	}
}

func TestCmdCycle_RecordCycleFailureWarnsLiveReplacement(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	// Make stateDir/lineage a regular file so lineage.RecordCycle fails after spawn.
	stateBase := filepath.Join(tmp, "state")
	if err := os.MkdirAll(filepath.Join(stateBase, "herdr-fleet"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// lineage.Lock creates lineage dir first, so make <lineageID>.json a directory
	// so ReadHistory fails after replacement is already spawned!
	linDir := filepath.Join(stateBase, "herdr-fleet", "lineage")
	if err := os.MkdirAll(filepath.Join(linDir, "lin-warn.json"), 0o700); err != nil {
		t.Fatalf("mkdir colliding history path: %v", err)
	}

	mock := newMockHC()
	mock.getByID["t4"] = `{"address":"t4","name":"fl1-coder-1","state":"live","parent":"t1","cwd":"` + tmp + `","labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-warn","fleet.harness":"claude"}}`
	mock.runJSON = `{"address":"t15","name":"fl1-coder-1","state":"live","first_message":{"sent":true}}`
	mock.getByID["t15"] = `{"address":"t15","name":"fl1-coder-1","state":"live","first_message":{"sent":true}}`

	envMap := map[string]string{
		"XDG_STATE_HOME": stateBase,
	}
	deps, _, stderr := testDeps(mock, envMap, map[string]bool{"hc": true})
	rc := Run(context.Background(), []string{"cycle", "t4", "--force"}, deps)
	if rc != 1 {
		t.Fatalf("cycle rc = %d, want 1 (stderr=%q)", rc, stderr.String())
	}
	out := stderr.String()
	for _, want := range []string{"fl1-coder-1", "t15", "already live", "duplicate-lineage"} {
		if !strings.Contains(out, want) {
			t.Errorf("stderr missing %q: %q", want, out)
		}
	}
}

func TestStationStatusAndStop_Absent(t *testing.T) {
	t.Parallel()
	rtDir := t.TempDir()
	mock := newMockHC()
	envMap := map[string]string{"XDG_RUNTIME_DIR": rtDir}

	deps, stdout, _ := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"station", "status"}, deps); rc != 1 {
		t.Fatalf("station status when absent = %d, want 1", rc)
	}
	if !strings.Contains(stdout.String(), "stopped") {
		t.Fatalf("station status stdout = %q, want 'stopped'", stdout.String())
	}

	deps2, stdout2, _ := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"station", "stop"}, deps2); rc != 0 {
		t.Fatalf("station stop when absent = %d, want 0 (idempotent)", rc)
	}
	if !strings.Contains(stdout2.String(), "stopped") {
		t.Fatalf("station stop stdout = %q, want 'stopped'", stdout2.String())
	}
}

func TestMailCLI_DirectFallback(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	envMap := map[string]string{
		"XDG_RUNTIME_DIR": filepath.Join(tmp, "rt"),
		"XDG_STATE_HOME":  filepath.Join(tmp, "state"),
		"HC_TERMINAL_ID":  "tW3",
	}
	mock := newMockHC()
	mock.lsJSON = `{"terminals":[{"address":"tW3","name":"fl1-mech-1","state":"live","labels":{"fleet.lineage":"lin-w3"}}]}`
	mock.getByID["tW3"] = `{"address":"tW3","name":"fl1-mech-1","state":"live","labels":{"fleet.lineage":"lin-w3"}}`

	// Send while station is down -> direct JSONL fallback
	deps, out, errBuf := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"mail", "send", "lin-w3", "hello", "from", "fallback", "--from", "lin-w1", "--json"}, deps); rc != 0 {
		t.Fatalf("mail send rc=%d stderr=%q", rc, errBuf.String())
	}
	var sendResp station.SendMailResponse
	if err := json.Unmarshal(out.Bytes(), &sendResp); err != nil {
		t.Fatalf("unmarshal send response: %v (%q)", err, out.String())
	}
	if sendResp.Delivered || sendResp.Message.To != "lin-w3" || sendResp.Message.Body != "hello from fallback" {
		t.Fatalf("unexpected send response: %+v", sendResp)
	}

	// Inbox defaults to caller's fleet.lineage label (lin-w3)
	deps, out, errBuf = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"mail", "inbox", "--unread", "--json"}, deps); rc != 0 {
		t.Fatalf("mail inbox rc=%d stderr=%q", rc, errBuf.String())
	}
	var inboxResp station.InboxResponse
	if err := json.Unmarshal(out.Bytes(), &inboxResp); err != nil {
		t.Fatalf("unmarshal inbox response: %v (%q)", err, out.String())
	}
	if len(inboxResp.Messages) != 1 || inboxResp.Messages[0].ID != sendResp.Message.ID {
		t.Fatalf("unexpected inbox response: %+v", inboxResp)
	}

	// Ack defaults to caller's fleet.lineage label
	deps, out, errBuf = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"mail", "ack", sendResp.Message.ID, "--json"}, deps); rc != 0 {
		t.Fatalf("mail ack rc=%d stderr=%q", rc, errBuf.String())
	}

	// Inbox --unread now empty
	deps, out, errBuf = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"mail", "inbox", "--unread", "--json"}, deps); rc != 0 {
		t.Fatalf("mail inbox after ack rc=%d stderr=%q", rc, errBuf.String())
	}
	var emptyResp station.InboxResponse
	if err := json.Unmarshal(out.Bytes(), &emptyResp); err != nil {
		t.Fatalf("unmarshal empty inbox: %v", err)
	}
	if len(emptyResp.Messages) != 0 {
		t.Fatalf("expected 0 unread messages after ack, got %+v", emptyResp.Messages)
	}
}

func TestWhoAndDiscoverCLI_WithLiveStation(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	rtDir := filepath.Join(tmp, "rt")
	stateDir := filepath.Join(tmp, "state")
	envMap := map[string]string{
		"XDG_RUNTIME_DIR": rtDir,
		"XDG_STATE_HOME":  stateDir,
		"HC_TERMINAL_ID":  "tC2",
	}

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[
		{"address":"tC","name":"fl0-orch-1","state":"live"},
		{"address":"tC2","name":"fl1-orch-1","parent":"tC","state":"live"},
		{"address":"tW1","name":"fl2-coder-1","parent":"tC2","state":"live"},
		{"address":"tW2","name":"fl2-rev-1","parent":"tC2","state":"live"},
		{"address":"tW3","name":"fl1-mech-1","parent":"tC","state":"live"}
	]}`
	mock.getByID["tC"] = `{"address":"tC","name":"fl0-orch-1","state":"live","labels":{"fleet.lineage":"lin-c","fleet.lane":"fleet-orchestrator"}}`
	mock.getByID["tC2"] = `{"address":"tC2","name":"fl1-orch-1","parent":"tC","state":"live","labels":{"fleet.lineage":"lin-c2","fleet.lane":"fleet-orchestrator"}}`
	mock.getByID["tW1"] = `{"address":"tW1","name":"fl2-coder-1","parent":"tC2","state":"live","labels":{"fleet.lineage":"lin-w1","fleet.lane":"fleet-coder","fleet.harness":"claude"}}`
	mock.getByID["tW2"] = `{"address":"tW2","name":"fl2-rev-1","parent":"tC2","state":"live","labels":{"fleet.lineage":"lin-w2","fleet.lane":"fleet-reviewer","fleet.harness":"codex"}}`
	mock.getByID["tW3"] = `{"address":"tW3","name":"fl1-mech-1","parent":"tC","state":"live","labels":{"fleet.lineage":"lin-w3","fleet.lane":"fleet-mechanic","fleet.harness":"opencode"}}`

	sockPath := station.SocketPath(func(k string) string { return envMap[k] })
	srv := station.NewServer(station.ServerConfig{
		HC:            hc.New(mock),
		StateDir:      filepath.Join(stateDir, "herdr-fleet"),
		SocketPath:    sockPath,
		FlushInterval: 50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	sc := station.NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := sc.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// station status -> exit 0
	deps, out, _ := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(ctx, []string{"station", "status", "--json"}, deps); rc != 0 {
		t.Fatalf("station status rc = %d, want 0", rc)
	}

	// who (scoped to tC2) -> [tW1, tW2]
	deps, out, errBuf := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(ctx, []string{"who", "--json"}, deps); rc != 0 {
		t.Fatalf("who rc=%d stderr=%q", rc, errBuf.String())
	}
	var scoped []station.Peer
	if err := json.Unmarshal(out.Bytes(), &scoped); err != nil {
		t.Fatalf("unmarshal who: %v", err)
	}
	if len(scoped) != 2 || scoped[0].Address != "tW1" || scoped[1].Address != "tW2" {
		t.Fatalf("who(tC2) = %+v, want [tW1, tW2]", scoped)
	}

	// who --all -> all 5 peers
	deps, out, _ = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(ctx, []string{"who", "--all", "--json"}, deps); rc != 0 {
		t.Fatalf("who --all rc=%d", rc)
	}
	var allPeers []station.Peer
	if err := json.Unmarshal(out.Bytes(), &allPeers); err != nil {
		t.Fatalf("unmarshal who --all: %v", err)
	}
	if len(allPeers) != 5 {
		t.Fatalf("who --all len = %d, want 5", len(allPeers))
	}

	// discover across subtrees (from tC2 finding tW3)
	deps, out, _ = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(ctx, []string{"discover", "opencode", "--role", "mechanic", "--json"}, deps); rc != 0 {
		t.Fatalf("discover rc=%d", rc)
	}
	var found []station.Peer
	if err := json.Unmarshal(out.Bytes(), &found); err != nil {
		t.Fatalf("unmarshal discover: %v", err)
	}
	if len(found) != 1 || found[0].Address != "tW3" {
		t.Fatalf("discover = %+v, want [tW3]", found)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("station serve error: %v", err)
	}
}

func TestCycle_SelfAndLiveChildrenSpawnFirst(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	envMap := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(tmp, "cfg"),
		"XDG_STATE_HOME":  stateDir,
		"HC_TERMINAL_ID":  "tOrch",
	}

	// Seed a bridge note checkpoint for the lineage (F1 fail-closed gate).
	if _, err := bridge.Write(filepath.Join(stateDir, "herdr-fleet"), "lin-orch", "test", "abc123", "orchestrator checkpoint"); err != nil {
		t.Fatalf("bridge.Write: %v", err)
	}

	// Queue unread mail for the orchestrator lineage.
	if _, err := mail.Append(filepath.Join(stateDir, "herdr-fleet"), "lin-orch", mail.Message{
		From: "lin-child",
		To:   "lin-orch",
		Body: "status update",
	}); err != nil {
		t.Fatalf("append mail: %v", err)
	}

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[` +
		`{"address":"tOrch","name":"fl0-orch-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"opencode"}},` +
		`{"address":"tChild","name":"fl1-coder-1","parent":"tOrch","state":"live","labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-child"}}` +
		`]}`
	mock.getByID["tOrch"] = `{"address":"tOrch","name":"fl0-orch-1","state":"live","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"opencode"}}`
	mock.getByID["tNew"] = `{"address":"tNew","name":"fl0-orchestrator-1","state":"live","first_message":{"sent":true}}`
	mock.readByID["tOrch"] = "160.0K (16%)"
	mock.runJSON = `{"address":"tNew","name":"fl0-orchestrator-1","state":"live"}`

	deps, stdout, stderr := testDeps(mock, envMap, map[string]bool{})
	rc := Run(context.Background(), []string{"cycle", "--self", "--keep-old", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("cycle --self --keep-old rc = %d, stderr=%s", rc, stderr.String())
	}

	var rec struct {
		OldAddress string `json:"old_address"`
		NewAddress string `json:"new_address"`
		OldKept    bool   `json:"old_kept"`
		Name       string `json:"name"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &rec); err != nil {
		t.Fatalf("decode cycle json: %v (raw=%s)", err, stdout.String())
	}
	if !rec.OldKept {
		t.Fatalf("expected old_kept=true, got %+v", rec)
	}
	if rec.OldAddress != "tOrch" || rec.NewAddress != "tNew" {
		t.Fatalf("unexpected addresses: %+v", rec)
	}
	if rec.Name == "fl0-orch-1" || !strings.HasPrefix(rec.Name, "fl0-") {
		t.Fatalf("expected fresh fl0-* name when keeping old, got %q", rec.Name)
	}
	if mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
		t.Fatalf("expected no kill/rm when --keep-old is passed, calls=%v", mock.calls)
	}
	runCall := mock.findCall("run")
	if runCall == nil {
		t.Fatalf("expected hc run call")
	}
	taskArg := runCall[len(runCall)-1]
	if !strings.Contains(taskArg, "fl1-coder-1") || !strings.Contains(taskArg, "tChild") {
		t.Fatalf("expected live child in cycle brief, got: %s", taskArg)
	}
	if !strings.Contains(taskArg, "1 unread message") {
		t.Fatalf("expected unread mail count in cycle brief, got: %s", taskArg)
	}
}

func TestStationStop_AlreadyStoppedAndRecycledPID(t *testing.T) {
	t.Parallel()
	// 1. Neither pid nor sock exists -> "already stopped".
	rtAbsent := t.TempDir()
	mock := newMockHC()
	deps, out, _ := testDeps(mock, map[string]string{"XDG_RUNTIME_DIR": rtAbsent}, map[string]bool{})
	if rc := Run(context.Background(), []string{"station", "stop"}, deps); rc != 0 {
		t.Fatalf("station stop absent rc = %d, want 0", rc)
	}
	if !strings.Contains(out.String(), "already stopped") {
		t.Fatalf("station stop absent stdout = %q, want 'already stopped'", out.String())
	}

	// 2. Recycled PID (non-station process) must NOT be signalled.
	rtRecycled := t.TempDir()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pidPath := filepath.Join(rtRecycled, "herdr-fleet", "station.pid")
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(pidPath, []byte(stringInt(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatalf("write pid: %v", err)
	}

	deps2, _, errBuf2 := testDeps(mock, map[string]string{"XDG_RUNTIME_DIR": rtRecycled}, map[string]bool{})
	if rc := Run(context.Background(), []string{"station", "stop"}, deps2); rc != 0 {
		t.Fatalf("station stop recycled pid rc = %d, want 0", rc)
	}
	// sleep process must still be alive!
	if !pidAlive(cmd.Process.Pid) {
		t.Fatalf("recycled non-station process %d was killed!", cmd.Process.Pid)
	}
	if !strings.Contains(errBuf2.String(), "does not appear to be a station process") {
		t.Fatalf("expected warning about non-station pid, got stderr=%q", errBuf2.String())
	}
}

func stringInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestCycle_RetiredPredecessorAndSpawnFirstFreshName(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	fleetStateDir := filepath.Join(stateDir, "herdr-fleet")
	envMap := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(tmp, "cfg"),
		"XDG_STATE_HOME":  stateDir,
	}

	// Seed a bridge note checkpoint for the lineage (F1 fail-closed gate).
	if _, err := bridge.Write(fleetStateDir, "lin-orch", "test", "abc123", "orchestrator checkpoint"); err != nil {
		t.Fatalf("bridge.Write: %v", err)
	}

	// Record an earlier cycle that retired tOld0 -> tCur (tOld0 stays live).
	if err := lineage.RecordCycle(fleetStateDir, "lin-orch", lineage.CycleEntry{
		OldAddress: "tOld0",
		NewAddress: "tCur",
		Reason:     "threshold",
		Timestamp:  "2026-12-23T14:00:00Z",
	}); err != nil {
		t.Fatalf("RecordCycle error: %v", err)
	}

	// tCur is gen=0 (so spawnFirst=true even though keepOld=false, no --self, no live children).
	mock := newMockHC()
	mock.lsJSON = `{"terminals":[` +
		`{"address":"tOld0","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"opencode"}},` +
		`{"address":"tCur","name":"fl0-orchestrator-2","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"opencode"}}` +
		`]}`
	mock.getByID["tCur"] = `{"address":"tCur","name":"fl0-orchestrator-2","state":"live","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"opencode"}}`
	mock.getByID["tNext"] = `{"address":"tNext","name":"fl0-orchestrator-3","state":"live","first_message":{"sent":true}}`
	mock.readByID["tCur"] = "170.0K (17%)"
	mock.runJSON = `{"address":"tNext","name":"fl0-orchestrator-3","state":"live"}`

	deps, stdout, stderr := testDeps(mock, envMap, map[string]bool{})
	rc := Run(context.Background(), []string{"cycle", "tCur", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("cycle tCur rc = %d, stderr=%s", rc, stderr.String())
	}

	var rec struct {
		OldAddress string `json:"old_address"`
		NewAddress string `json:"new_address"`
		OldKept    bool   `json:"old_kept"`
		Name       string `json:"name"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &rec); err != nil {
		t.Fatalf("decode cycle json: %v (raw=%s)", err, stdout.String())
	}
	if rec.OldKept {
		t.Fatalf("expected old_kept=false for spawnFirst && !keepOld, got %+v", rec)
	}
	if rec.Name != "fl0-orchestrator-3" {
		t.Fatalf("expected fresh non-colliding name fl0-orchestrator-3, got %q", rec.Name)
	}

	// Verify spawn-first order: run happens before kill/rm of tCur.
	runIdx, killIdx := -1, -1
	for i, c := range mock.calls {
		if len(c) == 0 {
			continue
		}
		if c[0] == "run" && runIdx == -1 {
			runIdx = i
		}
		if c[0] == "kill" && killIdx == -1 {
			killIdx = i
		}
	}
	if runIdx == -1 || killIdx == -1 || runIdx > killIdx {
		t.Fatalf("expected run before kill in spawn-first mode, runIdx=%d killIdx=%d calls=%v", runIdx, killIdx, mock.calls)
	}
}

func TestCycle_RefusesWorkingAndEmptyWithoutForce_AndIncludesBridgeNote(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateBase := filepath.Join(dir, "state")
	fleetState := filepath.Join(stateBase, "herdr-fleet")
	emptyCfg := filepath.Join(dir, "empty.cfg")

	if _, err := bridge.Write(fleetState, "lin-br", "slug-42", "abc123", "next: finish verification"); err != nil {
		t.Fatalf("bridge.Write error: %v", err)
	}

	for _, tc := range []struct {
		name   string
		status string
		wantRC int
	}{
		{"working refused", `,"status":{"state":"working"}`, 3},
		{"empty refused", ``, 3},
		{"idle allowed", `,"status":{"state":"idle"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := newMockHC()
			mock.getByID["fl0-coder-1"] = `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo"` + tc.status + `,"labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-br","fleet.harness":"opencode"}}`
			mock.readByID["t4"] = "175.0K (17%)\n"
			deps, out, stderr := testDeps(mock, map[string]string{
				"HERDR_FLEET_CONFIG": emptyCfg,
				"XDG_STATE_HOME":     stateBase,
			}, map[string]bool{"hc": true})
			deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
				return nil, nil, 128, nil
			}
			rc := Run(context.Background(), []string{"cycle", "fl0-coder-1", "--dry-run", "--json"}, deps)
			if rc != tc.wantRC {
				t.Fatalf("rc=%d, want %d (out=%q err=%q)", rc, tc.wantRC, out.String(), stderr.String())
			}
			if tc.wantRC == 0 {
				if !strings.Contains(out.String(), "slug-42") || !strings.Contains(out.String(), "next: finish verification") {
					t.Fatalf("expected bridge note in cycle brief, got: %s", out.String())
				}
			} else if !strings.Contains(stderr.String(), "fail-closed") {
				t.Fatalf("expected fail-closed refusal in stderr, got: %s", stderr.String())
			}
		})
	}
}

func TestBridgeCLI_WriteReadCheck(t *testing.T) {
	t.Parallel()
	stateBase := t.TempDir()
	envMap := map[string]string{"XDG_STATE_HOME": stateBase}

	// Missing note: read exits non-zero, check reports absent with exit 0.
	mock := newMockHC()
	deps, out, stderr := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"bridge", "read", "--lineage", "lin-miss"}, deps); rc == 0 {
		t.Fatalf("expected non-zero rc for absent bridge read")
	} else if !strings.Contains(stderr.String(), "absent") {
		t.Fatalf("expected absent message, got %q", stderr.String())
	}

	deps, out, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"bridge", "check", "--lineage", "lin-miss", "--json"}, deps); rc != 0 {
		t.Fatalf("check absent rc=%d, want 0 (err=%q)", rc, stderr.String())
	} else if !strings.Contains(out.String(), `"state": "absent"`) {
		t.Fatalf("expected state=absent, got %s", out.String())
	}

	// Write via stdin marker (-) succeeds.
	deps, out, stderr = testDeps(mock, envMap, map[string]bool{})
	deps.Stdin = strings.NewReader("handoff body")
	if rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-cli", "--worklog-slug", "wl-1", "-"}, deps); rc != 0 {
		t.Fatalf("bridge write rc=%d, err=%q", rc, stderr.String())
	}

	// Read prints content.
	deps, out, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"bridge", "read", "--lineage", "lin-cli"}, deps); rc != 0 {
		t.Fatalf("bridge read rc=%d, err=%q", rc, stderr.String())
	}
	if !strings.Contains(out.String(), "handoff body") || !strings.Contains(out.String(), "wl-1") {
		t.Fatalf("bridge read output = %q", out.String())
	}

	// Over-cap write returns exit 3.
	deps, out, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-big", strings.Repeat("x", bridge.MaxBytes+1)}, deps); rc != 3 {
		t.Fatalf("over-cap write rc=%d, want 3 (err=%q)", rc, stderr.String())
	}

	// Check over-cap file returns exit 3.
	bigFile := filepath.Join(t.TempDir(), "big.md")
	if err := os.WriteFile(bigFile, []byte(strings.Repeat("y", bridge.MaxBytes+5)), 0o600); err != nil {
		t.Fatal(err)
	}
	deps, out, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"bridge", "check", "--path", bigFile}, deps); rc != 3 {
		t.Fatalf("over-cap check rc=%d, want 3 (out=%q err=%q)", rc, out.String(), stderr.String())
	}
}

func TestDoctor_BridgeBudgetStates(t *testing.T) {
	t.Parallel()
	newDoctorMock := func() *mockHC {
		return newMockHC()
	}

	// 1. absent
	stateAbsent := t.TempDir()
	deps, out, _ := testDeps(newDoctorMock(), map[string]string{"XDG_STATE_HOME": stateAbsent}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor absent rc=%d, out=%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "bridge: absent") {
		t.Fatalf("expected bridge: absent, got %s", out.String())
	}

	// 2. ok
	stateOK := t.TempDir()
	if _, err := bridge.WriteRaw(filepath.Join(stateOK, "herdr-fleet"), "lin-1", "small"); err != nil {
		t.Fatal(err)
	}
	deps, out, _ = testDeps(newDoctorMock(), map[string]string{"XDG_STATE_HOME": stateOK}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor ok rc=%d, out=%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "bridge: ok (1)") {
		t.Fatalf("expected bridge: ok (1), got %s", out.String())
	}

	// 3. over-cap
	stateOver := t.TempDir()
	p, err := bridge.Path(filepath.Join(stateOver, "herdr-fleet"), "lin-over")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("z", bridge.MaxBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	deps, out, _ = testDeps(newDoctorMock(), map[string]string{"XDG_STATE_HOME": stateOver}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor over-cap rc=%d, want 1 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "bridge over-cap:") {
		t.Fatalf("expected bridge over-cap message, got %s", out.String())
	}
}

func TestDoctor_MCPServerStates(t *testing.T) {
	t.Parallel()
	// Log fixture is chronological: paper recovers (error → connected), gdrive
	// degrades (connected → error). Last event per server decides.
	writeLog := func(t *testing.T, lines ...string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "opencode.log")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// 1. broken-by-recency: gdrive's last event is a transport error → rc 1.
	deps, out, _ := testDeps(newMockHC(), map[string]string{
		"HERDR_OPENCODE_LOG": writeLog(t,
			`timestamp=2026-12-24T10:00:00.000Z level=WARN run=r1 message="mcp transport error" server=paper error="MCP server process exited with code 1"`,
			`timestamp=2026-12-24T10:30:00.000Z level=INFO run=r2 message="mcp connected" server=gdrive tools=4`,
			`timestamp=2026-12-24T11:00:00.000Z level=INFO run=r3 message="mcp connected" server=paper tools=49`,
			`timestamp=2026-12-24T12:00:00.000Z level=WARN run=r4 message="mcp transport error" server=gdrive error="boom boom"`,
		),
	}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor broken-mcp rc=%d, want 1 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "mcp broken: gdrive (boom boom)") {
		t.Fatalf("expected per-server broken line, got %s", out.String())
	}

	// 2. ok-by-recency: both servers end connected → rc 0, summary ok (2).
	deps, out, _ = testDeps(newMockHC(), map[string]string{
		"HERDR_OPENCODE_LOG": writeLog(t,
			`timestamp=2026-12-24T10:00:00.000Z level=WARN run=r1 message="mcp transport error" server=gdrive error="quoted error with spaces"`,
			`timestamp=2026-12-24T11:00:00.000Z level=INFO run=r2 message="mcp connected" server=gdrive tools=4`,
			`timestamp=2026-12-24T12:00:00.000Z level=INFO run=r3 message="mcp connected" server=paper tools=49`,
		),
	}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor ok-mcp rc=%d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "mcp: ok (2)") {
		t.Fatalf("expected mcp: ok (2), got %s", out.String())
	}

	// 3. absent: log file missing stays "absent", never reads as ok.
	deps, out, _ = testDeps(newMockHC(), map[string]string{
		"HERDR_OPENCODE_LOG": filepath.Join(t.TempDir(), "missing.log"),
	}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor absent-log rc=%d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "mcp: absent") {
		t.Fatalf("expected mcp: absent, got %s", out.String())
	}

	// 4. log exists but has no MCP events: also absent, not ok.
	deps, out, _ = testDeps(newMockHC(), map[string]string{
		"HERDR_OPENCODE_LOG": writeLog(t, `timestamp=2026-12-24T10:00:00.000Z level=INFO run=r1 message="server started"`),
	}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor no-mcp-events rc=%d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "mcp: absent") {
		t.Fatalf("expected mcp: absent without events, got %s", out.String())
	}

	// 5. quoted error values keep their spaces in the per-server detail.
	reports, found, err := scanMCPLog(writeLog(t,
		`timestamp=2026-12-24T10:00:00.000Z level=WARN run=r1 message="mcp transport error" server=worklog-memory error="MCP server process exited with code 127: node: not found"`,
	))
	if err != nil || !found || len(reports) != 1 {
		t.Fatalf("scanMCPLog() = %v, found=%v, err=%v", reports, found, err)
	}
	if reports[0].Detail != "MCP server process exited with code 127: node: not found" {
		t.Fatalf("Detail = %q, want full quoted error", reports[0].Detail)
	}
}

func TestDoctor_SkillFrontmatterBudget(t *testing.T) {
	t.Parallel()
	writeSkill := func(t *testing.T, xdg string, name, body string) {
		t.Helper()
		dir := filepath.Join(xdg, "opencode", "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	frontmatter := func(extra string) string {
		return "---\nname: demo\ndescription: small" + extra + "\n---\n\nbody\n"
	}

	// 1. under-cap → rc 0, skills: ok (1).
	xdgOK := t.TempDir()
	writeSkill(t, xdgOK, "demo", frontmatter(""))
	deps, out, _ := testDeps(newMockHC(), map[string]string{"XDG_CONFIG_HOME": xdgOK}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor skills-ok rc=%d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "skills: ok (1)") {
		t.Fatalf("expected skills: ok (1), got %s", out.String())
	}

	// 2. over-cap → rc 1 with the byte counts, not a token estimate.
	xdgOver := t.TempDir()
	overBody := "name: demo\ndescription: small" + strings.Repeat("x", skillFrontmatterMaxBytes)
	writeSkill(t, xdgOver, "demo", "---\n"+overBody+"\n---\n\nbody\n")
	wantBytes := len(overBody)
	deps, out, _ = testDeps(newMockHC(), map[string]string{"XDG_CONFIG_HOME": xdgOver}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor skills-over-cap rc=%d, want 1 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), fmt.Sprintf("skill frontmatter over-cap: %s (%d/%d bytes)",
		filepath.Join(xdgOver, "opencode", "skills", "demo", "SKILL.md"), wantBytes, skillFrontmatterMaxBytes)) {
		t.Fatalf("expected over-cap line with byte counts, got %s", out.String())
	}

	// 3. missing frontmatter is broken, never silently ok.
	xdgBroken := t.TempDir()
	writeSkill(t, xdgBroken, "demo", "no frontmatter here\n")
	deps, out, _ = testDeps(newMockHC(), map[string]string{"XDG_CONFIG_HOME": xdgBroken}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor skills-broken rc=%d, want 1 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "skill frontmatter broken:") {
		t.Fatalf("expected broken line, got %s", out.String())
	}

	// 4. no skill dirs at all → skills: absent, not ok.
	deps, out, _ = testDeps(newMockHC(), map[string]string{"XDG_CONFIG_HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor skills-absent rc=%d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "skills: absent") {
		t.Fatalf("expected skills: absent, got %s", out.String())
	}
}

func TestReadyToCycleAndBusyCLI_UnavailableAndOverCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envMap := map[string]string{
		"XDG_RUNTIME_DIR": dir,
		"XDG_STATE_HOME":  filepath.Join(dir, "state"),
		"FLEET_LINEAGE":   "lin-self",
	}
	mock := newMockHC()

	// Over-cap --note on ready-to-cycle returns exit 3 before calling station.
	deps, _, stderr := testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-cycle", "--note", strings.Repeat("a", bridge.MaxBytes+1)}, deps); rc != 3 {
		t.Fatalf("ready-to-cycle over-cap rc=%d, want 3 (err=%q)", rc, stderr.String())
	}

	// Station unreachable returns exit 1 for both ready-to-cycle and busy.
	deps, _, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-cycle", "--note", "safe"}, deps); rc != 1 {
		t.Fatalf("ready-to-cycle unavailable rc=%d, want 1 (err=%q)", rc, stderr.String())
	}
	deps, _, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"busy", "--ttl", "10m", "--reason", "testing"}, deps); rc != 1 {
		t.Fatalf("busy unavailable rc=%d, want 1 (err=%q)", rc, stderr.String())
	}

	// Invalid TTL over the cap (4h since the 2026-12-30 ADR-0024 amendment)
	// rejected with exit 2 before calling station.
	deps, _, stderr = testDeps(mock, envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"busy", "--ttl", "5h"}, deps); rc != 2 {
		t.Fatalf("busy ttl>4h rc=%d, want 2 (err=%q)", rc, stderr.String())
	}
}

func TestReadyToCloseCLI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envMap := map[string]string{
		"XDG_RUNTIME_DIR": dir,
		"XDG_STATE_HOME":  filepath.Join(dir, "state"),
		"FLEET_LINEAGE":   "lin-self",
	}
	readState := func(t *testing.T) map[string]station.RespawnState {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(envMap["XDG_STATE_HOME"], "respawn", "state.json"))
		if err != nil {
			t.Fatalf("read respawn state: %v", err)
		}
		var env struct {
			SchemaVersion int                             `json:"schema_version"`
			States        map[string]station.RespawnState `json:"states"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal respawn state: %v", err)
		}
		if env.SchemaVersion != station.SchemaVersion {
			t.Fatalf("respawn state schema_version=%d, want %d", env.SchemaVersion, station.SchemaVersion)
		}
		return env.States
	}

	// Station unreachable -> exit 1.
	deps, out, stderr := testDeps(newMockHC(), envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-close"}, deps); rc != 1 {
		t.Fatalf("ready-to-close unreachable rc=%d, want 1 (err=%q)", rc, stderr.String())
	}

	// Unknown option -> exit 2.
	deps, _, stderr = testDeps(newMockHC(), envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-close", "--bogus"}, deps); rc != 2 {
		t.Fatalf("ready-to-close unknown option rc=%d, want 2 (err=%q)", rc, stderr.String())
	}

	// Missing identity -> exit 2.
	noID := map[string]string{
		"XDG_RUNTIME_DIR": dir,
		"XDG_STATE_HOME":  filepath.Join(dir, "state"),
	}
	deps, _, stderr = testDeps(newMockHC(), noID, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-close"}, deps); rc != 2 {
		t.Fatalf("ready-to-close missing identity rc=%d, want 2 (err=%q)", rc, stderr.String())
	}

	// Success against a live in-process station -> exit 0 and persisted flag.
	getenv := func(k string) string { return envMap[k] }
	srv := station.NewServer(station.ServerConfig{
		HC:         hc.New(newMockHC()),
		StateDir:   envMap["XDG_STATE_HOME"],
		SocketPath: station.SocketPath(getenv),
	})
	sctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(sctx) }()
	client := station.NewClient(station.SocketPath(getenv))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(sctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	deps, out, stderr = testDeps(newMockHC(), envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-close", "--note", "final report sent"}, deps); rc != 0 {
		t.Fatalf("ready-to-close rc=%d, want 0 (err=%q)", rc, stderr.String())
	}
	if !strings.Contains(out.String(), "ready-to-close: ok key=lin-self") {
		t.Fatalf("unexpected output: %s", out.String())
	}
	doc := readState(t)
	if !doc["lin-self"].ReadyToClose {
		t.Fatalf("respawn state = %+v, want ready_to_close true", doc["lin-self"])
	}

	// fleet busy clears the ready_to_close flag.
	deps, _, stderr = testDeps(newMockHC(), envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"busy", "--ttl", "10m", "--reason", "one more thing"}, deps); rc != 0 {
		t.Fatalf("busy rc=%d, want 0 (err=%q)", rc, stderr.String())
	}
	doc = readState(t)
	if doc["lin-self"].ReadyToClose {
		t.Fatalf("respawn state after busy = %+v, want ready_to_close cleared", doc["lin-self"])
	}
	if doc["lin-self"].BusyUntil == nil {
		t.Fatalf("respawn state after busy = %+v, want busy_until set", doc["lin-self"])
	}

	// Station HTTP 400 (policy rejection) -> exit 2.
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	ln, err := net.Listen("unix", station.SocketPath(getenv))
	if err != nil {
		t.Fatalf("listen fake station: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/respawn/ready-close" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"rejected"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
	}()
	deps, _, stderr = testDeps(newMockHC(), envMap, map[string]bool{})
	if rc := Run(context.Background(), []string{"ready-to-close"}, deps); rc != 2 {
		t.Fatalf("ready-to-close HTTP 400 rc=%d, want 2 (err=%q)", rc, stderr.String())
	}
}

func TestMergeCLI_ExitCodes(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	stateBase := t.TempDir()
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	gitRun("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "base.txt")
	gitRun("commit", "-m", "init")

	envMap := map[string]string{"XDG_STATE_HOME": stateBase}
	newDeps := func() (Deps, *bytes.Buffer, *bytes.Buffer) {
		d, out, errBuf := testDeps(newMockHC(), envMap, map[string]bool{})
		d.Getwd = func() (string, error) { return repo, nil }
		return d, out, errBuf
	}

	// Empty queue run exits 0.
	deps, out, stderr := newDeps()
	if rc := Run(context.Background(), []string{"merge", "run", "--json"}, deps); rc != 0 {
		t.Fatalf("empty merge run rc=%d, want 0 (out=%q err=%q)", rc, out.String(), stderr.String())
	}

	// Clean branch enqueue + run exits 0.
	gitRun("checkout", "-b", "feat-ok", "main")
	if err := os.WriteFile(filepath.Join(repo, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "ok.txt")
	gitRun("commit", "-m", "ok")
	gitRun("checkout", "main")

	deps, out, stderr = newDeps()
	if rc := Run(context.Background(), []string{"merge", "enqueue", "feat-ok", "--json"}, deps); rc != 0 {
		t.Fatalf("merge enqueue rc=%d, err=%q", rc, stderr.String())
	}
	deps, out, stderr = newDeps()
	if rc := Run(context.Background(), []string{"merge", "run", "--check", "test -f ok.txt", "--json"}, deps); rc != 0 {
		t.Fatalf("clean merge run rc=%d, want 0 (out=%q err=%q)", rc, out.String(), stderr.String())
	}

	// Failing check isolates branch and exits 3.
	gitRun("checkout", "-b", "feat-bad", "main")
	if err := os.WriteFile(filepath.Join(repo, "bad.txt"), []byte("bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "bad.txt")
	gitRun("commit", "-m", "bad")
	gitRun("checkout", "main")

	deps, _, stderr = newDeps()
	if rc := Run(context.Background(), []string{"merge", "enqueue", "feat-bad"}, deps); rc != 0 {
		t.Fatalf("enqueue bad rc=%d, err=%q", rc, stderr.String())
	}
	deps, out, stderr = newDeps()
	if rc := Run(context.Background(), []string{"merge", "run", "--check", "test ! -f bad.txt", "--json"}, deps); rc != 3 {
		t.Fatalf("isolated merge run rc=%d, want 3 (out=%q err=%q)", rc, out.String(), stderr.String())
	}

	// Dirty checked-out base refuses with exit 1.
	gitRun("checkout", "-b", "feat-dirty", "main")
	if err := os.WriteFile(filepath.Join(repo, "d.txt"), []byte("d\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "d.txt")
	gitRun("commit", "-m", "dirty branch")
	gitRun("checkout", "main")
	if err := os.WriteFile(filepath.Join(repo, "wip.txt"), []byte("wip\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps, _, stderr = newDeps()
	if rc := Run(context.Background(), []string{"merge", "enqueue", "feat-dirty"}, deps); rc != 0 {
		t.Fatalf("enqueue dirty rc=%d, err=%q", rc, stderr.String())
	}
	deps, out, stderr = newDeps()
	if rc := Run(context.Background(), []string{"merge", "run", "--check", "true"}, deps); rc != 1 {
		t.Fatalf("dirty base merge run rc=%d, want 1 (out=%q err=%q)", rc, out.String(), stderr.String())
	}
}

func TestCmdCycle_OverCapBridgeNoteWarnsLoudly(t *testing.T) {
	t.Parallel()
	stateBase := t.TempDir()
	lineageID := "lin-overcap-warn"
	p, err := bridge.Path(filepath.Join(stateBase, "herdr-fleet"), lineageID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	overCapLen := bridge.MaxBytes + 42
	if err := os.WriteFile(p, []byte(strings.Repeat("x", overCapLen)), 0o600); err != nil {
		t.Fatal(err)
	}

	mock := newMockHC()
	deps, _, stderr := testDeps(mock, map[string]string{"XDG_STATE_HOME": stateBase}, map[string]bool{})
	brief := buildCycleBrief(context.Background(), lineageID, "", "", nil, 0, deps)

	if strings.Contains(brief, "## Bridge note") {
		t.Fatalf("over-cap bridge note must be omitted from cycle brief, got %q", brief)
	}
	errOut := stderr.String()
	for _, want := range []string{lineageID, "exceeds 3072 bytes", "omitted", "worklog-memory"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr missing %q: %q", want, errOut)
		}
	}
}

func TestCmdDoctor_HarnessMemoryFilesOverCap(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	okFile := filepath.Join(tmp, "ok.md")
	absentFile := filepath.Join(tmp, "absent.md")
	overFile := filepath.Join(tmp, "over.md")
	dirPath := filepath.Join(tmp, "dir.md")

	if err := os.WriteFile(okFile, []byte("short memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overFile, []byte(strings.Repeat("m", bridge.MaxBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}

	writeCfg := func(name, memFiles string) string {
		cfgPath := filepath.Join(tmp, name)
		body := "HARNESS_MEMORY_FILES=" + memFiles + "\n"
		if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}

	// 1. ok + absent -> exit 0, reports both states
	cfgOK := writeCfg("ok.cfg", okFile+":"+absentFile)
	envOK := map[string]string{
		"XDG_STATE_HOME":     filepath.Join(tmp, "state-ok"),
		"HERDR_FLEET_CONFIG": cfgOK,
	}
	deps, out, _ := testDeps(newMockHC(), envOK, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor ok+absent rc=%d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "memory: ok (1), absent (1)") {
		t.Fatalf("expected memory ok/absent summary, got %s", out.String())
	}

	// 2. over-cap -> exit 1, reports memory over-cap
	cfgOver := writeCfg("over.cfg", okFile+":"+overFile)
	envOver := map[string]string{
		"XDG_STATE_HOME":     filepath.Join(tmp, "state-over"),
		"HERDR_FLEET_CONFIG": cfgOver,
	}
	deps, out, _ = testDeps(newMockHC(), envOver, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor over-cap memory rc=%d, want 1 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "memory over-cap:") {
		t.Fatalf("expected memory over-cap message, got %s", out.String())
	}

	// 3. unknown (directory) -> exit 1, reports memory unknown
	cfgUnk := writeCfg("unk.cfg", dirPath)
	envUnk := map[string]string{
		"XDG_STATE_HOME":     filepath.Join(tmp, "state-unk"),
		"HERDR_FLEET_CONFIG": cfgUnk,
	}
	deps, out, _ = testDeps(newMockHC(), envUnk, map[string]bool{"hc": true, "claude": true})
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor unknown memory rc=%d, want 1 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "memory unknown:") {
		t.Fatalf("expected memory unknown message, got %s", out.String())
	}
}

func TestCmdCycle_UnnamedTerminalAllocatesFleetName(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")

	t.Run("dry-run allocates fleet name for unnamed gen0 terminal", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","name":"","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-t16","fleet.harness":"opencode"}}`
		mock.lsJSON = `{"terminals":[{"address":"t16","name":"","state":"live"}]}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"cycle", "t16", "--force", "--dry-run", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("dry-run rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
		}
		var rec struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal json %q: %v", out.String(), err)
		}
		if rec.Name == "t16" || !strings.HasPrefix(rec.Name, "fl0-orchestrator-") {
			t.Fatalf("dry-run allocated name = %q, want prefix fl0-orchestrator- (never t16)", rec.Name)
		}
	})

	t.Run("live cycle allocates fleet name for unnamed gen0 terminal", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","name":"","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-t16","fleet.harness":"agy"}}`
		mock.lsJSON = `{"terminals":[{"address":"t16","name":"","state":"live"}]}`
		mock.runJSON = `{"address":"t20","name":"fl0-orchestrator-1","state":"live"}`
		mock.getByID["t20"] = `{"address":"t20","state":"live","first_message":{"sent":true}}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"cycle", "t16", "--force", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("live cycle rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
		}
		var rec struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal json %q: %v", out.String(), err)
		}
		if rec.Name == "t16" || !strings.HasPrefix(rec.Name, "fl0-orchestrator-") {
			t.Fatalf("live cycle allocated name = %q, want prefix fl0-orchestrator- (never t16)", rec.Name)
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if strings.Contains(runArgs, "--name t16") || !strings.Contains(runArgs, "--name "+rec.Name) {
			t.Fatalf("hc run args %q should contain --name %s and never --name t16", runArgs, rec.Name)
		}
	})

	t.Run("live non-spawnFirst cycle allocates fleet name for unnamed gen1 terminal", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","name":"","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-t16-g1","fleet.harness":"agy"}}`
		mock.lsJSON = `{"terminals":[{"address":"t16","name":"","state":"live"}]}`
		mock.runJSON = `{"address":"t21","name":"fl1-coder-1","state":"live"}`
		mock.getByID["t21"] = `{"address":"t21","state":"live","first_message":{"sent":true}}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"cycle", "t16", "--force", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("live non-spawnFirst cycle rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
		}
		var rec struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal json %q: %v", out.String(), err)
		}
		if rec.Name == "t16" || !strings.HasPrefix(rec.Name, "fl1-coder-") {
			t.Fatalf("non-spawnFirst cycle allocated name = %q, want prefix fl1-coder- (never t16)", rec.Name)
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if strings.Contains(runArgs, "--name t16") || !strings.Contains(runArgs, "--name "+rec.Name) {
			t.Fatalf("hc run args %q should contain --name %s and never --name t16", runArgs, rec.Name)
		}
	})
}

type fakeDocStore struct {
	mu      sync.Mutex
	doc     json.RawMessage
	version uint64
}

func newFakeDocStore(initial string, ver uint64) *fakeDocStore {
	return &fakeDocStore{doc: json.RawMessage(initial), version: ver}
}

func (s *fakeDocStore) handle(stdin []byte) ([]byte, []byte, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var req struct {
		ID     int64           `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(stdin, &req); err != nil {
		return nil, []byte(err.Error()), 1, nil
	}
	switch req.Method {
	case "doc.get":
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"value":   s.doc,
				"version": s.version,
			},
		}
		b, _ := json.Marshal(resp)
		return append(b, '\n'), nil, 0, nil
	case "doc.set":
		var p struct {
			Value   json.RawMessage `json:"value"`
			Version uint64          `json:"version"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, []byte(err.Error()), 1, nil
		}
		if p.Version != s.version {
			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error": map[string]any{
					"code":    -32009,
					"message": "version conflict",
				},
			}
			b, _ := json.Marshal(resp)
			return append(b, '\n'), nil, 0, nil
		}
		s.doc = append(json.RawMessage{}, p.Value...)
		s.version++
		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"version": s.version,
			},
		}
		b, _ := json.Marshal(resp)
		return append(b, '\n'), nil, 0, nil
	default:
		return nil, []byte("unexpected method " + req.Method), 1, nil
	}
}

func TestCycle_Gen0SetsOutliveParent(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")
	store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-other","name":"","root":{"id":"r0","type":"row","children":[{"id":"p0","type":"block","content":{"terminal":"t2"}}]}},{"id":"tab-orch","name":"","root":{"id":"ro","type":"row","children":[{"id":"po","type":"block","content":{"terminal":"t16"}}]}}]}]}`, 10)
	mock := newMockHC()
	mock.connectFn = store.handle
	mock.getByID["t16"] = `{"address":"t16","name":"fl0-orchestrator-1","cwd":"/repo","parent":"t0","status":{"state":"idle"},"labels":{"fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"agy","herdr.space":"sp1"}}`
	mock.lsJSON = `{"terminals":[{"address":"t16","name":"fl0-orchestrator-1","state":"live"}]}`
	mock.runJSON = `{"address":"t1q","name":"fl0-orchestrator-2","state":"live"}`
	mock.getByID["t1q"] = `{"address":"t1q","state":"live","first_message":{"sent":true}}`
	deps, out, stderr := testDeps(mock, map[string]string{
		"HERDR_FLEET_CONFIG": emptyCfg,
		"XDG_STATE_HOME":     t.TempDir(),
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{"cycle", "t16", "--force", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("cycle rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
	}
	runArgs := strings.Join(mock.findCall("run"), " ")
	if !strings.Contains(runArgs, "--outlive-parent") {
		t.Fatalf("expected --outlive-parent in hc run args: %q", runArgs)
	}
	var doc map[string]any
	if err := json.Unmarshal(store.doc, &doc); err != nil {
		t.Fatalf("unmarshal doc: %v", err)
	}
	tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
	first := tabs[0].(map[string]any)
	if first["id"] != "tab-orch" {
		t.Fatalf("tabs[0].id = %v, want tab-orch", first["id"])
	}
	term := first["root"].(map[string]any)["children"].([]any)[0].(map[string]any)["content"].(map[string]any)["terminal"]
	if term != "t1q" {
		t.Fatalf("tabs[0] terminal = %v, want t1q", term)
	}
}

func TestLayoutPinLeft(t *testing.T) {
	t.Parallel()

	t.Run("all swaps retired oldAddr in-place and skips retired terminals", func(t *testing.T) {
		t.Parallel()
		xdgState := t.TempDir()
		envMap := map[string]string{
			"XDG_STATE_HOME": xdgState,
		}
		stateDir := config.StateDir(func(k string) string { return envMap[k] })
		if err := lineage.RecordCycle(stateDir, "lin-orch", lineage.CycleEntry{
			OldAddress: "t16",
			NewAddress: "t1q",
			Reason:     "forced",
		}); err != nil {
			t.Fatalf("RecordCycle: %v", err)
		}
		store := newFakeDocStore(`{
			"spaces": [{
				"id": "sp1",
				"tabs": [
					{"id": "tab-work", "name": "", "root": {"id": "rw", "type": "row", "children": [{"id": "pw", "type": "block", "content": {"terminal": "t20"}}]}},
					{"id": "tab-orch", "name": "", "root": {"id": "ro", "type": "row", "children": [{"id": "po", "type": "block", "content": {"terminal": "t16"}}]}},
					{"id": "adopt:tb:t1q", "name": "", "root": {"id": "adopt:tb:t1q", "type": "row", "children": [{"id": "adopt:p:t1q", "type": "block", "content": {"terminal": "t1q"}}]}}
				]
			}]
		}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.lsJSON = `{"terminals":[
			{"address":"t16","name":"fl0-orch-1","state":"live","labels":{"fleet.lane":"fleet-orchestrator","fleet.gen":"0","fleet.lineage":"lin-orch","herdr.space":"sp1"}},
			{"address":"t1q","name":"fl0-orch-2","state":"live","labels":{"fleet.lane":"fleet-orchestrator","fleet.gen":"0","fleet.lineage":"lin-orch","herdr.space":"sp1"}},
			{"address":"t20","name":"fl1-coder-1","state":"live","labels":{"fleet.lane":"fleet-coder","fleet.gen":"1","fleet.lineage":"lin-c1","herdr.space":"sp1"}}
		]}`
		deps, out, stderr := testDeps(mock, envMap, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"layout", "pin-left", "--all", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("pin-left --all rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
		}
		var results []layoutPinResult
		if err := json.Unmarshal(out.Bytes(), &results); err != nil {
			t.Fatalf("unmarshal results %q: %v", out.String(), err)
		}
		if len(results) != 1 || results[0].Address != "t1q" || results[0].OldAddr != "t16" || !results[0].Changed {
			t.Fatalf("unexpected results: %+v", results)
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if len(tabs) != 2 || tabs[0].(map[string]any)["id"] != "tab-orch" {
			t.Fatalf("unexpected tabs after pin-left --all: %#v", tabs)
		}
	})

	t.Run("single resolves HC_TERMINAL_ID and terminal herdr.space", func(t *testing.T) {
		t.Parallel()
		store := newFakeDocStore(`{
			"spaces": [{
				"id": "sp2",
				"tabs": [
					{"id": "tab-a", "name": "", "root": {"id": "ra", "type": "row", "children": [{"id": "pa", "type": "block", "content": {"terminal": "t3"}}]}},
					{"id": "tab-b", "name": "", "root": {"id": "rb", "type": "row", "children": [{"id": "pb", "type": "block", "content": {"terminal": "t7"}}]}}
				]
			}]
		}`, 4)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.getByID["t7"] = `{"address":"t7","name":"fl0-orch-7","labels":{"herdr.space":"sp2"}}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "t7",
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"layout", "pin-left", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("pin-left single rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
		}
		var res layoutPinResult
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal result %q: %v", out.String(), err)
		}
		if res.Space != "sp2" || res.Address != "t7" || !res.Changed {
			t.Fatalf("unexpected result: %+v", res)
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["id"] != "tab-b" {
			t.Fatalf("tabs[0].id = %v, want tab-b", tabs[0].(map[string]any)["id"])
		}
	})

	t.Run("all hydrates labels via hc get when hc ls omits them", func(t *testing.T) {
		t.Parallel()
		store := newFakeDocStore(`{
			"spaces": [{
				"id": "sp3",
				"tabs": [
					{"id": "tab-work", "name": "", "root": {"id": "rw", "type": "row", "children": [{"id": "pw", "type": "block", "content": {"terminal": "t9"}}]}},
					{"id": "tab-orch", "name": "", "root": {"id": "ro", "type": "row", "children": [{"id": "po", "type": "block", "content": {"terminal": "t1q"}}]}}
				]
			}]
		}`, 2)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.lsJSON = `{"terminals":[
			{"address":"t9","name":"fl1-coder-1","state":"live"},
			{"address":"t1q","name":"fl0-orch-1","state":"live"}
		]}`
		mock.getByID["t9"] = `{"address":"t9","name":"fl1-coder-1","state":"live","labels":{"fleet.lane":"fleet-coder","fleet.gen":"1","herdr.space":"sp3"}}`
		mock.getByID["t1q"] = `{"address":"t1q","name":"fl0-orch-1","state":"live","labels":{"fleet.lane":"fleet-orchestrator","fleet.gen":"0","fleet.lineage":"lin-orch-3","herdr.space":"sp3"}}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"layout", "pin-left", "--all", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("pin-left --all rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
		}
		var results []layoutPinResult
		if err := json.Unmarshal(out.Bytes(), &results); err != nil {
			t.Fatalf("unmarshal results %q: %v", out.String(), err)
		}
		if len(results) != 1 || results[0].Address != "t1q" || results[0].Space != "sp3" || !results[0].Changed {
			t.Fatalf("unexpected results: %+v", results)
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["id"] != "tab-orch" {
			t.Fatalf("tabs[0].id = %v, want tab-orch", tabs[0].(map[string]any)["id"])
		}
	})
}

func TestCycle_WorkerReplacesInPlaceAndClosesOldAfterPositioning(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")
	store := newFakeDocStore(`{
		"spaces": [{
			"id": "sp1",
			"tabs": [
				{"id": "tab-orch", "name": "", "root": {"id": "r0", "type": "row", "children": [{"id": "p0", "type": "block", "content": {"terminal": "t0"}}]}},
				{"id": "tab-other", "name": "", "root": {"id": "r1", "type": "row", "children": [{"id": "p1", "type": "block", "content": {"terminal": "t2"}}]}},
				{"id": "tab-worker", "name": "", "root": {"id": "rw", "type": "row", "children": [{"id": "pw", "type": "block", "content": {"terminal": "t16"}}]}}
			]
		}]
	}`, 10)
	mock := newMockHC()
	mock.connectFn = store.handle
	mock.getByID["t16"] = `{"address":"t16","name":"fl1-coder-1","cwd":"/repo","parent":"t0","status":{"state":"idle"},"labels":{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-w1","fleet.harness":"agy","herdr.space":"sp1"}}`
	mock.lsJSON = `{"terminals":[{"address":"t16","name":"fl1-coder-1","state":"live"}]}`
	mock.runJSON = `{"address":"t1q","name":"fl1-coder-2","state":"live"}`
	mock.getByID["t1q"] = `{"address":"t1q","state":"live","first_message":{"sent":true}}`
	deps, out, stderr := testDeps(mock, map[string]string{
		"HERDR_FLEET_CONFIG": emptyCfg,
		"XDG_STATE_HOME":     t.TempDir(),
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{"cycle", "t16", "--force", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("cycle rc=%d, out=%q, stderr=%q", rc, out.String(), stderr.String())
	}
	var rec struct {
		OldKept bool `json:"old_kept"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	if rec.OldKept {
		t.Fatalf("expected old_kept=false by default")
	}
	runIdx, connectIdx, killIdx, rmIdx := -1, -1, -1, -1
	for i, c := range mock.calls {
		if len(c) == 0 {
			continue
		}
		switch c[0] {
		case "run":
			runIdx = i
		case "connect":
			connectIdx = i
		case "kill":
			killIdx = i
		case "rm":
			rmIdx = i
		}
	}
	if !(runIdx >= 0 && connectIdx > runIdx && killIdx > connectIdx && rmIdx > killIdx) {
		t.Fatalf("expected order run -> connect -> kill -> rm, got run=%d connect=%d kill=%d rm=%d calls=%v", runIdx, connectIdx, killIdx, rmIdx, mock.calls)
	}
	var doc map[string]any
	_ = json.Unmarshal(store.doc, &doc)
	tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
	if tabs[0].(map[string]any)["id"] != "tab-orch" || tabs[2].(map[string]any)["id"] != "tab-worker" {
		t.Fatalf("worker tab moved unexpectedly: %#v", tabs)
	}
	term := tabs[2].(map[string]any)["root"].(map[string]any)["children"].([]any)[0].(map[string]any)["content"].(map[string]any)["terminal"]
	if term != "t1q" {
		t.Fatalf("tabs[2] terminal = %v, want t1q", term)
	}
}

func TestNew_OutliveParentDefaultAndOptOut(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")

	t.Run("defaults to no-parent and outlive-parent", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.runJSON = `{"address":"t5","name":"fl1-coder-1","state":"live"}`
		mock.getByID["t5"] = `{"address":"t5","state":"live","first_message":{"sent":true}}`
		deps, out, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--parent", "t0", "--", "hello"}, deps); rc != 0 {
			t.Fatalf("new rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if !strings.Contains(runArgs, "--outlive-parent") || !strings.Contains(runArgs, "--no-parent") {
			t.Fatalf("expected --no-parent and --outlive-parent by default, got %q", runArgs)
		}
		if strings.Contains(runArgs, "--parent ") {
			t.Fatalf("did not expect --parent on default independent spawn, got %q", runArgs)
		}
	})

	t.Run("die-with-parent passes parent and omits no-parent and outlive-parent", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t0"] = `{"address":"t0","name":"fl0-orchestrator-1","state":"live"}`
		mock.runJSON = `{"address":"t6","name":"fl1-coder-1","state":"live"}`
		mock.getByID["t6"] = `{"address":"t6","state":"live","first_message":{"sent":true}}`
		deps, out, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--parent", "t0", "--die-with-parent", "--", "hello"}, deps); rc != 0 {
			t.Fatalf("new rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if strings.Contains(runArgs, "--outlive-parent") || strings.Contains(runArgs, "--no-parent") {
			t.Fatalf("did not expect --outlive-parent or --no-parent with --die-with-parent, got %q", runArgs)
		}
		if !strings.Contains(runArgs, "--parent t0") {
			t.Fatalf("expected --parent t0 with --die-with-parent, got %q", runArgs)
		}
	})
}

func TestNew_SetsParentLineageLabel(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")
	mock := newMockHC()
	mock.getByID["t0"] = `{"address":"t0","name":"fl0-orchestrator-1","labels":{"fleet.gen":"0","fleet.lineage":"lin-orch-root","herdr.space":"sp1"}}`
	mock.runJSON = `{"address":"t5","name":"fl1-coder-1","state":"live"}`
	mock.getByID["t5"] = `{"address":"t5","state":"live","first_message":{"sent":true}}`
	deps, out, stderr := testDeps(mock, map[string]string{
		"HERDR_FLEET_CONFIG": emptyCfg,
		"HC_TERMINAL_ID":     "t0",
	}, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"new", "--", "hello"}, deps); rc != 0 {
		t.Fatalf("new rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
	}
	runArgs := strings.Join(mock.findCall("run"), " ")
	if !strings.Contains(runArgs, "--label fleet.parent_lineage=lin-orch-root") {
		t.Fatalf("expected fleet.parent_lineage label, got %q", runArgs)
	}
}

func TestMultiLevelCycle_LineageRoutingAndMail(t *testing.T) {
	t.Parallel()
	stateRoot := t.TempDir()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")
	mock := newMockHC()

	// Initial 3-level tree: gen0 (t0) -> gen1 (t1) -> {gen2-a (t2), gen2-b (t3)}.
	mock.getByID["t0"] = `{"address":"t0","name":"fl0-orchestrator-1","state":"live","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-g0","fleet.harness":"agy"}}`
	mock.getByID["t1"] = `{"address":"t1","name":"fl1-orchestrator-1","state":"live","parent":"t0","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-g1","fleet.parent_lineage":"lin-g0","fleet.harness":"agy"}}`
	mock.getByID["t2"] = `{"address":"t2","name":"fl2-coder-1","state":"live","parent":"t1","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"2","fleet.lane":"fleet-coder","fleet.lineage":"lin-w1","fleet.parent_lineage":"lin-g1","fleet.harness":"agy"}}`
	mock.getByID["t3"] = `{"address":"t3","name":"fl2-reviewer-1","state":"live","parent":"t1","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"2","fleet.lane":"fleet-reviewer","fleet.lineage":"lin-w2","fleet.parent_lineage":"lin-g1","fleet.harness":"opencode"}}`
	mock.lsJSON = `{"terminals":[
		{"address":"t0","name":"fl0-orchestrator-1","state":"live"},
		{"address":"t1","name":"fl1-orchestrator-1","state":"live","parent":"t0"},
		{"address":"t2","name":"fl2-coder-1","state":"live","parent":"t1"},
		{"address":"t3","name":"fl2-reviewer-1","state":"live","parent":"t1"}
	]}`
	mock.runJSON = `{"address":"t10","name":"fl0-orchestrator-2","state":"live"}`
	mock.getByID["t10"] = `{"address":"t10","name":"fl0-orchestrator-2","state":"live","status":{"state":"idle"},"first_message":{"sent":true},"labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-g0","fleet.harness":"agy"}}`

	env := map[string]string{
		"HERDR_FLEET_CONFIG": emptyCfg,
		"XDG_STATE_HOME":     stateRoot,
		"HC_TERMINAL_ID":     "t2",
	}
	deps, out, stderr := testDeps(mock, env, map[string]bool{"hc": true})

	// 1. Cycle gen0: t0 -> t10
	if rc := Run(context.Background(), []string{"cycle", "t0", "--force"}, deps); rc != 0 {
		t.Fatalf("cycle g0 rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
	}
	runG0 := strings.Join(mock.findCall("run"), " ")
	if !strings.Contains(runG0, "--no-parent") || !strings.Contains(runG0, "--outlive-parent") {
		t.Fatalf("cycle g0 missing --no-parent/--outlive-parent: %q", runG0)
	}

	// Update live list after gen0 cycled.
	mock.lsJSON = `{"terminals":[
		{"address":"t10","name":"fl0-orchestrator-2","state":"live"},
		{"address":"t1","name":"fl1-orchestrator-1","state":"live","parent":"t0"},
		{"address":"t2","name":"fl2-coder-1","state":"live","parent":"t1"},
		{"address":"t3","name":"fl2-reviewer-1","state":"live","parent":"t1"}
	]}`
	mock.runJSON = `{"address":"t11","name":"fl1-orchestrator-2","state":"live"}`
	mock.getByID["t11"] = `{"address":"t11","name":"fl1-orchestrator-2","state":"live","status":{"state":"idle"},"first_message":{"sent":true},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-g1","fleet.parent_lineage":"lin-g0","fleet.harness":"agy"}}`
	mock.calls = nil

	// 2. Cycle gen1: t1 -> t11 (must preserve fleet.parent_lineage=lin-g0 and notify both parent and children).
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"cycle", "t1", "--force"}, deps); rc != 0 {
		t.Fatalf("cycle g1 rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
	}
	runG1 := strings.Join(mock.findCall("run"), " ")
	if !strings.Contains(runG1, "--label fleet.parent_lineage=lin-g0") {
		t.Fatalf("cycle g1 lost fleet.parent_lineage: %q", runG1)
	}
	if !strings.Contains(runG1, "--no-parent") || strings.Contains(runG1, "--parent ") {
		t.Fatalf("cycle g1 should pass --no-parent and omit --parent: %q", runG1)
	}

	// Verify durable mail notices were appended for gen0 (parent) and gen2-a/gen2-b (children).
	stateDir := filepath.Join(stateRoot, "herdr-fleet")
	for _, want := range []struct {
		lin    string
		substr string
	}{
		{"lin-g0", "child lineage lin-g1 cycled: t1 -> t11"},
		{"lin-w1", "parent lineage lin-g1 cycled: t1 -> t11"},
		{"lin-w2", "parent lineage lin-g1 cycled: t1 -> t11"},
	} {
		msgs, err := mail.Inbox(stateDir, want.lin, false)
		if err != nil {
			t.Fatalf("mail.Inbox(%s): %v", want.lin, err)
		}
		found := false
		for _, m := range msgs {
			if strings.Contains(m.Body, want.substr) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("mailbox %s missing %q; got %+v", want.lin, want.substr, msgs)
		}
	}

	// Update live list after gen1 cycled (t2 and t3 still carry stale parent:"t1").
	mock.lsJSON = `{"terminals":[
		{"address":"t10","name":"fl0-orchestrator-2","state":"live"},
		{"address":"t11","name":"fl1-orchestrator-2","state":"live","parent":"t0"},
		{"address":"t2","name":"fl2-coder-1","state":"live","parent":"t1"},
		{"address":"t3","name":"fl2-reviewer-1","state":"live","parent":"t1"}
	]}`
	mock.calls = nil

	// 3. Report from gen2-a (t2) must resolve lin-g1 -> t11 (not dead t1).
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"report", "done-w1"}, deps); rc != 0 {
		t.Fatalf("report rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
	}
	sendArgs := mock.findCall("send")
	if len(sendArgs) < 3 || sendArgs[1] != "t11" || sendArgs[2] != "done-w1" {
		t.Fatalf("report sent to %v, want [send t11 done-w1]", sendArgs)
	}

	// 4. Tree must nest t11 under t10, and t2/t3 under t11 despite stale hc parents.
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"tree"}, deps); rc != 0 {
		t.Fatalf("tree rc=%d out=%q stderr=%q", rc, out.String(), stderr.String())
	}
	treeOut := out.String()
	for _, want := range []string{
		"fl0-orchestrator-2 (t10)",
		"  fl1-orchestrator-2 (t11)",
		"    fl2-coder-1 (t2)",
		"    fl2-reviewer-1 (t3)",
	} {
		if !strings.Contains(treeOut, want) {
			t.Fatalf("tree missing %q:\n%s", want, treeOut)
		}
	}

	// 5. Ambiguous parent lineage queues unread in mailbox (ADR-0022: exit 0).
	mock.getByID["t12"] = `{"address":"t12","name":"fl1-orchestrator-3","state":"live","labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-g1"}}`
	mock.lsJSON = `{"terminals":[
		{"address":"t11","name":"fl1-orchestrator-2","state":"live"},
		{"address":"t12","name":"fl1-orchestrator-3","state":"live"},
		{"address":"t2","name":"fl2-coder-1","state":"live","parent":"t1"}
	]}`
	mock.calls = nil
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"report", "ambig"}, deps); rc != 0 {
		t.Fatalf("ambiguous report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "queued in mailbox for lineage lin-g1") || !strings.Contains(stderr.String(), "ambiguous live parent lineage") {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

func TestCloseAndCycle_FailClosedOnDieWithParentChildren(t *testing.T) {
	t.Parallel()
	stateRoot := t.TempDir()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")

	t.Run("close refuses when die_with_parent child exists and allows --cascade", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-orch"}}`
		mock.getByID["t1f"] = `{"address":"t1f","name":"fl1-coder-1","state":"live","parent":"t16","die_with_parent":true,"labels":{"fleet.gen":"1","fleet.lineage":"lin-w1","fleet.parent_lineage":"lin-orch"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"t16","name":"fl0-orchestrator-1","state":"live"},
			{"address":"t1f","name":"fl1-coder-1","state":"live","parent":"t16","die_with_parent":true}
		]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     stateRoot,
		}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"close", "t16"}, deps); rc != 3 {
			t.Fatalf("close rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
			t.Fatalf("expected no kill/rm on refused close, calls=%v", mock.calls)
		}
		if !strings.Contains(stderr.String(), "t1f") {
			t.Fatalf("expected dependent child t1f named in stderr: %q", stderr.String())
		}

		stderr.Reset()
		if rc := Run(context.Background(), []string{"close", "--cascade", "t16"}, deps); rc != 0 {
			t.Fatalf("close --cascade rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 {
			t.Fatalf("expected kill+rm with --cascade, calls=%v", mock.calls)
		}
		msgs, err := mail.Inbox(filepath.Join(stateRoot, "herdr-fleet"), "lin-w1", false)
		if err != nil || len(msgs) == 0 || !strings.Contains(msgs[0].Body, "parent lineage lin-orch (t16) closed") {
			t.Fatalf("expected closure mail in lin-w1, err=%v msgs=%+v", err, msgs)
		}
	})

	t.Run("cycle --force refuses pre-flight when die_with_parent child exists without --cascade", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		mock := newMockHC()
		mock.getByID["t16"] = `{"address":"t16","name":"fl0-orchestrator-1","state":"live","cwd":"/repo","status":{"state":"idle"},"labels":{"fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch-c","fleet.harness":"agy"}}`
		mock.getByID["t1f"] = `{"address":"t1f","name":"fl1-coder-1","state":"live","parent":"t16","die_with_parent":true,"labels":{"fleet.gen":"1","fleet.lineage":"lin-w1-c","fleet.parent_lineage":"lin-orch-c"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"t16","name":"fl0-orchestrator-1","state":"live"},
			{"address":"t1f","name":"fl1-coder-1","state":"live","parent":"t16","die_with_parent":true}
		]}`
		mock.runJSON = `{"address":"t1q","name":"fl0-orchestrator-2","state":"live"}`
		mock.getByID["t1q"] = `{"address":"t1q","name":"fl0-orchestrator-2","state":"live","status":{"state":"idle"},"first_message":{"sent":true}}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     stateDir,
		}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"cycle", "--force", "t16"}, deps); rc != 3 {
			t.Fatalf("cycle rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("run") != 0 || mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
			t.Fatalf("expected 0 run/kill/rm on pre-flight refusal, calls=%v", mock.calls)
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty stdout on pre-flight refusal, got %q", out.String())
		}
		if !strings.Contains(stderr.String(), "t1f") || !strings.Contains(stderr.String(), "--cascade") {
			t.Fatalf("expected t1f and --cascade hint in stderr: %q", stderr.String())
		}
		if msgs, _ := mail.Inbox(filepath.Join(stateDir, "herdr-fleet"), "lin-w1-c", false); len(msgs) != 0 {
			t.Fatalf("expected no handoff mail on pre-flight refusal, got %+v", msgs)
		}
	})

	t.Run("close fails closed when hc get enrichment or hc ls fails", func(t *testing.T) {
		t.Parallel()
		mockGetErr := newMockHC()
		mockGetErr.getByID["t16"] = `{"address":"t16","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1"}}`
		mockGetErr.lsJSON = `{"terminals":[
			{"address":"t16","name":"fl0-orchestrator-1","state":"live"},
			{"address":"t99","name":"fl1-coder-1","state":"live"}
		]}`
		mockGetErr.getByID["t99"] = `{invalid-json`
		deps, _, stderr := testDeps(mockGetErr, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"close", "t16"}, deps); rc != 3 {
			t.Fatalf("close with failing hc get rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if mockGetErr.countCmd("kill") != 0 || mockGetErr.countCmd("rm") != 0 {
			t.Fatalf("expected 0 kill/rm when hc get fails, calls=%v", mockGetErr.calls)
		}
		if !strings.Contains(stderr.String(), "t99") {
			t.Fatalf("expected unverified terminal t99 named in stderr: %q", stderr.String())
		}

		mockListErr := newMockHC()
		mockListErr.getByID["t16"] = `{"address":"t16","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1"}}`
		mockListErr.lsJSON = `{invalid-json`
		deps2, _, stderr2 := testDeps(mockListErr, map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"close", "t16"}, deps2); rc != 3 {
			t.Fatalf("close with failing hc ls rc=%d, want 3 (stderr=%q)", rc, stderr2.String())
		}
		if mockListErr.countCmd("kill") != 0 || mockListErr.countCmd("rm") != 0 {
			t.Fatalf("expected 0 kill/rm when hc ls fails, calls=%v", mockListErr.calls)
		}
	})
}

func TestEnvWithoutKey(t *testing.T) {
	t.Parallel()
	in := []string{"HC_TERMINAL_ID=t16", "HC_TERMINAL_SOCKET=/tmp/hc.sock", "PATH=/usr/bin"}
	got := envWithoutKey(in, "HC_TERMINAL_ID")
	if len(got) != 2 || got[0] != "HC_TERMINAL_SOCKET=/tmp/hc.sock" || got[1] != "PATH=/usr/bin" {
		t.Fatalf("got %v, want HC_TERMINAL_ID stripped and HC_TERMINAL_SOCKET preserved", got)
	}
}

func runHookCLI(t *testing.T, payload, harness string, envMap map[string]string, mock *mockHC) (int, string, string) {
	t.Helper()
	deps, stdout, stderr := testDeps(mock, envMap, map[string]bool{"hc": true})
	deps.Stdin = strings.NewReader(payload)
	rc := Run(context.Background(), []string{"hook", "pre-tool", "--harness", harness}, deps)
	return rc, stdout.String(), stderr.String()
}

func TestHookPreToolCLI(t *testing.T) {
	t.Parallel()
	orchEnv := func(extra map[string]string) map[string]string {
		env := map[string]string{"FLEET_LANE": "fleet-orchestrator"}
		for k, v := range extra {
			env[k] = v
		}
		return env
	}

	t.Run("claude deny renders hookSpecificOutput", func(t *testing.T) {
		t.Parallel()
		rc, out, _ := runHookCLI(t, `{"tool_name":"Edit","tool_input":{"file_path":"/repo/x.go"}}`, "claude", orchEnv(nil), newMockHC())
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "fleet new") {
			t.Fatalf("out = %s", out)
		}
	})

	t.Run("claude allow renders empty object", func(t *testing.T) {
		t.Parallel()
		rc, out, _ := runHookCLI(t, `{"tool_name":"Write","tool_input":{"file_path":"/tmp/scratch.md"}}`, "claude", orchEnv(nil), newMockHC())
		if rc != 0 || strings.TrimSpace(out) != "{}" {
			t.Fatalf("rc=%d out=%q", rc, out)
		}
	})

	t.Run("agy protojson payload deny", func(t *testing.T) {
		t.Parallel()
		payload := `{"toolCall":{"name":"edit_file","args":{"filePath":"/repo/a.go"}}}`
		rc, out, _ := runHookCLI(t, payload, "agy", orchEnv(nil), newMockHC())
		if rc != 0 || !strings.Contains(out, `"decision":"deny"`) {
			t.Fatalf("rc=%d out=%s", rc, out)
		}
	})

	t.Run("gemini payload deny for mutating git", func(t *testing.T) {
		t.Parallel()
		payload := `{"tool_name":"run_shell_command","tool_input":{"command":"git push origin main"}}`
		rc, out, _ := runHookCLI(t, payload, "gemini", orchEnv(nil), newMockHC())
		if rc != 0 || !strings.Contains(out, `"decision":"deny"`) {
			t.Fatalf("rc=%d out=%s", rc, out)
		}
	})

	t.Run("opencode payload allow for non-orchestrator lane", func(t *testing.T) {
		t.Parallel()
		payload := `{"tool":"write","args":{"file_path":"/repo/x"}}`
		rc, out, _ := runHookCLI(t, payload, "opencode", map[string]string{"FLEET_LANE": "fleet-coder"}, newMockHC())
		if rc != 0 || !strings.Contains(out, `"decision":"allow"`) {
			t.Fatalf("rc=%d out=%s", rc, out)
		}
	})

	t.Run("lane resolved via hc lookup when FLEET_LANE unset", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t9"] = `{"address":"t9","labels":{"fleet.lane":"fleet-orchestrator"}}`
		rc, out, _ := runHookCLI(t, `{"tool_name":"Bash","tool_input":{"command":"rm -rf /"}}`, "claude", map[string]string{"HC_TERMINAL_ID": "t9"}, mock)
		if rc != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Fatalf("rc=%d out=%s", rc, out)
		}
	})

	t.Run("unparseable payload in orchestrator fails closed", func(t *testing.T) {
		t.Parallel()
		rc, out, _ := runHookCLI(t, `{not-json`, "claude", orchEnv(nil), newMockHC())
		if rc != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Fatalf("rc=%d out=%s", rc, out)
		}
	})

	t.Run("missing harness flag errors", func(t *testing.T) {
		t.Parallel()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{})
		deps.Stdin = strings.NewReader(`{}`)
		if rc := Run(context.Background(), []string{"hook", "pre-tool"}, deps); rc != 2 {
			t.Fatalf("rc=%d stderr=%s", rc, stderr.String())
		}
	})
}

func TestSetupHooksOnly(t *testing.T) {
	t.Parallel()

	t.Run("dry-run writes nothing, real install writes configs idempotently", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		deps, out, stderr := testDeps(newMockHC(), map[string]string{"HOME": home}, map[string]bool{})

		if rc := Run(context.Background(), []string{"setup", "--hooks-only", "--dry-run"}, deps); rc != 0 {
			t.Fatalf("dry-run rc=%d stderr=%s", rc, stderr.String())
		}
		if _, err := os.Stat(home); err != nil {
			t.Fatal(err)
		}
		if entries, _ := os.ReadDir(home); len(entries) != 0 {
			t.Fatalf("dry-run created files under HOME")
		}
		if !strings.Contains(out.String(), "dry-run") {
			t.Fatalf("dry-run output = %q", out.String())
		}

		out.Reset()
		if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
			t.Fatalf("install rc=%d stderr=%s", rc, stderr.String())
		}
		raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
		if err != nil {
			t.Fatalf("claude settings: %v", err)
		}
		if !strings.Contains(string(raw), "fleet hook pre-tool --harness claude") {
			t.Fatalf("guard entry missing: %s", raw)
		}

		out.Reset()
		if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 || !strings.Contains(out.String(), "already installed") {
			t.Fatalf("second install rc=%d out=%q stderr=%s", rc, out.String(), stderr.String())
		}
	})

	t.Run("hooks-only skips template sourcing", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{"HOME": home}, map[string]bool{})
		if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%s", rc, stderr.String())
		}
	})

	t.Run("conflicting flags rejected", func(t *testing.T) {
		t.Parallel()
		deps, _, _ := testDeps(newMockHC(), map[string]string{"HOME": t.TempDir()}, map[string]bool{})
		if rc := Run(context.Background(), []string{"setup", "--hooks-only", "--no-hooks"}, deps); rc != 2 {
			t.Fatalf("rc=%d", rc)
		}
	})

	t.Run("unset HOME reported not guessed", func(t *testing.T) {
		t.Parallel()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{})
		if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 1 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(stderr.String(), "HOME is unset") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestDoctorHookStatus(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "empty.cfg")

	t.Run("absent reported without failing doctor", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HOME":               t.TempDir(),
		}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, out=%s", rc, out.String())
		}
		if !strings.Contains(out.String(), "hooks: agy absent") || !strings.Contains(out.String(), "hooks: codex unsupported") {
			t.Fatalf("out = %s", out.String())
		}
	})

	t.Run("ok hooks summarized, codex unsupported never fails", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		if err := hooks.Install(hooks.Options{Home: home, Stdout: io.Discard, Stderr: io.Discard}); err != nil {
			t.Fatalf("hooks.Install: %v", err)
		}
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HOME":               home,
		}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, out=%s", rc, out.String())
		}
		if !strings.Contains(out.String(), "; hooks: ok (4)") {
			t.Fatalf("out = %s", out.String())
		}
	})

	t.Run("broken hook config fails doctor", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HOME":               home,
		}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("doctor rc=%d, want 1, out=%s", rc, out.String())
		}
		if !strings.Contains(out.String(), "hooks: claude broken") {
			t.Fatalf("out = %s", out.String())
		}
	})

	t.Run("unset HOME reported as unknown without failing", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := testDeps(newMockHC(), map[string]string{"HERDR_FLEET_CONFIG": emptyCfg}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, out=%s", rc, out.String())
		}
		if !strings.Contains(out.String(), "hooks: unknown") {
			t.Fatalf("out = %s", out.String())
		}
	})
}

func TestSetup_TemplateSourceFallback(t *testing.T) {
	t.Parallel()

	t.Run("outside repo falls back to symlinked source in template dir", func(t *testing.T) {
		t.Parallel()
		srcDir := filepath.Join(t.TempDir(), "dotfiles", "packages", "fleet", "templates")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		srcFile := filepath.Join(srcDir, "fleet-coder.md")
		if err := os.WriteFile(srcFile, []byte("# coder\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		tmplDir := filepath.Join(home, ".config", "herdr-core", "templates")
		if err := os.MkdirAll(tmplDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(srcFile, filepath.Join(tmplDir, "fleet-coder.md")); err != nil {
			t.Fatal(err)
		}
		outsideCwd := t.TempDir()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"HOME":            home,
			"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		}, map[string]bool{"hc": true})
		deps.Getwd = func() (string, error) { return outsideCwd, nil }

		if rc := Run(context.Background(), []string{"setup", "--no-hooks"}, deps); rc != 0 {
			t.Fatalf("setup rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("fails closed when no template source exists anywhere", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		outsideCwd := t.TempDir()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"HOME":            home,
			"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		}, map[string]bool{"hc": true})
		deps.Getwd = func() (string, error) { return outsideCwd, nil }

		if rc := Run(context.Background(), []string{"setup", "--no-hooks"}, deps); rc != 1 {
			t.Fatalf("setup rc=%d, want 1 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "templates directory not found") {
			t.Fatalf("stderr = %q, want templates directory not found", stderr.String())
		}
	})

	t.Run("skips regular files in template dir to avoid self-linking", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		tmplDir := filepath.Join(home, ".config", "herdr-core", "templates")
		if err := os.MkdirAll(tmplDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmplDir, "fleet-coder.md"), []byte("# regular\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		outsideCwd := t.TempDir()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"HOME":            home,
			"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		}, map[string]bool{"hc": true})
		deps.Getwd = func() (string, error) { return outsideCwd, nil }

		if rc := Run(context.Background(), []string{"setup", "--no-hooks"}, deps); rc != 1 {
			t.Fatalf("setup rc=%d, want 1 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "templates directory not found") {
			t.Fatalf("stderr = %q, want templates directory not found", stderr.String())
		}
	})
}

func TestNew_AutoNameMatchesNextGen(t *testing.T) {
	t.Parallel()
	emptyCfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(emptyCfg, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		parentGen string
		wantName  string
		wantGen   string
	}{
		{name: "child of gen0 is named fl1-coder-1", parentGen: "0", wantName: "fl1-coder-1", wantGen: "1"},
		{name: "child of gen1 is named fl2-coder-1", parentGen: "1", wantName: "fl2-coder-1", wantGen: "2"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := newMockHC()
			mock.getByID["t1"] = `{"address":"t1","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"` + tc.parentGen + `","fleet.lineage":"lin-parent"}}`
			mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl0-orchestrator-1","state":"live"}]}`
			mock.runJSON = `{"address":"t2","name":"` + tc.wantName + `","state":"live"}`
			mock.getByID["t2"] = `{"address":"t2","name":"` + tc.wantName + `","state":"live","first_message":{"sent":true}}`
			deps, _, stderr := testDeps(mock, map[string]string{
				"HERDR_FLEET_CONFIG": emptyCfg,
				"HC_TERMINAL_ID":     "t1",
			}, map[string]bool{"hc": true, "opencode": true})

			if rc := Run(context.Background(), []string{"new", "--role", "coder", "--", "task"}, deps); rc != 0 {
				t.Fatalf("new rc=%d, want 0 (stderr=%q)", rc, stderr.String())
			}
			runArgs := strings.Join(mock.findCall("run"), " ")
			if !strings.Contains(runArgs, "--name "+tc.wantName) {
				t.Fatalf("hc run args = %q, want --name %s", runArgs, tc.wantName)
			}
			if !strings.Contains(runArgs, "--label fleet.gen="+tc.wantGen) {
				t.Fatalf("hc run args = %q, want --label fleet.gen=%s", runArgs, tc.wantGen)
			}
		})
	}
}

func TestADR0014_BoundLifecycles(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("new default stamps fleet.lifecycle=independent", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.runJSON = `{"address":"t2","name":"fl1-coder-1","state":"live"}`
		mock.getByID["t2"] = `{"address":"t2","name":"fl1-coder-1","state":"live","first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--role", "coder", "--", "task"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if !strings.Contains(runArgs, "--label fleet.lifecycle=independent") {
			t.Fatalf("expected fleet.lifecycle=independent in %q", runArgs)
		}
	})

	t.Run("new --bound fails closed without owner (exit 2) or non-live owner (exit 3)", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--bound", "--role", "coder", "--", "task"}, deps); rc != 2 {
			t.Fatalf("missing owner rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}

		mockDead := newMockHC()
		mockDead.getByID["tDead"] = `{"address":"tDead","name":"fl0-orchestrator-1","state":"finished"}`
		depsDead, _, stderrDead := testDeps(mockDead, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "HC_TERMINAL_ID": "tDead"}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--bound", "--role", "coder", "--", "task"}, depsDead); rc != 3 {
			t.Fatalf("non-live owner rc=%d, want 3 (stderr=%q)", rc, stderrDead.String())
		}
	})

	t.Run("new --bound binds to live owner and stamps fleet.lifecycle=bound", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t1"] = `{"address":"t1","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-owner","herdr.space":"sp1"}}`
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl0-orchestrator-1","state":"live"}]}`
		mock.runJSON = `{"address":"t2","name":"fl1-coder-1","state":"live"}`
		mock.getByID["t2"] = `{"address":"t2","name":"fl1-coder-1","state":"live","first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "HC_TERMINAL_ID": "t1"}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--bound", "--role", "coder", "--", "subtask"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		for _, want := range []string{"--label fleet.lifecycle=bound", "--parent t1", "--label fleet.parent_lineage=lin-owner", "--label herdr.space=sp1"} {
			if !strings.Contains(runArgs, want) {
				t.Fatalf("missing %q in %q", want, runArgs)
			}
		}
		if strings.Contains(runArgs, "--no-parent") || strings.Contains(runArgs, "--outlive-parent") {
			t.Fatalf("unexpected --no-parent/--outlive-parent in %q", runArgs)
		}
	})

	t.Run("report from bound child resolves term.Parent first", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","parent":"tOwner","die_with_parent":true,"labels":{"fleet":"1","fleet.gen":"1","fleet.lifecycle":"bound","fleet.parent_lineage":"lin-nonexistent"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "HC_TERMINAL_ID": "tChild"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "done"}, deps); rc != 0 {
			t.Fatalf("report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		sendArgs := strings.Join(mock.findCall("send"), " ")
		if !strings.Contains(sendArgs, "tOwner") || !strings.Contains(sendArgs, "done") {
			t.Fatalf("send args = %q, want target tOwner", sendArgs)
		}
	})

	t.Run("close owner allows bound child without cascade, skips mail, prunes mailbox", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		stateDir := filepath.Join(stateHome, "herdr-fleet")
		mboxPath, err := mail.Path(stateDir, "lin-bound")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(mboxPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mboxPath, []byte(`{"id":"m1","from":"x","to":"lin-bound","body":"hi"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		mock := newMockHC()
		mock.getByID["tOwner"] = `{"address":"tOwner","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-owner","fleet.lifecycle":"independent"}}`
		mock.getByID["tBound"] = `{"address":"tBound","name":"fl1-coder-1","state":"live","parent":"tOwner","die_with_parent":true,"labels":{"fleet":"1","fleet.gen":"1","fleet.lineage":"lin-bound","fleet.parent_lineage":"lin-owner","fleet.lifecycle":"bound"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"tOwner","name":"fl0-orchestrator-1","state":"live"},
			{"address":"tBound","name":"fl1-coder-1","state":"live","parent":"tOwner","die_with_parent":true}
		]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     stateHome,
			"XDG_RUNTIME_DIR":    t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"close", "tOwner"}, deps); rc != 0 {
			t.Fatalf("close owner with bound child rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 {
			t.Fatalf("expected kill+rm, calls=%v", mock.calls)
		}
		if _, statErr := os.Stat(mboxPath); !os.IsNotExist(statErr) {
			t.Fatalf("expected bound child mailbox %s pruned, err=%v", mboxPath, statErr)
		}
	})

	t.Run("cycle refuses bound child and owner with live bound child", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tOwner"] = `{"address":"tOwner","name":"fl0-orchestrator-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-owner","fleet.lifecycle":"independent","fleet.harness":"opencode"}}`
		mock.getByID["tBound"] = `{"address":"tBound","name":"fl1-coder-1","state":"live","parent":"tOwner","die_with_parent":true,"status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lineage":"lin-bound","fleet.parent_lineage":"lin-owner","fleet.lifecycle":"bound","fleet.harness":"opencode"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"tOwner","name":"fl0-orchestrator-1","state":"live"},
			{"address":"tBound","name":"fl1-coder-1","state":"live","parent":"tOwner","die_with_parent":true}
		]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"cycle", "tBound", "--force"}, deps); rc != 3 {
			t.Fatalf("cycle bound child rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		stderr.Reset()
		if rc := Run(context.Background(), []string{"cycle", "tOwner", "--force"}, deps); rc != 3 {
			t.Fatalf("cycle owner with live bound child rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "tBound") {
			t.Fatalf("expected bound child named in stderr: %q", stderr.String())
		}
	})

	t.Run("tree ls who discover show markers and filter by lifecycle", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tO"] = `{"address":"tO","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-o","fleet.lifecycle":"independent","fleet.lane":"fleet-orchestrator"}}`
		mock.getByID["tB"] = `{"address":"tB","name":"fl1-coder-1","state":"live","parent":"tO","die_with_parent":true,"labels":{"fleet":"1","fleet.gen":"1","fleet.lineage":"lin-b","fleet.parent_lineage":"lin-o","fleet.lifecycle":"bound","fleet.lane":"fleet-coder"}}`
		mock.getByID["tL"] = `{"address":"tL","name":"fl1-reviewer-1","state":"live","parent":"tO","die_with_parent":true,"labels":{"fleet":"1","fleet.gen":"1","fleet.lineage":"lin-l","fleet.lane":"fleet-reviewer"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"tO","name":"fl0-orchestrator-1","state":"live"},
			{"address":"tB","name":"fl1-coder-1","state":"live","parent":"tO","die_with_parent":true},
			{"address":"tL","name":"fl1-reviewer-1","state":"live","parent":"tO","die_with_parent":true}
		]}`
		env := map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_RUNTIME_DIR": t.TempDir()}

		depsTree, outTree, _ := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"tree"}, depsTree); rc != 0 {
			t.Fatalf("tree rc=%d", rc)
		}
		if !strings.Contains(outTree.String(), "[bound]") || !strings.Contains(outTree.String(), "[legacy-bound]") {
			t.Fatalf("tree missing markers:\n%s", outTree.String())
		}

		depsLs, outLs, _ := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"ls"}, depsLs); rc != 0 {
			t.Fatalf("ls rc=%d", rc)
		}
		if !strings.Contains(outLs.String(), "[bound]") || !strings.Contains(outLs.String(), "[legacy-bound]") {
			t.Fatalf("ls missing markers:\n%s", outLs.String())
		}

		depsWho, outWho, _ := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"who", "--all", "--lifecycle", "bound"}, depsWho); rc != 0 {
			t.Fatalf("who rc=%d", rc)
		}
		if !strings.Contains(outWho.String(), "fl1-coder-1 [bound]") || strings.Contains(outWho.String(), "fl0-orchestrator-1") {
			t.Fatalf("who --lifecycle bound:\n%s", outWho.String())
		}

		depsDisc, outDisc, _ := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"discover", "--lifecycle", "legacy-bound"}, depsDisc); rc != 0 {
			t.Fatalf("discover rc=%d", rc)
		}
		if !strings.Contains(outDisc.String(), "fl1-reviewer-1 [legacy-bound]") || strings.Contains(outDisc.String(), "fl1-coder-1") {
			t.Fatalf("discover --lifecycle legacy-bound:\n%s", outDisc.String())
		}
	})
}

func TestWave2_CLIWiring(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("send uses Deliver gate and refuses blocked/non-fleet/secrets with exit 3", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tBlocked"] = `{"address":"tBlocked","name":"fl1-coder-1","state":"blocked","labels":{"fleet":"1"}}`
		mock.getByID["tShell"] = `{"address":"tShell","name":"sh","state":"live","labels":{}}`
		mock.getByID["tOK"] = `{"address":"tOK","name":"fl1-coder-2","state":"idle","labels":{"fleet":"1"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"send", "tBlocked", "hi"}, deps); rc != 3 {
			t.Fatalf("blocked rc=%d want 3 (stderr=%q)", rc, stderr.String())
		}
		stderr.Reset()
		if rc := Run(context.Background(), []string{"send", "tShell", "hi"}, deps); rc != 3 {
			t.Fatalf("non-fleet rc=%d want 3 (stderr=%q)", rc, stderr.String())
		}
		stderr.Reset()
		if rc := Run(context.Background(), []string{"send", "tOK", "echo $API_KEY"}, deps); rc != 3 {
			t.Fatalf("secret rc=%d want 3 (stderr=%q)", rc, stderr.String())
		}
		if rc := Run(context.Background(), []string{"send", "tOK", "hello"}, deps); rc != 0 {
			t.Fatalf("ok send rc=%d want 0 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("mail send supports kind/options/re/by and inbox --text uses FormatText", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		env := map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     stateHome,
			"XDG_RUNTIME_DIR":    t.TempDir(),
		}
		depsBad, _, stderrBad := testDeps(newMockHC(), env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"mail", "send", "lin-a", "hi", "--kind", "bogus"}, depsBad); rc != 2 {
			t.Fatalf("invalid kind rc=%d want 2 (stderr=%q)", rc, stderrBad.String())
		}
		depsSec, _, _ := testDeps(newMockHC(), env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"mail", "send", "lin-a", "use $GITHUB_TOKEN"}, depsSec); rc != 3 {
			t.Fatalf("secret mail rc=%d want 3", rc)
		}
		depsSend, _, stderrSend := testDeps(newMockHC(), env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"mail", "send", "lin-a", "choose one", "--from", "orch", "--kind", "ask", "--options", "yes,no", "--re", "m-0", "--by", "t1"}, depsSend); rc != 0 {
			t.Fatalf("mail send rc=%d stderr=%q", rc, stderrSend.String())
		}
		depsInbox, outInbox, stderrInbox := testDeps(newMockHC(), env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-a", "--text"}, depsInbox); rc != 0 {
			t.Fatalf("mail inbox --text rc=%d stderr=%q", rc, stderrInbox.String())
		}
		got := outInbox.String()
		for _, want := range []string{"<fleet-mail", "kind=ask", "options=yes,no", "by=t1", ">choose one</fleet-mail>"} {
			if !strings.Contains(got, want) {
				t.Fatalf("mail inbox --text missing %q in %q", want, got)
			}
		}
	})

	t.Run("sweep --dry-run --worklog-dir --json reports findings", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		wlDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(wlDir, "big.md"), []byte(strings.Repeat("x", 17000)), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, stderr := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"sweep", "--dry-run", "--worklog-dir", wlDir, "--json"}, deps); rc != 0 {
			t.Fatalf("sweep rc=%d stderr=%q", rc, stderr.String())
		}
		if !strings.Contains(out.String(), `"dry_run": true`) || !strings.Contains(out.String(), `"worklog_over_cap": 1`) {
			t.Fatalf("unexpected sweep output: %s", out.String())
		}
	})

	t.Run("cycle --clear clears storm waiver", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		stormPath := filepath.Join(stateHome, "herdr-fleet", "storm.json")
		g := station.NewStormGuard(station.StormGuardOptions{StatePath: stormPath, Limit: 2})
		g.Record("lin-storm", time.Now())
		g.Record("lin-storm", time.Now())
		if !g.Stopped("lin-storm") {
			t.Fatal("expected lin-storm latched stopped")
		}
		deps, out, stderr := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"cycle", "--clear", "lin-storm"}, deps); rc != 0 {
			t.Fatalf("cycle --clear rc=%d stderr=%q", rc, stderr.String())
		}
		if !strings.Contains(out.String(), "lin-storm") {
			t.Fatalf("unexpected out: %s", out.String())
		}
		g2 := station.NewStormGuard(station.StormGuardOptions{StatePath: stormPath, Limit: 2})
		if g2.Stopped("lin-storm") {
			t.Fatal("expected storm latch cleared")
		}
	})

	t.Run("hook pre-tool fails open on oversized stdin", func(t *testing.T) {
		t.Parallel()
		deps, out, stderr := testDeps(newMockHC(), map[string]string{"FLEET_LANE": "fleet-orchestrator"}, map[string]bool{"hc": true})
		deps.Stdin = strings.NewReader(strings.Repeat("a", (1<<20)+10))
		if rc := Run(context.Background(), []string{"hook", "pre-tool", "--harness", "claude"}, deps); rc != 0 {
			t.Fatalf("rc=%d want 0 (fail-open)", rc)
		}
		if strings.TrimSpace(out.String()) != "{}" || !strings.Contains(stderr.String(), "failing open") {
			t.Fatalf("out=%q stderr=%q", out.String(), stderr.String())
		}
	})

	t.Run("station serve arms StormGuard in storm.json", func(t *testing.T) {
		t.Parallel()
		src, err := os.ReadFile("cli.go")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), `StormGuard:`) || !strings.Contains(string(src), `filepath.Join(stateDir, "storm.json")`) {
			t.Fatalf("expected cmdStationServe to arm ServerOptions.StormGuard with storm.json")
		}
	})
}

func TestTabNaming_NewCycleAndLayoutRename(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("cmdNew names orchestrator and worker tabs", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-o","name":"","root":{"id":"ro","type":"row","children":[{"id":"po","type":"block","content":{"terminal":"t1"}}]}}]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.runJSON = `{"address":"t1","name":"fl0-orchestrator-1","state":"live"}`
		mock.getByID["t1"] = `{"address":"t1","name":"fl0-orchestrator-1","state":"live","first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--role", "orchestrator", "--space", "sp1", "--", "lead"}, deps); rc != 0 {
			t.Fatalf("new orch rc=%d stderr=%q", rc, stderr.String())
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "coordinator #1" {
			t.Fatalf("orch tab name = %v, want coordinator #1", tabs[0].(map[string]any)["name"])
		}

		storeW := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-w","name":"","root":{"id":"rw","type":"row","children":[{"id":"pw","type":"block","content":{"terminal":"t2"}}]}}]}]}`, 1)
		mockW := newMockHC()
		mockW.connectFn = storeW.handle
		mockW.runJSON = `{"address":"t2","name":"fl1-coder-1","state":"live"}`
		mockW.getByID["t2"] = `{"address":"t2","name":"fl1-coder-1","state":"live","first_message":{"sent":true}}`
		depsW, _, stderrW := testDeps(mockW, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--role", "coder", "--space", "sp1", "--", "work"}, depsW); rc != 0 {
			t.Fatalf("new coder rc=%d stderr=%q", rc, stderrW.String())
		}
		_ = json.Unmarshal(storeW.doc, &doc)
		tabs = doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "coder-1 #1" {
			t.Fatalf("worker tab name = %v, want coder-1 #1", tabs[0].(map[string]any)["name"])
		}
	})

	t.Run("cmdCycle preserves custom tab name and increments counter", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-w","name":"backend-fix #2","root":{"id":"rw","type":"row","children":[{"id":"pw","type":"block","content":{"terminal":"t4"}}]}}]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.getByID["t4"] = `{"address":"t4","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-w","fleet.harness":"opencode","herdr.space":"sp1"}}`
		mock.lsJSON = `{"terminals":[{"address":"t4","name":"fl1-coder-1","state":"live"}]}`
		mock.runJSON = `{"address":"t5","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
		mock.getByID["t5"] = `{"address":"t5","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"cycle", "t4", "--force"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d stderr=%q", rc, stderr.String())
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "backend-fix #3" {
			t.Fatalf("cycled tab name = %v, want backend-fix #3", tabs[0].(map[string]any)["name"])
		}
	})

	t.Run("layout rename --addr --name and --all with/without --force", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[
			{"id":"tab-o","name":"","root":{"id":"ro","type":"row","children":[{"id":"po","type":"block","content":{"terminal":"t1"}}]}},
			{"id":"tab-w","name":"custom-worker","root":{"id":"rw","type":"row","children":[{"id":"pw","type":"block","content":{"terminal":"t2"}}]}}
		]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.getByID["t1"] = `{"address":"t1","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"orchestrator","herdr.space":"sp1"}}`
		mock.getByID["t2"] = `{"address":"t2","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"fl1-coder-1","herdr.space":"sp1"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"t1","name":"fl0-orchestrator-1","state":"live"},
			{"address":"t2","name":"fl1-coder-1","state":"live"}
		]}`
		env := map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}

		// --all without --force fills empty name and preserves custom-worker.
		depsAll, _, stderrAll := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"layout", "rename", "--all", "--json"}, depsAll); rc != 0 {
			t.Fatalf("layout rename --all rc=%d stderr=%q", rc, stderrAll.String())
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "coordinator #1" || tabs[1].(map[string]any)["name"] != "custom-worker" {
			t.Fatalf("unexpected names after --all: %v, %v", tabs[0].(map[string]any)["name"], tabs[1].(map[string]any)["name"])
		}

		// --all --force overwrites custom-worker.
		depsForce, _, stderrForce := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"layout", "rename", "--all", "--force"}, depsForce); rc != 0 {
			t.Fatalf("layout rename --all --force rc=%d stderr=%q", rc, stderrForce.String())
		}
		_ = json.Unmarshal(store.doc, &doc)
		tabs = doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[1].(map[string]any)["name"] != "coder-1 #1" {
			t.Fatalf("expected forced name coder-1 #1, got %v", tabs[1].(map[string]any)["name"])
		}

		// --addr --name explicitly renames one tab.
		depsOne, _, stderrOne := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"layout", "rename", "--addr", "t2", "--name", "api-refactor #7"}, depsOne); rc != 0 {
			t.Fatalf("layout rename --addr rc=%d stderr=%q", rc, stderrOne.String())
		}
		_ = json.Unmarshal(store.doc, &doc)
		tabs = doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[1].(map[string]any)["name"] != "api-refactor #7" {
			t.Fatalf("expected api-refactor #7, got %v", tabs[1].(map[string]any)["name"])
		}
	})

	t.Run("cmdNew --tab-name sets initial tab name and cmdCycle appends #2", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-r","name":"","root":{"id":"rr","type":"row","children":[{"id":"pr","type":"block","content":{"terminal":"t10"}}]}}]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.runJSON = `{"address":"t10","name":"fl1-coder-1","state":"live"}`
		mock.getByID["t10"] = `{"address":"t10","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"first_message":{"sent":true},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-r","fleet.harness":"opencode","herdr.space":"sp1"}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"new", "--role", "coder", "--space", "sp1", "--tab-name", "research: auth", "--", "investigate"}, deps); rc != 0 {
			t.Fatalf("new --tab-name rc=%d stderr=%q", rc, stderr.String())
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "research: auth" {
			t.Fatalf("initial tab name = %v, want research: auth", tabs[0].(map[string]any)["name"])
		}

		mock.lsJSON = `{"terminals":[{"address":"t10","name":"fl1-coder-1","state":"live"}]}`
		mock.runJSON = `{"address":"t11","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
		mock.getByID["t11"] = `{"address":"t11","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
		depsC, _, stderrC := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}, map[string]bool{"hc": true, "opencode": true})
		if rc := Run(context.Background(), []string{"cycle", "t10", "--force"}, depsC); rc != 0 {
			t.Fatalf("cycle rc=%d stderr=%q", rc, stderrC.String())
		}
		_ = json.Unmarshal(store.doc, &doc)
		tabs = doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "research: auth #2" {
			t.Fatalf("cycled tab name = %v, want research: auth #2", tabs[0].(map[string]any)["name"])
		}
	})

	t.Run("layout rename works on non-LLM terminal without fleet or space labels", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		store := newFakeDocStore(`{"spaces":[{"id":"sp9","tabs":[{"id":"tab-sh","name":"","root":{"id":"rs","type":"row","children":[{"id":"ps","type":"block","content":{"terminal":"t99"}}]}}]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.getByID["t99"] = `{"address":"t99","name":"shell","state":"live","labels":{}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"layout", "rename", "--addr", "t99", "--name", "docker-setup"}, deps); rc != 0 {
			t.Fatalf("layout rename non-LLM rc=%d stderr=%q", rc, stderr.String())
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "docker-setup" {
			t.Fatalf("non-LLM tab name = %v, want docker-setup", tabs[0].(map[string]any)["name"])
		}
	})
}

func TestCmdRun(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("missing command returns exit 2", func(t *testing.T) {
		t.Parallel()
		deps, _, _ := testDeps(newMockHC(), map[string]string{"HERDR_FLEET_CONFIG": cfgPath}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--tab-name", "tests"}, deps); rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if rc := Run(context.Background(), []string{"run", "--"}, deps); rc != 2 {
			t.Fatalf("empty after -- rc=%d, want 2", rc)
		}
	})

	t.Run("explicit --tab-name sets tab, labels fleet.kind=cmd, omits fleet=1", func(t *testing.T) {
		t.Parallel()
		store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-c","name":"","root":{"id":"rc","type":"row","children":[{"id":"pc","type":"block","content":{"terminal":"t30"}}]}}]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.getByID["t0"] = `{"address":"t0","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"orchestrator","herdr.space":"sp1"}}`
		mock.runJSON = `{"address":"t30","name":"unit-tests","state":"live"}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"HC_TERMINAL_ID":     "t0",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--tab-name", "unit tests", "--name", "unit-tests", "--cwd", "/repo", "--", "go", "test", "./..."}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		for _, want := range []string{"--label fleet.kind=cmd", "--label herdr.space=sp1", "--label fleet.parent_lineage=orchestrator", "--cwd /repo", "--no-parent", "--outlive-parent", "-- go test ./..."} {
			if !strings.Contains(runArgs, want) {
				t.Fatalf("missing %q in %q", want, runArgs)
			}
		}
		if strings.Contains(runArgs, "--label fleet=1") {
			t.Fatalf("command tab must not carry fleet=1: %q", runArgs)
		}
		var doc map[string]any
		_ = json.Unmarshal(store.doc, &doc)
		tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
		if tabs[0].(map[string]any)["name"] != "unit tests" {
			t.Fatalf("tab name = %v, want unit tests", tabs[0].(map[string]any)["name"])
		}
	})

	t.Run("default derived tab name and --json output", func(t *testing.T) {
		t.Parallel()
		store := newFakeDocStore(`{"spaces":[{"id":"sp1","tabs":[{"id":"tab-d","name":"","root":{"id":"rd","type":"row","children":[{"id":"pd","type":"block","content":{"terminal":"t31"}}]}}]}]}`, 1)
		mock := newMockHC()
		mock.connectFn = store.handle
		mock.runJSON = `{"address":"t31","name":"docker","state":"live"}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--space", "sp1", "--json", "--", "/usr/bin/docker", "compose", "up"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		var rec struct {
			Address string `json:"address"`
			TabName string `json:"tab_name"`
			Command string `json:"command"`
			Space   string `json:"space"`
		}
		if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal json: %v (%s)", err, out.String())
		}
		if rec.Address != "t31" || rec.TabName != "docker compose" || rec.Space != "sp1" || rec.Command != "/usr/bin/docker compose up" {
			t.Fatalf("unexpected record: %+v", rec)
		}
	})

	t.Run("MAX_CMD_TABS enforces live fleet.kind=cmd cap and allows env override", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[
			{"address":"c1","state":"live","labels":{"fleet.kind":"cmd"}},
			{"address":"c2","state":"live","labels":{"fleet.kind":"cmd"}},
			{"address":"a1","state":"live","labels":{"fleet":"1"}},
			{"address":"c3","state":"closed","labels":{"fleet.kind":"cmd"}}
		]}`
		mock.runJSON = `{"address":"c4","name":"ok","state":"live"}`

		// Override to 2: 2 live cmd tabs already exist -> refused (exit 3).
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"MAX_CMD_TABS":       "2",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--no-space", "--", "echo", "hi"}, deps); rc != 3 {
			t.Fatalf("rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "MAX_CMD_TABS 2") {
			t.Fatalf("expected MAX_CMD_TABS 2 in stderr, got %q", stderr.String())
		}

		// Override to 3: 2 live cmd tabs < 3 -> allowed.
		deps3, _, stderr3 := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"MAX_CMD_TABS":       "3",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--no-space", "--", "echo", "hi"}, deps3); rc != 0 {
			t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr3.String())
		}

		// Override to 0: disables cap.
		deps0, _, stderr0 := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"MAX_CMD_TABS":       "0",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--no-space", "--", "echo", "hi"}, deps0); rc != 0 {
			t.Fatalf("rc=%d, want 0 with MAX_CMD_TABS=0 (stderr=%q)", rc, stderr0.String())
		}

		// Invalid value -> exit 2.
		depsBad, _, stderrBad := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"MAX_CMD_TABS":       "-1",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--no-space", "--", "echo", "hi"}, depsBad); rc != 2 {
			t.Fatalf("rc=%d, want 2 for negative MAX_CMD_TABS (stderr=%q)", rc, stderrBad.String())
		}
	})

	t.Run("--no-space omits herdr.space and skips SetTabName", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t0"] = `{"address":"t0","name":"fl0-orchestrator-1","state":"live","labels":{"herdr.space":"sp1"}}`
		mock.runJSON = `{"address":"t32","name":"bg","state":"live"}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"HC_TERMINAL_ID":     "t0",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"run", "--no-space", "--", "sleep", "5"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if strings.Contains(runArgs, "herdr.space") {
			t.Fatalf("did not expect herdr.space with --no-space: %q", runArgs)
		}
		if mock.countCmd("connect") != 0 {
			t.Fatalf("did not expect connect/SetTabName with --no-space, calls=%v", mock.calls)
		}
	})
}

func TestRun_RecordsAgyConversationBinding(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	deps, _, _ := testDeps(newMockHC(), map[string]string{
		"HC_TERMINAL_ID":              "t20",
		"ANTIGRAVITY_CONVERSATION_ID": "conv-uuid-999",
		"XDG_STATE_HOME":              stateHome,
	}, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"--help"}, deps); rc != 0 {
		t.Fatalf("rc=%d, want 0", rc)
	}
	bindingPath := filepath.Join(stateHome, "herdr-fleet", "conv", "t20")
	data, err := os.ReadFile(bindingPath)
	if err != nil {
		t.Fatalf("expected binding file %s: %v", bindingPath, err)
	}
	if strings.TrimSpace(string(data)) != "conv-uuid-999" {
		t.Fatalf("binding = %q, want conv-uuid-999", string(data))
	}
}

func TestCmdDoctor_Fix(t *testing.T) {
	t.Parallel()

	t.Run("unknown flag exits 2", func(t *testing.T) {
		t.Parallel()
		deps, _, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"doctor", "--bogus"}, deps); rc != 2 {
			t.Fatalf("rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("moves stale lock aside and exits 0", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		stateDir := filepath.Join(stateHome, "herdr-fleet")
		unlock, err := lineage.Lock(stateDir, "lin-stale-doc")
		if err != nil {
			t.Fatalf("Lock() error: %v", err)
		}
		unlock()

		cfgDir := filepath.Join(t.TempDir(), "herdr-fleet")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"harness_order":["hc"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME":     stateHome,
			"HERDR_FLEET_CONFIG": cfgPath,
			"HOME":               t.TempDir(),
		}, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor", "--fix"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%q stderr=%q)", rc, out.String(), stderr.String())
		}
		if !strings.Contains(out.String(), "moved 1 stale lock(s), 0 dead socket(s)") {
			t.Errorf("unexpected output: %q", out.String())
		}
		if _, err := os.Stat(filepath.Join(stateDir, "lineage", "lin-stale-doc.lock")); !os.IsNotExist(err) {
			t.Errorf("stale lock should have been moved aside, stat err=%v", err)
		}
	})

	t.Run("never touches live station socket", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		stateDir := filepath.Join(stateHome, "herdr-fleet")
		runtimeDir := t.TempDir()
		sock := station.SocketPath(func(k string) string {
			if k == "XDG_RUNTIME_DIR" {
				return runtimeDir
			}
			return ""
		})
		srv := station.NewServer(station.ServerConfig{
			SocketPath: sock,
			StateDir:   stateDir,
			HC:         hc.New(newMockHC()),
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() { errCh <- srv.Serve(ctx) }()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := station.NewClient(sock).Health(ctx); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": runtimeDir,
			"HOME":            t.TempDir(),
		}, map[string]bool{"hc": true})
		_ = Run(context.Background(), []string{"doctor", "--fix"}, deps)
		if _, err := os.Stat(sock); err != nil {
			t.Fatalf("live station socket must not be moved, stat err=%v (out=%q)", err, out.String())
		}
		cancel()
		<-errCh
	})
}

func TestADR0018_Wave1_LimitsBudgetsAndScope(t *testing.T) {
	t.Parallel()

	t.Run("new validates --scope and inherits from parent", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME":  t.TempDir(),
			"XDG_CONFIG_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--scope", "bad/../scope", "--", "task"}, deps); rc != 2 {
			t.Fatalf("invalid scope rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}

		mock = newMockHC()
		mock.getByID["tP"] = `{"address":"tP","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-p","fleet.scope":"team/a"}}`
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":true}}`
		deps, _, stderr = testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":  "tP",
			"XDG_STATE_HOME":  t.TempDir(),
			"XDG_CONFIG_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "inherited task"}, deps); rc != 0 {
			t.Fatalf("inherited scope rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if runArgs := strings.Join(mock.findCall("run"), " "); !strings.Contains(runArgs, "fleet.scope=team/a") {
			t.Fatalf("run args %q missing inherited fleet.scope=team/a", runArgs)
		}
	})

	t.Run("new enforces limits.toml depth, children, local_tabs and budgets.toml ancestor scope", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)

		// depth = 0 refuses gen 0.
		limDepth := filepath.Join(dir, "limits-depth.toml")
		_ = os.WriteFile(limDepth, []byte("depth = 0\nunknown_key = 42\n"), 0o600)
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limDepth,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "task"}, deps); rc != 3 {
			t.Fatalf("depth=0 rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "unknown_key") {
			t.Errorf("expected unknown_key warning on stderr, got %q", stderr.String())
		}

		// local_tabs = 0 refuses local start even when 0 tabs exist.
		limLocal := filepath.Join(dir, "limits-local.toml")
		_ = os.WriteFile(limLocal, []byte("local_tabs = 0\n"), 0o600)
		mock = newMockHC()
		deps, _, stderr = testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limLocal,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "task"}, deps); rc != 3 {
			t.Fatalf("local_tabs=0 rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}

		// children = 1 refuses when parent already has 1 live child.
		limChildren := filepath.Join(dir, "limits-children.toml")
		_ = os.WriteFile(limChildren, []byte("children = 1\n"), 0o600)
		mock = newMockHC()
		mock.getByID["tP"] = `{"address":"tP","state":"live","labels":{"fleet":"1","fleet.gen":"0","fleet.lineage":"lin-p"}}`
		mock.lsJSON = `{"terminals":[{"address":"tC1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.parent_lineage":"lin-p"}}]}`
		deps, _, stderr = testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"HERDR_FLEET_LIMITS": limChildren,
			"HC_TERMINAL_ID":     "tP",
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "task"}, deps); rc != 3 {
			t.Fatalf("children=1 rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}

		// budgets.toml ancestor scope cap: scope:a = 1 blocks new tab in a/b when a/c exists.
		budFile := filepath.Join(dir, "budgets.toml")
		_ = os.WriteFile(budFile, []byte("\"scope:a\" = 1\n"), 0o600)
		mock = newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.scope":"a/c"}}]}`
		deps, _, stderr = testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG":  emptyCfg,
			"HERDR_FLEET_BUDGETS": budFile,
			"XDG_STATE_HOME":      t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--scope", "a/b", "--", "task"}, deps); rc != 3 {
			t.Fatalf("ancestor scope budget rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), `scope "a"`) {
			t.Errorf("expected ancestor scope refusal message, got %q", stderr.String())
		}
	})

	t.Run("cycle preserves fleet.scope", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t1"] = `{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-sc","fleet.scope":"team/x"}}`
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME":  t.TempDir(),
			"XDG_CONFIG_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"cycle", "--force", "t1"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if runArgs := strings.Join(mock.findCall("run"), " "); !strings.Contains(runArgs, "fleet.scope=team/x") {
			t.Fatalf("cycle run args %q missing fleet.scope=team/x", runArgs)
		}
	})

	t.Run("send and read enforce caller scope reachability", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tA"] = `{"address":"tA","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.scope":"a"}}`
		mock.getByID["tB"] = `{"address":"tB","name":"fl1-coder-2","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.scope":"b"}}`
		mock.getByID["tAB"] = `{"address":"tAB","name":"fl2-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.scope":"a/b"}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tA",
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"send", "tB", "hello"}, deps); rc != 3 {
			t.Fatalf("out-of-scope send rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if rc := Run(context.Background(), []string{"read", "tB"}, deps); rc != 3 {
			t.Fatalf("out-of-scope read rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if rc := Run(context.Background(), []string{"send", "tAB", "hello"}, deps); rc != 0 {
			t.Fatalf("in-scope send rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if rc := Run(context.Background(), []string{"read", "tAB"}, deps); rc != 0 {
			t.Fatalf("in-scope read rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("doctor surfaces limits and budgets parse warnings", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config")
		_ = os.WriteFile(cfgPath, []byte(""), 0o600)
		limPath := filepath.Join(dir, "limits.toml")
		_ = os.WriteFile(limPath, []byte("weird_limit = 7\n"), 0o600)
		budPath := filepath.Join(dir, "budgets.toml")
		_ = os.WriteFile(budPath, []byte("weird_budget = 9\n"), 0o600)
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG":  cfgPath,
			"HERDR_FLEET_LIMITS":  limPath,
			"HERDR_FLEET_BUDGETS": budPath,
			"XDG_STATE_HOME":      t.TempDir(),
			"HOME":                t.TempDir(),
		}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 (out=%q)", rc, out.String())
		}
		if !strings.Contains(out.String(), "limits warning:") || !strings.Contains(out.String(), "weird_limit") {
			t.Errorf("doctor missing limits warning: %q", out.String())
		}
		if !strings.Contains(out.String(), "budgets warning:") || !strings.Contains(out.String(), "weird_budget") {
			t.Errorf("doctor missing budgets warning: %q", out.String())
		}
	})

	t.Run("new --scope strips contradictory fleet.scope label", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)

		mock := newMockHC()
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     t.TempDir(),
			"XDG_CONFIG_HOME":    t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--scope", "team/a", "--label", "fleet.scope=other", "--", "task"}, deps); rc != 0 {
			t.Fatalf("new with --scope and --label rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		if !strings.Contains(runArgs, "fleet.scope=team/a") {
			t.Fatalf("run args %q missing fleet.scope=team/a", runArgs)
		}
		if strings.Contains(runArgs, "fleet.scope=other") {
			t.Fatalf("run args %q should not contain contradictory fleet.scope=other", runArgs)
		}

		// Enforces budget against team/a (not other).
		budFile := filepath.Join(dir, "budgets.toml")
		_ = os.WriteFile(budFile, []byte("\"scope:team/a\" = 1\n\"scope:other\" = 5\n"), 0o600)
		mock = newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.scope":"team/a"}}]}`
		deps, _, stderr = testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG":  emptyCfg,
			"HERDR_FLEET_BUDGETS": budFile,
			"XDG_STATE_HOME":      t.TempDir(),
			"XDG_CONFIG_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--scope", "team/a", "--label", "fleet.scope=other", "--", "task"}, deps); rc != 3 {
			t.Fatalf("expected team/a budget refusal rc=3, got %d (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), `scope "team/a"`) {
			t.Errorf("expected refusal for scope \"team/a\", got %q", stderr.String())
		}
	})

	t.Run("new enforces budgets.toml total_local_tabs including 0 cap", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)

		budZero := filepath.Join(dir, "budgets-zero.toml")
		_ = os.WriteFile(budZero, []byte("total_local_tabs = 0\n"), 0o600)
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG":  emptyCfg,
			"HERDR_FLEET_BUDGETS": budZero,
			"XDG_STATE_HOME":      t.TempDir(),
			"XDG_CONFIG_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "task"}, deps); rc != 3 {
			t.Fatalf("total_local_tabs=0 rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "total_local_tabs cap 0") {
			t.Errorf("expected total_local_tabs cap 0 refusal, got %q", stderr.String())
		}

		budOne := filepath.Join(dir, "budgets-one.toml")
		_ = os.WriteFile(budOne, []byte("total_local_tabs = 1\n"), 0o600)
		mock = newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1"}}]}`
		deps, _, stderr = testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG":  emptyCfg,
			"HERDR_FLEET_BUDGETS": budOne,
			"XDG_STATE_HOME":      t.TempDir(),
			"XDG_CONFIG_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--", "task"}, deps); rc != 3 {
			t.Fatalf("total_local_tabs=1 rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "total_local_tabs cap 1") {
			t.Errorf("expected total_local_tabs cap 1 refusal, got %q", stderr.String())
		}
	})
}

func TestCmdLayoutNewSpace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config")
	_ = os.WriteFile(cfgPath, []byte(""), 0o600)
	env := map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": t.TempDir()}

	store := newFakeDocStore(`{"extra":"keep","spaces":[{"id":"sp1","folder":"/tmp","name":"main","tabs":[]}]}`, 1)
	mock := newMockHC()
	mock.connectFn = store.handle

	// Generated ID plain stdout.
	deps, out, stderr := testDeps(mock, env, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"layout", "new-space", "scratch"}, deps); rc != 0 {
		t.Fatalf("layout new-space rc=%d stderr=%q", rc, stderr.String())
	}
	createdID := strings.TrimSpace(out.String())
	if len(createdID) != 34 || !strings.HasPrefix(createdID, "sp") {
		t.Fatalf("createdID = %q, want sp<32-hex>", createdID)
	}

	// Explicit ID with --json.
	depsJSON, outJSON, stderrJSON := testDeps(mock, env, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"layout", "new-space", "team-a", "--id", "spcustom", "--json"}, depsJSON); rc != 0 {
		t.Fatalf("layout new-space --json rc=%d stderr=%q", rc, stderrJSON.String())
	}
	var res layoutNewSpaceResult
	if err := json.Unmarshal(outJSON.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal json stdout %q: %v", outJSON.String(), err)
	}
	if res.ID != "spcustom" || res.Name != "team-a" {
		t.Fatalf("unexpected json result: %+v", res)
	}

	var doc map[string]any
	if err := json.Unmarshal(store.doc, &doc); err != nil {
		t.Fatalf("unmarshal doc: %v", err)
	}
	if doc["extra"] != "keep" {
		t.Errorf("lost top-level extra field: %v", doc["extra"])
	}
	spaces := doc["spaces"].([]any)
	if len(spaces) != 3 {
		t.Fatalf("got %d spaces, want 3", len(spaces))
	}
	sp2 := spaces[2].(map[string]any)
	if sp2["id"] != "spcustom" || sp2["name"] != "team-a" || sp2["folder"] != "" {
		t.Errorf("unexpected created space: %#v", sp2)
	}
	if tabs, ok := sp2["tabs"].([]any); !ok || len(tabs) != 0 {
		t.Errorf("unexpected tabs: %#v", sp2["tabs"])
	}

	// Duplicate ID fails with exit 1.
	depsDup, _, _ := testDeps(mock, env, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"layout", "new-space", "dup", "--id", "spcustom"}, depsDup); rc != 1 {
		t.Fatalf("duplicate id rc=%d, want 1", rc)
	}

	// Missing/whitespace name fails with exit 2.
	depsEmpty, _, _ := testDeps(mock, env, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"layout", "new-space", "   "}, depsEmpty); rc != 2 {
		t.Fatalf("whitespace name rc=%d, want 2", rc)
	}
	depsMissing, _, _ := testDeps(mock, env, map[string]bool{"hc": true})
	if rc := Run(context.Background(), []string{"layout", "new-space"}, depsMissing); rc != 2 {
		t.Fatalf("missing name rc=%d, want 2", rc)
	}
}

func TestADR0022_Wave2_TwoPhaseReportAndDetached(t *testing.T) {
	t.Parallel()

	t.Run("two-phase report live unambiguous parent delivers and acks", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.getByID["tParent"] = `{"address":"tParent","name":"fl0-orchestrator-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[{"address":"tParent","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-parent"}}]}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "wave2 ok"}, deps); rc != 0 {
			t.Fatalf("report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		stateDir := config.StateDir(deps.Getenv)
		unread, err := mail.Inbox(stateDir, "lin-parent", true)
		if err != nil {
			t.Fatalf("Inbox(unread) err: %v", err)
		}
		if len(unread) != 0 {
			t.Fatalf("got %d unread messages, want 0 (acked on live delivery)", len(unread))
		}
		all, err := mail.Inbox(stateDir, "lin-parent", false)
		if err != nil {
			t.Fatalf("Inbox(all) err: %v", err)
		}
		if len(all) != 1 || !all[0].Acked || all[0].From != "lin-child" || all[0].Kind != "status" {
			t.Fatalf("unexpected mailbox contents: %+v", all)
		}
	})

	t.Run("two-phase report mid-respawn 2 live tabs queues unread", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[
			{"address":"tP1","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-parent"}},
			{"address":"tP2","name":"fl0-orchestrator-2","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-parent"}}
		]}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "cutover msg"}, deps); rc != 0 {
			t.Fatalf("report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "queued in mailbox for lineage lin-parent") {
			t.Errorf("expected queued notice on stderr, got %q", stderr.String())
		}
		unread, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", true)
		if err != nil || len(unread) != 1 || unread[0].Body != "cutover msg" {
			t.Fatalf("unread=%+v err=%v, want 1 queued message", unread, err)
		}
	})

	t.Run("two-phase report 0 live tabs queues unread", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[]}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "offline msg"}, deps); rc != 0 {
			t.Fatalf("report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "queued in mailbox for lineage lin-parent") {
			t.Errorf("expected queued notice on stderr, got %q", stderr.String())
		}
		unread, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", true)
		if err != nil || len(unread) != 1 || unread[0].Body != "offline msg" {
			t.Fatalf("unread=%+v err=%v, want 1 queued message", unread, err)
		}
	})

	t.Run("two-phase report deliver error queues unread", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.getByID["tParent"] = `{"address":"tParent","name":"fl0-orchestrator-1","state":"live","status":{"state":"blocked"},"labels":{"fleet":"1","fleet.lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[{"address":"tParent","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-parent"}}]}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "blocked msg"}, deps); rc != 0 {
			t.Fatalf("report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "queued in mailbox for lineage lin-parent") {
			t.Errorf("expected queued notice on stderr, got %q", stderr.String())
		}
		unread, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", true)
		if err != nil || len(unread) != 1 || unread[0].Body != "blocked msg" {
			t.Fatalf("unread=%+v err=%v, want 1 queued message", unread, err)
		}
	})

	t.Run("two-phase report refuses secrets before enqueue", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[]}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "leaked", "$GITHUB_TOKEN"}, deps); rc != 3 {
			t.Fatalf("secret report rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		all, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", false)
		if err != nil || len(all) != 0 {
			t.Fatalf("expected 0 enqueued messages on secret refusal, got %+v (err=%v)", all, err)
		}
	})

	t.Run("new --detached isolates root coordinator from caller", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		emptyCfg := filepath.Join(dir, "config")
		_ = os.WriteFile(emptyCfg, []byte(""), 0o600)

		mock := newMockHC()
		mock.getByID["tCaller"] = `{"address":"tCaller","name":"fl1-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"1","fleet.lineage":"parent-lin","herdr.space":"sp-parent","fleet.scope":"parent-scope"}}`
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":true}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":     "tCaller",
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     t.TempDir(),
			"XDG_CONFIG_HOME":    t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--detached", "--lane", "orchestrator", "--space", "sp-new", "--lineage", "personal-tasks", "--scope", "personal-tasks", "--", "coord"}, deps); rc != 0 {
			t.Fatalf("detached new rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		runArgs := strings.Join(mock.findCall("run"), " ")
		for _, want := range []string{"fleet.gen=0", "fleet.lineage=personal-tasks", "fleet.scope=personal-tasks", "herdr.space=sp-new"} {
			if !strings.Contains(runArgs, want) {
				t.Errorf("detached run args %q missing %q", runArgs, want)
			}
		}
		if strings.Contains(runArgs, "fleet.parent_lineage=") {
			t.Errorf("detached run args %q must omit fleet.parent_lineage", runArgs)
		}

		// When --space and --scope are omitted, must NOT inherit from caller.
		mock = newMockHC()
		mock.getByID["tCaller"] = `{"address":"tCaller","name":"fl1-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.gen":"1","fleet.lineage":"parent-lin","herdr.space":"sp-parent","fleet.scope":"parent-scope"}}`
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":true}}`
		deps, _, stderr = testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":     "tCaller",
			"HERDR_FLEET_CONFIG": emptyCfg,
			"XDG_STATE_HOME":     t.TempDir(),
			"XDG_CONFIG_HOME":    t.TempDir(),
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"new", "--detached", "--lane", "orchestrator", "--", "coord2"}, deps); rc != 0 {
			t.Fatalf("detached new (no space/scope) rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		runArgs = strings.Join(mock.findCall("run"), " ")
		for _, forbid := range []string{"herdr.space=sp-parent", "fleet.scope=parent-scope", "fleet.parent_lineage="} {
			if strings.Contains(runArgs, forbid) {
				t.Errorf("detached run args %q must not contain %q", runArgs, forbid)
			}
		}
		if !strings.Contains(runArgs, "fleet.gen=0") {
			t.Errorf("detached run args %q missing fleet.gen=0", runArgs)
		}
	})

	t.Run("two-phase report list error queues unread and returns 0", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.lsJSON = `{not valid json`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "list err msg"}, deps); rc != 0 {
			t.Fatalf("report rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "queued in mailbox for lineage lin-parent") || !strings.Contains(stderr.String(), "list failed:") {
			t.Errorf("expected queued list-failed notice on stderr, got %q", stderr.String())
		}
		unread, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", true)
		if err != nil || len(unread) != 1 || unread[0].Body != "list err msg" {
			t.Fatalf("unread=%+v err=%v, want 1 queued message", unread, err)
		}
	})

	t.Run("structured report verbs, 300-rune cap, and legacy compatibility", func(t *testing.T) {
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
			stateHome := t.TempDir()
			mock := newMockHC()
			mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
			mock.lsJSON = `{"terminals":[]}`
			deps, _, stderr := testDeps(mock, map[string]string{
				"HC_TERMINAL_ID": "tChild",
				"XDG_STATE_HOME": stateHome,
			}, map[string]bool{"hc": true})
			if rc := Run(context.Background(), []string{"report", tc.verb, "hello", "world"}, deps); rc != 0 {
				t.Fatalf("report %s rc=%d, want 0 (stderr=%q)", tc.verb, rc, stderr.String())
			}
			msgs, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", true)
			if err != nil || len(msgs) != 1 {
				t.Fatalf("verb %s: msgs=%+v err=%v, want 1", tc.verb, msgs, err)
			}
			wantBody := "[" + tc.verb + "] hello world"
			if msgs[0].Body != wantBody || msgs[0].Kind != tc.wantKind {
				t.Errorf("verb %s: got (body=%q, kind=%q), want (%q, %q)", tc.verb, msgs[0].Body, msgs[0].Kind, wantBody, tc.wantKind)
			}
		}

		// Empty verb text refused with exit 2 and 0 stored.
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[]}`
		deps, _, _ := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "done", "   "}, deps); rc != 2 {
			t.Fatalf("empty verb text rc=%d, want 2", rc)
		}
		if msgs, _ := mail.Inbox(config.StateDir(deps.Getenv), "lin-parent", false); len(msgs) != 0 {
			t.Fatalf("expected 0 messages for empty verb text, got %+v", msgs)
		}

		// Exactly 300 runes passes; 301 runes refused with exit 2 and 0 stored.
		ok300 := strings.Repeat("é", 300)
		deps300, _, stderr300 := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "progress", ok300}, deps300); rc != 0 {
			t.Fatalf("300-rune report rc=%d, want 0 (stderr=%q)", rc, stderr300.String())
		}

		stateHome301 := t.TempDir()
		bad301 := strings.Repeat("é", 301)
		deps301, _, stderr301 := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHome301,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "progress", bad301}, deps301); rc != 2 {
			t.Fatalf("301-rune report rc=%d, want 2", rc)
		}
		if !strings.Contains(stderr301.String(), "exceeds 300 characters (301)") {
			t.Errorf("unexpected 301-rune stderr: %q", stderr301.String())
		}
		if msgs, _ := mail.Inbox(config.StateDir(deps301.Getenv), "lin-parent", false); len(msgs) != 0 {
			t.Fatalf("expected 0 messages for 301-rune refusal, got %+v", msgs)
		}

		// Legacy verb-less report: no cap, no prefix, kind status.
		stateHomeLeg := t.TempDir()
		longLegacy := strings.Repeat("x", 350)
		depsLeg, _, stderrLeg := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tChild",
			"XDG_STATE_HOME": stateHomeLeg,
		}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", longLegacy}, depsLeg); rc != 0 {
			t.Fatalf("legacy long report rc=%d, want 0 (stderr=%q)", rc, stderrLeg.String())
		}
		msgs, err := mail.Inbox(config.StateDir(depsLeg.Getenv), "lin-parent", true)
		if err != nil || len(msgs) != 1 || msgs[0].Body != longLegacy || msgs[0].Kind != "status" {
			t.Fatalf("legacy report msgs=%+v err=%v", msgs, err)
		}
	})
}

type fnRunner func(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error)

func (f fnRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	return f(ctx, dir, args...)
}

func TestWave4_CutoverDriftStoreBodyAndSweepPrune(t *testing.T) {
	t.Parallel()

	t.Run("cmdCycle aborts and rolls back replacement on cutover drift", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		cfgPath := filepath.Join(t.TempDir(), "empty.cfg")
		_ = os.WriteFile(cfgPath, nil, 0o600)
		mock := newMockHC()
		mock.getByID["tOld"] = `{"address":"tOld","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-drift"}}`
		mock.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"},"first_message":{"sent":true}}`
		mock.lsJSON = `{"terminals":[{"address":"tOld","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-drift"}}]}`

		var mu sync.Mutex
		runSeen := false
		var r hc.Runner = fnRunner(func(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "run" {
				mu.Lock()
				runSeen = true
				mu.Unlock()
			}
			if len(args) >= 2 && args[0] == "get" && args[1] == "tOld" {
				mu.Lock()
				drifted := runSeen
				mu.Unlock()
				if drifted {
					mock.mu.Lock()
					mock.calls = append(mock.calls, append([]string{}, args...))
					mock.mu.Unlock()
					return []byte(`{"address":"tOld","name":"fl1-coder-1","state":"live","status":{"state":"working"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-drift"}}`), nil, 0, nil
				}
			}
			return mock.Run(ctx, dir, args...)
		})

		deps := Deps{
			Client: hc.New(r),
			Stdout: &bytes.Buffer{},
			Stderr: &bytes.Buffer{},
			Getenv: func(k string) string {
				return map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": stateHome}[k]
			},
			Getwd:          func() (string, error) { return "/tmp", nil },
			LookPath:       func(name string) (string, error) { return "/bin/" + name, nil },
			Sleep:          func(time.Duration) {},
			Worktree:       func(context.Context, string, string, string) (string, error) { return "", nil },
			WorktreeAttach: func(_ context.Context, p string) (string, error) { return p, nil },
		}
		rc := Run(context.Background(), []string{"cycle", "--force", "tOld"}, deps)
		if rc != 3 {
			t.Fatalf("drift cycle rc=%d, want 3 (stderr=%q)", rc, deps.Stderr.(*bytes.Buffer).String())
		}
		stderr := deps.Stderr.(*bytes.Buffer).String()
		if !strings.Contains(stderr, "cutover aborted") || !strings.Contains(stderr, "rolled back replacement t9") {
			t.Fatalf("unexpected stderr: %q", stderr)
		}
		killedNew, killedOld := false, false
		mock.mu.Lock()
		for _, c := range mock.calls {
			if len(c) >= 2 && c[0] == "kill" {
				if c[1] == "t9" {
					killedNew = true
				}
				if c[1] == "tOld" {
					killedOld = true
				}
			}
		}
		mock.mu.Unlock()
		if !killedNew || killedOld {
			t.Fatalf("killedNew=%v killedOld=%v, want true/false", killedNew, killedOld)
		}
	})

	t.Run("mail send and report store bodies >1000B and reject >256KiB", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		rtDir := t.TempDir()
		mock := newMockHC()
		mock.getByID["tChild"] = `{"address":"tChild","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-child","fleet.parent_lineage":"lin-parent"}}`
		mock.lsJSON = `{"terminals":[]}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":  "tChild",
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": rtDir,
		}, map[string]bool{"hc": true})

		// Multi-byte UTF-8 body exceeding InlineBodyLimit (1000B); pass --allow-long per ADR-0017.
		longUTF8 := strings.Repeat("é", 600) // 1200 bytes, valid UTF-8
		if rc := Run(context.Background(), []string{"mail", "send", "lin-dst", "--allow-long", longUTF8}, deps); rc != 0 {
			t.Fatalf("mail send long rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		stateDir := config.StateDir(deps.Getenv)
		msgs, err := mail.Inbox(stateDir, "lin-dst", false)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("mail inbox = %+v err=%v", msgs, err)
		}
		if msgs[0].BodyRef == "" || len(msgs[0].Body) > mail.InlineBodyLimit || !utf8.ValidString(msgs[0].Body) {
			t.Fatalf("unexpected stored mail message: ref=%q inlineLen=%d validUTF8=%v", msgs[0].BodyRef, len(msgs[0].Body), utf8.ValidString(msgs[0].Body))
		}
		loaded, err := mail.LoadBody(stateDir, msgs[0].BodyRef)
		if err != nil || loaded != longUTF8 {
			t.Fatalf("LoadBody mismatch: err=%v len=%d want=%d", err, len(loaded), len(longUTF8))
		}

		// Legacy report >1000B also stores via StoreBody.
		if rc := Run(context.Background(), []string{"report", longUTF8}, deps); rc != 0 {
			t.Fatalf("report long rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		rm, err := mail.Inbox(stateDir, "lin-parent", false)
		if err != nil || len(rm) != 1 || rm[0].BodyRef == "" || len(rm[0].Body) > mail.InlineBodyLimit || !utf8.ValidString(rm[0].Body) {
			t.Fatalf("unexpected stored report: %+v err=%v", rm, err)
		}

		// >MaxBodySize (256 KiB) rejected with exit 2 and 0 stored.
		tooBig := strings.Repeat("z", mail.MaxBodySize+1)
		if rc := Run(context.Background(), []string{"mail", "send", "lin-big", tooBig}, deps); rc != 2 {
			t.Fatalf("oversize mail send rc=%d, want 2", rc)
		}
		if bigMsgs, _ := mail.Inbox(stateDir, "lin-big", false); len(bigMsgs) != 0 {
			t.Fatalf("oversize mail should not be stored, got %+v", bigMsgs)
		}
		if rc := Run(context.Background(), []string{"report", tooBig}, deps); rc != 2 {
			t.Fatalf("oversize report rc=%d, want 2", rc)
		}
	})

	t.Run("cmdSweep reports pruned_mail in text and JSON", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		deps, out, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		stateDir := config.StateDir(deps.Getenv)
		oldTime := time.Now().UTC().Add(-15 * 24 * time.Hour).Format(time.RFC3339)
		m, err := mail.Append(stateDir, "lin-sw", mail.Message{From: "w1", To: "lin-sw", Body: "done", CreatedAt: oldTime})
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		if err := mail.Ack(stateDir, "lin-sw", m.ID); err != nil {
			t.Fatalf("ack: %v", err)
		}
		if rc := Run(context.Background(), []string{"sweep"}, deps); rc != 0 {
			t.Fatalf("sweep text rc=%d stderr=%q", rc, stderr.String())
		}
		if !strings.Contains(out.String(), "pruned_mail=1") {
			t.Fatalf("sweep text missing pruned_mail=1: %q", out.String())
		}
		out.Reset()
		if rc := Run(context.Background(), []string{"sweep", "--json"}, deps); rc != 0 {
			t.Fatalf("sweep json rc=%d stderr=%q", rc, stderr.String())
		}
		if !strings.Contains(out.String(), `"pruned_mail": 0`) {
			t.Fatalf("sweep json missing pruned_mail: %q", out.String())
		}
	})
}

type failingLSRunner struct{}

func (failingLSRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
	return nil, []byte("hc ls unavailable"), 1, nil
}

func TestCmdSweep_LivePeers(t *testing.T) {
	t.Parallel()

	seed := func(t *testing.T, stateDir string) {
		t.Helper()
		staleAt := time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)
		entries := []mail.Message{
			{ID: "m-dead-note", From: "dead-peer", To: "lin-target", Kind: "note", Body: "stale note from dead peer", CreatedAt: staleAt},
			{ID: "m-dead-ask", From: "dead-peer", To: "lin-target", Kind: "ask", Body: "stale ask from dead peer", CreatedAt: staleAt},
			{ID: "m-live-addr", From: "t14m", To: "lin-target", Kind: "note", Body: "stale note from live addr", CreatedAt: staleAt},
			{ID: "m-live-name", From: "live-worker", To: "lin-target", Kind: "note", Body: "stale note from live name", CreatedAt: staleAt},
			{ID: "m-live-lineage", From: "lin-live", To: "lin-target", Kind: "note", Body: "stale note from live lineage", CreatedAt: staleAt},
		}
		for _, m := range entries {
			if _, err := mail.Append(stateDir, "lin-target", m); err != nil {
				t.Fatalf("append %s: %v", m.ID, err)
			}
		}
	}

	readAcked := func(t *testing.T, stateDir string) map[string]bool {
		t.Helper()
		msgs, err := mail.Inbox(stateDir, "lin-target", false)
		if err != nil {
			t.Fatalf("inbox: %v", err)
		}
		got := make(map[string]bool, len(msgs))
		for _, m := range msgs {
			got[m.ID] = m.Acked
		}
		return got
	}

	t.Run("auto-acks stale departed peer mail and preserves live identities", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[{"address":"t14m","name":"live-worker","state":"live","labels":{"fleet.lineage":"lin-live"}}]}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		stateDir := config.StateDir(deps.Getenv)
		seed(t, stateDir)

		if rc := Run(context.Background(), []string{"sweep", "--json"}, deps); rc != 0 {
			t.Fatalf("sweep rc=%d stderr=%q", rc, stderr.String())
		}
		var rep struct {
			AutoAckedMail int `json:"auto_acked_mail"`
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal sweep report: %v\nraw: %s", err, out.String())
		}
		if rep.AutoAckedMail != 1 {
			t.Fatalf("auto_acked_mail = %d, want 1", rep.AutoAckedMail)
		}
		gotAcked := readAcked(t, stateDir)
		wantAcked := map[string]bool{
			"m-dead-note":    true,
			"m-dead-ask":     false,
			"m-live-addr":    false,
			"m-live-name":    false,
			"m-live-lineage": false,
		}
		for id, want := range wantAcked {
			if got, ok := gotAcked[id]; !ok || got != want {
				t.Fatalf("message %s acked=%v (present=%v), want %v", id, got, ok, want)
			}
		}
	})

	t.Run("skips auto-ack when hc list fails", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		deps, out, stderr := testDeps(newMockHC(), map[string]string{
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		deps.Client = hc.New(failingLSRunner{})
		stateDir := config.StateDir(deps.Getenv)
		seed(t, stateDir)

		if rc := Run(context.Background(), []string{"sweep", "--json"}, deps); rc != 0 {
			t.Fatalf("sweep rc=%d stderr=%q", rc, stderr.String())
		}
		var rep struct {
			AutoAckedMail int `json:"auto_acked_mail"`
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal sweep report: %v\nraw: %s", err, out.String())
		}
		if rep.AutoAckedMail != 0 {
			t.Fatalf("auto_acked_mail = %d, want 0 when hc ls fails", rep.AutoAckedMail)
		}
		gotAcked := readAcked(t, stateDir)
		if gotAcked["m-dead-note"] {
			t.Fatalf("m-dead-note was auto-acked despite hc ls failure")
		}
	})

	t.Run("skips auto-ack on dry run", func(t *testing.T) {
		t.Parallel()
		stateHome := t.TempDir()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[]}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": stateHome,
		}, map[string]bool{"hc": true})
		stateDir := config.StateDir(deps.Getenv)
		seed(t, stateDir)

		if rc := Run(context.Background(), []string{"sweep", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("sweep dry-run rc=%d stderr=%q", rc, stderr.String())
		}
		var rep struct {
			AutoAckedMail int `json:"auto_acked_mail"`
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal sweep report: %v\nraw: %s", err, out.String())
		}
		if rep.AutoAckedMail != 0 {
			t.Fatalf("dry-run auto_acked_mail = %d, want 0", rep.AutoAckedMail)
		}
		gotAcked := readAcked(t, stateDir)
		if gotAcked["m-dead-note"] {
			t.Fatalf("m-dead-note was auto-acked during --dry-run")
		}
	})
}

func TestADR0017_MailInboxTextMarksShownAndCapsBodies(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	env := map[string]string{
		"XDG_STATE_HOME":  stateHome,
		"XDG_RUNTIME_DIR": t.TempDir(),
	}
	deps, out, stderr := testDeps(newMockHC(), env, map[string]bool{"hc": true})
	stateDir := config.StateDir(deps.Getenv)

	ordFull := strings.Repeat("a", 10000)
	ordRef, err := mail.StoreBody(stateDir, ordFull)
	if err != nil {
		t.Fatalf("StoreBody ordinary: %v", err)
	}
	askFull := strings.Repeat("b", 18000)
	askRef, err := mail.StoreBody(stateDir, askFull)
	if err != nil {
		t.Fatalf("StoreBody ask: %v", err)
	}

	if _, err := mail.Append(stateDir, "lin-show", mail.Message{
		From:    "worker-1",
		To:      "lin-show",
		Kind:    "note",
		Body:    "ordinary preview",
		BodyRef: ordRef,
	}); err != nil {
		t.Fatalf("append ordinary: %v", err)
	}
	if _, err := mail.Append(stateDir, "lin-show", mail.Message{
		From:    "worker-2",
		To:      "lin-show",
		Kind:    "ask",
		Body:    "ask preview",
		BodyRef: askRef,
	}); err != nil {
		t.Fatalf("append ask: %v", err)
	}
	if _, err := mail.Append(stateDir, "lin-other", mail.Message{
		From: "worker-3",
		To:   "lin-other",
		Kind: "note",
		Body: "unshown message",
	}); err != nil {
		t.Fatalf("append other: %v", err)
	}

	if rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-show", "--text"}, deps); rc != 0 {
		t.Fatalf("mail inbox --text rc=%d stderr=%q", rc, stderr.String())
	}
	got := out.String()
	for _, want := range []string{
		"showing 8000 of 10000 bytes",
		"showing 16000 of 18000 bytes",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("mail inbox --text missing cap notice %q", want)
		}
	}

	unreadShown, err := mail.Inbox(stateDir, "lin-show", true)
	if err != nil {
		t.Fatalf("mail.Inbox lin-show unread: %v", err)
	}
	if len(unreadShown) != 0 {
		t.Fatalf("expected shown messages marked read, got %d unread", len(unreadShown))
	}

	unreadOther, err := mail.Inbox(stateDir, "lin-other", true)
	if err != nil {
		t.Fatalf("mail.Inbox lin-other unread: %v", err)
	}
	if len(unreadOther) != 1 {
		t.Fatalf("expected unshown unread message untouched, got %d unread", len(unreadOther))
	}
}

func TestADR0017_CycleBriefRedactsBridgeNoteSecrets(t *testing.T) {
	// Not parallel: uses t.Setenv for deterministic credential-shaped env value.
	const envName = "FLEET_TEST_API_TOKEN"
	const secretVal = "sk-fake-secret-value-9876543210"
	t.Setenv(envName, secretVal)

	stateHome := t.TempDir()
	env := map[string]string{
		"XDG_STATE_HOME": stateHome,
	}
	deps, _, _ := testDeps(newMockHC(), env, map[string]bool{"hc": true})
	stateDir := config.StateDir(deps.Getenv)

	rawBody := "resume with key " + secretVal + " or $" + envName
	if _, err := bridge.Write(stateDir, "lin-redact", "slug", "abc1234", rawBody); err != nil {
		t.Fatalf("bridge.Write: %v", err)
	}

	brief1 := buildCycleBrief(context.Background(), "lin-redact", "", "", nil, 0, deps)
	brief2 := buildCycleBrief(context.Background(), "lin-redact", "", "", nil, 0, deps)
	if brief1 != brief2 {
		t.Fatalf("cycle brief redaction is non-deterministic")
	}
	if strings.Contains(brief1, secretVal) {
		t.Fatalf("cycle brief leaked secret value in %q", brief1)
	}
	for _, want := range []string{
		"[REDACTED:" + envName + "]",
		"[REDACTED-ENV-REF:" + envName + "]",
	} {
		if !strings.Contains(brief1, want) {
			t.Fatalf("cycle brief missing %q in %q", want, brief1)
		}
	}

	// Stored bridge note itself stays untouched.
	stored, _, err := bridge.Read(stateDir, "lin-redact")
	if err != nil {
		t.Fatalf("bridge.Read: %v", err)
	}
	if !strings.Contains(stored, secretVal) {
		t.Fatalf("stored bridge note should remain untouched")
	}
}

func TestADR0017_SetupHooksWarnsOnceOnChangedManagedHook(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	deps, out, stderr := testDeps(newMockHC(), map[string]string{"HOME": home}, map[string]bool{})

	// Fresh install stays silent (no replacement warning).
	if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
		t.Fatalf("fresh install rc=%d stderr=%s", rc, stderr.String())
	}
	if strings.Contains(stderr.String(), "replacing managed hook entry") {
		t.Fatalf("fresh install warned unexpectedly: %s", stderr.String())
	}

	// Unchanged reinstall stays silent.
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
		t.Fatalf("unchanged reinstall rc=%d stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(out.String(), "already installed") {
		t.Fatalf("expected already installed, got %q", out.String())
	}
	if strings.Contains(stderr.String(), "replacing managed hook entry") {
		t.Fatalf("unchanged reinstall warned unexpectedly: %s", stderr.String())
	}

	// Mutate Claude hook matcher -> warns once on stderr and repairs in place.
	claudePath := filepath.Join(home, ".claude", "settings.json")
	raw, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatalf("read claude settings: %v", err)
	}
	mutated := strings.Replace(string(raw), "Write|Edit|MultiEdit|NotebookEdit|Bash", "Write|Edit", 1)
	if mutated == string(raw) {
		t.Fatal("failed to mutate matcher fixture")
	}
	if err := os.WriteFile(claudePath, []byte(mutated), 0o600); err != nil {
		t.Fatalf("write mutated matcher settings: %v", err)
	}
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
		t.Fatalf("matcher reinstall rc=%d stderr=%s", rc, stderr.String())
	}
	if got := strings.Count(stderr.String(), "replacing managed hook entry"); got != 1 {
		t.Fatalf("expected 1 matcher warning, got %d in %q", got, stderr.String())
	}
	if !strings.Contains(stderr.String(), "matcher changed") {
		t.Fatalf("expected matcher changed in stderr %q", stderr.String())
	}

	// Mutate Claude hook timeout -> warns once on stderr and removes stale timeout.
	raw, err = os.ReadFile(claudePath)
	if err != nil {
		t.Fatalf("read claude settings: %v", err)
	}
	mutated = strings.Replace(string(raw), `"command": "fleet hook pre-tool --harness claude"`, `"command": "fleet hook pre-tool --harness claude", "timeout": 1234`, 1)
	if mutated == string(raw) {
		t.Fatal("failed to mutate timeout fixture")
	}
	if err := os.WriteFile(claudePath, []byte(mutated), 0o600); err != nil {
		t.Fatalf("write mutated timeout settings: %v", err)
	}
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
		t.Fatalf("timeout reinstall rc=%d stderr=%s", rc, stderr.String())
	}
	if got := strings.Count(stderr.String(), "replacing managed hook entry"); got != 1 {
		t.Fatalf("expected 1 timeout warning, got %d in %q", got, stderr.String())
	}
	if !strings.Contains(stderr.String(), "timeout changed") {
		t.Fatalf("expected timeout changed in stderr %q", stderr.String())
	}

	// Following reinstall is silent again.
	out.Reset()
	stderr.Reset()
	if rc := Run(context.Background(), []string{"setup", "--hooks-only"}, deps); rc != 0 {
		t.Fatalf("post-repair reinstall rc=%d stderr=%s", rc, stderr.String())
	}
	if strings.Contains(stderr.String(), "replacing managed hook entry") {
		t.Fatalf("post-repair reinstall warned unexpectedly: %s", stderr.String())
	}
}
