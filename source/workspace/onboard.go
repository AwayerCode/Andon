package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	andon "github.com/AwayerCode/Andon"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	hooksGateKey        = "andon-workflow-gate"
	defaultTargetBranch = "main"
	defaultBoardOwner   = "your-org-or-user"
)

// OnboardOptions configures an `andon init` run.
type OnboardOptions struct {
	RepoRoot     string
	TargetBranch string
	WithBoard    bool
	NoSkills     bool
	Force        bool
	DryRun       bool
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
	GitIgnore    FileAction          `json:"gitIgnore,omitempty"`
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

	// 1. Plan andon.yaml + .gitignore entry (andon.yaml is personal local config, not committed)
	configPath := filepath.Join(repoRoot, "andon.yaml")
	configContent := RenderConfigYAML(targetBranch, opts.WithBoard, boardOwner)
	configAction, err := planConfigFile(configPath, opts.Force)
	if err != nil {
		return nil, err
	}
	res.Config = configAction

	gitIgnorePath := filepath.Join(repoRoot, ".gitignore")
	gitIgnoreAction, gitIgnoreContent, err := planGitIgnoreFile(gitIgnorePath)
	if err != nil {
		return nil, err
	}
	res.GitIgnore = gitIgnoreAction

	// 2. Plan .agents/hooks.json (strictly validates existing JSON before any write)
	hooksPath := filepath.Join(repoRoot, ".agents", "hooks.json")
	hooksAction, hooksContent, hooksConflict, err := planHooksFile(hooksPath, opts.Force)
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
	if res.GitIgnore.Status == StatusCreated || res.GitIgnore.Status == StatusMerged {
		if err := os.WriteFile(gitIgnorePath, gitIgnoreContent, 0o644); err != nil {
			return nil, fmt.Errorf("failed to write %s: %w", gitIgnorePath, err)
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

func planHooksFile(hooksPath string, force bool) (FileAction, []byte, bool, error) {
	templateBytes, err := andon.ExamplesFS.ReadFile("examples/hooks.json")
	if err != nil {
		return FileAction{}, nil, false, fmt.Errorf("failed to read embedded template examples/hooks.json: %w", err)
	}
	templateMap, err := decodeJSONObject(templateBytes, "examples/hooks.json")
	if err != nil {
		return FileAction{}, nil, false, err
	}
	templateGate, ok := templateMap[hooksGateKey]
	if !ok {
		return FileAction{}, nil, false, fmt.Errorf("embedded template examples/hooks.json is missing key %q", hooksGateKey)
	}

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

func planGitIgnoreFile(gitIgnorePath string) (FileAction, []byte, error) {
	raw, err := os.ReadFile(gitIgnorePath)
	if errors.Is(err, os.ErrNotExist) {
		return FileAction{
			Name:   ".gitignore",
			Path:   gitIgnorePath,
			Status: StatusCreated,
			Detail: "Added andon.yaml (personal local config)",
		}, []byte("andon.yaml\n"), nil
	}
	if err != nil {
		return FileAction{}, nil, fmt.Errorf("failed to read %s: %w", gitIgnorePath, err)
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "andon.yaml" || trimmed == "/andon.yaml" {
			return FileAction{
				Name:   ".gitignore",
				Path:   gitIgnorePath,
				Status: StatusUnchanged,
			}, nil, nil
		}
	}
	var buf bytes.Buffer
	buf.Write(raw)
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString("andon.yaml\n")
	return FileAction{
		Name:   ".gitignore",
		Path:   gitIgnorePath,
		Status: StatusMerged,
		Detail: "Added andon.yaml (personal local config)",
	}, buf.Bytes(), nil
}

// RenderConfigYAML renders a minimal valid andon.yaml that passes shared.LoadConfigFromFile.
func RenderConfigYAML(targetBranch string, withBoard bool, boardOwner string) string {
	branch := strings.TrimSpace(targetBranch)
	if branch == "" {
		branch = defaultTargetBranch
	}
	owner := strings.TrimSpace(boardOwner)
	if owner == "" {
		owner = defaultBoardOwner
	}

	var b strings.Builder
	b.WriteString("# Andon personal local configuration (gitignored, not committed)\n\n")
	b.WriteString("branches:\n")
	fmt.Fprintf(&b, "  dev: %s\n", formatYAMLScalar(branch))
	b.WriteString("  prod: main\n\n")

	b.WriteString("auto:\n")
	b.WriteString("  parallel: 2\n")
	b.WriteString("  default:\n")
	b.WriteString("    agent: agy        # agy | claude | codex (empty = auto-detect, agy first)\n")
	b.WriteString("    model: \"\"         # optional model override\n")
	b.WriteString("    effort: \"\"        # optional thinking level: low | medium | high | xhigh | max\n")
	b.WriteString("  stages:\n")
	b.WriteString("    implement:\n")
	b.WriteString("      agent: \"\"\n")
	b.WriteString("      model: \"\"\n")
	b.WriteString("      effort: \"\"\n")
	b.WriteString("    fix:\n")
	b.WriteString("      agent: \"\"\n")
	b.WriteString("      model: \"\"\n")
	b.WriteString("      effort: \"\"\n")
	b.WriteString("    review:\n")
	b.WriteString("      agent: \"\"\n")
	b.WriteString("      model: \"\"\n")
	b.WriteString("      effort: \"\"\n")

	if withBoard {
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
