package station

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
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
	digestCountRe := regexp.MustCompile(`^\[fleet-mail digest: (\d+) unread\b`)
	totalAccounted := 0
	soloHits := make(map[string]int, n)
	for _, s := range sent {
		if s[0] != "tP" {
			t.Errorf("unexpected delivery target %q: %q", s[0], s[1])
			continue
		}
		if match := digestCountRe.FindStringSubmatch(s[1]); match != nil {
			k, err := strconv.Atoi(match[1])
			if err != nil {
				t.Fatalf("parse digest count from %q: %v", s[1], err)
			}
			totalAccounted += k
			continue
		}
		matchedTag := false
		for i := 0; i < n; i++ {
			tag := fmt.Sprintf("m-%d", i)
			if strings.HasSuffix(s[1], tag) {
				soloHits[tag]++
				totalAccounted++
				matchedTag = true
				break
			}
		}
		if !matchedTag {
			t.Errorf("unrecognized delivery payload: %q", s[1])
		}
	}
	if totalAccounted != n {
		t.Fatalf("accounted deliveries = %d, want exactly %d (records=%d): %+v", totalAccounted, n, len(sent), sent)
	}
	for tag, hits := range soloHits {
		if hits > 1 {
			t.Errorf("message %s delivered %d times individually, want at most once: %+v", tag, hits, sent)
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
