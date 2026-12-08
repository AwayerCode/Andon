package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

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
	ClaimTimeout string       `json:"claimTimeout"`
	Tasks        []StatusTask `json:"tasks"`
	Warnings     []string     `json:"warnings,omitempty"`
}

// StatusTask represents one Data-managed open Issue and its live GitHub facts.
type StatusTask struct {
	IssueNumber   int      `json:"issueNumber"`
	IssueTitle    string   `json:"issueTitle"`
	IssueURL      string   `json:"issueUrl,omitempty"`
	Status        string   `json:"status"`
	Claim         string   `json:"claim,omitempty"`
	ClaimWorker   string   `json:"claimWorker,omitempty"`
	ClaimStale    bool     `json:"claimStale,omitempty"`
	PRNumber      int      `json:"prNumber,omitempty"`
	PRURL         string   `json:"prUrl,omitempty"`
	OpenPRCount   int      `json:"openPrCount"`
	ReworkRounds  int      `json:"reworkRounds"`
	CISummary     string   `json:"ciSummary,omitempty"`
	Scope         []string `json:"scope,omitempty"`
	Consistent    bool     `json:"consistent"`
	EscalateHuman bool     `json:"escalateToHuman,omitempty"`
	Detail        string   `json:"detail,omitempty"`
}

// NewStatusCommand creates the read-only `andon status` overview command.
func NewStatusCommand() *cobra.Command {
	var (
		reworkLimit  int
		claimTimeout time.Duration
		jsonOut      bool
		tuiMode      bool
	)

	cmd := &cobra.Command{
		Use:          "status",
		Short:        "Show a read-only overview of open Data Issues (status::*, claim::*, linked PRs, CI, and rework rounds)",
		SilenceUsage: true,
		Example: strings.Trim(`
  andon status
  andon status --json
  andon status --tui
  andon status --rework-limit 5 --claim-timeout 30m`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tuiMode && jsonOut {
				return fmt.Errorf("[andon-status] --tui and --json cannot be used together")
			}
			if cmd.Flags().Changed("rework-limit") && reworkLimit <= 0 {
				return fmt.Errorf("[andon-status] --rework-limit must be >= 1, got %d", reworkLimit)
			}
			if cmd.Flags().Changed("claim-timeout") && claimTimeout <= 0 {
				return fmt.Errorf("[andon-status] --claim-timeout must be > 0, got %s", claimTimeout)
			}

			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("rework-limit") {
				reworkLimit = cfg.EffectiveReworkLimit()
			}
			if !cmd.Flags().Changed("claim-timeout") {
				claimTimeout = cfg.EffectiveClaimTimeout()
			}

			if tuiMode {
				return launchDataBoard(cmd.Context(), "andon-status", cfg, reworkLimit, claimTimeout, 0, cmd.InOrStdin(), cmd.OutOrStdout())
			}

			issues, prs, err := github.ListOpenIssuesAndPRs(cmd.Context(), cfg)
			if err != nil {
				return fmt.Errorf("[andon-status] %w", err)
			}
			snap := buildStatusSnapshot(cfg, issues, prs, reworkLimit, claimTimeout, time.Now().UTC())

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

	cmd.Flags().IntVar(&reworkLimit, "rework-limit", shared.DefaultReworkLimit, "Maximum online REQUEST_CHANGES rounds before escalating to status::human")
	cmd.Flags().DurationVar(&claimTimeout, "claim-timeout", shared.DefaultClaimTimeout, "Threshold after which an active claim::<role> is flagged stale")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output status snapshot as structured JSON")
	cmd.Flags().BoolVar(&tuiMode, "tui", false, "Launch the interactive read-only Data Kanban board (alias for `andon board`)")

	return cmd
}

func buildStatusSnapshot(cfg *shared.Config, issues []github.IssueSummary, prs []github.PRSummary, reworkLimit int, claimTimeout time.Duration, now time.Time) *StatusSnapshot {
	snap := &StatusSnapshot{
		RepoRoot:     cfg.RepoRoot,
		TargetBranch: cfg.PR.TargetBranch,
		ReworkLimit:  reworkLimit,
		ClaimTimeout: claimTimeout.String(),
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
		dl := github.ParseDataLabels(labels)
		if !dl.HasAny() {
			continue
		}

		facts := github.CheckFactConsistency(iss, prs, cfg.Issue.RequiredKeys, reworkLimit)
		task := StatusTask{
			IssueNumber:   iss.Number,
			IssueTitle:    iss.Title,
			IssueURL:      iss.URL,
			Status:        dl.Status,
			Claim:         dl.Claim,
			OpenPRCount:   facts.OpenPRCount,
			ReworkRounds:  facts.ReworkRounds,
			Consistent:    facts.OK,
			EscalateHuman: facts.EscalateToHuman,
		}
		if fields, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err == nil {
			task.Scope = github.ExtractIssueScope(fields)
		}
		if dl.Claim != "" {
			if github.IsClaimStale(iss.Comments, now, claimTimeout) {
				task.ClaimStale = true
			} else if winner, ok := github.ArbitrateClaimWinner(iss.Comments, dl.ClaimRole, now, claimTimeout); ok {
				task.ClaimWorker = winner.WorkerID
			}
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
		pi, pj := statusPriority(snap.Tasks[i].Status), statusPriority(snap.Tasks[j].Status)
		if pi != pj {
			return pi < pj
		}
		return snap.Tasks[i].IssueNumber < snap.Tasks[j].IssueNumber
	})
	return snap
}

func statusPriority(status string) int {
	switch status {
	case github.LabelStatusHuman:
		return 0
	case github.LabelStatusVerify:
		return 1
	case github.LabelStatusImplement:
		return 2
	case github.LabelStatusDesign:
		return 3
	case github.LabelStatusDone:
		return 4
	default:
		return 5
	}
}

func buildStatusDetail(task StatusTask, facts github.FactConsistencyResult, pr *github.PRSummary) string {
	if !facts.OK {
		return facts.Reason
	}
	if task.Status == github.LabelStatusHuman {
		return "awaiting human intervention (run `andon issue recover`)"
	}
	if task.Status == github.LabelStatusVerify && pr != nil {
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
	if task.ClaimStale {
		return "stale claim (eligible for reclaim)"
	}
	switch task.Status {
	case github.LabelStatusDesign:
		return "ready for design"
	case github.LabelStatusImplement:
		return "ready to implement"
	case github.LabelStatusDone:
		return "done"
	default:
		return "-"
	}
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
	fmt.Fprintln(tw, "ISSUE\tSTATUS\tCLAIM\tPR\tREWORK\tDETAIL")
	for _, task := range snap.Tasks {
		issueCol := fmt.Sprintf("#%d %s", task.IssueNumber, truncateStatusField(task.IssueTitle, 36))
		statusCol := formatDataStatus(task, useColor)
		claimCol := formatDataClaim(task, useColor)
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
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", issueCol, statusCol, claimCol, prCol, reworkCol, detailCol)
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

func formatDataStatus(task StatusTask, useColor bool) string {
	s := task.Status
	if s == "" {
		s = "invalid"
	}
	if !useColor {
		return s
	}
	var color lipgloss.Color
	switch s {
	case github.LabelStatusDesign:
		color = lipgloss.Color("141")
	case github.LabelStatusImplement:
		color = lipgloss.Color("39")
	case github.LabelStatusVerify:
		color = lipgloss.Color("220")
	case github.LabelStatusDone:
		color = lipgloss.Color("42")
	default:
		color = lipgloss.Color("196")
	}
	return lipgloss.NewStyle().Foreground(color).Render(s)
}

func formatDataClaim(task StatusTask, useColor bool) string {
	if task.Claim == "" {
		return "-"
	}
	s := task.Claim
	if task.ClaimStale {
		s += " (stale)"
	}
	if !useColor {
		return s
	}
	if task.ClaimStale {
		return lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Render(s)
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Render(s)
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
