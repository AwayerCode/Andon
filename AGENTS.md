# Andon

- This repository maintains **Andon** — a pure-Go, stateless GitHub Data rules CLI, independent single-role Loop runner (`andon loop <design|implement|verify>`), read-only Data board (`andon board` / `andon status --tui`), explicit `ANDON_ROLE` PreToolUse hook guard, and 3 embedded role skills (`skills/andon-design`, `skills/andon-implement`, `skills/andon-verify`).
- Architecture follows `Loop -> Task (Skill) -> Data` (see `design/business-model.md` and `design/system-design.md`): single-dimension mutually exclusive `status::*` labels (`status::design`, `status::implement`, `status::verify`, `status::done`, `status::human`), orthogonal `claim::<role>` ownership labels with Worker-ID timeline arbitration and `claimTimeout` stale reclaim, and online `reworkLimit` enforcement.
- After modifying source code, tests, skills, or templates, run `make test` (`go vet ./...` and `go test -v -race ./tests/...`) and verify everything passes before committing.
- Preserve statelessness: never write state, cache, or lock files into `.git/` or local directories; GitHub Issues, PRs, Reviews, Comments, and CI are the sole source of truth.
- Keep package boundaries one-way and free of project-specific hardcoding: repository parameters (`branches`, `reworkLimit`, `claimTimeout`, `loops.<role>`, `issue`/`pr` contracts, `worktree.cloneDirs`, `minVersion`) are injected solely through `andon.yaml` at the repository root.
- Follow `.agents/skills/write-clearly/SKILL.md` by default for all conversation replies and documentation writing.
