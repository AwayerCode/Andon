# Andon 业务模型（Business Model）

定义 Andon 的核心业务模型：**关系、概念、流转与平台规则**。系统实现见 [system-design.md](system-design.md)。

---

## 1. 关系

```text
Data（唯一事实源与静态规则平台：GitHub Issues / PRs / Reviews / Comments / CI + 规则 CLI）
 ├── Issue ↔ PR：1 个需求对应 1 个 Issue，交付阶段最多关联 1 个打开的 PR
 └── Task（阶段任务）：挂在 Issue 上的当前活跃工作，由两个独立标签组合表达（task::* × status::*）

Team（本地团队控制器：andon auto）
 ├── 管理一组按角色划分的独立 Agent 成员（支持新增、暂停、恢复、开除）
 ├── 定时轮询或按触发事件扫描 Data 中的待办 Task，分发给同角色空闲成员
 └── 认领成功后拉起外部 CLI，注入角色环境变量、对应 Skill、任务上下文与隔离工作区

Agent（执行成员：Design / Implement / Verify，人或 AI）+ Skill（角色规范）
 ├── Agent：只负责单一角色，拥有独立的本地运行态与实时日志，不写脏 GitHub 任务状态
 └── Skill：封装单个角色的工程方法、操作边界与检查清单
```

人类与 AI 成员共享同一份 `Data`、同一套规则与同一套 CLI 命令。`Issue` 与 `PR` 负责承载需求与交付事实；`task::*` 与 `status::*` 负责表达阶段工作进度；`Team` 与 `Agent` 负责本地自动运行与团队管理。

---

## 2. 概念

### `Issue` 与 `PR`（需求与交付物）
- **`Issue`**：唯一的需求权威记录，顶部包含 YAML 契约（`scope`、`invariants`、`non_goals`、`acceptance`），正文包含目标、设计、执行计划与验收标准。
- **`PR`**：对应 `Issue` 的代码交付物；正常流转中，1 个 `Issue` 最多关联 1 个打开的 `PR`。

### `Task`（挂在 `Issue` 上的阶段任务）
不拆分物理子 Issue，在同一个 GitHub Issue 上通过**两个平级独立的标签**组合表达当前活跃 `Task`：

1. **`task` 标签**（阶段类型，互斥）：
   - `task::design`：需求调研、方案切片与 YAML 契约收敛
   - `task::implement`：在隔离工作区内按契约写代码、补测试、创建或修复非 Draft `PR`
   - `task::verify`：核验 CI 并执行干净上下文独立对抗审查，通过后合并 `PR` 并关单
2. **`status` 标签**（执行状态，互斥）：
   - `status::todo`：未开始，等待对应角色认领
   - `status::in-progress`：执行中，已由某个具体成员（`workerID`）认领
   - `status::block`：阻塞，因需求缺信息、前提冲突、执行失败或超返工上限而无法继续，停留在当前 `task::*` 等待人工处理
   - `status::done`：已完成

**组合语义**：
- `task::design` + `status::todo` / `in-progress` / `block` / `done`：设计任务未开始 / 设计中 / 阻塞 / 已设计完成（存在未合入前置任务时可停在 `task::design` + `status::done`，待前置合入后再放行）
- `task::implement` + `status::todo` / `in-progress` / `block` / `done`：实现任务未开始 / 实现中 / 阻塞 / 已实现完成
- `task::verify` + `status::todo` / `in-progress` / `block` / `done`：验证任务未开始 / 验证中 / 阻塞 / 验证通过并合入关单

### `Skill`（角色规范）
- 封装单个角色的工程方法、范围纪律与确定性检查（`andon-design`、`andon-implement`、`andon-verify`）。
- 启动 Agent 执行任务时，由控制器读取对应 `SKILL.md` 并与任务内容一起注入执行上下文。

### `Agent`（执行成员）与 `Team`（团队控制器）
- **成员属性**（仅存在本地，不写入 GitHub）：
  - `workerID`：成员唯一标识（如 `design-1`、`implement-2`、`verify-1`）
  - `role`：绑定角色（`design` / `implement` / `verify`）
  - `runtime`：使用的外部 CLI 与模型配置（`agent` / `model` / `effort` / `timeout`）
  - `state`：本地运行态——`idle`（空闲待命）| `working`（执行 `#N` 中）| `paused`（暂停接新活）| `stopping`（中止收尾中）| `error`（本地运行出错）
  - `logs`：当前执行过程的实时输出流
- **团队操作**（`andon auto`）：
  - **新增**：指定角色（与可选模型）加入团队，立即参与对应角色任务认领
  - **暂停 / 恢复**：暂停后手头任务做完即停在 `paused`，不再认领新任务；恢复后回到 `idle`
  - **开除**：立刻中止该成员子进程，安全释放其认领并将任务从 `status::in-progress` 退回 `status::todo`（不置为 `status::block`），然后移出花名册
  - **全局暂停 / 恢复**：批量停/放全部本地成员接新活，不改动任何 GitHub 任务状态

---

## 3. 流转规则与 `Data` 平台约束

1. **建单起点**
   - 粗略想法（无 YAML 契约）：`task::design` + `status::todo`。
   - 已有完整合法 YAML 契约：`task::implement` + `status::todo`。
2. **认领、并发仲裁与超时回收**
   - 某角色成员只认领匹配自身 `task::<role>` 且处于 `status::todo` 的开放 Issue（或认领已超 `claimTimeout` 的僵尸 `status::in-progress` Issue）。
   - 认领时将 `status::todo` 置为 `status::in-progress`，并在 Issue 评论时间线写入携带唯一 `workerID`、角色与 UTC 时间戳的结构化认领标记。
   - 多进程并发竞争同一任务时，回读最近一次恢复锚点之后的评论时间线，以**最早一条未释放且未超过 `claimTimeout` 的同角色认领标记**为唯一胜出者；释放与过期回收标记仅关闭其指向的特定 `workerID`，不清空其他成员的新认领。落败方关闭自身认领并退出，不改回胜出者的 `status::in-progress`。
   - 若成员崩溃失联超过 `claimTimeout`（或处于 `status::in-progress` 却无活跃认领标记），其余成员写入指向该过期 `workerID`（或 `orphan`）的过期回收标记后再参与认领仲裁；超时晚醒的旧成员释放时若已不再是活跃胜出者，不改动标签状态。
3. **正常推进与打回**
   - **`Design`**：收敛合法 YAML 契约后，默认推进至 `task::implement` + `status::todo`；若存在未合入前置任务，可显式置为 `task::design` + `status::done`，待前置合入后再放行至 `task::implement` + `status::todo`。
   - **`Implement`**：在隔离工作区内完成编码与测试，打开非 Draft `PR`（或返工推送新提交）后推进至 `task::verify` + `status::todo`。
   - **`Verify`**：
     - CI 全绿、无冲突且当前 `HEAD` 获 `APPROVE` → 合并 `PR`、关闭 `Issue`，置为 `task::verify` + `status::done`。
     - 当前 `HEAD` 已获 `APPROVE` 但 CI 仍在运行中（`PENDING`）→ 释放认领并退回 `task::verify` + `status::todo`，等待下一轮 CI 完成后合入，不标 `status::block`。
     - 存在合并冲突、CI 失败或当前 `HEAD` 收到 `REQUEST_CHANGES` → 未达 `reworkLimit` 则打回 `task::implement` + `status::todo`；达到 `reworkLimit` 则原地置为 `status::block`。
4. **阻塞与原地解除**
   - 任意阶段遇需求缺失、前提冲突、状态与 `Issue`/`PR` 事实不符（如打开 `PR` 超过 1 个，或 `task::verify` 缺少非 Draft `PR`）、执行无有效产出或达到 `reworkLimit` 时：**保留当前 `task::*` 不变**，将 `status` 置为 `status::block` 并评论写明原因。
   - 人工处理后执行解除阻塞（`andon issue unblock <issue#>` 或在 TUI 任务卡上操作），写入结构化恢复锚点（重置线上返工计数起点）并将 `status::block` 切回 `status::todo`，在当前阶段原地继续。
5. **线上返工上限**
   - 返工轮次严格按 `PR` 审查时间线上最近一次恢复锚点之后的 `REQUEST_CHANGES` 次数计算，不在进程内存中计数。
6. **结构即是设计（目录结构与 YAML 一致性）**
   - 仓库可通过语言无关的 `design/architecture.yaml` 以模块（目录）级声明分层、路径、职责与依赖边界。
   - 当仓库存在该文件时，CLI 在提交前、创建 `PR` 前与 CI 中扫描受管根目录的实际目录结构，强制校验声明路径存在且无未归属的游离模块目录（不解析源码 AST，保持语言无关），防止架构蓝图与真实代码漂移。
7. **三视角观察与干预**
   - **任务视角（Tasks）**：以 GitHub 事实为准，按 `status` 分为 `Todo` / `In Progress` / `Block` / `Done` 4 列，展示每张卡的 `task` 阶段、当前执行者 `workerID`、PR/CI 与返工轮次，支持原地解除 `status::block`、放行 `task::design + status::done` 任务及跳转查看对应 Agent 日志。
   - **Agent 视角（Agents）**：仅反映本地团队成员的运行态与实时日志，支持新增、暂停、恢复、开除与全局启停。
   - **设计视角（Design）**：只读渲染受 CLI 校验的 `design/architecture.yaml`（分层、模块、职责与声明依赖），并实时显示当前目录结构核对结果，不画连线图、不分析源码。
