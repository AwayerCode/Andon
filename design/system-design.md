# Andon 系统设计（System Design）

**Andon**（CLI 命令 `andon`）是一个纯 Go 实现、完全无状态的 GitHub 工程底座 CLI 与自动化验证门禁，仅依赖 `git` 与 `gh`。纯领域业务模型（`Pipeline`、`Task`、`Stage`：`Design -> Implement ⇄ Verify -> Done`）见 [business-model.md](business-model.md)。

Andon 位于单个 Agent Runtime / Harness（如 Antigravity、Claude Code、Codex）之上的工程流水线层，无缝支持**半自动**（人工 / IDE 宿主会话）与**全自动**（`andon auto`）两种执行模式。GitHub Issues（唯一权威规格 + `state:*` / `stage:*` 标签）、Pull Requests、Reviews、CI Checks 与 Git 分支是唯一的持久化真源；Andon 本地不写入任何状态、缓存或锁文件，不维护独立的 GitHub Projects 看板状态，也不介入具体业务域逻辑。

## 四层架构与目录结构

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 4 · UI 观察层 (source/ui/{tui, menubar})                              │
│   渲染四列看板 (Design | Implement | Verify | Done) 与状态栏                │
│   消费不可变 Snapshot 与 TaskLogs；发送幂等 Pipeline 控制指令               │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Subscribe(Snapshot) + Command API
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 3 · 流水线引擎层 (source/pipeline — 零 UI 依赖)                       │
│   领域类型 (Pipeline / Task / Stage)、只读 GitHub 扫描与三层 Scope 锁、     │
│   三阶段执行 (Design / Implement / Verify)、看门狗、重试、标签写入与        │
│   单协程 Controller 主循环                                                  │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 无状态原子能力
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 2 · 无状态原子能力层 (source/{shared,github,task,hook,workspace})     │
│   契约校验、Issue/PR/标签门禁、任务上下文包 (design / implement / verify)、 │
│   CoW Worktree 初始化、PreToolUse 权限门禁                                  │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 实时查询 / 变更
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 1 · 唯一持久化真源 (GitHub Issues/PRs/Reviews/CI + 本地 Git)          │
└─────────────────────────────────────────────────────────────────────────────┘
```

```text
Andon/
├── .github/workflows/      # ci.yml（PR 检查与 6 平台构建校验）/ release.yml（v*.*.* 静态发布）
├── design/                 # 核心设计文档（business-model.md / system-design.md）
├── source/                 # 纯 Go 实现（薄 CLI 入口 + 单向依赖领域包）
│   ├── main.go             # 最小入口（信号取消 -> cli.Execute）
│   ├── main_darwin.go      # macOS 锁定 OS 线程 0（runtime.LockOSThread）以承载 AppKit 菜单栏
│   ├── cli/                # Cobra 命令绑定（root / init / clear / doctor / update / auto / status / issue / pr / task / worktree / hook / skill）
│   ├── ui/
│   │   ├── tui/            # Bubble Tea 交互式四列看板（Design | Implement | Verify | Done）
│   │   └── menubar/        # macOS purego NSStatusBar 状态栏监控与多项目 Unix Socket IPC
│   ├── pipeline/           # 核心编排引擎（编译期禁止引入 bubbletea / lipgloss / purego）
│   │   ├── model.go        #   PipelineState / Task / StageID / ColumnSpec / Snapshot 类型与双标签解析
│   │   ├── pipeline.go     #   可插拔 Stage 接口与 Pipeline 有序阶段管理（Add/InsertBefore/Replace/Remove/NextStage/Columns/Priority）
│   │   ├── stage_design.go #   内置 DesignStage 实现（WritesCode == false）
│   │   ├── stage_implement.go # 内置 ImplementStage 实现（WritesCode == true，首次实现 + 返工）
│   │   ├── stage_verify.go #   内置 VerifyStage 实现（WritesCode == false，CI 门禁 + 独立 Review + 确定性收口）
│   │   ├── scan.go         #   纯只读 GitHub 扫描 -> 委托 Pipeline Stage 评估与三层 Scope 锁
│   │   ├── stage.go        #   通用阶段派发、超时/重试、Agent 解析、产出核验与标签流转封装
│   │   ├── controller.go   #   单协程 Controller 循环、私有运行态表、Subscribe 与 TaskLogs
│   │   ├── scope.go        #   Scope 路径归一化、前缀冲突检测与基于 WritesCode() 的三层互斥锁
│   │   ├── worktree.go     #   隔离外部 Worktree 生命周期与 WIP 状态检测
│   │   ├── cleanup.go      #   PlanClear / ExecuteClear 与分支检查
│   │   ├── stream.go       #   无头 Agent JSONL 流解析与进程组关闭（proc_unix / proc_windows）
│   │   └── demo.go         #   离线模拟 Scan 与 ExecFunc 夹具
│   ├── github/             # GitHub 平台领域：Issue 增改与双标签流转、PR 生命周期、Review/CI 门禁
│   ├── task/               # 无头任务上下文包组装（design.go / implement.go / verify.go）
│   ├── hook/               # PreToolUse 防绕过与基于角色的权限防越权门禁
│   ├── workspace/          # 目标仓库治理：init、clear、doctor、自更新、skills、worktree CoW 初始化
│   └── shared/             # 严格 andon.yaml 解析、SemVer 校验、YAML 契约校验、gh/git 封装、三级 Skill 查找
├── tests/                  # 单元测试与回归测试
├── skills/                 # 3 个独立声明式阶段技能（andon-{design,implement,verify}）
├── examples/               # 接入模板（andon.yaml / hooks.json）
├── deploy/                 # 带 SHA256 校验的安装脚本（install.sh / install.ps1）
├── embed.go                # 根包，导出内嵌 SkillsFS 与 ExamplesFS（零内部依赖）
├── go.mod                  # 极简依赖（cobra、yaml.v3、bubbletea、lipgloss、purego）
└── Makefile                # install（CGO_ENABLED=0 + -ldflags）/ uninstall / build / dist / clean / test / tidy
```

## 核心工程约束

- **零宿主耦合与无状态**：`andon` 仅依赖 `git` 与 `gh`，本地不写任何 JSON 注册表、版本锁或缓存。`issue` / `pr` / `task` / `status` 均实时查询 GitHub（只读 `gh` 调用遇瞬态网络/TLS 错误最多自动重试 2 次）；`skill install` 通过归一化 CRLF 后的字节比对检测漂移；`worktree setup` 通过 `git worktree list --porcelain`（经 `EvalSymlinks` 归一化）定位主仓库，执行原子 CoW 克隆（macOS `cp -Rc` / Linux `cp -a --reflink=always`），失败自动清理 `.andon-tmp.*` 且不使用符号链接。
- **单二进制内嵌资产与三级 Skill 查找**：`embed.go` 内嵌 `skills/andon-*/SKILL.md` 与 `examples/*`。技能管理（`andon skill install [--force] [--dry-run]` / `uninstall [--dry-run]`）严格限定于目标仓库下白名单内的 3 个 `<repoRoot>/.agents/skills/andon-*` 目录（升级或卸载时可安全清理已退役旧版目录），绝不修改 `~/.agents/skills/`。`shared.ReadRoleSkill` 按三级顺序解析：`ANDON_SKILL_DIR`（严格模式、不回退）-> `<repoRoot>/.agents/skills/andon-<role>/SKILL.md` -> 内嵌 `SkillsFS`。
- **统一项目配置（`andon.yaml`）**：位于目标仓库根目录（子 worktree 通过 `git rev-parse --git-common-dir` 回退读取 `<mainRepoRoot>/andon.yaml`，`hook` 内则零子进程直接解析 `.git` 文件），开启 `KnownFields(true)` 严格校验。核心字段：`branches.{dev, prod}`、`auto.{parallel, interval, maxRounds, stageTimeout, idleTimeout, close, default, stages.{design, implement, verify}}`（每阶段支持 `{agent, model, effort, timeout}`，保留 `stages.review` 作为 `stages.verify` 的向后兼容别名），以及可选的 `minVersion` 和 `worktree.cloneDirs`。
- **单向包依赖 DAG**：`embed.go` -> `shared` -> `{github, hook, workspace}`；`{shared, github}` -> `task`；`{shared, github, task}` -> `pipeline` -> `ui/{tui, menubar}` -> `cli` -> `main`。`pipeline` 包在编译期强制零 UI 依赖。
- **初始化、清理与诊断**：`andon init` 先做全量冲突预检，再写入 `andon.yaml`、托管 `# >>> andon >>>` 忽略规则、原生 fail-open `.agents/hooks.json`（`andon-workflow-gate`）和 `.agents/skills/andon-*`（TTY 下提供 Bubble Tea 交互式分支/Agent/模型向导）。`andon clear` 对称移除仅由 Andon 托管的条目与文件。`andon doctor [--json]` 严格只读（`fail` 返回非零退出码，`warn` 不阻断）。
- **PreToolUse 角色与防绕过护栏**：`andon hook pre-tool-use` 同时兼容 Antigravity（`toolCall` + `transcriptPath`）与 Claude Code（`tool_name` + `tool_input` + `transcript_path`）报文格式，命令不含 `gh` / `andon` / `git` 时走零 I/O 快路径，畸形输入 fail-open（`exit 0`）。无状态角色识别（`coordinator` / `design` / `implement` / `verify-isolated` / `verify-readonly`，校验默认最小权限 `readonly`）强制执行：
  1. 拦截裸 `gh issue create`、修改正文或越权修改 `state:*`/`stage:*` 标签的 `gh issue edit`、`gh pr create`（豁免项除外）与 `gh pr merge`；
  2. 保持 `RoleDesign` 与 `RoleVerifyReadonly` 对仓库文件与分支严格只读（拦截 `RepoRoot` 内写文件工具、`gh pr checkout`、`andon worktree setup` 与变更型 `git` 子命令；允许 `RoleDesign` 通过 `andon issue update` 收敛 Issue 契约或将状态切至 `state:blocked`）；
  3. 禁止 `RoleDesign` / `RoleImplement` 执行 `gh pr review`，禁止 `RoleDesign` / 审查角色执行 `andon pr create`；
  4. 禁止非 `RoleCoordinator` 会话执行 `andon pr close/merge`、`andon task *`、`andon auto`（`--help`/`--dry-run` 除外）及修改工作区的管理命令（`andon clear` / `init` / `update` / `skill install|uninstall`）；
  5. `RoleCoordinator` 调用 `andon pr close --force` 时返回 `force_ask` 要求二次确认。
- **可校验静态发布与自更新**：`release.yml` 交叉编译 6 个 `CGO_ENABLED=0` 平台产物并生成 `SHA256SUMS`。`deploy/install.sh`、`deploy/install.ps1` 与 `andon update` 均先校验 `SHA256SUMS` 再原子替换单二进制（`andon update` 还会委托新二进制同步项目技能）。

## GitHub 平台映射与双标签契约

[business-model.md](business-model.md) 中的业务模型直接映射到 GitHub Issues、PRs、Reviews 与 CI：

| 业务概念 | GitHub 实现映射 |
| :--- | :--- |
| **`Task`** | 以 GitHub `IssueNumber` 为外部锚点，本地零落盘 |
| **`Issue`（唯一权威内容）** | GitHub **Issue** 正文 + 通过校验的 YAML 契约（含 `Scope` 与验收标准） |
| **`PR`（交付产物）** | 绑定的 GitHub **Pull Request**（正常 `OpenPRCount` 为 `0..1`；`> 1` 触发 `state:blocked`） |
| **`Task.state`** | 组内互斥的 Issue 标签：`state:ready` / `state:in-progress` / `state:blocked` / `state:done` |
| **`Task.stage`** | 组内互斥的 Issue 标签：`stage:design` / `stage:implement` / `stage:verify` / `stage:done` |

- **入线与标签完整性**：既不带 `state:*` 也不带 `stage:*` 标签的普通 Issue 视为非产线任务、直接忽略。已入线 Issue 若缺失任一维度标签、同维度存在多个互斥标签，或终态不匹配（有 `state:done` 无 `stage:done`，或反向），一律判为非法并标记为 `state:blocked`。
- **只读 `Scan` 与写入边界**：
  - `pipeline.Scan` **严格只读**（零 GitHub 写操作），确保 `andon status` 与 `Pipeline == Off` 观察模式绝不修改线上标签。`Scan` 负责评估标签与事实一致性、计算三层 Scope 锁及进程内调度态（`Idle` / `Waiting(reason)` / `Running`），并向 `Controller` 输出待执行的流转建议。
  - 标签写入**仅发生在**：(1) `Controller` 在 `Pipeline == On` 时（或 `Pause` 期间等待已运行任务完成并落盘已核验的结果）；(2) 下述半自动 CLI 命令；(3) 人工直接在 GitHub 修改。
- **半自动 CLI 双标签同步**（确保人工 / IDE 会话与 `andon auto` 同构）：
  - `andon issue create`：无合法 YAML 契约时初始化 `state:ready` + `stage:design`，已含合法契约时初始化 `state:ready` + `stage:implement`。
  - `andon issue update`：当 `stage:design` 的 Issue 收敛为合法 YAML 契约时，推进 `stage:design` -> `stage:implement`（并将 `state:ready` -> `state:in-progress`）。
  - `andon pr create`：在 `stage:implement` 创建非 Draft 绑定 PR 后，推进 `stage:implement` -> `stage:verify`（并确保为 `state:in-progress`）。
  - `andon pr close`：在 `stage:verify` 合并 PR 并关闭 Issue 后，将标签切换为 `state:done` + `stage:done`。
- **严格标签与事实一致性门禁**（绝不自动猜解回写漂移标签；凡不符直接将 `state:*` 切为 `state:blocked`，保留 `stage:*` 便于定位现场）：
  - **`stage:design`**：须满足 `OpenPRCount == 0` 且尚无合法 YAML 契约。
  - **`stage:implement`**：须满足 Issue 契约合法且 `OpenPRCount <= 1`；若 `OpenPRCount == 1`，绑定 PR 契约须合法且存在待处理项（Draft、合并冲突、CI 失败、或当前 `HEAD` 被 `REQUEST_CHANGES` 且未超返工上限）。Scope 冲突或 Draft PR 使调度态保持 `Waiting`。
  - **`stage:verify`**：须满足 `OpenPRCount == 1`、Issue/PR 契约均合法且非 Draft。CI `pending`（或已获 `APPROVE` + 绿 CI 但关闭自动收口门禁）使调度态保持 `Waiting`；CI 失败、合并冲突或当前 `HEAD` 被 `REQUEST_CHANGES` 时将阶段标签打回 `stage:implement`（若已达返工上限则切为 `state:blocked`）。
  - **`stage:done`**：须与 `state:done` 同时存在，且满足 `OpenPRCount == 0` 与 Issue 已关闭；任何未关闭的 Issue 或打开的 PR 携带 `state:done` / `stage:done` 均视为不一致并切为 `state:blocked`。

## 流水线引擎与实时观察层（`andon auto` / `andon status`）

```text
andon auto [--agent "<cmd>"] [--parallel 2] [--interval 60s] [--max-rounds 3] [--stage-timeout <dur>] [--idle-timeout 5m] [--close] [--menubar] [--dry-run] [--demo] [--compact]
andon status [--max-rounds 3] [--json]
```

- **Controller 与观察契约（`source/pipeline`）**：单协程 `Controller` 持有 `PipelineState`（`Off` / `Pause` / `On`，默认安全启动于 `Off`，切 `On` 前校验当前检出 `branches.dev`）及按 Issue 索引的私有运行态表（在跑 worker 句柄、瞬态重试次数、返工次数 + `lastAgentHeadOID`、`doneScanSeq`）。`Pause` 时不再启动新任务，允许运行中任务自然完成并落盘已核验的标签变更；`Off` 时优雅终止运行中任务（`<= 3s`）。对外暴露幂等控制指令（`SetPipelineState`、`SwitchToDevAndStart`、`Refresh`、`PlanClear`、`ExecuteClear`、`Close`）、不可变 `Snapshot()` / `Subscribe() (<-chan Snapshot, func())`（最新帧合并防堆积）及按 Issue 线程安全读取的 `TaskLogs(issueNum)`。`andon status [--json]` 直接调用只读 `pipeline.Scan`，输出 `STATE` 与 `STAGE`。
- **可插拔阶段管理与默认三阶段执行（`Pipeline` / `Stage`）**：`Pipeline`（`pipeline.go`）直接管理有序 `[]Stage`（默认 `DefaultPipeline()` 装配 `DesignStage` -> `ImplementStage` -> `VerifyStage` -> `Done`），支持 `AddStage` / `InsertStageBefore` / `ReplaceStage` / `RemoveStage`、动态 `Columns()`、`NextStage()`、基于 `WritesCode()` 的写锁判定与拉动优先级 `Priority()`；`Scan` 与 `Controller` 零硬编码 `switch task.Stage`，统一委托注册的 `Stage` 执行 `Evaluate` / `Execute` / `Verify`。默认按拉动优先级派发（`Verify` 收口 > `Verify` 审查 > `Implement` 返工 > `Implement` 首次 > `Design`），无需外层 Coordinator LLM 包装。每次启动 `state:ready` 任务（含人工将 `state:blocked` 恢复为 `state:ready` 后）前，`Controller` 先将 `state:ready` 切为 `state:in-progress`：
  - **`Design`（`stage:design`）**：在 `RepoRoot` 中运行（`RoleDesign`，内联 `andon-design` 的 `# Task: Design Issue #<N>` 任务包），只读调研代码并通过 `andon issue update <issue#>` 收敛合法 YAML 契约（核验通过后推进 `stage:design` -> `stage:implement`，需求冲突或失败则切为 `state:blocked`）。
  - **`Implement`（`stage:implement`）**：在隔离目录 `<tmp>/andon-worktrees/issue-<N>-impl` 中统一承担首次实现与返工修复（`RoleImplement`，内联 `andon-implement` 的 `# Task: Implement Issue #<N>` 任务包，同步 gitignore 中的 hook 配置并在配置 `cloneDirs` 时执行 `worktree setup`）——`OpenPRCount == 0` 时创建 `feat/issue-<N>` 分支并打开非 Draft PR；`OpenPRCount == 1` 时挂载 `PRHeadRef` 解决合并冲突、CI 失败或 `REQUEST_CHANGES` 阻塞项并推送新 `HeadOID`，随后推进 `stage:implement` -> `stage:verify`。
  - **`Verify`（`stage:verify`）**：由统一的 `skills/andon-verify` 定义两道防线——**第一道防线：机械 CI**（CI `pending` 时保持 `Waiting`，失败或冲突打回 `stage:implement`）；**第二道防线：独立对抗 Review**（CI 全绿后在 `RepoRoot` 以 `RoleVerifyReadonly` 派发 `task/verify.go` 的 `# Task: Verify PR #<M>`）。收到 `REQUEST_CHANGES` 打回 `stage:implement`；当前 `HEAD` 获 `APPROVE` 且 CI 全绿时执行确定性收口（`RemoveWorktreeForBranch` + `github.ClosePR` -> 切换为 `state:done` + `stage:done`；若 `--close=false` 或 `auto.close: false` 则保持 `Waiting`）。
- **看门狗与运行时护栏**：
  - **超时与重试**：由空闲卡死看门狗（`--idle-timeout`，默认 `5m`，下限 `30s`）和分阶段总时长上限（`design: 10m`、`implement`: 首次 `25m` / 返工 `15m`、`verify`: 审查 `10m` / 收口 `5m`；超时 `SIGTERM` -> `SIGKILL` 宽限 `15s`，手动 `Off` 为 `<= 3s`）保护。启动 `45s` 内瞬态传输/启动错误（或 `15s` 内零工具调用退出）自动重试 2 次（退避 `5s`、`15s`）；`Implement` 失败时检测并展示保留的 worktree WIP（`InspectIssueWorktreeWIP`）。
  - **产出核验**：进程退出码为 `0` 不足以推进阶段；退出后扫描必须确认阶段专属产出（`Design`：合法 Issue 契约或 `state:blocked`；`Implement`：新非 Draft 绑定 PR 或新 `HeadOID`；`Verify`：绑定 `StartHeadOID` 的 Review 结论或 PR 已合并且 Issue 已关闭；若审查期间外部并发推送新 `HeadOID` 则自然流转至新提交）才写回推进标签，否则切为 `state:blocked`。
  - **三层 Scope 互斥锁**：(1) **打开 PR 强锁**：凡 `OpenPRCount > 0`（含 `state:blocked`）持续锁定 `Scope` 直至 PR 合并或关闭；(2) **写工位并发互斥**：运行中的 `stage:implement` 任务之间 `Scope` 严禁重叠；(3) **待实现顺序锁**：非阻断的 `stage:implement (OpenPRCount == 0)` 候选按 `IssueNumber` 升序占有 `Scope`（靠前任务在建出 PR 前若进入 `state:blocked` 则立即释放）。
  - **双维度返工上限**：同时限制 GitHub 累计 `REQUEST_CHANGES` 轮次与进程内 `Implement` 返工推送次数，任一超限即切为 `state:blocked`；收口、人工 `state:blocked` -> `state:ready` 恢复、人工外部推送新 `HeadOID`、清理或 `Off -> On` 时重置进程内计数（`Off -> On` 绝不越权解除持久化的 `state:blocked` 标签）。
  - **会话 `Done` 归档一致性**：当次会话进入 `state:done` + `stage:done` 的任务保留在 `Done` 列直至手动清理，屏蔽收口前陈旧扫描与合并后的列表短暂延迟；非 `Done` 且非运行中的任务一旦从打开列表消失即移除。
- **对等 UI 观察者（`source/ui/{tui, menubar}`）**：`ui/tui` 渲染极简单色四列看板（**Design** | **Implement** | **Verify** | **Done**，与 `Task.stage` 严格 1:1 映射，缺失合法 stage 标签的 `state:blocked` 异常卡片兜底归入 `Design` 列；终端宽度 `< 76` 列时自动切换紧凑纵向布局），支持三信号状态胶囊及详情/切分支/清理弹窗。在 `darwin` 平台，`ui/menubar`（通过 `--menubar` 默认启用，其他系统无操作）在 OS 线程 0 运行 AppKit `NSStatusBar`（`NSApplicationActivationPolicyAccessory`），`Controller` 与 `ui/tui` 运行于子协程；多个 `andon auto` 实例通过 `os.TempDir()/andon-menubar-<uid>.sock` 原子竞选 Host/Client 并支持自动故障转移。
