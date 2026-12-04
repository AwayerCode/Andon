package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/doctor"
	"github.com/AwayerCode/Andon/internal/hook"
	"github.com/AwayerCode/Andon/internal/initcmd"
	"github.com/AwayerCode/Andon/internal/issue"
	"github.com/AwayerCode/Andon/internal/pr"
	"github.com/AwayerCode/Andon/internal/shared"
	"github.com/AwayerCode/Andon/internal/skill"
	"github.com/AwayerCode/Andon/internal/task"
	"github.com/AwayerCode/Andon/internal/worktree"
)

func newGuideCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "guide <design|implement|ci|review|manage>",
		Short: "输出阶段 Skill 规范（优先 ANDON_SKILL_DIR，其次项目级 .agents/skills/andon-<role>，最后二进制内嵌 SkillsFS 兜底）",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := shared.RepoRoot()
			if err != nil {
				root = ""
			}
			text, err := shared.ReadRoleSkill(root, args[0])
			if err != nil {
				return fmt.Errorf("[andon-guide] %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), text)
			return nil
		},
	}
}

func newVersionCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "输出 andon 构建版本信息（支持 --json）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := shared.BuildInfo()
			if jsonOut {
				b, err := json.MarshalIndent(info, "", "  ")
				if err != nil {
					return fmt.Errorf("[andon-version] %w", err)
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), info.String())
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "以 JSON 格式输出版本信息")
	return cmd
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := &cobra.Command{
		Use:           "andon",
		Short:         "Andon（安东）— 面向 AI-Native 工程 Pipeline 的无状态 GitHub 底座 CLI 与自动验收门禁（Init / Doctor / Issue / PR / Task / Worktree / Hook / Skill / Guide / Version）",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(
		initcmd.NewCommand(),
		doctor.NewCommand(),
		issue.NewCommand(),
		pr.NewCommand(),
		task.NewCommand(),
		worktree.NewCommand(),
		hook.NewCommand(),
		skill.NewCommand(),
		newGuideCmd(),
		newVersionCmd(),
	)

	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
