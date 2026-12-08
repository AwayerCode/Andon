package tui

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	defaultBoardWidth   = 120
	defaultBoardHeight  = 36
	maxRetainedLogLines = 1000
	shutdownTimeout     = 15 * time.Second
)

type modalMode int

const (
	modeNormal modalMode = iota
	modeTaskDetail
	modeAddAgent
	modeDismissConfirm
)

// Options configures the 3-tab Andon TUI (Tasks | Agents | Design in auto mode;
// Tasks | Design in read-only board mode when Team is nil).
type Options struct {
	Config          *shared.Config
	Loader          SnapshotLoader
	Actions         TaskActions
	DesignLoader    DesignLoader
	Team            TeamController
	ReworkLimit     int
	RefreshInterval time.Duration
	InitialSnapshot *Snapshot
	InitialDesign   *DesignSnapshot
	Context         context.Context
	Input           io.Reader
	Output          io.Writer
	AltScreen       *bool
	Now             func() time.Time
}

type teamSubscription struct {
	ch    <-chan TeamEvent
	unsub func()
	once  sync.Once
}

func (s *teamSubscription) close() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		if s.unsub != nil {
			s.unsub()
		}
	})
}

type snapshotLoadedMsg struct {
	seq      int
	snapshot *Snapshot
	err      error
}

type designLoadedMsg struct {
	seq    int
	design *DesignSnapshot
	err    error
}

type taskActionResultMsg struct {
	action      string // "unblock" | "promote"
	issueNumber int
	err         error
}

type agentAddedMsg struct {
	agent AgentSnapshot
	err   error
}

type agentDismissedMsg struct {
	workerID string
	err      error
}

type teamEventMsg struct {
	event TeamEvent
}

type teamEventClosedMsg struct{}

type teamShutdownDoneMsg struct {
	err error
}

type refreshTickMsg struct{}

type durationTickMsg struct{}

// Model is the Bubble Tea presentation model for the 3-tab Andon TUI.
type Model struct {
	ctx             context.Context
	loader          SnapshotLoader
	actions         TaskActions
	designLoader    DesignLoader
	team            TeamController
	teamSub         *teamSubscription
	refreshInterval time.Duration
	nowFn           func() time.Time

	tabs      []Tab
	activeTab Tab

	// Tasks tab state.
	snapshot       *Snapshot
	loading        bool
	loadSeq        int
	actionInFlight bool
	selectedCol    int
	selectedRow    [4]int
	scrollOffset   [4]int
	detailIssue    int
	filtering      bool
	filterQuery    string

	// Agents tab state (active when team != nil).
	teamSnapshot     TeamSnapshot
	selectedAgentIdx int
	selectedWorkerID string
	agentLogs        map[string][]LogEntry
	logAutoTail      bool
	logScrollOffset  int
	addRoleIdx       int
	addField         int // 0=role, 1=agent, 2=model
	addAgentInput    string
	addModelInput    string
	addErr           string
	addingAgent      bool
	dismissWorkerID  string
	dismissIssueNum  int
	dismissing       bool
	shuttingDown     bool

	// Design tab state.
	designSnap       *DesignSnapshot
	designLoading    bool
	designLoadSeq    int
	designSelectedID string

	// Global chrome state.
	mode   modalMode
	errMsg string
	notice string
	width  int
	height int
}

// NewModel constructs a Bubble Tea Model configured for either 3-tab auto mode
// (when opts.Team != nil) or 2-tab read-only board mode (when opts.Team == nil).
func NewModel(opts Options) Model {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	loader := opts.Loader
	if loader == nil && opts.Config != nil {
		loader = NewGitHubSnapshotLoader(opts.Config, opts.ReworkLimit)
	}

	actions := opts.Actions
	if actions == nil && opts.Config != nil {
		actions = NewGitHubTaskActions(opts.Config)
	}

	designLoader := opts.DesignLoader
	if designLoader == nil && opts.Config != nil && strings.TrimSpace(opts.Config.RepoRoot) != "" {
		designLoader = NewDesignLoader(opts.Config.RepoRoot, "")
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	tabs := []Tab{TabTasks, TabDesign}
	if opts.Team != nil {
		tabs = []Tab{TabTasks, TabAgents, TabDesign}
	}

	m := Model{
		ctx:             ctx,
		loader:          loader,
		actions:         actions,
		designLoader:    designLoader,
		team:            opts.Team,
		refreshInterval: opts.RefreshInterval,
		nowFn:           nowFn,
		tabs:            tabs,
		activeTab:       TabTasks,
		snapshot:        opts.InitialSnapshot,
		designSnap:      opts.InitialDesign,
		agentLogs:       make(map[string][]LogEntry),
		logAutoTail:     true,
		width:           defaultBoardWidth,
		height:          defaultBoardHeight,
	}

	if m.snapshot == nil && m.loader != nil {
		m.loading = true
		m.loadSeq = 1
	}
	if m.snapshot != nil {
		m.selectFirstNonEmptyColumn()
	}

	if m.designSnap == nil && m.designLoader != nil {
		m.designLoading = true
		m.designLoadSeq = 1
	}
	if m.designSnap != nil {
		m.ensureDesignSelection()
	}

	if m.team != nil {
		ch, unsub := m.team.Subscribe()
		m.teamSub = &teamSubscription{ch: ch, unsub: unsub}
		m.teamSnapshot = m.team.Snapshot()
		m.clampAgentSelection()
		m.syncSelectedAgentLogs()
	}

	return m
}

// Close releases any active Team subscription resources. It is idempotent.
func (m Model) Close() {
	if m.teamSub != nil {
		m.teamSub.close()
	}
}

// Init kicks off initial async loads, Team event subscription, and optional periodic timers.
func (m Model) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.snapshot == nil && m.loader != nil {
		cmds = append(cmds, m.fetchSnapshotCmd(m.loadSeq))
	}
	if m.designSnap == nil && m.designLoader != nil {
		cmds = append(cmds, m.fetchDesignCmd(m.designLoadSeq))
	}
	if m.teamSub != nil && m.teamSub.ch != nil {
		cmds = append(cmds, waitTeamEventCmd(m.teamSub.ch))
	}
	if m.refreshInterval > 0 && m.loader != nil {
		cmds = append(cmds, tickRefreshCmd(m.refreshInterval))
	}
	if m.team != nil {
		cmds = append(cmds, tickDurationCmd())
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// Update handles terminal resize, async snapshots/actions/team events, and keyboard input.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		m.ensureSelectionVisible()
		m.clampLogScroll()
		return m, nil

	case durationTickMsg:
		if m.team == nil || m.shuttingDown {
			return m, nil
		}
		return m, tickDurationCmd()

	case refreshTickMsg:
		if m.refreshInterval <= 0 || m.loader == nil || m.shuttingDown {
			return m, nil
		}
		var cmds []tea.Cmd
		cmds = append(cmds, tickRefreshCmd(m.refreshInterval))
		if !m.loading && !m.actionInFlight {
			cmds = append(cmds, m.startTasksRefresh())
		}
		return m, tea.Batch(cmds...)

	case snapshotLoadedMsg:
		if msg.seq != m.loadSeq {
			return m, nil
		}
		m.loading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}

		prevIssue := 0
		if card, ok := m.SelectedCard(); ok {
			prevIssue = card.IssueNumber
		}
		hadSnapshot := m.snapshot != nil

		m.snapshot = msg.snapshot
		m.errMsg = ""

		if !hadSnapshot {
			m.selectFirstNonEmptyColumn()
		} else if prevIssue > 0 {
			m.restoreSelectedIssueInColumn(prevIssue)
		}
		m.clampAllSelections()
		m.reconcileTaskModalWithSnapshot()
		return m, nil

	case designLoadedMsg:
		if msg.seq != m.designLoadSeq {
			return m, nil
		}
		m.designLoading = false
		if msg.err != nil {
			m.errMsg = fmt.Sprintf("design load failed: %v", msg.err)
			return m, nil
		}
		m.designSnap = msg.design
		m.errMsg = ""
		m.ensureDesignSelection()
		return m, nil

	case taskActionResultMsg:
		m.actionInFlight = false
		if msg.err != nil {
			m.errMsg = fmt.Sprintf("%s failed for #%d: %v", msg.action, msg.issueNumber, msg.err)
			return m, nil
		}
		m.errMsg = ""
		if msg.action == "unblock" {
			m.notice = fmt.Sprintf("Unblocked #%d -> status::todo", msg.issueNumber)
		} else {
			m.notice = fmt.Sprintf("Promoted #%d -> task::implement + status::todo", msg.issueNumber)
		}
		if m.mode == modeTaskDetail && m.detailIssue == msg.issueNumber {
			m.mode = modeNormal
			m.detailIssue = 0
		}
		if m.team != nil {
			m.team.TriggerPoll()
		}
		return m, m.startTasksRefresh()

	case agentAddedMsg:
		m.addingAgent = false
		if msg.err != nil {
			m.addErr = msg.err.Error()
			m.errMsg = fmt.Sprintf("add agent failed: %v", msg.err)
			return m, nil
		}
		m.addErr = ""
		m.errMsg = ""
		m.mode = modeNormal
		m.notice = fmt.Sprintf("Added %s (%s)", msg.agent.WorkerID, msg.agent.Role)
		if m.team != nil {
			m.teamSnapshot = m.team.Snapshot()
			m.selectWorkerByID(msg.agent.WorkerID)
			m.syncSelectedAgentLogs()
		}
		return m, nil

	case agentDismissedMsg:
		m.dismissing = false
		if msg.err != nil {
			m.errMsg = fmt.Sprintf("dismiss failed for %s: %v", msg.workerID, msg.err)
			m.mode = modeNormal
			return m, nil
		}
		m.errMsg = ""
		m.mode = modeNormal
		delete(m.agentLogs, msg.workerID)
		m.notice = fmt.Sprintf("Dismissed %s", msg.workerID)
		if m.team != nil {
			m.teamSnapshot = m.team.Snapshot()
			m.clampAgentSelection()
			m.syncSelectedAgentLogs()
		}
		return m, m.startTasksRefresh()

	case teamEventMsg:
		var cmds []tea.Cmd
		if m.teamSub != nil && m.teamSub.ch != nil && msg.event.Kind != EventTeamShutdown {
			cmds = append(cmds, waitTeamEventCmd(m.teamSub.ch))
		}
		if extra := m.applyTeamEvent(msg.event); extra != nil {
			cmds = append(cmds, extra)
		}
		if len(cmds) == 0 {
			return m, nil
		}
		return m, tea.Batch(cmds...)

	case teamEventClosedMsg:
		return m, nil

	case teamShutdownDoneMsg:
		m.Close()
		return m, tea.Quit

	case tea.KeyMsg:
		return m.handleKeyMsg(msg)
	}

	return m, nil
}

func (m *Model) applyTeamEvent(ev TeamEvent) tea.Cmd {
	if m.team == nil {
		return nil
	}
	switch ev.Kind {
	case EventAgentLog:
		if ev.WorkerID != "" && ev.Log != nil {
			m.appendAgentLogs(ev.WorkerID, []LogEntry{*ev.Log})
			if ev.WorkerID == m.selectedWorkerID && m.logAutoTail {
				m.scrollLogsToBottom()
			}
		}
		return nil

	case EventAgentAdded, EventAgentUpdated, EventAgentDismissed, EventTeamPaused, EventTeamResumed:
		m.teamSnapshot = m.team.Snapshot()
		if ev.Kind == EventAgentDismissed && ev.WorkerID != "" {
			delete(m.agentLogs, ev.WorkerID)
		}
		m.clampAgentSelection()
		m.syncSelectedAgentLogs()
		return nil

	case EventPollCompleted:
		m.teamSnapshot = m.team.Snapshot()
		m.clampAgentSelection()
		if !m.loading && !m.actionInFlight && m.loader != nil {
			return m.startTasksRefresh()
		}
		return nil

	case EventTeamShutdown:
		m.teamSnapshot = m.team.Snapshot()
		return nil
	}
	return nil
}

func (m Model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Type == tea.KeyCtrlC {
		if m.team == nil || m.shuttingDown {
			m.Close()
			return m, tea.Quit
		}
		return m.beginGracefulShutdown()
	}

	if m.shuttingDown {
		return m, nil
	}

	if m.filtering {
		return m.handleFilterKey(msg)
	}

	switch m.mode {
	case modeTaskDetail:
		return m.handleTaskDetailKey(msg)
	case modeAddAgent:
		return m.handleAddAgentKey(msg)
	case modeDismissConfirm:
		return m.handleDismissConfirmKey(msg)
	}

	// Global tab switching & quit keys in normal mode.
	switch msg.String() {
	case "q":
		if m.team != nil {
			return m.beginGracefulShutdown()
		}
		m.Close()
		return m, tea.Quit
	case "tab":
		m.cycleTab(1)
		return m, m.onTabActivated()
	case "shift+tab":
		m.cycleTab(-1)
		return m, m.onTabActivated()
	case "1":
		return m.selectTabByIndex(0)
	case "2":
		return m.selectTabByIndex(1)
	case "3":
		return m.selectTabByIndex(2)
	}

	switch m.activeTab {
	case TabTasks:
		return m.handleTasksKey(msg)
	case TabAgents:
		return m.handleAgentsKey(msg)
	case TabDesign:
		return m.handleDesignKey(msg)
	}
	return m, nil
}

func (m Model) beginGracefulShutdown() (tea.Model, tea.Cmd) {
	m.shuttingDown = true
	m.mode = modeNormal
	m.filtering = false
	m.notice = "Shutting down local Team and releasing in-progress tasks..."
	team := m.team
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		err := team.Shutdown(ctx)
		return teamShutdownDoneMsg{err: err}
	}
}

func (m *Model) cycleTab(delta int) {
	if len(m.tabs) == 0 {
		return
	}
	idx := 0
	for i, t := range m.tabs {
		if t == m.activeTab {
			idx = i
			break
		}
	}
	next := (idx + delta%len(m.tabs) + len(m.tabs)) % len(m.tabs)
	m.activeTab = m.tabs[next]
}

func (m Model) selectTabByIndex(idx int) (tea.Model, tea.Cmd) {
	if idx < 0 || idx >= len(m.tabs) {
		return m, nil
	}
	m.activeTab = m.tabs[idx]
	return m, m.onTabActivated()
}

func (m *Model) onTabActivated() tea.Cmd {
	switch m.activeTab {
	case TabAgents:
		if m.team != nil {
			m.teamSnapshot = m.team.Snapshot()
			m.clampAgentSelection()
			m.syncSelectedAgentLogs()
		}
	case TabDesign:
		if m.designSnap == nil && !m.designLoading && m.designLoader != nil {
			return m.startDesignRefresh()
		}
	}
	return nil
}

// --- Tasks Tab Key Handling ---

func (m Model) handleFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.filtering = false
		m.filterQuery = ""
		m.clampAllSelections()
		return m, nil
	case tea.KeyEnter:
		m.filtering = false
		m.clampAllSelections()
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		runes := []rune(m.filterQuery)
		if len(runes) > 0 {
			m.filterQuery = string(runes[:len(runes)-1])
		}
		m.clampAllSelections()
		return m, nil
	case tea.KeySpace:
		m.filterQuery += " "
		m.clampAllSelections()
		return m, nil
	case tea.KeyRunes:
		m.filterQuery += string(msg.Runes)
		m.clampAllSelections()
		return m, nil
	}
	return m, nil
}

func (m Model) handleTasksKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.filterQuery != "" {
			m.filterQuery = ""
			m.clampAllSelections()
		} else {
			m.notice = ""
		}
		return m, nil
	case "/":
		m.filtering = true
		return m, nil
	case "r":
		m.notice = ""
		if m.team != nil {
			m.team.TriggerPoll()
			m.teamSnapshot = m.team.Snapshot()
		}
		return m, m.startTasksRefresh()
	case "left", "h":
		if m.selectedCol > 0 {
			m.selectedCol--
			m.clampColumnSelection(m.selectedCol)
		}
		return m, nil
	case "right", "l":
		if m.selectedCol < len(CanonicalColumns)-1 {
			m.selectedCol++
			m.clampColumnSelection(m.selectedCol)
		}
		return m, nil
	case "up", "k":
		if m.selectedRow[m.selectedCol] > 0 {
			m.selectedRow[m.selectedCol]--
			m.ensureSelectionVisible()
		}
		return m, nil
	case "down", "j":
		cards := m.FilteredColumnCards(m.selectedCol)
		if m.selectedRow[m.selectedCol] < len(cards)-1 {
			m.selectedRow[m.selectedCol]++
			m.ensureSelectionVisible()
		}
		return m, nil
	case "enter":
		if card, ok := m.SelectedCard(); ok {
			m.detailIssue = card.IssueNumber
			m.mode = modeTaskDetail
		}
		return m, nil
	case "u":
		if m.actionInFlight {
			return m, nil
		}
		if card, ok := m.SelectedCard(); ok && card.CanUnblock() {
			m.actionInFlight = true
			m.errMsg = ""
			m.notice = fmt.Sprintf("Unblocking #%d...", card.IssueNumber)
			return m, m.unblockIssueCmd(card.IssueNumber)
		}
		return m, nil
	case "m":
		if m.actionInFlight {
			return m, nil
		}
		if card, ok := m.SelectedCard(); ok && card.CanPromote() {
			m.actionInFlight = true
			m.errMsg = ""
			m.notice = fmt.Sprintf("Promoting #%d -> task::implement...", card.IssueNumber)
			return m, m.promoteDesignCmd(card.IssueNumber)
		}
		return m, nil
	case "g":
		if card, ok := m.SelectedCard(); ok {
			return m.jumpToAgentLogForIssue(card.IssueNumber)
		}
		return m, nil
	}
	return m, nil
}

func (m Model) handleTaskDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "backspace":
		m.mode = modeNormal
		m.detailIssue = 0
		return m, nil
	case "r":
		if m.team != nil {
			m.team.TriggerPoll()
			m.teamSnapshot = m.team.Snapshot()
		}
		return m, m.startTasksRefresh()
	case "u":
		if m.actionInFlight {
			return m, nil
		}
		if card, ok := m.detailCard(); ok && card.CanUnblock() {
			m.actionInFlight = true
			m.errMsg = ""
			m.notice = fmt.Sprintf("Unblocking #%d...", card.IssueNumber)
			return m, m.unblockIssueCmd(card.IssueNumber)
		}
		return m, nil
	case "m":
		if m.actionInFlight {
			return m, nil
		}
		if card, ok := m.detailCard(); ok && card.CanPromote() {
			m.actionInFlight = true
			m.errMsg = ""
			m.notice = fmt.Sprintf("Promoting #%d -> task::implement...", card.IssueNumber)
			return m, m.promoteDesignCmd(card.IssueNumber)
		}
		return m, nil
	case "g":
		if card, ok := m.detailCard(); ok {
			return m.jumpToAgentLogForIssue(card.IssueNumber)
		}
		return m, nil
	}
	return m, nil
}

func (m Model) jumpToAgentLogForIssue(issueNum int) (tea.Model, tea.Cmd) {
	if m.team == nil || issueNum <= 0 {
		return m, nil
	}
	workerID := m.ActiveWorkerForIssue(issueNum)
	if workerID == "" {
		return m, nil
	}
	m.mode = modeNormal
	m.detailIssue = 0
	m.activeTab = TabAgents
	m.teamSnapshot = m.team.Snapshot()
	m.selectWorkerByID(workerID)
	m.logAutoTail = true
	m.syncSelectedAgentLogs()
	m.scrollLogsToBottom()
	return m, nil
}

// --- Agents Tab Key Handling ---

func (m Model) handleAgentsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.team == nil {
		return m, nil
	}
	switch msg.String() {
	case "esc":
		m.notice = ""
		return m, nil
	case "up", "k":
		if m.selectedAgentIdx > 0 {
			m.selectedAgentIdx--
			m.updateSelectedWorkerFromIdx()
			m.logAutoTail = true
			m.syncSelectedAgentLogs()
			m.scrollLogsToBottom()
		}
		return m, nil
	case "down", "j":
		if m.selectedAgentIdx < len(m.teamSnapshot.Agents)-1 {
			m.selectedAgentIdx++
			m.updateSelectedWorkerFromIdx()
			m.logAutoTail = true
			m.syncSelectedAgentLogs()
			m.scrollLogsToBottom()
		}
		return m, nil
	case "pgup", "ctrl+u", "[":
		m.scrollLogs(-m.logPageSize())
		return m, nil
	case "pgdown", "ctrl+d", "]":
		m.scrollLogs(m.logPageSize())
		return m, nil
	case "G", "end":
		m.logAutoTail = true
		m.scrollLogsToBottom()
		return m, nil
	case "f":
		m.logAutoTail = !m.logAutoTail
		if m.logAutoTail {
			m.scrollLogsToBottom()
		}
		return m, nil
	case "r":
		m.team.TriggerPoll()
		m.teamSnapshot = m.team.Snapshot()
		m.clampAgentSelection()
		m.syncSelectedAgentLogs()
		return m, m.startTasksRefresh()
	case "a":
		m.mode = modeAddAgent
		m.addRoleIdx = 1 // default to "implement"
		m.addField = 0
		m.addAgentInput = ""
		m.addModelInput = ""
		m.addErr = ""
		m.addingAgent = false
		return m, nil
	case "p":
		ag, ok := m.SelectedAgent()
		if !ok {
			return m, nil
		}
		var err error
		if ag.State == AgentStatePaused || ag.State == AgentStateError || ag.PausePending {
			err = m.team.ResumeAgent(ag.WorkerID)
			if err == nil {
				m.notice = fmt.Sprintf("Resumed %s", ag.WorkerID)
			}
		} else {
			err = m.team.PauseAgent(ag.WorkerID)
			if err == nil {
				if ag.State == AgentStateWorking {
					m.notice = fmt.Sprintf("Pausing %s after current issue #%d", ag.WorkerID, ag.IssueNumber)
				} else {
					m.notice = fmt.Sprintf("Paused %s", ag.WorkerID)
				}
			}
		}
		if err != nil {
			m.errMsg = err.Error()
		} else {
			m.errMsg = ""
			m.teamSnapshot = m.team.Snapshot()
			m.clampAgentSelection()
		}
		return m, nil
	case "P":
		if m.teamSnapshot.Paused {
			m.team.ResumeAll()
			m.notice = "Resumed all Team members"
		} else {
			m.team.PauseAll()
			m.notice = "Paused all Team members"
		}
		m.teamSnapshot = m.team.Snapshot()
		m.clampAgentSelection()
		return m, nil
	case "x":
		ag, ok := m.SelectedAgent()
		if !ok {
			return m, nil
		}
		m.dismissWorkerID = ag.WorkerID
		m.dismissIssueNum = ag.IssueNumber
		m.dismissing = false
		m.mode = modeDismissConfirm
		return m, nil
	}
	return m, nil
}

func (m Model) handleAddAgentKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.addingAgent {
		return m, nil
	}
	switch msg.Type {
	case tea.KeyEsc:
		m.mode = modeNormal
		m.addErr = ""
		return m, nil
	case tea.KeyTab, tea.KeyDown:
		m.addField = (m.addField + 1) % 3
		return m, nil
	case tea.KeyShiftTab, tea.KeyUp:
		m.addField = (m.addField + 2) % 3
		return m, nil
	case tea.KeyEnter:
		role := shared.ManagedSkillRoles[m.addRoleIdx]
		override := AgentOverride{
			Agent: strings.TrimSpace(m.addAgentInput),
			Model: strings.TrimSpace(m.addModelInput),
		}
		m.addingAgent = true
		m.addErr = ""
		return m, m.addAgentCmd(role, override)
	}

	if m.addField == 0 {
		switch msg.String() {
		case "left", "h":
			m.addRoleIdx = (m.addRoleIdx + len(shared.ManagedSkillRoles) - 1) % len(shared.ManagedSkillRoles)
		case "right", "l":
			m.addRoleIdx = (m.addRoleIdx + 1) % len(shared.ManagedSkillRoles)
		case "1":
			m.addRoleIdx = 0
		case "2":
			m.addRoleIdx = 1
		case "3":
			m.addRoleIdx = 2
		}
		return m, nil
	}

	// Text input fields: addField == 1 (agent) or 2 (model).
	target := &m.addAgentInput
	if m.addField == 2 {
		target = &m.addModelInput
	}
	switch msg.Type {
	case tea.KeyBackspace, tea.KeyDelete:
		runes := []rune(*target)
		if len(runes) > 0 {
			*target = string(runes[:len(runes)-1])
		}
	case tea.KeySpace:
		*target += " "
	case tea.KeyRunes:
		*target += string(msg.Runes)
	}
	return m, nil
}

func (m Model) handleDismissConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.dismissing {
		return m, nil
	}
	switch msg.String() {
	case "esc", "n", "N":
		m.mode = modeNormal
		m.dismissWorkerID = ""
		m.dismissIssueNum = 0
		return m, nil
	case "enter", "y", "Y":
		if m.dismissWorkerID == "" {
			m.mode = modeNormal
			return m, nil
		}
		m.dismissing = true
		return m, m.dismissAgentCmd(m.dismissWorkerID)
	}
	return m, nil
}

// --- Design Tab Key Handling ---

func (m Model) handleDesignKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.notice = ""
		return m, nil
	case "r":
		m.notice = ""
		return m, m.startDesignRefresh()
	case "left", "h":
		m.moveDesignSelectionHorizontal(-1)
		return m, nil
	case "right", "l":
		m.moveDesignSelectionHorizontal(1)
		return m, nil
	case "up", "k":
		m.moveDesignSelectionVertical(-1)
		return m, nil
	case "down", "j":
		m.moveDesignSelectionVertical(1)
		return m, nil
	}
	return m, nil
}

type designLayerGroup struct {
	Layer   design.Layer
	Modules []design.Module
}

func (m Model) designLayerGroups() []designLayerGroup {
	if m.designSnap == nil || m.designSnap.Architecture == nil {
		return nil
	}
	arch := m.designSnap.Architecture
	byLayer := make(map[string][]design.Module, len(arch.Layers))
	declared := make(map[string]bool, len(arch.Layers))
	for _, l := range arch.Layers {
		declared[l.ID] = true
	}
	var orphans []design.Module
	for _, mod := range arch.Modules {
		if declared[mod.Layer] {
			byLayer[mod.Layer] = append(byLayer[mod.Layer], mod)
		} else {
			orphans = append(orphans, mod)
		}
	}
	groups := make([]designLayerGroup, 0, len(arch.Layers)+1)
	for _, l := range arch.Layers {
		groups = append(groups, designLayerGroup{
			Layer:   l,
			Modules: byLayer[l.ID],
		})
	}
	if len(orphans) > 0 {
		groups = append(groups, designLayerGroup{
			Layer:   design.Layer{ID: "(undeclared)", Name: "Undeclared Layer"},
			Modules: orphans,
		})
	}
	return groups
}

func (m *Model) ensureDesignSelection() {
	groups := m.designLayerGroups()
	if len(groups) == 0 {
		m.designSelectedID = ""
		return
	}
	if m.designSelectedID != "" {
		for _, g := range groups {
			for _, mod := range g.Modules {
				if mod.ID == m.designSelectedID {
					return
				}
			}
		}
	}
	for _, g := range groups {
		if len(g.Modules) > 0 {
			m.designSelectedID = g.Modules[0].ID
			return
		}
	}
	m.designSelectedID = ""
}

func (m *Model) moveDesignSelectionHorizontal(delta int) {
	groups := m.designLayerGroups()
	var flat []string
	cur := -1
	for _, g := range groups {
		for _, mod := range g.Modules {
			if mod.ID == m.designSelectedID {
				cur = len(flat)
			}
			flat = append(flat, mod.ID)
		}
	}
	if len(flat) == 0 {
		return
	}
	if cur < 0 {
		m.designSelectedID = flat[0]
		return
	}
	next := cur + delta
	if next < 0 {
		next = 0
	}
	if next >= len(flat) {
		next = len(flat) - 1
	}
	m.designSelectedID = flat[next]
}

func (m *Model) moveDesignSelectionVertical(delta int) {
	groups := m.designLayerGroups()
	var nonEmpty []designLayerGroup
	curLayer := -1
	curCol := 0
	for _, g := range groups {
		if len(g.Modules) == 0 {
			continue
		}
		for col, mod := range g.Modules {
			if mod.ID == m.designSelectedID {
				curLayer = len(nonEmpty)
				curCol = col
			}
		}
		nonEmpty = append(nonEmpty, g)
	}
	if len(nonEmpty) == 0 {
		return
	}
	if curLayer < 0 {
		m.designSelectedID = nonEmpty[0].Modules[0].ID
		return
	}
	targetLayer := curLayer + delta
	if targetLayer < 0 || targetLayer >= len(nonEmpty) {
		// Fall back to horizontal navigation within current layer if at top/bottom boundary.
		m.moveDesignSelectionHorizontal(delta)
		return
	}
	mods := nonEmpty[targetLayer].Modules
	if curCol >= len(mods) {
		curCol = len(mods) - 1
	}
	m.designSelectedID = mods[curCol].ID
}

// --- Async Commands ---

func (m *Model) startTasksRefresh() tea.Cmd {
	if m.loader == nil {
		return nil
	}
	m.loadSeq++
	m.loading = true
	return m.fetchSnapshotCmd(m.loadSeq)
}

func (m Model) fetchSnapshotCmd(seq int) tea.Cmd {
	loader := m.loader
	ctx := m.ctx
	return func() tea.Msg {
		if loader == nil {
			return snapshotLoadedMsg{seq: seq, err: fmt.Errorf("snapshot loader is not configured")}
		}
		snap, err := loader.LoadSnapshot(ctx)
		return snapshotLoadedMsg{seq: seq, snapshot: snap, err: err}
	}
}

func (m *Model) startDesignRefresh() tea.Cmd {
	if m.designLoader == nil {
		return nil
	}
	m.designLoadSeq++
	m.designLoading = true
	return m.fetchDesignCmd(m.designLoadSeq)
}

func (m Model) fetchDesignCmd(seq int) tea.Cmd {
	loader := m.designLoader
	ctx := m.ctx
	return func() tea.Msg {
		if loader == nil {
			return designLoadedMsg{seq: seq, err: fmt.Errorf("design loader is not configured")}
		}
		snap, err := loader.LoadDesign(ctx)
		return designLoadedMsg{seq: seq, design: snap, err: err}
	}
}

func (m Model) unblockIssueCmd(issueNum int) tea.Cmd {
	actions := m.actions
	ctx := m.ctx
	return func() tea.Msg {
		if actions == nil {
			return taskActionResultMsg{action: "unblock", issueNumber: issueNum, err: fmt.Errorf("task actions are not configured")}
		}
		err := actions.Unblock(ctx, issueNum)
		return taskActionResultMsg{action: "unblock", issueNumber: issueNum, err: err}
	}
}

func (m Model) promoteDesignCmd(issueNum int) tea.Cmd {
	actions := m.actions
	ctx := m.ctx
	return func() tea.Msg {
		if actions == nil {
			return taskActionResultMsg{action: "promote", issueNumber: issueNum, err: fmt.Errorf("task actions are not configured")}
		}
		err := actions.PromoteDesign(ctx, issueNum)
		return taskActionResultMsg{action: "promote", issueNumber: issueNum, err: err}
	}
}

func (m Model) addAgentCmd(role string, override AgentOverride) tea.Cmd {
	team := m.team
	return func() tea.Msg {
		if team == nil {
			return agentAddedMsg{err: fmt.Errorf("team controller is not configured")}
		}
		ag, err := team.AddAgent(role, override)
		return agentAddedMsg{agent: ag, err: err}
	}
}

func (m Model) dismissAgentCmd(workerID string) tea.Cmd {
	team := m.team
	return func() tea.Msg {
		if team == nil {
			return agentDismissedMsg{workerID: workerID, err: fmt.Errorf("team controller is not configured")}
		}
		err := team.DismissAgent(workerID)
		return agentDismissedMsg{workerID: workerID, err: err}
	}
}

func waitTeamEventCmd(ch <-chan TeamEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return teamEventClosedMsg{}
		}
		return teamEventMsg{event: ev}
	}
}

func tickRefreshCmd(interval time.Duration) tea.Cmd {
	return tea.Tick(interval, func(time.Time) tea.Msg {
		return refreshTickMsg{}
	})
}

func tickDurationCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg {
		return durationTickMsg{}
	})
}

// --- Selection & Scroll Helpers ---

func (m *Model) selectFirstNonEmptyColumn() {
	for i := range CanonicalColumns {
		if len(m.FilteredColumnCards(i)) > 0 {
			m.selectedCol = i
			m.selectedRow[i] = 0
			m.scrollOffset[i] = 0
			return
		}
	}
	m.selectedCol = 0
}

func (m *Model) restoreSelectedIssueInColumn(issueNum int) {
	cards := m.FilteredColumnCards(m.selectedCol)
	for i, c := range cards {
		if c.IssueNumber == issueNum {
			m.selectedRow[m.selectedCol] = i
			m.ensureSelectionVisible()
			return
		}
	}
}

func (m *Model) clampAllSelections() {
	for i := range CanonicalColumns {
		m.clampColumnSelection(i)
	}
	m.ensureSelectionVisible()
}

func (m *Model) clampColumnSelection(colIdx int) {
	if colIdx < 0 || colIdx >= len(CanonicalColumns) {
		return
	}
	cards := m.FilteredColumnCards(colIdx)
	if len(cards) == 0 {
		m.selectedRow[colIdx] = 0
		m.scrollOffset[colIdx] = 0
		return
	}
	if m.selectedRow[colIdx] >= len(cards) {
		m.selectedRow[colIdx] = len(cards) - 1
	}
	if m.selectedRow[colIdx] < 0 {
		m.selectedRow[colIdx] = 0
	}
	m.ensureColumnSelectionVisible(colIdx)
}

func (m *Model) ensureSelectionVisible() {
	m.ensureColumnSelectionVisible(m.selectedCol)
}

func (m *Model) ensureColumnSelectionVisible(colIdx int) {
	maxVisible := m.maxVisibleCardsPerColumn()
	if maxVisible <= 0 {
		maxVisible = 1
	}
	row := m.selectedRow[colIdx]
	if row < m.scrollOffset[colIdx] {
		m.scrollOffset[colIdx] = row
	}
	if row >= m.scrollOffset[colIdx]+maxVisible {
		m.scrollOffset[colIdx] = row - maxVisible + 1
	}
	if m.scrollOffset[colIdx] < 0 {
		m.scrollOffset[colIdx] = 0
	}
}

func (m Model) maxVisibleCardsPerColumn() int {
	// Reserve vertical space for tab/status header, banner, column header, and footer.
	avail := m.height - 10
	const cardHeight = 6
	if avail < cardHeight {
		return 1
	}
	return avail / cardHeight
}

func (m *Model) reconcileTaskModalWithSnapshot() {
	if m.mode != modeTaskDetail || m.actionInFlight {
		return
	}
	if _, ok := m.detailCard(); !ok {
		m.mode = modeNormal
		m.detailIssue = 0
	}
}

func (m Model) detailCard() (Card, bool) {
	if m.snapshot == nil || m.detailIssue <= 0 {
		return Card{}, false
	}
	for _, c := range m.snapshot.Cards {
		if c.IssueNumber == m.detailIssue {
			return m.enrichCardWithLocalWorker(c), true
		}
	}
	return Card{}, false
}

func (m Model) enrichCardWithLocalWorker(c Card) Card {
	if c.ActiveWorker == "" && m.team != nil {
		c.ActiveWorker = m.ActiveWorkerForIssue(c.IssueNumber)
	}
	return c
}

// --- Agents Selection & Logs Helpers ---

func (m *Model) clampAgentSelection() {
	agents := m.teamSnapshot.Agents
	if len(agents) == 0 {
		m.selectedAgentIdx = 0
		m.selectedWorkerID = ""
		m.logScrollOffset = 0
		return
	}
	if m.selectedWorkerID != "" {
		for i, ag := range agents {
			if ag.WorkerID == m.selectedWorkerID {
				m.selectedAgentIdx = i
				return
			}
		}
	}
	if m.selectedAgentIdx >= len(agents) {
		m.selectedAgentIdx = len(agents) - 1
	}
	if m.selectedAgentIdx < 0 {
		m.selectedAgentIdx = 0
	}
	m.selectedWorkerID = agents[m.selectedAgentIdx].WorkerID
}

func (m *Model) selectWorkerByID(workerID string) {
	for i, ag := range m.teamSnapshot.Agents {
		if ag.WorkerID == workerID {
			m.selectedAgentIdx = i
			m.selectedWorkerID = workerID
			return
		}
	}
	m.clampAgentSelection()
}

func (m *Model) updateSelectedWorkerFromIdx() {
	if m.selectedAgentIdx >= 0 && m.selectedAgentIdx < len(m.teamSnapshot.Agents) {
		m.selectedWorkerID = m.teamSnapshot.Agents[m.selectedAgentIdx].WorkerID
	} else {
		m.selectedWorkerID = ""
	}
}

func (m *Model) syncSelectedAgentLogs() {
	if m.team == nil || m.selectedWorkerID == "" {
		return
	}
	var afterSeq uint64
	if existing := m.agentLogs[m.selectedWorkerID]; len(existing) > 0 {
		afterSeq = existing[len(existing)-1].Seq
	}
	entries, err := m.team.AgentLogs(m.selectedWorkerID, afterSeq)
	if err != nil || len(entries) == 0 {
		return
	}
	m.appendAgentLogs(m.selectedWorkerID, entries)
	if m.logAutoTail {
		m.scrollLogsToBottom()
	}
}

func (m *Model) appendAgentLogs(workerID string, entries []LogEntry) {
	if len(entries) == 0 {
		return
	}
	existing := m.agentLogs[workerID]
	var lastSeq uint64
	if len(existing) > 0 {
		lastSeq = existing[len(existing)-1].Seq
	}
	next := make([]LogEntry, len(existing), len(existing)+len(entries))
	copy(next, existing)
	for _, e := range entries {
		if e.Seq > lastSeq {
			next = append(next, e)
			lastSeq = e.Seq
		}
	}
	if len(next) > maxRetainedLogLines {
		next = append([]LogEntry(nil), next[len(next)-maxRetainedLogLines:]...)
	}
	m.agentLogs[workerID] = next
}

func (m Model) logViewportHeight() int {
	h := m.height - 12
	if h < 4 {
		return 4
	}
	return h
}

func (m Model) logPageSize() int {
	p := m.logViewportHeight() / 2
	if p < 1 {
		return 1
	}
	return p
}

func (m *Model) scrollLogsToBottom() {
	logs := m.SelectedAgentLogs()
	vh := m.logViewportHeight()
	if len(logs) <= vh {
		m.logScrollOffset = 0
		return
	}
	m.logScrollOffset = len(logs) - vh
}

func (m *Model) clampLogScroll() {
	if m.logAutoTail {
		m.scrollLogsToBottom()
		return
	}
	logs := m.SelectedAgentLogs()
	vh := m.logViewportHeight()
	maxOffset := len(logs) - vh
	if maxOffset < 0 {
		maxOffset = 0
	}
	if m.logScrollOffset > maxOffset {
		m.logScrollOffset = maxOffset
	}
	if m.logScrollOffset < 0 {
		m.logScrollOffset = 0
	}
}

func (m *Model) scrollLogs(delta int) {
	logs := m.SelectedAgentLogs()
	vh := m.logViewportHeight()
	maxOffset := len(logs) - vh
	if maxOffset < 0 {
		maxOffset = 0
	}
	m.logScrollOffset += delta
	if m.logScrollOffset <= 0 {
		m.logScrollOffset = 0
		m.logAutoTail = maxOffset == 0
		return
	}
	if m.logScrollOffset >= maxOffset {
		m.logScrollOffset = maxOffset
		m.logAutoTail = true
		return
	}
	m.logAutoTail = false
}

// --- Public State Accessors ---

// Tabs returns the ordered list of visible top-level tabs.
func (m Model) Tabs() []Tab {
	return append([]Tab(nil), m.tabs...)
}

// ActiveTab returns the currently active top-level tab.
func (m Model) ActiveTab() Tab {
	return m.activeTab
}

// Snapshot returns the latest loaded Tasks Data snapshot (nil if not yet loaded).
func (m Model) Snapshot() *Snapshot {
	return m.snapshot
}

// SelectedColumn returns the currently focused Tasks column index (0..3).
func (m Model) SelectedColumn() int {
	return m.selectedCol
}

// ActiveWorkerForIssue returns the local workerID currently executing issueNum (or empty).
func (m Model) ActiveWorkerForIssue(issueNum int) string {
	if m.team == nil || issueNum <= 0 {
		return ""
	}
	for _, ag := range m.teamSnapshot.Agents {
		if ag.IssueNumber == issueNum && (ag.State == AgentStateWorking || ag.State == AgentStateStopping) {
			return ag.WorkerID
		}
	}
	return ""
}

// FilteredColumnCards returns cards in colIdx matching the current filter query,
// enriched with active local worker labels when TeamController is attached.
func (m Model) FilteredColumnCards(colIdx int) []Card {
	if m.snapshot == nil || colIdx < 0 || colIdx >= len(CanonicalColumns) {
		return nil
	}
	status := CanonicalColumns[colIdx].Status
	q := strings.TrimSpace(m.filterQuery)
	var out []Card
	for _, raw := range m.snapshot.Cards {
		if raw.ColumnStatus != status {
			continue
		}
		c := m.enrichCardWithLocalWorker(raw)
		if q != "" && !c.MatchesFilter(q) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// SelectedCard returns the currently highlighted card in the focused Tasks column, if any.
func (m Model) SelectedCard() (Card, bool) {
	cards := m.FilteredColumnCards(m.selectedCol)
	if len(cards) == 0 {
		return Card{}, false
	}
	row := m.selectedRow[m.selectedCol]
	if row < 0 || row >= len(cards) {
		return Card{}, false
	}
	return cards[row], true
}

// FilterQuery returns the active Tasks filter text.
func (m Model) FilterQuery() string {
	return m.filterQuery
}

// IsFiltering reports whether Tasks filter input mode is currently active.
func (m Model) IsFiltering() bool {
	return m.filtering
}

// InDetailModal reports whether the Task detail modal is currently open.
func (m Model) InDetailModal() bool {
	return m.mode == modeTaskDetail
}

// InAddAgentModal reports whether the Add Agent modal is currently open.
func (m Model) InAddAgentModal() bool {
	return m.mode == modeAddAgent
}

// InDismissModal reports whether the Dismiss confirmation modal is currently open.
func (m Model) InDismissModal() bool {
	return m.mode == modeDismissConfirm
}

// IsShuttingDown reports whether graceful Team shutdown is currently in progress.
func (m Model) IsShuttingDown() bool {
	return m.shuttingDown
}

// TeamSnapshot returns the latest local Team snapshot.
func (m Model) TeamSnapshot() TeamSnapshot {
	return m.teamSnapshot
}

// SelectedAgent returns the currently highlighted Team member on the Agents tab.
func (m Model) SelectedAgent() (AgentSnapshot, bool) {
	if len(m.teamSnapshot.Agents) == 0 || m.selectedAgentIdx < 0 || m.selectedAgentIdx >= len(m.teamSnapshot.Agents) {
		return AgentSnapshot{}, false
	}
	return m.teamSnapshot.Agents[m.selectedAgentIdx], true
}

// SelectedAgentLogs returns the retained log entries for the currently selected Agent.
func (m Model) SelectedAgentLogs() []LogEntry {
	if m.selectedWorkerID == "" {
		return nil
	}
	logs := m.agentLogs[m.selectedWorkerID]
	return append([]LogEntry(nil), logs...)
}

// LogAutoTail reports whether the Agents log pane is following the tail automatically.
func (m Model) LogAutoTail() bool {
	return m.logAutoTail
}

// DesignSnapshot returns the latest loaded DesignSnapshot (nil if not yet loaded).
func (m Model) DesignSnapshot() *DesignSnapshot {
	return m.designSnap
}

// SelectedDesignModule returns the currently selected module on the Design tab.
func (m Model) SelectedDesignModule() (design.Module, bool) {
	if m.designSnap == nil || m.designSnap.Architecture == nil || m.designSelectedID == "" {
		return design.Module{}, false
	}
	for _, mod := range m.designSnap.Architecture.Modules {
		if mod.ID == m.designSelectedID {
			return mod, true
		}
	}
	return design.Module{}, false
}

// DesignDownstreamIDs returns the declared downstream dependencies (depends_on) for moduleID.
func (m Model) DesignDownstreamIDs(moduleID string) []string {
	if m.designSnap == nil || m.designSnap.Architecture == nil || moduleID == "" {
		return nil
	}
	for _, mod := range m.designSnap.Architecture.Modules {
		if mod.ID == moduleID {
			return append([]string(nil), mod.DependsOn...)
		}
	}
	return nil
}

// DesignUpstreamIDs returns the declared upstream dependents (modules declaring depends_on moduleID).
func (m Model) DesignUpstreamIDs(moduleID string) []string {
	if m.designSnap == nil || m.designSnap.Architecture == nil || moduleID == "" {
		return nil
	}
	var out []string
	for _, mod := range m.designSnap.Architecture.Modules {
		for _, dep := range mod.DependsOn {
			if dep == moduleID {
				out = append(out, mod.ID)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// LastError returns the latest non-fatal error string shown in the banner.
func (m Model) LastError() string {
	return m.errMsg
}

// Notice returns the latest transient status notice shown in the banner.
func (m Model) Notice() string {
	return m.notice
}
