//go:build linux

package station

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// makeProcStat writes a synthetic /proc/<pid>/stat record.
func makeProcStat(t *testing.T, root string, pid, ppid int, state, comm string) {
	t.Helper()
	pdir := filepath.Join(root, itoa(pid))
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatalf("mkdir proc dir: %v", err)
	}
	content := itoa(pid) + " (" + comm + ") " + state + " " + itoa(ppid) + " 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n"
	if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte(content), 0o644); err != nil {
		t.Fatalf("write stat: %v", err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func TestProbeAt_SyntheticProcRoot(t *testing.T) {
	t.Parallel()
	terminal := 4242

	tests := []struct {
		name  string
		build func(t *testing.T, root string)
		want  WorkProbeResult
	}{
		{
			name: "tool grandchild is work_running",
			build: func(t *testing.T, root string) {
				makeProcStat(t, root, terminal, 1, "S", "bash")
				makeProcStat(t, root, 5000, terminal, "S", "node")
				makeProcStat(t, root, 5001, 5000, "S", "go")
			},
			want: WorkRunning,
		},
		{
			name: "only shells is no_work",
			build: func(t *testing.T, root string) {
				makeProcStat(t, root, terminal, 1, "S", "bash")
				makeProcStat(t, root, 5000, terminal, "S", "zsh")
				makeProcStat(t, root, 5001, 5000, "S", "bash")
			},
			want: NoWork,
		},
		{
			name: "zombie tool is no_work",
			build: func(t *testing.T, root string) {
				makeProcStat(t, root, terminal, 1, "S", "bash")
				makeProcStat(t, root, 5000, terminal, "S", "node")
				makeProcStat(t, root, 5001, 5000, "Z", "cargo")
			},
			want: NoWork,
		},
		{
			name: "comm with spaces parses",
			build: func(t *testing.T, root string) {
				makeProcStat(t, root, terminal, 1, "S", "bash")
				makeProcStat(t, root, 5000, terminal, "S", "node")
				makeProcStat(t, root, 5001, 5000, "S", "tmux: server")
			},
			want: WorkRunning,
		},
		{
			name: "deep descendant chain is work_running",
			build: func(t *testing.T, root string) {
				makeProcStat(t, root, terminal, 1, "S", "sh")
				makeProcStat(t, root, 5000, terminal, "S", "node")
				makeProcStat(t, root, 5001, 5000, "S", "bash")
				makeProcStat(t, root, 5002, 5001, "S", "python3")
			},
			want: WorkRunning,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.build(t, root)
			p := NewProcWorkProbe()
			got, err := p.ProbeAt(root, terminal)
			if err != nil {
				t.Fatalf("ProbeAt() error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ProbeAt() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProbeAt_MissingRootIsNoProcessView(t *testing.T) {
	t.Parallel()
	p := NewProcWorkProbe()
	got, err := p.ProbeAt(filepath.Join(t.TempDir(), "no-such-proc"), 4242)
	if got != NoProcessView {
		t.Fatalf("result = %q, want no_process_view", got)
	}
	if !errors.Is(err, ErrNoProcessView) {
		t.Fatalf("err = %v, want ErrNoProcessView", err)
	}
}

func TestProbe_RespectsCustomRoot(t *testing.T) {
	t.Parallel()
	terminal := 4242

	t.Run("work_running in custom Root", func(t *testing.T) {
		root := t.TempDir()
		makeProcStat(t, root, terminal, 1, "S", "bash")
		makeProcStat(t, root, 5000, terminal, "S", "node")
		makeProcStat(t, root, 5001, 5000, "S", "go")
		p := &ProcWorkProbe{Root: root}
		got, err := p.Probe(terminal)
		if err != nil {
			t.Fatalf("Probe() error: %v", err)
		}
		if got != WorkRunning {
			t.Fatalf("Probe() = %q, want %q", got, WorkRunning)
		}
	})

	t.Run("missing custom Root returns ErrNoProcessView", func(t *testing.T) {
		p := &ProcWorkProbe{Root: filepath.Join(t.TempDir(), "no-such-proc")}
		got, err := p.Probe(terminal)
		if got != NoProcessView {
			t.Fatalf("Probe() = %q, want %q", got, NoProcessView)
		}
		if !errors.Is(err, ErrNoProcessView) {
			t.Fatalf("Probe() err = %v, want ErrNoProcessView", err)
		}
	})
}

func TestProbe_RealChildProcess(t *testing.T) {
	t.Parallel()
	p := NewProcWorkProbe()

	// Resting control: no descendants of the test binary yet.
	if got, err := p.Probe(os.Getpid()); err != nil {
		t.Fatalf("Probe() error: %v", err)
	} else if got == WorkRunning {
		t.Fatalf("resting test process reported work_running")
	}

	// A shell whose child is a tool (sleep): the shell is a direct child of
	// the test binary (harness position) and sleep is a grandchild -> work.
	cmd := exec.Command("sh", "-c", "sleep 30 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sh: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	deadline := time.Now().Add(3 * time.Second)
	var last WorkProbeResult
	var lastErr error
	for time.Now().Before(deadline) {
		last, lastErr = p.Probe(os.Getpid())
		if lastErr == nil && last == WorkRunning {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("Probe() error: %v", lastErr)
	}
	t.Fatalf("Probe() = %q, want work_running with an active tool grandchild", last)
}
