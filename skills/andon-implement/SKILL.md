---
name: andon-implement
description: "AI-native engineering pipeline implementation-stage workflow: execute strictly against the Issue YAML contract and scope in an isolated workspace, add unit and regression tests, pull the Andon cord on design conflicts, and open a PR with a minimal YAML contract."
---

# Task Implementation (Implement)

Operate in the `Implement` (`stage::implement::*`) stage of the `Design -> Implement ⇄ Verify -> Done` pipeline, handling both initial implementation and rework fixes strictly against the target Issue inside an isolated external workspace. **Never merge PRs yourself, never mutate `task::*`/`stage::*` labels via raw `gh issue edit`, and never recursively spawn sub-tasks.**

## 1. Execute Strictly Against the Contract
1. Treat the target Issue body and current repository code as the sole source of truth, aligning line by line with `scope`, `invariants`, `non_goals`, and `acceptance`.
2. **Respect boundaries**: Only edit files/directories covered by `scope`; never expand changes into `non_goals`.
3. **Verify empirically**: Whenever third-party library, framework, or OS behavior is uncertain, inspect dependency source code or run a local verification rather than guessing.

## 2. Pull the Andon Cord on Premise Conflicts (`stage::implement::error`)
If any of the following occurs, **stop immediately and escalate to the coordinator/design owner**, waiting until the Issue body is updated before continuing:
- Existing code or underlying platform behavior contradicts a design premise in the Issue;
- Completing the task requires editing files outside `scope`;
- Any shortcut would regress an Issue `invariant`.

Never silently compromise, work around constraints, or weaken acceptance criteria just to finish. Report the exact conflict and evidence clearly (without opening a non-compliant PR); the coordinator or `andon auto` pipeline transitions the Issue to `stage::implement::error` (preserving `task::*`) until a human resolves the premise and restores `stage::implement::pending`.

## 3. Test & Open PR (`stage::implement::*` -> `stage::verify::pending`)
1. Add unit tests and key adversarial tests, then run type checks, tests, and builds for all affected modules (per module `package.json` or CI config) and ensure everything passes before committing. When changes span cross-module state/lifecycle coordination or external SDK URL/protocol assembly, include at least one regression test exercising the real runtime or real SDK contract (covering special characters and race boundaries) rather than passing solely via stubs that bypass the main path.
2. Open a non-Draft PR against the target branch via `andon pr create --title <title> --body-file <path>`, starting with a minimal `yaml` block (required keys are defined solely by `pr.contract` in repository-root `andon.yaml`). Opening a valid non-Draft PR automatically advances the linked Issue from `stage::implement::*` to `stage::verify::pending` (with `task::in-progress`):

```yaml
issue: "#123"
deviations: none                    # Write `none` if no deviations; otherwise explain and ensure Issue body was updated
evidence:
  - "Verification/test commands run with real outputs, or source/device inspection evidence"
```

3. Summarize key changes and empirical evidence below the YAML block, then report the PR URL, head commit SHA, and check results.

## 4. Addressing Verify Rejections (`stage::verify::*` -> `stage::implement::pending` -> `stage::verify::pending`)
If `Verify` routes a PR back to `Implement` (`stage::implement::pending`) due to CI failure, merge conflicts, or `REQUEST_CHANGES`:
1. Inspect the failing CI checks, merge conflict state, and all Review Blockers first via `gh pr view <pr#> --json reviews,comments,statusCheckRollup`;
2. Fix every Blocker and root cause, and add a **regression test** for each defect so it cannot recur;
3. Re-run affected checks and tests, push new commits to the PR branch (advancing `HEAD` to re-enter `stage::verify::pending`), and report the fixes along with the latest commit SHA — wait for fresh CI and a fresh clean re-review, and never self-approve.
