# Andon 系统设计（System Design）

**Andon**（CLI 命令 `andon`）是一个纯 Go 实现、本地完全无状态的 GitHub 工程流水线命令行工具与自动化验证门禁，仅依赖 `git` 与 `gh`。领域业务模型（`Pipeline`、`Task`、`Stage`：`Design → Implement ⇄ Verify`）见 [business-model.md](business-model.md)。

Andon 位于单个 Agent Runtime / Harness（如 Antigravity、Claude Code、Codex）之上的工程流水线层，同时支持**半自动**（人工 / IDE 会话）与**全自动**（`andon auto`）两种执行模式。GitHub Issues（唯一权威内容 + `task::*` / `stage::*` 标签）、Pull Requests、Reviews、CI Checks 与 Git 分支是唯一的持久化真源；本地不写入任何状态、缓存或锁文件，也不介入具体业务域逻辑。

## 四层架构与目录结构

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 4 · 入口层 (entry: source/main.go, source/cli)                        │
│   薄 Cobra CLI 命令树与信号处理入口，装配 UI、流水线引擎与原子能力          │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 装配与调用
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 3 · UI 观察层 (ui: source/ui/tui)                                     │
│   渲染流水线看板 (各 Stage 列 + Done 列)                                    │
│   消费不可变 Snapshot 与 TaskLogs；发送幂等 Pipeline 控制与异常恢复指令     │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ Subscribe(Snapshot) + Command API
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 2 · 流水线引擎层 (pipeline: source/pipeline — 零 UI 依赖)             │
│   领域类型 (Pipeline / Task / Stage)、只读 GitHub 扫描与 depends_on 校验、  │
│   可插拔阶段执行 (Design / Implement / Verify)、看门狗、重试、标签同步与    │
│   单协程 Controller 主循环                                                  │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 无状态原子能力
                                     ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Layer 1 · 原子能力层 (atomic: {shared,design,github,task,hook,workspace})   │
│   契约与架构校验、Issue/PR/标签门禁、任务上下文包、CoW Worktree 初始化、    │
│   PreToolUse 角色权限门禁                                                   │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 实时查询 / 变更
                                     ▼
┌ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ┐
│ External · 唯一持久化真源 (GitHub Issues/PRs/Reviews/CI + 本地 Git)         │
└ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ┘
```

```text
Andon/
├── .github/workflows/      # ci.yml（PR 检查与 6 平台构建校验）/ release.yml（v*.*.* 静态发布）
├── design/                 # 设计文档与架构契约（business-model.md / system-design.md / architecture.yaml）
├── source/                 # 纯 Go 实现（薄 CLI 入口 + 单向依赖领域包）
│   ├── main.go             # 最小入口（信号取消 -> cli.Execute）
│   ├── cli/                # Cobra 命令绑定（root / init / setup / clear / doctor / update / auto / status / design / issue / pr / task / worktree / hook / skill）
│   ├── ui/
│   │   └── tui/            # Bubble Tea 交互式多列看板（各 Stage 列 + Done 列）
│   ├── pipeline/           # 核心编排引擎（编译期禁止引入 bubbletea / lipgloss）
│   │   ├── model.go        #   PipelineState / Task / StageID / StageState / ColumnSpec / Snapshot 与标签解析
│   │   ├── pipeline.go     #   可插拔 Stage 接口与有序阶段链管理（Add/InsertBefore/Replace/Remove/NextStage/Columns/Priority）
│   │   ├── stage_design.go #   内置 DesignStage 实现（补充完善 Issue 契约）
│   │   ├── stage_implement.go # 内置 ImplementStage 实现（单任务 Worktree 首次实现 + 返工修复）
│   │   ├── stage_verify.go #   内置 VerifyStage 实现（复用单任务 Worktree 只读审查 + CI 检查 + 合并关单）
│   │   ├── scan.go         #   纯只读 GitHub 扫描、事实一致性校验与 depends_on 依赖图评估
│   │   ├── stage.go        #   通用阶段派发、超时/重试、Agent 解析、产出核验与标签流转封装
│   │   ├── controller.go   #   单协程 Controller 循环、私有运行态表、Subscribe、异常恢复与 TaskLogs
│   │   ├── scope.go        #   Issue 契约 scope 路径归一化解析
│   │   ├── worktree.go     #   单任务外部 Worktree 生命周期复用与 WIP 状态检测
│   │   ├── cleanup.go      #   PlanClear / ExecuteClear 与分支检查
│   │   ├── stream.go       #   无头 Agent JSONL 流解析与进程组关闭（proc_unix / proc_windows）
│   │   └── demo.go         #   离线模拟 Scan 与 ExecFunc 夹具
│   ├── design/             # architecture.yaml 校验、Go AST 依赖检查与架构图渲染
│   ├── github/             # GitHub 平台封装：HTTP/2 GraphQL & REST 客户端、Issue/PR 生命周期、双标签流转、Review/CI 门禁
│   ├── task/               # 无头任务上下文包组装（design.go / implement.go / verify.go）
│   ├── hook/               # PreToolUse 防绕过与角色权限门禁
│   ├── workspace/          # 目标仓库治理：init、clear、doctor、自更新、skills、worktree CoW 初始化
│   └── shared/             # 严格 andon.yaml 解析、SemVer 校验、YAML 契约校验、gh/git 封装、三级 Skill 查找
├── tests/                  # 单元测试与回归测试
├── skills/                 # 3 个声明式阶段技能（andon-{design,implement,verify}）
├── examples/               # 接入模板（andon.yaml / hooks.json）
├── deploy/                 # 带 SHA256 校验的安装脚本（install.sh / install.ps1）
├── embed.go                # 根包，导出内嵌 SkillsFS 与 ExamplesFS（零内部依赖）
├── go.mod                  # 极简依赖（cobra、yaml.v3、bubbletea、lipgloss）
└── Makefile                # install（CGO_ENABLED=0 + -ldflags）/ uninstall / build / dist / clean / test / tidy
```

## 核心工程约束

- **零宿主耦合与无状态**：`andon` 仅依赖 `git` 与 `gh`，本地不写任何 JSON 注册表、版本锁或缓存。`issue` / `pr` / `task` / `status` 均实时查询 GitHub（通过复用连接的 HTTP/2 GraphQL/REST 客户端及 `gh` 回退，只读请求遇瞬态网络/TLS 错误最多自动重试 2 次）；`skill install` 通过归一化 CRLF 后的字节比对检测漂移；`worktree setup` 通过 `git worktree list --porcelain`（经 `EvalSymlinks` 归一化）定位主仓库，执行原子 CoW 克隆（macOS `cp -Rc` / Linux `cp -a --reflink=always`），失败自动清理 `.andon-tmp.*` 且不使用符号链接。
- **单二进制内嵌资产与三级 Skill 查找**：`embed.go` 内嵌 `skills/andon-*/SKILL.md` 与 `examples/*`。技能管理（`andon skill install [--force] [--dry-run]` / `uninstall [--dry-run]`）严格限定于目标仓库下白名单内的 3 个 `<repoRoot>/.agents/skills/andon-*` 目录（不触碰同级其他自定义技能或 `~/.agents/skills/`）。`shared.ReadRoleSkill` 按三级顺序解析：`ANDON_SKILL_DIR`（严格模式、不回退）-> `<repoRoot>/.agents/skills/andon-<role>/SKILL.md` -> 内嵌 `SkillsFS`。
- **统一项目配置（`andon.yaml`）**：位于目标仓库根目录（子 worktree 通过 `git rev-parse --git-common-dir` 回退读取 `<mainRepoRoot>/andon.yaml`，`hook` 内零子进程直接解析 `.git` 文件），开启 `KnownFields(true)` 严格校验。核心字段：`branches.{dev, prod}`、`auto.{parallel, interval, maxRounds, stageTimeout, idleTimeout, close, default, stages.{design, implement, verify}}`（每阶段支持 `{agent, model, effort, timeout}`）、`issue.{contract, exemptLabels}`、`pr.{targetBranch, contract, exemptLabels}`，以及可选的 `minVersion` 和 `worktree.cloneDirs`。
- **单向包依赖 DAG**：由 [architecture.yaml](architecture.yaml) 声明并由 `andon design check` 静态校验：`embed.go` -> `{shared, design}` -> `{github, hook, workspace}`；`{shared, github}` -> `task`；`{shared, github, task}` -> `pipeline` -> `ui/tui` -> `cli` -> `main`。`pipeline` 包在编译期强制零 UI 依赖。
- **初始化、清理与诊断**：`andon init` 先做全量冲突预检，再写入 `andon.yaml`、托管 `# >>> andon >>>` 忽略规则、原生 fail-open `.agents/hooks.json`（`andon-workflow-gate`）和 `.agents/skills/andon-*`（TTY 下提供 Bubble Tea 交互式向导）。`andon clear` 对称移除仅由 Andon 托管的条目与文件。`andon doctor [--json]` 严格只读（`fail` 返回非零退出码，`warn` 不阻断）。
- **PreToolUse 角色与防绕过护栏**：`andon hook pre-tool-use` 同时兼容 Antigravity 与 Claude Code 报文格式，命令不含 `gh` / `andon` / `git` 时走零 I/O 快路径，畸形输入 fail-open（`exit 0`）。无状态角色识别（`coordinator` / `design` / `implement` / `verify`，默认最小权限 `readonly`）强制执行：
  1. 拦截裸 `gh issue create`、修改正文或越权修改 `task::*`/`stage::*` 标签的 `gh issue edit`、`gh pr create`（豁免项除外）与 `gh pr merge`；
  2. 保持 `RoleDesign`（在 `RepoRoot`）与 `RoleVerify`（在复用的单任务 Worktree）对代码与分支严格只读（拦截写文件工具、切换分支与变更型 `git` 子命令；允许 `RoleDesign` 通过 `andon issue update` 更新 Issue 契约或将阶段标签置为 `stage::design::error`）；
  3. 禁止 `RoleDesign` / `RoleImplement` 执行 `gh pr review`，禁止 `RoleDesign` / `RoleVerify` 执行 `andon pr create`；
  4. 禁止非 `RoleCoordinator` 会话执行 `andon pr close/merge`、`andon task *`、`andon auto`（`--help`/`--dry-run` 除外）及管理命令（`andon clear` / `init` / `update` / `skill install|uninstall`）；
  5. `RoleCoordinator` 调用 `andon pr close --force` 时返回 `force_ask` 要求二次确认。
- **可校验静态发布与自更新**：`release.yml` 交叉编译 6 个 `CGO_ENABLED=0` 平台产物并生成 `SHA256SUMS`。`deploy/install.sh`、`deploy/install.ps1` 与 `andon update` 均先校验 `SHA256SUMS` 再原子替换单二进制。

## GitHub 平台映射与双标签规则

[business-model.md](business-model.md) 中的业务概念与状态通过两枚互不覆盖的 GitHub Issue 标签（`task::*` 与 `stage::*`）直接映射：

| 业务概念 | GitHub 实现映射 |
| :--- | :--- |
| **`Task`** | 以 GitHub `IssueNumber` 为唯一标识，本地零落盘 |
| **`Issue`（唯一权威）** | GitHub **Issue** 正文 + 顶部 YAML 契约（含 `scope`、`depends_on` 与验收标准）+ 双标签 |
| **`PR`（交付产物）** | 关联的 GitHub **Pull Request**（正常打开数为 `0..1`；`> 1` 置 `stage::<name>::error`） |
| **`Task.state`** | 互斥标签：`task::ready` / `task::in-progress` / `task::done` |
| **`Task.stage` 及阶段状态** | 互斥标签：`stage::<阶段名>::<pending \| waiting \| running \| error>`（如 `stage::implement::running`；`task::done` 时移除 `stage::*`） |

- **入线与标签完整性**：既不带 `task::*` 也不带 `stage::*` 的普通 Issue 视为非产线任务忽略。未完成任务（`task::ready` 或 `task::in-progress`）必须携带 1 枚合法 `task::*` 标签和 1 枚合法 `stage::<name>::<state>` 标签；已完成任务（`task::done`）不携带任何 `stage::*` 标签。任一维度缺失、重复或格式非法，直接置为 `stage::<name>::error`（缺失阶段名时归入首阶段 `stage::<first>::error`）；未完成任务保留原 `task::*`，`task::done` 冲突时同步退回 `task::in-progress`（确保 `task::done` 永不与 `stage::*` 共存）。
- **只读 `Scan` 与标签同步边界**：
  - `pipeline.Scan` **严格只读**（零 GitHub 写操作），保证 `andon status` 与 `Pipeline == Off` 观察模式不改动远端。`Scan` 校验标签与事实一致性、解析 `depends_on` 依赖图、结合进程活跃 worker 与 PR/CI 事实计算最新阶段状态，并输出待同步的标签变更。
  - 标签写入发生在：(1) `Controller` 运行期同步（派发置 `task::in-progress` + `stage::<name>::running`；外部条件未就绪置 `stage::<name>::waiting`、就绪置回 `stage::<name>::pending`；切 `Off` 中止进程或重启发现无本地活跃 worker 的残留 `::running` 时重置回 `stage::<name>::pending`；遇异常置 `stage::<name>::error` 并在评论写明原因，保留原 `task::*` 不变）；(2) 半自动 CLI 命令；(3) 人工排障或面板恢复操作（将 `stage::<name>::error` 改回 `stage::<name>::pending`）。
- **半自动 CLI 标签同步**：
  - `andon issue create`：无合法 YAML 契约时初始化 `task::ready` + `stage::design::pending`；已含合法契约时初始化 `task::ready` + `stage::implement::pending`。
  - `andon issue update`：`Design` 阶段 Issue 补全合法 YAML 契约后，更新为 `task::in-progress` + `stage::implement::pending`。
  - `andon pr create`：在 `Implement` 阶段创建非 Draft 关联 PR 后，更新为 `task::in-progress` + `stage::verify::pending`。
  - `andon pr close`：在 `Verify` 阶段合并 PR 并关闭 Issue 后，移除 `stage::*` 标签并设为 `task::done`。
- **标签与事实一致性门禁**（未完成任务不符时置为 `stage::<name>::error` 并保留原 `task::*`；`task::done` 不符时退回 `task::in-progress` + `stage::<last>::error`，避免 `task::done` 与 `stage::*` 共存导致恢复死循环）：
  - **`Design`（`stage::design::*`）**：须满足 `OpenPRCount == 0` 且尚无合法 YAML 契约。
  - **`Implement`（`stage::implement::*`）**：须满足 Issue 契约合法且 `OpenPRCount <= 1`；若 `OpenPRCount == 1`，关联 PR 契约须合法：处于 Draft 置 `stage::implement::waiting`，存在待处理项（代码冲突、CI 失败、或当前 `HEAD` 被 `REQUEST_CHANGES` 且未超最大返工轮次）留在 `Implement`，若已是非 Draft 且无待处理项（例如推完 PR 后未写回标签即崩溃或切 `Off`）则自动补齐推进至 `task::in-progress` + `stage::verify::pending`。
  - **`Verify`（`stage::verify::*`）**：须满足 `OpenPRCount == 1`、Issue/PR 契约均合法且非 Draft。CI 失败、代码冲突或当前 `HEAD` 被 `REQUEST_CHANGES` 时打回 `stage::implement::pending`（若已达最大返工轮次则置 `stage::verify::error`）。
  - **`task::done`**：须无任何 `stage::*` 标签、`OpenPRCount == 0` 且 Issue 已关闭。

## 流水线引擎与实时观察层（`andon auto` / `andon status`）

```text
andon auto [--agent "<cmd>"] [--parallel 2] [--interval 60s] [--max-rounds 3] [--stage-timeout <dur>] [--idle-timeout 5m] [--close] [--dry-run] [--demo]
andon status [--max-rounds 3] [--json]
```

- **Controller 与观察契约（`source/pipeline`）**：单协程 `Controller` 持有 `PipelineState`（`Off` / `Pause` / `On`，默认启动于 `Off`，切 `On` 前校验当前主仓分支为 `branches.dev`）及按 Issue 索引的私有运行态表（在跑 worker 句柄、瞬态重试次数、返工次数 + `lastAgentHeadOID`、`doneScanSeq`）。`Pause` 时停止派发新任务，允许运行中阶段完成并写回标签；`Off` 时在 `<= 3s` 内终止运行中进程，按远端最新事实同步标签并保留现场（阶段产出未达成则将 `stage::<name>::running` 重置回 `stage::<name>::pending`；若终止前已完成远端写入如 PR 已创建或已合并，则按事实推进至下一阶段或 `task::done`）。对外提供幂等控制指令（`SetPipelineState`、`SwitchToDevAndStart`、`Refresh`、`UnblockIssue` 将 `stage::<name>::error` 恢复为 `stage::<name>::pending`、`PlanClear`、`ExecuteClear`、`Close`）、不可变 `Snapshot()` / `Subscribe()` 及线程安全的 `TaskLogs(issueNum)`。
- **单任务 Worktree 复用与默认三阶段执行（`Pipeline` / `Stage`）**：`Pipeline` 管理有序 `[]Stage`（默认 `DesignStage` -> `ImplementStage` -> `VerifyStage`），按离完成距离由近及远拉动派发（`Verify` 合并关单 > `Verify` 独立审查 > `Implement` 返工 > `Implement` 首次 > `Design`）。每个任务至多维护一个外部隔离 Worktree `<tmp>/andon-worktrees/issue-<N>`，在 `Implement` 与 `Verify` 之间直接复用：
  - **`Design`（`stage::design::*`）**：在主仓 `RepoRoot` 只读调研代码，通过 `andon issue update <issue#>` 写入合法 YAML 契约后推进至 `stage::implement::pending`；需求缺信息或矛盾时写明评论并置 `stage::design::error`。
  - **`Implement`（`stage::implement::*`）**：在 `<tmp>/andon-worktrees/issue-<N>` 内执行首次实现或返工修复（配置 `cloneDirs` 时自动执行 CoW `worktree setup`）——`OpenPRCount == 0` 时创建 `feat/issue-<N>` 分支并打开非 Draft PR；`OpenPRCount == 1` 时检出 PR 分支解决代码冲突、CI 失败或 `REQUEST_CHANGES` 并推送新 `HeadOID`，随后推进至 `stage::verify::pending`。
  - **`Verify`（`stage::verify::*`）**：阶段正常完成后即释放 Worktree 占有（仅 `Error` 时保留现场），`Verify` 复用同一个 `<tmp>/andon-worktrees/issue-<N>` 目录并直接强同步到 PR 当前 `HeadOID`（重置未提交改动并清理残留文件；半自动未建目录时按同一路径初始化），在 CI 运行期间即以 `RoleVerify` 只读模式并行派发独立对抗审查。收到 `REQUEST_CHANGES`、CI 失败或出现代码冲突时打回 `stage::implement::pending`；审查已获绑定当前 `HEAD` 的 `APPROVE` 而 CI 仍在运行时置 `stage::verify::waiting`；当前 `HEAD` 获 `APPROVE`、CI 全绿且无冲突时执行确定性合并关单（不占用 `maxParallel` 槽位：清理 `<tmp>/andon-worktrees/issue-<N>`、合并 PR、关闭 Issue、移除 `stage::*` 并设为 `task::done`；若 `auto.close: false` 则置 `stage::verify::waiting`）。
- **依赖调度与运行时护栏**：
  - **隔离并行与 `depends_on` 依赖校验**：无依赖的 `Task` 在各自独立的单任务 Worktree 中默认并行执行；存在先后耦合的任务通过 Issue YAML 契约的 `depends_on` 声明前置 `Task`。`Scan` 执行 O(V+E) Tarjan 强连通分量环路检测并核验前置状态：前置未完成时置为 `stage::<name>::waiting`；前置全部关闭且为 `task::done` 时自动放行；存在自依赖、循环依赖、目标不存在、或前置已关闭但无 `task::done`（中途作废）时，直接置 `stage::<name>::error`。
  - **超时与瞬态重试**：空闲看门狗（`--idle-timeout`，默认 `5m`）与分阶段总时长上限（`design: 10m`、`implement`: 首次 `25m` / 返工 `15m`、`verify`: 审查 `10m` / 合并关单 `5m`）保护进程不挂死；启动 `45s` 内瞬态网络/启动错误自动重试 2 次（退避 `5s`、`15s`）；异常退出时保留并检测单任务 Worktree 现场。
  - **产出核验**：worker 退出码为 `0` 后必须经重新扫描确认阶段真实产出（`Design`：合法 Issue 契约或已显式置 `stage::design::error`；`Implement`：新非 Draft 关联 PR 或新 `HeadOID`；`Verify`：绑定 `StartHeadOID` 的 Review 结论或已完成合并关单；审查期间若外部并发推送新 `HeadOID` 则自然延续到新提交），未达成真实产出直接置 `stage::<name>::error`。
  - **双维度返工上限**：同时统计 GitHub `REQUEST_CHANGES` 轮次与进程内 `Implement` 返工推送次数，任一达 `maxRounds` 即置 `stage::<name>::error` 并评论说明原因。为保证人工恢复可生效且本地无状态，GitHub 维度仅统计最近一次 `::error` 恢复锚点（恢复事件时间戳/恢复评论）或人工外部推送新 `HeadOID` 之后的 `REQUEST_CHANGES` 轮次；进程内计数在合并关单、从 `::error` 恢复、人工外部推送新 `HeadOID`、清理或 `Off -> On` 时重置（`Off -> On` 不自动解除线上的 `::error`）。
  - **会话 `Done` 归档一致性**：当次会话完成并进入 `task::done` 的任务保留在看板 `Done` 列直至手动清理，屏蔽合并瞬间的列表查询延迟。
- **UI 观察者（`source/ui/tui`）**：按 `Pipeline.stages` 渲染各阶段列及末尾 `Done` 已完成列，卡片直接展示 `Stage` 四态胶囊，详情弹窗支持查看实时日志、保留的 Worktree WIP 现场及一键将 `stage::<name>::error` 恢复回 `stage::<name>::pending`。
