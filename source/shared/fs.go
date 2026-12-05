package shared

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	andon "github.com/AwayerCode/Andon"
)

// ManagedSkillRoles defines the exact whitelist of 3 andon-* stage skill roles.
var ManagedSkillRoles = []string{"design", "implement", "verify"}

// LegacyRetiredSkillRoles lists retired 5-skill role names eligible for safe cleanup
// during upgrades without touching unrelated sibling skills.
var LegacyRetiredSkillRoles = []string{"manage", "ci", "review"}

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

// ReadBodyInput reads body content from stdin when bodyFile is "-",
// or resolves and reads a file path via ResolveBodyFilePath.
func ReadBodyInput(repoRoot, bodyFile string, stdin io.Reader) (body string, fromStdin bool, resolvedPath string, err error) {
	if strings.TrimSpace(bodyFile) == "-" {
		if stdin == nil {
			stdin = os.Stdin
		}
		raw, readErr := io.ReadAll(stdin)
		if readErr != nil {
			return "", true, "-", fmt.Errorf("failed to read body from stdin: %w", readErr)
		}
		return string(raw), true, "-", nil
	}
	resolved := ResolveBodyFilePath(repoRoot, bodyFile)
	raw, readErr := os.ReadFile(resolved)
	if readErr != nil {
		return "", false, resolved, fmt.Errorf("file specified by --body-file not found: %s", resolved)
	}
	return string(raw), false, resolved, nil
}

// NormalizeLF normalizes Windows CRLF (\r\n) line endings to LF (\n) for cross-platform content comparison.
func NormalizeLF(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

// NormalizeSkillRole validates and normalizes a stage skill role name.
func NormalizeSkillRole(role string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(role))
	switch normalized {
	case "design", "implement", "verify":
		return normalized, nil
	default:
		return "", fmt.Errorf("unknown stage skill %q, supported values: design | implement | verify", role)
	}
}

// ReadEmbeddedRoleSkill returns the raw bytes of an embedded phase skill from SkillsFS.
func ReadEmbeddedRoleSkill(role string) ([]byte, error) {
	normalized, err := NormalizeSkillRole(role)
	if err != nil {
		return nil, err
	}
	embedPath := path.Join("skills", "andon-"+normalized, "SKILL.md")
	raw, err := andon.SkillsFS.ReadFile(embedPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read embedded stage skill %s: %w", embedPath, err)
	}
	return raw, nil
}

// ReadRoleSkill reads a phase skill markdown file with 3-level priority:
// 1. ANDON_SKILL_DIR env var: <ANDON_SKILL_DIR>/andon-<role>/SKILL.md (strict, no fallback when set)
// 2. Project-level <repoRoot>/.agents/skills/andon-<role>/SKILL.md (falls back only on os.ErrNotExist)
// 3. Embedded binary SkillsFS fallback: skills/andon-<role>/SKILL.md
func ReadRoleSkill(repoRoot, role string) (string, error) {
	normalized, err := NormalizeSkillRole(role)
	if err != nil {
		return "", err
	}
	skillDirName := "andon-" + normalized

	if envDir := strings.TrimSpace(os.Getenv("ANDON_SKILL_DIR")); envDir != "" {
		skillPath := filepath.Join(envDir, skillDirName, "SKILL.md")
		raw, err := os.ReadFile(skillPath)
		if err != nil {
			return "", fmt.Errorf("failed to read stage skill %s (ANDON_SKILL_DIR): %w", skillPath, err)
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
			return "", fmt.Errorf("failed to read project stage skill %s: %w", projectPath, err)
		}
	}

	raw, err := ReadEmbeddedRoleSkill(normalized)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}
