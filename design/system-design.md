# Andon System Design

**Andon** (CLI command `andon`) is a pure-Go, completely stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines, depending only on `git` and `gh`.

Its name comes from the Andon cord mechanism in automotive assembly lines: whenever any engineering stage fails to meet quality standards, it stops the line immediately for on-the-spot correction so defects never flow downstream. Architecturally, Andon sits at the "engineering pipeline" layer above a single Agent Runtime / Harness (such as Antigravity, Claude Code, or Codex plus its execution environment). It codifies the 6-stage delivery loop between GitHub (digital foundation) and IDE/Agent hosts (operators) — Define Goal (Issue) -> Isolated Development (Source) -> Automated Quality Checks (CI) -> Independent Acceptance (Review) -> Merge, Close & Immutable Artifacts (Release) -> Feedback Loop (New Issue) — into deterministic guardrails: Issue contract and board management, PR gates and concurrent closeout, headless task context packaging, worktree CoW dependency acceleration, embedded project-level skill distribution, version reporting, and PreToolUse privilege-escalation guardrails. The sole source of truth is GitHub Issues/PRs and GitHub Projects boards; Andon writes no local state, cache, or version lock files into `.git/` or local directories, and never touches domain business logic or commercial pipelines.

## Directory Structure

```text
Andon/
├── .github/workflows/
│   ├── ci.yml              # PR / main branch checks and 6-platform cross-compilation verification
│   └── release.yml         # v*.*.* tag release pipeline (Linux/Windows tests, 6-platform static builds, SHA256SUMS, GitHub Release)
├── design/                 # System & business model design documentation
│   ├── system-design.md
│   └── business-model.md
├── source/                 # Pure-Go CLI implementation (thin CLI layer + cohesive domain packages)
│   ├── main.go             # Minimal entrypoint (signal cancellation -> cli.Execute)
│   ├── main_darwin.go      # macOS OS Thread 0 lock (runtime.LockOSThread) for AppKit menu bar host
│   ├── cli/                # Cobra command bindings only (root / init / doctor / update / auto / issue / pr / task / worktree / hook / skill)
│   ├── auto/               # Interactive Bubble Tea TUI live whiteboard, scope-disjoint scheduler, direct stage worker dispatcher & worktree manager, and merged macOS menu bar monitor
│   ├── github/             # GitHub platform domain: Issue CRUD, Project board sync, PR lifecycle, review/CI gates
│   ├── task/               # Headless task context packet assembly (implement / review)
│   ├── hook/               # PreToolUse bypass prevention and 4-role privilege-escalation gate (Fast Path, least-privilege default, fail-open)
│   ├── workspace/          # Target repository governance: onboarding (init), read-only diagnostics (doctor), self-update (update), project skills, worktree CoW setup
│   └── shared/             # Strict root andon.yaml config parsing, pure-Go SemVer comparison, YAML contract validation, gh/git wrappers, version info, 3-tier skill lookup
├── tests/                  # Unit and regression tests
├── skills/                 # Independent declarative assets: 5 standalone top-level stage skills (andon-manage / andon-design / andon-implement / andon-ci / andon-review)
├── examples/               # Target project onboarding templates (andon.yaml / hooks.json)
├── deploy/
│   ├── install.sh          # macOS / Linux POSIX sh installer (auto OS/Arch detection, mandatory SHA256 check, atomic single-binary replacement)
│   └── install.ps1         # Windows PowerShell 5.1/7+ installer (mandatory SHA256 check, safe andon.exe replacement, deduplicated user PATH update)
├── embed.go                # Zero-dependency root package (package andon) exporting SkillsFS (skills/andon-*/SKILL.md) and ExamplesFS (examples/*)
├── go.mod                  # Minimal dependencies (cobra, yaml.v3, bubbletea, lipgloss, purego)
├── Makefile                # install (CGO_ENABLED=0 + -ldflags version injection) / uninstall / build / dist / clean / test / tidy
└── README.md
```

## Key Constraints

- **Zero host coupling & orthogonal responsibilities**: `andon` depends only on `git` and `gh` to enforce deterministic engineering-pipeline guardrails. Single-agent reasoning, multi-agent process spawning, model routing, and worktree creation/removal lifecycle belong to the underlying host Runtime / Harness (or raw `git worktree`).
- **Completely stateless**: The CLI maintains no local JSON registries, version locks, or cache files. `issue`/`pr`/`task` metadata is queried live from GitHub; `skill install` drift detection relies solely on CRLF-normalized byte comparison between target files and embedded assets; `worktree setup` discovers the main repository live via `git worktree list --porcelain` (normalized with `EvalSymlinks`) and performs atomic CoW clones (macOS `cp -Rc` / Linux `cp -a --reflink=always`), cleaning up `.andon-tmp.*` temporary directories on failure with no half-written directories and no symlinks.
- **Single-binary embedded assets & 3-tier skill lookup**: Root `embed.go` (`package andon`, zero internal dependencies) embeds `skills/andon-*/SKILL.md` and `examples/*` directly into the binary. `make install` injects `Version` / `Commit` / `Date` via `-ldflags`, exposed by `andon version [--json]` (defaulting to `dev` / `none` / `unknown` when unset). Skill distribution is strictly project-scoped via `andon skill install [--force] [--dry-run]` and `andon skill uninstall [--dry-run]`, operating only on the 5 allowlisted `andon-*` directories under `<repoRoot>/.agents/skills/` (full preflight scan preventing partial overwrites, CRLF normalization preventing Windows false positives, uninstall preserving unrelated sibling skills), never reading or writing global `~/.agents/skills/`. `shared.ReadRoleSkill` uses a 3-tier lookup: `ANDON_SKILL_DIR` (`<ANDON_SKILL_DIR>/andon-<role>/SKILL.md`, strict with no fallback when set) -> project `<repoRoot>/.agents/skills/andon-<role>/SKILL.md` (falls back only on `os.ErrNotExist`) -> binary-embedded `SkillsFS` fallback. Outside a Git repository, `andon guide` automatically falls back to embedded skills.
- **Single unified project configuration (`andon.yaml`)**: All pipeline preferences live in one minimal project-local `andon.yaml` at the repository root (generated by `andon init`, without modifying `.gitignore`; child git worktrees automatically fall back to reading the main repository's `andon.yaml` via `git rev-parse --git-common-dir` and zero-subprocess `.git` file resolution in `hook`). Core fields are `branches.{dev, prod}` (protecting both development and production branches), `auto.{parallel, interval, maxRounds, stageTimeout, idleTimeout, close, default, stages.{implement, review}}` using a uniform `{agent, model, effort, timeout}` schema, plus optional `minVersion`, `board`, and `worktree.cloneDirs`. Issue/PR YAML contract keys and exempt labels use built-in defaults (still overridable via legacy `issue`/`pr` blocks for full backwards compatibility), with strict `KnownFields(true)` validation and zero project-specific hardcoding. Read-only `gh` queries automatically retry up to 2 times on transient network/TLS errors.
- **Unidirectional dependencies**: Root package `embed.go` (`package andon`) has zero internal dependencies; `shared` is the base layer (reads root `SkillsFS`); `hook` and `github` depend only on `shared`; `task` depends on `shared` and `github`; `workspace` depends on root `ExamplesFS`, `shared`, and `github`; `auto` depends only on `shared`, `github`, and `task`; `cli` binds Cobra commands to `shared`, `github`, `task`, `hook`, `workspace`, and `auto`; `main.go` depends only on `cli`.
- **One-command onboarding, cleanup & read-only diagnostics**: `andon init [--target-branch <branch>] [--ignore gitignore|exclude|none] [--with-board] [--no-skills] [--force] [--dry-run] [-y/--yes]` runs a full preflight check for `.agents/hooks.json` validity/conflicts and all 5 project skill conflicts before writing anything to disk (preventing partial writes). In interactive TTY sessions (unless `--dry-run`, `--json`, or `-y/--yes` is set, or `andon.yaml` already exists without `--force`), it runs a bilingual pure-selection Bubble Tea hub wizard detecting repository branches (`branches.prod` / `branches.dev`), `auto.parallel`, Git ignore mode (`.gitignore` default / `.git/info/exclude` / `none`), installed supported agents (`agy` / `codex`), and dynamic model/effort catalogs (`agy models` with built-in suffix effort inference skipping redundant effort prompts; `codex debug models` -> `$CODEX_HOME/models_cache.json` -> `codex debug models --bundled` with per-model `supported_reasoning_levels`), supporting Tab-switched per-stage overrides (`implement` / `review`). It writes only project-local configured assets inside the current repository — generating `andon.yaml`, upserting the managed `# >>> andon >>> ... # <<< andon <<<` ignore block (unless `--ignore=none`), merging an OS-native entry-level fail-open `.agents/hooks.json` (injecting `andon-workflow-gate` resolved to the current `andon` executable with PATH fallback while preserving unrelated hooks), and installing `.agents/skills/andon-*` (never touching global `~/.agents/skills/`). Its symmetric inverse `andon clear [--dry-run] [--json]` safely removes `andon.yaml`, deletes only the `andon-workflow-gate` key from `.agents/hooks.json` (removing the file if empty, preserving unrelated hooks otherwise), removes only the 5 allowlisted `.agents/skills/andon-*` directories (preserving sibling custom skills), strips the managed `# >>> andon >>>` block from `.gitignore` / `.git/info/exclude` (removing `.gitignore` only if emptied), and prunes `.agents/skills` / `.agents` only when empty. Every generated `andon.yaml` strictly passes `shared.LoadConfigFromFile`. `andon doctor [--json]` is strictly read-only and stateless, locating `git`/`gh` cross-platform via `exec.LookPath` (supporting `.exe`), recognizing direct and shell-wrapped cross-platform `hooks.json` commands, performing CRLF-normalized skill drift checks, and emitting read-only warnings for legacy global `~/.agents/skills/andon*` residue; blocking checks (`fail`) exit non-zero while warnings (`warn`) do not block.
- **Built-in PreToolUse Andon guardrail**: `.agents/hooks.json` (native Antigravity project-local hook config, generated per OS with entry-level fail-open so missing `andon` or minimal non-login `sh` `PATH` never blocks normal repo commands) matches `run_command|edit_file|write_file` and invokes `andon hook pre-tool-use`; the hook binary also natively handles Claude Code PreToolUse payloads (`tool_name: Bash|Edit|Write|MultiEdit`, `tool_input.command`, `transcript_path`) and emits Claude Code's `hookSpecificOutput` permission envelope (`deny` / `ask`, or `{}` passthrough on allow) when wired into `.claude/settings.json`. Ordinary commands without `gh`, `andon`, or `git` take the zero-I/O Fast Path and are allowed immediately. Exempt labels are lazily loaded by walking upward from `payload.cwd` (falling back to `os.Getwd()` when empty) to find `andon.yaml` without spawning `git rev-parse`. Role detection is completely stateless, inspecting only the first `USER_INPUT`/`user` entry in stdin JSON's `transcriptPath` (supporting `transcript_path` and read-only `transcript_full.jsonl` fallback for truncated transcripts) plus `cwd` path-segment fallback to classify `coordinator` / `implement` / `review-isolated` / `review-readonly` (review defaults to least privilege: only explicit `isolated` or legacy `new-child` yields `review-isolated`; `readonly`, legacy `reuse-impl` / `current`, or omitted mode all yield `review-readonly`). Command tokenization strips leading `KEY=VALUE`, `env`, `command`, and PowerShell `&` wrappers. Beyond the 4 `gh` anti-bypass `deny` rules and per-role privilege blocks (including blocking `RoleImplement` from `gh pr review` to close single-account self-approval bypass, blocking mutating git subcommands including `restore`/`apply`/`am`/`pull`/`rm`/`mv` for `RoleReviewReadonly`, and covering case-insensitive `.exe`/`.cmd`/`.bat` binaries), `andon pr close ... --force` (excluding `--dry-run`, `--help`, `-h`) by the coordinator returns `force_ask` requiring human confirmation. Compound commands merge with `deny > force_ask > allow`, and any input/config error fails open with exit code `0` and valid single-line JSON.
- **Cross-platform static releases & verified installation**: Pushing a `v*.*.*` tag triggers `.github/workflows/release.yml` (which also supports `workflow_dispatch` dry runs without publishing). It runs tests plus installer syntax/AST checks on `ubuntu-latest` and `windows-latest`, then cross-compiles 6 static targets with `CGO_ENABLED=0`, `-trimpath`, and `-ldflags` (`Version` / `Commit` / `Date`) into `darwin`/`linux` `.tar.gz` and `windows` `.zip` archives (each containing the binary, `README.md`, and `LICENSE` at top level), generates deterministic `SHA256SUMS` in `dist/`, and publishes a GitHub Release (`Andon ${VERSION}`) via `gh release create`. Both `deploy/install.sh` (POSIX sh) and `deploy/install.ps1` (pure ASCII, Windows PowerShell 5.1/7+) support auto OS/Arch detection, `ANDON_VERSION`, custom install directory (`ANDON_BINDIR` / `BINDIR`), and `ANDON_DOWNLOAD_BASE`, enforcing `SHA256SUMS` verification before installation (aborting on mismatch without harming any existing binary) and atomically replacing only the single `andon` / `andon.exe` binary without touching global `~/.agents/skills/`. After upgrading the binary, sync project skills inside target repositories with `andon skill install --force`, or run `andon update [--version vX.Y.Z] [--cli-only] [--skills-only] [--force] [--dry-run] [--json]` to atomically self-update the `andon` binary (pure-Go stdlib HTTP + mandatory `SHA256SUMS` verification, Unix `rename` / Windows `.exe.old` swap) and immediately delegate `.agents/skills/andon-*` synchronization to the newly installed binary in a single command.

## Live Board & Auto Dispatch (`andon auto`)

Running `andon auto` opens an interactive **terminal TUI live whiteboard** (single pure-Go binary, zero daemon, zero `andon.yaml` schema changes, zero local state) that continuously reflects live GitHub Issues, PRs, Reviews, and CI checks. **The board itself is not an Agent** — it performs deterministic pipeline preparation directly in Go (packet generation via `source/task`, external worktree creation/attachment under `<tmp>/andon-worktrees/issue-<N>-impl`, and optional `andon worktree setup` CoW dependency cloning) and spawns each stage-specific worker (`implement`, `fix`, or `review`) directly without an intermediate Coordinator LLM wrapper (while interactive manual sessions continue using the `andon-manage` Coordinator skill).

```text
andon auto [--agent "<cmd>"] [--parallel 2] [--interval 60s] [--max-rounds 3] [--stage-timeout <dur>] [--idle-timeout 5m] [--close] [--menubar] [--dry-run] [--demo] [--compact]
```

- **4-column live Kanban observation board**: Polls GitHub in the background (ignoring exempt Issues and Draft PRs) and renders a minimal horizontal 4-column Kanban board (**Todo** | **In progress** | **In review** | **Done**) with zero selection chrome, multi-line word-wrapped monochrome cards (`#N` + optional PR/timer + wrapped title), and card-border-only semantic status colors (gray = idle, amber = running/rework/conflict, green = approved/done, red = blocked/failed).
- **3-state switch + `CLEAR` action & dev-branch gate**: Starts safely in `OFF`; toggle the pipeline via top-bar clicks or keys (`ON` [1]: continuous dispatch; `PAUSE` [2]: graceful drain with no new dispatches; `OFF` [3]: immediate graceful stop; `CLEAR` [4/c]: preview & confirm stopping active tasks, removing isolated Andon/agent worktrees and unused local task branches, and resetting board memory state while keeping remote GitHub Issues/PRs and main repo edits untouched). Activating `ON` requires the repository to be checked out on `branches.dev` (if not, a centered modal prompts to switch cleanly—blocking if uncommitted changes exist—and refuses to start until on `branches.dev`).
- **Per-stage semantic routing, direct role isolation, dual watchdogs, graceful shutdown, WIP telemetry, transient retry & default auto-close**: Each `andon auto` turn executes strictly its current stage directly: `implement` prepares `<tmp>/andon-worktrees/issue-<N>-impl` on `feat/issue-<N>` (propagating gitignored project hook configs and running `andon worktree setup` when `worktree.cloneDirs` is configured) and spawns the implement worker with the `# Task: Implement Issue #<N>` packet (`RoleImplement`); `fix` attaches/fast-forwards `PRHeadRef` in `<tmp>/andon-worktrees/issue-<N>-impl` (propagating gitignored hook configs) and spawns the implement worker with a `# Task: Implement Issue #<N>` fix packet containing the latest `REQUEST_CHANGES` review, failing CI checks, or `CONFLICTING`/`DIRTY` merge-conflict resolution instructions against `branches.dev` (`RoleImplement`); `review` runs directly in `RepoRoot` with the `readonly` `# Task: Review PR #<M>` packet (`RoleReviewReadonly`). Open non-draft PR scopes remain locked against conflicting downstream `implement` dispatches even when a PR's stage is circuit-broken or backing off locally, while transient startup/transport failures (`EOF`, connection reset, TLS handshake, `502`/`503`/`504`, `eligibility check failed`, or sub-15s no-progress startup exits) auto-retry in memory up to 2 times with exponential backoff (`5s`, `15s`) before tripping `blocked` (never retrying watchdog timeouts, circuit-breaker zero-progress exits, or manual `OFF`). Each stage uses its configured `{agent, model, effort}` from `andon.yaml` (`auto.stages.<stage>` inheriting `auto.default`, auto-detecting `agy` -> `claude` -> `codex`, overridden by `--agent` / `ANDON_AGENT`), assembling verified headless + JSONL stream flags automatically and rendering first-hand worker logs in the TUI modal. Worker execution is guarded by two orthogonal watchdogs: (1) an **activity / idle-stall watchdog** (`--idle-timeout` / `auto.idleTimeout`, default `5m`, minimum `30s`) that resets its liveness timer whenever stdout/stderr/stream-json bytes arrive or a tracked sub-agent's transcript grows, terminating genuinely hung workers promptly with a distinct `stalled` error; and (2) **per-stage wall-clock ceilings** defaulting to `implement: 25m`, `fix: 15m`, `review: 10m`, and `close: 5m`, overridable via `auto.stages.<implement|review>.timeout`, `auto.stageTimeout`, and explicit `--stage-timeout` (`close` always capped at `5m`). On watchdog timeout or idle stall, Unix worker process groups (`Setpgid: true`) receive `SIGTERM` with a `15s` graceful shutdown window before Go's `WaitDelay` escalates to `SIGKILL`, while manual `OFF` / TUI exit cancellations enforce a bounded `<= 3s` shutdown (`taskkill /T /F` on Windows). Whenever a write stage (`implement` or `fix`) exits with a timeout or error, a non-blocking worker-goroutine check (`InspectIssueWorktreeWIP`) inspects any matching isolated worktree (`issue-<N>-impl`) live via `git worktree list` / `git status` / `git rev-list` without modifying disk state and surfaces preserved uncommitted file counts, unpushed commit counts, and the worktree path in the log buffer, status footer, and inspection modal so operators can inspect, resume, or intentionally `CLEAR`. Once a PR has a HEAD-bound `APPROVE` and green CI on `branches.dev`, `StageClose` automatically removes any attached isolated worktree and runs `andon pr close` (zero LLM cost, enabled by default; pass `--close=false` or `auto.close: false` to disable). PreToolUse guardrails apply automatically on Antigravity (`.agents/hooks.json`) and on Claude Code when wired in `.claude/settings.json`; hosts without PreToolUse hooks still enforce all hard gates at `andon` CLI entry points.
- **Merged macOS menu bar companion (`--menubar`)**: Enabled by default on `darwin` (opt-out via `--menubar=false`; no-op on Linux/Windows) and implemented in pure Go (`CGO_ENABLED=0`) via `purego` + AppKit `NSStatusBar` (`NSApplicationActivationPolicyAccessory`, no Dock icon, OS Thread 0 locked in `source/main_darwin.go`). Multiple simultaneous `andon auto` terminals on the same machine coordinate over an ephemeral per-user Unix domain socket in `os.TempDir()` (`andon-menubar-<uid>.sock`, unlinked on exit with zero local state/daemon): one process elects itself Host to render a single notch-safe compact icon (`◎`, `● 2▶`, `● 2▶ 1◎`, `● 1! 2▶`) and dropdown menu with per-project & global `ON`/`PAUSE`/`OFF`/`Refresh` controls (status monitoring & line controls only, no browser URL opening), while peer Clients stream snapshots and receive commands; if the Host exits, a surviving Client automatically promotes to Host.
- **Minimal footprint**: Thin `source/cli/auto.go` + compact `source/auto/` (`scope.go`, `worktree.go`, `cleanup.go`, `engine.go`, `stream.go`, `proc_unix.go`, `proc_windows.go`, `board.go`, `board_input.go`, `board_view.go`, `board_compact.go`, `demo.go`, `menubar_state.go`, `menubar_ipc.go`, `menubar_darwin.go`, `menubar_other.go` using `bubbletea`, `lipgloss`, and `purego`), depending only on `shared`, `github`, and `task`.

## Target 4-Layer Architecture & Domain-Driven Evolution

> **Status**: Target architecture specification (detailed domain semantics and state machines live in [business-model.md](business-model.md)). The sections above document the current `source/auto/` baseline; the architecture below governs the upcoming migration to `source/pipeline/` + `source/ui/*`.

### Design Principles & Anti-Overengineering Guardrails

1. **Stateless CLI & standalone commands**: Never persist state, cache, or lock files under `.git/` or local directories; any process can be terminated and restarted at any time and reconstruct 100% of external state from GitHub + local Git. Every atomic command and single-stage run executes independently without the auto scheduler.
2. **Hard separation between pipeline engine and UI observers**: The core orchestration engine has zero UI dependencies (`bubbletea` / `lipgloss` / `purego`) and can attach multiple peer observers/controllers simultaneously (TUI, macOS menu bar, Headless logs/JSONL, or future IDE/Web clients).
3. **Composable stages without breaking statelessness or safety gates**: Stages implement a uniform runner interface and can be enabled/trimmed via `andon.yaml`, while strictly prohibiting arbitrary local-DB DAG engines or bypassing `APPROVE` + green CI + YAML contract gates.
4. **Simplicity restraint (borrow clear boundaries, not distributed complexity)**:
   - Draw clean boundaries from control theory (control plane isolated from HMI observers, fail-safe `Off` default) and distributed control loops (external source of truth, level-triggered sync, idempotent commands), while keeping a minimal single-binary pure-Go implementation.
   - **Explicit non-goals**: no local state DB, lock files, or background daemon; no heavy simulation/event-sourcing abstraction around the controller loop; no distributed multi-process lock protocol (rely on Git branch/push protection and pre-run live `Scan`); keep `auto.verifyCmd` simple (single deterministic local command, fail fast without multi-turn inner-loop chat).

### Core Business Model (`Pipeline` / `Task` / `Stage`)

Instead of overloading a single `Stage` enum with wait/error states or scattering per-issue runtime state across parallel maps, all orchestration and UI views converge on three orthogonal first-class concepts (full transitions and examples in [business-model.md](business-model.md)):

| Concept | Responsibility | State Machine | Notes |
| :--- | :--- | :--- | :--- |
| **`Pipeline`** | Ordered configurable `Stage` sequence + line switch | `Off` / `Pause` / `On` | `Off` stops line & cancels running stages; `Pause` drains running stages without new dispatches; `On` continuously polls & dispatches |
| **`Task`** | Aggregate root per GitHub Issue (+ optional linked PR) | `New` / `Ready` / `InProgress` / `Blocked` / `Done` | Macro delivery progress uniquely derived from GitHub facts + current `Stage` status |
| **`Stage`** | Independent pipeline station (`implement` / `review` / `fix` / `close`) | `Pending` / `Ready` / `Waiting` / `Running` / `Passed` / `Failed` | Each station owns its entry rules, `Waiting` reasons (e.g., scope conflict, Draft PR, CI pending), `Signature` progress check, and execution |

> **One-sentence rule**: A `Task` advances step-by-step across the `Stage` sequence defined by `Pipeline`; `Stage` owns micro execution and status, `Task` projects macro progress, and `Pipeline` governs line power and stage composition.

### 4-Layer Architecture

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 4 · UI Observers / HMI (source/ui/{tui, menubar, headless})           │
│   Consumes read-only Snapshot { PipelineState, Tasks []Task }               │
│   Sends idempotent Pipeline commands (SetState / Refresh / Clear)           │
│   Zero business-state derivation; slow UIs drop stale frames without back-  │
│   pressuring the engine                                                     │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Command API + Subscribe(Snapshot)
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 3 · Pipeline Engine (source/pipeline — zero UI dependencies)          │
│   1) Business model (Pipeline / Task / Stage) & GitHub Scan derivation      │
│   2) StageRunner registry (implement / review / fix / close)                │
│   3) Pure-Go Controller (single-goroutine event loop holding PipelineState  │
│      and tasks map[int]*Task: sync, scope mutex, watchdogs, retry, circuit  │
│      breaker via Signature verification)                                    │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Calls stateless atomic capabilities
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 2 · Stateless Atomic CLI (source/{github, task, hook, workspace})     │
│   issue / pr / task / worktree / hook / init / doctor / update / run        │
│   Deterministic guardrails, contract validation, task packets, CoW setup,   │
│   PreToolUse isolation, and standalone single-stage execution               │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Live Query / Mutation
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 1 · Single Source of Truth (GitHub + Local Git)                       │
│   GitHub Issues / PRs / Reviews / CI Checks / Projects + Local Git          │
└─────────────────────────────────────────────────────────────────────────────┘
```

### Target Package Layout & Unidirectional Dependencies

Splitting `source/auto/` into `source/pipeline/` and `source/ui/*` enforces the zero-UI-dependency boundary at compile time via Go's package graph while preserving `CGO_ENABLED=0` 6-platform static builds:

```text
shared -> github -> task -> pipeline -> ui/{tui, menubar, headless} -> cli -> main
```

```text
source/
├── pipeline/          # Layer 3 core (zero bubbletea / lipgloss / purego imports)
│   ├── model.go       #   Pipeline / Task / Stage structs & state machines
│   ├── scan.go        #   Live GitHub scan -> Task.State & StageStatus derivation
│   ├── stage.go       #   StageRunner interface + implement / review / fix / close runners
│   ├── controller.go  #   Single-goroutine Controller loop, watchdogs, retries, Subscribe
│   ├── scope.go       #   Scope path normalization & prefix conflict detection
│   ├── worktree.go    #   Isolated worktree lifecycle & WIP telemetry
│   ├── cleanup.go     #   PlanClear / ExecuteClear
│   └── stream.go      #   Headless agent JSONL streaming & process-group shutdown
├── ui/                # Layer 4 peer observers (depend only on source/pipeline)
│   ├── tui/           #   Bubble Tea 4-column Kanban view & keyboard/mouse bindings
│   ├── menubar/       #   macOS purego NSStatusBar + multi-project Unix socket IPC
│   └── headless/      #   Non-TTY structured log / JSONL observer
└── cli/               # Cobra bindings (`andon auto --ui=...`, `andon run <stage> ...`)
```

### Key Contracts

- **Engine-to-UI Contract (`pipeline.Controller`)**:
  - **Concurrency**: Single-goroutine actor loop owns all mutable in-memory state (`PipelineState` + `tasks map[int]*Task`), eliminating scattered mutexes; workers run asynchronously and post results back to the loop.
  - **Commands (idempotent)**: `SetPipelineState(Off|Pause|On)`, `SwitchToDevAndStart()`, `Refresh()`, `PlanClear()`, `ExecuteClear(plan)`, `Close()`.
  - **Observation**: `Snapshot() Snapshot` and `Subscribe() (<-chan Snapshot, unsubscribe func())` delivering immutable snapshots with non-blocking latest-frame coalescing.
  - **Multi-UI CLI**: `andon auto --ui <tui|menubar|headless>` (comma-combinable; `--menubar=false` kept for backwards compatibility): `tui,menubar` (macOS default, peer observers subscribed to the same `Controller` with no `tea.Program.Send` coupling), `menubar` (menu-bar-only mode without occupying a terminal window), and `headless` (non-TTY structured log / JSONL mode for background or external IDE/Web consumers). Defaults to fail-safe `Off` unless `--start` is passed explicitly.
- **Composable Stages & Standalone Execution**:
  - **Uniform `StageRunner` interface** (`Name()`, `IsWriteStage()`, `DefaultTimeout()`, `Priority()`, `Run(ctx, req)`) backed by a built-in `StageRegistry` (`implement`, `review`, `fix`, `close`).
  - **Pipeline customization**: `andon.yaml` `auto.pipeline` trims enabled stages (e.g., `[implement, fix, review, close]`, `[implement, fix, review]`, or `[review]`); optional `auto.verifyCmd` executes a deterministic zero-LLM local command after write stages before push/merge.
  - **Standalone stage CLI**: `andon run <implement|fix|review|close> <issue#> [--pr <pr#>] [--dry-run] [--json]` reuses `source/pipeline` directly without starting a TUI or polling loop.

### Phased Migration Roadmap (Zero-Rework Sequence)

| Phase | Scope | Rationale |
| :--- | :--- | :--- |
| **Phase 1: Domain Model + Engine/UI Decoupling** | Introduce `source/pipeline` (`Pipeline` / `Task` / `Stage` model, internal `StageRunner`, pure-Go `Controller`) and `source/ui/{tui,menubar,headless}` with `andon auto --ui=...`, retiring `source/auto`. | Lands the clean `Snapshot { PipelineState, Tasks []Task }` contract upfront so all UI observers align once with zero Phase 2 rework. Prerequisites `#52`/`#53`/`#54`/`#56` are already merged. |
| **Phase 2: Composable Pipeline Config + Standalone `andon run`** | Expose `andon.yaml` `auto.pipeline` & optional `auto.verifyCmd`, and add `andon run <stage> <issue#> [--pr <pr#>] [--dry-run] [--json]`. | Purely additive on top of Phase 1's `source/pipeline`. |
