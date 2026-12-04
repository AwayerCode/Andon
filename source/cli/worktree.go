package cli

import (
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewWorktreeCommand creates the `andon worktree` command tree.
func NewWorktreeCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worktree",
		Short: "Git worktree utilities (atomic CoW dependency setup)",
	}
	cmd.AddCommand(newWorktreeSetupCmd())
	return cmd
}

func newWorktreeSetupCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Parallel atomic CoW clone of andon.yaml.worktree.cloneDirs in a child worktree (no-op in main repo)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return workspace.SetupWorktree(cmd.Context(), dryRun)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview the CoW clone plan without modifying files")
	return cmd
}
