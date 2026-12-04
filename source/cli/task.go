package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/task"
)

// NewTaskCommand creates the `andon task` command tree.
func NewTaskCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Generate headless task context packets (implement / review) to inject directly as a sub-agent's first prompt",
	}
	cmd.AddCommand(newTaskImplementCmd(), newTaskReviewCmd())
	return cmd
}

func newTaskImplementCmd() *cobra.Command {
	var opts task.ImplementOptions
	cmd := &cobra.Command{
		Use:   "implement <issue#>",
		Short: "Validate Issue contract, sync board to In Progress, and generate an implementation packet (inject verbatim as the sub-agent's first prompt)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			return task.RunImplement(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.OutPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Validate and preview task packet without syncing board or writing --out")
	return cmd
}

func newTaskReviewCmd() *cobra.Command {
	var opts task.ReviewOptions
	cmd := &cobra.Command{
		Use:   "review <issue#> <pr#>",
		Short: "Validate Issue/PR contracts and guard against redundant re-reviews, generating a full or incremental review packet (inject verbatim as the sub-agent's first prompt)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.PRRef = args[1]
			opts.SinceChanged = cmd.Flags().Changed("since")
			return task.RunReview(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.ExplicitSince, "since", "", "Explicit starting commit SHA for incremental re-review (7-40 hex chars)")
	cmd.Flags().StringVar(&opts.WorkspaceMode, "workspace", "readonly", "Review workspace mode: readonly (default) | isolated")
	cmd.Flags().StringVar(&opts.OutPath, "out", "", "Write task packet to file (still inject its verbatim content as the sub-agent's first prompt)")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output task packet metadata and body as structured JSON")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Validate and preview task packet without writing --out")
	return cmd
}
