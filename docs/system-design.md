# `reed` 系统设计

`reed` 是纯 Go、彻底无状态的 Business Harness（工程与业务治理护栏）CLI，仅依赖 `git` 与 `gh`，统一承载 Issue 契约与看板管理、PR 门禁与并发收口、无头任务上下文打包、worktree CoW 依赖加速及 PreToolUse 防越权卡口。唯一状态源是 GitHub Issue/PR 与 Project 看板，不在 `.git/` 或临时目录写入任何本地状态或缓存文件。

## 目录结构

```text
ReedHarness/
├── cmd/reed/
│   └── main.go             # CLI 入口（issue / pr / task / worktree / hook / guide，支持信号取消）
├── internal/
│   ├── issue/              # Issue 契约校验、建单/改单与 Project 看板实时同步
│   ├── pr/                 # PR 契约校验、APPROVE/CI 门禁、提 PR 与纯 gh+git 合并收口
│   ├── task/               # 无头任务上下文打包（implement / review，支持 --out / --json / --dry-run）
│   ├── worktree/           # 原生 git worktree 探测与并行原子 CoW 依赖克隆（setup）
│   ├── hook/               # PreToolUse 命令防绕过与四角色防越权卡口（Fast Path、最小权限默认、fail-open）
│   └── shared/             # 根目录 reed.yaml 严格配置解析、YAML 契约校验、gh/git 封装与三级 Skill 读取
├── skills/                 # 5 个独立顶层阶段 Skill（reed-manage / reed-design / reed-implement / reed-ci / reed-review）
├── examples/               # 目标项目接入模板（reed.yaml / hooks.json）
├── docs/                   # 系统设计文档
├── tests/                  # 单元测试与回归测试
├── go.mod
├── Makefile                # install / uninstall / install-skill / uninstall-skill / test
└── README.md
```

## 关键约束

- **零宿主耦合与职责正交**：`reed` 仅依赖 `git` 与 `gh` 处理确定性的工程护栏；多 Agent 进程拉起、模型路由与 worktree 创建/删除生命周期统一交由当前宿主（或 `git worktree`）负责。
- **彻底无状态**：CLI 不维护本地 JSON 注册表或本地缓存文件；`issue`/`pr`/`task` 元数据实时查询 GitHub，`worktree setup` 实时通过 `git worktree list --porcelain`（经 `EvalSymlinks` 规范化）定位主仓并执行原子 CoW 克隆（macOS `cp -Rc` / Linux `cp -a --reflink=always`，失败清理临时目录不留半成品、不建软链）。
- **三件套分发与三级 Skill 查找**：全局 CLI（`~/.local/bin/reed`，`make install` / `make uninstall`）+ 项目级独立阶段 Skill（5 个顶层目录 `reed-manage` / `reed-design` / `reed-implement` / `reed-ci` / `reed-review`，最终归口目标项目 `.agents/skills/reed-*`；`make install-skill` / `make uninstall-skill` 需显式指定 `SKILLS_DIR`，仅按 5 个 `reed-*` 白名单操作，禁止默认写入或批量删除 `~/.agents/skills/`）+ 项目根目录唯一配置 `reed.yaml`。`shared.ReadRoleSkill` 按 `REED_SKILL_DIR`（`<REED_SKILL_DIR>/reed-<role>/SKILL.md`，设置时严格读取不回退）→ 项目 `.agents/skills/reed-<role>/SKILL.md`（仅 `ErrNotExist` 时回退）→ 全局 `~/.agents/skills/reed-<role>/SKILL.md`（过渡回退）顺序读取；`reed guide` 在非 Git 目录下同样可回退读取全局过渡路径。
- **单一配置源**：全部纯业务治理参数（`board` / `issue` / `pr` / `worktree.cloneDirs`）统一维护在项目根目录 `reed.yaml`（`KnownFields(true)` 严格校验，拒绝未知字段及空项/绝对路径/`..` 越界/重复/父子嵌套路径），源码零项目硬编码。
- **单向依赖**：`shared` 为底层；`hook` 仅依赖 `shared`；`issue` 依赖 `shared`；`pr` 依赖 `shared` 与 `issue`；`task` 依赖 `shared`、`issue`、`pr`；`worktree` 仅依赖 `shared`。
- **内置 PreToolUse 卡口**：`.agents/hooks.json` 匹配 `run_command|edit_file|write_file` 并调用 `reed hook pre-tool-use`；不含 `gh`/`reed`/`git` 的普通命令走 Fast Path 零 I/O 放行，豁免标签通过 `payload.cwd`（为空时回退 `os.Getwd()`）向上逐层查找根目录 `reed.yaml` 延迟加载（不调用 `git rev-parse`）；角色识别彻底无状态，仅基于 stdin JSON 的 `transcriptPath` 首条 `USER_INPUT`（兼容 `transcript_path` 与压缩截断回退只读 `transcript_full.jsonl`）及 `cwd` 路径段兜底判定 `coordinator` / `implement` / `review-isolated` / `review-readonly`（审查模式采用最小权限默认：仅显式 `isolated` / 兼容旧 `new-child` 判定为 `review-isolated`，`readonly` / 兼容旧 `reuse-impl` & `current` 或未声明均判定为 `review-readonly`）；除 4 条 `gh` 防绕过 `deny` 规则与分角色越权拦截外，对主协调者的 `reed pr close ... --force`（不含 `--dry-run` / `--help` / `-h`）返回 `force_ask` 强制人工确认，复合命令按 `deny > force_ask > allow` 合并，所有输入/配置异常均 fail-open 以退出码 `0` 输出合法单行 JSON。
