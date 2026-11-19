# ReedHarness 协作约定

本仓是 ReedHarness 的完整源码位置。ReedHarness 首版主线定位为面向软件工程的 **SWE Business Harness**，核心交付物为独立 `swe` CLI（确定性校验与交互架构视图）与六个独立 `swe-*` Skill，面向 Codex、Claude Code 等任意通用 Agent，设计以 [系统设计](docs/system-design.md) 为权威依据。`docs/` 保存设计与参考，根目录 `README.md` 保存项目介绍与快速开始，`CONTRIBUTING.md` 保存 Skill 维护与构建发布规则，`skills/` 保存六个独立 SWE Skill，`apps/swe/` 保存主线 `swe` CLI 与架构图服务，`plugins/` 保存宿主插件打包脚本；Skill 按来源加载，不编入程序。`apps/reed/` 为早期管理调度控制面实验/暂缓模块，源码目录保留但不纳入首版主线迭代与发布（如需物理删除须另行授权）。旧安装器已删除。测试与构建在本地执行，首版二进制与 Skill 包手动发布到 GitHub Releases。

## Skill 入口

执行前按需读取目标 Skill 的入口与相关资源：

- [swe-business-model](skills/swe-business-model/SKILL.md)：业务实体、行为、流程与规则。
- [swe-system-design](skills/swe-system-design/SKILL.md)：系统架构、YAML 与数据契约。
- [swe-implementation](skills/swe-implementation/SKILL.md)：生产代码与内部组装。
- [swe-testing](skills/swe-testing/SKILL.md)：统一维护所有测试产物。
- [swe-delivery](skills/swe-delivery/SKILL.md)：发布、部署与恢复。
- [swe-adoption](skills/swe-adoption/SKILL.md)：项目接入、更新与退出。

## 协作约定

先明确任务范围、权威依据和可写目录，只修改当前任务涉及的内容。任务记录统一对齐轻量 GitHub Issue，不要求配置 `reed` 控制面、GitHub Project 或嵌入式 JSON 契约。设计或修改 Skill 时保留有效方法、职责边界和检查要求，各 Skill 自带必要专业资源，不引用其他 Skill，不复制整套宿主行为规范。

按改动类型执行下列验证，检查受影响的链接、JSON、YAML 与脚本语法和工作区差异。

文档修改保留有效内容与必要依据，删除或迁移时同步清理引用。通用 Markdown 规范由全局 Skill 负责，仓库不维护通用文档检查器。

部署路径和凭据不写入共享源码。提交、推送和发布遵循用户的具体授权。

## 本地验证

首版主线统一运行 `apps/swe/scripts/verify.sh`，覆盖 `apps/swe` 的 Go 格式、竞态测试与 vet、架构图交互测试、脚本语法、六平台构建、插件打包与 DSH 集成测试；任一步失败立即退出。构建、打包和插件使用同一个版本值。开发验证需要 Node.js 18+，发布二进制不依赖 Node.js。

命令从仓库根目录执行。修改 `apps/swe/` 下 Go 代码后检查格式、运行测试与竞态检测、执行 vet，并构建六平台产物：

```bash
find apps/swe -name '*.go' -type f -print0 | xargs -0 gofmt -l
(cd apps/swe && go test -race ./...)
(cd apps/swe && go vet ./...)
apps/swe/scripts/build-release.sh
```

`gofmt -l` 应无输出。构建产物位于 `apps/swe/dist/`，不提交。`apps/swe/scripts/build-release.sh` 产出六平台独立 `swe_<os>_<arch>.tar.gz`、六个纯文本 `<skill-name>.tar.gz` 和 `SHA256SUMS`（Skill 不带二进制）；宿主插件包另由 `bash plugins/build.sh <版本>` 或 `apps/swe/scripts/verify.sh` 生成。交叉编译不代替 Windows 实际运行验证；在 Windows 上进入 `apps/swe` 执行 `go test -race ./...` 和 `go vet ./...`。

修改 Skill 后按涉及范围运行：

```bash
(cd apps/swe && go test ./internal/checks ./internal/app ./internal/workspace)
```

修改主线脚本时运行：

```bash
bash -n apps/swe/scripts/*.sh plugins/build.sh
```

修改文档后运行：

```bash
git diff --check
```

仅当任务明确涉及实验/暂缓模块 `apps/reed/` 时，才额外运行 `apps/reed/scripts/verify.sh` 或其对应的 Go 检查与构建（产物位于 `apps/reed/dist/`，不提交、不纳入首版发布）。

`skills/` 下的六个目录就是唯一事实来源，没有登记表：构建、插件打包和安装都直接读取目录与 `SKILL.md`，版本由发行标签或 commit 标识。修改内容时同步该 Skill 的 `SKILL.md` 简介，规则见 [贡献指南的 Skill 维护](CONTRIBUTING.md#skill-维护)。
