package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// BranchCheck describes the repository's current branch vs configured branches.dev.
type BranchCheck struct {
	CurrentBranch string
	DevBranch     string
	OnDev         bool
	Dirty         bool
}

// IsolatedWorktree describes a non-main git worktree managed by Andon/agent runs.
type IsolatedWorktree struct {
	Path   string
	Branch string
	Locked bool
}

// WorktreeWIP summarizes preserved uncommitted or unpushed work inside an isolated worktree.
type WorktreeWIP struct {
	Path            string
	Branch          string
	DirtyFiles      int // count of lines in `git status --porcelain`
	UnpushedCommits int // count of commits ahead of upstream / origin/<dev> (best-effort)
}

// ClearPlan previews everything the Clear action will stop and remove.
type ClearPlan struct {
	ActiveWorkers int
	Worktrees     []IsolatedWorktree
	Branches      []string
	HistoryItems  int
	DoneItems     int
}

// ClearResult reports what the Clear action cleaned up.
type ClearResult struct {
	StoppedWorkers   int
	RemovedWorktrees int
	RemovedBranches  int
	Warnings         []string
}

var (
	andonWorktreeBaseRe = regexp.MustCompile(`^issue-[1-9]\d*$`)
	andonBranchNameRe   = regexp.MustCompile(`^(?:(?:feat|fix|andon)/issue-[1-9]\d*|subagent-|worktree-agent-)`)
)

// InspectBranch checks whether repoRoot is currently checked out on devBranch and whether it has uncommitted changes.
func InspectBranch(ctx context.Context, repoRoot, devBranch string) BranchCheck {
	dev := strings.TrimSpace(devBranch)
	if repoRoot == "" || dev == "" {
		return BranchCheck{DevBranch: dev, OnDev: true}
	}
	if _, _, err := shared.RunCommand(ctx, repoRoot, "git", "rev-parse", "--git-dir"); err != nil {
		// Non-git directory (e.g. demo or mock unit test without git repo): skip branch gate.
		return BranchCheck{CurrentBranch: dev, DevBranch: dev, OnDev: true}
	}
	cur := shared.CurrentBranch(ctx, repoRoot)
	statusOut, _, _ := shared.RunCommand(ctx, repoRoot, "git", "status", "--porcelain")
	return BranchCheck{
		CurrentBranch: cur,
		DevBranch:     dev,
		OnDev:         cur == dev,
		Dirty:         strings.TrimSpace(statusOut) != "",
	}
}

// SwitchToDevBranch safely switches repoRoot to devBranch (refusing if working tree is dirty).
func SwitchToDevBranch(ctx context.Context, repoRoot, devBranch string) error {
	dev := strings.TrimSpace(devBranch)
	if repoRoot == "" || dev == "" {
		return fmt.Errorf("dev branch is not configured")
	}
	statusOut, _, err := shared.RunCommand(ctx, repoRoot, "git", "status", "--porcelain")
	if err == nil && strings.TrimSpace(statusOut) != "" {
		return fmt.Errorf("working tree has uncommitted changes; commit or stash them before switching to %q", dev)
	}

	// 1. If local branch exists, switch directly.
	if _, _, err := shared.RunCommand(ctx, repoRoot, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+dev); err == nil {
		if _, _, swErr := shared.RunCommand(ctx, repoRoot, "git", "switch", dev); swErr != nil {
			return fmt.Errorf("failed to switch to %q: %w", dev, swErr)
		}
		return nil
	}

	// 2. If origin/<dev> exists, create local tracking branch and switch.
	if _, _, err := shared.RunCommand(ctx, repoRoot, "git", "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+dev); err == nil {
		if _, _, swErr := shared.RunCommand(ctx, repoRoot, "git", "switch", "-c", dev, "origin/"+dev); swErr != nil {
			return fmt.Errorf("failed to create and switch to %q from origin/%s: %w", dev, dev, swErr)
		}
		return nil
	}

	return fmt.Errorf("dev branch %q does not exist locally or on origin; create and push origin/%s first", dev, dev)
}

func listRepoWorktrees(ctx context.Context, repoRoot string) []IsolatedWorktree {
	if repoRoot == "" {
		return nil
	}
	out, _, err := shared.RunCommand(ctx, repoRoot, "git", "worktree", "list", "--porcelain")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	normRoot := canonicalPath(repoRoot)

	var result []IsolatedWorktree
	var curPath, curBranch string
	var curLocked bool
	flush := func() {
		if curPath == "" {
			return
		}
		if canonicalPath(curPath) == normRoot {
			return
		}
		result = append(result, IsolatedWorktree{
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
	return result
}

func isAndonManagedWorktree(wt IsolatedWorktree) bool {
	slash := filepath.ToSlash(filepath.Clean(wt.Path))
	if strings.Contains(slash, "/andon-worktrees/") ||
		strings.Contains(slash, "/.gemini/antigravity-cli/worktrees/") ||
		strings.Contains(slash, "/.claude/worktrees/") {
		return true
	}
	if andonWorktreeBaseRe.MatchString(filepath.Base(wt.Path)) {
		return true
	}
	return andonBranchNameRe.MatchString(wt.Branch)
}

// PlanClear inspects all Andon-managed isolated worktrees and unused local task branches
// without modifying disk or git state.
func PlanClear(ctx context.Context, cfg *shared.Config, openPRBranches map[string]bool) ClearPlan {
	var plan ClearPlan
	if cfg == nil || cfg.RepoRoot == "" {
		return plan
	}

	allWTs := listRepoWorktrees(ctx, cfg.RepoRoot)
	wtBranchesKept := make(map[string]bool)
	for _, wt := range allWTs {
		if isAndonManagedWorktree(wt) {
			plan.Worktrees = append(plan.Worktrees, wt)
		} else if wt.Branch != "" {
			wtBranchesKept[wt.Branch] = true
		}
	}

	out, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "branch", "--format=%(refname:short)")
	if err == nil && strings.TrimSpace(out) != "" {
		curBranch := shared.CurrentBranch(ctx, cfg.RepoRoot)
		for _, rawLine := range strings.Split(out, "\n") {
			b := strings.TrimSpace(rawLine)
			if b == "" || b == curBranch || cfg.IsProtectedBranch(b) || wtBranchesKept[b] || openPRBranches[b] {
				continue
			}
			if andonBranchNameRe.MatchString(b) {
				plan.Branches = append(plan.Branches, b)
			}
		}
	}
	return plan
}

// ExecuteClear unlocks and removes the planned isolated worktrees, prunes git worktree metadata,
// and deletes unused local task branches. Never touches main repo uncommitted edits or remote GitHub state.
func ExecuteClear(ctx context.Context, repoRoot string, plan ClearPlan) ClearResult {
	var res ClearResult
	if repoRoot == "" {
		return res
	}
	for _, wt := range plan.Worktrees {
		if wt.Locked {
			_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "unlock", wt.Path)
		}
		if _, _, err := shared.RunCommand(ctx, repoRoot, "git", "worktree", "remove", "--force", wt.Path); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("worktree %s: %v", wt.Path, err))
		} else {
			res.RemovedWorktrees++
		}
	}
	if len(plan.Worktrees) > 0 {
		_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "prune")
	}
	for _, b := range plan.Branches {
		if _, _, err := shared.RunCommand(ctx, repoRoot, "git", "branch", "-D", b); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("branch %s: %v", b, err))
		} else {
			res.RemovedBranches++
		}
	}
	return res
}

// RemoveTaskWorktree removes the Andon-managed isolated worktree for issueNum
// (matching `<tmp>/andon-worktrees/issue-<N>`, basename `issue-<N>`, or checked-out prBranch/task branch),
// including when HEAD is detached after Verify, and prunes git worktree metadata.
func RemoveTaskWorktree(ctx context.Context, repoRoot string, issueNum int, prBranch string) {
	prBranch = strings.TrimSpace(prBranch)
	if repoRoot == "" || (issueNum <= 0 && prBranch == "") {
		return
	}
	var wantNormPath, wantBase, featBranch, fixBranch string
	if issueNum > 0 {
		wantNormPath = canonicalPath(TaskWorktreePath(issueNum))
		wantBase = fmt.Sprintf("issue-%d", issueNum)
		featBranch = fmt.Sprintf("feat/issue-%d", issueNum)
		fixBranch = fmt.Sprintf("fix/issue-%d", issueNum)
	}

	matchedAny := false
	for _, wt := range listRepoWorktrees(ctx, repoRoot) {
		if !isAndonManagedWorktree(wt) {
			continue
		}
		matchPath := wantNormPath != "" && canonicalPath(wt.Path) == wantNormPath
		matchBase := wantBase != "" && filepath.Base(wt.Path) == wantBase
		matchBranch := (prBranch != "" && wt.Branch == prBranch) ||
			(featBranch != "" && wt.Branch == featBranch) ||
			(fixBranch != "" && wt.Branch == fixBranch)
		if !matchPath && !matchBase && !matchBranch {
			continue
		}
		matchedAny = true
		if wt.Locked {
			_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "unlock", wt.Path)
		}
		_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "remove", "--force", wt.Path)
	}
	if matchedAny {
		_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "prune")
	}
}

// RemoveWorktreeForBranch removes any Andon-managed isolated worktree checked out on branch
// so `andon pr close` can delete the local branch cleanly.
func RemoveWorktreeForBranch(ctx context.Context, repoRoot, branch string) {
	if repoRoot == "" || strings.TrimSpace(branch) == "" {
		return
	}
	RemoveTaskWorktree(ctx, repoRoot, 0, branch)
}

func canonicalPath(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		return resolved
	}
	// Resolve the deepest existing ancestor so non-existent paths under symlinked roots
	// (e.g. macOS /var -> /private/var) still match git worktree paths cleanly.
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		if resolved, err := filepath.EvalSymlinks(parent); err == nil && resolved != "" {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved)
		}
		cur = parent
	}
	return clean
}

// InspectIssueWorktreeWIP performs a strictly read-only live inspection of any Andon-managed
// isolated worktree associated with issueNumber (by `<tmp>/andon-worktrees/issue-<N>`, `issue-<N>` basename, or branch match).
// Returns nil when no matching existing worktree is found; never mutates git or filesystem state.
func InspectIssueWorktreeWIP(ctx context.Context, repoRoot string, issueNumber int, prBranch string) *WorktreeWIP {
	if repoRoot == "" || issueNumber <= 0 {
		return nil
	}
	matched, ok := findIssueWorktree(ctx, repoRoot, issueNumber, prBranch)
	if !ok {
		return nil
	}

	statusOut, _, err := shared.RunCommand(ctx, matched.Path, "git", "status", "--porcelain")
	if err != nil {
		return nil
	}
	dirtyFiles := 0
	if strings.TrimSpace(statusOut) != "" {
		for _, line := range strings.Split(strings.ReplaceAll(statusOut, "\r\n", "\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				dirtyFiles++
			}
		}
	}

	effectiveBranch := matched.Branch
	if effectiveBranch == "" {
		effectiveBranch = strings.TrimSpace(prBranch)
	}

	return &WorktreeWIP{
		Path:            matched.Path,
		Branch:          matched.Branch,
		DirtyFiles:      dirtyFiles,
		UnpushedCommits: countUnpushedCommits(ctx, repoRoot, matched.Path, effectiveBranch),
	}
}

func findIssueWorktree(ctx context.Context, repoRoot string, issueNumber int, prBranch string) (IsolatedWorktree, bool) {
	wantNormPath := canonicalPath(TaskWorktreePath(issueNumber))
	taskBase := fmt.Sprintf("issue-%d", issueNumber)
	featBranch := fmt.Sprintf("feat/issue-%d", issueNumber)
	fixBranch := fmt.Sprintf("fix/issue-%d", issueNumber)
	prBranch = strings.TrimSpace(prBranch)

	var baseMatch *IsolatedWorktree
	var branchMatch *IsolatedWorktree
	for _, wt := range listRepoWorktrees(ctx, repoRoot) {
		if !isAndonManagedWorktree(wt) {
			continue
		}
		info, err := os.Stat(wt.Path)
		if err != nil || !info.IsDir() {
			continue
		}
		if canonicalPath(wt.Path) == wantNormPath {
			return wt, true
		}
		if baseMatch == nil && filepath.Base(wt.Path) == taskBase {
			copyWT := wt
			baseMatch = &copyWT
		}
		if branchMatch == nil && ((prBranch != "" && wt.Branch == prBranch) || wt.Branch == featBranch || wt.Branch == fixBranch) {
			copyWT := wt
			branchMatch = &copyWT
		}
	}
	if baseMatch != nil {
		return *baseMatch, true
	}
	if branchMatch != nil {
		return *branchMatch, true
	}
	return IsolatedWorktree{}, false
}

func countUnpushedCommits(ctx context.Context, repoRoot, wtPath, branch string) int {
	if n, ok := revListCount(ctx, wtPath, "@{u}..HEAD"); ok {
		return n
	}
	if branch != "" {
		if n, ok := revListCount(ctx, wtPath, "origin/"+branch+"..HEAD"); ok {
			return n
		}
	}

	for _, ref := range candidateRemoteBaseRefs(ctx, repoRoot, wtPath, branch) {
		if _, _, err := shared.RunCommand(ctx, wtPath, "git", "rev-parse", "--verify", "--quiet", ref); err == nil {
			if n, ok := revListCount(ctx, wtPath, ref+"..HEAD"); ok {
				return n
			}
		}
	}
	return 0
}

func candidateRemoteBaseRefs(ctx context.Context, repoRoot, wtPath, branch string) []string {
	var refs []string
	seen := make(map[string]bool)
	addRef := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		refs = append(refs, ref)
	}

	cfgPath := filepath.Join(repoRoot, "andon.yaml")
	if _, err := os.Stat(cfgPath); err == nil {
		if cfg, loadErr := shared.LoadConfigFromFile(repoRoot, cfgPath); loadErr == nil && cfg != nil {
			if dev := strings.TrimSpace(cfg.Branches.Dev); dev != "" {
				addRef("origin/" + dev)
			}
			if tgt := strings.TrimSpace(cfg.PR.TargetBranch); tgt != "" {
				addRef("origin/" + tgt)
			}
		}
	}
	if originHead, _, err := shared.RunCommand(ctx, wtPath, "git", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		addRef(originHead)
	}
	addRef("origin/dev")
	addRef("origin/main")
	if cur := strings.TrimSpace(shared.CurrentBranch(ctx, repoRoot)); cur != "" && cur != branch {
		addRef("origin/" + cur)
	}
	return refs
}

func revListCount(ctx context.Context, dir, revRange string) (int, bool) {
	out, _, err := shared.RunCommand(ctx, dir, "git", "rev-list", "--count", revRange)
	if err != nil {
		return 0, false
	}
	n, convErr := strconv.Atoi(strings.TrimSpace(out))
	if convErr != nil || n < 0 {
		return 0, false
	}
	return n, true
}
