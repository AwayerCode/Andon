package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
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
	Title    string
	BodyFile string
	Labels   []string
	Design   bool
	DryRun   bool
	JSONOut  bool
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
}

// CreateIssue validates the Issue YAML contract (unless exempt or --design) and creates the issue on GitHub
// with canonical single-dimension Data status::* labels.
func CreateIssue(ctx context.Context, opts CreateIssueOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	outW, _ := resolveWriters(opts.Stdout, opts.Stderr)
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		return fmt.Errorf("[andon-issue] --title cannot be empty")
	}
	if strings.TrimSpace(opts.BodyFile) == "" {
		return fmt.Errorf("[andon-issue] missing required flag --body-file <path>")
	}

	body, fromStdin, bodyArg, err := shared.ReadBodyInput(cfg.RepoRoot, opts.BodyFile, opts.Stdin)
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}

	normalizedLabels := shared.SplitLabels(opts.Labels)
	exempt := cfg.IsIssueExempt(normalizedLabels)
	var targetStatus string
	if !exempt {
		if _, err := shared.ValidateYAMLContract(body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			if !opts.Design {
				return fmt.Errorf("[andon-issue] %w (run `andon guide design` to inspect the design specification, or pass --design to create a raw design-stage issue)", err)
			}
			targetStatus = LabelStatusDesign
		} else if opts.Design {
			targetStatus = LabelStatusDesign
		} else {
			targetStatus = LabelStatusImplement
		}
	}

	finalLabels := mergeCreateIssueLabels(normalizedLabels, targetStatus)
	parsedLabels := ParseDataLabels(finalLabels)

	createArgs := []string{"issue", "create", "--title", title, "--body-file", bodyArg}
	for _, l := range finalLabels {
		createArgs = append(createArgs, "--label", l)
	}

	if opts.DryRun {
		payload := map[string]any{
			"dryRun":   true,
			"action":   "create",
			"exempt":   exempt,
			"labels":   finalLabels,
			"commands": [][]string{append([]string{"gh"}, createArgs...)},
		}
		if parsedLabels.Status != "" {
			payload["status"] = parsedLabels.Status
		}
		return shared.WriteJSON(outW, payload)
	}

	if err := EnsureStatusLabels(ctx, cfg.RepoRoot, finalLabels); err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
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

	if opts.JSONOut {
		payload := map[string]any{
			"action": "create",
			"issue":  issueNum,
			"url":    issueURL,
			"exempt": exempt,
			"labels": finalLabels,
		}
		if parsedLabels.Status != "" {
			payload["status"] = parsedLabels.Status
		}
		return shared.WriteJSON(outW, payload)
	}
	if exempt {
		_, _ = fmt.Fprintf(outW, "[andon-issue] Created exempt Issue: %s\n", issueURL)
		return nil
	}
	_, _ = fmt.Fprintf(outW, "[andon-issue] Created Issue: %s (%s)\n", issueURL, targetStatus)
	return nil
}

// UpdateIssueOptions configures `andon issue update`.
type UpdateIssueOptions struct {
	IssueRef   string
	BodyFile   string
	KeepDesign bool
	DryRun     bool
	JSONOut    bool
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
}

// UpdateIssue validates the Issue YAML contract, updates an existing Issue body,
// and advances status::design issues to status::implement (clearing claim::*) unless KeepDesign is set.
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
	currentLabels := extractLabelNames(info.Labels)
	exempt := cfg.IsIssueExempt(currentLabels)
	if !exempt {
		if _, err := shared.ValidateYAMLContract(body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return fmt.Errorf("[andon-issue] %w (run `andon guide design` to inspect the design specification)", err)
		}
	}

	var labelPlan LabelTransitionPlan
	if !exempt && !opts.KeepDesign {
		parsed := ParseDataLabels(currentLabels)
		if parsed.Status == LabelStatusDesign {
			labelPlan, err = PlanStatusTransition(info.Number, currentLabels, LabelStatusImplement, true)
			if err != nil {
				return fmt.Errorf("[andon-issue] %w", err)
			}
		}
	}

	editArgs := []string{"issue", "edit", strconv.Itoa(info.Number), "--body-file", bodyArg}
	commands := [][]string{append([]string{"gh"}, editArgs...)}
	if !labelPlan.IsNoop() {
		commands = append(commands, append([]string{"gh"}, labelPlan.EditArgs()...))
	}
	if opts.DryRun {
		payload := map[string]any{
			"dryRun":   true,
			"action":   "update",
			"issue":    info.Number,
			"url":      info.URL,
			"exempt":   exempt,
			"commands": commands,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}

	if fromStdin {
		_, _, err = shared.RunCommandWithStdin(ctx, cfg.RepoRoot, body, "gh", editArgs...)
	} else {
		_, _, err = shared.RunCommand(ctx, cfg.RepoRoot, "gh", editArgs...)
	}
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	if !labelPlan.IsNoop() {
		if err := applyLabelTransitionPlan(ctx, cfg.RepoRoot, labelPlan); err != nil {
			return fmt.Errorf("[andon-issue] %w", err)
		}
	}
	if opts.JSONOut {
		payload := map[string]any{
			"action": "update",
			"issue":  info.Number,
			"url":    info.URL,
			"exempt": exempt,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}
	if !labelPlan.IsNoop() {
		_, _ = fmt.Fprintf(outW, "[andon-issue] Updated Issue #%d body (%s): %s\n", info.Number, labelPlan.Status, info.URL)
		return nil
	}
	_, _ = fmt.Fprintf(outW, "[andon-issue] Updated Issue #%d body: %s\n", info.Number, info.URL)
	return nil
}

// RecoverIssueOptions configures `andon issue recover`.
type RecoverIssueOptions struct {
	IssueRef string
	To       string
	DryRun   bool
	JSONOut  bool
	Stdout   io.Writer
	Stderr   io.Writer
}

// NormalizeRecoveryTarget normalizes --to values ("design"|"status::design"|"implement"|"status::implement").
func NormalizeRecoveryTarget(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RoleDesign, LabelStatusDesign:
		return LabelStatusDesign, nil
	case RoleImplement, LabelStatusImplement:
		return LabelStatusImplement, nil
	default:
		return "", fmt.Errorf("invalid recovery target %q (expected %s or %s)", raw, LabelStatusDesign, LabelStatusImplement)
	}
}

// RecoverIssue explicitly recovers an Issue from status::human to status::design or status::implement,
// writing a structured recovery anchor comment and clearing any claim::* labels.
func RecoverIssue(ctx context.Context, opts RecoverIssueOptions) error {
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	outW, _ := resolveWriters(opts.Stdout, opts.Stderr)
	issueNum, err := shared.ParsePositiveInt(opts.IssueRef, "issue#")
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	targetStatus, err := NormalizeRecoveryTarget(opts.To)
	if err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}

	if opts.DryRun {
		info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,url,labels")
		if err != nil {
			return fmt.Errorf("[andon-issue] %w", err)
		}
		currentLabels := extractLabelNames(info.Labels)
		parsed := ParseDataLabels(currentLabels)
		if len(parsed.Statuses) != 1 || parsed.Status != LabelStatusHuman {
			return fmt.Errorf("[andon-issue] cannot recover issue #%d: current status is %q, expected %s", issueNum, strings.Join(parsed.Statuses, ", "), LabelStatusHuman)
		}
		labelPlan, err := PlanStatusTransition(issueNum, currentLabels, targetStatus, true)
		if err != nil {
			return fmt.Errorf("[andon-issue] %w", err)
		}
		commands := [][]string{
			{"gh", "issue", "comment", strconv.Itoa(issueNum), "--body-file", "-"},
		}
		if !labelPlan.IsNoop() {
			commands = append(commands, append([]string{"gh"}, labelPlan.EditArgs()...))
		}
		payload := map[string]any{
			"dryRun":   true,
			"action":   "recover",
			"issue":    issueNum,
			"url":      info.URL,
			"from":     LabelStatusHuman,
			"status":   targetStatus,
			"commands": commands,
		}
		attachLabelTransitionJSON(payload, labelPlan)
		return shared.WriteJSON(outW, payload)
	}

	if err := RecoverFromHuman(ctx, cfg, issueNum, targetStatus); err != nil {
		return fmt.Errorf("[andon-issue] %w", err)
	}
	if opts.JSONOut {
		return shared.WriteJSON(outW, map[string]any{
			"action": "recover",
			"issue":  issueNum,
			"from":   LabelStatusHuman,
			"status": targetStatus,
		})
	}
	_, _ = fmt.Fprintf(outW, "[andon-issue] Recovered Issue #%d (%s -> %s)\n", issueNum, LabelStatusHuman, targetStatus)
	return nil
}

// CommentIssue posts a markdown comment onto a GitHub Issue via REST API (with `gh issue comment` fallback).
func CommentIssue(ctx context.Context, cfg *shared.Config, issueNum int, body string) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("comment body cannot be empty")
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		commentPath := fmt.Sprintf("/repos/%s/%s/issues/%d/comments",
			url.PathEscape(target.owner), url.PathEscape(target.repo), issueNum)
		_, err := target.doREST(ctx, http.MethodPost, commentPath, map[string]string{"body": body}, nil)
		return err
	}
	_, _, err := shared.RunCommandWithStdin(ctx, cfg.RepoRoot, body, "gh",
		"issue", "comment", strconv.Itoa(issueNum), "--body-file", "-")
	return err
}

// FetchIssue fetches a single GitHub Issue including its labels and comment timeline.
func FetchIssue(ctx context.Context, cfg *shared.Config, issueNum int) (IssueSummary, error) {
	if cfg == nil {
		return IssueSummary{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return IssueSummary{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $number: Int!) {
			repository(owner: $owner, name: $name) {
				issue(number: $number) {
					number
					title
					body
					url
					state
					labels(first: 100) {
						nodes {
							name
						}
					}
					comments(last: 100) {
						nodes {
							body
							createdAt
						}
					}
				}
			}
		}`
		var data struct {
			Repository *struct {
				Issue *graphQLIssueNode `json:"issue"`
			} `json:"repository"`
		}
		err := target.doGraphQL(ctx, query, map[string]any{
			"owner":  target.owner,
			"name":   target.repo,
			"number": issueNum,
		}, &data, true)
		if err != nil {
			return IssueSummary{}, err
		}
		if data.Repository == nil {
			return IssueSummary{}, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
		}
		if data.Repository.Issue == nil {
			return IssueSummary{}, fmt.Errorf("GitHub issue #%d not found", issueNum)
		}
		items := toIssueSummaries([]graphQLIssueNode{*data.Repository.Issue})
		return items[0], nil
	}
	return shared.RunJSON[IssueSummary](ctx, cfg.RepoRoot, "gh",
		"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state,labels,comments")
}

// FetchIssueComments fetches the live comment timeline for a single GitHub Issue.
func FetchIssueComments(ctx context.Context, cfg *shared.Config, issueNum int) ([]ReviewRecord, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return nil, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $number: Int!) {
			repository(owner: $owner, name: $name) {
				issue(number: $number) {
					comments(last: 100) {
						nodes {
							body
							createdAt
						}
					}
				}
			}
		}`
		var data struct {
			Repository *struct {
				Issue *struct {
					Comments struct {
						Nodes []ReviewRecord `json:"nodes"`
					} `json:"comments"`
				} `json:"issue"`
			} `json:"repository"`
		}
		err := target.doGraphQL(ctx, query, map[string]any{
			"owner":  target.owner,
			"name":   target.repo,
			"number": issueNum,
		}, &data, true)
		if err != nil {
			return nil, err
		}
		if data.Repository == nil {
			return nil, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
		}
		if data.Repository.Issue == nil {
			return nil, fmt.Errorf("GitHub issue #%d not found", issueNum)
		}
		if data.Repository.Issue.Comments.Nodes == nil {
			return []ReviewRecord{}, nil
		}
		return data.Repository.Issue.Comments.Nodes, nil
	}
	var view struct {
		Comments []ReviewRecord `json:"comments"`
	}
	view, err := shared.RunJSON[struct {
		Comments []ReviewRecord `json:"comments"`
	}](ctx, cfg.RepoRoot, "gh", "issue", "view", strconv.Itoa(issueNum), "--json", "comments")
	if err != nil {
		return nil, err
	}
	if view.Comments == nil {
		return []ReviewRecord{}, nil
	}
	return view.Comments, nil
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
