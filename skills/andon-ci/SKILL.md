---
name: andon-ci
description: "AI-native engineering pipeline CI automated quality-gate specification: design, maintain, and troubleshoot the first-line mechanical verification pipeline (.github/workflows/ci.yml and offline checks/regression gates), and codify review or production lessons into deterministic CI checks."
---

# CI Mechanical Quality Gate (CI · Verify Line 1)

CI is the **first line of defense inside the `Verify` (`stage:verify`) stage** of the `Design -> Implement ⇄ Verify -> Done` pipeline (deterministic mechanical verification in a clean cloud environment), complementing the second line of independent adversarial review (`andon-review`). Routine PR CI runs automatically on GitHub Actions and is enforced by `andon pr close`:
- While required CI checks are pending, the task waits in `stage:verify`.
- When CI fails or merge conflicts appear, `Verify` routes the task back to `stage:implement` for root-cause fixes and regression tests (or transitions to `state:blocked` once rework limits are reached).
- Only when both 1st-line CI is green **and** 2nd-line review approves current `HEAD` can `andon pr close` merge the PR, close the Issue, and advance labels to `state:done` + `stage:done`.

Load this skill when **designing/editing CI, debugging red builds, or codifying new lessons into CI**.

## 1. Triggers & Quota Discipline
1. **Avoid duplicate runs**: Trigger CI on `pull_request` (plus manual `workflow_dispatch` fallback), not duplicate identical checks on post-merge `push`; enable `cancel-in-progress: true` per branch/PR.
2. **Test what changed**: Use path filtering so only affected sub-projects run; when shared contracts/models (e.g. `shared/*`) change, run all consumers; run the full suite when `ci.yml` itself changes or on manual dispatch; skip builds and tests for docs-only root edits.
3. **Control multiplier runners**: Reserve macOS (10x minutes) and Windows (2x minutes) runners for release/packaging workflows; standardize routine PR checks on `ubuntu-latest`.

## 2. Check Scope & Layering
1. **Keep PR fast gates purely offline and deterministic**: Run clean dependency installs (`npm ci` or equivalent), type checks, architecture/protocol/contract boundary checks, production builds, and offline unit tests; never put network-dependent or flaky tests in required PR gates.
2. **Separate heavy suites**: Do not pack real-database or long end-to-end integration tests into every routine PR check; run them on release PRs (e.g. targeting `main`) or manual dispatches.
3. **Keep routing maps in sync**: Whenever adding a sub-project, stack, architecture script, or test suite, update change-detection mappings and corresponding jobs in `.github/workflows/ci.yml`.

## 3. Promote Second-Line Findings to First-Line Checks (Review -> CI)
1. Whenever independent review or production incidents uncover a reproducible class of defect (e.g. forbidden cross-package imports, authorization gaps, missing soft-delete filters, contract drift), codify it into a deterministic unit test or static check in CI so the first line catches it permanently without relying on human or prompt memory.

## 4. Red-Build Triage & Anti-Cheating Red Lines
1. When CI fails, identify and fix the real root cause (code bug, missing dependency, cross-directory import, or workflow misconfiguration) and re-verify.
2. **Never fake a green build**: Never delete or comment out failing tests, add `continue-on-error: true`, narrow check coverage, or bypass gates to turn CI green.
3. After editing `.github/workflows/ci.yml`, validate YAML syntax locally and verify change-routing logic covers every case before committing.
