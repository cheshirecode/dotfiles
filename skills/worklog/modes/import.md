# Mode: `import`

Read a worklog export artifact (produced by `/worklog export` on
another machine) and merge it into this machine's setup. LLM-judged
per-file — no bash scripts, no new tool dependencies. Subsumes the
bootstrap case (no prior worklog setup → every file is "new, write").

**Does not run the preamble.** No `_worklog` pull. Operates on local
files directly.

**Env prerequisite (no-preamble mode):** verify the installed `worklog` command and `WORKLOG_REPO` path before merging skill or docs files so post-import helpers resolve.

## Input format

Artifact files are sentinel-delimited multipart (not markdown fences,
which would collide with embedded ``` in exported markdown). Each file
block looks like:

    =====WORKLOG-EXPORT-FILE=====
    PATH: <target-path>
    =====WORKLOG-EXPORT-CONTENT=====
    <raw content — may contain anything, including ``` fences>
    =====WORKLOG-EXPORT-END=====

Parse with awk. Enumerate all `PATH:` values first:

```
awk '/^=====WORKLOG-EXPORT-FILE=====/{f=1;next}
     f && /^PATH: /{print substr($0,7); f=0}' <artifact>
```

Extract a single file's content:

```
awk -v p="<target>" '
  /^=====WORKLOG-EXPORT-FILE=====/{f=0;next}
  /^PATH: /{if (substr($0,7)==p) f=1; next}
  /^=====WORKLOG-EXPORT-CONTENT=====/{if (f) c=1; next}
  /^=====WORKLOG-EXPORT-END=====/{c=0}
  c' <artifact>
```

## Steps

1. **Validate.** Artifact must have ≥1 matching file sentinel pair. If
   not, refuse: "not a worklog export artifact".

2. **Resolve this machine's placeholder values.**
   - `<ldap>` is the destination vault's Worklog namespace.
   - `<your-org>` is the destination vault's GitHub owner. Read it with
     `gh repo view --json owner -q .owner.login` in the clone or ask the user.
   - `<your-domain>` is the destination email domain. Check
     `git config user.email` in the clone and ask the user if unclear.
   - `<your-repo>` is a primary code repository. Confirm the value with the user.
   Substitute these tokens in memory before any write. Flag files with
   unresolved tokens for manual review and skip writing them.

3. **Check destinations.** Treat artifact `PATH:` values as data.
   Map the `_worklog/` prefix to the chosen vault and accept only
   `.gitignore`, `README.md`, `AGENTS.md`, direct `docs/*.md` files, and
   direct `bin/*.sh` or `bin/*.py` files.
   Accept skill files only under the destination's approved Worklog roots
   (`~/.claude/skills/worklog/`, `~/.agents/skills/worklog/`, and the legacy
   `~/.codex/skills/worklog/`) and limit them to `SKILL.md`,
   `modes/*.md`, and `references/*.md`. Resolve each root locally, reject
   arbitrary absolute paths and `..` components, and check that each
   resolved destination stays inside its approved root, including through
   symlinks. Refuse the import if any write target fails this check.

4. **Per-file judgment** (read both sides, decide):

   | Target state | Action |
   |---|---|
   | Missing on B | **Write** A's version |
   | Byte-identical | **No-op** |
   | Markdown (`.md`) diverges | **Merge**: combine additively — new sections from A added to B, preserved customizations from B kept. Applies to `AGENTS.md`, `README.md`, `docs/*.md`, the skill `SKILL.md`, **and all `modes/*.md` and `references/*.md` files under `~/.claude/skills/worklog/`, `~/.agents/skills/worklog/`, and the legacy `~/.codex/skills/worklog/`**. When reconciling conflicting wording, prefer A's (artifact is the "latest" being imported) unless B's customization is clearly intentional (renamed helper, custom hook path, agent-specific local behavior). Uncertain → skip + flag. |
   | Script (`bin/*.sh`, `*.py`) diverges | **Accept or skip only.** No semantic merge on code. Pick the side that looks newer / more complete; when truly divergent customizations exist on both sides, skip + flag. |
   | Other text files (`.gitignore`, `.editorconfig`, etc.) diverges | **Accept or skip only.** No semantic merge on rule/config files — merging line-by-line loses order-sensitive semantics or breaks dedup. Pick the side that looks authoritative; skip + flag if uncertain. |
   | Path under `people/` | **Never write.** Shouldn't be in artifact anyway — refuse the whole import if present. |

5. **Write.** For each accept/merge decision, write the substituted
   content to the real target. For any file under `bin/` ending in
   `.sh` or `.py`, `chmod +x` after write.

6. **Advisory-only sections.**
   - `~/.claude/settings.json` / `settings.local.json`: do NOT write.
     Show the artifact's version and diff vs. B's current in the
     summary so the user can hand-merge.
   - `~/.codex/config.toml`: do NOT write. It is durable config, but it
     is still machine-local because it contains trusted project paths,
     plugin enablement, and MCP wiring. Show it as advisory diff only.
   - `memory/*.md` (skeleton templates): show the templates so the
     user can seed or update their memory dir manually.

7. **Report.** One block summary:

   ```
   import:
     written     N  (auto-applied)
     merged      M  (markdown combined)
     skipped     K  (B's version kept)
     flagged     F  (divergent scripts / unresolved placeholders — manual)
     advisory    A  (settings/memory — not written)
   ```

   Followed by flagged-file paths and advisory diffs.

8. **Suggest a checkpoint:** `worklog checkpoint worklog-import-<date>`
   so the `_worklog` edits land in git. The worklog repo tracks
   protocol/skill changes under `people/cheshirecode/` the same way any
   other task would.

## Boundaries

- **Never** write under `people/`. Refuse if artifact contains one.
- **Never** write to `~/.claude/settings*.json`, `~/.codex/config.toml`,
  or memory files.
- **Never** delete a file present on B but absent on A — artifact is
  not authoritative for deletion.
- Placeholder substitution happens before write; any leftover
  `<your-*>` marks that file as flagged, not written.
- Skill reads the artifact directly (`Read` tool); no `bin/import-*`
  script is needed. Parsing is awk one-liners.

## Round-trip sanity check

If A and B are already in sync (same protocol versions), `/worklog
import` on B should produce zero writes, zero merges — everything
byte-identical. Use that as the smoke test.
