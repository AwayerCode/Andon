# Andon 业务模型（Business Model）

定义 Andon 的核心业务模型：**关系、概念（属性与行为）**与**核心约束**。系统实现见 [system-design.md](system-design.md)。

---

## 1. 关系

```text
Pipeline (1) ──编排──▶ (1..*) Stage 定义（默认：Design → Implement ⇄ Verify → Done）
Pipeline (1) ──管控──▶ (0..*) Task
                               ├── 依赖 (0..*) Task（depends_on，无依赖则完全独立）
                               ├── 绑定 (1)    Issue（任务内容与状态 · 唯一权威）
                               ├── 绑定 (0..1) PR（交付产物）
                               └── 处于 (1)    Stage（含该 Stage 自身状态）
```

---

## 2. 概念

### `Pipeline`（产线）
- **属性**
  - `state`: `Off`（停止：立即中止全部运行中 Stage 并保留现场） | `Pause`（暂停：不派发新任务，允许运行中 Stage 完成） | `On`（运行）
  - `stages`: 有序可插拔的阶段链（默认 `Design → Implement → Verify → Done`）
- **行为**
  - 启动（`On`）、暂停（`Pause`）、停止（`Off`）、按并发度调度可执行 `Task`

### `Task`（任务）
- **属性**
  - `state`: `Ready`（未开始） | `InProgress`（进行中） | `Done`（已完成）
  - `stage`: 当前所处的 `Stage`（及其状态）
  - `depends_on`: 前置依赖的 `Task`（`0..*`）
  - `issue`: 绑定的 `Issue`（`1`）
  - `pr`: 绑定的 `PR`（`0..1`）
- **行为**
  - 推进阶段、打回、完成

### `Stage`（阶段）
每个 `Stage` 只记录可停留的状态；执行出错、超时、需求缺信息或超最大返工轮次等异常统一置为 **`Error`**（原地暂停、保留现场并写明原因，等待人工处理后恢复）。

- **`Design`**（按格式要求完善 `Issue`）
  - 状态：`Pending` | `Running` | `Error`
  - 流转：完成 → 推进 `Implement`
- **`Implement`**（根据 `Issue` 产出或修改 `PR`）
  - 状态：`Pending` | `Running` | `Error`
  - 流转：完成 → 推进 `Verify`
- **`Verify`**（对照 `Issue` 验收 `PR` 并收口）
  - 状态：`Pending` | `Running` | `WaitCI` | `Error`
  - 流转：CI 与审查均通过 → 合并关单进入 `Done`；不通过 → 打回 `Implement`
- **`Done`**（终态）
  - 已完成交付收口，无子状态

---

## 3. 核心约束

1. **`Issue` 唯一权威（双标签）**：任务内容、前置依赖、`Task` 状态与当前 `Stage` 状态均记录在 `Issue` 上，严格以此为准。
2. **三层状态联动**：
   - `Pipeline`: `Off` / `Pause` / `On`（`Off` 立即停止所有运行中 `Stage` 并保现场）
   - `Task`: `Ready` / `InProgress` / `Done`（首次执行进入 `InProgress`，最终阶段通过进入 `Done`）
   - `Stage`: 仅记录本阶段可停留的状态，完成后驱动 `Task` 推进或打回
3. **异常原地暂停、互不影响**：任意阶段遇到异常置 `Stage = Error`，原地暂停保现场，不打回上一阶段，不影响其他 `Task` 与 `Pipeline`；仅验收不通过时由 `Verify` 打回 `Implement`。
4. **任务独立与依赖等待**：不同 `Task` 默认独立并行；仅显式 `depends_on` 作为调度前置条件（前置未 `Done` 自动等待，全部 `Done` 自动放行）。
5. **单一产物**：正常流转下，一个 `Task` 最多绑定 1 个 `PR`。
