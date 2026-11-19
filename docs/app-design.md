# 应用设计

## 定位与当前状态

本文负责主线应用 `swe` CLI 的模块职责、检查协议、交互架构图服务与运行约束。SWE Business Harness 定位、核心概念与硬规则以[系统设计](system-design.md)为准；构建、安装与宿主打包见[分发设计](distribution-design.md)。

`apps/swe/` 是首版唯一主线应用，提供确定性校验与交互架构视图（`preview` / `serve` / `render`），面向 Codex、Claude Code、DSH 等任意通用 Agent 直接调用，不依赖任何额外控制面服务，也不要求绑定 GitHub Project、嵌入式 JSON 契约或专用宿主调度协议。`apps/reed/` 已收敛移出首版主线并标记为实验/暂缓模块（源码目录保留，见文末边界说明）。

## 模块职责与依赖

| 组成 | 职责 | 公开能力与边界 |
| --- | --- | --- |
| `swe` CLI | 专业检查 | 文档、架构 YAML、产物关系、目录与文件归属、源码语言依赖（Go / TypeScript / C++）及 Git 改动范围检查 |
| `swe` CLI | 交互架构展示 | 设计发现、诊断与实时交互渲染（`preview` 单文件预览、`serve` 多项目服务、`render` 静态导出），作为面向人的高带宽审查视图 |
| SWE Skills | 专业能力 | 六个独立纯文本 Skill，组织知识、方法、参考 Schema 与工具用法，供任意通用 Agent 按任务按需选用 |
| 宿主插件 | 宿主适配 | 组合六个独立 Skill、`swe` CLI 与 Codex / Claude Code / DSH 宿主入口，不改变单 Skill 独立边界 |
| 通用 Agent | 执行与审查 | 按任务读取 Skill 并调用 `swe` CLI，负责规划、实现、测试与独立会话只读审查 |

`swe` 是无状态、零外部语言运行时依赖的单二进制工具（范围检查需本地 `git`），不依赖外部控制面或数据库。`apps/swe/` 与实验/暂缓模块 `apps/reed/` 之间无 Go 源码依赖，各自维护独立构建与验证脚本。

## 代码归属

- `apps/swe/internal/app/`：命令入口、参数解析、请求校验与输出协议。
- `apps/swe/internal/checks/`：文档格式、产物关系与结构检查规则及生成 Schema。
- `apps/swe/internal/workspace/`：文件读取、输入稳定性观察与 Git 改动范围基线/只读指纹检查。
- `apps/swe/internal/systemdesign/`：YAML 架构校验、目录/文件归属检查、Go / TypeScript / C++ 语言适配器、架构图布局路由及交互 HTML 服务。
- `apps/swe/resources/`：工具自有 JSON Schema 权威来源（通过 `go generate ./...` 编入二进制）。
- `apps/swe/internal/skillpackage/`：独立 CLI 平台包、纯文本 Skill 包与 `SHA256SUMS` 打包工具。
- `skills/` 与 `plugins/`：六个独立 SWE Skill 唯一源码来源与宿主插件打包脚本。
- `apps/reed/`：早期管理调度控制面实验源码目录，当前暂缓迭代、保留不删。

## Skill 来源与分发边界

`skills/` 下的六个目录是领域 Skill 的唯一源码来源，独立纯文本 Skill 包与宿主插件均从同一来源构建，不维护第二份可编辑副本。已移除 Skill 编译内嵌绑定，`swe` 不承担 Skill 目录管理，也不提供 `skills list/read`。`go generate ./...` 只生成 `apps/swe/` 工具自有 Schema。

各 Skill 目录自带参考 Schema 与 CLI 约定副本以保持单 Skill 独立闭包；自动化测试校验其与 `apps/swe/resources/` 及本文档中对应 CLI 章节的一致性，拒绝漂移。

## 检查职责

领域 Skill 定义方法、产物所有权与判断标准，项目设计提供具体规则，CLI 检查已编码约束，项目测试和运行工具提供行为证据。CLI 不选择任务顺序、不授予写入权限，也不以退出码证明整个任务完成。

## 选择检查

| 任务对象 | 检查 | 结论边界 |
| --- | --- | --- |
| 业务模型 | `documents --kind business-model` | 格式与本地链接，抽象与规则仍由领域判断 |
| YAML 层／模块设计 | `system-design validate`，局部层设计加 `--profile layers` | Schema、引用、路径冲突与声明依赖，不要求代码已存在 |
| YAML 设计视图 | `system-design preview` / `serve` / `render` | preview 提供单项目实时交互视图（默认打开浏览器）；serve 提供固定地址多项目实时服务，供浏览器与 DSH 架构页签接入；render 仅用于离线导出；均不代表实现验收 |
| YAML 下的生产代码或测试 | `system-design check` | 当前 YAML 作用域的目录与文件归属、必要文件始终检查；源码依赖按匹配到的语言适配器检查，当前内置 Go、TypeScript 和 C++ |
| Markdown 系统设计及协议 | `documents`、`design` | 约定格式与显式关系，不等同 YAML 检查 |
| Markdown 代码映射 | `structure` | 显式位置与入口，不解析源码依赖 |
| 测试设计 | `documents --kind test-design`、`artifacts --kind test` | 风险、场景显式引用；断言与行为由测试验证 |
| 任意领域写入／只读审查 | `scope snapshot/check` 或 `scope readonly` | Git 工作区范围与指纹，不是权限隔离 |
| 构建、测试与部署 | 项目已有工具 | CLI 不替代语言工具、测试执行器和部署平台 |

YAML 文件统一命名 `system-design.yaml`，每份只负责所在目录；`list` 只发现作用域，不解析或校验 YAML 内容，成功不代表设计合法；`--file` 单独检查，`validate/check --all` 批量检查。父级排除子设计目录，越界声明和已识别的本地跨作用域导入报错；隐藏目录及依赖目录也参与作用域发现，仅排除 Git 元数据；具体规则和 Go workspace 限制见 [作用域规范](../skills/swe-system-design/references/system-design/guide.md#发现与目录作用域)。

只运行与当前对象相关的检查。YAML 项目不为满足旧 `design` 或 `structure` 命令复制 Markdown 架构表格。独立协议可运行 `documents --kind interface-protocol`，YAML 与协议的关联目前需要人工核对。`check` 的结构结论与源码依赖结论分开理解：没有语言适配器不等于结构检查失败，但导入或引用关系仍未验证；检测到语言但适配器无法可靠解析时返回无法检查。不支持的 workspace、构建结构或关系说明不当作通过。

## 命令入口

以下 `<CLI>` 指 PATH 中独立安装的 `swe`，所有命令显式指定目标根目录，文件一般使用相对项目路径。

```bash
<CLI> version
<CLI> documents --root <项目根目录> --kind business-model --file <模型路径>
<CLI> system-design list --root <项目根目录>
<CLI> system-design validate --root <项目根目录> --all
<CLI> system-design check --root <项目根目录> --all
<CLI> system-design validate --root <项目根目录> --file <YAML路径>
<CLI> system-design validate --root <项目根目录> --file <YAML路径> --profile layers
<CLI> system-design check --root <项目根目录> --file <YAML路径>
<CLI> system-design preview --root <项目根目录> --file <YAML路径> --expect-version <固定版本>
<CLI> system-design render --root <项目根目录> --file <YAML路径>
<CLI> design --root <项目根目录> --system-design <Markdown路径> --interface-protocol <协议路径>
<CLI> structure --root <项目根目录> --design <Markdown路径> --scope <相对路径>
<CLI> documents --root <项目根目录> --kind test-design --file <测试设计路径>
<CLI> artifacts --root <项目根目录> --kind test --file <测试设计路径>
```

CLI 中已有交互文档检查能力保留兼容。渲染写入项目文件是架构领域的明确写入动作，须纳入范围，使用临时输出成功后替换，避免错误诊断覆盖原图；用户请求查看时的目标选择、项目外缓存、多图汇总与宿主打开统一遵循[查看与展示流程](../skills/swe-system-design/references/system-design/guide.md#查看与展示流程)；`render` 与 `serve` 不负责启动浏览器，`preview` 默认打开系统浏览器（可用 `--no-open` 禁用）。

## 范围与结果

范围命令只验证实际文件边界，不授予权限。混合源码目录不能直接作为代码或测试的整目录写入范围；共享配置条目需要差异复核，CLI 目前只做到文件粒度。

```bash
<CLI> scope snapshot --root <Git根目录> --baseline <项目外全新文件> --allow-file <相对路径>
<CLI> scope check --root <Git根目录> --baseline <原文件>
<CLI> scope readonly --root <Git根目录>
<CLI> scope readonly --root <Git根目录> --expected <完整原指纹>
```

`allow-file` 或 `allow-dir` 可重复，不能通过扩大原基线消除违规。范围检查需要 Git，包含跟踪与非忽略文件和子模块，显式可写范围还覆盖其忽略文件；不初始化或拉取子模块，不允许父仓范围跨入子模块。

退出码 0 表示本次覆盖通过，1 表示违规，2 表示无法检查。`documents/design/artifacts/structure` 可由 JSON 协议版本 2 的 `check --request` 调用，结果数组为 `checks`，每项包含 `status`、`diagnostics`、`evidence` 和 `coverage`，`unverified` 为可选字段。输入观察不是原子快照。

`system-design` 是独立入口，单份检查及参数、文件读取等失败使用 `swe-system-design-v1` 结果，包含设计摘要、诊断、观察依赖和覆盖边界；它没有旧请求的输入稳定性复核，应在静止工作区运行。`render` 成功输出 HTML，检查或生成失败输出同一架构 JSON；输出通道自身不可写时只能以退出码 2 报告，不能保证诊断可送达。必须同时检查退出码。未能完整读取设计时 `design_sha256` 为空。`scope` 也使用独立格式。不要按一套 JSON 字段解析全部命令，不把工具成功扩大为语义、行为或部署完成。

列表与批量结果使用 `swe-system-design-batch-v1`，`scopes` 列出作用域。`list` 的 `results` 固定为空数组；`validate/check --all` 的 `results` 与 `scopes` 数量、顺序及作用域身份一一对应，包含失败报告；某份失败仍检查其余文件，整体退出码优先为 2、其次 1、全部通过才为 0。未发现 YAML 返回 2。单份报告的 `scope` 标明实际目录及排除的子作用域；`--root` 不能扩大单份 YAML 的范围。

批量输出的 `discovery_issues` 记录无法读取的路径，检查继续执行其余分支，整体返回 2。边界不确定的作用域标为 `unavailable`。`check` 在没有匹配语言适配器时可以返回结构通过，同时必须在 `unverified` 中说明源码依赖未检查。Go 适配器的本地模块定位错误不能当作外部依赖，只有能确定归属的导入继续检查。

递归遍历不跟随遇到的目录符号链接。显式 `--root` 及 `--file` 的父目录会解析到真实目录，报告使用真实路径；这不允许 YAML 内的源码路径借符号链接越界，也不接受 YAML 文件本身为符号链接。

## 架构展示服务

本节记录 `swe` 交互架构图服务（`preview`、`serve` 与 `render`）的协议与安全约束。交互架构图是面向人的高带宽审查视图，直接以项目仓库中的 `system-design.yaml` 为唯一数据源，实时展示层级、模块、职责与允许依赖关系，辅助全局审视与边界确认。

多项目持续服务使用固定端口 `127.0.0.1:47831` 与 `/reed/` 兼容路由，供独立浏览器及 DSH 宿主架构页签接入。

### 运行模式与访问边界

| 入口 | 用途 | 行为 |
| --- | --- | --- |
| `system-design preview --file <YAML> --expect-version <版本>` | 单项目快速高带宽审查 | 在随机回环端口启动单文件实时交互架构图，默认打开浏览器并随 YAML 变更自动刷新（`--no-open` 仅输出本机 URL） |
| `system-design serve --root <工作区> --expect-version <版本>` | 多项目持续实时展示与宿主接入 | 固定监听 `127.0.0.1:47831`，按工作区发现多个项目并持续运行 |
| `system-design render --file <YAML>` | 分享、归档、离线查看 | 标准输出独立 HTML，随后退出 |

三种模式共用 YAML 校验与渲染核心。服务默认只读，不提供文件修改接口；YAML 是唯一持久化架构数据源，生成的页面或缓存不成为权威来源。

使用 `serve` 时，访问 `http://127.0.0.1:47831/reed/` 查看工作区项目列表。`--root` 是允许访问的目录边界；其下多个包含 `system-design.yaml` 的目录共用同一服务。端口占用时明确失败，不更换端口。独立服务的终端使用 `Ctrl-C` 停止。

服务仅监听 IPv4 回环地址，检查 Host、请求方法和跨站访问。项目路径解析后不能越出工作区，不提供任意磁盘 HTML 或目录文件服务。

### 路由与宿主协议

Go 提供 `/reed/`、`/reed/health`、`/reed/resolve`、`/reed/view`、`/reed/state` 固定路由。前端提交会话目录，由 Go 解析真实路径并验证工作区边界，返回项目 URL 供同源 iframe 展示。工作区外的会话返回错误，不扩大授权范围。Go 服务只允许同源嵌入，单文件预览禁止嵌入；代理必须保留 CSP 和缓存策略。

复用前核对服务类型、CLI 版本与工作区，不接管不匹配的服务。独立服务发生版本或工作区冲突时明确报错，由其使用者停止。

### 所有权与生命周期

服务区分启动者与复用者。宿主管理的服务使用 `--parent-stdin`，宿主退出关闭管道或异常退出导致管道断开时，Go 停止服务；复用者不停止独立服务。升级后由新插件启动新版本，旧版本退出期间短暂重试。插件管理的服务停止期间，独立浏览器页面显示断连提示，新服务启动后继续重试。

### 实时更新与编辑

页面每秒请求状态，内容变化后整页刷新；校验失败或连接中断时提示旧图失效，恢复后继续更新。状态请求保留项目标识，多个项目不会串图。首次打开即无效的 YAML 返回诊断，修复后需重新打开页面。

后期页面编辑由 Go 提供保存接口，包含保存前校验、版本冲突检查和草稿管理。有未保存草稿时不能直接整页刷新。当前阶段保持只读视图，不提前实现编辑接口。

## 实验与暂缓模块边界（`apps/reed`）

`apps/reed/` 保存早期探索的管理调度控制面实验源码（独立于 `apps/swe/`，使用 `apps/reed/README.md` 记录其配置、GitHub Project 绑定、`reed-goal` / `reed-task` 嵌入式 JSON 契约与 `reed-agent-v1` 协议）。

为在首版聚焦 SWE 核心交付，`apps/reed/` 暂缓迭代并移出首版主线与发布范围：

- 源码目录保留不物理删除，如需删除须另行授权。
- `swe` CLI、六个独立 `swe-*` Skill 与宿主插件不依赖 `apps/reed/`，无需启动控制面即可独立运行。
- 涉及 `apps/reed/` 的协议与说明见 [reed 使用说明](../apps/reed/README.md)，不作为首版主线前提。

## 验收与扩展边界

首版主线的本地开发验证由 `apps/swe/scripts/verify.sh` 统一覆盖，包括 `apps/swe` 的 Go 格式、竞态测试与 vet、架构图交互逻辑测试、脚本语法检查、六平台交叉构建、纯文本 Skill 与宿主插件打包，以及 DSH 插件集成测试；文档一致性测试校验 Skill 参考副本与 `apps/swe/resources/`、本文档及分发设计对应章节的一致性。

交叉编译与本地自动化测试不代替目标平台实机验收、浏览器真实渲染核验以及真实公开项目的端到端交付验收；发布说明须如实标明实机覆盖范围与未实机验证平台。

更多语言适配器（如 TypeScript 前端/Electron 边界规则、Go 后端模块与契约规则）、交互式行为流可视化及是否重启轻量调度能力，均基于真实项目交付反馈按需扩展。
