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

	"github.com/AwayerCode/Andon/source/auto"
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
		Short: "Show a read-only overview of open Issues, linked PRs, derived stages, and scope conflicts",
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

			snap, err := auto.Scan(cmd.Context(), cfg, maxRounds)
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

	cmd.Flags().IntVar(&maxRounds, "max-rounds", auto.DefaultMaxRounds, "Maximum review rework rounds before marking an Issue blocked")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output status snapshot as structured JSON")

	return cmd
}

func renderStatusTable(w io.Writer, snap *auto.Snapshot) {
	repoName := "Andon"
	if snap.RepoRoot != "" {
		repoName = filepath.Base(snap.RepoRoot)
	}
	if snap.TargetBranch != "" {
		fmt.Fprintf(w, "Andon Status · %s (%s)\n", repoName, snap.TargetBranch)
	} else {
		fmt.Fprintf(w, "Andon Status · %s\n", repoName)
	}

	if len(snap.Items) == 0 {
		fmt.Fprintln(w, "No open task issues.")
		renderStatusWarnings(w, snap.Warnings)
		return
	}

	useColor := shouldColorizeOutput(w)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ISSUE\tSTAGE\tPR\tSCOPE\tDETAIL")
	for _, item := range snap.Items {
		issueCol := fmt.Sprintf("#%d %s", item.IssueNumber, truncateStatusField(item.IssueTitle, 36))
		stageCol := formatStatusStage(item.Stage, useColor)
		prCol := "-"
		if item.PRNumber > 0 {
			prCol = fmt.Sprintf("#%d", item.PRNumber)
		}
		scopeCol := formatStatusScope(item)
		detailCol := formatStatusDetail(item)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", issueCol, stageCol, prCol, scopeCol, detailCol)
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

func formatStatusScope(item auto.BoardItem) string {
	scope := "-"
	if len(item.Scope) > 0 {
		scope = truncateStatusField(strings.Join(item.Scope, ", "), 32)
	}
	if item.ConflictWith > 0 {
		if scope == "-" {
			return fmt.Sprintf("conflict:#%d", item.ConflictWith)
		}
		return fmt.Sprintf("%s (conflict:#%d)", scope, item.ConflictWith)
	}
	return scope
}

func formatStatusDetail(item auto.BoardItem) string {
	detail := strings.TrimSpace(item.Detail)
	ci := strings.TrimSpace(item.CISummary)
	if ci != "" && ci != "no checks" && item.Stage != auto.StageWaitCI && !strings.Contains(detail, ci) {
		if detail == "" {
			return "CI: " + ci
		}
		return fmt.Sprintf("%s (CI: %s)", detail, ci)
	}
	if detail == "" {
		return "-"
	}
	return detail
}

func formatStatusStage(stage auto.Stage, useColor bool) string {
	s := string(stage)
	if !useColor {
		return s
	}
	var color lipgloss.Color
	switch stage {
	case auto.StageClose:
		color = lipgloss.Color("42")
	case auto.StageReview:
		color = lipgloss.Color("39")
	case auto.StageFix:
		color = lipgloss.Color("214")
	case auto.StageImplement:
		color = lipgloss.Color("141")
	case auto.StageWaitCI:
		color = lipgloss.Color("220")
	case auto.StageDraft:
		color = lipgloss.Color("245")
	case auto.StageBlocked, auto.StageInvalid:
		color = lipgloss.Color("196")
	default:
		return s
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
