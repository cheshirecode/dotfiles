package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// countingTransport counts calls and optionally serves an HTTP handler,
// letting tests prove that no outbound request was ever attempted.
type countingTransport struct {
	mu      sync.Mutex
	calls   int
	handler func(w http.ResponseWriter, r *http.Request)
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.calls++
	t.mu.Unlock()
	if t.handler != nil {
		rec := httptest.NewRecorder()
		t.handler(rec, req)
		return rec.Result(), nil
	}
	return nil, errors.New("unexpected outbound call")
}

func (t *countingTransport) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.calls
}

func lookPathFor(available ...string) func(string) (string, error) {
	set := make(map[string]bool, len(available))
	for _, a := range available {
		set[a] = true
	}
	return func(name string) (string, error) {
		if set[name] {
			return "/usr/bin/" + name, nil
		}
		return "", exec.ErrNotFound
	}
}

// testEnv builds an Env with a closed Getenv so host environment leakage
// (FLEET_ROUTER_LOCAL_URL, HERDR_HARNESS, HC_TERMINAL_ID) cannot skew tests.
// Config stays nil so per-test ConfigPath files are actually loaded.
func testEnv(getenv func(string) string, lookPath func(string) (string, error)) Env {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return Env{
		Getenv:   getenv,
		LookPath: lookPath,
	}
}

func envGet(keys map[string]string) func(string) string {
	return func(key string) string { return keys[key] }
}

func writeConfig(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// TestResolvePrecedence walks the 6-level ADR-0025 precedence stack. Each case
// populates every level so a lower level only wins when the levels above it
// are genuinely empty — a summary-shaped pass would hide ordering defects.
func TestResolvePrecedence(t *testing.T) {
	cfgPath := writeConfig(t,
		"LANE_CODER_HARNESS=codex",
		"LANE_CODER_MODEL=Codex Coder (High)",
		"DEFAULT_HARNESS=gemini",
		"DEFAULT_MODEL=Gemini Plain (Low)",
	)

	tests := []struct {
		name         string
		req          Request
		labels       map[string]string
		getenv       map[string]string
		configPath   string
		available    []string
		wantHarness  string
		wantModel    string
		wantSource   string
		wantBackend  string
		wantFallback bool
	}{
		{
			name:        "level 1 flag beats label, config, and env",
			req:         Request{Lane: "coder", Harness: "oc", Model: "Flag Model"},
			labels:      map[string]string{"fleet.harness": "claude", "fleet.model": "Label Model"},
			getenv:      map[string]string{"HERDR_HARNESS": "gemini", "HERDR_MODEL": "Env Model"},
			configPath:  cfgPath,
			available:   []string{"opencode", "claude", "codex", "gemini", "agy"},
			wantHarness: "opencode",
			wantModel:   "Flag Model",
			wantSource:  SourceFlag,
			wantBackend: BackendRules,
		},
		{
			name:        "level 2 label beats config and env",
			req:         Request{Lane: "coder"},
			labels:      map[string]string{"fleet.harness": "claude", "fleet.model": "Label Model"},
			getenv:      map[string]string{"HERDR_HARNESS": "gemini", "HERDR_MODEL": "Env Model"},
			configPath:  cfgPath,
			available:   []string{"opencode", "claude", "codex", "gemini", "agy"},
			wantHarness: "claude",
			wantModel:   "Label Model",
			wantSource:  SourceLabel,
			wantBackend: BackendRules,
		},
		{
			name:        "level 3 lane config beats default config and env",
			req:         Request{Lane: "coder"},
			getenv:      map[string]string{"HERDR_HARNESS": "gemini", "HERDR_MODEL": "Env Model"},
			configPath:  cfgPath,
			available:   []string{"opencode", "claude", "codex", "gemini", "agy"},
			wantHarness: "codex",
			wantModel:   "Codex Coder (High)",
			wantSource:  SourceConfig,
			wantBackend: BackendRules,
		},
		{
			name:        "level 3 default config beats env",
			req:         Request{Lane: "reviewer"},
			getenv:      map[string]string{"HERDR_HARNESS": "gemini", "HERDR_MODEL": "Env Model"},
			configPath:  cfgPath,
			available:   []string{"opencode", "claude", "codex", "gemini", "agy"},
			wantHarness: "gemini",
			wantModel:   "Gemini Plain (Low)",
			wantSource:  SourceConfig,
			wantBackend: BackendRules,
		},
		{
			name:        "level 4 env beats router",
			req:         Request{Lane: "coder"},
			getenv:      map[string]string{"HERDR_HARNESS": "gemini", "HERDR_MODEL": "Env Model"},
			available:   []string{"opencode", "claude", "codex", "gemini", "agy"},
			wantHarness: "gemini",
			wantModel:   "Env Model",
			wantSource:  SourceEnv,
			wantBackend: BackendRules,
		},
		{
			name:        "level 5 rules router resolves coder to agy Helium",
			req:         Request{Lane: "coder"},
			available:   []string{"opencode", "claude", "codex", "gemini", "agy"},
			wantHarness: "agy",
			wantModel:   "Gemini Helium (Medium)",
			wantSource:  SourceRouter,
			wantBackend: BackendRules,
		},
		{
			name:         "level 6 falls through HARNESS_ORDER when agy absent",
			req:          Request{Lane: "coder"},
			getenv:       map[string]string{"HERDR_HARNESS_ORDER": "agy claude codex"},
			available:    []string{"codex"},
			wantHarness:  "codex",
			wantSource:   SourceFallback,
			wantBackend:  BackendRules,
			wantFallback: false,
		},
		{
			name:        "level 6 default order opencode agy claude codex gemini",
			req:         Request{Lane: "mechanic"},
			available:   []string{"codex", "gemini"},
			wantHarness: "codex",
			wantModel:   "",
			wantSource:  SourceFallback,
			wantBackend: BackendRules,
		},
		{
			name:        "level 6 config HARNESS_ORDER beats env order",
			req:         Request{Lane: "coder"},
			getenv:      map[string]string{"HERDR_HARNESS_ORDER": "gemini"},
			configPath:  writeConfig(t, "HARNESS_ORDER=claude gemini"),
			available:   []string{"claude", "gemini"},
			wantHarness: "claude",
			wantSource:  SourceFallback,
			wantBackend: BackendRules,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := testEnv(envGet(tt.getenv), lookPathFor(tt.available...))
			env.Labels = tt.labels
			env.ConfigPath = tt.configPath

			res, err := Resolve(context.Background(), tt.req, env)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.Harness != tt.wantHarness {
				t.Errorf("harness = %q, want %q", res.Harness, tt.wantHarness)
			}
			if tt.wantModel != "" && res.Model != tt.wantModel {
				t.Errorf("model = %q, want %q", res.Model, tt.wantModel)
			}
			if res.Source != tt.wantSource {
				t.Errorf("source = %q, want %q", res.Source, tt.wantSource)
			}
			if res.Backend != tt.wantBackend {
				t.Errorf("backend = %q, want %q", res.Backend, tt.wantBackend)
			}
			if res.Fallback != tt.wantFallback {
				t.Errorf("fallback = %v, want %v", res.Fallback, tt.wantFallback)
			}
			if res.Reason == "" {
				t.Error("reason is empty")
			}
			if res.LatencyMS < 0 {
				t.Errorf("latency_ms = %v, want >= 0", res.LatencyMS)
			}
		})
	}
}

// TestResolveLaneTable pins the ADR-0025 §2 lane-to-harness/model tier table verbatim.
func TestResolveLaneTable(t *testing.T) {
	tests := []struct {
		lane      string
		wantModel string
		wantOptIn string
	}{
		{lane: "orchestrator", wantModel: "Gemini Helium (Medium)"},
		{lane: "coder", wantModel: "Gemini Helium (Medium)"},
		{lane: "mechanic", wantModel: "Gemini Hydrogen (Medium)"},
		{lane: "reviewer", wantModel: "Gemini Neon (Medium)", wantOptIn: "opencode"},
	}
	for _, tt := range tests {
		spec, ok := LookupLane(tt.lane)
		if !ok {
			t.Fatalf("LookupLane(%q) missing", tt.lane)
		}
		if spec.PrimaryHarness != "agy" {
			t.Errorf("%s primary harness = %q, want agy", tt.lane, spec.PrimaryHarness)
		}
		if spec.DefaultModels[0] != tt.wantModel {
			t.Errorf("%s default model = %q, want %q", tt.lane, spec.DefaultModels[0], tt.wantModel)
		}
		if tt.wantOptIn == "opencode" {
			found := false
			for _, h := range spec.OptInHarnesses {
				if h == "opencode" {
					found = true
				}
			}
			if !found {
				t.Errorf("reviewer lane missing opencode opt-in harness")
			}
		} else if len(spec.OptInHarnesses) != 0 {
			t.Errorf("%s lane should have no opt-in harnesses, got %v", tt.lane, spec.OptInHarnesses)
		}
	}

	// Reviewer cross-harness opencode participates only via explicit levels 1-4.
	env := testEnv(nil, lookPathFor("opencode", "agy"))
	res, err := Resolve(context.Background(), Request{Lane: "reviewer"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Harness != "agy" {
		t.Errorf("reviewer default harness = %q, want agy (opencode must be opt-in only)", res.Harness)
	}

	env = testEnv(nil, lookPathFor("opencode", "agy"))
	res, err = Resolve(context.Background(), Request{Lane: "reviewer", Harness: "opencode"}, env)
	if err != nil {
		t.Fatalf("Resolve opt-in: %v", err)
	}
	if res.Harness != "opencode" || res.Source != SourceFlag {
		t.Errorf("reviewer opt-in = %q/%q, want opencode/flag", res.Harness, res.Source)
	}
}

func TestResolveUnknownLane(t *testing.T) {
	env := testEnv(nil, lookPathFor("agy"))
	_, err := Resolve(context.Background(), Request{Lane: "no-such-lane"}, env)
	if !errors.Is(err, ErrUnknownLane) {
		t.Errorf("err = %v, want ErrUnknownLane", err)
	}
}

// TestRulesScorerUnder1MS asserts the ADR-0025 sub-millisecond budget using the
// median across 100 calls so a single OS preemption under -race does not flake.
func TestRulesScorerUnder1MS(t *testing.T) {
	const calls = 100
	b := &RulesBackend{}
	durations := make([]time.Duration, calls)
	for i := range calls {
		start := time.Now()
		if _, err := b.Route(context.Background(), "coder", "refactor the router package"); err != nil {
			t.Fatalf("Route: %v", err)
		}
		durations[i] = time.Since(start)
	}
	slices.Sort(durations)
	median := (durations[calls/2-1] + durations[calls/2]) / 2
	maxDur := durations[calls-1]
	if median >= time.Millisecond {
		t.Fatalf("rules scorer median took %v (max %v) across %d calls, want median < 1ms", median, maxDur, calls)
	}
}

func localClassifierServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	return srv
}

// TestResolveLocalClassifierSuccess covers the happy local path: configured,
// loopback, 2xx, valid JSON, adequate confidence.
func TestResolveLocalClassifierSuccess(t *testing.T) {
	srv := localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"harness":"claude","model":"Local Pick (High)","confidence":0.9,"reason":"classifier said so"}`))
	})

	env := testEnv(
		envGet(map[string]string{"FLEET_ROUTER_LOCAL_URL": srv.URL}),
		lookPathFor("claude", "agy"),
	)
	res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Source != SourceRouter || res.Backend != BackendLocal {
		t.Errorf("source/backend = %q/%q, want router/local", res.Source, res.Backend)
	}
	if res.Fallback {
		t.Errorf("fallback = true, want false (reason %q)", res.FallbackReason)
	}
	if res.Harness != "claude" || res.Model != "Local Pick (High)" {
		t.Errorf("harness/model = %q/%q, want claude/Local Pick (High)", res.Harness, res.Model)
	}
}

// TestResolveLocalClassifierFailures covers fail-safe fallback to rules on
// loopback rejection (with ZERO outbound calls), timeout, 5xx, bad JSON, and
// low confidence, plus never invoking the classifier when unset.
func TestResolveLocalClassifierFailures(t *testing.T) {
	newEnv := func(url string, client *http.Client) Env {
		env := testEnv(
			envGet(map[string]string{"FLEET_ROUTER_LOCAL_URL": url}),
			lookPathFor("claude", "agy"),
		)
		env.HTTPClient = client
		return env
	}

	tests := []struct {
		name          string
		server        func(t *testing.T) string
		wantReasonSub string
	}{
		{
			name: "timeout fails over to rules",
			server: func(t *testing.T) string {
				return localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
					time.Sleep(600 * time.Millisecond)
					_, _ = w.Write([]byte(`{"harness":"claude","confidence":0.9}`))
				}).URL
			},
			wantReasonSub: "timeout",
		},
		{
			name: "HTTP 500 fails over to rules",
			server: func(t *testing.T) string {
				return localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "boom", http.StatusInternalServerError)
				}).URL
			},
			wantReasonSub: "500",
		},
		{
			name: "invalid JSON fails over to rules",
			server: func(t *testing.T) string {
				return localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte("this is not json"))
				}).URL
			},
			wantReasonSub: "json",
		},
		{
			name: "low confidence fails over to rules",
			server: func(t *testing.T) string {
				return localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(`{"harness":"claude","confidence":0.1}`))
				}).URL
			},
			wantReasonSub: "confidence",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := Resolve(context.Background(), Request{Lane: "coder"}, newEnv(tt.server(t), &http.Client{}))
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if !res.Fallback {
				t.Errorf("fallback = false, want true (reason %q)", res.FallbackReason)
			}
			if res.Backend != BackendRules {
				t.Errorf("backend = %q, want rules after failover", res.Backend)
			}
			if res.Harness != "agy" {
				t.Errorf("harness = %q, want agy from rules fallback", res.Harness)
			}
			if !strings.Contains(strings.ToLower(res.FallbackReason), strings.ToLower(tt.wantReasonSub)) {
				t.Errorf("fallback reason = %q, want substring %q", res.FallbackReason, tt.wantReasonSub)
			}
		})
	}

	// Non-loopback URL is rejected before any outbound call is attempted.
	transport := &countingTransport{}
	res, err := Resolve(context.Background(), Request{Lane: "coder"},
		newEnv("http://203.0.113.10:8080/classify", &http.Client{Transport: transport}))
	if err != nil {
		t.Fatalf("Resolve non-loopback: %v", err)
	}
	if !res.Fallback || res.Backend != BackendRules || res.Harness != "agy" {
		t.Errorf("non-loopback result = %+v, want fail-safe rules fallback", res)
	}
	if !strings.Contains(strings.ToLower(res.FallbackReason), "loopback") {
		t.Errorf("fallback reason = %q, want substring loopback", res.FallbackReason)
	}
	if transport.count() != 0 {
		t.Errorf("outbound calls = %d, want 0 (must reject non-loopback before any request)", transport.count())
	}

	// Never invoked when FLEET_ROUTER_LOCAL_URL is unset.
	env := testEnv(nil, lookPathFor("agy"))
	res, err = Resolve(context.Background(), Request{Lane: "coder"}, env)
	if err != nil {
		t.Fatalf("Resolve unset local URL: %v", err)
	}
	if res.Backend != BackendRules || res.Fallback {
		t.Errorf("backend/fallback = %q/%v, want rules/false when local URL unset", res.Backend, res.Fallback)
	}
}

// TestProbeLocalStates covers ok, absent, and broken (including the
// zero-outbound-call non-loopback rejection and the 200ms timeout).
func TestProbeLocalStates(t *testing.T) {
	// absent
	res := ProbeLocal("   ")
	if res.Status != StatusAbsent {
		t.Errorf("ProbeLocal(unset) status = %q, want absent", res.Status)
	}

	// ok
	srv := localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	res = ProbeLocal(srv.URL)
	if res.Status != StatusOK {
		t.Errorf("ProbeLocal(live loopback) status = %q (%s), want ok", res.Status, res.Reason)
	}

	// broken: non-loopback with zero outbound calls
	transport := &countingTransport{}
	res = ProbeLocalWithClient("http://203.0.113.10:8080", &http.Client{Transport: transport})
	if res.Status != StatusBroken {
		t.Errorf("ProbeLocal(non-loopback) status = %q, want broken", res.Status)
	}
	if transport.count() != 0 {
		t.Errorf("outbound calls = %d, want 0", transport.count())
	}

	// broken: unreachable loopback port
	res = ProbeLocal("http://127.0.0.1:1")
	if res.Status != StatusBroken {
		t.Errorf("ProbeLocal(closed port) status = %q, want broken", res.Status)
	}

	// broken: timeout bounded by 200ms
	slow := localClassifierServer(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(600 * time.Millisecond)
	})
	start := time.Now()
	res = ProbeLocal(slow.URL)
	if res.Status != StatusBroken {
		t.Errorf("ProbeLocal(slow) status = %q, want broken", res.Status)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("ProbeLocal timeout returned after %v, want ~200ms (zero retries)", elapsed)
	}
	if !strings.Contains(strings.ToLower(res.Reason), "timeout") {
		t.Errorf("timeout reason = %q, want substring timeout", res.Reason)
	}
}

// --- catalog cache tests (ADR-0025 §5) ---

func fileID(t *testing.T, path string) (time.Time, uint64) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	var ino uint64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = st.Ino
	}
	return fi.ModTime(), ino
}

func readCatalogFile(t *testing.T, path string) ModelCatalog {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cat ModelCatalog
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatalf("cached file is not valid JSON: %v", err)
	}
	return cat
}

func TestCatalogPathAndDir(t *testing.T) {
	if got := DefaultCatalogDir(func(key string) string {
		if key == "XDG_CACHE_HOME" {
			return "/xdg-cache"
		}
		return map[string]string{"HOME": "/home/tester"}[key]
	}); got != filepath.Join("/xdg-cache", "herdr-fleet") {
		t.Errorf("DefaultCatalogDir(xdg) = %q", got)
	}
	if got := DefaultCatalogDir(func(key string) string {
		return map[string]string{"HOME": "/home/tester"}[key]
	}); got != filepath.Join("/home/tester", ".cache", "herdr-fleet") {
		t.Errorf("DefaultCatalogDir(home) = %q", got)
	}
	if got := CatalogPath("/cache", "AGY"); got != filepath.Join("/cache", "catalog.agy.json") {
		t.Errorf("CatalogPath = %q", got)
	}
}

func TestCatalogTTLOverride(t *testing.T) {
	if CatalogTTL(nil) != DefaultCatalogTTL {
		t.Errorf("default TTL = %v, want %v", CatalogTTL(nil), DefaultCatalogTTL)
	}
	getenv := envGet(map[string]string{"FLEET_CATALOG_TTL": "24h"})
	if got := CatalogTTL(getenv); got != 24*time.Hour {
		t.Errorf("FLEET_CATALOG_TTL=24h -> %v, want 24h", got)
	}
	getenv = envGet(map[string]string{"FLEET_CATALOG_TTL": "not-a-duration"})
	if got := CatalogTTL(getenv); got != DefaultCatalogTTL {
		t.Errorf("invalid TTL -> %v, want default %v", got, DefaultCatalogTTL)
	}
}

// TestCatalogFreshHitIsZeroWriteNoOp asserts the strict idempotency contract:
// a fresh hit performs no disk write (mtime and inode unchanged) and repeated
// refreshes converge to identical normalized output with no duplicates.
func TestCatalogFreshHitIsZeroWriteNoOp(t *testing.T) {
	dir := t.TempDir()

	opts := CacheOptions{CacheDir: dir}
	first, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if hit {
		t.Fatal("first load reported a cache hit; cache starts empty")
	}
	path := CatalogPath(dir, "agy")
	mtime1, ino1 := fileID(t, path)

	second, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if !hit {
		t.Fatal("second load reported a rebuild; fresh hit must be a zero-write no-op")
	}
	mtime2, ino2 := fileID(t, path)
	if !mtime1.Equal(mtime2) || ino1 != ino2 {
		t.Errorf("fresh hit rewrote the cache file (mtime %v->%v, inode %d->%d)", mtime1, mtime2, ino1, ino2)
	}
	if fmt.Sprint(second.Models) != fmt.Sprint(first.Models) {
		t.Errorf("models diverged: %v vs %v", first.Models, second.Models)
	}
	if len(second.Models) != len(normalizeModels(second.Models)) {
		t.Errorf("cache contains duplicate or unnormalized entries: %v", second.Models)
	}
}

// TestCatalogTTLBoundary walks the exact expiry edge: fresh one tick before
// the TTL, stale at the TTL, and fresh again after rebuild.
func TestCatalogTTLBoundary(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	opts := CacheOptions{CacheDir: dir, Now: func() time.Time { return now }}

	if _, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts); err != nil || hit {
		t.Fatalf("initial load: hit=%v err=%v", hit, err)
	}

	path := CatalogPath(dir, "agy")
	before, _ := fileID(t, path)

	// Fresh one minute before expiry.
	now = now.Add(DefaultCatalogTTL - time.Minute)
	_, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("pre-expiry load: %v", err)
	}
	if !hit {
		t.Error("cache reported stale one minute before the 48h TTL")
	}
	if mtime, _ := fileID(t, path); !mtime.Equal(before) {
		t.Error("pre-expiry hit rewrote the cache file")
	}

	// Stale exactly at expiry -> rebuild.
	now = now.Add(time.Minute)
	cat, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("expiry load: %v", err)
	}
	if hit {
		t.Error("cache reported fresh exactly at the 48h TTL boundary")
	}
	if !cat.UpdatedAt.Equal(now.UTC()) {
		t.Errorf("rebuilt UpdatedAt = %v, want %v", cat.UpdatedAt, now.UTC())
	}

	// Fresh again after rebuild.
	now = now.Add(DefaultCatalogTTL - time.Minute)
	_, hit, err = LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("post-rebuild load: %v", err)
	}
	if !hit {
		t.Error("rebuilt cache reported stale before its new TTL")
	}
}

// TestCatalogTTLFromEnv exercises the FLEET_CATALOG_TTL override end to end.
func TestCatalogTTLFromEnv(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	opts := CacheOptions{
		CacheDir: dir,
		Getenv:   envGet(map[string]string{"FLEET_CATALOG_TTL": "24h"}),
		Now:      func() time.Time { return now },
	}
	if _, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts); err != nil || hit {
		t.Fatalf("initial load: hit=%v err=%v", hit, err)
	}
	now = now.Add(25 * time.Hour)
	if _, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts); err != nil {
		t.Fatalf("load: %v", err)
	} else if hit {
		t.Error("cache stayed fresh past the 24h FLEET_CATALOG_TTL override")
	}
}

// TestCatalogAutoRebuild covers corrupt JSON, wrong schema_version, and empty
// models — each must trigger an automatic rebuild into a valid catalog.
func TestCatalogAutoRebuild(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "corrupt JSON", content: "{ this is not json"},
		{name: "wrong schema_version", content: `{"schema_version":99,"harness":"agy","updated_at":"2026-12-24T00:00:00Z","models":["m"]}`},
		{name: "empty models", content: `{"schema_version":1,"harness":"agy","updated_at":"2026-12-24T00:00:00Z","models":[]}`},
		{name: "harness mismatch", content: `{"schema_version":1,"harness":"claude","updated_at":"2026-12-24T00:00:00Z","models":["m"]}`},
		{name: "zero updated_at", content: `{"schema_version":1,"harness":"agy","models":["m"]}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := CatalogPath(dir, "agy")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatalf("seed cache: %v", err)
			}

			cat, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", CacheOptions{CacheDir: dir})
			if err != nil {
				t.Fatalf("LoadOrRefreshCatalog: %v", err)
			}
			if hit {
				t.Error("weird cache reported as a fresh hit; must auto-rebuild")
			}
			if len(cat.Models) == 0 {
				t.Error("rebuilt catalog has no models")
			}
			if cat.SchemaVersion != CatalogSchemaVersion {
				t.Errorf("rebuilt schema_version = %d, want %d", cat.SchemaVersion, CatalogSchemaVersion)
			}
			if got := readCatalogFile(t, path); len(got.Models) == 0 || got.SchemaVersion != CatalogSchemaVersion {
				t.Errorf("cache file after rebuild invalid: %+v", got)
			}
		})
	}
}

func TestCatalogBust(t *testing.T) {
	dir := t.TempDir()
	opts := CacheOptions{CacheDir: dir}
	if _, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts); err != nil || hit {
		t.Fatalf("initial load: hit=%v err=%v", hit, err)
	}
	path := CatalogPath(dir, "agy")

	bustOpts := opts
	bustOpts.Bust = true
	calls := 0
	bustOpts.Probe = func(context.Context, string) ([]string, error) {
		calls++
		return []string{"Probed (High)"}, nil
	}
	cat, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", bustOpts)
	if err != nil {
		t.Fatalf("busted load: %v", err)
	}
	if hit {
		t.Error("Bust=true reported a fresh hit; must invalidate")
	}
	if calls != 1 {
		t.Errorf("probe calls = %d, want 1 after bust", calls)
	}
	if len(cat.Models) != 1 || cat.Models[0] != "Probed (High)" {
		t.Errorf("busted catalog models = %v, want [Probed (High)]", cat.Models)
	}
	if cat.Source != "probe" {
		t.Errorf("source = %q, want probe", cat.Source)
	}
	if got := readCatalogFile(t, path); len(got.Models) != 1 || got.Models[0] != "Probed (High)" {
		t.Errorf("cache file after bust = %+v", got)
	}
}

// TestCatalogNormalizesModels proves dedup + sort convergence on rebuild.
func TestCatalogNormalizesModels(t *testing.T) {
	dir := t.TempDir()
	opts := CacheOptions{
		CacheDir: dir,
		Probe: func(context.Context, string) ([]string, error) {
			return []string{"zeta (Low)", "  ", "alpha (High)", "zeta (Low)", "alpha (High)"}, nil
		},
	}
	cat, _, err := LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []string{"alpha (High)", "zeta (Low)"}
	if len(cat.Models) != len(want) {
		t.Fatalf("models = %v, want %v", cat.Models, want)
	}
	for i := range want {
		if cat.Models[i] != want[i] {
			t.Errorf("models[%d] = %q, want %q", i, cat.Models[i], want[i])
		}
	}
}

// TestCatalogProbeFailureFallsBackToStatic proves a failing probe still
// yields a usable static-default catalog.
func TestCatalogProbeFailureFallsBackToStatic(t *testing.T) {
	dir := t.TempDir()
	opts := CacheOptions{
		CacheDir: dir,
		Probe: func(context.Context, string) ([]string, error) {
			return nil, errors.New("probe unavailable offline")
		},
	}
	cat, hit, err := LoadOrRefreshCatalog(context.Background(), "agy", opts)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if hit {
		t.Error("first load reported a hit")
	}
	if cat.Source != "static-default" || len(cat.Models) == 0 {
		t.Errorf("source/models = %q/%v, want static-default with defaults", cat.Source, cat.Models)
	}
}

// TestCatalogConcurrentRefresh hammers one cache directory from many
// goroutines; run under -race to prove atomicity of temp-file + rename.
func TestCatalogConcurrentRefresh(t *testing.T) {
	dir := t.TempDir()
	opts := CacheOptions{CacheDir: dir}

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if _, _, err := LoadOrRefreshCatalog(context.Background(), "agy", opts); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent load: %v", err)
	}

	cat := readCatalogFile(t, CatalogPath(dir, "agy"))
	if cat.SchemaVersion != CatalogSchemaVersion || len(cat.Models) == 0 {
		t.Errorf("final cache invalid after concurrent refresh: %+v", cat)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file: %s", e.Name())
		}
	}
}

// TestResolve_TargetLaneIsolatesCallerLabels (ADR-0029 P0-3): a request that
// explicitly targets a lane different from the caller terminal's own
// fleet.lane label must not let the caller's fleet.harness/fleet.model labels
// over-provision the target lane. Unlabeled callers and same-lane requests
// keep the pre-existing Level-2 behavior.
func TestResolve_TargetLaneIsolatesCallerLabels(t *testing.T) {
	orchLabels := map[string]string{
		"fleet.lane":    "fleet-orchestrator",
		"fleet.harness": "agy",
		"fleet.model":   "Orchestrator (Neon)",
	}

	t.Run("cross-lane ignores caller labels", func(t *testing.T) {
		env := testEnv(envGet(nil), lookPathFor("agy", "opencode"))
		env.Labels = orchLabels
		res, err := Resolve(context.Background(), Request{Lane: "mechanic"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Source != SourceRouter {
			t.Fatalf("source = %q, want %q (caller labels must not apply cross-lane)", res.Source, SourceRouter)
		}
		if res.Model != "Gemini Hydrogen (Medium)" {
			t.Fatalf("model = %q, want the mechanic default %q (NOT the orchestrator label model)", res.Model, "Gemini Hydrogen (Medium)")
		}
		if res.Harness != "agy" {
			t.Fatalf("harness = %q, want agy (mechanic primary)", res.Harness)
		}
	})

	t.Run("same-lane keeps caller labels", func(t *testing.T) {
		env := testEnv(envGet(nil), lookPathFor("agy", "opencode"))
		env.Labels = orchLabels
		res, err := Resolve(context.Background(), Request{Lane: "orchestrator"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Source != SourceLabel {
			t.Fatalf("source = %q, want %q (same-lane labels still apply)", res.Source, SourceLabel)
		}
		if res.Model != "Orchestrator (Neon)" {
			t.Fatalf("model = %q, want %q (same-lane Level-2 preserved)", res.Model, "Orchestrator (Neon)")
		}
	})

	t.Run("unlabeled fleet.lane keeps label precedence", func(t *testing.T) {
		// Pins the existing contract at router_test.go "level 2 label beats
		// config and env": a caller WITHOUT fleet.lane keeps Level-2 labels.
		env := testEnv(envGet(nil), lookPathFor("claude", "agy"))
		env.Labels = map[string]string{"fleet.harness": "claude", "fleet.model": "Label Model"}
		env.ConfigPath = writeConfig(t, "LANE_CODER_HARNESS=codex", "DEFAULT_HARNESS=gemini")
		res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Source != SourceLabel || res.Harness != "claude" || res.Model != "Label Model" {
			t.Fatalf("source=%q harness=%q model=%q, want label/claude/Label Model", res.Source, res.Harness, res.Model)
		}
	})

	t.Run("level-1 flags beat the isolation", func(t *testing.T) {
		env := testEnv(envGet(nil), lookPathFor("agy", "opencode"))
		env.Labels = orchLabels
		res, err := Resolve(context.Background(), Request{Lane: "mechanic", Harness: "oc", Model: "custom"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Source != SourceFlag || res.Harness != "opencode" || res.Model != "custom" {
			t.Fatalf("source=%q harness=%q model=%q, want flag/opencode/custom", res.Source, res.Harness, res.Model)
		}
	})
}

// TestResolve_BudgetAwareEnvKeepsConfigSourceAndSettledHarness (council gate
// D-1, runtime recipe): with a LANE_*_HARNESS config and BUDGET_AWARE=1 set
// (and a station-side exhausted snapshot wired), today's runtime behavior is
// that Levels 1-4 stay authoritative: the settled harness is returned
// untouched with source=config and Fallback=false — no swap. The
// SourceConfig vs SourceEnv tags are provably distinct at runtime, which is
// the invariant the future source-tag gate must preserve.
func TestResolve_BudgetAwareEnvKeepsConfigSourceAndSettledHarness(t *testing.T) {
	t.Run("LANE harness with BUDGET_AWARE=1 stays source=config, fallback=false", func(t *testing.T) {
		env := testEnv(envGet(map[string]string{"BUDGET_AWARE": "1"}), lookPathFor("agy"))
		env.ConfigPath = writeConfig(t,
			"LANE_CODER_HARNESS=agy",
			"LANE_CODER_MODEL=Gemini Helium (Medium)",
		)
		res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Source != SourceConfig {
			t.Fatalf("source = %q, want %q (LANE_*_HARNESS is level-3 config, not label or env)", res.Source, SourceConfig)
		}
		if res.Fallback {
			t.Fatalf("fallback = true, want false (no budget swap exists today; BUDGET_AWARE=1 alone must not flip semantics)")
		}
		if res.Harness != "agy" || res.Model != "Gemini Helium (Medium)" {
			t.Fatalf("harness/model = %q/%q, want the settled lane config returned untouched", res.Harness, res.Model)
		}
	})

	t.Run("HERDR_HARNESS tags source=env", func(t *testing.T) {
		env := testEnv(envGet(map[string]string{"HERDR_HARNESS": "codex"}), lookPathFor("codex"))
		res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if res.Source != SourceEnv || res.Harness != "codex" {
			t.Fatalf("source=%q harness=%q, want env/codex (SourceConfig and SourceEnv must be distinguishable at runtime)", res.Source, res.Harness)
		}
	})
}

// TestResolve_DualTrigger_LocalURLUnhealthyAndPrimaryUnavailable (council
// gate D-3): with FLEET_ROUTER_LOCAL_URL set to an unhealthy loopback port
// AND the rules-decided primary harness unavailable on PATH, the resolve
// falls back through the rules backend to the HARNESS_ORDER rung, reporting
// fallback=true with fallback_reason attributing the LOCAL URL failure — the
// dedicated attribution channel budget failover must never overload.
func TestResolve_DualTrigger_LocalURLUnhealthyAndPrimaryUnavailable(t *testing.T) {
	env := testEnv(
		envGet(map[string]string{"FLEET_ROUTER_LOCAL_URL": "http://127.0.0.1:1/classify"}),
		lookPathFor("opencode"), // agy (the rules-decided primary) is unavailable
	)
	res, err := Resolve(context.Background(), Request{Lane: "coder"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Backend != BackendRules {
		t.Fatalf("backend = %q, want %q (unhealthy local classifier falls back to rules)", res.Backend, BackendRules)
	}
	if !res.Fallback {
		t.Fatalf("fallback = false, want true (local URL unhealthy + primary unavailable)")
	}
	if !strings.Contains(res.FallbackReason, "local router") {
		t.Fatalf("fallback_reason = %q, want the local-URL failure attribution (budget failover must never reuse this channel)", res.FallbackReason)
	}
	if res.Source != SourceFallback {
		t.Fatalf("source = %q, want %q (routed primary unavailable -> HARNESS_ORDER rung)", res.Source, SourceFallback)
	}
	if res.Harness != "opencode" {
		t.Fatalf("harness = %q, want opencode (first available HARNESS_ORDER rung)", res.Harness)
	}
	if res.Model == "" {
		t.Fatalf("model = empty, want the oc effort ladder model for coder")
	}
}
