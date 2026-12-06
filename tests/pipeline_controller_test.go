package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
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
)

// simGitHub is a deterministic, thread-safe in-memory GitHub repository fixture
// that evaluates live snapshots through the REAL pipeline.EvaluateSnapshot engine.
type simGitHub struct {
	mu     sync.Mutex
	cfg    *shared.Config
	issues map[int]*simIssue
	prs    map[int]*github.PRSummary

	labelMutations []simLabelMutation
	scanCalls      int
	nextPR         int
}

type simIssue struct {
	number int
	title  string
	body   string
	url    string
	state  string
	labels []string
}

type simLabelMutation struct {
	IssueNum int
	NewState pipeline.TaskState
	NewStage pipeline.StageID
}

func newSimGitHub() *simGitHub {
	cfg := &shared.Config{
		RepoRoot: "/sim/repo",
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev", RequiredKeys: slices.Clone(shared.DefaultPRRequiredKeys)},
		Issue:    shared.IssueConfig{RequiredKeys: slices.Clone(shared.DefaultIssueRequiredKeys)},
	}
	return &simGitHub{
		cfg:    cfg,
		issues: make(map[int]*simIssue),
		prs:    make(map[int]*github.PRSummary),
		nextPR: 100,
	}
}

func (s *simGitHub) addIssue(num int, title, body string, labels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issues[num] = &simIssue{
		number: num,
		title:  title,
		body:   body,
		url:    fmt.Sprintf("https://github.com/org/repo/issues/%d", num),
		state:  "OPEN",
		labels: slices.Clone(labels),
	}
}

func (s *simGitHub) setIssueBody(num int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if iss, ok := s.issues[num]; ok {
		iss.body = body
	}
}

func (s *simGitHub) setIssueLabelsDirect(num int, labels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if iss, ok := s.issues[num]; ok {
		iss.labels = slices.Clone(labels)
	}
}

func (s *simGitHub) getIssueLabels(num int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if iss, ok := s.issues[num]; ok {
		return slices.Clone(iss.labels)
	}
	return nil
}

func (s *simGitHub) mutations() []simLabelMutation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.labelMutations)
}

func (s *simGitHub) createPR(issueNum int, headOID string, draft bool, checks []github.StatusCheckRecord) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextPR++
	prNum := s.nextPR
	s.prs[prNum] = &github.PRSummary{
		Number:            prNum,
		Title:             fmt.Sprintf("PR for #%d", issueNum),
		Body:              testPRContractBody(fmt.Sprintf("%d", issueNum)),
		URL:               fmt.Sprintf("https://github.com/org/repo/pull/%d", prNum),
		State:             "OPEN",
		IsDraft:           draft,
		BaseRefName:       "dev",
		HeadRefName:       fmt.Sprintf("feat/issue-%d", issueNum),
		HeadRefOID:        headOID,
		StatusCheckRollup: slices.Clone(checks),
	}
	return prNum
}

func (s *simGitHub) updatePR(prNum int, fn func(p *github.PRSummary)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.prs[prNum]; ok {
		fn(p)
	}
}

func (s *simGitHub) closeIssueAndPR(issueNum, prNum int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if iss, ok := s.issues[issueNum]; ok {
		iss.state = "CLOSED"
	}
	if p, ok := s.prs[prNum]; ok {
		p.State = "MERGED"
	}
}

func (s *simGitHub) scanFn() pipeline.ScanFunc {
	return func(_ context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.scanCalls++

		var issues []github.IssueSummary
		for _, iss := range s.issues {
			if iss.state != "OPEN" {
				continue
			}
			rawLabels := make([]map[string]string, 0, len(iss.labels))
			for _, l := range iss.labels {
				rawLabels = append(rawLabels, map[string]string{"name": l})
			}
			b, _ := json.Marshal(map[string]any{
				"number": iss.number,
				"title":  iss.title,
				"body":   iss.body,
				"url":    iss.url,
				"state":  iss.state,
				"labels": rawLabels,
			})
			var gs github.IssueSummary
			_ = json.Unmarshal(b, &gs)
			issues = append(issues, gs)
		}

		var prs []github.PRSummary
		for _, p := range s.prs {
			if p.State != "OPEN" {
				continue
			}
			cp := *p
			cp.Reviews = slices.Clone(p.Reviews)
			cp.Comments = slices.Clone(p.Comments)
			cp.StatusCheckRollup = slices.Clone(p.StatusCheckRollup)
			prs = append(prs, cp)
		}

		return pipeline.EvaluateSnapshot(cfg, issues, prs, opts), nil
	}
}

func (s *simGitHub) applyLabelsWithCurrent(issueNum int, currentLabels []string, newState pipeline.TaskState, newStage pipeline.StageID) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.labelMutations = append(s.labelMutations, simLabelMutation{
		IssueNum: issueNum,
		NewState: newState,
		NewStage: newStage,
	})
	iss, ok := s.issues[issueNum]
	if !ok {
		return nil, nil
	}
	actualBefore := slices.Clone(iss.labels)
	plan, err := github.PlanIssueLabelTransition(issueNum, currentLabels, newState.Label(), newStage.Label())
	if err != nil {
		return actualBefore, err
	}
	removeSet := make(map[string]bool, len(plan.Remove))
	for _, r := range plan.Remove {
		removeSet[strings.ToLower(r)] = true
	}
	var updated []string
	for _, l := range iss.labels {
		if !removeSet[strings.ToLower(l)] {
			updated = append(updated, l)
		}
	}
	updated = append(updated, plan.Add...)
	iss.labels = updated
	return actualBefore, nil
}

func (s *simGitHub) mutator() pipeline.LabelMutator {
	return pipeline.LabelMutatorFunc(func(_ context.Context, _ *shared.Config, issueNum int, newState pipeline.TaskState, newStage pipeline.StageID) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.labelMutations = append(s.labelMutations, simLabelMutation{
			IssueNum: issueNum,
			NewState: newState,
			NewStage: newStage,
		})
		iss, ok := s.issues[issueNum]
		if !ok {
			return nil
		}
		plan, err := github.PlanIssueLabelTransition(issueNum, iss.labels, newState.Label(), newStage.Label())
		if err != nil {
			return err
		}
		removeSet := make(map[string]bool, len(plan.Remove))
		for _, r := range plan.Remove {
			removeSet[strings.ToLower(r)] = true
		}
		var updated []string
		for _, l := range iss.labels {
			if !removeSet[strings.ToLower(l)] {
				updated = append(updated, l)
			}
		}
		updated = append(updated, plan.Add...)
		iss.labels = updated
		return nil
	})
}

func waitPipelineUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, desc)
}

func simOnDevCheck(_ context.Context, _, devBranch string) pipeline.BranchCheck {
	return pipeline.BranchCheck{CurrentBranch: devBranch, DevBranch: devBranch, OnDev: true}
}

func greenCIChecks() []github.StatusCheckRecord {
	return []github.StatusCheckRecord{{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS"}}
}

func pendingCIChecks() []github.StatusCheckRecord {
	return []github.StatusCheckRecord{{Name: "test", Status: "IN_PROGRESS"}}
}

func failedCIChecks() []github.StatusCheckRecord {
	return []github.StatusCheckRecord{{Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}}
}

func TestPipelineController_FullLifecycleHappyPath(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(1, "End-to-end feature", "Rough draft without contract", github.LabelStateReady, github.LabelStageDesign)

	var (
		mu             sync.Mutex
		executedKinds  []pipeline.WorkKind
		createdPRNum   int
		reviewCount    int
		ciPendingHitCh = make(chan struct{}, 1)
	)

	execFn := func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, logs *pipeline.LogBuffer) error {
		mu.Lock()
		executedKinds = append(executedKinds, task.WorkKind)
		mu.Unlock()
		logs.Append(fmt.Sprintf("running %s for #%d", task.WorkKind, task.IssueNumber))

		switch task.WorkKind {
		case pipeline.WorkDesign:
			// Verify Controller transitioned state:ready -> state:in-progress BEFORE invoking ExecFunc.
			lbls := sim.getIssueLabels(1)
			if !slices.Contains(lbls, github.LabelStateInProgress) {
				return fmt.Errorf("expected state:in-progress before Design execution, got %v", lbls)
			}
			sim.setIssueBody(1, testIssueContractBody("source/pipeline"))
			return nil

		case pipeline.WorkImplementInitial:
			// Create PR with pending CI: Verify Review runs immediately in parallel with CI.
			prNum := sim.createPR(1, "sha-v1", false, pendingCIChecks())
			mu.Lock()
			createdPRNum = prNum
			mu.Unlock()
			return nil

		case pipeline.WorkVerifyReview:
			mu.Lock()
			reviewCount++
			round := reviewCount
			prNum := createdPRNum
			mu.Unlock()
			if round == 1 {
				// First review requests changes on sha-v1 while CI is still pending.
				sim.updatePR(prNum, func(p *github.PRSummary) {
					p.Reviews = append(p.Reviews, github.ReviewRecord{
						State:       "CHANGES_REQUESTED",
						Body:        "REQUEST_CHANGES\nPlease add regression test.",
						SubmittedAt: "2026-01-01T00:01:00Z",
						Commit:      &github.ReviewCommit{OID: p.HeadRefOID},
					})
				})
			} else {
				// Second review approves sha-v2 while CI is still pending; Verify must hold in Waiting until CI turns green.
				sim.updatePR(prNum, func(p *github.PRSummary) {
					p.ReviewDecision = "APPROVED"
					p.Reviews = append(p.Reviews, github.ReviewRecord{
						State:       "APPROVED",
						Body:        "APPROVE",
						SubmittedAt: "2026-01-01T00:02:00Z",
						Commit:      &github.ReviewCommit{OID: p.HeadRefOID},
					})
				})
			}
			return nil

		case pipeline.WorkImplementRework:
			mu.Lock()
			prNum := createdPRNum
			mu.Unlock()
			sim.updatePR(prNum, func(p *github.PRSummary) {
				p.HeadRefOID = "sha-v2"
				p.StatusCheckRollup = pendingCIChecks()
			})
			return nil

		case pipeline.WorkVerifyCloseout:
			mu.Lock()
			prNum := createdPRNum
			mu.Unlock()
			sim.closeIssueAndPR(1, prNum)
			return nil
		}
		return fmt.Errorf("unexpected workKind %q", task.WorkKind)
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		Agent:             pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:       2,
		Interval:          5 * time.Second,
		MaxRounds:         3,
		TransientBackoffs: []time.Duration{},
		ScanFn:            sim.scanFn(),
		ExecFn:            execFn,
		LabelMutator:      sim.mutator(),
		CheckBranchFn:     simOnDevCheck,
	})
	defer ctrl.Close()

	subCh, unsub := ctrl.Subscribe()
	defer unsub()

	// Wait for initial Off scan; verify zero mutations while Off.
	waitPipelineUntil(t, 2*time.Second, "initial Off snapshot", func() bool {
		snap := ctrl.Snapshot()
		return snap.Pipeline == pipeline.PipelineOff && len(snap.Tasks) == 1 && snap.Tasks[0].Stage == pipeline.StageDesign
	})
	if len(sim.mutations()) != 0 {
		t.Fatalf("expected 0 label mutations while Off, got %+v", sim.mutations())
	}

	// Start pipeline -> Design -> Implement -> Review(pending CI, REQUEST_CHANGES) -> Rework -> Review(pending CI, APPROVE) -> Verify Waiting on pending CI.
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	waitPipelineUntil(t, 3*time.Second, "approved task reaches Verify Waiting on pending CI", func() bool {
		snap := ctrl.Snapshot()
		if len(snap.Tasks) != 1 {
			return false
		}
		task := snap.Tasks[0]
		if task.Stage == pipeline.StageVerify && task.SchedulerStatus == pipeline.SchedulerWaiting {
			select {
			case ciPendingHitCh <- struct{}{}:
			default:
			}
			return true
		}
		return false
	})
	<-ciPendingHitCh

	// Turn CI green and refresh -> Closeout -> Done!
	mu.Lock()
	prNum := createdPRNum
	mu.Unlock()
	sim.updatePR(prNum, func(p *github.PRSummary) {
		p.StatusCheckRollup = greenCIChecks()
	})
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}

	waitPipelineUntil(t, 4*time.Second, "task reaches session Done archive", func() bool {
		snap := ctrl.Snapshot()
		if len(snap.Tasks) != 1 {
			return false
		}
		return snap.Tasks[0].State == pipeline.StateDone && snap.Tasks[0].Stage == pipeline.StageDone
	})

	// Verify exact stage execution order across full lifecycle.
	mu.Lock()
	gotKinds := slices.Clone(executedKinds)
	mu.Unlock()
	wantKinds := []pipeline.WorkKind{
		pipeline.WorkDesign,
		pipeline.WorkImplementInitial,
		pipeline.WorkVerifyReview,
		pipeline.WorkImplementRework,
		pipeline.WorkVerifyReview,
		pipeline.WorkVerifyCloseout,
	}
	if !slices.Equal(gotKinds, wantKinds) {
		t.Fatalf("executed WorkKinds = %v, want %v", gotKinds, wantKinds)
	}

	// Verify final persisted GitHub labels are state:done + stage:done.
	finalLabels := sim.getIssueLabels(1)
	if !slices.Contains(finalLabels, github.LabelStateDone) || !slices.Contains(finalLabels, github.LabelStageDone) {
		t.Fatalf("expected final labels state:done + stage:done, got %v", finalLabels)
	}

	// Verify TaskLogs captured progress and Subscribe delivered coalesced snapshots.
	logs := ctrl.TaskLogs(1)
	if len(logs) == 0 {
		t.Fatal("expected non-empty TaskLogs for Issue #1")
	}
	select {
	case snap := <-subCh:
		if snap.RepoRoot != "/sim/repo" {
			t.Fatalf("unexpected subscriber snapshot: %+v", snap)
		}
	case <-time.After(time.Second):
		t.Fatal("expected subscriber to receive at least one Snapshot")
	}

	// Verify Snapshot immutability (mutating returned snapshot does not affect Controller).
	s1 := ctrl.Snapshot()
	s1.Tasks[0].IssueTitle = "MUTATED"
	if ctrl.Snapshot().Tasks[0].IssueTitle == "MUTATED" {
		t.Fatal("Controller.Snapshot() leaked mutable slice reference")
	}
}

func TestPipelineController_ConsistencyDriftAndOffReadOnly(t *testing.T) {
	sim := newSimGitHub()
	// Drifted issue: stage:verify with 0 open PRs -> Scan flags PendingActionBlock.
	sim.addIssue(10, "Drifted verify task", testIssueContractBody("source/a"), github.LabelStateInProgress, github.LabelStageVerify)

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config: sim.cfg,
		Agent:  pipeline.AgentSpec{Name: "sim-agent"},
		ScanFn: sim.scanFn(),
		ExecFn: func(context.Context, *shared.Config, pipeline.AgentSpec, pipeline.Task, bool, *pipeline.LogBuffer) error {
			return nil
		},
		LabelMutator:  sim.mutator(),
		CheckBranchFn: simOnDevCheck,
	})
	defer ctrl.Close()

	// Refresh multiple times while Off -> must NEVER mutate GitHub labels.
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	snap := ctrl.Snapshot()
	if len(snap.Tasks) != 1 || snap.Tasks[0].PendingAction != pipeline.PendingActionBlock {
		t.Fatalf("expected PendingActionBlock in Off snapshot, got %+v", snap.Tasks)
	}
	if len(sim.mutations()) != 0 {
		t.Fatalf("Off mode must never mutate GitHub labels, got %+v", sim.mutations())
	}

	// Turn On -> consistency drift persists state:blocked (preserving stage:verify).
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}
	waitPipelineUntil(t, 2*time.Second, "drifted task persisted as state:blocked", func() bool {
		lbls := sim.getIssueLabels(10)
		return slices.Contains(lbls, github.LabelStateBlocked) && slices.Contains(lbls, github.LabelStageVerify)
	})
}

func TestPipelineController_BranchGateAndSwitchToDevAndStart(t *testing.T) {
	sim := newSimGitHub()
	onDev := false
	dirty := true
	switched := false

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config: sim.cfg,
		Agent:  pipeline.AgentSpec{Name: "sim-agent"},
		ScanFn: sim.scanFn(),
		ExecFn: func(context.Context, *shared.Config, pipeline.AgentSpec, pipeline.Task, bool, *pipeline.LogBuffer) error {
			return nil
		},
		LabelMutator: sim.mutator(),
		CheckBranchFn: func(_ context.Context, _, devBranch string) pipeline.BranchCheck {
			cur := "feat/other"
			if onDev {
				cur = devBranch
			}
			return pipeline.BranchCheck{CurrentBranch: cur, DevBranch: devBranch, OnDev: onDev, Dirty: dirty}
		},
		SwitchBranchFn: func(_ context.Context, _, _ string) error {
			switched = true
			onDev = true
			return nil
		},
	})
	defer ctrl.Close()

	// SetPipelineState(On) fails with BranchMismatchError when not on dev.
	err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn)
	var bmErr *pipeline.BranchMismatchError
	if !errors.As(err, &bmErr) || bmErr.Check.CurrentBranch != "feat/other" {
		t.Fatalf("expected *BranchMismatchError, got %v", err)
	}
	if ctrl.Snapshot().Pipeline != pipeline.PipelineOff {
		t.Fatalf("expected PipelineOff after branch rejection, got %q", ctrl.Snapshot().Pipeline)
	}

	// Dirty working tree blocks SwitchToDevAndStart.
	if err := ctrl.SwitchToDevAndStart(context.Background()); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("expected dirty error from SwitchToDevAndStart, got %v", err)
	}
	if switched {
		t.Fatal("SwitchBranchFn should not be called when working tree is dirty")
	}

	// Clean working tree allows SwitchToDevAndStart to switch and enter On.
	dirty = false
	if err := ctrl.SwitchToDevAndStart(context.Background()); err != nil {
		t.Fatalf("SwitchToDevAndStart failed: %v", err)
	}
	if !switched || ctrl.Snapshot().Pipeline != pipeline.PipelineOn {
		t.Fatalf("expected switched=true and PipelineOn, got switched=%v state=%q", switched, ctrl.Snapshot().Pipeline)
	}
}

func TestPipelineController_PauseDrainsAndPersistsWithoutNewDispatches(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(10, "First task", testIssueContractBody("source/a"), github.LabelStateReady, github.LabelStageImplement)
	sim.addIssue(11, "Queued second task", testIssueContractBody("source/b"), github.LabelStateReady, github.LabelStageImplement)

	workerStarted := make(chan struct{})
	releaseWorker := make(chan struct{})
	var (
		mu       sync.Mutex
		launched []int
	)

	var workerStartedOnce sync.Once
	execFn := func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
		mu.Lock()
		launched = append(launched, task.IssueNumber)
		mu.Unlock()
		switch task.WorkKind {
		case pipeline.WorkImplementInitial:
			if task.IssueNumber == 10 {
				workerStartedOnce.Do(func() { close(workerStarted) })
				select {
				case <-releaseWorker:
					sim.createPR(10, "sha-10", false, pendingCIChecks())
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			sim.createPR(task.IssueNumber, "sha-11", false, pendingCIChecks())
			return nil
		case pipeline.WorkVerifyReview:
			// Approve PR #10 while CI is still pending so it waits in SchedulerWaiting and frees the slot for #11.
			sim.updatePR(task.PRNumber, func(p *github.PRSummary) {
				p.ReviewDecision = "APPROVED"
				p.Reviews = append(p.Reviews, github.ReviewRecord{
					State:       "APPROVED",
					Body:        "APPROVE",
					SubmittedAt: "2026-01-01T00:02:00Z",
					Commit:      &github.ReviewCommit{OID: p.HeadRefOID},
				})
			})
			return nil
		}
		return nil
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		Agent:             pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:       1, // only #10 launches initially; #11 stays queued
		Interval:          5 * time.Second,
		TransientBackoffs: []time.Duration{},
		ScanFn:            sim.scanFn(),
		ExecFn:            execFn,
		LabelMutator:      sim.mutator(),
		CheckBranchFn:     simOnDevCheck,
	})
	defer ctrl.Close()

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	select {
	case <-workerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for #10 worker to start")
	}

	// Switch to Pause while #10 is running.
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelinePause); err != nil {
		t.Fatalf("SetPipelineState(Pause) failed: %v", err)
	}
	if ctrl.Snapshot().Pipeline != pipeline.PipelinePause {
		t.Fatalf("expected PipelinePause, got %q", ctrl.Snapshot().Pipeline)
	}

	// Release #10 so it finishes naturally during Pause.
	close(releaseWorker)

	// #10's verified label advance (stage:implement -> stage:verify) MUST be persisted during Pause!
	waitPipelineUntil(t, 2*time.Second, "#10 advances to stage:verify during Pause", func() bool {
		lbls := sim.getIssueLabels(10)
		return slices.Contains(lbls, github.LabelStageVerify) && slices.Contains(lbls, github.LabelStateInProgress)
	})

	// Give a brief settle window and confirm queued #11 was NEVER dispatched during Pause.
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	gotLaunched := slices.Clone(launched)
	mu.Unlock()
	if !slices.Equal(gotLaunched, []int{10}) {
		t.Fatalf("expected only [#10] launched during Pause, got %v", gotLaunched)
	}

	// Resuming Pause -> On dispatches queued #11.
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) resume failed: %v", err)
	}
	waitPipelineUntil(t, 2*time.Second, "#11 dispatched after resuming On", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(launched, 11)
	})
}

func TestPipelineController_OffTerminatesGracefullyUnder3s(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(20, "Long running task", testIssueContractBody("source/a"), github.LabelStateReady, github.LabelStageImplement)

	workerStarted := make(chan struct{})
	var workerExited atomic.Bool

	execFn := func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
		close(workerStarted)
		defer workerExited.Store(true)
		if runtime.GOOS != "windows" {
			// Exercise a real child process that catches SIGTERM cleanly.
			cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30")
			_ = cmd.Run()
			return ctx.Err()
		}
		<-ctx.Done()
		return ctx.Err()
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:              sim.cfg,
		Agent:               pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:         1,
		ManualShutdownGrace: 2 * time.Second,
		TransientBackoffs:   []time.Duration{},
		ScanFn:              sim.scanFn(),
		ExecFn:              execFn,
		LabelMutator:        sim.mutator(),
		CheckBranchFn:       simOnDevCheck,
	})
	defer ctrl.Close()

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}
	select {
	case <-workerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker to start")
	}

	startOff := time.Now()
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOff); err != nil {
		t.Fatalf("SetPipelineState(Off) failed: %v", err)
	}
	elapsed := time.Since(startOff)
	if elapsed > 3*time.Second {
		t.Fatalf("Pipeline Off took %s, expected <= 3s", elapsed)
	}
	if !workerExited.Load() {
		t.Fatal("expected worker goroutine to have exited before SetPipelineState(Off) returned")
	}
	// Manual Off must NEVER mark the stopped issue state:blocked.
	time.Sleep(50 * time.Millisecond)
	if slices.Contains(sim.getIssueLabels(20), github.LabelStateBlocked) {
		t.Fatalf("manual Off must not mark task state:blocked; labels=%v", sim.getIssueLabels(20))
	}
}

func TestPipelineController_ZeroProgressExitsMarkBlockedAndSurfaceWIP(t *testing.T) {
	t.Run("DesignZeroProgress", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(30, "Silent design", "draft without contract", github.LabelStateReady, github.LabelStageDesign)

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			ExecFn: func(context.Context, *shared.Config, pipeline.AgentSpec, pipeline.Task, bool, *pipeline.LogBuffer) error {
				return nil
			}, // exit 0, no artifact!
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}
		waitPipelineUntil(t, 2*time.Second, "design zero-progress marked state:error", func() bool {
			lbls := sim.getIssueLabels(30)
			return slices.Contains(lbls, github.LabelStateError) && slices.Contains(lbls, github.LabelStageDesign)
		})
	})

	t.Run("ImplementZeroProgressSurfacesWIP", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(31, "Silent implement", testIssueContractBody("source/x"), github.LabelStateReady, github.LabelStageImplement)

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			ExecFn: func(context.Context, *shared.Config, pipeline.AgentSpec, pipeline.Task, bool, *pipeline.LogBuffer) error {
				return nil
			}, // exit 0, no PR!
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
			InspectWIPFn: func(_ context.Context, _ string, issueNum int, _ string) *pipeline.WorktreeWIP {
				return &pipeline.WorktreeWIP{
					Path:            pipeline.TaskWorktreePath(issueNum),
					Branch:          fmt.Sprintf("feat/issue-%d", issueNum),
					DirtyFiles:      2,
					UnpushedCommits: 1,
				}
			},
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}
		waitPipelineUntil(t, 2*time.Second, "implement zero-progress marked state:error with WIP", func() bool {
			lbls := sim.getIssueLabels(31)
			wip := ctrl.TaskWIP(31)
			return slices.Contains(lbls, github.LabelStateError) && wip != nil && wip.DirtyFiles == 2 && wip.UnpushedCommits == 1
		})
	})

	t.Run("VerifyReviewZeroProgressVsConcurrentExternalPush", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(32, "Silent review", testIssueContractBody("source/r1"), github.LabelStateInProgress, github.LabelStageVerify)
		sim.createPR(32, "sha-r1", false, greenCIChecks())

		sim.addIssue(33, "External push during review", testIssueContractBody("source/r2"), github.LabelStateInProgress, github.LabelStageVerify)
		pr33 := sim.createPR(33, "sha-r2-old", false, greenCIChecks())

		var review33Calls atomic.Int32
		execFn := func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			switch task.IssueNumber {
			case 32:
				// Exit 0 without posting any review on sha-r1 -> must block!
				return nil
			case 33:
				n := review33Calls.Add(1)
				if n == 1 {
					// Simulate external human push during review without posting a review on old SHA.
					sim.updatePR(pr33, func(p *github.PRSummary) {
						p.HeadRefOID = "sha-r2-new"
					})
					return nil
				}
				// Second review approves the new SHA!
				sim.updatePR(pr33, func(p *github.PRSummary) {
					p.ReviewDecision = "APPROVED"
					p.Reviews = append(p.Reviews, github.ReviewRecord{
						State:       "APPROVED",
						Body:        "APPROVE",
						SubmittedAt: "2026-01-01T00:05:00Z",
						Commit:      &github.ReviewCommit{OID: p.HeadRefOID},
					})
				})
				return nil
			}
			return nil
		}

		autoCloseFalse := false
		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       2,
			AutoClose:         &autoCloseFalse,
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			ExecFn:            execFn,
			LabelMutator:      sim.mutator(),
			CheckBranchFn:     simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}
		// #32 marked state:error for zero-progress review; #33 naturally continued onto sha-r2-new and got APPROVED (Waiting since autoClose=false).
		waitPipelineUntil(t, 3*time.Second, "#32 errored and #33 approved on new HEAD", func() bool {
			errored32 := slices.Contains(sim.getIssueLabels(32), github.LabelStateError)
			snap := ctrl.Snapshot()
			approved33 := false
			for _, tk := range snap.Tasks {
				if tk.IssueNumber == 33 && tk.WorkKind == pipeline.WorkVerifyCloseout && tk.SchedulerStatus == pipeline.SchedulerWaiting {
					approved33 = true
				}
			}
			return errored32 && approved33 && review33Calls.Load() >= 2
		})
	})
}

func TestPipelineController_DualReworkLimitAndOffOnReset(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(40, "Flaky CI rework loop", testIssueContractBody("source/flaky"), github.LabelStateInProgress, github.LabelStageVerify)
	prNum := sim.createPR(40, "sha-0", false, failedCIChecks())

	var reworkCount atomic.Int32
	execFn := func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
		if task.WorkKind != pipeline.WorkImplementRework {
			return fmt.Errorf("unexpected workKind %s", task.WorkKind)
		}
		n := reworkCount.Add(1)
		// Each rework pushes a new commit, yet CI keeps failing (ReviewRounds stays 0!).
		sim.updatePR(prNum, func(p *github.PRSummary) {
			p.HeadRefOID = fmt.Sprintf("sha-%d", n)
			p.StatusCheckRollup = failedCIChecks()
		})
		return nil
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		Agent:             pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:       1,
		MaxRounds:         2, // dual rework limit = 2
		TransientBackoffs: []time.Duration{},
		ScanFn:            sim.scanFn(),
		ExecFn:            execFn,
		LabelMutator:      sim.mutator(),
		CheckBranchFn:     simOnDevCheck,
	})
	defer ctrl.Close()

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatal(err)
	}

	// After 2 rework pushes with continuing CI failure, in-memory rework limit (2/2) blocks Issue #40!
	waitPipelineUntil(t, 3*time.Second, "dual rework limit marks #40 state:blocked", func() bool {
		return slices.Contains(sim.getIssueLabels(40), github.LabelStateBlocked)
	})
	if got := reworkCount.Load(); got != 2 {
		t.Fatalf("expected exactly 2 rework attempts before blocking, got %d", got)
	}

	// Off -> On resets in-memory rework counters ONLY and MUST NEVER unblock persisted state:blocked!
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOff); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if !slices.Contains(sim.getIssueLabels(40), github.LabelStateBlocked) {
		t.Fatalf("Off -> On must NEVER unblock persisted state:blocked; labels=%v", sim.getIssueLabels(40))
	}
	if got := reworkCount.Load(); got != 2 {
		t.Fatalf("expected no rework launched while still state:blocked, got %d", got)
	}

	// Human recovers state:blocked -> state:ready on GitHub -> counter was reset so rework resumes!
	sim.setIssueLabelsDirect(40, github.LabelStateReady, github.LabelStageImplement)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitPipelineUntil(t, 3*time.Second, "human recovery resumes rework after counter reset", func() bool {
		return reworkCount.Load() >= 3
	})
}

func TestPipelineController_WatchdogsAndTransientRetries(t *testing.T) {
	t.Run("IdleStallWatchdog", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(50, "Silent stalled worker", "draft body without contract", github.LabelStateReady, github.LabelStageDesign)

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:               sim.cfg,
			Agent:                pipeline.AgentSpec{Name: "sim-agent"},
			StageTimeout:         5 * time.Second,
			StageTimeoutExplicit: true,
			IdleTimeout:          50 * time.Millisecond,
			IdleTimeoutExplicit:  true,
			TransientBackoffs:    []time.Duration{},
			ScanFn:               sim.scanFn(),
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				<-ctx.Done()
				return ctx.Err()
			},
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}
		waitPipelineUntil(t, 2*time.Second, "idle watchdog marks stalled task state:error", func() bool {
			return slices.Contains(sim.getIssueLabels(50), github.LabelStateError)
		})
		joined := strings.Join(ctrl.TaskLogs(50), "\n")
		if !strings.Contains(joined, "stalled") {
			t.Fatalf("expected watchdog stall message in logs, got:\n%s", joined)
		}
	})

	t.Run("WallClockStageTimeoutWatchdog", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(52, "Noisy but exceeding wall clock", "draft body without contract", github.LabelStateReady, github.LabelStageDesign)

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:               sim.cfg,
			Agent:                pipeline.AgentSpec{Name: "sim-agent"},
			StageTimeout:         70 * time.Millisecond,
			StageTimeoutExplicit: true,
			IdleTimeout:          2 * time.Second,
			IdleTimeoutExplicit:  true,
			TransientBackoffs:    []time.Duration{},
			ScanFn:               sim.scanFn(),
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, logs *pipeline.LogBuffer) error {
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-ticker.C:
						logs.Append("still working...")
					}
				}
			},
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}
		waitPipelineUntil(t, 2*time.Second, "wall-clock timeout marks task state:error", func() bool {
			return slices.Contains(sim.getIssueLabels(52), github.LabelStateError)
		})
		joined := strings.Join(ctrl.TaskLogs(52), "\n")
		if !strings.Contains(joined, "wall-clock limit") {
			t.Fatalf("expected wall-clock watchdog message in logs, got:\n%s", joined)
		}
	})

	t.Run("TransientStartupRetries2xThenSucceeds", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(51, "Transient flaky startup", "draft body", github.LabelStateReady, github.LabelStageDesign)

		var designAttempts atomic.Int32
		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			TransientBackoffs: []time.Duration{15 * time.Millisecond, 20 * time.Millisecond},
			ScanFn:            sim.scanFn(),
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				if task.WorkKind != pipeline.WorkDesign {
					// Hold subsequent stage cleanly until test closes controller.
					<-ctx.Done()
					return ctx.Err()
				}
				n := designAttempts.Add(1)
				if n <= 2 {
					return errors.New("unexpected EOF during TLS handshake")
				}
				sim.setIssueBody(51, testIssueContractBody("source/ok"))
				return nil
			},
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}
		waitPipelineUntil(t, 2*time.Second, "transient retries succeed and advance to stage:implement", func() bool {
			return slices.Contains(sim.getIssueLabels(51), github.LabelStageImplement)
		})
		if got := designAttempts.Load(); got != 3 {
			t.Fatalf("expected 3 design attempts (2 retries + 1 success), got %d", got)
		}
	})
}

func TestPipelineController_SessionDoneArchivalAndExecuteClearOrdering(t *testing.T) {
	sim := newSimGitHub()
	// #60 ready for closeout (APPROVE + green CI); #61 will be running during ExecuteClear; #62 will vanish non-Done.
	sim.addIssue(60, "Ready to close", testIssueContractBody("source/done"), github.LabelStateInProgress, github.LabelStageVerify)
	pr60 := sim.createPR(60, "sha-60", false, greenCIChecks())
	sim.updatePR(pr60, func(p *github.PRSummary) {
		p.ReviewDecision = "APPROVED"
		p.Reviews = []github.ReviewRecord{{State: "APPROVED", Body: "APPROVE", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "sha-60"}}}
	})
	sim.addIssue(61, "Active during clear", testIssueContractBody("source/active"), github.LabelStateReady, github.LabelStageImplement)
	sim.addIssue(62, "External close non-done", testIssueContractBody("source/ext"), github.LabelStateBlocked, github.LabelStageDesign)

	worker61Started := make(chan struct{})
	var worker61Exited atomic.Bool
	var clearSawWorkerRunning atomic.Bool

	execFn := func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
		switch task.IssueNumber {
		case 60:
			sim.closeIssueAndPR(60, pr60)
			return nil
		case 61:
			close(worker61Started)
			<-ctx.Done()
			time.Sleep(40 * time.Millisecond) // simulate brief graceful cleanup
			worker61Exited.Store(true)
			return ctx.Err()
		}
		return nil
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:              sim.cfg,
		Agent:               pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:         2,
		ManualShutdownGrace: 2 * time.Second,
		TransientBackoffs:   []time.Duration{},
		ScanFn:              sim.scanFn(),
		ExecFn:              execFn,
		LabelMutator:        sim.mutator(),
		CheckBranchFn:       simOnDevCheck,
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) pipeline.ClearPlan {
			return pipeline.ClearPlan{
				Worktrees: []pipeline.IsolatedWorktree{{Path: "/tmp/andon-worktrees/issue-61", Branch: "feat/issue-61"}},
			}
		},
		ExecClearFn: func(_ context.Context, _ string, plan pipeline.ClearPlan) pipeline.ClearResult {
			// Must NEVER run before active workers finish shutting down!
			if !worker61Exited.Load() {
				clearSawWorkerRunning.Store(true)
			}
			return pipeline.ClearResult{RemovedWorktrees: len(plan.Worktrees)}
		},
	})
	defer ctrl.Close()

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatal(err)
	}

	// Wait for #60 archived in Done and #61 running.
	waitPipelineUntil(t, 2*time.Second, "#60 archived in Done", func() bool {
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 60 && tk.State == pipeline.StateDone && tk.Stage == pipeline.StageDone {
				return true
			}
		}
		return false
	})
	select {
	case <-worker61Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for #61 worker")
	}

	// Remove non-Done, non-running #62 externally -> disappears on next Refresh, while Done #60 stays archived!
	sim.closeIssueAndPR(62, 0)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap := ctrl.Snapshot()
	has60Done := false
	has62 := false
	for _, tk := range snap.Tasks {
		if tk.IssueNumber == 60 && tk.State == pipeline.StateDone && tk.Stage == pipeline.StageDone {
			has60Done = true
		}
		if tk.IssueNumber == 62 {
			has62 = true
		}
	}
	if !has60Done {
		t.Fatalf("expected #60 to remain archived in Done, got %+v", snap.Tasks)
	}
	if has62 {
		t.Fatalf("expected disappeared non-Done #62 to be removed, got %+v", snap.Tasks)
	}

	// PlanClear reflects active worker (#61) and Done archive (#60).
	plan, err := ctrl.PlanClear(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if plan.ActiveWorkers != 1 || plan.DoneItems != 1 {
		t.Fatalf("unexpected ClearPlan: %+v", plan)
	}

	// ExecuteClear awaits worker #61 shutdown BEFORE removing worktrees, and clears Done archive + logs.
	res, err := ctrl.ExecuteClear(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if clearSawWorkerRunning.Load() {
		t.Fatal("ExecClearFn ran while worker #61 was still running!")
	}
	if res.StoppedWorkers != 1 || res.RemovedWorktrees != 1 {
		t.Fatalf("unexpected ClearResult: %+v", res)
	}
	if ctrl.Snapshot().Pipeline != pipeline.PipelineOff {
		t.Fatalf("expected PipelineOff after ExecuteClear, got %q", ctrl.Snapshot().Pipeline)
	}
	for _, tk := range ctrl.Snapshot().Tasks {
		if tk.IssueNumber == 60 {
			t.Fatalf("expected session Done archive to be cleared, still found #60: %+v", tk)
		}
	}
	if len(ctrl.TaskLogs(60)) != 0 {
		t.Fatalf("expected TaskLogs cleared after ExecuteClear, got %v", ctrl.TaskLogs(60))
	}
}

func TestPipelineController_DemoOptionsFixtures(t *testing.T) {
	opts := pipeline.NewDemoControllerOptions(2, true)
	ctrl := pipeline.NewController(context.Background(), opts)
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "demo initial scan populates Design/Implement/Verify fixtures", func() bool {
		return len(ctrl.Snapshot().Tasks) >= 6
	})

	snap := ctrl.Snapshot()
	if snap.Pipeline != pipeline.PipelineOff {
		t.Fatalf("demo controller should start in PipelineOff, got %q", snap.Pipeline)
	}
	stagesSeen := make(map[pipeline.StageID]bool)
	for _, tk := range snap.Tasks {
		stagesSeen[tk.Stage] = true
	}
	for _, want := range []pipeline.StageID{pipeline.StageDesign, pipeline.StageImplement, pipeline.StageVerify} {
		if !stagesSeen[want] {
			t.Fatalf("expected demo fixtures to include stage %q, saw %v", want, stagesSeen)
		}
	}
}

func TestPipelineController_ScanTimeoutAndRecovery(t *testing.T) {
	var scanCalls atomic.Int32
	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:      &shared.Config{RepoRoot: "/tmp/demo", PR: shared.PRConfig{TargetBranch: "dev"}},
		Interval:    time.Hour,
		ScanTimeout: 80 * time.Millisecond,
		ScanFn: func(ctx context.Context, cfg *shared.Config, _ pipeline.ScanOptions) (*pipeline.Snapshot, error) {
			if scanCalls.Add(1) == 1 {
				// Simulate a hung GitHub API call that blocks until scanCtx times out.
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return &pipeline.Snapshot{
				RefreshedAt:  time.Now(),
				RepoRoot:     cfg.RepoRoot,
				TargetBranch: cfg.PR.TargetBranch,
				Tasks: []pipeline.Task{
					{IssueNumber: 91, IssueTitle: "Recovered task", State: pipeline.StateReady, Stage: pipeline.StageImplement},
				},
			}, nil
		},
	})
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "first hung scan times out and surfaces LastErr", func() bool {
		return strings.Contains(ctrl.LastErr(), "timed out")
	})

	if !ctrl.Snapshot().RefreshedAt.IsZero() {
		t.Fatalf("expected zero RefreshedAt before any scan succeeds, got %v", ctrl.Snapshot().RefreshedAt)
	}

	// Subsequent Refresh must succeed and clear LastErr cleanly.
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatalf("expected recovery Refresh to succeed, got %v", err)
	}
	if ctrl.LastErr() != "" {
		t.Fatalf("expected LastErr cleared after successful refresh, got %q", ctrl.LastErr())
	}
	snap := ctrl.Snapshot()
	if snap.RefreshedAt.IsZero() || len(snap.Tasks) != 1 || snap.Tasks[0].IssueNumber != 91 {
		t.Fatalf("expected recovered snapshot with task #91, got %+v", snap)
	}
}

func TestPipelineController_ActiveWorkersLastNonEmptyLine(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(101, "Active log test", testIssueContractBody("source/active"), "state:ready", "stage:implement")

	started := make(chan struct{})
	release := make(chan struct{})
	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:        sim.cfg,
		MaxParallel:   1,
		Interval:      time.Hour,
		ScanFn:        sim.scanFn(),
		LabelMutator:  sim.mutator(),
		CheckBranchFn: simOnDevCheck,
		ExecFn: func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, logs *pipeline.LogBuffer) error {
			for i := 0; i < 1100; i++ {
				logs.Append("line-" + jsonInt(i))
			}
			logs.Append("latest-meaningful-line")
			logs.Append("   ")
			logs.Append("")
			close(started)
			<-release
			return nil
		},
	})
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "initial scan", func() bool {
		return len(ctrl.Snapshot().Tasks) == 1
	})
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}
	<-started

	active := ctrl.ActiveWorkers()
	if len(active) != 1 || active[0].IssueNumber != 101 {
		t.Fatalf("expected 1 active worker for #101, got %+v", active)
	}
	if active[0].LastLog != "latest-meaningful-line" {
		t.Fatalf("ActiveWorkers()[0].LastLog = %q, want %q", active[0].LastLog, "latest-meaningful-line")
	}
	close(release)
}

type spyCurrentLabelMutator struct {
	mu               sync.Mutex
	withCurrentCalls int
	fetchCalls       int
	lastCurrent      []string
	staleMismatch    []string
	sim              *simGitHub
	delegate         pipeline.LabelMutator
	hook             func(issueNum int, viaCurrent bool, newState pipeline.TaskState, newStage pipeline.StageID)
}

func (m *spyCurrentLabelMutator) SetIssueLabels(ctx context.Context, cfg *shared.Config, issueNum int, newState pipeline.TaskState, newStage pipeline.StageID) error {
	if m.hook != nil {
		m.hook(issueNum, false, newState, newStage)
	}
	m.mu.Lock()
	m.fetchCalls++
	m.mu.Unlock()
	return m.delegate.SetIssueLabels(ctx, cfg, issueNum, newState, newStage)
}

func (m *spyCurrentLabelMutator) SetIssueLabelsWithCurrent(ctx context.Context, cfg *shared.Config, issueNum int, currentLabels []string, newState pipeline.TaskState, newStage pipeline.StageID) error {
	if m.hook != nil {
		m.hook(issueNum, true, newState, newStage)
	}
	var err error
	var actualBefore []string
	if m.sim != nil {
		actualBefore, err = m.sim.applyLabelsWithCurrent(issueNum, currentLabels, newState, newStage)
	} else {
		err = m.delegate.SetIssueLabels(ctx, cfg, issueNum, newState, newStage)
	}

	m.mu.Lock()
	m.withCurrentCalls++
	m.lastCurrent = slices.Clone(currentLabels)
	if m.sim != nil {
		got := slices.Clone(currentLabels)
		want := slices.Clone(actualBefore)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			m.staleMismatch = append(m.staleMismatch, fmt.Sprintf("issue #%d: passed %v, actual %v", issueNum, currentLabels, actualBefore))
		}
	}
	m.mu.Unlock()
	return err
}

func assertSingleDualLabels(t *testing.T, issueNum int, labels []string) {
	t.Helper()
	stateCount := 0
	stageCount := 0
	for _, l := range labels {
		if github.HasStatePrefix(l) {
			stateCount++
		}
		if github.HasStagePrefix(l) {
			stageCount++
		}
	}
	if stateCount > 1 || stageCount > 1 {
		t.Fatalf("issue #%d has duplicate dual labels (state=%d stage=%d): %v", issueNum, stateCount, stageCount, labels)
	}
}

func TestPipelineController_CurrentLabelMutatorReuseAndStaleFallback(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(201, "Ready task", testIssueContractBody("source/m1"), "state:ready", "stage:implement")

	spy := &spyCurrentLabelMutator{sim: sim, delegate: sim.mutator()}
	var execCalls atomic.Int32

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		MaxParallel:       1,
		Interval:          time.Hour,
		TransientBackoffs: []time.Duration{10 * time.Millisecond},
		ScanFn:            sim.scanFn(),
		LabelMutator:      spy,
		CheckBranchFn:     simOnDevCheck,
		ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, t pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			if t.WorkKind != pipeline.WorkImplementInitial {
				<-ctx.Done()
				return ctx.Err()
			}
			n := execCalls.Add(1)
			if n == 1 {
				// Immediate startup failure -> triggers transient retry without an intervening scan.
				return errors.New("unexpected EOF")
			}
			// Second attempt creates PR and succeeds.
			sim.createPR(201, "h201", false, greenCIChecks())
			return nil
		},
	})
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "initial scan", func() bool {
		return len(ctrl.Snapshot().Tasks) == 1
	})
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	waitPipelineUntil(t, 3*time.Second, "task #201 advances to stage:verify after retry", func() bool {
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 201 && tk.Stage == pipeline.StageVerify && tk.State == pipeline.StateInProgress {
				return true
			}
		}
		return false
	})

	spy.mu.Lock()
	withCur := spy.withCurrentCalls
	fetch := spy.fetchCalls
	mismatches := slices.Clone(spy.staleMismatch)
	spy.mu.Unlock()

	if len(mismatches) > 0 {
		t.Fatalf("unexpected stale currentLabels passed to SetIssueLabelsWithCurrent: %v", mismatches)
	}
	assertSingleDualLabels(t, 201, sim.getIssueLabels(201))

	// Attempt 1 pre-dispatch (ready -> in-progress) AND post-exit verify advance (implement -> verify)
	// used SetIssueLabelsWithCurrent (2 calls), while Attempt 2 retry (with stale c.lastScan) fell back
	// safely to SetIssueLabels (1 call).
	if withCur != 2 || fetch != 1 {
		t.Fatalf("expected withCurrentCalls=2, fetchCalls=1, got withCurrent=%d fetch=%d", withCur, fetch)
	}
}

func TestPipelineController_InFlightScanOverlappingLabelMutationDoesNotReuseStaleLabels(t *testing.T) {
	sim := newSimGitHub()
	// #301 triggers a transient retry whose handleRetryFired calls dispatchEligible().
	sim.addIssue(301, "Retry helper", testIssueContractBody("source/m1"), "state:ready", "stage:implement")
	// #302 starts with a self-dependency cycle so Scan 2 queues startLabelMutation(StateBlocked).
	sim.addIssue(302, "Mutating task", testIssueContractBodyWithDeps("[302]", "source/m2"), "state:ready", "stage:implement")

	var (
		scanCount          atomic.Int32
		gate302Mut         atomic.Bool
		gateFollowupScan   atomic.Bool
		mut302Started      = make(chan struct{})
		releaseMut302      = make(chan struct{})
		followupScanIn     = make(chan struct{})
		releaseFollowup    = make(chan struct{})
		retry301Fired      atomic.Bool
		dispatched302Again = make(chan struct{})
		exec301Count       atomic.Int32
	)
	var mut302Once, followupOnce, dispatched302Once sync.Once

	spy := &spyCurrentLabelMutator{
		sim:      sim,
		delegate: sim.mutator(),
		hook: func(issueNum int, _ bool, newState pipeline.TaskState, _ pipeline.StageID) {
			if issueNum == 302 && newState == pipeline.StateBlocked && gate302Mut.Load() {
				mut302Once.Do(func() { close(mut302Started) })
				<-releaseMut302
			}
		},
	}

	baseScan := sim.scanFn()
	scanFn := func(ctx context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
		n := scanCount.Add(1)
		if n >= 4 && gateFollowupScan.Load() {
			followupOnce.Do(func() { close(followupScanIn) })
			<-releaseFollowup
		}
		return baseScan(ctx, cfg, opts)
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		MaxParallel:       2,
		Interval:          time.Hour,
		TransientBackoffs: []time.Duration{80 * time.Millisecond},
		ScanFn:            scanFn,
		LabelMutator:      spy,
		CheckBranchFn:     simOnDevCheck,
		ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, tk pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			if tk.IssueNumber == 301 {
				if exec301Count.Add(1) == 1 {
					return errors.New("unexpected EOF")
				}
				sim.createPR(301, "h301", false, greenCIChecks())
				return nil
			}
			if tk.IssueNumber == 302 {
				dispatched302Once.Do(func() { close(dispatched302Again) })
				sim.createPR(302, "h302", false, greenCIChecks())
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		},
	})
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "initial scan", func() bool {
		return len(ctrl.Snapshot().Tasks) == 2
	})

	gate302Mut.Store(true)
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	// Wait until #302 is mid-mutation (rt.mutating == true, rt.active == nil).
	select {
	case <-mut302Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for #302 label mutation to start")
	}

	// Clear #302's cycle and run Scan 3 while #302's StateBlocked mutation is still in flight.
	// Scan 3 carries pre-mutation labels ["state:ready", "stage:implement"] for #302.
	sim.setIssueBody(302, testIssueContractBody("source/m2"))
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh (scan 3) failed: %v", err)
	}

	// Hold the follow-up scan triggered after #302's StateBlocked mutation completes,
	// so #301's retry timer calls dispatchEligible() against Scan 3's stale snapshot.
	gateFollowupScan.Store(true)
	close(releaseMut302)

	select {
	case <-followupScanIn:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-mutation follow-up scan to begin")
	}

	select {
	case <-dispatched302Again:
		retry301Fired.Store(true)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for #302 dispatch from Scan 3 before follow-up scan")
	}
	_ = retry301Fired.Load()

	// Before follow-up scan even finishes, #302 must NOT have duplicate state:* labels.
	assertSingleDualLabels(t, 302, sim.getIssueLabels(302))

	gateFollowupScan.Store(false)
	close(releaseFollowup)

	waitPipelineUntil(t, 3*time.Second, "both tasks advance cleanly", func() bool {
		t301, t302 := false, false
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 301 && tk.Stage == pipeline.StageVerify {
				t301 = true
			}
			if tk.IssueNumber == 302 && tk.Stage == pipeline.StageVerify {
				t302 = true
			}
		}
		return t301 && t302
	})

	spy.mu.Lock()
	mismatches := slices.Clone(spy.staleMismatch)
	spy.mu.Unlock()
	if len(mismatches) > 0 {
		t.Fatalf("stale currentLabels passed to SetIssueLabelsWithCurrent: %v", mismatches)
	}
	assertSingleDualLabels(t, 301, sim.getIssueLabels(301))
	assertSingleDualLabels(t, 302, sim.getIssueLabels(302))
}

func TestPipelineController_InFlightScanStartedBeforeWorkerExitDoesNotReuseStaleLabels(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(401, "Race task", testIssueContractBody("source/m1"), "state:ready", "stage:implement")

	var (
		scanCount          atomic.Int32
		gatePreDispatch    atomic.Bool
		preDispatchArrived = make(chan struct{})
		releasePreDispatch = make(chan struct{})
		scan3Read          = make(chan struct{})
		releaseScan3       = make(chan struct{})
		attemptCount       atomic.Int32
		secondAttemptRan   = make(chan struct{})
	)
	var preOnce, scan3Once, secondOnce sync.Once

	spy := &spyCurrentLabelMutator{
		sim:      sim,
		delegate: sim.mutator(),
		hook: func(issueNum int, _ bool, newState pipeline.TaskState, _ pipeline.StageID) {
			if issueNum == 401 && newState == pipeline.StateInProgress && gatePreDispatch.Load() {
				preOnce.Do(func() { close(preDispatchArrived) })
				<-releasePreDispatch
			}
		},
	}

	baseScan := sim.scanFn()
	scanFn := func(ctx context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
		n := scanCount.Add(1)
		snap, err := baseScan(ctx, cfg, opts)
		if n == 3 {
			// Scan 3 captured pre-mutation labels ["state:ready", "stage:implement"];
			// hold its completion until after worker attempt 1 exits (rt.active == nil).
			scan3Once.Do(func() { close(scan3Read) })
			<-releaseScan3
		}
		return snap, err
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		MaxParallel:       1,
		Interval:          time.Hour,
		TransientBackoffs: []time.Duration{40 * time.Millisecond},
		ScanFn:            scanFn,
		LabelMutator:      spy,
		CheckBranchFn:     simOnDevCheck,
		ExecFn: func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, tk pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			n := attemptCount.Add(1)
			if n == 1 {
				// Simulate concurrent label mutation during worker run before transient exit.
				sim.setIssueLabelsDirect(401, "state:blocked", "stage:implement")
				return errors.New("unexpected EOF")
			}
			secondOnce.Do(func() { close(secondAttemptRan) })
			sim.createPR(401, "h401", false, greenCIChecks())
			return nil
		},
	})
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "initial scan", func() bool {
		return len(ctrl.Snapshot().Tasks) == 1
	})

	gatePreDispatch.Store(true)
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	// Wait until Attempt 1 is inside pre-dispatch label mutation (before sim labels change).
	select {
	case <-preDispatchArrived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pre-dispatch mutation")
	}
	gatePreDispatch.Store(false)

	// Start Scan 3 while pre-dispatch has not yet mutated GitHub, so Scan 3 captures stale state:ready.
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- ctrl.Refresh(context.Background())
	}()

	select {
	case <-scan3Read:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Scan 3 to read pre-mutation snapshot")
	}

	// Release Attempt 1 pre-dispatch and wait for Attempt 1 to exit with transient error (rt.active == nil).
	close(releasePreDispatch)
	waitPipelineUntil(t, 2*time.Second, "attempt 1 transient failure recorded", func() bool {
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 401 && tk.SchedulerStatus == pipeline.SchedulerWaiting {
				return true
			}
		}
		return false
	})

	// Complete Scan 3 AFTER rt.active == nil. Scan 3 carries seq=3 < rt.labelMinFreshScanSeq (4).
	close(releaseScan3)
	if err := <-refreshDone; err != nil {
		t.Fatalf("Refresh (scan 3) failed: %v", err)
	}

	// Retry fires and launches Attempt 2 against Scan 3's Task; it must NOT pass Scan 3's stale labels.
	select {
	case <-secondAttemptRan:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retry attempt 2")
	}

	assertSingleDualLabels(t, 401, sim.getIssueLabels(401))

	waitPipelineUntil(t, 2*time.Second, "task #401 advances to stage:verify", func() bool {
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 401 && tk.Stage == pipeline.StageVerify {
				return true
			}
		}
		return false
	})

	spy.mu.Lock()
	mismatches := slices.Clone(spy.staleMismatch)
	spy.mu.Unlock()
	if len(mismatches) > 0 {
		t.Fatalf("stale currentLabels passed to SetIssueLabelsWithCurrent: %v", mismatches)
	}
	assertSingleDualLabels(t, 401, sim.getIssueLabels(401))
}

func TestPipelineController_VerifiedReworkAdvanceNeverFlashesBlocked(t *testing.T) {
	t.Run("ReworkAdvanceSuppressesStaleBlockedDuringMutationAndPostScan", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(501, "Rework task", testIssueContractBody("source/p1"), github.LabelStateInProgress, github.LabelStageImplement)
		pr501 := sim.createPR(501, "sha-v1", false, failedCIChecks())

		var (
			gateAdvanceMut  atomic.Bool
			gatePostScan    atomic.Bool
			mutStarted      = make(chan struct{})
			releaseMut      = make(chan struct{})
			postScanStarted = make(chan struct{})
			releasePostScan = make(chan struct{})
			sawPreExitBlock atomic.Bool
		)
		var mutOnce, postScanOnce sync.Once

		spy := &spyCurrentLabelMutator{
			sim:      sim,
			delegate: sim.mutator(),
			hook: func(issueNum int, _ bool, newState pipeline.TaskState, newStage pipeline.StageID) {
				if issueNum == 501 && newState == pipeline.StateInProgress && newStage == pipeline.StageVerify && gateAdvanceMut.Load() {
					mutOnce.Do(func() { close(mutStarted) })
					<-releaseMut
				}
			},
		}

		baseScan := sim.scanFn()
		scanFn := func(ctx context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
			snap, err := baseScan(ctx, cfg, opts)
			if err == nil {
				for _, tk := range snap.Tasks {
					if tk.IssueNumber == 501 && tk.Stage == pipeline.StageImplement && tk.PendingAction == pipeline.PendingActionBlock {
						sawPreExitBlock.Store(true)
					}
				}
			}
			if gatePostScan.Load() && slices.Contains(sim.getIssueLabels(501), github.LabelStageVerify) {
				postScanOnce.Do(func() { close(postScanStarted) })
				<-releasePostScan
			}
			return snap, err
		}

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       1,
			Interval:          time.Hour,
			TransientBackoffs: []time.Duration{},
			ScanFn:            scanFn,
			LabelMutator:      spy,
			CheckBranchFn:     simOnDevCheck,
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, tk pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				if tk.WorkKind == pipeline.WorkImplementRework {
					sim.updatePR(pr501, func(p *github.PRSummary) {
						p.HeadRefOID = "sha-v2"
						p.StatusCheckRollup = greenCIChecks()
					})
					return nil
				}
				<-ctx.Done()
				return ctx.Err()
			},
		})
		defer ctrl.Close()

		subCh, unsub := ctrl.Subscribe()
		defer unsub()

		var (
			framesMu       sync.Mutex
			observedFrames []pipeline.Snapshot
			stopInspect    = make(chan struct{})
			inspectDone    = make(chan struct{})
		)
		go func() {
			defer close(inspectDone)
			for {
				select {
				case <-stopInspect:
					return
				case f, ok := <-subCh:
					if !ok {
						return
					}
					framesMu.Lock()
					observedFrames = append(observedFrames, f)
					framesMu.Unlock()
				}
			}
		}()

		waitPipelineUntil(t, 2*time.Second, "initial scan", func() bool {
			return len(ctrl.Snapshot().Tasks) == 1
		})

		gateAdvanceMut.Store(true)
		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) failed: %v", err)
		}

		select {
		case <-mutStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for stage:implement -> stage:verify label mutation")
		}

		// Confirm Scan itself did emit the pre-mutation inconsistency block that used to flash in UI.
		if !sawPreExitBlock.Load() {
			t.Fatal("expected post-exit Scan to emit pre-mutation PendingActionBlock before Verify OutcomeAdvance")
		}

		// While label mutation is in flight, published snapshot must suppress stale PendingActionBlock / BlockReason.
		waitPipelineUntil(t, time.Second, "snapshot shows advancing to verify while mutation in flight", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].Detail == "advancing to verify..."
		})
		tkDuringMut := ctrl.Snapshot().Tasks[0]
		if tkDuringMut.PendingAction == pipeline.PendingActionBlock || tkDuringMut.BlockReason != "" {
			t.Fatalf("stale block flashed during in-flight advance: PendingAction=%q BlockReason=%q Detail=%q",
				tkDuringMut.PendingAction, tkDuringMut.BlockReason, tkDuringMut.Detail)
		}

		// Release mutation while holding the follow-up post-mutation scan; snapshot must STILL not flash blocked.
		gatePostScan.Store(true)
		close(releaseMut)

		select {
		case <-postScanStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for post-mutation scan to start")
		}

		waitPipelineUntil(t, time.Second, "snapshot published after mutation done", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].Detail == "advancing to verify..." &&
				snap.Tasks[0].PendingAction == pipeline.PendingActionNone && snap.Tasks[0].BlockReason == ""
		})

		close(releasePostScan)

		waitPipelineUntil(t, 2*time.Second, "#501 reaches stage:verify in snapshot", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].Stage == pipeline.StageVerify &&
				snap.Tasks[0].PendingAction == pipeline.PendingActionNone && snap.Tasks[0].BlockReason == ""
		})

		close(stopInspect)
		<-inspectDone

		framesMu.Lock()
		defer framesMu.Unlock()
		for i, f := range observedFrames {
			for _, tk := range f.Tasks {
				if tk.IssueNumber == 501 && (tk.PendingAction == pipeline.PendingActionBlock || tk.BlockReason != "" || tk.State == pipeline.StateBlocked) {
					t.Fatalf("subscriber frame %d flashed blocked state on verified rework advance: %+v", i, tk)
				}
			}
		}
	})

	t.Run("RealBlockTransitionPreservesBlockInSnapshot", func(t *testing.T) {
		sim := newSimGitHub()
		// Drifted issue: stage:verify with 0 open PRs -> Scan flags PendingActionBlock -> Step C mutates to StateBlocked.
		sim.addIssue(502, "Drifted verify block", testIssueContractBody("source/p2"), github.LabelStateInProgress, github.LabelStageVerify)

		mutStarted := make(chan struct{})
		releaseMut := make(chan struct{})
		var mutOnce sync.Once

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       1,
			Interval:          time.Hour,
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			CheckBranchFn:     simOnDevCheck,
			LabelMutator: &spyCurrentLabelMutator{
				sim:      sim,
				delegate: sim.mutator(),
				hook: func(issueNum int, _ bool, newState pipeline.TaskState, _ pipeline.StageID) {
					if issueNum == 502 && newState == pipeline.StateBlocked {
						mutOnce.Do(func() { close(mutStarted) })
						<-releaseMut
					}
				},
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				<-ctx.Done()
				return ctx.Err()
			},
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) failed: %v", err)
		}

		select {
		case <-mutStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for StateBlocked mutation")
		}

		// While StateBlocked mutation is in flight, real PendingActionBlock / BlockReason must NOT be suppressed.
		waitPipelineUntil(t, time.Second, "snapshot reflects real block while StateBlocked mutation in flight", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].PendingAction == pipeline.PendingActionBlock && snap.Tasks[0].BlockReason != ""
		})
		close(releaseMut)

		waitPipelineUntil(t, 2*time.Second, "#502 persisted as state:blocked", func() bool {
			return slices.Contains(sim.getIssueLabels(502), github.LabelStateBlocked)
		})
	})
}

func TestPipelineController_UnblockIssue(t *testing.T) {
	t.Run("TransitionsBlockedToReadyResetsCountersAndTriggersScanInOffAndOn", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(601, "Blocked rework task", testIssueContractBody("source/u1"), github.LabelStateInProgress, github.LabelStageVerify)
		pr601 := sim.createPR(601, "sha-0", false, failedCIChecks())

		var reworkCalls atomic.Int32
		var allowGreen atomic.Bool
		execFn := func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, tk pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			if tk.WorkKind != pipeline.WorkImplementRework {
				return fmt.Errorf("unexpected workKind %q", tk.WorkKind)
			}
			n := reworkCalls.Add(1)
			sim.updatePR(pr601, func(p *github.PRSummary) {
				p.HeadRefOID = fmt.Sprintf("sha-%d", n)
				if allowGreen.Load() {
					p.StatusCheckRollup = greenCIChecks()
				} else {
					p.StatusCheckRollup = failedCIChecks()
				}
			})
			return nil
		}

		spy := &spyCurrentLabelMutator{sim: sim, delegate: sim.mutator()}
		var scanCalls atomic.Int32
		baseScan := sim.scanFn()
		scanFn := func(ctx context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
			scanCalls.Add(1)
			return baseScan(ctx, cfg, opts)
		}

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       1,
			MaxRounds:         1, // 1 rework attempt triggers state:blocked + WIP
			Interval:          time.Hour,
			TransientBackoffs: []time.Duration{},
			ScanFn:            scanFn,
			ExecFn:            execFn,
			LabelMutator:      spy,
			CheckBranchFn:     simOnDevCheck,
			InspectWIPFn: func(_ context.Context, _ string, issueNum int, _ string) *pipeline.WorktreeWIP {
				return &pipeline.WorktreeWIP{
					Path:            pipeline.TaskWorktreePath(issueNum),
					Branch:          fmt.Sprintf("feat/issue-%d", issueNum),
					DirtyFiles:      3,
					UnpushedCommits: 1,
				}
			},
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) failed: %v", err)
		}

		// Wait until rework attempt hits MaxRounds=1 and blocks #601 with WIP and lastErr.
		// Simulate a second failure on #601 by exiting non-zero? Wait: dual rework limit blocks without InspectWIP,
		// so let's also verify WIP clearing by checking a zero-progress block or let's verify reworkAttempts + lastErr!
		waitPipelineUntil(t, 3*time.Second, "#601 blocked by dual rework limit", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].State == pipeline.StateBlocked && snap.Tasks[0].BlockReason != ""
		})

		// First verify UnblockIssue resets reworkAttempts in-place while staying in PipelineOn
		// (isolating handleLabelMutationDone's reset from PipelineOff -> PipelineOn's resetInMemoryTransientState).
		if err := ctrl.UnblockIssue(context.Background(), 601); err != nil {
			t.Fatalf("UnblockIssue(601) in PipelineOn failed: %v", err)
		}
		waitPipelineUntil(t, 3*time.Second, "#601 re-dispatches and re-blocks after in-On unblock counter reset", func() bool {
			if reworkCalls.Load() < 2 {
				return false
			}
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].State == pipeline.StateBlocked && snap.Tasks[0].BlockReason != ""
		})

		// Switch to PipelineOff; UnblockIssue must STILL work and trigger a fresh scan.
		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOff); err != nil {
			t.Fatalf("SetPipelineState(Off) failed: %v", err)
		}

		spy.mu.Lock()
		prevFetchCalls := spy.fetchCalls
		prevWithCurCalls := spy.withCurrentCalls
		spy.mu.Unlock()
		scansBeforeUnblock := scanCalls.Load()

		if err := ctrl.UnblockIssue(context.Background(), 601); err != nil {
			t.Fatalf("UnblockIssue(601) in PipelineOff failed: %v", err)
		}

		// Must have called labelMutator.SetIssueLabels (not SetIssueLabelsWithCurrent) with StateReady and "".
		spy.mu.Lock()
		gotFetchCalls := spy.fetchCalls
		gotWithCurCalls := spy.withCurrentCalls
		spy.mu.Unlock()
		if gotFetchCalls != prevFetchCalls+1 || gotWithCurCalls != prevWithCurCalls {
			t.Fatalf("expected UnblockIssue to call SetIssueLabels once (fetch %d->%d, withCurrent %d->%d)",
				prevFetchCalls, gotFetchCalls, prevWithCurCalls, gotWithCurCalls)
		}

		lbls := sim.getIssueLabels(601)
		if !slices.Contains(lbls, github.LabelStateReady) || !slices.Contains(lbls, github.LabelStageVerify) {
			t.Fatalf("expected labels [state:ready stage:verify], got %v", lbls)
		}
		assertSingleDualLabels(t, 601, lbls)

		// Fresh scan must have been triggered even in PipelineOff, updating Snapshot to StateReady with cleared BlockReason.
		waitPipelineUntil(t, 2*time.Second, "fresh scan updates #601 to StateReady in PipelineOff", func() bool {
			if scanCalls.Load() <= scansBeforeUnblock {
				return false
			}
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].State == pipeline.StateReady &&
				snap.Tasks[0].Stage == pipeline.StageVerify && snap.Tasks[0].BlockReason == ""
		})

		// Turning pipeline On now dispatches #601 again and advances to stage:verify with green CI!
		allowGreen.Store(true)
		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) after unblock failed: %v", err)
		}
		waitPipelineUntil(t, 3*time.Second, "#601 advances to stage:verify after unblock counter reset", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].Stage == pipeline.StageVerify && reworkCalls.Load() >= 3
		})
	})

	t.Run("ClearsWIPAndLastErrAndSurfacesErrorsAndGuards", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(602, "Zero progress WIP block", testIssueContractBody("source/u2"), github.LabelStateReady, github.LabelStageImplement)

		var (
			blockMutErr atomic.Bool
			workerHold  atomic.Bool
			workerIn    = make(chan struct{})
			releaseWork = make(chan struct{})
		)
		var workerOnce sync.Once

		mutator := pipeline.LabelMutatorFunc(func(ctx context.Context, cfg *shared.Config, issueNum int, newState pipeline.TaskState, newStage pipeline.StageID) error {
			if issueNum == 602 && newState == pipeline.StateReady && blockMutErr.Load() {
				return errors.New("gh issue edit failed: 502 Bad Gateway")
			}
			return sim.mutator().SetIssueLabels(ctx, cfg, issueNum, newState, newStage)
		})

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       1,
			Interval:          time.Hour,
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			LabelMutator:      mutator,
			CheckBranchFn:     simOnDevCheck,
			InspectWIPFn: func(_ context.Context, _ string, issueNum int, _ string) *pipeline.WorktreeWIP {
				return &pipeline.WorktreeWIP{
					Path:            pipeline.TaskWorktreePath(issueNum),
					Branch:          fmt.Sprintf("feat/issue-%d", issueNum),
					DirtyFiles:      2,
					UnpushedCommits: 1,
				}
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, tk pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				if workerHold.Load() {
					workerOnce.Do(func() { close(workerIn) })
					select {
					case <-releaseWork:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				// Zero progress -> state:error with WIP + lastErr (since dev separated state:error from state:blocked).
				return nil
			},
		})
		defer ctrl.Close()

		// Reject non-positive issue numbers.
		for _, badNum := range []int{0, -5} {
			if err := ctrl.UnblockIssue(context.Background(), badNum); err == nil {
				t.Fatalf("expected error for non-positive issueNum %d", badNum)
			}
		}

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) failed: %v", err)
		}

		waitPipelineUntil(t, 2*time.Second, "#602 errored with WIP and lastErr", func() bool {
			wip := ctrl.TaskWIP(602)
			snap := ctrl.Snapshot()
			return wip != nil && wip.DirtyFiles == 2 && len(snap.Tasks) == 1 &&
				snap.Tasks[0].State == pipeline.StateError && snap.Tasks[0].BlockReason != ""
		})

		// Pause so unblocking doesn't immediately re-dispatch before we inspect cleared WIP/BlockReason.
		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelinePause); err != nil {
			t.Fatalf("SetPipelineState(Pause) failed: %v", err)
		}

		// Surface labelMutator errors cleanly without discarding preserved WIP before unblock succeeds.
		blockMutErr.Store(true)
		err := ctrl.UnblockIssue(context.Background(), 602)
		if err == nil || !strings.Contains(err.Error(), "502 Bad Gateway") {
			t.Fatalf("expected 502 error from UnblockIssue, got %v", err)
		}
		if !strings.Contains(ctrl.LastErr(), "502 Bad Gateway") {
			t.Fatalf("expected Controller.LastErr() to surface error, got %q", ctrl.LastErr())
		}
		if ctrl.TaskWIP(602) == nil {
			t.Fatal("expected TaskWIP(602) preserved when UnblockIssue fails")
		}

		// Subsequent UnblockIssue succeeds and clears WIP, BlockReason, and LastErr.
		blockMutErr.Store(false)
		if err := ctrl.UnblockIssue(context.Background(), 602); err != nil {
			t.Fatalf("retry UnblockIssue(602) failed: %v", err)
		}
		if ctrl.LastErr() != "" {
			t.Fatalf("expected Controller.LastErr() cleared immediately after UnblockIssue, got %q", ctrl.LastErr())
		}
		if ctrl.TaskWIP(602) != nil {
			t.Fatalf("expected TaskWIP(602) cleared after UnblockIssue, got %+v", ctrl.TaskWIP(602))
		}
		waitPipelineUntil(t, 2*time.Second, "#602 refreshed as StateReady in Pause", func() bool {
			snap := ctrl.Snapshot()
			return len(snap.Tasks) == 1 && snap.Tasks[0].State == pipeline.StateReady && snap.Tasks[0].BlockReason == ""
		})

		// Busy guard: while worker is active, UnblockIssue returns busy error.
		workerHold.Store(true)
		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) failed: %v", err)
		}
		select {
		case <-workerIn:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for #602 worker to start")
		}
		if err := ctrl.UnblockIssue(context.Background(), 602); err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("expected busy error while worker active, got %v", err)
		}
		close(releaseWork)

		// Closed controller fails cleanly.
		if err := ctrl.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		if err := ctrl.UnblockIssue(context.Background(), 602); err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("expected closed error after Close(), got %v", err)
		}
	})

	t.Run("BusyGuardDuringPendingVerifyPreservesStageTransition", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(603, "Pending verify busy guard", testIssueContractBody("source/u3"), github.LabelStateReady, github.LabelStageImplement)

		var (
			execDone          atomic.Bool
			verifyScanStarted = make(chan struct{})
			allowVerifyScan   = make(chan struct{})
			verifyScanOnce    sync.Once
		)
		baseScan := sim.scanFn()
		scanFn := func(ctx context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
			if execDone.Load() {
				verifyScanOnce.Do(func() { close(verifyScanStarted) })
				select {
				case <-allowVerifyScan:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return baseScan(ctx, cfg, opts)
		}

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       1,
			Interval:          time.Hour,
			TransientBackoffs: []time.Duration{},
			ScanFn:            scanFn,
			LabelMutator:      sim.mutator(),
			CheckBranchFn:     simOnDevCheck,
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, tk pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				switch tk.WorkKind {
				case pipeline.WorkImplementInitial:
					sim.createPR(tk.IssueNumber, "sha-u3", false, pendingCIChecks())
					execDone.Store(true)
					return nil
				case pipeline.WorkVerifyReview:
					// Parallel verify review runs while CI is pending; hold until ctrl.Close()
					// so #603 remains in (state:in-progress, stage:verify).
					<-ctx.Done()
					return ctx.Err()
				default:
					return fmt.Errorf("unexpected workKind %q", tk.WorkKind)
				}
			},
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetPipelineState(On) failed: %v", err)
		}

		select {
		case <-verifyScanStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for post-exit verification scan to start")
		}

		// Worker has exited (rt.active == nil) and rt.mutating == false, but rt.pendingVerify != nil.
		// UnblockIssue must reject with busy error rather than dropping the verified stage advance.
		if err := ctrl.UnblockIssue(context.Background(), 603); err == nil || !strings.Contains(err.Error(), "busy") {
			close(allowVerifyScan)
			t.Fatalf("expected busy error during pendingVerify window, got %v", err)
		}

		close(allowVerifyScan)
		waitPipelineUntil(t, 3*time.Second, "#603 advances to stage:verify after pendingVerify completes", func() bool {
			lbls := sim.getIssueLabels(603)
			return slices.Contains(lbls, github.LabelStageVerify) && slices.Contains(lbls, github.LabelStateInProgress)
		})
	})
}

func TestPipelineController_ExecutionFailureMarksStateErrorAndRecovers(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(701, "Failing worker", testIssueContractBody("source/fail"), github.LabelStateReady, github.LabelStageImplement)
	sim.addIssue(702, "Independent sibling", testIssueContractBody("source/fail"), github.LabelStateReady, github.LabelStageImplement)

	var attempts701 atomic.Int32
	var done702 atomic.Bool
	mutEntered701 := make(chan struct{})
	releaseMut701 := make(chan struct{})
	var holdMutOnce sync.Once

	mutator := pipeline.LabelMutatorFunc(func(ctx context.Context, cfg *shared.Config, issueNum int, newState pipeline.TaskState, newStage pipeline.StageID) error {
		if issueNum == 701 && newState == pipeline.StateError {
			holdMutOnce.Do(func() {
				close(mutEntered701)
				select {
				case <-releaseMut701:
				case <-ctx.Done():
				}
			})
		}
		return sim.mutator().SetIssueLabels(ctx, cfg, issueNum, newState, newStage)
	})

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:            sim.cfg,
		Agent:             pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:       2,
		TransientBackoffs: []time.Duration{},
		ScanFn:            sim.scanFn(),
		ExecFn: func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			switch task.IssueNumber {
			case 701:
				if attempts701.Add(1) == 1 {
					return errors.New("agent process crashed: exit status 1")
				}
				sim.createPR(701, "sha-701", false, greenCIChecks())
				return nil
			case 702:
				sim.createPR(702, "sha-702", false, greenCIChecks())
				done702.Store(true)
				return nil
			}
			return nil
		},
		LabelMutator:  mutator,
		CheckBranchFn: simOnDevCheck,
		InspectWIPFn: func(_ context.Context, _ string, issueNum int, _ string) *pipeline.WorktreeWIP {
			return &pipeline.WorktreeWIP{
				Path:       pipeline.TaskWorktreePath(issueNum),
				Branch:     fmt.Sprintf("feat/issue-%d", issueNum),
				DirtyFiles: 1,
			}
		},
	})
	defer ctrl.Close()

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatal(err)
	}

	// Verify optimistic halt-state overlay: even WHILE the async state:error label mutation is still held in flight
	// (before GitHub labels update or post-mutation scan runs), Snapshot publishes StateError + lastErr cleanly.
	select {
	case <-mutEntered701:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for #701 state:error label mutation to start")
	}
	waitPipelineUntil(t, 2*time.Second, "in-flight StateError snapshot overlay published while mutation held", func() bool {
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 701 {
				return tk.State == pipeline.StateError &&
					tk.WorkKind == pipeline.WorkNone &&
					tk.SchedulerStatus == pipeline.SchedulerIdle &&
					tk.PendingAction == pipeline.PendingActionNone &&
					strings.Contains(tk.Detail, "exit status 1")
			}
		}
		return false
	})
	close(releaseMut701)

	// #701 fails -> marked state:error (NOT state:blocked), preserving stage:implement and WIP;
	// #702 runs independently without being stalled by #701.
	waitPipelineUntil(t, 3*time.Second, "#701 marked state:error and #702 succeeds independently", func() bool {
		lbls701 := sim.getIssueLabels(701)
		wip701 := ctrl.TaskWIP(701)
		if !slices.Contains(lbls701, github.LabelStateError) ||
			slices.Contains(lbls701, github.LabelStateBlocked) ||
			!slices.Contains(lbls701, github.LabelStageImplement) ||
			wip701 == nil || wip701.DirtyFiles != 1 ||
			!done702.Load() {
			return false
		}
		for _, tk := range ctrl.Snapshot().Tasks {
			if tk.IssueNumber == 701 {
				return tk.State == pipeline.StateError && strings.Contains(tk.Detail, "exit status 1")
			}
		}
		return false
	})

	// Snapshot overlays lastErr onto the errored task.
	var found701 bool
	for _, tk := range ctrl.Snapshot().Tasks {
		if tk.IssueNumber == 701 {
			found701 = true
			if tk.State != pipeline.StateError || !strings.Contains(tk.Detail, "exit status 1") {
				t.Fatalf("unexpected errored task snapshot: %+v", tk)
			}
		}
	}
	if !found701 {
		t.Fatal("expected #701 in snapshot")
	}

	// Human recovers state:error -> state:ready -> #701 retries and advances to stage:verify.
	sim.setIssueLabelsDirect(701, github.LabelStateReady, github.LabelStageImplement)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitPipelineUntil(t, 3*time.Second, "#701 recovers from state:error and advances to stage:verify", func() bool {
		lbls := sim.getIssueLabels(701)
		return slices.Contains(lbls, github.LabelStageVerify) && attempts701.Load() >= 2
	})
}

func TestPipelineController_CloseoutBypassesMaxParallelWithoutDoubleDispatch(t *testing.T) {
	t.Run("ReadyCloseoutDispatchesWhileMaxParallelLLMSlotsAreFull", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(801, "LLM worker 1", testIssueContractBody("source/llm1"), github.LabelStateReady, github.LabelStageImplement)
		sim.addIssue(802, "LLM worker 2", testIssueContractBody("source/llm2"), github.LabelStateReady, github.LabelStageImplement)

		llmStarted := make(chan int, 4)
		releaseLLM := make(chan struct{})
		var closeoutCount atomic.Int32

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       2,
			Interval:          5 * time.Second,
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				switch task.WorkKind {
				case pipeline.WorkImplementInitial:
					llmStarted <- task.IssueNumber
					select {
					case <-releaseLLM:
						sim.createPR(task.IssueNumber, fmt.Sprintf("sha-%d", task.IssueNumber), false, greenCIChecks())
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				case pipeline.WorkVerifyCloseout:
					closeoutCount.Add(1)
					sim.closeIssueAndPR(task.IssueNumber, task.PRNumber)
					return nil
				default:
					return nil
				}
			},
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}

		// Wait until both maxParallel=2 LLM slots are actively occupied by #801 and #802.
		for i := 0; i < 2; i++ {
			select {
			case <-llmStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for LLM workers to occupy both maxParallel slots")
			}
		}

		// Add #803 ready for WorkVerifyCloseout while both LLM slots are still blocked.
		sim.addIssue(803, "Ready closeout", testIssueContractBody("source/c803"), github.LabelStateInProgress, github.LabelStageVerify)
		pr803 := sim.createPR(803, "sha-803", false, greenCIChecks())
		sim.updatePR(pr803, func(p *github.PRSummary) {
			p.ReviewDecision = "APPROVED"
			p.Reviews = append(p.Reviews, github.ReviewRecord{
				State:       "APPROVED",
				Body:        "APPROVE",
				SubmittedAt: "2026-01-01T00:01:00Z",
				Commit:      &github.ReviewCommit{OID: p.HeadRefOID},
			})
		})
		if err := ctrl.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}

		// #803 closeout must dispatch and complete immediately even with 2/2 LLM workers still blocked.
		waitPipelineUntil(t, 2*time.Second, "ready closeout #803 completes while LLM slots are full", func() bool {
			return closeoutCount.Load() == 1 && slices.Contains(sim.getIssueLabels(803), github.LabelStateDone)
		})

		close(releaseLLM)
	})

	t.Run("ActiveCloseoutNeverBlocksLLMSlotsAndNeverDoubleDispatches", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(811, "Active closeout", testIssueContractBody("source/c811"), github.LabelStateInProgress, github.LabelStageVerify)
		pr811 := sim.createPR(811, "sha-811", false, greenCIChecks())
		sim.updatePR(pr811, func(p *github.PRSummary) {
			p.ReviewDecision = "APPROVED"
			p.Reviews = append(p.Reviews, github.ReviewRecord{
				State:       "APPROVED",
				Body:        "APPROVE",
				SubmittedAt: "2026-01-01T00:01:00Z",
				Commit:      &github.ReviewCommit{OID: p.HeadRefOID},
			})
		})

		closeoutStarted := make(chan struct{})
		releaseCloseout := make(chan struct{})
		var closeoutStarts atomic.Int32
		llmStarted := make(chan int, 4)
		releaseLLM := make(chan struct{})

		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:            sim.cfg,
			Agent:             pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:       2,
			Interval:          5 * time.Second,
			TransientBackoffs: []time.Duration{},
			ScanFn:            sim.scanFn(),
			ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
				switch task.WorkKind {
				case pipeline.WorkVerifyCloseout:
					if closeoutStarts.Add(1) == 1 {
						close(closeoutStarted)
					}
					select {
					case <-releaseCloseout:
						sim.closeIssueAndPR(task.IssueNumber, task.PRNumber)
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				case pipeline.WorkImplementInitial:
					llmStarted <- task.IssueNumber
					select {
					case <-releaseLLM:
						sim.createPR(task.IssueNumber, fmt.Sprintf("sha-%d", task.IssueNumber), false, greenCIChecks())
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				default:
					return nil
				}
			},
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatal(err)
		}

		select {
		case <-closeoutStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for closeout #811 to start")
		}

		// Add two LLM tasks while #811 closeout is still in-flight; also trigger Refresh to exercise activeIssues guard.
		sim.addIssue(812, "LLM task 1", testIssueContractBody("source/l812"), github.LabelStateReady, github.LabelStageImplement)
		sim.addIssue(813, "LLM task 2", testIssueContractBody("source/l813"), github.LabelStateReady, github.LabelStageImplement)
		if err := ctrl.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}

		startedIDs := make(map[int]bool)
		for i := 0; i < 2; i++ {
			select {
			case id := <-llmStarted:
				startedIDs[id] = true
			case <-time.After(2 * time.Second):
				t.Fatal("active closeout #811 blocked maxParallel=2 LLM workers from launching")
			}
		}
		if !startedIDs[812] || !startedIDs[813] {
			t.Fatalf("expected both LLM tasks #812 and #813 to launch alongside active closeout, got %v", startedIDs)
		}
		if got := closeoutStarts.Load(); got != 1 {
			t.Fatalf("closeout #811 launched %d times, want exactly 1 (zero double-dispatch)", got)
		}

		close(releaseCloseout)
		close(releaseLLM)
		waitPipelineUntil(t, 2*time.Second, "closeout #811 reaches Done", func() bool {
			return slices.Contains(sim.getIssueLabels(811), github.LabelStateDone)
		})
	})
}
