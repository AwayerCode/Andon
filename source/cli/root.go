package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/shared"
)

// NewRootCommand constructs the root `andon` Cobra command tree.
func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "andon",
		Short:         "Andon — stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines (Init / Doctor / Update / Auto / Issue / PR / Task / Worktree / Hook / Skill / Guide / Version)",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.AddCommand(
		NewInitCommand(),
		NewDoctorCommand(),
		NewUpdateCommand(),
		NewAutoCommand(),
		NewIssueCommand(),
		NewPRCommand(),
		NewTaskCommand(),
		NewWorktreeCommand(),
		NewHookCommand(),
		NewSkillCommand(),
		newGuideCmd(),
		newVersionCmd(),
	)

	return root
}

// Execute builds and runs the root `andon` command with the given context.
func Execute(ctx context.Context) error {
	return NewRootCommand().ExecuteContext(ctx)
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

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
				if err := writeJSON(cmd.OutOrStdout(), info); err != nil {
					return fmt.Errorf("[andon-version] %w", err)
				}
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), info.String())
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output version metadata as JSON")
	return cmd
}
