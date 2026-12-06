package tests

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestIssueLabelConstantsAndParsing(t *testing.T) {
	wantTasks := []string{"task::ready", "task::in-progress", "task::done"}
	wantStageStates := []string{"pending", "waiting", "running", "error"}
	if !reflect.DeepEqual(github.TaskLabels, wantTasks) {
		t.Fatalf("TaskLabels = %v, want %v", github.TaskLabels, wantTasks)
	}
	if !reflect.DeepEqual(github.StageStateNames, wantStageStates) {
		t.Fatalf("StageStateNames = %v, want %v", github.StageStateNames, wantStageStates)
	}

	canonicalSamples := append(slices.Clone(wantTasks),
		github.LabelStageDesignPending,
		github.LabelStageDesignWaiting,
		github.LabelStageDesignRunning,
		github.LabelStageDesignError,
		github.LabelStageImplementPending,
		github.LabelStageImplementWaiting,
		github.LabelStageImplementRunning,
		github.LabelStageImplementError,
		github.LabelStageVerifyPending,
		github.LabelStageVerifyWaiting,
		github.LabelStageVerifyRunning,
		github.LabelStageVerifyError,
	)
	for _, l := range canonicalSamples {
		spec, ok := github.PipelineLabelSpec(l)
		if !ok || spec.Name != l || spec.Color == "" || spec.Description == "" {
			t.Fatalf("expected valid LabelSpec for %q, got (%+v, %v)", l, spec, ok)
		}
		if !github.IsPipelineLabel(l) {
			t.Fatalf("expected IsPipelineLabel(%q) == true", l)
		}
	}
	if _, ok := github.PipelineLabelSpec("exempt:trivial"); ok {
		t.Fatal("exempt:trivial must not have a pipeline LabelSpec")
	}
	if _, ok := github.PipelineLabelSpec("stage::done::pending"); ok {
		t.Fatal("reserved stage::done::pending must not have a pipeline LabelSpec")
	}

	// Non-pipeline issue
	nonPipeline := github.ParsePipelineLabels([]string{"bug", "area:cli"})
	if nonPipeline.HasAny() || nonPipeline.Valid() || nonPipeline.ValidationError() != "" {
		t.Fatalf("unexpected parse for non-pipeline labels: %+v", nonPipeline)
	}

	// Valid canonical pairs (including case normalization)
	validCases := []struct {
		labels    []string
		wantState string
		wantStage string
	}{
		{[]string{"task::ready", "stage::design::pending"}, github.LabelTaskReady, github.LabelStageDesignPending},
		{[]string{"Task::In-Progress", "STAGE::IMPLEMENT::RUNNING", "priority:p1"}, github.LabelTaskInProgress, github.LabelStageImplementRunning},
		{[]string{"task::in-progress", "stage::verify::error"}, github.LabelTaskInProgress, github.LabelStageVerifyError},
		{[]string{"task::in-progress", "stage::implement::waiting"}, github.LabelTaskInProgress, github.LabelStageImplementWaiting},
		{[]string{"task::done"}, github.LabelTaskDone, ""},
		{[]string{"task::ready", "stage::test::pending"}, github.LabelTaskReady, "stage::test::pending"},
		{[]string{"task::in-progress", "STAGE::E2E-Check2::WAITING"}, github.LabelTaskInProgress, "stage::e2e-check2::waiting"},
	}
	for _, tc := range validCases {
		parsed := github.ParsePipelineLabels(tc.labels)
		if !parsed.HasAny() || !parsed.Valid() || parsed.ValidationError() != "" {
			t.Fatalf("expected valid parse for %v, got %+v (err=%q)", tc.labels, parsed, parsed.ValidationError())
		}
		if parsed.State != tc.wantState || parsed.Stage != tc.wantStage {
			t.Fatalf("ParsePipelineLabels(%v) = (%q, %q), want (%q, %q)", tc.labels, parsed.State, parsed.Stage, tc.wantState, tc.wantStage)
		}
	}

	// Invalid / integrity error cases
	invalidCases := []struct {
		name        string
		labels      []string
		wantErrPart string
	}{
		{"missing_task", []string{"stage::design::pending"}, "missing task::*"},
		{"missing_stage", []string{"task::ready"}, "missing stage::*"},
		{"conflicting_tasks", []string{"task::ready", "task::in-progress", "stage::implement::pending"}, "conflicting task::*"},
		{"conflicting_stages", []string{"task::in-progress", "stage::implement::pending", "stage::verify::pending"}, "conflicting stage::*"},
		{"conflicting_custom_stages", []string{"task::in-progress", "stage::implement::pending", "stage::test::pending"}, "conflicting stage::*"},
		{"unknown_task_label", []string{"task::bogus", "stage::design::pending"}, "unknown pipeline label"},
		{"malformed_empty_stage_label", []string{"task::ready", "stage::"}, "unknown pipeline label"},
		{"malformed_missing_stage_state", []string{"task::ready", "stage::implement"}, "unknown pipeline label"},
		{"malformed_unknown_stage_state", []string{"task::ready", "stage::implement::bogus"}, "unknown pipeline label"},
		{"malformed_digit_prefix_stage", []string{"task::ready", "stage::123::pending"}, "unknown pipeline label"},
		{"malformed_underscore_stage", []string{"task::ready", "stage::qa_check::pending"}, "unknown pipeline label"},
		{"malformed_dash_prefix_stage", []string{"task::ready", "stage::-qa::pending"}, "unknown pipeline label"},
		{"reserved_done_stage", []string{"task::in-progress", "stage::done::pending"}, "unknown pipeline label"},
		{"done_task_with_stage", []string{"task::done", "stage::verify::pending"}, "mismatched terminal"},
		{"done_task_with_custom_stage", []string{"task::done", "stage::test::error"}, "mismatched terminal"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := github.ParsePipelineLabels(tc.labels)
			if !parsed.HasAny() || parsed.Valid() {
				t.Fatalf("expected invalid pipeline state for %v, got %+v", tc.labels, parsed)
			}
			if !strings.Contains(parsed.ValidationError(), tc.wantErrPart) {
				t.Fatalf("ValidationError(%v) = %q, want substring %q", tc.labels, parsed.ValidationError(), tc.wantErrPart)
			}
		})
	}
}

func TestIssueLabelPlanTransitionsAndMutualExclusion(t *testing.T) {
	// 1. Both dimensions updated with conflicting/stray labels removed and non-pipeline labels preserved
	plan, err := github.PlanIssueLabelTransition(42,
		[]string{"Task::Ready", "task::legacy", "stage::design::pending", "stage::design::error", "area:github"},
		github.LabelTaskInProgress, github.LabelStageImplementPending)
	if err != nil {
		t.Fatalf("PlanIssueLabelTransition failed: %v", err)
	}
	if plan.IsNoop() {
		t.Fatal("expected non-noop plan")
	}
	wantRemove := []string{"Task::Ready", "task::legacy", "stage::design::pending", "stage::design::error"}
	wantAdd := []string{"task::in-progress", "stage::implement::pending"}
	if !reflect.DeepEqual(plan.Remove, wantRemove) || !reflect.DeepEqual(plan.Add, wantAdd) {
		t.Fatalf("unexpected plan: remove=%v add=%v", plan.Remove, plan.Add)
	}
	wantEditArgs := []string{
		"issue", "edit", "42",
		"--remove-label", "Task::Ready",
		"--remove-label", "task::legacy",
		"--remove-label", "stage::design::pending",
		"--remove-label", "stage::design::error",
		"--add-label", "task::in-progress",
		"--add-label", "stage::implement::pending",
	}
	if !reflect.DeepEqual(plan.EditArgs(), wantEditArgs) {
		t.Fatalf("EditArgs() = %v, want %v", plan.EditArgs(), wantEditArgs)
	}

	// 2. Preserving task::* dimension (newState == "") touches only stage::*
	stageOnly, err := github.PlanIssueLabelTransition(42,
		[]string{"task::in-progress", "stage::implement::running"}, "", github.LabelStageVerifyPending)
	if err != nil {
		t.Fatalf("stage-only transition failed: %v", err)
	}
	if !reflect.DeepEqual(stageOnly.Remove, []string{"stage::implement::running"}) ||
		!reflect.DeepEqual(stageOnly.Add, []string{"stage::verify::pending"}) ||
		stageOnly.State != github.LabelTaskInProgress || stageOnly.Stage != github.LabelStageVerifyPending {
		t.Fatalf("unexpected stage-only plan: %+v", stageOnly)
	}

	// 3. Preserving stage::* dimension (newStage == "") touches only task::*
	stateOnly, err := github.PlanIssueLabelTransition(42,
		[]string{"task::ready", "stage::design::pending"}, github.LabelTaskInProgress, "")
	if err != nil {
		t.Fatalf("state-only transition failed: %v", err)
	}
	if !reflect.DeepEqual(stateOnly.Remove, []string{"task::ready"}) ||
		!reflect.DeepEqual(stateOnly.Add, []string{"task::in-progress"}) ||
		stateOnly.State != github.LabelTaskInProgress || stateOnly.Stage != github.LabelStageDesignPending {
		t.Fatalf("unexpected state-only plan: %+v", stateOnly)
	}

	// 4. Setting task::done atomically removes ALL stage::* labels
	donePlan, err := github.PlanIssueLabelTransition(42,
		[]string{"task::in-progress", "stage::verify::running", "stage::stray", "area:github"},
		github.LabelTaskDone, "")
	if err != nil {
		t.Fatalf("task::done transition failed: %v", err)
	}
	if !reflect.DeepEqual(donePlan.Remove, []string{"task::in-progress", "stage::verify::running", "stage::stray"}) ||
		!reflect.DeepEqual(donePlan.Add, []string{"task::done"}) ||
		donePlan.State != github.LabelTaskDone || donePlan.Stage != "" {
		t.Fatalf("unexpected task::done plan: %+v", donePlan)
	}
	if _, err := github.PlanIssueLabelTransition(42, []string{"task::in-progress", "stage::verify::running"}, github.LabelTaskDone, github.LabelStageVerifyPending); err == nil {
		t.Fatal("expected error when pairing task::done with a stage::* label")
	}
	if _, err := github.PlanIssueLabelTransition(42, []string{"task::done"}, "", github.LabelStageVerifyError); err == nil {
		t.Fatal("expected error when adding a stage::* label while task::done is preserved")
	}

	// 5. Already at target (case-insensitive) -> idempotent no-op
	noopPlan, err := github.PlanIssueLabelTransition(42,
		[]string{"Task::In-Progress", "STAGE::VERIFY::PENDING", "bug"},
		github.LabelTaskInProgress, github.LabelStageVerifyPending)
	if err != nil {
		t.Fatalf("noop plan failed: %v", err)
	}
	if !noopPlan.IsNoop() || noopPlan.EditArgs() != nil {
		t.Fatalf("expected noop plan, got %+v", noopPlan)
	}

	// 6. Custom valid stage::<name>::<state> labels supported with mutual exclusion
	customPlan, err := github.PlanIssueLabelTransition(42,
		[]string{"task::in-progress", "stage::implement::running", "bug"},
		"", "STAGE::QA-Test::WAITING")
	if err != nil {
		t.Fatalf("custom stage transition failed: %v", err)
	}
	if !reflect.DeepEqual(customPlan.Remove, []string{"stage::implement::running"}) ||
		!reflect.DeepEqual(customPlan.Add, []string{"stage::qa-test::waiting"}) ||
		customPlan.Stage != "stage::qa-test::waiting" {
		t.Fatalf("unexpected custom stage plan: %+v", customPlan)
	}
	spec, ok := github.PipelineLabelSpec("stage::qa-test::waiting")
	if !ok || spec.Name != "stage::qa-test::waiting" || spec.Color == "" || spec.Description != "Andon pipeline stage Qa Test (waiting)" {
		t.Fatalf("unexpected synthesized LabelSpec for custom stage: (%+v, %v)", spec, ok)
	}

	// 7. Invalid task or malformed stage rejected
	if _, err := github.PlanIssueLabelTransition(42, nil, "task::unknown", ""); err == nil {
		t.Fatal("expected invalid task label to return error")
	}
	for _, badStage := range []string{"stage::", "stage::123::pending", "stage::bad_name::pending", "stage::-lead::pending", "stage::done::pending", "stage::implement::bogus", "stage::implement", "notastage"} {
		if _, err := github.PlanIssueLabelTransition(42, nil, "", badStage); err == nil {
			t.Fatalf("expected malformed stage label %q to return error", badStage)
		}
	}
}

func TestIssueLabelSetIssueLabelsAtomicAndIdempotent(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var calls []string
	currentLabelsJSON := `[{"name":"task::ready"},{"name":"stage::design::pending"},{"name":"priority:p1"}]`
	failLabelCreate := false
	missingLabelOnce := false
	editErr := error(nil)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		calls = append(calls, cmdStr)
		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue view":
				return `{"number":42,"labels":` + currentLabelsJSON + `}`, "", nil
			case "label create":
				if failLabelCreate {
					return "", "forbidden", errors.New("exit 1")
				}
				return "", "", nil
			case "issue edit":
				if missingLabelOnce {
					missingLabelOnce = false
					return "", "could not add label: 'stage::qa-check::pending' not found", errors.New("command gh issue edit failed: could not add label: 'stage::qa-check::pending' not found")
				}
				if editErr != nil {
					return "", editErr.Error(), editErr
				}
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	// 1. Optimistic happy path: single gh issue edit with zero gh label create calls
	plan, err := github.SetIssueLabels(context.Background(), cfg, 42, github.LabelTaskInProgress, github.LabelStageImplementPending)
	if err != nil {
		t.Fatalf("SetIssueLabels failed: %v", err)
	}
	if plan.IsNoop() || plan.State != github.LabelTaskInProgress || plan.Stage != github.LabelStageImplementPending {
		t.Fatalf("unexpected transition plan: %+v", plan)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 gh calls (view, 1x issue edit) on optimistic happy path, got %d: %v", len(calls), calls)
	}
	if !strings.HasPrefix(calls[0], "gh issue view 42 ") {
		t.Fatalf("call[0] should view issue labels, got: %s", calls[0])
	}
	wantEdit := "gh issue edit 42 --remove-label task::ready --remove-label stage::design::pending --add-label task::in-progress --add-label stage::implement::pending"
	if calls[1] != wantEdit {
		t.Fatalf("edit call = %q, want %q", calls[1], wantEdit)
	}

	// 2. Idempotent call when already at target -> only issue view, zero writes
	calls = nil
	currentLabelsJSON = `[{"name":"task::in-progress"},{"name":"stage::implement::pending"}]`
	plan, err = github.SetIssueLabels(context.Background(), cfg, 42, github.LabelTaskInProgress, github.LabelStageImplementPending)
	if err != nil {
		t.Fatalf("idempotent SetIssueLabels failed: %v", err)
	}
	if !plan.IsNoop() {
		t.Fatalf("expected noop plan on already-target issue, got %+v", plan)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "gh issue view 42 ") {
		t.Fatalf("expected only issue view on noop, got: %v", calls)
	}

	// 3. Single-dimension optimistic mutation skips label create and leaves other dimension intact
	calls = nil
	plan, err = github.SetIssueLabels(context.Background(), cfg, 42, "", github.LabelStageVerifyPending)
	if err != nil {
		t.Fatalf("single-dimension SetIssueLabels failed: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 gh calls (view, 1x edit) on optimistic happy path, got %d: %v", len(calls), calls)
	}
	if calls[1] != "gh issue edit 42 --remove-label stage::implement::pending --add-label stage::verify::pending" {
		t.Fatalf("unexpected edit call: %s", calls[1])
	}

	// 4. Empty newState + newStage and invalid inputs fail/noop without calling gh
	calls = nil
	if noop, err := github.SetIssueLabels(context.Background(), cfg, 42, "", ""); err != nil || !noop.IsNoop() {
		t.Fatalf("expected empty transition noop, got (%+v, %v)", noop, err)
	}
	if _, err := github.SetIssueLabels(context.Background(), cfg, 42, "task::bogus", ""); err == nil {
		t.Fatal("expected error for invalid task label")
	}
	if _, err := github.SetIssueLabels(context.Background(), cfg, 0, github.LabelTaskReady, ""); err == nil {
		t.Fatal("expected error for non-positive issue number")
	}
	if len(calls) != 0 {
		t.Fatalf("expected zero gh calls for noop/invalid inputs, got: %v", calls)
	}

	// 5. Missing-label recovery path: initial edit fails with label not found -> creates missing canonical label -> retries edit once
	calls = nil
	missingLabelOnce = true
	currentLabelsJSON = `[{"name":"task::in-progress"},{"name":"stage::implement::pending"}]`
	plan, err = github.SetIssueLabels(context.Background(), cfg, 42, "", "stage::qa-check::pending")
	if err != nil {
		t.Fatalf("custom stage recovery SetIssueLabels failed: %v", err)
	}
	if len(calls) != 4 ||
		!strings.HasPrefix(calls[0], "gh issue view 42 ") ||
		calls[1] != "gh issue edit 42 --remove-label stage::implement::pending --add-label stage::qa-check::pending" ||
		!strings.Contains(calls[2], "gh label create stage::qa-check::pending --force") ||
		calls[3] != "gh issue edit 42 --remove-label stage::implement::pending --add-label stage::qa-check::pending" {
		t.Fatalf("unexpected gh calls for missing-label recovery: %v (plan=%+v)", calls, plan)
	}

	// 6. Failure ensuring label during missing-label recovery aborts before retrying gh issue edit
	calls = nil
	missingLabelOnce = true
	failLabelCreate = true
	currentLabelsJSON = `[{"name":"task::in-progress"},{"name":"stage::verify::running"}]`
	if _, err := github.SetIssueLabels(context.Background(), cfg, 42, github.LabelTaskDone, ""); err == nil {
		t.Fatal("expected error when gh label create fails during recovery")
	}
	editCount := 0
	for _, c := range calls {
		if strings.HasPrefix(c, "gh issue edit ") {
			editCount++
		}
	}
	if editCount != 1 {
		t.Fatalf("expected exactly 1 optimistic edit attempt before label creation failure, got %d, calls=%v", editCount, calls)
	}

	// 7. Non-missing-label edit errors (e.g. 403/issue not found) never call gh label create or retry
	calls = nil
	missingLabelOnce = false
	failLabelCreate = false
	editErr = errors.New("GraphQL: Could not resolve to an Issue with the number of 42.")
	if _, err := github.SetIssueLabels(context.Background(), cfg, 42, github.LabelTaskDone, ""); err == nil {
		t.Fatal("expected error when issue edit fails with non-label error")
	}
	if len(calls) != 2 {
		t.Fatalf("expected zero label create / retry calls on non-label error, got: %v", calls)
	}
}
