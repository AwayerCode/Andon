package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// Tab identifies one top-level TUI perspective.
type Tab string

const (
	TabTasks  Tab = "tasks"
	TabAgents Tab = "agents"
	TabDesign Tab = "design"
)

// Title returns the display label for the tab.
func (t Tab) Title() string {
	switch t {
	case TabTasks:
		return "Tasks"
	case TabAgents:
		return "Agents"
	case TabDesign:
		return "Design"
	default:
		return string(t)
	}
}

// SnapshotLoader fetches a live, read-only GitHub Data snapshot.
type SnapshotLoader interface {
	LoadSnapshot(ctx context.Context) (*Snapshot, error)
}

// SnapshotLoaderFunc adapts a plain function to SnapshotLoader.
type SnapshotLoaderFunc func(ctx context.Context) (*Snapshot, error)

// LoadSnapshot invokes f(ctx).
func (f SnapshotLoaderFunc) LoadSnapshot(ctx context.Context) (*Snapshot, error) {
	return f(ctx)
}

// TaskActions performs explicit GitHub task transitions triggered from the Tasks tab.
type TaskActions interface {
	Unblock(ctx context.Context, issueNum int) error
	PromoteDesign(ctx context.Context, issueNum int) error
}

// TaskActionsFunc adapts plain functions to TaskActions.
type TaskActionsFunc struct {
	UnblockFn       func(ctx context.Context, issueNum int) error
	PromoteDesignFn func(ctx context.Context, issueNum int) error
}

// Unblock invokes UnblockFn if configured.
func (a TaskActionsFunc) Unblock(ctx context.Context, issueNum int) error {
	if a.UnblockFn == nil {
		return fmt.Errorf("unblock action is not configured")
	}
	return a.UnblockFn(ctx, issueNum)
}

// PromoteDesign invokes PromoteDesignFn if configured.
func (a TaskActionsFunc) PromoteDesign(ctx context.Context, issueNum int) error {
	if a.PromoteDesignFn == nil {
		return fmt.Errorf("promote design action is not configured")
	}
	return a.PromoteDesignFn(ctx, issueNum)
}

// NewGitHubTaskActions constructs the default TaskActions delegating to source/github.
func NewGitHubTaskActions(cfg *shared.Config) TaskActions {
	return TaskActionsFunc{
		UnblockFn: func(ctx context.Context, issueNum int) error {
			return github.UnblockIssue(ctx, cfg, issueNum)
		},
		PromoteDesignFn: func(ctx context.Context, issueNum int) error {
			_, err := github.PromoteDesignTask(ctx, cfg, issueNum)
			return err
		},
	}
}

// DesignSnapshot is a pure-data, JSON-serializable snapshot of root design.yaml and CheckStructure results.
type DesignSnapshot struct {
	RepoRoot     string               `json:"repoRoot"`
	File         string               `json:"file"`
	Exists       bool                 `json:"exists"`
	OK           bool                 `json:"ok"`
	LoadError    string               `json:"loadError,omitempty"`
	Architecture *design.Architecture `json:"architecture,omitempty"`
	Violations   []design.Violation   `json:"violations,omitempty"`
	CheckedAt    time.Time            `json:"checkedAt"`
}

// DesignLoader loads root design.yaml and executes offline structure consistency checks.
type DesignLoader interface {
	LoadDesign(ctx context.Context) (*DesignSnapshot, error)
}

// DesignLoaderFunc adapts a plain function to DesignLoader.
type DesignLoaderFunc func(ctx context.Context) (*DesignSnapshot, error)

// LoadDesign invokes f(ctx).
func (f DesignLoaderFunc) LoadDesign(ctx context.Context) (*DesignSnapshot, error) {
	return f(ctx)
}

// NewDesignLoader constructs a DesignLoader backed by source/design for repoRoot and optional filePath.
func NewDesignLoader(repoRoot, filePath string) DesignLoader {
	root := strings.TrimSpace(repoRoot)
	file := strings.TrimSpace(filePath)
	return DesignLoaderFunc(func(_ context.Context) (*DesignSnapshot, error) {
		now := time.Now().UTC()
		resolved, err := design.ResolveFilePath(root, file)
		if err != nil {
			return &DesignSnapshot{
				RepoRoot:  root,
				File:      design.DefaultFileName,
				Exists:    false,
				OK:        false,
				LoadError: err.Error(),
				CheckedAt: now,
			}, nil
		}

		if _, statErr := os.Stat(resolved); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return &DesignSnapshot{
					RepoRoot:  root,
					File:      resolved,
					Exists:    false,
					OK:        false,
					CheckedAt: now,
				}, nil
			}
			return &DesignSnapshot{
				RepoRoot:  root,
				File:      resolved,
				Exists:    true,
				OK:        false,
				LoadError: statErr.Error(),
				CheckedAt: now,
			}, nil
		}

		report := design.CheckStructure(root, file)
		arch := report.Architecture
		if arch == nil && report.LoadError == "" {
			if loaded, loadErr := design.LoadArchitecture(root, file); loadErr == nil {
				arch = loaded
			}
		}

		violations := append([]design.Violation(nil), report.Violations...)
		return &DesignSnapshot{
			RepoRoot:     report.RepoRoot,
			File:         report.File,
			Exists:       true,
			OK:           report.OK,
			LoadError:    report.LoadError,
			Architecture: arch,
			Violations:   violations,
			CheckedAt:    now,
		}, nil
	})
}

// AgentState represents a local Team member's transient runtime state.
type AgentState string

const (
	AgentStateIdle     AgentState = "idle"
	AgentStateWorking  AgentState = "working"
	AgentStatePaused   AgentState = "paused"
	AgentStateStopping AgentState = "stopping"
	AgentStateError    AgentState = "error"
)

// AgentOverride specifies optional runtime overrides when dynamically adding a Team member.
type AgentOverride struct {
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Timeout string `json:"timeout,omitempty"`
}

// LogEntry is a single sequenced, ANSI-free log line emitted by a local Team member.
type LogEntry struct {
	Seq       uint64    `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Line      string    `json:"line"`
}

// AgentSnapshot is a pure-data, JSON-serializable snapshot of a single Team member.
type AgentSnapshot struct {
	WorkerID      string     `json:"workerId"`
	Role          string     `json:"role"`
	Agent         string     `json:"agent,omitempty"`
	Model         string     `json:"model,omitempty"`
	Effort        string     `json:"effort,omitempty"`
	Runtime       string     `json:"runtime,omitempty"`
	State         AgentState `json:"state"`
	PausePending  bool       `json:"pausePending,omitempty"`
	IssueNumber   int        `json:"issueNumber,omitempty"`
	IssueTitle    string     `json:"issueTitle,omitempty"`
	LinkedPR      int        `json:"linkedPr,omitempty"`
	WorkDir       string     `json:"workDir,omitempty"`
	StartedAt     *time.Time `json:"startedAt,omitempty"`
	LastUpdatedAt time.Time  `json:"lastUpdatedAt"`
	LastAction    string     `json:"lastAction,omitempty"`
	LastError     string     `json:"lastError,omitempty"`
	LastLogSeq    uint64     `json:"lastLogSeq"`
}

// TeamSnapshot is a pure-data, JSON-serializable snapshot of the local Team roster.
type TeamSnapshot struct {
	RepoRoot     string          `json:"repoRoot"`
	Paused       bool            `json:"paused"`
	PollInterval string          `json:"pollInterval"`
	LastPollAt   *time.Time      `json:"lastPollAt,omitempty"`
	LastPollErr  string          `json:"lastPollErr,omitempty"`
	WorkingCount int             `json:"workingCount"`
	IdleCount    int             `json:"idleCount"`
	PausedCount  int             `json:"pausedCount"`
	ErrorCount   int             `json:"errorCount"`
	Agents       []AgentSnapshot `json:"agents"`
}

// TeamEventKind identifies the category of a Team broadcast event.
type TeamEventKind string

const (
	EventAgentAdded     TeamEventKind = "agent_added"
	EventAgentUpdated   TeamEventKind = "agent_updated"
	EventAgentDismissed TeamEventKind = "agent_dismissed"
	EventAgentLog       TeamEventKind = "agent_log"
	EventPollCompleted  TeamEventKind = "poll_completed"
	EventTeamPaused     TeamEventKind = "team_paused"
	EventTeamResumed    TeamEventKind = "team_resumed"
	EventTeamShutdown   TeamEventKind = "team_shutdown"
)

// TeamEvent is a pure-data event published by TeamController.Subscribe.
type TeamEvent struct {
	Kind        TeamEventKind  `json:"kind"`
	Timestamp   time.Time      `json:"timestamp"`
	WorkerID    string         `json:"workerId,omitempty"`
	IssueNumber int            `json:"issueNumber,omitempty"`
	Agent       *AgentSnapshot `json:"agent,omitempty"`
	Log         *LogEntry      `json:"log,omitempty"`
	Message     string         `json:"message,omitempty"`
}

// TeamController is the abstract boundary injected by `andon auto` to connect the TUI
// to a local multi-role Team without importing source/loop or os/exec.
type TeamController interface {
	Snapshot() TeamSnapshot
	AgentLogs(workerID string, afterSeq uint64) ([]LogEntry, error)
	Subscribe() (<-chan TeamEvent, func())
	AddAgent(role string, override AgentOverride) (AgentSnapshot, error)
	PauseAgent(workerID string) error
	ResumeAgent(workerID string) error
	DismissAgent(workerID string) error
	PauseAll()
	ResumeAll()
	TriggerPoll()
	Shutdown(ctx context.Context) error
}
