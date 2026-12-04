# ReedHarness (`reed`)

纯 Go、彻底无状态的 Business Harness（软件工程治理护栏）CLI，仅依赖 `git` 与 `gh`，采用「全局单二进制 CLI（内嵌阶段 Skill 与接入模板）+ 项目级独立阶段 Skill（`.agents/skills/reed-*`）+ 项目根目录 `reed.yaml`」三件套分发模型，驱动设计、开发、CI、独立验收与合并收口闭环。

## 安装与卸载

安装脚本与预编译包**仅安装单一 `reed` 二进制文件**，并在落盘前强制校验 `SHA256SUMS`（校验失败直接中止且不破坏已有二进制），**绝不写入全局 `~/.agents/skills/`**。

### macOS / Linux 一键安装

```bash
curl -fsSL https://raw.githubusercontent.com/AwayerCode/ReedHarness/main/scripts/install.sh | sh
```

可选环境变量：

```bash
# 指定版本与安装目录（默认最新版本，安装目录默认 ~/.local/bin）
curl -fsSL https://raw.githubusercontent.com/AwayerCode/ReedHarness/main/scripts/install.sh | REED_VERSION=v0.4.0 BINDIR=/usr/local/bin sh
```

### Windows (PowerShell) 一键安装

兼容 Windows PowerShell 5.1 与 PowerShell 7+（默认安装至 `%LOCALAPPDATA%\Programs\reed\bin` 并自动追加至用户 `PATH`）：

```powershell
irm https://raw.githubusercontent.com/AwayerCode/ReedHarness/main/scripts/install.ps1 | iex
```

可选环境变量：

```powershell
$env:REED_VERSION = "v0.4.0"
$env:REED_BINDIR  = "$env:LOCALAPPDATA\Programs\reed\bin"
irm https://raw.githubusercontent.com/AwayerCode/ReedHarness/main/scripts/install.ps1 | iex
```

### 通过 `go install` 安装

需已安装 Go 1.24+：

```bash
go install github.com/AwayerCode/ReedHarness/cmd/reed@latest
```

### GitHub Release 手动安装

1. 前往 [GitHub Releases](https://github.com/AwayerCode/ReedHarness/releases) 下载对应平台归档包与 `SHA256SUMS`：
   - macOS / Linux：`reed_<version>_<darwin|linux>_<amd64|arm64>.tar.gz`
   - Windows：`reed_<version>_windows_<amd64|arm64>.zip`
2. 校验 SHA256 校验和：
   - macOS / Linux：`sha256sum -c SHA256SUMS --ignore-missing`（或 `shasum -a 256 -c SHA256SUMS --ignore-missing`）
   - Windows PowerShell：`(Get-FileHash .\reed_<version>_windows_amd64.zip -Algorithm SHA256).Hash` 并与 `SHA256SUMS` 对应行比对
3. 解压并将 `reed`（或 `reed.exe`）放入 `PATH` 目录，运行 `reed version` 验证。

### 源码构建、测试与本地打包

```bash
make test       # 运行 go vet 与全量单元测试（-race）
make install    # 纯 Go（CGO_ENABLED=0）编译并安装到 ~/.local/bin/reed（支持 BINDIR=... 覆盖）
make dist       # 交叉编译 6 平台归档包（.tar.gz / .zip）与 SHA256SUMS 至 dist/
make clean      # 清理 dist/ 产物目录
make uninstall  # 卸载 $(BINDIR)/reed
```

### 升级与卸载

- **升级二进制与同步项目 Skill**：重新运行上述一键安装命令即可原子替换 `reed` 二进制；在已接入的业务仓库内执行以下命令同步内嵌阶段 Skill 并自检：
  ```bash
  reed skill install --force
  reed doctor
  ```
- **卸载**：
  - macOS / Linux：`rm -f ~/.local/bin/reed`（或在源码目录运行 `make uninstall`；若曾自定义 `BINDIR`，删除对应路径下的 `reed`）
  - Windows PowerShell：`Remove-Item -Force "$env:LOCALAPPDATA\Programs\reed\bin\reed.exe"`（按需在环境变量中移除 `%LOCALAPPDATA%\Programs\reed\bin`）
  - 如需同时移除某个项目内的阶段 Skill，请在卸载二进制前于该项目根目录运行 `reed skill uninstall`。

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
