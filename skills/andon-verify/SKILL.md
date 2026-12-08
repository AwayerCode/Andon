---
name: andon-verify
description: "Verify role skill: unify 1st-line mechanical CI quality gates (.github/workflows/ci.yml, deterministic offline checks, andon design check, red-build triage) and 2nd-line independent clean-context adversarial PR review across task::verify, task::implement, status::block, and status::done."
---

# Task Verification (`task::verify`)

Operate as an independent `Verify` Agent (via `andon auto`, `andon loop verify`, or manually) taking an Issue/PR in `task::verify` (`status::in-progress` while active) on the shared GitHub `Data` platform (`task::design` / `task::implement` / `task::verify` x `status::todo` / `status::in-progress` / `status::block` / `status::done`), combining two lines of defense:
1. **First Line — Mechanical CI**: deterministic offline checks in `.github/workflows/ci.yml` (including `andon design check` when root `design.yaml` exists).
2. **Second Line — Independent Adversarial Review**: clean-context human or agent review against the authoritative Issue contract, final PR diff, and empirical evidence.

**Strict role boundaries**: Never conduct final review inside the same session that implemented the code, never merge PRs via raw `gh pr merge`, never open PRs via `andon pr create`, and never mutate `task::*` or `status::*` labels via raw `gh issue edit`. Only when 1st-line CI is green (no merge conflicts) **and** 2nd-line review posts `APPROVE` bound to current `HEAD` can `Verify` close out via `andon pr close <issue#> <pr#>` (verifying all hard gates, merging the PR, closing the Issue, and setting `task::verify` + `status::done`).

---

## Part 1: First Line — Mechanical CI Quality Gate

Routine PR CI runs on GitHub Actions and is enforced by `andon pr close`:
- While required CI checks are `pending` after `APPROVE` on current `HEAD`, return the Issue to `task::verify` + `status::todo` (do not mark `status::block`) so a subsequent `Verify` turn closes it once CI passes.
- When CI fails or merge conflicts appear, route the task back to `task::implement` + `status::todo` for root-cause fixes and regression tests (or mark `status::block` once online rework rounds reach `reworkLimit`).

Apply these rules when editing CI, debugging red builds, or codifying new lessons into CI:

### 1.1 Triggers & Quota Discipline
1. **Avoid duplicate runs**: Trigger CI on `pull_request` (plus manual `workflow_dispatch`), not duplicate identical checks on post-merge `push`; enable `cancel-in-progress: true` per branch/PR.
2. **Test what changed**: Use path filtering so only affected sub-projects run; run all consumers when shared contracts change; run the full suite when `ci.yml` changes or on manual dispatch; skip builds/tests for docs-only root edits.
3. **Control multiplier runners**: Reserve macOS and Windows runners for release/packaging workflows; standardize routine PR checks on `ubuntu-latest`.

### 1.2 Check Scope, Layering & Lesson Codification
1. **Keep PR fast gates offline and deterministic**: Run clean dependency installs, type checks, architecture/structure checks (`andon design check` when `design.yaml` exists), production builds, and offline unit tests; never put flaky or network-dependent tests in required PR gates.
2. **Separate heavy suites**: Keep real-database or long end-to-end integration tests on release PRs or manual dispatches.
3. **Keep routing maps in sync**: Whenever adding a sub-project, architecture script, or test suite, update change-detection mappings and jobs in `.github/workflows/ci.yml`.
4. **Promote 2nd-line findings to 1st-line checks**: Whenever review or incidents uncover a reproducible class of defect (forbidden imports, auth gaps, contract drift, missing structure updates), codify it into a deterministic unit test or static check in CI.

### 1.3 Red-Build Triage & Anti-Cheating Red Lines
1. Fix real root causes (code bug, missing dependency, structural violation, or workflow misconfiguration) and re-verify.
2. **Never fake a green build**: Never delete or comment out failing tests, add `continue-on-error: true`, narrow coverage, or bypass gates.
3. After editing `.github/workflows/ci.yml`, validate YAML syntax and verify change-routing logic before committing.

---

## Part 2: Second Line — Independent Adversarial Review

Run independent verification in a fresh, clean context (`ANDON_ROLE=verify` / `verify-readonly` by default, or `verify-isolated` in a dedicated isolated worktree):

### 2.1 Clean Inputs & Empirical Verification
1. Read live GitHub state directly (`gh issue view <issue#>`, `gh pr view <pr#> --json title,body,headRefOid,baseRefName,isDraft,mergeable,reviewDecision,reviews,comments,statusCheckRollup`, and `gh pr diff <pr#>`); never trust verbal summaries.
   - In `readonly` mode (default): the workspace may sit on the target branch rather than the PR branch — **never judge PR code by reading working-tree files directly, never modify files inside the repository, and never switch branches**. Run `git fetch` first, then inspect PR code read-only via `gh pr diff`, `git diff`, and `git show <headRefOid>:<path>`.
   - In `isolated` mode: inspect via `gh pr diff`; only run `gh pr checkout <pr#>` and targeted unit tests inside the isolated worktree when reproducing a suspected edge case.
2. **Trust green mechanical CI**: If PR CI checks already passed, do not cold-install dependencies or re-run the entire green suite. If CI is `IN_PROGRESS`, complete static diff, contract, and source review first, then check `gh pr checks <pr#>` once before posting your verdict.
3. **Focus incremental re-reviews**: When prior review rounds exist, inspect the latest `REQUEST_CHANGES` review and its commit SHA (`<sha>`) via `gh pr view <pr#> --json reviews,comments` first. Review the `<sha>..HEAD` incremental diff (`git diff <sha>..HEAD` / `gh pr diff <pr#>`) and added regression tests to confirm each Blocker is closed with no new regressions.
4. For third-party library, OS, or platform behavior differences, verify against dependency source code or actual command output.

### 2.2 Adversarial Review Checklist
Inspect in order:
1. **Contracts & invariants**: Check every Issue `invariant` and `acceptance` criterion; confirm tests verify real behavior rather than mirroring implementation.
2. **Boundaries & honesty**: Confirm every modified file is within `scope` (and `design.yaml` stays valid via `andon design check` if present). If PR `deviations` is not `none`, confirm the Issue body was updated and no invariant was weakened.
3. **High-risk defects**:
   - Cross-session/concurrency races, state rollback, and idempotency;
   - Third-party library, OS, and platform differences (error codes, locale formats, lifecycles);
   - Regexes, empty/null inputs, extreme values, malformed inputs, and adversarial boundaries.
4. **Prevent over-blocking**: Respect Issue `non_goals`; do not block merge over out-of-scope items or subjective style preferences.

### 2.3 Post the PR Review & Route Outcome (`task::verify` -> `status::done` / `task::implement` / `status::block`)
Submit a structured review via `gh pr review` (binding the review to the current `HEAD` commit OID):
- **Same-account repository rule**: If the authenticated `gh` user is the PR author, GitHub rejects `--approve` / `--request-changes`; post via `gh pr review <pr#> --comment --body-file <path>` (write temporary review body files outside the repository such as under `/tmp`). `andon pr close` parses the structured verdict line from review bodies.
- **Blocker (blocks merge)**: Violated `invariants`, unmet `acceptance`, real bugs/races, out-of-`scope` edits, or missing critical evidence. Cite exact file locations and reasoning.
- **Suggestion (non-blocking)**: Optional improvements that do not block merge.
- **Verdict & routing**: Include a structured verdict line (`## Verdict: \`APPROVE\`` or `## Verdict: \`REQUEST_CHANGES\``):
  - `REQUEST_CHANGES` (or CI failure / merge conflicts): routes the task from `task::verify` back to `task::implement` + `status::todo` for fixes and regression tests. Online rework rounds count PR `REQUEST_CHANGES` reviews since the latest `andon:unblock` anchor; reaching `reworkLimit` sets `status::block` (keeping the current `task::*`) until a human resolves it and runs `andon issue unblock <issue#>`.
  - `APPROVE` bound to current `HEAD` while CI is pending: return the task to `task::verify` + `status::todo` so a subsequent `Verify` turn runs closeout once CI passes.
  - `APPROVE` bound to current `HEAD` with green CI and no merge conflicts: run `andon pr close <issue#> <pr#>`, which verifies all gates, merges the PR, closes the Issue, and sets `task::verify` + `status::done`.

> Re-review after fixes must run in a fresh clean context; never self-approve inside the implementation session.
