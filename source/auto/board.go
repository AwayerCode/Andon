package auto

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	Config        *shared.Config
	Agent         AgentSpec
	ExplicitAgent string // non-empty only when explicitly overridden via --agent / ANDON_AGENT
	AgentErr      string
	MaxParallel          int
	Interval             time.Duration
	AutoClose            bool
	MaxRounds            int
	StageTimeout         time.Duration
	StageTimeoutExplicit bool
	IdleTimeout          time.Duration
	IdleTimeoutExplicit  bool
	SubagentBrainRoot    string
	StartAuto            bool
	Compact              bool
	Menubar              bool
	OnStateChange        func(MenubarProjectState)

	// Optional hooks for deterministic offline testing (default to live Scan, ExecuteItem, git helpers).
	ScanFn               func(ctx context.Context, cfg *shared.Config, maxRounds int) (*Snapshot, error)
	ExecFn               func(ctx context.Context, cfg *shared.Config, agent AgentSpec, item BoardItem, autoClose bool, logs *LogBuffer) error
	CheckBranchFn        func(ctx context.Context, repoRoot, devBranch string) BranchCheck
	SwitchBranchFn       func(ctx context.Context, repoRoot, devBranch string) error
	PlanClearFn          func(ctx context.Context, cfg *shared.Config, openPRBranches map[string]bool) ClearPlan
	ExecClearFn          func(ctx context.Context, repoRoot string, plan ClearPlan) ClearResult
	InspectWIPFn         func(ctx context.Context, repoRoot string, issueNumber int, prBranch string) *WorktreeWIP
	MenubarSocketPath    string
	MenubarDriverFactory func() MenubarDriver
	TransientBackoffs    []time.Duration // optional backoff schedule for transient startup failures; nil defaults to [5s, 15s]
	ProgramOptions       []tea.ProgramOption
}

// Column index constants matching the 4-column Kanban pipeline (Left -> Right).
const (
	colTodo       = 0
	colInProgress = 1
	colInReview   = 2
	colDone       = 3
	numColumns    = 4

	compactWidthThreshold = 76
	minCompactWidth       = 22
)

type activeWorker struct {
	Item           BoardItem
	Agent          AgentSpec
	StartSignature string
	StartedAt      time.Time
	Logs           *LogBuffer
	Cancel         context.CancelFunc
}

type finishedRecord struct {
	Item           BoardItem
	Stage          Stage
	Agent          AgentSpec
	StartSignature string
	CheckPending   bool
	FinishedAt     time.Time
	Err            string
	WIP            *WorktreeWIP
	Logs           *LogBuffer
}

func progressSignature(it BoardItem) string {
	return fmt.Sprintf("%s|%d|%s|%d", it.Stage, it.PRNumber, it.PRHeadOID, it.ReviewRounds)
}

type retryState struct {
	attempts int
	startSig string
	retryAt  time.Time
	retryID  uint64
}

type (
	uiTickMsg      time.Time
	refreshTickMsg struct {
		gen uint64
		at  time.Time
	}
	retryTickMsg struct {
		issueNumber int
		id          uint64
		at          time.Time
	}
	scanResultMsg struct {
		snap   *Snapshot
		err    error
		manual bool
	}
	workerDoneMsg struct {
		issueNumber int
		stage       Stage
		err         error
		wip         *WorktreeWIP
	}
	// MenubarActionMsg routes a macOS menu bar action (ON/PAUSE/OFF/Refresh) into BoardModel.
	MenubarActionMsg struct {
		Action MenubarAction
	}
)

// BoardModel implements tea.Model for the read-only-first Andon Kanban board
// with a 3-state line switch (ON / PAUSE / OFF) and single-click card inspection modal.
type BoardModel struct {
	ctx        context.Context
	opts       BoardOptions
	lineState  LineState
	width         int
	height        int
	compactMode   bool
	compactScroll int
	colScroll     [numColumns]int
	modalIssue  int          // 0 means inspection modal is closed
	modalCol    int
	modalScroll int          // lines scrolled up from bottom of modal log view
	branchModal         *BranchCheck // non-nil when ON was blocked due to non-dev branch
	clearModal          *ClearPlan   // non-nil when CLEAR confirmation dialog is open
	scanning            bool
	pollGen             uint64
	consecutiveScanErrs int
	statusNote          string
	lastErr     string
	snapshot    *Snapshot
	active      map[int]*activeWorker
	history     map[int]*finishedRecord
	logsByIssue map[int]*LogBuffer
	fixAttempts map[int]int
	retries     map[int]*retryState
	retrySeq    uint64
	doneItems           []BoardItem
	now                 time.Time
	lastMenubarState    MenubarProjectState
	hasPublishedMenubar bool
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
	if opts.CheckBranchFn == nil {
		opts.CheckBranchFn = InspectBranch
	}
	if opts.SwitchBranchFn == nil {
		opts.SwitchBranchFn = SwitchToDevBranch
	}
	if opts.PlanClearFn == nil {
		opts.PlanClearFn = PlanClear
	}
	if opts.ExecClearFn == nil {
		opts.ExecClearFn = ExecuteClear
	}
	if opts.InspectWIPFn == nil {
		opts.InspectWIPFn = InspectIssueWorktreeWIP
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
		ctx:         ctx,
		opts:        opts,
		lineState:   state,
		width:       120,
		height:      34,
		compactMode: opts.Compact,
		scanning:    true,
		statusNote: note,
		active:      make(map[int]*activeWorker),
		history:     make(map[int]*finishedRecord),
		logsByIssue: make(map[int]*LogBuffer),
		fixAttempts: make(map[int]int),
		retries:     make(map[int]*retryState),
		now:         time.Now(),
	}
}

// RunBoard launches the interactive 4-column Bubble Tea Kanban whiteboard with mouse support,
// optionally attaching the merged macOS menu bar status monitor on darwin.
func RunBoard(ctx context.Context, opts BoardOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}

	makeDriver := opts.MenubarDriverFactory
	if makeDriver == nil {
		makeDriver = newPlatformMenubarDriver
	}

	var firstDriver MenubarDriver
	if opts.Menubar {
		firstDriver = makeDriver()
	}
	if firstDriver == nil {
		model := NewBoardModel(ctx, opts)
		progOpts := append([]tea.ProgramOption{
			tea.WithAltScreen(),
			tea.WithMouseCellMotion(),
			tea.WithContext(ctx),
		}, opts.ProgramOptions...)
		p := tea.NewProgram(model, progOpts...)
		_, err := p.Run()
		return err
	}

	var (
		progMu   sync.RWMutex
		prog     *tea.Program
		driverMu sync.RWMutex
		curDrv   = firstDriver
	)
	peerCtx, cancelPeer := context.WithCancel(ctx)
	defer cancelPeer()

	tuiStopped := make(chan struct{})
	tuiErrCh := make(chan error, 1)
	promoteCh := make(chan struct{}, 1)
	demoteCh := make(chan struct{}, 1)

	var peer *MenubarPeer
	opts.OnStateChange = func(st MenubarProjectState) {
		if peer != nil {
			peer.PublishLocalState(st)
		}
	}

	model := NewBoardModel(ctx, opts)
	progOpts := append([]tea.ProgramOption{
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
		tea.WithContext(ctx),
	}, opts.ProgramOptions...)
	p := tea.NewProgram(model, progOpts...)
	progMu.Lock()
	prog = p
	progMu.Unlock()

	peer = NewMenubarPeer(MenubarPeerConfig{
		SocketPath: opts.MenubarSocketPath,
		Initial:    model.MenubarState(),
		OnAction: func(action MenubarAction) {
			select {
			case <-tuiStopped:
				return
			default:
			}
			progMu.RLock()
			target := prog
			progMu.RUnlock()
			if target != nil {
				go target.Send(MenubarActionMsg{Action: action})
			}
		},
		OnPromote: func() {
			select {
			case promoteCh <- struct{}{}:
			default:
			}
		},
		OnDemote: func() {
			select {
			case demoteCh <- struct{}{}:
			default:
			}
		},
		OnUpdate: func(agg MenubarAggregate) {
			driverMu.RLock()
			drv := curDrv
			driverMu.RUnlock()
			if drv != nil {
				drv.Update(BuildMenubarMenuSpec(agg, time.Now()))
			}
		},
	})

	go func() {
		_, err := p.Run()
		close(tuiStopped)
		tuiErrCh <- err
	}()

	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		peer.Run(peerCtx)
	}()

	defer func() {
		cancelPeer()
		peer.Close()
		<-peerDone
	}()

	usedFirst := false
	for {
		select {
		case <-tuiStopped:
			return <-tuiErrCh
		case <-promoteCh:
			var drv MenubarDriver
			if !usedFirst {
				usedFirst = true
				drv = firstDriver
			} else {
				drv = makeDriver()
			}
			if drv == nil {
				return <-tuiErrCh
			}
			drv.SetOnClick(func(targetID string, action MenubarAction) {
				peer.DispatchAction(targetID, action)
			})
			driverMu.Lock()
			curDrv = drv
			driverMu.Unlock()

			drv.Update(BuildMenubarMenuSpec(peer.CurrentAggregate(), time.Now()))

			hostStop := make(chan struct{})
			go func(activeDrv MenubarDriver) {
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-hostStop:
						return
					case <-tuiStopped:
						activeDrv.Stop()
						return
					case <-demoteCh:
						activeDrv.Stop()
						return
					case now := <-ticker.C:
						if peer.HasActiveWorkers() {
							activeDrv.Update(BuildMenubarMenuSpec(peer.CurrentAggregate(), now))
						}
					}
				}
			}(drv)

			runErr := drv.Run(peerCtx)
			close(hostStop)
			if runErr != nil {
				return <-tuiErrCh
			}
			select {
			case <-tuiStopped:
				return <-tuiErrCh
			default:
			}
		}
	}
}

// Init kicks off the initial GitHub scan and periodic UI/refresh tickers.
func (m *BoardModel) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.scanCmd(false),
		uiTickCmd(time.Second),
	}
	if m.lineState == LineOn {
		m.pollGen++
		cmds = append(cmds, refreshTickCmd(m.opts.Interval, m.pollGen))
	}
	return tea.Batch(cmds...)
}

func uiTickCmd(interval time.Duration) tea.Cmd {
	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return uiTickMsg(t)
	})
}

func refreshTickCmd(interval time.Duration, gen uint64) tea.Cmd {
	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return refreshTickMsg{gen: gen, at: t}
	})
}

func retryTickCmd(issueNumber int, id uint64, delay time.Duration) tea.Cmd {
	return tea.Tick(delay, func(t time.Time) tea.Msg {
		return retryTickMsg{issueNumber: issueNumber, id: id, at: t}
	})
}

func (m *BoardModel) scanCmd(manual bool) tea.Cmd {
	cfg := m.opts.Config
	maxRounds := m.opts.MaxRounds
	scanFn := m.opts.ScanFn
	ctx := m.ctx
	return func() tea.Msg {
		snap, err := scanFn(ctx, cfg, maxRounds)
		return scanResultMsg{snap: snap, err: err, manual: manual}
	}
}

func (m *BoardModel) triggerManualRefresh() tea.Cmd {
	if m.scanning {
		return nil
	}
	m.scanning = true
	m.statusNote = "Refreshing GitHub..."
	return m.scanCmd(true)
}

// Update handles Bubble Tea messages (ticks, scans, worker exits, mouse clicks, keys, menu bar actions).
func (m *BoardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := m.updateInner(msg)
	m.publishMenubarState()
	return model, cmd
}

func (m *BoardModel) updateInner(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case MenubarActionMsg:
		switch msg.Action {
		case MenubarActionOn:
			return m, m.setLineState(LineOn)
		case MenubarActionPause:
			return m, m.setLineState(LinePause)
		case MenubarActionOff:
			return m, m.setLineState(LineOff)
		case MenubarActionRefresh:
			return m, m.triggerManualRefresh()
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case uiTickMsg:
		m.now = time.Time(msg)
		interval := time.Second
		if m.modalIssue != 0 {
			interval = 500 * time.Millisecond
		}
		return m, uiTickCmd(interval)

	case refreshTickMsg:
		if m.lineState != LineOn || msg.gen != m.pollGen {
			return m, nil
		}
		if m.scanning {
			return m, refreshTickCmd(m.opts.Interval, m.pollGen)
		}
		m.scanning = true
		return m, tea.Batch(m.scanCmd(false), refreshTickCmd(m.opts.Interval, m.pollGen))

	case retryTickMsg:
		if st, ok := m.retries[msg.issueNumber]; ok && st.retryID == msg.id {
			st.retryAt = time.Time{}
		}
		if m.lineState != LineOn {
			return m, nil
		}
		return m, tea.Batch(m.autoDispatchCmds()...)

	case scanResultMsg:
		m.scanning = false
		if msg.err != nil {
			m.consecutiveScanErrs++
			if msg.manual || m.consecutiveScanErrs >= 2 {
				m.lastErr = msg.err.Error()
				m.statusNote = "Refresh failed: " + msg.err.Error()
			}
			return m, nil
		}
		m.consecutiveScanErrs = 0
		m.lastErr = ""
		m.snapshot = msg.snap
		m.reconcileHistoryWithSnapshot(msg.snap)
		m.clampScrolls(m.columnBuckets())
		note := fmt.Sprintf("Synced %s", msg.snap.RefreshedAt.Format("15:04:05"))
		if len(msg.snap.Warnings) > 0 {
			note += " · WARN: " + msg.snap.Warnings[0]
		}
		m.statusNote = note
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
		elapsed := time.Since(w.StartedAt)
		if msg.err != nil {
			backoffs := m.effectiveTransientBackoffs()
			st := m.retries[msg.issueNumber]
			attempts := 0
			if st != nil {
				attempts = st.attempts
			}
			if m.lineState == LineOn && m.ctx.Err() == nil && attempts < len(backoffs) && IsTransientStartupFailure(msg.stage, elapsed, msg.err, w.Logs) {
				attempt := attempts + 1
				delay := backoffs[attempts]
				m.retrySeq++
				retryID := m.retrySeq
				if m.retries == nil {
					m.retries = make(map[int]*retryState)
				}
				if st == nil {
					st = &retryState{}
					m.retries[msg.issueNumber] = st
				}
				st.attempts = attempt
				st.startSig = w.StartSignature
				st.retryAt = time.Now().Add(delay)
				st.retryID = retryID
				if w.Logs != nil {
					w.Logs.Append(fmt.Sprintf("[retry] transient startup failure (attempt %d/%d); retrying in %s: %v", attempt, len(backoffs), delay, msg.err))
				}
				m.statusNote = fmt.Sprintf("Retry %d/%d for Issue #%d (%s) in %s", attempt, len(backoffs), msg.issueNumber, msg.stage, delay)
				cmds := append(m.autoDispatchCmds(), retryTickCmd(msg.issueNumber, retryID, delay))
				return m, tea.Batch(cmds...)
			}
		}

		rec := &finishedRecord{
			Item:           w.Item,
			Stage:          msg.stage,
			Agent:          w.Agent,
			StartSignature: w.StartSignature,
			FinishedAt:     time.Now(),
			WIP:            msg.wip,
			Logs:           w.Logs,
		}
		if msg.err != nil {
			delete(m.retries, msg.issueNumber)
			rec.Err = msg.err.Error()
			if msg.wip != nil {
				m.statusNote = fmt.Sprintf("ANDON: Issue #%d (%s) failed — WIP: %d dirty, %d unpushed (%s)",
					msg.issueNumber, msg.stage, msg.wip.DirtyFiles, msg.wip.UnpushedCommits, msg.wip.Path)
			} else {
				m.statusNote = fmt.Sprintf("ANDON: Issue #%d (%s) failed: %v", msg.issueNumber, msg.stage, msg.err)
			}
		} else {
			delete(m.retries, msg.issueNumber)
			rec.CheckPending = true
			if msg.stage == StageFix {
				m.fixAttempts[msg.issueNumber]++
			}
			if msg.stage == StageClose && w.Item.IssueNumber > 0 {
				m.recordDone(w.Item)
			}
			m.statusNote = fmt.Sprintf("Finished Issue #%d (%s)", msg.issueNumber, msg.stage)
		}
		m.history[msg.issueNumber] = rec
		m.scanning = true
		return m, m.scanCmd(false)

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *BoardModel) isCompactLayout() bool {
	return m.compactMode || (m.width > 0 && m.width < compactWidthThreshold)
}

func (m *BoardModel) hasAnyModal() bool {
	return m.modalIssue != 0 || m.branchModal != nil || m.clearModal != nil
}

func (m *BoardModel) closeAllModals() {
	m.modalIssue = 0
	m.modalScroll = 0
	m.branchModal = nil
	m.clearModal = nil
}

func (m *BoardModel) configuredDevBranch() string {
	if m.opts.Config == nil {
		return ""
	}
	if m.opts.Config.Branches.Dev != "" {
		return m.opts.Config.Branches.Dev
	}
	return m.opts.Config.PR.TargetBranch
}

func (m *BoardModel) setLineState(target LineState) tea.Cmd {
	switch target {
	case LineOn:
		if m.opts.Agent.Name == "" {
			m.statusNote = "Cannot start line: no headless agent configured (set auto.default.agent in andon.yaml or pass --agent)"
			return nil
		}
		if dev := m.configuredDevBranch(); dev != "" && m.opts.Config != nil && m.opts.Config.RepoRoot != "" {
			bc := m.opts.CheckBranchFn(m.ctx, m.opts.Config.RepoRoot, dev)
			if !bc.OnDev {
				m.closeAllModals()
				m.branchModal = &bc
				m.statusNote = fmt.Sprintf("Blocked ON: currently on %q, switch to dev branch %q first", bc.CurrentBranch, bc.DevBranch)
				return nil
			}
		}
		return m.activateLineOn()

	case LinePause:
		m.lineState = LinePause
		m.pollGen++
		if len(m.active) > 0 {
			m.statusNote = fmt.Sprintf("Line PAUSED — draining %d active task(s), no new dispatches", len(m.active))
		} else {
			m.statusNote = "Line PAUSED — no new dispatches"
		}
		return nil

	case LineOff:
		m.lineState = LineOff
		m.pollGen++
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

func (m *BoardModel) activateLineOn() tea.Cmd {
	// Toggling OFF -> ON resets prior failure/circuit-breaker locks so operators can retry cleanly.
	if m.lineState == LineOff {
		m.resetFailureLocks()
	}
	wasOn := m.lineState == LineOn
	m.lineState = LineOn
	m.statusNote = "Line ON — dispatching tasks"
	cmds := m.autoDispatchCmds()
	if !wasOn {
		m.pollGen++
		cmds = append(cmds, refreshTickCmd(m.opts.Interval, m.pollGen))
		if !m.scanning {
			m.scanning = true
			cmds = append(cmds, m.scanCmd(false))
		}
	}
	return tea.Batch(cmds...)
}

func (m *BoardModel) confirmBranchSwitchAndStart() tea.Cmd {
	if m.branchModal == nil {
		return nil
	}
	bc := *m.branchModal
	if bc.Dirty {
		m.statusNote = fmt.Sprintf("Cannot switch to %q: working tree has uncommitted changes", bc.DevBranch)
		m.branchModal = nil
		return nil
	}
	repoRoot := ""
	if m.opts.Config != nil {
		repoRoot = m.opts.Config.RepoRoot
	}
	if err := m.opts.SwitchBranchFn(m.ctx, repoRoot, bc.DevBranch); err != nil {
		m.statusNote = "Switch failed: " + err.Error()
		m.branchModal = nil
		return nil
	}
	m.branchModal = nil
	return m.activateLineOn()
}

func (m *BoardModel) openClearModal() {
	openPRBranches := make(map[string]bool)
	if m.snapshot != nil {
		for _, it := range m.snapshot.Items {
			if it.PRHeadRef != "" {
				openPRBranches[it.PRHeadRef] = true
			}
		}
	}
	plan := m.opts.PlanClearFn(m.ctx, m.opts.Config, openPRBranches)
	plan.ActiveWorkers = len(m.active)
	plan.HistoryItems = len(m.history)
	plan.DoneItems = len(m.doneItems)
	m.closeAllModals()
	m.clearModal = &plan
}

func (m *BoardModel) confirmClear() tea.Cmd {
	if m.clearModal == nil {
		return nil
	}
	plan := *m.clearModal
	m.clearModal = nil

	m.lineState = LineOff
	m.pollGen++
	stopped := m.stopAllWorkers()
	repoRoot := ""
	if m.opts.Config != nil {
		repoRoot = m.opts.Config.RepoRoot
	}
	res := m.opts.ExecClearFn(m.ctx, repoRoot, plan)
	res.StoppedWorkers = stopped

	m.history = make(map[int]*finishedRecord)
	m.logsByIssue = make(map[int]*LogBuffer)
	m.fixAttempts = make(map[int]int)
	m.retries = make(map[int]*retryState)
	m.doneItems = nil
	m.lastErr = ""
	m.consecutiveScanErrs = 0

	note := fmt.Sprintf("Cleared: stopped %d task(s), removed %d worktree(s), deleted %d branch(es)",
		res.StoppedWorkers, res.RemovedWorktrees, res.RemovedBranches)
	if len(res.Warnings) > 0 {
		note += " · WARN: " + res.Warnings[0]
	}
	m.statusNote = note
	if !m.scanning {
		m.scanning = true
		return m.scanCmd(false)
	}
	return nil
}

func defaultStageTimeout(stage Stage) time.Duration {
	switch stage {
	case StageImplement:
		return DefaultImplementTimeout
	case StageFix:
		return DefaultFixTimeout
	case StageReview:
		return DefaultReviewTimeout
	case StageClose:
		return DefaultCloseTimeout
	default:
		return DefaultStageTimeout
	}
}

func (m *BoardModel) effectiveStageTimeout(stage Stage) time.Duration {
	var timeout time.Duration
	if m.opts.StageTimeoutExplicit && m.opts.StageTimeout > 0 {
		timeout = m.opts.StageTimeout
	} else if m.opts.Config != nil {
		if raw := m.opts.Config.Auto.EffectiveStageTimeout(string(stage)); raw != "" {
			if d, err := time.ParseDuration(raw); err == nil && d > 0 {
				timeout = d
			}
		}
	}
	if timeout <= 0 && m.opts.StageTimeout > 0 {
		timeout = m.opts.StageTimeout
	}
	if timeout <= 0 {
		timeout = defaultStageTimeout(stage)
	}
	if stage == StageClose && timeout > DefaultCloseTimeout {
		return DefaultCloseTimeout
	}
	return timeout
}

var (
	errManualLineOff = errors.New("stopped by manual line OFF")
	errIdleStall     = errors.New("stopped by idle stall watchdog")
)

func (m *BoardModel) effectiveIdleTimeout() time.Duration {
	if m.opts.IdleTimeoutExplicit && m.opts.IdleTimeout > 0 {
		return m.opts.IdleTimeout
	}
	if m.opts.Config != nil && m.opts.Config.Auto.IdleTimeout != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(m.opts.Config.Auto.IdleTimeout)); err == nil && d > 0 {
			return d
		}
	}
	if m.opts.IdleTimeout > 0 {
		return m.opts.IdleTimeout
	}
	return DefaultIdleTimeout
}

type subagentActivitySnapshot struct {
	mod  time.Time
	size int64
}

func (m *BoardModel) launchItem(item BoardItem) tea.Cmd {
	if _, running := m.active[item.IssueNumber]; running {
		return nil
	}
	if item.Stage != StageClose && m.opts.Agent.Name == "" {
		return nil
	}

	cfg := m.opts.Config
	agent := m.opts.Agent
	if cfg != nil && m.opts.ExplicitAgent == "" && item.Stage != StageClose {
		if stageAgent, err := ResolveStageAgent(cfg, "", item.Stage, nil, nil); err == nil && stageAgent.Name != "" {
			agent = stageAgent
		}
	}

	ceiling := m.effectiveStageTimeout(item.Stage)
	idleTimeout := m.effectiveIdleTimeout()
	baseCtx, manualCancel := context.WithCancelCause(m.ctx)
	timeoutCtx, timeoutCancel := context.WithTimeout(baseCtx, ceiling)
	wctx, idleCancel := context.WithCancelCause(timeoutCtx)
	cancel := func() {
		manualCancel(errManualLineOff)
		idleCancel(errManualLineOff)
		timeoutCancel()
	}
	if m.logsByIssue == nil {
		m.logsByIssue = make(map[int]*LogBuffer)
	}
	logs, ok := m.logsByIssue[item.IssueNumber]
	if !ok || logs == nil {
		logs = &LogBuffer{}
		m.logsByIssue[item.IssueNumber] = logs
	}
	// Clear prior-stage sub-agent references so the modal never tails a completed
	// sub-agent from an earlier stage while the new stage is starting or deterministic.
	logs.ClearSubagents()
	agentLabel := agent.ShortLabel()
	if item.Stage == StageClose {
		agentLabel = "deterministic"
	}
	logs.Append(fmt.Sprintf("─── [%s] %s ───", item.Stage, agentLabel))
	startedAt := time.Now()
	logs.TouchActivity()

	m.active[item.IssueNumber] = &activeWorker{
		Item:           item,
		Agent:          agent,
		StartSignature: progressSignature(item),
		StartedAt:      startedAt,
		Logs:           logs,
		Cancel:         cancel,
	}
	delete(m.history, item.IssueNumber)

	autoClose := m.opts.AutoClose
	execFn := m.opts.ExecFn
	inspectWIPFn := m.opts.InspectWIPFn
	parentCtx := m.ctx
	repoRoot := ""
	if cfg != nil {
		repoRoot = cfg.RepoRoot
	}
	brainRoot := m.opts.SubagentBrainRoot
	return func() tea.Msg {
		var idleTriggered atomic.Bool
		var stopWatchdog chan struct{}
		var watchdogDone chan struct{}
		if idleTimeout > 0 && item.Stage != StageClose {
			stopWatchdog = make(chan struct{})
			watchdogDone = make(chan struct{})
			pollInterval := idleTimeout / 4
			if pollInterval < 5*time.Millisecond {
				pollInterval = 5 * time.Millisecond
			}
			if pollInterval > 5*time.Second {
				pollInterval = 5 * time.Second
			}
			go func() {
				defer close(watchdogDone)
				ticker := time.NewTicker(pollInterval)
				defer ticker.Stop()
				seenSub := make(map[string]subagentActivitySnapshot)
				for {
					select {
					case <-stopWatchdog:
						return
					case <-wctx.Done():
						return
					case <-ticker.C:
						lastAct := logs.LastActivity()
						if lastAct.IsZero() {
							lastAct = startedAt
						}
						for _, sub := range logs.Subagents() {
							mod, size, found := SubagentTranscriptActivity(brainRoot, sub.ConversationID)
							if !found {
								continue
							}
							prev, tracked := seenSub[sub.ConversationID]
							if !tracked {
								seenSub[sub.ConversationID] = subagentActivitySnapshot{mod: mod, size: size}
								if mod.After(lastAct) {
									logs.TouchActivity()
									lastAct = logs.LastActivity()
								}
							} else if size != prev.size || mod.After(prev.mod) {
								seenSub[sub.ConversationID] = subagentActivitySnapshot{mod: mod, size: size}
								logs.TouchActivity()
								lastAct = logs.LastActivity()
							}
						}
						if time.Since(lastAct) >= idleTimeout {
							idleTriggered.Store(true)
							idleCancel(errIdleStall)
							return
						}
					}
				}
			}()
		}

		err := execFn(wctx, cfg, agent, item, autoClose, logs)
		if stopWatchdog != nil {
			close(stopWatchdog)
			<-watchdogDone
		}
		if parentCtx.Err() == nil {
			if err != nil && idleTriggered.Load() {
				logs.Append(fmt.Sprintf("[watchdog] stage %s stalled with no output for %s; worker terminated", item.Stage, idleTimeout))
				err = fmt.Errorf("stage %s stalled (no activity for %s)", item.Stage, idleTimeout)
			} else if !idleTriggered.Load() && errors.Is(wctx.Err(), context.DeadlineExceeded) {
				logs.Append(fmt.Sprintf("[watchdog] stage %s reached wall-clock limit %s; worker terminated", item.Stage, ceiling))
				err = fmt.Errorf("stage %s timed out after %s", item.Stage, ceiling)
			}
		}
		var wip *WorktreeWIP
		if err != nil && !errors.Is(context.Cause(wctx), errManualLineOff) && item.IsWriteStage() && inspectWIPFn != nil && parentCtx.Err() == nil {
			wipCtx, wipCancel := context.WithTimeout(parentCtx, 3*time.Second)
			inspected := inspectWIPFn(wipCtx, repoRoot, item.IssueNumber, item.PRHeadRef)
			wipCancel()
			if inspected != nil && (inspected.DirtyFiles > 0 || inspected.UnpushedCommits > 0) {
				wip = inspected
				branchLabel := inspected.Branch
				if branchLabel == "" {
					branchLabel = "(detached)"
				}
				logs.Append(fmt.Sprintf("[wip] preserved worktree %s (branch %s: %d dirty file(s), %d unpushed commit(s))",
					inspected.Path, branchLabel, inspected.DirtyFiles, inspected.UnpushedCommits))
			}
		}
		return workerDoneMsg{
			issueNumber: item.IssueNumber,
			stage:       item.Stage,
			err:         err,
			wip:         wip,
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
			Agent:      w.Agent,
			FinishedAt: time.Now(),
			Logs:       w.Logs,
		}
	}
	return stopped
}

func (m *BoardModel) resetFailureLocks() {
	for _, rec := range m.history {
		rec.Err = ""
		rec.WIP = nil
		rec.CheckPending = false
	}
	clear(m.fixAttempts)
	clear(m.retries)
}

// reconcileHistoryWithSnapshot enforces two safety invariants after each GitHub scan:
//  1. Circuit-break tasks whose worker exited 0 without advancing GitHub state
//     (or exceeded MaxRounds fix attempts across StageFix -> StageWaitCI/StageReview -> StageFix
//     cycles) to prevent infinite token burn.
//  2. Automatically clear stale failure/circuit-breaker locks whenever remote GitHub state changes
//     (e.g., a human pushed a new commit or resolved the PR blocker).
func (m *BoardModel) reconcileHistoryWithSnapshot(snap *Snapshot) {
	if snap == nil {
		return
	}
	byIssue := make(map[int]BoardItem, len(snap.Items))
	for _, it := range snap.Items {
		byIssue[it.IssueNumber] = it
	}
	for num, rec := range m.history {
		it, stillOpen := byIssue[num]
		if !stillOpen {
			rec.CheckPending = false
			delete(m.fixAttempts, num)
			continue
		}
		if it.Stage == StageClose {
			delete(m.fixAttempts, num)
		}
		curSig := progressSignature(it)
		if rec.CheckPending {
			rec.CheckPending = false
			if rec.StartSignature != "" && curSig == rec.StartSignature {
				rec.Err = fmt.Sprintf("ANDON: worker exited 0 for %s without advancing GitHub state (paused; toggle OFF→ON or push new state to retry)", rec.Stage)
				if rec.Logs != nil {
					rec.Logs.Append(rec.Err)
				}
				continue
			}
			rec.StartSignature = curSig
		}
		if rec.Err != "" {
			if rec.StartSignature != "" && curSig != rec.StartSignature {
				rec.Err = ""
				rec.WIP = nil
				rec.StartSignature = curSig
				delete(m.fixAttempts, num)
			}
			continue
		}
		if it.Stage == StageFix && m.fixAttempts[num] >= m.opts.MaxRounds {
			rec.Err = fmt.Sprintf("ANDON: reached max fix attempts (%d/%d) without resolving fix stage", m.fixAttempts[num], m.opts.MaxRounds)
			rec.StartSignature = curSig
			if rec.Logs != nil {
				rec.Logs.Append(rec.Err)
			}
		}
	}
	for num, st := range m.retries {
		it, stillOpen := byIssue[num]
		if !stillOpen || (st.startSig != "" && progressSignature(it) != st.startSig) {
			delete(m.retries, num)
		}
	}
}

func (m *BoardModel) isDispatchBlocked(issueNumber int, now time.Time) bool {
	if rec, ok := m.history[issueNumber]; ok && rec.Err != "" {
		return true
	}
	if st, ok := m.retries[issueNumber]; ok && !st.retryAt.IsZero() && now.Before(st.retryAt) {
		return true
	}
	return false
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

	var lockedOpenPRScopes [][]string
	candidates := make([]BoardItem, 0, len(m.snapshot.Items))
	now := time.Now()
	for _, it := range m.snapshot.Items {
		if m.isDispatchBlocked(it.IssueNumber, now) {
			if hasOpenPRScopeLock(it) {
				lockedOpenPRScopes = append(lockedOpenPRScopes, it.Scope)
			}
			continue
		}
		candidates = append(candidates, it)
	}

	batch := planDispatch(candidates, activeIssues, activeWriteScopes, lockedOpenPRScopes, m.opts.MaxParallel, m.opts.AutoClose)
	var cmds []tea.Cmd
	for _, it := range batch {
		if cmd := m.launchItem(it); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return cmds
}

var defaultTransientBackoffs = []time.Duration{5 * time.Second, 15 * time.Second}

func (m *BoardModel) effectiveTransientBackoffs() []time.Duration {
	if m.opts.TransientBackoffs != nil {
		return m.opts.TransientBackoffs
	}
	return defaultTransientBackoffs
}

const (
	transientNoProgressStartupWindow = 15 * time.Second
	transientMarkerWindow            = 45 * time.Second
)

var transientLogMarkers = []string{
	"unexpected eof",
	"connection reset",
	"broken pipe",
	"tls handshake",
	"i/o timeout",
	"temporary failure",
	"502 bad gateway",
	"503 service unavailable",
	"504 gateway timeout",
	"http 502",
	"http 503",
	"http 504",
	"status 502",
	"status 503",
	"status 504",
	"error 502",
	"error 503",
	"error 504",
	"eligibility check failed",
	"dial tcp",
	"http2: client connection lost",
}

// IsTransientStartupFailure reports whether a worker error looks like an immediate
// transport/startup failure eligible for bounded auto-retry rather than a deterministic failure.
func IsTransientStartupFailure(stage Stage, elapsed time.Duration, err error, logs *LogBuffer) bool {
	if stage == StageClose || err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	errLower := strings.ToLower(err.Error())
	if strings.Contains(errLower, "timed out") ||
		strings.Contains(errLower, "stalled") ||
		strings.Contains(errLower, "deadline exceeded") {
		return false
	}

	var attemptLines []string
	if logs != nil {
		all := logs.Lines()
		startIdx := 0
		for i := len(all) - 1; i >= 0; i-- {
			if strings.HasPrefix(all[i], "─── [") {
				startIdx = i + 1
				break
			}
		}
		attemptLines = all[startIdx:]
	}

	hasTransientMarker := containsTransientMarker(errLower, true)
	if !hasTransientMarker && len(attemptLines) > 0 {
		tailStart := len(attemptLines) - 15
		if tailStart < 0 {
			tailStart = 0
		}
		for _, line := range attemptLines[tailStart:] {
			if strings.HasPrefix(line, "Spawning coordinator ") {
				continue
			}
			if containsTransientMarker(strings.ToLower(line), false) {
				hasTransientMarker = true
				break
			}
		}
	}
	if hasTransientMarker && elapsed < transientMarkerWindow {
		return true
	}

	if elapsed < transientNoProgressStartupWindow && !hasWorkerToolProgress(logs, attemptLines) {
		return true
	}
	return false
}

func containsTransientMarker(lower string, allowBareHTTPStatus bool) bool {
	if hasStandaloneToken(lower, "eof") {
		return true
	}
	if allowBareHTTPStatus {
		for _, code := range []string{"502", "503", "504"} {
			if hasStandaloneToken(lower, code) {
				return true
			}
		}
	}
	for _, marker := range transientLogMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func hasStandaloneToken(lower, tok string) bool {
	n := len(tok)
	for i := 0; i <= len(lower)-n; i++ {
		if lower[i:i+n] != tok {
			continue
		}
		prevOK := i == 0 || !isAlphaNum(lower[i-1])
		nextOK := i+n == len(lower) || !isAlphaNum(lower[i+n])
		if prevOK && nextOK {
			return true
		}
	}
	return false
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func hasWorkerToolProgress(logs *LogBuffer, attemptLines []string) bool {
	if logs != nil && len(logs.Subagents()) > 0 {
		return true
	}
	for _, line := range attemptLines {
		s := stripLogTimestamp(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(s, "[tool] "),
			strings.HasPrefix(s, "[cmd] "),
			strings.HasPrefix(s, "[subagent] "),
			strings.HasPrefix(s, "[ok] "),
			strings.HasPrefix(s, "$ "),
			strings.HasPrefix(s, "edit "),
			strings.HasPrefix(s, "read "),
			strings.HasPrefix(s, "search "):
			return true
		}
	}
	return false
}

func stripLogTimestamp(s string) string {
	if len(s) >= 11 && s[0] == '[' && s[3] == ':' && s[6] == ':' && s[9] == ']' && s[10] == ' ' {
		return s[11:]
	}
	return s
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

// MenubarState captures a serializable snapshot of the board's current live state for the menu bar.
func (m *BoardModel) MenubarState() MenubarProjectState {
	repoRoot := "andon"
	if m.opts.Config != nil && strings.TrimSpace(m.opts.Config.RepoRoot) != "" {
		repoRoot = m.opts.Config.RepoRoot
	}
	repoName := filepath.Base(repoRoot)
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = "Andon"
	}
	pid := os.Getpid()
	st := MenubarProjectState{
		ProjectID:  fmt.Sprintf("%s#%d", repoRoot, pid),
		RepoName:   repoName,
		RepoRoot:   repoRoot,
		PID:        pid,
		LineState:  m.lineState,
		DevBranch:  m.configuredDevBranch(),
		StatusNote: m.statusNote,
		LastErr:    m.lastErr,
		UpdatedAt:  m.now,
	}

	if len(m.active) > 0 {
		nums := make([]int, 0, len(m.active))
		for num := range m.active {
			nums = append(nums, num)
		}
		sort.Ints(nums)
		for _, num := range nums {
			w := m.active[num]
			lastLog := ""
			if w.Logs != nil {
				lines := w.Logs.Lines()
				for i := len(lines) - 1; i >= 0; i-- {
					if s := strings.TrimSpace(lines[i]); s != "" {
						lastLog = s
						break
					}
				}
			}
			st.Active = append(st.Active, MenubarWorkerState{
				IssueNumber: w.Item.IssueNumber,
				IssueTitle:  w.Item.IssueTitle,
				Stage:       w.Item.Stage,
				StartedAt:   w.StartedAt,
				LastLog:     lastLog,
			})
		}
	}

	blockedSeen := make(map[int]bool)
	if m.snapshot != nil {
		for _, it := range m.snapshot.Items {
			if _, running := m.active[it.IssueNumber]; running {
				continue
			}
			rec := m.history[it.IssueNumber]
			if it.Stage == StageBlocked || it.Stage == StageInvalid || (rec != nil && rec.Err != "") {
				reason := it.Detail
				if rec != nil && rec.Err != "" {
					reason = rec.Err
				}
				st.BlockedItems = append(st.BlockedItems, MenubarBlockedItem{
					IssueNumber: it.IssueNumber,
					Title:       it.IssueTitle,
					Reason:      reason,
				})
				blockedSeen[it.IssueNumber] = true
				continue
			}
			if it.Stage == StageReview || it.Stage == StageClose {
				st.ReviewCount++
			} else if it.Stage == StageImplement {
				st.TodoCount++
			}
		}
	}
	for num, rec := range m.history {
		if _, running := m.active[num]; running || blockedSeen[num] || rec == nil || rec.Err == "" {
			continue
		}
		st.BlockedItems = append(st.BlockedItems, MenubarBlockedItem{
			IssueNumber: num,
			Title:       rec.Item.IssueTitle,
			Reason:      rec.Err,
		})
		blockedSeen[num] = true
	}
	sort.Slice(st.BlockedItems, func(i, j int) bool {
		return st.BlockedItems[i].IssueNumber < st.BlockedItems[j].IssueNumber
	})
	st.BlockedCount = len(st.BlockedItems)
	return st
}

func (m *BoardModel) publishMenubarState() {
	if m.opts.OnStateChange == nil {
		return
	}
	st := m.MenubarState()
	if m.hasPublishedMenubar && menubarStateEqual(st, m.lastMenubarState) {
		return
	}
	m.lastMenubarState = st
	m.hasPublishedMenubar = true
	m.opts.OnStateChange(st)
}
