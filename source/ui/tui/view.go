package tui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

type lineSwitchSpec struct {
	state pipeline.PipelineState
	label string
}

var lineSwitchSegments = []lineSwitchSpec{
	{state: pipeline.PipelineOn, label: "ON"},
	{state: pipeline.PipelinePause, label: "PAUSE"},
	{state: pipeline.PipelineOff, label: "OFF"},
}

// Strict Andon observation visual system:
//   - Zero selection states (no focused column, no selected card).
//   - All text is monochrome (white primary + muted gray secondary).
//   - Uniform neutral card borders + 3-signal solid pill badges in card top-right (green/amber/red).
//   - Top bar exposes the 3-state assembly-line switch: ON / PAUSE / OFF, REFRESH, and CLEAR.
var (
	colorSurfaceBorder = lipgloss.Color("238") // uniform calm border for all columns & empty box
	colorIdleBorder    = lipgloss.Color("240") // idle card border
	colorModalBorder   = lipgloss.Color("248") // floating modal border
	colorModalBg       = lipgloss.Color("235") // opaque backdrop for floating modal

	colorSignalGreen = lipgloss.Color("78")  // ON / running / done
	colorSignalAmber = lipgloss.Color("179") // PAUSE / wait / retry / conflict
	colorSignalRed   = lipgloss.Color("167") // blocked / invalid / failed

	stylesOnce sync.Once

	styleHeaderTitle lipgloss.Style
	styleColTitle    lipgloss.Style
	styleCountBadge  lipgloss.Style
	styleSwitchDim   lipgloss.Style
	styleSwitchOn    lipgloss.Style
	styleSwitchPause lipgloss.Style
	styleSwitchOff   lipgloss.Style
	styleBtnConfirm  lipgloss.Style
	styleBtnScanning lipgloss.Style
	styleBtnDanger   lipgloss.Style
	styleBtnCancel   lipgloss.Style
	stylePrimaryText lipgloss.Style
	styleCardTitle   lipgloss.Style
	styleCardID      lipgloss.Style
	styleBodyText    lipgloss.Style
	styleMuted       lipgloss.Style
	styleLogErr      lipgloss.Style
	styleLogWarn     lipgloss.Style
	styleLogDone     lipgloss.Style
	stylePillBlocked lipgloss.Style
	stylePillRunning lipgloss.Style
	stylePillWaiting lipgloss.Style
	styleModalClose  lipgloss.Style
	styleLogBox      lipgloss.Style
	styleEmptyBox    lipgloss.Style
	styleColumnBox   lipgloss.Style
	styleCardBox     lipgloss.Style
)

func ensureStyles() {
	stylesOnce.Do(initStyles)
}

func initStyles() {
	styleHeaderTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255"))
	styleColTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("250"))
	styleCountBadge = lipgloss.NewStyle().Foreground(lipgloss.Color("248")).Background(lipgloss.Color("237")).Padding(0, 1)
	styleSwitchDim = lipgloss.NewStyle().Foreground(lipgloss.Color("246")).Background(lipgloss.Color("237")).Padding(0, 1)
	styleSwitchOn = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	styleSwitchPause = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	styleSwitchOff = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("248")).Padding(0, 1)
	styleBtnConfirm = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	styleBtnScanning = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	styleBtnDanger = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalRed).Padding(0, 1)
	styleBtnCancel = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("237")).Padding(0, 1)
	stylePrimaryText = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255"))
	styleCardTitle = lipgloss.NewStyle().Foreground(lipgloss.Color("255"))
	styleCardID = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("248"))
	styleBodyText = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	styleMuted = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleLogErr = lipgloss.NewStyle().Foreground(colorSignalRed)
	styleLogWarn = lipgloss.NewStyle().Foreground(colorSignalAmber)
	styleLogDone = lipgloss.NewStyle().Foreground(colorSignalGreen)
	stylePillBlocked = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Background(colorSignalRed).Padding(0, 1)
	stylePillRunning = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	stylePillWaiting = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	styleModalClose = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("237"))
	styleLogBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorModalBorder).Background(colorModalBg).Padding(0, 1)
	styleEmptyBox = lipgloss.NewStyle().Align(lipgloss.Center, lipgloss.Center).Border(lipgloss.RoundedBorder()).BorderForeground(colorSurfaceBorder).Foreground(lipgloss.Color("242"))
	styleColumnBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorSurfaceBorder)
	styleCardBox = lipgloss.NewStyle().Height(cardTitleLines + 1).MaxHeight(approxCardHeight).Padding(0, 1).Border(lipgloss.RoundedBorder()).BorderForeground(colorIdleBorder)
}

func (m *Model) repoDisplayLabel() string {
	repoName := "Andon"
	if m.snapshot.RepoRoot != "" {
		repoName = filepath.Base(m.snapshot.RepoRoot)
	}
	if m.snapshot.TargetBranch != "" {
		return fmt.Sprintf("%s (%s)", repoName, m.snapshot.TargetBranch)
	}
	return repoName
}

func (m *Model) buildTopBarControls() (rendered string, switchWidths []int, refreshW, clearW int) {
	swParts := make([]string, len(lineSwitchSegments))
	switchWidths = make([]int, len(lineSwitchSegments))
	for i, seg := range lineSwitchSegments {
		s := m.renderSwitchSegment(seg)
		swParts[i] = s
		switchWidths[i] = lipgloss.Width(s)
	}
	refreshStr := m.renderRefreshButton()
	refreshW = lipgloss.Width(refreshStr)
	clearStr := m.renderClearButton()
	clearW = lipgloss.Width(clearStr)
	rendered = strings.Join(swParts, " ") + "  " + refreshStr + " " + clearStr
	return rendered, switchWidths, refreshW, clearW
}

func (m *Model) renderTopBarControls() string {
	rendered, _, _, _ := m.buildTopBarControls()
	return rendered
}

func (m *Model) topBarLeftRendered(boardOuterW, controlsW int) string {
	repoLabel := m.repoDisplayLabel()
	version := strings.TrimSpace(shared.BuildInfo().Version)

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

func (m *Model) renderTopBar(boardOuterW int) string {
	ensureStyles()
	controls := m.renderTopBarControls()
	return m.topBarLeftRendered(boardOuterW, lipgloss.Width(controls)) + "   " + controls
}

func (m *Model) renderSwitchSegment(seg lineSwitchSpec) string {
	if m.pipelineState() != seg.state {
		return styleSwitchDim.Render(seg.label)
	}
	switch seg.state {
	case pipeline.PipelineOn:
		return styleSwitchOn.Render(seg.label)
	case pipeline.PipelinePause:
		return styleSwitchPause.Render(seg.label)
	default:
		return styleSwitchOff.Render(seg.label)
	}
}

func (m *Model) renderRefreshButton() string {
	if m.refreshing {
		return styleBtnScanning.Render("REFRESH")
	}
	return styleSwitchDim.Render("REFRESH")
}

func (m *Model) renderClearButton() string {
	if m.clearModal != nil {
		return styleBtnDanger.Render("CLEAR")
	}
	return styleSwitchDim.Render("CLEAR")
}

// View renders the dynamic N-column Andon observation board derived from Snapshot.Columns.
func (m *Model) View() string {
	ensureStyles()
	columns := m.columns()
	cols := m.columnBuckets(columns)
	m.clampScrolls(columns, cols)
	l := m.computeLayout(columns, cols)

	baseView := m.renderWideView(columns, cols, l)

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

func (m *Model) renderWideView(columns []pipeline.ColumnSpec, cols [][]pipeline.Task, l boardLayout) string {
	var b strings.Builder

	// Single-line top bar (y = 0): <repo> (<branch>)  <version>   ON PAUSE OFF  REFRESH CLEAR.
	topBar := l.topBar
	if topBar == "" {
		topBar = m.renderTopBar(l.boardOuterW)
	}
	b.WriteString(topBar + "\n")

	parts := make([]string, 0, maxInt(0, len(columns)*2-1))
	for c, col := range columns {
		if c > 0 {
			parts = append(parts, " ")
		}
		var tasks []pipeline.Task
		if c < len(cols) {
			tasks = cols[c]
		}
		parts = append(parts, m.renderColumn(c, col, tasks, l.panelInnerW, l.panelInnerH))
	}

	boardRow := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	b.WriteString(boardRow + "\n")

	// Single-line monochrome status + minimal key hints aligned to boardOuterW.
	statusText := m.effectiveStatusText()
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

func (m *Model) renderColumn(colIdx int, col pipeline.ColumnSpec, tasks []pipeline.Task, innerW, innerH int) string {
	dividerW := maxInt(1, innerW-2)
	badgeStr := styleCountBadge.Render(fmt.Sprintf("%d", len(tasks)))
	maxTitleW := maxInt(1, dividerW-lipgloss.Width(badgeStr)-1)
	titleStr := styleColTitle.Render(truncateText(columnTitle(col), maxTitleW))
	headerGap := maxInt(1, dividerW-lipgloss.Width(titleStr)-lipgloss.Width(badgeStr))
	header := " " + titleStr + strings.Repeat(" ", headerGap) + badgeStr
	divider := styleMuted.Render(strings.Repeat("─", dividerW))

	bodyLines := []string{header, " " + divider}
	cardW, padX := cardLayoutWidth(innerW)
	padStr := strings.Repeat(" ", padX)

	if len(tasks) == 0 {
		emptyText := "Empty"
		if !m.hasSnapshot && colIdx == 0 {
			if strings.TrimSpace(m.lastErr) != "" {
				emptyText = "Sync failed\n[r] retry"
			} else {
				emptyText = "Loading..."
			}
		}
		emptyBox := styleEmptyBox.
			Width(cardW - 2).
			Height(cardTitleLines + 1).
			Render(emptyText)
		bodyLines = append(bodyLines, indentBlock(emptyBox, padStr))
	} else {
		start, end := m.visibleWindow(colIdx, len(tasks), innerH)
		if start > 0 {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▲ %d more", start)))
		}
		for i := start; i < end; i++ {
			bodyLines = append(bodyLines, indentBlock(m.renderCard(col.ID, tasks[i], cardW), padStr))
		}
		if end < len(tasks) {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▼ %d more", len(tasks)-end)))
		}
	}

	return styleColumnBox.
		Width(innerW).
		Height(innerH).
		MaxHeight(innerH + 2).
		Render(strings.Join(bodyLines, "\n"))
}

func (m *Model) renderCard(stageID pipeline.StageID, t pipeline.Task, cardOuterW int) string {
	textW := maxInt(10, cardOuterW-4)
	w, running := m.active[t.IssueNumber]

	// Line 1: monochrome issue ID on the left + 3-signal solid status pill on the right.
	idRaw := fmt.Sprintf("#%d", t.IssueNumber)
	metaLine := styleCardID.Render(truncateText(idRaw, textW))
	if pill := renderCardStatusPill(stageID, t, w, running, m.now); pill != "" {
		idW := lipgloss.Width(idRaw)
		if textW-idW-lipgloss.Width(pill) < 1 {
			if label, style, ok := cardStatusPillSpec(stageID, t, w, running, m.now); ok {
				pill = style.Padding(0, 0).Render(label)
			}
		}
		if pad := textW - idW - lipgloss.Width(pill); pad >= 1 {
			metaLine = styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
		}
	}

	// Lines 2..4: cleanly wrapped monochrome Issue title so brief content is readable even on narrow splits.
	wrapped := wrapText(t.IssueTitle, textW, cardTitleLines)
	cardLines := make([]string, 0, cardTitleLines+1)
	cardLines = append(cardLines, metaLine)
	for i := 0; i < cardTitleLines; i++ {
		if i < len(wrapped) && wrapped[i] != "" {
			cardLines = append(cardLines, styleCardTitle.Render(wrapped[i]))
		} else {
			cardLines = append(cardLines, "")
		}
	}

	return styleCardBox.
		Width(cardOuterW - 2).
		Render(strings.Join(cardLines, "\n"))
}

func cardStatusPillSpec(stageID pipeline.StageID, t pipeline.Task, w pipeline.ActiveWorkerInfo, running bool, now time.Time) (string, lipgloss.Style, bool) {
	if stageID == pipeline.StageDone || t.State == pipeline.StateDone {
		return "", lipgloss.Style{}, false
	}
	if t.State == pipeline.StateBlocked || t.PendingAction == pipeline.PendingActionBlock || t.BlockReason != "" {
		return "blocked", stylePillBlocked, true
	}
	if running || t.SchedulerStatus == pipeline.SchedulerRunning {
		if running && !w.StartedAt.IsZero() {
			return formatDurationShort(now.Sub(w.StartedAt)), stylePillRunning, true
		}
		return "running", stylePillRunning, true
	}
	switch {
	case t.ConflictWith > 0:
		return fmt.Sprintf("wait #%d", t.ConflictWith), stylePillWaiting, true
	case len(t.UnsatisfiedDeps) > 0:
		return formatDepWaitPill(t.UnsatisfiedDeps), stylePillWaiting, true
	case t.PRIsDraft:
		return "draft", stylePillWaiting, true
	case t.SchedulerStatus == pipeline.SchedulerWaiting:
		lower := strings.ToLower(t.WaitReason)
		switch {
		case strings.Contains(lower, "depends_on"):
			if refs := parseIssueRefsFromText(t.WaitReason); len(refs) > 0 {
				return formatDepWaitPill(refs), stylePillWaiting, true
			}
			return "wait dep", stylePillWaiting, true
		case strings.Contains(lower, "ci") || strings.Contains(lower, "check") || strings.Contains(lower, "pending"):
			return "wait ci", stylePillWaiting, true
		case strings.Contains(lower, "retry"):
			return "retry", stylePillWaiting, true
		case strings.Contains(lower, "draft"):
			return "draft", stylePillWaiting, true
		default:
			return "wait", stylePillWaiting, true
		}
	default:
		return "", lipgloss.Style{}, false
	}
}

func formatDepWaitPill(deps []int) string {
	if len(deps) == 0 {
		return "wait dep"
	}
	if len(deps) == 1 {
		return fmt.Sprintf("wait dep #%d", deps[0])
	}
	return fmt.Sprintf("wait dep #%d +%d", deps[0], len(deps)-1)
}

func parseIssueRefsFromText(s string) []int {
	var out []int
	for i := 0; i < len(s); i++ {
		if s[i] != '#' {
			continue
		}
		j := i + 1
		if j >= len(s) || s[j] < '1' || s[j] > '9' {
			continue
		}
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if n, err := strconv.Atoi(s[i+1 : j]); err == nil && n > 0 {
			out = append(out, n)
		}
		i = j - 1
	}
	return out
}

func formatIssueRefs(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}

func renderCardStatusPill(stageID pipeline.StageID, t pipeline.Task, w pipeline.ActiveWorkerInfo, running bool, now time.Time) string {
	label, style, ok := cardStatusPillSpec(stageID, t, w, running, now)
	if !ok {
		return ""
	}
	return style.Render(label)
}

func (m *Model) buildBranchModal(totalW, totalH int) (string, rect, rect, rect) {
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

func (m *Model) buildClearModal(totalW, totalH int) (string, rect, rect, rect) {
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

func (m *Model) buildConfirmModal(totalW, totalH int, heading string, bodyLines []string, confirmLabel, cancelLabel string, danger bool) (string, rect, rect, rect) {
	ensureStyles()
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

	actionY := y1 + actualH - 2
	btnStartX := x1 + 2
	confirmBox := rect{x1: 0, y1: 0, x2: -1, y2: -1}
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

func (m *Model) buildLogModal(totalW, totalH int) (string, rect) {
	ensureStyles()
	task, ok := m.findModalTask()
	var lines []string
	var heading string
	var metaParts []string
	var wipBanner string

	if !ok {
		heading = "Card Details"
		metaParts = append(metaParts, "unavailable")
		lines = []string{"Item no longer present."}
	} else {
		heading = fmt.Sprintf("Issue #%d · %s", task.IssueNumber, task.IssueTitle)

		w, running := m.active[task.IssueNumber]
		var logs []string
		var wip *pipeline.WorktreeWIP
		var subagents []pipeline.SubagentRef
		if m.ctrl != nil {
			logs = m.ctrl.TaskLogs(task.IssueNumber)
			wip = m.ctrl.TaskWIP(task.IssueNumber)
			if running {
				subagents = m.ctrl.TaskSubagents(task.IssueNumber)
			}
		}

		columns := m.columns()
		taskCol := taskColumnID(columns, task)
		if running {
			label := string(w.Stage)
			if w.WorkKind != "" {
				label = string(w.WorkKind)
			}
			metaParts = append(metaParts, "LIVE "+label)
		} else if task.State == pipeline.StateBlocked || task.PendingAction == pipeline.PendingActionBlock || task.BlockReason != "" {
			metaParts = append(metaParts, "BLOCKED "+string(taskCol))
		} else if task.State == pipeline.StateDone {
			metaParts = append(metaParts, "DONE")
		} else if task.State != "" {
			metaParts = append(metaParts, string(task.State)+" · "+string(taskCol))
		} else {
			metaParts = append(metaParts, string(taskCol))
		}

		if wip != nil {
			branchLabel := wip.Branch
			if branchLabel == "" {
				branchLabel = "(detached)"
			}
			wipBanner = fmt.Sprintf("WIP preserved: %s (%s, %d dirty, %d unpushed)",
				wip.Path, branchLabel, wip.DirtyFiles, wip.UnpushedCommits)
		}

		if task.PRNumber > 0 {
			metaParts = append(metaParts, fmt.Sprintf("PR #%d", task.PRNumber))
		} else {
			metaParts = append(metaParts, "no PR")
		}
		if task.CISummary != "" {
			metaParts = append(metaParts, task.CISummary)
		}
		if running && !w.StartedAt.IsZero() {
			metaParts = append(metaParts, formatDurationShort(m.now.Sub(w.StartedAt)))
		}

		agentLabel := m.opts.AgentLabel
		if running {
			if w.WorkKind == pipeline.WorkVerifyCloseout {
				agentLabel = "deterministic"
			} else if w.Agent.Name != "" {
				agentLabel = w.Agent.ShortLabel()
			}
		} else if task.WorkKind == pipeline.WorkVerifyCloseout {
			agentLabel = "deterministic"
		}
		if agentLabel != "" && agentLabel != "(none)" {
			metaParts = append(metaParts, agentLabel)
		}

		if len(logs) > 0 {
			lines = logs
			if running && len(subagents) > 0 {
				sub := subagents[len(subagents)-1]
				if m.subagentTailConvID == sub.ConversationID && len(m.subagentTailLines) > 0 {
					shortID := sub.ConversationID
					if len(shortID) > 8 {
						shortID = shortID[:8]
					}
					subHeader := fmt.Sprintf("── subagent (%s) ──", shortID)
					if sub.Role != "" {
						subHeader = fmt.Sprintf("── subagent: %s (%s) ──", sub.Role, shortID)
					}
					lines = append(lines, subHeader)
					lines = append(lines, m.subagentTailLines...)
				}
			}
		} else if running {
			lines = []string{"(waiting for worker output...)"}
		} else {
			stageStr := string(task.Stage)
			if stageStr == "" {
				firstTitle := "Design"
				if len(columns) > 0 {
					firstTitle = columnTitle(columns[0])
				}
				stageStr = fmt.Sprintf("(missing; shown in %s)", firstTitle)
			}
			stateStr := string(task.State)
			if stateStr == "" {
				stateStr = "(missing)"
			}
			detail := task.Detail
			if detail == "" && task.BlockReason != "" {
				detail = task.BlockReason
			}
			lines = []string{
				"Title:  " + task.IssueTitle,
				"URL:    " + task.IssueURL,
				"State:  " + stateStr,
				"Stage:  " + stageStr,
				"Detail: " + detail,
			}
			if len(task.Scope) > 0 {
				lines = append(lines, "Scope:  "+strings.Join(task.Scope, ", "))
			}
			if len(task.DependsOn) > 0 {
				lines = append(lines, "Deps:   "+formatIssueRefs(task.DependsOn))
			}
			if task.PRURL != "" {
				lines = append(lines, "PR:     "+task.PRURL)
			}
			if task.CISummary != "" {
				lines = append(lines, "CI:     "+task.CISummary)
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
	if maxCols == 1 {
		return "…"
	}
	var out strings.Builder
	curW := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if curW+rw+1 > maxCols {
			break
		}
		out.WriteRune(r)
		curW += rw
	}
	out.WriteRune('…')
	return out.String()
}
