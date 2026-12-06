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
			PendingAction: pipeline.PendingActionBlock,
			BlockReason:   "stage:design inconsistent: Issue already has a valid YAML contract",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeAdvance {
			t.Fatalf("got %+v, want OutcomeAdvance", out)
		}
	})

	t.Run("Design_AlreadyAdvancedByAndonIssueUpdate_Confirmed", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("Design_ExplicitBlocked_Respected", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{IssueNumber: 1, State: pipeline.StateBlocked, Stage: pipeline.StageDesign}
		out := pipeline.VerifyStageOutcome(pipeline.WorkDesign, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("Design_ZeroProgress_Errors", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 1, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
		post := pipeline.Task{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign}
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
			OpenPRCount:   1,
			PRNumber:      20,
			PRHeadOID:     "abc111",
			PendingAction: pipeline.PendingActionBlock,
			BlockReason:   "stage:implement inconsistent: PR #20 does not require implementation work",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementInitial, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeAdvance {
			t.Fatalf("got %+v, want OutcomeAdvance", out)
		}
	})

	t.Run("ImplementInitial_DraftPR_ErrorsWithWIP", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 2, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
		post := pipeline.Task{
			IssueNumber:     2,
			State:           pipeline.StateInProgress,
			Stage:           pipeline.StageImplement,
			OpenPRCount:     1,
			PRNumber:        20,
			PRIsDraft:       true,
			SchedulerStatus: pipeline.SchedulerWaiting,
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkImplementInitial, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeError || !out.InspectWIP {
			t.Fatalf("got %+v, want OutcomeError + InspectWIP", out)
		}
	})

	t.Run("ImplementInitial_ZeroProgress_ErrorsWithWIP", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 2, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
		post := pipeline.Task{IssueNumber: 2, State: pipeline.StateInProgress, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementInitial}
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
			OpenPRCount:   1,
			PRNumber:      30,
			PRHeadOID:     "sha2",
			PendingAction: pipeline.PendingActionBlock,
			BlockReason:   "stage:implement inconsistent: PR #30 does not require implementation work",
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
		post := pipeline.Task{IssueNumber: 4, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyCloseout}
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("VerifyReview_ApproveBoundToHead_CIPendingWaits", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := pipeline.Task{
			IssueNumber:     4,
			State:           pipeline.StateInProgress,
			Stage:           pipeline.StageVerify,
			OpenPRCount:     1,
			PRNumber:        40,
			PRHeadOID:       "sha1",
			WorkKind:        pipeline.WorkNone,
			SchedulerStatus: pipeline.SchedulerWaiting,
			WaitReason:      "pending CI check(s): ci(IN_PROGRESS)",
		}
		out := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 0)
		if out.Action != pipeline.OutcomeNone {
			t.Fatalf("got %+v, want OutcomeNone", out)
		}
	})

	t.Run("VerifyReview_RequestChanges_RoutesOrBlocksAtLimit", func(t *testing.T) {
		start := pipeline.Task{IssueNumber: 4, Stage: pipeline.StageVerify, OpenPRCount: 1, PRNumber: 40, PRHeadOID: "sha1", WorkKind: pipeline.WorkVerifyReview}
		post := pipeline.Task{
			IssueNumber:   4,
			State:         pipeline.StateInProgress,
			Stage:         pipeline.StageVerify,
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
		// At in-memory rework limit -> blocks even though ReviewRounds < maxRounds!
		outLimit := pipeline.VerifyStageOutcome(pipeline.WorkVerifyReview, start, post, true, 3, 3)
		if outLimit.Action != pipeline.OutcomeBlock {
			t.Fatalf("at rework limit: got %+v, want OutcomeBlock", outLimit)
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
		{IssueNumber: 1, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, OpenPRCount: 1, Scope: []string{"source/a"}, WorkKind: pipeline.WorkVerifyCloseout, SchedulerStatus: pipeline.SchedulerIdle},
		{IssueNumber: 2, State: pipeline.StateInProgress, Stage: pipeline.StageVerify, OpenPRCount: 1, Scope: []string{"source/b"}, WorkKind: pipeline.WorkVerifyReview, SchedulerStatus: pipeline.SchedulerIdle},
		{IssueNumber: 3, State: pipeline.StateInProgress, Stage: pipeline.StageImplement, OpenPRCount: 1, Scope: []string{"source/c"}, WorkKind: pipeline.WorkImplementRework, SchedulerStatus: pipeline.SchedulerIdle},
		{IssueNumber: 4, State: pipeline.StateReady, Stage: pipeline.StageImplement, OpenPRCount: 0, Scope: []string{"source/c/sub"}, WorkKind: pipeline.WorkImplementInitial, SchedulerStatus: pipeline.SchedulerIdle},
		{IssueNumber: 5, State: pipeline.StateReady, Stage: pipeline.StageImplement, OpenPRCount: 0, Scope: []string{"source/d"}, WorkKind: pipeline.WorkImplementInitial, SchedulerStatus: pipeline.SchedulerIdle},
		{IssueNumber: 6, State: pipeline.StateReady, Stage: pipeline.StageDesign, Scope: []string{"source/d"}, WorkKind: pipeline.WorkDesign, SchedulerStatus: pipeline.SchedulerIdle},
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
	ghScript := "#!/bin/sh\necho '{\"number\":77,\"title\":\"Test\",\"body\":\"draft\",\"url\":\"https://example.com/77\",\"state\":\"OPEN\",\"labels\":[{\"name\":\"state:in-progress\"},{\"name\":\"stage:design\"}]}'\n"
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

func TestPipelineStage_SingleTaskWorktreeReuseLifecycle(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	originDir := filepath.Join(tmp, "origin.git")
	mainRepo := filepath.Join(tmp, "repo")
	peerRepo := filepath.Join(tmp, "peer")
	wtTmp := filepath.Join(tmp, "wt-tmp")
	if err := os.MkdirAll(wtTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wtTmp)
	t.Setenv("TMP", wtTmp)
	t.Setenv("TEMP", wtTmp)
	emptyGlobalIgnore := filepath.Join(tmp, "empty-ignore")
	if err := os.WriteFile(emptyGlobalIgnore, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", emptyGlobalIgnore)
	t.Setenv("XDG_CONFIG_HOME", tmp)

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Andon Test",
			"GIT_AUTHOR_EMAIL=andon@example.com",
			"GIT_COMMITTER_NAME=Andon Test",
			"GIT_COMMITTER_EMAIL=andon@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v (dir=%q) failed: %v\n%s", args, dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit("", "init", "--bare", originDir)
	runGit("", "clone", originDir, mainRepo)
	runGit(mainRepo, "checkout", "-b", "dev")
	if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte(".agents/hooks.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainRepo, ".agents", "skills", "andon-verify"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "skills", "andon-verify", "SKILL.md"), []byte("---\nname: andon-verify\n---\n# Verify\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "andon.yaml"), []byte("branches:\n  dev: dev\n  prod: main\nissue:\n  contract:\n    scope: [source/a]\npr:\n  targetBranch: dev\n  contract:\n    issue: \"#1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", ".gitignore", "README.md", ".agents/skills/andon-verify/SKILL.md", "andon.yaml")
	runGit(mainRepo, "commit", "-m", "initial")
	runGit(mainRepo, "push", "-u", "origin", "dev")
	runGit(originDir, "symbolic-ref", "HEAD", "refs/heads/dev")

	// Gitignored PreToolUse hook config in mainRepo.
	hooksV1 := `{"hooks":{"PreToolUse":[{"command":"andon hook pre-tool-use"}]}}`
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(hooksV1), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := shared.LoadConfigFromFile(mainRepo, filepath.Join(mainRepo, "andon.yaml"))
	if err != nil {
		t.Fatalf("LoadConfigFromFile failed: %v", err)
	}

	assertMainRepoUntouched := func() {
		t.Helper()
		if cur := runGit(mainRepo, "branch", "--show-current"); cur != "dev" {
			t.Fatalf("main repo branch mutated: got %q, want dev", cur)
		}
		if st := runGit(mainRepo, "status", "--porcelain"); st != "" {
			t.Fatalf("main repo working tree mutated:\n%s", st)
		}
	}

	// 1. Implement creates <tmp>/andon-worktrees/issue-116 on feat/issue-116.
	wantWT := pipeline.TaskWorktreePath(116)
	if filepath.Base(wantWT) != "issue-116" {
		t.Fatalf("TaskWorktreePath(116) = %q, expected basename issue-116", wantWT)
	}
	implWT, err := pipeline.PrepareImplementWorktree(ctx, cfg, 116, &pipeline.LogBuffer{})
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	if implWT != wantWT {
		t.Fatalf("implWT = %q, want %q", implWT, wantWT)
	}
	assertMainRepoUntouched()

	// CWD hook detection on branch HEAD resolves to RoleImplement.
	if role := hook.DetectRole(hook.Payload{Cwd: implWT}); role != hook.RoleImplement {
		t.Fatalf("DetectRole(branch HEAD) = %q, want %q", role, hook.RoleImplement)
	}

	// Commit v1 on feat/issue-116, push to origin, then dirty tracked + staged + untracked leftovers.
	if err := os.WriteFile(filepath.Join(implWT, "feature.go"), []byte("package f // v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(implWT, "add", "feature.go")
	runGit(implWT, "commit", "-m", "feat: v1")
	shaV1 := runGit(implWT, "rev-parse", "HEAD")
	runGit(implWT, "push", "-u", "origin", "feat/issue-116")

	if err := os.WriteFile(filepath.Join(implWT, "README.md"), []byte("dirty tracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(implWT, "staged_leftover.go"), []byte("package s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(implWT, "add", "staged_leftover.go")
	if err := os.MkdirAll(filepath.Join(implWT, "untracked_dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(implWT, "untracked_dir", "scratch.txt"), []byte("scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Update mainRepo hook config to hooksV2 and verify PrepareVerifyWorktree propagates it while force-resetting dirty leftovers.
	hooksV2 := `{"hooks":{"PreToolUse":[{"command":"andon hook pre-tool-use --v2"}]}}`
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(hooksV2), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Verify reuses <tmp>/andon-worktrees/issue-116, detaches HEAD at shaV1, cleans dirty tracked/staged/untracked files, and syncs hooks.
	verifyWT, err := pipeline.PrepareVerifyWorktree(ctx, cfg, pipeline.Task{
		IssueNumber: 116,
		PRNumber:    200,
		PRHeadRef:   "feat/issue-116",
		PRHeadOID:   shaV1,
	}, &pipeline.LogBuffer{})
	if err != nil {
		t.Fatalf("PrepareVerifyWorktree failed: %v", err)
	}
	if verifyWT != wantWT {
		t.Fatalf("verifyWT = %q, want %q", verifyWT, wantWT)
	}
	if gotHEAD := runGit(verifyWT, "rev-parse", "HEAD"); gotHEAD != shaV1 {
		t.Fatalf("verify HEAD = %q, want %q", gotHEAD, shaV1)
	}
	if curBranch := runGit(verifyWT, "branch", "--show-current"); curBranch != "" {
		t.Fatalf("expected detached HEAD in verify worktree, got branch %q", curBranch)
	}
	if st := runGit(verifyWT, "status", "--porcelain"); st != "" {
		t.Fatalf("expected completely clean verify worktree after force-sync, got:\n%s", st)
	}
	if _, err := os.Stat(filepath.Join(verifyWT, "staged_leftover.go")); !os.IsNotExist(err) {
		t.Fatalf("expected staged leftover removed, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(verifyWT, "untracked_dir")); !os.IsNotExist(err) {
		t.Fatalf("expected untracked dir removed, stat err=%v", err)
	}
	gotHooks, err := os.ReadFile(filepath.Join(verifyWT, ".agents", "hooks.json"))
	if err != nil || string(gotHooks) != hooksV2 {
		t.Fatalf("expected updated .agents/hooks.json in verify worktree, got %q (err=%v)", string(gotHooks), err)
	}
	assertMainRepoUntouched()

	// Zero-subprocess CWD hook detection on detached HEAD resolves to RoleVerifyReadonly!
	if role := hook.DetectRole(hook.Payload{Cwd: verifyWT}); role != hook.RoleVerifyReadonly {
		t.Fatalf("DetectRole(detached HEAD) = %q, want %q", role, hook.RoleVerifyReadonly)
	}

	// Ensure only 1 directory exists under WorktreesBaseDir().
	entries, err := os.ReadDir(pipeline.WorktreesBaseDir())
	if err != nil || len(entries) != 1 || entries[0].Name() != "issue-116" {
		t.Fatalf("expected single issue-116 worktree dir, got %v (err=%v)", entries, err)
	}

	// 3. Rework (Verify -> Implement) switches the SAME <tmp>/andon-worktrees/issue-116 from detached HEAD back onto feat/issue-116!
	// Push v2 from an external peer clone first so PrepareReworkWorktree also exercises fetch + fast-forward from detached HEAD.
	runGit("", "clone", "-b", "feat/issue-116", originDir, peerRepo)
	if err := os.WriteFile(filepath.Join(peerRepo, "feature.go"), []byte("package f // v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(peerRepo, "add", "feature.go")
	runGit(peerRepo, "commit", "-m", "feat: v2 from peer")
	shaV2 := runGit(peerRepo, "rev-parse", "HEAD")
	runGit(peerRepo, "push", "origin", "feat/issue-116")

	reworkWT, err := pipeline.PrepareReworkWorktree(ctx, cfg, pipeline.Task{
		IssueNumber: 116,
		PRNumber:    200,
		PRHeadRef:   "feat/issue-116",
		PRHeadOID:   shaV2,
	}, &pipeline.LogBuffer{})
	if err != nil {
		t.Fatalf("PrepareReworkWorktree from detached HEAD failed: %v", err)
	}
	if reworkWT != wantWT {
		t.Fatalf("reworkWT = %q, want %q", reworkWT, wantWT)
	}
	if curBranch := runGit(reworkWT, "branch", "--show-current"); curBranch != "feat/issue-116" {
		t.Fatalf("expected rework worktree switched onto feat/issue-116, got %q", curBranch)
	}
	if gotHEAD := runGit(reworkWT, "rev-parse", "HEAD"); gotHEAD != shaV2 {
		t.Fatalf("expected rework worktree fast-forwarded to %s, got %s", shaV2, gotHEAD)
	}
	if role := hook.DetectRole(hook.Payload{Cwd: reworkWT}); role != hook.RoleImplement {
		t.Fatalf("DetectRole(rework branch HEAD) = %q, want %q", role, hook.RoleImplement)
	}

	// Push v3 from peerRepo (not yet fetched in mainRepo) so second Verify exercises remote fetch of missing PRHeadOID,
	// AND test VerifyStage.Execute(WorkVerifyReview) launching the agent inside <tmp>/andon-worktrees/issue-116!
	if err := os.WriteFile(filepath.Join(peerRepo, "feature.go"), []byte("package f // v3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(peerRepo, "add", "feature.go")
	runGit(peerRepo, "commit", "-m", "feat: v3 from peer")
	shaV3 := runGit(peerRepo, "rev-parse", "HEAD")
	runGit(peerRepo, "push", "origin", "feat/issue-116")

	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ghStub := filepath.Join(binDir, "gh")
	ghScript := "#!/bin/sh\nif [ \"$1\" = \"issue\" ]; then\n  printf '%s\\n' '{\"number\":116,\"title\":\"Test\",\"body\":\"```yaml\\nscope: [source/a]\\n```\",\"url\":\"https://example.com/issues/116\",\"state\":\"OPEN\",\"labels\":[{\"name\":\"state:in-progress\"},{\"name\":\"stage:verify\"}]}'\n  exit 0\nfi\nif [ \"$1\" = \"pr\" ]; then\n  printf '%s\\n' '{\"number\":200,\"title\":\"PR\",\"body\":\"```yaml\\nissue: \\\"#116\\\"\\n```\",\"url\":\"https://example.com/pull/200\",\"state\":\"OPEN\",\"isDraft\":false,\"headRefName\":\"feat/issue-116\",\"headRefOid\":\"" + shaV3 + "\",\"baseRefName\":\"dev\",\"reviews\":[],\"comments\":[],\"statusCheckRollup\":[]}'\n  exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(ghStub, []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}
	agentOutFile := filepath.Join(tmp, "verify-agent-cwd.txt")
	agentStub := filepath.Join(binDir, "verify-spy-agent")
	agentScript := "#!/bin/sh\nprintf '%s|%s\\n' \"$(pwd -P)\" \"$(git rev-parse HEAD)\" > " + strconvQuote(agentOutFile) + "\n"
	if err := os.WriteFile(agentStub, []byte(agentScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	execLogs := &pipeline.LogBuffer{}
	if err := pipeline.ExecuteTask(ctx, cfg, pipeline.AgentSpec{Name: "verify-spy-agent"}, pipeline.Task{
		IssueNumber: 116,
		PRNumber:    200,
		PRHeadRef:   "feat/issue-116",
		PRHeadOID:   shaV3,
		Stage:       pipeline.StageVerify,
		WorkKind:    pipeline.WorkVerifyReview,
	}, false, execLogs); err != nil {
		t.Fatalf("VerifyStage.Execute(WorkVerifyReview) failed: %v (logs=%v)", err, execLogs.Lines())
	}
	agentRecordedBytes, err := os.ReadFile(agentOutFile)
	if err != nil {
		t.Fatalf("expected verify agent output file: %v", err)
	}
	wantCanonWT, _ := filepath.EvalSymlinks(wantWT)
	parts := strings.Split(strings.TrimSpace(string(agentRecordedBytes)), "|")
	if len(parts) != 2 || parts[0] != wantCanonWT || parts[1] != shaV3 {
		t.Fatalf("VerifyStage.Execute ran in %v, want cwd=%q head=%q", parts, wantCanonWT, shaV3)
	}
	assertMainRepoUntouched()

	// Also verify PrepareImplementWorktree switches cleanly from detached HEAD onto feat/issue-116 (and rejects dirty detached HEAD).
	if err := os.WriteFile(filepath.Join(wantWT, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := pipeline.PrepareImplementWorktree(ctx, cfg, 116, nil); err == nil {
		t.Fatal("expected PrepareImplementWorktree to reject dirty detached HEAD")
	}
	_ = os.Remove(filepath.Join(wantWT, "dirty.txt"))
	if _, err := pipeline.PrepareImplementWorktree(ctx, cfg, 116, nil); err != nil {
		t.Fatalf("expected PrepareImplementWorktree to switch clean detached HEAD onto feat/issue-116: %v", err)
	}
	if curBranch := runGit(wantWT, "branch", "--show-current"); curBranch != "feat/issue-116" {
		t.Fatalf("expected feat/issue-116 after PrepareImplementWorktree switch, got %q", curBranch)
	}

	// Switch back to Verify detached HEAD, then verify RemoveTaskWorktree cleans up detached <tmp>/andon-worktrees/issue-116!
	if _, err := pipeline.PrepareVerifyWorktree(ctx, cfg, pipeline.Task{
		IssueNumber: 116,
		PRNumber:    200,
		PRHeadRef:   "feat/issue-116",
		PRHeadOID:   shaV3,
	}, nil); err != nil {
		t.Fatalf("PrepareVerifyWorktree failed: %v", err)
	}
	pipeline.RemoveTaskWorktree(ctx, mainRepo, 116, "feat/issue-116")
	if _, err := os.Stat(wantWT); !os.IsNotExist(err) {
		t.Fatalf("expected closeout RemoveTaskWorktree to remove detached worktree %s", wantWT)
	}

	// 4. Semi-auto PR: PrepareVerifyWorktree initializes <tmp>/andon-worktrees/issue-117 detached when absent,
	// and PlanClear + ExecuteClear remove it even when HEAD is detached!
	semiWT, err := pipeline.PrepareVerifyWorktree(ctx, cfg, pipeline.Task{
		IssueNumber: 117,
		PRNumber:    201,
		PRHeadRef:   "feat/issue-116",
		PRHeadOID:   shaV3,
	}, nil)
	if err != nil {
		t.Fatalf("semi-auto PrepareVerifyWorktree failed: %v", err)
	}
	if semiWT != pipeline.TaskWorktreePath(117) {
		t.Fatalf("semiWT = %q, want %q", semiWT, pipeline.TaskWorktreePath(117))
	}
	if _, err := os.Stat(filepath.Join(semiWT, ".agents", "hooks.json")); err != nil {
		t.Fatalf("expected .agents/hooks.json propagated in semi-auto verify worktree: %v", err)
	}
	plan := pipeline.PlanClear(ctx, cfg, map[string]bool{"feat/issue-116": true})
	if len(plan.Worktrees) != 1 {
		t.Fatalf("expected 1 detached semi-auto worktree in PlanClear, got %+v", plan.Worktrees)
	}
	clearRes := pipeline.ExecuteClear(ctx, mainRepo, plan)
	if clearRes.RemovedWorktrees != 1 {
		t.Fatalf("expected ExecuteClear to remove detached worktree, got %+v", clearRes)
	}
	if _, err := os.Stat(semiWT); !os.IsNotExist(err) {
		t.Fatalf("expected detached semi-auto worktree %s removed by ExecuteClear", semiWT)
	}
	assertMainRepoUntouched()
}
