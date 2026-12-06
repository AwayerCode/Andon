package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestBlockReason_CommentFormatAndExtraction(t *testing.T) {
	t.Run("format_without_and_with_wip", func(t *testing.T) {
		noWIP := pipeline.FormatBlockedComment(pipeline.StageImplement, "failed CI check(s):\n  unit(FAILURE)", nil)
		if !strings.HasPrefix(noWIP, "<!-- andon:blocked -->\n") {
			t.Fatalf("missing marker prefix:\n%s", noWIP)
		}
		if !strings.Contains(noWIP, "**Andon blocked** (`stage::implement::error`): failed CI check(s): unit(FAILURE)") {
			t.Fatalf("unexpected header line:\n%s", noWIP)
		}
		if strings.Contains(noWIP, "- WIP:") {
			t.Fatalf("did not expect WIP line when wip == nil:\n%s", noWIP)
		}
		if !strings.Contains(noWIP, "stage::implement::error` -> `stage::implement::pending`") {
			t.Fatalf("missing recovery hint:\n%s", noWIP)
		}

		withWIP := pipeline.FormatBlockedComment(pipeline.StageVerify, "post-exit verify failed", &pipeline.WorktreeWIP{
			Path:            "/tmp/andon-wt/issue-12",
			Branch:          "feat/issue-12",
			DirtyFiles:      3,
			UnpushedCommits: 2,
		})
		if !strings.Contains(withWIP, "- WIP: `/tmp/andon-wt/issue-12` (`feat/issue-12`, 3 dirty file(s), 2 unpushed commit(s))") {
			t.Fatalf("missing or malformed WIP line:\n%s", withWIP)
		}

		detachedWIP := pipeline.FormatBlockedComment("", "missing stage label", &pipeline.WorktreeWIP{
			Path:       "/tmp/andon-wt/issue-13",
			DirtyFiles: 1,
		})
		if !strings.Contains(detachedWIP, "**Andon blocked**: missing stage label") {
			t.Fatalf("unexpected header when stage is empty:\n%s", detachedWIP)
		}
		if !strings.Contains(detachedWIP, "(`(detached)`, 1 dirty file(s), 0 unpushed commit(s))") {
			t.Fatalf("expected detached branch label:\n%s", detachedWIP)
		}
		if got := pipeline.ExtractLatestBlockedReason([]github.ReviewRecord{{Body: detachedWIP}}); got != "missing stage label" {
			t.Fatalf("ExtractLatestBlockedReason(empty stage) = %q, want %q", got, "missing stage label")
		}
	})

	t.Run("extract_latest_by_timestamp_and_slice_order", func(t *testing.T) {
		comments := []github.ReviewRecord{
			{
				Body:      pipeline.FormatBlockedComment(pipeline.StageDesign, "older timestamp reason", nil),
				CreatedAt: "2026-01-01T10:00:00Z",
			},
			{
				Body:      pipeline.FormatBlockedComment(pipeline.StageImplement, "newest timestamp reason: check(FAILURE)", nil),
				CreatedAt: "2026-01-03T10:00:00Z",
			},
			{
				Body:      pipeline.FormatBlockedComment(pipeline.StageVerify, "middle timestamp reason", nil),
				CreatedAt: "2026-01-02T10:00:00Z",
			},
			{
				Body:      "Human comment without marker: **Andon blocked** (`stage::verify::error`): ignore me",
				CreatedAt: "2026-01-04T10:00:00Z",
			},
		}
		snapshotCopy := slices.Clone(comments)
		got := pipeline.ExtractLatestBlockedReason(comments)
		if got != "newest timestamp reason: check(FAILURE)" {
			t.Fatalf("ExtractLatestBlockedReason = %q, want %q", got, "newest timestamp reason: check(FAILURE)")
		}
		if !slices.Equal(comments, snapshotCopy) {
			t.Fatalf("ExtractLatestBlockedReason mutated caller comments slice")
		}

		noTimestamps := []github.ReviewRecord{
			{Body: pipeline.FormatBlockedComment(pipeline.StageDesign, "first reason", nil)},
			{Body: pipeline.FormatBlockedComment(pipeline.StageImplement, "second reason", nil)},
			{Body: "unrelated follow-up comment"},
		}
		if got := pipeline.ExtractLatestBlockedReason(noTimestamps); got != "second reason" {
			t.Fatalf("ExtractLatestBlockedReason(no timestamps) = %q, want %q", got, "second reason")
		}
	})

	t.Run("long_reason_normalized_consistently", func(t *testing.T) {
		longReason := strings.Repeat("abcde ", 80) // > 280 chars
		body := pipeline.FormatBlockedComment(pipeline.StageImplement, longReason, nil)
		extracted := pipeline.ExtractLatestBlockedReason([]github.ReviewRecord{{Body: body}})
		if extracted == "" || !strings.HasSuffix(extracted, "…") {
			t.Fatalf("expected clipped reason ending in ellipsis, got %q", extracted)
		}
		if len([]rune(extracted)) > 280 {
			t.Fatalf("expected clipped rune length <= 280, got %d", len([]rune(extracted)))
		}
	})
}

func TestBlockReason_GitHubListAndCommentIssue(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu          sync.Mutex
		recordedCmd []string
		stdinBody   string
	)
	restore := shared.SetCommandExecutor(func(_ context.Context, _ string, stdin, name string, args ...string) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		recordedCmd = append([]string{name}, args...)
		stdinBody = stdin
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			iss := makeTestIssueJSON(42, "Blocked issue", testIssueContractBody("source/a"), "OPEN", github.LabelTaskInProgress, github.LabelStageImplementError)
			iss["comments"] = []map[string]any{
				{
					"body":      pipeline.FormatBlockedComment(pipeline.StageImplement, "rework limit reached (3/3)", nil),
					"createdAt": "2026-02-01T00:00:00Z",
				},
			}
			b, _ := json.Marshal([]map[string]any{iss})
			return string(b), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return "[]", "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "comment" {
			return "https://github.com/org/repo/issues/42#issuecomment-1", "", nil
		}
		return "", "", fmt.Errorf("unexpected command: %s %v", name, args)
	})
	defer restore()

	issues, err := github.ListOpenIssues(context.Background(), cfg)
	if err != nil {
		t.Fatalf("ListOpenIssues failed: %v", err)
	}
	if len(issues) != 1 || len(issues[0].Comments) != 1 {
		t.Fatalf("expected 1 issue with 1 comment, got %+v", issues)
	}
	if !slices.Contains(recordedCmd, "number,title,body,url,state,labels,comments") {
		t.Fatalf("expected gh issue list --json to include comments, got %v", recordedCmd)
	}

	// End-to-end pipeline.Scan should restore BlockReason and Detail from issue comments.
	snap, err := pipeline.Scan(context.Background(), cfg, pipeline.ScanOptions{})
	if err != nil {
		t.Fatalf("pipeline.Scan failed: %v", err)
	}
	tk := testFindTask(t, snap, 42)
	if tk.BlockReason != "rework limit reached (3/3)" || tk.Detail != "rework limit reached (3/3)" {
		t.Fatalf("expected Scan to restore BlockReason and Detail, got BlockReason=%q Detail=%q", tk.BlockReason, tk.Detail)
	}

	commentBody := pipeline.FormatBlockedComment(pipeline.StageVerify, "CI check failed", nil)
	if err := github.CommentIssue(context.Background(), cfg, 42, commentBody); err != nil {
		t.Fatalf("CommentIssue failed: %v", err)
	}
	wantArgs := []string{"gh", "issue", "comment", "42", "--body-file", "-"}
	if !slices.Equal(recordedCmd, wantArgs) {
		t.Fatalf("CommentIssue command = %v, want %v", recordedCmd, wantArgs)
	}
	if stdinBody != commentBody {
		t.Fatalf("CommentIssue stdin = %q, want %q", stdinBody, commentBody)
	}

	if err := github.CommentIssue(context.Background(), nil, 42, "x"); err == nil {
		t.Fatalf("expected error for nil config")
	}
	if err := github.CommentIssue(context.Background(), cfg, 0, "x"); err == nil {
		t.Fatalf("expected error for non-positive issue number")
	}
	if err := github.CommentIssue(context.Background(), cfg, 42, "   "); err == nil {
		t.Fatalf("expected error for empty comment body")
	}
}

func TestBlockReason_EvaluateSnapshotRestoresReasonAndFallbacks(t *testing.T) {
	_, cfg := setupTestRepo(t)

	makeIssue := func(num int, stateLabel, stageLabel string, comments []github.ReviewRecord) github.IssueSummary {
		raw := makeTestIssueJSON(num, fmt.Sprintf("Issue %d", num), testIssueContractBody("source/a"), "OPEN", stateLabel, stageLabel)
		b, _ := json.Marshal(raw)
		var iss github.IssueSummary
		_ = json.Unmarshal(b, &iss)
		iss.Comments = comments
		return iss
	}

	iss1 := makeIssue(1, github.LabelTaskInProgress, github.LabelStageImplementError, []github.ReviewRecord{
		{Body: pipeline.FormatBlockedComment(pipeline.StageDesign, "stale reason", nil), CreatedAt: "2026-01-01T00:00:00Z"},
		{Body: pipeline.FormatBlockedComment(pipeline.StageImplement, "rework limit reached: 3/3", nil), CreatedAt: "2026-01-02T00:00:00Z"},
		{Body: "unrelated human comment", CreatedAt: "2026-01-03T00:00:00Z"},
	})
	iss2 := makeIssue(2, github.LabelTaskInProgress, github.LabelStageVerifyError, nil)
	iss3 := makeIssue(3, github.LabelTaskInProgress, github.LabelStageImplementError, nil)
	iss4 := makeIssue(4, github.LabelTaskReady, github.LabelStageImplementPending, []github.ReviewRecord{
		{Body: pipeline.FormatBlockedComment(pipeline.StageImplement, "previous block reason", nil), CreatedAt: "2026-01-01T00:00:00Z"},
	})

	prs := []github.PRSummary{
		{Number: 301, Body: testPRContractBody("3"), State: "OPEN", BaseRefName: "dev", HeadRefName: "feat/3a"},
		{Number: 302, Body: testPRContractBody("3"), State: "OPEN", BaseRefName: "dev", HeadRefName: "feat/3b"},
	}

	snap := pipeline.EvaluateSnapshot(cfg, []github.IssueSummary{iss1, iss2, iss3, iss4}, prs, pipeline.ScanOptions{})

	tk1 := testFindTask(t, snap, 1)
	if tk1.BlockReason != "rework limit reached: 3/3" || tk1.Detail != "rework limit reached: 3/3" {
		t.Fatalf("issue #1 got BlockReason=%q Detail=%q", tk1.BlockReason, tk1.Detail)
	}

	tk2 := testFindTask(t, snap, 2)
	if tk2.BlockReason != "" || tk2.Detail != "error (awaiting human recovery)" {
		t.Fatalf("issue #2 fallback mismatch: BlockReason=%q Detail=%q", tk2.BlockReason, tk2.Detail)
	}

	tk3 := testFindTask(t, snap, 3)
	if tk3.BlockReason != "" || tk3.Detail != "error (2 open PRs linked to Issue #3)" {
		t.Fatalf("issue #3 multi-PR fallback mismatch: BlockReason=%q Detail=%q", tk3.BlockReason, tk3.Detail)
	}

	tk4 := testFindTask(t, snap, 4)
	if tk4.BlockReason != "" {
		t.Fatalf("ready issue #4 must not have BlockReason populated, got %q", tk4.BlockReason)
	}
	if tk4.LatestBlockedComment != "previous block reason" {
		t.Fatalf("ready issue #4 LatestBlockedComment = %q, want %q", tk4.LatestBlockedComment, "previous block reason")
	}

	// Ensure EvaluateSnapshot leaves ephemeral concurrency metadata zeroed (omitted from JSON).
	if snap.MaxParallel != 0 || snap.ActiveCount != 0 {
		t.Fatalf("expected EvaluateSnapshot MaxParallel/ActiveCount to be 0, got %d/%d", snap.MaxParallel, snap.ActiveCount)
	}
	rawJSON, _ := json.Marshal(snap)
	if strings.Contains(string(rawJSON), "maxParallel") || strings.Contains(string(rawJSON), "activeCount") {
		t.Fatalf("expected ephemeral concurrency fields omitted when zero, got %s", string(rawJSON))
	}
}

type blockCommentRecord struct {
	issueNum int
	body     string
}

type blockWIPTestStage struct{}

func (blockWIPTestStage) Name() pipeline.StageID { return pipeline.StageImplement }
func (blockWIPTestStage) Title() string          { return "Implement" }
func (blockWIPTestStage) WritesCode() bool       { return true }
func (blockWIPTestStage) Evaluate(in pipeline.StageEvalInput) pipeline.StageEvalResult {
	return (pipeline.ImplementStage{}).Evaluate(in)
}
func (blockWIPTestStage) Execute(context.Context, pipeline.StageExecRequest) error { return nil }
func (blockWIPTestStage) Verify(pipeline.StageVerifyInput) pipeline.StageOutcome {
	return pipeline.StageOutcome{
		Action:     pipeline.OutcomeError,
		Reason:     "post-exit verification blocked: uncommitted work requires human decision",
		InspectWIP: true,
	}
}

func TestBlockReason_ControllerPostsCommentWIPAndDeduplicates(t *testing.T) {
	// Ensure offline controller tests never depend on host agent CLIs (agy/claude/codex) on PATH.
	t.Setenv("PATH", t.TempDir())

	sim := newSimGitHub()
	// Issue 10: consistency gate error (stage::design::pending already has valid YAML contract).
	sim.addIssue(10, "Already contracted design", testIssueContractBody("source/a"), github.LabelTaskReady, github.LabelStageDesignPending)
	// Issue 11: post-exit verify error with preserved WIP (via custom stage returning OutcomeError + InspectWIP).
	sim.addIssue(11, "Implement WIP block", testIssueContractBody("source/b"), github.LabelTaskReady, github.LabelStageImplementPending)

	var (
		mu       sync.Mutex
		comments []blockCommentRecord
	)
	issueComments := make(map[int][]github.ReviewRecord)

	scanFn := func(_ context.Context, cfg *shared.Config, opts pipeline.ScanOptions) (*pipeline.Snapshot, error) {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		var issues []github.IssueSummary
		for _, iss := range sim.issues {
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
			gs.Comments = slices.Clone(issueComments[iss.number])
			issues = append(issues, gs)
		}
		return pipeline.EvaluateSnapshot(cfg, issues, nil, opts), nil
	}

	commentFn := func(_ context.Context, _ *shared.Config, issueNum int, body string) error {
		mu.Lock()
		defer mu.Unlock()
		comments = append(comments, blockCommentRecord{issueNum: issueNum, body: body})
		issueComments[issueNum] = append(issueComments[issueNum], github.ReviewRecord{
			Body:      body,
			CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		})
		return nil
	}

	pipe, err := pipeline.NewPipeline(pipeline.DesignStage{}, blockWIPTestStage{}, pipeline.VerifyStage{})
	if err != nil {
		t.Fatalf("NewPipeline failed: %v", err)
	}

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:        sim.cfg,
		Pipeline:      pipe,
		Agent:         pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:   2,
		Interval:      50 * time.Millisecond,
		ScanFn:        scanFn,
		LabelMutator:  sim.mutator(),
		CheckBranchFn: simOnDevCheck,
		ExecFn: func(_ context.Context, _ *shared.Config, _ pipeline.AgentSpec, _ pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			return nil
		},
		InspectWIPFn: func(_ context.Context, _ string, issueNumber int, _ string) *pipeline.WorktreeWIP {
			if issueNumber == 11 {
				return &pipeline.WorktreeWIP{
					Path:            "/tmp/andon-wt/issue-11",
					Branch:          "feat/issue-11",
					DirtyFiles:      2,
					UnpushedCommits: 1,
				}
			}
			return nil
		},
		CommentIssueFn: commentFn,
	})
	defer ctrl.Close()

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetState(On) failed: %v", err)
	}

	waitPipelineUntil(t, 3*time.Second, "issues #10 and #11 transitioned to stage::<name>::error with comments", func() bool {
		l10 := sim.getIssueLabels(10)
		l11 := sim.getIssueLabels(11)
		mu.Lock()
		cLen := len(comments)
		mu.Unlock()
		return slices.Contains(l10, github.LabelStageDesignError) &&
			slices.Contains(l11, github.LabelStageImplementError) &&
			cLen == 2
	})

	mu.Lock()
	var c10, c11 string
	for _, c := range comments {
		switch c.issueNum {
		case 10:
			c10 = c.body
		case 11:
			c11 = c.body
		}
	}
	mu.Unlock()

	if !strings.Contains(c10, "<!-- andon:blocked -->") || !strings.Contains(c10, "(`stage::design::error`): stage::design inconsistent: Issue already has a valid YAML contract") {
		t.Fatalf("unexpected comment for #10:\n%s", c10)
	}
	if strings.Contains(c10, "- WIP:") {
		t.Fatalf("did not expect WIP line for #10:\n%s", c10)
	}
	if !strings.Contains(c11, "(`stage::implement::error`):") || !strings.Contains(c11, "- WIP: `/tmp/andon-wt/issue-11` (`feat/issue-11`, 2 dirty file(s), 1 unpushed commit(s))") {
		t.Fatalf("expected stage::implement::error and WIP summary in #11 comment:\n%s", c11)
	}

	// Verify deduplication: flip #10 back to stage::design::pending without fixing the reason.
	sim.setIssueLabelsDirect(10, github.LabelTaskReady, github.LabelStageDesignPending)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	waitPipelineUntil(t, 2*time.Second, "issue #10 re-errored", func() bool {
		return slices.Contains(sim.getIssueLabels(10), github.LabelStageDesignError)
	})
	// Allow any async mutation goroutine to settle, then verify comment count did NOT increase.
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	countAfterDup := len(comments)
	mu.Unlock()
	if countAfterDup != 2 {
		t.Fatalf("expected duplicate block comment to be skipped (count=2), got %d", countAfterDup)
	}

	// Now change #10 to a DIFFERENT error reason (invalid depends_on) and recover to pending -> SHOULD post new comment.
	sim.setIssueBody(10, "```yaml\nscope: [source/a]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\ndepends_on: [10]\n```\n")
	sim.setIssueLabelsDirect(10, github.LabelTaskReady, github.LabelStageImplementPending)
	if err := ctrl.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	waitPipelineUntil(t, 2*time.Second, "new error comment posted for distinct reason on #10", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(comments) == 3
	})
	mu.Lock()
	latest10 := comments[2].body
	mu.Unlock()
	if !strings.Contains(latest10, "self-dependency on #10") {
		t.Fatalf("expected new reason in #10 comment, got:\n%s", latest10)
	}

	// Verify cross-restart deduplication: a new Controller sees #10 in pending with
	// iss.Comments already carrying the matching latest block reason -> skips duplicate comment.
	sim.setIssueLabelsDirect(10, github.LabelTaskReady, github.LabelStageImplementPending)
	ctrlRestarted := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:         sim.cfg,
		Agent:          pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:    1,
		Interval:       50 * time.Millisecond,
		ScanFn:         scanFn,
		LabelMutator:   sim.mutator(),
		CheckBranchFn:  simOnDevCheck,
		CommentIssueFn: commentFn,
	})
	defer ctrlRestarted.Close()
	if err := ctrlRestarted.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("restarted SetState(On) failed: %v", err)
	}
	waitPipelineUntil(t, 2*time.Second, "restarted controller re-errors #10", func() bool {
		return slices.Contains(sim.getIssueLabels(10), github.LabelStageImplementError)
	})
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	countAfterRestart := len(comments)
	mu.Unlock()
	if countAfterRestart != 3 {
		t.Fatalf("expected restarted controller to avoid duplicate block comment (count=3), got %d", countAfterRestart)
	}

	// Verify UnblockIssue clears stale BlockReason during transition and preserves comment
	// deduplication if re-errored with the same reason vs posting on a new reason.
	if err := ctrlRestarted.UnblockIssue(context.Background(), 10); err != nil {
		t.Fatalf("UnblockIssue(10) failed: %v", err)
	}
	waitPipelineUntil(t, 2*time.Second, "restarted controller re-errors #10 after UnblockIssue without duplicate comment", func() bool {
		return slices.Contains(sim.getIssueLabels(10), github.LabelStageImplementError)
	})
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	countAfterUnblockSameReason := len(comments)
	mu.Unlock()
	if countAfterUnblockSameReason != 3 {
		t.Fatalf("expected duplicate block comment to be skipped after UnblockIssue (count=3), got %d", countAfterUnblockSameReason)
	}
}

func TestBlockReason_CommentFailureIsolatedAndDefaultsRespected(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	t.Run("comment_failure_does_not_prevent_stage_error", func(t *testing.T) {
		sim := newSimGitHub()
		sim.addIssue(20, "Contracted design", testIssueContractBody("source/a"), github.LabelTaskReady, github.LabelStageDesignPending)

		var commentAttempts atomic.Int32
		ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:        sim.cfg,
			Agent:         pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:   1,
			Interval:      50 * time.Millisecond,
			ScanFn:        sim.scanFn(),
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
			CommentIssueFn: func(_ context.Context, _ *shared.Config, _ int, _ string) error {
				commentAttempts.Add(1)
				return errors.New("gh issue comment failed: HTTP 503")
			},
		})
		defer ctrl.Close()

		if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetState(On) failed: %v", err)
		}

		waitPipelineUntil(t, 2*time.Second, "issue #20 errored despite comment error", func() bool {
			return slices.Contains(sim.getIssueLabels(20), github.LabelStageDesignError) && commentAttempts.Load() >= 1
		})

		if ctrl.LastErr() != "" {
			t.Fatalf("comment error should be best-effort and not set Controller.LastErr, got %q", ctrl.LastErr())
		}
		logs := strings.Join(ctrl.TaskLogs(20), "\n")
		if !strings.Contains(logs, "WARN: failed to post error comment") {
			t.Fatalf("expected warning in TaskLogs(20), got:\n%s", logs)
		}
	})

	t.Run("custom_label_mutator_skips_default_comment_while_github_mutator_uses_comment_issue", func(t *testing.T) {
		var ghCommentCalls atomic.Int32
		restore := shared.SetCommandExecutor(func(_ context.Context, _ string, _, name string, args ...string) (string, string, error) {
			if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "view" {
				return `{"labels":[{"name":"task::ready"},{"name":"stage::design::pending"}]}`, "", nil
			}
			if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
				return "[]", "", nil
			}
			if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "comment" {
				ghCommentCalls.Add(1)
			}
			return "", "", nil
		})
		defer restore()

		// 1. Custom LabelMutator without CommentIssueFn -> no-op comment (offline tests unaffected).
		sim := newSimGitHub()
		sim.addIssue(21, "Blocked with mock mutator", testIssueContractBody("source/a"), github.LabelTaskReady, github.LabelStageDesignPending)
		ctrlMock := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:        sim.cfg,
			Agent:         pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:   1,
			Interval:      50 * time.Millisecond,
			ScanFn:        sim.scanFn(),
			LabelMutator:  sim.mutator(),
			CheckBranchFn: simOnDevCheck,
		})
		if err := ctrlMock.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetState(On) failed: %v", err)
		}
		waitPipelineUntil(t, 2*time.Second, "issue #21 errored with mock mutator", func() bool {
			return slices.Contains(sim.getIssueLabels(21), github.LabelStageDesignError)
		})
		ctrlMock.Close()
		if ghCommentCalls.Load() != 0 {
			t.Fatalf("expected 0 gh comment calls when custom LabelMutator used without CommentIssueFn, got %d", ghCommentCalls.Load())
		}

		// 2. Default GitHubLabelMutator (LabelMutator: nil) without CommentIssueFn -> invokes github.CommentIssue.
		sim2 := newSimGitHub()
		sim2.addIssue(22, "Blocked with default mutator", testIssueContractBody("source/a"), github.LabelTaskReady, github.LabelStageDesignPending)
		ctrlDefault := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
			Config:        sim2.cfg,
			Agent:         pipeline.AgentSpec{Name: "sim-agent"},
			MaxParallel:   1,
			Interval:      50 * time.Millisecond,
			ScanFn:        sim2.scanFn(),
			CheckBranchFn: simOnDevCheck,
		})
		if err := ctrlDefault.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
			t.Fatalf("SetState(On) failed: %v", err)
		}
		waitPipelineUntil(t, 2*time.Second, "gh issue comment invoked for default GitHubLabelMutator", func() bool {
			return ghCommentCalls.Load() >= 1
		})
		ctrlDefault.Close()
	})
}

func TestSnapshot_EphemeralConcurrencyMetadata(t *testing.T) {
	sim := newSimGitHub()
	sim.addIssue(30, "Task 30", testIssueContractBody("source/a"), github.LabelTaskReady, github.LabelStageImplementPending)
	sim.addIssue(31, "Task 31", testIssueContractBody("source/b"), github.LabelTaskReady, github.LabelStageImplementPending)
	sim.addIssue(32, "Task 32", testIssueContractBody("source/c"), github.LabelTaskReady, github.LabelStageImplementPending)

	started := make(chan int, 3)
	release := make(chan struct{})

	ctrl := pipeline.NewController(context.Background(), pipeline.ControllerOptions{
		Config:        sim.cfg,
		Agent:         pipeline.AgentSpec{Name: "sim-agent"},
		MaxParallel:   2,
		Interval:      50 * time.Millisecond,
		ScanFn:        sim.scanFn(),
		LabelMutator:  sim.mutator(),
		CheckBranchFn: simOnDevCheck,
		ExecFn: func(ctx context.Context, _ *shared.Config, _ pipeline.AgentSpec, task pipeline.Task, _ bool, _ *pipeline.LogBuffer) error {
			started <- task.IssueNumber
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		ctrl.Close()
	}()

	initialSnap := ctrl.Snapshot()
	if initialSnap.MaxParallel != 2 || initialSnap.ActiveCount != 0 {
		t.Fatalf("initial Snapshot concurrency = %d/%d, want 0/2", initialSnap.ActiveCount, initialSnap.MaxParallel)
	}

	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelineOn); err != nil {
		t.Fatalf("SetState(On) failed: %v", err)
	}

	// Wait for 2 workers to saturate MaxParallel=2.
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for worker %d to start", i+1)
		}
	}

	waitPipelineUntil(t, 2*time.Second, "Snapshot shows 2/2 active workers", func() bool {
		snap := ctrl.Snapshot()
		return snap.MaxParallel == 2 && snap.ActiveCount == 2
	})

	snap := ctrl.Snapshot()
	var runningCount, queuedCount int
	for _, tk := range snap.Tasks {
		if tk.StageState == pipeline.StageRunning {
			runningCount++
		} else if tk.IsDispatchable() {
			queuedCount++
		}
	}
	if runningCount != 2 || queuedCount != 1 {
		t.Fatalf("expected 2 running and 1 queued dispatchable task, got running=%d queued=%d", runningCount, queuedCount)
	}

	// Pause line and release workers so ActiveCount drops back to 0 while MaxParallel remains 2.
	if err := ctrl.SetPipelineState(context.Background(), pipeline.PipelinePause); err != nil {
		t.Fatalf("SetState(Pause) failed: %v", err)
	}
	close(release)
	waitPipelineUntil(t, 2*time.Second, "ActiveCount returns to 0", func() bool {
		s := ctrl.Snapshot()
		return s.MaxParallel == 2 && s.ActiveCount == 0
	})
}
