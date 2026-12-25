package station

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
)

type fakeRunner struct {
	mu       sync.Mutex
	terms    []hc.Terminal
	allTerms []hc.Terminal
	sent     [][2]string
	readByID map[string]string
	sendErr  error
	failGet  map[string]bool
	failList bool
	// cycleRecord/cycled record CycleFunc invocations for fail-closed tests.
	cycleRecord *sync.Mutex
	cycled      []string
}

func (f *fakeRunner) recordCycle(addr string) {
	if f.cycleRecord == nil {
		return
	}
	f.cycleRecord.Lock()
	f.cycled = append(f.cycled, addr)
	f.cycleRecord.Unlock()
}

func (f *fakeRunner) cycledList() []string {
	if f.cycleRecord == nil {
		return nil
	}
	f.cycleRecord.Lock()
	defer f.cycleRecord.Unlock()
	return append([]string(nil), f.cycled...)
}

func (f *fakeRunner) resetCycles() {
	if f.cycleRecord == nil {
		return
	}
	f.cycleRecord.Lock()
	f.cycled = nil
	f.cycleRecord.Unlock()
}

func (f *fakeRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(args) == 0 {
		return nil, []byte("no args"), 2, nil
	}
	switch args[0] {
	case "ls":
		if f.failList {
			return nil, []byte("fake list failure"), 1, nil
		}
		list := f.terms
		for _, a := range args[1:] {
			if a == "--all" && len(f.allTerms) > 0 {
				list = append(append([]hc.Terminal(nil), f.terms...), f.allTerms...)
				break
			}
		}
		b, err := json.Marshal(map[string]any{"terminals": list})
		return b, nil, 0, err
	case "get":
		target := args[1]
		if f.failGet[target] {
			return nil, []byte(errFakeGet.Error()), 1, nil
		}
		for _, term := range append(append([]hc.Terminal(nil), f.terms...), f.allTerms...) {
			if term.Address == target || term.Name == target {
				b, err := json.Marshal(term)
				return b, nil, 0, err
			}
		}
		return nil, []byte("not found"), 1, nil
	case "read":
		if f.readByID != nil && len(args) > 1 {
			if body, ok := f.readByID[args[1]]; ok {
				return []byte(body), nil, 0, nil
			}
		}
		return []byte(""), nil, 0, nil
	case "send":
		if f.sendErr != nil {
			return nil, []byte(f.sendErr.Error()), 1, nil
		}
		f.sent = append(f.sent, [2]string{args[1], args[2]})
		return []byte("ok"), nil, 0, nil
	default:
		return nil, []byte("unhandled"), 64, nil
	}
}

func (f *fakeRunner) setStatus(addr, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.terms {
		if f.terms[i].Address == addr {
			f.terms[i].Status = &hc.Status{State: status}
		}
	}
}

func (f *fakeRunner) sentMessages() [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][2]string, len(f.sent))
	copy(out, f.sent)
	return out
}

func TestSocketPath_FallbackAndHelpers(t *testing.T) {
	t.Parallel()
	longDir := "/tmp/" + strings.Repeat("a", 95)

	tests := []struct {
		name       string
		xdgRuntime string
		wantDir    string
		wantSock   string
		wantPID    string
	}{
		{
			name:       "unset XDG_RUNTIME_DIR uses /tmp",
			xdgRuntime: "",
			wantDir:    "/tmp/herdr-fleet",
			wantSock:   "/tmp/herdr-fleet/station.sock",
			wantPID:    "/tmp/herdr-fleet/station.pid",
		},
		{
			name:       "short XDG_RUNTIME_DIR honored",
			xdgRuntime: "/run/user/1000",
			wantDir:    "/run/user/1000/herdr-fleet",
			wantSock:   "/run/user/1000/herdr-fleet/station.sock",
			wantPID:    "/run/user/1000/herdr-fleet/station.pid",
		},
		{
			name:       "long XDG_RUNTIME_DIR falls back to /tmp",
			xdgRuntime: longDir,
			wantDir:    "/tmp/herdr-fleet",
			wantSock:   "/tmp/herdr-fleet/station.sock",
			wantPID:    "/tmp/herdr-fleet/station.pid",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			getenv := func(k string) string {
				if k == "XDG_RUNTIME_DIR" {
					return tc.xdgRuntime
				}
				return ""
			}
			if got := RuntimeDir(getenv); got != tc.wantDir {
				t.Fatalf("RuntimeDir() = %q, want %q", got, tc.wantDir)
			}
			if got := SocketPath(getenv); got != tc.wantSock {
				t.Fatalf("SocketPath() = %q, want %q", got, tc.wantSock)
			}
			if got := PIDPath(getenv); got != tc.wantPID {
				t.Fatalf("PIDPath() = %q, want %q", got, tc.wantPID)
			}
		})
	}
}

func TestFilterScope_Hierarchy(t *testing.T) {
	t.Parallel()
	// Tree: C -> C2 -> [W1, W2] and C -> [W3], plus standalone S.
	peers := []Peer{
		{Address: "tC", Name: "fl0-orch-1", Lane: "fleet-orchestrator"},
		{Address: "tC2", Name: "fl1-orch-1", Parent: "tC", Lane: "fleet-orchestrator"},
		{Address: "tW1", Name: "fl2-coder-1", Parent: "tC2", Lane: "fleet-coder"},
		{Address: "tW2", Name: "fl2-rev-1", Parent: "tC2", Lane: "fleet-reviewer"},
		{Address: "tW3", Name: "fl1-mech-1", Parent: "tC", Lane: "fleet-mechanic"},
		{Address: "tS", Name: "solo", Lane: "fleet-coder"},
	}

	addrList := func(ps []Peer) []string {
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = p.Address
		}
		return out
	}

	tests := []struct {
		name   string
		caller string
		all    bool
		want   []string
	}{
		{
			name:   "all=true returns every peer",
			caller: "tC",
			all:    true,
			want:   []string{"tC", "tC2", "tW1", "tW2", "tW3", "tS"},
		},
		{
			name:   "empty caller returns every peer",
			caller: "",
			all:    false,
			want:   []string{"tC", "tC2", "tW1", "tW2", "tW3", "tS"},
		},
		{
			name:   "coordinator C sees direct children [C2, W3]",
			caller: "tC",
			want:   []string{"tC2", "tW3"},
		},
		{
			name:   "sub-coordinator C2 sees direct children [W1, W2]",
			caller: "tC2",
			want:   []string{"tW1", "tW2"},
		},
		{
			name:   "sub-coordinator lookup by name works",
			caller: "fl1-orch-1",
			want:   []string{"tW1", "tW2"},
		},
		{
			name:   "worker W1 sees parent C2 and sibling W2",
			caller: "tW1",
			want:   []string{"tC2", "tW2"},
		},
		{
			name:   "worker W3 sees parent C and sibling C2",
			caller: "tW3",
			want:   []string{"tC", "tC2"},
		},
		{
			name:   "standalone peer sees empty slice",
			caller: "tS",
			want:   []string{},
		},
		{
			name:   "unknown caller sees empty slice",
			caller: "tUnknown",
			want:   []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := addrList(FilterScope(peers, tc.caller, tc.all))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("FilterScope(%q, all=%v) = %v, want %v", tc.caller, tc.all, got, tc.want)
			}
		})
	}
}

func TestFilterScope_LineageAcrossMultiLevelCycles(t *testing.T) {
	t.Parallel()
	// 3-level tree after gen0 cycled (t0 -> t10) and gen1 cycled (t1 -> t11).
	// Children still carry stale hc Parent addresses (t0, t1), while ParentLineage is durable.
	peers := []Peer{
		{Address: "t10", Name: "fl0-orch-2", Lineage: "lin-g0", Gen: "0", Lane: "fleet-orchestrator"},
		{Address: "t11", Name: "fl1-orch-2", Parent: "t0", ParentLineage: "lin-g0", Lineage: "lin-g1", Gen: "1", Lane: "fleet-orchestrator"},
		{Address: "tW1", Name: "fl2-coder-1", Parent: "t1", ParentLineage: "lin-g1", Lineage: "lin-w1", Gen: "2", Lane: "fleet-coder"},
		{Address: "tW2", Name: "fl2-rev-1", Parent: "t1", ParentLineage: "lin-g1", Lineage: "lin-w2", Gen: "2", Lane: "fleet-reviewer"},
		{Address: "tLegacy", Name: "fl1-mech-1", Parent: "t10", Lane: "fleet-mechanic"},
	}

	addrList := func(ps []Peer) []string {
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = p.Address
		}
		return out
	}

	tests := []struct {
		name   string
		caller string
		want   []string
	}{
		{name: "cycled gen0 sees gen1 child and legacy address child", caller: "t10", want: []string{"t11", "tLegacy"}},
		{name: "cycled gen1 sees gen2 children despite stale hc Parent", caller: "t11", want: []string{"tW1", "tW2"}},
		{name: "gen2 worker sees cycled gen1 parent and sibling", caller: "tW1", want: []string{"t11", "tW2"}},
		{name: "legacy child without ParentLineage still falls back to Parent addr", caller: "tLegacy", want: []string{"t10", "t11"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := addrList(FilterScope(peers, tc.caller, false))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("FilterScope(%q) = %v, want %v", tc.caller, got, tc.want)
			}
		})
	}
}

func TestServerAndClient_EndToEnd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tC", Name: "fl0-orch-1", State: "live",
				Labels: map[string]string{"fleet.lineage": "lin-c", "fleet.lane": "fleet-orchestrator", "fleet.gen": "0"},
			},
			{
				Address: "tC2", Name: "fl1-orch-1", Parent: "tC", State: "live",
				Labels: map[string]string{"fleet.lineage": "lin-c2", "fleet.lane": "fleet-orchestrator", "fleet.gen": "1"},
			},
			{
				Address: "tW1", Name: "fl2-coder-1", Parent: "tC2", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{"fleet.lineage": "lin-w1", "fleet.lane": "fleet-coder", "fleet.harness": "claude"},
			},
			{
				Address: "tW2", Name: "fl2-rev-1", Parent: "tC2", State: "live",
				Status: &hc.Status{State: "working"},
				Labels: map[string]string{"fleet.lineage": "lin-w2", "fleet.lane": "fleet-reviewer", "fleet.harness": "codex"},
			},
			{
				Address: "tW3", Name: "fl1-mech-1", Parent: "tC", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{"fleet.lineage": "lin-w3", "fleet.lane": "fleet-mechanic", "fleet.harness": "opencode"},
			},
		},
	}

	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		SocketPath:    sockPath,
		FlushInterval: 50 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()

	client := NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 1. /health
	h, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health() error: %v", err)
	}
	if !h.OK || h.Peers != 5 {
		t.Fatalf("Health() = %+v, want ok=true peers=5", h)
	}

	// 2. Scoped /peers for C2 -> [W1, W2]
	scoped, err := client.Peers(ctx, PeersOptions{Caller: "tC2"})
	if err != nil {
		t.Fatalf("Peers(tC2) error: %v", err)
	}
	if len(scoped) != 2 || scoped[0].Address != "tW1" || scoped[1].Address != "tW2" {
		t.Fatalf("Peers(tC2) = %+v, want [tW1, tW2]", scoped)
	}

	// 3. Cross-subtree discover with role + query
	disc, err := client.Peers(ctx, PeersOptions{All: true, Role: "mechanic", Query: "opencode"})
	if err != nil {
		t.Fatalf("Peers(discover) error: %v", err)
	}
	if len(disc) != 1 || disc[0].Address != "tW3" {
		t.Fatalf("Peers(discover) = %+v, want [tW3]", disc)
	}

	// 4. Direct peer-to-peer mail W1 -> W3 (live idle -> immediate delivery)
	sendResp, err := client.SendMail(ctx, SendMailRequest{
		From: "lin-w1",
		To:   "lin-w3",
		Body: "can you check CI?",
	})
	if err != nil {
		t.Fatalf("SendMail(W1->W3) error: %v", err)
	}
	if !sendResp.Delivered || sendResp.TargetAddress != "tW3" {
		t.Fatalf("SendMail(W1->W3) = %+v, want delivered=true target=tW3", sendResp)
	}
	if got := runner.sentMessages(); len(got) != 1 || got[0][0] != "tW3" || !strings.Contains(got[0][1], "can you check CI?") {
		t.Fatalf("runner sent = %+v, want notice to tW3", got)
	}

	// 5. Working peer W2 queues message; FlushPending delivers once idle
	queuedResp, err := client.SendMail(ctx, SendMailRequest{
		From: "lin-w1",
		To:   "tW2",
		Body: "review ready",
	})
	if err != nil {
		t.Fatalf("SendMail(W1->W2) error: %v", err)
	}
	if queuedResp.Delivered {
		t.Fatalf("expected working peer W2 message to remain queued")
	}

	runner.setStatus("tW2", "idle")
	if err := srv.FlushPending(ctx); err != nil {
		t.Fatalf("FlushPending() error: %v", err)
	}
	sent := runner.sentMessages()
	if len(sent) != 2 || sent[1][0] != "tW2" || !strings.Contains(sent[1][1], "review ready") {
		t.Fatalf("after FlushPending sent = %+v, want delivery to tW2", sent)
	}

	// 6. Offline recipient queues durably under sanitized lineage
	offResp, err := client.SendMail(ctx, SendMailRequest{
		From: "lin-c",
		To:   "lin-offline-1",
		Body: "survives restart",
	})
	if err != nil {
		t.Fatalf("SendMail(offline) error: %v", err)
	}
	if offResp.Delivered {
		t.Fatalf("offline send should not report delivered")
	}
	offInbox, err := mail.Inbox(stateDir, "lin-offline-1", true)
	if err != nil || len(offInbox) != 1 || offInbox[0].Body != "survives restart" {
		t.Fatalf("offline durable inbox = %+v, err=%v", offInbox, err)
	}

	// 7. Inbox + Ack via HTTP client
	inbox, err := client.Inbox(ctx, "lin-w3", true)
	if err != nil {
		t.Fatalf("Inbox(lin-w3) error: %v", err)
	}
	if len(inbox.Messages) != 1 || !inbox.Messages[0].Delivered {
		t.Fatalf("Inbox(lin-w3) = %+v", inbox)
	}
	if err := client.Ack(ctx, "lin-w3", sendResp.Message.ID); err != nil {
		t.Fatalf("Ack(lin-w3) error: %v", err)
	}
	unreadAfter, err := client.Inbox(ctx, "lin-w3", true)
	if err != nil {
		t.Fatalf("Inbox(lin-w3, unread) error: %v", err)
	}
	if len(unreadAfter.Messages) != 0 {
		t.Fatalf("expected 0 unread after ack, got %+v", unreadAfter.Messages)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve() returned error on cancel: %v", err)
	}
}

func TestClient_Unavailable(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "does-not-exist.sock")
	client := NewClient(sockPath)
	_, err := client.Health(context.Background())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Health() err = %v, want ErrUnavailable", err)
	}
}

func TestServe_FlockPreventsDualDaemon(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")

	srv1 := NewServer(ServerConfig{
		StateDir:   stateDir,
		SocketPath: sockPath,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv1.Serve(ctx)
	}()

	client := NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	srv2 := NewServer(ServerConfig{
		StateDir:   stateDir,
		SocketPath: sockPath,
	})
	err := srv2.Serve(ctx)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Serve() err = %v, want ErrAlreadyRunning", err)
	}

	// First server must remain healthy and its socket intact.
	if h, err := client.Health(ctx); err != nil || !h.OK {
		t.Fatalf("first server unhealthy after rejected second serve: h=%+v err=%v", h, err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("first Serve() error: %v", err)
	}
}

func TestCheckBudgets_AndBudgetsEndpoint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tIdleOver",
				Name:    "fl1-coder-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-idle",
					"fleet.harness": "opencode",
				},
			},
			{
				Address: "tWorkOver",
				Name:    "fl1-rev-1",
				State:   "live",
				Status:  &hc.Status{State: "working"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-work",
					"fleet.harness": "opencode",
				},
			},
			{
				Address: "tOK",
				Name:    "fl1-mech-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-ok",
					"fleet.harness": "opencode",
				},
			},
		},
		readByID: map[string]string{
			"tIdleOver": "165.0K (16%)",
			"tWorkOver": "180.0K (18%)",
			"tOK":       "20.0K (2%)",
		},
	}

	var mu sync.Mutex
	var cycled []string
	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		SocketPath:    sockPath,
		FlushInterval: 500 * time.Millisecond,
		Options: ServerOptions{
			AutoRespawn:    true,
			RespawnTokens:  150000,
			BudgetInterval: 500 * time.Millisecond,
			StateDir:       stateDir,
			CycleFunc: func(_ context.Context, addr string) error {
				mu.Lock()
				cycled = append(cycled, addr)
				mu.Unlock()
				return nil
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()

	client := NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Verify GET /budgets returns live fleet snapshots.
	snaps, err := client.Budgets(ctx)
	if err != nil {
		t.Fatalf("Budgets() error: %v", err)
	}
	if len(snaps) != 3 {
		t.Fatalf("Budgets() len = %d, want 3", len(snaps))
	}

	// First check: cycles tIdleOver once, warns tWorkOver once, leaves tOK alone.
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets() #1 error: %v", err)
	}
	// Second check immediately: tIdleOver already cycled and reset; make cycle fail next test or verify mail.
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets() #2 error: %v", err)
	}

	mu.Lock()
	gotCycled := append([]string(nil), cycled...)
	mu.Unlock()
	if len(gotCycled) < 1 || gotCycled[0] != "tIdleOver" {
		t.Fatalf("cycled = %v, want first to be tIdleOver", gotCycled)
	}
	for _, a := range gotCycled {
		if a == "tWorkOver" || a == "tOK" {
			t.Fatalf("unexpected cycle of %s (cycled=%v)", a, gotCycled)
		}
	}

	msgs, err := mail.Inbox(stateDir, "lin-work", true)
	if err != nil {
		t.Fatalf("Inbox(lin-work) error: %v", err)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "180000/150000") || !strings.Contains(msgs[0].Body, "fleet ready-to-cycle") {
		t.Fatalf("lin-work warning mail = %+v, want 1 message citing 180000/150000 and fleet ready-to-cycle", msgs)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve() error: %v", err)
	}
}

func TestCheckBudgets_SkipsRetiredPredecessor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")

	if err := lineage.RecordCycle(stateDir, "lin-orch", lineage.CycleEntry{
		OldAddress: "tRetired",
		NewAddress: "tActive",
		Reason:     "threshold",
		Timestamp:  "2026-12-23T14:00:00Z",
	}); err != nil {
		t.Fatalf("RecordCycle error: %v", err)
	}

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tRetired",
				Name:    "fl0-orch-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-orch",
					"fleet.harness": "opencode",
				},
			},
			{
				Address: "tActive",
				Name:    "fl0-orch-2",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-orch",
					"fleet.harness": "opencode",
				},
			},
		},
		readByID: map[string]string{
			"tRetired": "190.0K (19%)",
			"tActive":  "160.0K (16%)",
		},
	}

	var mu sync.Mutex
	var cycled []string
	srv := NewServer(ServerConfig{
		HC:         hc.New(runner),
		StateDir:   stateDir,
		SocketPath: filepath.Join(dir, "station.sock"),
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			StateDir:      stateDir,
			CycleFunc: func(_ context.Context, addr string) error {
				mu.Lock()
				cycled = append(cycled, addr)
				mu.Unlock()
				return nil
			},
		},
	})

	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() error: %v", err)
	}
	mu.Lock()
	got := append([]string(nil), cycled...)
	mu.Unlock()
	if !reflect.DeepEqual(got, []string{"tActive"}) {
		t.Fatalf("cycled = %v, want [tActive] (tRetired must be skipped)", got)
	}
}

func TestCollectBudgets_StatusPrecedenceDropsBareLabel(t *testing.T) {
	t.Parallel()
	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tPrimary",
				Name:    "fl1-coder-1",
				State:   "live",
				Status:  &hc.Status{State: "working"},
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-p", "fleet.status": "idle", "status": "idle"},
			},
			{
				Address: "tFallback",
				Name:    "fl1-coder-2",
				State:   "live",
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-f", "fleet.status": "done", "status": "working"},
			},
			{
				Address: "tBareOnly",
				Name:    "fl1-coder-3",
				State:   "live",
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-b", "status": "idle"},
			},
		},
	}
	srv := NewServer(ServerConfig{HC: hc.New(runner), StateDir: t.TempDir()})
	snaps, err := srv.collectBudgets(context.Background())
	if err != nil {
		t.Fatalf("collectBudgets() error: %v", err)
	}
	byAddr := map[string]string{}
	for _, s := range snaps {
		byAddr[s.Address] = s.Status
	}
	if byAddr["tPrimary"] != "working" {
		t.Fatalf("tPrimary status = %q, want working (Status.State must win)", byAddr["tPrimary"])
	}
	if byAddr["tFallback"] != "done" {
		t.Fatalf("tFallback status = %q, want done (fleet.status fallback)", byAddr["tFallback"])
	}
	if byAddr["tBareOnly"] != "" {
		t.Fatalf("tBareOnly status = %q, want empty (bare Labels[status] must be dropped)", byAddr["tBareOnly"])
	}
}

func TestCheckBudgets_FailClosedStatuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    *hc.Status
		labels    map[string]string
		wantCycle bool
	}{
		{"working", &hc.Status{State: "working"}, nil, false},
		{"blocked", &hc.Status{State: "blocked"}, nil, false},
		{"unknown", &hc.Status{State: "unknown"}, nil, false},
		{"empty-status", &hc.Status{State: ""}, nil, false},
		{"nil-status", nil, nil, false},
		{"bare-label-idle-ignored", nil, map[string]string{"status": "idle"}, false},
		{"explicit-idle", &hc.Status{State: "idle"}, nil, true},
		{"explicit-done", &hc.Status{State: "done"}, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			labels := map[string]string{
				"fleet":         "1",
				"fleet.lineage": "lin-" + tc.name,
				"fleet.harness": "opencode",
			}
			for k, v := range tc.labels {
				labels[k] = v
			}
			runner := &fakeRunner{
				terms: []hc.Terminal{{
					Address: "t1",
					Name:    "fl1-coder-1",
					State:   "live",
					Status:  tc.status,
					Labels:  labels,
				}},
				readByID: map[string]string{"t1": "180.0K (18%)"},
			}
			var cycled []string
			srv := NewServer(ServerConfig{
				HC:       hc.New(runner),
				StateDir: t.TempDir(),
				Options: ServerOptions{
					AutoRespawn:   true,
					RespawnTokens: 150000,
					CycleFunc: func(_ context.Context, addr string) error {
						cycled = append(cycled, addr)
						return nil
					},
				},
			})
			if err := srv.CheckBudgets(context.Background()); err != nil {
				t.Fatalf("CheckBudgets() error: %v", err)
			}
			got := len(cycled) > 0
			if got != tc.wantCycle {
				t.Fatalf("cycled=%v (list=%v), want %v", got, cycled, tc.wantCycle)
			}
		})
	}
}

func TestCheckBudgets_BackoffProgressionAndReset(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	runner := &fakeRunner{
		terms: []hc.Terminal{{
			Address: "t1",
			Name:    "fl1-coder-1",
			State:   "live",
			Status:  &hc.Status{State: "working"},
			Labels: map[string]string{
				"fleet":         "1",
				"fleet.lineage": "lin-bo",
				"fleet.harness": "opencode",
			},
		}},
		readByID: map[string]string{"t1": "170.0K (17%)"},
	}
	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			Now:           func() time.Time { return now },
		},
	})

	wantSteps := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second, 300 * time.Second}
	for i, wantDur := range wantSteps {
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("step %d CheckBudgets error: %v", i, err)
		}
		snaps, err := srv.collectBudgets(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		st := snaps[0]
		if st.BackoffStep != i+1 {
			t.Fatalf("step %d BackoffStep = %d, want %d", i, st.BackoffStep, i+1)
		}
		if st.NextEligibleAt == nil || !st.NextEligibleAt.Equal(now.Add(wantDur)) {
			t.Fatalf("step %d NextEligibleAt = %v, want %v", i, st.NextEligibleAt, now.Add(wantDur))
		}
		now = *st.NextEligibleAt
	}

	// Telemetry drops below threshold -> resets backoff and warned state.
	runner.mu.Lock()
	runner.readByID["t1"] = "20.0K (2%)"
	runner.mu.Unlock()
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatal(err)
	}
	snaps, err := srv.collectBudgets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snaps[0].BackoffStep != 0 || snaps[0].NextEligibleAt != nil || snaps[0].WarnedAt != nil {
		t.Fatalf("expected reset after healthy telemetry, got %+v", snaps[0])
	}
}

func TestReadyAndBusyEndpoints_AndLineagePrecedence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)

	runner := &fakeRunner{
		terms: []hc.Terminal{{
			Address: "t1",
			Name:    "fl1-coder-1",
			State:   "live",
			Status:  &hc.Status{State: "idle"},
			Labels: map[string]string{
				"fleet":         "1",
				"fleet.lineage": "lin-rb",
				"fleet.harness": "opencode",
			},
		}},
		readByID: map[string]string{"t1": "175.0K (17%)"},
	}

	var mu sync.Mutex
	var cycled []string
	srv := NewServer(ServerConfig{
		HC:         hc.New(runner),
		StateDir:   stateDir,
		SocketPath: sockPath,
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			Now:           func() time.Time { return now },
			CycleFunc: func(_ context.Context, addr string) error {
				mu.Lock()
				cycled = append(cycled, addr)
				mu.Unlock()
				return nil
			},
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	client := NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// TTL over MaxBusyTTL is rejected.
	if _, err := client.SetBusy(ctx, BusyRequest{Lineage: "lin-rb", TTL: "90m"}); err == nil {
		t.Fatal("expected error for ttl > 60m")
	}

	// Set busy lease; lineage wins over address.
	bResp, err := client.SetBusy(ctx, BusyRequest{
		Lineage: "lin-rb",
		Address: "t1",
		TTL:     "15m",
		Reason:  "running migration",
	})
	if err != nil {
		t.Fatalf("SetBusy error: %v", err)
	}
	if !bResp.OK || bResp.Key != "lin-rb" || bResp.BusyUntil == nil || !bResp.BusyUntil.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("SetBusy resp = %+v", bResp)
	}

	// CheckBudgets must respect the busy lease even though peer is idle and over budget.
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(cycled) != 0 {
		mu.Unlock()
		t.Fatalf("cycled during busy lease: %v", cycled)
	}
	mu.Unlock()

	// ReadyToCycle clears lease + backoff and triggers immediate cycle when over budget.
	rResp, err := client.ReadyToCycle(ctx, ReadyRequest{
		Lineage: "lin-rb",
		Address: "t1",
		Note:    "checkpointed",
	})
	if err != nil {
		t.Fatalf("ReadyToCycle error: %v", err)
	}
	if !rResp.OK || rResp.Key != "lin-rb" || !rResp.ReadyFlag || !rResp.CycleTriggered {
		t.Fatalf("ReadyToCycle resp = %+v", rResp)
	}
	mu.Lock()
	got := append([]string(nil), cycled...)
	mu.Unlock()
	if !reflect.DeepEqual(got, []string{"t1"}) {
		t.Fatalf("cycled = %v, want [t1]", got)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve() error: %v", err)
	}
}

func TestADR0014_StationLifecycleAndAutoRespawn(t *testing.T) {
	t.Parallel()

	t.Run("DeriveLifecycle distinguishes independent, bound, and legacy-bound", func(t *testing.T) {
		t.Parallel()
		if got := DeriveLifecycle(map[string]string{"fleet.lifecycle": "bound"}, true); got != "bound" {
			t.Fatalf("got %q, want bound", got)
		}
		if got := DeriveLifecycle(map[string]string{"fleet.lifecycle": "independent"}, false); got != "independent" {
			t.Fatalf("got %q, want independent", got)
		}
		if got := DeriveLifecycle(map[string]string{}, true); got != "legacy-bound" {
			t.Fatalf("got %q, want legacy-bound", got)
		}
		if got := DeriveLifecycle(map[string]string{}, false); got != "independent" {
			t.Fatalf("got %q, want independent", got)
		}
	})

	t.Run("FilterScope and FilterPeers handle bound hierarchy and lifecycle filter", func(t *testing.T) {
		t.Parallel()
		peers := []Peer{
			{Address: "tOwner", Name: "fl0-orchestrator-1", Lineage: "lin-owner", Lifecycle: "independent"},
			{Address: "tInd", Name: "fl1-coder-1", ParentLineage: "lin-owner", Lineage: "lin-ind", Lifecycle: "independent"},
			{Address: "tB1", Name: "fl1-coder-2", Parent: "tOwner", ParentLineage: "lin-owner", Lineage: "lin-b1", Lifecycle: "bound", DieWithParent: true},
			{Address: "tB2", Name: "fl1-reviewer-1", Parent: "tOwner", ParentLineage: "lin-owner", Lineage: "lin-b2", Lifecycle: "bound", DieWithParent: true},
		}
		ownerView := FilterScope(peers, "tOwner", false)
		if len(ownerView) != 3 {
			t.Fatalf("owner view len=%d, want 3 (ind + 2 bound): %+v", len(ownerView), ownerView)
		}
		boundOnly := FilterPeers(peers, PeersOptions{All: true, Lifecycle: "bound"})
		if len(boundOnly) != 2 {
			t.Fatalf("bound filter len=%d, want 2: %+v", len(boundOnly), boundOnly)
		}
		workerView := FilterScope(peers, "tB1", false)
		hasOwner, hasSibling := false, false
		for _, p := range workerView {
			if p.Address == "tOwner" {
				hasOwner = true
			}
			if p.Address == "tB2" {
				hasSibling = true
			}
		}
		if !hasOwner || !hasSibling {
			t.Fatalf("bound worker view missing owner/sibling: %+v", workerView)
		}
	})

	t.Run("CheckBudgets skips bound child, defers owner without backoff, reaps closed bound mailbox", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		closedMbox, err := mail.Path(stateDir, "lin-closed-bound")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(closedMbox), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(closedMbox, []byte(`{"id":"m1","from":"x","to":"lin-closed-bound","body":"bye"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dwpTrue := true
		now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOwner",
					Name:    "fl0-orchestrator-1",
					State:   "live",
					Status:  &hc.Status{State: "idle"},
					Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-owner", "fleet.lifecycle": "independent", "fleet.harness": "opencode"},
				},
				{
					Address:       "tBound",
					Name:          "fl1-coder-1",
					State:         "live",
					Parent:        "tOwner",
					DieWithParent: &dwpTrue,
					Status:        &hc.Status{State: "idle"},
					Labels:        map[string]string{"fleet": "1", "fleet.lineage": "lin-bound", "fleet.lifecycle": "bound", "fleet.harness": "opencode"},
				},
			},
			allTerms: []hc.Terminal{
				{
					Address:       "tClosed",
					Name:          "fl1-coder-9",
					State:         "finished",
					Parent:        "tOwner",
					DieWithParent: &dwpTrue,
					Labels:        map[string]string{"fleet": "1", "fleet.lineage": "lin-closed-bound", "fleet.lifecycle": "bound"},
				},
			},
			readByID: map[string]string{
				"tOwner": "180.0K (18%)",
				"tBound": "180.0K (18%)",
			},
		}
		var cycled []string
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options: ServerOptions{
				AutoRespawn:   true,
				RespawnTokens: 150000,
				Now:           func() time.Time { return now },
				CycleFunc: func(_ context.Context, addr string) error {
					cycled = append(cycled, addr)
					return nil
				},
			},
		})
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(cycled) != 0 {
			t.Fatalf("expected neither owner nor bound child cycled, got %v", cycled)
		}
		srv.budgetMu.Lock()
		ownerState := srv.respawnStates["lin-owner"]
		srv.budgetMu.Unlock()
		if ownerState.BackoffStep != 0 || ownerState.NextEligibleAt != nil {
			t.Fatalf("owner backoff must not increment when deferred by live bound child: %+v", ownerState)
		}
		if _, statErr := os.Stat(closedMbox); !os.IsNotExist(statErr) {
			t.Fatalf("expected closed bound mailbox %s pruned, err=%v", closedMbox, statErr)
		}
	})
}

func TestCheckBudgets_RecordsLastErrorOnCycleFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	runner := &fakeRunner{
		terms: []hc.Terminal{{
			Address: "t16",
			Name:    "fl0-orchestrator-1",
			State:   "live",
			Status:  &hc.Status{State: "idle"},
			Labels: map[string]string{
				"fleet":         "1",
				"fleet.lineage": "lin-err",
				"fleet.harness": "opencode",
			},
		}},
		readByID: map[string]string{"t16": "180.0K (18%)"},
	}

	var mu sync.Mutex
	var cycleErr error = errors.New("  hc run failed: " + strings.Repeat("x", 260) + "  ")
	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			Now:           func() time.Time { return now },
			CycleFunc: func(_ context.Context, _ string) error {
				mu.Lock()
				defer mu.Unlock()
				return cycleErr
			},
		},
	})

	getBudgetRow := func(t *testing.T) struct {
		Address     string `json:"address"`
		BackoffStep int    `json:"backoff_step"`
		LastError   string `json:"last_error"`
	} {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/budgets", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /budgets status=%d body=%s", rec.Code, rec.Body.String())
		}
		var rows []struct {
			Address     string `json:"address"`
			BackoffStep int    `json:"backoff_step"`
			LastError   string `json:"last_error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("unmarshal /budgets: %v body=%s", err, rec.Body.String())
		}
		if len(rows) != 1 {
			t.Fatalf("GET /budgets len=%d, want 1", len(rows))
		}
		return rows[0]
	}

	// 1. Cycle failure records trimmed, capped (<= 240 chars) last_error in GET /budgets.
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() error: %v", err)
	}
	row := getBudgetRow(t)
	if row.BackoffStep != 1 {
		t.Fatalf("BackoffStep = %d, want 1", row.BackoffStep)
	}
	if row.LastError == "" {
		t.Fatalf("expected non-empty last_error in GET /budgets after cycle failure, got %+v", row)
	}
	if !strings.HasPrefix(row.LastError, "hc run failed: ") {
		t.Fatalf("last_error should be trimmed and start with 'hc run failed: ', got %q", row.LastError)
	}
	if len(row.LastError) > 240 {
		t.Fatalf("last_error len=%d exceeds 240 chars", len(row.LastError))
	}

	// 2. Below-threshold reset clears last_error.
	runner.mu.Lock()
	runner.readByID["t16"] = "20.0K (2%)"
	runner.mu.Unlock()
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() reset error: %v", err)
	}
	row = getBudgetRow(t)
	if row.LastError != "" || row.BackoffStep != 0 {
		t.Fatalf("expected last_error cleared and backoff reset, got %+v", row)
	}

	// 3. Re-fail then succeed clears last_error.
	runner.mu.Lock()
	runner.readByID["t16"] = "180.0K (18%)"
	runner.mu.Unlock()
	mu.Lock()
	cycleErr = errors.New("temporary failure")
	mu.Unlock()
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() fail #2 error: %v", err)
	}
	if row = getBudgetRow(t); row.LastError != "temporary failure" {
		t.Fatalf("expected last_error='temporary failure', got %q", row.LastError)
	}

	now = now.Add(60 * time.Second)
	mu.Lock()
	cycleErr = nil
	mu.Unlock()
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() success error: %v", err)
	}
	row = getBudgetRow(t)
	if row.LastError != "" || row.BackoffStep != 0 {
		t.Fatalf("expected last_error cleared on success, got %+v", row)
	}
}

func TestCanReachScope_AndFilterScopeHierarchical(t *testing.T) {
	t.Parallel()
	root := Peer{Address: "tRoot", Name: "fl0-orchestrator-1", Gen: "0", Lane: "fleet-orchestrator", Scope: ""}
	teamA := Peer{Address: "tA", Name: "fl1-orchestrator-1", Lineage: "lin-a", Scope: "a"}
	teamAChild := Peer{Address: "tAB", Name: "fl2-coder-1", Parent: "tA", ParentLineage: "lin-a", Lineage: "lin-ab", Scope: "a/b"}
	teamB := Peer{Address: "tB", Name: "fl1-coder-2", Scope: "b"}
	teamAA := Peer{Address: "tAA", Name: "fl1-coder-3", Scope: "aa"}
	otherCoord := Peer{Address: "tCoord", Name: "fl0-orchestrator-2", Gen: "0", Lane: "fleet-orchestrator", Scope: "z"}

	// Root reaches everything.
	for _, target := range []Peer{teamA, teamAChild, teamB, teamAA, otherCoord} {
		if !CanReachScope(root, target) {
			t.Errorf("root should reach %s (scope=%q)", target.Address, target.Scope)
		}
	}
	// Scope "a" reaches "a/b", root/other coordinator, NOT "b" and NOT "aa" (prefix boundary).
	if !CanReachScope(teamA, teamAChild) {
		t.Error("scope a should reach a/b")
	}
	if !CanReachScope(teamA, root) {
		t.Error("scope a should reach root coordinator")
	}
	if !CanReachScope(teamA, otherCoord) {
		t.Error("scope a should reach other fleet-orchestrator coordinator")
	}
	if CanReachScope(teamA, teamB) {
		t.Error("scope a must NOT reach scope b")
	}
	if CanReachScope(teamA, teamAA) {
		t.Error("scope a must NOT reach scope aa (prefix boundary)")
	}
	// Child in "a/b" reaches its direct parent "a" one hop up, and coordinators, NOT "b".
	if !CanReachScope(teamAChild, teamA) {
		t.Error("child a/b should reach direct parent a")
	}
	if CanReachScope(teamAChild, teamB) {
		t.Error("child a/b must NOT reach scope b")
	}

	peers := []Peer{root, teamA, teamAChild, teamB, teamAA, otherCoord}
	got := FilterScope(peers, "tA", false)
	wantAddrs := map[string]bool{"tRoot": true, "tAB": true, "tCoord": true}
	if len(got) != len(wantAddrs) {
		t.Fatalf("FilterScope(tA) len=%d, got=%+v, want %v", len(got), got, wantAddrs)
	}
	for _, p := range got {
		if !wantAddrs[p.Address] {
			t.Errorf("unexpected peer in FilterScope(tA): %+v", p)
		}
	}

	// Unscoped callers keep ADR-0009 behavior (owner sees direct children only).
	unscopedOwner := Peer{Address: "tO", Name: "fl0-o", Lineage: "lin-o"}
	unscopedChild := Peer{Address: "tC", Name: "fl1-c", ParentLineage: "lin-o", Lineage: "lin-c"}
	unscopedOther := Peer{Address: "tX", Name: "fl1-x", Lineage: "lin-x"}
	legacy := FilterScope([]Peer{unscopedOwner, unscopedChild, unscopedOther}, "tO", false)
	if len(legacy) != 1 || legacy[0].Address != "tC" {
		t.Fatalf("unscoped ADR-0009 FilterScope = %+v, want [tC]", legacy)
	}
}
