package telemetry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DefaultAgyCacheMaxEntries is the default entry bound for AgyTranscriptCache.
const DefaultAgyCacheMaxEntries = 128

// ErrAgyTranscriptAbsent reports that the requested transcript path does not exist.
var ErrAgyTranscriptAbsent = errors.New("agy transcript absent")

// AgyTranscriptEntry holds cached transcript metadata and parsed metrics for a
// single transcript.jsonl file.
type AgyTranscriptEntry struct {
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"mod_time"`
	Steps     int       `json:"steps"`
	Tokens    int       `json:"tokens"`
	HasTokens bool      `json:"has_tokens"`
	HasSteps  bool      `json:"has_steps"`
	// order tracks insertion/access sequence for oldest-first eviction.
	order uint64
}

// AgyTranscriptResult is returned by AgyTranscriptCache.Get.
type AgyTranscriptResult struct {
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"mod_time"`
	Steps     int       `json:"steps"`
	Tokens    int       `json:"tokens"`
	HasTokens bool      `json:"has_tokens"`
	HasSteps  bool      `json:"has_steps"`
	CacheHit  bool      `json:"cache_hit"`
}

// AgyTranscriptCache is a thread-safe, bounded in-memory cache of parsed agy
// transcript metrics keyed by absolute file path and validated by (size, modTime).
type AgyTranscriptCache struct {
	mu         sync.Mutex
	maxEntries int
	seq        uint64
	entries    map[string]AgyTranscriptEntry
	parseFn    func(path string) (steps, tokens int, hasSteps, hasTokens bool, err error)
}

// DefaultAgyTranscriptCache is the shared process-wide cache with
// DefaultAgyCacheMaxEntries capacity.
var DefaultAgyTranscriptCache = NewAgyTranscriptCache(DefaultAgyCacheMaxEntries)

// NewAgyTranscriptCache constructs a bounded AgyTranscriptCache. A non-positive
// maxEntries defaults to DefaultAgyCacheMaxEntries.
func NewAgyTranscriptCache(maxEntries int) *AgyTranscriptCache {
	if maxEntries <= 0 {
		maxEntries = DefaultAgyCacheMaxEntries
	}
	return &AgyTranscriptCache{
		maxEntries: maxEntries,
		entries:    make(map[string]AgyTranscriptEntry),
		parseFn:    defaultParseAgyTranscript,
	}
}

func defaultParseAgyTranscript(path string) (steps, tokens int, hasSteps, hasTokens bool, err error) {
	res := ParseAgyTranscript(path, "", Caps{})
	if strings.HasPrefix(res.Detail, "open transcript:") {
		return 0, 0, false, false, fmt.Errorf("agy transcript: %s", res.Detail)
	}
	if strings.HasPrefix(res.Detail, "stat transcript:") || strings.HasPrefix(res.Detail, "read transcript:") {
		return 0, 0, false, false, errors.New(res.Detail)
	}
	return res.Steps, res.Tokens, res.HasSteps, res.HasTokens, nil
}

// Len returns the number of entries currently stored in the cache.
func (c *AgyTranscriptCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Clear removes all cached entries.
func (c *AgyTranscriptCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}

// Get returns parsed metrics for path. It calls os.Stat first and returns the
// cached result with CacheHit=true (zero file reads) when both size and modTime
// match. Missing files return ErrAgyTranscriptAbsent and evict any stale entry.
func (c *AgyTranscriptCache) Get(path string) (AgyTranscriptResult, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return AgyTranscriptResult{}, fmt.Errorf("%w: empty transcript path", ErrAgyTranscriptAbsent)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return AgyTranscriptResult{}, fmt.Errorf("abs agy transcript path: %w", err)
	}

	info, err := os.Stat(abs)
	if err != nil {
		c.mu.Lock()
		delete(c.entries, abs)
		c.mu.Unlock()
		if errors.Is(err, os.ErrNotExist) {
			return AgyTranscriptResult{}, fmt.Errorf("%w: %s", ErrAgyTranscriptAbsent, abs)
		}
		return AgyTranscriptResult{}, fmt.Errorf("stat agy transcript: %w", err)
	}

	size := info.Size()
	modTime := info.ModTime()

	c.mu.Lock()
	if entry, ok := c.entries[abs]; ok && entry.Size == size && entry.ModTime.Equal(modTime) {
		c.seq++
		entry.order = c.seq
		c.entries[abs] = entry
		c.mu.Unlock()
		return AgyTranscriptResult{
			Size:      entry.Size,
			ModTime:   entry.ModTime,
			Steps:     entry.Steps,
			Tokens:    entry.Tokens,
			HasTokens: entry.HasTokens,
			HasSteps:  entry.HasSteps,
			CacheHit:  true,
		}, nil
	}
	parseFn := c.parseFn
	c.mu.Unlock()

	if parseFn == nil {
		parseFn = defaultParseAgyTranscript
	}
	steps, tokens, hasSteps, hasTokens, err := parseFn(abs)
	if err != nil {
		c.mu.Lock()
		delete(c.entries, abs)
		c.mu.Unlock()
		return AgyTranscriptResult{}, err
	}

	c.mu.Lock()
	c.seq++
	c.entries[abs] = AgyTranscriptEntry{
		Size:      size,
		ModTime:   modTime,
		Steps:     steps,
		Tokens:    tokens,
		HasTokens: hasTokens,
		HasSteps:  hasSteps,
		order:     c.seq,
	}
	c.evictLocked()
	c.mu.Unlock()

	return AgyTranscriptResult{
		Size:      size,
		ModTime:   modTime,
		Steps:     steps,
		Tokens:    tokens,
		HasTokens: hasTokens,
		HasSteps:  hasSteps,
		CacheHit:  false,
	}, nil
}

func (c *AgyTranscriptCache) evictLocked() {
	for len(c.entries) > c.maxEntries {
		var oldestKey string
		var oldestOrder uint64
		first := true
		for k, v := range c.entries {
			if first || v.order < oldestOrder {
				oldestKey = k
				oldestOrder = v.order
				first = false
			}
		}
		delete(c.entries, oldestKey)
	}
}
