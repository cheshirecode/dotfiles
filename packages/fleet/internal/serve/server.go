package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/station"
)

// Server is the read-only `fleet serve` HTTP dashboard (ADR-0020 Phase 1).
type Server struct {
	opts       ServerOptions
	collector  *SnapshotCollector
	hub        *SnapshotHub
	token      string
	boundHost  string
	boundPort  int
	listener   net.Listener
	startedAt  time.Time
	sseClients atomic.Int64
}

// ServerOptions configures NewServer. Addr must be a loopback IP literal with
// an explicit port (0 for ephemeral). Nil hooks fall back to production
// defaults; tests inject fakes.
type ServerOptions struct {
	Addr          string
	StateDir      string
	SocketPath    string
	BuildID       string
	QuotaInterval time.Duration
	Getenv        func(string) string
	LookPath      func(string) (string, error)
	QuotaRunner   quota.Runner
	HC            TerminalLister
	Station       StationSource
	// StartupWriter receives the one-time authenticated startup URL (D4).
	// StartupJSON switches that line to a machine-readable JSON object.
	StartupWriter io.Writer
	StartupJSON   bool
	// MaxSSEClients overrides DefaultMaxSSEClients (0 keeps the default).
	MaxSSEClients int
	// HCEventsStarter overrides the `hc events --json` stream source (tests).
	HCEventsStarter HCEventsStarter
	// DisableWatchers skips background event sources (focused tests).
	DisableWatchers bool
}

// NewServer validates and binds opts.Addr, generating the session token.
// Binding here means collision and non-loopback failures surface before
// Serve starts background work, and Handler knows the real port for :0.
func NewServer(opts ServerOptions) (*Server, error) {
	host, port, err := ValidateLoopbackAddr(opts.Addr)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("serve: listen %s: %w", net.JoinHostPort(host, strconv.Itoa(port)), err)
	}
	token, err := GenerateToken()
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	collector := NewSnapshotCollector(CollectorOptions{
		StateDir:     opts.StateDir,
		SocketPath:   opts.SocketPath,
		BuildID:      opts.BuildID,
		SessionToken: token,
		Station:      opts.Station,
		HC:           opts.HC,
		Getenv:       opts.Getenv,
		QuotaRunner:  opts.QuotaRunner,
	})
	hub := NewSnapshotHub(collector.Collect)
	if opts.MaxSSEClients > 0 {
		hub.SetMaxClients(opts.MaxSSEClients)
	}
	return &Server{
		opts:      opts,
		collector: collector,
		hub:       hub,
		token:     token,
		boundHost: host,
		boundPort: listener.Addr().(*net.TCPAddr).Port,
		listener:  listener,
	}, nil
}

// Token exposes the generated session token (tests / --json-startup).
func (s *Server) Token() string { return s.token }

// Port returns the actually bound port (resolved when addr used :0).
func (s *Server) Port() int { return s.boundPort }

// Hub exposes the snapshot hub (tests).
func (s *Server) Hub() *SnapshotHub { return s.hub }

// Collector exposes the snapshot collector (tests).
func (s *Server) Collector() *SnapshotCollector { return s.collector }

// Handler builds the full middleware chain: security headers → Host check
// (before auth, DNS-rebinding defense) → input bounds → read-only method
// gate → token auth → routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/assets/", s.handleAssets)
	mux.HandleFunc("/api/snapshot", s.handleSnapshot)
	mux.HandleFunc("/api/events", s.handleEvents)
	mux.HandleFunc("/api/health", s.handleHealth)
	// Phase 2 deferrals (Council D2): deliberate 404s, never a stub 200.
	mux.HandleFunc("/api/settings", notFoundPhase2)
	mux.HandleFunc("/waits", notFoundPhase2)

	var h http.Handler = mux
	h = AuthMiddleware(s.token, s.boundPort, h)
	h = ReadOnlyMethodMiddleware(h)
	h = BoundsMiddleware(h)
	h = HostCheckMiddleware(s.boundHost, s.boundPort, h)
	h = SecurityHeadersMiddleware(h)
	return h
}

func notFoundPhase2(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

func marshalSnapshot(snap *DashboardSnapshot) string {
	data, err := json.Marshal(snap)
	if err != nil {
		return "{}"
	}
	return string(data)
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("fresh") {
		// Bounded coalesced refresh for explicit ?fresh=1 requests only.
		s.hub.RefreshIfStale(r.Context(), 500*time.Millisecond)
	}
	snap := s.hub.LastSnapshot()
	if snap == nil {
		var err error
		snap, err = s.collector.Collect(r.Context())
		if err != nil {
			http.Error(w, "snapshot unavailable: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, marshalSnapshot(snap))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	status := HealthStatus{
		SchemaVersion:    SchemaVersion,
		OK:               true,
		BuildID:          s.opts.BuildID,
		Port:             s.boundPort,
		Clients:          s.hub.ClientCount(),
		EventSourceState: s.collector.EventSourceState(),
	}
	if snap := s.hub.LastSnapshot(); snap != nil {
		status.LastSnapshotSeq = snap.Seq
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(status)
}

// handleEvents streams SSE snapshots: the current snapshot immediately, then
// one frame per content change, with `: keepalive` comments every 25s and a
// 5s write deadline per frame so dead TCP peers never leak goroutines.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("t") {
		// Never accept the bootstrap query parameter on the stream route.
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Subscribe before any header write so the client cap can still 503.
	ch, unsub, err := s.hub.Subscribe()
	if err != nil {
		http.Error(w, "too many event-stream clients", http.StatusServiceUnavailable)
		return
	}
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Connection", "keep-alive")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	writeFrame := func(payload string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(w, payload); err != nil {
			return false
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return true
	}

	// Immediate current snapshot so a fresh client is never blank.
	if snap := s.hub.LastSnapshot(); snap != nil {
		if !writeFrame(renderSSEFrame(snap).render()) {
			return
		}
	}

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if !writeFrame(": keepalive\n\n") {
				return
			}
		case frame := <-ch:
			if !writeFrame(frame.render()) {
				return
			}
		}
	}
}

// render formats the frame per the SSE wire grammar.
func (f sseFrame) render() string {
	out := ""
	if f.ID != "" {
		out += "id: " + f.ID + "\n"
	}
	if f.Event != "" {
		out += "event: " + f.Event + "\n"
	}
	out += "data: " + f.Data + "\n\n"
	return out
}

// Serve runs the background sources, prints the one-time startup URL, and
// blocks serving HTTP until ctx is canceled. It always closes the listener.
func (s *Server) Serve(ctx context.Context) error {
	defer func() { _ = s.listener.Close() }()

	// Initial station-first quota probe (D3) before the seed snapshot so the
	// first data clients see already carries real quota state.
	s.collector.PollQuota(ctx)

	// Seed one snapshot so /api/snapshot and SSE clients have immediate data.
	if snap, err := s.collector.Collect(ctx); err == nil {
		s.hub.Seed(snap)
	}

	if !s.opts.DisableWatchers {
		interval := s.opts.QuotaInterval
		if interval <= 0 {
			interval = station.DefaultQuotaInterval
		}
		go s.runQuotaPoller(ctx, interval)
		go s.runEventSources(ctx)
	}
	go s.hub.Run(ctx)

	s.printStartup()
	assertEmbeddedAssetsExist()

	httpSrv := &http.Server{
		Handler:           s.Handler(),
		MaxHeaderBytes:    MaxHeaderBytes,
		ReadHeaderTimeout: 5 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(s.listener) }()

	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
		return nil
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (s *Server) printStartup() {
	w := s.opts.StartupWriter
	if w == nil {
		return
	}
	url := FormatStartupURL(displayHost(s.boundHost), s.boundPort, s.token)
	if s.opts.StartupJSON {
		payload := struct {
			SchemaVersion int    `json:"schema_version"`
			URL           string `json:"url"`
			Port          int    `json:"port"`
		}{SchemaVersion: SchemaVersion, URL: url, Port: s.boundPort}
		data, err := json.Marshal(payload)
		if err == nil {
			_, _ = fmt.Fprintf(w, "%s\n", data)
			return
		}
	}
	_, _ = fmt.Fprintf(w, "fleet serve: %s\n", url)
}

func displayHost(host string) string {
	if host == "::1" {
		return "[::1]"
	}
	return host
}

func (s *Server) runQuotaPoller(ctx context.Context, interval time.Duration) {
	if s.collector.PollQuota(ctx) {
		s.hub.MarkDirty("quota")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.collector.PollQuota(ctx) {
				s.hub.MarkDirty("quota")
			}
		}
	}
}

func (s *Server) runEventSources(ctx context.Context) {
	s.collector.SetEventSource(EventSourceView{State: StateOK, Mode: "hc-events"})
	mark := dirtyFunc(s.hub.MarkDirty)

	watcher := &HCEventsWatcher{
		Start: s.opts.HCEventsStarter,
		Mark:  mark,
		SetState: func(v EventSourceView) {
			s.collector.SetEventSource(v)
			s.hub.MarkDirty("event-source")
		},
	}
	if watcher.Start == nil {
		watcher.Start = DefaultHCEventsStarter(s.opts.LookPath)
	}
	files := &FileStatWatcher{
		Paths: DefaultWatchPaths(s.opts.StateDir),
		Mark:  mark,
	}
	go watcher.Run(ctx)
	files.Run(ctx)
}

// dirtyFunc adapts MarkDirty to the DirtyMarker interface for watchers.
func dirtyFunc(mark func(string)) DirtyMarker { return markFunc(mark) }

type markFunc func(string)

func (f markFunc) MarkDirty(reason string) { f(reason) }

// IsAddrInUse reports whether err came from binding an occupied port.
func IsAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}
