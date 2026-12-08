---
name: andon-implement
description: "Implement role skill: execute strictly against an Issue YAML contract and scope in an isolated workspace, add unit and regression tests, escalate premise conflicts to status::block, and open or update a non-Draft PR."
---

# Task Implementation (`task::implement`)

Operate as an `Implement` Agent (via `andon auto`, `andon loop implement`, or manually) against the shared GitHub `Data` platform (`task::design` / `task::implement` / `task::verify` x `status::todo` / `status::in-progress` / `status::block` / `status::done`). Take a `task::implement` Issue (`status::in-progress` while active) — either initial implementation or rework returned from `Verify` — and execute strictly against the Issue contract inside an isolated external worktree. **Never merge PRs yourself, never post PR reviews, never mutate `task::*` or `status::*` labels via raw `gh issue edit`, and never spawn sub-tasks.**

## 1. Execute Strictly Against the Contract
1. Read live GitHub Issue and PR state (`gh issue view <issue#>`, plus any linked open PR) together with current repository code as the sole source of truth, aligning line by line with `scope`, `invariants`, `non_goals`, and `acceptance`.
2. **Respect boundaries**: Only edit files/directories covered by `scope`; never expand changes into `non_goals`.
3. **Verify empirically**: Whenever third-party library, framework, or OS behavior is uncertain, inspect dependency source code or run a local check rather than guessing.

## 2. Pull the Andon Cord on Premise Conflicts (`status::block`)
Stop immediately and block rather than working around any of the following:
- Existing code or underlying platform behavior contradicts a design premise in the Issue;
- Completing the task requires editing files outside `scope`;
- Any shortcut would regress an Issue `invariant`.

Never silently compromise or weaken acceptance criteria just to finish. Post a clear comment on the Issue (`gh issue comment <issue#> --body ...`) with the exact conflict and empirical evidence, do not open a non-compliant PR, and stop without advancing the Issue. The task stays on `task::implement` with `status::block` until a human updates the Issue body and runs `andon issue unblock <issue#>`.

## 3. Test & Open PR (`task::implement` -> `task::verify`)
1. Add unit tests and key adversarial tests, then run type checks, tests, builds, and `andon design check` (when root `design.yaml` exists) for all affected modules before committing. For cross-module state/lifecycle coordination or external SDK protocol assembly, include at least one regression test exercising the real runtime or real contract.
2. Open a non-Draft PR against the configured target branch via `andon pr create --title <title> --body-file <path>`, starting with a minimal `yaml` block (required keys come from `pr.contract` in `andon.yaml`). `andon pr create` validates the PR contract, enforces `scope`, runs `andon design check` when root `design.yaml` is present, and advances the linked Issue to `task::verify` + `status::todo`:

```yaml
issue: "#123"
deviations: none                    # Write `none` if no deviations; otherwise explain and ensure Issue body was updated
evidence:
  - "Verification/test commands run with real outputs, or source/device inspection evidence"
```

3. Summarize key changes and empirical evidence below the YAML block, then report the PR URL, head commit SHA, and check results.

## 4. Addressing Verify Rejections (`task::verify` -> `task::implement` -> `task::verify`)
If `Verify` returns an Issue to `task::implement` + `status::todo` due to CI failure, merge conflicts, or `REQUEST_CHANGES`:
1. Inspect failing CI checks, mergeable state, and all Review Blockers via `gh pr view <pr#> --json reviews,comments,statusCheckRollup,mergeable`;
2. Fix every Blocker and root cause, and add a **regression test** for each defect;
3. Re-run affected checks and tests, push new commits to the PR branch (advancing `HEAD`), and report the fixes with the latest commit SHA. Pushing a new `HEAD` lets `andon auto` / `andon loop implement` advance the Issue back to `task::verify` + `status::todo` for fresh CI and fresh clean `Verify` review. Never self-approve.
