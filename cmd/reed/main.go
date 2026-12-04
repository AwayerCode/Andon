package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/ReedHarness/internal/hook"
	"github.com/AwayerCode/ReedHarness/internal/issue"
	"github.com/AwayerCode/ReedHarness/internal/pr"
	"github.com/AwayerCode/ReedHarness/internal/shared"
	"github.com/AwayerCode/ReedHarness/internal/task"
	"github.com/AwayerCode/ReedHarness/internal/worktree"
)

func newGuideCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "guide <design|implement|ci|review|manage>",
		Short: "输出阶段 Skill 规范（优先 REED_SKILL_DIR，其次项目级 .agents/skills/reed-<role>，最后过渡回退全局 ~/.agents/skills/reed-<role>）",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			root, err := shared.RepoRoot()
			if err != nil {
				root = ""
			}
			text, err := shared.ReadRoleSkill(root, args[0])
			if err != nil {
				return fmt.Errorf("[reed-guide] %w", err)
			}
			fmt.Println(text)
			return nil
		},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := &cobra.Command{
		Use:           "reed",
		Short:         "软件工程与业务治理 CLI（Issue / PR / Task / Worktree / Guide / Hook）",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(
		issue.NewCommand(),
		pr.NewCommand(),
		task.NewCommand(),
		worktree.NewCommand(),
		hook.NewCommand(),
		newGuideCmd(),
	)

	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
