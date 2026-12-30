// ADR-0029 P0-2 station-side inbox limit: GET /mail/inbox understands the
// additive `limit` query parameter, and Client.InboxWithLimit sends it
// without altering the Client.Inbox signature.
package station

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func seedInboxMessages(t *testing.T, stateDir string, n int) []mail.Message {
	t.Helper()
	out := make([]mail.Message, 0, n)
	for i := 0; i < n; i++ {
		m, err := mail.Append(stateDir, "lin-limit", mail.Message{
			From: "orch",
			To:   "lin-limit",
			Body: fmt.Sprintf("message %02d", i),
		})
		if err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
		out = append(out, m)
	}
	return out
}

func TestHandleMailInbox_LimitParam(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	seeded := seedInboxMessages(t, stateDir, 5)

	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   stateDir,
		HC:         hc.New(&fakeRunner{}),
	})

	get := func(t *testing.T, query string) InboxResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/mail/inbox?lineage=lin-limit"+query, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %q status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var resp InboxResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
		}
		return resp
	}

	t.Run("no limit returns every message", func(t *testing.T) {
		t.Parallel()
		resp := get(t, "")
		if len(resp.Messages) != 5 {
			t.Fatalf("messages = %d, want 5", len(resp.Messages))
		}
	})

	t.Run("limit slices the oldest prefix", func(t *testing.T) {
		t.Parallel()
		resp := get(t, "&limit=2")
		if len(resp.Messages) != 2 {
			t.Fatalf("messages = %d, want 2", len(resp.Messages))
		}
		if resp.Messages[0].ID != seeded[0].ID || resp.Messages[1].ID != seeded[1].ID {
			t.Fatalf("limit kept %v/%v, want the oldest two %v/%v",
				resp.Messages[0].ID, resp.Messages[1].ID, seeded[0].ID, seeded[1].ID)
		}
	})

	t.Run("limit larger than the mailbox is a no-op", func(t *testing.T) {
		t.Parallel()
		resp := get(t, "&limit=50")
		if len(resp.Messages) != 5 {
			t.Fatalf("messages = %d, want 5", len(resp.Messages))
		}
	})

	t.Run("unread plus limit composes", func(t *testing.T) {
		t.Parallel()
		if err := mail.Ack(stateDir, "lin-limit", seeded[0].ID); err != nil {
			t.Fatalf("ack: %v", err)
		}
		resp := get(t, "&unread=1&limit=2")
		if len(resp.Messages) != 2 {
			t.Fatalf("messages = %d, want 2 unread", len(resp.Messages))
		}
		for _, m := range resp.Messages {
			if m.Acked {
				t.Fatalf("acked message %s returned in unread view", m.ID)
			}
		}
	})

	t.Run("invalid limit is a 400", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"&limit=-1", "&limit=abc"} {
			req := httptest.NewRequest(http.MethodGet, "/mail/inbox?lineage=lin-limit"+bad, nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("limit %q status=%d, want 400", bad, rec.Code)
			}
		}
	})
}

func TestClientInboxWithLimit_SendsLimitParam(t *testing.T) {
	t.Parallel()
	seen := ""
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schema_version":` + strconv.Itoa(SchemaVersion) + `,"lineage":"lin-x","messages":[]}`))
	})}
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(func() { _ = s.Close(); _ = ln.Close() })
	c := NewClient(sock)

	if _, err := c.InboxWithLimit(context.Background(), "lin-x", true, 7); err != nil {
		t.Fatalf("InboxWithLimit: %v", err)
	}
	if !containsParam(seen, "limit=7") || !containsParam(seen, "unread=1") {
		t.Fatalf("query = %q, want limit=7 and unread=1", seen)
	}
	if _, err := c.InboxWithLimit(context.Background(), "lin-x", false, 0); err != nil {
		t.Fatalf("InboxWithLimit(0): %v", err)
	}
	if containsParam(seen, "limit=") {
		t.Fatalf("query = %q, want no limit param when unbounded", seen)
	}
}

func containsParam(query, want string) bool {
	for _, part := range splitQuery(query) {
		if part == want {
			return true
		}
	}
	return false
}

func splitQuery(query string) []string {
	if query == "" {
		return nil
	}
	out := []string{}
	start := 0
	for i := 0; i <= len(query); i++ {
		if i == len(query) || query[i] == '&' {
			out = append(out, query[start:i])
			start = i + 1
		}
	}
	return out
}
