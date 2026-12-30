package station

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
)

// peerAlertServer builds a station server with a fixed clock for direct
// maybeNotifyPeerState unit tests.
func peerAlertServer(t *testing.T) (*Server, string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})
	return srv, dir, now
}

// peerAlertSnap builds a blocked fleet-peer snapshot addressed to parentLineage.
func peerAlertSnap(state, status, lineageID, parentLineage, addr string) BudgetSnapshot {
	return BudgetSnapshot{
		Address:       addr,
		Name:          "fl2-coder-1",
		Lineage:       lineageID,
		ParentLineage: parentLineage,
		Status:        status,
		State:         state,
	}
}

// peerAlertNotices reads the parent's mailbox and returns the unacked
// station notices appended for it.
func peerAlertNotices(t *testing.T, dir, parentLineage string) []mail.Message {
	t.Helper()
	msgs, err := mail.Inbox(dir, parentLineage, false)
	if err != nil {
		t.Fatalf("mail.Inbox(%s) error: %v", parentLineage, err)
	}
	return msgs
}

// TestPeerWakeNotice_LivePeerStampsPeerRef pins the ADR-0029 §1.3 additive
// field: a live blocked peer's wake notice carries PeerRef == respawn key,
// both decoded and on the wire as "peer_ref".
func TestPeerWakeNotice_LivePeerStampsPeerRef(t *testing.T) {
	t.Parallel()
	srv, dir, now := peerAlertServer(t)

	snap := peerAlertSnap("live", "blocked", "lin-live", "lin-orch", "tL1")
	key := respawnKey(snap.Lineage, snap.Address, snap.Name)
	if key != "lin-live" {
		t.Fatalf("respawnKey() = %q, want lineage key %q", key, "lin-live")
	}
	srv.maybeNotifyPeerState(snap, key, now)

	msgs := peerAlertNotices(t, dir, "lin-orch")
	if len(msgs) != 1 {
		t.Fatalf("live blocked peer notices = %d, want exactly 1 (got %+v)", len(msgs), msgs)
	}
	if msgs[0].PeerRef != key {
		t.Fatalf("notice PeerRef = %q, want key %q", msgs[0].PeerRef, key)
	}
	if msgs[0].Kind != systemNoticeKind {
		t.Fatalf("notice Kind = %q, want %q", msgs[0].Kind, systemNoticeKind)
	}
	if !strings.Contains(msgs[0].Body, "blocked") || !strings.Contains(msgs[0].Body, snap.Name) {
		t.Fatalf("notice Body = %q, want it to name the peer and state", msgs[0].Body)
	}

	// The wire record must carry the additive field name itself; a struct
	// rename without the json tag would otherwise pass the decoded check.
	raw, err := os.ReadFile(filepath.Join(dir, "mail", "lin-orch.jsonl"))
	if err != nil {
		t.Fatalf("read mailbox: %v", err)
	}
	lines := bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n"))
	if len(lines) != 1 {
		t.Fatalf("mailbox lines = %d, want 1", len(lines))
	}
	var wire map[string]any
	if err := json.Unmarshal(lines[0], &wire); err != nil {
		t.Fatalf("decode wire line: %v", err)
	}
	if wire["peer_ref"] != key {
		t.Fatalf("wire peer_ref = %v, want %q (full line: %s)", wire["peer_ref"], key, lines[0])
	}
}

// TestPeerWakeNotice_NonLiveStatesSuppress pins the ghost-alert guard: a
// blocked status on an explicitly non-live terminal (exited/closed/absent)
// must not enqueue a wake notice.
func TestPeerWakeNotice_NonLiveStatesSuppress(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"exited", "closed", "absent", "EXITED", " exited "} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			srv, dir, now := peerAlertServer(t)

			snap := peerAlertSnap(state, "blocked", "lin-"+strings.ToLower(strings.TrimSpace(state)), "lin-orch-"+strings.ToLower(strings.TrimSpace(state)), "tX1")
			key := respawnKey(snap.Lineage, snap.Address, snap.Name)
			srv.maybeNotifyPeerState(snap, key, now)

			if msgs := peerAlertNotices(t, dir, snap.ParentLineage); len(msgs) != 0 {
				t.Fatalf("state %q enqueued %d notice(s), want 0 (ghost alert): %+v", state, len(msgs), msgs)
			}
		})
	}
}

// TestPeerWakeNotice_UnknownStateDoesNotSuppress pins the fail-open half of
// the guard: only explicit non-live states suppress. Unknown and empty
// terminal state must still wake the parent for a blocked peer.
func TestPeerWakeNotice_UnknownStateDoesNotSuppress(t *testing.T) {
	t.Parallel()
	for i, state := range []string{"unknown", ""} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			srv, dir, now := peerAlertServer(t)

			lineageID := "lin-unk"
			parent := "lin-orch-unk"
			if i == 1 {
				lineageID = "lin-empty"
				parent = "lin-orch-empty"
			}
			snap := peerAlertSnap(state, "blocked", lineageID, parent, "tU1")
			key := respawnKey(snap.Lineage, snap.Address, snap.Name)
			srv.maybeNotifyPeerState(snap, key, now)

			msgs := peerAlertNotices(t, dir, parent)
			if len(msgs) != 1 {
				t.Fatalf("state %q notices = %d, want exactly 1 (false suppression): %+v", state, len(msgs), msgs)
			}
			if msgs[0].PeerRef != key {
				t.Fatalf("state %q notice PeerRef = %q, want %q", state, msgs[0].PeerRef, key)
			}
		})
	}
}

// TestPeerWakeNotice_RetiredAddressSuppresses pins the retired-address half
// of the guard: an address recorded as OldAddress in the lineage's cycle
// history is a dead generation and must not wake the parent, while a fresh
// address in the same lineage still does.
func TestPeerWakeNotice_RetiredAddressSuppresses(t *testing.T) {
	t.Parallel()
	srv, dir, now := peerAlertServer(t)

	if err := lineage.RecordCycle(dir, "lin-ret", lineage.CycleEntry{
		OldAddress: "tOld1",
		NewAddress: "tNew1",
		Reason:     "test cycle",
	}); err != nil {
		t.Fatalf("RecordCycle: %v", err)
	}

	// Retired address: suppressed even though status is blocked and the
	// terminal state still reads live.
	retired := peerAlertSnap("live", "blocked", "lin-ret", "lin-orch-ret", "tOld1")
	key := respawnKey(retired.Lineage, retired.Address, retired.Name)
	srv.maybeNotifyPeerState(retired, key, now)
	if msgs := peerAlertNotices(t, dir, "lin-orch-ret"); len(msgs) != 0 {
		t.Fatalf("retired-address peer enqueued %d notice(s), want 0: %+v", len(msgs), msgs)
	}

	// Replacement address in the same lineage: the wake must still fire.
	fresh := peerAlertSnap("live", "blocked", "lin-ret", "lin-orch-ret", "tNew1")
	srv.maybeNotifyPeerState(fresh, key, now)
	msgs := peerAlertNotices(t, dir, "lin-orch-ret")
	if len(msgs) != 1 {
		t.Fatalf("fresh-address peer notices = %d, want exactly 1: %+v", len(msgs), msgs)
	}
	if msgs[0].PeerRef != key {
		t.Fatalf("fresh-address notice PeerRef = %q, want %q", msgs[0].PeerRef, key)
	}

	// Unreadable lineage history fails open: the notice must still enqueue.
	if err := os.WriteFile(filepath.Join(dir, "lineage", "lin-broken.json"), []byte("{not json\n"), 0o600); err != nil {
		t.Fatalf("write corrupt lineage history: %v", err)
	}
	broken := peerAlertSnap("live", "blocked", "lin-broken", "lin-orch-broken", "tB1")
	bkey := respawnKey(broken.Lineage, broken.Address, broken.Name)
	srv.maybeNotifyPeerState(broken, bkey, now)
	if msgs := peerAlertNotices(t, dir, "lin-orch-broken"); len(msgs) != 1 {
		t.Fatalf("unreadable-history peer notices = %d, want exactly 1 (must fail open): %+v", len(msgs), msgs)
	}
}
