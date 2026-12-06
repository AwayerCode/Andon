package github

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// Canonical mutually exclusive pipeline Issue labels for Task.state and Task.stage.
const (
	LabelStateReady      = "state:ready"
	LabelStateInProgress = "state:in-progress"
	LabelStateBlocked    = "state:blocked"
	LabelStateError      = "state:error"
	LabelStateDone       = "state:done"

	LabelStageDesign    = "stage:design"
	LabelStageImplement = "stage:implement"
	LabelStageVerify    = "stage:verify"
	LabelStageDone      = "stage:done"
)

// StateLabels lists all canonical Task.state labels in lifecycle order.
var StateLabels = []string{
	LabelStateReady,
	LabelStateInProgress,
	LabelStateBlocked,
	LabelStateError,
	LabelStateDone,
}

// StageLabels lists all canonical Task.stage labels in lifecycle order.
var StageLabels = []string{
	LabelStageDesign,
	LabelStageImplement,
	LabelStageVerify,
	LabelStageDone,
}

// LabelSpec describes the GitHub metadata for a canonical pipeline label.
type LabelSpec struct {
	Name        string
	Color       string
	Description string
}

var pipelineLabelSpecs = map[string]LabelSpec{
	LabelStateReady:      {Name: LabelStateReady, Color: "0E8A16", Description: "Andon pipeline task is ready"},
	LabelStateInProgress: {Name: LabelStateInProgress, Color: "1D76DB", Description: "Andon pipeline task is in progress"},
	LabelStateBlocked:    {Name: LabelStateBlocked, Color: "D93F0B", Description: "Andon pipeline task is blocked by external dependency or decision"},
	LabelStateError:      {Name: LabelStateError, Color: "B60205", Description: "Andon pipeline task failed during execution"},
	LabelStateDone:       {Name: LabelStateDone, Color: "5319E7", Description: "Andon pipeline task is done"},
	LabelStageDesign:     {Name: LabelStageDesign, Color: "FBCA04", Description: "Andon pipeline stage: Design"},
	LabelStageImplement:  {Name: LabelStageImplement, Color: "0075CA", Description: "Andon pipeline stage: Implement"},
	LabelStageVerify:     {Name: LabelStageVerify, Color: "006B75", Description: "Andon pipeline stage: Verify"},
	LabelStageDone:       {Name: LabelStageDone, Color: "5319E7", Description: "Andon pipeline stage: Done"},
}

const defaultCustomStageColor = "7057FF"

// PipelineLabelSpec returns the GitHub label metadata for a valid state:* or stage:* label,
// synthesizing sensible defaults for custom stage:<name> labels not in the built-in metadata map.
func PipelineLabelSpec(label string) (LabelSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if spec, ok := pipelineLabelSpecs[norm]; ok {
		return spec, true
	}
	if canon, ok := CanonicalStageLabel(norm); ok {
		slug := strings.TrimPrefix(canon, "stage:")
		return LabelSpec{
			Name:        canon,
			Color:       defaultCustomStageColor,
			Description: "Andon pipeline stage: " + titleCaseStageSlug(slug),
		}, true
	}
	return LabelSpec{}, false
}

func isValidStageSlug(slug string) bool {
	if len(slug) == 0 {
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

// HasStatePrefix reports whether label belongs to the state:* namespace.
func HasStatePrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "state:")
}

// HasStagePrefix reports whether label belongs to the stage:* namespace.
func HasStagePrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "stage:")
}

// CanonicalStateLabel returns the canonical state:* constant if label is valid.
func CanonicalStateLabel(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if slices.Contains(StateLabels, norm) {
		return norm, true
	}
	return "", false
}

// CanonicalStageLabel returns the normalized stage:<slug> label if it matches ^[a-z][a-z0-9-]*$.
func CanonicalStageLabel(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if !strings.HasPrefix(norm, "stage:") {
		return "", false
	}
	slug := strings.TrimPrefix(norm, "stage:")
	if !isValidStageSlug(slug) {
		return "", false
	}
	return norm, true
}

// IsStateLabel reports whether label is a canonical state:* label.
func IsStateLabel(label string) bool {
	_, ok := CanonicalStateLabel(label)
	return ok
}

// IsStageLabel reports whether label is a canonical stage:* label.
func IsStageLabel(label string) bool {
	_, ok := CanonicalStageLabel(label)
	return ok
}

// IsPipelineLabel reports whether label is a canonical state:* or stage:* label.
func IsPipelineLabel(label string) bool {
	return IsStateLabel(label) || IsStageLabel(label)
}

// HasPipelineLabels reports whether any label in labels uses the state:* or stage:* prefix.
func HasPipelineLabels(labels []string) bool {
	for _, l := range labels {
		if HasStatePrefix(l) || HasStagePrefix(l) {
			return true
		}
	}
	return false
}

// PipelineLabelState holds parsed state:* and stage:* labels from an Issue.
type PipelineLabelState struct {
	State         string   `json:"state,omitempty"`
	Stage         string   `json:"stage,omitempty"`
	States        []string `json:"states,omitempty"`
	Stages        []string `json:"stages,omitempty"`
	InvalidLabels []string `json:"invalidLabels,omitempty"`
}

// HasAny reports whether the Issue carries any state:* or stage:* label (valid or invalid).
func (s PipelineLabelState) HasAny() bool {
	return len(s.States) > 0 || len(s.Stages) > 0 || len(s.InvalidLabels) > 0
}

// Valid reports whether the Issue carries a valid, mutually exclusive (state:*, stage:*) pair.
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
		return "missing state:* label"
	}
	if len(s.States) > 1 {
		return fmt.Sprintf("conflicting state:* labels: %s", strings.Join(s.States, ", "))
	}
	if len(s.Stages) == 0 {
		return "missing stage:* label"
	}
	if len(s.Stages) > 1 {
		return fmt.Sprintf("conflicting stage:* labels: %s", strings.Join(s.Stages, ", "))
	}
	if (s.State == LabelStateDone) != (s.Stage == LabelStageDone) {
		return fmt.Sprintf("mismatched terminal labels: %s cannot pair with %s", s.State, s.Stage)
	}
	return ""
}

// ParsePipelineLabels inspects Issue label names and extracts state:* and stage:* dimensions.
func ParsePipelineLabels(labels []string) PipelineLabelState {
	var parsed PipelineLabelState
	seenInvalid := make(map[string]bool)

	for _, raw := range labels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if canon, ok := CanonicalStateLabel(trimmed); ok {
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
		if HasStatePrefix(trimmed) || HasStagePrefix(trimmed) {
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
// diff needed to set newState and/or newStage on an Issue. Passing "" preserves that dimension.
func PlanIssueLabelTransition(issueNum int, currentLabels []string, newState, newStage string) (LabelTransitionPlan, error) {
	if newState != "" {
		canon, ok := CanonicalStateLabel(newState)
		if !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid state label %q (expected one of: %s)", newState, strings.Join(StateLabels, ", "))
		}
		newState = canon
	}
	if newStage != "" {
		canon, ok := CanonicalStageLabel(newStage)
		if !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid stage label %q (expected stage:<name> matching ^[a-z][a-z0-9-]*$)", newStage)
		}
		newStage = canon
	}

	parsed := ParsePipelineLabels(currentLabels)
	plan := LabelTransitionPlan{
		IssueNumber: issueNum,
		State:       newState,
		Stage:       newStage,
	}
	if plan.State == "" {
		plan.State = parsed.State
	}
	if plan.Stage == "" {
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
		if newState != "" && HasStatePrefix(trimmed) {
			if lower == newState {
				hasTargetState = true
			} else if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		}
		if newStage != "" && HasStagePrefix(trimmed) {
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
	if newStage != "" && !hasTargetStage {
		plan.Add = append(plan.Add, newStage)
	}
	return plan, nil
}

// EnsurePipelineLabels idempotently creates any canonical state:* / stage:* labels present in labels
// on the target GitHub repository using `gh label create --force`.
func EnsurePipelineLabels(ctx context.Context, repoRoot string, labels []string) error {
	seen := make(map[string]bool)
	for _, raw := range labels {
		spec, ok := PipelineLabelSpec(raw)
		if !ok || seen[spec.Name] {
			continue
		}
		seen[spec.Name] = true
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

// SetIssueLabels fetches the Issue's current labels, ensures target pipeline labels exist on the
// repository, and applies a single idempotent `gh issue edit` removing conflicting labels in any
// mutated dimension. Passing "" for newState or newStage preserves that dimension.
func SetIssueLabels(ctx context.Context, cfg *shared.Config, issueNum int, newState, newStage string) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	if newState != "" {
		if _, ok := CanonicalStateLabel(newState); !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid state label %q (expected one of: %s)", newState, strings.Join(StateLabels, ", "))
		}
	}
	if newStage != "" {
		if _, ok := CanonicalStageLabel(newStage); !ok {
			return LabelTransitionPlan{}, fmt.Errorf("invalid stage label %q (expected stage:<name> matching ^[a-z][a-z0-9-]*$)", newStage)
		}
	}
	if newState == "" && newStage == "" {
		return LabelTransitionPlan{IssueNumber: issueNum}, nil
	}

	info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
		"issue", "view", strconv.Itoa(issueNum), "--json", "labels")
	if err != nil {
		return LabelTransitionPlan{}, err
	}
	return SetIssueLabelsWithCurrent(ctx, cfg, issueNum, extractLabelNames(info.Labels), newState, newStage)
}

// SetIssueLabelsWithCurrent applies a mutually exclusive state:*/stage:* label transition using an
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
	if len(plan.Add) > 0 {
		if err := EnsurePipelineLabels(ctx, repoRoot, plan.Add); err != nil {
			return err
		}
	}
	if _, _, err := shared.RunCommand(ctx, repoRoot, "gh", plan.EditArgs()...); err != nil {
		return err
	}
	return nil
}

// mergeCreateIssueLabels combines user-specified labels with initialized pipeline labels,
// enforcing mutual exclusion for any mutated state:*/stage:* dimension and deduplicating case-insensitively.
func mergeCreateIssueLabels(userLabels []string, targetState, targetStage string) []string {
	out := make([]string, 0, len(userLabels)+2)
	seen := make(map[string]bool)

	for _, raw := range userLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if targetState != "" && HasStatePrefix(trimmed) {
			continue
		}
		if targetStage != "" && HasStagePrefix(trimmed) {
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
	if targetStage != "" && !seen[targetStage] {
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
