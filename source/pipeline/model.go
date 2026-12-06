package pipeline

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/github"
)

// DefaultMaxRounds is the default maximum number of REQUEST_CHANGES rework rounds
// before a task is halted in stage::<name>::error.
const DefaultMaxRounds = 3

// PipelineState represents the assembly-line power state of the Pipeline domain model.
type PipelineState string

const (
	PipelineOff   PipelineState = "off"
	PipelinePause PipelineState = "pause"
	PipelineOn    PipelineState = "on"
)

// Valid reports whether s is a canonical PipelineState.
func (s PipelineState) Valid() bool {
	switch s {
	case PipelineOff, PipelinePause, PipelineOn:
		return true
	default:
		return false
	}
}

// Title returns the capitalized domain display label for s.
func (s PipelineState) Title() string {
	switch s {
	case PipelineOff:
		return "Off"
	case PipelinePause:
		return "Pause"
	case PipelineOn:
		return "On"
	default:
		return ""
	}
}

// TaskState represents the authoritative Task.state dimension parsed strictly from GitHub task::* labels.
type TaskState string

const (
	StateReady      TaskState = "ready"
	StateInProgress TaskState = "in-progress"
	StateDone       TaskState = "done"
)

// Valid reports whether s is a canonical TaskState.
func (s TaskState) Valid() bool {
	switch s {
	case StateReady, StateInProgress, StateDone:
		return true
	default:
		return false
	}
}

// Label returns the canonical GitHub task::* label for s, or "" if invalid.
func (s TaskState) Label() string {
	switch s {
	case StateReady:
		return github.LabelTaskReady
	case StateInProgress:
		return github.LabelTaskInProgress
	case StateDone:
		return github.LabelTaskDone
	default:
		return ""
	}
}

// Title returns the domain display name for s.
func (s TaskState) Title() string {
	switch s {
	case StateReady:
		return "Ready"
	case StateInProgress:
		return "InProgress"
	case StateDone:
		return "Done"
	default:
		return ""
	}
}

// StageState represents the unified 4-state lifecycle of an active Task's current Stage,
// persisted via GitHub stage::<name>::<pending|waiting|running|error> labels.
type StageState string

const (
	StagePending StageState = "pending"
	StageWaiting StageState = "waiting"
	StageRunning StageState = "running"
	StageError   StageState = "error"
)

// Valid reports whether s is a canonical StageState.
func (s StageState) Valid() bool {
	switch s {
	case StagePending, StageWaiting, StageRunning, StageError:
		return true
	default:
		return false
	}
}

// Title returns the capitalized domain display label for s.
func (s StageState) Title() string {
	switch s {
	case StagePending:
		return "Pending"
	case StageWaiting:
		return "Waiting"
	case StageRunning:
		return "Running"
	case StageError:
		return "Error"
	default:
		return ""
	}
}

// StageID represents the authoritative Task.stage identifier parsed from GitHub stage::<name>::<state> labels
// (or StageDone for the terminal Kanban Done column).
type StageID string

const (
	StageDesign    StageID = "design"
	StageImplement StageID = "implement"
	StageVerify    StageID = "verify"
	StageDone      StageID = "done"
)

// ColumnSpec describes a single Kanban column derived dynamically from a Pipeline.
type ColumnSpec struct {
	ID    StageID `json:"id"`
	Title string  `json:"title"`
}

// BoardColumns lists the four default Kanban columns in strict 1:1 lifecycle order with Task.Stage.
var BoardColumns = []StageID{
	StageDesign,
	StageImplement,
	StageVerify,
	StageDone,
}

func isValidStageID(raw string) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] < 'a' || raw[0] > 'z' {
		return false
	}
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

// Valid reports whether s is a valid lowercase stage identifier matching ^[a-z][a-z0-9-]*$.
func (s StageID) Valid() bool {
	return isValidStageID(string(s))
}

// Label returns the canonical GitHub stage::<name>::<state> label for s and st, or "" if invalid.
func (s StageID) Label(st StageState) string {
	return github.StageLabel(string(s), string(st))
}

// Title returns the domain display name for s (e.g. Design | Implement | Verify | Done, or title-cased slug).
func (s StageID) Title() string {
	switch s {
	case StageDesign:
		return "Design"
	case StageImplement:
		return "Implement"
	case StageVerify:
		return "Verify"
	case StageDone:
		return "Done"
	default:
		if !s.Valid() {
			return ""
		}
		parts := strings.Split(string(s), "-")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p == "" {
				continue
			}
			out = append(out, strings.ToUpper(p[:1])+p[1:])
		}
		return strings.Join(out, " ")
	}
}

// PendingAction represents the GitHub label transition recommended by read-only Scan
// for the Controller to apply when Pipeline == On.
type PendingAction string

const (
	PendingActionNone             PendingAction = ""
	PendingActionError            PendingAction = "error"
	PendingActionSyncStageState   PendingAction = "sync-stage-state"
	PendingActionRoute            PendingAction = "route"
	PendingActionRouteToImplement PendingAction = "route-to-implement"
)

// WorkKind classifies the specific pull-based work unit within a Stage.
type WorkKind string

const (
	WorkNone             WorkKind = ""
	WorkVerifyCloseout   WorkKind = "verify-closeout"
	WorkVerifyReview     WorkKind = "verify-review"
	WorkImplementRework  WorkKind = "implement-rework"
	WorkImplementInitial WorkKind = "implement-initial"
	WorkDesign           WorkKind = "design"
)

// ParseTaskState converts a canonical GitHub task::* label into a TaskState.
func ParseTaskState(label string) (TaskState, bool) {
	canon, ok := github.CanonicalTaskLabel(label)
	if !ok {
		return "", false
	}
	switch canon {
	case github.LabelTaskReady:
		return StateReady, true
	case github.LabelTaskInProgress:
		return StateInProgress, true
	case github.LabelTaskDone:
		return StateDone, true
	default:
		return "", false
	}
}

// ParseStageLabel converts a valid GitHub stage::<name>::<state> label into (StageID, StageState).
func ParseStageLabel(label string) (StageID, StageState, bool) {
	slug, st, ok := github.ParseStageLabelParts(label)
	if !ok {
		return "", "", false
	}
	id := StageID(slug)
	state := StageState(st)
	if !id.Valid() || id == StageDone || !state.Valid() {
		return "", "", false
	}
	return id, state, true
}

// ParsedLabels holds the result of parsing GitHub task::* and stage::* labels on an Issue.
type ParsedLabels struct {
	Enrolled      bool
	State         TaskState
	Stage         StageID
	StageState    StageState
	HasTaskDone   bool
	InvalidLabels []string
	Err           string
}

// Valid reports whether the Issue is enrolled in the pipeline with a valid (task::*, stage::*) configuration.
func (p ParsedLabels) Valid() bool {
	return p.Enrolled && p.Err == ""
}

// ParseTaskLabels parses an Issue's GitHub labels into TaskState, StageID, and StageState dimensions.
// Issues carrying neither task::* nor stage::* labels return Enrolled == false and are ignored.
func ParseTaskLabels(labels []string) ParsedLabels {
	raw := github.ParsePipelineLabels(labels)
	if !raw.HasAny() {
		return ParsedLabels{}
	}

	hasInvalidTask := false
	hasInvalidStage := false
	for _, inv := range raw.InvalidLabels {
		if github.HasTaskPrefix(inv) {
			hasInvalidTask = true
		}
		if github.HasStagePrefix(inv) {
			hasInvalidStage = true
		}
	}

	out := ParsedLabels{
		Enrolled:      true,
		HasTaskDone:   slices.Contains(raw.States, github.LabelTaskDone),
		InvalidLabels: slices.Clone(raw.InvalidLabels),
		Err:           raw.ValidationError(),
	}
	if !hasInvalidTask && raw.State != "" {
		if st, ok := ParseTaskState(raw.State); ok {
			out.State = st
		}
	}
	if !hasInvalidStage && raw.Stage != "" {
		if sg, sgState, ok := ParseStageLabel(raw.Stage); ok {
			out.Stage = sg
			out.StageState = sgState
		}
	}
	return out
}

// Task represents an enrolled pipeline Issue, its bound PR facts, and evaluated stage state.
type Task struct {
	IssueNumber     int      `json:"issueNumber"`
	IssueTitle      string   `json:"issueTitle"`
	IssueURL        string   `json:"issueUrl"`
	Labels          []string `json:"labels,omitempty"`
	Scope           []string `json:"scope,omitempty"`
	DependsOn       []int    `json:"dependsOn,omitempty"`
	UnsatisfiedDeps []int    `json:"unsatisfiedDeps,omitempty"`

	// Authoritative GitHub label dimensions (never auto-rewritten by Scan).
	State      TaskState  `json:"state"`
	Stage      StageID    `json:"stage,omitempty"`
	StageState StageState `json:"stageState,omitempty"`

	// Bound Pull Request facts (0..1 normally; >1 triggers inconsistency error).
	OpenPRCount int    `json:"openPrCount,omitempty"`
	PRNumber    int    `json:"prNumber,omitempty"`
	PRTitle     string `json:"prTitle,omitempty"`
	PRURL       string `json:"prUrl,omitempty"`
	PRHeadRef   string `json:"prHeadRef,omitempty"`
	PRHeadOID   string `json:"prHeadOid,omitempty"`
	PRIsDraft   bool   `json:"prIsDraft,omitempty"`

	// Observed CI and review metadata.
	CISummary    string `json:"ciSummary,omitempty"`
	ReviewRounds int    `json:"reviewRounds,omitempty"`

	// In-process evaluation and pending label sync state (non-persisted).
	WorkKind             WorkKind      `json:"workKind,omitempty"`
	WaitReason           string        `json:"waitReason,omitempty"`
	BlockReason          string        `json:"blockReason,omitempty"`
	PendingAction        PendingAction `json:"pendingAction,omitempty"`
	PendingTaskState     TaskState     `json:"pendingTaskState,omitempty"`
	PendingRouteTarget   StageID       `json:"pendingRouteTarget,omitempty"`
	PendingStageState    StageState    `json:"pendingStageState,omitempty"`
	ConflictWith         int           `json:"conflictWith,omitempty"`
	Detail               string        `json:"detail,omitempty"`
	SubPriority          int           `json:"-"`
	IsRework             bool          `json:"-"`
	ObservedStageState   StageState    `json:"-"`
	LatestBlockedComment string        `json:"-"`
}

// BoardColumn maps a Task to one of the four default Kanban columns
// (Design | Implement | Verify | Done), falling back malformed/unknown stage tasks to Design.
func (t Task) BoardColumn() StageID {
	if (t.State == StateDone && t.IsConsistent()) || t.Stage == StageDone {
		return StageDone
	}
	if slices.Contains(BoardColumns, t.Stage) {
		return t.Stage
	}
	return StageDesign
}

// IsConsistent reports whether this task passed label integrity and label-vs-fact consistency gates.
func (t Task) IsConsistent() bool {
	return t.BlockReason == "" && t.PendingAction != PendingActionError
}

// IsDispatchable reports whether this task is eligible for immediate worker dispatch.
func (t Task) IsDispatchable() bool {
	return t.StageState == StagePending &&
		t.PendingAction == PendingActionNone &&
		t.State != StateDone &&
		t.WorkKind != WorkNone &&
		len(t.UnsatisfiedDeps) == 0
}

// IsWriteWork reports whether executing this task writes commits to a branch.
func (t Task) IsWriteWork() bool {
	return t.WorkKind == WorkImplementInitial || t.WorkKind == WorkImplementRework
}

// DispatchPriority returns the deterministic pull-based scheduling rank (lower runs first):
// Verify(closeout) > Verify(review) > Implement(rework) > Implement(initial) > Design,
// followed by pending-route, waiting, error/inconsistent, and done tasks.
func (t Task) DispatchPriority() int {
	if t.State == StateDone && t.PendingAction == PendingActionNone {
		return 9
	}
	if t.StageState == StageError || t.PendingAction == PendingActionError {
		return 8
	}
	if t.StageState == StageWaiting {
		return 7
	}
	if t.PendingAction == PendingActionRoute || t.PendingAction == PendingActionRouteToImplement {
		return 6
	}
	switch t.WorkKind {
	case WorkVerifyCloseout:
		return 1
	case WorkVerifyReview:
		return 2
	case WorkImplementRework:
		return 3
	case WorkImplementInitial:
		return 4
	case WorkDesign:
		return 5
	default:
		return 7
	}
}

// ExtractDependsOn parses the optional `depends_on` field from an Issue's top YAML contract
// into a deduplicated, ascending-sorted slice of prerequisite Issue numbers.
// When `depends_on` is omitted or empty, it returns (nil, nil).
// Malformed entries, non-positive numbers, or self-dependencies return a non-nil error.
func ExtractDependsOn(fields map[string]any, selfIssue int) ([]int, error) {
	if fields == nil {
		return nil, nil
	}
	raw, ok := fields["depends_on"]
	if !ok || raw == nil {
		return nil, nil
	}

	var items []any
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, nil
		}
		items = []any{v}
	case []int:
		if len(v) == 0 {
			return nil, nil
		}
		items = make([]any, len(v))
		for i, n := range v {
			items[i] = n
		}
	case []string:
		if len(v) == 0 {
			return nil, nil
		}
		items = make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
	case []any:
		if len(v) == 0 {
			return nil, nil
		}
		items = v
	default:
		items = []any{v}
	}

	seen := make(map[int]struct{}, len(items))
	out := make([]int, 0, len(items))
	for _, elem := range items {
		dep, err := parseDependsOnItem(elem)
		if err != nil {
			return nil, err
		}
		if selfIssue > 0 && dep == selfIssue {
			return nil, fmt.Errorf("invalid depends_on: self-dependency on #%d", selfIssue)
		}
		if _, dup := seen[dep]; dup {
			continue
		}
		seen[dep] = struct{}{}
		out = append(out, dep)
	}
	slices.Sort(out)
	return out, nil
}

func parseDependsOnItem(v any) (int, error) {
	switch x := v.(type) {
	case int:
		if x <= 0 {
			return 0, fmt.Errorf("invalid depends_on entry %d: must be a positive issue number", x)
		}
		return x, nil
	case int32:
		if x <= 0 {
			return 0, fmt.Errorf("invalid depends_on entry %d: must be a positive issue number", x)
		}
		return int(x), nil
	case int64:
		if x <= 0 || x > int64(math.MaxInt) {
			return 0, fmt.Errorf("invalid depends_on entry %d: must be a positive issue number", x)
		}
		return int(x), nil
	case uint:
		if x == 0 || uint64(x) > uint64(math.MaxInt) {
			return 0, fmt.Errorf("invalid depends_on entry %d: must be a positive issue number", x)
		}
		return int(x), nil
	case uint32:
		if x == 0 || uint64(x) > uint64(math.MaxInt) {
			return 0, fmt.Errorf("invalid depends_on entry %d: must be a positive issue number", x)
		}
		return int(x), nil
	case uint64:
		if x == 0 || x > uint64(math.MaxInt) {
			return 0, fmt.Errorf("invalid depends_on entry %d: must be a positive issue number", x)
		}
		return int(x), nil
	case string:
		s := strings.TrimSpace(x)
		s = strings.TrimPrefix(s, "#")
		if len(s) == 0 || s[0] < '1' || s[0] > '9' {
			return 0, fmt.Errorf("invalid depends_on entry %q: must be a positive issue number (e.g. 65 or \"#65\")", x)
		}
		for i := 1; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, fmt.Errorf("invalid depends_on entry %q: must be a positive issue number (e.g. 65 or \"#65\")", x)
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid depends_on entry %q: must be a positive issue number (e.g. 65 or \"#65\")", x)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("invalid depends_on entry %v (%T): must be a positive issue number", v, v)
	}
}

// Snapshot is a stateless, immutable point-in-time view derived from live GitHub queries.
type Snapshot struct {
	RefreshedAt  time.Time     `json:"refreshedAt"`
	RepoRoot     string        `json:"repoRoot"`
	TargetBranch string        `json:"targetBranch"`
	Pipeline     PipelineState `json:"pipeline,omitempty"`
	Columns      []ColumnSpec  `json:"columns,omitempty"`
	Tasks        []Task        `json:"tasks"`
	Warnings     []string      `json:"warnings,omitempty"`
	MaxParallel  int           `json:"maxParallel,omitempty"`
	ActiveCount  int           `json:"activeCount,omitempty"`
}
