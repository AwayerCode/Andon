package menubar

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/AwayerCode/Andon/source/pipeline"
)

// Role describes whether the current `andon auto` process owns the menu bar UI
// (RoleHost) or forwards state to an existing Host over the ephemeral Unix socket (RoleClient).
type Role string

const (
	RoleHost   Role = "host"
	RoleClient Role = "client"
)

// Driver abstracts the platform menu bar UI (AppKit on darwin, nil on other OSes).
type Driver interface {
	Run(ctx context.Context) error
	Update(spec MenuSpec)
	SetOnClick(fn func(targetID string, action Action))
	Stop()
}

// DefaultSocketPath returns the ephemeral per-user Unix domain socket path in os.TempDir().
func DefaultSocketPath() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("andon-menubar-%d.sock", os.Getuid()))
}

// Options configures the peer menubar observer attached to a pipeline.Controller.
type Options struct {
	Enabled       bool
	SocketPath    string
	DevBranch     string
	DriverFactory func() Driver
}

// Run attaches a peer menubar observer to ctrl and executes the AppKit status bar loop
// on the calling goroutine (OS Thread 0 on darwin) while runForeground (typically ui/tui)
// executes on a child goroutine.
//
// When opts.Enabled is false or the current platform provides no menubar driver (non-darwin
// builds with CGO_ENABLED=0), Run executes runForeground directly without starting IPC or AppKit.
func Run(ctx context.Context, ctrl *pipeline.Controller, opts Options, runForeground func(context.Context) error) error {
	if ctx == nil {
		ctx = context.Background()
	}

	makeDriver := opts.DriverFactory
	if makeDriver == nil {
		makeDriver = newPlatformDriver
	}

	var firstDriver Driver
	if opts.Enabled {
		firstDriver = makeDriver()
	}
	if firstDriver == nil {
		if runForeground == nil {
			<-ctx.Done()
			return ctx.Err()
		}
		return runForeground(ctx)
	}

	peerCtx, cancelPeer := context.WithCancel(ctx)
	defer cancelPeer()

	var (
		driverMu sync.RWMutex
		curDrv   = firstDriver
	)

	fgStopped := make(chan struct{})
	fgErrCh := make(chan error, 1)
	promoteCh := make(chan struct{}, 1)
	demoteCh := make(chan struct{}, 1)

	var tracker runningTracker
	projectFrom := func(snap pipeline.Snapshot) ProjectState {
		now := time.Now()
		var statusNote, lastErr string
		if ctrl != nil {
			statusNote = ctrl.StatusNote()
			lastErr = ctrl.LastErr()
		}
		return ProjectSnapshot(snap, ProjectMeta{
			DevBranch:  opts.DevBranch,
			StatusNote: statusNote,
			LastErr:    lastErr,
			StartedAt:  tracker.sync(snap, now),
			Now:        now,
		})
	}

	var (
		snapCh  <-chan pipeline.Snapshot
		unsub   = func() {}
		initial ProjectState
	)
	if ctrl != nil {
		snapCh, unsub = ctrl.Subscribe()
		initial = projectFrom(ctrl.Snapshot())
	} else {
		initial = ProjectSnapshot(pipeline.Snapshot{Pipeline: pipeline.PipelineOff}, ProjectMeta{
			DevBranch: opts.DevBranch,
			Now:       time.Now(),
		})
	}
	defer unsub()

	var actionWG sync.WaitGroup
	peer := NewPeer(PeerConfig{
		SocketPath: opts.SocketPath,
		Initial:    initial,
		OnAction: func(action Action) {
			if ctrl == nil {
				return
			}
			select {
			case <-fgStopped:
				return
			case <-peerCtx.Done():
				return
			default:
			}
			actionWG.Add(1)
			go func() {
				defer actionWG.Done()
				dispatchControllerAction(peerCtx, ctrl, action)
			}()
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
		OnUpdate: func(agg Aggregate) {
			driverMu.RLock()
			drv := curDrv
			driverMu.RUnlock()
			if drv != nil {
				drv.Update(BuildMenuSpec(agg, time.Now()))
			}
		},
	})

	subDone := make(chan struct{})
	if snapCh != nil {
		go func(last ProjectState) {
			defer close(subDone)
			for {
				select {
				case <-peerCtx.Done():
					return
				case <-fgStopped:
					return
				case snap, ok := <-snapCh:
					if !ok {
						return
					}
					st := projectFrom(snap)
					if projectStateEqual(st, last) {
						continue
					}
					last = st
					peer.PublishLocalState(st)
				}
			}
		}(initial)
	} else {
		close(subDone)
	}

	go func() {
		var err error
		if runForeground != nil {
			err = runForeground(ctx)
		} else {
			<-ctx.Done()
		}
		close(fgStopped)
		fgErrCh <- err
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
		<-subDone
		actionWG.Wait()
	}()

	usedFirst := false
	for {
		select {
		case <-fgStopped:
			return <-fgErrCh
		case <-promoteCh:
			var drv Driver
			if !usedFirst {
				usedFirst = true
				drv = firstDriver
			} else {
				drv = makeDriver()
			}
			if drv == nil {
				cancelPeer()
				peer.Close()
				return <-fgErrCh
			}
			drv.SetOnClick(func(targetID string, action Action) {
				peer.DispatchAction(targetID, action)
			})
			driverMu.Lock()
			curDrv = drv
			driverMu.Unlock()

			drv.Update(BuildMenuSpec(peer.CurrentAggregate(), time.Now()))

			hostStop := make(chan struct{})
			go func(activeDrv Driver) {
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-hostStop:
						return
					case <-fgStopped:
						activeDrv.Stop()
						return
					case <-demoteCh:
						activeDrv.Stop()
						return
					case now := <-ticker.C:
						if peer.HasActiveWorkers() {
							activeDrv.Update(BuildMenuSpec(peer.CurrentAggregate(), now))
						}
					}
				}
			}(drv)

			runErr := drv.Run(peerCtx)
			close(hostStop)
			if runErr != nil {
				cancelPeer()
				peer.Close()
				return <-fgErrCh
			}
			select {
			case <-fgStopped:
				return <-fgErrCh
			default:
			}
		}
	}
}

func dispatchControllerAction(ctx context.Context, ctrl *pipeline.Controller, action Action) {
	switch action {
	case ActionOn:
		_ = ctrl.SetPipelineState(ctx, pipeline.PipelineOn)
	case ActionPause:
		_ = ctrl.SetPipelineState(ctx, pipeline.PipelinePause)
	case ActionOff:
		_ = ctrl.SetPipelineState(ctx, pipeline.PipelineOff)
	case ActionRefresh:
		_ = ctrl.Refresh(ctx)
	}
}

type runningTrackKey struct {
	stage    pipeline.StageID
	workKind pipeline.WorkKind
}

type runningTrackEntry struct {
	key       runningTrackKey
	startedAt time.Time
}

// runningTracker records local observation timestamps when tasks transition into
// SchedulerRunning in immutable Snapshots, avoiding any calls to TaskLogs or ActiveWorkers.
type runningTracker struct {
	entries map[int]runningTrackEntry
}

func (rt *runningTracker) sync(snap pipeline.Snapshot, now time.Time) map[int]time.Time {
	if rt.entries == nil {
		rt.entries = make(map[int]runningTrackEntry)
	}
	cols := snapshotColumns(snap)
	activeSet := make(map[int]bool)
	started := make(map[int]time.Time)
	for _, t := range snap.Tasks {
		if t.SchedulerStatus != pipeline.SchedulerRunning {
			continue
		}
		activeSet[t.IssueNumber] = true
		k := runningTrackKey{stage: resolveSnapshotStage(cols, t.Stage), workKind: t.WorkKind}
		if cur, ok := rt.entries[t.IssueNumber]; ok && cur.key == k {
			started[t.IssueNumber] = cur.startedAt
		} else {
			rt.entries[t.IssueNumber] = runningTrackEntry{key: k, startedAt: now}
			started[t.IssueNumber] = now
		}
	}
	for num := range rt.entries {
		if !activeSet[num] {
			delete(rt.entries, num)
		}
	}
	return started
}

type ipcMessage struct {
	Type   string        `json:"type"`
	State  *ProjectState `json:"state,omitempty"`
	Action Action        `json:"action,omitempty"`
}

type ipcClientConn struct {
	conn      net.Conn
	writeMu   sync.Mutex
	projectID string
}

func (c *ipcClientConn) writeFrame(msg ipcMessage) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeFrameLocked(msg)
}

func (c *ipcClientConn) writeFrameLocked(msg ipcMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err = c.conn.Write(data)
	return err
}

// PeerConfig configures multi-project menu bar IPC election, aggregation, and failover.
type PeerConfig struct {
	SocketPath string
	Initial    ProjectState
	OnAction   func(Action)
	OnPromote  func()
	OnDemote   func()
	OnUpdate   func(Aggregate)
}

// Peer coordinates atomic Host/Client election, multi-project state aggregation,
// command routing, and automatic Client-to-Host failover over an ephemeral Unix socket.
type Peer struct {
	cfg PeerConfig

	mu               sync.Mutex
	closed           bool
	stopCh           chan struct{}
	stopOnce         sync.Once
	role             Role
	local            ProjectState
	projects         map[string]ProjectState
	listener         net.Listener
	listenerInfo     os.FileInfo
	clients          map[*ipcClientConn]struct{}
	clientsByProject map[string]*ipcClientConn
	clientConn       *ipcClientConn

	wg sync.WaitGroup
}

// NewPeer creates a Peer ready to run Host/Client election.
func NewPeer(cfg PeerConfig) *Peer {
	if cfg.SocketPath == "" {
		cfg.SocketPath = DefaultSocketPath()
	}
	return &Peer{
		cfg:    cfg,
		stopCh: make(chan struct{}),
		local:  cloneProjectState(cfg.Initial),
	}
}

// Role returns the peer's current elected role (RoleHost, RoleClient, or empty while electing).
func (p *Peer) Role() Role {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.role
}

// CurrentAggregate returns the latest aggregated snapshot when acting as Host.
func (p *Peer) CurrentAggregate() Aggregate {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.projects) == 0 {
		if p.local.ProjectID == "" {
			return Aggregate{}
		}
		return AggregateProjects(map[string]ProjectState{
			p.local.ProjectID: p.local,
		})
	}
	return AggregateProjects(p.projects)
}

// HasActiveWorkers reports whether any aggregated project currently has running workers.
func (p *Peer) HasActiveWorkers() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, proj := range p.projects {
		if len(proj.Active) > 0 {
			return true
		}
	}
	return false
}

// Run executes the election, serving, and failover loop until ctx is cancelled or Close is called.
func (p *Peer) Run(ctx context.Context) {
	defer p.wg.Wait()
	for {
		if p.isStopping(ctx) {
			return
		}
		role, ln, lnInfo, conn, err := p.elect(ctx)
		if err != nil {
			if !p.sleep(ctx, 50*time.Millisecond) {
				return
			}
			continue
		}
		if role == RoleHost {
			p.serveHost(ctx, ln, lnInfo)
			if p.isStopping(ctx) {
				return
			}
			// Rare self-heal if another racer replaced the stale socket before verification.
			if p.cfg.OnDemote != nil {
				p.cfg.OnDemote()
			}
			if !p.sleep(ctx, 25*time.Millisecond) {
				return
			}
		} else {
			p.serveClient(ctx, conn)
			if p.isStopping(ctx) {
				return
			}
			// Jittered 50-150ms failover backoff so surviving clients elect one Host cleanly.
			jitter := time.Duration(50+rand.IntN(101)) * time.Millisecond
			if !p.sleep(ctx, jitter) {
				return
			}
		}
	}
}

// Close initiates non-blocking shutdown of active listeners and connections.
func (p *Peer) Close() {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	p.mu.Lock()
	p.closed = true
	ln := p.listener
	cc := p.clientConn
	clients := make([]*ipcClientConn, 0, len(p.clients))
	for c := range p.clients {
		clients = append(clients, c)
	}
	p.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if cc != nil {
		_ = cc.conn.Close()
	}
	for _, c := range clients {
		_ = c.conn.Close()
	}
}

// PublishLocalState records the latest local projected state and either updates the Host
// menu bar immediately or sends a JSON state frame to the Host.
func (p *Peer) PublishLocalState(st ProjectState) {
	cloned := cloneProjectState(st)
	p.mu.Lock()
	p.local = cloned
	role := p.role
	cc := p.clientConn
	if role == RoleHost && cloned.ProjectID != "" {
		if p.projects == nil {
			p.projects = make(map[string]ProjectState)
		}
		p.projects[cloned.ProjectID] = cloned
	}
	p.mu.Unlock()

	if role == RoleHost {
		p.notifyUpdate()
		return
	}
	if role == RoleClient && cc != nil {
		_ = cc.writeFrame(ipcMessage{Type: "state", State: &cloned})
	}
}

// DispatchAction routes a menu bar action from the Host to the local Controller, a specific
// connected Client (when targetID matches), or all projects (when targetID is "" or "all").
func (p *Peer) DispatchAction(targetID string, action Action) {
	if action == "" {
		return
	}
	p.mu.Lock()
	if p.role != RoleHost {
		p.mu.Unlock()
		return
	}
	localID := p.local.ProjectID
	var targets []*ipcClientConn
	sendLocal := false
	if targetID == "" || targetID == "all" {
		sendLocal = true
		for c := range p.clients {
			targets = append(targets, c)
		}
	} else if targetID == localID {
		sendLocal = true
	} else if c, ok := p.clientsByProject[targetID]; ok {
		targets = append(targets, c)
	}
	p.mu.Unlock()

	if sendLocal && p.cfg.OnAction != nil {
		p.cfg.OnAction(action)
	}
	for _, c := range targets {
		_ = c.writeFrame(ipcMessage{Type: "cmd", Action: action})
	}
}

func (p *Peer) isStopping(ctx context.Context) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	select {
	case <-p.stopCh:
		return true
	default:
	}
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	return closed
}

func (p *Peer) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return !p.isStopping(ctx)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	select {
	case <-p.stopCh:
		return false
	case <-ctxDone:
		return false
	case <-t.C:
		return true
	}
}

func (p *Peer) elect(ctx context.Context) (Role, net.Listener, os.FileInfo, net.Conn, error) {
	dialer := &net.Dialer{Timeout: 300 * time.Millisecond}

	for attempt := 0; attempt < 8; attempt++ {
		if p.isStopping(ctx) {
			return "", nil, nil, nil, context.Canceled
		}

		conn, dialErr := dialer.DialContext(ctx, "unix", p.cfg.SocketPath)
		if dialErr == nil {
			return RoleClient, nil, nil, conn, nil
		}

		removedStale := false
		if fi, statErr := os.Stat(p.cfg.SocketPath); statErr == nil && (fi.Mode()&os.ModeSocket) != 0 && isSocketDeadErr(dialErr) {
			// Jitter and re-probe before unlinking a dead socket so concurrent startups do not
			// unlink a socket just bound by another winner.
			if !p.sleep(ctx, time.Duration(10+rand.IntN(26))*time.Millisecond) {
				return "", nil, nil, nil, context.Canceled
			}
			conn2, dialErr2 := dialer.DialContext(ctx, "unix", p.cfg.SocketPath)
			if dialErr2 == nil {
				return RoleClient, nil, nil, conn2, nil
			}
			if fi2, statErr2 := os.Stat(p.cfg.SocketPath); statErr2 == nil && os.SameFile(fi, fi2) && isSocketDeadErr(dialErr2) {
				if err := os.Remove(p.cfg.SocketPath); err == nil {
					removedStale = true
				}
			}
		}

		ln, listenErr := net.Listen("unix", p.cfg.SocketPath)
		if listenErr != nil {
			if !p.sleep(ctx, 15*time.Millisecond) {
				return "", nil, nil, nil, context.Canceled
			}
			continue
		}
		// Disable Go's default path-based unlink on Close() so removeSocketIfSameFile
		// (inode-verified) is the sole unlinker and closing a superseded listener
		// never deletes a winning Host's live socket.
		if ul, ok := ln.(*net.UnixListener); ok {
			ul.SetUnlinkOnClose(false)
		}

		lnInfo, statErr := os.Stat(p.cfg.SocketPath)
		if statErr != nil {
			_ = ln.Close()
			if !os.IsNotExist(statErr) {
				if fi, err2 := os.Stat(p.cfg.SocketPath); err2 == nil && (fi.Mode()&os.ModeSocket) != 0 {
					if conn, dErr := dialer.DialContext(ctx, "unix", p.cfg.SocketPath); dErr == nil {
						return RoleClient, nil, nil, conn, nil
					} else if isSocketDeadErr(dErr) {
						removeSocketIfSameFile(p.cfg.SocketPath, fi)
					}
				}
			}
			continue
		}
		if removedStale {
			if !p.sleep(ctx, 25*time.Millisecond) {
				_ = ln.Close()
				removeSocketIfSameFile(p.cfg.SocketPath, lnInfo)
				return "", nil, nil, nil, context.Canceled
			}
			if curInfo, err := os.Stat(p.cfg.SocketPath); err != nil || !os.SameFile(lnInfo, curInfo) {
				_ = ln.Close()
				continue
			}
		}
		return RoleHost, ln, lnInfo, nil, nil
	}
	return "", nil, nil, nil, fmt.Errorf("menubar election exceeded retries for %s", p.cfg.SocketPath)
}

func (p *Peer) serveHost(ctx context.Context, ln net.Listener, lnInfo os.FileInfo) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = ln.Close()
		removeSocketIfSameFile(p.cfg.SocketPath, lnInfo)
		return
	}
	p.role = RoleHost
	p.listener = ln
	p.listenerInfo = lnInfo
	p.clients = make(map[*ipcClientConn]struct{})
	p.clientsByProject = make(map[string]*ipcClientConn)
	p.projects = make(map[string]ProjectState)
	if p.local.ProjectID != "" {
		p.projects[p.local.ProjectID] = p.local
	}
	p.mu.Unlock()

	p.notifyUpdate()
	if p.cfg.OnPromote != nil {
		p.cfg.OnPromote()
	}

	watchDone := make(chan struct{})
	go func() {
		var ctxDone <-chan struct{}
		if ctx != nil {
			ctxDone = ctx.Done()
		}
		select {
		case <-ctxDone:
			_ = ln.Close()
		case <-p.stopCh:
			_ = ln.Close()
		case <-watchDone:
		}
	}()

	defer func() {
		close(watchDone)
		p.mu.Lock()
		p.role = ""
		if p.listener == ln {
			p.listener = nil
			p.listenerInfo = nil
		}
		for c := range p.clients {
			_ = c.conn.Close()
		}
		p.clients = nil
		p.clientsByProject = nil
		p.mu.Unlock()
		_ = ln.Close()
		removeSocketIfSameFile(p.cfg.SocketPath, lnInfo)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		cc := &ipcClientConn{conn: conn}
		p.mu.Lock()
		if p.closed || p.role != RoleHost {
			p.mu.Unlock()
			_ = conn.Close()
			return
		}
		p.clients[cc] = struct{}{}
		p.mu.Unlock()

		p.wg.Add(1)
		go p.handleHostClient(cc)
	}
}

func (p *Peer) handleHostClient(cc *ipcClientConn) {
	defer func() {
		_ = cc.conn.Close()
		p.removeHostClient(cc)
		p.wg.Done()
	}()

	scanner := bufio.NewScanner(cc.conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var frame ipcMessage
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			continue
		}
		if frame.Type == "state" && frame.State != nil && frame.State.ProjectID != "" {
			p.updateRemoteClientState(cc, *frame.State)
		}
	}
}

func (p *Peer) updateRemoteClientState(cc *ipcClientConn, st ProjectState) {
	p.mu.Lock()
	if p.role != RoleHost || p.closed {
		p.mu.Unlock()
		return
	}
	if cc.projectID != "" && cc.projectID != st.ProjectID {
		if cur, ok := p.clientsByProject[cc.projectID]; ok && cur == cc {
			delete(p.clientsByProject, cc.projectID)
			delete(p.projects, cc.projectID)
		}
	}
	cloned := cloneProjectState(st)
	cc.projectID = cloned.ProjectID
	p.clientsByProject[cloned.ProjectID] = cc
	p.projects[cloned.ProjectID] = cloned
	p.mu.Unlock()

	p.notifyUpdate()
}

func (p *Peer) removeHostClient(cc *ipcClientConn) {
	p.mu.Lock()
	delete(p.clients, cc)
	changed := false
	if cc.projectID != "" {
		if cur, ok := p.clientsByProject[cc.projectID]; ok && cur == cc {
			delete(p.clientsByProject, cc.projectID)
			delete(p.projects, cc.projectID)
			changed = true
		}
	}
	p.mu.Unlock()
	if changed {
		p.notifyUpdate()
	}
}

func (p *Peer) serveClient(ctx context.Context, conn net.Conn) {
	cc := &ipcClientConn{conn: conn}
	// Hold writeMu before publishing clientConn so the initial snapshot frame is always
	// ordered before any concurrent PublishLocalState(newerState) write.
	cc.writeMu.Lock()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		cc.writeMu.Unlock()
		_ = conn.Close()
		return
	}
	p.role = RoleClient
	p.clientConn = cc
	initial := p.local
	p.mu.Unlock()

	watchDone := make(chan struct{})
	go func() {
		var ctxDone <-chan struct{}
		if ctx != nil {
			ctxDone = ctx.Done()
		}
		select {
		case <-ctxDone:
			_ = conn.Close()
		case <-p.stopCh:
			_ = conn.Close()
		case <-watchDone:
		}
	}()

	defer func() {
		close(watchDone)
		p.mu.Lock()
		if p.clientConn == cc {
			p.clientConn = nil
		}
		if p.role == RoleClient {
			p.role = ""
		}
		p.mu.Unlock()
		_ = conn.Close()
	}()

	var initialErr error
	if initial.ProjectID != "" {
		initialErr = cc.writeFrameLocked(ipcMessage{Type: "state", State: &initial})
	}
	cc.writeMu.Unlock()
	if initialErr != nil {
		return
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var frame ipcMessage
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			continue
		}
		if frame.Type == "cmd" && frame.Action != "" && p.cfg.OnAction != nil {
			p.cfg.OnAction(frame.Action)
		}
	}
}

func (p *Peer) notifyUpdate() {
	if p.cfg.OnUpdate == nil {
		return
	}
	p.cfg.OnUpdate(p.CurrentAggregate())
}

func isSocketDeadErr(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET)
}

func removeSocketIfSameFile(sockPath string, expected os.FileInfo) {
	if sockPath == "" || expected == nil {
		return
	}
	cur, err := os.Stat(sockPath)
	if err == nil && os.SameFile(expected, cur) {
		_ = os.Remove(sockPath)
	}
}
