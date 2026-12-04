package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/ReedHarness/internal/doctor"
	"github.com/AwayerCode/ReedHarness/internal/hook"
	"github.com/AwayerCode/ReedHarness/internal/initcmd"
	"github.com/AwayerCode/ReedHarness/internal/issue"
	"github.com/AwayerCode/ReedHarness/internal/pr"
	"github.com/AwayerCode/ReedHarness/internal/shared"
	"github.com/AwayerCode/ReedHarness/internal/skill"
	"github.com/AwayerCode/ReedHarness/internal/task"
	"github.com/AwayerCode/ReedHarness/internal/worktree"
)

func newGuideCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "guide <design|implement|ci|review|manage>",
		Short: "输出阶段 Skill 规范（优先 REED_SKILL_DIR，其次项目级 .agents/skills/reed-<role>，最后二进制内嵌 SkillsFS 兜底）",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := shared.RepoRoot()
			if err != nil {
				root = ""
			}
			text, err := shared.ReadRoleSkill(root, args[0])
			if err != nil {
				return fmt.Errorf("[reed-guide] %w", err)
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
		Short: "输出 reed 构建版本信息（支持 --json）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := shared.BuildInfo()
			if jsonOut {
				b, err := json.MarshalIndent(info, "", "  ")
				if err != nil {
					return fmt.Errorf("[reed-version] %w", err)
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
		Use:           "reed",
		Short:         "软件工程与业务治理 CLI（Init / Doctor / Issue / PR / Task / Worktree / Skill / Guide / Hook / Version）",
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
