package tests

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/ui/tui"
)

type spyTUIController struct {
	mu          sync.Mutex
	snap        pipeline.Snapshot
	statusNote  string
	lastErr     string
	active      []pipeline.ActiveWorkerInfo
	logs        map[int][]string
	subagents   map[int][]pipeline.SubagentRef
	wips        map[int]*pipeline.WorktreeWIP
	subs        []chan pipeline.Snapshot
	clearPlan   pipeline.ClearPlan
	clearResult pipeline.ClearResult

	setStateErr error
	switchErr   error
	refreshErr  error
	planErr     error
	clearErr    error

	setStateCalls []pipeline.PipelineState
	switchCalls   int
	refreshCalls  int
	planCalls     int
	clearCalls    int
	closeCalls    int
	unsubCalls    int
}

func newSpyTUIController(snap pipeline.Snapshot) *spyTUIController {
	if snap.Pipeline == "" {
		snap.Pipeline = pipeline.PipelineOff
	}
	return &spyTUIController{
		snap:       snap,
		statusNote: "Synced",
		logs:       make(map[int][]string),
		subagents:  make(map[int][]pipeline.SubagentRef),
		wips:       make(map[int]*pipeline.WorktreeWIP),
	}
}

func (s *spyTUIController) Snapshot() pipeline.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

func (s *spyTUIController) Subscribe() (<-chan pipeline.Snapshot, func()) {
	s.mu.Lock()
	ch := make(chan pipeline.Snapshot, 1)
	s.subs = append(s.subs, ch)
	s.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.mu.Lock()
			s.unsubCalls++
			close(ch)
			s.mu.Unlock()
		})
	}
}

func (s *spyTUIController) StatusNote() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusNote
}

func (s *spyTUIController) LastErr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

func (s *spyTUIController) ActiveWorkers() []pipeline.ActiveWorkerInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]pipeline.ActiveWorkerInfo, len(s.active))
	copy(out, s.active)
	return out
}

func (s *spyTUIController) TaskLogs(issueNum int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := s.logs[issueNum]
	out := make([]string, len(lines))
	copy(out, lines)
	return out
}

func (s *spyTUIController) TaskSubagents(issueNum int) []pipeline.SubagentRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	refs := s.subagents[issueNum]
	out := make([]pipeline.SubagentRef, len(refs))
	copy(out, refs)
	return out
}

func (s *spyTUIController) TaskWIP(issueNum int) *pipeline.WorktreeWIP {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.wips[issueNum]; w != nil {
		cp := *w
		return &cp
	}
	return nil
}

func (s *spyTUIController) SetPipelineState(_ context.Context, target pipeline.PipelineState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setStateCalls = append(s.setStateCalls, target)
	if s.setStateErr != nil {
		return s.setStateErr
	}
	s.snap.Pipeline = target
	s.statusNote = "Pipeline " + strings.ToUpper(string(target))
	return nil
}

func (s *spyTUIController) SwitchToDevAndStart(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.switchCalls++
	if s.switchErr != nil {
		return s.switchErr
	}
	s.snap.Pipeline = pipeline.PipelineOn
	s.statusNote = "Pipeline ON — dispatching tasks"
	return nil
}

func (s *spyTUIController) Refresh(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshCalls++
	if s.refreshErr != nil {
		return s.refreshErr
	}
	s.snap.RefreshedAt = time.Now()
	s.statusNote = "Synced"
	return nil
}

func (s *spyTUIController) PlanClear(_ context.Context) (pipeline.ClearPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planCalls++
	if s.planErr != nil {
		return pipeline.ClearPlan{}, s.planErr
	}
	return s.clearPlan, nil
}

func (s *spyTUIController) ExecuteClear(_ context.Context, _ pipeline.ClearPlan) (pipeline.ClearResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearCalls++
	if s.clearErr != nil {
		return pipeline.ClearResult{}, s.clearErr
	}
	s.snap.Pipeline = pipeline.PipelineOff
	s.statusNote = "Cleared local state"
	return s.clearResult, nil
}

func (s *spyTUIController) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeCalls++
	return nil
}

func runTUICmd(m *tui.Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			runTUICmd(m, sub)
		}
		return
	}
	_, next := m.Update(msg)
	if next != nil {
		// Do not recurse infinitely on tick/subscription commands.
		_ = next
	}
}

func TestTUI_FourColumnMappingAndMalformedFallback(t *testing.T) {
	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Tasks: []pipeline.Task{
			{
				IssueNumber: 1,
				IssueTitle:  "Design telemetry contract",
				State:       pipeline.StateReady,
				Stage:       pipeline.StageDesign,
			},
			{
				IssueNumber: 2,
				IssueTitle:  "Malformed stage-less blocked issue",
				State:       pipeline.StateBlocked,
				Stage:       "", // missing stage:* label -> must fall back to Design via BoardColumn()
				BlockReason: "missing required stage:* label",
			},
			{
				IssueNumber:     3,
				IssueTitle:      "Implement controller state machine",
				State:           pipeline.StateInProgress,
				Stage:           pipeline.StageImplement,
				SchedulerStatus: pipeline.SchedulerRunning,
			},
			{
				IssueNumber:     4,
				IssueTitle:      "Conflicting implement issue",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				SchedulerStatus: pipeline.SchedulerWaiting,
				ConflictWith:    3,
				WaitReason:      "scope conflict with #3 (running)",
			},
			{
				IssueNumber:     5,
				IssueTitle:      "Verify PR awaiting CI",
				State:           pipeline.StateInProgress,
				Stage:           pipeline.StageVerify,
				PRNumber:        50,
				SchedulerStatus: pipeline.SchedulerWaiting,
				WaitReason:      "CI pending",
			},
			{
				IssueNumber: 6,
				IssueTitle:  "Completed merged task",
				State:       pipeline.StateDone,
				Stage:       pipeline.StageDone,
				PRNumber:    51,
			},
		},
	}

	ctrl := newSpyTUIController(snap)
	ctrl.active = []pipeline.ActiveWorkerInfo{
		{
			IssueNumber: 3,
			IssueTitle:  "Implement controller state machine",
			Stage:       pipeline.StageImplement,
			WorkKind:    pipeline.WorkImplementInitial,
			Agent:       pipeline.AgentSpec{Name: "claude"},
			StartedAt:   now.Add(-42 * time.Second),
		},
	}

	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 32})

	plain := ansi.Strip(m.View())

	// Strictly 4 canonical columns: Design | Implement | Verify | Done.
	for _, wantCol := range []string{"Design", "Implement", "Verify", "Done"} {
		if !strings.Contains(plain, wantCol) {
			t.Fatalf("expected column %q in board view:\n%s", wantCol, plain)
		}
	}
	for _, legacyCol := range []string{"Merged"} {
		if strings.Contains(plain, legacyCol) {
			t.Fatalf("unexpected legacy column header %q in board view:\n%s", legacyCol, plain)
		}
	}

	// Verify column counts in header row: Design=2 (#1 + malformed #2), Implement=2 (#3 + #4), Verify=1 (#5), Done=1 (#6).
	lines := strings.Split(plain, "\n")
	var colHeaderLine string
	for _, l := range lines {
		if strings.Contains(l, "Design") && strings.Contains(l, "Implement") && strings.Contains(l, "Verify") && strings.Contains(l, "Done") {
			colHeaderLine = l
			break
		}
	}
	if colHeaderLine == "" {
		t.Fatalf("could not locate 4-column header line in wide view:\n%s", plain)
	}
	// Design column must carry count 2 (including malformed stage-less blocked #2).
	designSegment := colHeaderLine[:strings.Index(colHeaderLine, "Implement")]
	if !strings.Contains(designSegment, "2") {
		t.Fatalf("expected Design column count 2 (for #1 and stage-less blocked #2), got segment: %q", designSegment)
	}
	implSegment := colHeaderLine[strings.Index(colHeaderLine, "Implement"):strings.Index(colHeaderLine, "Verify")]
	if !strings.Contains(implSegment, "2") {
		t.Fatalf("expected Implement column count 2, got segment: %q", implSegment)
	}
	verifySegment := colHeaderLine[strings.Index(colHeaderLine, "Verify"):strings.Index(colHeaderLine, "Done")]
	if !strings.Contains(verifySegment, "1") {
		t.Fatalf("expected Verify column count 1, got segment: %q", verifySegment)
	}
	doneSegment := colHeaderLine[strings.Index(colHeaderLine, "Done"):]
	if !strings.Contains(doneSegment, "1") {
		t.Fatalf("expected Done column count 1, got segment: %q", doneSegment)
	}

	// Verify 3-signal pills rendered: blocked (#2), running duration (#3), wait #3 (#4), wait ci (#5).
	for _, want := range []string{"#1", "#2", "blocked", "#3", "42s", "#4", "wait #3", "#5", "wait ci", "#6"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in rendered board view:\n%s", want, plain)
		}
	}
}

func TestTUI_CompactLayoutActivationAndNarrowModals(t *testing.T) {
	snap := pipeline.Snapshot{
		RefreshedAt:  time.Now(),
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Tasks: []pipeline.Task{
			{IssueNumber: 10, IssueTitle: "Design API schema", State: pipeline.StateReady, Stage: pipeline.StageDesign},
			{IssueNumber: 11, IssueTitle: "Build parser", State: pipeline.StateBlocked, Stage: pipeline.StageImplement, BlockReason: "stuck"},
			{IssueNumber: 12, IssueTitle: "Verify build", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, SchedulerStatus: pipeline.SchedulerWaiting, WaitReason: "CI running"},
			{IssueNumber: 13, IssueTitle: "Shipped feature", State: pipeline.StateDone, Stage: pipeline.StageDone},
		},
	}

	ctrl := newSpyTUIController(snap)
	ctrl.logs[10] = []string{"[demo] starting design for #10", "[demo] completed design"}

	// Auto-activation threshold: width 76 -> wide, width 75 -> compact.
	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 76, Height: 30})
	if m.IsCompact() {
		t.Fatal("expected width 76 to stay in wide 4-column layout")
	}

	_, _ = m.Update(tea.WindowSizeMsg{Width: 75, Height: 30})
	if !m.IsCompact() {
		t.Fatal("expected width 75 (< 76) to auto-activate compact vertical layout")
	}

	compactPlain := ansi.Strip(m.View())
	for _, want := range []string{"Design", "Implement", "Verify", "Done", "#10", "#11", "blocked", "#12", "wait ci", "#13"} {
		if !strings.Contains(compactPlain, want) {
			t.Errorf("expected %q in compact view:\n%s", want, compactPlain)
		}
	}
	// Compact layout stacks stations vertically (Design and Implement must NOT be on the same line).
	for _, line := range strings.Split(compactPlain, "\n") {
		if strings.Contains(line, "Design") && strings.Contains(line, "Implement") {
			t.Fatalf("compact vertical view should stack columns vertically, found on same line: %q", line)
		}
	}

	// Explicit --compact flag activates compact even on wide terminals.
	mCompact := tui.NewModel(context.Background(), ctrl, tui.Options{Compact: true})
	_, _ = mCompact.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	if !mCompact.IsCompact() {
		t.Fatal("expected Compact: true to force compact vertical layout at width 140")
	}
	// 'v' key toggles compact mode back to wide on wide terminal.
	_, _ = mCompact.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	if mCompact.IsCompact() {
		t.Fatal("expected 'v' key to toggle compact mode off at width 140")
	}

	// Clicking a card in compact mode opens inspection modal showing logs without panicking.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 44, Height: 28})
	// In compact layout: header=3 lines (y=0..2), Design box top border y=3, header y=4, divider y=5, card #10 at y=6..7.
	_, _ = m.Update(tea.MouseMsg{X: 5, Y: 6, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	modalView := ansi.Strip(m.View())
	if !strings.Contains(modalView, "Issue #10") || !strings.Contains(modalView, "starting design for #10") {
		t.Fatalf("expected inspection modal with logs for Issue #10, got:\n%s", modalView)
	}
	// Esc closes modal.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(ansi.Strip(m.View()), "starting design for #10") {
		t.Fatal("expected Esc to close inspection modal")
	}
}

func TestTUI_IdempotentControlCommandsAndModals(t *testing.T) {
	snap := pipeline.Snapshot{
		RefreshedAt:  time.Now(),
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Tasks: []pipeline.Task{
			{IssueNumber: 21, IssueTitle: "Task 21", State: pipeline.StateReady, Stage: pipeline.StageImplement},
		},
	}
	ctrl := newSpyTUIController(snap)
	ctrl.clearPlan = pipeline.ClearPlan{
		ActiveWorkers: 1,
		Worktrees:     []pipeline.IsolatedWorktree{{Path: "/tmp/wt/issue-21", Branch: "feat/issue-21"}},
		Branches:      []string{"feat/issue-21"},
		HistoryItems:  2,
		DoneItems:     1,
	}

	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// 1. Off -> On -> On (idempotent) -> Pause -> Off via keys.
	for _, key := range []rune{'1', 'o', '2', 'p', '3', 'x'} {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}})
		runTUICmd(m, cmd)
	}
	wantStates := []pipeline.PipelineState{
		pipeline.PipelineOn,
		pipeline.PipelineOn,
		pipeline.PipelinePause,
		pipeline.PipelinePause,
		pipeline.PipelineOff,
		pipeline.PipelineOff,
	}
	if len(ctrl.setStateCalls) != len(wantStates) {
		t.Fatalf("setStateCalls = %v, want %v", ctrl.setStateCalls, wantStates)
	}
	for i := range wantStates {
		if ctrl.setStateCalls[i] != wantStates[i] {
			t.Fatalf("setStateCalls[%d] = %q, want %q", i, ctrl.setStateCalls[i], wantStates[i])
		}
	}

	// 2. Refresh via 'r'.
	_, rCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runTUICmd(m, rCmd)
	if ctrl.refreshCalls != 1 {
		t.Fatalf("expected 1 Refresh call, got %d", ctrl.refreshCalls)
	}

	// 3. Branch mismatch error opens branch confirmation modal; 'y' calls SwitchToDevAndStart.
	ctrl.setStateErr = &pipeline.BranchMismatchError{
		Check: pipeline.BranchCheck{CurrentBranch: "feat/other", DevBranch: "dev", OnDev: false, Dirty: false},
	}
	_, onCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	runTUICmd(m, onCmd)
	branchView := ansi.Strip(m.View())
	if !strings.Contains(branchView, "Switch to Dev Branch Required") || !strings.Contains(branchView, "feat/other") {
		t.Fatalf("expected branch switch modal, got:\n%s", branchView)
	}
	ctrl.setStateErr = nil
	_, confirmBranchCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	runTUICmd(m, confirmBranchCmd)
	if ctrl.switchCalls != 1 {
		t.Fatalf("expected 1 SwitchToDevAndStart call, got %d", ctrl.switchCalls)
	}
	if m.Snapshot().Pipeline != pipeline.PipelineOn {
		t.Fatalf("expected pipeline On after branch switch, got %q", m.Snapshot().Pipeline)
	}

	// Dirty branch mismatch modal refuses switch and does NOT call SwitchToDevAndStart.
	ctrl.setStateErr = &pipeline.BranchMismatchError{
		Check: pipeline.BranchCheck{CurrentBranch: "feat/dirty", DevBranch: "dev", OnDev: false, Dirty: true},
	}
	_, dirtyCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	runTUICmd(m, dirtyCmd)
	if !strings.Contains(ansi.Strip(m.View()), "uncommitted changes") {
		t.Fatalf("expected dirty working tree warning in branch modal:\n%s", ansi.Strip(m.View()))
	}
	_, dirtyEnterCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	runTUICmd(m, dirtyEnterCmd)
	if ctrl.switchCalls != 1 {
		t.Fatalf("expected dirty branch confirm not to call SwitchToDevAndStart, got %d calls", ctrl.switchCalls)
	}
	ctrl.setStateErr = nil

	// 4. Clear modal: '4' -> PlanClear -> 'n' cancels without ExecuteClear; 'c' -> 'y' calls ExecuteClear.
	_, planCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}})
	runTUICmd(m, planCmd)
	if ctrl.planCalls != 1 {
		t.Fatalf("expected 1 PlanClear call, got %d", ctrl.planCalls)
	}
	clearView := ansi.Strip(m.View())
	if !strings.Contains(clearView, "Confirm Clear All Local State") || !strings.Contains(clearView, "/tmp/wt/issue-21") {
		t.Fatalf("expected clear confirmation modal, got:\n%s", clearView)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if ctrl.clearCalls != 0 {
		t.Fatalf("expected 0 ExecuteClear calls after cancel, got %d", ctrl.clearCalls)
	}

	_, planCmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	runTUICmd(m, planCmd2)
	_, execClearCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	runTUICmd(m, execClearCmd)
	if ctrl.clearCalls != 1 {
		t.Fatalf("expected 1 ExecuteClear call, got %d", ctrl.clearCalls)
	}

	// 5. Quit ('q') calls Close() and produces tea.QuitMsg.
	_, qCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if qCmd == nil {
		t.Fatal("expected non-nil quit Cmd")
	}
	qMsg := qCmd()
	if _, isQuit := qMsg.(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg, got %T", qMsg)
	}
	if ctrl.closeCalls != 1 {
		t.Fatalf("expected 1 Close() call on quit, got %d", ctrl.closeCalls)
	}
}

func TestTUI_MouseControlsWIPBannerAndModalScroll(t *testing.T) {
	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Tasks: []pipeline.Task{
			{
				IssueNumber: 30,
				IssueTitle:  "Blocked task with preserved WIP",
				State:       pipeline.StateBlocked,
				Stage:       pipeline.StageImplement,
				BlockReason: "stage timeout",
			},
		},
	}
	ctrl := newSpyTUIController(snap)
	ctrl.wips[30] = &pipeline.WorktreeWIP{
		Path:            "/tmp/wt/issue-30-impl",
		Branch:          "feat/issue-30",
		DirtyFiles:      3,
		UnpushedCommits: 1,
	}
	for i := 1; i <= 30; i++ {
		ctrl.logs[30] = append(ctrl.logs[30], "log-line-"+strings.Repeat("x", i%5)+" "+time.Unix(int64(i), 0).UTC().Format("15:04:05"))
	}

	m := tui.NewModel(context.Background(), ctrl, tui.Options{AgentLabel: "claude / opus"})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})

	// Locate top bar button X coordinates dynamically from rendered line 0.
	topLine := ansi.Strip(strings.Split(m.View(), "\n")[0])
	clickLabel := func(label string) {
		idx := strings.Index(topLine, label)
		if idx < 0 {
			t.Fatalf("could not find %q in top bar %q", label, topLine)
		}
		_, cmd := m.Update(tea.MouseMsg{X: idx + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		runTUICmd(m, cmd)
	}

	clickLabel("ON")
	clickLabel("PAUSE")
	clickLabel("OFF")
	clickLabel("REFRESH")
	clickLabel("CLEAR")

	if len(ctrl.setStateCalls) != 3 ||
		ctrl.setStateCalls[0] != pipeline.PipelineOn ||
		ctrl.setStateCalls[1] != pipeline.PipelinePause ||
		ctrl.setStateCalls[2] != pipeline.PipelineOff {
		t.Fatalf("unexpected mouse switch calls: %v", ctrl.setStateCalls)
	}
	if ctrl.refreshCalls != 1 {
		t.Fatalf("expected 1 mouse Refresh call, got %d", ctrl.refreshCalls)
	}
	if ctrl.planCalls != 1 {
		t.Fatalf("expected 1 mouse PlanClear call, got %d", ctrl.planCalls)
	}
	// Right-click closes clear modal.
	_, _ = m.Update(tea.MouseMsg{X: 10, Y: 10, Action: tea.MouseActionPress, Button: tea.MouseButtonRight})
	if strings.Contains(ansi.Strip(m.View()), "Confirm Clear All Local State") {
		t.Fatal("expected right-click to close clear modal")
	}

	// Single-click card #30 in Implement column (col 1): panelOuterW = (120-3)/4 = 29, col 1 starts at x=30, first card y=4..9.
	_, _ = m.Update(tea.MouseMsg{X: 35, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	modalPlain := ansi.Strip(m.View())
	if !strings.Contains(modalPlain, "Issue #30") || !strings.Contains(modalPlain, "WIP preserved: /tmp/wt/issue-30-impl") {
		t.Fatalf("expected WIP preservation banner in inspection modal, got:\n%s", modalPlain)
	}
	if !strings.Contains(modalPlain, "Lines ") {
		t.Fatalf("expected scrollable log range indicator in modal footer:\n%s", modalPlain)
	}

	// Scroll up and down inside modal via keyboard & mouse wheel, then close via outside click.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	_, _ = m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	_, _ = m.Update(tea.MouseMsg{X: 0, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if strings.Contains(ansi.Strip(m.View()), "WIP preserved:") {
		t.Fatal("expected outside click to close inspection modal")
	}
}

func TestTUI_DemoControllerEndToEndLifecycleAndLiveLogs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opts := pipeline.NewDemoControllerOptions(2, true)
	ctrl := pipeline.NewController(ctx, opts)
	defer ctrl.Close()

	// Wait for initial offline scan snapshot.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(ctrl.Snapshot().Tasks) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(ctrl.Snapshot().Tasks) == 0 {
		t.Fatal("expected demo controller to populate tasks on startup")
	}

	m := tui.NewModel(ctx, ctrl, tui.Options{AgentLabel: opts.Agent.ShortLabel()})
	defer m.Close()
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	initialView := ansi.Strip(m.View())
	for _, want := range []string{"Design", "Implement", "Verify", "Done", "#9", "#10", "#19", "blocked"} {
		if !strings.Contains(initialView, want) {
			t.Errorf("expected %q in initial demo board view:\n%s", want, initialView)
		}
	}

	// Switch pipeline ON via key '1' and let demo workers produce live logs and transition tasks.
	_, onCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	runTUICmd(m, onCmd)
	if ctrl.Snapshot().Pipeline != pipeline.PipelineOn {
		t.Fatalf("expected demo controller PipelineOn, got %q", ctrl.Snapshot().Pipeline)
	}

	// Wait until at least one demo worker writes live logs (demo steps log immediately on launch).
	var loggedIssue int
	logDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(logDeadline) {
		for _, task := range ctrl.Snapshot().Tasks {
			if len(ctrl.TaskLogs(task.IssueNumber)) > 0 {
				loggedIssue = task.IssueNumber
				break
			}
		}
		if loggedIssue > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if loggedIssue == 0 {
		t.Fatal("expected demo workers to emit live task logs after switching ON")
	}

	// Pause and then Off cleanly.
	_, pauseCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	runTUICmd(m, pauseCmd)
	if ctrl.Snapshot().Pipeline != pipeline.PipelinePause {
		t.Fatalf("expected demo controller PipelinePause, got %q", ctrl.Snapshot().Pipeline)
	}

	_, offCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	runTUICmd(m, offCmd)
	if ctrl.Snapshot().Pipeline != pipeline.PipelineOff {
		t.Fatalf("expected demo controller PipelineOff, got %q", ctrl.Snapshot().Pipeline)
	}

	// Verify headless tui.Run launches and exits cleanly on 'q' (both wide and compact).
	for _, compact := range []bool{false, true} {
		runCtrl := pipeline.NewController(ctx, pipeline.NewDemoControllerOptions(2, true))
		var outBuf bytes.Buffer
		err := tui.Run(ctx, runCtrl, tui.Options{
			Compact: compact,
			ProgramOptions: []tea.ProgramOption{
				tea.WithInput(strings.NewReader("q")),
				tea.WithOutput(&outBuf),
				tea.WithoutRenderer(),
			},
		})
		_ = runCtrl.Close()
		if err != nil {
			t.Fatalf("tui.Run(compact=%v) failed: %v", compact, err)
		}
	}
}

func TestTUI_PurityZeroDirectGitOrGitHubImports(t *testing.T) {
	tuiDir := filepath.Join("..", "source", "ui", "tui")
	entries, err := os.ReadDir(tuiDir)
	if err != nil {
		t.Fatalf("failed reading %s: %v", tuiDir, err)
	}

	forbidden := []string{
		"github.com/AwayerCode/Andon/source/github",
		"github.com/AwayerCode/Andon/source/workspace",
		"os/exec",
	}

	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		path := filepath.Join(tuiDir, e.Name())
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatalf("failed parsing %s: %v", path, parseErr)
		}
		checked++
		for _, imp := range file.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if impPath == bad {
					t.Errorf("%s imports forbidden package %q; source/ui/tui must remain a pure observer of source/pipeline.Controller", path, impPath)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one .go file in source/ui/tui")
	}

	// Sanity check error sentinel usage for spy coverage.
	_ = errors.New("ok")
}

func TestTUI_DependsOnWaitPillAndDetailModal(t *testing.T) {
	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Tasks: []pipeline.Task{
			{
				IssueNumber:     11,
				IssueTitle:      "Single dependency task",
				IssueURL:        "https://github.com/org/repo/issues/11",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				DependsOn:       []int{10},
				UnsatisfiedDeps: []int{10},
				SchedulerStatus: pipeline.SchedulerWaiting,
				WaitReason:      "waiting on depends_on: #10",
				Detail:          "waiting on depends_on: #10",
			},
			{
				IssueNumber:     12,
				IssueTitle:      "Multi dependency task",
				IssueURL:        "https://github.com/org/repo/issues/12",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				DependsOn:       []int{10, 11, 15},
				UnsatisfiedDeps: []int{10, 11, 15},
				SchedulerStatus: pipeline.SchedulerWaiting,
				WaitReason:      "waiting on depends_on: #10, #11, #15",
				Detail:          "waiting on depends_on: #10, #11, #15",
			},
			{
				IssueNumber:     13,
				IssueTitle:      "WaitReason-only dep task",
				IssueURL:        "https://github.com/org/repo/issues/13",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageVerify,
				SchedulerStatus: pipeline.SchedulerWaiting,
				WaitReason:      "waiting on depends_on: #42",
				Detail:          "waiting on depends_on: #42",
			},
		},
	}

	ctrl := newSpyTUIController(snap)
	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	widePlain := ansi.Strip(m.View())
	for _, want := range []string{"wait dep #10", "wait dep #10 +2", "wait dep #42"} {
		if !strings.Contains(widePlain, want) {
			t.Fatalf("expected %q pill in wide board view:\n%s", want, widePlain)
		}
	}

	// Verify amber pill also renders in compact vertical layout.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 48, Height: 34})
	compactPlain := ansi.Strip(m.View())
	for _, want := range []string{"wait dep #10", "wait dep #10 +2", "wait dep #42"} {
		if !strings.Contains(compactPlain, want) {
			t.Fatalf("expected %q pill in compact view:\n%s", want, compactPlain)
		}
	}

	// Switch back to wide and click card #11 in Implement column (col 1) to verify detail modal shows Deps.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	_, _ = m.Update(tea.MouseMsg{X: 40, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	modalPlain := ansi.Strip(m.View())
	for _, want := range []string{"Issue #11", "Deps:   #10", "waiting on depends_on: #10"} {
		if !strings.Contains(modalPlain, want) {
			t.Fatalf("expected %q in card detail modal:\n%s", want, modalPlain)
		}
	}
}

func TestTUI_DynamicNColumnBoard_3_4_5_Columns(t *testing.T) {
	now := time.Now()
	const stageTest pipeline.StageID = "test"

	cols3 := []pipeline.ColumnSpec{
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}
	cols4 := pipeline.DefaultPipeline().Columns()
	cols5 := []pipeline.ColumnSpec{
		{ID: pipeline.StageDesign, Title: "Design"},
		{ID: pipeline.StageImplement, Title: "Implement"},
		{ID: stageTest, Title: "Test"},
		{ID: pipeline.StageVerify, Title: "Verify"},
		{ID: pipeline.StageDone, Title: "Done"},
	}

	t.Run("three_columns_design_removed_wide_compact_scroll_hitboxes", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOff,
			Columns:      cols3,
			Tasks: []pipeline.Task{
				{IssueNumber: 101, IssueTitle: "Implement core", State: pipeline.StateReady, Stage: pipeline.StageImplement},
				{IssueNumber: 102, IssueTitle: "Stage-less blocked card", State: pipeline.StateBlocked, Stage: "", BlockReason: "missing stage label"},
				{IssueNumber: 103, IssueTitle: "Verify PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, SchedulerStatus: pipeline.SchedulerWaiting, WaitReason: "CI pending"},
				{IssueNumber: 104, IssueTitle: "Done card one", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 105, IssueTitle: "Done card two", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 106, IssueTitle: "Done card three", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 107, IssueTitle: "Done card four", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 108, IssueTitle: "Done card five", State: pipeline.StateDone, Stage: pipeline.StageDone},
			},
		}
		ctrl := newSpyTUIController(snap)
		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})

		plain := ansi.Strip(m.View())
		if strings.Contains(plain, "Design") {
			t.Fatalf("3-column board must not render removed Design column:\n%s", plain)
		}
		for _, want := range []string{"Implement", "Verify", "Done", "#101", "#102", "blocked", "#103", "wait ci", "#104"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("expected %q in 3-column wide view:\n%s", want, plain)
			}
		}

		// Verify column header counts: Implement=2 (#101 + malformed #102), Verify=1 (#103), Done=5.
		var headerLine string
		for _, line := range strings.Split(plain, "\n") {
			if strings.Contains(line, "Implement") && strings.Contains(line, "Verify") && strings.Contains(line, "Done") {
				headerLine = line
				break
			}
		}
		if headerLine == "" {
			t.Fatalf("could not locate 3-column header line:\n%s", plain)
		}
		implSeg := headerLine[:strings.Index(headerLine, "Verify")]
		verifySeg := headerLine[strings.Index(headerLine, "Verify"):strings.Index(headerLine, "Done")]
		doneSeg := headerLine[strings.Index(headerLine, "Done"):]
		if !strings.Contains(implSeg, "2") || !strings.Contains(verifySeg, "1") || !strings.Contains(doneSeg, "5") {
			t.Fatalf("unexpected 3-column counts in header %q", headerLine)
		}

		// Width=120, 3 cols -> panelOuterW=(120-2)/3=39, col0 x=0..38, col1 x=40..78, col2 x=80..118.
		// Mouse wheel down on Done column (col 2, x=95) scrolls vertically and reveals later Done cards.
		if !strings.Contains(plain, "▼") {
			t.Fatalf("expected vertical scroll indicator in overflowing Done column:\n%s", plain)
		}
		for i := 0; i < 4; i++ {
			_, _ = m.Update(tea.MouseMsg{X: 95, Y: 8, Button: tea.MouseButtonWheelDown})
		}
		scrolled := ansi.Strip(m.View())
		if !strings.Contains(scrolled, "#108") || !strings.Contains(scrolled, "▲") {
			t.Fatalf("expected Done column scroll down to reveal #108 and ▲ indicator:\n%s", scrolled)
		}
		for i := 0; i < 4; i++ {
			_, _ = m.Update(tea.MouseMsg{X: 95, Y: 8, Button: tea.MouseButtonWheelUp})
		}

		// Click malformed stage-less card #102 (second card in col 0: y=10..15) -> modal shows fallback to Implement.
		_, _ = m.Update(tea.MouseMsg{X: 10, Y: 11, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		modal0 := ansi.Strip(m.View())
		if !strings.Contains(modal0, "Issue #102") || !strings.Contains(modal0, "BLOCKED implement") || !strings.Contains(modal0, "(missing; shown in Implement)") {
			t.Fatalf("expected malformed #102 modal to reference column 0 (Implement), got:\n%s", modal0)
		}
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

		// Click card in col 1 (Verify #103) and col 2 (Done #104) to verify hitboxes across all 3 columns.
		_, _ = m.Update(tea.MouseMsg{X: 50, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if !strings.Contains(ansi.Strip(m.View()), "Issue #103") {
			t.Fatalf("expected click on col 1 to open #103 modal:\n%s", ansi.Strip(m.View()))
		}
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

		_, _ = m.Update(tea.MouseMsg{X: 95, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if !strings.Contains(ansi.Strip(m.View()), "Issue #104") {
			t.Fatalf("expected click on col 2 (Done) to open #104 modal:\n%s", ansi.Strip(m.View()))
		}
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

		// Compact layout on 3 columns (< 76 cols): vertical stack, keyboard j/k scroll, no Design header.
		_, _ = m.Update(tea.WindowSizeMsg{Width: 48, Height: 18})
		if !m.IsCompact() {
			t.Fatal("expected compact mode at width 48")
		}
		compactTop := ansi.Strip(m.View())
		if strings.Contains(compactTop, "Design") {
			t.Fatalf("3-column compact view must not contain Design:\n%s", compactTop)
		}
		for i := 0; i < 12; i++ {
			_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		}
		compactScrolled := ansi.Strip(m.View())
		if !strings.Contains(compactScrolled, "#108") {
			t.Fatalf("expected compact 'j' scrolling to reach #108 in 3-column mode:\n%s", compactScrolled)
		}
	})

	t.Run("five_columns_custom_test_stage_wide_compact_scroll_hitboxes_and_resize", func(t *testing.T) {
		snap5 := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOn,
			Columns:      cols5,
			Tasks: []pipeline.Task{
				{IssueNumber: 201, IssueTitle: "Design spec", State: pipeline.StateReady, Stage: pipeline.StageDesign},
				{IssueNumber: 202, IssueTitle: "Stage-less blocked", State: pipeline.StateBlocked, Stage: "", BlockReason: "missing stage"},
				{IssueNumber: 203, IssueTitle: "Implement parser", State: pipeline.StateReady, Stage: pipeline.StageImplement},
				{IssueNumber: 204, IssueTitle: "Run integration suite", State: pipeline.StateInProgress, Stage: stageTest, SchedulerStatus: pipeline.SchedulerRunning},
				{IssueNumber: 205, IssueTitle: "Verify PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, SchedulerStatus: pipeline.SchedulerWaiting, WaitReason: "CI pending"},
				{IssueNumber: 206, IssueTitle: "Done card A", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 207, IssueTitle: "Done card B", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 208, IssueTitle: "Done card C", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 209, IssueTitle: "Done card D", State: pipeline.StateDone, Stage: pipeline.StageDone},
			},
		}
		ctrl := newSpyTUIController(snap5)
		ctrl.active = []pipeline.ActiveWorkerInfo{
			{
				IssueNumber: 204,
				IssueTitle:  "Run integration suite",
				Stage:       stageTest,
				Agent:       pipeline.AgentSpec{Name: "codex"},
				StartedAt:   now.Add(-25 * time.Second),
			},
		}
		ctrl.logs[204] = []string{"[test] running integration suite", "[test] 14/14 passed"}

		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})

		plain := ansi.Strip(m.View())
		var headerLine string
		for _, line := range strings.Split(plain, "\n") {
			if strings.Contains(line, "Design") && strings.Contains(line, "Implement") &&
				strings.Contains(line, "Test") && strings.Contains(line, "Verify") && strings.Contains(line, "Done") {
				headerLine = line
				break
			}
		}
		if headerLine == "" {
			t.Fatalf("could not locate 5-column header line:\n%s", plain)
		}
		// Verify column order and counts: Design=2, Implement=1, Test=1, Verify=1, Done=4.
		idxDesign := strings.Index(headerLine, "Design")
		idxImpl := strings.Index(headerLine, "Implement")
		idxTest := strings.Index(headerLine, "Test")
		idxVerify := strings.Index(headerLine, "Verify")
		idxDone := strings.Index(headerLine, "Done")
		if !(idxDesign < idxImpl && idxImpl < idxTest && idxTest < idxVerify && idxVerify < idxDone) {
			t.Fatalf("unexpected 5-column ordering in header %q", headerLine)
		}
		if !strings.Contains(headerLine[idxDesign:idxImpl], "2") ||
			!strings.Contains(headerLine[idxImpl:idxTest], "1") ||
			!strings.Contains(headerLine[idxTest:idxVerify], "1") ||
			!strings.Contains(headerLine[idxVerify:idxDone], "1") ||
			!strings.Contains(headerLine[idxDone:], "4") {
			t.Fatalf("unexpected 5-column counts in header %q", headerLine)
		}
		for _, want := range []string{"#201", "#202", "blocked", "#203", "#204", "25s", "#205", "wait ci", "#206"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("expected %q in 5-column wide view:\n%s", want, plain)
			}
		}

		// Width=140, 5 cols -> panelOuterW=(140-4)/5=27, stride=28.
		// Centers of columns 0..4: x = 13, 41, 69, 97, 125.
		// Verify clicking the first card in EVERY column 0..4 opens the exact matching issue modal.
		wantFirstIssues := []struct {
			colX    int
			wantSub string
		}{
			{13, "Issue #201"},
			{41, "Issue #203"},
			{69, "Issue #204"},
			{97, "Issue #205"},
			{125, "Issue #206"},
		}
		for idx, tc := range wantFirstIssues {
			_, _ = m.Update(tea.MouseMsg{X: tc.colX, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			modalView := ansi.Strip(m.View())
			if !strings.Contains(modalView, tc.wantSub) {
				t.Fatalf("col %d click (x=%d) did not open %s:\n%s", idx, tc.colX, tc.wantSub, modalView)
			}
			if idx == 2 && !strings.Contains(modalView, "LIVE test") {
				t.Fatalf("expected custom Test stage live badge in modal:\n%s", modalView)
			}
			_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		}

		// Scroll col 4 (Done, x=125) down via mouse wheel to verify 5th column scrolling.
		for i := 0; i < 4; i++ {
			_, _ = m.Update(tea.MouseMsg{X: 125, Y: 8, Button: tea.MouseButtonWheelDown})
		}
		if !strings.Contains(ansi.Strip(m.View()), "#209") {
			t.Fatalf("expected 5th column (Done) scroll to reveal #209:\n%s", ansi.Strip(m.View()))
		}

		// Compact layout on 5 columns: vertical stack renders all 5 titles including custom "Test".
		_, _ = m.Update(tea.WindowSizeMsg{Width: 48, Height: 40})
		compactPlain := ansi.Strip(m.View())
		for _, want := range []string{"Design", "Implement", "Test", "Verify", "Done", "#204", "25s", "#206"} {
			if !strings.Contains(compactPlain, want) {
				t.Fatalf("expected %q in 5-column compact view:\n%s", want, compactPlain)
			}
		}
		for _, line := range strings.Split(compactPlain, "\n") {
			if strings.Contains(line, "Implement") && strings.Contains(line, "Test") {
				t.Fatalf("5-column compact view should stack columns vertically, found on same line: %q", line)
			}
		}

		// Transition live snapshot 5 cols -> 3 cols -> 4 cols while scrolled: must resize colScroll without panic.
		_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
		ctrl.mu.Lock()
		ctrl.snap = pipeline.Snapshot{
			RefreshedAt: now.Add(time.Second),
			Columns:     cols3,
			Tasks: []pipeline.Task{
				{IssueNumber: 301, IssueTitle: "Only implement", State: pipeline.StateReady, Stage: pipeline.StageImplement},
			},
		}
		ctrl.mu.Unlock()
		_, rCmd3 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
		runTUICmd(m, rCmd3)
		view3 := ansi.Strip(m.View())
		if strings.Contains(view3, "Design") || strings.Contains(view3, "Test") || !strings.Contains(view3, "#301") {
			t.Fatalf("expected live shrink to 3 columns without Design/Test:\n%s", view3)
		}

		// Expand back to default 4 columns cleanly (including empty Columns fallback -> DefaultPipeline().Columns()).
		ctrl.mu.Lock()
		ctrl.snap = pipeline.Snapshot{
			RefreshedAt: now.Add(2 * time.Second),
			Columns:     nil, // must fall back cleanly to 4 default columns
			Tasks: []pipeline.Task{
				{IssueNumber: 401, IssueTitle: "Back to 4 cols", State: pipeline.StateReady, Stage: pipeline.StageDesign},
			},
		}
		ctrl.mu.Unlock()
		_, rCmd4 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
		runTUICmd(m, rCmd4)
		view4 := ansi.Strip(m.View())
		for _, want := range []string{"Design", "Implement", "Verify", "Done", "#401"} {
			if !strings.Contains(view4, want) {
				t.Fatalf("expected %q after expanding back to 4 columns:\n%s", want, view4)
			}
		}
		// Verify explicit 4-column snapshot also renders identically.
		ctrl.mu.Lock()
		ctrl.snap.Columns = cols4
		ctrl.mu.Unlock()
		_, rCmd4Explicit := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
		runTUICmd(m, rCmd4Explicit)
		if ansi.Strip(m.View()) != view4 {
			t.Fatalf("expected nil-Columns fallback and explicit 4-column snapshot to render identically")
		}
	})

	t.Run("zero_hardcoded_numColumns_or_fixed_4_arrays_in_tui", func(t *testing.T) {
		tuiDir := filepath.Join("..", "source", "ui", "tui")
		entries, err := os.ReadDir(tuiDir)
		if err != nil {
			t.Fatalf("read %s: %v", tuiDir, err)
		}
		fset := token.NewFileSet()
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			path := filepath.Join(tuiDir, e.Name())
			file, parseErr := parser.ParseFile(fset, path, nil, 0)
			if parseErr != nil {
				t.Fatalf("parse %s: %v", path, parseErr)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.Ident:
					if node.Name == "numColumns" {
						t.Errorf("%s still references hardcoded numColumns identifier", path)
					}
				case *ast.ArrayType:
					if lit, ok := node.Len.(*ast.BasicLit); ok && lit.Value == "4" {
						t.Errorf("%s uses fixed [4] array type at %s", path, fset.Position(node.Pos()))
					}
				}
				return true
			})
		}
		_ = fmt.Sprintf("checked %d files", len(entries))
	})
}

func TestTUI_InitialLoadingAndSyncFailedStates(t *testing.T) {
	zeroSnap := pipeline.Snapshot{
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Columns:      pipeline.DefaultPipeline().Columns(),
		Tasks:        []pipeline.Task{},
	}
	ctrl := newSpyTUIController(zeroSnap)
	ctrl.statusNote = "Syncing GitHub..."

	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	cmd := m.Init()
	defer m.Close()
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})

	// Before any snapshot completes: col 0 displays Loading...
	loadingPlain := ansi.Strip(m.View())
	if !strings.Contains(loadingPlain, "Loading...") {
		t.Fatalf("expected Loading... before first scan succeeds:\n%s", loadingPlain)
	}

	// Initial scan fails (RefreshedAt still zero, LastErr non-empty): col 0 displays Sync failed + [r] retry.
	ctrl.mu.Lock()
	ctrl.snap = zeroSnap
	ctrl.lastErr = "github scan timed out after 45s: context deadline exceeded"
	ctrl.statusNote = "Refresh failed: " + ctrl.lastErr
	subCh := ctrl.subs[0]
	ctrl.mu.Unlock()
	subCh <- zeroSnap

	// Extract waitForSnapshotCmd from Init's tea.BatchMsg (skip uiTickCmd to avoid sleeping 1s).
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) < 2 {
		t.Fatalf("expected Init to return tea.BatchMsg with subscription cmd, got %T (len=%d)", cmd, len(batch))
	}
	_, nextCmd := m.Update(batch[1]())

	failedPlain := ansi.Strip(m.View())
	if !strings.Contains(failedPlain, "Sync failed") || !strings.Contains(failedPlain, "[r] retry") {
		t.Fatalf("expected Sync failed + [r] retry when initial scan errors:\n%s", failedPlain)
	}
	if strings.Contains(failedPlain, "Loading...") {
		t.Fatalf("expected Loading... replaced by Sync failed:\n%s", failedPlain)
	}

	// Once a scan succeeds with RefreshedAt set, col 0 transitions cleanly to Empty (not Loading... or Sync failed).
	okSnap := zeroSnap
	okSnap.RefreshedAt = time.Now()
	ctrl.mu.Lock()
	ctrl.snap = okSnap
	ctrl.lastErr = ""
	ctrl.statusNote = "Pipeline OFF · press [o] to start"
	ctrl.mu.Unlock()
	subCh <- okSnap
	if nextCmd == nil {
		t.Fatal("expected snapshotMsg Update to re-arm waitForSnapshotCmd")
	}
	_, _ = m.Update(nextCmd())

	okPlain := ansi.Strip(m.View())
	if strings.Contains(okPlain, "Loading...") || strings.Contains(okPlain, "Sync failed") {
		t.Fatalf("expected neither Loading... nor Sync failed after successful scan:\n%s", okPlain)
	}
	if !strings.Contains(okPlain, "Empty") {
		t.Fatalf("expected Empty placeholder after successful empty scan:\n%s", okPlain)
	}
}
