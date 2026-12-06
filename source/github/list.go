package github

import (
	"context"
	"strconv"

	"github.com/AwayerCode/Andon/source/shared"
)

// IssueSummary represents an open GitHub Issue returned by `gh issue list`.
type IssueSummary struct {
	Number   int            `json:"number"`
	Title    string         `json:"title"`
	Body     string         `json:"body"`
	URL      string         `json:"url"`
	State    string         `json:"state"`
	Labels   []ghLabel      `json:"labels"`
	Comments []ReviewRecord `json:"comments,omitempty"`
}

// LabelNames returns the plain label strings attached to the issue.
func (i IssueSummary) LabelNames() []string {
	return extractLabelNames(i.Labels)
}

// PipelineLabels parses canonical state:* and stage:* labels attached to the issue.
func (i IssueSummary) PipelineLabels() PipelineLabelState {
	return ParsePipelineLabels(i.LabelNames())
}

// PRSummary represents an open GitHub Pull Request returned by `gh pr list`.
type PRSummary struct {
	Number            int                 `json:"number"`
	Title             string              `json:"title"`
	Body              string              `json:"body"`
	URL               string              `json:"url"`
	State             string              `json:"state"`
	IsDraft           bool                `json:"isDraft"`
	IsCrossRepository bool                `json:"isCrossRepository"`
	BaseRefName       string              `json:"baseRefName"`
	HeadRefName       string              `json:"headRefName"`
	HeadRefOID        string              `json:"headRefOid"`
	ReviewDecision    string              `json:"reviewDecision"`
	Mergeable         string              `json:"mergeable"`
	MergeStateStatus  string              `json:"mergeStateStatus"`
	Labels            []ghLabel           `json:"labels"`
	Reviews           []ReviewRecord      `json:"reviews"`
	Comments          []ReviewRecord      `json:"comments"`
	StatusCheckRollup []StatusCheckRecord `json:"statusCheckRollup"`
}

// LabelNames returns the plain label strings attached to the PR.
func (p PRSummary) LabelNames() []string {
	return extractLabelNames(p.Labels)
}

// ListLimit is the per-query cap passed to `gh issue list` and `gh pr list`.
const ListLimit = 100

// ListOpenIssues queries live open Issues from GitHub without local caching.
func ListOpenIssues(ctx context.Context, cfg *shared.Config) ([]IssueSummary, error) {
	return shared.RunJSON[[]IssueSummary](ctx, cfg.RepoRoot, "gh",
		"issue", "list", "--state", "open", "--limit", strconv.Itoa(ListLimit),
		"--json", "number,title,body,url,state,labels,comments")
}

// ListOpenPRs queries live open PRs targeting cfg.PR.TargetBranch without local caching.
func ListOpenPRs(ctx context.Context, cfg *shared.Config) ([]PRSummary, error) {
	return shared.RunJSON[[]PRSummary](ctx, cfg.RepoRoot, "gh",
		"pr", "list", "--state", "open", "--base", cfg.PR.TargetBranch, "--limit", strconv.Itoa(ListLimit),
		"--json", "number,title,body,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,reviewDecision,mergeable,mergeStateStatus,labels,reviews,comments,statusCheckRollup")
}
