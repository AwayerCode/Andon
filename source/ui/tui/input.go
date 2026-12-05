package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/AwayerCode/Andon/source/pipeline"
)

const (
	cardTitleLines   = 3
	approxCardHeight = 6 // top border + 1 meta line + 3 wrapped title lines + bottom border
)

type rect struct {
	x1, y1, x2, y2 int
}

func (r rect) contains(x, y int) bool {
	return x >= r.x1 && x <= r.x2 && y >= r.y1 && y <= r.y2
}

type switchHit struct {
	state pipeline.PipelineState
	box   rect
}

type cardHit struct {
	col  int
	task pipeline.Task
	box  rect
}

type boardLayout struct {
	totalW      int
	totalH      int
	boardOuterW int
	panelOuterW int
	panelInnerW int
	panelInnerH int
	colBoxes    []rect
	switches    []switchHit
	refreshBtn  rect
	clearBtn    rect
	cards       []cardHit
}

func (m *Model) maxVisibleCards(total int, panelInnerH int) int {
	avail := panelInnerH - 2 // column header + divider
	if avail < approxCardHeight {
		return 1
	}
	maxVisible := avail / approxCardHeight
	if total > maxVisible && avail >= 2 {
		// Reserve space for scroll indicators (▲ / ▼) so they never clip.
		maxVisible = (avail - 2) / approxCardHeight
	}
	if maxVisible < 1 {
		maxVisible = 1
	}
	return maxVisible
}

func (m *Model) visibleWindow(colIdx int, total int, panelInnerH int) (start, end int) {
	maxVisible := m.maxVisibleCards(total, panelInnerH)
	if colIdx >= 0 && colIdx < len(m.colScroll) {
		start = m.colScroll[colIdx]
	}
	maxStart := total - maxVisible
	if maxStart < 0 {
		maxStart = 0
	}
	if start > maxStart {
		start = maxStart
	}
	if start < 0 {
		start = 0
	}
	end = start + maxVisible
	if end > total {
		end = total
	}
	return start, end
}

func cardLayoutWidth(panelInnerW int) (cardOuterW int, padX int) {
	if panelInnerW <= 22 {
		return maxInt(14, panelInnerW), 0
	}
	return maxInt(16, panelInnerW-2), 1
}

// computeLayout computes exact coordinates for the top ON/PAUSE/OFF switch,
// REFRESH/CLEAR buttons, column scroll hitboxes, and single-click card hitboxes.
func (m *Model) computeLayout(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) boardLayout {
	if m.isCompactLayout() {
		return m.computeCompactLayout(columns, cols)
	}
	return m.computeWideLayout(columns, cols)
}

func (m *Model) computeWideLayout(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) boardLayout {
	if len(columns) == 0 {
		columns = pipeline.DefaultPipeline().Columns()
	}
	n := len(columns)
	totalW := maxInt(80, m.width)
	totalH := maxInt(20, m.height)

	const gap = 1
	minPanelW := 16
	if n <= 4 {
		minPanelW = 19
	}
	panelOuterW := maxInt(minPanelW, (totalW-gap*(n-1))/n)
	boardOuterW := n*panelOuterW + (n-1)*gap
	panelInnerW := panelOuterW - 2
	panelInnerH := maxInt(10, totalH-4) // top bar (1) + column borders (2) + footer (1)
	panelOuterH := panelInnerH + 2

	l := boardLayout{
		totalW:      totalW,
		totalH:      totalH,
		boardOuterW: boardOuterW,
		panelOuterW: panelOuterW,
		panelInnerW: panelInnerW,
		panelInnerH: panelInnerH,
		colBoxes:    make([]rect, n),
	}

	// Top bar ON / PAUSE / OFF switch segments + REFRESH + CLEAR action buttons on y = 0.
	curX := m.topBarControlsStartX(boardOuterW)
	for _, seg := range lineSwitchSegments {
		w := lipgloss.Width(m.renderSwitchSegment(seg))
		l.switches = append(l.switches, switchHit{
			state: seg.state,
			box:   rect{x1: curX, y1: 0, x2: curX + w - 1, y2: 0},
		})
		curX += w + 1
	}
	curX++ // extra visual separation before action buttons
	refreshW := lipgloss.Width(m.renderRefreshButton())
	l.refreshBtn = rect{x1: curX, y1: 0, x2: curX + refreshW - 1, y2: 0}
	curX += refreshW + 1
	clearW := lipgloss.Width(m.renderClearButton())
	l.clearBtn = rect{x1: curX, y1: 0, x2: curX + clearW - 1, y2: 0}

	for c := 0; c < n; c++ {
		cx1 := c * (panelOuterW + gap)
		cx2 := cx1 + panelOuterW - 1
		l.colBoxes[c] = rect{x1: cx1, y1: 1, x2: cx2, y2: 1 + panelOuterH - 1}

		if c >= len(cols) {
			continue
		}
		tasks := cols[c]
		if len(tasks) == 0 {
			continue
		}
		start, end := m.visibleWindow(c, len(tasks), panelInnerH)
		curY := 4 // y=1 border, y=2 header, y=3 divider, y=4 first card
		if start > 0 {
			curY++
		}
		_, padX := cardLayoutWidth(panelInnerW)
		for i := start; i < end; i++ {
			l.cards = append(l.cards, cardHit{
				col:  c,
				task: tasks[i],
				box:  rect{x1: cx1 + 1 + padX, y1: curY, x2: cx2 - 1 - padX, y2: curY + approxCardHeight - 1},
			})
			curY += approxCardHeight
		}
	}

	return l
}

func (m *Model) columnAtX(l boardLayout, x int) int {
	for c := range l.colBoxes {
		if x >= l.colBoxes[c].x1 && x <= l.colBoxes[c].x2 {
			return c
		}
	}
	return -1
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.branchModal != nil {
		switch msg.String() {
		case "q", "ctrl+c":
			return m, m.quitCmd()
		case "enter", "y":
			return m, m.confirmBranchSwitchAndStart()
		case "esc", "n":
			m.branchModal = nil
			m.localNote = "Cancelled switching branch; line stays OFF"
			return m, nil
		}
		return m, nil
	}
	if m.clearModal != nil {
		switch msg.String() {
		case "q", "ctrl+c":
			return m, m.quitCmd()
		case "enter", "y":
			return m, m.confirmClearCmd()
		case "esc", "n":
			m.clearModal = nil
			m.localNote = "Cancelled clear"
			return m, nil
		}
		return m, nil
	}

	switch msg.String() {
	case "q", "ctrl+c":
		return m, m.quitCmd()

	case "esc":
		m.closeAllModals()
		return m, nil

	case "up", "k":
		if m.modalIssue != 0 {
			m.modalScroll++
		} else if m.isCompactLayout() && m.compactScroll > 0 {
			m.compactScroll--
		}
		return m, nil

	case "down", "j":
		if m.modalIssue != 0 && m.modalScroll > 0 {
			m.modalScroll--
		} else if m.isCompactLayout() {
			columns := m.columns()
			cols := m.columnBuckets(columns)
			m.compactScroll++
			m.clampCompactScroll(columns, cols, m.computeCompactLayout(columns, cols))
		}
		return m, nil

	case "pgup":
		if m.modalIssue != 0 {
			m.modalScroll += 10
		}
		return m, nil

	case "pgdown":
		if m.modalIssue != 0 {
			m.modalScroll = maxInt(0, m.modalScroll-10)
		}
		return m, nil

	case "1", "o":
		return m, m.dispatchPipelineState(pipeline.PipelineOn)

	case "2", "p":
		return m, m.dispatchPipelineState(pipeline.PipelinePause)

	case "3", "x":
		return m, m.dispatchPipelineState(pipeline.PipelineOff)

	case "4", "c":
		return m, m.openClearModalCmd()

	case "r":
		return m, m.triggerManualRefresh()

	case "v":
		if !m.hasAnyModal() {
			m.compactMode = !m.compactMode
			m.compactScroll = 0
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	columns := m.columns()
	cols := m.columnBuckets(columns)
	m.clampScrolls(columns, cols)
	l := m.computeLayout(columns, cols)

	// Handle interactive branch-switch or clear confirmation modals first.
	if m.branchModal != nil {
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonRight {
			m.branchModal = nil
			return m, nil
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			_, modalBox, confirmBox, cancelBox := m.buildBranchModal(l.totalW, l.totalH)
			closeBtn := rect{x1: modalBox.x2 - 4, y1: modalBox.y1 + 1, x2: modalBox.x2 - 1, y2: modalBox.y1 + 1}
			switch {
			case confirmBox.x2 >= confirmBox.x1 && confirmBox.contains(msg.X, msg.Y):
				return m, m.confirmBranchSwitchAndStart()
			case cancelBox.contains(msg.X, msg.Y) || closeBtn.contains(msg.X, msg.Y) || !modalBox.contains(msg.X, msg.Y):
				m.branchModal = nil
				m.localNote = "Cancelled switching branch; line stays OFF"
			}
		}
		return m, nil
	}
	if m.clearModal != nil {
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonRight {
			m.clearModal = nil
			return m, nil
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			_, modalBox, confirmBox, cancelBox := m.buildClearModal(l.totalW, l.totalH)
			closeBtn := rect{x1: modalBox.x2 - 4, y1: modalBox.y1 + 1, x2: modalBox.x2 - 1, y2: modalBox.y1 + 1}
			switch {
			case confirmBox.contains(msg.X, msg.Y):
				return m, m.confirmClearCmd()
			case cancelBox.contains(msg.X, msg.Y) || closeBtn.contains(msg.X, msg.Y) || !modalBox.contains(msg.X, msg.Y):
				m.clearModal = nil
				m.localNote = "Cancelled clear"
			}
		}
		return m, nil
	}

	// When inspection modal is open: wheel scrolls logs; click outside, click [×], or right-click closes.
	if m.modalIssue != 0 {
		if msg.Button == tea.MouseButtonWheelUp {
			m.modalScroll += 3
			return m, nil
		}
		if msg.Button == tea.MouseButtonWheelDown {
			m.modalScroll = maxInt(0, m.modalScroll-3)
			return m, nil
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonRight {
			m.modalIssue = 0
			m.modalScroll = 0
			return m, nil
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			_, modalBox := m.buildLogModal(l.totalW, l.totalH)
			closeBtn := rect{x1: modalBox.x2 - 4, y1: modalBox.y1 + 1, x2: modalBox.x2 - 1, y2: modalBox.y1 + 1}
			if !modalBox.contains(msg.X, msg.Y) || closeBtn.contains(msg.X, msg.Y) {
				m.modalIssue = 0
				m.modalScroll = 0
			}
		}
		return m, nil
	}

	// Mouse wheel scrolls whichever column the pointer is hovering over (or vertical compact body).
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		if m.isCompactLayout() {
			if msg.Button == tea.MouseButtonWheelUp && m.compactScroll > 0 {
				m.compactScroll--
			} else if msg.Button == tea.MouseButtonWheelDown {
				m.compactScroll++
			}
			m.clampCompactScroll(columns, cols, l)
			return m, nil
		}
		if c := m.columnAtX(l, msg.X); c >= 0 && c < len(cols) {
			m.ensureColScrollLen(len(columns))
			if msg.Button == tea.MouseButtonWheelUp && m.colScroll[c] > 0 {
				m.colScroll[c]--
			} else if msg.Button == tea.MouseButtonWheelDown {
				maxVisible := m.maxVisibleCards(len(cols[c]), l.panelInnerH)
				if m.colScroll[c] < len(cols[c])-maxVisible {
					m.colScroll[c]++
				}
			}
		}
		return m, nil
	}

	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}

	// 1. Click top bar ON / PAUSE / OFF switch, REFRESH, or CLEAR button.
	for _, sw := range l.switches {
		if sw.box.contains(msg.X, msg.Y) {
			return m, m.dispatchPipelineState(sw.state)
		}
	}
	if l.refreshBtn.contains(msg.X, msg.Y) {
		return m, m.triggerManualRefresh()
	}
	if l.clearBtn.contains(msg.X, msg.Y) {
		return m, m.openClearModalCmd()
	}

	// 2. Single-click any card to open its floating detail / live log modal.
	for _, ch := range l.cards {
		if ch.box.contains(msg.X, msg.Y) {
			m.modalIssue = ch.task.IssueNumber
			m.modalCol = ch.col
			m.modalScroll = 0
			return m, nil
		}
	}

	return m, nil
}
