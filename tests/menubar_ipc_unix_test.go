//go:build !windows

package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/ui/menubar"
)

func shortTempSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "am")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "m.sock")
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, desc)
}

func TestMenubar_IPC_ConcurrentElectionAndStaleSocketRecovery(t *testing.T) {
	sockPath := shortTempSocketPath(t)

	// Pre-create a stale dead Unix socket file (simulating a SIGKILLed previous host).
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("syscall.Socket failed: %v", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sockPath}); err != nil {
		_ = syscall.Close(fd)
		t.Fatalf("syscall.Bind stale socket failed: %v", err)
	}
	_ = syscall.Close(fd) // leaves socket file behind with ECONNREFUSED

	const totalPeers = 5
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		peers        = make([]*menubar.Peer, totalPeers)
		promoteCount atomic.Int32
		wg           sync.WaitGroup
	)
	for i := 0; i < totalPeers; i++ {
		idx := i
		peers[idx] = menubar.NewPeer(menubar.PeerConfig{
			SocketPath: sockPath,
			Initial: menubar.ProjectState{
				ProjectID:     fmt.Sprintf("/work/repo-%d#%d", idx, 1000+idx),
				RepoName:      fmt.Sprintf("repo-%d", idx),
				RepoRoot:      fmt.Sprintf("/work/repo-%d", idx),
				PID:           1000 + idx,
				PipelineState: pipeline.PipelineOff,
			},
			OnPromote: func() {
				promoteCount.Add(1)
			},
		})
	}

	for i := 0; i < totalPeers; i++ {
		wg.Add(1)
		go func(p *menubar.Peer) {
			defer wg.Done()
			p.Run(ctx)
		}(peers[i])
	}

	var host *menubar.Peer
	waitUntil(t, 5*time.Second, "exactly 1 host and all projects aggregated", func() bool {
		hosts := 0
		clients := 0
		var h *menubar.Peer
		for _, p := range peers {
			switch p.Role() {
			case menubar.RoleHost:
				hosts++
				h = p
			case menubar.RoleClient:
				clients++
			}
		}
		if hosts != 1 || clients != totalPeers-1 || h == nil {
			return false
		}
		host = h
		return len(h.CurrentAggregate().Projects) == totalPeers
	})

	if got := promoteCount.Load(); got != 1 {
		t.Fatalf("expected OnPromote to fire exactly once across racing peers, got %d", got)
	}
	if host == nil || len(host.CurrentAggregate().Projects) != totalPeers {
		t.Fatalf("expected host aggregate to contain %d projects", totalPeers)
	}

	cancel()
	for _, p := range peers {
		p.Close()
	}
	wg.Wait()

	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected stale/host socket %s to be cleaned up, stat err=%v", sockPath, err)
	}
}

func TestMenubar_IPC_AggregationRoutingDisconnectAndFailover(t *testing.T) {
	sockPath := shortTempSocketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu       sync.Mutex
		actions  = make(map[string][]menubar.Action)
		lastAgg  menubar.Aggregate
		promotes = make(map[string]int)
	)
	recordAction := func(id string, a menubar.Action) {
		mu.Lock()
		actions[id] = append(actions[id], a)
		mu.Unlock()
	}

	makePeer := func(id, name string, pid int) *menubar.Peer {
		return menubar.NewPeer(menubar.PeerConfig{
			SocketPath: sockPath,
			Initial: menubar.ProjectState{
				ProjectID:     id,
				RepoName:      name,
				RepoRoot:      "/work/" + name,
				PID:           pid,
				PipelineState: pipeline.PipelineOff,
				DevBranch:     "dev",
			},
			OnAction: func(a menubar.Action) {
				recordAction(id, a)
			},
			OnPromote: func() {
				mu.Lock()
				promotes[id]++
				mu.Unlock()
			},
			OnUpdate: func(agg menubar.Aggregate) {
				mu.Lock()
				lastAgg = agg
				mu.Unlock()
			},
		})
	}

	// Start peerA first so it deterministically becomes initial Host.
	peerA := makePeer("/work/alpha#101", "alpha", 101)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		peerA.Run(ctx)
	}()
	waitUntil(t, 3*time.Second, "peerA elected host", func() bool {
		return peerA.Role() == menubar.RoleHost
	})

	// Connect peerB and peerC as Clients.
	peerB := makePeer("/work/beta#102", "beta", 102)
	peerC := makePeer("/work/gamma#103", "gamma", 103)
	wg.Add(2)
	go func() { defer wg.Done(); peerB.Run(ctx) }()
	go func() { defer wg.Done(); peerC.Run(ctx) }()

	waitUntil(t, 3*time.Second, "all 3 projects aggregated on peerA", func() bool {
		return len(peerA.CurrentAggregate().Projects) == 3 &&
			peerB.Role() == menubar.RoleClient &&
			peerC.Role() == menubar.RoleClient
	})

	// Update peerB state and confirm Host sees live change.
	peerB.PublishLocalState(menubar.ProjectState{
		ProjectID:     "/work/beta#102",
		RepoName:      "beta",
		RepoRoot:      "/work/beta",
		PID:           102,
		PipelineState: pipeline.PipelineOn,
		DevBranch:     "dev",
		StageCounts: []menubar.StageCount{
			{ID: pipeline.StageImplement, Title: "Implement", Count: 1},
		},
		Active: []menubar.WorkerState{{IssueNumber: 55, Stage: pipeline.StageImplement, StartedAt: time.Now()}},
	})
	waitUntil(t, 2*time.Second, "host receives peerB live state", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastAgg.TotalActive == 1 && lastAgg.StageTotal(pipeline.StageImplement) == 1
	})

	// Targeted command goes only to peerB.
	peerA.DispatchAction("/work/beta#102", menubar.ActionPause)
	waitUntil(t, 2*time.Second, "peerB receives targeted PAUSE", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(actions["/work/beta#102"]) == 1 && actions["/work/beta#102"][0] == menubar.ActionPause
	})
	mu.Lock()
	if len(actions["/work/alpha#101"]) != 0 || len(actions["/work/gamma#103"]) != 0 {
		t.Fatalf("targeted action leaked to other peers: %+v", actions)
	}
	mu.Unlock()

	// Global command goes to all 3 peers.
	peerA.DispatchAction("", menubar.ActionRefresh)
	waitUntil(t, 2*time.Second, "all 3 peers receive global Refresh", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(actions["/work/alpha#101"]) == 1 &&
			len(actions["/work/beta#102"]) == 2 &&
			len(actions["/work/gamma#103"]) == 1
	})

	// Disconnect peerC and verify immediate removal from Host aggregate.
	peerC.Close()
	waitUntil(t, 2*time.Second, "peerC removed immediately on disconnect", func() bool {
		return len(peerA.CurrentAggregate().Projects) == 2
	})

	// Now connect peerD, then exit Host peerA -> surviving peerB/peerD fail over cleanly!
	peerD := makePeer("/work/delta#104", "delta", 104)
	wg.Add(1)
	go func() { defer wg.Done(); peerD.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerD joins host peerA", func() bool {
		return len(peerA.CurrentAggregate().Projects) == 3 && peerD.Role() == menubar.RoleClient
	})

	// Exit Host peerA.
	peerA.Close()

	var newHost, survivingClient *menubar.Peer
	waitUntil(t, 5*time.Second, "surviving client promotes to host and aggregates both projects", func() bool {
		hosts := 0
		clients := 0
		for _, p := range []*menubar.Peer{peerB, peerD} {
			switch p.Role() {
			case menubar.RoleHost:
				hosts++
				newHost = p
			case menubar.RoleClient:
				clients++
				survivingClient = p
			}
		}
		if hosts != 1 || clients != 1 || newHost == nil {
			return false
		}
		return len(newHost.CurrentAggregate().Projects) == 2
	})

	// Verify command routing still works after failover!
	newHost.DispatchAction("", menubar.ActionOff)
	waitUntil(t, 2*time.Second, "failover host routes OFF to both surviving projects", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(actions["/work/beta#102"]) == 3 && len(actions["/work/delta#104"]) == 1
	})

	// Close remaining client and then final host -> socket must vanish.
	survivingClient.Close()
	waitUntil(t, 2*time.Second, "newHost drops disconnected client", func() bool {
		return len(newHost.CurrentAggregate().Projects) == 1
	})
	newHost.Close()
	wg.Wait()

	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket %s to be deleted when last peer exits, stat err=%v", sockPath, err)
	}
}

func TestMenubar_IPC_ClosingReplacedListenerDoesNotUnlinkReplacementSocket(t *testing.T) {
	sockPath := shortTempSocketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	peerA := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial: menubar.ProjectState{
			ProjectID:     "/work/alpha#101",
			RepoName:      "alpha",
			RepoRoot:      "/work/alpha",
			PID:           101,
			PipelineState: pipeline.PipelineOff,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); peerA.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerA elected host", func() bool {
		return peerA.Role() == menubar.RoleHost
	})
	infoA, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat peerA socket failed: %v", err)
	}

	// Simulate another peer replacing the socket path with a new live Host listener.
	if err := os.Remove(sockPath); err != nil {
		t.Fatalf("remove sockPath failed: %v", err)
	}
	peerB := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial: menubar.ProjectState{
			ProjectID:     "/work/beta#102",
			RepoName:      "beta",
			RepoRoot:      "/work/beta",
			PID:           102,
			PipelineState: pipeline.PipelineOn,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); peerB.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerB elected host on replacement socket", func() bool {
		return peerB.Role() == menubar.RoleHost
	})
	infoB, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat peerB socket failed: %v", err)
	}
	if os.SameFile(infoA, infoB) {
		t.Fatal("expected replacement socket inode to differ from peerA")
	}

	// Closing peerA closes its superseded UnixListener; SetUnlinkOnClose(false) +
	// removeSocketIfSameFile must NOT unlink peerB's live socket.
	peerA.Close()
	waitUntil(t, 2*time.Second, "peerA role cleared after Close", func() bool {
		return peerA.Role() == ""
	})

	curInfo, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("peerB socket was unlinked when peerA closed: %v", err)
	}
	if !os.SameFile(infoB, curInfo) {
		t.Fatal("socket inode changed unexpectedly after peerA closed")
	}

	// A new peerC must connect to peerB as Client rather than electing a split-brain second Host.
	peerC := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial: menubar.ProjectState{
			ProjectID:     "/work/gamma#103",
			RepoName:      "gamma",
			RepoRoot:      "/work/gamma",
			PID:           103,
			PipelineState: pipeline.PipelinePause,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); peerC.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerC attaches to peerB as client", func() bool {
		return peerC.Role() == menubar.RoleClient && len(peerB.CurrentAggregate().Projects) == 2
	})

	peerC.Close()
	peerB.Close()
	wg.Wait()

	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected peerB socket %s to be removed when peerB exits, stat err=%v", sockPath, err)
	}
}

func TestMenubar_IPC_ClientInitialSnapshotOrdering(t *testing.T) {
	sockPath := shortTempSocketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	host := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial: menubar.ProjectState{
			ProjectID:     "/work/host#1",
			RepoName:      "host",
			RepoRoot:      "/work/host",
			PID:           1,
			PipelineState: pipeline.PipelineOff,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); host.Run(ctx) }()
	waitUntil(t, 3*time.Second, "host ready", func() bool {
		return host.Role() == menubar.RoleHost
	})

	client := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial: menubar.ProjectState{
			ProjectID:     "/work/client#2",
			RepoName:      "client",
			RepoRoot:      "/work/client",
			PID:           2,
			PipelineState: pipeline.PipelineOff,
			StageCounts: []menubar.StageCount{
				{ID: pipeline.StageImplement, Title: "Implement", Count: 1},
			},
		},
	})

	// Concurrently publish newer state updates as the client connects so any race between
	// serveClient's initial frame and PublishLocalState would surface under -race.
	stopPub := make(chan struct{})
	var pubWG sync.WaitGroup
	pubWG.Add(1)
	go func() {
		defer pubWG.Done()
		for i := 2; ; i++ {
			select {
			case <-stopPub:
				return
			default:
				client.PublishLocalState(menubar.ProjectState{
					ProjectID:     "/work/client#2",
					RepoName:      "client",
					RepoRoot:      "/work/client",
					PID:           2,
					PipelineState: pipeline.PipelineOn,
					StageCounts: []menubar.StageCount{
						{ID: pipeline.StageImplement, Title: "Implement", Count: i},
					},
				})
				time.Sleep(time.Millisecond)
			}
		}
	}()

	wg.Add(1)
	go func() { defer wg.Done(); client.Run(ctx) }()
	waitUntil(t, 3*time.Second, "client connected", func() bool {
		return client.Role() == menubar.RoleClient && len(host.CurrentAggregate().Projects) == 2
	})

	close(stopPub)
	pubWG.Wait()

	finalState := menubar.ProjectState{
		ProjectID:     "/work/client#2",
		RepoName:      "client",
		RepoRoot:      "/work/client",
		PID:           2,
		PipelineState: pipeline.PipelineOn,
		StageCounts: []menubar.StageCount{
			{ID: pipeline.StageImplement, Title: "Implement", Count: 999},
		},
	}
	client.PublishLocalState(finalState)
	waitUntil(t, 2*time.Second, "host reflects final state without stale initial overwrite", func() bool {
		for _, p := range host.CurrentAggregate().Projects {
			if p.ProjectID == "/work/client#2" {
				return p.PipelineState == pipeline.PipelineOn && p.StageCount(pipeline.StageImplement) == 999
			}
		}
		return false
	})

	client.Close()
	host.Close()
	wg.Wait()
}

func TestMenubar_IPC_DynamicStageCountsRoundTrip(t *testing.T) {
	sockPath := shortTempSocketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const stageTest pipeline.StageID = "test"
	now := time.Now()

	hostState := menubar.ProjectSnapshot(pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/work/three-col",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Columns: []pipeline.ColumnSpec{
			{ID: pipeline.StageImplement, Title: "Implement"},
			{ID: pipeline.StageVerify, Title: "Verify"},
			{ID: pipeline.StageDone, Title: "Done"},
		},
		Tasks: []pipeline.Task{
			{IssueNumber: 1, State: pipeline.StateReady, Stage: pipeline.StageImplement},
			{IssueNumber: 2, State: pipeline.StateDone, Stage: pipeline.StageDone},
		},
	}, menubar.ProjectMeta{PID: 101, Now: now})

	clientState := menubar.ProjectSnapshot(pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/work/five-col",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Columns: []pipeline.ColumnSpec{
			{ID: pipeline.StageDesign, Title: "Design"},
			{ID: pipeline.StageImplement, Title: "Implement"},
			{ID: stageTest, Title: "Test"},
			{ID: pipeline.StageVerify, Title: "Verify"},
			{ID: pipeline.StageDone, Title: "Done"},
		},
		Tasks: []pipeline.Task{
			{IssueNumber: 10, State: pipeline.StateReady, Stage: pipeline.StageDesign},
			{IssueNumber: 11, State: pipeline.StateInProgress, Stage: stageTest, SchedulerStatus: pipeline.SchedulerRunning},
			{IssueNumber: 12, State: pipeline.StateReady, Stage: stageTest},
			{IssueNumber: 13, State: pipeline.StateInProgress, Stage: pipeline.StageVerify},
		},
	}, menubar.ProjectMeta{
		PID:       202,
		StartedAt: map[int]time.Time{11: now.Add(-30 * time.Second)},
		Now:       now,
	})

	var wg sync.WaitGroup
	host := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial:    hostState,
	})
	wg.Add(1)
	go func() { defer wg.Done(); host.Run(ctx) }()
	waitUntil(t, 3*time.Second, "host ready", func() bool {
		return host.Role() == menubar.RoleHost
	})

	client := menubar.NewPeer(menubar.PeerConfig{
		SocketPath: sockPath,
		Initial:    clientState,
	})
	wg.Add(1)
	go func() { defer wg.Done(); client.Run(ctx) }()

	waitUntil(t, 3*time.Second, "host aggregates 3-column and 5-column dynamic stage counts over IPC", func() bool {
		agg := host.CurrentAggregate()
		return len(agg.Projects) == 2 &&
			agg.TotalActive == 1 &&
			agg.StageTotal(pipeline.StageDesign) == 1 &&
			agg.StageTotal(pipeline.StageImplement) == 1 &&
			agg.StageTotal(stageTest) == 2 &&
			agg.StageTotal(pipeline.StageVerify) == 1 &&
			agg.StageTotal(pipeline.StageDone) == 1
	})

	spec := menubar.BuildMenuSpec(host.CurrentAggregate(), now)
	if spec.Title != "● 1▶ 1◎" {
		t.Fatalf("Title = %q, want %q", spec.Title, "● 1▶ 1◎")
	}
	if !hasMenuTitleContaining(spec, "Implement: 1 · Verify: 0 · Done: 1 · Blocked: 0") ||
		!hasMenuTitleContaining(spec, "Design: 1 · Implement: 0 · Test: 2 · Verify: 1 · Done: 0 · Blocked: 0") {
		t.Fatalf("unexpected IPC-aggregated menu summaries: %+v", spec.Items)
	}

	client.Close()
	host.Close()
	wg.Wait()
}
