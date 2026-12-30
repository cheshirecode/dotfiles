package mail

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCoalesceWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		kind string
		want time.Duration
	}{
		{name: "ask", kind: "ask", want: 250 * time.Millisecond},
		{name: "ask uppercase and whitespace", kind: "  ASK ", want: 250 * time.Millisecond},
		{name: "blocked", kind: "blocked", want: 250 * time.Millisecond},
		{name: "blocked mixed case", kind: "Blocked", want: 250 * time.Millisecond},
		{name: "status burst", kind: "status", want: 2500 * time.Millisecond},
		{name: "done burst", kind: "done", want: 2500 * time.Millisecond},
		{name: "progress burst", kind: "progress", want: 2500 * time.Millisecond},
		{name: "system burst", kind: "system", want: 2500 * time.Millisecond},
		{name: "note burst", kind: "note", want: 2500 * time.Millisecond},
		{name: "answer burst", kind: "answer", want: 2500 * time.Millisecond},
		{name: "empty defaults to burst", kind: "", want: 2500 * time.Millisecond},
		{name: "unknown defaults to burst", kind: "other", want: 2500 * time.Millisecond},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := CoalesceWindow(tc.kind); got != tc.want {
				t.Fatalf("CoalesceWindow(%q) = %v, want %v", tc.kind, got, tc.want)
			}
		})
	}
}

func TestFormatDigest(t *testing.T) {
	t.Parallel()

	t.Run("empty returns empty string", func(t *testing.T) {
		t.Parallel()
		if got := FormatDigest(nil); got != "" {
			t.Fatalf("FormatDigest(nil) = %q, want empty", got)
		}
		if got := FormatDigest([]Message{}); got != "" {
			t.Fatalf("FormatDigest([]) = %q, want empty", got)
		}
	})

	t.Run("collapses 20 messages into bounded digest", func(t *testing.T) {
		t.Parallel()
		msgs := make([]Message, 0, 20)
		for i := 0; i < 12; i++ {
			msgs = append(msgs, Message{
				ID:   fmt.Sprintf("s-%d", i),
				From: "worker-a",
				Kind: "status",
				Body: "working on step 2 with lots of progress detail to test truncation " + strings.Repeat("x", 150),
			})
		}
		for i := 0; i < 5; i++ {
			msgs = append(msgs, Message{
				ID:   fmt.Sprintf("d-%d", i),
				From: "worker-b",
				Kind: "done",
				Body: fmt.Sprintf("task %d completed successfully", i),
			})
		}
		for i := 0; i < 3; i++ {
			msgs = append(msgs, Message{
				ID:   fmt.Sprintf("a-%d", i),
				From: "worker-c",
				Kind: "ask",
				Body: fmt.Sprintf("need decision %d\non next step", i),
			})
		}

		got := FormatDigest(msgs)
		if len(got) > MaxDigestBytes {
			t.Fatalf("FormatDigest length = %d, want <= %d:\n%s", len(got), MaxDigestBytes, got)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("FormatDigest returned invalid UTF-8: %q", got)
		}
		for _, want := range []string{
			"20 unread",
			"12 status",
			"5 done",
			"3 ask",
			"worker-a",
			"worker-b",
			"worker-c",
			"fleet mail inbox --unread --text",
			"(x12)",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("FormatDigest missing %q in:\n%s", want, got)
			}
		}
		// At most 5 preview lines after the header.
		if lines := strings.Split(got, "\n"); len(lines) > 6 {
			t.Fatalf("FormatDigest produced %d lines (header + >5 previews):\n%s", len(lines), got)
		}
	})

	t.Run("many long senders and multibyte bodies remain bounded and valid UTF-8", func(t *testing.T) {
		t.Parallel()
		msgs := make([]Message, 0, 20)
		for i := 0; i < 20; i++ {
			msgs = append(msgs, Message{
				ID:   fmt.Sprintf("m-%d", i),
				From: fmt.Sprintf("very-long-sender-name-%02d-%s", i, strings.Repeat("z", 80)),
				Kind: "status",
				Body: strings.Repeat("日本語テスト", 60),
			})
		}

		got := FormatDigest(msgs)
		if len(got) > MaxDigestBytes {
			t.Fatalf("FormatDigest length = %d, want <= %d", len(got), MaxDigestBytes)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("FormatDigest returned invalid UTF-8")
		}
		if !strings.Contains(got, "fleet mail inbox --unread --text") {
			t.Fatalf("FormatDigest missing inbox pointer in:\n%s", got)
		}
		if !strings.Contains(got, "+15 more") {
			t.Fatalf("FormatDigest missing collapsed sender count in:\n%s", got)
		}
	})
}

func TestAutoAckStalePeers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	maxAge := 10 * time.Minute
	staleTS := now.Add(-15 * time.Minute).Format(time.RFC3339)
	recentTS := now.Add(-2 * time.Minute).Format(time.RFC3339)

	t.Run("missing mailbox is safe no-op", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		n, err := AutoAckStalePeers(stateDir, "lin-missing", map[string]bool{}, maxAge, now)
		if err != nil {
			t.Fatalf("AutoAckStalePeers() error: %v", err)
		}
		if n != 0 {
			t.Fatalf("AutoAckStalePeers() = %d, want 0", n)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "mail")); !os.IsNotExist(err) {
			t.Fatalf("expected mail dir not to be created on missing mailbox, stat err = %v", err)
		}
	})

	t.Run("empty mailbox is safe no-op", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		mboxPath, err := Path(stateDir, "lin-empty")
		if err != nil {
			t.Fatalf("Path() error: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(mboxPath), 0o700); err != nil {
			t.Fatalf("MkdirAll() error: %v", err)
		}
		if err := os.WriteFile(mboxPath, nil, 0o600); err != nil {
			t.Fatalf("WriteFile() error: %v", err)
		}
		n, err := AutoAckStalePeers(stateDir, "lin-empty", map[string]bool{}, maxAge, now)
		if err != nil {
			t.Fatalf("AutoAckStalePeers() error: %v", err)
		}
		if n != 0 {
			t.Fatalf("AutoAckStalePeers() = %d, want 0", n)
		}
	})

	t.Run("acks only stale closed-peer non-ask unread mail", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		lineageID := "lin-orch"

		seed := []Message{
			{ID: "stale-dead-status", From: "dead-peer", To: lineageID, Kind: "status", Body: "old status", CreatedAt: staleTS},
			{ID: "stale-dead-done", From: "dead-peer", To: lineageID, Kind: "done", Body: "old done", CreatedAt: staleTS},
			{ID: "stale-dead-ask", From: "dead-peer", To: lineageID, Kind: "ask", Body: "must never auto-ack", CreatedAt: staleTS},
			{ID: "stale-live-status", From: "live-peer", To: lineageID, Kind: "status", Body: "still live", CreatedAt: staleTS},
			{ID: "recent-dead-status", From: "dead-peer", To: lineageID, Kind: "status", Body: "too recent", CreatedAt: recentTS},
			{ID: "already-acked", From: "dead-peer", To: lineageID, Kind: "status", Body: "already done", CreatedAt: staleTS, Acked: true},
			{ID: "bad-ts", From: "dead-peer", To: lineageID, Kind: "status", Body: "bad timestamp", CreatedAt: "not-rfc3339"},
		}
		for _, m := range seed {
			if _, err := Append(stateDir, lineageID, m); err != nil {
				t.Fatalf("Append(%s) error: %v", m.ID, err)
			}
		}

		livePeers := map[string]bool{"live-peer": true}
		got, err := AutoAckStalePeers(stateDir, lineageID, livePeers, maxAge, now)
		if err != nil {
			t.Fatalf("AutoAckStalePeers() error: %v", err)
		}
		if got != 2 {
			t.Fatalf("AutoAckStalePeers() = %d, want 2", got)
		}

		msgs, err := Inbox(stateDir, lineageID, false)
		if err != nil {
			t.Fatalf("Inbox() error: %v", err)
		}
		wantAcked := map[string]bool{
			"stale-dead-status":  true,
			"stale-dead-done":    true,
			"stale-dead-ask":     false,
			"stale-live-status":  false,
			"recent-dead-status": false,
			"already-acked":      true,
			"bad-ts":             false,
		}
		for _, m := range msgs {
			want, ok := wantAcked[m.ID]
			if !ok {
				t.Fatalf("unexpected message %q", m.ID)
			}
			if m.Acked != want {
				t.Fatalf("message %q Acked = %v, want %v", m.ID, m.Acked, want)
			}
		}
	})

	t.Run("invalid lineage returns error", func(t *testing.T) {
		t.Parallel()
		if _, err := AutoAckStalePeers(t.TempDir(), "../escape", nil, maxAge, now); err == nil {
			t.Fatalf("expected error for invalid lineage")
		}
	})
}
