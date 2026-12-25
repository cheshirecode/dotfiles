# Task routing reference

Read this file for `/which-model <task prose or capability>`. Apply the root availability gate first. Read `catalog.md` as well only when the request needs exact/current model or harness information.

## Routing heuristics

### 0. Lane definitions by harness

Read only the subsection for the harness in play. Lanes are not portable between
harnesses: the model ids differ, and so does whether a route can actually be
selected.

#### Antigravity (agy) / Gemini

In Antigravity (`agy`), `invoke_subagent` exposes an enforceable `Model`
selector for delegated subagents. Passing an alias or exact lineup name
overrides the parent model for that child; omitting it (or passing `inherit`)
reuses the parent session model.

**Gemini Pro subscription routing bias:** When `agy` is active under a Gemini
Pro subscription, Gemini lanes carry zero marginal API cost inside plan quota.
Prefer Gemini lanes first for matching capability tiers and reserve metered
external API routes for cross-family diversity or capabilities Gemini cannot
cover. Per-token prices and context windows are unverified here and left null
in the catalog — do not invent dollar quotes.

**`invoke_subagent` aliases:**

| Lane | `Model` alias | Maps to | When to pick |
| --- | --- | --- | --- |
| **mechanical search / parallel voter** | `flash_lite` | `Gemini Carbon (Low)` | inventory/grep, Stage 3 council discussion, Stage 5 parallel council voters |
| **routine coding / research angles** | `flash` | `Gemini Helium (Medium)` | targeted edits, bounded reviews, Stage 1 council research angles |
| **planning / synthesis / orchestration** | `pro` | `Gemini Neon (High)` | architecture, large refactors, cross-context judgment, conflict resolution |
| **parent default** | `inherit` | active parent model | continue with the active session model |

**Full Gemini lineup (`--env agy` snapshot, reviewed 2026-12-24):**

| Family | Thinking levels | Tier / role | Primary task fit |
| --- | --- | --- | --- |
| **Gemini Carbon** | `Low`, `Medium`, `High` | lighter / faster | mechanical search, parallel voting, quick edits, high-volume sweeps |
| **Gemini Helium** | `Low`, `Medium`, `High`, `XHigh` | balanced daily driver | routine coding, bounded reviews, a11y checks, long-context reading |
| **Gemini Hydrogen** | `Low`, `Medium`, `High`, `XHigh` | strong reasoning workhorse | large refactors, deep debugging, multi-file engineering |
| **Gemini Neon** | `Low`, `Medium`, `High`, `XHigh` | flagship frontier | visual/design calls, architecture, planning, final synthesis |
| **Orchestrator (Carbon)** | — | lightweight orchestrator | fast multi-step delegation and routine coordination |
| **Orchestrator (Neon)** | — | flagship orchestrator | fleet/wave coordination, complex multi-agent orchestration |

Keep `flash_lite` / **Gemini Carbon** for high-fanout verification and voting,
`flash` / **Gemini Helium** for bounded research and implementation, **Gemini
Hydrogen** for large refactors, and reserve `pro` / **Gemini Neon** or
**Orchestrator (Neon)** for planning, orchestration, and final synthesis.

Fast zero-LLM routing helper (sub-ms deterministic `rules` scorer, optional local
`feder-cr/jev` System-One HTTP adapter with 200 ms timeout and automatic fallback):

```bash
bin/model-catalog --env agy --route --task "grep for callers of foo"
bin/model-catalog --env agy --route --task "coordinate wave 10 lanes" --scorer jev --jev-url http://127.0.0.1:8080/classify
```

#### Codex

Read the current delegate tool's model list and select a model it accepts.
For a bounded read-only sweep, use the cheapest capable available lane; keep
dependent decisions, shared writes, and final verification with the lead.
The Codex catalog reads the local session picker when available. The delegate
tool's model list establishes what this session can dispatch. If `spawn_agent`
exposes `model`, pass
the selected ID there; on hosts where a full-history fork inherits the parent
model, use a fresh or partial-history brief for an override. Follow the exposed
tool schema, and report when selection is unavailable. A delegate model choice
does not change the parent session's model or grant file isolation.

#### OpenCode

Use `bin/model-catalog --env opencode --refresh-if-stale --task <task>`
and choose from the configured provider/model IDs. When a public listing supplies
a better match, check that the provider is configured before proposing it for
`opencode.json`'s `model` or `small_model` field. For example,
Models.dev listed `opencode/kimi-k3` for the OpenCode provider on 2026-12-14.

| Lane | What to verify in the current catalog | When to pick |
|---|---|---|
| **frontier synthesis** | Reasoning, long context and a strong planning fit | conflict resolution, multi-agent vote tallying, architecture, final judgment |
| **strong coding** | Coding and tool use, plus planning for broader changes | multi-file refactors, ambiguous specs, substantial tests |
| **mid-tier generalist** | Balanced cost, tool use and support for the inputs at hand | mixed or unclear work |
| **cheap code patch** | Routine coding fit and a low verified price | targeted patches, tests and rerunnable edits |
| **parallel voter / mechanical search** | Low verified price and search or voter fit | classification, extraction, bulk search and voting |
| **visual / multimodal** | Image input and visual fit | screenshots, designs and rendered state |

#### Claude Code

The examples below match the Claude Code picker and public Claude models
reviewed on 2026-12-14. Check the picker before giving an exact ID.

| Lane | Delegation alias | Catalog example | When to pick |
|---|---|---|---|
| **mechanical search / parallel voter** | `haiku` | `claude-haiku-5-5` | bulk grep, classification, extraction, status sweeps, 3+ council voters |
| **routine coding** | `sonnet` | `claude-sonnet-5-5` | targeted patches, single- and multi-file edits, tests from a clear spec |
| **planning / final synthesis** | `fable`, else `opus` | `claude-fable-5-2`, `claude-opus-5-5` | decomposition, conflict resolution, design docs, cross-context judgment |
| **visual / multimodal** | `fable`, `opus`, `sonnet` | `claude-fable-5-2` | screenshots, rendered state, Figma, visual accessibility |

Two picker facts that are not model choices and are often mistaken for them:

- **Fast mode** (`/fast`) makes the session model emit faster when that model
  supports it, for example Claude Fable 5.2. Otherwise it switches the session
  to Claude Opus. It is never a downgrade to a smaller model, so never present
  it as a cheap lane.
- The catalog carries **active models with no delegation alias** —
  The Mythos family requires access-program enrollment.
  They are legitimate answers to "which model exists" and never to "what should
  this subagent run"; nothing can select them for a delegate.

Keep deprecated and retired models out of new recommendations. Claude Opus
4.5 (retires 2027-01-22) and Claude Mythos Preview are deprecated. Claude
Sonnet 4.5, Claude Opus 4.1, Claude Opus 4, Claude Sonnet 4 and every Claude 3
model are retired on the Claude API, so the catalog does not list them.

#### Cursor

The helper reads `cursor-agent --list-models` or the local editor's
`state.vscdb`. Check the reported source before quoting IDs:

```bash
bin/model-catalog --env cursor --refresh-if-stale \
  | jq '{sources: .catalog.sources, ids: [.catalog.models[].id]}'
```

- The CLI lists its account's models. The editor database reflects the
  local editor and may include choices gated by plan or workspace.
- The fallback carries a single generic `cursor-default-fast` lane with
  unverified availability and no price or context figures.

**On the fallback, recommend lanes and never exact Cursor model ids.** The seed
carries one placeholder id, no prices, and no context window; presenting it as
a model is inventing availability. Cursor also gates models by plan and
workspace, so even a real local read proves what *this* install offers, not
what the user's teammate or CI sees — say which of those you checked.

Model choice in Cursor is a **picker** decision. Unless the session exposes a
delegation surface of its own, treat any routing advice here as advisory and
say so; do not describe it in the enforceable terms that apply to Claude Code
dispatch above.

### Claude Code delegation model selection

Distinct from the picker: the picker sets what *this* session runs, delegation
sets what a *subagent* runs. In Claude Code this is **enforceable**, not
advisory — say so, because the skill's default caveat is the opposite.

Precedence, strongest first:

1. the `model` argument on the dispatch call — one of `sonnet`, `opus`,
   `haiku`, `fable`
2. the agent definition's `model:` frontmatter (`.claude/agents/*.md`, or the
   SDK `agents` map)
3. a configured default subagent model
4. otherwise the delegate inherits the parent's model

**An alias names a family, not a version.** `opus` selects the harness's current
Opus, which is why a recommendation may name `claude-opus-5-5` for reasoning but
must be *passed* as `opus`. Never promise an exact id through an alias, and
never pass a catalog id where an alias is expected — it is not in the accepted
set and the dispatch is rejected.

Two exceptions worth knowing before routing a lane to a delegate:

- **A fork inherits the parent model and ignores a `model` override.** Routing a
  cheap lane to a fork silently buys nothing; if the point was to spend less,
  use a fresh agent type instead.
- **Tool access is fixed per agent type and is a routing constraint of its own.**
  A read-only explorer cannot run a lane that needs to edit, however well the
  model fits — filter on tools before comparing models.

### 1. Task-type routing rules

- **Mechanical search, inventory, or status:** cheapest reliable model with tool access. Prefer parallel-voter lanes above. If the search needs semantic understanding beyond keyword matching, use mid-tier generalist instead.
- **Routine coding or targeted patching:** pick from strong-coding or cheap-code lanes available in this harness. Under ~50 LOC → cheap-code lane. Over 50 LOC, ambiguous spec, or multi-file → strong-coding lane.
- **Long-context review (>100k input tokens):** prefer an available frontier synthesis lane with a verified context window large enough for the material. Compare cost only when current pricing is known.
- **Voting or adversarial review (council):** use 3 voters on cheap parallel-voter lanes by default. For high-stakes decisions, escalate one voter to mid-tier generalist while keeping others on cheap lanes. Five voters only when the decision is genuinely close and the budget allows it.
- **Visual or design judgment:** require models with `image_input` capability. The visual model owns the screenshot inspection; supporting search (file lookup, codegrep) runs on a text-only cheap model to save budget.
- **Accessibility review:** split the work. A visual model inspects rendered state/screenshots. A separate text/code model does keyboard flow, focus order, ARIA structure, contrast math, and screen-reader semantics from source.
- **Final synthesis or conflict resolution:** strongest available frontier synthesis lane. Only one model — don't delegate this. It must hold the entire thread.
- **Planning / architecture design:** frontier synthesis or strong-coding lane. Requires reasoning over multiple files and system-level understanding, not just pattern-matching.

### 2. Selection discipline

- Filter first by modality, context, tools, and selectability, plus any constraint the user stated; compare price only among viable routes. Do not add a constraint the user did not state.
- State whether routing is enforceable in the current harness or merely advisory.
- Use cheap lanes for bounded mechanical work and mid-tier lanes for judgment. Escalate only the unresolved synthesis or high-risk decision.
- Prefer a lane over an exact model when availability has not been verified through `catalog.md`.
- When the user provides exact model names that don't exist in the opencode catalog (e.g., `openrouter/fake-model-that-does-not-exist`), verify against the running `bin/model-catalog --env opencode --refresh-if-stale` call and recommend the closest available alternative.

## Task requests

Identify the capabilities, constraints and risks that affect selection.
Check availability in the active host.

Return up to three recommendations: best value, fallback, then premium/escalation only when useful.

```markdown
1. <model or lane> — <why it is best value for this task>
   Use for: <specific subtask shape>
   Avoid if: <capability/cost/latency caveat>
   Availability: <selectable here | requires wrapper | not available in this harness>
```

If filtering by hard requirements (modality, context, tools, selectability, plus any constraint the user stated) leaves zero candidates, say so explicitly and recommend the closest relaxable constraint rather than inventing a match.

Include exact prices only after reading `references/catalog.md` and obtaining a fresh enough snapshot. Otherwise compare qualitatively and label dated calibration as approximate.
