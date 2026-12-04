# Andon（安东）系统设计

**Andon（安东）**（CLI 命令 `andon`）是面向 AI-Native 工程 Pipeline 的纯 Go、彻底无状态 GitHub 底座 CLI 与自动验收门禁，仅依赖 `git` 与 `gh`。

其名称取自汽车总装流水线的安东（Andon）停线熔断机制：任何研发环节不达标立即亮灯拦截、当场纠偏，绝不让缺陷流向下一道工序。在系统分层上，Andon 位于单 Agent Runtime / Harness（如 Antigravity / Claude Code / Codex + 执行环境）之上的「工程 Pipeline」层，将 GitHub（数字化底座）与 IDE/Agent 宿主（生产操作端）之间的 6 环节研发闭环（定目标 Issue → 隔离开发 Source → 自动质检 CI → 独立验收 Review → 合并收口与不可变产物 Release → 反馈回流新建 Issue）固化为确定性护栏：统一承载 Issue 契约与看板管理、PR 门禁与并发收口、无头任务上下文打包、worktree CoW 依赖加速、项目级内嵌 Skill 分发、版本查询及 PreToolUse 防越权卡口。唯一状态源是 GitHub Issue/PR 与 Project 看板，不在 `.git/` 或本地目录写入任何本地状态、缓存或版本锁文件，亦不涉足具体业务内容或商业 Pipeline。

## 目录结构

```text
Andon/
├── .github/workflows/
│   ├── ci.yml              # PR / main 分支校验与 6 平台交叉编译检查
│   └── release.yml         # v*.*.* tag 发布流水线（Linux/Windows 测试、6 平台静态构建、SHA256SUMS、GitHub Release）
├── embed.go                # 零内部依赖根包（package andon），导出内嵌 SkillsFS（skills/andon-*/SKILL.md）与 ExamplesFS（examples/*）
├── cmd/andon/
│   └── main.go             # CLI 入口（init / doctor / issue / pr / task / worktree / hook / skill / guide / version，支持信号取消）
├── internal/
│   ├── initcmd/            # 项目一键接入（生成最小可用 andon.yaml、安全合并 .agents/hooks.json、装载项目级 Skill，支持 --dry-run / --force）
│   ├── doctor/             # 纯只读健康自检（git/gh、andon.yaml、可选 board 连通性、hooks.json、项目 Skill 漂移与旧版全局残留，支持 --json）
│   ├── issue/              # Issue 契约校验、建单/改单与 Project 看板实时同步
│   ├── pr/                 # PR 契约校验、APPROVE/CI 门禁、提 PR 与纯 gh+git 合并收口
│   ├── task/               # 无头任务上下文打包（implement / review，支持 --out / --json / --dry-run）
│   ├── worktree/           # 原生 git worktree 探测与并行原子 CoW 依赖克隆（setup）
│   ├── hook/               # PreToolUse 命令防绕过与四角色防越权卡口（Fast Path、最小权限默认、fail-open）
│   ├── skill/              # 项目级白名单 5 个 andon-* Skill 释放与卸载（CRLF 归一化漂移检测、冲突防半成品、--force / --dry-run）
│   └── shared/             # 根目录 andon.yaml 严格配置解析、纯 Go SemVer 比较、YAML 契约校验、gh/git 封装、构建版本信息与三级 Skill 读取
├── scripts/
│   ├── install.sh          # macOS / Linux POSIX sh 一键安装脚本（自动探测 OS/Arch、强制 SHA256 校验、原子替换单一二进制）
│   └── install.ps1         # Windows PowerShell 5.1/7+ 一键安装脚本（强制 SHA256 校验、安全替换 andon.exe、去重追加用户 PATH）
├── skills/                 # 5 个独立顶层阶段 Skill（andon-manage / andon-design / andon-implement / andon-ci / andon-review）
├── examples/               # 目标项目接入模板（andon.yaml / hooks.json）
├── docs/                   # 系统设计文档
├── tests/                  # 单元测试与回归测试
├── go.mod                  # 零额外第三方依赖（仅 cobra + yaml.v3）
├── Makefile                # install（CGO_ENABLED=0 + -ldflags 版本注入）/ uninstall / build / dist / clean / test / tidy
└── README.md
```

## 关键约束

- **零宿主耦合与职责正交**：`andon` 仅依赖 `git` 与 `gh` 处理工程 Pipeline 层的确定性护栏；单 Agent 推理、多 Agent 进程拉起、模型路由与 worktree 创建/删除生命周期统一交由底层宿主 Runtime / Harness（或 `git worktree`）负责。
- **彻底无状态**：CLI 不维护本地 JSON 注册表、版本锁或本地缓存文件；`issue`/`pr`/`task` 元数据实时查询 GitHub，`skill install` 的漂移检测仅基于目标文件与内嵌内容的 CRLF 归一化字节比对，`worktree setup` 实时通过 `git worktree list --porcelain`（经 `EvalSymlinks` 规范化）定位主仓并执行原子 CoW 克隆（macOS `cp -Rc` / Linux `cp -a --reflink=always`，失败清理临时目录 `.andon-tmp.*` 不留半成品、不建软链）。
- **单二进制内嵌资产与三级 Skill 查找**：仓库根目录 `embed.go`（`package andon`，零内部依赖）将 `skills/andon-*/SKILL.md` 与 `examples/*` 直接打入二进制；`make install` 通过 `-ldflags` 注入 `Version` / `Commit` / `Date`，由 `andon version [--json]` 输出（未注入时默认 `dev` / `none` / `unknown`）。Skill 分发彻底归口项目级 `andon skill install [--force] [--dry-run]` 与 `andon skill uninstall [--dry-run]`，仅按 5 个 `andon-*` 白名单操作当前仓库 `<repoRoot>/.agents/skills/`（全量预扫描防半成品覆盖、CRLF 归一化防 Windows 误判、卸载保留无关同级 Skill），彻底不读写全局 `~/.agents/skills/`。`shared.ReadRoleSkill` 收敛为三级读取：`ANDON_SKILL_DIR`（`<ANDON_SKILL_DIR>/andon-<role>/SKILL.md`，设置时严格读取不回退）→ 项目 `<repoRoot>/.agents/skills/andon-<role>/SKILL.md`（仅 `os.ErrNotExist` 时回退）→ 二进制内嵌 `SkillsFS` 兜底；非 Git 目录下 `andon guide` 自动回退内嵌 Skill。
- **单一配置源**：全部项目级工程治理参数（可选 `minVersion`、可选 `board` / `issue` / `pr` / `worktree.cloneDirs`）统一维护在项目根目录 `andon.yaml`（`KnownFields(true)` 严格校验，拒绝未知字段及空项/绝对路径/`..` 越界/重复/父子嵌套路径），源码零项目硬编码。其中 `minVersion` 支持纯 Go SemVer 2.0.0 比较（`dev` 本地构建不阻断，正式版本低于要求时明确提示升级）；`board` 整块省略、`null` 或 `{}` 时视为无看板模式（`issue create` / `pr close` / `task implement` 自动跳过看板同步、`issue status` 明确提示未配置看板，`hook` 正常读取自定义豁免标签），但配置了任意 `board` 子字段（半配置）时仍严格校验全部必填项。
- **单向依赖**：根包 `embed.go`（`package andon`）零内部依赖；`shared` 为底层（可读取根包 `SkillsFS`）；`hook` / `skill` / `worktree` / `issue` 仅依赖 `shared`；`initcmd` 依赖根包 `ExamplesFS`、`shared` 与 `skill`；`doctor` 依赖 `shared` 与 `issue`；`pr` 依赖 `shared` 与 `issue`；`task` 依赖 `shared`、`issue`、`pr`。
- **一键接入与只读自检**：`andon init [--target-branch <branch>] [--with-board] [--no-skills] [--force] [--dry-run]` 在落盘前全量预检 `.agents/hooks.json` 合法性/冲突及 5 个项目级 Skill 冲突（防半成品写入），仅在当前仓库写入 `andon.yaml` / 合并 `.agents/hooks.json`（注入 `andon-workflow-gate` 并保留其他无关 hook）/ 安装 `.agents/skills/andon-*`（绝不写全局 `~/.agents/skills/`），默认生成的 `andon.yaml` 均严格通过 `shared.LoadConfigFromFile`。`andon doctor [--json]` 全程纯只读无状态，通过 `exec.LookPath` 跨平台探测 `git`/`gh`（兼容 `.exe`），支持 `hooks.json` 跨平台路径与 `andon.exe` 识别、CRLF 归一化 Skill 漂移检测与旧版全局 `~/.agents/skills/andon*` 只读残留告警；阻断项（`fail`）返回非零退出码，告警项（`warn`）不阻断。
- **内置 PreToolUse 安东熔断卡口**：`.agents/hooks.json` 匹配 `run_command|edit_file|write_file` 并调用 `andon hook pre-tool-use`；不含 `gh`/`andon`/`git` 的普通命令走 Fast Path 零 I/O 放行，豁免标签通过 `payload.cwd`（为空时回退 `os.Getwd()`）向上逐层查找根目录 `andon.yaml` 延迟加载（不调用 `git rev-parse`）；角色识别彻底无状态，仅基于 stdin JSON 的 `transcriptPath` 首条 `USER_INPUT`（兼容 `transcript_path` 与压缩截断回退只读 `transcript_full.jsonl`）及 `cwd` 路径段兜底判定 `coordinator` / `implement` / `review-isolated` / `review-readonly`（审查模式采用最小权限默认：仅显式 `isolated` / 兼容旧 `new-child` 判定为 `review-isolated`，`readonly` / 兼容旧 `reuse-impl` & `current` 或未声明均判定为 `review-readonly`）；除 4 条 `gh` 防绕过 `deny` 规则与分角色越权拦截（含 `andon.exe`/`ANDON.EXE` 等大小写与跨平台后缀）外，对主协调者的 `andon pr close ... --force`（不含 `--dry-run` / `--help` / `-h`）返回 `force_ask` 强制人工确认，复合命令按 `deny > force_ask > allow` 合并，所有输入/配置异常均 fail-open 以退出码 `0` 输出合法单行 JSON。
- **跨平台静态发布与安全安装**：推送 `v*.*.*` tag 触发 `.github/workflows/release.yml`（同时支持 `workflow_dispatch` 演练构建而不发版），先在 `ubuntu-latest` 与 `windows-latest` 执行测试及安装脚本语法/AST 校验，再以 `CGO_ENABLED=0` + `-trimpath` + `-ldflags`（注入 `Version` / `Commit` / `Date`）静态交叉编译 6 目标（`darwin`/`linux` `.tar.gz` 与 `windows` `.zip`，归档顶层含可执行文件、`README.md`、`LICENSE`），在 `dist/` 生成确定顺序的 `SHA256SUMS` 并通过 `gh release create` 发布 GitHub Release（标题 `Andon ${VERSION}`）。`scripts/install.sh`（POSIX sh）与 `scripts/install.ps1`（纯 ASCII，兼容 Windows PowerShell 5.1/7+）均支持自动探测 OS/Arch、`ANDON_VERSION`、自定义安装目录（`ANDON_BINDIR` / `BINDIR`）及 `ANDON_DOWNLOAD_BASE`，安装前强制执行 `SHA256SUMS` 校验（失败中止且不破坏已有二进制），仅原子替换单一 `andon` / `andon.exe` 二进制，绝不触碰全局 `~/.agents/skills/`；升级二进制后在目标项目内通过 `andon skill install --force` 同步项目级 Skill。
