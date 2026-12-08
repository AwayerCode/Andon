package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/shared"
)

// NewDesignCommand constructs the `andon design` command tree.
func NewDesignCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "design",
		Short:        "Inspect and validate language-agnostic repository architecture (design.yaml)",
		SilenceUsage: true,
		Example: strings.Trim(`
  andon design check
  andon design check --json
  andon design check --file design.yaml`, "\n"),
	}

	cmd.AddCommand(newDesignCheckCmd())
	return cmd
}

func newDesignCheckCmd() *cobra.Command {
	var (
		filePath string
		jsonOut  bool
	)

	cmd := &cobra.Command{
		Use:          "check",
		Short:        "Validate design.yaml against repository directory structure (offline, language-agnostic)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example: strings.Trim(`
  andon design check
  andon design check --json
  andon design check --file custom-design.yaml`, "\n"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				cwd, cwdErr := os.Getwd()
				if cwdErr != nil {
					return &exitCodeError{
						code: 2,
						err:  fmt.Errorf("[andon-design] failed to locate repository root: %w", err),
					}
				}
				repoRoot = cwd
			}

			report := design.CheckStructure(repoRoot, filePath)
			if jsonOut {
				if writeErr := writeJSON(cmd.OutOrStdout(), report); writeErr != nil {
					return &exitCodeError{
						code: 2,
						err:  fmt.Errorf("[andon-design] %w", writeErr),
					}
				}
			} else {
				fmt.Fprint(cmd.OutOrStdout(), report.FormatText())
			}

			if report.LoadError != "" {
				return &exitCodeError{
					code: 2,
					err:  fmt.Errorf("[andon-design] %s", report.LoadError),
				}
			}
			if !report.OK {
				return &exitCodeError{
					code: 1,
					err:  fmt.Errorf("[andon-design] found %d structural violation(s)", len(report.Violations)),
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&filePath, "file", design.DefaultFileName, "Path to design specification file (relative to repo root or absolute)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output check report as structured JSON")
	return cmd
}
