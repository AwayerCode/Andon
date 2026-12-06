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

// IgnoreMode controls where `andon init` writes ignore rules for local Andon assets.
type IgnoreMode string

const (
	IgnoreModeGitignore IgnoreMode = "gitignore"
	IgnoreModeExclude   IgnoreMode = "exclude"
	IgnoreModeNone      IgnoreMode = "none"
)

const (
	ignoreBlockStart = "# >>> andon >>>"
	ignoreBlockEnd   = "# <<< andon <<<"
)

// ParseIgnoreMode validates and normalizes an `--ignore` flag value (empty defaults to gitignore).
func ParseIgnoreMode(raw string) (IgnoreMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(IgnoreModeGitignore):
		return IgnoreModeGitignore, nil
	case string(IgnoreModeExclude):
		return IgnoreModeExclude, nil
	case string(IgnoreModeNone):
		return IgnoreModeNone, nil
	default:
		return "", fmt.Errorf("invalid --ignore value %q (supported: gitignore, exclude, none)", raw)
	}
}

// DetectIgnoreMode reports where the managed `# >>> andon >>>` ignore block currently lives.
// Returns IgnoreModeGitignore, IgnoreModeExclude, or IgnoreModeNone when absent from both.
func DetectIgnoreMode(ctx context.Context, repoRoot string) IgnoreMode {
	if ctx == nil {
		ctx = context.Background()
	}
	for _, mode := range []IgnoreMode{IgnoreModeGitignore, IgnoreModeExclude} {
		_, targetPath := resolveIgnoreTargetPath(ctx, repoRoot, mode)
		if hasManagedIgnoreBlock(targetPath) {
			return mode
		}
	}
	return IgnoreModeNone
}

func hasManagedIgnoreBlock(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	startIdx, endIdx := findIgnoreBlockSpan(strings.Split(normalized, "\n"))
	return startIdx >= 0 && endIdx >= startIdx
}

func managedIgnoreLines() []string {
	lines := []string{
		ignoreBlockStart,
		"andon.yaml",
		".agents/hooks.json",
	}
	for _, role := range shared.ManagedSkillRoles {
		lines = append(lines, ".agents/skills/andon-"+role+"/")
	}
	lines = append(lines, ignoreBlockEnd)
	return lines
}

func managedIgnoreBlock() string {
	return strings.Join(managedIgnoreLines(), "\n")
}

func resolveIgnoreTargetPath(ctx context.Context, repoRoot string, mode IgnoreMode) (name string, path string) {
	switch mode {
	case IgnoreModeGitignore:
		return ".gitignore", filepath.Join(repoRoot, ".gitignore")
	case IgnoreModeExclude:
		gitCommon := filepath.Join(repoRoot, ".git")
		if out, _, err := shared.RunCommand(ctx, repoRoot, "git", "rev-parse", "--git-common-dir"); err == nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				p := filepath.FromSlash(trimmed)
				if !filepath.IsAbs(p) {
					p = filepath.Join(repoRoot, p)
				}
				gitCommon = filepath.Clean(p)
			}
		}
		return ".git/info/exclude", filepath.Join(gitCommon, "info", "exclude")
	default:
		return "", ""
	}
}

func planIgnoreFile(ctx context.Context, repoRoot string, mode IgnoreMode) (FileAction, []byte, error) {
	if mode == IgnoreModeNone {
		return FileAction{
			Name:   "ignore",
			Status: StatusSkipped,
			Detail: "Skipped ignore rules (--ignore=none)",
		}, nil, nil
	}

	name, targetPath := resolveIgnoreTargetPath(ctx, repoRoot, mode)
	block := managedIgnoreBlock()

	raw, err := os.ReadFile(targetPath)
	if errors.Is(err, os.ErrNotExist) {
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusCreated,
			Detail: "Added local Andon asset ignore block",
		}, []byte(block + "\n"), nil
	}
	if err != nil {
		return FileAction{}, nil, fmt.Errorf("failed to read %s: %w", targetPath, err)
	}

	updated, status := upsertIgnoreBlock(string(raw), block)
	switch status {
	case StatusUnchanged:
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusUnchanged,
		}, nil, nil
	case StatusUpdated:
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusUpdated,
			Detail: "Updated local Andon asset ignore block",
		}, []byte(updated), nil
	default:
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusMerged,
			Detail: "Appended local Andon asset ignore block",
		}, []byte(updated), nil
	}
}

func upsertIgnoreBlock(existing, block string) (string, ActionStatus) {
	normalized := strings.ReplaceAll(existing, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	startIdx, endIdx := findIgnoreBlockSpan(lines)
	if startIdx >= 0 && endIdx >= startIdx {
		currentBlock := strings.Join(lines[startIdx:endIdx+1], "\n")
		if currentBlock == block {
			return existing, StatusUnchanged
		}
		blockLines := strings.Split(block, "\n")
		outLines := make([]string, 0, len(lines)-(endIdx-startIdx+1)+len(blockLines))
		outLines = append(outLines, lines[:startIdx]...)
		outLines = append(outLines, blockLines...)
		outLines = append(outLines, lines[endIdx+1:]...)
		res := strings.Join(outLines, "\n")
		if !strings.HasSuffix(res, "\n") {
			res += "\n"
		}
		return res, StatusUpdated
	}

	var b strings.Builder
	b.WriteString(normalized)
	if len(normalized) > 0 {
		if !strings.HasSuffix(normalized, "\n") {
			b.WriteByte('\n')
		}
		if !strings.HasSuffix(normalized, "\n\n") && strings.TrimSpace(normalized) != "" {
			b.WriteByte('\n')
		}
	}
	b.WriteString(block)
	b.WriteByte('\n')
	return b.String(), StatusMerged
}

func findIgnoreBlockSpan(lines []string) (int, int) {
	startIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if startIdx < 0 {
			if trimmed == ignoreBlockStart {
				startIdx = i
			}
			continue
		}
		if trimmed == ignoreBlockEnd {
			return startIdx, i
		}
	}
	return -1, -1
}

// planClearIgnoreFile plans removal of the managed `# >>> andon >>> ... # <<< andon <<<` block
// from targetPath. When deleteIfEmpty is true (used for `.gitignore`), the file is marked removed
// if deleting the block leaves it empty; `.git/info/exclude` is kept in place when emptied.
func planClearIgnoreFile(name, targetPath string, deleteIfEmpty bool) (FileAction, []byte, error) {
	raw, err := os.ReadFile(targetPath)
	if errors.Is(err, os.ErrNotExist) {
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusAbsent,
		}, nil, nil
	}
	if err != nil {
		return FileAction{}, nil, fmt.Errorf("failed to read %s: %w", targetPath, err)
	}

	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	startIdx, endIdx := findIgnoreBlockSpan(lines)
	if startIdx < 0 || endIdx < startIdx {
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusUnchanged,
		}, nil, nil
	}

	// Remove the block and at most one adjacent blank separator line introduced with it.
	before := lines[:startIdx]
	after := lines[endIdx+1:]
	if len(before) > 0 && strings.TrimSpace(before[len(before)-1]) == "" {
		before = before[:len(before)-1]
	} else if len(after) > 0 && strings.TrimSpace(after[0]) == "" {
		after = after[1:]
	}

	combined := make([]string, 0, len(before)+len(after))
	combined = append(combined, before...)
	combined = append(combined, after...)
	remaining := strings.TrimRight(strings.Join(combined, "\n"), "\n")

	if strings.TrimSpace(remaining) == "" {
		if deleteIfEmpty {
			return FileAction{
				Name:   name,
				Path:   targetPath,
				Status: StatusRemoved,
				Detail: "Removed Andon ignore block (file became empty)",
			}, nil, nil
		}
		return FileAction{
			Name:   name,
			Path:   targetPath,
			Status: StatusUpdated,
			Detail: "Removed Andon ignore block",
		}, []byte(""), nil
	}

	return FileAction{
		Name:   name,
		Path:   targetPath,
		Status: StatusUpdated,
		Detail: "Removed Andon ignore block and preserved existing rules",
	}, []byte(remaining + "\n"), nil
}
