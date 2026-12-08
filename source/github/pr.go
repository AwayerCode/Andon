package github

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/AwayerCode/Andon/source/shared"
)

var (
	remoteRefNotExistRe = regexp.MustCompile(`(?i)remote ref does not exist`)
	prURLRe             = regexp.MustCompile(`https?://\S+/pull/([1-9]\d*)`)
)

func extractCreatedPRURL(output string) (string, int) {
	matches := prURLRe.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return strings.TrimSpace(output), 0
	}
	last := matches[len(matches)-1]
	url := trailingURLRe.ReplaceAllString(last[0], "")
	num, _ := strconv.Atoi(last[1])
	return url, num
}

// CreatePROptions configures `andon pr create`.
type CreatePROptions struct {
	Title          string
	BodyFile       string
	Base           string
	Labels         []string
	Draft          bool
	DryRun         bool
	JSONOut        bool
	StructureCheck func(repoRoot string) error
	Stdin          io.Reader
	Stdout         io.Writer
	Stderr         io.Writer
}

// CreatePR validates the PR YAML contract (and optional repository structure gate), opens a pull request
// against the target branch, and advances linked task::implement Issues to task::verify + status::todo.
func CreatePR(ctx context.Context, opts CreatePROptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		return fmt.Errorf("[andon-pr] --title cannot be empty")
	}
	if strings.TrimSpace(opts.BodyFile) == "" {
		return fmt.Errorf("[andon-pr] missing required flag --body-file <path>")
	}
	base := strings.TrimSpace(opts.Base)
	if base == "" {
		base = cfg.PR.TargetBranch
	}

	body, fromStdin, bodyArg, err := shared.ReadBodyInput(cfg.RepoRoot, opts.BodyFile, opts.Stdin)
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}

	normalizedLabels := shared.SplitLabels(opts.Labels)
	exempt := cfg.IsPRExempt(normalizedLabels, base)
	var (
		linkedIssue    any
		linkedIssueNum int
	)
	if !exempt {
		fields, err := shared.ValidateYAMLContract(body, cfg.PR.RequiredKeys, "PR")
		if err != nil {
			return fmt.Errorf("[andon-pr] %w", err)
		}
		num, ok := shared.ExtractLinkedIssueNumber(fields)
		if !ok {
			return fmt.Errorf("[andon-pr] PR top YAML issue field must be a valid Issue number (e.g. \"#123\"), got: %v", fields["issue"])
		}
		linkedIssue = num
		linkedIssueNum = num
	}

	if !exempt && !opts.Draft && opts.StructureCheck != nil {
		if err := opts.StructureCheck(cfg.RepoRoot); err != nil {
			return fmt.Errorf("[andon-pr] %w", err)
		}
	}

	var labelPlan LabelTransitionPlan
	if !exempt && !opts.Draft && linkedIssueNum > 0 {
		issInfo, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(linkedIssueNum), "--json", "number,url,labels")
		if err != nil {
			return fmt.Errorf("[andon-pr] failed to inspect linked Issue #%d: %w", linkedIssueNum, err)
		}
		issueLabels := extractLabelNames(issInfo.Labels)
		if !cfg.IsIssueExempt(issueLabels) {
			parsed := ParseTaskStatusLabels(issueLabels)
			if parsed.Valid && parsed.Task == LabelTaskImplement && parsed.Status != LabelStatusBlock {
				labelPlan, err = planCLITaskTransition(linkedIssueNum, issueLabels, LabelTaskVerify, LabelStatusTodo)
				if err != nil {
					return fmt.Errorf("[andon-pr] %w", err)
				}
			}
		}
	}

	prArgs := []string{"pr", "create", "--base", base, "--title", title, "--body-file", bodyArg}
	for _, l := range normalizedLabels {
		prArgs = append(prArgs, "--label", l)
	}
	if opts.Draft {
		prArgs = append(prArgs, "--draft")
	}

	commands := [][]string{append([]string{"gh"}, prArgs...)}
	if !labelPlan.IsNoop() {
		commands = append(commands, append([]string{"gh"}, labelPlan.EditArgs()...))
	}

	outW, _ := resolveWriters(opts.Stdout, opts.Stderr)
	cwd, _ := os.Getwd()
	if opts.DryRun {
		payload := map[string]any{
			"dryRun":      true,
			"action":      "create",
			"exempt":      exempt,
			"linkedIssue": linkedIssue,
			"base":        base,
			"cwd":         cwd,
			"commands":    commands,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}

	// Run `gh pr create` in the caller's working directory (e.g. an implementation worktree) so it targets the active branch.
	var out string
	if fromStdin {
		out, _, err = shared.RunCommandWithStdin(ctx, cwd, body, "gh", prArgs...)
	} else {
		out, _, err = shared.RunCommand(ctx, cwd, "gh", prArgs...)
	}
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}
	if !labelPlan.IsNoop() {
		if err := applyLabelTransitionPlan(ctx, cfg.RepoRoot, labelPlan); err != nil {
			return fmt.Errorf("[andon-pr] %w", err)
		}
	}
	if opts.JSONOut {
		prURL, prNum := extractCreatedPRURL(out)
		payload := map[string]any{
			"action":      "create",
			"pr":          prNum,
			"url":         prURL,
			"exempt":      exempt,
			"linkedIssue": linkedIssue,
			"base":        base,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}
	_, _ = fmt.Fprintln(outW, out)
	if !labelPlan.IsNoop() {
		_, _ = fmt.Fprintf(outW, "[andon-pr] Updated Issue #%d labels (%s + %s)\n", linkedIssueNum, labelPlan.Task, labelPlan.Status)
	}
	return nil
}

// ClosePROptions configures `andon pr close`.
type ClosePROptions struct {
	IssueRef string
	PRRef    string
	Force    bool
	DryRun   bool
	JSONOut  bool
	Stdout   io.Writer
	Stderr   io.Writer
}

// ClosePR verifies review and CI gates, merges the PR, closes the Issue, and cleans branches.
func ClosePR(ctx context.Context, opts ClosePROptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	issueNum, err := shared.ParsePositiveInt(opts.IssueRef, "issue#")
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}
	prNum, err := shared.ParsePositiveInt(opts.PRRef, "pr#")
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}

	type issueInfo struct {
		Number int       `json:"number"`
		URL    string    `json:"url"`
		State  string    `json:"state"`
		Labels []ghLabel `json:"labels"`
	}
	type prInfo struct {
		Number            int                 `json:"number"`
		URL               string              `json:"url"`
		Body              string              `json:"body"`
		State             string              `json:"state"`
		IsDraft           bool                `json:"isDraft"`
		IsCrossRepository bool                `json:"isCrossRepository"`
		BaseRefName       string              `json:"baseRefName"`
		HeadRefName       string              `json:"headRefName"`
		HeadRefOID        string              `json:"headRefOid"`
		Mergeable         string              `json:"mergeable"`
		MergeStateStatus  string              `json:"mergeStateStatus"`
		ReviewDecision    string              `json:"reviewDecision"`
		Reviews           []ReviewRecord      `json:"reviews"`
		Comments          []ReviewRecord      `json:"comments"`
		StatusCheckRollup []StatusCheckRecord `json:"statusCheckRollup"`
	}

	var (
		issInfo issueInfo
		prData  prInfo
		issErr  error
		prErr   error
		fetchWg sync.WaitGroup
	)
	fetchWg.Add(2)
	go func() {
		defer fetchWg.Done()
		issInfo, issErr = shared.RunJSON[issueInfo](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,state,labels")
	}()
	go func() {
		defer fetchWg.Done()
		prData, prErr = shared.RunJSON[prInfo](ctx, cfg.RepoRoot, "gh",
			"pr", "view", strconv.Itoa(prNum), "--json",
			"number,url,body,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,mergeable,mergeStateStatus,reviewDecision,reviews,comments,statusCheckRollup")
	}()
	fetchWg.Wait()

	if issErr != nil {
		return fmt.Errorf("[andon-pr] %w", issErr)
	}
	if prErr != nil {
		return fmt.Errorf("[andon-pr] %w", prErr)
	}
	issueLabels := extractLabelNames(issInfo.Labels)
	issueExempt := cfg.IsIssueExempt(issueLabels)

	if prData.BaseRefName != cfg.PR.TargetBranch {
		return fmt.Errorf("[andon-pr] PR #%d targets branch %q, expected configured targetBranch %q", prData.Number, prData.BaseRefName, cfg.PR.TargetBranch)
	}
	if prData.IsDraft {
		return fmt.Errorf("[andon-pr] PR #%d is still a Draft; cannot merge and close", prData.Number)
	}
	if prData.State != "OPEN" && prData.State != "MERGED" {
		return fmt.Errorf("[andon-pr] PR #%d state is %q; cannot close", prData.Number, prData.State)
	}

	fields, err := shared.ValidateYAMLContract(prData.Body, cfg.PR.RequiredKeys, "PR")
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}
	linked, ok := shared.ExtractLinkedIssueNumber(fields)
	if !ok || linked != issInfo.Number {
		return fmt.Errorf("[andon-pr] PR #%d top YAML issue field (%v) does not match argument Issue #%d", prData.Number, fields["issue"], issInfo.Number)
	}

	if prData.State == "OPEN" && !opts.Force {
		if strings.EqualFold(strings.TrimSpace(prData.Mergeable), "CONFLICTING") || strings.EqualFold(strings.TrimSpace(prData.MergeStateStatus), "DIRTY") {
			return fmt.Errorf("[andon-pr] PR #%d has merge conflicts (mergeable=%s, mergeStateStatus=%s); resolve conflicts before closeout",
				prData.Number, strings.TrimSpace(prData.Mergeable), strings.TrimSpace(prData.MergeStateStatus))
		}
		approved, reason := EvaluateReviewApproval(prData.HeadRefOID, prData.ReviewDecision, prData.Reviews, prData.Comments)
		if !approved {
			return fmt.Errorf("[andon-pr] PR #%d review gate failed: %s", prData.Number, reason)
		}
		ci := EvaluateCIChecks(prData.StatusCheckRollup)
		if !ci.OK {
			return fmt.Errorf("[andon-pr] PR #%d CI gate failed: %s", prData.Number, ci.Reason)
		}
	}

	var labelPlan LabelTransitionPlan
	if !issueExempt {
		parsed := ParseTaskStatusLabels(issueLabels)
		if parsed.Managed {
			labelPlan, err = planCLITaskTransition(issInfo.Number, issueLabels, LabelTaskVerify, LabelStatusDone)
			if err != nil {
				return fmt.Errorf("[andon-pr] %w", err)
			}
		}
	}

	canDeleteHeadBranch := !prData.IsCrossRepository && !cfg.IsProtectedBranch(prData.HeadRefName)

	var planned [][]string
	if prData.State == "OPEN" {
		planned = append(planned, []string{"gh", "pr", "merge", strconv.Itoa(prData.Number), "--squash"})
	}
	if issInfo.State != "CLOSED" {
		planned = append(planned, []string{"gh", "issue", "close", strconv.Itoa(issInfo.Number), "--comment", fmt.Sprintf("Merged via PR #%d", prData.Number)})
	}
	if !labelPlan.IsNoop() {
		planned = append(planned, append([]string{"gh"}, labelPlan.EditArgs()...))
	}
	if canDeleteHeadBranch {
		planned = append(planned, []string{"git", "push", "origin", "--delete", prData.HeadRefName})
	}
	if canDeleteHeadBranch && shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
		planned = append(planned, []string{"git", "branch", "-D", prData.HeadRefName})
	}

	outW, errW := resolveWriters(opts.Stdout, opts.Stderr)
	if opts.DryRun {
		payload := map[string]any{
			"dryRun":   true,
			"action":   "close",
			"issue":    issInfo.Number,
			"issueUrl": issInfo.URL,
			"pr":       prData.Number,
			"url":      prData.URL,
			"exempt":   issueExempt,
			"commands": planned,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}

	// 1. Merge PR without --delete-branch so an active worktree checkout does not cause a non-zero exit.
	if prData.State == "OPEN" {
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", "pr", "merge", strconv.Itoa(prData.Number), "--squash"); err != nil {
			return fmt.Errorf("[andon-pr] %w", err)
		}
	}

	// 2. Run Issue close and remote branch cleanup in parallel.
	var (
		closeErr  error
		remoteErr error
		postWg    sync.WaitGroup
	)
	if issInfo.State != "CLOSED" {
		postWg.Add(1)
		go func() {
			defer postWg.Done()
			_, _, closeErr = shared.RunCommand(ctx, cfg.RepoRoot, "gh",
				"issue", "close", strconv.Itoa(issInfo.Number),
				"--comment", fmt.Sprintf("Merged via PR #%d", prData.Number))
		}()
	}
	if canDeleteHeadBranch {
		postWg.Add(1)
		go func() {
			defer postWg.Done()
			_, _, remoteErr = shared.RunCommand(ctx, cfg.RepoRoot, "git", "push", "origin", "--delete", prData.HeadRefName)
		}()
	}
	postWg.Wait()

	if closeErr != nil {
		return fmt.Errorf("[andon-pr] %w", closeErr)
	}

	// 3. Synchronize Issue labels to task::verify + status::done.
	if !labelPlan.IsNoop() {
		if err := applyLabelTransitionPlan(ctx, cfg.RepoRoot, labelPlan); err != nil {
			return fmt.Errorf("[andon-pr] %w", err)
		}
	}

	var warnings []string
	if remoteErr != nil && !remoteRefNotExistRe.MatchString(remoteErr.Error()) {
		warnings = append(warnings, fmt.Sprintf("failed to delete remote branch %s (please verify manually): %v", prData.HeadRefName, remoteErr))
	}

	removedLocal := false
	if canDeleteHeadBranch && shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "branch", "-D", prData.HeadRefName); err == nil {
			removedLocal = true
		} else {
			warnings = append(warnings, fmt.Sprintf("local branch %s was not deleted (may still be checked out in a worktree; delete after removing the worktree)", prData.HeadRefName))
		}
	}

	for _, w := range warnings {
		_, _ = fmt.Fprintf(errW, "[andon-pr][warn] %s\n", w)
	}
	if opts.JSONOut {
		payload := map[string]any{
			"action":       "close",
			"issue":        issInfo.Number,
			"issueUrl":     issInfo.URL,
			"pr":           prData.Number,
			"url":          prData.URL,
			"exempt":       issueExempt,
			"removedLocal": removedLocal,
			"warnings":     warnings,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}

	if issueExempt {
		_, _ = fmt.Fprintf(outW, "[andon-pr] Closeout complete: PR #%d -> %s, exempt Issue #%d closed.\n",
			prData.Number, cfg.PR.TargetBranch, issInfo.Number)
	} else {
		_, _ = fmt.Fprintf(outW, "[andon-pr] Closeout complete: PR #%d -> %s, Issue #%d closed.\n",
			prData.Number, cfg.PR.TargetBranch, issInfo.Number)
	}
	if !labelPlan.IsNoop() {
		_, _ = fmt.Fprintf(outW, "[andon-pr] Updated Issue #%d labels (%s + %s)\n", issInfo.Number, labelPlan.Task, labelPlan.Status)
	}
	if removedLocal {
		_, _ = fmt.Fprintf(outW, "[andon-pr] Deleted local branch: %s\n", prData.HeadRefName)
	}
	return nil
}

// MergePROptions configures `andon pr merge`.
type MergePROptions struct {
	PRRef     string
	UseMerge  bool
	UseSquash bool
	DryRun    bool
	JSONOut   bool
	Stdout    io.Writer
	Stderr    io.Writer
}

// MergePR merges an exempt or non-target-branch PR while blocking task PRs from bypassing `andon pr close`.
func MergePR(ctx context.Context, opts MergePROptions) error {
	if opts.UseMerge && opts.UseSquash {
		return fmt.Errorf("[andon-pr] --merge and --squash cannot be specified together")
	}
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	prNum, err := shared.ParsePositiveInt(opts.PRRef, "pr#")
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}

	type prInfo struct {
		Number            int       `json:"number"`
		URL               string    `json:"url"`
		Body              string    `json:"body"`
		State             string    `json:"state"`
		IsDraft           bool      `json:"isDraft"`
		IsCrossRepository bool      `json:"isCrossRepository"`
		BaseRefName       string    `json:"baseRefName"`
		HeadRefName       string    `json:"headRefName"`
		Labels            []ghLabel `json:"labels"`
	}
	prData, err := shared.RunJSON[prInfo](ctx, cfg.RepoRoot, "gh",
		"pr", "view", strconv.Itoa(prNum), "--json", "number,url,body,state,isDraft,isCrossRepository,baseRefName,headRefName,labels")
	if err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}
	if prData.IsDraft {
		return fmt.Errorf("[andon-pr] PR #%d is a Draft; cannot merge", prData.Number)
	}
	if prData.State != "OPEN" {
		return fmt.Errorf("[andon-pr] PR #%d state is %q; nothing to merge", prData.Number, prData.State)
	}

	// Guard 1: If the PR links an Issue, forbid bypassing `andon pr close` gates via `merge`.
	if fields, err := shared.ValidateYAMLContract(prData.Body, []string{"issue"}, "PR"); err == nil {
		if linked, ok := shared.ExtractLinkedIssueNumber(fields); ok {
			return fmt.Errorf("[andon-pr] PR #%d is linked to Issue #%d; cannot bypass review and closeout gates via merge (use `andon pr close %d %d`)",
				prData.Number, linked, linked, prData.Number)
		}
	}

	// Guard 2: Any PR targeting the controlled targetBranch without an exempt label must go through `andon pr close`.
	if !cfg.IsPRExempt(extractLabelNames(prData.Labels), prData.BaseRefName) {
		return fmt.Errorf("[andon-pr] PR #%d targets controlled branch %q without an exempt label (%s); cannot bypass review/contract gates via merge (use `andon pr close <issue#> %d`)",
			prData.Number, prData.BaseRefName, strings.Join(cfg.PR.ExemptLabels, ", "), prData.Number)
	}

	strategyFlag := "--squash"
	if opts.UseMerge {
		strategyFlag = "--merge"
	}
	mergeArgs := []string{"pr", "merge", strconv.Itoa(prData.Number), strategyFlag}
	canDeleteHeadBranch := !prData.IsCrossRepository && !cfg.IsProtectedBranch(prData.HeadRefName)
	commands := [][]string{append([]string{"gh"}, mergeArgs...)}
	if canDeleteHeadBranch {
		commands = append(commands, []string{"git", "push", "origin", "--delete", prData.HeadRefName})
		if shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
			commands = append(commands, []string{"git", "branch", "-D", prData.HeadRefName})
		}
	}
	outW, errW := resolveWriters(opts.Stdout, opts.Stderr)
	if opts.DryRun {
		return shared.WriteJSON(outW, map[string]any{
			"dryRun":   true,
			"action":   "merge",
			"pr":       prData.Number,
			"url":      prData.URL,
			"commands": commands,
		})
	}

	if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", mergeArgs...); err != nil {
		return fmt.Errorf("[andon-pr] %w", err)
	}
	var warnings []string
	if canDeleteHeadBranch {
		if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "push", "origin", "--delete", prData.HeadRefName); err != nil && !remoteRefNotExistRe.MatchString(err.Error()) {
			warnings = append(warnings, fmt.Sprintf("failed to delete remote branch %s (please verify manually): %v", prData.HeadRefName, err))
		}
		if shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
			if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "branch", "-D", prData.HeadRefName); err != nil {
				warnings = append(warnings, fmt.Sprintf("failed to delete local branch %s: %v", prData.HeadRefName, err))
			}
		}
	}
	for _, w := range warnings {
		_, _ = fmt.Fprintf(errW, "[andon-pr][warn] %s\n", w)
	}
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"action":   "merge",
			"pr":       prData.Number,
			"url":      prData.URL,
			"base":     prData.BaseRefName,
			"head":     prData.HeadRefName,
			"strategy": strings.TrimPrefix(strategyFlag, "--"),
			"warnings": warnings,
		})
	}
	_, _ = fmt.Fprintf(outW, "[andon-pr] Merged non-task PR #%d (%s -> %s)\n", prData.Number, prData.HeadRefName, prData.BaseRefName)
	return nil
}

// FetchPRDetails fetches a single GitHub Pull Request including reviews, comments, and CI check status.
func FetchPRDetails(ctx context.Context, cfg *shared.Config, prNum int) (PRSummary, error) {
	if cfg == nil {
		return PRSummary{}, fmt.Errorf("config cannot be nil")
	}
	if prNum <= 0 {
		return PRSummary{}, fmt.Errorf("PR number must be positive, got %d", prNum)
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $number: Int!) {
			repository(owner: $owner, name: $name) {
				pullRequest(number: $number) {
					number
					title
					body
					url
					state
					isDraft
					isCrossRepository
					baseRefName
					headRefName
					headRefOid
					reviewDecision
					mergeable
					mergeStateStatus
					labels(first: 100) {
						nodes {
							name
						}
					}
					reviews(last: 100) {
						nodes {
							state
							body
							submittedAt
							createdAt
							commit {
								oid
							}
						}
					}
					comments(last: 100) {
						nodes {
							body
							createdAt
						}
					}
					statusCheckRollup {
						contexts(first: 100) {
							nodes {
								__typename
								... on CheckRun {
									name
									status
									conclusion
								}
								... on StatusContext {
									context
									state
								}
							}
						}
					}
				}
			}
		}`
		var data struct {
			Repository *struct {
				PullRequest *graphQLPRNode `json:"pullRequest"`
			} `json:"repository"`
		}
		err := target.doGraphQL(ctx, query, map[string]any{
			"owner":  target.owner,
			"name":   target.repo,
			"number": prNum,
		}, &data, true)
		if err != nil {
			return PRSummary{}, err
		}
		if data.Repository == nil {
			return PRSummary{}, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
		}
		if data.Repository.PullRequest == nil {
			return PRSummary{}, fmt.Errorf("GitHub pull request #%d not found", prNum)
		}
		items := toPRSummaries([]graphQLPRNode{*data.Repository.PullRequest})
		return items[0], nil
	}
	return shared.RunJSON[PRSummary](ctx, cfg.RepoRoot, "gh",
		"pr", "view", strconv.Itoa(prNum), "--json",
		"number,title,body,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,reviewDecision,mergeable,mergeStateStatus,labels,reviews,comments,statusCheckRollup")
}

// FetchPRChangedFiles returns the list of repository-relative file paths modified by a Pull Request.
func FetchPRChangedFiles(ctx context.Context, cfg *shared.Config, prNum int) ([]string, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	if prNum <= 0 {
		return nil, fmt.Errorf("PR number must be positive, got %d", prNum)
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $number: Int!, $after: String) {
			repository(owner: $owner, name: $name) {
				pullRequest(number: $number) {
					files(first: 100, after: $after) {
						nodes {
							path
						}
						pageInfo {
							hasNextPage
							endCursor
						}
					}
				}
			}
		}`
		var (
			files []string
			after any
		)
		for {
			var data struct {
				Repository *struct {
					PullRequest *struct {
						Files struct {
							Nodes []struct {
								Path string `json:"path"`
							} `json:"nodes"`
							PageInfo struct {
								HasNextPage bool   `json:"hasNextPage"`
								EndCursor   string `json:"endCursor"`
							} `json:"pageInfo"`
						} `json:"files"`
					} `json:"pullRequest"`
				} `json:"repository"`
			}
			err := target.doGraphQL(ctx, query, map[string]any{
				"owner":  target.owner,
				"name":   target.repo,
				"number": prNum,
				"after":  after,
			}, &data, true)
			if err != nil {
				return nil, err
			}
			if data.Repository == nil {
				return nil, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
			}
			if data.Repository.PullRequest == nil {
				return nil, fmt.Errorf("GitHub pull request #%d not found", prNum)
			}
			for _, node := range data.Repository.PullRequest.Files.Nodes {
				if p := strings.TrimSpace(node.Path); p != "" {
					files = append(files, p)
				}
			}
			if !data.Repository.PullRequest.Files.PageInfo.HasNextPage || data.Repository.PullRequest.Files.PageInfo.EndCursor == "" {
				break
			}
			after = data.Repository.PullRequest.Files.PageInfo.EndCursor
		}
		if files == nil {
			files = []string{}
		}
		return files, nil
	}

	view, err := shared.RunJSON[struct {
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
	}](ctx, cfg.RepoRoot, "gh", "pr", "view", strconv.Itoa(prNum), "--json", "files")
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(view.Files))
	for _, f := range view.Files {
		if p := strings.TrimSpace(f.Path); p != "" {
			files = append(files, p)
		}
	}
	return files, nil
}
