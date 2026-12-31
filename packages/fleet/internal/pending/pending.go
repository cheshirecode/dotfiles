// Package pending provides a read-only unified feed of pending work across the
// fleet board, start queue, and merge queue stores.
package pending

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/startqueue"
)

const mergeQueueSubdir = "merge-queue"

// Summary aggregates pending work counts across the board, start queue, and
// merge queue stores without mutating any state on disk.
type Summary struct {
	BoardReady   int      `json:"board_ready"`
	QueuedStarts int      `json:"queued_starts"`
	QueuedMerges int      `json:"queued_merges"`
	Total        int      `json:"total"`
	Reason       string   `json:"reason"`
	Errors       []string `json:"errors,omitempty"`
}

// Scan inspects stateDir read-only and returns a Summary covering:
//   - ready, unblocked board cards (board.json)
//   - valid queued start entries (<stateDir>/queue/*.json, excluding corrupt/)
//   - merge queue items with status queued or merging (<stateDir>/merge-queue/*.json)
//
// Absent stores contribute 0 with no error; read, parse, or validation errors
// are recorded in Summary.Errors.
func Scan(stateDir string) Summary {
	var s Summary
	if strings.TrimSpace(stateDir) == "" {
		s.Errors = []string{"pending: state dir must not be empty"}
		return s
	}

	boardReady, boardErrs := scanBoard(stateDir)
	s.BoardReady = boardReady
	s.Errors = append(s.Errors, boardErrs...)

	queuedStarts, startErrs := scanStartQueue(stateDir)
	s.QueuedStarts = queuedStarts
	s.Errors = append(s.Errors, startErrs...)

	queuedMerges, mergeErrs := scanMergeQueue(stateDir)
	s.QueuedMerges = queuedMerges
	s.Errors = append(s.Errors, mergeErrs...)

	s.Total = s.BoardReady + s.QueuedStarts + s.QueuedMerges
	s.Reason = formatReason(s.BoardReady, s.QueuedStarts, s.QueuedMerges)
	return s
}

func scanBoard(stateDir string) (int, []string) {
	snap, state, err := board.ReadSnapshotOnly(stateDir)
	switch state {
	case board.ReadStateAbsent:
		return 0, nil
	case board.ReadStateOK:
		if snap == nil {
			return 0, nil
		}
		count := 0
		for _, card := range snap.Cards {
			if card.Column != board.ColumnReady {
				continue
			}
			if hasActiveBlocker(card.Blockers) {
				continue
			}
			if !depsSatisfied(card, snap.Cards) {
				continue
			}
			count++
		}
		return count, nil
	default:
		if err != nil {
			return 0, []string{fmt.Sprintf("board: %v", err)}
		}
		return 0, []string{fmt.Sprintf("board: snapshot state %s", state)}
	}
}

func hasActiveBlocker(blockers []string) bool {
	for _, b := range blockers {
		if strings.TrimSpace(b) != "" {
			return true
		}
	}
	return false
}

func depsSatisfied(card board.Card, all map[string]board.Card) bool {
	for _, depID := range card.DependsOn {
		dep, ok := all[depID]
		if !ok || dep.Column != board.ColumnDone {
			return false
		}
	}
	return true
}

func scanStartQueue(stateDir string) (int, []string) {
	dir := startqueue.Dir(stateDir)
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, []string{fmt.Sprintf("startqueue: read dir %s: %v", dir, err)}
	}

	var count int
	var errs []string
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Sprintf("startqueue: read %s: %v", name, readErr))
			continue
		}
		var e startqueue.Entry
		if jErr := json.Unmarshal(data, &e); jErr != nil {
			errs = append(errs, fmt.Sprintf("startqueue: parse %s: %v", name, jErr))
			continue
		}
		if strings.TrimSpace(e.ID) == "" || len(e.Buckets) == 0 {
			errs = append(errs, fmt.Sprintf("startqueue: invalid entry %s: missing id or buckets", name))
			continue
		}
		count++
	}
	return count, errs
}

func scanMergeQueue(stateDir string) (int, []string) {
	dir := filepath.Join(stateDir, mergeQueueSubdir)
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, []string{fmt.Sprintf("merge-queue: read dir %s: %v", dir, err)}
	}

	var count int
	var errs []string
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Sprintf("merge-queue: read %s: %v", name, readErr))
			continue
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			continue
		}
		var items []merge.Item
		if jErr := json.Unmarshal(data, &items); jErr != nil {
			errs = append(errs, fmt.Sprintf("merge-queue: parse %s: %v", name, jErr))
			continue
		}
		for _, it := range items {
			if it.Status == merge.StatusQueued || it.Status == merge.StatusMerging {
				count++
			}
		}
	}
	return count, errs
}

func formatReason(boardReady, queuedStarts, queuedMerges int) string {
	var parts []string
	if boardReady > 0 {
		parts = append(parts, fmt.Sprintf("board:%d", boardReady))
	}
	if queuedStarts > 0 {
		parts = append(parts, fmt.Sprintf("starts:%d", queuedStarts))
	}
	if queuedMerges > 0 {
		parts = append(parts, fmt.Sprintf("merges:%d", queuedMerges))
	}
	return strings.Join(parts, ",")
}
