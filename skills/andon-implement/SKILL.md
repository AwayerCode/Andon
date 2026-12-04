---
name: andon-implement
description: AI-Native 工程 Pipeline 开发阶段通用流程：在独立隔离工作区中严格按 Issue YAML 契约与 scope 精准落地代码、基础单测与回归测试，遇设计冲突立即安东停线熔断上报，提交带极简 YAML 契约的 PR。
---

# 任务开发（Implement）

在独立隔离工作区中按目标 Issue 精准实现并自测，**严禁自行合并 PR 或再递归派生子任务**。

## 1. 严格按契约执行
1. 以目标 Issue 正文与当前仓库代码为唯一依据，逐条对齐 `scope`、`invariants`、`non_goals` 与 `acceptance`。
2. **严守边界**：只修改 `scope` 覆盖的文件/目录；不在 `non_goals` 内自作主张扩展改动。
3. **实证优先**：遇到第三方库、框架或 OS 行为不确定的地方，直接查依赖源码或本地运行验证，不凭经验假设。

## 2. 前提冲突停线熔断
发现以下任意情况时，**立即停线并向协调者/设计负责人上报**，等待 Issue 正文更新后再继续：
- 现有代码或底层平台行为与 Issue 设计前提冲突；
- 必须修改 `scope` 之外的文件才能完成任务；
- 任何简化做法会导致 Issue 的 `invariants` 倒退。

严禁为了“交差”私自妥协、绕路或暗中删减验收条件。

## 3. 测试与提交 PR
1. 补齐基础单测与关键对抗测试，运行受影响模块的类型检查、单测与构建（参照模块 `package.json` 或 CI 配置），全部通过后再提交。涉及跨模块状态/生命周期联动或外部 SDK URL/协议拼装时，至少补 1 条走真实运行时或真实 SDK 口径的回归测试（覆盖特殊字符/竞态边界），禁止仅靠绕过主链路的 stub 通过。
2. 通过 `andon pr create --title <title> --body-file <path>` 向目标分支提交 PR，顶部必须包含极简 `yaml` 块（必填字段以项目根目录 `andon.yaml` 的 `pr.contract` 为唯一数据源）：

```yaml
issue: "#123"
deviations: none                    # 无偏离显式填 none；有偏离必须说明且已回写 Issue
evidence:
  - "执行的检查/测试命令与真实结果，或源码/真机核实依据"
```

3. 下方正文简述变更要点与关键实证，完成后汇报 PR 链接与检查结果。

## 4. 验收打回修复
若 PR 收到 `REQUEST_CHANGES`：
1. 先通过 `gh pr view <pr#> --json reviews,comments` 读取全部 Blocker 清单；
2. 逐项修复每个 Blocker，并为对应缺陷补齐**回归测试**，避免同类问题复发；
3. 重跑受影响检查与测试，推送新提交并汇报修复结果与最新 Commit SHA，等待全新干净复审，严禁自验放行。
