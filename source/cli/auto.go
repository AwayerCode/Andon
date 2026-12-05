package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/menubar"
	"github.com/AwayerCode/Andon/source/ui/tui"
)

// NewAutoCommand creates the `andon auto` live TUI whiteboard command.
func NewAutoCommand() *cobra.Command {
	var (
		agentCmd      string
		parallel      int
		interval      time.Duration
		maxRounds     int
		stageTimeout  time.Duration
		idleTimeout   time.Duration
		autoClose     bool
		dryRun        bool
		demo          bool
		compact       bool
		enableMenubar = runtime.GOOS == "darwin"
	)

	cmd := &cobra.Command{
		Use:   "auto",
		Short: "Open the live Andon TUI task whiteboard with real-time GitHub refresh and manual/auto dispatch",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stageTimeoutExplicit := cmd.Flags().Changed("stage-timeout")
			idleTimeoutExplicit := cmd.Flags().Changed("idle-timeout")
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
			if idleTimeout < 30*time.Second {
				return fmt.Errorf("[andon-auto] --idle-timeout must be >= 30s, got %s", idleTimeout)
			}

			if demo {
				opts := pipeline.NewDemoControllerOptions(parallel, autoClose)
				opts.Interval = interval
				opts.MaxRounds = maxRounds
				if stageTimeoutExplicit {
					opts.StageTimeout = stageTimeout
					opts.StageTimeoutExplicit = true
				}
				if idleTimeoutExplicit {
					opts.IdleTimeout = idleTimeout
					opts.IdleTimeoutExplicit = true
				}
				ctrl := pipeline.NewController(cmd.Context(), opts)
				defer ctrl.Close()
				return menubar.Run(cmd.Context(), ctrl, menubar.Options{
					Enabled:   enableMenubar,
					DevBranch: configuredDevBranch(opts.Config),
				}, func(runCtx context.Context) error {
					return tui.Run(runCtx, ctrl, tui.Options{
						Compact:    compact,
						AgentLabel: opts.Agent.ShortLabel(),
					})
				})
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
			if !cmd.Flags().Changed("close") {
				autoClose = cfg.Auto.AutoCloseEnabled()
			}
			var effectiveStageTimeout time.Duration
			if stageTimeoutExplicit {
				effectiveStageTimeout = stageTimeout
			}
			var effectiveIdleTimeout time.Duration
			if idleTimeoutExplicit {
				effectiveIdleTimeout = idleTimeout
			}

			agent, agentErr := pipeline.ResolveStageAgent(cfg, agentCmd, "", nil, nil)
			if dryRun {
				autoCloseCopy := autoClose
				snap, err := pipeline.Scan(cmd.Context(), cfg, pipeline.ScanOptions{
					MaxRounds: maxRounds,
					AutoClose: &autoCloseCopy,
				})
				if err != nil {
					return fmt.Errorf("[andon-auto] %w", err)
				}
				planned := pipeline.PlanDispatch(snap.Tasks, nil, nil, parallel, autoClose)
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
					"tasks":        snap.Tasks,
					"planned":      planned,
					"warnings":     snap.Warnings,
				})
			}

			var agentErrMsg string
			if agentErr != nil {
				agentErrMsg = agentErr.Error()
			}
			autoCloseCopy := autoClose
			ctrl := pipeline.NewController(cmd.Context(), pipeline.ControllerOptions{
				Config:               cfg,
				Agent:                agent,
				ExplicitAgent:        agentCmd,
				MaxParallel:          parallel,
				Interval:             interval,
				AutoClose:            &autoCloseCopy,
				MaxRounds:            maxRounds,
				StageTimeout:         effectiveStageTimeout,
				StageTimeoutExplicit: stageTimeoutExplicit,
				IdleTimeout:          effectiveIdleTimeout,
				IdleTimeoutExplicit:  idleTimeoutExplicit,
			})
			defer ctrl.Close()

			return menubar.Run(cmd.Context(), ctrl, menubar.Options{
				Enabled:   enableMenubar,
				DevBranch: configuredDevBranch(cfg),
			}, func(runCtx context.Context) error {
				return tui.Run(runCtx, ctrl, tui.Options{
					Compact:    compact,
					AgentLabel: agent.ShortLabel(),
					AgentErr:   agentErrMsg,
				})
			})
		},
	}

	cmd.Flags().StringVar(&agentCmd, "agent", "", "Headless agent CLI command receiving task packets on stdin (defaults to ANDON_AGENT or auto-detected agy/claude/codex)")
	cmd.Flags().IntVar(&parallel, "parallel", pipeline.DefaultParallel, "Maximum concurrent workers")
	cmd.Flags().DurationVar(&interval, "interval", pipeline.DefaultInterval, "GitHub live refresh interval")
	cmd.Flags().IntVar(&maxRounds, "max-rounds", pipeline.DefaultMaxRounds, "Maximum review rework rounds before marking an Issue blocked")
	cmd.Flags().DurationVar(&stageTimeout, "stage-timeout", pipeline.DefaultStageTimeout, "Per-stage wall-clock ceiling override (minimum 1m; defaults: design=10m, implement=25m, rework=15m, verify=10m, close=5m)")
	cmd.Flags().DurationVar(&idleTimeout, "idle-timeout", pipeline.DefaultIdleTimeout, "Worker idle-stall watchdog threshold with no output activity (minimum 30s)")
	cmd.Flags().BoolVar(&autoClose, "close", true, "Automatically run 'andon pr close' into the dev branch once APPROVE + CI green (pass --close=false to disable)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Scan live GitHub state and print the dispatch plan as JSON without opening the TUI")
	cmd.Flags().BoolVar(&demo, "demo", false, "Launch the TUI whiteboard with offline simulated Issues/PRs and workers (zero GitHub/LLM calls)")
	cmd.Flags().BoolVar(&compact, "compact", false, "Use vertical compact TUI layout (auto-enabled when terminal width < 76 cols)")
	cmd.Flags().BoolVar(&enableMenubar, "menubar", runtime.GOOS == "darwin", "Attach a merged macOS menu bar status monitor (macOS only; no-op on other platforms)")

	return cmd
}

func configuredDevBranch(cfg *shared.Config) string {
	if cfg == nil {
		return ""
	}
	if s := strings.TrimSpace(cfg.Branches.Dev); s != "" {
		return s
	}
	return strings.TrimSpace(cfg.PR.TargetBranch)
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
