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
		Short: "生成标准无头任务上下文包（implement / review），供任意宿主直接作为首条 Prompt 注入子 Agent",
	}
	cmd.AddCommand(newImplementCmd(), newReviewCmd())
	return cmd
}

func writePromptFile(outPath, prompt string) error {
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建输出目录 %s 失败: %w", dir, err)
		}
	}
	if err := os.WriteFile(outPath, []byte(prompt), 0o644); err != nil {
		return fmt.Errorf("写入任务包文件 %s 失败: %w", outPath, err)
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
		Short: "校验 Issue 契约、同步看板 In Progress 并生成开发任务包（调用子 Agent 时请将原文直接作为首条 Prompt 注入）",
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
				return fmt.Errorf("[andon-task] Issue #%d 状态为 %q，仅允许生成 OPEN 状态的任务单", iss.Number, iss.State)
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
				"- 执行任何操作前，请阅读仓库根目录 `AGENTS.md` 并严格按下方内联的权威 Issue 正文实施（仅在收到协调者更新通知时再执行 `gh issue view` 刷新，开局无需重复拉取）。",
				"- 若当前处于新建的独立 git worktree 且尚未准备依赖目录，请先运行 `andon worktree setup` 加速依赖初始化。",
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
					fmt.Fprintf(os.Stderr, "[andon-task][warn] 看板元数据拉取失败（继续生成任务包）: %v\n", metaErr)
				} else if err := issue.AddAndSetStatus(ctx, cfg, iss.URL, "in-progress", meta); err != nil {
					fmt.Fprintf(os.Stderr, "[andon-task][warn] Issue #%d 自动置 In Progress 失败（继续生成任务包）: %v\n", iss.Number, err)
				} else {
					statusSynced = true
					fmt.Fprintf(os.Stderr, "[andon-issue] Issue #%d 已同步至 Project #%d (%s)\n", iss.Number, cfg.Board.ProjectNumber, cfg.Board.Statuses["in-progress"])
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
				fmt.Fprintf(os.Stderr, "[andon-task] 已将 Issue #%d 开发任务包写入 %s (%d bytes)\n", iss.Number, outPath, len(prompt))
				return nil
			}

			fmt.Print(prompt)
			return nil
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "将任务包写入指定文件路径（调用子 Agent 时仍需将原文直接作为首条 Prompt 注入）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "以结构化 JSON 输出任务包元数据与正文")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅校验并预览任务包，不同步看板也不写入 --out 文件")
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
		Short: "校验 Issue/PR 契约与防空转，生成全量或增量独立审查任务包（调用子 Agent 时请将原文直接作为首条 Prompt 注入）",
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
				return fmt.Errorf("[andon-task] 参数 --workspace 仅支持 readonly | isolated，收到: %q", workspaceMode)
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
				return fmt.Errorf("[andon-task] PR #%d 状态为 %q，仅允许审查 OPEN 状态的 PR", prInfo.Number, prInfo.State)
			}
			if prInfo.IsDraft {
				return fmt.Errorf("[andon-task] PR #%d 仍处于 Draft 状态，请转为 Ready for review 后再发起验收", prInfo.Number)
			}
			if prInfo.BaseRefName != cfg.PR.TargetBranch {
				return fmt.Errorf("[andon-task] PR #%d 目标分支为 %q，不是配置分支 %q", prInfo.Number, prInfo.BaseRefName, cfg.PR.TargetBranch)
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
				return fmt.Errorf("[andon-task] PR #%d 顶部 YAML 的 issue 字段 (%v) 与参数 Issue #%d 不一致", prInfo.Number, prFields["issue"], iss.Number)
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
				return fmt.Errorf("[andon-task] PR #%d 自上轮 REQUEST_CHANGES (%s) 以来尚未推送新提交，无需重复复审", prInfo.Number, short)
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
					modeLines = append(modeLines, fmt.Sprintf("- 增量复审：下方已内联上轮 `REQUEST_CHANGES` 原文；请聚焦 `%s..%s` 增量变更与新增回归测试逐项验证闭环。", sinceSHA, prInfo.HeadRefOID))
				} else {
					modeLines = append(modeLines, fmt.Sprintf("- 增量复审：请聚焦 `%s..%s` 增量变更与对应回归测试验证（如需对照历史评审记录请运行 `gh pr view %d --json reviews,comments`）。", sinceSHA, prInfo.HeadRefOID, prInfo.Number))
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
				diffHint = fmt.Sprintf("git diff %s..%s（若分支曾 rebase/force-push 导致旧提交不可达，请回退 gh pr diff %d）", sinceSHA, prInfo.HeadRefOID, prInfo.Number)
			}

			var workspaceLine string
			if workspaceMode == "isolated" {
				workspaceLine = fmt.Sprintf("- Workspace Mode: isolated（独立隔离 worktree：可直接用 `gh pr diff %d` 审阅；仅当需运行 PR 对抗样本或复现可疑边界时，可在当前隔离 worktree 内 `gh pr checkout %d` 后运行最小单测）",
					prInfo.Number, prInfo.Number)
			} else {
				workspaceLine = fmt.Sprintf("- Workspace Mode: readonly（只读静态/diff 审查：当前工作区可能停在目标分支 `%s` 而非 PR 分支，**严禁直接 read_file 工作区源码判定 PR 内容，也严禁修改或新增文件、严禁切换分支**；请先 `git fetch origin %s %s`，再通过 `gh pr diff %d`、`%s` 与 `git show %s:<path>` 只读审查 PR 代码）",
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
				"- 下方已内联权威 Issue 正文、PR 正文与 CI 快照（开局无需重复 `gh issue view` / `gh pr view`）；若 CI 仍在进行中，请先审查静态 diff、契约与源码，发表最终结论前再执行一次 `gh pr checks` 复核终态。",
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
				fmt.Fprintf(os.Stderr, "[andon-task] 已将 PR #%d (Issue #%d) 审查任务包写入 %s (%d bytes)\n", prInfo.Number, iss.Number, outPath, len(prompt))
				return nil
			}

			fmt.Print(prompt)
			return nil
		},
	}
	cmd.Flags().StringVar(&explicitSince, "since", "", "手动指定增量复审起始 Commit SHA（7~40 位十六进制）")
	cmd.Flags().StringVar(&workspaceMode, "workspace", "readonly", "审查工作区模式: readonly（默认）| isolated")
	cmd.Flags().StringVar(&outPath, "out", "", "将任务包写入指定文件路径（调用子 Agent 时仍需将原文直接作为首条 Prompt 注入）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "以结构化 JSON 输出任务包元数据与正文")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅校验并预览任务包，不写入 --out 文件")
	return cmd
}
