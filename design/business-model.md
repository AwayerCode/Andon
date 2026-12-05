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
- **进程运行态（叠加层）**：`Pipeline` 开关态与 `Stage` 的 `Running` / 失败熔断记录仅存在于当前进程内存；进程随时终止重启后，100% 从 GitHub 实时重建外部状态。

---

## 2. 核心概念总览

| 概念 | 职责定位 | 状态集合 | 关注视角 |
| :--- | :--- | :--- | :--- |
| **`Pipeline`**（产线） | 编排有序 `Stage` 序列，控制整条产线启停与调度节奏 | `Off` / `Pause` / `On` | 产线控制面 |
| **`Task`**（任务） | 对应一个 GitHub Issue（及关联 PR），表达需求整体进度 | `New` / `Ready` / `InProgress` / `Blocked` / `Done` | 宏观交付与看板 |
| **`Stage`**（阶段/工位） | 流水线中的独立推进工位（`implement` / `review` / `fix` / `close`） | `Pending` / `Ready` / `Waiting` / `Running` / `Passed` / `Failed` | 微观执行与调度 |

---

## 3. 概念一：`Pipeline`（产线 / 流水线）

`Pipeline` 代表当前仓库的一条自动交付产线，由 `andon.yaml` 配置决定其包含的有序 `Stage` 列表与运行参数（并发度、轮询周期、看门狗超时、最大审查轮次等）。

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

- **幂等控制指令**：外部控制统一使用 `SetState(Off | Pause | On)`，避免多 UI（TUI / Menubar）并发点击时的 `Toggle` 竞态。
- **Fail-Safe 默认值**：除显式指定 `--start` 外，产线启动默认处于 `Off`。
- **熔断重置规则**：从 `Off` 切换到 `On` 时，清空本进程内因执行失败产生的临时熔断标记，允许操作者修复环境后重新派发。

---

## 4. 概念二：`Task`（任务）

`Task` 是以 GitHub `IssueNumber` 为主键的唯一聚合根，消灭原本分散在多个 map 中的碎片状态。

### 4.1 `TaskState`（宏观任务状态）

| 状态 | 含义 | 典型场景 |
| :--- | :--- | :--- |
| **`New`** | 新建 / 未就绪 | Issue 尚未满足 YAML 契约要求，暂不可进入流水线 |
| **`Ready`** | 就绪 | Issue 契约合法、尚未创建 PR，等待首个 `Stage` 启动 |
| **`InProgress`** | 进行中 | 已进入 `Pipeline`，正在某个 `Stage` 上推进或流转（含 `implement` / `review` / `fix` / `close`） |
| **`Blocked`** | 受阻 / 安灯 | 拉响安灯绳，需要人工介入（`andon:blocked`、多 PR 冲突、超过最大轮次、当前 `Stage` 失败熔断） |
| **`Done`** | 已完成 | PR 已合并、Issue 已关闭 |

### 4.2 数据结构（概念模型）

```go
type Task struct {
    // 1. 外部身份与交付物（来自 GitHub，每次 Scan 刷新）
    IssueNumber int
    Title       string
    URL         string
    Scope       []string
    PR          *PRRef          // nil 表示尚未创建关联 PR
    Signature   string          // 外部事实快照指纹: Stage|PR#|HeadOID|ReviewRounds

    // 2. 宏观状态（由外部事实 + 当前 Stage 状态唯一推导）
    State       TaskState       // New | Ready | InProgress | Blocked | Done
    Reason      string          // 面向人类的简洁说明

    // 3. 微观当前工位状态（聚合运行态，重启归零）
    CurrentStage StageID        // implement | review | fix | close
    StageState   StageStatus    // Pending | Ready | Waiting | Running | Passed | Failed
    StageDetail  StageDetail    // 阶段专有上下文（ConflictWith、ReviewRounds、CI摘要、Run日志/WIP/错误等）
}
```

### 4.3 `TaskState` 的向上推导规则（单一真相）

`Task.State` 不需要手工分散维护，由外部事实与当前 `Stage` 状态按以下确定性优先级推导：

1. Issue 已关闭，或 `close` 阶段为 `Passed` → **`Done`**
2. Issue 带有 `andon:blocked` 标签、关联多个打开 PR、或当前 `Stage` 为 `Failed` → **`Blocked`**
3. Issue YAML 契约不合法（或关联 PR 契约不合法）→ **`New`**（若已有 PR 契约非法也可归为 `Blocked` 以拉响安灯）
4. 无关联 PR，且 `implement` 阶段尚未进入 `Running` → **`Ready`**
5. 其余所有情况（正在执行 `implement`，或已有 PR 在 `review` / `fix` / `close` 间推进）→ **`InProgress`**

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
| **`implement`** | 4（最低） | 是 | 契约合法且无关联 PR | 与已有 PR 或在跑任务发生 **scope 冲突**；或未在 `pipeline` 中启用 | 创建关联 PR → 交棒 `review` | 执行报错 / 看门狗超时 / 退出后仍无 PR |
| **`review`** | 2 | 否（只读） | 存在 1 个关联 PR，无冲突/CI 失败/待修 `REQUEST_CHANGES` | **Draft PR**；**CI 运行中（pending）**；或未在 `pipeline` 中启用 | HEAD 绑定 `APPROVE` + 绿 CI → 交棒 `close`；若审出 `REQUEST_CHANGES` → 转入 `fix` | 执行报错 / 超时 / 退出后未产生新 review 结论 |
| **`fix`** | 3 | 是 | PR 存在合并冲突、CI 失败或当前 HEAD 有 `REQUEST_CHANGES`，且未超最大轮次 | 未在 `pipeline` 中启用 | 推送新 commit（`HeadOID` 变化）→ 回到 `review` | 达到最大轮次（`rounds >= maxRounds`）/ 执行报错 / 超时 / 退出后 `HeadOID` 未变化 |
| **`close`** | 1（最高） | 否（清理 worktree 并调 API 合并） | HEAD 绑定 `APPROVE` + 绿 CI + 无合并冲突 | 未启用自动关闭（`auto.close: false` 或 `pipeline` 未包含 `close`） | 合并 PR 并关闭 Issue → `Task` 进入 `Done` | 合并门禁失败 / 超时 / 冲突 |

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
- **进度指纹校验（`Signature`）**：每个 `Stage` 启动时记录 `StartSignature`；退出码为 0 后立刻触发一次 GitHub `Scan`，若新 `Signature` 与 `StartSignature` 完全一致（说明 Agent 空跑未产生有效外部变更），则判定为无进展，将该 `Stage` 置为 `Failed`（熔断，触发 `Task = Blocked`）。
- **外部变更自动解锁**：若任务处于进程内 `Failed` 熔断状态，只要后续 `Scan` 发现其 GitHub `Signature` 发生变化（例如人工推送了新 commit、更新了 Review 或修了 CI），即自动解除本地熔断并按新事实重新推导。

---

## 7. 与四层架构的映射关系

- **Layer 1 · 数据层（GitHub + Local Git）**：提供原始事实，经由 `Scan` 实时推导出 `Task` 与 `Stage` 的外部基础状态。
- **Layer 2 · 工具层（Stateless CLI）**：执行单个 `Stage` 所需的确定性护栏；未来 `andon run <stage> <issue#>` 即对指定 `Task` 单次执行指定 `Stage`。
- **Layer 3 · 流程引擎层（Pure-Go Controller）**：持有唯一的 `Pipeline` 状态（`Off / Pause / On`）与 `tasks map[int]*Task`；单 goroutine 调度循环只挑选 `StageStatus == Ready` 的任务按优先级派发，对外发布只读快照（`PipelineState + []Task`）。
- **Layer 4 · UI 观察层（TUI / Menubar / Headless）**：完全不自行推导业务状态——宏观看板/状态栏汇总直接读取 `Task.State`，详情视图读取 `CurrentStage` 与 `StageStatus / StageDetail`。
