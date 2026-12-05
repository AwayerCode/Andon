package cli

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/workspace"
)

// NewInitCommand creates the `andon init` command.
func NewInitCommand() *cobra.Command {
	var (
		opts       workspace.OnboardOptions
		ignoreFlag string
		jsonOut    bool
		yes        bool
	)

	cmd := &cobra.Command{
		Use:          "init",
		Short:        "Initialize Andon onboarding assets in the current repo (andon.yaml / .agents/hooks.json / .agents/skills/andon-*)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon init\n  andon init --yes\n  andon init --ignore=exclude --yes\n  andon init --with-board --target-branch dev --json\n  andon init --dry-run",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ignoreMode, err := workspace.ParseIgnoreMode(ignoreFlag)
			if err != nil {
				return fmt.Errorf("[andon-init] %w", err)
			}
			opts.Ignore = ignoreMode

			if !opts.DryRun && !jsonOut && !yes && isInteractiveTerminal(cmd.InOrStdin(), cmd.OutOrStdout()) {
				// Run dry-run preflight before launching the interactive wizard so invalid hooks/conflicts abort early.
				planOpts := opts
				planOpts.DryRun = true
				plan, err := workspace.Onboard(cmd.Context(), planOpts)
				if err != nil {
					return fmt.Errorf("[andon-init] %w", err)
				}
				if len(plan.Conflicts) > 0 {
					// Delegate to Onboard to return the standard conflict error message without partial writes.
					_, conflictErr := workspace.Onboard(cmd.Context(), opts)
					return fmt.Errorf("[andon-init] %w", conflictErr)
				}
				if plan.Config.Status == workspace.StatusCreated || plan.Config.Status == workspace.StatusUpdated {
					wizardInput := collectInitWizardInput(cmd.Context(), plan.RepoRoot, opts, plan.BoardOwner)
					wizRes, err := runInitWizard(cmd.InOrStdin(), cmd.OutOrStdout(), wizardInput)
					if err != nil {
						return fmt.Errorf("[andon-init] %w", err)
					}
					if wizRes.Cancelled || !wizRes.Confirmed {
						fmt.Fprintln(cmd.OutOrStdout(), "Andon init cancelled; no files were written.")
						return nil
					}
					opts.TargetBranch = wizRes.DevBranch
					opts.ProdBranch = wizRes.ProdBranch
					autoCfg := wizRes.Auto
					opts.Auto = &autoCfg
					opts.Ignore = wizRes.Ignore
				}
			}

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

	cmd.Flags().StringVar(&opts.TargetBranch, "target-branch", "", "Set branches.dev / pr.targetBranch (auto-detects origin/HEAD, falling back to current branch or main)")
	cmd.Flags().StringVar(&ignoreFlag, "ignore", string(workspace.IgnoreModeGitignore), "Where to write local Andon asset ignore rules: gitignore | exclude | none")
	cmd.Flags().BoolVar(&opts.WithBoard, "with-board", false, "Enable the board configuration block in generated andon.yaml")
	cmd.Flags().BoolVar(&opts.NoSkills, "no-skills", false, "Skip installing project-level .agents/skills/andon-* skills")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Force overwrite existing andon.yaml, conflicting andon-workflow-gate, or modified skills")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview planned writes and merges as JSON without writing to disk")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output onboarding result as structured JSON")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip the interactive setup wizard and write defaults non-interactively")

	return cmd
}

func collectInitWizardInput(ctx context.Context, repoRoot string, opts workspace.OnboardOptions, boardOwner string) InitWizardInput {
	branches := workspace.DetectBranches(ctx, repoRoot, opts.TargetBranch)
	agents := workspace.DetectAgents(workspace.InitDetectDeps{})
	models := make(map[string][]workspace.ModelOption, len(agents))

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for _, a := range agents {
		if !a.Installed {
			continue
		}
		agentName := a.Name
		wg.Add(1)
		go func() {
			defer wg.Done()
			fetched := workspace.DetectAgentModels(ctx, agentName, workspace.InitDetectDeps{})
			mu.Lock()
			models[agentName] = fetched
			mu.Unlock()
		}()
	}
	wg.Wait()

	return InitWizardInput{
		RepoRoot:   repoRoot,
		Branches:   branches,
		Agents:     agents,
		Models:     models,
		Ignore:     opts.Ignore,
		WithBoard:  opts.WithBoard,
		BoardOwner: boardOwner,
		NoSkills:   opts.NoSkills,
	}
}

func printOnboardSummary(w io.Writer, res *workspace.OnboardResult) {
	fmt.Fprintf(w, "Andon project onboarding complete: %s (targetBranch: %s)\n", res.RepoRoot, res.TargetBranch)
	printFileAction(w, res.Config)
	if res.Ignore != nil {
		printFileAction(w, *res.Ignore)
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
