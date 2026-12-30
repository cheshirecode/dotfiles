// Package sweep implements mechanical deslop auditing and safe trimming of
// bridge notes, worklog memory files, and the fleet state store (ADR-0019).
//
// Sweep is fail-safe by construction: trimming refuses sections carrying any
// live-work signal, never empties a note, and always writes a content-addressed
// backup before replacing a file. Stale notes are reported as candidates only.
package sweep

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cheshirecode/fleet/internal/mail"
)

// MaxNoteBytes is the hard 3 KiB bridge/note memory cap (ADR-0011).
const MaxNoteBytes = 3072

// WorklogCapBytes flags worklog/memory files above 16 KB for manual review.
const WorklogCapBytes = 16000

// MaxWalkPaths bounds every directory walk performed by a single Run.
const MaxWalkPaths = 500000

// DefaultStaleAfter is the age at which a closed, unreferenced note becomes a
// stale_candidate (reported only; never removed automatically).
const DefaultStaleAfter = 30 * 24 * time.Hour

// DefaultMailReadAge is the default retention for acknowledged mail entries.
const DefaultMailReadAge = 14 * 24 * time.Hour

// DefaultMailBodyAge is the default retention for stored long-body mail files.
const DefaultMailBodyAge = 30 * 24 * time.Hour

// DefaultStalePeerMailAge is the default age past which unread non-ask mail
// from non-live peers is auto-acknowledged during sweep.
const DefaultStalePeerMailAge = 24 * time.Hour

// openWorkWords mark sections that may still be load-bearing.
var openWorkWords = []string{"TODO", "FIXME", "BLOCKED", "reminder", "pending", "follow-up", "waiting"}

// defaultPinnedLineages are the ongoing coordinator lineages whose bridge
// notes are spared from false 30d stale_candidate warnings when no explicit
// PinnedLineages map is supplied.
var defaultPinnedLineages = map[string]bool{
	"orchestrator":         true,
	"personal-tasks":       true,
	"worklog":              true,
	"worklog-orchestrator": true,
}

var (
	isoDateRe   = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)
	checkboxRe  = regexp.MustCompile(`^\s*[-*+]\s+\[ \]`)
	setextRe    = regexp.MustCompile(`^[=-]+$`)
	headingRe   = regexp.MustCompile(`^##\s+Done\s+\[archive\]\s*(:.*)?$`)
	nextHeadRe  = regexp.MustCompile(`^#{1,2}\s`)
	htmlRe      = regexp.MustCompile(`^<[a-zA-Z/!?]`)
	archiveHint = regexp.MustCompile(`^##\s+Done\s+\[archive\]`)
)

// Options configures one sweep Run. Empty paths skip the matching audit.
type Options struct {
	// DryRun reports findings without writing anything.
	DryRun bool
	// BridgeDir holds the bridge/notes *.md files to audit and optionally trim.
	BridgeDir string
	// WorklogDir enables the read-only worklog/memory audit (skips README.md).
	WorklogDir string
	// StateDir enables the fleet state store audit and receives trim backups
	// under <StateDir>/archive/notes-trim.
	StateDir string
	// LiveLineages names lineages considered live for stale detection;
	// lineage records under <StateDir>/lineage/<stem>.json also count.
	LiveLineages map[string]bool
	// PinnedLineages names ongoing pinned lineages spared from false 30d
	// stale_candidate warnings. When nil, defaultPinnedLineages is used.
	PinnedLineages map[string]bool
	// StaleAfter overrides DefaultStaleAfter.
	StaleAfter time.Duration
	// MailReadAge overrides DefaultMailReadAge for pruning acknowledged mail.
	MailReadAge time.Duration
	// MailBodyAge overrides DefaultMailBodyAge for pruning stored body files.
	MailBodyAge time.Duration
	// MailCompactAge overrides mail.DefaultCompactAge for rotating acked mail
	// out of active mailboxes (ADR-0029 P0-2).
	MailCompactAge time.Duration
	// MailCompactBytes overrides mail.DefaultCompactBytes for the compaction
	// size trigger and target.
	MailCompactBytes int64
	// LivePeers names peers currently considered live for auto-acknowledging
	// stale unread non-ask mail. When nil, stale peer auto-ack is skipped.
	LivePeers map[string]bool
	// StalePeerMailAge overrides DefaultStalePeerMailAge for auto-acking
	// stale unread non-ask mail from peers absent from LivePeers.
	StalePeerMailAge time.Duration
	// Now overrides time.Now for deterministic stale detection.
	Now func() time.Time
}

// NoteFinding reports the audit result for one bridge/note file.
type NoteFinding struct {
	Path             string   `json:"path"`
	Lineage          string   `json:"lineage,omitempty"`
	Bytes            int      `json:"bytes"`
	OverCap          bool     `json:"over_cap"`
	Sections         int      `json:"sections"`
	EligibleSections int      `json:"eligible_sections"`
	EligibleBytes    int      `json:"eligible_bytes"`
	Refusals         []string `json:"refusals,omitempty"`
	Trimmed          bool     `json:"trimmed,omitempty"`
	BackupPath       string   `json:"backup_path,omitempty"`
	StaleCandidate   bool     `json:"stale_candidate,omitempty"`
	AgeDays          int      `json:"age_days,omitempty"`
	ReferencedBy     int      `json:"referenced_by,omitempty"`
}

// WorklogFinding reports one worklog/memory file (read-only audit).
type WorklogFinding struct {
	Path    string `json:"path"`
	Bytes   int    `json:"bytes"`
	Tokens  int    `json:"tokens"`
	OverCap bool   `json:"over_cap"`
}

// StoreEntry reports entry counts and logical bytes for one state store area.
// Paths == 0 means the area is absent.
type StoreEntry struct {
	Name      string `json:"name"`
	Paths     int    `json:"paths"`
	Entries   int    `json:"entries"`
	Bytes     int64  `json:"bytes"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Report aggregates one sweep Run.
type Report struct {
	DryRun          bool             `json:"dry_run"`
	Notes           []NoteFinding    `json:"notes,omitempty"`
	NotesOverCap    int              `json:"notes_over_cap"`
	TrimmedNotes    int              `json:"trimmed_notes"`
	TrimmedBytes    int              `json:"trimmed_bytes"`
	StaleCandidates int              `json:"stale_candidates"`
	Worklog         []WorklogFinding `json:"worklog,omitempty"`
	WorklogOverCap  int              `json:"worklog_over_cap"`
	Store           []StoreEntry     `json:"store,omitempty"`
	StoreTruncated  bool             `json:"store_truncated,omitempty"`
	PrunedMail      int              `json:"pruned_mail"`
	CompactedMail   int              `json:"compacted_mail"`
	AutoAckedMail   int              `json:"auto_acked_mail"`
}

// Run performs the audits configured in opts and returns a Report.
func Run(opts Options) (Report, error) {
	rep := Report{DryRun: opts.DryRun}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.StaleAfter <= 0 {
		opts.StaleAfter = DefaultStaleAfter
	}

	if dir := strings.TrimSpace(opts.BridgeDir); dir != "" {
		if err := sweepNotes(dir, opts, &rep); err != nil {
			return rep, err
		}
	}
	if dir := strings.TrimSpace(opts.WorklogDir); dir != "" {
		if err := auditWorklog(dir, &rep); err != nil {
			return rep, err
		}
	}
	if dir := strings.TrimSpace(opts.StateDir); dir != "" {
		if err := auditStore(dir, &rep); err != nil {
			return rep, err
		}
		if !opts.DryRun {
			compactAge := opts.MailCompactAge
			if compactAge <= 0 {
				compactAge = mail.DefaultCompactAge
			}
			compactBytes := opts.MailCompactBytes
			if compactBytes <= 0 {
				compactBytes = mail.DefaultCompactBytes
			}
			compacted, err := mail.CompactAll(dir, compactAge, compactBytes, opts.Now())
			if err != nil {
				return rep, fmt.Errorf("sweep: compact mail: %w", err)
			}
			rep.CompactedMail = compacted
			readAge := opts.MailReadAge
			if readAge <= 0 {
				readAge = DefaultMailReadAge
			}
			bodyAge := opts.MailBodyAge
			if bodyAge <= 0 {
				bodyAge = DefaultMailBodyAge
			}
			pruned, err := mail.PruneOlderThan(dir, readAge, bodyAge, opts.Now())
			if err != nil {
				return rep, fmt.Errorf("sweep: prune mail: %w", err)
			}
			rep.PrunedMail = pruned
			if opts.LivePeers != nil {
				stalePeerAge := opts.StalePeerMailAge
				if stalePeerAge <= 0 {
					stalePeerAge = DefaultStalePeerMailAge
				}
				acked, err := autoAckStalePeerMail(dir, opts.LivePeers, stalePeerAge, opts.Now())
				if err != nil {
					return rep, err
				}
				rep.AutoAckedMail = acked
			}
		}
	}
	return rep, nil
}

func autoAckStalePeerMail(stateDir string, livePeers map[string]bool, maxAge time.Duration, now time.Time) (int, error) {
	mailDir := filepath.Join(stateDir, "mail")
	entries, err := os.ReadDir(mailDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("sweep: read mail dir: %w", err)
	}
	total := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		lineageID := strings.TrimSuffix(entry.Name(), ".jsonl")
		n, err := mail.AutoAckStalePeers(stateDir, lineageID, livePeers, maxAge, now)
		if err != nil {
			return total, fmt.Errorf("sweep: auto-ack stale peers for %s: %w", lineageID, err)
		}
		total += n
	}
	return total, nil
}

func sweepNotes(dir string, opts Options, rep *Report) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("sweep: read bridge dir %s: %w", dir, err)
	}
	var notePaths []string
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".md") {
			continue
		}
		notePaths = append(notePaths, filepath.Join(dir, e.Name()))
	}
	sort.Strings(notePaths)
	if len(notePaths) == 0 {
		return nil
	}

	// Read every note once for cross-note reference counting.
	contents := map[string]string{}
	for _, p := range notePaths {
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("sweep: read note %s: %w", p, err)
		}
		contents[p] = string(data)
	}

	for _, p := range notePaths {
		finding, err := auditNote(p, contents, notePaths, opts)
		if err != nil {
			return err
		}
		if finding.OverCap {
			rep.NotesOverCap++
		}
		if finding.StaleCandidate {
			rep.StaleCandidates++
		}
		if finding.Trimmed {
			rep.TrimmedNotes++
			rep.TrimmedBytes += finding.EligibleBytes
		}
		rep.Notes = append(rep.Notes, finding)
	}
	return nil
}

func auditNote(path string, contents map[string]string, notePaths []string, opts Options) (NoteFinding, error) {
	content := contents[path]
	finding := NoteFinding{
		Path:    path,
		Lineage: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)),
		Bytes:   len(content),
		OverCap: len(content) > MaxNoteBytes,
	}

	stale, ageDays, refs := staleCandidate(path, finding.Lineage, contents, notePaths, opts)
	finding.StaleCandidate = stale
	finding.AgeDays = ageDays
	finding.ReferencedBy = refs

	sections := findArchiveSections(content)
	finding.Sections = len(sections)

	var eligible []noteSection
	for i, sec := range sections {
		if reasons := sectionRefusals(content, sec); len(reasons) > 0 {
			finding.Refusals = append(finding.Refusals,
				fmt.Sprintf("section %d: %s", i+1, strings.Join(reasons, ", ")))
			continue
		}
		sec.bytes = sectionBytes(content, sec)
		finding.EligibleBytes += sec.bytes
		eligible = append(eligible, sec)
	}
	finding.EligibleSections = len(eligible)

	if opts.DryRun || len(eligible) == 0 || strings.TrimSpace(opts.StateDir) == "" {
		if !opts.DryRun && len(eligible) > 0 && strings.TrimSpace(opts.StateDir) == "" {
			finding.Refusals = append(finding.Refusals, "no-state-dir: backup impossible")
		}
		return finding, nil
	}

	trimmed := removeSections(content, eligible)
	if strings.TrimSpace(trimmed) == "" {
		finding.Refusals = append(finding.Refusals, "would-empty-note")
		return finding, nil
	}

	backupPath, err := writeBackup(opts.StateDir, finding.Lineage, content)
	if err != nil {
		return finding, fmt.Errorf("sweep: backup %s: %w", path, err)
	}
	if err := atomicReplace(path, trimmed); err != nil {
		return finding, fmt.Errorf("sweep: replace %s: %w", path, err)
	}
	finding.Trimmed = true
	finding.BackupPath = backupPath
	return finding, nil
}

// staleCandidate reports whether a note is old, has no live lineage, and is
// referenced by no other note. Stale notes are only reported, never touched.
func staleCandidate(path, stem string, contents map[string]string, notePaths []string, opts Options) (stale bool, ageDays, refs int) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, 0, 0
	}
	age := opts.Now().Sub(fi.ModTime())
	ageDays = int(age.Hours() / 24)
	if age < opts.StaleAfter {
		return false, ageDays, 0
	}
	if opts.LiveLineages[stem] {
		return false, ageDays, 0
	}
	if opts.PinnedLineages != nil {
		if opts.PinnedLineages[stem] {
			return false, ageDays, 0
		}
	} else if defaultPinnedLineages[stem] {
		return false, ageDays, 0
	}
	if strings.TrimSpace(opts.StateDir) != "" {
		if _, err := os.Stat(filepath.Join(opts.StateDir, "lineage", stem+".json")); err == nil {
			return false, ageDays, 0
		}
	}
	for _, other := range notePaths {
		if other == path {
			continue
		}
		if containsToken(contents[other], stem) || containsToken(contents[other], filepath.Base(path)) {
			refs++
		}
	}
	if refs > 0 {
		return false, ageDays, refs
	}
	return true, ageDays, 0
}

func isTokenChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// containsToken reports whether token appears in text bounded on both sides by
// non-token characters (or string edges), preventing short stems like "go" from
// matching inside "going", "cargo", "go-worker", or "my_go".
func containsToken(text, token string) bool {
	if token == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(text[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)

		leftOK := true
		if start > 0 {
			r, _ := utf8.DecodeLastRuneInString(text[:start])
			leftOK = !isTokenChar(r)
		}
		rightOK := true
		if end < len(text) {
			r, _ := utf8.DecodeRuneInString(text[end:])
			rightOK = !isTokenChar(r)
		}
		if leftOK && rightOK {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		offset = start + size
	}
}

type noteSection struct {
	start, end int // line indexes, end exclusive
	bytes      int
}

// findArchiveSections locates "## Done [archive]" sections. A section runs
// from its heading line to (not including) the next H1/H2 outside code fences,
// or EOF.
func findArchiveSections(content string) []noteSection {
	lines := strings.Split(content, "\n")
	var out []noteSection
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if headingRe.MatchString(trimmed) {
			if len(out) > 0 && out[len(out)-1].end == 0 {
				out[len(out)-1].end = i
			}
			out = append(out, noteSection{start: i})
		} else if len(out) > 0 && out[len(out)-1].end == 0 && nextHeadRe.MatchString(trimmed) {
			out[len(out)-1].end = i
		}
	}
	for i := range out {
		if out[i].end == 0 {
			out[i].end = len(lines)
		}
	}
	return out
}

func sectionRefusals(content string, sec noteSection) []string {
	lines := strings.Split(content, "\n")
	seen := map[string]bool{}
	var out []string
	add := func(reason string) {
		if !seen[reason] {
			seen[reason] = true
			out = append(out, reason)
		}
	}
	inFence := false
	for i := sec.start; i < sec.end && i < len(lines); i++ {
		trimmed := strings.TrimLeft(lines[i], " \t")
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			add("code-fence")
			continue
		}
		if inFence {
			continue
		}
		if setextRe.MatchString(trimmed) {
			add("setext-underline")
		}
		if checkboxRe.MatchString(trimmed) {
			add("unchecked-checkbox")
		}
		if isoDateRe.MatchString(trimmed) {
			add("iso-date")
		}
		if htmlRe.MatchString(trimmed) {
			add("html-block")
		}
		for _, w := range openWorkWords {
			if strings.Contains(strings.ToLower(trimmed), strings.ToLower(w)) {
				add("open-work:" + w)
			}
		}
	}
	sort.Strings(out)
	return out
}

func sectionBytes(content string, sec noteSection) int {
	lines := strings.Split(content, "\n")
	total := 0
	for i := sec.start; i < sec.end && i < len(lines); i++ {
		total += len(lines[i]) + 1 // include the newline
	}
	return total
}

func removeSections(content string, secs []noteSection) string {
	lines := strings.Split(content, "\n")
	drop := map[int]bool{}
	for _, sec := range secs {
		for i := sec.start; i < sec.end && i < len(lines); i++ {
			drop[i] = true
		}
	}
	var kept []string
	for i, line := range lines {
		if !drop[i] {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// writeBackup stores the original content content-addressed under
// <stateDir>/archive/notes-trim/<lineage>-<sha256>.md with mode 0600.
func writeBackup(stateDir, stem, original string) (string, error) {
	sum := sha256.Sum256([]byte(original))
	name := stem + "-" + hex.EncodeToString(sum[:]) + ".md"
	dir := filepath.Join(stateDir, "archive", "notes-trim")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return path, nil // content-addressed: idempotent
	}
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func atomicReplace(path, newContent string) error {
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sweep-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(newContent); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

func auditWorklog(dir string, rep *Report) error {
	walked := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		walked++
		if walked > MaxWalkPaths {
			rep.StoreTruncated = true
			return fs.SkipAll
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".md") || d.Name() == "README.md" {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		w := WorklogFinding{
			Path:    path,
			Bytes:   int(fi.Size()),
			Tokens:  int(fi.Size()) / 4,
			OverCap: fi.Size() > WorklogCapBytes,
		}
		if w.OverCap {
			rep.WorklogOverCap++
		}
		rep.Worklog = append(rep.Worklog, w)
		return nil
	})
	sort.Slice(rep.Worklog, func(i, j int) bool { return rep.Worklog[i].Path < rep.Worklog[j].Path })
	if err != nil {
		return fmt.Errorf("sweep: walk worklog %s: %w", dir, err)
	}
	return nil
}

// auditStore reports entry counts and logical bytes across mail/, mail/bodies/,
// bridge/, lineage/, and track.jsonl under stateDir.
func auditStore(stateDir string, rep *Report) error {
	// Per-lineage JSONL mailboxes: one entry per line.
	mailDir := filepath.Join(stateDir, "mail")
	if st, err := os.Stat(mailDir); err == nil && st.IsDir() {
		e := StoreEntry{Name: "mail"}
		paths, err := os.ReadDir(mailDir)
		if err != nil {
			return fmt.Errorf("sweep: read mail dir: %w", err)
		}
		for _, p := range paths {
			if p.IsDir() || !strings.HasSuffix(p.Name(), ".jsonl") {
				continue
			}
			e.Paths++
			fi, err := p.Info()
			if err != nil {
				continue
			}
			e.Bytes += fi.Size()
			n, err := countLines(filepath.Join(mailDir, p.Name()))
			if err != nil {
				continue
			}
			e.Entries += n
		}
		rep.Store = append(rep.Store, e)
	}

	// mail/bodies/, bridge/, lineage/: one entry per file.
	for _, area := range []struct{ name, rel, ext string }{
		{"bodies", filepath.Join("mail", "bodies"), ""},
		{"bridge", "bridge", ""},
		{"lineage", "lineage", ".json"},
	} {
		dir := filepath.Join(stateDir, area.rel)
		e := StoreEntry{Name: area.name}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			rep.Store = append(rep.Store, e)
			continue
		}
		walked := 0
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			walked++
			if walked > MaxWalkPaths {
				e.Truncated = true
				rep.StoreTruncated = true
				return fs.SkipAll
			}
			if d.IsDir() {
				return nil
			}
			if area.ext != "" && !strings.HasSuffix(d.Name(), area.ext) {
				return nil
			}
			e.Paths++
			e.Entries++
			if fi, err := d.Info(); err == nil {
				e.Bytes += fi.Size()
			}
			return nil
		})
		rep.Store = append(rep.Store, e)
	}

	// track.jsonl: one entry per line.
	trackPath := filepath.Join(stateDir, "track.jsonl")
	e := StoreEntry{Name: "track.jsonl"}
	if fi, err := os.Stat(trackPath); err == nil && !fi.IsDir() {
		e.Paths = 1
		e.Bytes = fi.Size()
		if n, err := countLines(trackPath); err == nil {
			e.Entries = n
		}
	}
	rep.Store = append(rep.Store, e)
	return nil
}

func countLines(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		n++
	}
	return n, scanner.Err()
}

// track archive constants: rotate at 1 MiB, keep 3 archives.
const (
	maxTrackBytes    = 1 << 20
	maxTrackArchives = 3
)

// OnRotate, when non-nil, is called with each new archive path produced by
// AppendTrack rotation. Callers may use it to carry or retain archive data.
var OnRotate func(archivePath string)

// AppendTrack appends one line to the lifecycle log at path, rotating the
// file at 1 MiB (keeping maxTrackArchives archives: path.1 newest ... path.N
// oldest). A missing trailing newline is added.
func AppendTrack(path string, line []byte) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("sweep: empty track path")
	}
	if len(line) > 0 && line[len(line)-1] != '\n' {
		line = append([]byte{}, line...)
		line = append(line, '\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("sweep: mkdir track dir: %w", err)
	}
	var size int64
	if fi, err := os.Stat(path); err == nil {
		size = fi.Size()
	}
	if size > 0 && size+int64(len(line)) > maxTrackBytes {
		if err := rotateTrack(path); err != nil {
			return fmt.Errorf("sweep: rotate track: %w", err)
		}
		size = 0
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("sweep: open track %s: %w", path, err)
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("sweep: append track: %w", err)
	}
	return nil
}

func rotateTrack(path string) error {
	// path.2 -> path.3, path.1 -> path.2, path -> path.1 (drop oldest).
	for i := maxTrackArchives; i >= 2; i-- {
		dst := path + "." + strconv.Itoa(i)
		src := path + "." + strconv.Itoa(i-1)
		if i == maxTrackArchives {
			if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	if err := os.Rename(path, path+".1"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if OnRotate != nil {
		OnRotate(path + ".1")
	}
	return nil
}
