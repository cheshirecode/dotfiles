package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

type stubRunner struct {
	stdout string
}

func (s stubRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
	return []byte(s.stdout), nil, 0, nil
}

func TestResolve_Precedence(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	emptyCfg := filepath.Join(dir, "empty.cfg")
	if err := os.WriteFile(emptyCfg, nil, 0o600); err != nil {
		t.Fatalf("write empty cfg: %v", err)
	}
	fullCfg := filepath.Join(dir, "full.cfg")
	cfgText := "DEFAULT_HARNESS=opencode\r\n" +
		"DEFAULT_MODEL=cfg-default\r\n" +
		"LANE_REVIEWER_HARNESS=gemini\r\n" +
		"LANE_REVIEWER_MODEL=cfg-reviewer\r\n"
	if err := os.WriteFile(fullCfg, []byte(cfgText), 0o600); err != nil {
		t.Fatalf("write full cfg: %v", err)
	}
	orderCfg := filepath.Join(dir, "order.cfg")
	if err := os.WriteFile(orderCfg, []byte("HARNESS_ORDER=gemini claude\n"), 0o600); err != nil {
		t.Fatalf("write order cfg: %v", err)
	}

	avail := map[string]bool{"codex": true, "claude": true, "gemini": true, "hc": true}
	lookPath := func(name string) (string, error) {
		if avail[name] {
			return "/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	labelClient := hc.New(stubRunner{
		stdout: `{"address":"t8","labels":{"fleet.harness":"agy","fleet.model":"lbl-m","fleet.lane":"fleet-reviewer"}}`,
	})

	tests := []struct {
		name    string
		opts    Options
		envMap  map[string]string
		client  *hc.Client
		wantCmd []string
	}{
		{
			name:    "auto-detect uses default order",
			envMap:  map[string]string{"HERDR_FLEET_CONFIG": emptyCfg},
			wantCmd: []string{"claude"},
		},
		{
			name:    "auto-detect respects config HARNESS_ORDER",
			envMap:  map[string]string{"HERDR_FLEET_CONFIG": orderCfg},
			wantCmd: []string{"gemini"},
		},
		{
			name: "env overrides auto-detect and adds codex --no-daemon",
			envMap: map[string]string{
				"HERDR_FLEET_CONFIG": emptyCfg,
				"HERDR_HARNESS":      "codex",
				"HERDR_MODEL":        "env-m",
			},
			wantCmd: []string{"codex", "--no-daemon", "-m", "env-m"},
		},
		{
			name: "config default overrides env",
			envMap: map[string]string{
				"HERDR_FLEET_CONFIG": fullCfg,
				"HERDR_HARNESS":      "codex",
				"HERDR_MODEL":        "env-m",
			},
			wantCmd: []string{"opencode"},
		},
		{
			name: "config lane overrides config default",
			opts: Options{Lane: "fleet-reviewer"},
			envMap: map[string]string{
				"HERDR_FLEET_CONFIG": fullCfg,
				"HERDR_HARNESS":      "codex",
				"HERDR_MODEL":        "env-m",
			},
			wantCmd: []string{"gemini", "-m", "cfg-reviewer"},
		},
		{
			name: "terminal labels override config lane",
			envMap: map[string]string{
				"HERDR_FLEET_CONFIG": fullCfg,
				"HC_TERMINAL_ID":     "t8",
			},
			client:  labelClient,
			wantCmd: []string{"agy", "--model", "lbl-m"},
		},
		{
			name: "CLI flags override terminal labels",
			opts: Options{Harness: "claude", Model: "cli-m"},
			envMap: map[string]string{
				"HERDR_FLEET_CONFIG": fullCfg,
				"HC_TERMINAL_ID":     "t8",
			},
			client:  labelClient,
			wantCmd: []string{"claude", "--model", "cli-m"},
		},
		{
			name:    "oc alias normalizes to opencode without -m",
			opts:    Options{Harness: "oc", Model: "m-oc"},
			envMap:  map[string]string{"HERDR_FLEET_CONFIG": emptyCfg},
			wantCmd: []string{"opencode"},
		},
		{
			name:    "custom harness passes --model and extra args",
			opts:    Options{Harness: "myagent", Model: "custom-m", ExtraArgs: []string{"--extra"}},
			envMap:  map[string]string{"HERDR_FLEET_CONFIG": emptyCfg},
			wantCmd: []string{"myagent", "--model", "custom-m", "--extra"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := Env{
				Getenv:   func(k string) string { return tc.envMap[k] },
				LookPath: lookPath,
				Client:   tc.client,
			}
			got, err := Resolve(context.Background(), tc.opts, env)
			if err != nil {
				t.Fatalf("Resolve() error: %v", err)
			}
			if !reflect.DeepEqual(got.Cmd, tc.wantCmd) {
				t.Fatalf("got cmd %v, want %v", got.Cmd, tc.wantCmd)
			}
		})
	}
}

func TestWrapDirenv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envrc := filepath.Join(dir, ".envrc")
	if err := os.WriteFile(envrc, []byte("export FOO=bar\n"), 0o600); err != nil {
		t.Fatalf("write .envrc: %v", err)
	}

	baseEnv := func(statusOut string, stderr *bytes.Buffer) Env {
		return Env{
			Getenv:   func(string) string { return "" },
			Getwd:    func() (string, error) { return dir, nil },
			LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
			Stat:     os.Stat,
			Stderr:   stderr,
			RunCmd: func(_ context.Context, _ string, _ []string, name string, _ ...string) (string, error) {
				if name == "direnv" {
					return statusOut, nil
				}
				return "", errors.New("unexpected")
			},
		}
	}

	t.Run("allowed envrc wraps command", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		got := WrapDirenv(context.Background(), "claude", []string{"claude"}, baseEnv("Found RC allowed 0\n", &stderr))
		want := []string{"direnv", "exec", dir, "claude"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr: %s", stderr.String())
		}
	})

	t.Run("unapproved envrc warns and falls back", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		got := WrapDirenv(context.Background(), "claude", []string{"claude"}, baseEnv("Found RC allowed 1\n", &stderr))
		want := []string{"claude"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if !strings.Contains(stderr.String(), "not allowed by direnv") {
			t.Fatalf("expected warning in stderr, got %q", stderr.String())
		}
	})
}

func TestExec_ExportsFleetLaneAndHarness(t *testing.T) {
	t.Setenv("FLEET_LANE", "stale-lane")
	t.Setenv("FLEET_HARNESS", "stale-harness")

	var gotArgv0 string
	var gotArgv []string
	var gotEnvv []string
	env := Env{
		Getenv: func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			return "/bin/" + name, nil
		},
		Exec: func(argv0 string, argv []string, envv []string) error {
			gotArgv0, gotArgv, gotEnvv = argv0, argv, envv
			return nil
		},
	}
	resolved := Resolved{Harness: "claude", Lane: "fleet-orchestrator", Cmd: []string{"claude"}}
	if err := Exec(context.Background(), resolved, env); err != nil {
		t.Fatalf("Exec() error: %v", err)
	}
	if gotArgv0 != "/bin/claude" || !reflect.DeepEqual(gotArgv, []string{"claude"}) {
		t.Fatalf("got argv0 %q argv %v", gotArgv0, gotArgv)
	}
	var laneVals, harnessVals []string
	for _, entry := range gotEnvv {
		switch {
		case strings.HasPrefix(entry, "FLEET_LANE="):
			laneVals = append(laneVals, strings.TrimPrefix(entry, "FLEET_LANE="))
		case strings.HasPrefix(entry, "FLEET_HARNESS="):
			harnessVals = append(harnessVals, strings.TrimPrefix(entry, "FLEET_HARNESS="))
		}
	}
	if len(laneVals) != 1 || laneVals[0] != "fleet-orchestrator" {
		t.Fatalf("FLEET_LANE entries %v, want exactly one fleet-orchestrator", laneVals)
	}
	if len(harnessVals) != 1 || harnessVals[0] != "claude" {
		t.Fatalf("FLEET_HARNESS entries %v, want exactly one claude", harnessVals)
	}
	// ADR-0029 §2: existing PATH entries are preserved verbatim as a suffix;
	// existing tool directories ($HOME/.local/bin, ~/.local/go/bin, nvm node)
	// may be prepended when missing.
	origPath := os.Getenv("PATH")
	gotPath := ""
	for _, entry := range gotEnvv {
		if strings.HasPrefix(entry, "PATH=") {
			gotPath = strings.TrimPrefix(entry, "PATH=")
		}
	}
	if gotPath == "" {
		t.Fatalf("existing env vars must be preserved; missing PATH among %d entries", len(gotEnvv))
	}
	if gotPath != origPath && !strings.HasSuffix(gotPath, origPath) {
		t.Fatalf("existing PATH entries must be preserved verbatim; got %q, want suffix %q", gotPath, origPath)
	}
}

func TestFormatCommand_QuotesSpaces(t *testing.T) {
	t.Parallel()
	got := FormatCommand([]string{"/dir with spaces/stub-agent", "--model", "m-1"})
	want := "'/dir with spaces/stub-agent' --model m-1"
	if got != want {
		t.Fatalf("FormatCommand() = %q, want %q", got, want)
	}
}

func TestDefaultSettleSeconds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		harness string
		want    int
	}{
		{name: "opencode", harness: "opencode", want: 4},
		{name: "oc alias", harness: "oc", want: 4},
		{name: "agy", harness: "agy", want: 12},
		{name: "claude default", harness: "claude", want: 8},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DefaultSettleSeconds(tc.harness); got != tc.want {
				t.Fatalf("DefaultSettleSeconds(%q) = %d, want %d", tc.harness, got, tc.want)
			}
		})
	}
}

func TestResolve_PrependsHarnessArgs(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("HARNESS_AGY_ARGS=--mode auto\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	env := Env{
		Getenv:   func(k string) string { return map[string]string{"HERDR_FLEET_CONFIG": cfgPath}[k] },
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
	}
	got, err := Resolve(context.Background(), Options{Harness: "agy", Model: "m1", ExtraArgs: []string{"--extra"}}, env)
	if err != nil {
		t.Fatalf("Resolve() error: %v", err)
	}
	want := []string{"agy", "--model", "m1", "--mode", "auto", "--extra"}
	if !reflect.DeepEqual(got.Cmd, want) {
		t.Fatalf("got %v, want %v", got.Cmd, want)
	}
}

func TestResolve_HarnessModelPrecedence(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "config")
	cfgText := "DEFAULT_MODEL=cfg-default\n" +
		"HARNESS_AGY_MODEL=gemini-helium-medium\n" +
		"HARNESS_OPENCODE_MODEL=oc-default-model\n" +
		"LANE_ORCHESTRATOR_MODEL=gemini-pro-orchestrator-neon\n"
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	avail := map[string]bool{"agy": true, "opencode": true, "claude": true, "hc": true}
	lookPath := func(name string) (string, error) {
		if avail[name] {
			return "/bin/" + name, nil
		}
		return "", errors.New("not found")
	}

	tests := []struct {
		name      string
		opts      Options
		envMap    map[string]string
		wantModel string
		wantCmd   []string
	}{
		{
			name:      "HARNESS_AGY_MODEL beats DEFAULT_MODEL and HERDR_MODEL",
			opts:      Options{Harness: "agy", Lane: "fleet-coder"},
			envMap:    map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "HERDR_MODEL": "env-m"},
			wantModel: "gemini-helium-medium",
			wantCmd:   []string{"agy", "--model", "gemini-helium-medium"},
		},
		{
			name:      "LANE_ORCHESTRATOR_MODEL overrides HARNESS_AGY_MODEL",
			opts:      Options{Harness: "agy", Lane: "fleet-orchestrator"},
			envMap:    map[string]string{"HERDR_FLEET_CONFIG": cfgPath},
			wantModel: "gemini-pro-orchestrator-neon",
			wantCmd:   []string{"agy", "--model", "gemini-pro-orchestrator-neon"},
		},
		{
			name:      "CLI --model overrides LANE_ORCHESTRATOR_MODEL and HARNESS_AGY_MODEL",
			opts:      Options{Harness: "agy", Lane: "fleet-orchestrator", Model: "cli-override"},
			envMap:    map[string]string{"HERDR_FLEET_CONFIG": cfgPath},
			wantModel: "cli-override",
			wantCmd:   []string{"agy", "--model", "cli-override"},
		},
		{
			name:      "oc alias resolves HARNESS_OPENCODE_MODEL without -m",
			opts:      Options{Harness: "oc"},
			envMap:    map[string]string{"HERDR_FLEET_CONFIG": cfgPath},
			wantModel: "oc-default-model",
			wantCmd:   []string{"opencode"},
		},
		{
			name:      "auto-detected harness applies HARNESS_<KEY>_MODEL",
			opts:      Options{},
			envMap:    map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "HERDR_HARNESS_ORDER": "agy claude"},
			wantModel: "gemini-helium-medium",
			wantCmd:   []string{"agy", "--model", "gemini-helium-medium"},
		},
		{
			name:      "unset HARNESS_<KEY>_MODEL falls back to DEFAULT_MODEL",
			opts:      Options{Harness: "claude"},
			envMap:    map[string]string{"HERDR_FLEET_CONFIG": cfgPath},
			wantModel: "cfg-default",
			wantCmd:   []string{"claude", "--model", "cfg-default"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := Env{
				Getenv:   func(k string) string { return tc.envMap[k] },
				LookPath: lookPath,
			}
			got, err := Resolve(context.Background(), tc.opts, env)
			if err != nil {
				t.Fatalf("Resolve() error: %v", err)
			}
			if got.Model != tc.wantModel {
				t.Errorf("got model %q, want %q", got.Model, tc.wantModel)
			}
			if !reflect.DeepEqual(got.Cmd, tc.wantCmd) {
				t.Errorf("got cmd %v, want %v", got.Cmd, tc.wantCmd)
			}
		})
	}
}

func TestBuildCommand_OpencodeOmitsDashM(t *testing.T) {
	t.Parallel()
	for _, h := range []string{"opencode", "oc"} {
		got := BuildCommand(h, "some-model", nil)
		if slices.Contains(got, "-m") || slices.Contains(got, "some-model") {
			t.Errorf("BuildCommand(%q, %q, nil) = %v, must not pass -m or model flag", h, "some-model", got)
		}
		if !reflect.DeepEqual(got, []string{"opencode"}) {
			t.Errorf("BuildCommand(%q, %q, nil) = %v, want [opencode]", h, "some-model", got)
		}
	}
	if got := BuildCommand("gemini", "g-model", nil); !reflect.DeepEqual(got, []string{"gemini", "-m", "g-model"}) {
		t.Errorf("BuildCommand(gemini) = %v, want [gemini -m g-model]", got)
	}
	if got := BuildCommand("codex", "c-model", nil); !reflect.DeepEqual(got, []string{"codex", "--no-daemon", "-m", "c-model"}) {
		t.Errorf("BuildCommand(codex) = %v, want [codex --no-daemon -m c-model]", got)
	}
}

func TestExec_OpencodeAppliesModelViaSessionCreate(t *testing.T) {
	t.Parallel()

	ocReply := `{"data":{"id":"ses_abc123","model":{"id":"deepseek/deepseek-v4.1-flash#low","providerID":"openrouter"}}}`

	tests := []struct {
		name       string
		resolved   Resolved
		runCmdOut  string
		runCmdErr  error
		wantArgv   []string
		wantRunCmd []string // expected opencode api invocation; nil = must not run
		wantStderr string   // substring; "" = no stderr
		wantError  string   // non-empty = RunCmd must not be called at all
	}{
		{
			name:       "opencode with model creates session and launches with -s",
			resolved:   Resolved{Harness: "opencode", Model: "openrouter/deepseek/deepseek-v4.1-flash#low"},
			runCmdOut:  ocReply,
			wantArgv:   []string{"opencode", "-s", "ses_abc123", "--extra"},
			wantRunCmd: []string{"opencode", "api", "session.create", "--data", `{"model":{"providerID":"openrouter","id":"deepseek/deepseek-v4.1-flash#low"}}`},
		},
		{
			name:       "oc alias normalizes before session create",
			resolved:   Resolved{Harness: "oc", Model: "openrouter/deepseek/deepseek-v4.1-flash"},
			runCmdOut:  ocReply,
			wantArgv:   []string{"opencode", "-s", "ses_abc123"},
			wantRunCmd: []string{"opencode", "api", "session.create", "--data", `{"model":{"providerID":"openrouter","id":"deepseek/deepseek-v4.1-flash"}}`},
		},
		{
			name:       "session.create failure falls back to plain launch with diagnostic",
			resolved:   Resolved{Harness: "opencode", Model: "openrouter/deepseek/deepseek-v4.1-flash#low"},
			runCmdErr:  errors.New("server down"),
			wantArgv:   []string{"opencode"},
			wantRunCmd: []string{"opencode", "api", "session.create", "--data", `{"model":{"providerID":"openrouter","id":"deepseek/deepseek-v4.1-flash#low"}}`},
			wantStderr: "model=ignored-for-opencode",
		},
		{
			name:       "malformed reply falls back to plain launch with diagnostic",
			resolved:   Resolved{Harness: "opencode", Model: "openrouter/deepseek/deepseek-v4.1-flash#low"},
			runCmdOut:  "not json",
			wantArgv:   []string{"opencode"},
			wantRunCmd: []string{"opencode", "api", "session.create", "--data", `{"model":{"providerID":"openrouter","id":"deepseek/deepseek-v4.1-flash#low"}}`},
			wantStderr: "model=ignored-for-opencode",
		},
		{
			name:      "opencode without model never calls session.create",
			resolved:  Resolved{Harness: "opencode", Model: ""},
			wantArgv:  []string{"opencode"},
			wantError: "unexpected session.create call",
		},
		{
			name:      "non-opencode harness never calls session.create",
			resolved:  Resolved{Harness: "claude", Model: "m-1"},
			wantArgv:  []string{"claude", "--model", "m-1"},
			wantError: "unexpected session.create call",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotArgv []string
			var stderr bytes.Buffer
			env := Env{
				Getenv: func(string) string { return "" },
				LookPath: func(name string) (string, error) {
					return "/bin/" + name, nil
				},
				Stderr: &stderr,
				RunCmd: func(_ context.Context, _ string, _ []string, name string, args ...string) (string, error) {
					if name != "opencode" {
						return "", errors.New("unexpected command " + name)
					}
					if tc.wantError != "" {
						t.Fatalf("unexpected RunCmd call: opencode %v", args)
					}
					gotCall := append([]string{name}, args...)
					if !reflect.DeepEqual(gotCall, tc.wantRunCmd) {
						t.Errorf("RunCmd got %v, want %v", gotCall, tc.wantRunCmd)
					}
					return tc.runCmdOut, tc.runCmdErr
				},
				Exec: func(_ string, argv []string, _ []string) error {
					gotArgv = argv
					return nil
				},
			}
			resolved := tc.resolved
			resolved.Cmd = BuildCommand(tc.resolved.Harness, tc.resolved.Model, nil)
			if tc.name == "opencode with model creates session and launches with -s" {
				resolved.Cmd = append(resolved.Cmd, "--extra")
			}
			if err := Exec(context.Background(), resolved, env); err != nil {
				t.Fatalf("Exec() error: %v", err)
			}
			if !reflect.DeepEqual(gotArgv, tc.wantArgv) {
				t.Errorf("Exec argv got %v, want %v", gotArgv, tc.wantArgv)
			}
			if tc.wantStderr == "" && stderr.Len() != 0 {
				t.Errorf("unexpected stderr: %q", stderr.String())
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr %q missing substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestPrintCmdDiagnostic_OpencodeModelAppliedAtSpawn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		resolved Resolved
		want     string
	}{
		{name: "opencode with model", resolved: Resolved{Harness: "opencode", Model: "openrouter/deepseek/deepseek-v4.1-flash#low"}, want: "model=applied-via-opencode-session-create"},
		{name: "oc alias with model", resolved: Resolved{Harness: "oc", Model: "m-1"}, want: "model=applied-via-opencode-session-create"},
		{name: "opencode without model", resolved: Resolved{Harness: "opencode", Model: ""}, want: ""},
		{name: "claude with model", resolved: Resolved{Harness: "claude", Model: "m-1"}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := PrintCmdDiagnostic(tc.resolved); got != tc.want {
				t.Fatalf("PrintCmdDiagnostic(%+v) = %q, want %q", tc.resolved, got, tc.want)
			}
		})
	}
}

func TestCreateOpencodeSession_ModelSplit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		model    string
		wantData string
		wantErr  bool
	}{
		{name: "provider with slashed model id and variant", model: "openrouter/deepseek/deepseek-v4.1-flash#low", wantData: `{"model":{"providerID":"openrouter","id":"deepseek/deepseek-v4.1-flash#low"}}`},
		{name: "plain provider/model", model: "anthropic/claude-x", wantData: `{"model":{"providerID":"anthropic","id":"claude-x"}}`},
		{name: "no slash is malformed", model: "justamodel", wantErr: true},
		{name: "empty provider is malformed", model: "/model", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotData string
			env := Env{
				RunCmd: func(_ context.Context, _ string, _ []string, name string, args ...string) (string, error) {
					if name != "opencode" || len(args) < 3 || args[1] != "session.create" {
						t.Fatalf("unexpected call %s %v", name, args)
					}
					gotData = args[3]
					return `{"data":{"id":"ses_x"}}`, nil
				},
			}
			sid, err := createOpencodeSession(context.Background(), tc.model, env)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("createOpencodeSession(%q) expected error, got sid %q", tc.model, sid)
				}
				return
			}
			if err != nil {
				t.Fatalf("createOpencodeSession(%q) error: %v", tc.model, err)
			}
			if sid != "ses_x" {
				t.Errorf("sid = %q, want ses_x", sid)
			}
			if gotData != tc.wantData {
				t.Errorf("payload got %s, want %s", gotData, tc.wantData)
			}
		})
	}
}

func TestPrintCmdDiagnostic_OpencodeIgnoredModel(t *testing.T) {
	t.Parallel()
	// The "ignored" diagnostic survives only as the spawn-time fallback text
	// (printed when opencode api session.create fails); --print-cmd now
	// reports the applied mechanism (TestPrintCmdDiagnostic_OpencodeModelAppliedAtSpawn).
	if ocModelFallbackDiag != "model=ignored-for-opencode" {
		t.Fatalf("ocModelFallbackDiag = %q, want model=ignored-for-opencode", ocModelFallbackDiag)
	}
	tests := []struct {
		name     string
		resolved Resolved
		want     string
	}{
		{name: "opencode with model", resolved: Resolved{Harness: "opencode", Model: "m-1"}, want: "model=applied-via-opencode-session-create"},
		{name: "oc alias with model", resolved: Resolved{Harness: "oc", Model: "m-1"}, want: "model=applied-via-opencode-session-create"},
		{name: "opencode without model", resolved: Resolved{Harness: "opencode", Model: ""}, want: ""},
		{name: "claude with model", resolved: Resolved{Harness: "claude", Model: "m-1"}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := PrintCmdDiagnostic(tc.resolved); got != tc.want {
				t.Fatalf("PrintCmdDiagnostic(%+v) = %q, want %q", tc.resolved, got, tc.want)
			}
		})
	}
}

func TestExec_AgyTrustedWorkspaces(t *testing.T) {
	t.Parallel()

	writeSettings := func(t *testing.T, home, body string) string {
		t.Helper()
		dir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir settings dir: %v", err)
		}
		p := filepath.Join(dir, "settings.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatalf("write settings.json: %v", err)
		}
		return p
	}

	const baseSettings = `{"colorScheme":"tokyo night","model":"Gemini Helium (Medium)","permissions":{"allow":["command(hc)"]},"trustedWorkspaces":["/repo/main","/workspace/user"]}`

	tests := []struct {
		name         string
		harness      string
		cmd          []string
		cwd          string
		homeSet      bool
		settingsJSON string // empty = file absent
		wantArgv     []string
		wantStderr   string
	}{
		{
			name:         "untrusted worktree appends cwd preserving existing entries",
			harness:      "agy",
			cmd:          []string{"agy", "--model", "m1"},
			cwd:          "/workspace/user/.worktrees/dotfiles/task-1",
			homeSet:      true,
			settingsJSON: baseSettings,
			wantArgv:     []string{"agy", "--model", "m1", "--settings", `{"trustedWorkspaces":["/repo/main","/workspace/user","/workspace/user/.worktrees/dotfiles/task-1"]}`},
		},
		{
			name:         "already trusted cwd omits --settings",
			harness:      "agy",
			cmd:          []string{"agy"},
			cwd:          "/repo/main/",
			homeSet:      true,
			settingsJSON: baseSettings,
			wantArgv:     []string{"agy"},
		},
		{
			name:     "missing settings.json injects cwd only",
			harness:  "agy",
			cmd:      []string{"agy"},
			cwd:      "/tmp/wt",
			homeSet:  true,
			wantArgv: []string{"agy", "--settings", `{"trustedWorkspaces":["/tmp/wt"]}`},
		},
		{
			name:         "existing --settings flag is preserved",
			harness:      "agy",
			cmd:          []string{"agy", "--settings", `{"trustedWorkspaces":["/custom"]}`},
			cwd:          "/tmp/wt",
			homeSet:      true,
			settingsJSON: baseSettings,
			wantArgv:     []string{"agy", "--settings", `{"trustedWorkspaces":["/custom"]}`},
		},
		{
			name:         "existing --settings= flag is preserved",
			harness:      "agy",
			cmd:          []string{"agy", `--settings={"trustedWorkspaces":["/custom"]}`},
			cwd:          "/tmp/wt",
			homeSet:      true,
			settingsJSON: baseSettings,
			wantArgv:     []string{"agy", `--settings={"trustedWorkspaces":["/custom"]}`},
		},
		{
			name:         "invalid settings.json warns and leaves argv unchanged",
			harness:      "agy",
			cmd:          []string{"agy"},
			cwd:          "/tmp/wt",
			homeSet:      true,
			settingsJSON: "{not json",
			wantArgv:     []string{"agy"},
			wantStderr:   "parse",
		},
		{
			name:         "non-agy harness is unchanged",
			harness:      "claude",
			cmd:          []string{"claude"},
			cwd:          "/tmp/wt",
			homeSet:      true,
			settingsJSON: baseSettings,
			wantArgv:     []string{"claude"},
		},
		{
			name:     "empty HOME leaves argv unchanged",
			harness:  "agy",
			cmd:      []string{"agy"},
			cwd:      "/tmp/wt",
			homeSet:  false,
			wantArgv: []string{"agy"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var home string
			var settingsPath string
			if tc.homeSet {
				home = t.TempDir()
				if tc.settingsJSON != "" {
					settingsPath = writeSettings(t, home, tc.settingsJSON)
				}
			}

			var gotArgv []string
			var stderr bytes.Buffer
			env := Env{
				Getenv: func(k string) string {
					if k == "HOME" {
						return home
					}
					return ""
				},
				Getwd:    func() (string, error) { return tc.cwd, nil },
				LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
				Stderr:   &stderr,
				Exec: func(_ string, argv []string, _ []string) error {
					gotArgv = argv
					return nil
				},
			}
			resolved := Resolved{Harness: tc.harness, Cmd: tc.cmd}
			if err := Exec(context.Background(), resolved, env); err != nil {
				t.Fatalf("Exec() error: %v", err)
			}
			if !reflect.DeepEqual(gotArgv, tc.wantArgv) {
				t.Fatalf("Exec argv = %v, want %v", gotArgv, tc.wantArgv)
			}
			if tc.wantStderr == "" && stderr.Len() != 0 {
				t.Fatalf("unexpected stderr: %q", stderr.String())
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr %q missing substring %q", stderr.String(), tc.wantStderr)
			}
			if settingsPath != "" {
				after, err := os.ReadFile(settingsPath)
				if err != nil {
					t.Fatalf("re-read settings.json: %v", err)
				}
				if string(after) != tc.settingsJSON {
					t.Fatalf("settings.json was mutated: got %q, want %q", string(after), tc.settingsJSON)
				}
			}
		})
	}
}
