package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

// NewSkillCommand creates the `andon skill` command tree.
func NewSkillCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "skill",
		Short:        "Manage the 5 project-level andon-* stage skills under .agents/skills/",
		SilenceUsage: true,
		Example:      "  andon skill install --json\n  andon skill uninstall --dry-run",
	}
	cmd.AddCommand(newSkillInstallCmd(), newSkillUninstallCmd())
	return cmd
}

func newSkillInstallCmd() *cobra.Command {
	var (
		force   bool
		dryRun  bool
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:          "install",
		Short:        "Extract the 5 embedded andon-* stage skills into <repoRoot>/.agents/skills/",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon skill install\n  andon skill install --force --json\n  andon skill install --dry-run",
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			res, err := workspace.InstallSkills(repoRoot, force, dryRun)
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			if dryRun || jsonOut {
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
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output skill install result as structured JSON")
	return cmd
}

func newSkillUninstallCmd() *cobra.Command {
	var (
		dryRun  bool
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:          "uninstall",
		Short:        "Remove only the 5 allowlisted andon-* directories under .agents/skills/, preserving unrelated skills",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon skill uninstall\n  andon skill uninstall --json\n  andon skill uninstall --dry-run",
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			res, err := workspace.UninstallSkills(repoRoot, dryRun)
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			if dryRun || jsonOut {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			for _, item := range res.Items {
				fmt.Fprintf(cmd.OutOrStdout(), "%-9s %s (%s)\n", item.Status, item.Name, item.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview uninstall plan as JSON without deleting files")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output skill uninstall result as structured JSON")
	return cmd
}
