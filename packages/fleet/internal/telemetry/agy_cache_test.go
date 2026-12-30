package telemetry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func writeTranscript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript %s: %v", path, err)
	}
}

func TestAgyTranscriptCache_HitSkipsReread(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	writeTranscript(t, path, `{"type":"PLANNER_RESPONSE","input_tokens":100,"cache_read_tokens":50}`+"\n")

	var reads atomic.Int64
	cache := NewAgyTranscriptCache(8)
	cache.parseFn = func(p string) (int, int, bool, bool, error) {
		reads.Add(1)
		return defaultParseAgyTranscript(p)
	}

	first, err := cache.Get(path)
	if err != nil {
		t.Fatalf("first Get failed: %v", err)
	}
	if first.CacheHit {
		t.Fatalf("expected first Get to miss cache, got cache_hit=true")
	}
	if first.Steps != 1 || first.Tokens != 150 || !first.HasSteps || !first.HasTokens {
		t.Fatalf("unexpected first metrics: %+v", first)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("expected 1 read after first Get, got %d", got)
	}

	second, err := cache.Get(path)
	if err != nil {
		t.Fatalf("second Get failed: %v", err)
	}
	if !second.CacheHit {
		t.Fatalf("expected second Get to hit cache, got cache_hit=false")
	}
	if second.Steps != 1 || second.Tokens != 150 || !second.HasSteps || !second.HasTokens {
		t.Fatalf("unexpected second metrics: %+v", second)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("expected 0 re-reads on cache hit (total=1), got %d", got)
	}
}

func TestAgyTranscriptCache_InvalidatesOnSizeChange(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	writeTranscript(t, path, `{"type":"PLANNER_RESPONSE","input_tokens":100,"cache_read_tokens":0}`+"\n")

	var reads atomic.Int64
	cache := NewAgyTranscriptCache(8)
	cache.parseFn = func(p string) (int, int, bool, bool, error) {
		reads.Add(1)
		return defaultParseAgyTranscript(p)
	}

	if _, err := cache.Get(path); err != nil {
		t.Fatalf("first Get failed: %v", err)
	}
	// Append a second line (changes size).
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open transcript for append: %v", err)
	}
	if _, err := f.WriteString(`{"type":"PLANNER_RESPONSE","input_tokens":200,"cache_read_tokens":25}` + "\n"); err != nil {
		_ = f.Close()
		t.Fatalf("append transcript: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close transcript: %v", err)
	}

	res, err := cache.Get(path)
	if err != nil {
		t.Fatalf("Get after size change failed: %v", err)
	}
	if res.CacheHit {
		t.Fatalf("expected cache invalidation on size change, got cache_hit=true")
	}
	if res.Steps != 2 || res.Tokens != 225 {
		t.Fatalf("expected steps=2 tokens=225 after size change, got %+v", res)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("expected 2 total reads after size change, got %d", got)
	}
}

func TestAgyTranscriptCache_InvalidatesOnModTimeChange(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	// Same byte length before and after rewrite, only mtime changes.
	writeTranscript(t, path, `{"type":"PLANNER_RESPONSE","input_tokens":100,"cache_read_tokens":10}`+"\n")
	baseTime := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, baseTime, baseTime); err != nil {
		t.Fatalf("chtimes initial: %v", err)
	}

	var reads atomic.Int64
	cache := NewAgyTranscriptCache(8)
	cache.parseFn = func(p string) (int, int, bool, bool, error) {
		reads.Add(1)
		return defaultParseAgyTranscript(p)
	}

	first, err := cache.Get(path)
	if err != nil {
		t.Fatalf("first Get failed: %v", err)
	}
	if first.Tokens != 110 {
		t.Fatalf("expected initial tokens=110, got %d", first.Tokens)
	}

	// Rewrite with identical byte length, different tokens, and newer mtime.
	writeTranscript(t, path, `{"type":"PLANNER_RESPONSE","input_tokens":100,"cache_read_tokens":99}`+"\n")
	newTime := baseTime.Add(2 * time.Second)
	if err := os.Chtimes(path, newTime, newTime); err != nil {
		t.Fatalf("chtimes updated: %v", err)
	}

	second, err := cache.Get(path)
	if err != nil {
		t.Fatalf("second Get failed: %v", err)
	}
	if second.CacheHit {
		t.Fatalf("expected cache invalidation on mtime change, got cache_hit=true")
	}
	if second.Tokens != 199 {
		t.Fatalf("expected updated tokens=199, got %d", second.Tokens)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("expected 2 total reads after mtime change, got %d", got)
	}
}

func TestAgyTranscriptCache_BoundedEviction(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const maxEntries = 4
	cache := NewAgyTranscriptCache(maxEntries)

	for i := 0; i < 10; i++ {
		path := filepath.Join(dir, fmt.Sprintf("transcript-%d.jsonl", i))
		writeTranscript(t, path, fmt.Sprintf(`{"type":"PLANNER_RESPONSE","input_tokens":%d}`+"\n", 10+i))
		if _, err := cache.Get(path); err != nil {
			t.Fatalf("Get(%d) failed: %v", i, err)
		}
		if got := cache.Len(); got > maxEntries {
			t.Fatalf("cache len %d exceeded maxEntries %d at i=%d", got, maxEntries, i)
		}
	}
	if got := cache.Len(); got != maxEntries {
		t.Fatalf("expected cache len == %d, got %d", maxEntries, got)
	}

	// Oldest entry (0) must have been evicted, newest (9) must still hit.
	var reads atomic.Int64
	cache.parseFn = func(p string) (int, int, bool, bool, error) {
		reads.Add(1)
		return defaultParseAgyTranscript(p)
	}

	newest := filepath.Join(dir, "transcript-9.jsonl")
	res, err := cache.Get(newest)
	if err != nil {
		t.Fatalf("Get newest failed: %v", err)
	}
	if !res.CacheHit {
		t.Fatalf("expected newest entry to remain cached")
	}
	if reads.Load() != 0 {
		t.Fatalf("expected 0 reads for cached newest entry, got %d", reads.Load())
	}

	oldest := filepath.Join(dir, "transcript-0.jsonl")
	res, err = cache.Get(oldest)
	if err != nil {
		t.Fatalf("Get oldest failed: %v", err)
	}
	if res.CacheHit {
		t.Fatalf("expected oldest entry to be evicted and miss cache")
	}
	if reads.Load() != 1 {
		t.Fatalf("expected 1 read for evicted oldest entry, got %d", reads.Load())
	}
}

func TestAgyTranscriptCache_MissingFileAbsentWithoutStaleCache(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "vanishing.jsonl")
	cache := NewAgyTranscriptCache(8)

	// Case 1: never existed.
	res, err := cache.Get(path)
	if !errors.Is(err, ErrAgyTranscriptAbsent) {
		t.Fatalf("expected ErrAgyTranscriptAbsent for missing file, got err=%v", err)
	}
	if res.CacheHit || cache.Len() != 0 {
		t.Fatalf("expected no cache entry for missing file, got res=%+v len=%d", res, cache.Len())
	}

	// Case 2: existed, cached, then deleted.
	writeTranscript(t, path, `{"type":"PLANNER_RESPONSE","input_tokens":50}`+"\n")
	if _, err := cache.Get(path); err != nil {
		t.Fatalf("initial Get failed: %v", err)
	}
	if cache.Len() != 1 {
		t.Fatalf("expected len=1 after caching, got %d", cache.Len())
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove transcript: %v", err)
	}

	res, err = cache.Get(path)
	if !errors.Is(err, ErrAgyTranscriptAbsent) {
		t.Fatalf("expected ErrAgyTranscriptAbsent after delete, got err=%v", err)
	}
	if res.CacheHit || cache.Len() != 0 {
		t.Fatalf("expected stale cache entry removed after delete, got res=%+v len=%d", res, cache.Len())
	}
}

func TestAgyTranscriptCache_ConcurrentAccess(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const numFiles = 12
	paths := make([]string, numFiles)
	for i := 0; i < numFiles; i++ {
		p := filepath.Join(dir, fmt.Sprintf("c-%d.jsonl", i))
		writeTranscript(t, p, fmt.Sprintf(`{"type":"PLANNER_RESPONSE","input_tokens":%d}`+"\n", 100+i))
		paths[i] = p
	}

	cache := NewAgyTranscriptCache(6)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				p := paths[(id+i)%numFiles]
				res, err := cache.Get(p)
				if err != nil {
					t.Errorf("concurrent Get(%s) failed: %v", p, err)
					return
				}
				if res.Steps != 1 {
					t.Errorf("expected steps=1, got %d", res.Steps)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	if got := cache.Len(); got > 6 {
		t.Fatalf("expected cache len <= 6 after concurrent access, got %d", got)
	}
}

func TestDefaultAgyTranscriptCache_Initialized(t *testing.T) {
	t.Parallel()

	if DefaultAgyTranscriptCache == nil {
		t.Fatal("DefaultAgyTranscriptCache must not be nil")
	}
	if DefaultAgyTranscriptCache.maxEntries != DefaultAgyCacheMaxEntries {
		t.Fatalf("expected maxEntries=%d, got %d", DefaultAgyCacheMaxEntries, DefaultAgyTranscriptCache.maxEntries)
	}
}
