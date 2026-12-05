package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// WorktreesBaseDir returns the external temporary directory holding Andon-managed isolated worktrees.
func WorktreesBaseDir() string {
	return filepath.Join(os.TempDir(), "andon-worktrees")
}

// ImplWorktreePath returns the deterministic external worktree path `<tmp>/andon-worktrees/issue-<N>-impl`.
func ImplWorktreePath(issueNum int) string {
	return filepath.Join(WorktreesBaseDir(), fmt.Sprintf("issue-%d-impl", issueNum))
}

// ReviewWorktreePath returns the deterministic external worktree path `<tmp>/andon-worktrees/issue-<N>-pr-<M>-review`.
func ReviewWorktreePath(issueNum, prNum int) string {
	return filepath.Join(WorktreesBaseDir(), fmt.Sprintf("issue-%d-pr-%d-review", issueNum, prNum))
}

// PrepareImplementWorktree deterministically creates or reuses `<tmp>/andon-worktrees/issue-<N>-impl`
// on branch `feat/issue-<N>` (created from `origin/<dev>` if available, else `<dev>`) without touching
// the main repository branch or working tree, syncs gitignored hook configs, and runs `andon worktree setup`
// when `worktree.cloneDirs` is configured.
func PrepareImplementWorktree(ctx context.Context, cfg *shared.Config, issueNum int, logs *LogBuffer) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.RepoRoot) == "" {
		return "", fmt.Errorf("repository config and RepoRoot are required")
	}
	if issueNum <= 0 {
		return "", fmt.Errorf("issue number must be positive, got %d", issueNum)
	}

	wtPath := ImplWorktreePath(issueNum)
	branch := fmt.Sprintf("feat/issue-%d", issueNum)
	dev := configuredDevBranchForConfig(cfg)

	worktrees := listRepoWorktrees(ctx, cfg.RepoRoot)
	normWTPath := canonicalPath(wtPath)
	registered := findWorktreeByPath(worktrees, normWTPath)

	_, statErr := os.Lstat(wtPath)
	switch {
	case statErr == nil:
		if registered == nil {
			return "", fmt.Errorf("worktree path %s already exists and is not a registered git worktree for %s; inspect or remove it manually", wtPath, cfg.RepoRoot)
		}
		if registered.Branch == "" || cfg.IsProtectedBranch(registered.Branch) {
			return "", fmt.Errorf("existing worktree %s is on protected or detached branch %q; clean up before retrying", wtPath, registered.Branch)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Reusing isolated worktree %s (branch: %s)", wtPath, registered.Branch))
		syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
		maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
		return wtPath, nil

	case !errors.Is(statErr, os.ErrNotExist):
		return "", fmt.Errorf("failed to inspect worktree path %s: %w", wtPath, statErr)
	}

	if registered != nil {
		// Directory was removed outside git; prune stale metadata before recreating.
		_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "prune")
		worktrees = listRepoWorktrees(ctx, cfg.RepoRoot)
	}

	if err := ensureBranchAvailableForNewWorktree(ctx, cfg.RepoRoot, worktrees, branch); err != nil {
		return "", err
	}

	if err := os.MkdirAll(WorktreesBaseDir(), 0o755); err != nil {
		return "", fmt.Errorf("failed to create worktree base directory %s: %w", WorktreesBaseDir(), err)
	}

	if dev != "" && hasRemoteOrigin(ctx, cfg.RepoRoot) {
		_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", dev)
	}

	if gitRefExists(ctx, cfg.RepoRoot, "refs/heads/"+branch) {
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", wtPath, branch); err != nil {
			return "", fmt.Errorf("failed to attach branch %s at %s: %w", branch, wtPath, err)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Attached existing branch %s in isolated worktree %s", branch, wtPath))
	} else {
		startPoint := resolveImplementStartPoint(ctx, cfg.RepoRoot, dev)
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", "--no-track", "-b", branch, wtPath, startPoint); err != nil {
			return "", fmt.Errorf("failed to create worktree %s on branch %s from %s: %w", wtPath, branch, startPoint, err)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Created isolated worktree %s on branch %s (from %s)", wtPath, branch, startPoint))
	}

	syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
	maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
	return wtPath, nil
}

// PrepareReworkWorktree deterministically prepares `<tmp>/andon-worktrees/issue-<N>-impl`
// checked out on `t.PRHeadRef` (fetching and fast-forwarding `origin/<PRHeadRef>` when available)
// without modifying or switching branches in the main repository working tree.
func PrepareReworkWorktree(ctx context.Context, cfg *shared.Config, t Task, logs *LogBuffer) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.RepoRoot) == "" {
		return "", fmt.Errorf("repository config and RepoRoot are required")
	}
	if t.IssueNumber <= 0 {
		return "", fmt.Errorf("issue number must be positive, got %d", t.IssueNumber)
	}
	branch := strings.TrimSpace(t.PRHeadRef)
	if branch == "" {
		return "", fmt.Errorf("PR #%d is missing head branch name (PRHeadRef)", t.PRNumber)
	}
	if cfg.IsProtectedBranch(branch) {
		return "", fmt.Errorf("refusing to check out protected branch %q in isolated rework worktree", branch)
	}
	if curMain := shared.CurrentBranch(ctx, cfg.RepoRoot); curMain == branch {
		return "", fmt.Errorf("branch %q is currently checked out in main repository %s; refusing to mutate main working tree", branch, cfg.RepoRoot)
	}

	hasOrigin := hasRemoteOrigin(ctx, cfg.RepoRoot)
	if hasOrigin {
		if _, _, fetchErr := shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", branch); fetchErr != nil {
			if !gitRefExists(ctx, cfg.RepoRoot, "refs/heads/"+branch) && !gitRefExists(ctx, cfg.RepoRoot, "refs/remotes/origin/"+branch) {
				return "", fmt.Errorf("failed to fetch PR branch %s from origin: %w", branch, fetchErr)
			}
		}
	}

	wtPath := ImplWorktreePath(t.IssueNumber)
	worktrees := listRepoWorktrees(ctx, cfg.RepoRoot)
	normWTPath := canonicalPath(wtPath)
	registered := findWorktreeByPath(worktrees, normWTPath)

	_, statErr := os.Lstat(wtPath)
	switch {
	case statErr == nil:
		if registered == nil {
			return "", fmt.Errorf("worktree path %s already exists and is not a registered git worktree for %s; inspect or remove it manually", wtPath, cfg.RepoRoot)
		}
		if registered.Branch != branch {
			if registered.Branch != "" && cfg.IsProtectedBranch(registered.Branch) {
				return "", fmt.Errorf("existing worktree %s is on protected branch %q; clean up before retrying", wtPath, registered.Branch)
			}
			if !isWorktreeClean(ctx, wtPath) {
				return "", fmt.Errorf("existing worktree %s has uncommitted changes on branch %q; cannot switch to PR branch %q", wtPath, registered.Branch, branch)
			}
			if err := ensureBranchAvailableElsewhere(worktrees, normWTPath, branch); err != nil {
				return "", err
			}
			if err := switchWorktreeToBranch(ctx, cfg.RepoRoot, wtPath, branch); err != nil {
				return "", err
			}
		}
		fastForwardWorktreeIfClean(ctx, cfg.RepoRoot, wtPath, branch, logs)
		appendWorktreeLog(logs, fmt.Sprintf("Prepared rework worktree %s on branch %s", wtPath, branch))
		syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
		maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
		return wtPath, nil

	case !errors.Is(statErr, os.ErrNotExist):
		return "", fmt.Errorf("failed to inspect worktree path %s: %w", wtPath, statErr)
	}

	if registered != nil {
		_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "prune")
		worktrees = listRepoWorktrees(ctx, cfg.RepoRoot)
	}
	if err := ensureBranchAvailableElsewhere(worktrees, normWTPath, branch); err != nil {
		return "", err
	}
	if err := os.MkdirAll(WorktreesBaseDir(), 0o755); err != nil {
		return "", fmt.Errorf("failed to create worktree base directory %s: %w", WorktreesBaseDir(), err)
	}

	switch {
	case gitRefExists(ctx, cfg.RepoRoot, "refs/heads/"+branch):
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", wtPath, branch); err != nil {
			return "", fmt.Errorf("failed to attach PR branch %s in %s: %w", branch, wtPath, err)
		}
		fastForwardWorktreeIfClean(ctx, cfg.RepoRoot, wtPath, branch, logs)
		appendWorktreeLog(logs, fmt.Sprintf("Attached PR branch %s in isolated worktree %s", branch, wtPath))

	case gitRefExists(ctx, cfg.RepoRoot, "refs/remotes/origin/"+branch):
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", "-b", branch, wtPath, "origin/"+branch); err != nil {
			return "", fmt.Errorf("failed to create rework worktree %s from origin/%s: %w", wtPath, branch, err)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Checked out origin/%s as %s in isolated worktree %s", branch, branch, wtPath))

	default:
		return "", fmt.Errorf("PR head branch %q does not exist locally or on origin", branch)
	}

	syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
	maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
	return wtPath, nil
}

var projectHookConfigRelPaths = []string{
	filepath.Join(".agents", "hooks.json"),
	filepath.Join(".claude", "settings.json"),
	filepath.Join(".claude", "settings.local.json"),
}

// syncProjectHookConfigs propagates untracked, gitignored project-local PreToolUse hook configs
// from repoRoot into an external child worktree so directly spawned implement/rework agents retain
// full PreToolUse guardrails while keeping `git status --porcelain` completely clean.
func syncProjectHookConfigs(ctx context.Context, repoRoot, wtPath string, logs *LogBuffer) {
	if strings.TrimSpace(repoRoot) == "" || strings.TrimSpace(wtPath) == "" {
		return
	}
	if canonicalPath(repoRoot) == canonicalPath(wtPath) {
		return
	}
	for _, rel := range projectHookConfigRelPaths {
		src := filepath.Join(repoRoot, rel)
		info, err := os.Stat(src)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		slashRel := filepath.ToSlash(rel)
		// Never overwrite a git-tracked hook config checked out in the worktree.
		if _, _, trackedErr := shared.RunCommand(ctx, wtPath, "git", "ls-files", "--error-unmatch", "--", slashRel); trackedErr == nil {
			continue
		}
		// Copy only when gitignored in wtPath so `git status --porcelain` stays clean.
		if _, _, ignErr := shared.RunCommand(ctx, wtPath, "git", "check-ignore", "-q", "--", slashRel); ignErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] skipping hook config %s in %s: not gitignored (would dirty worktree)", slashRel, wtPath))
			continue
		}
		data, readErr := os.ReadFile(src)
		if readErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] failed to read hook config %s: %v", slashRel, readErr))
			continue
		}
		dst := filepath.Join(wtPath, rel)
		if existing, existErr := os.ReadFile(dst); existErr == nil && bytes.Equal(existing, data) {
			continue
		}
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o755); mkErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] failed to create hook config dir for %s: %v", slashRel, mkErr))
			continue
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		if writeErr := os.WriteFile(dst, data, mode); writeErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] failed to propagate hook config %s into %s: %v", slashRel, wtPath, writeErr))
			continue
		}
		appendWorktreeLog(logs, fmt.Sprintf("Propagated hook config %s into %s", slashRel, wtPath))
	}
}

func configuredDevBranchForConfig(cfg *shared.Config) string {
	if cfg == nil {
		return ""
	}
	if s := strings.TrimSpace(cfg.Branches.Dev); s != "" {
		return s
	}
	return strings.TrimSpace(cfg.PR.TargetBranch)
}

func findWorktreeByPath(worktrees []IsolatedWorktree, normTarget string) *IsolatedWorktree {
	for i := range worktrees {
		if canonicalPath(worktrees[i].Path) == normTarget {
			return &worktrees[i]
		}
	}
	return nil
}

func ensureBranchAvailableForNewWorktree(ctx context.Context, repoRoot string, worktrees []IsolatedWorktree, branch string) error {
	if curMain := shared.CurrentBranch(ctx, repoRoot); curMain == branch {
		return fmt.Errorf("branch %q is currently checked out in main repository %s", branch, repoRoot)
	}
	return ensureBranchAvailableElsewhere(worktrees, "", branch)
}

func ensureBranchAvailableElsewhere(worktrees []IsolatedWorktree, allowedNormPath, branch string) error {
	for _, wt := range worktrees {
		if wt.Branch == branch && (allowedNormPath == "" || canonicalPath(wt.Path) != allowedNormPath) {
			return fmt.Errorf("branch %q is already checked out in worktree %s", branch, wt.Path)
		}
	}
	return nil
}

func hasRemoteOrigin(ctx context.Context, repoRoot string) bool {
	_, _, err := shared.RunCommand(ctx, repoRoot, "git", "remote", "get-url", "origin")
	return err == nil
}

func gitRefExists(ctx context.Context, repoRoot, ref string) bool {
	_, _, err := shared.RunCommand(ctx, repoRoot, "git", "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

func resolveImplementStartPoint(ctx context.Context, repoRoot, dev string) string {
	if dev != "" {
		if gitRefExists(ctx, repoRoot, "refs/remotes/origin/"+dev) {
			return "origin/" + dev
		}
		if gitRefExists(ctx, repoRoot, "refs/heads/"+dev) {
			return dev
		}
	}
	return "HEAD"
}

func isWorktreeClean(ctx context.Context, wtPath string) bool {
	out, _, err := shared.RunCommand(ctx, wtPath, "git", "status", "--porcelain")
	return err == nil && strings.TrimSpace(out) == ""
}

func switchWorktreeToBranch(ctx context.Context, repoRoot, wtPath, branch string) error {
	switch {
	case gitRefExists(ctx, repoRoot, "refs/heads/"+branch):
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", branch); err != nil {
			return fmt.Errorf("failed to switch worktree %s to %s: %w", wtPath, branch, err)
		}
		return nil
	case gitRefExists(ctx, repoRoot, "refs/remotes/origin/"+branch):
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", "-c", branch, "--track", "origin/"+branch); err != nil {
			return fmt.Errorf("failed to check out origin/%s in worktree %s: %w", branch, wtPath, err)
		}
		return nil
	default:
		return fmt.Errorf("PR head branch %q does not exist locally or on origin", branch)
	}
}

func fastForwardWorktreeIfClean(ctx context.Context, repoRoot, wtPath, branch string, logs *LogBuffer) {
	if !gitRefExists(ctx, repoRoot, "refs/remotes/origin/"+branch) || !isWorktreeClean(ctx, wtPath) {
		return
	}
	if _, _, err := shared.RunCommand(ctx, wtPath, "git", "merge", "--ff-only", "origin/"+branch); err != nil {
		appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] could not fast-forward %s to origin/%s: %v", branch, branch, err))
	}
}

func maybeRunWorktreeSetup(ctx context.Context, cfg *shared.Config, wtPath string, logs *LogBuffer) {
	if cfg == nil || len(cfg.Worktree.CloneDirs) == 0 {
		return
	}
	bin := resolveAndonExecutable()
	if bin == "" {
		appendWorktreeLog(logs, "[worktree][warn] skipping worktree setup: andon executable not found")
		return
	}
	if _, _, err := shared.RunCommand(ctx, wtPath, bin, "worktree", "setup"); err != nil {
		appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] andon worktree setup failed: %v", err))
		return
	}
	appendWorktreeLog(logs, fmt.Sprintf("Prepared CoW dependency directories in %s", wtPath))
}

func resolveAndonExecutable() string {
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && strings.TrimSpace(resolved) != "" {
			exe = resolved
		}
		exe = filepath.Clean(exe)
		base := strings.ToLower(filepath.Base(exe))
		// Never re-invoke a `go test` binary as `andon`.
		if !strings.HasSuffix(base, ".test") && !strings.HasSuffix(base, ".test.exe") &&
			(base == "andon" || base == "andon.exe") {
			return exe
		}
	}
	lookup := "andon"
	if runtime.GOOS == "windows" {
		lookup = "andon.exe"
	}
	if found, err := exec.LookPath(lookup); err == nil && strings.TrimSpace(found) != "" {
		return filepath.Clean(found)
	}
	return ""
}

func appendWorktreeLog(logs *LogBuffer, msg string) {
	if logs != nil && strings.TrimSpace(msg) != "" {
		logs.Append(msg)
	}
}
