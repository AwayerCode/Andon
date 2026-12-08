package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// ColumnSpec describes one canonical status::* column on the Tasks board.
type ColumnSpec struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

// CanonicalColumns defines the four orthogonal status::* columns in display order.
var CanonicalColumns = []ColumnSpec{
	{Title: "Todo", Status: github.LabelStatusTodo},
	{Title: "In Progress", Status: github.LabelStatusInProgress},
	{Title: "Block", Status: github.LabelStatusBlock},
	{Title: "Done", Status: github.LabelStatusDone},
}

// Snapshot is an immutable, pure-data observation of GitHub task::* x status::* state at FetchedAt.
type Snapshot struct {
	RepoName     string    `json:"repoName"`
	TargetBranch string    `json:"targetBranch,omitempty"`
	ReworkLimit  int       `json:"reworkLimit"`
	FetchedAt    time.Time `json:"fetchedAt"`
	Cards        []Card    `json:"cards"`
}

// CardsForColumn returns all cards assigned to the given canonical status column.
func (s *Snapshot) CardsForColumn(status string) []Card {
	if s == nil {
		return nil
	}
	var out []Card
	for _, c := range s.Cards {
		if c.ColumnStatus == status {
			out = append(out, c)
		}
	}
	return out
}

// ColumnCounts returns the number of cards in each canonical status column.
func (s *Snapshot) ColumnCounts() [4]int {
	var counts [4]int
	if s == nil {
		return counts
	}
	for _, c := range s.Cards {
		if idx := columnOrder(c.ColumnStatus); idx >= 0 && idx < len(counts) {
			counts[idx]++
		}
	}
	return counts
}

// Card represents a single managed GitHub Issue rendered on the Tasks board.
type Card struct {
	IssueNumber     int       `json:"issueNumber"`
	Title           string    `json:"title"`
	URL             string    `json:"url,omitempty"`
	State           string    `json:"state,omitempty"`
	Task            string    `json:"task,omitempty"`         // Canonical task::* label (may be empty if invalid)
	TaskRole        string    `json:"taskRole,omitempty"`     // design | implement | verify
	Status          string    `json:"status,omitempty"`       // Canonical status::* label (may be empty if invalid)
	ColumnStatus    string    `json:"columnStatus"`           // Canonical column status (invalid labels route to status::block)
	ActiveWorker    string    `json:"activeWorker,omitempty"` // Local workerID running this Issue (auto mode only)
	PRNumber        int       `json:"prNumber,omitempty"`
	PRTitle         string    `json:"prTitle,omitempty"`
	PRURL           string    `json:"prUrl,omitempty"`
	PRDraft         bool      `json:"prDraft,omitempty"`
	PRMergeable     string    `json:"prMergeable,omitempty"`
	OpenPRCount     int       `json:"openPrCount"`
	LinkedPRNumbers []int     `json:"linkedPrNumbers,omitempty"`
	CISummary       string    `json:"ciSummary,omitempty"`
	CIState         string    `json:"ciState"` // "green", "pending", "failed", "none"
	CIReason        string    `json:"ciReason,omitempty"`
	ReviewApproved  bool      `json:"reviewApproved,omitempty"`
	ReviewReason    string    `json:"reviewReason,omitempty"`
	ReworkRounds    int       `json:"reworkRounds"`
	ReworkLimit     int       `json:"reworkLimit"`
	Scope           []string  `json:"scope,omitempty"`
	Consistent      bool      `json:"consistent"`
	Blocked         bool      `json:"blocked,omitempty"`
	FactIssues      []string  `json:"factIssues,omitempty"`
	FactReason      string    `json:"factReason,omitempty"`
	BlockReason     string    `json:"blockReason,omitempty"`
	BlockTime       time.Time `json:"blockTime,omitempty"`
}

// CanUnblock reports whether this card is eligible for one-key Unblock (status::block -> status::todo).
func (c Card) CanUnblock() bool {
	return c.Status == github.LabelStatusBlock && c.Task != ""
}

// CanPromote reports whether this card is eligible for one-key Promote (task::design + status::done -> task::implement + status::todo).
func (c Card) CanPromote() bool {
	return c.Task == github.LabelTaskDesign && c.Status == github.LabelStatusDone
}

// MatchesFilter reports whether the card matches a case-insensitive search query.
func (c Card) MatchesFilter(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	if strings.Contains(fmt.Sprintf("#%d", c.IssueNumber), q) ||
		strings.Contains(strings.ToLower(c.Title), q) ||
		strings.Contains(strings.ToLower(c.Task), q) ||
		strings.Contains(strings.ToLower(c.TaskRole), q) ||
		strings.Contains(strings.ToLower(c.Status), q) ||
		strings.Contains(strings.ToLower(c.ActiveWorker), q) ||
		strings.Contains(strings.ToLower(c.BlockReason), q) ||
		strings.Contains(strings.ToLower(c.FactReason), q) ||
		strings.Contains(strings.ToLower(c.CISummary), q) {
		return true
	}
	if c.PRNumber > 0 && strings.Contains(fmt.Sprintf("#%d", c.PRNumber), q) {
		return true
	}
	if c.Blocked && strings.Contains("blocked", q) {
		return true
	}
	for _, s := range c.Scope {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}

// NewGitHubSnapshotLoader constructs the default live GitHub SnapshotLoader backed by source/github.
func NewGitHubSnapshotLoader(cfg *shared.Config, reworkLimit int) SnapshotLoader {
	effectiveReworkLimit := reworkLimit
	if cfg != nil && effectiveReworkLimit <= 0 {
		effectiveReworkLimit = cfg.EffectiveReworkLimit()
	}

	return SnapshotLoaderFunc(func(ctx context.Context) (*Snapshot, error) {
		if cfg == nil {
			return nil, fmt.Errorf("config cannot be nil")
		}

		var (
			openIssues   []github.IssueSummary
			prs          []github.PRSummary
			openErr      error
			closedIssues []github.IssueSummary
			wg           sync.WaitGroup
		)

		wg.Add(2)
		go func() {
			defer wg.Done()
			openIssues, prs, openErr = github.ListOpenIssuesAndPRs(ctx, cfg)
		}()
		go func() {
			defer wg.Done()
			// Best-effort fetch of recently closed status::done issues so the Done column
			// populates on live repositories without failing if unavailable in restricted mocks.
			items, err := shared.RunJSON[[]github.IssueSummary](ctx, cfg.RepoRoot, "gh",
				"issue", "list", "--state", "closed", "--label", github.LabelStatusDone,
				"--limit", "25", "--json", "number,title,body,url,state,labels,comments")
			if err == nil {
				closedIssues = items
			}
		}()
		wg.Wait()

		if openErr != nil {
			return nil, openErr
		}

		merged := mergeIssueSummaries(openIssues, closedIssues)
		return BuildSnapshot(cfg, merged, prs, effectiveReworkLimit, time.Now().UTC()), nil
	})
}

func mergeIssueSummaries(openIssues, closedIssues []github.IssueSummary) []github.IssueSummary {
	if len(closedIssues) == 0 {
		return openIssues
	}
	seen := make(map[int]struct{}, len(openIssues))
	out := make([]github.IssueSummary, 0, len(openIssues)+len(closedIssues))
	for _, iss := range openIssues {
		seen[iss.Number] = struct{}{}
		out = append(out, iss)
	}
	for _, iss := range closedIssues {
		if _, dup := seen[iss.Number]; dup {
			continue
		}
		seen[iss.Number] = struct{}{}
		out = append(out, iss)
	}
	return out
}

// BuildSnapshot transforms raw GitHub Issue and PR summaries into a pure read-only Tasks Snapshot
// using source/github orthogonal task::* x status::* rules, fact consistency, CI/review gates,
// and online rework counting.
func BuildSnapshot(cfg *shared.Config, issues []github.IssueSummary, prs []github.PRSummary, reworkLimit int, now time.Time) *Snapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if reworkLimit <= 0 {
		if cfg != nil {
			reworkLimit = cfg.EffectiveReworkLimit()
		} else {
			reworkLimit = shared.DefaultReworkLimit
		}
	}

	repoName := "Andon"
	targetBranch := ""
	var requiredKeys []string
	if cfg != nil {
		if cfg.RepoRoot != "" {
			repoName = filepath.Base(cfg.RepoRoot)
		}
		targetBranch = cfg.PR.TargetBranch
		requiredKeys = cfg.Issue.RequiredKeys
	}
	if len(requiredKeys) == 0 {
		requiredKeys = shared.DefaultIssueRequiredKeys
	}

	prByNum := make(map[int]github.PRSummary, len(prs))
	for _, pr := range prs {
		prByNum[pr.Number] = pr
	}

	cards := make([]Card, 0, len(issues))
	for _, iss := range issues {
		labels := iss.LabelNames()
		if cfg != nil && cfg.IsIssueExempt(labels) {
			continue
		}
		ts := github.ParseTaskStatusLabels(labels)
		if !ts.Managed {
			continue
		}

		facts := github.CheckTaskFactConsistency(iss, prs, requiredKeys, reworkLimit)
		colStatus := resolveColumnStatus(ts)

		card := Card{
			IssueNumber:     iss.Number,
			Title:           iss.Title,
			URL:             iss.URL,
			State:           iss.State,
			Task:            ts.Task,
			TaskRole:        ts.Role,
			Status:          ts.Status,
			ColumnStatus:    colStatus,
			OpenPRCount:     facts.OpenPRCount,
			LinkedPRNumbers: append([]int(nil), facts.LinkedPRNumbers...),
			ReworkRounds:    facts.ReworkRounds,
			ReworkLimit:     reworkLimit,
			Consistent:      facts.OK,
			Blocked:         colStatus == github.LabelStatusBlock || facts.ShouldBlock,
			FactIssues:      append([]string(nil), facts.Issues...),
			FactReason:      facts.Reason,
			CIState:         "none",
		}

		if fields, err := shared.ValidateYAMLContract(iss.Body, requiredKeys, "Issue"); err == nil {
			card.Scope = github.ExtractIssueScope(fields)
		}

		if len(facts.LinkedPRNumbers) == 1 {
			if pr, ok := prByNum[facts.LinkedPRNumbers[0]]; ok {
				card.PRNumber = pr.Number
				card.PRTitle = pr.Title
				card.PRURL = pr.URL
				card.PRDraft = pr.IsDraft
				card.PRMergeable = pr.Mergeable
				card.CISummary = github.FormatCIChecksSummary(pr.StatusCheckRollup)
				ciRes := github.EvaluateCIChecks(pr.StatusCheckRollup)
				card.CIReason = ciRes.Reason
				switch {
				case len(pr.StatusCheckRollup) == 0:
					card.CIState = "none"
				case len(ciRes.Failed) > 0:
					card.CIState = "failed"
				case len(ciRes.Pending) > 0:
					card.CIState = "pending"
				default:
					card.CIState = "green"
				}
				approved, revReason := github.EvaluateReviewApproval(pr.HeadRefOID, pr.ReviewDecision, pr.Reviews, pr.Comments)
				card.ReviewApproved = approved
				card.ReviewReason = revReason
			}
		}

		if colStatus == github.LabelStatusBlock {
			reason, tsBlock := ExtractLatestBlock(iss.Comments)
			if reason == "" && !facts.OK {
				reason = facts.Reason
			}
			card.BlockReason = reason
			card.BlockTime = tsBlock
		}

		cards = append(cards, card)
	}

	sort.Slice(cards, func(i, j int) bool {
		ci, cj := columnOrder(cards[i].ColumnStatus), columnOrder(cards[j].ColumnStatus)
		if ci != cj {
			return ci < cj
		}
		if cards[i].ColumnStatus == github.LabelStatusDone {
			return cards[i].IssueNumber > cards[j].IssueNumber
		}
		return cards[i].IssueNumber < cards[j].IssueNumber
	})

	return &Snapshot{
		RepoName:     repoName,
		TargetBranch: targetBranch,
		ReworkLimit:  reworkLimit,
		FetchedAt:    now,
		Cards:        cards,
	}
}

func resolveColumnStatus(ts github.TaskStatusState) string {
	if !ts.Valid {
		return github.LabelStatusBlock
	}
	switch ts.Status {
	case github.LabelStatusTodo,
		github.LabelStatusInProgress,
		github.LabelStatusBlock,
		github.LabelStatusDone:
		return ts.Status
	default:
		return github.LabelStatusBlock
	}
}

func columnOrder(status string) int {
	for i, col := range CanonicalColumns {
		if col.Status == status {
			return i
		}
	}
	return len(CanonicalColumns)
}

var (
	blockMarkerRe = regexp.MustCompile(`<!--\s*andon:block\b([^>]*)-->`)
	blockPrefixRe = regexp.MustCompile("(?i)^blocked\\s+(?:on\\s+)?`?task::[a-z-]+`?\\s*\\(`?status::block`?\\)\\s*:\\s*")
)

// ExtractLatestBlock extracts the most recent structured block reason and timestamp
// posted via github.FormatBlockComment after the latest unblock/recovery anchor (if any).
func ExtractLatestBlock(comments []github.ReviewRecord) (string, time.Time) {
	recoveryTime, hasRecovery := github.LatestRecoveryTime(comments)

	type candidate struct {
		reason string
		ts     time.Time
		idx    int
	}
	var best *candidate

	for idx, rec := range comments {
		rawAttrs, ok := findUnquotedBlockAttrs(rec.Body)
		if !ok {
			continue
		}
		ts := parseBlockTime(rec, rawAttrs)
		if hasRecovery && !ts.IsZero() && !ts.After(recoveryTime) {
			continue
		}
		reason := cleanBlockBody(rec.Body)
		if reason == "" {
			continue
		}
		if best == nil || ts.After(best.ts) || (ts.Equal(best.ts) && idx > best.idx) {
			best = &candidate{reason: reason, ts: ts, idx: idx}
		}
	}

	if best == nil {
		return "", time.Time{}
	}
	return best.reason, best.ts
}

func findUnquotedBlockAttrs(body string) (string, bool) {
	var (
		inFence     bool
		fenceChar   byte
		fenceLength int
	)
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if len(line) >= 3 && (line[0] == '`' || line[0] == '~') {
			ch := line[0]
			n := 0
			for n < len(line) && line[n] == ch {
				n++
			}
			if n >= 3 {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLength = n
				} else if ch == fenceChar && n >= fenceLength && strings.TrimSpace(line[n:]) == "" {
					inFence = false
				}
				continue
			}
		}
		if inFence || strings.HasPrefix(line, ">") {
			continue
		}
		if m := blockMarkerRe.FindStringSubmatch(line); len(m) >= 2 {
			return m[1], true
		}
	}
	return "", false
}

func parseBlockTime(rec github.ReviewRecord, rawAttrs string) time.Time {
	for _, raw := range []string{rec.CreatedAt, rec.SubmittedAt} {
		if t, ok := parseRFC3339(raw); ok {
			return t
		}
	}
	for _, field := range strings.Fields(rawAttrs) {
		k, v, ok := strings.Cut(field, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "ts") {
			if t, okTS := parseRFC3339(v); okTS {
				return t
			}
		}
	}
	return time.Time{}
}

func parseRFC3339(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func cleanBlockBody(body string) string {
	stripped := blockMarkerRe.ReplaceAllString(body, "")
	stripped = strings.TrimSpace(stripped)
	if stripped == "" {
		return ""
	}
	stripped = blockPrefixRe.ReplaceAllString(stripped, "")
	return strings.TrimSpace(stripped)
}
