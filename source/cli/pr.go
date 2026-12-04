package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
)

// NewPRCommand creates the `andon pr` command tree.
func NewPRCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pr",
		Short: "Create PRs, verify review/CI gates, and run merge closeout",
	}
	cmd.AddCommand(newPRCreateCmd(), newPRCloseCmd(), newPRMergeCmd())
	return cmd
}

func newPRCreateCmd() *cobra.Command {
	var opts github.CreatePROptions
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate PR YAML contract and open a PR against the target branch",
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.CreatePR(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.Title, "title", "t", "", "PR title")
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to PR body markdown file")
	cmd.Flags().StringVarP(&opts.Base, "base", "B", "", "Base branch (defaults to andon.yaml.pr.targetBranch)")
	cmd.Flags().StringArrayVarP(&opts.Labels, "label", "l", nil, "PR labels")
	cmd.Flags().BoolVarP(&opts.Draft, "draft", "d", false, "Create PR as a draft")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newPRCloseCmd() *cobra.Command {
	var opts github.ClosePROptions
	cmd := &cobra.Command{
		Use:   "close <issue#> <pr#>",
		Short: "Verify review and CI gates, merge PR, close Issue, mark Done, and clean branch",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IssueRef = args[0]
			opts.PRRef = args[1]
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.ClosePR(cmd.Context(), opts)
		},
	}
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Bypass review and CI gates to force closeout")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newPRMergeCmd() *cobra.Command {
	var opts github.MergePROptions
	cmd := &cobra.Command{
		Use:   "merge <pr#>",
		Short: "Merge an exempt or non-target-branch PR (blocks task PRs from bypassing close)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.PRRef = args[0]
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.MergePR(cmd.Context(), opts)
		},
	}
	cmd.Flags().BoolVar(&opts.UseMerge, "merge", false, "Use merge commit strategy")
	cmd.Flags().BoolVar(&opts.UseSquash, "squash", false, "Use squash strategy (default)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}
