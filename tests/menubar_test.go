package tests

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/auto"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestMenubar_FormatTitle(t *testing.T) {
	cases := []struct {
		name string
		agg  auto.MenubarAggregate
		want string
	}{
		{
			name: "empty_idle",
			agg:  auto.MenubarAggregate{},
			want: "◎",
		},
		{
			name: "all_off_no_blockers",
			agg: auto.MenubarAggregate{
				TotalTodo:   3,
				TotalReview: 2,
			},
			want: "◎",
		},
		{
			name: "on_idle_no_active_no_review",
			agg: auto.MenubarAggregate{
				AnyOn: true,
			},
			want: "◎",
		},
		{
			name: "running_workers_only",
			agg: auto.MenubarAggregate{
				AnyOn:       true,
				TotalActive: 2,
			},
			want: "● 2▶",
		},
		{
			name: "running_workers_and_review",
			agg: auto.MenubarAggregate{
				AnyOn:       true,
				TotalActive: 2,
				TotalReview: 1,
			},
			want: "● 2▶ 1◎",
		},
		{
			name: "on_with_review_pending",
			agg: auto.MenubarAggregate{
				AnyOn:       true,
				TotalReview: 3,
			},
			want: "● 3◎",
		},
		{
			name: "blocked_prioritized_with_active",
			agg: auto.MenubarAggregate{
				AnyOn:        true,
				TotalBlocked: 1,
				TotalActive:  2,
				TotalReview:  4,
			},
			want: "● 1! 2▶",
		},
		{
			name: "blocked_only",
			agg: auto.MenubarAggregate{
				TotalBlocked: 2,
			},
			want: "● 2!",
		},
		{
			name: "scan_error_without_blocked_items",
			agg: auto.MenubarAggregate{
				AnyOn:       true,
				AnyErr:      true,
				TotalActive: 1,
			},
			want: "● ! 1▶",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := auto.FormatMenubarTitle(tc.agg); got != tc.want {
				t.Fatalf("FormatMenubarTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMenubar_BuildMenuSpec_SingleAndMultiProject(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	t.Run("single_project", func(t *testing.T) {
		agg := auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#101": {
				ProjectID: "/work/repoA#101",
				RepoName:  "repoA",
				RepoRoot:  "/work/repoA",
				PID:       101,
				LineState: auto.LineOn,
				DevBranch: "dev",
				Active: []auto.MenubarWorkerState{
					{
						IssueNumber: 42,
						Stage:       auto.StageImplement,
						StartedAt:   now.Add(-125 * time.Second),
						LastLog:     "writing unit tests",
					},
				},
				TodoCount:    3,
				ReviewCount:  1,
				BlockedCount: 1,
				BlockedItems: []auto.MenubarBlockedItem{
					{IssueNumber: 99, Title: "Broken migration", Reason: "max rounds"},
				},
			},
		})
		spec := auto.BuildMenubarMenuSpec(agg, now)
		if spec.Title != "● 1! 1▶" {
			t.Fatalf("Title = %q, want %q", spec.Title, "● 1! 1▶")
		}
		if len(spec.Items) == 0 || spec.Items[0].Title != "repoA [ON] · dev" {
			t.Fatalf("unexpected header: %+v", spec.Items)
		}

		var foundOnChecked, foundWorker, foundSummary, foundBlocked bool
		for _, it := range spec.Items {
			if strings.Contains(it.Title, "https://") {
				t.Fatalf("menu item must not contain browser URLs: %q", it.Title)
			}
			if it.Kind == auto.MenuItemAction && it.Action == auto.MenubarActionOn && it.Title == "Switch ON" {
				foundOnChecked = it.Checked && it.TargetID == "/work/repoA#101"
			}
			if it.Kind == auto.MenuItemInfo && it.Title == "#42 implement 02:05 · writing unit tests" && !it.Enabled {
				foundWorker = true
			}
			if it.Kind == auto.MenuItemInfo && it.Title == "Todo: 3 · In Review: 1 · Blocked: 1" && !it.Enabled {
				foundSummary = true
			}
			if it.Kind == auto.MenuItemInfo && strings.Contains(it.Title, "! #99 Broken migration — max rounds") && !it.Enabled {
				foundBlocked = true
			}
		}
		if !foundOnChecked || !foundWorker || !foundSummary || !foundBlocked {
			t.Fatalf("missing expected single-project items: on=%v worker=%v summary=%v blocked=%v items=%+v",
				foundOnChecked, foundWorker, foundSummary, foundBlocked, spec.Items)
		}
	})

	t.Run("multi_project_deterministic_and_disambiguated", func(t *testing.T) {
		agg := auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/tmp/demo#202": {
				ProjectID:   "/tmp/demo#202",
				RepoName:    "demo",
				RepoRoot:    "/tmp/demo",
				PID:         202,
				LineState:   auto.LinePause,
				DevBranch:   "dev",
				ReviewCount: 2,
			},
			"/tmp/demo#101": {
				ProjectID: "/tmp/demo#101",
				RepoName:  "demo",
				RepoRoot:  "/tmp/demo",
				PID:       101,
				LineState: auto.LineOn,
				DevBranch: "dev",
				Active: []auto.MenubarWorkerState{
					{IssueNumber: 7, Stage: auto.StageReview, StartedAt: now.Add(-15 * time.Second)},
				},
			},
		})
		spec := auto.BuildMenubarMenuSpec(agg, now)
		if spec.Title != "● 1▶ 2◎" {
			t.Fatalf("Title = %q, want %q", spec.Title, "● 1▶ 2◎")
		}
		if spec.Items[0].Title != "Andon (2 projects)" {
			t.Fatalf("Header = %q, want %q", spec.Items[0].Title, "Andon (2 projects)")
		}

		var headers []string
		var subTargets []string
		var globalActions []auto.MenubarAction
		for _, it := range spec.Items {
			if it.Kind == auto.MenuItemInfo && strings.Contains(it.Title, "demo (pid ") {
				headers = append(headers, it.Title)
			}
			if it.Kind == auto.MenuItemSubmenu {
				for _, sub := range it.Subitems {
					if sub.Kind == auto.MenuItemAction && sub.Action == auto.MenubarActionOn {
						subTargets = append(subTargets, sub.TargetID)
					}
				}
			}
			if it.Kind == auto.MenuItemAction && it.TargetID == "" {
				globalActions = append(globalActions, it.Action)
			}
		}
		if len(headers) != 2 || !strings.Contains(headers[0], "pid 101") || !strings.Contains(headers[1], "pid 202") {
			t.Fatalf("expected disambiguated sorted project headers, got %v", headers)
		}
		if len(subTargets) != 2 || subTargets[0] != "/tmp/demo#101" || subTargets[1] != "/tmp/demo#202" {
			t.Fatalf("unexpected submenu target routing: %v", subTargets)
		}
		if len(globalActions) != 4 {
			t.Fatalf("expected 4 global All-* actions, got %v", globalActions)
		}
	})
}

func TestMenubar_BoardModelIntegration_ActionsDedupeAndDevBranchGate(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu        sync.Mutex
		published []auto.MenubarProjectState
		onDev     = false
	)
	workerStarted := make(chan struct{}, 4)
	workerCancelled := make(chan struct{}, 4)
	var scanCount atomic.Int32

	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config: cfg,
		Agent:  auto.AgentSpec{Name: "demo-agent"},
		OnStateChange: func(st auto.MenubarProjectState) {
			mu.Lock()
			published = append(published, st)
			mu.Unlock()
		},
		CheckBranchFn: func(_ context.Context, _, devBranch string) auto.BranchCheck {
			return auto.BranchCheck{
				CurrentBranch: "feat/other",
				DevBranch:     devBranch,
				OnDev:         onDev,
			}
		},
		ScanFn: func(_ context.Context, cfg *shared.Config, _ int) (*auto.Snapshot, error) {
			scanCount.Add(1)
			return &auto.Snapshot{
				RefreshedAt:  time.Now(),
				RepoRoot:     cfg.RepoRoot,
				TargetBranch: cfg.PR.TargetBranch,
				Items: []auto.BoardItem{
					{IssueNumber: 12, IssueTitle: "Implement X", Scope: []string{"source/x"}, Stage: auto.StageImplement},
					{IssueNumber: 13, IssueTitle: "Blocked Y", Scope: []string{"source/y"}, Stage: auto.StageBlocked, Detail: "max rounds"},
				},
			}, nil
		},
		ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			logs.Append("worker booted")
			select {
			case workerStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case workerCancelled <- struct{}{}:
			default:
			}
			return ctx.Err()
		},
	})

	// Initial scan completes.
	cmd := m.Init()
	runCmdMessages(t, m, cmd)

	// 1. Clicking ON in menu bar while off dev branch must be blocked just like TUI ON.
	_, cmd = m.Update(auto.MenubarActionMsg{Action: auto.MenubarActionOn})
	if cmd != nil {
		runCmdMessages(t, m, cmd)
	}
	st := m.MenubarState()
	if st.LineState != auto.LineOff {
		t.Fatalf("expected LineState to remain OFF when off dev branch, got %q", st.LineState)
	}
	if !strings.Contains(st.StatusNote, "Blocked ON:") {
		t.Fatalf("expected Blocked ON statusNote, got %q", st.StatusNote)
	}

	// 2. Switch to dev branch and trigger ON via menu bar.
	onDev = true
	_, cmd = m.Update(auto.MenubarActionMsg{Action: auto.MenubarActionOn})
	execWait := make(chan tea.Msg, 4)
	go runLeafCmdsCollector(cmd, execWait)

	select {
	case <-workerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker to launch from MenubarActionOn")
	}
	// Feed the background scanResultMsg from activateLineOn back into m.Update so scanning resets.
	select {
	case msg := <-execWait:
		_, _ = m.Update(msg)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for activateLineOn scanResultMsg")
	}

	// Sync once so the worker's initial "worker booted" log line is captured, then verify
	// subsequent unchanged UI ticks/resizes are deduplicated without extra publishes.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	if st := m.MenubarState(); len(st.Active) != 1 || st.Active[0].LastLog != "worker booted" {
		t.Fatalf("expected active worker LastLog='worker booted', got %+v", st.Active)
	}
	mu.Lock()
	beforeTicks := len(published)
	mu.Unlock()
	_, _ = m.Update(tea.WindowSizeMsg{Width: 121, Height: 34})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 122, Height: 34})
	mu.Lock()
	afterTicks := len(published)
	mu.Unlock()
	if afterTicks != beforeTicks {
		t.Fatalf("expected deduplicated state publishing on unchanged board state: before=%d after=%d", beforeTicks, afterTicks)
	}

	// 4. PAUSE via menu bar transitions cleanly without cancelling active worker.
	_, _ = m.Update(auto.MenubarActionMsg{Action: auto.MenubarActionPause})
	if got := m.MenubarState().LineState; got != auto.LinePause {
		t.Fatalf("expected LinePause, got %q", got)
	}
	select {
	case <-workerCancelled:
		t.Fatal("PAUSE must not cancel active worker")
	case <-time.After(50 * time.Millisecond):
	}

	// 5. OFF via menu bar cancels active worker immediately.
	_, _ = m.Update(auto.MenubarActionMsg{Action: auto.MenubarActionOff})
	select {
	case <-workerCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for active worker cancellation on MenubarActionOff")
	}
	if got := m.MenubarState().LineState; got != auto.LineOff {
		t.Fatalf("expected LineOff, got %q", got)
	}

	// 6. Refresh via menu bar triggers manual scan.
	prevScans := scanCount.Load()
	_, cmd = m.Update(auto.MenubarActionMsg{Action: auto.MenubarActionRefresh})
	runCmdMessages(t, m, cmd)
	if cur := scanCount.Load(); cur <= prevScans {
		t.Fatalf("expected MenubarActionRefresh to trigger ScanFn (prev=%d cur=%d)", prevScans, cur)
	}

	// Drain background workerDoneMsg cleanly.
	select {
	case <-execWait:
	case <-time.After(2 * time.Second):
	}
}

func TestMenubar_CLIFlagAndDryRunNoSocket(t *testing.T) {
	out, _, err := runRootCLI([]string{"auto", "--help"}, "")
	if err != nil {
		t.Fatalf("auto --help failed: %v", err)
	}
	if !strings.Contains(out, "--menubar") {
		t.Fatalf("expected --menubar flag in auto --help, got:\n%s", out)
	}
	if runtime.GOOS == "darwin" && strings.Contains(out, "--menubar") && !strings.Contains(out, "(default true)") {
		t.Fatalf("expected --menubar default true on darwin, got:\n%s", out)
	}

	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected: " + name)
	})
	defer restore()

	sockBefore, statErrBefore := os.Stat(auto.DefaultMenubarSocketPath())
	dryOut, _, err := runRootCLI([]string{"auto", "--dry-run"}, "")
	if err != nil {
		t.Fatalf("auto --dry-run failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(dryOut), &parsed); err != nil {
		t.Fatalf("expected valid dry-run JSON, got error %v\n%s", err, dryOut)
	}
	if parsed["dryRun"] != true {
		t.Fatalf("expected dryRun=true, got %#v", parsed["dryRun"])
	}
	if statErrBefore != nil {
		if _, err := os.Stat(auto.DefaultMenubarSocketPath()); err == nil && sockBefore == nil {
			t.Fatalf("--dry-run must not create menubar socket at %s", auto.DefaultMenubarSocketPath())
		}
	}
}

type mockMenubarDriver struct {
	mu      sync.Mutex
	onClick func(targetID string, action auto.MenubarAction)
	specs   []auto.MenubarMenuSpec
	started chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func newMockMenubarDriver() *mockMenubarDriver {
	return &mockMenubarDriver{
		started: make(chan struct{}),
		stopped: make(chan struct{}),
	}
}

func (d *mockMenubarDriver) Run(ctx context.Context) error {
	close(d.started)
	select {
	case <-d.stopped:
	case <-ctx.Done():
	}
	return nil
}

func (d *mockMenubarDriver) Update(spec auto.MenubarMenuSpec) {
	d.mu.Lock()
	d.specs = append(d.specs, spec)
	d.mu.Unlock()
}

func (d *mockMenubarDriver) SetOnClick(fn func(targetID string, action auto.MenubarAction)) {
	d.mu.Lock()
	d.onClick = fn
	d.mu.Unlock()
}

func (d *mockMenubarDriver) Stop() {
	d.once.Do(func() {
		close(d.stopped)
	})
}

func (d *mockMenubarDriver) triggerClick(targetID string, action auto.MenubarAction) {
	d.mu.Lock()
	fn := d.onClick
	d.mu.Unlock()
	if fn != nil {
		fn(targetID, action)
	}
}

func (d *mockMenubarDriver) lastSpec() (auto.MenubarMenuSpec, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.specs) == 0 {
		return auto.MenubarMenuSpec{}, false
	}
	return d.specs[len(d.specs)-1], true
}

func TestMenubar_RunBoardWithMockDriver_LifecycleAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix domain socket coordination tested on Unix targets")
	}
	dir, err := os.MkdirTemp("", "am")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := dir + "/s.sock"

	drv := newMockMenubarDriver()
	inR, inW := io.Pipe()
	opts := auto.NewDemoBoardOptions(1, true)
	opts.Menubar = true
	opts.MenubarSocketPath = sockPath
	opts.MenubarDriverFactory = func() auto.MenubarDriver { return drv }
	opts.ProgramOptions = []tea.ProgramOption{
		tea.WithInput(inR),
		tea.WithOutput(io.Discard),
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- auto.RunBoard(context.Background(), opts)
	}()

	select {
	case <-drv.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mock menubar driver to start")
	}

	// Click ON via menu bar driver and verify menu spec transitions to ON.
	drv.triggerClick("", auto.MenubarActionOn)
	deadline := time.Now().Add(3 * time.Second)
	sawOn := false
	for time.Now().Before(deadline) {
		if spec, ok := drv.lastSpec(); ok && len(spec.Items) > 0 && strings.Contains(spec.Items[0].Title, "[ON]") {
			sawOn = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawOn {
		spec, _ := drv.lastSpec()
		t.Fatalf("expected RunBoard menubar spec to reflect [ON], got %+v", spec)
	}

	// Quit Bubble Tea with 'q' and confirm driver stops and socket is unlinked.
	_, _ = inW.Write([]byte("q"))
	_ = inW.Close()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RunBoard returned error: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for RunBoard to exit")
	}

	select {
	case <-drv.stopped:
	case <-time.After(1 * time.Second):
		t.Fatal("expected mock menubar driver Stop() to be called on exit")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected menubar socket %s to be removed on exit, stat err=%v", sockPath, err)
	}
}

func TestMenubar_MenuController_MenuDidCloseAndClickOrdering(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	buildAndPopulate := func(ctrl *auto.MenubarMenuController, spec auto.MenubarMenuSpec) map[string]int {
		ctrl.BeginRebuild(spec)
		tags := make(map[string]int)
		var walk func(items []auto.MenubarMenuItem)
		walk = func(items []auto.MenubarMenuItem) {
			for _, it := range items {
				switch it.Kind {
				case auto.MenuItemAction:
					tag := ctrl.BindAction(it.TargetID, it.Action)
					tags[it.TargetID+"|"+string(it.Action)] = tag
				case auto.MenuItemSubmenu:
					walk(it.Subitems)
				}
			}
		}
		walk(spec.Items)
		return tags
	}

	t.Run("project_added_while_open_does_not_misroute_old_tag", func(t *testing.T) {
		var ctrl auto.MenubarMenuController
		spec1 := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoB#2": {
				ProjectID: "/work/repoB#2",
				RepoName:  "repoB",
				RepoRoot:  "/work/repoB",
				PID:       2,
				LineState: auto.LineOn,
			},
		}), now)
		if !ctrl.ShouldRebuild(spec1) {
			t.Fatal("expected initial spec1 to rebuild")
		}
		tags1 := buildAndPopulate(&ctrl, spec1)
		oldRepoBOffTag := tags1["/work/repoB#2|off"]
		if oldRepoBOffTag <= 0 {
			t.Fatalf("expected positive tag for repoB OFF, got %d", oldRepoBOffTag)
		}

		// User opens menu, then repoA connects before user clicks repoB's OFF.
		ctrl.MenuWillOpen()
		spec2 := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#1": {
				ProjectID: "/work/repoA#1",
				RepoName:  "repoA",
				RepoRoot:  "/work/repoA",
				PID:       1,
				LineState: auto.LineOn,
			},
			"/work/repoB#2": {
				ProjectID: "/work/repoB#2",
				RepoName:  "repoB",
				RepoRoot:  "/work/repoB",
				PID:       2,
				LineState: auto.LineOn,
			},
		}), now)
		if ctrl.ShouldRebuild(spec2) {
			t.Fatal("expected spec2 rebuild to be deferred while menu is open")
		}

		// AppKit fires menuDidClose: BEFORE menuItemClicked:.
		if !ctrl.MenuDidClose() {
			t.Fatal("expected MenuDidClose to report pending deferred spec")
		}

		// Case A: deferred dispatch runs after click (normal runloop turn).
		b, ok := ctrl.ResolveTag(oldRepoBOffTag)
		if !ok || b.TargetID != "/work/repoB#2" || b.Action != auto.MenubarActionOff {
			t.Fatalf("pre-rebuild ResolveTag(%d) = (%+v, %v), want repoB OFF", oldRepoBOffTag, b, ok)
		}

		// Case B: even if menu rebuilt first (e.g., synchronous rebuild), oldTag still resolves
		// to repoB OFF (never colliding with repoA's new tags).
		deferred, hasDeferred := ctrl.TakeDeferred()
		if !hasDeferred {
			t.Fatal("expected TakeDeferred to return spec2")
		}
		if !ctrl.ShouldRebuild(deferred) {
			t.Fatal("expected deferred spec2 to rebuild after close")
		}
		tags2 := buildAndPopulate(&ctrl, deferred)
		if newRepoAOffTag := tags2["/work/repoA#1|off"]; newRepoAOffTag == oldRepoBOffTag {
			t.Fatalf("monotonic tags must not collide: old=%d new=%d", oldRepoBOffTag, newRepoAOffTag)
		}
		b, ok = ctrl.ResolveTag(oldRepoBOffTag)
		if !ok || b.TargetID != "/work/repoB#2" || b.Action != auto.MenubarActionOff {
			t.Fatalf("post-rebuild ResolveTag(%d) = (%+v, %v), want repoB OFF", oldRepoBOffTag, b, ok)
		}
	})

	t.Run("project_removed_while_open_does_not_drop_all_off_or_removed_project_click", func(t *testing.T) {
		var ctrl auto.MenubarMenuController
		spec2 := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#1": {
				ProjectID: "/work/repoA#1",
				RepoName:  "repoA",
				RepoRoot:  "/work/repoA",
				PID:       1,
				LineState: auto.LineOn,
			},
			"/work/repoB#2": {
				ProjectID: "/work/repoB#2",
				RepoName:  "repoB",
				RepoRoot:  "/work/repoB",
				PID:       2,
				LineState: auto.LineOn,
			},
		}), now)
		if !ctrl.ShouldRebuild(spec2) {
			t.Fatal("expected initial spec2 to rebuild")
		}
		tags2 := buildAndPopulate(&ctrl, spec2)
		oldAllOffTag := tags2["|off"]
		oldRepoBOffTag := tags2["/work/repoB#2|off"]

		ctrl.MenuWillOpen()
		spec1 := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#1": {
				ProjectID: "/work/repoA#1",
				RepoName:  "repoA",
				RepoRoot:  "/work/repoA",
				PID:       1,
				LineState: auto.LineOn,
			},
		}), now)
		if ctrl.ShouldRebuild(spec1) {
			t.Fatal("expected spec1 rebuild to be deferred while menu is open")
		}
		if !ctrl.MenuDidClose() {
			t.Fatal("expected MenuDidClose to report deferred spec1")
		}
		deferred, ok := ctrl.TakeDeferred()
		if !ok || !ctrl.ShouldRebuild(deferred) {
			t.Fatal("expected deferred spec1 to trigger rebuild")
		}
		_ = buildAndPopulate(&ctrl, deferred)

		if b, ok := ctrl.ResolveTag(oldAllOffTag); !ok || b.TargetID != "" || b.Action != auto.MenubarActionOff {
			t.Fatalf("ResolveTag(oldAllOffTag=%d) = (%+v, %v), want global OFF", oldAllOffTag, b, ok)
		}
		if b, ok := ctrl.ResolveTag(oldRepoBOffTag); !ok || b.TargetID != "/work/repoB#2" || b.Action != auto.MenubarActionOff {
			t.Fatalf("ResolveTag(oldRepoBOffTag=%d) = (%+v, %v), want repoB OFF", oldRepoBOffTag, b, ok)
		}
	})

	t.Run("newer_spec_after_close_supersedes_stale_deferred_spec", func(t *testing.T) {
		var ctrl auto.MenubarMenuController
		spec1 := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#1": {ProjectID: "/work/repoA#1", RepoName: "repoA", LineState: auto.LineOff},
		}), now)
		_ = ctrl.ShouldRebuild(spec1)
		_ = buildAndPopulate(&ctrl, spec1)

		ctrl.MenuWillOpen()
		stale := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#1": {ProjectID: "/work/repoA#1", RepoName: "repoA", LineState: auto.LinePause},
		}), now)
		_ = ctrl.ShouldRebuild(stale)
		_ = ctrl.MenuDidClose()

		newer := auto.BuildMenubarMenuSpec(auto.AggregateMenubarProjects(map[string]auto.MenubarProjectState{
			"/work/repoA#1": {ProjectID: "/work/repoA#1", RepoName: "repoA", LineState: auto.LineOn},
		}), now)
		if !ctrl.ShouldRebuild(newer) {
			t.Fatal("expected newer spec after close to rebuild immediately")
		}
		_ = buildAndPopulate(&ctrl, newer)

		if _, ok := ctrl.TakeDeferred(); ok {
			t.Fatal("stale deferred spec must be discarded once superseded by newer rebuild")
		}
	})
}

func runLeafCmdsCollector(cmd tea.Cmd, out chan<- tea.Msg) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				go runLeafCmdsCollector(sub, out)
			}
		}
		return
	}
	out <- msg
}
