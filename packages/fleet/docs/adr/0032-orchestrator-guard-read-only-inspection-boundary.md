# 0032: Orchestrator pre-tool guard read-only inspection boundary

Status: Accepted.

## Context

**Disposition: NEW ADR extending [ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) (Accepted) and [ADR-0030](0030-fleet-retro-skill-and-session-lessons.md) (Accepted)** (`adr-overlap --query` returned `NEW`, highest match ADR-0030 at score `1.53`).

An earlier guard hardening ("B1") path-scoped orchestrator read tools (`kindRead` / `evaluateRead`) and shell read commands (`cat`, `head`, `tail`, `wc`, `grep`, `rg`, `zg`, `find`, and `git show`/`diff`/`log` with path args) to scratch roots (`/tmp`, fleet state, Antigravity brain) to force codebase reads into worker lanes.

In live orchestration, blocking direct read-only inspection caused high friction without improving safety:

- Orchestrators had to spawn a worker just to inspect a config file, check a test failure, verify a git path, or read a short ADR before writing an accurate worker brief.
- Registering `read_file`/`view_file`/`grep`/`glob`/`search` in every harness's pre-tool hook matcher paid a subprocess hook invocation on every read call.
- Blocking `git ls-files` and read-only `zg` queries pushed orchestrators toward noisier shell workarounds.

## Decision

Set the `fleet-orchestrator` pre-tool guard boundary at **mutations, blocking commands, and network/web fetches**, while permitting direct read-only local inspection (`632ad20`).

### 1. Direct read-only LLM tools (`packages/fleet/internal/hooks/hooks.go`)

- `evaluateRead` returns `DecisionAllow` for `kindRead` tools (`read_file`, `read`, `view_file`, `grep`, `glob`, `search`, etc.) across repository paths, `/tmp`, `~/.config`, and `~/.gemini`.
- Direct writes and edits (`kindEdit` / `evaluateEdit`) remain restricted to `pathAllowed` scratch roots; repo edits must still be delegated to worker lanes.

### 2. Hook installer matchers (`packages/fleet/internal/hooks/install.go`)

- Remove pure read tools from installed pre-tool hook matchers across all harnesses (`agy`, `claude`, `gemini`, and `opencode` `GUARDED_TOOLS`), eliminating hook overhead on read-only calls.
- Keep write/edit tools, shell tools (`run_command`, `Bash`, `run_shell_command`, `bash`), and web tools (`search_web`, `read_url_content`, `WebSearch`, `WebFetch`, `web_search`, `web_fetch`, `webfetch`, `websearch`) guarded.

### 3. Read-only shell inspection vs mutating/blocking forms (`packages/fleet/internal/hooks/hooks.go`)

- Move `cat`, `head`, `wc`, `grep`, and `rg` into `approvedStandalone`, and remove the B1 path-scoping helpers (`shellReadTools`, `shellReadPathAllowed`, `findRootAllowed`, `looksLikePath`, and `git show`/`diff`/`log` path restrictions).
- Add `ls-files` to `gitReadOnly` alongside `status`, `diff`, `log`, `show`, `branch`, and `rev-parse`.
- Allow read-only `zg` queries in `segmentAllowed`, while explicitly denying `zg index` because it mutates `.zvec-grep/`.
- Preserve existing safety blocks: `tail -f` / `--follow` (blocks orchestrator turn), `find -delete` / `-exec` (mutates filesystem), non-scratch output redirects, destructive/mutating shell commands, and unapproved `fleet` subcommands.

## Cross-references

- **[ADR-0021](0021-tab-naming-command-tabs-and-deterministic-telemetry.md) (Accepted):** `fleetOrchestratorAllowed["run"]` and `TestOrchestratorTemplateMatchesGuard` remain unchanged.
- **[ADR-0030](0030-fleet-retro-skill-and-session-lessons.md) (Accepted):** session lessons on pre-tool guard friction and zero-LLM inspection workflows.
- **[ADR-0008](0008-script-first-context-budget-and-stateless-respawn.md) (Accepted):** context-budget discipline continues to bound orchestrator turns independently of read-tool blocking.

## Alternatives and consequences

- **Keep B1 path-scoped read blocking:** forces extra worker spawns and latency for routine triage and brief-writing without preventing any repository mutation.
- **Remove shell guards altogether:** rejected; orchestrators must still be blocked from mutating tracked files, running `zg index`, blocking turns on `tail -f`, or executing destructive commands.
- **Consequence:** orchestrators can verify exact files, symbols, and configs directly before delegating edits, with zero hook subprocess cost on native read tools, while mutation and blocking boundaries stay mechanically enforced.

## Evidence / History

- `632ad20` — `fix(fleet): allow direct read-only inspection in orchestrator guard` (`packages/fleet/internal/hooks/hooks.go`, `hooks_test.go`, `install.go`, `install_test.go`).
- Tests:
  - `packages/fleet/internal/hooks/hooks_test.go`: updated orchestrator guard cases verifying direct read tools, read-only `zg`/`git ls-files`, and continued denial of edits, `zg index`, `tail -f`, `find -delete`/`-exec`, and mutating commands.
  - `packages/fleet/internal/hooks/install_test.go`: `TestInstall_MatchersCoverWebAndExcludeReadTools`.
