package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewClearCommand creates the `andon clear` command.
func NewClearCommand() *cobra.Command {
	var (
		opts    workspace.ClearOptions
		jsonOut bool
	)

	cmd := &cobra.Command{
		Use:          "clear",
		Short:        "Remove project-local Andon assets (andon.yaml, andon-workflow-gate hook, and 3 andon-* role skills)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon clear\n  andon clear --dry-run\n  andon clear --json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := workspace.Clear(opts)
			if err != nil {
				return fmt.Errorf("[andon-clear] %w", err)
			}
			if opts.DryRun || jsonOut {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			printClearSummary(cmd.OutOrStdout(), res)
			return nil
		},
	}

	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview planned removals as JSON without modifying disk")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output cleanup result as structured JSON")

	return cmd
}

func printClearSummary(w io.Writer, res *workspace.ClearResult) {
	fmt.Fprintf(w, "Andon project cleanup complete: %s\n", res.RepoRoot)
	printFileAction(w, res.Config)
	printFileAction(w, res.Hooks)
	for _, ig := range res.Ignore {
		printFileAction(w, ig)
	}
	if res.Skills != nil {
		for _, item := range res.Skills.Items {
			fmt.Fprintf(w, "  %-9s %s (%s)\n", item.Status, item.Name, item.Path)
		}
	}
}
