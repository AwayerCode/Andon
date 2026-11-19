# ReedHarness

> 面向软件工程的 SWE Business Harness：以确定性校验（`swe` CLI）、高带宽交互架构视图与六个独立 `swe-*` Skill，让任意通用 Agent 在工程边界内可靠交付。

ReedHarness 实现 Harness 的 Business 层，当前首版主线聚焦软件工程（SWE）。核心交付物为独立 `swe` CLI 与六个独立 `swe-*` Skill，直接面向 Codex、Claude Code、DSH 等任意通用 Agent 使用，不定位为通用多领域调度平台，也不要求部署额外控制面服务或绑定 GitHub Project。

在工程分工上，确定性检查交给代码（`swe` CLI），分析与实现交给通用 Agent，人负责制定目标、架构边界与关键拍板：

- **`swe` CLI**：提供确定性架构校验、文档与产物关系校验、Git 改动范围基线校验，单二进制、零外部语言运行时依赖。
- **交互架构图（`swe system-design preview` / `serve`）**：面向人的高带宽审查视图，直接从 `system-design.yaml` 实时渲染层级、模块与依赖关系，用于全局审视、边界确认与变更复核。
- **六个独立 `swe-*` Skill**：覆盖业务建模、系统设计、实现、测试、交付与项目接入，纯文本分发、按需单装、彼此解耦。
- **轻量任务记录**：任务与交付记录统一对齐轻量 GitHub Issue，不要求嵌入式 JSON 契约或专用调度协议。

## 当前状态

源码已完成边界拆分，见[系统设计](docs/system-design.md)：

- **`apps/swe/`（首版主线）**：独立 `swe` CLI 与交互架构图服务，支持 Go、TypeScript、C++ 源码依赖检查与多语言结构检查。
- **`skills/` 与 `plugins/`（首版主线）**：六个独立纯文本 `swe-*` Skill，以及面向 Codex、Claude Code 与 DSH 的宿主插件打包；Skill 不编入二进制。
- **`apps/reed/`（实验/暂缓模块）**：早期管理与调度控制面实验源码，当前保留目录供参考，不纳入首版快速开始、主线迭代与发布范围。

已发布的 `v0.3.0` 是旧的平台 Skill 包，不对应当前拆分架构。

## 三级渐进采用路径

项目无需一次性引入全套流程，可按当前诉求逐级接入：

| 等级 | 定位 | 引入组件 | 适用场景 |
| --- | --- | --- | --- |
| **Level 1** | 5 分钟上手 | 仅 `swe` CLI + `system-design.yaml` | 快速建立模块分层与依赖边界校验，用 `swe system-design preview` 打开交互架构图辅助人工审查 |
| **Level 2** | 单任务受控交付 | Level 1 + `swe-implementation`、`swe-testing` + `swe scope` | 用通用 Agent 承担单任务编码与测试，同时用范围基线与架构校验确定性拦截越界改动 |
| **Level 3** | 全流程严谨工程 | 六个 `swe-*` Skill 协同 + 独立会话只读审查 | 从业务建模、系统设计、实现、测试到交付的全链路工程约束，配合轻量 GitHub Issue 沉淀交付证据 |

## 检查能力与交互架构图示例

以下 `system-design.yaml` 定义两个模块：订单可以调用支付，支付不能反向依赖订单。

```yaml
schema_version: 1
source_root: src
layers:
  - id: application
    directory: application
    responsibility: 应用流程
    allowed_dependencies: []
modules:
  - id: orders
    layer: application
    directory: orders
    responsibility: 订单处理
    required_files: [service.go]
    allowed_dependencies: [payments]
  - id: payments
    layer: application
    directory: payments
    responsibility: 支付处理
    required_files: [service.go]
    allowed_dependencies: []
```

对应目录为 `src/application/orders/` 和 `src/application/payments/`，各包含一个 `service.go`。设计校验不要求源码已存在；实现检查始终要求目录和必要文件存在。当前内置 Go、TypeScript 和 C++ 适配器，只在检测到对应源码时检查导入或引用；其他语言需要新增适配器才能验证源码依赖，没有适配器时结构检查与源码依赖检查必须分开理解。

独立安装 `swe` CLI 并加入 PATH 后，在项目根目录执行：

```bash
swe system-design validate --file system-design.yaml
swe system-design check --file system-design.yaml
swe system-design preview --file system-design.yaml --expect-version <当前版本>
```

- `validate` / `check` 输出结构化 JSON：退出码 `0` 表示本次覆盖通过，`1` 表示发现违规，`2` 表示无法检查。
- `preview` 在本机回环地址启动单文件实时交互架构图并打开浏览器，随 `system-design.yaml` 变更自动刷新，供人高带宽审视分层、模块与允许依赖；多项目持续查看可使用 `swe system-design serve`。

例如项目的 Go module 为 `example.com/shop`，若支付模块导入 `example.com/shop/src/application/orders`，`check` 会报告未允许的模块依赖及文件、行号，并以退出码 `1` 结束。该违规的 JSON 诊断节选：

```json
{
  "rule": "dependency.forbidden",
  "location": "src/application/payments/service.go:2",
  "message": "payments -> orders is not allowed"
}
```

完整约束与架构图展示方法见 [YAML 模块架构](skills/swe-system-design/references/system-design/guide.md)。

## 快速开始（5 分钟体验 Level 1）

已发布的 `v0.3.0` 不能用于验证当前架构；以下直接从本仓源码构建六平台 `swe` CLI 与六个独立 Skill 文本包，安装本机 CLI 后在临时目录中 5 分钟内体验依赖校验与交互架构图预览。需要 Go 1.24+、Bash 和 tar；命令适用于 macOS / Linux。

### 1. 构建并安装本机 `swe` CLI

在仓库根目录执行，构建六平台 `swe` CLI 与纯文本 Skill 包，并将本机 CLI 加入当前终端 `PATH`：

```bash
swe_repo="$PWD"
swe_version="0.0.0-local"
apps/swe/scripts/build-release.sh "$swe_version"
swe_package="$swe_repo/apps/swe/dist/swe_$(go env GOOS)_$(go env GOARCH).tar.gz"
swe_tools="$(mktemp -d)"
tar -xzf "$swe_package" -C "$swe_tools"
export PATH="$swe_tools/swe/bin:$PATH"
swe version
```

### 2. 创建最小项目并体验校验与交互架构图

继续在同一终端执行，创建临时 Go 项目与 `system-design.yaml`，运行设计校验与实现检查：

```bash
swe_demo="$(mktemp -d)"
cd "$swe_demo"
go mod init example.com/shop
mkdir -p src/application/orders src/application/payments
printf 'package orders\n' > src/application/orders/service.go
printf 'package payments\n' > src/application/payments/service.go
cat <<'EOF' > system-design.yaml
schema_version: 1
source_root: src
layers:
  - id: application
    directory: application
    responsibility: 应用流程
    allowed_dependencies: []
modules:
  - id: orders
    layer: application
    directory: orders
    responsibility: 订单处理
    required_files: [service.go]
    allowed_dependencies: [payments]
  - id: payments
    layer: application
    directory: payments
    responsibility: 支付处理
    required_files: [service.go]
    allowed_dependencies: []
EOF
swe system-design validate --file system-design.yaml
swe system-design check --file system-design.yaml
```

两项检查应均返回退出码 `0`。接着可临时注入一条反向依赖并立即复原，体验确定性拦截与文件行号诊断：

```bash
printf 'package payments\nimport _ "example.com/shop/src/application/orders"\n' > src/application/payments/service.go
swe system-design check --file system-design.yaml || echo "blocked with exit code $?"
printf 'package payments\n' > src/application/payments/service.go
```

再启动单项目实时交互架构图预览（默认自动打开系统浏览器，并持续在前台监听 YAML 变更直至按 `Ctrl-C` 停止；附加 `--no-open` 仅禁用自动打开浏览器，服务仍在前台保持运行）：

```bash
swe system-design preview --file system-design.yaml --expect-version "$swe_version"
```

### 3. 进阶到 Level 2 / Level 3（按需加载 Skill 与范围控制）

在同一终端按 `Ctrl-C` 停止上面的预览服务后，按需将独立 Skill 文本包（仅含方法与参考资源，不含二进制）解压到项目的 `.agents/` 目录：

```bash
mkdir -p "$swe_demo/.agents"
tar -xzf "$swe_repo/apps/swe/dist/swe-implementation.tar.gz" -C "$swe_demo/.agents"
tar -xzf "$swe_repo/apps/swe/dist/swe-testing.tar.gz" -C "$swe_demo/.agents"
```

初始化 Git 仓库后，可在任务开始前用 `swe scope snapshot` 记录允许改动范围，并在交付前用 `swe scope check` 复核。在项目目录打开支持 Skill 的通用 Agent（支持 `.agents/skills/` 的宿主会自动发现，其他宿主可直接指定 `SKILL.md`），提供清晰任务指令，例如：

> 直接读取 `.agents/skills/swe-implementation/SKILL.md`，按当前 `system-design.yaml` 实现订单调用支付的最小示例。修改范围为 `src/`，保持现有架构约束，运行 `swe system-design check --file system-design.yaml` 和 Go 测试，报告结果与未验证项。

接入已有项目时，可独立安装 [swe-adoption](skills/swe-adoption/SKILL.md) 维护 CLI 检查接线、接入记录与工具生命周期。现有设计仍是权威依据，不从代码自动覆盖重建。

## 文档与贡献

- [系统设计](docs/system-design.md)：SWE Business Harness 定位、核心概念、硬规则与演进阶段。
- [应用设计](docs/app-design.md)：`swe` CLI、检查协议、交互架构图服务与暂缓模块边界。
- [分发设计](docs/distribution-design.md)：`swe` CLI、独立纯文本 Skill 与宿主插件的构建、安装、更新与卸载。
- [贡献指南](CONTRIBUTING.md)：Skill 维护、构建与发布；本地验证遵循 [AGENTS.md](AGENTS.md#本地验证)。

## 许可证

[MIT](LICENSE)
