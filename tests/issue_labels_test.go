package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestDataLabels_ConstantsSpecsAndParsing(t *testing.T) {
	wantStatuses := []string{
		"status::design",
		"status::implement",
		"status::verify",
		"status::done",
		"status::human",
	}
	wantRoles := []string{"design", "implement", "verify"}
	wantClaims := []string{"claim::design", "claim::implement", "claim::verify"}

	if !reflect.DeepEqual(github.StatusLabels, wantStatuses) {
		t.Fatalf("StatusLabels = %v, want %v", github.StatusLabels, wantStatuses)
	}
	if !reflect.DeepEqual(github.ClaimRoles, wantRoles) {
		t.Fatalf("ClaimRoles = %v, want %v", github.ClaimRoles, wantRoles)
	}
	if !reflect.DeepEqual(github.ClaimLabels, wantClaims) {
		t.Fatalf("ClaimLabels = %v, want %v", github.ClaimLabels, wantClaims)
	}

	for _, l := range append(slices.Clone(wantStatuses), wantClaims...) {
		spec, ok := github.DataLabelSpec(l)
		if !ok || spec.Name != l || spec.Color == "" || spec.Description == "" {
			t.Fatalf("expected valid DataLabelSpec for %q, got (%+v, %v)", l, spec, ok)
		}
		if !github.IsDataLabel(l) {
			t.Fatalf("expected IsDataLabel(%q) == true", l)
		}
	}
	if _, ok := github.DataLabelSpec("status::unknown"); ok {
		t.Fatal("status::unknown must not have a DataLabelSpec")
	}
	if _, ok := github.DataLabelSpec("claim::human"); ok {
		t.Fatal("claim::human must not have a DataLabelSpec")
	}

	// Non-data labels
	nonData := github.ParseDataLabels([]string{"bug", "task::ready", "stage::implement::pending"})
	if nonData.HasAny() || nonData.Valid() || nonData.ValidationError() != "" {
		t.Fatalf("unexpected parse for non-data labels: %+v", nonData)
	}

	// Valid combinations (with case normalization)
	validCases := []struct {
		labels     []string
		wantStatus string
		wantClaim  string
		wantRole   string
	}{
		{[]string{"status::design"}, github.LabelStatusDesign, "", ""},
		{[]string{"STATUS::DESIGN", "CLAIM::DESIGN", "area:cli"}, github.LabelStatusDesign, github.LabelClaimDesign, github.RoleDesign},
		{[]string{"status::implement", "claim::implement"}, github.LabelStatusImplement, github.LabelClaimImplement, github.RoleImplement},
		{[]string{"status::verify", "claim::verify"}, github.LabelStatusVerify, github.LabelClaimVerify, github.RoleVerify},
		{[]string{"status::done"}, github.LabelStatusDone, "", ""},
		{[]string{"status::human"}, github.LabelStatusHuman, "", ""},
	}
	for _, tc := range validCases {
		parsed := github.ParseDataLabels(tc.labels)
		if !parsed.HasAny() || !parsed.Valid() || parsed.ValidationError() != "" {
			t.Fatalf("expected valid ParseDataLabels(%v), got %+v (err=%q)", tc.labels, parsed, parsed.ValidationError())
		}
		if parsed.Status != tc.wantStatus || parsed.Claim != tc.wantClaim || parsed.ClaimRole != tc.wantRole {
			t.Fatalf("ParseDataLabels(%v) = (%q, %q, %q), want (%q, %q, %q)",
				tc.labels, parsed.Status, parsed.Claim, parsed.ClaimRole, tc.wantStatus, tc.wantClaim, tc.wantRole)
		}
	}

	// Invalid / integrity error cases
	invalidCases := []struct {
		name        string
		labels      []string
		wantErrPart string
	}{
		{"missing_status", []string{"claim::implement"}, "missing status::*"},
		{"conflicting_statuses", []string{"status::design", "status::implement"}, "conflicting status::*"},
		{"conflicting_claims", []string{"status::implement", "claim::implement", "claim::verify"}, "conflicting claim::*"},
		{"unknown_status", []string{"status::bogus"}, "unknown data label"},
		{"unknown_claim", []string{"status::implement", "claim::bogus"}, "unknown data label"},
		{"done_with_claim", []string{"status::done", "claim::verify"}, "cannot coexist"},
		{"human_with_claim", []string{"status::human", "claim::implement"}, "cannot coexist"},
		{"mismatched_claim_role", []string{"status::implement", "claim::verify"}, "mismatched claim label"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := github.ParseDataLabels(tc.labels)
			if !parsed.HasAny() || parsed.Valid() {
				t.Fatalf("expected invalid DataLabelState for %v, got %+v", tc.labels, parsed)
			}
			if !strings.Contains(parsed.ValidationError(), tc.wantErrPart) {
				t.Fatalf("ValidationError(%v) = %q, want substring %q", tc.labels, parsed.ValidationError(), tc.wantErrPart)
			}
		})
	}
}

func TestDataLabels_ValidateStatusTransitionMatrix(t *testing.T) {
	legal := map[[2]string]bool{
		{"", github.LabelStatusDesign}:                           true,
		{"", github.LabelStatusImplement}:                        true,
		{"", github.LabelStatusHuman}:                            true,
		{github.LabelStatusDesign, github.LabelStatusDesign}:     true,
		{github.LabelStatusDesign, github.LabelStatusImplement}:  true,
		{github.LabelStatusDesign, github.LabelStatusHuman}:      true,
		{github.LabelStatusImplement, github.LabelStatusImplement}: true,
		{github.LabelStatusImplement, github.LabelStatusVerify}:  true,
		{github.LabelStatusImplement, github.LabelStatusHuman}:   true,
		{github.LabelStatusVerify, github.LabelStatusVerify}:     true,
		{github.LabelStatusVerify, github.LabelStatusImplement}:  true,
		{github.LabelStatusVerify, github.LabelStatusDone}:       true,
		{github.LabelStatusVerify, github.LabelStatusHuman}:      true,
		{github.LabelStatusHuman, github.LabelStatusHuman}:       true,
		{github.LabelStatusHuman, github.LabelStatusDesign}:      true,
		{github.LabelStatusHuman, github.LabelStatusImplement}:   true,
		{github.LabelStatusDone, github.LabelStatusDone}:         true,
	}

	sources := append([]string{""}, github.StatusLabels...)
	for _, from := range sources {
		for _, to := range github.StatusLabels {
			err := github.ValidateStatusTransition(from, to)
			wantOK := legal[[2]string{from, to}]
			if wantOK && err != nil {
				t.Fatalf("expected legal transition %q -> %q, got error: %v", from, to, err)
			}
			if !wantOK && err == nil {
				t.Fatalf("expected illegal transition %q -> %q to fail", from, to)
			}
		}
	}

	if err := github.ValidateStatusTransition("status::bogus", github.LabelStatusImplement); err == nil {
		t.Fatal("expected invalid source status to fail")
	}
	if err := github.ValidateStatusTransition(github.LabelStatusDesign, "status::bogus"); err == nil {
		t.Fatal("expected invalid target status to fail")
	}
}

func TestDataLabels_TransitionEscalateAndRecover(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu             sync.Mutex
		labels         = []string{"status::design", "claim::design", "area:github"}
		comments       []string
		ghCalls        []string
		missingOnce    bool
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		mu.Lock()
		defer mu.Unlock()
		ghCalls = append(ghCalls, cmdStr)

		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue view":
				var lblObjs []map[string]string
				for _, l := range labels {
					lblObjs = append(lblObjs, map[string]string{"name": l})
				}
				raw, _ := json.Marshal(map[string]any{"number": 133, "labels": lblObjs})
				return string(raw), "", nil
			case "issue comment":
				comments = append(comments, stdin)
				return "", "", nil
			case "label create":
				return "", "", nil
			case "issue edit":
				if missingOnce {
					missingOnce = false
					return "", "could not add label: 'status::implement' not found", errors.New("422 label not found")
				}
				for i := 0; i < len(args); i++ {
					if args[i] == "--remove-label" && i+1 < len(args) {
						rem := args[i+1]
						filtered := labels[:0]
						for _, cur := range labels {
							if !strings.EqualFold(cur, rem) {
								filtered = append(filtered, cur)
							}
						}
						labels = filtered
					}
					if args[i] == "--add-label" && i+1 < len(args) {
						add := args[i+1]
						if !slices.ContainsFunc(labels, func(s string) bool { return strings.EqualFold(s, add) }) {
							labels = append(labels, add)
						}
					}
				}
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	// 1. Illegal transition design -> done rejected before any write.
	if _, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusDone, true); err == nil {
		t.Fatal("expected design -> done to fail")
	}

	// 2. Legal transition design -> implement with missing-label auto-create + claim clearing.
	missingOnce = true
	plan, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusImplement, true)
	if err != nil {
		t.Fatalf("TransitionStatus design->implement failed: %v", err)
	}
	if plan.Status != github.LabelStatusImplement || !slices.Contains(labels, github.LabelStatusImplement) || slices.Contains(labels, github.LabelClaimDesign) {
		t.Fatalf("unexpected labels after design->implement: labels=%v plan=%+v", labels, plan)
	}
	if !slices.Contains(labels, "area:github") {
		t.Fatalf("non-data label area:github must be preserved, got %v", labels)
	}

	// 3. EscalateToHuman posts escalation comment, removes claim::*, sets status::human.
	labels = append(labels, github.LabelClaimImplement)
	if err := github.EscalateToHuman(context.Background(), cfg, 133, "rework limit reached"); err != nil {
		t.Fatalf("EscalateToHuman failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelStatusHuman) || slices.Contains(labels, github.LabelClaimImplement) || slices.Contains(labels, github.LabelStatusImplement) {
		t.Fatalf("unexpected labels after EscalateToHuman: %v", labels)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "<!-- andon:escalate ") || !strings.Contains(comments[0], "rework limit reached") {
		t.Fatalf("expected structured escalation comment, got: %v", comments)
	}

	// 4. RecoverFromHuman rejects invalid target (status::verify) without posting comment.
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusVerify); err == nil {
		t.Fatal("expected RecoverFromHuman to reject status::verify")
	}
	if len(comments) != 1 {
		t.Fatalf("invalid RecoverFromHuman must not post comment, got %d comments", len(comments))
	}

	// 5. RecoverFromHuman moves status::human -> status::implement and posts recovery anchor comment.
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusImplement); err != nil {
		t.Fatalf("RecoverFromHuman failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelStatusImplement) || slices.Contains(labels, github.LabelStatusHuman) {
		t.Fatalf("unexpected labels after RecoverFromHuman: %v", labels)
	}
	if len(comments) != 2 {
		t.Fatalf("expected recovery anchor comment, got %d comments", len(comments))
	}
	recMarker, ok := github.ParseRecoveryMarker(comments[1])
	if !ok || recMarker.TargetStatus != github.LabelStatusImplement {
		t.Fatalf("expected parseable recovery marker targeting status::implement, got (%+v, %v) from %q", recMarker, ok, comments[1])
	}

	// 6. RecoverFromHuman fails if issue is not currently status::human.
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusDesign); err == nil {
		t.Fatal("expected RecoverFromHuman on non-human issue to fail")
	}

	// 7. Transition to status::done automatically clears claim::verify even if clearClaim=false.
	labels = []string{github.LabelStatusVerify, github.LabelClaimVerify, "area:github"}
	if _, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusDone, false); err != nil {
		t.Fatalf("TransitionStatus verify->done failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelStatusDone) || slices.Contains(labels, github.LabelClaimVerify) {
		t.Fatalf("expected status::done to clear claim::verify automatically, got %v", labels)
	}

	// 8. EscalateToHuman on terminal status::done fails BEFORE posting any comment.
	prevComments := len(comments)
	if err := github.EscalateToHuman(context.Background(), cfg, 133, "cannot escalate done"); err == nil {
		t.Fatal("expected EscalateToHuman on status::done to fail")
	}
	if len(comments) != prevComments {
		t.Fatalf("failed EscalateToHuman must not post comment, got %d -> %d", prevComments, len(comments))
	}
}

func TestDataLabels_ClaimMarkers_ArbitrateAndStaleness(t *testing.T) {
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	timeout := 30 * time.Minute

	// 1. Marker round-trip and fenced/quoted immunity.
	cmStr := github.FormatClaimMarker("implement", "worker-1", "status::implement", base)
	cm, ok := github.ParseClaimMarker(cmStr)
	if !ok || cm.Role != "implement" || cm.WorkerID != "worker-1" || cm.Status != github.LabelStatusImplement || !cm.Timestamp.Equal(base) {
		t.Fatalf("ParseClaimMarker round-trip failed: (%+v, %v) from %q", cm, ok, cmStr)
	}
	if _, ok := github.ParseClaimMarker("```\n" + cmStr + "\n```\n> " + cmStr); ok {
		t.Fatal("fenced and blockquoted claim markers must be ignored")
	}

	rmStr := github.FormatReleaseMarker("implement", "worker-1", github.ReleaseReasonStaleReclaim, base)
	rm, ok := github.ParseReleaseMarker(rmStr)
	if !ok || rm.Role != "implement" || rm.WorkerID != "worker-1" || rm.Reason != github.ReleaseReasonStaleReclaim {
		t.Fatalf("ParseReleaseMarker round-trip failed: (%+v, %v)", rm, ok)
	}

	// 2. Tied timestamps break deterministically by timeline order (earliest wins).
	tiedComments := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "worker-a", "status::implement", base), CreatedAt: base.Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "worker-b", "status::implement", base), CreatedAt: base.Format(time.RFC3339)},
	}
	winner, ok := github.ArbitrateClaimWinner(tiedComments, "implement", base.Add(1*time.Minute), timeout)
	if !ok || winner.WorkerID != "worker-a" {
		t.Fatalf("expected worker-a to win tied timestamp arbitration, got (%+v, %v)", winner, ok)
	}

	// 3. Concurrent stale-reclaim split-brain prevention:
	// W0 expired (2h old). W1 posts stale-reclaim(W0) + claim(W1).
	// W2 concurrently observed expired W0 and posts stale-reclaim(W0) + claim(W2) AFTER W1's claim!
	// Because stale-reclaim(W0) is scoped strictly to W0, W1 MUST remain the sole winner.
	t0 := base.Add(-2 * time.Hour)
	t1 := base.Add(-2 * time.Minute)
	t2 := base.Add(-1 * time.Minute)
	splitBrainTimeline := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W0", "status::implement", t0), CreatedAt: t0.Format(time.RFC3339)},
		{Body: github.FormatReleaseMarker("implement", "W0", github.ReleaseReasonStaleReclaim, t1), CreatedAt: t1.Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", t1), CreatedAt: t1.Format(time.RFC3339)},
		{Body: github.FormatReleaseMarker("implement", "W0", github.ReleaseReasonStaleReclaim, t2), CreatedAt: t2.Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "W2", "status::implement", t2), CreatedAt: t2.Format(time.RFC3339)},
	}
	winner, ok = github.ArbitrateClaimWinner(splitBrainTimeline, "implement", base, timeout)
	if !ok || winner.WorkerID != "W1" {
		t.Fatalf("split-brain test: W1 MUST remain sole winner after W2's late stale-reclaim(W0), got (%+v, %v)", winner, ok)
	}
	if github.IsClaimStale(splitBrainTimeline, base, timeout) {
		t.Fatal("split-brain timeline with fresh W1 must NOT be considered stale")
	}

	// 4. Stale expiry boundary (>= staleTimeout) and orphan detection.
	if !github.IsClaimStale(nil, base, timeout) {
		t.Fatal("empty comments (orphan claim label) must be stale")
	}
	freshClaim := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-29*time.Minute)), CreatedAt: base.Add(-29 * time.Minute).Format(time.RFC3339)},
	}
	if github.IsClaimStale(freshClaim, base, timeout) {
		t.Fatal("29m old claim with 30m timeout must NOT be stale")
	}
	exactExpiry := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-30*time.Minute)), CreatedAt: base.Add(-30 * time.Minute).Format(time.RFC3339)},
	}
	if !github.IsClaimStale(exactExpiry, base, timeout) {
		t.Fatal("30m old claim with 30m timeout (>=) must be stale")
	}
	if _, ok := github.ArbitrateClaimWinner(exactExpiry, "implement", base, timeout); ok {
		t.Fatal("expired claim must be filtered out by ArbitrateClaimWinner")
	}

	// 5. Released claim leaves no active winner (orphan label is stale).
	released := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-5*time.Minute)), CreatedAt: base.Add(-5 * time.Minute).Format(time.RFC3339)},
		{Body: github.FormatReleaseMarker("implement", "W1", github.ReleaseReasonDone, base.Add(-2*time.Minute)), CreatedAt: base.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	if !github.IsClaimStale(released, base, timeout) {
		t.Fatal("all-released timeline with leftover claim label must be stale/orphan")
	}
	if _, ok := github.ArbitrateClaimWinner(released, "implement", base, timeout); ok {
		t.Fatal("released claim must not win arbitration")
	}

	// 6. Recovery anchor resets all prior claims globally.
	recovered := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-10*time.Minute)), CreatedAt: base.Add(-10 * time.Minute).Format(time.RFC3339)},
		{Body: github.FormatRecoveryMarker("status::implement", base.Add(-5*time.Minute)), CreatedAt: base.Add(-5 * time.Minute).Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "W2", "status::implement", base.Add(-2*time.Minute)), CreatedAt: base.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	winner, ok = github.ArbitrateClaimWinner(recovered, "implement", base, timeout)
	if !ok || winner.WorkerID != "W2" {
		t.Fatalf("recovery anchor must reset prior claims so W2 wins, got (%+v, %v)", winner, ok)
	}
}

// threadSafeIssueSim simulates GitHub Issue labels + append-only comments under concurrent access.
type threadSafeIssueSim struct {
	mu           sync.Mutex
	labels       []string
	comments     []github.ReviewRecord
	onComment    func(body string, count int)
	onViewLabels func(viewCount int)
	viewCount    int
}

func (s *threadSafeIssueSim) executor() shared.CommandExecutor {
	return func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		if name != "gh" || len(args) < 2 {
			return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
		}
		switch args[0] + " " + args[1] {
		case "issue view":
			s.mu.Lock()
			s.viewCount++
			vc := s.viewCount
			lblObjs := make([]map[string]string, 0, len(s.labels))
			for _, l := range s.labels {
				lblObjs = append(lblObjs, map[string]string{"name": l})
			}
			commentsCopy := append([]github.ReviewRecord(nil), s.comments...)
			hook := s.onViewLabels
			s.mu.Unlock()
			if hook != nil {
				hook(vc)
			}
			raw, _ := json.Marshal(map[string]any{
				"number":   133,
				"state":    "OPEN",
				"labels":   lblObjs,
				"comments": commentsCopy,
			})
			return string(raw), "", nil
		case "issue comment":
			s.mu.Lock()
			s.comments = append(s.comments, github.ReviewRecord{
				Body:      stdin,
				CreatedAt: time.Now().UTC().Format(time.RFC3339),
			})
			cnt := len(s.comments)
			hook := s.onComment
			s.mu.Unlock()
			if hook != nil {
				hook(stdin, cnt)
			}
			return "", "", nil
		case "label create":
			return "", "", nil
		case "issue edit":
			s.mu.Lock()
			for i := 0; i < len(args); i++ {
				if args[i] == "--remove-label" && i+1 < len(args) {
					rem := args[i+1]
					filtered := s.labels[:0]
					for _, cur := range s.labels {
						if !strings.EqualFold(cur, rem) {
							filtered = append(filtered, cur)
						}
					}
					s.labels = filtered
				}
				if args[i] == "--add-label" && i+1 < len(args) {
					add := args[i+1]
					if !slices.ContainsFunc(s.labels, func(v string) bool { return strings.EqualFold(v, add) }) {
						s.labels = append(s.labels, add)
					}
				}
			}
			s.mu.Unlock()
			return "", "", nil
		}
		return "", "", errors.New("unexpected gh subcommand: " + strings.Join(args, " "))
	}
}

func (s *threadSafeIssueSim) snapshotLabels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.labels...)
}

func TestDataLabels_ClaimIssue_ConcurrentRaceStaleReclaimAndZombieRelease(t *testing.T) {
	_, cfg := setupTestRepo(t)
	timeout := 30 * time.Minute

	// 1. Concurrent two-worker same-role claim race: both read unclaimed issue simultaneously,
	// both post claim comments before either arbitrates -> exactly 1 winner, 1 ErrClaimLost,
	// claim::implement stays intact, and winner can cleanly release afterward.
	t.Run("two_workers_same_role_concurrent_race", func(t *testing.T) {
		var (
			readBarrier    sync.WaitGroup
			commentBarrier sync.WaitGroup
		)
		readBarrier.Add(2)
		commentBarrier.Add(2)

		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement},
			onViewLabels: func(viewCount int) {
				if viewCount <= 2 {
					readBarrier.Done()
					readBarrier.Wait()
				}
			},
			onComment: func(body string, _ int) {
				if _, ok := github.ParseClaimMarker(body); ok {
					commentBarrier.Done()
					commentBarrier.Wait()
				}
			},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		type outcome struct {
			worker string
			err    error
		}
		results := make(chan outcome, 2)
		for _, worker := range []string{"worker-1", "worker-2"} {
			go func(w string) {
				err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, w, github.LabelStatusImplement, timeout)
				results <- outcome{worker: w, err: err}
			}(worker)
		}

		var winners, losers []string
		for i := 0; i < 2; i++ {
			res := <-results
			switch {
			case res.err == nil:
				winners = append(winners, res.worker)
			case errors.Is(res.err, github.ErrClaimLost):
				losers = append(losers, res.worker)
			default:
				t.Fatalf("unexpected error for %s: %v", res.worker, res.err)
			}
		}
		if len(winners) != 1 || len(losers) != 1 {
			t.Fatalf("expected exactly 1 winner and 1 ErrClaimLost loser, got winners=%v losers=%v", winners, losers)
		}
		// Winner's claim::implement MUST remain intact (loser must not clobber it).
		gotLabels := sim.snapshotLabels()
		if !slices.Contains(gotLabels, github.LabelClaimImplement) || !slices.Contains(gotLabels, github.LabelStatusImplement) {
			t.Fatalf("winner's claim::implement must remain intact after race, got labels=%v", gotLabels)
		}

		// When the winner finishes and calls ReleaseClaim, claim::implement IS cleanly removed
		// while status::implement remains untouched.
		if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, winners[0], github.ReleaseReasonDone); err != nil {
			t.Fatalf("winner ReleaseClaim failed: %v", err)
		}
		gotLabels = sim.snapshotLabels()
		if slices.Contains(gotLabels, github.LabelClaimImplement) {
			t.Fatalf("expected winner ReleaseClaim to remove claim::implement, got %v", gotLabels)
		}
		if !slices.Contains(gotLabels, github.LabelStatusImplement) {
			t.Fatalf("ReleaseClaim must not alter status::implement, got %v", gotLabels)
		}
	})

	// 2. Concurrent stale-reclaim race against expired W0:
	// W1 and W2 both observe expired W0 concurrently; W2 posts stale-reclaim(W0) + claim(W2)
	// AFTER W1 posts claim(W1). W1 MUST remain sole winner and W2 MUST get ErrClaimLost.
	t.Run("concurrent_stale_reclaim_prevents_split_brain", func(t *testing.T) {
		type workerCtxKey struct{}
		expiredTime := time.Now().UTC().Add(-2 * time.Hour)
		w1ClaimPosted := make(chan struct{})
		w2ClaimPosted := make(chan struct{})
		var (
			onceW1 sync.Once
			onceW2 sync.Once
		)

		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
			comments: []github.ReviewRecord{
				{
					Body:      github.FormatClaimMarker(github.RoleImplement, "W0", github.LabelStatusImplement, expiredTime),
					CreatedAt: expiredTime.Format(time.RFC3339),
				},
			},
		}

		var initialReads sync.WaitGroup
		initialReads.Add(2)
		sim.onViewLabels = func(viewCount int) {
			if viewCount <= 2 {
				initialReads.Done()
				initialReads.Wait()
			}
		}

		restore := shared.SetCommandExecutor(func(ctx context.Context, cwd, stdin, name string, args ...string) (string, string, error) {
			if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "comment" {
				worker, _ := ctx.Value(workerCtxKey{}).(string)
				// Force W2's stale-reclaim(W0) and claim(W2) to land strictly AFTER W1's claim(W1).
				if worker == "W2" {
					<-w1ClaimPosted
				}
				out, errOut, err := sim.executor()(ctx, cwd, stdin, name, args...)
				if cm, ok := github.ParseClaimMarker(stdin); ok && cm.WorkerID == "W1" {
					onceW1.Do(func() { close(w1ClaimPosted) })
					// Hold W1 until W2 has also posted stale-reclaim(W0) + claim(W2) so both
					// workers arbitrate over the complete interleaved timeline.
					<-w2ClaimPosted
				}
				if cm, ok := github.ParseClaimMarker(stdin); ok && cm.WorkerID == "W2" {
					onceW2.Do(func() { close(w2ClaimPosted) })
				}
				return out, errOut, err
			}
			return sim.executor()(ctx, cwd, stdin, name, args...)
		})
		defer restore()

		var (
			errW1, errW2 error
			wg           sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			ctx := context.WithValue(context.Background(), workerCtxKey{}, "W1")
			errW1 = github.ClaimIssue(ctx, cfg, 133, github.RoleImplement, "W1", github.LabelStatusImplement, timeout)
		}()
		go func() {
			defer wg.Done()
			ctx := context.WithValue(context.Background(), workerCtxKey{}, "W2")
			errW2 = github.ClaimIssue(ctx, cfg, 133, github.RoleImplement, "W2", github.LabelStatusImplement, timeout)
		}()
		wg.Wait()

		if errW1 != nil {
			t.Fatalf("expected W1 to win stale-reclaim race, got error: %v", errW1)
		}
		if !errors.Is(errW2, github.ErrClaimLost) {
			t.Fatalf("expected W2 to lose with ErrClaimLost, got: %v", errW2)
		}
		gotLabels := sim.snapshotLabels()
		if !slices.Contains(gotLabels, github.LabelClaimImplement) {
			t.Fatalf("expected W1's claim::implement to stay intact, got %v", gotLabels)
		}
		// Verify exact interleaved comment order: claim(W0), stale-reclaim(W0), claim(W1), stale-reclaim(W0), claim(W2), release(W2, claim-lost).
		sim.mu.Lock()
		commentsCopy := append([]github.ReviewRecord(nil), sim.comments...)
		sim.mu.Unlock()
		if len(commentsCopy) < 5 {
			t.Fatalf("expected at least 5 timeline comments, got %d: %+v", len(commentsCopy), commentsCopy)
		}
		if rm, ok := github.ParseReleaseMarker(commentsCopy[3].Body); !ok || rm.WorkerID != "W0" || rm.Reason != github.ReleaseReasonStaleReclaim {
			t.Fatalf("expected W2's stale-reclaim(W0) after W1's claim at index 3, got %q", commentsCopy[3].Body)
		}
	})

	// 3. Active non-stale claim fails immediately with ErrAlreadyClaimed (zero writes).
	t.Run("active_non_stale_claim_returns_ErrAlreadyClaimed", func(t *testing.T) {
		recent := time.Now().UTC().Add(-5 * time.Minute)
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
			comments: []github.ReviewRecord{
				{
					Body:      github.FormatClaimMarker(github.RoleImplement, "W-active", github.LabelStatusImplement, recent),
					CreatedAt: recent.Format(time.RFC3339),
				},
			},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W-new", github.LabelStatusImplement, timeout)
		if !errors.Is(err, github.ErrAlreadyClaimed) {
			t.Fatalf("expected ErrAlreadyClaimed, got: %v", err)
		}
		if len(sim.comments) != 1 {
			t.Fatalf("ErrAlreadyClaimed must not post any comments, got %d", len(sim.comments))
		}
	})

	// 4. Orphan claim::implement label (no claim comments) is detected as stale and recovered.
	t.Run("orphan_claim_label_recovered", func(t *testing.T) {
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W-recover", github.LabelStatusImplement, timeout); err != nil {
			t.Fatalf("orphan claim recovery failed: %v", err)
		}
		if len(sim.comments) != 2 {
			t.Fatalf("expected stale-reclaim + claim comments, got %d: %+v", len(sim.comments), sim.comments)
		}
		if rm, ok := github.ParseReleaseMarker(sim.comments[0].Body); !ok || rm.Reason != github.ReleaseReasonStaleReclaim {
			t.Fatalf("expected stale-reclaim marker first, got %q", sim.comments[0].Body)
		}
		if !slices.Contains(sim.snapshotLabels(), github.LabelClaimImplement) {
			t.Fatalf("expected claim::implement present after orphan recovery, got %v", sim.snapshotLabels())
		}
	})

	// 5. Late zombie worker calling ReleaseClaim after a newer worker reclaimed MUST NOT strip claim::implement.
	t.Run("late_zombie_release_does_not_strip_new_winner_label", func(t *testing.T) {
		expired := time.Now().UTC().Add(-2 * time.Hour)
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
			comments: []github.ReviewRecord{
				{
					Body:      github.FormatClaimMarker(github.RoleImplement, "W-zombie", github.LabelStatusImplement, expired),
					CreatedAt: expired.Format(time.RFC3339),
				},
			},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		// W-fresh reclaims expired W-zombie.
		if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W-fresh", github.LabelStatusImplement, timeout); err != nil {
			t.Fatalf("W-fresh reclaim failed: %v", err)
		}

		// Late W-zombie wakes up and calls ReleaseClaim -> must post release(W-zombie)
		// but MUST NOT remove claim::implement because W-fresh is the active winner!
		if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, "W-zombie", github.ReleaseReasonError); err != nil {
			t.Fatalf("late zombie ReleaseClaim failed: %v", err)
		}
		if !slices.Contains(sim.snapshotLabels(), github.LabelClaimImplement) {
			t.Fatalf("late zombie ReleaseClaim stripped W-fresh's claim::implement! labels=%v", sim.snapshotLabels())
		}

		// When W-fresh later releases its own claim, claim::implement IS cleanly removed.
		if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, "W-fresh", github.ReleaseReasonDone); err != nil {
			t.Fatalf("W-fresh ReleaseClaim failed: %v", err)
		}
		if slices.Contains(sim.snapshotLabels(), github.LabelClaimImplement) {
			t.Fatalf("expected W-fresh ReleaseClaim to remove claim::implement, got %v", sim.snapshotLabels())
		}
		if !slices.Contains(sim.snapshotLabels(), github.LabelStatusImplement) {
			t.Fatalf("expected status::implement preserved, got %v", sim.snapshotLabels())
		}
	})

	// 6. Expected status mismatch fails fast with zero writes.
	t.Run("status_mismatch_fails_fast", func(t *testing.T) {
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusDesign},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W1", github.LabelStatusImplement, timeout); err == nil {
			t.Fatal("expected status mismatch to fail")
		}
		if len(sim.comments) != 0 {
			t.Fatalf("expected zero comments on status mismatch, got %d", len(sim.comments))
		}
	})
}

func TestDataLabels_HTTP2_TransitionClaimAndRelease(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu         sync.Mutex
		repoLabels = map[string]string{
			"status::design":    "LA_design",
			"status::implement": "LA_impl",
			"status::human":     "LA_human",
			"claim::implement":  "LA_claim_impl",
		}
		issueLabels   = []string{"status::design"}
		issueComments []map[string]any
	)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			issueComments = append(issueComments, map[string]any{
				"body":      body.Body,
				"createdAt": time.Now().UTC().Format(time.RFC3339),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()

			if strings.Contains(req.Query, "addLabelsToLabelable") || strings.Contains(req.Query, "removeLabelsFromLabelable") {
				idToName := make(map[string]string, len(repoLabels))
				for name, id := range repoLabels {
					idToName[id] = name
				}
				toSlice := func(v any) []string {
					arr, _ := v.([]any)
					out := make([]string, 0, len(arr))
					for _, x := range arr {
						if s, ok := x.(string); ok {
							out = append(out, s)
						}
					}
					return out
				}
				remSet := map[string]bool{}
				for _, id := range toSlice(req.Variables["removeIds"]) {
					remSet[idToName[id]] = true
				}
				filtered := issueLabels[:0]
				for _, cur := range issueLabels {
					if !remSet[strings.ToLower(cur)] {
						filtered = append(filtered, cur)
					}
				}
				for _, id := range toSlice(req.Variables["addIds"]) {
					name := idToName[id]
					if name != "" && !slices.Contains(filtered, name) {
						filtered = append(filtered, name)
					}
				}
				issueLabels = filtered
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"addLabelsToLabelable":      map[string]any{"clientMutationId": nil},
						"removeLabelsFromLabelable": map[string]any{"clientMutationId": nil},
					},
				})
				return
			}

			lblNodes := make([]map[string]any, 0, len(issueLabels))
			for _, name := range issueLabels {
				lblNodes = append(lblNodes, map[string]any{
					"id":   repoLabels[strings.ToLower(name)],
					"name": name,
				})
			}
			repoMap := map[string]any{
				"issue": map[string]any{
					"id":       "I_133",
					"number":   133,
					"title":    "HTTP2 Data test",
					"state":    "OPEN",
					"labels":   map[string]any{"nodes": lblNodes},
					"comments": map[string]any{"nodes": append([]map[string]any(nil), issueComments...)},
				},
			}
			for i := 0; i < 4; i++ {
				key := "lbl" + strconv.Itoa(i)
				if name, ok := req.Variables[key].(string); ok {
					if id, exists := repoLabels[strings.ToLower(name)]; exists {
						repoMap[key] = map[string]any{"id": id, "name": name}
					} else {
						repoMap[key] = nil
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"repository": repoMap},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GH_REPO", "AwayerCode/Andon")

	// Transition design -> implement over HTTP/2 GraphQL.
	if _, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusImplement, true); err != nil {
		t.Fatalf("HTTP2 TransitionStatus failed: %v", err)
	}
	// Claim as W1 over HTTP/2 GraphQL + REST comments.
	if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W1", github.LabelStatusImplement, 30*time.Minute); err != nil {
		t.Fatalf("HTTP2 ClaimIssue failed: %v", err)
	}
	// Release as W1 over HTTP/2.
	if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, "W1", github.ReleaseReasonDone); err != nil {
		t.Fatalf("HTTP2 ReleaseClaim failed: %v", err)
	}
	// Escalate and recover over HTTP/2.
	if err := github.EscalateToHuman(context.Background(), cfg, 133, "blocked on spec"); err != nil {
		t.Fatalf("HTTP2 EscalateToHuman failed: %v", err)
	}
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusImplement); err != nil {
		t.Fatalf("HTTP2 RecoverFromHuman failed: %v", err)
	}

	mu.Lock()
	finalLabels := append([]string(nil), issueLabels...)
	commentCount := len(issueComments)
	mu.Unlock()
	if !slices.Contains(finalLabels, github.LabelStatusImplement) || slices.Contains(finalLabels, github.LabelStatusHuman) || slices.Contains(finalLabels, github.LabelClaimImplement) {
		t.Fatalf("unexpected final labels after HTTP/2 lifecycle: %v", finalLabels)
	}
	if commentCount != 4 {
		t.Fatalf("expected 4 lifecycle comments (claim, release, escalate, recovery), got %d", commentCount)
	}
	_ = fmt.Sprint(finalLabels)
}
