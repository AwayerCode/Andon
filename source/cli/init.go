package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

// NewInitCommand creates the `andon init` command.
func NewInitCommand() *cobra.Command {
	var (
		opts           workspace.OnboardOptions
		ignoreFlag     string
		designCount    int
		implementCount int
		verifyCount    int
		jsonOut        bool
		yes            bool
	)

	cmd := &cobra.Command{
		Use:          "init",
		Short:        "Initialize Andon onboarding assets in the current repo (andon.yaml / .agents/hooks.json / .agents/skills/andon-*)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon init\n  andon init --yes\n  andon init --ignore=exclude --yes\n  andon init --target-branch dev --implement-count 2 --json\n  andon init --dry-run",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ignoreMode, err := workspace.ParseIgnoreMode(ignoreFlag)
			if err != nil {
				return fmt.Errorf("[andon-init] %w", err)
			}
			opts.Ignore = ignoreMode

			if cmd.Flags().Changed("design-count") || cmd.Flags().Changed("implement-count") || cmd.Flags().Changed("verify-count") {
				loopsCfg := workspace.DefaultInitLoopsConfig()
				if opts.Loops != nil {
					loopsCfg = *opts.Loops
				}
				if cmd.Flags().Changed("design-count") {
					if designCount < 0 {
						return fmt.Errorf("[andon-init] --design-count must be >= 0, got %d", designCount)
					}
					v := designCount
					loopsCfg.Design.Count = &v
				}
				if cmd.Flags().Changed("implement-count") {
					if implementCount < 0 {
						return fmt.Errorf("[andon-init] --implement-count must be >= 0, got %d", implementCount)
					}
					v := implementCount
					loopsCfg.Implement.Count = &v
				}
				if cmd.Flags().Changed("verify-count") {
					if verifyCount < 0 {
						return fmt.Errorf("[andon-init] --verify-count must be >= 0, got %d", verifyCount)
					}
					v := verifyCount
					loopsCfg.Verify.Count = &v
				}
				opts.Loops = &loopsCfg
			}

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
					wizardInput := collectInitWizardInput(cmd.Context(), plan.RepoRoot, opts)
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
					opts.ReworkLimit = wizRes.ReworkLimit
					loopsCfg := wizRes.Loops
					opts.Loops = &loopsCfg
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
	cmd.Flags().IntVar(&designCount, "design-count", -1, "Set loops.design.count for `andon auto` startup (>= 0; default 1)")
	cmd.Flags().IntVar(&implementCount, "implement-count", -1, "Set loops.implement.count for `andon auto` startup (>= 0; default 1)")
	cmd.Flags().IntVar(&verifyCount, "verify-count", -1, "Set loops.verify.count for `andon auto` startup (>= 0; default 1)")
	cmd.Flags().BoolVar(&opts.NoSkills, "no-skills", false, "Skip installing project-level .agents/skills/andon-* skills")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Force overwrite existing andon.yaml, conflicting andon-workflow-gate, or modified skills")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview planned writes and merges as JSON without writing to disk")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output onboarding result as structured JSON")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip the interactive setup wizard and write defaults non-interactively")

	return cmd
}

func collectInitWizardInput(ctx context.Context, repoRoot string, opts workspace.OnboardOptions) InitWizardInput {
	branches := workspace.DetectBranches(ctx, repoRoot, opts.TargetBranch)
	agents := workspace.DetectAgents(workspace.InitDetectDeps{})
	var initialCfg *shared.Config
	if opts.Loops != nil {
		initialCfg = &shared.Config{
			Branches: shared.BranchesConfig{
				Dev:  branches.DefaultDev,
				Prod: branches.DefaultProd,
			},
			ReworkLimit: opts.ReworkLimit,
			Loops:       *opts.Loops,
		}
	}

	return InitWizardInput{
		RepoRoot: repoRoot,
		Branches: branches,
		Agents:   agents,
		Models:   make(map[string][]workspace.ModelOption),
		FetchModels: func(agentName string) []workspace.ModelOption {
			return workspace.DetectAgentModels(ctx, agentName, workspace.InitDetectDeps{})
		},
		Ignore:        opts.Ignore,
		NoSkills:      opts.NoSkills,
		InitialConfig: initialCfg,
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
