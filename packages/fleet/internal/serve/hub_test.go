package serve

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// buildCounter wraps a scripted snapshot builder and counts invocations.
type buildCounter struct {
	mu     sync.Mutex
	builds int
	snap   *DashboardSnapshot
}

func (b *buildCounter) build(ctx context.Context) (*DashboardSnapshot, error) {
	b.mu.Lock()
	b.builds++
	snap := b.snap
	b.mu.Unlock()
	if snap == nil {
		return nil, fmt.Errorf("no scripted snapshot")
	}
	clone := *snap
	return &clone, nil
}

func (b *buildCounter) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.builds
}

func hashFor(cards string) string {
	snap := DashboardSnapshot{Sessions: []SessionView{}, Board: BoardView{Detail: cards}}
	h, err := snap.CanonicalHash()
	if err != nil {
		panic(err)
	}
	return h
}

func snapWithHash(hash string) *DashboardSnapshot {
	return &DashboardSnapshot{
		SchemaVersion: SchemaVersion,
		Hash:          hash,
		Sessions:      []SessionView{},
		Board:         BoardView{},
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

// TestHubCoalescingBurst pins the ADR-0020 §1 coalescing contract: a rapid
// burst collapses into exactly one build after the quiet window, while a
// sustained burst still flushes at the 1s max-wait ceiling instead of
// starving forever.
func TestHubCoalescingBurst(t *testing.T) {
	t.Parallel()

	t.Run("20 rapid marks build once", func(t *testing.T) {
		b := &buildCounter{snap: snapWithHash(hashFor("v1"))}
		hub := NewSnapshotHub(b.build)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go hub.Run(ctx)

		for i := 0; i < 20; i++ {
			hub.MarkDirty("burst")
			time.Sleep(2 * time.Millisecond)
		}
		// Quiet window is 150ms; well past it exactly one build must exist.
		time.Sleep(600 * time.Millisecond)
		if got := b.count(); got != 1 {
			t.Fatalf("builds = %d after one burst, want 1", got)
		}
	})

	t.Run("sustained burst flushes at max-wait ceiling", func(t *testing.T) {
		b := &buildCounter{snap: snapWithHash(hashFor("v1"))}
		hub := NewSnapshotHub(b.build)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go hub.Run(ctx)

		// Marks every 50ms for 1.2s: quiet never elapses, but MaxWait (1s)
		// must fire at least once (plus trailing flush after marks stop).
		deadline := time.Now().Add(1200 * time.Millisecond)
		for time.Now().Before(deadline) {
			hub.MarkDirty("sustain")
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(QuietWindow + 100*time.Millisecond)
		got := b.count()
		// Without the ceiling this stays at 0-1 forever; with it, >= 2.
		if got < 2 {
			t.Fatalf("builds = %d under sustained burst, want >= 2 (max-wait ceiling never fired)", got)
		}
		if got > 4 {
			t.Fatalf("builds = %d under sustained burst, want <= 4 (coalescing broken)", got)
		}
	})
}

// TestHubSuppressesIdenticalSnapshot pins hash-diff suppression: an unchanged
// snapshot emits zero SSE frames; a changed one emits exactly one with an
// incremented seq.
func TestHubSuppressesIdenticalSnapshot(t *testing.T) {
	t.Parallel()
	snapshots := []DashboardSnapshot{
		{Hash: hashFor("v1"), Sessions: []SessionView{}},
		{Hash: hashFor("v1"), Sessions: []SessionView{}}, // identical content
		{Hash: hashFor("v2"), Sessions: []SessionView{}}, // changed
	}
	idx := 0
	hub := NewSnapshotHub(func(ctx context.Context) (*DashboardSnapshot, error) {
		if idx >= len(snapshots) {
			return nil, fmt.Errorf("exhausted")
		}
		s := snapshots[idx]
		idx++
		return &s, nil
	})
	ch, unsub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	hub.MarkDirty("t1") // build 1: new hash -> 1 frame
	frame1 := expectFrame(t, ch, 2*time.Second)
	if frame1.Event != "snapshot" {
		t.Fatalf("frame event = %q, want snapshot", frame1.Event)
	}
	if frame1.ID != "1" {
		t.Fatalf("first seq = %q, want 1", frame1.ID)
	}

	hub.MarkDirty("t2") // build 2: identical hash -> suppressed
	select {
	case f := <-ch:
		t.Fatalf("identical snapshot emitted a frame: %+v", f)
	case <-time.After(400 * time.Millisecond):
	}

	hub.MarkDirty("t3") // build 3: changed -> 1 frame, seq 2
	frame2 := expectFrame(t, ch, 2*time.Second)
	if frame2.ID != "2" {
		t.Fatalf("second broadcast seq = %q, want 2", frame2.ID)
	}
}

func expectFrame(t *testing.T, ch <-chan sseFrame, timeout time.Duration) sseFrame {
	t.Helper()
	select {
	case f := <-ch:
		return f
	case <-time.After(timeout):
		t.Fatalf("no SSE frame within %s", timeout)
		return sseFrame{}
	}
}

// TestHubSlowClientDoesNotBlockAndDropsOldest pins drop-oldest backpressure:
// a stalled reader keeps exactly the latest frame and the hub keeps serving
// fast readers without blocking or leaking.
func TestHubSlowClientDoesNotBlockAndDropsOldest(t *testing.T) {
	t.Parallel()
	snapshots := make([]DashboardSnapshot, 0, 6)
	for i := 0; i < 6; i++ {
		snapshots = append(snapshots, DashboardSnapshot{Hash: hashFor(fmt.Sprintf("v%d", i)), Sessions: []SessionView{}})
	}
	idx := 0
	hub := NewSnapshotHub(func(ctx context.Context) (*DashboardSnapshot, error) {
		if idx >= len(snapshots) {
			return nil, fmt.Errorf("exhausted")
		}
		s := snapshots[idx]
		idx++
		return &s, nil
	})

	slowCh, slowUnsub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe slow: %v", err)
	}
	defer slowUnsub()
	fastCh, fastUnsub, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe fast: %v", err)
	}
	defer fastUnsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	// Fast consumer drains as frames arrive; count under a mutex so the
	// post-build assertion reads only settled values.
	var mu sync.Mutex
	frames := 0
	fastDone := make(chan struct{})
	go func() {
		defer close(fastDone)
		for {
			select {
			case <-fastCh:
				mu.Lock()
				frames++
				mu.Unlock()
			case <-time.After(300 * time.Millisecond):
				return
			}
		}
	}()

	// Six distinct snapshots in quick succession (> quiet window each).
	for i := 0; i < 6; i++ {
		hub.MarkDirty("gen")
		time.Sleep(220 * time.Millisecond)
	}
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return frames == 6
	})
	<-fastDone

	// Slow consumer never read: after drops, exactly the newest frame remains.
	// Drain whatever is buffered — the 1-slot channel holds at most one.
	select {
	case f := <-slowCh:
		if f.ID != "6" {
			t.Fatalf("slow client's frame seq = %q, want latest 6", f.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("slow client received no frame")
	}
	// Nothing else may be queued.
	select {
	case f := <-slowCh:
		t.Fatalf("slow client had stale extra frame: %+v", f)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestHubClientDisconnectCleansUp verifies Unsubscribe drops the count under
// -race, and that a full client cap yields an error (503 upstream).
func TestHubClientDisconnectCleansUp(t *testing.T) {
	t.Parallel()
	hub := NewSnapshotHub(func(ctx context.Context) (*DashboardSnapshot, error) {
		return &DashboardSnapshot{Hash: hashFor("x"), Sessions: []SessionView{}}, nil
	})
	hub.SetMaxClients(2)

	ch1, unsub1, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe 1: %v", err)
	}
	ch2, unsub2, err := hub.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe 2: %v", err)
	}
	if hub.ClientCount() != 2 {
		t.Fatalf("ClientCount = %d, want 2", hub.ClientCount())
	}
	if _, _, err := hub.Subscribe(); err == nil {
		t.Fatal("Subscribe above cap must fail")
	}

	unsub1()
	unsub2()
	_ = ch1
	_ = ch2
	waitUntil(t, time.Second, func() bool { return hub.ClientCount() == 0 })

	// Capacity is freed after cleanup.
	if _, _, err := hub.Subscribe(); err != nil {
		t.Fatalf("Subscribe after cleanup: %v", err)
	}
}

// TestHubSeedAndLastSnapshot covers the pre-loop seeding contract.
func TestHubSeedAndLastSnapshot(t *testing.T) {
	t.Parallel()
	hub := NewSnapshotHub(func(ctx context.Context) (*DashboardSnapshot, error) {
		return nil, fmt.Errorf("not used")
	})
	if hub.LastSnapshot() != nil {
		t.Fatal("LastSnapshot before seed must be nil")
	}
	snap := snapWithHash(hashFor("seed"))
	hub.Seed(snap)
	got := hub.LastSnapshot()
	if got == nil || got.Seq != 1 || got.Hash != snap.Hash {
		t.Fatalf("seeded snapshot = %+v", got)
	}
	// Seeding twice never overwrites live data.
	hub.Seed(snapWithHash(hashFor("other")))
	if hub.LastSnapshot().Hash != snap.Hash {
		t.Fatal("second Seed must not overwrite the first snapshot")
	}
}
