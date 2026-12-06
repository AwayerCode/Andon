package design

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// ModuleRelPath returns the normalized repository-relative path of m under SourceRoot.
func (a *Architecture) ModuleRelPath(m Module) string {
	if m.Path == "." {
		return a.SourceRoot
	}
	return path.Join(a.SourceRoot, m.Path)
}

// OwnerFile returns the owning module for a regular file path relative to the repository root.
// A module with path "." only owns direct children of source_root, never subdirectories.
func (a *Architecture) OwnerFile(rel string) *Module {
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

// OwnerDir returns the owning module for a directory path relative to the repository root.
// Root modules (path ".") do not claim subdirectories under source_root.
func (a *Architecture) OwnerDir(rel string) *Module {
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

// OwnerPackage returns the owning module for a Go package directory path relative to the repository root.
func (a *Architecture) OwnerPackage(pkgRel string) *Module {
	if m := a.OwnerDir(pkgRel); m != nil {
		return m
	}
	if pkgRel == a.SourceRoot {
		for i := range a.Modules {
			if a.Modules[i].Path == "." {
				return &a.Modules[i]
			}
		}
	}
	return nil
}

// IsModuleAncestorDir reports whether rel is a strict parent directory of at least one declared module.
// For example, source/ui is an ancestor directory when modules declare paths ui/tui and ui/menubar.
func (a *Architecture) IsModuleAncestorDir(rel string) bool {
	prefix := rel + "/"
	for i := range a.Modules {
		m := a.Modules[i]
		if m.Path == "." {
			continue
		}
		if strings.HasPrefix(a.ModuleRelPath(m), prefix) {
			return true
		}
	}
	return false
}

func (a *Architecture) layerByID(id string) (Layer, bool) {
	for _, l := range a.Layers {
		if l.ID == id {
			return l, true
		}
	}
	return Layer{}, false
}

func validateRules(a *Architecture, report *CheckReport) {
	layers := make(map[string]Layer, len(a.Layers))
	for _, l := range a.Layers {
		if _, dup := layers[l.ID]; dup {
			report.addViolation("id.duplicate", l.ID, fmt.Sprintf("duplicate layer id %q", l.ID))
			continue
		}
		layers[l.ID] = l
	}

	modules := make(map[string]Module, len(a.Modules))
	var rootModules []Module
	type modPathEntry struct {
		id    string
		lower string
		raw   string
	}
	var nonRootPaths []modPathEntry

	for _, m := range a.Modules {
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
				id:    m.ID,
				lower: strings.ToLower(m.Path),
				raw:   m.Path,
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

	for i := 0; i < len(nonRootPaths); i++ {
		for j := i + 1; j < len(nonRootPaths); j++ {
			aEntry, bEntry := nonRootPaths[i], nonRootPaths[j]
			if aEntry.lower == bEntry.lower ||
				strings.HasPrefix(bEntry.lower, aEntry.lower+"/") ||
				strings.HasPrefix(aEntry.lower, bEntry.lower+"/") {
				report.addViolation("path.overlap", bEntry.id, fmt.Sprintf("module path %q overlaps with %q (%s)", bEntry.raw, aEntry.raw, aEntry.id))
			}
		}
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
				srcLayer, hasSrcLayer := layers[m.Layer]
				if hasSrcLayer && !slices.Contains(srcLayer.AllowedDependencies, target.Layer) {
					report.addViolation("dependency.layer", m.ID, fmt.Sprintf("layer %q forbids dependency on module %q (layer %q)", m.Layer, dep, target.Layer))
				}
			}
		}
	}

	detectCycles(layerGraph, "layer", report)
	detectCycles(moduleGraph, "module", report)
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

func checkObservedEdge(a *Architecture, owner, to *Module, rel string, line int, observed map[string][]string, report *CheckReport) {
	report.ObservedEdges = append(report.ObservedEdges, ObservedEdge{
		From: owner.ID,
		To:   to.ID,
		File: rel,
		Line: line,
	})
	if !slices.Contains(observed[owner.ID], to.ID) {
		observed[owner.ID] = append(observed[owner.ID], to.ID)
	}
	if !slices.Contains(owner.AllowedDependencies, to.ID) {
		report.addFileViolation("dependency.forbidden", rel, line, fmt.Sprintf("undeclared cross-module import: %s -> %s", owner.ID, to.ID))
	}
	if owner.Layer != to.Layer {
		if ownerLayer, ok := a.layerByID(owner.Layer); ok {
			if !slices.Contains(ownerLayer.AllowedDependencies, to.Layer) {
				report.addFileViolation("dependency.layer", rel, line, fmt.Sprintf("layer boundary violation: %s (layer %q) cannot import %s (layer %q)", owner.ID, owner.Layer, to.ID, to.Layer))
			}
		}
	}
}
