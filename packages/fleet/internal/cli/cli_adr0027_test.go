package cli

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/station"
)

func startStubStation(t *testing.T, handler http.Handler) (string, string) {
	t.Helper()
	// Use a short base dir so Unix socket path stays under the 100-byte limit.
	rtDir, err := os.MkdirTemp("/tmp", "fl27-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rtDir) })

	sockDir := filepath.Join(rtDir, "herdr-fleet")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("mkdir sockDir: %v", err)
	}
	sockPath := filepath.Join(sockDir, "station.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix %s: %v", sockPath, err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return rtDir, sockPath
}

func TestDoctorStationBuildIDStates(t *testing.T) {
	origBuildID := BuildID
	t.Cleanup(func() { BuildID = origBuildID })

	newEnv := func(t *testing.T, rtDir string) map[string]string {
		t.Helper()
		return map[string]string{
			"XDG_RUNTIME_DIR": rtDir,
			"XDG_STATE_HOME":  t.TempDir(),
			"XDG_CONFIG_HOME": t.TempDir(),
			"HOME":            t.TempDir(),
		}
	}

	t.Run("absent when socket missing", func(t *testing.T) {
		BuildID = "abc1234"
		deps, out, _ := testDeps(newMockHC(), newEnv(t, t.TempDir()), map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "station: absent") {
			t.Fatalf("expected station: absent, got %s", out.String())
		}
	})

	t.Run("ok when build_id matches", func(t *testing.T) {
		BuildID = "abc1234"
		var sockPath string
		rtDir, sp := startStubStation(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": station.SchemaVersion,
				"ok":             true,
				"pid":            1234,
				"socket":         sockPath,
				"peers":          0,
				"build_id":       "abc1234",
			})
		}))
		sockPath = sp
		deps, out, _ := testDeps(newMockHC(), newEnv(t, rtDir), map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "station: ok (build_id abc1234)") {
			t.Fatalf("expected station: ok (build_id abc1234), got %s", out.String())
		}
	})

	t.Run("mismatch fails doctor and names fleet station restart", func(t *testing.T) {
		BuildID = "new1111"
		var sockPath string
		rtDir, sp := startStubStation(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version": station.SchemaVersion,
				"ok":             true,
				"pid":            1234,
				"socket":         sockPath,
				"peers":          0,
				"build_id":       "old0000",
			})
		}))
		sockPath = sp
		deps, out, _ := testDeps(newMockHC(), newEnv(t, rtDir), map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 1 {
			t.Fatalf("doctor rc=%d, want 1 (out=%s)", rc, out.String())
		}
		got := out.String()
		if !strings.Contains(got, "station: mismatch") {
			t.Fatalf("expected station: mismatch, got %s", got)
		}
		if !strings.Contains(got, "fleet station restart") {
			t.Fatalf("expected warning naming 'fleet station restart', got %s", got)
		}
	})

	t.Run("unknown when older station omits build_id", func(t *testing.T) {
		BuildID = "new1111"
		var sockPath string
		rtDir, sp := startStubStation(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"pid":    1234,
				"socket": sockPath,
				"peers":  0,
			})
		}))
		sockPath = sp
		deps, out, _ := testDeps(newMockHC(), newEnv(t, rtDir), map[string]bool{"hc": true, "claude": true})
		rc := Run(context.Background(), []string{"doctor"}, deps)
		if rc != 1 {
			t.Fatalf("doctor rc=%d, want 1 (out=%s)", rc, out.String())
		}
		got := out.String()
		if !strings.Contains(got, "station: unknown") {
			t.Fatalf("expected station: unknown, got %s", got)
		}
		if !strings.Contains(got, "fleet station restart") {
			t.Fatalf("expected warning naming 'fleet station restart', got %s", got)
		}
	})
}

func TestCLIJSONSchemaVersion(t *testing.T) {
	assertSchemaVersion := func(t *testing.T, raw string) map[string]any {
		t.Helper()
		var doc map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &doc); err != nil {
			t.Fatalf("stdout is not strict JSON: %v (raw=%q)", err, raw)
		}
		v, ok := doc["schema_version"].(float64)
		if !ok || int(v) != station.SchemaVersion {
			t.Fatalf("schema_version=%v (present=%v), want %d (raw=%q)", doc["schema_version"], ok, station.SchemaVersion, raw)
		}
		return doc
	}

	t.Run("station status stopped --json", func(t *testing.T) {
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"XDG_RUNTIME_DIR": t.TempDir(),
			"XDG_STATE_HOME":  t.TempDir(),
		}, map[string]bool{})
		rc := Run(context.Background(), []string{"station", "status", "--json"}, deps)
		if rc != 1 {
			t.Fatalf("rc=%d, want 1", rc)
		}
		assertSchemaVersion(t, out.String())
	})

	t.Run("station stop already stopped --json", func(t *testing.T) {
		deps, out, _ := testDeps(newMockHC(), map[string]string{
			"XDG_RUNTIME_DIR": t.TempDir(),
			"XDG_STATE_HOME":  t.TempDir(),
		}, map[string]bool{})
		rc := Run(context.Background(), []string{"station", "stop", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0", rc)
		}
		assertSchemaVersion(t, out.String())
	})

	t.Run("mail send/inbox/ack offline fallback --json", func(t *testing.T) {
		env := map[string]string{
			"XDG_RUNTIME_DIR": t.TempDir(),
			"XDG_STATE_HOME":  t.TempDir(),
		}

		deps, out, _ := testDeps(newMockHC(), env, map[string]bool{})
		if rc := Run(context.Background(), []string{"mail", "send", "lin-s5", "hello", "--from", "lin-s1", "--json"}, deps); rc != 0 {
			t.Fatalf("mail send rc=%d", rc)
		}
		sendDoc := assertSchemaVersion(t, out.String())
		msgMap, _ := sendDoc["message"].(map[string]any)
		msgID, _ := msgMap["id"].(string)
		if msgID == "" {
			t.Fatalf("missing message.id in %v", sendDoc)
		}

		deps, out, _ = testDeps(newMockHC(), env, map[string]bool{})
		if rc := Run(context.Background(), []string{"mail", "inbox", "--lineage", "lin-s5", "--unread", "--json"}, deps); rc != 0 {
			t.Fatalf("mail inbox rc=%d", rc)
		}
		assertSchemaVersion(t, out.String())

		deps, out, _ = testDeps(newMockHC(), env, map[string]bool{})
		if rc := Run(context.Background(), []string{"mail", "ack", msgID, "--lineage", "lin-s5", "--json"}, deps); rc != 0 {
			t.Fatalf("mail ack rc=%d", rc)
		}
		assertSchemaVersion(t, out.String())
	})
}
