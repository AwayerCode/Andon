package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// Canonical mutually exclusive pipeline Issue labels for Task.state (task::*)
// and Task.stage + Stage.state (stage::<name>::<pending|waiting|running|error>).
const (
	LabelTaskReady      = "task::ready"
	LabelTaskInProgress = "task::in-progress"
	LabelTaskDone       = "task::done"

	StageStatePending = "pending"
	StageStateWaiting = "waiting"
	StageStateRunning = "running"
	StageStateError   = "error"

	LabelStageDesignPending    = "stage::design::pending"
	LabelStageDesignWaiting    = "stage::design::waiting"
	LabelStageDesignRunning    = "stage::design::running"
	LabelStageDesignError      = "stage::design::error"
	LabelStageImplementPending = "stage::implement::pending"
	LabelStageImplementWaiting = "stage::implement::waiting"
	LabelStageImplementRunning = "stage::implement::running"
	LabelStageImplementError   = "stage::implement::error"
	LabelStageVerifyPending    = "stage::verify::pending"
	LabelStageVerifyWaiting    = "stage::verify::waiting"
	LabelStageVerifyRunning    = "stage::verify::running"
	LabelStageVerifyError      = "stage::verify::error"
)

// TaskLabels lists all canonical task::* labels in lifecycle order.
var TaskLabels = []string{
	LabelTaskReady,
	LabelTaskInProgress,
	LabelTaskDone,
}

// StageStateNames lists all canonical stage state suffixes in stage::<name>::<state>.
var StageStateNames = []string{
	StageStatePending,
	StageStateWaiting,
	StageStateRunning,
	StageStateError,
}

// LabelSpec describes the GitHub metadata for a canonical pipeline label.
type LabelSpec struct {
	Name        string
	Color       string
	Description string
}

var taskLabelSpecs = map[string]LabelSpec{
	LabelTaskReady:      {Name: LabelTaskReady, Color: "0E8A16", Description: "Andon pipeline task is ready"},
	LabelTaskInProgress: {Name: LabelTaskInProgress, Color: "1D76DB", Description: "Andon pipeline task is in progress"},
	LabelTaskDone:       {Name: LabelTaskDone, Color: "5319E7", Description: "Andon pipeline task is done"},
}

var stageStateColors = map[string]string{
	StageStatePending: "0E8A16",
	StageStateWaiting: "FBCA04",
	StageStateRunning: "1D76DB",
	StageStateError:   "B60205",
}

// StageLabel formats a canonical stage::<name>::<state> label, or returns "" if either part is invalid.
func StageLabel(stageName, stageState string) string {
	slug := strings.ToLower(strings.TrimSpace(stageName))
	st := strings.ToLower(strings.TrimSpace(stageState))
	if !isValidStageSlug(slug) || !slices.Contains(StageStateNames, st) {
		return ""
	}
	return "stage::" + slug + "::" + st
}

// PipelineLabelSpec returns the GitHub label metadata for a valid task::* or stage::<name>::<state> label.
func PipelineLabelSpec(label string) (LabelSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if spec, ok := taskLabelSpecs[norm]; ok {
		return spec, true
	}
	if slug, st, ok := ParseStageLabelParts(norm); ok {
		color := stageStateColors[st]
		if color == "" {
			color = "7057FF"
		}
		return LabelSpec{
			Name:        "stage::" + slug + "::" + st,
			Color:       color,
			Description: fmt.Sprintf("Andon pipeline stage %s (%s)", titleCaseStageSlug(slug), st),
		}, true
	}
	return LabelSpec{}, false
}

func isValidStageSlug(slug string) bool {
	if len(slug) == 0 || slug == "done" {
		return false
	}
	if slug[0] < 'a' || slug[0] > 'z' {
		return false
	}
	for i := 1; i < len(slug); i++ {
		c := slug[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func titleCaseStageSlug(slug string) string {
	parts := strings.Split(slug, "-")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		out = append(out, strings.ToUpper(p[:1])+p[1:])
	}
	if len(out) == 0 {
		return slug
	}
	return strings.Join(out, " ")
}

// HasTaskPrefix reports whether label belongs to the task::* namespace.
func HasTaskPrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "task::")
}

// HasStagePrefix reports whether label belongs to the stage::* namespace.
func HasStagePrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "stage::")
}

// CanonicalTaskLabel returns the canonical task::* constant if label is valid.
func CanonicalTaskLabel(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if slices.Contains(TaskLabels, norm) {
		return norm, true
	}
	return "", false
}

// ParseStageLabelParts extracts the normalized stage slug and stage state from a canonical
// stage::<name>::<pending|waiting|running|error> label.
func ParseStageLabelParts(label string) (stageName, stageState string, ok bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if !strings.HasPrefix(norm, "stage::") {
		return "", "", false
	}
	rest := strings.TrimPrefix(norm, "stage::")
	parts := strings.Split(rest, "::")
	if len(parts) != 2 {
		return "", "", false
	}
	slug, st := parts[0], parts[1]
	if !isValidStageSlug(slug) || !slices.Contains(StageStateNames, st) {
		return "", "", false
	}
	return slug, st, true
}

// CanonicalStageLabel returns the normalized stage::<name>::<state> label if valid.
func CanonicalStageLabel(label string) (string, bool) {
	slug, st, ok := ParseStageLabelParts(label)
	if !ok {
		return "", false
	}
	return "stage::" + slug + "::" + st, true
}

// IsTaskLabel reports whether label is a canonical task::* label.
func IsTaskLabel(label string) bool {
	_, ok := CanonicalTaskLabel(label)
	return ok
}

// IsStageLabel reports whether label is a canonical stage::<name>::<state> label.
func IsStageLabel(label string) bool {
	_, ok := CanonicalStageLabel(label)
	return ok
}

// IsPipelineLabel reports whether label is a canonical task::* or stage::<name>::<state> label.
func IsPipelineLabel(label string) bool {
	return IsTaskLabel(label) || IsStageLabel(label)
}

// HasPipelineLabels reports whether any label in labels uses the task::* or stage::* prefix.
func HasPipelineLabels(labels []string) bool {
	for _, l := range labels {
		if HasTaskPrefix(l) || HasStagePrefix(l) {
			return true
		}
	}
	return false
}

// PipelineLabelState holds parsed task::* and stage::* labels from an Issue.
type PipelineLabelState struct {
	State         string   `json:"state,omitempty"`
	Stage         string   `json:"stage,omitempty"`
	States        []string `json:"states,omitempty"`
	Stages        []string `json:"stages,omitempty"`
	InvalidLabels []string `json:"invalidLabels,omitempty"`
}

// HasAny reports whether the Issue carries any task::* or stage::* label (valid or invalid).
func (s PipelineLabelState) HasAny() bool {
	return len(s.States) > 0 || len(s.Stages) > 0 || len(s.InvalidLabels) > 0
}

// Valid reports whether the Issue carries a valid, mutually exclusive (task::*, stage::*) configuration.
func (s PipelineLabelState) Valid() bool {
	return s.HasAny() && s.ValidationError() == ""
}

// ValidationError returns a human-readable integrity error for an enrolled pipeline Issue,
// or an empty string if the labels are valid or not enrolled in the pipeline.
func (s PipelineLabelState) ValidationError() string {
	if !s.HasAny() {
		return ""
	}
	if len(s.InvalidLabels) > 0 {
		return fmt.Sprintf("unknown pipeline label(s): %s", strings.Join(s.InvalidLabels, ", "))
	}
	if len(s.States) == 0 {
		return "missing task::* label"
	}
	if len(s.States) > 1 {
		return fmt.Sprintf("conflicting task::* labels: %s", strings.Join(s.States, ", "))
	}
	if s.State == LabelTaskDone {
		if len(s.Stages) > 0 {
			return fmt.Sprintf("mismatched terminal labels: %s cannot coexist with %s", LabelTaskDone, strings.Join(s.Stages, ", "))
		}
		return ""
	}
	if len(s.Stages) == 0 {
		return "missing stage::* label"
	}
	if len(s.Stages) > 1 {
		return fmt.Sprintf("conflicting stage::* labels: %s", strings.Join(s.Stages, ", "))
	}
	return ""
}

// ParsePipelineLabels inspects Issue label names and extracts task::* and stage::* dimensions.
func ParsePipelineLabels(labels []string) PipelineLabelState {
	var parsed PipelineLabelState
	seenInvalid := make(map[string]bool)

	for _, raw := range labels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if canon, ok := CanonicalTaskLabel(trimmed); ok {
			if !slices.Contains(parsed.States, canon) {
				parsed.States = append(parsed.States, canon)
			}
			continue
		}
		if canon, ok := CanonicalStageLabel(trimmed); ok {
			if !slices.Contains(parsed.Stages, canon) {
				parsed.Stages = append(parsed.Stages, canon)
			}
			continue
		}
		if HasTaskPrefix(trimmed) || HasStagePrefix(trimmed) {
			key := strings.ToLower(trimmed)
			if !seenInvalid[key] {
				seenInvalid[key] = true
				parsed.InvalidLabels = append(parsed.InvalidLabels, trimmed)
			}
		}
	}

	if len(parsed.States) == 1 {
		parsed.State = parsed.States[0]
	}
	if len(parsed.Stages) == 1 {
		parsed.Stage = parsed.Stages[0]
	}
	return parsed
}

// LabelTransitionPlan describes the exact atomic label diff for a GitHub Issue.
type LabelTransitionPlan struct {
	IssueNumber int      `json:"issue,omitempty"`
	Add         []string `json:"add,omitempty"`
	Remove      []string `json:"remove,omitempty"`
	State       string   `json:"state,omitempty"`
	Stage       string   `json:"stage,omitempty"`
}

// IsNoop reports whether applying this plan requires zero GitHub label mutations.
func (p LabelTransitionPlan) IsNoop() bool {
	return len(p.Add) == 0 && len(p.Remove) == 0
}

// EditArgs builds the `gh issue edit` argument slice for this transition plan.
func (p LabelTransitionPlan) EditArgs() []string {
	if p.IsNoop() {
		return nil
	}
	args := []string{"issue", "edit", strconv.Itoa(p.IssueNumber)}
	for _, r := range p.Remove {
		args = append(args, "--remove-label", r)
	}
	for _, a := range p.Add {
		args = append(args, "--add-label", a)
	}
	return args
}

// PlanIssueLabelTransition computes the exact mutually exclusive `--remove-label` and `--add-label`
// diff needed to set newState (task::*) and/or newStage (stage::<name>::<state>) on an Issue.
// Passing "" preserves that dimension, except when newState == task::done, which atomically removes
// all stage::* labels so task::done never coexists with any stage::* label.
func PlanIssueLabelTransition(issueNum int, currentLabels []string, newState, newStage string) (LabelTransitionPlan, error) {
	if newState != "" {
		canon, ok := CanonicalTaskLabel(newState)
		if !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid task label %q (expected one of: %s)", newState, strings.Join(TaskLabels, ", "))
		}
		newState = canon
	}
	if newStage != "" {
		canon, ok := CanonicalStageLabel(newStage)
		if !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid stage label %q (expected stage::<name>::<%s>)", newStage, strings.Join(StageStateNames, "|"))
		}
		newStage = canon
	}

	parsed := ParsePipelineLabels(currentLabels)
	effectiveState := newState
	if effectiveState == "" {
		effectiveState = parsed.State
	}
	if effectiveState == LabelTaskDone && newStage != "" {
		return LabelTransitionPlan{}, fmt.Errorf("invalid label transition: %s cannot coexist with %s", LabelTaskDone, newStage)
	}

	clearStages := newState == LabelTaskDone
	plan := LabelTransitionPlan{
		IssueNumber: issueNum,
		State:       effectiveState,
		Stage:       newStage,
	}
	if clearStages {
		plan.Stage = ""
	} else if plan.Stage == "" {
		plan.Stage = parsed.Stage
	}
	if newState == "" && newStage == "" {
		return plan, nil
	}

	hasTargetState := false
	hasTargetStage := false
	seenRemove := make(map[string]bool)

	for _, raw := range currentLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if newState != "" && HasTaskPrefix(trimmed) {
			if lower == newState {
				hasTargetState = true
			} else if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		}
		if clearStages && HasStagePrefix(trimmed) {
			if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		} else if newStage != "" && HasStagePrefix(trimmed) {
			if lower == newStage {
				hasTargetStage = true
			} else if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		}
	}

	if newState != "" && !hasTargetState {
		plan.Add = append(plan.Add, newState)
	}
	if !clearStages && newStage != "" && !hasTargetStage {
		plan.Add = append(plan.Add, newStage)
	}
	return plan, nil
}

// EnsurePipelineLabels idempotently creates any canonical task::* / stage::* labels present in labels
// on the target GitHub repository (via HTTP/2 REST in production or `gh label create --force` fallback).
func EnsurePipelineLabels(ctx context.Context, repoRoot string, labels []string) error {
	specs := collectPipelineLabelSpecs(labels)
	if len(specs) == 0 {
		return nil
	}
	if target, ok := resolveGitHubTarget(ctx, repoRoot); ok {
		_, err := ensurePipelineLabelsHTTP(ctx, target, specs)
		return err
	}
	for _, spec := range specs {
		if _, _, err := shared.RunCommand(ctx, repoRoot, "gh",
			"label", "create", spec.Name,
			"--force",
			"--color", spec.Color,
			"--description", spec.Description); err != nil {
			return fmt.Errorf("failed to ensure repository label %q: %w", spec.Name, err)
		}
	}
	return nil
}

func collectPipelineLabelSpecs(labels []string) []LabelSpec {
	seen := make(map[string]bool)
	specs := make([]LabelSpec, 0, len(labels))
	for _, raw := range labels {
		spec, ok := PipelineLabelSpec(raw)
		if !ok || seen[spec.Name] {
			continue
		}
		seen[spec.Name] = true
		specs = append(specs, spec)
	}
	return specs
}

func ensurePipelineLabelsHTTP(ctx context.Context, target githubTarget, specs []LabelSpec) (map[string]string, error) {
	type labelResp struct {
		NodeID string `json:"node_id"`
		Name   string `json:"name"`
	}
	type ensureResult struct {
		name   string
		nodeID string
		err    error
	}
	results := shared.RunWithConcurrency(specs, 4, func(spec LabelSpec) ensureResult {
		var out labelResp
		createBody := map[string]string{
			"name":        spec.Name,
			"color":       spec.Color,
			"description": spec.Description,
		}
		createPath := fmt.Sprintf("/repos/%s/%s/labels", url.PathEscape(target.owner), url.PathEscape(target.repo))
		_, err := target.doREST(ctx, http.MethodPost, createPath, createBody, &out)
		if err == nil {
			return ensureResult{name: strings.ToLower(spec.Name), nodeID: out.NodeID}
		}
		var apiErr *httpAPIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity {
			patchBody := map[string]string{
				"new_name":    spec.Name,
				"color":       spec.Color,
				"description": spec.Description,
			}
			patchPath := fmt.Sprintf("/repos/%s/%s/labels/%s", url.PathEscape(target.owner), url.PathEscape(target.repo), url.PathEscape(spec.Name))
			if _, patchErr := target.doREST(ctx, http.MethodPatch, patchPath, patchBody, &out); patchErr == nil {
				return ensureResult{name: strings.ToLower(spec.Name), nodeID: out.NodeID}
			}
		}
		return ensureResult{err: fmt.Errorf("failed to ensure repository label %q: %w", spec.Name, err)}
	})

	nodeIDs := make(map[string]string, len(results))
	for _, res := range results {
		if res.err != nil {
			return nil, res.err
		}
		if res.nodeID != "" {
			nodeIDs[res.name] = res.nodeID
		}
	}
	return nodeIDs, nil
}

// SetIssueLabels fetches the Issue's current labels and applies an optimistic atomic label
// transition, creating missing canonical labels only if required. Passing "" for newState or
// newStage preserves that dimension.
func SetIssueLabels(ctx context.Context, cfg *shared.Config, issueNum int, newState, newStage string) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if newState != "" {
		if _, ok := CanonicalTaskLabel(newState); !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid task label %q (expected one of: %s)", newState, strings.Join(TaskLabels, ", "))
		}
	}
	if newStage != "" {
		if _, ok := CanonicalStageLabel(newStage); !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid stage label %q (expected stage::<name>::<%s>)", newStage, strings.Join(StageStateNames, "|"))
		}
	}
	if strings.EqualFold(strings.TrimSpace(newState), LabelTaskDone) && newStage != "" {
		return LabelTransitionPlan{}, fmt.Errorf("invalid label transition: %s cannot coexist with %s", LabelTaskDone, newStage)
	}
	if newState == "" && newStage == "" {
		return LabelTransitionPlan{IssueNumber: issueNum}, nil
	}

	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		var lookupTargets []string
		if canon, ok := CanonicalTaskLabel(newState); ok {
			lookupTargets = append(lookupTargets, canon)
		}
		if canon, ok := CanonicalStageLabel(newStage); ok {
			lookupTargets = append(lookupTargets, canon)
		}
		state, err := fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, lookupTargets)
		if err != nil {
			return LabelTransitionPlan{}, err
		}
		plan, err := PlanIssueLabelTransition(issueNum, state.currentLabels, newState, newStage)
		if err != nil {
			return LabelTransitionPlan{}, err
		}
		if plan.IsNoop() {
			return plan, nil
		}
		if err := applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs); err != nil {
			return plan, err
		}
		return plan, nil
	}

	info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
		"issue", "view", strconv.Itoa(issueNum), "--json", "labels")
	if err != nil {
		return LabelTransitionPlan{}, err
	}
	return SetIssueLabelsWithCurrent(ctx, cfg, issueNum, extractLabelNames(info.Labels), newState, newStage)
}

// SetIssueLabelsWithCurrent applies a mutually exclusive task::*/stage::* label transition using an
// already-fetched snapshot of the Issue's current labels.
func SetIssueLabelsWithCurrent(ctx context.Context, cfg *shared.Config, issueNum int, currentLabels []string, newState, newStage string) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	plan, err := PlanIssueLabelTransition(issueNum, currentLabels, newState, newStage)
	if err != nil {
		return LabelTransitionPlan{}, err
	}
	if plan.IsNoop() {
		return plan, nil
	}
	if err := applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan); err != nil {
		return plan, err
	}
	return plan, nil
}

func applyLabelTransitionPlan(ctx context.Context, repoRoot string, plan LabelTransitionPlan) error {
	if plan.IsNoop() {
		return nil
	}
	if target, ok := resolveGitHubTarget(ctx, repoRoot); ok {
		state, err := fetchIssueAndLabelIDsHTTP(ctx, target, plan.IssueNumber, plan.Add)
		if err != nil {
			return err
		}
		return applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs)
	}

	_, _, err := shared.RunCommand(ctx, repoRoot, "gh", plan.EditArgs()...)
	if err == nil {
		return nil
	}
	if len(plan.Add) > 0 && isMissingLabelError(err) {
		if ensureErr := EnsurePipelineLabels(ctx, repoRoot, plan.Add); ensureErr != nil {
			return ensureErr
		}
		_, _, retryErr := shared.RunCommand(ctx, repoRoot, "gh", plan.EditArgs()...)
		return retryErr
	}
	return err
}

type graphQLLabelNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type issueLabelLookupState struct {
	issueID       string
	currentLabels []string
	issueLabelIDs map[string]string
	repoLabelIDs  map[string]string
}

func fetchIssueAndLabelIDsHTTP(ctx context.Context, target githubTarget, issueNum int, repoLabels []string) (issueLabelLookupState, error) {
	var b strings.Builder
	vars := map[string]any{
		"owner":  target.owner,
		"name":   target.repo,
		"number": issueNum,
	}
	b.WriteString("query($owner: String!, $name: String!, $number: Int!")
	for i := range repoLabels {
		fmt.Fprintf(&b, ", $lbl%d: String!", i)
		vars[fmt.Sprintf("lbl%d", i)] = repoLabels[i]
	}
	b.WriteString(") {\n  repository(owner: $owner, name: $name) {\n")
	b.WriteString("    issue(number: $number) {\n      id\n      labels(first: 100) {\n        nodes {\n          id\n          name\n        }\n      }\n    }\n")
	for i := range repoLabels {
		fmt.Fprintf(&b, "    lbl%d: label(name: $lbl%d) { id name }\n", i, i)
	}
	b.WriteString("  }\n}")

	var raw struct {
		Repository map[string]json.RawMessage `json:"repository"`
	}
	if err := target.doGraphQL(ctx, b.String(), vars, &raw, true); err != nil {
		return issueLabelLookupState{}, err
	}
	if raw.Repository == nil {
		return issueLabelLookupState{}, fmt.Errorf("GitHub repository %s/%s not found", target.owner, target.repo)
	}
	issueRaw := raw.Repository["issue"]
	if len(issueRaw) == 0 || string(issueRaw) == "null" {
		return issueLabelLookupState{}, fmt.Errorf("GitHub issue #%d not found", issueNum)
	}
	var issueObj struct {
		ID     string `json:"id"`
		Labels struct {
			Nodes []graphQLLabelNode `json:"nodes"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(issueRaw, &issueObj); err != nil {
		return issueLabelLookupState{}, fmt.Errorf("failed to decode GraphQL issue labels: %w", err)
	}
	if issueObj.ID == "" {
		return issueLabelLookupState{}, fmt.Errorf("GitHub issue #%d missing GraphQL node id", issueNum)
	}

	state := issueLabelLookupState{
		issueID:       issueObj.ID,
		currentLabels: make([]string, 0, len(issueObj.Labels.Nodes)),
		issueLabelIDs: make(map[string]string, len(issueObj.Labels.Nodes)),
		repoLabelIDs:  make(map[string]string, len(repoLabels)),
	}
	for _, lbl := range issueObj.Labels.Nodes {
		state.currentLabels = append(state.currentLabels, lbl.Name)
		if lbl.ID != "" {
			state.issueLabelIDs[strings.ToLower(lbl.Name)] = lbl.ID
		}
	}
	for i, name := range repoLabels {
		aliasRaw := raw.Repository[fmt.Sprintf("lbl%d", i)]
		if len(aliasRaw) == 0 || string(aliasRaw) == "null" {
			continue
		}
		var node graphQLLabelNode
		if err := json.Unmarshal(aliasRaw, &node); err == nil && node.ID != "" {
			key := strings.ToLower(node.Name)
			if key == "" {
				key = strings.ToLower(name)
			}
			state.repoLabelIDs[key] = node.ID
			state.repoLabelIDs[strings.ToLower(name)] = node.ID
		}
	}
	return state, nil
}

func applyLabelTransitionPlanHTTP(ctx context.Context, target githubTarget, plan LabelTransitionPlan, issueID string, issueLabelIDs, repoLabelIDs map[string]string) error {
	if repoLabelIDs == nil {
		repoLabelIDs = make(map[string]string)
	}
	var missing []string
	for _, add := range plan.Add {
		if repoLabelIDs[strings.ToLower(add)] == "" {
			missing = append(missing, add)
		}
	}
	alreadyEnsured := false
	if len(missing) > 0 {
		alreadyEnsured = true
		specs := collectPipelineLabelSpecs(missing)
		if len(specs) > 0 {
			createdIDs, err := ensurePipelineLabelsHTTP(ctx, target, specs)
			if err != nil {
				return err
			}
			for k, v := range createdIDs {
				repoLabelIDs[k] = v
			}
		}
		var stillMissing []string
		for _, m := range missing {
			if repoLabelIDs[strings.ToLower(m)] == "" {
				stillMissing = append(stillMissing, m)
			}
		}
		if len(stillMissing) > 0 {
			refreshed, err := fetchIssueAndLabelIDsHTTP(ctx, target, plan.IssueNumber, stillMissing)
			if err != nil {
				return err
			}
			for k, v := range refreshed.repoLabelIDs {
				repoLabelIDs[k] = v
			}
		}
	}

	executeMutation := func() error {
		var addIDs []string
		for _, add := range plan.Add {
			if id := repoLabelIDs[strings.ToLower(add)]; id != "" {
				addIDs = append(addIDs, id)
			} else {
				return &httpAPIError{StatusCode: http.StatusUnprocessableEntity, Message: fmt.Sprintf("label %q not found", add)}
			}
		}
		var removeIDs []string
		for _, rem := range plan.Remove {
			if id := issueLabelIDs[strings.ToLower(rem)]; id != "" {
				removeIDs = append(removeIDs, id)
			}
		}
		if len(addIDs) == 0 && len(removeIDs) == 0 {
			return nil
		}

		vars := map[string]any{"issueId": issueID}
		var sigParts, bodyParts []string
		sigParts = append(sigParts, "$issueId: ID!")
		if len(addIDs) > 0 {
			sigParts = append(sigParts, "$addIds: [ID!]!")
			vars["addIds"] = addIDs
			bodyParts = append(bodyParts, "  addLabelsToLabelable(input: {labelableId: $issueId, labelIds: $addIds}) { clientMutationId }")
		}
		if len(removeIDs) > 0 {
			sigParts = append(sigParts, "$removeIds: [ID!]!")
			vars["removeIds"] = removeIDs
			bodyParts = append(bodyParts, "  removeLabelsFromLabelable(input: {labelableId: $issueId, labelIds: $removeIds}) { clientMutationId }")
		}
		mutation := fmt.Sprintf("mutation(%s) {\n%s\n}", strings.Join(sigParts, ", "), strings.Join(bodyParts, "\n"))
		return target.doGraphQL(ctx, mutation, vars, nil, false)
	}

	err := executeMutation()
	if err == nil {
		return nil
	}
	if !alreadyEnsured && len(plan.Add) > 0 && isMissingLabelError(err) {
		specs := collectPipelineLabelSpecs(plan.Add)
		if len(specs) > 0 {
			createdIDs, ensureErr := ensurePipelineLabelsHTTP(ctx, target, specs)
			if ensureErr != nil {
				return ensureErr
			}
			for k, v := range createdIDs {
				repoLabelIDs[k] = v
			}
		}
		return executeMutation()
	}
	return err
}

var (
	nonLabelNotFoundRe = regexp.MustCompile(`(?i)\b(?:could not resolve to an issue|issue\s+(?:#?\d+\s+)?not\s+found|pull\s+request\s+(?:#?\d+\s+)?not\s+found|repository\s+not\s+found)\b`)
	quotedNotFoundRe   = regexp.MustCompile(`(?i)['"][^'"]+['"]\s+not\s+found`)
)

func isMissingLabelError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *httpAPIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity {
		return true
	}
	msg := strings.ToLower(err.Error())
	if nonLabelNotFoundRe.MatchString(msg) {
		return false
	}
	for _, needle := range []string{
		"could not add label",
		"could not resolve to a label",
		"unknown label",
		"missing label",
		"422",
		"unprocessable",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	if strings.Contains(msg, "label") && (strings.Contains(msg, "not found") || strings.Contains(msg, "does not exist")) {
		return true
	}
	return quotedNotFoundRe.MatchString(msg)
}

// mergeCreateIssueLabels combines user-specified labels with initialized pipeline labels,
// enforcing mutual exclusion for any mutated task::*/stage::* dimension and deduplicating case-insensitively.
func mergeCreateIssueLabels(userLabels []string, targetState, targetStage string) []string {
	out := make([]string, 0, len(userLabels)+2)
	seen := make(map[string]bool)
	clearStages := targetState == LabelTaskDone

	for _, raw := range userLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if targetState != "" && HasTaskPrefix(trimmed) {
			continue
		}
		if (clearStages || targetStage != "") && HasStagePrefix(trimmed) {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	if targetState != "" && !seen[targetState] {
		seen[targetState] = true
		out = append(out, targetState)
	}
	if !clearStages && targetStage != "" && !seen[targetStage] {
		seen[targetStage] = true
		out = append(out, targetStage)
	}
	return out
}

func attachLabelTransitionJSON(payload map[string]any, plan LabelTransitionPlan) {
	if plan.IsNoop() {
		return
	}
	payload["labelTransition"] = plan
	if len(plan.Add) > 0 {
		payload["labelsAdded"] = plan.Add
	}
	if len(plan.Remove) > 0 {
		payload["labelsRemoved"] = plan.Remove
	}
	if plan.State != "" {
		payload["state"] = plan.State
	}
	if plan.Stage != "" {
		payload["stage"] = plan.Stage
	}
}
