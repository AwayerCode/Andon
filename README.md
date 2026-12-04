# ReedHarness (`reed`)

纯 Go、彻底无状态的 Business Harness（软件工程治理护栏）CLI，仅依赖 `git` 与 `gh`，采用「全局单二进制 CLI（内嵌阶段 Skill 与接入模板）+ 项目级独立阶段 Skill（`.agents/skills/reed-*`）+ 项目根目录 `reed.yaml`」三件套分发模型，驱动设计、开发、CI、独立验收与合并收口闭环。

## 安装、卸载与测试

```bash
make test       # 运行 go vet 与全量单元测试（-race）
make install    # 编译并安装到 ~/.local/bin/reed（通过 -ldflags 注入 version/commit/date，支持 BINDIR=... 覆盖）
make uninstall  # 卸载 $(BINDIR)/reed
```

## 项目接入

在目标项目 Git 仓库根目录执行一条命令即可完成一键接入，并随时执行健康自检：

```bash
reed init [--target-branch <branch>] [--with-board] [--no-skills] [--force] [--dry-run]
reed doctor [--json]
```

接入生成/维护的文件如下（参考 [examples/reed.yaml](examples/reed.yaml) 与 [examples/hooks.json](examples/hooks.json)）：

1. **`reed.yaml`**：`reed init` 自动探测 `origin/HEAD`（回退当前分支或 `main`）作为 `pr.targetBranch`，默认生成零看板最小配置（附注释示例；传 `--with-board` 启用看板段并尽力预填 `gh` 仓库 `owner`），已存在时默认保留跳过（`--force` 覆盖）。支持可选 `minVersion`（SemVer 2.0.0 最低 CLI 版本约束，`dev` 本地构建不阻断）、可选 `board`（整块省略或 `board: {}` 自动跳过看板同步，半配置仍严格校验）、Issue/PR 契约必填字段、豁免标签与 `worktree.cloneDirs`。
2. **`.agents/hooks.json`**：接入 `PreToolUse` 卡口，调用 `reed hook pre-tool-use`。`reed init` 仅安全合并注入 `reed-workflow-gate` 并保留其他无关 hook 配置；已有不同内容的 `reed-workflow-gate` 默认拒绝覆盖并提示 `--force`（全量预检防半成品写入），原文件 JSON 非法时明确报错不破坏原文件。
3. **阶段 Skill**：`skills/` 下维护 5 个独立顶层 Skill（`reed-manage` / `reed-design` / `reed-implement` / `reed-ci` / `reed-review`），并内嵌于 `reed` 二进制。`reed init` 默认（可用 `--no-skills` 跳过）或 `reed skill install` 将 5 个白名单 `reed-*` Skill 释放到 `<repoRoot>/.agents/skills/`（绝不读写全局 `~/.agents/skills/`）；目标文件存在人工修改时（CRLF 归一化比对）默认拒绝覆盖并提示 `--force`。CLI 按 `REED_SKILL_DIR` → 项目级 `.agents/skills/reed-<role>/SKILL.md` → 二进制内嵌 `SkillsFS` 顺序读取，非 Git 目录下 `reed guide` 自动回退内嵌 Skill。
4. **只读自检（`reed doctor [--json]`）**：纯只读检查 `git`/`gh` 可用性与登录态、`reed.yaml` 合法性、可选 `board` 看板连通性、`.agents/hooks.json` 接入状态（兼容 `reed` / `reed.exe`）、项目级 `.agents/skills/reed-*` 完整性与 CRLF 归一化漂移检测，以及旧版全局 `~/.agents/skills/reed*` 残留提醒（阻断项失败返回非零退出码，告警项不阻断）。

## 常用命令

```bash
reed init [--target-branch <branch>] [--with-board] [--no-skills] [--force] [--dry-run]
reed doctor [--json]
reed version [--json]
reed skill install [--force] [--dry-run]
reed skill uninstall [--dry-run]
reed guide design|implement|ci|review|manage
reed issue create --title "<title>" --body-file <path> [--label <l>] [--status todo]
reed issue update <issue#> --body-file <path>
reed issue status <issue#> [todo|in-progress|done]
reed pr create --title "<title>" --body-file <path> [--base dev]
reed pr close <issue#> <pr#> [--force]
reed pr merge <pr#> [--merge|--squash]
reed task implement <issue#> [--out <path>] [--json] [--dry-run]
reed task review <issue#> <pr#> [--since <commit-sha>] [--workspace readonly|isolated] [--out <path>] [--json] [--dry-run]
reed worktree setup [--dry-run]
reed hook pre-tool-use  # 供 .agents/hooks.json PreToolUse 通过 stdin 调用
```

所有写操作子命令均支持 `--dry-run` 预览。详细架构与约束见 [docs/system-design.md](docs/system-design.md)。

## 许可证

[MIT](LICENSE)
