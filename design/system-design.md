# Andon 系统设计（System Design）

**Andon**（CLI 命令 `andon`）是一个纯 Go 实现、本地无状态的 GitHub Data 规则 CLI 与轻量角色 Loop 工具，仅依赖 `git` 与 `gh`。业务模型（`Loop -> Task (Skill) -> Data`）见 [business-model.md](business-model.md)。

Andon 在 GitHub（Issues、PRs、Reviews、Comments、CI）之上强制执行静态规则与角色护栏；Agent 执行、工作区隔离、重试和资源调度由外部 Runtime 与资源层负责。人类与 AI Loop 使用同一套命令和状态读写 GitHub 真源，本地不写入任何状态、缓存或锁文件。

## 目标架构与目录结构

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ Entry · 入口层 (source/main.go, source/cli)                                 │
│   薄 Cobra CLI 命令树与信号处理，绑定 Data 命令、Loop、只读看板与仓库治理   │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 装配与调用
                                     ▼
┌────────────────────────────────────┬────────────────────────────────────────┐
│ Loop · 单角色执行层 (source/loop)  │ View · 只读观察层 (source/ui/tui)      │
│   andon loop <role>                │   andon board / andon status --tui     │
│   查询 -> 认领 -> 注入 ANDON_ROLE  │   消费 github 快照渲染 5 列 Data 看板  │
│   调用外部 Runtime -> 核验并释放   │   提供 status::human 显式人工恢复入口  │
└──────────────────┬─────────────────┴──────────────────┬─────────────────────┘
                   │ 静态规则与认领协议                 │ 只读快照与恢复调用
                   ▼                                    ▼
┌─────────────────────────────────────────────────────────────────────────────┐
│ Core · 核心能力层 (source/{github,hook,workspace,shared})                   │
│   github:    单维度状态流转、Worker-ID 认领仲裁、过期回收、硬门禁、返工计数 │
│   hook:      基于显式 ANDON_ROLE 的无状态 PreToolUse 角色与防绕过护栏       │
│   workspace: init / setup / clear / doctor / update / skill / CoW worktree  │
│   shared:    严格 andon.yaml 解析、YAML 契约校验、gh/git 封装、Skill 查找   │
└────────────────────────────────────┬────────────────────────────────────────┘
                                     │ 实时查询 / 变更
                                     ▼
┌ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ┐
│ External · 唯一持久化真源与外部执行环境                                     │
│   GitHub (Issues / PRs / Reviews / Comments / CI) + 本地 Git + Agent Runtime│
└ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ┘
```

```text
Andon/
├── .github/workflows/      # ci.yml（go vet / 竞态测试 / 安装脚本检查 / 6 平台构建）/ release.yml（v*.*.* 静态发布）
├── design/                 # 设计文档（business-model.md / system-design.md）
├── source/                 # 纯 Go 实现（薄 CLI 入口 + 单向依赖包）
│   ├── main.go             # 最小入口（信号取消 -> cli.Execute）
│   ├── cli/                # Cobra 命令绑定（root / issue / pr / status / board / loop / hook / init / init_wizard / setup / clear / doctor / update / skill / worktree）
│   ├── loop/               # 薄单角色 Loop 执行器（andon loop <design|implement|verify>）
│   ├── ui/
│   │   └── tui/            # 独立纯只读 Bubble Tea Data 看板（andon board / andon status --tui）
│   ├── github/             # GitHub Data 规则层（HTTP/2 GraphQL & REST 客户端、状态流转、并发认领仲裁、过期回收、门禁、线上返工计数）
│   ├── hook/               # 基于显式 ANDON_ROLE 的无状态 PreToolUse 护栏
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

包依赖保持单向：`embed.go` → `shared` → `{github, hook, workspace}`；`{shared, github}` → `{loop, ui/tui}` → `cli` → `main`。`ui/tui` 禁止导入 `loop` 与 `hook`。

## GitHub Data 规则层（`source/github`）

### 状态与标签映射

| 业务概念 | GitHub 映射 |
| :--- | :--- |
| **`Task`** | 以 GitHub `IssueNumber` 为唯一标识，本地零落盘 |
| **`Issue`（唯一权威）** | GitHub Issue 正文 + 顶部 YAML 契约（`scope`、`invariants`、`non_goals`、`acceptance`）+ 标签 |
| **`PR`（交付产物）** | 关联的 GitHub Pull Request（正常打开数 `0..1`；`> 1` 升级 `status::human`） |
| **业务状态** | 单维度互斥标签：`status::design` / `status::implement` / `status::verify` / `status::done` / `status::human` |
| **认领归属** | 正交标签：`claim::design` / `claim::implement` / `claim::verify`（转入 `status::done`、`status::human` 或释放认领时清除） |

- **合法流转（`ValidateStatusTransition` / `TransitionStatus`）**：
  - `status::design` → `status::implement` | `status::human`
  - `status::implement` → `status::verify` | `status::human`
  - `status::verify` → `status::done` | `status::implement` | `status::human`
  - `status::human` → `status::design` | `status::implement`（仅经人工显式调用 `RecoverFromHuman`）
  - 既无 `status::*` 也无 `claim::*` 的普通 Issue 视为非受管对象忽略；状态标签缺失、重复或格式非法时升级至 `status::human`。
- **统一 CLI 状态变更**（人类与 AI Loop 走完全相同的命令与校验）：
  - `andon issue create`：无合法 YAML 契约初始化 `status::design`；已含合法契约默认初始化 `status::implement`（存在未合入前置任务时可显式保留在 `status::design`）。
  - `andon issue update`：在 `status::design` 补全合法 YAML 契约后默认推进至 `status::implement` 并清除 `claim::*`；若存在未合入前置任务，则保留在 `status::design` 待前置合并后再推进。
  - `andon issue recover <issue#> --to <status::design|status::implement>`：调用 `RecoverFromHuman`，写入结构化恢复锚点评论、清除 `claim::*` 并恢复目标状态。
  - `andon pr create`：校验 PR 契约与 `scope` 边界并打开非 Draft 关联 PR 后，推进至 `status::verify` 并清除 `claim::*`。
  - `andon pr close`：通过合并硬门禁后合并 PR、关闭 Issue、清除 `claim::*` 并置为 `status::done`。

### 并发认领仲裁与过期认领回收

GitHub 标签写入不是原子 CAS，仅检查 `claim::<role>` 无法区分并发竞争的同角色 Loop。认领协议基于 Issue 评论时间线上的结构化标记运行，不依赖任何本地状态：

- **认领标记**：`<!-- andon:claim role=<role> worker=<workerID> status=<status> ts=<RFC3339> -->`
- **释放/过期标记**：`<!-- andon:release role=<role> worker=<workerID> target=<targetWorkerID|orphan> reason=<done|error|claim-lost|stale-reclaim> ts=<RFC3339> -->`（作用域仅限于关闭其之前 `target` 对应的同角色认领，绝不全局清空其他 `workerID` 的新认领；普通释放 `done`/`error`/`claim-lost` 的 `target` 为自身 `workerID`，过期回收 `stale-reclaim` 的 `target` 为过期认领方或 `orphan`）
- **恢复锚点**：`RecoverFromHuman` 写入的结构化恢复评论，同时重置认领仲裁窗口与线上返工计数起点。

**`ClaimIssue(ctx, cfg, issueNum, role, workerID, expectedStatus, claimTimeout)`**：
1. 读取 Issue 标签与评论时间线，校验当前业务状态等于 `expectedStatus`。
2. 若已存在 `claim::*` 标签，调用 `IsClaimStale` 依据当前活跃认领标记的 `ts` 与 `claimTimeout` 判定：
   - 未过期：立即返回 `ErrAlreadyClaimed`，不改动任何标签。
   - 已过期（或存在孤儿 `claim::*` 标签却无活跃认领标记）：写入指向该过期认领方（或 `orphan`）的 `reason=stale-reclaim` 释放标记后再进入仲裁；若事实异常则直接升级 `status::human`。
3. 写入当前实例的认领标记，并附加 `claim::<role>` 标签。
4. 重新读取 Issue 评论时间线，运行 `ArbitrateClaimWinner`（在最近一次人工恢复锚点之后，忽略超时超过 `claimTimeout` 的认领以及被后续同角色 `target` 释放标记关闭的认领，选出**最早的未过期、未释放**同角色认领）：
   - 胜出者的 `worker` 等于当前 `workerID`：认领成功。
   - 否则：写入指向自身的 `reason=claim-lost` 释放标记以关闭本次落败认领，返回 `ErrClaimLost`，**且不移除 `claim::<role>` 标签**（避免落败方覆盖胜出者的活跃认领），跳过该任务。

**`ReleaseClaim(ctx, cfg, issueNum, role, workerID, reason)`**：先核验当前 `workerID` 是否仍为活跃胜出者，写入指向自身的释放标记（`target=<workerID>`）；仅当本实例仍是活跃胜出者时才移除 `claim::<role>`，若超时晚醒且已被新胜出者接管，则保留 `claim::<role>` 标签不被误删，且不改动业务状态。

### 硬门禁、事实一致性与线上返工计数

- **事实一致性（`CheckFactConsistency`）**：
  - `status::design`：要求 `OpenPRCount == 0`。
  - `status::implement`：要求 Issue YAML 契约合法、`OpenPRCount <= 1`；若已有打开 PR，PR 契约须合法。
  - `status::verify`：要求 Issue 与 PR 契约均合法、`OpenPRCount == 1` 且 PR 非 Draft；遇到代码冲突、CI 失败或当前 `HEAD` 被 `REQUEST_CHANGES` 时打回 `status::implement`（达到 `reworkLimit` 则升级 `status::human`）。
  - `status::done`：要求 Issue 已关闭、`OpenPRCount == 0` 且无 `claim::*` 标签。
  - 事实与状态不符时，统一调用 `EscalateToHuman` 写明原因、清除 `claim::*` 并置为 `status::human`。
- **范围边界校验（`CheckPRScope`）**：比对 PR 改动文件列表与 Issue YAML 契约中归一化后的 `scope` 路径，存在越界改动时拒绝放行。
- **线上返工计数（`CountReworkRoundsSinceRecovery`）**：仅统计 PR 审查时间线上位于最近一次人工恢复锚点之后的 `REQUEST_CHANGES` 轮次（无恢复锚点时统计全量时间线），零进程内计数器；达到 `reworkLimit` 触发 `EscalateToHuman`。
- **合并硬门禁**：`andon pr close` 要求目标分支匹配 `pr.targetBranch`、PR 契约合法、无合并冲突、CI 全绿，且当前最新 `HEAD` 已获 `APPROVE`。
- **实时查询与瞬态重试**：`source/github` 通过复用连接的 HTTP/2 GraphQL/REST 客户端（及 `gh` 回退）实时查询 GitHub，只读请求遇瞬态网络或 TLS 错误最多自动重试 2 次。

## 显式 `ANDON_ROLE` Hook 护栏（`source/hook`）

`andon hook pre-tool-use` 保持完全无状态，兼容 Antigravity 与 Claude Code 报文格式；命令不含 `gh` / `andon` / `git` 时走零 I/O 快路径，畸形输入 fail-open（`exit 0`）。

- **显式角色解析**：角色仅由环境变量 `ANDON_ROLE`（去空白转小写）决定，不读取会话日志文件，也不探测 `.git/HEAD`：
  - `design` → `RoleDesign`：对仓库文件与 Git 分支严格只读；允许 `andon issue update` 与升级 `status::human`，禁止 `andon pr create` 与 `gh pr review`。
  - `implement` → `RoleImplement`：允许在隔离工作区内修改代码与执行 `andon pr create`；禁止 `gh pr review` 与 `andon pr close` / 合并。
  - `verify` / `verify-readonly` → `RoleVerifyReadonly`：对仓库文件与 Git 分支严格只读；允许 `gh pr review` 与门禁通过后的 `andon pr close`，禁止 `andon pr create`。
  - `verify-isolated` → `RoleVerifyIsolated`：允许在隔离工作区内执行定向验证，禁止 `andon pr create`。
  - 未设置或为空 → `RoleOperator`（人类交互会话默认角色）。
  - 未知非空值 → fail-closed 降级为最小权限 `RoleVerifyReadonly`。
- **交互式 `RoleOperator` 权衡**：
  - 未设置 `ANDON_ROLE` 时解析为 `RoleOperator` 是有意为之的权衡：人类在本地交互式会话中保留完整的仓库读写与管理权限（`andon init` / `clear` / `update` / `skill` / `issue recover` 等），无需在日常操作中反复切换环境变量。
  - `RoleOperator` 仍受反绕过护栏约束：拦截裸 `gh issue create`、修改正文或变更 `status::*` / `claim::*` 标签的裸 `gh issue edit`、裸 `gh pr create`（豁免项除外）与裸 `gh pr merge`；执行 `andon pr close --force` 时返回 `force_ask` 要求二次确认。
  - 严格的文件只读与角色隔离护栏作用于由 `andon loop <role>` 或外部调度器显式注入 `ANDON_ROLE` 的无人值守角色 Loop。

## 轻量单角色 Loop 执行器（`source/loop`）

```text
andon loop <design|implement|verify> [--once] [--interval 30s] [--claim-timeout 30m] [--dry-run]
```

- 每个进程启动时生成唯一 `worker_id`（如 `<role>-<host>-<pid>-<rand>`），只处理单个角色，零内存任务状态表，零中心依赖图调度。
- 单轮执行步骤：
  1. 调用 `source/github` 查询目标状态（`status::design` / `status::implement` / `status::verify`）下未认领或认领已超 `claimTimeout` 的打开 Issue。
  2. 调用 `github.ClaimIssue` 认领 1 个 Issue；遇 `ErrAlreadyClaimed` 或 `ErrClaimLost` 时不修改标签并跳过至下一候选。
  3. 按 `andon.yaml` 的 `loops.<role>` 配置启动外部 Agent Runtime，并显式注入 `ANDON_ROLE=<role>`，由 Runtime 加载对应 Skill 执行。
  4. Runtime 结束后重读 GitHub 线上事实，执行 `CheckFactConsistency` 与 `CountReworkRoundsSinceRecovery` 核验产出；产出缺失、事实不符或返工超限时调用 `EscalateToHuman`（同步清除 `claim::*`），其余情况通过 `ReleaseClaim` 释放认领。
- 需要同角色并发处理时，直接由宿主或资源层启动多个 `andon loop <role>` 实例，由 `Data` 层的 `worker_id` 认领协议保证并发互斥。

## 独立只读 Data 看板（`source/ui/tui`）

```text
andon board
andon status [--json] [--tui]
```

- **纯数据快照视图**：`source/ui/tui` 直接通过 `source/github` 拉取线上快照，按五列展示单维度业务状态：`Design`（`status::design`）、`Implement`（`status::implement`）、`Verify`（`status::verify`）、`Human`（`status::human`）、`Done`（`status::done`）。
- **卡片与详情信息**：卡片显示 Issue 编号、标题、当前 `claim::<role>` 归属（超时认领高亮提示）、关联 PR 与 CI 摘要、线上返工轮次（`N / reworkLimit`）；详情弹窗展示 `status::human` 最新升级原因、PR/CI 门禁摘要与 Issue 链接。
- **操作边界**：支持列/卡片导航、手动刷新（`r`）、查看详情（`Enter`）和退出（`q`），仅在 `status::human` 卡片上提供显式人工恢复动作（选择目标状态 `status::design` 或 `status::implement`），直接调用 `github.RecoverFromHuman` 并刷新快照，与 `andon issue recover` 共享完全相同的 `Data` 规则。看板不启动子进程，不持有业务状态。

## 统一配置、仓库治理与核心边界

- **统一配置（`andon.yaml`）**：位于目标仓库根目录（子 worktree 通过 `git rev-parse --git-common-dir` 回退读取主仓配置，`hook` 内零子进程直接解析 `.git` 文件），开启 `KnownFields(true)` 严格校验。核心字段：`branches.{dev, prod}`、`reworkLimit`、`claimTimeout`、`loops.{default, design, implement, verify}`（每项支持 `{agent, model, effort, timeout, interval}`）、`issue.{contract, exemptLabels}`、`pr.{targetBranch, contract, exemptLabels}`，以及可选 `minVersion` 和 `worktree.cloneDirs`。
- **单二进制内嵌资产与仓库治理（`source/workspace`）**：
  - `embed.go` 内嵌 `skills/andon-{design,implement,verify}/SKILL.md` 与 `examples/*`。`shared.ReadRoleSkill` 按三级顺序解析：`ANDON_SKILL_DIR`（严格模式、不回退）→ `<repoRoot>/.agents/skills/andon-<role>/SKILL.md` → 内嵌 `SkillsFS`。
  - `andon init`（TTY 下提供交互式向导）先做冲突预检，再写入 `andon.yaml`、托管 `# >>> andon >>>` 忽略规则、fail-open `.agents/hooks.json` 与 3 个白名单技能目录（不触碰 `~/.agents/skills/` 或其他自定义技能）；`andon clear` 对称清理托管项；`andon doctor [--json]` 严格只读诊断。
  - `andon worktree setup` 通过 `git worktree list --porcelain`（经 `EvalSymlinks` 归一化）定位主仓并执行原子 CoW 克隆（macOS `cp -Rc` / Linux `cp -a --reflink=always`），失败自动清理 `.andon-tmp.*` 且不使用符号链接。
  - `release.yml` 交叉编译 6 个 `CGO_ENABLED=0` 平台产物并生成 `SHA256SUMS`；`deploy/install.sh`、`deploy/install.ps1` 与 `andon update` 均先校验 `SHA256SUMS` 再原子替换单二进制。
- **语言无关边界**：Andon 核心保持语言无关，只承担 GitHub `Data` 规则、角色护栏与轻量 Loop 能力；Go 专属的 AST 架构检查与 HTML 图渲染（`source/design`）从 Andon 核心剥离，由各仓库自身的 CI 或专用 Skill 按需承担。
