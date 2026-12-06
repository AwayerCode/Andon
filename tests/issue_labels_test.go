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
	wantStates := []string{"state:ready", "state:in-progress", "state:blocked", "state:error", "state:done"}
	wantStages := []string{"stage:design", "stage:implement", "stage:verify", "stage:done"}
	if !reflect.DeepEqual(github.StateLabels, wantStates) {
		t.Fatalf("StateLabels = %v, want %v", github.StateLabels, wantStates)
	}
	if !reflect.DeepEqual(github.StageLabels, wantStages) {
		t.Fatalf("StageLabels = %v, want %v", github.StageLabels, wantStages)
	}

	for _, l := range append(slices.Clone(wantStates), wantStages...) {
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

	// Non-pipeline issue
	nonPipeline := github.ParsePipelineLabels([]string{"bug", "area:cli"})
	if nonPipeline.HasAny() || nonPipeline.Valid() || nonPipeline.ValidationError() != "" {
		t.Fatalf("unexpected parse for non-pipeline labels: %+v", nonPipeline)
	}

	// Valid canonical pairs (including case normalization via IssueSummary.PipelineLabels)
	validCases := []struct {
		labels    []string
		wantState string
		wantStage string
	}{
		{[]string{"state:ready", "stage:design"}, github.LabelStateReady, github.LabelStageDesign},
		{[]string{"State:In-Progress", "STAGE:IMPLEMENT", "priority:p1"}, github.LabelStateInProgress, github.LabelStageImplement},
		{[]string{"state:blocked", "stage:verify"}, github.LabelStateBlocked, github.LabelStageVerify},
		{[]string{"state:error", "stage:implement"}, github.LabelStateError, github.LabelStageImplement},
		{[]string{"state:done", "stage:done"}, github.LabelStateDone, github.LabelStageDone},
		{[]string{"state:ready", "stage:test"}, github.LabelStateReady, "stage:test"},
		{[]string{"state:in-progress", "STAGE:E2E-Check2"}, github.LabelStateInProgress, "stage:e2e-check2"},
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
		{"missing_state", []string{"stage:design"}, "missing state:*"},
		{"missing_stage", []string{"state:ready"}, "missing stage:*"},
		{"conflicting_states", []string{"state:ready", "state:in-progress", "stage:implement"}, "conflicting state:*"},
		{"conflicting_stages", []string{"state:in-progress", "stage:implement", "stage:verify"}, "conflicting stage:*"},
		{"conflicting_custom_stages", []string{"state:in-progress", "stage:implement", "stage:test"}, "conflicting stage:*"},
		{"unknown_state_label", []string{"state:bogus", "stage:design"}, "unknown pipeline label"},
		{"malformed_empty_stage_label", []string{"state:ready", "stage:"}, "unknown pipeline label"},
		{"malformed_digit_prefix_stage", []string{"state:ready", "stage:123"}, "unknown pipeline label"},
		{"malformed_underscore_stage", []string{"state:ready", "stage:qa_check"}, "unknown pipeline label"},
		{"malformed_dash_prefix_stage", []string{"state:ready", "stage:-qa"}, "unknown pipeline label"},
		{"done_state_non_done_stage", []string{"state:done", "stage:verify"}, "mismatched terminal"},
		{"done_state_custom_stage", []string{"state:done", "stage:test"}, "mismatched terminal"},
		{"non_done_state_done_stage", []string{"state:in-progress", "stage:done"}, "mismatched terminal"},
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
		[]string{"State:Ready", "state:blocked", "state:legacy", "stage:design", "area:github"},
		github.LabelStateInProgress, github.LabelStageImplement)
	if err != nil {
		t.Fatalf("PlanIssueLabelTransition failed: %v", err)
	}
	if plan.IsNoop() {
		t.Fatal("expected non-noop plan")
	}
	wantRemove := []string{"State:Ready", "state:blocked", "state:legacy", "stage:design"}
	wantAdd := []string{"state:in-progress", "stage:implement"}
	if !reflect.DeepEqual(plan.Remove, wantRemove) || !reflect.DeepEqual(plan.Add, wantAdd) {
		t.Fatalf("unexpected plan: remove=%v add=%v", plan.Remove, plan.Add)
	}
	wantEditArgs := []string{
		"issue", "edit", "42",
		"--remove-label", "State:Ready",
		"--remove-label", "state:blocked",
		"--remove-label", "state:legacy",
		"--remove-label", "stage:design",
		"--add-label", "state:in-progress",
		"--add-label", "stage:implement",
	}
	if !reflect.DeepEqual(plan.EditArgs(), wantEditArgs) {
		t.Fatalf("EditArgs() = %v, want %v", plan.EditArgs(), wantEditArgs)
	}

	// 2. Preserving state dimension (newState == "") touches only stage:*
	stageOnly, err := github.PlanIssueLabelTransition(42,
		[]string{"state:blocked", "stage:implement"}, "", github.LabelStageVerify)
	if err != nil {
		t.Fatalf("stage-only transition failed: %v", err)
	}
	if !reflect.DeepEqual(stageOnly.Remove, []string{"stage:implement"}) ||
		!reflect.DeepEqual(stageOnly.Add, []string{"stage:verify"}) ||
		stageOnly.State != github.LabelStateBlocked || stageOnly.Stage != github.LabelStageVerify {
		t.Fatalf("unexpected stage-only plan: %+v", stageOnly)
	}

	// 3. Preserving stage dimension (newStage == "") touches only state:*
	stateOnly, err := github.PlanIssueLabelTransition(42,
		[]string{"state:ready", "stage:design"}, github.LabelStateBlocked, "")
	if err != nil {
		t.Fatalf("state-only transition failed: %v", err)
	}
	if !reflect.DeepEqual(stateOnly.Remove, []string{"state:ready"}) ||
		!reflect.DeepEqual(stateOnly.Add, []string{"state:blocked"}) ||
		stateOnly.State != github.LabelStateBlocked || stateOnly.Stage != github.LabelStageDesign {
		t.Fatalf("unexpected state-only plan: %+v", stateOnly)
	}

	// 4. Already at target (case-insensitive) -> idempotent no-op
	noopPlan, err := github.PlanIssueLabelTransition(42,
		[]string{"State:In-Progress", "STAGE:VERIFY", "bug"},
		github.LabelStateInProgress, github.LabelStageVerify)
	if err != nil {
		t.Fatalf("noop plan failed: %v", err)
	}
	if !noopPlan.IsNoop() || noopPlan.EditArgs() != nil {
		t.Fatalf("expected noop plan, got %+v", noopPlan)
	}

	// 5. Custom valid stage:* labels supported with mutual exclusion
	customPlan, err := github.PlanIssueLabelTransition(42,
		[]string{"state:in-progress", "stage:implement", "bug"},
		"", "STAGE:QA-Test")
	if err != nil {
		t.Fatalf("custom stage transition failed: %v", err)
	}
	if !reflect.DeepEqual(customPlan.Remove, []string{"stage:implement"}) ||
		!reflect.DeepEqual(customPlan.Add, []string{"stage:qa-test"}) ||
		customPlan.Stage != "stage:qa-test" {
		t.Fatalf("unexpected custom stage plan: %+v", customPlan)
	}
	spec, ok := github.PipelineLabelSpec("stage:qa-test")
	if !ok || spec.Name != "stage:qa-test" || spec.Color == "" || spec.Description != "Andon pipeline stage: Qa Test" {
		t.Fatalf("unexpected synthesized LabelSpec for custom stage: (%+v, %v)", spec, ok)
	}

	// 6. Invalid state or malformed stage rejected
	if _, err := github.PlanIssueLabelTransition(42, nil, "state:unknown", ""); err == nil {
		t.Fatal("expected invalid state label to return error")
	}
	for _, badStage := range []string{"stage:", "stage:123", "stage:bad_name", "stage:-lead", "notastage"} {
		if _, err := github.PlanIssueLabelTransition(42, nil, "", badStage); err == nil {
			t.Fatalf("expected malformed stage label %q to return error", badStage)
		}
	}
}

func TestIssueLabelSetIssueLabelsAtomicAndIdempotent(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var calls []string
	currentLabelsJSON := `[{"name":"state:ready"},{"name":"stage:design"},{"name":"priority:p1"}]`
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
					return "", "could not add label: 'stage:qa-check' not found", errors.New("command gh issue edit failed: could not add label: 'stage:qa-check' not found")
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
	plan, err := github.SetIssueLabels(context.Background(), cfg, 42, github.LabelStateInProgress, github.LabelStageImplement)
	if err != nil {
		t.Fatalf("SetIssueLabels failed: %v", err)
	}
	if plan.IsNoop() || plan.State != github.LabelStateInProgress || plan.Stage != github.LabelStageImplement {
		t.Fatalf("unexpected transition plan: %+v", plan)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 gh calls (view, 1x issue edit) on optimistic happy path, got %d: %v", len(calls), calls)
	}
	if !strings.HasPrefix(calls[0], "gh issue view 42 ") {
		t.Fatalf("call[0] should view issue labels, got: %s", calls[0])
	}
	wantEdit := "gh issue edit 42 --remove-label state:ready --remove-label stage:design --add-label state:in-progress --add-label stage:implement"
	if calls[1] != wantEdit {
		t.Fatalf("edit call = %q, want %q", calls[1], wantEdit)
	}

	// 2. Idempotent call when already at target -> only issue view, zero writes
	calls = nil
	currentLabelsJSON = `[{"name":"state:in-progress"},{"name":"stage:implement"}]`
	plan, err = github.SetIssueLabels(context.Background(), cfg, 42, github.LabelStateInProgress, github.LabelStageImplement)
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
	plan, err = github.SetIssueLabels(context.Background(), cfg, 42, "", github.LabelStageVerify)
	if err != nil {
		t.Fatalf("single-dimension SetIssueLabels failed: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 gh calls (view, 1x edit) on optimistic happy path, got %d: %v", len(calls), calls)
	}
	if calls[1] != "gh issue edit 42 --remove-label stage:implement --add-label stage:verify" {
		t.Fatalf("unexpected edit call: %s", calls[1])
	}

	// 4. Empty newState + newStage and invalid inputs fail/noop without calling gh
	calls = nil
	if noop, err := github.SetIssueLabels(context.Background(), cfg, 42, "", ""); err != nil || !noop.IsNoop() {
		t.Fatalf("expected empty transition noop, got (%+v, %v)", noop, err)
	}
	if _, err := github.SetIssueLabels(context.Background(), cfg, 42, "state:bogus", ""); err == nil {
		t.Fatal("expected error for invalid state label")
	}
	if _, err := github.SetIssueLabels(context.Background(), cfg, 0, github.LabelStateReady, ""); err == nil {
		t.Fatal("expected error for non-positive issue number")
	}
	if len(calls) != 0 {
		t.Fatalf("expected zero gh calls for noop/invalid inputs, got: %v", calls)
	}

	// 5. Missing-label recovery path: initial edit fails with label not found -> creates missing canonical label -> retries edit once
	calls = nil
	missingLabelOnce = true
	currentLabelsJSON = `[{"name":"state:in-progress"},{"name":"stage:implement"}]`
	plan, err = github.SetIssueLabels(context.Background(), cfg, 42, "", "stage:qa-check")
	if err != nil {
		t.Fatalf("custom stage recovery SetIssueLabels failed: %v", err)
	}
	if len(calls) != 4 ||
		!strings.HasPrefix(calls[0], "gh issue view 42 ") ||
		calls[1] != "gh issue edit 42 --remove-label stage:implement --add-label stage:qa-check" ||
		!strings.Contains(calls[2], "gh label create stage:qa-check --force") ||
		calls[3] != "gh issue edit 42 --remove-label stage:implement --add-label stage:qa-check" {
		t.Fatalf("unexpected gh calls for missing-label recovery: %v (plan=%+v)", calls, plan)
	}

	// 6. Failure ensuring label during missing-label recovery aborts before retrying gh issue edit
	calls = nil
	missingLabelOnce = true
	failLabelCreate = true
	currentLabelsJSON = `[{"name":"state:in-progress"},{"name":"stage:verify"}]`
	if _, err := github.SetIssueLabels(context.Background(), cfg, 42, github.LabelStateDone, github.LabelStageDone); err == nil {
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
	if _, err := github.SetIssueLabels(context.Background(), cfg, 42, github.LabelStateDone, github.LabelStageDone); err == nil {
		t.Fatal("expected error when issue edit fails with non-label error")
	}
	if len(calls) != 2 {
		t.Fatalf("expected zero label create / retry calls on non-label error, got: %v", calls)
	}
}
