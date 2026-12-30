package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/router"
)

func TestRouteRefreshCatalog_FreshHitZeroWriteNoOp(t *testing.T) {
	cacheHome := t.TempDir()
	deps, out, stderr := routeDeps(t, map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}, map[string]bool{"hc": true, "agy": true})

	// First refresh creates the cache file.
	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--refresh-catalog"}, deps)
	if rc != 0 {
		t.Fatalf("first refresh rc = %d, want 0 (stdout=%q stderr=%q)", rc, out.String(), stderr.String())
	}

	catPath := filepath.Join(cacheHome, "herdr-fleet", "catalog.agy.json")
	info1, err := os.Stat(catPath)
	if err != nil {
		t.Fatalf("expected catalog file at %s: %v", catPath, err)
	}

	// Ensure filesystem mtime resolution would detect a rewrite.
	past := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(catPath, past, past); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	infoBefore, err := os.Stat(catPath)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}

	// Second refresh without --bust-cache must be a zero-write no-op.
	deps2, out2, stderr2 := routeDeps(t, map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}, map[string]bool{"hc": true, "agy": true})
	rc = Run(context.Background(), []string{"route", "--lane", "coder", "--refresh-catalog"}, deps2)
	if rc != 0 {
		t.Fatalf("second refresh rc = %d, want 0 (stdout=%q stderr=%q)", rc, out2.String(), stderr2.String())
	}
	infoAfter, err := os.Stat(catPath)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		t.Fatalf("fresh cache hit rewrote file: mtime before=%v after=%v (initial=%v)", infoBefore.ModTime(), infoAfter.ModTime(), info1.ModTime())
	}
}

func TestRouteBustCache_RebuildsAndDedups(t *testing.T) {
	cacheHome := t.TempDir()
	catDir := filepath.Join(cacheHome, "herdr-fleet")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	catPath := filepath.Join(catDir, "catalog.agy.json")

	// Seed a fresh catalog containing duplicates and a stale sentinel model.
	seeded := router.ModelCatalog{
		SchemaVersion: router.CatalogSchemaVersion,
		Harness:       "agy",
		UpdatedAt:     time.Now().UTC(),
		Models:        []string{"dup-model", "dup-model", "stale-sentinel"},
		Source:        "seeded",
	}
	raw, err := json.Marshal(seeded)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(catPath, raw, 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	deps, out, stderr := routeDeps(t, map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--bust-cache"}, deps)
	if rc != 0 {
		t.Fatalf("bust-cache rc = %d, want 0 (stdout=%q stderr=%q)", rc, out.String(), stderr.String())
	}

	rebuiltRaw, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatalf("read rebuilt catalog: %v", err)
	}
	var rebuilt router.ModelCatalog
	if err := json.Unmarshal(rebuiltRaw, &rebuilt); err != nil {
		t.Fatalf("unmarshal rebuilt catalog: %v", err)
	}
	if len(rebuilt.Models) == 0 {
		t.Fatalf("rebuilt catalog has no models")
	}
	seen := map[string]bool{}
	for _, m := range rebuilt.Models {
		if m == "stale-sentinel" {
			t.Fatalf("bust-cache did not rebuild catalog; found stale-sentinel")
		}
		if seen[m] {
			t.Fatalf("rebuilt catalog has duplicate model %q", m)
		}
		seen[m] = true
	}

	// Also prove LoadOrRefreshCatalog with Bust=true dedups probed output.
	cat, hit, err := router.LoadOrRefreshCatalog(context.Background(), "agy", router.CacheOptions{
		CacheDir: catDir,
		Bust:     true,
		Probe: func(_ context.Context, _ string) ([]string, error) {
			return []string{"model-b", " model-a ", "model-b", "", "model-a"}, nil
		},
	})
	if err != nil {
		t.Fatalf("LoadOrRefreshCatalog bust: %v", err)
	}
	if hit {
		t.Fatalf("expected hit=false on Bust=true")
	}
	if len(cat.Models) != 2 || cat.Models[0] != "model-a" || cat.Models[1] != "model-b" {
		t.Fatalf("expected deduped sorted models [model-a model-b], got %v", cat.Models)
	}
}

func TestRouteRefreshCatalog_CorruptCacheAutoRebuilds(t *testing.T) {
	cacheHome := t.TempDir()
	catDir := filepath.Join(cacheHome, "herdr-fleet")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	catPath := filepath.Join(catDir, "catalog.agy.json")
	if err := os.WriteFile(catPath, []byte("{not valid json"), 0o644); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}

	deps, out, stderr := routeDeps(t, map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}, map[string]bool{"hc": true, "agy": true})
	rc := Run(context.Background(), []string{"route", "--lane", "coder", "--refresh-catalog"}, deps)
	if rc != 0 {
		t.Fatalf("refresh corrupt rc = %d, want 0 (stdout=%q stderr=%q)", rc, out.String(), stderr.String())
	}

	rebuiltRaw, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatalf("read rebuilt catalog: %v", err)
	}
	var rebuilt router.ModelCatalog
	if err := json.Unmarshal(rebuiltRaw, &rebuilt); err != nil {
		t.Fatalf("corrupt cache was not rebuilt into valid JSON: %v (raw=%q)", err, string(rebuiltRaw))
	}
	if rebuilt.SchemaVersion != router.CatalogSchemaVersion || len(rebuilt.Models) == 0 {
		t.Fatalf("unexpected rebuilt catalog: %+v", rebuilt)
	}
}

func TestDoctor_RouterLocalRow(t *testing.T) {
	t.Run("unset is absent", func(t *testing.T) {
		stateBase := t.TempDir()
		deps, out, _ := w9DoctorDeps(t, stateBase)
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 0 {
			t.Fatalf("doctor rc = %d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; router-local: absent") {
			t.Fatalf("output %q missing absent router-local row", out.String())
		}
	})

	t.Run("live loopback is ok", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()

		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG":     emptyCfgPath(t),
			"XDG_STATE_HOME":         t.TempDir(),
			"FLEET_ROUTER_LOCAL_URL": srv.URL,
		}, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 0 {
			t.Fatalf("doctor rc = %d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; router-local: ok") {
			t.Fatalf("output %q missing ok router-local row", out.String())
		}
	})

	t.Run("non-loopback is broken and scrubs credentials", func(t *testing.T) {
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG":     emptyCfgPath(t),
			"XDG_STATE_HOME":         t.TempDir(),
			"FLEET_ROUTER_LOCAL_URL": "http://user:s3cr3tpass@example.com:8080/route",
		}, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 1 {
			t.Fatalf("doctor rc = %d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "router-local: broken") {
			t.Fatalf("output %q missing broken router-local row", out.String())
		}
		if strings.Contains(out.String(), "s3cr3tpass") || strings.Contains(out.String(), "user:") {
			t.Fatalf("output %q leaked credentials from FLEET_ROUTER_LOCAL_URL", out.String())
		}
	})

	t.Run("timeout is broken", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(350 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"HERDR_FLEET_CONFIG":     emptyCfgPath(t),
			"XDG_STATE_HOME":         t.TempDir(),
			"FLEET_ROUTER_LOCAL_URL": srv.URL,
		}, map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 1 {
			t.Fatalf("doctor rc = %d, want 1 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "router-local: broken") {
			t.Fatalf("output %q missing broken router-local row on timeout", out.String())
		}
	})
}
