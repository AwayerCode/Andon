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

// ReadRoleSkill reads a phase sub-skill markdown file with 3-level priority:
// 1. REED_SKILL_DIR env var (strict, no fallback when set)
// 2. Project-level <repoRoot>/.agents/skills/reed/<role>/SKILL.md (falls back only on os.ErrNotExist)
// 3. Global ~/.agents/skills/reed/<role>/SKILL.md
func ReadRoleSkill(repoRoot, role string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(role))
	switch normalized {
	case "design", "implement", "ci", "review", "manage":
	default:
		return "", fmt.Errorf("未知子 Skill %q，仅支持: design | implement | ci | review | manage", role)
	}

	if envDir := strings.TrimSpace(os.Getenv("REED_SKILL_DIR")); envDir != "" {
		skillPath := filepath.Join(envDir, normalized, "SKILL.md")
		raw, err := os.ReadFile(skillPath)
		if err != nil {
			return "", fmt.Errorf("无法读取阶段子 Skill %s (REED_SKILL_DIR): %w", skillPath, err)
		}
		return strings.TrimSpace(string(raw)), nil
	}

	if trimmedRoot := strings.TrimSpace(repoRoot); trimmedRoot != "" {
		projectPath := filepath.Join(trimmedRoot, ".agents", "skills", "reed", normalized, "SKILL.md")
		raw, err := os.ReadFile(projectPath)
		if err == nil {
			return strings.TrimSpace(string(raw)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("无法读取项目阶段子 Skill %s: %w", projectPath, err)
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法定位用户主目录以读取全局阶段子 Skill %q: %w", normalized, err)
	}
	globalPath := filepath.Join(home, ".agents", "skills", "reed", normalized, "SKILL.md")
	raw, err := os.ReadFile(globalPath)
	if err != nil {
		return "", fmt.Errorf("无法读取阶段子 Skill %s: %w", globalPath, err)
	}
	return strings.TrimSpace(string(raw)), nil
}
