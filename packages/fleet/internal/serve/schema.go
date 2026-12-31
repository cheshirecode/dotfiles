// Package serve implements the ADR-0020 read-only live fleet dashboard
// (`fleet serve`) using pure Go stdlib net/http and embed.FS.
package serve

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/station"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

// SchemaVersion is the wire schema version for DashboardSnapshot and HealthStatus (ADR-0027).
const SchemaVersion = 1

// Four-state status constants aligned with repo diagnostic discipline.
const (
	StateOK       = "ok"
	StateStale    = "stale"
	StateAbsent   = "absent"
	StateBroken   = "broken"
	StateUnknown  = "unknown"
	StateDegraded = "degraded"
)

// DashboardSnapshot is the full read-only state emitted on GET /api/snapshot
// and SSE `event: snapshot` frames.
type DashboardSnapshot struct {
	SchemaVersion    int                  `json:"schema_version"`
	Seq              uint64               `json:"seq"`
	Hash             string               `json:"hash"`
	GeneratedAt      time.Time            `json:"generated_at"`
	BuildID          string               `json:"build_id"`
	EventSource      EventSourceView      `json:"event_source"`
	Station          StationView          `json:"station"`
	StationHeartbeat ServiceHeartbeatView `json:"station_heartbeat"`
	Pending          PendingView          `json:"pending"`
	Quota            QuotaView            `json:"quota"`
	Sessions         []SessionView        `json:"sessions"`
	KeeperSummary    KeeperSummaryView    `json:"keeper_summary"`
	Board            BoardView            `json:"board"`
}

// ServiceHeartbeatView exposes read-only servicehb.CheckHeartbeat status.
type ServiceHeartbeatView struct {
	Service   string     `json:"service"`
	State     string     `json:"state"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	AgeMs     int64      `json:"age_ms,omitempty"`
	Detail    string     `json:"detail,omitempty"`
}

// PendingView exposes the read-only internal/pending.Scan summary across
// board, start queue, and merge queue stores.
type PendingView struct {
	State        string   `json:"state"`
	BoardReady   int      `json:"board_ready"`
	QueuedStarts int      `json:"queued_starts"`
	QueuedMerges int      `json:"queued_merges"`
	Total        int      `json:"total"`
	Reason       string   `json:"reason"`
	Errors       []string `json:"errors,omitempty"`
}

// EventSourceView reports the status of the live event stream driving updates.
type EventSourceView struct {
	State  string `json:"state"`
	Mode   string `json:"mode"`
	Detail string `json:"detail"`
}

// StationView reports the four-state health and build skew of the station daemon.
type StationView struct {
	State         string `json:"state"`
	PID           int    `json:"pid"`
	Socket        string `json:"socket"`
	Peers         int    `json:"peers"`
	BuildID       string `json:"build_id"`
	BuildMismatch bool   `json:"build_mismatch"`
	Detail        string `json:"detail"`
}

// QuotaView reports the four-state account quota health and Gemini buckets.
type QuotaView struct {
	State             string         `json:"state"`
	Source            string         `json:"source"`
	CheckedAt         *time.Time     `json:"checked_at,omitempty"`
	GeminiMinFraction float64        `json:"gemini_min_fraction"`
	FailoverThreshold float64        `json:"failover_threshold"`
	HandbackThreshold float64        `json:"handback_threshold"`
	Buckets           []quota.Bucket `json:"buckets"`
	Detail            string         `json:"detail"`
}

// SessionView represents one live fleet session in deterministic tree order.
type SessionView struct {
	RowID         string           `json:"row_id"`
	Address       string           `json:"address"`
	Name          string           `json:"name"`
	Lineage       string           `json:"lineage"`
	Parent        string           `json:"parent"`
	ParentLineage string           `json:"parent_lineage"`
	TreeParentID  string           `json:"tree_parent_id"`
	Depth         int              `json:"depth"`
	Gen           string           `json:"gen"`
	Lane          string           `json:"lane"`
	Harness       string           `json:"harness"`
	Scope         string           `json:"scope"`
	Space         string           `json:"space"`
	Lifecycle     string           `json:"lifecycle"`
	DieWithParent bool             `json:"die_with_parent"`
	State         string           `json:"state"`
	Status        string           `json:"status"`
	PID           int              `json:"pid"`
	Telemetry     telemetry.Result `json:"telemetry"`
	Keeper        KeeperView       `json:"keeper"`
	Mail          MailSummaryView  `json:"mail"`
}

// KeeperView surfaces ADR-0020 §6 keeper marks for one session.
type KeeperView struct {
	StormStopped   bool       `json:"storm_stopped"`
	StopReasons    []string   `json:"stop_reasons"`
	HoldDetail     string     `json:"hold_detail"`
	BusyUntil      *time.Time `json:"busy_until"`
	BusyReason     string     `json:"busy_reason"`
	ReadyFlag      bool       `json:"ready_flag"`
	ReadyToClose   bool       `json:"ready_to_close"`
	NextEligibleAt *time.Time `json:"next_eligible_at"`
	BackoffStep    int        `json:"backoff_step"`
	WarnedAt       *time.Time `json:"warned_at"`
	CloseWarnedAt  *time.Time `json:"close_warned_at"`
	LastError      string     `json:"last_error"`
	CycleCount     int        `json:"cycle_count"`
	LastCycledAt   *time.Time `json:"last_cycled_at"`
}

// MailSummaryView summarizes unread mail and open asks for one lineage.
type MailSummaryView struct {
	Unread   int `json:"unread"`
	OpenAsks int `json:"open_asks"`
}

// KeeperSummaryView summarizes fleet-wide storm latches and persisted stops.
type KeeperSummaryView struct {
	StormState           string               `json:"storm_state"`
	StormStoppedLineages []string             `json:"storm_stopped_lineages"`
	StopsState           string               `json:"stops_state"`
	ActiveStops          []station.StopRecord `json:"active_stops"`
	Detail               string               `json:"detail,omitempty"`
}

// BoardView summarizes the read-only kanban board (ADR-0026 §4).
type BoardView struct {
	State          string          `json:"state"`
	SchemaVersion  int             `json:"schema_version"`
	UpdatedAt      *time.Time      `json:"updated_at,omitempty"`
	Swimlanes      []string        `json:"swimlanes"`
	Columns        []string        `json:"columns"`
	CountsByColumn map[string]int  `json:"counts_by_column"`
	Cards          []BoardCardView `json:"cards"`
	Detail         string          `json:"detail"`
}

// BoardCardView is a read-only view of one kanban card with derived dependency status.
type BoardCardView struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	Swimlane      string    `json:"swimlane"`
	Column        string    `json:"column"`
	Priority      string    `json:"priority"`
	Impact        int       `json:"impact"`
	OwnerLineage  string    `json:"owner_lineage"`
	ADRRef        string    `json:"adr_ref"`
	WorklogSlug   string    `json:"worklog_slug"`
	DependsOn     []string  `json:"depends_on"`
	DepsSatisfied bool      `json:"deps_satisfied"`
	Blockers      []string  `json:"blockers"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// HealthStatus is returned by GET /api/health.
type HealthStatus struct {
	SchemaVersion    int    `json:"schema_version"`
	OK               bool   `json:"ok"`
	BuildID          string `json:"build_id"`
	Port             int    `json:"port"`
	Clients          int    `json:"clients"`
	EventSourceState string `json:"event_source_state"`
	LastSnapshotSeq  uint64 `json:"last_snapshot_seq"`
}

// CanonicalHash computes a deterministic SHA-256 content hash over the snapshot
// excluding volatile sequence/timestamp/hash metadata so identical snapshots
// do not trigger redundant SSE broadcasts.
func (s DashboardSnapshot) CanonicalHash() (string, error) {
	clone := s
	clone.Seq = 0
	clone.Hash = ""
	clone.GeneratedAt = time.Time{}
	clone.StationHeartbeat.AgeMs = 0
	data, err := json.Marshal(clone)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
