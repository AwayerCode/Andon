package cli

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/auto"
	"github.com/AwayerCode/Andon/source/shared"
)

// NewAutoCommand creates the `andon auto` live TUI whiteboard command.
func NewAutoCommand() *cobra.Command {
	var (
		agentCmd     string
		parallel     int
		interval     time.Duration
		maxRounds    int
		stageTimeout time.Duration
		autoClose    bool
		dryRun       bool
		demo         bool
		compact      bool
		menubar      = runtime.GOOS == "darwin"
	)

	cmd := &cobra.Command{
		Use:   "auto",
		Short: "Open the live Andon TUI task whiteboard with real-time GitHub refresh and manual/auto dispatch",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if parallel <= 0 {
				return fmt.Errorf("[andon-auto] --parallel must be >= 1, got %d", parallel)
			}
			if interval < 5*time.Second {
				return fmt.Errorf("[andon-auto] --interval must be >= 5s, got %s", interval)
			}
			if maxRounds <= 0 {
				return fmt.Errorf("[andon-auto] --max-rounds must be >= 1, got %d", maxRounds)
			}
			if stageTimeout < time.Minute {
				return fmt.Errorf("[andon-auto] --stage-timeout must be >= 1m, got %s", stageTimeout)
			}

			if demo {
				opts := auto.NewDemoBoardOptions(parallel, autoClose)
				opts.Interval = interval
				opts.MaxRounds = maxRounds
				opts.StageTimeout = stageTimeout
				opts.Compact = compact
				opts.Menubar = menubar
				return auto.RunBoard(cmd.Context(), opts)
			}

			if !dryRun && !isInteractiveTerminal(cmd.InOrStdin(), cmd.OutOrStdout()) {
				return fmt.Errorf("[andon-auto] interactive TUI requires a TTY; use 'andon status' for a read-only summary or 'andon auto --dry-run' for JSON")
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}

			// Inherit defaults from andon.yaml `auto` section unless explicitly overridden on the CLI.
			if !cmd.Flags().Changed("parallel") && cfg.Auto.Parallel > 0 {
				parallel = cfg.Auto.Parallel
			}
			if !cmd.Flags().Changed("interval") && cfg.Auto.Interval != "" {
				if d, parseErr := time.ParseDuration(cfg.Auto.Interval); parseErr == nil && d >= 5*time.Second {
					interval = d
				}
			}
			if !cmd.Flags().Changed("max-rounds") && cfg.Auto.MaxRounds > 0 {
				maxRounds = cfg.Auto.MaxRounds
			}
			if !cmd.Flags().Changed("stage-timeout") && cfg.Auto.StageTimeout != "" {
				if d, parseErr := time.ParseDuration(cfg.Auto.StageTimeout); parseErr == nil && d >= time.Minute {
					stageTimeout = d
				}
			}
			if !cmd.Flags().Changed("close") {
				autoClose = cfg.Auto.AutoCloseEnabled()
			}

			agent, agentErr := auto.ResolveStageAgent(cfg, agentCmd, "", nil, nil)
			if dryRun {
				snap, err := auto.Scan(cmd.Context(), cfg, maxRounds)
				if err != nil {
					return fmt.Errorf("[andon-auto] %w", err)
				}
				planned := auto.PlanDispatch(snap.Items, nil, nil, parallel, autoClose)
				agentNote := agent.Display()
				if agentErr != nil {
					agentNote = agentErr.Error()
				}
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"dryRun":       true,
					"targetBranch": snap.TargetBranch,
					"agent":        agentNote,
					"maxParallel":  parallel,
					"autoClose":    autoClose,
					"items":        snap.Items,
					"planned":      planned,
					"warnings":     snap.Warnings,
				})
			}

			var agentErrMsg string
			if agentErr != nil {
				agentErrMsg = agentErr.Error()
			}
			return auto.RunBoard(cmd.Context(), auto.BoardOptions{
				Config:        cfg,
				Agent:         agent,
				ExplicitAgent: agentCmd,
				AgentErr:      agentErrMsg,
				MaxParallel:   parallel,
				Interval:      interval,
				AutoClose:     autoClose,
				MaxRounds:     maxRounds,
				StageTimeout:  stageTimeout,
				StartAuto:     false,
				Compact:       compact,
				Menubar:       menubar,
			})
		},
	}

	cmd.Flags().StringVar(&agentCmd, "agent", "", "Headless agent CLI command receiving task packets on stdin (defaults to ANDON_AGENT or auto-detected claude/codex/agy)")
	cmd.Flags().IntVar(&parallel, "parallel", auto.DefaultParallel, "Maximum concurrent workers")
	cmd.Flags().DurationVar(&interval, "interval", auto.DefaultInterval, "GitHub live refresh interval")
	cmd.Flags().IntVar(&maxRounds, "max-rounds", auto.DefaultMaxRounds, "Maximum review rework rounds before marking an Issue blocked")
	cmd.Flags().DurationVar(&stageTimeout, "stage-timeout", auto.DefaultStageTimeout, "Per-stage watchdog timeout circuit breaker (minimum 1m)")
	cmd.Flags().BoolVar(&autoClose, "close", true, "Automatically run 'andon pr close' into the dev branch once APPROVE + CI green (pass --close=false to disable)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Scan live GitHub state and print the dispatch plan as JSON without opening the TUI")
	cmd.Flags().BoolVar(&demo, "demo", false, "Launch the TUI whiteboard with offline simulated Issues/PRs and workers (zero GitHub/LLM calls)")
	cmd.Flags().BoolVar(&compact, "compact", false, "Use vertical compact TUI layout (auto-enabled when terminal width < 76 cols)")
	cmd.Flags().BoolVar(&menubar, "menubar", runtime.GOOS == "darwin", "Attach a merged macOS menu bar status monitor (macOS only; no-op on other platforms)")

	return cmd
}

func isCharDevice(v any) bool {
	f, ok := v.(*os.File)
	if !ok || f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func isInteractiveTerminal(in io.Reader, out io.Writer) bool {
	return isCharDevice(in) && isCharDevice(out)
}
