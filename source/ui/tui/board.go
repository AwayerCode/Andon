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
	UnblockIssue(ctx context.Context, issueNum int) error
	Close() error
}

var _ Controller = (*pipeline.Controller)(nil)

// Options configures the pure-observer Bubble Tea Kanban board.
type Options struct {
	AgentLabel        string // fallback display label in inspection modal when no worker is active
	AgentErr          string // optional startup warning when no headless agent is configured
	SubagentBrainRoot string // optional override for read-only sub-agent transcript tailing
	ProgramOptions    []tea.ProgramOption
}

type (
	uiTickMsg   time.Time
	snapshotMsg struct {
		snap pipeline.Snapshot
	}
	subClosedMsg struct{}
	subagentTailMsg struct {
		gen     uint64
		convID  string
		mod     time.Time
		size    int64
		lines   []string
		changed bool
	}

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
	unblockResultMsg struct {
		issueNum int
		err      error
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

	width     int
	height    int
	colScroll []int

	modalIssue  int
	modalCol    int
	modalScroll int
	branchModal *pipeline.BranchCheck
	clearModal  *pipeline.ClearPlan

	subagentTailGen     uint64
	subagentTailConvID  string
	subagentTailMod     time.Time
	subagentTailSize    int64
	subagentTailLines   []string
	subagentTailLoading bool

	refreshing      bool
	unblockingIssue int
	hasSnapshot     bool
	snapshot    pipeline.Snapshot
	active      map[int]pipeline.ActiveWorkerInfo
	statusNote  string
	lastErr     string
	localNote   string
	now         time.Time
}

// NewModel constructs a Bubble Tea observer bound to ctrl.
func NewModel(ctx context.Context, ctrl Controller, opts Options) *Model {
	ensureStyles()
	if ctx == nil {
		ctx = context.Background()
	}

	m := &Model{
		ctx:    ctx,
		ctrl:   ctrl,
		opts:   opts,
		width:  120,
		height: 34,
		active: make(map[int]pipeline.ActiveWorkerInfo),
		now:    time.Now(),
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
			if _, running := m.active[m.modalIssue]; !running && m.subagentTailConvID != "" {
				m.clearSubagentTail()
			}
			if tailCmd := m.pollSubagentTailCmd(); tailCmd != nil {
				return m, tea.Batch(uiTickCmd(interval), tailCmd)
			}
		}
		return m, uiTickCmd(interval)

	case snapshotMsg:
		m.syncFromController(msg.snap)
		m.localNote = ""
		columns := m.columns()
		m.clampScrolls(columns, m.columnBuckets(columns))
		subCmd := waitForSnapshotCmd(m.ctx, m.subCh)
		if m.modalIssue != 0 {
			if _, running := m.active[m.modalIssue]; !running && m.subagentTailConvID != "" {
				m.clearSubagentTail()
			}
			if tailCmd := m.pollSubagentTailCmd(); tailCmd != nil {
				return m, tea.Batch(subCmd, tailCmd)
			}
		}
		return m, subCmd

	case subagentTailMsg:
		if msg.gen != m.subagentTailGen {
			return m, nil
		}
		m.subagentTailLoading = false
		if msg.changed {
			m.subagentTailConvID = msg.convID
			m.subagentTailMod = msg.mod
			m.subagentTailSize = msg.size
			m.subagentTailLines = msg.lines
		}
		return m, nil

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

	case unblockResultMsg:
		if m.unblockingIssue == msg.issueNum {
			m.unblockingIssue = 0
		}
		if m.ctrl != nil {
			m.syncFromController(m.ctrl.Snapshot())
		}
		if msg.err != nil {
			m.localNote = fmt.Sprintf("Unblock #%d failed: %v", msg.issueNum, msg.err)
			return m, nil
		}
		m.localNote = fmt.Sprintf("Recovered Issue #%d (-> pending)", msg.issueNum)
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

func (m *Model) hasAnyModal() bool {
	return m.modalIssue != 0 || m.branchModal != nil || m.clearModal != nil
}

func (m *Model) closeAllModals() {
	m.closeLogModal()
	m.branchModal = nil
	m.clearModal = nil
}

func (m *Model) openLogModal(issueNum, col int) tea.Cmd {
	m.clearSubagentTail()
	m.modalIssue = issueNum
	m.modalCol = col
	m.modalScroll = 0
	return m.pollSubagentTailCmd()
}

func (m *Model) closeLogModal() {
	m.modalIssue = 0
	m.modalScroll = 0
	m.clearSubagentTail()
}

func (m *Model) clearSubagentTail() {
	m.subagentTailGen++
	m.subagentTailConvID = ""
	m.subagentTailMod = time.Time{}
	m.subagentTailSize = 0
	m.subagentTailLines = nil
	m.subagentTailLoading = false
}

func (m *Model) pollSubagentTailCmd() tea.Cmd {
	if m.modalIssue == 0 || m.ctrl == nil || m.subagentTailLoading {
		return nil
	}
	if _, running := m.active[m.modalIssue]; !running {
		return nil
	}
	subagents := m.ctrl.TaskSubagents(m.modalIssue)
	if len(subagents) == 0 {
		if m.subagentTailConvID != "" {
			m.clearSubagentTail()
		}
		return nil
	}
	sub := subagents[len(subagents)-1]
	if strings.TrimSpace(sub.ConversationID) == "" {
		return nil
	}

	m.subagentTailGen++
	gen := m.subagentTailGen
	m.subagentTailLoading = true

	brainRoot := m.opts.SubagentBrainRoot
	convID := sub.ConversationID
	prevConvID := m.subagentTailConvID
	prevMod := m.subagentTailMod
	prevSize := m.subagentTailSize

	return func() tea.Msg {
		mod, size, ok := pipeline.SubagentTranscriptActivity(brainRoot, convID)
		if !ok {
			if prevConvID == "" || (convID == prevConvID && prevMod.IsZero() && prevSize == 0) {
				return subagentTailMsg{gen: gen, changed: false}
			}
			return subagentTailMsg{
				gen:     gen,
				convID:  convID,
				changed: true,
			}
		}
		if convID == prevConvID && mod.Equal(prevMod) && size == prevSize {
			return subagentTailMsg{gen: gen, changed: false}
		}
		lines := pipeline.ReadSubagentTranscriptTail(brainRoot, convID, 8)
		return subagentTailMsg{
			gen:     gen,
			convID:  convID,
			mod:     mod,
			size:    size,
			lines:   lines,
			changed: true,
		}
	}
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

func (m *Model) isTaskUnblockable(task pipeline.Task) bool {
	if task.StageState != pipeline.StageError {
		return false
	}
	if _, running := m.active[task.IssueNumber]; running {
		return false
	}
	return true
}

func (m *Model) unblockModalIssueCmd(issueNum int) tea.Cmd {
	if m.ctrl == nil || issueNum <= 0 {
		return nil
	}
	if m.unblockingIssue != 0 {
		if m.unblockingIssue != issueNum {
			m.localNote = fmt.Sprintf("Unblock #%d already in progress...", m.unblockingIssue)
		}
		return nil
	}
	task, ok := m.findTask(issueNum)
	if !ok || !m.isTaskUnblockable(task) {
		return nil
	}
	m.unblockingIssue = issueNum
	m.localNote = fmt.Sprintf("Unblocking Issue #%d...", issueNum)
	ctrl := m.ctrl
	ctx := m.ctx
	return func() tea.Msg {
		err := ctrl.UnblockIssue(ctx, issueNum)
		return unblockResultMsg{issueNum: issueNum, err: err}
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
	stage := t.Stage
	if stage == "" && t.State == pipeline.StateDone && t.IsConsistent() {
		stage = pipeline.StageDone
	}
	return columns[stageColumnIndex(columns, stage)].ID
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
		stage := t.Stage
		if stage == "" && t.State == pipeline.StateDone && t.IsConsistent() {
			stage = pipeline.StageDone
		}
		idx := stageColumnIndex(columns, stage)
		if idx >= 0 && idx < len(cols) {
			cols[idx] = append(cols[idx], t)
		}
	}
	return cols
}

func (m *Model) clampScrolls(columns []pipeline.ColumnSpec, cols [][]pipeline.Task) {
	m.ensureColScrollLen(len(columns))
	n := len(columns)
	if n == 0 {
		return
	}
	_, _, _, _, panelInnerW, panelInnerH := m.boardDimensions(n)
	cm := cardMetrics(panelInnerW)
	for c := range columns {
		maxVisible := m.maxVisibleCards(len(cols[c]), panelInnerH, cm.cardHeight)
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

func (m *Model) findTask(issueNum int) (pipeline.Task, bool) {
	if issueNum <= 0 {
		return pipeline.Task{}, false
	}
	for _, t := range m.snapshot.Tasks {
		if t.IssueNumber == issueNum {
			return t, true
		}
	}
	return pipeline.Task{}, false
}

func (m *Model) findModalTask() (pipeline.Task, bool) {
	return m.findTask(m.modalIssue)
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
