package loop

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	// DefaultAgentLogCapacity is the default per-agent ring-buffer capacity.
	DefaultAgentLogCapacity = 500
	subscriberChannelBuffer = 256
)

var (
	// ErrAgentNotFound is returned when referencing an unknown or dismissed workerID.
	ErrAgentNotFound = errors.New("agent not found")
	// ErrTeamShuttingDown is returned when mutating a Team that is shutting down.
	ErrTeamShuttingDown = errors.New("team is shutting down")
)

// AgentState represents a local Team member's transient runtime state (never persisted to GitHub).
type AgentState string

const (
	AgentStateIdle     AgentState = "idle"
	AgentStateWorking  AgentState = "working"
	AgentStatePaused   AgentState = "paused"
	AgentStateStopping AgentState = "stopping"
	AgentStateError    AgentState = "error"
)

// AgentOverride allows overriding andon.yaml role runtime settings when dynamically adding a member.
type AgentOverride struct {
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Timeout string `json:"timeout,omitempty"`
}

// LogEntry is a single sequenced, ANSI-free log line emitted by a local Team member.
type LogEntry struct {
	Seq       uint64    `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Line      string    `json:"line"`
}

// AgentSnapshot is a pure-data, JSON-serializable snapshot of a single Team member.
type AgentSnapshot struct {
	WorkerID      string     `json:"workerId"`
	Role          string     `json:"role"`
	Agent         string     `json:"agent,omitempty"`
	Model         string     `json:"model,omitempty"`
	Effort        string     `json:"effort,omitempty"`
	Runtime       string     `json:"runtime,omitempty"`
	State         AgentState `json:"state"`
	PausePending  bool       `json:"pausePending,omitempty"`
	IssueNumber   int        `json:"issueNumber,omitempty"`
	IssueTitle    string     `json:"issueTitle,omitempty"`
	LinkedPR      int        `json:"linkedPr,omitempty"`
	WorkDir       string     `json:"workDir,omitempty"`
	StartedAt     *time.Time `json:"startedAt,omitempty"`
	LastUpdatedAt time.Time  `json:"lastUpdatedAt"`
	LastAction    string     `json:"lastAction,omitempty"`
	LastError     string     `json:"lastError,omitempty"`
	LastLogSeq    uint64     `json:"lastLogSeq"`
}

// TeamSnapshot is a pure-data, JSON-serializable snapshot of the entire local Team.
type TeamSnapshot struct {
	RepoRoot     string          `json:"repoRoot"`
	Paused       bool            `json:"paused"`
	PollInterval string          `json:"pollInterval"`
	LastPollAt   *time.Time      `json:"lastPollAt,omitempty"`
	LastPollErr  string          `json:"lastPollErr,omitempty"`
	WorkingCount int             `json:"workingCount"`
	IdleCount    int             `json:"idleCount"`
	PausedCount  int             `json:"pausedCount"`
	ErrorCount   int             `json:"errorCount"`
	Agents       []AgentSnapshot `json:"agents"`
}

// TeamEventKind identifies the category of a Team broadcast event.
type TeamEventKind string

const (
	EventAgentAdded     TeamEventKind = "agent_added"
	EventAgentUpdated   TeamEventKind = "agent_updated"
	EventAgentDismissed TeamEventKind = "agent_dismissed"
	EventAgentLog       TeamEventKind = "agent_log"
	EventPollCompleted  TeamEventKind = "poll_completed"
	EventTeamPaused     TeamEventKind = "team_paused"
	EventTeamResumed    TeamEventKind = "team_resumed"
	EventTeamShutdown   TeamEventKind = "team_shutdown"
)

// TeamEvent is a pure-data event published to Subscribe() listeners (TUI or future Web SSE).
type TeamEvent struct {
	Kind        TeamEventKind  `json:"kind"`
	Timestamp   time.Time      `json:"timestamp"`
	WorkerID    string         `json:"workerId,omitempty"`
	IssueNumber int            `json:"issueNumber,omitempty"`
	Agent       *AgentSnapshot `json:"agent,omitempty"`
	Log         *LogEntry      `json:"log,omitempty"`
	Message     string         `json:"message,omitempty"`
}

// PollReport summarizes the actions taken during a single Team poll cycle.
type PollReport struct {
	Timestamp              time.Time `json:"timestamp"`
	HealedIssues           []int     `json:"healedIssues,omitempty"`
	DispatchedIssues       []int     `json:"dispatchedIssues,omitempty"`
	DeferredScopeConflicts []int     `json:"deferredScopeConflicts,omitempty"`
	PrunedWorktrees        []string  `json:"prunedWorktrees,omitempty"`
}

// TeamOptions configures a single-machine Team dispatcher.
type TeamOptions struct {
	RepoRoot        string
	Config          *shared.Config
	Interval        time.Duration
	StartPaused     bool
	LogCapacity     int
	Invoker         RuntimeInvoker
	PrepareWorktree WorktreePreparer
	PruneWorktrees  WorktreePruner
	Now             func() time.Time
}

type logRingBuffer struct {
	mu      sync.Mutex
	cap     int
	entries []LogEntry
	head    int
	count   int
	lastSeq uint64
}

func newLogRingBuffer(capacity int) *logRingBuffer {
	if capacity <= 0 {
		capacity = DefaultAgentLogCapacity
	}
	return &logRingBuffer{
		cap:     capacity,
		entries: make([]LogEntry, capacity),
	}
}

func (b *logRingBuffer) Append(ts time.Time, rawLine string) LogEntry {
	clean := StripANSI(strings.TrimRight(rawLine, "\r\n"))
	b.mu.Lock()
	b.lastSeq++
	entry := LogEntry{
		Seq:       b.lastSeq,
		Timestamp: ts,
		Line:      clean,
	}
	idx := (b.head + b.count) % b.cap
	if b.count == b.cap {
		b.entries[b.head] = entry
		b.head = (b.head + 1) % b.cap
	} else {
		b.entries[idx] = entry
		b.count++
	}
	b.mu.Unlock()
	return entry
}

func (b *logRingBuffer) After(afterSeq uint64) []LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.count == 0 || afterSeq >= b.lastSeq {
		return []LogEntry{}
	}
	out := make([]LogEntry, 0, b.count)
	for i := 0; i < b.count; i++ {
		entry := b.entries[(b.head+i)%b.cap]
		if entry.Seq > afterSeq {
			out = append(out, entry)
		}
	}
	return out
}

func (b *logRingBuffer) LastSeq() uint64 {
	b.mu.Lock()
	seq := b.lastSeq
	b.mu.Unlock()
	return seq
}

type teamAgent struct {
	workerID      string
	role          string
	order         int
	override      AgentOverride
	effectiveCfg  shared.LoopRoleConfig
	runtime       string
	state         AgentState
	pausePending  bool
	dismissed     bool
	issueNumber   int
	issueTitle    string
	linkedPR      int
	workDir       string
	startedAt     *time.Time
	lastUpdatedAt time.Time
	lastAction    string
	lastError     string
	logs          *logRingBuffer
	cancel        context.CancelFunc
	done          chan struct{}
}

func (a *teamAgent) snapshot() AgentSnapshot {
	var startedCopy *time.Time
	if a.startedAt != nil {
		cp := *a.startedAt
		startedCopy = &cp
	}
	return AgentSnapshot{
		WorkerID:      a.workerID,
		Role:          a.role,
		Agent:         a.effectiveCfg.Agent,
		Model:         a.effectiveCfg.Model,
		Effort:        a.effectiveCfg.Effort,
		Runtime:       a.runtime,
		State:         a.state,
		PausePending:  a.pausePending,
		IssueNumber:   a.issueNumber,
		IssueTitle:    a.issueTitle,
		LinkedPR:      a.linkedPR,
		WorkDir:       a.workDir,
		StartedAt:     startedCopy,
		LastUpdatedAt: a.lastUpdatedAt,
		LastAction:    a.lastAction,
		LastError:     a.lastError,
		LastLogSeq:    a.logs.LastSeq(),
	}
}

// Team coordinates an in-memory roster of role-bound Agents on a single machine against
// GitHub task::* x status::* state with zero persistent local state files.
type Team struct {
	repoRoot        string
	cfg             *shared.Config
	interval        time.Duration
	logCapacity     int
	invoker         RuntimeInvoker
	prepareWorktree WorktreePreparer
	pruneWorktrees  WorktreePruner
	now             func() time.Time

	pollMu sync.Mutex
	mu     sync.Mutex

	paused           bool
	shuttingDown     bool
	lastPollAt       *time.Time
	lastPollErr      string
	nextOrder        int
	nextSeqByRole    map[string]int
	agents           map[string]*teamAgent
	activeIssues     map[int]string
	activeImplScopes map[int][]string

	wakeCh            chan struct{}
	stopCh            chan struct{}
	stopOnce          sync.Once
	shutdownEventOnce sync.Once
	wg                sync.WaitGroup

	subMu  sync.Mutex
	nextID uint64
	subs   map[uint64]chan TeamEvent
}

// NewTeam validates opts and constructs a single-machine Team initialized from cfg.EffectiveLoopCount(role).
func NewTeam(opts TeamOptions) (*Team, error) {
	if opts.Config == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		repoRoot = strings.TrimSpace(opts.Config.RepoRoot)
	}
	cfgCopy := *opts.Config
	if repoRoot != "" {
		cfgCopy.RepoRoot = repoRoot
	}

	interval := opts.Interval
	if interval <= 0 {
		interval = parseDurationOrDefault(cfgCopy.Loops.Default.Interval, shared.DefaultLoopInterval)
	}
	logCap := opts.LogCapacity
	if logCap <= 0 {
		logCap = DefaultAgentLogCapacity
	}
	prepareWT := opts.PrepareWorktree
	if prepareWT == nil {
		prepareWT = PrepareImplementWorktree
	}
	pruneWT := opts.PruneWorktrees
	if pruneWT == nil {
		pruneWT = PruneClosedWorktrees
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	t := &Team{
		repoRoot:         repoRoot,
		cfg:              &cfgCopy,
		interval:         interval,
		logCapacity:      logCap,
		invoker:          opts.Invoker,
		prepareWorktree:  prepareWT,
		pruneWorktrees:   pruneWT,
		now:              nowFn,
		paused:           opts.StartPaused,
		nextSeqByRole:    make(map[string]int, 3),
		agents:           make(map[string]*teamAgent),
		activeIssues:     make(map[int]string),
		activeImplScopes: make(map[int][]string),
		wakeCh:           make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
		subs:             make(map[uint64]chan TeamEvent),
	}

	for _, role := range shared.ManagedSkillRoles {
		count := cfgCopy.EffectiveLoopCount(role)
		for i := 0; i < count; i++ {
			if _, err := t.addAgentLocked(role, AgentOverride{}); err != nil {
				return nil, err
			}
		}
	}
	return t, nil
}

func (t *Team) resolveRoleConfig(role string, override AgentOverride) (shared.LoopRoleConfig, string) {
	eff := t.cfg.EffectiveLoopRole(role)
	if s := strings.TrimSpace(override.Agent); s != "" {
		eff.Agent = s
	}
	if s := strings.TrimSpace(override.Model); s != "" {
		eff.Model = s
	}
	if s := strings.TrimSpace(override.Effort); s != "" {
		eff.Effort = s
	}
	if s := strings.TrimSpace(override.Timeout); s != "" {
		eff.Timeout = s
	}
	runtimeDisplay := ""
	if spec, err := ResolveRuntimeWithOverride(t.cfg, "", role, &eff, nil, nil); err == nil {
		runtimeDisplay = spec.Display()
	}
	return eff, runtimeDisplay
}

func (t *Team) addAgentLocked(role string, override AgentOverride) (AgentSnapshot, error) {
	normRole := strings.ToLower(strings.TrimSpace(role))
	if _, ok := github.TaskForRole(normRole); !ok {
		return AgentSnapshot{}, fmt.Errorf("invalid role %q (expected one of: %s)", role, strings.Join(shared.ManagedSkillRoles, ", "))
	}
	if s := strings.TrimSpace(override.Timeout); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return AgentSnapshot{}, fmt.Errorf("invalid timeout override %q: must be a positive duration", override.Timeout)
		}
	}

	t.nextSeqByRole[normRole]++
	workerID := fmt.Sprintf("%s-%d", normRole, t.nextSeqByRole[normRole])
	t.nextOrder++

	eff, runtimeDisplay := t.resolveRoleConfig(normRole, override)
	state := AgentStateIdle
	if t.paused {
		state = AgentStatePaused
	}
	now := t.now()
	ag := &teamAgent{
		workerID:      workerID,
		role:          normRole,
		order:         t.nextOrder,
		override:      override,
		effectiveCfg:  eff,
		runtime:       runtimeDisplay,
		state:         state,
		lastUpdatedAt: now,
		logs:          newLogRingBuffer(t.logCapacity),
	}
	t.agents[workerID] = ag
	return ag.snapshot(), nil
}

// Subscribe registers a listener receiving pure-data TeamEvents.
// The returned unsubscribe function is idempotent and closes the event channel safely.
func (t *Team) Subscribe() (<-chan TeamEvent, func()) {
	ch := make(chan TeamEvent, subscriberChannelBuffer)
	t.subMu.Lock()
	t.nextID++
	id := t.nextID
	t.subs[id] = ch
	t.subMu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			t.subMu.Lock()
			if existing, ok := t.subs[id]; ok {
				delete(t.subs, id)
				close(existing)
			}
			t.subMu.Unlock()
		})
	}
	return ch, unsubscribe
}

func (t *Team) publish(ev TeamEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = t.now()
	}
	t.subMu.Lock()
	for _, ch := range t.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	t.subMu.Unlock()
}

// Snapshot returns a thread-safe pure-data snapshot of the Team and all members.
func (t *Team) Snapshot() TeamSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()

	list := make([]*teamAgent, 0, len(t.agents))
	for _, ag := range t.agents {
		list = append(list, ag)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].order < list[j].order
	})

	snap := TeamSnapshot{
		RepoRoot:     t.repoRoot,
		Paused:       t.paused,
		PollInterval: t.interval.String(),
		LastPollErr:  t.lastPollErr,
		Agents:       make([]AgentSnapshot, 0, len(list)),
	}
	if t.lastPollAt != nil {
		cp := *t.lastPollAt
		snap.LastPollAt = &cp
	}
	for _, ag := range list {
		as := ag.snapshot()
		snap.Agents = append(snap.Agents, as)
		switch as.State {
		case AgentStateWorking:
			snap.WorkingCount++
		case AgentStateIdle:
			snap.IdleCount++
		case AgentStatePaused:
			snap.PausedCount++
		case AgentStateError:
			snap.ErrorCount++
		}
	}
	return snap
}

// AgentLogs returns all retained sequenced log entries for workerID strictly after afterSeq.
func (t *Team) AgentLogs(workerID string, afterSeq uint64) ([]LogEntry, error) {
	t.mu.Lock()
	ag, ok := t.agents[strings.TrimSpace(workerID)]
	t.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrAgentNotFound, workerID)
	}
	return ag.logs.After(afterSeq), nil
}

// TriggerPoll wakes the Team poll loop immediately without blocking.
func (t *Team) TriggerPoll() {
	select {
	case t.wakeCh <- struct{}{}:
	default:
	}
}

// AddAgent dynamically adds a new role-bound member to the roster and triggers a poll if active.
func (t *Team) AddAgent(role string, override AgentOverride) (AgentSnapshot, error) {
	t.mu.Lock()
	if t.shuttingDown {
		t.mu.Unlock()
		return AgentSnapshot{}, ErrTeamShuttingDown
	}
	snap, err := t.addAgentLocked(role, override)
	paused := t.paused
	t.mu.Unlock()
	if err != nil {
		return AgentSnapshot{}, err
	}

	cp := snap
	t.publish(TeamEvent{
		Kind:      EventAgentAdded,
		Timestamp: t.now(),
		WorkerID:  snap.WorkerID,
		Agent:     &cp,
	})
	if !paused {
		t.TriggerPoll()
	}
	return snap, nil
}

// PauseAgent gracefully pauses a member: idle/error members pause immediately;
// working members finish their current Issue naturally before entering paused state.
func (t *Team) PauseAgent(workerID string) error {
	t.mu.Lock()
	ag, ok := t.agents[strings.TrimSpace(workerID)]
	if !ok || ag.dismissed {
		t.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAgentNotFound, workerID)
	}
	switch ag.state {
	case AgentStateWorking:
		ag.pausePending = true
	case AgentStateIdle, AgentStateError:
		ag.state = AgentStatePaused
		ag.pausePending = false
	case AgentStatePaused:
		ag.pausePending = false
	case AgentStateStopping:
		t.mu.Unlock()
		return nil
	}
	ag.lastUpdatedAt = t.now()
	snap := ag.snapshot()
	t.mu.Unlock()

	t.publish(TeamEvent{
		Kind:      EventAgentUpdated,
		Timestamp: snap.LastUpdatedAt,
		WorkerID:  snap.WorkerID,
		Agent:     &snap,
	})
	return nil
}

// ResumeAgent resumes a paused, pause-pending, or errored member back to active dispatch.
func (t *Team) ResumeAgent(workerID string) error {
	t.mu.Lock()
	if t.shuttingDown {
		t.mu.Unlock()
		return ErrTeamShuttingDown
	}
	ag, ok := t.agents[strings.TrimSpace(workerID)]
	if !ok || ag.dismissed {
		t.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAgentNotFound, workerID)
	}
	ag.pausePending = false
	if ag.state == AgentStatePaused || ag.state == AgentStateError {
		ag.state = AgentStateIdle
		ag.lastError = ""
	}
	// Clear global pause latch so this resumed member can be dispatched while other
	// members retain their individual paused / pausePending states.
	t.paused = false
	ag.lastUpdatedAt = t.now()
	snap := ag.snapshot()
	t.mu.Unlock()

	t.publish(TeamEvent{
		Kind:      EventAgentUpdated,
		Timestamp: snap.LastUpdatedAt,
		WorkerID:  snap.WorkerID,
		Agent:     &snap,
	})
	t.TriggerPoll()
	return nil
}

// DismissAgent immediately cancels the member's subprocess (if running), waits for bounded
// WithoutCancel cleanup reverting status::in-progress -> status::todo (never status::block),
// and removes the member from the local roster.
func (t *Team) DismissAgent(workerID string) error {
	id := strings.TrimSpace(workerID)
	t.mu.Lock()
	ag, ok := t.agents[id]
	if !ok || ag.dismissed {
		t.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAgentNotFound, workerID)
	}
	ag.dismissed = true
	ag.state = AgentStateStopping
	ag.lastUpdatedAt = t.now()
	cancelFn := ag.cancel
	doneCh := ag.done
	snap := ag.snapshot()
	t.mu.Unlock()

	t.publish(TeamEvent{
		Kind:        EventAgentUpdated,
		Timestamp:   snap.LastUpdatedAt,
		WorkerID:    snap.WorkerID,
		IssueNumber: snap.IssueNumber,
		Agent:       &snap,
	})

	if cancelFn != nil {
		cancelFn()
	}
	if doneCh != nil {
		<-doneCh
	}

	t.mu.Lock()
	delete(t.agents, id)
	t.mu.Unlock()

	t.publish(TeamEvent{
		Kind:      EventAgentDismissed,
		Timestamp: t.now(),
		WorkerID:  id,
	})
	return nil
}

// PauseAll gracefully pauses every member without modifying any GitHub Issue state.
func (t *Team) PauseAll() {
	t.mu.Lock()
	t.paused = true
	now := t.now()
	updated := make([]AgentSnapshot, 0, len(t.agents))
	for _, ag := range t.agents {
		if ag.dismissed || ag.state == AgentStateStopping {
			continue
		}
		switch ag.state {
		case AgentStateWorking:
			ag.pausePending = true
		case AgentStateIdle, AgentStateError:
			ag.state = AgentStatePaused
			ag.pausePending = false
		}
		ag.lastUpdatedAt = now
		updated = append(updated, ag.snapshot())
	}
	t.mu.Unlock()

	for i := range updated {
		snap := updated[i]
		t.publish(TeamEvent{
			Kind:      EventAgentUpdated,
			Timestamp: now,
			WorkerID:  snap.WorkerID,
			Agent:     &snap,
		})
	}
	t.publish(TeamEvent{Kind: EventTeamPaused, Timestamp: now})
}

// ResumeAll resumes all paused/errored members and immediately triggers a poll cycle.
func (t *Team) ResumeAll() {
	t.mu.Lock()
	if t.shuttingDown {
		t.mu.Unlock()
		return
	}
	t.paused = false
	now := t.now()
	updated := make([]AgentSnapshot, 0, len(t.agents))
	for _, ag := range t.agents {
		if ag.dismissed || ag.state == AgentStateStopping {
			continue
		}
		ag.pausePending = false
		if ag.state == AgentStatePaused || ag.state == AgentStateError {
			ag.state = AgentStateIdle
			ag.lastError = ""
		}
		ag.lastUpdatedAt = now
		updated = append(updated, ag.snapshot())
	}
	t.mu.Unlock()

	for i := range updated {
		snap := updated[i]
		t.publish(TeamEvent{
			Kind:      EventAgentUpdated,
			Timestamp: now,
			WorkerID:  snap.WorkerID,
			Agent:     &snap,
		})
	}
	t.publish(TeamEvent{Kind: EventTeamResumed, Timestamp: now})
	t.TriggerPoll()
}

// Run executes the Team poll loop (running an immediate startup poll first) until ctx is
// cancelled or Shutdown is called.
func (t *Team) Run(ctx context.Context) error {
	_, _ = t.PollOnce(ctx)

	ticker := time.NewTicker(t.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			cleanCtx, cancel := context.WithTimeout(context.Background(), cleanupTransitionTimeout)
			_ = t.Shutdown(cleanCtx)
			cancel()
			return nil
		case <-t.stopCh:
			return nil
		case <-ticker.C:
			_, _ = t.PollOnce(ctx)
		case <-t.wakeCh:
			_, _ = t.PollOnce(ctx)
		}
	}
}

// Shutdown stops dispatching, cancels all active local subprocesses so each worker reverts
// status::in-progress -> status::todo via bounded WithoutCancel cleanup, and waits up to ctx.
func (t *Team) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	t.mu.Lock()
	t.shuttingDown = true
	t.stopOnce.Do(func() { close(t.stopCh) })
	var cancels []context.CancelFunc
	for _, ag := range t.agents {
		if ag.state == AgentStateWorking {
			ag.state = AgentStateStopping
			ag.lastUpdatedAt = t.now()
		}
		if ag.cancel != nil {
			cancels = append(cancels, ag.cancel)
		}
	}
	t.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()

	var retErr error
	select {
	case <-done:
	case <-ctx.Done():
		retErr = ctx.Err()
	}

	t.shutdownEventOnce.Do(func() {
		t.publish(TeamEvent{
			Kind:      EventTeamShutdown,
			Timestamp: t.now(),
		})
	})
	return retErr
}

// PollOnce runs a single GitHub poll cycle:
//  1. Fetches open Issues and PRs from GitHub.
//  2. Self-heals orphan status::in-progress Issues not owned by any local member -> status::todo.
//  3. Prunes closed / status::done Issue worktrees.
//  4. Dispatches eligible task::<role> + status::todo Issues to idle members while enforcing
//     in-process per-Issue mutex and concurrent implement YAML scope overlap deferral.
func (t *Team) PollOnce(ctx context.Context) (PollReport, error) {
	t.pollMu.Lock()
	defer t.pollMu.Unlock()

	now := t.now()
	report := PollReport{Timestamp: now}

	t.mu.Lock()
	if t.shuttingDown {
		t.mu.Unlock()
		return report, nil
	}
	t.mu.Unlock()

	// Snapshot active local issues BEFORE querying GitHub so issues owned by a worker
	// that finishes, blocks, or closes concurrently while ListOpenIssuesAndPRs is in flight
	// are never mistaken for orphans or re-dispatched from a stale list snapshot.
	preActive := t.snapshotActiveIssueSet()

	issues, prs, err := github.ListOpenIssuesAndPRs(ctx, t.cfg)
	if err != nil {
		t.mu.Lock()
		ts := t.now()
		t.lastPollAt = &ts
		t.lastPollErr = err.Error()
		t.mu.Unlock()
		return report, err
	}

	// 1. Self-heal orphan status::in-progress Issues not owned by any local active member.
	for i := range issues {
		iss := issues[i]
		if strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED") || t.cfg.IsIssueExempt(iss.LabelNames()) {
			continue
		}
		ts := iss.TaskStatusLabels()
		if !ts.Managed || !ts.Valid || ts.Status != github.LabelStatusInProgress {
			continue
		}
		if preActive[iss.Number] {
			continue
		}
		t.mu.Lock()
		_, ownedLocally := t.activeIssues[iss.Number]
		shuttingDown := t.shuttingDown
		t.mu.Unlock()
		if ownedLocally || shuttingDown {
			continue
		}
		// Re-fetch live issue labels before healing so concurrent transitions (e.g. to
		// status::block or task::verify) are never overwritten by a stale list snapshot.
		fresh, fetchErr := github.FetchIssue(ctx, t.cfg, iss.Number)
		if fetchErr != nil || strings.EqualFold(strings.TrimSpace(fresh.State), "CLOSED") {
			continue
		}
		freshTS := fresh.TaskStatusLabels()
		if !freshTS.Managed || !freshTS.Valid || freshTS.Task != ts.Task || freshTS.Status != github.LabelStatusInProgress {
			continue
		}
		if _, healErr := github.TransitionTaskWithCurrent(ctx, t.cfg, iss.Number, fresh.LabelNames(), freshTS.Task, github.LabelStatusTodo); healErr == nil {
			report.HealedIssues = append(report.HealedIssues, iss.Number)
			replaceIssueStatusLabel(&issues[i], github.LabelStatusTodo)
		}
	}

	// 2. Prune worktrees belonging to closed / status::done Issues (excluding active local issues).
	activeCopy := t.snapshotActiveIssueSet()
	for num := range preActive {
		activeCopy[num] = true
	}
	if pruned, pruneErr := t.pruneWorktrees(ctx, t.repoRoot, issues, activeCopy); pruneErr == nil && len(pruned) > 0 {
		report.PrunedWorktrees = pruned
	}

	// 3. Build Issue/PR lookup tables and active scope indexes for implement conflict protection.
	issuesByNum := make(map[int]github.IssueSummary, len(issues))
	githubInProgressImplScopes := make(map[int][]string)
	for _, iss := range issues {
		issuesByNum[iss.Number] = iss
		ts := iss.TaskStatusLabels()
		if ts.Managed && ts.Valid && ts.Task == github.LabelTaskImplement && ts.Status == github.LabelStatusInProgress {
			if scope, ok := IssueScopePaths(iss); ok {
				githubInProgressImplScopes[iss.Number] = scope
			}
		}
	}

	openPRByIssue := make(map[int]*github.PRSummary)
	openPRScopesByIssue := make(map[int][]string)
	for i := range prs {
		pr := prs[i]
		if st := strings.ToUpper(strings.TrimSpace(pr.State)); st != "" && st != "OPEN" {
			continue
		}
		fields, err := shared.ValidateYAMLContract(pr.Body, []string{"issue"}, "PR")
		if err != nil {
			continue
		}
		linkedNum, ok := shared.ExtractLinkedIssueNumber(fields)
		if !ok {
			continue
		}
		if _, exists := openPRByIssue[linkedNum]; !exists {
			cp := pr
			openPRByIssue[linkedNum] = &cp
		}
		if linkedIssue, found := issuesByNum[linkedNum]; found {
			if scope, hasScope := IssueScopePaths(linkedIssue); hasScope {
				openPRScopesByIssue[linkedNum] = scope
			}
		}
	}

	// 4. Dispatch eligible candidates per role.
	for _, role := range shared.ManagedSkillRoles {
		targetTask, _ := github.TaskForRole(role)
		candidates := SelectTaskCandidates(t.cfg, issues, targetTask)
		for _, cand := range candidates {
			var (
				ag           *teamAgent
				workerCtx    context.Context
				workerCancel context.CancelFunc
				doneCh       chan struct{}
				linkedPR     = openPRByIssue[cand.Number]
				agSnap       AgentSnapshot
			)

			t.mu.Lock()
			if t.shuttingDown || t.paused {
				t.mu.Unlock()
				break
			}
			if preActive[cand.Number] {
				t.mu.Unlock()
				continue
			}
			if _, busy := t.activeIssues[cand.Number]; busy {
				t.mu.Unlock()
				continue
			}
			ag = t.pickIdleAgentLocked(role)
			if ag == nil {
				t.mu.Unlock()
				break
			}

			var candScope []string
			var hasCandScope bool
			if role == github.RoleImplement {
				candScope, hasCandScope = IssueScopePaths(cand)
				if hasCandScope && t.hasImplementScopeConflictLocked(cand.Number, candScope, githubInProgressImplScopes, openPRScopesByIssue) {
					report.DeferredScopeConflicts = append(report.DeferredScopeConflicts, cand.Number)
					t.mu.Unlock()
					continue
				}
			}

			// Reserve agent and Issue atomically under t.mu and increment wg before network I/O.
			ts := t.now()
			workerCtx, workerCancel = context.WithCancel(context.Background())
			doneCh = make(chan struct{})
			ag.state = AgentStateWorking
			ag.issueNumber = cand.Number
			ag.issueTitle = StripANSI(strings.TrimSpace(cand.Title))
			if linkedPR != nil {
				ag.linkedPR = linkedPR.Number
			} else {
				ag.linkedPR = 0
			}
			ag.workDir = t.repoRoot
			ag.startedAt = &ts
			ag.lastUpdatedAt = ts
			ag.lastError = ""
			ag.cancel = workerCancel
			ag.done = doneCh
			t.activeIssues[cand.Number] = ag.workerID
			if role == github.RoleImplement && hasCandScope {
				t.activeImplScopes[cand.Number] = candScope
			}
			t.wg.Add(1)
			agSnap = ag.snapshot()
			t.mu.Unlock()

			t.publish(TeamEvent{
				Kind:        EventAgentUpdated,
				Timestamp:   ts,
				WorkerID:    agSnap.WorkerID,
				IssueNumber: cand.Number,
				Agent:       &agSnap,
			})

			// Mark status::in-progress on GitHub outside mutex.
			_, claimErr := github.TransitionTaskWithCurrent(workerCtx, t.cfg, cand.Number, cand.LabelNames(), targetTask, github.LabelStatusInProgress)
			if claimErr != nil {
				if workerCtx.Err() != nil {
					_ = revertInProgressToTodo(workerCtx, t.cfg, cand.Number, targetTask)
				}
				t.abortReservedAgent(ag, cand.Number, workerCancel, doneCh, claimErr)
				continue
			}

			t.mu.Lock()
			aborted := t.shuttingDown || ag.dismissed
			t.mu.Unlock()
			if aborted {
				_ = revertInProgressToTodo(workerCtx, t.cfg, cand.Number, targetTask)
				t.abortReservedAgent(ag, cand.Number, workerCancel, doneCh, nil)
				continue
			}

			report.DispatchedIssues = append(report.DispatchedIssues, cand.Number)
			go t.runAgentTask(ag, workerCtx, workerCancel, doneCh, cand, linkedPR)
		}
	}

	ts := t.now()
	t.mu.Lock()
	t.lastPollAt = &ts
	t.lastPollErr = ""
	t.mu.Unlock()

	t.publish(TeamEvent{
		Kind:      EventPollCompleted,
		Timestamp: ts,
	})
	return report, nil
}

func (t *Team) snapshotActiveIssueSet() map[int]bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[int]bool, len(t.activeIssues))
	for num := range t.activeIssues {
		out[num] = true
	}
	return out
}

func (t *Team) pickIdleAgentLocked(role string) *teamAgent {
	var best *teamAgent
	for _, ag := range t.agents {
		if ag.role != role || ag.dismissed || ag.pausePending || ag.state != AgentStateIdle {
			continue
		}
		if best == nil || ag.order < best.order {
			best = ag
		}
	}
	return best
}

func (t *Team) hasImplementScopeConflictLocked(candNum int, candScope []string, ghInProgress, openPRScopes map[int][]string) bool {
	for otherNum, otherScope := range t.activeImplScopes {
		if otherNum == candNum {
			continue
		}
		if ScopesOverlap(candScope, otherScope) {
			return true
		}
	}
	for otherNum, otherScope := range ghInProgress {
		if otherNum == candNum {
			continue
		}
		if ScopesOverlap(candScope, otherScope) {
			return true
		}
	}
	for otherNum, otherScope := range openPRScopes {
		if otherNum == candNum {
			continue
		}
		if ScopesOverlap(candScope, otherScope) {
			return true
		}
	}
	return false
}

func (t *Team) abortReservedAgent(ag *teamAgent, issueNum int, cancel context.CancelFunc, doneCh chan struct{}, err error) {
	cancel()
	now := t.now()

	t.mu.Lock()
	delete(t.activeIssues, issueNum)
	delete(t.activeImplScopes, issueNum)
	ag.issueNumber = 0
	ag.issueTitle = ""
	ag.linkedPR = 0
	ag.startedAt = nil
	ag.cancel = nil
	ag.done = nil
	ag.lastUpdatedAt = now
	if !ag.dismissed && !t.shuttingDown {
		switch {
		case ag.pausePending || t.paused:
			ag.state = AgentStatePaused
			ag.pausePending = false
		case err != nil:
			ag.state = AgentStateError
			ag.lastError = StripANSI(err.Error())
		default:
			ag.state = AgentStateIdle
		}
	}
	snap := ag.snapshot()
	dismissed := ag.dismissed
	t.mu.Unlock()

	close(doneCh)
	t.wg.Done()

	if !dismissed {
		t.publish(TeamEvent{
			Kind:      EventAgentUpdated,
			Timestamp: now,
			WorkerID:  snap.WorkerID,
			Agent:     &snap,
		})
	}
}

func (t *Team) runAgentTask(ag *teamAgent, workerCtx context.Context, workerCancel context.CancelFunc, doneCh chan struct{}, issue github.IssueSummary, linkedPR *github.PRSummary) {
	defer t.wg.Done()
	defer close(doneCh)
	defer workerCancel()

	logSink := func(line string) {
		entry := ag.logs.Append(t.now(), line)
		cp := entry
		t.publish(TeamEvent{
			Kind:        EventAgentLog,
			Timestamp:   entry.Timestamp,
			WorkerID:    ag.workerID,
			IssueNumber: issue.Number,
			Log:         &cp,
		})
	}

	t.mu.Lock()
	overrideCopy := ag.effectiveCfg
	t.mu.Unlock()

	runner, err := NewRunner(Options{
		RepoRoot:        t.repoRoot,
		Config:          t.cfg,
		Role:            ag.role,
		WorkerID:        ag.workerID,
		RoleOverride:    &overrideCopy,
		LogSink:         logSink,
		OnPrepared: func(workDir, runtimeDisplay string) {
			now := t.now()
			t.mu.Lock()
			ag.workDir = workDir
			if runtimeDisplay != "" {
				ag.runtime = runtimeDisplay
			}
			ag.lastUpdatedAt = now
			snap := ag.snapshot()
			dismissed := ag.dismissed
			t.mu.Unlock()
			if !dismissed {
				t.publish(TeamEvent{
					Kind:        EventAgentUpdated,
					Timestamp:   now,
					WorkerID:    snap.WorkerID,
					IssueNumber: issue.Number,
					Agent:       &snap,
				})
			}
		},
		Invoker:         t.invoker,
		PrepareWorktree: t.prepareWorktree,
		Now:             t.now,
	})

	var runRes RunResult
	if err == nil {
		runRes, err = runner.ExecuteIssue(workerCtx, issue, linkedPR, true)
	} else {
		if targetTask, ok := github.TaskForRole(ag.role); ok {
			_ = revertInProgressToTodo(workerCtx, t.cfg, issue.Number, targetTask)
		}
	}

	now := t.now()
	t.mu.Lock()
	delete(t.activeIssues, issue.Number)
	delete(t.activeImplScopes, issue.Number)
	ag.issueNumber = 0
	ag.issueTitle = ""
	ag.linkedPR = 0
	ag.startedAt = nil
	ag.cancel = nil
	ag.done = nil
	ag.lastUpdatedAt = now
	if runRes.WorkDir != "" {
		ag.workDir = runRes.WorkDir
	}
	if runRes.Runtime != "" {
		ag.runtime = runRes.Runtime
	}
	ag.lastAction = runRes.Action

	dismissed := ag.dismissed
	if !dismissed && !t.shuttingDown {
		switch {
		case ag.pausePending || t.paused:
			ag.state = AgentStatePaused
			ag.pausePending = false
			if err != nil && !errors.Is(err, context.Canceled) {
				ag.lastError = StripANSI(err.Error())
			}
		case err != nil && !errors.Is(err, context.Canceled):
			ag.state = AgentStateError
			ag.lastError = StripANSI(err.Error())
		default:
			ag.state = AgentStateIdle
			if runRes.Action == "blocked" {
				ag.lastError = StripANSI(runRes.Reason)
			} else {
				ag.lastError = ""
			}
		}
	}
	snap := ag.snapshot()
	t.mu.Unlock()

	if !dismissed {
		t.publish(TeamEvent{
			Kind:      EventAgentUpdated,
			Timestamp: now,
			WorkerID:  snap.WorkerID,
			Agent:     &snap,
		})
	}
}

func replaceIssueStatusLabel(iss *github.IssueSummary, newStatus string) {
	if iss == nil {
		return
	}
	updated := false
	for i := range iss.Labels {
		if github.HasStatusPrefix(iss.Labels[i].Name) {
			iss.Labels[i].Name = newStatus
			updated = true
		}
	}
	if !updated {
		iss.Labels = append(iss.Labels, struct {
			Name string `json:"name"`
		}{Name: newStatus})
	}
}

// IssueScopePaths extracts normalized YAML `scope` paths from an Issue's top contract block.
func IssueScopePaths(issue github.IssueSummary) ([]string, bool) {
	fields, err := shared.ValidateYAMLContract(issue.Body, []string{"scope"}, "Issue")
	if err != nil {
		return nil, false
	}
	scope := github.ExtractIssueScope(fields)
	return scope, len(scope) > 0
}

// ScopesOverlap reports whether any normalized scope path in scopeA overlaps with any path in scopeB.
func ScopesOverlap(scopeA, scopeB []string) bool {
	if len(scopeA) == 0 || len(scopeB) == 0 {
		return false
	}
	for _, rawA := range scopeA {
		a := github.NormalizeScopePath(rawA)
		if a == "" {
			continue
		}
		for _, rawB := range scopeB {
			b := github.NormalizeScopePath(rawB)
			if b == "" {
				continue
			}
			if scopeEntriesOverlap(a, b) {
				return true
			}
		}
	}
	return false
}

func hasGlobMeta(p string) bool {
	return strings.ContainsAny(p, "*?[")
}

func staticDirPrefix(pattern string) string {
	idx := strings.IndexAny(pattern, "*?[")
	if idx < 0 {
		return pattern
	}
	prefix := pattern[:idx]
	if slash := strings.LastIndexByte(prefix, '/'); slash >= 0 {
		dir := path.Clean(prefix[:slash])
		if dir == "" || dir == "/" {
			return "."
		}
		return dir
	}
	return "."
}

func globMatchesPathOrPrefix(pattern, concrete string) bool {
	if matched, err := path.Match(pattern, concrete); err == nil && matched {
		return true
	}
	cur := concrete
	for {
		dir := path.Dir(cur)
		if dir == "." || dir == "/" || dir == cur {
			break
		}
		if matched, err := path.Match(pattern, dir); err == nil && matched {
			return true
		}
		cur = dir
	}
	dirPat := staticDirPrefix(pattern)
	if dirPat != "." && (concrete == dirPat || strings.HasPrefix(dirPat, concrete+"/")) {
		return true
	}
	return false
}

func scopeEntriesOverlap(a, b string) bool {
	if a == "." || b == "." || a == b {
		return true
	}
	aGlob, bGlob := hasGlobMeta(a), hasGlobMeta(b)
	switch {
	case !aGlob && !bGlob:
		return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
	case aGlob && !bGlob:
		return globMatchesPathOrPrefix(a, b)
	case !aGlob && bGlob:
		return globMatchesPathOrPrefix(b, a)
	default:
		dirA, dirB := staticDirPrefix(a), staticDirPrefix(b)
		if dirA == "." || dirB == "." || dirA == dirB {
			return true
		}
		return strings.HasPrefix(dirA, dirB+"/") || strings.HasPrefix(dirB, dirA+"/")
	}
}
