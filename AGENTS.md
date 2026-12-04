# Andon（安东）

- 本仓库维护 **Andon（安东）**——面向 AI-Native 工程 Pipeline 的纯 Go、彻底无状态 GitHub 底座 CLI 与自动验收门禁（`andon`），及其配套 5 个声明式阶段 Skill（`skills/andon-*`：`andon-manage` / `andon-design` / `andon-implement` / `andon-ci` / `andon-review`）。
- 修改源码、测试或模板后，提交前必须运行 `make test`（`go vet ./...` 与 `go test -v -race ./tests/...`）并确保全绿。
- 保持彻底无状态原则：不在 `.git/` 或本地目录写入状态/缓存/锁文件，唯一状态源为 GitHub Issue/PR 与 Project 看板。
- 保持职责边界与零硬编码：Andon 位于单 Agent Runtime/Harness 之上的「工程 Pipeline」层，不造常驻 Runtime、不涉足具体业务内容；源码零特定项目硬编码，所有项目级参数统一通过目标项目根目录 `andon.yaml` 注入。
