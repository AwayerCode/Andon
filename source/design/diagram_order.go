package design

import (
	"math"
	"sort"
)

type diagramPosition struct {
	row, col int
}

type diagramLink struct {
	from, to int
}

type diagramRowPair struct {
	upper, lower int
}

type diagramLinkEndpoints struct {
	upper, lower int
}

// diagramOrderState keeps node positions and edge adjacency indexed by dense
// integer IDs so an adjacent swap can evaluate its crossing delta without map lookups.
type diagramOrderState struct {
	nodeID    map[string]int
	positions []diagramPosition
	links     []diagramLink
	incident  [][]int
	onlyU     []int
	onlyV     []int
	bothUV    []int
}

func newDiagramOrderState(rows [][]Module, modules []Module, extraLinks []diagramEdgePair) (*diagramOrderState, [][]int) {
	totalNodes := 0
	for _, rowMods := range rows {
		totalNodes += len(rowMods)
	}
	state := &diagramOrderState{
		nodeID:    make(map[string]int, totalNodes),
		positions: make([]diagramPosition, totalNodes),
		incident:  make([][]int, totalNodes),
	}
	rowIDs := make([][]int, len(rows))
	nextID := 0
	for row, rowMods := range rows {
		ids := make([]int, len(rowMods))
		for col, module := range rowMods {
			id := nextID
			nextID++
			state.nodeID[module.ID] = id
			state.positions[id] = diagramPosition{row: row, col: col}
			ids[col] = id
		}
		rowIDs[row] = ids
	}

	seen := make(map[uint64]bool, totalNodes*2)
	addLink := func(from, to string) {
		fromID, okFrom := state.nodeID[from]
		if !okFrom {
			return
		}
		toID, okTo := state.nodeID[to]
		if !okTo {
			return
		}
		key := (uint64(uint32(fromID)) << 32) | uint64(uint32(toID))
		if seen[key] {
			return
		}
		seen[key] = true
		index := len(state.links)
		state.links = append(state.links, diagramLink{from: fromID, to: toID})
		state.incident[fromID] = append(state.incident[fromID], index)
		if toID != fromID {
			state.incident[toID] = append(state.incident[toID], index)
		}
	}
	for _, module := range modules {
		for _, dependency := range module.AllowedDependencies {
			addLink(module.ID, dependency)
		}
	}
	for _, extra := range extraLinks {
		addLink(extra.From, extra.To)
	}
	return state, rowIDs
}

func edgeDistance(from, to diagramPosition) float64 {
	if from.row == to.row {
		return math.Abs(float64(from.col-to.col)) * 0.4
	}
	return math.Abs(float64(from.col-to.col)) * 0.15
}

func edgeCrosses(left, right diagramLink, positions []diagramPosition) bool {
	a, b := positions[left.from], positions[left.to]
	c, d := positions[right.from], positions[right.to]
	if a.row > b.row {
		a, b = b, a
	}
	if c.row > d.row {
		c, d = d, c
	}
	return a.row == c.row && b.row == d.row && (a.col-c.col)*(b.col-d.col) < 0
}

type diagramFenwick []int

func (tree diagramFenwick) add(index int) {
	for index++; index < len(tree); index += index & -index {
		tree[index]++
	}
}

func (tree diagramFenwick) prefix(index int) int {
	total := 0
	for index++; index > 0; index -= index & -index {
		total += tree[index]
	}
	return total
}

// crossingCount counts strict inversions between two rows in O(n log n).
func crossingCount(links []diagramLinkEndpoints) int {
	if len(links) < 2 {
		return 0
	}
	sort.Slice(links, func(i, j int) bool {
		if links[i].upper != links[j].upper {
			return links[i].upper < links[j].upper
		}
		return links[i].lower < links[j].lower
	})
	columns := 1
	for _, link := range links {
		columns = max(columns, link.lower+1)
	}
	tree := make(diagramFenwick, columns+1)
	crossings, seen := 0, 0
	for _, link := range links {
		crossings += seen - tree.prefix(link.lower)
		tree.add(link.lower)
		seen++
	}
	return crossings
}

func (state *diagramOrderState) fullScore() float64 {
	score := 0.0
	groups := map[diagramRowPair][]diagramLinkEndpoints{}
	for _, link := range state.links {
		from, to := state.positions[link.from], state.positions[link.to]
		score += edgeDistance(from, to)
		if from.row == to.row {
			continue
		}
		if from.row > to.row {
			from, to = to, from
		}
		key := diagramRowPair{upper: from.row, lower: to.row}
		groups[key] = append(groups[key], diagramLinkEndpoints{upper: from.col, lower: to.col})
	}
	for _, links := range groups {
		score += float64(crossingCount(links) * 10)
	}
	return score
}

func (state *diagramOrderState) preparePair(u, v int) {
	state.onlyU = state.onlyU[:0]
	state.onlyV = state.onlyV[:0]
	state.bothUV = state.bothUV[:0]

	for _, idx := range state.incident[u] {
		l := state.links[idx]
		if l.from == v || l.to == v {
			state.bothUV = append(state.bothUV, idx)
		} else {
			state.onlyU = append(state.onlyU, idx)
		}
	}
	for _, idx := range state.incident[v] {
		l := state.links[idx]
		if l.from != u && l.to != u {
			state.onlyV = append(state.onlyV, idx)
		}
	}
}

// evalPairScore computes the distance and crossing terms that can change when u and v swap.
// Crossings between two edges both incident only to u (or both only to v) are invariant under
// an adjacent swap and are excluded from both before and after evaluations.
func (state *diagramOrderState) evalPairScore() float64 {
	positions := state.positions
	links := state.links
	score := 0.0

	for _, idx := range state.onlyU {
		l := links[idx]
		score += edgeDistance(positions[l.from], positions[l.to])
	}
	for _, idx := range state.onlyV {
		l := links[idx]
		score += edgeDistance(positions[l.from], positions[l.to])
	}
	for _, idx := range state.bothUV {
		l := links[idx]
		score += edgeDistance(positions[l.from], positions[l.to])
	}

	for _, left := range state.onlyU {
		ll := links[left]
		for _, right := range state.onlyV {
			if edgeCrosses(ll, links[right], positions) {
				score += 10
			}
		}
	}
	for _, b := range state.bothUV {
		lb := links[b]
		for _, idx := range state.onlyU {
			if edgeCrosses(lb, links[idx], positions) {
				score += 10
			}
		}
		for _, idx := range state.onlyV {
			if edgeCrosses(lb, links[idx], positions) {
				score += 10
			}
		}
	}
	return score
}

func (state *diagramOrderState) swap(u, v int) {
	state.positions[u], state.positions[v] = state.positions[v], state.positions[u]
}

// orderDiagramModules orders modules within each layer to reduce edge crossings while preserving layer order.
func orderDiagramModules(d *Architecture, extraLinks []diagramEdgePair) [][]Module {
	rows := make([][]Module, len(d.Layers))
	layerIdx := make(map[string]int, len(d.Layers))
	for i, layer := range d.Layers {
		if _, exists := layerIdx[layer.ID]; !exists {
			layerIdx[layer.ID] = i
		}
	}
	for _, module := range d.Modules {
		if i, ok := layerIdx[module.Layer]; ok {
			rows[i] = append(rows[i], module)
		}
	}
	state, rowIDs := newDiagramOrderState(rows, d.Modules, extraLinks)
	for pass := 0; pass < 12; pass++ {
		changed := false
		for row := range rows {
			ids := rowIDs[row]
			modRow := rows[row]
			for col := 0; col+1 < len(modRow); col++ {
				u, v := ids[col], ids[col+1]
				if len(state.incident[u]) == 0 && len(state.incident[v]) == 0 {
					continue
				}
				state.preparePair(u, v)
				before := state.evalPairScore()
				state.swap(u, v)
				after := state.evalPairScore()
				if after < before-0.001 {
					modRow[col], modRow[col+1] = modRow[col+1], modRow[col]
					ids[col], ids[col+1] = v, u
					changed = true
				} else {
					state.swap(u, v)
				}
			}
		}
		if !changed {
			break
		}
	}
	return rows
}
