package github

import (
	"context"
	"fmt"
	"strconv"
	"sync"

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

// DataLabels parses canonical status::* and claim::* labels attached to the issue.
func (i IssueSummary) DataLabels() DataLabelState {
	return ParseDataLabels(i.LabelNames())
}

// TaskStatusLabels parses canonical orthogonal task::* and status::* labels attached to the issue.
func (i IssueSummary) TaskStatusLabels() TaskStatusState {
	return ParseTaskStatusLabels(i.LabelNames())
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

const (
	graphQLIssuesSelection = `
		issues(states: OPEN, first: $limit, orderBy: {field: CREATED_AT, direction: DESC}) {
			nodes {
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
		}`

	graphQLPRsSelection = `
		pullRequests(states: OPEN, first: $limit, baseRefName: $baseRef, orderBy: {field: CREATED_AT, direction: DESC}) {
			nodes {
				number
				title
				body
				url
				state
				isDraft
				isCrossRepository
				baseRefName
				headRefName
				headRefOid
				reviewDecision
				mergeable
				mergeStateStatus
				labels(first: 100) {
					nodes {
						name
					}
				}
				reviews(last: 100) {
					nodes {
						state
						body
						submittedAt
						createdAt
						commit {
							oid
						}
					}
				}
				comments(last: 100) {
					nodes {
						body
						createdAt
					}
				}
				statusCheckRollup {
					contexts(first: 100) {
						nodes {
							__typename
							... on CheckRun {
								name
								status
								conclusion
							}
							... on StatusContext {
								context
								state
							}
						}
					}
				}
			}
		}`
)

type graphQLLabelConnection struct {
	Nodes []ghLabel `json:"nodes"`
}

type graphQLIssueNode struct {
	Number   int                    `json:"number"`
	Title    string                 `json:"title"`
	Body     string                 `json:"body"`
	URL      string                 `json:"url"`
	State    string                 `json:"state"`
	Labels   graphQLLabelConnection `json:"labels"`
	Comments struct {
		Nodes []ReviewRecord `json:"nodes"`
	} `json:"comments"`
}

type graphQLPRNode struct {
	Number            int                    `json:"number"`
	Title             string                 `json:"title"`
	Body              string                 `json:"body"`
	URL               string                 `json:"url"`
	State             string                 `json:"state"`
	IsDraft           bool                   `json:"isDraft"`
	IsCrossRepository bool                   `json:"isCrossRepository"`
	BaseRefName       string                 `json:"baseRefName"`
	HeadRefName       string                 `json:"headRefName"`
	HeadRefOID        string                 `json:"headRefOid"`
	ReviewDecision    string                 `json:"reviewDecision"`
	Mergeable         string                 `json:"mergeable"`
	MergeStateStatus  string                 `json:"mergeStateStatus"`
	Labels            graphQLLabelConnection `json:"labels"`
	Reviews           struct {
		Nodes []ReviewRecord `json:"nodes"`
	} `json:"reviews"`
	Comments struct {
		Nodes []ReviewRecord `json:"nodes"`
	} `json:"comments"`
	StatusCheckRollup *struct {
		Contexts struct {
			Nodes []StatusCheckRecord `json:"nodes"`
		} `json:"contexts"`
	} `json:"statusCheckRollup"`
}

type graphQLRepositoryListData struct {
	Repository *struct {
		Issues *struct {
			Nodes []graphQLIssueNode `json:"nodes"`
		} `json:"issues"`
		PullRequests *struct {
			Nodes []graphQLPRNode `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

func toIssueSummaries(nodes []graphQLIssueNode) []IssueSummary {
	out := make([]IssueSummary, 0, len(nodes))
	for _, n := range nodes {
		labels := n.Labels.Nodes
		if labels == nil {
			labels = []ghLabel{}
		}
		comments := n.Comments.Nodes
		if comments == nil {
			comments = []ReviewRecord{}
		}
		out = append(out, IssueSummary{
			Number:   n.Number,
			Title:    n.Title,
			Body:     n.Body,
			URL:      n.URL,
			State:    n.State,
			Labels:   labels,
			Comments: comments,
		})
	}
	return out
}

func toPRSummaries(nodes []graphQLPRNode) []PRSummary {
	out := make([]PRSummary, 0, len(nodes))
	for _, n := range nodes {
		labels := n.Labels.Nodes
		if labels == nil {
			labels = []ghLabel{}
		}
		reviews := n.Reviews.Nodes
		if reviews == nil {
			reviews = []ReviewRecord{}
		}
		comments := n.Comments.Nodes
		if comments == nil {
			comments = []ReviewRecord{}
		}
		var checks []StatusCheckRecord
		if n.StatusCheckRollup != nil && n.StatusCheckRollup.Contexts.Nodes != nil {
			checks = n.StatusCheckRollup.Contexts.Nodes
		} else {
			checks = []StatusCheckRecord{}
		}
		out = append(out, PRSummary{
			Number:            n.Number,
			Title:             n.Title,
			Body:              n.Body,
			URL:               n.URL,
			State:             n.State,
			IsDraft:           n.IsDraft,
			IsCrossRepository: n.IsCrossRepository,
			BaseRefName:       n.BaseRefName,
			HeadRefName:       n.HeadRefName,
			HeadRefOID:        n.HeadRefOID,
			ReviewDecision:    n.ReviewDecision,
			Mergeable:         n.Mergeable,
			MergeStateStatus:  n.MergeStateStatus,
			Labels:            labels,
			Reviews:           reviews,
			Comments:          comments,
			StatusCheckRollup: checks,
		})
	}
	return out
}

// ListOpenIssues queries live open Issues from GitHub without local caching.
func ListOpenIssues(ctx context.Context, cfg *shared.Config) ([]IssueSummary, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $limit: Int!) {
			repository(owner: $owner, name: $name) {` + graphQLIssuesSelection + `
			}
		}`
		var data graphQLRepositoryListData
		err := target.doGraphQL(ctx, query, map[string]any{
			"owner": target.owner,
			"name":  target.repo,
			"limit": ListLimit,
		}, &data, true)
		if err != nil {
			return nil, err
		}
		if data.Repository == nil || data.Repository.Issues == nil {
			return nil, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
		}
		return toIssueSummaries(data.Repository.Issues.Nodes), nil
	}
	return listOpenIssuesCLI(ctx, cfg)
}

func listOpenIssuesCLI(ctx context.Context, cfg *shared.Config) ([]IssueSummary, error) {
	return shared.RunJSON[[]IssueSummary](ctx, cfg.RepoRoot, "gh",
		"issue", "list", "--state", "open", "--limit", strconv.Itoa(ListLimit),
		"--json", "number,title,body,url,state,labels,comments")
}

// ListOpenPRs queries live open PRs targeting cfg.PR.TargetBranch without local caching.
func ListOpenPRs(ctx context.Context, cfg *shared.Config) ([]PRSummary, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $limit: Int!, $baseRef: String) {
			repository(owner: $owner, name: $name) {` + graphQLPRsSelection + `
			}
		}`
		var baseRef any
		if cfg.PR.TargetBranch != "" {
			baseRef = cfg.PR.TargetBranch
		}
		var data graphQLRepositoryListData
		err := target.doGraphQL(ctx, query, map[string]any{
			"owner":   target.owner,
			"name":    target.repo,
			"limit":   ListLimit,
			"baseRef": baseRef,
		}, &data, true)
		if err != nil {
			return nil, err
		}
		if data.Repository == nil || data.Repository.PullRequests == nil {
			return nil, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
		}
		return toPRSummaries(data.Repository.PullRequests.Nodes), nil
	}
	return listOpenPRsCLI(ctx, cfg)
}

func listOpenPRsCLI(ctx context.Context, cfg *shared.Config) ([]PRSummary, error) {
	return shared.RunJSON[[]PRSummary](ctx, cfg.RepoRoot, "gh",
		"pr", "list", "--state", "open", "--base", cfg.PR.TargetBranch, "--limit", strconv.Itoa(ListLimit),
		"--json", "number,title,body,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,reviewDecision,mergeable,mergeStateStatus,labels,reviews,comments,statusCheckRollup")
}

// ListOpenIssuesAndPRs fetches open Issues and open PRs targeting cfg.PR.TargetBranch in a single
// GraphQL HTTP round-trip when using the persistent HTTP/2 client, falling back to parallel
// `gh` CLI queries when a custom CommandExecutor is active or token/remote resolution fails.
func ListOpenIssuesAndPRs(ctx context.Context, cfg *shared.Config) ([]IssueSummary, []PRSummary, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("config cannot be nil")
	}
	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		query := `query($owner: String!, $name: String!, $limit: Int!, $baseRef: String) {
			repository(owner: $owner, name: $name) {` + graphQLIssuesSelection + graphQLPRsSelection + `
			}
		}`
		var baseRef any
		if cfg.PR.TargetBranch != "" {
			baseRef = cfg.PR.TargetBranch
		}
		var data graphQLRepositoryListData
		err := target.doGraphQL(ctx, query, map[string]any{
			"owner":   target.owner,
			"name":    target.repo,
			"limit":   ListLimit,
			"baseRef": baseRef,
		}, &data, true)
		if err != nil {
			return nil, nil, err
		}
		if data.Repository == nil || data.Repository.Issues == nil || data.Repository.PullRequests == nil {
			return nil, nil, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
		}
		return toIssueSummaries(data.Repository.Issues.Nodes), toPRSummaries(data.Repository.PullRequests.Nodes), nil
	}

	var (
		issues []IssueSummary
		prs    []PRSummary
		issErr error
		prErr  error
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		issues, issErr = listOpenIssuesCLI(ctx, cfg)
	}()
	go func() {
		defer wg.Done()
		prs, prErr = listOpenPRsCLI(ctx, cfg)
	}()
	wg.Wait()
	if issErr != nil {
		return nil, nil, issErr
	}
	if prErr != nil {
		return nil, nil, prErr
	}
	return issues, prs, nil
}
