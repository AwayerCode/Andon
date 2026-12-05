package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// SkillItem records the planned or executed action for a single managed andon-* skill.
type SkillItem struct {
	Name   string       `json:"name"`
	Path   string       `json:"path"`
	Status ActionStatus `json:"status"`
}

// SkillInstallResult summarizes a project-level `andon skill install` run or dry-run plan.
type SkillInstallResult struct {
	DryRun    bool        `json:"dryRun"`
	Force     bool        `json:"force"`
	RepoRoot  string      `json:"repoRoot"`
	SkillsDir string      `json:"skillsDir"`
	Items     []SkillItem `json:"items"`
	Conflicts []string    `json:"conflicts,omitempty"`
}

// SkillUninstallResult summarizes a project-level `andon skill uninstall` run or dry-run plan.
type SkillUninstallResult struct {
	DryRun    bool        `json:"dryRun"`
	RepoRoot  string      `json:"repoRoot"`
	SkillsDir string      `json:"skillsDir"`
	Items     []SkillItem `json:"items"`
}

// InstallSkills extracts the 3 whitelisted embedded andon-* stage skills into <repoRoot>/.agents/skills/.
// Existing SKILL.md files are compared after CRLF normalization:
//   - Equivalent content is skipped idempotently (StatusUnchanged).
//   - Modified content refuses overwrite unless force is true; all 3 skills are scanned
//     before any write so a conflict never leaves partial output on disk.
//   - When force is true (and not dryRun), any retired legacy skill directories are also safely cleaned up.
//   - When dryRun is true, no files or directories are created or modified.
func InstallSkills(repoRoot string, force, dryRun bool) (*SkillInstallResult, error) {
	trimmedRoot := strings.TrimSpace(repoRoot)
	if trimmedRoot == "" {
		return nil, fmt.Errorf("failed to locate Git repository root: `andon skill install` must run inside a target repository")
	}
	cleanRoot := filepath.Clean(trimmedRoot)
	skillsDir := filepath.Join(cleanRoot, ".agents", "skills")

	type plannedWrite struct {
		item    SkillItem
		content []byte
	}

	result := &SkillInstallResult{
		DryRun:    dryRun,
		Force:     force,
		RepoRoot:  cleanRoot,
		SkillsDir: skillsDir,
		Items:     make([]SkillItem, 0, len(shared.ManagedSkillRoles)),
	}

	plan := make([]plannedWrite, 0, len(shared.ManagedSkillRoles))
	for _, role := range shared.ManagedSkillRoles {
		name := "andon-" + role
		targetFile := filepath.Join(skillsDir, name, "SKILL.md")

		embedded, err := shared.ReadEmbeddedRoleSkill(role)
		if err != nil {
			return nil, err
		}

		existing, err := os.ReadFile(targetFile)
		var status ActionStatus
		switch {
		case errors.Is(err, os.ErrNotExist):
			status = StatusCreated
		case err != nil:
			return nil, fmt.Errorf("failed to read target skill file %s: %w", targetFile, err)
		case bytes.Equal(shared.NormalizeLF(existing), shared.NormalizeLF(embedded)):
			status = StatusUnchanged
		case force:
			status = StatusUpdated
		default:
			status = StatusConflict
			result.Conflicts = append(result.Conflicts, targetFile)
		}

		item := SkillItem{
			Name:   name,
			Path:   targetFile,
			Status: status,
		}
		result.Items = append(result.Items, item)
		plan = append(plan, plannedWrite{item: item, content: embedded})
	}

	if dryRun {
		return result, nil
	}

	if len(result.Conflicts) > 0 {
		return result, fmt.Errorf(
			"detected %d locally modified stage skill(s); refusing overwrite (pass --force to overwrite):\n  - %s",
			len(result.Conflicts),
			strings.Join(result.Conflicts, "\n  - "),
		)
	}

	for _, entry := range plan {
		if entry.item.Status != StatusCreated && entry.item.Status != StatusUpdated {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(entry.item.Path), 0o755); err != nil {
			return nil, fmt.Errorf("failed to create skill directory %s: %w", filepath.Dir(entry.item.Path), err)
		}
		if err := os.WriteFile(entry.item.Path, entry.content, 0o644); err != nil {
			return nil, fmt.Errorf("failed to write skill file %s: %w", entry.item.Path, err)
		}
	}

	if force {
		for _, legacyRole := range shared.LegacyRetiredSkillRoles {
			legacyDir := filepath.Join(skillsDir, "andon-"+legacyRole)
			if _, statErr := os.Lstat(legacyDir); statErr == nil {
				if err := os.RemoveAll(legacyDir); err != nil {
					return nil, fmt.Errorf("failed to remove retired legacy skill directory %s: %w", legacyDir, err)
				}
			}
		}
	}

	return result, nil
}

// UninstallSkills removes only the 3 whitelisted andon-* stage skill directories
// (plus any retired legacy andon-* directories if present) under <repoRoot>/.agents/skills/,
// leaving sibling unrelated skills and the parent .agents/skills/ directory untouched.
func UninstallSkills(repoRoot string, dryRun bool) (*SkillUninstallResult, error) {
	trimmedRoot := strings.TrimSpace(repoRoot)
	if trimmedRoot == "" {
		return nil, fmt.Errorf("failed to locate Git repository root: `andon skill uninstall` must run inside a target repository")
	}
	cleanRoot := filepath.Clean(trimmedRoot)
	skillsDir := filepath.Join(cleanRoot, ".agents", "skills")

	result := &SkillUninstallResult{
		DryRun:    dryRun,
		RepoRoot:  cleanRoot,
		SkillsDir: skillsDir,
		Items:     make([]SkillItem, 0, len(shared.ManagedSkillRoles)),
	}

	for _, role := range shared.ManagedSkillRoles {
		name := "andon-" + role
		targetDir := filepath.Join(skillsDir, name)

		_, err := os.Lstat(targetDir)
		var status ActionStatus
		switch {
		case errors.Is(err, os.ErrNotExist):
			status = StatusAbsent
		case err != nil:
			return nil, fmt.Errorf("failed to inspect target skill directory %s: %w", targetDir, err)
		default:
			status = StatusRemoved
		}

		result.Items = append(result.Items, SkillItem{
			Name:   name,
			Path:   targetDir,
			Status: status,
		})
	}
	for _, legacyRole := range shared.LegacyRetiredSkillRoles {
		name := "andon-" + legacyRole
		targetDir := filepath.Join(skillsDir, name)
		_, err := os.Lstat(targetDir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to inspect retired legacy skill directory %s: %w", targetDir, err)
		}
		result.Items = append(result.Items, SkillItem{
			Name:   name,
			Path:   targetDir,
			Status: StatusRemoved,
		})
	}

	if dryRun {
		return result, nil
	}

	for _, item := range result.Items {
		if item.Status != StatusRemoved {
			continue
		}
		if err := os.RemoveAll(item.Path); err != nil {
			return nil, fmt.Errorf("failed to remove skill directory %s: %w", item.Path, err)
		}
	}

	return result, nil
}
