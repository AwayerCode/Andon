package design

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ValidateDesign validates an architecture YAML file without scanning source files (--design-only).
func ValidateDesign(filePath string) CheckReport {
	displayPath := filePath
	if displayPath == "" {
		displayPath = DefaultArchitectureFile
	}

	data, err := readDesignFileStandalone(displayPath)
	if err != nil {
		r := newCheckReport("design-only", displayPath, nil)
		r.markUncheckable("design.uncheckable", displayPath, err.Error())
		return r
	}

	r := newCheckReport("design-only", filepath.ToSlash(displayPath), data)
	parseDesignBytes(data, &r)
	return r
}

// CheckImplementation validates the architecture YAML file and checks Go source implementation under repoRoot.
func CheckImplementation(repoRoot, filePath string) CheckReport {
	return CheckImplementationWithScanner(repoRoot, filePath, GoScanner{})
}

// CheckImplementationWithScanner validates the architecture YAML file and checks source implementation using scanner.
func CheckImplementationWithScanner(repoRoot, filePath string, scanner SourceScanner) CheckReport {
	if filePath == "" {
		filePath = DefaultArchitectureFile
	}
	if scanner == nil {
		scanner = GoScanner{}
	}

	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		r := newCheckReport("check", filepath.ToSlash(filePath), nil)
		r.markUncheckable("design.uncheckable", repoRoot, err.Error())
		return r
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		r := newCheckReport("check", filepath.ToSlash(filePath), nil)
		r.markUncheckable("design.uncheckable", repoRoot, err.Error())
		return r
	}

	relFile, err := resolveRelativeWithinRoot(absRoot, evalRoot, filePath)
	if err != nil {
		r := newCheckReport("check", filepath.ToSlash(filePath), nil)
		r.markUncheckable("design.uncheckable", filePath, err.Error())
		return r
	}

	data, err := readDesignFileInRoot(evalRoot, relFile)
	if err != nil {
		r := newCheckReport("check", relFile, nil)
		r.markUncheckable("design.uncheckable", relFile, err.Error())
		return r
	}

	r := newCheckReport("check", relFile, data)
	arch := parseDesignBytes(data, &r)
	if arch == nil || len(r.Violations) > 0 {
		return r
	}

	sourceOK, err := checkRequiredPaths(evalRoot, arch, &r)
	if err != nil {
		r.markUncheckable("implementation.uncheckable", relFile, err.Error())
		return r
	}
	if !sourceOK {
		return r
	}

	if err := scanner.Scan(evalRoot, arch, &r); err != nil {
		r.markUncheckable("implementation.uncheckable", relFile, err.Error())
		return r
	}

	return r
}

func resolveRelativeWithinRoot(absRoot, evalRoot, filePath string) (string, error) {
	if !filepath.IsAbs(filePath) {
		rel := filepath.ToSlash(filepath.Clean(filePath))
		if !SafePath(rel) {
			return "", fmt.Errorf("unsafe design file path (escapes repository root): %s", filePath)
		}
		return rel, nil
	}

	cleaned := filepath.Clean(filePath)
	if rel, err := filepath.Rel(absRoot, cleaned); err == nil {
		slashRel := filepath.ToSlash(rel)
		if SafePath(slashRel) {
			return slashRel, nil
		}
	}
	if rel, err := filepath.Rel(evalRoot, cleaned); err == nil {
		slashRel := filepath.ToSlash(rel)
		if SafePath(slashRel) {
			return slashRel, nil
		}
	}
	return "", fmt.Errorf("design file path escapes repository root: %s", filePath)
}

func readDesignFileStandalone(filePath string) ([]byte, error) {
	if !filepath.IsAbs(filePath) {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		evalCwd, err := filepath.EvalSymlinks(cwd)
		if err != nil {
			return nil, err
		}
		rel := filepath.ToSlash(filepath.Clean(filePath))
		if !SafePath(rel) {
			return nil, fmt.Errorf("unsafe design file path: %s", filePath)
		}
		return readDesignFileInRoot(evalCwd, rel)
	}

	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("symlink not supported: %s", filePath)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("design file must be a regular file: %s", filePath)
	}
	return readLimitedFile(filePath)
}

func readDesignFileInRoot(root, rel string) ([]byte, error) {
	info, err := regularPath(root, rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("design file must be a regular file: %s", rel)
	}
	return readLimitedFile(filepath.Join(root, filepath.FromSlash(rel)))
}

func readLimitedFile(absPath string) ([]byte, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, MaxDesignFileBytes+1))
}

// regularPath rejects symlinks in every path component below root.
func regularPath(root, rel string) (fs.FileInfo, error) {
	return regularPathWithDirs(root, rel, nil)
}

func regularPathWithDirs(root, rel string, verifiedDirs map[string]bool) (fs.FileInfo, error) {
	if !SafePath(rel) {
		return nil, fmt.Errorf("unsafe path: %s", rel)
	}
	startIdx := 0
	current := root
	if len(verifiedDirs) > 0 {
		for i := len(rel) - 1; i > 0; i-- {
			if rel[i] == '/' {
				prefix := rel[:i]
				if verifiedDirs[prefix] {
					current = filepath.Join(root, filepath.FromSlash(prefix))
					startIdx = i + 1
					break
				}
			}
		}
	}

	var info fs.FileInfo
	for startIdx < len(rel) {
		slash := strings.IndexByte(rel[startIdx:], '/')
		var endIdx int
		if slash < 0 {
			endIdx = len(rel)
		} else {
			endIdx = startIdx + slash
		}
		part := rel[startIdx:endIdx]
		current = filepath.Join(current, part)
		var err error
		info, err = os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink not supported: %s", current)
		}
		if verifiedDirs != nil && info.IsDir() {
			verifiedDirs[rel[:endIdx]] = true
		}
		startIdx = endIdx + 1
	}
	return info, nil
}

func checkRequiredPaths(root string, arch *Architecture, report *CheckReport) (bool, error) {
	verifiedDirs := make(map[string]bool, len(arch.Modules)+8)
	checkDir := func(rel string) (bool, error) {
		if verifiedDirs[rel] {
			return true, nil
		}
		info, err := regularPathWithDirs(root, rel, verifiedDirs)
		if os.IsNotExist(err) {
			report.addFileViolation("structure.missing", rel, 0, "required directory missing")
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			report.addFileViolation("structure.directory", rel, 0, "expected directory")
			return false, nil
		}
		return true, nil
	}

	sourceOK, err := checkDir(arch.SourceRoot)
	if err != nil || !sourceOK {
		return false, err
	}

	for _, m := range arch.Modules {
		modRel := arch.ModuleRelPath(m)
		if m.Path != "." {
			if _, err := checkDir(modRel); err != nil {
				return false, err
			}
		}
		for _, f := range m.RequiredFiles {
			rel := path.Join(modRel, f)
			info, err := regularPathWithDirs(root, rel, verifiedDirs)
			if os.IsNotExist(err) {
				report.addFileViolation("structure.missing", rel, 0, "required file missing")
				continue
			}
			if err != nil {
				return false, err
			}
			if !info.Mode().IsRegular() {
				report.addFileViolation("structure.file", rel, 0, "expected regular file")
			}
		}
	}
	return true, nil
}

// FormatText formats the CheckReport as plain text without ANSI escapes.
func (r CheckReport) FormatText() string {
	return r.FormatTextWithColor(false)
}

// FormatTextWithColor formats the CheckReport for human readers, optionally using semantic ANSI colors.
func (r CheckReport) FormatTextWithColor(useColor bool) string {
	var b strings.Builder
	badge := func(status string) string {
		switch status {
		case "passed":
			if useColor {
				return "\033[32m[PASS]\033[0m"
			}
			return "[PASS]"
		case "uncheckable":
			if useColor {
				return "\033[33m[UNCHECKABLE]\033[0m"
			}
			return "[UNCHECKABLE]"
		default:
			if useColor {
				return "\033[31m[FAIL]\033[0m"
			}
			return "[FAIL]"
		}
	}

	fmt.Fprintf(&b, "%s Andon Design Check · %s (%s)\n", badge(r.Status), r.DesignFile, r.Mode)
	if r.DesignSHA256 != "" {
		fmt.Fprintf(&b, "Design SHA256: %s\n", r.DesignSHA256)
	}
	fmt.Fprintf(&b, "Declared edges: %d | Observed edges: %d | Violations: %d\n",
		len(r.DeclaredEdges), len(r.ObservedEdges), len(r.Violations))

	for _, v := range r.Violations {
		loc := v.Location
		if loc == "" && v.File != "" {
			if v.Line > 0 {
				loc = fmt.Sprintf("%s:%d", v.File, v.Line)
			} else {
				loc = v.File
			}
		}
		if loc != "" {
			fmt.Fprintf(&b, "  - [%s] %s: %s\n", v.Rule, loc, v.Message)
		} else {
			fmt.Fprintf(&b, "  - [%s] %s\n", v.Rule, v.Message)
		}
	}
	return b.String()
}
