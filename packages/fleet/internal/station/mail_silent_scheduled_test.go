package station

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestFlushDueMailToStatusSilentManagedTerminal(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	due := now.Add(time.Second)
	runner := &fakeRunner{failGet: map[string]bool{"t4": true}}
	for _, target := range []struct {
		addr, state, status, harness string
	}{
		{"t1", "live", "", "opencode"},
		{"t2", "live", "working", "opencode"},
		{"t3", "live", "", "custom"},
		{"t4", "live", "", "opencode"},
		{"t5", "exited", "", "opencode"},
	} {
		runner.terms = append(runner.terms, hc.Terminal{
			Address: target.addr, State: target.state, Status: &hc.Status{State: target.status},
			Labels: map[string]string{"fleet": "1", "fleet.harness": target.harness, "fleet.lineage": target.addr},
		})
		if _, err := mail.Append(dir, target.addr, mail.Message{To: target.addr, Kind: "status", Body: "scheduled", DeliverAt: &due}); err != nil {
			t.Fatal(err)
		}
	}
	unscheduled, err := mail.Append(dir, "t1", mail.Message{To: "t1", Kind: "status", Body: "unscheduled"})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ServerConfig{HC: hc.New(runner), StateDir: dir, Options: ServerOptions{Now: func() time.Time { return now }}})
	if err := srv.FlushPending(context.Background()); err != nil || len(runner.sentMessages()) != 0 {
		t.Fatalf("sent before due: %+v, error %v", runner.sentMessages(), err)
	}
	now = due
	runner.sendErr = errors.New("Core could not send")
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	runner.sendErr = nil
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	sent := runner.sentMessages()
	if len(sent) != 1 || sent[0][0] != "t1" || !strings.Contains(sent[0][1], "scheduled") || strings.Contains(sent[0][1], unscheduled.ID) {
		t.Fatalf("due flush sent %+v, want only scheduled mail to the live status-silent managed peer", sent)
	}
}
