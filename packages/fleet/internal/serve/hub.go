package serve

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Coalescing constants from ADR-0020 §1: a dirty burst collapses into one
// snapshot build after QuietWindow of silence, but never waits longer than
// MaxWait from the first dirty mark.
const (
	QuietWindow = 150 * time.Millisecond
	MaxWait     = 1 * time.Second

	// BuildTimeout bounds a single snapshot collection so a hung data source
	// cannot stall the hub loop.
	BuildTimeout = 5 * time.Second

	// DefaultMaxSSEClients caps concurrent SSE streams to bound local FD use.
	DefaultMaxSSEClients = 32
)

// errTooManyClients is returned by Subscribe above the client cap.
var errTooManyClients = errors.New("serve: too many event-stream clients")

// sseFrame is one pre-rendered Server-Sent Events payload.
type sseFrame struct {
	ID    string
	Event string
	Data  string
}

type sseClient struct {
	id uint64
	ch chan sseFrame
}

// SnapshotHub coalesces dirty marks, builds snapshots through its build
// function, suppresses broadcasts when the canonical content hash is
// unchanged, and fans frames out to bounded, drop-oldest per-client channels
// so a slow reader can never block the hub.
type SnapshotHub struct {
	build func(ctx context.Context) (*DashboardSnapshot, error)
	now   func() time.Time

	dirtyCh chan string

	mu          sync.Mutex
	clients     map[uint64]*sseClient
	nextID      uint64
	maxClients  int
	lastHash    string
	seq         uint64
	lastSnap    *DashboardSnapshot
	lastBuildAt time.Time

	builds atomic.Int64
}

// NewSnapshotHub constructs a hub around build. Call Run in a goroutine.
func NewSnapshotHub(build func(ctx context.Context) (*DashboardSnapshot, error)) *SnapshotHub {
	return &SnapshotHub{
		build:      build,
		now:        time.Now,
		dirtyCh:    make(chan string, 64),
		clients:    map[uint64]*sseClient{},
		maxClients: DefaultMaxSSEClients,
	}
}

// MarkDirty requests a coalesced refresh. It never blocks: a full dirty
// buffer means more marks than the coalescer can use, so extras are dropped.
func (h *SnapshotHub) MarkDirty(reason string) {
	select {
	case h.dirtyCh <- reason:
	default:
	}
}

// Seed installs snap as the initial latest snapshot so /api/snapshot and new
// SSE subscribers have data before the first coalesced build.
func (h *SnapshotHub) Seed(snap *DashboardSnapshot) {
	if snap == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastSnap != nil {
		return
	}
	h.seq = 1
	snap.Seq = 1
	h.lastHash = snap.Hash
	h.lastSnap = snap
	h.lastBuildAt = h.now()
}

// LastSnapshot returns the most recent snapshot (nil before the first build).
func (h *SnapshotHub) LastSnapshot() *DashboardSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastSnap
}

// ClientCount reports the number of live SSE subscribers.
func (h *SnapshotHub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// BuildCount reports how many snapshot builds the hub performed (tests).
func (h *SnapshotHub) BuildCount() int64 {
	return h.builds.Load()
}

// Subscribe registers an SSE client. The returned cancel function must be
// called on disconnect; frames sent after cancel are discarded. An error is
// returned when the concurrent client cap is reached.
func (h *SnapshotHub) Subscribe() (<-chan sseFrame, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= h.maxClients {
		return nil, nil, errTooManyClients
	}
	id := h.nextID
	h.nextID++
	ch := make(chan sseFrame, 1)
	h.clients[id] = &sseClient{id: id, ch: ch}
	cancel := func() {
		h.mu.Lock()
		delete(h.clients, id)
		h.mu.Unlock()
	}
	return ch, cancel, nil
}

// SetMaxClients overrides the SSE client cap (tests).
func (h *SnapshotHub) SetMaxClients(n int) {
	h.mu.Lock()
	h.maxClients = n
	h.mu.Unlock()
}

// RefreshIfStale rebuilds synchronously when the latest snapshot is older
// than maxAge (GET /api/snapshot?fresh=1), coalescing duplicate requests.
func (h *SnapshotHub) RefreshIfStale(ctx context.Context, maxAge time.Duration) {
	h.mu.Lock()
	stale := h.lastSnap == nil || h.now().Sub(h.lastBuildAt) > maxAge
	h.mu.Unlock()
	if stale {
		h.flush(ctx)
	}
}

// Run drives the coalescing loop until ctx is canceled.
func (h *SnapshotHub) Run(ctx context.Context) {
	var quietT, maxT *time.Timer
	var quietC, maxC <-chan time.Time
	dirty := false

	stopTimers := func() {
		if quietT != nil {
			quietT.Stop()
			quietT, quietC = nil, nil
		}
		if maxT != nil {
			maxT.Stop()
			maxT, maxC = nil, nil
		}
	}
	defer stopTimers()

	for {
		select {
		case <-ctx.Done():
			return
		case <-h.dirtyCh:
			dirty = true
			if quietT == nil {
				quietT = time.NewTimer(QuietWindow)
				quietC = quietT.C
			} else {
				resetTimer(quietT, QuietWindow)
			}
			if maxT == nil {
				maxT = time.NewTimer(MaxWait)
				maxC = maxT.C
			}
		case <-quietC:
			stopTimers()
			if dirty {
				h.flush(ctx)
			}
			dirty = false
		case <-maxC:
			stopTimers()
			if dirty {
				h.flush(ctx)
			}
			dirty = false
		}
	}
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// flush builds one snapshot and broadcasts it only when content changed.
func (h *SnapshotHub) flush(ctx context.Context) {
	if h.build == nil || ctx.Err() != nil {
		return
	}
	h.builds.Add(1)
	bctx, cancel := context.WithTimeout(ctx, BuildTimeout)
	snap, err := h.build(bctx)
	cancel()
	if err != nil || snap == nil {
		// Keep the previous snapshot; a transient collector error must not
		// blank the dashboard. The next dirty mark retries.
		return
	}
	h.publish(snap)
}

func (h *SnapshotHub) publish(snap *DashboardSnapshot) {
	h.mu.Lock()
	if snap.Hash != "" && snap.Hash == h.lastHash && h.lastSnap != nil {
		// Identical content: refresh the stored snapshot but emit nothing.
		snap.Seq = h.seq
		h.lastSnap = snap
		h.lastBuildAt = h.now()
		h.mu.Unlock()
		return
	}
	h.seq++
	snap.Seq = h.seq
	snap.GeneratedAt = h.now().UTC()
	h.lastHash = snap.Hash
	h.lastSnap = snap
	h.lastBuildAt = h.now()
	frame := renderSSEFrame(snap)
	targets := make([]*sseClient, 0, len(h.clients))
	for _, c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.Unlock()

	for _, c := range targets {
		deliverLatest(c.ch, frame)
	}
}

// deliverLatest performs drop-oldest insertion into a 1-slot client channel:
// a stalled reader loses its stale frame instead of blocking the hub.
func deliverLatest(ch chan sseFrame, f sseFrame) {
	select {
	case ch <- f:
		return
	default:
	}
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- f:
	default:
	}
}

// renderSSEFrame renders a snapshot as an SSE `event: snapshot` payload.
func renderSSEFrame(snap *DashboardSnapshot) sseFrame {
	return sseFrame{
		ID:    fmt.Sprintf("%d", snap.Seq),
		Event: "snapshot",
		Data:  marshalSnapshot(snap),
	}
}
