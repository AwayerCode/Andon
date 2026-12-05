package auto

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/shared"
)

type lineSwitchSpec struct {
	state LineState
	label string
}

var lineSwitchSegments = []lineSwitchSpec{
	{state: LineOn, label: "ON"},
	{state: LinePause, label: "PAUSE"},
	{state: LineOff, label: "OFF"},
}

var columnTitles = [numColumns]string{
	"Issue",
	"Implement",
	"Review",
	"Merged",
}

// Strict Andon observation visual system:
//   - Zero selection states (no focused column, no selected card).
//   - All text is monochrome (white primary + muted gray secondary).
//   - Uniform neutral card borders + 3-signal solid pill badges in card top-right (green/amber/red).
//   - Top bar exposes the 3-state assembly-line switch: ON / PAUSE / OFF and CLEAR.
var (
	colorSurfaceBorder = lipgloss.Color("238") // uniform calm border for all 4 columns & empty box
	colorIdleBorder    = lipgloss.Color("240") // idle card border
	colorModalBorder   = lipgloss.Color("248") // floating modal border
	colorModalBg       = lipgloss.Color("235") // opaque backdrop for floating modal

	colorSignalGreen = lipgloss.Color("78")  // ON / approved / done
	colorSignalAmber = lipgloss.Color("179") // PAUSE / running / fix / conflict
	colorSignalRed   = lipgloss.Color("167") // blocked / invalid / failed

	styleHeaderTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255"))
	styleColTitle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("250"))
	styleCountBadge  = lipgloss.NewStyle().Foreground(lipgloss.Color("248")).Background(lipgloss.Color("237")).Padding(0, 1)
	styleSwitchDim   = lipgloss.NewStyle().Foreground(lipgloss.Color("246")).Background(lipgloss.Color("237")).Padding(0, 1)
	styleSwitchOn    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	styleSwitchPause = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	styleSwitchOff   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("248")).Padding(0, 1)
	styleBtnConfirm  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	styleBtnScanning = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	styleBtnDanger   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalRed).Padding(0, 1)
	styleBtnCancel   = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("237")).Padding(0, 1)
	stylePrimaryText = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255"))
	styleCardTitle   = lipgloss.NewStyle().Foreground(lipgloss.Color("255"))
	styleCardID      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("248"))
	styleBodyText    = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	styleMuted       = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleLogErr      = lipgloss.NewStyle().Foreground(colorSignalRed)
	styleLogWarn     = lipgloss.NewStyle().Foreground(colorSignalAmber)
	styleLogDone     = lipgloss.NewStyle().Foreground(colorSignalGreen)
	stylePillBlocked = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Background(colorSignalRed).Padding(0, 1)
	stylePillRunning = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	stylePillWaiting = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	styleModalClose  = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("237"))
	styleLogBox      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorModalBorder).Background(colorModalBg).Padding(0, 1)
)

func (m *BoardModel) renderTopBarControls() string {
	var swParts []string
	for _, seg := range lineSwitchSegments {
		swParts = append(swParts, m.renderSwitchSegment(seg))
	}
	return strings.Join(swParts, " ") + "  " + m.renderRefreshButton() + " " + m.renderClearButton()
}

func (m *BoardModel) topBarLeftRendered(boardOuterW int) string {
	repoName := "Andon"
	targetBranch := ""
	if m.opts.Config != nil {
		if m.opts.Config.RepoRoot != "" {
			repoName = filepath.Base(m.opts.Config.RepoRoot)
		}
		targetBranch = m.opts.Config.PR.TargetBranch
	}
	repoLabel := repoName
	if targetBranch != "" {
		repoLabel = fmt.Sprintf("%s (%s)", repoName, targetBranch)
	}
	version := strings.TrimSpace(shared.BuildInfo().Version)

	controlsW := lipgloss.Width(m.renderTopBarControls())
	// Reserve 1 leading space + 3-space gap between title block and controls.
	availLeft := maxInt(0, boardOuterW-1-controlsW-3)

	var leftContent string
	if version != "" && lipgloss.Width(repoLabel)+2+lipgloss.Width(version) <= availLeft {
		leftContent = styleHeaderTitle.Render(repoLabel) + "  " + styleMuted.Render(version)
	} else {
		leftContent = styleHeaderTitle.Render(truncateText(repoLabel, availLeft))
	}
	return " " + leftContent
}

func (m *BoardModel) topBarControlsStartX(boardOuterW int) int {
	return lipgloss.Width(m.topBarLeftRendered(boardOuterW)) + 3
}

func (m *BoardModel) renderTopBar(boardOuterW int) string {
	return m.topBarLeftRendered(boardOuterW) + "   " + m.renderTopBarControls()
}

func (m *BoardModel) renderSwitchSegment(seg lineSwitchSpec) string {
	if m.lineState != seg.state {
		return styleSwitchDim.Render(seg.label)
	}
	switch seg.state {
	case LineOn:
		return styleSwitchOn.Render(seg.label)
	case LinePause:
		return styleSwitchPause.Render(seg.label)
	default:
		return styleSwitchOff.Render(seg.label)
	}
}

func (m *BoardModel) renderRefreshButton() string {
	if m.scanning {
		return styleBtnScanning.Render("REFRESH")
	}
	return styleSwitchDim.Render("REFRESH")
}

func (m *BoardModel) renderClearButton() string {
	if m.clearModal != nil {
		return styleBtnDanger.Render("CLEAR")
	}
	return styleSwitchDim.Render("CLEAR")
}

// View renders the 4-column Andon observation board (Issue | Implement | Review | Merged)
// or the isolated vertical compact mode when terminal width < 76 cols or toggled.
func (m *BoardModel) View() string {
	cols := m.columnBuckets()
	m.clampScrolls(cols)
	l := m.computeLayout(cols)

	var baseView string
	if m.isCompactLayout() {
		baseView = m.renderCompactView(cols, l)
	} else {
		baseView = m.renderWideView(cols, l)
	}

	if m.branchModal != nil {
		modal, modalBox, _, _ := m.buildBranchModal(l.totalW, l.totalH)
		return overlayModal(baseView, modal, modalBox.x1, modalBox.y1, l.totalW)
	}
	if m.clearModal != nil {
		modal, modalBox, _, _ := m.buildClearModal(l.totalW, l.totalH)
		return overlayModal(baseView, modal, modalBox.x1, modalBox.y1, l.totalW)
	}
	if m.modalIssue != 0 {
		modal, modalBox := m.buildLogModal(l.totalW, l.totalH)
		return overlayModal(baseView, modal, modalBox.x1, modalBox.y1, l.totalW)
	}
	return baseView
}

func (m *BoardModel) renderWideView(cols [numColumns][]BoardItem, l boardLayout) string {
	var b strings.Builder

	// Single-line top bar (y = 0): <repo> (<branch>)  <version>   ON PAUSE OFF  REFRESH CLEAR (leaving top-right clear for host terminal overlays).
	b.WriteString(m.renderTopBar(l.boardOuterW) + "\n")

	renderedCols := make([]string, numColumns)
	for c := 0; c < numColumns; c++ {
		renderedCols[c] = m.renderColumn(c, columnTitles[c], cols[c], l.panelInnerW, l.panelInnerH)
	}

	boardRow := lipgloss.JoinHorizontal(lipgloss.Top,
		renderedCols[0], " ",
		renderedCols[1], " ",
		renderedCols[2], " ",
		renderedCols[3],
	)
	b.WriteString(boardRow + "\n")

	// Single-line monochrome status + minimal key hints aligned to boardOuterW.
	statusText := m.statusNote
	if m.lastErr != "" {
		statusText = "ERROR: " + compactErrorText(m.lastErr)
	}
	const footerHint = "[r] refresh  [q] quit"
	hintW := lipgloss.Width(footerHint)
	availStatus := maxInt(0, l.boardOuterW-1-hintW-2)
	leftStatus := truncateText(statusText, availStatus)
	gapW := maxInt(2, l.boardOuterW-1-lipgloss.Width(leftStatus)-hintW)
	if leftStatus == "" {
		gapW = maxInt(0, l.boardOuterW-1-hintW)
	}
	footerLine := " " + styleMuted.Render(leftStatus) + strings.Repeat(" ", gapW) + styleMuted.Render(footerHint)
	b.WriteString(footerLine)

	return b.String()
}

func (m *BoardModel) renderColumn(colIdx int, title string, items []BoardItem, innerW, innerH int) string {
	dividerW := maxInt(1, innerW-2)
	titleStr := styleColTitle.Render(title)
	badgeStr := styleCountBadge.Render(fmt.Sprintf("%d", len(items)))
	headerGap := maxInt(1, dividerW-lipgloss.Width(titleStr)-lipgloss.Width(badgeStr))
	header := " " + titleStr + strings.Repeat(" ", headerGap) + badgeStr
	divider := styleMuted.Render(strings.Repeat("─", dividerW))

	bodyLines := []string{header, " " + divider}
	cardW, padX := cardLayoutWidth(innerW)
	padStr := strings.Repeat(" ", padX)

	if len(items) == 0 {
		emptyText := "Empty"
		if m.snapshot == nil && colIdx == colTodo {
			emptyText = "Loading..."
		}
		emptyBox := lipgloss.NewStyle().
			Width(cardW - 2).
			Height(cardTitleLines + 1).
			Align(lipgloss.Center, lipgloss.Center).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorSurfaceBorder).
			Foreground(lipgloss.Color("242")).
			Render(emptyText)
		bodyLines = append(bodyLines, indentBlock(emptyBox, padStr))
	} else {
		start, end := m.visibleWindow(colIdx, len(items), innerH)
		if start > 0 {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▲ %d more", start)))
		}
		for i := start; i < end; i++ {
			bodyLines = append(bodyLines, indentBlock(m.renderCard(colIdx, items[i], cardW), padStr))
		}
		if end < len(items) {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▼ %d more", len(items)-end)))
		}
	}

	return lipgloss.NewStyle().
		Width(innerW).
		Height(innerH).
		MaxHeight(innerH + 2).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorSurfaceBorder).
		Render(strings.Join(bodyLines, "\n"))
}

func (m *BoardModel) renderCard(colIdx int, it BoardItem, cardOuterW int) string {
	textW := maxInt(10, cardOuterW-4)
	w, running := m.active[it.IssueNumber]
	rec := m.history[it.IssueNumber]

	var elapsed time.Duration
	if running {
		elapsed = m.now.Sub(w.StartedAt)
	}

	// Line 1: monochrome issue ID on the left + 3-signal solid status pill on the right.
	idRaw := fmt.Sprintf("#%d", it.IssueNumber)
	metaLine := styleCardID.Render(truncateText(idRaw, textW))
	if pill := renderCardStatusPill(colIdx, it, running, elapsed, rec); pill != "" {
		idW := lipgloss.Width(idRaw)
		if textW-idW-lipgloss.Width(pill) < 1 {
			if label, style, ok := cardStatusPillSpec(colIdx, it, running, elapsed, rec); ok {
				pill = style.Padding(0, 0).Render(label)
			}
		}
		if pad := textW - idW - lipgloss.Width(pill); pad >= 1 {
			metaLine = styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
		}
	}

	// Lines 2..4: cleanly wrapped monochrome Issue title so brief content is readable even on narrow splits.
	wrapped := wrapText(it.IssueTitle, textW, cardTitleLines)
	cardLines := make([]string, 0, cardTitleLines+1)
	cardLines = append(cardLines, metaLine)
	for i := 0; i < cardTitleLines; i++ {
		if i < len(wrapped) && wrapped[i] != "" {
			cardLines = append(cardLines, styleCardTitle.Render(wrapped[i]))
		} else {
			cardLines = append(cardLines, "")
		}
	}

	return lipgloss.NewStyle().
		Width(cardOuterW - 2).
		Height(cardTitleLines + 1).
		MaxHeight(approxCardHeight).
		Padding(0, 1).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorIdleBorder).
		Render(strings.Join(cardLines, "\n"))
}

func cardStatusPillSpec(colIdx int, it BoardItem, running bool, elapsed time.Duration, rec *finishedRecord) (string, lipgloss.Style, bool) {
	if colIdx == colDone {
		return "", lipgloss.Style{}, false
	}
	if (rec != nil && rec.Err != "") || it.Stage == StageBlocked || it.Stage == StageInvalid {
		return "blocked", stylePillBlocked, true
	}
	if running {
		return formatDurationShort(elapsed), stylePillRunning, true
	}
	switch {
	case it.ConflictWith > 0:
		return fmt.Sprintf("wait #%d", it.ConflictWith), stylePillWaiting, true
	case it.Stage == StageWaitCI:
		return "wait ci", stylePillWaiting, true
	case it.Stage == StageDraft:
		return "draft", stylePillWaiting, true
	default:
		return "", lipgloss.Style{}, false
	}
}

func renderCardStatusPill(colIdx int, it BoardItem, running bool, elapsed time.Duration, rec *finishedRecord) string {
	label, style, ok := cardStatusPillSpec(colIdx, it, running, elapsed, rec)
	if !ok {
		return ""
	}
	return style.Render(label)
}

func (m *BoardModel) buildBranchModal(totalW, totalH int) (string, rect, rect, rect) {
	bc := m.branchModal
	cur := bc.CurrentBranch
	if cur == "" {
		cur = "(detached HEAD)"
	}
	body := []string{
		fmt.Sprintf("Current branch:      %s", cur),
		fmt.Sprintf("Configured dev:      %s", bc.DevBranch),
		"",
	}
	var confirmLabel string
	if bc.Dirty {
		body = append(body,
			"Working tree has uncommitted changes.",
			"Commit or stash changes before switching to "+bc.DevBranch+".",
		)
	} else {
		body = append(body,
			"Auto pipeline can only start on the configured dev branch.",
			"Switch to "+bc.DevBranch+" now and start the line?",
		)
		confirmLabel = "Switch to " + bc.DevBranch + " & Start"
	}
	return m.buildConfirmModal(totalW, totalH, "Switch to Dev Branch Required", body, confirmLabel, "Cancel", false)
}

func (m *BoardModel) buildClearModal(totalW, totalH int) (string, rect, rect, rect) {
	p := m.clearModal
	body := []string{
		fmt.Sprintf("Stop active tasks:         %d", p.ActiveWorkers),
		fmt.Sprintf("Remove isolated worktrees: %d", len(p.Worktrees)),
		fmt.Sprintf("Delete unused task branch: %d", len(p.Branches)),
		fmt.Sprintf("Reset board state:         %d history, %d done", p.HistoryItems, p.DoneItems),
	}
	if len(p.Worktrees) > 0 {
		body = append(body, "")
		limit := minInt(4, len(p.Worktrees))
		for i := 0; i < limit; i++ {
			body = append(body, "  - "+p.Worktrees[i].Path)
		}
		if len(p.Worktrees) > limit {
			body = append(body, fmt.Sprintf("  ... +%d more worktree(s)", len(p.Worktrees)-limit))
		}
	}
	body = append(body, "", "Safe: remote GitHub Issues/PRs and main repo edits stay untouched.")
	return m.buildConfirmModal(totalW, totalH, "Confirm Clear All Local State", body, "Confirm Clear", "Cancel", true)
}

func (m *BoardModel) buildConfirmModal(totalW, totalH int, heading string, bodyLines []string, confirmLabel, cancelLabel string, danger bool) (string, rect, rect, rect) {
	desiredW := totalW * 2 / 3
	if desiredW < 56 {
		desiredW = 56
	}
	if desiredW > 80 {
		desiredW = 80
	}
	outerW := minInt(desiredW, maxInt(18, totalW-2))
	innerTextW := maxInt(10, outerW-4)

	bodyRendered := make([]string, len(bodyLines))
	for i, l := range bodyLines {
		bodyRendered[i] = styleBodyText.Render(truncateText(l, innerTextW))
	}

	closeLabel := "[×]"
	headText := truncateText(heading, maxInt(4, innerTextW-lipgloss.Width(closeLabel)-1))
	headPad := maxInt(1, innerTextW-lipgloss.Width(headText)-lipgloss.Width(closeLabel))
	titleRow := stylePrimaryText.Render(headText) + strings.Repeat(" ", headPad) + styleModalClose.Render(closeLabel)
	divider := styleMuted.Render(strings.Repeat("─", innerTextW))

	var actionRow string
	var confirmW, cancelW int
	cancelRendered := styleBtnCancel.Render(truncateText(cancelLabel, maxInt(4, innerTextW-2)))
	cancelW = lipgloss.Width(cancelRendered)
	stackedActions := false
	if confirmLabel != "" {
		btnStyle := styleBtnConfirm
		if danger {
			btnStyle = styleBtnDanger
		}
		confirmRendered := btnStyle.Render(truncateText(confirmLabel, maxInt(4, innerTextW-2)))
		confirmW = lipgloss.Width(confirmRendered)
		if confirmW+2+cancelW <= innerTextW {
			actionRow = confirmRendered + "  " + cancelRendered
		} else {
			stackedActions = true
			actionRow = confirmRendered + "\n" + cancelRendered
		}
	} else {
		actionRow = cancelRendered
	}

	content := strings.Join([]string{
		titleRow,
		divider,
		strings.Join(bodyRendered, "\n"),
		divider,
		actionRow,
	}, "\n")

	modal := styleLogBox.Width(outerW - 2).Render(content)
	modalLines := strings.Split(modal, "\n")
	actualW := lipgloss.Width(modal)
	actualH := len(modalLines)

	x1 := maxInt(0, (totalW-actualW)/2)
	y1 := maxInt(0, (totalH-actualH)/2)
	modalBox := rect{x1: x1, y1: y1, x2: x1 + actualW - 1, y2: y1 + actualH - 1}

	// Action buttons sit on the last content row(s) inside the modal border, starting at x1 + 2 (border + padding).
	actionY := y1 + actualH - 2
	btnStartX := x1 + 2
	confirmBox := rect{x1: 0, y1: 0, x2: -1, y2: -1} // empty rect when disabled
	var cancelBox rect
	if confirmLabel != "" {
		if stackedActions {
			confirmY := actionY - 1
			confirmBox = rect{x1: btnStartX, y1: confirmY, x2: btnStartX + confirmW - 1, y2: confirmY}
			cancelBox = rect{x1: btnStartX, y1: actionY, x2: btnStartX + cancelW - 1, y2: actionY}
		} else {
			confirmBox = rect{x1: btnStartX, y1: actionY, x2: btnStartX + confirmW - 1, y2: actionY}
			cancelStartX := btnStartX + confirmW + 2
			cancelBox = rect{x1: cancelStartX, y1: actionY, x2: cancelStartX + cancelW - 1, y2: actionY}
		}
	} else {
		cancelBox = rect{x1: btnStartX, y1: actionY, x2: btnStartX + cancelW - 1, y2: actionY}
	}
	return modal, modalBox, confirmBox, cancelBox
}

func (m *BoardModel) buildLogModal(totalW, totalH int) (string, rect) {
	item, ok := m.findModalItem()
	var lines []string
	var heading string
	var metaParts []string
	var wipBanner string

	if !ok {
		heading = "Card Details"
		metaParts = append(metaParts, "unavailable")
		lines = []string{"Item no longer present."}
	} else {
		heading = fmt.Sprintf("Issue #%d · %s", item.IssueNumber, item.IssueTitle)

		var logs *LogBuffer
		w, running := m.active[item.IssueNumber]
		rec, hasHistory := m.history[item.IssueNumber]
		shownStage := item.Stage

		if running {
			logs = w.Logs
			shownStage = w.Item.Stage
			metaParts = append(metaParts, "LIVE "+string(w.Item.Stage))
		} else if hasHistory {
			shownStage = rec.Stage
			if rec.Err != "" {
				metaParts = append(metaParts, "FAILED "+string(rec.Stage))
			} else {
				metaParts = append(metaParts, "DONE "+string(rec.Stage))
			}
			logs = rec.Logs
			if rec.WIP != nil {
				branchLabel := rec.WIP.Branch
				if branchLabel == "" {
					branchLabel = "(detached)"
				}
				wipBanner = fmt.Sprintf("WIP preserved: %s (%s, %d dirty, %d unpushed)",
					rec.WIP.Path, branchLabel, rec.WIP.DirtyFiles, rec.WIP.UnpushedCommits)
			}
		} else {
			metaParts = append(metaParts, string(item.Stage))
		}
		if logs == nil && m.logsByIssue != nil {
			logs = m.logsByIssue[item.IssueNumber]
		}

		if item.PRNumber > 0 {
			metaParts = append(metaParts, fmt.Sprintf("PR #%d", item.PRNumber))
		} else {
			metaParts = append(metaParts, "no PR")
		}
		if item.CISummary != "" {
			metaParts = append(metaParts, item.CISummary)
		}
		if running {
			metaParts = append(metaParts, formatDurationShort(m.now.Sub(w.StartedAt)))
		} else if hasHistory {
			metaParts = append(metaParts, rec.FinishedAt.Format("15:04:05"))
		}

		agentLabel := m.opts.Agent.ShortLabel()
		if running && w.Agent.Name != "" {
			agentLabel = w.Agent.ShortLabel()
		} else if hasHistory && rec.Agent.Name != "" {
			agentLabel = rec.Agent.ShortLabel()
		}
		if shownStage == StageClose {
			agentLabel = "deterministic"
		}
		if agentLabel != "" && agentLabel != "(none)" {
			metaParts = append(metaParts, agentLabel)
		}

		if logs != nil {
			lines = logs.Lines()
			if running {
				if sub, hasSub := logs.LatestSubagent(); hasSub {
					if tail := ReadSubagentTranscriptTail("", sub.ConversationID, 8); len(tail) > 0 {
						shortID := sub.ConversationID
						if len(shortID) > 8 {
							shortID = shortID[:8]
						}
						subHeader := fmt.Sprintf("── subagent (%s) ──", shortID)
						if sub.Role != "" {
							subHeader = fmt.Sprintf("── subagent: %s (%s) ──", sub.Role, shortID)
						}
						lines = append(lines, subHeader)
						lines = append(lines, tail...)
					}
				}
			}
			if len(lines) == 0 {
				lines = []string{"(waiting for coordinator output...)"}
			}
		} else {
			lines = []string{
				"Title:  " + item.IssueTitle,
				"URL:    " + item.IssueURL,
				"Stage:  " + string(item.Stage),
				"Detail: " + item.Detail,
			}
			if len(item.Scope) > 0 {
				lines = append(lines, "Scope:  "+strings.Join(item.Scope, ", "))
			}
			if item.PRURL != "" {
				lines = append(lines, "PR:     "+item.PRURL)
			}
			if item.CISummary != "" {
				lines = append(lines, "CI:     "+item.CISummary)
			}
			lines = append(lines, "", "(No console output yet — switch line ON to dispatch)")
		}
	}

	desiredW := totalW * 4 / 5
	if desiredW < 60 {
		desiredW = 60
	}
	if desiredW > 104 {
		desiredW = 104
	}
	outerW := minInt(desiredW, maxInt(18, totalW-2))
	innerTextW := maxInt(10, outerW-4)

	var wipRows []string
	if wipBanner != "" {
		for _, wl := range wrapText(wipBanner, innerTextW, 2) {
			wipRows = append(wipRows, styleLogWarn.Render(wl))
		}
	}

	maxBodyLines := maxInt(4, totalH-11-len(wipRows))
	totalLines := len(lines)
	maxScroll := maxInt(0, totalLines-maxBodyLines)
	scroll := minInt(maxInt(0, m.modalScroll), maxScroll)
	m.modalScroll = scroll
	endIdx := totalLines - scroll
	startIdx := maxInt(0, endIdx-maxBodyLines)
	visibleLines := lines[startIdx:endIdx]

	bodyRendered := make([]string, len(visibleLines))
	for i, l := range visibleLines {
		bodyRendered[i] = renderModalLogLine(l, innerTextW)
	}

	closeLabel := "[×]"
	headText := truncateText(heading, maxInt(4, innerTextW-lipgloss.Width(closeLabel)-1))
	headPad := maxInt(1, innerTextW-lipgloss.Width(headText)-lipgloss.Width(closeLabel))
	titleRow := stylePrimaryText.Render(headText) + strings.Repeat(" ", headPad) + styleModalClose.Render(closeLabel)
	metaRow := styleMuted.Render(truncateText(strings.Join(metaParts, " · "), innerTextW))
	divider := styleMuted.Render(strings.Repeat("─", innerTextW))
	footerHint := "Click outside / [×] / Esc to close"
	if totalLines > maxBodyLines {
		footerHint = fmt.Sprintf("Lines %d-%d/%d (scroll/↑↓) · Click outside / [×] / Esc to close", startIdx+1, endIdx, totalLines)
	}
	footerRow := styleMuted.Render(truncateText(footerHint, innerTextW))

	headerParts := []string{titleRow, metaRow}
	headerParts = append(headerParts, wipRows...)
	headerParts = append(headerParts,
		divider,
		strings.Join(bodyRendered, "\n"),
		divider,
		footerRow,
	)
	content := strings.Join(headerParts, "\n")

	modal := styleLogBox.Width(outerW - 2).Render(content)
	modalLines := strings.Split(modal, "\n")
	actualW := lipgloss.Width(modal)
	actualH := len(modalLines)

	x1 := maxInt(0, (totalW-actualW)/2)
	y1 := maxInt(0, (totalH-actualH)/2)
	return modal, rect{x1: x1, y1: y1, x2: x1 + actualW - 1, y2: y1 + actualH - 1}
}

func renderModalLogLine(line string, width int) string {
	clipped := truncateText(line, width)
	switch {
	case strings.HasPrefix(line, "─── "):
		return stylePrimaryText.Render(clipped)
	case strings.Contains(line, "] $ ") || strings.Contains(line, "] [cmd] "):
		return stylePrimaryText.Render(clipped)
	case strings.Contains(line, "] [error]") || strings.HasPrefix(line, "ERROR:") || strings.HasPrefix(line, "EXIT ERROR:") || strings.HasPrefix(line, "ANDON:"):
		return styleLogErr.Render(clipped)
	case strings.HasPrefix(line, "[wip] ") || strings.HasPrefix(line, "[watchdog] "):
		return styleLogWarn.Render(clipped)
	case strings.Contains(line, "] [done]"):
		return styleLogDone.Render(clipped)
	case strings.HasPrefix(line, "↳ ") || strings.HasPrefix(line, "── subagent") || strings.Contains(line, "] [subagent]") || strings.HasPrefix(line, "| ") || strings.Contains(line, "] | "):
		return styleMuted.Render(clipped)
	default:
		return styleBodyText.Render(clipped)
	}
}

func overlayModal(baseView, modal string, x, y, totalW int) string {
	bgLines := strings.Split(baseView, "\n")
	modalLines := strings.Split(modal, "\n")
	modalW := lipgloss.Width(modal)

	for i, mLine := range modalLines {
		row := y + i
		if row < 0 || row >= len(bgLines) {
			continue
		}
		bg := bgLines[row]
		bgW := lipgloss.Width(bg)
		if bgW < totalW {
			bg += strings.Repeat(" ", totalW-bgW)
		}
		left := ansi.Cut(bg, 0, x)
		if leftW := lipgloss.Width(left); leftW < x {
			left += strings.Repeat(" ", x-leftW)
		}
		right := ansi.Cut(bg, x+modalW, totalW)
		bgLines[row] = left + "\x1b[0m" + mLine + "\x1b[0m" + right
	}
	return strings.Join(bgLines, "\n")
}

func indentBlock(block, pad string) string {
	lines := strings.Split(block, "\n")
	for i, l := range lines {
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n")
}

func formatDurationShort(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	min := sec / 60
	if min < 60 {
		return fmt.Sprintf("%dm%02ds", min, sec%60)
	}
	return fmt.Sprintf("%dh%02dm", min/60, min%60)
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

func wrapText(s string, maxCols, maxLines int) []string {
	if maxCols <= 0 || maxLines <= 0 {
		return nil
	}
	rem := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\t", " "))
	if rem == "" {
		return nil
	}

	var lines []string
	for rem != "" && len(lines) < maxLines {
		if lipgloss.Width(rem) <= maxCols {
			lines = append(lines, rem)
			break
		}
		if len(lines) == maxLines-1 {
			lines = append(lines, truncateText(rem, maxCols))
			break
		}

		curW := 0
		fitIdx := 0
		lastSpaceIdx := -1
		for idx, r := range rem {
			rw := lipgloss.Width(string(r))
			if curW+rw > maxCols {
				if r == ' ' {
					lastSpaceIdx = idx
				}
				break
			}
			curW += rw
			fitIdx = idx + len(string(r))
			if r == ' ' {
				lastSpaceIdx = idx
			}
		}

		splitIdx := fitIdx
		if lastSpaceIdx > 0 {
			splitIdx = lastSpaceIdx
		}
		if splitIdx <= 0 {
			// Ensure forward progress even for wide runes when maxCols == 1.
			for idx, r := range rem {
				splitIdx = idx + len(string(r))
				break
			}
		}

		line := strings.TrimRight(rem[:splitIdx], " ")
		lines = append(lines, line)
		rem = strings.TrimLeft(rem[splitIdx:], " ")
	}
	return lines
}

func compactErrorText(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndex(s, " failed: "); idx >= 0 {
		tail := strings.TrimSpace(s[idx+len(" failed: "):])
		if tail != "" {
			return tail
		}
	}
	return s
}

func truncateText(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxCols {
		return s
	}
	ellipsis := "…"
	limit := maxCols - lipgloss.Width(ellipsis)
	if limit <= 0 {
		limit = maxCols
		ellipsis = ""
	}
	var out strings.Builder
	curW := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if curW+rw > limit {
			break
		}
		out.WriteRune(r)
		curW += rw
	}
	return out.String() + ellipsis
}
