package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/loop"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/tui"
)

func makeIssueSummaryJSON(t *testing.T, raw map[string]any) github.IssueSummary {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal issue summary: %v", err)
	}
	var out github.IssueSummary
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal issue summary: %v", err)
	}
	return out
}

func makePRSummaryJSON(t *testing.T, raw map[string]any) github.PRSummary {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal pr summary: %v", err)
	}
	var out github.PRSummary
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal pr summary: %v", err)
	}
	return out
}

func labelMaps(names ...string) []map[string]string {
	out := make([]map[string]string, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]string{"name": n})
	}
	return out
}

func validIssueContractBody(scope string) string {
	return "```yaml\nscope: [" + scope + "]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\n\n## 1. Goal\nShip it."
}

func validPRContractBody(issueNum string) string {
	return "```yaml\nissue: \"#" + issueNum + "\"\ndeviations: none\nevidence: [make test]\n```\n\nSummary"
}

func sendTUIKey(m tui.Model, key string) (tui.Model, tea.Cmd) {
	var msg tea.KeyMsg
	switch key {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		msg = tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		msg = tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		msg = tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		msg = tea.KeyMsg{Type: tea.KeyRight}
	case "tab":
		msg = tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		msg = tea.KeyMsg{Type: tea.KeyShiftTab}
	case "backspace":
		msg = tea.KeyMsg{Type: tea.KeyBackspace}
	case "pgup":
		msg = tea.KeyMsg{Type: tea.KeyPgUp}
	case "pgdown":
		msg = tea.KeyMsg{Type: tea.KeyPgDown}
	case "end":
		msg = tea.KeyMsg{Type: tea.KeyEnd}
	case "ctrl+c":
		msg = tea.KeyMsg{Type: tea.KeyCtrlC}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	next, cmd := m.Update(msg)
	return next.(tui.Model), cmd
}

type fakeTeamController struct {
	mu           sync.Mutex
	snap         tui.TeamSnapshot
	logs         map[string][]tui.LogEntry
	subs         []chan tui.TeamEvent
	addErr       error
	dismissErr   error
	pollCount    int
	shutdownCnt  int
	pausedCalls  []string
	resumedCalls []string
	dismissCalls []string
	nextSeq      map[string]int
}

func newFakeTeamController(now time.Time) *fakeTeamController {
	started := now.Add(-2*time.Minute - 15*time.Second)
	return &fakeTeamController{
		snap: tui.TeamSnapshot{
			RepoRoot:     "/tmp/demo",
			PollInterval: "30s",
			WorkingCount: 1,
			IdleCount:    1,
			PausedCount:  0,
			Agents: []tui.AgentSnapshot{
				{
					WorkerID:      "design-1",
					Role:          "design",
					Agent:         "claude",
					Model:         "sonnet",
					State:         tui.AgentStateIdle,
					LastUpdatedAt: now,
				},
				{
					WorkerID:      "implement-1",
					Role:          "implement",
					Agent:         "codex",
					Model:         "o3",
					State:         tui.AgentStateWorking,
					IssueNumber:   21,
					IssueTitle:    "Implement 3-tab TUI",
					StartedAt:     &started,
					LastUpdatedAt: now,
				},
			},
		},
		logs: map[string][]tui.LogEntry{
			"design-1": {},
			"implement-1": {
				{Seq: 1, Timestamp: now.Add(-2 * time.Minute), Line: "starting implement-1 on #21"},
				{Seq: 2, Timestamp: now.Add(-1 * time.Minute), Line: "running go test ./tests/..."},
			},
		},
		nextSeq: map[string]int{
			"design":    1,
			"implement": 1,
			"verify":    0,
		},
	}
}

func (f *fakeTeamController) recountLocked() {
	f.snap.WorkingCount = 0
	f.snap.IdleCount = 0
	f.snap.PausedCount = 0
	f.snap.ErrorCount = 0
	for _, ag := range f.snap.Agents {
		switch ag.State {
		case tui.AgentStateWorking:
			f.snap.WorkingCount++
		case tui.AgentStateIdle:
			f.snap.IdleCount++
		case tui.AgentStatePaused:
			f.snap.PausedCount++
		case tui.AgentStateError:
			f.snap.ErrorCount++
		}
	}
}

func (f *fakeTeamController) Snapshot() tui.TeamSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := f.snap
	cp.Agents = append([]tui.AgentSnapshot(nil), f.snap.Agents...)
	return cp
}

func (f *fakeTeamController) AgentLogs(workerID string, afterSeq uint64) ([]tui.LogEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries := f.logs[workerID]
	var out []tui.LogEntry
	for _, e := range entries {
		if e.Seq > afterSeq {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeTeamController) Subscribe() (<-chan tui.TeamEvent, func()) {
	f.mu.Lock()
	ch := make(chan tui.TeamEvent, 64)
	f.subs = append(f.subs, ch)
	f.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			f.mu.Lock()
			for i, s := range f.subs {
				if s == ch {
					f.subs = append(f.subs[:i], f.subs[i+1:]...)
					close(ch)
					break
				}
			}
			f.mu.Unlock()
		})
	}
}

func (f *fakeTeamController) emit(ev tui.TeamEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ev.Kind == tui.EventAgentLog && ev.WorkerID != "" && ev.Log != nil {
		f.logs[ev.WorkerID] = append(f.logs[ev.WorkerID], *ev.Log)
	}
	for _, ch := range f.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (f *fakeTeamController) AddAgent(role string, override tui.AgentOverride) (tui.AgentSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addErr != nil {
		return tui.AgentSnapshot{}, f.addErr
	}
	f.nextSeq[role]++
	id := fmt.Sprintf("%s-%d", role, f.nextSeq[role])
	ag := tui.AgentSnapshot{
		WorkerID:      id,
		Role:          role,
		Agent:         override.Agent,
		Model:         override.Model,
		State:         tui.AgentStateIdle,
		LastUpdatedAt: time.Now().UTC(),
	}
	f.snap.Agents = append(f.snap.Agents, ag)
	f.recountLocked()
	return ag, nil
}

func (f *fakeTeamController) PauseAgent(workerID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pausedCalls = append(f.pausedCalls, workerID)
	for i := range f.snap.Agents {
		if f.snap.Agents[i].WorkerID == workerID {
			if f.snap.Agents[i].State == tui.AgentStateWorking {
				f.snap.Agents[i].PausePending = true
			} else {
				f.snap.Agents[i].State = tui.AgentStatePaused
			}
			f.recountLocked()
			return nil
		}
	}
	return errors.New("agent not found")
}

func (f *fakeTeamController) ResumeAgent(workerID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumedCalls = append(f.resumedCalls, workerID)
	for i := range f.snap.Agents {
		if f.snap.Agents[i].WorkerID == workerID {
			f.snap.Agents[i].PausePending = false
			if f.snap.Agents[i].State == tui.AgentStatePaused || f.snap.Agents[i].State == tui.AgentStateError {
				f.snap.Agents[i].State = tui.AgentStateIdle
			}
			f.snap.Paused = false
			f.recountLocked()
			return nil
		}
	}
	return errors.New("agent not found")
}

func (f *fakeTeamController) DismissAgent(workerID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dismissErr != nil {
		return f.dismissErr
	}
	f.dismissCalls = append(f.dismissCalls, workerID)
	for i := range f.snap.Agents {
		if f.snap.Agents[i].WorkerID == workerID {
			f.snap.Agents = append(f.snap.Agents[:i], f.snap.Agents[i+1:]...)
			f.recountLocked()
			return nil
		}
	}
	return errors.New("agent not found")
}

func (f *fakeTeamController) PauseAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap.Paused = true
	for i := range f.snap.Agents {
		if f.snap.Agents[i].State == tui.AgentStateWorking {
			f.snap.Agents[i].PausePending = true
		} else {
			f.snap.Agents[i].State = tui.AgentStatePaused
		}
	}
	f.recountLocked()
}

func (f *fakeTeamController) ResumeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap.Paused = false
	for i := range f.snap.Agents {
		f.snap.Agents[i].PausePending = false
		if f.snap.Agents[i].State == tui.AgentStatePaused {
			f.snap.Agents[i].State = tui.AgentStateIdle
		}
	}
	f.recountLocked()
}

func (f *fakeTeamController) TriggerPoll() {
	f.mu.Lock()
	f.pollCount++
	f.mu.Unlock()
}

func (f *fakeTeamController) Shutdown(_ context.Context) error {
	f.mu.Lock()
	f.shutdownCnt++
	f.mu.Unlock()
	return nil
}

func buildFourColumnSnapshot(now time.Time) *tui.Snapshot {
	return &tui.Snapshot{
		RepoName:     "Andon",
		TargetBranch: "dev",
		ReworkLimit:  3,
		FetchedAt:    now,
		Cards: []tui.Card{
			{
				IssueNumber:  11,
				Title:        "Design cache protocol",
				URL:          "https://github.com/AwayerCode/Andon/issues/11",
				State:        "OPEN",
				Task:         github.LabelTaskDesign,
				TaskRole:     github.RoleDesign,
				Status:       github.LabelStatusTodo,
				ColumnStatus: github.LabelStatusTodo,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
			{
				IssueNumber:  12,
				Title:        "Implement config parser",
				URL:          "https://github.com/AwayerCode/Andon/issues/12",
				State:        "OPEN",
				Task:         github.LabelTaskImplement,
				TaskRole:     github.RoleImplement,
				Status:       github.LabelStatusTodo,
				ColumnStatus: github.LabelStatusTodo,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
			{
				IssueNumber:     21,
				Title:           "Implement 3-tab TUI",
				URL:             "https://github.com/AwayerCode/Andon/issues/21",
				State:           "OPEN",
				Task:            github.LabelTaskImplement,
				TaskRole:        github.RoleImplement,
				Status:          github.LabelStatusInProgress,
				ColumnStatus:    github.LabelStatusInProgress,
				PRNumber:        101,
				PRTitle:         "feat(tui): 3-tab TUI",
				PRURL:           "https://github.com/AwayerCode/Andon/pull/101",
				OpenPRCount:     1,
				LinkedPRNumbers: []int{101},
				CISummary:       "passed(2): test(SUCCESS), lint(SUCCESS)",
				CIState:         "green",
				ReviewApproved:  true,
				ReworkRounds:    1,
				ReworkLimit:     3,
				Scope:           []string{"source/ui/tui", "tests/tui_test.go"},
				Consistent:      true,
			},
			{
				IssueNumber:     31,
				Title:           "Blocked on rework limit",
				URL:             "https://github.com/AwayerCode/Andon/issues/31",
				State:           "OPEN",
				Task:            github.LabelTaskImplement,
				TaskRole:        github.RoleImplement,
				Status:          github.LabelStatusBlock,
				ColumnStatus:    github.LabelStatusBlock,
				PRNumber:        109,
				PRTitle:         "fix: flaky gate",
				PRURL:           "https://github.com/AwayerCode/Andon/pull/109",
				OpenPRCount:     1,
				LinkedPRNumbers: []int{109},
				CISummary:       "failed(1): race(FAILURE)",
				CIState:         "failed",
				CIReason:        "failed CI check(s): race(FAILURE)",
				ReviewReason:    "latest review verdict is REQUEST_CHANGES",
				ReworkRounds:    3,
				ReworkLimit:     3,
				Consistent:      false,
				Blocked:         true,
				FactReason:      "Issue #31 reached rework limit (3/3); block on status::block",
				BlockReason:     "Reached rework limit (3/3) due to persistent race failure",
				BlockTime:       now.Add(-10 * time.Minute),
			},
			{
				IssueNumber:  42,
				Title:        "Completed verify task",
				URL:          "https://github.com/AwayerCode/Andon/issues/42",
				State:        "CLOSED",
				Task:         github.LabelTaskVerify,
				TaskRole:     github.RoleVerify,
				Status:       github.LabelStatusDone,
				ColumnStatus: github.LabelStatusDone,
				ReworkRounds: 0,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
			{
				IssueNumber:  41,
				Title:        "Design done awaiting prerequisite",
				URL:          "https://github.com/AwayerCode/Andon/issues/41",
				State:        "OPEN",
				Task:         github.LabelTaskDesign,
				TaskRole:     github.RoleDesign,
				Status:       github.LabelStatusDone,
				ColumnStatus: github.LabelStatusDone,
				ReworkRounds: 0,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
		},
	}
}

func buildSampleDesignSnapshot(now time.Time, ok bool, violations []design.Violation) *tui.DesignSnapshot {
	return &tui.DesignSnapshot{
		RepoRoot: "/tmp/demo",
		File:     "/tmp/demo/design.yaml",
		Exists:   true,
		OK:       ok,
		Architecture: &design.Architecture{
			Roots: []string{"source"},
			Layers: []design.Layer{
				{ID: "entry", Name: "Entry", Summary: "CLI command tree"},
				{ID: "view", Name: "View", Summary: "Interactive TUI"},
				{ID: "core", Name: "Core", Summary: "Stateless rules and shared helpers"},
			},
			Modules: []design.Module{
				{ID: "cli", Path: "source/cli", Layer: "entry", Summary: "Cobra commands", DependsOn: []string{"tui", "shared"}, KeyFiles: []string{"source/cli/root.go"}},
				{ID: "tui", Path: "source/ui/tui", Layer: "view", Summary: "3-tab Bubble Tea UI", DependsOn: []string{"shared"}, KeyFiles: []string{"source/ui/tui/model.go", "source/ui/tui/run.go"}},
				{ID: "shared", Path: "source/shared", Layer: "core", Summary: "Config and contracts", KeyFiles: []string{"source/shared/config.go"}},
			},
		},
		Violations: violations,
		CheckedAt:  now,
	}
}

func TestTUI_BuildSnapshotFourColumnsReworkBlockAndPureJSON(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := &shared.Config{
		RepoRoot: "/tmp/demo-repo",
		Issue: shared.IssueConfig{
			ExemptLabels: shared.DefaultIssueExemptLabels,
			RequiredKeys: shared.DefaultIssueRequiredKeys,
		},
		PR: shared.PRConfig{
			TargetBranch: "dev",
			RequiredKeys: shared.DefaultPRRequiredKeys,
		},
		ReworkLimit: 3,
	}

	unblockTS := now.Add(-20 * time.Minute)
	oldBlockTS := now.Add(-30 * time.Minute)
	newBlockTS := now.Add(-5 * time.Minute)

	issues := []github.IssueSummary{
		// Plain unlabeled issue: ignored.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 1, "title": "Plain bug", "body": "no task labels", "state": "OPEN",
			"labels": labelMaps("bug"),
		}),
		// Exempt issue: ignored.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 2, "title": "Exempt typo", "body": "typo", "state": "OPEN",
			"labels": labelMaps("exempt:trivial", github.LabelTaskDesign, github.LabelStatusTodo),
		}),
		// Todo (task::design + status::todo).
		makeIssueSummaryJSON(t, map[string]any{
			"number": 10, "title": "Design task", "body": "raw notes", "url": "https://gh/i/10", "state": "OPEN",
			"labels": labelMaps(github.LabelTaskDesign, github.LabelStatusTodo),
		}),
		// In Progress (task::verify + status::in-progress) with 2 old REQUEST_CHANGES before unblock + 1 after => rework = 1/3.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 20, "title": "Verify task", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/20", "state": "OPEN",
			"labels": labelMaps(github.LabelTaskVerify, github.LabelStatusInProgress),
			"comments": []map[string]string{
				{"body": github.FormatUnblockMarker(github.LabelTaskImplement, unblockTS), "createdAt": unblockTS.Format(time.RFC3339)},
			},
		}),
		// Block (task::implement + status::block) with old pre-unblock comment, real block comment, and fenced spoof.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 30, "title": "Blocked task", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/30", "state": "OPEN",
			"labels": labelMaps(github.LabelTaskImplement, github.LabelStatusBlock),
			"comments": []map[string]string{
				{"body": github.FormatBlockComment(github.LabelTaskImplement, "Old pre-unblock reason", oldBlockTS), "createdAt": oldBlockTS.Format(time.RFC3339)},
				{"body": github.FormatUnblockMarker(github.LabelTaskImplement, unblockTS), "createdAt": unblockTS.Format(time.RFC3339)},
				{"body": github.FormatBlockComment(github.LabelTaskImplement, "Premise conflict on API schema", newBlockTS), "createdAt": newBlockTS.Format(time.RFC3339)},
				{"body": "```md\n<!-- andon:block task=task::implement ts=2026-12-08T11:59:00Z -->\nBlocked `task::implement` (`status::block`): spoof inside code block\n```", "createdAt": now.Add(-1 * time.Minute).Format(time.RFC3339)},
			},
		}),
		// Design Done awaiting promotion (task::design + status::done).
		makeIssueSummaryJSON(t, map[string]any{
			"number": 40, "title": "Design done task", "body": validIssueContractBody("source/cli"), "url": "https://gh/i/40", "state": "OPEN",
			"labels": labelMaps(github.LabelTaskDesign, github.LabelStatusDone),
		}),
		// Verify Done (closed).
		makeIssueSummaryJSON(t, map[string]any{
			"number": 50, "title": "Closed done task", "body": validIssueContractBody("source/github"), "url": "https://gh/i/50", "state": "CLOSED",
			"labels": labelMaps(github.LabelTaskVerify, github.LabelStatusDone),
		}),
		// Invalid labels (missing task::*): routes to Block column, CanUnblock() == false.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 60, "title": "Broken labels", "body": validIssueContractBody("source/cli"), "url": "https://gh/i/60", "state": "OPEN",
			"labels": labelMaps(github.LabelStatusTodo),
		}),
	}

	prs := []github.PRSummary{
		makePRSummaryJSON(t, map[string]any{
			"number": 200, "title": "PR for #20", "body": validPRContractBody("20"), "url": "https://gh/p/200",
			"state": "OPEN", "isDraft": false, "baseRefName": "dev", "headRefOid": "abc12345",
			"reviewDecision": "APPROVED",
			"reviews": []map[string]any{
				{"state": "CHANGES_REQUESTED", "submittedAt": now.Add(-50 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "old1"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": now.Add(-40 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "old2"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": now.Add(-15 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "old3"}},
				{"state": "APPROVED", "submittedAt": now.Add(-5 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "abc12345"}},
			},
			"statusCheckRollup": []map[string]any{
				{"name": "go-test", "status": "COMPLETED", "conclusion": "SUCCESS"},
			},
		}),
	}

	snap := tui.BuildSnapshot(cfg, issues, prs, 3, now)
	if snap.RepoName != "demo-repo" || snap.TargetBranch != "dev" || snap.ReworkLimit != 3 {
		t.Fatalf("unexpected snapshot metadata: %+v", snap)
	}
	if len(snap.Cards) != 6 {
		t.Fatalf("expected 6 managed cards, got %d: %+v", len(snap.Cards), snap.Cards)
	}

	// Verify pure JSON serialization with zero ANSI codes.
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot JSON: %v", err)
	}
	if strings.Contains(string(rawJSON), "\x1b[") {
		t.Fatalf("snapshot JSON must contain zero ANSI escape codes: %s", string(rawJSON))
	}

	byNum := make(map[int]tui.Card, len(snap.Cards))
	for _, c := range snap.Cards {
		byNum[c.IssueNumber] = c
	}

	if c := byNum[10]; c.ColumnStatus != github.LabelStatusTodo || c.Task != github.LabelTaskDesign || c.TaskRole != "design" {
		t.Fatalf("unexpected todo design card #10: %+v", c)
	}
	if c := byNum[20]; c.ColumnStatus != github.LabelStatusInProgress || c.Task != github.LabelTaskVerify || c.PRNumber != 200 || c.ReworkRounds != 1 || c.CIState != "green" || !c.ReviewApproved || !c.Consistent {
		t.Fatalf("unexpected verify in-progress card #20: %+v", c)
	}
	if c := byNum[30]; c.ColumnStatus != github.LabelStatusBlock || !c.CanUnblock() || c.BlockReason != "Premise conflict on API schema" {
		t.Fatalf("unexpected blocked card #30: %+v", c)
	}
	if c := byNum[40]; c.ColumnStatus != github.LabelStatusDone || !c.CanPromote() || c.CanUnblock() {
		t.Fatalf("unexpected design-done card #40: %+v", c)
	}
	if c := byNum[50]; c.ColumnStatus != github.LabelStatusDone || c.CanPromote() || !c.Consistent {
		t.Fatalf("unexpected verify-done card #50: %+v", c)
	}
	if c := byNum[60]; c.ColumnStatus != github.LabelStatusBlock || c.Consistent || c.CanUnblock() {
		t.Fatalf("unexpected invalid-label card #60: %+v", c)
	}
}

func TestTUI_TopTabBarBoardVsAutoModes(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snap := buildFourColumnSnapshot(now)
	designSnap := buildSampleDesignSnapshot(now, true, nil)

	// 1. Read-only board mode (Team == nil): 2 tabs only (Tasks | Design).
	boardModel := tui.NewModel(tui.Options{
		InitialSnapshot: snap,
		InitialDesign:   designSnap,
	})
	next, _ := boardModel.Update(tea.WindowSizeMsg{Width: 140, Height: 38})
	boardModel = next.(tui.Model)

	if got := boardModel.Tabs(); !slices.Equal(got, []tui.Tab{tui.TabTasks, tui.TabDesign}) {
		t.Fatalf("expected board tabs [Tasks, Design], got %v", got)
	}
	boardPlain := ansi.Strip(boardModel.View())
	if strings.Contains(boardPlain, "Agents") {
		t.Fatalf("board mode must NOT display Agents tab:\n%s", boardPlain)
	}
	if !strings.Contains(boardPlain, "[1] Tasks") || !strings.Contains(boardPlain, "[2] Design") {
		t.Fatalf("board mode missing tab bar entries:\n%s", boardPlain)
	}

	boardModel, _ = sendTUIKey(boardModel, "tab")
	if boardModel.ActiveTab() != tui.TabDesign {
		t.Fatalf("expected Tab to switch board mode to Design, got %v", boardModel.ActiveTab())
	}
	boardModel, _ = sendTUIKey(boardModel, "shift+tab")
	if boardModel.ActiveTab() != tui.TabTasks {
		t.Fatalf("expected Shift+Tab to switch back to Tasks, got %v", boardModel.ActiveTab())
	}
	boardModel, _ = sendTUIKey(boardModel, "2")
	if boardModel.ActiveTab() != tui.TabDesign {
		t.Fatalf("expected '2' in board mode to switch to Design, got %v", boardModel.ActiveTab())
	}
	boardModel, _ = sendTUIKey(boardModel, "3")
	if boardModel.ActiveTab() != tui.TabDesign {
		t.Fatalf("expected '3' in 2-tab board mode to be a no-op, got %v", boardModel.ActiveTab())
	}
	boardModel, _ = sendTUIKey(boardModel, "1")
	if boardModel.ActiveTab() != tui.TabTasks {
		t.Fatalf("expected '1' to return to Tasks, got %v", boardModel.ActiveTab())
	}

	// 2. Auto mode (Team != nil): 3 tabs (Tasks | Agents | Design) + local team summary in status bar.
	team := newFakeTeamController(now)
	autoModel := tui.NewModel(tui.Options{
		InitialSnapshot: snap,
		InitialDesign:   designSnap,
		Team:            team,
		Now:             func() time.Time { return now },
	})
	defer autoModel.Close()
	next, _ = autoModel.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	autoModel = next.(tui.Model)

	if got := autoModel.Tabs(); !slices.Equal(got, []tui.Tab{tui.TabTasks, tui.TabAgents, tui.TabDesign}) {
		t.Fatalf("expected auto tabs [Tasks, Agents, Design], got %v", got)
	}
	autoPlain := ansi.Strip(autoModel.View())
	for _, want := range []string{
		"[1] Tasks", "[2] Agents", "[3] Design",
		"Andon Auto · Andon (dev)",
		"Team Working:1 Idle:1 Paused:0",
		"@implement-1",
	} {
		if !strings.Contains(autoPlain, want) {
			t.Fatalf("auto mode view missing %q:\n%s", want, autoPlain)
		}
	}

	autoModel, _ = sendTUIKey(autoModel, "tab")
	if autoModel.ActiveTab() != tui.TabAgents {
		t.Fatalf("expected Tab -> Agents, got %v", autoModel.ActiveTab())
	}
	autoModel, _ = sendTUIKey(autoModel, "tab")
	if autoModel.ActiveTab() != tui.TabDesign {
		t.Fatalf("expected Tab -> Design, got %v", autoModel.ActiveTab())
	}
	autoModel, _ = sendTUIKey(autoModel, "tab")
	if autoModel.ActiveTab() != tui.TabTasks {
		t.Fatalf("expected Tab wrap -> Tasks, got %v", autoModel.ActiveTab())
	}
	autoModel, _ = sendTUIKey(autoModel, "3")
	if autoModel.ActiveTab() != tui.TabDesign {
		t.Fatalf("expected '3' -> Design, got %v", autoModel.ActiveTab())
	}
	autoModel, _ = sendTUIKey(autoModel, "2")
	if autoModel.ActiveTab() != tui.TabAgents {
		t.Fatalf("expected '2' -> Agents, got %v", autoModel.ActiveTab())
	}
	autoModel, _ = sendTUIKey(autoModel, "1")
	if autoModel.ActiveTab() != tui.TabTasks {
		t.Fatalf("expected '1' -> Tasks, got %v", autoModel.ActiveTab())
	}
}

func TestTUI_TasksTabRenderFilterUnblockPromoteAndJumpToAgent(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snap := buildFourColumnSnapshot(now)
	team := newFakeTeamController(now)

	var (
		unblockedIssues []int
		promotedIssues  []int
		refreshCount    atomic.Int32
	)
	loader := tui.SnapshotLoaderFunc(func(_ context.Context) (*tui.Snapshot, error) {
		refreshCount.Add(1)
		updated := *snap
		updated.Cards = append([]tui.Card(nil), snap.Cards...)
		for i := range updated.Cards {
			if slices.Contains(unblockedIssues, updated.Cards[i].IssueNumber) {
				updated.Cards[i].Status = github.LabelStatusTodo
				updated.Cards[i].ColumnStatus = github.LabelStatusTodo
				updated.Cards[i].Blocked = false
				updated.Cards[i].BlockReason = ""
				updated.Cards[i].Consistent = true
			}
			if slices.Contains(promotedIssues, updated.Cards[i].IssueNumber) {
				updated.Cards[i].Task = github.LabelTaskImplement
				updated.Cards[i].TaskRole = github.RoleImplement
				updated.Cards[i].Status = github.LabelStatusTodo
				updated.Cards[i].ColumnStatus = github.LabelStatusTodo
			}
		}
		return &updated, nil
	})
	actions := tui.TaskActionsFunc{
		UnblockFn: func(_ context.Context, issueNum int) error {
			unblockedIssues = append(unblockedIssues, issueNum)
			return nil
		},
		PromoteDesignFn: func(_ context.Context, issueNum int) error {
			promotedIssues = append(promotedIssues, issueNum)
			return nil
		},
	}

	m := tui.NewModel(tui.Options{
		InitialSnapshot: snap,
		Loader:          loader,
		Actions:         actions,
		Team:            team,
		Now:             func() time.Time { return now },
	})
	defer m.Close()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 42})
	m = next.(tui.Model)

	plain := ansi.Strip(m.View())
	for _, want := range []string{
		"Todo (2)", "status::todo",
		"In Progress (1)", "status::in-progress",
		"Block (1)", "status::block",
		"Done (2)", "status::done",
		"#11", "[design]",
		"#21", "[implement]", "@implement-1", "PR #101", "Rework 1/3",
		"#31", "BLOCKED", "Rework 3/3",
		"#41", "#42", "[verify]",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("Tasks view missing %q:\n%s", want, plain)
		}
	}

	// Narrow terminal must render safely without panic.
	narrowNext, _ := m.Update(tea.WindowSizeMsg{Width: 64, Height: 18})
	if !strings.Contains(ansi.Strip(narrowNext.(tui.Model).View()), "Andon Auto") {
		t.Fatalf("expected narrow terminal render to preserve header")
	}

	// Filter by local worker name "@implement-1" / "implement-1".
	m, _ = sendTUIKey(m, "/")
	for _, ch := range []string{"i", "m", "p", "l", "e", "m", "e", "n", "t", "-", "1"} {
		m, _ = sendTUIKey(m, ch)
	}
	m, _ = sendTUIKey(m, "enter")
	if m.FilterQuery() != "implement-1" || len(m.FilteredColumnCards(1)) != 1 || m.FilteredColumnCards(1)[0].IssueNumber != 21 {
		t.Fatalf("expected filter by active local worker 'implement-1' to match #21, got col1=%+v", m.FilteredColumnCards(1))
	}
	m, _ = sendTUIKey(m, "esc")
	if m.FilterQuery() != "" {
		t.Fatalf("expected Esc to clear filter")
	}

	// Refresh (`r`) triggers both SnapshotLoader and TeamController.TriggerPoll().
	m, refreshCmd := sendTUIKey(m, "r")
	if refreshCmd == nil {
		t.Fatalf("expected refresh cmd from 'r'")
	}
	next, _ = m.Update(refreshCmd())
	m = next.(tui.Model)
	if team.pollCount != 1 || refreshCount.Load() != 1 {
		t.Fatalf("expected 'r' to call TriggerPoll and LoadSnapshot, pollCount=%d refreshCount=%d", team.pollCount, refreshCount.Load())
	}

	// Navigate to In Progress (col 1, #21), open detail modal, verify detail content, then press `g` to jump to Agent logs.
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "enter")
	if !m.InDetailModal() {
		t.Fatalf("expected detail modal open on #21")
	}
	detailPlain := ansi.Strip(m.View())
	for _, want := range []string{"Issue #21", "PR #101", "APPROVE (HEAD verified)", "implement-1", "[g] Agent Log (implement-1)"} {
		if !strings.Contains(detailPlain, want) {
			t.Fatalf("detail modal missing %q:\n%s", want, detailPlain)
		}
	}
	// Jump to Agent log via `g`.
	m, _ = sendTUIKey(m, "g")
	if m.ActiveTab() != tui.TabAgents || m.InDetailModal() {
		t.Fatalf("expected 'g' to close modal and jump to Agents tab, tab=%v modal=%v", m.ActiveTab(), m.InDetailModal())
	}
	if ag, ok := m.SelectedAgent(); !ok || ag.WorkerID != "implement-1" {
		t.Fatalf("expected 'g' to select implement-1, got %+v (ok=%v)", ag, ok)
	}
	if logs := m.SelectedAgentLogs(); len(logs) != 2 {
		t.Fatalf("expected implement-1 logs loaded after jump, got %d", len(logs))
	}

	// Return to Tasks tab (`1`), navigate to Block column (col 2, #31), one-key Unblock (`u`).
	m, _ = sendTUIKey(m, "1")
	m, _ = sendTUIKey(m, "right")
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 31 || !card.CanUnblock() {
		t.Fatalf("expected blocked card #31 selected, got %+v", card)
	}
	m, unblockCmd := sendTUIKey(m, "u")
	if unblockCmd == nil {
		t.Fatalf("expected unblock cmd from 'u' on status::block card")
	}
	next, postRefresh := m.Update(unblockCmd())
	m = next.(tui.Model)
	if !slices.Equal(unblockedIssues, []int{31}) {
		t.Fatalf("expected TaskActions.Unblock(31), got %v", unblockedIssues)
	}
	if !strings.Contains(m.Notice(), "Unblocked #31 -> status::todo") || postRefresh == nil {
		t.Fatalf("expected unblock notice and refresh cmd, notice=%q cmd=%v", m.Notice(), postRefresh)
	}
	next, _ = m.Update(postRefresh())
	m = next.(tui.Model)
	if len(m.FilteredColumnCards(2)) != 0 {
		t.Fatalf("expected Block column empty after unblocking #31, got %+v", m.FilteredColumnCards(2))
	}

	// Navigate to Done column (col 3), select #41 (task::design + status::done), one-key Promote (`m`).
	m, _ = sendTUIKey(m, "right")
	// Done column is sorted descending by IssueNumber: #42 then #41.
	m, _ = sendTUIKey(m, "down")
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 41 || !card.CanPromote() {
		t.Fatalf("expected design-done card #41 selected, got %+v", card)
	}
	m, promoteCmd := sendTUIKey(m, "m")
	if promoteCmd == nil {
		t.Fatalf("expected promote cmd from 'm' on task::design + status::done card")
	}
	next, postRefresh = m.Update(promoteCmd())
	m = next.(tui.Model)
	if !slices.Equal(promotedIssues, []int{41}) {
		t.Fatalf("expected TaskActions.PromoteDesign(41), got %v", promotedIssues)
	}
	if !strings.Contains(m.Notice(), "Promoted #41 -> task::implement + status::todo") || postRefresh == nil {
		t.Fatalf("expected promote notice and refresh cmd, notice=%q", m.Notice())
	}
	next, _ = m.Update(postRefresh())
	m = next.(tui.Model)
	if len(m.FilteredColumnCards(3)) != 1 || m.FilteredColumnCards(3)[0].IssueNumber != 42 {
		t.Fatalf("expected only #42 remaining in Done column after promoting #41, got %+v", m.FilteredColumnCards(3))
	}
}

func TestTUI_AgentsTabControlsLiveLogsAndGracefulShutdown(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snap := buildFourColumnSnapshot(now)
	team := newFakeTeamController(now)

	m := tui.NewModel(tui.Options{
		InitialSnapshot: snap,
		Team:            team,
		Now:             func() time.Time { return now },
	})
	defer m.Close()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 150, Height: 30})
	m = next.(tui.Model)

	// Switch to Agents tab (`2`).
	m, _ = sendTUIKey(m, "2")
	if m.ActiveTab() != tui.TabAgents {
		t.Fatalf("expected Agents tab active")
	}

	// Select implement-1 (`down`) and verify roster & live logs render.
	m, _ = sendTUIKey(m, "down")
	plain := ansi.Strip(m.View())
	for _, want := range []string{
		"Team Roster (2)",
		"design-1 [design]",
		"implement-1 [implement]",
		"working #21",
		"codex/o3",
		"2m15s",
		"Live Logs · implement-1",
		"starting implement-1 on #21",
		"running go test ./tests/...",
		"tail:ON",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("Agents tab view missing %q:\n%s", want, plain)
		}
	}

	// Emit a live log event through Subscribe() and deliver it through Init()'s waitTeamEventCmd.
	team.emit(tui.TeamEvent{
		Kind:      tui.EventAgentLog,
		Timestamp: now.Add(time.Second),
		WorkerID:  "implement-1",
		Log: &tui.LogEntry{
			Seq:       3,
			Timestamp: now.Add(time.Second),
			Line:      "live subscribed log line",
		},
	})
	initCmd := m.Init()
	if initCmd == nil {
		t.Fatalf("expected Init() batch cmd for Team subscription")
	}
	if batch, ok := initCmd().(tea.BatchMsg); ok {
		for _, subCmd := range batch {
			if subCmd == nil {
				continue
			}
			// Run only non-blocking event/load cmds; skip timer ticks via select/timeout.
			msgCh := make(chan tea.Msg, 1)
			go func(c tea.Cmd) { msgCh <- c() }(subCmd)
			select {
			case evMsg := <-msgCh:
				next, _ = m.Update(evMsg)
				m = next.(tui.Model)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if logs := m.SelectedAgentLogs(); len(logs) != 3 || logs[2].Line != "live subscribed log line" {
		t.Fatalf("expected live subscribed log line delivered via Subscribe(), got %+v", logs)
	}

	// Stream 24 additional log lines to test scrolling & auto-tail.
	var lastLogSeq uint64 = 3
	for i := 0; i < 24; i++ {
		lastLogSeq++
		team.emit(tui.TeamEvent{
			Kind:      tui.EventAgentLog,
			Timestamp: now.Add(time.Duration(i+2) * time.Second),
			WorkerID:  "implement-1",
			Log: &tui.LogEntry{
				Seq:       lastLogSeq,
				Timestamp: now.Add(time.Duration(i+2) * time.Second),
				Line:      fmt.Sprintf("stream line %d", i+1),
			},
		})
	}
	// Sync remaining queued logs via 'r'.
	m, _ = sendTUIKey(m, "r")
	if len(m.SelectedAgentLogs()) != 27 {
		t.Fatalf("expected 27 retained log lines for implement-1, got %d", len(m.SelectedAgentLogs()))
	}
	// Scroll up disables auto-tail; 'G' re-enables auto-tail.
	m, _ = sendTUIKey(m, "pgup")
	if m.LogAutoTail() {
		t.Fatalf("expected pgup to pause auto-tail")
	}
	m, _ = sendTUIKey(m, "G")
	if !m.LogAutoTail() {
		t.Fatalf("expected 'G' to resume auto-tail")
	}

	// Pause selected working agent (`p`) -> pausePending, then resume (`p`).
	m, _ = sendTUIKey(m, "p")
	if ag, ok := m.SelectedAgent(); !ok || !ag.PausePending {
		t.Fatalf("expected implement-1 pausePending=true after 'p', got %+v", ag)
	}
	m, _ = sendTUIKey(m, "p")
	if ag, ok := m.SelectedAgent(); !ok || ag.PausePending {
		t.Fatalf("expected implement-1 resumed after second 'p', got %+v", ag)
	}

	// Global PauseAll / ResumeAll (`P`).
	m, _ = sendTUIKey(m, "P")
	if !m.TeamSnapshot().Paused {
		t.Fatalf("expected TeamSnapshot.Paused=true after 'P'")
	}
	m, _ = sendTUIKey(m, "P")
	if m.TeamSnapshot().Paused {
		t.Fatalf("expected TeamSnapshot.Paused=false after second 'P'")
	}

	// Add Agent modal (`a`): pick verify (`3`), enter agent `codex`, model `o4-mini`, submit (`enter`).
	m, _ = sendTUIKey(m, "a")
	if !m.InAddAgentModal() {
		t.Fatalf("expected Add Agent modal open after 'a'")
	}
	m, _ = sendTUIKey(m, "3")   // role = verify
	m, _ = sendTUIKey(m, "tab") // field = agent
	for _, ch := range []string{"c", "o", "d", "e", "x"} {
		m, _ = sendTUIKey(m, ch)
	}
	m, _ = sendTUIKey(m, "tab") // field = model
	for _, ch := range []string{"o", "4", "-", "m", "i", "n", "i"} {
		m, _ = sendTUIKey(m, ch)
	}
	m, addCmd := sendTUIKey(m, "enter")
	if addCmd == nil {
		t.Fatalf("expected async addAgent cmd on Enter")
	}
	next, _ = m.Update(addCmd())
	m = next.(tui.Model)
	if m.InAddAgentModal() {
		t.Fatalf("expected Add Agent modal closed after successful add")
	}
	if ag, ok := m.SelectedAgent(); !ok || ag.WorkerID != "verify-1" || ag.Agent != "codex" || ag.Model != "o4-mini" {
		t.Fatalf("expected newly added verify-1 selected with overrides, got %+v", ag)
	}

	// Dismiss confirmation modal (`x`): cancel first (`n`), then confirm (`x` -> `y`).
	m, _ = sendTUIKey(m, "x")
	if !m.InDismissModal() {
		t.Fatalf("expected Dismiss confirmation modal after 'x'")
	}
	m, _ = sendTUIKey(m, "n")
	if m.InDismissModal() || len(m.TeamSnapshot().Agents) != 3 {
		t.Fatalf("expected 'n' to cancel dismiss")
	}
	m, _ = sendTUIKey(m, "x")
	m, dismissCmd := sendTUIKey(m, "y")
	if dismissCmd == nil {
		t.Fatalf("expected dismiss cmd on 'y'")
	}
	next, _ = m.Update(dismissCmd())
	m = next.(tui.Model)
	if m.InDismissModal() || len(m.TeamSnapshot().Agents) != 2 {
		t.Fatalf("expected verify-1 dismissed, remaining agents=%d", len(m.TeamSnapshot().Agents))
	}

	// Graceful quit (`q`): invokes TeamController.Shutdown before tea.Quit.
	m, shutdownCmd := sendTUIKey(m, "q")
	if !m.IsShuttingDown() || shutdownCmd == nil {
		t.Fatalf("expected 'q' in auto mode to start graceful shutdown")
	}
	next, quitCmd := m.Update(shutdownCmd())
	m = next.(tui.Model)
	if team.shutdownCnt != 1 {
		t.Fatalf("expected TeamController.Shutdown called once, got %d", team.shutdownCnt)
	}
	if quitCmd == nil {
		t.Fatalf("expected tea.Quit cmd after shutdown completes")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg after shutdown completes")
	}
}

func TestTUI_DesignTabLayersHighlightDriftHotReloadAndMissingGuidance(t *testing.T) {
	// 1. Missing design.yaml guidance.
	missingDir := t.TempDir()
	missingLoader := tui.NewDesignLoader(missingDir, "")
	mMissing := tui.NewModel(tui.Options{DesignLoader: missingLoader})
	initCmd := mMissing.Init()
	if initCmd == nil {
		t.Fatalf("expected Init() to load design")
	}
	next, _ := mMissing.Update(initCmd())
	mMissing = next.(tui.Model)
	mMissing, _ = sendTUIKey(mMissing, "2") // switch to Design tab
	missingView := ansi.Strip(mMissing.View())
	for _, want := range []string{"DESIGN.YAML NOT FOUND", "andon design check", "roots:", "layers:", "modules:"} {
		if !strings.Contains(missingView, want) {
			t.Fatalf("missing design.yaml guidance missing %q:\n%s", want, missingView)
		}
	}

	// 2. Real design.yaml with valid structure -> upstream/downstream highlight -> drift -> hot-reload fix.
	repoDir := t.TempDir()
	for _, rel := range []string{
		"source/cli/root.go",
		"source/ui/tui/model.go",
		"source/shared/config.go",
	} {
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte("package demo\n"), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
	designYAML := strings.TrimSpace(`
roots:
  - source
layers:
  - id: entry
    name: Entry
    summary: CLI entry points
  - id: view
    name: View
    summary: Interactive TUI
  - id: core
    name: Core
    summary: Shared primitives
modules:
  - id: cli
    path: source/cli
    layer: entry
    summary: Thin Cobra CLI wiring
    depends_on: [tui, shared]
    key_files: [source/cli/root.go]
  - id: tui
    path: source/ui/tui
    layer: view
    summary: 3-tab Bubble Tea UI
    depends_on: [shared]
    key_files: [source/ui/tui/model.go]
  - id: shared
    path: source/shared
    layer: core
    summary: Strict config and helpers
    key_files: [source/shared/config.go]
`) + "\n"
	if err := os.WriteFile(filepath.Join(repoDir, "design.yaml"), []byte(designYAML), 0o644); err != nil {
		t.Fatalf("write design.yaml: %v", err)
	}

	loader := tui.NewDesignLoader(repoDir, "")
	m := tui.NewModel(tui.Options{DesignLoader: loader})
	next, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m = next.(tui.Model)
	next, _ = m.Update(m.Init()())
	m = next.(tui.Model)
	m, _ = sendTUIKey(m, "2") // Design tab

	// Navigate down to `tui` module: upstream should be `cli`, downstream should be `shared`.
	m, _ = sendTUIKey(m, "down")
	mod, ok := m.SelectedDesignModule()
	if !ok || mod.ID != "tui" {
		t.Fatalf("expected 'tui' module selected after down, got %+v (ok=%v)", mod, ok)
	}
	if up := m.DesignUpstreamIDs("tui"); !slices.Equal(up, []string{"cli"}) {
		t.Fatalf("expected upstream [cli], got %v", up)
	}
	if down := m.DesignDownstreamIDs("tui"); !slices.Equal(down, []string{"shared"}) {
		t.Fatalf("expected downstream [shared], got %v", down)
	}

	okView := ansi.Strip(m.View())
	for _, want := range []string{
		"STRUCTURE OK",
		"3 layers · 3 modules",
		"↑ UP cli",
		"● tui",
		"↓ DOWN shared",
		"Module: tui",
		"source/ui/tui",
		"source/ui/tui/model.go",
		"3-tab Bubble Tea UI",
	} {
		if !strings.Contains(okView, want) {
			t.Fatalf("Design tab OK view missing %q:\n%s", want, okView)
		}
	}

	// Introduce drift: add an unmanaged stray directory under source/ and press `r` to hot-reload.
	strayDir := filepath.Join(repoDir, "source", "stray")
	if err := os.MkdirAll(strayDir, 0o755); err != nil {
		t.Fatalf("mkdir stray: %v", err)
	}
	m, reloadCmd := sendTUIKey(m, "r")
	if reloadCmd == nil {
		t.Fatalf("expected reload cmd from 'r' on Design tab")
	}
	next, _ = m.Update(reloadCmd())
	m = next.(tui.Model)
	if m.DesignSnapshot() == nil || m.DesignSnapshot().OK || len(m.DesignSnapshot().Violations) == 0 {
		t.Fatalf("expected structure drift after creating stray directory, got %+v", m.DesignSnapshot())
	}
	driftView := ansi.Strip(m.View())
	if !strings.Contains(driftView, "DRIFT: 1 violation(s)") || !strings.Contains(driftView, "source/stray") {
		t.Fatalf("expected drift badge and stray path in Design view:\n%s", driftView)
	}

	// Remove stray directory and hot-reload (`r`): badge returns to STRUCTURE OK while preserving selection `tui`.
	if err := os.RemoveAll(strayDir); err != nil {
		t.Fatalf("remove stray: %v", err)
	}
	m, reloadCmd = sendTUIKey(m, "r")
	next, _ = m.Update(reloadCmd())
	m = next.(tui.Model)
	if !m.DesignSnapshot().OK {
		t.Fatalf("expected STRUCTURE OK after removing stray directory, got violations: %+v", m.DesignSnapshot().Violations)
	}
	if mod, ok := m.SelectedDesignModule(); !ok || mod.ID != "tui" {
		t.Fatalf("expected 'tui' selection preserved across reload, got %+v", mod)
	}
}

func TestTUI_GitHubSnapshotLoaderAndRealTaskActionsDelegation(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	openIssuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 70, "title": "Blocked implement issue", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/70", "state": "OPEN", "labels": labelMaps(github.LabelTaskImplement, github.LabelStatusBlock)},
		{"number": 71, "title": "Design done issue", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/71", "state": "OPEN", "labels": labelMaps(github.LabelTaskDesign, github.LabelStatusDone)},
	})
	closedIssuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 69, "title": "Closed done issue", "body": validIssueContractBody("source/github"), "url": "https://gh/i/69", "state": "CLOSED", "labels": labelMaps(github.LabelTaskVerify, github.LabelStatusDone)},
	})

	var (
		unblockComment string
		unblockEdit    []string
		promoteEdit    []string
	)
	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 4 && args[0] == "issue" && args[1] == "list" {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--state" && args[i+1] == "closed" {
					return string(closedIssuesJSON), "", nil
				}
			}
			return string(openIssuesJSON), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return "[]", "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "view" && args[2] == "70" {
			return `{"labels":[{"name":"task::implement"},{"name":"status::block"}]}`, "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "view" && args[2] == "71" {
			return `{"labels":[{"name":"task::design"},{"name":"status::done"}]}`, "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "comment" && args[2] == "70" {
			unblockComment = stdin
			return "", "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "edit" && args[2] == "70" {
			unblockEdit = append([]string(nil), args...)
			return "", "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "edit" && args[2] == "71" {
			promoteEdit = append([]string(nil), args...)
			return "", "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	cfg, err := shared.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	loader := tui.NewGitHubSnapshotLoader(cfg, 0)
	snap, err := loader.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatalf("LoadSnapshot failed: %v", err)
	}
	if len(snap.CardsForColumn(github.LabelStatusBlock)) != 1 || len(snap.CardsForColumn(github.LabelStatusDone)) != 2 {
		t.Fatalf("unexpected columns from GitHubSnapshotLoader: %+v", snap.Cards)
	}

	actions := tui.NewGitHubTaskActions(cfg)
	if err := actions.Unblock(context.Background(), 70); err != nil {
		t.Fatalf("real TaskActions.Unblock failed: %v", err)
	}
	if !strings.Contains(unblockComment, "<!-- andon:unblock task=task::implement") {
		t.Fatalf("expected unblock anchor comment, got: %q", unblockComment)
	}
	if joined := strings.Join(unblockEdit, " "); !strings.Contains(joined, "--remove-label status::block") || !strings.Contains(joined, "--add-label status::todo") {
		t.Fatalf("unexpected unblock edit args: %q", joined)
	}

	if err := actions.PromoteDesign(context.Background(), 71); err != nil {
		t.Fatalf("real TaskActions.PromoteDesign failed: %v", err)
	}
	if joined := strings.Join(promoteEdit, " "); !strings.Contains(joined, "--remove-label task::design") || !strings.Contains(joined, "--add-label task::implement") || !strings.Contains(joined, "--add-label status::todo") {
		t.Fatalf("unexpected promote edit args: %q", joined)
	}
}

func TestTUI_RealLoopTeamAdapterIntegration(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && (args[0] == "issue" || args[0] == "pr") && args[1] == "list" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restore()

	cfg, err := shared.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	team, err := loop.NewTeam(loop.TeamOptions{
		RepoRoot:    cfg.RepoRoot,
		Config:      cfg,
		Interval:    time.Hour,
		StartPaused: true,
	})
	if err != nil {
		t.Fatalf("loop.NewTeam failed: %v", err)
	}
	defer func() {
		_ = team.Shutdown(context.Background())
	}()

	ctrl := cli.NewTeamController(team)
	m := tui.NewModel(tui.Options{
		InitialSnapshot: &tui.Snapshot{RepoName: "Andon", TargetBranch: "dev", ReworkLimit: 3, FetchedAt: time.Now().UTC()},
		Team:            ctrl,
	})
	defer m.Close()

	// Switch to Agents tab, add a verify agent, resume all, dismiss it, and shutdown via `q`.
	m, _ = sendTUIKey(m, "2")
	initialCount := len(m.TeamSnapshot().Agents)
	if initialCount == 0 {
		t.Fatalf("expected default team members from andon.yaml")
	}

	m, _ = sendTUIKey(m, "a")
	m, _ = sendTUIKey(m, "3") // verify
	m, addCmd := sendTUIKey(m, "enter")
	next, _ := m.Update(addCmd())
	m = next.(tui.Model)
	if len(m.TeamSnapshot().Agents) != initialCount+1 {
		t.Fatalf("expected roster size %d after AddAgent, got %d", initialCount+1, len(m.TeamSnapshot().Agents))
	}

	m, _ = sendTUIKey(m, "P") // ResumeAll from StartPaused
	if m.TeamSnapshot().Paused {
		t.Fatalf("expected Team resumed after 'P'")
	}

	m, _ = sendTUIKey(m, "x")
	m, dismissCmd := sendTUIKey(m, "y")
	next, _ = m.Update(dismissCmd())
	m = next.(tui.Model)
	if len(m.TeamSnapshot().Agents) != initialCount {
		t.Fatalf("expected roster size %d after DismissAgent, got %d", initialCount, len(m.TeamSnapshot().Agents))
	}

	m, shutdownCmd := sendTUIKey(m, "q")
	next, quitCmd := m.Update(shutdownCmd())
	_ = next.(tui.Model)
	if quitCmd == nil {
		t.Fatalf("expected tea.Quit cmd after real loop.Team shutdown")
	}
}

func TestTUI_CLIAutoBoardAndStatusTUIWiring(t *testing.T) {
	// 1. Verify `auto` and `board` are registered in pipeline group.
	root := cli.NewRootCommand()
	for _, name := range []string{"auto", "board"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd == nil {
			t.Fatalf("missing `andon %s` command: %v", name, err)
		}
		if cmd.GroupID != "pipeline" {
			t.Fatalf("expected `%s` GroupID=pipeline, got %q", name, cmd.GroupID)
		}
	}

	// 2. Flag validations and removed `--claim-timeout` on `andon board`.
	if _, _, err := runRootCLI([]string{"auto", "--interval", "0s"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-auto] --interval must be > 0") {
		t.Fatalf("expected --interval error on `andon auto`, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"board", "--rework-limit", "0"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-board] --rework-limit must be >= 1") {
		t.Fatalf("expected --rework-limit error, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"board", "--claim-timeout", "30m"}, ""); err == nil || !strings.Contains(err.Error(), "unknown flag: --claim-timeout") {
		t.Fatalf("expected removed --claim-timeout flag to fail as unknown flag, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"board", "--refresh", "-5s"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-board] --refresh must be >= 0") {
		t.Fatalf("expected --refresh error, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"status", "--tui", "--json"}, ""); err == nil || !strings.Contains(err.Error(), "--tui and --json cannot be used together") {
		t.Fatalf("expected mutual exclusion error for --tui --json, got: %v", err)
	}

	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	restoreExec := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && (args[0] == "issue" || args[0] == "pr") && args[1] == "list" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restoreExec()

	// 3. Non-TTY error on `auto`, `board`, and `status --tui`.
	for _, args := range [][]string{{"auto"}, {"board"}, {"status", "--tui"}} {
		if _, _, err := runRootCLI(args, ""); err == nil || !strings.Contains(err.Error(), "interactive terminal (TTY) required") {
			t.Fatalf("expected TTY error for non-interactive %v, got: %v", args, err)
		}
	}

	// 4. `andon board` and `andon status --tui` wire Team==nil (2-tab Tasks | Design).
	var boardOpts []tui.Options
	restoreBoard := cli.SetBoardRunnerForTest(func(_ context.Context, opts tui.Options) error {
		boardOpts = append(boardOpts, opts)
		return nil
	})
	defer restoreBoard()

	if _, _, err := runRootCLI([]string{"board", "--rework-limit", "5", "--refresh", "15s"}, ""); err != nil {
		t.Fatalf("andon board failed: %v", err)
	}
	if _, _, err := runRootCLI([]string{"status", "--tui", "--rework-limit", "4"}, ""); err != nil {
		t.Fatalf("andon status --tui failed: %v", err)
	}
	if len(boardOpts) != 2 {
		t.Fatalf("expected 2 board launches, got %d", len(boardOpts))
	}
	if boardOpts[0].Team != nil || boardOpts[0].ReworkLimit != 5 || boardOpts[0].RefreshInterval != 15*time.Second || boardOpts[0].Loader == nil || boardOpts[0].Actions == nil || boardOpts[0].DesignLoader == nil {
		t.Fatalf("unexpected `andon board` options: %+v", boardOpts[0])
	}
	if boardOpts[1].Team != nil || boardOpts[1].ReworkLimit != 4 || boardOpts[1].Loader == nil || boardOpts[1].Actions == nil || boardOpts[1].DesignLoader == nil {
		t.Fatalf("unexpected `andon status --tui` options: %+v", boardOpts[1])
	}

	// 5. `andon auto --interval 45s --paused` wires Team!=nil (3-tab Tasks | Agents | Design).
	var autoOpts []tui.Options
	restoreAuto := cli.SetAutoRunnerForTest(func(_ context.Context, opts tui.Options) error {
		autoOpts = append(autoOpts, opts)
		return nil
	})
	defer restoreAuto()

	if _, _, err := runRootCLI([]string{"auto", "--interval", "45s", "--paused"}, ""); err != nil {
		t.Fatalf("andon auto failed: %v", err)
	}
	if len(autoOpts) != 1 {
		t.Fatalf("expected 1 auto launch, got %d", len(autoOpts))
	}
	ao := autoOpts[0]
	if ao.Team == nil || ao.Loader == nil || ao.Actions == nil || ao.DesignLoader == nil || ao.RefreshInterval != 45*time.Second {
		t.Fatalf("unexpected `andon auto` options: %+v", ao)
	}
	if !ao.Team.Snapshot().Paused {
		t.Fatalf("expected `andon auto --paused` to start Team in paused state")
	}

	// 6. Headless tui.Run in both board mode and auto mode (graceful shutdown on `q`).
	altScreen := false
	var boardOut bytes.Buffer
	if err := tui.Run(context.Background(), tui.Options{
		InitialSnapshot: buildFourColumnSnapshot(time.Now().UTC()),
		InitialDesign:   buildSampleDesignSnapshot(time.Now().UTC(), true, nil),
		Input:           strings.NewReader("q"),
		Output:          &boardOut,
		AltScreen:       &altScreen,
	}); err != nil {
		t.Fatalf("headless board tui.Run failed: %v", err)
	}
	if !strings.Contains(ansi.Strip(boardOut.String()), "Andon Board") {
		t.Fatalf("expected headless board output to render header, got:\n%s", ansi.Strip(boardOut.String()))
	}

	fakeTeam := newFakeTeamController(time.Now().UTC())
	var autoOut bytes.Buffer
	if err := tui.Run(context.Background(), tui.Options{
		InitialSnapshot: buildFourColumnSnapshot(time.Now().UTC()),
		InitialDesign:   buildSampleDesignSnapshot(time.Now().UTC(), true, nil),
		Team:            fakeTeam,
		Input:           strings.NewReader("q"),
		Output:          &autoOut,
		AltScreen:       &altScreen,
	}); err != nil {
		t.Fatalf("headless auto tui.Run failed: %v", err)
	}
	if fakeTeam.shutdownCnt != 1 {
		t.Fatalf("expected headless auto tui.Run to call Shutdown on 'q', got %d", fakeTeam.shutdownCnt)
	}
}

func TestTUI_StaleRefreshOrderAndColumnScrolling(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	var manyCards []tui.Card
	for i := 1; i <= 8; i++ {
		manyCards = append(manyCards, tui.Card{
			IssueNumber:  i,
			Title:        "Todo card item",
			Task:         github.LabelTaskImplement,
			TaskRole:     github.RoleImplement,
			Status:       github.LabelStatusTodo,
			ColumnStatus: github.LabelStatusTodo,
			ReworkLimit:  3,
			Consistent:   true,
			CIState:      "none",
		})
	}
	snapOld := &tui.Snapshot{RepoName: "Andon", TargetBranch: "dev", ReworkLimit: 3, FetchedAt: now, Cards: manyCards}
	snapNew := &tui.Snapshot{RepoName: "Andon", TargetBranch: "dev", ReworkLimit: 3, FetchedAt: now.Add(time.Minute), Cards: manyCards[:2]}

	var seq atomic.Int32
	loader := tui.SnapshotLoaderFunc(func(_ context.Context) (*tui.Snapshot, error) {
		if seq.Add(1) == 1 {
			return snapOld, nil
		}
		return snapNew, nil
	})

	m := tui.NewModel(tui.Options{InitialSnapshot: snapOld, Loader: loader})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 22}) // 2 cards visible per column
	m = next.(tui.Model)

	if view := ansi.Strip(m.View()); !strings.Contains(view, "↓ 6 more") {
		t.Fatalf("expected bottom scroll indicator in short viewport, got:\n%s", view)
	}
	for i := 0; i < 4; i++ {
		m, _ = sendTUIKey(m, "down")
	}
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 5 {
		t.Fatalf("expected card #5 selected after 4 downs, got %+v", card)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "↑") {
		t.Fatalf("expected top scroll indicator after scrolling down, got:\n%s", view)
	}

	m, cmd1 := sendTUIKey(m, "r")
	m, cmd2 := sendTUIKey(m, "r")
	msg1 := cmd1()
	msg2 := cmd2()

	next, _ = m.Update(msg2)
	m = next.(tui.Model)
	if len(m.FilteredColumnCards(0)) != 2 {
		t.Fatalf("expected latest refresh (2 cards), got %d", len(m.FilteredColumnCards(0)))
	}
	next, _ = m.Update(msg1)
	m = next.(tui.Model)
	if len(m.FilteredColumnCards(0)) != 2 {
		t.Fatalf("stale out-of-order refresh overwrote newer snapshot: got %d cards", len(m.FilteredColumnCards(0)))
	}
}

func TestTUI_GitHubSnapshotLoaderConcurrentRaceFree(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	openIssuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 81, "title": "Concurrent load issue", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/81", "state": "OPEN", "labels": labelMaps(github.LabelTaskDesign, github.LabelStatusTodo)},
	})

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--state" && args[i+1] == "closed" {
					return "[]", "", nil
				}
			}
			return string(openIssuesJSON), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	cfg, err := shared.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	loader := tui.NewGitHubSnapshotLoader(cfg, 0)

	const workers = 16
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			snap, loadErr := loader.LoadSnapshot(context.Background())
			if loadErr != nil {
				errCh <- loadErr
				return
			}
			if snap.ReworkLimit != cfg.EffectiveReworkLimit() || len(snap.Cards) != 1 {
				errCh <- errors.New("unexpected concurrent snapshot result")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for loadErr := range errCh {
		t.Fatalf("concurrent LoadSnapshot failed: %v", loadErr)
	}
}

func TestTUI_ForbiddenImportsAndBoardCleanupASTGuard(t *testing.T) {
	// 1. Strict package boundary: source/ui/tui must NEVER import loop, hook, workspace, os/exec, or net/http.
	tuiDir := filepath.Join("..", "source", "ui", "tui")
	entries, err := os.ReadDir(tuiDir)
	if err != nil {
		t.Fatalf("failed reading %s: %v", tuiDir, err)
	}

	forbiddenImports := map[string]bool{
		"github.com/AwayerCode/Andon/source/loop":      true,
		"github.com/AwayerCode/Andon/source/hook":      true,
		"github.com/AwayerCode/Andon/source/pipeline":  true,
		"github.com/AwayerCode/Andon/source/task":      true,
		"github.com/AwayerCode/Andon/source/workspace": true,
		"os/exec":  true,
		"net/http": true,
	}

	fset := token.NewFileSet()
	goFileCount := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		goFileCount++
		fullPath := filepath.Join(tuiDir, entry.Name())
		fileAST, parseErr := parser.ParseFile(fset, fullPath, nil, parser.ParseComments)
		if parseErr != nil {
			t.Fatalf("failed parsing %s: %v", fullPath, parseErr)
		}
		for _, imp := range fileAST.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if forbiddenImports[importPath] {
				t.Fatalf("source/ui/tui/%s has forbidden import %q", entry.Name(), importPath)
			}
			for _, badFrag := range []string{"/source/loop", "/source/hook", "/source/workspace", "/source/pipeline", "/source/task"} {
				if strings.Contains(importPath, badFrag) {
					t.Fatalf("source/ui/tui/%s has forbidden internal import %q", entry.Name(), importPath)
				}
			}
		}
	}
	if goFileCount == 0 {
		t.Fatalf("expected at least one .go file in %s", tuiDir)
	}

	// 2. source/cli/board.go must contain zero legacy ClaimTimeout or RecoverFromHuman references.
	boardBytes, err := os.ReadFile(filepath.Join("..", "source", "cli", "board.go"))
	if err != nil {
		t.Fatalf("failed reading source/cli/board.go: %v", err)
	}
	boardSrc := string(boardBytes)
	for _, legacy := range []string{"claim-timeout", "ClaimTimeout", "EffectiveClaimTimeout", "DefaultClaimTimeout", "claimTimeout", "RecoverFromHuman"} {
		if strings.Contains(boardSrc, legacy) {
			t.Fatalf("source/cli/board.go still contains forbidden legacy reference %q", legacy)
		}
	}
	boardAST, err := parser.ParseFile(fset, filepath.Join("..", "source", "cli", "board.go"), boardBytes, 0)
	if err != nil {
		t.Fatalf("failed parsing source/cli/board.go: %v", err)
	}
	ast.Inspect(boardAST, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if id.Name == "RecoverFromHuman" || id.Name == "ClaimTimeout" || id.Name == "EffectiveClaimTimeout" {
				t.Fatalf("source/cli/board.go AST contains forbidden identifier %q", id.Name)
			}
		}
		return true
	})
}
