package hooks

import (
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
