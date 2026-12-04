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
	cmd.AddCommand(newIssueCreateCmd(), newIssueUpdateCmd(), newIssueStatusCmd(), newIssueTemplateCmd())
	return cmd
}

func completeIssueStatuses(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return []string{"todo", "in-progress", "done"}, cobra.ShellCompDirectiveNoFileComp
}

func newIssueCreateCmd() *cobra.Command {
	var opts github.CreateIssueOptions
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate Issue YAML contract, create issue, and optionally sync to board",
		Example: `  andon issue create -t "feat: add widget" -F issue.md
  andon issue template | andon issue create -t "feat: add widget" -F -
  andon issue create -t "chore: typo" -F - -l exempt:trivial --json < notes.md`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.StatusChanged = cmd.Flags().Changed("status")
			opts.Stdin = cmd.InOrStdin()
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.CreateIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.Title, "title", "t", "", "Issue title")
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to Issue body markdown file (or - for stdin)")
	cmd.Flags().StringArrayVarP(&opts.Labels, "label", "l", nil, "Issue labels (repeatable or comma-separated)")
	cmd.Flags().StringVar(&opts.StatusKey, "status", "todo", "Initial board status: todo | in-progress | done")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	_ = cmd.RegisterFlagCompletionFunc("status", completeIssueStatuses)
	return cmd
}

func newIssueUpdateCmd() *cobra.Command {
	var opts github.UpdateIssueOptions
	cmd := &cobra.Command{
		Use:   "update <issue#>",
		Short: "Validate Issue YAML contract and update Issue body",
		Example: `  andon issue update 42 -F updated-issue.md
  cat updated-issue.md | andon issue update 42 -F - --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.Stdin = cmd.InOrStdin()
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.UpdateIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to updated Issue body markdown file (or - for stdin)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newIssueStatusCmd() *cobra.Command {
	var opts github.SyncIssueStatusOptions
	cmd := &cobra.Command{
		Use:   "status <issue#> [todo|in-progress|done]",
		Short: "Idempotently add an Issue to the Project board and update its status",
		Example: `  andon issue status 42 in-progress
  andon issue status 42 --status done --json`,
		Args: cobra.RangeArgs(1, 2),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 1 {
				return []string{"todo", "in-progress", "done"}, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.PositionalStatus = ""
			if len(args) == 2 {
				opts.PositionalStatus = args[1]
			}
			opts.FlagChanged = cmd.Flags().Changed("status")
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.SyncIssueStatus(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.FlagStatus, "status", "todo", "Target status: todo | in-progress | done")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	_ = cmd.RegisterFlagCompletionFunc("status", completeIssueStatuses)
	return cmd
}

func newIssueTemplateCmd() *cobra.Command {
	var opts github.TemplateOptions
	cmd := &cobra.Command{
		Use:   "template",
		Short: "Print a starter Issue markdown template with a valid YAML contract skeleton from andon.yaml",
		Example: `  andon issue template
  andon issue template --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.PrintIssueTemplate(opts)
		},
	}
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output template metadata and markdown as structured JSON")
	return cmd
}
