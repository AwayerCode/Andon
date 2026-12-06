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
	state      pipeline.PipelineState
	label      string
	shortLabel string
}

var lineSwitchSegments = []lineSwitchSpec{
	{state: pipeline.PipelineOn, label: "ON", shortLabel: "ON"},
	{state: pipeline.PipelinePause, label: "PAUSE", shortLabel: "P"},
	{state: pipeline.PipelineOff, label: "OFF", shortLabel: "OFF"},
}

type topBarControlsLayout struct {
	rendered     string
	switchWidths []int
	refreshW     int
	clearW       int
	switchGap    int
	actionGap    int
}

type statusPillSpec struct {
	label      string
	shortLabel string
	style      lipgloss.Style
	dotStyle   lipgloss.Style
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
	stylePillError   lipgloss.Style
	stylePillBlocked lipgloss.Style
	stylePillRunning lipgloss.Style
	stylePillWaiting lipgloss.Style
	stylePillIdle    lipgloss.Style
	stylePillDone    lipgloss.Style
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
	stylePillError = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Background(colorSignalRed).Padding(0, 1)
	stylePillBlocked = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	stylePillRunning = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalGreen).Padding(0, 1)
	stylePillWaiting = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorSignalAmber).Padding(0, 1)
	stylePillIdle = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Background(lipgloss.Color("237")).Padding(0, 1)
	stylePillDone = lipgloss.NewStyle().Foreground(colorSignalGreen).Background(lipgloss.Color("237")).Padding(0, 1)
	styleModalClose = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("237"))
	styleLogBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorModalBorder).Background(colorModalBg).Padding(0, 1)
	styleEmptyBox = lipgloss.NewStyle().Align(lipgloss.Center, lipgloss.Center).Border(lipgloss.RoundedBorder()).BorderForeground(colorSurfaceBorder).Foreground(lipgloss.Color("242"))
	styleColumnBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorSurfaceBorder)
	styleCardBox = lipgloss.NewStyle().Height(1).MaxHeight(compactCardHeight).Border(lipgloss.RoundedBorder()).BorderForeground(colorIdleBorder)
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

func (m *Model) buildTopBarControls(boardOuterW int) topBarControlsLayout {
	padded := boardOuterW >= 62
	compact := boardOuterW < 46
	switchGap := 1
	actionGap := 2
	if compact {
		actionGap = 1
	}

	swParts := make([]string, len(lineSwitchSegments))
	switchWidths := make([]int, len(lineSwitchSegments))
	for i, seg := range lineSwitchSegments {
		s := m.renderSwitchSegment(seg, padded, compact)
		swParts[i] = s
		switchWidths[i] = lipgloss.Width(s)
	}
	refreshStr := m.renderRefreshButton(padded, compact)
	refreshW := lipgloss.Width(refreshStr)
	clearStr := m.renderClearButton(padded, compact)
	clearW := lipgloss.Width(clearStr)

	rendered := strings.Join(swParts, strings.Repeat(" ", switchGap)) +
		strings.Repeat(" ", actionGap) +
		refreshStr +
		strings.Repeat(" ", switchGap) +
		clearStr

	return topBarControlsLayout{
		rendered:     rendered,
		switchWidths: switchWidths,
		refreshW:     refreshW,
		clearW:       clearW,
		switchGap:    switchGap,
		actionGap:    actionGap,
	}
}

func (m *Model) topBarLeftRendered(boardOuterW, controlsW, midGap int) string {
	repoLabel := m.repoDisplayLabel()
	version := strings.TrimSpace(shared.BuildInfo().Version)
	activeLabel := ""
	if n := len(m.active); n > 0 {
		activeLabel = fmt.Sprintf("%d active", n)
	}

	// Reserve 1 leading space + midGap between title block and controls.
	availLeft := boardOuterW - 1 - controlsW - midGap
	if availLeft <= 0 {
		return ""
	}

	var leftContent string
	repoW := lipgloss.Width(repoLabel)
	verW := lipgloss.Width(version)
	actW := lipgloss.Width(activeLabel)
	switch {
	case version != "" && activeLabel != "" && repoW+2+verW+2+actW <= availLeft:
		leftContent = styleHeaderTitle.Render(repoLabel) + "  " + styleMuted.Render(version) + "  " + styleLogDone.Render(activeLabel)
	case activeLabel != "" && repoW+2+actW <= availLeft:
		leftContent = styleHeaderTitle.Render(repoLabel) + "  " + styleLogDone.Render(activeLabel)
	case version != "" && repoW+2+verW <= availLeft:
		leftContent = styleHeaderTitle.Render(repoLabel) + "  " + styleMuted.Render(version)
	default:
		leftContent = styleHeaderTitle.Render(truncateText(repoLabel, availLeft))
	}
	return " " + leftContent
}

func (m *Model) renderTopBar(boardOuterW int) string {
	ensureStyles()
	ctrlBar := m.buildTopBarControls(boardOuterW)
	controlsW := lipgloss.Width(ctrlBar.rendered)
	midGap := 3
	if boardOuterW-controlsW < 18 {
		midGap = 1
	}
	left := m.topBarLeftRendered(boardOuterW, controlsW, midGap)
	if left == "" {
		return ctrlBar.rendered
	}
	return left + strings.Repeat(" ", midGap) + ctrlBar.rendered
}

func (m *Model) renderSwitchSegment(seg lineSwitchSpec, padded, compact bool) string {
	label := seg.label
	if compact {
		label = seg.shortLabel
	}
	var st lipgloss.Style
	if m.pipelineState() != seg.state {
		st = styleSwitchDim
	} else {
		switch seg.state {
		case pipeline.PipelineOn:
			st = styleSwitchOn
		case pipeline.PipelinePause:
			st = styleSwitchPause
		default:
			st = styleSwitchOff
		}
	}
	if !padded {
		st = st.Padding(0, 0)
	}
	return st.Render(label)
}

func (m *Model) renderRefreshButton(padded, compact bool) string {
	label := "REFRESH"
	if compact {
		label = "R"
	}
	st := styleSwitchDim
	if m.refreshing {
		st = styleBtnScanning
	}
	if !padded {
		st = st.Padding(0, 0)
	}
	return st.Render(label)
}

func (m *Model) renderClearButton(padded, compact bool) string {
	label := "CLEAR"
	if compact {
		label = "C"
	}
	st := styleSwitchDim
	if m.clearModal != nil {
		st = styleBtnDanger
	}
	if !padded {
		st = st.Padding(0, 0)
	}
	return st.Render(label)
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
		modal, modalBox, _ := m.buildLogModal(l.totalW, l.totalH)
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
		if c > 0 && l.colGap > 0 {
			parts = append(parts, strings.Repeat(" ", l.colGap))
		}
		var tasks []pipeline.Task
		if c < len(cols) {
			tasks = cols[c]
		}
		parts = append(parts, m.renderColumn(c, col, tasks, l.panelInnerW, l.panelInnerH))
	}

	boardRow := lipgloss.JoinHorizontal(lipgloss.Top, parts...)
	b.WriteString(boardRow + "\n")

	// Single-line monochrome status + minimal key hints aligned strictly within boardOuterW.
	statusText := m.effectiveStatusText()
	footerHint := "[r] refresh  [q] quit"
	if l.boardOuterW < 30 {
		footerHint = "[r] [q]"
	}
	if l.boardOuterW < 12 {
		footerHint = ""
	}
	hintW := lipgloss.Width(footerHint)
	var footerLine string
	if hintW == 0 {
		footerLine = styleMuted.Render(truncateText(statusText, l.boardOuterW))
	} else if l.boardOuterW <= hintW+1 {
		footerLine = styleMuted.Render(truncateText(footerHint, l.boardOuterW))
	} else {
		availStatus := maxInt(0, l.boardOuterW-1-hintW-2)
		leftStatus := truncateText(statusText, availStatus)
		if leftStatus == "" {
			gapW := maxInt(0, l.boardOuterW-1-hintW)
			footerLine = " " + strings.Repeat(" ", gapW) + styleMuted.Render(footerHint)
		} else {
			gapW := maxInt(1, l.boardOuterW-1-lipgloss.Width(leftStatus)-hintW)
			footerLine = " " + styleMuted.Render(leftStatus) + strings.Repeat(" ", gapW) + styleMuted.Render(footerHint)
		}
	}
	b.WriteString(footerLine)

	return b.String()
}

func (m *Model) renderColumn(colIdx int, col pipeline.ColumnSpec, tasks []pipeline.Task, innerW, innerH int) string {
	var header, divider string
	countText := strconv.Itoa(len(tasks))
	if innerW >= 6 {
		dividerW := maxInt(1, innerW-2)
		badgeStyle := styleCountBadge
		if innerW < 12 {
			badgeStyle = badgeStyle.Padding(0, 0)
		}
		badgeStr := badgeStyle.Render(countText)
		badgeW := lipgloss.Width(badgeStr)
		maxTitleW := maxInt(1, dividerW-badgeW-1)
		titleStr := styleColTitle.Render(truncateText(columnTitle(col), maxTitleW))
		headerGap := maxInt(1, dividerW-lipgloss.Width(titleStr)-badgeW)
		header = " " + titleStr + strings.Repeat(" ", headerGap) + badgeStr
		divider = " " + styleMuted.Render(strings.Repeat("─", dividerW))
	} else {
		badgeStr := styleCountBadge.Padding(0, 0).Render(countText)
		badgeW := lipgloss.Width(badgeStr)
		titleAvail := maxInt(0, innerW-badgeW)
		if titleAvail > 0 {
			header = styleColTitle.Render(truncateText(columnTitle(col), titleAvail)) + badgeStr
		} else {
			header = truncateText(countText, innerW)
		}
		divider = styleMuted.Render(strings.Repeat("─", maxInt(1, innerW)))
	}

	bodyLines := []string{header, divider}
	cm := cardMetrics(innerW)
	padStr := strings.Repeat(" ", cm.padX)

	if len(tasks) == 0 {
		emptyText := "Empty"
		if !m.hasSnapshot && colIdx == 0 {
			if strings.TrimSpace(m.lastErr) != "" {
				emptyText = "Sync failed\n[r] retry"
			} else {
				emptyText = "Loading..."
			}
		}
		if cm.bordered {
			emptyH := 1
			if strings.Contains(emptyText, "\n") {
				emptyH = 2
			}
			clippedLines := strings.Split(emptyText, "\n")
			for i, line := range clippedLines {
				clippedLines[i] = truncateText(line, maxInt(1, cm.cardOuterW-2))
			}
			emptyBox := styleEmptyBox.
				Width(cm.cardOuterW - 2).
				Height(emptyH).
				Render(strings.Join(clippedLines, "\n"))
			bodyLines = append(bodyLines, indentBlock(emptyBox, padStr))
		} else {
			firstLine := strings.SplitN(emptyText, "\n", 2)[0]
			bodyLines = append(bodyLines, styleMuted.Render(truncateText(firstLine, innerW)))
		}
	} else {
		start, end := m.visibleWindow(colIdx, len(tasks), innerH, cm.cardHeight)
		if start > 0 {
			upLabel := fmt.Sprintf("  ▲ %d more", start)
			if innerW < 12 {
				upLabel = fmt.Sprintf("▲%d", start)
			}
			bodyLines = append(bodyLines, styleMuted.Render(truncateText(upLabel, innerW)))
		}
		for i := start; i < end; i++ {
			bodyLines = append(bodyLines, indentBlock(m.renderCard(col.ID, tasks[i], cm), padStr))
		}
		if end < len(tasks) {
			downLabel := fmt.Sprintf("  ▼ %d more", len(tasks)-end)
			if innerW < 12 {
				downLabel = fmt.Sprintf("▼%d", len(tasks)-end)
			}
			bodyLines = append(bodyLines, styleMuted.Render(truncateText(downLabel, innerW)))
		}
	}

	return styleColumnBox.
		Width(innerW).
		Height(innerH).
		MaxHeight(innerH + 2).
		Render(strings.Join(bodyLines, "\n"))
}

func (m *Model) renderCard(stageID pipeline.StageID, t pipeline.Task, cm cardLayoutMetrics) string {
	w, running := m.active[t.IssueNumber]
	spec := cardStatusPillSpec(stageID, t, w, running, m.pipelineState(), m.now)
	idRaw := fmt.Sprintf("#%d", t.IssueNumber)

	if !cm.bordered {
		return renderCompactCardRow(idRaw, spec, cm.cardOuterW)
	}

	horizPad := 1
	if cm.cardOuterW < 16 {
		horizPad = 0
	}
	textW := maxInt(1, cm.cardOuterW-2-2*horizPad)
	metaLine := renderCardMetaLine(idRaw, spec, textW)

	return styleCardBox.
		Padding(0, horizPad).
		Width(cm.cardOuterW - 2).
		Render(metaLine)
}

func renderCardMetaLine(idRaw string, spec statusPillSpec, textW int) string {
	idW := lipgloss.Width(idRaw)

	// 1. Full padded pill.
	if pill := spec.style.Render(spec.label); idW+1+lipgloss.Width(pill) <= textW {
		pad := textW - idW - lipgloss.Width(pill)
		return styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
	}
	// 2. Full unpadded pill.
	if pill := spec.style.Padding(0, 0).Render(spec.label); idW+1+lipgloss.Width(pill) <= textW {
		pad := textW - idW - lipgloss.Width(pill)
		return styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
	}
	// 3. Compact dependency shorthand before falling back to shortLabel.
	if strings.HasPrefix(spec.label, "wait dep #") {
		alt := strings.TrimPrefix(spec.label, "wait ")
		if pill := spec.style.Padding(0, 0).Render(alt); idW+1+lipgloss.Width(pill) <= textW {
			pad := textW - idW - lipgloss.Width(pill)
			return styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
		}
	}
	// 4. Short unpadded pill.
	if spec.shortLabel != "" {
		if pill := spec.style.Padding(0, 0).Render(spec.shortLabel); idW+1+lipgloss.Width(pill) <= textW {
			pad := textW - idW - lipgloss.Width(pill)
			return styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
		}
	}
	// 5. Colored status dot + #ID (status is never dropped).
	if textW >= 3 {
		return spec.dotStyle.Render("●") + " " + styleCardID.Render(truncateText(idRaw, textW-2))
	}
	if textW == 2 {
		return spec.dotStyle.Render("●") + styleCardID.Render(truncateText(idRaw, 1))
	}
	return spec.dotStyle.Render("●")
}

func renderCompactCardRow(idRaw string, spec statusPillSpec, textW int) string {
	if textW <= 1 {
		return spec.dotStyle.Render("●")
	}
	idW := lipgloss.Width(idRaw)
	if spec.shortLabel != "" {
		if pill := spec.style.Padding(0, 0).Render(spec.shortLabel); idW+1+lipgloss.Width(pill) <= textW {
			pad := textW - idW - lipgloss.Width(pill)
			return styleCardID.Render(idRaw) + strings.Repeat(" ", pad) + pill
		}
	}
	if textW >= idW+2 {
		return spec.dotStyle.Render("●") + " " + styleCardID.Render(idRaw)
	}
	return spec.dotStyle.Render("●") + styleCardID.Render(truncateText(idRaw, textW-1))
}

func cardStatusPillSpec(stageID pipeline.StageID, t pipeline.Task, w pipeline.ActiveWorkerInfo, running bool, pipeState pipeline.PipelineState, now time.Time) statusPillSpec {
	if t.State == pipeline.StateError {
		return statusPillSpec{label: "error", shortLabel: "err", style: stylePillError, dotStyle: styleLogErr}
	}
	if t.State == pipeline.StateBlocked || t.PendingAction == pipeline.PendingActionBlock || t.BlockReason != "" {
		return statusPillSpec{label: "blocked", shortLabel: "blk", style: stylePillBlocked, dotStyle: styleLogWarn}
	}
	if running || t.SchedulerStatus == pipeline.SchedulerRunning {
		if running && !w.StartedAt.IsZero() {
			d := now.Sub(w.StartedAt)
			return statusPillSpec{
				label:      formatDurationShort(d),
				shortLabel: formatDurationCompact(d),
				style:      stylePillRunning,
				dotStyle:   styleLogDone,
			}
		}
		return statusPillSpec{label: "running", shortLabel: "run", style: stylePillRunning, dotStyle: styleLogDone}
	}
	if stageID == pipeline.StageDone || t.State == pipeline.StateDone {
		return statusPillSpec{label: "done", shortLabel: "ok", style: stylePillDone, dotStyle: styleLogDone}
	}
	switch {
	case t.ConflictWith > 0:
		return statusPillSpec{
			label:      fmt.Sprintf("wait #%d", t.ConflictWith),
			shortLabel: fmt.Sprintf("#%d", t.ConflictWith),
			style:      stylePillWaiting,
			dotStyle:   styleLogWarn,
		}
	case len(t.UnsatisfiedDeps) > 0:
		return statusPillSpec{
			label:      formatDepWaitPill(t.UnsatisfiedDeps),
			shortLabel: fmt.Sprintf("#%d", t.UnsatisfiedDeps[0]),
			style:      stylePillWaiting,
			dotStyle:   styleLogWarn,
		}
	case t.PRIsDraft:
		return statusPillSpec{label: "draft", shortLabel: "dft", style: stylePillWaiting, dotStyle: styleLogWarn}
	case t.SchedulerStatus == pipeline.SchedulerWaiting:
		lower := strings.ToLower(t.WaitReason)
		switch {
		case strings.Contains(lower, "depends_on"):
			if refs := parseIssueRefsFromText(t.WaitReason); len(refs) > 0 {
				return statusPillSpec{
					label:      formatDepWaitPill(refs),
					shortLabel: fmt.Sprintf("#%d", refs[0]),
					style:      stylePillWaiting,
					dotStyle:   styleLogWarn,
				}
			}
			return statusPillSpec{label: "wait dep", shortLabel: "dep", style: stylePillWaiting, dotStyle: styleLogWarn}
		case strings.Contains(lower, "ci") || strings.Contains(lower, "check") || strings.Contains(lower, "pending"):
			return statusPillSpec{label: "wait ci", shortLabel: "ci", style: stylePillWaiting, dotStyle: styleLogWarn}
		case strings.Contains(lower, "retry"):
			return statusPillSpec{label: "retry", shortLabel: "rty", style: stylePillWaiting, dotStyle: styleLogWarn}
		case strings.Contains(lower, "draft"):
			return statusPillSpec{label: "draft", shortLabel: "dft", style: stylePillWaiting, dotStyle: styleLogWarn}
		default:
			return statusPillSpec{label: "wait", shortLabel: "wt", style: stylePillWaiting, dotStyle: styleLogWarn}
		}
	case t.WorkKind == pipeline.WorkImplementRework || t.IsRework:
		lower := strings.ToLower(t.Detail)
		switch {
		case strings.Contains(lower, "ci") || strings.Contains(lower, "check") || strings.Contains(lower, "fail"):
			return statusPillSpec{label: "ci fail", shortLabel: "ci", style: stylePillError, dotStyle: styleLogErr}
		case strings.Contains(lower, "conflict"):
			return statusPillSpec{label: "conflict", shortLabel: "cnf", style: stylePillWaiting, dotStyle: styleLogWarn}
		case strings.Contains(lower, "change") || strings.Contains(lower, "review"):
			return statusPillSpec{label: "changes", shortLabel: "chg", style: stylePillWaiting, dotStyle: styleLogWarn}
		default:
			return statusPillSpec{label: "rework", shortLabel: "fix", style: stylePillWaiting, dotStyle: styleLogWarn}
		}
	case t.WorkKind != pipeline.WorkNone || t.State == pipeline.StateReady || t.State == pipeline.StateInProgress:
		if pipeState == pipeline.PipelineOn {
			return statusPillSpec{label: "queued", shortLabel: "q", style: stylePillIdle, dotStyle: styleMuted}
		}
		return statusPillSpec{label: "ready", shortLabel: "rdy", style: stylePillIdle, dotStyle: styleMuted}
	default:
		return statusPillSpec{label: "idle", shortLabel: "idl", style: stylePillIdle, dotStyle: styleMuted}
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
	outerW := minInt(desiredW, maxInt(12, totalW-2))
	innerTextW := maxInt(6, outerW-4)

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

func (m *Model) buildLogModal(totalW, totalH int) (string, rect, rect) {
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
		} else if task.State == pipeline.StateError {
			metaParts = append(metaParts, "ERROR "+string(taskCol))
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
	outerW := minInt(desiredW, maxInt(12, totalW-2))
	innerTextW := maxInt(6, outerW-4)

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

	canUnblock := ok && m.isTaskUnblockable(task)
	retryBtn := rect{x1: 0, y1: 0, x2: -1, y2: -1}
	var footerRow string
	var btnW int
	if canUnblock {
		var btnRendered string
		btnRendered, btnW = m.renderModalRetryButton(task.IssueNumber, innerTextW)
		hintStr := buildModalRetryFooterHint(innerTextW, btnW, m.unblockingIssue == task.IssueNumber, totalLines > maxBodyLines, startIdx+1, endIdx, totalLines)
		if hintStr != "" {
			footerRow = btnRendered + "  " + styleMuted.Render(hintStr)
		} else {
			footerRow = btnRendered
		}
	} else {
		footerHint := "Click outside / [×] / Esc to close"
		if totalLines > maxBodyLines {
			footerHint = fmt.Sprintf("Lines %d-%d/%d (scroll/↑↓) · Click outside / [×] / Esc to close", startIdx+1, endIdx, totalLines)
		}
		footerRow = styleMuted.Render(truncateText(footerHint, innerTextW))
	}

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
	modalBox := rect{x1: x1, y1: y1, x2: x1 + actualW - 1, y2: y1 + actualH - 1}
	if canUnblock && btnW > 0 {
		btnStartX := x1 + 2
		btnY := y1 + actualH - 2
		retryBtn = rect{x1: btnStartX, y1: btnY, x2: btnStartX + btnW - 1, y2: btnY}
	}
	return modal, modalBox, retryBtn
}

func (m *Model) renderModalRetryButton(issueNum int, innerTextW int) (string, int) {
	btnStyle := styleBtnConfirm
	btnLabel := "[Retry / Unblock]"
	if m.unblockingIssue == issueNum {
		btnStyle = styleBtnScanning
		btnLabel = "Unblocking..."
	} else if innerTextW < 42 {
		btnLabel = "[Retry]"
	}
	rendered := btnStyle.Render(btnLabel)
	if lipgloss.Width(rendered) > innerTextW {
		rendered = btnStyle.Padding(0, 0).Render(truncateText(btnLabel, innerTextW))
	}
	return rendered, lipgloss.Width(rendered)
}

func buildModalRetryFooterHint(innerTextW, btnW int, unblocking, scrollable bool, startLine, endLine, totalLines int) string {
	avail := innerTextW - btnW - 2
	if avail <= 0 {
		return ""
	}
	var candidates []string
	if scrollable {
		lineRange := fmt.Sprintf("Lines %d-%d/%d", startLine, endLine, totalLines)
		if !unblocking {
			candidates = append(candidates,
				lineRange+" (scroll/↑↓) · [u] unblock · Click outside / [×] / Esc to close",
				lineRange+" · [u] unblock · Esc/[×]",
			)
		} else {
			candidates = append(candidates,
				lineRange+" (scroll/↑↓) · Click outside / [×] / Esc to close",
				lineRange+" · Esc / [×] close",
			)
		}
		candidates = append(candidates, lineRange+" · Esc/[×]")
		if unblocking {
			candidates = append(candidates, lineRange)
		}
	}
	if !unblocking {
		candidates = append(candidates,
			"[u] unblock · Click outside / [×] / Esc to close",
			"[u] unblock · Esc / [×] close",
			"[u] unblock · Esc/[×]",
			"[u] · Esc/[×]",
		)
	} else {
		candidates = append(candidates,
			"Click outside / [×] / Esc to close",
			"Esc / [×] close",
		)
	}
	candidates = append(candidates, "Esc/[×]")

	for _, c := range candidates {
		if lipgloss.Width(c) <= avail {
			return c
		}
	}
	if avail >= 5 {
		return truncateText(candidates[len(candidates)-1], avail)
	}
	return ""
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

func formatDurationCompact(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	min := sec / 60
	if min < 60 {
		return fmt.Sprintf("%dm", min)
	}
	return fmt.Sprintf("%dh", min/60)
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
