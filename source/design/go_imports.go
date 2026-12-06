package design

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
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

type goFileTask struct {
	absPath string
	relPath string
	owner   *Module
}

type goFileResult struct {
	imports []goImport
	err     error
}

type unownedViolation struct {
	beforeGoFile int
	rel          string
	msg          string
}

type targetResolution struct {
	skipRoot bool
	to       *Module
	failRule string
	failMsg  string
	err      error
}

// Scan verifies Go module metadata, source ownership under source_root, AST imports, and import cycles.
func (GoScanner) Scan(repoRoot string, arch *Architecture, report *CheckReport) error {
	idx := arch.ensureIndex()

	env, err := loadGoEnvironment(repoRoot, arch)
	if err != nil {
		return err
	}

	verifiedDirs := make(map[string]bool, len(arch.Modules)+16)
	if arch.SourceRoot != "." {
		if _, err := regularPathWithDirs(repoRoot, arch.SourceRoot, verifiedDirs); err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	var goFiles []goFileTask
	var unowned []unownedViolation
	filesCount := 0

	sourceAbs := filepath.Join(repoRoot, filepath.FromSlash(arch.SourceRoot))
	sourceAbsPrefix := sourceAbs + string(filepath.Separator)
	err = filepath.WalkDir(sourceAbs, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		var rel string
		switch {
		case p == sourceAbs:
			rel = arch.SourceRoot
		case arch.SourceRoot == "." && strings.HasPrefix(p, sourceAbsPrefix):
			rel = filepath.ToSlash(p[len(sourceAbsPrefix):])
		case strings.HasPrefix(p, sourceAbsPrefix):
			rel = arch.SourceRoot + "/" + filepath.ToSlash(p[len(sourceAbsPrefix):])
		default:
			r, relErr := filepath.Rel(repoRoot, p)
			if relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(r)
		}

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
			verifiedDirs[rel] = true
			if rel == arch.SourceRoot {
				return nil
			}
			if idx.ownerDir(arch, rel) == nil && !idx.isModuleAncestorDir(rel) {
				unowned = append(unowned, unownedViolation{
					beforeGoFile: len(goFiles),
					rel:          rel,
					msg:          "undeclared directory outside managed modules",
				})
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
		owner := idx.ownerFile(arch, rel)
		if owner == nil {
			unowned = append(unowned, unownedViolation{
				beforeGoFile: len(goFiles),
				rel:          rel,
				msg:          "stray file has no owning module",
			})
			return nil
		}
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}

		goFiles = append(goFiles, goFileTask{
			absPath: p,
			relPath: rel,
			owner:   owner,
		})
		return nil
	})
	if err != nil {
		return err
	}

	goFilesCount := len(goFiles)
	results := make([]goFileResult, goFilesCount)
	if goFilesCount > 0 {
		workers := min(max(runtime.GOMAXPROCS(0), 1), goFilesCount)
		if workers == 1 {
			buf := make([]byte, 0, 32*1024)
			for i, gf := range goFiles {
				var imports []goImport
				var parseErr error
				imports, buf, parseErr = readGoImportsWithBuf(gf.absPath, buf)
				results[i] = goFileResult{imports: imports, err: parseErr}
			}
		} else {
			var next atomic.Int64
			var wg sync.WaitGroup
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func() {
					defer wg.Done()
					buf := make([]byte, 0, 32*1024)
					for {
						i := int(next.Add(1) - 1)
						if i >= goFilesCount {
							return
						}
						var imports []goImport
						var parseErr error
						imports, buf, parseErr = readGoImportsWithBuf(goFiles[i].absPath, buf)
						results[i] = goFileResult{imports: imports, err: parseErr}
					}
				}()
			}
			wg.Wait()
		}
	}

	observed := make(map[string][]string)
	observedSeen := make(map[string]map[string]struct{})
	targetCache := make(map[string]targetResolution, len(arch.Modules))
	uIdx := 0

	for i, gf := range goFiles {
		for uIdx < len(unowned) && unowned[uIdx].beforeGoFile == i {
			u := unowned[uIdx]
			report.addFileViolation("structure.unowned", u.rel, 0, u.msg)
			uIdx++
		}
		res := results[i]
		if res.err != nil {
			return fmt.Errorf("parse Go imports in %s: %w", gf.relPath, res.err)
		}
		if err := checkGoFileImports(arch, idx, env, gf.owner, gf.relPath, res.imports, observed, observedSeen, verifiedDirs, targetCache, report); err != nil {
			return err
		}
	}
	for uIdx < len(unowned) {
		u := unowned[uIdx]
		report.addFileViolation("structure.unowned", u.rel, 0, u.msg)
		uIdx++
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

func resolveImportTarget(arch *Architecture, idx *archIndex, env *goEnvironment, target string, verifiedDirs map[string]bool, cache map[string]targetResolution) targetResolution {
	if res, ok := cache[target]; ok {
		return res
	}

	modLocal := strings.TrimPrefix(strings.TrimPrefix(target, env.Module), "/")
	localAbs := filepath.Join(env.ModuleRoot, filepath.FromSlash(modLocal))
	localRel, err := filepath.Rel(env.RepoRoot, localAbs)
	if err != nil {
		res := targetResolution{err: err}
		cache[target] = res
		return res
	}
	local := filepath.ToSlash(localRel)

	if local == ".." || strings.HasPrefix(local, "../") {
		res := targetResolution{
			failRule: "dependency.cross-scope",
			failMsg:  "import leaves repository scope: " + target,
		}
		cache[target] = res
		return res
	}

	// Allow importing the Go module root package outside source_root (e.g. root embed.go)
	// only when it exists and contains zero imports back into source_root.
	if local == "." && arch.SourceRoot != "." && env.HasRootPackage {
		res := targetResolution{skipRoot: true}
		cache[target] = res
		return res
	}

	to := idx.ownerPackage(arch, local)
	if to == nil {
		res := targetResolution{
			failRule: "dependency.unowned",
			failMsg:  "local import outside managed modules: " + target,
		}
		cache[target] = res
		return res
	}

	if !verifiedDirs[local] {
		info, err := regularPathWithDirs(env.RepoRoot, local, verifiedDirs)
		if err != nil {
			if os.IsNotExist(err) {
				res := targetResolution{
					failRule: "dependency.missing",
					failMsg:  "local import directory missing: " + target,
				}
				cache[target] = res
				return res
			}
			res := targetResolution{err: err}
			cache[target] = res
			return res
		}
		if !info.IsDir() {
			res := targetResolution{
				failRule: "dependency.missing",
				failMsg:  "local import target is not a directory: " + target,
			}
			cache[target] = res
			return res
		}
	}

	res := targetResolution{to: to}
	cache[target] = res
	return res
}

func checkGoFileImports(arch *Architecture, idx *archIndex, env *goEnvironment, owner *Module, rel string, imports []goImport, observed map[string][]string, observedSeen map[string]map[string]struct{}, verifiedDirs map[string]bool, targetCache map[string]targetResolution, report *CheckReport) error {
	for _, imp := range imports {
		target := imp.Target
		if target != env.Module && !strings.HasPrefix(target, env.Module+"/") {
			continue
		}

		res := resolveImportTarget(arch, idx, env, target, verifiedDirs, targetCache)
		if res.err != nil {
			return res.err
		}
		if res.skipRoot {
			continue
		}
		if res.failRule != "" {
			report.addFileViolation(res.failRule, rel, imp.Line, res.failMsg)
			continue
		}
		if res.to.ID == owner.ID {
			continue
		}
		checkObservedEdge(idx, owner, res.to, rel, imp.Line, observed, observedSeen, report)
	}
	return nil
}

func readGoImports(file string) ([]goImport, error) {
	imports, _, err := readGoImportsWithBuf(file, nil)
	return imports, err
}

func readGoImportsWithBuf(file string, buf []byte) ([]goImport, []byte, error) {
	data, err := readFileWithBuf(file, buf)
	if err != nil {
		return nil, data, err
	}
	if imports, ok := fastScanGoImports(data); ok {
		return imports, data, nil
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, data, parser.ImportsOnly)
	if err != nil {
		return nil, data, err
	}
	imports := make([]goImport, 0, len(parsed.Imports))
	for _, imp := range parsed.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, data, err
		}
		imports = append(imports, goImport{
			Target: target,
			Line:   fset.Position(imp.Pos()).Line,
		})
	}
	return imports, data, nil
}

// fastScanGoImports extracts Go import paths and 1-based line numbers for common
// ASCII package/import headers without allocating an AST or token.FileSet.
// Any non-trivial syntax, directive, or error returns ok=false so the caller
// falls back to go/parser.ParseFile(..., parser.ImportsOnly).
func fastScanGoImports(data []byte) ([]goImport, bool) {
	n := len(data)
	i := 0
	line := 1

	validCommentUTF8 := func(c []byte) bool {
		for k := 0; k < len(c); {
			if c[k] < utf8.RuneSelf {
				k++
				continue
			}
			r, w := utf8.DecodeRune(c[k:])
			if (r == utf8.RuneError && w == 1) || r == 0xFEFF {
				return false
			}
			k += w
		}
		return true
	}

	skipWSComments := func() bool {
		for i < n {
			c := data[i]
			switch c {
			case ' ', '\t', '\r':
				i++
			case '\n':
				line++
				i++
			case '/':
				if i+1 >= n {
					return false
				}
				if data[i+1] == '/' {
					if i+6 <= n && string(data[i:i+6]) == "//line" {
						return false
					}
					i += 2
					start := i
					nonASCII := false
					for i < n && data[i] != '\n' {
						if data[i] == 0 {
							return false
						}
						if data[i] >= utf8.RuneSelf {
							nonASCII = true
						}
						i++
					}
					if nonASCII && !validCommentUTF8(data[start:i]) {
						return false
					}
				} else if data[i+1] == '*' {
					if i+6 <= n && string(data[i:i+6]) == "/*line" {
						return false
					}
					i += 2
					start := i
					closed := false
					nonASCII := false
					for i+1 < n {
						if data[i] == 0 {
							return false
						}
						if data[i] >= utf8.RuneSelf {
							nonASCII = true
						}
						if data[i] == '\n' {
							line++
						} else if data[i] == '*' && data[i+1] == '/' {
							if nonASCII && !validCommentUTF8(data[start:i]) {
								return false
							}
							i += 2
							closed = true
							break
						}
						i++
					}
					if !closed {
						return false
					}
				} else {
					return true
				}
			default:
				return true
			}
		}
		return true
	}

	isIdentStart := func(c byte) bool {
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
	}
	isIdentCont := func(c byte) bool {
		return isIdentStart(c) || (c >= '0' && c <= '9')
	}
	scanIdent := func() (int, int, bool) {
		if i >= n || !isIdentStart(data[i]) {
			return 0, 0, false
		}
		start := i
		i++
		for i < n && isIdentCont(data[i]) {
			i++
		}
		// Fallback on NUL or non-ASCII UTF-8 immediately following an identifier.
		if i < n && (data[i] == 0 || data[i] >= utf8.RuneSelf) {
			return 0, 0, false
		}
		return start, i, true
	}
	scanQuoted := func() (string, bool) {
		if i >= n || data[i] != '"' {
			return "", false
		}
		i++
		start := i
		for i < n {
			c := data[i]
			if c == '"' {
				s := string(data[start:i])
				i++
				return s, true
			}
			if c == '\\' || c == '\n' || c < 0x20 || c >= 0x80 {
				return "", false
			}
			i++
		}
		return "", false
	}
	scanImportSpec := func() (goImport, bool) {
		specLine := line
		if i >= n {
			return goImport{}, false
		}
		if data[i] == '.' {
			i++
			if !skipWSComments() || line != specLine {
				return goImport{}, false
			}
		} else if data[i] != '"' {
			as, ae, ok := scanIdent()
			if !ok || token.IsKeyword(string(data[as:ae])) {
				return goImport{}, false
			}
			if !skipWSComments() || line != specLine {
				return goImport{}, false
			}
		}
		target, ok := scanQuoted()
		if !ok {
			return goImport{}, false
		}
		return goImport{Target: target, Line: specLine}, true
	}

	if !skipWSComments() {
		return nil, false
	}
	s, e, ok := scanIdent()
	if !ok || string(data[s:e]) != "package" {
		return nil, false
	}
	if !skipWSComments() {
		return nil, false
	}
	s, e, ok = scanIdent()
	if !ok || (e-s == 1 && data[s] == '_') || token.IsKeyword(string(data[s:e])) {
		return nil, false
	}
	prevEndLine := line

	var imports []goImport
	for {
		if !skipWSComments() {
			return nil, false
		}
		if i >= n {
			return imports, true
		}
		if data[i] == ';' || line == prevEndLine {
			return nil, false
		}

		s, e, ok := scanIdent()
		if !ok {
			return nil, false
		}
		switch string(data[s:e]) {
		case "const", "var", "type", "func":
			return imports, true
		case "import":
		default:
			return nil, false
		}

		if !skipWSComments() {
			return nil, false
		}
		if i < n && data[i] == '(' {
			i++
			firstSpec := true
			specPrevLine := line
			for {
				if !skipWSComments() {
					return nil, false
				}
				if i >= n || data[i] == ';' {
					return nil, false
				}
				if data[i] == ')' {
					i++
					prevEndLine = line
					break
				}
				if !firstSpec && line == specPrevLine {
					return nil, false
				}
				firstSpec = false
				imp, ok := scanImportSpec()
				if !ok {
					return nil, false
				}
				imports = append(imports, imp)
				specPrevLine = line
			}
		} else {
			imp, ok := scanImportSpec()
			if !ok {
				return nil, false
			}
			imports = append(imports, imp)
			prevEndLine = line
		}
	}
}

func readFileWithBuf(file string, buf []byte) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return buf, err
	}
	defer f.Close()

	if cap(buf) < 8192 {
		buf = make([]byte, 0, 32*1024)
	} else {
		buf = buf[:0]
	}
	for {
		if len(buf) == cap(buf) {
			grown := make([]byte, len(buf), cap(buf)*2)
			copy(grown, buf)
			buf = grown
		}
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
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
