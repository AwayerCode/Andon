package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/menubar"
)

func TestMenubar_FormatTitle(t *testing.T) {
	cases := []struct {
		name string
		agg  menubar.Aggregate
		want string
	}{
		{
			name: "empty_idle",
			agg:  menubar.Aggregate{},
			want: "◎",
		},
		{
			name: "all_off_no_blockers",
			agg: menubar.Aggregate{
				StageTotals: []menubar.StageCount{
					{ID: pipeline.StageDesign, Title: "Design", Count: 1},
					{ID: pipeline.StageImplement, Title: "Implement", Count: 3},
					{ID: pipeline.StageVerify, Title: "Verify", Count: 2},
				},
			},
			want: "◎",
		},
		{
			name: "on_idle_no_active_no_verify",
			agg: menubar.Aggregate{
				AnyOn: true,
			},
			want: "◎",
		},
		{
			name: "running_workers_only",
			agg: menubar.Aggregate{
				AnyOn:       true,
				TotalActive: 2,
			},
			want: "● 2▶",
		},
		{
			name: "running_workers_and_verify",
			agg: menubar.Aggregate{
				AnyOn:       true,
				TotalActive: 2,
				StageTotals: []menubar.StageCount{
					{ID: pipeline.StageVerify, Title: "Verify", Count: 1},
				},
			},
			want: "● 2▶ 1◎",
		},
		{
			name: "on_with_verify_pending",
			agg: menubar.Aggregate{
				AnyOn: true,
				StageTotals: []menubar.StageCount{
					{ID: pipeline.StageVerify, Title: "Verify", Count: 3},
				},
			},
			want: "● 3◎",
		},
		{
			name: "blocked_prioritized_with_active",
			agg: menubar.Aggregate{
				AnyOn:        true,
				TotalBlocked: 1,
				TotalActive:  2,
				StageTotals: []menubar.StageCount{
					{ID: pipeline.StageVerify, Title: "Verify", Count: 4},
				},
			},
			want: "● 1! 2▶",
		},
		{
			name: "blocked_only",
			agg: menubar.Aggregate{
				TotalBlocked: 2,
			},
			want: "● 2!",
		},
		{
			name: "scan_error_without_blocked_items",
			agg: menubar.Aggregate{
				AnyOn:       true,
				AnyErr:      true,
				TotalActive: 1,
			},
			want: "● ! 1▶",
		},
		{
			name: "active_verify_worker_not_double_counted_as_pending_verify",
			agg: menubar.AggregateProjects(map[string]menubar.ProjectState{
				"/work/repo#1": {
					ProjectID:     "/work/repo#1",
					RepoName:      "repo",
					RepoRoot:      "/work/repo",
					PID:           1,
					PipelineState: pipeline.PipelineOn,
					StageCounts: []menubar.StageCount{
						{ID: pipeline.StageVerify, Title: "Verify", Count: 1},
					},
					Active: []menubar.WorkerState{
						{IssueNumber: 10, Stage: pipeline.StageVerify},
					},
				},
			}),
			want: "● 1▶",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := menubar.FormatTitle(tc.agg); got != tc.want {
				t.Fatalf("FormatTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMenubar_ProjectSnapshot_StagesBlockedAndNoTaskLogs(t *testing.T) {
	now := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	started := now.Add(-90 * time.Second)

	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/work/andon",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks: []pipeline.Task{
			{
				IssueNumber:     1,
				IssueTitle:      "Draft spec",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageDesign,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     2,
				IssueTitle:      "Implement feature",
				State:           pipeline.StateInProgress,
				Stage:           pipeline.StageImplement,
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerRunning,
			},
			{
				IssueNumber:     3,
				IssueTitle:      "Review PR",
				State:           pipeline.StateInProgress,
				Stage:           pipeline.StageVerify,
				WorkKind:        pipeline.WorkVerifyReview,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     4,
				IssueTitle:      "Merged issue",
				State:           pipeline.StateDone,
				Stage:           pipeline.StageDone,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     5,
				IssueTitle:      "Explicitly blocked",
				State:           pipeline.StateBlocked,
				Stage:           pipeline.StageImplement,
				BlockReason:     "max review rounds",
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     6,
				IssueTitle:      "Inconsistent labels",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageVerify,
				PendingAction:   pipeline.PendingActionBlock,
				BlockReason:     "multiple open PRs",
				SchedulerStatus: pipeline.SchedulerIdle,
			},
		},
	}

	st := menubar.ProjectSnapshot(snap, menubar.ProjectMeta{
		PID:        4242,
		StatusNote: "Pipeline ON — dispatching tasks",
		StartedAt:  map[int]time.Time{2: started},
		Now:        now,
	})

	if st.ProjectID != "/work/andon#4242" || st.RepoName != "andon" || st.DevBranch != "dev" {
		t.Fatalf("unexpected identity metadata: %+v", st)
	}
	if st.PipelineState != pipeline.PipelineOn {
		t.Fatalf("PipelineState = %q, want %q", st.PipelineState, pipeline.PipelineOn)
	}
	if st.StageCount(pipeline.StageDesign) != 1 ||
		st.StageCount(pipeline.StageImplement) != 1 ||
		st.StageCount(pipeline.StageVerify) != 1 ||
		st.StageCount(pipeline.StageDone) != 1 ||
		st.BlockedCount != 2 {
		t.Fatalf("unexpected counts: stageCounts=%+v blocked=%d", st.StageCounts, st.BlockedCount)
	}
	if len(st.Active) != 1 || st.Active[0].IssueNumber != 2 || st.Active[0].Stage != pipeline.StageImplement || !st.Active[0].StartedAt.Equal(started) {
		t.Fatalf("unexpected active workers: %+v", st.Active)
	}
	if len(st.BlockedItems) != 2 || st.BlockedItems[0].IssueNumber != 5 || st.BlockedItems[1].IssueNumber != 6 {
		t.Fatalf("unexpected blocked items: %+v", st.BlockedItems)
	}

	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal ProjectState: %v", err)
	}
	payload := string(raw)
	if strings.Contains(payload, "lastLog") || strings.Contains(payload, "taskLogs") {
		t.Fatalf("IPC payload must never carry TaskLogs/lastLog fields: %s", payload)
	}
}

func TestMenubar_BuildMenuSpec_SingleAndMultiProject(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	t.Run("single_project", func(t *testing.T) {
		agg := menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#101": {
				ProjectID:     "/work/repoA#101",
				RepoName:      "repoA",
				RepoRoot:      "/work/repoA",
				PID:           101,
				PipelineState: pipeline.PipelineOn,
				DevBranch:     "dev",
				Active: []menubar.WorkerState{
					{
						IssueNumber: 42,
						IssueTitle:  "Add menubar observer",
						Stage:       pipeline.StageImplement,
						StartedAt:   now.Add(-125 * time.Second),
					},
				},
				StageCounts: []menubar.StageCount{
					{ID: pipeline.StageDesign, Title: "Design", Count: 1},
					{ID: pipeline.StageImplement, Title: "Implement", Count: 3},
					{ID: pipeline.StageVerify, Title: "Verify", Count: 1},
					{ID: pipeline.StageDone, Title: "Done", Count: 2},
				},
				BlockedCount: 1,
				BlockedItems: []menubar.BlockedItem{
					{IssueNumber: 99, Title: "Broken migration", Reason: "max rounds"},
				},
			},
		})
		spec := menubar.BuildMenuSpec(agg, now)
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
			if it.Kind == menubar.ItemAction && it.Action == menubar.ActionOn && it.Title == "Switch ON" {
				foundOnChecked = it.Checked && it.TargetID == "/work/repoA#101"
			}
			if it.Kind == menubar.ItemInfo && it.Title == "#42 Implement 02:05 · Add menubar observer" && !it.Enabled {
				foundWorker = true
			}
			if it.Kind == menubar.ItemInfo && it.Title == "Design: 1 · Implement: 3 · Verify: 1 · Done: 2 · Blocked: 1" && !it.Enabled {
				foundSummary = true
			}
			if it.Kind == menubar.ItemInfo && strings.Contains(it.Title, "! #99 Broken migration — max rounds") && !it.Enabled {
				foundBlocked = true
			}
		}
		if !foundOnChecked || !foundWorker || !foundSummary || !foundBlocked {
			t.Fatalf("missing expected single-project items: on=%v worker=%v summary=%v blocked=%v items=%+v",
				foundOnChecked, foundWorker, foundSummary, foundBlocked, spec.Items)
		}
	})

	t.Run("multi_project_deterministic_and_disambiguated", func(t *testing.T) {
		agg := menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/tmp/demo#202": {
				ProjectID:     "/tmp/demo#202",
				RepoName:      "demo",
				RepoRoot:      "/tmp/demo",
				PID:           202,
				PipelineState: pipeline.PipelinePause,
				DevBranch:     "dev",
				StageCounts: []menubar.StageCount{
					{ID: pipeline.StageVerify, Title: "Verify", Count: 2},
				},
			},
			"/tmp/demo#101": {
				ProjectID:     "/tmp/demo#101",
				RepoName:      "demo",
				RepoRoot:      "/tmp/demo",
				PID:           101,
				PipelineState: pipeline.PipelineOn,
				DevBranch:     "dev",
				StageCounts: []menubar.StageCount{
					{ID: pipeline.StageVerify, Title: "Verify", Count: 1},
				},
				Active: []menubar.WorkerState{
					{IssueNumber: 7, Stage: pipeline.StageVerify, StartedAt: now.Add(-15 * time.Second)},
				},
			},
		})
		spec := menubar.BuildMenuSpec(agg, now)
		if spec.Title != "● 1▶ 2◎" {
			t.Fatalf("Title = %q, want %q", spec.Title, "● 1▶ 2◎")
		}
		if spec.Items[0].Title != "Andon (2 projects)" {
			t.Fatalf("Header = %q, want %q", spec.Items[0].Title, "Andon (2 projects)")
		}

		var headers []string
		var subTargets []string
		var globalActions []menubar.Action
		for _, it := range spec.Items {
			if it.Kind == menubar.ItemInfo && strings.Contains(it.Title, "demo (pid ") {
				headers = append(headers, it.Title)
			}
			if it.Kind == menubar.ItemSubmenu {
				for _, sub := range it.Subitems {
					if sub.Kind == menubar.ItemAction && sub.Action == menubar.ActionOn {
						subTargets = append(subTargets, sub.TargetID)
					}
				}
			}
			if it.Kind == menubar.ItemAction && it.TargetID == "" {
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

func TestMenubar_ControllerIntegration_ActionsNoLogLeakAndDevBranchGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix domain socket coordination tested on Unix targets")
	}
	_, cfg := setupTestRepo(t)
	cfg.Branches.Dev = "dev"
	cfg.PR.TargetBranch = "dev"

	dir, err := os.MkdirTemp("", "amc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := dir + "/s.sock"

	var (
		onDev     atomic.Bool
		scanCount atomic.Int32
	)
	workerStarted := make(chan struct{}, 4)
	workerCancelled := make(chan struct{}, 4)

	makeIssue := func(num int, title, body string, labels ...string) github.IssueSummary {
		rawLabels := make([]map[string]string, 0, len(labels))
		for _, l := range labels {
			rawLabels = append(rawLabels, map[string]string{"name": l})
		}
		payload, _ := json.Marshal(map[string]any{
			"number": num,
			"title":  title,
			"body":   body,
			"url":    fmt.Sprintf("https://github.com/org/repo/issues/%d", num),
			"state":  "OPEN",
			"labels": rawLabels,
		})
		var iss github.IssueSummary
		_ = json.Unmarshal(payload, &iss)
		return iss
	}

	var mu sync.Mutex
	issues := []github.IssueSummary{
		makeIssue(12, "Implement X", "```yaml\nscope: [\"source/x\"]\ninvariants: [\"ok\"]\nnon_goals: [\"none\"]\nacceptance: [\"ok\"]\n```\n", github.LabelStateReady, github.LabelStageImplement),
		makeIssue(13, "Blocked Y", "```yaml\nscope: [\"source/y\"]\ninvariants: [\"ok\"]\nnon_goals: [\"none\"]\nacceptance: [\"ok\"]\n```\n", github.LabelStateBlocked, github.LabelStageImplement),
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:      cfg,
		Agent:       pipeline.AgentSpec{Name: "demo-agent"},
		MaxParallel: 1,
		Interval:    30 * time.Second,
		CheckBranchFn: func(_ context.Context, _, devBranch string) pipeline.BranchCheck {
			if onDev.Load() {
				return pipeline.BranchCheck{CurrentBranch: devBranch, DevBranch: devBranch, OnDev: true}
			}
			return pipeline.BranchCheck{CurrentBranch: "feat/other", DevBranch: devBranch, OnDev: false}
		},
		ScanFn: func(_ context.Context, scanCfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
			scanCount.Add(1)
			mu.Lock()
			cloned := slices.Clone(issues)
			mu.Unlock()
			return pipeline.EvaluateSnapshot(scanCfg, cloned, nil, opts), nil
		},
		LabelMutator: pipeline.LabelMutatorFunc(func(_ context.Context, _ *shared.Config, issueNum int, newState pipeline.TaskState, newStage pipeline.StageID) error {
			mu.Lock()
			defer mu.Unlock()
			for i := range issues {
				if issues[i].Number == issueNum {
					issues[i] = makeIssue(issueNum, issues[i].Title, issues[i].Body, newState.Label(), newStage.Label())
				}
			}
			return nil
		}),
		ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, logs *pipeline.LogBuffer) error {
			// Emit high-frequency log bursts that must NEVER leak into menubar specs or IPC.
			for i := 0; i < 20; i++ {
				logs.Append(fmt.Sprintf("HIGH_FREQ_SECRET_LOG_LINE_%d", i))
			}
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
	defer func() { _ = ctrl.Close() }()

	drv := newMockMenubarDriver()
	fgStop := make(chan struct{})
	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- menubar.Run(context.Background(), ctrl, menubar.Options{
			Enabled:       true,
			SocketPath:    sockPath,
			DevBranch:     "dev",
			DriverFactory: func() menubar.Driver { return drv },
		}, func(ctx context.Context) error {
			select {
			case <-fgStop:
			case <-ctx.Done():
			}
			return nil
		})
	}()

	select {
	case <-drv.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mock menubar driver to start")
	}

	waitSpec := func(desc string, pred func(menubar.MenuSpec) bool) menubar.MenuSpec {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if spec, ok := drv.lastSpec(); ok && pred(spec) {
				return spec
			}
			time.Sleep(20 * time.Millisecond)
		}
		spec, _ := drv.lastSpec()
		t.Fatalf("timed out waiting for %s; lastSpec=%+v", desc, spec)
		return menubar.MenuSpec{}
	}

	// Wait for initial read-only scan to surface in menubar.
	waitSpec("initial scan counts", func(s menubar.MenuSpec) bool {
		return hasMenuTitleContaining(s, "Implement: 1") && hasMenuTitleContaining(s, "Blocked: 1")
	})

	// 1. Clicking ON while off dev branch must be blocked and reflected in menubar status note.
	drv.triggerClick("", menubar.ActionOn)
	blockedSpec := waitSpec("Blocked ON status note", func(s menubar.MenuSpec) bool {
		return hasMenuTitleContaining(s, "Blocked ON:")
	})
	if len(blockedSpec.Items) == 0 || !strings.Contains(blockedSpec.Items[0].Title, "[OFF]") {
		t.Fatalf("expected header to remain [OFF] when off dev branch, got %+v", blockedSpec.Items)
	}

	// 2. Switch to dev branch and click ON via menubar.
	onDev.Store(true)
	drv.triggerClick("", menubar.ActionOn)
	select {
	case <-workerStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for worker to start on ActionOn")
	}
	activeSpec := waitSpec("active worker on [ON]", func(s menubar.MenuSpec) bool {
		return len(s.Items) > 0 &&
			strings.Contains(s.Items[0].Title, "[ON]") &&
			hasMenuTitleContaining(s, "#12 Implement")
	})
	for _, it := range activeSpec.Items {
		if strings.Contains(it.Title, "HIGH_FREQ_SECRET_LOG_LINE") {
			t.Fatalf("TaskLogs leaked into menubar spec: %q", it.Title)
		}
	}

	// 3. PAUSE via menubar transitions cleanly without cancelling active worker.
	drv.triggerClick("", menubar.ActionPause)
	waitSpec("header [PAUSE]", func(s menubar.MenuSpec) bool {
		return len(s.Items) > 0 && strings.Contains(s.Items[0].Title, "[PAUSE]")
	})
	select {
	case <-workerCancelled:
		t.Fatal("PAUSE must not cancel active worker")
	case <-time.After(50 * time.Millisecond):
	}

	// 4. OFF via menubar cancels active worker immediately.
	drv.triggerClick("", menubar.ActionOff)
	select {
	case <-workerCancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for worker cancellation on ActionOff")
	}
	waitSpec("header [OFF]", func(s menubar.MenuSpec) bool {
		return len(s.Items) > 0 && strings.Contains(s.Items[0].Title, "[OFF]")
	})

	// 5. Refresh via menubar triggers manual scan on Controller.
	prevScans := scanCount.Load()
	drv.triggerClick("", menubar.ActionRefresh)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && scanCount.Load() <= prevScans {
		time.Sleep(20 * time.Millisecond)
	}
	if cur := scanCount.Load(); cur <= prevScans {
		t.Fatalf("expected ActionRefresh to trigger ScanFn (prev=%d cur=%d)", prevScans, cur)
	}

	// 6. Stopping foreground tears down driver and unlinks socket cleanly.
	close(fgStop)
	select {
	case err := <-runErrCh:
		if err != nil {
			t.Fatalf("menubar.Run returned error: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for menubar.Run to exit")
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

func TestMenubar_RunWithDemoController_LifecycleAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix domain socket coordination tested on Unix targets")
	}
	dir, err := os.MkdirTemp("", "am")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := dir + "/s.sock"

	ctrl := pipeline.NewController(context.Background(), pipeline.NewDemoControllerOptions(1, true))
	defer func() { _ = ctrl.Close() }()

	drv := newMockMenubarDriver()
	fgStop := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		errCh <- menubar.Run(context.Background(), ctrl, menubar.Options{
			Enabled:       true,
			SocketPath:    sockPath,
			DevBranch:     "dev",
			DriverFactory: func() menubar.Driver { return drv },
		}, func(ctx context.Context) error {
			select {
			case <-fgStop:
			case <-ctx.Done():
			}
			return nil
		})
	}()

	select {
	case <-drv.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mock menubar driver to start")
	}

	// Click ON via menu bar driver and verify menu spec transitions to ON.
	drv.triggerClick("", menubar.ActionOn)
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
		t.Fatalf("expected menubar spec to reflect [ON], got %+v", spec)
	}

	// Exit foreground and confirm driver stops and socket is unlinked.
	close(fgStop)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("menubar.Run returned error: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for menubar.Run to exit")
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

	sockBefore, statErrBefore := os.Stat(menubar.DefaultSocketPath())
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
		if _, err := os.Stat(menubar.DefaultSocketPath()); err == nil && sockBefore == nil {
			t.Fatalf("--dry-run must not create menubar socket at %s", menubar.DefaultSocketPath())
		}
	}
}

type mockMenubarDriver struct {
	mu      sync.Mutex
	onClick func(targetID string, action menubar.Action)
	specs   []menubar.MenuSpec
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

func (d *mockMenubarDriver) Update(spec menubar.MenuSpec) {
	d.mu.Lock()
	d.specs = append(d.specs, spec)
	d.mu.Unlock()
}

func (d *mockMenubarDriver) SetOnClick(fn func(targetID string, action menubar.Action)) {
	d.mu.Lock()
	d.onClick = fn
	d.mu.Unlock()
}

func (d *mockMenubarDriver) Stop() {
	d.once.Do(func() {
		close(d.stopped)
	})
}

func (d *mockMenubarDriver) triggerClick(targetID string, action menubar.Action) {
	d.mu.Lock()
	fn := d.onClick
	d.mu.Unlock()
	if fn != nil {
		fn(targetID, action)
	}
}

func (d *mockMenubarDriver) lastSpec() (menubar.MenuSpec, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.specs) == 0 {
		return menubar.MenuSpec{}, false
	}
	return d.specs[len(d.specs)-1], true
}

func hasMenuTitleContaining(spec menubar.MenuSpec, substr string) bool {
	for _, it := range spec.Items {
		if strings.Contains(it.Title, substr) {
			return true
		}
	}
	return false
}

func TestMenubar_MenuController_MenuDidCloseAndClickOrdering(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	buildAndPopulate := func(ctrl *menubar.MenuController, spec menubar.MenuSpec) map[string]int {
		ctrl.BeginRebuild(spec)
		tags := make(map[string]int)
		var walk func(items []menubar.MenuItem)
		walk = func(items []menubar.MenuItem) {
			for _, it := range items {
				switch it.Kind {
				case menubar.ItemAction:
					tag := ctrl.BindAction(it.TargetID, it.Action)
					tags[it.TargetID+"|"+string(it.Action)] = tag
				case menubar.ItemSubmenu:
					walk(it.Subitems)
				}
			}
		}
		walk(spec.Items)
		return tags
	}

	t.Run("project_added_while_open_does_not_misroute_old_tag", func(t *testing.T) {
		var ctrl menubar.MenuController
		spec1 := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoB#2": {
				ProjectID:     "/work/repoB#2",
				RepoName:      "repoB",
				RepoRoot:      "/work/repoB",
				PID:           2,
				PipelineState: pipeline.PipelineOn,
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
		spec2 := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#1": {
				ProjectID:     "/work/repoA#1",
				RepoName:      "repoA",
				RepoRoot:      "/work/repoA",
				PID:           1,
				PipelineState: pipeline.PipelineOn,
			},
			"/work/repoB#2": {
				ProjectID:     "/work/repoB#2",
				RepoName:      "repoB",
				RepoRoot:      "/work/repoB",
				PID:           2,
				PipelineState: pipeline.PipelineOn,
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
		if !ok || b.TargetID != "/work/repoB#2" || b.Action != menubar.ActionOff {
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
		if !ok || b.TargetID != "/work/repoB#2" || b.Action != menubar.ActionOff {
			t.Fatalf("post-rebuild ResolveTag(%d) = (%+v, %v), want repoB OFF", oldRepoBOffTag, b, ok)
		}
	})

	t.Run("project_removed_while_open_does_not_drop_all_off_or_removed_project_click", func(t *testing.T) {
		var ctrl menubar.MenuController
		spec2 := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#1": {
				ProjectID:     "/work/repoA#1",
				RepoName:      "repoA",
				RepoRoot:      "/work/repoA",
				PID:           1,
				PipelineState: pipeline.PipelineOn,
			},
			"/work/repoB#2": {
				ProjectID:     "/work/repoB#2",
				RepoName:      "repoB",
				RepoRoot:      "/work/repoB",
				PID:           2,
				PipelineState: pipeline.PipelineOn,
			},
		}), now)
		if !ctrl.ShouldRebuild(spec2) {
			t.Fatal("expected initial spec2 to rebuild")
		}
		tags2 := buildAndPopulate(&ctrl, spec2)
		oldAllOffTag := tags2["|off"]
		oldRepoBOffTag := tags2["/work/repoB#2|off"]

		ctrl.MenuWillOpen()
		spec1 := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#1": {
				ProjectID:     "/work/repoA#1",
				RepoName:      "repoA",
				RepoRoot:      "/work/repoA",
				PID:           1,
				PipelineState: pipeline.PipelineOn,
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

		if b, ok := ctrl.ResolveTag(oldAllOffTag); !ok || b.TargetID != "" || b.Action != menubar.ActionOff {
			t.Fatalf("ResolveTag(oldAllOffTag=%d) = (%+v, %v), want global OFF", oldAllOffTag, b, ok)
		}
		if b, ok := ctrl.ResolveTag(oldRepoBOffTag); !ok || b.TargetID != "/work/repoB#2" || b.Action != menubar.ActionOff {
			t.Fatalf("ResolveTag(oldRepoBOffTag=%d) = (%+v, %v), want repoB OFF", oldRepoBOffTag, b, ok)
		}
	})

	t.Run("newer_spec_after_close_supersedes_stale_deferred_spec", func(t *testing.T) {
		var ctrl menubar.MenuController
		spec1 := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#1": {ProjectID: "/work/repoA#1", RepoName: "repoA", PipelineState: pipeline.PipelineOff},
		}), now)
		_ = ctrl.ShouldRebuild(spec1)
		_ = buildAndPopulate(&ctrl, spec1)

		ctrl.MenuWillOpen()
		stale := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#1": {ProjectID: "/work/repoA#1", RepoName: "repoA", PipelineState: pipeline.PipelinePause},
		}), now)
		_ = ctrl.ShouldRebuild(stale)
		_ = ctrl.MenuDidClose()

		newer := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{
			"/work/repoA#1": {ProjectID: "/work/repoA#1", RepoName: "repoA", PipelineState: pipeline.PipelineOn},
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

func TestMenubar_PurityZeroTUIOrGitOrTaskLogs(t *testing.T) {
	menubarDir := filepath.Join("..", "source", "ui", "menubar")
	entries, err := os.ReadDir(menubarDir)
	if err != nil {
		t.Fatalf("failed reading %s: %v", menubarDir, err)
	}

	forbiddenImports := []string{
		"github.com/AwayerCode/Andon/source/github",
		"github.com/AwayerCode/Andon/source/workspace",
		"github.com/AwayerCode/Andon/source/ui/tui",
		"github.com/charmbracelet/bubbletea",
		"os/exec",
	}

	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		path := filepath.Join(menubarDir, e.Name())
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("failed parsing %s: %v", path, parseErr)
		}
		checked++
		for _, imp := range file.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbiddenImports {
				if impPath == bad {
					t.Errorf("%s imports forbidden package %q; source/ui/menubar must remain a peer observer of source/pipeline.Controller", path, impPath)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel != nil && (sel.Sel.Name == "TaskLogs" || sel.Sel.Name == "ActiveWorkers") {
				t.Errorf("%s references .%s; source/ui/menubar must consume immutable Snapshot only and never access TaskLogs", path, sel.Sel.Name)
			}
			return true
		})
	}
	if checked < 4 {
		t.Fatalf("expected at least 4 Go files in %s, checked %d", menubarDir, checked)
	}
}

func TestMenubar_DynamicStageCounts_3_4_5_Columns(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	const stageTest pipeline.StageID = "test"

	cols3 := []pipeline.ColumnSpec{
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}
	cols5 := []pipeline.ColumnSpec{
		{ID: pipeline.StageDesign, Title: "Design"},
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: stageTest, Title: "Test"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}

	t.Run("three_column_snapshot_and_menu_summary", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/work/repo3",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOn,
			Columns:      cols3,
			Tasks: []pipeline.Task{
				{IssueNumber: 1, IssueTitle: "Impl task", State: pipeline.StateReady, Stage: pipeline.StageImplement},
				{IssueNumber: 2, IssueTitle: "Unmatched stage fallback", State: pipeline.StateReady, Stage: ""},
				{IssueNumber: 3, IssueTitle: "Verify PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify},
				{IssueNumber: 4, IssueTitle: "Done task", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 5, IssueTitle: "Blocked task", State: pipeline.StateBlocked, Stage: "", BlockReason: "missing stage"},
			},
		}
		st := menubar.ProjectSnapshot(snap, menubar.ProjectMeta{PID: 301, Now: now})
		if len(st.StageCounts) != 3 {
			t.Fatalf("expected 3 StageCounts, got %+v", st.StageCounts)
		}
		if st.StageCount(pipeline.StageDesign) != 0 ||
			st.StageCount(pipeline.StageImplement) != 2 ||
			st.StageCount(pipeline.StageVerify) != 1 ||
			st.StageCount(pipeline.StageDone) != 1 ||
			st.BlockedCount != 1 {
			t.Fatalf("unexpected 3-column counts: %+v blocked=%d", st.StageCounts, st.BlockedCount)
		}
		spec := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{st.ProjectID: st}), now)
		if !hasMenuTitleContaining(spec, "Implement: 2 · Verify: 1 · Done: 1 · Blocked: 1") {
			t.Fatalf("expected 3-column summary without Design, got items=%+v", spec.Items)
		}
		if hasMenuTitleContaining(spec, "Design:") {
			t.Fatalf("3-column menu must not include Design count: %+v", spec.Items)
		}
	})

	t.Run("five_column_snapshot_with_custom_test_stage_and_ipc_json", func(t *testing.T) {
		started := now.Add(-65 * time.Second)
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/work/repo5",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOn,
			Columns:      cols5,
			Tasks: []pipeline.Task{
				{IssueNumber: 10, IssueTitle: "Design doc", State: pipeline.StateReady, Stage: pipeline.StageDesign},
				{IssueNumber: 11, IssueTitle: "Implement API", State: pipeline.StateReady, Stage: pipeline.StageImplement},
				{IssueNumber: 12, IssueTitle: "Run E2E suite", State: pipeline.StateInProgress, Stage: stageTest, SchedulerStatus: pipeline.SchedulerRunning},
				{IssueNumber: 13, IssueTitle: "Queued test", State: pipeline.StateReady, Stage: stageTest},
				{IssueNumber: 14, IssueTitle: "Verify PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify},
				{IssueNumber: 15, IssueTitle: "Done item", State: pipeline.StateDone, Stage: pipeline.StageDone},
			},
		}
		st := menubar.ProjectSnapshot(snap, menubar.ProjectMeta{
			PID:       501,
			StartedAt: map[int]time.Time{12: started},
			Now:       now,
		})
		if len(st.StageCounts) != 5 {
			t.Fatalf("expected 5 StageCounts, got %+v", st.StageCounts)
		}
		if st.StageCount(pipeline.StageDesign) != 1 ||
			st.StageCount(pipeline.StageImplement) != 1 ||
			st.StageCount(stageTest) != 2 ||
			st.StageCount(pipeline.StageVerify) != 1 ||
			st.StageCount(pipeline.StageDone) != 1 {
			t.Fatalf("unexpected 5-column counts: %+v", st.StageCounts)
		}
		if len(st.Active) != 1 || st.Active[0].Stage != stageTest {
			t.Fatalf("expected active worker in custom test stage, got %+v", st.Active)
		}

		// JSON round-trip preserves dynamic StageCounts and excludes TaskLogs.
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatalf("marshal 5-column ProjectState: %v", err)
		}
		payload := string(raw)
		if strings.Contains(payload, "taskLogs") || strings.Contains(payload, "lastLog") {
			t.Fatalf("IPC payload must not carry TaskLogs: %s", payload)
		}
		var decoded menubar.ProjectState
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal 5-column ProjectState: %v", err)
		}
		if decoded.StageCount(stageTest) != 2 {
			t.Fatalf("expected decoded test stage count=2, got %+v", decoded.StageCounts)
		}

		spec := menubar.BuildMenuSpec(menubar.AggregateProjects(map[string]menubar.ProjectState{decoded.ProjectID: decoded}), now)
		if spec.Title != "● 1▶ 1◎" {
			t.Fatalf("Title = %q, want %q", spec.Title, "● 1▶ 1◎")
		}
		if !hasMenuTitleContaining(spec, "#12 Test 01:05 · Run E2E suite") {
			t.Fatalf("expected active Test worker line in menu spec: %+v", spec.Items)
		}
		if !hasMenuTitleContaining(spec, "Design: 1 · Implement: 1 · Test: 2 · Verify: 1 · Done: 1 · Blocked: 0") {
			t.Fatalf("expected 5-column summary line in menu spec: %+v", spec.Items)
		}
	})

	t.Run("mixed_3_and_5_column_multi_project_aggregate", func(t *testing.T) {
		st3 := menubar.ProjectSnapshot(pipeline.Snapshot{
			RepoRoot: "/work/alpha",
			Pipeline: pipeline.PipelineOn,
			Columns:  cols3,
			Tasks: []pipeline.Task{
				{IssueNumber: 1, State: pipeline.StateReady, Stage: pipeline.StageImplement},
				{IssueNumber: 2, State: pipeline.StateInProgress, Stage: pipeline.StageVerify},
			},
		}, menubar.ProjectMeta{PID: 10, Now: now})
		st5 := menubar.ProjectSnapshot(pipeline.Snapshot{
			RepoRoot: "/work/beta",
			Pipeline: pipeline.PipelineOn,
			Columns:  cols5,
			Tasks: []pipeline.Task{
				{IssueNumber: 3, State: pipeline.StateReady, Stage: pipeline.StageDesign},
				{IssueNumber: 4, State: pipeline.StateReady, Stage: stageTest},
				{IssueNumber: 5, State: pipeline.StateInProgress, Stage: pipeline.StageVerify},
			},
		}, menubar.ProjectMeta{PID: 20, Now: now})

		agg := menubar.AggregateProjects(map[string]menubar.ProjectState{
			st3.ProjectID: st3,
			st5.ProjectID: st5,
		})
		if agg.StageTotal(pipeline.StageDesign) != 1 ||
			agg.StageTotal(pipeline.StageImplement) != 1 ||
			agg.StageTotal(stageTest) != 1 ||
			agg.StageTotal(pipeline.StageVerify) != 2 {
			t.Fatalf("unexpected mixed aggregate StageTotals: %+v", agg.StageTotals)
		}
		spec := menubar.BuildMenuSpec(agg, now)
		if spec.Title != "● 2◎" {
			t.Fatalf("Title = %q, want %q", spec.Title, "● 2◎")
		}
		if !hasMenuTitleContaining(spec, "Implement: 1 · Verify: 1 · Done: 0 · Blocked: 0") ||
			!hasMenuTitleContaining(spec, "Design: 1 · Implement: 0 · Test: 1 · Verify: 1 · Done: 0 · Blocked: 0") {
			t.Fatalf("expected per-project dynamic summaries in multi-project menu: %+v", spec.Items)
		}
	})

	t.Run("zero_hardcoded_stage_switch_in_menubar", func(t *testing.T) {
		menubarDir := filepath.Join("..", "source", "ui", "menubar")
		fset := token.NewFileSet()
		for _, name := range []string{"menubar_state.go", "menubar_ipc.go"} {
			path := filepath.Join(menubarDir, name)
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sw, ok := n.(*ast.SwitchStmt)
				if !ok {
					return true
				}
				ast.Inspect(sw, func(inner ast.Node) bool {
					sel, ok := inner.(*ast.SelectorExpr)
					if !ok || sel.Sel == nil {
						return true
					}
					switch sel.Sel.Name {
					case "StageDesign", "StageImplement", "StageVerify", "StageDone":
						t.Errorf("%s contains hardcoded stage switch case referencing %s at %s", path, sel.Sel.Name, fset.Position(sel.Pos()))
					}
					return true
				})
				return true
			})
		}
	})
}
