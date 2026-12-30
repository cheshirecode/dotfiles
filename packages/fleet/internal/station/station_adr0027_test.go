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
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

func TestStationHTTPSchemaVersion(t *testing.T) {
	origBuildID := BuildID
	BuildID = "test-sha-1"
	t.Cleanup(func() { BuildID = origBuildID })

	stateDir := t.TempDir()
	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   stateDir,
		HC:         hc.New(&fakeRunner{}),
	})

	checkEnvelope := func(t *testing.T, method, path string, body []byte) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s status=%d body=%s", method, path, rec.Code, rec.Body.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("%s %s invalid JSON: %v (body=%s)", method, path, err, rec.Body.String())
		}
		v, ok := doc["schema_version"].(float64)
		if !ok || int(v) != SchemaVersion {
			t.Fatalf("%s %s schema_version=%v (present=%v), want %d (body=%s)", method, path, doc["schema_version"], ok, SchemaVersion, rec.Body.String())
		}
		return doc
	}

	health := checkEnvelope(t, http.MethodGet, "/health", nil)
	if got, _ := health["build_id"].(string); got != "test-sha-1" {
		t.Fatalf("GET /health build_id=%q, want test-sha-1", got)
	}
	checkEnvelope(t, http.MethodGet, "/peers", nil)
	checkEnvelope(t, http.MethodGet, "/budgets", nil)
	checkEnvelope(t, http.MethodPost, "/respawn/ready", []byte(`{"lineage":"lin-1"}`))
	checkEnvelope(t, http.MethodPost, "/respawn/busy", []byte(`{"lineage":"lin-1","ttl":"1m"}`))
	checkEnvelope(t, http.MethodPost, "/respawn/ready-close", []byte(`{"lineage":"lin-1"}`))
	sendDoc := checkEnvelope(t, http.MethodPost, "/mail/send", []byte(`{"from":"lin-a","to":"lin-b","body":"hi"}`))
	checkEnvelope(t, http.MethodGet, "/mail/inbox?lineage=lin-b", nil)
	msg, _ := sendDoc["message"].(map[string]any)
	msgID, _ := msg["id"].(string)
	if msgID == "" {
		t.Fatalf("missing message.id in %v", sendDoc)
	}
	checkEnvelope(t, http.MethodPost, "/mail/ack", []byte(`{"lineage":"lin-b","id":"`+msgID+`"}`))
}

func TestStationClientSchemaVersionCompatibility(t *testing.T) {
	startStub := func(t *testing.T, bodies map[string]string) *Client {
		t.Helper()
		dir, err := os.MkdirTemp("/tmp", "st27-*")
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
			_, _ = w.Write([]byte(bodies[r.URL.Path]))
		})}
		go func() { _ = s.Serve(ln) }()
		t.Cleanup(func() { _ = s.Close(); _ = ln.Close() })
		return NewClient(sock)
	}

	ctx := context.Background()

	t.Run("rejects unsupported non-zero schema_version", func(t *testing.T) {
		c := startStub(t, map[string]string{
			"/health":  `{"schema_version":99,"ok":true,"peers":0}`,
			"/peers":   `{"schema_version":99,"peers":[]}`,
			"/budgets": `{"schema_version":99,"budgets":[]}`,
		})
		if _, err := c.Health(ctx); err == nil || !strings.Contains(err.Error(), "unsupported schema_version 99") {
			t.Fatalf("Health err=%v, want unsupported schema_version 99", err)
		}
		if _, err := c.Peers(ctx, PeersOptions{}); err == nil || !strings.Contains(err.Error(), "unsupported schema_version 99") {
			t.Fatalf("Peers err=%v, want unsupported schema_version 99", err)
		}
		if _, err := c.Budgets(ctx); err == nil || !strings.Contains(err.Error(), "unsupported schema_version 99") {
			t.Fatalf("Budgets err=%v, want unsupported schema_version 99", err)
		}
	})

	t.Run("tolerates legacy omitted schema_version and unknown additive fields", func(t *testing.T) {
		c := startStub(t, map[string]string{
			"/health":     `{"ok":true,"future_field":"ignored","peers":0}`,
			"/peers":      `{"future_field":"ignored","peers":[]}`,
			"/mail/inbox": `{"future_field":"ignored","messages":[]}`,
		})
		if _, err := c.Health(ctx); err != nil {
			t.Fatalf("Health err=%v", err)
		}
		if _, err := c.Peers(ctx, PeersOptions{}); err != nil {
			t.Fatalf("Peers err=%v", err)
		}
		if _, err := c.Inbox(ctx, "lin-1", false); err != nil {
			t.Fatalf("Inbox err=%v", err)
		}
	})

	t.Run("Client.Budgets accepts legacy bare JSON array", func(t *testing.T) {
		c := startStub(t, map[string]string{
			"/budgets": `[{"address":"t1","name":"n1"}]`,
		})
		snaps, err := c.Budgets(ctx)
		if err != nil {
			t.Fatalf("Budgets err=%v", err)
		}
		if len(snaps) != 1 || snaps[0].Address != "t1" {
			t.Fatalf("Budgets=%+v, want [{Address:t1}]", snaps)
		}
	})
}

func TestStationPersistedStateSchemaVersion(t *testing.T) {
	t.Run("stops.json writes envelope and rejects bad schema_version", func(t *testing.T) {
		stateDir := t.TempDir()
		if err := SaveStop(stateDir, StopRecord{Lineage: "lin-1", Reason: StopReasonStartupTooBig}); err != nil {
			t.Fatalf("SaveStop: %v", err)
		}
		raw, err := os.ReadFile(StopsPath(stateDir))
		if err != nil {
			t.Fatalf("read stops.json: %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal stops.json: %v", err)
		}
		if int(doc["schema_version"].(float64)) != SchemaVersion {
			t.Fatalf("stops.json schema_version=%v, want %d", doc["schema_version"], SchemaVersion)
		}
		// Reject wrong explicit schema_version.
		if err := os.WriteFile(StopsPath(stateDir), []byte(`{"schema_version":99,"stops":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadStops(stateDir, ""); err == nil || !strings.Contains(err.Error(), "unsupported schema_version 99") {
			t.Fatalf("LoadStops bad schema_version err=%v, want unsupported schema_version 99", err)
		}
		// Tolerate legacy bare array.
		if err := os.WriteFile(StopsPath(stateDir), []byte(`[{"lineage":"lin-old","reason":"startup-too-big"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		stops, err := LoadStops(stateDir, "")
		if err != nil || len(stops) != 1 || stops[0].Lineage != "lin-old" {
			t.Fatalf("LoadStops legacy stops=%+v err=%v", stops, err)
		}
	})

	t.Run("storm.json writes envelope and rejects bad schema_version", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "storm.json")
		g := NewStormGuard(StormGuardOptions{StatePath: path})
		if err := g.saveLocked(); err != nil {
			t.Fatalf("saveLocked: %v", err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal storm.json: %v", err)
		}
		if int(doc["schema_version"].(float64)) != SchemaVersion {
			t.Fatalf("storm.json schema_version=%v, want %d", doc["schema_version"], SchemaVersion)
		}
		if err := os.WriteFile(path, []byte(`{"schema_version":99,"states":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readStormState(path); err == nil || !strings.Contains(err.Error(), "unsupported schema_version 99") {
			t.Fatalf("readStormState bad schema_version err=%v, want unsupported schema_version 99", err)
		}
	})

	t.Run("respawn state.json writes envelope", func(t *testing.T) {
		stateDir := t.TempDir()
		srv := NewServer(ServerConfig{
			SocketPath: filepath.Join(t.TempDir(), "station.sock"),
			StateDir:   stateDir,
		})
		srv.respawnStates["lin-1"] = RespawnState{ReadyFlag: true}
		if err := srv.saveRespawnStatesLocked(); err != nil {
			t.Fatalf("saveRespawnStatesLocked: %v", err)
		}
		raw, err := os.ReadFile(srv.respawnStatePath())
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal state.json: %v", err)
		}
		if int(doc["schema_version"].(float64)) != SchemaVersion {
			t.Fatalf("state.json schema_version=%v, want %d", doc["schema_version"], SchemaVersion)
		}
	})
}
