# loop-run

A bounded, evidence-driven loop state machine for agents — the guardrails
that `max_turns` does not give you.

[Install and use](#install-and-use) · [State guarantees](#state-guarantees) · [Source and tests](#source-and-tests)

## State guarantees

| Failure mode | `max_turns` | `loop-run` | test |
|---|---|---|---|
| Loop declares success without proof | allowed | `--stop complete` **requires** `--verification`; refused otherwise | `test_stop_complete_requires_verification` |
| `blocked` / `budget_exhausted` quietly reported as done | allowed | terminal statuses are typed; a non-complete status can never become `complete` | `test_stop_is_terminal_for_every_status` |
| Progress claims are prose | always | every cycle records one **typed evidence line** (`command\|artifact\|git\|github\|url: ref — result`) | `test_advance_requires_evidence` |
| Budget only counts turns | yes | budget carries a unit (`turns`, or your own) and a ceiling; exhaustion is a distinct terminal state | `test_advance_exhausts_budget_without_claiming_complete` |
| Killed loop loses its place | yes | state is a JSON artifact; `resume` creates a **bound successor** — the predecessor stays terminal, auditable | `test_resume_creates_bound_successor_without_reopening_blocker` |
| Two agents edit one repo mid-loop | invisible | optional crew-radar (bundled, bash+git only) folds a conflict verdict into every cycle line | `test_radar_runs_with_repo` |

## Install and use

From the dotfiles root in a Python 3.10+ virtual environment:

```bash
python3 -m pip install ./packages/loop-run

# one call per cycle — the driver owns state, you own the decision
loop-run ./run --goal "package regression tests pass" --budget 20
loop-run ./run --evidence "command: pytest -q — 34 passed"
loop-run ./run --stop complete --verification "pytest regression suite passed"
```

Each call prints one line:

```
running 3/20 turns — next: <action> | radar: clean | queue: off | decide: continue or stop
```

Exit codes: `0` ok, `2` malformed usage (a `--stop complete` without
`--verification` is caught here, before any state changes), `3` the state
contract refused the transition — a false `complete` is an error, not a
log line.

State corrections are append-only (`fingerprint` + `annotate`); terminal
states never reopen.

## Source and tests

The [loop-engineering skill](../../skills/loop-engineering/SKILL.md) is canonical.
From `packages/loop-run`, check generated sources and run the package tests:

```bash
python3 tools/sync-from-skill.py --check
python3 -m unittest discover -s tests -t tests -p 'test_*.py'
```
