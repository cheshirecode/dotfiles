package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func startBadRequestStation(t *testing.T, msg string) string {
	t.Helper()
	runtimeBase, err := os.MkdirTemp("", "fl-w11-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeBase) })

	sockDir := filepath.Join(runtimeBase, "herdr-fleet")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	sockPath := filepath.Join(sockDir, "station.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg})
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return runtimeBase
}

func TestCmdBusyAndReadyToCycle_HTTP400ReturnsExit2(t *testing.T) {
	t.Parallel()
	runtimeBase := startBadRequestStation(t, "invalid request payload")

	t.Run("busy HTTP 400 returns 2", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","labels":{"fleet.lineage":"lin-w11"}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":       "t7",
			"XDG_RUNTIME_DIR":      runtimeBase,
			"HERDR_FLEET_STATE":    t.TempDir(),
			"HERDR_FLEET_NO_START": "1",
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"busy", "--ttl", "5m"}, deps)
		if rc != 2 {
			t.Fatalf("busy rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "invalid request payload") {
			t.Fatalf("stderr %q missing station error detail", stderr.String())
		}
	})

	t.Run("ready-to-cycle HTTP 400 returns 2", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","labels":{"fleet.lineage":"lin-w11"}}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":       "t7",
			"XDG_RUNTIME_DIR":      runtimeBase,
			"HERDR_FLEET_STATE":    t.TempDir(),
			"HERDR_FLEET_NO_START": "1",
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"ready-to-cycle"}, deps)
		if rc != 2 {
			t.Fatalf("ready-to-cycle rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "invalid request payload") {
			t.Fatalf("stderr %q missing station error detail", stderr.String())
		}
	})
}

func TestCmdReport_FileFlag(t *testing.T) {
	t.Parallel()

	t.Run("reads quote-heavy multiline report from file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		reportFile := filepath.Join(dir, "report.txt")
		content := "line 1 with 'single' and \"double\" quotes\nline 2 with `backticks` and $(cmd)\n"
		if err := os.WriteFile(reportFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}

		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","parent":"t1"}`
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"report", "--file", reportFile}, deps)
		if rc != 0 {
			t.Fatalf("report --file rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		sendArgs := mock.findCall("send")
		want := strings.TrimRight(content, "\r\n")
		if len(sendArgs) != 3 || sendArgs[1] != "t1" || sendArgs[2] != want {
			t.Fatalf("unexpected send call: %v, want body %q", sendArgs, want)
		}
	})

	t.Run("reads report from stdin when --file -", func(t *testing.T) {
		t.Parallel()
		content := "stdin report 'quoted' \"here\"\n"
		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","parent":"t1"}`
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})
		deps.Stdin = bytes.NewBufferString(content)

		rc := Run(context.Background(), []string{"report", "--file", "-"}, deps)
		if rc != 0 {
			t.Fatalf("report --file - rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		sendArgs := mock.findCall("send")
		want := strings.TrimRight(content, "\r\n")
		if len(sendArgs) != 3 || sendArgs[1] != "t1" || sendArgs[2] != want {
			t.Fatalf("unexpected send call: %v, want body %q", sendArgs, want)
		}
	})

	t.Run("rejects conflicting both file and positional args with exit 2", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		reportFile := filepath.Join(dir, "report.txt")
		if err := os.WriteFile(reportFile, []byte("from file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"report", "--file", reportFile, "extra"}, deps); rc != 2 {
			t.Fatalf("both --file and pos rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("rejects neither file nor positional args with exit 2", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"report"}, deps); rc != 2 {
			t.Fatalf("empty report rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("rejects empty file content with exit 2", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		reportFile := filepath.Join(dir, "empty.txt")
		if err := os.WriteFile(reportFile, []byte("   \n\t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"report", "--file", reportFile}, deps); rc != 2 {
			t.Fatalf("empty --file rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("rejects missing file with exit 2", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})

		if rc := Run(context.Background(), []string{"report", "--file", filepath.Join(t.TempDir(), "nope.txt")}, deps); rc != 2 {
			t.Fatalf("missing --file rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
	})

	t.Run("enforces 300-rune cap on --file", func(t *testing.T) {
		t.Parallel()
		// 301 runes -> exit 2 asking for pointer file path.
		over := strings.Repeat("é", 301)
		overFile := filepath.Join(t.TempDir(), "over.txt")
		if err := os.WriteFile(overFile, []byte(over+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mock := newMockHC()
		mock.getByID["t7"] = `{"address":"t7","name":"fl0-coder-1","parent":"t1","labels":{}}`
		deps, _, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "--file", overFile}, deps); rc != 2 {
			t.Fatalf("over-cap --file rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "300") || !strings.Contains(stderr.String(), "path") {
			t.Fatalf("stderr %q should mention 300-char cap and pointer path", stderr.String())
		}
		if mock.findCall("send") != nil {
			t.Fatalf("over-cap --file must not call hc send")
		}

		// Exactly 300 runes -> exit 0.
		exact := strings.Repeat("é", 300)
		exactFile := filepath.Join(t.TempDir(), "exact.txt")
		if err := os.WriteFile(exactFile, []byte(exact+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mock2 := newMockHC()
		mock2.getByID["t7"] = `{"address":"t7","name":"fl0-coder-1","parent":"t1","labels":{}}`
		deps2, _, stderr2 := testDeps(mock2, map[string]string{"HC_TERMINAL_ID": "t7"}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"report", "--file", exactFile}, deps2); rc != 0 {
			t.Fatalf("exact-300 --file rc=%d, want 0 (stderr=%q)", rc, stderr2.String())
		}
	})
}

func TestCmdBridgeWrite_CheckSecretsRefuses(t *testing.T) {
	t.Setenv("FLEET_TEST_BRIDGE_SECRET", "bridge-secret-value-54321")
	stateBase := t.TempDir()
	mock := newMockHC()
	deps, stdout, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": stateBase,
	}, map[string]bool{"hc": true})
	deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
		return nil, nil, 128, nil
	}

	rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-sec", "note with bridge-secret-value-54321"}, deps)
	if rc != 3 {
		t.Fatalf("bridge write with secret literal rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
	}
	if strings.Contains(stderr.String(), "bridge-secret-value-54321") {
		t.Fatalf("stderr must not echo secret literal: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "possible secret exposure") {
		t.Fatalf("stderr should explain secret refusal, got %q", stderr.String())
	}

	// Clean write still succeeds.
	stdout.Reset()
	stderr.Reset()
	rc = Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-clean", "ordinary handoff note"}, deps)
	if rc != 0 {
		t.Fatalf("bridge write clean rc=%d, want 0 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
	}
}

func TestCmdStationReload(t *testing.T) {
	t.Run("usage lists reload", func(t *testing.T) {
		mock := newMockHC()
		deps, stdout, _ := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"--help"}, deps); rc != 0 {
			t.Fatalf("--help rc=%d", rc)
		}
		if !strings.Contains(stdout.String(), "station serve|start|stop|reload|restart|status") {
			t.Fatalf("usage missing reload/restart: %s", stdout.String())
		}
	})

	t.Run("restart stops existing and starts from LookPath fleet", func(t *testing.T) {
		dir, err := os.MkdirTemp("", "fl-reload-*")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })

		sockDir := filepath.Join(dir, "herdr-fleet")
		if err := os.MkdirAll(sockDir, 0o700); err != nil {
			t.Fatal(err)
		}
		stateDir := filepath.Join(dir, "state")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}

		// Write a tiny python3 fake fleet binary that serves /health on the unix socket
		// when invoked as "station serve".
		fakeFleet := filepath.Join(dir, "fleet")
		script := `#!/usr/bin/env python3
import http.server, json, os, signal, socket, sys

sock = os.path.join(os.environ["XDG_RUNTIME_DIR"], "herdr-fleet", "station.sock")
try:
    os.unlink(sock)
except FileNotFoundError:
    pass

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/health":
            body = json.dumps({"ok": True, "pid": os.getpid(), "socket": sock, "peers": 0}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        else:
            self.send_response(404)
            self.end_headers()
    def log_message(self, *args):
        pass

class UnixServer(http.server.HTTPServer):
    address_family = socket.AF_UNIX

srv = UnixServer(sock, Handler)
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
srv.serve_forever()
`
		if err := os.WriteFile(fakeFleet, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		t.Setenv("XDG_RUNTIME_DIR", dir)
		t.Setenv("HERDR_FLEET_STATE", stateDir)

		mock := newMockHC()
		deps, stdout, stderr := testDeps(mock, map[string]string{
			"XDG_RUNTIME_DIR":   dir,
			"HERDR_FLEET_STATE": stateDir,
		}, map[string]bool{"hc": true})
		deps.LookPath = func(name string) (string, error) {
			if name == "fleet" {
				return fakeFleet, nil
			}
			return "/usr/bin/" + name, nil
		}

		// First restart (stopped -> started).
		rc := Run(context.Background(), []string{"station", "restart", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("first restart rc=%d (stderr=%q)", rc, stderr.String())
		}
		var h1 struct {
			OK  bool `json:"ok"`
			PID int  `json:"pid"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &h1); err != nil {
			t.Fatalf("unmarshal h1: %v (stdout=%q)", err, stdout.String())
		}
		if !h1.OK || h1.PID <= 0 {
			t.Fatalf("unexpected h1: %+v", h1)
		}

		// Clean up the spawned daemon when test finishes.
		t.Cleanup(func() {
			_ = Run(context.Background(), []string{"station", "stop"}, deps)
		})

		// Second restart (running -> stopped -> restarted with new PID).
		stdout.Reset()
		stderr.Reset()
		rc = Run(context.Background(), []string{"station", "restart", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("second restart rc=%d (stderr=%q)", rc, stderr.String())
		}
		var h2 struct {
			OK  bool `json:"ok"`
			PID int  `json:"pid"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &h2); err != nil {
			t.Fatalf("unmarshal h2: %v (stdout=%q)", err, stdout.String())
		}
		if !h2.OK || h2.PID <= 0 {
			t.Fatalf("unexpected h2: %+v", h2)
		}
		if h2.PID == h1.PID {
			t.Fatalf("expected new PID after reload, both were %d", h1.PID)
		}
	})
}
