package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
)

// NewIssueCommand creates the `andon issue` command tree.
func NewIssueCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "issue",
		Short: "Manage GitHub Issue contracts and Project board statuses",
	}
	cmd.AddCommand(newIssueCreateCmd(), newIssueUpdateCmd(), newIssueStatusCmd())
	return cmd
}

func newIssueCreateCmd() *cobra.Command {
	var opts github.CreateIssueOptions
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate Issue YAML contract, create issue, and optionally sync to board",
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.StatusChanged = cmd.Flags().Changed("status")
			return github.CreateIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.Title, "title", "t", "", "Issue title")
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to Issue body markdown file")
	cmd.Flags().StringArrayVarP(&opts.Labels, "label", "l", nil, "Issue labels (repeatable or comma-separated)")
	cmd.Flags().StringVar(&opts.StatusKey, "status", "todo", "Initial board status: todo | in-progress | done")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newIssueUpdateCmd() *cobra.Command {
	var opts github.UpdateIssueOptions
	cmd := &cobra.Command{
		Use:   "update <issue#>",
		Short: "Validate Issue YAML contract and update Issue body",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			return github.UpdateIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to updated Issue body markdown file")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newIssueStatusCmd() *cobra.Command {
	var opts github.SyncIssueStatusOptions
	cmd := &cobra.Command{
		Use:   "status <issue#> [todo|in-progress|done]",
		Short: "Idempotently add an Issue to the Project board and update its status",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.PositionalStatus = ""
			if len(args) == 2 {
				opts.PositionalStatus = args[1]
			}
			opts.FlagChanged = cmd.Flags().Changed("status")
			return github.SyncIssueStatus(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.FlagStatus, "status", "todo", "Target status: todo | in-progress | done")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}
