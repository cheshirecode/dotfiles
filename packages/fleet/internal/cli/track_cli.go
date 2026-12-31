package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cheshirecode/fleet/internal/config"
)

const (
	defaultTrackLimit = 20
	maxTrackScanBytes = 1 << 20
)

const usageTrack = `usage: fleet track [--lineage ID] [--event TYPE] [--limit N] [--json]

Query the read-only ADR-0019 §3 lifecycle log (track.jsonl under stateDir).
Events are returned newest first, limited to 20 by default (--limit 0 shows all).
Absent or empty logs exit 0 cleanly.`

type trackQueryOutput struct {
	Events    []trackRecord `json:"events"`
	Total     int           `json:"total"`
	Truncated int           `json:"truncated,omitempty"`
	Path      string        `json:"path"`
	Absent    bool          `json:"absent,omitempty"`
}

func cmdTrack(args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageTrack)
	}
	lineageFilter := ""
	eventFilter := ""
	limit := defaultTrackLimit
	jsonOut := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: %v\n", err)
				return 2
			}
			lineageFilter, i = strings.TrimSpace(v), next
		case strings.HasPrefix(arg, "--lineage="):
			lineageFilter = strings.TrimSpace(strings.TrimPrefix(arg, "--lineage="))
		case arg == "--event":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: %v\n", err)
				return 2
			}
			eventFilter, i = strings.TrimSpace(v), next
		case strings.HasPrefix(arg, "--event="):
			eventFilter = strings.TrimSpace(strings.TrimPrefix(arg, "--event="))
		case arg == "--limit":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: %v\n", err)
				return 2
			}
			n, err := parseTrackLimit(v)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: %v\n", err)
				return 2
			}
			limit, i = n, next
		case strings.HasPrefix(arg, "--limit="):
			n, err := parseTrackLimit(strings.TrimPrefix(arg, "--limit="))
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: %v\n", err)
				return 2
			}
			limit = n
		case arg == "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: unknown option %s\n", arg)
			return 2
		}
	}

	stateDir := config.StateDir(deps.Getenv)
	trackPath := filepath.Join(stateDir, "track.jsonl")
	matched, absent, skipped, err := loadTrackEvents(trackPath, lineageFilter, eventFilter)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: %v\n", err)
		return 1
	}
	if skipped > 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: track: warning: skipped %d malformed line(s)\n", skipped)
	}

	// File is append-only (oldest first); reverse so newest events come first.
	slices.Reverse(matched)
	total := len(matched)
	truncated := 0
	if limit > 0 && len(matched) > limit {
		truncated = len(matched) - limit
		matched = matched[:limit]
	}

	out := trackQueryOutput{
		Events:    matched,
		Total:     total,
		Truncated: truncated,
		Path:      trackPath,
		Absent:    absent,
	}
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	if absent {
		_, _ = fmt.Fprintf(deps.Stdout, "no lifecycle events (absent: %s)\n", trackPath)
		return 0
	}
	if len(out.Events) == 0 {
		_, _ = fmt.Fprintln(deps.Stdout, "no lifecycle events")
		return 0
	}
	for _, rec := range out.Events {
		_, _ = fmt.Fprintln(deps.Stdout, formatTrackRecord(rec))
	}
	if truncated > 0 {
		_, _ = fmt.Fprintf(deps.Stdout, "(showing %d of %d newest-first; pass --limit 0 for all)\n", len(out.Events), total)
	}
	return 0
}

func parseTrackLimit(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid --limit %q (expected non-negative integer)", v)
	}
	return n, nil
}

func loadTrackEvents(path, lineageFilter, eventFilter string) (events []trackRecord, absent bool, skipped int, err error) {
	events = []trackRecord{}
	f, openErr := os.Open(path)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			return events, true, 0, nil
		}
		return nil, false, 0, openErr
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxTrackScanBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec trackRecord
		if unmarshalErr := json.Unmarshal([]byte(line), &rec); unmarshalErr != nil {
			skipped++
			continue
		}
		if lineageFilter != "" && rec.Lineage != lineageFilter {
			continue
		}
		if eventFilter != "" && rec.Event != eventFilter {
			continue
		}
		events = append(events, rec)
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return nil, false, skipped, scanErr
	}
	return events, false, skipped, nil
}

func formatTrackRecord(rec trackRecord) string {
	parts := []string{rec.TS, rec.Event}
	if rec.Lineage != "" {
		parts = append(parts, rec.Lineage)
	}
	switch {
	case rec.Target != "" && rec.Addr != "":
		parts = append(parts, fmt.Sprintf("%s(%s)", rec.Target, rec.Addr))
	case rec.Target != "":
		parts = append(parts, rec.Target)
	case rec.Addr != "":
		parts = append(parts, rec.Addr)
	}
	if rec.Lane != "" {
		parts = append(parts, "lane="+rec.Lane)
	}
	if rec.Gen != 0 {
		parts = append(parts, "gen="+strconv.Itoa(rec.Gen))
	}
	if rec.Harness != "" {
		parts = append(parts, "harness="+rec.Harness)
	}
	if rec.Model != "" {
		parts = append(parts, "model="+rec.Model)
	}
	if rec.Parent != "" {
		parts = append(parts, "parent="+rec.Parent)
	}
	if rec.Status != "" {
		parts = append(parts, "status="+rec.Status)
	}
	if rec.Kind != "" {
		parts = append(parts, "kind="+rec.Kind)
	}
	return strings.Join(parts, "  ")
}
