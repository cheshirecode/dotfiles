package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func parseDispatchedCommands(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	reSwitch := regexp.MustCompile(`(?s)switch\s+name\s*\{\s*case\s+(.*?):\s*default:`)
	m := reSwitch.FindSubmatch(src)
	if m == nil {
		t.Fatal("could not locate command switch in main.go")
	}
	reCmd := regexp.MustCompile(`"([^"]+)"`)
	matches := reCmd.FindAllSubmatch(m[1], -1)
	if len(matches) == 0 {
		t.Fatal("parsed zero dispatched commands from main.go")
	}
	cmds := make([]string, 0, len(matches))
	for _, match := range matches {
		cmds = append(cmds, string(match[1]))
	}
	return cmds
}

func TestDispatchTableParity(t *testing.T) {
	cmds := parseDispatchedCommands(t)
	dispatched := make(map[string]bool, len(cmds))
	binDir := filepath.Join("..", "..", "bin")

	for _, cmd := range cmds {
		if dispatched[cmd] {
			t.Errorf("duplicate command %q in main.go switch", cmd)
		}
		dispatched[cmd] = true
		helper := filepath.Join(binDir, cmd+".sh")
		info, err := os.Stat(helper)
		if err != nil {
			t.Errorf("dispatched command %q missing helper %s: %v", cmd, helper, err)
			continue
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("dispatched helper %s is not executable (mode %o)", helper, info.Mode())
		}
	}

	// Internal libraries and non-dispatched top-level scripts under bin/.
	nonDispatched := map[string]bool{
		"_lib":                true,
		"_query":              true,
		"children":            true,
		"codex-surface-check": true,
		"e2e":                 true,
		"e2e-docker":          true,
		"post-rewrite-prompt": true,
		"pr":                  true,
		"pre-commit-scan":     true,
		"python-runtime":      true,
		"safe-commit-push":    true,
		"task-guard":          true,
	}

	entries, err := os.ReadDir(binDir)
	if err != nil {
		t.Fatalf("read %s: %v", binDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sh") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".sh")
		if !dispatched[name] && !nonDispatched[name] {
			t.Errorf("bin/%s is neither dispatched in main.go nor in nonDispatched allowlist", entry.Name())
		}
	}
}

func TestHelpAndUnknownCommand(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"--help"}, {"-h"}} {
		if got := run(args); got != 0 {
			t.Errorf("run(%v) = %d, want 0", args, got)
		}
	}

	if got := run([]string{"definitely-not-a-command"}); got != 2 {
		t.Errorf("run(unknown) = %d, want 2", got)
	}
}

func TestMissingHelperExit1(t *testing.T) {
	emptyBin := t.TempDir()
	t.Setenv("WORKLOG_BIN", emptyBin)
	if got := run([]string{"status"}); got != 1 {
		t.Errorf("run(status) with empty WORKLOG_BIN = %d, want 1", got)
	}
}

func writeStubHelper(t *testing.T, dir, label string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	script := filepath.Join(dir, "status.sh")
	body := "#!/usr/bin/env bash\nprintf '%s:%s\\n' '" + label + "' \"$*\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write stub %s: %v", script, err)
	}
}

func buildTestBinary(t *testing.T, outPath, defaultBinVal string) {
	t.Helper()
	args := []string{"build", "-o", outPath}
	if defaultBinVal != "" {
		args = append(args, "-ldflags", "-X main.defaultBin="+defaultBinVal)
	}
	args = append(args, ".")
	cmd := exec.Command("go", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %v failed: %v\n%s", args, err, out)
	}
}

func runBinary(t *testing.T, binPath, worklogBinEnv string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "WORKLOG_BIN=") {
			continue
		}
		env = append(env, kv)
	}
	if worklogBinEnv != "" {
		env = append(env, "WORKLOG_BIN="+worklogBinEnv)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", binPath, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBinResolution(t *testing.T) {
	root := t.TempDir()

	envBin := filepath.Join(root, "env-bin")
	defaultBinDir := filepath.Join(root, "default-bin")
	exeDir := filepath.Join(root, "exe-dir")
	exeBin := filepath.Join(exeDir, "bin")

	writeStubHelper(t, envBin, "env")
	writeStubHelper(t, defaultBinDir, "default")
	writeStubHelper(t, exeBin, "exe")

	// 1. Binary with defaultBin set: WORKLOG_BIN overrides defaultBin; unset uses defaultBin.
	binWithDefault := filepath.Join(exeDir, "worklog-default")
	buildTestBinary(t, binWithDefault, defaultBinDir)

	if got := runBinary(t, binWithDefault, envBin, "status", "--flag"); got != "env:--flag" {
		t.Errorf("WORKLOG_BIN override = %q, want %q", got, "env:--flag")
	}
	if got := runBinary(t, binWithDefault, "", "status", "--flag"); got != "default:--flag" {
		t.Errorf("defaultBin fallback = %q, want %q", got, "default:--flag")
	}

	// 2. Binary without defaultBin: falls back to <exe-dir>/bin when WORKLOG_BIN is unset.
	binNoDefault := filepath.Join(exeDir, "worklog-nodefault")
	buildTestBinary(t, binNoDefault, "")

	if got := runBinary(t, binNoDefault, "", "status", "arg1"); got != "exe:arg1" {
		t.Errorf("os.Executable() fallback = %q, want %q", got, "exe:arg1")
	}
}
