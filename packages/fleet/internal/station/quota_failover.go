package station

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// QuotaFailoverEntry records the persisted failover latch metadata for one
// lineage or coordinator peer (ADR-0028). Provider and harness names are
// stored generically as supplied by configuration or callers.
type QuotaFailoverEntry struct {
	FailedOver  bool      `json:"failed_over"`
	Provider    string    `json:"provider,omitempty"`
	FromHarness string    `json:"from_harness,omitempty"`
	ToHarness   string    `json:"to_harness,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

type quotaFailoverEnvelope struct {
	SchemaVersion *int                          `json:"schema_version"`
	FailedOver    bool                          `json:"failed_over"`
	Peers         map[string]bool               `json:"peers,omitempty"`
	Entries       map[string]QuotaFailoverEntry `json:"entries,omitempty"`
	LastCutoverAt map[string]time.Time          `json:"last_cutover_at,omitempty"`
	UpdatedAt     time.Time                     `json:"updated_at,omitempty"`
}

func (s *Server) quotaFailoverPath() string {
	if strings.TrimSpace(s.stateDir) == "" {
		return ""
	}
	return filepath.Join(s.stateDir, "quota", "failover.json")
}

// loadQuotaFailoverLocked restores persisted quota failover latch state under
// s.quotaMu. Missing files are ignored; unsupported schema versions are logged
// and rejected per ADR-0027 §5.
func (s *Server) loadQuotaFailoverLocked() {
	p := s.quotaFailoverPath()
	if p == "" {
		return
	}
	err := withPathLock(p, syscall.LOCK_SH, false, func() error {
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			if errors.Is(rerr, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("station: read quota failover state %s: %w", p, rerr)
		}
		var env quotaFailoverEnvelope
		if uerr := json.Unmarshal(data, &env); uerr != nil {
			return fmt.Errorf("station: parse quota failover state %s: %w", p, uerr)
		}
		if env.SchemaVersion == nil {
			return fmt.Errorf("station: quota failover state %s missing schema_version (want %d)", p, SchemaVersion)
		}
		if verr := CheckSchemaVersion(*env.SchemaVersion); verr != nil {
			return fmt.Errorf("station: quota failover state %s: %w", p, verr)
		}
		s.quotaFailedOver = env.FailedOver
		if env.Peers != nil {
			peers := make(map[string]bool, len(env.Peers))
			for k, v := range env.Peers {
				peers[k] = v
			}
			s.quotaPeerFailedOver = peers
		}
		if env.Entries != nil {
			entries := make(map[string]QuotaFailoverEntry, len(env.Entries))
			for k, v := range env.Entries {
				entries[k] = v
			}
			s.quotaPeerEntries = entries
		}
		if env.LastCutoverAt != nil {
			last := make(map[string]time.Time, len(env.LastCutoverAt))
			for k, v := range env.LastCutoverAt {
				last[k] = v
			}
			s.quotaPeerLastCutover = last
		}
		return nil
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
	}
}

// saveQuotaFailoverLocked atomically persists the current quota failover latch
// state under s.quotaMu.
func (s *Server) saveQuotaFailoverLocked() error {
	p := s.quotaFailoverPath()
	if p == "" {
		return nil
	}
	ver := SchemaVersion
	var peers map[string]bool
	if len(s.quotaPeerFailedOver) > 0 {
		peers = make(map[string]bool, len(s.quotaPeerFailedOver))
		for k, v := range s.quotaPeerFailedOver {
			peers[k] = v
		}
	}
	var entries map[string]QuotaFailoverEntry
	if len(s.quotaPeerEntries) > 0 {
		entries = make(map[string]QuotaFailoverEntry, len(s.quotaPeerEntries))
		for k, v := range s.quotaPeerEntries {
			entries[k] = v
		}
	}
	var lastCutover map[string]time.Time
	if len(s.quotaPeerLastCutover) > 0 {
		lastCutover = make(map[string]time.Time, len(s.quotaPeerLastCutover))
		for k, v := range s.quotaPeerLastCutover {
			lastCutover[k] = v
		}
	}
	env := quotaFailoverEnvelope{
		SchemaVersion: &ver,
		FailedOver:    s.quotaFailedOver,
		Peers:         peers,
		Entries:       entries,
		LastCutoverAt: lastCutover,
		UpdatedAt:     s.nowFunc().UTC(),
	}
	return withPathLock(p, syscall.LOCK_EX, true, func() error {
		return writeAtomicJSON(p, "failover.*.tmp", env)
	})
}

// SetQuotaFailover latches a lineage as failed over with generic
// provider/harness metadata and persists it atomically under StateDir.
func (s *Server) SetQuotaFailover(lineage string, entry QuotaFailoverEntry) error {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quotaPeerFailedOver == nil {
		s.quotaPeerFailedOver = map[string]bool{}
	}
	if s.quotaPeerEntries == nil {
		s.quotaPeerEntries = map[string]QuotaFailoverEntry{}
	}
	entry.FailedOver = true
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = s.nowFunc().UTC()
	}
	if lineage != "" {
		s.quotaPeerFailedOver[lineage] = true
		s.quotaPeerEntries[lineage] = entry
	}
	s.quotaFailedOver = true
	return s.saveQuotaFailoverLocked()
}

// ClearQuotaFailover clears the failover latch for lineage (or all lineages
// when lineage is empty), recomputes the aggregate latch, and persists the
// cleared state atomically under StateDir.
func (s *Server) ClearQuotaFailover(lineage string) error {
	lineage = strings.TrimSpace(lineage)
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if lineage == "" {
		s.quotaFailedOver = false
		s.quotaPeerFailedOver = map[string]bool{}
		s.quotaPeerEntries = map[string]QuotaFailoverEntry{}
		s.quotaPeerLastCutover = map[string]time.Time{}
		return s.saveQuotaFailoverLocked()
	}
	if s.quotaPeerFailedOver != nil {
		delete(s.quotaPeerFailedOver, lineage)
	}
	if s.quotaPeerEntries != nil {
		delete(s.quotaPeerEntries, lineage)
	}
	if s.quotaPeerLastCutover != nil {
		delete(s.quotaPeerLastCutover, lineage)
	}
	any := false
	for _, v := range s.quotaPeerFailedOver {
		if v {
			any = true
			break
		}
	}
	s.quotaFailedOver = any
	return s.saveQuotaFailoverLocked()
}

// QuotaFailoverSnapshot returns the aggregate failover latch and a copy of
// any per-lineage failover entries currently held by the server.
func (s *Server) QuotaFailoverSnapshot() (bool, map[string]QuotaFailoverEntry) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	var entries map[string]QuotaFailoverEntry
	if len(s.quotaPeerEntries) > 0 {
		entries = make(map[string]QuotaFailoverEntry, len(s.quotaPeerEntries))
		for k, v := range s.quotaPeerEntries {
			entries[k] = v
		}
	}
	return s.quotaFailedOver, entries
}
