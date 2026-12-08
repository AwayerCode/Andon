package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
)

// NewIssueCommand creates the `andon issue` command tree.
func NewIssueCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "issue",
		Short: "Manage GitHub Issue contracts and templates",
	}
	cmd.AddCommand(newIssueCreateCmd(), newIssueUpdateCmd(), newIssueRecoverCmd(), newIssueTemplateCmd())
	return cmd
}

func newIssueCreateCmd() *cobra.Command {
	var opts github.CreateIssueOptions
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate Issue YAML contract and create a GitHub Issue with Data status::* labels",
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
	cmd.Flags().BoolVar(&opts.Design, "design", false, "Initialize Issue at status::design (allows creating raw design issues without a YAML contract or keeping unmet prerequisites in design)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newIssueUpdateCmd() *cobra.Command {
	var opts github.UpdateIssueOptions
	cmd := &cobra.Command{
		Use:   "update <issue#>",
		Short: "Validate Issue YAML contract, update Issue body, and advance status::design to status::implement",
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
	cmd.Flags().BoolVar(&opts.KeepDesign, "keep-design", false, "Keep Issue in status::design (e.g. while waiting for upstream prerequisite Issues to merge)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newIssueRecoverCmd() *cobra.Command {
	var opts github.RecoverIssueOptions
	cmd := &cobra.Command{
		Use:   "recover <issue#>",
		Short: "Recover an Issue from status::human to status::design or status::implement (writes recovery anchor & clears claim::*)",
		Example: `  andon issue recover 42 --to status::implement
  andon issue recover 42 --to status::design --dry-run
  andon issue recover 42 --to implement --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.RecoverIssue(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVar(&opts.To, "to", "", "Target status: status::design (or design) | status::implement (or implement)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	_ = cmd.RegisterFlagCompletionFunc("to", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{github.LabelStatusDesign, github.LabelStatusImplement}, cobra.ShellCompDirectiveNoFileComp
	})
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
