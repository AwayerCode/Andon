package worktree

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/shared"
)

func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worktree",
		Short: "Git worktree utilities (atomic CoW dependency setup)",
	}
	cmd.AddCommand(newSetupCmd())
	return cmd
}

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

func newSetupCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Parallel atomic CoW clone of andon.yaml.worktree.cloneDirs in a child worktree (no-op in main repo)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			porcelain, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "list", "--porcelain")
			if err != nil {
				return fmt.Errorf("[andon-worktree] %w", err)
			}

			mainRoot := canonicalPath(ParseMainWorktreeRoot(porcelain))
			repoRoot := canonicalPath(cfg.RepoRoot)
			skippedMain := mainRoot == "" || SamePath(runtime.GOOS, mainRoot, repoRoot)

			if skippedMain {
				if dryRun {
					return shared.PrintJSON(map[string]any{
						"dryRun":      true,
						"mainRoot":    mainRoot,
						"repoRoot":    repoRoot,
						"skippedMain": true,
						"planned":     []string{},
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

			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun":      true,
					"mainRoot":    mainRoot,
					"repoRoot":    repoRoot,
					"skippedMain": false,
					"planned":     planned,
				})
			}

			if len(planned) == 0 {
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

			for _, r := range results {
				if r.warning != "" {
					fmt.Fprintf(os.Stderr, "[andon-worktree][warn] %s\n", r.warning)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview the CoW clone plan without modifying files")
	return cmd
}
