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
	"github.com/charmbracelet/lipgloss"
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
	unblockErr  error

	setStateCalls []pipeline.PipelineState
	switchCalls   int
	refreshCalls  int
	planCalls     int
	clearCalls    int
	unblockCalls  []int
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

func (s *spyTUIController) UnblockIssue(_ context.Context, issueNum int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unblockCalls = append(s.unblockCalls, issueNum)
	if s.unblockErr != nil {
		return s.unblockErr
	}
	for i := range s.snap.Tasks {
		if s.snap.Tasks[i].IssueNumber == issueNum {
			s.snap.Tasks[i].StageState = pipeline.StagePending
			s.snap.Tasks[i].BlockReason = ""
			s.snap.Tasks[i].PendingAction = ""
		}
	}
	s.statusNote = fmt.Sprintf("Recovered Issue #%d", issueNum)
	return nil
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
				IssueTitle:  "Malformed stage-less errored issue",
				State:       pipeline.StateReady,
				Stage:       "", // missing stage::* label -> must fall back to Design via BoardColumn()
				StageState:  pipeline.StageError,
				BlockReason: "missing required stage::* label",
			},
			{
				IssueNumber: 3,
				IssueTitle:  "Implement controller state machine",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageImplement,
				StageState:  pipeline.StageRunning,
			},
			{
				IssueNumber:  4,
				IssueTitle:   "Conflicting implement issue",
				State:        pipeline.StateReady,
				Stage:        pipeline.StageImplement,
				StageState:   pipeline.StageWaiting,
				ConflictWith: 3,
				WaitReason:   "scope conflict with #3 (running)",
			},
			{
				IssueNumber: 5,
				IssueTitle:  "Verify PR awaiting CI",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageVerify,
				PRNumber:    50,
				StageState:  pipeline.StageWaiting,
				WaitReason:  "CI pending",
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

	// Verify 4-state Stage capsules rendered: Pending (#1), Error (#2), running duration (#3), wait #3 (#4), wait ci (#5), Done (#6).
	for _, want := range []string{"#1", "Pending", "#2", "Error", "#3", "42s", "#4", "wait #3", "#5", "wait ci", "#6", "Done"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in rendered board view:\n%s", want, plain)
		}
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
				IssueTitle:  "Errored task with preserved WIP",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageImplement,
				StageState:  pipeline.StageError,
				BlockReason: "stage timeout",
			},
		},
	}
	ctrl := newSpyTUIController(snap)
	ctrl.wips[30] = &pipeline.WorktreeWIP{
		Path:            "/tmp/wt/issue-30",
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
	if !strings.Contains(modalPlain, "Issue #30") || !strings.Contains(modalPlain, "WIP preserved: /tmp/wt/issue-30") {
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
	for _, want := range []string{"Design", "Implement", "Verify", "Done", "#9", "#10", "#19", "Error"} {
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

	// Verify headless tui.Run launches and exits cleanly on 'q'.
	runCtrl := pipeline.NewController(ctx, pipeline.NewDemoControllerOptions(2, true))
	var outBuf bytes.Buffer
	err := tui.Run(ctx, runCtrl, tui.Options{
		ProgramOptions: []tea.ProgramOption{
			tea.WithInput(strings.NewReader("q")),
			tea.WithOutput(&outBuf),
			tea.WithoutRenderer(),
		},
	})
	_ = runCtrl.Close()
	if err != nil {
		t.Fatalf("tui.Run failed: %v", err)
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
				StageState:      pipeline.StageWaiting,
				DependsOn:       []int{10},
				UnsatisfiedDeps: []int{10},
				WaitReason:      "waiting on depends_on: #10",
				Detail:          "waiting on depends_on: #10",
			},
			{
				IssueNumber:     12,
				IssueTitle:      "Multi dependency task",
				IssueURL:        "https://github.com/org/repo/issues/12",
				State:           pipeline.StateReady,
				Stage:           pipeline.StageImplement,
				StageState:      pipeline.StageWaiting,
				DependsOn:       []int{10, 11, 15},
				UnsatisfiedDeps: []int{10, 11, 15},
				WaitReason:      "waiting on depends_on: #10, #11, #15",
				Detail:          "waiting on depends_on: #10, #11, #15",
			},
			{
				IssueNumber: 13,
				IssueTitle:  "WaitReason-only dep task",
				IssueURL:    "https://github.com/org/repo/issues/13",
				State:       pipeline.StateReady,
				Stage:       pipeline.StageVerify,
				StageState:  pipeline.StageWaiting,
				WaitReason:  "waiting on depends_on: #42",
				Detail:      "waiting on depends_on: #42",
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

	// Click card #11 in Implement column (col 1) to verify detail modal shows Deps.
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

	t.Run("three_columns_design_removed_scroll_hitboxes", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOff,
			Columns:      cols3,
			Tasks: []pipeline.Task{
				{IssueNumber: 101, IssueTitle: "Implement core", State: pipeline.StateReady, Stage: pipeline.StageImplement, StageState: pipeline.StagePending},
				{IssueNumber: 102, IssueTitle: "Stage-less errored card", State: pipeline.StateReady, Stage: "", StageState: pipeline.StageError, BlockReason: "missing stage label"},
				{IssueNumber: 103, IssueTitle: "Verify PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, StageState: pipeline.StageWaiting, WaitReason: "CI pending"},
				{IssueNumber: 104, IssueTitle: "Done card one", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 105, IssueTitle: "Done card two", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 106, IssueTitle: "Done card three", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 107, IssueTitle: "Done card four", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 108, IssueTitle: "Done card five", State: pipeline.StateDone, Stage: pipeline.StageDone},
			},
		}
		ctrl := newSpyTUIController(snap)
		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		// Height=18 -> panelInnerH=14, avail=12, 4 compact cards (3 lines each) fit; 5 Done cards overflow.
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 18})

		plain := ansi.Strip(m.View())
		if strings.Contains(plain, "Design") {
			t.Fatalf("3-column board must not render removed Design column:\n%s", plain)
		}
		for _, want := range []string{"Implement", "Verify", "Done", "#101", "#102", "Error", "#103", "wait ci", "#104"} {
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

		// Click malformed stage-less card #102 (second compact card in col 0: y=7..9) -> modal shows fallback to Implement.
		_, _ = m.Update(tea.MouseMsg{X: 10, Y: 8, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		modal0 := ansi.Strip(m.View())
		if !strings.Contains(modal0, "Issue #102") || !strings.Contains(modal0, "ERROR implement") || !strings.Contains(modal0, "(missing; shown in Implement)") {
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
	})

	t.Run("five_columns_custom_test_stage_scroll_hitboxes_and_resize", func(t *testing.T) {
		snap5 := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOn,
			Columns:      cols5,
			Tasks: []pipeline.Task{
				{IssueNumber: 201, IssueTitle: "Design spec", State: pipeline.StateReady, Stage: pipeline.StageDesign, StageState: pipeline.StagePending},
				{IssueNumber: 202, IssueTitle: "Stage-less errored", State: pipeline.StateReady, Stage: "", StageState: pipeline.StageError, BlockReason: "missing stage"},
				{IssueNumber: 203, IssueTitle: "Implement parser", State: pipeline.StateReady, Stage: pipeline.StageImplement, StageState: pipeline.StagePending},
				{IssueNumber: 204, IssueTitle: "Run integration suite", State: pipeline.StateInProgress, Stage: stageTest, StageState: pipeline.StageRunning},
				{IssueNumber: 205, IssueTitle: "Verify PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, StageState: pipeline.StageWaiting, WaitReason: "CI pending"},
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
		for _, want := range []string{"#201", "#202", "Error", "#203", "#204", "25s", "#205", "wait ci", "#206"} {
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

		// Transition live snapshot 5 cols -> 3 cols -> 4 cols while scrolled: must resize colScroll without panic.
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

func TestTUI_MouseMotionAndReleaseShortCircuit(t *testing.T) {
	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOff,
		Tasks: []pipeline.Task{
			{IssueNumber: 1, IssueTitle: "First task", State: pipeline.StateReady, Stage: pipeline.StageDesign},
			{IssueNumber: 2, IssueTitle: "Second task", State: pipeline.StateReady, Stage: pipeline.StageImplement},
		},
	}
	ctrl := newSpyTUIController(snap)
	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})

	baselineView := m.View()
	topLine := ansi.Strip(strings.Split(baselineView, "\n")[0])
	onIdx := strings.Index(topLine, "ON")
	if onIdx < 0 {
		t.Fatalf("could not locate ON button in top bar %q", topLine)
	}

	ignoredMsgs := []tea.MouseMsg{
		// Hover motion over ON button, card, and arbitrary board coordinates.
		{X: onIdx + 1, Y: 0, Action: tea.MouseActionMotion, Button: tea.MouseButtonNone},
		{X: 10, Y: 5, Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft},
		// Button release over ON button and card.
		{X: onIdx + 1, Y: 0, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft},
		{X: 10, Y: 5, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft},
		// Unhandled buttons over active hitboxes.
		{X: onIdx + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonMiddle},
		{X: 10, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonRight},
		{X: 10, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonWheelLeft},
	}

	for i, msg := range ignoredMsgs {
		_, cmd := m.Update(msg)
		if cmd != nil {
			t.Fatalf("case %d (%v): expected nil cmd for ignored mouse event, got non-nil", i, msg)
		}
		if len(ctrl.setStateCalls) != 0 || ctrl.refreshCalls != 0 || ctrl.planCalls != 0 {
			t.Fatalf("case %d (%v): ignored mouse event triggered controller side effects", i, msg)
		}
		if got := m.View(); got != baselineView {
			t.Fatalf("case %d (%v): ignored mouse event altered rendered view", i, msg)
		}
	}

	// Open modal for #1, then confirm motion/release outside modal does NOT close or mutate it.
	_, _ = m.Update(tea.MouseMsg{X: 10, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	modalView := m.View()
	if !strings.Contains(ansi.Strip(modalView), "Issue #1") {
		t.Fatalf("expected Issue #1 modal to open on left click")
	}
	for _, msg := range []tea.MouseMsg{
		{X: 0, Y: 0, Action: tea.MouseActionMotion, Button: tea.MouseButtonNone},
		{X: 0, Y: 0, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft},
		{X: 0, Y: 0, Action: tea.MouseActionRelease, Button: tea.MouseButtonRight},
	} {
		_, cmd := m.Update(msg)
		if cmd != nil {
			t.Fatalf("modal %v: expected nil cmd", msg)
		}
		if m.View() != modalView {
			t.Fatalf("modal %v: altered modal view unexpectedly", msg)
		}
	}

	// AST guard: verify handleMouse filters Action/Button before columnBuckets/clampScrolls/computeLayout.
	inputPath := filepath.Join("..", "source", "ui", "tui", "input.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, inputPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", inputPath, err)
	}
	var handleMouseDecl *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "handleMouse" {
			handleMouseDecl = fn
			break
		}
	}
	if handleMouseDecl == nil {
		t.Fatal("handleMouse not found in input.go")
	}
	firstLayoutPos := token.NoPos
	firstGuardReturnPos := token.NoPos
	ast.Inspect(handleMouseDecl.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ReturnStmt:
			if firstGuardReturnPos == token.NoPos {
				firstGuardReturnPos = node.Pos()
			}
		case *ast.SelectorExpr:
			switch node.Sel.Name {
			case "columnBuckets", "clampScrolls", "computeLayout":
				if firstLayoutPos == token.NoPos {
					firstLayoutPos = node.Pos()
				}
			}
		}
		return true
	})
	if firstGuardReturnPos == token.NoPos || firstLayoutPos == token.NoPos || firstGuardReturnPos > firstLayoutPos {
		t.Fatalf("expected early return guard in handleMouse before columnBuckets/clampScrolls/computeLayout")
	}
}

func TestTUI_AsyncStatGatedSubagentTranscriptTailAndStyleOptimization(t *testing.T) {
	// 1. Structural/AST invariants on view.go:
	//    - zero synchronous ReadSubagentTranscriptTail / SubagentTranscriptActivity calls in view.go
	//    - zero package-level lipgloss.NewStyle() calls
	//    - zero per-column/per-card lipgloss.NewStyle() calls inside renderColumn/renderCard
	//    - renderTopBarControls called at most once in renderTopBar and never in topBarLeftRendered
	viewPath := filepath.Join("..", "source", "ui", "tui", "view.go")
	fset := token.NewFileSet()
	viewFile, err := parser.ParseFile(fset, viewPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", viewPath, err)
	}
	for _, decl := range viewFile.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.VAR {
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						ast.Inspect(val, func(n ast.Node) bool {
							if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewStyle" {
								t.Errorf("package-level var in view.go still calls lipgloss.NewStyle() eagerly at %s", fset.Position(sel.Pos()))
							}
							return true
						})
					}
				}
			}
		case *ast.FuncDecl:
			topBarCtrlCalls := 0
			ast.Inspect(d.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "ReadSubagentTranscriptTail", "SubagentTranscriptActivity":
					t.Errorf("view.go function %s must not call %s synchronously", d.Name.Name, sel.Sel.Name)
				case "NewStyle":
					if d.Name.Name != "initStyles" {
						t.Errorf("view.go function %s must reuse lazily initialized styles instead of calling NewStyle()", d.Name.Name)
					}
				case "renderTopBarControls", "buildTopBarControls":
					if d.Name.Name == "topBarLeftRendered" {
						t.Errorf("topBarLeftRendered must accept precomputed controls width rather than calling %s", sel.Sel.Name)
					}
					if d.Name.Name == "renderTopBar" {
						topBarCtrlCalls++
					}
				}
				return true
			})
			if d.Name.Name == "renderTopBar" && topBarCtrlCalls > 1 {
				t.Errorf("renderTopBar calls renderTopBarControls %d times; want at most 1", topBarCtrlCalls)
			}
		}
	}

	// 2. Runtime behavior: View() performs zero disk reads; async tea.Cmd updates tail only when (modTime, size) or convID changes.
	brainRoot := t.TempDir()
	conv1 := "subconv1-aaaa-bbbb-cccc"
	logsDir1 := filepath.Join(brainRoot, conv1, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir1, 0o755); err != nil {
		t.Fatalf("mkdir logsDir1: %v", err)
	}
	transcript1 := filepath.Join(logsDir1, "transcript.jsonl")
	lineInitial := `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo initial-step"}}]}` + "\n"
	if err := os.WriteFile(transcript1, []byte(lineInitial), 0o644); err != nil {
		t.Fatalf("write transcript1: %v", err)
	}
	stat1, err := os.Stat(transcript1)
	if err != nil {
		t.Fatalf("stat transcript1: %v", err)
	}

	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks: []pipeline.Task{
			{
				IssueNumber: 42,
				IssueTitle:  "Subagent inspected task",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageImplement,
				StageState:  pipeline.StageRunning,
			},
		},
	}
	ctrl := newSpyTUIController(snap)
	ctrl.active = []pipeline.ActiveWorkerInfo{
		{
			IssueNumber: 42,
			IssueTitle:  "Subagent inspected task",
			Stage:       pipeline.StageImplement,
			Agent:       pipeline.AgentSpec{Name: "claude"},
			StartedAt:   now.Add(-10 * time.Second),
		},
	}
	ctrl.logs[42] = []string{"[worker] started implement stage"}
	ctrl.subagents[42] = []pipeline.SubagentRef{{ConversationID: conv1, Role: "Codebase Researcher"}}

	m := tui.NewModel(context.Background(), ctrl, tui.Options{SubagentBrainRoot: brainRoot})
	initCmd := m.Init()
	defer m.Close()
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})

	initBatch, ok := initCmd().(tea.BatchMsg)
	if !ok || len(initBatch) < 1 {
		t.Fatalf("expected Init to return tea.BatchMsg, got %T", initCmd)
	}

	// Open modal by clicking card #42 in Implement column (col 1: x=35, y=5).
	_, openCmd := m.Update(tea.MouseMsg{X: 35, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if openCmd == nil {
		t.Fatal("expected opening modal on active subagent task to return async tail polling cmd")
	}

	// Before async cmd delivers subagentTailMsg, View() must NOT synchronously read transcript.jsonl from disk.
	beforeAsyncPlain := ansi.Strip(m.View())
	if !strings.Contains(beforeAsyncPlain, "Issue #42") || !strings.Contains(beforeAsyncPlain, "[worker] started implement stage") {
		t.Fatalf("expected modal header and worker log before async tail:\n%s", beforeAsyncPlain)
	}
	if strings.Contains(beforeAsyncPlain, "initial-step") || strings.Contains(beforeAsyncPlain, "── subagent") {
		t.Fatalf("View() synchronously read subagent transcript before async cmd completed:\n%s", beforeAsyncPlain)
	}

	// Deliver async subagentTailMsg -> View() now displays subagent tail.
	_, _ = m.Update(openCmd())
	afterAsyncPlain := ansi.Strip(m.View())
	if !strings.Contains(afterAsyncPlain, "── subagent: Codebase Researcher (subconv1) ──") || !strings.Contains(afterAsyncPlain, "echo initial-step") {
		t.Fatalf("expected async subagent tail in modal view:\n%s", afterAsyncPlain)
	}

	// Overwrite transcript with SAME byte length and SAME modTime:
	// 1) View() must NOT pick it up.
	// 2) uiTickMsg stat-gate sees identical (modTime, size) and must NOT re-read transcript.jsonl.
	lineSameStat := `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo stealth-step"}}]}` + "\n"
	if len(lineSameStat) != len(lineInitial) {
		t.Fatalf("test setup bug: lineSameStat len %d != lineInitial len %d", len(lineSameStat), len(lineInitial))
	}
	if err := os.WriteFile(transcript1, []byte(lineSameStat), 0o644); err != nil {
		t.Fatalf("overwrite transcript1: %v", err)
	}
	if err := os.Chtimes(transcript1, stat1.ModTime(), stat1.ModTime()); err != nil {
		t.Fatalf("chtimes transcript1: %v", err)
	}
	if strings.Contains(ansi.Strip(m.View()), "stealth-step") {
		t.Fatal("View() read transcript synchronously after overwrite")
	}

	tickMsg1 := initBatch[0]()
	_, tickCmd1 := m.Update(tickMsg1)
	tickBatch1, ok := tickCmd1().(tea.BatchMsg)
	if !ok || len(tickBatch1) < 2 {
		t.Fatalf("expected uiTickMsg while modal open to batch tick + subagent tail poll, got %T", tickCmd1)
	}
	_, _ = m.Update(tickBatch1[1]())
	if strings.Contains(ansi.Strip(m.View()), "stealth-step") {
		t.Fatal("expected stat-gate to skip ReadSubagentTranscriptTail when (modTime, size) did not change")
	}

	// Now append a new line (changes both size and modTime):
	// View() must still show cached tail until the next async poll delivers the update.
	lineAppended := lineSameStat + `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo updated-step"}}]}` + "\n"
	if err := os.WriteFile(transcript1, []byte(lineAppended), 0o644); err != nil {
		t.Fatalf("append transcript1: %v", err)
	}
	if strings.Contains(ansi.Strip(m.View()), "updated-step") {
		t.Fatal("View() read updated transcript synchronously before async poll")
	}

	tickMsg2 := tickBatch1[0]()
	_, tickCmd2 := m.Update(tickMsg2)
	tickBatch2, ok := tickCmd2().(tea.BatchMsg)
	if !ok || len(tickBatch2) < 2 {
		t.Fatalf("expected second uiTickMsg batch, got %T", tickCmd2)
	}
	_, _ = m.Update(tickBatch2[1]())
	updatedPlain := ansi.Strip(m.View())
	if !strings.Contains(updatedPlain, "echo updated-step") {
		t.Fatalf("expected async poll after size/modTime change to display updated-step:\n%s", updatedPlain)
	}

	// Switch conversation ID to a second subagent -> async poll fetches new convID.
	conv2 := "subconv2-dddd-eeee-ffff"
	logsDir2 := filepath.Join(brainRoot, conv2, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir2, 0o755); err != nil {
		t.Fatalf("mkdir logsDir2: %v", err)
	}
	lineConv2 := `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo second-conv"}}]}` + "\n"
	if err := os.WriteFile(filepath.Join(logsDir2, "transcript.jsonl"), []byte(lineConv2), 0o644); err != nil {
		t.Fatalf("write transcript2: %v", err)
	}
	ctrl.mu.Lock()
	ctrl.subagents[42] = append(ctrl.subagents[42], pipeline.SubagentRef{ConversationID: conv2, Role: "Verifier"})
	ctrl.mu.Unlock()

	tickMsg3 := tickBatch2[0]()
	_, tickCmd3 := m.Update(tickMsg3)
	tickBatch3, ok := tickCmd3().(tea.BatchMsg)
	if !ok || len(tickBatch3) < 2 {
		t.Fatalf("expected third uiTickMsg batch, got %T", tickCmd3)
	}
	_, _ = m.Update(tickBatch3[1]())
	conv2Plain := ansi.Strip(m.View())
	if !strings.Contains(conv2Plain, "── subagent: Verifier (subconv2) ──") || !strings.Contains(conv2Plain, "echo second-conv") {
		t.Fatalf("expected switched subagent conv2 tail:\n%s", conv2Plain)
	}

	// Close modal via Esc and reopen: cached subagent tail must be cleared on close.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	_, reopenCmd := m.Update(tea.MouseMsg{X: 35, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if reopenCmd == nil {
		t.Fatal("expected reopen modal cmd")
	}
	reopenBeforeAsync := ansi.Strip(m.View())
	if strings.Contains(reopenBeforeAsync, "second-conv") {
		t.Fatalf("expected cached subagent tail to be cleared when modal closed:\n%s", reopenBeforeAsync)
	}
}

func BenchmarkTUI_UpdateMouseActionMotion(b *testing.B) {
	now := time.Now()
	tasks := make([]pipeline.Task, 0, 12)
	for i := 1; i <= 12; i++ {
		tasks = append(tasks, pipeline.Task{
			IssueNumber: i,
			IssueTitle:  fmt.Sprintf("Benchmark task %d", i),
			State:       pipeline.StateReady,
			Stage:       pipeline.StageImplement,
		})
	}
	ctrl := newSpyTUIController(pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks:        tasks,
	})
	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	motionMsg := tea.MouseMsg{X: 42, Y: 10, Action: tea.MouseActionMotion, Button: tea.MouseButtonNone}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = m.Update(motionMsg)
	}
}

func BenchmarkTUI_ViewWithOpenSubagentModal(b *testing.B) {
	brainRoot := b.TempDir()
	convID := "benchconv-1111-2222"
	logsDir := filepath.Join(brainRoot, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		b.Fatalf("mkdir logsDir: %v", err)
	}
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, `{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo bench-%d"}}]}`+"\n", i)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(sb.String()), 0o644); err != nil {
		b.Fatalf("write transcript: %v", err)
	}

	now := time.Now()
	ctrl := newSpyTUIController(pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/demo-repo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks: []pipeline.Task{
			{
				IssueNumber: 77,
				IssueTitle:  "Benchmark open subagent modal",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageImplement,
				StageState:  pipeline.StageRunning,
			},
		},
	})
	ctrl.active = []pipeline.ActiveWorkerInfo{
		{
			IssueNumber: 77,
			IssueTitle:  "Benchmark open subagent modal",
			Stage:       pipeline.StageImplement,
			Agent:       pipeline.AgentSpec{Name: "claude"},
			StartedAt:   now.Add(-15 * time.Second),
		},
	}
	ctrl.logs[77] = []string{"[worker] line 1", "[worker] line 2", "[worker] line 3"}
	ctrl.subagents[77] = []pipeline.SubagentRef{{ConversationID: convID, Role: "Researcher"}}

	m := tui.NewModel(context.Background(), ctrl, tui.Options{SubagentBrainRoot: brainRoot})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	_, openCmd := m.Update(tea.MouseMsg{X: 40, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if openCmd != nil {
		_, _ = m.Update(openCmd())
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}

func TestTUI_StageFourStateCapsules(t *testing.T) {
	snap := pipeline.Snapshot{
		RefreshedAt:  time.Now(),
		RepoRoot:     "/tmp/demo",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks: []pipeline.Task{
			{
				IssueNumber: 80,
				IssueTitle:  "Pending design task",
				State:       pipeline.StateReady,
				Stage:       pipeline.StageDesign,
				StageState:  pipeline.StagePending,
			},
			{
				IssueNumber: 81,
				IssueTitle:  "Execution fault task",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageImplement,
				StageState:  pipeline.StageError,
				Detail:      "exit status 1: unexpected EOF",
			},
			{
				IssueNumber: 82,
				IssueTitle:  "Waiting verify task",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageVerify,
				StageState:  pipeline.StageWaiting,
			},
			{
				IssueNumber: 83,
				IssueTitle:  "Running implement task",
				State:       pipeline.StateInProgress,
				Stage:       pipeline.StageImplement,
				StageState:  pipeline.StageRunning,
			},
		},
	}

	ctrl := newSpyTUIController(snap)
	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	view := ansi.Strip(m.View())
	for _, want := range []string{"Pending", "Error", "Waiting", "Running"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected board to render %q capsule, got:\n%s", want, view)
		}
	}

	// Clicking #81 opens modal showing ERROR implement.
	_, _ = m.Update(tea.MouseMsg{X: 40, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	modalView := ansi.Strip(m.View())
	if !strings.Contains(modalView, "ERROR implement") {
		t.Fatalf("expected modal header to show 'ERROR implement', got:\n%s", modalView)
	}
}

func TestTUI_ResponsiveWidthShrinkingAndClickHitboxes(t *testing.T) {
	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/Andon",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks: []pipeline.Task{
			{IssueNumber: 91, IssueTitle: "Design architecture", State: pipeline.StateReady, Stage: pipeline.StageDesign, StageState: pipeline.StageRunning, WorkKind: pipeline.WorkDesign},
			{IssueNumber: 95, IssueTitle: "HTTP/2 GraphQL client", State: pipeline.StateInProgress, Stage: pipeline.StageImplement, StageState: pipeline.StageError, Detail: "exit status 1"},
			{IssueNumber: 106, IssueTitle: "Structured block reason", State: pipeline.StateReady, Stage: pipeline.StageImplement, StageState: pipeline.StageWaiting, UnsatisfiedDeps: []int{108}, WaitReason: "waiting on depends_on: #108"},
			{IssueNumber: 108, IssueTitle: "Prevent false blocked flash", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, StageState: pipeline.StageWaiting, WaitReason: "CI pending"},
			{IssueNumber: 100, IssueTitle: "Worktree optimization", State: pipeline.StateDone, Stage: pipeline.StageDone},
		},
	}
	ctrl := newSpyTUIController(snap)
	ctrl.active = []pipeline.ActiveWorkerInfo{
		{IssueNumber: 91, IssueTitle: "Design architecture", Stage: pipeline.StageDesign, StartedAt: now.Add(-65 * time.Second)},
	}

	m := tui.NewModel(context.Background(), ctrl, tui.Options{})

	// Verify zero horizontal overflow across narrow split panes and wide monitors.
	for _, width := range []int{40, 48, 56, 72, 100, 160} {
		_, _ = m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		rendered := m.View()
		for lineIdx, line := range strings.Split(rendered, "\n") {
			if w := lipgloss.Width(line); w > width {
				t.Errorf("width=%d line %d exceeds terminal width (%d > %d):\n%s", width, lineIdx, w, width, ansi.Strip(rendered))
				break
			}
		}
		plain := ansi.Strip(rendered)
		for _, wantID := range []string{"#91", "#95", "#106", "#108", "#100"} {
			if !strings.Contains(plain, wantID) {
				t.Errorf("width=%d missing issue %s in rendered view:\n%s", width, wantID, plain)
			}
		}
	}

	// Ultra-narrow split pane (width=44, 4 cols -> colGap=0, panelOuterW=11, borderless 1-line cards at y=4, y=5):
	// clicking col 1 card 0 (#95) and card 1 (#106) opens exact detail modals with full titles.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 44, Height: 24})
	_, _ = m.Update(tea.MouseMsg{X: 14, Y: 4, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if modal := ansi.Strip(m.View()); !strings.Contains(modal, "Issue #95") || !strings.Contains(modal, "HTTP/2 GraphQL client") {
		t.Fatalf("width=44 click on col 1 row 0 did not open #95 modal:\n%s", modal)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	_, _ = m.Update(tea.MouseMsg{X: 14, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if modal := ansi.Strip(m.View()); !strings.Contains(modal, "Issue #106") || !strings.Contains(modal, "Structured block reason") {
		t.Fatalf("width=44 click on col 1 row 1 did not open #106 modal:\n%s", modal)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Clicking compact top-bar controls at width=44 ("ON P OFF R C") dispatches exact actions.
	top44 := ansi.Strip(strings.Split(m.View(), "\n")[0])
	clickToken := func(token string, offset int) {
		idx := strings.LastIndex(top44, token)
		if idx < 0 {
			t.Fatalf("width=44 top bar missing %q: %q", token, top44)
		}
		_, cmd := m.Update(tea.MouseMsg{X: idx + offset, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		runTUICmd(m, cmd)
	}
	clickToken("OFF", 0)
	clickToken(" R ", 1)
	if len(ctrl.setStateCalls) != 1 || ctrl.setStateCalls[0] != pipeline.PipelineOff {
		t.Fatalf("width=44 click OFF failed, setStateCalls=%v", ctrl.setStateCalls)
	}
	if ctrl.refreshCalls != 1 {
		t.Fatalf("width=44 click R failed, refreshCalls=%d", ctrl.refreshCalls)
	}
}

func TestTUI_StatusFirstCompactCardsExhaustivePills(t *testing.T) {
	now := time.Now()
	snap := pipeline.Snapshot{
		RefreshedAt:  now,
		RepoRoot:     "/tmp/Andon",
		TargetBranch: "dev",
		Pipeline:     pipeline.PipelineOn,
		Tasks: []pipeline.Task{
			{IssueNumber: 1, IssueTitle: "Queued design", State: pipeline.StateReady, Stage: pipeline.StageDesign, WorkKind: pipeline.WorkDesign},
			{IssueNumber: 2, IssueTitle: "CI failure rework", State: pipeline.StateReady, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementRework, IsRework: true, Detail: "PR #22 CI failed"},
			{IssueNumber: 3, IssueTitle: "Merge conflict rework", State: pipeline.StateReady, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementRework, IsRework: true, Detail: "PR #23 has merge conflicts"},
			{IssueNumber: 4, IssueTitle: "Review changes rework", State: pipeline.StateReady, Stage: pipeline.StageImplement, WorkKind: pipeline.WorkImplementRework, IsRework: true, Detail: "PR #24 changes requested"},
			{IssueNumber: 5, IssueTitle: "Draft PR", State: pipeline.StateInProgress, Stage: pipeline.StageVerify, PRIsDraft: true},
			{IssueNumber: 6, IssueTitle: "Done item", State: pipeline.StateDone, Stage: pipeline.StageDone},
		},
	}
	ctrl := newSpyTUIController(snap)
	m := tui.NewModel(context.Background(), ctrl, tui.Options{})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

	plain := ansi.Strip(m.View())
	for _, want := range []string{"Pending", "ci fail", "conflict", "changes", "draft", "Done"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected status pill %q in compact board view:\n%s", want, plain)
		}
	}
	// Compact cards should NOT dump truncated title fragments on the board surface (titles live in modal).
	if strings.Contains(plain, "Merge conflict rework") {
		t.Fatalf("expected compact board cards to omit verbose titles:\n%s", plain)
	}

	// Switching pipeline OFF still renders Pending for idle stage::*::pending tasks.
	ctrl.mu.Lock()
	ctrl.snap.Pipeline = pipeline.PipelineOff
	ctrl.mu.Unlock()
	_, rCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runTUICmd(m, rCmd)
	offPlain := ansi.Strip(m.View())
	if !strings.Contains(offPlain, "Pending") {
		t.Fatalf("expected 'Pending' status pill when pipeline is OFF:\n%s", offPlain)
	}
}

func findRenderedTokenCoords(view string, token string) (x1, x2, y int, ok bool) {
	lines := strings.Split(ansi.Strip(view), "\n")
	for row, line := range lines {
		byteIdx := strings.Index(line, token)
		if byteIdx < 0 {
			continue
		}
		prefixW := lipgloss.Width(line[:byteIdx])
		tokenW := lipgloss.Width(token)
		return prefixW, prefixW + tokenW - 1, row, true
	}
	return 0, 0, 0, false
}

func TestTUI_BlockedModalRetryButtonClickAndHotkey(t *testing.T) {
	now := time.Now()

	t.Run("mouse_click_and_in_flight_guard_and_success_refresh", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOff,
			Tasks: []pipeline.Task{
				{
					IssueNumber: 30,
					IssueTitle:  "Errored task for mouse retry",
					State:       pipeline.StateInProgress,
					Stage:       pipeline.StageImplement,
					StageState:  pipeline.StageError,
					BlockReason: "ambiguous design contract",
				},
			},
		}
		ctrl := newSpyTUIController(snap)
		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})

		// Click card #30 in Implement column (col 1, x=35, y=5).
		_, _ = m.Update(tea.MouseMsg{X: 35, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		modalView := m.View()
		if !strings.Contains(ansi.Strip(modalView), "[Retry / Unblock]") {
			t.Fatalf("expected [Retry / Unblock] button in blocked card modal:\n%s", ansi.Strip(modalView))
		}

		x1, x2, y, ok := findRenderedTokenCoords(modalView, "[Retry / Unblock]")
		if !ok {
			t.Fatalf("failed to locate [Retry / Unblock] in modal view")
		}

		// Click adjacent padding outside button (2 columns right of padded button, still inside modal) -> no unblock, modal stays open.
		_, adjCmd := m.Update(tea.MouseMsg{X: x2 + 3, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if adjCmd != nil {
			t.Fatalf("expected nil cmd when clicking outside button inside modal")
		}
		if len(ctrl.unblockCalls) != 0 {
			t.Fatalf("expected 0 UnblockIssue calls on non-button click, got %v", ctrl.unblockCalls)
		}
		if !strings.Contains(ansi.Strip(m.View()), "Issue #30") {
			t.Fatalf("expected modal to remain open when clicking inside modal footer hint")
		}

		// Click [Retry / Unblock] -> dispatches async UnblockIssue cmd and enters Unblocking... state.
		_, unblockCmd := m.Update(tea.MouseMsg{X: (x1 + x2) / 2, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if unblockCmd == nil {
			t.Fatal("expected non-nil async cmd when clicking [Retry / Unblock]")
		}
		inFlightView := m.View()
		inFlightPlain := ansi.Strip(inFlightView)
		if !strings.Contains(inFlightPlain, "Unblocking...") {
			t.Fatalf("expected Unblocking... button while unblock is in flight:\n%s", inFlightPlain)
		}
		if !strings.Contains(inFlightPlain, "Unblocking Issue #30...") {
			t.Fatalf("expected status bar to show Unblocking Issue #30...:\n%s", inFlightPlain)
		}

		// Duplicate click & duplicate 'u' keypress while in flight must be ignored.
		ux1, ux2, uy, ok := findRenderedTokenCoords(inFlightView, "Unblocking...")
		if !ok {
			t.Fatal("failed to locate Unblocking... button")
		}
		_, dupClickCmd := m.Update(tea.MouseMsg{X: (ux1 + ux2) / 2, Y: uy, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if dupClickCmd != nil {
			t.Fatal("expected duplicate click while Unblocking... to return nil cmd")
		}
		_, dupKeyCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
		if dupKeyCmd != nil {
			t.Fatal("expected duplicate 'u' keypress while Unblocking... to return nil cmd")
		}

		// Deliver async unblockResultMsg.
		runTUICmd(m, unblockCmd)
		if len(ctrl.unblockCalls) != 1 || ctrl.unblockCalls[0] != 30 {
			t.Fatalf("expected UnblockIssue(30) called once, got %v", ctrl.unblockCalls)
		}

		afterPlain := ansi.Strip(m.View())
		if strings.Contains(afterPlain, "[Retry / Unblock]") || strings.Contains(afterPlain, "Unblocking...") {
			t.Fatalf("expected retry button removed after task transitions to pending:\n%s", afterPlain)
		}
		if !strings.Contains(afterPlain, "Recovered Issue #30 (-> pending)") {
			t.Fatalf("expected success status note in view:\n%s", afterPlain)
		}
		if !strings.Contains(afterPlain, "in-progress · implement (Pending)") {
			t.Fatalf("expected refreshed modal state 'in-progress · implement (Pending)':\n%s", afterPlain)
		}
	})

	t.Run("hotkey_u_on_blocked_modal_and_noop_when_modal_closed", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOff,
			Tasks: []pipeline.Task{
				{
					IssueNumber: 31,
					IssueTitle:  "Errored design task",
					State:       pipeline.StateReady,
					Stage:       pipeline.StageDesign,
					StageState:  pipeline.StageError,
					BlockReason: "needs clarification",
				},
			},
		}
		ctrl := newSpyTUIController(snap)
		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})

		// Pressing 'u' with no modal open must be a no-op.
		_, noopCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
		if noopCmd != nil || len(ctrl.unblockCalls) != 0 {
			t.Fatalf("expected 'u' with no modal open to be a no-op")
		}

		// Click card #31 in Design column (col 0, x=10, y=5).
		_, _ = m.Update(tea.MouseMsg{X: 10, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if !strings.Contains(ansi.Strip(m.View()), "[Retry / Unblock]") {
			t.Fatalf("expected [Retry / Unblock] in Design blocked card modal")
		}

		_, keyCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
		if keyCmd == nil {
			t.Fatal("expected non-nil cmd when pressing 'u' in blocked card modal")
		}
		runTUICmd(m, keyCmd)
		if len(ctrl.unblockCalls) != 1 || ctrl.unblockCalls[0] != 31 {
			t.Fatalf("expected UnblockIssue(31) called once via 'u' hotkey, got %v", ctrl.unblockCalls)
		}
		if !strings.Contains(ansi.Strip(m.View()), "Recovered Issue #31 (-> pending)") {
			t.Fatalf("expected status note after hotkey unblock:\n%s", ansi.Strip(m.View()))
		}
	})

	t.Run("non_blocked_and_actively_running_cards_never_show_or_trigger_unblock", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOn,
			Tasks: []pipeline.Task{
				{IssueNumber: 41, IssueTitle: "Ready task", State: pipeline.StateReady, Stage: pipeline.StageDesign, StageState: pipeline.StagePending},
				{IssueNumber: 42, IssueTitle: "Waiting task", State: pipeline.StateInProgress, Stage: pipeline.StageImplement, StageState: pipeline.StageWaiting, Detail: "waiting on CI"},
				{IssueNumber: 43, IssueTitle: "Stale block reason on pending", State: pipeline.StateReady, Stage: pipeline.StageVerify, StageState: pipeline.StagePending, BlockReason: "stale reason"},
				{IssueNumber: 44, IssueTitle: "Done task", State: pipeline.StateDone, Stage: pipeline.StageDone},
				{IssueNumber: 45, IssueTitle: "Running task with error label", State: pipeline.StateInProgress, Stage: pipeline.StageImplement, StageState: pipeline.StageError},
			},
		}
		ctrl := newSpyTUIController(snap)
		ctrl.active = []pipeline.ActiveWorkerInfo{
			{IssueNumber: 45, IssueTitle: "Running task with blocked label", Stage: pipeline.StageImplement, StartedAt: now.Add(-5 * time.Second)},
		}

		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

		// Open each card modal via click coordinates:
		// Width=140, 4 cols -> panelOuterW=34, stride=35; col centers ~ 17, 52, 87, 122.
		// Col 0: #41 (y=5)
		// Col 1: #42 (y=5), #45 (y=8)
		// Col 2: #43 (y=5)
		// Col 3: #44 (y=5)
		clicks := []struct {
			issue int
			x, y  int
		}{
			{41, 17, 5},
			{42, 52, 5},
			{45, 52, 8},
			{43, 87, 5},
			{44, 122, 5},
		}
		for _, tc := range clicks {
			_, _ = m.Update(tea.MouseMsg{X: tc.x, Y: tc.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			plain := ansi.Strip(m.View())
			if !strings.Contains(plain, fmt.Sprintf("Issue #%d", tc.issue)) {
				t.Fatalf("click (%d,%d) did not open Issue #%d modal:\n%s", tc.x, tc.y, tc.issue, plain)
			}
			if strings.Contains(plain, "[Retry") || strings.Contains(plain, "Unblocking...") {
				t.Fatalf("non-unblockable Issue #%d modal must not render retry button:\n%s", tc.issue, plain)
			}
			_, uCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
			if uCmd != nil {
				t.Fatalf("pressing 'u' on non-unblockable Issue #%d must return nil cmd", tc.issue)
			}
			_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		}
		if len(ctrl.unblockCalls) != 0 {
			t.Fatalf("expected 0 UnblockIssue calls for non-blocked/running cards, got %v", ctrl.unblockCalls)
		}
	})

	t.Run("unblock_error_surfaces_in_localNote_and_allows_retry", func(t *testing.T) {
		snap := pipeline.Snapshot{
			RefreshedAt:  now,
			RepoRoot:     "/tmp/demo-repo",
			TargetBranch: "dev",
			Pipeline:     pipeline.PipelineOff,
			Tasks: []pipeline.Task{
				{
					IssueNumber: 50,
					IssueTitle:  "Errored task failing unblock",
					State:       pipeline.StateInProgress,
					Stage:       pipeline.StageImplement,
					StageState:  pipeline.StageError,
					BlockReason: "blocked",
				},
			},
		}
		ctrl := newSpyTUIController(snap)
		ctrl.unblockErr = errors.New("github 502 bad gateway")

		m := tui.NewModel(context.Background(), ctrl, tui.Options{})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
		_, _ = m.Update(tea.MouseMsg{X: 35, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})

		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
		runTUICmd(m, cmd)

		errPlain := ansi.Strip(m.View())
		if !strings.Contains(errPlain, "Unblock #50 failed: github 502 bad gateway") {
			t.Fatalf("expected unblock error surfaced in status bar (m.localNote):\n%s", errPlain)
		}
		if !strings.Contains(errPlain, "Issue #50") || !strings.Contains(errPlain, "[Retry / Unblock]") {
			t.Fatalf("expected modal to remain open with [Retry / Unblock] re-enabled after error:\n%s", errPlain)
		}

		// Subsequent retry succeeds once transient error clears.
		ctrl.unblockErr = nil
		_, retryCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
		runTUICmd(m, retryCmd)
		if len(ctrl.unblockCalls) != 2 {
			t.Fatalf("expected 2 UnblockIssue calls after retry, got %v", ctrl.unblockCalls)
		}
		if !strings.Contains(ansi.Strip(m.View()), "Recovered Issue #50 (-> pending)") {
			t.Fatalf("expected success note after retry:\n%s", ansi.Strip(m.View()))
		}
	})

	t.Run("narrow_width_modal_button_fit_and_synchronized_hitbox", func(t *testing.T) {
		for _, width := range []int{40, 44, 48, 56, 80} {
			snap := pipeline.Snapshot{
				RefreshedAt:  now,
				RepoRoot:     "/tmp/demo-repo",
				TargetBranch: "dev",
				Pipeline:     pipeline.PipelineOff,
				Tasks: []pipeline.Task{
					{
						IssueNumber: 60,
						IssueTitle:  "Narrow split pane errored issue",
						State:       pipeline.StateInProgress,
						Stage:       pipeline.StageImplement,
						StageState:  pipeline.StageError,
						BlockReason: "needs input",
					},
				},
			}
			ctrl := newSpyTUIController(snap)
			for i := 1; i <= 25; i++ {
				ctrl.logs[60] = append(ctrl.logs[60], fmt.Sprintf("log line %d", i))
			}

			m := tui.NewModel(context.Background(), ctrl, tui.Options{})
			_, _ = m.Update(tea.WindowSizeMsg{Width: width, Height: 24})

			// Open card #60 by clicking inside column 1 (panelOuterW = (width-colGap*3)/4).
			col1X := (width / 4) + 2
			_, _ = m.Update(tea.MouseMsg{X: col1X, Y: 4, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})

			modalView := m.View()
			for lineIdx, line := range strings.Split(modalView, "\n") {
				if w := lipgloss.Width(line); w > width {
					t.Fatalf("width=%d line %d exceeds terminal width (%d > %d):\n%s", width, lineIdx, w, width, ansi.Strip(modalView))
				}
			}

			// Locate rendered button token ([Retry] on narrow widths, [Retry / Unblock] on wider).
			btnToken := "[Retry / Unblock]"
			x1, x2, y, ok := findRenderedTokenCoords(modalView, btnToken)
			if !ok {
				btnToken = "[Retry]"
				x1, x2, y, ok = findRenderedTokenCoords(modalView, btnToken)
			}
			if !ok {
				t.Fatalf("width=%d missing retry button in modal:\n%s", width, ansi.Strip(modalView))
			}

			// Verify 1 column outside the padded button hitbox (x1-2 and x2+2) does NOT trigger UnblockIssue.
			// Note: padded button spans [x1-1 .. x2+1].
			_, leftOutCmd := m.Update(tea.MouseMsg{X: x1 - 2, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			if leftOutCmd != nil {
				t.Fatalf("width=%d click left of button hitbox unexpectedly returned cmd", width)
			}
			_, rightOutCmd := m.Update(tea.MouseMsg{X: x2 + 2, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			if rightOutCmd != nil {
				t.Fatalf("width=%d click right of button hitbox unexpectedly returned cmd", width)
			}

			// Click leftmost padded cell (x1-1) -> triggers unblock!
			_, cmd := m.Update(tea.MouseMsg{X: x1 - 1, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			if cmd == nil {
				t.Fatalf("width=%d click on button left edge (%d,%d) returned nil cmd", width, x1-1, y)
			}
			inFlightView := m.View()
			for lineIdx, line := range strings.Split(inFlightView, "\n") {
				if w := lipgloss.Width(line); w > width {
					t.Fatalf("width=%d in-flight line %d exceeds terminal width (%d > %d):\n%s", width, lineIdx, w, width, ansi.Strip(inFlightView))
				}
			}

			runTUICmd(m, cmd)
			if len(ctrl.unblockCalls) != 1 || ctrl.unblockCalls[0] != 60 {
				t.Fatalf("width=%d expected UnblockIssue(60), got %v", width, ctrl.unblockCalls)
			}
		}
	})
}
