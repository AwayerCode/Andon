---
name: andon-manage
description: "AI-native engineering pipeline orchestration, Issue/PR lifecycle, and sub-agent coordination using the global andon CLI and repository-root andon.yaml to drive issue creation, task context packaging, review gates, and merge closeout."
---

# Engineering Pipeline Orchestration & Lifecycle Management (Manage)

Drive GitHub Issues, PRs, and multi-role sub-agent coordination through the single project config `andon.yaml` at the repository root and the stateless Go CLI (`andon`, requiring only `git` + `gh`), with zero project hardcoding and zero host coupling:

## 1. Issue & Board Management (`andon issue`)
1. Create all executable Issues (excluding labels listed in `andon.yaml`'s `issue.exemptLabels`) via `andon issue create --title <title> --body-file <path>`. This validates the YAML contract, opens the Issue, and adds it to the Project board as Todo (automatically skipped in board-free mode).
2. When designs change or trade-offs are relaxed, update the Issue body via `andon issue update <issue#> --body-file <path>` to validate the contract and rewrite the body.
3. Sync existing Issues onto the board or transition their status via `andon issue status <issue#> [todo|in-progress|done]`. **Specify execution order on demand** rather than maintaining manual numeric priority rankings on the board.
4. GitHub Issues/PRs and GitHub Projects boards are the sole source of truth for status; never duplicate status fields inside Issue bodies or YAML contracts.

## 2. Headless Task Packets & Worktree Acceleration (`andon task` / `andon worktree`)
1. **Implementation task packet**: Before parallel dispatch, verify that each task's `scope` is strictly disjoint. Run `andon task implement <issue#> [--out <path>] [--json] [--dry-run]` to validate that the Issue is `OPEN` with a valid YAML contract, sync the board to In Progress (all logs/warnings go to `stderr`, keeping `stdout` clean), and emit a task packet containing the standard `# Task: Implement Issue #<N>` header, authoritative Issue body, and `andon-implement/SKILL.md`.
2. **Initial review & automatic incremental re-review packet**: Run `andon task review <issue#> <pr#> [--since <sha>] [--workspace readonly|isolated] [--out <path>] [--json] [--dry-run]` to validate Issue/PR contracts and pairing in parallel, block redundant re-reviews with no new commits, auto-detect full vs. incremental review, and inline objective snapshots (Issue/PR/CI plus any unclosed prior `REQUEST_CHANGES` verbatim) alongside `andon-review/SKILL.md`. **Never inject subjective prose summaries into the packet.** Defaults to `--workspace readonly`; pass `--workspace isolated` explicitly when adversarial tests must be executed in an isolated worktree.
3. **Mandatory verbatim first-prompt injection**: When spawning a sub-agent from your host, **always inject the verbatim content of the `andon task` packet directly as the sub-agent's first prompt** (never pass only an `--out` file path for the sub-agent to read later, or PreToolUse role detection `DetectRole` will degrade to `coordinator`). If your host terminal merges stdout/stderr or truncates long output, write to disk with `--out <path>` (or `--out <path> --json`, where stdout JSON returns only `outPath` and metadata without duplicating `prompt`), then read the file and inject its verbatim text.
4. **Worktree placement & dependency acceleration**: Always create isolated git worktrees **outside the repository root** (e.g., `/tmp/andon-worktrees/issue-<N>-impl` or a sibling directory — **never** inside `<repoRoot>/.claude/worktrees/` or any subdirectory of `<repoRoot>` so the main working tree stays clean). Inside a newly created isolated git worktree, run `andon worktree setup [--dry-run]` to parallel CoW-clone `worktree.cloneDirs` from `andon.yaml` atomically (no-op in the main repo). Multi-agent process scheduling and worktree creation/removal belong to your host runtime (or raw `git worktree`).

## 3. PR Submission & Acceptance Closeout (`andon pr`)
1. **Open PR**: After implementation is complete, run `andon pr create --title <title> --body-file <path>` to validate the PR contract and open a PR against the configured target branch.
2. **Closeout after approval**: Once the review verdict is `APPROVE` and all CI checks are green, remove the completed task's isolated worktree via your host (or `git worktree remove`) first to release the local branch lock, then run `andon pr close <issue#> <pr#>`:
   - Validates the PR contract, Issue pairing, latest structured `APPROVE` (bound to current HEAD), and green CI;
   - Squash-merges the PR into the target branch, then closes the Issue, updates the board to Done, and deletes the remote branch in parallel while safely deleting the local branch if unused.
3. **Cleanup & non-task merges**: Clean up isolated worktrees after closeout or abort via your host (or `git worktree remove`). Merge non-issue PRs (such as release PRs) with `andon pr merge <pr#>`.
