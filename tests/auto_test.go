package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/auto"
	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestAuto_ScopeNormalizationAndConflicts(t *testing.T) {
	normCases := []struct {
		in   string
		want string
	}{
		{"./source/cli/**", "source/cli"},
		{"source/cli/*", "source/cli"},
		{"source/cli/...", "source/cli"},
		{`source\github\board.go`, "source/github/board.go"},
		{"/source/auto/", "source/auto"},
		{"*", "."},
		{"**", "."},
		{".", "."},
		{"", ""},
	}
	for _, tc := range normCases {
		if got := auto.NormalizeScopePath(tc.in); got != tc.want {
			t.Errorf("NormalizeScopePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	conflictCases := []struct {
		name string
		a, b []string
		want bool
	}{
		{"disjoint_dirs", []string{"source/cli"}, []string{"source/github"}, false},
		{"sibling_prefix_trap", []string{"source/git"}, []string{"source/github"}, false},
		{"same_file", []string{"source/cli/auto.go"}, []string{"source/cli/auto.go"}, true},
		{"ancestor_descendant", []string{"source/cli"}, []string{"source/cli/auto.go"}, true},
		{"descendant_ancestor", []string{"source/cli/auto.go"}, []string{"source/cli/**"}, true},
		{"repo_wildcard", []string{"."}, []string{"tests/auto_test.go"}, true},
		{"empty_scope_conservative", nil, []string{"source/cli"}, true},
	}
	for _, tc := range conflictCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := auto.ScopesConflict(tc.a, tc.b); got != tc.want {
				t.Fatalf("ScopesConflict(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestAuto_ScanAndPlanDispatch(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)

	validIssueBody := func(scope string) string {
		return "```yaml\nscope: [" + scope + "]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\nDetails"
	}
	prBody := func(issueNum string) string {
		return "```yaml\nissue: \"#" + issueNum + "\"\ndeviations: none\nevidence: [make test]\n```\nPR body"
	}

	issuesPayload, _ := json.Marshal([]map[string]any{
		{"number": 1, "title": "Exempt meta issue", "body": "no yaml", "url": "https://gh/i/1", "state": "OPEN", "labels": []map[string]string{{"name": "agent:meta"}}},
		{"number": 2, "title": "Blocked issue", "body": validIssueBody("source/a"), "url": "https://gh/i/2", "state": "OPEN", "labels": []map[string]string{{"name": "andon:blocked"}}},
		{"number": 3, "title": "Invalid contract", "body": "missing yaml block", "url": "https://gh/i/3", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 10, "title": "Ready to close", "body": validIssueBody("source/close"), "url": "https://gh/i/10", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 11, "title": "Ready for review", "body": validIssueBody("source/review"), "url": "https://gh/i/11", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 12, "title": "Needs fix", "body": validIssueBody("source/fix"), "url": "https://gh/i/12", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 13, "title": "Max rounds blocked", "body": validIssueBody("source/maxed"), "url": "https://gh/i/13", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 14, "title": "Wait CI", "body": validIssueBody("source/waitci"), "url": "https://gh/i/14", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 15, "title": "Draft PR", "body": validIssueBody("source/draft"), "url": "https://gh/i/15", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 20, "title": "New implement A", "body": validIssueBody("source/featA"), "url": "https://gh/i/20", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 21, "title": "Conflicts with #20", "body": validIssueBody("source/featA/sub.go"), "url": "https://gh/i/21", "state": "OPEN", "labels": []map[string]string{}},
		{"number": 22, "title": "Disjoint implement B", "body": validIssueBody("source/featB"), "url": "https://gh/i/22", "state": "OPEN", "labels": []map[string]string{}},
	})

	prsPayload, _ := json.Marshal([]map[string]any{
		{
			"number": 100, "title": "PR 100", "body": prBody("10"), "url": "https://gh/p/100", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "andon/issue-10", "headRefOid": "aaaa1111",
			"reviewDecision": "APPROVED",
			"reviews":        []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "aaaa1111"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 101, "title": "PR 101", "body": prBody("11"), "url": "https://gh/p/101", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "andon/issue-11", "headRefOid": "bbbb2222",
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 102, "title": "PR 102", "body": prBody("12"), "url": "https://gh/p/102", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "andon/issue-12", "headRefOid": "cccc3333",
			"reviews": []map[string]any{{"state": "CHANGES_REQUESTED", "body": "fix bug", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "cccc3333"}}},
		},
		{
			"number": 103, "title": "PR 103", "body": prBody("13"), "url": "https://gh/p/103", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "andon/issue-13", "headRefOid": "dddd4444",
			"reviews": []map[string]any{
				{"state": "CHANGES_REQUESTED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "dddd1111"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": "2026-01-02T00:00:00Z", "commit": map[string]string{"oid": "dddd2222"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": "2026-01-03T00:00:00Z", "commit": map[string]string{"oid": "dddd4444"}},
			},
		},
		{
			"number": 104, "title": "PR 104", "body": prBody("14"), "url": "https://gh/p/104", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "andon/issue-14", "headRefOid": "eeee5555",
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "IN_PROGRESS"}},
		},
		{
			"number": 105, "title": "PR 105", "body": prBody("15"), "url": "https://gh/p/105", "state": "OPEN",
			"isDraft": true, "baseRefName": "dev", "headRefName": "andon/issue-15", "headRefOid": "ffff6666",
		},
	})

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			return string(issuesPayload), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return string(prsPayload), "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	snap, err := auto.Scan(context.Background(), cfg, 3)
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}

	byIssue := make(map[int]auto.BoardItem, len(snap.Items))
	for _, it := range snap.Items {
		byIssue[it.IssueNumber] = it
	}

	if _, exists := byIssue[1]; exists {
		t.Fatal("exempt issue #1 should be omitted from board snapshot")
	}
	wantStages := map[int]auto.Stage{
		2:  auto.StageBlocked,
		3:  auto.StageInvalid,
		10: auto.StageClose,
		11: auto.StageReview,
		12: auto.StageFix,
		13: auto.StageBlocked,
		14: auto.StageWaitCI,
		15: auto.StageDraft,
		20: auto.StageImplement,
		21: auto.StageImplement,
		22: auto.StageImplement,
	}
	for num, want := range wantStages {
		got := byIssue[num].Stage
		if got != want {
			t.Errorf("issue #%d stage = %q, want %q (detail=%q)", num, got, want, byIssue[num].Detail)
		}
	}
	if byIssue[21].ConflictWith != 20 {
		t.Errorf("expected issue #21 to conflict with #20, got ConflictWith=%d", byIssue[21].ConflictWith)
	}

	// PlanDispatch with autoClose=false skips #10, admits #11(review), #12(fix), #20(implement), #22(implement), skips conflicting #21.
	batchNoClose := auto.PlanDispatch(snap.Items, nil, nil, 4, false)
	gotNums := make([]int, 0, len(batchNoClose))
	for _, it := range batchNoClose {
		gotNums = append(gotNums, it.IssueNumber)
	}
	wantNums := []int{11, 12, 20, 22}
	if len(gotNums) != len(wantNums) {
		t.Fatalf("PlanDispatch(autoClose=false) got %v, want %v", gotNums, wantNums)
	}
	for i := range wantNums {
		if gotNums[i] != wantNums[i] {
			t.Fatalf("PlanDispatch(autoClose=false) got %v, want %v", gotNums, wantNums)
		}
	}

	// PlanDispatch with autoClose=true prioritizes #10(close) first.
	batchWithClose := auto.PlanDispatch(snap.Items, nil, nil, 2, true)
	if len(batchWithClose) != 2 || batchWithClose[0].IssueNumber != 10 || batchWithClose[1].IssueNumber != 11 {
		t.Fatalf("PlanDispatch(autoClose=true, maxParallel=2) got %+v", batchWithClose)
	}

	// CLI `--dry-run` returns valid JSON with items and planned batch.
	var dryOut bytes.Buffer
	cmd := cli.NewAutoCommand()
	cmd.SetOut(&dryOut)
	cmd.SetArgs([]string{"--dry-run", "--agent", "claude -p", "--parallel", "2", "--close"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("andon auto --dry-run failed: %v", err)
	}
	var parsed struct {
		DryRun  bool             `json:"dryRun"`
		Items   []auto.BoardItem `json:"items"`
		Planned []auto.BoardItem `json:"planned"`
	}
	if err := json.Unmarshal(dryOut.Bytes(), &parsed); err != nil {
		t.Fatalf("failed decoding dry-run JSON: %v\n%s", err, dryOut.String())
	}
	if !parsed.DryRun || len(parsed.Items) != 11 || len(parsed.Planned) != 2 || parsed.Planned[0].IssueNumber != 10 {
		t.Fatalf("unexpected dry-run payload: %+v", parsed)
	}
}

func TestAuto_ResolveAgent(t *testing.T) {
	noEnv := func(string) string { return "" }
	noneFound := func(string) (string, error) { return "", errors.New("not found") }

	// 1. Explicit flag takes precedence and preserves quoted args.
	spec, err := auto.ResolveAgent(`my-agent --prompt "hello world"`, noEnv, noneFound)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if spec.Name != "my-agent" || len(spec.Args) != 2 || spec.Args[1] != "hello world" {
		t.Fatalf("unexpected explicit spec: %+v", spec)
	}

	// 2. ANDON_AGENT env fallback.
	spec, err = auto.ResolveAgent("", func(k string) string {
		if k == "ANDON_AGENT" {
			return "codex exec -"
		}
		return ""
	}, noneFound)
	if err != nil || spec.Name != "codex" || len(spec.Args) != 2 {
		t.Fatalf("unexpected env spec: %+v, err=%v", spec, err)
	}

	// 3. Auto-detect codex when claude is absent.
	spec, err = auto.ResolveAgent("", noEnv, func(bin string) (string, error) {
		if bin == "codex" {
			return "/usr/local/bin/codex", nil
		}
		return "", errors.New("not found")
	})
	if err != nil || spec.Name != "codex" {
		t.Fatalf("expected auto-detected codex, got %+v err=%v", spec, err)
	}

	// 4. Error when nothing is installed.
	if _, err := auto.ResolveAgent("", noEnv, noneFound); err == nil {
		t.Fatal("expected error when no agent CLI is found")
	}
}

func TestAuto_BoardModelInteractiveTransitions(t *testing.T) {
	_, cfg := setupTestRepo(t)
	snap := &auto.Snapshot{
		RepoRoot:     cfg.RepoRoot,
		TargetBranch: cfg.PR.TargetBranch,
		Items: []auto.BoardItem{
			{IssueNumber: 10, IssueTitle: "Ready PR", PRNumber: 31, Stage: auto.StageClose, Detail: "APPROVE + CI green", Scope: []string{"source/a"}},
			{IssueNumber: 12, IssueTitle: "New Task", Stage: auto.StageImplement, Detail: "ready to implement", Scope: []string{"source/b"}},
		},
	}

	dispatched := 0
	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:      cfg,
		Agent:       auto.AgentSpec{Name: "fake-agent"},
		MaxParallel: 2,
		StartAuto:   false,
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return snap, nil
		},
		ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			dispatched++
			logs.Append("running " + item.IssueTitle)
			return nil
		},
	})

	// Feed initial scan result from Init().
	initCmd := m.Init()
	if initCmd == nil {
		t.Fatal("expected non-nil Init cmd")
	}
	// Run ScanFn directly via Update.
	scanMsg := m.Init()
	_ = scanMsg
	// Simulate receiving a scan result message by invoking 'r' -> execute returned cmd -> feed to Update.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	// Trigger a clean refresh when not scanning by testing direct key transitions after initial render.
	viewBefore := m.View()
	if !strings.Contains(viewBefore, "Andon ·") || !strings.Contains(viewBefore, "ON") || !strings.Contains(viewBefore, "PAUSE") || !strings.Contains(viewBefore, "OFF") {
		t.Fatalf("unexpected initial board view:\n%s", viewBefore)
	}
	for _, colTitle := range []string{"Todo", "In progress", "In review", "Done"} {
		if !strings.Contains(viewBefore, colTitle) {
			t.Fatalf("expected 4-column Kanban header %q in view:\n%s", colTitle, viewBefore)
		}
	}

	// Switch line ON ('1') -> PAUSE ('2') -> OFF ('3').
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if !strings.Contains(m.View(), "Line ON") {
		t.Fatalf("expected Line ON after pressing '1':\n%s", m.View())
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if !strings.Contains(m.View(), "Line PAUSED") {
		t.Fatalf("expected Line PAUSED after pressing '2':\n%s", m.View())
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	if !strings.Contains(m.View(), "Line OFF") {
		t.Fatalf("expected Line OFF after pressing '3':\n%s", m.View())
	}

	// Quit with 'q'.
	_, quitCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if quitCmd == nil {
		t.Fatal("expected tea.Quit command on 'q'")
	}
	_ = dispatched
}

func TestAuto_DemoBoardOptionsOffline(t *testing.T) {
	opts := auto.NewDemoBoardOptions(2, false)
	if opts.StartAuto {
		t.Fatal("demo board must start with AUTO: OFF for safe inspection")
	}
	snap, err := opts.ScanFn(context.Background(), opts.Config, opts.MaxRounds)
	if err != nil {
		t.Fatalf("demo ScanFn failed: %v", err)
	}
	if len(snap.Items) < 6 {
		t.Fatalf("expected rich demo dataset, got %d items", len(snap.Items))
	}
	// Verify simulated state progression for an implement item.
	var implItem auto.BoardItem
	for _, it := range snap.Items {
		if it.IssueNumber == 14 {
			implItem = it
			break
		}
	}
	if implItem.Stage != auto.StageImplement {
		t.Fatalf("expected demo #14 to start in StageImplement, got %q", implItem.Stage)
	}
	logs := &auto.LogBuffer{}
	if err := opts.ExecFn(context.Background(), opts.Config, opts.Agent, implItem, false, logs); err != nil {
		t.Fatalf("demo ExecFn failed: %v", err)
	}
	if len(logs.Lines()) == 0 {
		t.Fatal("expected demo worker to stream log lines")
	}
	snapAfter, err := opts.ScanFn(context.Background(), opts.Config, opts.MaxRounds)
	if err != nil {
		t.Fatalf("second demo ScanFn failed: %v", err)
	}
	for _, it := range snapAfter.Items {
		if it.IssueNumber == 14 && it.Stage != auto.StageReview {
			t.Fatalf("expected demo #14 to advance to StageReview after implement, got %q", it.Stage)
		}
	}
}

func TestAuto_CoordinatorPromptPreservesRoleAndManageSkill(t *testing.T) {
	_, cfg := setupTestRepo(t)
	item := auto.BoardItem{
		IssueNumber: 42,
		IssueTitle:  "Test coordinator dispatch",
		IssueURL:    "https://github.com/o/r/issues/42",
		Scope:       []string{"source/auto"},
		Stage:       auto.StageImplement,
		Detail:      "ready to implement",
	}

	promptManualClose, err := auto.BuildCoordinatorPrompt(cfg, item, false)
	if err != nil {
		t.Fatalf("BuildCoordinatorPrompt(false) failed: %v", err)
	}
	if !strings.HasPrefix(promptManualClose, "# Coordinate Issue #42\n") {
		t.Fatalf("expected coordinator header, got:\n%s", promptManualClose)
	}
	if !strings.Contains(promptManualClose, "# Role manage") {
		t.Fatalf("expected andon-manage skill inlined in coordinator prompt")
	}
	if !strings.Contains(promptManualClose, "leave final merge/closeout") {
		t.Fatalf("expected manual close stop instruction when autoClose=false")
	}

	promptAutoClose, err := auto.BuildCoordinatorPrompt(cfg, item, true)
	if err != nil {
		t.Fatalf("BuildCoordinatorPrompt(true) failed: %v", err)
	}
	if !strings.Contains(promptAutoClose, "run `andon pr close` to merge and close out") {
		t.Fatalf("expected auto close instruction when autoClose=true")
	}

	// Verify hook role detection classifies the coordinator prompt as RoleCoordinator (not worker).
	transcriptPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	line, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    "<USER_REQUEST>\n" + promptManualClose + "\n</USER_REQUEST>",
	})
	if err := os.WriteFile(transcriptPath, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if role := hook.DetectRole(hook.Payload{Cwd: cfg.RepoRoot, TranscriptPath: transcriptPath}); role != hook.RoleCoordinator {
		t.Fatalf("expected RoleCoordinator for BuildCoordinatorPrompt, got %q", role)
	}
}

func TestAuto_BoardLineSwitchAndSingleClickModal(t *testing.T) {
	opts := auto.NewDemoBoardOptions(2, false)
	m := auto.NewBoardModel(context.Background(), opts)

	// Narrow 88-column split terminal pane: verify exact 30 lines (zero wrapping).
	_, _ = m.Update(tea.WindowSizeMsg{Width: 88, Height: 30})
	batch := m.Init()()
	if bm, ok := batch.(tea.BatchMsg); ok {
		_, _ = m.Update(bm[0]())
	}

	rendered := m.View()
	lines := strings.Split(rendered, "\n")
	if len(lines) != 30 {
		t.Fatalf("expected exact 30 rendered lines for height=30, got %d:\n%s", len(lines), rendered)
	}
	if !strings.Contains(lines[0], "ON") || !strings.Contains(lines[0], "PAUSE") || !strings.Contains(lines[0], "OFF") {
		t.Fatalf("expected ON/PAUSE/OFF switch on exact line y=0, got: %q", lines[0])
	}
	if !strings.Contains(rendered, "Add interactive") || !strings.Contains(rendered, "TUI live board") || !strings.Contains(rendered, "command") {
		t.Fatalf("expected wrapped multi-line card title to be readable on 88-col board:\n%s", rendered)
	}

	// Top bar prefix: " Andon · demo-repo (dev)  " = width 27.
	// Segments: " ON " (27..30), gap (31), " PAUSE " (32..38), gap (39), " OFF " (40..44).
	// 1. Click ON -> dispatches 2 tasks (2/2).
	_, _ = m.Update(tea.MouseMsg{X: 28, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Line ON") || !strings.Contains(m.View(), "2/2") {
		t.Fatalf("expected clicking ON to dispatch 2 tasks:\n%s", m.View())
	}

	// 2. Click PAUSE -> keeps active 2/2 draining without killing them.
	_, _ = m.Update(tea.MouseMsg{X: 35, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Line PAUSED") || !strings.Contains(m.View(), "2/2") {
		t.Fatalf("expected clicking PAUSE to keep 2 active tasks draining:\n%s", m.View())
	}

	// 3. Click OFF -> immediately cancels all active tasks (0/2).
	_, _ = m.Update(tea.MouseMsg{X: 42, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Line OFF") || !strings.Contains(m.View(), "0/2") {
		t.Fatalf("expected clicking OFF to stop all active tasks (0/2):\n%s", m.View())
	}

	// 4. Single-click card #14 in Todo (col 0, x=6, y=5) -> immediately opens centered floating modal.
	_, _ = m.Update(tea.MouseMsg{X: 6, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	modalView := m.View()
	if !strings.Contains(modalView, "Issue #14") || !strings.Contains(modalView, "Click outside / [×] / Esc to close") || !strings.Contains(modalView, "Done") {
		t.Fatalf("expected single-click on card to open floating modal over board:\n%s", modalView)
	}

	// Click inside modal body (center x=44, y=15) -> stays open.
	_, _ = m.Update(tea.MouseMsg{X: 44, Y: 15, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Click outside / [×] / Esc to close") {
		t.Fatalf("expected clicking inside modal body to keep modal open")
	}

	// Click outside modal (top-left x=2, y=2) -> closes modal cleanly.
	_, _ = m.Update(tea.MouseMsg{X: 2, Y: 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if strings.Contains(m.View(), "Click outside / [×] / Esc to close") {
		t.Fatalf("expected clicking outside modal to close it:\n%s", m.View())
	}
}
