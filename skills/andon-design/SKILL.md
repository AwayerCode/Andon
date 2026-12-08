---
name: andon-design
description: "Design role skill: research source code and live data read-only, decompose work into vertical scope-disjoint Issues, and write an authoritative four-section Issue with a YAML contract onto the shared GitHub Data platform."
---

# Task Design (`task::design`)

Operate as a `Design` Agent (via `andon auto`, `andon loop design`, or manually) against the shared GitHub `Data` platform (`task::design` / `task::implement` / `task::verify` x `status::todo` / `status::in-progress` / `status::block` / `status::done`). Take a `task::design` Issue (`status::in-progress` while active), converge requirements into an evidence-backed, sharply bounded, independently verifiable authoritative Issue, and advance it to `task::implement` + `status::todo` (or hold it at `task::design` + `status::done` until prerequisites merge).

> **Read-only workspace boundary**: Under `ANDON_ROLE=design`, keep repository files and git branches strictly read-only. Never modify or create files inside the repository, never switch branches, never open PRs, never post PR reviews, and never mutate `task::*` labels via raw `gh issue edit`. Write temporary Issue body files outside the repository (e.g., under `/tmp`) or pipe via `--body-file -`.

## 1. Pre-Design Verification
1. Check project core goals and red lines first to confirm task boundaries and real value.
2. Inspect the latest trunk source code, dependency source, or real runtime data; never rely on stale memory or guesswork.
3. **Repository-wide caller scan**: Before changing any data field, error code, enum, status reason, or auth guard, run `git grep` across the entire repository to locate every caller and policy. Include all affected files and tests in `scope` so implementation does not hit out-of-scope conflicts.
4. **Architecture structure (`design.yaml`)**: When the repository has a root `design.yaml` (checked by `andon design check` and shown in `andon auto` / `andon board`), any Task that adds, moves, or removes module directories **must include `design.yaml` in `scope`**.

## 2. Right-Size & Decompose Before Authoring
1. **Single-turn sizing**: Size each executable Issue so a single `Implement` turn (code, unit tests, builds, verification) completes reliably within one cycle budget (~5–15 minutes, cohesive change set).
2. **Split triggers**: Decompose into 2+ vertically verifiable Issues whenever work spans multiple architectural layers or independent risk domains (for example, core state machine + platform FFI/UI driver, schema/config + runtime + TUI, or unrelated cleanups bundled with a feature).
3. **Vertical & scope-disjoint slicing**:
   - Every child Issue must deliver a standalone, buildable, unit-tested vertical slice.
   - Keep `scope` disjoint across sibling Issues so `andon auto` can run multiple `Implement` agents concurrently without overlap.
   - **Prerequisite convention**: Downstream Issues with open prerequisite Issues must stay at `task::design` + `status::done` (listing prerequisites in `Execution Plan`) until all prerequisites merge and close. Only release an Issue to `task::implement` + `status::todo` once every prerequisite is merged.

## 3. Author the Issue Contract
Start every executable Issue with a minimal `yaml` block (required keys come from `issue.contract` in `andon.yaml`), followed by four sections:

```yaml
scope: [path/to/file_or_dir, tests/...]   # Allowed modification boundary (disjoint across parallel tasks; include design.yaml if module dirs change)
invariants:
  - "Non-negotiable invariant 1"
non_goals:
  - "Work explicitly excluded from this issue"
acceptance:
  - "Reproducible, verifiable behavior or edge condition"
```

Include these four sections below the YAML block:
1. **Goal**: Core problem and expected outcome.
2. **Design**: Architectural boundaries, data models/interfaces, key state transitions, error handling, and empirical evidence.
3. **Execution Plan**: File boundaries, step-by-step checklist, and prerequisites.
4. **Acceptance Criteria**: Verifiable behaviors, edge cases, and required checks/tests/builds.

> The Issue body is the sole authoritative specification for a stateless `Implement` agent with zero prior context. Write any later design update directly back into the Issue body instead of layering it in comments.

## 4. Converge, Hold, or Block (`task::design`)
1. **Create a new Issue**: Write the body outside the repository (or pipe via stdin) and run `andon issue create --title <title> --body-file <path>`. A valid YAML contract initializes `task::implement` + `status::todo`; pass `--design` to initialize `task::design` + `status::todo` for raw intake or downstream Issues waiting on prerequisites.
2. **Converge an existing Issue**: Write the converged four-section specification back via `andon issue update <issue#> --body-file <path>`. This validates the YAML contract and advances `task::design` -> `task::implement` + `status::todo`. If prerequisites are still open, pass `--keep-design` to mark it `task::design` + `status::done`; once prerequisites close, release it via `andon issue update` or the `Tasks` view in `andon auto`.
3. **Ambiguity or premise conflict (`status::block`)**: If requirements are ambiguous, underspecified, or contradict existing code or invariants, do not guess. Post a comment via `gh issue comment <issue#> --body ...` stating the exact blocker and stop without advancing the Issue. Unresolved blockers remain on `task::design` with `status::block` until a human resolves the conflict and runs `andon issue unblock <issue#>`.
4. **Disjointness check**: Before releasing sibling Issues to `task::implement` + `status::todo`, confirm their `scope` paths are disjoint.
