package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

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
		Example:      "  andon doctor\n  andon doctor --json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := workspace.Diagnose(cmd.Context(), workspace.DefaultDoctorDeps())
			out := cmd.OutOrStdout()
			if jsonOut {
				if err := writeJSON(out, report); err != nil {
					return fmt.Errorf("[andon-doctor] %w", err)
				}
			} else {
				fmt.Fprint(out, report.FormatTextWithColor(shouldUseColor(out)))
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

func shouldUseColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || strings.EqualFold(os.Getenv("TERM"), "dumb") {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
