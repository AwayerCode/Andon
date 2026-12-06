package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/AwayerCode/Andon/source/shared"
)

// SetupOptions configures an `andon setup` reconfiguration run.
type SetupOptions struct {
	RepoRoot     string
	TargetBranch string
	ProdBranch   string
	Parallel     int
	Auto         *shared.AutoConfig
	Ignore       IgnoreMode // Empty auto-detects existing ignore placement (gitignore | exclude | none).
	DryRun       bool
}

// SetupResult summarizes an `andon setup` run or `--dry-run` plan.
type SetupResult struct {
	DryRun        bool         `json:"dryRun"`
	RepoRoot      string       `json:"repoRoot"`
	TargetBranch  string       `json:"targetBranch"`
	ProdBranch    string       `json:"prodBranch"`
	IgnoreMode    IgnoreMode   `json:"ignoreMode"`
	Config        FileAction   `json:"config"`
	Ignore        *FileAction  `json:"ignore,omitempty"`
	RemovedIgnore []FileAction `json:"removedIgnore,omitempty"`
}

// NormalizeSetupAutoConfig normalizes a loaded AutoConfig for setup reconfiguration,
// migrating legacy `stages.review` into `stages.verify` when `verify` is unset.
func NormalizeSetupAutoConfig(auto shared.AutoConfig) shared.AutoConfig {
	out := auto
	verifyEmpty := strings.TrimSpace(out.Stages.Verify.Agent) == "" &&
		strings.TrimSpace(out.Stages.Verify.Model) == "" &&
		strings.TrimSpace(out.Stages.Verify.Effort) == ""
	reviewSet := strings.TrimSpace(out.Stages.Review.Agent) != "" ||
		strings.TrimSpace(out.Stages.Review.Model) != "" ||
		strings.TrimSpace(out.Stages.Review.Effort) != ""
	if verifyEmpty && reviewSet {
		out.Stages.Verify.Agent = out.Stages.Review.Agent
		out.Stages.Verify.Model = out.Stages.Review.Model
		out.Stages.Verify.Effort = out.Stages.Review.Effort
	}
	if strings.TrimSpace(out.Stages.Verify.Timeout) == "" && strings.TrimSpace(out.Stages.Review.Timeout) != "" {
		out.Stages.Verify.Timeout = out.Stages.Review.Timeout
	}
	out.Stages.Review = shared.AgentRoleConfig{}
	return out
}

// Setup reconfigures an initialized repository's `andon.yaml` and managed ignore block
// without touching `.agents/hooks.json` or `.agents/skills/andon-*`.
func Setup(ctx context.Context, opts SetupOptions) (*SetupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		var err error
		repoRoot, err = shared.RepoRoot()
		if err != nil {
			return nil, fmt.Errorf("andon setup must be run inside a Git repository: %w", err)
		}
	}
	repoRoot = filepath.Clean(repoRoot)

	if opts.Parallel < 0 {
		return nil, fmt.Errorf("parallel must be >= 1, got %d", opts.Parallel)
	}

	configPath := filepath.Join(repoRoot, "andon.yaml")
	info, err := os.Stat(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("andon.yaml not found at %s; run `andon init` first to initialize this repository", configPath)
	case err != nil:
		return nil, fmt.Errorf("failed to inspect %s: %w", configPath, err)
	case info.IsDir():
		return nil, fmt.Errorf("target path %s is a directory, expected a file", configPath)
	}

	loadedCfg, err := shared.LoadConfigFromFile(repoRoot, configPath)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", configPath, err)
	}
	var rawCfg shared.Config
	if err := yaml.Unmarshal(rawBytes, &rawCfg); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", configPath, err)
	}

	var ignoreMode IgnoreMode
	if strings.TrimSpace(string(opts.Ignore)) == "" {
		ignoreMode = DetectIgnoreMode(ctx, repoRoot)
	} else {
		ignoreMode, err = ParseIgnoreMode(string(opts.Ignore))
		if err != nil {
			return nil, err
		}
	}

	oldDev := strings.TrimSpace(loadedCfg.Branches.Dev)
	devBranch := oldDev
	prodBranch := strings.TrimSpace(loadedCfg.Branches.Prod)
	if s := strings.TrimSpace(opts.TargetBranch); s != "" {
		devBranch = s
	}
	if s := strings.TrimSpace(opts.ProdBranch); s != "" {
		prodBranch = s
	}

	autoCfg := NormalizeSetupAutoConfig(loadedCfg.Auto)
	if opts.Auto != nil {
		if opts.Auto.Parallel > 0 {
			autoCfg.Parallel = opts.Auto.Parallel
		}
		autoCfg.Default.Agent = strings.TrimSpace(opts.Auto.Default.Agent)
		autoCfg.Default.Model = strings.TrimSpace(opts.Auto.Default.Model)
		autoCfg.Default.Effort = strings.TrimSpace(opts.Auto.Default.Effort)

		autoCfg.Stages.Design.Agent = strings.TrimSpace(opts.Auto.Stages.Design.Agent)
		autoCfg.Stages.Design.Model = strings.TrimSpace(opts.Auto.Stages.Design.Model)
		autoCfg.Stages.Design.Effort = strings.TrimSpace(opts.Auto.Stages.Design.Effort)

		autoCfg.Stages.Implement.Agent = strings.TrimSpace(opts.Auto.Stages.Implement.Agent)
		autoCfg.Stages.Implement.Model = strings.TrimSpace(opts.Auto.Stages.Implement.Model)
		autoCfg.Stages.Implement.Effort = strings.TrimSpace(opts.Auto.Stages.Implement.Effort)

		verifySrc := opts.Auto.Stages.Verify
		if strings.TrimSpace(verifySrc.Agent) == "" && strings.TrimSpace(verifySrc.Model) == "" && strings.TrimSpace(verifySrc.Effort) == "" {
			verifySrc = opts.Auto.Stages.Review
		}
		autoCfg.Stages.Verify.Agent = strings.TrimSpace(verifySrc.Agent)
		autoCfg.Stages.Verify.Model = strings.TrimSpace(verifySrc.Model)
		autoCfg.Stages.Verify.Effort = strings.TrimSpace(verifySrc.Effort)
	}
	if opts.Parallel > 0 {
		autoCfg.Parallel = opts.Parallel
	}
	if autoCfg.Parallel <= 0 {
		autoCfg.Parallel = 2
	}

	if trimmedPRTarget := strings.TrimSpace(rawCfg.PR.TargetBranch); trimmedPRTarget != "" && trimmedPRTarget == oldDev && devBranch != oldDev {
		rawCfg.PR.TargetBranch = devBranch
	}

	spec := ConfigRenderSpec{
		MinVersion: rawCfg.MinVersion,
		DevBranch:  devBranch,
		ProdBranch: prodBranch,
		Auto:       autoCfg,
	}
	if rawCfg.Issue.ExemptLabels != nil || rawCfg.Issue.Contract.Kind != 0 {
		issueCopy := rawCfg.Issue
		spec.Issue = &issueCopy
	}
	if strings.TrimSpace(rawCfg.PR.TargetBranch) != "" || rawCfg.PR.ExemptLabels != nil || rawCfg.PR.Contract.Kind != 0 {
		prCopy := rawCfg.PR
		spec.PR = &prCopy
	}
	if len(loadedCfg.Worktree.CloneDirs) > 0 {
		wtCopy := loadedCfg.Worktree
		spec.Worktree = &wtCopy
	}

	newContent := RenderConfigYAMLWithSpec(spec)
	configAction := FileAction{
		Name:   "andon.yaml",
		Path:   configPath,
		Status: StatusUnchanged,
	}
	if string(rawBytes) != newContent {
		configAction.Status = StatusUpdated
		configAction.Detail = "Updated andon.yaml configuration"
	}

	ignoreAction, ignoreContent, err := planIgnoreFile(ctx, repoRoot, ignoreMode)
	if err != nil {
		return nil, err
	}

	type ignoreCleanup struct {
		action    FileAction
		remaining []byte
	}
	var cleanups []ignoreCleanup
	for _, target := range []struct {
		mode          IgnoreMode
		deleteIfEmpty bool
	}{
		{IgnoreModeGitignore, true},
		{IgnoreModeExclude, false},
	} {
		if target.mode == ignoreMode {
			continue
		}
		name, targetPath := resolveIgnoreTargetPath(ctx, repoRoot, target.mode)
		act, rem, cErr := planClearIgnoreFile(name, targetPath, target.deleteIfEmpty)
		if cErr != nil {
			return nil, cErr
		}
		if act.Status == StatusRemoved || act.Status == StatusUpdated {
			cleanups = append(cleanups, ignoreCleanup{action: act, remaining: rem})
		}
	}

	res := &SetupResult{
		DryRun:       opts.DryRun,
		RepoRoot:     repoRoot,
		TargetBranch: devBranch,
		ProdBranch:   prodBranch,
		IgnoreMode:   ignoreMode,
		Config:       configAction,
		Ignore:       &ignoreAction,
	}
	for _, c := range cleanups {
		res.RemovedIgnore = append(res.RemovedIgnore, c.action)
	}

	if opts.DryRun {
		return res, nil
	}

	if res.Config.Status == StatusUpdated {
		if err := os.WriteFile(configPath, []byte(newContent), 0o644); err != nil {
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

	for _, c := range cleanups {
		switch c.action.Status {
		case StatusRemoved:
			if err := os.Remove(c.action.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("failed to remove %s: %w", c.action.Path, err)
			}
		case StatusUpdated:
			if err := os.WriteFile(c.action.Path, c.remaining, 0o644); err != nil {
				return nil, fmt.Errorf("failed to update %s: %w", c.action.Path, err)
			}
		}
	}

	return res, nil
}
