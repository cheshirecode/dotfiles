package station

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

type delayedMailCore struct {
	*fakeRunner
	pasted chan struct{}
	ack    chan struct{}
}

func (c delayedMailCore) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	out, stderr, code, err := c.fakeRunner.Run(ctx, dir, args...)
	if args[0] == "send" && c.pasted != nil {
		close(c.pasted)
		select {
		case <-ctx.Done():
			return nil, nil, 1, ctx.Err()
		case <-c.ack:
			if ctx.Err() != nil {
				return nil, nil, 1, ctx.Err()
			}
		}
	}
	return out, stderr, code, err
}

func TestMailClientCancelsAfterPasteBeforeCoreAcknowledges(t *testing.T) {
	dir := t.TempDir()
	base := &fakeRunner{terms: []hc.Terminal{{
		Address: "t1", State: "live", Status: &hc.Status{State: "idle"},
		Labels: map[string]string{"fleet": "1", "fleet.lineage": "worker"},
	}}}
	core := delayedMailCore{fakeRunner: base, pasted: make(chan struct{}), ack: make(chan struct{})}
	srv := NewServer(ServerConfig{HC: hc.New(core), StateDir: dir})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mail/send",
			strings.NewReader(`{"to":"worker","kind":"status","body":"probe"}`))
		srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-core.pasted:
	case <-time.After(3 * time.Second):
		t.Fatal("Core did not paste the notice")
	}
	cancel()
	close(core.ack)
	<-done

	restarted := NewServer(ServerConfig{HC: hc.New(base), StateDir: dir})
	if err := restarted.FlushPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	msgs, err := mail.Inbox(dir, "worker", false)
	if err != nil || len(msgs) != 1 || !msgs[0].Delivered {
		t.Fatalf("persisted delivery = %+v, error %v", msgs, err)
	}
	sent := base.sentMessages()
	if len(sent) != 1 || !strings.Contains(sent[0][1], msgs[0].ID) {
		t.Fatalf("after reload Core pasted %+v, want one notice for %s", sent, msgs[0].ID)
	}
}
