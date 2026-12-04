package auto

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/AwayerCode/Andon/source/shared"
)

// BoardOptions configures the interactive `andon auto` TUI Kanban whiteboard.
type BoardOptions struct {
	Config      *shared.Config
	Agent       AgentSpec
	AgentErr    string
	MaxParallel int
	Interval    time.Duration
	AutoClose   bool
	MaxRounds   int
	StartAuto   bool

	// Optional hooks for deterministic offline testing (default to Scan and ExecuteItem).
	ScanFn func(ctx context.Context, cfg *shared.Config, maxRounds int) (*Snapshot, error)
	ExecFn func(ctx context.Context, cfg *shared.Config, agent AgentSpec, item BoardItem, autoClose bool, logs *LogBuffer) error
}

// Column index constants matching the 4-column Kanban pipeline (Left -> Right).
const (
	colTodo       = 0
	colInProgress = 1
	colInReview   = 2
	colDone       = 3
	numColumns    = 4
)

type activeWorker struct {
	Item      BoardItem
	StartedAt time.Time
	Logs      *LogBuffer
	Cancel    context.CancelFunc
}

type finishedRecord struct {
	Item       BoardItem
	Stage      Stage
	FinishedAt time.Time
	Err        string
	Logs       *LogBuffer
}

type (
	uiTickMsg      time.Time
	refreshTickMsg time.Time
	scanResultMsg  struct {
		snap *Snapshot
		err  error
	}
	workerDoneMsg struct {
		issueNumber int
		stage       Stage
		err         error
	}
)

// BoardModel implements tea.Model for the 4-column horizontal Andon Kanban TUI.
type BoardModel struct {
	ctx        context.Context
	opts       BoardOptions
	autoOn     bool
	width      int
	height     int
	colCursor  int
	rowCursor  [numColumns]int
	showLogs   bool
	scanning   bool
	statusNote string
	lastErr    string
	snapshot   *Snapshot
	active     map[int]*activeWorker
	history    map[int]*finishedRecord
	doneItems  []BoardItem
	now        time.Time
}

// NewBoardModel constructs a Bubble Tea model for the 4-column Andon Kanban board.
func NewBoardModel(ctx context.Context, opts BoardOptions) *BoardModel {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.MaxParallel <= 0 {
		opts.MaxParallel = DefaultParallel
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}
	if opts.MaxRounds <= 0 {
		opts.MaxRounds = DefaultMaxRounds
	}
	if opts.ScanFn == nil {
		opts.ScanFn = Scan
	}
	if opts.ExecFn == nil {
		opts.ExecFn = ExecuteItem
	}

	autoOn := opts.StartAuto && opts.Agent.Name != ""
	note := "Syncing GitHub..."
	if opts.AgentErr != "" {
		note = opts.AgentErr + " (board running in monitor/manual-close mode)"
	}

	return &BoardModel{
		ctx:        ctx,
		opts:       opts,
		autoOn:     autoOn,
		width:      120,
		height:     34,
		colCursor:  colTodo,
		scanning:   true,
		statusNote: note,
		active:     make(map[int]*activeWorker),
		history:    make(map[int]*finishedRecord),
		now:        time.Now(),
	}
}

// Init kicks off the initial GitHub scan and periodic UI/refresh tickers.
func (m *BoardModel) Init() tea.Cmd {
	return tea.Batch(
		m.scanCmd(),
		uiTickCmd(),
		refreshTickCmd(m.opts.Interval),
	)
}

func uiTickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg {
		return uiTickMsg(t)
	})
}

func refreshTickCmd(interval time.Duration) tea.Cmd {
	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return refreshTickMsg(t)
	})
}

func (m *BoardModel) scanCmd() tea.Cmd {
	cfg := m.opts.Config
	maxRounds := m.opts.MaxRounds
	scanFn := m.opts.ScanFn
	ctx := m.ctx
	return func() tea.Msg {
		snap, err := scanFn(ctx, cfg, maxRounds)
		return scanResultMsg{snap: snap, err: err}
	}
}

func (m *BoardModel) launchItem(item BoardItem) tea.Cmd {
	if _, running := m.active[item.IssueNumber]; running {
		return nil
	}
	if item.Stage != StageClose && m.opts.Agent.Name == "" {
		m.statusNote = "Cannot dispatch: no headless coordinator agent configured (pass --agent \"<cmd>\")"
		return nil
	}

	wctx, cancel := context.WithCancel(m.ctx)
	logs := &LogBuffer{}
	m.active[item.IssueNumber] = &activeWorker{
		Item:      item,
		StartedAt: time.Now(),
		Logs:      logs,
		Cancel:    cancel,
	}
	delete(m.history, item.IssueNumber)
	m.statusNote = fmt.Sprintf("Dispatched Issue #%d (%s) to coordinator", item.IssueNumber, item.Stage)

	cfg := m.opts.Config
	agent := m.opts.Agent
	autoClose := m.opts.AutoClose
	execFn := m.opts.ExecFn
	return func() tea.Msg {
		err := execFn(wctx, cfg, agent, item, autoClose, logs)
		return workerDoneMsg{
			issueNumber: item.IssueNumber,
			stage:       item.Stage,
			err:         err,
		}
	}
}

func (m *BoardModel) autoDispatchCmds() []tea.Cmd {
	if !m.autoOn || m.snapshot == nil {
		return nil
	}
	activeIssues := make(map[int]bool, len(m.active))
	var activeWriteScopes [][]string
	for num, w := range m.active {
		activeIssues[num] = true
		if w.Item.IsWriteStage() {
			activeWriteScopes = append(activeWriteScopes, w.Item.Scope)
		}
	}

	candidates := make([]BoardItem, 0, len(m.snapshot.Items))
	for _, it := range m.snapshot.Items {
		if rec, ok := m.history[it.IssueNumber]; ok && rec.Err != "" {
			continue
		}
		candidates = append(candidates, it)
	}

	batch := PlanDispatch(candidates, activeIssues, activeWriteScopes, m.opts.MaxParallel, m.opts.AutoClose)
	var cmds []tea.Cmd
	for _, it := range batch {
		if cmd := m.launchItem(it); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return cmds
}

func (m *BoardModel) columnBuckets() [numColumns][]BoardItem {
	var cols [numColumns][]BoardItem
	if m.snapshot != nil {
		for _, it := range m.snapshot.Items {
			_, running := m.active[it.IssueNumber]
			switch {
			case running && (it.Stage == StageReview || it.Stage == StageClose):
				cols[colInReview] = append(cols[colInReview], it)
			case running:
				cols[colInProgress] = append(cols[colInProgress], it)
			case it.Stage == StageImplement || it.Stage == StageInvalid:
				cols[colTodo] = append(cols[colTodo], it)
			case it.Stage == StageReview || it.Stage == StageClose:
				cols[colInReview] = append(cols[colInReview], it)
			default:
				// StageFix, StageWaitCI, StageDraft, StageBlocked stay visible in In progress
				cols[colInProgress] = append(cols[colInProgress], it)
			}
		}
	}
	cols[colDone] = append(cols[colDone], m.doneItems...)
	return cols
}

func (m *BoardModel) clampCursors(cols [numColumns][]BoardItem) {
	if m.colCursor < 0 {
		m.colCursor = 0
	}
	if m.colCursor >= numColumns {
		m.colCursor = numColumns - 1
	}
	for c := 0; c < numColumns; c++ {
		if len(cols[c]) == 0 {
			m.rowCursor[c] = 0
		} else if m.rowCursor[c] >= len(cols[c]) {
			m.rowCursor[c] = len(cols[c]) - 1
		} else if m.rowCursor[c] < 0 {
			m.rowCursor[c] = 0
		}
	}
}

func (m *BoardModel) selectedItem() (BoardItem, bool) {
	cols := m.columnBuckets()
	m.clampCursors(cols)
	list := cols[m.colCursor]
	if len(list) == 0 {
		return BoardItem{}, false
	}
	return list[m.rowCursor[m.colCursor]], true
}

func (m *BoardModel) focusFirstNonEmptyColumn() {
	cols := m.columnBuckets()
	if len(cols[m.colCursor]) > 0 {
		return
	}
	for c := 0; c < numColumns; c++ {
		if len(cols[c]) > 0 {
			m.colCursor = c
			return
		}
	}
}

func (m *BoardModel) recordDone(item BoardItem) {
	for _, existing := range m.doneItems {
		if existing.IssueNumber == item.IssueNumber {
			return
		}
	}
	item.Stage = StageClose
	item.Detail = "closed & merged"
	m.doneItems = append([]BoardItem{item}, m.doneItems...)
}

func (m *BoardModel) cancelAllWorkers() {
	for _, w := range m.active {
		if w.Cancel != nil {
			w.Cancel()
		}
	}
}

// Update handles Bubble Tea messages (2D Kanban navigation, ticks, scan results, worker completions).
func (m *BoardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case uiTickMsg:
		m.now = time.Time(msg)
		return m, uiTickCmd()

	case refreshTickMsg:
		if m.scanning {
			return m, refreshTickCmd(m.opts.Interval)
		}
		m.scanning = true
		return m, tea.Batch(m.scanCmd(), refreshTickCmd(m.opts.Interval))

	case scanResultMsg:
		m.scanning = false
		if msg.err != nil {
			m.lastErr = msg.err.Error()
			m.statusNote = "Refresh failed: " + msg.err.Error()
			return m, nil
		}
		m.lastErr = ""
		m.snapshot = msg.snap
		m.clampCursors(m.columnBuckets())
		m.focusFirstNonEmptyColumn()
		m.statusNote = fmt.Sprintf("Synced %d open item(s) at %s", len(msg.snap.Items), msg.snap.RefreshedAt.Format("15:04:05"))
		cmds := m.autoDispatchCmds()
		return m, tea.Batch(cmds...)

	case workerDoneMsg:
		w := m.active[msg.issueNumber]
		delete(m.active, msg.issueNumber)
		var (
			logs *LogBuffer
			item BoardItem
		)
		if w != nil {
			if w.Cancel != nil {
				w.Cancel()
			}
			logs = w.Logs
			item = w.Item
		}
		rec := &finishedRecord{
			Item:       item,
			Stage:      msg.stage,
			FinishedAt: time.Now(),
			Logs:       logs,
		}
		if msg.err != nil {
			rec.Err = msg.err.Error()
			m.statusNote = fmt.Sprintf("ANDON: Issue #%d (%s) stopped: %v", msg.issueNumber, msg.stage, msg.err)
		} else {
			if msg.stage == StageClose && item.IssueNumber > 0 {
				m.recordDone(item)
			}
			m.statusNote = fmt.Sprintf("Finished Issue #%d (%s); syncing GitHub...", msg.issueNumber, msg.stage)
		}
		m.history[msg.issueNumber] = rec
		m.scanning = true
		return m, m.scanCmd()

	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			m.cancelAllWorkers()
			return m, tea.Quit

		case "esc":
			if m.showLogs {
				m.showLogs = false
			}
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
			if !m.autoOn && m.opts.Agent.Name == "" {
				m.statusNote = "Cannot enable AUTO: no headless coordinator agent configured (pass --agent \"<cmd>\")"
				return m, nil
			}
			m.autoOn = !m.autoOn
			if m.autoOn {
				m.statusNote = "Auto dispatch ON"
				cmds := m.autoDispatchCmds()
				return m, tea.Batch(cmds...)
			}
			m.statusNote = "Auto dispatch OFF (manual mode)"
			return m, nil

		case "r":
			if !m.scanning {
				m.scanning = true
				m.statusNote = "Refreshing GitHub..."
				return m, m.scanCmd()
			}
			return m, nil

		case "d":
			if m.colCursor == colDone {
				return m, nil
			}
			item, ok := m.selectedItem()
			if !ok {
				return m, nil
			}
			if item.Stage != StageImplement && item.Stage != StageReview && item.Stage != StageFix {
				m.statusNote = fmt.Sprintf("Issue #%d is in stage %q (press [c] on approved PRs to close)", item.IssueNumber, item.Stage)
				return m, nil
			}
			return m, m.launchItem(item)

		case "c":
			if m.colCursor == colDone {
				return m, nil
			}
			item, ok := m.selectedItem()
			if !ok {
				return m, nil
			}
			if item.Stage != StageClose {
				m.statusNote = fmt.Sprintf("Issue #%d is not ready to close (stage: %s)", item.IssueNumber, item.Stage)
				return m, nil
			}
			return m, m.launchItem(item)
		}
	}
	return m, nil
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
	styleMuted       = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleRunning     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	styleGreen       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	styleRed         = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	styleCyan        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("45"))
	styleFooter      = lipgloss.NewStyle().Foreground(lipgloss.Color("248"))
	styleLogBox      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("63")).Padding(0, 1)
)

// View renders the 4-column horizontal Kanban board (Todo | In progress | In review | Done).
func (m *BoardModel) View() string {
	var b strings.Builder

	totalWidth := m.width
	if totalWidth < 80 {
		totalWidth = 80
	}
	totalHeight := m.height
	if totalHeight < 20 {
		totalHeight = 20
	}

	repoName := "Andon"
	targetBranch := ""
	if m.opts.Config != nil {
		if m.opts.Config.RepoRoot != "" {
			repoName = filepath.Base(m.opts.Config.RepoRoot)
		}
		targetBranch = m.opts.Config.PR.TargetBranch
	}

	autoBadge := styleBadgeOff.Render("AUTO: OFF")
	if m.autoOn {
		autoBadge = styleBadgeOn.Render("AUTO: ON")
	}
	closeTag := "manual-close"
	if m.opts.AutoClose {
		closeTag = "auto-close"
	}

	topBar := fmt.Sprintf(" %s  %s  %s  %s  %s",
		styleHeaderTitle.Render(fmt.Sprintf("Andon Board · %s (%s)", repoName, targetBranch)),
		autoBadge,
		styleCyan.Render(fmt.Sprintf("active %d/%d", len(m.active), m.opts.MaxParallel)),
		styleMuted.Render(closeTag),
		styleMuted.Render("coordinator: "+m.opts.Agent.Display()),
	)
	b.WriteString(topBar + "\n")

	if m.showLogs {
		b.WriteString(m.renderLogOverlay(totalWidth, totalHeight))
		b.WriteString("\n " + styleFooter.Render("[Enter/Esc] back to board   [q] quit"))
		return b.String()
	}

	cols := m.columnBuckets()
	m.clampCursors(cols)

	// 4 equal-width columns with 1-char gaps between panels.
	gap := 1
	panelOuterW := (totalWidth - gap*(numColumns-1)) / numColumns
	if panelOuterW < 20 {
		panelOuterW = 20
	}
	panelInnerW := panelOuterW - 2 // subtract left/right border
	panelInnerH := totalHeight - 5 // reserve top bar + borders + status/footer
	if panelInnerH < 10 {
		panelInnerH = 10
	}

	type colMeta struct {
		icon        string
		title       string
		dimBorder   lipgloss.Color
		focusBorder lipgloss.Color
		titleColor  lipgloss.Color
	}
	metas := [numColumns]colMeta{
		{icon: "○", title: "Todo", dimBorder: colorTodoBorder, focusBorder: colorTodoFocus, titleColor: lipgloss.Color("252")},
		{icon: "◔", title: "In progress", dimBorder: colorProgressBorder, focusBorder: colorProgressFocus, titleColor: lipgloss.Color("214")},
		{icon: "◎", title: "In review", dimBorder: colorReviewBorder, focusBorder: colorReviewFocus, titleColor: lipgloss.Color("42")},
		{icon: "✓", title: "Done", dimBorder: colorDoneBorder, focusBorder: colorDoneFocus, titleColor: lipgloss.Color("216")},
	}

	renderedCols := make([]string, numColumns)
	for c := 0; c < numColumns; c++ {
		renderedCols[c] = m.renderColumn(c, metas[c].icon, metas[c].title, metas[c].titleColor, metas[c].dimBorder, metas[c].focusBorder, cols[c], panelInnerW, panelInnerH)
	}

	spacer := strings.Repeat(" ", gap)
	boardRow := lipgloss.JoinHorizontal(lipgloss.Top,
		renderedCols[0], spacer,
		renderedCols[1], spacer,
		renderedCols[2], spacer,
		renderedCols[3],
	)
	b.WriteString(boardRow + "\n")

	if m.lastErr != "" {
		b.WriteString(" " + styleRed.Render("ERROR: "+m.lastErr) + "\n")
	} else if m.statusNote != "" {
		b.WriteString(" " + styleMuted.Render(m.statusNote) + "\n")
	}
	b.WriteString(" " + styleFooter.Render("[←/→] column  [↑/↓] card  [a] toggle auto  [d] dispatch  [c] close PR  [Enter] logs  [r] refresh  [q] quit"))
	return b.String()
}

func (m *BoardModel) renderColumn(colIdx int, icon, title string, titleColor, dimBorder, focusBorder lipgloss.Color, items []BoardItem, innerW, innerH int) string {
	focused := colIdx == m.colCursor
	borderColor := dimBorder
	if focused {
		borderColor = focusBorder
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(titleColor)
	header := fmt.Sprintf(" %s %s %s",
		titleStyle.Render(icon),
		titleStyle.Render(title),
		styleCountBadge.Render(fmt.Sprintf("%d", len(items))),
	)
	divider := styleMuted.Render(strings.Repeat("─", maxInt(1, innerW-2)))

	var bodyLines []string
	bodyLines = append(bodyLines, header, " "+divider)

	cardW := innerW - 2 // padding inside column
	if cardW < 16 {
		cardW = 16
	}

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
		// Fit cards around the selected row cursor so long columns scroll smoothly.
		const approxCardHeight = 5
		maxVisible := (innerH - 2) / approxCardHeight
		if maxVisible < 1 {
			maxVisible = 1
		}
		start := 0
		cur := m.rowCursor[colIdx]
		if cur >= maxVisible {
			start = cur - maxVisible + 1
		}
		end := start + maxVisible
		if end > len(items) {
			end = len(items)
		}
		if start > 0 {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▲ %d more above", start)))
		}
		for i := start; i < end; i++ {
			selected := focused && i == cur
			card := m.renderCard(colIdx, items[i], selected, cardW)
			bodyLines = append(bodyLines, indentBlock(card, " "))
		}
		if end < len(items) {
			bodyLines = append(bodyLines, styleMuted.Render(fmt.Sprintf("  ▼ %d more below", len(items)-end)))
		}
	}

	colStyle := lipgloss.NewStyle().
		Width(innerW).
		Height(innerH).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor)

	return colStyle.Render(strings.Join(bodyLines, "\n"))
}

func (m *BoardModel) renderCard(colIdx int, it BoardItem, selected bool, cardOuterW int) string {
	textW := cardOuterW - 4 // border (2) + horizontal padding (2)
	if textW < 10 {
		textW = 10
	}

	w, running := m.active[it.IssueNumber]
	rec := m.history[it.IssueNumber]

	// Line 1: status glyph + #num + title + right-aligned timer (when active)
	glyph := "○"
	glyphStyle := styleMuted
	rightTag := ""
	switch {
	case running:
		glyph = "◔"
		glyphStyle = styleRunning
		rightTag = formatDurationShort(m.now.Sub(w.StartedAt))
	case rec != nil && rec.Err != "":
		glyph = "✗"
		glyphStyle = styleRed
	case colIdx == colDone:
		glyph = "✓"
		glyphStyle = styleGreen
	case it.Stage == StageClose:
		glyph = "✓"
		glyphStyle = styleGreen
	case it.Stage == StageBlocked || it.Stage == StageInvalid:
		glyph = "✗"
		glyphStyle = styleRed
	case it.Stage == StageReview:
		glyph = "◎"
		glyphStyle = styleCyan
	case it.Stage == StageFix:
		glyph = "↻"
		glyphStyle = styleRunning
	}

	prefix := fmt.Sprintf("#%d ", it.IssueNumber)
	titleBudget := textW - len([]rune(prefix)) - 2
	if rightTag != "" {
		titleBudget -= len([]rune(rightTag)) + 1
	}
	if titleBudget < 6 {
		titleBudget = 6
	}
	titleStr := truncateText(it.IssueTitle, titleBudget)
	leftHead := glyphStyle.Render(glyph) + " " + lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Render(prefix+titleStr)
	line1 := leftHead
	if rightTag != "" {
		pad := textW - lipgloss.Width(leftHead) - len([]rune(rightTag))
		if pad < 1 {
			pad = 1
		}
		line1 = leftHead + strings.Repeat(" ", pad) + styleMuted.Render(rightTag)
	}

	// Line 2: compact subtitle (PR ref or scope)
	var sub string
	switch {
	case it.PRNumber > 0:
		sub = fmt.Sprintf("PR #%d · %s", it.PRNumber, it.PRHeadRef)
	case len(it.Scope) > 0:
		sub = strings.Join(it.Scope, ", ")
	default:
		sub = it.Detail
	}
	line2 := styleMuted.Render(truncateText(sub, textW))

	// Line 3: compact status pill (matching the bottom activity pill in Kanban cards)
	var pill string
	switch {
	case running:
		tail := w.Logs.LastLine()
		if tail == "" {
			tail = "coordinator running..."
		}
		pill = styleRunning.Render("⟳ " + truncateText(tail, textW-2))
	case rec != nil && rec.Err != "":
		pill = styleRed.Render("✗ ANDON · " + truncateText(rec.Err, textW-10))
	case colIdx == colDone:
		pill = styleGreen.Render("✓ merged & closed")
	case it.Stage == StageClose:
		pill = styleGreen.Render("✓ APPROVE · [c] close")
	case it.Stage == StageBlocked || it.Stage == StageInvalid:
		pill = styleRed.Render("✗ " + truncateText(it.Detail, textW-2))
	case it.ConflictWith > 0:
		pill = styleRunning.Render(fmt.Sprintf("⊘ scope conflicts #%d", it.ConflictWith))
	case it.Stage == StageFix:
		pill = styleRunning.Render("↻ " + truncateText(it.Detail, textW-2))
	case it.Stage == StageWaitCI:
		pill = styleMuted.Render("◷ " + truncateText(it.Detail, textW-2))
	case it.Stage == StageDraft:
		pill = styleMuted.Render("◌ Draft PR")
	case it.Stage == StageReview:
		pill = styleCyan.Render("◎ ready for review")
	default:
		pill = styleMuted.Render("· ready")
	}

	cardBorder := colorCardBorder
	cardBg := lipgloss.Color("235")
	if selected {
		cardBorder = colorCardSelectBorder
		cardBg = lipgloss.Color("237")
	} else if rec != nil && rec.Err != "" || it.Stage == StageBlocked || it.Stage == StageInvalid {
		cardBorder = lipgloss.Color("160")
	}

	cardStyle := lipgloss.NewStyle().
		Width(cardOuterW - 2).
		Padding(0, 1).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(cardBorder).
		Background(cardBg)

	return cardStyle.Render(strings.Join([]string{line1, line2, pill}, "\n"))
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

	maxLines := totalH - 8
	if maxLines < 6 {
		maxLines = 6
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	if len(lines) == 0 {
		lines = []string{"(waiting for coordinator output...)"}
	}
	boxW := totalW - 4
	if boxW < 40 {
		boxW = 40
	}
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

func truncateText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// RunBoard launches the interactive 4-column Bubble Tea Kanban whiteboard in the terminal.
func RunBoard(ctx context.Context, opts BoardOptions) error {
	model := NewBoardModel(ctx, opts)
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithContext(ctx))
	_, err := p.Run()
	return err
}
