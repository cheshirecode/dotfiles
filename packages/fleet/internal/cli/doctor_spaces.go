package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const pinnedSpacesScriptRel = "bin/herdr-pinned-spaces.sh"

// pinnedSpacesScript locates bin/herdr-pinned-spaces.sh using the same search
// order as handbackPreflightScript: explicit override, PATH, ~/bin, exe dir
// ancestors, and cwd ancestors.
func pinnedSpacesScript(deps Deps) (string, bool) {
	if override := strings.TrimSpace(deps.Getenv("HERDR_PINNED_SPACES_SCRIPT")); override != "" {
		return override, true
	}
	if deps.LookPath != nil {
		if p, err := deps.LookPath("herdr-pinned-spaces.sh"); err == nil && p != "" {
			return p, true
		}
	}
	if home := strings.TrimSpace(deps.Getenv("HOME")); home != "" {
		p := filepath.Join(home, pinnedSpacesScriptRel)
		if isRegularFile(p) {
			return p, true
		}
	}
	var roots []string
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		roots = append(roots, filepath.Dir(exe))
	}
	if deps.Getwd != nil {
		if cwd, err := deps.Getwd(); err == nil && strings.TrimSpace(cwd) != "" {
			roots = append(roots, cwd)
		}
	}
	for _, root := range roots {
		dir := filepath.Clean(root)
		for {
			p := filepath.Join(dir, pinnedSpacesScriptRel)
			if isRegularFile(p) {
				return p, true
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", false
}

func isRegularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// doctorPinnedSpaces runs bin/herdr-pinned-spaces.sh (when present) and
// reports a four-state doctor verdict: ok, broken, absent, or unknown.
func doctorPinnedSpaces(ctx context.Context, deps Deps, out io.Writer) (string, bool) {
	script, found := pinnedSpacesScript(deps)
	if !found {
		return "; spaces: absent", false
	}
	cmd := exec.CommandContext(ctx, "bash", script)
	if docsJSON := strings.TrimSpace(deps.Getenv("HERDR_DOCS_JSON")); docsJSON != "" {
		cmd.Env = append(os.Environ(), "HERDR_DOCS_JSON="+docsJSON)
	}
	raw, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(raw))
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			if strings.Contains(text, "missing:") || strings.Contains(text, "invalid:") {
				for _, line := range strings.Split(text, "\n") {
					if strings.HasPrefix(line, "missing:") || strings.HasPrefix(line, "invalid:") || strings.HasPrefix(line, "unreadable:") {
						_, _ = fmt.Fprintf(out, "spaces: %s\n", line)
					}
				}
				return "; spaces: broken", true
			}
		}
		_, _ = fmt.Fprintf(out, "spaces: unknown (%v: %s)\n", err, text)
		return "; spaces: unknown", true
	}
	if strings.Contains(text, "absent:") && !strings.Contains(text, "ok:") {
		return "; spaces: absent", false
	}
	if strings.Contains(text, "ok:") {
		return "; spaces: ok", false
	}
	_, _ = fmt.Fprintf(out, "spaces: unknown (unexpected output: %s)\n", text)
	return "; spaces: unknown", true
}

// pinnedLineagesFromScript returns ongoing coordinator lineage names spared
// from false 30d stale_candidate warnings in sweep. It always includes
// orchestrator, personal-tasks, worklog, and worklog-orchestrator, and merges
// any pinned names declared in bin/herdr-pinned-spaces.sh when present.
func pinnedLineagesFromScript(deps Deps) map[string]bool {
	out := map[string]bool{
		"orchestrator":         true,
		"personal-tasks":       true,
		"worklog":              true,
		"worklog-orchestrator": true,
	}
	script, found := pinnedSpacesScript(deps)
	if !found {
		return out
	}
	f, err := os.Open(script)
	if err != nil {
		return out
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "printf '") || !strings.Contains(line, `\x1f`) {
			continue
		}
		inner := strings.TrimPrefix(line, "printf '")
		if idx := strings.Index(inner, `\n'`); idx >= 0 {
			inner = inner[:idx]
		}
		parts := strings.Split(inner, `\x1f`)
		if len(parts) >= 3 {
			if name := strings.TrimSpace(parts[2]); name != "" {
				out[name] = true
			}
			if parts[0] == "name" {
				if name := strings.TrimSpace(parts[1]); name != "" {
					out[name] = true
				}
			}
		}
	}
	return out
}
