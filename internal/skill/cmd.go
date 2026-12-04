package skill

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/shared"
)

// NewCommand creates the `andon skill` command tree.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Manage the 5 project-level andon-* stage skills under .agents/skills/",
	}
	cmd.AddCommand(newInstallCmd(), newUninstallCmd())
	return cmd
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func newInstallCmd() *cobra.Command {
	var (
		force  bool
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Extract the 5 embedded andon-* stage skills into <repoRoot>/.agents/skills/",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			res, err := Install(repoRoot, force, dryRun)
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			if dryRun {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			for _, item := range res.Items {
				fmt.Fprintf(cmd.OutOrStdout(), "%-9s %s (%s)\n", item.Status, item.Name, item.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "Force overwrite locally modified andon-* skill files")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview install plan as JSON without writing to disk")
	return cmd
}

func newUninstallCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove only the 5 allowlisted andon-* directories under .agents/skills/, preserving unrelated skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			res, err := Uninstall(repoRoot, dryRun)
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			if dryRun {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			for _, item := range res.Items {
				fmt.Fprintf(cmd.OutOrStdout(), "%-9s %s (%s)\n", item.Status, item.Name, item.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview uninstall plan as JSON without deleting files")
	return cmd
}
