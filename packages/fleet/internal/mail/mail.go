// Package mail manages durable per-lineage JSONL mailboxes with file locking.
package mail

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/lineage"
)

// ErrNotFound is returned when a requested message ID does not exist in a mailbox.
var ErrNotFound = errors.New("mail message not found")

// Message is one async mail item stored in a lineage's JSONL mailbox.
type Message struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	To        string `json:"to"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	Delivered bool   `json:"delivered"`
	Acked     bool   `json:"acked"`

	// ADR-0017 extensions. All optional; older messages leave them unset.
	Kind      string     `json:"kind,omitempty"`
	Options   []string   `json:"options,omitempty"`
	ReplyTo   string     `json:"reply_to,omitempty"`
	By        string     `json:"by,omitempty"`
	BodyRef   string     `json:"body_ref,omitempty"`
	DeliverAt *time.Time `json:"deliver_at,omitempty"`

	// PeerRef optionally records the fleet peer key a notice is about
	// (ADR-0029 §1.3: station wake notices stamp the lineage key so parents
	// can correlate wakes with peers). Additive and omitempty; the mail
	// schema_version is unchanged.
	PeerRef string `json:"peer_ref,omitempty"`
}

// IsDue reports whether msg is eligible for delivery at now.
// Messages without DeliverAt are immediately due.
func IsDue(m Message, now time.Time) bool {
	return m.DeliverAt == nil || !now.Before(*m.DeliverAt)
}

// Path returns the JSONL mailbox path for lineageID under stateDir.
func Path(stateDir, lineageID string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("mail: empty state dir")
	}
	id, err := lineage.SanitizeID(lineageID)
	if err != nil {
		return "", fmt.Errorf("mail: %w", err)
	}
	return filepath.Join(stateDir, "mail", id+".jsonl"), nil
}

// Remove deletes a lineage's mailbox file and lock file if present. Missing
// mailboxes are ignored cleanly (returns nil).
func Remove(stateDir, lineageID string) error {
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return err
	}
	if err := os.Remove(mboxPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("mail: remove mailbox %s: %w", mboxPath, err)
	}
	_ = os.Remove(mboxPath + ".lock")
	return nil
}

// Append appends msg to the lineage's durable JSONL mailbox under an exclusive
// per-mailbox flock. Empty ID and CreatedAt fields are populated automatically.
func Append(stateDir, lineageID string, msg Message) (Message, error) {
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return Message{}, err
	}
	if err := os.MkdirAll(filepath.Dir(mboxPath), 0o700); err != nil {
		return Message{}, fmt.Errorf("mail: create dir: %w", err)
	}
	if strings.TrimSpace(msg.ID) == "" {
		msg.ID = newMessageID()
	}
	if strings.TrimSpace(msg.CreatedAt) == "" {
		msg.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := Validate(msg); err != nil {
		return Message{}, err
	}

	line, err := json.Marshal(msg)
	if err != nil {
		return Message{}, fmt.Errorf("mail: marshal message: %w", err)
	}
	line = append(line, '\n')

	unlock, err := lockMailbox(mboxPath, true)
	if err != nil {
		return Message{}, err
	}
	defer unlock()

	f, err := os.OpenFile(mboxPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return Message{}, fmt.Errorf("mail: open mailbox %s: %w", mboxPath, err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return Message{}, fmt.Errorf("mail: write mailbox %s: %w", mboxPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return Message{}, fmt.Errorf("mail: sync mailbox %s: %w", mboxPath, err)
	}
	if err := f.Close(); err != nil {
		return Message{}, fmt.Errorf("mail: close mailbox %s: %w", mboxPath, err)
	}
	return msg, nil
}

// Inbox reads messages from the lineage's JSONL mailbox. A missing mailbox
// returns an empty slice and nil error. When unreadOnly is true, only messages
// with Acked == false are returned.
func Inbox(stateDir, lineageID string, unreadOnly bool) ([]Message, error) {
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(mboxPath), 0o700); err != nil {
		// If the dir doesn't exist yet and can't be created only fail when reading.
		if _, statErr := os.Stat(mboxPath); errors.Is(statErr, fs.ErrNotExist) {
			return []Message{}, nil
		}
		return nil, fmt.Errorf("mail: create dir: %w", err)
	}

	unlock, err := lockMailbox(mboxPath, false)
	if err != nil {
		return nil, err
	}
	defer unlock()

	msgs, err := readAll(mboxPath)
	if err != nil {
		return nil, err
	}
	if !unreadOnly {
		return msgs, nil
	}
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if !m.Acked {
			out = append(out, m)
		}
	}
	return out, nil
}

// MarkDelivered marks the message with id as delivered atomically under the
// per-mailbox flock.
func MarkDelivered(stateDir, lineageID, id string) error {
	return updateMessage(stateDir, lineageID, id, func(m *Message) {
		m.Delivered = true
	})
}

// Ack marks the message with id as acknowledged (and delivered) atomically
// under the per-mailbox flock. After the ack lands durably, a mailbox over
// the compaction threshold (DefaultCompactBytes, overridable via
// FLEET_MAIL_COMPACT_BYTES) is compacted opportunistically (ADR-0029 P0-2);
// compaction problems never fail the ack itself.
func Ack(stateDir, lineageID, id string) error {
	if err := updateMessage(stateDir, lineageID, id, func(m *Message) {
		m.Delivered = true
		m.Acked = true
	}); err != nil {
		return err
	}
	compactIfLarge(stateDir, lineageID, os.Getenv)
	return nil
}

// compactThresholdBytes returns the active-mailbox size above which Ack
// compacts opportunistically. A malformed or non-positive override is ignored
// (the default stands) rather than disabling compaction silently.
func compactThresholdBytes(getenv func(string) string) int64 {
	if getenv == nil {
		getenv = os.Getenv
	}
	if raw := strings.TrimSpace(getenv(CompactionThresholdEnv)); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return DefaultCompactBytes
}

func compactIfLarge(stateDir, lineageID string, getenv func(string) string) {
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return
	}
	info, err := os.Stat(mboxPath)
	if err != nil || info.Size() <= compactThresholdBytes(getenv) {
		return
	}
	_, _ = CompactMailbox(stateDir, lineageID, DefaultCompactAge, compactThresholdBytes(getenv), time.Now().UTC())
}

func updateMessage(stateDir, lineageID, id string, mutate func(*Message)) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("mail: empty message id: %w", ErrNotFound)
	}
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(mboxPath), 0o700); err != nil {
		return fmt.Errorf("mail: create dir: %w", err)
	}

	unlock, err := lockMailbox(mboxPath, true)
	if err != nil {
		return err
	}
	defer unlock()

	msgs, err := readAll(mboxPath)
	if err != nil {
		return err
	}

	found := false
	for i := range msgs {
		if msgs[i].ID == id {
			mutate(&msgs[i])
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("mail: message %q in lineage %q: %w", id, lineageID, ErrNotFound)
	}

	return writeAllAtomic(mboxPath, msgs)
}

func readAll(mboxPath string) ([]Message, error) {
	f, err := os.Open(mboxPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Message{}, nil
		}
		return nil, fmt.Errorf("mail: open mailbox %s: %w", mboxPath, err)
	}
	defer func() { _ = f.Close() }()

	msgs := []Message{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var m Message
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, fmt.Errorf("mail: parse %s line %d: %w", mboxPath, lineNo, err)
		}
		msgs = append(msgs, m)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("mail: read mailbox %s: %w", mboxPath, err)
	}
	return msgs, nil
}

func writeAllAtomic(mboxPath string, msgs []Message) error {
	dir := filepath.Dir(mboxPath)
	tmp, err := os.CreateTemp(dir, filepath.Base(mboxPath)+".*.tmp")
	if err != nil {
		return fmt.Errorf("mail: create temp mailbox: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriter(tmp)
	for _, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			_ = tmp.Close()
			return fmt.Errorf("mail: marshal message: %w", err)
		}
		if _, err := bw.Write(b); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("mail: write temp mailbox: %w", err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("mail: write temp mailbox newline: %w", err)
		}
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mail: flush temp mailbox: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mail: sync temp mailbox: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("mail: close temp mailbox: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("mail: chmod temp mailbox: %w", err)
	}
	if err := os.Rename(tmpPath, mboxPath); err != nil {
		return fmt.Errorf("mail: rename mailbox %s: %w", mboxPath, err)
	}
	cleanup = false
	return nil
}

func lockMailbox(mboxPath string, exclusive bool) (func(), error) {
	lockPath := mboxPath + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("mail: open lock %s: %w", lockPath, err)
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), mode); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("mail: flock %s: %w", lockPath, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func newMessageID() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("m-%d", time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("m-%d-%s", time.Now().UTC().UnixNano(), hex.EncodeToString(buf[:]))
}
