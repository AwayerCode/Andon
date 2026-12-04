# ReedHarness (`reed`)

纯 Go、彻底无状态的 Business Harness（软件工程治理护栏）CLI，仅依赖 `git` 与 `gh`，采用「全局单二进制 CLI（内嵌阶段 Skill 与接入模板）+ 项目级独立阶段 Skill（`.agents/skills/reed-*`）+ 项目根目录 `reed.yaml`」三件套分发模型，驱动设计、开发、CI、独立验收与合并收口闭环。

## 安装、卸载与测试

```bash
make test       # 运行 go vet 与全量单元测试（-race）
make install    # 编译并安装到 ~/.local/bin/reed（通过 -ldflags 注入 version/commit/date，支持 BINDIR=... 覆盖）
make uninstall  # 卸载 $(BINDIR)/reed
```

## 项目接入

在目标项目根目录准备以下接入文件（参考 [examples/reed.yaml](examples/reed.yaml) 与 [examples/hooks.json](examples/hooks.json)）：

1. **`reed.yaml`**：声明可选 `minVersion`（SemVer 2.0.0 最低 CLI 版本约束，`dev` 本地构建不阻断）、可选 `board`（GitHub Project 看板配置；整块省略或 `board: {}` 时自动跳过看板同步，半配置仍严格校验）、Issue/PR 契约必填字段、豁免标签、目标分支与 `worktree.cloneDirs`。
2. **`.agents/hooks.json`**：接入 `PreToolUse` 卡口，调用 `reed hook pre-tool-use`。
3. **阶段 Skill**：`skills/` 下维护 5 个独立顶层 Skill（`reed-manage` / `reed-design` / `reed-implement` / `reed-ci` / `reed-review`），并内嵌于 `reed` 二进制。在目标项目仓库内执行 `reed skill install` 即可将 5 个白名单 `reed-*` Skill 释放到 `<repoRoot>/.agents/skills/`（不读写全局 `~/.agents/skills/`）；目标文件存在人工修改时（CRLF 归一化比对）默认拒绝覆盖并提示 `--force`。CLI 按 `REED_SKILL_DIR` → 项目级 `.agents/skills/reed-<role>/SKILL.md` → 二进制内嵌 `SkillsFS` 顺序读取，非 Git 目录下 `reed guide` 自动回退内嵌 Skill。

## 常用命令

```bash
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
