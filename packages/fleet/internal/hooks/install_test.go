package hooks

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckOpencode_ValidatesV2PluginShape(t *testing.T) {
	t.Parallel()

	t.Run("old named-export V1 plugin is reported broken", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		pluginPath := configPath(home, opencodeRelPath)
		if err := os.MkdirAll(filepath.Dir(pluginPath), 0o700); err != nil {
			t.Fatal(err)
		}
		v1 := `import { execFileSync } from "node:child_process";
export const FleetOrchestratorGuard = async () => ({
	"tool.execute.before": async () => {
		execFileSync("fleet", ["hook", "pre-tool", "--harness", "opencode"]);
	},
});
`
		if err := os.WriteFile(pluginPath, []byte(v1), 0o600); err != nil {
			t.Fatal(err)
		}
		res := checkOpencode(Options{Home: home})
		if res.State != StateBroken {
			t.Fatalf("v1 named-export plugin state = %q (%s), want broken", res.State, res.Detail)
		}
	})

	t.Run("installed opencodePlugin emits V2 default export with id, setup, and deny effect", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		if err := Install(Options{Home: home, Stdout: io.Discard, Stderr: io.Discard}); err != nil {
			t.Fatalf("Install() error: %v", err)
		}
		pluginPath := configPath(home, opencodeRelPath)
		raw, err := os.ReadFile(pluginPath)
		if err != nil {
			t.Fatal(err)
		}
		content := string(raw)
		for _, want := range []string{
			"export default {",
			`id: "fleet-orchestrator-guard"`,
			"async setup(ctx)",
			`ctx.permission.hook("evaluate"`,
			`event.effect = "deny"`,
			`lane !== "fleet-orchestrator" && (lane || !process.env.HC_TERMINAL_ID)`,
			"fleet hook pre-tool --harness opencode",
			"Array.isArray(resources)",
			"command:",
			"file_path:",
		} {
			if !strings.Contains(content, want) {
				t.Fatalf("installed opencode plugin missing %q:\n%s", want, content)
			}
		}
		res := checkOpencode(Options{Home: home})
		if res.State != StateOK {
			t.Fatalf("checkOpencode state = %q (%s), want ok", res.State, res.Detail)
		}
	})
}

// ---- Managed-hook change warning (ADR-0017 item 8) ----

// claudeSpec is the pending claude install the tests warn against.
func claudeSpec(t *testing.T) jsonSpec {
	t.Helper()
	for _, spec := range jsonSpecs {
		if spec.harness == "claude" {
			return spec
		}
	}
	t.Fatalf("no claude jsonSpec")
	return jsonSpec{}
}

func writeClaudeConfig(t *testing.T, home, content string) {
	t.Helper()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInstall_WarnsWhenManagedHookMatcherChanged(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	spec := claudeSpec(t)
	writeClaudeConfig(t, home, `{"hooks":{"PreToolUse":[{"matcher":"Write|Edit","hooks":[{"type":"command","command":"`+spec.command+`"}]}]}}`)

	var stdout, stderr bytes.Buffer
	if err := Install(Options{Home: home, Stdout: &stdout, Stderr: &stderr}); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	if !strings.Contains(stderr.String(), "replacing managed hook entry") || !strings.Contains(stderr.String(), "matcher changed") {
		t.Fatalf("Install() did not warn about the changed managed hook: stderr=%q", stderr.String())
	}
	if !strings.Contains(stderr.String(), `was "Write|Edit"`) {
		t.Fatalf("warning must name the old matcher: %q", stderr.String())
	}

	raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), spec.matcher) {
		t.Fatalf("managed entry not updated to pending matcher %q: %s", spec.matcher, raw)
	}

	// The hook is now unchanged: the next install stays silent about changes.
	stderr.Reset()
	stdout.Reset()
	if err := Install(Options{Home: home, Stdout: &stdout, Stderr: &stderr}); err != nil {
		t.Fatalf("second Install() error: %v", err)
	}
	if strings.Contains(stderr.String(), "replacing managed hook entry") {
		t.Fatalf("unchanged hook warned on the second install: %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "already installed") {
		t.Fatalf("second install lost the already-installed line: %q", stdout.String())
	}
}

func TestInstall_FreshAdditionStaysSilent(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	var stderr bytes.Buffer
	if err := Install(Options{Home: home, Stdout: io.Discard, Stderr: &stderr}); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	if strings.Contains(stderr.String(), "replacing managed hook entry") {
		t.Fatalf("a fresh addition warned: %q", stderr.String())
	}
}

func TestInstall_WarnsWhenManagedHookTimeoutChanged(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	spec := claudeSpec(t)
	writeClaudeConfig(t, home, `{"hooks":{"PreToolUse":[{"matcher":"`+spec.matcher+`","hooks":[{"type":"command","command":"`+spec.command+`","timeout":30000}]}]}}`)

	var stderr bytes.Buffer
	if err := Install(Options{Home: home, Stdout: io.Discard, Stderr: &stderr}); err != nil {
		t.Fatalf("Install() error: %v", err)
	}
	if !strings.Contains(stderr.String(), "timeout changed (was 30000ms, now unset)") {
		t.Fatalf("Install() did not warn about the changed timeout: %q", stderr.String())
	}

	raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "30000") {
		t.Fatalf("pending install still carries the old timeout: %s", raw)
	}
}

func TestInstall_MatchersCoverWebAndExcludeReadTools(t *testing.T) {
	t.Parallel()

	wantByHarness := map[string][]string{
		"agy":    {"search_web", "read_url_content"},
		"claude": {"WebSearch", "WebFetch"},
		"gemini": {"web_search", "web_fetch"},
	}
	forbidByHarness := map[string][]string{
		"agy":    {"read_file", "view_file", "grep", "glob", "search"},
		"claude": {"Read", "Grep", "Glob"},
		"gemini": {"read_file", "grep", "glob", "search"},
	}
	for _, spec := range jsonSpecs {
		parts := map[string]bool{}
		for _, tok := range strings.Split(spec.matcher, "|") {
			parts[tok] = true
		}
		for _, w := range wantByHarness[spec.harness] {
			if !parts[w] {
				t.Errorf("%s matcher %q missing guarded web tool %q", spec.harness, spec.matcher, w)
			}
			if kind := classifyTool(w); kind != kindWeb {
				t.Errorf("%s matcher tool %q classified as %v, want kindWeb", spec.harness, w, kind)
			}
		}
		for _, f := range forbidByHarness[spec.harness] {
			if parts[f] {
				t.Errorf("%s matcher %q must not block read-only tool %q", spec.harness, spec.matcher, f)
			}
		}
	}

	for _, w := range []string{"webfetch", "websearch"} {
		if !strings.Contains(opencodePlugin, `"`+w+`"`) {
			t.Errorf("opencode GUARDED_TOOLS missing %q", w)
		}
	}
	for _, f := range []string{"read", "grep", "glob"} {
		if strings.Contains(opencodePlugin, `"`+f+`"`) {
			t.Errorf("opencode GUARDED_TOOLS must not block read-only tool %q", f)
		}
	}
}
