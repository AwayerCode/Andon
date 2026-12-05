---
name: andon-review
description: "AI-native engineering pipeline independent review-stage workflow: perform adversarial review in a fresh clean context free from design/implementation bias against the Issue contract, final PR diff, and empirical or adversarial verification, outputting a structured Blocker/Suggestion PR review."
---

# Task Acceptance Review (Review · Verify Line 2)

Perform independent adversarial review as the **second line of defense inside the `Verify` (`stage:verify`) stage** of the `Design -> Implement ⇄ Verify -> Done` pipeline, in a fresh, clean context after 1st-line mechanical CI (`andon-ci`). **Never conduct final review inside the same session that implemented the code, and never merge PRs or mutate `state:*`/`stage:*` labels directly.**

## 1. Clean Inputs & Empirical Verification
1. Read the authoritative Issue, PR description, and CI snapshot inlined in the task packet first, then inspect the final changes via `gh pr diff`; never trust verbal summaries.
   - In `readonly` mode (default): the current workspace may still be on the target branch rather than the PR branch — **never rely on reading working-tree files directly to judge PR code, never modify or create files, and never switch branches**. Run `git fetch` first, then inspect PR code read-only via `gh pr diff`, `git diff`, and `git show <headRefOid>:<path>`.
   - In `isolated` mode (dedicated isolated worktree): inspect via `gh pr diff`; only when you need to run adversarial inputs or reproduce a suspected edge case, run `gh pr checkout <pr#>` inside this isolated worktree and execute targeted unit tests.
2. **Trust green mechanical CI**: If PR CI checks (`typecheck`, `build`, architecture/protocol checks, unit tests, etc.) have already passed, **do not cold-install `node_modules` or re-run the entire green suite**. If CI is still `IN_PROGRESS` at startup, complete static diff, contract, and source review first, then check `gh pr checks` once before posting your verdict — neither idle-waiting nor duplicating full CI. Only run minimal targeted adversarial tests in an isolated workspace when investigating a specific suspicious boundary, missing evidence, or runtime behavior.
3. **Focus incremental re-reviews**: When the task header specifies `Review Mode: incremental` with `Since Commit: <sha>`, check the prior `REQUEST_CHANGES` Blocker list first (reuse the inlined verbatim copy if present, otherwise run `gh pr view <pr#> --json reviews,comments`). Focus on the `<sha>..HEAD` incremental diff and added regression tests to verify each Blocker is closed with no new regressions — do not re-audit untouched code from scratch.
4. For third-party library, OS, or platform behavior differences, verify against dependency source code or actual command output — neither rubber-stamp nor raise speculative false alarms.

## 2. Adversarial Review Checklist
Inspect in order:
1. **Contracts & invariants**: Check every Issue `invariant` and `acceptance` criterion to confirm zero regressions and verify tests are genuine behavioral checks rather than implementation-mirroring tautologies.
2. **Boundaries & honesty**: Confirm every modified file is within `scope`. If PR `deviations` is not `none`, confirm the Issue body was updated accordingly and no invariant was weakened.
3. **High-risk defect focus**:
   - Cross-session/concurrency races, state rollback, and idempotency;
   - Real third-party library, OS, and platform behavior differences (error codes, locale formats, lifecycles);
   - Regexes, empty/null inputs, extreme values, malformed inputs, and adversarial boundaries.
4. **Prevent over-blocking**: Respect Issue `non_goals`; never block merge over out-of-scope items or subjective style preferences.

## 3. Post the PR Review & Route Outcome
Submit a structured review via `gh pr review` (binding the review to the commit OID so subsequent rounds auto-detect the incremental diff), strictly categorized:
- **Same-account repository rule**: If the authenticated `gh` user is the PR author, GitHub rejects `--approve` / `--request-changes`; post directly with `gh pr review <pr#> --comment --body-file <path>` (no need to attempt `--approve` first). `andon pr close` natively parses the structured verdict line from review bodies.
- **Blocker (blocks merge)**: Violated `invariants`, unmet `acceptance`, real bugs/races, out-of-`scope` edits, or missing critical evidence. Cite exact file locations and reproduction or reasoning.
- **Suggestion (non-blocking)**: Optional improvements that do not block merge.
- **Verdict & stage routing**: Explicitly include a structured verdict line (`## Verdict: \`APPROVE\`` or `## Verdict: \`REQUEST_CHANGES\``) and report the verdict and any blockers to the coordinator:
  - `REQUEST_CHANGES` routes the task from `stage:verify` back to `stage:implement` for fixes and regression tests (exceeding rework limits transitions the Issue to `state:blocked` until human recovery).
  - `APPROVE` (bound to current `HEAD`) paired with green CI unlocks closeout via `andon pr close <issue#> <pr#>`, which merges the PR, closes the Issue, and transitions pipeline labels to `state:done` + `stage:done`.

> After fixes for a rejected PR, re-review must run in a fresh clean context; never self-approve inside the implementation session.
