---
name: adr-research
description: Check existing Accepted and Proposed ADRs for overlap before drafting or amending an ADR. Use whenever proposing a new architectural decision or reconciling precedence against existing decisions.
---

# adr-research

Run the deterministic overlap check **before** drafting any ADR so new proposals extend, amend, or cross-reference existing decisions instead of duplicating them.

## Procedure

1. **Run `bin/adr-overlap` first** (zero-LLM, stdlib Python):

   ```bash
   # Before writing a draft file
   skills/adr-research/bin/adr-overlap --query "fleet route HARNESS_ORDER"

   # When reviewing or refining a draft file
   skills/adr-research/bin/adr-overlap --draft packages/fleet/docs/adr/0025-example.md
   ```

   Pass `--json` for structured output (scores, shared keys/commands/paths/keywords, disposition, required cross-references). Pass `--root REPO` when checking another checkout.

2. **Inspect both top `Accepted` and top `Proposed` hits.**
   - Read each hit's `Status:` line and shared contract symbols (`config_keys`, `commands`, `paths`).
   - Do not treat `Proposed` ADRs as background noise: planned items tracked there already claim that scope.

3. **Choose the disposition with explicit boundary and precedence:**
   - **`EXTEND`**: Builds alongside an existing ADR without changing its existing invariants. Name the parent ADR, state what stays unchanged, and specify precedence where rules layer.
   - **`AMEND`**: Modifies or replaces an existing ADR's CLI, config key, path, or contract surface. Cross-reference the exact ADR items being amended and explain migration or compatibility.
   - **`NEW`**: Low overlap across scanned ADRs with no conflicting contract surface. Still link any adjacent ADRs surfaced in `cross_references`.

4. **Never duplicate planned items already tracked in a `Proposed` ADR.**
   If a `Proposed` ADR already tracks the item, amend or cross-reference that ADR instead of copying the design into a second ADR.

5. **Record cross-references** listed by `adr-overlap` in the ADR's Context and Evidence / History sections before submitting for review.
