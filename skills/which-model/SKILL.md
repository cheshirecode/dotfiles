---
name: which-model
description: Choose model lanes by capability, cost and harness availability. Use /which-model for model recommendations, token-value comparisons or session model selection.
---

# which-model

Choose by capability and cost for the job, not provider reputation. OpenAI, Anthropic, Chinese, and local/open-weight routes are all first-class candidates.

Skip optional delegation routing when no delegate surface exists or in-band work suffices.

## Resolve the skill directory

Use this file's load directory as `$SKILL_ROOT` if it contains `bin/model-catalog`; otherwise probe:

```bash
SKILL_ROOT=""
for d in "$PWD/skills/which-model" "$HOME/.agents/skills/which-model" \
         "$HOME/.codex/skills/which-model" "$HOME/.claude/which-model" \
         "$HOME/.claude/skills/which-model" "$PWD/.claude/skills/which-model" "$PWD"; do
  if [ -x "$d/bin/model-catalog" ]; then SKILL_ROOT="$d"; break; fi
done
echo "${SKILL_ROOT:-not found}"
```

Resolve `bin/…` and `references/…` under `$SKILL_ROOT`. If missing, print the guideline and availability gate, note the missing payload, and do not recall prices, context windows, or model IDs from memory.

## Route first

- No arguments: print `## Guideline` and `## Availability gate`, then stop. Do not read references or fetch live pricing.
- Task prose/capability: apply the availability gate, read `references/routing.md`, and return 1-3 suggestions.
- Exact model, availability, pricing, billing, environment, provider, or harness request: also read `references/catalog.md` and run `bin/model-catalog` as directed there.
- Fast zero-LLM routing: run `bin/model-catalog --env auto --route --task "<task>" [--lane <lane>]`.
- Comparison ("X vs Y", "which is cheaper"): read `references/catalog.md`, run `bin/model-catalog`, and compare price, context, and capability.
- Unrecognized argument: print usage and stop.

Do not preload references that the selected route does not require.

## Guideline

1. Identify the job: search, edit, long-context review, visual judgment, verification, planning, synthesis, or final decision.
2. Filter by hard requirements: tools, modality, context window, latency, structured-output reliability, selectability here, and user-stated constraints.
3. Compare candidates by capability per dollar on that job.
4. Spend cheap tokens on search angles, negative evidence, fixture checks, and compact proofs.
5. Reserve frontier tokens for cross-context synthesis, high-risk judgment, visual/design calls, and contradictory evidence.

## Availability gate

The candidate set is what this harness can select with its credentials. Read it from the harness's model list or `bin/model-catalog`; never assume it. If an intended lane is unavailable here, map it to a selectable one and note the stand-in.

Do not invent a restriction the user did not state. Approved providers and data locality are the user's calls; absent one, route on capability, cost, and availability alone. A missing approval is not a refusal reason. When the user states a constraint, filter on it and name it.

## Output rules

- Return at most three suggestions.
- When availability is unknown, prefer lanes: `cheap long-context code model`, `mid multimodal model`, or `frontier synthesis model`.
- State when this harness cannot select a recommendation.
- Give one line tying capability, cost, and caveat.
- Summarize decision factors; omit private chain-of-thought.

## Claude Code hook automation

No hook sets a session model in Claude Code; `SessionStart` only injects context. A configured `PreToolUse` hook matching `Agent|Task` can set a sub-agent model via `hookSpecificOutput.updatedInput` carrying `model`.

Tell the user when configured; ask before editing settings. Echo the whole input object or the harness discards it. Skip `subagent_type: "fork"`; it ignores `model`. In Codex, use the dispatch tool's model selector. In Antigravity, pass `invoke_subagent`'s `Model` alias (`flash_lite`, `flash`, `pro`, or `inherit`) or a selectable Gemini lineup name; see `references/routing.md` for router flags and defaults.
