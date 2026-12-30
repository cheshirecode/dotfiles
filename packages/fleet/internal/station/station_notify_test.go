package station

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestMailNotify_ImmediateFlushWake(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tW1",
				Name:    "fl2-coder-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet.lineage": "lin-w1",
					"fleet.lane":    "fleet-coder",
				},
			},
		},
	}

	// Long fallback ticker so delivery before 1s proves POST /mail/notify woke the loop.
	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		SocketPath:    sockPath,
		FlushInterval: 30 * time.Second,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()

	client := NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Append mail directly to disk (simulating Phase-1 durable append before notify).
	if _, err := mail.Append(stateDir, "lin-w1", mail.Message{
		From: "lin-orch",
		To:   "lin-w1",
		Kind: "ask",
		Body: "wake immediately",
	}); err != nil {
		t.Fatalf("mail.Append() error: %v", err)
	}

	start := time.Now()
	if err := client.NotifyMail(ctx); err != nil {
		t.Fatalf("NotifyMail() error: %v", err)
	}

	waitDeadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(waitDeadline) {
		if msgs := runner.sentMessages(); len(msgs) > 0 {
			if msgs[0][0] != "tW1" {
				t.Fatalf("delivered to %q, want tW1", msgs[0][0])
			}
			if elapsed := time.Since(start); elapsed >= time.Second {
				t.Fatalf("notify wake took %v, want < 1s", elapsed)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Serve() error: %v", err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected immediate flush delivery within 1s after POST /mail/notify; sent=%v", runner.sentMessages())
}

func TestMailNotify_ResponseAndNonPost(t *testing.T) {
	t.Parallel()
	srv := NewServer(ServerConfig{StateDir: t.TempDir()})
	h := srv.Handler()

	// POST returns 200 with schema_version: 1 and ok: true.
	postReq := httptest.NewRequest(http.MethodPost, "/mail/notify", nil)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /mail/notify status = %d, want 200 (body=%q)", postRec.Code, postRec.Body.String())
	}
	var resp NotifyMailResponse
	if err := json.Unmarshal(postRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode POST /mail/notify response: %v (body=%q)", err, postRec.Body.String())
	}
	if resp.SchemaVersion != SchemaVersion || !resp.OK {
		t.Fatalf("POST /mail/notify resp = %+v, want schema_version=%d ok=true", resp, SchemaVersion)
	}

	// Non-POST returns 405 Method Not Allowed.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, "/mail/notify", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /mail/notify status = %d, want 405", method, rec.Code)
		}
	}
}

func TestMailNotify_BurstNonBlocking(t *testing.T) {
	t.Parallel()
	// No Serve() loop draining notifyCh: 20 concurrent calls must never block.
	srv := NewServer(ServerConfig{StateDir: t.TempDir()})
	h := srv.Handler()

	const n = 20
	var wg sync.WaitGroup
	errs := make(chan int, n)
	done := make(chan struct{})

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/mail/notify", nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- rec.Code
			}
		}()
	}

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("burst of %d concurrent POST /mail/notify calls blocked", n)
	}

	close(errs)
	for code := range errs {
		t.Fatalf("unexpected status code during burst: %d", code)
	}
}

func TestClientNotifyMail_Unavailable(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "does-not-exist.sock")
	client := NewClient(sockPath)
	err := client.NotifyMail(context.Background())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("NotifyMail() err = %v, want ErrUnavailable", err)
	}
}
