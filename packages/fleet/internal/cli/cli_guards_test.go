package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestMailSendCheckBodySize(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	rtDir := t.TempDir()
	mock := newMockHC()
	mock.getByID["tSender"] = `{"address":"tSender","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-sender"}}`
	mock.lsJSON = `{"terminals":[]}`

	body1025 := strings.Repeat("a", mail.DefaultMaxBodyLimit+1)

	t.Run("1025B without --allow-long exits 2 and stores nothing", func(t *testing.T) {
		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":  "tSender",
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": rtDir,
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"mail", "send", "lin-dst-refuse", body1025}, deps)
		if rc != 2 {
			t.Fatalf("mail send 1025B without --allow-long rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--allow-long") {
			t.Fatalf("stderr = %q, want substring %q", stderr.String(), "--allow-long")
		}
		msgs, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-dst-refuse", false)
		if err != nil {
			t.Fatalf("mail.Inbox: %v", err)
		}
		if len(msgs) != 0 {
			t.Fatalf("expected 0 stored messages, got %d", len(msgs))
		}
	})

	t.Run("1025B with --allow-long exits 0 and emits stderr warning", func(t *testing.T) {
		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID":  "tSender",
			"XDG_STATE_HOME":  stateHome,
			"XDG_RUNTIME_DIR": rtDir,
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"mail", "send", "lin-dst-allow", "--allow-long", body1025}, deps)
		if rc != 0 {
			t.Fatalf("mail send 1025B with --allow-long rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(strings.ToLower(stderr.String()), "warning") {
			t.Fatalf("stderr = %q, want warning", stderr.String())
		}
		msgs, err := mail.Inbox(config.StateDir(deps.Getenv), "lin-dst-allow", false)
		if err != nil {
			t.Fatalf("mail.Inbox: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("expected 1 stored message, got %d", len(msgs))
		}
	})
}

func TestBridgeWriteRefusesBoundCaller(t *testing.T) {
	t.Parallel()
	stateHome := t.TempDir()
	mock := newMockHC()
	mock.getByID["tBound"] = `{"address":"tBound","name":"fl1-worker-1","state":"live","die_with_parent":true,"labels":{"fleet":"1","fleet.lifecycle":"bound","fleet.lineage":"lin-bound"}}`
	mock.lsJSON = `{"terminals":[]}`

	deps, _, stderr := testDeps(mock, map[string]string{
		"HC_TERMINAL_ID": "tBound",
		"XDG_STATE_HOME": stateHome,
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{"bridge", "write", "--lineage", "lin-bound", "hello bridge"}, deps)
	if rc != 2 {
		t.Fatalf("bridge write by bound caller rc=%d, want 2 (stderr=%q)", rc, stderr.String())
	}
	errText := stderr.String()
	if !strings.Contains(errText, "fleet report") || !strings.Contains(errText, "fleet mail") {
		t.Fatalf("stderr = %q, want guidance referencing 'fleet report' and 'fleet mail'", errText)
	}
	bridgeDir := filepath.Join(config.StateDir(deps.Getenv), "bridge")
	if entries, err := os.ReadDir(bridgeDir); err == nil && len(entries) != 0 {
		t.Fatalf("expected no bridge files written, found %v", entries)
	}
}
