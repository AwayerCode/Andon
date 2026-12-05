package pipeline

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// RunningTask describes an in-flight worker managed by the Controller,
// passed into Scan so Tier 2 concurrent write locks and SchedulerRunning status
// can be evaluated without Scan retaining mutable state.
type RunningTask struct {
	IssueNumber int
	Stage       Stage
	Scope       []string
}

// ScanOptions configures a single read-only pipeline.Scan evaluation.
type ScanOptions struct {
	MaxRounds int           // <= 0 defaults to cfg.Auto.MaxRounds or DefaultMaxRounds
	AutoClose *bool         // nil defaults to cfg.Auto.AutoCloseEnabled()
	Running   []RunningTask // optional active workers for SchedulerRunning and Tier 2 write locks
}

// Scan queries live open Issues and open PRs from GitHub and evaluates dual-label integrity,
// strict label-vs-fact consistency gates, 3-tier scope locks, and pull-based dispatch ordering.
// Scan is strictly read-only and never performs any GitHub write mutations.
func Scan(ctx context.Context, cfg *shared.Config, opts ScanOptions) (*Snapshot, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}

	var (
		issues []github.IssueSummary
		prs    []github.PRSummary
		issErr error
		prErr  error
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		issues, issErr = github.ListOpenIssues(ctx, cfg)
	}()
	go func() {
		defer wg.Done()
		prs, prErr = github.ListOpenPRs(ctx, cfg)
	}()
	wg.Wait()

	if issErr != nil {
		return nil, fmt.Errorf("failed to list open issues: %w", issErr)
	}
	if prErr != nil {
		return nil, fmt.Errorf("failed to list open PRs: %w", prErr)
	}

	snap := EvaluateSnapshot(cfg, issues, prs, opts)
	if len(issues) >= github.ListLimit {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("open issue query reached limit (%d); additional issues may be truncated", github.ListLimit))
	}
	if len(prs) >= github.ListLimit {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("open PR query reached limit (%d); additional PRs may be truncated", github.ListLimit))
	}
	return snap, nil
}

// EvaluateSnapshot computes a deterministic, read-only pipeline Snapshot from fetched GitHub
// Issues and PRs using dual-label integrity checks, strict consistency gates, 3-tier scope locks,
// and pull-based priority sorting.
func EvaluateSnapshot(cfg *shared.Config, issues []github.IssueSummary, prs []github.PRSummary, opts ScanOptions) *Snapshot {
	maxRounds := opts.MaxRounds
	if maxRounds <= 0 {
		if cfg != nil && cfg.Auto.MaxRounds > 0 {
			maxRounds = cfg.Auto.MaxRounds
		} else {
			maxRounds = DefaultMaxRounds
		}
	}

	autoClose := true
	if cfg != nil {
		autoClose = cfg.Auto.AutoCloseEnabled()
	}
	if opts.AutoClose != nil {
		autoClose = *opts.AutoClose
	}

	repoRoot := ""
	targetBranch := ""
	if cfg != nil {
		repoRoot = cfg.RepoRoot
		targetBranch = cfg.PR.TargetBranch
	}

	// Map open PRs to linked Issue numbers via the PR top YAML `issue` field.
	prsByIssue := make(map[int][]github.PRSummary)
	for _, p := range prs {
		if st := strings.ToUpper(strings.TrimSpace(p.State)); st != "" && st != "OPEN" {
			continue
		}
		fields, err := shared.ValidateYAMLContract(p.Body, []string{"issue"}, "PR")
		if err != nil {
			continue
		}
		if issueNum, ok := shared.ExtractLinkedIssueNumber(fields); ok {
			prsByIssue[issueNum] = append(prsByIssue[issueNum], p)
		}
	}

	runningByIssue := make(map[int]RunningTask, len(opts.Running))
	for _, r := range opts.Running {
		if r.IssueNumber > 0 {
			runningByIssue[r.IssueNumber] = r
		}
	}

	snap := &Snapshot{
		RefreshedAt:  time.Now(),
		RepoRoot:     repoRoot,
		TargetBranch: targetBranch,
		Tasks:        []Task{},
	}

	issueRequiredKeys := shared.DefaultIssueRequiredKeys
	prRequiredKeys := shared.DefaultPRRequiredKeys
	if cfg != nil {
		if len(cfg.Issue.RequiredKeys) > 0 {
			issueRequiredKeys = cfg.Issue.RequiredKeys
		}
		if len(cfg.PR.RequiredKeys) > 0 {
			prRequiredKeys = cfg.PR.RequiredKeys
		}
	}

	for _, iss := range issues {
		labels := iss.LabelNames()
		if cfg != nil && cfg.IsIssueExempt(labels) {
			continue
		}

		parsed := ParseTaskLabels(labels)
		if !parsed.Enrolled {
			// Unlabeled issues (neither state:* nor stage:*) are out-of-pipeline and ignored.
			continue
		}

		task := Task{
			IssueNumber:     iss.Number,
			IssueTitle:      iss.Title,
			IssueURL:        iss.URL,
			Labels:          labels,
			State:           parsed.State,
			Stage:           parsed.Stage,
			SchedulerStatus: SchedulerIdle,
		}

		issueFields, issueContractErr := shared.ValidateYAMLContract(iss.Body, issueRequiredKeys, "Issue")
		if issueContractErr == nil {
			task.Scope = ExtractScope(issueFields)
		}

		linkedPRs := prsByIssue[iss.Number]
		task.OpenPRCount = len(linkedPRs)
		if len(linkedPRs) == 1 {
			p := linkedPRs[0]
			task.PRNumber = p.Number
			task.PRTitle = p.Title
			task.PRURL = p.URL
			task.PRHeadRef = p.HeadRefName
			task.PRHeadOID = p.HeadRefOID
			task.PRIsDraft = p.IsDraft
			task.CISummary = github.FormatCIChecksSummary(p.StatusCheckRollup)
			task.ReviewRounds = countRequestChangesRounds(p.Reviews, p.Comments)
		} else if len(linkedPRs) > 1 {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("%d open PRs linked to Issue #%d", len(linkedPRs), iss.Number))
		}

		// Gate 1: Label integrity (missing dimension, duplicate labels, unknown label, terminal mismatch).
		if parsed.Err != "" {
			markBlocked(&task, parsed.Err)
			snap.Tasks = append(snap.Tasks, task)
			continue
		}

		// Gate 2: Already explicitly blocked on GitHub (awaiting human recovery).
		if task.State == StateBlocked {
			task.WorkKind = WorkNone
			task.PendingAction = PendingActionNone
			if len(linkedPRs) > 1 {
				task.Detail = fmt.Sprintf("blocked (%d open PRs linked to Issue #%d)", len(linkedPRs), iss.Number)
			} else {
				task.Detail = "blocked (awaiting human recovery)"
			}
			snap.Tasks = append(snap.Tasks, task)
			continue
		}

		// Gate 3: Strict label-vs-fact consistency across all 4 stages (never auto-rewrites drifted labels).
		switch task.Stage {
		case StageDesign:
			evaluateDesignStage(&task, iss, issueContractErr, linkedPRs)
		case StageImplement:
			evaluateImplementStage(&task, cfg, prRequiredKeys, iss, issueContractErr, linkedPRs, targetBranch, maxRounds)
		case StageVerify:
			evaluateVerifyStage(&task, cfg, prRequiredKeys, iss, issueContractErr, linkedPRs, targetBranch, maxRounds, autoClose)
		case StageDone:
			evaluateDoneStage(&task, iss, linkedPRs)
		default:
			markBlocked(&task, fmt.Sprintf("unknown stage %q", task.Stage))
		}

		// Reflect active in-process worker status when healthy and matching stage.
		if r, ok := runningByIssue[task.IssueNumber]; ok {
			if task.PendingAction == PendingActionNone &&
				task.State != StateBlocked &&
				task.State != StateDone &&
				task.Stage == r.Stage &&
				task.SchedulerStatus == SchedulerIdle {
				task.SchedulerStatus = SchedulerRunning
			}
		}

		snap.Tasks = append(snap.Tasks, task)
	}

	// Enforce 3-tier scope mutual-exclusion locks before final priority sorting.
	ApplyScopeLocks(snap.Tasks, opts.Running)

	// Sort deterministically by pull-based priority, then ascending IssueNumber.
	sort.SliceStable(snap.Tasks, func(i, j int) bool {
		pi, pj := snap.Tasks[i].DispatchPriority(), snap.Tasks[j].DispatchPriority()
		if pi != pj {
			return pi < pj
		}
		return snap.Tasks[i].IssueNumber < snap.Tasks[j].IssueNumber
	})

	return snap
}

func markBlocked(task *Task, reason string) {
	task.WorkKind = WorkNone
	task.SchedulerStatus = SchedulerIdle
	task.BlockReason = reason
	task.Detail = reason
	task.PendingAction = PendingActionBlock
}

func evaluateDesignStage(task *Task, iss github.IssueSummary, issueContractErr error, linkedPRs []github.PRSummary) {
	if len(linkedPRs) > 0 {
		markBlocked(task, fmt.Sprintf("stage:design inconsistent: %d open PR(s) linked to Issue #%d", len(linkedPRs), iss.Number))
		return
	}
	if issueContractErr == nil {
		markBlocked(task, "stage:design inconsistent: Issue already has a valid YAML contract")
		return
	}
	task.WorkKind = WorkDesign
	task.Detail = "ready for design"
}

func evaluateImplementStage(task *Task, cfg *shared.Config, prRequiredKeys []string, iss github.IssueSummary, issueContractErr error, linkedPRs []github.PRSummary, targetBranch string, maxRounds int) {
	if issueContractErr != nil {
		markBlocked(task, fmt.Sprintf("stage:implement inconsistent: %v", issueContractErr))
		return
	}
	if len(linkedPRs) > 1 {
		markBlocked(task, fmt.Sprintf("stage:implement inconsistent: %d open PRs linked to Issue #%d", len(linkedPRs), iss.Number))
		return
	}
	if len(linkedPRs) == 0 {
		task.WorkKind = WorkImplementInitial
		task.Detail = "ready to implement"
		return
	}

	p := linkedPRs[0]
	if !isPRExempt(cfg, p) {
		if _, prContractErr := shared.ValidateYAMLContract(p.Body, prRequiredKeys, "PR"); prContractErr != nil {
			markBlocked(task, fmt.Sprintf("stage:implement inconsistent: PR #%d contract invalid: %v", p.Number, prContractErr))
			return
		}
	}

	if p.IsDraft {
		task.WorkKind = WorkNone
		task.SchedulerStatus = SchedulerWaiting
		task.WaitReason = fmt.Sprintf("PR #%d is Draft", p.Number)
		task.Detail = task.WaitReason
		return
	}

	facts := inspectPRFacts(p)
	task.ReviewRounds = facts.rounds
	if !facts.hasMergeConflict && !facts.ciFailed && !facts.requestChangesOnHead {
		markBlocked(task, fmt.Sprintf("stage:implement inconsistent: PR #%d does not require implementation work", p.Number))
		return
	}
	if facts.rounds >= maxRounds {
		markBlocked(task, fmt.Sprintf("reached max review rounds (%d/%d)", facts.rounds, maxRounds))
		return
	}

	task.WorkKind = WorkImplementRework
	task.Detail = formatReworkDetail(facts, p, targetBranch, maxRounds)
}

func evaluateVerifyStage(task *Task, cfg *shared.Config, prRequiredKeys []string, iss github.IssueSummary, issueContractErr error, linkedPRs []github.PRSummary, targetBranch string, maxRounds int, autoClose bool) {
	if issueContractErr != nil {
		markBlocked(task, fmt.Sprintf("stage:verify inconsistent: %v", issueContractErr))
		return
	}
	if len(linkedPRs) == 0 {
		markBlocked(task, fmt.Sprintf("stage:verify inconsistent: Issue #%d has no open linked PR", iss.Number))
		return
	}
	if len(linkedPRs) > 1 {
		markBlocked(task, fmt.Sprintf("stage:verify inconsistent: %d open PRs linked to Issue #%d", len(linkedPRs), iss.Number))
		return
	}

	p := linkedPRs[0]
	if !isPRExempt(cfg, p) {
		if _, prContractErr := shared.ValidateYAMLContract(p.Body, prRequiredKeys, "PR"); prContractErr != nil {
			markBlocked(task, fmt.Sprintf("stage:verify inconsistent: PR #%d contract invalid: %v", p.Number, prContractErr))
			return
		}
	}
	if p.IsDraft {
		markBlocked(task, fmt.Sprintf("stage:verify inconsistent: PR #%d is Draft", p.Number))
		return
	}

	facts := inspectPRFacts(p)
	task.ReviewRounds = facts.rounds

	if !facts.hasMergeConflict && facts.approved && facts.ci.OK {
		task.WorkKind = WorkVerifyCloseout
		if autoClose {
			task.Detail = "APPROVE + CI green"
		} else {
			task.SchedulerStatus = SchedulerWaiting
			task.WaitReason = "APPROVE + CI green (auto-close disabled)"
			task.Detail = task.WaitReason
		}
		return
	}

	if facts.hasMergeConflict || facts.ciFailed || facts.requestChangesOnHead {
		if facts.rounds >= maxRounds {
			markBlocked(task, fmt.Sprintf("reached max review rounds (%d/%d)", facts.rounds, maxRounds))
			return
		}
		task.WorkKind = WorkNone
		task.SchedulerStatus = SchedulerIdle
		task.PendingAction = PendingActionRouteToImplement
		task.Detail = formatReworkDetail(facts, p, targetBranch, maxRounds)
		return
	}

	if len(facts.ci.Pending) > 0 {
		task.WorkKind = WorkNone
		task.SchedulerStatus = SchedulerWaiting
		task.WaitReason = facts.ci.Reason
		task.Detail = facts.ci.Reason
		return
	}

	task.WorkKind = WorkVerifyReview
	if facts.rounds > 0 {
		task.Detail = fmt.Sprintf("ready for incremental re-review (round %d)", facts.rounds+1)
	} else {
		task.Detail = "ready for independent review"
	}
}

func evaluateDoneStage(task *Task, iss github.IssueSummary, linkedPRs []github.PRSummary) {
	issueOpen := !strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED")
	if issueOpen && len(linkedPRs) > 0 {
		markBlocked(task, fmt.Sprintf("stage:done inconsistent: Issue #%d is still open with %d open PR(s)", iss.Number, len(linkedPRs)))
		return
	}
	if issueOpen {
		markBlocked(task, fmt.Sprintf("stage:done inconsistent: Issue #%d is still open", iss.Number))
		return
	}
	if len(linkedPRs) > 0 {
		markBlocked(task, fmt.Sprintf("stage:done inconsistent: Issue #%d still has %d open PR(s)", iss.Number, len(linkedPRs)))
		return
	}
	task.WorkKind = WorkNone
	task.SchedulerStatus = SchedulerIdle
	task.PendingAction = PendingActionNone
	task.Detail = "done"
}

type prFacts struct {
	rounds               int
	hasMergeConflict     bool
	approved             bool
	requestChangesOnHead bool
	ci                   github.CICheckResult
	ciFailed             bool
}

func inspectPRFacts(p github.PRSummary) prFacts {
	timeline := github.BuildReviewTimeline(p.Reviews, p.Comments)
	rounds := 0
	latestVerdict := ""
	latestCommit := ""
	for _, entry := range timeline {
		if entry.Verdict == "REQUEST_CHANGES" {
			rounds++
		}
		latestVerdict = entry.Verdict
		latestCommit = entry.CommitOID
	}

	hasMergeConflict := strings.EqualFold(strings.TrimSpace(p.Mergeable), "CONFLICTING") ||
		strings.EqualFold(strings.TrimSpace(p.MergeStateStatus), "DIRTY")
	approved, _ := github.EvaluateReviewApproval(p.HeadRefOID, p.ReviewDecision, p.Reviews, p.Comments)
	ci := github.EvaluateCIChecks(p.StatusCheckRollup)
	headOID := strings.TrimSpace(p.HeadRefOID)
	requestChangesOnHead := latestVerdict == "REQUEST_CHANGES" &&
		(latestCommit == "" || headOID == "" || latestCommit == headOID)

	return prFacts{
		rounds:               rounds,
		hasMergeConflict:     hasMergeConflict,
		approved:             approved,
		requestChangesOnHead: requestChangesOnHead,
		ci:                   ci,
		ciFailed:             len(ci.Failed) > 0,
	}
}

func countRequestChangesRounds(reviews, comments []github.ReviewRecord) int {
	rounds := 0
	for _, entry := range github.BuildReviewTimeline(reviews, comments) {
		if entry.Verdict == "REQUEST_CHANGES" {
			rounds++
		}
	}
	return rounds
}

func formatReworkDetail(facts prFacts, p github.PRSummary, targetBranch string, maxRounds int) string {
	switch {
	case facts.hasMergeConflict:
		base := strings.TrimSpace(targetBranch)
		if base == "" {
			base = strings.TrimSpace(p.BaseRefName)
		}
		if base == "" {
			base = "dev"
		}
		return fmt.Sprintf("merge conflict with %s (resolve & push)", base)
	case facts.requestChangesOnHead:
		return fmt.Sprintf("REQUEST_CHANGES (round %d/%d)", facts.rounds, maxRounds)
	default:
		return facts.ci.Reason
	}
}

func isPRExempt(cfg *shared.Config, p github.PRSummary) bool {
	if cfg == nil {
		return false
	}
	return cfg.IsPRExempt(p.LabelNames(), p.BaseRefName)
}
