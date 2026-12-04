# ReedHarness (`reed`)

纯 Go、彻底无状态的 Business Harness（软件工程治理护栏）CLI，仅依赖 `git` 与 `gh`，采用「全局 CLI + 项目级独立阶段 Skill（`.agents/skills/reed-*`）+ 项目根目录 `reed.yaml`」三件套分发模型，驱动设计、开发、CI、独立验收与合并收口闭环。

## 安装、卸载与测试

```bash
make test             # 运行 go vet 与全量单元测试（-race）
make install          # 编译并安装到 ~/.local/bin/reed（支持 BINDIR=... 覆盖）
make uninstall        # 卸载 $(BINDIR)/reed
make install-skill SKILLS_DIR=<target>/.agents/skills    # 按 5 个 reed-* 白名单安装到显式指定目录（不默认写入 ~/.agents/skills/）
make uninstall-skill SKILLS_DIR=<target>/.agents/skills  # 仅卸载目标目录下的 5 个 reed-* 目录，不触碰无关 Skill
```

## 项目接入

在目标项目根目录准备以下接入文件（参考 [examples/reed.yaml](examples/reed.yaml) 与 [examples/hooks.json](examples/hooks.json)）：

1. **`reed.yaml`**：声明项目看板、Issue/PR 契约必填字段、豁免标签、目标分支与 `worktree.cloneDirs`。
2. **`.agents/hooks.json`**：接入 `PreToolUse` 卡口，调用 `reed hook pre-tool-use`。
3. **阶段 Skill**：`skills/` 下维护 5 个独立顶层 Skill（`reed-manage` / `reed-design` / `reed-implement` / `reed-ci` / `reed-review`），最终分发归口目标项目 `.agents/skills/reed-*`。CLI 按 `REED_SKILL_DIR` → 项目级 `.agents/skills/reed-<role>/SKILL.md` → 全局 `~/.agents/skills/reed-<role>/SKILL.md`（过渡回退）顺序读取。

## 常用命令

```bash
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
