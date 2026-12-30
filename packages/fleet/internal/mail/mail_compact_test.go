// ADR-0029 P0-2 compaction tests: active-mailbox rotation into the monthly
// archive, the Ack-time opportunistic trigger, and archive-aware pruning.
// Each test isolates state in t.TempDir() so no .local/ artifacts leak.
package mail

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// compactNow is the fixed clock every compaction test keys on; message
// timestamps are written relative to it.
var compactNow = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func seedMessage(id, from string, age time.Duration, acked bool, bodyFill int) Message {
	return Message{
		ID:        id,
		From:      from,
		To:        "lin-w2",
		Body:      strings.Repeat("x", bodyFill),
		CreatedAt: compactNow.Add(-age).UTC().Format(time.RFC3339),
		Delivered: acked,
		Acked:     acked,
	}
}

func seedMailbox(t *testing.T, stateDir, lineageID string, msgs []Message) {
	t.Helper()
	for _, m := range msgs {
		if _, err := Append(stateDir, lineageID, m); err != nil {
			t.Fatalf("seed %s: %v", m.ID, err)
		}
	}
}

func mailboxPath(t *testing.T, stateDir, lineageID string) string {
	t.Helper()
	p, err := Path(stateDir, lineageID)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	return p
}

func mailboxSize(t *testing.T, stateDir, lineageID string) int64 {
	t.Helper()
	info, err := os.Stat(mailboxPath(t, stateDir, lineageID))
	if err != nil {
		t.Fatalf("stat mailbox: %v", err)
	}
	return info.Size()
}

func archiveFiles(t *testing.T, stateDir string) []string {
	t.Helper()
	dir := filepath.Join(stateDir, "mail", ArchiveDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func readArchiveIDs(t *testing.T, path string) []string {
	t.Helper()
	msgs, err := readAll(path)
	if err != nil {
		t.Fatalf("read archive %s: %v", path, err)
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

// TestCompactMailbox_AgeTriggerRotatesOnlyOldAcked proves the age edge: with
// the file under the 4 KiB ratio trigger, only acked messages older than
// maxAge rotate; recent acked and every unread message stay.
func TestCompactMailbox_AgeTriggerRotatesOnlyOldAcked(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var msgs []Message
	oldAckedIDs := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("m-old-%02d", i)
		oldAckedIDs = append(oldAckedIDs, id)
		msgs = append(msgs, seedMessage(id, "orch", 30*time.Hour, true, 20))
	}
	for i := 0; i < 3; i++ {
		msgs = append(msgs, seedMessage(fmt.Sprintf("m-recent-%02d", i), "orch", time.Hour, true, 20))
	}
	unreadIDs := []string{"m-unread-0", "m-unread-1"}
	for _, id := range unreadIDs {
		msgs = append(msgs, seedMessage(id, "orch", 48*time.Hour, false, 20))
	}
	seedMailbox(t, stateDir, "lin-w2", msgs)

	// Keep total size below the 4 KiB ratio trigger so the age rule alone
	// decides (one mutation, one assertion shape per trigger).
	if got := mailboxSize(t, stateDir, "lin-w2"); got >= 4096 {
		t.Fatalf("fixture: mailbox is %dB, want < 4096 so only the age trigger fires", got)
	}

	n, err := CompactMailbox(stateDir, "lin-w2", DefaultCompactAge, DefaultCompactBytes, compactNow)
	if err != nil {
		t.Fatalf("CompactMailbox: %v", err)
	}
	if n != 12 {
		t.Fatalf("compacted = %d, want 12 (old acked only)", n)
	}

	// Active mailbox keeps the 3 recent acked + 2 unread, never the old ones.
	active, err := Inbox(stateDir, "lin-w2", false)
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	gotIDs := map[string]bool{}
	for _, m := range active {
		gotIDs[m.ID] = true
	}
	if len(active) != 5 {
		t.Fatalf("active count = %d, want 5 (3 recent acked + 2 unread)", len(active))
	}
	for _, id := range append([]string{"m-recent-00", "m-recent-01", "m-recent-02"}, unreadIDs...) {
		if !gotIDs[id] {
			t.Fatalf("active mailbox lost %s (unread must never rotate)", id)
		}
	}
	for _, id := range oldAckedIDs {
		if gotIDs[id] {
			t.Fatalf("old acked %s still in active mailbox", id)
		}
	}

	// Archive holds exactly the old acked IDs under the right month file.
	files := archiveFiles(t, stateDir)
	if len(files) != 1 {
		t.Fatalf("archive files = %v, want exactly one month file", files)
	}
	if base := filepath.Base(files[0]); !strings.HasPrefix(base, "lin-w2-") || !strings.HasSuffix(base, ".jsonl") {
		t.Fatalf("archive name = %q, want lin-w2-<YYYY-MM>.jsonl", base)
	}
	archived := readArchiveIDs(t, files[0])
	if len(archived) != len(oldAckedIDs) {
		t.Fatalf("archive count = %d, want %d", len(archived), len(oldAckedIDs))
	}
	archSet := map[string]bool{}
	for _, id := range archived {
		archSet[id] = true
	}
	for _, id := range oldAckedIDs {
		if !archSet[id] {
			t.Fatalf("archive missing %s (got %v)", id, archived)
		}
	}
}

// TestCompactMailbox_RatioTriggerRotatesAckedWhenLarge proves the size+ratio
// edge: a mailbox over 4 KiB with more than half its rows acked rotates ALL
// acked rows (even fresh ones) but never the unread rows, and drives the
// active mailbox back under the target.
func TestCompactMailbox_RatioTriggerRotatesAckedWhenLarge(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var msgs []Message
	ackedIDs := make([]string, 0, 15)
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("m-old-%02d", i)
		ackedIDs = append(ackedIDs, id)
		msgs = append(msgs, seedMessage(id, "orch", 30*time.Hour, true, 250))
	}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("m-recent-%02d", i)
		ackedIDs = append(ackedIDs, id)
		msgs = append(msgs, seedMessage(id, "orch", time.Hour, true, 250))
	}
	unreadIDs := []string{"m-unread-0", "m-unread-1"}
	for _, id := range unreadIDs {
		msgs = append(msgs, seedMessage(id, "orch", 48*time.Hour, false, 250))
	}
	seedMailbox(t, stateDir, "lin-w2", msgs)

	if got := mailboxSize(t, stateDir, "lin-w2"); got <= 4096 {
		t.Fatalf("fixture: mailbox is %dB, want > 4096 so the ratio trigger fires", got)
	}

	n, err := CompactMailbox(stateDir, "lin-w2", DefaultCompactAge, DefaultCompactBytes, compactNow)
	if err != nil {
		t.Fatalf("CompactMailbox: %v", err)
	}
	if n != 15 {
		t.Fatalf("compacted = %d, want 15 (acked ratio > 50%% over 4 KiB rotates all acked)", n)
	}
	if got := mailboxSize(t, stateDir, "lin-w2"); got >= 4096 {
		t.Fatalf("active mailbox still %dB after compaction, want < 4096", got)
	}
	active, err := Inbox(stateDir, "lin-w2", false)
	if err != nil {
		t.Fatalf("Inbox: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("active count = %d, want 2 (unread only)", len(active))
	}
	for _, m := range active {
		if m.Acked {
			t.Fatalf("acked %s survived compaction; unread must be the only survivors", m.ID)
		}
	}
	files := archiveFiles(t, stateDir)
	if len(files) == 0 {
		t.Fatalf("no archive file created")
	}
	total := 0
	for _, f := range files {
		total += len(readArchiveIDs(t, f))
	}
	if total != 15 {
		t.Fatalf("archive total = %d, want 15", total)
	}
}

// TestCompactMailbox_ZeroWritesOnCleanMailbox pins the zero-write guarantees:
// a missing mailbox and an all-unread mailbox compact nothing and create no
// archive directory.
func TestCompactMailbox_ZeroWritesOnCleanMailbox(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	n, err := CompactMailbox(stateDir, "lin-absent", DefaultCompactAge, DefaultCompactBytes, compactNow)
	if err != nil || n != 0 {
		t.Fatalf("missing mailbox: got (%d, %v), want (0, nil)", n, err)
	}

	seedMailbox(t, stateDir, "lin-fresh", []Message{
		seedMessage("m-u1", "orch", 48*time.Hour, false, 20),
		seedMessage("m-u2", "orch", 2*time.Hour, false, 20),
	})
	n, err = CompactMailbox(stateDir, "lin-fresh", DefaultCompactAge, DefaultCompactBytes, compactNow)
	if err != nil || n != 0 {
		t.Fatalf("all-unread mailbox: got (%d, %v), want (0, nil)", n, err)
	}
	if files := archiveFiles(t, stateDir); len(files) != 0 {
		t.Fatalf("clean compaction created archive files %v, want none", files)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "mail", ArchiveDirName)); !os.IsNotExist(err) {
		t.Fatalf("archive dir created on clean mailbox, want absent (err=%v)", err)
	}
}

// TestCompactAll_MultipleMailboxes proves CompactAll walks every active
// mailbox and sums the archived counts.
func TestCompactAll_MultipleMailboxes(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	seedMailbox(t, stateDir, "lin-a", []Message{
		seedMessage("a-1", "orch", 30*time.Hour, true, 20),
		seedMessage("a-2", "orch", 30*time.Hour, true, 20),
		seedMessage("a-live", "orch", time.Hour, false, 20),
	})
	seedMailbox(t, stateDir, "lin-b", []Message{
		seedMessage("b-1", "orch", 30*time.Hour, true, 20),
	})

	n, err := CompactAll(stateDir, DefaultCompactAge, DefaultCompactBytes, compactNow)
	if err != nil {
		t.Fatalf("CompactAll: %v", err)
	}
	if n != 3 {
		t.Fatalf("CompactAll = %d, want 3 (2 from lin-a + 1 from lin-b)", n)
	}
	if got := len(archiveFiles(t, stateDir)); got != 2 {
		t.Fatalf("archive files = %d, want one per lineage", got)
	}
}

// TestAck_OpportunisticCompactAboveThreshold proves the Ack-time trigger: a
// mailbox over the threshold is compacted right after the ack lands, dropping
// the active file under the target; a mailbox under the threshold stays
// untouched, and FLEET_MAIL_COMPACT_BYTES overrides the threshold.
func TestAck_OpportunisticCompactAboveThreshold(t *testing.T) {
	t.Run("over threshold compacts after ack", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		var msgs []Message
		for i := 0; i < 14; i++ {
			msgs = append(msgs, seedMessage(fmt.Sprintf("m-ack-%02d", i), "orch", 30*time.Hour, true, 250))
		}
		msgs = append(msgs, seedMessage("m-unread", "orch", time.Hour, false, 250))
		seedMailbox(t, stateDir, "lin-w2", msgs)
		if got := mailboxSize(t, stateDir, "lin-w2"); got <= 4096 {
			t.Fatalf("fixture: mailbox is %dB, want > 4096", got)
		}

		if err := Ack(stateDir, "lin-w2", "m-unread"); err != nil {
			t.Fatalf("Ack: %v", err)
		}
		if got := mailboxSize(t, stateDir, "lin-w2"); got >= 4096 {
			t.Fatalf("active mailbox still %dB after ack, want < 4096 (opportunistic compaction)", got)
		}
		files := archiveFiles(t, stateDir)
		if len(files) == 0 {
			t.Fatalf("no archive file created by opportunistic compaction")
		}
		total := 0
		justAckedArchived := false
		for _, f := range files {
			ids := readArchiveIDs(t, f)
			total += len(ids)
			for _, id := range ids {
				if id == "m-unread" {
					justAckedArchived = true
				}
			}
		}
		// After the ack the file holds 15 acked of 15 rows (ratio 100% over
		// 4 KiB), so every acked row rotates — including the just-acked one.
		if total != 15 {
			t.Fatalf("archived %d, want 15", total)
		}
		if !justAckedArchived {
			t.Fatalf("just-acked message not archived with the rest of the acked set")
		}
	})

	t.Run("under threshold leaves mailbox untouched", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		seedMailbox(t, stateDir, "lin-small", []Message{
			seedMessage("s-1", "orch", 30*time.Hour, true, 20),
			seedMessage("s-2", "orch", 30*time.Hour, true, 20),
			seedMessage("s-3", "orch", time.Hour, false, 20),
		})
		if err := Ack(stateDir, "lin-small", "s-3"); err != nil {
			t.Fatalf("Ack: %v", err)
		}
		// The ack itself rewrites the file (bools flip), but the mailbox
		// stays well under the threshold and no archive appears.
		if after := mailboxSize(t, stateDir, "lin-small"); after >= 4096 {
			t.Fatalf("under-threshold mailbox grew to %dB, want < 4096 with no compaction", after)
		}
		if files := archiveFiles(t, stateDir); len(files) != 0 {
			t.Fatalf("under-threshold ack created archive files %v, want none", files)
		}
		active, err := Inbox(stateDir, "lin-small", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(active) != 3 {
			t.Fatalf("active count = %d, want 3 (nothing compacted)", len(active))
		}
	})

	t.Run("FLEET_MAIL_COMPACT_BYTES override applies", func(t *testing.T) {
		t.Setenv(CompactionThresholdEnv, "200")
		stateDir := t.TempDir()
		seedMailbox(t, stateDir, "lin-tiny", []Message{
			seedMessage("t-1", "orch", 30*time.Hour, true, 80),
			seedMessage("t-2", "orch", 30*time.Hour, true, 80),
			seedMessage("t-3", "orch", time.Hour, false, 80),
		})
		if got := mailboxSize(t, stateDir, "lin-tiny"); got <= 200 {
			t.Fatalf("fixture: mailbox is %dB, want > 200", got)
		}
		if err := Ack(stateDir, "lin-tiny", "t-3"); err != nil {
			t.Fatalf("Ack: %v", err)
		}
		if got := mailboxSize(t, stateDir, "lin-tiny"); got >= 200 {
			t.Fatalf("active mailbox still %dB, want < 200 after compact-threshold override", got)
		}
	})

	t.Run("invalid override falls back to the default", func(t *testing.T) {
		t.Setenv(CompactionThresholdEnv, "bogus")
		if got := compactThresholdBytes(func(string) string { return "bogus" }); got != DefaultCompactBytes {
			t.Fatalf("compactThresholdBytes(bogus) = %d, want default %d", got, DefaultCompactBytes)
		}
		if got := compactThresholdBytes(func(string) string { return "-5" }); got != DefaultCompactBytes {
			t.Fatalf("compactThresholdBytes(-5) = %d, want default %d (negative must not disable compaction)", got, DefaultCompactBytes)
		}
		if got := compactThresholdBytes(func(string) string { return "1024" }); got != 1024 {
			t.Fatalf("compactThresholdBytes(1024) = %d, want 1024", got)
		}
	})
}

// TestPruneOlderThan_PrunesArchiveRowsAndKeepsReferencedBodies proves the
// retention interaction: archive rows older than readAge prune (removing the
// file when empty), and a body file referenced by a SURVIVING archive row is
// never pruned while an unreferenced stale body is.
func TestPruneOlderThan_PrunesArchiveRowsAndKeepsReferencedBodies(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	oldID := "m-ancient"
	keepID := "m-kept"
	if _, err := Append(stateDir, "lin-w2", Message{
		ID: oldID, From: "orch", To: "lin-w2",
		Body:      strings.Repeat("o", 40),
		CreatedAt: compactNow.Add(-20 * 24 * time.Hour).UTC().Format(time.RFC3339),
		Acked:     true, Delivered: true,
	}); err != nil {
		t.Fatalf("seed old: %v", err)
	}
	if _, err := Append(stateDir, "lin-w2", Message{
		ID: keepID, From: "orch", To: "lin-w2",
		Body:      strings.Repeat("k", 40),
		BodyRef:   "1000-abcdef",
		CreatedAt: compactNow.Add(-2 * 24 * time.Hour).UTC().Format(time.RFC3339),
		Acked:     true, Delivered: true,
	}); err != nil {
		t.Fatalf("seed kept: %v", err)
	}

	// Compact both acked rows into the archive (age trigger, 24h).
	n, err := CompactMailbox(stateDir, "lin-w2", DefaultCompactAge, DefaultCompactBytes, compactNow)
	if err != nil || n != 2 {
		t.Fatalf("CompactMailbox = (%d, %v), want (2, nil)", n, err)
	}
	files := archiveFiles(t, stateDir)
	if len(files) != 1 {
		t.Fatalf("archive files = %v, want one", files)
	}

	// Give the referenced body a fresh mtime so only the retention rule
	// decides, and an unreferenced body an old mtime.
	bodiesDir := filepath.Join(stateDir, "mail", "bodies")
	if err := os.MkdirAll(bodiesDir, 0o700); err != nil {
		t.Fatalf("mkdir bodies: %v", err)
	}
	refPath := filepath.Join(bodiesDir, "1000-abcdef")
	if err := os.WriteFile(refPath, []byte("referenced body"), 0o600); err != nil {
		t.Fatalf("write body: %v", err)
	}
	staleTime := compactNow.Add(-31 * 24 * time.Hour) // strictly past the 30d body cutoff
	if err := os.Chtimes(refPath, staleTime, staleTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	staleRef := filepath.Join(bodiesDir, "999-stale0")
	if err := os.WriteFile(staleRef, []byte("unreferenced body"), 0o600); err != nil {
		t.Fatalf("write stale body: %v", err)
	}
	if err := os.Chtimes(staleRef, staleTime, staleTime); err != nil {
		t.Fatalf("chtimes stale: %v", err)
	}

	removed, err := PruneOlderThan(stateDir, 14*24*time.Hour, 30*24*time.Hour, compactNow)
	if err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	if removed != 2 { // one archive row + one unreferenced body file
		t.Fatalf("PruneOlderThan removed %d, want 2 (ancient archive row + stale body)", removed)
	}

	// The ancient row is pruned from the archive; the 2-day-old kept row
	// survives there, so the month file remains with exactly that row.
	files = archiveFiles(t, stateDir)
	if len(files) != 1 {
		t.Fatalf("archive files after prune = %v, want the one month file still present", files)
	}
	gotIDs := readArchiveIDs(t, files[0])
	if len(gotIDs) != 1 || gotIDs[0] != keepID {
		t.Fatalf("archive rows after prune = %v, want [%s] (readAge=14d keeps the 2-day-old row)", gotIDs, keepID)
	}
	if _, err := os.Stat(refPath); err != nil {
		t.Fatalf("referenced body pruned: %v (referenced bodies must survive)", err)
	}
	if _, err := os.Stat(staleRef); !os.IsNotExist(err) {
		t.Fatalf("stale unreferenced body survived (err=%v)", err)
	}
}

// TestPruneOlderThan_RemovesFullyPrunedArchiveFile proves the empty-archive
// cleanup: when every archived row ages past readAge the month file (and its
// lock file) are removed rather than left as empty clutter.
func TestPruneOlderThan_RemovesFullyPrunedArchiveFile(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	if _, err := Append(stateDir, "lin-old", Message{
		ID: "m-gone", From: "orch", To: "lin-old",
		Body:      "old",
		CreatedAt: compactNow.Add(-40 * 24 * time.Hour).UTC().Format(time.RFC3339),
		Acked:     true, Delivered: true,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if n, err := CompactMailbox(stateDir, "lin-old", DefaultCompactAge, DefaultCompactBytes, compactNow); err != nil || n != 1 {
		t.Fatalf("CompactMailbox = (%d, %v), want (1, nil)", n, err)
	}
	removed, err := PruneOlderThan(stateDir, 14*24*time.Hour, 30*24*time.Hour, compactNow)
	if err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d, want 1", removed)
	}
	if files := archiveFiles(t, stateDir); len(files) != 0 {
		t.Fatalf("archive files after full prune = %v, want none", files)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "mail", "archive", "lin-old-2026-12.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("empty archive file still present (err=%v)", err)
	}
}
