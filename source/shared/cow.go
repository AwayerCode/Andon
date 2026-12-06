package shared

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func canonicalCowPath(p string) string {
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

func randomCowHex(nBytes int) string {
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

// PlanCowCloneDirs determines which relative cloneDirs from mainRoot can be atomically
// CoW-cloned into targetRoot (source exists, target parent dir exists, target does not exist).
func PlanCowCloneDirs(mainRoot, targetRoot string, cloneDirs []string) []string {
	if len(cloneDirs) == 0 {
		return []string{}
	}
	mainClean := canonicalCowPath(mainRoot)
	targetClean := canonicalCowPath(targetRoot)
	if mainClean == "" || targetClean == "" || SamePath(runtime.GOOS, mainClean, targetClean) {
		return []string{}
	}

	planned := make([]string, 0, len(cloneDirs))
	for _, rel := range cloneDirs {
		relOS := filepath.FromSlash(rel)
		src := filepath.Join(mainRoot, relOS)
		dst := filepath.Join(targetRoot, relOS)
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
	return planned
}

// CloneDirsAtomicCoW clones planned relative directories from mainRoot into targetRoot in parallel
// using OS-level CoW (`cp -Rc` / `cp -a --reflink=always`) via temporary staging directories and atomic rename.
// Never falls back to full file copy or symlinks when CoW fails or is unsupported.
func CloneDirsAtomicCoW(ctx context.Context, mainRoot, targetRoot string, planned []string) (cloned []string, warnings []string) {
	if len(planned) == 0 {
		return []string{}, []string{}
	}

	type cloneResult struct {
		rel     string
		warning string
	}
	results := RunWithConcurrency(planned, len(planned), func(rel string) cloneResult {
		relOS := filepath.FromSlash(rel)
		src := filepath.Join(mainRoot, relOS)
		dst := filepath.Join(targetRoot, relOS)
		dstParent := filepath.Dir(dst)
		tmp := filepath.Join(dstParent, fmt.Sprintf(".%s.andon-tmp.%d.%s", filepath.Base(dst), os.Getpid(), randomCowHex(6)))

		_ = os.RemoveAll(tmp)
		cpArgs, err := CowCloneArgs(runtime.GOOS, src, tmp)
		if err != nil {
			return cloneResult{
				rel:     rel,
				warning: fmt.Sprintf("CoW clone of %s failed; skipped (will not fall back to full copy or symlink to preserve workspace isolation): %v", rel, err),
			}
		}
		if _, _, err := RunCommand(ctx, targetRoot, "cp", cpArgs...); err != nil {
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

	cloned = make([]string, 0, len(results))
	warnings = make([]string, 0)
	for _, r := range results {
		if r.warning != "" {
			warnings = append(warnings, r.warning)
		} else {
			cloned = append(cloned, r.rel)
		}
	}
	return cloned, warnings
}

// SetupWorktreeCloneDirs plans and executes parallel atomic CoW cloning for cloneDirs
// from mainRoot into targetRoot in-process without spawning a child CLI process.
func SetupWorktreeCloneDirs(ctx context.Context, mainRoot, targetRoot string, cloneDirs []string) (planned, cloned, warnings []string) {
	planned = PlanCowCloneDirs(mainRoot, targetRoot, cloneDirs)
	if len(planned) == 0 {
		return planned, []string{}, []string{}
	}
	cloned, warnings = CloneDirsAtomicCoW(ctx, mainRoot, targetRoot, planned)
	return planned, cloned, warnings
}
