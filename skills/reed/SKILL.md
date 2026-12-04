---
name: reed
description: 软件工程全流程治理入口：区分控制面（manage）与流水线执行阶段（design / implement / ci / review），统一通过全局 reed CLI 与项目根目录 reed.yaml 驱动执行。
---

# Reed 工程总入口

本目录仅维护纯声明式的「编排控制面 + 流水线四阶段」子 Skill，按当前任务按需加载：

### 编排控制面（调度与状态机）
- **编排与生命周期管理（建单/任务打包/门禁/收口）**：[manage/SKILL.md](./manage/SKILL.md)（`reed-manage`）

### 工程流水线阶段（由控制面串行驱动）
1. **设计阶段（新建/修改 Issue）**：[design/SKILL.md](./design/SKILL.md)（`reed-design`）
2. **开发阶段（`reed task implement` 自动内联）**：[implement/SKILL.md](./implement/SKILL.md)（`reed-implement`）
3. **CI 质检阶段（设计/改 CI、排红灯、沉淀自动检查时加载）**：[ci/SKILL.md](./ci/SKILL.md)（`reed-ci`）
4. **验收阶段（`reed task review` 自动内联）**：[review/SKILL.md](./review/SKILL.md)（`reed-review`）

三件套分发模型：全局 CLI（`~/.local/bin/reed`，`make install` / `make uninstall`）+ 全局/项目可覆盖 Skill（`~/.agents/skills/reed/`，`make install-skill` / `make uninstall-skill`）+ 项目根目录唯一配置 `reed.yaml`。
