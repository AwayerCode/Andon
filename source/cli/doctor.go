package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewDoctorCommand creates the `andon doctor` command.
func NewDoctorCommand() *cobra.Command {
	var jsonOut bool

	cmd := &cobra.Command{
		Use:          "doctor",
		Short:        "Read-only diagnostics for dev environment and Andon project onboarding health (supports --json)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := workspace.Diagnose(cmd.Context(), workspace.DefaultDoctorDeps())
			if jsonOut {
				if err := writeJSON(cmd.OutOrStdout(), report); err != nil {
					return fmt.Errorf("[andon-doctor] %w", err)
				}
			} else {
				fmt.Fprint(cmd.OutOrStdout(), report.FormatText())
			}

			if report.HasFailures() {
				return fmt.Errorf("[andon-doctor] detected %d blocking issue(s)", report.Summary.Fail)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output diagnostic report as structured JSON")
	return cmd
}
