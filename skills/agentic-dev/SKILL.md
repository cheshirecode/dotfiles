---
name: agentic-dev
description: Guide a development task from a goal to verified changes when the user asks for agentic-dev. Skip simple lookups and standalone reviews.
---

# Take a task from goal to evidence

Read the repository instructions and check the current branch and local edits.
Keep the user's scope and permissions through every step.

## Define success

- Find the code that owns the behavior and its closest test. Resolve facts
  from the checkout before asking the user.
- If a decision changes the result, explain the tradeoff and recommend a
  default. Ask only questions that can be answered now. Use the answer to
  resolve dependent choices. Skip this discussion for a precise request.
- State what will change, what must stay true and how to check both.
  For planning only, give the plan in chat and stop. For a read-only task,
  run only safe checks and report the evidence.

## Make and check the change

1. Reproduce a defect before fixing it. Check that the failure matches the
   report. Use systematic-debugging if the cause is unclear.
2. Add the smallest useful regression case. Confirm it fails for the expected
   reason. Change only the owner of the behavior and its direct callers.
3. Run the focused check and the repository checks for the affected paths.
   Inspect the diff for unintended changes. If a check fails, isolate the
   cause before retrying. Never count a skipped check as a pass.
4. For several deliverables, use evidence-gate to match each claim to a
   result. Give the revision, commands, exit codes and remaining gaps.
   Separate local proof from remote checks and deployed behavior.

Load a named skill only when needed. Use the host's skill picker or read its
SKILL.md. If unavailable, report the gap and perform the relevant steps here.
This workflow grants no permission to delegate, publish, deploy or merge.
