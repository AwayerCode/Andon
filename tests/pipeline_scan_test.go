package tests

import (
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

func testIssueContractBody(scope ...string) string {
	quoted := make([]string, 0, len(scope))
	for _, s := range scope {
		quoted = append(quoted, `"`+s+`"`)
	}
	return "```yaml\nscope: [" + strings.Join(quoted, ", ") + "]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\n\nDetails"
}

func testPRContractBody(issueNum string) string {
	return "```yaml\nissue: \"#" + issueNum + "\"\ndeviations: none\nevidence: [make test]\n```\n\nPR body"
}

func makeTestIssueJSON(num int, title, body, state string, labels ...string) map[string]any {
	lbls := make([]map[string]string, 0, len(labels))
	for _, l := range labels {
		lbls = append(lbls, map[string]string{"name": l})
	}
	if state == "" {
		state = "OPEN"
	}
	return map[string]any{
		"number": num,
		"title":  title,
		"body":   body,
		"url":    "https://github.com/org/repo/issues/" + strings.TrimSpace(jsonInt(num)),
		"state":  state,
		"labels": lbls,
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func testFindTask(t *testing.T, snap *pipeline.Snapshot, issueNum int) pipeline.Task {
	t.Helper()
	for _, task := range snap.Tasks {
		if task.IssueNumber == issueNum {
			return task
		}
	}
	t.Fatalf("issue #%d not found in snapshot tasks: %+v", issueNum, snap.Tasks)
	return pipeline.Task{}
}

func testHasTask(snap *pipeline.Snapshot, issueNum int) bool {
	for _, task := range snap.Tasks {
		if task.IssueNumber == issueNum {
			return true
		}
	}
	return false
}

func TestPipelineModel_ZeroUIImports(t *testing.T) {
	forbidden := []string{
		"github.com/charmbracelet/bubbletea",
		"github.com/charmbracelet/lipgloss",
		"github.com/charmbracelet/x/ansi",
		"github.com/ebitengine/purego",
		"github.com/AwayerCode/Andon/source/ui",
	}

	pipelineDir := filepath.Join("..", "source", "pipeline")
	entries, err := os.ReadDir(pipelineDir)
	if err != nil {
		t.Fatalf("failed reading source/pipeline: %v", err)
	}
	fset := token.NewFileSet()
	goFiles := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		goFiles++
		f, err := parser.ParseFile(fset, filepath.Join(pipelineDir, e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("failed parsing %s: %v", e.Name(), err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if path == bad || strings.HasPrefix(path, bad+"/") {
					t.Fatalf("source/pipeline/%s imports forbidden UI/legacy package %q", e.Name(), path)
				}
			}
		}
	}
	if goFiles == 0 {
		t.Fatal("expected at least one .go file in source/pipeline")
	}

	// Verify full transitive dependency graph via `go list`.
	cmd := exec.Command("go", "list", "-f", `{{join .Deps "\n"}}`, "github.com/AwayerCode/Andon/source/pipeline")
	cmd.Dir = ".."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list deps failed: %v\n%s", err, string(out))
	}
	for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}
		for _, bad := range forbidden {
			if dep == bad || strings.HasPrefix(dep, bad+"/") {
				t.Fatalf("source/pipeline transitively depends on forbidden package %q", dep)
			}
		}
	}
}

func TestPipelineModel_DualLabelsAndBoardColumn(t *testing.T) {
	// Enum validity & metadata
	for _, ps := range []pipeline.PipelineState{pipeline.PipelineOff, pipeline.PipelinePause, pipeline.PipelineOn} {
		if !ps.Valid() || ps.Title() == "" {
			t.Fatalf("expected valid PipelineState %q", ps)
		}
	}
	if pipeline.PipelineState("bogus").Valid() {
		t.Fatal("bogus PipelineState should be invalid")
	}

	wantCols := []pipeline.StageID{pipeline.StageDesign, pipeline.StageImplement, pipeline.StageVerify, pipeline.StageDone}
	if !reflect.DeepEqual(pipeline.BoardColumns, wantCols) {
		t.Fatalf("BoardColumns = %v, want %v", pipeline.BoardColumns, wantCols)
	}

	for _, st := range []pipeline.TaskState{pipeline.StateReady, pipeline.StateInProgress, pipeline.StateBlocked, pipeline.StateError, pipeline.StateDone} {
		if !st.Valid() || st.Label() == "" || st.Title() == "" {
			t.Fatalf("expected valid TaskState %q", st)
		}
		parsed, ok := pipeline.ParseTaskState(st.Label())
		if !ok || parsed != st {
			t.Fatalf("ParseTaskState(%q) = (%q, %v), want (%q, true)", st.Label(), parsed, ok, st)
		}
	}
	for _, sg := range wantCols {
		if !sg.Valid() || sg.Label() == "" || sg.Title() == "" {
			t.Fatalf("expected valid Stage %q", sg)
		}
		parsed, ok := pipeline.ParseStage(sg.Label())
		if !ok || parsed != sg {
			t.Fatalf("ParseStage(%q) = (%q, %v), want (%q, true)", sg.Label(), parsed, ok, sg)
		}
		task := pipeline.Task{Stage: sg}
		if got := task.BoardColumn(); got != sg {
			t.Fatalf("BoardColumn() for stage %q = %q, want %q", sg, got, sg)
		}
	}

	// Malformed stage-less blocked tasks fall back to Design column.
	for _, malformed := range []pipeline.Task{
		{State: pipeline.StateBlocked, Stage: ""},
		{State: "", Stage: ""},
		{State: pipeline.StateBlocked, Stage: pipeline.StageID("invalid")},
	} {
		if got := malformed.BoardColumn(); got != pipeline.StageDesign {
			t.Fatalf("BoardColumn() for malformed task %+v = %q, want %q", malformed, got, pipeline.StageDesign)
		}
	}

	// Unlabeled issue -> not enrolled.
	if p := pipeline.ParseTaskLabels([]string{"bug", "area:cli"}); p.Enrolled || p.Valid() || p.Err != "" {
		t.Fatalf("unlabeled issue should not be enrolled: %+v", p)
	}

	// Valid dual-label parsing (case-insensitive + extra labels).
	if p := pipeline.ParseTaskLabels([]string{"State:In-Progress", "STAGE:VERIFY", "priority:p0"}); !p.Enrolled || !p.Valid() || p.State != pipeline.StateInProgress || p.Stage != pipeline.StageVerify {
		t.Fatalf("unexpected valid parse: %+v", p)
	}

	// Integrity error cases.
	errCases := []struct {
		name      string
		labels    []string
		wantSub   string
		wantStage pipeline.StageID
		wantCol   pipeline.StageID
	}{
		{"missing_state", []string{"stage:verify"}, "missing state:*", pipeline.StageVerify, pipeline.StageVerify},
		{"missing_stage", []string{"state:ready"}, "missing stage:*", "", pipeline.StageDesign},
		{"dup_state", []string{"state:ready", "state:in-progress", "stage:implement"}, "conflicting state:*", pipeline.StageImplement, pipeline.StageImplement},
		{"dup_stage", []string{"state:ready", "stage:design", "stage:implement"}, "conflicting stage:*", "", pipeline.StageDesign},
		{"malformed_stage", []string{"state:ready", "stage:bad_name"}, "unknown pipeline label", "", pipeline.StageDesign},
		{"conflicting_custom_stage", []string{"state:ready", "stage:implement", "stage:bogus"}, "conflicting stage:*", "", pipeline.StageDesign},
		{"done_state_non_done_stage", []string{"state:done", "stage:verify"}, "mismatched terminal", pipeline.StageVerify, pipeline.StageVerify},
		{"non_done_state_done_stage", []string{"state:in-progress", "stage:done"}, "mismatched terminal", pipeline.StageDone, pipeline.StageDone},
		{"blocked_state_done_stage", []string{"state:blocked", "stage:done"}, "mismatched terminal", pipeline.StageDone, pipeline.StageDone},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			p := pipeline.ParseTaskLabels(tc.labels)
			if !p.Enrolled || p.Valid() {
				t.Fatalf("expected enrolled invalid labels for %v, got %+v", tc.labels, p)
			}
			if !strings.Contains(p.Err, tc.wantSub) {
				t.Fatalf("Err = %q, want substring %q", p.Err, tc.wantSub)
			}
			if p.Stage != tc.wantStage {
				t.Fatalf("Stage = %q, want %q", p.Stage, tc.wantStage)
			}
			if gotCol := (pipeline.Task{State: p.State, Stage: p.Stage}).BoardColumn(); gotCol != tc.wantCol {
				t.Fatalf("BoardColumn() = %q, want %q", gotCol, tc.wantCol)
			}
		})
	}
}

func TestPipelineScan_UnlabeledExclusionAndLabelIntegrity(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)

	issuesJSON, _ := json.Marshal([]map[string]any{
		makeTestIssueJSON(1, "Unlabeled bug", "plain text", "OPEN", "bug", "priority:p1"),
		makeTestIssueJSON(2, "Exempt meta issue", "meta", "OPEN", "agent:meta", "state:ready", "stage:design"),
		makeTestIssueJSON(3, "Missing state", testIssueContractBody("source/a"), "OPEN", "stage:implement"),
		makeTestIssueJSON(4, "Missing stage", testIssueContractBody("source/b"), "OPEN", "state:ready"),
		makeTestIssueJSON(5, "Duplicate state", testIssueContractBody("source/c"), "OPEN", "state:ready", "state:in-progress", "stage:implement"),
		makeTestIssueJSON(6, "Duplicate stage", testIssueContractBody("source/d"), "OPEN", "state:ready", "stage:design", "stage:implement"),
		makeTestIssueJSON(7, "Terminal mismatch state:done", testIssueContractBody("source/e"), "OPEN", "state:done", "stage:verify"),
		makeTestIssueJSON(8, "Terminal mismatch stage:done", testIssueContractBody("source/f"), "OPEN", "state:in-progress", "stage:done"),
		makeTestIssueJSON(9, "Already blocked", testIssueContractBody("source/g"), "OPEN", "state:blocked", "stage:implement"),
	})

	var ghCalls [][]string
	var mu sync.Mutex
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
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
			return "", "", errors.New("unexpected gh write or command: " + strings.Join(args, " "))
		}
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restore()

	snap, err := pipeline.Scan(context.Background(), cfg, pipeline.ScanOptions{})
	if err != nil {
		t.Fatalf("pipeline.Scan failed: %v", err)
	}

	if testHasTask(snap, 1) {
		t.Fatal("unlabeled issue #1 must be excluded as out-of-pipeline")
	}
	if testHasTask(snap, 2) {
		t.Fatal("exempt issue #2 must be excluded")
	}
	if len(snap.Tasks) != 7 {
		t.Fatalf("expected 7 enrolled tasks, got %d: %+v", len(snap.Tasks), snap.Tasks)
	}

	// Issues 3..8 must all be flagged PendingActionBlock without rewriting labels.
	for _, tc := range []struct {
		num       int
		wantState pipeline.TaskState
		wantStage pipeline.StageID
		wantCol   pipeline.StageID
		wantSub   string
	}{
		{3, "", pipeline.StageImplement, pipeline.StageImplement, "missing state:*"},
		{4, pipeline.StateReady, "", pipeline.StageDesign, "missing stage:*"},
		{5, "", pipeline.StageImplement, pipeline.StageImplement, "conflicting state:*"},
		{6, pipeline.StateReady, "", pipeline.StageDesign, "conflicting stage:*"},
		{7, pipeline.StateDone, pipeline.StageVerify, pipeline.StageVerify, "mismatched terminal"},
		{8, pipeline.StateInProgress, pipeline.StageDone, pipeline.StageDone, "mismatched terminal"},
	} {
		task := testFindTask(t, snap, tc.num)
		if task.PendingAction != pipeline.PendingActionBlock {
			t.Fatalf("issue #%d PendingAction = %q, want %q", tc.num, task.PendingAction, pipeline.PendingActionBlock)
		}
		if task.State != tc.wantState || task.Stage != tc.wantStage {
			t.Fatalf("issue #%d (State, Stage) = (%q, %q), want (%q, %q)", tc.num, task.State, task.Stage, tc.wantState, tc.wantStage)
		}
		if task.BoardColumn() != tc.wantCol {
			t.Fatalf("issue #%d BoardColumn() = %q, want %q", tc.num, task.BoardColumn(), tc.wantCol)
		}
		if !strings.Contains(task.BlockReason, tc.wantSub) {
			t.Fatalf("issue #%d BlockReason = %q, want substring %q", tc.num, task.BlockReason, tc.wantSub)
		}
		if task.IsDispatchable() {
			t.Fatalf("issue #%d must not be dispatchable", tc.num)
		}
	}

	// Issue 9 is already cleanly state:blocked + stage:implement -> no pending label mutation needed.
	t9 := testFindTask(t, snap, 9)
	if t9.State != pipeline.StateBlocked || t9.Stage != pipeline.StageImplement {
		t.Fatalf("issue #9 unexpected state/stage: %+v", t9)
	}
	if t9.PendingAction != pipeline.PendingActionNone || t9.IsDispatchable() {
		t.Fatalf("issue #9 already blocked should not emit pending action or be dispatchable: %+v", t9)
	}

	// Strictly zero GitHub write calls: only issue list and pr list.
	if len(ghCalls) != 2 {
		t.Fatalf("expected exactly 2 read-only gh calls, got %d: %v", len(ghCalls), ghCalls)
	}
}

func TestPipelineScan_ConsistencyGatesAllStages(t *testing.T) {
	_, cfg := setupTestRepo(t)
	autoCloseTrue := true
	autoCloseFalse := false

	cases := []struct {
		name          string
		issue         github.IssueSummary
		prs           []github.PRSummary
		autoClose     *bool
		wantStage     pipeline.StageID
		wantWork      pipeline.WorkKind
		wantSched     pipeline.SchedulerStatus
		wantPending   pipeline.PendingAction
		wantBlockPart  string
		wantWaitPart   string
		wantDetailPart string
	}{
		// stage:design
		{
			name:        "design_valid_no_contract_no_pr",
			issue:       makeIssueSummary(t, 101, "Design valid", "Rough idea without contract", "OPEN", "state:ready", "stage:design"),
			wantStage:   pipeline.StageDesign,
			wantWork:    pipeline.WorkDesign,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:          "design_drift_valid_contract_already_present",
			issue:         makeIssueSummary(t, 102, "Design drift valid contract", testIssueContractBody("source/d1"), "OPEN", "state:ready", "stage:design"),
			wantStage:     pipeline.StageDesign,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "already has a valid YAML contract",
		},
		{
			name:          "design_drift_open_pr_present",
			issue:         makeIssueSummary(t, 103, "Design drift open PR", "Rough idea", "OPEN", "state:in-progress", "stage:design"),
			prs:           []github.PRSummary{{Number: 1003, Body: testPRContractBody("103"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa103"}},
			wantStage:     pipeline.StageDesign,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "open PR(s)",
		},

		// stage:implement
		{
			name:        "implement_initial_valid",
			issue:       makeIssueSummary(t, 201, "Impl initial valid", testIssueContractBody("source/i1"), "OPEN", "state:ready", "stage:implement"),
			wantStage:   pipeline.StageImplement,
			wantWork:    pipeline.WorkImplementInitial,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:          "implement_drift_missing_issue_contract",
			issue:         makeIssueSummary(t, 202, "Impl drift no contract", "No YAML contract", "OPEN", "state:ready", "stage:implement"),
			wantStage:     pipeline.StageImplement,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "stage:implement inconsistent",
		},
		{
			name:  "implement_drift_multiple_open_prs",
			issue: makeIssueSummary(t, 203, "Impl drift 2 PRs", testIssueContractBody("source/i3"), "OPEN", "state:in-progress", "stage:implement"),
			prs: []github.PRSummary{
				{Number: 1203, Body: testPRContractBody("203"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa203a"},
				{Number: 2203, Body: testPRContractBody("203"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa203b"},
			},
			wantStage:     pipeline.StageImplement,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "2 open PRs",
		},
		{
			name:         "implement_draft_pr_waits",
			issue:        makeIssueSummary(t, 204, "Impl draft PR waits", testIssueContractBody("source/i4"), "OPEN", "state:in-progress", "stage:implement"),
			prs:          []github.PRSummary{{Number: 1204, Body: testPRContractBody("204"), State: "OPEN", IsDraft: true, BaseRefName: "dev", HeadRefOID: "aaa204"}},
			wantStage:    pipeline.StageImplement,
			wantWork:     pipeline.WorkNone,
			wantSched:    pipeline.SchedulerWaiting,
			wantPending:  pipeline.PendingActionNone,
			wantWaitPart: "is Draft",
		},
		{
			name:        "implement_rework_merge_conflict",
			issue:       makeIssueSummary(t, 205, "Impl rework merge conflict", testIssueContractBody("source/i5"), "OPEN", "state:in-progress", "stage:implement"),
			prs:         []github.PRSummary{{Number: 1205, Body: testPRContractBody("205"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa205", Mergeable: "CONFLICTING"}},
			wantStage:   pipeline.StageImplement,
			wantWork:    pipeline.WorkImplementRework,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:  "implement_rework_failing_ci",
			issue: makeIssueSummary(t, 206, "Impl rework failing CI", testIssueContractBody("source/i6"), "OPEN", "state:in-progress", "stage:implement"),
			prs: []github.PRSummary{{
				Number: 1206, Body: testPRContractBody("206"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa206",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}},
			}},
			wantStage:   pipeline.StageImplement,
			wantWork:    pipeline.WorkImplementRework,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:  "implement_rework_head_request_changes_within_max_rounds",
			issue: makeIssueSummary(t, 207, "Impl rework REQUEST_CHANGES", testIssueContractBody("source/i7"), "OPEN", "state:in-progress", "stage:implement"),
			prs: []github.PRSummary{{
				Number: 1207, Body: testPRContractBody("207"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa207",
				Reviews: []github.ReviewRecord{
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "old207"}},
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-02T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa207"}},
				},
			}},
			wantStage:   pipeline.StageImplement,
			wantWork:    pipeline.WorkImplementRework,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:  "implement_rework_at_max_rounds_blocks",
			issue: makeIssueSummary(t, 208, "Impl rework maxRounds reached", testIssueContractBody("source/i8"), "OPEN", "state:in-progress", "stage:implement"),
			prs: []github.PRSummary{{
				Number: 1208, Body: testPRContractBody("208"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa208",
				Reviews: []github.ReviewRecord{
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "c1"}},
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-02T00:00:00Z", Commit: &github.ReviewCommit{OID: "c2"}},
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-03T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa208"}},
				},
			}},
			wantStage:     pipeline.StageImplement,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "reached max review rounds (3/3)",
		},
		{
			name:  "implement_drift_invalid_pr_contract",
			issue: makeIssueSummary(t, 209, "Impl drift PR invalid contract", testIssueContractBody("source/i9"), "OPEN", "state:in-progress", "stage:implement"),
			prs: []github.PRSummary{{
				Number: 1209, Body: "```yaml\nissue: \"#209\"\n```\nmissing keys", State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa209",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "test", Status: "COMPLETED", Conclusion: "FAILURE"}},
			}},
			wantStage:     pipeline.StageImplement,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "PR #1209 contract invalid",
		},
		{
			name:  "implement_drift_pr_requires_no_work",
			issue: makeIssueSummary(t, 210, "Impl drift PR needs no work", testIssueContractBody("source/i10"), "OPEN", "state:in-progress", "stage:implement"),
			prs: []github.PRSummary{{
				Number: 1210, Body: testPRContractBody("210"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa210",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			}},
			wantStage:     pipeline.StageImplement,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "does not require implementation work",
		},

		// stage:verify
		{
			name:          "verify_drift_no_open_pr",
			issue:         makeIssueSummary(t, 301, "Verify drift 0 PRs", testIssueContractBody("source/v1"), "OPEN", "state:in-progress", "stage:verify"),
			wantStage:     pipeline.StageVerify,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "no open linked PR",
		},
		{
			name:  "verify_drift_multiple_open_prs",
			issue: makeIssueSummary(t, 302, "Verify drift 2 PRs", testIssueContractBody("source/v2"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{
				{Number: 1302, Body: testPRContractBody("302"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa302a"},
				{Number: 2302, Body: testPRContractBody("302"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa302b"},
			},
			wantStage:     pipeline.StageVerify,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "2 open PRs",
		},
		{
			name:          "verify_drift_invalid_issue_contract",
			issue:         makeIssueSummary(t, 303, "Verify drift invalid issue contract", "No contract", "OPEN", "state:in-progress", "stage:verify"),
			prs:           []github.PRSummary{{Number: 1303, Body: testPRContractBody("303"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa303"}},
			wantStage:     pipeline.StageVerify,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "stage:verify inconsistent",
		},
		{
			name:          "verify_drift_invalid_pr_contract",
			issue:         makeIssueSummary(t, 304, "Verify drift invalid PR contract", testIssueContractBody("source/v4"), "OPEN", "state:in-progress", "stage:verify"),
			prs:           []github.PRSummary{{Number: 1304, Body: "```yaml\nissue: \"#304\"\n```\nincomplete", State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa304"}},
			wantStage:     pipeline.StageVerify,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "PR #1304 contract invalid",
		},
		{
			name:          "verify_drift_draft_pr",
			issue:         makeIssueSummary(t, 305, "Verify drift Draft PR", testIssueContractBody("source/v5"), "OPEN", "state:in-progress", "stage:verify"),
			prs:           []github.PRSummary{{Number: 1305, Body: testPRContractBody("305"), State: "OPEN", IsDraft: true, BaseRefName: "dev", HeadRefOID: "aaa305"}},
			wantStage:     pipeline.StageVerify,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "PR #1305 is Draft",
		},
		{
			name:  "verify_unreviewed_ci_pending_dispatches_review",
			issue: makeIssueSummary(t, 306, "Verify unreviewed CI pending dispatches review", testIssueContractBody("source/v6"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1306, Body: testPRContractBody("306"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa306",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "IN_PROGRESS"}},
			}},
			wantStage:      pipeline.StageVerify,
			wantWork:       pipeline.WorkVerifyReview,
			wantSched:      pipeline.SchedulerIdle,
			wantPending:    pipeline.PendingActionNone,
			wantDetailPart: "CI pending",
		},
		{
			name:  "verify_rereview_ci_pending_dispatches_review",
			issue: makeIssueSummary(t, 316, "Verify incremental re-review CI pending dispatches review", testIssueContractBody("source/v16"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1316, Body: testPRContractBody("316"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "new316",
				Reviews:           []github.ReviewRecord{{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "old316"}}},
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "IN_PROGRESS"}},
			}},
			wantStage:      pipeline.StageVerify,
			wantWork:       pipeline.WorkVerifyReview,
			wantSched:      pipeline.SchedulerIdle,
			wantPending:    pipeline.PendingActionNone,
			wantDetailPart: "round 2, CI pending",
		},
		{
			name:  "verify_approved_ci_pending_waits",
			issue: makeIssueSummary(t, 317, "Verify approved CI pending waits", testIssueContractBody("source/v17"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1317, Body: testPRContractBody("317"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa317",
				ReviewDecision:    "APPROVED",
				Reviews:           []github.ReviewRecord{{State: "APPROVED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa317"}}},
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "IN_PROGRESS"}},
			}},
			wantStage:    pipeline.StageVerify,
			wantWork:     pipeline.WorkNone,
			wantSched:    pipeline.SchedulerWaiting,
			wantPending:  pipeline.PendingActionNone,
			wantWaitPart: "pending CI check",
		},
		{
			name:  "verify_ready_review",
			issue: makeIssueSummary(t, 307, "Verify ready review", testIssueContractBody("source/v7"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1307, Body: testPRContractBody("307"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa307",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			}},
			wantStage:   pipeline.StageVerify,
			wantWork:    pipeline.WorkVerifyReview,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:  "verify_stale_request_changes_new_head_ready_rereview",
			issue: makeIssueSummary(t, 308, "Verify incremental re-review after fix", testIssueContractBody("source/v8"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1308, Body: testPRContractBody("308"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "new308",
				Reviews:           []github.ReviewRecord{{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "old308"}}},
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			}},
			wantStage:   pipeline.StageVerify,
			wantWork:    pipeline.WorkVerifyReview,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:      "verify_approved_green_autoclose_enabled",
			issue:     makeIssueSummary(t, 309, "Verify ready closeout", testIssueContractBody("source/v9"), "OPEN", "state:in-progress", "stage:verify"),
			autoClose: &autoCloseTrue,
			prs: []github.PRSummary{{
				Number: 1309, Body: testPRContractBody("309"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa309",
				ReviewDecision:    "APPROVED",
				Reviews:           []github.ReviewRecord{{State: "APPROVED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa309"}}},
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			}},
			wantStage:   pipeline.StageVerify,
			wantWork:    pipeline.WorkVerifyCloseout,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
		{
			name:      "verify_approved_green_autoclose_disabled_waits",
			issue:     makeIssueSummary(t, 309, "Verify closeout disabled waits", testIssueContractBody("source/v9"), "OPEN", "state:in-progress", "stage:verify"),
			autoClose: &autoCloseFalse,
			prs: []github.PRSummary{{
				Number: 1309, Body: testPRContractBody("309"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa309",
				ReviewDecision:    "APPROVED",
				Reviews:           []github.ReviewRecord{{State: "APPROVED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa309"}}},
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			}},
			wantStage:    pipeline.StageVerify,
			wantWork:     pipeline.WorkVerifyCloseout,
			wantSched:    pipeline.SchedulerWaiting,
			wantPending:  pipeline.PendingActionNone,
			wantWaitPart: "auto-close disabled",
		},
		{
			name:  "verify_ci_failure_routes_to_implement",
			issue: makeIssueSummary(t, 310, "Verify CI failure routes back", testIssueContractBody("source/v10"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1310, Body: testPRContractBody("310"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa310",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "FAILURE"}},
			}},
			wantStage:   pipeline.StageVerify,
			wantWork:    pipeline.WorkNone,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionRouteToImplement,
		},
		{
			name:        "verify_merge_conflict_routes_to_implement",
			issue:       makeIssueSummary(t, 311, "Verify merge conflict routes back", testIssueContractBody("source/v11"), "OPEN", "state:in-progress", "stage:verify"),
			prs:         []github.PRSummary{{Number: 1311, Body: testPRContractBody("311"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa311", MergeStateStatus: "DIRTY"}},
			wantStage:   pipeline.StageVerify,
			wantWork:    pipeline.WorkNone,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionRouteToImplement,
		},
		{
			name:  "verify_head_request_changes_routes_to_implement",
			issue: makeIssueSummary(t, 312, "Verify HEAD REQUEST_CHANGES routes back", testIssueContractBody("source/v12"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1312, Body: testPRContractBody("312"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa312",
				Reviews: []github.ReviewRecord{{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa312"}}},
			}},
			wantStage:   pipeline.StageVerify,
			wantWork:    pipeline.WorkNone,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionRouteToImplement,
		},
		{
			name:  "verify_head_request_changes_at_max_rounds_blocks",
			issue: makeIssueSummary(t, 313, "Verify HEAD REQUEST_CHANGES at maxRounds blocks", testIssueContractBody("source/v13"), "OPEN", "state:in-progress", "stage:verify"),
			prs: []github.PRSummary{{
				Number: 1313, Body: testPRContractBody("313"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa313",
				Reviews: []github.ReviewRecord{
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "v1"}},
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-02T00:00:00Z", Commit: &github.ReviewCommit{OID: "v2"}},
					{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-03T00:00:00Z", Commit: &github.ReviewCommit{OID: "aaa313"}},
				},
			}},
			wantStage:     pipeline.StageVerify,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "reached max review rounds (3/3)",
		},

		// stage:done
		{
			name:          "done_drift_open_issue_blocks",
			issue:         makeIssueSummary(t, 401, "Done drift still open", testIssueContractBody("source/dn1"), "OPEN", "state:done", "stage:done"),
			wantStage:     pipeline.StageDone,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "still open",
		},
		{
			name:          "done_drift_closed_issue_with_open_pr_blocks",
			issue:         makeIssueSummary(t, 402, "Done drift closed but open PR", testIssueContractBody("source/dn2"), "CLOSED", "state:done", "stage:done"),
			prs:           []github.PRSummary{{Number: 1402, Body: testPRContractBody("402"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa402"}},
			wantStage:     pipeline.StageDone,
			wantWork:      pipeline.WorkNone,
			wantSched:     pipeline.SchedulerIdle,
			wantPending:   pipeline.PendingActionBlock,
			wantBlockPart: "still has 1 open PR",
		},
		{
			name:        "done_valid_closed_issue_no_pr",
			issue:       makeIssueSummary(t, 403, "Done valid closed no PR", testIssueContractBody("source/dn3"), "CLOSED", "state:done", "stage:done"),
			wantStage:   pipeline.StageDone,
			wantWork:    pipeline.WorkNone,
			wantSched:   pipeline.SchedulerIdle,
			wantPending: pipeline.PendingActionNone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ac := tc.autoClose
			if ac == nil {
				ac = &autoCloseTrue
			}
			snap := pipeline.EvaluateSnapshot(cfg, []github.IssueSummary{tc.issue}, tc.prs, pipeline.ScanOptions{
				MaxRounds: 3,
				AutoClose: ac,
			})
			task := testFindTask(t, snap, tc.issue.Number)
			if task.Stage != tc.wantStage {
				t.Errorf("Stage = %q, want %q (never auto-rewrite)", task.Stage, tc.wantStage)
			}
			if task.WorkKind != tc.wantWork {
				t.Errorf("WorkKind = %q, want %q (detail=%q)", task.WorkKind, tc.wantWork, task.Detail)
			}
			if task.SchedulerStatus != tc.wantSched {
				t.Errorf("SchedulerStatus = %q, want %q (detail=%q)", task.SchedulerStatus, tc.wantSched, task.Detail)
			}
			if task.PendingAction != tc.wantPending {
				t.Errorf("PendingAction = %q, want %q (detail=%q)", task.PendingAction, tc.wantPending, task.Detail)
			}
			if tc.wantBlockPart != "" && !strings.Contains(task.BlockReason, tc.wantBlockPart) {
				t.Errorf("BlockReason = %q, want substring %q", task.BlockReason, tc.wantBlockPart)
			}
			if tc.wantWaitPart != "" && !strings.Contains(task.WaitReason, tc.wantWaitPart) {
				t.Errorf("WaitReason = %q, want substring %q", task.WaitReason, tc.wantWaitPart)
			}
			if tc.wantDetailPart != "" && !strings.Contains(task.Detail, tc.wantDetailPart) {
				t.Errorf("Detail = %q, want substring %q", task.Detail, tc.wantDetailPart)
			}
		})
	}
}

func TestPipelineScan_ThreeTierScopeLocks(t *testing.T) {
	_, cfg := setupTestRepo(t)

	// Scope normalization & conflict edge cases
	if got := pipeline.NormalizeScopePath(`./source\pipeline/**`); got != "source/pipeline" {
		t.Fatalf("NormalizeScopePath = %q, want source/pipeline", got)
	}
	if got := pipeline.NormalizeScopePath("**"); got != "." {
		t.Fatalf("NormalizeScopePath(**) = %q, want .", got)
	}
	if !pipeline.ScopesConflict(nil, []string{"source/a"}) {
		t.Fatal("empty scope must conservatively conflict")
	}
	if !pipeline.ScopesConflict([]string{"source/a"}, []string{"source/a/sub.go"}) {
		t.Fatal("parent/child scopes must conflict")
	}
	if pipeline.ScopesConflict([]string{"source/a"}, []string{"source/ab"}) {
		t.Fatal("sibling prefix source/a vs source/ab must not conflict")
	}

	t.Run("open_pr_in_verify_or_blocked_does_not_block_implement", func(t *testing.T) {
		issues := []github.IssueSummary{
			// Blocked issue WITH an open PR must NOT stall overlapping implement candidates
			makeIssueSummary(t, 10, "Blocked with open PR", testIssueContractBody("source/alpha"), "OPEN", "state:blocked", "stage:implement"),
			// Active verify PR must NOT stall overlapping implement candidates
			makeIssueSummary(t, 11, "Verify open PR", testIssueContractBody("source/beta"), "OPEN", "state:in-progress", "stage:verify"),
			// Candidates overlapping #10 and #11 stay dispatchable in isolated worktrees
			makeIssueSummary(t, 12, "Impl overlaps blocked PR", testIssueContractBody("source/alpha/file.go"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 13, "Impl overlaps verify PR", testIssueContractBody("source/beta/sub"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 14, "Impl disjoint", testIssueContractBody("source/gamma"), "OPEN", "state:ready", "stage:implement"),
		}
		prs := []github.PRSummary{
			{Number: 110, Body: testPRContractBody("10"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "h10"},
			{Number: 111, Body: testPRContractBody("11"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "h11",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}}},
		}

		snap := pipeline.EvaluateSnapshot(cfg, issues, prs, pipeline.ScanOptions{})

		t12 := testFindTask(t, snap, 12)
		if t12.SchedulerStatus != pipeline.SchedulerIdle || t12.ConflictWith != 0 || !t12.IsDispatchable() {
			t.Fatalf("#12 should remain dispatchable even when blocked PR #10 overlaps scope, got %+v", t12)
		}
		t13 := testFindTask(t, snap, 13)
		if t13.SchedulerStatus != pipeline.SchedulerIdle || t13.ConflictWith != 0 || !t13.IsDispatchable() {
			t.Fatalf("#13 should remain dispatchable even when verify PR #11 overlaps scope, got %+v", t13)
		}
		t14 := testFindTask(t, snap, 14)
		if t14.SchedulerStatus != pipeline.SchedulerIdle || t14.ConflictWith != 0 || !t14.IsDispatchable() {
			t.Fatalf("#14 should be dispatchable with disjoint scope, got %+v", t14)
		}
	})

	t.Run("running_implement_does_not_block_overlapping_isolated_worktrees", func(t *testing.T) {
		issues := []github.IssueSummary{
			// #20 is currently running in stage:implement (passed via ScanOptions.Running)
			makeIssueSummary(t, 20, "Running impl", testIssueContractBody("source/shared"), "OPEN", "state:in-progress", "stage:implement"),
			// #15 and #21 overlap #20's scope -> still dispatchable in isolated worktrees
			makeIssueSummary(t, 15, "Earlier initial overlaps running", testIssueContractBody("source/shared/config.go"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 21, "Rework overlaps running", testIssueContractBody("source/shared/exec.go"), "OPEN", "state:in-progress", "stage:implement"),
			makeIssueSummary(t, 22, "Running verify", testIssueContractBody("source/verify_only"), "OPEN", "state:in-progress", "stage:verify"),
			makeIssueSummary(t, 23, "Rework overlaps running verify", testIssueContractBody("source/verify_only/a.go"), "OPEN", "state:in-progress", "stage:implement"),
		}
		prs := []github.PRSummary{
			{Number: 121, Body: testPRContractBody("21"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "h21",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "FAILURE"}}},
			{Number: 122, Body: testPRContractBody("22"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "h22",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "SUCCESS"}}},
			{Number: 123, Body: testPRContractBody("23"), State: "OPEN", BaseRefName: "dev", HeadRefOID: "h23",
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "ci", Status: "COMPLETED", Conclusion: "FAILURE"}}},
		}

		snap := pipeline.EvaluateSnapshot(cfg, issues, prs, pipeline.ScanOptions{
			Running: []pipeline.RunningTask{
				{IssueNumber: 20, Stage: pipeline.StageImplement},
				{IssueNumber: 22, Stage: pipeline.StageVerify, Scope: []string{"source/verify_only"}},
			},
		})

		t20 := testFindTask(t, snap, 20)
		if t20.SchedulerStatus != pipeline.SchedulerRunning || t20.ConflictWith != 0 {
			t.Fatalf("#20 should be SchedulerRunning without self-conflict, got %+v", t20)
		}
		t15 := testFindTask(t, snap, 15)
		if t15.SchedulerStatus != pipeline.SchedulerIdle || t15.ConflictWith != 0 || !t15.IsDispatchable() {
			t.Fatalf("#15 should be dispatchable without pessimistic scope lock, got %+v", t15)
		}
		t21 := testFindTask(t, snap, 21)
		if t21.SchedulerStatus != pipeline.SchedulerIdle || t21.ConflictWith != 0 || !t21.IsDispatchable() {
			t.Fatalf("#21 rework should be dispatchable without pessimistic scope lock, got %+v", t21)
		}
		t22 := testFindTask(t, snap, 22)
		if t22.SchedulerStatus != pipeline.SchedulerRunning {
			t.Fatalf("#22 verify should be SchedulerRunning, got %+v", t22)
		}
		t23 := testFindTask(t, snap, 23)
		if t23.SchedulerStatus != pipeline.SchedulerIdle || t23.ConflictWith != 0 || !t23.IsDispatchable() {
			t.Fatalf("#23 rework should be dispatchable, got %+v", t23)
		}
	})

	t.Run("overlapping_pending_candidates_dispatch_in_parallel", func(t *testing.T) {
		issues := []github.IssueSummary{
			makeIssueSummary(t, 32, "Later candidate", testIssueContractBody("source/mod/b.go"), "OPEN", "state:ready", "stage:implement"),
			makeIssueSummary(t, 30, "Blocked earliest no PR", testIssueContractBody("source/mod"), "OPEN", "state:blocked", "stage:implement"),
			makeIssueSummary(t, 31, "First non-blocked candidate", testIssueContractBody("source/mod/a.go", "source/mod"), "OPEN", "state:ready", "stage:implement"),
		}

		snap := pipeline.EvaluateSnapshot(cfg, issues, nil, pipeline.ScanOptions{})

		t31 := testFindTask(t, snap, 31)
		if t31.SchedulerStatus != pipeline.SchedulerIdle || t31.ConflictWith != 0 || !t31.IsDispatchable() {
			t.Fatalf("#31 should be dispatchable, got %+v", t31)
		}
		t32 := testFindTask(t, snap, 32)
		if t32.SchedulerStatus != pipeline.SchedulerIdle || t32.ConflictWith != 0 || !t32.IsDispatchable() {
			t.Fatalf("#32 should also be dispatchable without pessimistic scope lock, got %+v", t32)
		}
	})
}

func TestPipelineScan_PullPriorityAndZeroGitHubWrites(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)

	// Scrambled issue numbers: Design (#1) has the lowest number, Verify(closeout) (#5) has the highest,
	// proving pull-based priority overrides IssueNumber ordering.
	issuesJSON, _ := json.Marshal([]map[string]any{
		makeTestIssueJSON(1, "Design task", "Needs spec", "OPEN", "state:ready", "stage:design"),
		makeTestIssueJSON(2, "Implement initial", testIssueContractBody("source/p2"), "OPEN", "state:ready", "stage:implement"),
		makeTestIssueJSON(3, "Implement rework", testIssueContractBody("source/p3"), "OPEN", "state:in-progress", "stage:implement"),
		makeTestIssueJSON(4, "Verify review", testIssueContractBody("source/p4"), "OPEN", "state:in-progress", "stage:verify"),
		makeTestIssueJSON(5, "Verify closeout", testIssueContractBody("source/p5"), "OPEN", "state:in-progress", "stage:verify"),
		makeTestIssueJSON(6, "Verify route to implement", testIssueContractBody("source/p6"), "OPEN", "state:in-progress", "stage:verify"),
		makeTestIssueJSON(7, "Verify waiting CI", testIssueContractBody("source/p7"), "OPEN", "state:in-progress", "stage:verify"),
		makeTestIssueJSON(8, "Blocked task", testIssueContractBody("source/p8"), "OPEN", "state:blocked", "stage:implement"),
	})
	prsJSON, _ := json.Marshal([]map[string]any{
		{
			"number": 300, "title": "PR 300", "body": testPRContractBody("3"), "url": "https://gh/p/300", "state": "OPEN",
			"baseRefName": "dev", "headRefName": "feat/issue-3", "headRefOid": "oid3",
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "FAILURE"}},
		},
		{
			"number": 400, "title": "PR 400", "body": testPRContractBody("4"), "url": "https://gh/p/400", "state": "OPEN",
			"baseRefName": "dev", "headRefName": "feat/issue-4", "headRefOid": "oid4",
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 500, "title": "PR 500", "body": testPRContractBody("5"), "url": "https://gh/p/500", "state": "OPEN",
			"baseRefName": "dev", "headRefName": "feat/issue-5", "headRefOid": "oid5",
			"reviewDecision":    "APPROVED",
			"reviews":           []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "oid5"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 600, "title": "PR 600", "body": testPRContractBody("6"), "url": "https://gh/p/600", "state": "OPEN",
			"baseRefName": "dev", "headRefName": "feat/issue-6", "headRefOid": "oid6",
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "FAILURE"}},
		},
		{
			"number": 700, "title": "PR 700", "body": testPRContractBody("7"), "url": "https://gh/p/700", "state": "OPEN",
			"baseRefName": "dev", "headRefName": "feat/issue-7", "headRefOid": "oid7",
			"reviewDecision":    "APPROVED",
			"reviews":           []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "oid7"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "IN_PROGRESS"}},
		},
	})

	var commands []string
	var mu sync.Mutex
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		mu.Lock()
		commands = append(commands, name+" "+strings.Join(args, " "))
		mu.Unlock()
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			return string(issuesJSON), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return string(prsJSON), "", nil
		}
		return "", "", errors.New("unexpected write or unknown command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	snap, err := pipeline.Scan(context.Background(), cfg, pipeline.ScanOptions{})
	if err != nil {
		t.Fatalf("pipeline.Scan failed: %v", err)
	}

	gotOrder := make([]int, 0, len(snap.Tasks))
	for _, task := range snap.Tasks {
		gotOrder = append(gotOrder, task.IssueNumber)
	}
	// Verify(closeout) #5 > Verify(review) #4 > Implement(rework) #3 > Implement(initial) #2 > Design #1 > RouteToImplement #6 > Waiting #7 > Blocked #8
	wantOrder := []int{5, 4, 3, 2, 1, 6, 7, 8}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("pull-based task order = %v, want %v", gotOrder, wantOrder)
	}

	// Strictly zero GitHub write mutations.
	for _, c := range commands {
		if strings.HasPrefix(c, "gh ") && !strings.HasPrefix(c, "gh issue list ") && !strings.HasPrefix(c, "gh pr list ") {
			t.Fatalf("forbidden non-read-only gh command executed during Scan: %q", c)
		}
	}
	if len(commands) != 2 {
		t.Fatalf("expected exactly 2 read-only gh list calls, got %d: %v", len(commands), commands)
	}
}

func makeIssueSummary(t *testing.T, num int, title, body, state string, labels ...string) github.IssueSummary {
	t.Helper()
	raw, err := json.Marshal(makeTestIssueJSON(num, title, body, state, labels...))
	if err != nil {
		t.Fatalf("marshal issue #%d: %v", num, err)
	}
	var iss github.IssueSummary
	if err := json.Unmarshal(raw, &iss); err != nil {
		t.Fatalf("unmarshal issue #%d: %v", num, err)
	}
	return iss
}

func TestPipelineScan_ScopeTrieTieBreakingAndWildcards(t *testing.T) {
	t.Run("tier1_self_exclusion_falls_back_to_second_smallest_owner", func(t *testing.T) {
		// Issue #5 and #10 both own OpenPRCount=1 overlapping source/core.
		// #5 is also a candidate? No, OpenPRCount=1 with WorkImplementRework only checks Tier 2.
		// Instead test Tier 2 self-exclusion when #5 is running AND has OpenPRCount=0 candidate (or #5 and #10 both running):
		// Here #5 (smallest in Tier 2) and #10 (second smallest in Tier 2) both own overlapping scopes;
		// #5 must NOT self-conflict with #5, and MUST conflict with #10!
		tasks := []pipeline.Task{
			{
				IssueNumber:     5,
				State:           pipeline.StateInProgress,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/core/a.go"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     12,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"./source\\core/**"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
		}
		running := []pipeline.RunningTask{
			{IssueNumber: 10, Stage: pipeline.StageImplement, Scope: []string{"source/core"}},
			{IssueNumber: 5, Stage: pipeline.StageImplement, Scope: []string{"source/core/a.go"}},
		}
		pipeline.ApplyScopeLocks(tasks, running)
		if tasks[0].ConflictWith != 10 || tasks[0].SchedulerStatus != pipeline.SchedulerWaiting {
			t.Fatalf("expected #5 to skip self and conflict with #10, got %+v", tasks[0])
		}
		if tasks[1].ConflictWith != 5 || tasks[1].SchedulerStatus != pipeline.SchedulerWaiting {
			t.Fatalf("expected #12 to conflict with smallest owner #5, got %+v", tasks[1])
		}
	})

	t.Run("wildcard_and_unnormalized_paths_deterministic_min_owner", func(t *testing.T) {
		tasks := []pipeline.Task{
			{
				IssueNumber:     20,
				OpenPRCount:     1,
				State:           pipeline.StateBlocked,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"**"}, // wildcard conflicts with all
				WorkKind:        pipeline.WorkNone,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     15,
				OpenPRCount:     1,
				State:           pipeline.StateInProgress,
				Stage:           pipeline.StageVerify,
				Scope:           []string{"./docs/..."},
				WorkKind:        pipeline.WorkVerifyReview,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     30,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"docs/guide.md"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     31,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/other"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     32,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           nil, // empty wildcard conflicts with smallest Tier 1 owner (#15)
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
		}
		pipeline.ApplyScopeLocks(tasks, nil)
		if tasks[2].ConflictWith != 15 {
			t.Fatalf("expected #30 (docs/guide.md) to pick smallest Tier 1 owner #15 over #20, got %+v", tasks[2])
		}
		if tasks[3].ConflictWith != 20 {
			t.Fatalf("expected #31 (source/other) to conflict with wildcard Tier 1 owner #20, got %+v", tasks[3])
		}
		if tasks[4].ConflictWith != 15 {
			t.Fatalf("expected #32 (empty scope) to conflict with smallest Tier 1 owner #15, got %+v", tasks[4])
		}
	})

	t.Run("tier3_ascending_issue_order_with_scrambled_input", func(t *testing.T) {
		tasks := []pipeline.Task{
			{
				IssueNumber:     50,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/pkg"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     40,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/pkg/sub/file.go"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
			{
				IssueNumber:     45,
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				Scope:           []string{"source/pkg/other.go"},
				WorkKind:        pipeline.WorkImplementInitial,
				SchedulerStatus: pipeline.SchedulerIdle,
			},
		}
		pipeline.ApplyScopeLocks(tasks, nil)
		// #40 claims source/pkg/sub/file.go; #45 (source/pkg/other.go) is disjoint so also runs;
		// #50 (source/pkg) overlaps both #40 and #45 and must attribute conflict to smallest (#40).
		if tasks[1].ConflictWith != 0 || tasks[2].ConflictWith != 0 {
			t.Fatalf("expected #40 and #45 disjointly idle, got #40=%+v #45=%+v", tasks[1], tasks[2])
		}
		if tasks[0].ConflictWith != 40 || tasks[0].SchedulerStatus != pipeline.SchedulerWaiting {
			t.Fatalf("expected #50 to wait on #40, got %+v", tasks[0])
		}
	})
}

func TestPipelineScan_SinglePassPRFactsMatchesDirectStageEval(t *testing.T) {
	_, cfg := setupTestRepo(t)

	issImpl := makeIssueSummary(t, 501, "Impl PR", testIssueContractBody("source/p1"), "OPEN", "state:in-progress", "stage:implement")
	prImpl := github.PRSummary{
		Number:      1501,
		Title:       "PR 1501",
		Body:        testPRContractBody("501"),
		State:       "OPEN",
		BaseRefName: "dev",
		HeadRefName: "feat/issue-501",
		HeadRefOID:  "head501",
		Reviews: []github.ReviewRecord{
			{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "old501"}},
			{State: "COMMENTED", SubmittedAt: "2026-01-02T00:00:00Z", Body: "Verdict: REQUEST_CHANGES", Commit: &github.ReviewCommit{OID: "head501"}},
		},
		StatusCheckRollup: []github.StatusCheckRecord{
			{Name: "lint", Status: "COMPLETED", Conclusion: "SUCCESS"},
			{Name: "unit", Status: "COMPLETED", Conclusion: "FAILURE"},
		},
	}

	issVerify := makeIssueSummary(t, 502, "Verify PR", testIssueContractBody("source/p2"), "OPEN", "state:in-progress", "stage:verify")
	prVerify := github.PRSummary{
		Number:         1502,
		Title:          "PR 1502",
		Body:           testPRContractBody("502"),
		State:          "OPEN",
		BaseRefName:    "dev",
		HeadRefName:    "feat/issue-502",
		HeadRefOID:     "head502",
		ReviewDecision: "APPROVED",
		Reviews: []github.ReviewRecord{
			{State: "CHANGES_REQUESTED", SubmittedAt: "2026-01-01T00:00:00Z", Commit: &github.ReviewCommit{OID: "old502"}},
			{State: "APPROVED", SubmittedAt: "2026-01-02T00:00:00Z", Commit: &github.ReviewCommit{OID: "head502"}},
		},
		StatusCheckRollup: []github.StatusCheckRecord{
			{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS"},
		},
	}

	snap := pipeline.EvaluateSnapshot(cfg, []github.IssueSummary{issImpl, issVerify}, []github.PRSummary{prImpl, prVerify}, pipeline.ScanOptions{MaxRounds: 3})

	tkImpl := testFindTask(t, snap, 501)
	if tkImpl.ReviewRounds != 2 || tkImpl.WorkKind != pipeline.WorkImplementRework || !strings.Contains(tkImpl.CISummary, "failed(1): unit(FAILURE)") {
		t.Fatalf("unexpected impl task facts: %+v", tkImpl)
	}
	directImpl := (pipeline.ImplementStage{}).Evaluate(pipeline.StageEvalInput{
		Task:           tkImpl,
		Issue:          issImpl,
		LinkedPRs:      []github.PRSummary{prImpl},
		Config:         cfg,
		PRRequiredKeys: cfg.PR.RequiredKeys,
		TargetBranch:   cfg.PR.TargetBranch,
		MaxRounds:      3,
	})
	if directImpl.WorkKind != tkImpl.WorkKind || directImpl.Detail != tkImpl.Detail || directImpl.ReviewRounds == nil || *directImpl.ReviewRounds != tkImpl.ReviewRounds {
		t.Fatalf("direct ImplementStage.Evaluate mismatch vs EvaluateSnapshot: direct=%+v snap=%+v", directImpl, tkImpl)
	}

	tkVerify := testFindTask(t, snap, 502)
	if tkVerify.ReviewRounds != 1 || tkVerify.WorkKind != pipeline.WorkVerifyCloseout || !strings.Contains(tkVerify.CISummary, "passed(1): test(SUCCESS)") {
		t.Fatalf("unexpected verify task facts: %+v", tkVerify)
	}
	directVerify := (pipeline.VerifyStage{}).Evaluate(pipeline.StageEvalInput{
		Task:           tkVerify,
		Issue:          issVerify,
		LinkedPRs:      []github.PRSummary{prVerify},
		Config:         cfg,
		PRRequiredKeys: cfg.PR.RequiredKeys,
		TargetBranch:   cfg.PR.TargetBranch,
		MaxRounds:      3,
		AutoClose:      true,
	})
	if directVerify.WorkKind != tkVerify.WorkKind || directVerify.Detail != tkVerify.Detail || directVerify.ReviewRounds == nil || *directVerify.ReviewRounds != tkVerify.ReviewRounds {
		t.Fatalf("direct VerifyStage.Evaluate mismatch vs EvaluateSnapshot: direct=%+v snap=%+v", directVerify, tkVerify)
	}
}
