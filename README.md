# Andon

> A stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines.

Named after the automotive assembly-line Andon cord: whenever any engineering stage falls short of quality gates, it stops the line immediately and blocks defects from flowing downstream. Shipped as a single pure-Go binary (requiring only `git` and `gh`), Andon builds no daemon runtime and writes no local state — turning the delivery loop between GitHub (foundation) and Agent/IDE hosts (operators) into deterministic guardrails.

## Install

Install scripts enforce `SHA256SUMS` verification and **install only the single `andon` binary**, never modifying global `~/.agents/skills/`.

```bash
# macOS / Linux (defaults to ~/.local/bin; supports ANDON_VERSION / ANDON_BINDIR)
curl -fsSL https://raw.githubusercontent.com/AwayerCode/Andon/main/deploy/install.sh | sh
```

```powershell
# Windows PowerShell 5.1 / 7+ (defaults to %LOCALAPPDATA%\Programs\andon\bin and appends to PATH)
irm https://raw.githubusercontent.com/AwayerCode/Andon/main/deploy/install.ps1 | iex
```

Prebuilt archives are also available on [GitHub Releases](https://github.com/AwayerCode/Andon/releases), or build from source with `make install` (Go 1.24+).

## Project Onboarding

Run two commands at the root of your target repository:

```bash
andon init    # Generate andon.yaml, safely merge .agents/hooks.json, install 5 project skills
andon doctor  # Read-only health check for git/gh, andon.yaml, hook wiring, worktrees, and skill drift
```

- `andon.yaml` is your single project pipeline configuration (committed at repository root, with automatic main-repo fallback for child worktrees): configure `branches` (`dev` / `prod`), `auto` (`parallel`, `default`, and per-stage `implement` / `fix` / `review` `{agent, model, effort}`), and optional `board` / `worktree.cloneDirs` (see [examples/andon.yaml](examples/andon.yaml)).
- All 5 stage skills (`andon-{manage,design,implement,ci,review}`) are embedded in the binary and installed into `.agents/skills/` for per-project governance.

## Core Commands

| Stage | Command | Purpose |
| :--- | :--- | :--- |
| Define Goal | `andon issue create / update / status` | Validate Issue YAML contract, create/update issues, optionally sync board |
| Implement | `andon task implement <issue#>` | Generate headless implementation packet (inlines `andon-implement`) |
| Speed Up Deps | `andon worktree setup` | Atomic parallel CoW clone of `cloneDirs` in child worktrees |
| Open PR | `andon pr create` | Validate PR YAML contract and target configured branch |
| Review | `andon task review <issue#> <pr#>` | Generate full or incremental review packet (inlines `andon-review`) |
| Merge & Close | `andon pr close <issue#> <pr#>` | Verify `APPROVE` + green CI, then merge, close issue, mark Done, clean branch |
| Guardrails | `andon hook pre-tool-use` | `.agents/hooks.json` PreToolUse gate against raw `gh` bypasses and role violations |
| Live Board | `andon auto` | Interactive TUI task whiteboard (`ON`/`PAUSE`/`OFF` + `CLEAR`, dev-branch gate, per-stage models, auto-close on `dev`) |
| Status | `andon status [--json]` | Fast read-only table/JSON overview of open Issues, PRs, stages, and scope conflicts |
| Upgrade | `andon update` | Self-update the CLI binary (SHA256-verified) and sync project `.agents/skills/andon-*` in one step |
| Utilities | `andon guide <role>` / `andon version` | Print stage guidelines (falls back to embedded outside git) / show version |

All write commands support `--dry-run` preview.

## Upgrade & Uninstall

- **Upgrade**: Run `andon update` inside an onboarded repo to atomically update the `andon` binary (SHA256-verified from GitHub Releases) and sync all 5 project skills via the new binary in one step (supports `--version vX.Y.Z`, `--cli-only`, `--skills-only`, `--dry-run`, `--json`). You can also re-run the install script manually and sync skills with `andon skill install --force && andon doctor`.
- **Uninstall**: Remove `~/.local/bin/andon` (on Windows, `%LOCALAPPDATA%\Programs\andon\bin\andon.exe`); inside a repo, run `andon skill uninstall` first.

## Development & Docs

```bash
make test     # Run go vet ./... and go test -v -race ./tests/...
make install  # Build and install to ~/.local/bin/andon
make dist     # Build 6-platform release archives and SHA256SUMS into dist/
```

Full architecture, layer boundaries, and design constraints: [design/system-design.md](design/system-design.md) · [Releases](https://github.com/AwayerCode/Andon/releases) · [MIT License](LICENSE)
