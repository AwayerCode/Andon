package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// StatusSnapshot is the read-only JSON/text snapshot produced by `andon status`.
type StatusSnapshot struct {
	RepoRoot     string       `json:"repoRoot"`
	TargetBranch string       `json:"targetBranch"`
	ReworkLimit  int          `json:"reworkLimit"`
	Tasks        []StatusTask `json:"tasks"`
	Warnings     []string     `json:"warnings,omitempty"`
}

// StatusTask represents one managed open Issue and its live GitHub facts.
type StatusTask struct {
	IssueNumber  int      `json:"issueNumber"`
	IssueTitle   string   `json:"issueTitle"`
	IssueURL     string   `json:"issueUrl,omitempty"`
	Task         string   `json:"task,omitempty"`
	Status       string   `json:"status,omitempty"`
	PRNumber     int      `json:"prNumber,omitempty"`
	PRURL        string   `json:"prUrl,omitempty"`
	OpenPRCount  int      `json:"openPrCount"`
	ReworkRounds int      `json:"reworkRounds"`
	CISummary    string   `json:"ciSummary,omitempty"`
	Scope        []string `json:"scope,omitempty"`
	Consistent   bool     `json:"consistent"`
	Blocked      bool     `json:"blocked,omitempty"`
	BlockReason  string   `json:"blockReason,omitempty"`
	Detail       string   `json:"detail,omitempty"`
}

// NewStatusCommand creates the read-only `andon status` overview command.
func NewStatusCommand() *cobra.Command {
	var (
		reworkLimit int
		jsonOut     bool
		tuiMode     bool
	)

	cmd := &cobra.Command{
		Use:          "status",
		Short:        "Show a read-only overview of open managed Issues (task::*, status::*, linked PRs, CI, and rework rounds)",
		SilenceUsage: true,
		Example: strings.Trim(`
  andon status
  andon status --json
  andon status --tui
  andon status --rework-limit 5`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tuiMode && jsonOut {
				return fmt.Errorf("[andon-status] --tui and --json cannot be used together")
			}
			if cmd.Flags().Changed("rework-limit") && reworkLimit <= 0 {
				return fmt.Errorf("[andon-status] --rework-limit must be >= 1, got %d", reworkLimit)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("rework-limit") {
				reworkLimit = cfg.EffectiveReworkLimit()
			}

			if tuiMode {
				return launchDataBoard(cmd.Context(), "andon-status", cfg, reworkLimit, 0, 0, cmd.InOrStdin(), cmd.OutOrStdout())
			}

			issues, prs, err := github.ListOpenIssuesAndPRs(cmd.Context(), cfg)
			if err != nil {
				return fmt.Errorf("[andon-status] %w", err)
			}
			snap := buildStatusSnapshot(cfg, issues, prs, reworkLimit)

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

	cmd.Flags().IntVar(&reworkLimit, "rework-limit", shared.DefaultReworkLimit, "Maximum online REQUEST_CHANGES rounds before blocking on status::block")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output status snapshot as structured JSON")
	cmd.Flags().BoolVar(&tuiMode, "tui", false, "Launch the interactive read-only board (alias for `andon board`)")

	return cmd
}

func buildStatusSnapshot(cfg *shared.Config, issues []github.IssueSummary, prs []github.PRSummary, reworkLimit int) *StatusSnapshot {
	snap := &StatusSnapshot{
		RepoRoot:     cfg.RepoRoot,
		TargetBranch: cfg.PR.TargetBranch,
		ReworkLimit:  reworkLimit,
		Tasks:        []StatusTask{},
	}

	prByNum := make(map[int]github.PRSummary, len(prs))
	for _, pr := range prs {
		prByNum[pr.Number] = pr
	}

	for _, iss := range issues {
		labels := iss.LabelNames()
		if cfg.IsIssueExempt(labels) {
			continue
		}
		ts := github.ParseTaskStatusLabels(labels)
		if !ts.Managed {
			continue
		}

		facts := github.CheckTaskFactConsistency(iss, prs, cfg.Issue.RequiredKeys, reworkLimit)
		task := StatusTask{
			IssueNumber:  iss.Number,
			IssueTitle:   iss.Title,
			IssueURL:     iss.URL,
			Task:         ts.Task,
			Status:       ts.Status,
			OpenPRCount:  facts.OpenPRCount,
			ReworkRounds: facts.ReworkRounds,
			Consistent:   facts.OK,
			Blocked:      ts.Status == github.LabelStatusBlock || facts.ShouldBlock,
		}
		if fields, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err == nil {
			task.Scope = github.ExtractIssueScope(fields)
		}
		if ts.Status == github.LabelStatusBlock {
			task.BlockReason = extractLatestBlockReason(iss.Comments)
		}
		if task.BlockReason == "" && !facts.OK {
			task.BlockReason = facts.Reason
		}

		var linkedPR *github.PRSummary
		if len(facts.LinkedPRNumbers) == 1 {
			if pr, ok := prByNum[facts.LinkedPRNumbers[0]]; ok {
				cp := pr
				linkedPR = &cp
				task.PRNumber = pr.Number
				task.PRURL = pr.URL
				task.CISummary = github.FormatCIChecksSummary(pr.StatusCheckRollup)
			}
		}

		task.Detail = buildStatusDetail(task, facts, linkedPR)
		snap.Tasks = append(snap.Tasks, task)
	}

	sort.Slice(snap.Tasks, func(i, j int) bool {
		pi, pj := statusPriority(snap.Tasks[i]), statusPriority(snap.Tasks[j])
		if pi != pj {
			return pi < pj
		}
		ti, tj := taskStagePriority(snap.Tasks[i].Task), taskStagePriority(snap.Tasks[j].Task)
		if ti != tj {
			return ti < tj
		}
		return snap.Tasks[i].IssueNumber < snap.Tasks[j].IssueNumber
	})
	return snap
}

func statusPriority(task StatusTask) int {
	if task.Status == github.LabelStatusBlock || !task.Consistent {
		return 0
	}
	switch task.Status {
	case github.LabelStatusInProgress:
		return 1
	case github.LabelStatusTodo:
		return 2
	case github.LabelStatusDone:
		return 3
	default:
		return 4
	}
}

func taskStagePriority(taskLabel string) int {
	switch taskLabel {
	case github.LabelTaskVerify:
		return 0
	case github.LabelTaskImplement:
		return 1
	case github.LabelTaskDesign:
		return 2
	default:
		return 3
	}
}

func extractLatestBlockReason(comments []github.ReviewRecord) string {
	for i := len(comments) - 1; i >= 0; i-- {
		body := strings.TrimSpace(comments[i].Body)
		if body == "" {
			continue
		}
		if reason := parseBlockCommentReason(body); reason != "" {
			return reason
		}
	}
	return ""
}

func parseBlockCommentReason(body string) string {
	lines := strings.Split(body, "\n")
	markerLine := -1
	inFence := false
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || strings.HasPrefix(line, ">") {
			continue
		}
		if strings.Contains(line, "<!--") && strings.Contains(line, "andon:block") {
			markerLine = i
			break
		}
	}
	if markerLine < 0 {
		return ""
	}
	for i := markerLine + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "<!--") {
			continue
		}
		if idx := strings.Index(line, "):"); idx >= 0 {
			if after := strings.TrimSpace(line[idx+2:]); after != "" {
				return after
			}
		}
		return line
	}
	return ""
}

func buildStatusDetail(task StatusTask, facts github.TaskFactCheckResult, pr *github.PRSummary) string {
	if !facts.OK {
		return facts.Reason
	}
	if task.Status == github.LabelStatusBlock {
		if task.BlockReason != "" {
			return fmt.Sprintf("%s (run `andon issue unblock`)", task.BlockReason)
		}
		return "blocked (run `andon issue unblock`)"
	}
	if task.Task == github.LabelTaskVerify && task.Status != github.LabelStatusDone && pr != nil {
		approved, revReason := github.EvaluateReviewApproval(pr.HeadRefOID, pr.ReviewDecision, pr.Reviews, pr.Comments)
		ci := github.EvaluateCIChecks(pr.StatusCheckRollup)
		var parts []string
		if approved && ci.OK {
			parts = append(parts, "APPROVE + CI green")
		} else {
			if !approved {
				parts = append(parts, revReason)
			}
			if !ci.OK {
				parts = append(parts, ci.Reason)
			}
		}
		if task.CISummary != "" && task.CISummary != "no CI check records" {
			parts = append(parts, "CI: "+task.CISummary)
		}
		return strings.Join(parts, " | ")
	}
	if task.Task == github.LabelTaskDesign && task.Status == github.LabelStatusDone {
		return "design done (ready to promote to task::implement)"
	}
	switch task.Status {
	case github.LabelStatusInProgress:
		switch task.Task {
		case github.LabelTaskDesign:
			return "design in progress"
		case github.LabelTaskImplement:
			return "implementation in progress"
		case github.LabelTaskVerify:
			return "verification in progress"
		}
	case github.LabelStatusTodo:
		switch task.Task {
		case github.LabelTaskDesign:
			return "ready for design"
		case github.LabelTaskImplement:
			return "ready to implement"
		case github.LabelTaskVerify:
			return "ready for verify"
		}
	case github.LabelStatusDone:
		return "done"
	}
	return "-"
}

func renderStatusTable(w io.Writer, snap *StatusSnapshot) {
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
	fmt.Fprintln(tw, "ISSUE\tTASK\tSTATUS\tPR\tREWORK\tDETAIL")
	for _, task := range snap.Tasks {
		issueCol := fmt.Sprintf("#%d %s", task.IssueNumber, truncateStatusField(task.IssueTitle, 36))
		taskCol := formatTaskStage(task.Task, useColor)
		statusCol := formatTaskStatus(task.Status, useColor)
		prCol := "-"
		if task.PRNumber > 0 {
			prCol = fmt.Sprintf("#%d", task.PRNumber)
		} else if task.OpenPRCount > 1 {
			prCol = fmt.Sprintf("%d PRs", task.OpenPRCount)
		}
		reworkCol := fmt.Sprintf("%d/%d", task.ReworkRounds, snap.ReworkLimit)
		detailCol := task.Detail
		if detailCol == "" {
			detailCol = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", issueCol, taskCol, statusCol, prCol, reworkCol, detailCol)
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

func formatTaskStage(taskLabel string, useColor bool) string {
	s := taskLabel
	if s == "" {
		s = "invalid"
	}
	if !useColor {
		return s
	}
	var color lipgloss.Color
	switch s {
	case github.LabelTaskDesign:
		color = lipgloss.Color("141")
	case github.LabelTaskImplement:
		color = lipgloss.Color("39")
	case github.LabelTaskVerify:
		color = lipgloss.Color("220")
	default:
		color = lipgloss.Color("196")
	}
	return lipgloss.NewStyle().Foreground(color).Render(s)
}

func formatTaskStatus(statusLabel string, useColor bool) string {
	s := statusLabel
	if s == "" {
		s = "invalid"
	}
	if !useColor {
		return s
	}
	var color lipgloss.Color
	switch s {
	case github.LabelStatusTodo:
		color = lipgloss.Color("250")
	case github.LabelStatusInProgress:
		color = lipgloss.Color("39")
	case github.LabelStatusDone:
		color = lipgloss.Color("42")
	default:
		color = lipgloss.Color("196")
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
