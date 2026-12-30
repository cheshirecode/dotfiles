package cli

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/station"
)

// startNotifyStub starts a Unix-socket HTTP server at station.SocketPath(getenv)
// that accepts POST /mail/notify, invokes onNotify before replying 200 OK, and
// records the call count.
func startNotifyStub(t *testing.T, getenv func(string) string, onNotify func()) (*atomic.Int32, func()) {
	t.Helper()
	sockPath := station.SocketPath(getenv)
	if len(sockPath) >= station.MaxSocketPathLen {
		t.Fatalf("test socket path too long (%d bytes): %s", len(sockPath), sockPath)
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatalf("mkdir runtime dir: %v", err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	var count atomic.Int32
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/mail/notify" {
				count.Add(1)
				if onNotify != nil {
					onNotify()
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"schema_version":1,"ok":true}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_ = srv.Close()
			_ = ln.Close()
			_ = os.Remove(sockPath)
		})
	}
	t.Cleanup(cleanup)
	return &count, cleanup
}

type onLsHC struct {
	*mockHC
	onLs func()
}

func (c *onLsHC) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && args[0] == "ls" && c.onLs != nil {
		c.onLs()
	}
	return c.mockHC.Run(ctx, dir, args...)
}

func (c *onLsHC) RunWithInput(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && args[0] == "ls" && c.onLs != nil {
		c.onLs()
	}
	return c.mockHC.RunWithInput(ctx, dir, stdin, args...)
}

func shortRuntimeDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fln-*")
	if err != nil {
		t.Fatalf("mkdirtemp runtime: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestCmdReport_QueuedNotifiesStationAfterAppend(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	runtimeDir := shortRuntimeDir(t)
	stateDir := filepath.Join(stateHome, "herdr-fleet")
	envMap := map[string]string{
		"XDG_STATE_HOME":  stateHome,
		"XDG_RUNTIME_DIR": runtimeDir,
		"HC_TERMINAL_ID":  "t1",
	}
	getenv := func(k string) string { return envMap[k] }

	var seenInInbox atomic.Int32
	count, _ := startNotifyStub(t, getenv, func() {
		msgs, err := mail.Inbox(stateDir, "lin-parent", false)
		if err == nil {
			seenInInbox.Store(int32(len(msgs)))
		}
	})

	hcMock := newMockHC()
	hcMock.getByID["t1"] = `{"address":"t1","name":"w1","labels":{"fleet.lineage":"lin-w1","fleet.parent_lineage":"lin-parent","fleet.lifecycle":"independent"}}`
	hcMock.lsJSON = `{"terminals":[]}`

	deps, _, stderr := testDeps(hcMock, envMap, nil)
	rc := cmdReport(context.Background(), []string{"done", "task complete"}, deps)
	if rc != 0 {
		t.Fatalf("cmdReport rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if got := count.Load(); got != 1 {
		t.Fatalf("POST /mail/notify count=%d, want 1", got)
	}
	if got := seenInInbox.Load(); got != 1 {
		t.Fatalf("mail.Inbox len during /mail/notify=%d, want 1 (NotifyMail must run after mail.Append)", got)
	}
}

func TestCmdReport_NotifyMailUnavailableStillSucceeds(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	runtimeDir := shortRuntimeDir(t)
	stateDir := filepath.Join(stateHome, "herdr-fleet")
	envMap := map[string]string{
		"XDG_STATE_HOME":  stateHome,
		"XDG_RUNTIME_DIR": runtimeDir,
		"HC_TERMINAL_ID":  "t1",
	}

	hcMock := newMockHC()
	hcMock.getByID["t1"] = `{"address":"t1","name":"w1","labels":{"fleet.lineage":"lin-w1","fleet.parent_lineage":"lin-parent","fleet.lifecycle":"independent"}}`
	hcMock.lsJSON = `{"terminals":[]}`

	deps, _, stderr := testDeps(hcMock, envMap, nil)
	rc := cmdReport(context.Background(), []string{"done", "offline ok"}, deps)
	if rc != 0 {
		t.Fatalf("cmdReport rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	msgs, err := mail.Inbox(stateDir, "lin-parent", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 queued message, got %d", len(msgs))
	}
}

func TestCmdMailSend_FallbackNotifiesStationAfterAppend(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	runtimeDir := shortRuntimeDir(t)
	stateDir := filepath.Join(stateHome, "herdr-fleet")
	envMap := map[string]string{
		"XDG_STATE_HOME":  stateHome,
		"XDG_RUNTIME_DIR": runtimeDir,
		"HC_TERMINAL_ID":  "t1",
	}
	getenv := func(k string) string { return envMap[k] }

	var (
		startOnce   sync.Once
		count       *atomic.Int32
		seenInInbox atomic.Int32
	)
	hcMock := &onLsHC{
		mockHC: newMockHC(),
		onLs: func() {
			// Start stub station after SendMail returned ErrUnavailable and before mail.Append.
			startOnce.Do(func() {
				count, _ = startNotifyStub(t, getenv, func() {
					msgs, err := mail.Inbox(stateDir, "lin-to", false)
					if err == nil {
						seenInInbox.Store(int32(len(msgs)))
					}
				})
			})
		},
	}

	deps, _, stderr := testDeps(hcMock.mockHC, envMap, nil)
	deps.Client = hc.New(hcMock)
	rc := cmdMailSend(context.Background(), []string{"--from", "lin-from", "lin-to", "hello"}, deps)
	if rc != 0 {
		t.Fatalf("cmdMailSend rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if count == nil {
		t.Fatal("stub station was never started (expected ls fallback path)")
	}
	if got := count.Load(); got != 1 {
		t.Fatalf("POST /mail/notify count=%d, want 1", got)
	}
	if got := seenInInbox.Load(); got != 1 {
		t.Fatalf("mail.Inbox len during /mail/notify=%d, want 1 (NotifyMail must run after mail.Append)", got)
	}
}

func TestCmdMailSend_FallbackUnavailableStillSucceeds(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	runtimeDir := shortRuntimeDir(t)
	stateDir := filepath.Join(stateHome, "herdr-fleet")
	envMap := map[string]string{
		"XDG_STATE_HOME":  stateHome,
		"XDG_RUNTIME_DIR": runtimeDir,
		"HC_TERMINAL_ID":  "t1",
	}

	deps, _, stderr := testDeps(newMockHC(), envMap, nil)
	rc := cmdMailSend(context.Background(), []string{"--from", "lin-from", "lin-to", "offline"}, deps)
	if rc != 0 {
		t.Fatalf("cmdMailSend rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	msgs, err := mail.Inbox(stateDir, "lin-to", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 queued message, got %d", len(msgs))
	}
}

func TestMergeEscalation_NotifiesStationAfterAppend(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	runtimeDir := shortRuntimeDir(t)
	stateDir := filepath.Join(stateHome, "herdr-fleet")

	var (
		startOnce   sync.Once
		count       *atomic.Int32
		seenInInbox atomic.Int32
	)
	baseGetenv := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return stateHome
		case "XDG_RUNTIME_DIR":
			return runtimeDir
		default:
			return ""
		}
	}
	getenv := func(k string) string {
		if k == "XDG_STATE_HOME" {
			// config.StateDir(deps.Getenv) runs right after SendMail returned ErrUnavailable
			// and right before mail.Append.
			startOnce.Do(func() {
				count, _ = startNotifyStub(t, baseGetenv, func() {
					msgs, err := mail.Inbox(stateDir, "orch-notify", false)
					if err == nil {
						seenInInbox.Store(int32(len(msgs)))
					}
				})
			})
		}
		return baseGetenv(k)
	}
	deps, _, _ := testDeps(newMockHC(), nil, nil)
	deps.Getenv = getenv

	iso := merge.IsolatedItem{
		ID:     "mq-1",
		Branch: "fleet/test-1",
		Status: merge.StatusFailed,
		Detail: "boom",
	}
	if err := sendMergeEscalationMail(context.Background(), "orch-notify", "alpha", iso, deps); err != nil {
		t.Fatalf("sendMergeEscalationMail err=%v, want nil", err)
	}
	if count == nil {
		t.Fatal("stub station was never started")
	}
	if got := count.Load(); got != 1 {
		t.Fatalf("POST /mail/notify count=%d, want 1", got)
	}
	if got := seenInInbox.Load(); got != 1 {
		t.Fatalf("mail.Inbox len during /mail/notify=%d, want 1 (NotifyMail must run after mail.Append)", got)
	}
}
