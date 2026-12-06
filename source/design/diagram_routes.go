package design

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

func routeDiagram(d *Architecture, layout diagramLayout) []viewEdge {
	v := layout.View
	nodes, layerNodes, rowOf := layout.Nodes, layout.Layers, layout.RowOf
	sameCount, columns := layout.SameCount, layout.Columns
	overlay := layout.Overlay
	lane := 0

	for _, l := range d.Layers {
		for _, to := range l.AllowedDependencies {
			a, okA := layerNodes[l.ID]
			b, okB := layerNodes[to]
			if !okA || !okB {
				continue
			}
			x := v.BandX - 20 - lane*14
			sy, ty := a.Y+60, b.Y+60
			v.Edges = append(v.Edges, viewEdge{
				From: l.ID,
				To:   to,
				Path: fmt.Sprintf("M %d %d H %d V %d H %d", v.BandX, sy, x, ty, v.BandX),
				Kind: "layer",
			})
			lane++
		}
	}

	type routedPair struct {
		from   string
		to     string
		status string
		locs   []string
	}
	var moduleEdges []routedPair
	seen := map[diagramEdgePair]bool{}
	addModuleEdge := func(from, to string) {
		if _, ok := nodes[from]; !ok {
			return
		}
		if _, ok := nodes[to]; !ok {
			return
		}
		pair := diagramEdgePair{From: from, To: to}
		if seen[pair] {
			return
		}
		seen[pair] = true
		status := overlay.Status[pair]
		if status == "" {
			status = EdgeStatusDeclared
		}
		moduleEdges = append(moduleEdges, routedPair{
			from:   from,
			to:     to,
			status: status,
			locs:   overlay.Locations[pair],
		})
	}
	for _, m := range d.Modules {
		for _, dep := range m.AllowedDependencies {
			addModuleEdge(m.ID, dep)
		}
	}
	for _, pair := range overlay.ViolationEdges {
		addModuleEdge(pair.From, pair.To)
	}

	// Distinct ports ordered by the other endpoint avoid shared arrowheads and stems.
	incoming, outgoing := map[string][]string{}, map[string][]string{}
	for _, edge := range moduleEdges {
		outgoing[edge.from] = append(outgoing[edge.from], edge.to)
		incoming[edge.to] = append(incoming[edge.to], edge.from)
	}
	for _, ports := range []map[string][]string{incoming, outgoing} {
		for _, ids := range ports {
			sort.SliceStable(ids, func(i, j int) bool {
				ni, nj := nodes[ids[i]], nodes[ids[j]]
				if ni.X != nj.X {
					return ni.X < nj.X
				}
				if ni.Y != nj.Y {
					return ni.Y < nj.Y
				}
				return ids[i] < ids[j]
			})
		}
	}

	outIndexMap := make(map[diagramEdgePair]int, len(moduleEdges))
	for from, ids := range outgoing {
		for i, id := range ids {
			outIndexMap[diagramEdgePair{From: from, To: id}] = i
		}
	}
	inIndexMap := make(map[diagramEdgePair]int, len(moduleEdges))
	for to, ids := range incoming {
		for i, id := range ids {
			inIndexMap[diagramEdgePair{From: id, To: to}] = i
		}
	}

	sameLane := make([]int, len(d.Layers))
	gapUse := make([]int, columns+1)
	for _, edge := range moduleEdges {
		a, b := nodes[edge.from], nodes[edge.to]
		ar, br := rowOf[edge.from], rowOf[edge.to]
		pair := diagramEdgePair{From: edge.from, To: edge.to}
		outIndex := outIndexMap[pair]
		inIndex, hasIn := inIndexMap[pair]
		inIDs := incoming[edge.to]
		tx := b.X + b.Width/2
		if hasIn {
			tx = b.X + 20 + (b.Width-40)*(inIndex+1)/(len(inIDs)+1)
		}
		// Reserve the left bottom ports for same-row arrivals, the right for departures.
		sx := a.X + 84 + (a.Width-104)*(outIndex+1)/(len(outgoing[edge.from])+1)
		sy, ty := a.Y+a.Height, b.Y
		svgPath := ""
		if ar == br {
			// Same-layer dependencies occupy only this layer's lower routing strip.
			ty = b.Y + b.Height
			tx = b.X + 12 + 60*(inIndex+1)/(len(incoming[edge.to])+1)
			lower := sy + 18 + sameLane[ar]*14
			svgPath = fmt.Sprintf("M %d %d V %d H %d V %d", sx, sy, lower, tx, ty)
			sameLane[ar]++
		} else {
			direction := 1
			if ar > br {
				direction = -1
				sy = a.Y
				ty = b.Y + b.Height
			}
			if ar-br == 1 || br-ar == 1 {
				// Adjacent rows use orthogonal paths, matching the architecture overview.
				middle := (sy + ty) / 2
				svgPath = fmt.Sprintf("M %d %d V %d H %d V %d", sx, sy, middle, tx, ty)
			} else {
				// All rows share module columns. Their gutters are obstacle-free, even across skipped rows.
				chosen, best := 0, math.MaxFloat64
				for k := 0; k <= columns; k++ {
					x := v.BandX + 28 + k*280
					score := math.Abs(float64(sx-x)) + math.Abs(float64(tx-x)) + float64(gapUse[k]*60)
					if score < best {
						best = score
						chosen = k
					}
				}
				x := v.BandX + 28 + chosen*280 + (gapUse[chosen]%5-2)*6
				gapUse[chosen]++
				var startY, endY int
				if direction > 0 {
					startY = sy + 46 + sameCount[ar]*14 + min(outIndex, 10)*6
					endY = ty - (30 + min(inIndex, 10)*6)
				} else {
					startY = layerNodes[a.Layer].Y - (22 + min(outIndex, 10)*6)
					endY = ty + 30 + sameCount[br]*14 + min(inIndex, 10)*6
				}
				svgPath = fmt.Sprintf("M %d %d V %d H %d V %d H %d V %d", sx, sy, startY, x, endY, tx, ty)
			}
		}
		v.Edges = append(v.Edges, viewEdge{
			From:             edge.from,
			To:               edge.to,
			Path:             svgPath,
			Kind:             "module",
			Status:           edge.status,
			Locations:        edge.locs,
			LocationsSummary: strings.Join(edge.locs, ", "),
		})
	}
	return v.Edges
}
