package pipeline

import (
	"slices"
	"time"

	"github.com/AwayerCode/Andon/source/github"
)

// DefaultMaxRounds is the default maximum number of REQUEST_CHANGES rework rounds
// before a task is flagged for state:blocked.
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

// TaskState represents the authoritative Task.state dimension parsed strictly from GitHub state:* labels.
type TaskState string

const (
	StateReady      TaskState = "ready"
	StateInProgress TaskState = "in-progress"
	StateBlocked    TaskState = "blocked"
	StateDone       TaskState = "done"
)

// Valid reports whether s is a canonical TaskState.
func (s TaskState) Valid() bool {
	switch s {
	case StateReady, StateInProgress, StateBlocked, StateDone:
		return true
	default:
		return false
	}
}

// Label returns the canonical GitHub state:* label for s, or "" if invalid.
func (s TaskState) Label() string {
	switch s {
	case StateReady:
		return github.LabelStateReady
	case StateInProgress:
		return github.LabelStateInProgress
	case StateBlocked:
		return github.LabelStateBlocked
	case StateDone:
		return github.LabelStateDone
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
	case StateBlocked:
		return "Blocked"
	case StateDone:
		return "Done"
	default:
		return ""
	}
}

// Stage represents the authoritative Task.stage dimension parsed strictly from GitHub stage:* labels.
type Stage string

const (
	StageDesign    Stage = "design"
	StageImplement Stage = "implement"
	StageVerify    Stage = "verify"
	StageDone      Stage = "done"
)

// BoardColumns lists the four Kanban columns in strict 1:1 lifecycle order with Task.Stage.
var BoardColumns = []Stage{
	StageDesign,
	StageImplement,
	StageVerify,
	StageDone,
}

// Valid reports whether s is a canonical Stage.
func (s Stage) Valid() bool {
	switch s {
	case StageDesign, StageImplement, StageVerify, StageDone:
		return true
	default:
		return false
	}
}

// Label returns the canonical GitHub stage:* label for s, or "" if invalid.
func (s Stage) Label() string {
	switch s {
	case StageDesign:
		return github.LabelStageDesign
	case StageImplement:
		return github.LabelStageImplement
	case StageVerify:
		return github.LabelStageVerify
	case StageDone:
		return github.LabelStageDone
	default:
		return ""
	}
}

// Title returns the domain display name for s (Design | Implement | Verify | Done).
func (s Stage) Title() string {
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
		return ""
	}
}

// SchedulerStatus represents the ephemeral in-process scheduling state of a task (non-domain).
type SchedulerStatus string

const (
	SchedulerIdle    SchedulerStatus = "idle"
	SchedulerWaiting SchedulerStatus = "waiting"
	SchedulerRunning SchedulerStatus = "running"
)

// PendingAction represents the GitHub label transition recommended by read-only Scan
// for the Controller to apply when Pipeline == On.
type PendingAction string

const (
	PendingActionNone             PendingAction = ""
	PendingActionBlock            PendingAction = "block"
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

// ParseTaskState converts a canonical GitHub state:* label into a TaskState.
func ParseTaskState(label string) (TaskState, bool) {
	canon, ok := github.CanonicalStateLabel(label)
	if !ok {
		return "", false
	}
	switch canon {
	case github.LabelStateReady:
		return StateReady, true
	case github.LabelStateInProgress:
		return StateInProgress, true
	case github.LabelStateBlocked:
		return StateBlocked, true
	case github.LabelStateDone:
		return StateDone, true
	default:
		return "", false
	}
}

// ParseStage converts a canonical GitHub stage:* label into a Stage.
func ParseStage(label string) (Stage, bool) {
	canon, ok := github.CanonicalStageLabel(label)
	if !ok {
		return "", false
	}
	switch canon {
	case github.LabelStageDesign:
		return StageDesign, true
	case github.LabelStageImplement:
		return StageImplement, true
	case github.LabelStageVerify:
		return StageVerify, true
	case github.LabelStageDone:
		return StageDone, true
	default:
		return "", false
	}
}

// ParsedLabels holds the result of parsing GitHub state:* and stage:* labels on an Issue.
type ParsedLabels struct {
	Enrolled      bool
	State         TaskState
	Stage         Stage
	InvalidLabels []string
	Err           string
}

// Valid reports whether the Issue is enrolled in the pipeline with a valid (state:*, stage:*) pair.
func (p ParsedLabels) Valid() bool {
	return p.Enrolled && p.Err == ""
}

// ParseTaskLabels parses an Issue's GitHub labels into TaskState and Stage dimensions.
// Issues carrying neither state:* nor stage:* labels return Enrolled == false and are ignored.
func ParseTaskLabels(labels []string) ParsedLabels {
	raw := github.ParsePipelineLabels(labels)
	if !raw.HasAny() {
		return ParsedLabels{}
	}

	hasInvalidState := false
	hasInvalidStage := false
	for _, inv := range raw.InvalidLabels {
		if github.HasStatePrefix(inv) {
			hasInvalidState = true
		}
		if github.HasStagePrefix(inv) {
			hasInvalidStage = true
		}
	}

	out := ParsedLabels{
		Enrolled:      true,
		InvalidLabels: slices.Clone(raw.InvalidLabels),
		Err:           raw.ValidationError(),
	}
	if !hasInvalidState && raw.State != "" {
		if st, ok := ParseTaskState(raw.State); ok {
			out.State = st
		}
	}
	if !hasInvalidStage && raw.Stage != "" {
		if sg, ok := ParseStage(raw.Stage); ok {
			out.Stage = sg
		}
	}
	return out
}

// Task represents an enrolled pipeline Issue, its bound PR facts, and non-persisted scheduler state.
type Task struct {
	IssueNumber int      `json:"issueNumber"`
	IssueTitle  string   `json:"issueTitle"`
	IssueURL    string   `json:"issueUrl"`
	Labels      []string `json:"labels,omitempty"`
	Scope       []string `json:"scope,omitempty"`

	// Authoritative GitHub label dimensions (never auto-rewritten by Scan).
	State TaskState `json:"state"`
	Stage Stage     `json:"stage"`

	// Bound Pull Request facts (0..1 normally; >1 triggers inconsistency block).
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

	// In-process scheduler state (non-domain; ephemeral).
	WorkKind        WorkKind        `json:"workKind,omitempty"`
	SchedulerStatus SchedulerStatus `json:"schedulerStatus"`
	WaitReason      string          `json:"waitReason,omitempty"`
	BlockReason     string          `json:"blockReason,omitempty"`
	PendingAction   PendingAction   `json:"pendingAction,omitempty"`
	ConflictWith    int             `json:"conflictWith,omitempty"`
	Detail          string          `json:"detail,omitempty"`
}

// BoardColumn maps Task.Stage strictly 1:1 to one of the four Kanban columns
// (Design | Implement | Verify | Done), falling back malformed stage-less tasks to Design.
func (t Task) BoardColumn() Stage {
	if t.Stage.Valid() {
		return t.Stage
	}
	return StageDesign
}

// IsConsistent reports whether this task passed label integrity and label-vs-fact consistency gates.
func (t Task) IsConsistent() bool {
	return t.BlockReason == "" && t.PendingAction != PendingActionBlock
}

// IsDispatchable reports whether this task is eligible for immediate worker dispatch.
func (t Task) IsDispatchable() bool {
	return t.SchedulerStatus == SchedulerIdle &&
		t.PendingAction == PendingActionNone &&
		t.State != StateBlocked &&
		t.State != StateDone &&
		t.WorkKind != WorkNone
}

// IsWriteWork reports whether executing this task writes commits to a branch.
func (t Task) IsWriteWork() bool {
	return t.WorkKind == WorkImplementInitial || t.WorkKind == WorkImplementRework
}

// DispatchPriority returns the deterministic pull-based scheduling rank (lower runs first):
// Verify(closeout) > Verify(review) > Implement(rework) > Implement(initial) > Design,
// followed by pending-route, waiting, blocked/inconsistent, and done tasks.
func (t Task) DispatchPriority() int {
	if t.State == StateDone && t.PendingAction == PendingActionNone {
		return 9
	}
	if t.State == StateBlocked || t.PendingAction == PendingActionBlock {
		return 8
	}
	if t.SchedulerStatus == SchedulerWaiting {
		return 7
	}
	if t.PendingAction == PendingActionRouteToImplement {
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

// Snapshot is a stateless, immutable point-in-time view derived from live GitHub queries.
type Snapshot struct {
	RefreshedAt  time.Time     `json:"refreshedAt"`
	RepoRoot     string        `json:"repoRoot"`
	TargetBranch string        `json:"targetBranch"`
	Pipeline     PipelineState `json:"pipeline,omitempty"`
	Tasks        []Task        `json:"tasks"`
	Warnings     []string      `json:"warnings,omitempty"`
}
