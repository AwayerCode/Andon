package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewWorktreeCommand creates the `andon worktree` command tree.
func NewWorktreeCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "worktree",
		Short:        "Git worktree utilities (atomic CoW dependency setup)",
		SilenceUsage: true,
		Example:      "  andon worktree setup\n  andon worktree setup --json\n  andon worktree setup --dry-run",
	}
	cmd.AddCommand(newWorktreeSetupCmd())
	return cmd
}

func newWorktreeSetupCmd() *cobra.Command {
	var opts workspace.WorktreeSetupOptions
	cmd := &cobra.Command{
		Use:          "setup",
		Short:        "Parallel atomic CoW clone of andon.yaml.worktree.cloneDirs in a child worktree (no-op in main repo)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon worktree setup\n  andon worktree setup --json\n  andon worktree setup --dry-run",
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Stdout = cmd.OutOrStdout()
			opts.Stderr = cmd.ErrOrStderr()
			return workspace.SetupWorktreeWithOptions(cmd.Context(), opts)
		},
	}
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview the CoW clone plan without modifying files")
	cmd.Flags().BoolVar(&opts.JSONOut, "json", false, "Output worktree setup result as structured JSON")
	return cmd
}
