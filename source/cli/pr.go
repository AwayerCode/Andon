package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/github"
)

// NewPRCommand creates the `andon pr` command tree.
func NewPRCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pr",
		Short: "Create PRs, verify review/CI gates, and run merge closeout",
	}
	cmd.AddCommand(newPRCreateCmd(), newPRCloseCmd(), newPRMergeCmd(), newPRTemplateCmd())
	return cmd
}

func checkPRDesignStructure(repoRoot string) error {
	designPath, err := design.ResolveFilePath(repoRoot, "")
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(designPath); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("failed to inspect %s: %w", designPath, statErr)
	}
	report := design.CheckStructure(repoRoot, "")
	if !report.OK {
		return fmt.Errorf("design structure check failed (update %s or fix directory drift):\n%s",
			design.DefaultFileName, strings.TrimSpace(report.FormatText()))
	}
	return nil
}

func newPRCreateCmd() *cobra.Command {
	var opts github.CreatePROptions
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate PR YAML contract and design.yaml structure, open a PR, and advance task::implement to task::verify + status::todo",
		Example: `  andon pr create -t "feat: implement #42" -F pr.md
  cat pr.md | andon pr create -t "feat: implement #42" -F - --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.StructureCheck = checkPRDesignStructure
			opts.Stdin = cmd.InOrStdin()
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.CreatePR(cmd.Context(), opts)
		},
	}
	cmd.Flags().StringVarP(&opts.Title, "title", "t", "", "PR title")
	cmd.Flags().StringVarP(&opts.BodyFile, "body-file", "F", "", "Path to PR body markdown file (or - for stdin)")
	cmd.Flags().StringVarP(&opts.Base, "base", "B", "", "Base branch (defaults to andon.yaml.pr.targetBranch)")
	cmd.Flags().StringArrayVarP(&opts.Labels, "label", "l", nil, "PR labels")
	cmd.Flags().BoolVarP(&opts.Draft, "draft", "d", false, "Create PR as a draft")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview commands without executing")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newPRCloseCmd() *cobra.Command {
	var opts github.ClosePROptions
	cmd := &cobra.Command{
		Use:   "close <issue#> <pr#>",
		Short: "Verify conflict, review, and CI gates, merge PR, close Issue, set task::verify + status::done, and clean branch",
		Example: `  andon pr close 42 88
  andon pr close 42 88 --json`,
		Args: cobra.ExactArgs(2),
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
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newPRMergeCmd() *cobra.Command {
	var opts github.MergePROptions
	cmd := &cobra.Command{
		Use:   "merge <pr#>",
		Short: "Merge an exempt or non-target-branch PR (blocks task PRs from bypassing close)",
		Example: `  andon pr merge 88
  andon pr merge 88 --merge --json`,
		Args: cobra.ExactArgs(1),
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
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output structured JSON")
	return cmd
}

func newPRTemplateCmd() *cobra.Command {
	var opts github.TemplateOptions
	cmd := &cobra.Command{
		Use:   "template",
		Short: "Print a starter PR markdown template with a valid YAML contract skeleton from andon.yaml",
		Example: `  andon pr template
  andon pr template --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return github.PrintPRTemplate(opts)
		},
	}
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output template metadata and markdown as structured JSON")
	return cmd
}
