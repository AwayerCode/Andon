---
name: andon-design
description: "AI-native engineering pipeline design-stage workflow: gather evidence from source code and live data, then produce a four-section Issue with a minimal YAML contract as the single authoritative snapshot."
---

# Task Design (Design)

Operate in the `Design` (`stage::design::*`) stage of the `Design -> Implement ⇄ Verify -> Done` pipeline. Focus on converging requirements into an **evidence-backed, sharply bounded, independently verifiable** authoritative Issue before advancing it to `stage::implement::pending`.

> **Read-only workspace boundary**: During `Design` (`stage::design::*`), stay strictly read-only on repository files and git branches — never modify or create files inside the repository, never switch branches, and never open PRs or post PR reviews. Write temporary Issue body files outside the repository (e.g., under `/tmp`) or pipe via `--body-file -`.

## 1. Pre-Design Verification
1. Check project core goals and red lines first to confirm task boundaries and real value.
2. Always inspect the latest trunk source code, underlying dependency source, or real runtime data; **never rely on stale session memory or guesswork** (especially for third-party library/OS behavior, error codes, or locale formatting).
3. **Repository-wide caller scan**: Before changing any data field, error code, enum, status reason, or auth guard, run `git grep` across the entire repository to locate every read/write caller and upstream/downstream auth policy. Include all affected endpoints and interface contract snapshots in `scope` to prevent first-round rejections from missed callers.

## 2. Right-Size & Decompose Before Authoring
1. **Single-turn sizing target**: Size each executable Issue so a single focused `implement` pass (including unit tests, builds, and live verification) completes reliably within one stage budget (~5–15 minutes, ideally a few hundred to ~1,000 LOC of cohesive changes).
2. **Split triggers**: Decompose into 2+ vertically verifiable Issues whenever work spans >1 distinct architectural layer or independent risk domain, such as:
   - Core state machine/protocol/IPC engine + platform-specific OS FFI or UI driver;
   - Schema/config changes + multi-platform runtime + interactive TUI/UI;
   - Unrelated cleanups or refactors bundled alongside new feature work.
3. **Vertical & scope-disjoint slicing**:
   - Every child Issue must deliver a standalone, buildable, unit-tested vertical slice (never leave half-wired broken trunk code).
   - Verify `scope` disjointness across sibling Issues so `andon auto` or parallel implementers can dispatch them concurrently; when strict ordering is required, state the prerequisite Issue clearly in `Execution Plan`.

## 3. Author the Issue Contract
Every executable Issue must start with a minimal `yaml` block (required keys are defined solely by `issue.contract` in repository-root `andon.yaml`), followed by a four-section body:

```yaml
scope: [path/to/file_or_dir, tests/...]   # Allowed modification boundary (must be disjoint across parallel tasks)
invariants:
  - "Non-negotiable invariant 1"
non_goals:
  - "Work explicitly excluded from this issue"
acceptance:
  - "Reproducible, verifiable behavior or edge condition"
```

Include these four sections below the YAML block:
1. **Goal**: Core problem being solved and expected outcome.
2. **Design**: Architectural boundaries, data models/interface contracts, key state transitions, error handling, and empirical evidence.
3. **Execution Plan**: File boundaries, step-by-step checklist, and prerequisites.
4. **Acceptance Criteria**: Verifiable behaviors, adversarial edge cases, and required checks/tests/builds.

> The Issue body is the single authoritative snapshot and must be self-contained for a **completely stateless implementer with zero prior context**. Any later design change or relaxed trade-off must be written back directly into the Issue body — never layered in comments.

## 4. Converge, Hand Off, or Escalate (`stage::design::*` -> `stage::implement::pending` / `stage::design::error`)
1. **New Issue creation**: Write the body to a file outside the repository (or pipe via stdin) and create via `andon issue create --title <title> --body-file <path>`. A valid YAML contract initializes `task::ready` + `stage::implement::pending`; raw unrefined intake uses `--design` to initialize `task::ready` + `stage::design::pending`.
2. **Existing `Design` convergence**: When refining an existing Issue (e.g., via `andon task design <issue#>` or `andon auto`), write the converged four-section specification back via `andon issue update <issue#> --body-file <path>`. This validates the YAML contract and automatically advances `stage::design::*` -> `stage::implement::pending` (and sets `task::in-progress`). Never mutate `task::*` labels directly via raw `gh issue edit`.
3. **Ambiguity or premise conflict (`stage::design::error`)**: If requirements are ambiguous, underspecified, or contradict existing code or invariants, **do not guess** — post a clear comment explaining the blocker and transition the stage label to `stage::design::error` via `gh issue edit <issue#> --add-label stage::design::error --remove-label stage::design::running` (or removing `stage::design::pending` if present, while preserving `task::*` so a human owner can resolve and restore `stage::design::pending`).
4. **Disjointness check**: Before creating or dispatching sibling tasks in parallel, verify that their `scope` boundaries are completely disjoint; compact or refresh long sessions between phases to prevent context drift.
