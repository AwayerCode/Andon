# Andon

Stateless GitHub Data rules CLI, single-role Loop runner, and read-only board built in pure Go (requiring only `git` and `gh`).

Andon writes no local state, cache, or lock files. GitHub Issues, PRs, Reviews, Comments, and CI are the sole source of truth, shared identically by human operators and AI Loops.

## Architecture: `Loop -> Task (Skill) -> Data`

- **Data**: GitHub Issues and PRs governed by static rules.
  - Single-dimension mutually exclusive status labels: `status::design` -> `status::implement` <-> `status::verify` -> `status::done`, plus `status::human` for escalation.
  - Orthogonal ownership labels: `claim::design`, `claim::implement`, `claim::verify`, arbitrated via Worker-ID timeline markers with `claimTimeout` stale reclaim.
  - Online rework limit (`reworkLimit`), fact-consistency checks, scope checks, and hard merge gates (`APPROVE` on current `HEAD` + green CI + no conflicts).
- **Task (Skill)**: One GitHub Issue (with YAML contract `scope`, `invariants`, `non_goals`, `acceptance`) and at most one open PR, executed using one of 3 embedded role skills (`andon-design`, `andon-implement`, `andon-verify`).
- **Loop**: Independent single-role worker (`andon loop <design|implement|verify>`) that queries eligible Issues, claims one via `claim::<role>`, injects explicit `ANDON_ROLE=<role>` into the external Agent Runtime, verifies the online outcome, and releases the claim.
- **Guardrails**: `andon hook pre-tool-use` enforces role boundaries and blocks raw `gh` bypasses using explicit `ANDON_ROLE` (`design`, `implement`, `verify`/`verify-readonly`, `verify-isolated`, or unset for human `operator`).

## Install

Install scripts verify `SHA256SUMS` and install only the single `andon` binary (never touching `~/.agents/skills/`).

```bash
# macOS / Linux (defaults to ~/.local/bin; supports ANDON_VERSION / ANDON_BINDIR)
curl -fsSL https://raw.githubusercontent.com/AwayerCode/Andon/main/deploy/install.sh | sh
```

```powershell
# Windows PowerShell 5.1 / 7+ (defaults to %LOCALAPPDATA%\Programs\andon\bin and appends to PATH)
irm https://raw.githubusercontent.com/AwayerCode/Andon/main/deploy/install.ps1 | iex
```

Prebuilt archives are published on [GitHub Releases](https://github.com/AwayerCode/Andon/releases), or build locally with `make install` (Go 1.24+).

## Project Onboarding

Run inside the target Git repository root:

```bash
andon init    # Interactive wizard (branches, reworkLimit, claimTimeout, ignore mode, per-role loops.<role>) + .agents/hooks.json + 3 role skills (pass -y for defaults)
andon doctor  # Read-only check for git/gh, andon.yaml, hook wiring, worktrees, and skill drift
```

- Project-local files (`andon.yaml`, `.agents/hooks.json`, `.agents/skills/andon-{design,implement,verify}`) stay inside the repo and never modify `~/.agents/skills/`. By default `andon init` adds a managed `# >>> andon >>>` block to `.gitignore` (configurable via `--ignore=gitignore|exclude|none`), and `andon clear` removes it symmetrically.
- `andon.yaml` holds repository settings (child worktrees fall back to the main repo root): `branches` (`dev`, `prod`), `reworkLimit`, `claimTimeout`, `loops` (`default`, `design`, `implement`, `verify` with `{agent, model, effort, timeout, interval}`), `issue`/`pr` contracts and exempt labels, plus optional `minVersion` and `worktree.cloneDirs`. See [examples/andon.yaml](examples/andon.yaml).
- Use `andon setup` to reconfigure `andon.yaml` and ignore rules without modifying `.agents/hooks.json` or skills.

## Commands

| Area | Command | Purpose |
| :--- | :--- | :--- |
| Role Loop | `andon loop <design\|implement\|verify>` | Poll, claim, inject `ANDON_ROLE`, run external Agent Runtime, verify outcome, release claim (`--once`, `--interval`, `--claim-timeout`, `--dry-run`, `--agent`, `--json`) |
| Board & Status | `andon board` / `andon status [--json] [--tui]` | Read-only 5-column Data view (`Design` / `Implement` / `Verify` / `Human` / `Done`) with explicit `status::human` recovery |
| Issues | `andon issue create / update / recover / template` | Validate YAML contract, create/update Issues, advance `status::design` -> `status::implement`, recover `status::human` |
| Pull Requests | `andon pr create / close / template` | Validate PR YAML contract and `scope` boundary, advance to `status::verify`, or merge/close after hard gates pass |
| Hook Guard | `andon hook pre-tool-use` | Stateless `.agents/hooks.json` PreToolUse guard driven by explicit `ANDON_ROLE` |
| Worktree Deps | `andon worktree setup` | Atomic CoW clone of `worktree.cloneDirs` into child worktrees |
| Onboarding | `andon init` / `andon setup` / `andon doctor` / `andon clear` | Initialize, reconfigure, diagnose, or remove project-local Andon assets |
| Maintenance | `andon update` / `andon skill install\|uninstall` / `andon guide <role>` / `andon version` | Self-update binary (SHA256-verified) and sync 3 role skills, print role skill text, or show build metadata |

All write commands support `--dry-run`.

## Upgrade & Uninstall

- **Upgrade**: Run `andon update` inside an onboarded repo to atomically update the binary (SHA256-verified from GitHub Releases) and sync the 3 project role skills via the new binary (`--version vX.Y.Z`, `--cli-only`, `--skills-only`, `--dry-run`, `--json`).
- **Uninstall**: Run `andon clear` inside a repo to remove project-local assets; remove `~/.local/bin/andon` (Windows: `%LOCALAPPDATA%\Programs\andon\bin\andon.exe`) to remove the CLI binary.

## Development & Docs

```bash
make test     # Run go vet ./... and go test -v -race ./tests/...
make install  # Build and install to ~/.local/bin/andon
make dist     # Build 6-platform release archives and SHA256SUMS into dist/
```

- Business model: [design/business-model.md](design/business-model.md)
- System design: [design/system-design.md](design/system-design.md)
- [Releases](https://github.com/AwayerCode/Andon/releases) · [MIT License](LICENSE)
