package shared

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ResolveBodyFilePath resolves a --body-file path relative to cwd first, then repoRoot.
func ResolveBodyFilePath(repoRoot, rawPath string) string {
	if filepath.IsAbs(rawPath) {
		return rawPath
	}
	if cwd, err := os.Getwd(); err == nil {
		fromCwd := filepath.Join(cwd, rawPath)
		if _, err := os.Stat(fromCwd); err == nil {
			return fromCwd
		}
	}
	return filepath.Join(repoRoot, rawPath)
}

// ReadRoleSkill reads a phase skill markdown file with 3-level priority:
// 1. REED_SKILL_DIR env var: <REED_SKILL_DIR>/reed-<role>/SKILL.md (strict, no fallback when set)
// 2. Project-level <repoRoot>/.agents/skills/reed-<role>/SKILL.md (falls back only on os.ErrNotExist)
// 3. Global ~/.agents/skills/reed-<role>/SKILL.md (transitional fallback until embedded skills land)
func ReadRoleSkill(repoRoot, role string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(role))
	switch normalized {
	case "design", "implement", "ci", "review", "manage":
	default:
		return "", fmt.Errorf("未知阶段 Skill %q，仅支持: design | implement | ci | review | manage", role)
	}
	skillDirName := "reed-" + normalized

	if envDir := strings.TrimSpace(os.Getenv("REED_SKILL_DIR")); envDir != "" {
		skillPath := filepath.Join(envDir, skillDirName, "SKILL.md")
		raw, err := os.ReadFile(skillPath)
		if err != nil {
			return "", fmt.Errorf("无法读取阶段 Skill %s (REED_SKILL_DIR): %w", skillPath, err)
		}
		return strings.TrimSpace(string(raw)), nil
	}

	if trimmedRoot := strings.TrimSpace(repoRoot); trimmedRoot != "" {
		projectPath := filepath.Join(trimmedRoot, ".agents", "skills", skillDirName, "SKILL.md")
		raw, err := os.ReadFile(projectPath)
		if err == nil {
			return strings.TrimSpace(string(raw)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("无法读取项目阶段 Skill %s: %w", projectPath, err)
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法定位用户主目录以读取全局阶段 Skill %q: %w", skillDirName, err)
	}
	globalPath := filepath.Join(home, ".agents", "skills", skillDirName, "SKILL.md")
	raw, err := os.ReadFile(globalPath)
	if err != nil {
		return "", fmt.Errorf("无法读取阶段 Skill %s: %w", globalPath, err)
	}
	return strings.TrimSpace(string(raw)), nil
}
