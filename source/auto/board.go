package auto

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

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

// BoardModel implements tea.Model for the 4-column horizontal Andon Kanban TUI
// with full keyboard and mouse (click, double-click, wheel, drag-and-drop) support.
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

	// Double-click tracking.
	lastClickCol   int
	lastClickIssue int
	lastClickAt    time.Time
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

// RunBoard launches the interactive 4-column Bubble Tea Kanban whiteboard with full mouse support.
func RunBoard(ctx context.Context, opts BoardOptions) error {
	model := NewBoardModel(ctx, opts)
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithContext(ctx))
	_, err := p.Run()
	return err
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

// Update handles Bubble Tea messages (keyboard, mouse, ticks, scans, worker completions).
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
		return m, tea.Batch(m.autoDispatchCmds()...)

	case workerDoneMsg:
		w, stillActive := m.active[msg.issueNumber]
		if !stillActive {
			// Worker was already manually stopped by the user; ignore late cancellation error.
			return m, nil
		}
		delete(m.active, msg.issueNumber)
		if w.Cancel != nil {
			w.Cancel()
		}
		rec := &finishedRecord{
			Item:       w.Item,
			Stage:      msg.stage,
			FinishedAt: time.Now(),
			Logs:       w.Logs,
		}
		if msg.err != nil {
			rec.Err = msg.err.Error()
			m.statusNote = fmt.Sprintf("ANDON: Issue #%d (%s) stopped: %v", msg.issueNumber, msg.stage, msg.err)
		} else {
			if msg.stage == StageClose && w.Item.IssueNumber > 0 {
				m.recordDone(w.Item)
			}
			m.statusNote = fmt.Sprintf("Finished Issue #%d (%s); syncing GitHub...", msg.issueNumber, msg.stage)
		}
		m.history[msg.issueNumber] = rec
		m.scanning = true
		return m, m.scanCmd()

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *BoardModel) launchItem(item BoardItem) tea.Cmd {
	if _, running := m.active[item.IssueNumber]; running {
		m.statusNote = fmt.Sprintf("Issue #%d is already running", item.IssueNumber)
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
	m.statusNote = fmt.Sprintf("Started Issue #%d (%s)", item.IssueNumber, item.Stage)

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

func (m *BoardModel) stopItem(issueNum int) bool {
	w, running := m.active[issueNum]
	if !running {
		return false
	}
	delete(m.active, issueNum)
	if w.Cancel != nil {
		w.Cancel()
	}
	if w.Logs != nil {
		w.Logs.Append("Stopped manually from board.")
	}
	m.history[issueNum] = &finishedRecord{
		Item:       w.Item,
		Stage:      w.Item.Stage,
		FinishedAt: time.Now(),
		Logs:       w.Logs,
	}
	m.statusNote = fmt.Sprintf("Stopped coordinator for Issue #%d", issueNum)
	return true
}

func (m *BoardModel) toggleAuto() tea.Cmd {
	if !m.autoOn && m.opts.Agent.Name == "" {
		m.statusNote = "Cannot enable AUTO: no headless coordinator agent configured (pass --agent \"<cmd>\")"
		return nil
	}
	m.autoOn = !m.autoOn
	if m.autoOn {
		m.statusNote = "Auto dispatch ON"
		return tea.Batch(m.autoDispatchCmds()...)
	}
	m.statusNote = "Auto dispatch OFF (manual mode)"
	return nil
}

func (m *BoardModel) dispatchSelected() tea.Cmd {
	if m.colCursor == colDone {
		return nil
	}
	item, ok := m.selectedItem()
	if !ok {
		return nil
	}
	if item.Stage != StageImplement && item.Stage != StageReview && item.Stage != StageFix {
		m.statusNote = fmt.Sprintf("Issue #%d is in stage %q (use [c] / [Close] on approved PRs)", item.IssueNumber, item.Stage)
		return nil
	}
	return m.launchItem(item)
}

func (m *BoardModel) closeSelected() tea.Cmd {
	if m.colCursor == colDone {
		return nil
	}
	item, ok := m.selectedItem()
	if !ok {
		return nil
	}
	if item.Stage != StageClose {
		m.statusNote = fmt.Sprintf("Issue #%d is not ready to close (stage: %s)", item.IssueNumber, item.Stage)
		return nil
	}
	return m.launchItem(item)
}

func (m *BoardModel) stopSelected() {
	item, ok := m.selectedItem()
	if !ok {
		return
	}
	if !m.stopItem(item.IssueNumber) {
		m.statusNote = fmt.Sprintf("Issue #%d is not currently running", item.IssueNumber)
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
		// Pin actively running items to the top of their column.
		for _, it := range m.snapshot.Items {
			if _, running := m.active[it.IssueNumber]; !running {
				continue
			}
			if it.Stage == StageReview || it.Stage == StageClose {
				cols[colInReview] = append(cols[colInReview], it)
			} else {
				cols[colInProgress] = append(cols[colInProgress], it)
			}
		}
		for _, it := range m.snapshot.Items {
			if _, running := m.active[it.IssueNumber]; running {
				continue
			}
			switch {
			case it.Stage == StageImplement || it.Stage == StageInvalid:
				cols[colTodo] = append(cols[colTodo], it)
			case it.Stage == StageReview || it.Stage == StageClose:
				cols[colInReview] = append(cols[colInReview], it)
			default:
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
