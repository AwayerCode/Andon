package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/github"
)

var (
	colorDesign    = lipgloss.Color("141")
	colorImplement = lipgloss.Color("39")
	colorVerify    = lipgloss.Color("220")
	colorHuman     = lipgloss.Color("196")
	colorDone      = lipgloss.Color("42")
	colorMuted     = lipgloss.Color("244")
	colorBorder    = lipgloss.Color("238")
	colorFocus     = lipgloss.Color("81")
	colorWarn      = lipgloss.Color("214")
	colorDanger    = lipgloss.Color("196")
	colorSuccess   = lipgloss.Color("42")

	headerTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231"))
	mutedStyle       = lipgloss.NewStyle().Foreground(colorMuted)
	warnStyle        = lipgloss.NewStyle().Bold(true).Foreground(colorWarn)
	dangerStyle      = lipgloss.NewStyle().Bold(true).Foreground(colorDanger)
	successStyle     = lipgloss.NewStyle().Bold(true).Foreground(colorSuccess)
	claimStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("117"))
	staleClaimStyle  = lipgloss.NewStyle().Bold(true).Foreground(colorDanger)
	noticeStyle      = lipgloss.NewStyle().Bold(true).Foreground(colorSuccess)
	errorBannerStyle = lipgloss.NewStyle().Bold(true).Foreground(colorDanger)
	footerStyle      = lipgloss.NewStyle().Foreground(colorMuted)
	recoverBtnStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("28")).Padding(0, 1)
)

// View renders the current board, detail modal, or recovery modal.
func (m Model) View() string {
	width := m.width
	if width <= 0 {
		width = defaultBoardWidth
	}

	var sections []string
	sections = append(sections, m.renderHeader(width))

	if banner := m.renderBanner(width); banner != "" {
		sections = append(sections, banner)
	}

	switch m.mode {
	case modeDetail:
		sections = append(sections, m.renderDetailModal(width))
	case modeRecover:
		sections = append(sections, m.renderRecoverModal(width))
	default:
		sections = append(sections, m.renderBoardColumns(width))
	}

	sections = append(sections, m.renderFooter(width))
	return strings.Join(sections, "\n")
}

func (m Model) renderHeader(width int) string {
	repo := "Andon"
	branch := ""
	totalCards := 0
	reworkLimit := 0
	claimTimeout := ""
	fetched := ""

	if m.snapshot != nil {
		if m.snapshot.RepoName != "" {
			repo = m.snapshot.RepoName
		}
		branch = m.snapshot.TargetBranch
		totalCards = len(m.snapshot.Cards)
		reworkLimit = m.snapshot.ReworkLimit
		if m.snapshot.ClaimTimeout > 0 {
			claimTimeout = m.snapshot.ClaimTimeout.String()
		}
		if !m.snapshot.FetchedAt.IsZero() {
			fetched = m.snapshot.FetchedAt.UTC().Format("15:04:05 UTC")
		}
	}

	title := fmt.Sprintf("Andon Data Board · %s", repo)
	if branch != "" {
		title += fmt.Sprintf(" (%s)", branch)
	}

	var meta []string
	meta = append(meta, fmt.Sprintf("issues:%d", totalCards))
	if reworkLimit > 0 {
		meta = append(meta, fmt.Sprintf("reworkLimit:%d", reworkLimit))
	}
	if claimTimeout != "" {
		meta = append(meta, fmt.Sprintf("claimTimeout:%s", claimTimeout))
	}
	if m.loading {
		meta = append(meta, "Refreshing...")
	} else if fetched != "" {
		meta = append(meta, "updated "+fetched)
	}

	line := headerTitleStyle.Render(title) + "  " + mutedStyle.Render(strings.Join(meta, " · "))

	if m.filtering {
		filterLine := lipgloss.NewStyle().Bold(true).Foreground(colorFocus).Render(fmt.Sprintf("Filter: /%s_", m.filterQuery))
		line += "\n" + filterLine
	} else if strings.TrimSpace(m.filterQuery) != "" {
		filterLine := warnStyle.Render(fmt.Sprintf("Filter active: %q (Esc to clear)", m.filterQuery))
		line += "\n" + filterLine
	}

	return lipgloss.NewStyle().
		Width(maxInt(20, width)).
		Border(lipgloss.NormalBorder(), false, false, true, false).
		BorderForeground(colorBorder).
		Render(line)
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

func (m Model) renderBoardColumns(width int) string {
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
		renderedCols = append(renderedCols, m.renderColumn(i, colSpec, colW, maxCards))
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

func (m Model) renderColumn(colIdx int, spec ColumnSpec, colWidth, maxCards int) string {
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
		if start < 0 {
			start = 0
		}
		if start >= len(cards) {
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
			bodyLines = append(bodyLines, m.renderCard(cards[row], innerWidth, isSelected))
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

func (m Model) renderCard(card Card, cardWidth int, selected bool) string {
	textWidth := maxInt(8, cardWidth-2)

	titleLine := fmt.Sprintf("#%d %s", card.IssueNumber, card.Title)
	titleLine = truncateDisplay(titleLine, textWidth)
	if selected {
		titleLine = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Render(titleLine)
	} else {
		titleLine = lipgloss.NewStyle().Bold(true).Render(titleLine)
	}

	lines := []string{titleLine}

	// Claim ownership badge (highlighting stale claims past claimTimeout).
	if card.Claim != "" {
		if card.ClaimStale {
			badge := staleClaimStyle.Render(truncateDisplay(card.Claim+" [STALE]", textWidth))
			lines = append(lines, badge)
		} else {
			claimText := card.Claim
			if card.ClaimWorker != "" {
				claimText += " (" + card.ClaimWorker + ")"
			}
			lines = append(lines, claimStyle.Render(truncateDisplay(claimText, textWidth)))
		}
	} else {
		lines = append(lines, mutedStyle.Render("unclaimed"))
	}

	// Linked PR / CI summary.
	if prLine := formatCardPRLine(card, textWidth); prLine != "" {
		lines = append(lines, prLine)
	}

	// Online rework round count (N / reworkLimit) + consistency indicator.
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

	if !card.Consistent {
		reworkStyled += " " + dangerStyle.Render("!")
	}
	lines = append(lines, reworkStyled)

	borderColor := colorBorder
	if selected {
		borderColor = colorFocus
	} else if card.ClaimStale || card.ColumnStatus == github.LabelStatusHuman {
		borderColor = colorDanger
	}

	return lipgloss.NewStyle().
		Width(maxInt(10, cardWidth-2)).
		Border(lipgloss.NormalBorder()).
		BorderForeground(borderColor).
		Render(strings.Join(lines, "\n"))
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

func (m Model) renderDetailModal(width int) string {
	card, ok := m.detailCard()
	if !ok {
		return mutedStyle.Render("Card not found in current snapshot. Press Esc to return.")
	}

	modalWidth := minInt(maxInt(50, width-8), 96)
	contentWidth := maxInt(40, modalWidth-6)

	var lines []string
	lines = append(lines, headerTitleStyle.Render(fmt.Sprintf("Issue #%d · %s", card.IssueNumber, card.Title)))
	lines = append(lines, "")

	statusDisplay := card.Status
	if statusDisplay == "" {
		statusDisplay = "invalid"
	}
	statePart := ""
	if card.State != "" {
		statePart = " (" + card.State + ")"
	}
	lines = append(lines, fmt.Sprintf("Status:   %s%s",
		lipgloss.NewStyle().Bold(true).Foreground(statusColor(card.ColumnStatus)).Render(statusDisplay),
		mutedStyle.Render(statePart),
	))

	// Claim detail.
	if card.Claim != "" {
		claimInfo := card.Claim
		if card.ClaimStale {
			claimInfo = staleClaimStyle.Render(claimInfo + " [STALE — eligible for reclaim]")
		} else {
			if card.ClaimWorker != "" {
				claimInfo += " · worker=" + card.ClaimWorker
			}
			if !card.ClaimSince.IsZero() {
				claimInfo += " · since " + card.ClaimSince.UTC().Format("15:04:05 UTC")
			}
			claimInfo = claimStyle.Render(claimInfo)
		}
		lines = append(lines, fmt.Sprintf("Claim:    %s", claimInfo))
	} else {
		lines = append(lines, fmt.Sprintf("Claim:    %s", mutedStyle.Render("unclaimed")))
	}

	// Online rework rounds.
	reworkLine := fmt.Sprintf("%d / %d (REQUEST_CHANGES since last recovery)", card.ReworkRounds, card.ReworkLimit)
	if card.ReworkLimit > 0 && card.ReworkRounds >= card.ReworkLimit {
		reworkLine = dangerStyle.Render(reworkLine)
	}
	lines = append(lines, fmt.Sprintf("Rework:   %s", reworkLine))

	// Issue URL.
	issueURL := card.URL
	if issueURL == "" {
		issueURL = "(unavailable)"
	}
	lines = append(lines, fmt.Sprintf("URL:      %s", issueURL))

	// Scope.
	if len(card.Scope) > 0 {
		lines = append(lines, fmt.Sprintf("Scope:    %s", strings.Join(card.Scope, ", ")))
	}

	// Linked PR / CI gate summary.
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

	// Fact consistency.
	if !card.Consistent && card.FactReason != "" {
		lines = append(lines, "")
		lines = append(lines, dangerStyle.Render("Fact Consistency Warning:"))
		lines = append(lines, wrapText(card.FactReason, contentWidth))
	}

	// Latest escalation reason for status::human cards.
	if card.ColumnStatus == github.LabelStatusHuman {
		lines = append(lines, "")
		escHeader := "Latest Escalation Reason"
		if !card.EscalationTime.IsZero() {
			escHeader += " (" + card.EscalationTime.UTC().Format("2006-01-02 15:04 UTC") + ")"
		}
		lines = append(lines, dangerStyle.Render(escHeader))
		reason := card.EscalationReason
		if reason == "" {
			reason = "No escalation comment recorded."
		}
		lines = append(lines, wrapText(reason, contentWidth))
	}

	if m.recoverErr != "" {
		lines = append(lines, "")
		lines = append(lines, dangerStyle.Render("Recovery Error: "+m.recoverErr))
	}

	// Explicit [Recover] action only on status::human cards.
	lines = append(lines, "")
	if card.CanRecover() {
		lines = append(lines, recoverBtnStyle.Render("[Recover]")+" "+mutedStyle.Render("Press R or Enter to recover to status::design or status::implement"))
	} else {
		lines = append(lines, mutedStyle.Render("Read-only view · Esc: back to board · r: refresh"))
	}

	return lipgloss.NewStyle().
		Width(modalWidth).
		Border(lipgloss.DoubleBorder()).
		BorderForeground(statusColor(card.ColumnStatus)).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderRecoverModal(width int) string {
	card, ok := m.detailCard()
	if !ok {
		return mutedStyle.Render("Card not found in current snapshot. Press Esc to return.")
	}

	modalWidth := minInt(maxInt(50, width-12), 80)

	var lines []string
	lines = append(lines, dangerStyle.Render(fmt.Sprintf("Recover Issue #%d from status::human", card.IssueNumber)))
	lines = append(lines, mutedStyle.Render(truncateDisplay(card.Title, modalWidth-8)))
	lines = append(lines, "")
	lines = append(lines, "Select recovery target status (delegates to github.RecoverFromHuman):")
	lines = append(lines, "")

	descriptions := map[string]string{
		github.LabelStatusDesign:    "Return to Design to revise Issue contract, scope, or prerequisites",
		github.LabelStatusImplement: "Return to Implement to resume coding / PR rework (resets rework anchor)",
	}

	for i, target := range RecoveryTargets {
		prefix := "  "
		style := lipgloss.NewStyle()
		if i == m.recoverChoice {
			prefix = "> "
			style = lipgloss.NewStyle().Bold(true).Foreground(statusColor(target))
		}
		line := fmt.Sprintf("%s[%d] %s", prefix, i+1, target)
		lines = append(lines, style.Render(line))
		if desc, ok := descriptions[target]; ok {
			lines = append(lines, "      "+mutedStyle.Render(desc))
		}
	}

	lines = append(lines, "")
	if m.recovering {
		lines = append(lines, warnStyle.Render(fmt.Sprintf("Recovering #%d -> %s...", card.IssueNumber, m.SelectedRecoveryTarget())))
	} else if m.recoverErr != "" {
		lines = append(lines, dangerStyle.Render("Recovery failed: "+m.recoverErr))
	}

	lines = append(lines, "")
	lines = append(lines, mutedStyle.Render("Enter: confirm recovery · 1/2 or ↑/↓: select · Esc: cancel"))

	return lipgloss.NewStyle().
		Width(modalWidth).
		Border(lipgloss.DoubleBorder()).
		BorderForeground(colorHuman).
		Padding(1, 2).
		Render(strings.Join(lines, "\n"))
}

func (m Model) renderFooter(width int) string {
	var hints []string
	switch {
	case m.filtering:
		hints = []string{"type to filter", "Enter: apply", "Esc: clear", "Ctrl+C: quit"}
	case m.mode == modeRecover:
		hints = []string{"1/2 / ↑/↓: target", "Enter: confirm", "Esc: cancel"}
	case m.mode == modeDetail:
		if card, ok := m.detailCard(); ok && card.CanRecover() {
			hints = []string{"R/Enter: [Recover]", "r: refresh", "Esc: back"}
		} else {
			hints = []string{"r: refresh", "Esc: back"}
		}
	default:
		hints = []string{"←/→/h/l: col", "↑/↓/j/k: card", "Enter: detail", "/: filter", "r: refresh"}
		if card, ok := m.SelectedCard(); ok && card.CanRecover() {
			hints = append(hints, "R: recover")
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
	case github.LabelStatusDesign:
		return colorDesign
	case github.LabelStatusImplement:
		return colorImplement
	case github.LabelStatusVerify:
		return colorVerify
	case github.LabelStatusHuman:
		return colorHuman
	case github.LabelStatusDone:
		return colorDone
	default:
		return colorMuted
	}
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
