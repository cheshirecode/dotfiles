// Uniform -h/--help handling for the fleet CLI (ADR-0029 P1-10).
//
// hasHelpFlag and the per-subcommand usage constants live in this file so
// wiring a handler's help path touches cli.go for only three lines, keeping
// concurrent cli.go work (b-0005) conflict-free.
package cli

import (
	"fmt"
	"io"
)

// hasHelpFlag reports whether args ask for help. Scanning stops at "--" so a
// payload after -- (task text, message body) is never intercepted:
// `fleet new -- --help` stays task text, `fleet new -h` prints usage.
func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// printSubHelp writes one usage line to stdout and reports exit code 0.
func printSubHelp(w io.Writer, usage string) int {
	_, _ = fmt.Fprintln(w, usage)
	return 0
}

// Per-subcommand usage lines. Each starts with "usage:" so the exhaustive
// help test can assert one marker across every command.
const (
	usageNew = `usage: fleet new [opts] [-- TASK...]

Start a lane session with atomic fleet.* labels.
Run 'fleet --help' for the full option list (role, lane, harness, model,
brief, lineage, worktree, gen-cap, max-tabs, no-queue, ...).`

	usageList  = "usage: fleet ls|list [--all] [--json]"
	usageGet   = "usage: fleet get NAME"
	usageRead  = "usage: fleet read NAME [--lines N]"
	usageSend  = "usage: fleet send [--wait-turn] [--wait-timeout DURATION] NAME MSG..."
	usageAwait = "usage: fleet await [idle:ADDR | report:ADDR [--timeout DURATION] [--then-send MSG] | hc-wait args | --pr N | --run ID [--repo OWNER/REPO]]"

	usageTree = "usage: fleet tree [--all] [--json]"

	usageTelemetry = "usage: fleet telemetry NAME [--json]"

	usageCycle = "usage: fleet cycle [NAME | --self] [--keep-old] [--force] [--cascade] [--dry-run] [--clear TARGET] [--brief FILE | --worklog-context FILE] [--json]"
	usageStop  = "usage: fleet stop NAME"
	usageClose = "usage: fleet close [--cascade] [--force] (NAME | --state STATE [--dry-run] [--json])"
	usageGen   = "usage: fleet gen"

	usageStation = "usage: fleet station serve|start|stop|reload|restart|status [--json]"

	usageMail = `usage: fleet mail send|inbox|ack ...
  send <to> <msg...> [--from ID] [--kind K] [--options A,B] [--re ID] [--by ID] [--allow-long] [--deliver-at RFC3339 | --in DURATION] [--json]
  inbox [--lineage ID] [--unread | --all] [--limit N] [--text] [--json]
  ack <id> [--lineage ID] [--json]`

	usageMailSend = "usage: fleet mail send <to> <msg...> [--from ID] [--kind K] [--options A,B] [--re ID] [--by ID] [--allow-long] [--deliver-at RFC3339 | --in DURATION] [--json]"
	usageMailAck  = "usage: fleet mail ack <id> [--lineage ID] [--json]"

	usageWho      = "usage: fleet who [--all] [--lifecycle MODE] [--json]"
	usageDiscover = "usage: fleet discover [query] [--role NAME] [--lifecycle MODE] [--json]"

	usageBridgeWrite = "usage: fleet bridge write [--lineage ID] [--worklog-slug SLUG] (--file F | - | TEXT...)"
	usageBridgeRead  = "usage: fleet bridge read [--lineage ID]"
	usageBridgeCheck = "usage: fleet bridge check [--lineage ID | --all | --path FILE] [--max-bytes 3072] [--json]"

	usageMergeEnqueue = "usage: fleet merge enqueue <branch|worktree> [--base main] [--card ID] [--commit] [--message MSG] [--json]"
	usageMergeList    = "usage: fleet merge list [--json]"
	usageMergeRun     = "usage: fleet merge run [--base main] [--check CMD] [--notify LINEAGE] [--space NAME] [--prune-worktree] [--dry-run] [--json]"
	usageMergeDrop    = "usage: fleet merge drop <id> [--json]"
)

// usageMailInbox documents the ADR-0029 P0-2 defaults explicitly because they
// changed: unread-only and bounded by default.
const usageMailInbox = `usage: fleet mail inbox [--lineage ID] [--unread | --all] [--include-scheduled] [--limit N] [--text] [--json]

Read durable mailbox messages. Defaults: unread and due only, oldest first,
limited to 20 (mail.DefaultInboxLimit). Future scheduled messages (deliver_at >
now) are hidden unless --include-scheduled or --all is passed. --all includes
acknowledged and future scheduled messages; --limit 0 removes the bound; a
negative or invalid --limit exits 2. In --text mode shown messages are marked
read; other modes never mutate the mailbox.`

// helpHintStatus is the actionable stderr hint for the common `fleet status`
// typo (ADR-0029 P1-10).
const helpHintStatus = `fleet: unknown command "status" (try: fleet ls, fleet station status, or fleet --help)`
