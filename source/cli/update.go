package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewUpdateCommand creates the `andon update` command.
func NewUpdateCommand() *cobra.Command {
	var (
		opts    workspace.UpdateOptions
		jsonOut bool
	)

	cmd := &cobra.Command{
		Use:          "update",
		Short:        "Update the andon CLI binary (SHA256-verified) and sync project-level skills in one step",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon update\n  andon update --dry-run --json\n  andon update --skills-only",
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := workspace.RunUpdate(cmd.Context(), opts)
			if report != nil {
				out := cmd.OutOrStdout()
				if jsonOut {
					_ = writeJSON(out, report)
				} else {
					fmt.Fprint(out, report.FormatTextWithColor(shouldUseColor(out)))
				}
			}
			if err != nil {
				return fmt.Errorf("[andon-update] %w", err)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&opts.Version, "version", "", "Target release version (e.g. v0.5.0); defaults to latest GitHub Release")
	cmd.Flags().BoolVar(&opts.CLIOnly, "cli-only", false, "Update only the andon CLI binary without touching project skills")
	cmd.Flags().BoolVar(&opts.SkillsOnly, "skills-only", false, "Sync only project-level .agents/skills/andon-* using the current binary")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Force downloading and replacing the CLI binary even if already at or ahead of the target version")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview CLI and skill updates without downloading or modifying files")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output structured JSON report")
	return cmd
}
