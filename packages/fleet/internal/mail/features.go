// ADR-0017 mail features: message kinds/options validation, a long-body store
// with symlink-safe reads, compact text rendering with duplicate folding, a
// per-sender rate limiter, and age-based pruning.
package mail

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cheshirecode/fleet/internal/lineage"
)

// ErrInvalidMessage is returned (wrapped) for messages that violate the kind
// or options contract.
var ErrInvalidMessage = errors.New("mail: invalid message")

// ValidKinds are the accepted non-empty Kind values.
var ValidKinds = []string{"note", "ask", "answer", "status", "done", "system"}

const (
	// MaxOptions is the largest accepted Options count.
	MaxOptions = 10
	// MaxOptionLen is the largest accepted length of one option.
	MaxOptionLen = 40
	// SoftBodyWarnLimit warns senders above this size under the pointer-first
	// mail policy (ADR-0017).
	SoftBodyWarnLimit = 512
	// DefaultMaxBodyLimit is the default send-time body cap (bytes) unless
	// --allow-long is explicitly supplied.
	DefaultMaxBodyLimit = 1024
	// InlineBodyLimit: bodies longer than this belong in the bodies/ store.
	InlineBodyLimit = 1000
	// MaxBodySize rejects bodies above this size outright.
	MaxBodySize = 256 << 10
	// DefaultMessagesPerMinute is the per-sender rate limit used when
	// NewRateLimiter is given a non-positive limit.
	DefaultMessagesPerMinute = 20
	// DefaultInboxLimit bounds `fleet mail inbox` output (ADR-0029 P0-2);
	// --limit 0 on the CLI means unbounded.
	DefaultInboxLimit = 20
)

const (
	// DefaultCompactAge is the age past which an acknowledged message rotates
	// out of the active mailbox into the monthly archive (ADR-0029 P0-2).
	DefaultCompactAge = 24 * time.Hour
	// DefaultCompactBytes is the active-mailbox size above which Ack
	// compacts opportunistically, and the target the compaction drives the
	// active mailbox back under. Overridable via FLEET_MAIL_COMPACT_BYTES.
	DefaultCompactBytes int64 = 4096
)

// CompactionThresholdEnv is the environment variable overriding
// DefaultCompactBytes for the Ack-time opportunistic compaction.
const CompactionThresholdEnv = "FLEET_MAIL_COMPACT_BYTES"

// Validate checks the ADR-0017 message contract: Kind, when non-empty, must
// be one of ValidKinds, and Options must hold 1..MaxOptions items of at most
// MaxOptionLen non-empty characters each.
func Validate(m Message) error {
	if m.Kind != "" && !isValidKind(m.Kind) {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidMessage, m.Kind)
	}
	if len(m.Options) > MaxOptions {
		return fmt.Errorf("%w: %d options exceeds the limit of %d", ErrInvalidMessage, len(m.Options), MaxOptions)
	}
	for _, opt := range m.Options {
		if opt == "" {
			return fmt.Errorf("%w: options must be non-empty", ErrInvalidMessage)
		}
		if len(opt) > MaxOptionLen {
			return fmt.Errorf("%w: option %q exceeds %d characters", ErrInvalidMessage, opt, MaxOptionLen)
		}
	}
	return nil
}

func isValidKind(kind string) bool {
	for _, k := range ValidKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// ---- Long-body store ----

var bodyRefRe = regexp.MustCompile(`^[0-9]+-[0-9a-f]{6}$`)

// CheckBodySize enforces the pointer-first mail size policy (ADR-0017):
//   - len(body) <= SoftBodyWarnLimit (512 B): no warning, no error.
//   - SoftBodyWarnLimit < len(body) <= DefaultMaxBodyLimit (1024 B): warning
//     suggesting a short summary + pointer (/tmp/file.md or worklog-memory).
//   - len(body) > MaxBodySize (256 KiB): hard error regardless of allowLong.
//   - len(body) > DefaultMaxBodyLimit && !allowLong: error suggesting summary +
//     pointer or --allow-long (callers map this to exit code 2).
//   - len(body) > DefaultMaxBodyLimit && allowLong: warning (up to MaxBodySize).
func CheckBodySize(body string, allowLong bool) (warn string, err error) {
	n := len(body)
	if n > MaxBodySize {
		return "", fmt.Errorf("mail: body is %d bytes, exceeds the %d byte limit", n, MaxBodySize)
	}
	if n > DefaultMaxBodyLimit {
		if !allowLong {
			return "", fmt.Errorf(
				"mail: body is %d bytes (limit %d): send a short summary with a pointer to /tmp/file.md or worklog-memory, or pass --allow-long",
				n, DefaultMaxBodyLimit,
			)
		}
		return fmt.Sprintf(
			"mail: warning: body is %d bytes (over %d byte default cap; allowed via --allow-long): prefer a short summary with a pointer to /tmp/file.md or worklog-memory",
			n, DefaultMaxBodyLimit,
		), nil
	}
	if n > SoftBodyWarnLimit {
		return fmt.Sprintf(
			"mail: warning: body is %d bytes (soft limit %d): prefer a short summary with a pointer to /tmp/file.md or worklog-memory",
			n, SoftBodyWarnLimit,
		), nil
	}
	return "", nil
}

// StoreBody stores body under <stateDir>/mail/bodies/<ts>-<6hex> and returns
// the reference for Message.BodyRef. Bodies above MaxBodySize are rejected.
// Callers that truncate an inline preview MUST persist the returned ref as
// Message.BodyRef and never truncate silently without a verified body_ref.
func StoreBody(stateDir, body string) (string, error) {
	if len(body) > MaxBodySize {
		return "", fmt.Errorf("mail: body is %d bytes, exceeds the %d byte limit", len(body), MaxBodySize)
	}
	dir, err := bodiesDir(stateDir)
	if err != nil {
		return "", err
	}
	var suffix [3]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("mail: generate body ref: %w", err)
	}
	ref := fmt.Sprintf("%d-%s", time.Now().UTC().Unix(), hex.EncodeToString(suffix[:]))
	path := filepath.Join(dir, ref)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("mail: create body %s: %w", path, err)
	}
	if _, err := io.WriteString(f, body); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("mail: write body %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("mail: close body %s: %w", path, err)
	}
	return ref, nil
}

// LoadBody reads a stored body by reference. References that do not match the
// <ts>-<6hex> shape are rejected, and reads are symlink-safe (a symlinked body
// file is refused, never followed).
func LoadBody(stateDir, ref string) (string, error) {
	dir, err := bodiesDir(stateDir)
	if err != nil {
		return "", err
	}
	if !bodyRefRe.MatchString(strings.TrimSpace(ref)) {
		return "", fmt.Errorf("mail: invalid body ref %q", ref)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("mail: open bodies dir: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(ref)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("mail: body %s: %w", ref, ErrNotFound)
		}
		return "", fmt.Errorf("mail: open body %s: %w", ref, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		return "", fmt.Errorf("mail: read body %s: %w", ref, err)
	}
	return string(data), nil
}

func bodiesDir(stateDir string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("mail: empty state dir")
	}
	dir := filepath.Join(stateDir, "mail", "bodies")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("mail: create bodies dir: %w", err)
	}
	return dir, nil
}

// ---- Per-view body expansion limits (ADR-0017 item 3) ----

const (
	// ViewBodyLimit is the per-view cap on expanded body text for ordinary
	// messages: 8,000 B.
	ViewBodyLimit = 8000
	// ViewBodyLimitAsk is the per-view cap for ask-kind messages: 16,000 B.
	// A request for action deserves more context on screen.
	ViewBodyLimitAsk = 16000
)

// viewBodyLimit returns the per-view body expansion cap for m: ask-kind
// messages get ViewBodyLimitAsk, everything else ViewBodyLimit.
func viewBodyLimit(m Message) int {
	if m.Kind == "ask" {
		return ViewBodyLimitAsk
	}
	return ViewBodyLimit
}

// truncateUTF8Safe cuts s to at most max bytes without splitting a UTF-8
// rune at the cut.
func truncateUTF8Safe(s string, max int) string {
	if len(s) <= max {
		return s
	}
	i := max
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// expandBodyForView resolves the body text shown for m in a text view: the
// stored body when a BodyRef loads, the inline body otherwise. The result is
// capped at m's per-view limit; longer bodies are cut on a rune boundary and
// end with a truncation notice naming how much stayed in the body store. A
// load failure keeps the safe inline fallback.
func expandBodyForView(m Message, load func(ref string) (string, error)) string {
	body := m.Body
	if m.BodyRef != "" && load != nil {
		if full, err := load(m.BodyRef); err == nil {
			body = full
		} else {
			return m.Body + " [body unavailable]"
		}
	}
	limit := viewBodyLimit(m)
	if len(body) <= limit {
		return body
	}
	shown := truncateUTF8Safe(body, limit)
	return fmt.Sprintf("%s [body truncated: showing %d of %d bytes; the rest stays in the body store]",
		shown, len(shown), len(body))
}

// ---- FormatText ----

// FormatText renders messages as a compact <fleet-mail ...> view for station
// screens and briefs. Attributes are emitted only when set; the body and tag
// values are escaped so a message body cannot inject or close a tag; and
// consecutive duplicate messages fold into one line with an (xN) count. When
// load is non-nil and a message carries BodyRef, the referenced body replaces
// the inline preview within the per-view expansion limit.
func FormatText(msgs []Message, load func(ref string) (string, error)) string {
	text, _ := FormatTextView(msgs, load)
	return text
}

// FormatTextView renders messages like FormatText and additionally returns
// the exact list of shown message IDs, in render order, so callers mark read
// only what was displayed (never unshown items). Every message passed in is
// rendered - folded duplicates count as shown - so the list carries each
// distinct non-empty ID once. Bodies are expanded through load within the
// per-view limits: ViewBodyLimit (8,000 B) for ordinary mail and
// ViewBodyLimitAsk (16,000 B) for asks.
func FormatTextView(msgs []Message, load func(ref string) (string, error)) (string, []string) {
	var b strings.Builder
	var prev renderedMail
	prevCount := 0
	shown := []string{}
	seen := map[string]bool{}
	flushPrev := func() {
		if prevCount > 0 {
			writeMailLine(&b, prev, prevCount)
		}
	}
	for _, m := range msgs {
		cur := renderMail(m, expandBodyForView(m, load))
		if cur.foldKey == prev.foldKey && prevCount > 0 {
			prevCount++
		} else {
			flushPrev()
			prev, prevCount = cur, 1
		}
		if id := strings.TrimSpace(m.ID); id != "" && !seen[id] {
			seen[id] = true
			shown = append(shown, id)
		}
	}
	flushPrev()
	return b.String(), shown
}

// renderedMail is one rendered message plus the key it folds on.
type renderedMail struct {
	foldKey string
	attrs   string // rendered " key=value ..." attribute string
	body    string
}

// renderMail builds the rendered form of one message. The fold key is the
// visible content only, since IDs are unique per message by construction.
func renderMail(m Message, body string) renderedMail {
	options := strings.Join(m.Options, ",")
	var attrs strings.Builder
	for _, kv := range [][2]string{
		{"from", m.From}, {"id", m.ID}, {"kind", m.Kind}, {"options", options}, {"by", m.By},
	} {
		if kv[1] == "" {
			continue
		}
		attrs.WriteString(" " + kv[0] + "=" + escapeTag(kv[1]))
	}
	foldKey := strings.Join([]string{m.From, m.Kind, options, m.By, body}, "\x00")
	return renderedMail{foldKey: foldKey, attrs: attrs.String(), body: body}
}

func writeMailLine(b *strings.Builder, r renderedMail, count int) {
	fmt.Fprintf(b, "<fleet-mail%s>%s</fleet-mail>", r.attrs, escapeTag(r.body))
	if count > 1 {
		fmt.Fprintf(b, " (x%d)", count)
	}
	b.WriteString("\n")
}

// escapeTag neutralizes < and > (and quotes in attributes) so body text or
// attribute values cannot inject or close a fleet-mail tag.
func escapeTag(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// ---- RateLimiter ----

// RateLimiter bounds sends per sender over a sliding one-minute window. The
// clock is injectable for tests.
type RateLimiter struct {
	limit  int
	window time.Duration
	now    func() time.Time
	seen   map[string][]time.Time
}

// NewRateLimiter returns a per-sender limiter allowing limit sends per
// rolling minute. A non-positive limit means DefaultMessagesPerMinute; a nil
// clock means time.Now.
func NewRateLimiter(limit int, clock func() time.Time) *RateLimiter {
	if limit <= 0 {
		limit = DefaultMessagesPerMinute
	}
	if clock == nil {
		clock = time.Now
	}
	return &RateLimiter{limit: limit, window: time.Minute, now: clock, seen: map[string][]time.Time{}}
}

// Allow records one send by sender if it fits the window and reports whether
// it was allowed.
func (r *RateLimiter) Allow(sender string) bool {
	now := r.now()
	cutoff := now.Add(-r.window)
	kept := r.seen[sender][:0]
	for _, ts := range r.seen[sender] {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= r.limit {
		r.seen[sender] = kept
		return false
	}
	r.seen[sender] = append(kept, now)
	return true
}

// ---- Compaction (ADR-0029 P0-2) ----

// ArchiveDirName is the subdirectory of <stateDir>/mail holding rotated
// acknowledged messages, grouped one file per lineage and UTC month.
const ArchiveDirName = "archive"

// CompactAll compacts every active mailbox under stateDir and returns the
// total number of archived messages. A missing mail dir compacts nothing.
func CompactAll(stateDir string, maxAge time.Duration, minBytes int64, now time.Time) (int, error) {
	mailDir := filepath.Join(stateDir, "mail")
	entries, err := os.ReadDir(mailDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("mail: read mail dir: %w", err)
	}
	total := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		// The file stem is the already-sanitized lineage id.
		n, err := CompactMailbox(stateDir, strings.TrimSuffix(entry.Name(), ".jsonl"), maxAge, minBytes, now)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// CompactMailbox rotates acknowledged messages out of the lineage's active
// mailbox into <stateDir>/mail/archive/<lineage>-<YYYY-MM>.jsonl and returns
// the number archived. A message is eligible when it is acknowledged and
// either older than maxAge, or the mailbox exceeds minBytes with acked rows
// holding more than half the file. Unread messages always stay in the active
// mailbox. Archive appends are fsynced and locked before the active mailbox
// is rewritten, so a crash duplicates (never loses) an archived record. A
// clean mailbox performs zero writes.
func CompactMailbox(stateDir, lineageID string, maxAge time.Duration, minBytes int64, now time.Time) (int, error) {
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return 0, err
	}
	id, sanErr := lineage.SanitizeID(lineageID)
	if sanErr != nil {
		return 0, fmt.Errorf("mail: %w", sanErr)
	}

	// Stat before locking: a missing mailbox (or missing mail dir) has
	// nothing to compact, and stat avoids creating the mail dir as a
	// side effect of lock-file creation.
	info, err := os.Stat(mboxPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("mail: stat mailbox %s: %w", mboxPath, err)
	}

	unlock, err := lockMailbox(mboxPath, true)
	if err != nil {
		return 0, err
	}
	defer unlock()

	msgs, err := readAll(mboxPath)
	if err != nil {
		return 0, err
	}
	if len(msgs) == 0 {
		return 0, nil
	}

	acked := 0
	for _, m := range msgs {
		if m.Acked {
			acked++
		}
	}
	ratioTrigger := info.Size() > minBytes && acked*2 > len(msgs)
	ageCutoff := now.Add(-maxAge)

	archive := make([]Message, 0, acked)
	keep := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if !m.Acked {
			keep = append(keep, m)
			continue
		}
		if messageTime(m).Before(ageCutoff) || ratioTrigger {
			archive = append(archive, m)
			continue
		}
		keep = append(keep, m)
	}
	if len(archive) == 0 {
		return 0, nil
	}

	if err := appendArchive(stateDir, id, archive, now); err != nil {
		return 0, err
	}
	if err := writeAllAtomic(mboxPath, keep); err != nil {
		return 0, err
	}
	return len(archive), nil
}

// appendArchive groups rows by UTC month and appends each group to
// <stateDir>/mail/archive/<id>-<YYYY-MM>.jsonl under that file's lock, before
// the active mailbox is rewritten (crash-safe order: archive first).
func appendArchive(stateDir, id string, msgs []Message, now time.Time) error {
	dir := filepath.Join(stateDir, "mail", ArchiveDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mail: create archive dir: %w", err)
	}
	groups := map[string][]Message{}
	for _, m := range msgs {
		key := now.UTC().Format("2006-01")
		if ts, ok := parsedTime(m); ok {
			key = ts.UTC().Format("2006-01")
		}
		groups[key] = append(groups[key], m)
	}
	months := make([]string, 0, len(groups))
	for k := range groups {
		months = append(months, k)
	}
	sort.Strings(months)
	for _, month := range months {
		path := filepath.Join(dir, id+"-"+month+".jsonl")
		if err := appendArchiveFile(path, groups[month]); err != nil {
			return err
		}
	}
	return nil
}

func appendArchiveFile(path string, msgs []Message) error {
	unlock, err := lockMailbox(path, true)
	if err != nil {
		return err
	}
	defer unlock()

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("mail: open archive %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	for _, m := range msgs {
		line, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("mail: marshal archived message: %w", err)
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			return fmt.Errorf("mail: write archive %s: %w", path, err)
		}
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("mail: sync archive %s: %w", path, err)
	}
	return nil
}

// parsedTime reports the message's CreatedAt when it parses as RFC3339.
func parsedTime(m Message) (time.Time, bool) {
	ts, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

// ---- Pruning ----

// PruneOlderThan removes, under each mailbox's flock, messages that are
// acknowledged and older than readAge, and unreferenced body files whose mtime
// is older than bodyAge. Rotated rows under <stateDir>/mail/archive/ prune by
// the same age rule. Unread messages and any body file still referenced by a
// surviving message in either the active mailbox or the archive are never
// pruned. It returns the total number of removed messages and body files. A
// missing mail dir prunes nothing.
func PruneOlderThan(stateDir string, readAge, bodyAge time.Duration, now time.Time) (int, error) {
	mailDir := filepath.Join(stateDir, "mail")
	entries, err := os.ReadDir(mailDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("mail: read mail dir: %w", err)
	}

	removed := 0
	referenced := map[string]bool{}
	readCutoff := now.Add(-readAge)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		mboxPath := filepath.Join(mailDir, entry.Name())
		count, err := pruneMailbox(mboxPath, readCutoff, referenced)
		if err != nil {
			return removed, err
		}
		removed += count
	}

	archiveDir := filepath.Join(mailDir, ArchiveDirName)
	archiveEntries, err := os.ReadDir(archiveDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return removed, fmt.Errorf("mail: read archive dir: %w", err)
	}
	for _, entry := range archiveEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		count, err := pruneArchiveFile(filepath.Join(archiveDir, entry.Name()), readCutoff, referenced)
		if err != nil {
			return removed, err
		}
		removed += count
	}

	bodyCutoff := now.Add(-bodyAge)
	bodies := filepath.Join(mailDir, "bodies")
	bodyEntries, err := os.ReadDir(bodies)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return removed, nil
		}
		return removed, fmt.Errorf("mail: read bodies dir: %w", err)
	}
	for _, entry := range bodyEntries {
		if entry.IsDir() {
			continue
		}
		if referenced[entry.Name()] {
			continue
		}
		path := filepath.Join(bodies, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			continue // raced away; nothing to prune
		}
		if !info.ModTime().Before(bodyCutoff) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("mail: prune body %s: %w", path, err)
		}
		removed++
	}
	return removed, nil
}

func pruneMailbox(mboxPath string, readCutoff time.Time, referenced map[string]bool) (int, error) {
	unlock, err := lockMailbox(mboxPath, true)
	if err != nil {
		return 0, err
	}
	defer unlock()

	msgs, err := readAll(mboxPath)
	if err != nil {
		return 0, err
	}
	kept := make([]Message, 0, len(msgs))
	removed := 0
	for _, m := range msgs {
		if m.Acked && messageTime(m).Before(readCutoff) {
			removed++
			continue
		}
		if ref := strings.TrimSpace(m.BodyRef); ref != "" {
			referenced[ref] = true
		}
		kept = append(kept, m)
	}
	if removed == 0 {
		return 0, nil
	}
	if err := writeAllAtomic(mboxPath, kept); err != nil {
		return 0, err
	}
	return removed, nil
}

// pruneArchiveFile drops archived rows older than readCutoff under the
// archive file's own lock, records surviving body references, and removes the
// file entirely when nothing survives. Rows with unparseable timestamps sort
// to the far future and are never pruned.
func pruneArchiveFile(path string, readCutoff time.Time, referenced map[string]bool) (int, error) {
	unlock, err := lockMailbox(path, true)
	if err != nil {
		return 0, err
	}
	defer unlock()

	msgs, err := readAll(path)
	if err != nil {
		return 0, err
	}
	kept := make([]Message, 0, len(msgs))
	removed := 0
	for _, m := range msgs {
		if m.Acked && messageTime(m).Before(readCutoff) {
			removed++
			continue
		}
		if ref := strings.TrimSpace(m.BodyRef); ref != "" {
			referenced[ref] = true
		}
		kept = append(kept, m)
	}
	if removed == 0 {
		return 0, nil
	}
	if len(kept) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("mail: remove empty archive %s: %w", path, err)
		}
		_ = os.Remove(path + ".lock")
		return removed, nil
	}
	if err := writeAllAtomic(path, kept); err != nil {
		return removed, err
	}
	return removed, nil
}

// messageTime parses CreatedAt; unparseable timestamps sort to the far future
// so they are never pruned by accident.
func messageTime(m Message) time.Time {
	ts, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		return time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	}
	return ts
}
