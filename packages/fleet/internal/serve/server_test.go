package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/quota"
)

// startTestServer spins up a real Server on 127.0.0.1:0 with fakes wired in
// and registers cleanup that asserts a graceful shutdown.
func startTestServer(t *testing.T, mutate func(*ServerOptions)) *Server {
	t.Helper()
	opts := ServerOptions{
		Addr:            "127.0.0.1:0",
		StateDir:        t.TempDir(),
		SocketPath:      "/nonexistent/test.sock",
		BuildID:         "test-build",
		QuotaInterval:   time.Hour, // poller effectively off unless a test drives it
		Getenv:          func(string) string { return "" },
		QuotaRunner:     fakeQuotaRunnerQuota(),
		DisableWatchers: true, // focused HTTP tests; the hub is driven manually
	}
	if mutate != nil {
		mutate(&opts)
	}
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not shut down within 5s")
		}
	})
	waitUntil(t, 2*time.Second, func() bool { return srv.hub.LastSnapshot() != nil })
	return srv
}

func fakeQuotaRunnerQuota() quota.Runner {
	return func(ctx context.Context) ([]byte, []byte, int, error) {
		return []byte(validAgyJSON()), nil, 0, nil
	}
}

func authedGet(url, token string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return http.DefaultClient.Do(req)
}

func TestServerEndpointsAndSchema(t *testing.T) {
	srv := startTestServer(t, nil)
	base := "http://127.0.0.1:" + strconv.Itoa(srv.Port())
	token := srv.Token()

	// /api/health
	resp, err := authedGet(base+"/api/health", token)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	var health HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("health decode: %v", err)
	}
	if health.SchemaVersion != SchemaVersion || !health.OK || health.Port != srv.Port() {
		t.Fatalf("health = %+v", health)
	}

	// /api/snapshot returns a full schema_version=1 snapshot.
	resp2, err := authedGet(base+"/api/snapshot", token)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	var snap DashboardSnapshot
	if err := json.NewDecoder(resp2.Body).Decode(&snap); err != nil {
		t.Fatalf("snapshot decode: %v", err)
	}
	if snap.SchemaVersion != 1 {
		t.Fatalf("snapshot schema_version = %d, want 1", snap.SchemaVersion)
	}
	if !strings.HasPrefix(snap.Hash, "sha256:") {
		t.Fatalf("snapshot hash = %q", snap.Hash)
	}
	// Quota fell back locally (no station socket in tests) with Gemini-only buckets.
	if snap.Quota.State != StateOK || snap.Quota.Source != "agy-usage-json" {
		t.Fatalf("quota view = %s/%s, want ok/agy-usage-json", snap.Quota.State, snap.Quota.Source)
	}
	for _, b := range snap.Quota.Buckets {
		if strings.HasPrefix(b.ID, "3p-") {
			t.Fatalf("3p bucket %s leaked", b.ID)
		}
	}

	// Phase 2 deferrals are deliberate 404s (D2).
	for _, path := range []string{"/api/settings", "/waits"} {
		resp3, err := authedGet(base+path, token)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		code := resp3.StatusCode
		_, _ = io.Copy(io.Discard, resp3.Body)
		_ = resp3.Body.Close()
		if code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", path, code)
		}
	}

	// Assets serve with strict content types.
	for _, asset := range []struct{ path, ctype string }{
		{"/assets/app.js", "text/javascript"},
		{"/assets/style.css", "text/css"},
	} {
		resp4, err := authedGet(base+asset.path, token)
		if err != nil {
			t.Fatalf("%s: %v", asset.path, err)
		}
		ct := resp4.Header.Get("Content-Type")
		body, _ := io.ReadAll(resp4.Body)
		_ = resp4.Body.Close()
		if resp4.StatusCode != http.StatusOK || !strings.HasPrefix(ct, asset.ctype) {
			t.Fatalf("%s status=%d type=%q", asset.path, resp4.StatusCode, ct)
		}
		if len(body) == 0 {
			t.Fatalf("%s is empty", asset.path)
		}
	}

	// Unknown asset path is 404, never a filesystem passthrough.
	resp5, err := authedGet(base+"/assets/secret.txt", token)
	if err != nil {
		t.Fatalf("unknown asset: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp5.Body)
	_ = resp5.Body.Close()
	if resp5.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown asset status = %d, want 404", resp5.StatusCode)
	}

	// Index shell requires auth.
	resp6, err := http.Get(base + "/")
	if err != nil {
		t.Fatalf("index noauth: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp6.Body)
	_ = resp6.Body.Close()
	if resp6.StatusCode != http.StatusUnauthorized {
		t.Fatalf("index without auth = %d, want 401", resp6.StatusCode)
	}
	resp7, err := authedGet(base+"/", token)
	if err != nil {
		t.Fatalf("index auth: %v", err)
	}
	body, _ := io.ReadAll(resp7.Body)
	_ = resp7.Body.Close()
	if resp7.StatusCode != http.StatusOK || !strings.Contains(string(body), "fleet serve") {
		t.Fatalf("index = %d %.64q", resp7.StatusCode, string(body))
	}
	if hasInlineScriptOrStyle(string(body)) {
		t.Fatal("served index contains inline script/style")
	}
}

// TestServerMethodGateEndToEnd drives the REAL Server.Handler() chain (the
// chainForTest unit above proves the middleware itself works; this proves it
// is actually wired into the production chain) plus the security headers.
func TestServerMethodGateEndToEnd(t *testing.T) {
	srv := startTestServer(t, nil)
	base := "http://127.0.0.1:" + strconv.Itoa(srv.Port())

	req, err := http.NewRequest(http.MethodPost, base+"/api/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+srv.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST via real chain = %d, want 405", resp.StatusCode)
	}
	if allow := resp.Header.Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q, want \"GET, HEAD\"", allow)
	}
	if resp.Header.Get("Content-Security-Policy") != ContentSecurityPolicy {
		t.Fatalf("CSP missing on real chain: %q", resp.Header.Get("Content-Security-Policy"))
	}
}

// TestServerHostBeforeAuthEndToEnd drives the real listener: a rebound Host
// with a valid Bearer token must 403 before auth is even consulted.
func TestServerHostBeforeAuthEndToEnd(t *testing.T) {
	srv := startTestServer(t, nil)
	base := "http://127.0.0.1:" + strconv.Itoa(srv.Port())

	req, err := http.NewRequest(http.MethodGet, base+"/api/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil.test:" + strconv.Itoa(srv.Port())
	req.Header.Set("Authorization", "Bearer "+srv.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("rebound host: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("rebound host with valid token = %d, want 403", resp.StatusCode)
	}
}

// TestServerSSEStreamAuthAndFrames reads the SSE stream end-to-end: auth is
// required, the first frame is an immediate `event: snapshot` carrying
// schema_version 1, a forced collector change emits exactly one more frame
// with seq+1, and canceling the request context closes the stream promptly.
func TestServerSSEStreamAuthAndFrames(t *testing.T) {
	srv := startTestServer(t, nil)
	base := "http://127.0.0.1:" + strconv.Itoa(srv.Port())
	hub := srv.hub

	// Unauthenticated SSE is 401.
	resp0, err := http.Get(base + "/api/events")
	if err != nil {
		t.Fatalf("sse noauth: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp0.Body)
	_ = resp0.Body.Close()
	if resp0.StatusCode != http.StatusUnauthorized {
		t.Fatalf("sse without auth = %d, want 401", resp0.StatusCode)
	}

	// Authenticated SSE stream.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+srv.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("sse: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sse status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("sse content-type = %q", ct)
	}
	reader := bufio.NewReaderSize(resp.Body, 1<<16)

	first := readSSEFrame(t, reader, 3*time.Second)
	if first.Event != "snapshot" {
		t.Fatalf("first SSE event = %q, want snapshot", first.Event)
	}
	var snap DashboardSnapshot
	if err := json.Unmarshal([]byte(first.Data), &snap); err != nil {
		t.Fatalf("first frame decode: %v", err)
	}
	if snap.SchemaVersion != 1 {
		t.Fatalf("frame schema_version = %d, want 1", snap.SchemaVersion)
	}

	// Force a content change through the live collector: a different event
	// source view changes the canonical hash, so the hub must broadcast.
	srv.collector.SetEventSource(EventSourceView{State: StateDegraded, Mode: "hc-events", Detail: "forced change for test"})
	hub.MarkDirty("test-change")
	second := readSSEFrame(t, reader, 3*time.Second)
	var snap2 DashboardSnapshot
	if err := json.Unmarshal([]byte(second.Data), &snap2); err != nil {
		t.Fatalf("second frame decode: %v", err)
	}
	if snap2.EventSource.Detail != "forced change for test" {
		t.Fatalf("second frame did not carry the change: %+v", snap2.EventSource)
	}
	if snap2.Seq != snap.Seq+1 {
		t.Fatalf("seq went %d -> %d, want +1", snap.Seq, snap2.Seq)
	}

	// Canceling the request context must end the stream promptly.
	cancel()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE stream did not close within 5s of cancel")
	}
	waitUntil(t, 2*time.Second, func() bool { return hub.ClientCount() == 0 })
}

// readSSEFrame reads one complete SSE frame (event/data lines terminated by a
// blank line) with a deadline.
func readSSEFrame(t *testing.T, r *bufio.Reader, timeout time.Duration) sseFrame {
	t.Helper()
	type result struct {
		frame sseFrame
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var event, data, id string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				ch <- result{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if data != "" || event != "" {
					ch <- result{frame: sseFrame{ID: id, Event: event, Data: data}}
					return
				}
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			case strings.HasPrefix(line, "id: "):
				id = strings.TrimPrefix(line, "id: ")
			}
		}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("read SSE frame: %v", res.err)
		}
		return res.frame
	case <-time.After(timeout):
		t.Fatalf("no SSE frame within %s", timeout)
		return sseFrame{}
	}
}

// TestServerSSEClientCap pins the 503 backpressure above MaxSSEClients.
func TestServerSSEClientCap(t *testing.T) {
	srv := startTestServer(t, func(o *ServerOptions) {
		o.MaxSSEClients = 1
	})
	base := "http://127.0.0.1:" + strconv.Itoa(srv.Port())

	// First client holds the single slot.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	req1, err := http.NewRequestWithContext(ctx1, http.MethodGet, base+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req1.Header.Set("Authorization", "Bearer "+srv.Token())
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("sse client 1: %v", err)
	}
	defer func() { _ = resp1.Body.Close() }()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("sse client 1 = %d", resp1.StatusCode)
	}

	// Second client must be refused with 503.
	req2, err := http.NewRequest(http.MethodGet, base+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Authorization", "Bearer "+srv.Token())
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("sse client 2: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("sse client above cap = %d, want 503", resp2.StatusCode)
	}
}

// TestServerAddrInUse pins the D1 collision path: binding an occupied port
// fails at NewServer and IsAddrInUse recognizes the error.
func TestServerAddrInUse(t *testing.T) {
	t.Parallel()
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("blocker listen: %v", err)
	}
	defer func() { _ = blocker.Close() }()
	port := blocker.Addr().(*net.TCPAddr).Port

	_, bindErr := NewServer(ServerOptions{
		Addr:     "127.0.0.1:" + strconv.Itoa(port),
		StateDir: t.TempDir(),
		BuildID:  "x",
		Getenv:   func(string) string { return "" },
		Station:  &fakeStation{},
	})
	if bindErr == nil {
		t.Fatal("NewServer on occupied port must fail")
	}
	if !IsAddrInUse(bindErr) {
		t.Fatalf("IsAddrInUse(%v) = false, want true", bindErr)
	}
}

// TestServerGracefulCancel pins that Serve returns nil after ctx cancel.
func TestServerGracefulCancel(t *testing.T) {
	t.Parallel()
	srv, err := NewServer(ServerOptions{
		Addr:            "127.0.0.1:0",
		StateDir:        t.TempDir(),
		BuildID:         "x",
		Getenv:          func(string) string { return "" },
		QuotaRunner:     fakeQuotaRunnerQuota(),
		DisableWatchers: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	waitUntil(t, 2*time.Second, func() bool { return srv.hub.LastSnapshot() != nil })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve after cancel = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return within 5s of cancel")
	}
}

// TestServerStartupURLOnce pins D4: exactly one startup URL line, formatted
// with the ?t= token, and never a browser spawn.
func TestServerStartupURLOnce(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	srv, err := NewServer(ServerOptions{
		Addr:            "127.0.0.1:0",
		StateDir:        t.TempDir(),
		BuildID:         "x",
		Getenv:          func(string) string { return "" },
		QuotaRunner:     fakeQuotaRunnerQuota(),
		DisableWatchers: true,
		StartupWriter:   &out,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	waitUntil(t, 2*time.Second, func() bool {
		out.mu.Lock()
		defer out.mu.Unlock()
		return strings.Contains(out.buf, "?t=")
	})
	cancel()
	<-done // reuse graceful shutdown guarantee

	out.mu.Lock()
	defer out.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(out.buf), "\n")
	if len(lines) != 1 {
		t.Fatalf("startup printed %d lines, want exactly 1: %q", len(lines), out.buf)
	}
	wantPrefix := fmt.Sprintf("fleet serve: http://127.0.0.1:%d/?t=", srv.Port())
	if !strings.HasPrefix(lines[0], wantPrefix) {
		t.Fatalf("startup line %q does not start with %q", lines[0], wantPrefix)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf string
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf += string(p)
	return len(p), nil
}
