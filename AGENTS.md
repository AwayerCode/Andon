# Andon

- This repository maintains **Andon** — a pure-Go, completely stateless GitHub foundation CLI and automated verification gate (`andon`) for AI-native engineering pipelines, along with 5 declarative stage skills (`skills/andon-*`: `andon-manage` / `andon-design` / `andon-implement` / `andon-ci` / `andon-review`).
- After modifying source code, tests, or templates, you must run `make test` (`go vet ./...` and `go test -v -race ./tests/...`) and ensure everything passes before committing.
- Preserve the stateless principle: never write state, cache, or lock files into `.git/` or local directories; the sole source of truth is GitHub Issues/PRs and GitHub Projects boards.
- Maintain clear layer boundaries and zero hardcoding: Andon sits at the "engineering pipeline" layer above a single Agent Runtime/Harness; it does not build a persistent runtime or handle domain business logic. Keep the source code free of project-specific hardcoding — all project-level parameters are injected through `andon.yaml` at the target repository root.
