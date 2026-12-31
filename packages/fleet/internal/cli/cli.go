// Package cli implements the fleet command-line interface.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/cheshirecode/fleet/internal/agent"
	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/bridge"
	"github.com/cheshirecode/fleet/internal/brief"
	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/hooks"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/router"
	"github.com/cheshirecode/fleet/internal/station"
	"github.com/cheshirecode/fleet/internal/sweep"
	"github.com/cheshirecode/fleet/internal/telemetry"
	"github.com/cheshirecode/fleet/internal/worktree"
)

// BuildID is the build commit SHA stamped at link time by cmd/fleet.
var BuildID = "dev"

const (
	defaultLane   = "fleet-coder"
	defaultGenCap = 2
	namePrefix    = "fl"
	reportLine    = `Report when done or stuck: fleet report "<result or blocker>". Write long findings to a file and send its path.`
)

var requiredTemplates = []string{
	"fleet-coder",
	"fleet-mechanic",
	"fleet-reviewer",
	"fleet-orchestrator",
}

var shortLaneAliases = map[string]string{
	"coder":        "fleet-coder",
	"mechanic":     "fleet-mechanic",
	"reviewer":     "fleet-reviewer",
	"orchestrator": "fleet-orchestrator",
}

// Deps supplies host dependencies for unit-testable CLI execution.
type Deps struct {
	Client         *hc.Client
	Stdin          io.Reader
	Stdout         io.Writer
	Stderr         io.Writer
	Getenv         func(string) string
	Getwd          func() (string, error)
	LookPath       func(string) (string, error)
	Sleep          func(time.Duration)
	AgentEnv       agent.Env
	Worktree       func(ctx context.Context, cwd, treeRoot, name string) (string, error)
	WorktreeAttach func(ctx context.Context, path string) (string, error)
	ExecCmd        func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)
	// QuotaRunner, when non-nil, is the agy usage runner doctor uses for the
	// `quota:` row (and is the same surface the station CheckQuota loop
	// consumes via ServerOptions.QuotaFunc). Nil falls back to the real agy
	// runner resolved via LookPath so a test that mocks agy off PATH sees
	// StateAbsent without the host binary leaking in.
	QuotaRunner quota.Runner
	// FetchBudgetSnapshots, when non-nil, overrides the cached station
	// GET /quota lookup performed by cmdRoute and routeSpawn when
	// BUDGET_AWARE_HEURISTIC is shadow or enforce (1/true/on). Nil queries
	// the running station Unix socket with a short timeout and never runs a
	// live ProbeGeminiQuota subprocess.
	FetchBudgetSnapshots func(ctx context.Context) map[string]quota.ProviderBudgetSnapshot
}

func defaultExecCmd(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), stderr.Bytes(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), stderr.Bytes(), exitErr.ExitCode(), nil
	}
	return stdout.Bytes(), stderr.Bytes(), -1, fmt.Errorf("exec %s: %w", name, err)
}

func (d *Deps) fillDefaults() {
	if d.Client == nil {
		d.Client = hc.New(nil)
	}
	if d.Stdin == nil {
		d.Stdin = os.Stdin
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.Getwd == nil {
		d.Getwd = os.Getwd
	}
	if d.LookPath == nil {
		d.LookPath = exec.LookPath
	}
	if d.Sleep == nil {
		d.Sleep = time.Sleep
	}
	if d.Worktree == nil {
		d.Worktree = worktree.Create
	}
	if d.WorktreeAttach == nil {
		d.WorktreeAttach = worktree.Attach
	}
	if d.ExecCmd == nil {
		d.ExecCmd = defaultExecCmd
	}
	if d.AgentEnv.Client == nil {
		d.AgentEnv.Client = d.Client
	}
	if d.AgentEnv.Getenv == nil {
		d.AgentEnv.Getenv = d.Getenv
	}
	if d.AgentEnv.Getwd == nil {
		d.AgentEnv.Getwd = d.Getwd
	}
	if d.AgentEnv.LookPath == nil {
		d.AgentEnv.LookPath = d.LookPath
	}
	if d.AgentEnv.Stderr == nil {
		d.AgentEnv.Stderr = d.Stderr
	}
}

// Run executes the fleet CLI and returns a process exit code.
func Run(ctx context.Context, args []string, deps Deps) int {
	deps.fillDefaults()
	// Best-effort deterministic binding for agy telemetry probes.
	if addr, convID := strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID")), strings.TrimSpace(deps.Getenv("ANTIGRAVITY_CONVERSATION_ID")); addr != "" && convID != "" {
		_ = telemetry.RecordAgyConversation(config.StateDir(deps.Getenv), addr, convID)
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(deps.Stdout)
		return 0
	}

	switch args[0] {
	case "doctor":
		return cmdDoctor(ctx, args[1:], deps)
	case "setup":
		return cmdSetup(args[1:], deps)
	case "hook":
		return cmdHook(ctx, args[1:], deps)
	case "new":
		return cmdNew(ctx, args[1:], deps)
	case "run":
		return cmdRun(ctx, args[1:], deps)
	case "ls", "list":
		return cmdList(ctx, args[1:], deps)
	case "get":
		return cmdGet(ctx, args[1:], deps)
	case "read":
		return cmdRead(ctx, args[1:], deps)
	case "send":
		return cmdSend(ctx, args[1:], deps)
	case "await":
		return cmdAwait(ctx, args[1:], deps)
	case "tree":
		return cmdTree(ctx, args[1:], deps)
	case "telemetry":
		return cmdTelemetry(ctx, args[1:], deps)
	case "cycle":
		return cmdCycle(ctx, args[1:], deps)
	case "revive":
		return cmdRevive(ctx, args[1:], deps)
	case "stop":
		return cmdStop(ctx, args[1:], deps)
	case "close":
		return cmdClose(ctx, args[1:], deps)
	case "report":
		return cmdReport(ctx, args[1:], deps)
	case "gen":
		return cmdGen(ctx, args[1:], deps)
	case "agent-exec":
		return cmdAgentExec(ctx, args[1:], deps)
	case "route":
		return cmdRoute(ctx, args[1:], deps)
	case "station":
		return cmdStation(ctx, args[1:], deps)
	case "mail":
		return cmdMail(ctx, args[1:], deps)
	case "who":
		return cmdWho(ctx, args[1:], deps)
	case "discover":
		return cmdDiscover(ctx, args[1:], deps)
	case "ready-to-cycle":
		return cmdReadyToCycle(ctx, args[1:], deps)
	case "ready-to-close":
		return cmdReadyToClose(ctx, args[1:], deps)
	case "busy":
		return cmdBusy(ctx, args[1:], deps)
	case "bridge":
		return cmdBridge(ctx, args[1:], deps)
	case "merge":
		return cmdMerge(ctx, args[1:], deps)
	case "layout":
		return cmdLayout(ctx, args[1:], deps)
	case "sweep":
		return cmdSweep(ctx, args[1:], deps)
	case "track":
		return cmdTrack(args[1:], deps)
	case "board":
		return cmdBoard(ctx, args[1:], deps)
	case "pending":
		return cmdPending(args[1:], deps)
	case "work":
		return cmdWork(ctx, args[1:], deps)
	case "serve":
		return cmdServe(ctx, args[1:], deps)
	default:
		if args[0] == "status" {
			_, _ = fmt.Fprintln(deps.Stderr, helpHintStatus)
			return 2
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: unknown command %q (try: fleet --help)\n", args[0])
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: fleet <command> [options]

  doctor [--fix]                 Check hc, core server, fleet-* templates, and harnesses
  setup [--dry-run] [--hooks-only] [--no-hooks]
                                 Link fleet-* templates into herdr-core and install
                                 orchestrator guard hooks into harness configs
  hook pre-tool --harness NAME   Read a pre-tool call on stdin and emit the guard's
                                 harness-specific JSON verdict (fleet-orchestrator guard)
  new [opts] [-- TASK...]        Start a lane session with atomic fleet.* labels
  run [opts] -- CMD [ARGS...]    Start a named non-LLM command tab in Herdr (fleet.kind=cmd)
  ls | list [--all] [--json]     List fleet sessions (fl* names, fleet.* labels)
  get NAME                       Print one session's full JSON record
  read NAME [--lines N]          Print session screen/history
  send NAME MSG...               Send instructions to a running session
  await [hc-wait args | --pr N | --run ID [--repo O/R]]
                                 Wait without LLM polling (hc wait or gh checks)
  tree [--all] [--json]          Show fleet parent/child lineage hierarchy
  telemetry NAME [--json]        Read per-harness context/idle telemetry
  cycle NAME [opts]              Stateless respawn preserving lineage/worktree/gen
  revive LINEAGE [--dry-run] [--json]
                                 Resume a closed local lineage in a new tab (ADR-0016)
  stop NAME                      Interrupt a session's current turn
  close [--cascade] [--force] (NAME | --state STATE [--dry-run] [--json])
                                 Kill and remove a session or all fleet sessions matching STATE (refuses non-fleet without --force; skips calling terminal and live-child-bearing tabs)
  report [progress|blocked|done|failed] MSG... | --file PATH|-
                                 Child-side: send result/blocker to parent session
  gen                            Print this terminal's fleet.gen depth (0 = top)
  agent-exec [opts] [-- ARGS...] Resolve harness/model and exec interactively
  route --lane LANE [--task TEXT | --task-file PATH] [--harness CMD]
                 [--model ID] [--json]
                                  Print the resolved harness, model tier,
                                  backend, and reason with strictly zero LLM
                                  calls (ADR-0025); same path as agent-exec
                                  --lane, printed instead of launched
  station serve|start|stop|reload|restart|status [--json]
                                 Manage the dumb Unix-socket mail & discovery daemon
  mail send <to> <msg...> [--from ID] [--kind K] [--options A,B] [--re ID] [--by ID] [--allow-long] [--json]
                                 Send durable async mail to a lineage/name/address
  mail inbox [--lineage ID] [--unread | --all] [--limit N] [--text] [--json]
                                 Read durable mailbox messages (default:
                                 unread only, oldest first, limit 20;
                                 --limit 0 shows all)
  mail ack <id> [--lineage ID] [--json]
                                 Acknowledge a mailbox message
  sweep [--dry-run] [--worklog-dir DIR] [--json]
                                 Audit and safely trim bridge notes, worklog, and state store
  track [--lineage ID] [--event TYPE] [--limit N] [--json]
                                 Query the read-only lifecycle log (track.jsonl, newest first)
  who [--all] [--lifecycle MODE] [--json]
                                 List peers scoped to caller's subtree (or --all)
  discover [query] [--role NAME] [--lifecycle MODE] [--json]
                                 Cross-subtree peer discovery directory query
  ready-to-cycle [--note TEXT] [--worklog-slug SLUG] [--force] [--json]
                                 Notify station this session is safe to respawn
  ready-to-close [--note TEXT] [--json]
                                 Push a close-ready flag so the idle-close gate may close
                                 this leaf without waiting out IDLE_CLOSE_GRACE (ADR-0024)
  busy [--ttl 10m] [--reason TEXT] [--clear] [--json]
                                 Set or clear a bounded respawn deferral lease
  bridge write [--lineage ID] [--worklog-slug SLUG] (--file F | - | TEXT...)
                                 Write a <= 3072-byte per-lineage bridge note
  bridge read [--lineage ID]     Read a lineage bridge note
  bridge check [--lineage ID | --all | --path FILE] [--max-bytes 3072] [--json]
                                 Report four-state byte budget (ok/over-cap/absent/unknown)
  merge enqueue <branch|worktree> [--base main] [--json]
                                 Add a branch/worktree to the batch merge queue
  merge list [--json]            List queued/isolated merge queue items
  merge run [--base main] [--check CMD] [--dry-run] [--json]
                                 Run zero-LLM optimistic batch merge pipeline
  merge drop <id> [--json]       Remove an item from the merge queue
  layout pin-left [--space ID] [--addr ADDR] [--all] [--json]
                                 Pin orchestrator tab(s) to left-most spot (tabs[0])
  layout rename [--addr ADDR | --all] [--name NAME] [--space ID] [--force] [--json]
                                 Rename live Herdr tab(s) (preserving existing unless --force)
  layout new-space <name> [--id ID] [--json]
                                 Create a new Herdr space in the herdr-app layout doc
  board add|move|update|ls|next|seed-hint [opts] [--json]
                                 Fast internal kanban board (ADR-0026)
  pending [--json]               Read-only summary of pending board, start queue, and merge queue work
  work move <addr|name> --to <parent-lineage> [--dry-run] [--json]
                                 Transfer a live childless fleet worker to another parent lineage (ADR-0018)
  serve [--addr 127.0.0.1:8787] [--port N] [--quota-interval 60s] [--json-startup]
                                 Read-only live dashboard on loopback (ADR-0020)

new options:
  --role, --lane NAME   Template role (default fleet-coder; short names coder,
                        mechanic, reviewer, orchestrator resolve to fleet-<name>)
  --harness CMD         Override harness command (label fleet.harness)
  --model ID            Override model id (label fleet.model)
  --brief FILE          Read structured brief (Goal / Done when / Report to / Limits)
  --worklog-context F   Hydrate brief from a worklog-context/v1 JSON file
  --lineage ID          Stable lineage id (default: session name)
  --space ID            Target Herdr GUI space id (default: inherit parent's herdr.space)
  --no-space            Do not inherit herdr.space from parent terminal
  --name NAME           Default: fl<gen>-<short-role>-<seq> (custom must match fl<digit>*)
  --tab-name NAME       Initial Herdr tab name (default: <base> #1)
  --cwd DIR             Working directory
  --on MACHINE          Run on another machine via hc
  --parent ID           Bind child to this terminal
  --worktree            Create git worktree under $HERDR_FLEET_TREES/<repo>/<name>
  --outlive             Keep running when parent ends (default; compat flag)
  --detached            Start a root coordinator (gen=0, no parent_lineage, no inherited space/scope)
  --bound, --die-with-parent
                        Bind lifecycle to live owner terminal (exit 2/3 if missing/not live)
  --label K=V           Extra hc label (repeatable)
  --gen-cap N           Refuse spawning at this depth (default 2, exit 3)
  --max-tabs N          Refuse spawning when live fleet count >= N (exit 3)
  --json                Print JSON spawn record

cycle options:
  --self                Target $HC_TERMINAL_ID (spawn-first, keeps old alive)
  --keep-old            Spawn replacement without killing the old terminal
  --force               Respawn even when telemetry does not require cycling
  --cascade             Allow terminating dependent children on cycle
  --clear TARGET        Clear storm-guard stop latch waiver for a lineage/target
  --dry-run             Print planned respawn without touching terminals or state
  --brief FILE          Include structured brief in stateless handoff
  --worklog-context F   Hydrate brief from a worklog-context/v1 JSON file
  --json                Print JSON cycle record
`)
}

func cmdDoctor(ctx context.Context, args []string, deps Deps) int {
	fix := false
	for _, arg := range args {
		switch arg {
		case "--fix":
			fix = true
		case "-h", "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet doctor [--fix]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "doctor: unknown option %q\n", arg)
			return 2
		}
	}

	if fix {
		stateDir := config.StateDir(deps.Getenv)
		movedLocks, err := lineage.MoveStaleLocks(stateDir)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "doctor --fix: stale locks: %v\n", err)
			return 1
		}
		for _, p := range movedLocks {
			_, _ = fmt.Fprintf(deps.Stdout, "doctor --fix: moved stale lock %s\n", p)
		}

		movedSockets := 0
		sock := station.SocketPath(deps.Getenv)
		if _, err := os.Stat(sock); err == nil {
			if _, hErr := station.NewClient(sock).Health(ctx); hErr != nil {
				dst := fmt.Sprintf("%s.stale.%d", sock, time.Now().UnixNano())
				if rErr := os.Rename(sock, dst); rErr != nil {
					_, _ = fmt.Fprintf(deps.Stderr, "doctor --fix: move dead socket %s: %v\n", sock, rErr)
					return 1
				}
				movedSockets++
				_, _ = fmt.Fprintf(deps.Stdout, "doctor --fix: moved dead socket %s\n", dst)
			}
		}

		if len(movedLocks) == 0 && movedSockets == 0 {
			_, _ = fmt.Fprintln(deps.Stdout, "doctor --fix: nothing to fix")
		} else {
			_, _ = fmt.Fprintf(deps.Stdout, "doctor --fix: moved %d stale lock(s), %d dead socket(s)\n", len(movedLocks), movedSockets)
		}
	}

	if _, err := deps.LookPath("hc"); err != nil {
		_, _ = fmt.Fprintln(deps.Stdout, "hc: missing (not on PATH)")
		return 1
	}

	rc := 0
	status, err := deps.Client.ServerStatus(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(deps.Stdout, "core: DOWN (hc server start)")
		rc = 1
	}

	templates, err := deps.Client.Templates(ctx)
	installed := map[string]bool{}
	if err == nil {
		for _, t := range templates {
			installed[t.Name] = true
		}
	}
	missing := []string{}
	for _, req := range requiredTemplates {
		if !installed[req] {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		_, _ = fmt.Fprintf(deps.Stdout, "templates missing: %s (run fleet setup or bin/install-herdr.sh)\n", strings.Join(missing, " "))
		rc = 1
	}

	cfg, err := config.Load(config.ConfigFile(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stdout, "config: %v\n", err)
		rc = 1
	}
	candidates := harnessCandidates(cfg, deps.Getenv)
	found := []string{}
	for _, c := range candidates {
		if _, err := deps.LookPath(c); err == nil {
			found = append(found, c)
		}
	}
	if len(found) == 0 {
		_, _ = fmt.Fprintf(deps.Stdout, "harnesses: none found on PATH (searched: %s)\n", strings.Join(candidates, " "))
		rc = 1
	}

	stateDir := config.StateDir(deps.Getenv)
	bridgeResults, bErr := bridge.CheckAll(stateDir, bridge.MaxBytes)
	bridgeStatus := "absent"
	if bErr != nil {
		_, _ = fmt.Fprintf(deps.Stdout, "bridge: unknown (%v)\n", bErr)
		bridgeStatus = "unknown"
		rc = 1
	} else if len(bridgeResults) == 0 {
		bridgeStatus = "absent"
	} else {
		overCount := 0
		for _, br := range bridgeResults {
			if br.State == bridge.StateOverCap {
				overCount++
				_, _ = fmt.Fprintf(deps.Stdout, "bridge over-cap: %s (%d/%d bytes)\n", br.Path, br.ByteCount, br.MaxBytes)
			} else if br.State == bridge.StateUnknown {
				_, _ = fmt.Fprintf(deps.Stdout, "bridge unknown: %s (%s)\n", br.Path, br.Detail)
				rc = 1
			}
		}
		if overCount > 0 {
			bridgeStatus = fmt.Sprintf("over-cap (%d)", overCount)
			rc = 1
		} else {
			bridgeStatus = fmt.Sprintf("ok (%d)", len(bridgeResults))
		}
	}

	memFiles := cfg.HarnessMemoryFiles()
	memSummary := ""
	if len(memFiles) > 0 {
		okCount, absentCount, overCount, unknownCount := 0, 0, 0, 0
		for _, mp := range memFiles {
			mr := bridge.CheckFile(mp, bridge.MaxBytes)
			switch mr.State {
			case bridge.StateOK:
				okCount++
			case bridge.StateAbsent:
				absentCount++
			case bridge.StateOverCap:
				overCount++
				_, _ = fmt.Fprintf(deps.Stdout, "memory over-cap: %s (%d/%d bytes)\n", mr.Path, mr.ByteCount, mr.MaxBytes)
			default:
				unknownCount++
				_, _ = fmt.Fprintf(deps.Stdout, "memory unknown: %s (%s)\n", mr.Path, mr.Detail)
			}
		}
		if overCount > 0 || unknownCount > 0 {
			rc = 1
		}
		parts := []string{}
		if okCount > 0 {
			parts = append(parts, fmt.Sprintf("ok (%d)", okCount))
		}
		if absentCount > 0 {
			parts = append(parts, fmt.Sprintf("absent (%d)", absentCount))
		}
		if len(parts) > 0 {
			memSummary = "; memory: " + strings.Join(parts, ", ")
		}
	}

	// OpenCode MCP connectivity: derive per-server state from the service
	// log's own events, never from presence alone. Last event per server
	// wins, so a transport error followed by a successful connect reads ok.
	mcpSummary := "; mcp: absent"
	mcpReports, mcpFound, mcpErr := scanMCPLog(opencodeServiceLog(deps.Getenv))
	switch {
	case mcpErr != nil:
		if !os.IsNotExist(mcpErr) {
			_, _ = fmt.Fprintf(deps.Stdout, "mcp: unknown (%v)\n", mcpErr)
			mcpSummary = "; mcp: unknown"
			rc = 1
		}
		// Log absent: stay "absent", never read as ok.
	case !mcpFound:
		// Log exists but carries no MCP events: also "absent".
	default:
		okMCP, brokenMCP := 0, 0
		for _, rep := range mcpReports {
			if rep.State != "broken" {
				okMCP++
				continue
			}
			brokenMCP++
			detail := rep.Detail
			if utf8.RuneCountInString(detail) > 160 {
				detail = string([]rune(detail)[:160]) + "…"
			}
			_, _ = fmt.Fprintf(deps.Stdout, "mcp broken: %s (%s)\n", rep.Server, orFallback(detail, "transport error"))
		}
		if brokenMCP > 0 {
			mcpSummary = fmt.Sprintf("; mcp: broken (%d)", brokenMCP)
			rc = 1
		} else {
			mcpSummary = fmt.Sprintf("; mcp: ok (%d)", okMCP)
		}
	}

	// Skill frontmatter byte budget: harnesses inject SKILL.md frontmatter on
	// every turn (ADR-0023), so an over-cap block is a recurring tax. Bytes,
	// not tokens — no tokenizer dependency.
	skillSummary := "; skills: absent"
	skillDirs := skillFrontmatterDirs(deps.Getenv)
	if len(skillDirs) > 0 {
		skillReports := checkSkillFrontmatter(skillDirs)
		okSkill, badSkill := 0, 0
		for _, sr := range skillReports {
			switch sr.State {
			case "ok":
				okSkill++
			case "over-cap":
				badSkill++
				_, _ = fmt.Fprintf(deps.Stdout, "skill frontmatter over-cap: %s (%d/%d bytes)\n", sr.Path, sr.ByteCount, sr.MaxBytes)
			default:
				badSkill++
				_, _ = fmt.Fprintf(deps.Stdout, "skill frontmatter broken: %s (%s)\n", sr.Path, sr.Detail)
			}
		}
		if badSkill > 0 {
			skillSummary = fmt.Sprintf("; skills: broken (%d)", badSkill)
			rc = 1
		} else {
			skillSummary = fmt.Sprintf("; skills: ok (%d)", okSkill)
		}
	}

	hookSummary := ""
	hookRes, hookErr := hooks.Check(hooks.Options{Home: deps.Getenv("HOME")})
	if hookErr != nil {
		_, _ = fmt.Fprintf(deps.Stdout, "hooks: unknown (%v)\n", hookErr)
		hookSummary = "; hooks: unknown"
	} else {
		okHooks := 0
		for _, hr := range hookRes {
			switch hr.State {
			case hooks.StateOK:
				okHooks++
			case hooks.StateUnsupported:
				_, _ = fmt.Fprintf(deps.Stdout, "hooks: %s unsupported (%s)\n", hr.Harness, hr.Detail)
			case hooks.StateAbsent:
				_, _ = fmt.Fprintf(deps.Stdout, "hooks: %s absent: %s (run fleet setup)\n", hr.Harness, hr.Detail)
			default:
				_, _ = fmt.Fprintf(deps.Stdout, "hooks: %s broken: %s\n", hr.Harness, hr.Detail)
				rc = 1
			}
		}
		if okHooks > 0 {
			hookSummary = fmt.Sprintf("; hooks: ok (%d)", okHooks)
		}
	}

	limitsPath := config.LimitsFile(deps.Getenv)
	if _, limWarns, lErr := config.LoadLimits(limitsPath); lErr != nil {
		_, _ = fmt.Fprintf(deps.Stdout, "limits: unknown (%v)\n", lErr)
		rc = 1
	} else {
		for _, w := range limWarns {
			_, _ = fmt.Fprintf(deps.Stdout, "limits warning: %s\n", w)
		}
	}
	budgetsPath := config.BudgetsFile(deps.Getenv)
	if _, budWarns, bErr := config.LoadBudgets(budgetsPath); bErr != nil {
		_, _ = fmt.Fprintf(deps.Stdout, "budgets: unknown (%v)\n", bErr)
		rc = 1
	} else {
		for _, w := range budWarns {
			_, _ = fmt.Fprintf(deps.Stdout, "budgets warning: %s\n", w)
		}
	}

	// ADR-0025 §4: the deterministic router resolves a sample lane with zero
	// LLM calls. Four states; never conflates absent with ok.
	routerSummary, routerBroken := doctorRouter(ctx, deps, deps.Stdout)
	if routerBroken {
		rc = 1
	}
	routerLocalSummary, routerLocalBroken := doctorRouterLocal(deps, deps.Stdout)
	if routerLocalBroken {
		rc = 1
	}

	// ADR-0016: respawn storm stops and startup-size holds surfaced from
	// durable state. Absent (no evidence) never reads as ok.
	stormSummary, stormBroken := doctorRespawnStorms(stateDir, deps.Stdout)
	if stormBroken {
		rc = 1
	}
	holdsSummary, holdsBroken := doctorStartupHolds(stateDir, deps.Stdout)
	if holdsBroken {
		rc = 1
	}

	gwsSummary, gwsBroken := doctorGWSAuth(deps, deps.Stdout)
	if gwsBroken {
		rc = 1
	}
	mcpCfgSummary, mcpCfgBroken := doctorMCPConfig(deps, deps.Stdout)
	if mcpCfgBroken {
		rc = 1
	}
	agyAuthSummary, agyAuthBroken := doctorAgyAuth(deps, deps.Stdout)
	if agyAuthBroken {
		rc = 1
	}
	ghAuthSummary, ghAuthBroken := doctorGHAuth(ctx, deps, deps.Stdout)
	if ghAuthBroken {
		rc = 1
	}
	quotaSummary, quotaBroken := doctorQuota(ctx, deps, deps.Stdout)
	if quotaBroken {
		rc = 1
	}
	mergeQueueSummary, mergeQueueBroken := doctorMergeQueue(deps, deps.Stdout)
	if mergeQueueBroken {
		rc = 1
	}
	stationSummary, stationBroken := doctorStationBuildID(ctx, deps, deps.Stdout)
	if stationBroken {
		rc = 1
	}
	hbSummary, hbBroken := doctorServiceHeartbeat(stateDir, time.Now().UTC(), deps.Stdout)
	if hbBroken {
		rc = 1
	}
	spacesSummary, spacesBroken := doctorPinnedSpaces(ctx, deps, deps.Stdout)
	if spacesBroken {
		rc = 1
	}
	pendingSummary, pendingBroken := doctorPending(stateDir, deps.Stdout)
	if pendingBroken {
		rc = 1
	}

	if rc == 0 {
		ver := status.Version
		if ver == "" {
			ver = "?"
		}
		buildID := strings.TrimSpace(BuildID)
		if buildID == "" {
			buildID = "dev"
		}
		_, _ = fmt.Fprintf(deps.Stdout, "fleet: ok (core %s; build_id: %s; harnesses: %s; bridge: %s%s%s%s%s%s%s%s%s%s%s%s%s%s%s%s%s%s%s)\n", ver, buildID, strings.Join(found, " "), bridgeStatus, memSummary, mcpSummary, skillSummary, hookSummary, stormSummary, holdsSummary, gwsSummary, mcpCfgSummary, agyAuthSummary, ghAuthSummary, quotaSummary, mergeQueueSummary, routerSummary, routerLocalSummary, stationSummary, hbSummary, spacesSummary, pendingSummary)
	}
	return rc
}

// doctorStationBuildID compares the CLI binary's BuildID against the running
// station daemon's GET /health build_id (ADR-0027 §3). It separates four
// states:
//   - ok:       station is running and build_id matches CLI BuildID
//   - mismatch: station is running with a different build_id (fails doctor,
//     names `fleet station restart`)
//   - absent:   station is stopped (missing socket or unavailable/stale socket)
//   - unknown:  station omits build_id (older daemon) or returns a health error
//     (fails doctor; omitted build_id names `fleet station restart`)
func doctorStationBuildID(ctx context.Context, deps Deps, out io.Writer) (string, bool) {
	cliBuildID := strings.TrimSpace(BuildID)
	if cliBuildID == "" {
		cliBuildID = "dev"
	}
	sockPath := station.SocketPath(deps.Getenv)
	if _, err := os.Stat(sockPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "; station: absent", false
		}
		_, _ = fmt.Fprintf(out, "station: unknown (stat %s: %v)\n", sockPath, err)
		return "; station: unknown", true
	}
	h, err := station.NewClient(sockPath).Health(ctx)
	if err != nil {
		if errors.Is(err, station.ErrUnavailable) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
			return "; station: absent (stale socket)", false
		}
		_, _ = fmt.Fprintf(out, "station: unknown (%v)\n", err)
		return "; station: unknown", true
	}
	stationBuildID := strings.TrimSpace(h.BuildID)
	if stationBuildID == "" {
		_, _ = fmt.Fprintf(out, "station: unknown (build_id omitted by running station; cli=%s; run fleet station restart)\n", cliBuildID)
		return "; station: unknown", true
	}
	if stationBuildID != cliBuildID {
		_, _ = fmt.Fprintf(out, "station: mismatch (cli build_id=%s, station build_id=%s; run fleet station restart)\n", cliBuildID, stationBuildID)
		return "; station: mismatch", true
	}
	return fmt.Sprintf("; station: ok (build_id %s)", stationBuildID), false
}

// routerStandardLanes are the ADR-0025 §2 lanes the router tier table must
// carry; the doctor router row verifies the table loads all of them.
var routerStandardLanes = []string{"orchestrator", "coder", "mechanic", "reviewer"}

// routerRowState derives the four-state verdict for the doctor router row:
//   - unknown: the config is unparseable (resolution cannot even start)
//   - absent:  the tier table yields NO standard lanes (router package
//     missing/stripped) — absent never reads as ok, but like the
//     other absent rows it does not fail doctor by itself
//   - broken:  the tier table is missing some lanes, or the sample
//     resolution failed (e.g. no harness on PATH)
//   - ok:      the table loads and a sample lane resolves without error
func routerRowState(cfgErr error, missingLanes []string, resolveErr error) (string, bool) {
	switch {
	case cfgErr != nil:
		return "unknown", true
	case len(missingLanes) >= len(routerStandardLanes):
		return "absent", false
	case len(missingLanes) > 0 || resolveErr != nil:
		return "broken", true
	default:
		return "ok", false
	}
}

// doctorRouter verifies the ADR-0025 deterministic router: the lane tier
// table loads and a sample coder lane (plain task, no keyword escalation)
// resolves without error through the same zero-LLM Resolve path the spawn
// commands use. Returns the summary fragment and whether doctor must fail.
// Never prints model ids: they are repo defaults, and the sample probe needs
// no disclosure (leak-guard --tree discipline).
func doctorRouter(ctx context.Context, deps Deps, out io.Writer) (string, bool) {
	cfg, cfgErr := config.Load(config.ConfigFile(deps.Getenv))
	missingLanes := []string{}
	for _, lane := range routerStandardLanes {
		if _, ok := router.LookupLane(lane); !ok {
			missingLanes = append(missingLanes, lane)
		}
	}
	var resolveErr error
	if cfgErr == nil && len(missingLanes) == 0 {
		env := router.Env{Getenv: deps.Getenv, LookPath: deps.LookPath, Config: cfg}
		_, resolveErr = router.Resolve(ctx, router.Request{Lane: "coder", Task: "sample routing probe"}, env)
	}
	summary, broken := routerRowState(cfgErr, missingLanes, resolveErr)
	switch {
	case summary == "unknown":
		_, _ = fmt.Fprintf(out, "router: unknown (%v)\n", cfgErr)
	case summary == "broken" && len(missingLanes) > 0:
		_, _ = fmt.Fprintf(out, "router: broken (tier table missing lanes: %s)\n", strings.Join(missingLanes, " "))
	case summary == "broken":
		_, _ = fmt.Fprintf(out, "router: broken (%v)\n", resolveErr)
	}
	return "; router: " + summary, broken
}

// doctorRespawnStorms summarizes the ADR-0016 item-3 storm state from
// stateDir/storm.json: absent (no latch file), ok (none stopped), or broken
// (one stdout line per stopped lineage naming the clear command). Returns
// the ok-summary fragment and whether the state is broken.
func doctorRespawnStorms(stateDir string, out io.Writer) (string, bool) {
	stormPath := filepath.Join(stateDir, "storm.json")
	if _, err := os.Stat(stormPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "; respawn storms: absent", false
		}
		_, _ = fmt.Fprintf(out, "respawn storms: unknown (%v)\n", err)
		return "; respawn storms: unknown", true
	}
	stopped, err := station.LoadStoppedLineages(stormPath)
	if err != nil {
		_, _ = fmt.Fprintf(out, "respawn storms: unknown (%v)\n", err)
		return "; respawn storms: unknown", true
	}
	if len(stopped) == 0 {
		return "; respawn storms: ok (0)", false
	}
	for _, lin := range stopped {
		_, _ = fmt.Fprintf(out, "respawn storm: %s stopped; run 'fleet cycle --clear %s' to waive\n", lin, lin)
	}
	_, _ = fmt.Fprintf(out, "respawn storms: broken (%d): %s\n", len(stopped), strings.Join(stopped, " "))
	return "; respawn storms: broken", true
}

// doctorStartupHolds summarizes the ADR-0016 item-4 startup_too_big holds
// from the durable stop trace: absent (no trace file), ok (none held), or
// broken (one stdout line per held lineage). Returns the ok-summary fragment
// and whether the state is broken.
func doctorStartupHolds(stateDir string, out io.Writer) (string, bool) {
	if _, err := os.Stat(station.StopsPath(stateDir)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "; startup holds: absent", false
		}
		_, _ = fmt.Fprintf(out, "startup holds: unknown (%v)\n", err)
		return "; startup holds: unknown", true
	}
	stops, err := station.LoadStops(stateDir, station.StopReasonStartupTooBig)
	if err != nil {
		_, _ = fmt.Fprintf(out, "startup holds: unknown (%v)\n", err)
		return "; startup holds: unknown", true
	}
	if len(stops) == 0 {
		return "; startup holds: ok (0)", false
	}
	names := make([]string, 0, len(stops))
	for _, st := range stops {
		names = append(names, st.Lineage)
		_, _ = fmt.Fprintf(out, "startup hold: %s refused with startup_too_big (%s)\n", st.Lineage, dashOr(st.Detail))
	}
	_, _ = fmt.Fprintf(out, "startup holds: broken (%d): %s (raise STARTUP_TOKENS or shrink the handoff)\n", len(stops), strings.Join(names, " "))
	return "; startup holds: broken", true
}

// opencodeServiceLog returns the OpenCode service log path, honoring
// HERDR_OPENCODE_LOG for tests and non-standard installs.
func opencodeServiceLog(getenv func(string) string) string {
	if explicit := getenv("HERDR_OPENCODE_LOG"); explicit != "" {
		return explicit
	}
	base := getenv("XDG_DATA_HOME")
	if base == "" {
		base = filepath.Join(getenv("HOME"), ".local", "share")
	}
	return filepath.Join(base, "opencode", "log", "opencode.log")
}

// mcpServerReport is one MCP server's connectivity state derived from the
// OpenCode service log.
type mcpServerReport struct {
	Server string
	State  string // "ok" or "broken"
	Detail string // last transport-error text; empty for ok servers
}

// scanMCPLog parses an OpenCode service log chronologically and returns, for
// every server named in an `mcp connected` or `mcp transport error` line, the
// state implied by that server's most recent event: connected → ok, transport
// error → broken. found is true when any such line appeared, so callers can
// separate absent (no evidence) from ok. A missing log returns an os.IsNotExist
// error and no evidence.
func scanMCPLog(path string) (reports []mcpServerReport, found bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	state := map[string]mcpServerReport{}
	for _, line := range strings.Split(string(data), "\n") {
		idx := strings.Index(line, `message="mcp connected"`)
		connected := true
		if idx < 0 {
			idx = strings.Index(line, `message="mcp transport error"`)
			connected = false
		}
		if idx < 0 {
			continue
		}
		rest := line[idx:]
		server := logFieldValue(rest, "server")
		if server == "" {
			continue
		}
		found = true
		rep := mcpServerReport{Server: server}
		if connected {
			rep.State = "ok"
		} else {
			rep.State = "broken"
			rep.Detail = logFieldValue(rest, "error")
		}
		// The log is chronological, so the last event per server wins.
		state[server] = rep
	}
	servers := make([]string, 0, len(state))
	for s := range state {
		servers = append(servers, s)
	}
	sort.Strings(servers)
	for _, s := range servers {
		reports = append(reports, state[s])
	}
	return reports, found, nil
}

// logFieldValue extracts `key=value` (quoted or bare, logfmt style) from a log
// fragment, returning "" when the key is absent.
func logFieldValue(s, key string) string {
	idx := strings.Index(s, key+"=")
	if idx < 0 {
		return ""
	}
	rest := s[idx+len(key)+1:]
	if strings.HasPrefix(rest, `"`) {
		end := strings.Index(rest[1:], `"`)
		if end < 0 {
			return rest[1:]
		}
		return rest[1 : 1+end]
	}
	if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
		return rest[:sp]
	}
	return rest
}

// orFallback returns fallback when s is empty.
func orFallback(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// skillFrontmatterMaxBytes caps the YAML frontmatter block of installed
// SKILL.md files. Harnesses inject this frontmatter on every turn (ADR-0023);
// the budget is byte-based, so no tokenizer dependency.
const skillFrontmatterMaxBytes = 3072

// skillFrontmatterDirs lists conventional per-harness skill directories that
// exist on this machine (opencode under XDG config, claude and gemini under
// HOME). Nonexistent directories are omitted; the caller treats an empty list
// as "absent" rather than ok.
func skillFrontmatterDirs(getenv func(string) string) []string {
	home := getenv("HOME")
	var dirs []string
	if base := getenv("XDG_CONFIG_HOME"); base != "" {
		dirs = append(dirs, filepath.Join(base, "opencode", "skills"))
	} else if home != "" {
		dirs = append(dirs, filepath.Join(home, ".config", "opencode", "skills"))
	}
	if home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".claude", "skills"),
			filepath.Join(home, ".gemini", "skills"),
		)
	}
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, dir)
		}
	}
	return out
}

// skillFrontmatterReport is one SKILL.md's frontmatter byte-budget state.
type skillFrontmatterReport struct {
	Path      string
	State     string // "ok", "over-cap", or "broken"
	ByteCount int
	MaxBytes  int
	Detail    string // broken detail; empty otherwise
}

// checkSkillFrontmatter scans each dir's immediate */SKILL.md files and checks
// the frontmatter block against skillFrontmatterMaxBytes. A file whose
// frontmatter is missing or unterminated is broken, never silently ok.
func checkSkillFrontmatter(dirs []string) []skillFrontmatterReport {
	var reports []skillFrontmatterReport
	for _, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, "*", "SKILL.md"))
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, path := range matches {
			data, err := os.ReadFile(path)
			if err != nil {
				reports = append(reports, skillFrontmatterReport{Path: path, State: "broken", Detail: err.Error()})
				continue
			}
			fm, ok := frontmatterBlock(data)
			if !ok {
				reports = append(reports, skillFrontmatterReport{Path: path, State: "broken", Detail: "missing or unterminated YAML frontmatter"})
				continue
			}
			if len(fm) > skillFrontmatterMaxBytes {
				reports = append(reports, skillFrontmatterReport{Path: path, State: "over-cap", ByteCount: len(fm), MaxBytes: skillFrontmatterMaxBytes})
				continue
			}
			reports = append(reports, skillFrontmatterReport{Path: path, State: "ok", ByteCount: len(fm), MaxBytes: skillFrontmatterMaxBytes})
		}
	}
	return reports
}

// frontmatterBlock returns the raw bytes between the leading `---` line and
// the closing `---` line, and true. A file that does not start with a
// frontmatter block, or whose block is never closed, returns false.
func frontmatterBlock(data []byte) ([]byte, bool) {
	lines := strings.Split(string(data), "\n")
	if strings.TrimRight(lines[0], "\r") != "---" {
		return nil, false
	}
	var body []string
	for _, line := range lines[1:] {
		if strings.TrimRight(line, "\r") == "---" {
			return []byte(strings.Join(body, "\n")), true
		}
		body = append(body, line)
	}
	return nil, false
}

func harnessCandidates(cfg *config.Config, getenv func(string) string) []string {
	order := cfg.HarnessOrder()
	if len(order) == 0 {
		if envOrder := strings.Fields(getenv("HERDR_HARNESS_ORDER")); len(envOrder) > 0 {
			order = envOrder
		} else {
			order = config.DefaultHarnessOrder
		}
	}

	candidates := make([]string, 0, len(order)+2)
	seen := map[string]bool{}
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		candidates = append(candidates, name)
	}
	for _, name := range order {
		add(name)
	}
	add(cfg.DefaultHarness())
	add(getenv("HERDR_HARNESS"))
	return candidates
}

func cmdSetup(args []string, deps Deps) int {
	dryRun := false
	hooksOnly := false
	noHooks := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dryRun = true
		case "--hooks-only":
			hooksOnly = true
		case "--no-hooks":
			noHooks = true
		case "-h", "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet setup [--dry-run] [--hooks-only] [--no-hooks]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: setup: unknown option %s\n", arg)
			return 2
		}
	}
	if hooksOnly && noHooks {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: setup: --hooks-only and --no-hooks are mutually exclusive")
		return 2
	}

	if hooksOnly {
		return cmdSetupHooks(dryRun, deps)
	}

	srcDir := findTemplateSource(deps)
	if srcDir == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: setup: templates directory not found (set HERDR_TEMPLATE_SRC)")
		return 1
	}

	dstDir := config.TemplateDir(deps.Getenv)
	if !dryRun {
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: setup: create %s: %v\n", dstDir, err)
			return 1
		}
	}

	matches, err := filepath.Glob(filepath.Join(srcDir, "fleet-*.md"))
	if err != nil || len(matches) == 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: setup: no fleet-*.md templates in %s\n", srcDir)
		return 1
	}
	for _, src := range matches {
		dst := filepath.Join(dstDir, filepath.Base(src))
		if err := linkFile(src, dst, dryRun, deps.Stdout); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: setup: %v\n", err)
			return 1
		}
	}

	if !noHooks {
		return cmdSetupHooks(dryRun, deps)
	}
	return 0
}

// cmdSetupHooks installs the fleet-orchestrator guard hooks into harness
// configs (see internal/hooks). HOME must be set: the installer refuses to
// guess an install location rather than silently touching the wrong machine.
func cmdSetupHooks(dryRun bool, deps Deps) int {
	home := deps.Getenv("HOME")
	if home == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: setup: hooks: HOME is unset; cannot locate harness configs (skipped, reported not silently)")
		return 1
	}
	if err := hooks.Install(hooks.Options{
		Home:   home,
		DryRun: dryRun,
		Stdout: deps.Stdout,
		Stderr: deps.Stderr,
	}); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: setup: %v\n", err)
		return 1
	}
	return 0
}

// cmdHook implements `fleet hook pre-tool --harness NAME`: it reads one
// harness-specific pre-tool payload from stdin, evaluates the
// fleet-orchestrator guard policy, and emits the harness's expected JSON
// verdict on stdout.
func cmdHook(ctx context.Context, args []string, deps Deps) int {
	if len(args) < 1 || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet hook pre-tool --harness agy|claude|gemini|opencode (payload on stdin)")
		return 0
	}
	if args[0] != "pre-tool" {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: hook: unknown subcommand %q (expected pre-tool)\n", args[0])
		return 2
	}

	harness := ""
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--harness":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: hook: %v\n", err)
				return 2
			}
			harness, i = v, next
		case strings.HasPrefix(arg, "--harness="):
			harness = strings.TrimPrefix(arg, "--harness=")
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: hook: unknown option %s\n", arg)
			return 2
		}
	}
	if strings.TrimSpace(harness) == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: hook: --harness is required")
		return 2
	}

	raw, err := hooks.ReadWithDeadline(deps.Stdin, harness)
	if err != nil {
		if errors.Is(err, hooks.ErrHookTimeout) || errors.Is(err, hooks.ErrStdinTooLarge) {
			// ADR-0017: fail open with a context notice instead of hanging the agent.
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: hook: %v (failing open)\n", err)
			_, _ = fmt.Fprintln(deps.Stdout, hooks.FormatOutput(harness, hooks.Decision{Decision: hooks.DecisionAllow}))
			return 0
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: hook: read stdin: %v\n", err)
		return 1
	}
	input, parseErr := hooks.ParseInput(harness, raw)
	if parseErr != nil {
		// Fail closed for orchestrator lanes by feeding an unparseable Input
		// through the normal policy path instead of erroring out (a hook that
		// exits non-zero is treated differently by some harnesses).
		input = hooks.Input{}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: hook: %v\n", parseErr)
	}
	decision := hooks.Evaluate(ctx, input, hooks.PolicyEnv{
		Getenv: deps.Getenv,
		LaneLookup: func(ctx context.Context, termID string) (string, error) {
			term, _, err := deps.Client.Get(ctx, termID)
			if err != nil {
				return "", err
			}
			return term.Labels["fleet.lane"], nil
		},
	})
	_, _ = fmt.Fprintln(deps.Stdout, hooks.FormatOutput(harness, decision))
	return 0
}

func findTemplateSource(deps Deps) string {
	if explicit := deps.Getenv("HERDR_TEMPLATE_SRC"); explicit != "" {
		if isDir(explicit) {
			return explicit
		}
		return ""
	}
	candidates := []string{}
	if cwd, err := deps.Getwd(); err == nil && cwd != "" {
		candidates = append(candidates,
			filepath.Join(cwd, "templates"),
			filepath.Join(cwd, "packages", "fleet", "templates"),
		)
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "..", "templates"),
			filepath.Join(exeDir, "..", "share", "fleet", "templates"),
		)
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != exe {
			resolvedDir := filepath.Dir(resolved)
			candidates = append(candidates,
				filepath.Join(resolvedDir, "..", "templates"),
				filepath.Join(resolvedDir, "..", "share", "fleet", "templates"),
			)
		}
	}
	for _, dir := range candidates {
		if isDir(dir) {
			return dir
		}
	}
	// Fallback when invoked outside the dotfiles repo: if templates were
	// already linked into TemplateDir (e.g. by bin/install-herdr.sh), reuse
	// the symlink target's parent directory. Skip self-links when a template
	// is a regular file inside TemplateDir itself, and fail closed when empty.
	tmplDir := config.TemplateDir(deps.Getenv)
	if matches, err := filepath.Glob(filepath.Join(tmplDir, "fleet-*.md")); err == nil {
		for _, m := range matches {
			if target, err := filepath.EvalSymlinks(m); err == nil {
				targetDir := filepath.Dir(target)
				if isDir(targetDir) && filepath.Clean(targetDir) != filepath.Clean(tmplDir) {
					return targetDir
				}
			}
		}
	}
	return ""
}

func linkFile(src, dst string, dryRun bool, out io.Writer) error {
	if target, err := os.Readlink(dst); err == nil && target == src {
		return nil
	}
	if _, err := os.Lstat(dst); err == nil {
		backup := dst + ".pre-fleet"
		if _, err := os.Lstat(backup); err == nil {
			return fmt.Errorf("refusing to overwrite existing backup %s", backup)
		}
		if dryRun {
			_, _ = fmt.Fprintf(out, "  [dry-run] move %s to %s\n", dst, backup)
		} else if err := os.Rename(dst, backup); err != nil {
			return fmt.Errorf("backup %s: %w", dst, err)
		}
	}
	if dryRun {
		_, _ = fmt.Fprintf(out, "  [dry-run] link %s to %s\n", src, dst)
		return nil
	}
	if err := os.Symlink(src, dst); err != nil {
		return fmt.Errorf("link %s -> %s: %w", dst, src, err)
	}
	_, _ = fmt.Fprintf(out, "  linked template: %s\n", dst)
	return nil
}

type newOptions struct {
	lane           string
	harness        string
	model          string
	briefPath      string
	worklogCtxPath string
	lineage        string
	space          string
	noSpace        bool
	scope          string
	hasScope       bool
	name           string
	tabName        string
	cwd            string
	on             string
	parent         string
	worktree       bool
	outlive        bool
	detached       bool
	labels         []string
	genCap         int
	maxTabs        int
	hasMax         bool
	noQueue        bool
	jsonOut        bool
	taskWords      []string
}

func parseNewArgs(args []string) (newOptions, error) {
	opts := newOptions{
		lane:    defaultLane,
		genCap:  defaultGenCap,
		outlive: true,
		labels:  []string{},
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			opts.taskWords = append([]string{}, args[i+1:]...)
			return opts, nil
		}
		if strings.HasPrefix(arg, "--tab-name=") {
			opts.tabName = strings.TrimPrefix(arg, "--tab-name=")
			continue
		}
		if strings.HasPrefix(arg, "--scope=") {
			opts.scope = strings.TrimPrefix(arg, "--scope=")
			opts.hasScope = true
			continue
		}
		switch arg {
		case "--role", "--lane":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.lane, i = v, next
		case "--harness":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.harness, i = v, next
		case "--model":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.model, i = v, next
		case "--brief":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.briefPath, i = v, next
		case "--worklog-context":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.worklogCtxPath, i = v, next
		case "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.lineage, i = v, next
		case "--space":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.space, i = v, next
		case "--no-space":
			opts.noSpace = true
		case "--scope":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.scope, opts.hasScope, i = v, true, next
		case "--name":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.name, i = v, next
		case "--tab-name":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.tabName, i = v, next
		case "--cwd":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.cwd, i = v, next
		case "--on":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.on, i = v, next
		case "--parent":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.parent, i = v, next
		case "--label":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.labels = append(opts.labels, v)
			i = next
		case "--gen-cap":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return opts, fmt.Errorf("--gen-cap requires a non-negative integer")
			}
			opts.genCap, i = n, next
		case "--max-tabs":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return opts, fmt.Errorf("--max-tabs requires a positive integer")
			}
			opts.maxTabs, opts.hasMax, i = n, true, next
		case "--worktree":
			opts.worktree = true
		case "--outlive":
			opts.outlive = true
		case "--detached":
			opts.detached = true
			opts.outlive = true
		case "--bound", "--die-with-parent":
			opts.outlive = false
		case "--no-queue":
			opts.noQueue = true
		case "--json":
			opts.jsonOut = true
		default:
			return opts, fmt.Errorf("unknown option %s (put task text after --)", arg)
		}
	}
	return opts, nil
}

func cmdNew(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageNew)
	}
	opts, err := parseNewArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
		return 2
	}

	taskBody := strings.TrimSpace(strings.Join(opts.taskWords, " "))
	if opts.briefPath != "" && opts.worklogCtxPath != "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: new: pass either --brief or --worklog-context, not both")
		return 2
	}
	if opts.briefPath != "" {
		b, err := brief.Load(opts.briefPath)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
			return 2
		}
		taskBody = b.Format(taskBody)
	}
	if opts.worklogCtxPath != "" {
		rawCtx, err := os.ReadFile(opts.worklogCtxPath)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: read worklog context %s: %v\n", opts.worklogCtxPath, err)
			return 2
		}
		b, err := brief.FromWorklogJSON(rawCtx)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
			return 2
		}
		taskBody = b.Format(taskBody)
	}
	if taskBody == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: new: empty task (provide --brief FILE, --worklog-context FILE, or TASK after --)")
		return 2
	}

	gen, parentSpace, parentLineage := parentContext(ctx, opts.parent, deps)
	parentScope := parentScopeOf(ctx, opts.parent, deps)
	if opts.detached {
		opts.outlive = true
		gen = 0
		parentSpace = ""
		parentLineage = ""
		parentScope = ""
	}

	if opts.hasScope {
		norm, sErr := config.NormalizeScope(opts.scope)
		if sErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", sErr)
			return 2
		}
		opts.scope = norm
		filtered := opts.labels[:0]
		for _, lbl := range opts.labels {
			if !strings.HasPrefix(lbl, "fleet.scope=") {
				filtered = append(filtered, lbl)
			}
		}
		opts.labels = filtered
	}
	effectiveScope := ""
	if opts.hasScope {
		effectiveScope = opts.scope
	} else if lblScope, ok := labelValue(opts.labels, "fleet.scope"); ok {
		norm, sErr := config.NormalizeScope(lblScope)
		if sErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: invalid fleet.scope label: %v\n", sErr)
			return 2
		}
		effectiveScope = norm
	} else if parentScope != "" {
		norm, sErr := config.NormalizeScope(parentScope)
		if sErr == nil {
			effectiveScope = norm
		}
	}

	limits, limWarns, limErr := config.LoadLimits(config.LimitsFile(deps.Getenv))
	if limErr != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", limErr)
		return 1
	}
	for _, w := range limWarns {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: limits warning: %s\n", w)
	}
	budgets, budWarns, budErr := config.LoadBudgets(config.BudgetsFile(deps.Getenv))
	if budErr != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", budErr)
		return 1
	}
	for _, w := range budWarns {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: budgets warning: %s\n", w)
	}

	if !opts.outlive {
		ownerTarget := strings.TrimSpace(opts.parent)
		if ownerTarget == "" {
			ownerTarget = strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
		}
		if ownerTarget == "" {
			_, _ = fmt.Fprintln(deps.Stderr, "new: refused: --bound/--die-with-parent requires a live owner terminal (--parent or $HC_TERMINAL_ID)")
			return 2
		}
		ownerTerm, _, ownerErr := deps.Client.Get(ctx, ownerTarget)
		if ownerErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "new: refused: owner terminal %s is not resolvable: %v\n", ownerTarget, ownerErr)
			return 3
		}
		if ownerTerm.State != "" && !strings.EqualFold(ownerTerm.State, "live") {
			_, _ = fmt.Fprintf(deps.Stderr, "new: refused: owner terminal %s is not live (state=%s)\n", ownerTarget, ownerTerm.State)
			return 3
		}
		if ownerTerm.Address != "" {
			opts.parent = ownerTerm.Address
		} else {
			opts.parent = ownerTarget
		}
	}
	effectiveGenCap := opts.genCap
	if limits.Depth != nil && *limits.Depth < effectiveGenCap {
		effectiveGenCap = *limits.Depth
	}
	if gen >= effectiveGenCap {
		_, _ = fmt.Fprintf(deps.Stderr, "new: refused: generation %d reached cap %d — children of children stop here\n", gen, effectiveGenCap)
		return 3
	}

	cfg, err := config.Load(config.ConfigFile(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
		return 1
	}
	maxTabs := cfg.MaxTabs()
	if opts.hasMax {
		maxTabs = opts.maxTabs
	}

	liveTerms, err := deps.Client.List(ctx, false)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
		return 1
	}
	liveFleetCount := countFleetTerminals(liveTerms)
	if maxTabs > 0 && liveFleetCount >= maxTabs {
		_, _ = fmt.Fprintf(deps.Stderr, "new: refused: live fleet count reached --max-tabs %d\n", maxTabs)
		return 3
	}
	if limits.Children != nil {
		parentAddr := strings.TrimSpace(opts.parent)
		if parentAddr == "" {
			parentAddr = strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
		}
		childCount := len(liveChildrenOf(ctx, liveTerms, parentAddr, parentLineage, deps))
		if childCount >= *limits.Children {
			bucketKey := parentLineage
			if bucketKey == "" {
				bucketKey = parentAddr
			}
			msg := fmt.Sprintf("new: refused: parent has %d live child(ren), reached limits.toml children cap %d", childCount, *limits.Children)
			return handleSlotLimitRefusal(deps, opts, childrenBucket(bucketKey), "children", msg, effectiveScope, parentLineage, taskBody)
		}
	}
	if opts.on == "" {
		if limits.LocalTabs != nil && liveFleetCount >= *limits.LocalTabs {
			msg := fmt.Sprintf("new: refused: live local fleet tabs %d reached limits.toml local_tabs cap %d", liveFleetCount, *limits.LocalTabs)
			return handleSlotLimitRefusal(deps, opts, localTabsBucket(effectiveScope), "local_tabs", msg, effectiveScope, parentLineage, taskBody)
		}
		if budgets.TotalLocalTabs != nil && liveFleetCount >= *budgets.TotalLocalTabs {
			msg := fmt.Sprintf("new: refused: live local fleet tabs %d reached budgets.toml total_local_tabs cap %d", liveFleetCount, *budgets.TotalLocalTabs)
			return handleSlotLimitRefusal(deps, opts, localTabsBucket(effectiveScope), "total_local_tabs", msg, effectiveScope, parentLineage, taskBody)
		}
		if effectiveScope != "" && len(budgets.Scopes) > 0 {
			for _, prefix := range scopePrefixes(effectiveScope) {
				capVal, ok := budgets.Scopes[prefix]
				if !ok {
					continue
				}
				scopedCount := countFleetInScope(ctx, liveTerms, prefix, deps)
				if scopedCount >= capVal {
					msg := fmt.Sprintf("new: refused: scope %q has %d live local fleet tab(s), reached budgets.toml cap %d", prefix, scopedCount, capVal)
					return handleSlotLimitRefusal(deps, opts, localTabsBucket(prefix), "scope_budget", msg, prefix, parentLineage, taskBody)
				}
			}
		}
	}

	templates, err := deps.Client.Templates(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
		return 1
	}
	installed := map[string]bool{}
	for _, t := range templates {
		installed[t.Name] = true
	}
	lane := opts.lane
	if !installed[lane] {
		if alias, ok := shortLaneAliases[lane]; ok && installed[alias] {
			lane = alias
		}
	}
	if !installed[lane] {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: template %q not installed (hc templates; fleet setup)\n", lane)
		return 2
	}

	shortLane := strings.TrimPrefix(lane, "fleet-")
	nextGen := gen + 1
	if opts.detached {
		nextGen = 0
	}
	cwd := opts.cwd
	wtBase := ""
	treeRoot := ""
	var occupied map[string]bool
	if opts.worktree {
		wtBase = cwd
		if wtBase == "" {
			wtBase, err = deps.Getwd()
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: getwd: %v\n", err)
				return 1
			}
		}
		treeRoot = deps.Getenv("HERDR_FLEET_TREES")
		if treeRoot == "" {
			treeRoot = filepath.Join(deps.Getenv("HOME"), ".worktrees")
		}
		if opts.name == "" {
			occupied = worktree.OccupiedNames(ctx, wtBase, treeRoot)
		}
	}

	name := opts.name
	if name == "" {
		name = nextName(nextGen, shortLane, liveTerms, occupied)
	}
	if !isFleetName(name) {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: custom names must start with %s<gen digit> (e.g. %s%d-task)\n", namePrefix, namePrefix, nextGen)
		return 2
	}

	wtPath := ""
	if opts.worktree {
		wtPath, err = deps.Worktree(ctx, wtBase, treeRoot, name)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
			return 1
		}
		cwd = wtPath
	}

	harness := agent.NormalizeHarness(opts.harness)
	// ADR-0025 §2: consult the deterministic router for the spawn tier when
	// flags left harness/model unset, and carry the resolved model as the
	// fleet.model label the child's agent-exec will honor.
	harness, model := routeSpawn(ctx, lane, taskBody, harness, opts.model, cfg, deps)
	lineage := opts.lineage
	if lineage == "" {
		lineage = name
	}
	// B2 lineage-collision guard: a non-orchestrator spawn whose explicit
	// --lineage collides with a LIVE fleet-orchestrator peer's fleet.lineage
	// is refused. Without this, a worker born onto the orchestrator's lineage
	// key silently re-routes every bridge write and budget mail to the
	// orchestrator's mailbox (incident 2026-12-24). The default lineage
	// (lineage == name) never collides because child names are unique.
	if lane != "fleet-orchestrator" && lineage != "" && lineage != name {
		if collided := lineageCollidesWithLiveOrchestrator(ctx, liveTerms, lineage); collided != "" {
			_, _ = fmt.Fprintf(deps.Stderr,
				"fleet: new: refused: lineage %q is the live orchestrator %s's lineage; "+
					"workers must use their own lineage (default fl<gen>-<role>-<seq>)\n",
				lineage, collided)
			return 2
		}
	}
	lifecycleLabel := "independent"
	if !opts.outlive {
		lifecycleLabel = "bound"
	}
	labels := []string{
		"fleet=1",
		fmt.Sprintf("fleet.gen=%d", nextGen),
		"fleet.lane=" + lane,
		"fleet.lineage=" + lineage,
		"fleet.lifecycle=" + lifecycleLabel,
	}
	if harness != "" {
		labels = append(labels, "fleet.harness="+harness)
	}
	if model != "" {
		labels = append(labels, "fleet.model="+model)
	}
	if wtPath != "" {
		labels = append(labels, "fleet.worktree="+wtPath)
	}
	space := ""
	if !opts.noSpace {
		if opts.space != "" {
			resolved, sErr := hc.ResolveSpace(ctx, deps.Client, opts.space)
			if sErr != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", sErr)
				return 2
			}
			space = resolved
		} else if !hasLabelKey(opts.labels, "herdr.space") {
			space = parentSpace
		}
	}
	if space != "" {
		labels = append(labels, "herdr.space="+space)
	}
	if parentLineage != "" && !hasLabelKey(opts.labels, "fleet.parent_lineage") {
		labels = append(labels, "fleet.parent_lineage="+parentLineage)
	}
	if effectiveScope != "" && !hasLabelKey(opts.labels, "fleet.scope") {
		labels = append(labels, "fleet.scope="+effectiveScope)
	}
	labels = append(labels, opts.labels...)

	taskFull := taskBody + "\n\n" + reportLine
	runOpts := hc.RunOptions{
		Name:          name,
		Cwd:           cwd,
		On:            opts.on,
		OutliveParent: opts.outlive,
		Labels:        labels,
		Template:      lane,
		Task:          taskFull,
	}
	if opts.outlive {
		runOpts.NoParent = true
	} else {
		runOpts.Parent = opts.parent
	}
	term, err := runManagedTemplate(ctx, runOpts, harness, deps)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: %v\n", err)
		return 1
	}
	if term.Address == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: new: hc run returned no terminal address")
		return 1
	}

	sent, ok := finishManagedLaunch(ctx, term, harness, cfg, taskBody, taskFull, deps)
	if !ok {
		_, _ = fmt.Fprintf(deps.Stderr, "new: %s (%s) exited before readiness or task delivery failed; inspect with fleet read %s\n", name, term.Address, term.Address)
		return 4
	}

	if space != "" {
		base := hc.DefaultTabBaseName(lineage, shortLane, name)
		initial := strings.TrimSpace(opts.tabName)
		if initial == "" {
			initial = hc.FormatTabName(base, 1)
		}
		setIfEmpty := func(existing string) string {
			if strings.TrimSpace(existing) != "" {
				return existing
			}
			return initial
		}
		if lane == "fleet-orchestrator" || nextGen == 0 {
			if _, pinErr := hc.PinOrchestratorLeftWithName(ctx, deps.Client, space, term.Address, "", setIfEmpty); pinErr != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: warning: failed to pin %s left in space %s: %v\n", term.Address, space, pinErr)
			}
		} else {
			if _, nameErr := hc.SetTabName(ctx, deps.Client, space, term.Address, setIfEmpty); nameErr != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: new: warning: failed to name tab for %s in space %s: %v\n", term.Address, space, nameErr)
			}
		}
	}

	appendTrackEvent(deps, "new", trackRecord{
		Event:   "start",
		Lineage: lineage,
		Addr:    term.Address,
		Target:  name,
		Lane:    lane,
		Gen:     nextGen,
		Harness: harness,
		Model:   model,
		Parent:  parentLineage,
	})

	if opts.jsonOut {
		rec := struct {
			Address  string `json:"address"`
			Name     string `json:"name"`
			Lane     string `json:"lane"`
			Lineage  string `json:"lineage"`
			Gen      int    `json:"gen"`
			Harness  string `json:"harness"`
			Model    string `json:"model"`
			Worktree string `json:"worktree"`
			TaskSent string `json:"task_sent"`
		}{
			Address:  term.Address,
			Name:     name,
			Lane:     lane,
			Lineage:  lineage,
			Gen:      nextGen,
			Harness:  harness,
			Model:    model,
			Worktree: wtPath,
			TaskSent: sent,
		}
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(rec)
		return 0
	}

	wtSuffix := ""
	if wtPath != "" {
		wtSuffix = " worktree " + wtPath
	}
	_, _ = fmt.Fprintf(deps.Stdout, "spawned %s (%s, gen %d, lane %s)%s\n", name, term.Address, nextGen, lane, wtSuffix)
	return 0
}

func resolveSettleSeconds(harness string, cfg *config.Config, getenv func(string) string) int {
	key := config.HarnessKey(harness)
	if key != "" {
		if raw := getenv("HERDR_FLEET_SETTLE_" + key); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
				return n
			}
		}
	}
	if n, ok := cfg.HarnessSettle(harness); ok {
		return n
	}
	if raw := getenv("HERDR_FLEET_SETTLE"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	return agent.DefaultSettleSeconds(harness)
}

func taskFingerprint(taskBody string) string {
	for _, line := range strings.Split(taskBody, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > 60 {
			return trimmed[:60]
		}
		return trimmed
	}
	return ""
}

func settleAndDeliver(ctx context.Context, addr, harness string, cfg *config.Config, taskBody, taskFull string, deps Deps) (string, bool) {
	settle := resolveSettleSeconds(harness, cfg, deps.Getenv)

	for i := 0; i < settle; i++ {
		deps.Sleep(time.Second)
		term, _, err := deps.Client.Get(ctx, addr)
		if err != nil {
			continue
		}
		if term.FirstMessage != nil && term.FirstMessage.Sent {
			return "auto", true
		}
		if term.State != "live" {
			return "", false
		}
	}

	// Duplicate-send guard: slow-reporting TUIs (e.g. agy) may already have
	// rendered the launch task even while first_message.sent is still false.
	if fp := taskFingerprint(taskBody); fp != "" {
		if screen, err := deps.Client.Read(ctx, addr, 40); err == nil && strings.Contains(screen, fp) {
			return "delivered-unreported", true
		}
	}

	if _, err := deps.Client.Deliver(ctx, addr, taskFull, hc.DeliverOptions{}); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: fallback send to %s failed: %v\n", addr, err)
		return "", false
	}
	return "fallback", true
}

func defaultCommandTabName(argv []string) string {
	if len(argv) == 0 {
		return "cmd"
	}
	bin := filepath.Base(strings.TrimSpace(argv[0]))
	if bin == "" || bin == "." || bin == "/" {
		bin = "cmd"
	}
	second := ""
	for _, tok := range argv[1:] {
		t := strings.TrimSpace(tok)
		if t == "" || strings.HasPrefix(t, "-") {
			continue
		}
		second = t
		break
	}
	if second == "" && len(argv) > 1 {
		second = strings.TrimSpace(argv[1])
	}
	name := bin
	if second != "" {
		name = bin + " " + second
	}
	if len(name) > 32 {
		name = strings.TrimSpace(name[:32])
	}
	return name
}

// DefaultMaxCmdTabs caps concurrent live fleet.kind=cmd tabs spawned by
// `fleet run` to prevent command-tab storms. Override via MAX_CMD_TABS env
// var (non-negative integer; 0 disables the cap).
const (
	DefaultMaxCmdTabs = 16
	EnvMaxCmdTabs     = "MAX_CMD_TABS"
)

func resolveMaxCmdTabs(getenv func(string) string) (int, error) {
	raw := ""
	if getenv != nil {
		raw = strings.TrimSpace(getenv(EnvMaxCmdTabs))
	}
	if raw == "" {
		return DefaultMaxCmdTabs, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer, got %q", EnvMaxCmdTabs, raw)
	}
	return n, nil
}

func countCmdTerminals(terms []hc.Terminal) int {
	n := 0
	for _, term := range terms {
		if term.State != "" && term.State != "live" {
			continue
		}
		if term.Labels["fleet.kind"] == "cmd" {
			n++
		}
	}
	return n
}

func cmdRun(ctx context.Context, args []string, deps Deps) int {
	var (
		tabName string
		name    string
		cwd     string
		space   string
		noSpace bool
		on      string
		labels     []string
		timeoutRaw string
		timeoutSet bool
		jsonOut    bool
		argv       []string
	)
	hasDoubleDash := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			argv = append([]string{}, args[i+1:]...)
			hasDoubleDash = true
			break
		}
		switch {
		case arg == "--tab-name":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			tabName, i = v, next
		case strings.HasPrefix(arg, "--tab-name="):
			tabName = strings.TrimPrefix(arg, "--tab-name=")
		case arg == "--name":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			name, i = v, next
		case strings.HasPrefix(arg, "--name="):
			name = strings.TrimPrefix(arg, "--name=")
		case arg == "--cwd":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			cwd, i = v, next
		case strings.HasPrefix(arg, "--cwd="):
			cwd = strings.TrimPrefix(arg, "--cwd=")
		case arg == "--space":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			space, i = v, next
		case strings.HasPrefix(arg, "--space="):
			space = strings.TrimPrefix(arg, "--space=")
		case arg == "--no-space":
			noSpace = true
		case arg == "--on":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			on, i = v, next
		case strings.HasPrefix(arg, "--on="):
			on = strings.TrimPrefix(arg, "--on=")
		case arg == "--label":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			labels = append(labels, v)
			i = next
		case strings.HasPrefix(arg, "--label="):
			labels = append(labels, strings.TrimPrefix(arg, "--label="))
		case arg == "--timeout":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
				return 2
			}
			timeoutRaw, timeoutSet, i = v, true, next
		case strings.HasPrefix(arg, "--timeout="):
			timeoutRaw = strings.TrimPrefix(arg, "--timeout=")
			timeoutSet = true
		case arg == "--json":
			jsonOut = true
		case arg == "-h", arg == "--help":
			_, _ = fmt.Fprintf(deps.Stdout, "usage: fleet run [--tab-name NAME] [--name NAME] [--cwd DIR] [--space ID | --no-space] [--on MACHINE] [--timeout DUR] [--label K=V] [--json] -- <command...>\n\nEnv:\n  %s=N   Max concurrent live fleet.kind=cmd tabs (default %d; 0 disables)\n", EnvMaxCmdTabs, DefaultMaxCmdTabs)
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: unknown option %s (put command after --)\n", arg)
			return 2
		}
	}
	if !hasDoubleDash || len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: run: usage: fleet run [--tab-name NAME] [--name NAME] [--cwd DIR] [--space ID | --no-space] [--on MACHINE] [--timeout DUR] [--label K=V] [--json] -- <command...>")
		return 2
	}

	var timeoutDur time.Duration
	if timeoutSet {
		d, err := time.ParseDuration(strings.TrimSpace(timeoutRaw))
		if err != nil || d <= 0 {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: --timeout must be a positive duration, got %q\n", timeoutRaw)
			return 2
		}
		timeoutDur = d
	}

	maxCmdTabs, err := resolveMaxCmdTabs(deps.Getenv)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
		return 2
	}
	if maxCmdTabs > 0 {
		if liveTerms, listErr := deps.Client.List(ctx, false); listErr == nil {
			if liveCmd := countCmdTerminals(liveTerms); liveCmd >= maxCmdTabs {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: refused: live fleet.kind=cmd tab count %d reached %s %d (override with %s=N or 0 to disable)\n", liveCmd, EnvMaxCmdTabs, maxCmdTabs, EnvMaxCmdTabs)
				return 3
			}
		}
	}

	_, parentSpace, parentLineage := parentContext(ctx, "", deps)
	resolvedSpace := ""
	if !noSpace {
		if strings.TrimSpace(space) != "" {
			resolvedSpace = strings.TrimSpace(space)
		} else if !hasLabelKey(labels, "herdr.space") {
			resolvedSpace = parentSpace
		}
	}
	resolvedCwd := strings.TrimSpace(cwd)
	if resolvedCwd == "" {
		if wd, err := deps.Getwd(); err == nil {
			resolvedCwd = wd
		}
	}

	// Non-LLM command tabs carry fleet.kind=cmd and MUST NOT carry fleet=1 so
	// they do not count toward LLM --max-tabs or get treated as LLM sessions.
	runLabels := make([]string, 0, len(labels)+4)
	if !hasLabelKey(labels, "fleet.kind") {
		runLabels = append(runLabels, "fleet.kind=cmd")
	}
	if resolvedSpace != "" && !hasLabelKey(labels, "herdr.space") {
		runLabels = append(runLabels, "herdr.space="+resolvedSpace)
	}
	if parentLineage != "" && !hasLabelKey(labels, "fleet.parent_lineage") {
		runLabels = append(runLabels, "fleet.parent_lineage="+parentLineage)
	}
	if timeoutDur > 0 && !hasLabelKey(labels, "fleet.deadline_ms") {
		deadlineMs := time.Now().Add(timeoutDur).UnixMilli()
		runLabels = append(runLabels, "fleet.deadline_ms="+strconv.FormatInt(deadlineMs, 10))
	}
	runLabels = append(runLabels, labels...)

	resolvedTabName := strings.TrimSpace(tabName)
	if resolvedTabName == "" {
		resolvedTabName = defaultCommandTabName(argv)
	}

	term, err := deps.Client.StartCommand(ctx, hc.CommandOptions{
		Name:          strings.TrimSpace(name),
		Cwd:           resolvedCwd,
		On:            strings.TrimSpace(on),
		NoParent:      true,
		OutliveParent: true,
		Labels:        runLabels,
		Argv:          argv,
	})
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: %v\n", err)
		return 1
	}
	if term.Address == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: run: hc run returned no terminal address")
		return 1
	}

	if resolvedSpace != "" {
		if _, nameErr := hc.SetTabName(ctx, deps.Client, resolvedSpace, term.Address, func(string) string { return resolvedTabName }); nameErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: run: warning: failed to name tab for %s in space %s: %v\n", term.Address, resolvedSpace, nameErr)
		}
	}

	cmdStr := strings.Join(argv, " ")
	if jsonOut {
		rec := struct {
			Address string `json:"address"`
			Name    string `json:"name,omitempty"`
			TabName string `json:"tab_name"`
			Command string `json:"command"`
			Cwd     string `json:"cwd,omitempty"`
			Space   string `json:"space,omitempty"`
		}{
			Address: term.Address,
			Name:    term.Name,
			TabName: resolvedTabName,
			Command: cmdStr,
			Cwd:     resolvedCwd,
			Space:   resolvedSpace,
		}
		_ = json.NewEncoder(deps.Stdout).Encode(rec)
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "started %s (%s) tab=%q cmd=%q\n", dashOr(term.Name), term.Address, resolvedTabName, cmdStr)
	return 0
}

func cmdList(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageList)
	}
	includeAll := false
	jsonOut := false
	for _, arg := range args {
		switch arg {
		case "--all":
			includeAll = true
		case "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: ls: unknown option %s\n", arg)
			return 2
		}
	}

	terms, err := deps.Client.List(ctx, includeAll)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: ls: %v\n", err)
		return 1
	}

	type enriched struct {
		hc.Terminal
		FleetLabels   map[string]string `json:"fleet_labels"`
		Lifecycle     string            `json:"lifecycle,omitempty"`
		DieWithParent bool              `json:"die_with_parent,omitempty"`
	}
	fleetTerms := []enriched{}
	for _, t := range terms {
		if !isFleetName(t.Name) {
			continue
		}
		labels := map[string]string{}
		dwp := t.DiesWithParent()
		if detail, _, err := deps.Client.Get(ctx, t.Address); err == nil {
			labels = detail.Labels
			dwp = detail.DiesWithParent()
		}
		fleetTerms = append(fleetTerms, enriched{
			Terminal:      t,
			FleetLabels:   labels,
			Lifecycle:     station.DeriveLifecycle(labels, dwp),
			DieWithParent: dwp,
		})
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(fleetTerms)
		return 0
	}

	spaceNames := map[string]string{}
	if !jsonOut && deps.Client != nil {
		if spaces, sErr := hc.ListSpaces(ctx, deps.Client); sErr == nil {
			for _, sp := range spaces {
				if name := strings.TrimSpace(sp.Name); name != "" {
					spaceNames[sp.ID] = name
				} else if folder := strings.TrimSpace(sp.Folder); folder != "" {
					spaceNames[sp.ID] = filepath.Base(folder)
				}
			}
		}
	}

	tw := tabwriter.NewWriter(deps.Stdout, 0, 0, 2, ' ', 0)
	for _, t := range fleetTerms {
		l := t.FleetLabels
		spaceVal := ""
		if sid := strings.TrimSpace(l["herdr.space"]); sid != "" {
			if name, ok := spaceNames[sid]; ok {
				spaceVal = name
			} else {
				spaceVal = sid
			}
		}
		_, _ = fmt.Fprintf(
			tw,
			"%s%s\t%s\tgen %s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			dashOr(t.Name),
			lifecycleTag(t.Lifecycle),
			dashOr(t.Address),
			dashOr(l["fleet.gen"]),
			dashOr(l["fleet.lane"]),
			dashOr(l["fleet.harness"]),
			dashOr(l["fleet.model"]),
			dashOr(t.State),
			dashOr(spaceVal),
			l["fleet.worktree"],
		)
	}
	_ = tw.Flush()
	return 0
}

func cmdGet(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageGet)
	}
	if len(args) != 1 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: get: usage: fleet get NAME")
		return 2
	}
	_, raw, err := deps.Client.Get(ctx, args[0])
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: get: %v\n", err)
		return 1
	}
	_, _ = deps.Stdout.Write(raw)
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		_, _ = fmt.Fprintln(deps.Stdout)
	}
	return 0
}

func cmdRead(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageRead)
	}
	if len(args) < 1 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: read: usage: fleet read NAME [--lines N]")
		return 2
	}
	target := args[0]
	lines := 0
	for i := 1; i < len(args); i++ {
		if args[i] == "--lines" {
			v, next, err := needValue(args, i, "--lines")
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: read: %v\n", err)
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				_, _ = fmt.Fprintln(deps.Stderr, "fleet: read: --lines requires a positive integer")
				return 2
			}
			lines, i = n, next
			continue
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: read: unknown option %s\n", args[i])
		return 2
	}
	if err := checkCallerScopeReach(ctx, "read", target, deps); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "%v\n", err)
		return 3
	}
	out, err := deps.Client.Read(ctx, target, lines)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: read: %v\n", err)
		return 1
	}
	_, _ = io.WriteString(deps.Stdout, out)
	return 0
}

func cmdSend(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageSend)
	}
	jsonOut := hasJSONFlag(args)
	var (
		waitTurn    bool
		waitTimeout = 30 * time.Second
		rest        []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		switch {
		case arg == "--json":
			jsonOut = true
		case arg == "--wait-turn":
			waitTurn = true
		case arg == "--wait-timeout":
			if i+1 >= len(args) {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: send: --wait-timeout requires a duration", 2)
			}
			i++
			d, err := time.ParseDuration(args[i])
			if err != nil || d <= 0 {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: send: invalid --wait-timeout %q", args[i]), 2)
			}
			waitTimeout = d
		case strings.HasPrefix(arg, "--wait-timeout="):
			raw := strings.TrimPrefix(arg, "--wait-timeout=")
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: send: invalid --wait-timeout %q", raw), 2)
			}
			waitTimeout = d
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) < 2 {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: send: %s", usageSend), 2)
	}
	target := rest[0]
	msg := strings.Join(rest[1:], " ")
	if findings := hooks.CheckSecrets(msg); len(findings) > 0 {
		return emitCmdError(deps, jsonOut, ErrCodeSecretDetected, secretRefusalMessage("send", findings), 3)
	}
	if err := checkCallerScopeReach(ctx, "send", target, deps); err != nil {
		return emitCmdError(deps, jsonOut, ErrCodeScopeDenied, err.Error(), 3)
	}
	res, err := deps.Client.Deliver(ctx, target, msg, hc.DeliverOptions{})
	if err != nil {
		if errors.Is(err, hc.ErrTargetBlocked) || errors.Is(err, hc.ErrNotAnAgent) {
			return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeTargetBlocked), fmt.Sprintf("send: refused: %v", err), 3)
		}
		return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: send: %v", err), 1)
	}
	if waitTurn {
		waitCtx, cancel := context.WithTimeout(ctx, waitTimeout)
		defer cancel()
		if _, err := hc.WaitForTurn(waitCtx, deps.Client, target, res.BaselineTurn, hc.DefaultWaitInterval); err != nil {
			return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: send: wait-turn: %v", err), 1)
		}
	}
	return 0
}

func secretRefusalMessage(cmd string, findings []hooks.SecretFinding) string {
	parts := make([]string, 0, len(findings))
	for _, f := range findings {
		parts = append(parts, f.Detail)
	}
	return fmt.Sprintf("%s: refused: possible secret exposure: %s", cmd, strings.Join(parts, "; "))
}

func printSecretRefusal(w io.Writer, cmd string, findings []hooks.SecretFinding) {
	_, _ = fmt.Fprintln(w, secretRefusalMessage(cmd, findings))
}

func cmdAwait(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageAwait)
	}
	jsonOut := hasJSONFlag(args)
	if len(args) == 0 {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: await: "+usageAwait, 2)
	}
	var (
		prNum, runID, repo string
		thenSend           string
		hasThenSend        bool
		timeoutRaw         string
		hasTimeout         bool
		isGH               bool
		cond               string
		rest               []string
		waitArgs           []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			waitArgs = append(waitArgs, args[i:]...)
			break
		}
		switch {
		case arg == "--json":
			jsonOut = true
		case arg == "--pr":
			v, next, err := needValue(args, i, "--pr")
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: %v", err), 2)
			}
			prNum, i, isGH = v, next, true
		case arg == "--run":
			v, next, err := needValue(args, i, "--run")
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: %v", err), 2)
			}
			runID, i, isGH = v, next, true
		case arg == "--repo":
			v, next, err := needValue(args, i, "--repo")
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: %v", err), 2)
			}
			repo, i = v, next
		case arg == "--then-send":
			v, next, err := needValue(args, i, "--then-send")
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: %v", err), 2)
			}
			thenSend, hasThenSend, i = v, true, next
		case strings.HasPrefix(arg, "--then-send="):
			thenSend = strings.TrimPrefix(arg, "--then-send=")
			hasThenSend = true
		case arg == "--timeout":
			v, next, err := needValue(args, i, "--timeout")
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: %v", err), 2)
			}
			timeoutRaw, hasTimeout, i = v, true, next
		case strings.HasPrefix(arg, "--timeout="):
			timeoutRaw = strings.TrimPrefix(arg, "--timeout=")
			hasTimeout = true
		default:
			waitArgs = append(waitArgs, arg)
			if cond == "" && isAwaitCondition(arg) {
				cond = arg
			} else {
				rest = append(rest, arg)
			}
		}
	}

	if isGH {
		if cond != "" || hasThenSend {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: await: --pr/--run cannot be combined with conditions or --then-send", 2)
		}
		if prNum != "" && runID != "" {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: await: pass either --pr or --run, not both", 2)
		}
		var ghArgs []string
		if prNum != "" {
			ghArgs = []string{"pr", "checks", prNum, "--watch"}
		} else {
			ghArgs = []string{"run", "watch", runID, "--exit-status"}
		}
		if repo != "" {
			ghArgs = append(ghArgs, "--repo", repo)
		}
		bin := "gh"
		execArgs := ghArgs
		if wd, err := deps.Getwd(); err == nil && wd != "" {
			if _, statErr := os.Stat(filepath.Join(wd, ".envrc")); statErr == nil {
				bin = "direnv"
				execArgs = append([]string{"exec", ".", "gh"}, ghArgs...)
			}
		}
		stdout, stderr, code, err := deps.ExecCmd(ctx, bin, execArgs...)
		if len(stdout) > 0 {
			_, _ = deps.Stdout.Write(stdout)
		}
		if len(stderr) > 0 {
			_, _ = deps.Stderr.Write(stderr)
		}
		if err != nil {
			return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: await: %v", err), 1)
		}
		return code
	}

	if cond != "" || hasThenSend {
		if cond == "" {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: await: --then-send requires an idle:<addr> or report:<addr> condition", 2)
		}
		if len(rest) > 0 {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: unexpected arguments: %s", strings.Join(rest, " ")), 2)
		}
		kind, addr, ok := parseAwaitCondition(cond)
		if !ok {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: invalid condition %q", cond), 2)
		}
		if hasThenSend {
			if findings := hooks.CheckSecrets(thenSend); len(findings) > 0 {
				return emitCmdError(deps, jsonOut, ErrCodeSecretDetected, secretRefusalMessage("await", findings), 3)
			}
			if err := checkCallerScopeReach(ctx, "await", addr, deps); err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeScopeDenied, err.Error(), 3)
			}
		}
		timeout := 30 * time.Second
		if hasTimeout {
			d, err := time.ParseDuration(timeoutRaw)
			if err != nil || d <= 0 {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: await: invalid --timeout %q", timeoutRaw), 2)
			}
			timeout = d
		}
		waitCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var summary string
		var err error
		switch kind {
		case "idle":
			summary, err = awaitIdleCondition(waitCtx, deps.Client, addr, hc.DefaultWaitInterval)
		case "report":
			summary, err = awaitReportCondition(waitCtx, deps, addr, hc.DefaultWaitInterval)
		}
		if err != nil {
			return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: await: %s: %v", cond, err), 1)
		}
		if hasThenSend {
			if _, err := deps.Client.Deliver(waitCtx, addr, thenSend, hc.DeliverOptions{}); err != nil {
				if errors.Is(err, hc.ErrTargetBlocked) || errors.Is(err, hc.ErrNotAnAgent) {
					return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeTargetBlocked), fmt.Sprintf("await: then-send: refused: %v", err), 3)
				}
				return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: await: then-send: %v", err), 1)
			}
		}
		if summary != "" {
			_, _ = fmt.Fprintln(deps.Stdout, summary)
		}
		return 0
	}

	if !jsonOut {
		waitArgs = args
	}
	out, err := deps.Client.Wait(ctx, waitArgs...)
	if err != nil {
		return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: await: %v", err), 1)
	}
	_, _ = io.WriteString(deps.Stdout, out)
	return 0
}

func isAwaitCondition(arg string) bool {
	return strings.HasPrefix(arg, "idle:") || strings.HasPrefix(arg, "report:")
}

func parseAwaitCondition(arg string) (kind, addr string, ok bool) {
	for _, prefix := range []string{"idle", "report"} {
		if strings.HasPrefix(arg, prefix+":") {
			target := strings.TrimSpace(strings.TrimPrefix(arg, prefix+":"))
			if target == "" {
				return "", "", false
			}
			return prefix, target, true
		}
	}
	return "", "", false
}

func isSettledAwaitState(state string) bool {
	switch state {
	case "idle", "done", "blocked", "error":
		return true
	default:
		return false
	}
}

func isReportAwaitState(state string) bool {
	switch state {
	case "done", "blocked", "error":
		return true
	default:
		return false
	}
}

// awaitIdleCondition snapshots the target's ADR-0015 baseline turn and waits
// until the turn advances past baseline and the target settles. Stale idle
// reports at or below the baseline turn are skipped.
func awaitIdleCondition(ctx context.Context, getter hc.TerminalGetter, addr string, interval time.Duration) (string, error) {
	if interval <= 0 {
		interval = hc.DefaultWaitInterval
	}
	snap, _, err := getter.Get(ctx, addr)
	if err != nil {
		return "", err
	}
	baseline := hc.BaselineTurn(snap)
	for {
		turn, err := hc.WaitForTurn(ctx, getter, addr, baseline, interval)
		if err != nil {
			return "", err
		}
		cur, _, err := getter.Get(ctx, addr)
		if err != nil {
			return "", err
		}
		state := hc.EffectiveAgentState(cur)
		if isSettledAwaitState(state) {
			return fmt.Sprintf("idle %s state=%s turn=%d baseline=%d", addr, state, turn, baseline), nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

// awaitReportCondition waits mechanically for either a new report message from
// addr's lineage in its parent lineage mailbox or a turn-gated transition of
// addr past its snapshot baseline into done/blocked/error.
func awaitReportCondition(ctx context.Context, deps Deps, addr string, interval time.Duration) (string, error) {
	if interval <= 0 {
		interval = hc.DefaultWaitInterval
	}
	snap, _, err := deps.Client.Get(ctx, addr)
	if err != nil {
		return "", err
	}
	baseline := hc.BaselineTurn(snap)
	parentLin := snap.Labels["fleet.parent_lineage"]
	fromLin := snap.Labels["fleet.lineage"]
	if fromLin == "" {
		fromLin = snap.Name
	}
	if fromLin == "" {
		fromLin = addr
	}
	stateDir := ""
	seenIDs := map[string]bool{}
	if parentLin != "" {
		stateDir = config.StateDir(deps.Getenv)
		if existing, err := mail.Inbox(stateDir, parentLin, false); err == nil {
			for _, m := range existing {
				seenIDs[m.ID] = true
			}
		}
	}

	for {
		if parentLin != "" && stateDir != "" {
			if msgs, err := mail.Inbox(stateDir, parentLin, false); err == nil {
				for _, m := range msgs {
					if seenIDs[m.ID] {
						continue
					}
					if (m.From == fromLin || m.From == addr) && (m.Kind == "done" || m.Kind == "ask" || m.Kind == "status") {
						return fmt.Sprintf("report %s mail=%s kind=%s", addr, m.ID, m.Kind), nil
					}
				}
			}
		}
		cur, _, err := deps.Client.Get(ctx, addr)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", err
		}
		state := hc.EffectiveAgentState(cur)
		if cur.Turn > baseline && isReportAwaitState(state) {
			return fmt.Sprintf("report %s state=%s turn=%d baseline=%d", addr, state, cur.Turn, baseline), nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

type treeNode struct {
	Address       string `json:"address"`
	Name          string `json:"name"`
	Parent        string `json:"parent,omitempty"`
	ParentLineage string `json:"parent_lineage,omitempty"`
	Lineage       string `json:"lineage,omitempty"`
	Gen           string `json:"gen,omitempty"`
	Lane          string `json:"lane,omitempty"`
	Harness       string `json:"harness,omitempty"`
	Lifecycle     string `json:"lifecycle,omitempty"`
	DieWithParent bool   `json:"die_with_parent,omitempty"`
	State         string `json:"state"`
}

func lifecycleTag(lc string) string {
	switch lc {
	case "bound":
		return " [bound]"
	case "legacy-bound":
		return " [legacy-bound]"
	default:
		return ""
	}
}

func cmdTree(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageTree)
	}
	includeAll := false
	jsonOut := false
	for _, arg := range args {
		switch arg {
		case "--all":
			includeAll = true
		case "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: tree: unknown option %s\n", arg)
			return 2
		}
	}

	terms, err := deps.Client.List(ctx, includeAll)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: tree: %v\n", err)
		return 1
	}

	nodes := []treeNode{}
	byAddr := map[string]treeNode{}
	byLineage := map[string]treeNode{}
	children := map[string][]treeNode{}
	for _, t := range terms {
		if !isFleetName(t.Name) {
			continue
		}
		n := treeNode{
			Address: t.Address,
			Name:    t.Name,
			State:   t.State,
		}
		if detail, _, err := deps.Client.Get(ctx, t.Address); err == nil {
			n.Parent = detail.Parent
			n.ParentLineage = detail.Labels["fleet.parent_lineage"]
			n.Lineage = detail.Labels["fleet.lineage"]
			n.Gen = detail.Labels["fleet.gen"]
			n.Lane = detail.Labels["fleet.lane"]
			n.Harness = detail.Labels["fleet.harness"]
			dwp := detail.DiesWithParent()
			n.DieWithParent = dwp
			n.Lifecycle = station.DeriveLifecycle(detail.Labels, dwp)
		}
		nodes = append(nodes, n)
		byAddr[n.Address] = n
		if n.Lineage != "" {
			byLineage[n.Lineage] = n
		}
	}

	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].Name < nodes[j].Name
	})

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(nodes)
		return 0
	}

	roots := []treeNode{}
	for _, n := range nodes {
		if n.ParentLineage != "" {
			if p, ok := byLineage[n.ParentLineage]; ok && p.Address != n.Address {
				children[p.Address] = append(children[p.Address], n)
				continue
			}
		}
		if n.Parent != "" {
			if _, ok := byAddr[n.Parent]; ok {
				children[n.Parent] = append(children[n.Parent], n)
				continue
			}
		}
		roots = append(roots, n)
	}

	var printNode func(n treeNode, depth int)
	printNode = func(n treeNode, depth int) {
		indent := strings.Repeat("  ", depth)
		_, _ = fmt.Fprintf(
			deps.Stdout,
			"%s%s (%s)%s lineage=%s gen=%s lane=%s harness=%s state=%s\n",
			indent,
			dashOr(n.Name),
			dashOr(n.Address),
			lifecycleTag(n.Lifecycle),
			dashOr(n.Lineage),
			dashOr(n.Gen),
			dashOr(n.Lane),
			dashOr(n.Harness),
			dashOr(n.State),
		)
		for _, child := range children[n.Address] {
			printNode(child, depth+1)
		}
	}
	for _, r := range roots {
		printNode(r, 0)
	}
	return 0
}

// respawnCaps assembles the OR-combined telemetry ceilings from config so the
// CLI, `fleet cycle`, and the station all evaluate RESPAWN_TOKENS, RESPAWN_TURNS,
// and RESPAWN_STEPS identically.
func respawnCaps(cfg *config.Config) telemetry.Caps {
	return telemetry.Caps{
		Tokens: cfg.RespawnTokens(),
		Turns:  cfg.RespawnTurns(),
		Steps:  cfg.RespawnSteps(),
	}
}

func cmdTelemetry(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageTelemetry)
	}
	if len(args) < 1 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: telemetry: usage: fleet telemetry NAME [--json]")
		return 2
	}
	target := args[0]
	jsonOut := false
	for _, arg := range args[1:] {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: telemetry: unknown option %s\n", arg)
		return 2
	}

	cfg, err := config.Load(config.ConfigFile(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: telemetry: %v\n", err)
		return 1
	}
	term, _, err := deps.Client.Get(ctx, target)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: telemetry: %v\n", err)
		return 1
	}
	res := telemetry.ProbeTerminal(ctx, deps.Client, term, respawnCaps(cfg), deps.Getenv)
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(res)
		return 0
	}
	tok := "unknown"
	if res.HasTokens {
		tok = strconv.Itoa(res.Tokens)
	}
	turns := "unknown"
	if res.HasTurns {
		turns = strconv.Itoa(res.Turns)
	}
	steps := "unknown"
	if res.HasSteps {
		steps = strconv.Itoa(res.Steps)
	}
	_, _ = fmt.Fprintf(
		deps.Stdout,
		"%s harness=%s state=%s tokens=%s threshold=%d needs_cycle=%t reason=%s turns=%s steps=%s source=%s\n",
		target,
		dashOr(res.Harness),
		res.State,
		tok,
		res.Threshold,
		res.NeedsCycle,
		dashOr(res.Reason),
		turns,
		steps,
		res.Source,
	)
	return 0
}

type cycleOptions struct {
	target              string
	self                bool
	keepOld             bool
	force               bool
	allowBelowThreshold bool
	cascade             bool
	dryRun              bool
	harness             string
	model               string
	briefPath           string
	worklogCtxPath      string
	jsonOut             bool
	help                bool
}

func parseCycleArgs(args []string) (cycleOptions, error) {
	opts := cycleOptions{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-h", "--help":
			opts.help = true
			return opts, nil
		case "--self":
			opts.self = true
		case "--keep-old":
			opts.keepOld = true
		case "--force":
			opts.force = true
		case "--allow-below-threshold":
			opts.allowBelowThreshold = true
		case "--cascade":
			opts.cascade = true
		case "--dry-run":
			opts.dryRun = true
		case "--json":
			opts.jsonOut = true
		case "--harness":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			if strings.TrimSpace(v) == "" {
				return opts, fmt.Errorf("--harness requires a non-empty harness name")
			}
			opts.harness, i = strings.TrimSpace(v), next
		case "--model":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			if strings.TrimSpace(v) == "" {
				return opts, fmt.Errorf("--model requires a non-empty model id")
			}
			opts.model, i = strings.TrimSpace(v), next
		case "--brief":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.briefPath, i = v, next
		case "--worklog-context":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.worklogCtxPath, i = v, next
		default:
			if strings.HasPrefix(arg, "-") {
				return opts, fmt.Errorf("unknown option %s", arg)
			}
			if opts.target != "" {
				return opts, fmt.Errorf("unexpected argument %s", arg)
			}
			opts.target = arg
		}
	}
	if opts.target == "" && !opts.self {
		return opts, fmt.Errorf("usage: fleet cycle [NAME | --self] [--keep-old] [--force] [--allow-below-threshold] [--harness H] [--model M] [--cascade] [--dry-run] [--brief FILE | --worklog-context FILE] [--json]")
	}
	if opts.target != "" && opts.self {
		return opts, fmt.Errorf("pass either NAME or --self, not both")
	}
	if opts.briefPath != "" && opts.worklogCtxPath != "" {
		return opts, fmt.Errorf("pass either --brief or --worklog-context, not both")
	}
	return opts, nil
}

func hasUsableBridgeNote(stateDir, lineageID string) (bool, string) {
	if stateDir == "" || lineageID == "" {
		return false, "no state directory or lineage id"
	}
	note, n, err := bridge.ReadRedacted(stateDir, lineageID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "no bridge note found"
		}
		return false, fmt.Sprintf("bridge note unreadable: %v", err)
	}
	if n == 0 || strings.TrimSpace(note) == "" {
		return false, "bridge note is empty"
	}
	if n > bridge.MaxBytes {
		return false, fmt.Sprintf("bridge note exceeds %d bytes (%d/%d) and was omitted", bridge.MaxBytes, n, bridge.MaxBytes)
	}
	return true, ""
}

const maxCycleHintBytes = 200

func collapseHintWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		return ellipsis[:maxBytes]
	}
	limit := maxBytes - len(ellipsis)
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	if cut == 0 {
		return ellipsis
	}
	return s[:cut] + ellipsis
}

func readLastReportHint(stateDir, lineageID string) string {
	if strings.TrimSpace(stateDir) == "" || strings.TrimSpace(lineageID) == "" {
		return ""
	}
	trackPath := filepath.Join(stateDir, "track.jsonl")
	f, err := os.Open(trackPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	const maxTailBytes = 64 * 1024
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	skipFirst := false
	if info.Size() > maxTailBytes {
		if _, err := f.Seek(info.Size()-maxTailBytes, io.SeekStart); err != nil {
			return ""
		}
		skipFirst = true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTailBytes))
	if err != nil || len(data) == 0 {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if skipFirst && len(lines) > 0 {
		lines = lines[1:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var rec trackRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.Event != "report" || rec.Lineage != lineageID {
			continue
		}
		status := collapseHintWhitespace(rec.Status)
		kind := collapseHintWhitespace(rec.Kind)
		if status != "" && kind != "" && status != kind {
			return fmt.Sprintf("last report: %s (%s)", status, kind)
		}
		if status != "" {
			return "last report: " + status
		}
		if kind != "" {
			return "last report: " + kind
		}
	}
	return ""
}

func recentTaskStatusHint(stateDir, lineageID string, target *hc.Terminal) string {
	var hintParts []string
	seen := make(map[string]bool)
	add := func(raw string) {
		// Redact before normalizing/truncating so a secret cut at the bound
		// cannot leak a partial value.
		cleaned := collapseHintWhitespace(hooks.RedactSecrets(raw))
		if cleaned == "" || seen[cleaned] {
			return
		}
		seen[cleaned] = true
		hintParts = append(hintParts, cleaned)
	}
	if target != nil {
		if target.Status != nil {
			if title := strings.TrimSpace(target.Status.Title); title != "" {
				add("title: " + title)
			}
		}
		if target.Labels != nil {
			if status := strings.TrimSpace(target.Labels["fleet.status"]); status != "" {
				add("status: " + status)
			}
		}
	}
	if last := readLastReportHint(stateDir, lineageID); last != "" {
		add(last)
	}
	if len(hintParts) == 0 {
		return ""
	}
	return truncateUTF8Bytes(strings.Join(hintParts, "; "), maxCycleHintBytes)
}

func buildCycleBrief(ctx context.Context, lineageID, extraBrief, gitDir string, liveChildren []hc.Terminal, unreadMail int, deps Deps) string {
	return buildCycleBriefWithTarget(ctx, lineageID, extraBrief, gitDir, nil, liveChildren, unreadMail, deps)
}

func buildCycleBriefWithTarget(ctx context.Context, lineageID, extraBrief, gitDir string, target *hc.Terminal, liveChildren []hc.Terminal, unreadMail int, deps Deps) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("Continuing lineage %s", lineageID))
	if trimmed := strings.TrimSpace(extraBrief); trimmed != "" {
		parts = append(parts, trimmed)
	}
	stateDir := config.StateDir(deps.Getenv)
	if stateDir != "" && lineageID != "" {
		note, n, err := bridge.ReadRedacted(stateDir, lineageID)
		if err == nil && n > 0 {
			if n <= bridge.MaxBytes {
				parts = append(parts, "## Bridge note\n"+strings.TrimSpace(note))
			} else {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: bridge note for %s exceeds %d bytes (%d/%d); omitted - trim and persist durable context in worklog-memory\n", lineageID, bridge.MaxBytes, n, bridge.MaxBytes)
			}
		}
	}
	if hint := recentTaskStatusHint(stateDir, lineageID, target); hint != "" {
		parts = append(parts, "Recent task/status hint: "+hint)
	}
	if len(liveChildren) > 0 {
		lines := make([]string, 0, len(liveChildren))
		for _, c := range liveChildren {
			lines = append(lines, fmt.Sprintf("- %s (%s, state=%s)", dashOr(c.Name), dashOr(c.Address), dashOr(c.State)))
		}
		parts = append(parts, "## Live children\n"+strings.Join(lines, "\n"))
	}
	if unreadMail > 0 {
		parts = append(parts, fmt.Sprintf("## Unread mail\n%d unread message(s) for lineage %s (run: fleet mail inbox --lineage %s --unread)", unreadMail, lineageID, lineageID))
	}
	if gitDir != "" {
		if out, _, code, err := deps.ExecCmd(ctx, "git", "-C", gitDir, "status", "--short"); err == nil && code == 0 {
			if status := strings.TrimSpace(string(out)); status != "" {
				parts = append(parts, "## Git status\n"+status)
			}
		}
		if out, _, code, err := deps.ExecCmd(ctx, "git", "-C", gitDir, "diff", "--stat"); err == nil && code == 0 {
			if diffStat := strings.TrimSpace(string(out)); diffStat != "" {
				parts = append(parts, "## Git diff --stat\n"+diffStat)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func liveChildrenOf(ctx context.Context, terms []hc.Terminal, parentAddr, parentLineage string, deps Deps) []hc.Terminal {
	if parentAddr == "" && parentLineage == "" {
		return nil
	}
	var children []hc.Terminal
	for _, t := range terms {
		if t.Address != "" && t.Address == parentAddr {
			continue
		}
		detail := t
		if len(detail.Labels) == 0 && detail.Address != "" && isFleetName(detail.Name) {
			if full, _, err := deps.Client.Get(ctx, detail.Address); err == nil {
				if full.Labels != nil {
					detail.Labels = full.Labels
				}
				if detail.Parent == "" {
					detail.Parent = full.Parent
				}
			}
		}
		childParentLin := detail.Labels["fleet.parent_lineage"]
		if childParentLin != "" {
			if parentLineage != "" && childParentLin == parentLineage {
				children = append(children, detail)
			}
			continue
		}
		if parentAddr != "" && detail.Parent == parentAddr {
			children = append(children, detail)
		}
	}
	return children
}

// dieWithParentChildren partitions live die_with_parent:true children into
// intentional bound (fleet.lifecycle=bound) and legacy-bound (unset/other).
func dieWithParentChildren(ctx context.Context, terms []hc.Terminal, targetAddr, excludeAddr string, deps Deps) (bound, legacy []hc.Terminal, err error) {
	if targetAddr == "" {
		return nil, nil, nil
	}
	for _, t := range terms {
		if t.Address == targetAddr || (excludeAddr != "" && t.Address == excludeAddr) {
			continue
		}
		detail := t
		if detail.Parent == "" || (detail.Parent == targetAddr && (detail.DieWithParent == nil || detail.Labels["fleet.lifecycle"] == "")) {
			if detail.Address == "" {
				return nil, nil, fmt.Errorf("cannot verify die_with_parent status for live terminal %s (missing address)", dashOr(detail.Name))
			}
			full, _, getErr := deps.Client.Get(ctx, detail.Address)
			if getErr != nil {
				return nil, nil, fmt.Errorf("cannot verify die_with_parent status for live terminal %s (%s): %w", dashOr(detail.Name), detail.Address, getErr)
			}
			detail = full
		}
		if detail.Parent == targetAddr && detail.DiesWithParent() {
			if station.DeriveLifecycle(detail.Labels, true) == "bound" {
				bound = append(bound, detail)
			} else {
				legacy = append(legacy, detail)
			}
		}
	}
	return bound, legacy, nil
}

func formatTermList(terms []hc.Terminal) string {
	parts := make([]string, 0, len(terms))
	for _, t := range terms {
		if t.Name != "" && t.Address != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", t.Name, t.Address))
		} else if t.Address != "" {
			parts = append(parts, t.Address)
		} else {
			parts = append(parts, t.Name)
		}
	}
	return strings.Join(parts, ", ")
}

func childLineageKey(t hc.Terminal) string {
	if lin := t.Labels["fleet.lineage"]; lin != "" {
		return lin
	}
	if t.Name != "" {
		return t.Name
	}
	return t.Address
}

func notifyLineageMail(ctx context.Context, fromLineage, toLineage, body string, deps Deps) error {
	toLineage = strings.TrimSpace(toLineage)
	if toLineage == "" {
		return nil
	}
	client := station.NewClient(station.SocketPath(deps.Getenv))
	_, err := client.SendMail(ctx, station.SendMailRequest{
		From: fromLineage,
		To:   toLineage,
		Body: body,
	})
	if err == nil {
		return nil
	}
	if !errors.Is(err, station.ErrUnavailable) {
		return err
	}
	cleanID, sanErr := lineage.SanitizeID(toLineage)
	if sanErr != nil {
		return sanErr
	}
	_, appendErr := mail.Append(config.StateDir(deps.Getenv), cleanID, mail.Message{
		From: fromLineage,
		To:   cleanID,
		Body: body,
	})
	return appendErr
}

func nameCollides(name string, terms []hc.Terminal) bool {
	if name == "" {
		return true
	}
	for _, t := range terms {
		if t.Name == name {
			return true
		}
	}
	return false
}

// DefaultFirstReplyTokens is the assumed token size of a replacement
// session's first reply when FIRST_REPLY_TOKENS is unset (ADR-0016 item 4).
const DefaultFirstReplyTokens = 4096

// startupEstimate implements the ADR-0016 item-4 estimator: first-reply
// tokens (FIRST_REPLY_TOKENS, default DefaultFirstReplyTokens) plus handoff
// bytes / 3, compared against the startup line (STARTUP_TOKENS, falling back
// to RESPAWN_TOKENS). Line <= 0 never refuses.
func startupEstimate(cfg *config.Config, handoffBody string) (estimate, firstReply, line int, tooBig bool) {
	line = cfg.RespawnTokens()
	if raw := strings.TrimSpace(cfg.Get("STARTUP_TOKENS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			line = n
		}
	}
	firstReply = DefaultFirstReplyTokens
	if raw := strings.TrimSpace(cfg.Get("FIRST_REPLY_TOKENS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			firstReply = n
		}
	}
	estimate = firstReply + len(handoffBody)/3
	return estimate, firstReply, line, line > 0 && estimate > line
}

func cmdCycle(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageCycle)
	}
	// ADR-0016: --clear TARGET clears a storm-guard stop latch waiver.
	for i := 0; i < len(args); i++ {
		if args[i] == "--clear" {
			v, _, err := needValue(args, i, "--clear")
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
				return 2
			}
			stormPath := filepath.Join(config.StateDir(deps.Getenv), "storm.json")
			g := station.NewStormGuard(station.StormGuardOptions{StatePath: stormPath})
			g.ClearStorm(v)
			_, _ = fmt.Fprintf(deps.Stdout, "storm waiver cleared for %s\n", v)
			return 0
		}
		if strings.HasPrefix(args[i], "--clear=") {
			target := strings.TrimPrefix(args[i], "--clear=")
			if strings.TrimSpace(target) == "" {
				_, _ = fmt.Fprintln(deps.Stderr, "fleet: cycle: --clear requires a non-empty target")
				return 2
			}
			stormPath := filepath.Join(config.StateDir(deps.Getenv), "storm.json")
			g := station.NewStormGuard(station.StormGuardOptions{StatePath: stormPath})
			g.ClearStorm(target)
			_, _ = fmt.Fprintf(deps.Stdout, "storm waiver cleared for %s\n", target)
			return 0
		}
	}
	opts, err := parseCycleArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
		return 2
	}
	if opts.help {
		_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet cycle [NAME | --self] [--keep-old] [--force] [--allow-below-threshold] [--harness H] [--model M] [--dry-run] [--brief FILE | --worklog-context FILE] [--json]")
		return 0
	}

	selfAddr := strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	if opts.self {
		if selfAddr == "" {
			_, _ = fmt.Fprintln(deps.Stderr, "fleet: cycle: --self requires HC_TERMINAL_ID to be set")
			return 2
		}
		opts.target = selfAddr
	}

	var extraBrief string
	if opts.briefPath != "" {
		b, err := brief.Load(opts.briefPath)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
			return 2
		}
		extraBrief = b.Raw
	}
	if opts.worklogCtxPath != "" {
		rawCtx, err := os.ReadFile(opts.worklogCtxPath)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: read worklog context %s: %v\n", opts.worklogCtxPath, err)
			return 2
		}
		b, err := brief.FromWorklogJSON(rawCtx)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
			return 2
		}
		extraBrief = b.Raw
	}

	cfg, err := config.Load(config.ConfigFile(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
		return 1
	}

	term, _, err := deps.Client.Get(ctx, opts.target)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
		return 1
	}

	oldAddr := term.Address
	if oldAddr == "" {
		oldAddr = opts.target
	}
	repName := term.Name
	if repName == "" {
		repName = opts.target
	}
	lane := term.Labels["fleet.lane"]
	if lane == "" {
		lane = term.Template
	}
	if lane == "" {
		lane = defaultLane
	}
	shortLane := strings.TrimPrefix(lane, "fleet-")
	lineageID := term.Labels["fleet.lineage"]
	if lineageID == "" {
		lineageID = repName
	}
	gen := 0
	if n, err := strconv.Atoi(term.Labels["fleet.gen"]); err == nil && n >= 0 {
		gen = n
	}
	sourceHarness := telemetry.InferHarness(term)
	harness := sourceHarness
	model := term.Labels["fleet.model"]
	// ADR-0025 §1: explicit `--harness`/`--model` flags are Level 1 and win
	// over the old terminal's labels; an empty flag value falls through so
	// routeSpawn re-resolves the missing half for the lane (e.g. the quota
	// handback passes an empty model on purpose). When `--harness` switches to
	// a different harness without an explicit `--model`, drop the old
	// terminal's fleet.model so it never carries over stale across harnesses.
	if opts.harness != "" {
		harness = opts.harness
		if opts.model == "" && agent.NormalizeHarness(strings.ToLower(opts.harness)) != agent.NormalizeHarness(strings.ToLower(sourceHarness)) {
			model = ""
		}
	}
	if opts.model != "" {
		model = opts.model
	}
	wtPath := term.Labels["fleet.worktree"]
	space := term.Labels["herdr.space"]
	cwd := term.Cwd
	if cwd == "" {
		cwd = wtPath
	}

	// ADR-0014 §3: bound sub-agents are ephemeral and non-cyclable.
	if station.DeriveLifecycle(term.Labels, term.DiesWithParent()) == "bound" {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"cycle: refused: %s (%s) has fleet.lifecycle=bound and cannot be cycled (use independent lifecycle for cyclable sessions)\n",
			dashOr(term.Name),
			dashOr(oldAddr),
		)
		return 3
	}

	// ADR-0016: refuse targeted cycles on storm-latched lineages unless
	// waived with --clear or overridden with --force.
	stateDir := config.StateDir(deps.Getenv)
	if !opts.force {
		stormPath := filepath.Join(stateDir, "storm.json")
		g := station.NewStormGuard(station.StormGuardOptions{StatePath: stormPath})
		if !g.Allow(lineageID) {
			if err := g.Err(); err != nil {
				_, _ = fmt.Fprintf(
					deps.Stderr,
					"cycle: refused: storm state unreadable for %s (%v; pass --force to override)\n",
					lineageID,
					err,
				)
			} else {
				_, _ = fmt.Fprintf(
					deps.Stderr,
					"cycle: refused: lineage %s is storm-stopped (run 'fleet cycle --clear %s' to waive or pass --force to override)\n",
					lineageID,
					lineageID,
				)
			}
			return 3
		}
	}

	if !opts.force && !isCycleSafeStatus(term) {
		st := cyclePeerStatus(term)
		if st == "" {
			st = "unknown"
		}
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"cycle: refused: %s status is %q (fail-closed: only idle/done may cycle without --force)\n",
			opts.target,
			st,
		)
		return 3
	}

	probeRes := telemetry.ProbeTerminal(ctx, deps.Client, term, respawnCaps(cfg), deps.Getenv)
	// --allow-below-threshold (ADR-0028 / review-plan D4): the quota failover
	// loop is its own trigger, so it may cycle a below-threshold terminal —
	// while the ADR-0010 fail-closed idle-only gate above stays in force.
	// Plain `fleet cycle` (and --force) semantics are unchanged.
	if !opts.force && !opts.allowBelowThreshold && !probeRes.NeedsCycle {
		tok := "unknown"
		if probeRes.HasTokens {
			tok = strconv.Itoa(probeRes.Tokens)
		}
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"cycle: refused: %s does not need cycle (state=%s, tokens=%s, threshold=%d, turns=%d, steps=%d; pass --force to override)\n",
			opts.target,
			probeRes.State,
			tok,
			probeRes.Threshold,
			probeRes.Turns,
			probeRes.Steps,
		)
		return 3
	}

	// ADR-0028 §3: when BUDGET_AWARE_HEURISTIC=enforce, defer cleanly on
	// provider_budget_exhausted:<provider> when current provider is exhausted
	// and no qualifying fallback exists above HandbackThreshold. Default off
	// and shadow modes leave cmdCycle behavior unchanged.
	if !opts.force {
		if budgetMode := quota.ParseBudgetMode(deps.Getenv("BUDGET_AWARE_HEURISTIC")); budgetMode == quota.BudgetModeEnforce {
			if snaps := fetchStationBudgetSnapshots(ctx, deps, budgetMode); len(snaps) > 0 {
				if curHarness := router.NormalizeHarness(harness); curHarness != "" {
					order := cfg.HarnessOrder()
					if envOrder := strings.Fields(deps.Getenv("HERDR_HARNESS_ORDER")); len(envOrder) > 0 {
						order = envOrder
					}
					now := time.Now().UTC()
					decision := quota.EvaluateBudgetSwitchAt(order, curHarness, snaps, budgetMode, now)
					if exhaustedReason, exhausted := quota.BudgetExhaustedReason(decision, snaps, now); exhausted {
						_, _ = fmt.Fprintf(
							deps.Stderr,
							"cycle: deferred: %s (no qualifying fallback above handback threshold; pass --force to override)\n",
							exhaustedReason,
						)
						return 3
					}
				}
			}
		}
	}

	reason := "threshold"
	if !probeRes.NeedsCycle {
		reason = "forced"
		if opts.allowBelowThreshold && !opts.force {
			reason = "below-threshold"
		}
	}

	unreadMail := 0
	if msgs, err := mail.Inbox(stateDir, lineageID, true); err == nil {
		unreadMail = len(msgs)
	}

	var dryRunChildren []hc.Terminal
	needsFleetName := term.Name == "" || repName == oldAddr || !isFleetName(repName)
	if opts.dryRun {
		if list, listErr := deps.Client.List(ctx, false); listErr == nil {
			dryRunChildren = liveChildrenOf(ctx, list, oldAddr, lineageID, deps)
			if needsFleetName || repName == "" || nameCollides(repName, list) {
				repName = nextName(gen, shortLane, list, nil)
			}
		}
	}

	gitDir := cwd
	if gitDir == "" {
		gitDir = wtPath
	}
	handoffBody := buildCycleBriefWithTarget(ctx, lineageID, extraBrief, gitDir, &term, dryRunChildren, unreadMail, deps)

	type cycleRecord struct {
		DryRun     bool             `json:"dry_run,omitempty"`
		OldAddress string           `json:"old_address"`
		NewAddress string           `json:"new_address,omitempty"`
		OldKept    bool             `json:"old_kept,omitempty"`
		Name       string           `json:"name"`
		Lane       string           `json:"lane"`
		Lineage    string           `json:"lineage"`
		Gen        int              `json:"gen"`
		Parent     string           `json:"parent,omitempty"`
		Space      string           `json:"space,omitempty"`
		Harness    string           `json:"harness,omitempty"`
		Model      string           `json:"model,omitempty"`
		Worktree   string           `json:"worktree,omitempty"`
		Cwd        string           `json:"cwd,omitempty"`
		Reason     string           `json:"reason"`
		Telemetry  telemetry.Result `json:"telemetry"`
		TaskSent   string           `json:"task_sent,omitempty"`
		Brief      string           `json:"brief,omitempty"`
	}

	if opts.dryRun {
		keepOld := opts.keepOld
		rec := cycleRecord{
			DryRun:     true,
			OldAddress: oldAddr,
			OldKept:    keepOld,
			Name:       repName,
			Lane:       lane,
			Lineage:    lineageID,
			Gen:        gen,
			Parent:     term.Parent,
			Space:      space,
			Harness:    harness,
			Model:      model,
			Worktree:   wtPath,
			Cwd:        cwd,
			Reason:     reason,
			Telemetry:  probeRes,
			Brief:      handoffBody,
		}
		if opts.jsonOut {
			enc := json.NewEncoder(deps.Stdout)
			_ = enc.Encode(rec)
			return 0
		}
		keptNote := ""
		if keepOld {
			keptNote = " old_kept=true"
		}
		_, _ = fmt.Fprintf(
			deps.Stdout,
			"[dry-run] would cycle %s (%s) lineage=%s gen=%d lane=%s harness=%s model=%s reason=%s cwd=%s%s\n",
			repName,
			oldAddr,
			lineageID,
			gen,
			lane,
			dashOr(harness),
			dashOr(model),
			reason,
			dashOr(cwd),
			keptNote,
		)
		return 0
	}

	unlock, err := lineage.Lock(stateDir, lineageID)
	if err != nil {
		if errors.Is(err, lineage.ErrLocked) {
			_, _ = fmt.Fprintf(deps.Stderr, "cycle: refused: lineage %s is already locked by another respawn\n", lineageID)
			return 3
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
		return 1
	}
	defer unlock()

	liveTerms, err := deps.Client.List(ctx, false)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
		return 1
	}
	retired, _ := lineage.RetiredAddresses(stateDir, lineageID)
	for _, t := range liveTerms {
		if t.Address == oldAddr || (t.Address == "" && t.Name == repName) {
			continue
		}
		if t.Address != "" && retired[t.Address] {
			continue
		}
		otherLin := t.Labels["fleet.lineage"]
		if otherLin == "" && isFleetName(t.Name) {
			if detail, _, err := deps.Client.Get(ctx, t.Address); err == nil {
				otherLin = detail.Labels["fleet.lineage"]
			}
		}
		if otherLin == lineageID {
			_, _ = fmt.Fprintf(
				deps.Stderr,
				"cycle: refused: another live terminal %s (%s) already carries lineage %s\n",
				dashOr(t.Name),
				dashOr(t.Address),
				lineageID,
			)
			return 3
		}
	}

	liveChildren := liveChildrenOf(ctx, liveTerms, oldAddr, lineageID, deps)
	keepOld := opts.keepOld
	parentLineage := term.Labels["fleet.parent_lineage"]

	// Pre-flight cascade-kill guard BEFORE spawning replacement, recording cycle,
	// or sending mail so refusals never leak duplicate live terminals or emit false notices.
	if !keepOld && !opts.cascade {
		boundDeps, legacyDeps, depErr := dieWithParentChildren(ctx, liveTerms, oldAddr, "", deps)
		if depErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "cycle: refused to kill %s: %v (pass --keep-old or --cascade)\n", oldAddr, depErr)
			return 3
		}
		if len(boundDeps) > 0 {
			_, _ = fmt.Fprintf(
				deps.Stderr,
				"cycle: refused to kill %s: live bound children depend on %s: %s (pass --keep-old or --cascade)\n",
				oldAddr,
				oldAddr,
				formatTermList(boundDeps),
			)
			return 3
		}
		if len(legacyDeps) > 0 {
			_, _ = fmt.Fprintf(
				deps.Stderr,
				"cycle: refused to kill %s: live die_with_parent children depend on %s: %s (pass --keep-old or --cascade)\n",
				oldAddr,
				oldAddr,
				formatTermList(legacyDeps),
			)
			return 3
		}
	}

	// F1 (ADR-0016 / ADR-0028): refuse to launch a replacement or retire the
	// predecessor when no usable checkpoint exists (neither a non-empty,
	// within-budget bridge note nor an explicit --brief / --worklog-context),
	// unless --force is passed.
	if !opts.force && strings.TrimSpace(extraBrief) == "" {
		if ok, ckReason := hasUsableBridgeNote(stateDir, lineageID); !ok {
			_, _ = fmt.Fprintf(
				deps.Stderr,
				"cycle: refused: missing bridge checkpoint for lineage %s (%s); write a bridge note with 'fleet ready-to-cycle --note \"...\"', pass --brief FILE, or pass --force to override\n",
				lineageID,
				ckReason,
			)
			return 3
		}
	}

	if needsFleetName || repName == "" || nameCollides(repName, liveTerms) {
		repName = nextName(gen, shortLane, liveTerms, nil)
	}
	handoffBody = buildCycleBriefWithTarget(ctx, lineageID, extraBrief, gitDir, &term, liveChildren, unreadMail, deps)

	// ADR-0025 §2: when the old terminal carried no explicit model, route the
	// replacement's tier from the lane and the handoff text; an explicit
	// fleet.model label keeps winning (routeSpawn returns early).
	harness, model = routeSpawn(ctx, lane, handoffBody, harness, model, cfg, deps)

	// ADR-0016 item 4: startup-size pre-check. After the handoff is written
	// and before the replacement starts, estimate first reply + handoff
	// bytes/3 against the startup line. Over it, stop with startup_too_big
	// immediately - no new tab, no retry loop - with the same treatment as a
	// storm stop: a notice to the parent lineage (else the lineage's own
	// mailbox), a durable hold trace, and a fleet doctor row. A later
	// successful cycle clears the hold.
	if !opts.dryRun {
		estimate, firstReply, startupLine, tooBig := startupEstimate(cfg, handoffBody)
		if tooBig {
			detail := fmt.Sprintf("estimated %d tokens (first reply %d + handoff %d bytes/3) over startup line %d", estimate, firstReply, len(handoffBody), startupLine)
			hadHold := station.HasStop(stateDir, lineageID, station.StopReasonStartupTooBig)
			if err := station.SaveStop(stateDir, station.StopRecord{
				Lineage: lineageID,
				Reason:  station.StopReasonStartupTooBig,
				Detail:  detail,
				At:      time.Now().UTC(),
			}); err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: record startup hold: %v\n", err)
			}
			if !hadHold {
				noticeTo := strings.TrimSpace(parentLineage)
				if noticeTo == "" {
					noticeTo = lineageID
				}
				body := fmt.Sprintf("respawn refused for lineage %s: startup_too_big: %s; shrink the handoff or raise the startup line (STARTUP_TOKENS) and retry 'fleet cycle'", lineageID, detail)
				if _, mailErr := mail.Append(stateDir, noticeTo, mail.Message{
					From: "station",
					To:   noticeTo,
					Kind: "system",
					Body: body,
				}); mailErr != nil {
					_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: startup notice to %s failed: %v\n", noticeTo, mailErr)
				}
			}
			_, _ = fmt.Fprintf(
				deps.Stderr,
				"cycle: refused: startup_too_big: %s; no replacement started\n",
				detail,
			)
			return 3
		}
	}

	if wtPath != "" {
		attached, err := deps.WorktreeAttach(ctx, wtPath)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
			return 1
		}
		wtPath = attached
		if cwd == "" || filepath.Clean(cwd) == attached {
			cwd = attached
		}
	}

	labels := []string{
		"fleet=1",
		fmt.Sprintf("fleet.gen=%d", gen),
		"fleet.lane=" + lane,
		"fleet.lineage=" + lineageID,
	}
	if parentLineage != "" {
		labels = append(labels, "fleet.parent_lineage="+parentLineage)
	}
	if scope := term.Labels["fleet.scope"]; scope != "" {
		labels = append(labels, "fleet.scope="+scope)
	}
	if harness != "" {
		labels = append(labels, "fleet.harness="+harness)
	}
	if model != "" {
		labels = append(labels, "fleet.model="+model)
	}
	if wtPath != "" {
		labels = append(labels, "fleet.worktree="+wtPath)
	}
	if space != "" {
		labels = append(labels, "herdr.space="+space)
	}

	taskFull := handoffBody + "\n\n" + reportLine
	// Two-phase cutover snapshot: capture old terminal state before spawning replacement.
	workProbe := station.NewProcWorkProbe()
	beforeActiveWork := false
	if term.PID > 0 {
		if res, pErr := workProbe.Probe(term.PID); pErr == nil && res == station.WorkRunning {
			beforeActiveWork = true
		}
	}
	beforeBoundChildren := false
	if !keepOld {
		bDeps, lDeps, dErr := dieWithParentChildren(ctx, liveTerms, oldAddr, "", deps)
		beforeBoundChildren = dErr != nil || len(bDeps) > 0 || len(lDeps) > 0
	}
	beforeSnap := station.SnapshotTerminal(term, beforeActiveWork, beforeBoundChildren)

	newTerm, err := runManagedTemplate(ctx, hc.RunOptions{
		Name:          repName,
		Cwd:           cwd,
		NoParent:      true,
		OutliveParent: true,
		Labels:        labels,
		Template:      lane,
		Task:          taskFull,
	}, harness, deps)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: %v\n", err)
		return 1
	}
	if newTerm.Address == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: cycle: hc run returned no terminal address")
		return 1
	}

	sent, ok := finishManagedLaunch(ctx, newTerm, harness, cfg, handoffBody, taskFull, deps)
	if !ok {
		_, _ = fmt.Fprintf(deps.Stderr, "cycle: %s (%s) did not complete task delivery; inspect with fleet read %s\n", repName, newTerm.Address, newTerm.Address)
		return 4
	}

	if !keepOld {
		afterTerm, _, afterErr := deps.Client.Get(ctx, oldAddr)
		if afterErr == nil {
			afterActiveWork := false
			if afterTerm.PID > 0 {
				if res, pErr := workProbe.Probe(afterTerm.PID); pErr == nil && res == station.WorkRunning {
					afterActiveWork = true
				}
			}
			afterBoundChildren := beforeBoundChildren
			if afterTerms, lErr := deps.Client.List(ctx, false); lErr == nil {
				bDeps, lDeps, dErr := dieWithParentChildren(ctx, afterTerms, oldAddr, "", deps)
				afterBoundChildren = dErr != nil || len(bDeps) > 0 || len(lDeps) > 0
			}
			afterSnap := station.SnapshotTerminal(afterTerm, afterActiveWork, afterBoundChildren)
			if driftErr := station.VerifyCutoverUnchanged(beforeSnap, afterSnap); driftErr != nil {
				_ = deps.Client.Kill(ctx, newTerm.Address)
				_ = deps.Client.Remove(ctx, newTerm.Address)
				_, _ = fmt.Fprintf(deps.Stderr, "%v (rolled back replacement %s)\n", driftErr, newTerm.Address)
				return 3
			}
		}
	}

	if space != "" {
		priorEntries, _ := lineage.ReadHistory(stateDir, lineageID)
		cycleSeq := len(priorEntries) + 2
		fallbackBase := hc.DefaultTabBaseName(lineageID, shortLane, repName)
		nameFn := func(existing string) string {
			return hc.NextCycleTabName(existing, fallbackBase, cycleSeq)
		}
		if gen == 0 || lane == "fleet-orchestrator" {
			if _, pinErr := hc.PinOrchestratorLeftWithName(ctx, deps.Client, space, newTerm.Address, oldAddr, nameFn); pinErr != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: failed to pin %s left in space %s: %v\n", newTerm.Address, space, pinErr)
			}
		} else {
			if _, repErr := hc.ReplaceTabInPlaceWithName(ctx, deps.Client, space, newTerm.Address, oldAddr, nameFn); repErr != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: failed to replace %s with %s in space %s: %v\n", oldAddr, newTerm.Address, space, repErr)
			}
		}
	}

	entry := lineage.CycleEntry{
		OldAddress: oldAddr,
		NewAddress: newTerm.Address,
		Reason:     reason,
		Tokens:     probeRes.Tokens,
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Worktree:   wtPath,
	}
	if err := lineage.RecordCycle(stateDir, lineageID, entry); err != nil {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"fleet: cycle: %v (warning: replacement %s (%s) IS already live; retrying will hit duplicate-lineage refusal unless handled)\n",
			err,
			repName,
			newTerm.Address,
		)
		return 1
	}
	// ADR-0016 item 4: a successful cycle proves the startup fits, so clear
	// any startup_too_big hold for this lineage.
	if err := station.ClearStop(stateDir, lineageID, station.StopReasonStartupTooBig); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: clear startup hold: %v\n", err)
	}

	for _, child := range liveChildren {
		toLin := childLineageKey(child)
		msg := fmt.Sprintf("parent lineage %s cycled: %s -> %s", lineageID, oldAddr, newTerm.Address)
		if mailErr := notifyLineageMail(ctx, lineageID, toLin, msg, deps); mailErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: failed to notify child %s: %v\n", toLin, mailErr)
		}
	}
	if gen > 0 && parentLineage != "" {
		msg := fmt.Sprintf("child lineage %s cycled: %s -> %s", lineageID, oldAddr, newTerm.Address)
		if mailErr := notifyLineageMail(ctx, lineageID, parentLineage, msg, deps); mailErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: warning: failed to notify parent %s: %v\n", parentLineage, mailErr)
		}
	}

	if opts.jsonOut {
		rec := cycleRecord{
			OldAddress: oldAddr,
			NewAddress: newTerm.Address,
			OldKept:    keepOld,
			Name:       repName,
			Lane:       lane,
			Lineage:    lineageID,
			Gen:        gen,
			Parent:     term.Parent,
			Space:      space,
			Harness:    harness,
			Model:      model,
			Worktree:   wtPath,
			Cwd:        cwd,
			Reason:     reason,
			Telemetry:  probeRes,
			TaskSent:   sent,
		}
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(rec)
	} else {
		keptSuffix := ""
		if keepOld {
			keptSuffix = ", old kept"
		}
		_, _ = fmt.Fprintf(
			deps.Stdout,
			"cycled %s (%s -> %s, gen %d, lineage %s%s)\n",
			repName,
			oldAddr,
			newTerm.Address,
			gen,
			lineageID,
			keptSuffix,
		)
	}

	if !keepOld {
		if err := deps.Client.Kill(ctx, oldAddr); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: kill %s: %v\n", oldAddr, err)
			return 1
		}
		if err := deps.Client.Remove(ctx, oldAddr); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: cycle: rm %s: %v\n", oldAddr, err)
			return 1
		}
	}
	return 0
}

func cmdStop(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageStop)
	}
	if len(args) != 1 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: stop: usage: fleet stop NAME")
		return 2
	}
	if err := deps.Client.Interrupt(ctx, args[0]); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: stop: %v\n", err)
		return 1
	}
	return 0
}

type trackRecord struct {
	TS      string `json:"ts"`
	Event   string `json:"event"`
	Lineage string `json:"lineage,omitempty"`
	Addr    string `json:"addr,omitempty"`
	Target  string `json:"target,omitempty"`
	Lane    string `json:"lane,omitempty"`
	Gen     int    `json:"gen,omitempty"`
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Status  string `json:"status,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

// appendTrackEvent appends one ADR-0019 §3 lifecycle event to track.jsonl.
// Writes are best-effort/non-fatal and secret-guarded with RedactSecrets and
// CheckSecrets so no credential material is ever persisted to the log.
func appendTrackEvent(deps Deps, warnCmd string, rec trackRecord) {
	stateDir := config.StateDir(deps.Getenv)
	if strings.TrimSpace(stateDir) == "" || !filepath.IsAbs(stateDir) {
		return
	}
	if rec.TS == "" {
		rec.TS = time.Now().UTC().Format(time.RFC3339)
	}
	rec.Lineage = hooks.RedactSecrets(rec.Lineage)
	rec.Addr = hooks.RedactSecrets(rec.Addr)
	rec.Target = hooks.RedactSecrets(rec.Target)
	rec.Lane = hooks.RedactSecrets(rec.Lane)
	rec.Harness = hooks.RedactSecrets(rec.Harness)
	rec.Model = hooks.RedactSecrets(rec.Model)
	rec.Parent = hooks.RedactSecrets(rec.Parent)
	rec.Status = hooks.RedactSecrets(rec.Status)
	rec.Kind = hooks.RedactSecrets(rec.Kind)
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if findings := hooks.CheckSecrets(string(line)); len(findings) > 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: %s: warning: track event refused by secret guard\n", warnCmd)
		return
	}
	trackPath := filepath.Join(stateDir, "track.jsonl")
	if err := sweep.AppendTrack(trackPath, line); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: %s: warning: append track: %v\n", warnCmd, err)
	}
}

func describeTerminalCommand(t hc.Terminal) string {
	if t.Foreground != nil {
		if len(t.Foreground.Argv) > 0 {
			return strings.Join(t.Foreground.Argv, " ")
		}
		if name := strings.TrimSpace(t.Foreground.Name); name != "" {
			return name
		}
	}
	if agent := strings.TrimSpace(t.Agent); agent != "" {
		return agent
	}
	if tmpl := strings.TrimSpace(t.Template); tmpl != "" {
		return tmpl
	}
	if t.Status != nil {
		if app := strings.TrimSpace(t.Status.App); app != "" {
			return app
		}
	}
	return "unknown command"
}

func isFleetOwnedLabels(labels map[string]string) bool {
	return labels["fleet"] == "1" || labels["fleet.kind"] == "cmd"
}

func isLiveTerminalState(state string) bool {
	return state == "live" || state == ""
}

type closeTargetResult struct {
	Target   string   `json:"target"`
	Address  string   `json:"address,omitempty"`
	Name     string   `json:"name,omitempty"`
	State    string   `json:"state,omitempty"`
	Action   string   `json:"action"` // closed, would_close, skipped, refused, error
	Reason   string   `json:"reason,omitempty"`
	Command  string   `json:"command,omitempty"`
	Children []string `json:"children,omitempty"`
	Error    string   `json:"error,omitempty"`
}

type closeBulkSummary struct {
	Matched int `json:"matched"`
	Closed  int `json:"closed"`
	Planned int `json:"planned,omitempty"`
	Skipped int `json:"skipped"`
	Refused int `json:"refused"`
	Errors  int `json:"errors"`
}

type closeBulkReport struct {
	State   string              `json:"state"`
	DryRun  bool                `json:"dry_run"`
	Force   bool                `json:"force"`
	Results []closeTargetResult `json:"results"`
	Summary closeBulkSummary    `json:"summary"`
}

func closeByState(ctx context.Context, wantState string, cascade, force, dryRun, jsonOut bool, deps Deps) int {
	selfAddr := strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	allTerms, listErr := deps.Client.List(ctx, true)
	if listErr != nil {
		if jsonOut {
			_ = WriteJSONError(deps.Stdout, ErrCodeInternal, fmt.Sprintf("list terminals: %v", listErr))
			return ExitError
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: close: list terminals: %v\n", listErr)
		return ExitError
	}

	liveTerms := make([]hc.Terminal, 0, len(allTerms))
	for _, t := range allTerms {
		if isLiveTerminalState(t.State) {
			liveTerms = append(liveTerms, t)
		}
	}

	report := closeBulkReport{
		State:   wantState,
		DryRun:  dryRun,
		Force:   force,
		Results: []closeTargetResult{},
	}
	stateDir := config.StateDir(deps.Getenv)

	for _, t := range allTerms {
		if t.State != wantState {
			continue
		}
		target := t.Address
		if target == "" {
			target = t.Name
		}
		if target == "" {
			continue
		}
		res := closeTargetResult{
			Target:  target,
			Address: t.Address,
			Name:    t.Name,
			State:   t.State,
		}
		report.Summary.Matched++

		// ADR-0015 §4: never close the calling terminal.
		if selfAddr != "" && t.Address == selfAddr {
			res.Action = "skipped"
			res.Reason = "calling terminal"
			report.Summary.Skipped++
			report.Results = append(report.Results, res)
			continue
		}

		detail, _, getErr := deps.Client.Get(ctx, target)
		if getErr != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("cannot inspect %s: %v", target, getErr)
			report.Summary.Errors++
			report.Results = append(report.Results, res)
			continue
		}
		if detail.Address != "" {
			res.Address = detail.Address
		}
		if detail.Name != "" {
			res.Name = detail.Name
		}
		if selfAddr != "" && res.Address == selfAddr {
			res.Action = "skipped"
			res.Reason = "calling terminal"
			report.Summary.Skipped++
			report.Results = append(report.Results, res)
			continue
		}

		targetAddr := res.Address
		if targetAddr == "" {
			targetAddr = target
		}
		targetLineage := detail.Labels["fleet.lineage"]
		if targetLineage == "" {
			targetLineage = detail.Name
		}

		// ADR-0015 §4: refuse closing non-fleet terminals unless --force is passed.
		if !force && !isFleetOwnedLabels(detail.Labels) {
			res.Action = "refused"
			res.Reason = "not fleet-owned (missing fleet=1 or fleet.kind=cmd label)"
			res.Command = describeTerminalCommand(detail)
			report.Summary.Refused++
			report.Results = append(report.Results, res)
			continue
		}

		if !cascade {
			children := liveChildrenOf(ctx, liveTerms, targetAddr, targetLineage, deps)
			if len(children) > 0 {
				res.Action = "skipped"
				res.Reason = "has live children"
				res.Children = make([]string, 0, len(children))
				for _, ch := range children {
					if ch.Name != "" && ch.Address != "" {
						res.Children = append(res.Children, fmt.Sprintf("%s (%s)", ch.Name, ch.Address))
					} else if ch.Address != "" {
						res.Children = append(res.Children, ch.Address)
					} else {
						res.Children = append(res.Children, ch.Name)
					}
				}
				report.Summary.Skipped++
				report.Results = append(report.Results, res)
				continue
			}
		}

		if dryRun {
			res.Action = "would_close"
			report.Summary.Planned++
			report.Results = append(report.Results, res)
			continue
		}

		if err := deps.Client.Kill(ctx, target); err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("kill: %v", err)
			report.Summary.Errors++
			report.Results = append(report.Results, res)
			continue
		}
		if err := deps.Client.Remove(ctx, target); err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("remove: %v", err)
			report.Summary.Errors++
			report.Results = append(report.Results, res)
			continue
		}
		if station.DeriveLifecycle(detail.Labels, detail.DiesWithParent()) == "bound" && targetLineage != "" {
			_ = mail.Remove(stateDir, targetLineage)
		}
		appendTrackEvent(deps, "close", trackRecord{
			Event:   "end",
			Lineage: targetLineage,
			Addr:    targetAddr,
			Target:  target,
		})
		res.Action = "closed"
		report.Summary.Closed++
		report.Results = append(report.Results, res)
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		if len(report.Results) == 0 {
			_, _ = fmt.Fprintf(deps.Stdout, "close: no terminals matching state=%s\n", wantState)
		} else {
			for _, r := range report.Results {
				label := r.Target
				if r.Address != "" && r.Name != "" {
					label = fmt.Sprintf("%s (%s)", r.Address, r.Name)
				} else if r.Address != "" {
					label = r.Address
				} else if r.Name != "" {
					label = r.Name
				}
				switch r.Action {
				case "closed":
					_, _ = fmt.Fprintf(deps.Stdout, "closed %s\n", label)
				case "would_close":
					_, _ = fmt.Fprintf(deps.Stdout, "would close %s\n", label)
				case "refused":
					_, _ = fmt.Fprintf(deps.Stdout, "refused %s: %s; running: %s (pass --force to close it)\n", label, r.Reason, r.Command)
				case "skipped":
					if len(r.Children) > 0 {
						_, _ = fmt.Fprintf(deps.Stdout, "skipped %s: %s: %s\n", label, r.Reason, strings.Join(r.Children, ", "))
					} else {
						_, _ = fmt.Fprintf(deps.Stdout, "skipped %s: %s\n", label, r.Reason)
					}
				case "error":
					_, _ = fmt.Fprintf(deps.Stdout, "error %s: %s\n", label, r.Error)
				}
			}
			if dryRun {
				_, _ = fmt.Fprintf(deps.Stdout, "summary: matched=%d planned=%d skipped=%d refused=%d errors=%d\n",
					report.Summary.Matched, report.Summary.Planned, report.Summary.Skipped, report.Summary.Refused, report.Summary.Errors)
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "summary: matched=%d closed=%d skipped=%d refused=%d errors=%d\n",
					report.Summary.Matched, report.Summary.Closed, report.Summary.Skipped, report.Summary.Refused, report.Summary.Errors)
			}
		}
	}

	if report.Summary.Errors > 0 {
		return ExitError
	}
	return ExitOK
}

func cmdClose(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageClose)
	}
	cascade := false
	force := false
	dryRun := false
	jsonOut := hasJSONFlag(args)
	stateFilter := ""
	stateSet := false
	pos := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--cascade":
			cascade = true
		case arg == "--force":
			force = true
		case arg == "--dry-run":
			dryRun = true
		case arg == "--json":
			jsonOut = true
		case arg == "--state":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: close: %v", err), 2)
			}
			if stateSet {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: close: --state may only be specified once", 2)
			}
			stateFilter, stateSet, i = v, true, next
		case strings.HasPrefix(arg, "--state="):
			if stateSet {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: close: --state may only be specified once", 2)
			}
			stateFilter = strings.TrimPrefix(arg, "--state=")
			stateSet = true
		case strings.HasPrefix(arg, "-"):
			return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: close: unknown option %s", arg), 2)
		default:
			pos = append(pos, arg)
		}
	}
	if stateSet {
		if strings.TrimSpace(stateFilter) == "" {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: close: --state requires a non-empty state value", 2)
		}
		if len(pos) > 0 {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: close: --state cannot be combined with a target name", 2)
		}
		return closeByState(ctx, stateFilter, cascade, force, dryRun, jsonOut, deps)
	}
	if dryRun {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: close: --dry-run and --json are only supported with --state", 2)
	}
	if len(pos) != 1 {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: close: %s", usageClose), 2)
	}
	target := pos[0]
	targetAddr := target
	targetLineage := ""
	detail, _, getErr := deps.Client.Get(ctx, target)
	if getErr != nil {
		if !cascade {
			return emitCmdError(deps, jsonOut, errorCodeOrDefault(getErr, ErrCodeTargetBlocked), fmt.Sprintf("close: refused: cannot inspect %s to verify die_with_parent dependents: %v (pass --cascade to override)", target, getErr), 3)
		}
	} else {
		if detail.Address != "" {
			targetAddr = detail.Address
		}
		targetLineage = detail.Labels["fleet.lineage"]
		if targetLineage == "" {
			targetLineage = detail.Name
		}
		// ADR-0015 §4: refuse closing non-fleet terminals unless --force is passed.
		// Non-LLM command tabs spawned by `fleet run` carry fleet.kind=cmd instead of fleet=1.
		if !force && !isFleetOwnedLabels(detail.Labels) {
			return emitCmdError(
				deps,
				jsonOut,
				ErrCodeTargetBlocked,
				fmt.Sprintf(
					"close: refused: %s is not fleet-owned (missing fleet=1 or fleet.kind=cmd label); running: %s (pass --force to close it)",
					targetAddr,
					describeTerminalCommand(detail),
				),
				3,
			)
		}
	}
	liveTerms, listErr := deps.Client.List(ctx, false)
	var boundChildren []hc.Terminal
	if listErr != nil {
		if !cascade {
			return emitCmdError(deps, jsonOut, errorCodeOrDefault(listErr, ErrCodeTargetBlocked), fmt.Sprintf("close: refused: cannot list live terminals to verify die_with_parent dependents of %s: %v (pass --cascade to override)", targetAddr, listErr), 3)
		}
	} else {
		boundDeps, legacyDeps, depErr := dieWithParentChildren(ctx, liveTerms, targetAddr, "", deps)
		if !cascade {
			if depErr != nil {
				return emitCmdError(deps, jsonOut, errorCodeOrDefault(depErr, ErrCodeTargetBlocked), fmt.Sprintf("close: refused: %v (pass --cascade to override)", depErr), 3)
			}
			if len(legacyDeps) > 0 {
				return emitCmdError(
					deps,
					jsonOut,
					ErrCodeTargetBlocked,
					fmt.Sprintf(
						"close: refused: %s has live die_with_parent children: %s (pass --cascade to terminate them too)",
						targetAddr,
						formatTermList(legacyDeps),
					),
					3,
				)
			}
		}
		boundChildren = boundDeps
		boundByAddr := map[string]bool{}
		for _, bc := range boundChildren {
			boundByAddr[bc.Address] = true
		}
		if len(boundChildren) > 0 {
			_, _ = fmt.Fprintf(deps.Stderr, "close: tearing down bound children of %s: %s\n", targetAddr, formatTermList(boundChildren))
		}
		fromLin := targetLineage
		if fromLin == "" {
			fromLin = targetAddr
		}
		for _, child := range liveChildrenOf(ctx, liveTerms, targetAddr, targetLineage, deps) {
			if boundByAddr[child.Address] || station.DeriveLifecycle(child.Labels, child.DiesWithParent()) == "bound" {
				// ADR-0014 §2: skip closure mail to bound children being torn down with their owner.
				continue
			}
			toLin := childLineageKey(child)
			msg := fmt.Sprintf("parent lineage %s (%s) closed", fromLin, targetAddr)
			if mailErr := notifyLineageMail(ctx, fromLin, toLin, msg, deps); mailErr != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: close: warning: failed to notify child %s: %v\n", toLin, mailErr)
			}
		}
	}
	if err := deps.Client.Kill(ctx, target); err != nil {
		return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: close: %v", err), 1)
	}
	if err := deps.Client.Remove(ctx, target); err != nil {
		return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: close: %v", err), 1)
	}
	// ADR-0014 §4: prune ephemeral mailboxes of closed bound sessions.
	stateDir := config.StateDir(deps.Getenv)
	if getErr == nil && station.DeriveLifecycle(detail.Labels, detail.DiesWithParent()) == "bound" && targetLineage != "" {
		_ = mail.Remove(stateDir, targetLineage)
	}
	for _, bc := range boundChildren {
		if lin := childLineageKey(bc); lin != "" {
			_ = mail.Remove(stateDir, lin)
		}
	}
	// ADR-0019 §3: best-effort lifecycle log append on close.
	appendTrackEvent(deps, "close", trackRecord{
		Event:   "end",
		Lineage: targetLineage,
		Addr:    targetAddr,
		Target:  target,
	})
	return 0
}

func cmdReport(ctx context.Context, args []string, deps Deps) int {
	const usage = "fleet: report: usage: fleet report [progress|blocked|done|failed] MSG... | --file PATH|-"
	jsonOut := hasJSONFlag(args)
	filePath := ""
	fileSet := false
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		switch {
		case arg == "--json":
			jsonOut = true
		case arg == "--file":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: report: %v", err), 2)
			}
			if fileSet {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: report: --file may only be specified once", 2)
			}
			filePath, fileSet, i = v, true, next
		case strings.HasPrefix(arg, "--file="):
			if fileSet {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: report: --file may only be specified once", 2)
			}
			filePath = strings.TrimPrefix(arg, "--file=")
			fileSet = true
		case arg == "-h" || arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet report [progress|blocked|done|failed] MSG... | --file PATH|-")
			return 0
		default:
			pos = append(pos, arg)
		}
	}

	if fileSet && len(pos) > 0 {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: report: --file and positional message arguments cannot be combined", 2)
	}
	if !fileSet && len(pos) == 0 {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, usage, 2)
	}

	msgKind := "status"
	reportVerb := ""
	var msgBody string
	if fileSet {
		if strings.TrimSpace(filePath) == "" {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: report: --file requires a path or '-' for stdin", 2)
		}
		var raw []byte
		var err error
		if filePath == "-" {
			raw, err = io.ReadAll(io.LimitReader(deps.Stdin, 1<<20))
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeInternal, fmt.Sprintf("fleet: report: read stdin: %v", err), 1)
			}
		} else {
			raw, err = os.ReadFile(filePath)
			if err != nil {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: report: read %s: %v", filePath, err), 2)
			}
		}
		msgBody = strings.TrimRight(string(raw), "\r\n")
		if strings.TrimSpace(msgBody) == "" {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: report: message from --file is empty", 2)
		}
		if n := utf8.RuneCountInString(msgBody); n > 300 {
			return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: report: message from --file exceeds 300 characters (%d); write long findings to a file and send its path", n), 2)
		}
	} else {
		msgBody = strings.Join(pos, " ")
		if len(pos) >= 2 {
			switch pos[0] {
			case "progress", "blocked", "done", "failed":
				verb := pos[0]
				reportVerb = verb
				text := strings.TrimSpace(strings.Join(pos[1:], " "))
				if text == "" {
					return emitCmdError(deps, jsonOut, ErrCodeUsage, usage, 2)
				}
				if n := utf8.RuneCountInString(text); n > 300 {
					return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: report: message exceeds 300 characters (%d); write long findings to a file and send its path", n), 2)
				}
				msgBody = fmt.Sprintf("[%s] %s", verb, text)
				switch verb {
				case "done":
					msgKind = "done"
				case "blocked":
					msgKind = "ask"
				default:
					msgKind = "status"
				}
			}
		}
	}
	if findings := hooks.CheckSecrets(msgBody); len(findings) > 0 {
		return emitCmdError(deps, jsonOut, ErrCodeSecretDetected, secretRefusalMessage("report", findings), 3)
	}
	termID := deps.Getenv("HC_TERMINAL_ID")
	if termID == "" {
		return emitCmdError(deps, jsonOut, ErrCodeUsage, "fleet: report: HC_TERMINAL_ID unset — am I running inside a herdr terminal?", 2)
	}
	term, _, err := deps.Client.Get(ctx, termID)
	if err != nil {
		return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeTargetBlocked), fmt.Sprintf("fleet: report: %v", err), 3)
	}
	deliverBody := msgBody
	if term.Labels["fleet.kind"] == "cmd" {
		addr := term.Address
		if addr == "" {
			addr = termID
		}
		deliverBody = fmt.Sprintf("[%s] %s", addr, msgBody)
	}
	target := term.Parent
	reportLineage := term.Labels["fleet.lineage"]
	if reportLineage == "" {
		reportLineage = term.Name
	}
	if reportLineage == "" {
		reportLineage = termID
	}
	reportAddr := term.Address
	if reportAddr == "" {
		reportAddr = termID
	}
	recordReport := func(parent string) {
		appendTrackEvent(deps, "report", trackRecord{
			Event:   "report",
			Lineage: reportLineage,
			Addr:    reportAddr,
			Parent:  parent,
			Status:  reportVerb,
			Kind:    msgKind,
		})
	}
	isBound := station.DeriveLifecycle(term.Labels, term.DiesWithParent()) == "bound"
	// ADR-0014 §2 / ADR-0022: bound sessions resolve term.Parent first, falling
	// back to two-phase lineage delivery only when term.Parent is empty.
	if parentLin := term.Labels["fleet.parent_lineage"]; parentLin != "" && (!isBound || target == "") {
		fromLin := reportLineage
		stateDir := config.StateDir(deps.Getenv)
		inlineBody, bodyRef, bodyErr := prepareMailBody(stateDir, msgBody)
		if bodyErr != nil {
			if len(msgBody) > mail.MaxBodySize {
				return emitCmdError(deps, jsonOut, ErrCodeUsage, fmt.Sprintf("fleet: report: %v", bodyErr), 2)
			}
			return emitCmdError(deps, jsonOut, ErrCodeInternal, fmt.Sprintf("fleet: report: %v", bodyErr), 1)
		}
		// Phase 1: durably enqueue into recipient lineage mailbox before delivery.
		msg, appendErr := mail.Append(stateDir, parentLin, mail.Message{
			From:    fromLin,
			To:      parentLin,
			Body:    inlineBody,
			BodyRef: bodyRef,
			Kind:    msgKind,
		})
		if appendErr != nil {
			return emitCmdError(deps, jsonOut, ErrCodeInternal, fmt.Sprintf("fleet: report: %v", appendErr), 1)
		}
		// Phase 2: attempt live delivery to the unambiguous active generation.
		liveTerms, listErr := deps.Client.List(ctx, false)
		var matches []hc.Terminal
		if listErr == nil {
			retired, _ := lineage.RetiredAddresses(stateDir, parentLin)
			for _, t := range liveTerms {
				if t.Address != "" && retired[t.Address] {
					continue
				}
				lin := t.Labels["fleet.lineage"]
				if lin == "" && t.Address != "" && isFleetName(t.Name) {
					if full, _, getErr := deps.Client.Get(ctx, t.Address); getErr == nil {
						lin = full.Labels["fleet.lineage"]
					}
				}
				if lin == parentLin {
					matches = append(matches, t)
				}
			}
		}
		if listErr == nil && len(matches) == 1 {
			if _, deliverErr := deps.Client.Deliver(ctx, matches[0].Address, deliverBody, hc.DeliverOptions{AllowNonFleet: true}); deliverErr == nil {
				if ackErr := mail.Ack(stateDir, parentLin, msg.ID); ackErr != nil {
					_, _ = fmt.Fprintf(deps.Stderr, "fleet: report: warning: ack %s: %v\n", msg.ID, ackErr)
				}
				recordReport(parentLin)
				return 0
			} else {
				notifyMailBestEffort(ctx, station.NewClient(station.SocketPath(deps.Getenv)))
				_, _ = fmt.Fprintf(deps.Stderr, "report: queued in mailbox for lineage %s (id=%s; deliver failed: %v)\n", parentLin, msg.ID, deliverErr)
				recordReport(parentLin)
				return 0
			}
		}
		reason := "no live parent terminal"
		if listErr != nil {
			reason = fmt.Sprintf("list failed: %v", listErr)
		} else if len(matches) > 1 {
			reason = fmt.Sprintf("ambiguous live parent lineage %s", formatTermList(matches))
		}
		notifyMailBestEffort(ctx, station.NewClient(station.SocketPath(deps.Getenv)))
		_, _ = fmt.Fprintf(deps.Stderr, "report: queued in mailbox for lineage %s (id=%s; %s)\n", parentLin, msg.ID, reason)
		recordReport(parentLin)
		return 0
	}
	if target == "" {
		return emitCmdError(deps, jsonOut, ErrCodeTargetBlocked, "report: no parent terminal to receive it — write findings to a file instead", 3)
	}
	if _, err := deps.Client.Deliver(ctx, target, deliverBody, hc.DeliverOptions{AllowNonFleet: true}); err != nil {
		return emitCmdError(deps, jsonOut, errorCodeOrDefault(err, ErrCodeInternal), fmt.Sprintf("fleet: report: %v", err), 1)
	}
	recordReport(target)
	return 0
}

func cmdGen(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageGen)
	}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		if strings.HasPrefix(args[i], "-") {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: gen: unknown option %s\n", args[i])
			return 2
		}
	}
	gen, _, _ := parentContext(ctx, "", deps)
	_, _ = fmt.Fprintf(deps.Stdout, "%d\n", gen)
	return 0
}

func cmdAgentExec(ctx context.Context, args []string, deps Deps) int {
	opts := agent.Options{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			opts.ExtraArgs = append([]string{}, args[i+1:]...)
			break
		}
		if arg == "-h" || arg == "--help" {
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet agent-exec [--harness CMD] [--model ID] [--lane NAME] [--print-cmd] [--] [ARGS...]")
			return 0
		}
		switch {
		case arg == "--harness":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: agent-exec: %v\n", err)
				return 2
			}
			opts.Harness, i = v, next
		case strings.HasPrefix(arg, "--harness="):
			opts.Harness = strings.TrimPrefix(arg, "--harness=")
		case arg == "--model":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: agent-exec: %v\n", err)
				return 2
			}
			opts.Model, i = v, next
		case strings.HasPrefix(arg, "--model="):
			opts.Model = strings.TrimPrefix(arg, "--model=")
		case arg == "--lane":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: agent-exec: %v\n", err)
				return 2
			}
			opts.Lane, i = v, next
		case strings.HasPrefix(arg, "--lane="):
			opts.Lane = strings.TrimPrefix(arg, "--lane=")
		case arg == "--print-cmd":
			opts.PrintCmd = true
		default:
			opts.ExtraArgs = append([]string{}, args[i:]...)
			i = len(args)
		}
	}

	// ADR-0025 §2: with a --lane but no explicit model, consult the router
	// for the lane-default tier (the task text is not available at
	// agent-exec resolution time — it is delivered as the session's first
	// message by the template mechanism). For agy this flows onto --model
	// in the built argv; for opencode the model is applied at spawn time via
	// `opencode api session.create` + `opencode -s <sessionID>` in
	// agent.Exec (ADR-0025 amendment, 2026-12-25).
	if opts.Model == "" && opts.Lane != "" {
		if rCfg, cfgErr := config.Load(config.ConfigFile(deps.Getenv)); cfgErr == nil {
			opts.Harness, opts.Model = routeSpawn(ctx, opts.Lane, "", opts.Harness, "", rCfg, deps)
		}
	}

	resolved, err := agent.Resolve(ctx, opts, deps.AgentEnv)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: agent-exec: %v\n", err)
		return 2
	}
	if opts.PrintCmd {
		_, _ = fmt.Fprintln(deps.Stdout, agent.FormatCommand(resolved.Cmd))
		if diag := agent.PrintCmdDiagnostic(resolved); diag != "" {
			_, _ = fmt.Fprintln(deps.Stderr, diag)
		}
		return 0
	}
	if err := agent.Exec(ctx, resolved, deps.AgentEnv); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: agent-exec: %v\n", err)
		return 1
	}
	return 0
}

// routeUsage is the --help text for `fleet route` (ADR-0025 §2/§4).
const routeUsage = `usage: fleet route --lane LANE [--task TEXT | --task-file PATH] [--harness CMD] [--model ID] [--refresh-catalog] [--bust-cache] [--json]

Resolve the harness, model tier, backend, and reason for a lane and optional
task text with strictly ZERO LLM calls (ADR-0025): this is the same
deterministic router.Resolve path "fleet new" / "fleet cycle" / "fleet
agent-exec --lane" use to route a spawn, printed instead of launched. With no
--task the lane-DEFAULT tier is resolved (exactly what agent-exec --lane
runs).

States and exit codes (never conflated):
  ok       resolved; exit 0
  error    usage problem (missing --lane, unknown option, --task plus
           --task-file, unreadable --task-file); exit 2
  absent   lane unknown to the router tier table; exit 2
  unknown  config unparseable or no harness found on PATH; exit 1

--json emits the ADR-0025 §4 machine shape on success
({"lane","harness","model","source","backend","fallback","fallback_reason",
"reason","latency_ms"}) and {"state":"error|absent|unknown","error":"..."}
on failure.

Caller-label isolation (ADR-0029 P0-3): when --lane targets a lane different
from this terminal's own fleet.lane label, the caller's fleet.harness and
fleet.model labels are ignored so Level 2 never over-provisions the target
lane. Same-lane and unlabeled callers keep Level-2 label behavior.
`

// cmdRoute implements `fleet route` (ADR-0025 §4): a strictly zero-LLM
// dry-run of router.Resolve printing the resolved harness, model tier,
// backend, and reason. Default output is human-readable lines; --json emits
// the stable machine shape. Failures report one of four named states —
// error (usage), absent (lane unknown), unknown (config unparseable / no
// harness on PATH) — so a resolve failure is never conflated with "no route".
func cmdRoute(ctx context.Context, args []string, deps Deps) int {
	lane, task, taskFile, harness, model := "", "", "", "", ""
	jsonOut := false
	sawTask := false
	refreshCatalog := false
	bustCache := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-h" || arg == "--help" {
			_, _ = fmt.Fprint(deps.Stdout, routeUsage)
			return 0
		}
		switch {
		case arg == "--lane":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return routeFail(deps, jsonOut, "error", 2, err.Error())
			}
			lane, i = v, next
		case strings.HasPrefix(arg, "--lane="):
			lane = strings.TrimPrefix(arg, "--lane=")
		case arg == "--task":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return routeFail(deps, jsonOut, "error", 2, err.Error())
			}
			task, sawTask, i = v, true, next
		case strings.HasPrefix(arg, "--task="):
			task, sawTask = strings.TrimPrefix(arg, "--task="), true
		case arg == "--task-file":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return routeFail(deps, jsonOut, "error", 2, err.Error())
			}
			taskFile, i = v, next
		case strings.HasPrefix(arg, "--task-file="):
			taskFile = strings.TrimPrefix(arg, "--task-file=")
		case arg == "--harness":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return routeFail(deps, jsonOut, "error", 2, err.Error())
			}
			harness, i = v, next
		case strings.HasPrefix(arg, "--harness="):
			harness = strings.TrimPrefix(arg, "--harness=")
		case arg == "--model":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return routeFail(deps, jsonOut, "error", 2, err.Error())
			}
			model, i = v, next
		case strings.HasPrefix(arg, "--model="):
			model = strings.TrimPrefix(arg, "--model=")
		case arg == "--refresh-catalog":
			refreshCatalog = true
		case arg == "--bust-cache":
			refreshCatalog = true
			bustCache = true
		case arg == "--json":
			jsonOut = true
		default:
			return routeFail(deps, jsonOut, "error", 2, fmt.Sprintf("unknown option %s", arg))
		}
	}

	if strings.TrimSpace(lane) == "" {
		return routeFail(deps, jsonOut, "error", 2, "--lane is required")
	}
	if sawTask && taskFile != "" {
		return routeFail(deps, jsonOut, "error", 2, "--task and --task-file are mutually exclusive")
	}
	if taskFile != "" {
		raw, err := os.ReadFile(taskFile)
		if err != nil {
			return routeFail(deps, jsonOut, "error", 2, fmt.Sprintf("read task file %s: %v", taskFile, err))
		}
		task = string(raw)
	}

	cfg, err := config.Load(config.ConfigFile(deps.Getenv))
	if err != nil {
		return routeFail(deps, jsonOut, "unknown", 1, fmt.Sprintf("load config: %v", err))
	}

	budgetMode := quota.ParseBudgetMode(deps.Getenv("BUDGET_AWARE_HEURISTIC"))
	var budgetSnaps map[string]quota.ProviderBudgetSnapshot
	if budgetMode == quota.BudgetModeShadow || budgetMode == quota.BudgetModeEnforce {
		budgetSnaps = fetchStationBudgetSnapshots(ctx, deps, budgetMode)
	}
	env := router.Env{
		Getenv:          deps.Getenv,
		LookPath:        deps.LookPath,
		Config:          cfg,
		BudgetMode:      budgetMode,
		BudgetSnapshots: budgetSnaps,
		GetLabels: func(ctx context.Context, termID string) (map[string]string, error) {
			term, _, err := deps.Client.Get(ctx, termID)
			if err != nil {
				return nil, err
			}
			return term.Labels, nil
		},
	}
	res, err := router.Resolve(ctx, router.Request{Lane: lane, Task: task, Harness: harness, Model: model}, env)
	if err != nil {
		if errors.Is(err, router.ErrUnknownLane) {
			return routeFail(deps, jsonOut, "absent", 2, fmt.Sprintf("unknown lane %q (known: %s)", router.NormalizeLane(lane), strings.Join(routerStandardLanes, ", ")))
		}
		return routeFail(deps, jsonOut, "unknown", 1, err.Error())
	}

	var catalogPath string
	var catalogHit bool
	var catalogModels int
	var catalogSource string
	if refreshCatalog {
		cat, path, hit, cErr := refreshRouteCatalog(ctx, res.Harness, bustCache, deps)
		if cErr != nil {
			return routeFail(deps, jsonOut, "unknown", 1, fmt.Sprintf("refresh catalog: %v", cErr))
		}
		catalogPath = path
		catalogHit = hit
		catalogModels = len(cat.Models)
		catalogSource = cat.Source
	}

	if jsonOut {
		payload, jErr := json.Marshal(res)
		if jErr != nil {
			return routeFail(deps, jsonOut, "unknown", 1, jErr.Error())
		}
		_, _ = fmt.Fprintln(deps.Stdout, string(payload))
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "lane: %s\nharness: %s\nmodel: %s\nsource: %s\nbackend: %s\nfallback: %t\nreason: %s\n",
		res.Lane, res.Harness, res.Model, res.Source, res.Backend, res.Fallback, res.Reason)
	if res.FallbackReason != "" {
		_, _ = fmt.Fprintf(deps.Stdout, "fallback_reason: %s\n", res.FallbackReason)
	}
	if res.BudgetProvider != "" || res.BudgetState != "" || res.BudgetProbeState != "" || res.BudgetAction != "" {
		_, _ = fmt.Fprintf(deps.Stdout, "budget_provider: %s\nbudget_probe_state: %s\n", res.BudgetProvider, res.BudgetProbeState)
		if res.BudgetState != "" {
			_, _ = fmt.Fprintf(deps.Stdout, "budget_state: %s\n", res.BudgetState)
		}
		if res.BudgetAction != "" {
			_, _ = fmt.Fprintf(deps.Stdout, "budget_action: %s\n", res.BudgetAction)
		}
	}
	if refreshCatalog {
		_, _ = fmt.Fprintf(deps.Stdout, "catalog: %s (hit=%t, models=%d, source=%s)\n", catalogPath, catalogHit, catalogModels, catalogSource)
	}
	return 0
}

// routeFail reports one named `fleet route` failure state: with --json a
// stable {"state","error"} machine shape on stdout; otherwise a
// "fleet: route: <state>: <detail>" line on stderr. Returns rc.
func routeFail(deps Deps, jsonOut bool, state string, rc int, detail string) int {
	if jsonOut {
		payload, err := json.Marshal(struct {
			State string `json:"state"`
			Error string `json:"error"`
		}{State: state, Error: detail})
		if err == nil {
			_, _ = fmt.Fprintln(deps.Stdout, string(payload))
			return rc
		}
	}
	_, _ = fmt.Fprintf(deps.Stderr, "fleet: route: %s: %s\n", state, detail)
	return rc
}

// budgetFetchTimeout caps the cached station GET /quota lookup in routing
// callers so a slow or hung station never stalls spawn or `fleet route`.
const budgetFetchTimeout = 200 * time.Millisecond

// budgetSnapshotMaxAge bounds how old a cached station quota snapshot may be
// before routing ignores it rather than acting on stale data.
const budgetSnapshotMaxAge = 5 * time.Minute

// fetchStationBudgetSnapshots returns cached provider budget snapshots keyed
// by canonical harness name when mode is shadow or enforce. It never runs a
// live ProbeGeminiQuota subprocess and returns nil safely when mode is off,
// the station is unreachable, or the cached snapshot is missing/stale.
func fetchStationBudgetSnapshots(ctx context.Context, deps Deps, mode quota.BudgetMode) map[string]quota.ProviderBudgetSnapshot {
	if mode != quota.BudgetModeShadow && mode != quota.BudgetModeEnforce {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, budgetFetchTimeout)
	defer cancel()
	if deps.FetchBudgetSnapshots != nil {
		return deps.FetchBudgetSnapshots(cctx)
	}
	resp, err := station.NewClient(station.SocketPath(deps.Getenv)).Quota(cctx)
	if err != nil {
		return nil
	}
	return stationQuotaToBudgetSnapshots(resp, time.Now())
}

// stationQuotaToBudgetSnapshots converts a station QuotaResponse into the
// harness-keyed map consumed by router.Env.BudgetSnapshots via
// quota.SnapshotToProviderBudget. Non-ok probe states are preserved verbatim
// (never collapsed into ok); snapshots older than budgetSnapshotMaxAge are
// dropped so routing passes through safely.
func stationQuotaToBudgetSnapshots(resp station.QuotaResponse, now time.Time) map[string]quota.ProviderBudgetSnapshot {
	if resp.Gemini == nil {
		return nil
	}
	if !resp.Gemini.When.IsZero() && now.Sub(resp.Gemini.When) > budgetSnapshotMaxAge {
		return nil
	}
	pb := quota.SnapshotToProviderBudget(*resp.Gemini)
	pb.MaxAge = budgetSnapshotMaxAge
	key := router.NormalizeHarness(pb.Harness)
	if key == "" {
		return nil
	}
	return map[string]quota.ProviderBudgetSnapshot{key: pb}
}

// routeSpawn consults router.Resolve (ADR-0025 §1 level 5) for the spawn
// path when harness or model are otherwise unset, and carries the resolved
// decision: the fleet.model terminal label (fleet new / fleet cycle) or
// --model on argv (agy via agent-exec). The router carries tier models only
// for the agy and opencode harnesses — other harnesses keep their own
// default model and no fleet.model label is stamped. Best-effort: on a
// router error the previous flags/labels/config/env resolution applies
// unchanged.
func routeSpawn(ctx context.Context, lane, task, harness, model string, cfg *config.Config, deps Deps) (string, string) {
	if harness != "" && model != "" {
		return harness, model
	}
	budgetMode := quota.ParseBudgetMode(deps.Getenv("BUDGET_AWARE_HEURISTIC"))
	var budgetSnaps map[string]quota.ProviderBudgetSnapshot
	if budgetMode == quota.BudgetModeShadow || budgetMode == quota.BudgetModeEnforce {
		budgetSnaps = fetchStationBudgetSnapshots(ctx, deps, budgetMode)
	}
	env := router.Env{
		Getenv:          deps.Getenv,
		LookPath:        deps.LookPath,
		Config:          cfg,
		BudgetMode:      budgetMode,
		BudgetSnapshots: budgetSnaps,
	}
	res, err := router.Resolve(ctx, router.Request{Lane: lane, Task: task, Harness: harness, Model: model}, env)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: router: %v (falling back to flags/labels/config/env)\n", err)
		return harness, model
	}
	if res.BudgetAction == quota.ActionShadowSwitch {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: budget shadow: %s\n", res.Reason)
	}
	if harness == "" {
		harness = res.Harness
	}
	if model == "" && (res.Harness == "agy" || res.Harness == "opencode") {
		model = res.Model
	}
	return harness, model
}

func parentContext(ctx context.Context, parentID string, deps Deps) (int, string, string) {
	termID := parentID
	if termID == "" {
		termID = deps.Getenv("HC_TERMINAL_ID")
	}
	if termID == "" {
		return 0, "", ""
	}
	term, _, err := deps.Client.Get(ctx, termID)
	if err != nil {
		return 0, "", ""
	}
	gen := 0
	if n, err := strconv.Atoi(term.Labels["fleet.gen"]); err == nil && n >= 0 {
		gen = n
	}
	parentLin := term.Labels["fleet.lineage"]
	if parentLin == "" {
		parentLin = term.Name
	}
	if parentLin == "" {
		parentLin = term.Address
	}
	return gen, term.Labels["herdr.space"], parentLin
}

func hasLabelKey(labels []string, key string) bool {
	prefix := key + "="
	for _, lbl := range labels {
		if strings.HasPrefix(lbl, prefix) {
			return true
		}
	}
	return false
}

func labelValue(labels []string, key string) (string, bool) {
	prefix := key + "="
	for _, lbl := range labels {
		if strings.HasPrefix(lbl, prefix) {
			return strings.TrimPrefix(lbl, prefix), true
		}
	}
	return "", false
}

func parentScopeOf(ctx context.Context, parentID string, deps Deps) string {
	termID := strings.TrimSpace(parentID)
	if termID == "" {
		termID = strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	}
	if termID == "" {
		return ""
	}
	term, _, err := deps.Client.Get(ctx, termID)
	if err != nil {
		return ""
	}
	return term.Labels["fleet.scope"]
}

func scopePrefixes(normScope string) []string {
	if normScope == "" {
		return nil
	}
	parts := strings.Split(normScope, "/")
	out := make([]string, 0, len(parts))
	for i := len(parts); i >= 1; i-- {
		out = append(out, strings.Join(parts[:i], "/"))
	}
	return out
}

func countFleetInScope(ctx context.Context, terms []hc.Terminal, prefix string, deps Deps) int {
	count := 0
	for _, t := range terms {
		if !isFleetName(t.Name) {
			continue
		}
		raw := t.Labels["fleet.scope"]
		if len(t.Labels) == 0 && t.Address != "" {
			if detail, _, err := deps.Client.Get(ctx, t.Address); err == nil {
				raw = detail.Labels["fleet.scope"]
			}
		}
		norm, err := config.NormalizeScope(raw)
		if err != nil || norm == "" {
			continue
		}
		if norm == prefix || strings.HasPrefix(norm, prefix+"/") {
			count++
		}
	}
	return count
}

func peerFromTerminal(t hc.Terminal) station.Peer {
	return station.Peer{
		Address:       t.Address,
		Name:          t.Name,
		Parent:        t.Parent,
		ParentLineage: t.Labels["fleet.parent_lineage"],
		Lineage:       t.Labels["fleet.lineage"],
		Gen:           t.Labels["fleet.gen"],
		Lane:          t.Labels["fleet.lane"],
		Harness:       t.Labels["fleet.harness"],
		Scope:         t.Labels["fleet.scope"],
		Space:         t.Labels["herdr.space"],
		Lifecycle:     station.DeriveLifecycle(t.Labels, t.DiesWithParent()),
		DieWithParent: t.DiesWithParent(),
		State:         t.State,
	}
}

func checkCallerScopeReach(ctx context.Context, cmd, target string, deps Deps) error {
	callerID := strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	if callerID == "" {
		return nil
	}
	callerTerm, _, err := deps.Client.Get(ctx, callerID)
	if err != nil {
		return nil
	}
	callerNorm, err := config.NormalizeScope(callerTerm.Labels["fleet.scope"])
	if err != nil || callerNorm == "" {
		return nil
	}
	targetTerm, _, err := deps.Client.Get(ctx, target)
	if err != nil {
		return nil
	}
	if !station.CanReachScope(peerFromTerminal(callerTerm), peerFromTerminal(targetTerm)) {
		return fmt.Errorf("%s: refused: target %s (scope=%q) is out of scope for caller %s (scope=%q)", cmd, target, targetTerm.Labels["fleet.scope"], callerID, callerNorm)
	}
	return nil
}

func isFleetName(name string) bool {
	if !strings.HasPrefix(name, namePrefix) || len(name) <= len(namePrefix) {
		return false
	}
	ch := name[len(namePrefix)]
	return ch >= '0' && ch <= '9'
}

func countFleetTerminals(terms []hc.Terminal) int {
	count := 0
	for _, t := range terms {
		if isFleetName(t.Name) {
			count++
		}
	}
	return count
}

func nextName(gen int, shortLane string, live []hc.Terminal, occupied map[string]bool) string {
	taken := map[string]bool{}
	for _, t := range live {
		taken[t.Name] = true
	}
	for name, ok := range occupied {
		if ok {
			taken[name] = true
		}
	}
	for n := 1; ; n++ {
		candidate := fmt.Sprintf("%s%d-%s-%d", namePrefix, gen, shortLane, n)
		if !taken[candidate] {
			return candidate
		}
	}
}

func needValue(args []string, i int, flag string) (string, int, error) {
	if i+1 >= len(args) {
		return "", i, fmt.Errorf("%s requires a value", flag)
	}
	return args[i+1], i + 1, nil
}

func dashOr(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

func isStationPID(ctx context.Context, sockPath string, pid int) bool {
	if !pidAlive(pid) {
		return false
	}
	client := station.NewClient(sockPath)
	if h, err := client.Health(ctx); err == nil && h.OK && h.PID == pid {
		return true
	}
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err == nil && strings.Contains(string(cmdline), "station") {
		return true
	}
	return false
}

func withStationReloadLock(pidPath string, fn func() int) (int, error) {
	lockDir := filepath.Dir(pidPath)
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return 1, fmt.Errorf("create runtime dir: %w", err)
	}
	lockPath := filepath.Join(lockDir, "station-reload.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 1, fmt.Errorf("open reload lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return 1, fmt.Errorf("flock reload %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn(), nil
}

func resolveStationExecutable(deps Deps) (string, error) {
	if path, err := deps.LookPath("fleet"); err == nil && strings.TrimSpace(path) != "" {
		return path, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(exe, " (deleted)") {
		return "", fmt.Errorf("fleet not found on PATH and current executable %q was deleted", exe)
	}
	return exe, nil
}

func stationStopDaemon(ctx context.Context, sub, sockPath, pidPath string, deps Deps) (bool, error) {
	_, pidStatErr := os.Stat(pidPath)
	_, sockStatErr := os.Stat(sockPath)
	if errors.Is(pidStatErr, os.ErrNotExist) && errors.Is(sockStatErr, os.ErrNotExist) {
		return true, nil
	}
	data, err := os.ReadFile(pidPath)
	if err == nil {
		if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data))); parseErr == nil && pid > 0 {
			if isStationPID(ctx, sockPath, pid) {
				if proc, findErr := os.FindProcess(pid); findErr == nil {
					if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
						return false, err
					}
					waitCtx, cancel := context.WithTimeout(ctx, station.ShutdownTimeout+time.Second)
					defer cancel()
					if err := station.WaitForShutdown(waitCtx, sockPath); err != nil {
						return false, fmt.Errorf("wait for station pid %d: %w", pid, err)
					}
				}
			} else if pidAlive(pid) {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station %s: pid %d does not appear to be a station process; skipping signal\n", sub, pid)
			}
		}
	}
	_ = os.Remove(sockPath)
	_ = os.Remove(pidPath)
	return false, nil
}

func stationStartDaemon(ctx context.Context, sub, exe, sockPath, pidPath string, deps Deps) (station.HealthResponse, int, error) {
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o700); err != nil {
		return station.HealthResponse{}, 0, fmt.Errorf("create runtime dir: %w", err)
	}
	cmd := exec.Command(exe, "station", "serve")
	cmd.Env = envWithoutKey(os.Environ(), "HC_TERMINAL_ID")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return station.HealthResponse{}, 0, fmt.Errorf("spawn daemon: %w", err)
	}
	pid := cmd.Process.Pid
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return station.HealthResponse{}, pid, fmt.Errorf("write pid file: %w", err)
	}
	_ = cmd.Process.Release()

	client := station.NewClient(sockPath)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			return h, pid, nil
		}
		deps.Sleep(100 * time.Millisecond)
	}
	return station.HealthResponse{}, pid, fmt.Errorf("daemon pid %d did not become healthy within 3s (%s)", pid, sockPath)
}

// quotaLoopEnabled reports whether the station quota failover loop is opted
// in via HERDR_QUOTA_LOOP=1 (T8/D5: ServerOptions.QuotaFunc stays nil — loop
// off — by default; a stock `fleet station serve` never probes or cycles on
// quota).
func quotaLoopEnabled(getenv func(string) string) bool {
	return strings.TrimSpace(getenv("HERDR_QUOTA_LOOP")) == "1"
}

func cmdStation(ctx context.Context, args []string, deps Deps) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: station: usage: fleet station serve|start|stop|reload|restart|status [--json]")
		return 2
	}
	if args[0] == "-h" || args[0] == "--help" {
		return printSubHelp(deps.Stdout, usageStation)
	}
	sub := args[0]
	rest := args[1:]
	jsonOut := false
	for _, arg := range rest {
		switch arg {
		case "--json":
			jsonOut = true
		case "-h", "--help":
			_, _ = fmt.Fprintf(deps.Stdout, "usage: fleet station %s [--json]\n", sub)
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station %s: unknown option %s\n", sub, arg)
			return 2
		}
	}

	sockPath := station.SocketPath(deps.Getenv)
	pidPath := station.PIDPath(deps.Getenv)
	stateDir := config.StateDir(deps.Getenv)

	switch sub {
	case "serve":
		cfg, err := config.Load(config.ConfigFile(deps.Getenv))
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station serve: %v\n", err)
			return 1
		}
		srvCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		serveOpts := station.ServerOptions{
			AutoRespawn:     cfg.AutoRespawn(),
			RespawnTokens:   cfg.RespawnTokens(),
			RespawnTurns:    cfg.RespawnTurns(),
			RespawnSteps:    cfg.RespawnSteps(),
			BudgetInterval:  cfg.RespawnCheckInterval(),
			IdleGrace:       cfg.RespawnIdleGrace(),
			IdleCloseGrace:  cfg.IdleCloseGrace(),
			Getenv:          deps.Getenv,
			StateDir:        stateDir,
			ActiveWorkProbe: station.NewProcWorkProbe(),
			WorktreeDirty:   station.GitWorktreeDirty,
			StormGuard: station.NewStormGuard(station.StormGuardOptions{
				StatePath: filepath.Join(stateDir, "storm.json"),
			}),
		}
		// ADR-0028 (T8/D5): the quota failover loop is explicit opt-in.
		// ServerOptions.QuotaFunc stays nil — loop off — unless
		// HERDR_QUOTA_LOOP=1, so a stock `fleet station serve` never probes
		// agy usage in the background and never cycles terminals on quota
		// edges. When opted in, the interval is station.DefaultQuotaInterval.
		if quotaLoopEnabled(deps.Getenv) {
			serveOpts.QuotaFunc = func(ctx context.Context) quota.QuotaSnapshot {
				return quota.ProbeGeminiQuota(ctx, deps.Getenv, quota.DefaultRunner(deps.LookPath, deps.Getenv))
			}
			serveOpts.QuotaInterval = station.DefaultQuotaInterval
		}
		srv := station.NewServer(station.ServerConfig{
			HC:         deps.Client,
			StateDir:   stateDir,
			SocketPath: sockPath,
			Options:    serveOpts,
		})
		if err := srv.Serve(srvCtx); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station serve: %v\n", err)
			return 1
		}
		return 0

	case "start":
		client := station.NewClient(sockPath)
		if h, err := client.Health(ctx); err == nil && h.OK {
			if jsonOut {
				_ = json.NewEncoder(deps.Stdout).Encode(h)
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "station already running (pid %d, socket %s)\n", h.PID, h.Socket)
			}
			return 0
		}

		exe, err := resolveStationExecutable(deps)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station start: locate executable: %v\n", err)
			return 1
		}
		h, _, err := stationStartDaemon(ctx, "start", exe, sockPath, pidPath, deps)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station start: %v\n", err)
			return 1
		}
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(h)
		} else {
			_, _ = fmt.Fprintf(deps.Stdout, "station started (pid %d, socket %s)\n", h.PID, h.Socket)
		}
		return 0

	case "stop":
		alreadyStopped, err := stationStopDaemon(ctx, "stop", sockPath, pidPath, deps)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station stop: %v\n", err)
			return 1
		}
		if alreadyStopped {
			if jsonOut {
				_ = json.NewEncoder(deps.Stdout).Encode(map[string]any{
					"schema_version":  station.SchemaVersion,
					"ok":              true,
					"stopped":         true,
					"already_stopped": true,
				})
			} else {
				_, _ = fmt.Fprintln(deps.Stdout, "station: already stopped")
			}
			return 0
		}
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(map[string]any{
				"schema_version": station.SchemaVersion,
				"ok":             true,
				"stopped":        true,
			})
		} else {
			_, _ = fmt.Fprintln(deps.Stdout, "station stopped")
		}
		return 0

	case "reload":
		cfgPath := config.ConfigFile(deps.Getenv)
		if _, err := config.Load(cfgPath); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: invalid config %s: %v\n", cfgPath, err)
			return 1
		}
		rc, err := withStationReloadLock(pidPath, func() int {
			client := station.NewClient(sockPath)
			h, err := client.Health(ctx)
			if err != nil {
				if errors.Is(err, station.ErrUnavailable) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
					_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: station is not running (run fleet station start)\n")
					return 1
				}
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: health check: %v\n", err)
				return 1
			}
			cliBuildID := strings.TrimSpace(BuildID)
			if cliBuildID == "" {
				cliBuildID = "dev"
			}
			stationBuildID := strings.TrimSpace(h.BuildID)
			buildMismatch := stationBuildID != cliBuildID
			if buildMismatch {
				if stationBuildID == "" {
					_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: warning: running station omitted build_id (cli=%s); run fleet station restart to upgrade\n", cliBuildID)
				} else {
					_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: warning: build_id mismatch (cli=%s, station=%s); run fleet station restart to upgrade\n", cliBuildID, stationBuildID)
				}
			}
			resp, err := client.Reload(ctx)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: %v (if running an older station, run fleet station restart)\n", err)
				return 1
			}
			if resp.RestartRequired && resp.RestartReason != "" {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: warning: %s\n", resp.RestartReason)
			}
			if jsonOut {
				_ = json.NewEncoder(deps.Stdout).Encode(resp)
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "station reloaded (pid %d, socket %s)\n", resp.PID, h.Socket)
			}
			return 0
		})
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station reload: %v\n", err)
			return 1
		}
		return rc

	case "restart":
		cfgPath := config.ConfigFile(deps.Getenv)
		if _, err := config.Load(cfgPath); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station restart: invalid config %s: %v\n", cfgPath, err)
			return 1
		}
		exe, err := resolveStationExecutable(deps)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station restart: locate executable: %v\n", err)
			return 1
		}
		rc, err := withStationReloadLock(pidPath, func() int {
			if _, err := stationStopDaemon(ctx, "restart", sockPath, pidPath, deps); err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station restart: %v\n", err)
				return 1
			}
			h, _, err := stationStartDaemon(ctx, "restart", exe, sockPath, pidPath, deps)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station restart: %v\n", err)
				return 1
			}
			cliBuildID := strings.TrimSpace(BuildID)
			if cliBuildID == "" {
				cliBuildID = "dev"
			}
			stationBuildID := strings.TrimSpace(h.BuildID)
			if stationBuildID != "" && stationBuildID != cliBuildID {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: station restart: warning: build_id mismatch after restart (cli=%s, station=%s)\n", cliBuildID, stationBuildID)
			}
			if jsonOut {
				_ = json.NewEncoder(deps.Stdout).Encode(h)
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "station restarted (pid %d, build_id %s, socket %s)\n", h.PID, stationBuildID, h.Socket)
			}
			return 0
		})
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: station restart: %v\n", err)
			return 1
		}
		return rc

	case "status":
		client := station.NewClient(sockPath)
		h, err := client.Health(ctx)
		if err != nil {
			if jsonOut {
				_ = json.NewEncoder(deps.Stdout).Encode(map[string]any{
					"schema_version": station.SchemaVersion,
					"ok":             false,
					"socket":         sockPath,
					"error":          err.Error(),
				})
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "station: stopped (%s)\n", sockPath)
			}
			return 1
		}
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(h)
		} else {
			_, _ = fmt.Fprintf(deps.Stdout, "station: ok (pid %d, peers %d, socket %s)\n", h.PID, h.Peers, h.Socket)
		}
		return 0

	default:
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: station: unknown subcommand %q (expected serve|start|stop|reload|restart|status)\n", sub)
		return 2
	}
}

func cmdMail(ctx context.Context, args []string, deps Deps) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		return printSubHelp(deps.Stdout, usageMail)
	}
	if len(args) == 0 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: mail: usage: fleet mail send|inbox|ack ...")
		return 2
	}
	switch args[0] {
	case "send":
		return cmdMailSend(ctx, args[1:], deps)
	case "inbox":
		return cmdMailInbox(ctx, args[1:], deps)
	case "ack":
		return cmdMailAck(ctx, args[1:], deps)
	default:
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail: unknown subcommand %q (expected send|inbox|ack)\n", args[0])
		return 2
	}
}

func resolveCallerLineage(ctx context.Context, deps Deps) string {
	termID := strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	if termID == "" {
		return ""
	}
	term, _, err := deps.Client.Get(ctx, termID)
	if err != nil {
		return termID
	}
	if l := strings.TrimSpace(term.Labels["fleet.lineage"]); l != "" {
		return l
	}
	if term.Name != "" {
		return term.Name
	}
	if term.Address != "" {
		return term.Address
	}
	return termID
}

const notifyMailTimeout = 500 * time.Millisecond

// notifyMailBestEffort sends a short-timeout POST /mail/notify wake-up signal
// after a durable mail.Append succeeds. All errors are ignored so a stopped or
// slow station never fails the durable mail send.
func notifyMailBestEffort(ctx context.Context, client *station.Client) {
	if client == nil {
		return
	}
	nctx, cancel := context.WithTimeout(ctx, notifyMailTimeout)
	defer cancel()
	_ = client.NotifyMail(nctx)
}

func cmdMailSend(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMailSend)
	}
	from := ""
	kind := ""
	var options []string
	replyTo := ""
	by := ""
	allowLong := false
	deliverAtRaw := ""
	inRaw := ""
	jsonOut := false
	pos := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--from":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			from, i = v, next
		case strings.HasPrefix(arg, "--from="):
			from = strings.TrimPrefix(arg, "--from=")
		case arg == "--kind":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			kind, i = v, next
		case strings.HasPrefix(arg, "--kind="):
			kind = strings.TrimPrefix(arg, "--kind=")
		case arg == "--options":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			options = splitCSV(v)
			i = next
		case strings.HasPrefix(arg, "--options="):
			options = splitCSV(strings.TrimPrefix(arg, "--options="))
		case arg == "--re":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			replyTo, i = v, next
		case strings.HasPrefix(arg, "--re="):
			replyTo = strings.TrimPrefix(arg, "--re=")
		case arg == "--by":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			by, i = v, next
		case strings.HasPrefix(arg, "--by="):
			by = strings.TrimPrefix(arg, "--by=")
		case arg == "--allow-long":
			allowLong = true
		case arg == "--deliver-at":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			deliverAtRaw, i = v, next
		case strings.HasPrefix(arg, "--deliver-at="):
			deliverAtRaw = strings.TrimPrefix(arg, "--deliver-at=")
		case arg == "--in":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
				return 2
			}
			inRaw, i = v, next
		case strings.HasPrefix(arg, "--in="):
			inRaw = strings.TrimPrefix(arg, "--in=")
		case arg == "--json":
			jsonOut = true
		case strings.HasPrefix(arg, "-"):
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: unknown option %s\n", arg)
			return 2
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) < 2 {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %s\n", usageMailSend)
		return 2
	}
	if deliverAtRaw != "" && inRaw != "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: mail send: --deliver-at and --in are mutually exclusive")
		return 2
	}
	var deliverAt *time.Time
	if deliverAtRaw != "" {
		t, err := time.Parse(time.RFC3339, deliverAtRaw)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: invalid --deliver-at %q: %v\n", deliverAtRaw, err)
			return 2
		}
		u := t.UTC()
		deliverAt = &u
	} else if inRaw != "" {
		d, err := time.ParseDuration(inRaw)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: invalid --in %q: %v\n", inRaw, err)
			return 2
		}
		u := time.Now().UTC().Add(d)
		deliverAt = &u
	}
	to := pos[0]
	body := strings.Join(pos[1:], " ")
	if findings := hooks.CheckSecrets(body); len(findings) > 0 {
		printSecretRefusal(deps.Stderr, "mail send", findings)
		return 3
	}
	if from == "" {
		from = resolveCallerLineage(ctx, deps)
	}
	stateDir := config.StateDir(deps.Getenv)
	// ADR-0017: pointer-first mail size policy before storing/sending.
	warn, sizeErr := mail.CheckBodySize(body, allowLong)
	if sizeErr != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", sizeErr)
		return 2
	}
	if warn != "" {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %s\n", warn)
	}
	inlineBody, bodyRef, bodyErr := prepareMailBody(stateDir, body)
	if bodyErr != nil {
		if len(body) > mail.MaxBodySize {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", bodyErr)
			return 2
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", bodyErr)
		return 1
	}
	candidate := mail.Message{
		From:      from,
		To:        to,
		Body:      inlineBody,
		BodyRef:   bodyRef,
		Kind:      kind,
		Options:   options,
		ReplyTo:   replyTo,
		By:        by,
		DeliverAt: deliverAt,
	}
	if err := mail.Validate(candidate); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
		return 2
	}

	client := station.NewClient(station.SocketPath(deps.Getenv))
	resp, err := client.SendMail(ctx, station.SendMailRequest{
		From:      from,
		To:        to,
		Body:      inlineBody,
		BodyRef:   bodyRef,
		Kind:      kind,
		Options:   options,
		ReplyTo:   replyTo,
		By:        by,
		DeliverAt: deliverAt,
	})
	if err != nil {
		if !errors.Is(err, station.ErrUnavailable) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", err)
			return 1
		}
		// Fallback directly to durable JSONL mailbox when station daemon is stopped.
		lineageID := to
		if peers, listErr := station.ListPeers(ctx, deps.Client); listErr == nil {
			if p, ok := station.ResolvePeer(peers, to); ok {
				lineageID = station.PeerLineageKey(p)
			}
		}
		cleanID, sanErr := lineage.SanitizeID(lineageID)
		if sanErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", sanErr)
			return 1
		}
		candidate.To = cleanID
		msg, appendErr := mail.Append(stateDir, cleanID, candidate)
		if appendErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail send: %v\n", appendErr)
			return 1
		}
		notifyMailBestEffort(ctx, client)
		resp = station.SendMailResponse{
			SchemaVersion: station.SchemaVersion,
			Message:       msg,
			Delivered:     false,
		}
	}

	if jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(resp)
		return 0
	}
	status := "queued"
	if resp.Delivered {
		status = "delivered"
	}
	_, _ = fmt.Fprintf(deps.Stdout, "%s id=%s to=%s\n", status, resp.Message.ID, resp.Message.To)
	return 0
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func cmdMailInbox(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMailInbox)
	}
	lineageID := ""
	unreadOnly := true
	includeScheduled := false
	textOut := false
	jsonOut := false
	limit := mail.DefaultInboxLimit
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: %v\n", err)
				return 2
			}
			lineageID, i = v, next
		case strings.HasPrefix(arg, "--lineage="):
			lineageID = strings.TrimPrefix(arg, "--lineage=")
		case arg == "--unread":
			unreadOnly = true
		case arg == "--all":
			unreadOnly = false
		case arg == "--include-scheduled":
			includeScheduled = true
		case arg == "--limit":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: %v\n", err)
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: invalid --limit %q\n", v)
				return 2
			}
			limit, i = n, next
		case strings.HasPrefix(arg, "--limit="):
			v := strings.TrimPrefix(arg, "--limit=")
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: invalid --limit %q\n", v)
				return 2
			}
			limit = n
		case arg == "--text":
			textOut = true
		case arg == "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: unknown option %s\n", arg)
			return 2
		}
	}
	if lineageID == "" {
		lineageID = resolveCallerLineage(ctx, deps)
	}
	if lineageID == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: mail inbox: --lineage required when HC_TERMINAL_ID is unset")
		return 2
	}

	stateDir := config.StateDir(deps.Getenv)
	client := station.NewClient(station.SocketPath(deps.Getenv))
	resp, err := client.InboxWithLimit(ctx, lineageID, unreadOnly, limit)
	if err != nil {
		if !errors.Is(err, station.ErrUnavailable) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: %v\n", err)
			return 1
		}
		msgs, directErr := mail.Inbox(stateDir, lineageID, unreadOnly)
		if directErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: %v\n", directErr)
			return 1
		}
		resp = station.InboxResponse{
			SchemaVersion: station.SchemaVersion,
			Lineage:       lineageID,
			Messages:      msgs,
		}
	}

	hiddenScheduled := 0
	if unreadOnly && !includeScheduled {
		now := time.Now().UTC()
		due := make([]mail.Message, 0, len(resp.Messages))
		for _, m := range resp.Messages {
			if mail.IsDue(m, now) {
				due = append(due, m)
			} else {
				hiddenScheduled++
			}
		}
		resp.Messages = due
	}

	// ADR-0029 P0-2: bound the mailbox view. The station slices server-side
	// when it understands `limit`; older daemons and the offline JSONL
	// fallback return everything, so slice here too. readAll is chronological
	// oldest-first, so the kept prefix is the oldest N items (ADR-0017 §2).
	truncated := 0
	if limit > 0 && len(resp.Messages) > limit {
		truncated = len(resp.Messages) - limit
		resp.Messages = resp.Messages[:limit]
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return 0
	}
	if textOut {
		if len(resp.Messages) == 0 {
			printInboxScheduledFooter(deps.Stdout, hiddenScheduled)
			return 0
		}
		alreadyAcked := make(map[string]bool, len(resp.Messages))
		for _, m := range resp.Messages {
			if m.Acked {
				alreadyAcked[strings.TrimSpace(m.ID)] = true
			}
		}
		rendered, shown := mail.FormatTextView(resp.Messages, func(ref string) (string, error) {
			return mail.LoadBody(stateDir, ref)
		})
		_, _ = io.WriteString(deps.Stdout, rendered)
		for _, id := range shown {
			if alreadyAcked[id] {
				continue
			}
			if ackErr := client.Ack(ctx, lineageID, id); ackErr != nil {
				if errors.Is(ackErr, station.ErrUnavailable) {
					if directErr := mail.Ack(stateDir, lineageID, id); directErr != nil {
						_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: warning: mark read %s: %v\n", id, directErr)
					}
				} else {
					_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail inbox: warning: mark read %s: %v\n", id, ackErr)
				}
			}
		}
		printInboxTruncationFooter(deps.Stdout, truncated)
		printInboxScheduledFooter(deps.Stdout, hiddenScheduled)
		return 0
	}
	if len(resp.Messages) == 0 {
		_, _ = fmt.Fprintln(deps.Stdout, "(empty)")
		printInboxScheduledFooter(deps.Stdout, hiddenScheduled)
		return 0
	}
	tw := tabwriter.NewWriter(deps.Stdout, 0, 0, 2, ' ', 0)
	for _, m := range resp.Messages {
		state := "queued"
		if m.Acked {
			state = "acked"
		} else if m.Delivered {
			state = "delivered"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", m.ID, state, dashOr(m.From), m.Body)
	}
	_ = tw.Flush()
	printInboxTruncationFooter(deps.Stdout, truncated)
	printInboxScheduledFooter(deps.Stdout, hiddenScheduled)
	return 0
}

// printInboxTruncationFooter appends the one-line remaining-count footer to
// non-JSON inbox views (ADR-0017 §2 names the command for the rest). --json
// output stays pure JSON with no footer.
func printInboxTruncationFooter(w io.Writer, truncated int) {
	if truncated > 0 {
		_, _ = fmt.Fprintf(w, "... (%d more messages hidden; pass --limit 0 to show all)\n", truncated)
	}
}

func printInboxScheduledFooter(w io.Writer, hidden int) {
	if hidden > 0 {
		_, _ = fmt.Fprintf(w, "... (%d scheduled future message(s) hidden; pass --include-scheduled or --all to view)\n", hidden)
	}
}

func prepareMailBody(stateDir, body string) (inlineBody, bodyRef string, err error) {
	if len(body) > mail.MaxBodySize {
		return "", "", fmt.Errorf("body is %d bytes, exceeds the %d byte limit", len(body), mail.MaxBodySize)
	}
	if len(body) <= mail.InlineBodyLimit {
		return body, "", nil
	}
	ref, err := mail.StoreBody(stateDir, body)
	if err != nil {
		return "", "", err
	}
	return truncateUTF8(body, mail.InlineBodyLimit), ref, nil
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func cmdSweep(ctx context.Context, args []string, deps Deps) int {
	dryRun := false
	worklogDir := strings.TrimSpace(deps.Getenv("WORKLOG_REPO"))
	if worklogDir == "" {
		worklogDir = strings.TrimSpace(deps.Getenv("WORKLOG_DIR"))
	}
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--dry-run":
			dryRun = true
		case arg == "--worklog-dir":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: sweep: %v\n", err)
				return 2
			}
			worklogDir, i = v, next
		case strings.HasPrefix(arg, "--worklog-dir="):
			worklogDir = strings.TrimPrefix(arg, "--worklog-dir=")
		case arg == "--json":
			jsonOut = true
		case arg == "-h", arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet sweep [--dry-run] [--worklog-dir DIR] [--json]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: sweep: unknown option %s\n", arg)
			return 2
		}
	}

	stateDir := config.StateDir(deps.Getenv)
	if worklogDir == "" {
		if cwd, err := deps.Getwd(); err == nil && cwd != "" {
			if isDir(filepath.Join(cwd, "_worklog")) {
				worklogDir = filepath.Join(cwd, "_worklog")
			}
		}
	}
	liveLineages := map[string]bool{}
	var livePeers map[string]bool
	if deps.Client != nil {
		if terms, err := deps.Client.List(ctx, false); err == nil {
			livePeers = map[string]bool{}
			for _, t := range terms {
				if lin := strings.TrimSpace(t.Labels["fleet.lineage"]); lin != "" {
					liveLineages[lin] = true
					livePeers[lin] = true
				}
				if addr := strings.TrimSpace(t.Address); addr != "" {
					livePeers[addr] = true
				}
				if name := strings.TrimSpace(t.Name); name != "" {
					livePeers[name] = true
				}
			}
		}
	}
	rep, err := sweep.Run(sweep.Options{
		DryRun:         dryRun,
		BridgeDir:      filepath.Join(stateDir, "bridge"),
		WorklogDir:     worklogDir,
		StateDir:       stateDir,
		LiveLineages:   liveLineages,
		LivePeers:      livePeers,
		PinnedLineages: pinnedLineagesFromScript(deps),
	})
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: sweep: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}
	_, _ = fmt.Fprintf(
		deps.Stdout,
		"sweep: dry_run=%v notes=%d over_cap=%d trimmed=%d (%dB) stale=%d worklog_over_cap=%d store_areas=%d compacted_mail=%d pruned_mail=%d\n",
		rep.DryRun,
		len(rep.Notes),
		rep.NotesOverCap,
		rep.TrimmedNotes,
		rep.TrimmedBytes,
		rep.StaleCandidates,
		rep.WorklogOverCap,
		len(rep.Store),
		rep.CompactedMail,
		rep.PrunedMail,
	)
	for _, n := range rep.Notes {
		if n.OverCap || n.StaleCandidate || n.Trimmed || len(n.Refusals) > 0 {
			_, _ = fmt.Fprintf(deps.Stdout, "  note %s: %dB over_cap=%v trimmed=%v stale=%v eligible=%d\n", n.Path, n.Bytes, n.OverCap, n.Trimmed, n.StaleCandidate, n.EligibleSections)
		}
	}
	for _, wl := range rep.Worklog {
		if wl.OverCap {
			_, _ = fmt.Fprintf(deps.Stdout, "  worklog %s: %dB (~%d tok) over_cap\n", wl.Path, wl.Bytes, wl.Tokens)
		}
	}
	return 0
}

func cmdMailAck(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMailAck)
	}
	lineageID := ""
	jsonOut := false
	pos := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail ack: %v\n", err)
				return 2
			}
			lineageID, i = v, next
		case strings.HasPrefix(arg, "--lineage="):
			lineageID = strings.TrimPrefix(arg, "--lineage=")
		case arg == "--json":
			jsonOut = true
		case strings.HasPrefix(arg, "-"):
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail ack: unknown option %s\n", arg)
			return 2
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 1 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: mail ack: usage: fleet mail ack <id> [--lineage ID] [--json]")
		return 2
	}
	id := pos[0]
	if lineageID == "" {
		lineageID = resolveCallerLineage(ctx, deps)
	}
	if lineageID == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: mail ack: --lineage required when HC_TERMINAL_ID is unset")
		return 2
	}

	client := station.NewClient(station.SocketPath(deps.Getenv))
	if err := client.Ack(ctx, lineageID, id); err != nil {
		if !errors.Is(err, station.ErrUnavailable) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail ack: %v\n", err)
			return 1
		}
		if directErr := mail.Ack(config.StateDir(deps.Getenv), lineageID, id); directErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: mail ack: %v\n", directErr)
			return 1
		}
	}

	if jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(map[string]any{
			"schema_version": station.SchemaVersion,
			"ok":             true,
			"lineage":        lineageID,
			"id":             id,
		})
	} else {
		_, _ = fmt.Fprintf(deps.Stdout, "acked id=%s lineage=%s\n", id, lineageID)
	}
	return 0
}

func cmdWho(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageWho)
	}
	all := false
	lifecycle := ""
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--all":
			all = true
		case arg == "--lifecycle":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: who: %v\n", err)
				return 2
			}
			lifecycle, i = v, next
		case strings.HasPrefix(arg, "--lifecycle="):
			lifecycle = strings.TrimPrefix(arg, "--lifecycle=")
		case arg == "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: who: unknown option %s\n", arg)
			return 2
		}
	}

	opts := station.PeersOptions{
		Caller:    deps.Getenv("HC_TERMINAL_ID"),
		All:       all,
		Lifecycle: lifecycle,
	}
	peers, err := fetchPeers(ctx, opts, deps)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: who: %v\n", err)
		return 1
	}
	writePeers(deps.Stdout, peers, jsonOut)
	return 0
}

func cmdDiscover(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageDiscover)
	}
	role := ""
	lifecycle := ""
	jsonOut := false
	pos := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--role":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: discover: %v\n", err)
				return 2
			}
			role, i = v, next
		case strings.HasPrefix(arg, "--role="):
			role = strings.TrimPrefix(arg, "--role=")
		case arg == "--lifecycle":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: discover: %v\n", err)
				return 2
			}
			lifecycle, i = v, next
		case strings.HasPrefix(arg, "--lifecycle="):
			lifecycle = strings.TrimPrefix(arg, "--lifecycle=")
		case arg == "--json":
			jsonOut = true
		case strings.HasPrefix(arg, "-"):
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: discover: unknown option %s\n", arg)
			return 2
		default:
			pos = append(pos, arg)
		}
	}
	query := strings.Join(pos, " ")
	opts := station.PeersOptions{
		All:       true,
		Role:      role,
		Lifecycle: lifecycle,
		Query:     query,
	}
	peers, err := fetchPeers(ctx, opts, deps)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: discover: %v\n", err)
		return 1
	}
	writePeers(deps.Stdout, peers, jsonOut)
	return 0
}

func fetchPeers(ctx context.Context, opts station.PeersOptions, deps Deps) ([]station.Peer, error) {
	client := station.NewClient(station.SocketPath(deps.Getenv))
	peers, err := client.Peers(ctx, opts)
	if err == nil {
		return peers, nil
	}
	if !errors.Is(err, station.ErrUnavailable) {
		return nil, err
	}
	allPeers, listErr := station.ListPeers(ctx, deps.Client)
	if listErr != nil {
		return nil, listErr
	}
	return station.FilterPeers(allPeers, opts), nil
}

func writePeers(w io.Writer, peers []station.Peer, jsonOut bool) {
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(peers)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, p := range peers {
		_, _ = fmt.Fprintf(
			tw,
			"%s%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			dashOr(p.Name),
			lifecycleTag(p.Lifecycle),
			dashOr(p.Address),
			dashOr(p.Parent),
			dashOr(p.Lineage),
			dashOr(p.Lane),
			dashOr(p.Harness),
			dashOr(p.State),
		)
	}
	_ = tw.Flush()
}

func cyclePeerStatus(term hc.Terminal) string {
	if term.Status != nil && strings.TrimSpace(term.Status.State) != "" {
		return strings.TrimSpace(term.Status.State)
	}
	if term.Labels != nil {
		if s := strings.TrimSpace(term.Labels["fleet.status"]); s != "" {
			return s
		}
	}
	return ""
}

func isCycleSafeStatus(term hc.Terminal) bool {
	switch strings.ToLower(cyclePeerStatus(term)) {
	case "idle", "done":
		return true
	default:
		return false
	}
}

func resolveSelfIdentity(ctx context.Context, deps Deps) (lineageID, addr string) {
	addr = strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	if addr != "" {
		if term, _, err := deps.Client.Get(ctx, addr); err == nil {
			if l := strings.TrimSpace(term.Labels["fleet.lineage"]); l != "" {
				return l, addr
			}
			if term.Name != "" {
				return term.Name, addr
			}
		}
	}
	if l := strings.TrimSpace(deps.Getenv("FLEET_LINEAGE")); l != "" {
		return l, addr
	}
	return "", addr
}

func cmdReadyToCycle(ctx context.Context, args []string, deps Deps) int {
	note := ""
	worklogSlug := ""
	force := false
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--note":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: %v\n", err)
				return 2
			}
			note, i = v, next
		case strings.HasPrefix(arg, "--note="):
			note = strings.TrimPrefix(arg, "--note=")
		case arg == "--worklog-slug":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: %v\n", err)
				return 2
			}
			worklogSlug, i = v, next
		case strings.HasPrefix(arg, "--worklog-slug="):
			worklogSlug = strings.TrimPrefix(arg, "--worklog-slug=")
		case arg == "--force":
			force = true
		case arg == "--json":
			jsonOut = true
		case arg == "-h" || arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet ready-to-cycle [--note TEXT] [--worklog-slug SLUG] [--force] [--json]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: unknown option %s\n", arg)
			return 2
		}
	}

	lin, addr := resolveSelfIdentity(ctx, deps)
	if lin == "" && addr == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: ready-to-cycle: cannot determine lineage or HC_TERMINAL_ID")
		return 2
	}

	if strings.TrimSpace(note) != "" || strings.TrimSpace(worklogSlug) != "" {
		bLin := lin
		if bLin == "" {
			bLin = addr
		}
		head := ""
		if cwd, err := deps.Getwd(); err == nil && cwd != "" {
			if out, _, code, err := deps.ExecCmd(ctx, "git", "-C", cwd, "rev-parse", "--short", "HEAD"); err == nil && code == 0 {
				head = strings.TrimSpace(string(out))
			}
		}
		n, wErr := bridge.Write(config.StateDir(deps.Getenv), bLin, worklogSlug, head, note)
		if wErr != nil {
			if errors.Is(wErr, bridge.ErrTooLarge) {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: %v\n", wErr)
				return 3
			}
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: write bridge: %v\n", wErr)
			return 1
		}
		if bridge.IsNearCap(n, bridge.MaxBytes) {
			_, _ = fmt.Fprintf(deps.Stderr,
				"fleet: ready-to-cycle: warning: bridge note is at %d/%d bytes (%d%% of %dB cap) — distill durable details into worklog-memory\n",
				n, bridge.MaxBytes, capPercent(n, bridge.MaxBytes), bridge.MaxBytes)
		}
	}

	client := station.NewClient(station.SocketPath(deps.Getenv))
	resp, err := client.ReadyToCycle(ctx, station.ReadyRequest{
		Lineage: lin,
		Address: addr,
		Note:    note,
		Force:   force,
	})
	if err != nil {
		if errors.Is(err, station.ErrBadRequest) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: %v\n", err)
			return 2
		}
		if errors.Is(err, station.ErrUnavailable) {
			_, _ = fmt.Fprintln(deps.Stderr, "fleet: ready-to-cycle: station daemon unavailable (run 'fleet station start' or check 'fleet station status')")
			return 1
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-cycle: %v\n", err)
		return 1
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(resp)
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "ready-to-cycle: ok key=%s cycle_triggered=%v\n", resp.Key, resp.CycleTriggered)
	return 0
}

func cmdReadyToClose(ctx context.Context, args []string, deps Deps) int {
	note := ""
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--note":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-close: %v\n", err)
				return 2
			}
			note, i = v, next
		case strings.HasPrefix(arg, "--note="):
			note = strings.TrimPrefix(arg, "--note=")
		case arg == "--json":
			jsonOut = true
		case arg == "-h" || arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet ready-to-close [--note TEXT] [--json]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-close: unknown option %s\n", arg)
			return 2
		}
	}

	lin, addr := resolveSelfIdentity(ctx, deps)
	if lin == "" && addr == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: ready-to-close: cannot determine lineage or HC_TERMINAL_ID")
		return 2
	}

	// ADR-0024: like ready-to-cycle and busy, ready-to-close requires the live
	// station daemon and has no offline direct-write fallback.
	client := station.NewClient(station.SocketPath(deps.Getenv))
	resp, err := client.ReadyToClose(ctx, station.ReadyCloseRequest{
		Lineage: lin,
		Address: addr,
		Note:    note,
	})
	if err != nil {
		if errors.Is(err, station.ErrBadRequest) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-close: %v\n", err)
			return 2
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: ready-to-close: %v\n", err)
		return 1
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(resp)
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "ready-to-close: ok key=%s\n", resp.Key)
	return 0
}

func cmdBusy(ctx context.Context, args []string, deps Deps) int {
	ttl := ""
	reason := ""
	clear := false
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--ttl":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: busy: %v\n", err)
				return 2
			}
			ttl, i = v, next
		case strings.HasPrefix(arg, "--ttl="):
			ttl = strings.TrimPrefix(arg, "--ttl=")
		case arg == "--reason":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: busy: %v\n", err)
				return 2
			}
			reason, i = v, next
		case strings.HasPrefix(arg, "--reason="):
			reason = strings.TrimPrefix(arg, "--reason=")
		case arg == "--clear":
			clear = true
		case arg == "--json":
			jsonOut = true
		case arg == "-h" || arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet busy [--ttl 10m] [--reason TEXT] [--clear] [--json]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: busy: unknown option %s\n", arg)
			return 2
		}
	}

	if !clear && strings.TrimSpace(ttl) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(ttl))
		if err != nil || d <= 0 || d > station.MaxBusyTTL {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: busy: invalid --ttl %q (must be > 0 and <= %s)\n", ttl, station.MaxBusyTTL)
			return 2
		}
	}

	lin, addr := resolveSelfIdentity(ctx, deps)
	if lin == "" && addr == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: busy: cannot determine lineage or HC_TERMINAL_ID")
		return 2
	}

	client := station.NewClient(station.SocketPath(deps.Getenv))
	resp, err := client.SetBusy(ctx, station.BusyRequest{
		Lineage: lin,
		Address: addr,
		TTL:     ttl,
		Reason:  reason,
		Clear:   clear,
	})
	if err != nil {
		if errors.Is(err, station.ErrBadRequest) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: busy: %v\n", err)
			return 2
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: busy: %v\n", err)
		return 1
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(resp)
		return 0
	}
	if clear {
		_, _ = fmt.Fprintf(deps.Stdout, "busy: cleared key=%s\n", resp.Key)
		return 0
	}
	until := "-"
	if resp.BusyUntil != nil {
		until = resp.BusyUntil.UTC().Format(time.RFC3339)
	}
	_, _ = fmt.Fprintf(deps.Stdout, "busy: ok key=%s until=%s\n", resp.Key, until)
	return 0
}

func cmdBridge(ctx context.Context, args []string, deps Deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet bridge write|read|check [options]")
		return 0
	}
	switch args[0] {
	case "write":
		return cmdBridgeWrite(ctx, args[1:], deps)
	case "read":
		return cmdBridgeRead(ctx, args[1:], deps)
	case "check":
		return cmdBridgeCheck(ctx, args[1:], deps)
	default:
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge: unknown subcommand %q (expected write|read|check)\n", args[0])
		return 2
	}
}

func cmdBridgeWrite(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageBridgeWrite)
	}
	lin := ""
	worklogSlug := ""
	filePath := ""
	useStdin := false
	pos := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: %v\n", err)
				return 2
			}
			lin, i = v, next
		case strings.HasPrefix(arg, "--lineage="):
			lin = strings.TrimPrefix(arg, "--lineage=")
		case arg == "--worklog-slug":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: %v\n", err)
				return 2
			}
			worklogSlug, i = v, next
		case strings.HasPrefix(arg, "--worklog-slug="):
			worklogSlug = strings.TrimPrefix(arg, "--worklog-slug=")
		case arg == "--file":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: %v\n", err)
				return 2
			}
			filePath, i = v, next
		case strings.HasPrefix(arg, "--file="):
			filePath = strings.TrimPrefix(arg, "--file=")
		case arg == "-":
			useStdin = true
		case strings.HasPrefix(arg, "-"):
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: unknown option %s\n", arg)
			return 2
		default:
			pos = append(pos, arg)
		}
	}

	// ADR-0014 §4: bound sub-agents are ephemeral and must not write bridge notes.
	if callerID := strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID")); callerID != "" && deps.Client != nil {
		if term, _, err := deps.Client.Get(ctx, callerID); err == nil {
			if station.DeriveLifecycle(term.Labels, term.DiesWithParent()) == "bound" {
				_, _ = fmt.Fprintln(deps.Stderr, "fleet: bridge write: refused: bound sub-agents cannot write bridge notes (use 'fleet report' or 'fleet mail')")
				return 2
			}
		}
	}

	if lin == "" {
		l, addr := resolveSelfIdentity(ctx, deps)
		lin = l
		if lin == "" {
			lin = addr
		}
	}
	if lin == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: bridge write: missing --lineage (and HC_TERMINAL_ID unset)")
		return 2
	}

	// B2 orchestrator-bridge guard: refuse a non-self write to a LIVE
	// fleet-orchestrator's bridge lineage. A worker running
	// `fleet bridge write --lineage <orch-lineage>` clobbers the orchestrator's
	// handoff note (incident 2026-12-24); only the orchestrator itself may
	// write its own note. bin/handback-preflight.sh still detects a clobber
	// after the fact — this guard prevents it at write time. When no live
	// orchestrator owns the lineage (e.g. the orchestrator is gone, or the
	// lineage is the caller's own worker lineage), the default write path
	// runs unchanged.
	selfLineage, selfAddr := resolveSelfIdentity(ctx, deps)
	if ownerAddr := orchestratorBridgeOwner(ctx, deps, lin); ownerAddr != "" {
		if !selfIsOrchestratorOwner(selfLineage, selfAddr, lin, ownerAddr) {
			_, _ = fmt.Fprintf(deps.Stderr,
				"fleet: bridge write: refused: lineage %q is the orchestrator %s's bridge; "+
					"workers must not clobber it (incident 2026-12-24)\n",
				lin, ownerAddr)
			return 2
		}
	}

	var body string
	switch {
	case filePath != "":
		raw, err := os.ReadFile(filePath)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: read %s: %v\n", filePath, err)
			return 2
		}
		body = string(raw)
	case useStdin || len(pos) == 0:
		raw, err := io.ReadAll(io.LimitReader(deps.Stdin, 1<<20))
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: read stdin: %v\n", err)
			return 1
		}
		body = string(raw)
	default:
		body = strings.Join(pos, " ")
	}
	if findings := hooks.CheckSecrets(body); len(findings) > 0 {
		printSecretRefusal(deps.Stderr, "bridge write", findings)
		return 3
	}

	head := ""
	if cwd, err := deps.Getwd(); err == nil && cwd != "" {
		if out, _, code, err := deps.ExecCmd(ctx, "git", "-C", cwd, "rev-parse", "--short", "HEAD"); err == nil && code == 0 {
			head = strings.TrimSpace(string(out))
		}
	}

	n, err := bridge.Write(config.StateDir(deps.Getenv), lin, worklogSlug, head, body)
	if err != nil {
		if errors.Is(err, bridge.ErrTooLarge) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: %v\n", err)
			return 3
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge write: %v\n", err)
		return 2
	}
	// ADR-0011 §3-4: non-fatal 80% soft warning; the hard cap is unchanged
	// and the exit code stays 0.
	if bridge.IsNearCap(n, bridge.MaxBytes) {
		_, _ = fmt.Fprintf(deps.Stderr,
			"fleet: bridge write: warning: %s is at %d/%d bytes (%d%% of %dB cap) — distill durable details into worklog-memory\n",
			lin, n, bridge.MaxBytes, capPercent(n, bridge.MaxBytes), bridge.MaxBytes)
	}
	_, _ = fmt.Fprintf(deps.Stdout, "bridge: wrote %s (%d/%d bytes)\n", lin, n, bridge.MaxBytes)
	return 0
}

// capPercent reports byteCount against max as a ceiling percentage so a note
// at the 80% threshold reads as 80%, not 79%.
func capPercent(byteCount, maxBytes int) int {
	return (byteCount*100 + maxBytes - 1) / maxBytes
}

func cmdBridgeRead(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageBridgeRead)
	}
	lin := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge read: %v\n", err)
				return 2
			}
			lin, i = v, next
		case strings.HasPrefix(arg, "--lineage="):
			lin = strings.TrimPrefix(arg, "--lineage=")
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge read: unknown option %s\n", arg)
			return 2
		}
	}
	if lin == "" {
		l, addr := resolveSelfIdentity(ctx, deps)
		lin = l
		if lin == "" {
			lin = addr
		}
	}
	if lin == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: bridge read: missing --lineage (and HC_TERMINAL_ID unset)")
		return 2
	}

	content, _, err := bridge.Read(config.StateDir(deps.Getenv), lin)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			_, _ = fmt.Fprintf(deps.Stderr, "bridge: absent (%s)\n", lin)
			return 1
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge read: %v\n", err)
		return 1
	}
	_, _ = io.WriteString(deps.Stdout, content)
	return 0
}

func cmdBridgeCheck(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageBridgeCheck)
	}
	lin := ""
	filePath := ""
	checkAll := false
	maxBytes := bridge.MaxBytes
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--lineage":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: %v\n", err)
				return 2
			}
			lin, i = v, next
		case strings.HasPrefix(arg, "--lineage="):
			lin = strings.TrimPrefix(arg, "--lineage=")
		case arg == "--path":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: %v\n", err)
				return 2
			}
			filePath, i = v, next
		case strings.HasPrefix(arg, "--path="):
			filePath = strings.TrimPrefix(arg, "--path=")
		case arg == "--all":
			checkAll = true
		case arg == "--max-bytes":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: %v\n", err)
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: invalid --max-bytes %q\n", v)
				return 2
			}
			maxBytes, i = n, next
		case strings.HasPrefix(arg, "--max-bytes="):
			v := strings.TrimPrefix(arg, "--max-bytes=")
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: invalid --max-bytes %q\n", v)
				return 2
			}
			maxBytes = n
		case arg == "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: unknown option %s\n", arg)
			return 2
		}
	}

	var results []bridge.CheckResult
	stateDir := config.StateDir(deps.Getenv)
	switch {
	case filePath != "":
		results = []bridge.CheckResult{bridge.CheckFile(filePath, maxBytes)}
	case checkAll:
		var err error
		results, err = bridge.CheckAll(stateDir, maxBytes)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: %v\n", err)
			return 1
		}
	default:
		if lin == "" {
			l, addr := resolveSelfIdentity(ctx, deps)
			lin = l
			if lin == "" {
				lin = addr
			}
		}
		if lin == "" {
			_, _ = fmt.Fprintln(deps.Stderr, "fleet: bridge check: provide --lineage, --path, or --all")
			return 2
		}
		p, err := bridge.Path(stateDir, lin)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: bridge check: %v\n", err)
			return 2
		}
		r := bridge.CheckFile(p, maxBytes)
		r.Lineage = lin
		results = []bridge.CheckResult{r}
	}

	rc := 0
	for _, r := range results {
		switch r.State {
		case bridge.StateOverCap:
			rc = 3
		case bridge.StateUnknown:
			if rc == 0 {
				rc = 1
			}
		}
	}

	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
		return rc
	}
	if len(results) == 0 {
		_, _ = fmt.Fprintln(deps.Stdout, "bridge: absent (no notes)")
		return 0
	}
	tw := tabwriter.NewWriter(deps.Stdout, 0, 0, 2, ' ', 0)
	for _, r := range results {
		_, _ = fmt.Fprintf(tw, "%s\t%d/%d\t%s\t%s\n", r.State, r.ByteCount, r.MaxBytes, r.Path, r.Detail)
	}
	_ = tw.Flush()
	// ADR-0011 §3-4: near-cap is a non-fatal stderr warning (exit stays 0);
	// over-cap keeps exit 3 and adds the actionable distillation hint.
	for _, r := range results {
		if r.NearCap {
			_, _ = fmt.Fprintf(deps.Stderr,
				"fleet: bridge check: warning: %s is at %d/%d bytes (%d%% of %dB cap) — distill durable details into worklog-memory\n",
				r.Path, r.ByteCount, r.MaxBytes, capPercent(r.ByteCount, r.MaxBytes), r.MaxBytes)
		}
	}
	if rc == 3 {
		_, _ = fmt.Fprintf(deps.Stderr,
			"fleet: bridge check: note exceeds %dB cap — distill details into worklog-memory and rewrite via 'fleet bridge write' (or run 'fleet sweep')\n",
			bridge.MaxBytes)
	}
	return rc
}

func cmdMerge(ctx context.Context, args []string, deps Deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet merge enqueue|list|run|drop [options]")
		return 0
	}
	switch args[0] {
	case "enqueue":
		return cmdMergeEnqueue(ctx, args[1:], deps)
	case "list":
		return cmdMergeList(args[1:], deps)
	case "run":
		return cmdMergeRun(ctx, args[1:], deps)
	case "drop":
		return cmdMergeDrop(args[1:], deps)
	default:
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge: unknown subcommand %q (expected enqueue|list|run|drop)\n", args[0])
		return 2
	}
}

func cmdMergeEnqueue(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMergeEnqueue)
	}
	return runMergeEnqueueWithAutoland(ctx, args, deps)
}

func cmdMergeList(args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMergeList)
	}
	jsonOut := false
	for _, arg := range args {
		switch arg {
		case "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge list: unknown option %s\n", arg)
			return 2
		}
	}
	repoDir, err := deps.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge list: getwd: %v\n", err)
		return 1
	}
	items, err := merge.List(config.StateDir(deps.Getenv), repoDir)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge list: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(items)
		return 0
	}
	if len(items) == 0 {
		_, _ = fmt.Fprintln(deps.Stdout, "merge queue: empty")
		return 0
	}
	tw := tabwriter.NewWriter(deps.Stdout, 0, 0, 2, ' ', 0)
	for _, it := range items {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", it.ID, it.Status, it.Branch, len(it.Files), it.Base)
	}
	_ = tw.Flush()
	return 0
}

func cmdMergeRun(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMergeRun)
	}
	base := merge.DefaultBase
	checkCmd := ""
	notifyLineage := ""
	space := ""
	pruneWorktree := false
	dryRun := false
	jsonOut := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--base":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: %v\n", err)
				return 2
			}
			base, i = v, next
		case strings.HasPrefix(arg, "--base="):
			base = strings.TrimPrefix(arg, "--base=")
		case arg == "--check":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: %v\n", err)
				return 2
			}
			checkCmd, i = v, next
		case strings.HasPrefix(arg, "--check="):
			checkCmd = strings.TrimPrefix(arg, "--check=")
		case arg == "--notify":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: %v\n", err)
				return 2
			}
			notifyLineage, i = v, next
		case strings.HasPrefix(arg, "--notify="):
			notifyLineage = strings.TrimPrefix(arg, "--notify=")
		case arg == "--space":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: %v\n", err)
				return 2
			}
			space, i = v, next
		case strings.HasPrefix(arg, "--space="):
			space = strings.TrimPrefix(arg, "--space=")
		case arg == "--prune-worktree":
			pruneWorktree = true
		case arg == "--dry-run":
			dryRun = true
		case arg == "--json":
			jsonOut = true
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: unknown option %s\n", arg)
			return 2
		}
	}
	repoDir, err := deps.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: getwd: %v\n", err)
		return 1
	}
	res, err := merge.Run(ctx, merge.RunOptions{
		RepoDir:  repoDir,
		StateDir: config.StateDir(deps.Getenv),
		Base:     base,
		CheckCmd: checkCmd,
		DryRun:   dryRun,
	})
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: %v\n", err)
		return 1
	}

	if !dryRun {
		stateDir := config.StateDir(deps.Getenv)
		syncBoardCardsAfterMerge(stateDir, res.MergedItems, res.Isolated, deps.Stderr)
		if pruneWorktree && len(res.MergedItems) > 0 {
			pruneMergedWorktrees(ctx, repoDir, res.MergedItems, deps.Stderr)
		}
		targetLineage := resolveMergeNotifyLineage(notifyLineage, deps.Getenv)
		if targetLineage != "" && len(res.Isolated) > 0 {
			escalateIsolatedItems(ctx, targetLineage, resolveMergeSpace(repoDir, space), res.Isolated, deps)
		}
	}

	rc := 0
	if len(res.Isolated) > 0 {
		rc = 3
	}
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return rc
	}
	_, _ = fmt.Fprintf(deps.Stdout, "merge run: base=%s dry_run=%v disjoint=%v gate_runs=%d merged=%d isolated=%d\n",
		res.Base, res.DryRun, res.Disjoint, res.GateRuns, len(res.Merged), len(res.Isolated))
	for _, iso := range res.Isolated {
		_, _ = fmt.Fprintf(deps.Stdout, "  isolated: %s (%s) status=%s base_sha=%s worktree=%s\n",
			iso.Branch, iso.ID, iso.Status, iso.BaseSHA, iso.Worktree)
		if len(iso.ConflictFiles) > 0 {
			_, _ = fmt.Fprintf(deps.Stdout, "    conflict_files: %s\n", strings.Join(iso.ConflictFiles, ", "))
		}
		if iso.CheckCmd != "" {
			codeStr := "unknown"
			if iso.ExitCode != nil {
				codeStr = fmt.Sprintf("%d", *iso.ExitCode)
			}
			_, _ = fmt.Fprintf(deps.Stdout, "    check_cmd: %s (exit %s)\n", iso.CheckCmd, codeStr)
		}
		if iso.StdoutTail != "" {
			_, _ = fmt.Fprintf(deps.Stdout, "    stdout_tail: %s\n", strings.ReplaceAll(iso.StdoutTail, "\n", "\n      "))
		}
		if iso.StderrTail != "" {
			_, _ = fmt.Fprintf(deps.Stdout, "    stderr_tail: %s\n", strings.ReplaceAll(iso.StderrTail, "\n", "\n      "))
		}
		if iso.Escalation != nil {
			_, _ = fmt.Fprintf(deps.Stdout, "    escalation: action=%s reason=%s prompt=%q\n",
				iso.Escalation.Action, iso.Escalation.Reason, iso.Escalation.SuggestedPrompt)
		}
	}
	return rc
}

func syncBoardCardsAfterMerge(stateDir string, merged []merge.Item, isolated []merge.IsolatedItem, stderr io.Writer) {
	hasCard := false
	for _, it := range merged {
		if strings.TrimSpace(it.CardID) != "" {
			hasCard = true
			break
		}
	}
	if !hasCard {
		for _, iso := range isolated {
			if strings.TrimSpace(iso.CardID) != "" {
				hasCard = true
				break
			}
		}
	}
	if !hasCard {
		return
	}

	logExists := false
	if _, err := os.Stat(filepath.Join(stateDir, board.LogFilename)); err == nil {
		logExists = true
	}
	snapExists := false
	if _, err := os.Stat(filepath.Join(stateDir, board.SnapshotFilename)); err == nil {
		snapExists = true
	}
	if !logExists && !snapExists {
		_, _ = fmt.Fprintf(stderr, "fleet: merge run: warning: board not found in %s; skipping card status updates\n", stateDir)
		return
	}

	b, err := board.Open(stateDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fleet: merge run: warning: open board in %s failed: %v\n", stateDir, err)
		return
	}
	for _, it := range merged {
		cardID := strings.TrimSpace(it.CardID)
		if cardID == "" {
			continue
		}
		if _, err := b.Move(cardID, board.ColumnDone); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: merge run: warning: move board card %s to %s failed: %v\n", cardID, board.ColumnDone, err)
		}
	}
	for _, iso := range isolated {
		cardID := strings.TrimSpace(iso.CardID)
		if cardID == "" {
			continue
		}
		if _, err := b.Move(cardID, board.ColumnBlocked); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: merge run: warning: move board card %s to %s failed: %v\n", cardID, board.ColumnBlocked, err)
		}
	}
}

func resolveMainWorktree(ctx context.Context, repoDir string) string {
	cmd := exec.CommandContext(ctx, "git", "worktree", "list", "--porcelain")
	cmd.Dir = repoDir
	out, err := cmd.Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "worktree ") {
				wt := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
				if resolved, err := filepath.EvalSymlinks(wt); err == nil {
					return resolved
				}
				return filepath.Clean(wt)
			}
		}
	}
	clean := filepath.Clean(repoDir)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

func pruneMergedWorktrees(ctx context.Context, repoDir string, merged []merge.Item, stderr io.Writer) {
	if len(merged) == 0 {
		return
	}
	mainWT := resolveMainWorktree(ctx, repoDir)
	seen := map[string]bool{}
	for _, it := range merged {
		wt := strings.TrimSpace(it.Worktree)
		if wt == "" {
			continue
		}
		info, err := os.Stat(wt)
		if err != nil {
			if !os.IsNotExist(err) {
				_, _ = fmt.Fprintf(stderr, "fleet: merge run: warning: stat worktree %s failed: %v\n", wt, err)
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		resolved := filepath.Clean(wt)
		if r, err := filepath.EvalSymlinks(resolved); err == nil {
			resolved = r
		}
		if resolved == mainWT {
			continue
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		cmd := exec.CommandContext(ctx, "git", "worktree", "remove", resolved)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleet: merge run: warning: git worktree remove %s failed: %v: %s\n", resolved, err, strings.TrimSpace(string(out)))
		}
	}
}

func cmdMergeDrop(args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageMergeDrop)
	}
	jsonOut := false
	pos := []string{}
	for _, arg := range args {
		switch {
		case arg == "--json":
			jsonOut = true
		case strings.HasPrefix(arg, "-"):
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge drop: unknown option %s\n", arg)
			return 2
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 1 {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: merge drop: expected <id>")
		return 2
	}
	repoDir, err := deps.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge drop: getwd: %v\n", err)
		return 1
	}
	if err := merge.Drop(config.StateDir(deps.Getenv), repoDir, pos[0]); err != nil {
		if errors.Is(err, merge.ErrNotFound) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge drop: %v\n", err)
			return 2
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge drop: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(deps.Stdout)
		_ = enc.Encode(map[string]any{"ok": true, "dropped": pos[0]})
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "dropped %s\n", pos[0])
	return 0
}

func envWithoutKey(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func cmdLayout(ctx context.Context, args []string, deps Deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet layout pin-left|rename|new-space [options]")
		_, _ = fmt.Fprintln(deps.Stdout, "  pin-left [--space ID] [--addr ADDR] [--all] [--json]")
		_, _ = fmt.Fprintln(deps.Stdout, "  rename [--addr ADDR | --all] [--name NAME] [--space ID] [--force] [--json]")
		_, _ = fmt.Fprintln(deps.Stdout, "  new-space <name> [--id ID] [--json]")
		return 0
	}
	switch args[0] {
	case "pin-left":
		return cmdLayoutPinLeft(ctx, args[1:], deps)
	case "rename":
		return cmdLayoutRename(ctx, args[1:], deps)
	case "new-space":
		return cmdLayoutNewSpace(ctx, args[1:], deps)
	default:
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout: unknown subcommand %q (expected pin-left, rename, or new-space)\n", args[0])
		return 2
	}
}

type layoutNewSpaceResult struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func cmdLayoutNewSpace(ctx context.Context, args []string, deps Deps) int {
	var (
		spaceID string
		jsonOut bool
		posArgs []string
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--id":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout new-space: %v\n", err)
				return 2
			}
			spaceID, i = v, next
		case strings.HasPrefix(arg, "--id="):
			spaceID = strings.TrimPrefix(arg, "--id=")
		case arg == "--json":
			jsonOut = true
		case arg == "-h" || arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet layout new-space <name> [--id ID] [--json]")
			return 0
		case strings.HasPrefix(arg, "-"):
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout new-space: unknown option %s\n", arg)
			return 2
		default:
			posArgs = append(posArgs, arg)
		}
	}
	if len(posArgs) != 1 || strings.TrimSpace(posArgs[0]) == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: layout new-space: provide a non-empty space name")
		return 2
	}
	name := strings.TrimSpace(posArgs[0])
	createdID, err := hc.CreateSpace(ctx, deps.Client, spaceID, name)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout new-space: %v\n", err)
		return 1
	}
	if jsonOut {
		b, err := json.Marshal(layoutNewSpaceResult{ID: createdID, Name: name})
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout new-space: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(deps.Stdout, string(b))
		return 0
	}
	_, _ = fmt.Fprintln(deps.Stdout, createdID)
	return 0
}

type layoutRenameResult struct {
	Space   string `json:"space,omitempty"`
	Address string `json:"address"`
	Lineage string `json:"lineage,omitempty"`
	Name    string `json:"name,omitempty"`
	Changed bool   `json:"changed"`
	Error   string `json:"error,omitempty"`
}

func cmdLayoutRename(ctx context.Context, args []string, deps Deps) int {
	var (
		spaceFilter string
		addrFlag    string
		nameFlag    string
		allFlag     bool
		forceFlag   bool
		jsonOut     bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--space":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout rename: %v\n", err)
				return 2
			}
			spaceFilter, i = v, next
		case strings.HasPrefix(arg, "--space="):
			spaceFilter = strings.TrimPrefix(arg, "--space=")
		case arg == "--addr":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout rename: %v\n", err)
				return 2
			}
			addrFlag, i = v, next
		case strings.HasPrefix(arg, "--addr="):
			addrFlag = strings.TrimPrefix(arg, "--addr=")
		case arg == "--name":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout rename: %v\n", err)
				return 2
			}
			nameFlag, i = v, next
		case strings.HasPrefix(arg, "--name="):
			nameFlag = strings.TrimPrefix(arg, "--name=")
		case arg == "--all":
			allFlag = true
		case arg == "--force":
			forceFlag = true
		case arg == "--json":
			jsonOut = true
		case arg == "-h", arg == "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet layout rename [--addr ADDR | --all] [--name NAME] [--space ID] [--force] [--json]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout rename: unknown option %s\n", arg)
			return 2
		}
	}

	if allFlag {
		liveTerms, err := deps.Client.List(ctx, false)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout rename: %v\n", err)
			return 1
		}
		stateDir := config.StateDir(deps.Getenv)
		results := make([]layoutRenameResult, 0)
		rc := 0
		for _, t := range liveTerms {
			if t.Address != "" && len(t.Labels) == 0 {
				if full, _, err := deps.Client.Get(ctx, t.Address); err == nil {
					t = full
				}
			}
			if !isFleetName(t.Name) && t.Labels["fleet"] != "1" {
				continue
			}
			if t.Address == "" {
				continue
			}
			linID := t.Labels["fleet.lineage"]
			if linID == "" {
				linID = t.Name
			}
			if linID != "" {
				if retired, err := lineage.RetiredAddresses(stateDir, linID); err == nil && retired[t.Address] {
					continue
				}
			}
			space := t.Labels["herdr.space"]
			if spaceFilter != "" && space != spaceFilter {
				continue
			}
			seq := 1
			if linID != "" {
				if history, err := lineage.ReadHistory(stateDir, linID); err == nil {
					seq = len(history) + 1
				}
			}
			shortLane := strings.TrimPrefix(t.Labels["fleet.lane"], "fleet-")
			base := hc.DefaultTabBaseName(linID, shortLane, t.Name)
			want := hc.FormatTabName(base, seq)
			nameFn := func(existing string) string {
				if !forceFlag && strings.TrimSpace(existing) != "" {
					return existing
				}
				return want
			}
			changed, err := hc.SetTabName(ctx, deps.Client, space, t.Address, nameFn)
			res := layoutRenameResult{
				Space:   space,
				Address: t.Address,
				Lineage: linID,
				Name:    want,
				Changed: changed,
			}
			if err != nil {
				res.Error = err.Error()
				rc = 1
			}
			results = append(results, res)
		}
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(results)
			return rc
		}
		for _, res := range results {
			if res.Error != "" {
				_, _ = fmt.Fprintf(deps.Stderr, "rename %s (space=%s): %s\n", res.Address, dashOr(res.Space), res.Error)
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "renamed %s -> %q (space=%s, changed=%t)\n", res.Address, res.Name, dashOr(res.Space), res.Changed)
			}
		}
		return rc
	}

	addr := strings.TrimSpace(addrFlag)
	if addr == "" {
		addr = strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	}
	if addr == "" || strings.TrimSpace(nameFlag) == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: layout rename: provide --addr ADDR --name NAME, or pass --all")
		return 2
	}
	space := strings.TrimSpace(spaceFilter)
	if term, _, err := deps.Client.Get(ctx, addr); err == nil {
		if term.Address != "" {
			addr = term.Address
		}
		if space == "" {
			space = term.Labels["herdr.space"]
		}
	}
	want := nameFlag
	changed, err := hc.SetTabName(ctx, deps.Client, space, addr, func(string) string { return want })
	if err != nil {
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(layoutRenameResult{
				Space:   space,
				Address: addr,
				Name:    want,
				Changed: false,
				Error:   err.Error(),
			})
			return 1
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout rename: %v\n", err)
		return 1
	}
	if jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(layoutRenameResult{
			Space:   space,
			Address: addr,
			Name:    want,
			Changed: changed,
		})
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "renamed %s -> %q (space=%s, changed=%t)\n", addr, want, dashOr(space), changed)
	return 0
}

type layoutPinResult struct {
	Space   string `json:"space,omitempty"`
	Address string `json:"address"`
	OldAddr string `json:"old_address,omitempty"`
	Lineage string `json:"lineage,omitempty"`
	Changed bool   `json:"changed"`
	Error   string `json:"error,omitempty"`
}

func cmdLayoutPinLeft(ctx context.Context, args []string, deps Deps) int {
	var (
		spaceFilter string
		addrFlag    string
		allFlag     bool
		jsonOut     bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--space":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout pin-left: %v\n", err)
				return 2
			}
			spaceFilter, i = v, next
		case "--addr":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout pin-left: %v\n", err)
				return 2
			}
			addrFlag, i = v, next
		case "--all":
			allFlag = true
		case "--json":
			jsonOut = true
		case "-h", "--help":
			_, _ = fmt.Fprintln(deps.Stdout, "usage: fleet layout pin-left [--space ID] [--addr ADDR] [--all] [--json]")
			return 0
		default:
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout pin-left: unknown option %s\n", arg)
			return 2
		}
	}

	if allFlag {
		liveTerms, err := deps.Client.List(ctx, false)
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout pin-left: %v\n", err)
			return 1
		}
		stateDir := config.StateDir(deps.Getenv)
		results := make([]layoutPinResult, 0)
		rc := 0
		for _, t := range liveTerms {
			if t.Address != "" && len(t.Labels) == 0 {
				if full, _, err := deps.Client.Get(ctx, t.Address); err == nil {
					t = full
				}
			}
			if t.Labels["fleet.lane"] != "fleet-orchestrator" && t.Labels["fleet.gen"] != "0" {
				continue
			}
			if t.Address == "" {
				continue
			}
			linID := t.Labels["fleet.lineage"]
			if linID == "" {
				linID = t.Name
			}
			if linID != "" {
				if retired, err := lineage.RetiredAddresses(stateDir, linID); err == nil && retired[t.Address] {
					continue
				}
			}
			space := t.Labels["herdr.space"]
			if spaceFilter != "" && space != spaceFilter {
				continue
			}
			oldAddr := ""
			if linID != "" {
				if entries, err := lineage.ReadHistory(stateDir, linID); err == nil {
					for j := len(entries) - 1; j >= 0; j-- {
						cand := strings.TrimSpace(entries[j].OldAddress)
						if cand != "" && cand != t.Address {
							oldAddr = cand
							break
						}
					}
				}
			}
			changed, err := hc.PinOrchestratorLeft(ctx, deps.Client, space, t.Address, oldAddr)
			res := layoutPinResult{
				Space:   space,
				Address: t.Address,
				OldAddr: oldAddr,
				Lineage: linID,
				Changed: changed,
			}
			if err != nil {
				res.Error = err.Error()
				rc = 1
			}
			results = append(results, res)
		}
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(results)
			return rc
		}
		for _, res := range results {
			if res.Error != "" {
				_, _ = fmt.Fprintf(deps.Stderr, "pin-left %s (space=%s): %s\n", res.Address, dashOr(res.Space), res.Error)
			} else {
				_, _ = fmt.Fprintf(deps.Stdout, "pinned %s left (space=%s, old=%s, changed=%t)\n", res.Address, dashOr(res.Space), dashOr(res.OldAddr), res.Changed)
			}
		}
		return rc
	}

	addr := strings.TrimSpace(addrFlag)
	if addr == "" {
		addr = strings.TrimSpace(deps.Getenv("HC_TERMINAL_ID"))
	}
	if addr == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: layout pin-left: provide --addr ADDR, set HC_TERMINAL_ID, or pass --all")
		return 2
	}
	space := strings.TrimSpace(spaceFilter)
	if space == "" {
		if term, _, err := deps.Client.Get(ctx, addr); err == nil {
			space = term.Labels["herdr.space"]
		}
	}
	changed, err := hc.PinOrchestratorLeft(ctx, deps.Client, space, addr, "")
	if err != nil {
		if jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(layoutPinResult{
				Space:   space,
				Address: addr,
				Changed: false,
				Error:   err.Error(),
			})
			return 1
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: layout pin-left: %v\n", err)
		return 1
	}
	if jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(layoutPinResult{
			Space:   space,
			Address: addr,
			Changed: changed,
		})
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "pinned %s left (space=%s, changed=%t)\n", addr, dashOr(space), changed)
	return 0
}
