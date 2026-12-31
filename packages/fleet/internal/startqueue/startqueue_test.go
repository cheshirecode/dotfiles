package startqueue

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFIFOOrderingAndPersistence(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := NewStore(stateDir)
	fixed := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }

	bucket := BucketLocalTabs("team/a")
	e1, err := s.Enqueue(Entry{Buckets: []string{bucket}, Task: "first"})
	if err != nil {
		t.Fatalf("Enqueue 1: %v", err)
	}
	e2, err := s.Enqueue(Entry{Buckets: []string{bucket}, Task: "second"})
	if err != nil {
		t.Fatalf("Enqueue 2: %v", err)
	}
	e3, err := s.Enqueue(Entry{Buckets: []string{bucket}, Task: "third"})
	if err != nil {
		t.Fatalf("Enqueue 3: %v", err)
	}

	if !(e1.Seq < e2.Seq && e2.Seq < e3.Seq) {
		t.Fatalf("expected strictly increasing seq, got %d, %d, %d", e1.Seq, e2.Seq, e3.Seq)
	}

	// Verify atomic persistence: no temp files left, mode 0600, readable by a fresh Store.
	entries, err := os.ReadDir(Dir(stateDir))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("got %d files on disk, want 3", len(entries))
	}
	for _, de := range entries {
		if strings.HasPrefix(de.Name(), ".") || strings.HasSuffix(de.Name(), ".tmp") {
			t.Fatalf("unexpected temp file left behind: %s", de.Name())
		}
		info, err := de.Info()
		if err != nil {
			t.Fatalf("Info %s: %v", de.Name(), err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s mode=%o, want 0600", de.Name(), perm)
		}
	}

	reloaded := NewStore(stateDir)
	res, err := reloaded.List(bucket)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Entries) != 3 {
		t.Fatalf("List got %d entries, want 3", len(res.Entries))
	}
	if res.Entries[0].ID != e1.ID || res.Entries[1].ID != e2.ID || res.Entries[2].ID != e3.ID {
		t.Fatalf("FIFO order violated: got %s, %s, %s", res.Entries[0].ID, res.Entries[1].ID, res.Entries[2].ID)
	}

	peeked, ok, err := reloaded.Peek(bucket)
	if err != nil || !ok || peeked.ID != e1.ID {
		t.Fatalf("Peek got (%v, %v, %v), want %s", peeked.ID, ok, err, e1.ID)
	}

	// PopNext drains strictly in FIFO order.
	for _, want := range []string{e1.ID, e2.ID, e3.ID} {
		got, ok, err := reloaded.PopNext(bucket)
		if err != nil || !ok || got.ID != want {
			t.Fatalf("PopNext got (%s, %v, %v), want %s", got.ID, ok, err, want)
		}
	}
	if _, ok, err := reloaded.PopNext(bucket); err != nil || ok {
		t.Fatalf("PopNext on empty got (ok=%v, err=%v), want (false, nil)", ok, err)
	}
}

func TestBucketIsolationAndRemove(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir())
	bLocal := BucketLocalTabs("scope/x")
	bChild := BucketChildren("lin-parent")

	eLocal, err := s.Enqueue(Entry{Buckets: []string{bLocal}, Task: "local"})
	if err != nil {
		t.Fatalf("Enqueue local: %v", err)
	}
	eChild, err := s.Enqueue(Entry{Buckets: []string{bChild}, Task: "child"})
	if err != nil {
		t.Fatalf("Enqueue child: %v", err)
	}
	eBoth, err := s.Enqueue(Entry{Buckets: []string{bLocal, bChild, bLocal}, Task: "both"})
	if err != nil {
		t.Fatalf("Enqueue both: %v", err)
	}
	if len(eBoth.Buckets) != 2 {
		t.Fatalf("expected deduplicated buckets, got %v", eBoth.Buckets)
	}

	if ok, err := s.HasPending(BucketLocalTabs("scope/other")); err != nil || ok {
		t.Fatalf("HasPending other scope = (%v, %v), want (false, nil)", ok, err)
	}

	got, ok, err := s.PopNext(bChild)
	if err != nil || !ok || got.ID != eChild.ID {
		t.Fatalf("PopNext(bChild) = (%s, %v, %v), want %s", got.ID, ok, err, eChild.ID)
	}
	// bLocal head is still eLocal.
	got, ok, err = s.Peek(bLocal)
	if err != nil || !ok || got.ID != eLocal.ID {
		t.Fatalf("Peek(bLocal) = (%s, %v, %v), want %s", got.ID, ok, err, eLocal.ID)
	}

	if err := s.Remove(eBoth.ID); err != nil {
		t.Fatalf("Remove(eBoth): %v", err)
	}
	if err := s.Remove(eBoth.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Remove(eBoth) err=%v, want ErrNotFound", err)
	}
	res, err := s.List("")
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != eLocal.ID {
		t.Fatalf("remaining entries = %+v, want only %s", res.Entries, eLocal.ID)
	}
}

func TestCorruptEntryQuarantineAndSkip(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	s := NewStore(stateDir)
	bucket := BucketLocalTabs("")
	if bucket != "local_tabs:root" {
		t.Fatalf("BucketLocalTabs(\"\") = %q, want local_tabs:root", bucket)
	}

	valid, err := s.Enqueue(Entry{Buckets: []string{bucket}, Task: "ok"})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	badJSON := filepath.Join(Dir(stateDir), "00000000000000000001-bad.json")
	if err := os.WriteFile(badJSON, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("WriteFile badJSON: %v", err)
	}
	invalidEntry := filepath.Join(Dir(stateDir), "00000000000000000002-invalid.json")
	if err := os.WriteFile(invalidEntry, []byte(`{"id":"","buckets":[]}`), 0o600); err != nil {
		t.Fatalf("WriteFile invalidEntry: %v", err)
	}

	res, err := s.List(bucket)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Entries) != 1 || res.Entries[0].ID != valid.ID {
		t.Fatalf("valid entries = %+v, want only %s", res.Entries, valid.ID)
	}
	if len(res.Corrupt) != 2 {
		t.Fatalf("corrupt count = %d, want 2 (%+v)", len(res.Corrupt), res.Corrupt)
	}
	for _, c := range res.Corrupt {
		if c.Target == "" {
			t.Errorf("expected quarantine target for %s", c.Path)
		}
		if _, err := os.Stat(c.Path); !os.IsNotExist(err) {
			t.Errorf("original corrupt file still present: %s", c.Path)
		}
		if _, err := os.Stat(c.Target); err != nil {
			t.Errorf("quarantined file missing at %s: %v", c.Target, err)
		}
	}

	// Subsequent scan sees zero corrupt files.
	res2, err := s.List(bucket)
	if err != nil {
		t.Fatalf("second List: %v", err)
	}
	if len(res2.Corrupt) != 0 || len(res2.Entries) != 1 {
		t.Fatalf("second List got entries=%d corrupt=%d, want 1/0", len(res2.Entries), len(res2.Corrupt))
	}
}

func TestEnqueueValidationAndConcurrentPop(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir())
	if _, err := s.Enqueue(Entry{Task: "no bucket"}); !errors.Is(err, ErrEmptyBucket) {
		t.Fatalf("Enqueue empty bucket err=%v, want ErrEmptyBucket", err)
	}

	const total = 10
	bucket := BucketChildren("lin-race")
	for i := 0; i < total; i++ {
		if _, err := s.Enqueue(Entry{Buckets: []string{bucket}, Task: "t"}); err != nil {
			t.Fatalf("Enqueue %d: %v", i, err)
		}
	}

	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				e, ok, err := s.PopNext(bucket)
				if err != nil {
					t.Errorf("PopNext err: %v", err)
					return
				}
				if !ok {
					return
				}
				mu.Lock()
				seen[e.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(seen) != total {
		t.Fatalf("popped %d unique entries, want %d", len(seen), total)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("entry %s popped %d times, want 1", id, n)
		}
	}
}
