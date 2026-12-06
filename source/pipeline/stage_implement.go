package pipeline

import (
	"context"
	"fmt"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/task"
)

// ImplementStage implements the built-in code-writing Implement stage (`stage::implement::*`),
// handling both initial implementation and rework fixes in isolated external worktrees.
type ImplementStage struct{}

// Name returns StageImplement.
func (ImplementStage) Name() StageID { return StageImplement }

// Title returns "Implement".
func (ImplementStage) Title() string { return "Implement" }

// WritesCode returns true because Implement commits code to branches and requires write scope locks.
func (ImplementStage) WritesCode() bool { return true }

// Evaluate validates stage::implement::* consistency and classifies initial vs rework implementation work.
func (ImplementStage) Evaluate(in StageEvalInput) StageEvalResult {
	return evaluateImplementStage(in, nil, false, nil)
}

func evaluateImplementStage(in StageEvalInput, precomputed *prFacts, prContractChecked bool, prContractErr error) StageEvalResult {
	if in.IssueContractErr != nil {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage::implement inconsistent: %v", in.IssueContractErr),
		}
	}
	if len(in.LinkedPRs) > 1 {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage::implement inconsistent: %d open PRs linked to Issue #%d", len(in.LinkedPRs), in.Issue.Number),
		}
	}
	if len(in.LinkedPRs) == 0 {
		return StageEvalResult{
			WorkKind:    WorkImplementInitial,
			SubPriority: 1,
			StageState:  StagePending,
			Detail:      "ready to implement",
		}
	}

	p := in.LinkedPRs[0]
	if !prContractChecked && !isPRExempt(in.Config, p) {
		_, prContractErr = shared.ValidateYAMLContract(p.Body, in.PRRequiredKeys, "PR")
	}
	if prContractErr != nil {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage::implement inconsistent: PR #%d contract invalid: %v", p.Number, prContractErr),
		}
	}

	if p.IsDraft {
		reason := fmt.Sprintf("PR #%d is Draft", p.Number)
		return StageEvalResult{
			WorkKind:   WorkNone,
			StageState: StageWaiting,
			WaitReason: reason,
			Detail:     reason,
		}
	}

	var facts prFacts
	if precomputed != nil {
		facts = *precomputed
	} else {
		facts = inspectPRFacts(p)
	}
	rounds := facts.rounds
	if !facts.hasMergeConflict && !facts.ciFailed && !facts.requestChangesOnHead {
		return StageEvalResult{
			BlockReason:  fmt.Sprintf("stage::implement inconsistent: PR #%d does not require implementation work", p.Number),
			ReviewRounds: &rounds,
		}
	}
	if facts.rounds >= in.MaxRounds {
		return StageEvalResult{
			BlockReason:  fmt.Sprintf("reached max review rounds (%d/%d)", facts.rounds, in.MaxRounds),
			ReviewRounds: &rounds,
		}
	}

	return StageEvalResult{
		WorkKind:     WorkImplementRework,
		SubPriority:  0,
		StageState:   StagePending,
		IsRework:     true,
		ReviewRounds: &rounds,
		Detail:       formatReworkDetail(facts, p, in.TargetBranch, in.MaxRounds),
	}
}

// Execute prepares the isolated external worktree and runs the headless implement/rework agent.
func (ImplementStage) Execute(ctx context.Context, req StageExecRequest) error {
	logs := req.Logs
	if logs == nil {
		logs = &LogBuffer{}
	}
	t := req.Task
	switch t.WorkKind {
	case WorkImplementInitial:
		if req.Agent.Name == "" {
			return fmt.Errorf("no headless implement agent configured (set auto.default.agent / auto.stages.implement.agent in andon.yaml or pass --agent)")
		}
		logs.Append(fmt.Sprintf("Generating implement task packet for Issue #%d...", t.IssueNumber))
		prompt, err := task.BuildImplementPacket(ctx, req.Config, t.IssueNumber, true)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		worktreePath, err := PrepareImplementWorktree(ctx, req.Config, t.IssueNumber, logs)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, worktreePath, t.WorkKind, req.Agent, prompt, logs)

	case WorkImplementRework:
		if req.Agent.Name == "" {
			return fmt.Errorf("no headless implement rework agent configured (set auto.default.agent / auto.stages.implement.agent in andon.yaml or pass --agent)")
		}
		logs.Append(fmt.Sprintf("Generating rework task packet for Issue #%d / PR #%d...", t.IssueNumber, t.PRNumber))
		prompt, err := BuildReworkPacket(ctx, req.Config, t)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		worktreePath, err := PrepareReworkWorktree(ctx, req.Config, t, logs)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, worktreePath, t.WorkKind, req.Agent, prompt, logs)

	default:
		return fmt.Errorf("issue #%d (stage %q, workKind %q) cannot be dispatched", t.IssueNumber, t.Stage, t.WorkKind)
	}
}

// Verify checks post-exit facts to confirm a non-Draft linked PR (initial) or new HeadOID push (rework).
func (ImplementStage) Verify(in StageVerifyInput) StageOutcome {
	if !in.Found {
		return StageOutcome{Action: OutcomeNone}
	}
	if in.PostTask.StageState == StageError && in.PostTask.PendingAction == PendingActionNone {
		return StageOutcome{Action: OutcomeNone}
	}
	nextStage := in.NextStage
	if nextStage == "" {
		nextStage = StageVerify
	}

	switch in.WorkKind {
	case WorkImplementInitial:
		if isValidImplementDeliverable(in.PostTask, nextStage) {
			if in.PostTask.Stage == StageImplement {
				return StageOutcome{
					Action: OutcomeAdvance,
					Reason: fmt.Sprintf("implement opened PR #%d", in.PostTask.PRNumber),
				}
			}
			if in.PostTask.Stage == nextStage {
				return StageOutcome{Action: OutcomeNone}
			}
		}
		reason := in.PostTask.BlockReason
		if in.PostTask.PRIsDraft {
			reason = fmt.Sprintf("implement exited 0 with Draft PR #%d (non-Draft linked PR required)", in.PostTask.PRNumber)
		} else if reason == "" {
			reason = "implement exited 0 without creating a non-Draft linked PR"
		}
		return StageOutcome{Action: OutcomeError, Reason: reason, InspectWIP: true}

	case WorkImplementRework:
		newHead := strings.TrimSpace(in.PostTask.PRHeadOID)
		startHead := strings.TrimSpace(in.StartTask.PRHeadOID)
		hasNewCommit := newHead != "" && newHead != startHead
		if hasNewCommit && isValidImplementDeliverable(in.PostTask, nextStage) {
			action := OutcomeNone
			if in.PostTask.Stage == StageImplement {
				action = OutcomeAdvance
			}
			return StageOutcome{
				Action:       action,
				Reason:       fmt.Sprintf("rework pushed commit %s", shortOID(newHead)),
				RecordRework: true,
				NewHeadOID:   newHead,
			}
		}
		reason := in.PostTask.BlockReason
		switch {
		case in.PostTask.PRIsDraft:
			reason = fmt.Sprintf("implement rework exited 0 with Draft PR #%d", in.PostTask.PRNumber)
		case in.PostTask.OpenPRCount == 1 && !hasNewCommit:
			reason = fmt.Sprintf("implement rework exited 0 without pushing a new commit beyond %s", shortOID(startHead))
		case reason == "":
			reason = "implement rework exited 0 without pushing a new commit to the linked PR"
		}
		return StageOutcome{Action: OutcomeError, Reason: reason, InspectWIP: true}

	default:
		return StageOutcome{Action: OutcomeNone}
	}
}

func isValidImplementDeliverable(postTask Task, nextStage StageID) bool {
	if postTask.OpenPRCount != 1 || postTask.PRNumber <= 0 || postTask.PRIsDraft {
		return false
	}
	if postTask.Stage != StageImplement && postTask.Stage != nextStage {
		return false
	}
	if postTask.BlockReason == "" {
		return true
	}
	// When labels have not yet been transitioned from stage::implement -> next stage,
	// Scan's consistency check reports "does not require implementation work" for a healthy PR.
	if postTask.Stage == StageImplement && strings.Contains(postTask.BlockReason, "does not require implementation work") {
		return true
	}
	// A freshly pushed rework commit may still carry historical max review rounds on GitHub.
	if strings.Contains(postTask.BlockReason, "reached max review rounds") {
		return true
	}
	return false
}
