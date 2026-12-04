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

// BoardOptions configures the interactive `andon auto` TUI whiteboard.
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
	ExecFn func(ctx context.Context, cfg *shared.Config, agent AgentSpec, item BoardItem, logs *LogBuffer) error
}

type activeWorker struct {
	Item      BoardItem
	StartedAt time.Time
	Logs      *LogBuffer
	Cancel    context.CancelFunc
}

type finishedRecord struct {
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

// BoardModel implements tea.Model for the live Andon TUI whiteboard.
type BoardModel struct {
	ctx        context.Context
	opts       BoardOptions
	autoOn     bool
	width      int
	height     int
	cursor     int
	showLogs   bool
	scanning   bool
	statusNote string
	lastErr    string
	snapshot   *Snapshot
	active     map[int]*activeWorker
	history    map[int]*finishedRecord
	now        time.Time
}

// NewBoardModel constructs a Bubble Tea model for the Andon live board.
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
	note := "Refreshing GitHub..."
	if opts.AgentErr != "" {
		note = opts.AgentErr + " (board running in monitor/manual-close mode)"
	}

	return &BoardModel{
		ctx:        ctx,
		opts:       opts,
		autoOn:     autoOn,
		width:      100,
		height:     30,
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
		m.statusNote = "Cannot dispatch: no headless agent configured (pass --agent \"<cmd>\")"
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
	m.statusNote = fmt.Sprintf("Dispatched Issue #%d (%s)", item.IssueNumber, item.Stage)

	cfg := m.opts.Config
	agent := m.opts.Agent
	execFn := m.opts.ExecFn
	return func() tea.Msg {
		err := execFn(wctx, cfg, agent, item, logs)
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

	// Exclude items that failed in-session until human retries manually (`d`).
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

func (m *BoardModel) orderedItems() []BoardItem {
	if m.snapshot == nil {
		return nil
	}
	var activeItems, closeItems, queueItems, blockedItems []BoardItem
	for _, it := range m.snapshot.Items {
		_, isRunning := m.active[it.IssueNumber]
		rec := m.history[it.IssueNumber]
		switch {
		case isRunning:
			activeItems = append(activeItems, it)
		case rec != nil && rec.Err != "":
			blockedItems = append(blockedItems, it)
		case it.Stage == StageClose:
			closeItems = append(closeItems, it)
		case it.Stage == StageBlocked || it.Stage == StageInvalid:
			blockedItems = append(blockedItems, it)
		default:
			queueItems = append(queueItems, it)
		}
	}
	out := make([]BoardItem, 0, len(m.snapshot.Items))
	out = append(out, activeItems...)
	out = append(out, closeItems...)
	out = append(out, queueItems...)
	out = append(out, blockedItems...)
	return out
}

func (m *BoardModel) selectedItem() (BoardItem, bool) {
	items := m.orderedItems()
	if len(items) == 0 {
		return BoardItem{}, false
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(items) {
		m.cursor = len(items) - 1
	}
	return items[m.cursor], true
}

func (m *BoardModel) cancelAllWorkers() {
	for _, w := range m.active {
		if w.Cancel != nil {
			w.Cancel()
		}
	}
}

// Update handles Bubble Tea messages (key presses, ticks, scan results, worker completions).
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
		if items := m.orderedItems(); m.cursor >= len(items) && len(items) > 0 {
			m.cursor = len(items) - 1
		}
		m.statusNote = fmt.Sprintf("Synced %d open item(s) at %s", len(msg.snap.Items), msg.snap.RefreshedAt.Format("15:04:05"))
		cmds := m.autoDispatchCmds()
		return m, tea.Batch(cmds...)

	case workerDoneMsg:
		w := m.active[msg.issueNumber]
		delete(m.active, msg.issueNumber)
		var logs *LogBuffer
		if w != nil {
			if w.Cancel != nil {
				w.Cancel()
			}
			logs = w.Logs
		}
		rec := &finishedRecord{
			Stage:      msg.stage,
			FinishedAt: time.Now(),
			Logs:       logs,
		}
		if msg.err != nil {
			rec.Err = msg.err.Error()
			m.statusNote = fmt.Sprintf("ANDON: Issue #%d (%s) failed: %v", msg.issueNumber, msg.stage, msg.err)
		} else {
			m.statusNote = fmt.Sprintf("Completed Issue #%d (%s); refreshing GitHub...", msg.issueNumber, msg.stage)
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
				return m, nil
			}
			return m, nil

		case "enter":
			if _, ok := m.selectedItem(); ok {
				m.showLogs = !m.showLogs
			}
			return m, nil

		case "up", "k":
			if !m.showLogs && m.cursor > 0 {
				m.cursor--
			}
			return m, nil

		case "down", "j":
			if !m.showLogs {
				items := m.orderedItems()
				if m.cursor < len(items)-1 {
					m.cursor++
				}
			}
			return m, nil

		case "a":
			if !m.autoOn && m.opts.Agent.Name == "" {
				m.statusNote = "Cannot enable AUTO: no headless agent configured (pass --agent \"<cmd>\")"
				return m, nil
			}
			m.autoOn = !m.autoOn
			if m.autoOn {
				m.statusNote = "Auto dispatch enabled"
				cmds := m.autoDispatchCmds()
				return m, tea.Batch(cmds...)
			}
			m.statusNote = "Auto dispatch paused (manual mode)"
			return m, nil

		case "r":
			if !m.scanning {
				m.scanning = true
				m.statusNote = "Refreshing GitHub..."
				return m, m.scanCmd()
			}
			return m, nil

		case "d":
			item, ok := m.selectedItem()
			if !ok {
				return m, nil
			}
			if item.Stage != StageImplement && item.Stage != StageReview && item.Stage != StageFix {
				m.statusNote = fmt.Sprintf("Issue #%d is in stage %q (use [c] to close approved PRs)", item.IssueNumber, item.Stage)
				return m, nil
			}
			return m, m.launchItem(item)

		case "c":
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

// Styles for the Andon live board.
var (
	styleTitle      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15"))
	styleBadgeOn    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("42")).Padding(0, 1)
	styleBadgeOff   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("244")).Padding(0, 1)
	styleSection    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("75")).MarginTop(1)
	styleSelected   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Background(lipgloss.Color("236"))
	styleActive     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("45"))
	styleClose      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	styleBlocked    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	styleWarn       = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	styleMuted      = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleFooter     = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).MarginTop(1)
	styleLogBox     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("63")).Padding(0, 1)
)

// View renders the live Andon terminal whiteboard.
func (m *BoardModel) View() string {
	var b strings.Builder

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
	slots := fmt.Sprintf("[%d/%d]", len(m.active), m.opts.MaxParallel)
	closeMode := "manual-close"
	if m.opts.AutoClose {
		closeMode = "auto-close"
	}
	header := fmt.Sprintf("%s  %s  %s  %s  %s",
		styleTitle.Render(fmt.Sprintf("Andon Live Board · %s (%s)", repoName, targetBranch)),
		autoBadge,
		styleActive.Render(slots),
		styleMuted.Render(closeMode),
		styleMuted.Render("agent: "+m.opts.Agent.Display()),
	)
	b.WriteString(header + "\n")
	b.WriteString(styleMuted.Render(strings.Repeat("─", clampWidth(m.width))) + "\n")

	if m.showLogs {
		b.WriteString(m.renderLogOverlay())
		b.WriteString("\n" + styleFooter.Render("[Enter/Esc] back to board   [q] quit"))
		return b.String()
	}

	items := m.orderedItems()
	if m.snapshot == nil {
		b.WriteString("\n" + styleMuted.Render("  Loading live Issues and PRs from GitHub...") + "\n")
	} else if len(items) == 0 {
		b.WriteString("\n" + styleMuted.Render("  No open non-exempt Issues found on GitHub.") + "\n")
	} else {
		m.renderSections(&b, items)
	}

	b.WriteString("\n" + styleMuted.Render(strings.Repeat("─", clampWidth(m.width))) + "\n")
	if m.lastErr != "" {
		b.WriteString(styleBlocked.Render("ERROR: "+m.lastErr) + "\n")
	} else if m.statusNote != "" {
		b.WriteString(styleMuted.Render(m.statusNote) + "\n")
	}
	b.WriteString(styleFooter.Render("[↑/↓] select  [a] toggle auto  [d] dispatch  [c] close PR  [Enter] logs  [r] refresh  [q] quit"))
	return b.String()
}

func (m *BoardModel) renderSections(b *strings.Builder, items []BoardItem) {
	type row struct {
		idx  int
		item BoardItem
	}
	var activeRows, closeRows, queueRows, blockedRows []row
	for i, it := range items {
		_, isRunning := m.active[it.IssueNumber]
		rec := m.history[it.IssueNumber]
		switch {
		case isRunning:
			activeRows = append(activeRows, row{i, it})
		case rec != nil && rec.Err != "":
			blockedRows = append(blockedRows, row{i, it})
		case it.Stage == StageClose:
			closeRows = append(closeRows, row{i, it})
		case it.Stage == StageBlocked || it.Stage == StageInvalid:
			blockedRows = append(blockedRows, row{i, it})
		default:
			queueRows = append(queueRows, row{i, it})
		}
	}

	writeGroup := func(title string, rows []row) {
		if len(rows) == 0 {
			return
		}
		b.WriteString(styleSection.Render(title) + "\n")
		for _, r := range rows {
			line := m.formatRow(r.item)
			if r.idx == m.cursor {
				b.WriteString(styleSelected.Render(" > "+line) + "\n")
			} else {
				b.WriteString("   " + line + "\n")
			}
		}
	}

	writeGroup("ACTIVE", activeRows)
	writeGroup("READY TO CLOSE", closeRows)
	writeGroup("QUEUE / IN-FLIGHT", queueRows)
	writeGroup("BLOCKED / ANDON", blockedRows)
}

func (m *BoardModel) formatRow(it BoardItem) string {
	ref := fmt.Sprintf("#%-4d", it.IssueNumber)
	if it.PRNumber > 0 {
		ref = fmt.Sprintf("#%-4d PR#%-4d", it.IssueNumber, it.PRNumber)
	}
	title := truncateText(it.IssueTitle, 36)

	if w, running := m.active[it.IssueNumber]; running {
		elapsed := m.now.Sub(w.StartedAt).Truncate(time.Second)
		tail := truncateText(w.Logs.LastLine(), 34)
		return fmt.Sprintf("%s  %-36s  %s  %6s  %s",
			styleActive.Render("▶ "+ref),
			title,
			styleActive.Render(fmt.Sprintf("[%-9s]", w.Item.Stage)),
			elapsed.String(),
			styleMuted.Render(tail),
		)
	}

	if rec, ok := m.history[it.IssueNumber]; ok && rec.Err != "" {
		return fmt.Sprintf("%s  %-36s  %s  %s",
			styleBlocked.Render("✗ "+ref),
			title,
			styleBlocked.Render("[ANDON    ]"),
			styleBlocked.Render(truncateText(rec.Err, 40)),
		)
	}

	switch it.Stage {
	case StageClose:
		return fmt.Sprintf("%s  %-36s  %s  %s",
			styleClose.Render("✓ "+ref),
			title,
			styleClose.Render("[close    ]"),
			styleClose.Render(it.Detail),
		)
	case StageBlocked, StageInvalid:
		return fmt.Sprintf("%s  %-36s  %s  %s",
			styleBlocked.Render("✗ "+ref),
			title,
			styleBlocked.Render(fmt.Sprintf("[%-9s]", it.Stage)),
			styleBlocked.Render(truncateText(it.Detail, 40)),
		)
	default:
		note := it.Detail
		if it.ConflictWith > 0 {
			note = fmt.Sprintf("scope conflicts with #%d", it.ConflictWith)
		} else if len(it.Scope) > 0 && it.Stage == StageImplement {
			note = "scope: " + strings.Join(it.Scope, ", ")
		}
		stageStyle := styleWarn
		if it.Stage == StageDraft || it.Stage == StageWaitCI {
			stageStyle = styleMuted
		}
		return fmt.Sprintf("  %s  %-36s  %s  %s",
			ref,
			title,
			stageStyle.Render(fmt.Sprintf("[%-9s]", it.Stage)),
			styleMuted.Render(truncateText(note, 40)),
		)
	}
}

func (m *BoardModel) renderLogOverlay() string {
	item, ok := m.selectedItem()
	if !ok {
		return styleMuted.Render("  No item selected.")
	}
	var lines []string
	var heading string
	if w, running := m.active[item.IssueNumber]; running {
		heading = fmt.Sprintf("Live Logs · Issue #%d (%s, running %s)", item.IssueNumber, w.Item.Stage, m.now.Sub(w.StartedAt).Truncate(time.Second))
		lines = w.Logs.Lines()
	} else if rec, exists := m.history[item.IssueNumber]; exists && rec.Logs != nil {
		heading = fmt.Sprintf("Last Run Logs · Issue #%d (%s)", item.IssueNumber, rec.Stage)
		lines = rec.Logs.Lines()
	} else {
		heading = fmt.Sprintf("Details · Issue #%d (%s)", item.IssueNumber, item.Stage)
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

	maxLines := m.height - 9
	if maxLines < 6 {
		maxLines = 6
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	if len(lines) == 0 {
		lines = []string{"(waiting for output...)"}
	}
	boxWidth := clampWidth(m.width) - 4
	content := styleSection.Render(heading) + "\n" + strings.Join(lines, "\n")
	return styleLogBox.Width(boxWidth).Render(content)
}

func clampWidth(w int) int {
	if w < 60 {
		return 80
	}
	if w > 140 {
		return 140
	}
	return w
}

func truncateText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

// RunBoard launches the interactive Bubble Tea live whiteboard in the terminal.
func RunBoard(ctx context.Context, opts BoardOptions) error {
	model := NewBoardModel(ctx, opts)
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithContext(ctx))
	_, err := p.Run()
	return err
}
