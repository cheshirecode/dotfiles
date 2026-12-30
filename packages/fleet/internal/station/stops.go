package station

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ADR-0016 stop/hold reasons persisted in the hold trace for fleet doctor.
const (
	// StopReasonStartupTooBig marks a respawn refused by the ADR-0016 item-4
	// startup-size pre-check: the estimated replacement startup exceeded the
	// startup line, so no replacement tab was started and no retry loop runs.
	StopReasonStartupTooBig = "startup_too_big"
	// StopReasonStorm marks a lineage latched by the ADR-0016 item-3 storm
	// guard. The latch itself stays authoritative in storm.json; this reason
	// exists so hold-trace consumers can name storm stops uniformly.
	StopReasonStorm = "respawn_storm"
)

// StopRecord is one persisted respawn hold surfaced in fleet doctor (ADR-0016).
type StopRecord struct {
	Lineage string    `json:"lineage"`
	Reason  string    `json:"reason"`
	Detail  string    `json:"detail,omitempty"`
	At      time.Time `json:"at"`
}

// StopsPath returns the persisted hold-trace path under stateDir.
func StopsPath(stateDir string) string {
	return filepath.Join(stateDir, "respawn", "stops.json")
}

// stopsMu serializes hold-trace read-modify-write cycles across the process.
var stopsMu sync.Mutex

// SaveStop upserts the hold record keyed by lineage+reason, stamping At with
// the current UTC time when unset. An empty stateDir or lineage is an error
// rather than a silent no-op.
func SaveStop(stateDir string, rec StopRecord) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("station: empty state dir")
	}
	rec.Lineage = strings.TrimSpace(rec.Lineage)
	rec.Reason = strings.TrimSpace(rec.Reason)
	if rec.Lineage == "" {
		return errors.New("station: empty stop lineage")
	}
	if rec.Reason == "" {
		return errors.New("station: empty stop reason")
	}
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	stopsMu.Lock()
	defer stopsMu.Unlock()
	all, err := readStopsLocked(stateDir)
	if err != nil {
		return err
	}
	replaced := false
	for i := range all {
		if all[i].Lineage == rec.Lineage && all[i].Reason == rec.Reason {
			all[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		all = append(all, rec)
	}
	return writeStopsLocked(stateDir, all)
}

// HasStop reports whether a hold record exists for lineage+reason. A missing
// or unreadable trace reports false: callers use it only to keep notices
// one-shot, never as a safety gate.
func HasStop(stateDir, lineageID, reason string) bool {
	all, err := LoadStops(stateDir, reason)
	if err != nil {
		return false
	}
	for _, rec := range all {
		if rec.Lineage == strings.TrimSpace(lineageID) {
			return true
		}
	}
	return false
}

// LoadStops returns the hold records for reason, sorted by lineage. A missing
// trace returns an empty slice and nil error.
func LoadStops(stateDir, reason string) ([]StopRecord, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("station: empty state dir")
	}
	stopsMu.Lock()
	defer stopsMu.Unlock()
	all, err := readStopsLocked(stateDir)
	if err != nil {
		return nil, err
	}
	out := make([]StopRecord, 0, len(all))
	for _, rec := range all {
		if reason != "" && rec.Reason != reason {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Lineage < out[j].Lineage })
	return out, nil
}

// ClearStop removes the hold record for lineage+reason. A missing trace or a
// missing record is not an error.
func ClearStop(stateDir, lineageID, reason string) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("station: empty state dir")
	}
	stopsMu.Lock()
	defer stopsMu.Unlock()
	all, err := readStopsLocked(stateDir)
	if err != nil {
		return err
	}
	kept := all[:0]
	removed := false
	for _, rec := range all {
		if rec.Lineage == strings.TrimSpace(lineageID) && rec.Reason == strings.TrimSpace(reason) {
			removed = true
			continue
		}
		kept = append(kept, rec)
	}
	if !removed {
		return nil
	}
	return writeStopsLocked(stateDir, kept)
}

type stopsFileEnvelope struct {
	SchemaVersion *int         `json:"schema_version"`
	Stops         []StopRecord `json:"stops"`
}

func readStopsLocked(stateDir string) ([]StopRecord, error) {
	data, err := os.ReadFile(StopsPath(stateDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("station: read stops: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var all []StopRecord
		if err := json.Unmarshal(trimmed, &all); err != nil {
			return nil, fmt.Errorf("station: parse stops: %w", err)
		}
		return all, nil
	}
	var env stopsFileEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, fmt.Errorf("station: parse stops: %w", err)
	}
	if env.SchemaVersion == nil || *env.SchemaVersion != SchemaVersion {
		got := 0
		if env.SchemaVersion != nil {
			got = *env.SchemaVersion
		}
		return nil, fmt.Errorf("station: stops unsupported schema_version %d (want %d)", got, SchemaVersion)
	}
	return env.Stops, nil
}

func writeStopsLocked(stateDir string, all []StopRecord) error {
	path := StopsPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("station: create stops dir: %w", err)
	}
	ver := SchemaVersion
	payload, err := json.MarshalIndent(stopsFileEnvelope{
		SchemaVersion: &ver,
		Stops:         all,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("station: marshal stops: %w", err)
	}
	payload = append(payload, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), "stops.*.tmp")
	if err != nil {
		return fmt.Errorf("station: temp stops file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: write stops: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: sync stops: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: close stops: %w", err)
	}
	_ = os.Chmod(tmpPath, 0o600)
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("station: rename stops: %w", err)
	}
	return nil
}
