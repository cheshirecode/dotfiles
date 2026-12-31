package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

type launchTemplateCore struct {
	*mockHC
	dir      string
	template string
}

func (c *launchTemplateCore) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if args[0] == "run" {
		raw, err := os.ReadFile(filepath.Join(c.dir, args[len(args)-2]+".md"))
		if err != nil {
			return nil, nil, 0, err
		}
		c.template = string(raw)
		return []byte(`{"address":"t9","state":"live","first_message":{"sent":true}}`), nil, 0, nil
	}
	return c.mockHC.Run(ctx, dir, args...)
}

func TestManagedLaunchSelectsReadinessAndHonorsCoreAcknowledgment(t *testing.T) {
	for _, harness := range []string{"opencode", "claude"} {
		t.Run(harness, func(t *testing.T) {
			base := newMockHC()
			base.getByID["t9"] = `{"address":"t9","state":"live","labels":{"fleet":"1"}}`
			dir := t.TempDir()
			path := filepath.Join(dir, "fleet-coder.md")
			source := "---\ncommand: fleet agent-exec\nsubmit: enter\n---\nLane instructions.\n"
			if err := os.WriteFile(path, []byte(source), 0600); err != nil {
				t.Fatal(err)
			}
			core := &launchTemplateCore{mockHC: base, dir: dir}
			deps, out, stderr := testDeps(base, map[string]string{
				"HERDR_TEMPLATE_DIR": dir, "HERDR_FLEET_CONFIG": filepath.Join(dir, "config"),
				"XDG_STATE_HOME": dir, "HERDR_FLEET_SETTLE": "1",
			}, map[string]bool{"hc": true, harness: true})
			deps.Client = hc.New(core)
			rc := Run(context.Background(), []string{
				"new", "--name", "fl1-fixture", "--role", "coder", "--harness", harness, "--json", "--", "probe",
			}, deps)
			if rc != 0 {
				t.Fatalf("new exit %d: %s", rc, stderr)
			}
			want := source
			if harness == "opencode" {
				want = strings.Replace(source, "\n---\n", "\nready: quiet\n---\n", 1)
			}
			if core.template != want {
				t.Errorf("Core read template %q, want %q", core.template, want)
			}
			if base.countCmd("send") != 0 || !strings.Contains(out.String(), `"task_sent":"auto"`) {
				t.Errorf("Core acknowledged first task but Fleet attempted fallback: %s, calls %+v", out, base.calls)
			}
			files, err := filepath.Glob(filepath.Join(dir, "*.md"))
			if err != nil || len(files) != 1 || files[0] != path {
				t.Errorf("launch left extra template files: %v (%v)", files, err)
			}
		})
	}
}
