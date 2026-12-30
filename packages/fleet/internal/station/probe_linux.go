// Package station probe implementations: Linux/WSL2 /proc walk and a safe
// non-Linux fallback. WSL2 runs a Linux kernel and exposes /proc, so the
// linux build tag covers it.
package station

import (
	"os"
	"strconv"
	"strings"
)

// ProcWorkProbe detects non-trivial child tool subprocesses under a terminal
// PID by walking /proc. See ProbeProcAt for the classification rules.
type ProcWorkProbe struct {
	// Root overrides the /proc root (testability). Empty means "/proc".
	Root string
}

// NewProcWorkProbe returns the default platform probe: a /proc walker on
// Linux/WSL2. On other platforms the returned probe reports NoProcessView.
func NewProcWorkProbe() *ProcWorkProbe {
	return &ProcWorkProbe{}
}

// Probe classifies live subprocess activity under pid.
func (p *ProcWorkProbe) Probe(pid int) (WorkProbeResult, error) {
	root := p.Root
	if root == "" {
		root = "/proc"
	}
	return p.ProbeAt(root, pid)
}

// ProbeAt is Probe against an explicit /proc root.
//
// Classification (mechanical, fail-safe in the direction of reporting work):
//   - The terminal PID itself is never work.
//   - Direct children of the terminal PID are the resting harness (shell or
//     agent process) and are never work on their own.
//   - Shell processes anywhere in the subtree are never work.
//   - Zombies are not work.
//   - Any other living descendant counts as active tool work.
func (p *ProcWorkProbe) ProbeAt(root string, pid int) (WorkProbeResult, error) {
	procs, err := readProcStats(root)
	if err != nil {
		return NoProcessView, err
	}
	return classifyWork(procs, pid), nil
}

// procStat is one parsed /proc/<pid>/stat record.
type procStat struct {
	pid   int
	ppid  int
	state byte
	comm  string
}

// readProcStats parses every readable stat file under root. Individual
// unreadable or malformed entries (permissions, kernel threads, races) are
// skipped; a missing or unreadable root yields ErrNoProcessView.
func readProcStats(root string) (map[int]procStat, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, ErrNoProcessView
	}
	procs := make(map[int]procStat, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(fsPath(root, e.Name(), "stat"))
		if err != nil {
			continue
		}
		st, ok := parseProcStat(pid, string(data))
		if !ok {
			continue
		}
		procs[pid] = st
	}
	if len(procs) == 0 {
		return nil, ErrNoProcessView
	}
	return procs, nil
}

func fsPath(root, dir, name string) string {
	if root == "" {
		root = "/proc"
	}
	return root + string(os.PathSeparator) + dir + string(os.PathSeparator) + name
}

// parseProcStat handles comm fields containing spaces or parentheses:
// everything after the last ')' is "state ppid ...".
func parseProcStat(pid int, data string) (procStat, bool) {
	close := strings.LastIndex(data, ")")
	if close < 0 || close+2 > len(data) {
		return procStat{}, false
	}
	comm := strings.TrimSpace(data[strings.IndexByte(data, '(')+1 : close])
	rest := strings.Fields(data[close+2:])
	if len(rest) < 2 {
		return procStat{}, false
	}
	state := rest[0]
	if state == "" {
		return procStat{}, false
	}
	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return procStat{}, false
	}
	return procStat{pid: pid, ppid: ppid, state: state[0], comm: comm}, true
}

// trivialComms are resting processes that never constitute tool work on
// their own: shells and the zombie/idle sentinels.
var trivialComms = map[string]bool{
	"bash": true, "sh": true, "dash": true, "zsh": true, "fish": true,
	"ksh": true, "ash": true, "pwsh": true, "powershell": true, "login": true,
}

func classifyWork(procs map[int]procStat, pid int) WorkProbeResult {
	// Collect descendants via BFS over ppid links.
	descendants := map[int]bool{}
	frontier := []int{pid}
	for len(frontier) > 0 {
		cur := frontier[0]
		frontier = frontier[1:]
		for p, st := range procs {
			if st.ppid == cur && !descendants[p] && p != pid {
				descendants[p] = true
				frontier = append(frontier, p)
			}
		}
	}

	directChild := map[int]bool{}
	for p, st := range procs {
		if st.ppid == pid && p != pid {
			directChild[p] = true
		}
	}

	for p := range descendants {
		st := procs[p]
		if st.state == 'Z' || st.state == 'X' || st.state == 'x' {
			continue
		}
		if trivialComms[strings.ToLower(st.comm)] {
			continue
		}
		if directChild[p] {
			// Direct child of the terminal is the resting harness itself.
			continue
		}
		return WorkRunning
	}
	return NoWork
}
