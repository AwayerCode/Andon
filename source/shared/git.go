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

func ListLocalBranches(ctx context.Context, repoRoot string) []string {
	out, _, err := RunCommand(ctx, repoRoot, "git", "branch", "--format=%(refname:short)")
	if err != nil {
		return nil
	}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		if b := strings.TrimSpace(line); b != "" {
			branches = append(branches, b)
		}
	}
	return branches
}

func LocalBranchExists(ctx context.Context, repoRoot, branchName, targetBranch string) bool {
	if IsProtectedBranch(branchName, targetBranch) {
		return false
	}
	if CurrentBranch(ctx, repoRoot) == branchName {
		return false
	}
	out, _, err := RunCommand(ctx, repoRoot, "git", "branch", "--list", branchName)
	return err == nil && strings.TrimSpace(out) != ""
}
