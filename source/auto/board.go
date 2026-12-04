package auto

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/shared"
)

// LineState represents the 3-state assembly-line power switch on the Andon board.
type LineState string

const (
	LineOn    LineState = "on"    // Dispatch new scope-disjoint tasks continuously
	LinePause LineState = "pause" // Stop dispatching new tasks; let active tasks finish cleanly
	LineOff   LineState = "off"   // Stop dispatching and immediately cancel all active tasks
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

// BoardModel implements tea.Model for the read-only-first Andon Kanban board
// with a 3-state line switch (ON / PAUSE / OFF) and single-click card inspection modal.
type BoardModel struct {
	ctx        context.Context
	opts       BoardOptions
	lineState  LineState
	width      int
	height     int
	colScroll  [numColumns]int
	modalIssue int // 0 means modal is closed
	modalCol   int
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

	state := LineOff
	if opts.StartAuto && opts.Agent.Name != "" {
		state = LineOn
	}
	note := "Syncing GitHub..."
	if opts.AgentErr != "" {
		note = opts.AgentErr + " (observation mode)"
	}

	return &BoardModel{
		ctx:        ctx,
		opts:       opts,
		lineState:  state,
		width:      120,
		height:     34,
		scanning:   true,
		statusNote: note,
		active:     make(map[int]*activeWorker),
		history:    make(map[int]*finishedRecord),
		now:        time.Now(),
	}
}

// RunBoard launches the interactive 4-column Bubble Tea Kanban whiteboard with mouse support.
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

// Update handles Bubble Tea messages (ticks, scans, worker exits, mouse clicks, keys).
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
		m.clampScrolls(m.columnBuckets())
		m.statusNote = fmt.Sprintf("Synced %d item(s) at %s", len(msg.snap.Items), msg.snap.RefreshedAt.Format("15:04:05"))
		return m, tea.Batch(m.autoDispatchCmds()...)

	case workerDoneMsg:
		w, stillActive := m.active[msg.issueNumber]
		if !stillActive {
			// Worker was cancelled via OFF switch; ignore late cancellation error.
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
			m.statusNote = fmt.Sprintf("ANDON: Issue #%d (%s) failed: %v", msg.issueNumber, msg.stage, msg.err)
		} else {
			if msg.stage == StageClose && w.Item.IssueNumber > 0 {
				m.recordDone(w.Item)
			}
			m.statusNote = fmt.Sprintf("Finished Issue #%d (%s)", msg.issueNumber, msg.stage)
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

func (m *BoardModel) setLineState(target LineState) tea.Cmd {
	switch target {
	case LineOn:
		if m.opts.Agent.Name == "" {
			m.statusNote = "Cannot start line: no headless coordinator agent configured (pass --agent \"<cmd>\")"
			return nil
		}
		m.lineState = LineOn
		m.statusNote = "Line ON — dispatching tasks"
		return tea.Batch(m.autoDispatchCmds()...)

	case LinePause:
		m.lineState = LinePause
		if len(m.active) > 0 {
			m.statusNote = fmt.Sprintf("Line PAUSED — draining %d active task(s), no new dispatches", len(m.active))
		} else {
			m.statusNote = "Line PAUSED — no new dispatches"
		}
		return nil

	case LineOff:
		m.lineState = LineOff
		stopped := m.stopAllWorkers()
		if stopped > 0 {
			m.statusNote = fmt.Sprintf("Line OFF — stopped %d active task(s)", stopped)
		} else {
			m.statusNote = "Line OFF"
		}
		return nil
	}
	return nil
}

func (m *BoardModel) launchItem(item BoardItem) tea.Cmd {
	if _, running := m.active[item.IssueNumber]; running {
		return nil
	}
	if item.Stage != StageClose && m.opts.Agent.Name == "" {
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

func (m *BoardModel) stopAllWorkers() int {
	stopped := len(m.active)
	for num, w := range m.active {
		delete(m.active, num)
		if w.Cancel != nil {
			w.Cancel()
		}
		if w.Logs != nil {
			w.Logs.Append("Stopped by line OFF.")
		}
		m.history[num] = &finishedRecord{
			Item:       w.Item,
			Stage:      w.Item.Stage,
			FinishedAt: time.Now(),
			Logs:       w.Logs,
		}
	}
	return stopped
}

func (m *BoardModel) autoDispatchCmds() []tea.Cmd {
	if m.lineState != LineOn || m.snapshot == nil {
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

func (m *BoardModel) clampScrolls(cols [numColumns][]BoardItem) {
	for c := 0; c < numColumns; c++ {
		if m.colScroll[c] < 0 {
			m.colScroll[c] = 0
		}
		if len(cols[c]) == 0 {
			m.colScroll[c] = 0
		} else if m.colScroll[c] >= len(cols[c]) {
			m.colScroll[c] = len(cols[c]) - 1
		}
	}
}

func (m *BoardModel) findModalItem() (BoardItem, bool) {
	if m.modalIssue == 0 {
		return BoardItem{}, false
	}
	if w, running := m.active[m.modalIssue]; running {
		return w.Item, true
	}
	if m.snapshot != nil {
		for _, it := range m.snapshot.Items {
			if it.IssueNumber == m.modalIssue {
				return it, true
			}
		}
	}
	for _, it := range m.doneItems {
		if it.IssueNumber == m.modalIssue {
			return it, true
		}
	}
	if rec, ok := m.history[m.modalIssue]; ok && rec.Item.IssueNumber > 0 {
		return rec.Item, true
	}
	return BoardItem{}, false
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
