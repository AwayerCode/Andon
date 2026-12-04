package doctor

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

// NewCommand creates the `andon doctor` command.
func NewCommand() *cobra.Command {
	var jsonOut bool

	cmd := &cobra.Command{
		Use:          "doctor",
		Short:        "Read-only diagnostics for dev environment and Andon project onboarding health (supports --json)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := Run(cmd.Context(), DefaultDeps())
			if jsonOut {
				b, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return fmt.Errorf("[andon-doctor] %w", err)
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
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
