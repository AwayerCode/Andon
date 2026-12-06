package pipeline

import (
	"context"
	"fmt"
	"strings"

	"github.com/AwayerCode/Andon/source/task"
)

// DesignStage implements the built-in read-only Design stage (`stage::design::*`).
type DesignStage struct{}

// Name returns StageDesign.
func (DesignStage) Name() StageID { return StageDesign }

// Title returns "Design".
func (DesignStage) Title() string { return "Design" }

// WritesCode returns false because Design never writes code commits.
func (DesignStage) WritesCode() bool { return false }

// Evaluate validates stage::design::* consistency and classifies design work.
func (DesignStage) Evaluate(in StageEvalInput) StageEvalResult {
	if len(in.LinkedPRs) > 0 {
		return StageEvalResult{
			BlockReason: fmt.Sprintf("stage::design inconsistent: %d open PR(s) linked to Issue #%d", len(in.LinkedPRs), in.Issue.Number),
		}
	}
	if in.IssueContractErr == nil {
		return StageEvalResult{
			BlockReason: "stage::design inconsistent: Issue already has a valid YAML contract",
		}
	}
	return StageEvalResult{
		WorkKind:    WorkDesign,
		SubPriority: 0,
		StageState:  StagePending,
		Detail:      "ready for design",
	}
}

// Execute runs `andon task design` (`RoleDesign`) read-only in `req.Config.RepoRoot`.
func (DesignStage) Execute(ctx context.Context, req StageExecRequest) error {
	logs := req.Logs
	if logs == nil {
		logs = &LogBuffer{}
	}
	if req.Agent.Name == "" {
		return fmt.Errorf("no headless design agent configured (set auto.default.agent / auto.stages.design.agent in andon.yaml or pass --agent)")
	}
	if req.Config == nil || strings.TrimSpace(req.Config.RepoRoot) == "" {
		return fmt.Errorf("repository config and RepoRoot are required")
	}
	logs.Append(fmt.Sprintf("Generating design task packet for Issue #%d...", req.Task.IssueNumber))
	prompt, err := task.BuildDesignPacket(ctx, req.Config, req.Task.IssueNumber)
	if err != nil {
		logs.Append("ERROR: " + err.Error())
		return err
	}
	return runAgentProcess(ctx, req.Config.RepoRoot, WorkDesign, req.Agent, prompt, logs)
}

// Verify checks post-exit facts to confirm Design converged a valid YAML contract or explicit stage::design::error.
func (DesignStage) Verify(in StageVerifyInput) StageOutcome {
	if !in.Found {
		return StageOutcome{Action: OutcomeNone}
	}
	if in.PostTask.StageState == StageError && in.PostTask.PendingAction == PendingActionNone {
		return StageOutcome{Action: OutcomeNone, Reason: "design explicitly marked stage::design::error"}
	}
	nextStage := in.NextStage
	if nextStage == "" {
		nextStage = StageImplement
	}
	// Deliverable already advanced (e.g. via `andon issue update` updating both body and labels).
	if in.PostTask.Stage == nextStage && in.PostTask.IsConsistent() {
		return StageOutcome{Action: OutcomeNone}
	}
	// Deliverable produced valid YAML contract while Issue still carries stage::design::*.
	if in.PostTask.Stage == StageDesign && in.PostTask.OpenPRCount == 0 &&
		strings.Contains(in.PostTask.BlockReason, "valid YAML contract") {
		return StageOutcome{
			Action: OutcomeAdvance,
			Reason: "design converged valid YAML contract",
		}
	}
	reason := in.PostTask.BlockReason
	if reason == "" {
		reason = "design exited 0 without producing a valid YAML contract or stage::design::error"
	}
	return StageOutcome{Action: OutcomeError, Reason: reason}
}
