# 分发设计

## 目标与当前状态

本文负责首版主线产物 `swe` CLI、六个独立纯文本 Skill 和宿主插件的构建、打包、安装、更新与卸载。系统职责与阶段见[系统设计](system-design.md)，命令、结果协议与交互架构展示服务约束见[应用设计](app-design.md)。

当前源码提供独立 `swe` CLI、六个纯文本 `swe-*` Skill 包、六平台插件验证包、Codex 和 Claude 清单，以及 DSH 架构页签适配。`apps/reed/` 已标记为实验/暂缓模块，不纳入首版发布与分发主线；当前尚未发布新架构产物到 GitHub Releases 或宿主市场，宿主实机安装仍需验收。

插件市场作为宿主内的正式安装、更新入口，独立 `swe` 二进制与纯文本 Skill 包仍可单独下载使用。本文的包名、路径与安装命令对应当前源码构建，不表示旧 Release（`v0.3.0`）已包含这些产物。

## 首版产物与依赖

| 产物 | 目标内容与依赖 |
| --- | --- |
| `swe` CLI | 独立 SWE 确定性校验与交互架构视图（`preview` / `serve` / `render`）；单二进制、零外部语言运行时依赖，不内嵌 SWE Skill |
| SWE Skill 文本包 | 六个独立 `<skill-name>.tar.gz` 纯文本包，自包含专业方法、模板与参考 Schema，不含二进制，彼此解耦 |
| SWE 宿主插件 | 组合六个 SWE Skills、`swe` CLI 与 Codex / Claude Code / DSH 宿主适配；使用者无需安装任何额外控制面服务 |

`skills/` 保持唯一 Skill 源码来源，纯文本 Skill 包与宿主插件均从同一来源打包，不维护第二份可编辑副本。构建、打包和生成清单可使用同一版本值，但不能以同号代替运行时工具版本与结果协议兼容检查。

旧 `v0.3.0` 平台包与旧 `reed` 检查包已由独立 `swe` CLI 和六个独立 Skill 文本包替代，不是行为兼容升级；原有检查调用统一迁至 `swe`。实验/暂缓模块 `apps/reed/` 如单独构建，仅在其独立目录维护，不纳入首版分发清单。

## 当前产物组成与来源

| 产物 | 内容与边界 |
| --- | --- |
| 独立二进制 | `swe` 独立六平台构建（macOS / Linux / Windows 的 amd64 与 arm64），不内嵌领域 Skill |
| 纯文本 Skill 包 | 每个 Skill 自包含知识、方法、模板与参考 Schema，不携带二进制，不依赖其他 Skill |
| 宿主插件 | 组合六个 Skill、独立工具目录中的 `swe` 二进制与宿主适配；二进制不放进 Skill 目录 |

仓库 `skills/` 下的六个目录是 Skill 的唯一源码来源；构建脚本与插件打包直接读取目录与 `SKILL.md`，不维护登记表或第二份源码。插件组合不改变单 Skill 的独立资源边界。

## 安装与版本

CLI 独立发行 `swe_<os>_<arch>.tar.gz`，归档包含 `swe/bin/` 与版本摘要清单。校验发行摘要后将二进制目录加入 PATH，通过 `swe version` 确认版本；Windows 使用 `swe.exe`。Skill 是独立纯文本包，不携带二进制，也不绑定其他 Skill 的版本。项目记录所用 CLI 版本与来源；进行中的范围基线继续使用创建它的工具，不通过升级重建基线掩盖改动。

Skill 可从独立的 `<skill-name>.tar.gz` 文本包解压到临时目录，核对内容后将选定的 `skills/<skill-name>/` 放入宿主的 Skill 目录。插件管理的资源通过宿主更新，不覆盖宿主管理目录。CLI 缺失或版本不兼容时报告无法检查，按项目约定安装独立 CLI。

## 当前构建、版本与市场接入

从仓库根目录运行：

```bash
bash plugins/build.sh 0.1.0
```

版本为无 `v` 前缀的 SemVer。复用独立 CLI 六平台构建及六个纯文本 Skill 包，输出 `apps/swe/dist/reed-plugin_<系统>_<架构>.tar.gz`，展开目录在 `apps/swe/dist/plugins/<版本>/<平台>/`。包内 `runtime.json` 固定 CLI 版本与摘要。

Codex、Claude 清单由相同版本生成，均引用 `./skills/`，各平台验证包包含完整运行资源。两个市场的平台选择及实际安装仍需验证，不能将构建成功描述为市场可安装。

DSH npm 主包位于构建目录的 `dsh-reed/`，六个平台子包为 `dsh-reed-<系统>-<架构>/`。主包以固定版本的 `optionalDependencies` 选择平台，安装脚本校验子包 SHA-256 后将二进制放入独立工具目录并向宿主暴露命令；插件版本不与 CLI 版本绑定，`runtime.json` 自带 CLI 版本由服务启动时核对。禁用安装脚本时需显式运行包内 `node install.mjs`。发布顺序为六个子包、主包、市场登记；本地平台验证归档不是六次同名 npm 发布。

接口依据见 [Codex 插件打包](https://developers.openai.com/plugins/build/plugins)、[Claude 插件清单](https://code.claude.com/docs/en/plugins-reference)和 [DSH Skill 注册接口](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/skill/skill/src/index.ts)。

构建、打包与生成清单使用同一次发行的版本值；现有协议允许 Skill、插件与 CLI 独立演进，不意味着每次发行必须人为指定不同版本。运行时实际使用的 CLI 版本与摘要由 `runtime.json` 明确记录，服务复用按应用设计核对。

工具包与插件内部工具路径使用 `swe`、`tools/swe/`。插件产品名 `reed-plugin`、`dsh-reed` 及兼容架构路由 `/reed/` 保留，避免同时改变已有宿主身份；它们对应 `swe` 宿主插件与交互架构服务，不代表 `apps/reed/` 控制面服务。

实验/暂缓模块 `apps/reed/` 如单独维护，其独立构建脚本位于 `apps/reed/scripts/build-release.sh`，产物输出在 `apps/reed/dist/`，不纳入首版发布与分发清单。

## 当前 DSH 宿主接入

插件通过 `skills.register` 分别注册六个 `swe-*` 入口，不注册总协调入口。每个 Skill 从自身目录加载必要文档和参考 Schema，彼此无依赖；宿主将独立 CLI 暴露为 `swe` 命令。

插件通过 `webServer` 注册并代理[应用设计定义的固定路由](app-design.md#路由与宿主协议)，前端使用 Go 返回的项目 URL 展示同源 iframe。插件配置 `root` 为项目共同工作区；未配置时使用 DSH 进程工作目录。

```yaml
- insert:
    - id: reed
      name: dsh-reed
      config:
        root: /absolute/workspace
```

插件首次收到请求时连接服务，未启动时调用包内 CLI。复用、启动和关闭遵循[服务所有权与生命周期](app-design.md#所有权与生命周期)。插件卸载只注销自己注册的 Skill、路由与自己启动的服务。

## 迁移、更新与卸载

插件管理的资源通过宿主更新和卸载，独立安装不覆盖宿主管理目录。独立 `swe` 二进制按发行摘要校验后替换；移除独立安装时只清理其二进制与 PATH 配置，不清理业务项目的架构设计、任务记录或交付产物。

从旧版 `v0.3.0` 平台包或旧 `reed` 检查二进制迁移时，区分工具二进制、纯文本 Skill 与项目自有设计文件：更新工具入口及 PATH 为 `swe` 后核对 `swe version`，不凭包名相同认定兼容，不删除用户项目产物。

独立二进制和纯文本 Skill 包提供本地可验证的获取方式，插件调用链由集成测试验证。市场尚未验收时不能把市场安装作为唯一替代入口，也不能将本地验证包描述为市场可安装。旧安装器不再保留；进行中的范围基线继续使用创建它的工具，不得借升级重建基线掩盖改动。

## 待验证事项

1. `swe` 六平台独立包、六个纯文本 Skill 包及 Codex / Claude Code / DSH 宿主插件在目标平台上的本机实机安装、覆盖更新与卸载验收（交叉构建不代替实机验收）。
2. 首版正式 GitHub Release 发布后的远端下载、SHA-256 校验与 `swe version` / `runtime.json` 核验。
3. Codex、Claude Code 插件市场的平台选择与实机安装流程。
