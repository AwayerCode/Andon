package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewInitCommand creates the `andon init` command.
func NewInitCommand() *cobra.Command {
	var (
		opts    workspace.OnboardOptions
		jsonOut bool
	)

	cmd := &cobra.Command{
		Use:          "init",
		Short:        "Initialize Andon onboarding assets in the current repo (andon.yaml / .agents/hooks.json / .agents/skills/andon-*)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon init\n  andon init --with-board --target-branch main --json\n  andon init --dry-run",
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := workspace.Onboard(cmd.Context(), opts)
			if err != nil {
				return fmt.Errorf("[andon-init] %w", err)
			}
			if opts.DryRun || jsonOut {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			printOnboardSummary(cmd.OutOrStdout(), res)
			return nil
		},
	}

	cmd.Flags().StringVar(&opts.TargetBranch, "target-branch", "", "Set pr.targetBranch (auto-detects origin/HEAD, falling back to current branch or main)")
	cmd.Flags().BoolVar(&opts.WithBoard, "with-board", false, "Enable the board configuration block in generated andon.yaml")
	cmd.Flags().BoolVar(&opts.NoSkills, "no-skills", false, "Skip installing project-level .agents/skills/andon-* skills")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Force overwrite existing andon.yaml, conflicting andon-workflow-gate, or modified skills")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview planned writes and merges as JSON without writing to disk")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output onboarding result as structured JSON")

	return cmd
}

func printOnboardSummary(w io.Writer, res *workspace.OnboardResult) {
	fmt.Fprintf(w, "Andon project onboarding complete: %s (targetBranch: %s)\n", res.RepoRoot, res.TargetBranch)
	printFileAction(w, res.Config)
	if res.GitIgnore.Name != "" {
		printFileAction(w, res.GitIgnore)
	}
	printFileAction(w, res.Hooks)
	if res.Skills != nil {
		for _, item := range res.Skills.Items {
			fmt.Fprintf(w, "  %-9s %s (%s)\n", item.Status, item.Name, item.Path)
		}
	} else if res.NoSkills {
		fmt.Fprintf(w, "  %-9s %s\n", workspace.StatusSkipped, ".agents/skills/andon-* (--no-skills)")
	}
}

func printFileAction(w io.Writer, a workspace.FileAction) {
	if a.Detail != "" {
		fmt.Fprintf(w, "  %-9s %s (%s) — %s\n", a.Status, a.Name, a.Path, a.Detail)
		return
	}
	fmt.Fprintf(w, "  %-9s %s (%s)\n", a.Status, a.Name, a.Path)
}
