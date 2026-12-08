package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

var (
	colorTodo       = lipgloss.Color("250")
	colorInProgress = lipgloss.Color("39")
	colorBlock      = lipgloss.Color("196")
	colorDone       = lipgloss.Color("42")

	colorStageDesign    = lipgloss.Color("141")
	colorStageImplement = lipgloss.Color("39")
	colorStageVerify    = lipgloss.Color("220")

	colorMuted    = lipgloss.Color("244")
	colorBorder   = lipgloss.Color("238")
	colorFocus    = lipgloss.Color("81")
	colorWarn     = lipgloss.Color("214")
	colorDanger   = lipgloss.Color("196")
	colorSuccess  = lipgloss.Color("42")
	colorUpstream = lipgloss.Color("141")
	colorDown     = lipgloss.Color("42")
	colorWorker   = lipgloss.Color("117")

	headerTitleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231"))
	mutedStyle        = lipgloss.NewStyle().Foreground(colorMuted)
	warnStyle         = lipgloss.NewStyle().Bold(true).Foreground(colorWarn)
	dangerStyle       = lipgloss.NewStyle().Bold(true).Foreground(colorDanger)
	successStyle      = lipgloss.NewStyle().Bold(true).Foreground(colorSuccess)
	workerBadgeStyle  = lipgloss.NewStyle().Bold(true).Foreground(colorWorker)
	noticeStyle       = lipgloss.NewStyle().Bold(true).Foreground(colorSuccess)
	errorBannerStyle  = lipgloss.NewStyle().Bold(true).Foreground(colorDanger)
	footerStyle       = lipgloss.NewStyle().Foreground(colorMuted)
	activeTabStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("25")).Padding(0, 1)
	inactiveTabStyle  = lipgloss.NewStyle().Foreground(colorMuted).Padding(0, 1)
	actionBtnStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("28")).Padding(0, 1)
	promoteBtnStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("62")).Padding(0, 1)
	jumpBtnStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("31")).Padding(0, 1)
	okBadgeStyle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("28")).Padding(0, 1)
	driftBadgeStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("160")).Padding(0, 1)
	missingBadgeStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("240")).Padding(0, 1)
)

// View renders the active tab, top tab/status bar, optional modal, and footer.
func (m Model) View() string {
	width := m.width
	if width <= 0 {
		width = defaultBoardWidth
	}

	var sections []string
	sections = append(sections, m.renderTopBar(width))

	if banner := m.renderBanner(width); banner != "" {
		sections = append(sections, banner)
	}

	switch m.mode {
	case modeTaskDetail:
		sections = append(sections, m.renderTaskDetailModal(width))
	case modeAddAgent:
		sections = append(sections, m.renderAddAgentModal(width))
	case modeDismissConfirm:
		sections = append(sections, m.renderDismissConfirmModal(width))
	default:
		switch m.activeTab {
		case TabAgents:
			sections = append(sections, m.renderAgentsTab(width))
		case TabDesign:
			sections = append(sections, m.renderDesignTab(width))
		default:
			sections = append(sections, m.renderTasksTab(width))
		}
	}

	sections = append(sections, m.renderFooter(width))
	return strings.Join(sections, "\n")
}

func (m Model) renderTopBar(width int) string {
	tabParts := make([]string, 0, len(m.tabs))
	for i, t := range m.tabs {
		label := fmt.Sprintf("[%d] %s", i+1, t.Title())
		if t == m.activeTab {
			tabParts = append(tabParts, activeTabStyle.Render(label))
		} else {
			tabParts = append(tabParts, inactiveTabStyle.Render(label))
		}
	}
	tabStrip := strings.Join(tabParts, " ")

	repo := "Andon"
	branch := ""
	var counts [4]int
	reworkLimit := 0
	fetched := ""

	if m.snapshot != nil {
		if m.snapshot.RepoName != "" {
			repo = m.snapshot.RepoName
		}
		branch = m.snapshot.TargetBranch
		counts = m.snapshot.ColumnCounts()
		reworkLimit = m.snapshot.ReworkLimit
		if !m.snapshot.FetchedAt.IsZero() {
			fetched = m.snapshot.FetchedAt.UTC().Format("15:04:05 UTC")
		}
	}

	modeLabel := "Andon Board"
	if m.team != nil {
		modeLabel = "Andon Auto"
	}
	repoLabel := fmt.Sprintf("%s · %s", modeLabel, repo)
	if branch != "" {
		repoLabel += fmt.Sprintf(" (%s)", branch)
	}

	var meta []string
	meta = append(meta, fmt.Sprintf("todo:%d prog:%d block:%d done:%d", counts[0], counts[1], counts[2], counts[3]))
	if reworkLimit > 0 {
		meta = append(meta, fmt.Sprintf("rework:%d", reworkLimit))
	}
	if m.team != nil {
		teamSummary := fmt.Sprintf("Team Working:%d Idle:%d Paused:%d",
			m.teamSnapshot.WorkingCount, m.teamSnapshot.IdleCount, m.teamSnapshot.PausedCount)
		if m.teamSnapshot.Paused {
			teamSummary += " [PAUSED]"
		}
		meta = append(meta, teamSummary)
	}
	if m.loading || m.designLoading {
		meta = append(meta, "Refreshing...")
	} else if fetched != "" {
		meta = append(meta, "updated "+fetched)
	}

	statusLine := headerTitleStyle.Render(repoLabel) + "  " + mutedStyle.Render(strings.Join(meta, " · "))

	var lines []string
	// Place tab strip and status summary side-by-side when terminal is wide enough; otherwise stack cleanly.
	if ansi.StringWidth(tabStrip)+2+ansi.StringWidth(statusLine) <= width {
		gap := maxInt(2, width-ansi.StringWidth(tabStrip)-ansi.StringWidth(statusLine))
		lines = append(lines, tabStrip+strings.Repeat(" ", gap)+statusLine)
	} else {
		lines = append(lines, tabStrip, truncateDisplay(statusLine, maxInt(20, width)))
	}

	if m.activeTab == TabTasks {
		if m.filtering {
			lines = append(lines, lipgloss.NewStyle().Bold(true).Foreground(colorFocus).Render(fmt.Sprintf("Filter: /%s_", m.filterQuery)))
		} else if strings.TrimSpace(m.filterQuery) != "" {
			lines = append(lines, warnStyle.Render(fmt.Sprintf("Filter active: %q (Esc to clear)", m.filterQuery)))
		}
	}

	return lipgloss.NewStyle().
		Width(maxInt(20, width)).
		Border(lipgloss.NormalBorder(), false, false, true, false).
		BorderForeground(colorBorder).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderBanner(width int) string {
	var parts []string
	if m.errMsg != "" {
		parts = append(parts, errorBannerStyle.Render("Error: "+truncateDisplay(m.errMsg, maxInt(20, width-10))))
	}
	if m.notice != "" {
		parts = append(parts, noticeStyle.Render(truncateDisplay(m.notice, maxInt(20, width-4))))
	}
	return strings.Join(parts, "\n")
}

// --- Tab 1: Tasks ---

func (m Model) renderTasksTab(width int) string {
	if m.snapshot == nil {
		if m.loading {
			return lipgloss.NewStyle().Padding(2, 2).Render(mutedStyle.Render("Loading live GitHub Data snapshot..."))
		}
		return lipgloss.NewStyle().Padding(2, 2).Render(mutedStyle.Render("No snapshot loaded. Press r to refresh."))
	}

	numCols := len(CanonicalColumns)
	gap := 1
	totalGaps := gap * (numCols - 1)
	usableWidth := maxInt(numCols*14, width-totalGaps)
	baseColWidth := usableWidth / numCols
	remainder := usableWidth % numCols

	maxCards := m.maxVisibleCardsPerColumn()
	renderedCols := make([]string, 0, numCols)

	for i, colSpec := range CanonicalColumns {
		colW := baseColWidth
		if i < remainder {
			colW++
		}
		renderedCols = append(renderedCols, m.renderTaskColumn(i, colSpec, colW, maxCards))
	}

	spacer := strings.Repeat(" ", gap)
	joined := make([]string, 0, numCols*2-1)
	for i, col := range renderedCols {
		if i > 0 {
			joined = append(joined, spacer)
		}
		joined = append(joined, col)
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, joined...)
}

func (m Model) renderTaskColumn(colIdx int, spec ColumnSpec, colWidth, maxCards int) string {
	cards := m.FilteredColumnCards(colIdx)
	focused := colIdx == m.selectedCol
	accent := statusColor(spec.Status)

	headerText := fmt.Sprintf("%s (%d)", spec.Title, len(cards))
	colHeader := lipgloss.NewStyle().
		Bold(true).
		Foreground(accent).
		Render(truncateDisplay(headerText, maxInt(8, colWidth-4)))
	statusSub := mutedStyle.Render(truncateDisplay(spec.Status, maxInt(8, colWidth-4)))

	var bodyLines []string
	bodyLines = append(bodyLines, colHeader, statusSub)

	innerWidth := maxInt(10, colWidth-4)

	if len(cards) == 0 {
		bodyLines = append(bodyLines, "", mutedStyle.Render("(empty)"))
	} else {
		start := m.scrollOffset[colIdx]
		if start < 0 || start >= len(cards) {
			start = 0
		}
		end := start + maxCards
		if end > len(cards) {
			end = len(cards)
		}

		if start > 0 {
			bodyLines = append(bodyLines, mutedStyle.Render(fmt.Sprintf("↑ %d more", start)))
		}
		for row := start; row < end; row++ {
			isSelected := focused && row == m.selectedRow[colIdx]
			bodyLines = append(bodyLines, m.renderTaskCard(cards[row], innerWidth, isSelected))
		}
		if end < len(cards) {
			bodyLines = append(bodyLines, mutedStyle.Render(fmt.Sprintf("↓ %d more", len(cards)-end)))
		}
	}

	borderColor := colorBorder
	if focused {
		borderColor = accent
	}

	return lipgloss.NewStyle().
		Width(maxInt(12, colWidth-2)).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1).
		Render(strings.Join(bodyLines, "\n"))
}

func (m Model) renderTaskCard(card Card, cardWidth int, selected bool) string {
	textWidth := maxInt(8, cardWidth-2)

	titleLine := truncateDisplay(fmt.Sprintf("#%d %s", card.IssueNumber, card.Title), textWidth)
	if selected {
		titleLine = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Render(titleLine)
	} else {
		titleLine = lipgloss.NewStyle().Bold(true).Render(titleLine)
	}

	lines := []string{titleLine}

	// Stage pill + optional active local worker badge.
	stagePill := renderStagePill(card.Task, card.TaskRole)
	metaLine := stagePill
	if card.ActiveWorker != "" {
		metaLine += " " + workerBadgeStyle.Render("@"+card.ActiveWorker)
	}
	lines = append(lines, truncateDisplay(metaLine, textWidth))

	// Linked PR / CI summary.
	if prLine := formatCardPRLine(card, textWidth); prLine != "" {
		lines = append(lines, prLine)
	}

	// Online rework count + block/consistency indicator.
	reworkText := fmt.Sprintf("Rework %d/%d", card.ReworkRounds, card.ReworkLimit)
	var reworkStyled string
	switch {
	case card.ReworkLimit > 0 && card.ReworkRounds >= card.ReworkLimit:
		reworkStyled = dangerStyle.Render(reworkText)
	case card.ReworkRounds > 0:
		reworkStyled = warnStyle.Render(reworkText)
	default:
		reworkStyled = mutedStyle.Render(reworkText)
	}

	if card.ColumnStatus == github.LabelStatusBlock {
		reworkStyled += " " + dangerStyle.Render("BLOCKED")
	} else if !card.Consistent {
		reworkStyled += " " + dangerStyle.Render("!")
	}
	lines = append(lines, reworkStyled)

	if card.ColumnStatus == github.LabelStatusBlock && card.BlockReason != "" {
		lines = append(lines, dangerStyle.Render(truncateDisplay("Reason: "+card.BlockReason, textWidth)))
	}

	borderColor := colorBorder
	if selected {
		borderColor = colorFocus
	} else if card.ColumnStatus == github.LabelStatusBlock || !card.Consistent {
		borderColor = colorDanger
	} else if card.ActiveWorker != "" {
		borderColor = colorInProgress
	}

	return lipgloss.NewStyle().
		Width(maxInt(10, cardWidth-2)).
		Border(lipgloss.NormalBorder()).
		BorderForeground(borderColor).
		Render(strings.Join(lines, "\n"))
}

func renderStagePill(taskLabel, role string) string {
	label := role
	if label == "" {
		if strings.HasPrefix(taskLabel, "task::") {
			label = strings.TrimPrefix(taskLabel, "task::")
		} else {
			label = "invalid"
		}
	}
	var fg lipgloss.Color
	switch taskLabel {
	case github.LabelTaskDesign:
		fg = colorStageDesign
	case github.LabelTaskImplement:
		fg = colorStageImplement
	case github.LabelTaskVerify:
		fg = colorStageVerify
	default:
		fg = colorDanger
	}
	return lipgloss.NewStyle().Bold(true).Foreground(fg).Render("[" + label + "]")
}

func formatCardPRLine(card Card, maxWidth int) string {
	if card.OpenPRCount > 1 {
		return dangerStyle.Render(truncateDisplay(fmt.Sprintf("%d open PRs (!)", card.OpenPRCount), maxWidth))
	}
	if card.PRNumber <= 0 {
		return mutedStyle.Render("PR: -")
	}

	var statusPart string
	switch {
	case card.PRDraft:
		statusPart = "Draft"
	case card.CIState == "failed":
		statusPart = "CI failed"
	case card.CIState == "pending":
		statusPart = "CI pending"
	case card.CIState == "green":
		if card.ReviewApproved {
			statusPart = "APPROVE + CI green"
		} else {
			statusPart = "CI green"
		}
	default:
		statusPart = "no CI"
	}

	raw := truncateDisplay(fmt.Sprintf("PR #%d · %s", card.PRNumber, statusPart), maxWidth)
	switch {
	case card.CIState == "failed":
		return dangerStyle.Render(raw)
	case card.CIState == "pending" || card.PRDraft:
		return warnStyle.Render(raw)
	case card.CIState == "green":
		return successStyle.Render(raw)
	default:
		return mutedStyle.Render(raw)
	}
}

func (m Model) renderTaskDetailModal(width int) string {
	card, ok := m.detailCard()
	if !ok {
		return mutedStyle.Render("Card not found in current snapshot. Press Esc to return.")
	}

	modalWidth := minInt(maxInt(50, width-8), 96)
	contentWidth := maxInt(40, modalWidth-6)

	var lines []string
	lines = append(lines, headerTitleStyle.Render(fmt.Sprintf("Issue #%d · %s", card.IssueNumber, card.Title)))
	lines = append(lines, "")

	taskDisplay := card.Task
	if taskDisplay == "" {
		taskDisplay = "invalid"
	}
	statusDisplay := card.Status
	if statusDisplay == "" {
		statusDisplay = "invalid"
	}
	statePart := ""
	if card.State != "" {
		statePart = " (" + card.State + ")"
	}
	lines = append(lines, fmt.Sprintf("Task:     %s", renderStagePill(card.Task, card.TaskRole)+" "+mutedStyle.Render(taskDisplay)))
	lines = append(lines, fmt.Sprintf("Status:   %s%s",
		lipgloss.NewStyle().Bold(true).Foreground(statusColor(card.ColumnStatus)).Render(statusDisplay),
		mutedStyle.Render(statePart),
	))

	if card.ActiveWorker != "" {
		lines = append(lines, fmt.Sprintf("Worker:   %s", workerBadgeStyle.Render(card.ActiveWorker)))
	}

	reworkLine := fmt.Sprintf("%d / %d (REQUEST_CHANGES since last unblock)", card.ReworkRounds, card.ReworkLimit)
	if card.ReworkLimit > 0 && card.ReworkRounds >= card.ReworkLimit {
		reworkLine = dangerStyle.Render(reworkLine)
	}
	lines = append(lines, fmt.Sprintf("Rework:   %s", reworkLine))

	issueURL := card.URL
	if issueURL == "" {
		issueURL = "(unavailable)"
	}
	lines = append(lines, fmt.Sprintf("URL:      %s", issueURL))

	if len(card.Scope) > 0 {
		lines = append(lines, fmt.Sprintf("Scope:    %s", strings.Join(card.Scope, ", ")))
	}

	lines = append(lines, "")
	lines = append(lines, lipgloss.NewStyle().Bold(true).Render("PR / CI Gate Summary"))
	if card.OpenPRCount > 1 {
		lines = append(lines, dangerStyle.Render(fmt.Sprintf("Multiple open linked PRs (%d): %v", card.OpenPRCount, card.LinkedPRNumbers)))
	} else if card.PRNumber > 0 {
		prHeader := fmt.Sprintf("PR #%d", card.PRNumber)
		if card.PRTitle != "" {
			prHeader += " · " + card.PRTitle
		}
		if card.PRDraft {
			prHeader += " [DRAFT]"
		}
		lines = append(lines, prHeader)
		if card.PRURL != "" {
			lines = append(lines, "PR URL:   "+card.PRURL)
		}
		if card.ReviewApproved {
			lines = append(lines, "Review:   "+successStyle.Render("APPROVE (HEAD verified)"))
		} else if card.ReviewReason != "" {
			lines = append(lines, "Review:   "+warnStyle.Render(wrapText(card.ReviewReason, contentWidth-10)))
		}
		ciText := card.CISummary
		if ciText == "" {
			ciText = "no CI check records"
		}
		lines = append(lines, "CI:       "+wrapText(ciText, contentWidth-10))
		if card.CIReason != "" {
			lines = append(lines, "CI Gate:  "+dangerStyle.Render(wrapText(card.CIReason, contentWidth-10)))
		}
	} else {
		lines = append(lines, mutedStyle.Render("No linked open PR."))
	}

	if !card.Consistent && card.FactReason != "" {
		lines = append(lines, "")
		lines = append(lines, dangerStyle.Render("Fact Consistency Warning:"))
		lines = append(lines, wrapText(card.FactReason, contentWidth))
	}

	if card.ColumnStatus == github.LabelStatusBlock {
		lines = append(lines, "")
		blockHeader := "Block Reason"
		if !card.BlockTime.IsZero() {
			blockHeader += " (" + card.BlockTime.UTC().Format("2006-01-02 15:04 UTC") + ")"
		}
		lines = append(lines, dangerStyle.Render(blockHeader))
		reason := card.BlockReason
		if reason == "" {
			reason = "No block comment recorded."
		}
		lines = append(lines, wrapText(reason, contentWidth))
	}

	lines = append(lines, "")
	var actionParts []string
	if card.CanUnblock() {
		actionParts = append(actionParts, actionBtnStyle.Render("[u] Unblock"))
	}
	if card.CanPromote() {
		actionParts = append(actionParts, promoteBtnStyle.Render("[m] Promote -> Implement"))
	}
	if m.team != nil && card.ActiveWorker != "" {
		actionParts = append(actionParts, jumpBtnStyle.Render("[g] Agent Log ("+card.ActiveWorker+")"))
	}
	if len(actionParts) > 0 {
		lines = append(lines, strings.Join(actionParts, "  "))
	} else {
		lines = append(lines, mutedStyle.Render("Read-only detail · Esc: back to Tasks · r: refresh"))
	}

	return lipgloss.NewStyle().
		Width(modalWidth).
		Border(lipgloss.DoubleBorder()).
		BorderForeground(statusColor(card.ColumnStatus)).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

// --- Tab 2: Agents (auto mode only) ---

func (m Model) renderAgentsTab(width int) string {
	if m.team == nil {
		return lipgloss.NewStyle().Padding(2, 2).Render(mutedStyle.Render("Agents view is only available in `andon auto` mode."))
	}

	leftWidth := maxInt(36, minInt(54, width*42/100))
	rightWidth := maxInt(30, width-leftWidth-1)
	if width < 72 {
		return m.renderAgentRosterPane(maxInt(28, width)) + "\n" + m.renderAgentLogPane(maxInt(28, width))
	}

	left := m.renderAgentRosterPane(leftWidth)
	right := m.renderAgentLogPane(rightWidth)
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)
}

func (m Model) renderAgentRosterPane(paneWidth int) string {
	innerW := maxInt(20, paneWidth-4)
	header := headerTitleStyle.Render(fmt.Sprintf("Team Roster (%d)", len(m.teamSnapshot.Agents)))
	if m.teamSnapshot.Paused {
		header += "  " + warnStyle.Render("[ALL PAUSED]")
	}

	var lines []string
	lines = append(lines, header)
	if m.teamSnapshot.LastPollErr != "" {
		lines = append(lines, dangerStyle.Render(truncateDisplay("Last poll err: "+m.teamSnapshot.LastPollErr, innerW)))
	} else if m.teamSnapshot.LastPollAt != nil {
		lines = append(lines, mutedStyle.Render("Poll: "+m.teamSnapshot.PollInterval+" · last "+m.teamSnapshot.LastPollAt.UTC().Format("15:04:05 UTC")))
	} else if m.teamSnapshot.PollInterval != "" {
		lines = append(lines, mutedStyle.Render("Poll interval: "+m.teamSnapshot.PollInterval))
	}
	lines = append(lines, "")

	if len(m.teamSnapshot.Agents) == 0 {
		lines = append(lines, mutedStyle.Render("No agents in roster. Press 'a' to add one."))
	} else {
		now := m.nowFn()
		for i, ag := range m.teamSnapshot.Agents {
			selected := i == m.selectedAgentIdx
			prefix := "  "
			if selected {
				prefix = "> "
			}

			runtimeStr := formatAgentRuntime(ag)
			stateStr := formatAgentStateStyled(ag)
			durStr := formatAgentDuration(ag, now)

			idAndRole := fmt.Sprintf("%s%s [%s]", prefix, ag.WorkerID, ag.Role)
			if selected {
				idAndRole = lipgloss.NewStyle().Bold(true).Foreground(colorFocus).Render(truncateDisplay(idAndRole, innerW))
			} else {
				idAndRole = lipgloss.NewStyle().Bold(true).Render(truncateDisplay(idAndRole, innerW))
			}

			detailLine := fmt.Sprintf("  %s · %s · %s", stateStr, mutedStyle.Render(runtimeStr), mutedStyle.Render(durStr))
			lines = append(lines, idAndRole, truncateDisplay(detailLine, innerW))
			if ag.LastError != "" && ag.State == AgentStateError {
				lines = append(lines, "  "+dangerStyle.Render(truncateDisplay(ag.LastError, maxInt(10, innerW-2))))
			}
		}
	}

	return lipgloss.NewStyle().
		Width(maxInt(22, paneWidth-2)).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorFocus).
		Padding(0, 1).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderAgentLogPane(paneWidth int) string {
	innerW := maxInt(20, paneWidth-4)
	ag, ok := m.SelectedAgent()
	if !ok {
		return lipgloss.NewStyle().
			Width(maxInt(22, paneWidth-2)).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1).
			Render(mutedStyle.Render("Select an agent to inspect live logs."))
	}

	logs := m.SelectedAgentLogs()
	tailLabel := "tail:OFF"
	if m.logAutoTail {
		tailLabel = "tail:ON"
	}

	title := headerTitleStyle.Render("Live Logs · "+ag.WorkerID) + "  " + mutedStyle.Render(fmt.Sprintf("(%s · %d lines · %s)", formatAgentRuntime(ag), len(logs), tailLabel))
	var lines []string
	lines = append(lines, truncateDisplay(title, innerW))

	if ag.IssueNumber > 0 {
		issueInfo := fmt.Sprintf("Issue #%d", ag.IssueNumber)
		if ag.IssueTitle != "" {
			issueInfo += " · " + ag.IssueTitle
		}
		lines = append(lines, workerBadgeStyle.Render(truncateDisplay(issueInfo, innerW)))
	} else if ag.LastAction != "" {
		lines = append(lines, mutedStyle.Render(truncateDisplay("Last: "+ag.LastAction, innerW)))
	}
	if ag.LastError != "" {
		lines = append(lines, dangerStyle.Render(truncateDisplay("Error: "+ag.LastError, innerW)))
	}
	lines = append(lines, mutedStyle.Render(strings.Repeat("─", minInt(innerW, 60))))

	vh := m.logViewportHeight()
	if len(logs) == 0 {
		lines = append(lines, mutedStyle.Render("(no log output yet)"))
	} else {
		start := m.logScrollOffset
		if m.logAutoTail {
			if len(logs) > vh {
				start = len(logs) - vh
			} else {
				start = 0
			}
		}
		if start < 0 {
			start = 0
		}
		if start > len(logs) {
			start = len(logs)
		}
		end := start + vh
		if end > len(logs) {
			end = len(logs)
		}
		if start > 0 {
			lines = append(lines, mutedStyle.Render(fmt.Sprintf("↑ %d older lines", start)))
		}
		for _, entry := range logs[start:end] {
			ts := ""
			if !entry.Timestamp.IsZero() {
				ts = entry.Timestamp.UTC().Format("15:04:05") + " "
			}
			lines = append(lines, truncateDisplay(ts+entry.Line, innerW))
		}
		if end < len(logs) {
			lines = append(lines, mutedStyle.Render(fmt.Sprintf("↓ %d newer lines (G to tail)", len(logs)-end)))
		}
	}

	return lipgloss.NewStyle().
		Width(maxInt(22, paneWidth-2)).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorder).
		Padding(0, 1).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderAddAgentModal(width int) string {
	modalWidth := minInt(maxInt(48, width-12), 76)

	var lines []string
	lines = append(lines, headerTitleStyle.Render("Add Local Team Member"))
	lines = append(lines, mutedStyle.Render("Choose a role and optional external agent / model override:"))
	lines = append(lines, "")

	roleParts := make([]string, 0, len(shared.ManagedSkillRoles))
	for i, role := range shared.ManagedSkillRoles {
		tag := fmt.Sprintf("[%d] %s", i+1, role)
		if i == m.addRoleIdx {
			roleParts = append(roleParts, activeTabStyle.Render(tag))
		} else {
			roleParts = append(roleParts, inactiveTabStyle.Render(tag))
		}
	}
	rolePrefix := "  "
	if m.addField == 0 {
		rolePrefix = "> "
	}
	lines = append(lines, rolePrefix+"Role:  "+strings.Join(roleParts, " "))

	agentPrefix := "  "
	agentCursor := ""
	if m.addField == 1 {
		agentPrefix = "> "
		agentCursor = "_"
	}
	lines = append(lines, fmt.Sprintf("%sAgent: %s%s %s", agentPrefix, m.addAgentInput, agentCursor, mutedStyle.Render("(optional, e.g. codex / claude / agy)")))

	modelPrefix := "  "
	modelCursor := ""
	if m.addField == 2 {
		modelPrefix = "> "
		modelCursor = "_"
	}
	lines = append(lines, fmt.Sprintf("%sModel: %s%s %s", modelPrefix, m.addModelInput, modelCursor, mutedStyle.Render("(optional override)")))

	if m.addingAgent {
		lines = append(lines, "", warnStyle.Render("Adding agent..."))
	} else if m.addErr != "" {
		lines = append(lines, "", dangerStyle.Render("Error: "+m.addErr))
	}

	lines = append(lines, "", mutedStyle.Render("Tab/↑/↓: field · ←/→ or 1/2/3: role · Enter: add · Esc: cancel"))

	return lipgloss.NewStyle().
		Width(modalWidth).
		Border(lipgloss.DoubleBorder()).
		BorderForeground(colorFocus).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderDismissConfirmModal(width int) string {
	modalWidth := minInt(maxInt(48, width-12), 76)

	var lines []string
	lines = append(lines, dangerStyle.Render(fmt.Sprintf("Dismiss Agent %s?", m.dismissWorkerID)))
	lines = append(lines, "")
	if m.dismissIssueNum > 0 {
		lines = append(lines, fmt.Sprintf("This member is currently running Issue #%d.", m.dismissIssueNum))
		lines = append(lines, "Its subprocess will be cancelled and the Issue will revert to status::todo (never status::block).")
	} else {
		lines = append(lines, "The member will be removed from the local Team roster.")
	}
	if m.dismissing {
		lines = append(lines, "", warnStyle.Render("Stopping agent and releasing claim..."))
	}
	lines = append(lines, "", mutedStyle.Render("y / Enter: confirm dismiss · n / Esc: cancel"))

	return lipgloss.NewStyle().
		Width(modalWidth).
		Border(lipgloss.DoubleBorder()).
		BorderForeground(colorDanger).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

func formatAgentRuntime(ag AgentSnapshot) string {
	switch {
	case ag.Agent != "" && ag.Model != "":
		return ag.Agent + "/" + ag.Model
	case ag.Runtime != "":
		return ag.Runtime
	case ag.Agent != "":
		return ag.Agent
	default:
		return "default"
	}
}

func formatAgentStateStyled(ag AgentSnapshot) string {
	switch ag.State {
	case AgentStateWorking:
		text := fmt.Sprintf("working #%d", ag.IssueNumber)
		if ag.PausePending {
			text += " (pausing)"
		}
		return lipgloss.NewStyle().Bold(true).Foreground(colorInProgress).Render(text)
	case AgentStateIdle:
		return successStyle.Render("idle")
	case AgentStatePaused:
		return warnStyle.Render("paused")
	case AgentStateStopping:
		return warnStyle.Render("stopping")
	case AgentStateError:
		return dangerStyle.Render("error")
	default:
		return mutedStyle.Render(string(ag.State))
	}
}

func formatAgentDuration(ag AgentSnapshot, now time.Time) string {
	if ag.StartedAt == nil || (ag.State != AgentStateWorking && ag.State != AgentStateStopping) {
		return "-"
	}
	d := now.Sub(*ag.StartedAt)
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		mins := int(d.Minutes())
		secs := int(d.Seconds()) % 60
		return fmt.Sprintf("%dm%02ds", mins, secs)
	}
	hours := int(d.Hours())
	mins := int(d.Minutes()) % 60
	return fmt.Sprintf("%dh%02dm", hours, mins)
}

// --- Tab 3: Design ---

func (m Model) renderDesignTab(width int) string {
	if m.designSnap == nil {
		if m.designLoading {
			return lipgloss.NewStyle().Padding(2, 2).Render(mutedStyle.Render("Loading design.yaml and running structure check..."))
		}
		return lipgloss.NewStyle().Padding(2, 2).Render(mutedStyle.Render("No design specification loaded. Press r to load design.yaml."))
	}

	if !m.designSnap.Exists {
		return m.renderDesignMissingGuidance(width)
	}

	header := m.renderDesignStatusHeader(width)

	if m.designSnap.Architecture == nil {
		var lines []string
		lines = append(lines, header, "")
		if m.designSnap.LoadError != "" {
			lines = append(lines, dangerStyle.Render("Failed to parse design.yaml: "+m.designSnap.LoadError))
		} else {
			lines = append(lines, mutedStyle.Render("design.yaml contains no architecture data."))
		}
		return strings.Join(lines, "\n")
	}

	if width < 76 {
		return strings.Join([]string{
			header,
			m.renderDesignLayersPane(maxInt(30, width)),
			m.renderDesignDetailPane(maxInt(30, width)),
		}, "\n")
	}

	leftWidth := maxInt(40, width*60/100)
	rightWidth := maxInt(30, width-leftWidth-1)
	body := lipgloss.JoinHorizontal(lipgloss.Top,
		m.renderDesignLayersPane(leftWidth),
		" ",
		m.renderDesignDetailPane(rightWidth),
	)
	return header + "\n" + body
}

func (m Model) renderDesignMissingGuidance(width int) string {
	boxWidth := minInt(maxInt(50, width-4), 92)
	var lines []string
	lines = append(lines, missingBadgeStyle.Render("DESIGN.YAML NOT FOUND")+"  "+mutedStyle.Render(m.designSnap.File))
	lines = append(lines, "")
	lines = append(lines, headerTitleStyle.Render("No root design.yaml architecture specification found."))
	lines = append(lines, "Add a root design.yaml declaring roots, ordered layers, and module directories:")
	lines = append(lines, "")
	lines = append(lines, mutedStyle.Render("  roots:   [source]"))
	lines = append(lines, mutedStyle.Render("  layers:  [{id: entry, name: Entry}, {id: core, name: Core}]"))
	lines = append(lines, mutedStyle.Render("  modules: [{id: cli, path: source/cli, layer: entry, depends_on: [shared]}]"))
	lines = append(lines, "")
	lines = append(lines, "Validate offline anytime with "+headerTitleStyle.Render("andon design check")+" or press "+headerTitleStyle.Render("r")+" to re-check.")

	return lipgloss.NewStyle().
		Width(boxWidth).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorder).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderDesignStatusHeader(width int) string {
	var badge string
	var summary string
	if m.designSnap.LoadError != "" {
		badge = driftBadgeStyle.Render("LOAD ERROR")
		summary = dangerStyle.Render(truncateDisplay(m.designSnap.LoadError, maxInt(20, width-20)))
	} else if m.designSnap.OK {
		layers := 0
		mods := 0
		if m.designSnap.Architecture != nil {
			layers = len(m.designSnap.Architecture.Layers)
			mods = len(m.designSnap.Architecture.Modules)
		}
		badge = okBadgeStyle.Render("STRUCTURE OK")
		summary = mutedStyle.Render(fmt.Sprintf("%d layers · %d modules · %s", layers, mods, m.designSnap.File))
	} else {
		badge = driftBadgeStyle.Render(fmt.Sprintf("DRIFT: %d violation(s)", len(m.designSnap.Violations)))
		summary = dangerStyle.Render(truncateDisplay(m.designSnap.Violations[0].Message, maxInt(20, width-30)))
	}

	legend := mutedStyle.Render("Legend: ● selected · ↑ UP upstream dependent · ↓ DOWN downstream dependency")
	return badge + "  " + summary + "\n" + legend
}

func (m Model) renderDesignLayersPane(paneWidth int) string {
	groups := m.designLayerGroups()
	innerW := maxInt(24, paneWidth-4)

	upstreamSet := make(map[string]bool)
	for _, id := range m.DesignUpstreamIDs(m.designSelectedID) {
		upstreamSet[id] = true
	}
	downstreamSet := make(map[string]bool)
	for _, id := range m.DesignDownstreamIDs(m.designSelectedID) {
		downstreamSet[id] = true
	}
	violatedMod := make(map[string]bool)
	for _, v := range m.designSnap.Violations {
		if v.ModuleID != "" {
			violatedMod[v.ModuleID] = true
		}
	}

	var layerBoxes []string
	for idx, g := range groups {
		layerTitle := fmt.Sprintf("L%d · %s (%s)", idx+1, g.Layer.Name, g.Layer.ID)
		header := lipgloss.NewStyle().Bold(true).Foreground(colorFocus).Render(truncateDisplay(layerTitle, innerW-2))
		var boxLines []string
		boxLines = append(boxLines, header)
		if g.Layer.Summary != "" {
			boxLines = append(boxLines, mutedStyle.Render(truncateDisplay(g.Layer.Summary, innerW-2)))
		}

		if len(g.Modules) == 0 {
			boxLines = append(boxLines, mutedStyle.Render("(no modules)"))
		} else {
			cardW := minInt(22, maxInt(14, (innerW-4)/maxInt(1, minInt(len(g.Modules), 3))))
			perRow := maxInt(1, (innerW-2)/(cardW+1))
			for rowStart := 0; rowStart < len(g.Modules); rowStart += perRow {
				rowEnd := minInt(len(g.Modules), rowStart+perRow)
				rowCards := make([]string, 0, rowEnd-rowStart)
				for _, mod := range g.Modules[rowStart:rowEnd] {
					rowCards = append(rowCards, renderDesignModuleCard(
						mod,
						cardW,
						mod.ID == m.designSelectedID,
						upstreamSet[mod.ID],
						downstreamSet[mod.ID],
						violatedMod[mod.ID],
					))
				}
				boxLines = append(boxLines, lipgloss.JoinHorizontal(lipgloss.Top, joinWithSpacer(rowCards, " ")...))
			}
		}

		layerBoxes = append(layerBoxes, lipgloss.NewStyle().
			Width(maxInt(22, paneWidth-2)).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1).
			Render(strings.Join(boxLines, "\n")))
	}

	return strings.Join(layerBoxes, "\n")
}

func renderDesignModuleCard(mod design.Module, cardW int, selected, isUpstream, isDownstream, hasViolation bool) string {
	textW := maxInt(8, cardW-4)
	marker := ""
	borderColor := colorBorder
	titleStyle := lipgloss.NewStyle().Bold(true)

	switch {
	case selected:
		marker = "● "
		borderColor = colorFocus
		titleStyle = titleStyle.Foreground(lipgloss.Color("231"))
	case isUpstream:
		marker = "↑ UP "
		borderColor = colorUpstream
		titleStyle = titleStyle.Foreground(colorUpstream)
	case isDownstream:
		marker = "↓ DOWN "
		borderColor = colorDown
		titleStyle = titleStyle.Foreground(colorDown)
	default:
		titleStyle = titleStyle.Foreground(colorMuted)
	}
	if hasViolation && !selected {
		borderColor = colorDanger
	}

	line1 := titleStyle.Render(truncateDisplay(marker+mod.ID, textW))
	if hasViolation {
		line1 += " " + dangerStyle.Render("!")
	}
	line2 := mutedStyle.Render(truncateDisplay(mod.Path, textW))

	return lipgloss.NewStyle().
		Width(maxInt(10, cardW-2)).
		Border(lipgloss.NormalBorder()).
		BorderForeground(borderColor).
		Render(line1 + "\n" + line2)
}

func (m Model) renderDesignDetailPane(paneWidth int) string {
	innerW := maxInt(20, paneWidth-4)
	var lines []string

	mod, ok := m.SelectedDesignModule()
	if !ok {
		lines = append(lines, mutedStyle.Render("Select a module to inspect details."))
	} else {
		lines = append(lines, headerTitleStyle.Render("Module: "+mod.ID))
		lines = append(lines, fmt.Sprintf("Layer:   %s", mod.Layer))
		lines = append(lines, fmt.Sprintf("Path:    %s", mod.Path))
		if mod.Summary != "" {
			lines = append(lines, "", lipgloss.NewStyle().Bold(true).Render("Summary"), wrapText(mod.Summary, innerW))
		}

		lines = append(lines, "", lipgloss.NewStyle().Bold(true).Render("Key Files"))
		if len(mod.KeyFiles) == 0 {
			lines = append(lines, mutedStyle.Render("  (none declared)"))
		} else {
			for _, kf := range mod.KeyFiles {
				lines = append(lines, "  - "+truncateDisplay(kf, maxInt(10, innerW-4)))
			}
		}

		lines = append(lines, "", lipgloss.NewStyle().Bold(true).Foreground(colorDown).Render("Depends On (downstream)"))
		if len(mod.DependsOn) == 0 {
			lines = append(lines, mutedStyle.Render("  (none)"))
		} else {
			for _, dep := range mod.DependsOn {
				lines = append(lines, "  ↓ "+dep)
			}
		}

		upstream := m.DesignUpstreamIDs(mod.ID)
		lines = append(lines, "", lipgloss.NewStyle().Bold(true).Foreground(colorUpstream).Render("Used By (upstream)"))
		if len(upstream) == 0 {
			lines = append(lines, mutedStyle.Render("  (none)"))
		} else {
			for _, up := range upstream {
				lines = append(lines, "  ↑ "+up)
			}
		}
	}

	if len(m.designSnap.Violations) > 0 {
		lines = append(lines, "", dangerStyle.Render(fmt.Sprintf("Structure Violations (%d)", len(m.designSnap.Violations))))
		limit := minInt(len(m.designSnap.Violations), 8)
		for i := 0; i < limit; i++ {
			v := m.designSnap.Violations[i]
			loc := v.Rule
			if v.ModuleID != "" {
				loc += " · " + v.ModuleID
			} else if v.Path != "" {
				loc += " · " + v.Path
			}
			lines = append(lines, dangerStyle.Render("- ["+loc+"] ")+wrapText(v.Message, maxInt(16, innerW-4)))
		}
		if len(m.designSnap.Violations) > limit {
			lines = append(lines, mutedStyle.Render(fmt.Sprintf("  ... and %d more", len(m.designSnap.Violations)-limit)))
		}
	}

	return lipgloss.NewStyle().
		Width(maxInt(22, paneWidth-2)).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorder).
		Padding(0, 1).
		Render(strings.Join(lines, "\n"))
}

// --- Footer & Helpers ---

func (m Model) renderFooter(width int) string {
	var hints []string
	switch {
	case m.shuttingDown:
		hints = []string{"Shutting down Team...", "Ctrl+C: force quit"}
	case m.filtering:
		hints = []string{"type to filter", "Enter: apply", "Esc: clear", "Ctrl+C: quit"}
	case m.mode == modeTaskDetail:
		if card, ok := m.detailCard(); ok {
			if card.CanUnblock() {
				hints = append(hints, "u: unblock")
			}
			if card.CanPromote() {
				hints = append(hints, "m: promote")
			}
			if m.team != nil && card.ActiveWorker != "" {
				hints = append(hints, "g: agent log")
			}
		}
		hints = append(hints, "r: refresh", "Esc: back")
	case m.mode == modeAddAgent:
		hints = []string{"Tab/↑/↓: field", "←/→/1-3: role", "Enter: add", "Esc: cancel"}
	case m.mode == modeDismissConfirm:
		hints = []string{"y/Enter: confirm dismiss", "n/Esc: cancel"}
	case m.activeTab == TabAgents:
		hints = []string{"Tab/1-3: tabs", "↑/↓: agent", "PgUp/PgDn: scroll logs", "G/f: tail", "a: add", "p: pause/resume", "x: dismiss", "P: pause/resume all", "r: poll", "q: shutdown"}
	case m.activeTab == TabDesign:
		tabHint := "Tab/1-2: tabs"
		if m.team != nil {
			tabHint = "Tab/1-3: tabs"
		}
		hints = []string{tabHint, "←/→/↑/↓: select module", "r: reload & check", "q: quit"}
	default:
		tabHint := "Tab/1-2: tabs"
		if m.team != nil {
			tabHint = "Tab/1-3: tabs"
		}
		hints = []string{tabHint, "←/→: col", "↑/↓: card", "Enter: detail", "/: filter", "r: refresh"}
		if card, ok := m.SelectedCard(); ok {
			if card.CanUnblock() {
				hints = append(hints, "u: unblock")
			}
			if card.CanPromote() {
				hints = append(hints, "m: promote")
			}
			if m.team != nil && card.ActiveWorker != "" {
				hints = append(hints, "g: agent log")
			}
		}
		hints = append(hints, "q: quit")
	}

	return lipgloss.NewStyle().
		Width(maxInt(20, width)).
		Border(lipgloss.NormalBorder(), true, false, false, false).
		BorderForeground(colorBorder).
		Render(footerStyle.Render(strings.Join(hints, " · ")))
}

func statusColor(status string) lipgloss.Color {
	switch status {
	case github.LabelStatusTodo:
		return colorTodo
	case github.LabelStatusInProgress:
		return colorInProgress
	case github.LabelStatusBlock:
		return colorBlock
	case github.LabelStatusDone:
		return colorDone
	default:
		return colorMuted
	}
}

func joinWithSpacer(items []string, spacer string) []string {
	if len(items) <= 1 {
		return items
	}
	out := make([]string, 0, len(items)*2-1)
	for i, item := range items {
		if i > 0 {
			out = append(out, spacer)
		}
		out = append(out, item)
	}
	return out
}

func truncateDisplay(s string, maxWidth int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if maxWidth <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= maxWidth {
		return s
	}
	if maxWidth <= 3 {
		return ansi.Truncate(s, maxWidth, "")
	}
	return ansi.Truncate(s, maxWidth, "...")
}

func wrapText(s string, width int) string {
	if width <= 10 || len(s) <= width {
		return s
	}
	return lipgloss.NewStyle().Width(width).Render(s)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
