package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/tui"
)

var (
	boardRunnerMu     sync.RWMutex
	boardRunner       = tui.Run
	customBoardRunner bool
)

// SetBoardRunnerForTest overrides the TUI board runner (used by unit tests) and returns a restore func.
func SetBoardRunnerForTest(fn func(context.Context, tui.Options) error) func() {
	boardRunnerMu.Lock()
	prev := boardRunner
	prevCustom := customBoardRunner
	if fn == nil {
		boardRunner = tui.Run
		customBoardRunner = false
	} else {
		boardRunner = fn
		customBoardRunner = true
	}
	boardRunnerMu.Unlock()
	return func() {
		boardRunnerMu.Lock()
		boardRunner = prev
		customBoardRunner = prevCustom
		boardRunnerMu.Unlock()
	}
}

func currentBoardRunner() (func(context.Context, tui.Options) error, bool) {
	boardRunnerMu.RLock()
	fn := boardRunner
	custom := customBoardRunner
	boardRunnerMu.RUnlock()
	return fn, custom
}

// NewBoardCommand creates the read-only `andon board` 2-tab TUI command (Tasks | Design).
func NewBoardCommand() *cobra.Command {
	var (
		reworkLimit     int
		refreshInterval time.Duration
	)

	cmd := &cobra.Command{
		Use:          "board",
		Short:        "Open the read-only 2-tab TUI (Tasks | Design) without spawning local Agents",
		SilenceUsage: true,
		Example: strings.Trim(`
  andon board
  andon board --rework-limit 5
  andon board --refresh 30s`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("rework-limit") && reworkLimit <= 0 {
				return fmt.Errorf("[andon-board] --rework-limit must be >= 1, got %d", reworkLimit)
			}
			if cmd.Flags().Changed("refresh") && refreshInterval < 0 {
				return fmt.Errorf("[andon-board] --refresh must be >= 0, got %s", refreshInterval)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("rework-limit") {
				reworkLimit = cfg.EffectiveReworkLimit()
			}

			return launchDataBoard(cmd.Context(), "andon-board", cfg, reworkLimit, 0, refreshInterval, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}

	cmd.Flags().IntVar(&reworkLimit, "rework-limit", shared.DefaultReworkLimit, "Maximum online REQUEST_CHANGES rounds before blocking on status::block")
	cmd.Flags().DurationVar(&refreshInterval, "refresh", 0, "Optional auto-refresh interval (e.g. 30s; 0 disables auto-refresh, press r to refresh manually)")

	return cmd
}

func launchDataBoard(
	ctx context.Context,
	cmdTag string,
	cfg *shared.Config,
	reworkLimit int,
	_ time.Duration,
	refreshInterval time.Duration,
	in io.Reader,
	out io.Writer,
) error {
	runner, isCustom := currentBoardRunner()
	if !isCustom && !isInteractiveTerminal(in, out) {
		return fmt.Errorf("[%s] interactive terminal (TTY) required for TUI board (use `andon status` or `andon status --json` for non-interactive output)", cmdTag)
	}

	opts := tui.Options{
		Config:          cfg,
		Loader:          tui.NewGitHubSnapshotLoader(cfg, reworkLimit),
		Actions:         tui.NewGitHubTaskActions(cfg),
		DesignLoader:    tui.NewDesignLoader(cfg.RepoRoot, ""),
		Team:            nil,
		ReworkLimit:     reworkLimit,
		RefreshInterval: refreshInterval,
		Context:         ctx,
		Input:           in,
		Output:          out,
	}
	if err := runner(ctx, opts); err != nil {
		return fmt.Errorf("[%s] %w", cmdTag, err)
	}
	return nil
}
