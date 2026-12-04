package github

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/AwayerCode/Andon/source/shared"
)

func resolveWriters(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	return stdout, stderr
}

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

func extractLabelNames(labels []ghLabel) []string {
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

// CreateIssueOptions configures `andon issue create`.
type CreateIssueOptions struct {
	Title         string
	BodyFile      string
	Labels        []string
	StatusKey     string
	StatusChanged bool
	DryRun        bool
	JSONOut       bool
	Stdin         io.Reader
	Stdout        io.Writer
	Stderr        io.Writer
}

// CreateIssue validates the Issue YAML contract, creates the issue, and optionally syncs it to the board.
func CreateIssue(ctx context.Context, opts CreateIssueOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	outW, errW := resolveWriters(opts.Stdout, opts.Stderr)
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		return fmt.Errorf("[andon-issue] --title cannot be empty")
	}
	if strings.TrimSpace(opts.BodyFile) == "" {
		return fmt.Errorf("[andon-issue] missing required flag --body-file <path>")
	}
	hasBoard := cfg.HasBoard()
	statusKey := strings.TrimSpace(opts.StatusKey)
	if statusKey == "" {
		statusKey = "todo"
	}
	var statusName string
	if hasBoard {
		var ok bool
		statusName, ok = cfg.Board.Statuses[statusKey]
		if !ok {
			return fmt.Errorf("[andon-issue] --status supports only: %s, got: %q", sortedStatusKeys(cfg.Board.Statuses), statusKey)
		}
	} else if opts.StatusChanged {
		_, _ = fmt.Fprintf(errW, "[andon-issue][warn] andon.yaml.board is not configured; ignoring --status %q\n", statusKey)
	}

	body, fromStdin, bodyArg, err := shared.ReadBodyInput(cfg.RepoRoot, opts.BodyFile, opts.Stdin)
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}

	normalizedLabels := shared.SplitLabels(opts.Labels)
	exempt := cfg.IsIssueExempt(normalizedLabels)
	if !exempt {
		if _, err := shared.ValidateYAMLContract(body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return fmt.Errorf("[andon-issue] %w (run `andon guide design` to inspect the design specification)", err)
		}
	}

	createArgs := []string{"issue", "create", "--title", title, "--body-file", bodyArg}
	for _, l := range normalizedLabels {
		createArgs = append(createArgs, "--label", l)
	}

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

	var statusOut any
	if hasBoard && !exempt {
		statusOut = statusName
	}

	if opts.DryRun {
		commands := [][]string{append([]string{"gh"}, createArgs...)}
		if meta != nil {
			commands = append(commands,
				[]string{"gh", "project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber), "--owner", cfg.Board.Owner, "--url", "<created-issue-url>", "--format", "json"},
				[]string{"gh", "project", "item-edit", "--project-id", meta.ProjectID, "--id", "<item-id>", "--field-id", meta.StatusFieldID, "--single-select-option-id", meta.StatusOptions[statusName]},
			)
		}
		return shared.WriteJSON(outW, map[string]any{
			"dryRun":   true,
			"action":   "create",
			"exempt":   exempt,
			"status":   statusOut,
			"commands": commands,
		})
	}

	var out string
	if fromStdin {
		out, _, err = shared.RunCommandWithStdin(ctx, cfg.RepoRoot, body, "gh", createArgs...)
	} else {
		out, _, err = shared.RunCommand(ctx, cfg.RepoRoot, "gh", createArgs...)
	}
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	issueURL, issueNumStr := extractCreatedIssueURL(out)
	if issueURL == "" {
		return fmt.Errorf("[andon-issue] no Issue URL found in create output: %s", out)
	}
	issueNum, _ := strconv.Atoi(issueNumStr)

	if exempt {
		if opts.JSONOut {
			return shared.WriteJSON(outW, map[string]any{
				"action":      "create",
				"issue":       issueNum,
				"url":         issueURL,
				"exempt":      true,
				"boardSynced": false,
				"status":      nil,
			})
		}
		if hasBoard {
			_, _ = fmt.Fprintf(outW, "[andon-issue] Created exempt Issue: %s (excluded from Project #%d)\n", issueURL, cfg.Board.ProjectNumber)
		} else {
			_, _ = fmt.Fprintf(outW, "[andon-issue] Created exempt Issue: %s (no board configured; skipped sync)\n", issueURL)
		}
		return nil
	}
	if !hasBoard {
		if opts.JSONOut {
			return shared.WriteJSON(outW, map[string]any{
				"action":      "create",
				"issue":       issueNum,
				"url":         issueURL,
				"exempt":      false,
				"boardSynced": false,
				"status":      nil,
			})
		}
		_, _ = fmt.Fprintf(outW, "[andon-issue] Created Issue: %s (no board configured; skipped sync)\n", issueURL)
		return nil
	}
	if err := AddAndSetStatus(ctx, cfg, issueURL, statusKey, meta); err != nil {
		return fmt.Errorf("[andon-issue] Issue created (%s), but syncing to Project #%d failed (do not recreate; run `andon issue status %s %s` to retry sync): %w",
			issueURL, cfg.Board.ProjectNumber, issueNumStr, statusKey, err)
	}
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"action":      "create",
			"issue":       issueNum,
			"url":         issueURL,
			"exempt":      false,
			"boardSynced": true,
			"status":      statusName,
		})
	}
	_, _ = fmt.Fprintf(outW, "[andon-issue] Created Issue and synced to Project #%d (%s): %s\n", cfg.Board.ProjectNumber, statusName, issueURL)
	return nil
}

// UpdateIssueOptions configures `andon issue update`.
type UpdateIssueOptions struct {
	IssueRef string
	BodyFile string
	DryRun   bool
	JSONOut  bool
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
}

// UpdateIssue validates the Issue YAML contract and updates an existing Issue body.
func UpdateIssue(ctx context.Context, opts UpdateIssueOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	outW, _ := resolveWriters(opts.Stdout, opts.Stderr)
	issueNum, err := shared.ParsePositiveInt(opts.IssueRef, "issue#")
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	if strings.TrimSpace(opts.BodyFile) == "" {
		return fmt.Errorf("[andon-issue] missing required flag --body-file <path>")
	}
	body, fromStdin, bodyArg, err := shared.ReadBodyInput(cfg.RepoRoot, opts.BodyFile, opts.Stdin)
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}

	info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
		"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,labels")
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	if !cfg.IsIssueExempt(extractLabelNames(info.Labels)) {
		if _, err := shared.ValidateYAMLContract(body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return fmt.Errorf("[andon-issue] %w (run `andon guide design` to inspect the design specification)", err)
		}
	}

	editArgs := []string{"issue", "edit", strconv.Itoa(info.Number), "--body-file", bodyArg}
	if opts.DryRun {
		return shared.WriteJSON(outW, map[string]any{
			"dryRun":   true,
			"action":   "update",
			"issue":    info.Number,
			"url":      info.URL,
			"commands": [][]string{append([]string{"gh"}, editArgs...)},
		})
	}

	if fromStdin {
		_, _, err = shared.RunCommandWithStdin(ctx, cfg.RepoRoot, body, "gh", editArgs...)
	} else {
		_, _, err = shared.RunCommand(ctx, cfg.RepoRoot, "gh", editArgs...)
	}
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"action": "update",
			"issue":  info.Number,
			"url":    info.URL,
		})
	}
	_, _ = fmt.Fprintf(outW, "[andon-issue] Updated Issue #%d body: %s\n", info.Number, info.URL)
	return nil
}

// SyncIssueStatusOptions configures `andon issue status`.
type SyncIssueStatusOptions struct {
	IssueRef         string
	PositionalStatus string
	FlagStatus       string
	FlagChanged      bool
	DryRun           bool
	JSONOut          bool
	Stdout           io.Writer
	Stderr           io.Writer
}

// SyncIssueStatus idempotently adds an Issue to the configured Project board and updates its status.
func SyncIssueStatus(ctx context.Context, opts SyncIssueStatusOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	outW, _ := resolveWriters(opts.Stdout, opts.Stderr)
	if !cfg.HasBoard() {
		return fmt.Errorf("[andon-issue] andon.yaml.board is not configured; cannot sync board status")
	}
	issueNum, err := shared.ParsePositiveInt(opts.IssueRef, "issue#")
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	statusKey := "todo"
	hasPos := opts.PositionalStatus != ""
	if opts.FlagChanged && hasPos {
		pos := strings.TrimSpace(opts.PositionalStatus)
		flg := strings.TrimSpace(opts.FlagStatus)
		if pos != flg {
			return fmt.Errorf("[andon-issue] conflicting positional status %q and --status %q", pos, flg)
		}
		statusKey = flg
	} else if opts.FlagChanged {
		statusKey = strings.TrimSpace(opts.FlagStatus)
	} else if hasPos {
		statusKey = strings.TrimSpace(opts.PositionalStatus)
	}
	statusName, ok := cfg.Board.Statuses[statusKey]
	if !ok {
		return fmt.Errorf("[andon-issue] status supports only: %s, got: %q", sortedStatusKeys(cfg.Board.Statuses), statusKey)
	}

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
	if opts.DryRun {
		return shared.WriteJSON(outW, map[string]any{
			"dryRun": true,
			"action": "board-sync",
			"issue":  info.Number,
			"url":    info.URL,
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
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"action":      "board-sync",
			"issue":       info.Number,
			"url":         info.URL,
			"boardSynced": true,
			"status":      statusName,
		})
	}
	_, _ = fmt.Fprintf(outW, "[andon-issue] Synced Issue #%d to Project #%d (%s)\n", info.Number, cfg.Board.ProjectNumber, statusName)
	return nil
}

// TemplateOptions configures `andon issue template` and `andon pr template`.
type TemplateOptions struct {
	JSONOut bool
	Stdout  io.Writer
	Stderr  io.Writer
}

// PrintIssueTemplate renders a ready-to-edit Issue markdown skeleton derived from andon.yaml.
func PrintIssueTemplate(opts TemplateOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	return writeContractTemplate(opts, "issue", cfg.Issue.Contract, cfg.Issue.RequiredKeys, []string{
		"## 1. Goal",
		"## 2. Design",
		"## 3. Execution Plan",
		"## 4. Acceptance Criteria",
	})
}

// PrintPRTemplate renders a ready-to-edit PR markdown skeleton derived from andon.yaml.
func PrintPRTemplate(opts TemplateOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	return writeContractTemplate(opts, "pr", cfg.PR.Contract, cfg.PR.RequiredKeys, []string{
		"## Summary",
		"## Verification",
	})
}

func writeContractTemplate(opts TemplateOptions, kind string, contractNode yaml.Node, requiredKeys []string, sections []string) error {
	outW, _ := resolveWriters(opts.Stdout, opts.Stderr)
	rendered, err := renderContractTemplate(contractNode, requiredKeys, sections)
	if err != nil {
		return fmt.Errorf("[andon-%s] %w", kind, err)
	}
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"action":       "template",
			"kind":         kind,
			"requiredKeys": requiredKeys,
			"template":     rendered,
		})
	}
	_, err = fmt.Fprint(outW, rendered)
	return err
}

func renderContractTemplate(contractNode yaml.Node, requiredKeys, sections []string) (string, error) {
	nodeMap := make(map[string]*yaml.Node, len(requiredKeys))
	if contractNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(contractNode.Content); i += 2 {
			k := strings.TrimSpace(contractNode.Content[i].Value)
			if k != "" {
				nodeMap[k] = contractNode.Content[i+1]
			}
		}
	}

	root := &yaml.Node{Kind: yaml.MappingNode}
	for _, key := range requiredKeys {
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
		valNode := templateValueNode(key, nodeMap[key])
		root.Content = append(root.Content, keyNode, valNode)
	}

	yamlBytes, err := yaml.Marshal(root)
	if err != nil {
		return "", fmt.Errorf("failed to marshal template YAML contract: %w", err)
	}

	var b strings.Builder
	b.WriteString("```yaml\n")
	b.Write(yamlBytes)
	b.WriteString("```\n")
	for _, heading := range sections {
		b.WriteString("\n")
		b.WriteString(heading)
		b.WriteString("\n\n")
	}
	return b.String(), nil
}

func templateValueNode(key string, schemaNode *yaml.Node) *yaml.Node {
	for schemaNode != nil && schemaNode.Kind == yaml.AliasNode && schemaNode.Alias != nil {
		schemaNode = schemaNode.Alias
	}
	switch key {
	case "issue":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "#123"}
	case "deviations":
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "none"}
	}
	if schemaNode != nil {
		switch schemaNode.Kind {
		case yaml.SequenceNode:
			return &yaml.Node{
				Kind: yaml.SequenceNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "<" + key + ">"},
				},
			}
		case yaml.MappingNode:
			if len(schemaNode.Content) >= 2 {
				out := &yaml.Node{Kind: yaml.MappingNode}
				for i := 0; i+1 < len(schemaNode.Content); i += 2 {
					subKey := strings.TrimSpace(schemaNode.Content[i].Value)
					if subKey == "" {
						continue
					}
					out.Content = append(out.Content,
						&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: subKey},
						templateValueNode(subKey, schemaNode.Content[i+1]),
					)
				}
				if len(out.Content) > 0 {
					return out
				}
			}
			return &yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "key"},
					{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "<value>"},
				},
			}
		}
	}
	switch key {
	case "scope", "invariants", "non_goals", "acceptance", "evidence":
		return &yaml.Node{
			Kind: yaml.SequenceNode,
			Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "<" + key + ">"},
			},
		}
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: "<" + key + ">"}
	}
}
