// Package startqueue implements a pure, stdlib-only FIFO start queue backed by
// atomic per-entry JSON files under <stateDir>/queue/ (ADR-0018 §3).
package startqueue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// QueueSubdir is the directory name under stateDir holding queued starts.
	QueueSubdir = "queue"
	// CorruptSubdir holds quarantined corrupt queue files under <stateDir>/queue/.
	CorruptSubdir = "corrupt"
)

var (
	// ErrNotFound is returned when Remove targets an unknown queue entry ID.
	ErrNotFound = errors.New("startqueue: entry not found")
	// ErrEmptyBucket is returned when Enqueue specifies no resource bucket.
	ErrEmptyBucket = errors.New("startqueue: at least one resource bucket is required")
	// ErrInvalidEntry is returned when an entry fails basic validation.
	ErrInvalidEntry = errors.New("startqueue: invalid entry")
)

var globalSeq atomic.Int64

// Entry represents a single queued fleet start waiting on a slot limit.
type Entry struct {
	ID         string   `json:"id"`
	Seq        int64    `json:"seq"`
	Buckets    []string `json:"buckets"`
	Reason     string   `json:"reason,omitempty"`
	Lane       string   `json:"lane,omitempty"`
	Scope      string   `json:"scope,omitempty"`
	Lineage    string   `json:"lineage,omitempty"`
	Parent     string   `json:"parent,omitempty"`
	Args       []string `json:"args,omitempty"`
	Task       string   `json:"task,omitempty"`
	EnqueuedAt string   `json:"enqueued_at"`
}

// CorruptEntry describes a corrupt queue file encountered during a scan.
type CorruptEntry struct {
	Path   string
	Target string // quarantined destination path, empty if rename failed
	Err    error
}

// ListResult holds valid entries in FIFO order and any corrupt files skipped.
type ListResult struct {
	Entries []Entry
	Corrupt []CorruptEntry
}

// Store persists FIFO start queue entries as atomic per-entry JSON files.
type Store struct {
	mu  sync.Mutex
	dir string
	now func() time.Time
}

// Dir returns the queue directory path under stateDir.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, QueueSubdir)
}

// NewStore returns a Store rooted at <stateDir>/queue/.
func NewStore(stateDir string) *Store {
	return &Store{
		dir: Dir(stateDir),
		now: time.Now,
	}
}

// BucketLocalTabs returns the queue bucket key for a local_tabs slot limit.
func BucketLocalTabs(scope string) string {
	s := strings.Trim(strings.TrimSpace(scope), "/")
	if s == "" {
		s = "root"
	}
	return "local_tabs:" + s
}

// BucketChildren returns the queue bucket key for a lineage children slot limit.
func BucketChildren(lineage string) string {
	l := strings.TrimSpace(lineage)
	if l == "" {
		l = "root"
	}
	return "children:" + l
}

// Enqueue validates e, assigns a monotonic sequence and ID (if empty), and
// writes it atomically to <stateDir>/queue/<seq>-<id>.json.
func (s *Store) Enqueue(e Entry) (Entry, error) {
	buckets, err := normalizeBuckets(e.Buckets)
	if err != nil {
		return Entry{}, err
	}
	e.Buckets = buckets

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return Entry{}, fmt.Errorf("startqueue: mkdir %s: %w", s.dir, err)
	}

	seq := s.nextSeqLocked()
	e.Seq = seq
	if strings.TrimSpace(e.ID) == "" {
		e.ID = fmt.Sprintf("q-%d", seq)
	} else {
		e.ID = sanitizeID(e.ID)
	}
	if e.EnqueuedAt == "" {
		e.EnqueuedAt = s.now().UTC().Format(time.RFC3339Nano)
	}

	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return Entry{}, fmt.Errorf("startqueue: marshal entry: %w", err)
	}
	data = append(data, '\n')

	finalPath := filepath.Join(s.dir, entryFilename(e.Seq, e.ID))
	if err := writeAtomic(s.dir, finalPath, data); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// List returns valid entries in FIFO order matching bucket (or all entries if
// bucket is empty). Corrupt JSON files are quarantined to corrupt/ and reported
// in ListResult.Corrupt.
func (s *Store) List(bucket string) (ListResult, error) {
	bucket = strings.TrimSpace(bucket)
	records, corrupt, err := s.scan()
	if err != nil {
		return ListResult{}, err
	}
	var out []Entry
	for _, r := range records {
		if bucket == "" || hasBucket(r.entry.Buckets, bucket) {
			out = append(out, r.entry)
		}
	}
	return ListResult{Entries: out, Corrupt: corrupt}, nil
}

// Peek returns the oldest queued entry matching bucket without removing it.
func (s *Store) Peek(bucket string) (Entry, bool, error) {
	res, err := s.List(bucket)
	if err != nil {
		return Entry{}, false, err
	}
	if len(res.Entries) == 0 {
		return Entry{}, false, nil
	}
	return res.Entries[0], true, nil
}

// PopNext removes and returns the oldest queued entry matching bucket.
// If another caller removes the head entry concurrently, it retries with the
// next entry in FIFO order.
func (s *Store) PopNext(bucket string) (Entry, bool, error) {
	bucket = strings.TrimSpace(bucket)
	for {
		records, _, err := s.scan()
		if err != nil {
			return Entry{}, false, err
		}
		var target *diskRecord
		for i := range records {
			if bucket == "" || hasBucket(records[i].entry.Buckets, bucket) {
				target = &records[i]
				break
			}
		}
		if target == nil {
			return Entry{}, false, nil
		}
		err = os.Remove(target.path)
		if err == nil {
			return target.entry, true, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return Entry{}, false, fmt.Errorf("startqueue: remove %s: %w", target.path, err)
	}
}

// Remove deletes the queued entry with the given ID.
func (s *Store) Remove(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	records, _, err := s.scan()
	if err != nil {
		return err
	}
	for _, r := range records {
		if r.entry.ID == id {
			if err := os.Remove(r.path); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return ErrNotFound
				}
				return fmt.Errorf("startqueue: remove %s: %w", r.path, err)
			}
			return nil
		}
	}
	return ErrNotFound
}

// HasPending reports whether at least one entry is queued for bucket.
func (s *Store) HasPending(bucket string) (bool, error) {
	_, ok, err := s.Peek(bucket)
	return ok, err
}

type diskRecord struct {
	path  string
	entry Entry
}

func (s *Store) scan() ([]diskRecord, []CorruptEntry, error) {
	dirEntries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("startqueue: read dir %s: %w", s.dir, err)
	}

	var records []diskRecord
	var corrupt []CorruptEntry
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(s.dir, name)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			target := s.quarantine(path, name)
			corrupt = append(corrupt, CorruptEntry{Path: path, Target: target, Err: readErr})
			continue
		}
		var e Entry
		if jErr := json.Unmarshal(data, &e); jErr != nil {
			target := s.quarantine(path, name)
			corrupt = append(corrupt, CorruptEntry{Path: path, Target: target, Err: jErr})
			continue
		}
		if strings.TrimSpace(e.ID) == "" || len(e.Buckets) == 0 {
			target := s.quarantine(path, name)
			corrupt = append(corrupt, CorruptEntry{Path: path, Target: target, Err: ErrInvalidEntry})
			continue
		}
		records = append(records, diskRecord{path: path, entry: e})
	}

	sort.Slice(records, func(i, j int) bool {
		a, b := records[i].entry, records[j].entry
		if a.Seq != b.Seq {
			return a.Seq < b.Seq
		}
		if a.EnqueuedAt != b.EnqueuedAt {
			return a.EnqueuedAt < b.EnqueuedAt
		}
		return a.ID < b.ID
	})
	return records, corrupt, nil
}

func (s *Store) quarantine(src, name string) string {
	corruptDir := filepath.Join(s.dir, CorruptSubdir)
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		return ""
	}
	dst := filepath.Join(corruptDir, name)
	if _, err := os.Stat(dst); err == nil {
		base := strings.TrimSuffix(name, ".json")
		dst = filepath.Join(corruptDir, fmt.Sprintf("%s-%d.json", base, s.now().UnixNano()))
	}
	if err := os.Rename(src, dst); err != nil {
		return ""
	}
	return dst
}

func (s *Store) nextSeqLocked() int64 {
	candidate := s.now().UnixNano()
	for {
		prev := globalSeq.Load()
		if candidate <= prev {
			candidate = prev + 1
		}
		if globalSeq.CompareAndSwap(prev, candidate) {
			return candidate
		}
	}
}

func normalizeBuckets(buckets []string) ([]string, error) {
	seen := make(map[string]bool, len(buckets))
	var out []string
	for _, b := range buckets {
		b = strings.TrimSpace(b)
		if b == "" || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	if len(out) == 0 {
		return nil, ErrEmptyBucket
	}
	return out, nil
}

func hasBucket(buckets []string, target string) bool {
	for _, b := range buckets {
		if b == target {
			return true
		}
	}
	return false
}

func sanitizeID(id string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(id) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return fmt.Sprintf("q-%d", time.Now().UnixNano())
	}
	return b.String()
}

func entryFilename(seq int64, id string) string {
	return fmt.Sprintf("%020d-%s.json", seq, sanitizeID(id))
}

func writeAtomic(dir, finalPath string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".startqueue-*.tmp")
	if err != nil {
		return fmt.Errorf("startqueue: create temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("startqueue: write temp: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("startqueue: chmod temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("startqueue: close temp: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("startqueue: rename %s -> %s: %w", tmpPath, finalPath, err)
	}
	cleanup = false
	return nil
}
