package initcmd

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// NewCommand creates the `andon init` command.
func NewCommand() *cobra.Command {
	var opts Options

	cmd := &cobra.Command{
		Use:   "init",
		Short: "一键初始化目标项目接入资产（andon.yaml / .agents/hooks.json / .agents/skills/andon-*）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := Run(cmd.Context(), opts)
			if err != nil {
				return fmt.Errorf("[andon-init] %w", err)
			}
			if opts.DryRun {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			printSummary(cmd.OutOrStdout(), res)
			return nil
		},
	}

	cmd.Flags().StringVar(&opts.TargetBranch, "target-branch", "", "指定 pr.targetBranch（默认自动探测 origin/HEAD，回退当前分支或 main）")
	cmd.Flags().BoolVar(&opts.WithBoard, "with-board", false, "在生成的 andon.yaml 中启用 board 看板配置段")
	cmd.Flags().BoolVar(&opts.NoSkills, "no-skills", false, "跳过项目级 .agents/skills/andon-* 装载")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "强制覆盖已存在的 andon.yaml、冲突的 andon-workflow-gate 或已修改的 Skill")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "以 JSON 预览计划写入与合并的文件清单，不写磁盘")

	return cmd
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func printSummary(w io.Writer, res *Result) {
	fmt.Fprintf(w, "Andon 项目接入完成: %s (targetBranch: %s)\n", res.RepoRoot, res.TargetBranch)
	printFileAction(w, res.Config)
	printFileAction(w, res.Hooks)
	if res.Skills != nil {
		for _, item := range res.Skills.Items {
			fmt.Fprintf(w, "  %-9s %s (%s)\n", item.Status, item.Name, item.Path)
		}
	} else if res.NoSkills {
		fmt.Fprintf(w, "  %-9s %s\n", StatusSkipped, ".agents/skills/andon-* (--no-skills)")
	}
}

func printFileAction(w io.Writer, a FileAction) {
	if a.Detail != "" {
		fmt.Fprintf(w, "  %-9s %s (%s) — %s\n", a.Status, a.Name, a.Path, a.Detail)
		return
	}
	fmt.Fprintf(w, "  %-9s %s (%s)\n", a.Status, a.Name, a.Path)
}
