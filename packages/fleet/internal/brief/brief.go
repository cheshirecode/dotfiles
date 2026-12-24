// Package brief loads and formats structured task briefs.
package brief

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// MaxBriefBytes is the maximum allowed size for a task brief file.
const MaxBriefBytes = 64 * 1024

// ErrBadBrief indicates a brief file failed validation (e.g., exceeds MaxBriefBytes).
var ErrBadBrief = errors.New("bad_brief")

// Brief represents a task brief read from a file.
type Brief struct {
	Path     string
	Raw      string
	Sections map[string]string
}

// Load reads path, validates it is non-empty, and extracts recognized headings
// (Goal, Done when, Report to, Limits) while retaining the full raw text.
func Load(path string) (Brief, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Brief{}, fmt.Errorf("read brief %s: %w", path, err)
	}
	if info.Size() > MaxBriefBytes {
		return Brief{}, fmt.Errorf("%w: brief %s exceeds %d bytes (%d)", ErrBadBrief, path, MaxBriefBytes, info.Size())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Brief{}, fmt.Errorf("read brief %s: %w", path, err)
	}
	raw := strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
	if raw == "" {
		return Brief{}, fmt.Errorf("brief %s is empty", path)
	}
	return Brief{
		Path:     path,
		Raw:      raw,
		Sections: parseSections(raw),
	}, nil
}

// FromWorklogJSON hydrates a structured Brief from a worklog-context/v1 JSON
// payload without writing outside caller-owned state.
func FromWorklogJSON(data []byte) (Brief, error) {
	var doc struct {
		Slug        string   `json:"slug"`
		Summary     string   `json:"summary"`
		NextAction  string   `json:"next_action"`
		OpenItems   []string `json:"open_items"`
		Constraints []string `json:"constraints"`
		Limits      []string `json:"limits"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return Brief{}, fmt.Errorf("parse worklog context json: %w", err)
	}

	var goalParts []string
	if s := strings.TrimSpace(doc.Slug); s != "" {
		goalParts = append(goalParts, "Task: "+s)
	}
	if s := strings.TrimSpace(doc.Summary); s != "" {
		goalParts = append(goalParts, s)
	}
	if s := strings.TrimSpace(doc.NextAction); s != "" {
		goalParts = append(goalParts, "Next action: "+s)
	}
	if len(goalParts) == 0 && len(doc.OpenItems) == 0 {
		return Brief{}, fmt.Errorf("worklog context json has no goal, summary, next_action, or open_items")
	}

	var b strings.Builder
	b.WriteString("## Goal\n")
	if len(goalParts) > 0 {
		b.WriteString(strings.Join(goalParts, "\n"))
		b.WriteByte('\n')
	} else {
		b.WriteString("Complete the open items listed below.\n")
	}

	b.WriteString("\n## Done when\n")
	if len(doc.OpenItems) > 0 {
		for _, item := range doc.OpenItems {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			b.WriteString("- ")
			b.WriteString(item)
			b.WriteByte('\n')
		}
	} else if s := strings.TrimSpace(doc.NextAction); s != "" {
		b.WriteString("- ")
		b.WriteString(s)
		b.WriteByte('\n')
	} else {
		b.WriteString("- Reported complete with verification evidence.\n")
	}

	b.WriteString("\n## Report to\n")
	b.WriteString("Parent session via `fleet report \"<result or blocker>\"`.\n")

	limitItems := make([]string, 0, len(doc.Constraints)+len(doc.Limits))
	for _, l := range append(doc.Constraints, doc.Limits...) {
		if trimmed := strings.TrimSpace(l); trimmed != "" {
			limitItems = append(limitItems, trimmed)
		}
	}
	b.WriteString("\n## Limits\n")
	if len(limitItems) > 0 {
		for _, l := range limitItems {
			b.WriteString("- ")
			b.WriteString(l)
			b.WriteByte('\n')
		}
	} else {
		b.WriteString("- Never commit or push; leave changes in the assigned directory/worktree.\n")
	}

	raw := strings.TrimSpace(b.String())
	return Brief{
		Raw:      raw,
		Sections: parseSections(raw),
	}, nil
}

// Format renders the brief text followed by any supplemental task text.
func (b Brief) Format(extraTask string) string {
	extra := strings.TrimSpace(extraTask)
	if extra == "" {
		return b.Raw
	}
	return b.Raw + "\n\n" + extra
}

func parseSections(raw string) map[string]string {
	sections := map[string]string{}
	known := map[string]string{
		"goal":      "Goal",
		"done when": "Done when",
		"report to": "Report to",
		"limits":    "Limits",
	}

	var current string
	var buf strings.Builder
	flush := func() {
		if current == "" {
			return
		}
		sections[current] = strings.TrimSpace(buf.String())
		buf.Reset()
	}

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if canonical, ok := known[strings.ToLower(heading)]; ok {
				flush()
				current = canonical
				continue
			}
		}
		if current != "" {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	flush()
	return sections
}
