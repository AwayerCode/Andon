package cli

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/loop"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/tui"
)

const autoShutdownTimeout = 15 * time.Second

var (
	autoRunnerMu     sync.RWMutex
	autoRunner       = tui.Run
	customAutoRunner bool
)

// SetAutoRunnerForTest overrides the TUI runner used by `andon auto` (for unit tests)
// and returns a restore function.
func SetAutoRunnerForTest(fn func(context.Context, tui.Options) error) func() {
	autoRunnerMu.Lock()
	prev := autoRunner
	prevCustom := customAutoRunner
	if fn == nil {
		autoRunner = tui.Run
		customAutoRunner = false
	} else {
		autoRunner = fn
		customAutoRunner = true
	}
	autoRunnerMu.Unlock()
	return func() {
		autoRunnerMu.Lock()
		autoRunner = prev
		customAutoRunner = prevCustom
		autoRunnerMu.Unlock()
	}
}

func currentAutoRunner() (func(context.Context, tui.Options) error, bool) {
	autoRunnerMu.RLock()
	fn := autoRunner
	custom := customAutoRunner
	autoRunnerMu.RUnlock()
	return fn, custom
}

// NewAutoCommand creates the `andon auto` single-machine Team controller + 3-tab TUI command.
func NewAutoCommand() *cobra.Command {
	var (
		interval time.Duration
		paused   bool
	)

	cmd := &cobra.Command{
		Use:          "auto",
		Short:        "Run the local multi-role Team controller with the 3-tab TUI (Tasks | Agents | Design)",
		SilenceUsage: true,
		Example: strings.Trim(`
  andon auto
  andon auto --interval 30s
  andon auto --paused`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("interval") && interval <= 0 {
				return fmt.Errorf("[andon-auto] --interval must be > 0, got %s", interval)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}

			runner, isCustom := currentAutoRunner()
			if !isCustom && !isInteractiveTerminal(cmd.InOrStdin(), cmd.OutOrStdout()) {
				return fmt.Errorf("[andon-auto] interactive terminal (TTY) required for `andon auto` TUI (use `andon loop <role>` for headless execution)")
			}

			effectiveInterval := shared.DefaultLoopInterval
			if cmd.Flags().Changed("interval") {
				effectiveInterval = interval
			} else if raw := strings.TrimSpace(cfg.Loops.Default.Interval); raw != "" {
				if parsed, parseErr := time.ParseDuration(raw); parseErr == nil && parsed > 0 {
					effectiveInterval = parsed
				}
			}

			team, err := loop.NewTeam(loop.TeamOptions{
				RepoRoot:    cfg.RepoRoot,
				Config:      cfg,
				Interval:    effectiveInterval,
				StartPaused: paused,
			})
			if err != nil {
				return fmt.Errorf("[andon-auto] %w", err)
			}

			runCtx, cancelRun := context.WithCancel(cmd.Context())
			defer cancelRun()

			teamDone := make(chan struct{})
			go func() {
				defer close(teamDone)
				_ = team.Run(runCtx)
			}()

			reworkLimit := cfg.EffectiveReworkLimit()
			opts := tui.Options{
				Config:          cfg,
				Loader:          tui.NewGitHubSnapshotLoader(cfg, reworkLimit),
				Actions:         tui.NewGitHubTaskActions(cfg),
				DesignLoader:    tui.NewDesignLoader(cfg.RepoRoot, ""),
				Team:            NewTeamController(team),
				ReworkLimit:     reworkLimit,
				RefreshInterval: effectiveInterval,
				Context:         runCtx,
				Input:           cmd.InOrStdin(),
				Output:          cmd.OutOrStdout(),
			}

			runErr := runner(runCtx, opts)

			// Ensure graceful Team shutdown and clean goroutine exit on TUI exit or signal.
			cancelRun()
			shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), autoShutdownTimeout)
			shutdownErr := team.Shutdown(shutdownCtx)
			cancelShutdown()
			<-teamDone

			if runErr != nil {
				return fmt.Errorf("[andon-auto] %w", runErr)
			}
			if shutdownErr != nil {
				return fmt.Errorf("[andon-auto] team shutdown: %w", shutdownErr)
			}
			return nil
		},
	}

	cmd.Flags().DurationVar(&interval, "interval", shared.DefaultLoopInterval, "GitHub poll interval for Team dispatch and TUI refresh (e.g. 30s)")
	cmd.Flags().BoolVar(&paused, "paused", false, "Start all local Team members in paused state without dispatching new tasks")

	return cmd
}

type teamControllerAdapter struct {
	team *loop.Team
}

// NewTeamController wraps *loop.Team as an abstract tui.TeamController so source/ui/tui
// never imports source/loop directly.
func NewTeamController(team *loop.Team) tui.TeamController {
	if team == nil {
		return nil
	}
	return &teamControllerAdapter{team: team}
}

func (a *teamControllerAdapter) Snapshot() tui.TeamSnapshot {
	return convertTeamSnapshot(a.team.Snapshot())
}

func (a *teamControllerAdapter) AgentLogs(workerID string, afterSeq uint64) ([]tui.LogEntry, error) {
	entries, err := a.team.AgentLogs(workerID, afterSeq)
	if err != nil {
		return nil, err
	}
	out := make([]tui.LogEntry, len(entries))
	for i, e := range entries {
		out[i] = convertLogEntry(e)
	}
	return out, nil
}

func (a *teamControllerAdapter) Subscribe() (<-chan tui.TeamEvent, func()) {
	srcCh, srcUnsub := a.team.Subscribe()
	dstCh := make(chan tui.TeamEvent, 256)
	done := make(chan struct{})
	var once sync.Once

	go func() {
		defer close(dstCh)
		for {
			select {
			case <-done:
				return
			case ev, ok := <-srcCh:
				if !ok {
					return
				}
				converted := convertTeamEvent(ev)
				select {
				case dstCh <- converted:
				case <-done:
					return
				default:
				}
			}
		}
	}()

	unsub := func() {
		once.Do(func() {
			close(done)
			srcUnsub()
		})
	}
	return dstCh, unsub
}

func (a *teamControllerAdapter) AddAgent(role string, override tui.AgentOverride) (tui.AgentSnapshot, error) {
	ag, err := a.team.AddAgent(role, loop.AgentOverride{
		Agent:   override.Agent,
		Model:   override.Model,
		Effort:  override.Effort,
		Timeout: override.Timeout,
	})
	if err != nil {
		return tui.AgentSnapshot{}, err
	}
	return convertAgentSnapshot(ag), nil
}

func (a *teamControllerAdapter) PauseAgent(workerID string) error {
	return a.team.PauseAgent(workerID)
}

func (a *teamControllerAdapter) ResumeAgent(workerID string) error {
	return a.team.ResumeAgent(workerID)
}

func (a *teamControllerAdapter) DismissAgent(workerID string) error {
	return a.team.DismissAgent(workerID)
}

func (a *teamControllerAdapter) PauseAll() {
	a.team.PauseAll()
}

func (a *teamControllerAdapter) ResumeAll() {
	a.team.ResumeAll()
}

func (a *teamControllerAdapter) TriggerPoll() {
	a.team.TriggerPoll()
}

func (a *teamControllerAdapter) Shutdown(ctx context.Context) error {
	return a.team.Shutdown(ctx)
}

func convertTeamSnapshot(src loop.TeamSnapshot) tui.TeamSnapshot {
	agents := make([]tui.AgentSnapshot, len(src.Agents))
	for i, ag := range src.Agents {
		agents[i] = convertAgentSnapshot(ag)
	}
	var lastPoll *time.Time
	if src.LastPollAt != nil {
		cp := *src.LastPollAt
		lastPoll = &cp
	}
	return tui.TeamSnapshot{
		RepoRoot:     src.RepoRoot,
		Paused:       src.Paused,
		PollInterval: src.PollInterval,
		LastPollAt:   lastPoll,
		LastPollErr:  src.LastPollErr,
		WorkingCount: src.WorkingCount,
		IdleCount:    src.IdleCount,
		PausedCount:  src.PausedCount,
		ErrorCount:   src.ErrorCount,
		Agents:       agents,
	}
}

func convertAgentSnapshot(src loop.AgentSnapshot) tui.AgentSnapshot {
	var started *time.Time
	if src.StartedAt != nil {
		cp := *src.StartedAt
		started = &cp
	}
	return tui.AgentSnapshot{
		WorkerID:      src.WorkerID,
		Role:          src.Role,
		Agent:         src.Agent,
		Model:         src.Model,
		Effort:        src.Effort,
		Runtime:       src.Runtime,
		State:         tui.AgentState(src.State),
		PausePending:  src.PausePending,
		IssueNumber:   src.IssueNumber,
		IssueTitle:    src.IssueTitle,
		LinkedPR:      src.LinkedPR,
		WorkDir:       src.WorkDir,
		StartedAt:     started,
		LastUpdatedAt: src.LastUpdatedAt,
		LastAction:    src.LastAction,
		LastError:     src.LastError,
		LastLogSeq:    src.LastLogSeq,
	}
}

func convertLogEntry(src loop.LogEntry) tui.LogEntry {
	return tui.LogEntry{
		Seq:       src.Seq,
		Timestamp: src.Timestamp,
		Line:      src.Line,
	}
}

func convertTeamEvent(src loop.TeamEvent) tui.TeamEvent {
	var ag *tui.AgentSnapshot
	if src.Agent != nil {
		cp := convertAgentSnapshot(*src.Agent)
		ag = &cp
	}
	var logEntry *tui.LogEntry
	if src.Log != nil {
		cp := convertLogEntry(*src.Log)
		logEntry = &cp
	}
	return tui.TeamEvent{
		Kind:        tui.TeamEventKind(src.Kind),
		Timestamp:   src.Timestamp,
		WorkerID:    src.WorkerID,
		IssueNumber: src.IssueNumber,
		Agent:       ag,
		Log:         logEntry,
		Message:     src.Message,
	}
}
