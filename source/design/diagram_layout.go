package design

import (
	"slices"
	"strings"
)

// diagramLayout is the geometry shared by node placement and edge routing.
type diagramLayout struct {
	View      diagramView
	Nodes     map[string]viewModule
	Layers    map[string]viewLayer
	RowOf     map[string]int
	SameCount []int
	Columns   int
	Overlay   diagramEdgeOverlay
}

func layoutDiagram(d *Architecture, r CheckReport) diagramLayout {
	overlay := buildEdgeOverlay(d, r)
	shortSHA := r.DesignSHA256
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}

	v := diagramView{
		SourceRoot:          d.SourceRoot,
		DesignFile:          r.DesignFile,
		DesignSHA256:        r.DesignSHA256,
		ShortSHA256:         shortSHA,
		HasCheck:            overlay.HasCheck,
		ModuleCount:         len(d.Modules),
		DeclaredModuleCount: overlay.DeclaredModuleCount,
		MatchedCount:        overlay.MatchedCount,
		ViolationEdgeCount:  overlay.ViolationEdgeCount,
		UnusedCount:         overlay.UnusedCount,
		Report:              r,
	}

	rows := orderDiagramModules(d, overlay.ViolationEdges)
	layerEdges, columns := 0, 1
	rowOf := map[string]int{}
	for i, l := range d.Layers {
		layerEdges += len(l.AllowedDependencies)
		columns = max(columns, len(rows[i]))
		for _, m := range rows[i] {
			rowOf[m.ID] = i
		}
	}

	sameCount := make([]int, len(rows))
	seenSame := map[diagramEdgePair]bool{}
	countSame := func(from, to string) {
		rFrom, okFrom := rowOf[from]
		rTo, okTo := rowOf[to]
		if !okFrom || !okTo || rFrom != rTo {
			return
		}
		pair := diagramEdgePair{From: from, To: to}
		if seenSame[pair] {
			return
		}
		seenSame[pair] = true
		sameCount[rFrom]++
	}
	for _, m := range d.Modules {
		for _, dep := range m.AllowedDependencies {
			countSame(m.ID, dep)
		}
	}
	for _, pair := range overlay.ViolationEdges {
		countSame(pair.From, pair.To)
	}

	outgoingDeps := map[string][]viewEdgeDep{}
	incomingDeps := map[string][]viewEdgeDep{}
	seenModuleEdge := map[diagramEdgePair]bool{}
	recordDep := func(from, to string) {
		pair := diagramEdgePair{From: from, To: to}
		if seenModuleEdge[pair] {
			return
		}
		status, ok := overlay.Status[pair]
		if !ok {
			return
		}
		seenModuleEdge[pair] = true
		locs := overlay.Locations[pair]
		outgoingDeps[from] = append(outgoingDeps[from], viewEdgeDep{
			Module:    to,
			Status:    status,
			Locations: locs,
		})
		incomingDeps[to] = append(incomingDeps[to], viewEdgeDep{
			Module:    from,
			Status:    status,
			Locations: locs,
		})
	}
	for _, m := range d.Modules {
		for _, dep := range m.AllowedDependencies {
			recordDep(m.ID, dep)
		}
	}
	for _, pair := range overlay.ViolationEdges {
		recordDep(pair.From, pair.To)
	}
	for k := range incomingDeps {
		slices.SortFunc(incomingDeps[k], func(a, b viewEdgeDep) int {
			return strings.Compare(a.Module, b.Module)
		})
	}

	v.BandX = 44 + layerEdges*14
	v.BandWidth = 112 + columns*280
	v.Width = v.BandX + v.BandWidth + 24

	nodes := map[string]viewModule{}
	layerNodes := map[string]viewLayer{}
	y := 24
	for i, l := range d.Layers {
		vl := viewLayer{Layer: l, Y: y, LabelX: v.BandX + 24, Color: i % 4}
		vl.Lines = diagramLines(l.ID+" · "+l.Responsibility, (v.BandWidth-48)/9)
		headerHeight := 28 + len(vl.Lines)*23
		height := 90
		for _, m := range rows[i] {
			relPath := d.ModuleRelPath(m)
			var lines []viewModuleLine
			for _, line := range diagramLines(m.ID, 24) {
				lines = append(lines, viewModuleLine{Text: line, Class: "node-title"})
			}
			for _, line := range diagramLines(relPath, 28) {
				lines = append(lines, viewModuleLine{Text: line, Class: "node-path"})
			}
			for _, line := range diagramLines(m.Responsibility, 26) {
				lines = append(lines, viewModuleLine{Text: line})
			}
			height = max(height, 36+len(lines)*23)

			modViolations := overlay.ModuleViolations[m.ID]
			hasViol := len(modViolations) > 0
			if !hasViol {
				for _, outDep := range outgoingDeps[m.ID] {
					if outDep.Status == EdgeStatusViolation {
						hasViol = true
						break
					}
				}
			}

			vl.Modules = append(vl.Modules, viewModule{
				Module:       m,
				RelPath:      relPath,
				Lines:        lines,
				HasViolation: hasViol,
				Outgoing:     outgoingDeps[m.ID],
				Incoming:     incomingDeps[m.ID],
				Violations:   modViolations,
			})
		}
		vl.Height = headerHeight + height + 24 + sameCount[i]*14
		vl.LabelY = y
		for j := range vl.Modules {
			m := &vl.Modules[j]
			m.X, m.Y, m.Width, m.Height = v.BandX+56+j*280, y+headerHeight, 224, height
			nodes[m.ID] = *m
		}
		v.Layers = append(v.Layers, vl)
		layerNodes[l.ID] = vl
		y += vl.Height + 110
	}
	v.Height = max(200, y-86)

	return diagramLayout{
		View:      v,
		Nodes:     nodes,
		Layers:    layerNodes,
		RowOf:     rowOf,
		SameCount: sameCount,
		Columns:   columns,
		Overlay:   overlay,
	}
}
