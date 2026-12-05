package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	compactMaxPanelWidth = 48
	compactHeaderLines   = 3
	compactFooterLines   = 1
)

type compactVirtualCard struct {
	col       int
	task      pipeline.Task
	startLine int
	endLine   int
}

func (m *Model) compactMetrics() (totalW, totalH, panelOuterW, bodyH int) {
	totalW = maxInt(minCompactWidth, m.width)
	panelOuterW = totalW
	if panelOuterW > compactMaxPanelWidth {
		panelOuterW = compactMaxPanelWidth
	}
	totalH = maxInt(14, m.height)
	bodyH = maxInt(4, totalH-compactHeaderLines-compactFooterLines)
	return totalW, totalH, panelOuterW, bodyH
}

func (m *Model) clampCompactScroll(columns []pipeline.ColumnSpec, cols [][]pipeline.Task, l boardLayout) {
	virtualLines, _ := m.buildCompactVirtualLines(columns, cols, l.panelOuterW)
	maxScroll := maxInt(0, len(virtualLines)-l.panelInnerH)
	if m.compactScroll < 0 {
		m.compactScroll = 0
	} else if m.compactScroll > maxScroll {
		m.compactScroll = maxScroll
	}
}

// computeCompactLayout computes pixel-exact hitboxes for the 3-line compact header
// and vertically stacked, scrollable station item rows.
func (m *Model) computeCompactLayout(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) boardLayout {
	totalW, totalH, panelOuterW, bodyH := m.compactMetrics()
	panelInnerW := maxInt(10, panelOuterW-2)

	l := boardLayout{
		totalW:      totalW,
		totalH:      totalH,
		boardOuterW: panelOuterW,
		panelOuterW: panelOuterW,
		panelInnerW: panelInnerW,
		panelInnerH: bodyH,
	}

	// y = 1: ON  PAUSE  OFF
	curX := 1
	for _, seg := range lineSwitchSegments {
		w := lipgloss.Width(m.renderSwitchSegment(seg))
		l.switches = append(l.switches, switchHit{
			state: seg.state,
			box:   rect{x1: curX, y1: 1, x2: curX + w - 1, y2: 1},
		})
		curX += w + 1
	}

	// y = 2: REFRESH  CLEAR
	curX = 1
	refreshW := lipgloss.Width(m.renderRefreshButton())
	l.refreshBtn = rect{x1: curX, y1: 2, x2: curX + refreshW - 1, y2: 2}
	curX += refreshW + 1
	clearW := lipgloss.Width(m.renderClearButton())
	l.clearBtn = rect{x1: curX, y1: 2, x2: curX + clearW - 1, y2: 2}

	virtualLines, virtualCards := m.buildCompactVirtualLines(columns, cols, panelOuterW)
	maxScroll := maxInt(0, len(virtualLines)-bodyH)
	scroll := minInt(maxInt(0, m.compactScroll), maxScroll)
	visStart := scroll
	visEnd := minInt(len(virtualLines), scroll+bodyH)

	for _, vc := range virtualCards {
		clampedStart := maxInt(vc.startLine, visStart)
		clampedEnd := minInt(vc.endLine, visEnd-1)
		if clampedStart > clampedEnd {
			continue
		}
		y1 := compactHeaderLines + (clampedStart - visStart)
		y2 := compactHeaderLines + (clampedEnd - visStart)
		l.cards = append(l.cards, cardHit{
			col:  vc.col,
			task: vc.task,
			box:  rect{x1: 1, y1: y1, x2: panelOuterW - 2, y2: y2},
		})
	}

	return l
}

func (m *Model) renderCompactView(columns []pipeline.ColumnSpec, cols [][]pipeline.Task, l boardLayout) string {
	var out []string
	out = append(out, m.renderCompactHeaderLines(l.panelOuterW)...)

	virtualLines, _ := m.buildCompactVirtualLines(columns, cols, l.panelOuterW)
	maxScroll := maxInt(0, len(virtualLines)-l.panelInnerH)
	scroll := minInt(maxInt(0, m.compactScroll), maxScroll)
	m.compactScroll = scroll

	visEnd := minInt(len(virtualLines), scroll+l.panelInnerH)
	if scroll < visEnd {
		out = append(out, virtualLines[scroll:visEnd]...)
	}
	for i := visEnd - scroll; i < l.panelInnerH; i++ {
		out = append(out, "")
	}

	out = append(out, m.renderCompactFooterLine(l.panelOuterW))
	return strings.Join(out, "\n")
}

func (m *Model) renderCompactHeaderLines(panelOuterW int) []string {
	repoLabel := m.repoDisplayLabel()
	version := strings.TrimSpace(shared.BuildInfo().Version)

	avail := maxInt(0, panelOuterW-1)
	var line0 string
	if version != "" && lipgloss.Width(repoLabel)+2+lipgloss.Width(version) <= avail {
		gap := maxInt(2, avail-lipgloss.Width(repoLabel)-lipgloss.Width(version))
		line0 = " " + styleHeaderTitle.Render(repoLabel) + strings.Repeat(" ", gap) + styleMuted.Render(version)
	} else {
		line0 = " " + styleHeaderTitle.Render(truncateText(repoLabel, avail))
	}

	var swParts []string
	for _, seg := range lineSwitchSegments {
		swParts = append(swParts, m.renderSwitchSegment(seg))
	}
	line1 := " " + strings.Join(swParts, " ")
	line2 := " " + m.renderRefreshButton() + " " + m.renderClearButton()

	return []string{line0, line1, line2}
}

func (m *Model) renderCompactFooterLine(panelOuterW int) string {
	statusText := m.effectiveStatusText()

	const quitHint = "[q]"
	hintW := lipgloss.Width(quitHint)
	availForBoth := panelOuterW - 1 - hintW - 1
	if availForBoth >= 8 {
		leftStatus := truncateText(statusText, availForBoth)
		gapW := maxInt(1, panelOuterW-1-lipgloss.Width(leftStatus)-hintW)
		return " " + styleMuted.Render(leftStatus) + strings.Repeat(" ", gapW) + styleMuted.Render(quitHint)
	}
	leftStatus := truncateText(statusText, maxInt(0, panelOuterW-1))
	return " " + styleMuted.Render(leftStatus)
}

func (m *Model) buildCompactVirtualLines(columns []pipeline.ColumnSpec, cols [][]pipeline.Task, panelOuterW int) ([]string, []compactVirtualCard) {
	var virtualLines []string
	var virtualCards []compactVirtualCard

	for c, col := range columns {
		var tasks []pipeline.Task
		if c < len(cols) {
			tasks = cols[c]
		}
		isDone := col.ID == pipeline.StageDone
		boxStr := m.renderCompactStation(col, tasks, panelOuterW)
		boxLines := strings.Split(boxStr, "\n")
		boxStart := len(virtualLines)
		virtualLines = append(virtualLines, boxLines...)

		if len(tasks) == 0 {
			continue
		}
		for i, t := range tasks {
			var startLine, endLine int
			if isDone {
				startLine = boxStart + 3 + i
				endLine = startLine
			} else {
				startLine = boxStart + 3 + i*2
				endLine = startLine + 1
			}
			virtualCards = append(virtualCards, compactVirtualCard{
				col:       c,
				task:      t,
				startLine: startLine,
				endLine:   endLine,
			})
		}
	}

	return virtualLines, virtualCards
}

func (m *Model) renderCompactStation(col pipeline.ColumnSpec, tasks []pipeline.Task, panelOuterW int) string {
	panelInnerW := maxInt(10, panelOuterW-2)
	dividerW := maxInt(1, panelInnerW-2)
	badgeStr := styleCountBadge.Render(fmt.Sprintf("%d", len(tasks)))
	maxTitleW := maxInt(1, dividerW-lipgloss.Width(badgeStr)-1)
	titleStr := styleColTitle.Render(truncateText(columnTitle(col), maxTitleW))
	headerGap := maxInt(1, dividerW-lipgloss.Width(titleStr)-lipgloss.Width(badgeStr))
	header := " " + titleStr + strings.Repeat(" ", headerGap) + badgeStr

	isDone := col.ID == pipeline.StageDone
	bodyLines := []string{header}
	if len(tasks) > 0 {
		bodyLines = append(bodyLines, " "+styleMuted.Render(strings.Repeat("─", dividerW)))
		for _, t := range tasks {
			if isDone {
				idRaw := fmt.Sprintf("#%d", t.IssueNumber)
				idW := lipgloss.Width(idRaw)
				var row string
				if dividerW > idW+1 {
					titlePart := truncateText(t.IssueTitle, dividerW-idW-1)
					row = " " + styleCardID.Render(idRaw) + " " + styleCardTitle.Render(titlePart)
				} else {
					row = " " + styleCardID.Render(truncateText(idRaw, dividerW))
				}
				bodyLines = append(bodyLines, row)
				continue
			}

			w, running := m.active[t.IssueNumber]
			idRaw := fmt.Sprintf("#%d", t.IssueNumber)
			metaLine := " " + styleCardID.Render(truncateText(idRaw, dividerW))
			if pill := renderCardStatusPill(col.ID, t, w, running, m.now); pill != "" {
				idW := lipgloss.Width(idRaw)
				if dividerW-idW-lipgloss.Width(pill) < 1 {
					if label, style, ok := cardStatusPillSpec(col.ID, t, w, running, m.now); ok {
						pill = style.Padding(0, 0).Render(label)
					}
				}
				if pad := dividerW - idW - lipgloss.Width(pill); pad >= 1 {
					metaLine = " " + styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
				}
			}
			titleLine := " " + styleCardTitle.Render(truncateText(t.IssueTitle, dividerW))
			bodyLines = append(bodyLines, metaLine, titleLine)
		}
	}

	return lipgloss.NewStyle().
		Width(panelInnerW).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorSurfaceBorder).
		Render(strings.Join(bodyLines, "\n"))
}
