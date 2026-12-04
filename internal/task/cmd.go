package task

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/issue"
	"github.com/AwayerCode/Andon/internal/pr"
	"github.com/AwayerCode/Andon/internal/shared"
)

func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Generate headless task context packets (implement / review) to inject directly as a sub-agent's first prompt",
	}
	cmd.AddCommand(newImplementCmd(), newReviewCmd())
	return cmd
}

func writePromptFile(outPath, prompt string) error {
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create output directory %s: %w", dir, err)
		}
	}
	if err := os.WriteFile(outPath, []byte(prompt), 0o644); err != nil {
		return fmt.Errorf("failed to write task packet file %s: %w", outPath, err)
	}
	return nil
}

func newImplementCmd() *cobra.Command {
	var (
		outPath string
		jsonOut bool
		dryRun  bool
	)
	cmd := &cobra.Command{
		Use:   "implement <issue#>",
		Short: "Validate Issue contract, sync board to In Progress, and generate an implementation packet (inject verbatim as the sub-agent's first prompt)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-task] %w", err)
			}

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
			ctx := cmd.Context()
			var (
				iss     issueData
				issErr  error
				meta    *issue.ProjectMeta
				metaErr error
				wg      sync.WaitGroup
			)
			wg.Add(1)
			go func() {
				defer wg.Done()
				iss, issErr = shared.RunJSON[issueData](ctx, cfg.RepoRoot, "gh",
					"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state,labels")
			}()
			if !dryRun && hasBoard {
				wg.Add(1)
				go func() {
					defer wg.Done()
					meta, metaErr = issue.LoadProjectMeta(ctx, cfg)
				}()
			}
			wg.Wait()
			if issErr != nil {
				return fmt.Errorf("[andon-task] %w", issErr)
			}
			if strings.ToUpper(strings.TrimSpace(iss.State)) != "OPEN" {
				return fmt.Errorf("[andon-task] Issue #%d state is %q; only OPEN issues can generate task packets", iss.Number, iss.State)
			}

			labels := make([]string, 0, len(iss.Labels))
			for _, l := range iss.Labels {
				labels = append(labels, l.Name)
			}
			exempt := cfg.IsIssueExempt(labels)
			if !exempt {
				if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
					return fmt.Errorf("[andon-task] Issue #%d: %w", iss.Number, err)
				}
			}

			skillContent, err := shared.ReadRoleSkill(cfg.RepoRoot, "implement")
			if err != nil {
				return fmt.Errorf("[andon-task] %w", err)
			}

			prompt := strings.Join([]string{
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
			}, "\n")

			outPath = strings.TrimSpace(outPath)
			if dryRun {
				payload := map[string]any{
					"dryRun":            true,
					"issue":             iss.Number,
					"title":             iss.Title,
					"url":               iss.URL,
					"exempt":            exempt,
					"statusSyncPlanned": hasBoard && !exempt,
					"promptBytes":       len(prompt),
					"prompt":            prompt,
				}
				if outPath != "" {
					payload["outPath"] = outPath
				}
				return shared.PrintJSON(payload)
			}

			statusSynced := false
			if hasBoard && !exempt {
				if metaErr != nil {
					fmt.Fprintf(os.Stderr, "[andon-task][warn] failed to fetch board metadata (continuing to generate task packet): %v\n", metaErr)
				} else if err := issue.AddAndSetStatus(ctx, cfg, iss.URL, "in-progress", meta); err != nil {
					fmt.Fprintf(os.Stderr, "[andon-task][warn] failed to set Issue #%d to In Progress (continuing to generate task packet): %v\n", iss.Number, err)
				} else {
					statusSynced = true
					fmt.Fprintf(os.Stderr, "[andon-issue] Synced Issue #%d to Project #%d (%s)\n", iss.Number, cfg.Board.ProjectNumber, cfg.Board.Statuses["in-progress"])
				}
			}

			if outPath != "" {
				if err := writePromptFile(outPath, prompt); err != nil {
					return fmt.Errorf("[andon-task] %w", err)
				}
			}

			if jsonOut {
				payload := map[string]any{
					"issue":        iss.Number,
					"title":        iss.Title,
					"url":          iss.URL,
					"exempt":       exempt,
					"statusSynced": statusSynced,
					"promptBytes":  len(prompt),
				}
				if outPath != "" {
					payload["outPath"] = outPath
				} else {
					payload["prompt"] = prompt
				}
				return shared.PrintJSON(payload)
			}

			if outPath != "" {
				fmt.Fprintf(os.Stderr, "[andon-task] Wrote implementation task packet for Issue #%d to %s (%d bytes)\n", iss.Number, outPath, len(prompt))
				return nil
			}

			fmt.Print(prompt)
			return nil
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and preview task packet without syncing board or writing --out")
	return cmd
}

func newReviewCmd() *cobra.Command {
	var (
		explicitSince string
		workspaceMode string
		outPath       string
		jsonOut       bool
		dryRun        bool
	)
	cmd := &cobra.Command{
		Use:   "review <issue#> <pr#>",
		Short: "Validate Issue/PR contracts and guard against redundant re-reviews, generating a full or incremental review packet (inject verbatim as the sub-agent's first prompt)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-task] %w", err)
			}
			prNum, err := shared.ParsePositiveInt(args[1], "pr#")
			if err != nil {
				return fmt.Errorf("[andon-task] %w", err)
			}
			if cmd.Flags().Changed("since") {
				explicitSince, err = shared.ParseCommitSHA(explicitSince)
				if err != nil {
					return fmt.Errorf("[andon-task] %w", err)
				}
			}

			workspaceMode = strings.ToLower(strings.TrimSpace(workspaceMode))
			if workspaceMode == "" {
				workspaceMode = "readonly"
			}
			if workspaceMode != "readonly" && workspaceMode != "isolated" {
				return fmt.Errorf("[andon-task] --workspace supports only readonly | isolated, got: %q", workspaceMode)
			}

			type issueData struct {
				Number int    `json:"number"`
				Title  string `json:"title"`
				Body   string `json:"body"`
				URL    string `json:"url"`
				State  string `json:"state"`
			}
			type prData struct {
				Number            int                    `json:"number"`
				Title             string                 `json:"title"`
				Body              string                 `json:"body"`
				URL               string                 `json:"url"`
				State             string                 `json:"state"`
				IsDraft           bool                   `json:"isDraft"`
				HeadRefName       string                 `json:"headRefName"`
				HeadRefOID        string                 `json:"headRefOid"`
				BaseRefName       string                 `json:"baseRefName"`
				Reviews           []pr.ReviewRecord      `json:"reviews"`
				Comments          []pr.ReviewRecord      `json:"comments"`
				StatusCheckRollup []pr.StatusCheckRecord `json:"statusCheckRollup"`
			}

			ctx := cmd.Context()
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

			if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
				return fmt.Errorf("[andon-task] %w", err)
			}
			prFields, err := shared.ValidateYAMLContract(prInfo.Body, cfg.PR.RequiredKeys, "PR")
			if err != nil {
				return fmt.Errorf("[andon-task] %w", err)
			}
			linked, ok := shared.ExtractLinkedIssueNumber(prFields)
			if !ok || linked != iss.Number {
				return fmt.Errorf("[andon-task] PR #%d top YAML issue field (%v) does not match argument Issue #%d", prInfo.Number, prFields["issue"], iss.Number)
			}

			timeline := pr.BuildReviewTimeline(prInfo.Reviews, prInfo.Comments)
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

			ciSummary := pr.FormatCIChecksSummary(prInfo.StatusCheckRollup)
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

			outPath = strings.TrimSpace(outPath)
			if dryRun {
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
				return shared.PrintJSON(payload)
			}

			if outPath != "" {
				if err := writePromptFile(outPath, prompt); err != nil {
					return fmt.Errorf("[andon-task] %w", err)
				}
			}

			if jsonOut {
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
				return shared.PrintJSON(payload)
			}

			if outPath != "" {
				fmt.Fprintf(os.Stderr, "[andon-task] Wrote review task packet for PR #%d (Issue #%d) to %s (%d bytes)\n", prInfo.Number, iss.Number, outPath, len(prompt))
				return nil
			}

			fmt.Print(prompt)
			return nil
		},
	}
	cmd.Flags().StringVar(&explicitSince, "since", "", "Explicit starting commit SHA for incremental re-review (7-40 hex chars)")
	cmd.Flags().StringVar(&workspaceMode, "workspace", "readonly", "Review workspace mode: readonly (default) | isolated")
	cmd.Flags().StringVar(&outPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and preview task packet without writing --out")
	return cmd
}
