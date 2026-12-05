package tests

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/pipeline"
)

type fakePluggableStage struct {
	name       pipeline.StageID
	title      string
	writesCode bool

	evalFn   func(in pipeline.StageEvalInput) pipeline.StageEvalResult
	execFn   func(ctx context.Context, req pipeline.StageExecRequest) error
	verifyFn func(in pipeline.StageVerifyInput) pipeline.StageOutcome
}

func (f *fakePluggableStage) Name() pipeline.StageID { return f.name }
func (f *fakePluggableStage) Title() string          { return f.title }
func (f *fakePluggableStage) WritesCode() bool       { return f.writesCode }

func (f *fakePluggableStage) Evaluate(in pipeline.StageEvalInput) pipeline.StageEvalResult {
	if f.evalFn != nil {
		return f.evalFn(in)
	}
	return pipeline.StageEvalResult{
		WorkKind:    pipeline.WorkKind(f.name),
		SubPriority: 0,
		Detail:      "ready for " + string(f.name),
	}
}

func (f *fakePluggableStage) Execute(ctx context.Context, req pipeline.StageExecRequest) error {
	if f.execFn != nil {
		return f.execFn(ctx, req)
	}
	return nil
}

func (f *fakePluggableStage) Verify(in pipeline.StageVerifyInput) pipeline.StageOutcome {
	if f.verifyFn != nil {
		return f.verifyFn(in)
	}
	return pipeline.StageOutcome{Action: pipeline.OutcomeAdvance, Reason: string(f.name) + " passed"}
}

func TestPipelinePluggable_ManagementAndValidation(t *testing.T) {
	p := pipeline.DefaultPipeline()

	// Default pipeline structure and Columns.
	wantDefaultCols := []pipeline.ColumnSpec{
		{ID: pipeline.StageDesign, Title: "Design"},
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}
	if got := p.Columns(); !reflect.DeepEqual(got, wantDefaultCols) {
		t.Fatalf("DefaultPipeline().Columns() = %+v, want %+v", got, wantDefaultCols)
	}
	if p.NextStage(pipeline.StageDesign) != pipeline.StageImplement ||
		p.NextStage(pipeline.StageImplement) != pipeline.StageVerify ||
		p.NextStage(pipeline.StageVerify) != pipeline.StageDone ||
		p.NextStage("missing") != "" {
		t.Fatalf("unexpected DefaultPipeline NextStage chain")
	}
	if p.WritesCode(pipeline.StageDesign) || !p.WritesCode(pipeline.StageImplement) || p.WritesCode(pipeline.StageVerify) || p.WritesCode("missing") {
		t.Fatal("unexpected DefaultPipeline WritesCode flags")
	}

	// AddStage validation errors: nil, empty, reserved "done", invalid slug, duplicate.
	if err := p.AddStage(nil); err == nil {
		t.Fatal("expected nil stage to fail AddStage")
	}
	if err := p.AddStage(&fakePluggableStage{name: ""}); err == nil {
		t.Fatal("expected empty stage name to fail AddStage")
	}
	if err := p.AddStage(&fakePluggableStage{name: pipeline.StageDone}); err == nil {
		t.Fatal("expected reserved 'done' stage name to fail AddStage")
	}
	if err := p.AddStage(&fakePluggableStage{name: "Bad_Stage"}); err == nil {
		t.Fatal("expected invalid slug to fail AddStage")
	}
	if err := p.AddStage(&fakePluggableStage{name: pipeline.StageDesign}); err == nil {
		t.Fatal("expected duplicate stage name to fail AddStage")
	}

	// InsertStageBefore("verify", qaStage) inserts 4th stage between implement and verify.
	qaStage := &fakePluggableStage{name: "qa", title: "QA", writesCode: false}
	if err := p.InsertStageBefore(pipeline.StageVerify, qaStage); err != nil {
		t.Fatalf("InsertStageBefore(verify, qa) failed: %v", err)
	}
	if err := p.InsertStageBefore("nonexistent", &fakePluggableStage{name: "other"}); err == nil {
		t.Fatal("expected InsertStageBefore nonexistent target to fail")
	}
	if err := p.InsertStageBefore(pipeline.StageVerify, qaStage); err == nil {
		t.Fatal("expected duplicate InsertStageBefore to fail")
	}

	wantFourStageCols := []pipeline.ColumnSpec{
		{ID: pipeline.StageDesign, Title: "Design"},
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: "qa", Title: "QA"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}
	if got := p.Columns(); !reflect.DeepEqual(got, wantFourStageCols) {
		t.Fatalf("4-stage Columns() = %+v, want %+v", got, wantFourStageCols)
	}
	if p.NextStage(pipeline.StageImplement) != "qa" || p.NextStage("qa") != pipeline.StageVerify {
		t.Fatalf("unexpected NextStage after InsertStageBefore: impl->%q, qa->%q", p.NextStage(pipeline.StageImplement), p.NextStage("qa"))
	}
	if st, ok := p.Stage("qa"); !ok || st.Title() != "QA" {
		t.Fatalf("Stage(qa) = (%v, %v), want QA stage", st, ok)
	}

	// Pull-based Priority: verify < qa < implement < design; subPriority breaks ties within stage.
	if !(p.Priority(pipeline.StageVerify, 0) < p.Priority(pipeline.StageVerify, 1) &&
		p.Priority(pipeline.StageVerify, 1) < p.Priority("qa", 0) &&
		p.Priority("qa", 0) < p.Priority(pipeline.StageImplement, 0) &&
		p.Priority(pipeline.StageImplement, 0) < p.Priority(pipeline.StageImplement, 1) &&
		p.Priority(pipeline.StageImplement, 1) < p.Priority(pipeline.StageDesign, 0)) {
		t.Fatalf("unexpected pull-based priorities: verify0=%d verify1=%d qa0=%d impl0=%d impl1=%d design0=%d",
			p.Priority(pipeline.StageVerify, 0),
			p.Priority(pipeline.StageVerify, 1),
			p.Priority("qa", 0),
			p.Priority(pipeline.StageImplement, 0),
			p.Priority(pipeline.StageImplement, 1),
			p.Priority(pipeline.StageDesign, 0),
		)
	}

	// ReplaceStage swaps stage in place and rejects duplicates / missing target.
	qaV2 := &fakePluggableStage{name: "qa-v2", title: "QA v2", writesCode: true}
	if err := p.ReplaceStage("qa", qaV2); err != nil {
		t.Fatalf("ReplaceStage(qa, qa-v2) failed: %v", err)
	}
	if _, ok := p.Stage("qa"); ok {
		t.Fatal("old stage name 'qa' should no longer be registered after ReplaceStage")
	}
	if !p.WritesCode("qa-v2") || p.NextStage(pipeline.StageImplement) != "qa-v2" || p.NextStage("qa-v2") != pipeline.StageVerify {
		t.Fatalf("unexpected state after ReplaceStage: writesCode=%v next(impl)=%q next(qa-v2)=%q",
			p.WritesCode("qa-v2"), p.NextStage(pipeline.StageImplement), p.NextStage("qa-v2"))
	}
	if err := p.ReplaceStage("qa-v2", &fakePluggableStage{name: pipeline.StageDesign}); err == nil {
		t.Fatal("expected ReplaceStage with colliding stage name to fail")
	}
	if err := p.ReplaceStage("missing", &fakePluggableStage{name: "x"}); err == nil {
		t.Fatal("expected ReplaceStage on missing stage to fail")
	}

	// RemoveStage("design") + RemoveStage("qa-v2") produces clean 2-stage pipeline (3 columns).
	p2 := pipeline.DefaultPipeline()
	if err := p2.RemoveStage(pipeline.StageDesign); err != nil {
		t.Fatalf("RemoveStage(design) failed: %v", err)
	}
	if err := p2.RemoveStage(pipeline.StageDesign); err == nil {
		t.Fatal("expected removing already-removed stage to fail")
	}
	wantTwoStageCols := []pipeline.ColumnSpec{
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}
	if got := p2.Columns(); !reflect.DeepEqual(got, wantTwoStageCols) {
		t.Fatalf("2-stage Columns() = %+v, want %+v", got, wantTwoStageCols)
	}
	if len(p2.Stages()) != 2 || p2.NextStage(pipeline.StageImplement) != pipeline.StageVerify || p2.NextStage(pipeline.StageVerify) != pipeline.StageDone {
		t.Fatalf("unexpected 2-stage pipeline after RemoveStage(design)")
	}
}

func TestPipelinePluggable_ScanColumnsPriorityAndRemovedStage(t *testing.T) {
	_, cfg := setupTestRepo(t)

	// 1. Insert fake 4th stage "qa" before "verify" and verify Scan columns & pull-based ordering.
	p := pipeline.DefaultPipeline()
	qaStage := &fakePluggableStage{name: "qa", title: "QA"}
	if err := p.InsertStageBefore(pipeline.StageVerify, qaStage); err != nil {
		t.Fatalf("InsertStageBefore failed: %v", err)
	}

	issues := []github.IssueSummary{
		makeIssueSummary(t, 1, "Design work", "draft", "OPEN", "state:ready", "stage:design"),
		makeIssueSummary(t, 2, "Implement initial", testIssueContractBody("source/p2"), "OPEN", "state:ready", "stage:implement"),
		makeIssueSummary(t, 3, "QA custom stage", testIssueContractBody("source/p3"), "OPEN", "state:in-progress", "stage:qa"),
		makeIssueSummary(t, 4, "Verify review", testIssueContractBody("source/p4"), "OPEN", "state:in-progress", "stage:verify"),
		makeIssueSummary(t, 5, "Verify closeout", testIssueContractBody("source/p5"), "OPEN", "state:in-progress", "stage:verify"),
	}
	prs := []github.PRSummary{
		{
			Number: 400, Body: testPRContractBody("4"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "oid4",
			StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}},
		},
		{
			Number: 500, Body: testPRContractBody("5"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "oid5",
			ReviewDecision:    "APPROVED",
			Reviews:           []github.ReviewRecord{{State: "APPROVED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "oid5"}}},
			StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}},
		},
	}

	snap := pipeline.EvaluateSnapshot(cfg, issues, prs, pipeline.ScanOptions{Pipeline: p})
	if len(snap.Columns) != 5 || snap.Columns[2].ID != "qa" || snap.Columns[2].Title != "QA" {
		t.Fatalf("expected 5 dynamic columns with QA at index 2, got %+v", snap.Columns)
	}
	gotOrder := make([]int, len(snap.Tasks))
	for i, tk := range snap.Tasks {
		gotOrder[i] = tk.IssueNumber
	}
	wantOrder := []int{5, 4, 3, 2, 1}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("pull-based task order = %v, want %v", gotOrder, wantOrder)
	}
	t3 := testFindTask(t, snap, 3)
	if t3.Stage != "qa" || t3.WorkKind != "qa" || !t3.IsDispatchable() {
		t.Fatalf("expected custom stage task #3 to be dispatchable, got %+v", t3)
	}

	// 2. RemoveStage("design") -> 3 columns, and an issue labeled stage:design is marked blocked as unknown stage.
	pNoDesign := pipeline.DefaultPipeline()
	if err := pNoDesign.RemoveStage(pipeline.StageDesign); err != nil {
		t.Fatalf("RemoveStage(design) failed: %v", err)
	}
	snap2 := pipeline.EvaluateSnapshot(cfg, []github.IssueSummary{
		makeIssueSummary(t, 10, "Legacy design issue", "draft", "OPEN", "state:ready", "stage:design"),
		makeIssueSummary(t, 11, "Ready implement", testIssueContractBody("source/p11"), "OPEN", "state:ready", "stage:implement"),
	}, nil, pipeline.ScanOptions{Pipeline: pNoDesign})

	if len(snap2.Columns) != 3 {
		t.Fatalf("expected 3 columns after RemoveStage(design), got %+v", snap2.Columns)
	}
	t10 := testFindTask(t, snap2, 10)
	if t10.PendingAction != pipeline.PendingActionBlock || !strings.Contains(t10.BlockReason, `unknown stage "design"`) {
		t.Fatalf("expected removed stage issue #10 blocked as unknown stage, got %+v", t10)
	}
	t11 := testFindTask(t, snap2, 11)
	if !t11.IsDispatchable() {
		t.Fatalf("expected #11 dispatchable in 2-stage pipeline, got %+v", t11)
	}
}

func TestPipelinePluggable_WritesCodeScopeLocksTier2AndTier3(t *testing.T) {
	_, cfg := setupTestRepo(t)

	p := pipeline.DefaultPipeline()
	// Custom write-code stage (WritesCode == true) and read-only stage (WritesCode == false).
	writeStage := &fakePluggableStage{name: "codegen", title: "Codegen", writesCode: true}
	readStage := &fakePluggableStage{name: "audit", title: "Audit", writesCode: false}
	if err := p.InsertStageBefore(pipeline.StageVerify, writeStage); err != nil {
		t.Fatalf("InsertStageBefore(codegen) failed: %v", err)
	}
	if err := p.InsertStageBefore(pipeline.StageVerify, readStage); err != nil {
		t.Fatalf("InsertStageBefore(audit) failed: %v", err)
	}

	t.Run("tier2_running_custom_write_stage_locks_overlapping_write_stages", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 20, "Running codegen", testIssueContractBody("source/shared"), "OPEN", "state:in-progress", "stage:codegen"),
			makeIssueSummary(t, 21, "Implement overlapping running codegen", testIssueContractBody("source/shared/a.go"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 22, "Codegen overlapping running codegen", testIssueContractBody("source/shared/b.go"), "OPEN", "state:ready", "stage:codegen"),
			makeIssueSummary(t, 23, "Audit overlapping running codegen", testIssueContractBody("source/shared/c.go"), "OPEN", "state:ready", "stage:audit"),
			makeIssueSummary(t, 24, "Running audit", testIssueContractBody("source/readonly"), "OPEN", "state:in-progress", "stage:audit"),
			makeIssueSummary(t, 25, "Implement overlapping running audit", testIssueContractBody("source/readonly/x.go"), "OPEN", "state:ready", "stage:implement"),
		}

		snap := pipeline.EvaluateSnapshot(cfg, issues, nil, pipeline.ScanOptions{
			Pipeline: p,
			Running: []pipeline.RunningTask{
				{IssueNumber: 20, Stage: "codegen"},
				{IssueNumber: 24, Stage: "audit"},
			},
		})

		t21 := testFindTask(t, snap, 21)
		if t21.SchedulerStatus != pipeline.SchedulerWaiting || t21.ConflictWith != 20 {
			t.Fatalf("#21 implement should wait on Tier 2 lock from running WritesCode stage #20, got %+v", t21)
		}
		t22 := testFindTask(t, snap, 22)
		if t22.SchedulerStatus != pipeline.SchedulerWaiting || t22.ConflictWith != 20 {
			t.Fatalf("#22 codegen should wait on Tier 2 lock from running WritesCode stage #20, got %+v", t22)
		}
		t23 := testFindTask(t, snap, 23)
		if !t23.IsDispatchable() || t23.ConflictWith != 0 {
			t.Fatalf("#23 read-only audit stage must NOT wait on Tier 2 write lock, got %+v", t23)
		}
		t25 := testFindTask(t, snap, 25)
		if !t25.IsDispatchable() || t25.ConflictWith != 0 {
			t.Fatalf("#25 implement must NOT wait on running read-only audit #24, got %+v", t25)
		}
	})

	t.Run("tier3_pending_order_lock_for_custom_write_stage_only", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 30, "Earlier codegen", testIssueContractBody("source/mod"), "OPEN", "state:ready", "stage:codegen"),
			makeIssueSummary(t, 31, "Later codegen overlapping", testIssueContractBody("source/mod/sub.go"), "OPEN", "state:ready", "stage:codegen"),
			makeIssueSummary(t, 32, "Audit 1 overlapping", testIssueContractBody("source/audit"), "OPEN", "state:ready", "stage:audit"),
			makeIssueSummary(t, 33, "Audit 2 overlapping", testIssueContractBody("source/audit/sub.go"), "OPEN", "state:ready", "stage:audit"),
		}

		snap := pipeline.EvaluateSnapshot(cfg, issues, nil, pipeline.ScanOptions{Pipeline: p})

		t30 := testFindTask(t, snap, 30)
		if !t30.IsDispatchable() || t30.ConflictWith != 0 {
			t.Fatalf("#30 earliest codegen candidate should be dispatchable, got %+v", t30)
		}
		t31 := testFindTask(t, snap, 31)
		if t31.SchedulerStatus != pipeline.SchedulerWaiting || t31.ConflictWith != 30 || t31.IsDispatchable() {
			t.Fatalf("#31 overlapping codegen should wait on Tier 3 lock from #30, got %+v", t31)
		}
		t32 := testFindTask(t, snap, 32)
		t33 := testFindTask(t, snap, 33)
		if !t32.IsDispatchable() || !t33.IsDispatchable() {
			t.Fatalf("read-only audit stages (#32, #33) should both be dispatchable without Tier 3 lock: #32=%+v #33=%+v", t32, t33)
		}

		// PlanDispatchWithPipeline serializes overlapping custom WritesCode stages while allowing read-only stages in parallel.
		batch := pipeline.PlanDispatchWithPipeline(p, snap.Tasks, map[int]bool{}, nil, 4, true)
		gotIDs := make([]int, len(batch))
		for i, tk := range batch {
			gotIDs[i] = tk.IssueNumber
		}
		wantIDs := []int{32, 33, 30}
		if !reflect.DeepEqual(gotIDs, wantIDs) {
			t.Fatalf("PlanDispatchWithPipeline IDs = %v, want %v", gotIDs, wantIDs)
		}
	})
}

func TestPipelinePluggable_ControllerLifecycleAdvanceRejectCompleteBlock(t *testing.T) {
	sim := newSimGitHub()

	// Add 4 issues exercising every outcome on the inserted "qa" stage:
	// - #101: implement -> qa (Advance) -> verify -> done
	// - #102: qa (Reject -> implement) -> stays at implement after label mutation
	// - #103: qa (Block) -> state:blocked + stage:qa
	// - #104: qa (Complete) -> state:done + stage:done
	sim.addIssue(101, "Advance through custom stage", testIssueContractBody("source/s101"), github.LabelStateReady, github.LabelStageImplement)
	sim.addIssue(102, "Reject from custom stage", testIssueContractBody("source/s102"), github.LabelStateReady, "stage:qa")
	sim.addIssue(103, "Block in custom stage", testIssueContractBody("source/s103"), github.LabelStateReady, "stage:qa")
	sim.addIssue(104, "Complete from custom stage", testIssueContractBody("source/s104"), github.LabelStateReady, "stage:qa")

	// Track which issues have already executed in our in-memory stages.
	var mu sync.Mutex
	executedStages := make(map[int][]pipeline.StageID)
	recordExec := func(issueNum int, sg pipeline.StageID) {
		mu.Lock()
		executedStages[issueNum] = append(executedStages[issueNum], sg)
		mu.Unlock()
	}
	qaExecuted := make(map[int]bool)

	// Custom in-memory 4th stage inserted before "verify" via InsertStageBefore.
	qaStage := &fakePluggableStage{
		name:       "qa",
		title:      "QA",
		writesCode: false,
		evalFn: func(in pipeline.StageEvalInput) pipeline.StageEvalResult {
			return pipeline.StageEvalResult{
				WorkKind:    "qa-check",
				SubPriority: 0,
				Detail:      "ready for QA",
			}
		},
		execFn: func(_ context.Context, req pipeline.StageExecRequest) error {
			recordExec(req.Task.IssueNumber, "qa")
			mu.Lock()
			qaExecuted[req.Task.IssueNumber] = true
			mu.Unlock()
			return nil
		},
		verifyFn: func(in pipeline.StageVerifyInput) pipeline.StageOutcome {
			mu.Lock()
			ran := qaExecuted[in.StartTask.IssueNumber]
			mu.Unlock()
			if !ran {
				return pipeline.StageOutcome{Action: pipeline.OutcomeBlock, Reason: "qa did not execute"}
			}
			switch in.StartTask.IssueNumber {
			case 101:
				return pipeline.StageOutcome{Action: pipeline.OutcomeAdvance, Reason: "qa passed for #101"}
			case 102:
				return pipeline.StageOutcome{Action: pipeline.OutcomeReject, TargetStage: pipeline.StageImplement, Reason: "qa failed; rework required"}
			case 103:
				return pipeline.StageOutcome{Action: pipeline.OutcomeBlock, Reason: "qa found unrecoverable defect"}
			case 104:
				return pipeline.StageOutcome{Action: pipeline.OutcomeComplete, Reason: "qa fast-tracked completion", ConfirmedDone: true}
			default:
				return pipeline.StageOutcome{Action: pipeline.OutcomeAdvance}
			}
		},
	}

	// Replace Implement and Verify with lightweight in-memory wrappers delegating Evaluate/Verify
	// to the real ImplementStage/VerifyStage so we test real Stage.Execute & Stage.Verify dispatch
	// directly through Controller without passing ExecFn!
	realImpl := pipeline.ImplementStage{}
	realVerify := pipeline.VerifyStage{}

	inMemImpl := &fakePluggableStage{
		name:       pipeline.StageImplement,
		title:      "Implement",
		writesCode: true,
		evalFn:     realImpl.Evaluate,
		verifyFn:   realImpl.Verify,
		execFn: func(_ context.Context, req pipeline.StageExecRequest) error {
			recordExec(req.Task.IssueNumber, pipeline.StageImplement)
			if req.Task.IssueNumber == 101 {
				// Simulate opening a healthy non-Draft PR with green CI; leave labels at stage:implement
				// so ImplementStage.Verify returns OutcomeAdvance and Controller routes via NextStage("implement") == "qa"!
				sim.createPR(101, "sha101", false, []github.StatusCheckRecord{
					{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"},
				})
				return nil
			}
			// Issue #102 arrived via QA Reject; simulate blocking or pausing by leaving no PR -> verify blocks,
			// OR open PR? Let's keep #102 with an existing failing PR? Wait: #102 has no PR so Implement opens PR?
			// To stop #102 cleanly after confirming QA rejected it back to implement, mark it blocked in implement.
			sim.setIssueLabelsDirect(req.Task.IssueNumber, github.LabelStateBlocked, github.LabelStageImplement)
			return nil
		},
	}

	inMemVerify := &fakePluggableStage{
		name:       pipeline.StageVerify,
		title:      "Verify",
		writesCode: false,
		evalFn:     realVerify.Evaluate,
		verifyFn:   realVerify.Verify,
		execFn: func(_ context.Context, req pipeline.StageExecRequest) error {
			recordExec(req.Task.IssueNumber, pipeline.StageVerify)
			switch req.Task.WorkKind {
			case pipeline.WorkVerifyReview:
				sim.updatePR(req.Task.PRNumber, func(p *github.PRSummary) {
					p.ReviewDecision = "APPROVED"
					p.Reviews = append(p.Reviews, github.ReviewRecord{
						State:       "APPROVED",
						SubmittedAt: "2026-01-01T00:00:01Z",
						Commit:      &github.ReviewCommit{OID: req.Task.PRHeadOID},
					})
				})
			case pipeline.WorkVerifyCloseout:
				sim.closeIssueAndPR(req.Task.IssueNumber, req.Task.PRNumber)
			}
			return nil
		},
	}

	p := pipeline.DefaultPipeline()
	if err := p.ReplaceStage(pipeline.StageImplement, inMemImpl); err != nil {
		t.Fatalf("ReplaceStage(implement) failed: %v", err)
	}
	if err := p.ReplaceStage(pipeline.StageVerify, inMemVerify); err != nil {
		t.Fatalf("ReplaceStage(verify) failed: %v", err)
	}
	if err := p.InsertStageBefore(pipeline.StageVerify, qaStage); err != nil {
		t.Fatalf("InsertStageBefore(verify, qa) failed: %v", err)
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:       sim.cfg,
		Pipeline:     p,
		MaxParallel:  4,
		Interval:     time.Hour,
		ScanFn:       sim.scanFn(),
		LabelMutator: sim.mutator(),
		CheckBranchFn: func(_ context.Context, _, dev string) pipeline.BranchCheck {
			return pipeline.BranchCheck{OnDev: true, DevBranch: dev}
		},
	})
	defer ctrl.Close()

	// Verify dynamic 5-column Snapshot before starting.
	waitPipelineUntil(t, 2*time.Second, "initial scan has 5 dynamic columns", func() bool {
		snap := ctrl.Snapshot()
		return len(snap.Columns) == 5 && snap.Columns[2].ID == "qa" && len(snap.Tasks) == 4
	})

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	// Wait until all 4 scenarios reach their expected terminal/settled states:
	// - #101: Done (via implement -> qa -> verify -> done)
	// - #102: routed back from qa -> implement (and then blocked in our mock implement)
	// - #103: state:blocked + stage:qa
	// - #104: state:done + stage:done (completed directly from qa)
	waitPipelineUntil(t, 5*time.Second, "all 4 pluggable stage lifecycle outcomes settle", func() bool {
		l101 := sim.getIssueLabels(101)
		l102 := sim.getIssueLabels(102)
		l103 := sim.getIssueLabels(103)
		l104 := sim.getIssueLabels(104)

		ok101 := slices.Contains(l101, github.LabelStateDone) && slices.Contains(l101, github.LabelStageDone)
		ok102 := slices.Contains(l102, github.LabelStageImplement) && slices.Contains(l102, github.LabelStateBlocked)
		ok103 := slices.Contains(l103, github.LabelStateBlocked) && slices.Contains(l103, "stage:qa")
		ok104 := slices.Contains(l104, github.LabelStateDone) && slices.Contains(l104, github.LabelStageDone)
		return ok101 && ok102 && ok103 && ok104
	})

	// Verify #101 traversed implement -> qa -> verify -> verify(closeout) in exact order!
	mu.Lock()
	got101 := slices.Clone(executedStages[101])
	got102 := slices.Clone(executedStages[102])
	got103 := slices.Clone(executedStages[103])
	got104 := slices.Clone(executedStages[104])
	mu.Unlock()

	want101 := []pipeline.StageID{pipeline.StageImplement, "qa", pipeline.StageVerify, pipeline.StageVerify}
	if !reflect.DeepEqual(got101, want101) {
		t.Fatalf("#101 stage execution sequence = %v, want %v", got101, want101)
	}
	want102 := []pipeline.StageID{"qa", pipeline.StageImplement}
	if !reflect.DeepEqual(got102, want102) {
		t.Fatalf("#102 reject execution sequence = %v, want %v", got102, want102)
	}
	if !reflect.DeepEqual(got103, []pipeline.StageID{"qa"}) {
		t.Fatalf("#103 block execution sequence = %v, want [qa]", got103)
	}
	if !reflect.DeepEqual(got104, []pipeline.StageID{"qa"}) {
		t.Fatalf("#104 complete execution sequence = %v, want [qa]", got104)
	}

	// Verify #101 and #104 are archived as Done in Controller Snapshot.
	waitPipelineUntil(t, 2*time.Second, "controller snapshot archives #101 and #104 as Done", func() bool {
		snap := ctrl.Snapshot()
		var done101, done104 bool
		for _, tk := range snap.Tasks {
			if tk.IssueNumber == 101 && tk.State == pipeline.StateDone && tk.Stage == pipeline.StageDone {
				done101 = true
			}
			if tk.IssueNumber == 104 && tk.State == pipeline.StateDone && tk.Stage == pipeline.StageDone {
				done104 = true
			}
		}
		return done101 && done104
	})
}

func TestPipelinePluggable_RemoveDesignTwoStageController(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(201, "Two stage flow", testIssueContractBody("source/two"), github.LabelStateReady, github.LabelStageImplement)

	p := pipeline.DefaultPipeline()
	if err := p.RemoveStage(pipeline.StageDesign); err != nil {
		t.Fatalf("RemoveStage(design) failed: %v", err)
	}

	// Replace implement and verify with in-memory stages where verify returns OutcomeAdvance on the final stage,
	// verifying that advancing past the last stage transitions to StateDone + StageDone via NextStage == StageDone.
	var mu sync.Mutex
	ranImpl := false
	ranVerify := false

	if err := p.ReplaceStage(pipeline.StageImplement, &fakePluggableStage{
		name:       pipeline.StageImplement,
		title:      "Implement",
		writesCode: true,
		execFn: func(_ context.Context, _ pipeline.StageExecRequest) error {
			mu.Lock()
			ranImpl = true
			mu.Unlock()
			return nil
		},
		verifyFn: func(_ pipeline.StageVerifyInput) pipeline.StageOutcome {
			mu.Lock()
			ok := ranImpl
			mu.Unlock()
			if ok {
				return pipeline.StageOutcome{Action: pipeline.OutcomeAdvance, Reason: "implement finished"}
			}
			return pipeline.StageOutcome{Action: pipeline.OutcomeBlock, Reason: "did not run"}
		},
	}); err != nil {
		t.Fatalf("ReplaceStage(implement) failed: %v", err)
	}
	if err := p.ReplaceStage(pipeline.StageVerify, &fakePluggableStage{
		name:       pipeline.StageVerify,
		title:      "Verify",
		writesCode: false,
		execFn: func(_ context.Context, _ pipeline.StageExecRequest) error {
			mu.Lock()
			ranVerify = true
			mu.Unlock()
			return nil
		},
		verifyFn: func(_ pipeline.StageVerifyInput) pipeline.StageOutcome {
			mu.Lock()
			ok := ranVerify
			mu.Unlock()
			if ok {
				// Final stage returns OutcomeAdvance -> Controller checks NextStage("verify") == StageDone -> Done!
				return pipeline.StageOutcome{Action: pipeline.OutcomeAdvance, Reason: "final stage advanced to done"}
			}
			return pipeline.StageOutcome{Action: pipeline.OutcomeBlock, Reason: "did not run"}
		},
	}); err != nil {
		t.Fatalf("ReplaceStage(verify) failed: %v", err)
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:       sim.cfg,
		Pipeline:     p,
		MaxParallel:  2,
		Interval:     time.Hour,
		ScanFn:       sim.scanFn(),
		LabelMutator: sim.mutator(),
		CheckBranchFn: func(_ context.Context, _, dev string) pipeline.BranchCheck {
			return pipeline.BranchCheck{OnDev: true, DevBranch: dev}
		},
	})
	defer ctrl.Close()

	waitPipelineUntil(t, 2*time.Second, "2-stage controller snapshot exposes 3 columns", func() bool {
		snap := ctrl.Snapshot()
		return len(snap.Columns) == 3 &&
			snap.Columns[0].ID == pipeline.StageImplement &&
			snap.Columns[1].ID == pipeline.StageVerify &&
			snap.Columns[2].ID == pipeline.StageDone
	})

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetPipelineState(On) failed: %v", err)
	}

	waitPipelineUntil(t, 4*time.Second, "#201 completes through 2-stage implement -> verify -> done pipeline", func() bool {
		lbls := sim.getIssueLabels(201)
		return slices.Contains(lbls, github.LabelStateDone) && slices.Contains(lbls, github.LabelStageDone)
	})
}
