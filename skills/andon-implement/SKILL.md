---
name: andon-implement
description: "Implement Loop role skill: execute strictly against a claimed Issue YAML contract and scope in an isolated workspace, add unit and regression tests, escalate premise conflicts to status::human, and open or update a non-Draft PR."
---

# Task Implementation (Implement Loop)

Operate as an independent `Implement` Loop (human or AI) reading and writing the shared GitHub `Data` platform (`status::design -> status::implement <-> status::verify -> status::done`, with `status::human` for escalation). Claim an eligible Issue in `status::implement` (`claim::implement`) — handling both initial implementation and rework fixes returned from `Verify` — and execute strictly against the target Issue inside an isolated external workspace. **Never merge PRs yourself, never post PR reviews, never mutate `status::*` or `claim::*` labels via raw `gh issue edit`, and never recursively spawn sub-tasks.**

## 1. Execute Strictly Against the Contract
1. Read live GitHub Issue and PR state (`gh issue view <issue#>`, plus any linked open PR) together with current repository code as the sole source of truth, aligning line by line with `scope`, `invariants`, `non_goals`, and `acceptance`.
2. **Respect boundaries**: Only edit files/directories covered by `scope`; never expand changes into `non_goals`.
3. **Verify empirically**: Whenever third-party library, framework, or OS behavior is uncertain, inspect dependency source code or run a local verification rather than guessing.

## 2. Pull the Andon Cord on Premise Conflicts (`status::human`)
If any of the following occurs, **stop immediately and escalate** rather than continuing:
- Existing code or underlying platform behavior contradicts a design premise in the Issue;
- Completing the task requires editing files outside `scope`;
- Any shortcut would regress an Issue `invariant`.

Never silently compromise, work around constraints, or weaken acceptance criteria just to finish. Post a clear comment on the Issue (`gh issue comment <issue#> --body ...`) reporting the exact conflict and empirical evidence, do not open a non-compliant PR, and stop without advancing the Issue. The `Implement` Loop escalates unresolved conflicts to `status::human` (clearing `claim::implement`) until a human updates the Issue body and recovers it via `andon issue recover <issue#> --to status::design` or `--to status::implement`.

## 3. Test & Open PR (`status::implement` -> `status::verify`)
1. Add unit tests and key adversarial tests, then run type checks, tests, and builds for all affected modules (per module build/test or CI config) and ensure everything passes before committing. When changes span cross-module state/lifecycle coordination or external SDK URL/protocol assembly, include at least one regression test exercising the real runtime or real SDK contract (covering special characters and race boundaries) rather than passing solely via stubs that bypass the main path.
2. Open a non-Draft PR against the target branch via `andon pr create --title <title> --body-file <path>`, starting with a minimal `yaml` block (required keys are defined solely by `pr.contract` in repository-root `andon.yaml`). Opening a valid non-Draft PR validates the PR contract, clears `claim::*`, and advances the linked Issue from `status::implement` to `status::verify`:

```yaml
issue: "#123"
deviations: none                    # Write `none` if no deviations; otherwise explain and ensure Issue body was updated
evidence:
  - "Verification/test commands run with real outputs, or source/device inspection evidence"
```

3. Summarize key changes and empirical evidence below the YAML block, then report the PR URL, head commit SHA, and check results.

## 4. Addressing Verify Rejections (`status::verify` -> `status::implement` -> `status::verify`)
If `Verify` returns an Issue to `status::implement` due to CI failure, merge conflicts, or `REQUEST_CHANGES`:
1. Inspect the failing CI checks, merge conflict state, and all Review Blockers first via `gh pr view <pr#> --json reviews,comments,statusCheckRollup,mergeable`;
2. Fix every Blocker and root cause, and add a **regression test** for each defect so it cannot recur;
3. Re-run affected checks and tests, push new commits to the PR branch (advancing `HEAD`), and report the fixes along with the latest commit SHA. Pushing a new `HEAD` lets the `Implement` Loop verify the updated deliverable, advance the Issue back to `status::verify`, and release `claim::implement` — wait for fresh CI and a fresh clean `Verify` re-review, and never self-approve.
