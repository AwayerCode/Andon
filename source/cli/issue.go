package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
)

// NewIssueCommand creates the `andon issue` command tree.
func NewIssueCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "issue",
		Short:        "Manage GitHub Issue contracts and templates",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}
	cmd.AddCommand(newIssueCreateCmd(), newIssueUpdateCmd(), newIssueUnblockCmd(), newIssueTemplateCmd())
	return cmd
}

func newIssueCreateCmd() *cobra.Command {
	var opts github.CreateIssueOptions
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate Issue YAML contract and create a GitHub Issue with orthogonal task::* and status::* labels",
		Example: `  andon issue create -t "feat: add widget" -F issue.md
  andon issue create --design -t "feat: explore widget" -F raw-idea.md
  andon issue template | andon issue create -t "feat: add widget" -F -
  andon issue create -t "chore: typo" -F - -l exempt:trivial --json < notes.md`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Stdin = cmd.InOrStdin()
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.CreateIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.Title, "title", "t", "", "Issue title")
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to Issue body markdown file (or - for stdin)")
	cmd.Flags().StringArrayVarP(&opts.Labels, "label", "l", nil, "Issue labels (repeatable or comma-separated)")
	cmd.Flags().BoolVar(&opts.Design, "design", false, "Initialize Issue at task::design + status::todo (allows raw design issues without a YAML contract or holding issues in design)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newIssueUpdateCmd() *cobra.Command {
	var opts github.UpdateIssueOptions
	cmd := &cobra.Command{
		Use:   "update <issue#>",
		Short: "Validate Issue YAML contract, update Issue body, and promote task::design to task::implement + status::todo",
		Example: `  andon issue update 42 -F updated-issue.md
  andon issue update 42 -F updated-issue.md --keep-design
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
	cmd.Flags().BoolVar(&opts.KeepDesign, "keep-design", false, "Hold a task::design Issue at task::design + status::done (e.g. while waiting for upstream prerequisites)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newIssueUnblockCmd() *cobra.Command {
	var opts github.UnblockIssueOptions
	cmd := &cobra.Command{
		Use:   "unblock <issue#>",
		Short: "Unblock an Issue from status::block to status::todo (writes andon:unblock anchor and preserves task::*)",
		Example: `  andon issue unblock 42
  andon issue unblock 42 --dry-run
  andon issue unblock 42 --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.RunUnblockIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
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
