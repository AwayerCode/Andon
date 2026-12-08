---
name: andon-design
description: "Design Loop role skill: research source code and live data read-only, decompose work into vertical scope-disjoint Issues, and write an authoritative four-section Issue with a YAML contract onto the shared GitHub Data platform."
---

# Task Design (Design Loop)

Operate as an independent `Design` Loop (human or AI) reading and writing the shared GitHub `Data` platform (`status::design -> status::implement <-> status::verify -> status::done`, with `status::human` for escalation). Claim an eligible Issue in `status::design` (`claim::design`), converge requirements into an **evidence-backed, sharply bounded, independently verifiable** authoritative Issue, advance it to `status::implement` once ready, and release `claim::design`.

> **Read-only workspace boundary**: During `Design` (`ANDON_ROLE=design`), stay strictly read-only on repository files and git branches — never modify or create files inside the repository, never switch branches, never open PRs, never post PR reviews, and never mutate `status::*` or `claim::*` labels via raw `gh issue edit`. Write temporary Issue body files outside the repository (e.g., under `/tmp`) or pipe via `--body-file -`.

## 1. Pre-Design Verification
1. Check project core goals and red lines first to confirm task boundaries and real value.
2. Always inspect the latest trunk source code, underlying dependency source, or real runtime data; **never rely on stale session memory or guesswork** (especially for third-party library/OS behavior, error codes, or locale formatting).
3. **Repository-wide caller scan**: Before changing any data field, error code, enum, status reason, or auth guard, run `git grep` across the entire repository to locate every read/write caller and upstream/downstream auth policy. Include all affected endpoints and interface contract snapshots in `scope` to prevent first-round rejections from missed callers.

## 2. Right-Size & Decompose Before Authoring
1. **Single-turn sizing target**: Size each executable Issue so a single focused `Implement` Loop turn (including unit tests, builds, and live verification) completes reliably within one cycle budget (~5–15 minutes, ideally a few hundred to ~1,000 LOC of cohesive changes).
2. **Split triggers**: Decompose into 2+ vertically verifiable Issues whenever work spans >1 distinct architectural layer or independent risk domain, such as:
   - Core state machine/protocol/IPC engine + platform-specific OS FFI or UI driver;
   - Schema/config changes + multi-platform runtime + interactive TUI/UI;
   - Unrelated cleanups or refactors bundled alongside new feature work.
3. **Vertical & scope-disjoint slicing**:
   - Every child Issue must deliver a standalone, buildable, unit-tested vertical slice (never leave half-wired broken trunk code).
   - Verify `scope` disjointness across sibling Issues so multiple independent `Implement` Loops can claim and execute them concurrently.
   - **Prerequisite dependency convention (no central graph scheduler)**: Downstream Issues with open prerequisite dependencies must remain in `status::design` (listing prerequisites in `Execution Plan` or native GitHub Issue relationships) until all prerequisite Issues merge and close. Only advance an Issue to `status::implement` when every prerequisite is merged so any `Implement` Loop can claim it independently.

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

> The Issue body is the single authoritative snapshot and must be self-contained for a **completely stateless `Implement` Loop with zero prior context**. Any later design change or relaxed trade-off must be written back directly into the Issue body — never layered in comments.

## 4. Converge, Hold, or Escalate (`status::design` -> `status::implement` / `status::human`)
1. **New Issue creation**: Write the body to a file outside the repository (or pipe via stdin) and create via `andon issue create --title <title> --body-file <path>`. A valid YAML contract initializes `status::implement`; pass `--design` to initialize `status::design` for raw unrefined intake or for downstream Issues waiting on open prerequisites.
2. **Existing Issue convergence**: Write the converged four-section specification back via `andon issue update <issue#> --body-file <path>`. This validates the YAML contract, clears `claim::*`, and advances `status::design` -> `status::implement`. If the Issue still has open prerequisites, pass `--keep-design` so it remains in `status::design` until prerequisites merge; once all prerequisites are closed, run `andon issue update <issue#> --body-file <path>` (without `--keep-design`) to advance it to `status::implement`.
3. **Ambiguity or premise conflict (`status::human`)**: If requirements are ambiguous, underspecified, or contradict existing code or invariants, **do not guess** — post a clear comment via `gh issue comment <issue#> --body ...` explaining the exact blocker and stop without advancing the Issue (never mutate `status::*` or `claim::*` labels via raw `gh issue edit`). The `Design` Loop escalates unresolved blockers to `status::human` (clearing `claim::design`) until a human resolves the issue and runs `andon issue recover <issue#> --to status::design` or `--to status::implement`.
4. **Disjointness check**: Before advancing sibling Issues to `status::implement`, verify that their `scope` boundaries are completely disjoint; compact or refresh long sessions between tasks to prevent context drift.
