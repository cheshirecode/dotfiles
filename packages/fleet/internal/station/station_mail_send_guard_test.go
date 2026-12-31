package station

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestHandleMailSend_Guards(t *testing.T) {
	t.Parallel()

	newServer := func(t *testing.T, status string) (*Server, *fakeRunner, string) {
		t.Helper()
		dir := t.TempDir()
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tP", Name: "fl2-coder-1", State: "live",
					Status: &hc.Status{State: status},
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
		now := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
		srv := NewServer(ServerConfig{
			HC:         hc.New(runner),
			StateDir:   dir,
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			Options: ServerOptions{
				StateDir:       dir,
				DigestInterval: 15 * time.Minute,
				Now:            func() time.Time { return now },
			},
		})
		return srv, runner, dir
	}

	postSend := func(t *testing.T, handler http.Handler, kind, body string) SendMailResponse {
		t.Helper()
		payload := fmt.Sprintf(`{"from":"lin-root","to":"lin-peer","body":%q,"kind":%q}`, body, kind)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mail/send", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /mail/send (%s): status = %d, body = %s", kind, w.Code, w.Body.String())
		}
		var resp SendMailResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode SendMailResponse: %v", err)
		}
		return resp
	}

	t.Run("skips immediate delivery for non-deliverable peer statuses", func(t *testing.T) {
		t.Parallel()
		for _, status := range []string{"blocked", "error", "unknown", ""} {
			status := status
			label := status
			if label == "" {
				label = "empty"
			}
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				srv, runner, dir := newServer(t, status)
				resp := postSend(t, srv.Handler(), "ask", "wake-check")
				if resp.Delivered {
					t.Fatalf("status=%q: resp.Delivered = true, want false", status)
				}
				if got := len(runner.sentMessages()); got != 0 {
					t.Fatalf("status=%q: Deliver called %d times, want 0: %+v", status, got, runner.sentMessages())
				}
				inbox, err := mail.Inbox(dir, "lin-peer", false)
				if err != nil {
					t.Fatalf("Inbox: %v", err)
				}
				if len(inbox) != 1 || inbox[0].ID != resp.Message.ID || inbox[0].Delivered {
					t.Fatalf("status=%q: want 1 undelivered stored message matching %s, got %+v", status, resp.Message.ID, inbox)
				}
			})
		}
	})

	t.Run("suppresses immediate status and done while unacked ask is pending", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"status", "done"} {
			kind := kind
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				srv, runner, dir := newServer(t, "idle")
				if _, err := mail.Append(dir, "lin-peer", mail.Message{
					From: "lin-w1", To: "lin-peer", Kind: "ask", Body: "pending ask",
				}); err != nil {
					t.Fatalf("append pending ask: %v", err)
				}

				resp := postSend(t, srv.Handler(), kind, "progress update")
				if resp.Delivered {
					t.Fatalf("kind=%q: resp.Delivered = true while unacked ask pending, want false", kind)
				}
				if got := len(runner.sentMessages()); got != 0 {
					t.Fatalf("kind=%q: Deliver called %d times while unacked ask pending, want 0: %+v", kind, got, runner.sentMessages())
				}
				inbox, err := mail.Inbox(dir, "lin-peer", false)
				if err != nil {
					t.Fatalf("Inbox: %v", err)
				}
				found := false
				for _, m := range inbox {
					if m.ID == resp.Message.ID {
						found = true
						if m.Delivered {
							t.Fatalf("kind=%q: message %s marked Delivered in store, want false", kind, m.ID)
						}
					}
				}
				if !found {
					t.Fatalf("kind=%q: message %s missing from inbox", kind, resp.Message.ID)
				}
			})
		}
	})

	t.Run("delivers ask and system immediately to idle live peer", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"ask", "system"} {
			kind := kind
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				srv, runner, dir := newServer(t, "idle")
				if _, err := mail.Append(dir, "lin-peer", mail.Message{
					From: "lin-w1", To: "lin-peer", Kind: "ask", Body: "earlier ask",
				}); err != nil {
					t.Fatalf("append earlier ask: %v", err)
				}

				resp := postSend(t, srv.Handler(), kind, "urgent message")
				if !resp.Delivered {
					t.Fatalf("kind=%q: resp.Delivered = false, want true", kind)
				}
				if got := len(runner.sentMessages()); got != 1 {
					t.Fatalf("kind=%q: Deliver called %d times, want 1: %+v", kind, got, runner.sentMessages())
				}
				inbox, err := mail.Inbox(dir, "lin-peer", false)
				if err != nil {
					t.Fatalf("Inbox: %v", err)
				}
				found := false
				for _, m := range inbox {
					if m.ID == resp.Message.ID {
						found = true
						if !m.Delivered {
							t.Fatalf("kind=%q: message %s not marked Delivered in store", kind, m.ID)
						}
					}
				}
				if !found {
					t.Fatalf("kind=%q: message %s missing from inbox", kind, resp.Message.ID)
				}
			})
		}
	})
}
