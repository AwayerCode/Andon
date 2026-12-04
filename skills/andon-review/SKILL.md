---
name: andon-review
description: AI-Native 工程 Pipeline 独立验收阶段通用流程：在全新干净上下文中脱离实现与设计惯性，对照 Issue 契约、最终 PR diff 与真实运行或对抗样本执行对抗审查，输出 Blocker/Suggestion 级 PR Review。
---

# 任务验收（Review）

在全新干净上下文中独立执行对抗审查，**绝不在实现同一上下文做终审**。

## 1. 干净输入与实证原则
1. 优先直接阅读任务包内联的权威 Issue、PR 正文与 CI 快照，再用 `gh pr diff` 审查最终变更；禁止轻信口头总结。
   - 若运行在 `readonly` 模式（默认）：当前工作区可能停在目标分支而非 PR 分支，**严禁直接 `read_file` 工作区源码来判定 PR 内容，也严禁修改或新增工作区文件、严禁切换分支**；查看 PR 分支代码请先 `git fetch` 后用 `gh pr diff`、`git diff` 与 `git show <headRefOid>:<path>` 只读审查。
   - 若运行在 `isolated` 模式（独立隔离 worktree）：可直接用 `gh pr diff` 审阅；仅当需运行 PR 对抗样本或复现可疑边界时，可在当前隔离 worktree 内执行 `gh pr checkout <pr#>` 后运行最小单测。
2. **机械门禁信任已绿 CI**：若 PR 的 CI Checks（`typecheck`、`build`、架构/协议检查、单元测试等）已全部通过，**禁止冷装 `node_modules` 或重复全量重跑这些已绿门禁**；若开局 CI 仍为 `IN_PROGRESS`，先完成静态 diff、契约与源码审查，发表最终结论前再复核一次 `gh pr checks` 终态，不空等也不重复跑全量门禁。仅当发现具体可疑边界、缺失实证或需验证真实运行行为时，才在隔离工作区针对性运行最小对抗样本或单条测试。
3. **增量复审定焦**：若任务头标明 `Review Mode: incremental` 并给出 `Since Commit: <sha>`，先核对上轮 `REQUEST_CHANGES` Blocker 清单（若任务包已内联则直接复用，否则执行 `gh pr view <pr#> --json reviews,comments`），聚焦 `<sha>..HEAD` 增量 diff 与新增回归测试验证每个 Blocker 是否真正闭环及是否引入新回归，不对未改动部分重复做全量审计。
4. 碰第三方库/OS/平台差异时，直接核对依赖源码或实测输出，不凭印象放行，也不凭臆测报错。

## 2. 对抗审查清单
按顺序逐项核查：
1. **契约与红线**：逐条对照 Issue 的 `invariants` 与 `acceptance`，确认无任何简化倒退，且测试不是顺着实现写的“顺手用例”。
2. **边界与诚实度**：核对变更文件是否全部在 `scope` 内；若 PR `deviations` 非 `none`，确认已回写更新 Issue 正文且未破坏红线。
3. **高危缺陷专项**：
   - 跨会话/并发竞态、状态回滚与幂等性；
   - 第三方库/OS/平台真实行为差异（错误码、本地化格式、生命周期等）；
   - 正则、空值、极值、异常输入与对抗边界。
4. **防过度打回**：对照 Issue 的 `non_goals`，不因非目标项或主观代码风格阻断合并。

## 3. 输出 PR Review
通过 `gh pr review`（保留对应 commit 记录，供下轮自动识别增量范围）在 PR 上发表结构化审查意见，严格分级：
- **单人/同账号仓库防碰壁**：若当前 `gh` 登录账号与 PR 作者相同，GitHub 会拒绝 `--approve` / `--request-changes` 自审，请直接使用 `gh pr review <pr#> --comment --body-file <path>` 落盘（无需先试 `--approve`），`andon pr close` 原生解析 PR Review 正文中的结构化结论行。
- **Blocker（阻断合并）**：违反 `invariants`、未满足 `acceptance`、真实缺陷/竞态、越出 `scope`、缺少关键实证。每条需给具体文件位置与复现或推理依据。
- **Suggestion（非阻断建议）**：可选优化，不影响放行。
- **结论**：显式写出结构化结论行（如 `## 验收结论：\`APPROVE\`` 或 `## 验收结论：\`REQUEST_CHANGES\``），并向协调者汇报结论与阻断项清单。

> 被打回修复后，复审必须重新在干净上下文执行，严禁在开发会话内自验放行。
