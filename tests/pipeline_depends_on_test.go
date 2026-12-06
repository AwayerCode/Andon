package tests

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

func testIssueContractBodyWithDeps(dependsOnYAML string, scope ...string) string {
	quoted := make([]string, 0, len(scope))
	for _, s := range scope {
		quoted = append(quoted, `"`+s+`"`)
	}
	var b strings.Builder
	b.WriteString("```yaml\n")
	b.WriteString("scope: [" + strings.Join(quoted, ", ") + "]\n")
	if dependsOnYAML != "" {
		b.WriteString("depends_on: " + dependsOnYAML + "\n")
	}
	b.WriteString("invariants: [keep]\n")
	b.WriteString("non_goals: [none]\n")
	b.WriteString("acceptance: [pass]\n")
	b.WriteString("```\n\nDetails")
	return b.String()
}

func TestPipelineDependsOn_ExtractParsing(t *testing.T) {
	validCases := []struct {
		name   string
		fields map[string]any
		self   int
		want   []int
	}{
		{name: "nil_fields", fields: nil, self: 10, want: nil},
		{name: "omitted", fields: map[string]any{"scope": []string{"a"}}, self: 10, want: nil},
		{name: "nil_value", fields: map[string]any{"depends_on": nil}, self: 10, want: nil},
		{name: "empty_string", fields: map[string]any{"depends_on": "   "}, self: 10, want: nil},
		{name: "empty_any_slice", fields: map[string]any{"depends_on": []any{}}, self: 10, want: nil},
		{name: "empty_int_slice", fields: map[string]any{"depends_on": []int{}}, self: 10, want: nil},
		{name: "empty_string_slice", fields: map[string]any{"depends_on": []string{}}, self: 10, want: nil},
		{name: "scalar_int", fields: map[string]any{"depends_on": 65}, self: 10, want: []int{65}},
		{name: "scalar_int64", fields: map[string]any{"depends_on": int64(65)}, self: 10, want: []int{65}},
		{name: "scalar_uint", fields: map[string]any{"depends_on": uint(65)}, self: 10, want: []int{65}},
		{name: "scalar_string_num", fields: map[string]any{"depends_on": "65"}, self: 10, want: []int{65}},
		{name: "scalar_string_hash", fields: map[string]any{"depends_on": " #65 "}, self: 10, want: []int{65}},
		{name: "int_list_unsorted_dup", fields: map[string]any{"depends_on": []int{66, 65, 66}}, self: 10, want: []int{65, 66}},
		{name: "string_list_hash", fields: map[string]any{"depends_on": []string{"#66", "#65"}}, self: 10, want: []int{65, 66}},
		{name: "mixed_any_list", fields: map[string]any{"depends_on": []any{66, "#65", "65", 70}}, self: 10, want: []int{65, 66, 70}},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pipeline.ExtractDependsOn(tc.fields, tc.self)
			if err != nil {
				t.Fatalf("ExtractDependsOn(%v) unexpected error: %v", tc.fields, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ExtractDependsOn(%v) = %v, want %v", tc.fields, got, tc.want)
			}
		})
	}

	invalidCases := []struct {
		name    string
		fields  map[string]any
		self    int
		wantSub string
	}{
		{name: "zero_int", fields: map[string]any{"depends_on": 0}, self: 10, wantSub: "positive issue number"},
		{name: "negative_int", fields: map[string]any{"depends_on": -5}, self: 10, wantSub: "positive issue number"},
		{name: "zero_in_list", fields: map[string]any{"depends_on": []any{65, 0}}, self: 10, wantSub: "positive issue number"},
		{name: "zero_string", fields: map[string]any{"depends_on": "#0"}, self: 10, wantSub: "positive issue number"},
		{name: "leading_zero_string", fields: map[string]any{"depends_on": "065"}, self: 10, wantSub: "positive issue number"},
		{name: "double_hash", fields: map[string]any{"depends_on": "##65"}, self: 10, wantSub: "positive issue number"},
		{name: "non_numeric_string", fields: map[string]any{"depends_on": "abc"}, self: 10, wantSub: "positive issue number"},
		{name: "empty_elem_in_list", fields: map[string]any{"depends_on": []any{""}}, self: 10, wantSub: "positive issue number"},
		{name: "nil_elem_in_list", fields: map[string]any{"depends_on": []any{nil}}, self: 10, wantSub: "positive issue number"},
		{name: "bool_value", fields: map[string]any{"depends_on": true}, self: 10, wantSub: "positive issue number"},
		{name: "float_value", fields: map[string]any{"depends_on": 1.5}, self: 10, wantSub: "positive issue number"},
		{name: "map_value", fields: map[string]any{"depends_on": map[string]any{"a": 1}}, self: 10, wantSub: "positive issue number"},
		{name: "self_dep_scalar", fields: map[string]any{"depends_on": 10}, self: 10, wantSub: "self-dependency"},
		{name: "self_dep_list", fields: map[string]any{"depends_on": []any{5, "#10"}}, self: 10, wantSub: "self-dependency"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pipeline.ExtractDependsOn(tc.fields, tc.self)
			if err == nil {
				t.Fatalf("ExtractDependsOn(%v, self=%d) = %v, want error containing %q", tc.fields, tc.self, got, tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestPipelineDependsOn_InvalidAndSelfDepBlocked(t *testing.T) {
	issues := []github.IssueSummary{
		makeIssueSummary(t, 10, "Self dependent", testIssueContractBodyWithDeps("[10]", "source/a"), "OPEN", "state:ready", "stage:implement"),
		makeIssueSummary(t, 11, "Malformed dep", testIssueContractBodyWithDeps(`["#abc"]`, "source/b"), "OPEN", "state:ready", "stage:implement"),
		makeIssueSummary(t, 12, "Already blocked bad dep", testIssueContractBodyWithDeps("[0]", "source/c"), "OPEN", "state:blocked", "stage:implement"),
		makeIssueSummary(t, 13, "Valid scalar dep", testIssueContractBodyWithDeps(`"#99"`, "source/d"), "OPEN", "state:ready", "stage:implement"),
	}

	snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})

	t10 := testFindTask(t, snap, 10)
	if t10.PendingAction != pipeline.PendingActionBlock || t10.WorkKind != pipeline.WorkNone || !strings.Contains(t10.BlockReason, "self-dependency") {
		t.Fatalf("expected #10 blocked for self-dependency, got %+v", t10)
	}
	if t10.State != pipeline.StateReady || t10.Stage != pipeline.StageImplement {
		t.Fatalf("Scan must never rewrite labels on #10: got state=%q stage=%q", t10.State, t10.Stage)
	}

	t11 := testFindTask(t, snap, 11)
	if t11.PendingAction != pipeline.PendingActionBlock || t11.WorkKind != pipeline.WorkNone || !strings.Contains(t11.BlockReason, "invalid depends_on") {
		t.Fatalf("expected #11 blocked for invalid depends_on, got %+v", t11)
	}

	t12 := testFindTask(t, snap, 12)
	if t12.State != pipeline.StateBlocked || t12.PendingAction != pipeline.PendingActionNone {
		t.Fatalf("already-blocked #12 should keep PendingActionNone, got %+v", t12)
	}

	// #99 is closed (not in open issues), so #13 is immediately ready to dispatch.
	t13 := testFindTask(t, snap, 13)
	if !t13.IsDispatchable() || !reflect.DeepEqual(t13.DependsOn, []int{99}) || len(t13.UnsatisfiedDeps) != 0 {
		t.Fatalf("expected #13 dispatchable with satisfied dep #99, got %+v", t13)
	}

	batch := pipeline.PlanDispatch(snap.Tasks, nil, nil, 4, true)
	if len(batch) != 1 || batch[0].IssueNumber != 13 {
		t.Fatalf("expected PlanDispatch to select only #13, got %+v", batch)
	}
}

func TestPipelineDependsOn_CycleDetection(t *testing.T) {
	t.Run("two_node_cycle", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 1, "Node 1", testIssueContractBodyWithDeps("[2]", "source/n1"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 2, "Node 2", testIssueContractBodyWithDeps(`["#1"]`, "source/n2"), "OPEN", "state:ready", "stage:implement"),
		}
		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})

		t1 := testFindTask(t, snap, 1)
		if t1.PendingAction != pipeline.PendingActionBlock || t1.BlockReason != "dependency cycle detected: #1 -> #2 -> #1" {
			t.Fatalf("unexpected #1 cycle result: %+v", t1)
		}
		t2 := testFindTask(t, snap, 2)
		if t2.PendingAction != pipeline.PendingActionBlock || t2.BlockReason != "dependency cycle detected: #2 -> #1 -> #2" {
			t.Fatalf("unexpected #2 cycle result: %+v", t2)
		}
		if batch := pipeline.PlanDispatch(snap.Tasks, nil, nil, 4, true); len(batch) != 0 {
			t.Fatalf("expected 0 dispatchable tasks in 2-node cycle, got %+v", batch)
		}
	})

	t.Run("three_node_cycle_and_external_dependent", func(t *testing.T) {
		// #10 -> #11 -> #12 -> #10 is a 3-node cycle; #13 -> #10 is NOT a cycle member (waits on #10).
		// Reverse input order to verify deterministic cycle paths.
		issues := []github.IssueSummary{
			makeIssueSummary(t, 13, "Downstream", testIssueContractBodyWithDeps("[10]", "source/d13"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 12, "Cycle C", testIssueContractBodyWithDeps("[10]", "source/c12"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 11, "Cycle B", testIssueContractBodyWithDeps("[12]", "source/b11"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 10, "Cycle A", testIssueContractBodyWithDeps("[11]", "source/a10"), "OPEN", "state:ready", "stage:implement"),
		}
		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})

		for num, wantReason := range map[int]string{
			10: "dependency cycle detected: #10 -> #11 -> #12 -> #10",
			11: "dependency cycle detected: #11 -> #12 -> #10 -> #11",
			12: "dependency cycle detected: #12 -> #10 -> #11 -> #12",
		} {
			tk := testFindTask(t, snap, num)
			if tk.PendingAction != pipeline.PendingActionBlock || tk.BlockReason != wantReason || tk.WorkKind != pipeline.WorkNone {
				t.Fatalf("issue #%d: got action=%q reason=%q work=%q, want block %q", num, tk.PendingAction, tk.BlockReason, tk.WorkKind, wantReason)
			}
		}

		t13 := testFindTask(t, snap, 13)
		if t13.PendingAction != pipeline.PendingActionNone || t13.SchedulerStatus != pipeline.SchedulerWaiting || !reflect.DeepEqual(t13.UnsatisfiedDeps, []int{10}) {
			t.Fatalf("expected non-cycle dependent #13 to wait on #10, got %+v", t13)
		}
	})

	t.Run("overlapping_figure_eight_cycles", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 20, "Left", testIssueContractBodyWithDeps("[21]", "source/l"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 21, "Hub", testIssueContractBodyWithDeps("[20, 22]", "source/h"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 22, "Right", testIssueContractBodyWithDeps("[21]", "source/r"), "OPEN", "state:ready", "stage:implement"),
		}
		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})
		for _, num := range []int{20, 21, 22} {
			tk := testFindTask(t, snap, num)
			if tk.PendingAction != pipeline.PendingActionBlock || !strings.HasPrefix(tk.BlockReason, "dependency cycle detected:") {
				t.Fatalf("expected cycle member #%d flagged PendingActionBlock, got %+v", num, tk)
			}
		}
	})
}

func TestPipelineDependsOn_DiamondDAGLifecycle(t *testing.T) {
	issueA := makeIssueSummary(t, 10, "Base A", testIssueContractBodyWithDeps("", "source/a"), "OPEN", "state:ready", "stage:implement")
	issueB := makeIssueSummary(t, 11, "Branch B", testIssueContractBodyWithDeps("[10]", "source/b"), "OPEN", "state:ready", "stage:implement")
	issueC := makeIssueSummary(t, 12, "Branch C", testIssueContractBodyWithDeps(`"#10"`, "source/c"), "OPEN", "state:ready", "stage:implement")
	issueD := makeIssueSummary(t, 13, "Join D", testIssueContractBodyWithDeps(`["#12", "#11"]`, "source/d"), "OPEN", "state:ready", "stage:implement")

	plannedIDs := func(snap *pipeline.Snapshot) []int {
		batch := pipeline.PlanDispatch(snap.Tasks, nil, nil, 4, true)
		ids := make([]int, len(batch))
		for i, tk := range batch {
			ids[i] = tk.IssueNumber
		}
		return ids
	}

	// Phase 1: A is open -> only A dispatches; B, C wait on #10; D waits on #11, #12.
	snap1 := pipeline.EvaluateSnapshot(nil, []github.IssueSummary{issueA, issueB, issueC, issueD}, nil, pipeline.ScanOptions{})
	if got := plannedIDs(snap1); !reflect.DeepEqual(got, []int{10}) {
		t.Fatalf("phase 1 PlanDispatch = %v, want [10]", got)
	}
	tB1 := testFindTask(t, snap1, 11)
	if tB1.SchedulerStatus != pipeline.SchedulerWaiting || tB1.WorkKind != pipeline.WorkNone || tB1.WaitReason != "waiting on depends_on: #10" || !reflect.DeepEqual(tB1.UnsatisfiedDeps, []int{10}) {
		t.Fatalf("phase 1 B unexpected: %+v", tB1)
	}
	tC1 := testFindTask(t, snap1, 12)
	if tC1.SchedulerStatus != pipeline.SchedulerWaiting || tC1.WaitReason != "waiting on depends_on: #10" {
		t.Fatalf("phase 1 C unexpected: %+v", tC1)
	}
	tD1 := testFindTask(t, snap1, 13)
	if tD1.SchedulerStatus != pipeline.SchedulerWaiting || tD1.WaitReason != "waiting on depends_on: #11, #12" || !reflect.DeepEqual(tD1.UnsatisfiedDeps, []int{11, 12}) {
		t.Fatalf("phase 1 D unexpected: %+v", tD1)
	}

	// Phase 2: A is closed (absent from open issues) -> B and C unlock in parallel; D still waits.
	snap2 := pipeline.EvaluateSnapshot(nil, []github.IssueSummary{issueB, issueC, issueD}, nil, pipeline.ScanOptions{})
	if got := plannedIDs(snap2); !reflect.DeepEqual(got, []int{11, 12}) {
		t.Fatalf("phase 2 PlanDispatch = %v, want [11 12]", got)
	}
	tB2 := testFindTask(t, snap2, 11)
	if !tB2.IsDispatchable() || len(tB2.UnsatisfiedDeps) != 0 || !reflect.DeepEqual(tB2.DependsOn, []int{10}) {
		t.Fatalf("phase 2 B should be unlocked: %+v", tB2)
	}
	tD2 := testFindTask(t, snap2, 13)
	if tD2.SchedulerStatus != pipeline.SchedulerWaiting || !reflect.DeepEqual(tD2.UnsatisfiedDeps, []int{11, 12}) {
		t.Fatalf("phase 2 D should still wait on #11, #12: %+v", tD2)
	}

	// Phase 3: B is closed, C is still open -> D waits only on #12.
	snap3 := pipeline.EvaluateSnapshot(nil, []github.IssueSummary{issueC, issueD}, nil, pipeline.ScanOptions{})
	if got := plannedIDs(snap3); !reflect.DeepEqual(got, []int{12}) {
		t.Fatalf("phase 3 PlanDispatch = %v, want [12]", got)
	}
	tD3 := testFindTask(t, snap3, 13)
	if tD3.SchedulerStatus != pipeline.SchedulerWaiting || tD3.WaitReason != "waiting on depends_on: #12" || !reflect.DeepEqual(tD3.UnsatisfiedDeps, []int{12}) {
		t.Fatalf("phase 3 D should wait only on #12: %+v", tD3)
	}

	// Phase 4: B and C both closed -> D unlocks.
	snap4 := pipeline.EvaluateSnapshot(nil, []github.IssueSummary{issueD}, nil, pipeline.ScanOptions{})
	if got := plannedIDs(snap4); !reflect.DeepEqual(got, []int{13}) {
		t.Fatalf("phase 4 PlanDispatch = %v, want [13]", got)
	}
	tD4 := testFindTask(t, snap4, 13)
	if !tD4.IsDispatchable() || len(tD4.UnsatisfiedDeps) != 0 || !reflect.DeepEqual(tD4.DependsOn, []int{11, 12}) {
		t.Fatalf("phase 4 D should be unlocked: %+v", tD4)
	}

	// Unlabeled or exempt open issue still blocks dependent task via openIssueSet.
	unlabeledPrereq := makeIssueSummary(t, 5, "Manual tracking issue", "plain text", "OPEN", "bug")
	waitingOnUnlabeled := makeIssueSummary(t, 14, "Waits on unlabeled", testIssueContractBodyWithDeps("[5]", "source/e"), "OPEN", "state:ready", "stage:implement")
	snap5 := pipeline.EvaluateSnapshot(nil, []github.IssueSummary{unlabeledPrereq, waitingOnUnlabeled}, nil, pipeline.ScanOptions{})
	if testHasTask(snap5, 5) {
		t.Fatalf("unlabeled issue #5 must not be enrolled in snapshot tasks")
	}
	t14 := testFindTask(t, snap5, 14)
	if t14.SchedulerStatus != pipeline.SchedulerWaiting || t14.WaitReason != "waiting on depends_on: #5" || !reflect.DeepEqual(t14.UnsatisfiedDeps, []int{5}) {
		t.Fatalf("expected #14 waiting on open unlabeled #5, got %+v", t14)
	}
}

func TestPipelineDependsOn_Tier3ScopeNonStarvationAndTier1Retention(t *testing.T) {
	t.Run("waiting_dep_does_not_hold_tier3_lock", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 10, "Prereq", testIssueContractBodyWithDeps("", "source/prereq"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 11, "Dep-blocked earlier issue", testIssueContractBodyWithDeps("[10]", "source/shared"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 12, "Ready later overlapping issue", testIssueContractBodyWithDeps("", "source/shared/sub.go"), "OPEN", "state:ready", "stage:implement"),
		}

		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})

		t11 := testFindTask(t, snap, 11)
		if t11.SchedulerStatus != pipeline.SchedulerWaiting || t11.WaitReason != "waiting on depends_on: #10" || t11.ConflictWith != 0 {
			t.Fatalf("expected #11 waiting on depends_on #10 without scope conflict, got %+v", t11)
		}

		t12 := testFindTask(t, snap, 12)
		if !t12.IsDispatchable() || t12.ConflictWith != 0 || t12.WorkKind != pipeline.WorkImplementInitial {
			t.Fatalf("expected #12 NOT starved by dep-waiting #11, got %+v", t12)
		}

		batch := pipeline.PlanDispatch(snap.Tasks, nil, nil, 4, true)
		gotIDs := make([]int, len(batch))
		for i, tk := range batch {
			gotIDs[i] = tk.IssueNumber
		}
		if !reflect.DeepEqual(gotIDs, []int{10, 12}) {
			t.Fatalf("expected #10 and #12 dispatched in parallel, got %v", gotIDs)
		}
	})

	t.Run("direct_apply_scope_locks_skips_unsatisfied_deps", func(t *testing.T) {
		tasks := []pipeline.Task{
			{
				IssueNumber:     11,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/shared"},
				UnsatisfiedDeps: []int{10},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     12,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/shared/file.go"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
		}
		pipeline.ApplyScopeLocks(tasks, nil)
		if tasks[1].ConflictWith != 0 || tasks[1].SchedulerStatus != pipeline.SchedulerIdle {
			t.Fatalf("expected #12 unaffected by Tier 3 when #11 has UnsatisfiedDeps, got %+v", tasks[1])
		}
	})

	t.Run("open_pr_does_not_block_overlapping_candidate", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 10, "Prereq", testIssueContractBodyWithDeps("", "source/prereq"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 11, "Dep-blocked with open PR", testIssueContractBodyWithDeps("[10]", "source/shared"), "OPEN", "state:in-progress", "stage:verify"),
			makeIssueSummary(t, 12, "Ready overlapping issue", testIssueContractBodyWithDeps("", "source/shared/sub.go"), "OPEN", "state:ready", "stage:implement"),
		}
		prs := []github.PRSummary{
			{
				Number:      101,
				Title:       "PR for #11",
				Body:        testPRContractBody("11"),
				URL:         "https://github.com/org/repo/pull/101",
				State:       "OPEN",
				BaseRefName: "dev",
				HeadRefName: "feat/issue-11",
				HeadRefOID:  "aaaa1111",
			},
		}

		snap := pipeline.EvaluateSnapshot(nil, issues, prs, pipeline.ScanOptions{})

		t11 := testFindTask(t, snap, 11)
		if t11.OpenPRCount != 1 || t11.SchedulerStatus != pipeline.SchedulerWaiting || t11.WaitReason != "waiting on depends_on: #10" {
			t.Fatalf("expected #11 with OpenPRCount=1 waiting on #10, got %+v", t11)
		}

		t12 := testFindTask(t, snap, 12)
		if t12.SchedulerStatus != pipeline.SchedulerIdle || t12.ConflictWith != 0 || !t12.IsDispatchable() {
			t.Fatalf("expected #12 NOT blocked by overlapping open PR #11 (only depends_on gates ordering), got %+v", t12)
		}
	})
}

func TestPipelineDependsOn_ZeroExtraAPICallsAndStatusJSON(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	issuesJSON, _ := json.Marshal([]map[string]any{
		makeTestIssueJSON(10, "Prereq issue", testIssueContractBodyWithDeps("", "source/prereq"), "OPEN", "state:ready", "stage:implement"),
		makeTestIssueJSON(11, "Dependent issue", testIssueContractBodyWithDeps("[10]", "source/dep"), "OPEN", "state:ready", "stage:implement"),
	})

	var ghCalls [][]string
	var mu sync.Mutex
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" {
			mu.Lock()
			ghCalls = append(ghCalls, slices.Clone(args))
			mu.Unlock()
			if len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
				return string(issuesJSON), "", nil
			}
			if len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
				return "[]", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	textOut, _, err := runRootCLI([]string{"status"}, "")
	if err != nil {
		t.Fatalf("andon status failed: %v", err)
	}
	if !strings.Contains(textOut, "waiting on depends_on: #10") {
		t.Fatalf("expected status table to display depends_on wait reason, got:\n%s", textOut)
	}

	jsonOut, _, err := runRootCLI([]string{"status", "--json"}, "")
	if err != nil {
		t.Fatalf("andon status --json failed: %v", err)
	}
	if !strings.Contains(jsonOut, `"dependsOn"`) || !strings.Contains(jsonOut, `"unsatisfiedDeps"`) {
		t.Fatalf("expected status --json to include dependsOn and unsatisfiedDeps fields:\n%s", jsonOut)
	}

	var snap pipeline.Snapshot
	if err := json.Unmarshal([]byte(jsonOut), &snap); err != nil {
		t.Fatalf("failed decoding status JSON: %v\n%s", err, jsonOut)
	}
	t11 := testFindTask(t, &snap, 11)
	if !reflect.DeepEqual(t11.DependsOn, []int{10}) || !reflect.DeepEqual(t11.UnsatisfiedDeps, []int{10}) {
		t.Fatalf("unexpected depends_on fields in JSON snapshot: %+v", t11)
	}

	// 2 status invocations * (1 issue list + 1 pr list) = 4 gh calls total; zero per-task gh issue view calls.
	if len(ghCalls) != 4 {
		t.Fatalf("expected strictly 4 gh list calls across 2 scans (zero extra per-task API calls), got %d: %v", len(ghCalls), ghCalls)
	}
}

func TestPipelineDependsOn_MultiSCCAndDenseCycles(t *testing.T) {
	t.Run("multiple_disjoint_cycles_bridge_and_downstream", func(t *testing.T) {
		// SCC1: #1 <-> #2
		// Acyclic bridge: #3 -> #1 (waiting, NOT in cycle)
		// SCC2: #4 -> #5 -> #6 -> #4, plus #4 -> #3 (edge exiting SCC2 to SCC1/bridge)
		// Acyclic downstream: #7 -> #6 (waiting, NOT in cycle)
		issues := []github.IssueSummary{
			makeIssueSummary(t, 7, "Downstream 7", testIssueContractBodyWithDeps("[6]", "source/n7"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 6, "SCC2 6", testIssueContractBodyWithDeps("[4]", "source/n6"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 5, "SCC2 5", testIssueContractBodyWithDeps("[6]", "source/n5"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 4, "SCC2 4", testIssueContractBodyWithDeps("[3, 5]", "source/n4"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 3, "Bridge 3", testIssueContractBodyWithDeps("[1]", "source/n3"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 2, "SCC1 2", testIssueContractBodyWithDeps("[1]", "source/n2"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 1, "SCC1 1", testIssueContractBodyWithDeps("[2]", "source/n1"), "OPEN", "state:ready", "stage:implement"),
		}
		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})

		for _, num := range []int{1, 2, 4, 5, 6} {
			tk := testFindTask(t, snap, num)
			if tk.PendingAction != pipeline.PendingActionBlock || !strings.HasPrefix(tk.BlockReason, "dependency cycle detected:") {
				t.Fatalf("expected cyclic node #%d blocked with cycle path, got %+v", num, tk)
			}
		}
		for _, num := range []int{3, 7} {
			tk := testFindTask(t, snap, num)
			if tk.PendingAction != pipeline.PendingActionNone || tk.SchedulerStatus != pipeline.SchedulerWaiting {
				t.Fatalf("expected acyclic dependent #%d waiting (not blocked as cycle), got %+v", num, tk)
			}
		}
	})

	t.Run("hub_and_spokes_dense_scc_elementary_cycles", func(t *testing.T) {
		const nSpokes = 40
		allSpokes := make([]string, 0, nSpokes)
		issues := make([]github.IssueSummary, 0, nSpokes+1)
		for i := 2; i <= nSpokes+1; i++ {
			allSpokes = append(allSpokes, strings.TrimSpace(jsonInt(i)))
			issues = append(issues, makeIssueSummary(t, i, "Spoke", testIssueContractBodyWithDeps("[1]", "source/s"+jsonInt(i)), "OPEN", "state:ready", "stage:implement"))
		}
		issues = append(issues, makeIssueSummary(t, 1, "Hub", testIssueContractBodyWithDeps("["+strings.Join(allSpokes, ",")+"]", "source/hub"), "OPEN", "state:ready", "stage:implement"))

		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})
		for i := 1; i <= nSpokes+1; i++ {
			tk := testFindTask(t, snap, i)
			if tk.PendingAction != pipeline.PendingActionBlock || !strings.HasPrefix(tk.BlockReason, "dependency cycle detected: #") {
				t.Fatalf("expected hub/spoke node #%d flagged cycle, got %+v", i, tk)
			}
			// Verify cycle starts and ends with #<i_num> and has no duplicate intermediate nodes.
			rawPath := strings.TrimPrefix(tk.BlockReason, "dependency cycle detected: ")
			parts := strings.Split(rawPath, " -> ")
			wantEnd := "#" + jsonInt(i)
			if len(parts) < 3 || parts[0] != wantEnd || parts[len(parts)-1] != wantEnd {
				t.Fatalf("invalid cycle endpoints for #%d: %q", i, tk.BlockReason)
			}
			seen := make(map[string]bool, len(parts))
			for _, p := range parts[:len(parts)-1] {
				if seen[p] {
					t.Fatalf("non-elementary cycle for #%d: %q", i, tk.BlockReason)
				}
				seen[p] = true
			}
		}
	})
}
