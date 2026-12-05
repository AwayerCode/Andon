package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/pipeline"
)

// Controller is the narrow read/command interface observed by the TUI.
// *pipeline.Controller implements this interface.
type Controller interface {
	Snapshot() pipeline.Snapshot
	Subscribe() (<-chan pipeline.Snapshot, func())
	StatusNote() string
	LastErr() string
	ActiveWorkers() []pipeline.ActiveWorkerInfo
	TaskLogs(issueNum int) []string
	TaskSubagents(issueNum int) []pipeline.SubagentRef
	TaskWIP(issueNum int) *pipeline.WorktreeWIP
	SetPipelineState(ctx context.Context, target pipeline.PipelineState) error
	SwitchToDevAndStart(ctx context.Context) error
	Refresh(ctx context.Context) error
	PlanClear(ctx context.Context) (pipeline.ClearPlan, error)
	ExecuteClear(ctx context.Context, plan pipeline.ClearPlan) (pipeline.ClearResult, error)
	Close() error
}

var _ Controller = (*pipeline.Controller)(nil)

// Options configures the pure-observer Bubble Tea Kanban board.
type Options struct {
	Compact           bool
	AgentLabel        string // fallback display label in inspection modal when no worker is active
	AgentErr          string // optional startup warning when no headless agent is configured
	SubagentBrainRoot string // optional override for read-only sub-agent transcript tailing
	ProgramOptions    []tea.ProgramOption
}

// Layout width thresholds for switching between multi-column wide mode and vertical compact mode.
const (
	compactWidthThreshold = 76
	minCompactWidth       = 22
)

type (
	uiTickMsg   time.Time
	snapshotMsg struct {
		snap pipeline.Snapshot
	}
	subClosedMsg struct{}

	stateChangeResultMsg struct {
		target pipeline.PipelineState
		err    error
	}
	switchBranchResultMsg struct {
		err error
	}
	refreshResultMsg struct {
		err error
	}
	clearPlanMsg struct {
		plan pipeline.ClearPlan
		err  error
	}
	clearExecResultMsg struct {
		res pipeline.ClearResult
		err error
	}
)

// Model implements tea.Model as a pure observer of pipeline.Controller.
// It holds zero orchestration state, polling timers, or direct GitHub/git handles.
type Model struct {
	ctx  context.Context
	ctrl Controller
	opts Options

	subCh      <-chan pipeline.Snapshot
	unsubOnce  sync.Once
	unsubFn    func()
	subscribed bool

	width         int
	height        int
	compactMode   bool
	compactScroll int
	colScroll     []int

	modalIssue  int
	modalCol    int
	modalScroll int
	branchModal *pipeline.BranchCheck
	clearModal  *pipeline.ClearPlan

	refreshing  bool
	hasSnapshot bool
	snapshot    pipeline.Snapshot
	active      map[int]pipeline.ActiveWorkerInfo
	statusNote  string
	lastErr     string
	localNote   string
	now         time.Time
}

// NewModel constructs a Bubble Tea observer bound to ctrl.
func NewModel(ctx context.Context, ctrl Controller, opts Options) *Model {
	if ctx == nil {
		ctx = context.Background()
	}

	m := &Model{
		ctx:         ctx,
		ctrl:        ctrl,
		opts:        opts,
		width:       120,
		height:      34,
		compactMode: opts.Compact,
		active:      make(map[int]pipeline.ActiveWorkerInfo),
		now:         time.Now(),
	}

	if ctrl != nil {
		m.syncFromController(ctrl.Snapshot())
		if m.opts.AgentErr != "" && (m.statusNote == "" || m.statusNote == "Syncing GitHub...") {
			m.localNote = m.opts.AgentErr + " (observation mode)"
		}
	} else if opts.AgentErr != "" {
		m.localNote = opts.AgentErr + " (observation mode)"
	}

	return m
}

// Run launches the interactive N-column Bubble Tea Kanban whiteboard observing ctrl.
func Run(ctx context.Context, ctrl Controller, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	model := NewModel(ctx, ctrl, opts)
	defer model.Close()

	progOpts := append([]tea.ProgramOption{
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
		tea.WithContext(ctx),
	}, opts.ProgramOptions...)

	p := tea.NewProgram(model, progOpts...)
	_, err := p.Run()
	return err
}

// Close idempotently unsubscribes the model from controller snapshot updates.
func (m *Model) Close() {
	m.unsubscribe()
}

// Snapshot returns the latest immutable pipeline.Snapshot observed by the model.
func (m *Model) Snapshot() pipeline.Snapshot {
	return m.snapshot
}

// IsCompact reports whether compact vertical layout is currently active.
func (m *Model) IsCompact() bool {
	return m.isCompactLayout()
}

func (m *Model) ensureSubscribed() {
	if m.subscribed || m.ctrl == nil {
		return
	}
	ch, unsub := m.ctrl.Subscribe()
	m.subCh = ch
	m.unsubFn = unsub
	m.subscribed = true
	// Re-sync after subscribing so frames emitted between NewModel and Init are never missed.
	m.syncFromController(m.ctrl.Snapshot())
}

func (m *Model) unsubscribe() {
	m.unsubOnce.Do(func() {
		if m.unsubFn != nil {
			m.unsubFn()
		}
	})
}

func (m *Model) syncFromController(snap pipeline.Snapshot) {
	m.snapshot = snap
	if !snap.RefreshedAt.IsZero() || len(snap.Tasks) > 0 {
		m.hasSnapshot = true
	}
	m.ensureColScrollLen(len(m.columns()))
	if m.ctrl != nil {
		m.active = indexActiveWorkers(m.ctrl.ActiveWorkers())
		m.statusNote = m.ctrl.StatusNote()
		m.lastErr = m.ctrl.LastErr()
	}
}

func indexActiveWorkers(workers []pipeline.ActiveWorkerInfo) map[int]pipeline.ActiveWorkerInfo {
	out := make(map[int]pipeline.ActiveWorkerInfo, len(workers))
	for _, w := range workers {
		out[w.IssueNumber] = w
	}
	return out
}

// Init subscribes to Controller snapshots and starts the lightweight UI clock tick.
func (m *Model) Init() tea.Cmd {
	m.ensureSubscribed()
	cmds := []tea.Cmd{
		uiTickCmd(time.Second),
	}
	if m.subCh != nil {
		cmds = append(cmds, waitForSnapshotCmd(m.ctx, m.subCh))
	}
	return tea.Batch(cmds...)
}

func uiTickCmd(interval time.Duration) tea.Cmd {
	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return uiTickMsg(t)
	})
}

func waitForSnapshotCmd(ctx context.Context, ch <-chan pipeline.Snapshot) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case snap, ok := <-ch:
			if !ok {
				return subClosedMsg{}
			}
			return snapshotMsg{snap: snap}
		}
	}
}

// Update handles Bubble Tea messages, snapshot frames, and async command acknowledgements.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case uiTickMsg:
		m.now = time.Time(msg)
		if m.ctrl != nil {
			m.active = indexActiveWorkers(m.ctrl.ActiveWorkers())
		}
		interval := time.Second
		if m.modalIssue != 0 {
			interval = 500 * time.Millisecond
		}
		return m, uiTickCmd(interval)

	case snapshotMsg:
		m.hasSnapshot = true
		m.syncFromController(msg.snap)
		m.localNote = ""
		columns := m.columns()
		m.clampScrolls(columns, m.columnBuckets(columns))
		return m, waitForSnapshotCmd(m.ctx, m.subCh)

	case subClosedMsg:
		m.subCh = nil
		return m, nil

	case stateChangeResultMsg:
		if m.ctrl != nil {
			m.syncFromController(m.ctrl.Snapshot())
		}
		if msg.err != nil {
			var bmErr *pipeline.BranchMismatchError
			if errors.As(msg.err, &bmErr) {
				bc := bmErr.Check
				m.closeAllModals()
				m.branchModal = &bc
				m.localNote = fmt.Sprintf("Blocked ON: currently on %q, switch to dev branch %q first", bc.CurrentBranch, bc.DevBranch)
				return m, nil
			}
			m.localNote = msg.err.Error()
			return m, nil
		}
		m.localNote = ""
		return m, nil

	case switchBranchResultMsg:
		if m.ctrl != nil {
			m.syncFromController(m.ctrl.Snapshot())
		}
		if msg.err != nil {
			m.localNote = "Switch failed: " + msg.err.Error()
			return m, nil
		}
		m.localNote = ""
		return m, nil

	case refreshResultMsg:
		m.refreshing = false
		if m.ctrl != nil {
			m.syncFromController(m.ctrl.Snapshot())
		}
		if msg.err != nil {
			m.localNote = "Refresh failed: " + msg.err.Error()
			return m, nil
		}
		m.localNote = ""
		return m, nil

	case clearPlanMsg:
		if msg.err != nil {
			m.localNote = "Clear plan failed: " + msg.err.Error()
			return m, nil
		}
		plan := msg.plan
		m.closeAllModals()
		m.clearModal = &plan
		return m, nil

	case clearExecResultMsg:
		if m.ctrl != nil {
			m.syncFromController(m.ctrl.Snapshot())
		}
		if msg.err != nil {
			m.localNote = "Clear failed: " + msg.err.Error()
			return m, nil
		}
		m.localNote = ""
		return m, nil

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) pipelineState() pipeline.PipelineState {
	if m.snapshot.Pipeline.Valid() {
		return m.snapshot.Pipeline
	}
	return pipeline.PipelineOff
}

func (m *Model) isCompactLayout() bool {
	return m.compactMode || (m.width > 0 && m.width < compactWidthThreshold)
}

func (m *Model) hasAnyModal() bool {
	return m.modalIssue != 0 || m.branchModal != nil || m.clearModal != nil
}

func (m *Model) closeAllModals() {
	m.modalIssue = 0
	m.modalScroll = 0
	m.branchModal = nil
	m.clearModal = nil
}

func (m *Model) dispatchPipelineState(target pipeline.PipelineState) tea.Cmd {
	if m.ctrl == nil {
		return nil
	}
	ctrl := m.ctrl
	ctx := m.ctx
	return func() tea.Msg {
		err := ctrl.SetPipelineState(ctx, target)
		return stateChangeResultMsg{target: target, err: err}
	}
}

func (m *Model) confirmBranchSwitchAndStart() tea.Cmd {
	if m.branchModal == nil {
		return nil
	}
	bc := *m.branchModal
	m.branchModal = nil
	if bc.Dirty {
		m.localNote = fmt.Sprintf("Cannot switch to %q: working tree has uncommitted changes", bc.DevBranch)
		return nil
	}
	if m.ctrl == nil {
		return nil
	}
	m.localNote = fmt.Sprintf("Switching to %s...", bc.DevBranch)
	ctrl := m.ctrl
	ctx := m.ctx
	return func() tea.Msg {
		err := ctrl.SwitchToDevAndStart(ctx)
		return switchBranchResultMsg{err: err}
	}
}

func (m *Model) triggerManualRefresh() tea.Cmd {
	if m.refreshing || m.ctrl == nil {
		return nil
	}
	m.refreshing = true
	m.localNote = "Refreshing GitHub..."
	ctrl := m.ctrl
	ctx := m.ctx
	return func() tea.Msg {
		err := ctrl.Refresh(ctx)
		return refreshResultMsg{err: err}
	}
}

func (m *Model) openClearModalCmd() tea.Cmd {
	if m.ctrl == nil {
		return nil
	}
	ctrl := m.ctrl
	ctx := m.ctx
	return func() tea.Msg {
		plan, err := ctrl.PlanClear(ctx)
		return clearPlanMsg{plan: plan, err: err}
	}
}

func (m *Model) confirmClearCmd() tea.Cmd {
	if m.clearModal == nil {
		return nil
	}
	plan := *m.clearModal
	m.clearModal = nil
	if m.ctrl == nil {
		return nil
	}
	m.localNote = "Clearing local state..."
	ctrl := m.ctrl
	ctx := m.ctx
	return func() tea.Msg {
		res, err := ctrl.ExecuteClear(ctx, plan)
		return clearExecResultMsg{res: res, err: err}
	}
}

func (m *Model) quitCmd() tea.Cmd {
	m.unsubscribe()
	if m.ctrl == nil {
		return tea.Quit
	}
	ctrl := m.ctrl
	return func() tea.Msg {
		_ = ctrl.Close()
		return tea.QuitMsg{}
	}
}

func (m *Model) columns() []pipeline.ColumnSpec {
	if len(m.snapshot.Columns) > 0 {
		return m.snapshot.Columns
	}
	return pipeline.DefaultPipeline().Columns()
}

func columnTitle(col pipeline.ColumnSpec) string {
	if title := strings.TrimSpace(col.Title); title != "" {
		return title
	}
	if title := col.ID.Title(); title != "" {
		return title
	}
	return string(col.ID)
}

func stageColumnIndex(columns []pipeline.ColumnSpec, stage pipeline.StageID) int {
	for i, c := range columns {
		if c.ID == stage {
			return i
		}
	}
	return 0
}

func taskColumnID(columns []pipeline.ColumnSpec, t pipeline.Task) pipeline.StageID {
	if len(columns) == 0 {
		return t.BoardColumn()
	}
	return columns[stageColumnIndex(columns, t.Stage)].ID
}

func (m *Model) ensureColScrollLen(n int) {
	if n < 0 {
		n = 0
	}
	if len(m.colScroll) < n {
		grown := make([]int, n)
		copy(grown, m.colScroll)
		m.colScroll = grown
	} else if len(m.colScroll) > n {
		m.colScroll = m.colScroll[:n]
	}
	if m.modalCol < 0 || m.modalCol >= n {
		m.modalCol = 0
	}
}

// columnBuckets partitions Snapshot tasks strictly 1:1 against the active pipeline columns
// (falling back malformed/unmatched stage tasks to column 0).
func (m *Model) columnBuckets(columns []pipeline.ColumnSpec) [][]pipeline.Task {
	cols := make([][]pipeline.Task, len(columns))
	for _, t := range m.snapshot.Tasks {
		idx := stageColumnIndex(columns, t.Stage)
		if idx >= 0 && idx < len(cols) {
			cols[idx] = append(cols[idx], t)
		}
	}
	return cols
}

func (m *Model) clampScrolls(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) {
	m.ensureColScrollLen(len(columns))
	if m.isCompactLayout() {
		l := m.computeCompactLayout(columns, cols)
		m.clampCompactScroll(columns, cols, l)
		return
	}
	panelInnerH := maxInt(10, maxInt(20, m.height)-4)
	for c := range columns {
		maxVisible := m.maxVisibleCards(len(cols[c]), panelInnerH)
		maxStart := len(cols[c]) - maxVisible
		if maxStart < 0 {
			maxStart = 0
		}
		if m.colScroll[c] > maxStart {
			m.colScroll[c] = maxStart
		}
		if m.colScroll[c] < 0 {
			m.colScroll[c] = 0
		}
	}
}

func (m *Model) findModalTask() (pipeline.Task, bool) {
	for _, t := range m.snapshot.Tasks {
		if t.IssueNumber == m.modalIssue {
			return t, true
		}
	}
	return pipeline.Task{}, false
}

func (m *Model) effectiveStatusText() string {
	if m.localNote != "" {
		return m.localNote
	}
	if m.lastErr != "" {
		return "ERROR: " + compactErrorText(m.lastErr)
	}
	if m.statusNote != "" {
		return m.statusNote
	}
	if m.opts.AgentErr != "" {
		return m.opts.AgentErr + " (observation mode)"
	}
	return ""
}
