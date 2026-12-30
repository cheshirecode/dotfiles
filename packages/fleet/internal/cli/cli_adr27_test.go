package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func writeFakeStationFleet(t *testing.T, dir string) string {
	t.Helper()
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
	return fakeFleet
}

func TestCmdStationStart_UsesResolveStationExecutable(t *testing.T) {
	dir, err := os.MkdirTemp("", "fl-start-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeFleet := writeFakeStationFleet(t, dir)

	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("HERDR_FLEET_STATE", stateDir)

	mock := newMockHC()
	deps, stdout, stderr := testDeps(mock, map[string]string{
		"XDG_RUNTIME_DIR":   dir,
		"HERDR_FLEET_STATE": stateDir,
	}, map[string]bool{"hc": true})
	var lookedUp bool
	deps.LookPath = func(name string) (string, error) {
		if name == "fleet" {
			lookedUp = true
			return fakeFleet, nil
		}
		return "/usr/bin/" + name, nil
	}

	rc := Run(context.Background(), []string{"station", "start", "--json"}, deps)
	t.Cleanup(func() {
		_ = Run(context.Background(), []string{"station", "stop"}, deps)
	})
	if rc != 0 {
		t.Fatalf("station start rc=%d (stderr=%q)", rc, stderr.String())
	}
	if !lookedUp {
		t.Fatalf("station start did not call deps.LookPath(\"fleet\") — still using raw os.Executable()?")
	}
	var h struct {
		OK  bool `json:"ok"`
		PID int  `json:"pid"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &h); err != nil {
		t.Fatalf("unmarshal h: %v (stdout=%q)", err, stdout.String())
	}
	if !h.OK || h.PID <= 0 {
		t.Fatalf("unexpected health: %+v", h)
	}
}

func TestCmdStationReload_FlockSerializes(t *testing.T) {
	dir, err := os.MkdirTemp("", "fl-reload-lock-*")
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
	startedMarker := filepath.Join(dir, "daemon-started")
	fakeFleet := filepath.Join(dir, "fleet")
	script := `#!/usr/bin/env python3
import http.server, json, os, signal, socket, sys

with open(` + `"` + startedMarker + `"` + `, "w") as f:
    f.write("started\n")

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

	lockPath := filepath.Join(sockDir, "station-reload.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockFile.Close() }()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("flock hold: %v", err)
	}

	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("HERDR_FLEET_STATE", stateDir)

	mock := newMockHC()
	deps, _, stderr := testDeps(mock, map[string]string{
		"XDG_RUNTIME_DIR":   dir,
		"HERDR_FLEET_STATE": stateDir,
	}, map[string]bool{"hc": true})
	deps.LookPath = func(name string) (string, error) {
		if name == "fleet" {
			return fakeFleet, nil
		}
		return "/usr/bin/" + name, nil
	}

	done := make(chan int, 1)
	go func() {
		done <- Run(context.Background(), []string{"station", "reload", "--json"}, deps)
	}()

	// While we hold station-reload.lock, reload must block before spawning daemon.
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(startedMarker); err == nil {
		t.Fatalf("daemon spawned while station-reload.lock was held (no flock serialization)")
	}
	select {
	case rc := <-done:
		t.Fatalf("station reload finished (rc=%d) while station-reload.lock was held (stderr=%q)", rc, stderr.String())
	default:
	}

	// Release lock; reload must now complete.
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("flock release: %v", err)
	}
	t.Cleanup(func() {
		_ = Run(context.Background(), []string{"station", "stop"}, deps)
	})

	select {
	case rc := <-done:
		if rc != 0 {
			t.Fatalf("station reload rc=%d after unlock (stderr=%q)", rc, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("station reload did not finish after releasing station-reload.lock")
	}
	if _, err := os.Stat(startedMarker); err != nil {
		t.Fatalf("expected daemon-started marker after unlock: %v", err)
	}
}
