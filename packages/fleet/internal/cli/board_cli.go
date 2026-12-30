package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/config"
)

type boardCardJSON struct {
	SchemaVersion int        `json:"schema_version"`
	Card          board.Card `json:"card"`
}

type boardListJSON struct {
	SchemaVersion int          `json:"schema_version"`
	Count         int          `json:"count"`
	Cards         []board.Card `json:"cards"`
}

type boardNextJSON struct {
	SchemaVersion int         `json:"schema_version"`
	Found         bool        `json:"found"`
	Card          *board.Card `json:"card,omitempty"`
}

type boardCompactJSON struct {
	SchemaVersion int    `json:"schema_version"`
	KeepDone      string `json:"keep_done"`
	Removed       int    `json:"removed"`
}

type boardSeedHintJSON struct {
	SchemaVersion int      `json:"schema_version"`
	AutoSeeded    bool     `json:"auto_seeded"`
	Swimlanes     []string `json:"swimlanes"`
	Columns       []string `json:"columns"`
	Priorities    []string `json:"priorities"`
	Hint          string   `json:"hint"`
	Examples      []string `json:"examples"`
}

func cmdBoard(_ context.Context, args []string, deps Deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printBoardUsage(deps.Stdout)
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "add":
		return cmdBoardAdd(rest, deps)
	case "move":
		return cmdBoardMove(rest, deps)
	case "update":
		return cmdBoardUpdate(rest, deps)
	case "ls":
		return cmdBoardList(rest, deps)
	case "next":
		return cmdBoardNext(rest, deps)
	case "compact":
		return cmdBoardCompact(rest, deps)
	case "seed-hint":
		return cmdBoardSeedHint(rest, deps)
	default:
		_, _ = fmt.Fprintf(deps.Stderr, "board: unknown subcommand %q (expected add, move, update, ls, next, compact, seed-hint)\n", sub)
		return 2
	}
}

func printBoardUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: fleet board <subcommand> [options]

Subcommands:
  add         Add a card (requires --swimlane and --impact 1..5; default column backlog, default priority P2)
  move        Move a card to a column (<id> <column> or --id/--column)
  update      Update one or more card fields (<id> or --id)
  ls          List cards ordered by priority, impact, age, id
  next        Show highest-priority unblocked card in column ready
  compact     Compact board.jsonl by dropping old done card events
  seed-hint   Show manual seeding guidance (never auto-seeds)

Common flags:
  --id ID             Card ID
  --title TEXT        Card title
  --swimlane NAME     station-core|updates-dx|guards-hygiene|routing-cost|board-planning|dashboard (required for add)
  --column COL        backlog|ready|in_progress|review|blocked|done
  --priority P        P0|P1|P2
  --impact N          Impact score 1..5 (required for add; no valid default)
  --owner LINEAGE     Owner lineage
  --adr REF           Related ADR reference
  --worklog SLUG      Related worklog slug
  --depends ID        Dependency card ID (repeatable or comma-separated)
  --blocker TEXT      Blocker note (repeatable or comma-separated)
  --clear-blocker     Clear blockers on move/update
  --keep-done DUR     Retention window for compact (default 30d / 720h)
  --json              Emit strict JSON with schema_version on stdout
`)
}

func cmdBoardAdd(args []string, deps Deps) int {
	var card board.Card
	var impactSet bool
	var impactRaw string
	var jsonOut bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		case "--id":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.ID = val
			i = next
		case "--title":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.Title = val
			i = next
		case "--swimlane":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.Swimlane = val
			i = next
		case "--column":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.Column = val
			i = next
		case "--priority":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.Priority = val
			i = next
		case "--impact":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			impactSet = true
			impactRaw = val
			i = next
		case "--owner":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.OwnerLineage = val
			i = next
		case "--adr":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.ADRRef = val
			i = next
		case "--worklog":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			card.WorklogSlug = val
			i = next
		case "--depends", "--depends-on":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			appendCSV(&card.DependsOn, val)
			i = next
		case "--blocker":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
				return 2
			}
			appendCSV(&card.Blockers, val)
			i = next
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "board add: unknown argument %q\n", arg)
			return 2
		}
	}

	if impactSet {
		n, err := strconv.Atoi(strings.TrimSpace(impactRaw))
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "board add: invalid --impact %q: must be an integer 1..5\n", impactRaw)
			return 2
		}
		card.Impact = n
	}

	b, err := board.Open(config.StateDir(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
		return boardErrExitCode(err)
	}
	created, err := b.Add(card)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board add: %v\n", err)
		return boardErrExitCode(err)
	}

	if jsonOut {
		return writeBoardJSON(deps, boardCardJSON{
			SchemaVersion: board.SchemaVersion,
			Card:          created,
		})
	}
	_, _ = fmt.Fprintf(deps.Stdout, "%s\t%s\t%s\t%s\t%d\t%s\n",
		created.ID, created.Swimlane, created.Column, created.Priority, created.Impact, created.Title)
	return 0
}

func cmdBoardMove(args []string, deps Deps) int {
	var id, column, owner string
	var ownerSet bool
	var blockers []string
	var blockersSet bool
	var clearBlocker bool
	var jsonOut bool
	var positionals []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		case "--clear-blocker":
			clearBlocker = true
		case "--id":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
				return 2
			}
			id = val
			i = next
		case "--column":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
				return 2
			}
			column = val
			i = next
		case "--owner":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
				return 2
			}
			owner = val
			ownerSet = true
			i = next
		case "--blocker":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
				return 2
			}
			appendCSV(&blockers, val)
			blockersSet = true
			i = next
		default:
			if strings.HasPrefix(arg, "-") {
				_, _ = fmt.Fprintf(deps.Stderr, "board move: unknown flag %q\n", arg)
				return 2
			}
			positionals = append(positionals, arg)
		}
	}

	if id == "" && len(positionals) > 0 {
		id = positionals[0]
		positionals = positionals[1:]
	}
	if column == "" && len(positionals) > 0 {
		column = positionals[0]
		positionals = positionals[1:]
	}
	if len(positionals) > 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "board move: unexpected argument %q\n", positionals[0])
		return 2
	}
	if strings.TrimSpace(id) == "" || strings.TrimSpace(column) == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "board move: card id and target column are required")
		return 2
	}

	b, err := board.Open(config.StateDir(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
		return boardErrExitCode(err)
	}
	moved, err := b.Move(id, column)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
		return boardErrExitCode(err)
	}

	if ownerSet || blockersSet || clearBlocker {
		var patch board.Patch
		if ownerSet {
			patch.OwnerLineage = &owner
		}
		if clearBlocker {
			empty := []string{}
			patch.Blockers = &empty
		} else if blockersSet {
			patch.Blockers = &blockers
		}
		moved, err = b.Update(id, patch)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "board move: %v\n", err)
			return boardErrExitCode(err)
		}
	}

	if jsonOut {
		return writeBoardJSON(deps, boardCardJSON{
			SchemaVersion: board.SchemaVersion,
			Card:          moved,
		})
	}
	_, _ = fmt.Fprintf(deps.Stdout, "%s\t%s\t%s\n", moved.ID, moved.Swimlane, moved.Column)
	return 0
}

func cmdBoardUpdate(args []string, deps Deps) int {
	var id string
	var patch board.Patch
	var hasField bool
	var clearBlocker bool
	var depends []string
	var dependsSet bool
	var blockers []string
	var blockersSet bool
	var impactSet bool
	var impactRaw string
	var jsonOut bool
	var positionals []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		case "--clear-blocker":
			clearBlocker = true
			hasField = true
		case "--id":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			id = val
			i = next
		case "--title":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.Title = &val
			hasField = true
			i = next
		case "--swimlane":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.Swimlane = &val
			hasField = true
			i = next
		case "--column":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.Column = &val
			hasField = true
			i = next
		case "--priority":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.Priority = &val
			hasField = true
			i = next
		case "--impact":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			impactSet = true
			impactRaw = val
			hasField = true
			i = next
		case "--owner":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.OwnerLineage = &val
			hasField = true
			i = next
		case "--adr":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.ADRRef = &val
			hasField = true
			i = next
		case "--worklog":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			patch.WorklogSlug = &val
			hasField = true
			i = next
		case "--depends", "--depends-on":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			appendCSV(&depends, val)
			dependsSet = true
			hasField = true
			i = next
		case "--blocker":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
				return 2
			}
			appendCSV(&blockers, val)
			blockersSet = true
			hasField = true
			i = next
		default:
			if strings.HasPrefix(arg, "-") {
				_, _ = fmt.Fprintf(deps.Stderr, "board update: unknown flag %q\n", arg)
				return 2
			}
			positionals = append(positionals, arg)
		}
	}

	if id == "" && len(positionals) > 0 {
		id = positionals[0]
		positionals = positionals[1:]
	}
	if len(positionals) > 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "board update: unexpected argument %q\n", positionals[0])
		return 2
	}
	if strings.TrimSpace(id) == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "board update: card id is required")
		return 2
	}
	if !hasField {
		_, _ = fmt.Fprintln(deps.Stderr, "board update: at least one field flag is required")
		return 2
	}
	if impactSet {
		n, err := strconv.Atoi(strings.TrimSpace(impactRaw))
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "board update: invalid --impact %q: must be an integer 1..5\n", impactRaw)
			return 2
		}
		patch.Impact = &n
	}
	if dependsSet {
		patch.DependsOn = &depends
	}
	if clearBlocker {
		empty := []string{}
		patch.Blockers = &empty
	} else if blockersSet {
		patch.Blockers = &blockers
	}

	b, err := board.Open(config.StateDir(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
		return boardErrExitCode(err)
	}
	updated, err := b.Update(id, patch)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board update: %v\n", err)
		return boardErrExitCode(err)
	}

	if jsonOut {
		return writeBoardJSON(deps, boardCardJSON{
			SchemaVersion: board.SchemaVersion,
			Card:          updated,
		})
	}
	_, _ = fmt.Fprintf(deps.Stdout, "%s\t%s\t%s\t%s\t%d\t%s\n",
		updated.ID, updated.Swimlane, updated.Column, updated.Priority, updated.Impact, updated.Title)
	return 0
}

func cmdBoardList(args []string, deps Deps) int {
	var filter board.Filter
	var jsonOut bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		case "--swimlane":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board ls: %v\n", err)
				return 2
			}
			filter.Swimlane = val
			i = next
		case "--column":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board ls: %v\n", err)
				return 2
			}
			filter.Column = val
			i = next
		case "--priority":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board ls: %v\n", err)
				return 2
			}
			filter.Priority = val
			i = next
		case "--owner":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board ls: %v\n", err)
				return 2
			}
			filter.OwnerLineage = val
			i = next
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "board ls: unknown argument %q\n", arg)
			return 2
		}
	}

	b, err := board.Open(config.StateDir(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board ls: %v\n", err)
		return boardErrExitCode(err)
	}
	cards, err := b.List(filter)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board ls: %v\n", err)
		return boardErrExitCode(err)
	}
	if cards == nil {
		cards = []board.Card{}
	}

	if jsonOut {
		return writeBoardJSON(deps, boardListJSON{
			SchemaVersion: board.SchemaVersion,
			Count:         len(cards),
			Cards:         cards,
		})
	}
	if len(cards) == 0 {
		_, _ = fmt.Fprintln(deps.Stdout, "no cards")
		return 0
	}
	tw := tabwriter.NewWriter(deps.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSWIMLANE\tCOLUMN\tPRI\tIMP\tOWNER\tTITLE")
	for _, c := range cards {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			c.ID, c.Swimlane, c.Column, c.Priority, c.Impact, dashOr(c.OwnerLineage), c.Title)
	}
	_ = tw.Flush()
	return 0
}

func cmdBoardNext(args []string, deps Deps) int {
	var swimlane string
	var jsonOut bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		case "--swimlane":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board next: %v\n", err)
				return 2
			}
			swimlane = val
			i = next
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "board next: unknown argument %q\n", arg)
			return 2
		}
	}

	b, err := board.Open(config.StateDir(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board next: %v\n", err)
		return boardErrExitCode(err)
	}
	card, ok, err := b.Next(swimlane)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board next: %v\n", err)
		return boardErrExitCode(err)
	}

	if jsonOut {
		out := boardNextJSON{
			SchemaVersion: board.SchemaVersion,
			Found:         ok,
		}
		if ok {
			out.Card = &card
		}
		return writeBoardJSON(deps, out)
	}
	if !ok {
		_, _ = fmt.Fprintln(deps.Stdout, "no ready unblocked cards")
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "%s\t%s\t%s\t%s\t%d\t%s\n",
		card.ID, card.Swimlane, card.Column, card.Priority, card.Impact, card.Title)
	return 0
}

func cmdBoardCompact(args []string, deps Deps) int {
	keepDone := board.DefaultKeepDone
	keepDoneRaw := "30d"
	var jsonOut bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		case "--keep-done":
			val, next, err := takeFlagValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board compact: %v\n", err)
				return 2
			}
			d, err := parseKeepDone(val)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "board compact: invalid --keep-done %q: %v\n", val, err)
				return 2
			}
			keepDone = d
			keepDoneRaw = strings.TrimSpace(val)
			i = next
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "board compact: unknown argument %q\n", arg)
			return 2
		}
	}

	b, err := board.Open(config.StateDir(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board compact: %v\n", err)
		return boardErrExitCode(err)
	}
	removed, err := b.Compact(keepDone)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board compact: %v\n", err)
		return boardErrExitCode(err)
	}

	if jsonOut {
		return writeBoardJSON(deps, boardCompactJSON{
			SchemaVersion: board.SchemaVersion,
			KeepDone:      keepDoneRaw,
			Removed:       removed,
		})
	}
	_, _ = fmt.Fprintf(deps.Stdout, "compacted %d event(s) (keep-done=%s)\n", removed, keepDoneRaw)
	return 0
}

func parseKeepDone(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("duration must not be empty")
	}
	if strings.HasSuffix(s, "d") {
		daysStr := strings.TrimSuffix(s, "d")
		days, err := strconv.Atoi(daysStr)
		if err != nil {
			return 0, fmt.Errorf("invalid day duration")
		}
		if days < 0 {
			return 0, fmt.Errorf("must be non-negative")
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("must be non-negative")
	}
	return d, nil
}

func cmdBoardSeedHint(args []string, deps Deps) int {
	var jsonOut bool
	for _, arg := range args {
		switch arg {
		case "-h", "--help":
			printBoardUsage(deps.Stdout)
			return 0
		case "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "board seed-hint: unknown argument %q\n", arg)
			return 2
		}
	}

	payload := boardSeedHintJSON{
		SchemaVersion: board.SchemaVersion,
		AutoSeeded:    false,
		Swimlanes:     append([]string(nil), board.Swimlanes...),
		Columns:       append([]string(nil), board.Columns...),
		Priorities:    append([]string(nil), board.Priorities...),
		Hint:          "Board is never auto-seeded. Add cards explicitly with `fleet board add` and move them to `ready` when unblocked.",
		Examples: []string{
			`fleet board add --title "Wire board CLI" --swimlane board-planning --column ready --priority P1 --impact 4 --adr ADR-0026`,
			`fleet board move b-0001 in_progress --owner fl0-orchestrator-1`,
			`fleet board next --swimlane board-planning --json`,
		},
	}

	if jsonOut {
		return writeBoardJSON(deps, payload)
	}
	_, _ = fmt.Fprintln(deps.Stdout, payload.Hint)
	_, _ = fmt.Fprintf(deps.Stdout, "swimlanes: %s\n", strings.Join(payload.Swimlanes, ", "))
	_, _ = fmt.Fprintf(deps.Stdout, "columns:   %s\n", strings.Join(payload.Columns, ", "))
	_, _ = fmt.Fprintf(deps.Stdout, "priority:  %s\n", strings.Join(payload.Priorities, ", "))
	for _, ex := range payload.Examples {
		_, _ = fmt.Fprintf(deps.Stdout, "  %s\n", ex)
	}
	return 0
}

func takeFlagValue(args []string, i int, flagName string) (string, int, error) {
	if i+1 >= len(args) {
		return "", i, fmt.Errorf("missing value for %s", flagName)
	}
	return args[i+1], i + 1, nil
}

func appendCSV(dst *[]string, raw string) {
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			*dst = append(*dst, p)
		}
	}
}

func boardErrExitCode(err error) int {
	var vErr *board.ValidationError
	if errors.As(err, &vErr) {
		return 2
	}
	if errors.Is(err, board.ErrNotFound) || errors.Is(err, board.ErrDuplicate) {
		return 2
	}
	return 1
}

func writeBoardJSON(deps Deps, v any) int {
	enc := json.NewEncoder(deps.Stdout)
	if err := enc.Encode(v); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "board: encode json: %v\n", err)
		return 1
	}
	return 0
}
