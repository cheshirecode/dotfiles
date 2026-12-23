// Package brief loads and formats structured task briefs.
package brief

import (
	"fmt"
	"os"
	"strings"
)

// Brief represents a task brief read from a file.
type Brief struct {
	Path     string
	Raw      string
	Sections map[string]string
}

// Load reads path, validates it is non-empty, and extracts recognized headings
// (Goal, Done when, Report to, Limits) while retaining the full raw text.
func Load(path string) (Brief, error) {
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
