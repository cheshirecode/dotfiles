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

	"github.com/cheshirecode/fleet/internal/bridge"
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
	// onList, when non-nil, runs once at the top of the ls case and is then
	// disarmed: a deterministic mid-gate injection point (the ADR-0024 close
	// gate lists terminals after all snapshots are taken, so a fleet busy or
	// a mail append issued here lands inside the TOCTOU window).
	onList func()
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
		if f.onList != nil {
			hook := f.onList
			f.onList = nil
			hook()
		}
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
	cycleDone := make(chan struct{}, 1)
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
				select {
				case cycleDone <- struct{}{}:
				default:
				}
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

	// TTL over MaxBusyTTL is rejected (2026-12-30: MaxBusyTTL is 4h, ADR-0024
	// amendment for the t106 cycle-2 handback-window incident).
	if _, err := client.SetBusy(ctx, BusyRequest{Lineage: "lin-rb", TTL: "5h"}); err == nil {
		t.Fatal("expected error for ttl > 4h")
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
	select {
	case <-cycleDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async CycleFunc to complete")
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

// TestBusyTTLCoversHandbackWindow (ADR-0024 amendment, t106 cycle-2 §6/§8):
// a single busy lease must cover a whole handback fire window — observed up
// to ~4h (busy hold set ~16:40Z, retry automations expiring ~20:40Z). The
// former 60m maximum forced the coordinator to re-arm fragile one-shot
// re-arm automations mid-window; a forgotten re-arm let auto-respawn cycle a
// terminal while the handback was still coordinating. The cap and this test
// move together: lowering the cap below the window re-opens the incident.
func TestBusyTTLCoversHandbackWindow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")
	now := time.Date(2026, 12, 30, 16, 40, 0, 0, time.UTC)

	srv := NewServer(ServerConfig{
		HC:         hc.New(&fakeRunner{}),
		StateDir:   stateDir,
		SocketPath: sockPath,
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			Now:           func() time.Time { return now },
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

	// One lease spans the whole observed handback window.
	resp, err := client.SetBusy(ctx, BusyRequest{Lineage: "lin-hb", TTL: "4h", Reason: "handback window"})
	if err != nil {
		t.Fatalf("busy lease must cover a 4h handback window (t106 cycle-2 §6/§8), got error: %v", err)
	}
	if !resp.OK || resp.BusyUntil == nil || !resp.BusyUntil.Equal(now.Add(4*time.Hour)) {
		t.Fatalf("SetBusy resp = %+v, want busy_until = now+4h", resp)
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
		var env struct {
			SchemaVersion int `json:"schema_version"`
			Budgets       []struct {
				Address     string `json:"address"`
				BackoffStep int    `json:"backoff_step"`
				LastError   string `json:"last_error"`
			} `json:"budgets"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal /budgets: %v body=%s", err, rec.Body.String())
		}
		if env.SchemaVersion != SchemaVersion {
			t.Fatalf("GET /budgets schema_version=%d, want %d", env.SchemaVersion, SchemaVersion)
		}
		rows := env.Budgets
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

// ---- ADR-0024: idle child close TODO gate and unified deferral ----

// removeTerm drops a terminal from the fake list, simulating a real close.
func (f *fakeRunner) removeTerm(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.terms[:0]
	for _, t := range f.terms {
		if t.Address != addr {
			out = append(out, t)
		}
	}
	f.terms = out
}

// setLabel mutates one label on a fake terminal (empty val deletes the key).
func (f *fakeRunner) setLabel(addr, key, val string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.terms {
		if f.terms[i].Address == addr {
			if val == "" {
				delete(f.terms[i].Labels, key)
				return
			}
			if f.terms[i].Labels == nil {
				f.terms[i].Labels = map[string]string{}
			}
			f.terms[i].Labels[key] = val
			return
		}
	}
}

// closeEnv drives the idle-close gate through CheckBudgets ticks with an
// injectable clock, close recorder, and worktree probe. CheckBudgets is called
// synchronously, so no mutexes are needed on the recorders.
type closeEnv struct {
	runner   *fakeRunner
	srv      *Server
	stateDir string
	now      time.Time
	closed   []string
	cycled   []string
}

func newIdleCloseEnv(t *testing.T, adjust func(*hc.Terminal), extra []hc.Terminal, dirty func(string) (bool, error)) *closeEnv {
	t.Helper()
	stateDir := t.TempDir()
	base := hc.Terminal{
		Address: "tLeaf",
		Name:    "fl2-coder-1",
		State:   "live",
		Cwd:     t.TempDir(),
		Status:  &hc.Status{State: "idle"},
		Labels: map[string]string{
			"fleet":         "1",
			"fleet.lineage": "lin-leaf",
			"fleet.gen":     "1",
			"fleet.lane":    "fleet-coder",
			"fleet.harness": "opencode",
		},
	}
	if adjust != nil {
		adjust(&base)
	}
	env := &closeEnv{
		runner: &fakeRunner{
			terms:    append([]hc.Terminal{base}, extra...),
			readByID: map[string]string{"tLeaf": "20.0K (2%)"},
		},
		stateDir: stateDir,
		now:      time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
	}
	// Clean, todo-free bridge note so gate (d) passes for the base candidate.
	if _, err := bridge.Write(stateDir, "lin-leaf", "", "", "final report sent; no open work\n"); err != nil {
		t.Fatalf("bridge.Write: %v", err)
	}
	if dirty == nil {
		dirty = func(string) (bool, error) { return false, nil }
	}
	env.srv = NewServer(ServerConfig{
		HC:         hc.New(env.runner),
		StateDir:   stateDir,
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		Options: ServerOptions{
			AutoRespawn:    true,
			RespawnTokens:  150000,
			IdleCloseGrace: 5 * time.Minute,
			Now:            func() time.Time { return env.now },
			StateDir:       stateDir,
			CycleFunc: func(_ context.Context, addr string) error {
				env.cycled = append(env.cycled, addr)
				return nil
			},
			CloseFunc: func(_ context.Context, addr string) error {
				env.closed = append(env.closed, addr)
				env.runner.removeTerm(addr)
				return nil
			},
			WorktreeDirty: dirty,
		},
	})
	return env
}

func (e *closeEnv) tick(d time.Duration) error {
	e.now = e.now.Add(d)
	return e.srv.CheckBudgets(context.Background())
}

func (e *closeEnv) advisories(t *testing.T) []mail.Message {
	t.Helper()
	msgs, err := mail.Inbox(e.stateDir, "lin-leaf", true)
	if err != nil {
		// An unreadable mailbox is exactly what gate (b) fails closed on.
		t.Logf("Inbox(lin-leaf) unreadable (gate (b) fails closed): %v", err)
		return nil
	}
	out := []mail.Message{}
	for _, m := range msgs {
		if isIdleCloseAdvisory(m) {
			out = append(out, m)
		}
	}
	return out
}

func (e *closeEnv) postReadyClose(t *testing.T, body string) int {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/respawn/ready-close", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.srv.Handler().ServeHTTP(w, req)
	return w.Code
}

func (e *closeEnv) postBusy(t *testing.T, body string) int {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/respawn/busy", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.srv.Handler().ServeHTTP(w, req)
	return w.Code
}

func (e *closeEnv) state(t *testing.T) RespawnState {
	t.Helper()
	e.srv.budgetMu.Lock()
	defer e.srv.budgetMu.Unlock()
	return e.srv.respawnStates["lin-leaf"]
}

func closeChildTerm(status string) hc.Terminal {
	return hc.Terminal{
		Address: "tKid",
		Name:    "fl3-coder-1",
		State:   "live",
		Parent:  "tLeaf",
		Status:  &hc.Status{State: status},
		Labels: map[string]string{
			"fleet":                "1",
			"fleet.lineage":        "lin-kid",
			"fleet.parent_lineage": "lin-leaf",
			"fleet.gen":            "2",
		},
	}
}

func TestIdleClose_AdvisoryThenOneShotClose(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)

	// Tick 1: idle tracking begins; nothing advisory or closed yet.
	if err := env.tick(0); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if adv := env.advisories(t); len(adv) != 0 {
		t.Fatalf("advisories before grace = %d, want 0", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed before grace = %v, want none", env.closed)
	}

	// Tick 2: grace elapsed -> exactly one advisory, no close yet.
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	adv := env.advisories(t)
	if len(adv) != 1 {
		t.Fatalf("advisories = %d, want 1", len(adv))
	}
	if !strings.Contains(adv[0].Body, "fleet busy") || !strings.Contains(adv[0].Body, "fleet ready-to-close") {
		t.Fatalf("advisory body lacks deferral instructions: %q", adv[0].Body)
	}
	if adv[0].From != "station" || adv[0].Kind != "system" {
		t.Fatalf("advisory from=%q kind=%q, want station/system", adv[0].From, adv[0].Kind)
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed during advisory tick = %v, want none", env.closed)
	}
	if st := env.state(t); st.CloseWarnedAt == nil {
		t.Fatal("close_warned_at not persisted after advisory")
	}

	// Tick 3: advisory dwell elapsed -> exactly one close, state reset.
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if !reflect.DeepEqual(env.closed, []string{"tLeaf"}) {
		t.Fatalf("closed = %v, want [tLeaf]", env.closed)
	}
	if st := env.state(t); st != (RespawnState{}) {
		t.Fatalf("state after close = %+v, want zero value", st)
	}

	// The closed peer is gone; nothing further fires.
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatalf("tick 4: %v", err)
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories after close = %d, want 1 (one-shot)", len(adv))
	}
	if len(env.closed) != 1 {
		t.Fatalf("closes after removal = %d, want 1", len(env.closed))
	}
}

func TestIdleClose_GateFailsClosed(t *testing.T) {
	t.Parallel()
	corruptMailbox := func(t *testing.T, env *closeEnv) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(env.stateDir, "mail"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(env.stateDir, "mail", "lin-leaf.jsonl"), []byte("not json\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name   string
		adjust func(*hc.Terminal)
		extra  []hc.Terminal
		dirty  func(string) (bool, error)
		post   func(t *testing.T, env *closeEnv)
	}{
		{"a-working", func(b *hc.Terminal) { b.Status = &hc.Status{State: "working"} }, nil, nil, nil},
		{"a-blocked", func(b *hc.Terminal) { b.Status = &hc.Status{State: "blocked"} }, nil, nil, nil},
		{"a-unknown", func(b *hc.Terminal) { b.Status = &hc.Status{State: "unknown"} }, nil, nil, nil},
		{"a-empty-status", func(b *hc.Terminal) { b.Status = nil }, nil, nil, nil},
		{"a-bare-label-ignored", func(b *hc.Terminal) { b.Status = nil; b.Labels["status"] = "idle" }, nil, nil, nil},
		{"a-grace-not-elapsed", nil, nil, nil, nil},
		{"b-mailbox-unacked", nil, nil, nil, func(t *testing.T, env *closeEnv) {
			if _, err := mail.Append(env.stateDir, "lin-leaf", mail.Message{From: "fl0", Body: "please verify the merge"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"b-mailbox-unreadable", nil, nil, nil, corruptMailbox},
		{"c-live-child", nil, []hc.Terminal{closeChildTerm("working")}, nil, nil},
		{"c-child-inspection-error", nil, []hc.Terminal{func() hc.Terminal {
			// No list-level parent info: classification requires hc get, which fails.
			kid := closeChildTerm("working")
			kid.Parent = ""
			delete(kid.Labels, "fleet.parent_lineage")
			return kid
		}()}, nil, func(t *testing.T, env *closeEnv) {
			env.runner.failGet = map[string]bool{"tKid": true}
		}},
		{"d-bridge-missing", nil, nil, nil, func(t *testing.T, env *closeEnv) {
			p, err := bridge.Path(env.stateDir, "lin-leaf")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}},
		{"d-bridge-unreadable", nil, nil, nil, func(t *testing.T, env *closeEnv) {
			p, err := bridge.Path(env.stateDir, "lin-leaf")
			if err != nil {
				t.Fatal(err)
			}
			// os.WriteFile does not re-permission an existing file; chmod it.
			if err := os.Chmod(p, 0o000); err != nil {
				t.Fatal(err)
			}
		}},
		{"d-bridge-open-todo", nil, nil, nil, func(t *testing.T, env *closeEnv) {
			if _, err := bridge.Write(env.stateDir, "lin-leaf", "", "", "- [ ] still open\n"); err != nil {
				t.Fatal(err)
			}
		}},
		{"d-worktree-dirty", nil, nil, func(string) (bool, error) { return true, nil }, nil},
		{"d-worktree-probe-error", nil, nil, func(string) (bool, error) { return false, errors.New("git exploded") }, nil},
		{"d-worktree-probe-nil", nil, nil, nil, func(t *testing.T, env *closeEnv) {
			env.srv.worktreeDirty = nil
		}},
		{"e-busy-lease", nil, nil, nil, func(t *testing.T, env *closeEnv) {
			if code := env.postBusy(t, `{"lineage":"lin-leaf","ttl":"30m","reason":"one more thing"}`); code != http.StatusOK {
				t.Fatalf("busy post status = %d, want 200", code)
			}
		}},
		{"f-gen-0", func(b *hc.Terminal) { b.Labels["fleet.gen"] = "0" }, nil, nil, nil},
		{"f-gen-missing", func(b *hc.Terminal) { delete(b.Labels, "fleet.gen") }, nil, nil, nil},
		{"f-gen-garbage", func(b *hc.Terminal) { b.Labels["fleet.gen"] = "one" }, nil, nil, nil},
		{"f-orchestrator", func(b *hc.Terminal) { b.Labels["fleet.lane"] = "fleet-orchestrator" }, nil, nil, nil},
		{"bound-lifecycle", func(b *hc.Terminal) { b.Labels["fleet.lifecycle"] = "bound" }, nil, nil, nil},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newIdleCloseEnv(t, tc.adjust, tc.extra, tc.dirty)
			if tc.post != nil {
				tc.post(t, env)
			}
			steps := []time.Duration{0, 5 * time.Minute, 5 * time.Minute}
			if tc.name == "a-grace-not-elapsed" {
				steps = []time.Duration{0, time.Minute, time.Minute}
			}
			for i, d := range steps {
				if err := env.tick(d); err != nil {
					t.Fatalf("tick %d: %v", i+1, err)
				}
			}
			if adv := env.advisories(t); len(adv) != 0 {
				t.Fatalf("advisories = %d, want 0 (gate must fail closed)", len(adv))
			}
			if len(env.closed) != 0 {
				t.Fatalf("closed = %v, want none (gate must fail closed)", env.closed)
			}
		})
	}
}

func TestIdleClose_ReadyToCloseBypassesGraceOnly(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)
	if code := env.postReadyClose(t, `{"lineage":"lin-leaf","address":"tLeaf","note":"done"}`); code != http.StatusOK {
		t.Fatalf("ready-close: %d %s", code, httptest.NewRecorder().Body.String())
	}

	// Tick at 0: grace NOT elapsed, but ready_to_close bypasses the wait.
	if err := env.tick(0); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories = %d, want 1 (ready_to_close must bypass the grace wait)", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed = %v, want none during advisory tick", env.closed)
	}

	// Close fires on the next evaluation even though only 1m elapsed (< grace).
	if err := env.tick(time.Minute); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.closed, []string{"tLeaf"}) {
		t.Fatalf("closed = %v, want [tLeaf]", env.closed)
	}

	// ready_to_close never overrides gate (b)-(f): an open TODO blocks.
	env2 := newIdleCloseEnv(t, nil, nil, nil)
	if _, err := bridge.Write(env2.stateDir, "lin-leaf", "", "", "- [ ] unrecorded work\n"); err != nil {
		t.Fatal(err)
	}
	if code := env2.postReadyClose(t, `{"lineage":"lin-leaf"}`); code != http.StatusOK {
		t.Fatalf("ready-close: %d", code)
	}
	for i, d := range []time.Duration{0, time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if err := env2.tick(d); err != nil {
			t.Fatalf("env2 tick %d: %v", i+1, err)
		}
	}
	if adv := env2.advisories(t); len(adv) != 0 {
		t.Fatalf("env2 advisories = %d, want 0 (ready_to_close must not override gate (d))", len(adv))
	}
	if len(env2.closed) != 0 {
		t.Fatalf("env2 closed = %v, want none", env2.closed)
	}
}

func TestIdleClose_BusyDefersRespawnAndClose(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)
	// Over budget: idle-close and auto-respawn both apply once the lease lifts.
	env.runner.readByID["tLeaf"] = "175.0K (17%)"
	if code := env.postBusy(t, `{"lineage":"lin-leaf","ttl":"30m","reason":"running migration"}`); code != http.StatusOK {
		t.Fatalf("busy post status = %d, want 200", code)
	}
	for i, d := range []time.Duration{0, 5 * time.Minute, 5 * time.Minute} {
		if err := env.tick(d); err != nil {
			t.Fatalf("tick %d: %v", i+1, err)
		}
	}
	if len(env.cycled) != 0 {
		t.Fatalf("cycled during busy lease = %v, want none", env.cycled)
	}
	if adv := env.advisories(t); len(adv) != 0 {
		t.Fatalf("advisories during busy lease = %d, want 0", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed during busy lease = %v, want none", env.closed)
	}

	// Lease expiry unblocks respawn. The ADR-0010 budget-warning mail is an
	// unacked pending item, so gate (b) still blocks the close advisory.
	if err := env.tick(20 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.cycled, []string{"tLeaf"}) {
		t.Fatalf("cycled after lease expiry = %v, want [tLeaf]", env.cycled)
	}
	if adv := env.advisories(t); len(adv) != 0 {
		t.Fatalf("advisories after lease expiry = %d, want 0 (unacked budget warning blocks gate (b))", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed after lease expiry = %v, want none", env.closed)
	}
	msgs, err := mail.Inbox(env.stateDir, "lin-leaf", true)
	if err != nil || len(msgs) != 1 || !strings.Contains(msgs[0].Body, "context budget exceeded") {
		t.Fatalf("budget warning mail = %+v err=%v, want one unacked warning", msgs, err)
	}
	if st := env.state(t); st.BusyUntil != nil {
		t.Fatalf("busy_until = %v, want cleared after expiry", st.BusyUntil)
	}

	// Once the pending item is acked, the close advisory fires (the respawn
	// loop separately keeps cycling the over-budget peer, which resets close
	// state each tick — the advisory→close flow itself is covered by
	// TestIdleClose_AdvisoryThenOneShotClose and
	// TestIdleClose_LeaseExpiryReArmsAdvisory).
	if err := mail.Ack(env.stateDir, "lin-leaf", msgs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories after ack = %d, want 1", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed = %v, want none during advisory tick", env.closed)
	}
}

func TestIdleClose_LeaseExpiryReArmsAdvisory(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)
	// Seed an active lease without going over budget, so no ADR-0010 warning
	// mail interferes with gate (b).
	until := env.now.Add(30 * time.Minute)
	env.srv.budgetMu.Lock()
	env.srv.respawnStates["lin-leaf"] = RespawnState{BusyUntil: &until, BusyReason: "long test"}
	env.srv.saveRespawnStatesLocked()
	env.srv.budgetMu.Unlock()

	if err := env.tick(0); err != nil {
		t.Fatal(err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 0 {
		t.Fatalf("advisories during active lease = %d, want 0", len(adv))
	}

	// Expiry while still idle re-arms the advisory immediately.
	if err := env.tick(25 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories after lease expiry = %d, want 1 (re-armed)", len(adv))
	}
	if st := env.state(t); st.BusyUntil != nil || st.CloseWarnedAt == nil {
		t.Fatalf("state after expiry = %+v, want lease cleared and close_warned_at set", st)
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed = %v, want none", env.closed)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.closed, []string{"tLeaf"}) {
		t.Fatalf("closed = %v, want [tLeaf]", env.closed)
	}
}

func TestIdleClose_AdvisoryReArmsOnWorking(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)
	if err := env.tick(0); err != nil {
		t.Fatal(err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories = %d, want 1", len(adv))
	}

	// Returning to working clears the advisory (re-arm), and idle tracking restarts.
	env.runner.setStatus("tLeaf", "working")
	if err := env.tick(time.Minute); err != nil {
		t.Fatal(err)
	}
	if st := env.state(t); st.CloseWarnedAt != nil {
		t.Fatalf("close_warned_at = %v, want cleared after working", st.CloseWarnedAt)
	}
	env.runner.setStatus("tLeaf", "idle")
	if err := env.tick(time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 2 {
		t.Fatalf("advisories after re-arm = %d, want 2", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed = %v, want none", env.closed)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.closed, []string{"tLeaf"}) {
		t.Fatalf("closed = %v, want [tLeaf]", env.closed)
	}
}

func TestIdleClose_AdvisoryReArmsOnGenRotation(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)
	if err := env.tick(0); err != nil {
		t.Fatal(err)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 1 {
		t.Fatalf("advisories = %d, want 1", len(adv))
	}

	// Generation rotation clears the advisory; a fresh one is sent.
	env.runner.setLabel("tLeaf", "fleet.gen", "2")
	if err := env.tick(time.Minute); err != nil {
		t.Fatal(err)
	}
	if adv := env.advisories(t); len(adv) != 2 {
		t.Fatalf("advisories after gen rotation = %d, want 2", len(adv))
	}
	if len(env.closed) != 0 {
		t.Fatalf("closed = %v, want none", env.closed)
	}
	if err := env.tick(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.closed, []string{"tLeaf"}) {
		t.Fatalf("closed = %v, want [tLeaf]", env.closed)
	}
}

func TestReadyCloseEndpoint_AndBusyClearsReady(t *testing.T) {
	t.Parallel()
	env := newIdleCloseEnv(t, nil, nil, nil)

	resp := env.postReadyClose(t, `{"lineage":"lin-leaf","address":"tLeaf","note":"final report sent"}`)
	if resp != http.StatusOK {
		t.Fatalf("ready-close status = %d, want 200", resp)
	}
	st := env.state(t)
	if !st.ReadyToClose {
		t.Fatalf("state after ready-close = %+v, want ready_to_close true", st)
	}

	// Missing/invalid identity is rejected with HTTP 400.
	if code := env.postReadyClose(t, `{}`); code != http.StatusBadRequest {
		t.Fatalf("ready-close missing identity status = %d, want 400", code)
	}
	if code := env.postReadyClose(t, `{"lineage":"   ","address":"  "}`); code != http.StatusBadRequest {
		t.Fatalf("ready-close blank identity status = %d, want 400", code)
	}

	// POST /respawn/busy clears ready_to_close and sets the lease.
	if code := env.postBusy(t, `{"lineage":"lin-leaf","ttl":"10m","reason":"one more thing"}`); code != http.StatusOK {
		t.Fatalf("busy status = %d, want 200", code)
	}
	st = env.state(t)
	if st.ReadyToClose {
		t.Fatal("busy must clear ready_to_close")
	}
	if st.BusyUntil == nil {
		t.Fatal("busy must set busy_until")
	}

	// The clear path also wipes a ready_to_close flag.
	if code := env.postReadyClose(t, `{"lineage":"lin-leaf"}`); code != http.StatusOK {
		t.Fatalf("ready-close status = %d, want 200", code)
	}
	if code := env.postBusy(t, `{"lineage":"lin-leaf","clear":true}`); code != http.StatusOK {
		t.Fatalf("busy clear status = %d, want 200", code)
	}
	st = env.state(t)
	if st.ReadyToClose || st.BusyUntil != nil {
		t.Fatalf("state after busy clear = %+v, want ready_to_close and busy_until cleared", st)
	}
}

func TestRespawnState_CloseFieldsRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv := NewServer(ServerConfig{StateDir: dir})
	ts := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	srv.budgetMu.Lock()
	srv.respawnStates["lin-x"] = RespawnState{
		CloseWarnedAt:     &ts,
		CloseBackoffUntil: &ts,
		CloseBackoffStep:  2,
		ReadyToClose:      true,
		BusyUntil:         &ts,
		ReadyFlag:         true,
	}
	srv.saveRespawnStatesLocked()
	srv.budgetMu.Unlock()

	raw, err := os.ReadFile(filepath.Join(dir, "respawn", "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var env struct {
		SchemaVersion int                       `json:"schema_version"`
		States        map[string]map[string]any `json:"states"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal state.json: %v", err)
	}
	if env.SchemaVersion != SchemaVersion {
		t.Fatalf("state.json schema_version=%d, want %d", env.SchemaVersion, SchemaVersion)
	}
	entry := env.States["lin-x"]
	if entry == nil {
		t.Fatalf("state.json missing lin-x entry: %s", raw)
	}
	if _, ok := entry["close_warned_at"]; !ok {
		t.Fatalf("state.json lacks close_warned_at: %s", raw)
	}
	if _, ok := entry["ready_to_close"]; !ok {
		t.Fatalf("state.json lacks ready_to_close: %s", raw)
	}
	if _, ok := entry["close_backoff_until"]; !ok {
		t.Fatalf("state.json lacks close_backoff_until: %s", raw)
	}
	if _, ok := entry["close_backoff_step"]; !ok {
		t.Fatalf("state.json lacks close_backoff_step: %s", raw)
	}
	// Zero-value fields stay omitted.
	srv.budgetMu.Lock()
	srv.respawnStates["lin-y"] = RespawnState{BackoffStep: 1}
	srv.saveRespawnStatesLocked()
	srv.budgetMu.Unlock()
	raw, err = os.ReadFile(filepath.Join(dir, "respawn", "state.json"))
	if err != nil {
		t.Fatalf("reread state.json: %v", err)
	}
	if strings.Contains(string(raw), "\"lin-y\": {\"backoff_step\": 1, \"close_warned_at\"") ||
		strings.Contains(string(raw), `"ready_to_close": false`) {
		t.Fatalf("zero-value close fields must be omitted: %s", raw)
	}
}

func TestCheckBudgets_IdleGrace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tIdleGrace",
				Name:    "fl2-worker-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-grace",
					"fleet.harness": "opencode",
				},
			},
		},
		readByID: map[string]string{
			"tIdleGrace": "180.0K (18%)",
		},
	}

	var mu sync.Mutex
	var cycled []string
	srv := NewServer(ServerConfig{
		HC:         hc.New(runner),
		StateDir:   dir,
		SocketPath: filepath.Join(dir, "station.sock"),
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			IdleGrace:     DefaultRespawnIdleGrace,
			StateDir:      dir,
			Now:           func() time.Time { return now },
			CycleFunc: func(_ context.Context, addr string) error {
				mu.Lock()
				cycled = append(cycled, addr)
				mu.Unlock()
				return nil
			},
		},
	})

	// T=0: peer enters explicit idle while over budget -> 0 cycles.
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets(T=0) error: %v", err)
	}
	mu.Lock()
	if len(cycled) != 0 {
		t.Fatalf("at T=0: cycled = %v, want 0 cycles during idle grace dwell", cycled)
	}
	mu.Unlock()

	// T=9s: still inside 10s dwell -> 0 cycles.
	now = now.Add(9 * time.Second)
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets(T=9s) error: %v", err)
	}
	mu.Lock()
	if len(cycled) != 0 {
		t.Fatalf("at T=9s: cycled = %v, want 0 cycles during idle grace dwell", cycled)
	}
	mu.Unlock()

	// T=10s: dwell elapsed -> 1 cycle.
	now = now.Add(1 * time.Second)
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets(T=10s) error: %v", err)
	}
	mu.Lock()
	got := append([]string(nil), cycled...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "tIdleGrace" {
		t.Fatalf("at T=10s: cycled = %v, want [tIdleGrace] (1 cycle)", got)
	}
}
