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
	if strings.IndexByte(s, '\\') >= 0 {
		s = strings.ReplaceAll(s, "\\", "/")
	}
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

type normalizedScope struct {
	paths    []string
	wildcard bool
}

func normalizeScopeList(raw []string) normalizedScope {
	if len(raw) == 0 {
		return normalizedScope{wildcard: true}
	}
	paths := make([]string, 0, len(raw))
	for _, p := range raw {
		np := NormalizeScopePath(p)
		if np == "" || np == "." {
			return normalizedScope{wildcard: true}
		}
		paths = append(paths, np)
	}
	return normalizedScope{paths: paths}
}

func normalizedPathsConflict(a, b string) bool {
	if a == b {
		return true
	}
	if len(b) > len(a) && b[len(a)] == '/' && strings.HasPrefix(b, a) {
		return true
	}
	return len(a) > len(b) && a[len(b)] == '/' && strings.HasPrefix(a, b)
}

// ScopesConflict reports whether two normalized scope lists overlap and therefore
// must not run concurrently against the same target branch.
// Empty scopes conservatively conflict so unscoped tasks never race.
func ScopesConflict(a, b []string) bool {
	na := normalizeScopeList(a)
	if na.wildcard {
		return true
	}
	nb := normalizeScopeList(b)
	if nb.wildcard {
		return true
	}
	for _, pa := range na.paths {
		for _, pb := range nb.paths {
			if normalizedPathsConflict(pa, pb) {
				return true
			}
		}
	}
	return false
}

// minOwnerPair tracks the two smallest distinct positive IssueNumbers in a set so
// conflict queries can exclude the querying issue itself in O(1) while preserving
// ascending IssueNumber tie-breaking.
type minOwnerPair struct {
	min1 int
	min2 int
}

func (m *minOwnerPair) add(issueNum int) {
	if issueNum <= 0 {
		return
	}
	if m.min1 == 0 || issueNum < m.min1 {
		if m.min1 != issueNum {
			m.min2 = m.min1
			m.min1 = issueNum
		}
		return
	}
	if issueNum != m.min1 && (m.min2 == 0 || issueNum < m.min2) {
		m.min2 = issueNum
	}
}

func (m minOwnerPair) minExcluding(excludeIssue int) int {
	if m.min1 == 0 {
		return 0
	}
	if m.min1 != excludeIssue {
		return m.min1
	}
	return m.min2
}

type scopeTrieNode struct {
	exact    minOwnerPair
	subtree  minOwnerPair
	children map[string]*scopeTrieNode
}

// scopeTrie indexes repository-relative scope paths by path segment for O(depth)
// bidirectional prefix conflict detection across Tier 1/2/3 scope owners.
type scopeTrie struct {
	root           scopeTrieNode
	allOwners      minOwnerPair
	wildcardOwners minOwnerPair
}

func (t *scopeTrie) insert(issueNum int, ns normalizedScope) {
	if issueNum <= 0 {
		return
	}
	t.allOwners.add(issueNum)
	if ns.wildcard {
		t.wildcardOwners.add(issueNum)
		return
	}
	for _, p := range ns.paths {
		cur := &t.root
		rem := p
		for {
			var seg string
			if idx := strings.IndexByte(rem, '/'); idx >= 0 {
				seg = rem[:idx]
				rem = rem[idx+1:]
			} else {
				seg = rem
				rem = ""
			}
			if cur.children == nil {
				cur.children = make(map[string]*scopeTrieNode, 2)
			}
			child := cur.children[seg]
			if child == nil {
				child = &scopeTrieNode{}
				cur.children[seg] = child
			}
			child.subtree.add(issueNum)
			cur = child
			if rem == "" {
				break
			}
		}
		cur.exact.add(issueNum)
	}
}

func (t *scopeTrie) findConflict(excludeIssue int, ns normalizedScope) int {
	if t.allOwners.min1 == 0 {
		return 0
	}
	if ns.wildcard {
		return t.allOwners.minExcluding(excludeIssue)
	}
	best := t.wildcardOwners.minExcluding(excludeIssue)
	for _, p := range ns.paths {
		cur := &t.root
		rem := p
		for {
			var seg string
			if idx := strings.IndexByte(rem, '/'); idx >= 0 {
				seg = rem[:idx]
				rem = rem[idx+1:]
			} else {
				seg = rem
				rem = ""
			}
			child := cur.children[seg]
			if child == nil {
				break
			}
			cur = child
			if rem != "" {
				if cand := cur.exact.minExcluding(excludeIssue); cand > 0 && (best == 0 || cand < best) {
					best = cand
				}
			} else {
				if cand := cur.subtree.minExcluding(excludeIssue); cand > 0 && (best == 0 || cand < best) {
					best = cand
				}
				break
			}
		}
	}
	return best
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

	normTaskScopes := make([]normalizedScope, len(tasks))
	taskNormByIssue := make(map[int]normalizedScope, len(tasks))
	var tier1Trie scopeTrie
	for i := range tasks {
		t := &tasks[i]
		ns := normalizeScopeList(t.Scope)
		normTaskScopes[i] = ns
		taskNormByIssue[t.IssueNumber] = ns
		if t.OpenPRCount > 0 {
			tier1Trie.insert(t.IssueNumber, ns)
		}
	}

	var tier2Trie scopeTrie
	seenRunningWrite := make(map[int]bool, len(running))
	for _, r := range running {
		if r.IssueNumber <= 0 || !p.WritesCode(r.Stage) || seenRunningWrite[r.IssueNumber] {
			continue
		}
		seenRunningWrite[r.IssueNumber] = true
		var ns normalizedScope
		if len(r.Scope) > 0 {
			ns = normalizeScopeList(r.Scope)
		} else if scanned, ok := taskNormByIssue[r.IssueNumber]; ok {
			ns = scanned
		} else {
			ns = normalizedScope{wildcard: true}
		}
		tier2Trie.insert(r.IssueNumber, ns)
	}

	// Pass 1: Tier 1 (open-PR strong lock for OpenPRCount == 0) and Tier 2 (concurrent write lock for all WritesCode() stages).
	var tier3CandidateIdx []int
	for i := range tasks {
		t := &tasks[i]
		if !p.WritesCode(t.Stage) || t.WorkKind == WorkNone || t.SchedulerStatus != SchedulerIdle ||
			t.PendingAction != PendingActionNone || t.State == StateBlocked || t.State == StateError || t.State == StateDone ||
			len(t.UnsatisfiedDeps) > 0 {
			continue
		}
		ns := normTaskScopes[i]
		if t.OpenPRCount == 0 {
			if owner := tier1Trie.findConflict(t.IssueNumber, ns); owner > 0 {
				t.ConflictWith = owner
				t.SchedulerStatus = SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (open PR)", owner)
				t.Detail = t.WaitReason
				continue
			}
			if owner := tier2Trie.findConflict(t.IssueNumber, ns); owner > 0 {
				t.ConflictWith = owner
				t.SchedulerStatus = SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (running)", owner)
				t.Detail = t.WaitReason
				continue
			}
			tier3CandidateIdx = append(tier3CandidateIdx, i)
		} else {
			if owner := tier2Trie.findConflict(t.IssueNumber, ns); owner > 0 {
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
	var tier3Trie scopeTrie
	for _, idx := range tier3CandidateIdx {
		t := &tasks[idx]
		ns := normTaskScopes[idx]
		if owner := tier3Trie.findConflict(t.IssueNumber, ns); owner > 0 {
			t.ConflictWith = owner
			t.SchedulerStatus = SchedulerWaiting
			t.WaitReason = fmt.Sprintf("scope conflict with #%d", owner)
			t.Detail = t.WaitReason
			continue
		}
		tier3Trie.insert(t.IssueNumber, ns)
	}
}
