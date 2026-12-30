package sweep

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
)

func writeNote(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

// A well-formed eligible section: no fences, no setext, no checkboxes, no
// ISO dates, no HTML, no open-work words.
const eligibleBody = "## Done [archive]\n\n- shipped the first pass\n- cleaned up logging\n\n"

func TestSweep_IdentifiesEligibleAndRefusesUnsafeSections(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// One eligible section, one refused section (contains TODO).
	writeNote(t, dir, "mixed.md", "# Head\n\n"+eligibleBody+"## Done [archive]\n\nTODO: verify retention\n")

	rep, err := Run(Options{BridgeDir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if len(rep.Notes) != 1 {
		t.Fatalf("Notes len = %d, want 1", len(rep.Notes))
	}
	n := rep.Notes[0]
	if n.EligibleSections != 1 {
		t.Fatalf("EligibleSections = %d, want 1 (findings %+v)", n.EligibleSections, n)
	}
	if len(n.Refusals) == 0 {
		t.Fatalf("Refusals empty, want open-work TODO refusal")
	}
	foundOpenWork := false
	for _, r := range n.Refusals {
		if strings.Contains(r, "open-work") && strings.Contains(r, "TODO") {
			foundOpenWork = true
		}
	}
	if !foundOpenWork {
		t.Fatalf("Refusals = %v, want open-work TODO", n.Refusals)
	}
	if n.Trimmed {
		t.Fatalf("dry run must not trim")
	}
}

func TestSweep_RefusalClasses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		section string
		want    string
	}{
		{"code fence", "## Done [archive]\n\n```\ncode line\n```\n", "code-fence"},
		{"setext underline", "## Done [archive]\n\nSome text\n====\n", "setext-underline"},
		{"unchecked checkbox", "## Done [archive]\n\n- [ ] still open\n", "unchecked-checkbox"},
		{"iso date", "## Done [archive]\n\nArchived on 2026-12-24.\n", "iso-date"},
		{"html block", "## Done [archive]\n\n<div>fragment</div>\n", "html-block"},
		{"FIXME", "## Done [archive]\n\nFIXME later\n", "open-work"},
		{"BLOCKED", "## Done [archive]\n\nBlocked on review\n", "open-work"},
		{"reminder", "## Done [archive]\n\nreminder to self\n", "open-work"},
		{"pending", "## Done [archive]\n\npending approval\n", "open-work"},
		{"follow-up", "## Done [archive]\n\nfollow-up next week\n", "open-work"},
		{"waiting", "## Done [archive]\n\nwaiting on CI\n", "open-work"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeNote(t, dir, "n.md", "# Head\n\n"+tc.section)
			rep, err := Run(Options{BridgeDir: dir, DryRun: true})
			if err != nil {
				t.Fatalf("Run() error: %v", err)
			}
			n := rep.Notes[0]
			if n.EligibleSections != 0 {
				t.Fatalf("EligibleSections = %d, want 0 (refusals %v)", n.EligibleSections, n.Refusals)
			}
			matched := false
			for _, r := range n.Refusals {
				if strings.Contains(r, tc.want) {
					matched = true
				}
			}
			if !matched {
				t.Fatalf("Refusals = %v, want one citing %q", n.Refusals, tc.want)
			}
		})
	}
	// Eligible control: the plain section must be eligible.
	dir := t.TempDir()
	writeNote(t, dir, "ok.md", "# Head\n\n"+eligibleBody)
	rep, err := Run(Options{BridgeDir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if rep.Notes[0].EligibleSections != 1 {
		t.Fatalf("eligible control: EligibleSections = %d, want 1 (refusals %v)", rep.Notes[0].EligibleSections, rep.Notes[0].Refusals)
	}
}

func TestSweep_BackupBeforeReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateDir := t.TempDir()
	original := "# Head\n\n" + eligibleBody
	p := writeNote(t, dir, "lin-a.md", original)

	rep, err := Run(Options{BridgeDir: dir, StateDir: stateDir, DryRun: false})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if rep.TrimmedNotes != 1 {
		t.Fatalf("TrimmedNotes = %d, want 1 (report %+v)", rep.TrimmedNotes, rep)
	}
	if !rep.Notes[0].Trimmed {
		t.Fatalf("note not marked trimmed")
	}

	sum := sha256.Sum256([]byte(original))
	wantName := "lin-a-" + hex.EncodeToString(sum[:]) + ".md"
	backupPath := filepath.Join(stateDir, "archive", "notes-trim", wantName)
	if rep.Notes[0].BackupPath != backupPath {
		t.Fatalf("BackupPath = %q, want %q", rep.Notes[0].BackupPath, backupPath)
	}
	gotBackup := mustRead(t, backupPath)
	if gotBackup != original {
		t.Fatalf("backup content = %q, want original %q", gotBackup, original)
	}
	fi, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %v, want 0600", fi.Mode().Perm())
	}

	trimmed := mustRead(t, p)
	if strings.Contains(trimmed, "## Done [archive]") {
		t.Fatalf("note still contains archived section: %q", trimmed)
	}
	if !strings.Contains(trimmed, "# Head") {
		t.Fatalf("trimmed note lost heading: %q", trimmed)
	}
}

func TestSweep_EmptyNoteRefusal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateDir := t.TempDir()
	// The whole note is one eligible section; trimming would empty it.
	p := writeNote(t, dir, "lin-e.md", eligibleBody)

	rep, err := Run(Options{BridgeDir: dir, StateDir: stateDir, DryRun: false})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if rep.Notes[0].Trimmed {
		t.Fatalf("must refuse to trim note to empty")
	}
	if got := mustRead(t, p); got != eligibleBody {
		t.Fatalf("note mutated: %q", got)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "archive", "notes-trim")); !os.IsNotExist(err) {
		t.Fatalf("no backup should exist for refused trim")
	}
}

func TestSweep_DryRunImmutability(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateDir := t.TempDir()
	original := "# Head\n\n" + eligibleBody
	p := writeNote(t, dir, "lin-d.md", original)

	before, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	rep, err := Run(Options{BridgeDir: dir, StateDir: stateDir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if !rep.DryRun {
		t.Fatalf("DryRun flag not echoed in report")
	}
	if rep.Notes[0].EligibleBytes <= 0 {
		t.Fatalf("EligibleBytes = %d, want > 0", rep.Notes[0].EligibleBytes)
	}
	if got := mustRead(t, p); got != original {
		t.Fatalf("dry run mutated note: %q", got)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("dry run changed mtime")
	}
	if _, err := os.Stat(stateDir); err == nil {
		entries, _ := os.ReadDir(stateDir)
		if len(entries) != 0 {
			t.Fatalf("dry run wrote into state dir: %v", entries)
		}
	}
}

func TestSweep_WorklogAuditReadOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	small := strings.Repeat("word ", 200) // 1KB
	big := strings.Repeat("x", 16001)
	writeNote(t, dir, "journal.md", small)
	writeNote(t, dir, "huge.md", big)
	writeNote(t, dir, "README.md", strings.Repeat("r", 20000))

	rep, err := Run(Options{WorklogDir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if len(rep.Worklog) != 2 {
		t.Fatalf("Worklog len = %d, want 2 (README.md must be skipped): %+v", len(rep.Worklog), rep.Worklog)
	}
	byPath := map[string]WorklogFinding{}
	for _, w := range rep.Worklog {
		byPath[filepath.Base(w.Path)] = w
	}
	huge, ok := byPath["huge.md"]
	if !ok {
		t.Fatalf("huge.md missing from report: %+v", rep.Worklog)
	}
	if !huge.OverCap {
		t.Fatalf("huge.md (16001 bytes) not flagged OverCap")
	}
	if huge.Tokens != 16001/4 {
		t.Fatalf("huge.md Tokens = %d, want %d", huge.Tokens, 16001/4)
	}
	if small := byPath["journal.md"]; small.OverCap {
		t.Fatalf("journal.md flagged OverCap")
	}
	// Read-only: files unchanged.
	if got := mustRead(t, filepath.Join(dir, "huge.md")); got != big {
		t.Fatalf("worklog file mutated")
	}
}

func TestSweep_WorklogNeverEditedWithoutDryRunEither(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	big := strings.Repeat("x", 17000)
	p := writeNote(t, dir, "big.md", big)
	if _, err := Run(Options{WorklogDir: dir, DryRun: false}); err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if got := mustRead(t, p); got != big {
		t.Fatalf("worklog file mutated with DryRun=false")
	}
}

func TestSweep_StaleCandidates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	oldP := writeNote(t, dir, "lin-old.md", "# Old\n\nnothing live\n")
	freshP := writeNote(t, dir, "lin-fresh.md", "# Fresh\n\nactive\n")
	referencedP := writeNote(t, dir, "lin-refd.md", "# Refd\n\nsee lin-old for details\n")

	oldTime := now.Add(-45 * 24 * time.Hour)
	freshTime := now.Add(-1 * time.Hour)
	for _, tc := range []struct {
		p    string
		when time.Time
	}{{oldP, oldTime}, {freshP, freshTime}, {referencedP, oldTime}} {
		if err := os.Chtimes(tc.p, tc.when, tc.when); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
	}
	// lin-fresh has a live lineage record.
	linDir := filepath.Join(stateDir, "lineage")
	if err := os.MkdirAll(linDir, 0o755); err != nil {
		t.Fatalf("mkdir lineage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(linDir, "lin-fresh.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write lineage: %v", err)
	}

	rep, err := Run(Options{BridgeDir: dir, StateDir: stateDir, Now: func() time.Time { return now }, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	// lin-refd references lin-old, so lin-old is preserved and lin-refd
	// itself is old and unreferenced.
	states := map[string]bool{}
	for _, n := range rep.Notes {
		states[filepath.Base(n.Path)] = n.StaleCandidate
	}
	if states["lin-old.md"] {
		t.Fatalf("lin-old.md is referenced by lin-refd, must not be stale: %+v", rep.Notes)
	}
	if states["lin-fresh.md"] {
		t.Fatalf("lin-fresh.md has live lineage, must not be stale")
	}
	if !states["lin-refd.md"] {
		t.Fatalf("lin-refd.md is old and unreferenced, should be stale_candidate")
	}
	for _, n := range rep.Notes {
		if n.Trimmed {
			t.Fatalf("stale detection must never delete or trim automatically")
		}
	}
	if rep.StaleCandidates != 1 {
		t.Fatalf("StaleCandidates = %d, want 1", rep.StaleCandidates)
	}
}

func TestSweep_StoreAudit(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	mailDir := filepath.Join(stateDir, "mail")
	bodiesDir := filepath.Join(stateDir, "mail", "bodies")
	bridgeDir := filepath.Join(stateDir, "bridge")
	linDir := filepath.Join(stateDir, "lineage")
	for _, d := range []string{mailDir, bodiesDir, bridgeDir, linDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(mailDir, "a.jsonl"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatalf("write mail: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bodiesDir, "b1.txt"), []byte(strings.Repeat("b", 100)), 0o644); err != nil {
		t.Fatalf("write bodies: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bridgeDir, "c.md"), []byte("bridge"), 0o644); err != nil {
		t.Fatalf("write bridge: %v", err)
	}
	if err := os.WriteFile(filepath.Join(linDir, "d.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatalf("write lineage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "track.jsonl"), []byte("e1\ne2\n"), 0o644); err != nil {
		t.Fatalf("write track: %v", err)
	}

	rep, err := Run(Options{StateDir: stateDir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	byName := map[string]StoreEntry{}
	for _, s := range rep.Store {
		byName[s.Name] = s
	}
	if s := byName["mail"]; s.Entries != 3 || s.Bytes != 18 {
		t.Fatalf("mail entry = %+v, want entries=3 bytes=18", s)
	}
	if s := byName["bodies"]; s.Entries != 1 || s.Bytes != 100 {
		t.Fatalf("bodies entry = %+v, want entries=1 bytes=100", s)
	}
	if s := byName["bridge"]; s.Entries != 1 || s.Bytes != 6 {
		t.Fatalf("bridge entry = %+v, want entries=1 bytes=6", s)
	}
	if s := byName["lineage"]; s.Entries != 1 {
		t.Fatalf("lineage entry = %+v, want entries=1", s)
	}
	if s := byName["track.jsonl"]; s.Entries != 2 || s.Bytes != 6 {
		t.Fatalf("track.jsonl entry = %+v, want entries=2 bytes=6", s)
	}
	if rep.StoreTruncated {
		t.Fatalf("small store must not be truncated")
	}
}

func TestAppendTrack_RotatesAt1MiB(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "track.jsonl")

	// Fill with a bit over 1 MiB via two writes: one just under the cap,
	// one that forces rotation.
	first := strings.Repeat("a", (1<<20)-2) + "\n"
	if err := AppendTrack(trackPath, []byte(first)); err != nil {
		t.Fatalf("AppendTrack #1: %v", err)
	}
	fi, err := os.Stat(trackPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if want := int64((1<<20)-2) + 1; fi.Size() != want {
		t.Fatalf("size = %d, want %d", fi.Size(), want)
	}

	var hookPaths []string
	prev := OnRotate
	OnRotate = func(archive string) { hookPaths = append(hookPaths, archive) }
	defer func() { OnRotate = prev }()

	if err := AppendTrack(trackPath, []byte("second line\n")); err != nil {
		t.Fatalf("AppendTrack #2: %v", err)
	}

	// Rotated: track.jsonl holds only the new line; track.jsonl.1 the old one.
	got := mustRead(t, trackPath)
	if got != "second line\n" {
		t.Fatalf("current track = %q, want only the new line", got)
	}
	if archived := mustRead(t, filepath.Join(trackPath+".1")); archived != first {
		t.Fatalf("archive .1 mismatch: %d bytes", len(archived))
	}
	if len(hookPaths) != 1 || hookPaths[0] != trackPath+".1" {
		t.Fatalf("OnRotate hook paths = %v, want [%s]", hookPaths, trackPath+".1")
	}

	// Force two more rotations; archives must cap at 3.
	for i := 0; i < 4; i++ {
		big := strings.Repeat(strings.Repeat("z", 1023)+"\n", 1<<10) // 1 MiB
		if err := AppendTrack(trackPath, []byte(big)); err != nil {
			t.Fatalf("AppendTrack big #%d: %v", i, err)
		}
		if err := AppendTrack(trackPath, []byte("nudge\n")); err != nil {
			t.Fatalf("AppendTrack nudge #%d: %v", i, err)
		}
	}
	for _, arch := range []string{"1", "2", "3"} {
		if _, err := os.Stat(trackPath + "." + arch); err != nil {
			t.Fatalf("archive .%s missing: %v", arch, err)
		}
	}
	if _, err := os.Stat(trackPath + ".4"); !os.IsNotExist(err) {
		t.Fatalf("archive .4 should not exist: %v", err)
	}
}

func TestSweep_NoteCapFlagging(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeNote(t, dir, "over.md", strings.Repeat("y", 3073))
	writeNote(t, dir, "under.md", strings.Repeat("y", 3072))
	rep, err := Run(Options{BridgeDir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	for _, n := range rep.Notes {
		switch filepath.Base(n.Path) {
		case "over.md":
			if !n.OverCap || n.Bytes != 3073 {
				t.Fatalf("over.md = %+v, want OverCap bytes=3073", n)
			}
		case "under.md":
			if n.OverCap || n.Bytes != 3072 {
				t.Fatalf("under.md = %+v, want within cap at 3072 bytes", n)
			}
		}
	}
	if rep.NotesOverCap != 1 {
		t.Fatalf("NotesOverCap = %d, want 1", rep.NotesOverCap)
	}
}

func TestSweep_SectionBoundaryAtNextHeading(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The archived section stops at the next H1/H2; a later live section's
	// open-work word must NOT block the archived section.
	content := "## Done [archive]\n\nold stuff\n\n## Active\n\nTODO keep working\n"
	writeNote(t, dir, "lin-b.md", content)
	rep, err := Run(Options{BridgeDir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	n := rep.Notes[0]
	if n.EligibleSections != 1 {
		t.Fatalf("EligibleSections = %d, want 1 (refusals %v)", n.EligibleSections, n.Refusals)
	}
	want := len("## Done [archive]\n\nold stuff\n\n")
	if n.EligibleBytes != want {
		t.Fatalf("EligibleBytes = %d, want %d", n.EligibleBytes, want)
	}
}

func TestSweep_H3AndFenceDoNotEndSection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// H3 subheading and fenced content stay inside the section; the fence
	// makes it ineligible, but the boundary test is that the fence inside
	// the section is what causes the refusal (not a boundary miss).
	content := "## Done [archive]\n\n### sub\n\n```\nfenced\n```\n\n## Active\n\nlive\n"
	writeNote(t, dir, "lin-c.md", content)
	rep, err := Run(Options{BridgeDir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	n := rep.Notes[0]
	if n.EligibleSections != 0 {
		t.Fatalf("EligibleSections = %d, want 0", n.EligibleSections)
	}
	matched := false
	for _, r := range n.Refusals {
		if strings.Contains(r, "code-fence") {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("Refusals = %v, want code-fence", n.Refusals)
	}
}

func TestSweep_PrunesOldMailAndBodies(t *testing.T) {
	t.Parallel()
	if DefaultMailReadAge != 14*24*time.Hour {
		t.Fatalf("DefaultMailReadAge = %v, want 14d", DefaultMailReadAge)
	}
	if DefaultMailBodyAge != 30*24*time.Hour {
		t.Fatalf("DefaultMailBodyAge = %v, want 30d", DefaultMailBodyAge)
	}
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	oldTime := now.Add(-15 * 24 * time.Hour).Format(time.RFC3339)
	ackedMsg, err := mail.Append(stateDir, "lin-a", mail.Message{
		From:      "w1",
		To:        "lin-a",
		Body:      "old acked",
		CreatedAt: oldTime,
	})
	if err != nil {
		t.Fatalf("append acked: %v", err)
	}
	if err := mail.Ack(stateDir, "lin-a", ackedMsg.ID); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if _, err := mail.Append(stateDir, "lin-a", mail.Message{
		From:      "w1",
		To:        "lin-a",
		Body:      "old unread",
		CreatedAt: oldTime,
	}); err != nil {
		t.Fatalf("append unread: %v", err)
	}

	oldRef, err := mail.StoreBody(stateDir, strings.Repeat("a", 1200))
	if err != nil {
		t.Fatalf("StoreBody old: %v", err)
	}
	oldBodyPath := filepath.Join(stateDir, "mail", "bodies", oldRef)
	expired := now.Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(oldBodyPath, expired, expired); err != nil {
		t.Fatalf("chtimes old body: %v", err)
	}
	freshRef, err := mail.StoreBody(stateDir, strings.Repeat("b", 1200))
	if err != nil {
		t.Fatalf("StoreBody fresh: %v", err)
	}

	dryRep, err := Run(Options{
		StateDir: stateDir,
		DryRun:   true,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("dry Run: %v", err)
	}
	if dryRep.PrunedMail != 0 {
		t.Fatalf("dry run PrunedMail = %d, want 0", dryRep.PrunedMail)
	}

	rep, err := Run(Options{
		StateDir: stateDir,
		DryRun:   false,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.PrunedMail != 2 {
		t.Fatalf("PrunedMail = %d, want 2 (1 acked msg + 1 expired body)", rep.PrunedMail)
	}
	msgs, err := mail.Inbox(stateDir, "lin-a", false)
	if err != nil || len(msgs) != 1 || msgs[0].Body != "old unread" {
		t.Fatalf("remaining msgs = %+v err=%v, want [old unread]", msgs, err)
	}
	if _, err := os.Stat(oldBodyPath); !os.IsNotExist(err) {
		t.Fatalf("old body file should be removed, err=%v", err)
	}
	if _, err := mail.LoadBody(stateDir, freshRef); err != nil {
		t.Fatalf("fresh body should remain: %v", err)
	}
}

// TestRun_CompactsAckedMailAndReportsCount (ADR-0029 P0-2): a real run
// compacts aged acked mail into the archive, reports the count in
// CompactedMail, keeps unread mail active, and --dry-run neither compacts
// nor touches the mailbox.
func TestRun_CompactsAckedMailAndReportsCount(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	seed := func(t *testing.T) string {
		t.Helper()
		stateDir := t.TempDir()
		for i := 0; i < 5; i++ {
			if _, err := mail.Append(stateDir, "lin-w2", mail.Message{
				ID:        fmt.Sprintf("m-old-%d", i),
				From:      "orch",
				To:        "lin-w2",
				Body:      "done work",
				CreatedAt: now.Add(-30 * time.Hour).UTC().Format(time.RFC3339),
				Acked:     true,
				Delivered: true,
			}); err != nil {
				t.Fatalf("seed acked: %v", err)
			}
		}
		if _, err := mail.Append(stateDir, "lin-w2", mail.Message{
			ID:        "m-unread",
			From:      "orch",
			To:        "lin-w2",
			Body:      "fresh ask",
			CreatedAt: now.Add(-time.Hour).UTC().Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("seed unread: %v", err)
		}
		return stateDir
	}

	t.Run("real run compacts and reports", func(t *testing.T) {
		t.Parallel()
		stateDir := seed(t)
		rep, err := Run(Options{StateDir: stateDir, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if rep.CompactedMail != 5 {
			t.Fatalf("CompactedMail = %d, want 5", rep.CompactedMail)
		}
		msgs, err := mail.Inbox(stateDir, "lin-w2", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(msgs) != 1 || msgs[0].ID != "m-unread" {
			t.Fatalf("active mailbox = %+v, want only the unread message", msgs)
		}
		if got := len(archiveFilesForTest(stateDir)); got != 1 {
			t.Fatalf("archive files = %d, want 1", got)
		}
	})

	t.Run("dry run reports zero and leaves the mailbox untouched", func(t *testing.T) {
		t.Parallel()
		stateDir := seed(t)
		before, err := os.ReadFile(filepath.Join(stateDir, "mail", "lin-w2.jsonl"))
		if err != nil {
			t.Fatalf("read mailbox: %v", err)
		}
		rep, err := Run(Options{StateDir: stateDir, DryRun: true, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if rep.CompactedMail != 0 {
			t.Fatalf("dry-run CompactedMail = %d, want 0", rep.CompactedMail)
		}
		after, err := os.ReadFile(filepath.Join(stateDir, "mail", "lin-w2.jsonl"))
		if err != nil {
			t.Fatalf("reread mailbox: %v", err)
		}
		if string(before) != string(after) {
			t.Fatalf("dry-run mutated the mailbox")
		}
		if got := len(archiveFilesForTest(stateDir)); got != 0 {
			t.Fatalf("dry-run created %d archive files, want 0", got)
		}
	})
}

func archiveFilesForTest(stateDir string) []string {
	dir := filepath.Join(stateDir, "mail", "archive")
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

func TestSweep_AutoAckStalePeers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	seed := func(t *testing.T) string {
		t.Helper()
		stateDir := t.TempDir()
		entries := []mail.Message{
			{
				ID:        "m-old-dead-note",
				From:      "dead-peer",
				To:        "lin-target",
				Kind:      "note",
				Body:      "stale note from dead peer",
				CreatedAt: now.Add(-25 * time.Hour).UTC().Format(time.RFC3339),
			},
			{
				ID:        "m-old-live-note",
				From:      "live-peer",
				To:        "lin-target",
				Kind:      "note",
				Body:      "old note from live peer",
				CreatedAt: now.Add(-25 * time.Hour).UTC().Format(time.RFC3339),
			},
			{
				ID:        "m-recent-dead-note",
				From:      "dead-peer",
				To:        "lin-target",
				Kind:      "note",
				Body:      "recent note from dead peer",
				CreatedAt: now.Add(-23 * time.Hour).UTC().Format(time.RFC3339),
			},
			{
				ID:        "m-old-dead-ask",
				From:      "dead-peer",
				To:        "lin-target",
				Kind:      "ask",
				Body:      "old ask from dead peer",
				CreatedAt: now.Add(-48 * time.Hour).UTC().Format(time.RFC3339),
			},
		}
		for _, m := range entries {
			if _, err := mail.Append(stateDir, "lin-target", m); err != nil {
				t.Fatalf("seed %s: %v", m.ID, err)
			}
		}
		return stateDir
	}

	t.Run("acks only old non-ask mail from dead peers", func(t *testing.T) {
		t.Parallel()
		stateDir := seed(t)
		rep, err := Run(Options{
			StateDir:  stateDir,
			LivePeers: map[string]bool{"live-peer": true},
			Now:       func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if rep.AutoAckedMail != 1 {
			t.Fatalf("AutoAckedMail = %d, want 1", rep.AutoAckedMail)
		}

		all, err := mail.Inbox(stateDir, "lin-target", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		gotAcked := map[string]bool{}
		for _, m := range all {
			gotAcked[m.ID] = m.Acked
		}
		wantAcked := map[string]bool{
			"m-old-dead-note":    true,
			"m-old-live-note":    false,
			"m-recent-dead-note": false,
			"m-old-dead-ask":     false,
		}
		for id, want := range wantAcked {
			if got, ok := gotAcked[id]; !ok || got != want {
				t.Fatalf("message %s acked=%v (present=%v), want %v", id, got, ok, want)
			}
		}
	})

	t.Run("skipped when LivePeers is nil", func(t *testing.T) {
		t.Parallel()
		stateDir := seed(t)
		rep, err := Run(Options{
			StateDir: stateDir,
			Now:      func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if rep.AutoAckedMail != 0 {
			t.Fatalf("AutoAckedMail = %d, want 0 when LivePeers is nil", rep.AutoAckedMail)
		}
		unread, err := mail.Inbox(stateDir, "lin-target", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(unread) != 4 {
			t.Fatalf("unread len = %d, want 4", len(unread))
		}
	})

	t.Run("skipped on dry run", func(t *testing.T) {
		t.Parallel()
		stateDir := seed(t)
		rep, err := Run(Options{
			StateDir:  stateDir,
			DryRun:    true,
			LivePeers: map[string]bool{"live-peer": true},
			Now:       func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if rep.AutoAckedMail != 0 {
			t.Fatalf("dry-run AutoAckedMail = %d, want 0", rep.AutoAckedMail)
		}
		unread, err := mail.Inbox(stateDir, "lin-target", false)
		if err != nil {
			t.Fatalf("Inbox: %v", err)
		}
		if len(unread) != 4 {
			t.Fatalf("dry-run unread len = %d, want 4", len(unread))
		}
	})
}

func TestSweep_StaleCandidateWordBoundary(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-45 * 24 * time.Hour)

	setup := func(t *testing.T, otherBody string) NoteFinding {
		t.Helper()
		dir := t.TempDir()
		goPath := writeNote(t, dir, "go.md", "# Go note\n\nold note\n")
		otherPath := writeNote(t, dir, "other.md", otherBody)
		for _, p := range []string{goPath, otherPath} {
			if err := os.Chtimes(p, oldTime, oldTime); err != nil {
				t.Fatalf("Chtimes %s: %v", p, err)
			}
		}
		rep, err := Run(Options{
			BridgeDir: dir,
			Now:       func() time.Time { return now },
			DryRun:    true,
		})
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		for _, n := range rep.Notes {
			if filepath.Base(n.Path) == "go.md" {
				return n
			}
		}
		t.Fatalf("go.md missing from report: %+v", rep.Notes)
		return NoteFinding{}
	}

	t.Run("substring inside unrelated words does not keep stem alive", func(t *testing.T) {
		t.Parallel()
		n := setup(t, "# Other\n\nwe are going to ship cargo soon\n")
		if !n.StaleCandidate {
			t.Fatalf("go.md should be stale when only 'going'/'cargo' appear, got %+v", n)
		}
		if n.ReferencedBy != 0 {
			t.Fatalf("go.md ReferencedBy = %d, want 0", n.ReferencedBy)
		}
	})

	t.Run("hyphenated or underscored neighbor does not keep stem alive", func(t *testing.T) {
		t.Parallel()
		n := setup(t, "# Other\n\nsee go-worker and my_go notes\n")
		if !n.StaleCandidate {
			t.Fatalf("go.md should be stale when only 'go-worker'/'my_go' appear, got %+v", n)
		}
		if n.ReferencedBy != 0 {
			t.Fatalf("go.md ReferencedBy = %d, want 0", n.ReferencedBy)
		}
	})

	t.Run("exact token reference keeps stem alive", func(t *testing.T) {
		t.Parallel()
		n := setup(t, "# Other\n\nwe are going to check go soon\n")
		if n.StaleCandidate {
			t.Fatalf("go.md must not be stale when exact token 'go' appears, got %+v", n)
		}
		if n.ReferencedBy != 1 {
			t.Fatalf("go.md ReferencedBy = %d, want 1", n.ReferencedBy)
		}
	})

	t.Run("exact filename reference keeps stem alive", func(t *testing.T) {
		t.Parallel()
		n := setup(t, "# Other\n\nsee (go.md) for context\n")
		if n.StaleCandidate {
			t.Fatalf("go.md must not be stale when 'go.md' appears, got %+v", n)
		}
		if n.ReferencedBy != 1 {
			t.Fatalf("go.md ReferencedBy = %d, want 1", n.ReferencedBy)
		}
	})
}
