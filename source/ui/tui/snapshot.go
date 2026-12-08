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

// ColumnSpec describes one canonical single-dimension Data status column on the board.
type ColumnSpec struct {
	Title  string
	Status string
}

// CanonicalColumns defines the five single-dimension Data board columns in display order.
var CanonicalColumns = []ColumnSpec{
	{Title: "Design", Status: github.LabelStatusDesign},
	{Title: "Implement", Status: github.LabelStatusImplement},
	{Title: "Verify", Status: github.LabelStatusVerify},
	{Title: "Human", Status: github.LabelStatusHuman},
	{Title: "Done", Status: github.LabelStatusDone},
}

// RecoveryTargets lists the only legal target statuses when recovering an Issue from status::human.
var RecoveryTargets = []string{
	github.LabelStatusDesign,
	github.LabelStatusImplement,
}

// SnapshotLoader fetches a live, read-only Data snapshot from GitHub.
type SnapshotLoader interface {
	LoadSnapshot(ctx context.Context) (*Snapshot, error)
}

// SnapshotLoaderFunc adapts a plain function to SnapshotLoader.
type SnapshotLoaderFunc func(ctx context.Context) (*Snapshot, error)

// LoadSnapshot invokes f(ctx).
func (f SnapshotLoaderFunc) LoadSnapshot(ctx context.Context) (*Snapshot, error) {
	return f(ctx)
}

// RecoverFunc delegates human recovery for a status::human Issue (defaulting to github.RecoverFromHuman).
type RecoverFunc func(ctx context.Context, issueNum int, targetStatus string) error

// Snapshot is an immutable read-only observation of GitHub Data state at FetchedAt.
type Snapshot struct {
	RepoName     string
	TargetBranch string
	ReworkLimit  int
	ClaimTimeout time.Duration
	FetchedAt    time.Time
	Cards        []Card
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

// Card represents a single Data-managed GitHub Issue rendered on the read-only board.
type Card struct {
	IssueNumber      int
	Title            string
	URL              string
	State            string
	Status           string // Canonical status::* label (may be empty if labels are invalid)
	ColumnStatus     string // Canonical column status (invalid data labels route to status::human)
	Claim            string // Canonical claim::<role> label if present
	ClaimRole        string
	ClaimWorker      string
	ClaimStale       bool
	ClaimSince       time.Time
	PRNumber         int
	PRTitle          string
	PRURL            string
	PRDraft          bool
	PRMergeable      string
	OpenPRCount      int
	LinkedPRNumbers  []int
	CISummary        string
	CIState          string // "green", "pending", "failed", "none"
	CIReason         string
	ReviewApproved   bool
	ReviewReason     string
	ReworkRounds     int
	ReworkLimit      int
	Scope            []string
	Consistent       bool
	EscalateToHuman  bool
	FactIssues       []string
	FactReason       string
	EscalationReason string
	EscalationTime   time.Time
}

// CanRecover reports whether this card is eligible for explicit human recovery via RecoverFromHuman.
func (c Card) CanRecover() bool {
	return c.Status == github.LabelStatusHuman
}

// MatchesFilter reports whether the card matches a case-insensitive search query.
func (c Card) MatchesFilter(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	if strings.Contains(fmt.Sprintf("#%d", c.IssueNumber), q) ||
		strings.Contains(strings.ToLower(c.Title), q) ||
		strings.Contains(strings.ToLower(c.Status), q) ||
		strings.Contains(strings.ToLower(c.Claim), q) ||
		strings.Contains(strings.ToLower(c.ClaimWorker), q) ||
		strings.Contains(strings.ToLower(c.EscalationReason), q) ||
		strings.Contains(strings.ToLower(c.FactReason), q) ||
		strings.Contains(strings.ToLower(c.CISummary), q) {
		return true
	}
	if c.PRNumber > 0 && strings.Contains(fmt.Sprintf("#%d", c.PRNumber), q) {
		return true
	}
	if c.ClaimStale && strings.Contains("stale", q) {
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
func NewGitHubSnapshotLoader(cfg *shared.Config, reworkLimit int, claimTimeout time.Duration) SnapshotLoader {
	effectiveReworkLimit := reworkLimit
	effectiveClaimTimeout := claimTimeout
	if cfg != nil {
		if effectiveReworkLimit <= 0 {
			effectiveReworkLimit = cfg.EffectiveReworkLimit()
		}
		if effectiveClaimTimeout <= 0 {
			effectiveClaimTimeout = cfg.EffectiveClaimTimeout()
		}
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
		return BuildSnapshot(cfg, merged, prs, effectiveReworkLimit, effectiveClaimTimeout, time.Now().UTC()), nil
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

// BuildSnapshot transforms raw GitHub Issue and PR summaries into a pure read-only board Snapshot
// using source/github canonical Data rules (status::*, claim::<role>, stale-claim detection,
// fact consistency, CI/review gate summaries, and online rework round counting).
func BuildSnapshot(cfg *shared.Config, issues []github.IssueSummary, prs []github.PRSummary, reworkLimit int, claimTimeout time.Duration, now time.Time) *Snapshot {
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
	if claimTimeout <= 0 {
		if cfg != nil {
			claimTimeout = cfg.EffectiveClaimTimeout()
		} else {
			claimTimeout = shared.DefaultClaimTimeout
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
		dl := github.ParseDataLabels(labels)
		if !dl.HasAny() {
			continue
		}

		facts := github.CheckFactConsistency(iss, prs, requiredKeys, reworkLimit)
		colStatus := resolveColumnStatus(dl)

		card := Card{
			IssueNumber:     iss.Number,
			Title:           iss.Title,
			URL:             iss.URL,
			State:           iss.State,
			Status:          dl.Status,
			ColumnStatus:    colStatus,
			Claim:           dl.Claim,
			ClaimRole:       dl.ClaimRole,
			OpenPRCount:     facts.OpenPRCount,
			LinkedPRNumbers: append([]int(nil), facts.LinkedPRNumbers...),
			ReworkRounds:    facts.ReworkRounds,
			ReworkLimit:     reworkLimit,
			Consistent:      facts.OK,
			EscalateToHuman: facts.EscalateToHuman,
			FactIssues:      append([]string(nil), facts.Issues...),
			FactReason:      facts.Reason,
			CIState:         "none",
		}

		if fields, err := shared.ValidateYAMLContract(iss.Body, requiredKeys, "Issue"); err == nil {
			card.Scope = github.ExtractIssueScope(fields)
		}

		if dl.Claim != "" {
			if github.IsClaimStale(iss.Comments, now, claimTimeout) {
				card.ClaimStale = true
			} else if winner, ok := github.ArbitrateClaimWinner(iss.Comments, dl.ClaimRole, now, claimTimeout); ok {
				card.ClaimWorker = winner.WorkerID
				card.ClaimSince = winner.Timestamp
			}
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

		if colStatus == github.LabelStatusHuman {
			reason, ts := ExtractLatestEscalation(iss.Comments)
			if reason == "" && !facts.OK {
				reason = facts.Reason
			}
			card.EscalationReason = reason
			card.EscalationTime = ts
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
		ClaimTimeout: claimTimeout,
		FetchedAt:    now,
		Cards:        cards,
	}
}

func resolveColumnStatus(dl github.DataLabelState) string {
	switch dl.Status {
	case github.LabelStatusDesign,
		github.LabelStatusImplement,
		github.LabelStatusVerify,
		github.LabelStatusHuman,
		github.LabelStatusDone:
		return dl.Status
	default:
		return github.LabelStatusHuman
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
	escalateMarkerRe = regexp.MustCompile(`<!--\s*andon:escalate\b([^>]*)-->`)
	escalatePrefixRe = regexp.MustCompile("(?i)^escalated\\s+to\\s+`?status::human`?\\s*:\\s*")
)

// ExtractLatestEscalation extracts the most recent structured escalation reason and timestamp
// posted via github.FormatEscalationComment after the latest recovery anchor (if any).
func ExtractLatestEscalation(comments []github.ReviewRecord) (string, time.Time) {
	recoveryTime, hasRecovery := github.LatestRecoveryTime(comments)

	type candidate struct {
		reason string
		ts     time.Time
		idx    int
	}
	var best *candidate

	for idx, rec := range comments {
		rawAttrs, ok := findUnquotedEscalateAttrs(rec.Body)
		if !ok {
			continue
		}
		ts := parseEscalationTime(rec, rawAttrs)
		if hasRecovery && !ts.IsZero() && !ts.After(recoveryTime) {
			continue
		}
		reason := cleanEscalationBody(rec.Body)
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

func findUnquotedEscalateAttrs(body string) (string, bool) {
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
		if m := escalateMarkerRe.FindStringSubmatch(line); len(m) >= 2 {
			return m[1], true
		}
	}
	return "", false
}

func parseEscalationTime(rec github.ReviewRecord, rawAttrs string) time.Time {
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

func cleanEscalationBody(body string) string {
	stripped := escalateMarkerRe.ReplaceAllString(body, "")
	stripped = strings.TrimSpace(stripped)
	if stripped == "" {
		return ""
	}
	stripped = escalatePrefixRe.ReplaceAllString(stripped, "")
	return strings.TrimSpace(stripped)
}
