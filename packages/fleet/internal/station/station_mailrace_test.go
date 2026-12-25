package station

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

// TestMailSend_FlushPending_DeliverExactlyOnce drives concurrent
// handleMailSend requests against a hot FlushPending loop and asserts every
// message reaches the peer exactly once (wave-8 review F2 regression: the
// pre-fix immediate-delivery path in handleMailSend ran without s.mu, so a
// flush pass could deliver the same freshly-appended message a second time).
// Run under -race.
func TestMailSend_FlushPending_DeliverExactlyOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tP", Name: "fl2-coder-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-peer",
					"fleet.gen":     "1",
					"fleet.lane":    "fleet-coder",
					"fleet.harness": "opencode",
				},
			},
		},
	}
	// Frozen clock: re-ring escalation schedules nextRing in the future, so no
	// flush pass can legally re-deliver an already-delivered message; every
	// duplicate send record in the runner log is a real double delivery.
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		HC:         hc.New(runner),
		StateDir:   dir,
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		Options: ServerOptions{
			StateDir: dir,
			Now:      func() time.Time { return now },
		},
	})
	handler := srv.Handler()

	const n = 24
	var sendWG sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		sendWG.Add(1)
		go func(i int) {
			defer sendWG.Done()
			<-start
			body := fmt.Sprintf(`{"from":"lin-root","to":"lin-peer","body":"m-%d","kind":"note"}`, i)
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/mail/send", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("mail/send m-%d: status = %d, body = %s", i, w.Code, w.Body.String())
			}
		}(i)
	}

	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		<-start
		for i := 0; i < 300; i++ {
			if err := srv.FlushPending(context.Background()); err != nil {
				t.Errorf("FlushPending: %v", err)
				return
			}
		}
	}()

	close(start)
	sendWG.Wait()
	<-flushDone
	// Deliver anything the handler queued instead of delivering immediately.
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatalf("final FlushPending: %v", err)
	}

	sent := runner.sentMessages()
	if len(sent) != n {
		t.Fatalf("send records = %d, want exactly %d (one per message): %+v", len(sent), n, sent)
	}
	for i := 0; i < n; i++ {
		tag := fmt.Sprintf("m-%d", i)
		hits := 0
		for _, s := range sent {
			if s[0] == "tP" && strings.HasSuffix(s[1], tag) {
				hits++
			}
		}
		if hits != 1 {
			t.Errorf("message %s delivered %d times, want exactly once: %+v", tag, hits, sent)
		}
	}

	// Every message must also be marked delivered in the durable mailbox.
	inbox, err := mail.Inbox(dir, "lin-peer", false)
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	if len(inbox) != n {
		t.Fatalf("mailbox size = %d, want %d", len(inbox), n)
	}
	for _, m := range inbox {
		if !m.Delivered {
			t.Errorf("message %s (%s) not marked delivered", m.ID, m.Body)
		}
	}
}
