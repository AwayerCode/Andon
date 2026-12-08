# Andon 业务模型（Business Model）

定义 Andon 的核心业务模型：**关系、概念**与 **`Data` 平台规则**。系统实现见 [system-design.md](system-design.md)。

---

## 1. 关系

```text
Loop（角色循环：Design / Implement / Verify，人或 AI）
 ├── 监听 Data 中归属自身角色的业务状态
 ├── 认领 1 个 Task，按对应 Skill 执行
 └── 将交付产物与状态变更写回 Data，释放认领

Task（任务） + Skill（技能）
 ├── Task：唯一对应 1 个 Issue（定义边界与验收标准），最多关联 1 个打开的 PR（交付产物）
 └── Skill：封装单个角色的工程方法、工具规范与确定性检查

Data（唯一真源与静态规则平台：GitHub Issues / PRs / Reviews / CI + 规则 CLI）
 ├── 承载全部 Task 的单维度业务状态与认领归属
 └── 强制执行状态流转、并发认领仲裁、过期回收、合并硬门禁与线上返工上限
```

多个独立的 `Design`、`Implement`、`Verify` Loop 围绕同一个 `Data` 平台异步运转，共同完成从需求定义到合入关闭的交付闭环。人类与 AI Loop 共享同一套 `Data` 状态、规则与 CLI 命令。

---

## 2. 概念

### `Data`（数据与静态规则平台）
- **承载内容**：全部 `Task` 的权威说明（`Issue`）、交付产物（`PR`）、单维度业务状态、认领归属、审查结论（`Review`）与 CI 结果。
- **静态规则**：合法状态流转、契约校验、事实一致性校验、并发认领仲裁、过期认领回收、合并硬门禁、线上返工上限与人工介入。
- **职责边界**：`Data` 层只维护事实与静态规则；具体执行、工作区隔离、进程超时重试与并发调度由外部 Runtime 与资源层负责。

### `Task`（任务）
- **组成**
  - `issue`：唯一对应的 `Issue`，定义任务范围（`scope`）、约束（`invariants`）、非目标（`non_goals`）与独立验收标准（`acceptance`）。
  - `pr`：关联的交付 `PR`，未创建时为空，打开数最多为 1。
- **业务状态**（单维度、互斥）
  - `status::design`：待完善任务设计与契约，或等待前置任务合入。
  - `status::implement`：设计已定稿且无未满足前置依赖，待首次实现或按审查意见返工。
  - `status::verify`：已提交非 Draft `PR`，待 CI 与独立审查验收并合并关单。
  - `status::done`：验收通过、已合并 `PR` 并关闭 `Issue`。
  - `status::human`：出现前提冲突、信息缺失、事实不一致或返工超限，暂停流转等待人工介入。
- **认领归属**（正交于业务状态）
  - `claim::<role>`（`claim::design` / `claim::implement` / `claim::verify`）：标记当前正在处理该任务的活跃角色；任务释放、进入 `status::human` 或进入 `status::done` 时自动清除。

### `Skill`（角色技能）
- 封装单个角色的工程方法、操作边界与确定性检查（默认包含 `andon-design`、`andon-implement`、`andon-verify`），指导 `Loop` 产出可独立验收的结果。

### `Loop`（独立角色循环）
- **单循环行为**：绑定单一角色，按固定节奏循环：筛选归属状态下的未认领（或认领已过期）`Task` → 认领 1 个 `Task` → 使用对应 `Skill` 执行 → 写回产物与状态并释放认领。
- **默认三角色**
  - **`Design`**：调研代码、拆分独立任务、补全 `Issue` 契约；待前置任务合入后推进至 `status::implement`，信息缺失或前提矛盾时升级至 `status::human`。
  - **`Implement`**：在隔离工作区内按 `Issue` 契约实现功能或修复返工项，创建或更新非 Draft `PR` 并推进至 `status::verify`；遇设计前提冲突时升级至 `status::human`。
  - **`Verify`**：结合 CI 与干净上下文独立审查验收 `PR`；CI 全绿、无冲突且当前 `HEAD` 获 `APPROVE` 时合并关单并置为 `status::done`；CI 失败、存在冲突或收到 `REQUEST_CHANGES` 时打回 `status::implement`（达返工上限时升级至 `status::human`）。

---

## 3. `Data` 平台规则

1. **单维度状态流转与事实一致**：主路径为 `status::design → status::implement ⇄ status::verify → status::done`；任意进行中状态遇阻均可转入 `status::human`，经人工处理后仅显式恢复至 `status::design` 或 `status::implement`。业务状态与 `Issue` / `PR` 事实不符（如打开 `PR` 超过 1 个，或 `status::verify` 缺少非 Draft `PR`）时，直接升级至 `status::human`。
2. **基于 Worker 标识的并发认领仲裁**：同一角色可并行运行多个 `Loop`。认领通过 `Issue` 时间线上携带唯一 `worker_id`、角色、状态与 UTC 时间戳的结构化记录仲裁：并发写入后重读时间线，在最近一次人工恢复锚点之后，取**最早的未过期且未释放**同角色认领记录的 `worker_id` 为胜出者；所有释放与过期回收标记仅关闭其指向的特定 `worker_id` 先前认领，绝不全局清空其他 `worker_id` 的新认领。落败方关闭自身的落败认领并立即退出，且不移除胜出者的 `claim::<role>` 标签。
3. **过期认领超时回收**：若认领方崩溃或断联未释放 `claim::<role>`，其余 `Loop` 或人工依据线上认领时间戳是否超过 `claimTimeout` 判定过期（存在 `claim::*` 标签却无对应有效认领记录同样视为过期），写入指向该过期 `worker_id`（或 `orphan`）的过期回收标记后再进入认领仲裁，或升级至 `status::human`。并发触发过期回收时，只关闭该过期方而不影响已胜出的新认领；超时晚醒的旧认领方释放时若已不再是活跃胜出者，不移除 `claim::<role>`。
4. **线上返工上限与人工介入**：返工轮次仅统计 `PR` 审查时间线上最近一次人工恢复锚点之后的 `REQUEST_CHANGES` 次数，不在进程内存中计数。达到 `reworkLimit`，或发生前提冲突、缺失必要信息、无有效产出、状态事实冲突时，写明原因、清除 `claim::*` 并转入 `status::human`；人工解决后通过显式恢复操作写入恢复锚点并重新置入 `status::design` 或 `status::implement`。
5. **前置依赖约定**：存在前置依赖的任务由人工或 `Design` Loop 在 `status::design` 中留置（在 `Issue` 正文或 GitHub 原生 Issue 关系中注明前置任务），待全部前置 `Issue` 合并关闭后再推进至 `status::implement`。进入 `status::implement` 的任务均无未满足依赖，可被任意 `Implement` Loop 独立认领。
6. **人机同权与只读观察**：人类与 AI `Loop` 遵循同一套 `Data` 状态、硬门禁与 CLI 命令。看板与状态查询仅提供只读观察视图及针对 `status::human` 的显式人工恢复入口，不持有业务状态，也不调度执行进程。
