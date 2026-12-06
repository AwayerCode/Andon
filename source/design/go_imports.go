package design

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// SourceScanner inspects source files under source_root and checks cross-module imports.
// Additional language adapters (e.g. TypeScript/C++) can implement this interface later.
type SourceScanner interface {
	Language() string
	Scan(repoRoot string, arch *Architecture, report *CheckReport) error
}

// GoScanner parses go.mod and Go AST imports across managed modules.
type GoScanner struct{}

// Language returns "go".
func (GoScanner) Language() string { return "go" }

type goImport struct {
	Target string
	Line   int
}

type goModInfo struct {
	Module     string
	HasReplace bool
}

type goEnvironment struct {
	RepoRoot       string
	ModuleRoot     string
	Module         string
	HasRootPackage bool
}

var errNoGoModule = errors.New("no Go module found")

// Scan verifies Go module metadata, source ownership under source_root, AST imports, and import cycles.
func (GoScanner) Scan(repoRoot string, arch *Architecture, report *CheckReport) error {
	env, err := loadGoEnvironment(repoRoot, arch)
	if err != nil {
		return err
	}

	observed := map[string][]string{}
	filesCount := 0
	goFilesCount := 0

	sourceAbs := filepath.Join(repoRoot, filepath.FromSlash(arch.SourceRoot))
	err = filepath.WalkDir(sourceAbs, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, relErr := filepath.Rel(repoRoot, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)

		if entry.Name() == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink not supported under source_root: %s", rel)
		}
		if entry.IsDir() {
			if entry.Name() == "vendor" {
				return fmt.Errorf("vendor directories inside source_root are unsupported: %s", rel)
			}
			if rel == arch.SourceRoot {
				return nil
			}
			if arch.OwnerDir(rel) == nil && !arch.IsModuleAncestorDir(rel) {
				report.addFileViolation("structure.unowned", rel, 0, "undeclared directory outside managed modules")
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular file under source_root: %s", rel)
		}
		if entry.Name() == "go.mod" || entry.Name() == "go.work" {
			return fmt.Errorf("nested Go modules/workspaces inside source_root are unsupported: %s", rel)
		}

		filesCount++
		owner := arch.OwnerFile(rel)
		if owner == nil {
			report.addFileViolation("structure.unowned", rel, 0, "stray file has no owning module")
			return nil
		}
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}

		goFilesCount++
		imports, parseErr := readGoImports(p)
		if parseErr != nil {
			return fmt.Errorf("parse Go imports in %s: %w", rel, parseErr)
		}
		return checkGoFileImports(arch, env, owner, rel, imports, observed, report)
	})
	if err != nil {
		return err
	}

	detectCycles(observed, "observed module", report)
	report.Coverage = append(report.Coverage,
		fmt.Sprintf("%d regular files inspected; %d Go files parsed (including tests, generated files, and all build tags)", filesCount, goFilesCount),
		"go.mod module path resolved without executing project code; external third-party/stdlib imports excluded",
	)
	report.Unverified = append(report.Unverified,
		"No compiler/type resolution or build execution; build-tag alternatives are conservatively combined; external dependency internals are not inspected.",
	)
	return nil
}

func checkGoFileImports(arch *Architecture, env *goEnvironment, owner *Module, rel string, imports []goImport, observed map[string][]string, report *CheckReport) error {
	for _, imp := range imports {
		target := imp.Target
		if target != env.Module && !strings.HasPrefix(target, env.Module+"/") {
			continue
		}

		modLocal := strings.TrimPrefix(strings.TrimPrefix(target, env.Module), "/")
		localAbs := filepath.Join(env.ModuleRoot, filepath.FromSlash(modLocal))
		localRel, err := filepath.Rel(env.RepoRoot, localAbs)
		if err != nil {
			return err
		}
		local := filepath.ToSlash(localRel)

		if local == ".." || strings.HasPrefix(local, "../") {
			report.addFileViolation("dependency.cross-scope", rel, imp.Line, "import leaves repository scope: "+target)
			continue
		}

		// Allow importing the Go module root package outside source_root (e.g. root embed.go)
		// only when it exists and contains zero imports back into source_root.
		if local == "." && arch.SourceRoot != "." && env.HasRootPackage {
			continue
		}

		to := arch.OwnerPackage(local)
		if to == nil {
			report.addFileViolation("dependency.unowned", rel, imp.Line, "local import outside managed modules: "+target)
			continue
		}

		info, err := regularPath(env.RepoRoot, local)
		if err != nil {
			if os.IsNotExist(err) {
				report.addFileViolation("dependency.missing", rel, imp.Line, "local import directory missing: "+target)
				continue
			}
			return err
		}
		if !info.IsDir() {
			report.addFileViolation("dependency.missing", rel, imp.Line, "local import target is not a directory: "+target)
			continue
		}

		if to.ID == owner.ID {
			continue
		}
		checkObservedEdge(arch, owner, to, rel, imp.Line, observed, report)
	}
	return nil
}

func readGoImports(file string) ([]goImport, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	imports := make([]goImport, 0, len(parsed.Imports))
	for _, imp := range parsed.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		imports = append(imports, goImport{
			Target: target,
			Line:   fset.Position(imp.Pos()).Line,
		})
	}
	return imports, nil
}

func loadGoEnvironment(repoRoot string, arch *Architecture) (*goEnvironment, error) {
	if err := checkGoWorkspace(repoRoot); err != nil {
		return nil, err
	}

	moduleRoot, err := findGoModuleRoot(repoRoot)
	if err != nil {
		return nil, err
	}

	info, err := regularPath(moduleRoot, "go.mod")
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("go.mod must be a regular file")
	}

	data, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		return nil, fmt.Errorf("read go.mod: %w", err)
	}
	modInfo, err := parseGoMod(data)
	if err != nil {
		return nil, fmt.Errorf("parse go.mod: %w", err)
	}
	if modInfo.HasReplace {
		return nil, fmt.Errorf("go.mod replace directives are not supported")
	}

	for p := path.Dir(arch.SourceRoot); p != "."; p = path.Dir(p) {
		if _, err := os.Lstat(filepath.Join(repoRoot, filepath.FromSlash(p), "go.mod")); err == nil {
			return nil, fmt.Errorf("nested Go module above source_root: %s", p)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}

	hasRootPkg := false
	if arch.SourceRoot != "." && moduleRoot == repoRoot {
		entries, err := os.ReadDir(moduleRoot)
		if err != nil {
			return nil, err
		}
		sourcePrefix := modInfo.Module + "/" + arch.SourceRoot
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("symlink not supported at repository root: %s", entry.Name())
			}
			hasRootPkg = true
			imports, err := readGoImports(filepath.Join(moduleRoot, entry.Name()))
			if err != nil {
				return nil, fmt.Errorf("parse root Go file %s: %w", entry.Name(), err)
			}
			for _, imp := range imports {
				if imp.Target == sourcePrefix || strings.HasPrefix(imp.Target, sourcePrefix+"/") {
					return nil, fmt.Errorf("root Go file %s imports managed source_root package %s (outside architecture boundary)", entry.Name(), imp.Target)
				}
			}
		}
	}

	return &goEnvironment{
		RepoRoot:       repoRoot,
		ModuleRoot:     moduleRoot,
		Module:         modInfo.Module,
		HasRootPackage: hasRootPkg,
	}, nil
}

func checkGoWorkspace(repoRoot string) error {
	switch setting := os.Getenv("GOWORK"); setting {
	case "off":
		return nil
	case "", "auto":
		for p := repoRoot; ; p = filepath.Dir(p) {
			if _, err := os.Lstat(filepath.Join(p, "go.work")); err == nil {
				return fmt.Errorf("Go workspaces (go.work) are not supported: %s", p)
			} else if !os.IsNotExist(err) {
				return err
			}
			parent := filepath.Dir(p)
			if parent == p {
				return nil
			}
		}
	default:
		if !filepath.IsAbs(setting) {
			return fmt.Errorf("GOWORK must be off, auto, or an absolute path: %s", setting)
		}
		return fmt.Errorf("explicit GOWORK is not supported: %s", setting)
	}
}

func findGoModuleRoot(startDir string) (string, error) {
	for p := startDir; ; p = filepath.Dir(p) {
		info, err := os.Lstat(filepath.Join(p, "go.mod"))
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("go.mod symlink not supported: %s", p)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("go.mod must be a regular file: %s", p)
			}
			return p, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		if _, gitErr := os.Lstat(filepath.Join(p, ".git")); gitErr == nil {
			return "", fmt.Errorf("%w within repository for %s", errNoGoModule, startDir)
		} else if !os.IsNotExist(gitErr) {
			return "", gitErr
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", fmt.Errorf("%w in ancestors for %s", errNoGoModule, startDir)
		}
	}
}

// parseGoMod parses module, replace, and basic directive syntax from go.mod using only the Go standard library.
func parseGoMod(data []byte) (*goModInfo, error) {
	lines, err := tokenizeGoModLines(string(data))
	if err != nil {
		return nil, err
	}

	var info goModInfo
	moduleCount := 0
	inBlock := ""

	for _, tokens := range lines {
		if len(tokens) == 0 {
			continue
		}
		if inBlock != "" {
			if len(tokens) == 1 && tokens[0] == ")" {
				inBlock = ""
				continue
			}
			if err := handleGoModBlockLine(inBlock, tokens, &info, &moduleCount); err != nil {
				return nil, err
			}
			continue
		}

		verb := tokens[0]
		if len(tokens) == 2 && tokens[1] == "(" {
			switch verb {
			case "module", "require", "replace", "exclude", "retract":
				if verb == "replace" {
					info.HasReplace = true
				}
				inBlock = verb
				continue
			default:
				return nil, fmt.Errorf("unknown go.mod block directive %q", verb)
			}
		}

		switch verb {
		case "module":
			if len(tokens) != 2 {
				return nil, fmt.Errorf("invalid module directive")
			}
			moduleCount++
			if moduleCount > 1 {
				return nil, fmt.Errorf("duplicate module directive")
			}
			info.Module = tokens[1]
		case "replace":
			info.HasReplace = true
		case "require":
			if len(tokens) < 3 {
				return nil, fmt.Errorf("invalid require directive")
			}
		case "go", "toolchain":
			if len(tokens) != 2 {
				return nil, fmt.Errorf("invalid %s directive", verb)
			}
		case "exclude", "retract":
			if len(tokens) < 2 {
				return nil, fmt.Errorf("invalid %s directive", verb)
			}
		default:
			return nil, fmt.Errorf("unknown go.mod directive %q", verb)
		}
	}

	if inBlock != "" {
		return nil, fmt.Errorf("unclosed %s block", inBlock)
	}
	if info.Module == "" {
		return nil, fmt.Errorf("go.mod requires a module directive")
	}
	return &info, nil
}

func handleGoModBlockLine(block string, tokens []string, info *goModInfo, moduleCount *int) error {
	switch block {
	case "module":
		if len(tokens) != 1 {
			return fmt.Errorf("invalid module directive in block")
		}
		*moduleCount++
		if *moduleCount > 1 {
			return fmt.Errorf("duplicate module directive")
		}
		info.Module = tokens[0]
	case "require":
		if len(tokens) < 2 {
			return fmt.Errorf("invalid require entry %q", strings.Join(tokens, " "))
		}
	case "replace":
		info.HasReplace = true
	case "exclude", "retract":
		if len(tokens) < 1 {
			return fmt.Errorf("invalid %s entry", block)
		}
	}
	return nil
}

func tokenizeGoModLines(src string) ([][]string, error) {
	rawLines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	out := make([][]string, 0, len(rawLines))
	for lineIdx, raw := range rawLines {
		tokens, err := tokenizeGoModLine(raw)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineIdx+1, err)
		}
		if len(tokens) > 0 {
			out = append(out, tokens)
		}
	}
	return out, nil
}

func tokenizeGoModLine(line string) ([]string, error) {
	var tokens []string
	i := 0
	for i < len(line) {
		c := line[i]
		if c == ' ' || c == '\t' {
			i++
			continue
		}
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if c == '(' || c == ')' {
			tokens = append(tokens, string(c))
			i++
			continue
		}
		if c == '"' {
			j := i + 1
			escaped := false
			for j < len(line) {
				if escaped {
					escaped = false
					j++
					continue
				}
				if line[j] == '\\' {
					escaped = true
					j++
					continue
				}
				if line[j] == '"' {
					break
				}
				j++
			}
			if j >= len(line) {
				return nil, fmt.Errorf("unterminated quoted string")
			}
			unquoted, err := strconv.Unquote(line[i : j+1])
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, unquoted)
			i = j + 1
			continue
		}
		if c == '`' {
			j := strings.IndexByte(line[i+1:], '`')
			if j < 0 {
				return nil, fmt.Errorf("unterminated raw string")
			}
			tokens = append(tokens, line[i+1:i+1+j])
			i = i + 1 + j + 1
			continue
		}
		j := i
		for j < len(line) {
			ch := line[j]
			if ch == ' ' || ch == '\t' || ch == '(' || ch == ')' || ch == '"' || ch == '`' {
				break
			}
			if ch == '/' && j+1 < len(line) && line[j+1] == '/' {
				break
			}
			j++
		}
		tokens = append(tokens, line[i:j])
		i = j
	}
	return tokens, nil
}
