package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/AwayerCode/Andon/source/pipeline"
)

const (
	compactCardHeight = 3 // top border + 1 status-first line (#ID + pill) + bottom border
)

type cardLayoutMetrics struct {
	bordered   bool
	cardOuterW int
	padX       int
	cardHeight int
}

func cardMetrics(panelInnerW int) cardLayoutMetrics {
	if panelInnerW >= 12 {
		padX := 0
		if panelInnerW >= 18 {
			padX = 1
		}
		return cardLayoutMetrics{
			bordered:   true,
			cardOuterW: panelInnerW - 2*padX,
			padX:       padX,
			cardHeight: compactCardHeight,
		}
	}
	return cardLayoutMetrics{
		bordered:   false,
		cardOuterW: maxInt(1, panelInnerW),
		padX:       0,
		cardHeight: 1,
	}
}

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
	colGap      int
	panelOuterW int
	panelInnerW int
	panelInnerH int
	colBoxes    []rect
	topBar      string
	switches    []switchHit
	refreshBtn  rect
	clearBtn    rect
	cards       []cardHit
}

func (m *Model) boardDimensions(n int) (totalW, totalH, colGap, panelOuterW, panelInnerW, panelInnerH int) {
	if n < 1 {
		n = 1
	}
	totalW = m.width
	if totalW <= 0 {
		totalW = 120
	}
	minTotalW := n * 4
	if totalW < minTotalW {
		totalW = minTotalW
	}
	totalH = m.height
	if totalH <= 0 {
		totalH = 24
	}
	if totalH < 10 {
		totalH = 10
	}

	colGap = 1
	if totalW < n*12+(n-1) {
		colGap = 0
	}
	panelOuterW = maxInt(4, (totalW-colGap*(n-1))/n)
	panelInnerW = maxInt(2, panelOuterW-2)
	panelInnerH = maxInt(6, totalH-4) // top bar (1) + column borders (2) + footer (1)
	return totalW, totalH, colGap, panelOuterW, panelInnerW, panelInnerH
}

func (m *Model) maxVisibleCards(total int, panelInnerH int, cardHeight int) int {
	if cardHeight < 1 {
		cardHeight = 1
	}
	avail := panelInnerH - 2 // column header + divider
	if avail < cardHeight {
		return 1
	}
	maxVisible := avail / cardHeight
	if total > maxVisible && avail >= 2 {
		// Reserve space for scroll indicators (▲ / ▼) so they never clip.
		maxVisible = (avail - 2) / cardHeight
	}
	if maxVisible < 1 {
		maxVisible = 1
	}
	return maxVisible
}

func (m *Model) visibleWindow(colIdx int, total int, panelInnerH int, cardHeight int) (start, end int) {
	maxVisible := m.maxVisibleCards(total, panelInnerH, cardHeight)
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

// computeLayout computes exact coordinates for the top ON/PAUSE/OFF switch,
// REFRESH/CLEAR buttons, column scroll hitboxes, and single-click card hitboxes.
func (m *Model) computeLayout(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) boardLayout {
	return m.computeWideLayout(columns, cols)
}

func (m *Model) computeWideLayout(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) boardLayout {
	ensureStyles()
	if len(columns) == 0 {
		columns = pipeline.DefaultPipeline().Columns()
	}
	n := len(columns)
	totalW, totalH, colGap, panelOuterW, panelInnerW, panelInnerH := m.boardDimensions(n)
	boardOuterW := n*panelOuterW + (n-1)*colGap
	panelOuterH := panelInnerH + 2
	cm := cardMetrics(panelInnerW)

	l := boardLayout{
		totalW:      totalW,
		totalH:      totalH,
		boardOuterW: boardOuterW,
		colGap:      colGap,
		panelOuterW: panelOuterW,
		panelInnerW: panelInnerW,
		panelInnerH: panelInnerH,
		colBoxes:    make([]rect, n),
	}

	// Top bar ON / PAUSE / OFF switch segments + REFRESH + CLEAR action buttons on y = 0.
	ctrlBar := m.buildTopBarControls(boardOuterW)
	controlsW := lipgloss.Width(ctrlBar.rendered)
	midGap := 3
	if boardOuterW-controlsW < 18 {
		midGap = 1
	}
	left := m.topBarLeftRendered(boardOuterW, controlsW, midGap)
	curX := 0
	if left == "" {
		l.topBar = ctrlBar.rendered
	} else {
		l.topBar = left + strings.Repeat(" ", midGap) + ctrlBar.rendered
		curX = lipgloss.Width(left) + midGap
	}
	for i, seg := range lineSwitchSegments {
		w := ctrlBar.switchWidths[i]
		l.switches = append(l.switches, switchHit{
			state: seg.state,
			box:   rect{x1: curX, y1: 0, x2: curX + w - 1, y2: 0},
		})
		curX += w
		if i < len(lineSwitchSegments)-1 {
			curX += ctrlBar.switchGap
		}
	}
	curX += ctrlBar.actionGap
	l.refreshBtn = rect{x1: curX, y1: 0, x2: curX + ctrlBar.refreshW - 1, y2: 0}
	curX += ctrlBar.refreshW + ctrlBar.switchGap
	l.clearBtn = rect{x1: curX, y1: 0, x2: curX + ctrlBar.clearW - 1, y2: 0}

	for c := 0; c < n; c++ {
		cx1 := c * (panelOuterW + colGap)
		cx2 := cx1 + panelOuterW - 1
		l.colBoxes[c] = rect{x1: cx1, y1: 1, x2: cx2, y2: 1 + panelOuterH - 1}

		if c >= len(cols) {
			continue
		}
		tasks := cols[c]
		if len(tasks) == 0 {
			continue
		}
		start, end := m.visibleWindow(c, len(tasks), panelInnerH, cm.cardHeight)
		curY := 4 // y=1 border, y=2 header, y=3 divider, y=4 first card
		if start > 0 {
			curY++
		}
		for i := start; i < end; i++ {
			l.cards = append(l.cards, cardHit{
				col:  c,
				task: tasks[i],
				box:  rect{x1: cx1 + 1 + cm.padX, y1: curY, x2: cx2 - 1 - cm.padX, y2: curY + cm.cardHeight - 1},
			})
			curY += cm.cardHeight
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
		}
		return m, nil

	case "down", "j":
		if m.modalIssue != 0 && m.modalScroll > 0 {
			m.modalScroll--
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

	case "u":
		if m.modalIssue != 0 {
			return m, m.unblockModalIssueCmd(m.modalIssue)
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	// Return immediately on motion, release, and unhandled buttons before
	// computing column buckets, clamping scrolls, or building layout hitboxes.
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}
	switch msg.Button {
	case tea.MouseButtonLeft, tea.MouseButtonRight, tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
	default:
		return m, nil
	}
	if msg.Button == tea.MouseButtonRight && !m.hasAnyModal() {
		return m, nil
	}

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
			m.closeLogModal()
			return m, nil
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			_, modalBox, retryBtn := m.buildLogModal(l.totalW, l.totalH)
			if retryBtn.x2 >= retryBtn.x1 && retryBtn.contains(msg.X, msg.Y) {
				return m, m.unblockModalIssueCmd(m.modalIssue)
			}
			closeBtn := rect{x1: modalBox.x2 - 4, y1: modalBox.y1 + 1, x2: modalBox.x2 - 1, y2: modalBox.y1 + 1}
			if !modalBox.contains(msg.X, msg.Y) || closeBtn.contains(msg.X, msg.Y) {
				m.closeLogModal()
			}
		}
		return m, nil
	}

	// Mouse wheel scrolls whichever column the pointer is hovering over.
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		if c := m.columnAtX(l, msg.X); c >= 0 && c < len(cols) {
			m.ensureColScrollLen(len(columns))
			if msg.Button == tea.MouseButtonWheelUp && m.colScroll[c] > 0 {
				m.colScroll[c]--
			} else if msg.Button == tea.MouseButtonWheelDown {
				cm := cardMetrics(l.panelInnerW)
				maxVisible := m.maxVisibleCards(len(cols[c]), l.panelInnerH, cm.cardHeight)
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
			return m, m.openLogModal(ch.task.IssueNumber, ch.col)
		}
	}

	return m, nil
}
