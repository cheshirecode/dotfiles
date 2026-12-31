package station

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// DefaultDispatchLeaseTTL is the default lease duration for an in-flight
	// dispatch claim before another coordinator may reclaim it.
	DefaultDispatchLeaseTTL = 5 * time.Minute

	// DefaultDispatchMaxEntries bounds persisted dispatch ledger entries.
	DefaultDispatchMaxEntries = 512

	// DispatchStateLeased marks an in-flight claimed dispatch item.
	DispatchStateLeased = "leased"

	// DispatchStateCompleted marks a finished dispatch item that must not be
	// re-dispatched even after the original lease window has passed.
	DispatchStateCompleted = "completed"
)

// DispatchKey uniquely identifies one dispatchable event.
type DispatchKey struct {
	LaneID        string `json:"lane_id"`
	TerminalState string `json:"terminal_state"`
	ItemID        string `json:"item_id"`
	HeadSHA       string `json:"head_sha"`
}

// String returns the canonical string key used for indexing and persistence.
// Fields are trimmed and joined with ASCII unit separator (0x1f) so values
// containing ':', '/', or whitespace cannot collide.
func (k DispatchKey) String() string {
	return strings.Join([]string{
		strings.TrimSpace(k.LaneID),
		strings.TrimSpace(k.TerminalState),
		strings.TrimSpace(k.ItemID),
		strings.TrimSpace(k.HeadSHA),
	}, "\x1f")
}

// DispatchEntry is the persisted state of one claimed dispatch key.
type DispatchEntry struct {
	Key         DispatchKey `json:"key"`
	State       string      `json:"state"`
	ClaimedAt   time.Time   `json:"claimed_at"`
	LeaseUntil  time.Time   `json:"lease_until,omitempty"`
	CompletedAt *time.Time  `json:"completed_at,omitempty"`
	UpdatedAt   time.Time   `json:"updated_at"`
	Owner       string      `json:"owner,omitempty"`
}

// DispatchLedgerOptions configures a DispatchLedger. Zero LeaseTTL and
// MaxEntries fall back to defaults. An empty StatePath keeps the ledger in
// memory only.
type DispatchLedgerOptions struct {
	StatePath  string
	LeaseTTL   time.Duration
	MaxEntries int
	Now        func() time.Time
}

type dispatchLedgerEnvelope struct {
	SchemaVersion *int                      `json:"schema_version"`
	Entries       map[string]*DispatchEntry `json:"entries"`
}

// DispatchLedger is a persisted, flock-synchronized, idempotent ledger keyed
// on (lane_id, terminal_state, item_id, head_sha) so duplicate cmdReport
// delivery or coordinator handover never double-dispatches the same item.
type DispatchLedger struct {
	mu         sync.Mutex
	path       string
	leaseTTL   time.Duration
	maxEntries int
	now        func() time.Time
	entries    map[string]*DispatchEntry
}

// NewDispatchLedger constructs a DispatchLedger and loads any existing state
// from opts.StatePath.
func NewDispatchLedger(opts DispatchLedgerOptions) *DispatchLedger {
	if opts.LeaseTTL <= 0 {
		opts.LeaseTTL = DefaultDispatchLeaseTTL
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = DefaultDispatchMaxEntries
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	l := &DispatchLedger{
		path:       strings.TrimSpace(opts.StatePath),
		leaseTTL:   opts.LeaseTTL,
		maxEntries: opts.MaxEntries,
		now:        now,
		entries:    map[string]*DispatchEntry{},
	}
	if l.path != "" {
		l.mu.Lock()
		_ = withPathLock(l.path, syscall.LOCK_SH, false, l.loadLocked)
		l.mu.Unlock()
	}
	return l
}

// Claim attempts to acquire an idempotent dispatch lease for key.
// It returns (true, nil) on first claim or reclaim after lease expiry,
// (false, nil) when key is currently leased or already completed, and
// (false, err) on state read/write/corruption errors (failing closed).
func (l *DispatchLedger) Claim(key DispatchKey, owner string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now().UTC()
	id := key.String()
	claimed := false

	update := func() error {
		if l.path != "" {
			if err := l.loadLocked(); err != nil {
				return err
			}
		}
		if cur := l.entries[id]; cur != nil {
			switch cur.State {
			case DispatchStateCompleted:
				return nil
			case DispatchStateLeased:
				if now.Before(cur.LeaseUntil) {
					return nil
				}
			}
		}
		l.entries[id] = &DispatchEntry{
			Key:        key,
			State:      DispatchStateLeased,
			ClaimedAt:  now,
			LeaseUntil: now.Add(l.leaseTTL),
			UpdatedAt:  now,
			Owner:      strings.TrimSpace(owner),
		}
		l.evictLocked(id, now)
		if l.path != "" {
			if err := l.saveLocked(); err != nil {
				return err
			}
		}
		claimed = true
		return nil
	}

	var err error
	if l.path != "" {
		err = withPathLock(l.path, syscall.LOCK_EX, true, update)
	} else {
		err = update()
	}
	if err != nil {
		return false, err
	}
	return claimed, nil
}

// Complete marks key as completed so duplicate deliveries are rejected even
// after the original lease expires.
func (l *DispatchLedger) Complete(key DispatchKey) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now().UTC()
	id := key.String()

	update := func() error {
		if l.path != "" {
			if err := l.loadLocked(); err != nil {
				return err
			}
		}
		cur := l.entries[id]
		if cur == nil {
			cur = &DispatchEntry{
				Key:       key,
				ClaimedAt: now,
			}
			l.entries[id] = cur
		}
		cur.State = DispatchStateCompleted
		cur.LeaseUntil = time.Time{}
		completed := now
		cur.CompletedAt = &completed
		cur.UpdatedAt = now
		l.evictLocked(id, now)
		if l.path != "" {
			return l.saveLocked()
		}
		return nil
	}

	if l.path != "" {
		return withPathLock(l.path, syscall.LOCK_EX, true, update)
	}
	return update()
}

// Release deletes an active leased entry so an aborted dispatch may be retried
// immediately without waiting for LeaseTTL. Completed entries are preserved.
func (l *DispatchLedger) Release(key DispatchKey) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	id := key.String()
	update := func() error {
		if l.path != "" {
			if err := l.loadLocked(); err != nil {
				return err
			}
		}
		cur := l.entries[id]
		if cur == nil || cur.State == DispatchStateCompleted {
			return nil
		}
		delete(l.entries, id)
		if l.path != "" {
			return l.saveLocked()
		}
		return nil
	}

	if l.path != "" {
		return withPathLock(l.path, syscall.LOCK_EX, true, update)
	}
	return update()
}

// Get returns a copy of the persisted entry for key, if present.
func (l *DispatchLedger) Get(key DispatchKey) (DispatchEntry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.path != "" {
		if err := withPathLock(l.path, syscall.LOCK_SH, false, l.loadLocked); err != nil {
			return DispatchEntry{}, false, err
		}
	}
	cur := l.entries[key.String()]
	if cur == nil {
		return DispatchEntry{}, false, nil
	}
	cp := *cur
	if cur.CompletedAt != nil {
		t := *cur.CompletedAt
		cp.CompletedAt = &t
	}
	return cp, true, nil
}

// Len returns the current number of entries in the ledger (reloading from disk
// when backed by StatePath).
func (l *DispatchLedger) Len() (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.path != "" {
		if err := withPathLock(l.path, syscall.LOCK_SH, false, l.loadLocked); err != nil {
			return 0, err
		}
	}
	return len(l.entries), nil
}

// evictLocked bounds l.entries to l.maxEntries. Eviction order:
//  1. expired leases (tier 0)
//  2. completed entries (tier 1)
//  3. active leases (tier 2)
//
// Within each tier, the oldest UpdatedAt (tie-break by key) is dropped.
// protectID is never evicted by the call that just updated it.
func (l *DispatchLedger) evictLocked(protectID string, now time.Time) {
	if l.maxEntries <= 0 {
		return
	}
	for len(l.entries) > l.maxEntries {
		var (
			victimID   string
			victimTier int
			victimTime time.Time
			haveVictim bool
		)
		for id, entry := range l.entries {
			if id == protectID {
				continue
			}
			tier := dispatchEvictTier(entry, now)
			var at time.Time
			if entry != nil {
				at = entry.UpdatedAt
			}
			if !haveVictim ||
				tier < victimTier ||
				(tier == victimTier && (at.Before(victimTime) || (at.Equal(victimTime) && id < victimID))) {
				victimID = id
				victimTier = tier
				victimTime = at
				haveVictim = true
			}
		}
		if !haveVictim {
			break
		}
		delete(l.entries, victimID)
	}
}

func dispatchEvictTier(entry *DispatchEntry, now time.Time) int {
	if entry == nil {
		return 0
	}
	if entry.State == DispatchStateLeased && !now.Before(entry.LeaseUntil) {
		return 0
	}
	if entry.State == DispatchStateCompleted {
		return 1
	}
	return 2
}

func (l *DispatchLedger) loadLocked() error {
	if l.path == "" {
		return nil
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			l.entries = map[string]*DispatchEntry{}
			return nil
		}
		return fmt.Errorf("station: read dispatch ledger %s: %w", l.path, err)
	}
	var env dispatchLedgerEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("station: parse dispatch ledger %s: %w", l.path, err)
	}
	if env.SchemaVersion == nil {
		return fmt.Errorf("station: dispatch ledger %s missing schema_version (want %d)", l.path, SchemaVersion)
	}
	if err := CheckSchemaVersion(*env.SchemaVersion); err != nil {
		return fmt.Errorf("station: dispatch ledger %s: %w", l.path, err)
	}
	if env.Entries == nil {
		l.entries = map[string]*DispatchEntry{}
	} else {
		l.entries = env.Entries
	}
	return nil
}

func (l *DispatchLedger) saveLocked() error {
	ver := SchemaVersion
	return writeAtomicJSON(l.path, "dispatch-ledger.*.tmp", dispatchLedgerEnvelope{
		SchemaVersion: &ver,
		Entries:       l.entries,
	})
}

// writeAtomicJSON marshals v as indented JSON and replaces path atomically
// (CreateTemp + Write + Sync + Close + Chmod 0600 + Rename).
func writeAtomicJSON(path, tmpPattern string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("station: create state dir %s: %w", dir, err)
	}
	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("station: marshal state %s: %w", path, err)
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return fmt.Errorf("station: temp state %s: %w", path, err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: write state %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: sync state %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: close state %s: %w", path, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: chmod state %s: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: rename state %s: %w", path, err)
	}
	return nil
}
