# Andon（安东）

> **Stateless GitHub engineering pipeline CLI & deterministic gates for AI-Native teams.**
>
> 面向 AI-Native 工程 Pipeline 的无状态 GitHub 底座 CLI 与自动验收门禁。

**Andon（安东）** 取自汽车总装流水线的安灯 / 安东停线熔断机制：任何研发环节不达标立即亮灯拦截、当场纠偏，绝不让缺陷流向下一道工序。

Andon 是一个纯 Go、彻底无状态的单二进制 CLI（`andon`，仅依赖 `git` 与 `gh`），采用「全局单二进制 CLI（内嵌阶段 Skill 与接入模板）+ 项目级独立阶段 Skill（`.agents/skills/andon-*`）+ 项目根目录 `andon.yaml`」三件套分发模型，将 GitHub 数字化底座与 IDE/Agent 生产操作端之间的多角色研发闭环固化为确定性工程护栏。

## 定位与三层边界

在 AI-Native 研发体系中，工具栈天然分为三层，**Andon 专注位于中间的「工程 Pipeline」层**：

| 层级 | 职责边界 | 代表形态 |
| :--- | :--- | :--- |
| **业务与商业 Pipeline** | 具体产品功能、运营内容、客户交付与业务决策 | 目标项目自身业务代码与工作流 |
| **工程 Pipeline（Andon 所在层）** | 以 GitHub 为唯一真相源，通过确定性契约校验、无头任务打包、PreToolUse 防越权卡口与自动验收门禁，串联多角色 Agent 的研发闭环 | **Andon（`andon` CLI + `andon.yaml` + `.agents/skills/andon-*`）** |
| **单 Agent Runtime / Harness** | 模型推理、单次会话工具执行、沙箱隔离、多进程调度与 worktree 生命周期 | Antigravity / Claude Code / Codex + 执行环境 |

**明确的非目标**：
- **不造常驻 Runtime**：不接管模型路由、不管理子 Agent 进程或守护服务，完全零宿主绑定。
- **彻底无状态**：不在 `.git/` 或本地磁盘写入状态文件、缓存或版本锁，GitHub Issue / PR / CI / Project 看板是唯一状态真相源。
- **不涉足具体业务内容**：源码零业务项目硬编码，全部项目级治理参数通过目标项目根目录 `andon.yaml` 注入。

## 6 环节工程 Pipeline 闭环映射

| 环节 | 目标 | 确定性门禁与承载能力 |
| :--- | :--- | :--- |
| **1. 定目标（Issue）** | 收敛实证充分、边界清晰、可独立验收的权威任务单 | `andon issue create` / `update` / `status` + `andon-design` / `andon-manage`；强校验顶部 YAML 契约（`scope` / `invariants` / `non_goals` / `acceptance`）并可选同步 GitHub Project 看板 |
| **2. 隔离开发（Source）** | 在独立工作区严格按 `scope` 与红线实现并自测 | `andon task implement`（校验 `OPEN` 与契约，输出纯净无头任务包）+ `andon worktree setup`（原子 CoW 依赖加速）+ `andon-implement` + PreToolUse 四角色防越权卡口 |
| **3. 自动质检（CI）** | 云端干净环境执行第一道离线机械质检 | GitHub Actions（`vet` / `test` / `build` / 契约边界检查）+ `andon-ci`；拒绝抖动检查与伪造绿灯 |
| **4. 独立验收（Review）** | 全新干净上下文脱离实现惯性执行对抗审查 | `andon task review`（并行校验契约、防无新提交空转、自动识别全量/增量复审、内联客观快照，禁止夹带主观总结）+ `andon-review`；`readonly` 模式下物理拦截文件写入与切分支 |
| **5. 合并收口与不可变产物（Close & Release）** | 只有全部门禁亮绿才允许合入主干并产出可追溯产物 | `andon pr close`（校验 PR 契约、Issue 配对、匹配当前 HEAD 的结构化 `APPROVE` 与 CI 全绿 → 合并、关单、看板置 Done、清分支）、`andon pr merge`（非任务/发版 PR）、标签触发不可变 Release 产物 |
| **6. 反馈回流（Feedback Loop）** | 让每次故障与打回成为下一轮确定性护栏 | Review 或线上发现的可复现缺陷沉淀为 CI 自动检查（`andon-ci`），新需求或修复拆分为新的权威 Issue 回到环节 1 |

## 安装与卸载

安装脚本与预编译包**仅安装单一 `andon` 二进制文件**，并在落盘前强制校验 `SHA256SUMS`（校验失败直接中止且不破坏已有二进制），**绝不写入全局 `~/.agents/skills/`**。

### macOS / Linux 一键安装

```bash
curl -fsSL https://raw.githubusercontent.com/AwayerCode/Andon/main/scripts/install.sh | sh
```

可选环境变量（安装目录优先读取 `ANDON_BINDIR`，回退 `BINDIR`，默认 `~/.local/bin`）：

```bash
# 指定版本与安装目录
curl -fsSL https://raw.githubusercontent.com/AwayerCode/Andon/main/scripts/install.sh | ANDON_VERSION=v0.5.0 ANDON_BINDIR=/usr/local/bin sh
```

### Windows (PowerShell) 一键安装

兼容 Windows PowerShell 5.1 与 PowerShell 7+（默认安装至 `%LOCALAPPDATA%\Programs\andon\bin` 并自动追加至用户 `PATH`）：

```powershell
irm https://raw.githubusercontent.com/AwayerCode/Andon/main/scripts/install.ps1 | iex
```

可选环境变量：

```powershell
$env:ANDON_VERSION = "v0.5.0"
$env:ANDON_BINDIR  = "$env:LOCALAPPDATA\Programs\andon\bin"
irm https://raw.githubusercontent.com/AwayerCode/Andon/main/scripts/install.ps1 | iex
```

### 通过 `go install` 安装

需已安装 Go 1.24+：

```bash
go install github.com/AwayerCode/Andon/cmd/andon@latest
```

### GitHub Release 手动安装

1. 前往 [GitHub Releases](https://github.com/AwayerCode/Andon/releases) 下载对应平台归档包与 `SHA256SUMS`：
   - macOS / Linux：`andon_<version>_<darwin|linux>_<amd64|arm64>.tar.gz`
   - Windows：`andon_<version>_windows_<amd64|arm64>.zip`
2. 校验 SHA256 校验和：
   - macOS / Linux：`sha256sum -c SHA256SUMS --ignore-missing`（或 `shasum -a 256 -c SHA256SUMS --ignore-missing`）
   - Windows PowerShell：`(Get-FileHash .\andon_<version>_windows_amd64.zip -Algorithm SHA256).Hash` 并与 `SHA256SUMS` 对应行比对
3. 解压并将 `andon`（或 `andon.exe`）放入 `PATH` 目录，运行 `andon version` 验证。

### 源码构建、测试与本地打包

```bash
make test       # 运行 go vet 与全量单元测试（-race）
make install    # 纯 Go（CGO_ENABLED=0）编译并安装到 ~/.local/bin/andon（支持 BINDIR=... 覆盖）
make dist       # 交叉编译 6 平台归档包（.tar.gz / .zip）与 SHA256SUMS 至 dist/
make clean      # 清理 dist/ 产物目录
make uninstall  # 卸载 $(BINDIR)/andon
```

### 升级与卸载

- **升级二进制与同步项目 Skill**：重新运行上述一键安装命令即可原子替换 `andon` 二进制；在已接入的目标仓库内执行以下命令同步内嵌阶段 Skill 并自检：
  ```bash
  andon skill install --force
  andon doctor
  ```
- **卸载**：
  - macOS / Linux：`rm -f ~/.local/bin/andon`（或在源码目录运行 `make uninstall`；若曾自定义 `ANDON_BINDIR` / `BINDIR`，删除对应路径下的 `andon`）
  - Windows PowerShell：`Remove-Item -Force "$env:LOCALAPPDATA\Programs\andon\bin\andon.exe"`（按需在环境变量中移除 `%LOCALAPPDATA%\Programs\andon\bin`）
  - 如需同时移除某个项目内的阶段 Skill，请在卸载二进制前于该项目根目录运行 `andon skill uninstall`。

## 项目接入

在目标项目 Git 仓库根目录执行一条命令即可完成一键接入，并随时执行只读健康自检：

```bash
andon init [--target-branch <branch>] [--with-board] [--no-skills] [--force] [--dry-run]
andon doctor [--json]
```

接入生成/维护的文件如下（参考 [examples/andon.yaml](examples/andon.yaml) 与 [examples/hooks.json](examples/hooks.json)）：

1. **`andon.yaml`**：`andon init` 自动探测 `origin/HEAD`（回退当前分支或 `main`）作为 `pr.targetBranch`，默认生成零看板最小配置（附注释示例；传 `--with-board` 启用看板段并尽力预填 `gh` 仓库 `owner`），已存在时默认保留跳过（`--force` 覆盖）。支持可选 `minVersion`（SemVer 2.0.0 最低 CLI 版本约束，`dev` 本地构建不阻断）、可选 `board`（整块省略或 `board: {}` 自动跳过看板同步，半配置仍严格校验）、Issue/PR 契约必填字段、豁免标签与 `worktree.cloneDirs`。
2. **`.agents/hooks.json`**：接入 `PreToolUse` 卡口，调用 `andon hook pre-tool-use`。`andon init` 仅安全合并注入 `andon-workflow-gate` 并保留其他无关 hook 配置；已有不同内容的 `andon-workflow-gate` 默认拒绝覆盖并提示 `--force`（全量预检防半成品写入），原文件 JSON 非法时明确报错不破坏原文件。
3. **阶段 Skill**：`skills/` 下维护 5 个独立顶层 Skill（`andon-manage` / `andon-design` / `andon-implement` / `andon-ci` / `andon-review`），并内嵌于 `andon` 二进制。`andon init` 默认（可用 `--no-skills` 跳过）或 `andon skill install` 将 5 个白名单 `andon-*` Skill 释放到 `<repoRoot>/.agents/skills/`（绝不读写全局 `~/.agents/skills/`）；目标文件存在人工修改时（CRLF 归一化比对）默认拒绝覆盖并提示 `--force`。CLI 按 `ANDON_SKILL_DIR` → 项目级 `.agents/skills/andon-<role>/SKILL.md` → 二进制内嵌 `SkillsFS` 顺序读取，非 Git 目录下 `andon guide` 自动回退内嵌 Skill。
4. **只读自检（`andon doctor [--json]`）**：纯只读检查 `git`/`gh` 可用性与登录态、`andon.yaml` 合法性、可选 `board` 看板连通性、`.agents/hooks.json` 接入状态（兼容 `andon` / `andon.exe`）、项目级 `.agents/skills/andon-*` 完整性与 CRLF 归一化漂移检测，以及旧版全局 `~/.agents/skills/andon*` 残留提醒（阻断项失败返回非零退出码，告警项不阻断）。

## 常用命令

```bash
andon init [--target-branch <branch>] [--with-board] [--no-skills] [--force] [--dry-run]
andon doctor [--json]
andon version [--json]
andon skill install [--force] [--dry-run]
andon skill uninstall [--dry-run]
andon guide design|implement|ci|review|manage
andon issue create --title "<title>" --body-file <path> [--label <l>] [--status todo]
andon issue update <issue#> --body-file <path>
andon issue status <issue#> [todo|in-progress|done]
andon pr create --title "<title>" --body-file <path> [--base dev]
andon pr close <issue#> <pr#> [--force]
andon pr merge <pr#> [--merge|--squash]
andon task implement <issue#> [--out <path>] [--json] [--dry-run]
andon task review <issue#> <pr#> [--since <commit-sha>] [--workspace readonly|isolated] [--out <path>] [--json] [--dry-run]
andon worktree setup [--dry-run]
andon hook pre-tool-use  # 供 .agents/hooks.json PreToolUse 通过 stdin 调用
```

所有写操作子命令均支持 `--dry-run` 预览。详细架构与约束见 [docs/system-design.md](docs/system-design.md)。

## 许可证

[MIT](LICENSE)
