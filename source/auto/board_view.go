package auto

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

type actionButtonSpec struct {
	id    string
	label string
}

var actionButtons = []actionButtonSpec{
	{id: "start", label: "[▶ Start]"},
	{id: "stop", label: "[■ Stop]"},
	{id: "close", label: "[✓ Close]"},
	{id: "logs", label: "[Logs]"},
	{id: "refresh", label: "[↻ Refresh]"},
}

type columnStyleMeta struct {
	icon        string
	title       string
	dimBorder   lipgloss.Color
	focusBorder lipgloss.Color
	titleColor  lipgloss.Color
}

var columnMetas = [numColumns]columnStyleMeta{
	{icon: "○", title: "Todo", dimBorder: colorTodoBorder, focusBorder: colorTodoFocus, titleColor: lipgloss.Color("252")},
	{icon: "◔", title: "In progress", dimBorder: colorProgressBorder, focusBorder: colorProgressFocus, titleColor: lipgloss.Color("214")},
	{icon: "◎", title: "In review", dimBorder: colorReviewBorder, focusBorder: colorReviewFocus, titleColor: lipgloss.Color("42")},
	{icon: "✓", title: "Done", dimBorder: colorDoneBorder, focusBorder: colorDoneFocus, titleColor: lipgloss.Color("216")},
}

// Visual palette modeled on a dark 4-column Kanban board.
var (
	colorTodoBorder       = lipgloss.Color("240")
	colorTodoFocus        = lipgloss.Color("252")
	colorProgressBorder   = lipgloss.Color("136")
	colorProgressFocus    = lipgloss.Color("214")
	colorReviewBorder     = lipgloss.Color("29")
	colorReviewFocus      = lipgloss.Color("42")
	colorDoneBorder       = lipgloss.Color("138")
	colorDoneFocus        = lipgloss.Color("216")
	colorCardBorder       = lipgloss.Color("238")
	colorCardSelectBorder = lipgloss.Color("229")

	styleHeaderTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15"))
	styleBadgeOn     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("42")).Padding(0, 1)
	styleBadgeOff    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("244")).Padding(0, 1)
	styleCountBadge  = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Background(lipgloss.Color("237")).Padding(0, 1)
	styleButton      = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("237"))
	styleButtonGreen = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42")).Background(lipgloss.Color("237"))
	styleButtonRed   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("203")).Background(lipgloss.Color("237"))
	styleMuted       = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleRunning     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	styleGreen       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	styleRed         = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	styleCyan        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("45"))
	styleFooter      = lipgloss.NewStyle().Foreground(lipgloss.Color("248"))
	styleLogBox      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("63")).Padding(0, 1)
)

func (m *BoardModel) headerPrefix(totalW int) string {
	repoName := "Andon"
	targetBranch := ""
	if m.opts.Config != nil {
		if m.opts.Config.RepoRoot != "" {
			repoName = filepath.Base(m.opts.Config.RepoRoot)
		}
		targetBranch = m.opts.Config.PR.TargetBranch
	}
	title := fmt.Sprintf("Andon · %s (%s)", repoName, targetBranch)
	maxTitle := maxInt(16, totalW/3)
	return " " + styleHeaderTitle.Render(truncateText(title, maxTitle)) + "  "
}

func (m *BoardModel) renderAutoBadge() string {
	if m.autoOn {
		return styleBadgeOn.Render("AUTO: ON")
	}
	return styleBadgeOff.Render("AUTO: OFF")
}

// View renders the 4-column horizontal Kanban board (Todo | In progress | In review | Done).
// Top bar, status bar, and bottom action bar are strictly single-line so mouse coordinates never drift.
func (m *BoardModel) View() string {
	var b strings.Builder

	cols := m.columnBuckets()
	m.clampCursors(cols)
	l := m.computeLayout(cols)

	// Strict single-line top bar (y = 0).
	prefix := m.headerPrefix(l.totalW)
	badge := m.renderAutoBadge()
	slots := styleCyan.Render(fmt.Sprintf("%d/%d", len(m.active), m.opts.MaxParallel))
	topLeft := prefix + badge + "  " + slots
	remTop := l.totalW - lipgloss.Width(topLeft) - 2
	if remTop > 8 {
		closeTag := "manual-close"
		if m.opts.AutoClose {
			closeTag = "auto-close"
		}
		metaText := fmt.Sprintf("%s · %s", closeTag, m.opts.Agent.Display())
		topLeft += "  " + styleMuted.Render(truncateText(metaText, remTop))
	}
	b.WriteString(topLeft + "\n")

	if m.showLogs {
		b.WriteString(m.renderLogOverlay(l.totalW, l.totalH))
		b.WriteString("\n " + styleFooter.Render("[Click / Enter / Esc] back to board   [q] quit"))
		return b.String()
	}

	renderedCols := make([]string, numColumns)
	for c := 0; c < numColumns; c++ {
		renderedCols[c] = m.renderColumn(c, columnMetas[c], cols[c], l.panelInnerW, l.panelInnerH)
	}

	boardRow := lipgloss.JoinHorizontal(lipgloss.Top,
		renderedCols[0], " ",
		renderedCols[1], " ",
		renderedCols[2], " ",
		renderedCols[3],
	)
	b.WriteString(boardRow + "\n")

	// Strict single-line status bar (y = panelOuterH + 1).
	statusBudget := maxInt(20, l.totalW-2)
	switch {
	case m.lastErr != "":
		b.WriteString(" " + styleRed.Render(truncateText("ERROR: "+m.lastErr, statusBudget)) + "\n")
	case m.statusNote != "":
		b.WriteString(" " + styleMuted.Render(truncateText(m.statusNote, statusBudget)) + "\n")
	default:
		b.WriteString("\n")
	}

	// Strict single-line clickable bottom action bar (y = panelOuterH + 2).
	var btnParts []string
	for _, spec := range actionButtons {
		switch spec.id {
		case "start", "close":
			btnParts = append(btnParts, styleButtonGreen.Render(spec.label))
		case "stop":
			btnParts = append(btnParts, styleButtonRed.Render(spec.label))
		default:
			btnParts = append(btnParts, styleButton.Render(spec.label))
		}
	}
	bar := " " + strings.Join(btnParts, "  ")
	remBar := l.totalW - lipgloss.Width(bar) - 2
	if remBar > 12 {
		bar += "  " + styleMuted.Render(truncateText("click AUTO / cards / buttons · keys: ←/→ ↑/↓ a d s c r q", remBar))
	}
	b.WriteString(bar)
	return b.String()
}

func (m *BoardModel) renderColumn(colIdx int, meta columnStyleMeta, items []BoardItem, innerW, innerH int) string {
	focused := colIdx == m.colCursor
	borderColor := meta.dimBorder
	if focused {
		borderColor = meta.focusBorder
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(meta.titleColor)
	header := fmt.Sprintf(" %s %s %s",
		titleStyle.Render(meta.icon),
		titleStyle.Render(meta.title),
		styleCountBadge.Render(fmt.Sprintf("%d", len(items))),
	)
	divider := styleMuted.Render(strings.Repeat("─", maxInt(1, innerW-2)))

	bodyLines := []string{header, " " + divider}
	cardW := maxInt(16, innerW-2)

	if len(items) == 0 {
		emptyText := "Empty"
		if m.snapshot == nil && colIdx == colTodo {
			emptyText = "Loading..."
		}
		emptyBox := lipgloss.NewStyle().
			Width(cardW - 2).
			Height(3).
			Align(lipgloss.Center, lipgloss.Center).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorCardBorder).
			Foreground(lipgloss.Color("242")).
			Render(emptyText)
		bodyLines = append(bodyLines, indentBlock(emptyBox, " "))
	} else {
		start, end := m.visibleWindow(colIdx, len(items), innerH)
		cur := m.rowCursor[colIdx]
		if start > 0 {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▲ %d more above", start)))
		}
		for i := start; i < end; i++ {
			selected := focused && i == cur
			bodyLines = append(bodyLines, indentBlock(m.renderCard(colIdx, items[i], selected, cardW), " "))
		}
		if end < len(items) {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▼ %d more below", len(items)-end)))
		}
	}

	return lipgloss.NewStyle().
		Width(innerW).
		Height(innerH).
		MaxHeight(innerH + 2).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Render(strings.Join(bodyLines, "\n"))
}

func (m *BoardModel) renderCard(colIdx int, it BoardItem, selected bool, cardOuterW int) string {
	textW := maxInt(10, cardOuterW-4)
	w, running := m.active[it.IssueNumber]
	rec := m.history[it.IssueNumber]

	glyph, glyphStyle, rightTag := m.cardHeaderMeta(colIdx, it, w, running, rec)

	prefix := fmt.Sprintf("#%d ", it.IssueNumber)
	glyphW := lipgloss.Width(glyph) + 1
	rightW := 0
	if rightTag != "" {
		rightW = lipgloss.Width(rightTag) + 1
	}
	titleBudget := textW - glyphW - lipgloss.Width(prefix) - rightW
	var leftText string
	if titleBudget > 0 {
		leftText = prefix + truncateText(it.IssueTitle, titleBudget)
	} else {
		leftText = truncateText(prefix+it.IssueTitle, maxInt(1, textW-glyphW-rightW))
	}
	leftHead := glyphStyle.Render(glyph) + " " + lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Render(leftText)
	line1 := leftHead
	if rightTag != "" && textW-lipgloss.Width(leftHead)-lipgloss.Width(rightTag) >= 1 {
		pad := textW - lipgloss.Width(leftHead) - lipgloss.Width(rightTag)
		line1 = leftHead + strings.Repeat(" ", pad) + styleMuted.Render(rightTag)
	}

	sub := it.Detail
	if it.PRNumber > 0 {
		sub = fmt.Sprintf("PR #%d · %s", it.PRNumber, it.PRHeadRef)
	} else if len(it.Scope) > 0 {
		sub = strings.Join(it.Scope, ", ")
	}
	line2 := styleMuted.Render(truncateText(sub, textW))
	pill := m.cardStatusPill(colIdx, it, w, running, rec, textW)

	cardBorder := colorCardBorder
	cardBg := lipgloss.Color("235")
	if selected {
		cardBorder = colorCardSelectBorder
		cardBg = lipgloss.Color("237")
	} else if (rec != nil && rec.Err != "") || it.Stage == StageBlocked || it.Stage == StageInvalid {
		cardBorder = lipgloss.Color("160")
	}

	return lipgloss.NewStyle().
		Width(cardOuterW - 2).
		Height(3).
		MaxHeight(approxCardHeight).
		Padding(0, 1).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(cardBorder).
		Background(cardBg).
		Render(strings.Join([]string{line1, line2, pill}, "\n"))
}

func (m *BoardModel) cardHeaderMeta(colIdx int, it BoardItem, w *activeWorker, running bool, rec *finishedRecord) (string, lipgloss.Style, string) {
	switch {
	case running:
		return "◔", styleRunning, formatDurationShort(m.now.Sub(w.StartedAt))
	case rec != nil && rec.Err != "":
		return "✗", styleRed, ""
	case colIdx == colDone || it.Stage == StageClose:
		return "✓", styleGreen, ""
	case it.Stage == StageBlocked || it.Stage == StageInvalid:
		return "✗", styleRed, ""
	case it.Stage == StageReview:
		return "◎", styleCyan, ""
	case it.Stage == StageFix:
		return "↻", styleRunning, ""
	default:
		return "○", styleMuted, ""
	}
}

func (m *BoardModel) cardStatusPill(colIdx int, it BoardItem, w *activeWorker, running bool, rec *finishedRecord, textW int) string {
	switch {
	case running:
		tail := w.Logs.LastLine()
		if tail == "" {
			tail = "running..."
		}
		return styleRunning.Render(truncateText("⟳ "+tail, textW))
	case rec != nil && rec.Err != "":
		return styleRed.Render(truncateText("✗ ANDON · "+rec.Err, textW))
	case colIdx == colDone:
		return styleGreen.Render(truncateText("✓ merged & closed", textW))
	case it.Stage == StageClose:
		return styleGreen.Render(truncateText("✓ APPROVE · [c] close", textW))
	case it.Stage == StageBlocked || it.Stage == StageInvalid:
		return styleRed.Render(truncateText("✗ "+it.Detail, textW))
	case it.ConflictWith > 0:
		return styleRunning.Render(truncateText(fmt.Sprintf("⊘ conflicts #%d", it.ConflictWith), textW))
	case it.Stage == StageFix:
		return styleRunning.Render(truncateText("↻ "+it.Detail, textW))
	case it.Stage == StageWaitCI:
		return styleMuted.Render(truncateText("◷ "+it.Detail, textW))
	case it.Stage == StageDraft:
		return styleMuted.Render(truncateText("◌ Draft PR", textW))
	case it.Stage == StageReview:
		return styleCyan.Render(truncateText("◎ ready for review", textW))
	default:
		return styleMuted.Render(truncateText("· ready", textW))
	}
}

func (m *BoardModel) renderLogOverlay(totalW, totalH int) string {
	item, ok := m.selectedItem()
	if !ok {
		return styleMuted.Render("  No card selected.")
	}
	var lines []string
	var heading string
	if w, running := m.active[item.IssueNumber]; running {
		heading = fmt.Sprintf("Live Coordinator Logs · Issue #%d (%s, running %s)", item.IssueNumber, w.Item.Stage, formatDurationShort(m.now.Sub(w.StartedAt)))
		lines = w.Logs.Lines()
	} else if rec, exists := m.history[item.IssueNumber]; exists && rec.Logs != nil {
		heading = fmt.Sprintf("Last Coordinator Run · Issue #%d (%s)", item.IssueNumber, rec.Stage)
		lines = rec.Logs.Lines()
	} else {
		heading = fmt.Sprintf("Card Details · Issue #%d (%s)", item.IssueNumber, item.Stage)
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
	}

	maxLines := maxInt(6, totalH-8)
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	if len(lines) == 0 {
		lines = []string{"(waiting for coordinator output...)"}
	}
	boxW := maxInt(40, totalW-4)
	content := styleCyan.Render(heading) + "\n\n" + strings.Join(lines, "\n")
	return styleLogBox.Width(boxW).Render(content)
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
