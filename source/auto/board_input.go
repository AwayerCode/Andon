package auto

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

const (
	approxCardHeight = 5
	doubleClickGap   = 450 * time.Millisecond
)

type rect struct {
	x1, y1, x2, y2 int
}

func (r rect) contains(x, y int) bool {
	return x >= r.x1 && x <= r.x2 && y >= r.y1 && y <= r.y2
}

type buttonHit struct {
	id  string
	box rect
}

type cardHit struct {
	col    int
	rowIdx int
	item   BoardItem
	box    rect
}

type boardLayout struct {
	totalW      int
	totalH      int
	panelOuterW int
	panelInnerW int
	panelInnerH int
	colBoxes    [numColumns]rect
	autoBadge   rect
	buttons     []buttonHit
	cards       []cardHit
}

func (m *BoardModel) visibleWindow(colIdx int, total int, panelInnerH int) (start, end int) {
	maxVisible := (panelInnerH - 2) / approxCardHeight
	if maxVisible < 1 {
		maxVisible = 1
	}
	cur := m.rowCursor[colIdx]
	if cur >= maxVisible {
		start = cur - maxVisible + 1
	}
	end = start + maxVisible
	if end > total {
		end = total
	}
	return start, end
}

// computeLayout computes exact single-line-safe cell coordinates for the top AUTO badge,
// columns, cards, and bottom clickable action buttons so rendering and mouse clicks never drift.
func (m *BoardModel) computeLayout(cols [numColumns][]BoardItem) boardLayout {
	totalW := maxInt(80, m.width)
	totalH := maxInt(20, m.height)

	const gap = 1
	panelOuterW := maxInt(19, (totalW-gap*(numColumns-1))/numColumns)
	panelInnerW := panelOuterW - 2
	panelInnerH := maxInt(10, totalH-5)
	panelOuterH := panelInnerH + 2

	prefixW := lipgloss.Width(m.headerPrefix(totalW))
	badgeW := lipgloss.Width(m.renderAutoBadge())

	l := boardLayout{
		totalW:      totalW,
		totalH:      totalH,
		panelOuterW: panelOuterW,
		panelInnerW: panelInnerW,
		panelInnerH: panelInnerH,
		autoBadge:   rect{x1: prefixW, y1: 0, x2: prefixW + badgeW - 1, y2: 0},
	}

	for c := 0; c < numColumns; c++ {
		cx1 := c * (panelOuterW + gap)
		cx2 := cx1 + panelOuterW - 1
		l.colBoxes[c] = rect{x1: cx1, y1: 1, x2: cx2, y2: 1 + panelOuterH - 1}

		items := cols[c]
		if len(items) == 0 {
			continue
		}
		start, end := m.visibleWindow(c, len(items), panelInnerH)
		curY := 4 // y=1 border, y=2 header, y=3 divider, y=4 first card
		if start > 0 {
			curY++
		}
		for i := start; i < end; i++ {
			l.cards = append(l.cards, cardHit{
				col:    c,
				rowIdx: i,
				item:   items[i],
				box:    rect{x1: cx1 + 2, y1: curY, x2: cx2 - 2, y2: curY + approxCardHeight - 1},
			})
			curY += approxCardHeight
		}
	}

	// Strict single-line layout:
	// y=0: topBar, y=1..panelOuterH: columns, y=panelOuterH+1: statusLine, y=panelOuterH+2: actionBar
	btnY := 1 + panelOuterH + 1
	curX := 1
	for _, spec := range actionButtons {
		w := lipgloss.Width(spec.label)
		l.buttons = append(l.buttons, buttonHit{
			id:  spec.id,
			box: rect{x1: curX, y1: btnY, x2: curX + w - 1, y2: btnY},
		})
		curX += w + 2
	}

	return l
}

func (m *BoardModel) columnAtX(l boardLayout, x int) int {
	for c := 0; c < numColumns; c++ {
		if x >= l.colBoxes[c].x1 && x <= l.colBoxes[c].x2 {
			return c
		}
	}
	return -1
}

func (m *BoardModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		m.cancelAllWorkers()
		return m, tea.Quit

	case "esc":
		m.showLogs = false
		return m, nil

	case "enter":
		if _, ok := m.selectedItem(); ok {
			m.showLogs = !m.showLogs
		}
		return m, nil

	case "left", "h":
		if !m.showLogs && m.colCursor > 0 {
			m.colCursor--
			m.clampCursors(m.columnBuckets())
		}
		return m, nil

	case "right", "l":
		if !m.showLogs && m.colCursor < numColumns-1 {
			m.colCursor++
			m.clampCursors(m.columnBuckets())
		}
		return m, nil

	case "up", "k":
		if !m.showLogs && m.rowCursor[m.colCursor] > 0 {
			m.rowCursor[m.colCursor]--
		}
		return m, nil

	case "down", "j":
		if !m.showLogs {
			cols := m.columnBuckets()
			if m.rowCursor[m.colCursor] < len(cols[m.colCursor])-1 {
				m.rowCursor[m.colCursor]++
			}
		}
		return m, nil

	case "a":
		return m, m.toggleAuto()

	case "r":
		if !m.scanning {
			m.scanning = true
			m.statusNote = "Refreshing GitHub..."
			return m, m.scanCmd()
		}
		return m, nil

	case "d":
		return m, m.dispatchSelected()

	case "s":
		m.stopSelected()
		return m, nil

	case "c":
		return m, m.closeSelected()
	}
	return m, nil
}

func (m *BoardModel) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.showLogs {
		if msg.Action == tea.MouseActionPress && (msg.Button == tea.MouseButtonLeft || msg.Button == tea.MouseButtonRight) {
			m.showLogs = false
		}
		return m, nil
	}

	cols := m.columnBuckets()
	m.clampCursors(cols)
	l := m.computeLayout(cols)

	// Mouse wheel scrolls the column under the pointer.
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		if c := m.columnAtX(l, msg.X); c >= 0 {
			m.colCursor = c
			if msg.Button == tea.MouseButtonWheelUp && m.rowCursor[c] > 0 {
				m.rowCursor[c]--
			} else if msg.Button == tea.MouseButtonWheelDown && m.rowCursor[c] < len(cols[c])-1 {
				m.rowCursor[c]++
			}
		}
		return m, nil
	}

	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}

	// 1. Click AUTO: ON/OFF badge on top bar.
	if l.autoBadge.contains(msg.X, msg.Y) {
		m.lastClickIssue = 0
		return m, m.toggleAuto()
	}

	// 2. Click bottom action buttons.
	for _, btn := range l.buttons {
		if btn.box.contains(msg.X, msg.Y) {
			m.lastClickIssue = 0
			return m.handleButtonClick(btn.id)
		}
	}

	// 3. Click card to select (double-click same card in same column to open logs/details).
	for _, ch := range l.cards {
		if ch.box.contains(msg.X, msg.Y) {
			m.colCursor = ch.col
			m.rowCursor[ch.col] = ch.rowIdx
			now := time.Now()
			if m.lastClickIssue == ch.item.IssueNumber && m.lastClickCol == ch.col && now.Sub(m.lastClickAt) <= doubleClickGap {
				m.lastClickIssue = 0
				m.showLogs = true
				return m, nil
			}
			m.lastClickCol = ch.col
			m.lastClickIssue = ch.item.IssueNumber
			m.lastClickAt = now
			return m, nil
		}
	}

	// 4. Click empty area inside a column to focus that column.
	for c := 0; c < numColumns; c++ {
		if l.colBoxes[c].contains(msg.X, msg.Y) {
			m.colCursor = c
			m.clampCursors(cols)
			return m, nil
		}
	}

	return m, nil
}

func (m *BoardModel) handleButtonClick(id string) (tea.Model, tea.Cmd) {
	switch id {
	case "start":
		return m, m.dispatchSelected()
	case "stop":
		m.stopSelected()
		return m, nil
	case "close":
		return m, m.closeSelected()
	case "logs":
		if _, ok := m.selectedItem(); ok {
			m.showLogs = true
		}
		return m, nil
	case "refresh":
		if !m.scanning {
			m.scanning = true
			m.statusNote = "Refreshing GitHub..."
			return m, m.scanCmd()
		}
		return m, nil
	default:
		return m, nil
	}
}
