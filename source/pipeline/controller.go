package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// BranchMismatchError is returned when Pipeline -> On is rejected because the repository
// is not checked out on the configured branches.dev branch.
type BranchMismatchError struct {
	Check BranchCheck
}

func (e *BranchMismatchError) Error() string {
	return fmt.Sprintf("cannot start pipeline: currently on branch %q, expected dev branch %q", e.Check.CurrentBranch, e.Check.DevBranch)
}

// ActiveWorkerInfo summarizes an in-flight worker for external UI observers.
type ActiveWorkerInfo struct {
	IssueNumber int
	IssueTitle  string
	Stage       StageID
	WorkKind    WorkKind
	Agent       AgentSpec
	StartedAt   time.Time
	LastLog     string
}

// ControllerOptions configures a single-goroutine pipeline Controller.
type ControllerOptions struct {
	Config               *shared.Config
	Pipeline             *Pipeline // nil defaults to DefaultPipeline()
	Agent                AgentSpec
	ExplicitAgent        string // non-empty only when explicitly overridden via --agent / ANDON_AGENT
	MaxParallel          int
	Interval             time.Duration
	AutoClose            *bool // nil defaults to cfg.Auto.AutoCloseEnabled() (true when cfg is nil)
	MaxRounds            int
	StageTimeout         time.Duration
	StageTimeoutExplicit bool
	IdleTimeout          time.Duration
	IdleTimeoutExplicit  bool
	ScanTimeout          time.Duration // <= 0 defaults to DefaultScanTimeout (45s)
	ManualShutdownGrace  time.Duration // <= 0 defaults to DefaultManualGraceDelay (3s)
	SubagentBrainRoot    string
	TransientBackoffs    []time.Duration // nil defaults to [5s, 15s]

	// Optional hooks for deterministic offline testing (default to live implementations).
	ScanFn         ScanFunc
	ExecFn         ExecFunc
	LabelMutator   LabelMutator
	CheckBranchFn  func(ctx context.Context, repoRoot, devBranch string) BranchCheck
	SwitchBranchFn func(ctx context.Context, repoRoot, devBranch string) error
	PlanClearFn    func(ctx context.Context, cfg *shared.Config, openPRBranches map[string]bool) ClearPlan
	ExecClearFn    func(ctx context.Context, repoRoot string, plan ClearPlan) ClearResult
	InspectWIPFn   func(ctx context.Context, repoRoot string, issueNumber int, prBranch string) *WorktreeWIP
	CommentIssueFn func(ctx context.Context, cfg *shared.Config, issueNum int, body string) error
}

type activeWorker struct {
	RunID     uint64
	StartTask Task
	WorkKind  WorkKind
	Stage     StageID
	Agent     AgentSpec
	StartedAt time.Time
	Logs      *LogBuffer
	Cancel    context.CancelFunc
	DoneCh    chan struct{}
}

type pendingVerification struct {
	WorkKind   WorkKind
	StartTask  Task
	MinScanSeq uint64
	Logs       *LogBuffer
}

type retryState struct {
	attempts int
	startSig string
	retryAt  time.Time
	retryID  uint64
	timer    *time.Timer
}

type issueRuntime struct {
	active                   *activeWorker
	pendingVerify            *pendingVerification
	mutating                 bool
	mutatingTargetState      TaskState
	mutatingTargetStage      StageID
	mutatingTargetStageState StageState
	postMutMinScanSeq        uint64
	postMutTargetState       TaskState
	postMutTargetStage       StageID
	postMutTargetStageState  StageState
	labelMinFreshScanSeq     uint64
	reworkAttempts           int
	lastAgentHeadOID         string
	lastObservedStageState   StageState
	retries                  *retryState
	done                     bool
	doneScanSeq              uint64
	doneTask                 Task
	lastErr                  string
	lastBlockedCommentReason string
	wip                      *WorktreeWIP
}

type subagentActivitySnapshot struct {
	mod  time.Time
	size int64
}

type refreshWaiter struct {
	minSeq uint64
	ch     chan error
}

// Internal loop events (sent by async worker/scan/mutation/timer goroutines).
type (
	scanDoneEvent struct {
		seq  uint64
		snap *Snapshot
		err  error
	}
	workerDoneEvent struct {
		issueNum int
		runID    uint64
		workKind WorkKind
		err      error
		wip      *WorktreeWIP
	}
	labelMutationDoneEvent struct {
		issueNum            int
		targetSt            TaskState
		targetSg            StageID
		targetStageSt       StageState
		err                 error
		wip                 *WorktreeWIP
		fromVerify          bool
		fromUnblock         bool
		reply               chan error
		postedBlockedReason string
	}
	retryFiredEvent struct {
		issueNum int
		retryID  uint64
	}
)

// Internal synchronous commands sent by external callers to c.loop().
type (
	cmdSetState struct {
		ctx    context.Context
		target PipelineState
		reply  chan setStateReply
	}
	setStateReply struct {
		err     error
		waitChs []chan struct{}
	}
	cmdSwitchToDevAndStart struct {
		ctx   context.Context
		reply chan error
	}
	cmdRefresh struct {
		reply chan error
	}
	cmdUnblockIssue struct {
		ctx      context.Context
		issueNum int
		reply    chan error
	}
	cmdPlanClear struct {
		ctx   context.Context
		reply chan ClearPlan
	}
	cmdClearBegin struct {
		reply chan clearBeginReply
	}
	clearBeginReply struct {
		stopped int
		waitChs []chan struct{}
	}
	cmdClearFinish struct {
		res   ClearResult
		reply chan struct{}
	}
	cmdClose struct {
		reply chan []chan struct{}
	}
)

// Controller owns PipelineState (Off/Pause/On) and private per-issue runtime state inside
// a single event-loop goroutine, exposing immutable Snapshots, coalesced Subscribe streams,
// thread-safe per-issue TaskLogs, and idempotent control commands.
type Controller struct {
	rootCtx    context.Context
	rootCancel context.CancelFunc

	cfg                  *shared.Config
	pipeline             *Pipeline
	customPipeline       bool
	agent                AgentSpec
	explicitAgent        string
	customExec           bool
	maxParallel          int
	interval             time.Duration
	autoClose            bool
	maxRounds            int
	stageTimeout         time.Duration
	stageTimeoutExplicit bool
	idleTimeout          time.Duration
	idleTimeoutExplicit  bool
	scanTimeout          time.Duration
	manualShutdownGrace  time.Duration
	subagentBrainRoot    string
	transientBackoffs    []time.Duration

	scanFn         ScanFunc
	execFn         ExecFunc
	labelMutator   LabelMutator
	checkBranchFn  func(ctx context.Context, repoRoot, devBranch string) BranchCheck
	switchBranchFn func(ctx context.Context, repoRoot, devBranch string) error
	planClearFn    func(ctx context.Context, cfg *shared.Config, openPRBranches map[string]bool) ClearPlan
	execClearFn    func(ctx context.Context, repoRoot string, plan ClearPlan) ClearResult
	inspectWIPFn   func(ctx context.Context, repoRoot string, issueNumber int, prBranch string) *WorktreeWIP
	commentIssueFn func(ctx context.Context, cfg *shared.Config, issueNum int, body string) error

	// Channels owned by loop().
	cmdCh    chan any
	eventCh  chan any
	closedCh chan struct{}
	loopDone chan struct{}

	closeOnce sync.Once

	// State owned EXCLUSIVELY by loop().
	state               PipelineState
	runCtx              context.Context
	runCancel           context.CancelCauseFunc
	lastScan            *Snapshot
	lastScanSeq         uint64
	scanSeq             uint64
	scanning            bool
	scanQueued          bool
	refreshWaiters      []refreshWaiter
	runtime             map[int]*issueRuntime
	nextRunSeq          uint64
	nextRetrySeq        uint64
	pollTimer           *time.Timer
	pollTickCh          <-chan time.Time
	consecutiveScanErrs int
	statusNote          string
	lastErr             string

	// External reader-safe state (written only by loop() / protected by dedicated locks).
	latestSnapMu sync.RWMutex
	latestSnap   Snapshot
	latestNote   string
	latestErr    string
	latestActive []ActiveWorkerInfo
	latestWIPs   map[int]*WorktreeWIP

	subMu      sync.Mutex
	subNextID  uint64
	subClosed  bool
	subClients map[uint64]chan Snapshot

	logsMu      sync.RWMutex
	logsByIssue map[int]*LogBuffer
}

// NewController creates and starts a single-goroutine pipeline Controller in PipelineOff
// and kicks off an initial read-only GitHub scan.
func NewController(ctx context.Context, opts ControllerOptions) *Controller {
	if ctx == nil {
		ctx = context.Background()
	}
	rootCtx, rootCancel := context.WithCancel(ctx)

	maxParallel := opts.MaxParallel
	if maxParallel <= 0 {
		if opts.Config != nil && opts.Config.Auto.Parallel > 0 {
			maxParallel = opts.Config.Auto.Parallel
		} else {
			maxParallel = DefaultParallel
		}
	}

	interval := opts.Interval
	if interval <= 0 {
		if opts.Config != nil && opts.Config.Auto.Interval != "" {
			if d, err := time.ParseDuration(strings.TrimSpace(opts.Config.Auto.Interval)); err == nil && d > 0 {
				interval = d
			}
		}
	}
	if interval <= 0 {
		interval = DefaultInterval
	}

	maxRounds := opts.MaxRounds
	if maxRounds <= 0 {
		if opts.Config != nil && opts.Config.Auto.MaxRounds > 0 {
			maxRounds = opts.Config.Auto.MaxRounds
		} else {
			maxRounds = DefaultMaxRounds
		}
	}

	autoClose := true
	if opts.Config != nil {
		autoClose = opts.Config.Auto.AutoCloseEnabled()
	}
	if opts.AutoClose != nil {
		autoClose = *opts.AutoClose
	}

	manualGrace := opts.ManualShutdownGrace
	if manualGrace <= 0 {
		manualGrace = DefaultManualGraceDelay
	}

	scanTimeout := opts.ScanTimeout
	if scanTimeout <= 0 {
		scanTimeout = DefaultScanTimeout
	}

	customPipeline := opts.Pipeline != nil
	pipe := opts.Pipeline
	if pipe == nil {
		pipe = DefaultPipeline()
	}

	scanFn := opts.ScanFn
	if scanFn == nil {
		scanFn = Scan
	}
	customExec := opts.ExecFn != nil
	execFn := opts.ExecFn
	if execFn == nil {
		p := pipe
		execFn = func(ctx context.Context, cfg *shared.Config, agent AgentSpec, t Task, autoClose bool, logs *LogBuffer) error {
			return ExecuteTaskWithPipeline(ctx, p, cfg, agent, t, autoClose, logs)
		}
	}
	mutator := opts.LabelMutator
	if mutator == nil {
		mutator = GitHubLabelMutator{}
	}
	checkBranchFn := opts.CheckBranchFn
	if checkBranchFn == nil {
		checkBranchFn = InspectBranch
	}
	switchBranchFn := opts.SwitchBranchFn
	if switchBranchFn == nil {
		switchBranchFn = SwitchToDevBranch
	}
	planClearFn := opts.PlanClearFn
	if planClearFn == nil {
		planClearFn = PlanClear
	}
	execClearFn := opts.ExecClearFn
	if execClearFn == nil {
		execClearFn = ExecuteClear
	}
	inspectWIPFn := opts.InspectWIPFn
	if inspectWIPFn == nil {
		inspectWIPFn = InspectIssueWorktreeWIP
	}
	commentIssueFn := opts.CommentIssueFn
	if commentIssueFn == nil {
		if _, isGH := mutator.(GitHubLabelMutator); isGH {
			commentIssueFn = github.CommentIssue
		}
	}

	repoRoot := ""
	targetBranch := ""
	if opts.Config != nil {
		repoRoot = opts.Config.RepoRoot
		targetBranch = opts.Config.PR.TargetBranch
	}

	var backoffs []time.Duration
	if opts.TransientBackoffs != nil {
		backoffs = slices.Clone(opts.TransientBackoffs)
	}

	c := &Controller{
		rootCtx:              rootCtx,
		rootCancel:           rootCancel,
		cfg:                  opts.Config,
		pipeline:             pipe,
		customPipeline:       customPipeline,
		agent:                opts.Agent,
		explicitAgent:        strings.TrimSpace(opts.ExplicitAgent),
		customExec:           customExec,
		maxParallel:          maxParallel,
		interval:             interval,
		autoClose:            autoClose,
		maxRounds:            maxRounds,
		stageTimeout:         opts.StageTimeout,
		stageTimeoutExplicit: opts.StageTimeoutExplicit,
		idleTimeout:          opts.IdleTimeout,
		idleTimeoutExplicit:  opts.IdleTimeoutExplicit,
		scanTimeout:          scanTimeout,
		manualShutdownGrace:  manualGrace,
		subagentBrainRoot:    opts.SubagentBrainRoot,
		transientBackoffs:    backoffs,
		scanFn:               scanFn,
		execFn:               execFn,
		labelMutator:         mutator,
		checkBranchFn:        checkBranchFn,
		switchBranchFn:       switchBranchFn,
		planClearFn:          planClearFn,
		execClearFn:          execClearFn,
		inspectWIPFn:         inspectWIPFn,
		commentIssueFn:       commentIssueFn,
		cmdCh:                make(chan any),
		eventCh:              make(chan any, 64),
		closedCh:             make(chan struct{}),
		loopDone:             make(chan struct{}),
		state:                PipelineOff,
		runtime:              make(map[int]*issueRuntime),
		statusNote:           "Syncing GitHub...",
		latestSnap: Snapshot{
			RepoRoot:     repoRoot,
			TargetBranch: targetBranch,
			Pipeline:     PipelineOff,
			Columns:      pipe.Columns(),
			Tasks:        []Task{},
			MaxParallel:  maxParallel,
		},
		latestNote:  "Syncing GitHub...",
		latestWIPs:  make(map[int]*WorktreeWIP),
		subClients:  make(map[uint64]chan Snapshot),
		logsByIssue: make(map[int]*LogBuffer),
	}

	go c.loop()
	return c
}

// Snapshot returns an immutable deep copy of the Controller's latest Snapshot.
func (c *Controller) Snapshot() Snapshot {
	c.latestSnapMu.RLock()
	snap := cloneSnapshot(c.latestSnap)
	c.latestSnapMu.RUnlock()
	return snap
}

// StatusNote returns the latest human-readable Controller status line.
func (c *Controller) StatusNote() string {
	c.latestSnapMu.RLock()
	note := c.latestNote
	c.latestSnapMu.RUnlock()
	return note
}

// LastErr returns the most recent top-level scan or controller error message, if any.
func (c *Controller) LastErr() string {
	c.latestSnapMu.RLock()
	msg := c.latestErr
	c.latestSnapMu.RUnlock()
	return msg
}

// ActiveWorkers returns a sorted snapshot of currently running workers.
func (c *Controller) ActiveWorkers() []ActiveWorkerInfo {
	c.latestSnapMu.RLock()
	out := slices.Clone(c.latestActive)
	c.latestSnapMu.RUnlock()
	// Refresh latest log line for each active worker safely from thread-safe LogBuffer in O(1).
	for i := range out {
		c.logsMu.RLock()
		buf := c.logsByIssue[out[i].IssueNumber]
		c.logsMu.RUnlock()
		if buf != nil {
			out[i].LastLog = buf.LastNonEmptyLine()
		}
	}
	return out
}

// TaskWIP returns a copy of any preserved worktree WIP detected on failure for issueNum.
func (c *Controller) TaskWIP(issueNum int) *WorktreeWIP {
	c.latestSnapMu.RLock()
	wip := c.latestWIPs[issueNum]
	c.latestSnapMu.RUnlock()
	if wip == nil {
		return nil
	}
	cp := *wip
	return &cp
}

// Subscribe registers a latest-frame-coalescing Snapshot listener channel and returns
// the channel alongside an idempotent unsubscribe function.
func (c *Controller) Subscribe() (<-chan Snapshot, func()) {
	ch := make(chan Snapshot, 1)
	c.subMu.Lock()
	if c.subClosed {
		c.subMu.Unlock()
		close(ch)
		return ch, func() {}
	}
	c.subNextID++
	id := c.subNextID
	c.subClients[id] = ch
	c.subMu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			c.subMu.Lock()
			if existing, ok := c.subClients[id]; ok {
				delete(c.subClients, id)
				close(existing)
			}
			c.subMu.Unlock()
		})
	}
	return ch, unsub
}

// TaskLogs returns a thread-safe immutable snapshot copy of log lines for issueNum.
func (c *Controller) TaskLogs(issueNum int) []string {
	c.logsMu.RLock()
	buf := c.logsByIssue[issueNum]
	c.logsMu.RUnlock()
	if buf == nil {
		return nil
	}
	return buf.Lines()
}

// TaskSubagents returns a thread-safe copy of tracked sub-agent references for issueNum.
func (c *Controller) TaskSubagents(issueNum int) []SubagentRef {
	c.logsMu.RLock()
	buf := c.logsByIssue[issueNum]
	c.logsMu.RUnlock()
	if buf == nil {
		return nil
	}
	return buf.Subagents()
}

// SetPipelineState idempotently transitions the pipeline between Off, Pause, and On.
//   - On verifies branches.dev checkout (returning *BranchMismatchError on mismatch) and
//     resets in-memory retries & rework counters on Off -> On (never unblocking GitHub stage::<name>::error).
//   - Pause stops new dispatches while letting in-flight workers finish and persist verified label advances.
//   - Off stops new dispatches, cancels running workers, and awaits bounded process-group shutdown (<= 3s).
func (c *Controller) SetPipelineState(ctx context.Context, target PipelineState) error {
	if !target.Valid() {
		return fmt.Errorf("invalid pipeline state %q", target)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan setStateReply, 1)
	if !c.sendCmd(ctx, cmdSetState{ctx: ctx, target: target, reply: reply}) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("controller is closed")
	}
	select {
	case res := <-reply:
		if len(res.waitChs) > 0 {
			awaitWorkersShutdown(res.waitChs, c.manualShutdownGrace)
		}
		return res.err
	case <-c.closedCh:
		return errors.New("controller is closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SwitchToDevAndStart safely switches the repository working tree to configured branches.dev
// (refusing if dirty) and transitions the pipeline to PipelineOn.
func (c *Controller) SwitchToDevAndStart(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan error, 1)
	if !c.sendCmd(ctx, cmdSwitchToDevAndStart{ctx: ctx, reply: reply}) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("controller is closed")
	}
	select {
	case err := <-reply:
		return err
	case <-c.closedCh:
		return errors.New("controller is closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Refresh triggers an immediate GitHub scan and waits until its result is applied.
// When Pipeline == Off, Refresh is strictly read-only and never mutates GitHub labels.
func (c *Controller) Refresh(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan error, 1)
	if !c.sendCmd(ctx, cmdRefresh{reply: reply}) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("controller is closed")
	}
	select {
	case err := <-reply:
		return err
	case <-c.closedCh:
		return errors.New("controller is closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// UnblockIssue transitions issueNum from stage::<name>::error to stage::<name>::pending
// (preserving task::* and stage::<name>) via labelMutator.SetIssueLabels, resets per-issue
// in-memory transient counters, and triggers a fresh GitHub scan regardless of PipelineState.
func (c *Controller) UnblockIssue(ctx context.Context, issueNum int) error {
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan error, 1)
	if !c.sendCmd(ctx, cmdUnblockIssue{ctx: ctx, issueNum: issueNum, reply: reply}) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("controller is closed")
	}
	select {
	case err := <-reply:
		return err
	case <-c.closedCh:
		return errors.New("controller is closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PlanClear inspects active workers, Andon-managed worktrees, unused local branches,
// and session archive counts without mutating disk or git state.
func (c *Controller) PlanClear(ctx context.Context) (ClearPlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reply := make(chan ClearPlan, 1)
	if !c.sendCmd(ctx, cmdPlanClear{ctx: ctx, reply: reply}) {
		if ctx.Err() != nil {
			return ClearPlan{}, ctx.Err()
		}
		return ClearPlan{}, errors.New("controller is closed")
	}
	select {
	case plan := <-reply:
		return plan, nil
	case <-c.closedCh:
		return ClearPlan{}, errors.New("controller is closed")
	case <-ctx.Done():
		return ClearPlan{}, ctx.Err()
	}
}

// ExecuteClear transitions to PipelineOff, awaits bounded worker process-group shutdown (<= 3s)
// before removing planned worktrees and unused branches, resets all in-memory runtime state
// (including session Done archive and logs), and triggers a fresh read-only scan.
func (c *Controller) ExecuteClear(ctx context.Context, plan ClearPlan) (ClearResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	beginReply := make(chan clearBeginReply, 1)
	if !c.sendCmd(ctx, cmdClearBegin{reply: beginReply}) {
		if ctx.Err() != nil {
			return ClearResult{}, ctx.Err()
		}
		return ClearResult{}, errors.New("controller is closed")
	}
	var begin clearBeginReply
	select {
	case begin = <-beginReply:
	case <-c.closedCh:
		return ClearResult{}, errors.New("controller is closed")
	case <-ctx.Done():
		return ClearResult{}, ctx.Err()
	}

	// Strictly await bounded worker shutdown before touching worktrees on disk.
	if len(begin.waitChs) > 0 {
		awaitWorkersShutdown(begin.waitChs, c.manualShutdownGrace)
	}

	repoRoot := ""
	if c.cfg != nil {
		repoRoot = c.cfg.RepoRoot
	}
	res := c.execClearFn(ctx, repoRoot, plan)
	res.StoppedWorkers = begin.stopped

	finishReply := make(chan struct{}, 1)
	if !c.sendCmd(ctx, cmdClearFinish{res: res, reply: finishReply}) {
		return res, nil
	}
	select {
	case <-finishReply:
	case <-c.closedCh:
	case <-ctx.Done():
	}
	return res, nil
}

// Close idempotently shuts down the Controller, terminates any running workers within
// the bounded shutdown window (<= 3s), exits the event loop, and closes all subscribers.
func (c *Controller) Close() error {
	c.closeOnce.Do(func() {
		reply := make(chan []chan struct{}, 1)
		select {
		case c.cmdCh <- cmdClose{reply: reply}:
			select {
			case waitChs := <-reply:
				if len(waitChs) > 0 {
					awaitWorkersShutdown(waitChs, c.manualShutdownGrace)
				}
			case <-c.loopDone:
			}
		case <-c.loopDone:
		}
		c.rootCancel()
		<-c.loopDone
		c.closeAllSubscribers()
	})
	return nil
}

func (c *Controller) sendCmd(ctx context.Context, cmd any) bool {
	select {
	case <-c.closedCh:
		return false
	case <-ctx.Done():
		return false
	case c.cmdCh <- cmd:
		return true
	}
}

func (c *Controller) loop() {
	defer func() {
		c.stopPollTimer()
		c.stopAllRetryTimers()
		if c.runCancel != nil {
			c.runCancel(errManualLineOff)
		}
		c.failAllRefreshWaiters(errors.New("controller closed"))
		close(c.closedCh)
		close(c.loopDone)
	}()

	// Kick off initial read-only observation scan.
	c.startScan()

	for {
		select {
		case <-c.rootCtx.Done():
			c.stopAllWorkersLocked("Stopped by shutdown.")
			return

		case <-c.pollTickCh:
			c.pollTickCh = nil
			if c.state == PipelineOn {
				c.resetPollTimer()
				c.requestScan()
			}

		case rawCmd := <-c.cmdCh:
			if stop := c.handleCommand(rawCmd); stop {
				return
			}

		case rawEv := <-c.eventCh:
			c.handleEvent(rawEv)
		}
	}
}

func (c *Controller) handleCommand(raw any) bool {
	switch cmd := raw.(type) {
	case cmdSetState:
		err, waitChs := c.applySetPipelineState(cmd.ctx, cmd.target)
		cmd.reply <- setStateReply{err: err, waitChs: waitChs}

	case cmdSwitchToDevAndStart:
		cmd.reply <- c.applySwitchToDevAndStart(cmd.ctx)

	case cmdRefresh:
		minSeq := c.scanSeq
		if !c.scanning {
			c.startScan()
			minSeq = c.scanSeq
		} else {
			c.scanQueued = true
			minSeq = c.scanSeq + 1
		}
		c.refreshWaiters = append(c.refreshWaiters, refreshWaiter{minSeq: minSeq, ch: cmd.reply})

	case cmdUnblockIssue:
		c.applyUnblockIssue(cmd.ctx, cmd.issueNum, cmd.reply)

	case cmdPlanClear:
		openPRBranches := make(map[string]bool)
		if c.lastScan != nil {
			for _, t := range c.lastScan.Tasks {
				if t.PRHeadRef != "" {
					openPRBranches[t.PRHeadRef] = true
				}
			}
		}
		plan := c.planClearFn(cmd.ctx, c.cfg, openPRBranches)
		activeCount := 0
		historyCount := 0
		doneCount := 0
		for _, rt := range c.runtime {
			if rt.active != nil {
				activeCount++
			}
			if rt.done {
				doneCount++
			} else if rt.lastErr != "" || rt.reworkAttempts > 0 {
				historyCount++
			}
		}
		plan.ActiveWorkers = activeCount
		plan.HistoryItems = historyCount
		plan.DoneItems = doneCount
		cmd.reply <- plan

	case cmdClearBegin:
		c.state = PipelineOff
		c.stopPollTimer()
		c.stopAllRetryTimers()
		if c.runCancel != nil {
			c.runCancel(errManualLineOff)
			c.runCancel = nil
			c.runCtx = nil
		}
		waitChs := c.stopAllWorkersLocked("Stopped by Clear.")
		c.publishSnapshot()
		cmd.reply <- clearBeginReply{stopped: len(waitChs), waitChs: waitChs}

	case cmdClearFinish:
		c.stopAllRetryTimers()
		for _, rt := range c.runtime {
			rt.mutating = false
			rt.mutatingTargetState = ""
			rt.mutatingTargetStage = ""
			rt.mutatingTargetStageState = ""
			rt.postMutMinScanSeq = 0
			rt.postMutTargetState = ""
			rt.postMutTargetStage = ""
			rt.postMutTargetStageState = ""
		}
		c.runtime = make(map[int]*issueRuntime)
		c.logsMu.Lock()
		c.logsByIssue = make(map[int]*LogBuffer)
		c.logsMu.Unlock()
		c.lastErr = ""
		c.consecutiveScanErrs = 0
		note := fmt.Sprintf("Cleared: stopped %d task(s), removed %d worktree(s), deleted %d branch(es)",
			cmd.res.StoppedWorkers, cmd.res.RemovedWorktrees, cmd.res.RemovedBranches)
		if len(cmd.res.Warnings) > 0 {
			note += " · WARN: " + cmd.res.Warnings[0]
		}
		c.statusNote = note
		c.publishSnapshot()
		c.requestScan()
		close(cmd.reply)

	case cmdClose:
		c.state = PipelineOff
		c.stopPollTimer()
		c.stopAllRetryTimers()
		if c.runCancel != nil {
			c.runCancel(errManualLineOff)
			c.runCancel = nil
			c.runCtx = nil
		}
		waitChs := c.stopAllWorkersLocked("Stopped by controller close.")
		c.publishSnapshot()
		cmd.reply <- waitChs
		return true
	}
	return false
}

func (c *Controller) handleEvent(raw any) {
	switch ev := raw.(type) {
	case scanDoneEvent:
		c.handleScanDone(ev)
	case workerDoneEvent:
		c.handleWorkerDone(ev)
	case labelMutationDoneEvent:
		c.handleLabelMutationDone(ev)
	case retryFiredEvent:
		c.handleRetryFired(ev)
	}
}

func (c *Controller) applySetPipelineState(ctx context.Context, target PipelineState) (error, []chan struct{}) {
	if c.state == target {
		return nil, nil
	}

	switch target {
	case PipelineOn:
		if !c.customExec && !c.customPipeline && c.agent.Name == "" {
			probeStage := StageID("")
			if _, ok := c.pipeline.Stage(StageImplement); ok {
				probeStage = StageImplement
			} else if stages := c.pipeline.Stages(); len(stages) > 0 {
				probeStage = stages[0].Name()
			}
			if _, err := ResolveStageAgent(c.cfg, c.explicitAgent, probeStage, nil, nil); err != nil {
				c.statusNote = "Cannot start pipeline: no headless agent configured"
				c.publishSnapshot()
				return fmt.Errorf("cannot start pipeline: %w", err), nil
			}
		}
		if dev := configuredDevBranchForConfig(c.cfg); dev != "" && c.cfg != nil && c.cfg.RepoRoot != "" {
			bc := c.checkBranchFn(ctx, c.cfg.RepoRoot, dev)
			if !bc.OnDev {
				c.statusNote = fmt.Sprintf("Blocked ON: currently on %q, switch to dev branch %q first", bc.CurrentBranch, bc.DevBranch)
				c.publishSnapshot()
				return &BranchMismatchError{Check: bc}, nil
			}
		}
		return c.activateOn(), nil

	case PipelinePause:
		c.state = PipelinePause
		c.stopPollTimer()
		activeCount := c.activeWorkerCount()
		if activeCount > 0 {
			c.statusNote = fmt.Sprintf("Pipeline PAUSED — draining %d active task(s), no new dispatches", activeCount)
		} else {
			c.statusNote = "Pipeline PAUSED — no new dispatches"
		}
		c.publishSnapshot()
		return nil, nil

	case PipelineOff:
		c.state = PipelineOff
		c.stopPollTimer()
		c.stopAllRetryTimers()
		if c.runCancel != nil {
			c.runCancel(errManualLineOff)
			c.runCancel = nil
			c.runCtx = nil
		}
		// Drop any pending post-exit verifications so Off never mutates GitHub labels.
		for _, rt := range c.runtime {
			rt.pendingVerify = nil
		}
		waitChs := c.stopAllWorkersLocked("Stopped by pipeline OFF.")
		if len(waitChs) > 0 {
			c.statusNote = fmt.Sprintf("Pipeline OFF — stopped %d active task(s)", len(waitChs))
		} else {
			c.statusNote = "Pipeline OFF"
		}
		c.publishSnapshot()
		return nil, waitChs
	}
	return fmt.Errorf("unsupported pipeline state %q", target), nil
}

func (c *Controller) activateOn() error {
	prev := c.state
	if prev == PipelineOff {
		// Off -> On resets in-memory transient retries & rework counters ONLY;
		// NEVER mutates or unblocks persisted GitHub stage::<name>::error labels.
		c.resetInMemoryTransientState()
		c.runCtx, c.runCancel = context.WithCancelCause(c.rootCtx)
	} else if c.runCtx == nil {
		c.runCtx, c.runCancel = context.WithCancelCause(c.rootCtx)
	}

	c.state = PipelineOn
	c.statusNote = "Pipeline ON — dispatching tasks"
	c.resetPollTimer()
	c.publishSnapshot()
	// Always perform a fresh scan on entering On so decisions act on live GitHub facts.
	c.requestScan()
	return nil
}

func (c *Controller) applySwitchToDevAndStart(ctx context.Context) error {
	dev := configuredDevBranchForConfig(c.cfg)
	if dev == "" || c.cfg == nil || c.cfg.RepoRoot == "" {
		err, _ := c.applySetPipelineState(ctx, PipelineOn)
		return err
	}
	bc := c.checkBranchFn(ctx, c.cfg.RepoRoot, dev)
	if !bc.OnDev {
		if bc.Dirty {
			msg := fmt.Sprintf("cannot switch to %q: working tree has uncommitted changes", bc.DevBranch)
			c.statusNote = msg
			c.publishSnapshot()
			return errors.New(msg)
		}
		if err := c.switchBranchFn(ctx, c.cfg.RepoRoot, bc.DevBranch); err != nil {
			c.statusNote = "Switch failed: " + err.Error()
			c.publishSnapshot()
			return err
		}
	}
	err, _ := c.applySetPipelineState(ctx, PipelineOn)
	return err
}

func (c *Controller) resetInMemoryTransientState() {
	c.stopAllRetryTimers()
	for _, rt := range c.runtime {
		rt.reworkAttempts = 0
		rt.lastAgentHeadOID = ""
		rt.retries = nil
		rt.lastErr = ""
		rt.wip = nil
		rt.pendingVerify = nil
	}
}

func (c *Controller) requestScan() {
	if c.rootCtx.Err() != nil {
		return
	}
	if c.scanning {
		c.scanQueued = true
		return
	}
	c.startScan()
}

func (c *Controller) startScan() {
	if c.rootCtx.Err() != nil {
		return
	}
	c.scanSeq++
	seq := c.scanSeq
	c.scanning = true

	autoClose := c.autoClose
	opts := ScanOptions{
		Pipeline:  c.pipeline,
		MaxRounds: c.maxRounds,
		AutoClose: &autoClose,
		Running:   c.runningTasks(),
	}
	ctx := c.rootCtx
	cfg := c.cfg
	scanFn := c.scanFn
	scanTimeout := c.scanTimeout

	go func() {
		scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
		defer cancel()

		snap, err := scanFn(scanCtx, cfg, opts)
		if err != nil && errors.Is(scanCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			err = fmt.Errorf("github scan timed out after %s: %w", scanTimeout, err)
		}
		select {
		case c.eventCh <- scanDoneEvent{seq: seq, snap: snap, err: err}:
		case <-c.closedCh:
		}
	}()
}

func (c *Controller) handleScanDone(ev scanDoneEvent) {
	c.scanning = false
	if ev.err != nil {
		c.consecutiveScanErrs++
		c.lastErr = ev.err.Error()
		c.statusNote = "Refresh failed: " + ev.err.Error()
		c.publishSnapshot()
		c.notifyRefreshWaiters(ev.seq, ev.err)
		if c.scanQueued {
			c.scanQueued = false
			c.startScan()
		}
		return
	}

	c.consecutiveScanErrs = 0
	c.lastErr = ""
	if ev.snap == nil {
		ev.snap = &Snapshot{RefreshedAt: time.Now(), Tasks: []Task{}}
	}
	// Reconcile stale StageRunning markers if a worker exited while this scan was in flight.
	for i := range ev.snap.Tasks {
		t := &ev.snap.Tasks[i]
		rt := c.runtime[t.IssueNumber]
		if t.StageState == StageRunning && (rt == nil || rt.active == nil) {
			t.StageState = StagePending
		}
	}
	c.lastScan = ev.snap
	c.lastScanSeq = ev.seq
	for _, rt := range c.runtime {
		if rt.postMutMinScanSeq > 0 && ev.seq >= rt.postMutMinScanSeq {
			rt.postMutMinScanSeq = 0
			rt.postMutTargetState = ""
			rt.postMutTargetStage = ""
			rt.postMutTargetStageState = ""
		}
	}

	byIssue := make(map[int]Task, len(ev.snap.Tasks))
	for _, t := range ev.snap.Tasks {
		byIssue[t.IssueNumber] = t
	}

	// Step A: Verify deliverables for naturally finished workers once a post-exit scan arrives.
	// Runs in both PipelineOn and PipelinePause (so Pause drains & persists verified transitions),
	// and never mutates labels in PipelineOff.
	verifyNums := make([]int, 0)
	for num, rt := range c.runtime {
		if rt.pendingVerify != nil && ev.seq >= rt.pendingVerify.MinScanSeq {
			verifyNums = append(verifyNums, num)
		}
	}
	sort.Ints(verifyNums)
	for _, num := range verifyNums {
		rt := c.runtime[num]
		pv := rt.pendingVerify
		if c.state == PipelineOff {
			rt.pendingVerify = nil
			continue
		}
		rt.pendingVerify = nil
		postTask, found := byIssue[num]
		outcome := VerifyStageOutcomeWithPipeline(c.pipeline, pv.WorkKind, pv.StartTask, postTask, found, c.maxRounds, rt.reworkAttempts)
		if outcome.RecordRework {
			rt.reworkAttempts++
			rt.lastAgentHeadOID = outcome.NewHeadOID
		}
		if outcome.Reason != "" && pv.Logs != nil {
			pv.Logs.Append("[verify] " + outcome.Reason)
		}

		switch outcome.Action {
		case OutcomeAdvance:
			nextStage := outcome.TargetStage
			if nextStage == "" {
				nextStage = c.pipeline.NextStage(pv.StartTask.Stage)
			}
			if nextStage == StageDone || nextStage == "" {
				c.completeDoneTask(num, rt, pv.StartTask, postTask, found, ev.seq, outcome.Reason)
			} else {
				c.startLabelMutation(num, StateInProgress, nextStage, StagePending, outcome.Reason, false, true)
			}
		case OutcomeReject:
			target := outcome.TargetStage
			if target == "" {
				reason := outcome.Reason
				if reason == "" {
					reason = fmt.Sprintf("stage %q rejected task without target stage", pv.StartTask.Stage)
				}
				rt.lastErr = reason
				c.startLabelMutation(num, "", pv.StartTask.Stage, StageError, reason, outcome.InspectWIP, true)
			} else {
				c.startLabelMutation(num, StateInProgress, target, StagePending, outcome.Reason, false, true)
			}
		case OutcomeComplete:
			c.completeDoneTask(num, rt, pv.StartTask, postTask, found, ev.seq, outcome.Reason)
		case OutcomeError:
			rt.lastErr = outcome.Reason
			c.startLabelMutation(num, "", pv.StartTask.Stage, StageError, outcome.Reason, outcome.InspectWIP, true)
		case OutcomeNone:
			// Confirmed with labels already aligned (e.g., APPROVE waiting for closeout,
			// explicit stage::<name>::error, or concurrent external push).
		}
	}

	// Step B: Clean up disappeared non-Done, non-running tasks and detect human recoveries / external pushes.
	for num, rt := range c.runtime {
		if rt.done || rt.active != nil || rt.pendingVerify != nil || rt.mutating ||
			(rt.postMutMinScanSeq > 0 && ev.seq < rt.postMutMinScanSeq) {
			continue
		}
		if _, stillOpen := byIssue[num]; !stillOpen {
			c.clearIssueRetry(rt)
			delete(c.runtime, num)
		}
	}
	for _, t := range ev.snap.Tasks {
		rt := c.ensureRuntime(t.IssueNumber)
		if rt.done || (rt.postMutMinScanSeq > 0 && ev.seq < rt.postMutMinScanSeq) {
			continue
		}
		// Human recovery: stage::<name>::error -> non-error resets in-memory counters.
		if rt.lastObservedStageState == StageError && t.StageState != StageError {
			rt.reworkAttempts = 0
			rt.lastAgentHeadOID = ""
			rt.lastErr = ""
			rt.wip = nil
			c.clearIssueRetry(rt)
		}
		// Human/external push of a new HeadOID resets in-memory rework attempts.
		if rt.active == nil && rt.pendingVerify == nil &&
			t.PRHeadOID != "" && rt.lastAgentHeadOID != "" && t.PRHeadOID != rt.lastAgentHeadOID {
			rt.reworkAttempts = 0
			rt.lastAgentHeadOID = ""
			rt.lastErr = ""
			rt.wip = nil
			c.clearIssueRetry(rt)
		}
		if rt.retries != nil && rt.retries.startSig != "" && taskProgressSignature(t) != rt.retries.startSig {
			c.clearIssueRetry(rt)
		}
		rt.lastObservedStageState = t.StageState
	}

	// Step C: Apply Scan pending label transitions ONLY when Pipeline == On.
	if c.state == PipelineOn {
		for _, t := range ev.snap.Tasks {
			rt := c.runtime[t.IssueNumber]
			if rt == nil || rt.done || rt.active != nil || rt.pendingVerify != nil || rt.mutating ||
				(rt.postMutMinScanSeq > 0 && ev.seq < rt.postMutMinScanSeq) {
				continue
			}
			switch {
			case t.PendingAction == PendingActionError:
				reason := t.BlockReason
				if reason == "" {
					reason = "halted by consistency gate"
				}
				targetStage := t.PendingRouteTarget
				if targetStage == "" || targetStage == StageDone {
					targetStage = t.Stage
				}
				if targetStage == "" || targetStage == StageDone {
					targetStage = c.pipeline.FirstStage()
				}
				rt.lastErr = reason
				c.startLabelMutation(t.IssueNumber, t.PendingTaskState, targetStage, StageError, reason, false, false)

			case t.PendingAction == PendingActionSyncStageState:
				targetStageState := t.PendingStageState
				if !targetStageState.Valid() {
					targetStageState = t.StageState
				}
				if t.Stage != "" && t.Stage != StageDone && targetStageState.Valid() {
					c.startLabelMutation(t.IssueNumber, "", t.Stage, targetStageState, t.WaitReason, false, false)
				}

			case t.PendingAction == PendingActionRoute || t.PendingAction == PendingActionRouteToImplement:
				target := t.PendingRouteTarget
				if target == "" && t.PendingAction == PendingActionRouteToImplement {
					target = StageImplement
				}
				if target == "" {
					reason := t.Detail
					if reason == "" {
						reason = fmt.Sprintf("stage %q requested route without target stage", t.Stage)
					}
					rt.lastErr = reason
					c.startLabelMutation(t.IssueNumber, "", t.Stage, StageError, reason, false, false)
				} else if t.ReviewRounds >= c.maxRounds || rt.reworkAttempts >= c.maxRounds {
					reason := formatDualReworkLimitReason(t.ReviewRounds, rt.reworkAttempts, c.maxRounds)
					rt.lastErr = reason
					c.startLabelMutation(t.IssueNumber, "", t.Stage, StageError, reason, false, false)
				} else {
					c.startLabelMutation(t.IssueNumber, StateInProgress, target, StagePending, t.Detail, false, false)
				}

			case (t.IsRework || t.WorkKind == WorkImplementRework) &&
				t.PendingAction == PendingActionNone && t.StageState != StageError:
				if rt.reworkAttempts >= c.maxRounds {
					reason := formatDualReworkLimitReason(t.ReviewRounds, rt.reworkAttempts, c.maxRounds)
					rt.lastErr = reason
					c.startLabelMutation(t.IssueNumber, "", t.Stage, StageError, reason, false, false)
				}
			}
		}

		// Step D: Dispatch eligible work units up to maxParallel respecting scope locks.
		c.dispatchEligible()
	}

	note := fmt.Sprintf("Synced %s", ev.snap.RefreshedAt.Format("15:04:05"))
	if len(ev.snap.Warnings) > 0 {
		note += " · WARN: " + ev.snap.Warnings[0]
	}
	c.statusNote = note
	c.publishSnapshot()
	c.notifyRefreshWaiters(ev.seq, nil)

	if c.scanQueued {
		c.scanQueued = false
		c.startScan()
	}
}

func (c *Controller) completeDoneTask(num int, rt *issueRuntime, startTask, postTask Task, found bool, scanSeq uint64, reason string) {
	rt.reworkAttempts = 0
	rt.lastAgentHeadOID = ""
	rt.lastErr = ""
	rt.wip = nil
	c.clearIssueRetry(rt)
	archived := startTask
	if found {
		archived = postTask
	}
	archived.State = StateDone
	archived.Stage = StageDone
	archived.StageState = ""
	archived.ObservedStageState = ""
	archived.OpenPRCount = 0
	archived.WorkKind = WorkNone
	archived.PendingAction = PendingActionNone
	archived.PendingTaskState = ""
	archived.PendingRouteTarget = ""
	archived.PendingStageState = ""
	archived.WaitReason = ""
	archived.BlockReason = ""
	archived.ConflictWith = 0
	archived.Detail = "done"
	rt.done = true
	rt.doneScanSeq = scanSeq
	rt.doneTask = archived
	if !found || postTask.State != StateDone || postTask.ObservedStageState != "" {
		c.startLabelMutation(num, StateDone, "", "", reason, false, true)
	}
}

func (c *Controller) dispatchEligible() {
	if c.state != PipelineOn || c.lastScan == nil {
		return
	}

	now := time.Now()
	activeIssues := make(map[int]bool)
	activeAgentCount := 0
	var activeWriteScopes [][]string
	for num, rt := range c.runtime {
		if rt.active != nil {
			activeIssues[num] = true
			if rt.active.WorkKind != WorkVerifyCloseout {
				activeAgentCount++
			}
			if c.pipeline.WritesCode(rt.active.Stage) {
				activeWriteScopes = append(activeWriteScopes, rt.active.StartTask.Scope)
			}
		}
	}

	candidates := make([]Task, 0, len(c.lastScan.Tasks))
	for _, raw := range c.lastScan.Tasks {
		t := raw
		rt := c.runtime[t.IssueNumber]
		if rt != nil {
			if rt.done || rt.active != nil || rt.pendingVerify != nil || rt.mutating ||
				(rt.postMutMinScanSeq > 0 && c.lastScanSeq < rt.postMutMinScanSeq) {
				continue
			}
			if rt.retries != nil && !rt.retries.retryAt.IsZero() && now.Before(rt.retries.retryAt) {
				continue
			}
			if (t.IsRework || t.WorkKind == WorkImplementRework) && rt.reworkAttempts >= c.maxRounds {
				continue
			}
		}
		// Normalize stale StageRunning from a scan captured before this worker exited.
		if t.StageState == StageRunning {
			t.StageState = StagePending
		}
		candidates = append(candidates, t)
	}

	batch := planDispatchWithPipeline(c.pipeline, candidates, activeIssues, activeWriteScopes, activeAgentCount, c.maxParallel, c.autoClose)
	for _, t := range batch {
		c.launchWorker(t)
	}
}

func (c *Controller) launchWorker(t Task) {
	rt := c.ensureRuntime(t.IssueNumber)
	if rt.active != nil {
		return
	}

	agent := c.agent
	if c.cfg != nil && c.explicitAgent == "" && t.WorkKind != WorkVerifyCloseout {
		if stageAgent, err := ResolveStageAgent(c.cfg, "", t.Stage, nil, nil); err == nil && stageAgent.Name != "" {
			agent = stageAgent
		}
	}
	if !c.customExec && !c.customPipeline && t.WorkKind != WorkVerifyCloseout && agent.Name == "" {
		return
	}

	ceiling := EffectiveStageTimeout(c.cfg, t.WorkKind, c.stageTimeout, c.stageTimeoutExplicit)
	idleTimeout := EffectiveIdleTimeout(c.cfg, c.idleTimeout, c.idleTimeoutExplicit)

	parentRunCtx := c.runCtx
	if parentRunCtx == nil {
		parentRunCtx = c.rootCtx
	}
	baseCtx, manualCancel := context.WithCancelCause(parentRunCtx)
	timeoutCtx, timeoutCancel := context.WithTimeout(baseCtx, ceiling)
	wctx, idleCancel := context.WithCancelCause(timeoutCtx)
	wctx = WithManualShutdownGrace(wctx, c.manualShutdownGrace)
	cancel := func() {
		manualCancel(errManualLineOff)
		idleCancel(errManualLineOff)
		timeoutCancel()
	}

	logs := c.ensureLogBuffer(t.IssueNumber)
	logs.ClearSubagents()
	agentLabel := agent.ShortLabel()
	if t.WorkKind == WorkVerifyCloseout {
		agentLabel = "deterministic"
	}
	logs.Append(fmt.Sprintf("─── [%s] %s ───", t.WorkKind, agentLabel))
	startedAt := time.Now()
	logs.TouchActivity()

	var knownLabels []string
	if rt.active == nil && !rt.mutating && rt.pendingVerify == nil &&
		c.lastScanSeq > 0 && c.lastScanSeq >= rt.labelMinFreshScanSeq && len(t.Labels) > 0 {
		knownLabels = slices.Clone(t.Labels)
	}
	rt.labelMinFreshScanSeq = c.scanSeq + 1

	c.nextRunSeq++
	runID := c.nextRunSeq
	doneCh := make(chan struct{})
	rt.active = &activeWorker{
		RunID:     runID,
		StartTask: t,
		WorkKind:  t.WorkKind,
		Stage:     t.Stage,
		Agent:     agent,
		StartedAt: startedAt,
		Logs:      logs,
		Cancel:    cancel,
		DoneCh:    doneCh,
	}
	rt.lastErr = ""
	rt.wip = nil

	writesCode := c.pipeline.WritesCode(t.Stage)
	cfg := c.cfg
	autoClose := c.autoClose
	execFn := c.execFn
	mutator := c.labelMutator
	inspectWIPFn := c.inspectWIPFn
	brainRoot := c.subagentBrainRoot
	rootCtx := c.rootCtx
	repoRoot := ""
	if cfg != nil {
		repoRoot = cfg.RepoRoot
	}

	go func() {
		defer close(doneCh)

		// Before dispatching, ensure GitHub labels reflect task::in-progress + stage::<name>::running.
		if t.State != StateInProgress || t.ObservedStageState != StageRunning {
			logs.Append(fmt.Sprintf("Transitioning Issue #%d -> %s, %s...", t.IssueNumber, StateInProgress.Label(), t.Stage.Label(StageRunning)))
			if err := setIssueLabelsWithKnown(wctx, mutator, cfg, t.IssueNumber, knownLabels, StateInProgress, t.Stage, StageRunning); err != nil {
				logs.Append("ERROR: failed to transition dispatch labels: " + err.Error())
				select {
				case c.eventCh <- workerDoneEvent{issueNum: t.IssueNumber, runID: runID, workKind: t.WorkKind, err: err}:
				case <-c.closedCh:
				}
				return
			}
		}

		var idleTriggered atomic.Bool
		var stopWatchdog chan struct{}
		var watchdogDone chan struct{}
		if idleTimeout > 0 && t.WorkKind != WorkVerifyCloseout {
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

		err := execFn(wctx, cfg, agent, t, autoClose, logs)
		if stopWatchdog != nil {
			close(stopWatchdog)
			<-watchdogDone
		}
		if rootCtx.Err() == nil && !errors.Is(context.Cause(wctx), errManualLineOff) {
			if err != nil && idleTriggered.Load() {
				logs.Append(fmt.Sprintf("[watchdog] %s stalled with no output for %s; worker terminated", t.WorkKind, idleTimeout))
				err = fmt.Errorf("%s stalled (no activity for %s)", t.WorkKind, idleTimeout)
			} else if !idleTriggered.Load() && errors.Is(wctx.Err(), context.DeadlineExceeded) {
				logs.Append(fmt.Sprintf("[watchdog] %s reached wall-clock limit %s; worker terminated", t.WorkKind, ceiling))
				err = fmt.Errorf("%s timed out after %s", t.WorkKind, ceiling)
			}
		}

		var wip *WorktreeWIP
		if err != nil && !errors.Is(context.Cause(wctx), errManualLineOff) && writesCode && inspectWIPFn != nil && rootCtx.Err() == nil {
			wipCtx, wipCancel := context.WithTimeout(rootCtx, 3*time.Second)
			inspected := inspectWIPFn(wipCtx, repoRoot, t.IssueNumber, t.PRHeadRef)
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

		select {
		case c.eventCh <- workerDoneEvent{
			issueNum: t.IssueNumber,
			runID:    runID,
			workKind: t.WorkKind,
			err:      err,
			wip:      wip,
		}:
		case <-c.closedCh:
		}
	}()
}

func (c *Controller) handleWorkerDone(ev workerDoneEvent) {
	rt, ok := c.runtime[ev.issueNum]
	if !ok || rt.active == nil || rt.active.RunID != ev.runID {
		// Worker was cancelled via Off / Clear / Close; ignore late exit.
		return
	}
	w := rt.active
	rt.active = nil
	rt.labelMinFreshScanSeq = c.scanSeq + 1
	if w.Cancel != nil {
		w.Cancel()
	}

	elapsed := time.Since(w.StartedAt)
	if ev.err != nil {
		backoffs := c.effectiveTransientBackoffs()
		attempts := 0
		if rt.retries != nil {
			attempts = rt.retries.attempts
		}
		if c.state == PipelineOn && c.rootCtx.Err() == nil && attempts < len(backoffs) &&
			IsTransientStartupFailure(w.WorkKind, elapsed, ev.err, w.Logs) {
			attempt := attempts + 1
			delay := backoffs[attempts]
			c.nextRetrySeq++
			retryID := c.nextRetrySeq
			c.clearIssueRetry(rt)
			timer := time.AfterFunc(delay, func() {
				select {
				case c.eventCh <- retryFiredEvent{issueNum: ev.issueNum, retryID: retryID}:
				case <-c.closedCh:
				}
			})
			rt.retries = &retryState{
				attempts: attempt,
				startSig: taskProgressSignature(w.StartTask),
				retryAt:  time.Now().Add(delay),
				retryID:  retryID,
				timer:    timer,
			}
			if w.Logs != nil {
				w.Logs.Append(fmt.Sprintf("[retry] transient startup failure (attempt %d/%d); retrying in %s: %v", attempt, len(backoffs), delay, ev.err))
			}
			c.statusNote = fmt.Sprintf("Retry %d/%d for Issue #%d (%s) in %s", attempt, len(backoffs), ev.issueNum, w.WorkKind, delay)
			c.dispatchEligible()
			c.publishSnapshot()
			return
		}

		// Permanent execution failure, watchdog timeout/stall, or retries exhausted -> persist stage::<name>::error (preserving task::* and WIP).
		c.clearIssueRetry(rt)
		rt.lastErr = ev.err.Error()
		rt.wip = ev.wip
		if ev.wip != nil {
			c.statusNote = fmt.Sprintf("ERROR: Issue #%d (%s) failed — WIP: %d dirty, %d unpushed (%s)",
				ev.issueNum, w.WorkKind, ev.wip.DirtyFiles, ev.wip.UnpushedCommits, ev.wip.Path)
		} else {
			c.statusNote = fmt.Sprintf("ERROR: Issue #%d (%s) failed: %v", ev.issueNum, w.WorkKind, ev.err)
		}
		if c.state == PipelineOn || c.state == PipelinePause {
			c.startLabelMutation(ev.issueNum, "", w.Stage, StageError, ev.err.Error(), false, true)
		}
		c.publishSnapshot()
		return
	}

	// Exit code 0 alone never advances a stage: schedule post-exit scan to verify deliverable.
	c.clearIssueRetry(rt)
	rt.wip = nil
	rt.pendingVerify = &pendingVerification{
		WorkKind:   w.WorkKind,
		StartTask:  w.StartTask,
		MinScanSeq: c.scanSeq + 1,
		Logs:       w.Logs,
	}
	c.statusNote = fmt.Sprintf("Finished Issue #%d (%s); verifying deliverable...", ev.issueNum, w.WorkKind)
	c.publishSnapshot()
	c.requestScan()
}

type labelMutationParams struct {
	issueNum                 int
	newState                 TaskState
	newStage                 StageID
	newStageState            StageState
	commentStage             StageID
	reason                   string
	latestKnownBlockedReason string
	logLine                  string
	mutCtx                   context.Context
	cleanup                  func()
	prHeadRef                string
	knownLabels              []string
	inspectWIP               bool
	fromVerify               bool
	fromUnblock              bool
	reply                    chan error
}

func (c *Controller) applyUnblockIssue(ctx context.Context, issueNum int, reply chan error) {
	rt := c.ensureRuntime(issueNum)
	if rt.done {
		reply <- fmt.Errorf("issue #%d is already done", issueNum)
		return
	}
	if rt.active != nil || rt.pendingVerify != nil || rt.mutating {
		reply <- fmt.Errorf("issue #%d is currently busy", issueNum)
		return
	}

	rt.postMutMinScanSeq = 0
	rt.postMutTargetState = ""
	rt.postMutTargetStage = ""
	rt.postMutTargetStageState = ""

	stage := StageID("")
	if c.lastScan != nil {
		for _, t := range c.lastScan.Tasks {
			if t.IssueNumber == issueNum {
				if t.Stage != "" && t.Stage != StageDone {
					stage = t.Stage
				}
				break
			}
		}
	}
	if stage == "" {
		stage = c.pipeline.FirstStage()
	}

	mutCtx, mutCancel := context.WithCancel(c.rootCtx)
	stopWatch := context.AfterFunc(ctx, mutCancel)
	cleanup := func() {
		stopWatch()
		mutCancel()
	}

	c.launchLabelMutation(rt, labelMutationParams{
		issueNum:      issueNum,
		newStage:      stage,
		newStageState: StagePending,
		logLine:       fmt.Sprintf("[label] -> %s (manual unblock)", stage.Label(StagePending)),
		mutCtx:        mutCtx,
		cleanup:       cleanup,
		fromUnblock:   true,
		reply:         reply,
	})
	c.statusNote = fmt.Sprintf("Recovering Issue #%d (%s -> %s)...", issueNum, stage.Label(StageError), stage.Label(StagePending))
	c.publishSnapshot()
}

func (c *Controller) startLabelMutation(issueNum int, newState TaskState, newStage StageID, newStageState StageState, reason string, inspectWIP bool, fromVerify bool) {
	rt := c.ensureRuntime(issueNum)
	if rt.mutating {
		return
	}
	canUseKnownLabels := rt.active == nil && !rt.mutating && rt.pendingVerify == nil &&
		c.lastScanSeq > 0 && c.lastScanSeq >= rt.labelMinFreshScanSeq

	stageLabel := newStage.Label(newStageState)
	logLine := fmt.Sprintf("[label] -> task=%q stage=%q", newState.Label(), stageLabel)
	if strings.TrimSpace(reason) != "" {
		logLine = fmt.Sprintf("[label] -> task=%q stage=%q (%s)", newState.Label(), stageLabel, reason)
	}

	mutCtx := c.runCtx
	if mutCtx == nil {
		mutCtx = c.rootCtx
	}
	prHeadRef := ""
	stage := newStage
	latestKnownBlockedReason := ""
	var knownLabels []string
	if c.lastScan != nil {
		for _, t := range c.lastScan.Tasks {
			if t.IssueNumber == issueNum {
				prHeadRef = t.PRHeadRef
				if stage == "" {
					stage = t.Stage
				}
				latestKnownBlockedReason = t.LatestBlockedComment
				if canUseKnownLabels && len(t.Labels) > 0 {
					knownLabels = slices.Clone(t.Labels)
				}
				break
			}
		}
	}
	if latestKnownBlockedReason == "" || c.lastScanSeq < rt.labelMinFreshScanSeq {
		if rt.lastBlockedCommentReason != "" {
			latestKnownBlockedReason = rt.lastBlockedCommentReason
		}
	}

	c.launchLabelMutation(rt, labelMutationParams{
		issueNum:                 issueNum,
		newState:                 newState,
		newStage:                 newStage,
		newStageState:            newStageState,
		commentStage:             stage,
		reason:                   reason,
		latestKnownBlockedReason: latestKnownBlockedReason,
		logLine:                  logLine,
		mutCtx:                   mutCtx,
		prHeadRef:                prHeadRef,
		knownLabels:              knownLabels,
		inspectWIP:               inspectWIP,
		fromVerify:               fromVerify,
	})
}

func (c *Controller) launchLabelMutation(rt *issueRuntime, p labelMutationParams) {
	rt.mutating = true
	rt.mutatingTargetState = p.newState
	rt.mutatingTargetStage = p.newStage
	rt.mutatingTargetStageState = p.newStageState
	rt.labelMinFreshScanSeq = c.scanSeq + 1

	logs := c.ensureLogBuffer(p.issueNum)
	if p.logLine != "" {
		logs.Append(p.logLine)
	}

	cfg := c.cfg
	mutator := c.labelMutator
	inspectWIPFn := c.inspectWIPFn
	commentIssueFn := c.commentIssueFn
	repoRoot := ""
	if cfg != nil {
		repoRoot = cfg.RepoRoot
	}

	go func() {
		if p.cleanup != nil {
			defer p.cleanup()
		}
		var wip *WorktreeWIP
		if p.inspectWIP && inspectWIPFn != nil && p.mutCtx.Err() == nil {
			wipCtx, wipCancel := context.WithTimeout(p.mutCtx, 3*time.Second)
			inspected := inspectWIPFn(wipCtx, repoRoot, p.issueNum, p.prHeadRef)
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

		err := setIssueLabelsWithKnown(p.mutCtx, mutator, cfg, p.issueNum, p.knownLabels, p.newState, p.newStage, p.newStageState)
		if err != nil {
			logs.Append("ERROR: label transition failed: " + err.Error())
		}
		var postedBlockedReason string
		if err == nil && p.newStageState == StageError && strings.TrimSpace(p.reason) != "" && commentIssueFn != nil {
			normReason := normalizeBlockedReason(p.reason)
			if normReason != "" && normalizeBlockedReason(p.latestKnownBlockedReason) != normReason {
				body := FormatBlockedComment(p.commentStage, p.reason, wip)
				if cErr := commentIssueFn(p.mutCtx, cfg, p.issueNum, body); cErr != nil {
					logs.Append("WARN: failed to post error comment: " + cErr.Error())
				} else {
					postedBlockedReason = normReason
				}
			}
		}
		select {
		case c.eventCh <- labelMutationDoneEvent{
			issueNum:            p.issueNum,
			targetSt:            p.newState,
			targetSg:            p.newStage,
			targetStageSt:       p.newStageState,
			err:                 err,
			wip:                 wip,
			fromVerify:          p.fromVerify,
			fromUnblock:         p.fromUnblock,
			reply:               p.reply,
			postedBlockedReason: postedBlockedReason,
		}:
		case <-c.closedCh:
		}
	}()
}

func (c *Controller) handleLabelMutationDone(ev labelMutationDoneEvent) {
	shouldScan := ev.err == nil && (c.state == PipelineOn || (c.state == PipelinePause && ev.fromVerify) || ev.fromUnblock)
	rt, ok := c.runtime[ev.issueNum]
	if ok {
		rt.mutating = false
		rt.mutatingTargetState = ""
		rt.mutatingTargetStage = ""
		rt.mutatingTargetStageState = ""
		rt.labelMinFreshScanSeq = c.scanSeq + 1
		if ev.wip != nil {
			rt.wip = ev.wip
		}
		if ev.err == nil && ev.fromUnblock {
			rt.reworkAttempts = 0
			rt.lastAgentHeadOID = ""
			rt.lastErr = ""
			rt.wip = nil
			c.clearIssueRetry(rt)
		}
		if ev.err == nil && ev.targetStageSt != "" {
			rt.lastObservedStageState = ev.targetStageSt
		}
		if ev.err == nil && ev.postedBlockedReason != "" {
			rt.lastBlockedCommentReason = ev.postedBlockedReason
		}
		if shouldScan && (ev.targetSt != "" || ev.targetSg != "" || ev.targetStageSt != "") {
			rt.postMutMinScanSeq = rt.labelMinFreshScanSeq
			rt.postMutTargetState = ev.targetSt
			rt.postMutTargetStage = ev.targetSg
			rt.postMutTargetStageState = ev.targetStageSt
		} else {
			rt.postMutMinScanSeq = 0
			rt.postMutTargetState = ""
			rt.postMutTargetStage = ""
			rt.postMutTargetStageState = ""
		}
	}
	if ev.err != nil {
		if !errors.Is(ev.err, context.Canceled) && !errors.Is(ev.err, errManualLineOff) {
			c.lastErr = ev.err.Error()
			c.statusNote = fmt.Sprintf("Label update failed for Issue #%d: %v", ev.issueNum, ev.err)
		}
		c.publishSnapshot()
		if ev.reply != nil {
			ev.reply <- ev.err
		}
		return
	}

	if ev.fromUnblock {
		c.lastErr = ""
		c.statusNote = fmt.Sprintf("Recovered Issue #%d -> %s; syncing GitHub...", ev.issueNum, ev.targetSg.Label(StagePending))
	}
	if shouldScan {
		c.requestScan()
	}
	c.publishSnapshot()
	if ev.reply != nil {
		ev.reply <- nil
	}
}

func (c *Controller) handleRetryFired(ev retryFiredEvent) {
	rt, ok := c.runtime[ev.issueNum]
	if !ok || rt.retries == nil || rt.retries.retryID != ev.retryID {
		return
	}
	rt.retries.retryAt = time.Time{}
	rt.retries.timer = nil
	if c.state != PipelineOn {
		return
	}
	c.dispatchEligible()
	c.publishSnapshot()
}

func (c *Controller) stopAllWorkersLocked(logLine string) []chan struct{} {
	var waitChs []chan struct{}
	for _, rt := range c.runtime {
		if rt.active == nil {
			continue
		}
		w := rt.active
		rt.active = nil
		rt.labelMinFreshScanSeq = c.scanSeq + 1
		if w.Cancel != nil {
			w.Cancel()
		}
		if w.Logs != nil && logLine != "" {
			w.Logs.Append(logLine)
		}
		if w.DoneCh != nil {
			waitChs = append(waitChs, w.DoneCh)
		}
	}
	return waitChs
}

func (c *Controller) runningTasks() []RunningTask {
	var out []RunningTask
	for num, rt := range c.runtime {
		if rt.active == nil {
			continue
		}
		out = append(out, RunningTask{
			IssueNumber: num,
			Stage:       rt.active.Stage,
			Scope:       slices.Clone(rt.active.StartTask.Scope),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].IssueNumber < out[j].IssueNumber
	})
	return out
}

func (c *Controller) activeWorkerCount() int {
	n := 0
	for _, rt := range c.runtime {
		if rt.active != nil {
			n++
		}
	}
	return n
}

func (c *Controller) ensureRuntime(issueNum int) *issueRuntime {
	rt, ok := c.runtime[issueNum]
	if !ok {
		rt = &issueRuntime{}
		c.runtime[issueNum] = rt
	}
	return rt
}

func (c *Controller) ensureLogBuffer(issueNum int) *LogBuffer {
	c.logsMu.Lock()
	defer c.logsMu.Unlock()
	buf, ok := c.logsByIssue[issueNum]
	if !ok || buf == nil {
		buf = &LogBuffer{}
		c.logsByIssue[issueNum] = buf
	}
	return buf
}

func (c *Controller) clearIssueRetry(rt *issueRuntime) {
	if rt == nil || rt.retries == nil {
		return
	}
	if rt.retries.timer != nil {
		rt.retries.timer.Stop()
	}
	rt.retries = nil
}

func (c *Controller) stopAllRetryTimers() {
	for _, rt := range c.runtime {
		c.clearIssueRetry(rt)
	}
}

func (c *Controller) resetPollTimer() {
	c.stopPollTimer()
	c.pollTimer = time.NewTimer(c.interval)
	c.pollTickCh = c.pollTimer.C
}

func (c *Controller) stopPollTimer() {
	if c.pollTimer != nil {
		if !c.pollTimer.Stop() {
			select {
			case <-c.pollTimer.C:
			default:
			}
		}
		c.pollTimer = nil
	}
	c.pollTickCh = nil
}

func (c *Controller) effectiveTransientBackoffs() []time.Duration {
	if c.transientBackoffs != nil {
		return c.transientBackoffs
	}
	return defaultTransientBackoffs
}

func (c *Controller) notifyRefreshWaiters(seq uint64, err error) {
	if len(c.refreshWaiters) == 0 {
		return
	}
	remaining := c.refreshWaiters[:0]
	for _, w := range c.refreshWaiters {
		if seq >= w.minSeq {
			w.ch <- err
		} else {
			remaining = append(remaining, w)
		}
	}
	c.refreshWaiters = remaining
}

func (c *Controller) failAllRefreshWaiters(err error) {
	for _, w := range c.refreshWaiters {
		select {
		case w.ch <- err:
		default:
		}
	}
	c.refreshWaiters = nil
}

func (c *Controller) buildPublishedSnapshot() (Snapshot, []ActiveWorkerInfo, map[int]*WorktreeWIP) {
	repoRoot := ""
	targetBranch := ""
	if c.cfg != nil {
		repoRoot = c.cfg.RepoRoot
		targetBranch = c.cfg.PR.TargetBranch
	}

	snap := Snapshot{
		RepoRoot:     repoRoot,
		TargetBranch: targetBranch,
		Pipeline:     c.state,
		Columns:      c.pipeline.Columns(),
		Tasks:        []Task{},
	}
	if c.lastScan != nil {
		snap.RefreshedAt = c.lastScan.RefreshedAt
		if c.lastScan.RepoRoot != "" {
			snap.RepoRoot = c.lastScan.RepoRoot
		}
		if c.lastScan.TargetBranch != "" {
			snap.TargetBranch = c.lastScan.TargetBranch
		}
		snap.Warnings = slices.Clone(c.lastScan.Warnings)
	}

	now := time.Now()
	seenIssues := make(map[int]bool)

	if c.lastScan != nil {
		for _, rawTask := range c.lastScan.Tasks {
			rt := c.runtime[rawTask.IssueNumber]
			if rt != nil && rt.done {
				// Shielded by session Done archival against post-merge list lag.
				continue
			}
			t := cloneTask(rawTask)
			if t.StageState == StageRunning && (rt == nil || rt.active == nil) {
				t.StageState = StagePending
			}
			if rt != nil {
				if rt.active != nil {
					t.StageState = StageRunning
				} else if rt.retries != nil && !rt.retries.retryAt.IsZero() && now.Before(rt.retries.retryAt) {
					t.StageState = StageWaiting
					t.WaitReason = fmt.Sprintf("retry %d/%d scheduled", rt.retries.attempts, len(c.effectiveTransientBackoffs()))
					t.Detail = t.WaitReason
				}
				if targetTaskSt, targetStage, isErrOverlay := c.inFlightErrorTransition(rt); isErrOverlay {
					t.StageState = StageError
					t.WorkKind = WorkNone
					if t.PendingAction != PendingActionError {
						t.PendingAction = PendingActionNone
					}
					if targetTaskSt != "" {
						t.State = targetTaskSt
					}
					if targetStage != "" && targetStage != StageDone {
						t.Stage = targetStage
					}
				}
				if rt.lastErr != "" && t.StageState == StageError && t.BlockReason == "" {
					t.BlockReason = rt.lastErr
					t.Detail = rt.lastErr
				}
				if _, targetStage, targetStageSt, transitioning := c.inFlightNonErrorTransition(rt); transitioning {
					// Suppress stale pre-mutation consistency error badges while a non-error
					// advance/route/sync/unblock transition is in flight or awaiting its fresh scan.
					t.PendingAction = PendingActionNone
					t.PendingStageState = ""
					t.BlockReason = ""
					if targetStage != "" && targetStage != t.Stage {
						t.Detail = fmt.Sprintf("advancing to %s...", targetStage)
						if targetStageSt != "" {
							t.StageState = targetStageSt
						} else if t.StageState == StageError {
							t.StageState = StagePending
						}
					} else if targetStageSt == StagePending {
						if t.StageState == StageError {
							t.Detail = "recovering to pending..."
						}
						t.StageState = StagePending
					} else if targetStageSt == StageWaiting {
						t.StageState = StageWaiting
					}
				}
			}
			seenIssues[t.IssueNumber] = true
			snap.Tasks = append(snap.Tasks, t)
		}
	}

	// Include any active worker whose issue wasn't in the latest scan yet.
	var activeInfo []ActiveWorkerInfo
	wips := make(map[int]*WorktreeWIP)
	var doneTasks []Task
	for num, rt := range c.runtime {
		if rt.wip != nil {
			cp := *rt.wip
			wips[num] = &cp
		}
		if rt.active != nil {
			activeInfo = append(activeInfo, ActiveWorkerInfo{
				IssueNumber: rt.active.StartTask.IssueNumber,
				IssueTitle:  rt.active.StartTask.IssueTitle,
				Stage:       rt.active.Stage,
				WorkKind:    rt.active.WorkKind,
				Agent:       rt.active.Agent,
				StartedAt:   rt.active.StartedAt,
			})
			if !seenIssues[num] && !rt.done {
				t := cloneTask(rt.active.StartTask)
				t.StageState = StageRunning
				seenIssues[num] = true
				snap.Tasks = append(snap.Tasks, t)
			}
		}
		if rt.done {
			doneTasks = append(doneTasks, cloneTask(rt.doneTask))
		}
	}

	sort.Slice(activeInfo, func(i, j int) bool {
		return activeInfo[i].IssueNumber < activeInfo[j].IssueNumber
	})
	sort.Slice(doneTasks, func(i, j int) bool {
		return doneTasks[i].IssueNumber < doneTasks[j].IssueNumber
	})
	snap.Tasks = append(snap.Tasks, doneTasks...)

	sort.SliceStable(snap.Tasks, func(i, j int) bool {
		pi, pj := c.pipeline.TaskPriority(snap.Tasks[i]), c.pipeline.TaskPriority(snap.Tasks[j])
		if pi != pj {
			return pi < pj
		}
		return snap.Tasks[i].IssueNumber < snap.Tasks[j].IssueNumber
	})

	snap.MaxParallel = c.maxParallel
	snap.ActiveCount = len(activeInfo)

	return snap, activeInfo, wips
}

func (c *Controller) inFlightErrorTransition(rt *issueRuntime) (TaskState, StageID, bool) {
	if rt == nil {
		return "", "", false
	}
	if rt.mutating && rt.mutatingTargetStageState == StageError {
		return rt.mutatingTargetState, rt.mutatingTargetStage, true
	}
	if rt.postMutMinScanSeq > 0 && c.lastScanSeq < rt.postMutMinScanSeq && rt.postMutTargetStageState == StageError {
		return rt.postMutTargetState, rt.postMutTargetStage, true
	}
	return "", "", false
}

func (c *Controller) inFlightNonErrorTransition(rt *issueRuntime) (TaskState, StageID, StageState, bool) {
	if rt == nil {
		return "", "", "", false
	}
	if rt.mutating && rt.mutatingTargetStageState != StageError {
		return rt.mutatingTargetState, rt.mutatingTargetStage, rt.mutatingTargetStageState, true
	}
	if rt.postMutMinScanSeq > 0 && c.lastScanSeq < rt.postMutMinScanSeq && rt.postMutTargetStageState != StageError {
		return rt.postMutTargetState, rt.postMutTargetStage, rt.postMutTargetStageState, true
	}
	return "", "", "", false
}

func (c *Controller) publishSnapshot() {
	snap, activeInfo, wips := c.buildPublishedSnapshot()

	c.latestSnapMu.Lock()
	c.latestSnap = cloneSnapshot(snap)
	c.latestNote = c.statusNote
	c.latestErr = c.lastErr
	c.latestActive = activeInfo
	c.latestWIPs = wips
	c.latestSnapMu.Unlock()

	c.subMu.Lock()
	if !c.subClosed {
		for _, ch := range c.subClients {
			frame := cloneSnapshot(snap)
			select {
			case ch <- frame:
			default:
				// Coalesce: drop stale unread frame so slow UI observers always see latest state.
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- frame:
				default:
				}
			}
		}
	}
	c.subMu.Unlock()
}

func (c *Controller) closeAllSubscribers() {
	c.subMu.Lock()
	if !c.subClosed {
		c.subClosed = true
		for id, ch := range c.subClients {
			delete(c.subClients, id)
			close(ch)
		}
	}
	c.subMu.Unlock()
}

func taskProgressSignature(t Task) string {
	// Normalize ready/in-progress so our own pre-dispatch ready->in-progress transition
	// does not invalidate in-flight transient retry tracking.
	stateKey := t.State
	if stateKey == StateReady {
		stateKey = StateInProgress
	}
	return fmt.Sprintf("%s|%s|%s|%d|%s|%d|%t", stateKey, t.Stage, t.WorkKind, t.PRNumber, t.PRHeadOID, t.ReviewRounds, t.PRIsDraft)
}

func cloneTask(t Task) Task {
	t.Labels = slices.Clone(t.Labels)
	t.Scope = slices.Clone(t.Scope)
	t.DependsOn = slices.Clone(t.DependsOn)
	t.UnsatisfiedDeps = slices.Clone(t.UnsatisfiedDeps)
	return t
}

func cloneSnapshot(s Snapshot) Snapshot {
	out := s
	out.Columns = slices.Clone(s.Columns)
	out.Warnings = slices.Clone(s.Warnings)
	if s.Tasks != nil {
		out.Tasks = make([]Task, len(s.Tasks))
		for i := range s.Tasks {
			out.Tasks[i] = cloneTask(s.Tasks[i])
		}
	}
	return out
}

func setIssueLabelsWithKnown(ctx context.Context, mutator LabelMutator, cfg *shared.Config, issueNum int, currentLabels []string, newState TaskState, newStage StageID, newStageState StageState) error {
	if len(currentLabels) > 0 {
		if cm, ok := mutator.(CurrentLabelMutator); ok {
			return cm.SetIssueLabelsWithCurrent(ctx, cfg, issueNum, currentLabels, newState, newStage, newStageState)
		}
	}
	return mutator.SetIssueLabels(ctx, cfg, issueNum, newState, newStage, newStageState)
}

func awaitWorkersShutdown(waitChs []chan struct{}, bound time.Duration) {
	if len(waitChs) == 0 {
		return
	}
	if bound <= 0 {
		bound = DefaultManualGraceDelay
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()

	for _, ch := range waitChs {
		select {
		case <-ch:
		case <-timer.C:
			return
		}
	}
}
