package design

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
)

type archIndex struct {
	sourceRoot        string
	modCount          int
	layerCount        int
	rootMod           *Module
	nonRootByRel      map[string]*Module
	ancestorDirs      map[string]struct{}
	hasOverlap        bool
	layersByID        map[string]Layer
	layerAllowedDeps  map[string]map[string]struct{}
	moduleAllowedDeps map[string]map[string]struct{}
}

func buildArchIndex(a *Architecture) *archIndex {
	idx := &archIndex{
		sourceRoot:        a.SourceRoot,
		modCount:          len(a.Modules),
		layerCount:        len(a.Layers),
		nonRootByRel:      make(map[string]*Module, len(a.Modules)),
		ancestorDirs:      make(map[string]struct{}, len(a.Modules)),
		layersByID:        make(map[string]Layer, len(a.Layers)),
		layerAllowedDeps:  make(map[string]map[string]struct{}, len(a.Layers)),
		moduleAllowedDeps: make(map[string]map[string]struct{}, len(a.Modules)),
	}

	for _, l := range a.Layers {
		if _, dup := idx.layersByID[l.ID]; dup {
			continue
		}
		idx.layersByID[l.ID] = l
		deps := make(map[string]struct{}, len(l.AllowedDependencies))
		for _, dep := range l.AllowedDependencies {
			deps[dep] = struct{}{}
		}
		idx.layerAllowedDeps[l.ID] = deps
	}

	for i := range a.Modules {
		m := &a.Modules[i]
		if _, exists := idx.moduleAllowedDeps[m.ID]; !exists {
			deps := make(map[string]struct{}, len(m.AllowedDependencies))
			for _, dep := range m.AllowedDependencies {
				deps[dep] = struct{}{}
			}
			idx.moduleAllowedDeps[m.ID] = deps
		}

		if m.Path == "." {
			if idx.rootMod == nil {
				idx.rootMod = m
			}
			continue
		}

		modRel := a.ModuleRelPath(*m)
		if _, dup := idx.nonRootByRel[modRel]; dup {
			idx.hasOverlap = true
		} else {
			idx.nonRootByRel[modRel] = m
		}

		for p := path.Dir(modRel); p != "." && p != "/" && p != ""; p = path.Dir(p) {
			idx.ancestorDirs[p] = struct{}{}
		}
	}

	if !idx.hasOverlap {
		for modRel := range idx.nonRootByRel {
			if _, isAncestor := idx.ancestorDirs[modRel]; isAncestor {
				idx.hasOverlap = true
				break
			}
		}
	}

	return idx
}

func (a *Architecture) ensureIndex() *archIndex {
	if a.index != nil &&
		a.index.modCount == len(a.Modules) &&
		a.index.layerCount == len(a.Layers) &&
		a.index.sourceRoot == a.SourceRoot {
		return a.index
	}
	// Do not mutate a.index lazily so concurrent read calls on unparsed
	// Architecture struct literals remain race-free.
	return buildArchIndex(a)
}

func (idx *archIndex) ownerNonRoot(rel string) *Module {
	for i := 0; i < len(rel); i++ {
		if rel[i] == '/' {
			if m, ok := idx.nonRootByRel[rel[:i]]; ok {
				return m
			}
		}
	}
	return idx.nonRootByRel[rel]
}

// ModuleRelPath returns the normalized repository-relative path of m under SourceRoot.
func (a *Architecture) ModuleRelPath(m Module) string {
	if m.Path == "." {
		return a.SourceRoot
	}
	return path.Join(a.SourceRoot, m.Path)
}

func (idx *archIndex) ownerFile(a *Architecture, rel string) *Module {
	if idx.hasOverlap {
		var rootMod *Module
		for i := range a.Modules {
			m := &a.Modules[i]
			if m.Path == "." {
				rootMod = m
				continue
			}
			modRel := a.ModuleRelPath(*m)
			if rel == modRel || strings.HasPrefix(rel, modRel+"/") {
				return m
			}
		}
		if rootMod != nil && path.Dir(rel) == a.SourceRoot {
			return rootMod
		}
		return nil
	}
	if m := idx.ownerNonRoot(rel); m != nil {
		return m
	}
	if idx.rootMod != nil && path.Dir(rel) == a.SourceRoot {
		return idx.rootMod
	}
	return nil
}

func (idx *archIndex) ownerDir(a *Architecture, rel string) *Module {
	if idx.hasOverlap {
		for i := range a.Modules {
			m := &a.Modules[i]
			if m.Path == "." {
				continue
			}
			modRel := a.ModuleRelPath(*m)
			if rel == modRel || strings.HasPrefix(rel, modRel+"/") {
				return m
			}
		}
		return nil
	}
	return idx.ownerNonRoot(rel)
}

func (idx *archIndex) ownerPackage(a *Architecture, pkgRel string) *Module {
	if m := idx.ownerDir(a, pkgRel); m != nil {
		return m
	}
	if pkgRel == a.SourceRoot {
		return idx.rootMod
	}
	return nil
}

func (idx *archIndex) isModuleAncestorDir(rel string) bool {
	_, ok := idx.ancestorDirs[rel]
	return ok
}

// OwnerFile returns the owning module for a regular file path relative to the repository root.
// A module with path "." only owns direct children of source_root, never subdirectories.
func (a *Architecture) OwnerFile(rel string) *Module {
	return a.ensureIndex().ownerFile(a, rel)
}

// OwnerDir returns the owning module for a directory path relative to the repository root.
// Root modules (path ".") do not claim subdirectories under source_root.
func (a *Architecture) OwnerDir(rel string) *Module {
	return a.ensureIndex().ownerDir(a, rel)
}

// OwnerPackage returns the owning module for a Go package directory path relative to the repository root.
func (a *Architecture) OwnerPackage(pkgRel string) *Module {
	return a.ensureIndex().ownerPackage(a, pkgRel)
}

// IsModuleAncestorDir reports whether rel is a strict parent directory of at least one declared module.
// For example, source/ui is an ancestor directory when modules declare paths ui/tui and ui/menubar.
func (a *Architecture) IsModuleAncestorDir(rel string) bool {
	return a.ensureIndex().isModuleAncestorDir(rel)
}

func (a *Architecture) layerByID(id string) (Layer, bool) {
	l, ok := a.ensureIndex().layersByID[id]
	return l, ok
}

// compareModulePathLower compares two normalized relative paths segment-by-segment
// (treating '/' as smaller than every other byte) so every descendant "p/..." sorts
// immediately after its ancestor "p".
func compareModulePathLower(a, b string) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		ca, cb := a[i], b[i]
		if ca != cb {
			if ca == '/' {
				return -1
			}
			if cb == '/' {
				return 1
			}
			return cmp.Compare(ca, cb)
		}
	}
	return cmp.Compare(len(a), len(b))
}

func validateRules(a *Architecture, report *CheckReport) {
	layers := make(map[string]Layer, len(a.Layers))
	layerAllowedDeps := make(map[string]map[string]struct{}, len(a.Layers))
	for _, l := range a.Layers {
		if _, dup := layers[l.ID]; dup {
			report.addViolation("id.duplicate", l.ID, fmt.Sprintf("duplicate layer id %q", l.ID))
			continue
		}
		layers[l.ID] = l
		deps := make(map[string]struct{}, len(l.AllowedDependencies))
		for _, dep := range l.AllowedDependencies {
			deps[dep] = struct{}{}
		}
		layerAllowedDeps[l.ID] = deps
	}

	modules := make(map[string]Module, len(a.Modules))
	var rootModules []Module
	type modPathEntry struct {
		id      string
		lower   string
		raw     string
		origIdx int
	}
	var nonRootPaths []modPathEntry

	for i, m := range a.Modules {
		if _, dup := modules[m.ID]; dup {
			report.addViolation("id.duplicate", m.ID, fmt.Sprintf("duplicate module id %q", m.ID))
		} else {
			modules[m.ID] = m
		}

		if _, ok := layers[m.Layer]; !ok {
			report.addViolation("reference.layer", m.ID, fmt.Sprintf("undefined layer %q", m.Layer))
		}

		if m.Path == "." {
			rootModules = append(rootModules, m)
			if len(rootModules) > 1 {
				report.addViolation("path.overlap", m.ID, fmt.Sprintf("multiple modules declare root path \".\" (conflicts with %q)", rootModules[0].ID))
			}
		} else if SafePath(m.Path) {
			nonRootPaths = append(nonRootPaths, modPathEntry{
				id:      m.ID,
				lower:   strings.ToLower(m.Path),
				raw:     m.Path,
				origIdx: i,
			})
		}

		files := make(map[string]string, len(m.RequiredFiles))
		for _, f := range m.RequiredFiles {
			if !SafePath(f) {
				report.addViolation("path.file", m.ID, fmt.Sprintf("invalid required file %q", f))
				continue
			}
			if m.Path == "." && strings.Contains(f, "/") {
				report.addViolation("path.file", m.ID, fmt.Sprintf("root module (\".\") required_files cannot descend into subdirectories: %q", f))
				continue
			}
			key := strings.ToLower(f)
			if prev, exists := files[key]; exists {
				report.addViolation("path.file-conflict", m.ID, fmt.Sprintf("required files collide: %q and %q", prev, f))
			}
			files[key] = f
		}
		// Build the complete file set first so conflict detection is order-independent.
		for _, f := range m.RequiredFiles {
			if !SafePath(f) {
				continue
			}
			for parent := path.Dir(strings.ToLower(f)); parent != "."; parent = path.Dir(parent) {
				if ancestor, exists := files[parent]; exists {
					report.addViolation("path.file-conflict", m.ID, fmt.Sprintf("required file must also be a directory: %q contains %q", ancestor, f))
				}
			}
		}
	}

	slices.SortFunc(nonRootPaths, func(aEntry, bEntry modPathEntry) int {
		if c := compareModulePathLower(aEntry.lower, bEntry.lower); c != 0 {
			return c
		}
		return cmp.Compare(aEntry.origIdx, bEntry.origIdx)
	})
	stack := make([]modPathEntry, 0, 8)
	for _, entry := range nonRootPaths {
		for len(stack) > 0 {
			top := stack[len(stack)-1]
			if top.lower == entry.lower || strings.HasPrefix(entry.lower, top.lower+"/") {
				break
			}
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 {
			aEntry, bEntry := stack[len(stack)-1], entry
			if aEntry.origIdx > bEntry.origIdx {
				aEntry, bEntry = bEntry, aEntry
			}
			report.addViolation("path.overlap", bEntry.id, fmt.Sprintf("module path %q overlaps with %q (%s)", bEntry.raw, aEntry.raw, aEntry.id))
		}
		stack = append(stack, entry)
	}

	layerGraph := make(map[string][]string, len(a.Layers))
	for _, l := range a.Layers {
		layerGraph[l.ID] = append(layerGraph[l.ID], l.AllowedDependencies...)
		for _, dep := range l.AllowedDependencies {
			report.DeclaredEdges = append(report.DeclaredEdges, DeclaredEdge{
				Kind: "layer",
				From: l.ID,
				To:   dep,
			})
			if _, ok := layers[dep]; !ok {
				report.addViolation("reference.layer", l.ID, fmt.Sprintf("undefined layer dependency %q", dep))
			}
			if dep == l.ID {
				report.addViolation("dependency.self", l.ID, fmt.Sprintf("layer %q cannot depend on itself", l.ID))
			}
		}
	}

	moduleGraph := make(map[string][]string, len(a.Modules))
	for _, m := range a.Modules {
		moduleGraph[m.ID] = append(moduleGraph[m.ID], m.AllowedDependencies...)
		for _, dep := range m.AllowedDependencies {
			report.DeclaredEdges = append(report.DeclaredEdges, DeclaredEdge{
				Kind: "module",
				From: m.ID,
				To:   dep,
			})
			target, ok := modules[dep]
			if !ok {
				report.addViolation("reference.module", m.ID, fmt.Sprintf("undefined module dependency %q", dep))
				continue
			}
			if dep == m.ID {
				report.addViolation("dependency.self", m.ID, fmt.Sprintf("module %q cannot depend on itself", m.ID))
				continue
			}
			if target.Layer != m.Layer {
				if allowed, hasSrcLayer := layerAllowedDeps[m.Layer]; hasSrcLayer {
					if _, ok := allowed[target.Layer]; !ok {
						report.addViolation("dependency.layer", m.ID, fmt.Sprintf("layer %q forbids dependency on module %q (layer %q)", m.Layer, dep, target.Layer))
					}
				}
			}
		}
	}

	detectCycles(layerGraph, "layer", report)
	detectCycles(moduleGraph, "module", report)
	a.index = buildArchIndex(a)
}

func detectCycles(graph map[string][]string, kind string, report *CheckReport) {
	state := make(map[string]int, len(graph)) // 0=unvisited, 1=visiting, 2=visited
	var visit func(node string, stack []string)
	visit = func(node string, stack []string) {
		if state[node] == 1 {
			start := 0
			for i, item := range stack {
				if item == node {
					start = i
					break
				}
			}
			cyclePath := append(append([]string{}, stack[start:]...), node)
			report.addViolation("dependency.cycle", node, fmt.Sprintf("%s cycle: %s", kind, strings.Join(cyclePath, " -> ")))
			return
		}
		if state[node] == 2 {
			return
		}
		state[node] = 1
		nextStack := append(stack, node)
		for _, neighbor := range graph[node] {
			visit(neighbor, nextStack)
		}
		state[node] = 2
	}

	keys := make([]string, 0, len(graph))
	for k := range graph {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		visit(k, nil)
	}
}

func checkObservedEdge(idx *archIndex, owner, to *Module, rel string, line int, observed map[string][]string, observedSeen map[string]map[string]struct{}, report *CheckReport) {
	report.ObservedEdges = append(report.ObservedEdges, ObservedEdge{
		From: owner.ID,
		To:   to.ID,
		File: rel,
		Line: line,
	})
	seenSet := observedSeen[owner.ID]
	if seenSet == nil {
		seenSet = make(map[string]struct{})
		observedSeen[owner.ID] = seenSet
	}
	if _, seen := seenSet[to.ID]; !seen {
		seenSet[to.ID] = struct{}{}
		observed[owner.ID] = append(observed[owner.ID], to.ID)
	}
	if _, allowed := idx.moduleAllowedDeps[owner.ID][to.ID]; !allowed {
		report.addFileViolation("dependency.forbidden", rel, line, fmt.Sprintf("undeclared cross-module import: %s -> %s", owner.ID, to.ID))
	}
	if owner.Layer != to.Layer {
		if allowedLayers, ok := idx.layerAllowedDeps[owner.Layer]; ok {
			if _, allowed := allowedLayers[to.Layer]; !allowed {
				report.addFileViolation("dependency.layer", rel, line, fmt.Sprintf("layer boundary violation: %s (layer %q) cannot import %s (layer %q)", owner.ID, owner.Layer, to.ID, to.Layer))
			}
		}
	}
}
