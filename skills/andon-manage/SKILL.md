---
name: andon-manage
description: AI-Native 工程 Pipeline 编排、Issue/PR 生命周期与子 Agent 协同通用流程：通过全局 andon CLI 与项目根目录 andon.yaml 驱动建单、任务上下文打包、验收门禁与合并收口。
---

# 工程 Pipeline 编排与生命周期管理（Manage）

通过项目根目录唯一配置文件 `andon.yaml` 与全局无状态 Go CLI（`andon`，仅依赖 `git` + `gh`）驱动 GitHub 底座上的 Issue、PR 与多角色子 Agent 协同（源码零项目硬编码、零宿主绑定）：

## 1. Issue 与看板管理（`andon issue`）
1. 所有可执行 Issue（排除 `andon.yaml` 声明的 `issue.exemptLabels`）统一通过 `andon issue create --title <title> --body-file <path>` 创建，自动校验契约、建单并纳入项目看板设为待办状态（零看板模式自动跳过入板）。
2. 设计变更或权衡放宽时，通过 `andon issue update <issue#> --body-file <path>` 校验契约并回写正文。
3. 已有 Issue 的补入板或状态流转通过 `andon issue status <issue#> [todo|in-progress|done]` 同步；**执行顺序按需临时指定**，不在看板中维护人工数字序号或插队重排。
4. GitHub Issue/PR 与 Project 看板是状态的唯一真相源，不在 Issue 正文或 YAML 契约中重复维护状态字段。

## 2. 无头任务包与 worktree 加速（`andon task` / `andon worktree`）
1. **开发任务打包**：并行派发前确认各任务 `scope` 完全互斥；调用 `andon task implement <issue#> [--out <path>] [--json] [--dry-run]` 校验 Issue `OPEN` 与 YAML 契约、同步看板为进行中（日志/告警全部走 `stderr`，`stdout` 保持纯净），并输出含标准 `# Task: Implement Issue #<N>` 头部、权威正文与 `andon-implement/SKILL.md` 的任务包。
2. **首次验收与自动增量复审打包**：调用 `andon task review <issue#> <pr#> [--since <sha>] [--workspace readonly|isolated] [--out <path>] [--json] [--dry-run]` 并行校验 Issue/PR 契约与配对、拦截无新提交空转、自动识别全量/增量复审并内联客观快照（Issue/PR/CI 及未闭环的上轮 `REQUEST_CHANGES` 原文）与 `andon-review/SKILL.md`，**物理禁止夹带主观定性总结**；默认 `--workspace readonly`，需在隔离 worktree 内执行对抗样本时显式传 `--workspace isolated`。
3. **首条 Prompt 原文注入（强制）**：由当前宿主拉起子 Agent 时，**必须将 `andon task` 生成的任务包原文直接作为子 Agent 的首条 Prompt 注入**（严禁仅传 `--out` 文件路径让子 Agent 自行读取，否则 PreToolUse 卡口的角色识别 `DetectRole` 会失效并退化为 `coordinator`）。若宿主终端会合并 stdout/stderr 或截断超长输出，推荐先用 `--out <path>`（或 `--out <path> --json`，此时 stdout JSON 仅返回 `outPath` 与元数据，不再重复内联整段 `prompt`）落盘，再读取文件内容原样注入。
4. **worktree 依赖加速**：在新建的隔离 git worktree 中执行 `andon worktree setup [--dry-run]`，按 `andon.yaml` 的 `worktree.cloneDirs` 并行执行原子 CoW 克隆（主仓幂等跳过）；多 Agent 进程调度与 worktree 创建/删除生命周期由当前宿主（或 `git worktree`）负责。

## 3. PR 提交与验收收口（`andon pr`）
1. **提交 PR**：开发完成后通过 `andon pr create --title <title> --body-file <path>` 校验契约并向目标分支提交 PR。
2. **验收通过后收口**：确认验收结论为 `APPROVE` 且 CI 全绿后，建议先由当前宿主移除已完成任务的隔离 worktree（或执行 `git worktree remove`），释放对应本地开发分支占用，再调用 `andon pr close <issue#> <pr#>` 完成闭环：
   - 校验 PR 契约、Issue 配对、最新结构化 `APPROVE`（匹配当前 HEAD）与 CI 全绿；
   - 将 PR 合并至目标分支，并并行执行关闭 Issue、看板置完成态与远端分支清理，同时安全删除非当前占用的本地开发分支。
3. **清理与非任务合并**：收口或异常中断后的隔离 worktree 由当前宿主（或 `git worktree remove`）负责清理；无关联 Issue 的常规合并（如发版 PR）通过 `andon pr merge <pr#>` 执行。
