package mail

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestPath(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	tests := []struct {
		name      string
		stateDir  string
		lineageID string
		want      string
		wantErr   bool
	}{
		{
			name:      "valid lineage",
			stateDir:  stateDir,
			lineageID: "fl1-coder-1",
			want:      filepath.Join(stateDir, "mail", "fl1-coder-1.jsonl"),
		},
		{
			name:      "empty state dir rejected",
			stateDir:  "",
			lineageID: "fl1-coder-1",
			wantErr:   true,
		},
		{
			name:      "empty lineage rejected",
			stateDir:  stateDir,
			lineageID: "",
			wantErr:   true,
		},
		{
			name:      "path traversal rejected",
			stateDir:  stateDir,
			lineageID: "../escape",
			wantErr:   true,
		},
		{
			name:      "nested slash rejected",
			stateDir:  stateDir,
			lineageID: "a/b",
			wantErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Path(tc.stateDir, tc.lineageID)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Path(%q, %q) = %q, want error", tc.stateDir, tc.lineageID, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Path(%q, %q) unexpected error: %v", tc.stateDir, tc.lineageID, err)
			}
			if got != tc.want {
				t.Fatalf("Path(%q, %q) = %q, want %q", tc.stateDir, tc.lineageID, got, tc.want)
			}
		})
	}
}

func TestInbox_MissingReturnsEmpty(t *testing.T) {
	t.Parallel()
	msgs, err := Inbox(t.TempDir(), "lin-missing", false)
	if err != nil {
		t.Fatalf("Inbox() unexpected error: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("Inbox() len = %d, want 0", len(msgs))
	}
}

func TestAppendInboxDeliverAck_RoundTrip(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	lineageID := "lin-alpha"

	m1, err := Append(stateDir, lineageID, Message{
		From: "w1",
		To:   lineageID,
		Body: "first message",
	})
	if err != nil {
		t.Fatalf("Append(m1) error: %v", err)
	}
	if m1.ID == "" {
		t.Fatalf("expected auto-assigned ID")
	}
	if m1.CreatedAt == "" {
		t.Fatalf("expected auto-assigned CreatedAt")
	}
	if m1.Delivered || m1.Acked {
		t.Fatalf("expected new message undelivered and unacked, got %+v", m1)
	}

	m2, err := Append(stateDir, lineageID, Message{
		ID:        "custom-2",
		From:      "w2",
		To:        lineageID,
		Body:      "second message",
		CreatedAt: "2026-12-23T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("Append(m2) error: %v", err)
	}
	if m2.ID != "custom-2" || m2.CreatedAt != "2026-12-23T00:00:00Z" {
		t.Fatalf("explicit ID/CreatedAt not preserved: %+v", m2)
	}

	if err := MarkDelivered(stateDir, lineageID, m1.ID); err != nil {
		t.Fatalf("MarkDelivered(m1) error: %v", err)
	}
	all, err := Inbox(stateDir, lineageID, false)
	if err != nil {
		t.Fatalf("Inbox(all) error: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("Inbox(all) len = %d, want 2", len(all))
	}
	if !all[0].Delivered || all[0].Acked {
		t.Fatalf("m1 state = %+v, want delivered=true acked=false", all[0])
	}
	if all[1].Delivered || all[1].Acked {
		t.Fatalf("m2 state = %+v, want delivered=false acked=false", all[1])
	}

	if err := Ack(stateDir, lineageID, m1.ID); err != nil {
		t.Fatalf("Ack(m1) error: %v", err)
	}
	unread, err := Inbox(stateDir, lineageID, true)
	if err != nil {
		t.Fatalf("Inbox(unread) error: %v", err)
	}
	if len(unread) != 1 || unread[0].ID != m2.ID {
		t.Fatalf("Inbox(unread) = %+v, want [%s]", unread, m2.ID)
	}

	allAfter, err := Inbox(stateDir, lineageID, false)
	if err != nil {
		t.Fatalf("Inbox(allAfter) error: %v", err)
	}
	if !allAfter[0].Acked || !allAfter[0].Delivered {
		t.Fatalf("m1 after Ack = %+v, want delivered=true acked=true", allAfter[0])
	}
}

func TestAckAndMarkDelivered_Errors(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	_, err := Append(stateDir, "lin-err", Message{ID: "exists", From: "a", To: "lin-err", Body: "hi"})
	if err != nil {
		t.Fatalf("Append() error: %v", err)
	}

	tests := []struct {
		name string
		fn   func() error
		want error
	}{
		{
			name: "ack missing id",
			fn:   func() error { return Ack(stateDir, "lin-err", "missing") },
			want: ErrNotFound,
		},
		{
			name: "ack empty id",
			fn:   func() error { return Ack(stateDir, "lin-err", "   ") },
			want: ErrNotFound,
		},
		{
			name: "deliver missing id",
			fn:   func() error { return MarkDelivered(stateDir, "lin-err", "nope") },
			want: ErrNotFound,
		},
		{
			name: "ack traversal lineage",
			fn:   func() error { return Ack(stateDir, "../bad", "exists") },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.fn()
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAppend_ConcurrentSafety(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	const count = 20

	var wg sync.WaitGroup
	errCh := make(chan error, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Append(stateDir, "lin-concurrent", Message{
				From: "sender",
				To:   "lin-concurrent",
				Body: "payload",
			})
			if err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Append error: %v", err)
	}

	msgs, err := Inbox(stateDir, "lin-concurrent", false)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(msgs) != count {
		t.Fatalf("Inbox() len = %d, want %d", len(msgs), count)
	}
}
