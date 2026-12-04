package shared

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// RepoRoot returns the current Git working tree top-level path.
func RepoRoot() (string, error) {
	out, _, err := RunCommand(context.Background(), "", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("failed to locate Git repository root: %w", err)
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return "", fmt.Errorf("failed to locate Git repository root: git returned empty path")
	}
	return filepath.Clean(filepath.FromSlash(root)), nil
}

// MainRepoRoot resolves the main repository working tree root from any worktree
// via `git rev-parse --git-common-dir`, returning "" when unavailable.
func MainRepoRoot(ctx context.Context, dir string) string {
	out, _, err := RunCommand(ctx, dir, "git", "rev-parse", "--git-common-dir")
	if err != nil {
		return ""
	}
	common := strings.TrimSpace(out)
	if common == "" {
		return ""
	}
	common = filepath.FromSlash(common)
	if !filepath.IsAbs(common) && dir != "" {
		common = filepath.Join(dir, common)
	}
	common = filepath.Clean(common)
	if strings.EqualFold(filepath.Base(common), ".git") {
		return filepath.Dir(common)
	}
	return ""
}

func IsProtectedBranch(branch, targetBranch string) bool {
	b := strings.TrimSpace(branch)
	return b == "" || b == targetBranch || b == "main" || b == "master"
}

func CurrentBranch(ctx context.Context, repoRoot string) string {
	out, _, err := RunCommand(ctx, repoRoot, "git", "branch", "--show-current")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// LocalBranchExists reports whether branchName is a deletable local branch
// (exists as an exact ref under refs/heads/, is not protected, and is not checked out).
func LocalBranchExists(ctx context.Context, repoRoot, branchName, targetBranch string) bool {
	if IsProtectedBranch(branchName, targetBranch) {
		return false
	}
	if CurrentBranch(ctx, repoRoot) == branchName {
		return false
	}
	_, _, err := RunCommand(ctx, repoRoot, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branchName)
	return err == nil
}
