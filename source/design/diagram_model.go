package design

import (
	"fmt"
	"slices"
	"strings"
)

const (
	// EdgeStatusDeclared marks a declared module edge when rendered without live checks.
	EdgeStatusDeclared = "declared"
	// EdgeStatusMatched marks a declared module edge confirmed by observed source imports.
	EdgeStatusMatched = "matched"
	// EdgeStatusViolation marks an observed source import edge not allowed by the architecture spec.
	EdgeStatusViolation = "violation"
	// EdgeStatusUnused marks a declared module edge with no currently observed source imports.
	EdgeStatusUnused = "unused"
)

type viewModuleLine struct {
	Text  string
	Class string
}

type viewEdgeDep struct {
	Module    string
	Status    string
	Locations []string
}

type viewModule struct {
	Module
	RelPath      string
	X, Y         int
	Width        int
	Height       int
	Lines        []viewModuleLine
	HasViolation bool
	Outgoing     []viewEdgeDep
	Incoming     []viewEdgeDep
	Violations   []Violation
}

type viewLayer struct {
	Layer
	Modules                   []viewModule
	Y, Height, LabelX, LabelY int
	Lines                     []string
	Color                     int
}

type viewEdge struct {
	From, To, Path   string
	Kind             string
	Status           string
	Locations        []string
	LocationsSummary string
}

type diagramEdgePair struct {
	From string
	To   string
}

type diagramEdgeOverlay struct {
	HasCheck            bool
	Status              map[diagramEdgePair]string
	Locations           map[diagramEdgePair][]string
	ViolationEdges      []diagramEdgePair
	ModuleViolations    map[string][]Violation
	MatchedCount        int
	ViolationEdgeCount  int
	UnusedCount         int
	DeclaredModuleCount int
}

type diagramView struct {
	SourceRoot          string
	DesignFile          string
	DesignSHA256        string
	ShortSHA256         string
	HasCheck            bool
	ModuleCount         int
	DeclaredModuleCount int
	MatchedCount        int
	ViolationEdgeCount  int
	UnusedCount         int
	Layers              []viewLayer
	Edges               []viewEdge
	Report              CheckReport
	Width               int
	Height              int
	BandX               int
	BandWidth           int
}

func buildEdgeOverlay(arch *Architecture, report CheckReport) diagramEdgeOverlay {
	hasCheck := report.Mode == "check" || len(report.ObservedEdges) > 0 || len(report.Violations) > 0
	overlay := diagramEdgeOverlay{
		HasCheck:         hasCheck,
		Status:           map[diagramEdgePair]string{},
		Locations:        map[diagramEdgePair][]string{},
		ModuleViolations: map[string][]Violation{},
	}

	moduleSet := make(map[string]Module, len(arch.Modules))
	for _, m := range arch.Modules {
		moduleSet[m.ID] = m
	}

	declared := make(map[diagramEdgePair]bool)
	for _, m := range arch.Modules {
		for _, dep := range m.AllowedDependencies {
			if _, ok := moduleSet[dep]; !ok {
				continue
			}
			pair := diagramEdgePair{From: m.ID, To: dep}
			if declared[pair] {
				continue
			}
			declared[pair] = true
			overlay.DeclaredModuleCount++
		}
	}

	sortedObserved := slices.Clone(report.ObservedEdges)
	slices.SortFunc(sortedObserved, func(a, b ObservedEdge) int {
		if a.From != b.From {
			return strings.Compare(a.From, b.From)
		}
		if a.To != b.To {
			return strings.Compare(a.To, b.To)
		}
		if a.File != b.File {
			return strings.Compare(a.File, b.File)
		}
		return a.Line - b.Line
	})

	observedLocs := make(map[diagramEdgePair][]string)
	observedSeen := make(map[diagramEdgePair]map[string]bool)
	for _, oe := range sortedObserved {
		pair := diagramEdgePair{From: oe.From, To: oe.To}
		loc := oe.File
		if oe.Line > 0 {
			loc = fmt.Sprintf("%s:%d", oe.File, oe.Line)
		}
		if observedSeen[pair] == nil {
			observedSeen[pair] = map[string]bool{}
		}
		if loc != "" && !observedSeen[pair][loc] {
			observedSeen[pair][loc] = true
			observedLocs[pair] = append(observedLocs[pair], loc)
		}
	}

	for _, m := range arch.Modules {
		for _, dep := range m.AllowedDependencies {
			if _, ok := moduleSet[dep]; !ok {
				continue
			}
			pair := diagramEdgePair{From: m.ID, To: dep}
			if !hasCheck {
				overlay.Status[pair] = EdgeStatusDeclared
				continue
			}
			if locs, ok := observedLocs[pair]; ok {
				overlay.Status[pair] = EdgeStatusMatched
				overlay.Locations[pair] = locs
				overlay.MatchedCount++
			} else {
				overlay.Status[pair] = EdgeStatusUnused
				overlay.UnusedCount++
			}
		}
	}

	for pair, locs := range observedLocs {
		if declared[pair] {
			continue
		}
		if _, ok := moduleSet[pair.From]; !ok {
			continue
		}
		if _, ok := moduleSet[pair.To]; !ok {
			continue
		}
		overlay.ViolationEdges = append(overlay.ViolationEdges, pair)
		overlay.Status[pair] = EdgeStatusViolation
		overlay.Locations[pair] = locs
		overlay.ViolationEdgeCount++
	}
	slices.SortFunc(overlay.ViolationEdges, func(a, b diagramEdgePair) int {
		if a.From != b.From {
			return strings.Compare(a.From, b.From)
		}
		return strings.Compare(a.To, b.To)
	})

	for _, v := range report.Violations {
		var ownerID string
		if v.File != "" {
			if owner := arch.OwnerFile(v.File); owner != nil {
				ownerID = owner.ID
			}
		} else if v.Location != "" {
			if _, ok := moduleSet[v.Location]; ok {
				ownerID = v.Location
			} else if owner := arch.OwnerDir(v.Location); owner != nil {
				ownerID = owner.ID
			} else if owner := arch.OwnerFile(v.Location); owner != nil {
				ownerID = owner.ID
			}
		}
		if ownerID != "" {
			overlay.ModuleViolations[ownerID] = append(overlay.ModuleViolations[ownerID], v)
		}
	}

	return overlay
}

// diagramLines wraps text by display cell width so CJK descriptions and long identifiers fit inside nodes.
func diagramLines(s string, limit int) []string {
	if limit < 1 {
		limit = 1
	}
	var lines []string
	var line strings.Builder
	width := 0
	for _, c := range s {
		w := 1
		if c > 127 {
			w = 2
		}
		if c == '\n' || width+w > limit {
			lines = append(lines, line.String())
			line.Reset()
			width = 0
		}
		if c != '\n' {
			line.WriteRune(c)
			width += w
		}
	}
	if line.Len() > 0 {
		lines = append(lines, line.String())
	}
	return lines
}
