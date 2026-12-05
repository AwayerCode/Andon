package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// ClearOptions configures an `andon clear` run.
type ClearOptions struct {
	RepoRoot string
	DryRun   bool
}

// ClearResult summarizes an `andon clear` run or `--dry-run` plan.
type ClearResult struct {
	DryRun   bool                  `json:"dryRun"`
	RepoRoot string                `json:"repoRoot"`
	Config   FileAction            `json:"config"`
	Hooks    FileAction            `json:"hooks"`
	Skills   *SkillUninstallResult `json:"skills"`
	Ignore   []FileAction          `json:"ignore,omitempty"`
}

// Clear safely removes project-local Andon assets (`andon.yaml`, `andon-workflow-gate`
// from `.agents/hooks.json`, and the 3 allowlisted `.agents/skills/andon-*` directories
// plus any retired legacy skill directories)
// without touching unrelated hooks, sibling skills, `.gitignore`, or global directories.
func Clear(opts ClearOptions) (*ClearResult, error) {
	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		var err error
		repoRoot, err = shared.RepoRoot()
		if err != nil {
			return nil, fmt.Errorf("andon clear must be run inside a Git repository: %w", err)
		}
	}
	repoRoot = filepath.Clean(repoRoot)

	// 1. Plan andon.yaml removal
	configPath := filepath.Join(repoRoot, "andon.yaml")
	configAction, err := planClearConfigFile(configPath)
	if err != nil {
		return nil, err
	}

	// 2. Plan .agents/hooks.json cleanup (validate JSON before any delete/write)
	hooksPath := filepath.Join(repoRoot, ".agents", "hooks.json")
	hooksAction, hooksRemaining, err := planClearHooksFile(hooksPath)
	if err != nil {
		return nil, err
	}

	// 3. Plan allowlisted project skills removal (plus any retired legacy skills)
	skillPlan, err := UninstallSkills(repoRoot, true)
	if err != nil {
		return nil, err
	}

	// 4. Plan managed ignore block cleanup in .gitignore and .git/info/exclude
	type ignorePlanItem struct {
		action    FileAction
		remaining []byte
	}
	var ignorePlans []ignorePlanItem
	for _, target := range []struct {
		mode          IgnoreMode
		deleteIfEmpty bool
	}{
		{IgnoreModeGitignore, true},
		{IgnoreModeExclude, false},
	} {
		name, targetPath := resolveIgnoreTargetPath(context.Background(), repoRoot, target.mode)
		act, rem, iErr := planClearIgnoreFile(name, targetPath, target.deleteIfEmpty)
		if iErr != nil {
			return nil, iErr
		}
		if act.Status == StatusRemoved || act.Status == StatusUpdated {
			ignorePlans = append(ignorePlans, ignorePlanItem{action: act, remaining: rem})
		}
	}

	res := &ClearResult{
		DryRun:   opts.DryRun,
		RepoRoot: repoRoot,
		Config:   configAction,
		Hooks:    hooksAction,
		Skills:   skillPlan,
	}
	for _, p := range ignorePlans {
		res.Ignore = append(res.Ignore, p.action)
	}
	if opts.DryRun {
		return res, nil
	}

	// 5. Execute removals
	if res.Config.Status == StatusRemoved {
		if err := os.Remove(configPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to remove %s: %w", configPath, err)
		}
	}

	switch res.Hooks.Status {
	case StatusRemoved:
		if err := os.Remove(hooksPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to remove %s: %w", hooksPath, err)
		}
	case StatusUpdated:
		if err := os.WriteFile(hooksPath, hooksRemaining, 0o644); err != nil {
			return nil, fmt.Errorf("failed to update %s: %w", hooksPath, err)
		}
	}

	skillRes, err := UninstallSkills(repoRoot, false)
	if err != nil {
		return nil, err
	}
	res.Skills = skillRes

	for _, p := range ignorePlans {
		switch p.action.Status {
		case StatusRemoved:
			if err := os.Remove(p.action.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("failed to remove %s: %w", p.action.Path, err)
			}
		case StatusUpdated:
			if err := os.WriteFile(p.action.Path, p.remaining, 0o644); err != nil {
				return nil, fmt.Errorf("failed to update %s: %w", p.action.Path, err)
			}
		}
	}

	// 6. Prune .agents/skills and .agents only if completely empty (os.Remove fails safely when non-empty)
	_ = os.Remove(filepath.Join(repoRoot, ".agents", "skills"))
	_ = os.Remove(filepath.Join(repoRoot, ".agents"))

	return res, nil
}

func planClearConfigFile(configPath string) (FileAction, error) {
	info, err := os.Lstat(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return FileAction{
			Name:   "andon.yaml",
			Path:   configPath,
			Status: StatusAbsent,
		}, nil
	case err != nil:
		return FileAction{}, fmt.Errorf("failed to inspect %s: %w", configPath, err)
	case info.IsDir():
		return FileAction{}, fmt.Errorf("target path %s is a directory, expected a file", configPath)
	default:
		return FileAction{
			Name:   "andon.yaml",
			Path:   configPath,
			Status: StatusRemoved,
		}, nil
	}
}

func planClearHooksFile(hooksPath string) (FileAction, []byte, error) {
	raw, err := os.ReadFile(hooksPath)
	if errors.Is(err, os.ErrNotExist) {
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusAbsent,
		}, nil, nil
	}
	if err != nil {
		return FileAction{}, nil, fmt.Errorf("failed to read %s: %w", hooksPath, err)
	}

	existingMap, err := decodeJSONObject(raw, hooksPath)
	if err != nil {
		return FileAction{}, nil, fmt.Errorf("%w (original file left unmodified)", err)
	}

	if _, exists := existingMap[hooksGateKey]; !exists {
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusUnchanged,
			Detail: hooksGateKey + " not present; preserved unrelated hooks",
		}, nil, nil
	}

	delete(existingMap, hooksGateKey)
	if len(existingMap) == 0 {
		return FileAction{
			Name:   ".agents/hooks.json",
			Path:   hooksPath,
			Status: StatusRemoved,
		}, nil, nil
	}

	out, encErr := marshalPrettyJSON(existingMap)
	if encErr != nil {
		return FileAction{}, nil, fmt.Errorf("failed to serialize remaining hooks in %s: %w", hooksPath, encErr)
	}
	return FileAction{
		Name:   ".agents/hooks.json",
		Path:   hooksPath,
		Status: StatusUpdated,
		Detail: "Removed " + hooksGateKey + " and preserved unrelated hooks",
	}, out, nil
}
