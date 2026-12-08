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
	"sort"
	"strconv"
	"strings"
	"time"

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
	Status      string   `json:"status,omitempty"`
	Claim       string   `json:"claim,omitempty"`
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
		if ensureErr := ensureLabelSpecs(ctx, repoRoot, collectAnyLabelSpecs(plan.Add)); ensureErr != nil {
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
		specs := collectAnyLabelSpecs(missing)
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
		specs := collectAnyLabelSpecs(plan.Add)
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

// Canonical single-dimension business status labels (status::*) and orthogonal worker claim
// labels (claim::<role>) for the Loop -> Task (Skill) -> Data architecture.
const (
	LabelStatusDesign    = "status::design"
	LabelStatusImplement = "status::implement"
	LabelStatusVerify    = "status::verify"
	LabelStatusDone      = "status::done"
	LabelStatusHuman     = "status::human"

	RoleDesign    = "design"
	RoleImplement = "implement"
	RoleVerify    = "verify"

	LabelClaimDesign    = "claim::design"
	LabelClaimImplement = "claim::implement"
	LabelClaimVerify    = "claim::verify"

	ReleaseReasonDone         = "done"
	ReleaseReasonError        = "error"
	ReleaseReasonStaleReclaim = "stale-reclaim"
	ReleaseReasonClaimLost    = "claim-lost"
)

// StatusLabels lists all canonical status::* labels in lifecycle order.
var StatusLabels = []string{
	LabelStatusDesign,
	LabelStatusImplement,
	LabelStatusVerify,
	LabelStatusDone,
	LabelStatusHuman,
}

// ClaimRoles lists all canonical worker claim roles.
var ClaimRoles = []string{
	RoleDesign,
	RoleImplement,
	RoleVerify,
}

// ClaimLabels lists all canonical claim::<role> labels.
var ClaimLabels = []string{
	LabelClaimDesign,
	LabelClaimImplement,
	LabelClaimVerify,
}

// Typed errors returned by ClaimIssue when concurrent or active claims prevent acquisition.
var (
	ErrAlreadyClaimed = errors.New("issue already claimed by an active worker")
	ErrClaimLost      = errors.New("claim arbitration lost to an earlier worker")
)

var dataLabelSpecs = map[string]LabelSpec{
	LabelStatusDesign:    {Name: LabelStatusDesign, Color: "7057FF", Description: "Andon task status: design"},
	LabelStatusImplement: {Name: LabelStatusImplement, Color: "1D76DB", Description: "Andon task status: implement"},
	LabelStatusVerify:    {Name: LabelStatusVerify, Color: "FBCA04", Description: "Andon task status: verify"},
	LabelStatusDone:      {Name: LabelStatusDone, Color: "0E8A16", Description: "Andon task status: done"},
	LabelStatusHuman:     {Name: LabelStatusHuman, Color: "B60205", Description: "Andon task status: human intervention required"},
	LabelClaimDesign:     {Name: LabelClaimDesign, Color: "C5DEF5", Description: "Andon active worker claim: design"},
	LabelClaimImplement:  {Name: LabelClaimImplement, Color: "BFD4F2", Description: "Andon active worker claim: implement"},
	LabelClaimVerify:     {Name: LabelClaimVerify, Color: "FEF2C0", Description: "Andon active worker claim: verify"},
}

var legalStatusTransitions = map[string][]string{
	"":                   {LabelStatusDesign, LabelStatusImplement, LabelStatusHuman},
	LabelStatusDesign:    {LabelStatusDesign, LabelStatusImplement, LabelStatusHuman},
	LabelStatusImplement: {LabelStatusImplement, LabelStatusVerify, LabelStatusHuman},
	LabelStatusVerify:    {LabelStatusVerify, LabelStatusImplement, LabelStatusDone, LabelStatusHuman},
	LabelStatusHuman:     {LabelStatusHuman, LabelStatusDesign, LabelStatusImplement},
	LabelStatusDone:      {LabelStatusDone},
}

// ClaimLabel formats a canonical claim::<role> label, or returns "" if role is invalid.
func ClaimLabel(role string) string {
	norm := strings.ToLower(strings.TrimSpace(role))
	if !slices.Contains(ClaimRoles, norm) {
		return ""
	}
	return "claim::" + norm
}

// ParseClaimRole extracts the normalized role from a canonical claim::<role> label.
func ParseClaimRole(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if !strings.HasPrefix(norm, "claim::") {
		return "", false
	}
	role := strings.TrimPrefix(norm, "claim::")
	if !slices.Contains(ClaimRoles, role) {
		return "", false
	}
	return role, true
}

// StatusForRole maps a canonical claim role to its corresponding status::* label.
func StatusForRole(role string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case RoleDesign:
		return LabelStatusDesign, true
	case RoleImplement:
		return LabelStatusImplement, true
	case RoleVerify:
		return LabelStatusVerify, true
	default:
		return "", false
	}
}

// RoleForStatus maps a workable status::* label to its corresponding claim role.
func RoleForStatus(status string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case LabelStatusDesign:
		return RoleDesign, true
	case LabelStatusImplement:
		return RoleImplement, true
	case LabelStatusVerify:
		return RoleVerify, true
	default:
		return "", false
	}
}

// DataLabelSpec returns the GitHub label metadata for a valid status::* or claim::<role> label.
func DataLabelSpec(label string) (LabelSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	spec, ok := dataLabelSpecs[norm]
	return spec, ok
}

// HasStatusPrefix reports whether label belongs to the status::* namespace.
func HasStatusPrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "status::")
}

// HasClaimPrefix reports whether label belongs to the claim::* namespace.
func HasClaimPrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "claim::")
}

// CanonicalStatusLabel returns the canonical status::* constant if label is valid.
func CanonicalStatusLabel(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if slices.Contains(StatusLabels, norm) {
		return norm, true
	}
	return "", false
}

// CanonicalClaimLabel returns the canonical claim::<role> constant if label is valid.
func CanonicalClaimLabel(label string) (string, bool) {
	role, ok := ParseClaimRole(label)
	if !ok {
		return "", false
	}
	return "claim::" + role, true
}

// IsStatusLabel reports whether label is a canonical status::* label.
func IsStatusLabel(label string) bool {
	_, ok := CanonicalStatusLabel(label)
	return ok
}

// IsClaimLabel reports whether label is a canonical claim::<role> label.
func IsClaimLabel(label string) bool {
	_, ok := CanonicalClaimLabel(label)
	return ok
}

// IsDataLabel reports whether label is a canonical status::* or claim::<role> label.
func IsDataLabel(label string) bool {
	return IsStatusLabel(label) || IsClaimLabel(label)
}

// HasDataLabels reports whether any label in labels uses the status::* or claim::* prefix.
func HasDataLabels(labels []string) bool {
	for _, l := range labels {
		if HasStatusPrefix(l) || HasClaimPrefix(l) {
			return true
		}
	}
	return false
}

// DataLabelState holds parsed single-dimension status::* and orthogonal claim::* labels from an Issue.
type DataLabelState struct {
	Status        string   `json:"status,omitempty"`
	Claim         string   `json:"claim,omitempty"`
	ClaimRole     string   `json:"claimRole,omitempty"`
	Statuses      []string `json:"statuses,omitempty"`
	Claims        []string `json:"claims,omitempty"`
	InvalidLabels []string `json:"invalidLabels,omitempty"`
}

// HasAny reports whether the Issue carries any status::* or claim::* label (valid or invalid).
func (s DataLabelState) HasAny() bool {
	return len(s.Statuses) > 0 || len(s.Claims) > 0 || len(s.InvalidLabels) > 0
}

// Valid reports whether the Issue carries a valid single status::* and optional compatible claim::* label.
func (s DataLabelState) Valid() bool {
	return s.HasAny() && s.ValidationError() == ""
}

// ValidationError returns a human-readable integrity error for an enrolled Data Issue,
// or an empty string if the labels are valid or not enrolled.
func (s DataLabelState) ValidationError() string {
	if !s.HasAny() {
		return ""
	}
	if len(s.InvalidLabels) > 0 {
		return fmt.Sprintf("unknown data label(s): %s", strings.Join(s.InvalidLabels, ", "))
	}
	if len(s.Statuses) == 0 {
		return "missing status::* label"
	}
	if len(s.Statuses) > 1 {
		return fmt.Sprintf("conflicting status::* labels: %s", strings.Join(s.Statuses, ", "))
	}
	if len(s.Claims) > 1 {
		return fmt.Sprintf("conflicting claim::* labels: %s", strings.Join(s.Claims, ", "))
	}
	if (s.Status == LabelStatusDone || s.Status == LabelStatusHuman) && len(s.Claims) > 0 {
		return fmt.Sprintf("mismatched terminal/human labels: %s cannot coexist with %s", s.Status, strings.Join(s.Claims, ", "))
	}
	if s.ClaimRole != "" {
		if expectedStatus, ok := StatusForRole(s.ClaimRole); ok && s.Status != expectedStatus {
			return fmt.Sprintf("mismatched claim label %s for status %s", s.Claim, s.Status)
		}
	}
	return ""
}

// ParseDataLabels inspects Issue label names and extracts canonical status::* and claim::* dimensions.
func ParseDataLabels(labels []string) DataLabelState {
	var parsed DataLabelState
	seenInvalid := make(map[string]bool)

	for _, raw := range labels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if canon, ok := CanonicalStatusLabel(trimmed); ok {
			if !slices.Contains(parsed.Statuses, canon) {
				parsed.Statuses = append(parsed.Statuses, canon)
			}
			continue
		}
		if canon, ok := CanonicalClaimLabel(trimmed); ok {
			if !slices.Contains(parsed.Claims, canon) {
				parsed.Claims = append(parsed.Claims, canon)
			}
			continue
		}
		if HasStatusPrefix(trimmed) || HasClaimPrefix(trimmed) {
			key := strings.ToLower(trimmed)
			if !seenInvalid[key] {
				seenInvalid[key] = true
				parsed.InvalidLabels = append(parsed.InvalidLabels, trimmed)
			}
		}
	}

	if len(parsed.Statuses) == 1 {
		parsed.Status = parsed.Statuses[0]
	}
	if len(parsed.Claims) == 1 {
		parsed.Claim = parsed.Claims[0]
		parsed.ClaimRole, _ = ParseClaimRole(parsed.Claim)
	}
	return parsed
}

func collectDataLabelSpecs(labels []string) []LabelSpec {
	seen := make(map[string]bool)
	specs := make([]LabelSpec, 0, len(labels))
	for _, raw := range labels {
		spec, ok := DataLabelSpec(raw)
		if !ok || seen[spec.Name] {
			continue
		}
		seen[spec.Name] = true
		specs = append(specs, spec)
	}
	return specs
}

func collectAnyLabelSpecs(labels []string) []LabelSpec {
	seen := make(map[string]bool)
	specs := make([]LabelSpec, 0, len(labels))
	for _, raw := range labels {
		spec, ok := DataLabelSpec(raw)
		if !ok {
			spec, ok = PipelineLabelSpec(raw)
		}
		if !ok || seen[spec.Name] {
			continue
		}
		seen[spec.Name] = true
		specs = append(specs, spec)
	}
	return specs
}

func ensureLabelSpecs(ctx context.Context, repoRoot string, specs []LabelSpec) error {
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

// EnsureDataLabels idempotently creates any canonical status::* / claim::<role> labels present
// in labels on the target GitHub repository.
func EnsureDataLabels(ctx context.Context, repoRoot string, labels []string) error {
	return ensureLabelSpecs(ctx, repoRoot, collectDataLabelSpecs(labels))
}

// ValidateStatusTransition verifies whether transitioning from fromStatus (empty when unlabelled)
// to toStatus is permitted by the canonical single-dimension status state machine.
func ValidateStatusTransition(fromStatus, toStatus string) error {
	toCanon, ok := CanonicalStatusLabel(toStatus)
	if !ok {
		return fmt.Errorf("invalid target status label %q (expected one of: %s)", toStatus, strings.Join(StatusLabels, ", "))
	}
	fromCanon := ""
	if strings.TrimSpace(fromStatus) != "" {
		var validFrom bool
		fromCanon, validFrom = CanonicalStatusLabel(fromStatus)
		if !validFrom {
			return fmt.Errorf("invalid source status label %q (expected one of: %s)", fromStatus, strings.Join(StatusLabels, ", "))
		}
	}
	allowed := legalStatusTransitions[fromCanon]
	if slices.Contains(allowed, toCanon) {
		return nil
	}
	fromDisplay := fromCanon
	if fromDisplay == "" {
		fromDisplay = "<none>"
	}
	return fmt.Errorf("illegal status transition: %s -> %s", fromDisplay, toCanon)
}

// PlanStatusTransition computes the atomic label diff needed to move an Issue to targetStatus,
// enforcing legal transitions, single-status mutual exclusion, and automatic claim clearing on
// status::done, status::human, clearClaim=true, or role mismatch.
func PlanStatusTransition(issueNum int, currentLabels []string, targetStatus string, clearClaim bool) (LabelTransitionPlan, error) {
	targetCanon, ok := CanonicalStatusLabel(targetStatus)
	if !ok {
		return LabelTransitionPlan{}, fmt.Errorf("invalid target status label %q (expected one of: %s)", targetStatus, strings.Join(StatusLabels, ", "))
	}

	parsed := ParseDataLabels(currentLabels)
	if len(parsed.Statuses) > 1 {
		if targetCanon != LabelStatusHuman {
			return LabelTransitionPlan{}, fmt.Errorf("cannot transition issue #%d with conflicting status labels (%s) to %s", issueNum, strings.Join(parsed.Statuses, ", "), targetCanon)
		}
	} else {
		if err := ValidateStatusTransition(parsed.Status, targetCanon); err != nil {
			return LabelTransitionPlan{}, err
		}
	}

	forceClearClaim := clearClaim || targetCanon == LabelStatusDone || targetCanon == LabelStatusHuman
	targetRole, hasTargetRole := RoleForStatus(targetCanon)
	expectedClaim := ""
	if hasTargetRole {
		expectedClaim = ClaimLabel(targetRole)
	}

	plan := LabelTransitionPlan{
		IssueNumber: issueNum,
		Status:      targetCanon,
	}

	hasTargetStatus := false
	seenRemove := make(map[string]bool)
	keptClaim := ""

	for _, raw := range currentLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if HasStatusPrefix(trimmed) {
			if lower == targetCanon {
				hasTargetStatus = true
			} else if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
			continue
		}
		if HasClaimPrefix(trimmed) {
			if forceClearClaim || expectedClaim == "" || lower != expectedClaim {
				if !seenRemove[lower] {
					seenRemove[lower] = true
					plan.Remove = append(plan.Remove, trimmed)
				}
			} else {
				keptClaim = expectedClaim
			}
		}
	}

	if !hasTargetStatus {
		plan.Add = append(plan.Add, targetCanon)
	}
	plan.Claim = keptClaim
	return plan, nil
}

// TransitionStatus fetches an Issue's current labels, validates the status transition, and applies
// an atomic label update via GraphQL/REST (with `gh` CLI fallback).
func TransitionStatus(ctx context.Context, cfg *shared.Config, issueNum int, targetStatus string, clearClaim bool) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	targetCanon, ok := CanonicalStatusLabel(targetStatus)
	if !ok {
		return LabelTransitionPlan{}, fmt.Errorf("invalid target status label %q (expected one of: %s)", targetStatus, strings.Join(StatusLabels, ", "))
	}

	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		state, err := fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, []string{targetCanon})
		if err != nil {
			return LabelTransitionPlan{}, err
		}
		plan, err := PlanStatusTransition(issueNum, state.currentLabels, targetCanon, clearClaim)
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
	plan, err := PlanStatusTransition(issueNum, extractLabelNames(info.Labels), targetCanon, clearClaim)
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

// EscalateToHuman posts a structured escalation comment, removes all claim::* labels,
// and transitions the Issue to status::human.
func EscalateToHuman(ctx context.Context, cfg *shared.Config, issueNum int, reason string) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	trimmedReason := strings.TrimSpace(reason)
	if trimmedReason == "" {
		return fmt.Errorf("escalation reason cannot be empty")
	}

	var (
		plan  LabelTransitionPlan
		state issueLabelLookupState
		useHT bool
	)
	target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot)
	if ok {
		useHT = true
		var err error
		state, err = fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, []string{LabelStatusHuman})
		if err != nil {
			return err
		}
		plan, err = PlanStatusTransition(issueNum, state.currentLabels, LabelStatusHuman, true)
		if err != nil {
			return err
		}
	} else {
		info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "labels")
		if err != nil {
			return err
		}
		plan, err = PlanStatusTransition(issueNum, extractLabelNames(info.Labels), LabelStatusHuman, true)
		if err != nil {
			return err
		}
	}

	comment := FormatEscalationComment(trimmedReason, time.Now().UTC())
	if err := CommentIssue(ctx, cfg, issueNum, comment); err != nil {
		return fmt.Errorf("failed to post escalation comment on issue #%d: %w", issueNum, err)
	}
	if plan.IsNoop() {
		return nil
	}
	if useHT {
		return applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs)
	}
	return applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan)
}

// RecoverFromHuman posts a structured recovery anchor comment and moves an Issue from
// status::human to targetStatus (status::design or status::implement).
func RecoverFromHuman(ctx context.Context, cfg *shared.Config, issueNum int, targetStatus string) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	targetCanon, ok := CanonicalStatusLabel(targetStatus)
	if !ok || (targetCanon != LabelStatusDesign && targetCanon != LabelStatusImplement) {
		return fmt.Errorf("invalid recovery target status %q (expected %s or %s)", targetStatus, LabelStatusDesign, LabelStatusImplement)
	}

	var (
		currentLabels []string
		state         issueLabelLookupState
		useHT         bool
	)
	target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot)
	if ok {
		useHT = true
		var err error
		state, err = fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, []string{targetCanon})
		if err != nil {
			return err
		}
		currentLabels = state.currentLabels
	} else {
		info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "labels")
		if err != nil {
			return err
		}
		currentLabels = extractLabelNames(info.Labels)
	}

	parsed := ParseDataLabels(currentLabels)
	if len(parsed.Statuses) != 1 || parsed.Status != LabelStatusHuman {
		return fmt.Errorf("cannot recover issue #%d: current status is %q, expected %s", issueNum, strings.Join(parsed.Statuses, ", "), LabelStatusHuman)
	}

	plan, err := PlanStatusTransition(issueNum, currentLabels, targetCanon, true)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	comment := fmt.Sprintf("%s\n\nRecovered from `%s` to `%s`.", FormatRecoveryMarker(targetCanon, now), LabelStatusHuman, targetCanon)
	if err := CommentIssue(ctx, cfg, issueNum, comment); err != nil {
		return fmt.Errorf("failed to post recovery anchor comment on issue #%d: %w", issueNum, err)
	}
	if plan.IsNoop() {
		return nil
	}
	if useHT {
		return applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs)
	}
	return applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan)
}

// ClaimMarker represents a structured machine-parseable online worker claim comment.
type ClaimMarker struct {
	Role      string
	WorkerID  string
	Status    string
	Timestamp time.Time
}

// ReleaseMarker represents a structured machine-parseable online claim release/expiry comment.
type ReleaseMarker struct {
	Role      string
	WorkerID  string
	Reason    string
	Timestamp time.Time
}

// RecoveryMarker represents a structured machine-parseable human recovery anchor comment.
type RecoveryMarker struct {
	TargetStatus string
	Timestamp    time.Time
}

// FormatClaimMarker renders the canonical HTML comment marker for a worker claim.
func FormatClaimMarker(role, workerID, status string, ts time.Time) string {
	return fmt.Sprintf("<!-- andon:claim role=%s worker=%s status=%s ts=%s -->",
		strings.ToLower(strings.TrimSpace(role)),
		strings.TrimSpace(workerID),
		strings.ToLower(strings.TrimSpace(status)),
		ts.UTC().Format(time.RFC3339))
}

// FormatReleaseMarker renders the canonical HTML comment marker for a claim release or stale reclaim.
func FormatReleaseMarker(role, workerID, reason string, ts time.Time) string {
	return fmt.Sprintf("<!-- andon:release role=%s worker=%s reason=%s ts=%s -->",
		strings.ToLower(strings.TrimSpace(role)),
		strings.TrimSpace(workerID),
		strings.ToLower(strings.TrimSpace(reason)),
		ts.UTC().Format(time.RFC3339))
}

// FormatRecoveryMarker renders the canonical HTML comment marker for a human recovery anchor.
func FormatRecoveryMarker(targetStatus string, ts time.Time) string {
	return fmt.Sprintf("<!-- andon:recovery target=%s ts=%s -->",
		strings.ToLower(strings.TrimSpace(targetStatus)),
		ts.UTC().Format(time.RFC3339))
}

// FormatEscalationComment renders a structured human-escalation comment body.
func FormatEscalationComment(reason string, ts time.Time) string {
	return fmt.Sprintf("<!-- andon:escalate ts=%s -->\n\nEscalated to `%s`: %s",
		ts.UTC().Format(time.RFC3339), LabelStatusHuman, strings.TrimSpace(reason))
}

var andonMarkerRe = regexp.MustCompile(`<!--\s*andon:(claim|release|recovery|escalate)\b([^>]*)-->`)

type timelineMarkerEvent struct {
	kind          string
	claim         ClaimMarker
	release       ReleaseMarker
	recovery      RecoveryMarker
	effectiveTime time.Time
	commentIdx    int
	subIdx        int
}

func parseMarkerAttrs(raw string) map[string]string {
	attrs := make(map[string]string)
	for _, field := range strings.Fields(raw) {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			attrs[k] = v
		}
	}
	return attrs
}

func parseMarkerTimestamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func parseCommentTimestamp(rec ReviewRecord) (time.Time, bool) {
	if t, ok := parseMarkerTimestamp(rec.CreatedAt); ok {
		return t, true
	}
	return parseMarkerTimestamp(rec.SubmittedAt)
}

func extractBodyMarkers(body string) []timelineMarkerEvent {
	var (
		events      []timelineMarkerEvent
		inFence     bool
		fenceChar   byte
		fenceLength int
		subIdx      int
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
		for _, m := range andonMarkerRe.FindAllStringSubmatch(line, -1) {
			if len(m) < 3 {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(m[1]))
			attrs := parseMarkerAttrs(m[2])
			ts, okTS := parseMarkerTimestamp(attrs["ts"])
			if !okTS {
				continue
			}
			switch kind {
			case "claim":
				role := strings.ToLower(strings.TrimSpace(attrs["role"]))
				worker := strings.TrimSpace(attrs["worker"])
				status, okStatus := CanonicalStatusLabel(attrs["status"])
				if ClaimLabel(role) == "" || worker == "" || !okStatus {
					continue
				}
				events = append(events, timelineMarkerEvent{
					kind: "claim",
					claim: ClaimMarker{
						Role:      role,
						WorkerID:  worker,
						Status:    status,
						Timestamp: ts,
					},
					effectiveTime: ts,
					subIdx:        subIdx,
				})
				subIdx++
			case "release":
				role := strings.ToLower(strings.TrimSpace(attrs["role"]))
				worker := strings.TrimSpace(attrs["worker"])
				reason := strings.ToLower(strings.TrimSpace(attrs["reason"]))
				if ClaimLabel(role) == "" || worker == "" || reason == "" {
					continue
				}
				events = append(events, timelineMarkerEvent{
					kind: "release",
					release: ReleaseMarker{
						Role:      role,
						WorkerID:  worker,
						Reason:    reason,
						Timestamp: ts,
					},
					effectiveTime: ts,
					subIdx:        subIdx,
				})
				subIdx++
			case "recovery":
				target, okTarget := CanonicalStatusLabel(attrs["target"])
				if !okTarget || (target != LabelStatusDesign && target != LabelStatusImplement) {
					continue
				}
				events = append(events, timelineMarkerEvent{
					kind: "recovery",
					recovery: RecoveryMarker{
						TargetStatus: target,
						Timestamp:    ts,
					},
					effectiveTime: ts,
					subIdx:        subIdx,
				})
				subIdx++
			case "escalate":
				events = append(events, timelineMarkerEvent{
					kind:          "escalate",
					effectiveTime: ts,
					subIdx:        subIdx,
				})
				subIdx++
			}
		}
	}
	return events
}

// ParseClaimMarker extracts the first valid ClaimMarker from a comment body.
func ParseClaimMarker(body string) (ClaimMarker, bool) {
	for _, ev := range extractBodyMarkers(body) {
		if ev.kind == "claim" {
			return ev.claim, true
		}
	}
	return ClaimMarker{}, false
}

// ParseReleaseMarker extracts the first valid ReleaseMarker from a comment body.
func ParseReleaseMarker(body string) (ReleaseMarker, bool) {
	for _, ev := range extractBodyMarkers(body) {
		if ev.kind == "release" {
			return ev.release, true
		}
	}
	return ReleaseMarker{}, false
}

// ParseRecoveryMarker extracts the first valid RecoveryMarker from a comment body.
func ParseRecoveryMarker(body string) (RecoveryMarker, bool) {
	for _, ev := range extractBodyMarkers(body) {
		if ev.kind == "recovery" {
			return ev.recovery, true
		}
	}
	return RecoveryMarker{}, false
}

func extractTimelineMarkers(comments []ReviewRecord) []timelineMarkerEvent {
	var all []timelineMarkerEvent
	for idx, comment := range comments {
		commentTS, hasCommentTS := parseCommentTimestamp(comment)
		for _, ev := range extractBodyMarkers(comment.Body) {
			ev.commentIdx = idx
			if hasCommentTS {
				ev.effectiveTime = commentTS
			}
			all = append(all, ev)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		ti := all[i].effectiveTime.UnixNano()
		tj := all[j].effectiveTime.UnixNano()
		if ti != tj {
			return ti < tj
		}
		if all[i].commentIdx != all[j].commentIdx {
			return all[i].commentIdx < all[j].commentIdx
		}
		return all[i].subIdx < all[j].subIdx
	})
	return all
}

// activeUnclosedClaims returns all claim events strictly after the latest global reset anchor
// (recovery or escalation) that have not been closed by a later same-role, same-worker release marker.
// If role != "", only claims matching role are returned.
func activeUnclosedClaims(events []timelineMarkerEvent, role string) []timelineMarkerEvent {
	lastAnchor := -1
	for i, ev := range events {
		if ev.kind == "recovery" || ev.kind == "escalate" {
			lastAnchor = i
		}
	}

	var active []timelineMarkerEvent
	for i := lastAnchor + 1; i < len(events); i++ {
		ev := events[i]
		if ev.kind != "claim" {
			continue
		}
		if role != "" && ev.claim.Role != role {
			continue
		}
		released := false
		for j := i + 1; j < len(events); j++ {
			rel := events[j]
			if rel.kind == "release" && rel.release.Role == ev.claim.Role && rel.release.WorkerID == ev.claim.WorkerID {
				released = true
				break
			}
		}
		if !released {
			active = append(active, ev)
		}
	}
	return active
}

// ArbitrateClaimWinner inspects an Issue's comment timeline after the latest human recovery
// or escalation anchor, filters out claims that are either (a) explicitly closed by a later
// same-worker andon:release marker or (b) expired relative to now and staleTimeout
// (now - claim.ts >= staleTimeout when staleTimeout > 0), and returns the earliest remaining
// active claim for role as the sole winner.
func ArbitrateClaimWinner(comments []ReviewRecord, role string, now time.Time, staleTimeout time.Duration) (ClaimMarker, bool) {
	normRole := strings.ToLower(strings.TrimSpace(role))
	if ClaimLabel(normRole) == "" {
		return ClaimMarker{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	events := extractTimelineMarkers(comments)
	for _, ev := range activeUnclosedClaims(events, normRole) {
		if staleTimeout > 0 && now.Sub(ev.effectiveTime) >= staleTimeout {
			continue
		}
		return ev.claim, true
	}
	return ClaimMarker{}, false
}

// IsClaimStale reports whether an Issue's active claim is expired relative to now and staleTimeout
// (all unreleased claims satisfy now - claim.ts >= staleTimeout) or orphaned (no unreleased claim
// comment exists after the latest recovery/escalation anchor).
func IsClaimStale(comments []ReviewRecord, now time.Time, staleTimeout time.Duration) bool {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	events := extractTimelineMarkers(comments)
	unclosed := activeUnclosedClaims(events, "")
	if len(unclosed) == 0 {
		return true
	}
	if staleTimeout <= 0 {
		return true
	}
	for _, ev := range unclosed {
		if now.Sub(ev.effectiveTime) < staleTimeout {
			return false
		}
	}
	return true
}

func validateMarkerToken(value, field string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("%s cannot be empty", field)
	}
	if strings.ContainsAny(trimmed, " \t\r\n") || strings.Contains(trimmed, "-->") {
		return "", fmt.Errorf("%s cannot contain whitespace or HTML comment terminator: %q", field, value)
	}
	return trimmed, nil
}

func planClaimLabelAdd(issueNum int, currentLabels []string, role string) LabelTransitionPlan {
	targetClaim := ClaimLabel(role)
	plan := LabelTransitionPlan{
		IssueNumber: issueNum,
		Claim:       targetClaim,
	}
	hasTarget := false
	seenRemove := make(map[string]bool)
	for _, raw := range currentLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !HasClaimPrefix(trimmed) {
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == targetClaim {
			hasTarget = true
		} else if !seenRemove[lower] {
			seenRemove[lower] = true
			plan.Remove = append(plan.Remove, trimmed)
		}
	}
	if !hasTarget {
		plan.Add = append(plan.Add, targetClaim)
	}
	return plan
}

func planClaimLabelRemove(issueNum int, currentLabels []string, role string) LabelTransitionPlan {
	targetClaim := ClaimLabel(role)
	plan := LabelTransitionPlan{
		IssueNumber: issueNum,
	}
	seenRemove := make(map[string]bool)
	for _, raw := range currentLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == targetClaim && !seenRemove[lower] {
			seenRemove[lower] = true
			plan.Remove = append(plan.Remove, trimmed)
		}
	}
	return plan
}

// ClaimIssue implements the stateless, race-safe worker-ID claim protocol:
//  1. Fetch Issue labels and comment timeline; verify status == expectedStatus.
//  2. If an active claim::* label exists, check IsClaimStale:
//     - If not stale, return ErrAlreadyClaimed.
//     - If stale or orphan, post a stale-reclaim release marker before entering arbitration.
//  3. Post the structured claim marker and apply claim::<role>.
//  4. Re-read the Issue comment timeline and run ArbitrateClaimWinner:
//     - If earliest valid claim after latest release/recovery equals workerID, succeed.
//     - Otherwise return ErrClaimLost WITHOUT removing claim::<role>.
func ClaimIssue(ctx context.Context, cfg *shared.Config, issueNum int, role, workerID, expectedStatus string, staleTimeout time.Duration) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	normRole := strings.ToLower(strings.TrimSpace(role))
	if ClaimLabel(normRole) == "" {
		return fmt.Errorf("invalid claim role %q (expected one of: %s)", role, strings.Join(ClaimRoles, ", "))
	}
	cleanWorker, err := validateMarkerToken(workerID, "workerID")
	if err != nil {
		return err
	}
	expectedCanon, ok := CanonicalStatusLabel(expectedStatus)
	if !ok {
		return fmt.Errorf("invalid expected status %q (expected one of: %s)", expectedStatus, strings.Join(StatusLabels, ", "))
	}
	if roleStatus, ok := StatusForRole(normRole); !ok || roleStatus != expectedCanon {
		return fmt.Errorf("role %q cannot claim status %q (expected %q)", normRole, expectedCanon, roleStatus)
	}

	// 1. Fetch Issue labels and comment timeline; verify current status == expectedStatus.
	issue, err := FetchIssue(ctx, cfg, issueNum)
	if err != nil {
		return err
	}
	currentLabels := issue.LabelNames()
	parsed := ParseDataLabels(currentLabels)
	if len(parsed.Statuses) != 1 || parsed.Status != expectedCanon {
		return fmt.Errorf("issue #%d status is %q, expected %s", issueNum, strings.Join(parsed.Statuses, ", "), expectedCanon)
	}

	now := time.Now().UTC()

	// 2. Evaluate existing claim::* label (if any) for staleness / orphan recovery.
	hasAnyClaim := len(parsed.Claims) > 0
	if !hasAnyClaim {
		for _, l := range currentLabels {
			if HasClaimPrefix(l) {
				hasAnyClaim = true
				break
			}
		}
	}
	if hasAnyClaim {
		if !IsClaimStale(issue.Comments, now, staleTimeout) {
			activeRole := parsed.ClaimRole
			if activeRole == "" {
				activeRole = normRole
			}
			holder := "unknown"
			if winner, ok := ArbitrateClaimWinner(issue.Comments, activeRole, now, staleTimeout); ok {
				holder = winner.WorkerID
			}
			return fmt.Errorf("%w: issue #%d (claim=%s, holder=%s)", ErrAlreadyClaimed, issueNum, parsed.Claim, holder)
		}
		staleRole := parsed.ClaimRole
		if staleRole == "" {
			staleRole = normRole
		}
		// Scope each stale-reclaim release marker strictly to the expired worker(s) it closes
		// so concurrent stale-reclaim attempts never truncate another fresh worker's claim.
		events := extractTimelineMarkers(issue.Comments)
		expiredWorkers := make([]string, 0, 1)
		seenExpired := make(map[string]bool)
		for _, ev := range activeUnclosedClaims(events, staleRole) {
			if staleTimeout <= 0 || now.Sub(ev.effectiveTime) >= staleTimeout {
				if !seenExpired[ev.claim.WorkerID] {
					seenExpired[ev.claim.WorkerID] = true
					expiredWorkers = append(expiredWorkers, ev.claim.WorkerID)
				}
			}
		}
		if len(expiredWorkers) == 0 {
			expiredWorkers = append(expiredWorkers, "orphan")
		}
		for _, expiredWorker := range expiredWorkers {
			staleMarker := FormatReleaseMarker(staleRole, expiredWorker, ReleaseReasonStaleReclaim, now)
			if err := CommentIssue(ctx, cfg, issueNum, staleMarker); err != nil {
				return fmt.Errorf("failed to post stale-reclaim marker on issue #%d: %w", issueNum, err)
			}
		}
	}

	// 3. Post structured claim marker and apply claim::<role>.
	claimMarker := FormatClaimMarker(normRole, cleanWorker, expectedCanon, now)
	if err := CommentIssue(ctx, cfg, issueNum, claimMarker); err != nil {
		return fmt.Errorf("failed to post claim marker on issue #%d: %w", issueNum, err)
	}

	claimPlan := planClaimLabelAdd(issueNum, currentLabels, normRole)
	if !claimPlan.IsNoop() {
		if err := applyLabelTransitionPlan(ctx, cfg.RepoRoot, claimPlan); err != nil {
			return fmt.Errorf("failed to apply %s on issue #%d: %w", ClaimLabel(normRole), issueNum, err)
		}
	}

	// 4. Re-read comment timeline and arbitrate earliest active winner after latest recovery anchor.
	comments, err := FetchIssueComments(ctx, cfg, issueNum)
	if err != nil {
		return fmt.Errorf("failed to re-read comments for claim arbitration on issue #%d: %w", issueNum, err)
	}
	winner, ok := ArbitrateClaimWinner(comments, normRole, time.Now().UTC(), staleTimeout)
	if ok && winner.WorkerID == cleanWorker {
		return nil
	}
	// Close only this losing worker's claim comment (best-effort) and NEVER remove claim::<role>,
	// so the winning worker's active claim remains intact and cleanly releasable later.
	lostMarker := FormatReleaseMarker(normRole, cleanWorker, ReleaseReasonClaimLost, time.Now().UTC())
	_ = CommentIssue(ctx, cfg, issueNum, lostMarker)
	winnerID := "<none>"
	if ok {
		winnerID = winner.WorkerID
	}
	return fmt.Errorf("%w: issue #%d role=%s worker=%s lost to worker=%s", ErrClaimLost, issueNum, normRole, cleanWorker, winnerID)
}

// ReleaseClaim posts a structured release marker comment scoped to workerID and removes
// claim::<role> ONLY if no other active winner currently owns the claim (guarding against
// late-waking expired workers stripping a newer winner's claim label), without altering
// the Issue's business status::* label.
func ReleaseClaim(ctx context.Context, cfg *shared.Config, issueNum int, role, workerID, reason string) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	normRole := strings.ToLower(strings.TrimSpace(role))
	if ClaimLabel(normRole) == "" {
		return fmt.Errorf("invalid claim role %q (expected one of: %s)", role, strings.Join(ClaimRoles, ", "))
	}
	cleanWorker, err := validateMarkerToken(workerID, "workerID")
	if err != nil {
		return err
	}
	cleanReason, err := validateMarkerToken(reason, "reason")
	if err != nil {
		return err
	}

	marker := FormatReleaseMarker(normRole, cleanWorker, strings.ToLower(cleanReason), time.Now().UTC())
	if err := CommentIssue(ctx, cfg, issueNum, marker); err != nil {
		return fmt.Errorf("failed to post release marker on issue #%d: %w", issueNum, err)
	}

	// Re-read the comment timeline to verify no other active winner owns this role before removing claim::<role>.
	comments, err := FetchIssueComments(ctx, cfg, issueNum)
	if err != nil {
		return fmt.Errorf("failed to inspect comments before removing %s on issue #%d: %w", ClaimLabel(normRole), issueNum, err)
	}
	if winner, ok := ArbitrateClaimWinner(comments, normRole, time.Now().UTC(), 0); ok && winner.WorkerID != cleanWorker {
		return nil
	}

	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		state, err := fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, nil)
		if err != nil {
			return err
		}
		plan := planClaimLabelRemove(issueNum, state.currentLabels, normRole)
		if plan.IsNoop() {
			return nil
		}
		return applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs)
	}

	info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
		"issue", "view", strconv.Itoa(issueNum), "--json", "labels")
	if err != nil {
		return err
	}
	plan := planClaimLabelRemove(issueNum, extractLabelNames(info.Labels), normRole)
	if plan.IsNoop() {
		return nil
	}
	return applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan)
}
