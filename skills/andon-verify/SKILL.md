---
name: andon-verify
description: "Verify Loop role skill: unify 1st-line mechanical CI quality gates (.github/workflows/ci.yml, deterministic offline checks, red-build triage) and 2nd-line independent clean-context adversarial PR review, routing verdicts across status::verify, status::implement, status::human, and status::done."
---

# Task Verification (Verify Loop)

Operate as an independent `Verify` Loop (human or AI) claiming an eligible Issue/PR in `status::verify` (`claim::verify`) on the shared GitHub `Data` platform, combining **two complementary lines of defense**:
1. **First Line — Mechanical CI**: deterministic automated checks in a clean cloud environment (`.github/workflows/ci.yml`).
2. **Second Line — Independent Adversarial Review**: clean-context human or agent review against the authoritative Issue contract, final PR diff, and empirical evidence.

**Strict role boundaries**: Never conduct final review inside the same session that implemented the code, never merge PRs via raw `gh pr merge`, never open PRs via `andon pr create`, and never mutate `status::*` or `claim::*` labels via raw `gh issue edit`. Only when both 1st-line CI is green (with no merge conflicts) **and** 2nd-line review posts `APPROVE` bound to current `HEAD` can `Verify` execute closeout via `andon pr close <issue#> <pr#>` (verifying all hard gates, merging the PR, closing the Issue, clearing `claim::*`, and transitioning to `status::done`).

---

## Part 1: First Line — Mechanical CI Quality Gate

Routine PR CI runs automatically on GitHub Actions and is enforced by `andon pr close`:
- While required CI checks are `pending` after `APPROVE` on current `HEAD`, leave the Issue in `status::verify` and release `claim::verify` so a subsequent `Verify` Loop cycle executes closeout once CI passes.
- When CI fails or merge conflicts appear, `Verify` routes the task back to `status::implement` for root-cause fixes and regression tests (or escalates to `status::human` once online rework rounds reach `reworkLimit`).

Apply these rules when designing/editing CI, debugging red builds, or codifying new lessons into CI:

### 1.1 Triggers & Quota Discipline
1. **Avoid duplicate runs**: Trigger CI on `pull_request` (plus manual `workflow_dispatch` fallback), not duplicate identical checks on post-merge `push`; enable `cancel-in-progress: true` per branch/PR.
2. **Test what changed**: Use path filtering so only affected sub-projects run; when shared contracts/models change, run all consumers; run the full suite when `ci.yml` itself changes or on manual dispatch; skip builds and tests for docs-only root edits.
3. **Control multiplier runners**: Reserve macOS (10x minutes) and Windows (2x minutes) runners for release/packaging workflows; standardize routine PR checks on `ubuntu-latest`.

### 1.2 Check Scope, Layering & Lesson Codification
1. **Keep PR fast gates purely offline and deterministic**: Run clean dependency installs (`npm ci` or equivalent), type checks, architecture/protocol/contract boundary checks, production builds, and offline unit tests; never put network-dependent or flaky tests in required PR gates.
2. **Separate heavy suites**: Do not pack real-database or long end-to-end integration tests into every routine PR check; run them on release PRs (e.g. targeting `main`) or manual dispatches.
3. **Keep routing maps in sync**: Whenever adding a sub-project, stack, architecture script, or test suite, update change-detection mappings and corresponding jobs in `.github/workflows/ci.yml`.
4. **Promote 2nd-line findings to 1st-line checks**: Whenever independent review or production incidents uncover a reproducible class of defect (e.g. forbidden cross-package imports, authorization gaps, missing filters, contract drift), codify it into a deterministic unit test or static check in CI so the first line catches it permanently.

### 1.3 Red-Build Triage & Anti-Cheating Red Lines
1. When CI fails, identify and fix the real root cause (code bug, missing dependency, cross-directory import, or workflow misconfiguration) and re-verify.
2. **Never fake a green build**: Never delete or comment out failing tests, add `continue-on-error: true`, narrow check coverage, or bypass gates to turn CI green.
3. After editing `.github/workflows/ci.yml`, validate YAML syntax locally and verify change-routing logic covers every case before committing.

---

## Part 2: Second Line — Independent Adversarial Review

Execute independent verification in a fresh, clean context (`ANDON_ROLE=verify` / `verify-readonly` by default, or `verify-isolated` in a dedicated isolated worktree):

### 2.1 Clean Inputs & Empirical Verification
1. Read live GitHub state directly first (`gh issue view <issue#>`, `gh pr view <pr#> --json title,body,headRefOid,baseRefName,isDraft,mergeable,reviewDecision,reviews,comments,statusCheckRollup`, and `gh pr diff <pr#>`); never trust verbal summaries.
   - In `readonly` mode (default): the current workspace may still be on the target branch rather than the PR branch — **never rely on reading working-tree files directly to judge PR code, never modify or create files inside the repository, and never switch branches**. Run `git fetch` first, then inspect PR code read-only via `gh pr diff`, `git diff`, and `git show <headRefOid>:<path>`.
   - In `isolated` mode (dedicated isolated worktree): inspect via `gh pr diff`; only when you need to run adversarial inputs or reproduce a suspected edge case, run `gh pr checkout <pr#>` inside this isolated worktree and execute targeted unit tests.
2. **Trust green mechanical CI**: If PR CI checks (`typecheck`, `build`, architecture/protocol checks, unit tests, etc.) have already passed, **do not cold-install dependencies or re-run the entire green suite**. If CI is still `IN_PROGRESS` at startup, complete static diff, contract, and source review first, then check `gh pr checks <pr#>` once before posting your verdict — neither idle-waiting nor duplicating full CI. Only run minimal targeted adversarial tests in an isolated workspace when investigating a specific suspicious boundary, missing evidence, or runtime behavior.
3. **Focus incremental re-reviews**: When prior review rounds exist on the PR, inspect the latest `REQUEST_CHANGES` review and its commit SHA (`<sha>`) via `gh pr view <pr#> --json reviews,comments` first. Focus on the `<sha>..HEAD` incremental diff (`git diff <sha>..HEAD` / `gh pr diff <pr#>`) and added regression tests to verify each prior Blocker is closed with no new regressions — do not re-audit untouched code from scratch.
4. For third-party library, OS, or platform behavior differences, verify against dependency source code or actual command output — neither rubber-stamp nor raise speculative false alarms.

### 2.2 Adversarial Review Checklist
Inspect in order:
1. **Contracts & invariants**: Check every Issue `invariant` and `acceptance` criterion to confirm zero regressions and verify tests are genuine behavioral checks rather than implementation-mirroring tautologies.
2. **Boundaries & honesty**: Confirm every modified file is within `scope`. If PR `deviations` is not `none`, confirm the Issue body was updated accordingly and no invariant was weakened.
3. **High-risk defect focus**:
   - Cross-session/concurrency races, state rollback, and idempotency;
   - Real third-party library, OS, and platform behavior differences (error codes, locale formats, lifecycles);
   - Regexes, empty/null inputs, extreme values, malformed inputs, and adversarial boundaries.
4. **Prevent over-blocking**: Respect Issue `non_goals`; never block merge over out-of-scope items or subjective style preferences.

### 2.3 Post the PR Review & Route Outcome (`status::verify` -> `status::done` / `status::implement` / `status::human`)
Submit a structured review via `gh pr review` (binding the review to the current `HEAD` commit OID so subsequent rounds detect the incremental `<sha>..HEAD` diff), strictly categorized:
- **Same-account repository rule**: If the authenticated `gh` user is the PR author, GitHub rejects `--approve` / `--request-changes`; post directly with `gh pr review <pr#> --comment --body-file <path>` (write temporary review body files outside the repository such as under `/tmp`). `andon pr close` natively parses the structured verdict line from review bodies.
- **Blocker (blocks merge)**: Violated `invariants`, unmet `acceptance`, real bugs/races, out-of-`scope` edits, or missing critical evidence. Cite exact file locations and reproduction or reasoning.
- **Suggestion (non-blocking)**: Optional improvements that do not block merge.
- **Verdict & status routing**: Explicitly include a structured verdict line (`## Verdict: \`APPROVE\`` or `## Verdict: \`REQUEST_CHANGES\``):
  - `REQUEST_CHANGES` (or CI failure / merge conflicts): routes the task from `status::verify` back to `status::implement` (releasing `claim::verify`) for fixes and regression tests. Online rework rounds are counted from PR `REQUEST_CHANGES` reviews since the latest human recovery anchor; reaching `reworkLimit` escalates the Issue to `status::human` (clearing `claim::*`) until a human resolves it and runs `andon issue recover`.
  - `APPROVE` bound to current `HEAD` while CI is still pending: keep the task in `status::verify` and release `claim::verify` so a subsequent `Verify` Loop cycle executes closeout once CI turns green.
  - `APPROVE` bound to current `HEAD` with green CI and no merge conflicts: run `andon pr close <issue#> <pr#>`, which verifies all gates, merges the PR, closes the Issue, clears `claim::*`, and transitions the task to `status::done`.

> After fixes for a rejected PR, re-review must run in a fresh clean context; never self-approve inside the implementation session.
