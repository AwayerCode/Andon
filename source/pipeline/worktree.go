package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// WorktreesBaseDir returns the external temporary directory holding Andon-managed isolated worktrees.
func WorktreesBaseDir() string {
	return filepath.Join(os.TempDir(), "andon-worktrees")
}

// TaskWorktreePath returns the deterministic single-task external worktree path `<tmp>/andon-worktrees/issue-<N>`.
func TaskWorktreePath(issueNum int) string {
	return filepath.Join(WorktreesBaseDir(), fmt.Sprintf("issue-%d", issueNum))
}

// PrepareImplementWorktree deterministically creates or reuses `<tmp>/andon-worktrees/issue-<N>`
// on branch `feat/issue-<N>` (created from `origin/<dev>` if available, else `<dev>`) without touching
// the main repository branch or working tree, syncs gitignored hook configs, and executes in-process
// atomic CoW cloning when `worktree.cloneDirs` is configured. If the existing task worktree is on
// detached HEAD (e.g. after Verify), it switches cleanly onto `feat/issue-<N>`.
func PrepareImplementWorktree(ctx context.Context, cfg *shared.Config, issueNum int, logs *LogBuffer) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.RepoRoot) == "" {
		return "", fmt.Errorf("repository config and RepoRoot are required")
	}
	if issueNum <= 0 {
		return "", fmt.Errorf("issue number must be positive, got %d", issueNum)
	}

	wtPath := TaskWorktreePath(issueNum)
	branch := fmt.Sprintf("feat/issue-%d", issueNum)
	dev := configuredDevBranchForConfig(cfg)

	worktrees, mainBranch, foundMain := listRepoWorktreesWithMain(ctx, cfg.RepoRoot)
	normWTPath := canonicalPath(wtPath)
	registered := findWorktreeByPath(worktrees, normWTPath)

	_, statErr := os.Lstat(wtPath)
	switch {
	case statErr == nil:
		if registered == nil {
			return "", fmt.Errorf("worktree path %s already exists and is not a registered git worktree for %s; inspect or remove it manually", wtPath, cfg.RepoRoot)
		}
		if registered.Branch != "" && cfg.IsProtectedBranch(registered.Branch) {
			return "", fmt.Errorf("existing worktree %s is on protected branch %q; clean up before retrying", wtPath, registered.Branch)
		}
		if registered.Branch == "" {
			if !isWorktreeClean(ctx, wtPath) {
				return "", fmt.Errorf("existing worktree %s has uncommitted changes on detached HEAD; clean up before retrying", wtPath)
			}
			curMain := mainBranch
			if !foundMain {
				curMain = shared.CurrentBranch(ctx, cfg.RepoRoot)
			}
			if curMain == branch {
				return "", fmt.Errorf("branch %q is currently checked out in main repository %s", branch, cfg.RepoRoot)
			}
			if err := ensureBranchAvailableElsewhere(worktrees, normWTPath, branch); err != nil {
				return "", err
			}
			if dev != "" && hasRemoteOrigin(ctx, cfg.RepoRoot) {
				_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", dev)
			}
			queryRefs := []string{"refs/heads/" + branch, "refs/remotes/origin/" + branch}
			if dev != "" {
				queryRefs = append(queryRefs, "refs/remotes/origin/"+dev, "refs/heads/"+dev)
			}
			refs := gitExistingRefs(ctx, cfg.RepoRoot, queryRefs...)
			switch {
			case refs["refs/heads/"+branch]:
				if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", branch); err != nil {
					return "", fmt.Errorf("failed to switch worktree %s to %s: %w", wtPath, branch, err)
				}
			case refs["refs/remotes/origin/"+branch]:
				if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", "-c", branch, "--track", "origin/"+branch); err != nil {
					return "", fmt.Errorf("failed to check out origin/%s in worktree %s: %w", branch, wtPath, err)
				}
			default:
				startPoint := resolveImplementStartPointFromRefs(refs, dev)
				if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", "--no-track", "-c", branch, startPoint); err != nil {
					return "", fmt.Errorf("failed to switch worktree %s onto new branch %s from %s: %w", wtPath, branch, startPoint, err)
				}
			}
			appendWorktreeLog(logs, fmt.Sprintf("Switched isolated worktree %s from detached HEAD to branch %s", wtPath, branch))
			syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
			maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
			return wtPath, nil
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
		worktrees, mainBranch, foundMain = listRepoWorktreesWithMain(ctx, cfg.RepoRoot)
	}

	if err := ensureBranchAvailableForNewWorktree(ctx, cfg.RepoRoot, worktrees, mainBranch, foundMain, branch); err != nil {
		return "", err
	}

	if err := os.MkdirAll(WorktreesBaseDir(), 0o755); err != nil {
		return "", fmt.Errorf("failed to create worktree base directory %s: %w", WorktreesBaseDir(), err)
	}

	if dev != "" && hasRemoteOrigin(ctx, cfg.RepoRoot) {
		_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", dev)
	}

	queryRefs := []string{"refs/heads/" + branch}
	if dev != "" {
		queryRefs = append(queryRefs, "refs/remotes/origin/"+dev, "refs/heads/"+dev)
	}
	refs := gitExistingRefs(ctx, cfg.RepoRoot, queryRefs...)

	if refs["refs/heads/"+branch] {
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", wtPath, branch); err != nil {
			return "", fmt.Errorf("failed to attach branch %s at %s: %w", branch, wtPath, err)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Attached existing branch %s in isolated worktree %s", branch, wtPath))
	} else {
		startPoint := resolveImplementStartPointFromRefs(refs, dev)
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", "--no-track", "-b", branch, wtPath, startPoint); err != nil {
			return "", fmt.Errorf("failed to create worktree %s on branch %s from %s: %w", wtPath, branch, startPoint, err)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Created isolated worktree %s on branch %s (from %s)", wtPath, branch, startPoint))
	}

	syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
	maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
	return wtPath, nil
}

// PrepareReworkWorktree deterministically prepares `<tmp>/andon-worktrees/issue-<N>`
// checked out on `t.PRHeadRef` (fetching and fast-forwarding `origin/<PRHeadRef>` when available,
// including switching cleanly from a detached Verify checkout) without modifying or switching
// branches in the main repository working tree.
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

	worktrees, mainBranch, foundMain := listRepoWorktreesWithMain(ctx, cfg.RepoRoot)
	curMain := mainBranch
	if !foundMain {
		curMain = shared.CurrentBranch(ctx, cfg.RepoRoot)
	}
	if curMain == branch {
		return "", fmt.Errorf("branch %q is currently checked out in main repository %s; refusing to mutate main working tree", branch, cfg.RepoRoot)
	}

	hasOrigin := hasRemoteOrigin(ctx, cfg.RepoRoot)
	var fetchErr error
	if hasOrigin {
		_, _, fetchErr = shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", branch)
	}

	localRef := "refs/heads/" + branch
	remoteRef := "refs/remotes/origin/" + branch
	refs := gitExistingRefs(ctx, cfg.RepoRoot, localRef, remoteRef)
	if fetchErr != nil && !refs[localRef] && !refs[remoteRef] {
		return "", fmt.Errorf("failed to fetch PR branch %s from origin: %w", branch, fetchErr)
	}

	wtPath := TaskWorktreePath(t.IssueNumber)
	normWTPath := canonicalPath(wtPath)
	registered := findWorktreeByPath(worktrees, normWTPath)

	_, statErr := os.Lstat(wtPath)
	switch {
	case statErr == nil:
		if registered == nil {
			return "", fmt.Errorf("worktree path %s already exists and is not a registered git worktree for %s; inspect or remove it manually", wtPath, cfg.RepoRoot)
		}
		alreadyClean := false
		createdFromOrigin := false
		if registered.Branch != branch {
			if registered.Branch != "" && cfg.IsProtectedBranch(registered.Branch) {
				return "", fmt.Errorf("existing worktree %s is on protected branch %q; clean up before retrying", wtPath, registered.Branch)
			}
			if !isWorktreeClean(ctx, wtPath) {
				branchLabel := registered.Branch
				if branchLabel == "" {
					branchLabel = "(detached HEAD)"
				}
				return "", fmt.Errorf("existing worktree %s has uncommitted changes on branch %q; cannot switch to PR branch %q", wtPath, branchLabel, branch)
			}
			if err := ensureBranchAvailableElsewhere(worktrees, normWTPath, branch); err != nil {
				return "", err
			}
			var swErr error
			createdFromOrigin, swErr = switchWorktreeToBranchFromRefs(ctx, wtPath, branch, refs)
			if swErr != nil {
				return "", swErr
			}
			alreadyClean = true
		}
		if !createdFromOrigin {
			fastForwardWorktreeIfClean(ctx, wtPath, branch, refs[remoteRef], alreadyClean, logs)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Prepared rework worktree %s on branch %s", wtPath, branch))
		syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
		maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
		return wtPath, nil

	case !errors.Is(statErr, os.ErrNotExist):
		return "", fmt.Errorf("failed to inspect worktree path %s: %w", wtPath, statErr)
	}

	if registered != nil {
		_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "prune")
		worktrees, _, _ = listRepoWorktreesWithMain(ctx, cfg.RepoRoot)
	}
	if err := ensureBranchAvailableElsewhere(worktrees, normWTPath, branch); err != nil {
		return "", err
	}
	if err := os.MkdirAll(WorktreesBaseDir(), 0o755); err != nil {
		return "", fmt.Errorf("failed to create worktree base directory %s: %w", WorktreesBaseDir(), err)
	}

	switch {
	case refs[localRef]:
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", wtPath, branch); err != nil {
			return "", fmt.Errorf("failed to attach PR branch %s in %s: %w", branch, wtPath, err)
		}
		fastForwardWorktreeIfClean(ctx, wtPath, branch, refs[remoteRef], true, logs)
		appendWorktreeLog(logs, fmt.Sprintf("Attached PR branch %s in isolated worktree %s", branch, wtPath))

	case refs[remoteRef]:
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

// PrepareVerifyWorktree deterministically prepares `<tmp>/andon-worktrees/issue-<N>`
// for read-only Verify review: reuses the existing task worktree (or initializes it detached
// when absent, e.g. for a semi-auto PR), fetches `origin <PRHeadRef>` when needed, force-syncs
// to `t.PRHeadOID` (`git checkout --force --detach <PRHeadOID>` + `git clean -fd`), propagates
// gitignored hook configs, and runs CoW setup without mutating the main repository working tree.
func PrepareVerifyWorktree(ctx context.Context, cfg *shared.Config, t Task, logs *LogBuffer) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.RepoRoot) == "" {
		return "", fmt.Errorf("repository config and RepoRoot are required")
	}
	if t.IssueNumber <= 0 {
		return "", fmt.Errorf("issue number must be positive, got %d", t.IssueNumber)
	}
	headOID := strings.TrimSpace(t.PRHeadOID)
	if headOID == "" {
		return "", fmt.Errorf("PR #%d is missing head commit OID (PRHeadOID)", t.PRNumber)
	}
	if strings.HasPrefix(headOID, "-") {
		return "", fmt.Errorf("invalid PR head commit OID %q", headOID)
	}
	headRef := strings.TrimSpace(t.PRHeadRef)

	if !hasCommitObject(ctx, cfg.RepoRoot, headOID) {
		if hasRemoteOrigin(ctx, cfg.RepoRoot) {
			var fetchErr error
			if headRef != "" && !strings.HasPrefix(headRef, "-") {
				_, _, fetchErr = shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", headRef)
			}
			if !hasCommitObject(ctx, cfg.RepoRoot, headOID) {
				if _, _, oidFetchErr := shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", headOID); oidFetchErr != nil && fetchErr == nil {
					fetchErr = oidFetchErr
				}
			}
			if !hasCommitObject(ctx, cfg.RepoRoot, headOID) && fetchErr != nil {
				return "", fmt.Errorf("failed to fetch commit %s for PR #%d from origin: %w", headOID, t.PRNumber, fetchErr)
			}
		}
		if !hasCommitObject(ctx, cfg.RepoRoot, headOID) {
			return "", fmt.Errorf("PR #%d head commit %q is not available locally or on origin", t.PRNumber, headOID)
		}
	}

	worktrees, _, _ := listRepoWorktreesWithMain(ctx, cfg.RepoRoot)
	wtPath := TaskWorktreePath(t.IssueNumber)
	normWTPath := canonicalPath(wtPath)
	registered := findWorktreeByPath(worktrees, normWTPath)

	_, statErr := os.Lstat(wtPath)
	switch {
	case statErr == nil:
		if registered == nil {
			return "", fmt.Errorf("worktree path %s already exists and is not a registered git worktree for %s; inspect or remove it manually", wtPath, cfg.RepoRoot)
		}
		if registered.Branch != "" && cfg.IsProtectedBranch(registered.Branch) {
			return "", fmt.Errorf("existing worktree %s is on protected branch %q; clean up before retrying", wtPath, registered.Branch)
		}
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "checkout", "--force", "--detach", headOID); err != nil {
			return "", fmt.Errorf("failed to detach worktree %s at %s: %w", wtPath, headOID, err)
		}
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "clean", "-fd"); err != nil {
			return "", fmt.Errorf("failed to clean worktree %s: %w", wtPath, err)
		}
		appendWorktreeLog(logs, fmt.Sprintf("Synced isolated worktree %s to detached HEAD %s", wtPath, shortOID(headOID)))
		syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
		maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
		return wtPath, nil

	case !errors.Is(statErr, os.ErrNotExist):
		return "", fmt.Errorf("failed to inspect worktree path %s: %w", wtPath, statErr)
	}

	if registered != nil {
		_, _, _ = shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "prune")
	}
	if err := os.MkdirAll(WorktreesBaseDir(), 0o755); err != nil {
		return "", fmt.Errorf("failed to create worktree base directory %s: %w", WorktreesBaseDir(), err)
	}
	if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", "--detach", wtPath, headOID); err != nil {
		return "", fmt.Errorf("failed to create verify worktree %s at %s: %w", wtPath, headOID, err)
	}
	appendWorktreeLog(logs, fmt.Sprintf("Created isolated verify worktree %s at detached HEAD %s", wtPath, shortOID(headOID)))
	syncProjectHookConfigs(ctx, cfg.RepoRoot, wtPath, logs)
	maybeRunWorktreeSetup(ctx, cfg, wtPath, logs)
	return wtPath, nil
}

func hasCommitObject(ctx context.Context, repoRoot, oid string) bool {
	_, _, err := shared.RunCommand(ctx, repoRoot, "git", "cat-file", "-e", oid+"^{commit}")
	return err == nil
}

var projectHookConfigRelPaths = []string{
	filepath.Join(".agents", "hooks.json"),
	filepath.Join(".claude", "settings.json"),
	filepath.Join(".claude", "settings.local.json"),
}

type hookConfigCandidate struct {
	rel      string
	slashRel string
	dst      string
	data     []byte
	mode     os.FileMode
}

// syncProjectHookConfigs propagates untracked, gitignored project-local PreToolUse hook configs
// from repoRoot into an external child worktree so directly spawned implement/rework/verify agents
// retain full PreToolUse guardrails while keeping `git status --porcelain` completely clean.
func syncProjectHookConfigs(ctx context.Context, repoRoot, wtPath string, logs *LogBuffer) {
	if strings.TrimSpace(repoRoot) == "" || strings.TrimSpace(wtPath) == "" {
		return
	}
	if canonicalPath(repoRoot) == canonicalPath(wtPath) {
		return
	}

	var candidates []hookConfigCandidate
	for _, rel := range projectHookConfigRelPaths {
		src := filepath.Join(repoRoot, rel)
		info, err := os.Stat(src)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		slashRel := filepath.ToSlash(rel)
		data, readErr := os.ReadFile(src)
		if readErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] failed to read hook config %s: %v", slashRel, readErr))
			continue
		}
		dst := filepath.Join(wtPath, rel)
		if existing, existErr := os.ReadFile(dst); existErr == nil && bytes.Equal(existing, data) {
			continue
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		candidates = append(candidates, hookConfigCandidate{
			rel:      rel,
			slashRel: slashRel,
			dst:      dst,
			data:     data,
			mode:     mode,
		})
	}
	if len(candidates) == 0 {
		return
	}

	candidatePaths := make([]string, len(candidates))
	for i, c := range candidates {
		candidatePaths[i] = c.slashRel
	}
	// Batch tracked check across all candidates; fail safe on git error to never overwrite tracked files.
	lsArgs := append([]string{"ls-files", "-z", "--"}, candidatePaths...)
	lsOut, _, lsErr := shared.RunCommand(ctx, wtPath, "git", lsArgs...)
	if lsErr != nil {
		appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] skipping hook config sync in %s: failed to inspect tracked files: %v", wtPath, lsErr))
		return
	}
	tracked := parseGitPathSet(lsOut)

	untracked := make([]hookConfigCandidate, 0, len(candidates))
	untrackedPaths := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if tracked[c.slashRel] {
			continue
		}
		untracked = append(untracked, c)
		untrackedPaths = append(untrackedPaths, c.slashRel)
	}
	if len(untracked) == 0 {
		return
	}

	// Copy only gitignored files so `git status --porcelain` stays clean.
	// Note: `git check-ignore` rejects `-z` with pathspec args (`-z only makes sense with --stdin`),
	// so pass paths directly after `--` (all hook config paths are fixed ASCII paths without spaces).
	ignArgs := append([]string{"check-ignore", "--"}, untrackedPaths...)
	ignOut, _, _ := shared.RunCommand(ctx, wtPath, "git", ignArgs...)
	ignored := parseGitPathSet(ignOut)

	for _, c := range untracked {
		if !ignored[c.slashRel] {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] skipping hook config %s in %s: not gitignored (would dirty worktree)", c.slashRel, wtPath))
			continue
		}
		if mkErr := os.MkdirAll(filepath.Dir(c.dst), 0o755); mkErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] failed to create hook config dir for %s: %v", c.slashRel, mkErr))
			continue
		}
		if writeErr := os.WriteFile(c.dst, c.data, c.mode); writeErr != nil {
			appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] failed to propagate hook config %s into %s: %v", c.slashRel, wtPath, writeErr))
			continue
		}
		appendWorktreeLog(logs, fmt.Sprintf("Propagated hook config %s into %s", c.slashRel, wtPath))
	}
}

func parseGitPathSet(out string) map[string]bool {
	set := make(map[string]bool)
	for _, entry := range strings.FieldsFunc(out, func(r rune) bool {
		return r == '\x00' || r == '\n' || r == '\r'
	}) {
		if cleaned := filepath.ToSlash(strings.TrimSpace(entry)); cleaned != "" {
			set[cleaned] = true
		}
	}
	return set
}

func listRepoWorktreesWithMain(ctx context.Context, repoRoot string) (worktrees []IsolatedWorktree, mainBranch string, foundMain bool) {
	if repoRoot == "" {
		return nil, "", false
	}
	out, _, err := shared.RunCommand(ctx, repoRoot, "git", "worktree", "list", "--porcelain")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil, "", false
	}
	normRoot := canonicalPath(repoRoot)

	var curPath, curBranch string
	var curLocked bool
	flush := func() {
		if curPath == "" {
			return
		}
		if shared.SamePath(runtime.GOOS, canonicalPath(curPath), normRoot) {
			mainBranch = curBranch
			foundMain = true
			return
		}
		worktrees = append(worktrees, IsolatedWorktree{
			Path:   curPath,
			Branch: curBranch,
			Locked: curLocked,
		})
	}
	for _, rawLine := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		switch {
		case line == "":
			flush()
			curPath, curBranch, curLocked = "", "", false
		case strings.HasPrefix(line, "worktree "):
			curPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			curBranch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "locked" || strings.HasPrefix(line, "locked "):
			curLocked = true
		}
	}
	flush()
	return worktrees, mainBranch, foundMain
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

func ensureBranchAvailableForNewWorktree(ctx context.Context, repoRoot string, worktrees []IsolatedWorktree, mainBranch string, foundMain bool, branch string) error {
	curMain := mainBranch
	if !foundMain {
		curMain = shared.CurrentBranch(ctx, repoRoot)
	}
	if curMain == branch {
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

func gitExistingRefs(ctx context.Context, repoRoot string, refs ...string) map[string]bool {
	found := make(map[string]bool)
	query := make([]string, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, r := range refs {
		r = strings.TrimSpace(r)
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		query = append(query, r)
	}
	if len(query) == 0 {
		return found
	}
	args := append([]string{"show-ref", "--"}, query...)
	out, _, _ := shared.RunCommand(ctx, repoRoot, "git", args...)
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && seen[fields[1]] {
			found[fields[1]] = true
		}
	}
	return found
}

func resolveImplementStartPointFromRefs(refs map[string]bool, dev string) string {
	if dev != "" {
		if refs["refs/remotes/origin/"+dev] {
			return "origin/" + dev
		}
		if refs["refs/heads/"+dev] {
			return dev
		}
	}
	return "HEAD"
}

func isWorktreeClean(ctx context.Context, wtPath string) bool {
	out, _, err := shared.RunCommand(ctx, wtPath, "git", "status", "--porcelain")
	return err == nil && strings.TrimSpace(out) == ""
}

func switchWorktreeToBranchFromRefs(ctx context.Context, wtPath, branch string, refs map[string]bool) (createdFromOrigin bool, err error) {
	switch {
	case refs["refs/heads/"+branch]:
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", branch); err != nil {
			return false, fmt.Errorf("failed to switch worktree %s to %s: %w", wtPath, branch, err)
		}
		return false, nil
	case refs["refs/remotes/origin/"+branch]:
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "switch", "-c", branch, "--track", "origin/"+branch); err != nil {
			return false, fmt.Errorf("failed to check out origin/%s in worktree %s: %w", branch, wtPath, err)
		}
		return true, nil
	default:
		return false, fmt.Errorf("PR head branch %q does not exist locally or on origin", branch)
	}
}

func fastForwardWorktreeIfClean(ctx context.Context, wtPath, branch string, hasOriginBranch, alreadyClean bool, logs *LogBuffer) {
	if !hasOriginBranch {
		return
	}
	if !alreadyClean && !isWorktreeClean(ctx, wtPath) {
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
	planned, cloned, warnings := shared.SetupWorktreeCloneDirs(ctx, cfg.RepoRoot, wtPath, cfg.Worktree.CloneDirs)
	for _, w := range warnings {
		appendWorktreeLog(logs, fmt.Sprintf("[worktree][warn] %s", w))
	}
	if len(planned) > 0 && len(cloned) > 0 {
		appendWorktreeLog(logs, fmt.Sprintf("Prepared CoW dependency directories in %s (%s)", wtPath, strings.Join(cloned, ", ")))
	}
}

func appendWorktreeLog(logs *LogBuffer, msg string) {
	if logs != nil && strings.TrimSpace(msg) != "" {
		logs.Append(msg)
	}
}
