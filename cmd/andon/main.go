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
		Short: "Print a stage skill specification (checks ANDON_SKILL_DIR, then .agents/skills/andon-<role>, then embedded SkillsFS)",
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
		Short: "Print andon build version metadata (supports --json)",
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
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output version metadata as JSON")
	return cmd
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := &cobra.Command{
		Use:           "andon",
		Short:         "Andon — stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines (Init / Doctor / Issue / PR / Task / Worktree / Hook / Skill / Guide / Version)",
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
