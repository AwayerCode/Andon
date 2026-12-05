package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/task"
)

// NewTaskCommand creates the `andon task` command tree.
func NewTaskCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "task",
		Short:        "Generate headless task context packets (design / implement / verify) to inject directly as a sub-agent's first prompt",
		SilenceUsage: true,
		Example:      "  andon task design 42 --dry-run\n  andon task implement 42 --json\n  andon task verify 42 88 --workspace isolated",
	}
	cmd.AddCommand(newTaskDesignCmd(), newTaskImplementCmd(), newTaskVerifyCmd())
	return cmd
}

func newTaskDesignCmd() *cobra.Command {
	var opts task.DesignOptions
	cmd := &cobra.Command{
		Use:          "design <issue#>",
		Short:        "Generate a read-only design task packet (inject verbatim as the sub-agent's first prompt)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		Example:      "  andon task design 42\n  andon task design 42 --out /tmp/design.md --json\n  andon task design 42 --dry-run",
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return task.RunDesign(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.OutPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Validate and preview task packet without writing --out")
	return cmd
}

func newTaskImplementCmd() *cobra.Command {
	var opts task.ImplementOptions
	cmd := &cobra.Command{
		Use:          "implement <issue#>",
		Short:        "Validate Issue contract and generate an implementation packet (inject verbatim as the sub-agent's first prompt)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		Example:      "  andon task implement 42\n  andon task implement 42 --out /tmp/task.md --json\n  andon task implement 42 --dry-run",
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return task.RunImplement(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.OutPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Validate and preview task packet without writing --out")
	return cmd
}

func newTaskVerifyCmd() *cobra.Command {
	var opts task.VerifyOptions
	cmd := &cobra.Command{
		Use:          "verify <issue#> <pr#>",
		Aliases:      []string{"review"},
		Short:        "Validate Issue/PR contracts and guard against redundant re-reviews, generating a full or incremental verify packet (inject verbatim as the sub-agent's first prompt)",
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		Example:      "  andon task verify 42 88\n  andon task verify 42 88 --workspace isolated --json\n  andon task verify 42 88 --since abc1234 --dry-run",
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.PRRef = args[1]
			opts.SinceChanged = cmd.Flags().Changed("since")
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return task.RunVerify(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.ExplicitSince, "since", "", "Explicit starting commit SHA for incremental re-review (7-40 hex chars)")
	cmd.Flags().StringVar(&opts.WorkspaceMode, "workspace", "readonly", "Verify workspace mode: readonly (default) | isolated")
	cmd.Flags().StringVar(&opts.OutPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Validate and preview task packet without writing --out")
	_ = cmd.RegisterFlagCompletionFunc("workspace", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{"readonly", "isolated"}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}
