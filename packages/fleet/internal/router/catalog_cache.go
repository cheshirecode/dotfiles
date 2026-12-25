package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CatalogSchemaVersion is the current schema version for cached model catalogs.
const CatalogSchemaVersion = 1

// DefaultCatalogTTL is the default freshness window for per-harness model catalogs.
const DefaultCatalogTTL = 48 * time.Hour

// ModelCatalog stores the normalized, cached model list for a single harness.
type ModelCatalog struct {
	SchemaVersion int       `json:"schema_version"`
	Harness       string    `json:"harness"`
	UpdatedAt     time.Time `json:"updated_at"`
	Models        []string  `json:"models"`
	Source        string    `json:"source,omitempty"`
}

// CacheOptions configures dynamic per-harness model catalog caching (ADR-0025 §5).
type CacheOptions struct {
	CacheDir string
	TTL      time.Duration
	Bust     bool
	Getenv   func(string) string
	Now      func() time.Time
	Probe    func(ctx context.Context, harness string) ([]string, error)
}

func (o *CacheOptions) fillDefaults() {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.CacheDir == "" {
		o.CacheDir = DefaultCatalogDir(o.Getenv)
	}
	if o.TTL <= 0 {
		o.TTL = CatalogTTL(o.Getenv)
	}
}

// DefaultCatalogDir returns $XDG_CACHE_HOME/herdr-fleet (default ~/.cache/herdr-fleet).
func DefaultCatalogDir(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if base := strings.TrimSpace(getenv("XDG_CACHE_HOME")); base != "" {
		return filepath.Join(base, "herdr-fleet")
	}
	return filepath.Join(getenv("HOME"), ".cache", "herdr-fleet")
}

// CatalogTTL resolves FLEET_CATALOG_TTL or returns DefaultCatalogTTL (48h).
func CatalogTTL(getenv func(string) string) time.Duration {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv("FLEET_CATALOG_TTL"))
	if raw == "" {
		return DefaultCatalogTTL
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return DefaultCatalogTTL
}

// CatalogPath returns the cache file path for a harness.
func CatalogPath(cacheDir, harness string) string {
	return filepath.Join(cacheDir, fmt.Sprintf("catalog.%s.json", NormalizeHarness(harness)))
}

// LoadOrRefreshCatalog returns a fresh cached catalog without writing to disk,
// or atomically rebuilds the cache when missing, stale, corrupt, wrong schema
// version, empty models, or when opts.Bust is true.
// The returned bool is true when a fresh cache hit occurred (zero writes).
func LoadOrRefreshCatalog(ctx context.Context, harness string, opts CacheOptions) (ModelCatalog, bool, error) {
	opts.fillDefaults()
	norm := NormalizeHarness(harness)
	if norm == "" {
		return ModelCatalog{}, false, errors.New("harness name is required")
	}

	path := CatalogPath(opts.CacheDir, norm)
	now := opts.Now().UTC()

	if !opts.Bust {
		if cat, ok := readValidCatalog(path, norm, now, opts.TTL); ok {
			return cat, true, nil
		}
	}

	var models []string
	source := "static-default"
	if opts.Probe != nil {
		if probed, err := opts.Probe(ctx, norm); err == nil {
			normalized := normalizeModels(probed)
			if len(normalized) > 0 {
				models = normalized
				source = "probe"
			}
		}
	}
	if len(models) == 0 {
		models = normalizeModels(DefaultModelsForHarness(norm))
	}

	cat := ModelCatalog{
		SchemaVersion: CatalogSchemaVersion,
		Harness:       norm,
		UpdatedAt:     now,
		Models:        models,
		Source:        source,
	}

	if err := writeCatalogAtomic(path, cat); err != nil {
		return ModelCatalog{}, false, err
	}
	return cat, false, nil
}

func readValidCatalog(path, expectedHarness string, now time.Time, ttl time.Duration) (ModelCatalog, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ModelCatalog{}, false
	}

	var cat ModelCatalog
	if err := json.Unmarshal(data, &cat); err != nil {
		return ModelCatalog{}, false
	}
	if cat.SchemaVersion != CatalogSchemaVersion {
		return ModelCatalog{}, false
	}
	if NormalizeHarness(cat.Harness) != expectedHarness {
		return ModelCatalog{}, false
	}
	if cat.UpdatedAt.IsZero() {
		return ModelCatalog{}, false
	}
	models := normalizeModels(cat.Models)
	if len(models) == 0 {
		return ModelCatalog{}, false
	}
	if now.Sub(cat.UpdatedAt) >= ttl {
		return ModelCatalog{}, false
	}
	cat.Models = models
	return cat, true
}

func writeCatalogAtomic(path string, cat ModelCatalog) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create catalog cache dir %s: %w", dir, err)
	}

	data, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal catalog: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, fmt.Sprintf(".%s.*.tmp", filepath.Base(path)))
	if err != nil {
		return fmt.Errorf("create temp catalog file: %w", err)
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
		return fmt.Errorf("write temp catalog file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp catalog file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp catalog file: %w", err)
	}
	cleanup = false
	return nil
}

func normalizeModels(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, m := range models {
		t := strings.TrimSpace(m)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
