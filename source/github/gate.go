package github

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/shared"
)

type ReviewCommit struct {
	OID string `json:"oid"`
}

type ReviewRecord struct {
	State       string        `json:"state"`
	Body        string        `json:"body"`
	SubmittedAt string        `json:"submittedAt"`
	CreatedAt   string        `json:"createdAt"`
	Commit      *ReviewCommit `json:"commit"`
}

type StatusCheckRecord struct {
	TypeName   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

var (
	standaloneVerdictRe = regexp.MustCompile(`(?i)^(?:#{1,6}\s*|[-*]\s*)*(?:\*{1,2})?` + "`?" + `(APPROVE|REQUEST_CHANGES)` + "`?" + `(?:\*{1,2})?\s*$`)
	labeledVerdictRe    = regexp.MustCompile(`(?i)^(?:#{1,6}\s*|[-*]\s*)*(?:\*{1,2})?(?:verdict|decision)(?:\*{1,2})?\s*:\s*(?:\*{1,2})?\s*(?:\*{1,2})?` + "`?" + `(APPROVE|REQUEST_CHANGES)` + "`?" + `(?:\*{1,2})?(?:\s*\([^)\r\n]*\))?\s*\.?\s*$`)
)

func parseFenceMarker(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

// ExtractStructuredVerdict extracts an explicit APPROVE or REQUEST_CHANGES verdict line from a review body,
// ignoring fenced code blocks, Markdown blockquotes, and casual prose mentions.
func ExtractStructuredVerdict(body string) string {
	verdict := ""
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
		if ch, n, ok := parseFenceMarker(line); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLength = n
			} else if ch == fenceChar && n >= fenceLength && strings.TrimSpace(line[n:]) == "" {
				inFence = false
			}
			continue
		}
		if inFence || strings.HasPrefix(line, ">") {
			continue
		}
		if m := standaloneVerdictRe.FindStringSubmatch(line); len(m) >= 2 {
			verdict = strings.ToUpper(m[1])
			continue
		}
		if m := labeledVerdictRe.FindStringSubmatch(line); len(m) >= 2 {
			verdict = strings.ToUpper(m[1])
		}
	}
	return verdict
}

type CICheckResult struct {
	OK      bool
	Passed  []string
	Pending []string
	Failed  []string
	Reason  string
}

func EvaluateCIChecks(checks []StatusCheckRecord) CICheckResult {
	res := CICheckResult{OK: true}
	if len(checks) == 0 {
		return res
	}
	passing := map[string]bool{"SUCCESS": true, "NEUTRAL": true, "SKIPPED": true}
	for _, chk := range checks {
		label := chk.Name
		if label == "" {
			label = chk.Context
		}
		if label == "" {
			label = "unknown-check"
		}
		if chk.TypeName == "StatusContext" || (chk.Status == "" && chk.State != "") {
			st := strings.ToUpper(chk.State)
			switch st {
			case "SUCCESS":
				res.Passed = append(res.Passed, fmt.Sprintf("%s(SUCCESS)", label))
			case "PENDING", "EXPECTED":
				res.Pending = append(res.Pending, fmt.Sprintf("%s(%s)", label, st))
			default:
				if st == "" {
					st = "UNKNOWN"
				}
				res.Failed = append(res.Failed, fmt.Sprintf("%s(%s)", label, st))
			}
			continue
		}
		status := strings.ToUpper(chk.Status)
		conclusion := strings.ToUpper(chk.Conclusion)
		if status != "COMPLETED" {
			if status == "" {
				status = "PENDING"
			}
			res.Pending = append(res.Pending, fmt.Sprintf("%s(%s)", label, status))
		} else if !passing[conclusion] {
			if conclusion == "" {
				conclusion = "FAILED"
			}
			res.Failed = append(res.Failed, fmt.Sprintf("%s(%s)", label, conclusion))
		} else {
			res.Passed = append(res.Passed, fmt.Sprintf("%s(%s)", label, conclusion))
		}
	}
	if len(res.Failed) > 0 {
		res.OK = false
		res.Reason = "failed CI check(s): " + strings.Join(res.Failed, ", ")
	} else if len(res.Pending) > 0 {
		res.OK = false
		res.Reason = "pending CI check(s): " + strings.Join(res.Pending, ", ")
	}
	return res
}

func FormatCIChecksSummary(checks []StatusCheckRecord) string {
	if len(checks) == 0 {
		return "no CI check records"
	}
	res := EvaluateCIChecks(checks)
	var parts []string
	if len(res.Passed) > 0 {
		parts = append(parts, fmt.Sprintf("passed(%d): %s", len(res.Passed), strings.Join(res.Passed, ", ")))
	}
	if len(res.Pending) > 0 {
		parts = append(parts, fmt.Sprintf("pending(%d): %s", len(res.Pending), strings.Join(res.Pending, ", ")))
	}
	if len(res.Failed) > 0 {
		parts = append(parts, fmt.Sprintf("failed(%d): %s", len(res.Failed), strings.Join(res.Failed, ", ")))
	}
	return strings.Join(parts, " | ")
}

type ReviewTimelineEntry struct {
	Time       int64
	Verdict    string
	CommitOID  string
	Body       string
	FromReview bool
}

func parseRecordTime(item ReviewRecord) int64 {
	rawTime := item.SubmittedAt
	if rawTime == "" {
		rawTime = item.CreatedAt
	}
	if rawTime == "" {
		return 0
	}
	if parsed, err := time.Parse(time.RFC3339Nano, rawTime); err == nil {
		return parsed.UnixNano()
	}
	parsed, err := time.Parse(time.RFC3339, rawTime)
	if err != nil {
		return 0
	}
	return parsed.UnixNano()
}

func BuildReviewTimeline(reviews, comments []ReviewRecord) []ReviewTimelineEntry {
	var timeline []ReviewTimelineEntry

	for _, item := range reviews {
		ts := parseRecordTime(item)
		oid := ""
		if item.Commit != nil {
			oid = strings.TrimSpace(item.Commit.OID)
		}
		body := strings.TrimSpace(item.Body)
		switch strings.ToUpper(strings.TrimSpace(item.State)) {
		case "APPROVED":
			timeline = append(timeline, ReviewTimelineEntry{Time: ts, Verdict: "APPROVE", CommitOID: oid, Body: body, FromReview: true})
		case "CHANGES_REQUESTED":
			timeline = append(timeline, ReviewTimelineEntry{Time: ts, Verdict: "REQUEST_CHANGES", CommitOID: oid, Body: body, FromReview: true})
		case "COMMENTED":
			if v := ExtractStructuredVerdict(body); v != "" {
				timeline = append(timeline, ReviewTimelineEntry{Time: ts, Verdict: v, CommitOID: oid, Body: body, FromReview: true})
			}
			// Ignore non-effective review states such as DISMISSED / PENDING.
		}
	}

	// Regular PR comments lack commit.oid: never accept APPROVE from comments,
	// but keep explicit REQUEST_CHANGES to fail safely.
	for _, item := range comments {
		body := strings.TrimSpace(item.Body)
		if ExtractStructuredVerdict(body) == "REQUEST_CHANGES" {
			timeline = append(timeline, ReviewTimelineEntry{
				Time:       parseRecordTime(item),
				Verdict:    "REQUEST_CHANGES",
				Body:       body,
				FromReview: false,
			})
		}
	}

	sort.SliceStable(timeline, func(i, j int) bool {
		return timeline[i].Time < timeline[j].Time
	})
	return timeline
}

func EvaluateReviewApproval(headRefOID, reviewDecision string, reviews, comments []ReviewRecord) (bool, string) {
	if strings.EqualFold(strings.TrimSpace(reviewDecision), "CHANGES_REQUESTED") {
		return false, "GitHub reviewDecision is CHANGES_REQUESTED"
	}
	timeline := BuildReviewTimeline(reviews, comments)
	if len(timeline) == 0 {
		return false, "no structured APPROVE verdict from independent review found (generate a verify packet via `andon task verify` and submit via `gh pr review`)"
	}
	latest := timeline[len(timeline)-1]
	if latest.Verdict != "APPROVE" {
		return false, "latest review verdict is REQUEST_CHANGES; fix findings and run a clean re-review"
	}
	if !latest.FromReview {
		return false, "APPROVE verdict must be submitted via `gh pr review`, not a regular PR comment"
	}
	headRefOID = strings.TrimSpace(headRefOID)
	if headRefOID != "" {
		if latest.CommitOID == "" {
			return false, "latest APPROVE is missing a bound commit (commit.oid); submit the review via `gh pr review`"
		}
		if latest.CommitOID != headRefOID {
			shortOld := latest.CommitOID
			if len(shortOld) > 8 {
				shortOld = shortOld[:8]
			}
			shortHead := headRefOID
			if len(shortHead) > 8 {
				shortHead = shortHead[:8]
			}
			return false, fmt.Sprintf("latest APPROVE targets stale commit %s, while current HEAD is %s; run an incremental re-review", shortOld, shortHead)
		}
	}
	return true, ""
}

// LatestRecoveryTime scans Issue comments for structured recovery/unblock anchor markers
// (`<!-- andon:unblock ... -->` or legacy `<!-- andon:recovery ... -->`) and returns the
// latest anchor timestamp.
func LatestRecoveryTime(issueComments []ReviewRecord) (time.Time, bool) {
	var (
		latest time.Time
		found  bool
	)
	for _, ev := range extractTimelineMarkers(issueComments) {
		if ev.kind != "recovery" && ev.kind != "unblock" {
			continue
		}
		if !found || ev.effectiveTime.After(latest) {
			latest = ev.effectiveTime
			found = true
		}
	}
	return latest, found
}

// CountReworkRoundsSinceRecovery counts REQUEST_CHANGES review rounds in the GitHub review
// timeline strictly after the latest human recovery anchor comment (or across the full timeline
// if no recovery anchor exists). Purely online and stateless.
func CountReworkRoundsSinceRecovery(reviews, comments, issueComments []ReviewRecord) int {
	recoveryTime, hasRecovery := LatestRecoveryTime(issueComments)
	var recoveryNano int64
	if hasRecovery {
		recoveryNano = recoveryTime.UnixNano()
	}

	timeline := BuildReviewTimeline(reviews, comments)
	rounds := 0
	for _, entry := range timeline {
		if entry.Verdict != "REQUEST_CHANGES" {
			continue
		}
		if hasRecovery && entry.Time <= recoveryNano {
			continue
		}
		rounds++
	}
	return rounds
}

// NormalizeScopePath canonicalizes a repository-relative scope pattern.
// Repo-wide wildcards normalize to ".".
func NormalizeScopePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.IndexByte(s, '\\') >= 0 {
		s = strings.ReplaceAll(s, "\\", "/")
	}
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimPrefix(s, "/")

	for {
		switch {
		case strings.HasSuffix(s, "/**"):
			s = strings.TrimSuffix(s, "/**")
		case strings.HasSuffix(s, "/*"):
			s = strings.TrimSuffix(s, "/*")
		case strings.HasSuffix(s, "/..."):
			s = strings.TrimSuffix(s, "/...")
		case strings.HasSuffix(s, "/"):
			s = strings.TrimSuffix(s, "/")
		default:
			goto doneStrip
		}
	}
doneStrip:
	s = strings.TrimSpace(s)
	if s == "" || s == "." || s == "*" || s == "**" || s == "..." {
		return "."
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "/" {
		return "."
	}
	return cleaned
}

// ExtractIssueScope parses the `scope` field from an Issue's top YAML contract into normalized paths.
func ExtractIssueScope(fields map[string]any) []string {
	if fields == nil {
		return nil
	}
	raw, ok := fields["scope"]
	if !ok || raw == nil {
		return nil
	}

	var items []string
	switch v := raw.(type) {
	case string:
		items = []string{v}
	case []string:
		items = v
	case []any:
		items = make([]string, 0, len(v))
		for _, elem := range v {
			if elem == nil {
				continue
			}
			items = append(items, fmt.Sprint(elem))
		}
	default:
		items = []string{fmt.Sprint(v)}
	}

	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, rawPath := range items {
		norm := NormalizeScopePath(rawPath)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func normalizeChangedFilePath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.IndexByte(s, '\\') >= 0 {
		s = strings.ReplaceAll(s, "\\", "/")
	}
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimPrefix(s, "/")
	cleaned := path.Clean(s)
	if cleaned == "" || cleaned == "." || cleaned == "/" || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

func matchesScopeEntry(changedFile, scopeEntry string) bool {
	if scopeEntry == "." {
		return true
	}
	if strings.ContainsAny(scopeEntry, "*?[") {
		matched, err := path.Match(scopeEntry, changedFile)
		return err == nil && matched
	}
	return changedFile == scopeEntry || strings.HasPrefix(changedFile, scopeEntry+"/")
}

// PRScopeResult holds the deterministic result of checking PR changed files against Issue YAML scope.
type PRScopeResult struct {
	OK         bool     `json:"ok"`
	OutOfScope []string `json:"outOfScope,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// CheckPRScope deterministically verifies that all changedFiles stay within normalized allowedScope.
func CheckPRScope(changedFiles, allowedScope []string) PRScopeResult {
	normalizedAllowed := make([]string, 0, len(allowedScope))
	seenAllowed := make(map[string]struct{}, len(allowedScope))
	for _, raw := range allowedScope {
		norm := NormalizeScopePath(raw)
		if norm == "" {
			continue
		}
		if _, dup := seenAllowed[norm]; dup {
			continue
		}
		seenAllowed[norm] = struct{}{}
		normalizedAllowed = append(normalizedAllowed, norm)
	}

	var outOfScope []string
	seenOut := make(map[string]struct{})
	for _, rawFile := range changedFiles {
		trimmed := strings.TrimSpace(rawFile)
		if trimmed == "" {
			continue
		}
		normFile, ok := normalizeChangedFilePath(trimmed)
		if !ok {
			if _, dup := seenOut[trimmed]; !dup {
				seenOut[trimmed] = struct{}{}
				outOfScope = append(outOfScope, trimmed)
			}
			continue
		}
		inScope := false
		for _, allowed := range normalizedAllowed {
			if matchesScopeEntry(normFile, allowed) {
				inScope = true
				break
			}
		}
		if !inScope {
			if _, dup := seenOut[normFile]; !dup {
				seenOut[normFile] = struct{}{}
				outOfScope = append(outOfScope, normFile)
			}
		}
	}

	if len(outOfScope) == 0 {
		return PRScopeResult{OK: true}
	}
	sort.Strings(outOfScope)
	reason := fmt.Sprintf("PR modified file(s) outside Issue scope: %s", strings.Join(outOfScope, ", "))
	if len(normalizedAllowed) == 0 {
		reason = fmt.Sprintf("Issue scope is empty; out-of-scope file(s): %s", strings.Join(outOfScope, ", "))
	}
	return PRScopeResult{
		OK:         false,
		OutOfScope: outOfScope,
		Reason:     reason,
	}
}

// FactConsistencyResult summarizes online Issue/PR contract, state alignment, and rework-limit checks.
type FactConsistencyResult struct {
	OK                  bool     `json:"ok"`
	Status              string   `json:"status,omitempty"`
	OpenPRCount         int      `json:"openPrCount"`
	LinkedPRNumbers     []int    `json:"linkedPrNumbers,omitempty"`
	ReworkRounds        int      `json:"reworkRounds"`
	ReworkLimitExceeded bool     `json:"reworkLimitExceeded,omitempty"`
	EscalateToHuman     bool     `json:"escalateToHuman,omitempty"`
	Issues              []string `json:"issues,omitempty"`
	Reason              string   `json:"reason,omitempty"`
}

func isOpenPRState(state string) bool {
	norm := strings.ToUpper(strings.TrimSpace(state))
	return norm == "" || norm == "OPEN"
}

// CheckFactConsistency validates Issue/PR contract integrity, OpenPRCount <= 1, non-Draft PR
// alignment for status::verify, closed Issue + 0 open PRs for status::done, and online rework
// limit breaches (>= reworkLimit -> escalate to status::human).
func CheckFactConsistency(issue IssueSummary, prs []PRSummary, requiredKeys []string, reworkLimit int) FactConsistencyResult {
	res := FactConsistencyResult{}

	issueRequired := requiredKeys
	if len(issueRequired) == 0 {
		issueRequired = shared.DefaultIssueRequiredKeys
	}

	// 1. Validate Data labels (status::* and claim::*).
	dataLabels := ParseDataLabels(issue.LabelNames())
	if !dataLabels.HasAny() {
		res.Issues = append(res.Issues, "missing status::* label")
	} else if !dataLabels.Valid() {
		res.Issues = append(res.Issues, dataLabels.ValidationError())
		res.EscalateToHuman = true
	}
	res.Status = dataLabels.Status

	// 2. Validate Issue YAML contract integrity for converged statuses.
	if res.Status == LabelStatusImplement || res.Status == LabelStatusVerify || res.Status == LabelStatusDone {
		if _, err := shared.ValidateYAMLContract(issue.Body, issueRequired, "Issue"); err != nil {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d contract invalid: %v", issue.Number, err))
		}
	}

	// 3. Identify linked PRs, validate their PR YAML contracts, and accumulate online rework rounds.
	var (
		openLinkedPRs []PRSummary
		totalRework   int
	)
	for _, pr := range prs {
		fields, err := shared.ValidateYAMLContract(pr.Body, []string{"issue"}, "PR")
		if err != nil {
			continue
		}
		linkedNum, ok := shared.ExtractLinkedIssueNumber(fields)
		if !ok || linkedNum != issue.Number {
			continue
		}

		totalRework += CountReworkRoundsSinceRecovery(pr.Reviews, pr.Comments, issue.Comments)

		if isOpenPRState(pr.State) {
			openLinkedPRs = append(openLinkedPRs, pr)
			res.LinkedPRNumbers = append(res.LinkedPRNumbers, pr.Number)
			if _, prErr := shared.ValidateYAMLContract(pr.Body, shared.DefaultPRRequiredKeys, "PR"); prErr != nil {
				res.Issues = append(res.Issues, fmt.Sprintf("PR #%d contract invalid: %v", pr.Number, prErr))
			}
		}
	}
	sort.Ints(res.LinkedPRNumbers)
	res.OpenPRCount = len(openLinkedPRs)
	res.ReworkRounds = totalRework

	// 4. Enforce OpenPRCount <= 1.
	if res.OpenPRCount > 1 {
		res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d has %d open linked PRs (expected <= 1): %v", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
		res.EscalateToHuman = true
	}

	// 5. Enforce status-specific alignment facts.
	issueClosed := strings.EqualFold(strings.TrimSpace(issue.State), "CLOSED")
	switch res.Status {
	case LabelStatusDesign, LabelStatusImplement:
		if issueClosed {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d is CLOSED but still labeled %s", issue.Number, res.Status))
		}
	case LabelStatusVerify:
		if issueClosed {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d is CLOSED but still labeled %s", issue.Number, LabelStatusVerify))
		}
		if res.OpenPRCount == 0 {
			res.Issues = append(res.Issues, fmt.Sprintf("status::verify on Issue #%d requires an open non-Draft PR, found 0", issue.Number))
		} else if res.OpenPRCount == 1 && openLinkedPRs[0].IsDraft {
			res.Issues = append(res.Issues, fmt.Sprintf("status::verify on Issue #%d requires a non-Draft PR, but PR #%d is Draft", issue.Number, openLinkedPRs[0].Number))
		}
	case LabelStatusDone:
		if !issueClosed {
			res.Issues = append(res.Issues, fmt.Sprintf("status::done on Issue #%d requires a CLOSED Issue (got state %q)", issue.Number, issue.State))
		}
		if res.OpenPRCount > 0 {
			res.Issues = append(res.Issues, fmt.Sprintf("status::done on Issue #%d requires 0 open PRs (got %d: %v)", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
		}
	}

	// 6. Enforce online rework limit (>= reworkLimit -> escalate to status::human).
	if reworkLimit > 0 && res.ReworkRounds >= reworkLimit {
		res.ReworkLimitExceeded = true
		res.EscalateToHuman = true
		res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d reached rework limit (%d/%d); escalate to %s", issue.Number, res.ReworkRounds, reworkLimit, LabelStatusHuman))
	}

	res.OK = len(res.Issues) == 0 && !res.EscalateToHuman
	if !res.OK {
		res.Reason = strings.Join(res.Issues, "; ")
	}
	return res
}

// TaskFactCheckResult summarizes online Issue/PR contract, orthogonal task::* x status::*
// alignment, and online rework-limit checks.
type TaskFactCheckResult struct {
	OK                  bool     `json:"ok"`
	Managed             bool     `json:"managed"`
	Task                string   `json:"task,omitempty"`
	Status              string   `json:"status,omitempty"`
	OpenPRCount         int      `json:"openPrCount"`
	LinkedPRNumbers     []int    `json:"linkedPrNumbers,omitempty"`
	ReworkRounds        int      `json:"reworkRounds"`
	ReworkLimitExceeded bool     `json:"reworkLimitExceeded,omitempty"`
	ShouldBlock         bool     `json:"shouldBlock,omitempty"`
	Issues              []string `json:"issues,omitempty"`
	Reason              string   `json:"reason,omitempty"`
}

// CheckTaskFactConsistency validates orthogonal task::* x status::* labels, Issue/PR YAML
// contract integrity, stage-specific PR/Issue state alignment, and online rework limits
// (reset by `<!-- andon:unblock ... -->` or legacy `<!-- andon:recovery ... -->` anchors).
// Unmanaged issues (neither task::* nor status::*) return Managed=false, OK=true, ShouldBlock=false.
// Any mismatch or rework breach sets ShouldBlock=true with explicit reasons.
func CheckTaskFactConsistency(issue IssueSummary, prs []PRSummary, requiredKeys []string, reworkLimit int) TaskFactCheckResult {
	parsed := issue.TaskStatusLabels()
	if !parsed.Managed {
		return TaskFactCheckResult{
			OK:      true,
			Managed: false,
		}
	}

	res := TaskFactCheckResult{
		Managed: true,
		Task:    parsed.Task,
		Status:  parsed.Status,
	}

	issueRequired := requiredKeys
	if len(issueRequired) == 0 {
		issueRequired = shared.DefaultIssueRequiredKeys
	}

	// 1. Validate orthogonal task::* and status::* label integrity.
	if !parsed.Valid {
		res.Issues = append(res.Issues, parsed.Errors...)
		res.ShouldBlock = true
	}

	// 2. Validate Issue YAML contract integrity for implement and non-done verify tasks.
	if res.Task == LabelTaskImplement || (res.Task == LabelTaskVerify && res.Status != LabelStatusDone) {
		if _, err := shared.ValidateYAMLContract(issue.Body, issueRequired, "Issue"); err != nil {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d contract invalid: %v", issue.Number, err))
		}
	}

	// 3. Identify linked PRs, validate open PR contracts, and accumulate online rework rounds.
	var (
		openLinkedPRs []PRSummary
		totalRework   int
	)
	for _, pr := range prs {
		fields, err := shared.ValidateYAMLContract(pr.Body, []string{"issue"}, "PR")
		if err != nil {
			continue
		}
		linkedNum, ok := shared.ExtractLinkedIssueNumber(fields)
		if !ok || linkedNum != issue.Number {
			continue
		}

		totalRework += CountReworkRoundsSinceRecovery(pr.Reviews, pr.Comments, issue.Comments)

		if isOpenPRState(pr.State) {
			openLinkedPRs = append(openLinkedPRs, pr)
			res.LinkedPRNumbers = append(res.LinkedPRNumbers, pr.Number)
			if _, prErr := shared.ValidateYAMLContract(pr.Body, shared.DefaultPRRequiredKeys, "PR"); prErr != nil {
				res.Issues = append(res.Issues, fmt.Sprintf("PR #%d contract invalid: %v", pr.Number, prErr))
			}
		}
	}
	sort.Ints(res.LinkedPRNumbers)
	res.OpenPRCount = len(openLinkedPRs)
	res.ReworkRounds = totalRework

	// 4. Enforce task- and status-specific alignment facts.
	issueClosed := strings.EqualFold(strings.TrimSpace(issue.State), "CLOSED")
	switch res.Task {
	case LabelTaskDesign:
		if issueClosed {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d is CLOSED while labeled %s + %s", issue.Number, res.Task, res.Status))
		}
		if res.OpenPRCount > 0 {
			res.Issues = append(res.Issues, fmt.Sprintf("task::design on Issue #%d requires 0 open PRs (got %d: %v)", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
		}
	case LabelTaskImplement:
		if issueClosed {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d is CLOSED while labeled %s + %s", issue.Number, res.Task, res.Status))
		}
		if res.OpenPRCount > 1 {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d has %d open linked PRs (expected <= 1): %v", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
		}
	case LabelTaskVerify:
		if res.Status == LabelStatusDone {
			if !issueClosed {
				res.Issues = append(res.Issues, fmt.Sprintf("task::verify + status::done on Issue #%d requires a CLOSED Issue (got state %q)", issue.Number, issue.State))
			}
			if res.OpenPRCount > 0 {
				res.Issues = append(res.Issues, fmt.Sprintf("task::verify + status::done on Issue #%d requires 0 open PRs (got %d: %v)", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
			}
		} else {
			if issueClosed {
				res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d is CLOSED while labeled %s + %s", issue.Number, res.Task, res.Status))
			}
			if res.OpenPRCount > 1 {
				res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d has %d open linked PRs (expected 1): %v", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
			} else if res.OpenPRCount == 0 {
				res.Issues = append(res.Issues, fmt.Sprintf("task::verify on Issue #%d requires an open non-Draft PR, found 0", issue.Number))
			} else if openLinkedPRs[0].IsDraft {
				res.Issues = append(res.Issues, fmt.Sprintf("task::verify on Issue #%d requires a non-Draft PR, but PR #%d is Draft", issue.Number, openLinkedPRs[0].Number))
			}
		}
	default:
		if res.OpenPRCount > 1 {
			res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d has %d open linked PRs (expected <= 1): %v", issue.Number, res.OpenPRCount, res.LinkedPRNumbers))
		}
	}

	// 5. Enforce online rework limit (>= reworkLimit -> shouldBlock) on non-terminal tasks.
	if reworkLimit > 0 && !(res.Task == LabelTaskVerify && res.Status == LabelStatusDone) && res.ReworkRounds >= reworkLimit {
		res.ReworkLimitExceeded = true
		res.ShouldBlock = true
		res.Issues = append(res.Issues, fmt.Sprintf("Issue #%d reached rework limit (%d/%d); block on %s", issue.Number, res.ReworkRounds, reworkLimit, LabelStatusBlock))
	}

	if len(res.Issues) > 0 || res.ReworkLimitExceeded {
		res.ShouldBlock = true
	}
	res.OK = len(res.Issues) == 0 && !res.ShouldBlock
	if !res.OK {
		res.Reason = strings.Join(res.Issues, "; ")
	}
	return res
}
