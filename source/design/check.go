package design

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ResolveFilePath resolves filePath relative to repoRoot (defaulting to design.yaml).
// Absolute filePath values are returned cleaned as-is.
func ResolveFilePath(repoRoot, filePath string) (string, error) {
	root := strings.TrimSpace(repoRoot)
	if root == "" {
		return "", errors.New("repoRoot must not be empty")
	}
	root = filepath.Clean(root)
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return filepath.Join(root, DefaultFileName), nil
	}
	if filepath.IsAbs(trimmed) {
		return filepath.Clean(trimmed), nil
	}
	return filepath.Join(root, filepath.FromSlash(trimmed)), nil
}

// LoadArchitecture reads and strictly decodes design.yaml with KnownFields(true).
// It requires an explicit repoRoot and never depends on the process working directory.
func LoadArchitecture(repoRoot, filePath string) (*Architecture, error) {
	resolved, err := ResolveFilePath(repoRoot, filePath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", resolved, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("design file %s is empty", resolved)
	}

	var arch Architecture
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&arch); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("design file %s is empty", resolved)
		}
		return nil, fmt.Errorf("failed to parse %s: %w", resolved, err)
	}
	// Reject trailing multi-document YAML content.
	var extra any
	if err := dec.Decode(&extra); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("failed to parse %s: %w", resolved, err)
	} else if err == nil {
		return nil, fmt.Errorf("design file %s must contain a single YAML document", resolved)
	}

	return &arch, nil
}

// CheckStructure verifies a repository against its design.yaml specification across
// four deterministic offline rules:
//  1. Schema validity, normalized repo-relative paths (no traversal), and closed references.
//  2. Acyclic module dependency DAG and unidirectional layer order (depLayerIndex >= modLayerIndex).
//  3. Existence on disk for declared roots, module paths, and key_files.
//  4. Full module coverage under managed roots (respecting default and configured ignores).
func CheckStructure(repoRoot, filePath string) CheckReport {
	cleanRoot := ""
	if strings.TrimSpace(repoRoot) != "" {
		cleanRoot = filepath.Clean(strings.TrimSpace(repoRoot))
	}
	resolvedFile, resolveErr := ResolveFilePath(repoRoot, filePath)
	displayFile := resolvedFile
	if displayFile == "" {
		displayFile = strings.TrimSpace(filePath)
		if displayFile == "" {
			displayFile = DefaultFileName
		}
	}

	report := CheckReport{
		OK:         false,
		RepoRoot:   cleanRoot,
		File:       displayFile,
		Violations: []Violation{},
	}

	if resolveErr != nil {
		report.LoadError = resolveErr.Error()
		report.Violations = append(report.Violations, Violation{
			Rule:    RuleSchema,
			Path:    displayFile,
			Message: resolveErr.Error(),
		})
		return report
	}

	arch, err := LoadArchitecture(cleanRoot, filePath)
	if err != nil {
		report.LoadError = err.Error()
		report.Violations = append(report.Violations, Violation{
			Rule:    RuleSchema,
			Path:    displayFile,
			Message: err.Error(),
		})
		return report
	}
	report.Architecture = arch

	// Rule 1: Schema, path safety, and closed references.
	ctx := validateRule1(arch, &report)

	// Rule 2: Acyclic dependency DAG and unidirectional layer order.
	validateRule2(arch, ctx, &report)

	// Rule 3: Declared roots, module paths, and key_files exist on disk.
	existingRoots := validateRule3(cleanRoot, arch, ctx, &report)

	// Rule 4: Managed root coverage (zero stray directories or top-level files).
	validateRule4(cleanRoot, arch, ctx, existingRoots, &report)

	report.OK = len(report.Violations) == 0
	return report
}

type checkContext struct {
	validRoots     []string
	validIgnores   []string
	layerIndex     map[string]int
	moduleByID     map[string]*Module
	validModPaths  map[string]bool
	validModPathAt []bool
	validKeyFiles  [][]string
}

func validateRule1(arch *Architecture, report *CheckReport) *checkContext {
	ctx := &checkContext{
		layerIndex:     make(map[string]int, len(arch.Layers)),
		moduleByID:     make(map[string]*Module, len(arch.Modules)),
		validModPaths:  make(map[string]bool, len(arch.Modules)),
		validModPathAt: make([]bool, len(arch.Modules)),
		validKeyFiles:  make([][]string, len(arch.Modules)),
	}

	// Roots validation.
	if len(arch.Roots) == 0 {
		report.Violations = append(report.Violations, Violation{
			Rule:    RuleSchema,
			Message: "roots must declare at least one managed root directory",
		})
	}
	seenRoots := make(map[string]bool, len(arch.Roots))
	for i, raw := range arch.Roots {
		norm, err := normalizeRepoRelPath(raw)
		if err != nil {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Path:    strings.TrimSpace(raw),
				Message: fmt.Sprintf("invalid root path %q: %s", raw, err.Error()),
			})
			continue
		}
		arch.Roots[i] = norm
		if seenRoots[norm] {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Path:    norm,
				Message: fmt.Sprintf("duplicate managed root %q", norm),
			})
			continue
		}
		seenRoots[norm] = true
		ctx.validRoots = append(ctx.validRoots, norm)
	}
	// Reject overlapping parent/child roots.
	sortedRoots := append([]string(nil), ctx.validRoots...)
	sort.Strings(sortedRoots)
	for i := 0; i < len(sortedRoots); i++ {
		for j := i + 1; j < len(sortedRoots); j++ {
			if strings.HasPrefix(sortedRoots[j], sortedRoots[i]+"/") {
				report.Violations = append(report.Violations, Violation{
					Rule:    RuleSchema,
					Path:    sortedRoots[j],
					Message: fmt.Sprintf("managed root %q is nested inside root %q", sortedRoots[j], sortedRoots[i]),
				})
			}
		}
	}

	// Ignore patterns validation.
	for i, raw := range arch.Ignore {
		norm, err := normalizeIgnorePattern(raw)
		if err != nil {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Path:    strings.TrimSpace(raw),
				Message: fmt.Sprintf("invalid ignore pattern %q: %s", raw, err.Error()),
			})
			continue
		}
		arch.Ignore[i] = norm
		ctx.validIgnores = append(ctx.validIgnores, norm)
	}

	// Layers validation.
	if len(arch.Layers) == 0 {
		report.Violations = append(report.Violations, Violation{
			Rule:    RuleSchema,
			Message: "layers must declare at least one architectural layer",
		})
	}
	for i := range arch.Layers {
		l := &arch.Layers[i]
		l.ID = strings.TrimSpace(l.ID)
		l.Name = strings.TrimSpace(l.Name)
		l.Summary = strings.TrimSpace(l.Summary)
		if l.ID == "" {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Message: fmt.Sprintf("layers[%d].id must not be empty", i),
			})
			continue
		}
		if l.Name == "" {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Message: fmt.Sprintf("layer %q must declare a non-empty name", l.ID),
			})
		}
		if _, dup := ctx.layerIndex[l.ID]; dup {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Message: fmt.Sprintf("duplicate layer id %q", l.ID),
			})
			continue
		}
		ctx.layerIndex[l.ID] = i
	}

	// Modules first pass: id, path, layer, key_files.
	if len(arch.Modules) == 0 {
		report.Violations = append(report.Violations, Violation{
			Rule:    RuleSchema,
			Message: "modules must declare at least one module",
		})
	}
	seenPaths := make(map[string]string, len(arch.Modules))
	for i := range arch.Modules {
		m := &arch.Modules[i]
		m.ID = strings.TrimSpace(m.ID)
		m.Layer = strings.TrimSpace(m.Layer)
		m.Summary = strings.TrimSpace(m.Summary)

		if m.ID == "" {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleSchema,
				Path:    strings.TrimSpace(m.Path),
				Message: fmt.Sprintf("modules[%d].id must not be empty", i),
			})
		} else if _, dup := ctx.moduleByID[m.ID]; dup {
			report.Violations = append(report.Violations, Violation{
				Rule:     RuleSchema,
				ModuleID: m.ID,
				Message:  fmt.Sprintf("duplicate module id %q", m.ID),
			})
		} else {
			ctx.moduleByID[m.ID] = m
		}

		normPath, pathErr := normalizeRepoRelPath(m.Path)
		if pathErr != nil {
			report.Violations = append(report.Violations, Violation{
				Rule:     RuleSchema,
				ModuleID: m.ID,
				Path:     strings.TrimSpace(m.Path),
				Message:  fmt.Sprintf("invalid module path %q: %s", m.Path, pathErr.Error()),
			})
		} else {
			m.Path = normPath
			if prevID, dup := seenPaths[normPath]; dup {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleSchema,
					ModuleID: m.ID,
					Path:     normPath,
					Message:  fmt.Sprintf("duplicate module path %q (already declared by module %q)", normPath, prevID),
				})
			} else {
				seenPaths[normPath] = m.ID
				ctx.validModPaths[normPath] = true
				ctx.validModPathAt[i] = true
			}
		}

		if m.Layer == "" {
			report.Violations = append(report.Violations, Violation{
				Rule:     RuleReferences,
				ModuleID: m.ID,
				Path:     m.Path,
				Message:  fmt.Sprintf("module %q must declare a layer", m.ID),
			})
		} else if _, ok := ctx.layerIndex[m.Layer]; !ok {
			report.Violations = append(report.Violations, Violation{
				Rule:     RuleReferences,
				ModuleID: m.ID,
				Path:     m.Path,
				Message:  fmt.Sprintf("module %q references undeclared layer %q", m.ID, m.Layer),
			})
		}

		seenKF := make(map[string]bool, len(m.KeyFiles))
		for j, rawKF := range m.KeyFiles {
			normKF, kfErr := normalizeRepoRelPath(rawKF)
			if kfErr != nil {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleSchema,
					ModuleID: m.ID,
					Path:     strings.TrimSpace(rawKF),
					Message:  fmt.Sprintf("module %q has invalid key_file %q: %s", m.ID, rawKF, kfErr.Error()),
				})
				continue
			}
			m.KeyFiles[j] = normKF
			if seenKF[normKF] {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleSchema,
					ModuleID: m.ID,
					Path:     normKF,
					Message:  fmt.Sprintf("module %q declares duplicate key_file %q", m.ID, normKF),
				})
				continue
			}
			seenKF[normKF] = true
			ctx.validKeyFiles[i] = append(ctx.validKeyFiles[i], normKF)
		}
	}

	// Modules second pass: validate depends_on references against all declared modules.
	for i := range arch.Modules {
		m := &arch.Modules[i]
		seenDeps := make(map[string]bool, len(m.DependsOn))
		for j, rawDep := range m.DependsOn {
			dep := strings.TrimSpace(rawDep)
			m.DependsOn[j] = dep
			if dep == "" {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleReferences,
					ModuleID: m.ID,
					Path:     m.Path,
					Message:  fmt.Sprintf("module %q contains an empty depends_on entry", m.ID),
				})
				continue
			}
			if seenDeps[dep] {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleSchema,
					ModuleID: m.ID,
					Path:     m.Path,
					Message:  fmt.Sprintf("module %q declares duplicate dependency %q", m.ID, dep),
				})
				continue
			}
			seenDeps[dep] = true
			if _, ok := ctx.moduleByID[dep]; !ok {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleReferences,
					ModuleID: m.ID,
					Path:     m.Path,
					Message:  fmt.Sprintf("module %q depends on undeclared module %q", m.ID, dep),
				})
			}
		}
	}

	return ctx
}

func validateRule2(arch *Architecture, ctx *checkContext, report *CheckReport) {
	// 1. Unidirectional layer order check (depLayerIndex >= modLayerIndex).
	for i := range arch.Modules {
		m := &arch.Modules[i]
		if m.ID == "" {
			continue
		}
		modRank, modOK := ctx.layerIndex[m.Layer]
		if !modOK {
			continue
		}
		for _, depID := range m.DependsOn {
			dep, depOK := ctx.moduleByID[depID]
			if !depOK {
				continue
			}
			depRank, depLayerOK := ctx.layerIndex[dep.Layer]
			if !depLayerOK {
				continue
			}
			if depRank < modRank {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleLayerOrder,
					ModuleID: m.ID,
					Path:     m.Path,
					Message:  fmt.Sprintf("module %q (layer %q, rank %d) cannot depend on higher-layer module %q (layer %q, rank %d)", m.ID, m.Layer, modRank, dep.ID, dep.Layer, depRank),
				})
			}
		}
	}

	// 2. Deterministic cycle detection via Tarjan's strongly connected components.
	ids := make([]string, 0, len(ctx.moduleByID))
	for id := range ctx.moduleByID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	adj := make(map[string][]string, len(ids))
	for _, id := range ids {
		m := ctx.moduleByID[id]
		seen := make(map[string]bool, len(m.DependsOn))
		var deps []string
		for _, dep := range m.DependsOn {
			if _, ok := ctx.moduleByID[dep]; ok && !seen[dep] {
				seen[dep] = true
				deps = append(deps, dep)
			}
		}
		sort.Strings(deps)
		adj[id] = deps
	}

	var (
		nextIndex = 0
		index     = make(map[string]int, len(ids))
		lowlink   = make(map[string]int, len(ids))
		onStack   = make(map[string]bool, len(ids))
		stack     []string
		sccs      [][]string
	)

	var strongConnect func(v string)
	strongConnect = func(v string) {
		index[v] = nextIndex
		lowlink[v] = nextIndex
		nextIndex++
		stack = append(stack, v)
		onStack[v] = true

		for _, w := range adj[v] {
			if _, visited := index[w]; !visited {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if index[w] < lowlink[v] {
					lowlink[v] = index[w]
				}
			}
		}

		if lowlink[v] == index[v] {
			var comp []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}

	for _, id := range ids {
		if _, visited := index[id]; !visited {
			strongConnect(id)
		}
	}

	var cycleViolations []Violation
	for _, comp := range sccs {
		sort.Strings(comp)
		if len(comp) == 1 {
			v := comp[0]
			hasSelf := false
			for _, w := range adj[v] {
				if w == v {
					hasSelf = true
					break
				}
			}
			if !hasSelf {
				continue
			}
			modPath := ""
			if m := ctx.moduleByID[v]; m != nil {
				modPath = m.Path
			}
			cycleViolations = append(cycleViolations, Violation{
				Rule:     RuleDAG,
				ModuleID: v,
				Path:     modPath,
				Message:  fmt.Sprintf("dependency cycle detected: %s -> %s", v, v),
			})
			continue
		}

		cycle := reconstructCycle(comp, adj)
		lead := comp[0]
		modPath := ""
		if m := ctx.moduleByID[lead]; m != nil {
			modPath = m.Path
		}
		cycleViolations = append(cycleViolations, Violation{
			Rule:     RuleDAG,
			ModuleID: lead,
			Path:     modPath,
			Message:  fmt.Sprintf("dependency cycle detected: %s", strings.Join(cycle, " -> ")),
		})
	}

	sort.Slice(cycleViolations, func(i, j int) bool {
		if cycleViolations[i].ModuleID != cycleViolations[j].ModuleID {
			return cycleViolations[i].ModuleID < cycleViolations[j].ModuleID
		}
		return cycleViolations[i].Message < cycleViolations[j].Message
	})
	report.Violations = append(report.Violations, cycleViolations...)
}

// reconstructCycle finds a deterministic shortest simple cycle starting and ending
// at the lexicographically smallest member of a strongly connected component.
func reconstructCycle(sortedComp []string, adj map[string][]string) []string {
	inComp := make(map[string]bool, len(sortedComp))
	for _, id := range sortedComp {
		inComp[id] = true
	}
	start := sortedComp[0]

	parent := make(map[string]string, len(sortedComp))
	visited := make(map[string]bool, len(sortedComp))
	queue := make([]string, 0, len(sortedComp))

	for _, nxt := range adj[start] {
		if !inComp[nxt] {
			continue
		}
		if nxt == start {
			return []string{start, start}
		}
		visited[nxt] = true
		parent[nxt] = start
		queue = append(queue, nxt)
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if !inComp[nxt] {
				continue
			}
			if nxt == start {
				// Walk backwards cur -> ... -> start, then reverse and append start.
				rev := []string{start, cur}
				for p := parent[cur]; p != "" && p != start; p = parent[p] {
					rev = append(rev, p)
				}
				rev = append(rev, start)
				for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
					rev[i], rev[j] = rev[j], rev[i]
				}
				return rev
			}
			if !visited[nxt] {
				visited[nxt] = true
				parent[nxt] = cur
				queue = append(queue, nxt)
			}
		}
	}

	// Fallback (unreachable for valid SCC of size >= 2).
	return append(append([]string(nil), sortedComp...), start)
}

func validateRule3(repoRoot string, arch *Architecture, ctx *checkContext, report *CheckReport) []string {
	var existingRoots []string
	for _, rootRel := range ctx.validRoots {
		full := filepath.Join(repoRoot, filepath.FromSlash(rootRel))
		if !isWithinRoot(repoRoot, full) {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleExistence,
				Path:    rootRel,
				Message: fmt.Sprintf("managed root %q escapes repository root", rootRel),
			})
			continue
		}
		info, err := os.Stat(full)
		if err != nil {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleExistence,
				Path:    rootRel,
				Message: fmt.Sprintf("managed root %q does not exist on disk", rootRel),
			})
			continue
		}
		if !info.IsDir() {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleExistence,
				Path:    rootRel,
				Message: fmt.Sprintf("managed root %q must be a directory", rootRel),
			})
			continue
		}
		existingRoots = append(existingRoots, rootRel)
	}

	for i := range arch.Modules {
		m := &arch.Modules[i]
		if ctx.validModPathAt[i] {
			full := filepath.Join(repoRoot, filepath.FromSlash(m.Path))
			if !isWithinRoot(repoRoot, full) {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleExistence,
					ModuleID: m.ID,
					Path:     m.Path,
					Message:  fmt.Sprintf("module path %q escapes repository root", m.Path),
				})
			} else if _, err := os.Stat(full); err != nil {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleExistence,
					ModuleID: m.ID,
					Path:     m.Path,
					Message:  fmt.Sprintf("declared module path %q does not exist on disk", m.Path),
				})
			}
		}

		for _, kf := range ctx.validKeyFiles[i] {
			full := filepath.Join(repoRoot, filepath.FromSlash(kf))
			if !isWithinRoot(repoRoot, full) {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleExistence,
					ModuleID: m.ID,
					Path:     kf,
					Message:  fmt.Sprintf("key_file %q escapes repository root", kf),
				})
				continue
			}
			info, err := os.Stat(full)
			if err != nil {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleExistence,
					ModuleID: m.ID,
					Path:     kf,
					Message:  fmt.Sprintf("declared key_file %q does not exist on disk", kf),
				})
				continue
			}
			if info.IsDir() {
				report.Violations = append(report.Violations, Violation{
					Rule:     RuleExistence,
					ModuleID: m.ID,
					Path:     kf,
					Message:  fmt.Sprintf("declared key_file %q is a directory, expected a file", kf),
				})
			}
		}
	}

	return existingRoots
}

func validateRule4(repoRoot string, arch *Architecture, ctx *checkContext, existingRoots []string, report *CheckReport) {
	// Precompute all strict ancestor directories of declared modules so intermediate
	// grouping folders (e.g. "source/ui" containing declared module "source/ui/tui")
	// are traversed rather than flagged as stray.
	ancestors := make(map[string]bool)
	for modPath := range ctx.validModPaths {
		dir := path.Dir(modPath)
		for dir != "." && dir != "/" && dir != "" {
			ancestors[dir] = true
			next := path.Dir(dir)
			if next == dir {
				break
			}
			dir = next
		}
	}

	defaultIgnored := make(map[string]bool, len(DefaultIgnoredNames))
	for _, name := range DefaultIgnoredNames {
		defaultIgnored[name] = true
	}

	var scanDir func(rootRel, dirRel string)
	scanDir = func(rootRel, dirRel string) {
		if ctx.validModPaths[dirRel] {
			return
		}
		entries, err := os.ReadDir(filepath.Join(repoRoot, filepath.FromSlash(dirRel)))
		if err != nil {
			report.Violations = append(report.Violations, Violation{
				Rule:    RuleCoverage,
				Path:    dirRel,
				Message: fmt.Sprintf("failed to scan directory %q: %v", dirRel, err),
			})
			return
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})

		for _, entry := range entries {
			name := entry.Name()
			entryRel := path.Join(dirRel, name)

			if ctx.validModPaths[entryRel] {
				continue
			}
			if entry.IsDir() && ancestors[entryRel] {
				scanDir(rootRel, entryRel)
				continue
			}
			if isIgnoredEntry(entryRel, name, defaultIgnored, ctx.validIgnores) {
				continue
			}

			if entry.IsDir() {
				report.Violations = append(report.Violations, Violation{
					Rule:    RuleCoverage,
					Path:    entryRel,
					Message: fmt.Sprintf("unmanaged directory %q under root %q is not covered by any declared module", entryRel, rootRel),
				})
			} else {
				report.Violations = append(report.Violations, Violation{
					Rule:    RuleCoverage,
					Path:    entryRel,
					Message: fmt.Sprintf("unmanaged file %q under root %q is not covered by any declared module", entryRel, rootRel),
				})
			}
		}
	}

	sortedRoots := append([]string(nil), existingRoots...)
	sort.Strings(sortedRoots)
	for _, rootRel := range sortedRoots {
		scanDir(rootRel, rootRel)
	}
}

func isIgnoredEntry(entryRel, baseName string, defaultIgnored map[string]bool, patterns []string) bool {
	if strings.HasPrefix(baseName, ".") {
		return true
	}
	if defaultIgnored[baseName] {
		return true
	}
	for _, pat := range patterns {
		if strings.Contains(pat, "/") {
			if entryRel == pat || strings.HasPrefix(entryRel, pat+"/") {
				return true
			}
			if matched, err := path.Match(pat, entryRel); err == nil && matched {
				return true
			}
		} else {
			if baseName == pat {
				return true
			}
			if matched, err := path.Match(pat, baseName); err == nil && matched {
				return true
			}
		}
	}
	return false
}

func normalizeRepoRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("path must not be empty")
	}
	if strings.ContainsRune(trimmed, 0) {
		return "", errors.New("path must not contain NUL bytes")
	}
	if strings.Contains(trimmed, "\\") {
		return "", errors.New("path must use '/' separators instead of backslashes")
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || hasWindowsDrivePrefix(trimmed) {
		return "", errors.New("absolute paths are forbidden")
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", errors.New("path traversal ('..') is forbidden")
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == "" || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") || hasWindowsDrivePrefix(cleaned) {
		return "", errors.New("path must stay strictly inside repository root")
	}
	return cleaned, nil
}

func normalizeIgnorePattern(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("pattern must not be empty")
	}
	if strings.ContainsRune(trimmed, 0) {
		return "", errors.New("pattern must not contain NUL bytes")
	}
	if strings.Contains(trimmed, "\\") {
		return "", errors.New("pattern must use '/' separators instead of backslashes")
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || hasWindowsDrivePrefix(trimmed) {
		return "", errors.New("absolute ignore patterns are forbidden")
	}
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		return "", errors.New("pattern must not be empty")
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", errors.New("path traversal ('..') is forbidden")
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", errors.New("ignore pattern must stay inside repository root")
	}
	if _, err := path.Match(cleaned, "probe"); err != nil {
		return "", fmt.Errorf("invalid glob syntax: %w", err)
	}
	return cleaned, nil
}

func hasWindowsDrivePrefix(s string) bool {
	return len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':'
}

func isWithinRoot(repoRoot, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(repoRoot), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}
