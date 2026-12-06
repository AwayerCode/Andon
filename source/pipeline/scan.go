package pipeline

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// RunningTask describes an in-flight worker managed by the Controller,
// passed into Scan so active StageRunning status can be evaluated without Scan retaining mutable state.
type RunningTask struct {
	IssueNumber int
	Stage       StageID
	Scope       []string
}

// ScanOptions configures a single read-only pipeline.Scan evaluation.
type ScanOptions struct {
	Pipeline  *Pipeline     // nil defaults to DefaultPipeline()
	MaxRounds int           // <= 0 defaults to cfg.Auto.MaxRounds or DefaultMaxRounds
	AutoClose *bool         // nil defaults to cfg.Auto.AutoCloseEnabled()
	Running   []RunningTask // optional active workers for StageRunning status
}

// Scan queries live open Issues and open PRs from GitHub and evaluates dual-label integrity,
// strict label-vs-fact consistency gates, depends_on DAG prerequisites, and pull-based dispatch ordering.
// Scan is strictly read-only and never performs any GitHub write mutations.
func Scan(ctx context.Context, cfg *shared.Config, opts ScanOptions) (*Snapshot, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}

	var (
		issues []github.IssueSummary
		prs    []github.PRSummary
		issErr error
		prErr  error
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		issues, issErr = github.ListOpenIssues(ctx, cfg)
	}()
	go func() {
		defer wg.Done()
		prs, prErr = github.ListOpenPRs(ctx, cfg)
	}()
	wg.Wait()

	if issErr != nil {
		return nil, fmt.Errorf("failed to list open issues: %w", issErr)
	}
	if prErr != nil {
		return nil, fmt.Errorf("failed to list open PRs: %w", prErr)
	}

	snap := EvaluateSnapshot(cfg, issues, prs, opts)
	if len(issues) >= github.ListLimit {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("open issue query reached limit (%d); additional issues may be truncated", github.ListLimit))
	}
	if len(prs) >= github.ListLimit {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("open PR query reached limit (%d); additional PRs may be truncated", github.ListLimit))
	}
	return snap, nil
}

// EvaluateSnapshot computes a deterministic, read-only pipeline Snapshot from fetched GitHub
// Issues and PRs using dual-label integrity checks, strict consistency gates, depends_on gating,
// and pull-based priority sorting.
// Tasks execute in isolated git worktrees and rely on explicit depends_on for ordering plus
// automatic merge-conflict rework rather than pessimistic file-scope mutual-exclusion locks.
func EvaluateSnapshot(cfg *shared.Config, issues []github.IssueSummary, prs []github.PRSummary, opts ScanOptions) *Snapshot {
	pipe := opts.Pipeline
	if pipe == nil {
		pipe = DefaultPipeline()
	}

	maxRounds := opts.MaxRounds
	if maxRounds <= 0 {
		if cfg != nil && cfg.Auto.MaxRounds > 0 {
			maxRounds = cfg.Auto.MaxRounds
		} else {
			maxRounds = DefaultMaxRounds
		}
	}

	autoClose := true
	if cfg != nil {
		autoClose = cfg.Auto.AutoCloseEnabled()
	}
	if opts.AutoClose != nil {
		autoClose = *opts.AutoClose
	}

	repoRoot := ""
	targetBranch := ""
	if cfg != nil {
		repoRoot = cfg.RepoRoot
		targetBranch = cfg.PR.TargetBranch
	}

	// Build the set of all currently OPEN issues (enrolled, exempt, or unlabeled)
	// from the already-fetched issues slice with zero extra GitHub API calls.
	openIssueSet := make(map[int]bool, len(issues))
	for _, iss := range issues {
		if iss.Number <= 0 {
			continue
		}
		if st := strings.ToUpper(strings.TrimSpace(iss.State)); st != "" && st != "OPEN" {
			continue
		}
		openIssueSet[iss.Number] = true
	}

	// Map open PRs to linked Issue numbers via the PR top YAML `issue` field.
	type linkedPR struct {
		summary github.PRSummary
		fields  map[string]any
	}
	prsByIssue := make(map[int][]linkedPR)
	for _, p := range prs {
		if st := strings.ToUpper(strings.TrimSpace(p.State)); st != "" && st != "OPEN" {
			continue
		}
		fields, err := shared.ValidateYAMLContract(p.Body, []string{"issue"}, "PR")
		if err != nil {
			continue
		}
		if issueNum, ok := shared.ExtractLinkedIssueNumber(fields); ok {
			prsByIssue[issueNum] = append(prsByIssue[issueNum], linkedPR{
				summary: p,
				fields:  fields,
			})
		}
	}

	runningByIssue := make(map[int]RunningTask, len(opts.Running))
	for _, r := range opts.Running {
		if r.IssueNumber > 0 {
			runningByIssue[r.IssueNumber] = r
		}
	}

	snap := &Snapshot{
		RefreshedAt:  time.Now(),
		RepoRoot:     repoRoot,
		TargetBranch: targetBranch,
		Columns:      pipe.Columns(),
		Tasks:        []Task{},
	}

	issueRequiredKeys := shared.DefaultIssueRequiredKeys
	prRequiredKeys := shared.DefaultPRRequiredKeys
	if cfg != nil {
		if len(cfg.Issue.RequiredKeys) > 0 {
			issueRequiredKeys = cfg.Issue.RequiredKeys
		}
		if len(cfg.PR.RequiredKeys) > 0 {
			prRequiredKeys = cfg.PR.RequiredKeys
		}
	}

	for _, iss := range issues {
		labels := iss.LabelNames()
		if cfg != nil && cfg.IsIssueExempt(labels) {
			continue
		}

		parsed := ParseTaskLabels(labels)
		if !parsed.Enrolled {
			// Unlabeled issues (neither task::* nor stage::*) are out-of-pipeline and ignored.
			continue
		}

		latestBlockedComment := ExtractLatestBlockedReason(iss.Comments)
		task := Task{
			IssueNumber:          iss.Number,
			IssueTitle:           iss.Title,
			IssueURL:             iss.URL,
			Labels:               labels,
			State:                parsed.State,
			Stage:                parsed.Stage,
			StageState:           StagePending,
			ObservedStageState:   parsed.StageState,
			LatestBlockedComment: latestBlockedComment,
		}
		if parsed.State == StateDone {
			task.StageState = ""
		}

		issueFields, issueContractErr := shared.ValidateYAMLContract(iss.Body, issueRequiredKeys, "Issue")
		var dependsOnErr error
		if issueContractErr == nil {
			task.Scope = ExtractScope(issueFields)
			task.DependsOn, dependsOnErr = ExtractDependsOn(issueFields, iss.Number)
		}

		linkedEntries := prsByIssue[iss.Number]
		var linkedPRs []github.PRSummary
		if len(linkedEntries) > 0 {
			linkedPRs = make([]github.PRSummary, len(linkedEntries))
			for i, entry := range linkedEntries {
				linkedPRs[i] = entry.summary
			}
		}
		task.OpenPRCount = len(linkedPRs)
		var (
			singlePRFacts           *prFacts
			singlePRContractChecked bool
			singlePRContractErr     error
		)
		if len(linkedEntries) == 1 {
			p := linkedEntries[0].summary
			task.PRNumber = p.Number
			task.PRTitle = p.Title
			task.PRURL = p.URL
			task.PRHeadRef = p.HeadRefName
			task.PRHeadOID = p.HeadRefOID
			task.PRIsDraft = p.IsDraft
			facts := inspectPRFacts(p)
			singlePRFacts = &facts
			task.CISummary = formatCIChecksSummaryFromResult(p.StatusCheckRollup, facts.ci)
			task.ReviewRounds = facts.rounds
			if !isPRExempt(cfg, p) {
				singlePRContractErr = validateRequiredContractFields(linkedEntries[0].fields, prRequiredKeys, "PR")
			}
			singlePRContractChecked = true
		} else if len(linkedEntries) > 1 {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("%d open PRs linked to Issue #%d", len(linkedEntries), iss.Number))
		}

		// Gate 1: Label integrity (missing dimension, duplicate labels, unknown label, task::done + stage::* conflict).
		if parsed.Err != "" {
			if parsed.HasTaskDone {
				lastStage := pipe.LastStage()
				markErrorRollback(&task, parsed.Err, StateInProgress, lastStage)
			} else {
				targetStage := parsed.Stage
				if targetStage == "" {
					targetStage = pipe.FirstStage()
				} else if _, ok := pipe.Stage(targetStage); !ok {
					targetStage = pipe.FirstStage()
				}
				var targetTaskState TaskState
				if parsed.State == "" {
					targetTaskState = StateInProgress
				}
				markErrorRollback(&task, parsed.Err, targetTaskState, targetStage)
			}
			snap.Tasks = append(snap.Tasks, task)
			continue
		}

		// Gate 2: Already halted on GitHub (stage::<name>::error).
		if task.ObservedStageState == StageError {
			task.StageState = StageError
			task.WorkKind = WorkNone
			task.PendingAction = PendingActionNone
			if latestBlockedComment != "" {
				task.BlockReason = latestBlockedComment
				task.Detail = latestBlockedComment
			} else if len(linkedPRs) > 1 {
				task.Detail = fmt.Sprintf("error (%d open PRs linked to Issue #%d)", len(linkedPRs), iss.Number)
			} else {
				task.Detail = "error (awaiting human recovery)"
			}
			snap.Tasks = append(snap.Tasks, task)
			continue
		}

		// Gate 3: Strict label-vs-fact consistency delegated to registered Pipeline Stages.
		if task.State == StateDone {
			evaluateDoneStage(&task, iss, linkedPRs, pipe.LastStage())
		} else if st, ok := pipe.Stage(task.Stage); ok {
			evalIn := StageEvalInput{
				Task:             task,
				Issue:            iss,
				IssueContractErr: issueContractErr,
				LinkedPRs:        linkedPRs,
				Config:           cfg,
				PRRequiredKeys:   prRequiredKeys,
				TargetBranch:     targetBranch,
				MaxRounds:        maxRounds,
				AutoClose:        autoClose,
			}
			var res StageEvalResult
			switch st.(type) {
			case ImplementStage, *ImplementStage:
				res = evaluateImplementStage(evalIn, singlePRFacts, singlePRContractChecked, singlePRContractErr)
			case VerifyStage, *VerifyStage:
				res = evaluateVerifyStage(evalIn, singlePRFacts, singlePRContractChecked, singlePRContractErr)
			default:
				res = st.Evaluate(evalIn)
			}
			applyStageEvalResult(&task, res)
		} else {
			markErrorRollback(&task, fmt.Sprintf("unknown stage %q", task.Stage), "", pipe.FirstStage())
		}

		// Gate 3b: Optional depends_on contract validation (invalid entries or self-dependency).
		if dependsOnErr != nil && task.PendingAction != PendingActionError {
			markError(&task, dependsOnErr.Error())
		}

		snap.Tasks = append(snap.Tasks, task)
	}

	// Evaluate read-only depends_on DAG cycle detection and open prerequisite gating.
	applyDependsOn(snap.Tasks, openIssueSet)

	// Reflect active in-process worker status and detect stage::<name>::<state> label drift
	// (e.g., waiting <-> pending transitions or orphaned ::running with no live worker).
	for i := range snap.Tasks {
		t := &snap.Tasks[i]
		if r, ok := runningByIssue[t.IssueNumber]; ok {
			if t.PendingAction == PendingActionNone &&
				t.StageState != StageError &&
				t.State != StateDone &&
				t.Stage == r.Stage &&
				t.StageState == StagePending {
				t.StageState = StageRunning
			}
		}
		if t.PendingAction == PendingActionNone &&
			t.State != StateDone &&
			t.StageState != StageError &&
			t.StageState != StageRunning &&
			t.StageState.Valid() &&
			t.ObservedStageState != "" &&
			t.ObservedStageState != t.StageState {
			t.PendingAction = PendingActionSyncStageState
			t.PendingStageState = t.StageState
		}
	}

	// Sort deterministically by pull-based priority, then ascending IssueNumber.
	sort.SliceStable(snap.Tasks, func(i, j int) bool {
		pi, pj := pipe.TaskPriority(snap.Tasks[i]), pipe.TaskPriority(snap.Tasks[j])
		if pi != pj {
			return pi < pj
		}
		return snap.Tasks[i].IssueNumber < snap.Tasks[j].IssueNumber
	})

	return snap
}

func applyStageEvalResult(task *Task, res StageEvalResult) {
	if res.ReviewRounds != nil {
		task.ReviewRounds = *res.ReviewRounds
	}
	if res.BlockReason != "" || res.PendingAction == PendingActionError {
		reason := res.BlockReason
		if reason == "" {
			reason = res.Detail
		}
		if reason == "" {
			reason = fmt.Sprintf("stage::%s error", task.Stage)
		}
		markError(task, reason)
		return
	}
	task.WorkKind = res.WorkKind
	task.SubPriority = res.SubPriority
	task.IsRework = res.IsRework
	if res.StageState != "" {
		task.StageState = res.StageState
	} else {
		task.StageState = StagePending
	}
	task.WaitReason = res.WaitReason
	task.PendingAction = res.PendingAction
	task.PendingRouteTarget = res.PendingRouteTarget
	task.Detail = res.Detail
}

func markError(task *Task, reason string) {
	markErrorRollback(task, reason, "", "")
}

func markErrorRollback(task *Task, reason string, targetTaskState TaskState, targetStage StageID) {
	task.WorkKind = WorkNone
	task.StageState = StageError
	task.WaitReason = ""
	task.BlockReason = reason
	task.Detail = reason
	task.PendingAction = PendingActionError
	task.PendingTaskState = targetTaskState
	task.PendingRouteTarget = targetStage
	task.PendingStageState = StageError
	if targetStage != "" && (task.Stage == "" || task.Stage == StageDone) {
		task.Stage = targetStage
	}
}

// applyDependsOn performs O(V + E) single-pass Tarjan SCC cycle detection across open
// enrolled tasks' depends_on edges and holds active tasks whose prerequisite issues are still OPEN.
func applyDependsOn(tasks []Task, openIssueSet map[int]bool) {
	if len(tasks) == 0 {
		return
	}

	nodeIdx := make(map[int]int, len(tasks))
	nodes := make([]int, 0, len(tasks))
	depsByNode := make([][]int, 0, len(tasks))
	for _, t := range tasks {
		if !openIssueSet[t.IssueNumber] || len(t.DependsOn) == 0 {
			continue
		}
		if idx, exists := nodeIdx[t.IssueNumber]; exists {
			depsByNode[idx] = t.DependsOn
			continue
		}
		nodeIdx[t.IssueNumber] = len(nodes)
		nodes = append(nodes, t.IssueNumber)
		depsByNode = append(depsByNode, t.DependsOn)
	}

	vCount := len(nodes)
	if vCount > 0 {
		// Sort graph nodes by ascending IssueNumber for deterministic Tarjan traversal regardless of input order.
		order := make([]int, vCount)
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(i, j int) bool {
			return nodes[order[i]] < nodes[order[j]]
		})
		sortedNodes := make([]int, vCount)
		sortedDeps := make([][]int, vCount)
		for newIdx, oldIdx := range order {
			sortedNodes[newIdx] = nodes[oldIdx]
			sortedDeps[newIdx] = depsByNode[oldIdx]
			nodeIdx[nodes[oldIdx]] = newIdx
		}
		nodes = sortedNodes

		adj := make([][]int, vCount)
		hasSelfLoop := make([]bool, vCount)
		for u := 0; u < vCount; u++ {
			deps := sortedDeps[u]
			edges := make([]int, 0, len(deps))
			for _, dep := range deps {
				if dep == nodes[u] {
					hasSelfLoop[u] = true
					continue
				}
				if v, ok := nodeIdx[dep]; ok {
					edges = append(edges, v)
				}
			}
			adj[u] = edges
		}

		// Iterative Tarjan Strongly Connected Components in O(V + E).
		type tarjanFrame struct {
			u       int
			edgeIdx int
		}
		index := make([]int, vCount)
		lowlink := make([]int, vCount)
		onStack := make([]bool, vCount)
		stack := make([]int, 0, vCount)
		callStack := make([]tarjanFrame, 0, 32)
		nextIndex := 1

		sccID := make([]int, vCount)
		var cyclicSCCs [][]int
		var selfLoopNodes []int

		for start := 0; start < vCount; start++ {
			if index[start] != 0 {
				continue
			}
			index[start] = nextIndex
			lowlink[start] = nextIndex
			nextIndex++
			onStack[start] = true
			stack = append(stack, start)
			callStack = append(callStack, tarjanFrame{u: start, edgeIdx: 0})

			for len(callStack) > 0 {
				top := &callStack[len(callStack)-1]
				u := top.u
				if top.edgeIdx < len(adj[u]) {
					v := adj[u][top.edgeIdx]
					top.edgeIdx++
					if index[v] == 0 {
						index[v] = nextIndex
						lowlink[v] = nextIndex
						nextIndex++
						onStack[v] = true
						stack = append(stack, v)
						callStack = append(callStack, tarjanFrame{u: v, edgeIdx: 0})
					} else if onStack[v] && index[v] < lowlink[u] {
						lowlink[u] = index[v]
					}
					continue
				}

				callStack = callStack[:len(callStack)-1]
				if len(callStack) > 0 {
					parent := callStack[len(callStack)-1].u
					if lowlink[u] < lowlink[parent] {
						lowlink[parent] = lowlink[u]
					}
				}

				if lowlink[u] == index[u] {
					var scc []int
					for {
						w := stack[len(stack)-1]
						stack = stack[:len(stack)-1]
						onStack[w] = false
						scc = append(scc, w)
						if w == u {
							break
						}
					}
					if len(scc) > 1 {
						id := len(cyclicSCCs) + 1
						for _, w := range scc {
							sccID[w] = id
						}
						cyclicSCCs = append(cyclicSCCs, scc)
					} else if len(scc) == 1 && hasSelfLoop[scc[0]] {
						selfLoopNodes = append(selfLoopNodes, scc[0])
					}
				}
			}
		}

		cycleReasons := make([]string, vCount)
		for _, u := range selfLoopNodes {
			cycleReasons[u] = formatCyclePath([]int{nodes[u], nodes[u]})
		}

		if len(cyclicSCCs) > 0 {
			revAdj := make([][]int, vCount)
			for _, scc := range cyclicSCCs {
				for _, u := range scc {
					id := sccID[u]
					for _, v := range adj[u] {
						if sccID[v] == id {
							revAdj[v] = append(revAdj[v], u)
						}
					}
				}
			}

			fwdParent := make([]int, vCount)
			revNext := make([]int, vCount)
			visited := make([]int, vCount)
			mark := make([]int, vCount)
			visitStamp := 0
			markStamp := 0
			var queue []int
			var cycleIssues []int
			var suffix []int

			for sccIdx, scc := range cyclicSCCs {
				id := sccIdx + 1
				sort.Ints(scc)
				root := scc[0]
				for _, w := range scc {
					fwdParent[w] = -1
					revNext[w] = -1
				}

				// Forward BFS from root within the SCC -> shortest path from root to every node.
				visitStamp++
				visited[root] = visitStamp
				queue = append(queue[:0], root)
				for head := 0; head < len(queue); head++ {
					u := queue[head]
					for _, v := range adj[u] {
						if sccID[v] == id && visited[v] != visitStamp {
							visited[v] = visitStamp
							fwdParent[v] = u
							queue = append(queue, v)
						}
					}
				}

				// Reverse BFS from root within the SCC -> shortest path from every node to root.
				visitStamp++
				visited[root] = visitStamp
				queue = append(queue[:0], root)
				for head := 0; head < len(queue); head++ {
					v := queue[head]
					for _, u := range revAdj[v] {
						if sccID[u] == id && visited[u] != visitStamp {
							visited[u] = visitStamp
							revNext[u] = v
							queue = append(queue, u)
						}
					}
				}

				// Extract an elementary deterministic cycle starting/ending at each node in the SCC.
				for _, u := range scc {
					cycleIssues = cycleIssues[:0]
					if u == root {
						cycleIssues = append(cycleIssues, nodes[root])
						firstNext := -1
						for _, w := range adj[root] {
							if sccID[w] == id {
								firstNext = w
								break
							}
						}
						for cur := firstNext; cur != -1; cur = revNext[cur] {
							cycleIssues = append(cycleIssues, nodes[cur])
						}
					} else {
						markStamp++
						for x := u; x != -1; x = fwdParent[x] {
							mark[x] = markStamp
						}
						cycleIssues = append(cycleIssues, nodes[u])
						meet := revNext[u]
						for meet != -1 && mark[meet] != markStamp {
							cycleIssues = append(cycleIssues, nodes[meet])
							meet = revNext[meet]
						}
						if meet != -1 {
							cycleIssues = append(cycleIssues, nodes[meet])
							suffix = suffix[:0]
							for x := u; x != meet && x != -1; x = fwdParent[x] {
								suffix = append(suffix, nodes[x])
							}
							for k := len(suffix) - 1; k >= 0; k-- {
								cycleIssues = append(cycleIssues, suffix[k])
							}
						}
					}
					if len(cycleIssues) >= 2 {
						cycleReasons[u] = formatCyclePath(cycleIssues)
					}
				}
			}
		}

		for i := range tasks {
			t := &tasks[i]
			if !openIssueSet[t.IssueNumber] || len(t.DependsOn) == 0 {
				continue
			}
			if u, ok := nodeIdx[t.IssueNumber]; ok && cycleReasons[u] != "" {
				if t.StageState != StageError && t.PendingAction != PendingActionError {
					markError(t, cycleReasons[u])
				}
			}
		}
	}

	for i := range tasks {
		t := &tasks[i]
		if t.StageState == StageError || t.State == StateDone || t.PendingAction == PendingActionError || len(t.DependsOn) == 0 {
			continue
		}
		var unsatisfied []int
		for _, dep := range t.DependsOn {
			if openIssueSet[dep] {
				unsatisfied = append(unsatisfied, dep)
			}
		}
		if len(unsatisfied) > 0 {
			t.UnsatisfiedDeps = unsatisfied
			t.WorkKind = WorkNone
			t.PendingAction = PendingActionNone
			t.StageState = StageWaiting
			t.WaitReason = formatDependsOnWaitReason(unsatisfied)
			t.Detail = t.WaitReason
		}
	}
}

func formatCyclePath(cycle []int) string {
	parts := make([]string, len(cycle))
	for i, n := range cycle {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return "dependency cycle detected: " + strings.Join(parts, " -> ")
}

func formatDependsOnWaitReason(unsatisfied []int) string {
	parts := make([]string, len(unsatisfied))
	for i, n := range unsatisfied {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return "waiting on depends_on: " + strings.Join(parts, ", ")
}

func evaluateDoneStage(task *Task, iss github.IssueSummary, linkedPRs []github.PRSummary, lastStage StageID) {
	issueOpen := !strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED")
	if issueOpen && len(linkedPRs) > 0 {
		markErrorRollback(task, fmt.Sprintf("task::done inconsistent: Issue #%d is still open with %d open PR(s)", iss.Number, len(linkedPRs)), StateInProgress, lastStage)
		return
	}
	if issueOpen {
		markErrorRollback(task, fmt.Sprintf("task::done inconsistent: Issue #%d is still open", iss.Number), StateInProgress, lastStage)
		return
	}
	if len(linkedPRs) > 0 {
		markErrorRollback(task, fmt.Sprintf("task::done inconsistent: Issue #%d still has %d open PR(s)", iss.Number, len(linkedPRs)), StateInProgress, lastStage)
		return
	}
	task.Stage = StageDone
	task.StageState = ""
	task.WorkKind = WorkNone
	task.PendingAction = PendingActionNone
	task.Detail = "done"
}

type prFacts struct {
	rounds               int
	hasMergeConflict     bool
	approved             bool
	requestChangesOnHead bool
	ci                   github.CICheckResult
	ciFailed             bool
}

func inspectPRFacts(p github.PRSummary) prFacts {
	timeline := github.BuildReviewTimeline(p.Reviews, p.Comments)
	rounds := 0
	latestVerdict := ""
	latestCommit := ""
	for _, entry := range timeline {
		if entry.Verdict == "REQUEST_CHANGES" {
			rounds++
		}
		latestVerdict = entry.Verdict
		latestCommit = entry.CommitOID
	}

	hasMergeConflict := strings.EqualFold(strings.TrimSpace(p.Mergeable), "CONFLICTING") ||
		strings.EqualFold(strings.TrimSpace(p.MergeStateStatus), "DIRTY")
	approved := evaluateReviewApprovalFromTimeline(p.HeadRefOID, p.ReviewDecision, timeline)
	ci := github.EvaluateCIChecks(p.StatusCheckRollup)
	headOID := strings.TrimSpace(p.HeadRefOID)
	requestChangesOnHead := latestVerdict == "REQUEST_CHANGES" &&
		(latestCommit == "" || headOID == "" || latestCommit == headOID)

	return prFacts{
		rounds:               rounds,
		hasMergeConflict:     hasMergeConflict,
		approved:             approved,
		requestChangesOnHead: requestChangesOnHead,
		ci:                   ci,
		ciFailed:             len(ci.Failed) > 0,
	}
}

func evaluateReviewApprovalFromTimeline(headRefOID, reviewDecision string, timeline []github.ReviewTimelineEntry) bool {
	if strings.EqualFold(strings.TrimSpace(reviewDecision), "CHANGES_REQUESTED") {
		return false
	}
	if len(timeline) == 0 {
		return false
	}
	latest := timeline[len(timeline)-1]
	if latest.Verdict != "APPROVE" || !latest.FromReview {
		return false
	}
	headRefOID = strings.TrimSpace(headRefOID)
	if headRefOID != "" {
		if latest.CommitOID == "" || latest.CommitOID != headRefOID {
			return false
		}
	}
	return true
}

func formatCIChecksSummaryFromResult(checks []github.StatusCheckRecord, res github.CICheckResult) string {
	if len(checks) == 0 {
		return "no CI check records"
	}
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

func validateRequiredContractFields(fields map[string]any, requiredKeys []string, kind string) error {
	var missing []string
	for _, key := range requiredKeys {
		val, exists := fields[key]
		if !exists || isEmptyContractValue(val) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s top YAML contract has missing or empty required fields: %s.", kind, strings.Join(missing, ", "))
	}
	return nil
}

func isEmptyContractValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		if len(x) == 0 {
			return true
		}
		for _, item := range x {
			if !isEmptyContractValue(item) {
				return false
			}
		}
		return true
	case map[string]any:
		return len(x) == 0
	default:
		return strings.TrimSpace(fmt.Sprint(v)) == ""
	}
}

func formatReworkDetail(facts prFacts, p github.PRSummary, targetBranch string, maxRounds int) string {
	switch {
	case facts.hasMergeConflict:
		base := strings.TrimSpace(targetBranch)
		if base == "" {
			base = strings.TrimSpace(p.BaseRefName)
		}
		if base == "" {
			base = "dev"
		}
		return fmt.Sprintf("merge conflict with %s (resolve & push)", base)
	case facts.requestChangesOnHead:
		return fmt.Sprintf("REQUEST_CHANGES (round %d/%d)", facts.rounds, maxRounds)
	default:
		return facts.ci.Reason
	}
}

func isPRExempt(cfg *shared.Config, p github.PRSummary) bool {
	if cfg == nil {
		return false
	}
	return cfg.IsPRExempt(p.LabelNames(), p.BaseRefName)
}

const (
	blockedCommentMarker  = "<!-- andon:blocked -->"
	blockedLinePrefix     = "**Andon blocked**"
	maxBlockedReasonChars = 280
)

func normalizeBlockedReason(reason string) string {
	clean := strings.Join(strings.Fields(reason), " ")
	if clean == "" {
		return ""
	}
	return clipLogSnippet(clean, maxBlockedReasonChars)
}

// FormatBlockedComment formats a concise, machine-parseable GitHub Issue comment
// explaining why Andon transitioned an Issue to stage::<name>::error.
func FormatBlockedComment(stage StageID, reason string, wip *WorktreeWIP) string {
	cleanReason := normalizeBlockedReason(reason)
	if cleanReason == "" {
		cleanReason = "error (awaiting human recovery)"
	}
	var b strings.Builder
	b.WriteString(blockedCommentMarker)
	b.WriteByte('\n')
	stageStr := strings.TrimSpace(string(stage))
	if stageStr != "" && stage != StageDone {
		fmt.Fprintf(&b, "%s (`stage::%s::error`): %s\n", blockedLinePrefix, stageStr, cleanReason)
	} else {
		fmt.Fprintf(&b, "%s: %s\n", blockedLinePrefix, cleanReason)
	}
	if wip != nil {
		pathLabel := strings.TrimSpace(wip.Path)
		if pathLabel == "" {
			pathLabel = "(unknown)"
		}
		branchLabel := strings.TrimSpace(wip.Branch)
		if branchLabel == "" {
			branchLabel = "(detached)"
		}
		fmt.Fprintf(&b, "- WIP: `%s` (`%s`, %d dirty file(s), %d unpushed commit(s))\n",
			pathLabel, branchLabel, wip.DirtyFiles, wip.UnpushedCommits)
	}
	if stageStr != "" && stage != StageDone {
		fmt.Fprintf(&b, "- Recovery: fix the issue and change label `stage::%s::error` -> `stage::%s::pending`.", stageStr, stageStr)
	} else {
		b.WriteString("- Recovery: fix the issue and change label `stage::<name>::error` -> `stage::<name>::pending`.")
	}
	return b.String()
}

// ExtractLatestBlockedReason scans Issue comments (newest by timestamp, breaking ties by
// reverse slice order) for the latest structured `<!-- andon:blocked -->` comment and returns
// its concise single-line block reason.
func ExtractLatestBlockedReason(comments []github.ReviewRecord) string {
	bestReason := ""
	var bestTS int64
	found := false
	for i := len(comments) - 1; i >= 0; i-- {
		reason := parseBlockedCommentReason(comments[i].Body)
		if reason == "" {
			continue
		}
		ts := parseBlockedCommentTime(comments[i])
		if !found || ts > bestTS {
			found = true
			bestTS = ts
			bestReason = reason
		}
	}
	return bestReason
}

func parseBlockedCommentTime(c github.ReviewRecord) int64 {
	raw := strings.TrimSpace(c.CreatedAt)
	if raw == "" {
		raw = strings.TrimSpace(c.SubmittedAt)
	}
	if raw == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return 0
	}
	return t.UnixNano()
}

func parseBlockedCommentReason(body string) string {
	if !strings.Contains(body, blockedCommentMarker) {
		return ""
	}
	sawMarker := false
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if !sawMarker {
			idx := strings.Index(line, blockedCommentMarker)
			if idx == -1 {
				continue
			}
			sawMarker = true
			line = strings.TrimSpace(line[idx+len(blockedCommentMarker):])
			if line == "" {
				continue
			}
		}
		if !strings.HasPrefix(line, blockedLinePrefix) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, blockedLinePrefix))
		if strings.HasPrefix(rest, "(") {
			closeIdx := strings.Index(rest, ")")
			if closeIdx == -1 {
				continue
			}
			rest = strings.TrimSpace(rest[closeIdx+1:])
		}
		if !strings.HasPrefix(rest, ":") {
			continue
		}
		if reason := normalizeBlockedReason(strings.TrimPrefix(rest, ":")); reason != "" {
			return reason
		}
	}
	return ""
}
