---
name: andon-implement
description: "AI-native engineering pipeline implementation-stage workflow: execute strictly against the Issue YAML contract and scope in an isolated workspace, add unit and regression tests, pull the Andon cord on design conflicts, and open a PR with a minimal YAML contract."
---

# Task Implementation (Implement)

Implement and self-test strictly against the target Issue inside an isolated workspace. **Never merge PRs yourself or recursively spawn sub-tasks.**

## 1. Execute Strictly Against the Contract
1. Treat the target Issue body and current repository code as the sole source of truth, aligning line by line with `scope`, `invariants`, `non_goals`, and `acceptance`.
2. **Respect boundaries**: Only edit files/directories covered by `scope`; never expand changes into `non_goals`.
3. **Verify empirically**: Whenever third-party library, framework, or OS behavior is uncertain, inspect dependency source code or run a local verification rather than guessing.

## 2. Pull the Andon Cord on Premise Conflicts
If any of the following occurs, **stop immediately and escalate to the coordinator/design owner**, waiting until the Issue body is updated before continuing:
- Existing code or underlying platform behavior contradicts a design premise in the Issue;
- Completing the task requires editing files outside `scope`;
- Any shortcut would regress an Issue `invariant`.

Never silently compromise, work around constraints, or weaken acceptance criteria just to finish.

## 3. Test & Open PR
1. Add unit tests and key adversarial tests, then run type checks, tests, and builds for all affected modules (per module `package.json` or CI config) and ensure everything passes before committing. When changes span cross-module state/lifecycle coordination or external SDK URL/protocol assembly, include at least one regression test exercising the real runtime or real SDK contract (covering special characters and race boundaries) rather than passing solely via stubs that bypass the main path.
2. Open a PR against the target branch via `andon pr create --title <title> --body-file <path>`, starting with a minimal `yaml` block (required keys are defined solely by `pr.contract` in repository-root `andon.yaml`):

```yaml
issue: "#123"
deviations: none                    # Write `none` if no deviations; otherwise explain and ensure Issue body was updated
evidence:
  - "Verification/test commands run with real outputs, or source/device inspection evidence"
```

3. Summarize key changes and empirical evidence below the YAML block, then report the PR URL and check results.

## 4. Addressing Review Rejections
If a PR receives `REQUEST_CHANGES`:
1. Read all Blockers first via `gh pr view <pr#> --json reviews,comments`;
2. Fix every Blocker and add a **regression test** for each defect so it cannot recur;
3. Re-run affected checks and tests, push new commits, and report the fixes along with the latest commit SHA — wait for a fresh clean re-review and never self-approve.
