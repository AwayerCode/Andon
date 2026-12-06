# Andon 业务模型（Business Model）

定义 Andon 的核心业务模型：**关系、概念（属性与行为）**与**核心约束**。系统实现见 [system-design.md](system-design.md)。

---

## 1. 关系

```text
Pipeline（产线）
 ├── 阶段链：按顺序串联多个 Stage（默认：Design → Implement → Verify）
 └── 任务集：管理多个独立的 Task

Task（任务）
 ├── 唯一对应 1 个 Issue（记录任务内容与状态）
 ├── 最多关联 1 个 PR（记录交付产物）
 ├── 可选依赖其他前置 Task（前置全部完成后才可执行）
 └── 未完成时处于 1 个 Stage，完成后（Done）不再处于任何 Stage
```

---

## 2. 概念

### `Pipeline`（产线）
- **属性**
  - `state`: `Off`（停止：立即中止全部运行中 `Stage` 回退为 `Pending` 并保留现场） | `Pause`（暂停：不派发新任务，允许运行中 `Stage` 完成） | `On`（运行）
  - `stages`: 有序可插拔的阶段链（默认 `Design → Implement → Verify`）
- **行为**
  - 启动（`On`）、暂停（`Pause`）、停止（`Off`）、按并发度调度可执行 `Task`

### `Task`（任务）
- **属性**
  - `state`: `Ready`（未开始） | `InProgress`（进行中） | `Done`（已完成）
  - `stage`: 当前所处的 `Stage` 及其状态（`Done` 时为空）
  - `depends_on`: 可选的前置依赖 `Task` 列表
  - `issue`: 唯一对应的 `Issue`
  - `pr`: 关联的 `PR`（未创建时为空，最多 1 个）
- **行为**
  - 推进阶段、打回、完成

### `Stage`（阶段）
- **通用状态**（所有阶段共享同一套可停留状态，完成后立即驱动 `Task` 流转）
  - `Pending`：就绪待派发
  - `Waiting`：等待外部条件（前置 `depends_on` 未完成、CI 运行中、待人工确认合入等）
  - `Running`：正在执行
  - `Error`：异常停机（执行出错、超时、需求缺信息、超最大返工轮次、循环依赖、前置作废或状态与 `Issue`/`PR` 事实不符；原地暂停保现场并写明原因）
- **通用行为**
  - 执行、等待（`Waiting`）、异常停机（`Error`）、人工恢复（`Error → Pending`）
- **默认阶段链**
  - **`Design`**（按格式要求完善 `Issue`）：完成 → 推进 `Implement`
  - **`Implement`**（根据 `Issue` 产出或修改 `PR`）：完成 → 推进 `Verify`
  - **`Verify`**（对照 `Issue` 验收 `PR` 并合并关单）：CI 与审查均通过且无冲突 → 合并关单，`Task` 进入 `Done`；CI 失败、审查不通过或代码冲突 → 打回 `Implement`

---

## 3. 核心约束

1. **`Issue` 唯一权威**：任务内容、前置依赖、`Task` 状态与所处 `Stage` 状态均以 `Issue` 为唯一权威；状态与 `Issue` / `PR` 事实不符直接置 `Error`。
2. **三层状态联动**：
   - `Pipeline`: `Off` / `Pause` / `On`（`Off` 立即中止所有 `Running` 阶段回退为 `Pending` 并保现场）
   - `Task`: `Ready` / `InProgress` / `Done`（首次执行进入 `InProgress`，最终阶段通过后退出阶段链并进入 `Done`）
   - `Stage`: 统一维护 `Pending` / `Waiting` / `Running` / `Error`，完成后驱动 `Task` 推进、打回或完成
3. **异常原地暂停与人工恢复**：任意阶段遇异常置 `Stage = Error`，原地暂停保现场，不打回上一阶段，不影响其他 `Task` 与 `Pipeline`，仅在人工处理后恢复为 `Pending`；仅验收未通过（CI 失败、审查不通过或代码冲突）时由 `Verify` 打回 `Implement`。
4. **任务独立与依赖等待**：不同 `Task` 默认独立并行；仅显式 `depends_on` 作为调度前置条件（前置未 `Done` 自动进入 `Waiting`，全部 `Done` 自动放行；存在循环依赖或前置作废时直接置 `Error`）。
5. **单一产物**：正常流转下，一个 `Task` 最多绑定 1 个 `PR`。
