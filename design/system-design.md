# Andon 系统设计（System Design）

**Andon**（CLI 命令 `andon`）是一个纯 Go 实现、本地无业务状态的 GitHub Data 规则 CLI 与多角色自动运行工具，仅依赖 `git` 与 `gh`。业务模型见 [business-model.md](business-model.md)。

Andon 以 GitHub（Issues、PRs、Reviews、Comments、CI）为唯一持久化事实源，本地不落盘任何任务状态、缓存或锁文件；通过 `andon auto` 在本地维护轻量团队花名册与三视角 TUI（`Tasks` / `Agents` / `Design`），按角色认领任务并向外部 CLI 注入环境变量、对应 Skill 与任务上下文。

## 目标架构与目录结构

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ Entry · 入口层 (source/main.go, source/cli)                                 │
│   薄 Cobra CLI 命令树与信号处理：auto / board / loop / design / issue / pr  │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 装配与调用
                                     ▼
┌────────────────────────────────────┬────────────────────────────────────────┐
│ Team & Loop · 执行层 (source/loop) │ View · 三视角 TUI (source/ui/tui)      │
│   andon auto (Team 团队分发与管理) │   顶部 Tab: Tasks | Agents | Design    │
│   andon loop <role> (单员工无界面) │   andon board: 只读 Tasks + Design     │
│   轮询/触发 -> 认领 -> 注入 Skill  │   消费 github 快照 / design / Team 接口│
│   与任务上下文 + ANDON_ROLE 执行   │   支持 unblock、放行、增删停启成员     │
└──────────────────┬─────────────────┴──────────────────┬─────────────────────┘
                   │ 静态规则、认领仲裁与硬门禁         │ 快照、结构校验与团队接口
                   ▼                                    ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Core · 核心能力层 (source/{github,hook,design,workspace,shared})            │
│   github:    task::* × status::* 规则、Worker-ID 认领仲裁、过期回收、门禁   │
│   hook:      基于显式 ANDON_ROLE 的无状态 PreToolUse 角色与防绕过护栏       │
│   design:    语言无关 architecture.yaml 解析与目录结构一致性校验            │
│   workspace: init / setup / clear / doctor / update / skill / CoW worktree  │
│   shared:    严格 andon.yaml 解析、YAML 契约校验、gh/git 封装、Skill 查找   │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 实时查询 / 变更
                                     ▼
┌ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ┐
│ External · 唯一持久化事实源与外部执行环境                                   │
│   GitHub (Issues / PRs / Reviews / Comments / CI) + 本地 Git + 外部 Agent   │
└ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ┘
```

```text
Andon/
├── .github/workflows/      # ci.yml（go vet / 竞态测试 / 安装脚本检查 / 6 平台构建）/ release.yml（v*.*.* 静态发布）
├── design/                 # 设计文档（business-model.md / system-design.md / architecture.yaml）
├── source/                 # 纯 Go 实现（薄 CLI 入口 + 单向依赖包）
│   ├── main.go             # 最小入口（信号取消 -> cli.Execute）
│   ├── cli/                # Cobra 命令绑定（root / auto / board / loop / design / status / issue / pr / hook / init / init_wizard / setup / clear / doctor / update / skill / worktree）
│   ├── loop/               # 单员工执行器（runner.go）、Prompt/Skill 注入（prompt.go）、工作区准备（worktree.go）与本地团队控制器（team.go）
│   ├── ui/
│   │   └── tui/            # Bubble Tea 三视角界面（顶部 Tab: Tasks | Agents | Design；board 模式启用只读 Tasks + Design）
│   ├── github/             # GitHub Data 规则层（HTTP/2 GraphQL & REST 客户端、task::* × status::* 流转、并发认领仲裁、过期回收、门禁、返工计数）
│   ├── hook/               # 基于显式 ANDON_ROLE 的无状态 PreToolUse 护栏
│   ├── design/             # 语言无关结构校验层（architecture.yaml 解析 + 受管目录结构一致性扫描，零源码 AST）
│   ├── workspace/          # 目标仓库接入、清理、诊断、自更新、Skill 管理与 CoW worktree 初始化
│   └── shared/             # 严格 andon.yaml 解析、YAML 契约校验、SemVer、gh/git 封装、CoW 辅助、三级 Skill 查找
├── tests/                  # 单元测试与回归测试
├── skills/                 # 3 个声明式角色技能（andon-{design,implement,verify}）
├── examples/               # 接入模板（andon.yaml / hooks.json）
├── deploy/                 # 带 SHA256 校验的安装脚本（install.sh / install.ps1）
├── embed.go                # 根包，导出内嵌 SkillsFS 与 ExamplesFS（零内部依赖）
├── go.mod                  # 极简依赖（cobra、yaml.v3、bubbletea、lipgloss）
└── Makefile                # install（CGO_ENABLED=0 + -ldflags）/ uninstall / build / dist / clean / test / tidy
```

包依赖保持单向：`embed.go` → `shared` → `{github, hook, design, workspace}`；`{shared, github}` → `loop`；`{shared, github, design}` → `ui/tui`（`ui/tui` 仅依赖抽象的 `TeamController` 接口，禁止直接导入 `loop`、`hook` 或 `os/exec`）；`{shared, github, hook, design, workspace, loop, ui/tui}` → `cli` → `main`。

## GitHub Data 规则层（`source/github`）

### 标签映射与组合规则

| 业务概念 | GitHub 映射 |
| :--- | :--- |
| **`Issue`（需求权威）** | GitHub Issue 正文 + 顶部 YAML 契约（`scope`、`invariants`、`non_goals`、`acceptance`） |
| **`PR`（交付产物）** | 关联的 GitHub Pull Request（正常打开数 `0..1`；`> 1` 置为 `status::block`） |
| **`task`（阶段任务）** | 互斥标签：`task::design` / `task::implement` / `task::verify` |
| **`status`（执行状态）** | 互斥标签：`status::todo` / `status::in-progress` / `status::block` / `status::done` |
| **执行者归属** | 不设额外标签；由 `status::in-progress` + 评论时间线结构化认领标记记录 `workerID` 与时间戳 |

- **受管判定**：既无 `task::*` 也无 `status::*` 的普通 Issue 视为非受管对象忽略；只存在其中一个标签、同一维度重复、或出现非法取值时，归入事实异常并置为 `status::block`。
- **合法流转（`ValidateTransition` / `TransitionTask`）**：
  - 同阶段状态流转：`status::todo → status::in-progress`（认领）；`status::in-progress → status::todo`（释放/开除/等待 CI）；任意非 `done` 状态 → `status::block`（阻塞）；`status::block → status::todo`（人工解除）；`status::in-progress → status::done`（阶段完成，如 `task::design + status::done` 暂缓放行，或 `task::verify + status::done` 合并关单）。
  - 跨阶段交接：
    - `task::design`（`in-progress` / `done`）→ `task::implement` + `status::todo`
    - `task::implement`（`in-progress` / `done`）→ `task::verify` + `status::todo`
    - `task::verify`（`in-progress`）→ `task::implement` + `status::todo`（打回返工）或 `task::verify` + `status::done`（通过合入关单）
- **统一 CLI 状态变更**（人与 AI 共用）：
  - `andon issue create`：无合法 YAML 契约初始化 `task::design` + `status::todo`（`--design`）；已含合法契约默认初始化 `task::implement` + `status::todo`。
  - `andon issue update`：在 `task::design` 补全合法 YAML 契约后，默认推进至 `task::implement` + `status::todo`；传 `--keep-design` 时（如存在未合入前置任务）置为 `task::design` + `status::done`，待前置合入后再执行 `andon issue update` 或在 TUI 放行至 `task::implement` + `status::todo`。
  - `andon issue unblock <issue#>`：调用 `UnblockIssue`，写入结构化恢复锚点评论、保留当前 `task::*` 并将 `status::block` 恢复为 `status::todo`。
  - `andon pr create`：校验 PR 契约、`scope` 边界与目录结构一致性（当仓库存在 `design/architecture.yaml` 时自动执行 `design.CheckStructure`），打开非 Draft 关联 PR 后推进至 `task::verify` + `status::todo`。
  - `andon pr close`：通过合并硬门禁后合并 PR、关闭 Issue，置为 `task::verify` + `status::done`。

### 并发认领仲裁与过期回收

认领归属直接绑定在 `status::in-progress` 与评论时间线的结构化标记上，零本地状态文件：

- **认领标记**：`<!-- andon:claim task=<task::*> worker=<workerID> ts=<RFC3339> -->`
- **释放/过期标记**：`<!-- andon:release task=<task::*> worker=<workerID> target=<targetWorkerID|orphan> reason=<done|error|canceled|claim-lost|stale-reclaim> ts=<RFC3339> -->`（仅关闭其之前同阶段 `target` 的认领记录，绝不全局清除其他 `workerID` 的新认领）
- **恢复锚点**：`<!-- andon:unblock task=<task::*> ts=<RFC3339> -->`（由 `UnblockIssue` 写入，重置认领窗口与线上返工计数起点）

**`ClaimTask(ctx, cfg, issueNum, expectedTask, workerID, claimTimeout)`**：
1. 读取 Issue 标签与评论时间线，校验当前标签为 `expectedTask` 且状态为 `status::todo` 或 `status::in-progress`（若为 `status::block` 或 `status::done` 直接跳过）。
2. 若当前已为 `status::in-progress`，调用 `IsClaimStale` 依据当前活跃认领标记的 `ts` 与 `claimTimeout` 判定：
   - 未过期：立即返回 `ErrAlreadyClaimed`，不改动任何标签。
   - 已过期（或处于 `status::in-progress` 却无活跃认领标记）：写入指向该过期 `workerID`（或 `orphan`）的 `reason=stale-reclaim` 释放标记后再进入仲裁。
3. 写入本成员的认领标记，并将状态切换为 `status::in-progress`（若原本已是 `status::in-progress` 则保持不变）。
4. 重读 Issue 评论时间线，运行 `ArbitrateClaimWinner`（在最近一次恢复锚点之后，忽略超时及被同阶段 `target` 释放标记关闭的认领，选出**最早的未过期、未释放**同阶段认领）：
   - 胜出者的 `worker` 等于当前 `workerID`：认领成功。
   - 否则：写入指向自身的 `reason=claim-lost` 释放标记，返回 `ErrClaimLost`，**不改动 `status::in-progress`**（防止落败方破坏胜出者的状态）。

**`ReleaseTask(ctx, cfg, issueNum, taskLabel, workerID, reason, revertToTodo)`**：核验当前 `workerID` 是否仍为活跃胜出者，写入指向自身的释放标记（`target=<workerID>`）；仅当仍是活跃胜出者且 `revertToTodo == true` 时，才将 `status::in-progress` 退回 `status::todo`（晚醒的过期旧成员绝不回退新胜出者的状态）。

### 硬门禁、事实一致性与线上返工计数

- **事实一致性（`CheckFactConsistency`）**：
  - `task::design`：要求 `OpenPRCount == 0`。
  - `task::implement`：要求 Issue YAML 契约合法、`OpenPRCount <= 1`；若已有打开 PR，PR 契约须合法。
  - `task::verify`（非 `status::done`）：要求 Issue 与 PR 契约均合法、`OpenPRCount == 1` 且 PR 非 Draft；存在代码冲突、CI 失败或当前 `HEAD` 收到 `REQUEST_CHANGES` 时打回 `task::implement` + `status::todo`（达到 `reworkLimit` 则置为 `status::block`）。
  - `task::verify` + `status::done`：要求 Issue 已关闭、`OpenPRCount == 0`。
  - 事实与状态不符时，保留当前 `task::*`，调用 `BlockIssue` 写明原因并置为 `status::block`。
- **范围边界校验（`CheckPRScope`）**：比对 PR 修改文件与 Issue YAML 契约归一化后的 `scope` 路径，存在越界改动时拒绝放行。
- **线上返工计数（`CountReworkRoundsSinceRecovery`）**：仅统计 PR 审查时间线上最近一次恢复锚点（`andon:unblock`）之后的 `REQUEST_CHANGES` 次数；达到 `reworkLimit` 触发 `BlockIssue`。
- **合并硬门禁**：`andon pr close` 要求目标分支匹配 `pr.targetBranch`、PR 契约合法、无合并冲突、CI 全绿，且最新 `HEAD` 已获 `APPROVE`。
- **实时查询与重试**：`source/github` 使用复用的 HTTP/2 GraphQL/REST 客户端（及 `gh` 回退），只读请求遇瞬态网络错误最多自动重试 2 次。

## 显式 `ANDON_ROLE` Hook 护栏（`source/hook`）

`andon hook pre-tool-use` 保持完全无状态，兼容 Antigravity 与 Claude Code 报文；不含 `gh` / `andon` / `git` 的命令走零 I/O 快路径，畸形输入 fail-open（`exit 0`）。

- **显式角色解析**：仅由 `ANDON_ROLE`（去空白转小写）决定，配合可选 `ANDON_ISSUE` 绑定目标单号：
  - `design` → `RoleDesign`：对仓库文件与 Git 分支严格只读；允许 `andon issue update` 与将绑定 Issue 置为 `status::block`，禁止 `andon pr create` 与 `gh pr review`。
  - `implement` → `RoleImplement`：允许在隔离工作区内改代码与执行 `andon pr create`；禁止 `gh pr review` 与 `andon pr close` / 合并。
  - `verify` / `verify-readonly` → `RoleVerifyReadonly`：对仓库文件与 Git 分支严格只读；允许 `gh pr review` 与门禁通过后的 `andon pr close`，禁止 `andon pr create`。
  - `verify-isolated` → `RoleVerifyIsolated`：允许在隔离工作区内执行定向验证，禁止 `andon pr create`。
  - 未设置或为空 → `RoleOperator`（人类交互会话：保留完整读写与管理权限，仍拦截裸 `gh` 绕过并在 `andon pr close --force` 时要求二次确认）。
  - 未知非空值 → fail-closed 降级为最小权限 `RoleVerifyReadonly`。
- **防绕过规则**：拦截裸 `gh issue create`、修改正文或变更 `task::*` / `status::*`（及历史 `claim::*` / `stage::*`）标签的裸 `gh issue edit`、裸 `gh pr create`（豁免项除外）与裸 `gh pr merge`。

## 结构即是设计：`andon design check`（`source/design`）

```text
andon design check [--file design/architecture.yaml] [--json]
```

- **设计定位**：以文件系统目录结构作为语言无关的架构载体，通过 CLI 硬校验锁死 `design/architecture.yaml` 与仓库真实目录结构的一致性，避免静态架构文档随迭代漂移。
- **精简 Schema（模块目录级，不要求逐文件登记）**：
  - `roots`：受管源码根目录列表（如 `["source"]` 或 `["src"]`）
  - `ignore`：可选忽略目录/路径模式（默认忽略 `.git`、隐藏目录与常见构建/依赖缓存）
  - `layers`：有序分层定义（`id`、`name`、`summary`）
  - `modules`：模块清单（`id`、`path`、`layer`、`summary`、`depends_on`、可选 `key_files`）
- **三项离线确定性检查**（毫秒级执行，零外部依赖）：
  1. **YAML 合法与引用闭合**：`KnownFields(true)` 严格解析；无重复模块 `id`/`path`、`layer` 与 `depends_on` 引用的标识均存在、不存在路径逃逸（`..`）。
  2. **声明存在性**：每个模块的 `path` 及可选 `key_files` 在仓库中真实存在，不存在已删除但未清理的过时声明。
  3. **目录覆盖完整性**：受管 `roots` 下的每个模块目录/顶层文件都必须归属于某个已声明模块，拦截未更新设计就私自新增的游离目录或包。
- **触发与护栏边界**：
  - 支持直接运行 `andon design check`（可用于本地 Git pre-commit、CI 门禁），并在仓库存在 `design/architecture.yaml` 时自动作为 `andon pr create` 的前置校验。
  - **严格保持语言无关**：不解析任何语言的源码 AST 或 `import` 语句，也不内置 HTML/SVG 拓扑渲染；具体语言的跨层 `import` 检查由各仓库自身工具与 `andon-verify` 承担。

## 团队分发、执行与 Skill 注入（`source/loop`）

```text
andon auto [--interval 30s] [--claim-timeout 30m] [--paused]
andon loop <design|implement|verify> [--once] [--interval 30s] [--claim-timeout 30m] [--dry-run]
```

### 1. 分发触发与团队花名册（`source/loop/team.go`）
- `andon auto` 启动时按 `andon.yaml` 的 `loops.<role>.count`（缺省各 `1`）初始化内存花名册，每个成员分配唯一 `workerID`（如 `design-1`、`implement-1`、`implement-2`、`verify-1`）并维护环形实时日志缓冲。
- **触发机制**：主循环按 `interval` 定时轮询 GitHub，同时支持手动唤醒（TUI 按 `r` 或外部触发信号）立即执行一轮扫描与分发；同进程内按 Issue 编号做内存互斥，避免同一本地团队的两个成员竞争同一任务。
- **成员生命周期控制**：
  - `AddAgent(role, overrideRuntime)`：动态新增成员并设为 `idle`，下一轮扫描即参与认领。
  - `PauseAgent(workerID)` / `ResumeAgent(workerID)`：温和暂停——若正在 `working`，允许手头任务自然完成并交接，完成后进入 `paused` 不再领新活；恢复后回到 `idle`。
  - `DismissAgent(workerID)`：立刻取消该成员的执行 `context`，终止子进程，在独立清理超时上下文中调用 `ReleaseTask(..., "canceled", true)` 将任务安全退回 `status::todo`（绝不置为 `status::block`），随后从花名册移除。
  - `PauseAll()` / `ResumeAll()`：一键暂停或恢复全部成员接新活。

### 2. 启动执行与上下文注入（`source/loop/runner.go`, `prompt.go`, `worktree.go`）
认领成功后，按角色准备执行环境并拉起外部 Agent CLI（`agy` / `codex` / `claude`）：
1. **环境变量注入**：注入 `ANDON_ROLE=<role>`、`ANDON_ISSUE=<#>`、`ANDON_WORKER_ID=<workerID>`，使 `PreToolUse` Hook 自动生效。
2. **Skill 注入**：通过 `shared.ReadRoleSkill(repoRoot, role)` 读取项目或内置的 `andon-<role>/SKILL.md`，拼入本次任务提示词。
3. **任务上下文注入**：拼入目标 Issue 编号、标题、正文与 YAML 契约；返工或 Verify 时一并注入关联 PR 编号、分支、`HEAD` OID、最新 CI 状态及上一轮 `REQUEST_CHANGES` 意见，减少 Agent 重复查询。
4. **隔离工作区**：
   - `design` 与 `verify`（只读模式）：在主仓只读运行（受 `RoleDesign` / `RoleVerifyReadonly` Hook 保护）。
   - `implement`：自动准备按 Issue 隔离的 Git worktree（复用 `andon worktree setup` 的 CoW 依赖克隆），避免多 `implement` 并发互相覆盖工作树。
5. **流式日志采集**：将外部 CLI 的 stdout/stderr 流式写入该成员的内存环形日志缓冲，实时推送到 TUI Agent 视角。
6. **执行后核验与交接**：
   - 进程退出后先校验当前 `workerID` 是否仍是该任务的活跃胜出者（防止超时晚醒覆盖新赢家）。
   - 重读 GitHub 线上事实并执行 `CheckFactConsistency` 与 `CountReworkRoundsSinceRecovery`：
     - `design`：已推进到 `task::implement + status::todo` 或 `task::design + status::done` → 写入 `done` 释放标记；未产生变化 → 置为 `status::block`。
     - `implement`：已推进到 `task::verify + status::todo`，或关联非 Draft PR 已新建 / `HeadRefOID` 已推进 / 从 Draft 转为 Ready → 推进至 `task::verify + status::todo` 并写释放标记；无产出 → 置为 `status::block`。
     - `verify`：已合并关单为 `task::verify + status::done` → 结束；CI 仍 `PENDING` 且 `HEAD` 已 `APPROVE` → 退回 `task::verify + status::todo`；出现冲突、CI 失败或当前 `HEAD` 收到 `REQUEST_CHANGES` → 未超 `reworkLimit` 退回 `task::implement + status::todo`，否则置为 `status::block`。
   - `andon loop <role>` 复用同一个 `Runner`，以单成员无界面模式运行。

## 三视角 TUI（`source/ui/tui`）

```text
andon auto               # 启动团队控制器 + 三视角 TUI（Tasks | Agents | Design）
andon board              # 纯只读 TUI（Tasks | Design，不拉起本地 Agent）
andon status [--json] [--tui]
```

- **顶部 Tab 栏**：统一在顶部展示切换页签，支持 `Tab` / `Shift+Tab` 或数字键 `1` / `2` / `3` 切换；右侧状态栏显示仓库、分支、在线活跃任务数与本地团队摘要（`Working / Idle / Paused`）。`andon board` 模式不显示 `Agents` 页签。
- **Tab 1：Tasks（任务视角）**
  - 按 `status` 展示 4 列：`Todo`（`status::todo`）、`In Progress`（`status::in-progress`）、`Block`（`status::block`）、`Done`（`status::done`）。
  - 卡片显示：Issue 编号与标题、`task` 阶段徽标（`design` / `implement` / `verify`）、当前执行者 `workerID`（超时高亮）、关联 PR/CI 摘要、在线返工轮次（`N / reworkLimit`）与阻塞原因。
  - 操作：导航、`r` 手动刷新、`Enter` 查看详情、对 `status::block` 一键解除（调用 `github.UnblockIssue` 恢复为 `status::todo`）、对 `task::design + status::done` 一键放行至 `task::implement + status::todo`、在 `andon auto` 模式下按热键跳转到正在执行该卡的 Agent 日志。
- **Tab 2：Agents（Agent 视角，仅 `andon auto`）**
  - 左栏为团队花名册（`workerID`、角色、`agent/model`、运行态 `idle / working #N / paused / stopping / error`、运行时长）；右栏为选中成员的实时日志流（支持滚动与跟随尾部）。
  - 团队管理热键：`a` 新增成员（选角色及可选 `agent/model`）、`p` 暂停/恢复选中成员、`x` 开除选中成员（带确认，中止进程并退回 `status::todo`）、`P` 全局暂停/恢复、`q` 优雅退出（中止并释放本地成员认领后退出）。
- **Tab 3：Design（设计视角，受校验 YAML 只读渲染）**
  - 直接消费 `source/design` 解析后的 `design/architecture.yaml` 与目录结构核对结果，**不分析源代码、不画连线图**。
  - 左/主区域按 YAML 声明的分层展示模块卡片，顶部显示结构核对状态（绿灯一致 / 红灯列出漂移或未声明路径），选中模块时高亮其声明的上游与下游模块；右栏展示该模块的职责说明、路径、`key_files` 与依赖明细。
  - 按 `r` 热重载 YAML 并重新执行毫秒级目录结构核对；若仓库不存在 `design/architecture.yaml`，展示简明引导提示，不作为强前置依赖。
- **解耦边界**：`source/ui/tui` 不直接导入 `source/loop`、`source/hook` 或 `os/exec`，只通过注入的 `SnapshotLoader`、`TaskActions`（`Unblock` / `PromoteDesign`）、`DesignLoader`（消费 `source/design`）和可选 `TeamController` 接口通信；`andon board` 不传入 `TeamController`，保持纯只读数据与架构查看能力。

## 统一配置与仓库治理

- **统一配置（`andon.yaml`）**：位于目标仓库根目录（子 worktree 通过 `git rev-parse --git-common-dir` 回退读取主仓配置，`hook` 内零子进程直接解析 `.git` 文件），开启 `KnownFields(true)` 严格校验：
  - `branches.{dev, prod}`
  - `reworkLimit`（默认 `3`）、`claimTimeout`（默认 `30m`）
  - `loops.{default, design, implement, verify}`：每项支持 `{agent, model, effort, timeout, interval, count}`（`count` 仅作用于角色项，缺省为 `1`，表示 `andon auto` 启动时该角色的默认成员数量；设为 `0` 表示启动时不自动拉起该角色）
  - `issue.{contract, exemptLabels}`、`pr.{targetBranch, contract, exemptLabels}`
  - 可选 `minVersion`、`worktree.cloneDirs`
- **内嵌资产与仓库治理（`source/workspace`）**：
  - `embed.go` 内嵌 `skills/andon-{design,implement,verify}/SKILL.md` 与 `examples/*`；`shared.ReadRoleSkill` 按 `ANDON_SKILL_DIR` → `<repoRoot>/.agents/skills/andon-<role>/SKILL.md` → 内嵌 `SkillsFS` 三级解析。
  - `andon init`（TTY 提供向导）、`andon setup`、`andon clear`、`andon doctor`、`andon worktree setup` 均保持本地无状态与项目级边界（不触碰 `~/.agents/skills/`）。
  - `andon update`、`deploy/install.sh` 与 `deploy/install.ps1` 优先通过 GitHub 网页 `302` 重定向解析最新版本（失败再回退带认证的 GitHub API），校验 `SHA256SUMS` 后原子替换单二进制。
- **语言无关边界**：Andon 核心不内置特定语言编译器、AST 解析器或 HTML 图形引擎，仅保留通用的 GitHub 数据规则、目录结构一致性校验（`andon design check`）与多角色自动运行能力。

## 远期演进：云端常驻与 Web 控制台（短期不做）

远期支持将 Andon 部署在常驻云主机上（如 `andon serve`），通过本地浏览器访问与管理，与当前三视角 TUI 共享同一套核心能力（`ui/tui` 与未来 `ui/web` 为并列的视图壳）：

- **远期增量范围**（本次不实现）：
  - `source/ui/web` + `source/cli/serve.go`：基于标准库 `net/http` + SSE 与单二进制内嵌静态页面，复刻 `Tasks` / `Agents` / `Design` 三视角，并放开更宽的 Diff、长日志搜索与架构图浏览。
  - **云端安全与访问**：默认监听 `127.0.0.1`（经 SSH 隧道 / Tailscale 访问），或配合单 Token 与 HTTPS 反代，不自建重型用户权限系统。
  - **多仓库托管**：单守护进程按 `repoID` 托管多个仓库的 `Team` 实例，仍不引入业务数据库（重启直接从 GitHub 重拉任务事实）。
  - **无界面凭证与隔离**：云主机支持 API Key / headless 凭证与容器或独立系统用户隔离。

### 短期需同步落位的基础设施（零过度设计，直接服务当前 TUI）

为保证远期新增 Web 层时核心包零返工，短期实现 `source/github`、`source/design`、`source/loop` 与 `source/ui/tui` 时落实以下 5 项低成本基础设施：

1. **纯数据契约（全量 `json` tag）**：Tasks 快照、Design 架构与核对结果、Team 成员状态与日志条目全部使用纯 Go 结构体输出，不混入任何 ANSI 颜色码、终端宽度排版或 Bubble Tea 类型（短期服务 TUI 与 CLI `--json`，远期直接作 HTTP/SSE 响应体）。
2. **动作与视图解耦**：所有状态变更与团队操作（`UnblockIssue`、`PromoteDesign`、`AddAgent`、`PauseAgent`、`ResumeAgent`、`DismissAgent`、`PauseAll`、`ResumeAll`、`TriggerPoll`）收敛在核心接口中，不把业务逻辑写进 TUI 按键处理；未来 Web API 直接复用同一批方法。
3. **带递增序号的环形日志与事件订阅**：`Team` 为每个成员维护固定容量、线程安全的环形日志缓冲（每条带单调递增 `seq`、时间戳与文本）及轻量 `Subscribe()` 订阅机制；短期支撑 TUI 切换成员不丢历史日志，远期直接对接 SSE/WebSocket 推送与断线按 `lastSeq` 补齐。
4. **全路径显式 `repoRoot` 注入**：`github`、`design`、`loop/Team`、`workspace` 全部显式传入 `repoRoot` / `*shared.Config`，不依赖进程全局当前工作目录（CWD）；短期保证测试并发隔离，远期可直接按多仓库实例化多个 `Team`。
5. **非阻塞触发唤醒与统一优雅停机**：`Team` 主循环暴露 `TriggerPoll()`（短期供 TUI 手动刷新，远期供 Webhook / Web 按钮零延迟唤醒）与 `Shutdown(ctx)`（有界释放全部本地成员认领退回 `status::todo`，短期供 TUI 退出，远期供云主机 `SIGTERM` 安全重启）。
