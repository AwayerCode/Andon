# Andon 业务模型（Business Model）

本文档定义 Andon 工程流水线的核心业务模型：**`Pipeline`**、**`Task`**、**`Stage`** 及其状态机与业务不变量。系统架构实现见 [system-design.md](system-design.md)。

---

## 1. 领域总览

`Task` 沿着 `Pipeline` 管控的三道工程阶段（**`Design` → `Implement` ⇄ `Verify`**）逐关推进，验证通过并完成收口后归档为 **`Done`**：
- **全自动与半自动同构**：每个阶段既可在 `Pipeline == On` 时由产线自动派发执行，也可由人工或交互式宿主会话按阶段规范手动推进；产线基于外部真源实时感知进展并无缝衔接后续阶段。

| 概念 | 职责定位 | 状态 / 枚举集合 |
| :--- | :--- | :--- |
| **`Pipeline`**（产线） | 控制整条交付产线的启停与并发调度 | `Off` / `Pause` / `On` |
| **`Task`**（任务） | 对应一个 GitHub Issue（及关联 PR），表达需求整体交付状态 | `Ready` / `InProgress` / `Blocked` / `Done` |
| **`Stage`**（阶段/工位） | 工程交付的三道标准阶段：`Design`（设计）/ `Implement`（实现）/ `Verify`（验证） | `Ready` / `Waiting` / `Running` / `Failed` |

### 真源边界
- **持久化真源**：GitHub Issues / PRs / Reviews / CI Checks 与 Git 分支提交是唯一持久化真源；本地不写入任何状态、缓存或锁文件。
- **瞬态运行态**：产线开关、在跑工位上下文、瞬态重试、返工计数、失败熔断指纹及当次会话已归档的 `Done` 任务仅驻留进程内存；进程重启后 100% 由外部真源实时重建。

---

## 2. `Pipeline`（产线）

| 状态 | 含义 | 派发新工位 | 运行中工位的处理 |
| :--- | :--- | :---: | :--- |
| **`Off`** | 安全停机态（默认初始状态，支持纯人工/半自动推进） | ❌ | 立即优雅中止所有 `Running` 工位 |
| **`Pause`** | 暂停进料、排空在制品 | ❌ | 允许已 `Running` 的工位自然执行完毕 |
| **`On`** | 自动产线运行态 | ✅ | 持续轮询并按优先级与并发上限派发 |

```text
           SwitchOn (满足开发分支与执行器门禁)
   ┌──────────────────────────────────────────┐
   │                                          ▼
 [Off] ◀─────────── SwitchOff ────────────── [On]
   ▲                                         │  ▲
   │               SwitchOff                 │  │ SwitchOn
   └────────────── [Pause] ◀── SwitchPause ──┘  │
                      └─────────────────────────┘
```

- **幂等控制**：状态切换均为目标态幂等指令（`Off` / `Pause` / `On`）。
- **熔断重置**：由 `Off` 切至 `On` 时，清空进程内临时失败熔断、瞬态重试与返工计数。

---

## 3. `Stage`（三阶段流水线）

### 3.1 流转拓扑

```text
[Design 设计] ──(收敛合法 Issue 契约)──▶ [Implement 实现] ──(提交/更新非 Draft PR)──▶ [Verify 验证] ──(CI + Review 通过并合并收口)──▶ Done
                                               ▲                                          │
                                               └────(合并冲突 / CI 失败 / REQUEST_CHANGES)─┘
```

### 3.2 `StageStatus`（阶段运行态）

| 状态 | 含义 | 可否自动派发 |
| :--- | :--- | :---: |
| **`Ready`** | 当前阶段入口条件满足且无资源冲突，可立即推进（自动派发或人工执行） | ✅ |
| **`Waiting`** | 处于当前阶段，等待外部条件收敛、互斥锁释放或人工确认门禁 | ❌ |
| **`Running`** | 正在自动执行（含瞬态启动重试及退出后等待外部扫描确认期） | ❌ |
| **`Failed`** | 执行报错、看门狗超时、达返工上限、空跑无进展或命中外部安灯阻断 | ❌ |

### 3.3 三阶段规格

| 阶段 | 职责与执行模式 | 写代码分支互斥 | 入口条件 | `Waiting` 条件 | 推进条件 | `Failed` 条件 |
| :--- | :--- | :---: | :--- | :--- | :--- | :--- |
| **`Design`**<br>（设计） | 调研代码与事实，将原始 Issue 收敛为带合法 YAML 契约的权威需求快照 | 否（代码只读，更新 Issue 契约） | `OpenPRCount == 0` 且 Issue 尚未具备合法 YAML 契约 | — | Issue 具备合法 YAML 契约 → 进入 `Implement` | 执行报错 / 超时 / 需求冲突打上 `andon:blocked` / 退出后契约仍非法 |
| **`Implement`**<br>（实现） | **首次实现**（建分支开 PR）与 **返工修复**（解冲突、修红 CI、修审查 Blocker 并推新提交）统一归属本阶段 | 是 | ① 首次：`OpenPRCount == 0` 且 Issue 契约合法；<br>② 返工：`OpenPRCount == 1`，处于 Draft 或存在合并冲突 / CI 失败 / 当前 HEAD 被 `REQUEST_CHANGES`（未超轮次上限） | Scope 冲突；或关联 PR 处于 **Draft** | ① 首次：创建非 Draft 关联 PR → `Verify`；<br>② 返工：推送新 `HeadOID` → `Verify` | 达最大返工轮次 / 多 PR 冲突 / 契约损坏 / 报错 / 超时 / 退出后无有效产出 |
| **`Verify`**<br>（验证） | 串联 **第一道防线（机械 CI）** 与 **第二道防线（独立对抗 Review）**，全通过后执行确定性合并与关闭收口 | 否（只读审查 + API 合并收口） | `OpenPRCount == 1`，Issue/PR 契约合法，非 Draft，无冲突、无失败 CI 且当前 HEAD 无待修 `REQUEST_CHANGES` | **CI 运行中（pending）**；或已获 `APPROVE` + 绿 CI 但关闭了自动合并门禁 | ① `REQUEST_CHANGES` 或 CI 转红/冲突 → 打回 `Implement`；<br>② 当前 HEAD 获 `APPROVE` + 绿 CI 并完成合并关闭 → `Done` | 审查或合并报错 / 超时 / `HeadOID` 未变但审查退出后无绑定该 HEAD 的有效结论 |

### 3.4 调度优先级（拉动式在制品收敛）

当多个任务的 `StageStatus == Ready` 时，按离交付终点的距离由近及远派发，优先排空在制品并释放锁：
1. **`Verify`（合并收口）**：已获 `APPROVE` + 绿 CI，零模型开销完成合并并释放 PR Scope 锁
2. **`Verify`（独立审查）**：CI 已全绿的打开 PR 执行独立验收
3. **`Implement`（返工修复）**：已有打开 PR（`OpenPRCount == 1`）的冲突/CI/审查问题修复
4. **`Implement`（首次实现）**：已完成契约设计的待实现任务（`OpenPRCount == 0`）
5. **`Design`（需求设计）**：尚未收敛契约的原始需求任务

---

## 4. `Task`（任务状态与看板映射）

`Task` 以 GitHub `IssueNumber` 为唯一标识，宏观状态 `TaskState` 由外部事实与当前工位状态按以下确定性优先级唯一推导：

| `TaskState` | 推导优先级与规则 |
| :--- | :--- |
| **`Done`** | 1. 已完成 PR 合并与 Issue 关闭收口 |
| **`Blocked`** | 2. 命中安灯阻断——Issue 含 `andon:blocked` 标签、`OpenPRCount > 1`、`OpenPRCount == 1` 但 Issue/PR 契约非法、或当前 `StageStatus == Failed`（`OpenPRCount == 0` 且契约未收敛归 `Design`，多 PR 或契约损坏 PR 归 `Implement`，其余保留所属 `CurrentStage` 与关联 PR 上下文，强制 `StageStatus = Failed`） |
| **`Ready`** | 3. 非受阻、`OpenPRCount == 0` 且 `StageStatus != Running`（在 `Design` 或 `Implement` 排队待启动） |
| **`InProgress`** | 4. 其余所有情况（任一阶段 `StageStatus == Running`，或已有唯一关联 PR 在 `Implement` ⇄ `Verify` 间推进/等待） |

### 四列看板一一同构映射

看板四列与三阶段及终态严格一一对应，零二次拼装：
1. **`Design` 列**：`State != Done && CurrentStage == Design`
2. **`Implement` 列**：`State != Done && CurrentStage == Implement`
3. **`Verify` 列**：`State != Done && CurrentStage == Verify`
4. **`Done` 列**：`State == Done`

---

## 5. 核心业务不变量

1. **三层 Scope 互斥锁**：
   - **打开 PR 强锁**：凡 `OpenPRCount > 0` 的任务（无论处于 `Implement`、`Verify` 或 `Blocked`），持续锁定其 `Scope` 直至所有关联 PR 合并或关闭。
   - **写工位并发互斥**：同一时刻任意两个处于 `Implement(Running)` 的任务之间 `Scope` 严禁重叠。
   - **待实现顺序锁**：按 Issue 号升序，排在前面的非受阻 `Implement(OpenPRCount == 0)` 任务锁定其 `Scope`，使后续重叠候选处于 `Implement(Waiting)`；前者若在未建出 PR 时进入 `Blocked`，立即释放该顺序锁。
2. **交付物推进校验**：工位退出码为 0 后立即通过外部扫描校验阶段专属推进（`Design` 产出合法 Issue 契约或显式标记 `andon:blocked`；`Implement` 首次建出关联 PR 或返工推进 `HeadOID`；`Verify` 审查产出绑定 `StartHeadOID` 的结论或完成合并关闭——若审查期间外部并发推送了新 `HeadOID`，按新提交自然流转）。未达成推进即判 `Failed`。
3. **双维度返工上限**：同时约束 GitHub 累计 `REQUEST_CHANGES` 轮次与进程内累计 `Implement` 返工推送次数；进入合并收口、检测到人工外部推送新 `HeadOID`、执行清理或 `Off -> On` 时归零进程内返工计数。
4. **外部变更自动恢复**：工位进入 `Failed` 后，以失败退出后首次扫描锁存外部事实摘要（含 Issue 正文与契约摘要、标签、`OpenPRCount`、PR 号、`HeadOID`、Draft 状态、审查结论及推导阶段）；后续外部事实实质变更（如人工修订契约、摘除阻塞标签、推送提交或重跑修绿 CI）时自动解除熔断。
5. **会话归档一致性**：当次会话进入 `Done` 的任务保留在 `Done` 列直至手动清理，忽略收口前已发出的陈旧扫描及刚合并 PR 的短暂列表延迟；非 `Done` 且非 `Running` 的任务一旦从打开列表消失即移除。
