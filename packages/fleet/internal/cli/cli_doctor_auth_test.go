package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func doctorAuthTestDeps(t *testing.T, env map[string]string, bins map[string]bool) (Deps, *strings.Builder, *strings.Builder) {
	t.Helper()
	if _, ok := env["HERDR_FLEET_CONFIG"]; !ok {
		env["HERDR_FLEET_CONFIG"] = filepath.Join(t.TempDir(), "empty.cfg")
	}
	if _, ok := env["XDG_STATE_HOME"]; !ok {
		env["XDG_STATE_HOME"] = t.TempDir()
	}
	if _, ok := env["HERDR_OPENCODE_LOG"]; !ok {
		env["HERDR_OPENCODE_LOG"] = filepath.Join(t.TempDir(), "no-opencode.log")
	}
	deps, outBuf, errBuf := testDeps(newMockHC(), env, bins)
	var out, errW strings.Builder
	_ = outBuf
	_ = errBuf
	deps.Stdout = &out
	deps.Stderr = &errW
	return deps, &out, &errW
}

func TestDoctor_GWSAuthStates(t *testing.T) {
	t.Parallel()
	const sentinel = "SENTINEL_DO_NOT_PRINT_GWS_CRED_42"

	t.Run("gws absent and credentials absent", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; gws: absent") {
			t.Fatalf("expected gws: absent, got %s", out.String())
		}
	})

	t.Run("gws present with no credentials is separated from ok", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true, "gws": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "gws: absent (no credentials)") {
			t.Fatalf("expected gws: absent (no credentials), got %s", out.String())
		}
		if strings.Contains(out.String(), "gws: ok") {
			t.Fatalf("must not report gws: ok without credentials.enc: %s", out.String())
		}
	})

	t.Run("credentials present is ok and never prints contents", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		credPath := filepath.Join(cfgDir, "credentials.enc")
		if err := os.WriteFile(credPath, []byte(sentinel), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, errOut := doctorAuthTestDeps(t, map[string]string{
			"HOME":           t.TempDir(),
			"GWS_CONFIG_DIR": cfgDir,
		}, map[string]bool{"hc": true, "claude": true, "gws": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; gws: ok") {
			t.Fatalf("expected gws: ok, got %s", out.String())
		}
		if strings.Contains(out.String(), sentinel) || strings.Contains(errOut.String(), sentinel) {
			t.Fatalf("credential contents leaked into output")
		}
	})

	t.Run("stale token_cache.json emits rm -f advisory", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		credPath := filepath.Join(cfgDir, "credentials.enc")
		cachePath := filepath.Join(cfgDir, "token_cache.json")
		if err := os.WriteFile(cachePath, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(credPath, []byte(sentinel), 0o600); err != nil {
			t.Fatal(err)
		}
		older := time.Now().Add(-10 * time.Minute)
		newer := time.Now().Add(-1 * time.Minute)
		if err := os.Chtimes(cachePath, older, older); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(credPath, newer, newer); err != nil {
			t.Fatal(err)
		}
		deps, out, errOut := doctorAuthTestDeps(t, map[string]string{
			"HOME":           t.TempDir(),
			"GWS_CONFIG_DIR": cfgDir,
		}, map[string]bool{"hc": true, "claude": true, "gws": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "rm -f "+cachePath) {
			t.Fatalf("expected rm -f advisory for %s, got %s", cachePath, out.String())
		}
		if !strings.Contains(out.String(), "gws: ok (stale token_cache.json)") {
			t.Fatalf("expected stale token summary, got %s", out.String())
		}
		if strings.Contains(out.String(), sentinel) || strings.Contains(errOut.String(), sentinel) {
			t.Fatalf("credential contents leaked into output")
		}
	})

	t.Run("credentials.enc is directory reports broken", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		if err := os.Mkdir(filepath.Join(cfgDir, "credentials.enc"), 0o755); err != nil {
			t.Fatal(err)
		}
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{
			"HOME":           t.TempDir(),
			"GWS_CONFIG_DIR": cfgDir,
		}, map[string]bool{"hc": true, "claude": true, "gws": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "gws: broken") {
			t.Fatalf("expected gws: broken, got %s", out.String())
		}
	})

	t.Run("stat error reports unknown", func(t *testing.T) {
		t.Parallel()
		notDir := filepath.Join(t.TempDir(), "file-not-dir")
		if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{
			"HOME":           t.TempDir(),
			"GWS_CONFIG_DIR": notDir,
		}, map[string]bool{"hc": true, "claude": true, "gws": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "gws: unknown") {
			t.Fatalf("expected gws: unknown, got %s", out.String())
		}
	})
}

func TestDoctor_MCPConfigStates(t *testing.T) {
	t.Parallel()

	writeMCPConfig := func(t *testing.T, home, body string) string {
		t.Helper()
		dir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "mcp_config.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("missing config is absent", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; mcp-config: absent") {
			t.Fatalf("expected mcp-config: absent, got %s", out.String())
		}
	})

	t.Run("invalid json is broken", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		writeMCPConfig(t, home, "{not valid json")
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "mcp-config: broken") || !strings.Contains(out.String(), "invalid JSON") {
			t.Fatalf("expected invalid JSON broken message, got %s", out.String())
		}
	})

	t.Run("empty mcpServers is absent", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		writeMCPConfig(t, home, `{"mcpServers":{}}`)
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; mcp-config: absent") {
			t.Fatalf("expected mcp-config: absent, got %s", out.String())
		}
	})

	t.Run("executable worklog-memory binary is ok", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		binPath := filepath.Join(t.TempDir(), "worklog-memory-bin")
		if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeMCPConfig(t, home, `{"mcpServers":{"worklog-memory":{"command":"`+binPath+`"}}}`)
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; mcp-config: ok (1)") {
			t.Fatalf("expected mcp-config: ok (1), got %s", out.String())
		}
	})

	t.Run("non-executable worklog-memory binary is broken", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		binPath := filepath.Join(t.TempDir(), "worklog-memory-noexec")
		if err := os.WriteFile(binPath, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeMCPConfig(t, home, `{"mcpServers":{"worklog-memory":{"command":"`+binPath+`"}}}`)
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "mcp-config broken: worklog-memory") || !strings.Contains(out.String(), "not executable") {
			t.Fatalf("expected broken not-executable message, got %s", out.String())
		}
	})

	t.Run("missing bare command via LookPath is broken", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		writeMCPConfig(t, home, `{"mcpServers":{"worklog-memory":{"command":"missing-mcp-bin"}}}`)
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "mcp-config broken: worklog-memory") || !strings.Contains(out.String(), "not found on PATH") {
			t.Fatalf("expected not found on PATH message, got %s", out.String())
		}
	})

	t.Run("other server ok warns when worklog-memory absent", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		writeMCPConfig(t, home, `{"mcpServers":{"other":{"command":"other-mcp"}}}`)
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true, "other-mcp": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "worklog-memory absent") {
			t.Fatalf("expected worklog-memory absent warning, got %s", out.String())
		}
		if !strings.Contains(out.String(), "; mcp-config: ok (1)") {
			t.Fatalf("expected mcp-config: ok (1), got %s", out.String())
		}
	})

	t.Run("stat error reports unknown", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".gemini"), []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "mcp-config: unknown") {
			t.Fatalf("expected mcp-config: unknown, got %s", out.String())
		}
	})
}

func TestDoctor_AgyAuthStates(t *testing.T) {
	t.Parallel()
	const sentinel = "SENTINEL_DO_NOT_PRINT_AGY_TOKEN_77"

	writeToken := func(t *testing.T, home string, content []byte) string {
		t.Helper()
		dir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "antigravity-oauth-token-unified")
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("missing token file is absent", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; agy-auth: absent") {
			t.Fatalf("expected agy-auth: absent, got %s", out.String())
		}
	})

	t.Run("empty 0-byte token file is broken", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		writeToken(t, home, nil)
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "agy-auth: broken") || !strings.Contains(out.String(), "0 bytes") {
			t.Fatalf("expected empty 0 bytes broken message, got %s", out.String())
		}
	})

	t.Run("non-empty token file is ok and never prints contents", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		writeToken(t, home, []byte(sentinel))
		deps, out, errOut := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; agy-auth: ok") {
			t.Fatalf("expected agy-auth: ok, got %s", out.String())
		}
		if strings.Contains(out.String(), sentinel) || strings.Contains(errOut.String(), sentinel) {
			t.Fatalf("agy token contents leaked into output")
		}
	})

	t.Run("token path stat error is unknown", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".gemini"), []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": home}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "agy-auth: unknown") {
			t.Fatalf("expected agy-auth: unknown, got %s", out.String())
		}
	})
}

func TestDoctor_GHAuthStates(t *testing.T) {
	t.Parallel()
	const sentinel = "SENTINEL_DO_NOT_PRINT_GH_TOKEN_91"

	t.Run("gh not installed is absent and skips exec", func(t *testing.T) {
		t.Parallel()
		called := false
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true})
		deps.ExecCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			called = true
			return nil, nil, 0, nil
		}
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if called {
			t.Fatalf("ExecCmd must not be called when gh is absent")
		}
		if !strings.Contains(out.String(), "; gh-auth: absent") {
			t.Fatalf("expected gh-auth: absent, got %s", out.String())
		}
	})

	t.Run("gh auth status ok never prints output", func(t *testing.T) {
		t.Parallel()
		deps, out, errOut := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true, "gh": true})
		deps.ExecCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			if name != "gh" || len(args) != 2 || args[0] != "auth" || args[1] != "status" {
				t.Fatalf("unexpected exec call: %s %v", name, args)
			}
			return []byte(sentinel), []byte(sentinel), 0, nil
		}
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; gh-auth: ok") {
			t.Fatalf("expected gh-auth: ok, got %s", out.String())
		}
		if strings.Contains(out.String(), sentinel) || strings.Contains(errOut.String(), sentinel) {
			t.Fatalf("gh auth output leaked")
		}
	})

	t.Run("gh installed without an account is absent", func(t *testing.T) {
		t.Parallel()
		deps, out, errOut := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true, "gh": true})
		deps.ExecCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			return nil, []byte("You are not logged into any GitHub hosts. To log in, run: gh auth login\n" + sentinel), 1, nil
		}
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; gh-auth: absent (no account configured)") {
			t.Fatalf("expected gh-auth: absent, got %s", out.String())
		}
		if strings.Contains(out.String(), sentinel) || strings.Contains(errOut.String(), sentinel) {
			t.Fatalf("gh auth output leaked")
		}
	})

	t.Run("gh auth status nonzero is broken and never prints output", func(t *testing.T) {
		t.Parallel()
		deps, out, errOut := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true, "gh": true})
		deps.ExecCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			return []byte(sentinel), []byte(sentinel), 1, nil
		}
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "gh-auth: broken") {
			t.Fatalf("expected gh-auth: broken, got %s", out.String())
		}
		if strings.Contains(out.String(), sentinel) || strings.Contains(errOut.String(), sentinel) {
			t.Fatalf("gh auth output leaked")
		}
	})

	t.Run("gh auth status exec error is unknown", func(t *testing.T) {
		t.Parallel()
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true, "gh": true})
		deps.ExecCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
			return nil, nil, -1, errors.New("boom")
		}
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("rc=%d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "gh-auth: unknown") {
			t.Fatalf("expected gh-auth: unknown, got %s", out.String())
		}
	})
}

func TestDoctor_BuildID(t *testing.T) {
	orig := BuildID
	defer func() { BuildID = orig }()

	t.Run("surfaces stamped BuildID", func(t *testing.T) {
		BuildID = "abc1234"
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "build_id: abc1234") {
			t.Fatalf("expected build_id: abc1234, got %s", out.String())
		}
	})

	t.Run("empty BuildID falls back to dev", func(t *testing.T) {
		BuildID = "   "
		deps, out, _ := doctorAuthTestDeps(t, map[string]string{"HOME": t.TempDir()}, map[string]bool{"hc": true, "claude": true})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "build_id: dev") {
			t.Fatalf("expected build_id: dev, got %s", out.String())
		}
	})
}
