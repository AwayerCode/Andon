package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

const (
	hooksGateKey        = "andon-workflow-gate"
	defaultHooksMatcher = "run_command|edit_file|write_file"
	defaultHooksTimeout = 10
	defaultTargetBranch = "main"
	defaultBoardOwner   = "your-org-or-user"
)

// OnboardOptions configures an `andon init` run.
type OnboardOptions struct {
	RepoRoot       string
	TargetBranch   string
	ProdBranch     string
	Auto           *shared.AutoConfig
	Ignore         IgnoreMode
	WithBoard      bool
	NoSkills       bool
	Force          bool
	DryRun         bool
	HookOS         string
	HookBinaryPath string
}

// ConfigRenderSpec specifies all configurable fields rendered into a generated andon.yaml.
type ConfigRenderSpec struct {
	DevBranch  string
	ProdBranch string
	Auto       shared.AutoConfig
	WithBoard  bool
	BoardOwner string
}

// DefaultInitAutoConfig returns the default auto pipeline configuration used by non-interactive `andon init`.
func DefaultInitAutoConfig() shared.AutoConfig {
	return shared.AutoConfig{
		Parallel: 2,
		Default: shared.AgentRoleConfig{
			Agent: "agy",
		},
	}
}

// FileAction describes a planned or executed file operation for andon.yaml or .agents/hooks.json.
type FileAction struct {
	Name   string       `json:"name"`
	Path   string       `json:"path"`
	Status ActionStatus `json:"status"`
	Detail string       `json:"detail,omitempty"`
}

// OnboardResult summarizes an `andon init` run or `--dry-run` plan.
type OnboardResult struct {
	DryRun       bool                `json:"dryRun"`
	Force        bool                `json:"force"`
	WithBoard    bool                `json:"withBoard"`
	NoSkills     bool                `json:"noSkills"`
	RepoRoot     string              `json:"repoRoot"`
	TargetBranch string              `json:"targetBranch"`
	BoardOwner   string              `json:"boardOwner,omitempty"`
	Config       FileAction          `json:"config"`
	Ignore       *FileAction         `json:"ignore,omitempty"`
	Hooks        FileAction          `json:"hooks"`
	Skills       *SkillInstallResult `json:"skills,omitempty"`
	Conflicts    []string            `json:"conflicts,omitempty"`
}

// Onboard plans and (unless DryRun is true) executes project onboarding in a Git repository.
// All conflict and JSON validity checks run before any file is written to disk so a failure
// never leaves half-written onboarding artifacts.
func Onboard(ctx context.Context, opts OnboardOptions) (*OnboardResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		var err error
		repoRoot, err = shared.RepoRoot()
		if err != nil {
			return nil, fmt.Errorf("andon init must be run inside a Git repository: %w", err)
		}
	}
	repoRoot = filepath.Clean(repoRoot)

	targetBranch := detectTargetBranch(ctx, repoRoot, opts.TargetBranch)
	prodBranch := strings.TrimSpace(opts.ProdBranch)
	if prodBranch == "" {
		prodBranch = defaultTargetBranch
	}
	autoCfg := DefaultInitAutoConfig()
	if opts.Auto != nil {
		autoCfg = *opts.Auto
		if autoCfg.Parallel <= 0 {
			autoCfg.Parallel = 2
		}
	}
	var boardOwner string
	if opts.WithBoard {
		boardOwner = detectBoardOwner(ctx, repoRoot)
	}

	res := &OnboardResult{
		DryRun:       opts.DryRun,
		Force:        opts.Force,
		WithBoard:    opts.WithBoard,
		NoSkills:     opts.NoSkills,
		RepoRoot:     repoRoot,
		TargetBranch: targetBranch,
		BoardOwner:   boardOwner,
	}

	ignoreMode, err := ParseIgnoreMode(string(opts.Ignore))
	if err != nil {
		return nil, err
	}

	// 1. Plan andon.yaml (project-local pipeline configuration)
	configPath := filepath.Join(repoRoot, "andon.yaml")
	configContent := RenderConfigYAMLWithSpec(ConfigRenderSpec{
		DevBranch:  targetBranch,
		ProdBranch: prodBranch,
		Auto:       autoCfg,
		WithBoard:  opts.WithBoard,
		BoardOwner: boardOwner,
	})
	configAction, err := planConfigFile(configPath, opts.Force)
	if err != nil {
		return nil, err
	}
	res.Config = configAction

	// 1b. Plan ignore rules (.gitignore / .git/info/exclude / none)
	ignoreAction, ignoreContent, err := planIgnoreFile(ctx, repoRoot, ignoreMode)
	if err != nil {
		return nil, err
	}
	res.Ignore = &ignoreAction

	// 2. Plan .agents/hooks.json (strictly validates existing JSON before any write)
	hookOS := strings.TrimSpace(opts.HookOS)
	if hookOS == "" {
		hookOS = runtime.GOOS
	}
	hookBin := strings.TrimSpace(opts.HookBinaryPath)
	if hookBin == "" {
		hookBin = resolveHookBinaryPath(hookOS)
	}
	hooksPath := filepath.Join(repoRoot, ".agents", "hooks.json")
	hooksAction, hooksContent, hooksConflict, err := planHooksFile(hooksPath, opts.Force, hookOS, hookBin)
	if err != nil {
		return nil, err
	}
	res.Hooks = hooksAction
	if hooksConflict {
		res.Conflicts = append(res.Conflicts, hooksPath)
	}

	// 3. Pre-check 5 project-level skills via dry-run so conflicts abort before any write
	if !opts.NoSkills {
		skillPlan, err := InstallSkills(repoRoot, opts.Force, true)
		if err != nil {
			return nil, err
		}
		res.Skills = skillPlan
		res.Conflicts = append(res.Conflicts, skillPlan.Conflicts...)
	}

	if opts.DryRun {
		return res, nil
	}

	if len(res.Conflicts) > 0 {
		return res, fmt.Errorf(
			"detected %d modified onboarding asset conflict(s); aborted writes to avoid partial state (pass --force to overwrite):\n  - %s",
			len(res.Conflicts),
			strings.Join(res.Conflicts, "\n  - "),
		)
	}

	// 4. Execute writes
	if res.Config.Status == StatusCreated || res.Config.Status == StatusUpdated {
		if err := os.WriteFile(configPath, []byte(configContent), 0o644); err != nil {
			return nil, fmt.Errorf("failed to write %s: %w", configPath, err)
		}
	}

	if res.Ignore != nil && (res.Ignore.Status == StatusCreated || res.Ignore.Status == StatusMerged || res.Ignore.Status == StatusUpdated) {
		if err := os.MkdirAll(filepath.Dir(res.Ignore.Path), 0o755); err != nil {
			return nil, fmt.Errorf("failed to create directory %s: %w", filepath.Dir(res.Ignore.Path), err)
		}
		if err := os.WriteFile(res.Ignore.Path, ignoreContent, 0o644); err != nil {
			return nil, fmt.Errorf("failed to write %s: %w", res.Ignore.Path, err)
		}
	}

	if res.Hooks.Status == StatusCreated || res.Hooks.Status == StatusMerged || res.Hooks.Status == StatusUpdated {
		if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
			return nil, fmt.Errorf("failed to create directory %s: %w", filepath.Dir(hooksPath), err)
		}
		if err := os.WriteFile(hooksPath, hooksContent, 0o644); err != nil {
			return nil, fmt.Errorf("failed to write %s: %w", hooksPath, err)
		}
	}

	if !opts.NoSkills {
		skillRes, err := InstallSkills(repoRoot, opts.Force, false)
		if err != nil {
			return nil, err
		}
		res.Skills = skillRes
	}

	return res, nil
}

func detectTargetBranch(ctx context.Context, repoRoot, explicit string) string {
	if b := strings.TrimSpace(explicit); b != "" {
		return b
	}
	if out, _, err := shared.RunCommand(ctx, repoRoot, "git", "symbolic-ref", "refs/remotes/origin/HEAD"); err == nil {
		trimmed := strings.TrimSpace(out)
		const prefix = "refs/remotes/origin/"
		if strings.HasPrefix(trimmed, prefix) {
			if branch := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix)); branch != "" {
				return branch
			}
		}
	}
	if current := strings.TrimSpace(shared.CurrentBranch(ctx, repoRoot)); current != "" {
		return current
	}
	return defaultTargetBranch
}

func detectBoardOwner(ctx context.Context, repoRoot string) string {
	type repoView struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	view, err := shared.RunJSON[repoView](ctx, repoRoot, "gh", "repo", "view", "--json", "owner")
	if err == nil {
		if login := strings.TrimSpace(view.Owner.Login); login != "" {
			return login
		}
	}
	return defaultBoardOwner
}

func planConfigFile(configPath string, force bool) (FileAction, error) {
	info, err := os.Stat(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return FileAction{
			Name:   "andon.yaml",
			Path:   configPath,
			Status: StatusCreated,
		}, nil
	case err != nil:
		return FileAction{}, fmt.Errorf("failed to inspect %s: %w", configPath, err)
	case info.IsDir():
		return FileAction{}, fmt.Errorf("target path %s is a directory, expected a file", configPath)
	case force:
		return FileAction{
			Name:   "andon.yaml",
			Path:   configPath,
			Status: StatusUpdated,
			Detail: "Force-overwriting existing andon.yaml",
		}, nil
	default:
		return FileAction{
			Name:   "andon.yaml",
			Path:   configPath,
			Status: StatusSkipped,
			Detail: "andon.yaml already exists; preserving existing config (pass --force to overwrite)",
		}, nil
	}
}

// BuildPreToolUseHookCommand renders a platform-native, entry-level fail-open
// shell command invoking `andon hook pre-tool-use`.
func BuildPreToolUseHookCommand(goos, binaryPath string) string {
	targetOS := strings.TrimSpace(goos)
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	bin := strings.TrimSpace(binaryPath)

	if strings.EqualFold(targetOS, "windows") {
		if bin != "" && !strings.ContainsAny(bin, "\"\r\n\x00&|<>^)%!") {
			return fmt.Sprintf(
				`if exist "%s" ("%s" hook pre-tool-use) else (where andon.exe >nul 2>nul && (andon.exe hook pre-tool-use) || (echo {"decision":"allow"}))`,
				bin, bin,
			)
		}
		return `where andon.exe >nul 2>nul && (andon.exe hook pre-tool-use) || (echo {"decision":"allow"})`
	}

	if bin != "" && !strings.ContainsAny(bin, "\r\n\x00") {
		quoted := "'" + strings.ReplaceAll(bin, "'", `'\''`) + "'"
		return fmt.Sprintf(
			`PATH="$HOME/.local/bin:$PATH"; if [ -x %s ]; then exec %s hook pre-tool-use; elif command -v andon >/dev/null 2>&1; then exec andon hook pre-tool-use; else printf '{"decision":"allow"}\n'; fi`,
			quoted, quoted,
		)
	}
	return `PATH="$HOME/.local/bin:$PATH"; if command -v andon >/dev/null 2>&1; then exec andon hook pre-tool-use; else printf '{"decision":"allow"}\n'; fi`
}

func resolveHookBinaryPath(goos string) string {
	targetOS := strings.TrimSpace(goos)
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && strings.TrimSpace(resolved) != "" {
			exe = resolved
		}
		exe = filepath.Clean(exe)
		base := strings.ToLower(crossPlatformBase(exe))
		if base == "andon" || base == "andon.exe" {
			return exe
		}
	}
	lookup := "andon"
	if strings.EqualFold(targetOS, "windows") {
		lookup = "andon.exe"
	}
	if found, err := exec.LookPath(lookup); err == nil && strings.TrimSpace(found) != "" {
		if resolved, rErr := filepath.EvalSymlinks(found); rErr == nil && strings.TrimSpace(resolved) != "" {
			found = resolved
		}
		return filepath.Clean(found)
	}
	return ""
}

func buildHooksGateEntry(goos, binaryPath string) map[string]any {
	return map[string]any{
		"PreToolUse": []any{
			map[string]any{
				"matcher": defaultHooksMatcher,
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": BuildPreToolUseHookCommand(goos, binaryPath),
						"timeout": defaultHooksTimeout,
					},
				},
			},
		},
	}
}

func planHooksFile(hooksPath string, force bool, goos, binaryPath string) (FileAction, []byte, bool, error) {
	templateGate := buildHooksGateEntry(goos, binaryPath)

	existingBytes, err := os.ReadFile(hooksPath)
	if errors.Is(err, os.ErrNotExist) {
		out, encErr := marshalPrettyJSON(map[string]any{hooksGateKey: templateGate})
		if encErr != nil {
			return FileAction{}, nil, false, fmt.Errorf("failed to serialize hooks.json: %w", encErr)
		}
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusCreated,
		}, out, false, nil
	}
	if err != nil {
		return FileAction{}, nil, false, fmt.Errorf("failed to read %s: %w", hooksPath, err)
	}

	existingMap, err := decodeJSONObject(existingBytes, hooksPath)
	if err != nil {
		return FileAction{}, nil, false, fmt.Errorf("%w (original file left unmodified)", err)
	}

	existingGate, exists := existingMap[hooksGateKey]
	if !exists {
		existingMap[hooksGateKey] = templateGate
		out, encErr := marshalPrettyJSON(existingMap)
		if encErr != nil {
			return FileAction{}, nil, false, fmt.Errorf("failed to serialize merged %s: %w", hooksPath, encErr)
		}
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusMerged,
			Detail: "Preserved existing hook config and merged " + hooksGateKey,
		}, out, false, nil
	}

	equal, err := jsonValuesEqual(existingGate, templateGate)
	if err != nil {
		return FileAction{}, nil, false, fmt.Errorf("failed to compare %s in %s: %w", hooksGateKey, hooksPath, err)
	}
	if equal {
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusUnchanged,
		}, nil, false, nil
	}

	if !force {
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusConflict,
			Detail: fmt.Sprintf("Existing %s differs from template; refusing overwrite (pass --force to update)", hooksGateKey),
		}, nil, true, nil
	}

	existingMap[hooksGateKey] = templateGate
	out, encErr := marshalPrettyJSON(existingMap)
	if encErr != nil {
		return FileAction{}, nil, false, fmt.Errorf("failed to serialize updated %s: %w", hooksPath, encErr)
	}
	return FileAction{
		Name:   ".agents/hooks.json",
		Path:   hooksPath,
		Status: StatusUpdated,
		Detail: "Preserved other hook configs and force-updated " + hooksGateKey,
	}, out, false, nil
}

func jsonValuesEqual(a, b any) (bool, error) {
	ba, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	var va, vb any
	if err := json.Unmarshal(ba, &va); err != nil {
		return false, err
	}
	if err := json.Unmarshal(bb, &vb); err != nil {
		return false, err
	}
	return reflect.DeepEqual(va, vb), nil
}

func marshalPrettyJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderConfigYAML renders a minimal valid andon.yaml that passes shared.LoadConfigFromFile.
func RenderConfigYAML(targetBranch string, withBoard bool, boardOwner string) string {
	return RenderConfigYAMLWithSpec(ConfigRenderSpec{
		DevBranch:  targetBranch,
		ProdBranch: defaultTargetBranch,
		Auto:       DefaultInitAutoConfig(),
		WithBoard:  withBoard,
		BoardOwner: boardOwner,
	})
}

// RenderConfigYAMLWithSpec renders a valid andon.yaml from explicit branch, auto, and board settings.
func RenderConfigYAMLWithSpec(spec ConfigRenderSpec) string {
	devBranch := strings.TrimSpace(spec.DevBranch)
	if devBranch == "" {
		devBranch = defaultTargetBranch
	}
	prodBranch := strings.TrimSpace(spec.ProdBranch)
	if prodBranch == "" {
		prodBranch = defaultTargetBranch
	}
	owner := strings.TrimSpace(spec.BoardOwner)
	if owner == "" {
		owner = defaultBoardOwner
	}
	parallel := spec.Auto.Parallel
	if parallel <= 0 {
		parallel = 2
	}

	var b strings.Builder
	b.WriteString("# Andon project pipeline configuration\n\n")
	b.WriteString("branches:\n")
	fmt.Fprintf(&b, "  dev: %s\n", formatYAMLScalar(devBranch))
	fmt.Fprintf(&b, "  prod: %s\n\n", formatYAMLScalar(prodBranch))

	b.WriteString("auto:\n")
	fmt.Fprintf(&b, "  parallel: %d\n", parallel)
	b.WriteString("  default:\n")
	fmt.Fprintf(&b, "    agent: %s\n", formatYAMLScalar(strings.TrimSpace(spec.Auto.Default.Agent)))
	fmt.Fprintf(&b, "    model: %s\n", formatYAMLScalar(strings.TrimSpace(spec.Auto.Default.Model)))
	fmt.Fprintf(&b, "    effort: %s\n", formatYAMLScalar(strings.TrimSpace(spec.Auto.Default.Effort)))
	b.WriteString("  stages:\n")
	writeStageRoleYAML(&b, "implement", spec.Auto.Stages.Implement)
	writeStageRoleYAML(&b, "fix", spec.Auto.Stages.Fix)
	writeStageRoleYAML(&b, "review", spec.Auto.Stages.Review)

	if spec.WithBoard {
		b.WriteString("\nboard:\n")
		fmt.Fprintf(&b, "  owner: %s\n", formatYAMLScalar(owner))
		b.WriteString("  projectNumber: 1\n")
		b.WriteString("  statusField: Status\n")
		b.WriteString("  statuses:\n")
		b.WriteString("    todo: Todo\n")
		b.WriteString("    in-progress: In Progress\n")
		b.WriteString("    done: Done\n")
	}

	b.WriteString("\n# Optional: relative dependency directories to CoW-clone via `andon worktree setup`\n")
	b.WriteString("# worktree:\n")
	b.WriteString("#   cloneDirs: [node_modules]\n")
	return b.String()
}

func writeStageRoleYAML(b *strings.Builder, name string, role shared.AgentRoleConfig) {
	fmt.Fprintf(b, "    %s:\n", name)
	fmt.Fprintf(b, "      agent: %s\n", formatYAMLScalar(strings.TrimSpace(role.Agent)))
	fmt.Fprintf(b, "      model: %s\n", formatYAMLScalar(strings.TrimSpace(role.Model)))
	fmt.Fprintf(b, "      effort: %s\n", formatYAMLScalar(strings.TrimSpace(role.Effort)))
}

func formatYAMLScalar(s string) string {
	lower := strings.ToLower(s)
	switch lower {
	case "", "true", "false", "yes", "no", "on", "off", "null", "~", "y", "n":
		return strconv.Quote(s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == '/'
		if !ok {
			return strconv.Quote(s)
		}
	}
	// Avoid leading dash or dot being ambiguous in YAML or pure numeric strings
	if s[0] == '-' || s[0] == '.' {
		return strconv.Quote(s)
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return strconv.Quote(s)
	}
	return s
}
