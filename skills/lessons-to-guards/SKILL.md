---
name: lessons-to-guards
description: Turn recurring mistakes into tested guards. Use after a multi-commit feature, for a guard audit, or when the same type of bug ships twice. Scan the repo, review findings and prove each guard fails before the fix.
---

# Lessons to guards

After any multi-commit feature run, convert the run's mistakes into standing
guards. A deterministic scanner does the detection; you bring judgment only
where no clean script exists.

## Method

1. **Run the scanner** (stdlib Python, no install):

   ```sh
   python3 <skill-dir>/scripts/lessonscan.py <repo-root> [--config scan.toml] [--strict]
   ```

   Exit 1 = strict findings. Every finding names its class, file:line, the
   matched line, and the fix hint. The scanner is deliberately regex-level:
   it has false positives — triage, never auto-fix. Triage rules:
   - `toHaveCount(0|1)` are absence assertions, already exempt.
   - A literal that is a *fixture fact* (the value comes from a test fixture,
     not from data that grows) is legitimate — allowlist it with a reason in
     `scan.toml` (`[[allowlist]] rule = "drift-count" pattern = "..."`).
   - A literal that mirrors a registry that could grow (grades, pack count,
     skill list) is a real finding — derive it from the registry.

2. **Mine history for what the scanner cannot see.** `git log --oneline`,
   `git show` on fix/test commits. The scanner finds live code smells; history
   finds the *classes* behind past incidents. Verify each known mistake still
   has a code-level trace; stale mistakes are dropped.

3. **Classify.** Eight classes, each backed by three or more independent
   incidents across repos (the evidence bar for a class to exist):

   | Class | Signature | Mechanical detector |
   |---|---|---|
   | drift-keyed check | literal count / total / `file:line` that drifts while truth moves | `drift-count`, `drift-coord` |
   | silent flattening | canonicalizer/serializer collapses nested data without error | `flatten-replacer` |
   | duplicated source of truth | same fact in two places | `duplication` config block |
   | a11y/actionability mismatch | test treats an unreachable element as clickable | (no scanner — UI tests only; review manually) |
   | diagnostic-from-wrong-vantage | a probe reads from a state, place or time where its answer cannot differ | (no scanner — differential control, below) |
   | symlink-opacity | path logic ignoring/following symlinks; `.bak` residue | `symlink-residue` + symlink fixtures in install tests |
   | exit-code laundering | failures demoted to prints/warnings, exit 0; a broad `except` returning a sentinel | `swallow` + `exit-laundering` |
   | string-cast comparison | `str(a) != str(b)` where values are semantically equal | `string-cast` |

   A class without three independent incidents is a hypothesis, not a class —
   keep it as a rule note instead.

   **Diagnostic from the wrong vantage.** No scanner sees it, so check it by
   procedure. Before a probe counts as evidence, run its **differential
   control**: the same probe once more with only the condition under test
   changed. If both readings agree, the probe cannot see that condition, and
   its "pass" is not evidence. The shapes seen so far:
   - *Masked by an earlier gate.* The probed path refuses before it reaches
     the guard, so guard on and guard off both read the same refusal.
   - *Assumed state.* The driver assumes the state, such as when a thing is due,
     instead of reading it from the system, and probes a case that does not exist.
   - *One observation generalised.* A single read is taken as the system's
     rule. Read where the consumer reads, and vary the input before
     concluding (see "verify from where a value is READ" in repo guidance).
   - *The probe changes what it measures.* Validating by calling a tool that
     mutates state on failure (deletes a credential, starts a login) breaks
     what was being checked. Probe read-only, with the state already present.
   Also inventory existing state before asking a person to act: a long-lived
   credential already in the session makes an interactive login unnecessary.

4. **Convert each finding to the cheapest standing guard**, in cost order:
   registry-derived count (import the loader, compute the number) >
   canonicalization round-trip test > near-duplicate text lint (token overlap,
   0.8 threshold, corpora configured in `scan.toml`) > set-equality check
   between a directory listing and its registry > document-as-rule when a
   test would false-positive on domain words.

5. **Prove every guard red** on the unfixed code (scratch copy, one mutation,
   record which assertion fired) before trusting green. A guard that passes
   both ways certifies nothing. If a guard catches a live defect, fix the
   defect in the same run and say the guard caught it.

6. **Registry-mirror honesty.** A guard that mirrors literal strings from
   source (widget questions, clap args) is itself a second copy — put the
   mirror in ONE test file with a comment naming the source, and expect to
   update both together. Prefer deriving from source when the source is
   importable.

## Config (`scan.toml`, optional — detectors run with zero config)

```toml
[[allowlist]]
rule = "drift-count"
pattern = "toHaveCount\\(3\\)"   # fixture fact: imported save carries 3 completions

[[duplication]]
name = "story lines vs widget questions"
left  = { glob = "content/cases/*.json", line_regex = '"([^"]{16,})"', min_length = 16 }
right = { glob = "src/engine/widgets/*.ts", line_regex = "'([^']{16,})'", min_length = 16 }
threshold = 0.8

[[set-equality]]
name = "skills on disk vs manifest"
left  = { dir_glob = "skills/*" }
right = { file = "manifest/skills.yaml", line_regex = "- name: (.+)$" }
```

## Evidence base (cross-repo; table restored after the 2026-11-29 history squash trimmed it)

| Incident | Repo | Class |
|---|---|---|
| four contradictory verdicts from `opencode run` while the config file was already correct — the long-lived serve daemon served pre-edit state, and each failure was read as evidence about the current file | dotfiles | diagnostic-from-wrong-vantage (masked by stale state); guard = bin/oc-config-doctor.sh file-vs-service differential |
| gemini model ids checked against three catalogs that drift independently (models.dev, the key's own project catalog, retired ids): gemini-2.5-* retired for new keys, gemini-3.6-flash invisible to the key, -latest aliases absent from models.dev | dotfiles | drift-keyed; guard = oc-config-doctor cross-checks every configured id against `opencode models` of the installed binary |
| provider option keys read differently across opencode builds (npm/options vs package/settings); the shipped docs described neither | dotfiles | duplicated source of truth (docs vs binary schema); guard = parse + service differential in oc-config-doctor; verify shapes on an isolated serve, never the shared daemon |
| a scripted str.replace on a JSONC config silently no-matched after another session had moved the ids, then amputated the wrong brace by string-index — the script printed success while corrupting the file | dotfiles | silent flattening (edit assumed state); rule: re-read the file immediately before scripted edits, rewrite whole-file when structure changes |
| `cargo build` cited as green while the crate's test target had never compiled anywhere (raw-string closer shipped as a silent 18-error desync) | dotfiles | diagnostic-from-wrong-vantage; guard = packages cargo-test lane glob-wired into tests/run.sh |
| eight identical dispatches of MCP-vault work to Task lanes that see the MCP server but not its tools | dotfiles | diagnostic-from-wrong-vantage (assumed state) |
| `SKILL_COMMANDS` registry missed new skills twice (leak scan blind at add time) | dotfiles | drift-keyed |
| station `collectBudgets` read `Labels["status"]` instead of `Status.State` while fixtures mirrored the wrong field, auto-cycling working reviewer `t1c -> t1k` | dotfiles | diagnostic-from-wrong-vantage / duplicated source of truth; guard = fail-closed idle-only gate + real `Status` JSON fixtures |
| `hc ls` returned `status` as a JSON string while `hc get` returned a JSON object | dotfiles | silent flattening / schema drift; guard = `TestStatus_UnmarshalJSON` covering both shapes + live `/budgets` check |

The pre-squash table carried more rows (fingerprint flattening, case-card counts, symlink residue, exit-code laundering across three repos); the classes above are the ones with live guards in this tree.
