package tests

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestPipelineStage_ZeroUIImports(t *testing.T) {
	forbidden := []string{
		"github.com/charmbracelet/bubbletea",
		"github.com/charmbracelet/lipgloss",
		"github.com/charmbracelet/x/ansi",
		"github.com/ebitengine/purego",
		"github.com/AwayerCode/Andon/source/ui",
	}

	pipelineDir := filepath.Join("..", "source", "pipeline")
	entries, err := os.ReadDir(pipelineDir)
	if err != nil {
		t.Fatalf("failed reading source/pipeline: %v", err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(pipelineDir, e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("failed parsing %s: %v", e.Name(), err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if p == bad || strings.HasPrefix(p, bad+"/") {
					t.Fatalf("source/pipeline/%s imports forbidden package %q", e.Name(), p)
				}
			}
		}
	}

	cmd := exec.Command("go", "list", "-f", `{{join .Deps "\n"}}`, "github.com/AwayerCode/Andon/source/pipeline")
	cmd.Dir = ".."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list deps failed: %v\n%s", err, string(out))
	}
	for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}
		for _, bad := range forbidden {
			if dep == bad || strings.HasPrefix(dep, bad+"/") {
				t.Fatalf("source/pipeline transitively depends on forbidden package %q", dep)
			}
		}
	}
}

func TestPipelineStage_TimeoutsAndAgentResolution(t *testing.T) {
	if got := pipeline.DefaultStageTimeoutForWork(pipeline.WorkDesign); got != 10*time.Minute {
		t.Fatalf("WorkDesign default timeout = %s, want 10m", got)
	}
	if got := pipeline.DefaultStageTimeoutForWork(pipeline.WorkImplementInitial); got != 25*time.Minute {
		t.Fatalf("WorkImplementInitial default timeout = %s, want 25m", got)
	}
	if got := pipeline.DefaultStageTimeoutForWork(pipeline.WorkImplementRework); got != 15*time.Minute {
		t.Fatalf("WorkImplementRework default timeout = %s, want 15m", got)
	}
	if got := pipeline.DefaultStageTimeoutForWork(pipeline.WorkVerifyReview); got != 10*time.Minute {
		t.Fatalf("WorkVerifyReview default timeout = %s, want 10m", got)
	}
	if got := pipeline.DefaultStageTimeoutForWork(pipeline.WorkVerifyCloseout); got != 5*time.Minute {
		t.Fatalf("WorkVerifyCloseout default timeout = %s, want 5m", got)
	}

	cfg := &shared.Config{
		Auto: shared.AutoConfig{
			StageTimeout: "18m",
			IdleTimeout:  "2m",
			Default:      shared.AgentRoleConfig{Agent: "claude", Model: "sonnet", Timeout: "12m"},
			Stages: shared.AutoStagesConfig{
				Design:    shared.AgentRoleConfig{Agent: "agy", Model: "gemini-pro", Timeout: "8m"},
				Implement: shared.AgentRoleConfig{Agent: "codex", Model: "gpt-5", Effort: "high", Timeout: "20m"},
				Verify:    shared.AgentRoleConfig{Agent: "claude", Model: "opus", Timeout: "9m"},
			},
		},
	}

	// Stage-specific config beats global stageTimeout; explicit override beats everything; closeout caps at 5m.
	if got := pipeline.EffectiveStageTimeout(cfg, pipeline.WorkDesign, 0, false); got != 8*time.Minute {
		t.Fatalf("Design configured timeout = %s, want 8m", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfg, pipeline.WorkImplementInitial, 0, false); got != 20*time.Minute {
		t.Fatalf("Implement configured timeout = %s, want 20m", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfg, pipeline.WorkVerifyReview, 0, false); got != 9*time.Minute {
		t.Fatalf("Verify configured timeout = %s, want 9m", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfg, pipeline.WorkVerifyCloseout, 0, false); got != 5*time.Minute {
		t.Fatalf("Closeout timeout should cap at 5m, got %s", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfg, pipeline.WorkDesign, 7*time.Minute, true); got != 7*time.Minute {
		t.Fatalf("Explicit timeout override = %s, want 7m", got)
	}
	if got := pipeline.EffectiveIdleTimeout(cfg, 0, false); got != 2*time.Minute {
		t.Fatalf("Idle timeout from config = %s, want 2m", got)
	}
	if got := pipeline.EffectiveIdleTimeout(cfg, 45*time.Second, true); got != 45*time.Second {
		t.Fatalf("Explicit idle timeout = %s, want 45s", got)
	}

	// Stage agent resolution (including design, implement, verify, explicit override, env override).
	designSpec, err := pipeline.ResolveStageAgent(cfg, "", pipeline.StageDesign, func(string) string { return "" }, nil)
	if err != nil || designSpec.Name != "agy" || designSpec.PromptFlag != "-p" || designSpec.ShortLabel() != "agy / gemini-pro" {
		t.Fatalf("unexpected design agent spec: %+v, err=%v", designSpec, err)
	}
	implSpec, err := pipeline.ResolveStageAgent(cfg, "", pipeline.StageImplement, func(string) string { return "" }, nil)
	if err != nil || implSpec.Name != "codex" || implSpec.ShortLabel() != "codex / gpt-5" {
		t.Fatalf("unexpected implement agent spec: %+v, err=%v", implSpec, err)
	}
	verifySpec, err := pipeline.ResolveStageAgent(cfg, "", pipeline.StageVerify, func(string) string { return "" }, nil)
	if err != nil || verifySpec.Name != "claude" || verifySpec.ShortLabel() != "claude / opus" {
		t.Fatalf("unexpected verify agent spec: %+v, err=%v", verifySpec, err)
	}
	explicitSpec, err := pipeline.ResolveStageAgent(cfg, "custom-cli --flag", pipeline.StageDesign, func(string) string { return "" }, nil)
	if err != nil || explicitSpec.Name != "custom-cli" || len(explicitSpec.Args) != 1 || explicitSpec.Args[0] != "--flag" {
		t.Fatalf("unexpected explicit agent spec: %+v, err=%v", explicitSpec, err)
	}
}

func TestPipelineStage_VerifyStageOutcome(t *testing.T) {
	t.Run("Design_ContractWrittenWhileStillStageDesign_Advances", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, State: pipeline.StateReady, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{
			IssueNumber:   1,
			State:         pipeline.StateInProgress,
			Stage:         pipeline.StageDesign,
			StageState:    pipeline.StageError,
			PendingAction: pipeline.PendingActionError,
			BlockReason:   "stage::design inconsistent: Issue already has a valid YAML contract",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeAdvance {
			t.Fatalf("got %+v, want OutcomeAdvance", out)
		}
	})

	t.Run("Design_AlreadyAdvancedByAndonIssueUpdate_Confirmed", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageImplement, StageState: pipeline.StagePending, WorkKind: pipeline.WorkImplementInitial}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("Design_ExplicitError_Respected", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageDesign, StageState: pipeline.StageError}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("Design_ZeroProgress_Errors", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageDesign, StageState: pipeline.StagePending, WorkKind: pipeline.WorkDesign}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeError {
			t.Fatalf("got %+v, want OutcomeError", out)
		}
	})

	t.Run("ImplementInitial_NonDraftPRCreated_AdvancesToVerify", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 2, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
		post := pipeline.Task{
			IssueNumber:   2,
			State:         pipeline.StateInProgress,
			Stage:         pipeline.StageImplement,
			StageState:    pipeline.StageError,
			OpenPRCount:   1,
			PRNumber:      20,
			PRHeadOID:     "abc111",
			PendingAction: pipeline.PendingActionError,
			BlockReason:   "stage::implement inconsistent: PR #20 does not require implementation work",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementInitial, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeAdvance {
			t.Fatalf("got %+v, want OutcomeAdvance", out)
		}
	})

	t.Run("ImplementInitial_DraftPR_ErrorsWithWIP", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 2, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
		post := pipeline.Task{
			IssueNumber: 2,
			State:       pipeline.StateInProgress,
			Stage:       pipeline.StageImplement,
			StageState:  pipeline.StageWaiting,
			OpenPRCount: 1,
			PRNumber:    20,
			PRIsDraft:   true,
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementInitial, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeError || !out.InspectWIP {
			t.Fatalf("got %+v, want OutcomeError + InspectWIP", out)
		}
	})

	t.Run("ImplementInitial_ZeroProgress_ErrorsWithWIP", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 2, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
		post := pipeline.Task{IssueNumber: 2, State: pipeline.StateInProgress, Stage: pipeline.StageImplement, StageState: pipeline.StagePending, WorkKind: pipeline.WorkImplementInitial}
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementInitial, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeError || !out.InspectWIP {
			t.Fatalf("got %+v, want OutcomeError + InspectWIP", out)
		}
	})

	t.Run("ImplementRework_NewHeadOID_AdvancesAndRecordsRework", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 3, Stage: pipeline.StageImplement, OpenPRCount: 1, PRNumber: 30, PRHeadOID: "sha1", WorkKind: pipeline.WorkImplementRework}
		post := pipeline.Task{
			IssueNumber:   3,
			State:         pipeline.StateInProgress,
			Stage:         pipeline.StageImplement,
			StageState:    pipeline.StageError,
			OpenPRCount:   1,
			PRNumber:      30,
			PRHeadOID:     "sha2",
			PendingAction: pipeline.PendingActionError,
			BlockReason:   "stage::implement inconsistent: PR #30 does not require implementation work",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementRework, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeAdvance || !out.RecordRework || out.NewHeadOID != "sha2" {
			t.Fatalf("got %+v, want OutcomeAdvance + RecordRework(sha2)", out)
		}
	})

	t.Run("ImplementRework_SameHeadOID_ErrorsWithWIP", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 3, Stage: pipeline.StageImplement, OpenPRCount: 1, PRNumber: 30, PRHeadOID: "sha1", WorkKind: pipeline.WorkImplementRework}
		post := start
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementRework, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeError || !out.InspectWIP {
			t.Fatalf("got %+v, want OutcomeError + InspectWIP", out)
		}
	})

	t.Run("VerifyReview_ApproveBoundToHead_Confirmed", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := pipeline.Task{IssueNumber: 4, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, StageState: pipeline.StagePending, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyCloseout}
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("VerifyReview_ApproveBoundToHead_CIPendingWaits", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := pipeline.Task{
			IssueNumber: 4,
			State:       pipeline.StateInProgress,
			Stage:       pipeline.StageVerify,
			StageState:  pipeline.StageWaiting,
			OpenPRCount: 1,
			PRNumber:    40,
			PRHeadOID:   "sha1",
			WorkKind:    pipeline.WorkNone,
			WaitReason:  "pending CI check(s): ci(IN_PROGRESS)",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("VerifyReview_RequestChanges_RoutesOrErrorsAtLimit", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := pipeline.Task{
			IssueNumber:   4,
			State:         pipeline.StateInProgress,
			Stage:         pipeline.StageVerify,
			StageState:    pipeline.StagePending,
			OpenPRCount:   1,
			PRNumber:      40,
			PRHeadOID:     "sha1",
			ReviewRounds:  1,
			PendingAction: pipeline.PendingActionRouteToImplement,
			Detail:        "REQUEST_CHANGES (round 1/3)",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 1)
		if out.Action != pipeline.OutcomeReject || out.TargetStage != pipeline.StageImplement {
			t.Fatalf("under limit: got %+v, want OutcomeReject(implement)", out)
		}
		// At in-memory rework limit -> errors even though ReviewRounds < maxRounds!
		outLimit := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 3)
		if outLimit.Action != pipeline.OutcomeError {
			t.Fatalf("at rework limit: got %+v, want OutcomeError", outLimit)
		}
	})

	t.Run("VerifyReview_ConcurrentExternalPush_NaturalContinuation", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := pipeline.Task{IssueNumber: 4, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha-ext", WorkKind: pipeline.WorkVerifyReview}
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("concurrent external push should not block; got %+v", out)
		}
	})

	t.Run("VerifyReview_ZeroProgressOnSameHead_Errors", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := start
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeError {
			t.Fatalf("got %+v, want OutcomeError", out)
		}
	})

	t.Run("VerifyCloseout_DisappearedOrClosedDone_Completes", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 5, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 50, WorkKind: pipeline.WorkVerifyCloseout}
		outMissing := pipeline.VerifyStageOutcome(pipeline.WorkVerifyCloseout, start, pipeline.Task{}, false, 3, 0)
		if outMissing.Action != pipeline.OutcomeComplete || !outMissing.ConfirmedDone {
			t.Fatalf("closed/disappeared: got %+v, want OutcomeComplete", outMissing)
		}
		outStillOpen := pipeline.VerifyStageOutcome(pipeline.WorkVerifyCloseout, start, start, true, 3, 0)
		if outStillOpen.Action != pipeline.OutcomeError {
			t.Fatalf("still open after exit 0: got %+v, want OutcomeError", outStillOpen)
		}
	})
}

func TestPipelineStage_PlanDispatch(t *testing.T) {
	tasks := []pipeline.Task{
		{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, StageState: pipeline.StagePending, OpenPRCount: 1, Scope: []string{"source/a"}, WorkKind: pipeline.WorkVerifyCloseout},
		{IssueNumber: 2, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, StageState: pipeline.StagePending, OpenPRCount: 1, Scope: []string{"source/b"}, WorkKind: pipeline.WorkVerifyReview},
		{IssueNumber: 3, State: pipeline.StateInProgress, Stage: pipeline.StageImplement, StageState: pipeline.StagePending, OpenPRCount: 1, Scope: []string{"source/c"}, WorkKind: pipeline.WorkImplementRework},
		{IssueNumber: 4, State: pipeline.StateReady, Stage: pipeline.StageImplement, StageState: pipeline.StagePending, OpenPRCount: 0, Scope: []string{"source/c/sub"}, WorkKind: pipeline.WorkImplementInitial},
		{IssueNumber: 5, State: pipeline.StateReady, Stage: pipeline.StageImplement, StageState: pipeline.StagePending, OpenPRCount: 0, Scope: []string{"source/d"}, WorkKind: pipeline.WorkImplementInitial},
		{IssueNumber: 6, State: pipeline.StateReady, Stage: pipeline.StageDesign, StageState: pipeline.StagePending, Scope: []string{"source/d"}, WorkKind: pipeline.WorkDesign},
	}

	// autoClose=false skips #1; #2 (review), #3 (rework), #4 (overlapping scope — allowed in isolated worktree),
	// and #5 (initial) are dispatched in pull-priority order up to maxParallel=4.
	batch := pipeline.PlanDispatch(tasks, map[int]bool{}, nil, 4, false)
	if len(batch) != 4 {
		t.Fatalf("expected 4 tasks dispatched, got %d: %+v", len(batch), batch)
	}
	gotIDs := []int{batch[0].IssueNumber, batch[1].IssueNumber, batch[2].IssueNumber, batch[3].IssueNumber}
	wantIDs := []int{2, 3, 4, 5}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("batch IDs = %v, want %v", gotIDs, wantIDs)
		}
	}

	// With autoClose=true and maxParallel=2, VerifyCloseout (#1) is exempt from LLM slots so #1, #2 (review), and #3 (rework) all dispatch.
	batch2 := pipeline.PlanDispatch(tasks, map[int]bool{}, nil, 2, true)
	if len(batch2) != 3 || batch2[0].IssueNumber != 1 || batch2[1].IssueNumber != 2 || batch2[2].IssueNumber != 3 {
		t.Fatalf("expected [#1, #2, #3] with autoClose=true and closeout slot exemption, got %+v", batch2)
	}

	// Even when all maxParallel=2 LLM slots are occupied (#10, #11), ready VerifyCloseout (#1) still dispatches immediately.
	batch3 := pipeline.PlanDispatch(tasks, map[int]bool{10: true, 11: true}, nil, 2, true)
	if len(batch3) != 1 || batch3[0].IssueNumber != 1 {
		t.Fatalf("expected [#1] closeout dispatched while maxParallel LLM slots full, got %+v", batch3)
	}

	// Already-active closeout (#1) must never be double-dispatched.
	batch4 := pipeline.PlanDispatch(tasks, map[int]bool{1: true, 10: true}, nil, 2, true)
	if len(batch4) != 0 {
		t.Fatalf("expected no duplicate dispatch for active closeout #1, got %+v", batch4)
	}
}

func TestPipelineStage_IsTransientStartupFailure(t *testing.T) {
	logs := &pipeline.LogBuffer{}
	logs.Append("─── [implement-initial] agy ───")
	logs.Append("unexpected EOF from upstream")

	if !pipeline.IsTransientStartupFailure(pipeline.WorkImplementInitial, 20*time.Second, errors.New("exit status 1"), logs) {
		t.Fatal("expected transient marker within 45s to be retryable")
	}
	if pipeline.IsTransientStartupFailure(pipeline.WorkImplementInitial, 50*time.Second, errors.New("exit status 1"), logs) {
		t.Fatal("expected transient marker past 45s NOT to be retryable")
	}
	if pipeline.IsTransientStartupFailure(pipeline.WorkVerifyCloseout, 2*time.Second, errors.New("unexpected EOF"), logs) {
		t.Fatal("expected closeout NEVER to be retried as transient")
	}
	if pipeline.IsTransientStartupFailure(pipeline.WorkDesign, 2*time.Second, context.DeadlineExceeded, logs) {
		t.Fatal("expected DeadlineExceeded NOT to be retryable")
	}

	// Fast exit with zero tool progress (< 15s) is retryable, but once tool progress occurs it is not.
	noToolLogs := &pipeline.LogBuffer{}
	noToolLogs.Append("─── [design] agy ───")
	if !pipeline.IsTransientStartupFailure(pipeline.WorkDesign, 3*time.Second, errors.New("exit status 1"), noToolLogs) {
		t.Fatal("expected <15s zero-tool-progress exit to be retryable")
	}
	noToolLogs.Append("[12:00:01] $ go test ./...")
	if pipeline.IsTransientStartupFailure(pipeline.WorkDesign, 3*time.Second, errors.New("exit status 1"), noToolLogs) {
		t.Fatal("expected exit after tool progress without transient marker NOT to be retryable")
	}
}

func TestPipelineStage_StreamFormattingAndLogBuffer(t *testing.T) {
	lines := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"step_type":"tool_call","tool_name":"run_command","state":"ACTIVE","tool_info":{"parameters":{"CommandLine":"go test ./..."}}}}`)
	if len(lines) != 1 || lines[0] != "$ go test ./..." {
		t.Fatalf("unexpected agy stream format: %v", lines)
	}
	codexLines := pipeline.FormatStreamLogLine(`{"type":"item.started","item":{"type":"command_execution","command":"make test"}}`)
	if len(codexLines) != 1 || codexLines[0] != "[cmd] make test" {
		t.Fatalf("unexpected codex stream format: %v", codexLines)
	}

	buf := &pipeline.LogBuffer{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				buf.Append("line")
				_ = buf.Lines()
				_ = buf.LastActivity()
			}
		}(i)
	}
	wg.Wait()
	if got := len(buf.Lines()); got != 1000 {
		t.Fatalf("expected ring buffer capped at 1000 lines, got %d", got)
	}
}

func TestPipelineStage_WorktreeAndCleanupRealGit(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit(repo, "init", "-b", "dev")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".agents/hooks.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", ".gitignore", "README.md")
	runGit(repo, "commit", "-m", "initial")

	// Add gitignored .agents/hooks.json in main repo to verify propagation into child worktree.
	if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents", "hooks.json"), []byte(`{"hooks":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &shared.Config{
		RepoRoot: repo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	// Use a unique issue number based on PID/time to avoid colliding with real /tmp worktrees.
	issueNum := 900000 + (os.Getpid() % 50000)
	wtPath := pipeline.TaskWorktreePath(issueNum)
	defer func() {
		pipeline.RemoveTaskWorktree(ctx, repo, issueNum, "feat/issue-"+strings.TrimSpace(jsonInt(issueNum)))
		_ = os.RemoveAll(wtPath)
	}()

	logs := &pipeline.LogBuffer{}
	gotPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, issueNum, logs)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	if gotPath != wtPath {
		t.Fatalf("worktree path = %q, want %q", gotPath, wtPath)
	}
	if _, err := os.Stat(filepath.Join(wtPath, ".agents", "hooks.json")); err != nil {
		t.Fatalf("expected gitignored .agents/hooks.json to be synced into worktree: %v", err)
	}
	if status := runGit(wtPath, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean worktree after hook sync, got: %q", status)
	}

	// Dirty the worktree and verify InspectIssueWorktreeWIP detects it read-only.
	if err := os.WriteFile(filepath.Join(wtPath, "wip.txt"), []byte("draft"), 0o644); err != nil {
		t.Fatal(err)
	}
	wip := pipeline.InspectIssueWorktreeWIP(ctx, repo, issueNum, "")
	if wip == nil || wip.DirtyFiles != 1 {
		t.Fatalf("expected DirtyFiles=1 from InspectIssueWorktreeWIP, got %+v", wip)
	}

	// Verify BranchCheck & SwitchToDevBranch on a feature branch.
	runGit(repo, "switch", "-c", "other-branch")
	bc := pipeline.InspectBranch(ctx, repo, "dev")
	if bc.OnDev || bc.CurrentBranch != "other-branch" || bc.Dirty {
		t.Fatalf("unexpected BranchCheck: %+v", bc)
	}
	if err := pipeline.SwitchToDevBranch(ctx, repo, "dev"); err != nil {
		t.Fatalf("SwitchToDevBranch failed: %v", err)
	}
	if bc2 := pipeline.InspectBranch(ctx, repo, "dev"); !bc2.OnDev {
		t.Fatalf("expected OnDev after switch, got %+v", bc2)
	}

	// PlanClear & ExecuteClear remove the worktree and unused branch cleanly.
	plan := pipeline.PlanClear(ctx, cfg, map[string]bool{})
	if len(plan.Worktrees) != 1 {
		t.Fatalf("expected 1 planned worktree, got %+v", plan)
	}
	res := pipeline.ExecuteClear(ctx, repo, plan)
	if res.RemovedWorktrees != 1 {
		t.Fatalf("expected RemovedWorktrees=1, got %+v", res)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s to be removed", wtPath)
	}
}

func TestPipelineStage_RealProcessManualShutdownUnder3s(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix signal trapping test")
	}

	// Provide a stub `gh` binary in PATH so pipeline.ExecuteTask(WorkDesign) runs the real
	// runAgentProcess -> configureAgentCmd + watchFastShutdown path against a subprocess that
	// traps SIGTERM and spawns a sleeping child in its process group.
	binDir := t.TempDir()
	ghStub := filepath.Join(binDir, "gh")
	ghScript := "#!/bin/sh\necho '{\"number\":77,\"title\":\"Test\",\"body\":\"draft\",\"url\":\"https://example.com/77\",\"state\":\"OPEN\",\"labels\":[{\"name\":\"task::in-progress\"},{\"name\":\"stage::design::running\"}]}'\n"
	if err := os.WriteFile(ghStub, []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	ctx = pipeline.WithShutdownGrace(ctx, 15*time.Second)
	ctx = pipeline.WithManualShutdownGrace(ctx, 400*time.Millisecond)

	agent := pipeline.AgentSpec{
		Name: "sh",
		Args: []string{"-c", "trap '' TERM; echo READY_MARKER; sleep 30"},
	}
	task := pipeline.Task{
		IssueNumber: 77,
		Stage:       pipeline.StageDesign,
		WorkKind:    pipeline.WorkDesign,
	}
	cfg := &shared.Config{
		RepoRoot: t.TempDir(),
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}
	logs := &pipeline.LogBuffer{}

	done := make(chan error, 1)
	go func() {
		done <- pipeline.ExecuteTask(ctx, cfg, agent, task, false, logs)
	}()

	// Wait until the real subprocess has installed its SIGTERM trap and printed READY_MARKER.
	deadline := time.Now().Add(3 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if strings.Contains(strings.Join(logs.Lines(), "\n"), "READY_MARKER") {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		cancel()
		t.Fatalf("timed out waiting for subprocess READY_MARKER; logs=%v", logs.Lines())
	}

	startCancel := time.Now()
	cancel()
	err := <-done
	elapsed := time.Since(startCancel)
	if err == nil {
		t.Fatal("expected non-nil error after cancelling SIGTERM-trapping subprocess")
	}
	// Despite 15s WaitDelay and trapped SIGTERM, watchFastShutdown must escalate to SIGKILL within <= 3s.
	if elapsed > 2*time.Second {
		t.Fatalf("manual process-group shutdown took %s, expected <= 2s (bound 400ms)", elapsed)
	}
}

func TestPipelineWorktree_UnifiedReuseAcrossImplementVerifyReworkCloseout(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	wtTmp := t.TempDir()
	t.Setenv("TMPDIR", wtTmp)
	t.Setenv("TMP", wtTmp)
	t.Setenv("TEMP", wtTmp)

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s (dir=%q) failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	remoteDir := filepath.Join(tmp, "origin.git")
	mainRepo := filepath.Join(tmp, "repo")
	runGit("", "init", "--bare", remoteDir)
	runGit("", "clone", remoteDir, mainRepo)
	runGit(mainRepo, "config", "user.name", "Andon Test")
	runGit(mainRepo, "config", "user.email", "test@andon.local")
	runGit(mainRepo, "checkout", "-b", "dev")
	if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte(".agents/hooks.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "app.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", ".gitignore", "app.txt")
	runGit(mainRepo, "commit", "-m", "initial")
	runGit(mainRepo, "push", "-u", "origin", "dev")
	runGit(remoteDir, "symbolic-ref", "HEAD", "refs/heads/dev")

	if err := os.MkdirAll(filepath.Join(mainRepo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(`{"hooks":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}
	issueNum := 116
	wantWT := pipeline.TaskWorktreePath(issueNum)
	defer pipeline.RemoveTaskWorktree(ctx, mainRepo, issueNum, "feat/issue-116")

	// 1. Implement: creates <tmp>/andon-worktrees/issue-116 on feat/issue-116.
	implPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, issueNum, nil)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	if implPath != wantWT {
		t.Fatalf("implPath = %q, want %q", implPath, wantWT)
	}
	if got := hook.DetectRole(hook.Payload{Cwd: implPath}); got != hook.RoleImplement {
		t.Fatalf("DetectRole during Implement = %q, want %q", got, hook.RoleImplement)
	}
	if err := os.WriteFile(filepath.Join(implPath, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(implPath, "add", "app.txt")
	runGit(implPath, "commit", "-m", "feat: v1")
	runGit(implPath, "push", "-u", "origin", "feat/issue-116")
	headOID1 := runGit(implPath, "rev-parse", "HEAD")

	// Leave dirty tracked + untracked leftovers before Verify.
	if err := os.WriteFile(filepath.Join(implPath, "app.txt"), []byte("dirty-tracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(implPath, "untracked.tmp"), []byte("junk\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Verify: reuses exact same path, force-syncs to detached headOID1, cleans leftovers, keeps hook config.
	verifyTask := pipeline.Task{
		IssueNumber: issueNum,
		PRNumber:    200,
		PRHeadRef:   "feat/issue-116",
		PRHeadOID:   headOID1,
	}
	verifyPath, err := pipeline.PrepareVerifyWorktree(ctx, cfg, verifyTask, nil)
	if err != nil {
		t.Fatalf("PrepareVerifyWorktree failed: %v", err)
	}
	if verifyPath != wantWT {
		t.Fatalf("verifyPath = %q, want %q", verifyPath, wantWT)
	}
	if gotOID := runGit(verifyPath, "rev-parse", "HEAD"); gotOID != headOID1 {
		t.Fatalf("verify HEAD = %q, want %q", gotOID, headOID1)
	}
	if status := runGit(verifyPath, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean worktree after verify force-sync, got:\n%s", status)
	}
	if _, err := os.Stat(filepath.Join(verifyPath, "untracked.tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected untracked.tmp removed by verify force-sync, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(verifyPath, ".agents", "hooks.json")); err != nil {
		t.Fatalf("expected gitignored .agents/hooks.json preserved/synced in verify worktree: %v", err)
	}
	if got := hook.DetectRole(hook.Payload{Cwd: verifyPath}); got != hook.RoleVerifyReadonly {
		t.Fatalf("DetectRole during Verify (detached HEAD) = %q, want %q", got, hook.RoleVerifyReadonly)
	}
	if mainBranch := runGit(mainRepo, "branch", "--show-current"); mainBranch != "dev" {
		t.Fatalf("mainRepo branch mutated to %q, want dev", mainBranch)
	}
	if mainStatus := runGit(mainRepo, "status", "--porcelain"); mainStatus != "" {
		t.Fatalf("mainRepo working tree mutated:\n%s", mainStatus)
	}

	// 3. Rework: switches exact same path from detached HEAD back onto feat/issue-116.
	reworkPath, err := pipeline.PrepareReworkWorktree(ctx, cfg, verifyTask, nil)
	if err != nil {
		t.Fatalf("PrepareReworkWorktree from detached HEAD failed: %v", err)
	}
	if reworkPath != wantWT {
		t.Fatalf("reworkPath = %q, want %q", reworkPath, wantWT)
	}
	if curBranch := runGit(reworkPath, "branch", "--show-current"); curBranch != "feat/issue-116" {
		t.Fatalf("rework branch = %q, want feat/issue-116", curBranch)
	}
	if got := hook.DetectRole(hook.Payload{Cwd: reworkPath}); got != hook.RoleImplement {
		t.Fatalf("DetectRole during Rework = %q, want %q", got, hook.RoleImplement)
	}
	if err := os.WriteFile(filepath.Join(reworkPath, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(reworkPath, "add", "app.txt")
	runGit(reworkPath, "commit", "-m", "fix: v2")
	runGit(reworkPath, "push", "origin", "feat/issue-116")
	headOID2 := runGit(reworkPath, "rev-parse", "HEAD")

	// 4. Verify round 2: force-syncs to detached headOID2, then Closeout removes detached worktree.
	verifyTask.PRHeadOID = headOID2
	if _, err := pipeline.PrepareVerifyWorktree(ctx, cfg, verifyTask, nil); err != nil {
		t.Fatalf("PrepareVerifyWorktree round 2 failed: %v", err)
	}
	if gotOID := runGit(verifyPath, "rev-parse", "HEAD"); gotOID != headOID2 {
		t.Fatalf("verify round 2 HEAD = %q, want %q", gotOID, headOID2)
	}
	pipeline.RemoveTaskWorktree(ctx, mainRepo, issueNum, "feat/issue-116")
	if _, err := os.Stat(wantWT); !os.IsNotExist(err) {
		t.Fatalf("expected detached task worktree removed on closeout, stat err=%v", err)
	}

	// 5. Semi-auto PR (no existing worktree): PrepareVerifyWorktree initializes detached worktree from scratch,
	// and PlanClear + ExecuteClear cleans it up.
	freshVerifyPath, err := pipeline.PrepareVerifyWorktree(ctx, cfg, verifyTask, nil)
	if err != nil {
		t.Fatalf("PrepareVerifyWorktree (fresh) failed: %v", err)
	}
	if freshVerifyPath != wantWT {
		t.Fatalf("freshVerifyPath = %q, want %q", freshVerifyPath, wantWT)
	}
	plan := pipeline.PlanClear(ctx, cfg, map[string]bool{"feat/issue-116": true})
	if len(plan.Worktrees) != 1 {
		t.Fatalf("expected PlanClear to find 1 detached worktree, got %+v", plan.Worktrees)
	}
	clearRes := pipeline.ExecuteClear(ctx, mainRepo, plan)
	if clearRes.RemovedWorktrees != 1 {
		t.Fatalf("expected ExecuteClear to remove 1 detached worktree, got %+v", clearRes)
	}
	if _, err := os.Stat(wantWT); !os.IsNotExist(err) {
		t.Fatalf("expected ExecuteClear to remove detached worktree, stat err=%v", err)
	}
}
