package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

const worktreeContainerDir = ".andon-worktrees"

// WorktreeInfo reports the prepared external worktree path, checked-out branch,
// whether an existing worktree was reused, and any CoW clone results.
type WorktreeInfo struct {
	Path     string   `json:"path"`
	Branch   string   `json:"branch"`
	Reused   bool     `json:"reused"`
	Cloned   []string `json:"cloned,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// WorktreePreparer prepares an isolated implement worktree for an Issue.
type WorktreePreparer func(ctx context.Context, repoRoot string, cfg *shared.Config, issueNum int, linkedPR *github.PRSummary) (WorktreeInfo, error)

// WorktreePruner removes worktrees belonging to closed or status::done Issues.
type WorktreePruner func(ctx context.Context, repoRoot string, openIssues []github.IssueSummary, activeIssues map[int]bool) ([]string, error)

func sanitizeWorktreeRepoName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return "repo"
	}
	var b strings.Builder
	for _, r := range trimmed {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "repo"
	}
	return out
}

func resolveMainRootForWorktree(ctx context.Context, repoRoot string) (string, error) {
	trimmed := strings.TrimSpace(repoRoot)
	if trimmed == "" {
		return "", fmt.Errorf("repoRoot cannot be empty")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("failed to resolve absolute repoRoot %q: %w", repoRoot, err)
	}
	abs = filepath.Clean(abs)
	if mainRoot := shared.MainRepoRoot(ctx, abs); mainRoot != "" {
		if mainAbs, err := filepath.Abs(mainRoot); err == nil {
			return filepath.Clean(mainAbs), nil
		}
		return filepath.Clean(mainRoot), nil
	}
	return abs, nil
}

// WorktreeBaseDir returns the external directory holding isolated Andon worktrees
// for repoRoot: <repoParent>/.andon-worktrees (strictly outside repoRoot).
func WorktreeBaseDir(repoRoot string) (string, error) {
	trimmed := strings.TrimSpace(repoRoot)
	if trimmed == "" {
		return "", fmt.Errorf("repoRoot cannot be empty")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("failed to resolve absolute repoRoot %q: %w", repoRoot, err)
	}
	abs = filepath.Clean(abs)
	parent := filepath.Dir(abs)
	if parent == abs {
		return "", fmt.Errorf("cannot derive external worktree parent directory for root path %q", abs)
	}
	return filepath.Join(parent, worktreeContainerDir), nil
}

// IssueWorktreePath returns the deterministic external worktree path for an Issue:
// <repoParent>/.andon-worktrees/<repoName>-issue-<N>.
func IssueWorktreePath(repoRoot string, issueNum int) (string, error) {
	if issueNum <= 0 {
		return "", fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	baseDir, err := WorktreeBaseDir(repoRoot)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(strings.TrimSpace(repoRoot))
	if err != nil {
		return "", err
	}
	repoName := sanitizeWorktreeRepoName(filepath.Base(filepath.Clean(abs)))
	return filepath.Join(baseDir, fmt.Sprintf("%s-issue-%d", repoName, issueNum)), nil
}

func canonicalWorktreePath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(filepath.FromSlash(trimmed))
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func isRegisteredGitWorktree(ctx context.Context, mainRoot, wtPath string) bool {
	if _, err := os.Stat(filepath.Join(wtPath, ".git")); err != nil {
		return false
	}
	porcelain, _, err := shared.RunCommand(ctx, mainRoot, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	targetCanon := canonicalWorktreePath(wtPath)
	for _, line := range strings.Split(porcelain, "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasPrefix(line, "worktree ") {
			continue
		}
		candidate := canonicalWorktreePath(strings.TrimSpace(strings.TrimPrefix(line, "worktree ")))
		if shared.SamePath(runtime.GOOS, candidate, targetCanon) {
			return true
		}
	}
	return false
}

func gitRefExists(ctx context.Context, dir, ref string) bool {
	_, _, err := shared.RunCommand(ctx, dir, "git", "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

func hasOriginRemote(ctx context.Context, dir string) bool {
	_, _, err := shared.RunCommand(ctx, dir, "git", "remote", "get-url", "origin")
	return err == nil
}

// PrepareImplementWorktree creates or reuses an external isolated Git worktree at
// <repoParent>/.andon-worktrees/<repoName>-issue-<N>, checks out linkedPR.HeadRefName on rework
// rounds (fetching from origin when present), and executes CoW cloning for cfg.Worktree.CloneDirs.
func PrepareImplementWorktree(ctx context.Context, repoRoot string, cfg *shared.Config, issueNum int, linkedPR *github.PRSummary) (WorktreeInfo, error) {
	if issueNum <= 0 {
		return WorktreeInfo{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if strings.TrimSpace(repoRoot) == "" && cfg != nil {
		repoRoot = cfg.RepoRoot
	}
	mainRoot, err := resolveMainRootForWorktree(ctx, repoRoot)
	if err != nil {
		return WorktreeInfo{}, err
	}
	wtPath, err := IssueWorktreePath(mainRoot, issueNum)
	if err != nil {
		return WorktreeInfo{}, err
	}
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return WorktreeInfo{}, fmt.Errorf("failed to create worktree base directory: %w", err)
	}

	originAvailable := hasOriginRemote(ctx, mainRoot)
	registered := isRegisteredGitWorktree(ctx, mainRoot, wtPath)
	var (
		branchName string
		reused     bool
	)

	prBranch := ""
	if linkedPR != nil {
		prBranch = strings.TrimSpace(linkedPR.HeadRefName)
	}

	if prBranch != "" {
		// Rework round: fetch and check out the existing PR headRefName.
		branchName = prBranch
		var fetchErr error
		if originAvailable {
			if _, _, err := shared.RunCommand(ctx, mainRoot, "git", "fetch", "origin", prBranch); err != nil {
				if _, _, fallbackErr := shared.RunCommand(ctx, mainRoot, "git", "fetch", "origin"); fallbackErr != nil {
					fetchErr = err
				}
			}
		}
		remoteRef := "refs/remotes/origin/" + prBranch
		localRef := "refs/heads/" + prBranch
		hasRemote := gitRefExists(ctx, mainRoot, remoteRef)
		hasLocal := gitRefExists(ctx, mainRoot, localRef)

		if registered {
			reused = true
			switch {
			case hasRemote:
				if _, _, err := shared.RunCommand(ctx, wtPath, "git", "checkout", "-f", "-B", prBranch, remoteRef); err != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to update worktree %s to PR branch %s: %w", wtPath, prBranch, err)
				}
			case hasLocal:
				if _, _, err := shared.RunCommand(ctx, wtPath, "git", "checkout", "-f", prBranch); err != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to checkout local PR branch %s in worktree %s: %w", prBranch, wtPath, err)
				}
			default:
				if fetchErr != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to fetch PR branch %s from origin: %w", prBranch, fetchErr)
				}
				return WorktreeInfo{}, fmt.Errorf("linked PR branch %q not found locally or on origin", prBranch)
			}
		} else {
			if _, statErr := os.Stat(wtPath); statErr == nil {
				_ = os.RemoveAll(wtPath)
				_, _, _ = shared.RunCommand(ctx, mainRoot, "git", "worktree", "prune")
			}
			switch {
			case hasRemote:
				if _, _, err := shared.RunCommand(ctx, mainRoot, "git", "worktree", "add", "-B", prBranch, wtPath, remoteRef); err != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to create rework worktree %s for PR branch %s: %w", wtPath, prBranch, err)
				}
			case hasLocal:
				if _, _, err := shared.RunCommand(ctx, mainRoot, "git", "worktree", "add", wtPath, prBranch); err != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to create rework worktree %s for local PR branch %s: %w", wtPath, prBranch, err)
				}
			default:
				if fetchErr != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to fetch PR branch %s from origin: %w", prBranch, fetchErr)
				}
				return WorktreeInfo{}, fmt.Errorf("linked PR branch %q not found locally or on origin", prBranch)
			}
		}
	} else {
		// Initial implement round: branch from base dev/target branch.
		branchName = fmt.Sprintf("feat/issue-%d", issueNum)
		baseBranch := ""
		if cfg != nil {
			baseBranch = strings.TrimSpace(cfg.Branches.Dev)
			if baseBranch == "" {
				baseBranch = strings.TrimSpace(cfg.PR.TargetBranch)
			}
		}
		if originAvailable && baseBranch != "" {
			_, _, _ = shared.RunCommand(ctx, mainRoot, "git", "fetch", "origin", baseBranch)
		}
		startPoint := "HEAD"
		if baseBranch != "" {
			switch {
			case gitRefExists(ctx, mainRoot, "refs/remotes/origin/"+baseBranch):
				startPoint = "refs/remotes/origin/" + baseBranch
			case gitRefExists(ctx, mainRoot, "refs/heads/"+baseBranch):
				startPoint = baseBranch
			}
		}

		if registered {
			reused = true
			if cur := shared.CurrentBranch(ctx, wtPath); cur != branchName {
				if gitRefExists(ctx, mainRoot, "refs/heads/"+branchName) {
					if _, _, err := shared.RunCommand(ctx, wtPath, "git", "checkout", branchName); err != nil {
						return WorktreeInfo{}, fmt.Errorf("failed to checkout branch %s in worktree %s: %w", branchName, wtPath, err)
					}
				} else {
					if _, _, err := shared.RunCommand(ctx, wtPath, "git", "checkout", "-b", branchName, startPoint); err != nil {
						return WorktreeInfo{}, fmt.Errorf("failed to create branch %s in worktree %s: %w", branchName, wtPath, err)
					}
				}
			}
		} else {
			if _, statErr := os.Stat(wtPath); statErr == nil {
				_ = os.RemoveAll(wtPath)
				_, _, _ = shared.RunCommand(ctx, mainRoot, "git", "worktree", "prune")
			}
			if gitRefExists(ctx, mainRoot, "refs/heads/"+branchName) {
				if _, _, err := shared.RunCommand(ctx, mainRoot, "git", "worktree", "add", wtPath, branchName); err != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to attach worktree %s to existing branch %s: %w", wtPath, branchName, err)
				}
			} else {
				if _, _, err := shared.RunCommand(ctx, mainRoot, "git", "worktree", "add", "-b", branchName, wtPath, startPoint); err != nil {
					return WorktreeInfo{}, fmt.Errorf("failed to create worktree %s on branch %s from %s: %w", wtPath, branchName, startPoint, err)
				}
			}
		}
	}

	var cloneDirs []string
	if cfg != nil {
		cloneDirs = cfg.Worktree.CloneDirs
	}
	_, cloned, warnings := shared.SetupWorktreeCloneDirs(ctx, mainRoot, wtPath, cloneDirs)

	return WorktreeInfo{
		Path:     wtPath,
		Branch:   branchName,
		Reused:   reused,
		Cloned:   cloned,
		Warnings: warnings,
	}, nil
}

// RemoveIssueWorktree removes the external Git worktree for issueNum (if present)
// and prunes stale worktree metadata.
func RemoveIssueWorktree(ctx context.Context, repoRoot string, issueNum int) (bool, error) {
	mainRoot, err := resolveMainRootForWorktree(ctx, repoRoot)
	if err != nil {
		return false, err
	}
	wtPath, err := IssueWorktreePath(mainRoot, issueNum)
	if err != nil {
		return false, err
	}
	if _, statErr := os.Stat(wtPath); os.IsNotExist(statErr) {
		return false, nil
	}
	_, _, removeErr := shared.RunCommand(ctx, mainRoot, "git", "worktree", "remove", "--force", wtPath)
	if _, statErr := os.Stat(wtPath); statErr == nil {
		if rmAllErr := os.RemoveAll(wtPath); rmAllErr != nil && removeErr == nil {
			removeErr = rmAllErr
		}
	}
	_, _, _ = shared.RunCommand(ctx, mainRoot, "git", "worktree", "prune")
	if removeErr != nil {
		if _, statErr := os.Stat(wtPath); os.IsNotExist(statErr) {
			return true, nil
		}
		return false, fmt.Errorf("failed to remove worktree %s: %w", wtPath, removeErr)
	}
	return true, nil
}

// PruneClosedWorktrees removes external worktrees under <repoParent>/.andon-worktrees matching
// <repoName>-issue-<N> whenever Issue #N is closed, marked status::done, or absent from openIssues,
// while skipping any Issue currently tracked in activeIssues.
func PruneClosedWorktrees(ctx context.Context, repoRoot string, openIssues []github.IssueSummary, activeIssues map[int]bool) ([]string, error) {
	mainRoot, err := resolveMainRootForWorktree(ctx, repoRoot)
	if err != nil {
		return nil, err
	}
	baseDir, err := WorktreeBaseDir(mainRoot)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read worktree base directory %s: %w", baseDir, err)
	}

	keep := make(map[int]bool, len(openIssues)+len(activeIssues))
	for _, iss := range openIssues {
		if strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED") {
			continue
		}
		ts := iss.TaskStatusLabels()
		if ts.Managed && ts.Valid && ts.Status == github.LabelStatusDone {
			continue
		}
		keep[iss.Number] = true
	}
	for num, active := range activeIssues {
		if active {
			keep[num] = true
		}
	}

	prefix := sanitizeWorktreeRepoName(filepath.Base(mainRoot)) + "-issue-"
	var (
		pruned   []string
		firstErr error
	)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		numStr := strings.TrimPrefix(name, prefix)
		issueNum, parseErr := strconv.Atoi(numStr)
		if parseErr != nil || issueNum <= 0 {
			continue
		}
		if keep[issueNum] {
			continue
		}

		wtPath := filepath.Join(baseDir, name)
		_, _, rmErr := shared.RunCommand(ctx, mainRoot, "git", "worktree", "remove", "--force", wtPath)
		if _, statErr := os.Stat(wtPath); statErr == nil {
			if rmAllErr := os.RemoveAll(wtPath); rmAllErr != nil && rmErr == nil {
				rmErr = rmAllErr
			}
		}
		if _, statErr := os.Stat(wtPath); os.IsNotExist(statErr) {
			pruned = append(pruned, wtPath)
		} else if rmErr != nil && firstErr == nil {
			firstErr = rmErr
		}
	}
	if len(pruned) > 0 {
		_, _, _ = shared.RunCommand(ctx, mainRoot, "git", "worktree", "prune")
		sort.Strings(pruned)
	}
	return pruned, firstErr
}
