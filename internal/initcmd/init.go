package initcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	andon "github.com/AwayerCode/Andon"
	"github.com/AwayerCode/Andon/internal/shared"
	"github.com/AwayerCode/Andon/internal/skill"
)

const (
	hooksGateKey        = "andon-workflow-gate"
	defaultTargetBranch = "main"
	defaultBoardOwner   = "your-org-or-user"
)

// ActionStatus describes the planned or executed outcome for an onboarding asset.
type ActionStatus string

const (
	StatusCreated   ActionStatus = "created"
	StatusMerged    ActionStatus = "merged"
	StatusUpdated   ActionStatus = "updated"
	StatusSkipped   ActionStatus = "skipped"
	StatusUnchanged ActionStatus = "unchanged"
	StatusConflict  ActionStatus = "conflict"
)

// Options configures an `andon init` run.
type Options struct {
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

// Result summarizes an `andon init` run or `--dry-run` plan.
type Result struct {
	DryRun       bool                 `json:"dryRun"`
	Force        bool                 `json:"force"`
	WithBoard    bool                 `json:"withBoard"`
	NoSkills     bool                 `json:"noSkills"`
	RepoRoot     string               `json:"repoRoot"`
	TargetBranch string               `json:"targetBranch"`
	BoardOwner   string               `json:"boardOwner,omitempty"`
	Config       FileAction           `json:"config"`
	Hooks        FileAction           `json:"hooks"`
	Skills       *skill.InstallResult `json:"skills,omitempty"`
	Conflicts    []string             `json:"conflicts,omitempty"`
}

// Run plans and (unless DryRun is true) executes project onboarding in a Git repository.
// All conflict and JSON validity checks run before any file is written to disk so a failure
// never leaves half-written onboarding artifacts.
func Run(ctx context.Context, opts Options) (*Result, error) {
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

	res := &Result{
		DryRun:       opts.DryRun,
		Force:        opts.Force,
		WithBoard:    opts.WithBoard,
		NoSkills:     opts.NoSkills,
		RepoRoot:     repoRoot,
		TargetBranch: targetBranch,
		BoardOwner:   boardOwner,
	}

	// 1. Plan andon.yaml
	configPath := filepath.Join(repoRoot, "andon.yaml")
	configContent := RenderConfigYAML(targetBranch, opts.WithBoard, boardOwner)
	configAction, err := planConfigFile(configPath, opts.Force)
	if err != nil {
		return nil, err
	}
	res.Config = configAction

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
		skillPlan, err := skill.Install(repoRoot, opts.Force, true)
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

	if res.Hooks.Status == StatusCreated || res.Hooks.Status == StatusMerged || res.Hooks.Status == StatusUpdated {
		if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
			return nil, fmt.Errorf("failed to create directory %s: %w", filepath.Dir(hooksPath), err)
		}
		if err := os.WriteFile(hooksPath, hooksContent, 0o644); err != nil {
			return nil, fmt.Errorf("failed to write %s: %w", hooksPath, err)
		}
	}

	if !opts.NoSkills {
		skillRes, err := skill.Install(repoRoot, opts.Force, false)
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

func decodeJSONObject(raw []byte, source string) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, fmt.Errorf("failed to parse %s (invalid JSON): %w", source, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("failed to parse %s (unexpected trailing content)", source)
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, fmt.Errorf("%s top-level value must be a JSON object", source)
	}
	return obj, nil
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
	branch := strings.TrimSpace(targetBranch)
	if branch == "" {
		branch = defaultTargetBranch
	}
	owner := strings.TrimSpace(boardOwner)
	if owner == "" {
		owner = defaultBoardOwner
	}

	var b strings.Builder
	b.WriteString("# Andon engineering pipeline configuration (generated by `andon init`)\n\n")
	b.WriteString("# Optional: minimum required andon CLI version (SemVer 2.0.0; local dev builds are not blocked)\n")
	b.WriteString("# minVersion: \"0.5.0\"\n\n")

	if withBoard {
		b.WriteString("# GitHub Projects board sync configuration (adjust projectNumber / statusField / statuses for your project)\n")
		b.WriteString("board:\n")
		fmt.Fprintf(&b, "  owner: %s\n", formatYAMLScalar(owner))
		b.WriteString("  projectNumber: 1\n")
		b.WriteString("  statusField: Status\n")
		b.WriteString("  statuses:\n")
		b.WriteString("    todo: Todo\n")
		b.WriteString("    in-progress: In Progress\n")
		b.WriteString("    done: Done\n\n")
	} else {
		b.WriteString("# Optional: GitHub Projects board sync configuration (board-free mode by default; uncomment to enable)\n")
		b.WriteString("# board:\n")
		b.WriteString("#   owner: your-org-or-user\n")
		b.WriteString("#   projectNumber: 1\n")
		b.WriteString("#   statusField: Status\n")
		b.WriteString("#   statuses:\n")
		b.WriteString("#     todo: Todo\n")
		b.WriteString("#     in-progress: In Progress\n")
		b.WriteString("#     done: Done\n\n")
	}

	b.WriteString("issue:\n")
	b.WriteString("  exemptLabels:\n")
	b.WriteString("    - agent:meta\n")
	b.WriteString("    - exempt:trivial\n")
	b.WriteString("  contract:\n")
	b.WriteString("    scope:\n")
	b.WriteString("      - path/to/file_or_dir\n")
	b.WriteString("    invariants:\n")
	b.WriteString("      - \"Non-negotiable invariant that must not regress\"\n")
	b.WriteString("    non_goals:\n")
	b.WriteString("      - \"Work explicitly out of scope for this issue\"\n")
	b.WriteString("    acceptance:\n")
	b.WriteString("      - \"Reproducible, verifiable behavior or edge condition\"\n\n")

	b.WriteString("pr:\n")
	fmt.Fprintf(&b, "  targetBranch: %s\n", formatYAMLScalar(branch))
	b.WriteString("  exemptLabels:\n")
	b.WriteString("    - exempt:trivial\n")
	b.WriteString("  contract:\n")
	b.WriteString("    issue: \"#123\"\n")
	b.WriteString("    deviations: none\n")
	b.WriteString("    evidence:\n")
	b.WriteString("      - \"Verification/test commands run with real outputs\"\n\n")

	b.WriteString("# Optional: relative dependency directories to CoW-clone in parallel via `andon worktree setup`\n")
	b.WriteString("# worktree:\n")
	b.WriteString("#   cloneDirs:\n")
	b.WriteString("#     - node_modules\n")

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
