package station

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/router"
)

// ---- T1 (ADR-0028): QuotaFailoverModel matches the router -------------------

// retiredQuotaModels lists opencode model ids retired upstream (the removed
// floating ~z-ai/glm-flash-latest alias among them). The failover target must
// never regress onto one of these — b-0002 / D6 replaced them across the repo.
var retiredQuotaModels = []string{
	"openrouter/~z-ai/glm-flash-latest",
	"openrouter/~z-ai/glm-flash-latest#low",
}

// TestQuotaFailoverModelMatchesRouter proves the station's quota failover
// model is DERIVED from the router's orchestrator-lane rung instead of a
// second hardcoded constant, so a router-side retier or retirement cannot
// drift from what the station fails over onto.
func TestQuotaFailoverModelMatchesRouter(t *testing.T) {
	t.Parallel()

	want := router.OpenCodeModelForLane("orchestrator", "")
	if want == "" {
		t.Fatalf("router.OpenCodeModelForLane(orchestrator) returned empty; QuotaFailoverModel derivation is broken")
	}
	if QuotaFailoverModel != want {
		t.Fatalf("QuotaFailoverModel = %q, want the router orchestrator rung %q (drift; derive, do not hardcode)", QuotaFailoverModel, want)
	}
	if QuotaFailoverHarness != "opencode" {
		t.Fatalf("QuotaFailoverHarness = %q, want opencode", QuotaFailoverHarness)
	}
	for _, retired := range retiredQuotaModels {
		if QuotaFailoverModel == retired {
			t.Fatalf("QuotaFailoverModel = %q is a retired model id", QuotaFailoverModel)
		}
	}
	if !strings.HasSuffix(QuotaFailoverModel, "#low") {
		t.Fatalf("QuotaFailoverModel = %q, want the #low effort rung (coordinators never sit above LOW fleet-wide)", QuotaFailoverModel)
	}
}

// ---- ADR-0028: defaultHandbackPreflight path resolution ---------------------

func TestHandbackPreflightScript(t *testing.T) {
	t.Parallel()

	notFound := func(string) (string, error) { return "", os.ErrNotExist }
	emptyGetenv := func(string) string { return "" }
	home := func() (string, error) { return "/home/tester", nil }
	emptyExeDir := filepath.Join(t.TempDir(), "bin")
	exeDir := func() (string, error) { return emptyExeDir, nil }

	t.Run("explicit HERDR_HANDBACK_PREFLIGHT wins verbatim", func(t *testing.T) {
		t.Parallel()
		got, err := handbackPreflightScript(notFound, func(k string) string {
			if k == "HERDR_HANDBACK_PREFLIGHT" {
				return "/opt/gates/handback.sh"
			}
			return ""
		}, home, exeDir)
		if err != nil || got != "/opt/gates/handback.sh" {
			t.Fatalf("got %q err=%v, want the explicit override verbatim", got, err)
		}
	})

	t.Run("PATH hit is honored before the home location", func(t *testing.T) {
		t.Parallel()
		got, err := handbackPreflightScript(func(name string) (string, error) {
			if name == "handback-preflight.sh" {
				return "/usr/local/bin/handback-preflight.sh", nil
			}
			return "", os.ErrNotExist
		}, emptyGetenv, home, exeDir)
		if err != nil || got != "/usr/local/bin/handback-preflight.sh" {
			t.Fatalf("got %q err=%v, want the PATH hit", got, err)
		}
	})

	t.Run("home bin location used when not on PATH", func(t *testing.T) {
		t.Parallel()
		homeDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(homeDir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(homeDir, "bin", "handback-preflight.sh")
		if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := handbackPreflightScript(notFound, emptyGetenv, func() (string, error) { return homeDir, nil }, exeDir)
		if err != nil || got != script {
			t.Fatalf("got %q err=%v, want the home bin script", got, err)
		}
	})

	t.Run("repo-relative walk from the executable finds the checkout script", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(repo, "bin", "handback-preflight.sh")
		if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		nested := filepath.Join(repo, "packages", "fleet", "build") // exe deep inside the checkout
		got, err := handbackPreflightScript(notFound, emptyGetenv, home, func() (string, error) { return nested, nil })
		if err != nil || got != script {
			t.Fatalf("got %q err=%v, want the repo script %q found by walking up", got, err, script)
		}
	})

	t.Run("nothing found is an explicit absent verdict naming the search", func(t *testing.T) {
		t.Parallel()
		_, err := handbackPreflightScript(notFound, emptyGetenv, home, exeDir)
		if err == nil {
			t.Fatalf("want an absent error, got nil")
		}
		if !strings.Contains(err.Error(), "absent") {
			t.Fatalf("err=%v, want an explicit absent verdict", err)
		}
		for _, want := range []string{"HERDR_HANDBACK_PREFLIGHT", "handback-preflight.sh"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err=%v, want it to name %q", err, want)
			}
		}
	})
}

func TestDefaultHandbackPreflightBehavior(t *testing.T) {
	writeScript := func(t *testing.T, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "handback-preflight.sh")
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("exit 0 script passes (ok)", func(t *testing.T) {
		script := writeScript(t, "#!/usr/bin/env bash\nexit 0\n")
		t.Setenv("HERDR_HANDBACK_PREFLIGHT", script)
		if err := defaultHandbackPreflight(context.Background()); err != nil {
			t.Fatalf("defaultHandbackPreflight ok script: %v", err)
		}
	})

	t.Run("failing script is broken and carries its output", func(t *testing.T) {
		script := writeScript(t, "#!/usr/bin/env bash\necho board stale\nexit 1\n")
		t.Setenv("HERDR_HANDBACK_PREFLIGHT", script)
		err := defaultHandbackPreflight(context.Background())
		if err == nil || !strings.Contains(err.Error(), "board stale") || !strings.Contains(err.Error(), script) {
			t.Fatalf("err=%v, want a broken verdict naming the script and its output", err)
		}
	})

	t.Run("unresolvable script is an explicit absent verdict", func(t *testing.T) {
		// No PATH hit, a home without the script, and an exe dir outside any
		// checkout: every candidate is missing.
		t.Setenv("HERDR_HANDBACK_PREFLIGHT", "")
		_, err := handbackPreflightScript(notFoundLookPath, os.Getenv, os.UserHomeDir, func() (string, error) { return t.TempDir(), nil })
		if err == nil || !strings.Contains(err.Error(), "absent") {
			t.Fatalf("err=%v, want an absent verdict", err)
		}
	})
}

func notFoundLookPath(string) (string, error) { return "", os.ErrNotExist }

// ---- ADR-0028: GET /quota ----------------------------------------------------

func TestStationQuotaEndpoint(t *testing.T) {
	t.Parallel()

	t.Run("unconfigured loop reports absent, latch false", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   t.TempDir(),
			HC:         hc.New(&fakeRunner{}),
		})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /quota status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp QuotaResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (body=%s)", err, rec.Body.String())
		}
		if resp.SchemaVersion != SchemaVersion {
			t.Fatalf("schema_version=%d, want %d", resp.SchemaVersion, SchemaVersion)
		}
		if resp.Gemini == nil || resp.Gemini.State != quota.StateAbsent {
			t.Fatalf("gemini=%+v, want an absent snapshot when the quota loop is unconfigured", resp.Gemini)
		}
		if resp.FailedOver {
			t.Fatalf("failed_over=true with no quota loop, want false")
		}
	})

	t.Run("configured loop serves the cached snapshot without probing", func(t *testing.T) {
		t.Parallel()
		probes := 0
		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   t.TempDir(),
			HC:         hc.New(&fakeRunner{}),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					probes++
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.07, Source: "agy-usage-json"}
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if probes != 1 {
			t.Fatalf("probes=%d, want 1 (the CheckQuota tick)", probes)
		}
		// Two handler reads must serve the cache without a new probe.
		for i := 0; i < 2; i++ {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/quota", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /quota status=%d body=%s", rec.Code, rec.Body.String())
			}
			var resp QuotaResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if resp.SchemaVersion != SchemaVersion {
				t.Fatalf("schema_version=%d, want %d", resp.SchemaVersion, SchemaVersion)
			}
			if resp.Gemini == nil || resp.Gemini.State != quota.StateOK || resp.Gemini.GeminiMinFraction != 0.07 {
				t.Fatalf("gemini=%+v, want the cached ok snapshot", resp.Gemini)
			}
		}
		if probes != 1 {
			t.Fatalf("probes=%d after handler reads, want 1 (handler must never probe)", probes)
		}
		if srv.quotaFailedOver {
			t.Fatalf("latch set without a live orchestrator")
		}
	})

	t.Run("non-ok probe verdicts are cached too (broken stays visible)", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   t.TempDir(),
			HC:         hc.New(&fakeRunner{}),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateBroken, Detail: "agy exited 1"}
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		resp := srv.quotaResponse()
		if resp.Gemini == nil || resp.Gemini.State != quota.StateBroken {
			t.Fatalf("gemini=%+v, want the cached broken verdict (a diagnostic must not vanish)", resp.Gemini)
		}
	})

	t.Run("Client.Quota round-trips the envelope and rejects bad schema_version", func(t *testing.T) {
		t.Parallel()
		c := startQuotaStub(t, `{"schema_version":`+strconv.Itoa(SchemaVersion)+`,"gemini":{"state":"ok","gemini_min_fraction":0.42},"failed_over":true}`)
		resp, err := c.Quota(context.Background())
		if err != nil {
			t.Fatalf("Quota: %v", err)
		}
		if resp.Gemini == nil || resp.Gemini.State != quota.StateOK || !resp.FailedOver {
			t.Fatalf("resp=%+v, want ok snapshot + failed_over", resp)
		}

		cBad := startQuotaStub(t, `{"schema_version":99,"gemini":{"state":"ok"}}`)
		if _, err := cBad.Quota(context.Background()); err == nil || !strings.Contains(err.Error(), "unsupported schema_version 99") {
			t.Fatalf("err=%v, want unsupported schema_version 99", err)
		}
	})
}

// startQuotaStub serves one canned /quota body over a real unix socket so the
// station Client (not just the mux) is exercised.
func startQuotaStub(t *testing.T, body string) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "stq28-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.NewBufferString(body).Bytes())
	})}
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(func() { _ = s.Close(); _ = ln.Close() })
	return NewClient(sock)
}
