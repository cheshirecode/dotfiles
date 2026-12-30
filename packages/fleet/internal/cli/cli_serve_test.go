package cli

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func serveTestDeps(stdout io.Writer, stderr *bytes.Buffer) Deps {
	return Deps{
		Stdout: stdout,
		Stderr: stderr,
		Getenv: func(string) string { return "" },
		LookPath: func(string) (string, error) {
			return "", &notFoundLookup{}
		},
		Sleep:  func(time.Duration) {},
		Client: hc.New(fakeHCRunner{}),
	}
}

type notFoundLookup struct{}

func (*notFoundLookup) Error() string { return "executable file not found in $PATH" }

// fakeHCRunner serves empty terminal listings so the seed collector never
// spawns a real `hc` subprocess during tests.
type fakeHCRunner struct{}

func (fakeHCRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if len(args) >= 1 && args[0] == "ls" {
		return []byte(`{"terminals":[]}`), nil, 0, nil
	}
	return []byte(`{}`), nil, 0, nil
}

func TestServeHelpExitsZero(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	deps := serveTestDeps(&out, &errb)
	code := Run(context.Background(), []string{"serve", "--help"}, deps)
	if code != 0 {
		t.Fatalf("serve --help exit = %d, want 0 (stderr: %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), "usage: fleet serve") {
		t.Fatalf("help output missing usage header: %.80q", out.String())
	}
}

func TestServeUnknownFlagExitsTwo(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	deps := serveTestDeps(&out, &errb)
	code := Run(context.Background(), []string{"serve", "--bogus"}, deps)
	if code != 2 {
		t.Fatalf("serve --bogus exit = %d, want 2 (stderr: %q)", code, errb.String())
	}
	if errb.String() == "" {
		t.Fatal("unknown flag must print a diagnostic to stderr")
	}
}

func TestServeNonLoopbackRefusedExitTwo(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"0.0.0.0:8787", "192.168.1.10:8787", ":8787", "example.com:8787"} {
		var out, errb bytes.Buffer
		deps := serveTestDeps(&out, &errb)
		code := Run(context.Background(), []string{"serve", "--addr", addr}, deps)
		if code != 2 {
			t.Fatalf("serve --addr %s exit = %d, want 2 (stderr: %q)", addr, code, errb.String())
		}
		if !strings.Contains(errb.String(), "loopback") {
			t.Fatalf("refusal for %s must name loopback, got %q", addr, errb.String())
		}
	}
}

func TestServeAddrPortMutuallyExclusive(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	deps := serveTestDeps(&out, &errb)
	code := Run(context.Background(), []string{"serve", "--addr", "127.0.0.1:8787", "--port", "9000"}, deps)
	if code != 2 {
		t.Fatalf("serve --addr+--port exit = %d, want 2 (stderr: %q)", code, errb.String())
	}
}

func TestServeInvalidPortExitsTwo(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	deps := serveTestDeps(&out, &errb)
	if code := Run(context.Background(), []string{"serve", "--port", "99999"}, deps); code != 2 {
		t.Fatalf("serve --port 99999 exit = %d, want 2", code)
	}
	if code := Run(context.Background(), []string{"serve", "--port", "nope"}, deps); code != 2 {
		t.Fatalf("serve --port nope exit = %d, want 2", code)
	}
}

func TestServeInvalidQuotaIntervalExitsTwo(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	deps := serveTestDeps(&out, &errb)
	if code := Run(context.Background(), []string{"serve", "--quota-interval", "bogus"}, deps); code != 2 {
		t.Fatalf("serve --quota-interval bogus exit = %d, want 2", code)
	}
	if code := Run(context.Background(), []string{"serve", "--quota-interval", "0s"}, deps); code != 2 {
		t.Fatalf("serve --quota-interval 0s exit = %d, want 2", code)
	}
}

func fakeServeQuotaRunner() quota.Runner {
	return func(ctx context.Context) ([]byte, []byte, int, error) {
		return []byte(`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","name":"Five Hour","window":"5h","remaining_fraction":0.9,"reset_time":"z"}]}]}}}`), nil, 0, nil
	}
}

// syncBuffer is a goroutine-safe io.Writer+String for polling startup output
// written by the Run goroutine while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestServeEphemeralStartAndStartupURL starts the real server on
// 127.0.0.1:0, asserts the one-time authenticated startup URL on stdout,
// then cancels for a clean exit 0.
func TestServeEphemeralStartAndStartupURL(t *testing.T) {
	var errb bytes.Buffer
	out := &syncBuffer{}
	deps := serveTestDeps(out, &errb)
	deps.QuotaRunner = fakeServeQuotaRunner()

	ctx, cancel := context.WithCancel(context.Background())
	codeCh := make(chan int, 1)
	go func() { codeCh <- Run(ctx, []string{"serve", "--port", "0"}, deps) }()

	var urlText string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), "?t=") {
			urlText = out.String()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if urlText == "" {
		cancel()
		t.Fatalf("startup URL never printed within 5s (stderr: %q)", errb.String())
	}
	if !strings.HasPrefix(urlText, "fleet serve: http://127.0.0.1:") || !strings.Contains(urlText, "/?t=") {
		t.Fatalf("startup line malformed: %q", urlText)
	}
	if strings.Count(urlText, "?t=") != 1 {
		t.Fatalf("startup URL must print exactly once: %q", urlText)
	}

	cancel()
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("serve exit after cancel = %d, want 0 (stderr: %q)", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not exit within 10s of cancel")
	}
}

// TestServeJSONStartup pins the --json-startup machine-readable form.
func TestServeJSONStartup(t *testing.T) {
	var errb bytes.Buffer
	out := &syncBuffer{}
	deps := serveTestDeps(out, &errb)
	deps.QuotaRunner = fakeServeQuotaRunner()

	ctx, cancel := context.WithCancel(context.Background())
	codeCh := make(chan int, 1)
	go func() { codeCh <- Run(ctx, []string{"serve", "--port", "0", "--json-startup"}, deps) }()

	var line string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), `"url"`) {
			line = out.String()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if line == "" {
		cancel()
		t.Fatalf("JSON startup never printed (stderr: %q)", errb.String())
	}
	if !strings.Contains(line, `"port"`) || !strings.Contains(line, `?t=`) {
		t.Fatalf("JSON startup missing fields: %q", line)
	}
	cancel()
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("serve exit = %d, want 0", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not exit")
	}
}

// TestServePortCollisionExitOne pins the D1 collision mapping: an occupied
// fixed port exits 1 with a message naming --port 0.
func TestServePortCollisionExitOne(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().String() // 127.0.0.1:N

	var out, errb bytes.Buffer
	deps := serveTestDeps(&out, &errb)
	code := Run(context.Background(), []string{"serve", "--addr", port}, deps)
	if code != 1 {
		t.Fatalf("serve on occupied %s exit = %d, want 1 (stderr: %q)", port, code, errb.String())
	}
	if !strings.Contains(errb.String(), "--port 0") {
		t.Fatalf("collision message must name --port 0, got %q", errb.String())
	}
}

// TestServeSIGTERMExitsZero builds the fleet binary, starts `fleet serve`,
// sends SIGTERM after startup JSON is emitted, and asserts graceful exit 0
// (not 143 default signal disposition).
func TestServeSIGTERMExitsZero(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "fleet")
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/fleet")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build fleet binary: %v\n%s", err, out)
	}

	cmd := exec.Command(binPath, "serve", "--port", "0", "--json-startup")
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+filepath.Join(tmpDir, "state"))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fleet serve: %v", err)
	}

	lineCh := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		lineCh <- line
	}()
	select {
	case line := <-lineCh:
		if !strings.Contains(line, `"url"`) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("unexpected startup line %q (stderr: %q)", line, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("fleet serve did not emit startup JSON within 10s (stderr: %q)", stderr.String())
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("send SIGTERM: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fleet serve exited with %v (exit=%d), want 0 (stderr: %q)", err, cmd.ProcessState.ExitCode(), stderr.String())
		}
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			t.Fatalf("fleet serve exit code = %d, want 0 (stderr: %q)", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("fleet serve did not shut down within 10s of SIGTERM (stderr: %q)", stderr.String())
	}
}
