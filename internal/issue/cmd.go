package issue

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/shared"
)

var (
	issueURLRe    = regexp.MustCompile(`https?://\S+/issues/([1-9]\d*)`)
	trailingURLRe = regexp.MustCompile(`[).,;:\]]+$`)
)

type ghLabel struct {
	Name string `json:"name"`
}

type ghIssueInfo struct {
	Number int       `json:"number"`
	Title  string    `json:"title"`
	Body   string    `json:"body"`
	URL    string    `json:"url"`
	State  string    `json:"state"`
	Labels []ghLabel `json:"labels"`
}

func labelNames(labels []ghLabel) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		out = append(out, l.Name)
	}
	return out
}

func sortedStatusKeys(statuses map[string]string) string {
	keys := make([]string, 0, len(statuses))
	for k := range statuses {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, " | ")
}

func extractCreatedIssueURL(output string) (string, string) {
	matches := issueURLRe.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return "", ""
	}
	last := matches[len(matches)-1]
	url := trailingURLRe.ReplaceAllString(last[0], "")
	return url, last[1]
}

func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "issue",
		Short: "Manage GitHub Issue contracts and Project board statuses",
	}
	cmd.AddCommand(newCreateCmd(), newUpdateCmd(), newStatusCmd())
	return cmd
}

func newCreateCmd() *cobra.Command {
	var (
		title     string
		bodyFile  string
		labels    []string
		statusKey string
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Validate Issue YAML contract, create issue, and optionally sync to board",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			title = strings.TrimSpace(title)
			if title == "" {
				return fmt.Errorf("[andon-issue] --title cannot be empty")
			}
			if strings.TrimSpace(bodyFile) == "" {
				return fmt.Errorf("[andon-issue] missing required flag --body-file <path>")
			}
			hasBoard := cfg.HasBoard()
			statusKey = strings.TrimSpace(statusKey)
			var statusName string
			if hasBoard {
				var ok bool
				statusName, ok = cfg.Board.Statuses[statusKey]
				if !ok {
					return fmt.Errorf("[andon-issue] --status supports only: %s, got: %q", sortedStatusKeys(cfg.Board.Statuses), statusKey)
				}
			} else if cmd.Flags().Changed("status") {
				fmt.Fprintf(os.Stderr, "[andon-issue][warn] andon.yaml.board is not configured; ignoring --status %q\n", statusKey)
			}

			bodyPath := shared.ResolveBodyFilePath(cfg.RepoRoot, bodyFile)
			bodyBytes, err := os.ReadFile(bodyPath)
			if err != nil {
				return fmt.Errorf("[andon-issue] file specified by --body-file not found: %s", bodyPath)
			}

			normalizedLabels := shared.SplitLabels(labels)
			exempt := cfg.IsIssueExempt(normalizedLabels)
			if !exempt {
				if _, err := shared.ValidateYAMLContract(string(bodyBytes), cfg.Issue.RequiredKeys, "Issue"); err != nil {
					return fmt.Errorf("[andon-issue] %w (run `andon guide design` to inspect the design specification)", err)
				}
			}

			createArgs := []string{"issue", "create", "--title", title, "--body-file", bodyPath}
			for _, l := range normalizedLabels {
				createArgs = append(createArgs, "--label", l)
			}

			ctx := cmd.Context()
			var meta *ProjectMeta
			if hasBoard && !exempt {
				meta, err = LoadProjectMeta(ctx, cfg)
				if err != nil {
					return fmt.Errorf("[andon-issue] %w", err)
				}
				if _, ok := meta.StatusOptions[statusName]; !ok {
					return fmt.Errorf("[andon-issue] Project #%d field %q is missing option %q", cfg.Board.ProjectNumber, cfg.Board.StatusField, statusName)
				}
			}

			if dryRun {
				commands := [][]string{append([]string{"gh"}, createArgs...)}
				if meta != nil {
					commands = append(commands,
						[]string{"gh", "project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber), "--owner", cfg.Board.Owner, "--url", "<created-issue-url>", "--format", "json"},
						[]string{"gh", "project", "item-edit", "--project-id", meta.ProjectID, "--id", "<item-id>", "--field-id", meta.StatusFieldID, "--single-select-option-id", meta.StatusOptions[statusName]},
					)
				}
				var statusOut any
				if hasBoard && !exempt {
					statusOut = statusName
				}
				return shared.PrintJSON(map[string]any{
					"dryRun":   true,
					"action":   "create",
					"exempt":   exempt,
					"status":   statusOut,
					"commands": commands,
				})
			}

			out, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", createArgs...)
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			issueURL, issueNumStr := extractCreatedIssueURL(out)
			if issueURL == "" {
				return fmt.Errorf("[andon-issue] no Issue URL found in create output: %s", out)
			}
			if exempt {
				if hasBoard {
					fmt.Printf("[andon-issue] Created exempt Issue: %s (excluded from Project #%d)\n", issueURL, cfg.Board.ProjectNumber)
				} else {
					fmt.Printf("[andon-issue] Created exempt Issue: %s (no board configured; skipped sync)\n", issueURL)
				}
				return nil
			}
			if !hasBoard {
				fmt.Printf("[andon-issue] Created Issue: %s (no board configured; skipped sync)\n", issueURL)
				return nil
			}
			if err := AddAndSetStatus(ctx, cfg, issueURL, statusKey, meta); err != nil {
				return fmt.Errorf("[andon-issue] Issue created (%s), but syncing to Project #%d failed (do not recreate; run `andon issue status %s %s` to retry sync): %w",
					issueURL, cfg.Board.ProjectNumber, issueNumStr, statusKey, err)
			}
			fmt.Printf("[andon-issue] Created Issue and synced to Project #%d (%s): %s\n", cfg.Board.ProjectNumber, statusName, issueURL)
			return nil
		},
	}
	cmd.Flags().StringVarP(&title, "title", "t", "", "Issue title")
	cmd.Flags().StringVarP(&bodyFile, "body-file", "F", "", "Path to Issue body markdown file")
	cmd.Flags().StringArrayVarP(&labels, "label", "l", nil, "Issue labels (repeatable or comma-separated)")
	cmd.Flags().StringVar(&statusKey, "status", "todo", "Initial board status: todo | in-progress | done")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newUpdateCmd() *cobra.Command {
	var (
		bodyFile string
		dryRun   bool
	)
	cmd := &cobra.Command{
		Use:   "update <issue#>",
		Short: "Validate Issue YAML contract and update Issue body",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			if strings.TrimSpace(bodyFile) == "" {
				return fmt.Errorf("[andon-issue] missing required flag --body-file <path>")
			}
			bodyPath := shared.ResolveBodyFilePath(cfg.RepoRoot, bodyFile)
			bodyBytes, err := os.ReadFile(bodyPath)
			if err != nil {
				return fmt.Errorf("[andon-issue] file specified by --body-file not found: %s", bodyPath)
			}

			ctx := cmd.Context()
			info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
				"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,labels")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			if !cfg.IsIssueExempt(labelNames(info.Labels)) {
				if _, err := shared.ValidateYAMLContract(string(bodyBytes), cfg.Issue.RequiredKeys, "Issue"); err != nil {
					return fmt.Errorf("[andon-issue] %w (run `andon guide design` to inspect the design specification)", err)
				}
			}

			editArgs := []string{"issue", "edit", strconv.Itoa(info.Number), "--body-file", bodyPath}
			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun":   true,
					"action":   "update",
					"issue":    info.Number,
					"commands": [][]string{append([]string{"gh"}, editArgs...)},
				})
			}

			if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "gh", editArgs...); err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			fmt.Printf("[andon-issue] Updated Issue #%d body: %s\n", info.Number, info.URL)
			return nil
		},
	}
	cmd.Flags().StringVarP(&bodyFile, "body-file", "F", "", "Path to updated Issue body markdown file")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}

func newStatusCmd() *cobra.Command {
	var (
		flagStatus string
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "status <issue#> [todo|in-progress|done]",
		Short: "Idempotently add an Issue to the Project board and update its status",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := shared.LoadConfig()
			if err != nil {
				return err
			}
			if !cfg.HasBoard() {
				return fmt.Errorf("[andon-issue] andon.yaml.board is not configured; cannot sync board status")
			}
			issueNum, err := shared.ParsePositiveInt(args[0], "issue#")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			statusKey := "todo"
			flagChanged := cmd.Flags().Changed("status")
			if flagChanged && len(args) == 2 {
				pos := strings.TrimSpace(args[1])
				flg := strings.TrimSpace(flagStatus)
				if pos != flg {
					return fmt.Errorf("[andon-issue] conflicting positional status %q and --status %q", pos, flg)
				}
				statusKey = flg
			} else if flagChanged {
				statusKey = strings.TrimSpace(flagStatus)
			} else if len(args) == 2 {
				statusKey = strings.TrimSpace(args[1])
			}
			statusName, ok := cfg.Board.Statuses[statusKey]
			if !ok {
				return fmt.Errorf("[andon-issue] status supports only: %s, got: %q", sortedStatusKeys(cfg.Board.Statuses), statusKey)
			}

			ctx := cmd.Context()
			info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
				"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,labels")
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			for _, l := range info.Labels {
				if cfg.IsIssueExempt([]string{l.Name}) {
					return fmt.Errorf("[andon-issue] Issue #%d has exempt label %q and is excluded from Project #%d", info.Number, l.Name, cfg.Board.ProjectNumber)
				}
			}

			meta, err := LoadProjectMeta(ctx, cfg)
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			optionID, ok := meta.StatusOptions[statusName]
			if !ok {
				return fmt.Errorf("[andon-issue] Project #%d field %q is missing option %q", cfg.Board.ProjectNumber, cfg.Board.StatusField, statusName)
			}
			if dryRun {
				return shared.PrintJSON(map[string]any{
					"dryRun": true,
					"action": "board-sync",
					"status": statusName,
					"commands": [][]string{
						{"gh", "project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber), "--owner", cfg.Board.Owner, "--url", info.URL, "--format", "json"},
						{"gh", "project", "item-edit", "--project-id", meta.ProjectID, "--id", "<item-id>", "--field-id", meta.StatusFieldID, "--single-select-option-id", optionID},
					},
				})
			}

			if err := AddAndSetStatus(ctx, cfg, info.URL, statusKey, meta); err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
			fmt.Printf("[andon-issue] Synced Issue #%d to Project #%d (%s)\n", info.Number, cfg.Board.ProjectNumber, statusName)
			return nil
		},
	}
	cmd.Flags().StringVar(&flagStatus, "status", "todo", "Target status: todo | in-progress | done")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview commands without executing")
	return cmd
}
