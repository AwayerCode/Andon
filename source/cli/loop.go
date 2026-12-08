package cli

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/loop"
	"github.com/AwayerCode/Andon/source/shared"
)

type loopDryRunOutput struct {
	Role       string `json:"role"`
	WorkerID   string `json:"workerId"`
	TargetTask string `json:"targetTask"`
	// Transitional compatibility field retained until #152 updates tests and #154 removes it.
	TargetStatus string `json:"targetStatus"`
	DryRun       bool   `json:"dryRun"`
	Action       string `json:"action"`
	Candidates   []int  `json:"candidates,omitempty"`
	Runtime      string `json:"runtime,omitempty"`
}

// NewLoopCommand creates the `andon loop <design|implement|verify>` command.
func NewLoopCommand() *cobra.Command {
	var (
		once     bool
		dryRun   bool
		jsonOut  bool
		agentCmd string
		interval time.Duration
	)

	cmd := &cobra.Command{
		Use:          "loop <design|implement|verify>",
		Short:        "Run an independent single-role Loop against orthogonal task::* x status::* state",
		SilenceUsage: true,
		Args:         cobra.ExactArgs(1),
		Example: strings.Trim(`
  andon loop design --once
  andon loop implement --interval 30s
  andon loop verify --dry-run`, "\n"),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) != 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return shared.ManagedSkillRoles, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			role := strings.ToLower(strings.TrimSpace(args[0]))
			targetTask, ok := github.TaskForRole(role)
			if !ok {
				return fmt.Errorf("[andon-loop] invalid role %q (expected one of: %s)", args[0], strings.Join(shared.ManagedSkillRoles, ", "))
			}
			if cmd.Flags().Changed("interval") && interval <= 0 {
				return fmt.Errorf("[andon-loop] --interval must be > 0, got %s", interval)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}

			if dryRun {
				issues, _, err := github.ListOpenIssuesAndPRs(cmd.Context(), cfg)
				if err != nil {
					return fmt.Errorf("[andon-loop] %w", err)
				}
				cands := loop.SelectTaskCandidates(cfg, issues, targetTask)
				candNums := make([]int, 0, len(cands))
				for _, c := range cands {
					candNums = append(candNums, c.Number)
				}

				// Transitional compatibility: keep targetStatus and legacy status::<role> dry-run matching
				// until #152 migrates CLI tests and #154 deletes transitional legacy label exports.
				legacyStatus, _ := github.StatusForRole(role)
				for _, iss := range issues {
					if strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED") || cfg.IsIssueExempt(iss.LabelNames()) {
						continue
					}
					if slices.Contains(candNums, iss.Number) {
						continue
					}
					if dl := github.ParseDataLabels(iss.LabelNames()); dl.Valid() && dl.Status == legacyStatus && dl.Claim == "" {
						candNums = append(candNums, iss.Number)
					}
				}
				sort.Ints(candNums)

				runtimeDisplay := ""
				if spec, specErr := loop.ResolveRuntime(cfg, agentCmd, role, nil, nil); specErr == nil {
					runtimeDisplay = spec.Display()
				} else {
					runtimeDisplay = specErr.Error()
				}

				return shared.WriteJSON(cmd.OutOrStdout(), loopDryRunOutput{
					Role:         role,
					WorkerID:     loop.GenerateWorkerID(role),
					TargetTask:   targetTask,
					TargetStatus: legacyStatus,
					DryRun:       true,
					Action:       "dry-run",
					Candidates:   candNums,
					Runtime:      runtimeDisplay,
				})
			}

			opts := loop.Options{
				RepoRoot:      cfg.RepoRoot,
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
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Query live GitHub state and print eligible candidates as JSON without claiming or running")
	cmd.Flags().StringVar(&agentCmd, "agent", "", "External Agent Runtime command override (defaults to ANDON_AGENT, andon.yaml loops.<role>, or PATH auto-detect)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output cycle results as structured JSON")

	return cmd
}
