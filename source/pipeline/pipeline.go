package pipeline

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

const stagePriorityStride = 100

// StageEvalInput provides read-only GitHub facts and pipeline configuration
// for a Stage to evaluate consistency, work classification, and scheduling state.
type StageEvalInput struct {
	Task             Task
	Issue            github.IssueSummary
	IssueContractErr error
	LinkedPRs        []github.PRSummary
	Config           *shared.Config
	PRRequiredKeys   []string
	TargetBranch     string
	MaxRounds        int
	AutoClose        bool
}

// StageEvalResult captures the read-only evaluation produced by Stage.Evaluate.
type StageEvalResult struct {
	WorkKind           WorkKind
	SubPriority        int
	StageState         StageState
	WaitReason         string
	BlockReason        string
	PendingAction      PendingAction
	PendingRouteTarget StageID
	Detail             string
	ReviewRounds       *int
	IsRework           bool
}

// StageExecRequest carries the execution parameters for a single stage worker invocation.
type StageExecRequest struct {
	Config    *shared.Config
	Agent     AgentSpec
	Task      Task
	AutoClose bool
	Logs      *LogBuffer
}

// StageVerifyInput provides pre- and post-execution task snapshots for Stage.Verify
// to verify concrete deliverable progress before mutating GitHub labels.
type StageVerifyInput struct {
	WorkKind       WorkKind
	StartTask      Task
	PostTask       Task
	Found          bool
	MaxRounds      int
	ReworkAttempts int
	NextStage      StageID
}

// Stage defines a self-contained pluggable pipeline stage managed by Pipeline.
type Stage interface {
	Name() StageID
	Title() string
	WritesCode() bool
	Evaluate(in StageEvalInput) StageEvalResult
	Execute(ctx context.Context, req StageExecRequest) error
	Verify(in StageVerifyInput) StageOutcome
}

// Pipeline manages an ordered list of active pluggable Stages preceding the terminal Done stage.
type Pipeline struct {
	mu     sync.RWMutex
	stages []Stage
}

// NewPipeline constructs a Pipeline containing the given stages in order.
func NewPipeline(stages ...Stage) (*Pipeline, error) {
	p := &Pipeline{}
	for _, s := range stages {
		if err := p.AddStage(s); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// DefaultPipeline returns a fresh Pipeline configured with the default built-in
// stages in canonical order: Design -> Implement -> Verify (-> Done).
func DefaultPipeline() *Pipeline {
	p := &Pipeline{
		stages: []Stage{
			DesignStage{},
			ImplementStage{},
			VerifyStage{},
		},
	}
	return p
}

func validateStageForPipeline(s Stage) error {
	if s == nil {
		return fmt.Errorf("stage cannot be nil")
	}
	name := s.Name()
	if name == "" {
		return fmt.Errorf("stage name cannot be empty")
	}
	if name == StageDone {
		return fmt.Errorf("stage name %q is reserved", StageDone)
	}
	if !name.Valid() {
		return fmt.Errorf("invalid stage name %q (must match ^[a-z][a-z0-9-]*$)", name)
	}
	return nil
}

func (p *Pipeline) indexOfLocked(name StageID) int {
	for i, s := range p.stages {
		if s.Name() == name {
			return i
		}
	}
	return -1
}

// AddStage appends s to the end of the active stage list.
// It rejects nil stages, empty/invalid names, duplicate stage names, and the reserved "done" stage.
func (p *Pipeline) AddStage(s Stage) error {
	if p == nil {
		return fmt.Errorf("pipeline cannot be nil")
	}
	if err := validateStageForPipeline(s); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.indexOfLocked(s.Name()) >= 0 {
		return fmt.Errorf("stage %q already exists in pipeline", s.Name())
	}
	p.stages = append(p.stages, s)
	return nil
}

// InsertStageBefore inserts s immediately before target in the active stage list.
func (p *Pipeline) InsertStageBefore(target StageID, s Stage) error {
	if p == nil {
		return fmt.Errorf("pipeline cannot be nil")
	}
	if err := validateStageForPipeline(s); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.indexOfLocked(s.Name()) >= 0 {
		return fmt.Errorf("stage %q already exists in pipeline", s.Name())
	}
	idx := p.indexOfLocked(target)
	if idx < 0 {
		return fmt.Errorf("target stage %q not found in pipeline", target)
	}
	p.stages = slices.Insert(p.stages, idx, s)
	return nil
}

// ReplaceStage replaces the existing stage identified by name with s in place.
func (p *Pipeline) ReplaceStage(name StageID, s Stage) error {
	if p == nil {
		return fmt.Errorf("pipeline cannot be nil")
	}
	if err := validateStageForPipeline(s); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := p.indexOfLocked(name)
	if idx < 0 {
		return fmt.Errorf("stage %q not found in pipeline", name)
	}
	if s.Name() != name && p.indexOfLocked(s.Name()) >= 0 {
		return fmt.Errorf("stage %q already exists in pipeline", s.Name())
	}
	p.stages[idx] = s
	return nil
}

// RemoveStage removes the stage identified by name from the active stage list.
func (p *Pipeline) RemoveStage(name StageID) error {
	if p == nil {
		return fmt.Errorf("pipeline cannot be nil")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := p.indexOfLocked(name)
	if idx < 0 {
		return fmt.Errorf("stage %q not found in pipeline", name)
	}
	p.stages = slices.Delete(p.stages, idx, idx+1)
	return nil
}

// Stage returns the registered Stage matching name, if present.
func (p *Pipeline) Stage(name StageID) (Stage, bool) {
	if p == nil {
		return nil, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	idx := p.indexOfLocked(name)
	if idx < 0 {
		return nil, false
	}
	return p.stages[idx], true
}

// Stages returns a shallow copy of the ordered active stages.
func (p *Pipeline) Stages() []Stage {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Clone(p.stages)
}

// FirstStage returns the first registered active StageID, or StageDesign if empty.
func (p *Pipeline) FirstStage() StageID {
	if p == nil {
		return StageDesign
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.stages) == 0 {
		return StageDesign
	}
	return p.stages[0].Name()
}

// LastStage returns the last registered active StageID, or StageVerify if empty.
func (p *Pipeline) LastStage() StageID {
	if p == nil {
		return StageVerify
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.stages) == 0 {
		return StageVerify
	}
	return p.stages[len(p.stages)-1].Name()
}

// NextStage returns the StageID immediately following name in the pipeline,
// returning StageDone for the final active stage and "" if name is not registered.
func (p *Pipeline) NextStage(name StageID) StageID {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	idx := p.indexOfLocked(name)
	if idx < 0 {
		return ""
	}
	if idx == len(p.stages)-1 {
		return StageDone
	}
	return p.stages[idx+1].Name()
}

// Columns returns the ordered Kanban columns for all active stages followed by Done.
func (p *Pipeline) Columns() []ColumnSpec {
	if p == nil {
		return DefaultPipeline().Columns()
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	cols := make([]ColumnSpec, 0, len(p.stages)+1)
	for _, s := range p.stages {
		title := strings.TrimSpace(s.Title())
		if title == "" {
			title = s.Name().Title()
		}
		cols = append(cols, ColumnSpec{
			ID:    s.Name(),
			Title: title,
		})
	}
	cols = append(cols, ColumnSpec{
		ID:    StageDone,
		Title: StageDone.Title(),
	})
	return cols
}

// Priority computes the pull-based dispatch rank (smaller value = higher priority):
// later stages in the Pipeline receive higher priority (smaller rank), with subPriority
// breaking ties within the same stage (0 = highest within stage).
func (p *Pipeline) Priority(stage StageID, subPriority int) int {
	if p == nil {
		return DefaultPipeline().Priority(stage, subPriority)
	}
	if subPriority < 0 {
		subPriority = 0
	}
	if subPriority >= stagePriorityStride {
		subPriority = stagePriorityStride - 1
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	idx := p.indexOfLocked(stage)
	if idx < 0 {
		return (len(p.stages)+1)*stagePriorityStride + subPriority
	}
	return (len(p.stages)-idx)*stagePriorityStride + subPriority
}

// TaskPriority computes the overall deterministic pull-based scheduling rank for a Task
// against this Pipeline's active stage order (lower value runs/sorts first).
func (p *Pipeline) TaskPriority(t Task) int {
	if p == nil {
		return DefaultPipeline().TaskPriority(t)
	}
	p.mu.RLock()
	stageCount := len(p.stages)
	p.mu.RUnlock()
	base := (stageCount + 1) * stagePriorityStride

	if t.State == StateDone && t.PendingAction == PendingActionNone {
		return base + 40
	}
	if t.StageState == StageError || t.PendingAction == PendingActionError {
		return base + 30
	}
	if t.StageState == StageWaiting {
		return base + 20
	}
	if t.PendingAction == PendingActionRoute || t.PendingAction == PendingActionRouteToImplement {
		return base + 10
	}
	if t.WorkKind != WorkNone {
		return p.Priority(t.Stage, t.SubPriority)
	}
	return base + 20
}

// WritesCode reports whether the registered stage identified by stage writes code/commits
// and therefore participates in Tier 2/3 write scope mutual-exclusion locks.
func (p *Pipeline) WritesCode(stage StageID) bool {
	if p == nil {
		return false
	}
	st, ok := p.Stage(stage)
	if !ok {
		return false
	}
	return st.WritesCode()
}
