# Andon System Design

**Andon** (CLI command `andon`) is a pure-Go, completely stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines, depending only on `git` and `gh`. Domain entities and state machines (`Pipeline`, `Task`, `Stage`: `Design -> Implement ⇄ Verify -> Done`) are specified in [business-model.md](business-model.md).

Its name comes from the Andon cord mechanism in automotive assembly lines: whenever any engineering stage fails to meet quality standards, it stops the line immediately so defects never flow downstream. Andon sits at the engineering-pipeline layer above Agent Runtimes / Harnesses (such as Antigravity, Claude Code, or Codex), supporting seamless **semi-automatic** (human/IDE host sessions) and **fully-automatic** (`andon auto`) execution across **Design -> Implement ⇄ Verify -> Done**. GitHub Issues/PRs and GitHub Projects boards are the sole persistent source of truth; Andon writes no local state, cache, or lock files into `.git/` or local directories, and never touches domain business logic.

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
│   Domain model (Pipeline / Task / Stage), live GitHub Scan & 3-tier scope   │
│   locks, stage execution (Design / Implement / Verify), watchdogs, retries, │
│   and single-goroutine Controller loop                                      │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Stateless atomic capabilities
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 2 · Stateless Atomic Capabilities (source/{shared,github,task,hook,   │
│   workspace}) — contract validation, Issue/PR/Board gates, task packets     │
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
├── design/                 # Core design specifications (system-design.md / business-model.md)
├── source/                 # Pure-Go implementation (thin CLI + unidirectional domain packages)
│   ├── main.go             # Minimal entrypoint (signal cancellation -> cli.Execute)
│   ├── main_darwin.go      # macOS OS Thread 0 lock (runtime.LockOSThread) for AppKit menu bar host
│   ├── cli/                # Cobra bindings (root / init / clear / doctor / update / auto / status / issue / pr / task / worktree / hook / skill)
│   ├── ui/
│   │   ├── tui/            # Interactive Bubble Tea 4-column Kanban view (Design | Implement | Verify | Done)
│   │   └── menubar/        # macOS purego NSStatusBar monitor & multi-project Unix socket IPC
│   ├── pipeline/           # Core orchestration engine (zero bubbletea / lipgloss / purego imports)
│   │   ├── model.go        #   Pipeline / Task / Stage types, pure State() & 1-to-1 BoardColumn()
│   │   ├── scan.go         #   Live GitHub scan -> Design / Implement / Verify derivation & 3-tier scope locks
│   │   ├── stage.go        #   Stage specs & direct execution (Design / Implement / Verify; injectable ExecFunc)
│   │   ├── controller.go   #   Single-goroutine Controller loop, private runtime map, Subscribe & TaskLogs
│   │   ├── scope.go        #   Scope path normalization & prefix conflict detection
│   │   ├── worktree.go     #   Isolated external worktree lifecycle & WIP telemetry
│   │   ├── cleanup.go      #   PlanClear / ExecuteClear & branch inspection
│   │   ├── stream.go       #   Headless agent JSONL streaming & process-group shutdown (proc_unix / proc_windows)
│   │   └── demo.go         #   Offline simulated Scan & ExecFunc fixtures
│   ├── github/             # GitHub platform domain: Issue CRUD, Project board sync, PR lifecycle, review/CI gates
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
- **Unified project configuration (`andon.yaml`)**: Project-local root config (child worktrees fall back to `<mainRepoRoot>/andon.yaml` via `git rev-parse --git-common-dir`, or zero-subprocess `.git` file parsing in `hook`), validated with `KnownFields(true)`. Core fields: `branches.{dev, prod}`, `auto.{parallel, interval, maxRounds, stageTimeout, idleTimeout, close, default, stages.{design, implement, verify}}` (`{agent, model, effort, timeout}`, retaining `stages.review` as a backwards-compatible alias for `stages.verify`), plus optional `minVersion`, `board`, and `worktree.cloneDirs`.
- **Unidirectional package DAG**: `embed.go` -> `shared` -> `{github, hook, workspace}`; `{shared, github}` -> `task`; `{shared, github, task}` -> `pipeline` -> `ui/{tui, menubar}` -> `cli` -> `main`. `pipeline` is enforced UI-free at compile time.
- **Onboarding, cleanup & diagnostics**: `andon init` runs full preflight conflict checks before writing `andon.yaml`, managed `# >>> andon >>>` ignore rules, OS-native fail-open `.agents/hooks.json` (`andon-workflow-gate`), and `.agents/skills/andon-*` (offering an interactive Bubble Tea branch/agent/model wizard on TTY). `andon clear` symmetrically removes only Andon-managed entries/files. `andon doctor [--json]` is strictly read-only (`fail` exits non-zero; `warn` does not block).
- **PreToolUse role & anti-bypass guardrail**: `andon hook pre-tool-use` supports both Antigravity (`toolCall` + `transcriptPath`) and Claude Code (`tool_name` + `tool_input` + `transcript_path`) wire formats, taking a zero-I/O Fast Path when commands lack `gh`, `andon`, or `git`, and failing open (`exit 0`) on malformed input. Stateless role detection (`coordinator` / `design` / `implement` / `review-isolated` / `review-readonly`, defaulting review to least-privilege `readonly`) enforces: (1) blocking raw `gh issue create`, body-mutating `gh issue edit`, `gh pr create` (unless exempt), and `gh pr merge`; (2) keeping `RoleDesign` and `RoleReviewReadonly` strictly read-only against repository files and branches (blocking workspace write tools inside `RepoRoot`, `gh pr checkout`, `andon worktree setup`, and mutating `git` subcommands, while allowing `RoleDesign` to converge Issue contracts via `andon issue update` or label `andon:blocked`); (3) blocking `gh pr review` for `RoleDesign`/`RoleImplement` and `andon pr create` for `RoleDesign`/review roles; (4) blocking non-`RoleCoordinator` sessions from `andon pr close/merge`, `andon task *`, `andon auto` (except `--help`/`--dry-run`), and workspace-mutating admin commands (`andon clear`, `andon init`, `andon update`, `andon skill install|uninstall`); and (5) returning `force_ask` when `RoleCoordinator` invokes `andon pr close --force`.
- **Verified static releases & self-update**: `release.yml` cross-compiles 6 `CGO_ENABLED=0` targets with `SHA256SUMS`. `deploy/install.sh`, `deploy/install.ps1`, and `andon update` verify `SHA256SUMS` before atomic single-binary replacement (`andon update` also delegates project skill sync to the new binary).

## Pipeline Engine & Live Observers (`andon auto` / `andon status`)

```text
andon auto [--agent "<cmd>"] [--parallel 2] [--interval 60s] [--max-rounds 3] [--stage-timeout <dur>] [--idle-timeout 5m] [--close] [--menubar] [--dry-run] [--demo] [--compact]
andon status [--max-rounds 3] [--json]
```

- **Controller & observation contract (`source/pipeline`)**: Single-goroutine `Controller` owns `PipelineState` (`Off` / `Pause` / `On`, starting safely in `Off` for manual/semi-auto observation and requiring `branches.dev` checkout on `On`) and a private per-issue runtime map (active worker handles, transient retries, rework attempts + `lastAgentHeadOID`, post-failure `blockedSig`, and `doneScanSeq`). It exposes idempotent commands (`SetPipelineState`, `SwitchToDevAndStart`, `Refresh`, `PlanClear`, `ExecuteClear`, `Close`), immutable `Snapshot()` / `Subscribe() (<-chan Snapshot, func())` with latest-frame coalescing, and per-issue thread-safe `TaskLogs(issueNum)` so high-frequency worker output never bloats snapshots or IPC. `ExecuteClear` and `Close` await bounded worker process-group exit (`<= 3s`) before `git worktree remove`. `andon status [--json]` reuses `pipeline.Scan` directly, rendering `STATE` and `STAGE` (`design` / `implement` / `verify`).
- **3-stage execution (`Design` / `Implement` / `Verify`), watchdogs & recovery**: Stages dispatch directly without a Coordinator LLM wrapper, and seamlessly pick up external progress made manually between scans:
  - **`Design`**: Runs in `RepoRoot` (`RoleDesign`, `# Task: Design Issue #<N>` packet inlining `andon-design`), inspecting repository code read-only and writing a validated YAML contract via `andon issue update <issue#>` (or adding `andon:blocked` on unresolvable ambiguity).
  - **`Implement`**: Unifies initial coding and rework inside `<tmp>/andon-worktrees/issue-<N>-impl` (`RoleImplement`, `# Task: Implement Issue #<N>` packet inlining `andon-implement`, syncing gitignored hook configs and running `worktree setup` when `cloneDirs` is set) — creating `feat/issue-<N>` and opening a PR when `OpenPRCount == 0`, or attaching `PRHeadRef` to resolve merge conflicts, failing CI checks, or `REQUEST_CHANGES` blockers and pushing a new `HeadOID` when `OpenPRCount == 1`.
  - **`Verify`**: Holds in `Waiting` while cloud CI checks are pending (routing back to `Implement` on CI failure or conflict), dispatches independent review in `RepoRoot` (`RoleReviewReadonly`, `# Task: Review PR #<M>` packet inlining `andon-review`) once CI is green, and once current `HEAD` has `APPROVE` + green CI executes deterministic closeout (`RemoveWorktreeForBranch` + `github.ClosePR`; or holds in `Waiting` when `--close=false` / `auto.close: false`).
  - **Watchdogs & resilience**: Guarded by an activity/idle-stall watchdog (`--idle-timeout`, default `5m`, min `30s`) and per-stage wall-clock ceilings (`design: 10m`, `implement: 25m` initial / `15m` rework, `verify: 10m` review / `5m` closeout; `15s` `SIGTERM` -> `SIGKILL` grace on timeout vs `<= 3s` on manual `Off`). Transient startup/transport failures within `45s` (or sub-`15s` zero-tool exits) auto-retry twice (`5s`, `15s`); `Implement` failures surface preserved worktree WIP (`InspectIssueWorktreeWIP`). Deliverable verification, 3-tier scope locks, and post-failure `blockedSig` auto-unlock follow [business-model.md](business-model.md).
- **Peer UI observers (`source/ui/{tui, menubar}`)**: `ui/tui` renders the 4-column monochrome Kanban board (**Design** | **Implement** | **Verify** | **Done**, 1-to-1 with `CurrentStage` / `Done`, auto-switching to compact vertical layout below 76 cols) with 3-signal pills and inspection/branch/clear modals. On `darwin`, `ui/menubar` (enabled by default via `--menubar`; no-op on other OSes) runs AppKit `NSStatusBar` (`NSApplicationActivationPolicyAccessory`) on OS Thread 0 while `Controller` and `ui/tui` run on child goroutines; multiple `andon auto` processes coordinate over `os.TempDir()/andon-menubar-<uid>.sock` via atomic Host/Client election and automatic failover.
