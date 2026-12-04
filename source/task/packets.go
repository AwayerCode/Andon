package task

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// BuildImplementPrompt validates an OPEN Issue, optionally syncs the board to In Progress,
// and returns the verbatim headless implementation prompt packet.
func BuildImplementPrompt(ctx context.Context, cfg *shared.Config, issueNum int, syncBoard bool) (string, error) {
	type issueData struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		URL    string `json:"url"`
		State  string `json:"state"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}

	hasBoard := cfg.HasBoard()
	var (
		iss     issueData
		issErr  error
		meta    *github.ProjectMeta
		metaErr error
		wg      sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		iss, issErr = shared.RunJSON[issueData](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state,labels")
	}()
	if syncBoard && hasBoard {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta, metaErr = github.LoadProjectMeta(ctx, cfg)
		}()
	}
	wg.Wait()
	if issErr != nil {
		return "", fmt.Errorf("[andon-task] %w", issErr)
	}
	if strings.ToUpper(strings.TrimSpace(iss.State)) != "OPEN" {
		return "", fmt.Errorf("[andon-task] Issue #%d state is %q; only OPEN issues can generate task packets", iss.Number, iss.State)
	}

	labels := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		labels = append(labels, l.Name)
	}
	exempt := cfg.IsIssueExempt(labels)
	if !exempt {
		if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return "", fmt.Errorf("[andon-task] Issue #%d: %w", iss.Number, err)
		}
	}

	skillContent, err := shared.ReadRoleSkill(cfg.RepoRoot, "implement")
	if err != nil {
		return "", fmt.Errorf("[andon-task] %w", err)
	}

	if syncBoard && hasBoard && !exempt && metaErr == nil {
		_ = github.AddAndSetStatus(ctx, cfg, iss.URL, "in-progress", meta)
	}

	return strings.Join([]string{
		fmt.Sprintf("# Task: Implement Issue #%d", iss.Number),
		"",
		fmt.Sprintf("- Target Issue: #%d (%s)", iss.Number, iss.URL),
		fmt.Sprintf("- Issue Title: %s", iss.Title),
		"- Before taking any action, read `AGENTS.md` at the repository root and implement strictly against the authoritative Issue snapshot inlined below (only re-run `gh issue view` if the coordinator notifies you of an update; no need to re-fetch at startup).",
		"- If you are in a newly created isolated git worktree without prepared dependency directories, run `andon worktree setup` first to accelerate dependency setup.",
		"",
		"## Authoritative Issue Snapshot",
		"",
		strings.TrimSpace(iss.Body),
		"",
		"---",
		"",
		skillContent,
		"",
	}, "\n"), nil
}

// BuildReviewPrompt validates an Issue/PR pair and returns the verbatim headless review prompt packet.
func BuildReviewPrompt(ctx context.Context, cfg *shared.Config, issueNum, prNum int, workspaceMode string) (string, error) {
	workspaceMode = strings.ToLower(strings.TrimSpace(workspaceMode))
	if workspaceMode == "" {
		workspaceMode = "readonly"
	}
	if workspaceMode != "readonly" && workspaceMode != "isolated" {
		return "", fmt.Errorf("[andon-task] --workspace supports only readonly | isolated, got: %q", workspaceMode)
	}

	type issueData struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		URL    string `json:"url"`
		State  string `json:"state"`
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
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state")
	}()
	go func() {
		defer wg.Done()
		prInfo, prErr = shared.RunJSON[prData](ctx, cfg.RepoRoot, "gh",
			"pr", "view", strconv.Itoa(prNum), "--json",
			"number,title,body,url,state,isDraft,headRefName,headRefOid,baseRefName,reviews,comments,statusCheckRollup")
	}()
	wg.Wait()

	if issErr != nil {
		return "", fmt.Errorf("[andon-task] %w", issErr)
	}
	if prErr != nil {
		return "", fmt.Errorf("[andon-task] %w", prErr)
	}
	if strings.ToUpper(strings.TrimSpace(prInfo.State)) != "OPEN" {
		return "", fmt.Errorf("[andon-task] PR #%d state is %q; only OPEN PRs can be reviewed", prInfo.Number, prInfo.State)
	}
	if prInfo.IsDraft {
		return "", fmt.Errorf("[andon-task] PR #%d is still a Draft; mark it Ready for review before requesting review", prInfo.Number)
	}
	if prInfo.BaseRefName != cfg.PR.TargetBranch {
		return "", fmt.Errorf("[andon-task] PR #%d targets branch %q, expected configured targetBranch %q", prInfo.Number, prInfo.BaseRefName, cfg.PR.TargetBranch)
	}

	if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
		return "", fmt.Errorf("[andon-task] %w", err)
	}
	prFields, err := shared.ValidateYAMLContract(prInfo.Body, cfg.PR.RequiredKeys, "PR")
	if err != nil {
		return "", fmt.Errorf("[andon-task] %w", err)
	}
	linked, ok := shared.ExtractLinkedIssueNumber(prFields)
	if !ok || linked != iss.Number {
		return "", fmt.Errorf("[andon-task] PR #%d top YAML issue field (%v) does not match argument Issue #%d", prInfo.Number, prFields["issue"], iss.Number)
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

	if latestVerdict == "REQUEST_CHANGES" && lastReqSHA != "" && lastReqSHA == prInfo.HeadRefOID {
		short := prInfo.HeadRefOID
		if len(short) > 8 {
			short = short[:8]
		}
		return "", fmt.Errorf("[andon-task] PR #%d has no new commits since the last REQUEST_CHANGES (%s); redundant re-review skipped", prInfo.Number, short)
	}

	sinceSHA := ""
	if latestVerdict == "REQUEST_CHANGES" {
		sinceSHA = lastReqSHA
	}
	isIncremental := sinceSHA != ""
	shouldInlinePriorReq := isIncremental && latestVerdict == "REQUEST_CHANGES" && lastReqBody != ""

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
		return "", fmt.Errorf("[andon-task] %w", err)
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
	return strings.Join(promptLines, "\n"), nil
}

// BuildFixPrompt builds a headless implementation prompt for fixing review feedback or CI failures on an existing PR branch.
func BuildFixPrompt(ctx context.Context, cfg *shared.Config, issueNum, prNum int) (string, error) {
	type issueData struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		URL    string `json:"url"`
		State  string `json:"state"`
	}
	type prData struct {
		Number            int                        `json:"number"`
		Title             string                     `json:"title"`
		Body              string                     `json:"body"`
		URL               string                     `json:"url"`
		State             string                     `json:"state"`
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
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state")
	}()
	go func() {
		defer wg.Done()
		prInfo, prErr = shared.RunJSON[prData](ctx, cfg.RepoRoot, "gh",
			"pr", "view", strconv.Itoa(prNum), "--json",
			"number,title,body,url,state,headRefName,headRefOid,baseRefName,reviews,comments,statusCheckRollup")
	}()
	wg.Wait()

	if issErr != nil {
		return "", fmt.Errorf("[andon-task] %w", issErr)
	}
	if prErr != nil {
		return "", fmt.Errorf("[andon-task] %w", prErr)
	}

	skillContent, err := shared.ReadRoleSkill(cfg.RepoRoot, "implement")
	if err != nil {
		return "", fmt.Errorf("[andon-task] %w", err)
	}

	timeline := github.BuildReviewTimeline(prInfo.Reviews, prInfo.Comments)
	lastReqBody := ""
	for i := len(timeline) - 1; i >= 0; i-- {
		if timeline[i].Verdict == "REQUEST_CHANGES" {
			lastReqBody = timeline[i].Body
			break
		}
	}
	ciSummary := github.FormatCIChecksSummary(prInfo.StatusCheckRollup)

	lines := []string{
		fmt.Sprintf("# Task: Implement Issue #%d (Fix PR #%d)", iss.Number, prInfo.Number),
		"",
		fmt.Sprintf("- Target Issue: #%d (%s)", iss.Number, iss.URL),
		fmt.Sprintf("- Target PR: #%d (%s)", prInfo.Number, prInfo.URL),
		fmt.Sprintf("- PR Branch: %s -> %s (HEAD: %s)", prInfo.HeadRefName, prInfo.BaseRefName, prInfo.HeadRefOID),
		fmt.Sprintf("- CI Checks Snapshot: %s", ciSummary),
		"- You are checked out on the existing PR branch. Fix all review findings and/or failing CI checks, run verification tests, commit, and push new commits to the existing PR branch (do not open a duplicate PR).",
		"",
		"## Authoritative Issue Snapshot",
		"",
		strings.TrimSpace(iss.Body),
		"",
		"## Current PR Description",
		"",
		strings.TrimSpace(prInfo.Body),
	}
	if lastReqBody != "" {
		lines = append(lines, "", "## Latest REQUEST_CHANGES Review (Verbatim)", "", lastReqBody)
	}
	lines = append(lines, "", "---", "", skillContent, "")
	return strings.Join(lines, "\n"), nil
}
