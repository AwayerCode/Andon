package pipeline

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// ExtractScope parses the `scope` field from an Issue's top YAML contract into normalized paths.
func ExtractScope(fields map[string]any) []string {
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

// NormalizeScopePath canonicalizes a repository-relative scope pattern for prefix conflict detection.
// Repo-wide wildcards normalize to ".".
func NormalizeScopePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimPrefix(s, "/")

	// Iteratively strip trailing glob suffixes so `source/**` and `source/...` normalize to `source`.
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

// ScopesConflict reports whether two normalized scope lists overlap and therefore
// must not run concurrently against the same target branch.
// Empty scopes conservatively conflict so unscoped tasks never race.
func ScopesConflict(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, pa := range a {
		na := NormalizeScopePath(pa)
		if na == "" || na == "." {
			return true
		}
		for _, pb := range b {
			nb := NormalizeScopePath(pb)
			if nb == "" || nb == "." {
				return true
			}
			if na == nb || strings.HasPrefix(nb, na+"/") || strings.HasPrefix(na, nb+"/") {
				return true
			}
		}
	}
	return false
}

type scopeOwner struct {
	issueNumber int
	scope       []string
}

// ApplyScopeLocks enforces the 3-tier scope mutual-exclusion model across scanned tasks
// using the default pipeline's WritesCode() stage metadata.
func ApplyScopeLocks(tasks []Task, running []RunningTask) {
	DefaultPipeline().ApplyScopeLocks(tasks, running)
}

// ApplyScopeLocks enforces the 3-tier scope mutual-exclusion model across scanned tasks:
//  1. Open-PR strong lock: any task with OpenPRCount > 0 (including state:blocked) locks its Scope
//     against new write-stage (OpenPRCount == 0) candidates until the PR is merged or closed.
//  2. Concurrent write lock: running write-stage (stage.WritesCode() == true) tasks lock their Scope
//     against all other write-stage tasks (both OpenPRCount == 0 and OpenPRCount > 0).
//  3. Pending order lock: non-blocked write-stage (OpenPRCount == 0) candidates without
//     unsatisfied depends_on claim their Scope in ascending IssueNumber order (automatically
//     released if an earlier candidate is blocked or waiting on depends_on).
func (p *Pipeline) ApplyScopeLocks(tasks []Task, running []RunningTask) {
	if len(tasks) == 0 {
		return
	}
	if p == nil {
		p = DefaultPipeline()
	}

	taskScopeByIssue := make(map[int][]string, len(tasks))
	var tier1Owners []scopeOwner
	for _, t := range tasks {
		taskScopeByIssue[t.IssueNumber] = t.Scope
		if t.OpenPRCount > 0 {
			tier1Owners = append(tier1Owners, scopeOwner{
				issueNumber: t.IssueNumber,
				scope:       t.Scope,
			})
		}
	}
	sort.Slice(tier1Owners, func(i, j int) bool {
		return tier1Owners[i].issueNumber < tier1Owners[j].issueNumber
	})

	var tier2Owners []scopeOwner
	seenRunningWrite := make(map[int]bool)
	for _, r := range running {
		if r.IssueNumber <= 0 || !p.WritesCode(r.Stage) || seenRunningWrite[r.IssueNumber] {
			continue
		}
		seenRunningWrite[r.IssueNumber] = true
		scope := r.Scope
		if len(scope) == 0 {
			if scanned, ok := taskScopeByIssue[r.IssueNumber]; ok {
				scope = scanned
			}
		}
		tier2Owners = append(tier2Owners, scopeOwner{
			issueNumber: r.IssueNumber,
			scope:       scope,
		})
	}
	sort.Slice(tier2Owners, func(i, j int) bool {
		return tier2Owners[i].issueNumber < tier2Owners[j].issueNumber
	})

	findConflict := func(issueNum int, scope []string, owners []scopeOwner) int {
		for _, o := range owners {
			if o.issueNumber != issueNum && ScopesConflict(scope, o.scope) {
				return o.issueNumber
			}
		}
		return 0
	}

	// Pass 1: Tier 1 (open-PR strong lock for OpenPRCount == 0) and Tier 2 (concurrent write lock for all WritesCode() stages).
	var tier3CandidateIdx []int
	for i := range tasks {
		t := &tasks[i]
		if !p.WritesCode(t.Stage) || t.WorkKind == WorkNone || t.SchedulerStatus != SchedulerIdle ||
			t.PendingAction != PendingActionNone || t.State == StateBlocked || t.State == StateDone ||
			len(t.UnsatisfiedDeps) > 0 {
			continue
		}
		if t.OpenPRCount == 0 {
			if owner := findConflict(t.IssueNumber, t.Scope, tier1Owners); owner > 0 {
				t.ConflictWith = owner
				t.SchedulerStatus = SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (open PR)", owner)
				t.Detail = t.WaitReason
				continue
			}
			if owner := findConflict(t.IssueNumber, t.Scope, tier2Owners); owner > 0 {
				t.ConflictWith = owner
				t.SchedulerStatus = SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (running)", owner)
				t.Detail = t.WaitReason
				continue
			}
			tier3CandidateIdx = append(tier3CandidateIdx, i)
		} else {
			if owner := findConflict(t.IssueNumber, t.Scope, tier2Owners); owner > 0 {
				t.ConflictWith = owner
				t.SchedulerStatus = SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (running)", owner)
				t.Detail = t.WaitReason
			}
		}
	}

	// Pass 2: Tier 3 (pending order lock for non-blocked write-stage OpenPRCount == 0 in ascending IssueNumber order).
	sort.Slice(tier3CandidateIdx, func(i, j int) bool {
		return tasks[tier3CandidateIdx[i]].IssueNumber < tasks[tier3CandidateIdx[j]].IssueNumber
	})
	var tier3Owners []scopeOwner
	for _, idx := range tier3CandidateIdx {
		t := &tasks[idx]
		if owner := findConflict(t.IssueNumber, t.Scope, tier3Owners); owner > 0 {
			t.ConflictWith = owner
			t.SchedulerStatus = SchedulerWaiting
			t.WaitReason = fmt.Sprintf("scope conflict with #%d", owner)
			t.Detail = t.WaitReason
			continue
		}
		tier3Owners = append(tier3Owners, scopeOwner{
			issueNumber: t.IssueNumber,
			scope:       t.Scope,
		})
	}
}
