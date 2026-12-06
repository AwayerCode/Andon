package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

// NewStatusCommand creates the read-only `andon status` overview command.
func NewStatusCommand() *cobra.Command {
	var (
		maxRounds int
		jsonOut   bool
	)

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show a read-only overview of open pipeline Issues, states, stages, linked PRs, and scope conflicts",
		Example: strings.Trim(`
  andon status
  andon status --json
  andon status --max-rounds 5`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if maxRounds <= 0 {
				return fmt.Errorf("[andon-status] --max-rounds must be >= 1, got %d", maxRounds)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("max-rounds") && cfg.Auto.MaxRounds > 0 {
				maxRounds = cfg.Auto.MaxRounds
			}

			snap, err := pipeline.Scan(cmd.Context(), cfg, pipeline.ScanOptions{
				MaxRounds: maxRounds,
			})
			if err != nil {
				return fmt.Errorf("[andon-status] %w", err)
			}

			if jsonOut {
				if err := writeJSON(cmd.OutOrStdout(), snap); err != nil {
					return fmt.Errorf("[andon-status] %w", err)
				}
				return nil
			}

			renderStatusTable(cmd.OutOrStdout(), snap)
			return nil
		},
	}

	cmd.Flags().IntVar(&maxRounds, "max-rounds", pipeline.DefaultMaxRounds, "Maximum review rework rounds before marking an Issue blocked")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output status snapshot as structured JSON")

	return cmd
}

func renderStatusTable(w io.Writer, snap *pipeline.Snapshot) {
	repoName := "Andon"
	if snap.RepoRoot != "" {
		repoName = filepath.Base(snap.RepoRoot)
	}
	if snap.TargetBranch != "" {
		fmt.Fprintf(w, "Andon Status · %s (%s)\n", repoName, snap.TargetBranch)
	} else {
		fmt.Fprintf(w, "Andon Status · %s\n", repoName)
	}

	if len(snap.Tasks) == 0 {
		fmt.Fprintln(w, "No open task issues.")
		renderStatusWarnings(w, snap.Warnings)
		return
	}

	useColor := shouldColorizeOutput(w)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ISSUE\tSTATE\tSTAGE\tPR\tSCOPE\tDETAIL")
	for _, task := range snap.Tasks {
		issueCol := fmt.Sprintf("#%d %s", task.IssueNumber, truncateStatusField(task.IssueTitle, 36))
		stateCol := formatStatusState(task, useColor)
		stageCol := formatStatusStage(task, useColor)
		prCol := "-"
		if task.PRNumber > 0 {
			prCol = fmt.Sprintf("#%d", task.PRNumber)
		} else if task.OpenPRCount > 1 {
			prCol = fmt.Sprintf("%d PRs", task.OpenPRCount)
		}
		scopeCol := formatStatusScope(task)
		detailCol := formatStatusDetail(task)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", issueCol, stateCol, stageCol, prCol, scopeCol, detailCol)
	}
	_ = tw.Flush()

	renderStatusWarnings(w, snap.Warnings)
}

func renderStatusWarnings(w io.Writer, warnings []string) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(w)
	for _, warn := range warnings {
		fmt.Fprintf(w, "warning: %s\n", warn)
	}
}

func formatStatusScope(task pipeline.Task) string {
	scope := "-"
	if len(task.Scope) > 0 {
		scope = truncateStatusField(strings.Join(task.Scope, ", "), 32)
	}
	if task.ConflictWith > 0 {
		if scope == "-" {
			return fmt.Sprintf("conflict:#%d", task.ConflictWith)
		}
		return fmt.Sprintf("%s (conflict:#%d)", scope, task.ConflictWith)
	}
	return scope
}

func formatStatusDetail(task pipeline.Task) string {
	detail := strings.TrimSpace(task.Detail)
	if detail == "" && len(task.UnsatisfiedDeps) > 0 {
		parts := make([]string, len(task.UnsatisfiedDeps))
		for i, dep := range task.UnsatisfiedDeps {
			parts[i] = fmt.Sprintf("#%d", dep)
		}
		detail = "waiting on depends_on: " + strings.Join(parts, ", ")
	}
	ci := strings.TrimSpace(task.CISummary)
	isPendingCIWait := task.StageState == pipeline.StageWaiting && strings.HasPrefix(task.WaitReason, "pending CI check")
	if ci != "" && ci != "no CI check records" && ci != "no checks" && !isPendingCIWait && !strings.Contains(detail, ci) {
		if detail == "" {
			detail = "CI: " + ci
		} else {
			detail = fmt.Sprintf("%s (CI: %s)", detail, ci)
		}
	}
	switch task.PendingAction {
	case pipeline.PendingActionError:
		targetStage := task.PendingRouteTarget
		if targetStage == "" || targetStage == pipeline.StageDone {
			targetStage = task.Stage
		}
		if targetStage == "" || targetStage == pipeline.StageDone {
			targetStage = pipeline.StageDesign
		}
		labelTarget := targetStage.Label(pipeline.StageError)
		if task.PendingTaskState != "" {
			labelTarget = task.PendingTaskState.Label() + ", " + labelTarget
		}
		suffix := fmt.Sprintf("[-> %s]", labelTarget)
		if detail == "" {
			detail = suffix
		} else {
			detail = detail + " " + suffix
		}
	case pipeline.PendingActionSyncStageState:
		if lbl := task.Stage.Label(task.PendingStageState); lbl != "" {
			suffix := fmt.Sprintf("[-> %s]", lbl)
			if detail == "" {
				detail = suffix
			} else {
				detail = detail + " " + suffix
			}
		}
	case pipeline.PendingActionRoute:
		target := task.PendingRouteTarget
		if target == "" {
			target = pipeline.StageImplement
		}
		suffix := fmt.Sprintf("[-> %s]", target.Label(pipeline.StagePending))
		if detail == "" {
			detail = suffix
		} else {
			detail = detail + " " + suffix
		}
	case pipeline.PendingActionRouteToImplement:
		suffix := fmt.Sprintf("[-> %s]", pipeline.StageImplement.Label(pipeline.StagePending))
		if detail == "" {
			detail = suffix
		} else {
			detail = detail + " " + suffix
		}
	}
	if detail == "" {
		return "-"
	}
	return detail
}

func formatStatusState(task pipeline.Task, useColor bool) string {
	s := string(task.State)
	if s == "" {
		s = "invalid"
	}
	if !useColor {
		return s
	}
	var color lipgloss.Color
	if task.StageState == pipeline.StageError || task.PendingAction == pipeline.PendingActionError || task.State == "" {
		color = lipgloss.Color("196")
	} else {
		switch task.State {
		case pipeline.StateReady:
			color = lipgloss.Color("42")
		case pipeline.StateInProgress:
			color = lipgloss.Color("39")
		case pipeline.StateDone:
			color = lipgloss.Color("245")
		default:
			return s
		}
	}
	return lipgloss.NewStyle().Foreground(color).Render(s)
}

func formatStatusStage(task pipeline.Task, useColor bool) string {
	stage := task.Stage
	s := string(stage)
	if s == "" {
		if task.State == pipeline.StateDone && task.IsConsistent() {
			s = string(pipeline.StageDone)
			stage = pipeline.StageDone
		} else {
			s = "invalid"
		}
	} else if task.StageState != "" && stage != pipeline.StageDone {
		s = s + "::" + string(task.StageState)
	}
	if !useColor {
		return s
	}
	var color lipgloss.Color
	if task.StageState == pipeline.StageError {
		color = lipgloss.Color("196")
	} else {
		switch stage {
		case pipeline.StageDesign:
			color = lipgloss.Color("220")
		case pipeline.StageImplement:
			color = lipgloss.Color("141")
		case pipeline.StageVerify:
			color = lipgloss.Color("39")
		case pipeline.StageDone:
			color = lipgloss.Color("42")
		default:
			color = lipgloss.Color("196")
		}
	}
	return lipgloss.NewStyle().Foreground(color).Render(s)
}

func shouldColorizeOutput(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	return isCharDevice(w)
}

func truncateStatusField(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
