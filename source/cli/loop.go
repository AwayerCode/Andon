package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/loop"
	"github.com/AwayerCode/Andon/source/shared"
)

// NewLoopCommand creates the `andon loop <design|implement|verify>` command.
func NewLoopCommand() *cobra.Command {
	var (
		once         bool
		dryRun       bool
		jsonOut      bool
		agentCmd     string
		interval     time.Duration
		claimTimeout time.Duration
	)

	cmd := &cobra.Command{
		Use:          "loop <design|implement|verify>",
		Short:        "Run an independent single-role Loop (claim -> invoke Runtime with ANDON_ROLE -> verify online outcome -> release)",
		SilenceUsage: true,
		Args:         cobra.ExactArgs(1),
		Example: strings.Trim(`
  andon loop design --once
  andon loop implement --interval 30s --claim-timeout 30m
  andon loop verify --dry-run`, "\n"),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) != 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return github.ClaimRoles, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			role := strings.ToLower(strings.TrimSpace(args[0]))
			if _, ok := github.StatusForRole(role); !ok {
				return fmt.Errorf("[andon-loop] invalid role %q (expected one of: %s)", args[0], strings.Join(github.ClaimRoles, ", "))
			}
			if cmd.Flags().Changed("interval") && interval <= 0 {
				return fmt.Errorf("[andon-loop] --interval must be > 0, got %s", interval)
			}
			if cmd.Flags().Changed("claim-timeout") && claimTimeout <= 0 {
				return fmt.Errorf("[andon-loop] --claim-timeout must be > 0, got %s", claimTimeout)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}

			opts := loop.Options{
				Config:        cfg,
				Role:          role,
				ExplicitAgent: agentCmd,
				Once:          once,
				DryRun:        dryRun,
				JSONOut:       jsonOut,
				Stdout:        cmd.OutOrStdout(),
				Stderr:        cmd.ErrOrStderr(),
			}
			if cmd.Flags().Changed("interval") {
				opts.Interval = interval
			}
			if cmd.Flags().Changed("claim-timeout") {
				opts.ClaimTimeout = claimTimeout
			}

			runner, err := loop.NewRunner(opts)
			if err != nil {
				return fmt.Errorf("[andon-loop] %w", err)
			}
			if err := runner.Run(cmd.Context()); err != nil {
				return fmt.Errorf("[andon-loop] %w", err)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&once, "once", false, "Run a single poll/claim/execute cycle and exit")
	cmd.Flags().DurationVar(&interval, "interval", shared.DefaultLoopInterval, "Poll interval between cycles (e.g. 30s)")
	cmd.Flags().DurationVar(&claimTimeout, "claim-timeout", shared.DefaultClaimTimeout, "Stale claim timeout before another Loop may reclaim (e.g. 30m)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Query live GitHub state and print eligible candidates as JSON without claiming or running")
	cmd.Flags().StringVar(&agentCmd, "agent", "", "External Agent Runtime command override (defaults to ANDON_AGENT, andon.yaml loops.<role>, or PATH auto-detect)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output cycle results as structured JSON")

	return cmd
}
