package issue

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/shared"
)

var (
	issueURLRe    = regexp.MustCompile(`https?://\S+/issues/([1-9]\d*)`)
	trailingURLRe = regexp.MustCompile(`[).,;:\]]+$`)
)

type ghLabel struct {
	Name string `json:"name"`
}

type ghIssueInfo struct {
	Number int       `json:"number"`
	Title  string    `json:"title"`
	Body   string    `json:"body"`
	URL    string    `json:"url"`
	State  string    `json:"state"`
	Labels []ghLabel `json:"labels"`
}

func labelNames(labels []ghLabel) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		out = append(out, l.Name)
	}
	return out
}

func sortedStatusKeys(statuses map[string]string) string {
	keys := make([]string, 0, len(statuses))
	for k := range statuses {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, " | ")
}

func extractCreatedIssueURL(output string) (string, string) {
	matches := issueURLRe.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return "", ""
	}
	last := matches[len(matches)-1]
	url := trailingURLRe.ReplaceAllString(last[0], "")
	return url, last[1]
}

func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "issue",
		Short: "管理 GitHub Issue 契约与 Project 看板状态",
	}
	cmd.AddCommand(newCreateCmd(), newUpdateCmd(), newStatusCmd())
	return cmd
}

func newCreateCmd() *cobra.Command {
	var (
		title     string
		bodyFile  string
		labels    []string
		statusKey string
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "校验 Issue YAML 契约、创建 Issue 并自动同步入板",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			title = strings.TrimSpace(title)
			if title == "" {
				return fmt.Errorf("[andon-issue] 参数 --title 不能为空")
			}
			if strings.TrimSpace(bodyFile) == "" {
				return fmt.Errorf("[andon-issue] 缺少参数 --body-file <path>")
			}
			hasBoard := cfg.HasBoard()
			statusKey = strings.TrimSpace(statusKey)
			var statusName string
			if hasBoard {
				var ok bool
				statusName, ok = cfg.Board.Statuses[statusKey]
				if !ok {
					return fmt.Errorf("[andon-issue] --status 仅支持: %s，收到: %q", sortedStatusKeys(cfg.Board.Statuses), statusKey)
				}
			} else if cmd.Flags().Changed("status") {
				fmt.Fprintf(os.Stderr, "[andon-issue][warn] 当前项目未配置 andon.yaml.board，已忽略 --status %q\n", statusKey)
			}

			bodyPath := shared.ResolveBodyFilePath(cfg.RepoRoot, bodyFile)
			bodyBytes, err := os.ReadFile(bodyPath)
			if err != nil {
				return fmt.Errorf("[andon-issue] 找不到 --body-file 指定的文件: %s", bodyPath)
			}

			normalizedLabels := shared.SplitLabels(labels)
			exempt := cfg.IsIssueExempt(normalizedLabels)
			if !exempt {
				if _, err := shared.ValidateYAMLContract(string(bodyBytes), cfg.Issue.RequiredKeys, "Issue"); err != nil {
					return fmt.Errorf("[andon-issue] %w（请先执行 `andon guide design` 查看设计规范）", err)
				}
			}

			createArgs := []string{"issue", "create", "--title", title, "--body-file", bodyPath}
			for _, l := range normalizedLabels {
				createArgs = append(createArgs, "--label", l)
			}

			ctx := cmd.Context()
			var meta *ProjectMeta
			if hasBoard && !exempt {
				meta, err = LoadProjectMeta(ctx, cfg)
				if err != nil {
					return fmt.Errorf("[andon-issue] %w", err)
				}
				if _, ok := meta.StatusOptions[statusName]; !ok {
					return fmt.Errorf("[andon-issue] Project #%d 的 %q 字段缺少选项 %q", cfg.Board.ProjectNumber, cfg.Board.StatusField, statusName)
				}
			}

			if dryRun {
				commands := [][]string{append([]string{"gh"}, createArgs...)}
				if meta != nil {
					commands = append(commands,
						[]string{"gh", "project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber), "--owner", cfg.Board.Owner, "--url", "<created-issue-url>", "--format", "json"},
						[]string{"gh", "project", "item-edit", "--project-id", meta.ProjectID, "--id", "<item-id>", "--field-id", meta.StatusFieldID, "--single-select-option-id", meta.StatusOptions[statusName]},
					)
				}
				var statusOut any
				if hasBoard && !exempt {
					statusOut = statusName
				}
				return shared.PrintJSON(map[string]any{
					"dryRun":   true,
					"action":   "create",
					"exempt":   exempt,
					"status":   statusOut,
					"commands": commands,
				})
			}

			out, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", createArgs...)
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			issueURL, issueNumStr := extractCreatedIssueURL(out)
			if issueURL == "" {
				return fmt.Errorf("[andon-issue] Issue 创建返回中未找到 Issue URL: %s", out)
			}
			if exempt {
				if hasBoard {
					fmt.Printf("[andon-issue] 已创建豁免 Issue: %s（不纳入 Project #%d）\n", issueURL, cfg.Board.ProjectNumber)
				} else {
					fmt.Printf("[andon-issue] 已创建豁免 Issue: %s（未配置看板，已跳过同步）\n", issueURL)
				}
				return nil
			}
			if !hasBoard {
				fmt.Printf("[andon-issue] 已创建 Issue: %s（未配置看板，已跳过同步）\n", issueURL)
				return nil
			}
			if err := AddAndSetStatus(ctx, cfg, issueURL, statusKey, meta); err != nil {
				return fmt.Errorf("[andon-issue] Issue 已创建 (%s)，但同步至 Project #%d 失败（请勿重复建单，可直接执行 andon issue status %s %s 补同步）: %w",
					issueURL, cfg.Board.ProjectNumber, issueNumStr, statusKey, err)
			}
			fmt.Printf("[andon-issue] 已创建 Issue 并同步至 Project #%d (%s): %s\n", cfg.Board.ProjectNumber, statusName, issueURL)
			return nil
		},
	}
	cmd.Flags().StringVarP(&title, "title", "t", "", "Issue 标题")
	cmd.Flags().StringVarP(&bodyFile, "body-file", "F", "", "Issue 正文文件路径")
	cmd.Flags().StringArrayVarP(&labels, "label", "l", nil, "Issue 标签（可重复或逗号分隔）")
	cmd.Flags().StringVar(&statusKey, "status", "todo", "初始看板状态: todo | in-progress | done")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览将执行的命令")
	return cmd
}

func newUpdateCmd() *cobra.Command {
	var (
		bodyFile string
		dryRun   bool
	)
	cmd := &cobra.Command{
		Use:   "update <issue#>",
		Short: "校验 Issue YAML 契约并回写更新 Issue 正文",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			if strings.TrimSpace(bodyFile) == "" {
				return fmt.Errorf("[andon-issue] 缺少参数 --body-file <path>")
			}
			bodyPath := shared.ResolveBodyFilePath(cfg.RepoRoot, bodyFile)
			bodyBytes, err := os.ReadFile(bodyPath)
			if err != nil {
				return fmt.Errorf("[andon-issue] 找不到 --body-file 指定的文件: %s", bodyPath)
			}

			ctx := cmd.Context()
			info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
				"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,labels")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			if !cfg.IsIssueExempt(labelNames(info.Labels)) {
				if _, err := shared.ValidateYAMLContract(string(bodyBytes), cfg.Issue.RequiredKeys, "Issue"); err != nil {
					return fmt.Errorf("[andon-issue] %w（请先执行 `andon guide design` 查看设计规范）", err)
				}
			}

			editArgs := []string{"issue", "edit", strconv.Itoa(info.Number), "--body-file", bodyPath}
			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun":   true,
					"action":   "update",
					"issue":    info.Number,
					"commands": [][]string{append([]string{"gh"}, editArgs...)},
				})
			}

			if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", editArgs...); err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			fmt.Printf("[andon-issue] 已更新 Issue #%d 正文: %s\n", info.Number, info.URL)
			return nil
		},
	}
	cmd.Flags().StringVarP(&bodyFile, "body-file", "F", "", "新的 Issue 正文文件路径")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览将执行的命令")
	return cmd
}

func newStatusCmd() *cobra.Command {
	var (
		flagStatus string
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "status <issue#> [todo|in-progress|done]",
		Short: "幂等入板并同步 Issue 的 Project 状态",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			if !cfg.HasBoard() {
				return fmt.Errorf("[andon-issue] 当前项目未配置 andon.yaml.board，无法同步看板状态")
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			statusKey := "todo"
			flagChanged := cmd.Flags().Changed("status")
			if flagChanged && len(args) == 2 {
				pos := strings.TrimSpace(args[1])
				flg := strings.TrimSpace(flagStatus)
				if pos != flg {
					return fmt.Errorf("[andon-issue] 不能同时指定冲突的位置状态 %q 与 --status %q", pos, flg)
				}
				statusKey = flg
			} else if flagChanged {
				statusKey = strings.TrimSpace(flagStatus)
			} else if len(args) == 2 {
				statusKey = strings.TrimSpace(args[1])
			}
			statusName, ok := cfg.Board.Statuses[statusKey]
			if !ok {
				return fmt.Errorf("[andon-issue] 状态仅支持: %s，收到: %q", sortedStatusKeys(cfg.Board.Statuses), statusKey)
			}

			ctx := cmd.Context()
			info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
				"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,labels")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			for _, l := range info.Labels {
				if cfg.IsIssueExempt([]string{l.Name}) {
					return fmt.Errorf("[andon-issue] Issue #%d 带有豁免标签 %q，不纳入 Project #%d", info.Number, l.Name, cfg.Board.ProjectNumber)
				}
			}

			meta, err := LoadProjectMeta(ctx, cfg)
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			optionID, ok := meta.StatusOptions[statusName]
			if !ok {
				return fmt.Errorf("[andon-issue] Project #%d 的 %q 字段缺少选项 %q", cfg.Board.ProjectNumber, cfg.Board.StatusField, statusName)
			}
			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun": true,
					"action": "board-sync",
					"status": statusName,
					"commands": [][]string{
						{"gh", "project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber), "--owner", cfg.Board.Owner, "--url", info.URL, "--format", "json"},
						{"gh", "project", "item-edit", "--project-id", meta.ProjectID, "--id", "<item-id>", "--field-id", meta.StatusFieldID, "--single-select-option-id", optionID},
					},
				})
			}

			if err := AddAndSetStatus(ctx, cfg, info.URL, statusKey, meta); err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			fmt.Printf("[andon-issue] Issue #%d 已同步至 Project #%d (%s)\n", info.Number, cfg.Board.ProjectNumber, statusName)
			return nil
		},
	}
	cmd.Flags().StringVar(&flagStatus, "status", "todo", "目标状态: todo | in-progress | done")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览将执行的命令")
	return cmd
}
