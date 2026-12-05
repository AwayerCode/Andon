# Andon System Design

**Andon** (CLI command `andon`) is a pure-Go, completely stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines, depending only on `git` and `gh`. The pure domain model (`Pipeline`, `Task`, `Stage`: `Design -> Implement ⇄ Verify -> Done`) is specified in [business-model.md](business-model.md).

Andon sits at the engineering-pipeline layer above Agent Runtimes / Harnesses (such as Antigravity, Claude Code, or Codex), supporting seamless **semi-automatic** (human/IDE host sessions) and **fully-automatic** (`andon auto`) execution. GitHub Issues (sole authoritative spec + `state:*` / `stage:*` labels), Pull Requests, Reviews, CI Checks, and Git branches are the sole persistent source of truth; Andon writes no local state, cache, or lock files, maintains no separate GitHub Projects board state, and never touches domain business logic.

## 4-Layer Architecture & Directory Structure

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 4 · UI Observers (source/ui/{tui, menubar})                           │
│   Renders 4-column board (Design | Implement | Verify | Done) & status bar  │
│   Consumes immutable Snapshot & TaskLogs; sends idempotent Pipeline cmds    │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Subscribe(Snapshot) + Command API
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 3 · Pipeline Engine (source/pipeline — zero UI dependencies)          │
│   Domain types (Pipeline / Task / Stage), read-only GitHub Scan & 3-tier    │
│   scope locks, stage execution (Design / Implement / Verify), watchdogs,    │
│   retries, label mutations, and single-goroutine Controller loop            │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Stateless atomic capabilities
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 2 · Stateless Atomic Capabilities (source/{shared,github,task,hook,   │
│   workspace}) — contract validation, Issue/PR/Label gates, task packets     │
│   (design / implement / review), CoW worktree setup, PreToolUse gate        │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Live Query / Mutation
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 1 · Single Source of Truth (GitHub Issues/PRs/Reviews/CI + Local Git) │
└─────────────────────────────────────────────────────────────────────────────┘
```

```text
Andon/
├── .github/workflows/      # ci.yml (PR checks & 6-platform build check) / release.yml (v*.*.* static releases)
├── design/                 # Core design specifications (business-model.md / system-design.md)
├── source/                 # Pure-Go implementation (thin CLI + unidirectional domain packages)
│   ├── main.go             # Minimal entrypoint (signal cancellation -> cli.Execute)
│   ├── main_darwin.go      # macOS OS Thread 0 lock (runtime.LockOSThread) for AppKit menu bar host
│   ├── cli/                # Cobra bindings (root / init / clear / doctor / update / auto / status / issue / pr / task / worktree / hook / skill)
│   ├── ui/
│   │   ├── tui/            # Interactive Bubble Tea 4-column Kanban view (Design | Implement | Verify | Done)
│   │   └── menubar/        # macOS purego NSStatusBar monitor & multi-project Unix socket IPC
│   ├── pipeline/           # Core orchestration engine (zero bubbletea / lipgloss / purego imports)
│   │   ├── model.go        #   Pipeline / Task / Stage types, dual-label parsing & 1-to-1 BoardColumn()
│   │   ├── scan.go         #   Pure read-only GitHub scan -> consistency evaluation & 3-tier scope locks
│   │   ├── stage.go        #   Stage execution (Design / Implement / Verify; injectable ExecFunc) & label transitions
│   │   ├── controller.go   #   Single-goroutine Controller loop, private runtime map, Subscribe & TaskLogs
│   │   ├── scope.go        #   Scope path normalization & prefix conflict detection
│   │   ├── worktree.go     #   Isolated external worktree lifecycle & WIP telemetry
│   │   ├── cleanup.go      #   PlanClear / ExecuteClear & branch inspection
│   │   ├── stream.go       #   Headless agent JSONL streaming & process-group shutdown (proc_unix / proc_windows)
│   │   └── demo.go         #   Offline simulated Scan & ExecFunc fixtures
│   ├── github/             # GitHub platform domain: Issue CRUD & dual-label transitions, PR lifecycle, review/CI gates
│   ├── task/               # Headless task context packet assembly (design.go / implement.go / review.go)
│   ├── hook/               # PreToolUse anti-bypass and role-based privilege-escalation gate
│   ├── workspace/          # Target repo governance: init, clear, doctor, self-update, skills, worktree CoW setup
│   └── shared/             # Strict andon.yaml parsing, SemVer check, YAML contract validation, gh/git wrappers, 3-tier skill lookup
├── tests/                  # Unit and regression tests
├── skills/                 # 5 standalone declarative stage skills (andon-{manage,design,implement,ci,review})
├── examples/               # Onboarding templates (andon.yaml / hooks.json)
├── deploy/                 # SHA256-verified installers (install.sh / install.ps1)
├── embed.go                # Root package exporting embedded SkillsFS and ExamplesFS (zero internal deps)
├── go.mod                  # Minimal dependencies (cobra, yaml.v3, bubbletea, lipgloss, purego)
└── Makefile                # install (CGO_ENABLED=0 + -ldflags) / uninstall / build / dist / clean / test / tidy
```

## Core Constraints

- **Zero host coupling & statelessness**: `andon` depends only on `git` and `gh`, writing no local JSON registries, version locks, or caches. `issue`/`pr`/`task`/`status` query GitHub live (read-only `gh` calls retry up to 2 times on transient network/TLS errors); `skill install` checks drift via CRLF-normalized byte comparison; `worktree setup` discovers the main repository via `git worktree list --porcelain` (`EvalSymlinks`-normalized) and performs atomic CoW clones (macOS `cp -Rc` / Linux `cp -a --reflink=always`), cleaning `.andon-tmp.*` on failure with no symlinks.
- **Single-binary embedded assets & 3-tier skill lookup**: `embed.go` embeds `skills/andon-*/SKILL.md` and `examples/*`. Skill management (`andon skill install [--force] [--dry-run]` / `uninstall [--dry-run]`) is strictly project-scoped to the 5 allowlisted `<repoRoot>/.agents/skills/andon-*` directories, never touching `~/.agents/skills/`. `shared.ReadRoleSkill` resolves `ANDON_SKILL_DIR` (strict, no fallback) -> `<repoRoot>/.agents/skills/andon-<role>/SKILL.md` -> embedded `SkillsFS`.
- **Unified project configuration (`andon.yaml`)**: Project-local root config (child worktrees fall back to `<mainRepoRoot>/andon.yaml` via `git rev-parse --git-common-dir`, or zero-subprocess `.git` file parsing in `hook`), validated with `KnownFields(true)`. Core fields: `branches.{dev, prod}`, `auto.{parallel, interval, maxRounds, stageTimeout, idleTimeout, close, default, stages.{design, implement, verify}}` (`{agent, model, effort, timeout}`, retaining `stages.review` as a backwards-compatible alias for `stages.verify`), plus optional `minVersion` and `worktree.cloneDirs`.
- **Unidirectional package DAG**: `embed.go` -> `shared` -> `{github, hook, workspace}`; `{shared, github}` -> `task`; `{shared, github, task}` -> `pipeline` -> `ui/{tui, menubar}` -> `cli` -> `main`. `pipeline` is enforced UI-free at compile time.
- **Onboarding, cleanup & diagnostics**: `andon init` runs full preflight conflict checks before writing `andon.yaml`, managed `# >>> andon >>>` ignore rules, OS-native fail-open `.agents/hooks.json` (`andon-workflow-gate`), and `.agents/skills/andon-*` (offering an interactive Bubble Tea branch/agent/model wizard on TTY). `andon clear` symmetrically removes only Andon-managed entries/files. `andon doctor [--json]` is strictly read-only (`fail` exits non-zero; `warn` does not block).
- **PreToolUse role & anti-bypass guardrail**: `andon hook pre-tool-use` supports both Antigravity (`toolCall` + `transcriptPath`) and Claude Code (`tool_name` + `tool_input` + `transcript_path`) wire formats, taking a zero-I/O Fast Path when commands lack `gh`, `andon`, or `git`, and failing open (`exit 0`) on malformed input. Stateless role detection (`coordinator` / `design` / `implement` / `review-isolated` / `review-readonly`, defaulting review to least-privilege `readonly`) enforces: (1) blocking raw `gh issue create`, body-mutating or unauthorized `state:*`/`stage:*` label-mutating `gh issue edit`, `gh pr create` (unless exempt), and `gh pr merge`; (2) keeping `RoleDesign` and `RoleReviewReadonly` strictly read-only against repository files and branches (blocking workspace write tools inside `RepoRoot`, `gh pr checkout`, `andon worktree setup`, and mutating `git` subcommands, while allowing `RoleDesign` to converge Issue contracts via `andon issue update` or switch state to `state:blocked`); (3) blocking `gh pr review` for `RoleDesign`/`RoleImplement` and `andon pr create` for `RoleDesign`/review roles; (4) blocking non-`RoleCoordinator` sessions from `andon pr close/merge`, `andon task *`, `andon auto` (except `--help`/`--dry-run`), and workspace-mutating admin commands (`andon clear`, `andon init`, `andon update`, `andon skill install|uninstall`); and (5) returning `force_ask` when `RoleCoordinator` invokes `andon pr close --force`.
- **Verified static releases & self-update**: `release.yml` cross-compiles 6 `CGO_ENABLED=0` targets with `SHA256SUMS`. `deploy/install.sh`, `deploy/install.ps1`, and `andon update` verify `SHA256SUMS` before atomic single-binary replacement (`andon update` also delegates project skill sync to the new binary).

## GitHub Platform Mapping & Label Contract

The domain model in [business-model.md](business-model.md) maps directly onto GitHub Issues, PRs, Reviews, and CI:

| Domain Concept | GitHub Realization |
| :--- | :--- |
| **`Task`** | Anchored by GitHub `IssueNumber`; never persisted to local disk. |
| **`Issue` (Authoritative Spec)** | GitHub **Issue** body + validated YAML contract (`Scope`, acceptance criteria). |
| **`PR` (Artifact)** | Bound GitHub **Pull Request** (`OpenPRCount` in `0..1`; `> 1` triggers `state:blocked`). |
| **`Task.state`** | Mutually exclusive Issue label: `state:ready` / `state:in-progress` / `state:blocked` / `state:done`. |
| **`Task.stage`** | Mutually exclusive Issue label: `stage:design` / `stage:implement` / `stage:verify` / `stage:done`. |

- **Admission & label integrity**: Issues carrying neither `state:*` nor `stage:*` labels are ignored as out-of-pipeline. Admitted issues missing either dimension, carrying duplicate labels in the same dimension, or having mismatched terminal labels (`state:done` without `stage:done` or vice versa) are invalid -> flagged for `state:blocked`.
- **Read-only `Scan` vs mutating `Controller` / CLI**:
  - `pipeline.Scan` is **strictly read-only** (zero GitHub writes), so `andon status` and `Pipeline == Off` observation never mutate live labels. `Scan` evaluates label-vs-fact consistency, scope locks, and in-memory scheduler state (`Idle` / `Waiting(reason)` / `Running`), emitting recommended transitions for `Controller`.
  - Label mutations occur **only** via: (1) `Controller` when `Pipeline == On` (or persisting verified outcomes of already-running workers finishing during `Pause`), (2) semi-automatic CLI commands below, or (3) direct human edits on GitHub.
- **Semi-automatic CLI label synchronization** (keeping manual/IDE sessions isomorphic with `andon auto`):
  - `andon issue create`: initializes `state:ready` + `stage:design` (raw issue) or `state:ready` + `stage:implement` (valid YAML contract).
  - `andon issue update`: when a `stage:design` issue converges to a valid YAML contract, advances `stage:design` -> `stage:implement` (and `state:ready` -> `state:in-progress`).
  - `andon pr create`: upon creating a non-Draft bound PR from `stage:implement`, advances `stage:implement` -> `stage:verify` (and ensures `state:in-progress`).
  - `andon pr close`: upon merging PR and closing Issue from `stage:verify`, switches labels to `state:done` + `stage:done`.
- **Strict label-vs-fact consistency gate** (never auto-rewriting drifted labels; any mismatch transitions `state:*` -> `state:blocked`, preserving `stage:*` for diagnosis):
  - **`stage:design`**: requires `OpenPRCount == 0` and no valid YAML contract yet.
  - **`stage:implement`**: requires valid Issue contract and `OpenPRCount <= 1`; if `OpenPRCount == 1`, bound PR contract must be valid and require work (Draft, merge conflict, failing CI, or current `HEAD` `REQUEST_CHANGES` within rework limit). Scope conflict or Draft PR holds scheduler in `Waiting`.
  - **`stage:verify`**: requires `OpenPRCount == 1`, valid Issue/PR contracts, and non-Draft PR. CI `pending` (or `APPROVE` + green CI with auto-close disabled) holds scheduler in `Waiting`; CI failure, merge conflict, or current `HEAD` `REQUEST_CHANGES` routes stage label back to `stage:implement` (or `state:blocked` if at rework limit).
  - **`stage:done`**: requires `state:done` with `OpenPRCount == 0` and closed Issue; any open Issue/PR carrying `state:done` or `stage:done` is flagged as inconsistent (`state:blocked`).

## Pipeline Engine & Live Observers (`andon auto` / `andon status`)

```text
andon auto [--agent "<cmd>"] [--parallel 2] [--interval 60s] [--max-rounds 3] [--stage-timeout <dur>] [--idle-timeout 5m] [--close] [--menubar] [--dry-run] [--demo] [--compact]
andon status [--max-rounds 3] [--json]
```

- **Controller & observation contract (`source/pipeline`)**: Single-goroutine `Controller` owns `PipelineState` (`Off` / `Pause` / `On`, starting safely in `Off` and requiring `branches.dev` checkout on `On`) and a private per-issue runtime map (active worker handles, transient retries, rework attempts + `lastAgentHeadOID`, and `doneScanSeq`). On `Pause`, no new workers start, while already-running workers finish naturally and persist their verified label transitions; on `Off`, running workers are terminated gracefully (`<= 3s`). `Controller` exposes idempotent commands (`SetPipelineState`, `SwitchToDevAndStart`, `Refresh`, `PlanClear`, `ExecuteClear`, `Close`), immutable `Snapshot()` / `Subscribe() (<-chan Snapshot, func())` with latest-frame coalescing, and per-issue thread-safe `TaskLogs(issueNum)`. `andon status [--json]` calls read-only `pipeline.Scan` directly, rendering `STATE` and `STAGE`.
- **3-stage execution (`Design` / `Implement` / `Verify`)**: Dispatch strictly follows pull-based priority (`Verify` closeout > `Verify` review > `Implement` rework > `Implement` initial > `Design`) without a Coordinator LLM wrapper. Before launching a worker on a `state:ready` task (including after human `state:blocked` -> `state:ready` recovery), `Controller` switches `state:ready` -> `state:in-progress`:
  - **`Design`** (`stage:design`): Runs in `RepoRoot` (`RoleDesign`, `# Task: Design Issue #<N>` packet inlining `andon-design`), inspecting repository code read-only and converging the YAML contract via `andon issue update <issue#>` (advancing `stage:design` -> `stage:implement` on verified contract, or switching to `state:blocked` on ambiguity/failure).
  - **`Implement`** (`stage:implement`): Unifies initial coding and rework inside `<tmp>/andon-worktrees/issue-<N>-impl` (`RoleImplement`, `# Task: Implement Issue #<N>` packet inlining `andon-implement`, syncing gitignored hook configs and running `worktree setup` when `cloneDirs` is set) — creating `feat/issue-<N>` and opening a non-Draft PR (`OpenPRCount == 0`), or attaching `PRHeadRef` to resolve merge conflicts, failing CI, or `REQUEST_CHANGES` blockers and pushing a new `HeadOID` (`OpenPRCount == 1`), then advancing `stage:implement` -> `stage:verify`.
  - **`Verify`** (`stage:verify`): Implemented as two lines of defense — **1st line: mechanical CI** (`skills/andon-ci`, holds in `Waiting` while `pending`, routes back to `stage:implement` on failure/conflict) and **2nd line: independent adversarial Review** (`skills/andon-review`, `task/review.go`, `RoleReviewReadonly`, `# Task: Review PR #<M>` in `RepoRoot`) once CI is green. On `REQUEST_CHANGES`, routes back to `stage:implement`; once current `HEAD` has `APPROVE` + green CI, executes deterministic closeout (`RemoveWorktreeForBranch` + `github.ClosePR` -> `state:done` + `stage:done`; or holds in `Waiting` when `--close=false` / `auto.close: false`).
- **Watchdogs & runtime guardrails**:
  - **Timeouts & retries**: Guarded by an activity/idle-stall watchdog (`--idle-timeout`, default `5m`, min `30s`) and per-stage wall-clock ceilings (`design: 10m`, `implement: 25m` initial / `15m` rework, `verify: 10m` review / `5m` closeout; `15s` `SIGTERM` -> `SIGKILL` grace on timeout vs `<= 3s` on manual `Off`). Transient startup/transport failures within `45s` (or sub-`15s` zero-tool exits) auto-retry twice (`5s`, `15s`); `Implement` failures surface preserved worktree WIP (`InspectIssueWorktreeWIP`).
  - **Deliverable verification**: Exit code `0` alone never advances a stage; post-exit scan must confirm stage-specific progress (`Design`: valid Issue contract or `state:blocked`; `Implement`: new non-Draft bound PR or new `HeadOID`; `Verify`: review bound to `StartHeadOID` or merged PR + closed Issue, letting concurrent external pushes naturally flow on the new `HeadOID`) before mutating labels, else switch to `state:blocked`.
  - **3-tier scope locks**: (1) **Open-PR strong lock** (`OpenPRCount > 0`, including `state:blocked`) locks `Scope` until merged/closed; (2) **Concurrent write lock** prevents overlapping `Scope` among running `stage:implement` tasks; (3) **Pending order lock** orders non-blocked `stage:implement (OpenPRCount == 0)` candidates by ascending `IssueNumber` (released immediately if an earlier candidate enters `state:blocked` before creating a PR).
  - **Dual rework limit**: Enforces both cumulative GitHub `REQUEST_CHANGES` rounds and in-memory `Implement` rework pushes (exceeding either switches to `state:blocked`); in-memory counter resets on closeout, human `state:blocked` -> `state:ready` recovery, manual external push to a new `HeadOID`, clear, or `Off -> On` (`Off -> On` never unblocks persisted `state:blocked` labels).
  - **Session `Done` archival**: Tasks transitioning to `state:done` + `stage:done` remain in the `Done` column until manually cleared, ignoring stale pre-closeout scans and post-merge list lag; non-`Done`, non-running tasks disappear once absent from the open list.
- **Peer UI observers (`source/ui/{tui, menubar}`)**: `ui/tui` renders the 4-column monochrome Kanban board (**Design** | **Implement** | **Verify** | **Done**, strictly 1-to-1 with `Task.stage`, falling back malformed stage-less `state:blocked` tasks to the `Design` column, auto-switching to compact vertical layout below 76 cols) with 3-signal pills and inspection/branch/clear modals. On `darwin`, `ui/menubar` (enabled by default via `--menubar`; no-op on other OSes) runs AppKit `NSStatusBar` (`NSApplicationActivationPolicyAccessory`) on OS Thread 0 while `Controller` and `ui/tui` run on child goroutines; multiple `andon auto` processes coordinate over `os.TempDir()/andon-menubar-<uid>.sock` via atomic Host/Client election and automatic failover.
