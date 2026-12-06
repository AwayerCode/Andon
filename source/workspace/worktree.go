package workspace

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

func canonicalPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	normalized := filepath.Clean(filepath.FromSlash(trimmed))
	if resolved, err := filepath.EvalSymlinks(normalized); err == nil {
		return filepath.Clean(resolved)
	}
	return normalized
}

// SamePath reports whether two non-empty paths refer to the same location under the given GOOS.
// On Windows, path separators are normalized and comparison is case-insensitive.
// On other operating systems, cleaned paths are compared with exact case equality.
func SamePath(goos, a, b string) bool {
	return shared.SamePath(goos, a, b)
}

// ParseMainWorktreeRoot extracts the first worktree path from `git worktree list --porcelain` output.
func ParseMainWorktreeRoot(porcelain string) string {
	for _, line := range strings.Split(porcelain, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "worktree ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		}
	}
	return ""
}

// CowCloneArgs returns platform-specific cp arguments for atomic CoW cloning, or an error if unsupported.
func CowCloneArgs(goos, src, tmp string) ([]string, error) {
	return shared.CowCloneArgs(goos, src, tmp)
}

// WorktreeSetupOptions configures `andon worktree setup`.
type WorktreeSetupOptions struct {
	DryRun  bool
	JSONOut bool
	Stdout  io.Writer
	Stderr  io.Writer
}

// SetupWorktree performs parallel atomic CoW cloning of andon.yaml.worktree.cloneDirs
// from the main repository into a child worktree (idempotent no-op in the main repository).
func SetupWorktree(ctx context.Context, dryRun bool) error {
	return SetupWorktreeWithOptions(ctx, WorktreeSetupOptions{DryRun: dryRun})
}

// SetupWorktreeWithOptions performs parallel atomic CoW cloning of andon.yaml.worktree.cloneDirs
// from the main repository into a child worktree using injectable Stdout/Stderr writers.
func SetupWorktreeWithOptions(ctx context.Context, opts WorktreeSetupOptions) error {
	outW := opts.Stdout
	if outW == nil {
		outW = os.Stdout
	}
	errW := opts.Stderr
	if errW == nil {
		errW = os.Stderr
	}

	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}

	porcelain, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return fmt.Errorf("[andon-worktree] %w", err)
	}

	mainRoot := canonicalPath(ParseMainWorktreeRoot(porcelain))
	repoRoot := canonicalPath(cfg.RepoRoot)
	skippedMain := mainRoot == "" || SamePath(runtime.GOOS, mainRoot, repoRoot)

	if skippedMain {
		if opts.DryRun || opts.JSONOut {
			return shared.WriteJSON(outW, map[string]any{
				"dryRun":      opts.DryRun,
				"mainRoot":    mainRoot,
				"repoRoot":    repoRoot,
				"skippedMain": true,
				"planned":     []string{},
				"cloned":      []string{},
				"warnings":    []string{},
			})
		}
		return nil
	}

	planned := shared.PlanCowCloneDirs(mainRoot, repoRoot, cfg.Worktree.CloneDirs)

	if opts.DryRun {
		return shared.WriteJSON(outW, map[string]any{
			"dryRun":      true,
			"mainRoot":    mainRoot,
			"repoRoot":    repoRoot,
			"skippedMain": false,
			"planned":     planned,
		})
	}

	if len(planned) == 0 {
		if opts.JSONOut {
			return shared.WriteJSON(outW, map[string]any{
				"dryRun":      false,
				"mainRoot":    mainRoot,
				"repoRoot":    repoRoot,
				"skippedMain": false,
				"planned":     []string{},
				"cloned":      []string{},
				"warnings":    []string{},
			})
		}
		return nil
	}

	cloned, warnings := shared.CloneDirsAtomicCoW(ctx, mainRoot, repoRoot, planned)
	for _, w := range warnings {
		fmt.Fprintf(errW, "[andon-worktree][warn] %s\n", w)
	}
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"dryRun":      false,
			"mainRoot":    mainRoot,
			"repoRoot":    repoRoot,
			"skippedMain": false,
			"planned":     planned,
			"cloned":      cloned,
			"warnings":    warnings,
		})
	}
	return nil
}
