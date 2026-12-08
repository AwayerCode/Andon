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

// LabelSpec describes the GitHub metadata for a canonical Data, task, or status label.
type LabelSpec struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// LabelTransitionPlan describes the exact atomic label diff for a GitHub Issue.
type LabelTransitionPlan struct {
	IssueNumber int      `json:"issue,omitempty"`
	Add         []string `json:"add,omitempty"`
	Remove      []string `json:"remove,omitempty"`
	Task        string   `json:"task,omitempty"`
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

func ensureDataLabelsHTTP(ctx context.Context, target githubTarget, specs []LabelSpec) (map[string]string, error) {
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
		if ensureErr := ensureLabelSpecs(ctx, repoRoot, collectDataLabelSpecs(plan.Add)); ensureErr != nil {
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
		specs := collectDataLabelSpecs(missing)
		if len(specs) > 0 {
			createdIDs, err := ensureDataLabelsHTTP(ctx, target, specs)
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
		specs := collectDataLabelSpecs(plan.Add)
		if len(specs) > 0 {
			createdIDs, ensureErr := ensureDataLabelsHTTP(ctx, target, specs)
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

// mergeCreateIssueLabels combines user-specified labels with the initialized Data status::* label,
// stripping conflicting status::*/claim::* labels and deduplicating case-insensitively.
func mergeCreateIssueLabels(userLabels []string, targetStatus string) []string {
	out := make([]string, 0, len(userLabels)+1)
	seen := make(map[string]bool)

	for _, raw := range userLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if targetStatus != "" && (HasStatusPrefix(trimmed) || HasClaimPrefix(trimmed)) {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	if targetStatus != "" && !seen[targetStatus] {
		seen[targetStatus] = true
		out = append(out, targetStatus)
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
	if plan.Task != "" {
		payload["task"] = plan.Task
	}
	if plan.Status != "" {
		payload["status"] = plan.Status
	}
	if plan.Claim != "" {
		payload["claim"] = plan.Claim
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
		if !ok {
			spec, ok = TaskStatusLabelSpec(raw)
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
		_, err := ensureDataLabelsHTTP(ctx, target, specs)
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

// EnsureStatusLabels idempotently creates any canonical status::* / claim::<role> labels present
// in labels on the target GitHub repository.
func EnsureStatusLabels(ctx context.Context, repoRoot string, labels []string) error {
	return EnsureDataLabels(ctx, repoRoot, labels)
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

// TransitionStatusWithCurrent applies a validated status::* label transition using an already-fetched
// snapshot of the Issue's current labels (performing zero network calls when already at target).
func TransitionStatusWithCurrent(ctx context.Context, cfg *shared.Config, issueNum int, currentLabels []string, targetStatus string, clearClaim bool) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	plan, err := PlanStatusTransition(issueNum, currentLabels, targetStatus, clearClaim)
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

// UnblockMarker represents a structured machine-parseable unblock recovery anchor comment.
type UnblockMarker struct {
	Task      string    `json:"task"`
	Timestamp time.Time `json:"timestamp"`
}

// FormatUnblockMarker renders the canonical HTML comment marker for an unblock recovery anchor.
func FormatUnblockMarker(task string, ts time.Time) string {
	return fmt.Sprintf("<!-- andon:unblock task=%s ts=%s -->",
		strings.ToLower(strings.TrimSpace(task)),
		ts.UTC().Format(time.RFC3339))
}

// FormatBlockComment renders a structured block-reason comment body.
func FormatBlockComment(task, reason string, ts time.Time) string {
	normTask := strings.ToLower(strings.TrimSpace(task))
	return fmt.Sprintf("<!-- andon:block task=%s ts=%s -->\n\nBlocked on `%s` (`%s`): %s",
		normTask,
		ts.UTC().Format(time.RFC3339),
		normTask,
		LabelStatusBlock,
		strings.TrimSpace(reason))
}

var andonMarkerRe = regexp.MustCompile(`<!--\s*andon:(claim|release|recovery|escalate|unblock|block)\b([^>]*)-->`)

type timelineMarkerEvent struct {
	kind          string
	claim         ClaimMarker
	release       ReleaseMarker
	recovery      RecoveryMarker
	unblock       UnblockMarker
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
			case "unblock":
				task, okTask := CanonicalTaskLabel(attrs["task"])
				if !okTask {
					continue
				}
				events = append(events, timelineMarkerEvent{
					kind: "unblock",
					unblock: UnblockMarker{
						Task:      task,
						Timestamp: ts,
					},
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

// ParseUnblockMarker extracts the first valid UnblockMarker from a comment body.
func ParseUnblockMarker(body string) (UnblockMarker, bool) {
	for _, ev := range extractBodyMarkers(body) {
		if ev.kind == "unblock" {
			return ev.unblock, true
		}
	}
	return UnblockMarker{}, false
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

// Canonical orthogonal task::* (stage) and status::* (execution state) labels.
// Note: LabelStatusDone ("status::done") is shared with the legacy status::* constants above.
const (
	LabelTaskDesign    = "task::design"
	LabelTaskImplement = "task::implement"
	LabelTaskVerify    = "task::verify"

	LabelStatusTodo       = "status::todo"
	LabelStatusInProgress = "status::in-progress"
	LabelStatusBlock      = "status::block"
)

// TaskLabels lists all canonical mutually exclusive task::* stage labels in lifecycle order.
var TaskLabels = []string{
	LabelTaskDesign,
	LabelTaskImplement,
	LabelTaskVerify,
}

// TaskStatusLabels lists all canonical mutually exclusive status::* execution labels in lifecycle order.
var TaskStatusLabels = []string{
	LabelStatusTodo,
	LabelStatusInProgress,
	LabelStatusBlock,
	LabelStatusDone,
}

var taskStatusLabelSpecs = map[string]LabelSpec{
	LabelTaskDesign:       {Name: LabelTaskDesign, Color: "7057FF", Description: "Andon task stage: design"},
	LabelTaskImplement:    {Name: LabelTaskImplement, Color: "1D76DB", Description: "Andon task stage: implement"},
	LabelTaskVerify:       {Name: LabelTaskVerify, Color: "FBCA04", Description: "Andon task stage: verify"},
	LabelStatusTodo:       {Name: LabelStatusTodo, Color: "EDEDED", Description: "Andon task status: todo"},
	LabelStatusInProgress: {Name: LabelStatusInProgress, Color: "0075CA", Description: "Andon task status: in-progress"},
	LabelStatusBlock:      {Name: LabelStatusBlock, Color: "B60205", Description: "Andon task status: blocked"},
	LabelStatusDone:       {Name: LabelStatusDone, Color: "0E8A16", Description: "Andon task status: done"},
}

// HasTaskPrefix reports whether label belongs to the task::* namespace.
func HasTaskPrefix(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "task::")
}

// CanonicalTaskLabel returns the canonical task::* constant if label is valid.
func CanonicalTaskLabel(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if slices.Contains(TaskLabels, norm) {
		return norm, true
	}
	return "", false
}

// CanonicalTaskStatusLabel returns the canonical execution status::* constant if label is valid.
func CanonicalTaskStatusLabel(label string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	if slices.Contains(TaskStatusLabels, norm) {
		return norm, true
	}
	return "", false
}

// IsTaskLabel reports whether label is a canonical task::* label.
func IsTaskLabel(label string) bool {
	_, ok := CanonicalTaskLabel(label)
	return ok
}

// IsTaskStatusLabel reports whether label is a canonical execution status::* label.
func IsTaskStatusLabel(label string) bool {
	_, ok := CanonicalTaskStatusLabel(label)
	return ok
}

// TaskForRole maps a canonical role name ("design", "implement", "verify") to its task::* label.
func TaskForRole(role string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case RoleDesign:
		return LabelTaskDesign, true
	case RoleImplement:
		return LabelTaskImplement, true
	case RoleVerify:
		return LabelTaskVerify, true
	default:
		return "", false
	}
}

// RoleForTask maps a canonical task::* label to its corresponding role name.
func RoleForTask(task string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(task)) {
	case LabelTaskDesign:
		return RoleDesign, true
	case LabelTaskImplement:
		return RoleImplement, true
	case LabelTaskVerify:
		return RoleVerify, true
	default:
		return "", false
	}
}

// TaskStatusLabelSpec returns the GitHub label metadata for a valid orthogonal task::* or status::* label.
func TaskStatusLabelSpec(label string) (LabelSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(label))
	spec, ok := taskStatusLabelSpecs[norm]
	return spec, ok
}

func collectTaskStatusLabelSpecs(labels []string) []LabelSpec {
	seen := make(map[string]bool)
	specs := make([]LabelSpec, 0, len(labels))
	for _, raw := range labels {
		spec, ok := TaskStatusLabelSpec(raw)
		if !ok || seen[spec.Name] {
			continue
		}
		seen[spec.Name] = true
		specs = append(specs, spec)
	}
	return specs
}

// EnsureTaskStatusLabels idempotently creates any canonical orthogonal task::* / status::*
// labels present in labels on the target GitHub repository.
func EnsureTaskStatusLabels(ctx context.Context, repoRoot string, labels []string) error {
	return ensureLabelSpecs(ctx, repoRoot, collectTaskStatusLabelSpecs(labels))
}

// TaskStatusState holds parsed orthogonal task::* and status::* labels from a GitHub Issue.
type TaskStatusState struct {
	Managed       bool     `json:"managed"`
	Valid         bool     `json:"valid"`
	Task          string   `json:"task,omitempty"`
	Role          string   `json:"role,omitempty"`
	Status        string   `json:"status,omitempty"`
	Tasks         []string `json:"tasks,omitempty"`
	Statuses      []string `json:"statuses,omitempty"`
	InvalidLabels []string `json:"invalidLabels,omitempty"`
	Errors        []string `json:"errors,omitempty"`
	Error         string   `json:"error,omitempty"`
}

// ParseTaskStatusLabels inspects Issue label names and parses orthogonal task::* and status::*
// dimensions. Issues with neither task::* nor status::* are unmanaged; Issues with partial,
// duplicate, or invalid task::*/status::* labels are managed with structured parse errors.
func ParseTaskStatusLabels(labels []string) TaskStatusState {
	var parsed TaskStatusState
	seenInvalid := make(map[string]bool)

	for _, raw := range labels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if canon, ok := CanonicalTaskLabel(trimmed); ok {
			if !slices.Contains(parsed.Tasks, canon) {
				parsed.Tasks = append(parsed.Tasks, canon)
			}
			continue
		}
		if canon, ok := CanonicalTaskStatusLabel(trimmed); ok {
			if !slices.Contains(parsed.Statuses, canon) {
				parsed.Statuses = append(parsed.Statuses, canon)
			}
			continue
		}
		if HasTaskPrefix(trimmed) || HasStatusPrefix(trimmed) {
			key := strings.ToLower(trimmed)
			if !seenInvalid[key] {
				seenInvalid[key] = true
				parsed.InvalidLabels = append(parsed.InvalidLabels, trimmed)
			}
		}
	}

	parsed.Managed = len(parsed.Tasks) > 0 || len(parsed.Statuses) > 0 || len(parsed.InvalidLabels) > 0
	if !parsed.Managed {
		return parsed
	}

	if len(parsed.Tasks) == 1 {
		parsed.Task = parsed.Tasks[0]
		parsed.Role, _ = RoleForTask(parsed.Task)
	}
	if len(parsed.Statuses) == 1 {
		parsed.Status = parsed.Statuses[0]
	}

	if len(parsed.InvalidLabels) > 0 {
		parsed.Errors = append(parsed.Errors, fmt.Sprintf("invalid task/status label(s): %s", strings.Join(parsed.InvalidLabels, ", ")))
	}
	if len(parsed.Tasks) == 0 {
		parsed.Errors = append(parsed.Errors, "missing task::* label")
	} else if len(parsed.Tasks) > 1 {
		parsed.Errors = append(parsed.Errors, fmt.Sprintf("conflicting task::* labels: %s", strings.Join(parsed.Tasks, ", ")))
	}
	if len(parsed.Statuses) == 0 {
		parsed.Errors = append(parsed.Errors, "missing status::* label")
	} else if len(parsed.Statuses) > 1 {
		parsed.Errors = append(parsed.Errors, fmt.Sprintf("conflicting status::* labels: %s", strings.Join(parsed.Statuses, ", ")))
	}

	if len(parsed.Errors) == 0 {
		parsed.Valid = true
	} else {
		parsed.Error = strings.Join(parsed.Errors, "; ")
	}
	return parsed
}

// ValidateTaskStatusTransition validates whether transitioning from (fromTask, fromStatus)
// to (toTask, toStatus) is permitted by the orthogonal task::* x status::* state machine.
// Both fromTask and fromStatus may be empty for initial enrollment of an unmanaged Issue.
func ValidateTaskStatusTransition(fromTask, fromStatus, toTask, toStatus string) error {
	toTaskCanon, ok := CanonicalTaskLabel(toTask)
	if !ok {
		return fmt.Errorf("invalid target task label %q (expected one of: %s)", toTask, strings.Join(TaskLabels, ", "))
	}
	toStatusCanon, ok := CanonicalTaskStatusLabel(toStatus)
	if !ok {
		return fmt.Errorf("invalid target status label %q (expected one of: %s)", toStatus, strings.Join(TaskStatusLabels, ", "))
	}

	fromTaskTrim := strings.TrimSpace(fromTask)
	fromStatusTrim := strings.TrimSpace(fromStatus)

	// Unmanaged / initial enrollment.
	if fromTaskTrim == "" && fromStatusTrim == "" {
		if toStatusCanon == LabelStatusTodo && (toTaskCanon == LabelTaskDesign || toTaskCanon == LabelTaskImplement) {
			return nil
		}
		if toStatusCanon == LabelStatusBlock {
			return nil
		}
		return fmt.Errorf("illegal task/status transition: <none> -> (%s, %s)", toTaskCanon, toStatusCanon)
	}
	if fromTaskTrim == "" || fromStatusTrim == "" {
		return fmt.Errorf("incomplete source task/status state: task=%q status=%q", fromTask, fromStatus)
	}

	fromTaskCanon, ok := CanonicalTaskLabel(fromTaskTrim)
	if !ok {
		return fmt.Errorf("invalid source task label %q (expected one of: %s)", fromTask, strings.Join(TaskLabels, ", "))
	}
	fromStatusCanon, ok := CanonicalTaskStatusLabel(fromStatusTrim)
	if !ok {
		return fmt.Errorf("invalid source status label %q (expected one of: %s)", fromStatus, strings.Join(TaskStatusLabels, ", "))
	}

	// Same-task transitions.
	if fromTaskCanon == toTaskCanon {
		if fromStatusCanon == toStatusCanon {
			return nil
		}
		switch fromStatusCanon {
		case LabelStatusTodo:
			if toStatusCanon == LabelStatusInProgress || toStatusCanon == LabelStatusBlock {
				return nil
			}
		case LabelStatusInProgress:
			if toStatusCanon == LabelStatusTodo || toStatusCanon == LabelStatusBlock || toStatusCanon == LabelStatusDone {
				return nil
			}
		case LabelStatusBlock:
			if toStatusCanon == LabelStatusTodo {
				return nil
			}
		case LabelStatusDone:
			// Terminal within the same task; no same-task exit transitions.
		}
		return fmt.Errorf("illegal task/status transition: (%s, %s) -> (%s, %s)", fromTaskCanon, fromStatusCanon, toTaskCanon, toStatusCanon)
	}

	// Cross-task handoffs (all land in status::todo).
	if toStatusCanon == LabelStatusTodo {
		switch {
		case fromTaskCanon == LabelTaskDesign && toTaskCanon == LabelTaskImplement &&
			(fromStatusCanon == LabelStatusInProgress || fromStatusCanon == LabelStatusDone):
			return nil
		case fromTaskCanon == LabelTaskImplement && toTaskCanon == LabelTaskVerify &&
			(fromStatusCanon == LabelStatusInProgress || fromStatusCanon == LabelStatusDone):
			return nil
		case fromTaskCanon == LabelTaskVerify && toTaskCanon == LabelTaskImplement &&
			fromStatusCanon == LabelStatusInProgress:
			return nil
		}
	}

	return fmt.Errorf("illegal task/status transition: (%s, %s) -> (%s, %s)", fromTaskCanon, fromStatusCanon, toTaskCanon, toStatusCanon)
}

// PlanTaskStatusTransition computes the atomic label diff needed to move an Issue to
// (targetTask, targetStatus), enforcing legal transitions, single-label mutual exclusion
// per dimension, and stripping stale task::*/status::*/claim::* labels while preserving
// unrelated user labels.
func PlanTaskStatusTransition(issueNum int, currentLabels []string, targetTask, targetStatus string) (LabelTransitionPlan, error) {
	targetTaskCanon, ok := CanonicalTaskLabel(targetTask)
	if !ok {
		return LabelTransitionPlan{}, fmt.Errorf("invalid target task label %q (expected one of: %s)", targetTask, strings.Join(TaskLabels, ", "))
	}
	targetStatusCanon, ok := CanonicalTaskStatusLabel(targetStatus)
	if !ok {
		return LabelTransitionPlan{}, fmt.Errorf("invalid target status label %q (expected one of: %s)", targetStatus, strings.Join(TaskStatusLabels, ", "))
	}

	parsed := ParseTaskStatusLabels(currentLabels)
	switch {
	case !parsed.Managed:
		if err := ValidateTaskStatusTransition("", "", targetTaskCanon, targetStatusCanon); err != nil {
			return LabelTransitionPlan{}, err
		}
	case parsed.Valid:
		if err := ValidateTaskStatusTransition(parsed.Task, parsed.Status, targetTaskCanon, targetStatusCanon); err != nil {
			return LabelTransitionPlan{}, err
		}
	default:
		// Malformed/partial/duplicate task::* or status::* labels may only be repaired by blocking.
		if targetStatusCanon != LabelStatusBlock {
			return LabelTransitionPlan{}, fmt.Errorf("cannot transition issue #%d with invalid task/status labels (%s) to (%s, %s)", issueNum, parsed.Error, targetTaskCanon, targetStatusCanon)
		}
	}

	plan := LabelTransitionPlan{
		IssueNumber: issueNum,
		Task:        targetTaskCanon,
		Status:      targetStatusCanon,
	}

	hasTargetTask := false
	hasTargetStatus := false
	seenRemove := make(map[string]bool)

	for _, raw := range currentLabels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		switch {
		case HasTaskPrefix(trimmed):
			if lower == targetTaskCanon {
				hasTargetTask = true
			} else if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		case HasStatusPrefix(trimmed):
			if lower == targetStatusCanon {
				hasTargetStatus = true
			} else if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		case HasClaimPrefix(trimmed):
			if !seenRemove[lower] {
				seenRemove[lower] = true
				plan.Remove = append(plan.Remove, trimmed)
			}
		}
	}

	if !hasTargetTask {
		plan.Add = append(plan.Add, targetTaskCanon)
	}
	if !hasTargetStatus {
		plan.Add = append(plan.Add, targetStatusCanon)
	}
	return plan, nil
}

// TransitionTask fetches an Issue's current labels, validates the orthogonal task::* x status::*
// transition, and applies an atomic label update via GraphQL/REST (with `gh` CLI fallback),
// creating missing canonical labels idempotently and writing no comment spam.
func TransitionTask(ctx context.Context, cfg *shared.Config, issueNum int, targetTask, targetStatus string) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	targetTaskCanon, ok := CanonicalTaskLabel(targetTask)
	if !ok {
		return LabelTransitionPlan{}, fmt.Errorf("invalid target task label %q (expected one of: %s)", targetTask, strings.Join(TaskLabels, ", "))
	}
	targetStatusCanon, ok := CanonicalTaskStatusLabel(targetStatus)
	if !ok {
		return LabelTransitionPlan{}, fmt.Errorf("invalid target status label %q (expected one of: %s)", targetStatus, strings.Join(TaskStatusLabels, ", "))
	}

	if target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot); ok {
		state, err := fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, []string{targetTaskCanon, targetStatusCanon})
		if err != nil {
			return LabelTransitionPlan{}, err
		}
		plan, err := PlanTaskStatusTransition(issueNum, state.currentLabels, targetTaskCanon, targetStatusCanon)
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
	plan, err := PlanTaskStatusTransition(issueNum, extractLabelNames(info.Labels), targetTaskCanon, targetStatusCanon)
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

// TransitionTaskWithCurrent applies a validated orthogonal task::* x status::* transition using
// an already-fetched snapshot of the Issue's current labels (performing zero network calls when
// already at target).
func TransitionTaskWithCurrent(ctx context.Context, cfg *shared.Config, issueNum int, currentLabels []string, targetTask, targetStatus string) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	plan, err := PlanTaskStatusTransition(issueNum, currentLabels, targetTask, targetStatus)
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

// BlockIssue posts a structured block reason comment and transitions the Issue to
// (currentTask, status::block), preserving its task::* stage label. If currentTask is empty,
// the Issue's existing single canonical task::* label is preserved.
func BlockIssue(ctx context.Context, cfg *shared.Config, issueNum int, currentTask, reason string) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
	}
	trimmedReason := strings.TrimSpace(reason)
	if trimmedReason == "" {
		return fmt.Errorf("block reason cannot be empty")
	}

	explicitTask := ""
	if strings.TrimSpace(currentTask) != "" {
		var ok bool
		explicitTask, ok = CanonicalTaskLabel(currentTask)
		if !ok {
			return fmt.Errorf("invalid task label %q (expected one of: %s)", currentTask, strings.Join(TaskLabels, ", "))
		}
	}

	var (
		currentLabels []string
		state         issueLabelLookupState
		useHT         bool
	)
	target, ok := resolveGitHubTarget(ctx, cfg.RepoRoot)
	if ok {
		useHT = true
		lookup := []string{LabelStatusBlock}
		if explicitTask != "" {
			lookup = append(lookup, explicitTask)
		}
		var err error
		state, err = fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, lookup)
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

	targetTask := explicitTask
	if targetTask == "" {
		parsed := ParseTaskStatusLabels(currentLabels)
		if parsed.Task == "" {
			return fmt.Errorf("cannot block issue #%d: current task::* label is missing or ambiguous; specify currentTask", issueNum)
		}
		targetTask = parsed.Task
	}

	plan, err := PlanTaskStatusTransition(issueNum, currentLabels, targetTask, LabelStatusBlock)
	if err != nil {
		return err
	}

	comment := FormatBlockComment(targetTask, trimmedReason, time.Now().UTC())
	if err := CommentIssue(ctx, cfg, issueNum, comment); err != nil {
		return fmt.Errorf("failed to post block comment on issue #%d: %w", issueNum, err)
	}
	if plan.IsNoop() {
		return nil
	}
	if useHT {
		return applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs)
	}
	return applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan)
}

// UnblockIssue verifies the Issue is at status::block with a valid task::* label, posts a
// structured `<!-- andon:unblock task=<task::*> ts=<RFC3339> -->` anchor comment (resetting
// online rework counting), and transitions status::block -> status::todo preserving task::*.
func UnblockIssue(ctx context.Context, cfg *shared.Config, issueNum int) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return fmt.Errorf("issue number must be positive, got %d", issueNum)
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
		state, err = fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, []string{LabelStatusTodo})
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

	parsed := ParseTaskStatusLabels(currentLabels)
	if !parsed.Managed {
		return fmt.Errorf("cannot unblock issue #%d: issue has no task::*/status::* labels", issueNum)
	}
	if !parsed.Valid {
		return fmt.Errorf("cannot unblock issue #%d: invalid task/status labels (%s)", issueNum, parsed.Error)
	}
	if parsed.Status != LabelStatusBlock {
		return fmt.Errorf("cannot unblock issue #%d: current status is %q, expected %s", issueNum, parsed.Status, LabelStatusBlock)
	}

	plan, err := PlanTaskStatusTransition(issueNum, currentLabels, parsed.Task, LabelStatusTodo)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	comment := fmt.Sprintf("%s\n\nUnblocked `%s`: transitioned from `%s` to `%s`.", FormatUnblockMarker(parsed.Task, now), parsed.Task, LabelStatusBlock, LabelStatusTodo)
	if err := CommentIssue(ctx, cfg, issueNum, comment); err != nil {
		return fmt.Errorf("failed to post unblock anchor comment on issue #%d: %w", issueNum, err)
	}
	if plan.IsNoop() {
		return nil
	}
	if useHT {
		return applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs)
	}
	return applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan)
}

// PromoteDesignTask verifies an Issue is at task::design + status::done and transitions it
// atomically to task::implement + status::todo without posting machine comments.
func PromoteDesignTask(ctx context.Context, cfg *shared.Config, issueNum int) (LabelTransitionPlan, error) {
	if cfg == nil {
		return LabelTransitionPlan{}, fmt.Errorf("config cannot be nil")
	}
	if issueNum <= 0 {
		return LabelTransitionPlan{}, fmt.Errorf("issue number must be positive, got %d", issueNum)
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
		state, err = fetchIssueAndLabelIDsHTTP(ctx, target, issueNum, []string{LabelTaskImplement, LabelStatusTodo})
		if err != nil {
			return LabelTransitionPlan{}, err
		}
		currentLabels = state.currentLabels
	} else {
		info, err := shared.RunJSON[ghIssueInfo](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "labels")
		if err != nil {
			return LabelTransitionPlan{}, err
		}
		currentLabels = extractLabelNames(info.Labels)
	}

	parsed := ParseTaskStatusLabels(currentLabels)
	if !parsed.Managed {
		return LabelTransitionPlan{}, fmt.Errorf("cannot promote issue #%d: issue has no task::*/status::* labels", issueNum)
	}
	if !parsed.Valid {
		return LabelTransitionPlan{}, fmt.Errorf("cannot promote issue #%d: invalid task/status labels (%s)", issueNum, parsed.Error)
	}
	if parsed.Task != LabelTaskDesign || parsed.Status != LabelStatusDone {
		return LabelTransitionPlan{}, fmt.Errorf("cannot promote issue #%d: current state is (%s, %s), expected (%s, %s)", issueNum, parsed.Task, parsed.Status, LabelTaskDesign, LabelStatusDone)
	}

	plan, err := PlanTaskStatusTransition(issueNum, currentLabels, LabelTaskImplement, LabelStatusTodo)
	if err != nil {
		return LabelTransitionPlan{}, err
	}
	if plan.IsNoop() {
		return plan, nil
	}
	if useHT {
		if err := applyLabelTransitionPlanHTTP(ctx, target, plan, state.issueID, state.issueLabelIDs, state.repoLabelIDs); err != nil {
			return plan, err
		}
		return plan, nil
	}
	if err := applyLabelTransitionPlan(ctx, cfg.RepoRoot, plan); err != nil {
		return plan, err
	}
	return plan, nil
}
