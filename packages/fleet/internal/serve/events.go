package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DirtyMarker is the hub callback event watchers invoke to request a
// coalesced snapshot refresh.
type DirtyMarker interface {
	MarkDirty(reason string)
}

// HCEventsStarter starts one `hc events --json` stream and returns its stdout.
// Injectable so tests feed a deterministic pipe instead of spawning hc.
type HCEventsStarter func(ctx context.Context) (io.ReadCloser, error)

// DefaultHCEventsStarter resolves `hc` via lookPath and starts
// `hc events --json` bound to ctx: canceling ctx kills the subprocess. The
// returned closer reaps the child so no zombie processes accumulate.
func DefaultHCEventsStarter(lookPath func(string) (string, error)) HCEventsStarter {
	return func(ctx context.Context) (io.ReadCloser, error) {
		if lookPath == nil {
			lookPath = exec.LookPath
		}
		bin, err := lookPath("hc")
		if err != nil {
			return nil, fmt.Errorf("serve: resolve hc: %w", err)
		}
		cmd := exec.CommandContext(ctx, bin, "events", "--json")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, fmt.Errorf("serve: hc events pipe: %w", err)
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("serve: start hc events: %w", err)
		}
		wait := cmd.Wait
		return &reapingReader{rc: stdout, wait: wait}, nil
	}
}

// reapingReader reaps the hc subprocess when the stream is closed so a
// finished `hc events` never becomes a zombie.
type reapingReader struct {
	rc    io.ReadCloser
	wait  func() error
	close sync.Once
}

func (r *reapingReader) Read(p []byte) (int, error) { return r.rc.Read(p) }

func (r *reapingReader) Close() error {
	err := r.rc.Close()
	r.close.Do(func() { go func() { _ = r.wait() }() })
	return err
}

// HCEventsWatcher tails `hc events --json`, marking the hub dirty for every
// valid JSON event line. When the stream exits it restarts with capped
// exponential backoff (500ms -> 1s -> 2s -> 5s) and reports
// event_source.state = "degraded" while disconnected, restoring "ok" on
// reconnect (plus one dirty mark so clients get a fresh snapshot).
type HCEventsWatcher struct {
	Start    HCEventsStarter
	Mark     DirtyMarker
	SetState func(EventSourceView)
	Now      func() time.Time
}

const (
	hcEventsBackoffStart = 500 * time.Millisecond
	hcEventsBackoffMax   = 5 * time.Second
	// A stream that lived at least this long is considered healthy; backoff
	// resets so a flapping-but-mostly-up hc is not punished forever.
	hcEventsHealthyRuntime = time.Second
)

// Run blocks until ctx is canceled, restarting the hc events stream forever
// with capped backoff. Run it in its own goroutine.
func (w *HCEventsWatcher) Run(ctx context.Context) {
	backoff := hcEventsBackoffStart
	for {
		if ctx.Err() != nil {
			return
		}
		start := w.now()
		stream, err := w.Start(ctx)
		if err != nil {
			w.setState(EventSourceView{State: StateDegraded, Mode: "hc-events", Detail: err.Error()})
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		w.consume(ctx, stream)
		_ = stream.Close()
		if ctx.Err() != nil {
			return
		}
		if w.now().Sub(start) >= hcEventsHealthyRuntime {
			backoff = hcEventsBackoffStart
		}
		w.setState(EventSourceView{State: StateDegraded, Mode: "hc-events", Detail: "hc events stream exited; retrying"})
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

// consume marks dirty for every valid JSON line. It returns when the stream
// hits EOF or ctx is canceled (the stream owner — exec.CommandContext or the
// test harness — closes the pipe on cancellation, unblocking the scanner).
func (w *HCEventsWatcher) consume(ctx context.Context, stream io.Reader) {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !json.Valid([]byte(line)) {
			continue
		}
		w.Mark.MarkDirty("hc-event")
	}
}

func (w *HCEventsWatcher) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *HCEventsWatcher) setState(v EventSourceView) {
	if w.SetState != nil {
		w.SetState(v)
	}
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > hcEventsBackoffMax {
		return hcEventsBackoffMax
	}
	return d
}

// sleepCtx sleeps for d, returning false when ctx ended first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// fileFingerprint is the cheap os.Stat-only identity of a watched file.
type fileFingerprint struct {
	exists   bool
	size     int64
	mtimeNS  int64
	inode    uint64
	isDir    bool
	children uint64 // sum of child fingerprints for directory watches (mail/)
}

// FileStatWatcher polls os.Stat (never reads file contents, never spawns
// subprocesses) over its paths every Interval (default 1s) and marks the hub
// dirty only when a stat fingerprint actually changes. Directory paths are
// watched for their own metadata plus the mtimes of their *.jsonl entries, so
// an appender inside an existing mailbox still trips the watcher.
type FileStatWatcher struct {
	Paths    []string
	Mark     DirtyMarker
	Interval time.Duration
}

// DefaultWatchPaths returns the zero-mutation watch set for a state dir:
// board.json, storm.json, respawn/stops.json, respawn/state.json, and the
// mail/ directory (its *.jsonl mtimes are folded in by FileStatWatcher).
func DefaultWatchPaths(stateDir string) []string {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	return []string{
		filepath.Join(stateDir, "board.json"),
		filepath.Join(stateDir, "storm.json"),
		filepath.Join(stateDir, "respawn", "stops.json"),
		filepath.Join(stateDir, "respawn", "state.json"),
		filepath.Join(stateDir, "mail"),
	}
}

// Run blocks until ctx is canceled. Call it in its own goroutine.
func (w *FileStatWatcher) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = time.Second
	}
	last := map[string]fileFingerprint{}
	first := true
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if w.scan(first, last) && !first {
			w.Mark.MarkDirty("state-file")
		}
		first = false
	}
}

// scan refreshes fingerprints, returning true when any changed. The first
// scan only establishes the baseline so startup never fabricates a dirty
// event for pre-existing files.
func (w *FileStatWatcher) scan(first bool, last map[string]fileFingerprint) bool {
	changed := false
	seen := map[string]bool{}
	for _, path := range w.Paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		fp := statFingerprint(path)
		if fp.isDir {
			if entries, err := os.ReadDir(path); err == nil {
				for _, ent := range entries {
					if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
						continue
					}
					key := path + "/" + ent.Name()
					seen[key] = true
					childFP := statFingerprint(filepath.Join(path, ent.Name()))
					if old, ok := last[key]; ok && childFP != old {
						changed = true
					}
					last[key] = childFP
				}
			}
		}
		seen[path] = true
		if old, ok := last[path]; ok && fp != old {
			changed = true
		}
		last[path] = fp
	}
	for key := range last {
		if !seen[key] {
			// A watched file or child vanished: that is a change too.
			if !first {
				changed = true
			}
			delete(last, key)
		}
	}
	return changed
}

func statFingerprint(path string) fileFingerprint {
	info, err := os.Stat(path)
	if err != nil {
		return fileFingerprint{}
	}
	fp := fileFingerprint{
		exists:  true,
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
		isDir:   info.IsDir(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		fp.inode = st.Ino
	}
	return fp
}
