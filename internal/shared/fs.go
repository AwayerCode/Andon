package shared

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	reedharness "github.com/AwayerCode/ReedHarness"
)

// ManagedSkillRoles defines the exact whitelist of 5 reed-* phase skill roles.
var ManagedSkillRoles = []string{"manage", "design", "implement", "ci", "review"}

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

// NormalizeLF normalizes Windows CRLF (\r\n) line endings to LF (\n) for cross-platform content comparison.
func NormalizeLF(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

// NormalizeSkillRole validates and normalizes a phase skill role name.
func NormalizeSkillRole(role string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(role))
	switch normalized {
	case "design", "implement", "ci", "review", "manage":
		return normalized, nil
	default:
		return "", fmt.Errorf("未知阶段 Skill %q，仅支持: design | implement | ci | review | manage", role)
	}
}

// ReadEmbeddedRoleSkill returns the raw bytes of an embedded phase skill from SkillsFS.
func ReadEmbeddedRoleSkill(role string) ([]byte, error) {
	normalized, err := NormalizeSkillRole(role)
	if err != nil {
		return nil, err
	}
	embedPath := path.Join("skills", "reed-"+normalized, "SKILL.md")
	raw, err := reedharness.SkillsFS.ReadFile(embedPath)
	if err != nil {
		return nil, fmt.Errorf("无法读取内嵌阶段 Skill %s: %w", embedPath, err)
	}
	return raw, nil
}

// ReadRoleSkill reads a phase skill markdown file with 3-level priority:
// 1. REED_SKILL_DIR env var: <REED_SKILL_DIR>/reed-<role>/SKILL.md (strict, no fallback when set)
// 2. Project-level <repoRoot>/.agents/skills/reed-<role>/SKILL.md (falls back only on os.ErrNotExist)
// 3. Embedded binary SkillsFS fallback: skills/reed-<role>/SKILL.md
func ReadRoleSkill(repoRoot, role string) (string, error) {
	normalized, err := NormalizeSkillRole(role)
	if err != nil {
		return "", err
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

	raw, err := ReadEmbeddedRoleSkill(normalized)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}
