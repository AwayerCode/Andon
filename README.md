# Andon（安东）

> 面向 AI-Native 工程 Pipeline 的无状态 GitHub 底座 CLI 与自动验收门禁。

取自汽车总装流水线的安东停线熔断机制：任何研发环节不达标立即拦截纠偏，绝不让缺陷流向下一工序。纯 Go 单二进制（仅依赖 `git` 与 `gh`），不造常驻 Runtime、不写本地状态，把 GitHub（底座）与 Agent/IDE（操作端）之间的研发闭环固化为确定性护栏。

## 安装

安装脚本强制校验 `SHA256SUMS`，**只安装单一 `andon` 二进制**，绝不污染全局 `~/.agents/skills/`。

```bash
# macOS / Linux（默认 ~/.local/bin，支持 ANDON_VERSION / ANDON_BINDIR）
curl -fsSL https://raw.githubusercontent.com/AwayerCode/Andon/main/scripts/install.sh | sh
```

```powershell
# Windows PowerShell 5.1 / 7+（默认 %LOCALAPPDATA%\Programs\andon\bin 并追加 PATH）
irm https://raw.githubusercontent.com/AwayerCode/Andon/main/scripts/install.ps1 | iex
```

```bash
# Go 1.24+ 或直接前往 GitHub Releases 下载预编译包
go install github.com/AwayerCode/Andon/cmd/andon@latest
```

## 项目接入

在目标项目仓库根目录运行两条命令：

```bash
andon init    # 生成 andon.yaml（默认免看板）、安全合并 .agents/hooks.json、装载 5 个项目级 Skill
andon doctor  # 只读自检 git/gh、andon.yaml、Hook 接线与 Skill 状态
```

- 需要同步 GitHub Project 看板时，传 `andon init --with-board` 或取消 `andon.yaml` 中的 `board` 注释（详见 [examples/andon.yaml](examples/andon.yaml)）。
- 5 个阶段 Skill（`andon-{manage,design,implement,ci,review}`）随二进制内嵌并释放到项目 `.agents/skills/`，支持单项目覆写。

## 核心命令

| 阶段 | 命令 | 作用 |
| :--- | :--- | :--- |
| 定目标 | `andon issue create / update / status` | 校验 Issue YAML 契约，建单并可选同步看板 |
| 开发 | `andon task implement <issue#>` | 输出无头开发任务包（自动内联 `andon-implement`） |
| 依赖加速 | `andon worktree setup` | 子 worktree 并行原子 CoW 克隆 `cloneDirs` |
| 提 PR | `andon pr create` | 校验 PR YAML 契约并指向目标分支 |
| 独立验收 | `andon task review <issue#> <pr#>` | 生成全量/增量独立审查包（自动内联 `andon-review`） |
| 合并收口 | `andon pr close <issue#> <pr#>` | 校验 `APPROVE` + CI 全绿后合并、关单、置 Done、清分支 |
| 防绕过卡口 | `andon hook pre-tool-use` | `.agents/hooks.json` 前置拦截裸调 `gh` 与子 Agent 越权 |
| 辅助 | `andon guide <role>` / `andon version` | 输出阶段规范（仓外自动回退内嵌）/ 查看版本 |

所有写操作命令均支持 `--dry-run` 预览。

## 升级与卸载

- **升级**：重跑安装脚本替换二进制；在已接入仓库执行 `andon skill install --force && andon doctor` 同步项目 Skill。
- **卸载**：删除 `~/.local/bin/andon`（Windows 删除 `%LOCALAPPDATA%\Programs\andon\bin\andon.exe`）；项目内可先运行 `andon skill uninstall`。

## 开发与文档

```bash
make test     # go vet ./... 与 go test -v -race ./tests/...
make install  # 编译安装到 ~/.local/bin/andon
make dist     # 构建 6 平台归档包与 SHA256SUMS 至 dist/
```

完整架构设计、三层边界与约束见 [docs/system-design.md](docs/system-design.md) · [Releases](https://github.com/AwayerCode/Andon/releases) · [MIT License](LICENSE)
