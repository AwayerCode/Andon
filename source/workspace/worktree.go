package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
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

func normalizeWindowsPath(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if s == "" {
		return ""
	}
	unc := strings.HasPrefix(s, "//")
	cleaned := path.Clean(s)
	if unc && !strings.HasPrefix(cleaned, "//") {
		cleaned = "/" + cleaned
	}
	return cleaned
}

// SamePath reports whether two non-empty paths refer to the same location under the given GOOS.
// On Windows, path separators are normalized and comparison is case-insensitive.
// On other operating systems, cleaned paths are compared with exact case equality.
func SamePath(goos, a, b string) bool {
	if goos == "windows" {
		na := normalizeWindowsPath(a)
		nb := normalizeWindowsPath(b)
		if na == "" || nb == "" {
			return false
		}
		return strings.EqualFold(na, nb)
	}
	na := strings.TrimSpace(a)
	nb := strings.TrimSpace(b)
	if na == "" || nb == "" {
		return false
	}
	return path.Clean(na) == path.Clean(nb)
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

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "000000"
	}
	return hex.EncodeToString(b)
}

// CowCloneArgs returns platform-specific cp arguments for atomic CoW cloning, or an error if unsupported.
func CowCloneArgs(goos, src, tmp string) ([]string, error) {
	switch goos {
	case "darwin":
		return []string{"-Rc", src, tmp}, nil
	case "linux":
		return []string{"-a", "--reflink=always", src, tmp}, nil
	default:
		return nil, fmt.Errorf("atomic CoW cloning is not supported on OS %s", goos)
	}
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

	planned := make([]string, 0, len(cfg.Worktree.CloneDirs))
	for _, rel := range cfg.Worktree.CloneDirs {
		relOS := filepath.FromSlash(rel)
		src := filepath.Join(mainRoot, relOS)
		dst := filepath.Join(repoRoot, relOS)
		dstParent := filepath.Dir(dst)

		if _, err := os.Stat(src); err != nil {
			continue
		}
		parentInfo, err := os.Stat(dstParent)
		if err != nil || !parentInfo.IsDir() {
			continue
		}
		if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		planned = append(planned, rel)
	}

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

	type cloneResult struct {
		rel     string
		warning string
	}
	results := shared.RunWithConcurrency(planned, len(planned), func(rel string) cloneResult {
		relOS := filepath.FromSlash(rel)
		src := filepath.Join(mainRoot, relOS)
		dst := filepath.Join(repoRoot, relOS)
		dstParent := filepath.Dir(dst)
		tmp := filepath.Join(dstParent, fmt.Sprintf(".%s.andon-tmp.%d.%s", filepath.Base(dst), os.Getpid(), randomHex(6)))

		_ = os.RemoveAll(tmp)
		cpArgs, err := CowCloneArgs(runtime.GOOS, src, tmp)
		if err != nil {
			return cloneResult{
				rel:     rel,
				warning: fmt.Sprintf("CoW clone of %s failed; skipped (will not fall back to full copy or symlink to preserve workspace isolation): %v", rel, err),
			}
		}
		if _, _, err := shared.RunCommand(ctx, repoRoot, "cp", cpArgs...); err != nil {
			_ = os.RemoveAll(tmp)
			return cloneResult{
				rel:     rel,
				warning: fmt.Sprintf("CoW clone of %s failed; skipped (will not fall back to full copy or symlink to preserve workspace isolation): %v", rel, err),
			}
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.RemoveAll(tmp)
			return cloneResult{
				rel:     rel,
				warning: fmt.Sprintf("atomic rename after CoW clone of %s failed; temporary directory cleaned up: %v", rel, err),
			}
		}
		return cloneResult{rel: rel}
	})

	cloned := make([]string, 0, len(results))
	warnings := make([]string, 0)
	for _, r := range results {
		if r.warning != "" {
			warnings = append(warnings, r.warning)
			fmt.Fprintf(errW, "[andon-worktree][warn] %s\n", r.warning)
		} else {
			cloned = append(cloned, r.rel)
		}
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
