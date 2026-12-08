package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

// NewSetupCommand creates the `andon setup` command.
func NewSetupCommand() *cobra.Command {
	var (
		opts           workspace.SetupOptions
		ignoreFlag     string
		designCount    int
		implementCount int
		verifyCount    int
		jsonOut        bool
	)

	cmd := &cobra.Command{
		Use:          "setup",
		Short:        "Interactively reconfigure andon.yaml and ignore rules without modifying hooks or skills",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Example:      "  andon setup\n  andon setup --target-branch dev --prod-branch main\n  andon setup --rework-limit 5 --implement-count 2 --ignore=exclude\n  andon setup --dry-run\n  andon setup --json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("ignore") {
				if strings.TrimSpace(ignoreFlag) == "" {
					return fmt.Errorf("[andon-setup] invalid --ignore value %q (supported: gitignore, exclude, none)", ignoreFlag)
				}
				ignoreMode, err := workspace.ParseIgnoreMode(ignoreFlag)
				if err != nil {
					return fmt.Errorf("[andon-setup] %w", err)
				}
				opts.Ignore = ignoreMode
			}
			if cmd.Flags().Changed("rework-limit") && opts.ReworkLimit < 1 {
				return fmt.Errorf("[andon-setup] --rework-limit must be >= 1, got %d", opts.ReworkLimit)
			}
			if cmd.Flags().Changed("design-count") {
				if designCount < 0 {
					return fmt.Errorf("[andon-setup] --design-count must be >= 0, got %d", designCount)
				}
				v := designCount
				opts.DesignCount = &v
			}
			if cmd.Flags().Changed("implement-count") {
				if implementCount < 0 {
					return fmt.Errorf("[andon-setup] --implement-count must be >= 0, got %d", implementCount)
				}
				v := implementCount
				opts.ImplementCount = &v
			}
			if cmd.Flags().Changed("verify-count") {
				if verifyCount < 0 {
					return fmt.Errorf("[andon-setup] --verify-count must be >= 0, got %d", verifyCount)
				}
				v := verifyCount
				opts.VerifyCount = &v
			}

			if !opts.DryRun && !jsonOut && isInteractiveTerminal(cmd.InOrStdin(), cmd.OutOrStdout()) {
				planOpts := opts
				planOpts.DryRun = true
				plan, err := workspace.Setup(cmd.Context(), planOpts)
				if err != nil {
					return fmt.Errorf("[andon-setup] %w", err)
				}

				cfg, err := shared.LoadConfigFromFile(plan.RepoRoot, filepath.Join(plan.RepoRoot, "andon.yaml"))
				if err != nil {
					return fmt.Errorf("[andon-setup] %w", err)
				}
				cfgCopy := *cfg
				if s := strings.TrimSpace(opts.TargetBranch); s != "" {
					cfgCopy.Branches.Dev = s
				}
				if s := strings.TrimSpace(opts.ProdBranch); s != "" {
					cfgCopy.Branches.Prod = s
				}
				if opts.ReworkLimit > 0 {
					cfgCopy.ReworkLimit = opts.ReworkLimit
				}
				if opts.DesignCount != nil {
					v := *opts.DesignCount
					cfgCopy.Loops.Design.Count = &v
				}
				if opts.ImplementCount != nil {
					v := *opts.ImplementCount
					cfgCopy.Loops.Implement.Count = &v
				}
				if opts.VerifyCount != nil {
					v := *opts.VerifyCount
					cfgCopy.Loops.Verify.Count = &v
				}

				wizardInput := collectSetupWizardInput(cmd.Context(), plan.RepoRoot, &cfgCopy, plan.IgnoreMode)
				wizRes, err := runInitWizard(cmd.InOrStdin(), cmd.OutOrStdout(), wizardInput)
				if err != nil {
					return fmt.Errorf("[andon-setup] %w", err)
				}
				if wizRes.Cancelled || !wizRes.Confirmed {
					fmt.Fprintln(cmd.OutOrStdout(), "Andon setup cancelled; no files were written.")
					return nil
				}

				opts.TargetBranch = wizRes.DevBranch
				opts.ProdBranch = wizRes.ProdBranch
				opts.ReworkLimit = wizRes.ReworkLimit
				loopsCfg := wizRes.Loops
				opts.Loops = &loopsCfg
				opts.DesignCount = nil
				opts.ImplementCount = nil
				opts.VerifyCount = nil
				opts.Ignore = wizRes.Ignore
			}

			res, err := workspace.Setup(cmd.Context(), opts)
			if err != nil {
				return fmt.Errorf("[andon-setup] %w", err)
			}
			if opts.DryRun || jsonOut {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			printSetupSummary(cmd.OutOrStdout(), res)
			return nil
		},
	}

	cmd.Flags().StringVar(&opts.TargetBranch, "target-branch", "", "Override branches.dev (and coupled pr.targetBranch)")
	cmd.Flags().StringVar(&opts.ProdBranch, "prod-branch", "", "Override branches.prod")
	cmd.Flags().IntVar(&opts.ReworkLimit, "rework-limit", 0, "Override reworkLimit (minimum 1)")
	cmd.Flags().IntVar(&designCount, "design-count", -1, "Override loops.design.count (>= 0; 0 disables auto startup)")
	cmd.Flags().IntVar(&implementCount, "implement-count", -1, "Override loops.implement.count (>= 0; 0 disables auto startup)")
	cmd.Flags().IntVar(&verifyCount, "verify-count", -1, "Override loops.verify.count (>= 0; 0 disables auto startup)")
	cmd.Flags().StringVar(&ignoreFlag, "ignore", "", "Override where local Andon asset ignore rules are stored: gitignore | exclude | none")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview planned updates as JSON without writing to disk")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output reconfiguration result as structured JSON")

	return cmd
}

func collectSetupWizardInput(ctx context.Context, repoRoot string, cfg *shared.Config, ignoreMode workspace.IgnoreMode) InitWizardInput {
	devHint := ""
	if cfg != nil {
		devHint = cfg.Branches.Dev
	}
	branches := workspace.DetectBranches(ctx, repoRoot, devHint)
	agents := workspace.DetectAgents(workspace.InitDetectDeps{})

	return InitWizardInput{
		RepoRoot: repoRoot,
		Branches: branches,
		Agents:   agents,
		Models:   make(map[string][]workspace.ModelOption),
		FetchModels: func(agentName string) []workspace.ModelOption {
			return workspace.DetectAgentModels(ctx, agentName, workspace.InitDetectDeps{})
		},
		Ignore:        ignoreMode,
		InitialConfig: cfg,
		Mode:          "setup",
	}
}

func printSetupSummary(w io.Writer, res *workspace.SetupResult) {
	fmt.Fprintf(w, "Andon project configuration updated: %s (dev: %s, prod: %s)\n", res.RepoRoot, res.TargetBranch, res.ProdBranch)
	printFileAction(w, res.Config)
	if res.Ignore != nil {
		printFileAction(w, *res.Ignore)
	}
	for _, rm := range res.RemovedIgnore {
		printFileAction(w, rm)
	}
}
