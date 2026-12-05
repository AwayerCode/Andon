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

	"github.com/AwayerCode/Andon/source/auto"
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
		peers        = make([]*auto.MenubarPeer, totalPeers)
		promoteCount atomic.Int32
		wg           sync.WaitGroup
	)
	for i := 0; i < totalPeers; i++ {
		idx := i
		peers[idx] = auto.NewMenubarPeer(auto.MenubarPeerConfig{
			SocketPath: sockPath,
			Initial: auto.MenubarProjectState{
				ProjectID: fmt.Sprintf("/work/repo-%d#%d", idx, 1000+idx),
				RepoName:  fmt.Sprintf("repo-%d", idx),
				RepoRoot:  fmt.Sprintf("/work/repo-%d", idx),
				PID:       1000 + idx,
				LineState: auto.LineOff,
			},
			OnPromote: func() {
				promoteCount.Add(1)
			},
		})
	}

	for i := 0; i < totalPeers; i++ {
		wg.Add(1)
		go func(p *auto.MenubarPeer) {
			defer wg.Done()
			p.Run(ctx)
		}(peers[i])
	}

	var host *auto.MenubarPeer
	waitUntil(t, 5*time.Second, "exactly 1 host and all projects aggregated", func() bool {
		hosts := 0
		clients := 0
		var h *auto.MenubarPeer
		for _, p := range peers {
			switch p.Role() {
			case auto.RoleHost:
				hosts++
				h = p
			case auto.RoleClient:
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
		actions  = make(map[string][]auto.MenubarAction)
		lastAgg  auto.MenubarAggregate
		promotes = make(map[string]int)
	)
	recordAction := func(id string, a auto.MenubarAction) {
		mu.Lock()
		actions[id] = append(actions[id], a)
		mu.Unlock()
	}

	makePeer := func(id, name string, pid int) *auto.MenubarPeer {
		return auto.NewMenubarPeer(auto.MenubarPeerConfig{
			SocketPath: sockPath,
			Initial: auto.MenubarProjectState{
				ProjectID: id,
				RepoName:  name,
				RepoRoot:  "/work/" + name,
				PID:       pid,
				LineState: auto.LineOff,
				DevBranch: "dev",
			},
			OnAction: func(a auto.MenubarAction) {
				recordAction(id, a)
			},
			OnPromote: func() {
				mu.Lock()
				promotes[id]++
				mu.Unlock()
			},
			OnUpdate: func(agg auto.MenubarAggregate) {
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
		return peerA.Role() == auto.RoleHost
	})

	// Connect peerB and peerC as Clients.
	peerB := makePeer("/work/beta#102", "beta", 102)
	peerC := makePeer("/work/gamma#103", "gamma", 103)
	wg.Add(2)
	go func() { defer wg.Done(); peerB.Run(ctx) }()
	go func() { defer wg.Done(); peerC.Run(ctx) }()

	waitUntil(t, 3*time.Second, "all 3 projects aggregated on peerA", func() bool {
		return len(peerA.CurrentAggregate().Projects) == 3 &&
			peerB.Role() == auto.RoleClient &&
			peerC.Role() == auto.RoleClient
	})

	// Update peerB state and confirm Host sees live change.
	peerB.PublishLocalState(auto.MenubarProjectState{
		ProjectID: "/work/beta#102",
		RepoName:  "beta",
		RepoRoot:  "/work/beta",
		PID:       102,
		LineState: auto.LineOn,
		DevBranch: "dev",
		Active:    []auto.MenubarWorkerState{{IssueNumber: 55, Stage: auto.StageImplement, StartedAt: time.Now()}},
	})
	waitUntil(t, 2*time.Second, "host receives peerB live state", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastAgg.TotalActive == 1
	})

	// Targeted command goes only to peerB.
	peerA.DispatchAction("/work/beta#102", auto.MenubarActionPause)
	waitUntil(t, 2*time.Second, "peerB receives targeted PAUSE", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(actions["/work/beta#102"]) == 1 && actions["/work/beta#102"][0] == auto.MenubarActionPause
	})
	mu.Lock()
	if len(actions["/work/alpha#101"]) != 0 || len(actions["/work/gamma#103"]) != 0 {
		t.Fatalf("targeted action leaked to other peers: %+v", actions)
	}
	mu.Unlock()

	// Global command goes to all 3 peers.
	peerA.DispatchAction("", auto.MenubarActionRefresh)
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
		return len(peerA.CurrentAggregate().Projects) == 3 && peerD.Role() == auto.RoleClient
	})

	// Exit Host peerA.
	peerA.Close()

	var newHost, survivingClient *auto.MenubarPeer
	waitUntil(t, 5*time.Second, "surviving client promotes to host and aggregates both projects", func() bool {
		hosts := 0
		clients := 0
		for _, p := range []*auto.MenubarPeer{peerB, peerD} {
			switch p.Role() {
			case auto.RoleHost:
				hosts++
				newHost = p
			case auto.RoleClient:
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
	newHost.DispatchAction("", auto.MenubarActionOff)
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
	peerA := auto.NewMenubarPeer(auto.MenubarPeerConfig{
		SocketPath: sockPath,
		Initial: auto.MenubarProjectState{
			ProjectID: "/work/alpha#101",
			RepoName:  "alpha",
			RepoRoot:  "/work/alpha",
			PID:       101,
			LineState: auto.LineOff,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); peerA.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerA elected host", func() bool {
		return peerA.Role() == auto.RoleHost
	})
	infoA, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat peerA socket failed: %v", err)
	}

	// Simulate another peer replacing the socket path with a new live Host listener.
	if err := os.Remove(sockPath); err != nil {
		t.Fatalf("remove sockPath failed: %v", err)
	}
	peerB := auto.NewMenubarPeer(auto.MenubarPeerConfig{
		SocketPath: sockPath,
		Initial: auto.MenubarProjectState{
			ProjectID: "/work/beta#102",
			RepoName:  "beta",
			RepoRoot:  "/work/beta",
			PID:       102,
			LineState: auto.LineOn,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); peerB.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerB elected host on replacement socket", func() bool {
		return peerB.Role() == auto.RoleHost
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
	peerC := auto.NewMenubarPeer(auto.MenubarPeerConfig{
		SocketPath: sockPath,
		Initial: auto.MenubarProjectState{
			ProjectID: "/work/gamma#103",
			RepoName:  "gamma",
			RepoRoot:  "/work/gamma",
			PID:       103,
			LineState: auto.LinePause,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); peerC.Run(ctx) }()
	waitUntil(t, 3*time.Second, "peerC attaches to peerB as client", func() bool {
		return peerC.Role() == auto.RoleClient && len(peerB.CurrentAggregate().Projects) == 2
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
	host := auto.NewMenubarPeer(auto.MenubarPeerConfig{
		SocketPath: sockPath,
		Initial: auto.MenubarProjectState{
			ProjectID: "/work/host#1",
			RepoName:  "host",
			RepoRoot:  "/work/host",
			PID:       1,
			LineState: auto.LineOff,
		},
	})
	wg.Add(1)
	go func() { defer wg.Done(); host.Run(ctx) }()
	waitUntil(t, 3*time.Second, "host ready", func() bool {
		return host.Role() == auto.RoleHost
	})

	client := auto.NewMenubarPeer(auto.MenubarPeerConfig{
		SocketPath: sockPath,
		Initial: auto.MenubarProjectState{
			ProjectID: "/work/client#2",
			RepoName:  "client",
			RepoRoot:  "/work/client",
			PID:       2,
			LineState: auto.LineOff,
			TodoCount: 1,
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
				client.PublishLocalState(auto.MenubarProjectState{
					ProjectID: "/work/client#2",
					RepoName:  "client",
					RepoRoot:  "/work/client",
					PID:       2,
					LineState: auto.LineOn,
					TodoCount: i,
				})
				time.Sleep(time.Millisecond)
			}
		}
	}()

	wg.Add(1)
	go func() { defer wg.Done(); client.Run(ctx) }()
	waitUntil(t, 3*time.Second, "client connected", func() bool {
		return client.Role() == auto.RoleClient && len(host.CurrentAggregate().Projects) == 2
	})

	close(stopPub)
	pubWG.Wait()

	finalState := auto.MenubarProjectState{
		ProjectID: "/work/client#2",
		RepoName:  "client",
		RepoRoot:  "/work/client",
		PID:       2,
		LineState: auto.LineOn,
		TodoCount: 999,
	}
	client.PublishLocalState(finalState)
	waitUntil(t, 2*time.Second, "host reflects final state without stale initial overwrite", func() bool {
		for _, p := range host.CurrentAggregate().Projects {
			if p.ProjectID == "/work/client#2" {
				return p.LineState == auto.LineOn && p.TodoCount == 999
			}
		}
		return false
	})

	client.Close()
	host.Close()
	wg.Wait()
}
