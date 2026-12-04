package pr

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/issue"
	"github.com/AwayerCode/Andon/internal/shared"
)

var remoteRefNotExistRe = regexp.MustCompile(`(?i)remote ref does not exist`)

type ghLabel struct {
	Name string `json:"name"`
}

func extractLabelNames(labels []ghLabel) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		out = append(out, l.Name)
	}
	return out
}

func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pr",
		Short: "Create PRs, verify review/CI gates, and run merge closeout",
	}
	cmd.AddCommand(newCreateCmd(), newCloseCmd(), newMergeCmd())
	return cmd
}

func newCreateCmd() *cobra.Command {
	var (
		title    string
		bodyFile string
		base     string
		labels   []string
		draft    bool
		dryRun   bool
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate PR YAML contract and open a PR against the target branch",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			title = strings.TrimSpace(title)
			if title == "" {
				return fmt.Errorf("[andon-pr] --title cannot be empty")
			}
			if strings.TrimSpace(bodyFile) == "" {
				return fmt.Errorf("[andon-pr] missing required flag --body-file <path>")
			}
			base = strings.TrimSpace(base)
			if base == "" {
				base = cfg.PR.TargetBranch
			}

			bodyPath := shared.ResolveBodyFilePath(cfg.RepoRoot, bodyFile)
			bodyBytes, err := os.ReadFile(bodyPath)
			if err != nil {
				return fmt.Errorf("[andon-pr] file specified by --body-file not found: %s", bodyPath)
			}

			normalizedLabels := shared.SplitLabels(labels)
			exempt := cfg.IsPRExempt(normalizedLabels, base)
			var linkedIssue any
			if !exempt {
				fields, err := shared.ValidateYAMLContract(string(bodyBytes), cfg.PR.RequiredKeys, "PR")
				if err != nil {
					return fmt.Errorf("[andon-pr] %w", err)
				}
				num, ok := shared.ExtractLinkedIssueNumber(fields)
				if !ok {
					return fmt.Errorf("[andon-pr] PR top YAML issue field must be a valid Issue number (e.g. \"#123\"), got: %v", fields["issue"])
				}
				linkedIssue = num
			}

			prArgs := []string{"pr", "create", "--base", base, "--title", title, "--body-file", bodyPath}
			for _, l := range normalizedLabels {
				prArgs = append(prArgs, "--label", l)
			}
			if draft {
				prArgs = append(prArgs, "--draft")
			}

			cwd, _ := os.Getwd()
			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun":      true,
					"action":      "create",
					"exempt":      exempt,
					"linkedIssue": linkedIssue,
					"base":        base,
					"cwd":         cwd,
					"commands":    [][]string{append([]string{"gh"}, prArgs...)},
				})
			}

			// Run `gh pr create` in the caller's working directory (e.g. an implementation worktree) so it targets the active branch.
			out, _, err := shared.RunCommand(cmd.Context(), cwd, "gh", prArgs...)
			if err != nil {
				return fmt.Errorf("[andon-pr] %w", err)
			}
			fmt.Println(out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&title, "title", "t", "", "PR title")
	cmd.Flags().StringVarP(&bodyFile, "body-file", "F", "", "Path to PR body markdown file")
	cmd.Flags().StringVarP(&base, "base", "B", "", "Base branch (defaults to andon.yaml.pr.targetBranch)")
	cmd.Flags().StringArrayVarP(&labels, "label", "l", nil, "PR labels")
	cmd.Flags().BoolVarP(&draft, "draft", "d", false, "Create PR as a draft")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newCloseCmd() *cobra.Command {
	var (
		force  bool
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "close <issue#> <pr#>",
		Short: "Verify review and CI gates, merge PR, close Issue, mark Done, and clean branch",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-pr] %w", err)
			}
			prNum, err := shared.ParsePositiveInt(args[1], "pr#")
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
				ReviewDecision    string              `json:"reviewDecision"`
				Reviews           []ReviewRecord      `json:"reviews"`
				Comments          []ReviewRecord      `json:"comments"`
				StatusCheckRollup []StatusCheckRecord `json:"statusCheckRollup"`
			}

			hasBoard := cfg.HasBoard()
			ctx := cmd.Context()
			var (
				issInfo issueInfo
				prData  prInfo
				meta    *issue.ProjectMeta
				issErr  error
				prErr   error
				metaErr error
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
					"number,url,body,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,reviewDecision,reviews,comments,statusCheckRollup")
			}()
			if hasBoard {
				fetchWg.Add(1)
				go func() {
					defer fetchWg.Done()
					meta, metaErr = issue.LoadProjectMeta(ctx, cfg)
				}()
			}
			fetchWg.Wait()

			if issErr != nil {
				return fmt.Errorf("[andon-pr] %w", issErr)
			}
			if prErr != nil {
				return fmt.Errorf("[andon-pr] %w", prErr)
			}
			issueExempt := cfg.IsIssueExempt(extractLabelNames(issInfo.Labels))
			syncBoard := hasBoard && !issueExempt
			if syncBoard && metaErr != nil {
				return fmt.Errorf("[andon-pr] %w", metaErr)
			}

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

			if prData.State == "OPEN" && !force {
				approved, reason := EvaluateReviewApproval(prData.HeadRefOID, prData.ReviewDecision, prData.Reviews, prData.Comments)
				if !approved {
					return fmt.Errorf("[andon-pr] PR #%d review gate failed: %s", prData.Number, reason)
				}
				ci := EvaluateCIChecks(prData.StatusCheckRollup)
				if !ci.OK {
					return fmt.Errorf("[andon-pr] PR #%d CI gate failed: %s", prData.Number, ci.Reason)
				}
			}

			var doneName string
			var doneOptionID string
			if syncBoard {
				doneName = cfg.Board.Statuses["done"]
				var ok bool
				doneOptionID, ok = meta.StatusOptions[doneName]
				if !ok {
					return fmt.Errorf("[andon-pr] Project #%d is missing status option %q", cfg.Board.ProjectNumber, doneName)
				}
			}

			canDeleteHeadBranch := !prData.IsCrossRepository && !shared.IsProtectedBranch(prData.HeadRefName, cfg.PR.TargetBranch)

			var planned [][]string
			if prData.State == "OPEN" {
				planned = append(planned, []string{"gh", "pr", "merge", strconv.Itoa(prData.Number), "--squash"})
			}
			if issInfo.State != "CLOSED" {
				planned = append(planned, []string{"gh", "issue", "close", strconv.Itoa(issInfo.Number), "--comment", fmt.Sprintf("Merged via PR #%d", prData.Number)})
			}
			if syncBoard {
				planned = append(planned,
					[]string{"gh", "project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber), "--owner", cfg.Board.Owner, "--url", issInfo.URL, "--format", "json"},
					[]string{"gh", "project", "item-edit", "--project-id", meta.ProjectID, "--id", "<item-id>", "--field-id", meta.StatusFieldID, "--single-select-option-id", doneOptionID},
				)
			}
			if canDeleteHeadBranch {
				planned = append(planned, []string{"git", "push", "origin", "--delete", prData.HeadRefName})
			}
			if canDeleteHeadBranch && shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
				planned = append(planned, []string{"git", "branch", "-D", prData.HeadRefName})
			}

			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun":   true,
					"action":   "close",
					"issue":    issInfo.Number,
					"pr":       prData.Number,
					"exempt":   issueExempt,
					"commands": planned,
				})
			}

			// 1. Merge PR without --delete-branch so an active worktree checkout does not cause a non-zero exit.
			if prData.State == "OPEN" {
				if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", "pr", "merge", strconv.Itoa(prData.Number), "--squash"); err != nil {
					return fmt.Errorf("[andon-pr] %w", err)
				}
			}

			// 2. Run Issue close, board Done sync, and remote branch cleanup in parallel.
			var (
				closeErr  error
				boardErr  error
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
			if syncBoard {
				postWg.Add(1)
				go func() {
					defer postWg.Done()
					boardErr = issue.AddAndSetStatus(ctx, cfg, issInfo.URL, "done", meta)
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
			if boardErr != nil {
				return fmt.Errorf("[andon-pr] %w", boardErr)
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

			if !hasBoard {
				if issueExempt {
					fmt.Printf("[andon-pr] Closeout complete: PR #%d -> %s, exempt Issue #%d closed (no board configured; skipped sync).\n",
						prData.Number, cfg.PR.TargetBranch, issInfo.Number)
				} else {
					fmt.Printf("[andon-pr] Closeout complete: PR #%d -> %s, Issue #%d closed (no board configured; skipped sync).\n",
						prData.Number, cfg.PR.TargetBranch, issInfo.Number)
				}
			} else if issueExempt {
				fmt.Printf("[andon-pr] Closeout complete: PR #%d -> %s, exempt Issue #%d closed (excluded from Project #%d).\n",
					prData.Number, cfg.PR.TargetBranch, issInfo.Number, cfg.Board.ProjectNumber)
			} else {
				fmt.Printf("[andon-pr] Closeout complete: PR #%d -> %s, Issue #%d closed and Project #%d updated to %s.\n",
					prData.Number, cfg.PR.TargetBranch, issInfo.Number, cfg.Board.ProjectNumber, doneName)
			}
			if removedLocal {
				fmt.Printf("[andon-pr] Deleted local branch: %s\n", prData.HeadRefName)
			}
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "[andon-pr][warn] %s\n", w)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "Bypass review and CI gates to force closeout")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newMergeCmd() *cobra.Command {
	var (
		useMerge  bool
		useSquash bool
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "merge <pr#>",
		Short: "Merge an exempt or non-target-branch PR (blocks task PRs from bypassing close)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if useMerge && useSquash {
				return fmt.Errorf("[andon-pr] --merge and --squash cannot be specified together")
			}
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			prNum, err := shared.ParsePositiveInt(args[0], "pr#")
			if err != nil {
				return fmt.Errorf("[andon-pr] %w", err)
			}

			type prInfo struct {
				Number            int       `json:"number"`
				Body              string    `json:"body"`
				State             string    `json:"state"`
				IsDraft           bool      `json:"isDraft"`
				IsCrossRepository bool      `json:"isCrossRepository"`
				BaseRefName       string    `json:"baseRefName"`
				HeadRefName       string    `json:"headRefName"`
				Labels            []ghLabel `json:"labels"`
			}
			ctx := cmd.Context()
			prData, err := shared.RunJSON[prInfo](ctx, cfg.RepoRoot, "gh",
				"pr", "view", strconv.Itoa(prNum), "--json", "number,body,state,isDraft,isCrossRepository,baseRefName,headRefName,labels")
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
			if useMerge {
				strategyFlag = "--merge"
			}
			mergeArgs := []string{"pr", "merge", strconv.Itoa(prData.Number), strategyFlag}
			canDeleteHeadBranch := !prData.IsCrossRepository && !shared.IsProtectedBranch(prData.HeadRefName, cfg.PR.TargetBranch)
			commands := [][]string{append([]string{"gh"}, mergeArgs...)}
			if canDeleteHeadBranch {
				commands = append(commands, []string{"git", "push", "origin", "--delete", prData.HeadRefName})
				if shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
					commands = append(commands, []string{"git", "branch", "-D", prData.HeadRefName})
				}
			}
			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun":   true,
					"action":   "merge",
					"pr":       prData.Number,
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
			fmt.Printf("[andon-pr] Merged non-task PR #%d (%s -> %s)\n", prData.Number, prData.HeadRefName, prData.BaseRefName)
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "[andon-pr][warn] %s\n", w)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&useMerge, "merge", false, "Use merge commit strategy")
	cmd.Flags().BoolVar(&useSquash, "squash", false, "Use squash strategy (default)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}
