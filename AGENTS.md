# ReedHarness

- 本仓库维护纯 Go、彻底无状态的工程治理护栏 CLI（`reed`）及其配套声明式阶段 Skill（`skills/reed-*`：`reed-manage` / `reed-design` / `reed-implement` / `reed-ci` / `reed-review`）。
- 修改源码、测试或模板后，提交前必须运行 `make test`（`go vet ./...` 与 `go test -v -race ./tests/...`）并确保全绿。
- 保持彻底无状态原则：不在 `.git/` 或本地目录写入状态/缓存/锁文件，唯一状态源为 GitHub Issue/PR 与 Project 看板。
- 保持源码零特定业务项目硬编码，所有项目级治理参数统一通过目标项目根目录 `reed.yaml` 注入。
