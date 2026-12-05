# Andon 业务模型（Business Model）

定义 Andon 的核心业务模型：**关系、概念（属性与行为）**与**核心约束**。系统实现见 [system-design.md](system-design.md)。

---

## 1. 关系

```text
Pipeline (1) ──管控──▶ (0..*) Task
                               ├── 绑定 (1)    Issue（任务内容 · 唯一权威）
                               ├── 绑定 (0..1) PR（交付产物）
                               └── 处于 (1)    Stage（Design → Implement ⇄ Verify → Done）
```

---

## 2. 概念

### `Pipeline`（产线）
- **属性**
  - `state`: `Off`（停止） | `Pause`（暂停：不启动新任务，允许运行中任务完成） | `On`（运行）
- **行为**
  - 启动（`On`）、暂停（`Pause`）、停止（`Off`）

### `Task`（任务）
- **属性**
  - `state`: `Ready` | `InProgress` | `Blocked` | `Done`
  - `stage`: `Design` | `Implement` | `Verify` | `Done`
  - `issue`: 绑定的 `Issue`（`1`）
  - `pr`: 绑定的 `PR`（`0..1`）
- **行为**
  - 推进阶段、打回、阻断、恢复、完成

### `Stage`（阶段）
- **`Design`**：按格式要求完善 `Issue` → 进入 `Implement`
- **`Implement`**：根据 `Issue` 产出或修改 `PR` → 进入 `Verify`
- **`Verify`**：对照 `Issue` 验收 `PR` → 通过则进入 `Done`（`state` 与 `stage` 均置为 `Done`），不通过打回 `Implement`
- **`Done`**：终态，已完成交付收口

---

## 3. 核心约束

1. **`Issue` 唯一权威**：任务内容、格式要求、状态与阶段均记录在 `Issue` 上，严格以此为准。
2. **阻断与人工恢复**：状态与 `Issue` / `PR` 事实不符或遇异常，直接置为 `Blocked`，仅由人工解除恢复。
3. **单一产物**：正常流转下，一个 `Task` 最多绑定 1 个 `PR`。
