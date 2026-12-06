package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// NewDemoControllerOptions builds an offline, zero-side-effect ControllerOptions with realistic
// in-memory GitHub Issues & PRs covering Design, Implement, Verify, and Done lifecycles,
// evaluated through the real EvaluateSnapshot engine without touching GitHub, git, or an LLM.
func NewDemoControllerOptions(maxParallel int, autoClose bool) ControllerOptions {
	if maxParallel <= 0 {
		maxParallel = DefaultParallel
	}

	cfg := &shared.Config{
		RepoRoot: "demo-repo",
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
		Issue:    shared.IssueConfig{RequiredKeys: slices.Clone(shared.DefaultIssueRequiredKeys)},
	}
	cfg.PR.RequiredKeys = slices.Clone(shared.DefaultPRRequiredKeys)

	type demoIssue struct {
		number int
		title  string
		body   string
		url    string
		state  string
		labels []string
	}
	type demoPR struct {
		summary github.PRSummary
	}

	makeContract := func(scope ...string) string {
		quoted := make([]string, 0, len(scope))
		for _, s := range scope {
			quoted = append(quoted, fmt.Sprintf("%q", s))
		}
		return fmt.Sprintf("```yaml\nscope: [%s]\ninvariants:\n  - \"preserve stateless boundaries\"\nnon_goals:\n  - \"none\"\nacceptance:\n  - \"make test passes\"\n```\n\nSpecification body.", strings.Join(quoted, ", "))
	}
	makePRBody := func(issueNum int) string {
		return fmt.Sprintf("```yaml\nissue: \"#%d\"\ndeviations: none\nevidence:\n  - \"make test passed\"\n```\n\nImplementation summary.", issueNum)
	}
	greenCI := func() []github.StatusCheckRecord {
		return []github.StatusCheckRecord{
			{Name: "vet", Status: "COMPLETED", Conclusion: "SUCCESS"},
			{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS"},
		}
	}

	var mu sync.Mutex
	nextPR := 40
	commitSeq := 1

	issues := []*demoIssue{
		{
			number: 9,
			title:  "Design multi-stage pipeline telemetry hooks",
			body:   "Draft request: add structured metrics for pipeline stage latency.",
			url:    "https://github.com/example/demo/issues/9",
			state:  "OPEN",
			labels: []string{github.LabelTaskReady, github.LabelStageDesignPending},
		},
		{
			number: 10,
			title:  "Align repository layout to design/source/tests",
			body:   makeContract("design", "deploy"),
			url:    "https://github.com/example/demo/issues/10",
			state:  "OPEN",
			labels: []string{github.LabelTaskInProgress, github.LabelStageVerifyPending},
		},
		{
			number: 11,
			title:  "Harden Windows hook path normalization",
			body:   makeContract("source/hook"),
			url:    "https://github.com/example/demo/issues/11",
			state:  "OPEN",
			labels: []string{github.LabelTaskInProgress, github.LabelStageVerifyPending},
		},
		{
			number: 12,
			title:  "Fix incremental re-review SHA boundary check",
			body:   makeContract("source/task"),
			url:    "https://github.com/example/demo/issues/12",
			state:  "OPEN",
			labels: []string{github.LabelTaskInProgress, github.LabelStageImplementPending},
		},
		{
			number: 14,
			title:  "Add interactive TUI live board command",
			body:   makeContract("source/ui/tui"),
			url:    "https://github.com/example/demo/issues/14",
			state:  "OPEN",
			labels: []string{github.LabelTaskReady, github.LabelStageImplementPending},
		},
		{
			number: 15,
			title:  "Refine TUI column card formatting",
			body:   makeContract("source/ui/tui/view.go"),
			url:    "https://github.com/example/demo/issues/15",
			state:  "OPEN",
			labels: []string{github.LabelTaskReady, github.LabelStageImplementPending},
		},
		{
			number: 17,
			title:  "Optimize worktree CoW clone error messages",
			body:   makeContract("source/workspace"),
			url:    "https://github.com/example/demo/issues/17",
			state:  "OPEN",
			labels: []string{github.LabelTaskInProgress, github.LabelStageVerifyPending},
		},
		{
			number: 19,
			title:  "Refactor legacy YAML parser edge cases",
			body:   makeContract("source/shared"),
			url:    "https://github.com/example/demo/issues/19",
			state:  "OPEN",
			labels: []string{github.LabelTaskInProgress, github.LabelStageImplementError},
		},
	}

	prs := []*demoPR{
		{
			summary: github.PRSummary{
				Number:            31,
				Title:             "Align repository layout",
				Body:              makePRBody(10),
				URL:               "https://github.com/example/demo/pull/31",
				State:             "OPEN",
				BaseRefName:       "dev",
				HeadRefName:       "feat/issue-10",
				HeadRefOID:        "a1b2c3d4",
				ReviewDecision:    "APPROVED",
				Reviews:           []github.ReviewRecord{{State: "APPROVED", Body: "APPROVE", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "a1b2c3d4"}}},
				StatusCheckRollup: greenCI(),
			},
		},
		{
			summary: github.PRSummary{
				Number:            33,
				Title:             "Harden Windows hook paths",
				Body:              makePRBody(11),
				URL:               "https://github.com/example/demo/pull/33",
				State:             "OPEN",
				BaseRefName:       "dev",
				HeadRefName:       "feat/issue-11",
				HeadRefOID:        "b2c3d4e5",
				StatusCheckRollup: greenCI(),
			},
		},
		{
			summary: github.PRSummary{
				Number:      34,
				Title:       "Fix incremental re-review SHA check",
				Body:        makePRBody(12),
				URL:         "https://github.com/example/demo/pull/34",
				State:       "OPEN",
				BaseRefName: "dev",
				HeadRefName: "feat/issue-12",
				HeadRefOID:  "c3d4e5f6",
				Reviews: []github.ReviewRecord{
					{State: "CHANGES_REQUESTED", Body: "REQUEST_CHANGES\nAdd regression test for short SHA prefix.", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "c3d4e5f6"}},
				},
				StatusCheckRollup: greenCI(),
			},
		},
		{
			summary: github.PRSummary{
				Number:      35,
				Title:       "Optimize worktree CoW error messages",
				Body:        makePRBody(17),
				URL:         "https://github.com/example/demo/pull/35",
				State:       "OPEN",
				BaseRefName: "dev",
				HeadRefName: "feat/issue-17",
				HeadRefOID:  "d4e5f6a7",
				StatusCheckRollup: []github.StatusCheckRecord{
					{Name: "test", Status: "IN_PROGRESS"},
				},
			},
		},
	}

	toIssueSummaries := func() []github.IssueSummary {
		out := make([]github.IssueSummary, 0, len(issues))
		for _, iss := range issues {
			if iss.state != "OPEN" {
				continue
			}
			out = append(out, makeDemoIssueSummary(iss.number, iss.title, iss.body, iss.url, iss.state, iss.labels))
		}
		return out
	}

	toPRSummaries := func() []github.PRSummary {
		out := make([]github.PRSummary, 0, len(prs))
		for _, p := range prs {
			if p.summary.State != "OPEN" {
				continue
			}
			out = append(out, p.summary)
		}
		return out
	}

	scanFn := func(_ context.Context, scanCfg *shared.Config, opts ScanOptions) (*Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		return EvaluateSnapshot(scanCfg, toIssueSummaries(), toPRSummaries(), opts), nil
	}

	mutator := LabelMutatorFunc(func(_ context.Context, _ *shared.Config, issueNum int, newState TaskState, newStage StageID, newStageState StageState) error {
		mu.Lock()
		defer mu.Unlock()
		for _, iss := range issues {
			if iss.number != issueNum {
				continue
			}
			plan, err := github.PlanIssueLabelTransition(issueNum, iss.labels, newState.Label(), newStage.Label(newStageState))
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
		}
		return nil
	})

	execFn := func(ctx context.Context, _ *shared.Config, _ AgentSpec, t Task, _ bool, logs *LogBuffer) error {
		steps := []string{
			fmt.Sprintf("[demo] Running %s for Issue #%d (%s)", t.WorkKind, t.IssueNumber, t.IssueTitle),
			fmt.Sprintf("[demo] Verifying stage deliverables for Issue #%d...", t.IssueNumber),
			fmt.Sprintf("[demo] Completed %s for Issue #%d.", t.WorkKind, t.IssueNumber),
		}
		for _, line := range steps {
			logs.Append(line)
			select {
			case <-ctx.Done():
				logs.Append("[demo] Cancelled.")
				return ctx.Err()
			case <-time.After(600 * time.Millisecond):
			}
		}

		mu.Lock()
		defer mu.Unlock()
		switch t.WorkKind {
		case WorkDesign:
			for _, iss := range issues {
				if iss.number == t.IssueNumber {
					iss.body = makeContract("source/pipeline")
					break
				}
			}

		case WorkImplementInitial:
			prNum := nextPR
			nextPR++
			commitSeq++
			prs = append(prs, &demoPR{
				summary: github.PRSummary{
					Number:            prNum,
					Title:             t.IssueTitle,
					Body:              makePRBody(t.IssueNumber),
					URL:               fmt.Sprintf("https://github.com/example/demo/pull/%d", prNum),
					State:             "OPEN",
					BaseRefName:       "dev",
					HeadRefName:       fmt.Sprintf("feat/issue-%d", t.IssueNumber),
					HeadRefOID:        fmt.Sprintf("dead%04d", commitSeq),
					StatusCheckRollup: greenCI(),
				},
			})

		case WorkImplementRework:
			commitSeq++
			for _, p := range prs {
				if p.summary.Number == t.PRNumber {
					p.summary.HeadRefOID = fmt.Sprintf("beef%04d", commitSeq)
					p.summary.StatusCheckRollup = greenCI()
					p.summary.Mergeable = "MERGEABLE"
					p.summary.MergeStateStatus = "CLEAN"
					break
				}
			}

		case WorkVerifyReview:
			for _, p := range prs {
				if p.summary.Number == t.PRNumber {
					p.summary.ReviewDecision = "APPROVED"
					p.summary.Reviews = append(p.summary.Reviews, github.ReviewRecord{
						State:       "APPROVED",
						Body:        "APPROVE",
						SubmittedAt: time.Now().UTC().Format(time.RFC3339),
						Commit:      &github.ReviewCommit{OID: p.summary.HeadRefOID},
					})
					break
				}
			}

		case WorkVerifyCloseout:
			for _, p := range prs {
				if p.summary.Number == t.PRNumber {
					p.summary.State = "MERGED"
					break
				}
			}
			for _, iss := range issues {
				if iss.number == t.IssueNumber {
					iss.state = "CLOSED"
					break
				}
			}
		}
		return nil
	}

	autoCloseCopy := autoClose
	return ControllerOptions{
		Config:       cfg,
		Agent:        AgentSpec{Name: "demo-agent", Args: []string{"--simulated"}},
		MaxParallel:  maxParallel,
		Interval:     10 * time.Second,
		AutoClose:    &autoCloseCopy,
		MaxRounds:    DefaultMaxRounds,
		ScanFn:       scanFn,
		ExecFn:       execFn,
		LabelMutator: mutator,
		CheckBranchFn: func(_ context.Context, _, devBranch string) BranchCheck {
			return BranchCheck{CurrentBranch: devBranch, DevBranch: devBranch, OnDev: true}
		},
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) ClearPlan {
			return ClearPlan{}
		},
		ExecClearFn: func(_ context.Context, _ string, _ ClearPlan) ClearResult {
			return ClearResult{}
		},
		InspectWIPFn: func(_ context.Context, _ string, _ int, _ string) *WorktreeWIP {
			return nil
		},
	}
}

func makeDemoIssueSummary(num int, title, body, url, state string, labels []string) github.IssueSummary {
	rawLabels := make([]map[string]string, 0, len(labels))
	for _, l := range labels {
		rawLabels = append(rawLabels, map[string]string{"name": l})
	}
	payload, _ := json.Marshal(map[string]any{
		"number": num,
		"title":  title,
		"body":   body,
		"url":    url,
		"state":  state,
		"labels": rawLabels,
	})
	var iss github.IssueSummary
	_ = json.Unmarshal(payload, &iss)
	return iss
}
