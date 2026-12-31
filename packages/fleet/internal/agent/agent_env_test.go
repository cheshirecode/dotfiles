// ADR-0029 §2: deterministic spawn environment. withFleetEnv prepends
// existing tool directories to PATH and strips never-routed MCP servers from
// opencode worker lanes. All state is isolated under t.TempDir().
package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envMap(envv []string) map[string]string {
	m := map[string]string{}
	for _, e := range envv {
		if i := strings.Index(e, "="); i > 0 {
			m[e[:i]] = e[i+1:]
		}
	}
	return m
}

func makeHome(t *testing.T, entries ...string) string {
	t.Helper()
	home := t.TempDir()
	for _, rel := range entries {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	return home
}

func TestWithFleetEnv_PrependsExistingToolDirs(t *testing.T) {
	t.Parallel()
	home := makeHome(t, ".local/bin", ".local/go/bin", ".nvm/versions/node/v22.22.0/bin")
	if err := os.WriteFile(filepath.Join(home, ".nvm/versions/node/v22.22.0/bin/node"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	environ := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "OTHER=1"}

	got := withFleetEnv(environ, Resolved{Harness: "claude", Lane: "coder"})
	m := envMap(got)
	want := home + "/.local/bin:" + home + "/.local/go/bin:" + home + "/.nvm/versions/node/v22.22.0/bin:/usr/bin:/bin"
	if m["PATH"] != want {
		t.Fatalf("PATH = %q, want %q", m["PATH"], want)
	}
	if m["OTHER"] != "1" {
		t.Fatalf("unrelated entries must be preserved, got OTHER=%q", m["OTHER"])
	}
	if _, ok := m["OPENCODE_CONFIG_CONTENT"]; ok {
		t.Fatalf("OPENCODE_CONFIG_CONTENT must not be set for non-opencode harnesses")
	}
}

func TestWithFleetEnv_SkipsDirsAlreadyOnPath(t *testing.T) {
	t.Parallel()
	home := makeHome(t, ".local/bin", ".local/go/bin")
	environ := []string{"HOME=" + home, "PATH=" + home + "/.local/go/bin:/usr/bin"}

	got := withFleetEnv(environ, Resolved{Harness: "claude"})
	m := envMap(got)
	want := home + "/.local/bin:" + home + "/.local/go/bin:/usr/bin"
	if m["PATH"] != want {
		t.Fatalf("PATH = %q, want %q (existing entries are never duplicated)", m["PATH"], want)
	}
}

func TestWithFleetEnv_NoToolDirsLeavesPathUnchanged(t *testing.T) {
	t.Parallel()
	home := makeHome(t) // empty home: nothing exists
	environ := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	got := withFleetEnv(environ, Resolved{Harness: "claude"})
	m := envMap(got)
	if m["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("PATH = %q, want unchanged /usr/bin:/bin", m["PATH"])
	}
}

func TestWithFleetEnv_MinimalPathPrependsGoAndLocalBin(t *testing.T) {
	t.Parallel()
	home := makeHome(t, ".local/bin", ".local/go/bin")
	environ := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}

	got := withFleetEnv(environ, Resolved{Harness: "claude", Lane: "coder"})
	m := envMap(got)
	wantLocalBin := filepath.Join(home, ".local", "bin")
	wantGoBin := filepath.Join(home, ".local", "go", "bin")
	parts := filepath.SplitList(m["PATH"])
	if len(parts) != 4 || parts[0] != wantLocalBin || parts[1] != wantGoBin || parts[2] != "/usr/bin" || parts[3] != "/bin" {
		t.Fatalf("PATH = %q (parts=%v), want [%s %s /usr/bin /bin]", m["PATH"], parts, wantLocalBin, wantGoBin)
	}
}

func TestNvmNodeBinDir(t *testing.T) {
	t.Run("alias default resolves when installed", func(t *testing.T) {
		t.Parallel()
		home := makeHome(t, ".nvm/versions/node/v20.11.0/bin", ".nvm/versions/node/v24.13.0/bin")
		for _, v := range []string{"v20.11.0", "v24.13.0"} {
			if err := os.WriteFile(filepath.Join(home, ".nvm/versions/node", v, "bin/node"), []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(home, ".nvm/alias"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".nvm/alias/default"), []byte("v20.11.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := nvmNodeBinDir(home)
		if got != filepath.Join(home, ".nvm/versions/node/v20.11.0/bin") {
			t.Fatalf("nvmNodeBinDir = %q, want the alias version", got)
		}
	})

	t.Run("unresolvable alias falls back to newest install", func(t *testing.T) {
		t.Parallel()
		home := makeHome(t, ".nvm/versions/node/v18.20.8/bin", ".nvm/versions/node/v24.13.0/bin")
		for _, v := range []string{"v18.20.8", "v24.13.0"} {
			if err := os.WriteFile(filepath.Join(home, ".nvm/versions/node", v, "bin/node"), []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(home, ".nvm/alias"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Matches the real host: alias lts/* does not name a version dir.
		if err := os.WriteFile(filepath.Join(home, ".nvm/alias/default"), []byte("lts/*"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Same mtime for both binaries: the version tiebreak decides.
		ts := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
		for _, v := range []string{"v18.20.8", "v24.13.0"} {
			p := filepath.Join(home, ".nvm/versions/node", v, "bin/node")
			if err := os.Chtimes(p, ts, ts); err != nil {
				t.Fatal(err)
			}
		}
		got := nvmNodeBinDir(home)
		if got != filepath.Join(home, ".nvm/versions/node/v24.13.0/bin") {
			t.Fatalf("nvmNodeBinDir = %q, want the newest version (v24.13.0)", got)
		}
	})

	t.Run("newest mtime wins when versions tie numerically-free", func(t *testing.T) {
		t.Parallel()
		home := makeHome(t, ".nvm/versions/node/v18.20.8/bin", ".nvm/versions/node/v24.13.0/bin")
		for _, v := range []string{"v18.20.8", "v24.13.0"} {
			if err := os.WriteFile(filepath.Join(home, ".nvm/versions/node", v, "bin/node"), []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		newer := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(filepath.Join(home, ".nvm/versions/node/v24.13.0/bin/node"), old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(home, ".nvm/versions/node/v18.20.8/bin/node"), newer, newer); err != nil {
			t.Fatal(err)
		}
		got := nvmNodeBinDir(home)
		if got != filepath.Join(home, ".nvm/versions/node/v18.20.8/bin") {
			t.Fatalf("nvmNodeBinDir = %q, want the newest-mtime install (v18.20.8)", got)
		}
	})

	t.Run("no nvm returns empty", func(t *testing.T) {
		t.Parallel()
		if got := nvmNodeBinDir(t.TempDir()); got != "" {
			t.Fatalf("nvmNodeBinDir = %q, want empty", got)
		}
	})

	t.Run("version dir without a node binary is skipped", func(t *testing.T) {
		t.Parallel()
		home := makeHome(t, ".nvm/versions/node/v22.22.0/bin") // no node file
		if got := nvmNodeBinDir(home); got != "" {
			t.Fatalf("nvmNodeBinDir = %q, want empty (bin/node missing)", got)
		}
	})
}

func TestWithFleetEnv_OpencodeWorkerMCPStrip(t *testing.T) {
	strip := `{"mcp":{"paper":{"enabled":false},"worklog-memory":{"enabled":false},"gdrive":{"enabled":false}}}`

	t.Run("worker lane gets the strip", func(t *testing.T) {
		t.Parallel()
		environ := []string{"HOME=" + t.TempDir(), "PATH=/usr/bin"}
		for _, lane := range []string{"coder", "fleet-coder", "mechanic", "reviewer", "orchestrator"} {
			got := envMap(withFleetEnv(environ, Resolved{Harness: "opencode", Lane: lane}))
			if got["OPENCODE_CONFIG_CONTENT"] != strip {
				t.Fatalf("lane %q: OPENCODE_CONFIG_CONTENT = %q, want the MCP strip", lane, got["OPENCODE_CONFIG_CONTENT"])
			}
		}
	})

	t.Run("personal, butler, and unlabeled lanes keep their config", func(t *testing.T) {
		t.Parallel()
		environ := []string{"HOME=" + t.TempDir(), "PATH=/usr/bin"}
		for _, lane := range []string{"", "personal", "butler", "fleet-personal", "fleet-butler"} {
			got := envMap(withFleetEnv(environ, Resolved{Harness: "opencode", Lane: lane}))
			if _, ok := got["OPENCODE_CONFIG_CONTENT"]; ok {
				t.Fatalf("lane %q: OPENCODE_CONFIG_CONTENT set, want untouched personal session", lane)
			}
		}
	})

	t.Run("non-opencode harnesses are never stripped", func(t *testing.T) {
		t.Parallel()
		environ := []string{"HOME=" + t.TempDir(), "PATH=/usr/bin"}
		for _, h := range []string{"agy", "claude", "codex", "gemini", ""} {
			got := envMap(withFleetEnv(environ, Resolved{Harness: h, Lane: "coder"}))
			if _, ok := got["OPENCODE_CONFIG_CONTENT"]; ok {
				t.Fatalf("harness %q: OPENCODE_CONFIG_CONTENT set, want none", h)
			}
		}
	})

	t.Run("caller-provided OPENCODE_CONFIG_CONTENT is preserved", func(t *testing.T) {
		t.Parallel()
		mine := `{"mcp":{"paper":{"enabled":true}}}`
		environ := []string{"HOME=" + t.TempDir(), "PATH=/usr/bin", "OPENCODE_CONFIG_CONTENT=" + mine}
		got := envMap(withFleetEnv(environ, Resolved{Harness: "opencode", Lane: "coder"}))
		if got["OPENCODE_CONFIG_CONTENT"] != mine {
			t.Fatalf("OPENCODE_CONFIG_CONTENT = %q, want the caller's value preserved verbatim", got["OPENCODE_CONFIG_CONTENT"])
		}
	})

	t.Run("no PATH in environ adds none", func(t *testing.T) {
		t.Parallel()
		home := makeHome(t, ".local/bin")
		got := envMap(withFleetEnv([]string{"HOME=" + home}, Resolved{Harness: "claude"}))
		if _, ok := got["PATH"]; ok {
			t.Fatalf("PATH synthesized without an inherited PATH, want none")
		}
	})
}

func TestFleetLabelsStillExported(t *testing.T) {
	t.Parallel()
	got := envMap(withFleetEnv([]string{"FLEET_LANE=stale", "FLEET_HARNESS=stale", "PATH=/bin"}, Resolved{Harness: "agy", Lane: "coder"}))
	if got["FLEET_LANE"] != "coder" || got["FLEET_HARNESS"] != "agy" {
		t.Fatalf("FLEET_LANE=%q FLEET_HARNESS=%q, want coder/agy overwriting stale values", got["FLEET_LANE"], got["FLEET_HARNESS"])
	}
}

func TestCompareVersions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want int
	}{
		{"v24.13.0", "v22.22.0", 1},
		{"v18.20.8", "v22.22.0", -1},
		{"v22.22.0", "v22.22.0", 0},
		{"24.13", "24.13.0", 0}, // semver rule: a missing segment reads as 0
		{"v9.0.0", "v10.0.0", -1},
	}
	for _, tc := range tests {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestIsWorkerLane(t *testing.T) {
	t.Parallel()
	workers := []string{"coder", "fleet-coder", "MECHANIC", "reviewer", "orchestrator", "t10r"}
	for _, lane := range workers {
		if !isWorkerLane(lane) {
			t.Fatalf("isWorkerLane(%q) = false, want true", lane)
		}
	}
	personal := []string{"", "personal", "butler", "fleet-personal", "fleet-butler", "  "}
	for _, lane := range personal {
		if isWorkerLane(lane) {
			t.Fatalf("isWorkerLane(%q) = true, want false", lane)
		}
	}
}

// TestEnvValueRoundTrip guards the helper against an environ entry without a
// separator (defensive; os.Environ never emits one, but a crafted slice can).
func TestEnvValueRoundTrip(t *testing.T) {
	t.Parallel()
	if v, ok := envValue([]string{"A=1", "B"}, "B"); ok || v != "" {
		t.Fatalf("envValue(B) = (%q, %t), want empty,false", v, ok)
	}
	if v, ok := envValue([]string{"A=1"}, "A"); !ok || v != "1" {
		t.Fatalf("envValue(A) = (%q, %t), want 1,true", v, ok)
	}
	if _, ok := envValue([]string{"A=1"}, "C"); ok {
		t.Fatalf("envValue(C) found a value, want absent")
	}
}
