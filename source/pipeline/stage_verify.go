package pipeline

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/task"
)

// VerifyStage implements the built-in read-only Verify stage (`stage:verify`),
// unifying mechanical CI gating, independent adversarial review, and deterministic PR closeout.
type VerifyStage struct{}

// Name returns StageVerify.
func (VerifyStage) Name() StageID { return StageVerify }

// Title returns "Verify".
func (VerifyStage) Title() string { return "Verify" }

// WritesCode returns false because Verify never writes code commits to branches.
func (VerifyStage) WritesCode() bool { return false }

// Evaluate validates stage:verify consistency and classifies closeout, review, wait, or rework routing.
func (VerifyStage) Evaluate(in StageEvalInput) StageEvalResult {
	return evaluateVerifyStage(in, nil, false, nil)
}

func evaluateVerifyStage(in StageEvalInput, precomputed *prFacts, prContractChecked bool, prContractErr error) StageEvalResult {
	if in.IssueContractErr != nil {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage:verify inconsistent: %v", in.IssueContractErr),
		}
	}
	if len(in.LinkedPRs) == 0 {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage:verify inconsistent: Issue #%d has no open linked PR", in.Issue.Number),
		}
	}
	if len(in.LinkedPRs) > 1 {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage:verify inconsistent: %d open PRs linked to Issue #%d", len(in.LinkedPRs), in.Issue.Number),
		}
	}

	p := in.LinkedPRs[0]
	if !prContractChecked && !isPRExempt(in.Config, p) {
		_, prContractErr = shared.ValidateYAMLContract(p.Body, in.PRRequiredKeys, "PR")
	}
	if prContractErr != nil {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage:verify inconsistent: PR #%d contract invalid: %v", p.Number, prContractErr),
		}
	}
	if p.IsDraft {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage:verify inconsistent: PR #%d is Draft", p.Number),
		}
	}

	var facts prFacts
	if precomputed != nil {
		facts = *precomputed
	} else {
		facts = inspectPRFacts(p)
	}
	rounds := facts.rounds

	if !facts.hasMergeConflict && facts.approved && facts.ci.OK {
		if in.AutoClose {
			return StageEvalResult{
				WorkKind:     WorkVerifyCloseout,
				SubPriority:  0,
				ReviewRounds: &rounds,
				Detail:       "APPROVE + CI green",
			}
		}
		reason := "APPROVE + CI green (auto-close disabled)"
		return StageEvalResult{
			WorkKind:        WorkVerifyCloseout,
			SubPriority:     0,
			SchedulerStatus: SchedulerWaiting,
			WaitReason:      reason,
			Detail:          reason,
			ReviewRounds:    &rounds,
		}
	}

	if facts.hasMergeConflict || facts.ciFailed || facts.requestChangesOnHead {
		if facts.rounds >= in.MaxRounds {
			return StageEvalResult{
				BlockReason:  fmt.Sprintf("reached max review rounds (%d/%d)", facts.rounds, in.MaxRounds),
				ReviewRounds: &rounds,
			}
		}
		return StageEvalResult{
			WorkKind:           WorkNone,
			SchedulerStatus:    SchedulerIdle,
			PendingAction:      PendingActionRouteToImplement,
			PendingRouteTarget: StageImplement,
			ReviewRounds:       &rounds,
			Detail:             formatReworkDetail(facts, p, in.TargetBranch, in.MaxRounds),
		}
	}

	if facts.approved && len(facts.ci.Pending) > 0 {
		return StageEvalResult{
			WorkKind:        WorkNone,
			SchedulerStatus: SchedulerWaiting,
			WaitReason:      facts.ci.Reason,
			Detail:          facts.ci.Reason,
			ReviewRounds:    &rounds,
		}
	}

	detail := "ready for independent review"
	if facts.rounds > 0 {
		detail = fmt.Sprintf("ready for incremental re-review (round %d)", facts.rounds+1)
	}
	if len(facts.ci.Pending) > 0 {
		if facts.rounds > 0 {
			detail = fmt.Sprintf("ready for incremental re-review (round %d, CI pending)", facts.rounds+1)
		} else {
			detail = "ready for independent review (CI pending)"
		}
	}
	return StageEvalResult{
		WorkKind:     WorkVerifyReview,
		SubPriority:  1,
		ReviewRounds: &rounds,
		Detail:       detail,
	}
}

// Execute runs read-only adversarial PR review (`WorkVerifyReview`) or deterministic PR closeout (`WorkVerifyCloseout`).
func (VerifyStage) Execute(ctx context.Context, req StageExecRequest) error {
	logs := req.Logs
	if logs == nil {
		logs = &LogBuffer{}
	}
	t := req.Task
	switch t.WorkKind {
	case WorkVerifyReview:
		if req.Agent.Name == "" {
			return fmt.Errorf("no headless verify agent configured (set auto.default.agent / auto.stages.verify.agent in andon.yaml or pass --agent)")
		}
		if req.Config == nil || strings.TrimSpace(req.Config.RepoRoot) == "" {
			return fmt.Errorf("repository config and RepoRoot are required")
		}
		logs.Append(fmt.Sprintf("Generating verify task packet for Issue #%d / PR #%d (readonly)...", t.IssueNumber, t.PRNumber))
		pkt, err := task.BuildVerifyPacketWithMeta(ctx, req.Config, t.IssueNumber, t.PRNumber, "readonly")
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		if strings.TrimSpace(pkt.HeadRefOID) != "" {
			t.PRHeadOID = pkt.HeadRefOID
		}
		if strings.TrimSpace(pkt.HeadRefName) != "" {
			t.PRHeadRef = pkt.HeadRefName
		}
		worktreePath, err := PrepareVerifyWorktree(ctx, req.Config, t, logs)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, worktreePath, t.WorkKind, req.Agent, pkt.Prompt, logs)

	case WorkVerifyCloseout:
		if !req.AutoClose {
			return fmt.Errorf("auto-close is disabled; refusing closeout for Issue #%d / PR #%d", t.IssueNumber, t.PRNumber)
		}
		logs.Append(fmt.Sprintf("Closing Issue #%d / PR #%d...", t.IssueNumber, t.PRNumber))
		if req.Config != nil && req.Config.RepoRoot != "" {
			RemoveTaskWorktree(ctx, req.Config.RepoRoot, t.IssueNumber, t.PRHeadRef)
		}
		lw := &logLineWriter{logs: logs}
		err := github.ClosePR(ctx, github.ClosePROptions{
			IssueRef: strconv.Itoa(t.IssueNumber),
			PRRef:    strconv.Itoa(t.PRNumber),
			Stdout:   lw,
			Stderr:   lw,
		})
		lw.Flush()
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		logs.Append(fmt.Sprintf("Closed Issue #%d / PR #%d successfully.", t.IssueNumber, t.PRNumber))
		return nil

	default:
		return fmt.Errorf("issue #%d (stage %q, workKind %q) cannot be dispatched", t.IssueNumber, t.Stage, t.WorkKind)
	}
}

// Verify checks post-exit facts for Verify review verdicts or closeout completion.
func (VerifyStage) Verify(in StageVerifyInput) StageOutcome {
	maxRounds := in.MaxRounds
	if maxRounds <= 0 {
		maxRounds = DefaultMaxRounds
	}

	switch in.WorkKind {
	case WorkVerifyReview:
		if !in.Found {
			return StageOutcome{Action: OutcomeNone}
		}
		if in.PostTask.State == StateBlocked || in.PostTask.State == StateError {
			return StageOutcome{Action: OutcomeNone}
		}
		if in.PostTask.Stage == StageDone && in.PostTask.State == StateDone && in.PostTask.IsConsistent() {
			return StageOutcome{Action: OutcomeComplete, ConfirmedDone: true}
		}
		if in.PostTask.Stage != StageVerify {
			return StageOutcome{Action: OutcomeNone}
		}

		// Concurrent external push during review: allow natural continuation onto the new commit.
		startHead := strings.TrimSpace(in.StartTask.PRHeadOID)
		postHead := strings.TrimSpace(in.PostTask.PRHeadOID)
		if startHead != "" && postHead != "" && postHead != startHead {
			return StageOutcome{
				Action: OutcomeNone,
				Reason: fmt.Sprintf("external push advanced HEAD to %s during review; continuing on new commit", shortOID(postHead)),
			}
		}

		if in.PostTask.WorkKind == WorkVerifyCloseout {
			return StageOutcome{Action: OutcomeNone, Reason: "review posted APPROVE bound to HEAD"}
		}
		if in.PostTask.PendingAction == PendingActionRouteToImplement || in.PostTask.PendingAction == PendingActionRoute {
			if in.PostTask.ReviewRounds >= maxRounds || in.ReworkAttempts >= maxRounds {
				return StageOutcome{
					Action: OutcomeBlock,
					Reason: formatDualReworkLimitReason(in.PostTask.ReviewRounds, in.ReworkAttempts, maxRounds),
				}
			}
			target := in.PostTask.PendingRouteTarget
			if target == "" {
				target = StageImplement
			}
			return StageOutcome{
				Action:      OutcomeReject,
				TargetStage: target,
				Reason:      in.PostTask.Detail,
			}
		}
		if in.PostTask.PendingAction == PendingActionBlock {
			reason := in.PostTask.BlockReason
			if reason == "" {
				reason = "verify review blocked by consistency gate"
			}
			return StageOutcome{Action: OutcomeBlock, Reason: reason}
		}
		if in.PostTask.SchedulerStatus == SchedulerWaiting && in.PostTask.WorkKind == WorkNone {
			return StageOutcome{Action: OutcomeNone}
		}
		return StageOutcome{
			Action: OutcomeError,
			Reason: fmt.Sprintf("verify review exited 0 without posting a review verdict bound to %s", shortOID(startHead)),
		}

	case WorkVerifyCloseout:
		if !in.Found {
			return StageOutcome{
				Action:        OutcomeComplete,
				Reason:        "closeout merged PR and closed Issue",
				ConfirmedDone: true,
			}
		}
		if in.PostTask.Stage == StageDone && in.PostTask.State == StateDone && in.PostTask.IsConsistent() {
			return StageOutcome{
				Action:        OutcomeComplete,
				Reason:        "closeout completed (state:done + stage:done)",
				ConfirmedDone: true,
			}
		}
		if in.PostTask.State == StateBlocked || in.PostTask.State == StateError {
			return StageOutcome{Action: OutcomeNone}
		}
		return StageOutcome{
			Action: OutcomeError,
			Reason: fmt.Sprintf("verify closeout exited 0 but Issue #%d is still open", in.StartTask.IssueNumber),
		}

	default:
		return StageOutcome{Action: OutcomeNone}
	}
}
