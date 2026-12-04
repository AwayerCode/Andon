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
		Short: "提交 PR、校验验收与 CI 门禁并执行合并收口",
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
		Short: "校验 PR YAML 契约并向目标分支提交 PR",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			title = strings.TrimSpace(title)
			if title == "" {
				return fmt.Errorf("[andon-pr] 参数 --title 不能为空")
			}
			if strings.TrimSpace(bodyFile) == "" {
				return fmt.Errorf("[andon-pr] 缺少参数 --body-file <path>")
			}
			base = strings.TrimSpace(base)
			if base == "" {
				base = cfg.PR.TargetBranch
			}

			bodyPath := shared.ResolveBodyFilePath(cfg.RepoRoot, bodyFile)
			bodyBytes, err := os.ReadFile(bodyPath)
			if err != nil {
				return fmt.Errorf("[andon-pr] 找不到 --body-file 指定的文件: %s", bodyPath)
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
					return fmt.Errorf("[andon-pr] PR 顶部 YAML 的 issue 字段必须是合法 Issue 编号（如 \"#123\"），收到: %v", fields["issue"])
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

			// 在调用方当前工作目录（例如开发子 worktree）执行 gh pr create，确保基于当前分支提交 PR
			out, _, err := shared.RunCommand(cmd.Context(), cwd, "gh", prArgs...)
			if err != nil {
				return fmt.Errorf("[andon-pr] %w", err)
			}
			fmt.Println(out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&title, "title", "t", "", "PR 标题")
	cmd.Flags().StringVarP(&bodyFile, "body-file", "F", "", "PR 正文文件路径")
	cmd.Flags().StringVarP(&base, "base", "B", "", "目标分支（默认取 andon.yaml.pr.targetBranch）")
	cmd.Flags().StringArrayVarP(&labels, "label", "l", nil, "PR 标签")
	cmd.Flags().BoolVarP(&draft, "draft", "d", false, "以 Draft 模式创建 PR")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览将执行的命令")
	return cmd
}

func newCloseCmd() *cobra.Command {
	var (
		force  bool
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "close <issue#> <pr#>",
		Short: "校验验收与 CI 门禁，合并 PR、关单、置 Done 并清理分支",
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
				return fmt.Errorf("[andon-pr] PR #%d 目标分支为 %q，不是配置分支 %q", prData.Number, prData.BaseRefName, cfg.PR.TargetBranch)
			}
			if prData.IsDraft {
				return fmt.Errorf("[andon-pr] PR #%d 仍处于 Draft 状态，禁止合并收口", prData.Number)
			}
			if prData.State != "OPEN" && prData.State != "MERGED" {
				return fmt.Errorf("[andon-pr] PR #%d 状态为 %q，无法收口", prData.Number, prData.State)
			}

			fields, err := shared.ValidateYAMLContract(prData.Body, cfg.PR.RequiredKeys, "PR")
			if err != nil {
				return fmt.Errorf("[andon-pr] %w", err)
			}
			linked, ok := shared.ExtractLinkedIssueNumber(fields)
			if !ok || linked != issInfo.Number {
				return fmt.Errorf("[andon-pr] PR #%d 顶部 YAML 的 issue 字段 (%v) 与参数 Issue #%d 不一致", prData.Number, fields["issue"], issInfo.Number)
			}

			if prData.State == "OPEN" && !force {
				approved, reason := EvaluateReviewApproval(prData.HeadRefOID, prData.ReviewDecision, prData.Reviews, prData.Comments)
				if !approved {
					return fmt.Errorf("[andon-pr] PR #%d 验收门禁未通过: %s", prData.Number, reason)
				}
				ci := EvaluateCIChecks(prData.StatusCheckRollup)
				if !ci.OK {
					return fmt.Errorf("[andon-pr] PR #%d CI 门禁未通过: %s", prData.Number, ci.Reason)
				}
			}

			var doneName string
			var doneOptionID string
			if syncBoard {
				doneName = cfg.Board.Statuses["done"]
				var ok bool
				doneOptionID, ok = meta.StatusOptions[doneName]
				if !ok {
					return fmt.Errorf("[andon-pr] Project #%d 缺少 %q 状态选项", cfg.Board.ProjectNumber, doneName)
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

			// 1. 合并 PR（不带 --delete-branch，避免 worktree 占用导致非零退出）
			if prData.State == "OPEN" {
				if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", "pr", "merge", strconv.Itoa(prData.Number), "--squash"); err != nil {
					return fmt.Errorf("[andon-pr] %w", err)
				}
			}

			// 2. 并行执行关单、看板置 Done、远端分支清理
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
				warnings = append(warnings, fmt.Sprintf("远端分支 %s 删除失败（请手动确认）: %v", prData.HeadRefName, remoteErr))
			}

			removedLocal := false
			if canDeleteHeadBranch && shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
				if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "branch", "-D", prData.HeadRefName); err == nil {
					removedLocal = true
				} else {
					warnings = append(warnings, fmt.Sprintf("本地分支 %s 暂未删除（可能仍被 worktree 占用，请清理 worktree 后删除）", prData.HeadRefName))
				}
			}

			if !hasBoard {
				if issueExempt {
					fmt.Printf("[andon-pr] 收口完成: PR #%d -> %s, 豁免 Issue #%d 已关闭（未配置看板，已跳过同步）。\n",
						prData.Number, cfg.PR.TargetBranch, issInfo.Number)
				} else {
					fmt.Printf("[andon-pr] 收口完成: PR #%d -> %s, Issue #%d 已关闭（未配置看板，已跳过同步）。\n",
						prData.Number, cfg.PR.TargetBranch, issInfo.Number)
				}
			} else if issueExempt {
				fmt.Printf("[andon-pr] 收口完成: PR #%d -> %s, 豁免 Issue #%d 已关闭（不纳入 Project #%d）。\n",
					prData.Number, cfg.PR.TargetBranch, issInfo.Number, cfg.Board.ProjectNumber)
			} else {
				fmt.Printf("[andon-pr] 收口完成: PR #%d -> %s, Issue #%d 已关闭并置 Project #%d 为 %s。\n",
					prData.Number, cfg.PR.TargetBranch, issInfo.Number, cfg.Board.ProjectNumber, doneName)
			}
			if removedLocal {
				fmt.Printf("[andon-pr] 已清理本地分支: %s\n", prData.HeadRefName)
			}
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "[andon-pr][warn] %s\n", w)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "跳过验收与 CI 门禁强制收口")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览将执行的命令")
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
		Short: "合并豁免或非目标分支的常规 PR（自动拦截任务 PR 防绕过 close）",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if useMerge && useSquash {
				return fmt.Errorf("[andon-pr] --merge 与 --squash 不能同时指定")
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
				return fmt.Errorf("[andon-pr] PR #%d 处于 Draft 状态，禁止合并", prData.Number)
			}
			if prData.State != "OPEN" {
				return fmt.Errorf("[andon-pr] PR #%d 状态为 %q，无需合并", prData.Number, prData.State)
			}

			// 封堵后门 1：若 PR 关联了 Issue，禁止走 merge 绕过 close 门禁
			if fields, err := shared.ValidateYAMLContract(prData.Body, []string{"issue"}, "PR"); err == nil {
				if linked, ok := shared.ExtractLinkedIssueNumber(fields); ok {
					return fmt.Errorf("[andon-pr] PR #%d 关联了 Issue #%d，禁止通过 merge 绕过验收与关单门禁；请使用 andon pr close %d %d",
						prData.Number, linked, linked, prData.Number)
				}
			}

			// 封堵后门 2：指向开发目标分支（如 dev）且未带豁免标签的 PR，一律禁止绕过 close 门禁
			if !cfg.IsPRExempt(extractLabelNames(prData.Labels), prData.BaseRefName) {
				return fmt.Errorf("[andon-pr] PR #%d 指向受控分支 %q 且未带豁免标签（%s），禁止通过 merge 绕过验收与契约门禁；任务 PR 请使用 andon pr close <issue#> %d",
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
					warnings = append(warnings, fmt.Sprintf("远端分支 %s 删除失败（请手动确认）: %v", prData.HeadRefName, err))
				}
				if shared.LocalBranchExists(ctx, cfg.RepoRoot, prData.HeadRefName, cfg.PR.TargetBranch) {
					if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "branch", "-D", prData.HeadRefName); err != nil {
						warnings = append(warnings, fmt.Sprintf("本地分支 %s 删除失败: %v", prData.HeadRefName, err))
					}
				}
			}
			fmt.Printf("[andon-pr] 已完成非任务 PR #%d 合并 (%s -> %s)\n", prData.Number, prData.HeadRefName, prData.BaseRefName)
			for _, w := range warnings {
				fmt.Fprintf(os.Stderr, "[andon-pr][warn] %s\n", w)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&useMerge, "merge", false, "使用 merge commit 策略")
	cmd.Flags().BoolVar(&useSquash, "squash", false, "使用 squash 策略（默认）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览将执行的命令")
	return cmd
}
