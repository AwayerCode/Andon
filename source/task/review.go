package task

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// ReviewOptions configures `andon task review`.
type ReviewOptions struct {
	IssueRef      string
	PRRef         string
	ExplicitSince string
	SinceChanged  bool
	WorkspaceMode string
	OutPath       string
	JSONOut       bool
	DryRun        bool
	Stdout        io.Writer
	Stderr        io.Writer
}

// RunReview validates Issue/PR contracts, guards against redundant re-reviews,
// and emits a full or incremental headless review task packet.
func RunReview(ctx context.Context, opts ReviewOptions) error {
	outW := opts.Stdout
	if outW == nil {
		outW = os.Stdout
	}
	errW := opts.Stderr
	if errW == nil {
		errW = os.Stderr
	}
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	issueNum, err := shared.ParsePositiveInt(opts.IssueRef, "issue#")
	if err != nil {
		return fmt.Errorf("[andon-task] %w", err)
	}
	prNum, err := shared.ParsePositiveInt(opts.PRRef, "pr#")
	if err != nil {
		return fmt.Errorf("[andon-task] %w", err)
	}
	explicitSince := opts.ExplicitSince
	if opts.SinceChanged {
		explicitSince, err = shared.ParseCommitSHA(explicitSince)
		if err != nil {
			return fmt.Errorf("[andon-task] %w", err)
		}
	}

	workspaceMode := strings.ToLower(strings.TrimSpace(opts.WorkspaceMode))
	if workspaceMode == "" {
		workspaceMode = "readonly"
	}
	if workspaceMode != "readonly" && workspaceMode != "isolated" {
		return fmt.Errorf("[andon-task] --workspace supports only readonly | isolated, got: %q", workspaceMode)
	}

	type issueLabel struct {
		Name string `json:"name"`
	}
	type issueData struct {
		Number int          `json:"number"`
		Title  string       `json:"title"`
		Body   string       `json:"body"`
		URL    string       `json:"url"`
		State  string       `json:"state"`
		Labels []issueLabel `json:"labels"`
	}
	type prData struct {
		Number            int                        `json:"number"`
		Title             string                     `json:"title"`
		Body              string                     `json:"body"`
		URL               string                     `json:"url"`
		State             string                     `json:"state"`
		IsDraft           bool                       `json:"isDraft"`
		HeadRefName       string                     `json:"headRefName"`
		HeadRefOID        string                     `json:"headRefOid"`
		BaseRefName       string                     `json:"baseRefName"`
		Reviews           []github.ReviewRecord      `json:"reviews"`
		Comments          []github.ReviewRecord      `json:"comments"`
		StatusCheckRollup []github.StatusCheckRecord `json:"statusCheckRollup"`
	}

	var (
		iss    issueData
		prInfo prData
		issErr error
		prErr  error
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		iss, issErr = shared.RunJSON[issueData](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state,labels")
	}()
	go func() {
		defer wg.Done()
		prInfo, prErr = shared.RunJSON[prData](ctx, cfg.RepoRoot, "gh",
			"pr", "view", strconv.Itoa(prNum), "--json",
			"number,title,body,url,state,isDraft,headRefName,headRefOid,baseRefName,reviews,comments,statusCheckRollup")
	}()
	wg.Wait()

	if issErr != nil {
		return fmt.Errorf("[andon-task] %w", issErr)
	}
	if prErr != nil {
		return fmt.Errorf("[andon-task] %w", prErr)
	}
	if strings.ToUpper(strings.TrimSpace(prInfo.State)) != "OPEN" {
		return fmt.Errorf("[andon-task] PR #%d state is %q; only OPEN PRs can be reviewed", prInfo.Number, prInfo.State)
	}
	if prInfo.IsDraft {
		return fmt.Errorf("[andon-task] PR #%d is still a Draft; mark it Ready for review before requesting review", prInfo.Number)
	}
	if prInfo.BaseRefName != cfg.PR.TargetBranch {
		return fmt.Errorf("[andon-task] PR #%d targets branch %q, expected configured targetBranch %q", prInfo.Number, prInfo.BaseRefName, cfg.PR.TargetBranch)
	}

	issueLabels := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		if name := strings.TrimSpace(l.Name); name != "" {
			issueLabels = append(issueLabels, name)
		}
	}
	if !cfg.IsIssueExempt(issueLabels) {
		if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return fmt.Errorf("[andon-task] %w", err)
		}
	}
	prFields, err := shared.ValidateYAMLContract(prInfo.Body, cfg.PR.RequiredKeys, "PR")
	if err != nil {
		return fmt.Errorf("[andon-task] %w", err)
	}
	linked, ok := shared.ExtractLinkedIssueNumber(prFields)
	if !ok || linked != iss.Number {
		return fmt.Errorf("[andon-task] PR #%d top YAML issue field (%v) does not match argument Issue #%d", prInfo.Number, prFields["issue"], iss.Number)
	}

	timeline := github.BuildReviewTimeline(prInfo.Reviews, prInfo.Comments)
	round := len(timeline) + 1
	latestVerdict := ""
	if len(timeline) > 0 {
		latestVerdict = timeline[len(timeline)-1].Verdict
	}
	lastReqSHA := ""
	lastReqBody := ""
	for i := len(timeline) - 1; i >= 0; i-- {
		if timeline[i].Verdict == "REQUEST_CHANGES" {
			lastReqSHA = timeline[i].CommitOID
			lastReqBody = timeline[i].Body
			break
		}
	}

	if explicitSince == "" && latestVerdict == "REQUEST_CHANGES" && lastReqSHA != "" && lastReqSHA == prInfo.HeadRefOID {
		short := prInfo.HeadRefOID
		if len(short) > 8 {
			short = short[:8]
		}
		return fmt.Errorf("[andon-task] PR #%d has no new commits since the last REQUEST_CHANGES (%s); redundant re-review skipped", prInfo.Number, short)
	}

	sinceSHA := explicitSince
	if sinceSHA == "" && latestVerdict == "REQUEST_CHANGES" {
		sinceSHA = lastReqSHA
	}
	isIncremental := sinceSHA != ""
	reviewMode := "full"
	if isIncremental {
		reviewMode = "incremental"
	}

	shouldInlinePriorReq := isIncremental &&
		latestVerdict == "REQUEST_CHANGES" &&
		lastReqBody != "" &&
		(explicitSince == "" || lastReqSHA == "" || strings.HasPrefix(strings.ToLower(lastReqSHA), strings.ToLower(explicitSince)))

	ciSummary := github.FormatCIChecksSummary(prInfo.StatusCheckRollup)
	var modeLines []string
	if isIncremental {
		modeLines = []string{
			fmt.Sprintf("- Review Round: #%d", round),
			"- Review Mode: incremental",
			fmt.Sprintf("- Since Commit: %s", sinceSHA),
			fmt.Sprintf("- Current Head Commit: %s", prInfo.HeadRefOID),
		}
		if shouldInlinePriorReq {
			modeLines = append(modeLines, fmt.Sprintf("- Incremental re-review: the prior `REQUEST_CHANGES` review is inlined verbatim below; focus on the incremental diff `%s..%s` and added regression tests to verify every finding is closed.", sinceSHA, prInfo.HeadRefOID))
		} else {
			modeLines = append(modeLines, fmt.Sprintf("- Incremental re-review: focus on the incremental diff `%s..%s` and corresponding regression tests (run `gh pr view %d --json reviews,comments` if you need prior review history).", sinceSHA, prInfo.HeadRefOID, prInfo.Number))
		}
	} else {
		modeLines = []string{
			fmt.Sprintf("- Review Round: #%d", round),
			"- Review Mode: full",
			fmt.Sprintf("- Current Head Commit: %s", prInfo.HeadRefOID),
		}
	}

	diffHint := fmt.Sprintf("git diff origin/%s...%s", prInfo.BaseRefName, prInfo.HeadRefOID)
	if sinceSHA != "" {
		diffHint = fmt.Sprintf("git diff %s..%s (if rebase/force-push made the old commit unreachable, fall back to `gh pr diff %d`)", sinceSHA, prInfo.HeadRefOID, prInfo.Number)
	}

	var workspaceLine string
	if workspaceMode == "isolated" {
		workspaceLine = fmt.Sprintf("- Workspace Mode: isolated (dedicated isolated worktree: inspect directly via `gh pr diff %d`; only if you need to run adversarial samples or reproduce a suspected edge case, run `gh pr checkout %d` inside this isolated worktree and execute targeted unit tests)",
			prInfo.Number, prInfo.Number)
	} else {
		workspaceLine = fmt.Sprintf("- Workspace Mode: readonly (read-only static/diff review: the current workspace may still be on `%s` rather than the PR branch — **never rely on reading working-tree files directly to judge PR code, never modify or create files, and never switch branches**; run `git fetch origin %s %s` first, then inspect read-only via `gh pr diff %d`, `%s`, and `git show %s:<path>`)",
			prInfo.BaseRefName, prInfo.BaseRefName, prInfo.HeadRefName, prInfo.Number, diffHint, prInfo.HeadRefOID)
	}

	reviewGuide, err := shared.ReadRoleSkill(cfg.RepoRoot, "review")
	if err != nil {
		return fmt.Errorf("[andon-task] %w", err)
	}

	promptLines := []string{
		fmt.Sprintf("# Task: Review PR #%d for Issue #%d", prInfo.Number, iss.Number),
		"",
		fmt.Sprintf("- Target Issue: #%d (%s)", iss.Number, iss.URL),
		fmt.Sprintf("- Target PR: #%d (%s)", prInfo.Number, prInfo.URL),
		fmt.Sprintf("- PR Branch: %s -> %s", prInfo.HeadRefName, prInfo.BaseRefName),
		fmt.Sprintf("- CI Checks Snapshot: %s", ciSummary),
	}
	promptLines = append(promptLines, modeLines...)
	promptLines = append(promptLines,
		workspaceLine,
		"- The authoritative Issue snapshot, PR description, and CI snapshot are inlined below (no need to re-run `gh issue view` / `gh pr view` at startup); if CI is still pending, inspect the static diff, contract, and source first, then run `gh pr checks` once before posting your final verdict.",
		"",
		"## Authoritative Issue Snapshot",
		"",
		strings.TrimSpace(iss.Body),
		"",
		"## PR Description Snapshot",
		"",
		strings.TrimSpace(prInfo.Body),
	)
	if shouldInlinePriorReq {
		promptLines = append(promptLines, "", "## Prior REQUEST_CHANGES Review (Verbatim)", "", lastReqBody)
	}
	promptLines = append(promptLines, "", "---", "", reviewGuide, "")
	prompt := strings.Join(promptLines, "\n")

	var sinceOut any
	if sinceSHA != "" {
		sinceOut = sinceSHA
	}

	outPath := strings.TrimSpace(opts.OutPath)
	if opts.DryRun {
		payload := map[string]any{
			"dryRun":                     true,
			"issue":                      iss.Number,
			"pr":                         prInfo.Number,
			"reviewRound":                round,
			"reviewMode":                 reviewMode,
			"workspaceMode":              workspaceMode,
			"sinceSha":                   sinceOut,
			"headRefOid":                 prInfo.HeadRefOID,
			"inlinedPriorRequestChanges": shouldInlinePriorReq,
			"promptBytes":                len(prompt),
			"prompt":                     prompt,
		}
		if outPath != "" {
			payload["outPath"] = outPath
		}
		return shared.WriteJSON(outW, payload)
	}

	if outPath != "" {
		if err := writePromptFile(outPath, prompt); err != nil {
			return fmt.Errorf("[andon-task] %w", err)
		}
	}

	if opts.JSONOut {
		payload := map[string]any{
			"issue":                      iss.Number,
			"pr":                         prInfo.Number,
			"reviewRound":                round,
			"reviewMode":                 reviewMode,
			"workspaceMode":              workspaceMode,
			"sinceSha":                   sinceOut,
			"headRefOid":                 prInfo.HeadRefOID,
			"inlinedPriorRequestChanges": shouldInlinePriorReq,
			"promptBytes":                len(prompt),
		}
		if outPath != "" {
			payload["outPath"] = outPath
		} else {
			payload["prompt"] = prompt
		}
		return shared.WriteJSON(outW, payload)
	}

	if outPath != "" {
		fmt.Fprintf(errW, "[andon-task] Wrote review task packet for PR #%d (Issue #%d) to %s (%d bytes)\n", prInfo.Number, iss.Number, outPath, len(prompt))
		return nil
	}

	fmt.Fprint(outW, prompt)
	return nil
}
