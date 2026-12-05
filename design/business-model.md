# Andon 业务模型设计（Business Model）

> 本文档定义 Andon 工程流水线的核心业务模型：**`Pipeline`**、**`Task`**、**`Stage`** 及其各自的状态机与流转关系。
> 配套四层系统架构设计见 [system-design.md](system-design.md)。

---

## 1. 为什么要先定义业务模型

在早期的实现中，运行时管理暴露出三个结构性问题：
1. **阶段与状态混杂**：同一个 `Stage` 枚举同时承载了工位（`implement` / `review` / `fix` / `close`）、等待态（`wait-ci` / `draft`）与异常态（`blocked` / `invalid`），导致任务处于等待或阻塞时丢失所属阶段语义。
2. **单任务状态分散**：同一个 Issue 的运行时状态分散在 `snapshot`、`active`、`history`、`retries`、`fixAttempts`、`logsByIssue`、`doneItems` 等多个并行容器中，状态变更极易遗漏同步，产生幽灵状态。
3. **流转逻辑隐式拼装**：调度器、TUI 看板、macOS 菜单栏各自拼装判断“任务是否可派发 / 运行中 / 受阻”，缺乏单一权威视图。

为此，Andon 将整个领域收敛为 **三个正交的一等概念**，每个概念拥有各自独立、极简的状态机：

> **`Task` 沿着 `Pipeline` 编排的 `Stage` 逐关推进；`Pipeline` 管产线启停与阶段组合，`Task` 表达宏观交付状态，`Stage` 管理具体工位的微观状态与执行。**

### 无状态原则边界
- **外部真源（持久化态）**：GitHub Issues / PRs / Reviews / CI Checks + 本地 Git 是唯一持久化真源；绝不向 `.git/` 或本地目录写入状态文件、缓存或锁文件。
- **进程运行态（叠加层）**：`Pipeline` 开关态与每个 `Task` 的 `Running` 句柄、瞬态重试、跨轮次 `FixAttempts` 计数、失败熔断记录及本进程已完成（`Done`）快照仅存在于当前进程内存；进程随时终止重启后，100% 从 GitHub 实时重建外部状态。

---

## 2. 核心概念总览

| 概念 | 职责定位 | 状态集合 | 关注视角 |
| :--- | :--- | :--- | :--- |
| **`Pipeline`**（产线） | 管理启用的 `Stage` 组合，控制整条产线启停与调度节奏 | `Off` / `Pause` / `On` | 产线控制面 |
| **`Task`**（任务） | 对应一个 GitHub Issue（及关联 PR），表达需求整体进度 | `New` / `Ready` / `InProgress` / `Blocked` / `Done` | 宏观交付与看板 |
| **`Stage`**（阶段/工位） | 流水线中的独立推进工位（`implement` / `review` / `fix` / `close`） | `Pending` / `Ready` / `Waiting` / `Running` / `Passed` / `Failed` | 微观执行与调度 |

---

## 3. 概念一：`Pipeline`（产线 / 流水线）

`Pipeline` 代表当前仓库的一条自动交付产线，由 `andon.yaml` 配置决定其启用的内置 `Stage` 集合与运行参数（并发度、轮询周期、看门狗超时、最大审查/修复轮次等）。

> **拓扑不变量**：阶段间的流转拓扑（`implement -> review <-> fix -> close`）由 GitHub 外部事实唯一决定，不支持任意重排顺序；`auto.pipeline` 仅控制哪些内置工位允许自动派发（未包含的工位在轮到时停留在 `Waiting`）。当 `auto.pipeline` 与 `auto.close` / `--close` 同时存在时，CLI `--close=false` 优先级最高，配置文件内两者取交集（均开启时才自动执行 `close`）。

### 3.1 `PipelineState`（产线状态）

| 状态 | 含义 | 派发新 Stage | 运行中 Stage 的处理 |
| :--- | :--- | :--- | :--- |
| **`Off`** | 安全停机态（默认上电状态） | ❌ 禁止 | 立即优雅中止所有 `Running` 工位 |
| **`Pause`** | 暂停进料、排空在制品 | ❌ 禁止 | 允许已 `Running` 的工位自然执行完毕 |
| **`On`** | 产线运行态 | ✅ 按优先级与并发上限派发 | 持续监控、轮询与推进 |

### 3.2 状态流转与控制约束

```text
          SwitchOn (需位于 branches.dev)
  ┌──────────────────────────────────────────┐
  │                                          ▼
[Off] ◀─────────── SwitchOff ────────────── [On]
  ▲                                         │  ▲
  │               SwitchOff                 │  │ SwitchOn
  └────────────── [Pause] ◀── SwitchPause ──┘  │
                     └─────────────────────────┘
```

- **幂等控制指令**：外部控制统一使用 `SetPipelineState(Off | Pause | On)`，避免多 UI（TUI / Menubar）并发点击时的 `Toggle` 竞态。
- **Fail-Safe 默认值**：除显式指定 `--start` 外，产线启动默认处于 `Off`。
- **熔断重置规则**：从 `Off` 切换到 `On` 时，清空本进程内因执行失败或返工超限产生的临时熔断标记与 `FixAttempts` 计数，允许操作者修复环境后重新派发。

---

## 4. 概念二：`Task`（任务）

`Task` 是以 GitHub `IssueNumber` 为主键的唯一聚合根，消灭原本分散在多个 map 中的碎片状态。

### 4.1 `TaskState`（宏观任务状态）

| 状态 | 含义 | 典型场景 |
| :--- | :--- | :--- |
| **`New`** | 新建 / 未就绪 | 无关联 PR 且 Issue 尚未满足 YAML 契约要求，暂不可进入流水线 |
| **`Ready`** | 就绪 | 无关联 PR、Issue 契约合法，等待首个 `Stage`（`implement`）启动 |
| **`InProgress`** | 进行中 | 已进入 `Pipeline`，正在某个 `Stage` 上推进或流转（含 `implement(Running)` 及已有合法关联 PR 在 `review` / `fix` / `close` 间流转） |
| **`Blocked`** | 受阻 / 安灯 | 拉响安灯绳，需要人工介入（`andon:blocked`、多 PR 冲突、已有 PR 但 Issue/PR 契约非法、超过最大审查/修复轮次、当前 `Stage` 失败熔断） |
| **`Done`** | 已完成 | PR 已合并、Issue 已关闭 |

### 4.2 数据结构（概念模型）

```go
type Task struct {
    // 1. 外部身份与交付物（来自 GitHub，每次 Scan 刷新）
    IssueNumber  int
    Title        string
    URL          string
    Scope        []string
    PR           *PRRef       // nil 表示尚未创建关联 PR
    Signature    string       // 外部事实全量指纹（含 IssueBodyHash/Labels/PR#/HeadOID/IsDraft/PRContractOK/ReviewRounds/Approved/CIState），用于外部变更自动解锁熔断

    // 2. 宏观状态（由外部事实 + 当前 StageStatus 唯一推导）
    State        TaskState    // New | Ready | InProgress | Blocked | Done
    Reason       string       // 面向人类的简洁说明

    // 3. 微观当前工位状态与进程运行态（重启归零）
    CurrentStage StageID      // implement | review | fix | close
    StageStatus  StageStatus  // Pending | Ready | Waiting | Running | Passed | Failed
    FixAttempts  int          // 进程内跨 fix -> review(Waiting CI) -> fix 累计修复次数（弥补 ReviewRounds 不统计纯 CI 失败/冲突返工的盲区）
    StageDetail  StageDetail  // 阶段专有上下文（ConflictWith、ReviewRounds、CI摘要、LastLogLine/LogSeq/WIP/错误等）
}
```

### 4.3 `TaskState` 的向上推导规则（单一真相）

`Task.State` 不需要手工分散维护，由外部事实与当前 `StageStatus` 按以下确定性优先级唯一推导：

1. Issue 已关闭，或 `close` 阶段为 `Passed` → **`Done`**
2. 存在外部安灯阻断——Issue 带有 `andon:blocked` 标签、关联多个打开 PR、或 **已有打开 PR（`PR != nil`）但 Issue/PR YAML 契约不合法**——或当前 `StageStatus == Failed` → **`Blocked`**
   - *上下文保留与防误派约束*：即使命中 `andon:blocked` 或 PR 契约损坏，只要存在唯一关联 PR，`Scan` 仍须关联该 PR 并推导所属 `CurrentStage`（保留工位与 PR 链接语义），同时将 `StageStatus` 置为 `Failed`（不可派发），绝不允许留作 `Ready`。
3. 无关联 PR（`PR == nil`）且 Issue YAML 契约不合法 → **`New`**（此时 `CurrentStage = implement`，`StageStatus = Pending`）
4. 无关联 PR（`PR == nil`）、Issue 契约合法，且 `implement` 阶段尚未进入 `Running` → **`Ready`**
5. 其余所有情况（正在执行 `implement`，或已有唯一合法关联 PR 在 `review` / `fix` / `close` 间处于 `Ready` / `Waiting` / `Running`）→ **`InProgress`**

### 4.4 `Done` 任务的内存保留规则

GitHub `Scan` 仅查询 `open` 状态的 Issues 与 PRs；本进程内经 `close` 收口进入 `Done` 的 `Task` 会保留在 `Controller` 的 `tasks` 映射中供看板展示，直至操作者执行 `CLEAR`；若后续 `Scan` 检测到该 Issue 在 GitHub 被重新打开（`OPEN`），则立即以最新外部事实覆盖恢复。

### 4.5 标准视图投影规则（`Task` 纯函数方法）

由于宏观看板为 4 列（`Issue` | `Implement` | `Review` | `Merged`），而 `Task.State` 为 5 态（其中 `InProgress` 横跨实现与审查两列，`Blocked` 无独立列），由 `pipeline.Task` 提供确定性纯函数投影（如 `BoardColumn()`），确保 TUI 与 Menubar 零业务拼装：

- **`Merged` 列**：`Task.State == Done`
- **`Issue` 列**：`PR == nil && StageStatus != Running`（含 `New`、`Ready`，以及尚未建出 PR 即 `Blocked` 的 `implement` 任务）
- **`Implement` 列**：`implement` 处于 `Running`；或已有 PR 且处于提交侧推进/前置等待（`CurrentStage == fix`，或 `CurrentStage == review` 但因 Draft PR / CI pending 处于 `Waiting`）；或多 PR 冲突受阻
- **`Review` 列**：已有非 Draft PR 且进入审查/合并闭环（`CurrentStage == review` 且非 Draft/CI-pending 的 `Ready` / `Running` / `Failed`，或 `CurrentStage == close` 的各状态）
- **Menubar 汇总指标**：`Todo` 统计 `Task.State == Ready`（`New` 草稿不触发安灯告警）；`In Review` 统计非 `Blocked` 且投影在 `Review` 列的任务；`Blocked` 精确统计 `Task.State == Blocked`；`Active` 精确统计 `StageStatus == Running`。

---

## 5. 概念三：`Stage`（阶段 / 工位）

`Stage` 是 `Pipeline` 内的最小可组合执行单元。内置 4 个标准工位，按 `andon.yaml` 的 `auto.pipeline` 决定是否启用。

### 5.1 通用 `StageStatus`（阶段状态）

| 状态 | 含义 | 可否被调度派发 |
| :--- | :--- | :--- |
| **`Pending`** | 前置阶段未完成，尚未轮到本阶段 | ❌ |
| **`Ready`** | 轮到本阶段且前置条件满足、无资源冲突 | ✅ 可派发 |
| **`Waiting`** | 轮到本阶段，但需等待特定条件满足（原因由各 Stage 自行定义） | ❌ 等待解除 |
| **`Running`** | 正在执行（包含运行中、瞬态启动重试、以及退出后等待一次 GitHub `Scan` 验证推进的短暂确认期） | ❌ 占用执行槽 |
| **`Passed`** | 本阶段已完成且外部事实已确认推进，移交下一阶段 | ❌ 已交棒 |
| **`Failed`** | 本阶段执行失败、看门狗超时、达到最大轮次或无进展熔断 | ❌ 触发 Task 进入 `Blocked` |

> **极简说明**：瞬态启动重试（`Retrying`）与执行完等 GitHub 刷新确认（`Verifying`）属于 `Running` 内部的细分动作（记录在 `StageDetail.Run` 中用于观测日志和防重派），不额外膨胀为顶层状态。

### 5.2 各内置 `Stage` 规格与专有状态

| Stage | 优先级 | 写代码分支 / Scope 互斥 | 入口条件 | 专属 `Waiting` 原因 | 成功产出 (`Passed`) | 失败 / 熔断 (`Failed`) |
| :--- | :---: | :---: | :--- | :--- | :--- | :--- |
| **`implement`** | 4（最低） | 是 | 契约合法且无关联 PR | 与任何已有打开 PR 或在跑写任务发生 **scope 冲突**；或未在 `pipeline` 中启用 | 创建关联 PR（且通过可选 `verifyCmd`）→ 交棒 `review` | 执行报错 / 看门狗超时 / `verifyCmd` 失败 / 退出后仍无关联 PR |
| **`review`** | 2 | 否（只读） | 存在 1 个合法关联 PR，无冲突/CI 失败/待修 `REQUEST_CHANGES` | **Draft PR**；**CI 运行中（pending）**；或未在 `pipeline` 中启用 | HEAD 绑定 `APPROVE` + 绿 CI → 交棒 `close`；若审出绑定当前 HEAD 的 `REQUEST_CHANGES` → 转入 `fix` | 执行报错 / 超时 / 退出后未产生绑定当前 HEAD 的审查结论 |
| **`fix`** | 3 | 是 | PR 存在合并冲突、CI 失败或当前 HEAD 有 `REQUEST_CHANGES`，且未超最大轮次 | 与其他在跑写任务发生 **scope 冲突**；或未在 `pipeline` 中启用 | 推送新 commit（`HeadOID` 变化且通过可选 `verifyCmd`）→ 回到 `review` | 达到最大轮次（`ReviewRounds >= maxRounds` 或 `FixAttempts >= maxRounds`）/ 执行报错 / 超时 / `verifyCmd` 失败 / 退出后 `HeadOID` 未变化 |
| **`close`** | 1（最高） | 否（清理 worktree 并调 API 合并） | HEAD 绑定 `APPROVE` + 绿 CI + 无合并冲突 | 未启用自动关闭（`--close=false`、`auto.close: false` 或 `pipeline` 未包含 `close`） | 合并 PR 并关闭 Issue → `Task` 进入 `Done` | 合并门禁失败 / `verifyCmd` 失败 / 超时 / 冲突 |

> **Scope 互斥锁不变量**：
> 1. **打开 PR 强锁**：任何存在未关闭关联 PR（`PR != nil`）的 `Task`——**无论其处于 `InProgress`、`Waiting`（含 Draft / CI pending / 工位未启用）还是 `Blocked`（含 `Failed` 熔断、`andon:blocked`、超最大轮次、PR 契约损坏）**——均持续锁定其 `Scope`，阻止与之路径重叠的下游 `implement` 工位进入 `Ready`，直至该 PR 合并或关闭。
> 2. **写工位并发互斥**：同一时刻任意两个处于 `Running` 的写工位（`implement` / `fix`）之间 `Scope` 严禁重叠。

### 5.3 阶段流转拓扑

```text
                    ┌──────────────────────────────────────────┐
                    ▼                                          │
[implement] ──(创建 PR)──▶ [review] ──(APPROVE + 绿 CI)──▶ [close] ──▶ Task(Done)
                             │  ▲
     (CI失败 / 冲突 /         │  │  (推新 commit, HeadOID 变化)
      REQUEST_CHANGES)       ▼  │
                           [fix]
                             │
                             └──(超最大轮次 / 失败 / 无进展)──▶ Failed ──▶ Task(Blocked)
```

---

## 6. 三概念协同流转示例

以单个需求 Issue `#42` 完整走完流水线为例（假设 `Pipeline == On`）：

| 时刻 / 事件 | `Task.State` | `CurrentStage` | `StageStatus` | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| 1. 刚创建，缺少必填 YAML 字段 | `New` | `implement` | `Pending` | 契约不合法，不入队 |
| 2. 补齐契约，与 `#40` scope 重叠 | `Ready` | `implement` | `Waiting` | `ConflictWith: #40` |
| 3. `#40` 合并释放 scope | `Ready` | `implement` | `Ready` | 可立即派发 |
| 4. 调度器派发 Worker | `InProgress` | `implement` | `Running` | 占用 1 个并发槽，写隔离 worktree |
| 5. 创建 PR `#51`，CI 开始跑 | `InProgress` | `review` | `Waiting` | `implement` 已 `Passed`；等 CI 收敛 |
| 6. CI 全绿，派发独立审查 | `InProgress` | `review` | `Running` | 只读审查 PR `#51` |
| 7. 审查返回 `REQUEST_CHANGES` | `InProgress` | `fix` | `Ready` | `round 1/3`，等待派发修复 |
| 8. `fix` 超时失败 | `Blocked` | `fix` | `Failed` | 拉响安灯绳，保留 WIP 与日志 |
| 9. 人工介入推送修复，或 `Off → On` 重试后推送新 commit | `InProgress` | `review` | `Waiting` | `Signature` 变化，熔断自动解除，重新过 CI + 复审 |
| 10. 复审 `APPROVE` + 绿 CI | `InProgress` | `close` | `Ready` → `Running` | 最高优先级清理收口 |
| 11. PR 合并、Issue 关闭 | `Done` | `close` | `Passed` | 任务终结 |

### 防死循环与自动恢复机制
- **工位专属产出校验（Deliverable Verification）**：每个 `Stage` 启动前记录起始外部锚点（如 `PR#`、`HeadOID`、当前 HEAD 审查状态）；Worker 退出码为 0 后立刻触发一次 GitHub `Scan`，严格按 5.2 节“成功产出”规则校验该工位是否真实推进了外部交付物（例如 `implement` 必须产出关联 PR、`fix` 必须推进 `HeadOID`、`review` 必须产出绑定当前 `HeadOID` 的 `APPROVE` 或 `REQUEST_CHANGES`）。若未达成有效推进（Agent 空跑），立即判定将该 `Stage` 置为 `Failed`（熔断，触发 `Task = Blocked`）。
- **双维度返工熔断（`ReviewRounds` + `FixAttempts`）**：除统计 GitHub `REQUEST_CHANGES` 轮次（`ReviewRounds`）外，`Task` 在进程内累计 `FixAttempts`，防止纯 CI 失败或合并冲突在 `fix -> review(Waiting CI) -> fix` 间无限乒乓消耗 Token；当任务进入 `close`、人工在外部更新 `HeadOID`、执行 `CLEAR` 或 `Off -> On` 时自动归零 `FixAttempts`。
- **外部变更自动解锁（`Signature`）**：若任务处于进程内 `Failed` 熔断或瞬态重试退避状态，只要后续 `Scan` 发现其全量外部事实指纹 `Signature`（涵盖 Issue 正文摘要、标签、PR 号、`HeadOID`、Draft 状态、契约合法性、审查轮次与结论、CI 状态）相对熔断时刻发生变化（例如人工修改了 Issue `scope`/`acceptance`、摘除标签、转正 Draft、重跑通过 CI 或推送了新 commit），即自动解除本地熔断并按新事实重新推导。

---

## 7. 与四层架构的映射关系

- **Layer 1 · 数据层（GitHub + Local Git）**：提供原始事实，经由 `Scan` 实时推导出 `Task` 与 `Stage` 的外部基础状态。
- **Layer 2 · 工具层（Stateless CLI）**：执行单个 `Stage` 所需的确定性护栏与 PreToolUse 角色门禁；`andon run <stage> <issue#>` 对指定 `Task` 单次执行指定 `Stage` 并复用同一套产出真实验证。
- **Layer 3 · 流程引擎层（Pure-Go Controller）**：持有唯一的 `PipelineState`（`Off / Pause / On`）与 `tasks map[int]*Task`；单 goroutine 调度循环只挑选 `Task.State` 非受阻且 `StageStatus == Ready` 的任务按优先级与 Scope 互斥规则派发，对外发布包含控制面元数据的只读 `Snapshot`，并按需提供线程安全的任务日志读取。
- **Layer 4 · UI 观察层（TUI / Menubar / Headless）**：完全不自行推导业务状态——宏观看板分列与状态栏汇总直接调用 `Task` 的纯函数投影方法及读取 `Task.State`，详情模态框按需读取 `CurrentStage`、`StageStatus / StageDetail` 与任务日志缓冲。
