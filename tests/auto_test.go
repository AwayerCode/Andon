package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/auto"
	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/task"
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

	// CLI `--dry-run` runs on source/pipeline.Scan + PlanDispatch and returns valid JSON with tasks and planned batch.
	pipelineIssuesPayload, _ := json.Marshal([]map[string]any{
		{"number": 1, "title": "Exempt meta issue", "body": "no yaml", "url": "https://gh/i/1", "state": "OPEN", "labels": []map[string]string{{"name": "agent:meta"}}},
		{"number": 2, "title": "Stage-less blocked issue", "body": validIssueBody("source/a"), "url": "https://gh/i/2", "state": "OPEN", "labels": []map[string]string{{"name": "state:blocked"}}},
		{"number": 9, "title": "Design draft", "body": "Needs contract", "url": "https://gh/i/9", "state": "OPEN", "labels": []map[string]string{{"name": "state:ready"}, {"name": "stage:design"}}},
		{"number": 10, "title": "Ready to close", "body": validIssueBody("source/close"), "url": "https://gh/i/10", "state": "OPEN", "labels": []map[string]string{{"name": "state:in-progress"}, {"name": "stage:verify"}}},
		{"number": 11, "title": "Ready for review", "body": validIssueBody("source/review"), "url": "https://gh/i/11", "state": "OPEN", "labels": []map[string]string{{"name": "state:in-progress"}, {"name": "stage:verify"}}},
		{"number": 20, "title": "New implement A", "body": validIssueBody("source/featA"), "url": "https://gh/i/20", "state": "OPEN", "labels": []map[string]string{{"name": "state:ready"}, {"name": "stage:implement"}}},
	})
	restorePipeline := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			return string(pipelineIssuesPayload), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return string(prsPayload), "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restorePipeline()

	var dryOut bytes.Buffer
	cmd := cli.NewAutoCommand()
	cmd.SetOut(&dryOut)
	cmd.SetArgs([]string{"--dry-run", "--agent", "claude -p", "--parallel", "2", "--close"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("andon auto --dry-run failed: %v", err)
	}
	var parsed struct {
		DryRun  bool            `json:"dryRun"`
		Tasks   []pipeline.Task `json:"tasks"`
		Planned []pipeline.Task `json:"planned"`
	}
	if err := json.Unmarshal(dryOut.Bytes(), &parsed); err != nil {
		t.Fatalf("failed decoding dry-run JSON: %v\n%s", err, dryOut.String())
	}
	if !parsed.DryRun || len(parsed.Tasks) != 5 || len(parsed.Planned) != 2 || parsed.Planned[0].IssueNumber != 10 || parsed.Planned[1].IssueNumber != 11 {
		t.Fatalf("unexpected dry-run payload: %+v", parsed)
	}
	for _, tk := range parsed.Tasks {
		if tk.IssueNumber == 2 && tk.BoardColumn() != pipeline.StageDesign {
			t.Fatalf("expected malformed stage-less blocked issue #2 to fall back to Design, got %q", tk.BoardColumn())
		}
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
	if !strings.Contains(viewBefore, filepath.Base(cfg.RepoRoot)) || !strings.Contains(viewBefore, "(dev)") || !strings.Contains(viewBefore, "ON") || !strings.Contains(viewBefore, "PAUSE") || !strings.Contains(viewBefore, "OFF") {
		t.Fatalf("unexpected initial board view:\n%s", viewBefore)
	}
	for _, colTitle := range []string{"Issue", "Implement", "Review", "Merged"} {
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
	if !strings.Contains(promptManualClose, "Leave final merge/closeout") || !strings.Contains(promptManualClose, "Execute ONLY the `implement` stage") {
		t.Fatalf("expected per-stage manual close instruction when autoClose=false, got:\n%s", promptManualClose)
	}

	promptAutoClose, err := auto.BuildCoordinatorPrompt(cfg, item, true)
	if err != nil {
		t.Fatalf("BuildCoordinatorPrompt(true) failed: %v", err)
	}
	if !strings.Contains(promptAutoClose, "executed automatically by the Andon board") {
		t.Fatalf("expected auto close board instruction when autoClose=true, got:\n%s", promptAutoClose)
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

	// Locate ON / PAUSE / OFF / CLEAR button X coordinates dynamically on line 0 (display-width safe).
	plainLine0 := stripANSIForTest(lines[0])
	if strings.Contains(plainLine0, "0/2") || strings.Contains(plainLine0, "2/2") {
		t.Fatalf("expected slot counter (0/2) to be removed from top bar, got: %q", plainLine0)
	}
	onX := lipgloss.Width(plainLine0[:strings.Index(plainLine0, " ON ")]) + 1
	pauseX := lipgloss.Width(plainLine0[:strings.Index(plainLine0, " PAUSE ")]) + 1
	offX := lipgloss.Width(plainLine0[:strings.Index(plainLine0, " OFF ")]) + 1
	clearX := lipgloss.Width(plainLine0[:strings.Index(plainLine0, " CLEAR ")]) + 1
	// 1. Click ON -> dispatches 2 tasks.
	_, _ = m.Update(tea.MouseMsg{X: onX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Line ON") {
		t.Fatalf("expected clicking ON to start Line ON:\n%s", m.View())
	}

	// 2. Click PAUSE -> keeps active tasks draining without killing them.
	_, _ = m.Update(tea.MouseMsg{X: pauseX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Line PAUSED") || !strings.Contains(m.View(), "draining 2 active task(s)") {
		t.Fatalf("expected clicking PAUSE to keep 2 active tasks draining:\n%s", m.View())
	}

	// 3. Click OFF -> immediately cancels all active tasks.
	_, _ = m.Update(tea.MouseMsg{X: offX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Line OFF") || !strings.Contains(m.View(), "stopped 2 active task(s)") {
		t.Fatalf("expected clicking OFF to stop all active tasks:\n%s", m.View())
	}

	// 3b. Click CLEAR -> opens CLEAR confirmation modal, Esc closes it.
	_, _ = m.Update(tea.MouseMsg{X: clearX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(m.View(), "Confirm Clear All Local State") {
		t.Fatalf("expected clicking CLEAR to open confirmation modal:\n%s", m.View())
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 4. Single-click card #14 in Todo (col 0, x=6, y=5) -> immediately opens centered floating modal.
	_, _ = m.Update(tea.MouseMsg{X: 6, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	modalView := m.View()
	if !strings.Contains(modalView, "Issue #14") || !strings.Contains(modalView, "Click outside / [×] / Esc to close") || !strings.Contains(modalView, "Merged") {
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

func TestAuto_ExecuteItemSubprocessCancelAndStageCloseIsolation(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	validIssueBody := "```yaml\\nscope: [source/auto]\\ninvariants: [keep]\\nnon_goals: [none]\\nacceptance: [pass]\\n```\\nDetails"
	validPRBody := func(issue string) string {
		return "```yaml\\nissue: \\\"#" + issue + "\\\"\\ndeviations: none\\nevidence:\\n  - \\\"ok\\\"\\n```"
	}

	// 1. StageClose routes all ClosePR output into LogBuffer and writes zero bytes to os.Stdout.
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view 10 "):
			return `{"number":10,"url":"https://github.com/o/r/issues/10","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view 14 "):
			return `{"number":14,"title":"Stream test","body":"` + validIssueBody + `","url":"https://github.com/o/r/issues/14","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view 15 "):
			return `{"number":15,"title":"Cancel grandchild test","body":"` + validIssueBody + `","url":"https://github.com/o/r/issues/15","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 31 "):
			return `{"number":31,"url":"https://github.com/o/r/pull/31","body":"` + validPRBody("10") + `","state":"OPEN","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"feat/10","headRefOid":"abc1234","reviewDecision":"APPROVED","reviews":[{"state":"COMMENTED","body":"## Verdict: APPROVE","commit":{"oid":"abc1234"},"submittedAt":"2026-01-01T00:00:00Z"}],"comments":[],"statusCheckRollup":[{"name":"test","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 41 "):
			return `{"number":41,"title":"Stream review","body":"` + validPRBody("14") + `","url":"https://github.com/o/r/pull/41","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-14","headRefOid":"rev1414","reviews":[],"comments":[],"statusCheckRollup":[{"name":"test","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 42 "):
			return `{"number":42,"title":"Cancel review","body":"` + validPRBody("15") + `","url":"https://github.com/o/r/pull/42","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-15","headRefOid":"rev1515","reviews":[],"comments":[],"statusCheckRollup":[{"name":"test","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr merge 31 "):
			return "", "", nil
		case strings.HasPrefix(cmdStr, "gh issue close 10 "):
			return "", "", nil
		case strings.HasPrefix(cmdStr, "git push origin --delete "):
			return "", "", nil
		case strings.HasPrefix(cmdStr, "git branch --show-current"):
			return "dev", "", nil
		case strings.HasPrefix(cmdStr, "git show-ref --verify --quiet "):
			return "", "", errors.New("not found")
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore()

	closeLogs := &auto.LogBuffer{}
	stdout, stderr, err := captureOutputs(t, func() error {
		return auto.ExecuteItem(context.Background(), cfg, auto.AgentSpec{}, auto.BoardItem{
			IssueNumber: 10,
			PRNumber:    31,
			Stage:       auto.StageClose,
		}, true, closeLogs)
	})
	if err != nil {
		t.Fatalf("ExecuteItem(StageClose) failed: %v", err)
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("expected StageClose not to leak to global stdout/stderr, got stdout=%q stderr=%q", stdout, stderr)
	}
	joinedCloseLogs := strings.Join(closeLogs.Lines(), "\n")
	if !strings.Contains(joinedCloseLogs, "Closeout complete: PR #31") {
		t.Fatalf("expected ClosePR output captured in LogBuffer, got:\n%s", joinedCloseLogs)
	}

	// 2. Real subprocess execution (StageReview direct in repoRoot) streams stdout/stderr and kills grandchild process group on cancel without hanging.
	if runtime.GOOS != "windows" {
		streamLogs := &auto.LogBuffer{}
		err := auto.ExecuteItem(context.Background(), cfg, auto.AgentSpec{
			Name: "sh",
			Args: []string{"-c", "head -n 1; echo stdout-line; echo stderr-line >&2"},
		}, auto.BoardItem{
			IssueNumber: 14,
			PRNumber:    41,
			IssueTitle:  "Stream test",
			Stage:       auto.StageReview,
		}, false, streamLogs)
		if err != nil {
			t.Fatalf("ExecuteItem stream subprocess failed: %v", err)
		}
		gotStream := strings.Join(streamLogs.Lines(), "\n")
		if !strings.Contains(gotStream, "# Task: Review PR #41 for Issue #14") || !strings.Contains(gotStream, "stdout-line") || !strings.Contains(gotStream, "stderr-line") {
			t.Fatalf("expected direct review header plus stdout and stderr lines in LogBuffer, got:\n%s", gotStream)
		}

		cancelCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		cancelLogs := &auto.LogBuffer{}
		cancelErr := auto.ExecuteItem(cancelCtx, cfg, auto.AgentSpec{
			Name: "sh",
			Args: []string{"-c", "sleep 30 & echo spawned; wait"},
		}, auto.BoardItem{
			IssueNumber: 15,
			PRNumber:    42,
			IssueTitle:  "Cancel grandchild test",
			Stage:       auto.StageReview,
		}, false, cancelLogs)
		elapsed := time.Since(start)
		if cancelErr == nil {
			t.Fatal("expected cancelled subprocess to return error")
		}
		if elapsed > 4*time.Second {
			t.Fatalf("expected process-group cancel to return quickly without grandchild pipe hang, took %v", elapsed)
		}
	}
}

func TestAuto_CircuitBreakerRecoveryFixConflictAndModalScroll(t *testing.T) {
	_, cfg := setupTestRepo(t)

	// 1. PlanDispatch prevents overlapping StageFix tasks from running concurrently.
	fixBatch := auto.PlanDispatch([]auto.BoardItem{
		{IssueNumber: 20, PRNumber: 50, Stage: auto.StageFix, Scope: []string{"source/auto"}},
		{IssueNumber: 21, PRNumber: 51, Stage: auto.StageFix, Scope: []string{"source/auto/board.go"}},
		{IssueNumber: 22, PRNumber: 52, Stage: auto.StageFix, Scope: []string{"source/hook"}},
	}, map[int]bool{}, nil, 3, false)
	if len(fixBatch) != 2 || fixBatch[0].IssueNumber != 20 || fixBatch[1].IssueNumber != 22 {
		t.Fatalf("expected disjoint StageFix batch [20, 22], got %+v", fixBatch)
	}

	// 2. No-progress circuit breaker stops infinite re-dispatch; remote state change or OFF->ON clears lock.
	currentHead := "aaa1111"
	execCount := 0
	var reviewSawStaleSubagent bool
	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:      cfg,
		Agent:       auto.AgentSpec{Name: "fake-agent"},
		MaxParallel: 1,
		MaxRounds:   2,
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return &auto.Snapshot{
				RefreshedAt: time.Now(),
				Items: []auto.BoardItem{
					{
						IssueNumber: 40,
						IssueTitle:  "No progress test",
						PRNumber:    80,
						PRHeadOID:   currentHead,
						Stage:       auto.StageFix,
						Scope:       []string{"source/auto"},
					},
				},
			}, nil
		},
		ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			execCount++
			for i := 1; i <= 40; i++ {
				logs.Append(fmt.Sprintf("log-line-%02d", i))
			}
			return nil
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	if bm, ok := m.Init()().(tea.BatchMsg); ok {
		_, _ = m.Update(bm[0]())
	}

	// Turn ON -> dispatches Issue #40 once.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if execCount != 0 && cmd == nil {
		t.Fatal("expected dispatch cmd")
	}
	// Run dispatched worker command (exits 0 without changing GitHub state).
	runCmdMessages(t, m, cmd)
	if execCount != 1 {
		t.Fatalf("expected 1 worker run, got %d", execCount)
	}
	// Because currentHead did not change, circuit breaker must prevent a 2nd infinite re-dispatch!
	if execCount > 1 {
		t.Fatalf("expected circuit breaker to halt no-progress re-dispatch, got %d runs", execCount)
	}

	// Click card #40 in In progress (col 1, x=30, y=5) and verify modal log scrolling works!
	_, _ = m.Update(tea.MouseMsg{X: 30, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	bottomView := m.View()
	if !strings.Contains(bottomView, "log-line-40") || !strings.Contains(bottomView, "Lines ") {
		t.Fatalf("expected modal to show latest log lines with scroll indicator:\n%s", bottomView)
	}
	// Scroll up with pgup/wheel to reach earlier lines (log-line-01).
	for i := 0; i < 15; i++ {
		_, _ = m.Update(tea.MouseMsg{X: 50, Y: 12, Button: tea.MouseButtonWheelUp})
	}
	topView := m.View()
	if !strings.Contains(topView, "log-line-01") {
		t.Fatalf("expected scrolling up in modal to reveal log-line-01:\n%s", topView)
	}
	// Close modal with Esc.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Simulate remote push (new HEAD) + manual refresh -> clears breaker lock and dispatches again!
	currentHead = "bbb2222"
	_, refreshCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runCmdMessages(t, m, refreshCmd)
	if reviewSawStaleSubagent {
		t.Fatalf("expected prior-stage subagent to be cleared on review stage launch")
	}
	if execCount != 2 {
		t.Fatalf("expected remote HEAD change to clear lock and dispatch once more (total 2), got %d", execCount)
	}

	// Toggle OFF -> ON resets lock and allows manual retry even without remote HEAD change.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	_, retryCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	runCmdMessages(t, m, retryCmd)
	if execCount != 3 {
		t.Fatalf("expected OFF->ON to clear failure lock and allow retry (total 3), got %d", execCount)
	}

	// 3. Multi-cycle StageFix -> StageWaitCI -> StageFix preserves fixAttempts and trips MaxRounds=2!
	ciFixHead := "ci000001"
	ciFixStage := auto.StageFix
	ciFixRuns := 0
	mCI := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:      cfg,
		Agent:       auto.AgentSpec{Name: "fake-agent"},
		MaxParallel: 1,
		MaxRounds:   2,
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return &auto.Snapshot{
				RefreshedAt: time.Now(),
				Items: []auto.BoardItem{
					{
						IssueNumber: 50,
						IssueTitle:  "CI fix loop test",
						PRNumber:    90,
						PRHeadOID:   ciFixHead,
						Stage:       ciFixStage,
						Scope:       []string{"source/github"},
					},
				},
			}, nil
		},
		ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			ciFixRuns++
			// Simulate pushing a new commit whose CI starts in StageWaitCI right after worker exits 0.
			ciFixHead = fmt.Sprintf("ci00000%d", ciFixRuns+1)
			ciFixStage = auto.StageWaitCI
			return nil
		},
	})
	if bm, ok := mCI.Init()().(tea.BatchMsg); ok {
		_, _ = mCI.Update(bm[0]())
	}

	// Turn ON -> Attempt #1 runs, pushes ci000002, transitions to StageWaitCI.
	_, ciCmd1 := mCI.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	runCmdMessages(t, mCI, ciCmd1)
	if ciFixRuns != 1 {
		t.Fatalf("expected CI fix attempt #1 to run, got %d", ciFixRuns)
	}

	// CI on ci000002 fails -> returns to StageFix -> Attempt #2 runs, pushes ci000003, transitions to StageWaitCI.
	ciFixStage = auto.StageFix
	_, ciRefresh1 := mCI.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runCmdMessages(t, mCI, ciRefresh1)
	if ciFixRuns != 2 {
		t.Fatalf("expected CI fix attempt #2 to run after first StageWaitCI, got %d", ciFixRuns)
	}

	// CI on ci000003 ALSO fails -> returns to StageFix -> fixAttempts (2) == MaxRounds (2) MUST circuit-break (no Attempt #3)!
	ciFixStage = auto.StageFix
	_, ciRefresh2 := mCI.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runCmdMessages(t, mCI, ciRefresh2)
	if ciFixRuns != 2 {
		t.Fatalf("expected MaxRounds=2 circuit breaker to block 3rd CI fix attempt across StageWaitCI cycles, got %d runs", ciFixRuns)
	}

	// Subsequent periodic refresh on the same failing commit must keep the lock intact.
	_, ciRefresh3 := mCI.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runCmdMessages(t, mCI, ciRefresh3)
	if ciFixRuns != 2 {
		t.Fatalf("expected circuit breaker lock to persist on unchanged failing HEAD, got %d runs", ciFixRuns)
	}

	// Human pushes manual commit ci000099 -> unlocks and allows fresh attempt!
	ciFixHead = "ci000099"
	_, ciRefresh4 := mCI.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runCmdMessages(t, mCI, ciRefresh4)
	if ciFixRuns != 3 {
		t.Fatalf("expected human commit push to clear max-fix-attempts lock and run once (total 3), got %d", ciFixRuns)
	}
}

func runCmdMessages(t *testing.T, m *auto.BoardModel, cmd tea.Cmd) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for steps := 0; len(queue) > 0 && steps < 20; steps++ {
		cur := queue[0]
		queue = queue[1:]
		if cur == nil {
			continue
		}
		ch := make(chan tea.Msg, 1)
		go func(c tea.Cmd) {
			ch <- c()
		}(cur)
		var msg tea.Msg
		select {
		case msg = <-ch:
		case <-time.After(50 * time.Millisecond):
			// Ignore long-lived background timers (e.g., 60s refreshTickCmd / 1s uiTickCmd).
			continue
		}
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		_, next := m.Update(msg)
		if next != nil {
			queue = append(queue, next)
		}
	}
}

func TestAuto_SemanticAgentBuilderStageRoutingAndStreamFormatter(t *testing.T) {
	// 1. Auto-detect prefers agy over claude and codex, assembling verified headless + stream-json flags.
	noEnv := func(string) string { return "" }
	allFound := func(bin string) (string, error) { return "/usr/local/bin/" + bin, nil }
	spec, err := auto.ResolveStageAgent(nil, "", auto.StageImplement, noEnv, allFound)
	if err != nil {
		t.Fatalf("ResolveStageAgent failed: %v", err)
	}
	if spec.Name != "agy" || !strings.Contains(spec.Display(), "--dangerously-skip-permissions") || !strings.Contains(spec.Display(), "--output-format stream-json") {
		t.Fatalf("expected agy-first with headless & stream-json flags, got: %s", spec.Display())
	}

	// 2. Semantic per-stage config translates {agent, model, effort} cleanly for agy / claude / codex.
	cfg := &shared.Config{
		Auto: shared.AutoConfig{
			Default: shared.AgentRoleConfig{Agent: "agy", Model: "gemini-2.5-pro", Effort: "medium"},
			Stages: shared.AutoStagesConfig{
				Implement: shared.AgentRoleConfig{Effort: "high"},
				Review:    shared.AgentRoleConfig{Agent: "codex", Model: "o3", Effort: "high"},
			},
		},
	}
	implSpec, err := auto.ResolveStageAgent(cfg, "", auto.StageImplement, noEnv, allFound)
	if err != nil || implSpec.PromptFlag != "-p" || implSpec.Display() != "agy --dangerously-skip-permissions --output-format stream-json --model gemini-2.5-pro --effort high -p <prompt>" {
		t.Fatalf("unexpected implement spec: %q flag=%q err=%v", implSpec.Display(), implSpec.PromptFlag, err)
	}
	// Rework fixes ("fix") are part of implementation and inherit stages.implement.
	fixSpec, err := auto.ResolveStageAgent(cfg, "", auto.StageFix, noEnv, allFound)
	if err != nil || fixSpec.Display() != implSpec.Display() {
		t.Fatalf("expected StageFix to match StageImplement spec %q, got %q err=%v", implSpec.Display(), fixSpec.Display(), err)
	}
	revSpec, err := auto.ResolveStageAgent(cfg, "", auto.StageReview, noEnv, allFound)
	if err != nil || revSpec.Display() != "codex exec --dangerously-bypass-approvals-and-sandbox --json --model o3 -c model_reasoning_effort=high -" {
		t.Fatalf("unexpected review spec: %q err=%v", revSpec.Display(), err)
	}
	// stages.verify takes precedence over legacy stages.review when resolving StageReview.
	cfg.Auto.Stages.Verify = shared.AgentRoleConfig{Model: "o4-mini", Effort: "low"}
	verSpec, err := auto.ResolveStageAgent(cfg, "", auto.StageReview, noEnv, allFound)
	if err != nil || verSpec.Display() != "codex exec --dangerously-bypass-approvals-and-sandbox --json --model o4-mini -c model_reasoning_effort=low -" {
		t.Fatalf("expected stages.verify precedence over stages.review, got: %q err=%v", verSpec.Display(), err)
	}
	claudeSpec, err := auto.BuildAgentSpec(shared.AgentRoleConfig{Agent: "claude", Model: "sonnet", Effort: "low"})
	if err != nil || claudeSpec.Display() != "claude -p --dangerously-skip-permissions --verbose --output-format stream-json --model sonnet --effort low" {
		t.Fatalf("unexpected claude spec: %q err=%v", claudeSpec.Display(), err)
	}

	// 3. Stream JSONL formatter extracts clean live lines for agy, claude, and codex, and suppresses noisy init dumps.
	agyInit := auto.FormatStreamLogLine(`{"event":"init","init":{"model":"gemini-4-hydrogen-medium"}}`)
	if len(agyInit) != 1 || agyInit[0] != "[session] model=gemini-4-hydrogen-medium" {
		t.Fatalf("unexpected agy init parse: %#v", agyInit)
	}
	agyDelta := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"Implementing Issue #33"}}`)
	if len(agyDelta) != 1 || agyDelta[0] != "[agent] Implementing Issue #33" {
		t.Fatalf("unexpected agy step_update parse: %#v", agyDelta)
	}
	agyDone := auto.FormatStreamLogLine(`{"event":"result","result":{"status":"SUCCESS","response":"Done"}}`)
	if len(agyDone) != 1 || agyDone[0] != "[done] SUCCESS: Done" {
		t.Fatalf("unexpected agy result parse: %#v", agyDone)
	}
	claudeToolLine := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"andon task implement 33"}},{"type":"text","text":"Starting Issue #33"}]}}`
	gotClaude := auto.FormatStreamLogLine(claudeToolLine)
	if len(gotClaude) != 2 || !strings.Contains(gotClaude[0], "[tool] Bash: andon task implement 33") || !strings.Contains(gotClaude[1], "[agent] Starting Issue #33") {
		t.Fatalf("unexpected claude/agy stream parse: %#v", gotClaude)
	}
	codexCmdLine := `{"type":"item.started","item":{"type":"command_execution","command":"go test ./tests/..."}}`
	gotCodex := auto.FormatStreamLogLine(codexCmdLine)
	if len(gotCodex) != 1 || gotCodex[0] != "[cmd] go test ./tests/..." {
		t.Fatalf("unexpected codex stream parse: %#v", gotCodex)
	}
	if noisy := auto.FormatStreamLogLine(`{"type":"system","subtype":"init","tools":["a","b"]}`); len(noisy) != 0 {
		t.Fatalf("expected system init blob to be skipped, got %#v", noisy)
	}
	if plain := auto.FormatStreamLogLine("plain non-json stderr line"); len(plain) != 1 || plain[0] != "plain non-json stderr line" {
		t.Fatalf("expected plain line passthrough, got %#v", plain)
	}
}

func stripANSIForTest(s string) string {
	return ansi.Strip(s)
}

func TestAuto_BranchGateModalAndClearActionModal(t *testing.T) {
	_, cfg := setupTestRepo(t)
	cfg.Branches = shared.BranchesConfig{Dev: "dev", Prod: "main"}
	cfg.PR.TargetBranch = "dev"

	onBranch := "main"
	isDirty := false
	switchedTo := ""
	execCleared := false
	dispatched := 0

	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:      cfg,
		Agent:       auto.AgentSpec{Name: "fake-agent"},
		MaxParallel: 2,
		AutoClose:   true,
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return &auto.Snapshot{
				Items: []auto.BoardItem{
					{IssueNumber: 50, IssueTitle: "Branch gate test", Stage: auto.StageImplement, Scope: []string{"source/a"}},
				},
			}, nil
		},
		ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			dispatched++
			return nil
		},
		CheckBranchFn: func(_ context.Context, _, devBranch string) auto.BranchCheck {
			return auto.BranchCheck{
				CurrentBranch: onBranch,
				DevBranch:     devBranch,
				OnDev:         onBranch == devBranch,
				Dirty:         isDirty,
			}
		},
		SwitchBranchFn: func(_ context.Context, _, devBranch string) error {
			switchedTo = devBranch
			onBranch = devBranch
			return nil
		},
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) auto.ClearPlan {
			return auto.ClearPlan{
				Worktrees: []auto.IsolatedWorktree{{Path: "/tmp/andon-worktrees/issue-50-impl", Branch: "feat/issue-50"}},
				Branches:  []string{"feat/issue-50"},
			}
		},
		ExecClearFn: func(_ context.Context, _ string, plan auto.ClearPlan) auto.ClearResult {
			execCleared = true
			return auto.ClearResult{RemovedWorktrees: len(plan.Worktrees), RemovedBranches: len(plan.Branches)}
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if bm, ok := m.Init()().(tea.BatchMsg); ok {
		_, _ = m.Update(bm[0]())
	}

	// 1. Pressing ON while on `main` (not `dev`) opens branch-switch modal and does NOT start dispatch.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	modalView := m.View()
	if !strings.Contains(modalView, "Switch to Dev Branch Required") || !strings.Contains(modalView, "Switch to dev & Start") {
		t.Fatalf("expected branch-switch confirmation modal, got:\n%s", modalView)
	}
	if dispatched != 0 {
		t.Fatalf("expected 0 dispatches while blocked on main, got %d", dispatched)
	}

	// Cancel keeps line OFF.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(m.View(), "Switch to Dev Branch Required") || !strings.Contains(m.View(), "stays OFF") {
		t.Fatalf("expected Esc to cancel branch modal and stay OFF:\n%s", m.View())
	}

	// 2. Dirty working tree disables switching.
	isDirty = true
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if !strings.Contains(m.View(), "uncommitted changes") || strings.Contains(m.View(), "Switch to dev & Start") {
		t.Fatalf("expected dirty-tree warning without switch button:\n%s", m.View())
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if switchedTo != "" {
		t.Fatalf("must not switch when working tree is dirty")
	}

	// 3. Clean tree: confirm switch -> switches to `dev` and starts ON!
	isDirty = false
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if switchedTo != "dev" || !strings.Contains(m.View(), "Line ON") {
		t.Fatalf("expected confirming branch modal to switch to dev and start ON, switched=%q view:\n%s", switchedTo, m.View())
	}

	// 4. Press CLEAR ('4') -> opens confirmation modal listing worktree & active task -> confirm stops & clears.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}})
	clearView := m.View()
	if !strings.Contains(clearView, "Confirm Clear All Local State") || !strings.Contains(clearView, "/tmp/andon-worktrees/issue-50-impl") {
		t.Fatalf("expected clear preview modal listing isolated worktree:\n%s", clearView)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !execCleared || !strings.Contains(m.View(), "Cleared: stopped 1 task(s), removed 1 worktree(s), deleted 1 branch(es)") {
		t.Fatalf("expected CLEAR confirmation to stop workers, remove worktrees/branches, and return to OFF:\n%s", m.View())
	}
}

func TestAuto_LiveConsoleStreamParsingSubagentAndLogCapacity(t *testing.T) {
	// 1. Agy tool_info.parameters, tool_info.output + duration_seconds, and result usage/duration formatting.
	cmdStart := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"go test ./tests/..."}}}}`)
	if len(cmdStart) != 1 || cmdStart[0] != "$ go test ./tests/..." {
		t.Fatalf("unexpected run_command start parse: %#v", cmdStart)
	}
	editStart := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"edit_file","tool_info":{"parameters":{"Path":"/repo/source/auto/stream.go"}}}}`)
	if len(editStart) != 1 || editStart[0] != "edit …/source/auto/stream.go" {
		t.Fatalf("unexpected edit_file parse: %#v", editStart)
	}
	readStart := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"parameters":{"Path":"/repo/source/auto/board.go"}}}}`)
	if len(readStart) != 1 || readStart[0] != "read …/source/auto/board.go" {
		t.Fatalf("unexpected read_file parse: %#v", readStart)
	}
	searchStart := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"grep_search","tool_info":{"parameters":{"Query":"LogBuffer"}}}}`)
	if len(searchStart) != 1 || searchStart[0] != `search "LogBuffer"` {
		t.Fatalf("unexpected grep_search parse: %#v", searchStart)
	}
	subStart := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"parameters":{"Role":"Codebase Researcher"}}}}`)
	if len(subStart) != 1 || subStart[0] != "[subagent] spawning Codebase Researcher..." {
		t.Fatalf("unexpected invoke_subagent parse: %#v", subStart)
	}

	cmdDone := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"run_command","duration_seconds":0.33,"tool_info":{"output":"line1\nline2\nline3\nline4\n"}}}`)
	if len(cmdDone) != 4 || cmdDone[0] != "| line2" || cmdDone[1] != "| line3" || cmdDone[2] != "| line4" || cmdDone[3] != "[ok] run_command (0.33s)" {
		t.Fatalf("unexpected run_command done parse: %#v", cmdDone)
	}

	resMeta := auto.FormatStreamLogLine(`{"event":"result","result":{"status":"SUCCESS","response":"All tests green","duration_seconds":6.5,"usage":{"total_tokens":15847}}}`)
	if len(resMeta) != 1 || resMeta[0] != "[done] SUCCESS (6.5s · 15.8k tok): All tests green" {
		t.Fatalf("unexpected result with meta parse: %#v", resMeta)
	}

	// Codex completed command with output & non-zero exit code.
	codexDone := auto.FormatStreamLogLine(`{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"FAIL\npanic: boom\n","exit_code":1}}`)
	if len(codexDone) != 3 || codexDone[0] != "| FAIL" || codexDone[1] != "| panic: boom" || codexDone[2] != "[error] exit code 1" {
		t.Fatalf("unexpected codex item.completed parse: %#v", codexDone)
	}

	// 2. LogBuffer ring capacity is 1000 lines.
	lb := &auto.LogBuffer{}
	for i := 1; i <= 1050; i++ {
		lb.Append(fmt.Sprintf("line-%04d", i))
	}
	gotLines := lb.Lines()
	if len(gotLines) != 1000 || gotLines[0] != "line-0051" || gotLines[999] != "line-1050" {
		t.Fatalf("expected 1000-line ring buffer [line-0051..line-1050], got len=%d first=%q last=%q", len(gotLines), gotLines[0], gotLines[len(gotLines)-1])
	}

	// 3. End-to-end ExecuteItem stream-json processing: text_delta accumulation + subagent UUID tracking + timestamps.
	_, cfg := setupTestRepo(t)
	validIssueBody := "```yaml\\nscope: [source/auto]\\ninvariants: [keep]\\nnon_goals: [none]\\nacceptance: [pass]\\n```\\nDetails"
	validPRBody := "```yaml\\nissue: \\\"#39\\\"\\ndeviations: none\\nevidence: [ok]\\n```"
	restoreStream := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmdStr, "gh issue view 39 "):
			return `{"number":39,"title":"Live console","body":"` + validIssueBody + `","url":"https://github.com/o/r/issues/39","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 139 "):
			return `{"number":139,"title":"Live console PR","body":"` + validPRBody + `","url":"https://github.com/o/r/pull/139","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-39","headRefOid":"cafe1234","reviews":[],"comments":[],"statusCheckRollup":[]}`, "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restoreStream()

	streamScript := strings.Join([]string{
		`printf '%s\n' '{"event":"init","init":{"model":"gemini-4-hydrogen-medium"}}'`,
		`printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"Hello "}}'`,
		`printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"world!"}}'`,
		`printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE"}}'`,
		`printf '%s\n' '{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"parameters":{"Role":"Impl Worker"}}}}'`,
		`printf '%s\n' '{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"output":"{\"conversationId\":\"11111111-2222-3333-4444-555555555555\"}"}}}'`,
	}, "; ")

	execLogs := &auto.LogBuffer{}
	err := auto.ExecuteItem(context.Background(), cfg, auto.AgentSpec{
		Name:       "sh",
		Args:       []string{"-c", streamScript},
		PromptFlag: "-s",
	}, auto.BoardItem{
		IssueNumber: 39,
		PRNumber:    139,
		IssueTitle:  "Live console",
		Stage:       auto.StageReview,
	}, false, execLogs)
	if err != nil {
		t.Fatalf("ExecuteItem failed: %v", err)
	}
	joinedExec := strings.Join(execLogs.Lines(), "\n")
	if !strings.Contains(joinedExec, "[agent] Hello world!") {
		t.Fatalf("expected text_delta fragments to accumulate into '[agent] Hello world!', got:\n%s", joinedExec)
	}
	if strings.Contains(joinedExec, "[agent] Hello \n") {
		t.Fatalf("expected no single-fragment agent lines, got:\n%s", joinedExec)
	}
	sub, ok := execLogs.LatestSubagent()
	if !ok || sub.ConversationID != "11111111-2222-3333-4444-555555555555" || sub.Role != "Impl Worker" {
		t.Fatalf("expected tracked subagent (11111111-..., Impl Worker), got ok=%v sub=%+v", ok, sub)
	}

	// 4. ReadSubagentTranscriptTail extracts PLANNER_RESPONSE tool calls safely.
	brainRoot := t.TempDir()
	convID := "11111111-2222-3333-4444-555555555555"
	logDir := filepath.Join(brainRoot, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}
	transcriptContent := strings.Join([]string{
		`{"type":"SYSTEM_MESSAGE","content":"ignored"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/source/auto/stream.go\""}},{"name":"run_command","args":{"CommandLine":"\"make test\""}},{"name":"edit_file","args":{"Path":"\"/repo/source/auto/board.go\""}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(transcriptContent), 0644); err != nil {
		t.Fatal(err)
	}
	tail := auto.ReadSubagentTranscriptTail(brainRoot, convID, 2)
	if len(tail) != 2 || tail[0] != "↳ $ make test" || tail[1] != "↳ edit …/source/auto/board.go" {
		t.Fatalf("unexpected subagent transcript tail: %#v", tail)
	}
	if missing := auto.ReadSubagentTranscriptTail(brainRoot, "nonexistent", 5); len(missing) != 0 {
		t.Fatalf("expected nil for missing transcript, got %#v", missing)
	}
	if traversal := auto.ReadSubagentTranscriptTail(brainRoot, "../"+convID, 5); len(traversal) != 0 {
		t.Fatalf("expected nil for path-traversal convID, got %#v", traversal)
	}
	failedSub := auto.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ERROR","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"output":"spawn failed for 11111111-2222-3333-4444-555555555555"}}}`)
	if strings.Contains(strings.Join(failedSub, "\n"), "[subagent] active") {
		t.Fatalf("expected failed invoke_subagent not to format as active, got %#v", failedSub)
	}
}

func TestAuto_MultiStageLogPersistenceAndClearReset(t *testing.T) {
	_, cfg := setupTestRepo(t)
	cfg.Branches = shared.BranchesConfig{Dev: "dev", Prod: "main"}
	cfg.PR.TargetBranch = "dev"

	currentStage := auto.StageImplement
	currentPR := 0
	currentHead := ""

	var reviewSawStaleSubagent bool
	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config: cfg,
		Agent: auto.AgentSpec{
			Name: "agy",
			Args: []string{"-y", "--model", "gemini-4-hydrogen-medium"},
		},
		CheckBranchFn: func(_ context.Context, _, dev string) auto.BranchCheck {
			return auto.BranchCheck{CurrentBranch: dev, DevBranch: dev, OnDev: true}
		},
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) auto.ClearPlan {
			return auto.ClearPlan{}
		},
		ExecClearFn: func(_ context.Context, _ string, _ auto.ClearPlan) auto.ClearResult {
			return auto.ClearResult{}
		},
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			if currentStage == "" {
				return &auto.Snapshot{RefreshedAt: time.Now()}, nil
			}
			return &auto.Snapshot{
				RefreshedAt: time.Now(),
				Items: []auto.BoardItem{
					{
						IssueNumber: 77,
						IssueTitle:  "Multi-stage console persistence",
						IssueURL:    "https://github.com/TestOwner/Repo/issues/77",
						Stage:       currentStage,
						PRNumber:    currentPR,
						PRHeadOID:   currentHead,
						Scope:       []string{"source/auto"},
					},
				},
			}, nil
		},
		ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			if item.Stage == auto.StageImplement {
				logs.AddSubagent("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "Impl Worker")
			}
			if item.Stage == auto.StageReview {
				if _, hasSub := logs.LatestSubagent(); hasSub {
					reviewSawStaleSubagent = true
				}
			}
			logs.Append(fmt.Sprintf("executed-%s-output", item.Stage))
			return nil
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	if bm, ok := m.Init()().(tea.BatchMsg); ok {
		_, _ = m.Update(bm[0]())
	}

	// Stage 1: implement
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	runCmdMessages(t, m, cmd)

	// Stage 2: review
	currentStage = auto.StageReview
	currentPR = 99
	currentHead = "abc1234"
	_, refreshCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	runCmdMessages(t, m, refreshCmd)
	if reviewSawStaleSubagent {
		t.Fatalf("expected prior-stage subagent to be cleared on review stage launch")
	}

	// Open modal for #77 (in review, col 2 -> x=68, y=5) and verify both implement & review dividers/logs are present!
	_, _ = m.Update(tea.MouseMsg{X: 68, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	modalView := stripANSIForTest(m.View())
	if !strings.Contains(modalView, "─── [implement]") || !strings.Contains(modalView, "executed-implement-output") ||
		!strings.Contains(modalView, "─── [review]") || !strings.Contains(modalView, "executed-review-output") {
		t.Fatalf("expected multi-stage logs & dividers preserved in modal, got:\n%s", modalView)
	}

	// Close modal, trigger CLEAR ('4' -> 'y'), and verify logs are wiped when reopening card #77.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}})
	_, clearCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if clearCmd != nil {
		_, _ = m.Update(clearCmd())
	}
	_, _ = m.Update(tea.MouseMsg{X: 68, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	clearedModal := stripANSIForTest(m.View())
	if strings.Contains(clearedModal, "executed-implement-output") || strings.Contains(clearedModal, "executed-review-output") {
		t.Fatalf("expected CLEAR to wipe per-issue logs, got:\n%s", clearedModal)
	}
	if !strings.Contains(clearedModal, "No console output yet") {
		t.Fatalf("expected idle metadata prompt after CLEAR, got:\n%s", clearedModal)
	}
}

func TestAuto_HeaderFooterAlignmentAndCardStatusPills(t *testing.T) {
	cfg := &shared.Config{
		RepoRoot: "/tmp/myrepo",
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	blockExec := make(chan struct{})
	defer close(blockExec)

	snap := &auto.Snapshot{
		RefreshedAt: time.Date(2026, 12, 4, 19, 33, 18, 0, time.UTC),
		Items: []auto.BoardItem{
			{IssueNumber: 10, IssueTitle: "Idle todo task", Stage: auto.StageImplement, Scope: []string{"source/a"}},
			{IssueNumber: 11, IssueTitle: "Conflicting todo task", Stage: auto.StageImplement, ConflictWith: 10, Scope: []string{"source/a"}},
			{IssueNumber: 12, IssueTitle: "Blocked todo task", Stage: auto.StageBlocked, Scope: []string{"source/b"}},
			{IssueNumber: 21, IssueTitle: "Draft PR task", Stage: auto.StageDraft, PRNumber: 101, Scope: []string{"source/c"}},
			{IssueNumber: 22, IssueTitle: "Wait CI task", Stage: auto.StageWaitCI, PRNumber: 102, Scope: []string{"source/d"}},
		},
	}

	opts := auto.BoardOptions{
		Config:      cfg,
		Agent:       auto.AgentSpec{Name: "codex"},
		MaxParallel: 2,
		Interval:    time.Hour,
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return snap, nil
		},
		ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-blockExec:
				return nil
			}
		},
		CheckBranchFn: func(_ context.Context, _, devBranch string) auto.BranchCheck {
			return auto.BranchCheck{CurrentBranch: devBranch, DevBranch: devBranch, OnDev: true}
		},
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) auto.ClearPlan {
			return auto.ClearPlan{}
		},
		ExecClearFn: func(_ context.Context, _ string, _ auto.ClearPlan) auto.ClearResult {
			return auto.ClearResult{}
		},
	}

	for _, tc := range []struct {
		name string
		w, h int
	}{
		{"narrow_88", 88, 30},
		{"wide_124", 124, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := auto.NewBoardModel(context.Background(), opts)
			_, _ = m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			batch := m.Init()()
			if bm, ok := batch.(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
				_, _ = m.Update(bm[0]())
			}

			view := m.View()
			plain := stripANSIForTest(view)
			lines := strings.Split(plain, "\n")
			if len(lines) != tc.h {
				t.Fatalf("expected %d lines, got %d:\n%s", tc.h, len(lines), plain)
			}

			panelOuterW := (tc.w - 3) / 4
			if panelOuterW < 19 {
				panelOuterW = 19
			}
			boardOuterW := 4*panelOuterW + 3

			// Verify top bar keeps controls next to title and leaves top-right clear of host terminal overlays.
			line0 := lines[0]
			if !strings.Contains(line0, "myrepo (dev)") {
				t.Fatalf("expected repo (branch) in top bar, got: %q", line0)
			}
			if strings.Contains(line0, "0/2") || strings.Contains(line0, "Andon ") {
				t.Fatalf("expected no slot counter or redundant Andon prefix in top bar, got: %q", line0)
			}
			line0W := lipgloss.Width(line0)
			if line0W > boardOuterW {
				t.Fatalf("expected top bar width %d <= boardOuterW %d (%q)", line0W, boardOuterW, line0)
			}
			if boardOuterW-line0W < 10 {
				t.Fatalf("expected top-right clearance >= 10 cols on %d-col terminal, got %d (%q)", tc.w, boardOuterW-line0W, line0)
			}
			if !strings.HasSuffix(line0, " CLEAR ") {
				t.Fatalf("expected CLEAR at end of controls strip on top bar, got: %q", line0)
			}

			// Verify column headers right-align their count badge flush with the divider right edge (1 pad inside badge + 1 right margin).
			colHeaderLine := lines[2]
			if !strings.Contains(colHeaderLine, " 2  │") || !strings.Contains(colHeaderLine, " 3  │") || !strings.Contains(colHeaderLine, " 0  │") {
				t.Fatalf("expected right-aligned count badges flush before column right border, got: %q", colHeaderLine)
			}

			// Verify footer left & right alignment without redundant hints.
			footer := lines[len(lines)-1]
			if !strings.Contains(footer, "Synced 19:33:18") {
				t.Fatalf("expected compact Synced HH:MM:SS in footer, got: %q", footer)
			}
			if strings.Contains(footer, "[1/2/3]") || strings.Contains(footer, "[4/c]") {
				t.Fatalf("expected redundant key hints removed from footer, got: %q", footer)
			}
			if !strings.HasSuffix(footer, "[r] refresh  [q] quit") {
				t.Fatalf("expected '[r] refresh  [q] quit' flush right in footer, got: %q", footer)
			}
			if lipgloss.Width(footer) != boardOuterW {
				t.Fatalf("expected footer width %d == boardOuterW, got %d (%q)", boardOuterW, lipgloss.Width(footer), footer)
			}

			// Verify 3-signal card status pills and absence of PR #N on card top rows.
			for _, want := range []string{"wait #10", "blocked", "draft", "wait ci"} {
				if !strings.Contains(plain, want) {
					t.Fatalf("expected card status pill %q in board view:\n%s", want, plain)
				}
			}
			if strings.Contains(plain, "PR #101") || strings.Contains(plain, "PR #102") {
				t.Fatalf("expected PR #N tags replaced by status pills, got:\n%s", plain)
			}

			// Verify right-aligned mouse hitboxes for ON, PAUSE, OFF, REFRESH, CLEAR.
			onX := lipgloss.Width(line0[:strings.Index(line0, " ON ")]) + 1
			pauseX := lipgloss.Width(line0[:strings.Index(line0, " PAUSE ")]) + 1
			offX := lipgloss.Width(line0[:strings.Index(line0, " OFF ")]) + 1
			refreshX := lipgloss.Width(line0[:strings.Index(line0, " REFRESH ")]) + 1
			clearX := lipgloss.Width(line0[:strings.Index(line0, " CLEAR ")]) + 1

			// Clicking REFRESH before ON triggers manual scan and keeps top-bar width exact while scanning.
			_, refreshCmd := m.Update(tea.MouseMsg{X: refreshX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if refreshCmd == nil {
				t.Fatalf("expected clicking REFRESH at x=%d to return a scan command", refreshX)
			}
			scanningLine0 := stripANSIForTest(strings.Split(m.View(), "\n")[0])
			if lipgloss.Width(scanningLine0) != line0W {
				t.Fatalf("expected top bar width %d while scanning (zero width shift), got %d (%q)", line0W, lipgloss.Width(scanningLine0), scanningLine0)
			}
			if !strings.Contains(scanningLine0, " REFRESH ") {
				t.Fatalf("expected REFRESH label to remain fixed-width while scanning, got: %q", scanningLine0)
			}
			_, _ = m.Update(refreshCmd())

			_, _ = m.Update(tea.MouseMsg{X: onX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			onView := stripANSIForTest(m.View())
			if !strings.Contains(onView, "Line ON") {
				t.Fatalf("expected clicking ON at x=%d to start Line ON:\n%s", onX, onView)
			}
			// Running card #10 should now display a timer pill (e.g. "0s").
			if !strings.Contains(onView, "0s") {
				t.Fatalf("expected running card #10 to show timer pill:\n%s", onView)
			}

			_, _ = m.Update(tea.MouseMsg{X: pauseX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if !strings.Contains(stripANSIForTest(m.View()), "Line PAUSED") {
				t.Fatalf("expected clicking PAUSE at x=%d to pause line", pauseX)
			}

			_, _ = m.Update(tea.MouseMsg{X: offX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if !strings.Contains(stripANSIForTest(m.View()), "Line OFF") {
				t.Fatalf("expected clicking OFF at x=%d to stop line", offX)
			}

			_, _ = m.Update(tea.MouseMsg{X: clearX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if !strings.Contains(stripANSIForTest(m.View()), "Confirm Clear All Local State") {
				t.Fatalf("expected clicking CLEAR at x=%d to open clear modal", clearX)
			}
			// Clicking REFRESH while a modal is open must be ignored.
			_, modalRefreshCmd := m.Update(tea.MouseMsg{X: refreshX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if modalRefreshCmd != nil {
				t.Fatalf("expected clicking REFRESH while modal is open to be ignored")
			}
			_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		})
	}
}

func TestAuto_PollingLifecycleRefreshButtonAndErrorSmoothing(t *testing.T) {
	if auto.DefaultInterval != 60*time.Second {
		t.Fatalf("expected DefaultInterval == 60s, got %v", auto.DefaultInterval)
	}

	cfg := &shared.Config{
		RepoRoot: t.TempDir(),
		PR:       shared.PRConfig{TargetBranch: "dev"},
		Branches: shared.BranchesConfig{Dev: "dev"},
	}

	var scanCalls int
	var scanErr error
	snap := &auto.Snapshot{
		RefreshedAt: time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC),
		Items: []auto.BoardItem{
			{IssueNumber: 1, IssueTitle: "First task", Stage: auto.StageImplement, Scope: []string{"source/a"}},
			{IssueNumber: 2, IssueTitle: "Second task", Stage: auto.StageImplement, Scope: []string{"source/b"}},
		},
	}

	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:   cfg,
		Agent:    auto.AgentSpec{Name: "codex"},
		Interval: 20 * time.Millisecond,
		ScanFn: func(ctx context.Context, cfg *shared.Config, maxRounds int) (*auto.Snapshot, error) {
			scanCalls++
			if scanErr != nil {
				return nil, scanErr
			}
			return snap, nil
		},
		ExecFn: func(ctx context.Context, cfg *shared.Config, agent auto.AgentSpec, item auto.BoardItem, autoClose bool, logs *auto.LogBuffer) error {
			return nil
		},
		CheckBranchFn: func(ctx context.Context, repoRoot, devBranch string) auto.BranchCheck {
			return auto.BranchCheck{CurrentBranch: "dev", DevBranch: "dev", OnDev: true}
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// Helper to flatten and run non-uiTick commands from a tea.Cmd (optionally waiting for refreshTickMsg).
	collectBatch := func(cmd tea.Cmd) []tea.Msg {
		if cmd == nil {
			return nil
		}
		msg := cmd()
		if msg == nil {
			return nil
		}
		if bm, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, sub := range bm {
				if sub != nil {
					out = append(out, sub())
				}
			}
			return out
		}
		return []tea.Msg{msg}
	}

	// 1. Startup Init() in OFF state: runs 1 initial scan + uiTickCmd (no refreshTickCmd).
	initBatch, ok := m.Init()().(tea.BatchMsg)
	if !ok || len(initBatch) != 2 {
		t.Fatalf("expected Init() in OFF state to return 2 cmds (scan + uiTick), got %T len=%d", initBatch, len(initBatch))
	}
	_, _ = m.Update(initBatch[0]())
	if scanCalls != 1 {
		t.Fatalf("expected 1 startup scan in OFF state, got %d", scanCalls)
	}

	// 2. OFF -> ON triggers immediate scan, dispatches workers, and starts periodic polling timer.
	_, onCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	msgs := collectBatch(onCmd)
	var tickFromFirstOn tea.Msg
	var workerDoneInPause tea.Msg
	for _, msg := range msgs {
		switch fmt.Sprintf("%T", msg) {
		case "auto.scanResultMsg":
			_, _ = m.Update(msg)
		case "auto.refreshTickMsg":
			tickFromFirstOn = msg
		case "auto.workerDoneMsg":
			workerDoneInPause = msg
		}
	}
	if scanCalls != 2 {
		t.Fatalf("expected OFF -> ON to trigger immediate scan (total 2), got %d", scanCalls)
	}
	if tickFromFirstOn == nil {
		t.Fatalf("expected OFF -> ON to schedule refreshTickMsg")
	}

	// 3. Delivering refreshTickMsg while ON triggers a background scan and reschedules next tick.
	_, tickCmd := m.Update(tickFromFirstOn)
	tickBatch := collectBatch(tickCmd)
	var tickAfterScan tea.Msg
	for _, msg := range tickBatch {
		switch fmt.Sprintf("%T", msg) {
		case "auto.scanResultMsg":
			_, _ = m.Update(msg)
		case "auto.refreshTickMsg":
			tickAfterScan = msg
		}
	}
	if scanCalls != 3 {
		t.Fatalf("expected refreshTickMsg in ON state to run scan (total 3), got %d", scanCalls)
	}

	// 4. Transition ON -> PAUSE: refreshTickMsg must NOT scan, but workerDoneMsg MUST still trigger immediate scan.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	_, pausedTickCmd := m.Update(tickAfterScan)
	if pausedTickCmd != nil {
		t.Fatalf("expected refreshTickMsg in PAUSE state to return nil cmd and skip scanning")
	}
	if scanCalls != 3 {
		t.Fatalf("expected 0 scans from refreshTickMsg in PAUSE state, got %d", scanCalls)
	}
	if workerDoneInPause == nil {
		t.Fatalf("expected workerDoneMsg to be captured")
	}
	_, wdCmd := m.Update(workerDoneInPause)
	for _, msg := range collectBatch(wdCmd) {
		_, _ = m.Update(msg)
	}
	if scanCalls != 4 {
		t.Fatalf("expected workerDoneMsg in PAUSE state to trigger immediate scan (total 4), got %d", scanCalls)
	}

	// 5. Repeated PAUSE -> ON -> OFF -> ON transitions must not stack duplicate timers (stale pollGen ignored).
	_, onCmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	var staleTick tea.Msg
	for _, msg := range collectBatch(onCmd2) {
		switch fmt.Sprintf("%T", msg) {
		case "auto.scanResultMsg":
			_, _ = m.Update(msg)
		case "auto.refreshTickMsg":
			staleTick = msg
		}
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}}) // OFF
	if _, offTickCmd := m.Update(staleTick); offTickCmd != nil {
		t.Fatalf("expected refreshTickMsg in OFF state to be ignored")
	}
	_, onCmd3 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}}) // ON again (new pollGen)
	var activeTick tea.Msg
	for _, msg := range collectBatch(onCmd3) {
		switch fmt.Sprintf("%T", msg) {
		case "auto.scanResultMsg":
			_, _ = m.Update(msg)
		case "auto.refreshTickMsg":
			activeTick = msg
		}
	}
	if _, staleRes := m.Update(staleTick); staleRes != nil {
		t.Fatalf("expected stale refreshTickMsg from previous ON session to be ignored")
	}
	if _, activeRes := m.Update(activeTick); activeRes == nil {
		t.Fatalf("expected active refreshTickMsg from current ON session to schedule scan")
	} else {
		for _, msg := range collectBatch(activeRes) {
			if fmt.Sprintf("%T", msg) == "auto.scanResultMsg" {
				_, _ = m.Update(msg)
			}
		}
	}

	// 6. Error smoothing: 1st background error is quiet; 2nd consecutive background error surfaces ERROR:;
	//    success resets counter; manual refresh ('r') surfaces ERROR: immediately on 1st failure.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}}) // back to OFF
	scanErr = fmt.Errorf("transient network blip")

	// Trigger background scan via OFF -> ON immediate scan (1st failure).
	_, bgErrCmd1 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	for _, msg := range collectBatch(bgErrCmd1) {
		if fmt.Sprintf("%T", msg) == "auto.scanResultMsg" {
			_, _ = m.Update(msg)
		}
	}
	viewAfter1BgErr := stripANSIForTest(m.View())
	if strings.Contains(viewAfter1BgErr, "ERROR:") {
		t.Fatalf("expected 1st transient background scan error to NOT surface ERROR:, got:\n%s", viewAfter1BgErr)
	}
	if !strings.Contains(viewAfter1BgErr, "#1") {
		t.Fatalf("expected previous snapshot to be preserved on 1st transient error:\n%s", viewAfter1BgErr)
	}

	// Trigger 2nd consecutive background scan failure via fresh OFF -> ON.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	_, bgErrCmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	for _, msg := range collectBatch(bgErrCmd2) {
		if fmt.Sprintf("%T", msg) == "auto.scanResultMsg" {
			_, _ = m.Update(msg)
		}
	}
	viewAfter2BgErr := stripANSIForTest(m.View())
	if !strings.Contains(viewAfter2BgErr, "ERROR: transient network blip") {
		t.Fatalf("expected 2nd consecutive background scan error to surface ERROR:, got:\n%s", viewAfter2BgErr)
	}

	// Successful scan resets consecutive error counter and clears ERROR:.
	scanErr = nil
	_, rCmdOK := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	_, _ = m.Update(rCmdOK())
	if strings.Contains(stripANSIForTest(m.View()), "ERROR:") {
		t.Fatalf("expected successful scan to clear ERROR:, got:\n%s", stripANSIForTest(m.View()))
	}

	// Manual refresh ('r') surfaces ERROR: immediately on 1st failure.
	scanErr = fmt.Errorf("manual auth failure")
	_, rCmdErr := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	_, _ = m.Update(rCmdErr())
	if !strings.Contains(stripANSIForTest(m.View()), "ERROR: manual auth failure") {
		t.Fatalf("expected manual refresh error to surface ERROR: immediately, got:\n%s", stripANSIForTest(m.View()))
	}
}

func TestAuto_StageWatchdogTimeoutAndManualOffCancel(t *testing.T) {
	cfg := &shared.Config{
		RepoRoot: t.TempDir(),
		Branches: shared.BranchesConfig{Dev: "dev"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	// 1. Watchdog timeout: Issue #101 hangs and times out at 40ms; Issue #102 is queued behind MaxParallel=1.
	var exec101 atomic.Int32
	var exec102 atomic.Int32
	var issue102Done atomic.Bool
	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:       cfg,
		Agent:        auto.AgentSpec{Name: "fake-agent"},
		MaxParallel:  1,
		MaxRounds:    2,
		StageTimeout: 40 * time.Millisecond,
		CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
			return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
		},
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			items := []auto.BoardItem{
				{
					IssueNumber: 101,
					IssueTitle:  "Hung worker",
					Stage:       auto.StageImplement,
					Scope:       []string{"source/a"},
				},
			}
			if !issue102Done.Load() {
				items = append(items, auto.BoardItem{
					IssueNumber: 102,
					IssueTitle:  "Queued worker",
					Stage:       auto.StageImplement,
					Scope:       []string{"source/b"},
				})
			}
			return &auto.Snapshot{
				RefreshedAt: time.Now(),
				Items:       items,
			}, nil
		},
		ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			if item.IssueNumber == 101 {
				n := exec101.Add(1)
				if n == 1 {
					<-ctx.Done()
					return ctx.Err()
				}
				logs.Append("recovered after OFF->ON")
				return nil
			}
			exec102.Add(1)
			issue102Done.Store(true)
			return nil
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	if bm, ok := m.Init()().(tea.BatchMsg); ok {
		_, _ = m.Update(bm[0]())
	}

	// Helper that drains non-timer tea.Cmds with a generous timeout for the 40ms watchdog.
	drainCmds := func(cmd tea.Cmd) {
		queue := []tea.Cmd{cmd}
		for steps := 0; len(queue) > 0 && steps < 20; steps++ {
			cur := queue[0]
			queue = queue[1:]
			if cur == nil {
				continue
			}
			ch := make(chan tea.Msg, 1)
			go func(c tea.Cmd) { ch <- c() }(cur)
			var msg tea.Msg
			select {
			case msg = <-ch:
			case <-time.After(300 * time.Millisecond):
				continue
			}
			if msg == nil {
				continue
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				queue = append(queue, batch...)
				continue
			}
			typeName := fmt.Sprintf("%T", msg)
			if strings.Contains(typeName, "TickMsg") {
				continue
			}
			_, next := m.Update(msg)
			if next != nil {
				queue = append(queue, next)
			}
		}
	}

	// Turn ON -> #101 starts and times out at 40ms, freeing slot for #102, without retrying #101.
	_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	drainCmds(startCmd)

	if got := exec101.Load(); got != 1 {
		t.Fatalf("expected #101 to run exactly once (no auto-retry after watchdog timeout), got %d", got)
	}
	if got := exec102.Load(); got != 1 {
		t.Fatalf("expected #102 to run once #101 released the slot, got %d", got)
	}

	// Verify #101 card is rendered blocked (not re-dispatched) and footer/modal show watchdog details.
	// Trigger a scan while #101 is blocked to ensure it does not re-dispatch.
	_, refreshCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	drainCmds(refreshCmd)
	if got := exec101.Load(); got != 1 {
		t.Fatalf("expected #101 to stay blocked across refresh, got %d runs", got)
	}

	viewAfterTimeout := stripANSIForTest(m.View())
	if !strings.Contains(viewAfterTimeout, "blocked") {
		t.Fatalf("expected blocked status pill on #101 after watchdog timeout:\n%s", viewAfterTimeout)
	}

	// Open modal for #101 (first card in Todo/col 0, x=15, y=5) to verify [watchdog] log line.
	_, _ = m.Update(tea.MouseMsg{X: 15, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	modalView := stripANSIForTest(m.View())
	if !strings.Contains(modalView, "[watchdog] stage implement reached wall-clock limit 40ms; worker terminated") {
		t.Fatalf("expected [watchdog] log entry in modal for #101:\n%s", modalView)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Toggle OFF -> ON clears the blocked lock and allows manual retry of #101.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	_, retryCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	drainCmds(retryCmd)
	if got := exec101.Load(); got != 2 {
		t.Fatalf("expected OFF->ON to clear watchdog lock and retry #101 (total 2), got %d", got)
	}

	// 2. Manual OFF cancellation remains distinct from watchdog timeout.
	startedCh := make(chan struct{}, 1)
	var cancelErr error
	var cancelErrMu sync.Mutex
	mOff := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:       cfg,
		Agent:        auto.AgentSpec{Name: "fake-agent"},
		MaxParallel:  1,
		StageTimeout: 5 * time.Second,
		CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
			return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
		},
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return &auto.Snapshot{
				RefreshedAt: time.Now(),
				Items: []auto.BoardItem{
					{IssueNumber: 201, IssueTitle: "Manual cancel", Stage: auto.StageImplement, Scope: []string{"source/c"}},
				},
			}, nil
		},
		ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			<-ctx.Done()
			cancelErrMu.Lock()
			cancelErr = ctx.Err()
			cancelErrMu.Unlock()
			return ctx.Err()
		},
	})
	_, _ = mOff.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	if bm, ok := mOff.Init()().(tea.BatchMsg); ok {
		_, _ = mOff.Update(bm[0]())
	}

	_, onCmd := mOff.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if onCmd == nil {
		t.Fatal("expected onCmd for #201")
	}

	doneMsgCh := make(chan tea.Msg, 4)
	var dispatchBatch func(c tea.Cmd)
	dispatchBatch = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			msg := c()
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					dispatchBatch(sub)
				}
				return
			}
			if fmt.Sprintf("%T", msg) == "auto.workerDoneMsg" {
				doneMsgCh <- msg
			}
		}()
	}
	dispatchBatch(onCmd)

	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for #201 worker to start")
	}

	// Press '3' (OFF) while worker is running.
	_, _ = mOff.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	var lateDone tea.Msg
	select {
	case lateDone = <-doneMsgCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for #201 worker cancellation")
	}
	_, _ = mOff.Update(lateDone)

	cancelErrMu.Lock()
	gotErr := cancelErr
	cancelErrMu.Unlock()
	if !errors.Is(gotErr, context.Canceled) {
		t.Fatalf("expected manual OFF to produce context.Canceled, got %v", gotErr)
	}
	offView := stripANSIForTest(mOff.View())
	if strings.Contains(offView, "timed out") || strings.Contains(offView, "ANDON:") {
		t.Fatalf("expected manual OFF to not record spurious timeout error:\n%s", offView)
	}
	if !strings.Contains(offView, "Line OFF") {
		t.Fatalf("expected Line OFF in footer:\n%s", offView)
	}
}

func TestAuto_VerticalCompactModeAndNarrowModals(t *testing.T) {
	// Verify --compact flag is registered on `andon auto`.
	cmd := cli.NewAutoCommand()
	if f := cmd.Flags().Lookup("compact"); f == nil {
		t.Fatal("expected --compact flag on `andon auto` command")
	}

	cfg := &shared.Config{
		RepoRoot: "/tmp/very-long-repository-name-for-compact-test",
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	var onDev atomic.Bool
	onDev.Store(true)

	snap := &auto.Snapshot{
		RefreshedAt: time.Date(2026, 12, 4, 21, 15, 30, 0, time.UTC),
		Items: []auto.BoardItem{
			{IssueNumber: 101, IssueTitle: "First issue with a very long title that must truncate cleanly", Stage: auto.StageImplement, Scope: []string{"source/a"}},
			{IssueNumber: 102, IssueTitle: "Second issue waiting on conflict", Stage: auto.StageImplement, ConflictWith: 101, Scope: []string{"source/a"}},
			{IssueNumber: 103, IssueTitle: "Third issue blocked by circuit breaker", Stage: auto.StageBlocked, Scope: []string{"source/b"}},
			{IssueNumber: 201, IssueTitle: "Fourth issue in draft PR", Stage: auto.StageDraft, PRNumber: 501, Scope: []string{"source/c"}},
			{IssueNumber: 301, IssueTitle: "Fifth issue in review", Stage: auto.StageReview, PRNumber: 502, Scope: []string{"source/d"}},
		},
	}

	opts := auto.BoardOptions{
		Config:      cfg,
		Agent:       auto.AgentSpec{Name: "codex"},
		MaxParallel: 2,
		Interval:    time.Hour,
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return snap, nil
		},
		ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			<-ctx.Done()
			return ctx.Err()
		},
		CheckBranchFn: func(_ context.Context, _, devBranch string) auto.BranchCheck {
			return auto.BranchCheck{
				CurrentBranch: "feat/other",
				DevBranch:     devBranch,
				OnDev:         onDev.Load(),
			}
		},
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) auto.ClearPlan {
			return auto.ClearPlan{
				Worktrees: []auto.IsolatedWorktree{{Path: "/tmp/wt/issue-101"}},
			}
		},
		ExecClearFn: func(_ context.Context, _ string, _ auto.ClearPlan) auto.ClearResult {
			return auto.ClearResult{}
		},
	}

	assertNoLineOverflow := func(t *testing.T, view string, maxW, wantH int, label string) []string {
		t.Helper()
		plain := stripANSIForTest(view)
		lines := strings.Split(plain, "\n")
		if len(lines) != wantH {
			t.Fatalf("%s: expected %d lines, got %d:\n%s", label, wantH, len(lines), plain)
		}
		for idx, line := range lines {
			if w := lipgloss.Width(line); w > maxW {
				t.Fatalf("%s: line %d exceeded width %d (got %d): %q\nfull view:\n%s", label, idx, maxW, w, line, plain)
			}
		}
		return lines
	}

	// 1. Auto-switching at < 76 cols and auto-restoring wide 4-column board at >= 76 cols.
	m := auto.NewBoardModel(context.Background(), opts)
	batch := m.Init()()
	if bm, ok := batch.(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
		_, _ = m.Update(bm[0]())
	}

	for _, tc := range []struct {
		name        string
		w, h        int
		wantCompact bool
	}{
		{"ultra_narrow_22", 22, 28, true},
		{"sidebar_24x50", 24, 50, true},
		{"narrow_40x30", 40, 30, true},
		{"threshold_75", 75, 30, true},
		{"wide_76", 76, 30, false},
		{"wide_88", 88, 30, false},
	} {
		_, _ = m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
		view := m.View()
		maxW := tc.w
		if !tc.wantCompact && maxW < 80 {
			maxW = 79 // wide mode floors panelOuterW at 19 (4*19 + 3 = 79)
		}
		lines := assertNoLineOverflow(t, view, maxW, tc.h, tc.name)
		plain := stripANSIForTest(view)
		if tc.wantCompact {
			// Compact header puts ON/PAUSE/OFF on y=1 and REFRESH/CLEAR on y=2.
			if !strings.Contains(lines[1], "ON") || !strings.Contains(lines[1], "PAUSE") || !strings.Contains(lines[1], "OFF") {
				t.Fatalf("%s: expected ON/PAUSE/OFF on y=1, got %q", tc.name, lines[1])
			}
			if !strings.Contains(lines[2], "REFRESH") || !strings.Contains(lines[2], "CLEAR") {
				t.Fatalf("%s: expected REFRESH/CLEAR on y=2, got %q", tc.name, lines[2])
			}
		} else {
			// Wide header puts all controls on y=0.
			if !strings.Contains(lines[0], "ON") || !strings.Contains(lines[0], "CLEAR") {
				t.Fatalf("%s: expected wide controls on y=0, got %q\n%s", tc.name, lines[0], plain)
			}
		}
	}

	// 2. Manual toggle via 'v' on wide 88x30 terminal and BoardOptions.Compact.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	toggledLines := assertNoLineOverflow(t, m.View(), 88, 30, "manual_v_toggle")
	if !strings.Contains(toggledLines[1], "ON") || !strings.Contains(toggledLines[2], "REFRESH") {
		t.Fatalf("expected 'v' key to toggle compact mode on wide terminal:\n%s", strings.Join(toggledLines, "\n"))
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	restoredLines := assertNoLineOverflow(t, m.View(), 88, 30, "manual_v_untoggle")
	if !strings.Contains(restoredLines[0], "ON") {
		t.Fatalf("expected second 'v' key to restore wide mode:\n%s", strings.Join(restoredLines, "\n"))
	}

	compactOpts := opts
	compactOpts.Compact = true
	mCompactFlag := auto.NewBoardModel(context.Background(), compactOpts)
	_, _ = mCompactFlag.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	flagLines := assertNoLineOverflow(t, mCompactFlag.View(), 100, 30, "compact_option_flag")
	if !strings.Contains(flagLines[1], "ON") || !strings.Contains(flagLines[2], "REFRESH") {
		t.Fatalf("expected BoardOptions.Compact=true to render compact mode on 100-col terminal")
	}

	// 3. Empty stations collapse to 3-line header boxes on 24x50 viewport.
	emptySnap := &auto.Snapshot{
		RefreshedAt: time.Date(2026, 12, 4, 21, 16, 0, 0, time.UTC),
		Items:       nil,
	}
	emptyOpts := opts
	emptyOpts.ScanFn = func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
		return emptySnap, nil
	}
	mEmpty := auto.NewBoardModel(context.Background(), emptyOpts)
	_, _ = mEmpty.Update(tea.WindowSizeMsg{Width: 24, Height: 24})
	if bm, ok := mEmpty.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
		_, _ = mEmpty.Update(bm[0]())
	}
	emptyLines := assertNoLineOverflow(t, mEmpty.View(), 24, 24, "empty_stations_24")
	// 4 empty stations * 3 lines each = lines 3..14, followed by blank padding before footer.
	for idx, title := range []string{"Issue", "Implement", "Review", "Merged"} {
		hdrLine := emptyLines[3+idx*3+1]
		if !strings.Contains(hdrLine, title) || !strings.Contains(hdrLine, "0") {
			t.Fatalf("expected 3-line collapsed station %q with count 0 at line %d, got %q", title, 3+idx*3+1, hdrLine)
		}
	}

	// 4. 24x50 interactive mouse clicks on ON/PAUSE/OFF (y=1), REFRESH/CLEAR (y=2),
	//    unscrolled & scrolled card rows, and narrow-safe modals.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 24, Height: 50})
	lines24 := assertNoLineOverflow(t, m.View(), 24, 50, "compact_24x50")

	findX := func(line, sub string) int {
		idx := strings.Index(line, sub)
		if idx < 0 {
			t.Fatalf("expected %q in line %q", sub, line)
		}
		return lipgloss.Width(line[:idx]) + 1
	}

	onX := findX(lines24[1], " ON ")
	pauseX := findX(lines24[1], " PAUSE ")
	offX := findX(lines24[1], " OFF ")
	refreshX := findX(lines24[2], " REFRESH ")
	clearX := findX(lines24[2], " CLEAR ")

	// Click REFRESH on y=2.
	_, refreshCmd := m.Update(tea.MouseMsg{X: refreshX, Y: 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if refreshCmd == nil {
		t.Fatalf("expected clicking REFRESH at (%d,2) to trigger scan", refreshX)
	}
	_, _ = m.Update(refreshCmd())

	// Click ON on y=1.
	_, _ = m.Update(tea.MouseMsg{X: onX, Y: 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(stripANSIForTest(m.View()), "Line ON") {
		t.Fatalf("expected clicking ON at (%d,1) to start Line ON", onX)
	}

	// Click PAUSE on y=1.
	_, _ = m.Update(tea.MouseMsg{X: pauseX, Y: 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(stripANSIForTest(m.View()), "Line PAUSED") {
		t.Fatalf("expected clicking PAUSE at (%d,1) to pause line", pauseX)
	}

	// Click OFF on y=1.
	_, _ = m.Update(tea.MouseMsg{X: offX, Y: 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(stripANSIForTest(m.View()), "Line OFF") {
		t.Fatalf("expected clicking OFF at (%d,1) to stop line", offX)
	}

	// Click CLEAR on y=2 -> opens narrow-safe clear modal.
	_, _ = m.Update(tea.MouseMsg{X: clearX, Y: 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	clearView := m.View()
	assertNoLineOverflow(t, clearView, 24, 50, "clear_modal_24x50")
	if !strings.Contains(stripANSIForTest(clearView), "Confirm Clear") {
		t.Fatalf("expected clear modal to open on 24x50:\n%s", stripANSIForTest(clearView))
	}
	// 'v' must be ignored while modal is open.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Test narrow-safe branch gate modal on 24x50.
	onDev.Store(false)
	_, _ = m.Update(tea.MouseMsg{X: onX, Y: 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	branchView := m.View()
	assertNoLineOverflow(t, branchView, 24, 50, "branch_modal_24x50")
	if !strings.Contains(stripANSIForTest(branchView), "Switch to") {
		t.Fatalf("expected branch modal on 24x50:\n%s", stripANSIForTest(branchView))
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	onDev.Store(true)

	// Unscrolled click on #101 row in 24x18 short viewport, then scrolled click on #301.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 24, Height: 18})
	shortLines := assertNoLineOverflow(t, m.View(), 24, 18, "short_24x18")
	row101 := -1
	for y, ln := range shortLines {
		if strings.Contains(ln, "#101") {
			row101 = y
			break
		}
	}
	if row101 < 3 {
		t.Fatalf("expected #101 visible in body of 24x18 view:\n%s", strings.Join(shortLines, "\n"))
	}
	_, _ = m.Update(tea.MouseMsg{X: 4, Y: row101, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	logModalView := m.View()
	assertNoLineOverflow(t, logModalView, 24, 18, "log_modal_24x18")
	if !strings.Contains(stripANSIForTest(logModalView), "Issue #101") {
		t.Fatalf("expected clicking #101 at y=%d to open Issue #101 log modal:\n%s", row101, stripANSIForTest(logModalView))
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Scroll down via mouse wheel until #301 is visible, then click #301.
	for i := 0; i < 15; i++ {
		_, _ = m.Update(tea.MouseMsg{X: 4, Y: 6, Button: tea.MouseButtonWheelDown})
	}
	scrolledLines := assertNoLineOverflow(t, m.View(), 24, 18, "scrolled_24x18")
	row301 := -1
	for y, ln := range scrolledLines {
		if strings.Contains(ln, "#301") {
			row301 = y
			break
		}
	}
	if row301 < 3 {
		t.Fatalf("expected #301 visible after wheel scroll in 24x18:\n%s", strings.Join(scrolledLines, "\n"))
	}
	_, _ = m.Update(tea.MouseMsg{X: 4, Y: row301, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	scrolledModal := m.View()
	assertNoLineOverflow(t, scrolledModal, 24, 18, "scrolled_log_modal_24x18")
	if !strings.Contains(stripANSIForTest(scrolledModal), "Issue #301") {
		t.Fatalf("expected clicking scrolled #301 at y=%d to open Issue #301 log modal:\n%s", row301, stripANSIForTest(scrolledModal))
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
}

func writeTranscriptForRoleTest(t *testing.T, prompt string) string {
	t.Helper()
	tp := filepath.Join(t.TempDir(), "transcript.jsonl")
	line, err := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    "<USER_REQUEST>\n" + prompt + "\n</USER_REQUEST>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return tp
}

func TestAuto_DirectStagePacketsAndHookRoleIsolation(t *testing.T) {
	_, cfg := setupTestRepo(t)
	validIssueBody := "```yaml\\nscope: [source/auto]\\ninvariants: [stateless]\\nnon_goals: [none]\\nacceptance: [make test]\\n```\\n\\n## Goal\\nDirect worker dispatch"
	validPRBody := "```yaml\\nissue: \\\"#42\\\"\\ndeviations: none\\nevidence:\\n  - \\\"make test\\\"\\n```"

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmdStr, "gh issue view 42 "):
			return `{"number":42,"title":"Direct stage worker","body":"` + validIssueBody + `","url":"https://github.com/o/r/issues/42","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 99 "):
			return `{"number":99,"title":"feat: direct dispatch","body":"` + validPRBody + `","url":"https://github.com/o/r/pull/99","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-42","headRefOid":"deadbeef1234","reviews":[{"state":"CHANGES_REQUESTED","body":"## Verdict: REQUEST_CHANGES\nBlocker 1: missing nil check (compare against # Task: Review PR #99)","submittedAt":"2026-12-05T00:00:00Z","commit":{"oid":"aaaa1111"}}],"comments":[],"statusCheckRollup":[{"name":"ci-test","status":"COMPLETED","conclusion":"FAILURE"}]}`, "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore()

	// 1. Direct implement packet -> RoleImplement, blocks gh pr review & andon pr close.
	implPacket, err := task.BuildImplementPacket(context.Background(), cfg, 42, true)
	if err != nil {
		t.Fatalf("BuildImplementPacket failed: %v", err)
	}
	if !strings.HasPrefix(implPacket, "# Task: Implement Issue #42\n") {
		t.Fatalf("unexpected implement packet header:\n%s", implPacket)
	}
	if !strings.Contains(implPacket, "# Role implement") {
		t.Fatalf("expected implement skill inlined")
	}
	implTP := writeTranscriptForRoleTest(t, implPacket)
	if role := hook.DetectRole(hook.Payload{Cwd: auto.ImplWorktreePath(42), TranscriptPath: implTP}); role != hook.RoleImplement {
		t.Fatalf("expected RoleImplement for direct implement packet, got %q", role)
	}
	if dec := hook.Evaluate(hook.Payload{
		Cwd:            auto.ImplWorktreePath(42),
		TranscriptPath: implTP,
		ToolCall:       &hook.ToolCall{Name: "run_command", Args: map[string]any{"CommandLine": "gh pr review 99 --approve"}},
	}, nil); dec.Decision != "deny" {
		t.Fatalf("expected implement role to deny gh pr review, got %+v", dec)
	}

	// 2. Direct fix packet -> # Task: Implement Issue #42, inlines PR metadata + REQUEST_CHANGES + failing CI -> RoleImplement.
	fixPacket, err := auto.BuildFixPacket(context.Background(), cfg, auto.BoardItem{
		IssueNumber: 42,
		IssueTitle:  "Direct stage worker",
		PRNumber:    99,
		PRHeadRef:   "feat/issue-42",
		PRHeadOID:   "deadbeef1234",
		Stage:       auto.StageFix,
	})
	if err != nil {
		t.Fatalf("BuildFixPacket failed: %v", err)
	}
	if !strings.HasPrefix(fixPacket, "# Task: Implement Issue #42\n") {
		t.Fatalf("expected fix packet to start with # Task: Implement Issue #42, got:\n%s", fixPacket)
	}
	for _, want := range []string{"PR #99", "feat/issue-42", "deadbeef1234", "ci-test(FAILURE)", "Blocker 1: missing nil check", "# Role implement"} {
		if !strings.Contains(fixPacket, want) {
			t.Fatalf("expected fix packet to contain %q, got:\n%s", want, fixPacket)
		}
	}
	fixTP := writeTranscriptForRoleTest(t, fixPacket)
	if role := hook.DetectRole(hook.Payload{Cwd: auto.ImplWorktreePath(42), TranscriptPath: fixTP}); role != hook.RoleImplement {
		t.Fatalf("expected RoleImplement for direct fix packet, got %q", role)
	}
	if dec := hook.Evaluate(hook.Payload{
		Cwd:            auto.ImplWorktreePath(42),
		TranscriptPath: fixTP,
		ToolCall:       &hook.ToolCall{Name: "run_command", Args: map[string]any{"CommandLine": "andon pr close 42 99"}},
	}, nil); dec.Decision != "deny" {
		t.Fatalf("expected fix role (RoleImplement) to deny andon pr close, got %+v", dec)
	}

	// 3. Direct readonly review packet -> RoleReviewReadonly, blocks edit_file and mutating git commands.
	revReadonly, err := task.BuildReviewPacket(context.Background(), cfg, 42, 99, "readonly")
	if err != nil {
		t.Fatalf("BuildReviewPacket(readonly) failed: %v", err)
	}
	if !strings.HasPrefix(revReadonly, "# Task: Review PR #99 for Issue #42\n") || !strings.Contains(revReadonly, "- Workspace Mode: readonly") {
		t.Fatalf("unexpected readonly review packet:\n%s", revReadonly)
	}
	revReadonlyTP := writeTranscriptForRoleTest(t, revReadonly)
	if role := hook.DetectRole(hook.Payload{Cwd: cfg.RepoRoot, TranscriptPath: revReadonlyTP}); role != hook.RoleReviewReadonly {
		t.Fatalf("expected RoleReviewReadonly, got %q", role)
	}
	if dec := hook.Evaluate(hook.Payload{
		Cwd:            cfg.RepoRoot,
		TranscriptPath: revReadonlyTP,
		ToolCall:       &hook.ToolCall{Name: "edit_file", Args: map[string]any{"Path": "source/auto/engine.go"}},
	}, nil); dec.Decision != "deny" {
		t.Fatalf("expected RoleReviewReadonly to deny edit_file, got %+v", dec)
	}
	if dec := hook.Evaluate(hook.Payload{
		Cwd:            cfg.RepoRoot,
		TranscriptPath: revReadonlyTP,
		ToolCall:       &hook.ToolCall{Name: "run_command", Args: map[string]any{"CommandLine": "git switch feat/issue-42"}},
	}, nil); dec.Decision != "deny" {
		t.Fatalf("expected RoleReviewReadonly to deny git switch, got %+v", dec)
	}

	// 4. Isolated review packet + worktree path -> RoleReviewIsolated.
	revIsolated, err := task.BuildReviewPacket(context.Background(), cfg, 42, 99, "isolated")
	if err != nil {
		t.Fatalf("BuildReviewPacket(isolated) failed: %v", err)
	}
	revIsolatedTP := writeTranscriptForRoleTest(t, revIsolated)
	if role := hook.DetectRole(hook.Payload{Cwd: auto.ReviewWorktreePath(42, 99), TranscriptPath: revIsolatedTP}); role != hook.RoleReviewIsolated {
		t.Fatalf("expected RoleReviewIsolated, got %q", role)
	}
	if role := hook.DetectRole(hook.Payload{Cwd: auto.ReviewWorktreePath(42, 99)}); role != hook.RoleReviewIsolated {
		t.Fatalf("expected RoleReviewIsolated via cwd fallback, got %q", role)
	}
}

func runGitReal(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func setupRealTempGitRepo(t *testing.T) (mainRepo string, bareOrigin string, cfg *shared.Config) {
	t.Helper()
	base := t.TempDir()
	bareOrigin = filepath.Join(base, "origin.git")
	if err := os.MkdirAll(bareOrigin, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitReal(t, bareOrigin, "init", "--bare")

	seedRepo := filepath.Join(base, "seed")
	if err := os.MkdirAll(seedRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitReal(t, seedRepo, "init")
	runGitReal(t, seedRepo, "config", "user.name", "Test User")
	runGitReal(t, seedRepo, "config", "user.email", "test@example.com")
	runGitReal(t, seedRepo, "checkout", "-B", "dev")
	if err := os.WriteFile(filepath.Join(seedRepo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReal(t, seedRepo, "add", "README.md")
	runGitReal(t, seedRepo, "commit", "-m", "init dev")
	runGitReal(t, seedRepo, "remote", "add", "origin", bareOrigin)
	runGitReal(t, seedRepo, "push", "-u", "origin", "dev")
	runGitReal(t, bareOrigin, "symbolic-ref", "HEAD", "refs/heads/dev")

	mainRepo = filepath.Join(base, "main")
	runGitReal(t, base, "clone", "-b", "dev", bareOrigin, mainRepo)
	runGitReal(t, mainRepo, "config", "user.name", "Test User")
	runGitReal(t, mainRepo, "config", "user.email", "test@example.com")

	for _, role := range []string{"implement", "review", "manage"} {
		roleDir := filepath.Join(mainRepo, ".agents", "skills", "andon-"+role)
		if err := os.MkdirAll(roleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roleDir, "SKILL.md"), []byte("# Role "+role+"\nGuide"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg = &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR: shared.PRConfig{
			TargetBranch: "dev",
			RequiredKeys: append([]string(nil), shared.DefaultPRRequiredKeys...),
		},
		Issue: shared.IssueConfig{
			RequiredKeys: append([]string(nil), shared.DefaultIssueRequiredKeys...),
		},
	}
	return mainRepo, bareOrigin, cfg
}

func TestAuto_RealGitWorktreeLifecycleImplementFixAndClose(t *testing.T) {
	mainRepo, bareOrigin, cfg := setupRealTempGitRepo(t)
	ctx := context.Background()

	const issueNum = 95301
	const staleIssueNum = 95302
	wtPath := auto.ImplWorktreePath(issueNum)
	staleWTPath := auto.ImplWorktreePath(staleIssueNum)
	t.Cleanup(func() {
		_, _, _ = shared.RunCommand(context.Background(), mainRepo, "git", "worktree", "remove", "--force", wtPath)
		_, _, _ = shared.RunCommand(context.Background(), mainRepo, "git", "worktree", "prune")
		_ = os.RemoveAll(wtPath)
		_ = os.RemoveAll(staleWTPath)
	})

	// 1. PrepareImplementWorktree creates external worktree on feat/issue-95301 without touching mainRepo.
	logs := &auto.LogBuffer{}
	gotWT, err := auto.PrepareImplementWorktree(ctx, cfg, issueNum, logs)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	if gotWT != wtPath {
		t.Fatalf("PrepareImplementWorktree path = %q, want %q", gotWT, wtPath)
	}
	if cur := runGitReal(t, wtPath, "branch", "--show-current"); cur != "feat/issue-95301" {
		t.Fatalf("expected worktree branch feat/issue-95301, got %q", cur)
	}
	if mainBranch := runGitReal(t, mainRepo, "branch", "--show-current"); mainBranch != "dev" {
		t.Fatalf("mainRepo branch mutated! got %q, want dev", mainBranch)
	}
	if role := hook.DetectRole(hook.Payload{Cwd: wtPath}); role != hook.RoleImplement {
		t.Fatalf("expected RoleImplement from worktree cwd, got %q", role)
	}

	// 2. Calling PrepareImplementWorktree again reuses the existing registered worktree cleanly.
	reuseLogs := &auto.LogBuffer{}
	gotWT2, err := auto.PrepareImplementWorktree(ctx, cfg, issueNum, reuseLogs)
	if err != nil || gotWT2 != wtPath {
		t.Fatalf("PrepareImplementWorktree reuse failed: path=%q err=%v", gotWT2, err)
	}
	if !strings.Contains(strings.Join(reuseLogs.Lines(), "\n"), "Reusing isolated worktree") {
		t.Fatalf("expected reuse log entry, got:\n%s", strings.Join(reuseLogs.Lines(), "\n"))
	}

	// 3. Stale non-worktree directory blocking path returns actionable error without deleting sentinel file.
	if err := os.MkdirAll(staleWTPath, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(staleWTPath, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("preserve"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := auto.PrepareImplementWorktree(ctx, cfg, staleIssueNum, logs); err == nil || !strings.Contains(err.Error(), "not a registered git worktree") {
		t.Fatalf("expected non-worktree path conflict error, got: %v", err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("expected stale directory sentinel file to remain untouched, got: %v", err)
	}

	// 4. StageFix: push a PR branch `fix/custom-95301` to origin and verify PrepareFixWorktree switches & fast-forwards.
	pusher := filepath.Join(t.TempDir(), "pusher")
	runGitReal(t, filepath.Dir(pusher), "clone", "-b", "dev", bareOrigin, pusher)
	runGitReal(t, pusher, "config", "user.name", "Pusher")
	runGitReal(t, pusher, "config", "user.email", "pusher@example.com")
	runGitReal(t, pusher, "checkout", "-b", "fix/custom-95301")
	if err := os.WriteFile(filepath.Join(pusher, "fix.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReal(t, pusher, "add", "fix.txt")
	runGitReal(t, pusher, "commit", "-m", "fix v1")
	runGitReal(t, pusher, "push", "-u", "origin", "fix/custom-95301")
	wantFixOID := runGitReal(t, pusher, "rev-parse", "HEAD")

	fixLogs := &auto.LogBuffer{}
	fixWT, err := auto.PrepareFixWorktree(ctx, cfg, auto.BoardItem{
		IssueNumber: issueNum,
		PRNumber:    501,
		PRHeadRef:   "fix/custom-95301",
		Stage:       auto.StageFix,
	}, fixLogs)
	if err != nil {
		t.Fatalf("PrepareFixWorktree failed: %v", err)
	}
	if fixWT != wtPath {
		t.Fatalf("PrepareFixWorktree path = %q, want %q", fixWT, wtPath)
	}
	if cur := runGitReal(t, wtPath, "branch", "--show-current"); cur != "fix/custom-95301" {
		t.Fatalf("expected fix worktree on fix/custom-95301, got %q", cur)
	}
	if gotOID := runGitReal(t, wtPath, "rev-parse", "HEAD"); gotOID != wantFixOID {
		t.Fatalf("expected fix worktree HEAD %s, got %s", wantFixOID, gotOID)
	}
	if mainBranch := runGitReal(t, mainRepo, "branch", "--show-current"); mainBranch != "dev" {
		t.Fatalf("mainRepo branch mutated during StageFix! got %q", mainBranch)
	}

	// Push v2 to origin/fix/custom-95301 and verify PrepareFixWorktree fast-forwards existing clean worktree.
	if err := os.WriteFile(filepath.Join(pusher, "fix.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitReal(t, pusher, "add", "fix.txt")
	runGitReal(t, pusher, "commit", "-m", "fix v2")
	runGitReal(t, pusher, "push", "origin", "fix/custom-95301")
	wantFixOID2 := runGitReal(t, pusher, "rev-parse", "HEAD")

	if _, err := auto.PrepareFixWorktree(ctx, cfg, auto.BoardItem{
		IssueNumber: issueNum,
		PRNumber:    501,
		PRHeadRef:   "fix/custom-95301",
		Stage:       auto.StageFix,
	}, fixLogs); err != nil {
		t.Fatalf("PrepareFixWorktree fast-forward failed: %v", err)
	}
	if gotOID2 := runGitReal(t, wtPath, "rev-parse", "HEAD"); gotOID2 != wantFixOID2 {
		t.Fatalf("expected fast-forwarded HEAD %s, got %s", wantFixOID2, gotOID2)
	}

	// Dirty worktree refuses switching to a different branch without losing uncommitted edits.
	if err := os.WriteFile(filepath.Join(wtPath, "dirty.txt"), []byte("uncommitted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := auto.PrepareFixWorktree(ctx, cfg, auto.BoardItem{
		IssueNumber: issueNum,
		PRNumber:    501,
		PRHeadRef:   "feat/issue-95301",
		Stage:       auto.StageFix,
	}, fixLogs); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("expected dirty worktree switch guard error, got: %v", err)
	}

	// 5. StageClose cleanup removes the isolated worktree cleanly.
	auto.RemoveWorktreeForBranch(ctx, cfg.RepoRoot, "fix/custom-95301")
	if _, err := os.Stat(wtPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected RemoveWorktreeForBranch to remove %s, stat err=%v", wtPath, err)
	}
	if wtList := runGitReal(t, mainRepo, "worktree", "list", "--porcelain"); strings.Contains(wtList, "issue-95301-impl") {
		t.Fatalf("expected pruned worktree list, still saw issue-95301-impl:\n%s", wtList)
	}

	// 6. Fresh PrepareFixWorktree when external worktree does not exist yet creates it from origin/<PRHeadRef>.
	if _, err := auto.PrepareFixWorktree(ctx, cfg, auto.BoardItem{
		IssueNumber: issueNum,
		PRNumber:    501,
		PRHeadRef:   "fix/custom-95301",
		Stage:       auto.StageFix,
	}, fixLogs); err != nil {
		t.Fatalf("fresh PrepareFixWorktree failed: %v", err)
	}
	if gotOID := runGitReal(t, wtPath, "rev-parse", "HEAD"); gotOID != wantFixOID2 {
		t.Fatalf("expected fresh fix worktree at %s, got %s", wantFixOID2, gotOID)
	}
}

func TestAuto_DirectExecuteItemImplementFixAndWorktreeSetup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh agent stub")
	}

	mainRepo, _, cfg := setupRealTempGitRepo(t)
	cfg.Worktree.CloneDirs = []string{"vendor_cache"}

	const issueNum = 95303
	wtPath := auto.ImplWorktreePath(issueNum)
	t.Cleanup(func() {
		_, _, _ = shared.RunCommand(context.Background(), mainRepo, "git", "worktree", "remove", "--force", wtPath)
		_, _, _ = shared.RunCommand(context.Background(), mainRepo, "git", "worktree", "prune")
		_ = os.RemoveAll(wtPath)
	})

	// Put a fake `andon` binary on PATH so maybeRunWorktreeSetup resolves and invokes it via shared.RunCommand.
	binDir := t.TempDir()
	fakeAndon := filepath.Join(binDir, "andon")
	if err := os.WriteFile(fakeAndon, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	validIssueBody := "```yaml\\nscope: [source/auto]\\ninvariants: [stateless]\\nnon_goals: [none]\\nacceptance: [pass]\\n```\\nGoal details"
	validPRBody := "```yaml\\nissue: \\\"#95303\\\"\\ndeviations: none\\nevidence: [make test]\\n```"

	var setupCalls int
	var setupDir string
	restore := shared.SetCommandExecutor(func(ctx context.Context, dir, stdin, name string, args ...string) (string, string, error) {
		if name == "git" {
			cmd := exec.CommandContext(ctx, "git", args...)
			if dir != "" {
				cmd.Dir = dir
			}
			var stdoutBuf, stderrBuf bytes.Buffer
			cmd.Stdout = &stdoutBuf
			cmd.Stderr = &stderrBuf
			err := cmd.Run()
			return strings.TrimSpace(stdoutBuf.String()), strings.TrimSpace(stderrBuf.String()), err
		}
		if filepath.Base(name) == "andon" && len(args) >= 2 && args[0] == "worktree" && args[1] == "setup" {
			setupCalls++
			setupDir = dir
			return "", "", nil
		}
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmdStr, "gh issue view 95303 "):
			return `{"number":95303,"title":"Direct execute test","body":"` + validIssueBody + `","url":"https://github.com/o/r/issues/95303","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 777 "):
			return `{"number":777,"title":"PR 777","body":"` + validPRBody + `","url":"https://github.com/o/r/pull/777","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-95303","headRefOid":"feedbeef","reviews":[{"state":"CHANGES_REQUESTED","body":"## Verdict: REQUEST_CHANGES\nFix blocker X","submittedAt":"2026-12-05T00:00:00Z","commit":{"oid":"1111aaaa"}}],"comments":[],"statusCheckRollup":[{"name":"go-test","status":"COMPLETED","conclusion":"FAILURE"}]}`, "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore()

	captureDir := t.TempDir()
	agentStub := auto.AgentSpec{
		Name: "sh",
		Args: []string{"-c", fmt.Sprintf(`pwd > %s/cwd.txt; cat > %s/prompt.txt`, captureDir, captureDir)},
	}

	// 1. ExecuteItem(StageImplement): creates worktree, runs `andon worktree setup`, spawns worker in worktree with # Task: Implement Issue #95303.
	implLogs := &auto.LogBuffer{}
	if err := auto.ExecuteItem(context.Background(), cfg, agentStub, auto.BoardItem{
		IssueNumber: issueNum,
		IssueTitle:  "Direct execute test",
		Stage:       auto.StageImplement,
	}, true, implLogs); err != nil {
		t.Fatalf("ExecuteItem(StageImplement) failed: %v", err)
	}
	if setupCalls != 1 {
		t.Fatalf("expected 1 worktree setup invocation, got %d", setupCalls)
	}
	if gotSetup, err := filepath.EvalSymlinks(setupDir); err != nil {
		t.Fatal(err)
	} else if wantWT, err := filepath.EvalSymlinks(wtPath); err != nil || gotSetup != wantWT {
		t.Fatalf("worktree setup dir = %q, want %q", setupDir, wtPath)
	}
	cwdBytes, err := os.ReadFile(filepath.Join(captureDir, "cwd.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gotCwd, _ := filepath.EvalSymlinks(strings.TrimSpace(string(cwdBytes)))
	wantWT, _ := filepath.EvalSymlinks(wtPath)
	if gotCwd != wantWT {
		t.Fatalf("StageImplement worker cwd = %q, want %q", gotCwd, wantWT)
	}
	implPromptBytes, err := os.ReadFile(filepath.Join(captureDir, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(implPromptBytes), "# Task: Implement Issue #95303\n") {
		t.Fatalf("expected direct implement packet, got:\n%s", string(implPromptBytes))
	}

	// 2. ExecuteItem(StageFix): reuses/attaches PR branch in worktree and delivers fix packet with REQUEST_CHANGES + failing CI.
	fixLogs := &auto.LogBuffer{}
	if err := auto.ExecuteItem(context.Background(), cfg, agentStub, auto.BoardItem{
		IssueNumber: issueNum,
		IssueTitle:  "Direct execute test",
		PRNumber:    777,
		PRHeadRef:   "feat/issue-95303",
		PRHeadOID:   "feedbeef",
		Stage:       auto.StageFix,
	}, true, fixLogs); err != nil {
		t.Fatalf("ExecuteItem(StageFix) failed: %v", err)
	}
	fixPromptBytes, err := os.ReadFile(filepath.Join(captureDir, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	fixPrompt := string(fixPromptBytes)
	if !strings.HasPrefix(fixPrompt, "# Task: Implement Issue #95303\n") || !strings.Contains(fixPrompt, "Fix blocker X") || !strings.Contains(fixPrompt, "go-test(FAILURE)") {
		t.Fatalf("unexpected fix prompt:\n%s", fixPrompt)
	}

	// 3. ExecuteItem(StageReview): runs directly in cfg.RepoRoot with # Task: Review PR #777 packet.
	revLogs := &auto.LogBuffer{}
	if err := auto.ExecuteItem(context.Background(), cfg, agentStub, auto.BoardItem{
		IssueNumber: issueNum,
		IssueTitle:  "Direct execute test",
		PRNumber:    777,
		PRHeadRef:   "feat/issue-95303",
		PRHeadOID:   "feedbeef",
		Stage:       auto.StageReview,
	}, true, revLogs); err != nil {
		t.Fatalf("ExecuteItem(StageReview) failed: %v", err)
	}
	revCwdBytes, err := os.ReadFile(filepath.Join(captureDir, "cwd.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gotRevCwd, _ := filepath.EvalSymlinks(strings.TrimSpace(string(revCwdBytes)))
	wantRepo, _ := filepath.EvalSymlinks(mainRepo)
	if gotRevCwd != wantRepo {
		t.Fatalf("StageReview worker cwd = %q, want mainRepo %q", gotRevCwd, wantRepo)
	}
	revPromptBytes, err := os.ReadFile(filepath.Join(captureDir, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	revPrompt := string(revPromptBytes)
	if !strings.HasPrefix(revPrompt, "# Task: Review PR #777 for Issue #95303\n") || !strings.Contains(revPrompt, "- Workspace Mode: readonly") {
		t.Fatalf("unexpected review prompt:\n%s", revPrompt)
	}
}

func TestAuto_WorktreePropagatesGitignoredHookConfigsNoTrackAndSupersededFixPacket(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	originDir := filepath.Join(tmp, "origin.git")
	mainRepo := filepath.Join(tmp, "repo")
	worktreeTmp := filepath.Join(tmp, "wt-tmp")
	if err := os.MkdirAll(worktreeTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", worktreeTmp)
	t.Setenv("TMP", worktreeTmp)
	t.Setenv("TEMP", worktreeTmp)

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Andon Test",
			"GIT_AUTHOR_EMAIL=andon@example.com",
			"GIT_COMMITTER_NAME=Andon Test",
			"GIT_COMMITTER_EMAIL=andon@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit(tmp, "init", "--bare", originDir)
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "init", "-b", "dev")
	runGit(mainRepo, "remote", "add", "origin", originDir)
	if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte(".agents/hooks.json\n.claude/settings.local.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", ".gitignore", "README.md")
	runGit(mainRepo, "commit", "-m", "initial")
	runGit(mainRepo, "push", "-u", "origin", "dev")

	// Create gitignored hook configs and one non-ignored hook config in main repo.
	if err := os.MkdirAll(filepath.Join(mainRepo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainRepo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooksV1 := `{"hooks":{"PreToolUse":[{"command":"andon hook pre-tool-use"}]}}`
	claudeLocal := `{"hooks":{"PreToolUse":[]}}`
	claudeUntracked := `{"unignored":true}`
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(hooksV1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".claude", "settings.local.json"), []byte(claudeLocal), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".claude", "settings.json"), []byte(claudeUntracked), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	// 1. PrepareImplementWorktree propagates gitignored hook configs, skips non-ignored ones,
	//    keeps worktree git status clean, and creates branch with --no-track.
	logs := &auto.LogBuffer{}
	wtPath, err := auto.PrepareImplementWorktree(ctx, cfg, 95309, logs)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	defer auto.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-95309")

	gotHooks, err := os.ReadFile(filepath.Join(wtPath, ".agents", "hooks.json"))
	if err != nil || string(gotHooks) != hooksV1 {
		t.Fatalf("expected .agents/hooks.json propagated, got %q (err=%v)", string(gotHooks), err)
	}
	gotLocal, err := os.ReadFile(filepath.Join(wtPath, ".claude", "settings.local.json"))
	if err != nil || string(gotLocal) != claudeLocal {
		t.Fatalf("expected .claude/settings.local.json propagated, got %q (err=%v)", string(gotLocal), err)
	}
	if _, err := os.Stat(filepath.Join(wtPath, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expected non-ignored .claude/settings.json NOT to be copied, stat err=%v", err)
	}
	if status := runGit(wtPath, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean worktree after hook config propagation, got:\n%s", status)
	}
	if !strings.Contains(strings.Join(logs.Lines(), "\n"), "not gitignored") {
		t.Fatalf("expected warning for non-ignored .claude/settings.json, logs:\n%s", strings.Join(logs.Lines(), "\n"))
	}
	// Verify --no-track: new branch must not track origin/dev.
	trackCmd := exec.Command("git", "config", "--get", "branch.feat/issue-95309.merge")
	trackCmd.Dir = mainRepo
	if out, err := trackCmd.CombinedOutput(); err == nil && strings.TrimSpace(string(out)) != "" {
		t.Fatalf("expected --no-track on new feature branch, but got tracking merge=%q", strings.TrimSpace(string(out)))
	}

	// 2. Reusing the worktree refreshes updated hook config contents cleanly.
	hooksV2 := `{"hooks":{"PreToolUse":[{"command":"/usr/local/bin/andon hook pre-tool-use"}]}}`
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(hooksV2), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := auto.PrepareImplementWorktree(ctx, cfg, 95309, logs); err != nil {
		t.Fatalf("PrepareImplementWorktree reuse failed: %v", err)
	}
	gotHooks2, err := os.ReadFile(filepath.Join(wtPath, ".agents", "hooks.json"))
	if err != nil || string(gotHooks2) != hooksV2 {
		t.Fatalf("expected updated .agents/hooks.json on reuse, got %q (err=%v)", string(gotHooks2), err)
	}

	// 3. PrepareFixWorktree also propagates hook configs on a fresh worktree.
	runGit(wtPath, "push", "-u", "origin", "feat/issue-95309")
	auto.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-95309")
	fixLogs := &auto.LogBuffer{}
	fixWT, err := auto.PrepareFixWorktree(ctx, cfg, auto.BoardItem{
		IssueNumber: 95309,
		PRNumber:    888,
		PRHeadRef:   "feat/issue-95309",
	}, fixLogs)
	if err != nil {
		t.Fatalf("PrepareFixWorktree failed: %v", err)
	}
	gotFixHooks, err := os.ReadFile(filepath.Join(fixWT, ".agents", "hooks.json"))
	if err != nil || string(gotFixHooks) != hooksV2 {
		t.Fatalf("expected .agents/hooks.json propagated in fix worktree, got %q (err=%v)", string(gotFixHooks), err)
	}
	if status := runGit(fixWT, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean fix worktree after hook propagation, got:\n%s", status)
	}

	// 4. BuildFixPacket omits superseded REQUEST_CHANGES when latest verdict is APPROVE (CI-only failure).
	issueJSON := `{"number":95309,"title":"Superseded test","body":"` + "```yaml\\nscope: [source/auto]\\ninvariants: [i]\\nnon_goals: [n]\\nacceptance: [a]\\n```" + `","url":"https://github.com/o/r/issues/95309","state":"OPEN","labels":[]}`
	prJSON := `{"number":888,"title":"PR 888","body":"` + "```yaml\\nissue: \\\"#95309\\\"\\ndeviations: none\\nevidence: [ok]\\n```" + `","url":"https://github.com/o/r/pull/888","state":"OPEN","headRefName":"feat/issue-95309","headRefOid":"cccc3333","baseRefName":"dev","reviews":[{"body":"OLD BLOCKER\n\n## Verdict: ` + "`REQUEST_CHANGES`" + `","submittedAt":"2026-01-01T00:00:00Z","commit":{"oid":"aaaa1111"}},{"body":"LGTM\n\n## Verdict: ` + "`APPROVE`" + `","submittedAt":"2026-01-02T00:00:00Z","commit":{"oid":"cccc3333"}}],"comments":[],"statusCheckRollup":[{"name":"Vet & Test","status":"COMPLETED","conclusion":"FAILURE"}]}`
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "view" {
			return issueJSON, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
			return prJSON, "", nil
		}
		return "", "", fmt.Errorf("unexpected mock command: %s %v", name, args)
	})
	defer restore()
	fixPacket, err := auto.BuildFixPacket(ctx, cfg, auto.BoardItem{
		IssueNumber: 95309,
		PRNumber:    888,
		PRHeadRef:   "feat/issue-95309",
		PRHeadOID:   "cccc3333",
	})
	if err != nil {
		t.Fatalf("BuildFixPacket failed: %v", err)
	}
	if strings.Contains(fixPacket, "OLD BLOCKER") || strings.Contains(fixPacket, "## Latest REQUEST_CHANGES Review") {
		t.Fatalf("expected superseded REQUEST_CHANGES to be omitted when latest verdict is APPROVE:\n%s", fixPacket)
	}
	if !strings.Contains(fixPacket, "## Failing CI Checks") {
		t.Fatalf("expected failing CI checks section in fix packet:\n%s", fixPacket)
	}
}

func TestAuto_IdleStallWatchdogAndActivityRenewal(t *testing.T) {
	cfg := &shared.Config{
		RepoRoot: t.TempDir(),
		Branches: shared.BranchesConfig{Dev: "dev"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	drainBoardCmds := func(m *auto.BoardModel, cmd tea.Cmd) []string {
		var views []string
		queue := []tea.Cmd{cmd}
		for steps := 0; len(queue) > 0 && steps < 20; steps++ {
			cur := queue[0]
			queue = queue[1:]
			if cur == nil {
				continue
			}
			ch := make(chan tea.Msg, 1)
			go func(c tea.Cmd) { ch <- c() }(cur)
			var msg tea.Msg
			select {
			case msg = <-ch:
			case <-time.After(500 * time.Millisecond):
				continue
			}
			if msg == nil {
				continue
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				queue = append(queue, batch...)
				continue
			}
			if strings.Contains(fmt.Sprintf("%T", msg), "TickMsg") {
				continue
			}
			_, next := m.Update(msg)
			views = append(views, stripANSIForTest(m.View()))
			if next != nil {
				queue = append(queue, next)
			}
		}
		return views
	}

	initAndStart := func(opts auto.BoardOptions) (*auto.BoardModel, []string) {
		opts.Config = cfg
		opts.Agent = auto.AgentSpec{Name: "fake-agent"}
		opts.MaxParallel = 1
		opts.MaxRounds = 2
		opts.CheckBranchFn = func(_ context.Context, _, _ string) auto.BranchCheck {
			return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
		}
		m := auto.NewBoardModel(context.Background(), opts)
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		views := drainBoardCmds(m, startCmd)
		return m, views
	}

	t.Run("silent_worker_triggers_idle_stall", func(t *testing.T) {
		var runs atomic.Int32
		start := time.Now()
		m, views := initAndStart(auto.BoardOptions{
			StageTimeout: 5 * time.Second,
			IdleTimeout:  45 * time.Millisecond,
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 101, IssueTitle: "Silent hung worker", Stage: auto.StageImplement, Scope: []string{"source/a"}},
					},
				}, nil
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				runs.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		})
		elapsed := time.Since(start)
		if elapsed > 2*time.Second {
			t.Fatalf("expected idle stall watchdog to terminate promptly well before 5s ceiling, took %v", elapsed)
		}
		if runs.Load() != 1 {
			t.Fatalf("expected worker to run once, got %d", runs.Load())
		}
		allViews := strings.Join(views, "\n")
		if !strings.Contains(allViews, "stalled (no activity for 45ms)") {
			t.Fatalf("expected distinct idle-stall error in board status view, got:\n%s", allViews)
		}
		if !strings.Contains(stripANSIForTest(m.View()), "blocked") {
			t.Fatalf("expected #101 card to remain blocked:\n%s", stripANSIForTest(m.View()))
		}
		_, _ = m.Update(tea.MouseMsg{X: 15, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		modalView := stripANSIForTest(m.View())
		if !strings.Contains(modalView, "[watchdog] stage implement stalled with no output for 45ms; worker terminated") {
			t.Fatalf("expected [watchdog] idle-stall log entry in modal:\n%s", modalView)
		}
	})

	t.Run("streaming_worker_survives_past_idle_timeout", func(t *testing.T) {
		var done atomic.Bool
		m, _ := initAndStart(auto.BoardOptions{
			StageTimeout: 2 * time.Second,
			IdleTimeout:  55 * time.Millisecond,
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				if done.Load() {
					return &auto.Snapshot{RefreshedAt: time.Now()}, nil
				}
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 102, IssueTitle: "Streaming worker", Stage: auto.StageImplement, Scope: []string{"source/b"}},
					},
				}, nil
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
				for i := 0; i < 8; i++ {
					select {
					case <-ctx.Done():
						return fmt.Errorf("unexpected cancellation at step %d: %w", i, ctx.Err())
					case <-time.After(20 * time.Millisecond):
						if i%2 == 0 {
							logs.Append(fmt.Sprintf("progress %d", i))
						} else {
							logs.TouchActivity()
						}
					}
				}
				done.Store(true)
				return nil
			},
		})
		if !done.Load() {
			t.Fatalf("expected streaming worker to complete cleanly past idleTimeout; view:\n%s", stripANSIForTest(m.View()))
		}
		view := stripANSIForTest(m.View())
		if strings.Contains(view, "stalled") || strings.Contains(view, "timed out") {
			t.Fatalf("expected zero watchdog errors for actively streaming worker:\n%s", view)
		}
	})

	t.Run("subagent_transcript_growth_renews_liveness", func(t *testing.T) {
		brainRoot := t.TempDir()
		convID := "12345678-1234-1234-1234-1234567890ab"
		transcriptPath := filepath.Join(brainRoot, convID, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcriptPath, []byte("{\"type\":\"USER_INPUT\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var done atomic.Bool
		m, _ := initAndStart(auto.BoardOptions{
			StageTimeout:      2 * time.Second,
			IdleTimeout:       60 * time.Millisecond,
			SubagentBrainRoot: brainRoot,
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				if done.Load() {
					return &auto.Snapshot{RefreshedAt: time.Now()}, nil
				}
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 103, IssueTitle: "Subagent active worker", Stage: auto.StageImplement, Scope: []string{"source/c"}},
					},
				}, nil
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
				logs.AddSubagent(convID, "Implementer")
				for i := 0; i < 8; i++ {
					select {
					case <-ctx.Done():
						return fmt.Errorf("unexpected subagent idle cancellation at step %d: %w", i, ctx.Err())
					case <-time.After(22 * time.Millisecond):
						f, err := os.OpenFile(transcriptPath, os.O_APPEND|os.O_WRONLY, 0o644)
						if err != nil {
							return err
						}
						_, _ = fmt.Fprintf(f, "{\"type\":\"PLANNER_RESPONSE\",\"step\":%d}\n", i)
						_ = f.Close()
					}
				}
				done.Store(true)
				return nil
			},
		})
		if !done.Load() {
			t.Fatalf("expected worker with active subagent transcript to survive past idleTimeout; view:\n%s", stripANSIForTest(m.View()))
		}
	})

	t.Run("active_worker_bounded_by_wall_clock_ceiling", func(t *testing.T) {
		var runs atomic.Int32
		m, views := initAndStart(auto.BoardOptions{
			StageTimeout: 90 * time.Millisecond,
			IdleTimeout:  50 * time.Millisecond,
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 104, IssueTitle: "Runaway streaming worker", Stage: auto.StageImplement, Scope: []string{"source/d"}},
					},
				}, nil
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
				runs.Add(1)
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-ticker.C:
						logs.Append("still working...")
					}
				}
			},
		})
		if runs.Load() != 1 {
			t.Fatalf("expected runaway worker to run once, got %d", runs.Load())
		}
		allViews := strings.Join(views, "\n")
		if !strings.Contains(allViews, "stage implement timed out after 90ms") {
			t.Fatalf("expected wall-clock timeout error for runaway active worker, got:\n%s", allViews)
		}
		_, _ = m.Update(tea.MouseMsg{X: 15, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		modalView := stripANSIForTest(m.View())
		if !strings.Contains(modalView, "[watchdog] stage implement reached wall-clock limit 90ms; worker terminated") {
			t.Fatalf("expected [watchdog] wall-clock limit log entry in modal:\n%s", modalView)
		}
	})

	t.Run("stage_close_skips_idle_watchdog", func(t *testing.T) {
		var closed atomic.Bool
		m, _ := initAndStart(auto.BoardOptions{
			AutoClose:    true,
			StageTimeout: 500 * time.Millisecond,
			IdleTimeout:  30 * time.Millisecond,
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				if closed.Load() {
					return &auto.Snapshot{RefreshedAt: time.Now()}, nil
				}
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 105, PRNumber: 205, IssueTitle: "Close item", Stage: auto.StageClose, Scope: []string{"source/e"}},
					},
				}, nil
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(75 * time.Millisecond):
					closed.Store(true)
					return nil
				}
			},
		})
		if !closed.Load() {
			t.Fatalf("expected StageClose to ignore idle watchdog and finish cleanly; view:\n%s", stripANSIForTest(m.View()))
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("subprocess_partial_stdout_renews_liveness", func(t *testing.T) {
			var finished atomic.Bool
			subCfg := &shared.Config{
				RepoRoot: t.TempDir(),
				Branches: shared.BranchesConfig{Dev: "dev"},
				PR:       shared.PRConfig{TargetBranch: "dev"},
			}
			issueJSON := `{"number":106,"title":"Partial stdout subprocess","body":"` + "```yaml\\nscope: [source/f]\\ninvariants: [i]\\nnon_goals: [n]\\nacceptance: [a]\\n```" + `","url":"https://gh/i/106","state":"OPEN","labels":[]}`
			prJSON := `{"number":206,"title":"PR 206","body":"` + "```yaml\\nissue: \\\"#106\\\"\\ndeviations: none\\nevidence: [ok]\\n```" + `","url":"https://gh/p/206","state":"OPEN","isDraft":false,"headRefName":"feat/issue-106","headRefOid":"aaaa1111","baseRefName":"dev","reviews":[],"comments":[],"statusCheckRollup":[]}`
			restoreExec := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
				if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "view" {
					return issueJSON, "", nil
				}
				if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
					return prJSON, "", nil
				}
				return "", "", fmt.Errorf("unexpected mock command: %s %v", name, args)
			})
			defer restoreExec()
			m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
				Config:        subCfg,
				Agent:         auto.AgentSpec{Name: "sh", Args: []string{"-c", "cat >/dev/null; printf a; sleep 0.03; printf b; sleep 0.03; printf c; sleep 0.03; echo done"}},
				ExplicitAgent: "sh",
				MaxParallel:   1,
				MaxRounds:     2,
				StageTimeout:  2 * time.Second,
				IdleTimeout:   70 * time.Millisecond,
				CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
					return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
				},
				ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
					if finished.Load() {
						return &auto.Snapshot{RefreshedAt: time.Now()}, nil
					}
					return &auto.Snapshot{
						RefreshedAt: time.Now(),
						Items: []auto.BoardItem{
							{IssueNumber: 106, IssueTitle: "Partial stdout subprocess", PRNumber: 206, PRHeadRef: "feat/issue-106", PRHeadOID: "aaaa1111", Stage: auto.StageReview, Scope: []string{"source/f"}},
						},
					}, nil
				},
				ExecFn: func(ctx context.Context, c *shared.Config, a auto.AgentSpec, it auto.BoardItem, ac bool, l *auto.LogBuffer) error {
					err := auto.ExecuteItem(ctx, c, a, it, ac, l)
					if err == nil {
						finished.Store(true)
					}
					return err
				},
			})
			_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
			if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
				_, _ = m.Update(bm[0]())
			}
			_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
			drainBoardCmds(m, startCmd)
			if !finished.Load() {
				t.Fatalf("expected partial non-newline subprocess output to keep idle watchdog alive; view:\n%s", stripANSIForTest(m.View()))
			}
		})
	}
}

func TestAuto_StageTimeoutPrecedenceAndCLIFlags(t *testing.T) {
	// 1. Verify CLI flag registration and validation bounds.
	cmd := cli.NewAutoCommand()
	if f := cmd.Flags().Lookup("idle-timeout"); f == nil || f.DefValue != auto.DefaultIdleTimeout.String() {
		t.Fatalf("expected --idle-timeout flag with default %s, got %+v", auto.DefaultIdleTimeout, f)
	}
	if f := cmd.Flags().Lookup("stage-timeout"); f == nil || f.DefValue != auto.DefaultStageTimeout.String() {
		t.Fatalf("expected --stage-timeout flag with default %s, got %+v", auto.DefaultStageTimeout, f)
	}

	badIdle := cli.NewAutoCommand()
	badIdle.SetArgs([]string{"--idle-timeout", "29s", "--demo"})
	if err := badIdle.Execute(); err == nil || !strings.Contains(err.Error(), "--idle-timeout must be >= 30s") {
		t.Fatalf("expected --idle-timeout 29s to fail validation, got %v", err)
	}

	badStage := cli.NewAutoCommand()
	badStage.SetArgs([]string{"--stage-timeout", "59s", "--demo"})
	if err := badStage.Execute(); err == nil || !strings.Contains(err.Error(), "--stage-timeout must be >= 1m") {
		t.Fatalf("expected --stage-timeout 59s to fail validation, got %v", err)
	}

	// 2. Verify effectiveStageTimeout precedence across defaults, global stageTimeout,
	//    per-stage config, and explicit CLI override via live ExecFn context deadlines.
	captureDeadlines := func(t *testing.T, opts auto.BoardOptions, items []auto.BoardItem) map[auto.Stage]time.Duration {
		t.Helper()
		var mu sync.Mutex
		got := make(map[auto.Stage]time.Duration)
		var done atomic.Bool

		opts.Agent = auto.AgentSpec{Name: "fake-agent"}
		opts.MaxParallel = 4
		opts.AutoClose = true
		opts.CheckBranchFn = func(_ context.Context, _, _ string) auto.BranchCheck {
			return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
		}
		opts.ScanFn = func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			if done.Load() {
				return &auto.Snapshot{RefreshedAt: time.Now()}, nil
			}
			return &auto.Snapshot{RefreshedAt: time.Now(), Items: items}, nil
		}
		opts.ExecFn = func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			dl, ok := ctx.Deadline()
			if !ok {
				return fmt.Errorf("missing deadline for stage %s", item.Stage)
			}
			mu.Lock()
			got[item.Stage] = time.Until(dl)
			if len(got) == len(items) {
				done.Store(true)
			}
			mu.Unlock()
			return nil
		}

		m := auto.NewBoardModel(context.Background(), opts)
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		runCmdMessages(t, m, startCmd)
		return got
	}

	assertNear := func(t *testing.T, stage auto.Stage, got, want time.Duration) {
		t.Helper()
		diff := got - want
		if diff < 0 {
			diff = -diff
		}
		if diff > 10*time.Second {
			t.Fatalf("stage %s deadline=%v, want ~%v", stage, got, want)
		}
	}

	allStages := []auto.BoardItem{
		{IssueNumber: 1, IssueTitle: "Impl", Stage: auto.StageImplement, Scope: []string{"s/1"}},
		{IssueNumber: 2, PRNumber: 12, IssueTitle: "Fix", Stage: auto.StageFix, Scope: []string{"s/2"}},
		{IssueNumber: 3, PRNumber: 13, IssueTitle: "Review", Stage: auto.StageReview, Scope: []string{"s/3"}},
		{IssueNumber: 4, PRNumber: 14, IssueTitle: "Close", Stage: auto.StageClose, Scope: []string{"s/4"}},
	}

	t.Run("built_in_defaults", func(t *testing.T) {
		cfg := &shared.Config{
			RepoRoot: t.TempDir(),
			Branches: shared.BranchesConfig{Dev: "dev"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
		}
		got := captureDeadlines(t, auto.BoardOptions{Config: cfg}, allStages)
		assertNear(t, auto.StageImplement, got[auto.StageImplement], 25*time.Minute)
		assertNear(t, auto.StageFix, got[auto.StageFix], 15*time.Minute)
		assertNear(t, auto.StageReview, got[auto.StageReview], 10*time.Minute)
		assertNear(t, auto.StageClose, got[auto.StageClose], 5*time.Minute)
	})

	t.Run("global_stageTimeout_config", func(t *testing.T) {
		cfg := &shared.Config{
			RepoRoot: t.TempDir(),
			Branches: shared.BranchesConfig{Dev: "dev"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
			Auto:     shared.AutoConfig{StageTimeout: "18m"},
		}
		got := captureDeadlines(t, auto.BoardOptions{Config: cfg}, allStages)
		assertNear(t, auto.StageImplement, got[auto.StageImplement], 18*time.Minute)
		assertNear(t, auto.StageFix, got[auto.StageFix], 18*time.Minute)
		assertNear(t, auto.StageReview, got[auto.StageReview], 18*time.Minute)
		assertNear(t, auto.StageClose, got[auto.StageClose], 5*time.Minute)
	})

	t.Run("per_stage_config_overrides_global", func(t *testing.T) {
		cfg := &shared.Config{
			RepoRoot: t.TempDir(),
			Branches: shared.BranchesConfig{Dev: "dev"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
			Auto: shared.AutoConfig{
				StageTimeout: "18m",
				Stages: shared.AutoStagesConfig{
					Implement: shared.AgentRoleConfig{Timeout: "30m"},
					Review:    shared.AgentRoleConfig{Timeout: "12m"},
				},
			},
		}
		got := captureDeadlines(t, auto.BoardOptions{Config: cfg}, allStages)
		assertNear(t, auto.StageImplement, got[auto.StageImplement], 30*time.Minute)
		assertNear(t, auto.StageFix, got[auto.StageFix], 30*time.Minute)
		assertNear(t, auto.StageReview, got[auto.StageReview], 12*time.Minute)
		assertNear(t, auto.StageClose, got[auto.StageClose], 5*time.Minute)
	})

	t.Run("explicit_cli_overrides_per_stage_config", func(t *testing.T) {
		cfg := &shared.Config{
			RepoRoot: t.TempDir(),
			Branches: shared.BranchesConfig{Dev: "dev"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
			Auto: shared.AutoConfig{
				StageTimeout: "18m",
				Stages: shared.AutoStagesConfig{
					Implement: shared.AgentRoleConfig{Timeout: "30m"},
					Review:    shared.AgentRoleConfig{Timeout: "12m"},
				},
			},
		}
		got := captureDeadlines(t, auto.BoardOptions{
			Config:               cfg,
			StageTimeout:         7 * time.Minute,
			StageTimeoutExplicit: true,
		}, allStages)
		assertNear(t, auto.StageImplement, got[auto.StageImplement], 7*time.Minute)
		assertNear(t, auto.StageFix, got[auto.StageFix], 7*time.Minute)
		assertNear(t, auto.StageReview, got[auto.StageReview], 7*time.Minute)
		assertNear(t, auto.StageClose, got[auto.StageClose], 5*time.Minute)
	})
}

func TestAuto_GracefulTimeoutSIGTERMAndFastManualOff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGTERM/SIGKILL process-group semantics test")
	}

	_, cfg := setupTestRepo(t)
	restoreExec := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "view" {
			return fmt.Sprintf(`{"number":%s,"title":"SIGTERM test","body":"`+"```yaml\\nscope: [source/auto]\\ninvariants: [i]\\nnon_goals: [n]\\nacceptance: [a]\\n```"+`","url":"https://gh/i/%s","state":"OPEN","labels":[]}`, args[2], args[2]), "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "pr" && args[1] == "view" {
			issueRef := "5401"
			if args[2] == "6402" {
				issueRef = "5402"
			}
			return fmt.Sprintf(`{"number":%s,"title":"PR %s","body":"`+"```yaml\\nissue: \\\"#%s\\\"\\ndeviations: none\\nevidence: [ok]\\n```"+`","url":"https://gh/p/%s","state":"OPEN","isDraft":false,"headRefName":"feat/issue-%s","headRefOid":"aaaa1111","baseRefName":"dev","reviews":[],"comments":[],"statusCheckRollup":[]}`, args[2], args[2], issueRef, args[2], issueRef), "", nil
		}
		return "", "", fmt.Errorf("unexpected mock command: %s %v", name, args)
	})
	defer restoreExec()

	// 1. Watchdog timeout gives trapped SIGTERM process >3s (up to 15s default WaitDelay) to flush and exit cleanly.
	timeoutCtx, timeoutCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer timeoutCancel()
	timeoutLogs := &auto.LogBuffer{}
	startTimeout := time.Now()
	timeoutErr := auto.ExecuteItem(timeoutCtx, cfg, auto.AgentSpec{
		Name: "sh",
		Args: []string{"-c", "trap 'echo sigterm-caught; sleep 3.2; echo sigterm-flushed; exit 0' TERM; echo ready; while :; do sleep 0.05; done"},
	}, auto.BoardItem{
		IssueNumber: 5401,
		IssueTitle:  "Graceful SIGTERM flush",
		PRNumber:    6401,
		PRHeadRef:   "feat/issue-5401",
		PRHeadOID:   "aaaa1111",
		Stage:       auto.StageReview,
	}, false, timeoutLogs)
	timeoutElapsed := time.Since(startTimeout)
	if timeoutErr == nil {
		t.Fatalf("expected timed-out ExecuteItem to return context error")
	}
	joinedTimeout := strings.Join(timeoutLogs.Lines(), "\n")
	if !strings.Contains(joinedTimeout, "sigterm-caught") || !strings.Contains(joinedTimeout, "sigterm-flushed") {
		t.Fatalf("expected trapped process to catch SIGTERM and flush output before SIGKILL (took %v), got:\n%s", timeoutElapsed, joinedTimeout)
	}
	if timeoutElapsed > 8*time.Second {
		t.Fatalf("expected graceful SIGTERM exit well before 15s WaitDelay, took %v", timeoutElapsed)
	}

	// 2. Manual OFF cancellation (context.Canceled) remains bounded <= 3s even when child ignores SIGTERM.
	manualCtx, manualCancel := context.WithCancel(context.Background())
	defer manualCancel()
	manualLogs := &auto.LogBuffer{}
	errCh := make(chan error, 1)
	startManual := time.Now()
	go func() {
		errCh <- auto.ExecuteItem(manualCtx, cfg, auto.AgentSpec{
			Name: "sh",
			Args: []string{"-c", "trap '' TERM; echo manual-ready; sleep 30"},
		}, auto.BoardItem{
			IssueNumber: 5402,
			IssueTitle:  "Manual fast cancel",
			PRNumber:    6402,
			PRHeadRef:   "feat/issue-5402",
			PRHeadOID:   "aaaa1111",
			Stage:       auto.StageReview,
		}, false, manualLogs)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(strings.Join(manualLogs.Lines(), "\n"), "manual-ready") {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for child process readiness, logs:\n%s", strings.Join(manualLogs.Lines(), "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancelStart := time.Now()
	manualCancel()

	select {
	case manualErr := <-errCh:
		cancelElapsed := time.Since(cancelStart)
		if manualErr == nil {
			t.Fatalf("expected manual cancel to return error")
		}
		if cancelElapsed > 4*time.Second {
			t.Fatalf("expected manual cancel to terminate SIGTERM-ignoring process within ~3s, took %v (total %v)", cancelElapsed, time.Since(startManual))
		}
	case <-time.After(6 * time.Second):
		t.Fatalf("manual cancellation hung past 6s")
	}
}

func TestAuto_InspectIssueWorktreeWIP(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "origin.git")
	repoDir := filepath.Join(tmp, "repo")
	wtDir := filepath.Join(tmp, "andon-worktrees", "issue-54-impl")

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s (dir=%q) failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit("", "init", "--bare", remoteDir)
	runGit("", "clone", remoteDir, repoDir)
	runGit(repoDir, "config", "user.name", "Test User")
	runGit(repoDir, "config", "user.email", "test@example.com")
	runGit(repoDir, "checkout", "-b", "dev")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "andon.yaml"), []byte("branches:\n  dev: dev\n  prod: main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "README.md", "andon.yaml")
	runGit(repoDir, "commit", "-m", "initial")
	runGit(repoDir, "push", "-u", "origin", "dev")
	runGit(remoteDir, "symbolic-ref", "HEAD", "refs/heads/dev")

	// 1. No matching worktree -> nil.
	if got := auto.InspectIssueWorktreeWIP(ctx, repoDir, 54, ""); got != nil {
		t.Fatalf("expected nil WIP when no worktree exists, got %+v", got)
	}

	// 2. Clean matching worktree -> DirtyFiles=0, UnpushedCommits=0.
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "worktree", "add", "--no-track", "-b", "feat/issue-54", wtDir, "origin/dev")
	runGit(wtDir, "config", "user.name", "Test User")
	runGit(wtDir, "config", "user.email", "test@example.com")

	cleanWIP := auto.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
	if cleanWIP == nil {
		t.Fatal("expected non-nil WIP for existing clean worktree")
	}
	cleanCanonical, _ := filepath.EvalSymlinks(wtDir)
	gotCanonical, _ := filepath.EvalSymlinks(cleanWIP.Path)
	if gotCanonical != cleanCanonical {
		t.Fatalf("expected path %q, got %q", cleanCanonical, gotCanonical)
	}
	if cleanWIP.Branch != "feat/issue-54" || cleanWIP.DirtyFiles != 0 || cleanWIP.UnpushedCommits != 0 {
		t.Fatalf("expected clean WIP on feat/issue-54, got %+v", cleanWIP)
	}

	// 3. Dirty modified + untracked files -> DirtyFiles=2.
	if err := os.WriteFile(filepath.Join(wtDir, "README.md"), []byte("modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "wip.go"), []byte("package wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirtyWIP := auto.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
	if dirtyWIP == nil || dirtyWIP.DirtyFiles != 2 || dirtyWIP.UnpushedCommits != 0 {
		t.Fatalf("expected 2 dirty files and 0 unpushed commits, got %+v", dirtyWIP)
	}

	// 4. Local commit without upstream falls back to origin/dev..HEAD -> UnpushedCommits=1, DirtyFiles=1.
	runGit(wtDir, "add", "README.md")
	runGit(wtDir, "commit", "-m", "wip commit 1")
	unpushedNoUpstream := auto.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
	if unpushedNoUpstream == nil || unpushedNoUpstream.DirtyFiles != 1 || unpushedNoUpstream.UnpushedCommits != 1 {
		t.Fatalf("expected 1 dirty file and 1 unpushed commit (via origin/dev fallback), got %+v", unpushedNoUpstream)
	}

	// 5. Upstream configured with additional unpushed commit -> @{u}..HEAD counts 1.
	runGit(wtDir, "push", "-u", "origin", "feat/issue-54")
	if err := os.WriteFile(filepath.Join(wtDir, "README.md"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(wtDir, "add", "README.md")
	runGit(wtDir, "commit", "-m", "wip commit 2")
	unpushedUpstream := auto.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
	if unpushedUpstream == nil || unpushedUpstream.DirtyFiles != 1 || unpushedUpstream.UnpushedCommits != 1 {
		t.Fatalf("expected 1 dirty file and 1 unpushed commit (via @{u}), got %+v", unpushedUpstream)
	}

	// 6. Branch-name fallback matches when prBranch matches checked-out worktree branch.
	branchMatched := auto.InspectIssueWorktreeWIP(ctx, repoDir, 999, "feat/issue-54")
	if branchMatched == nil || branchMatched.Branch != "feat/issue-54" || branchMatched.UnpushedCommits != 1 {
		t.Fatalf("expected prBranch fallback match, got %+v", branchMatched)
	}

	// 7. Read-only invariant: dirty file still untouched on disk.
	if _, err := os.Stat(filepath.Join(wtDir, "wip.go")); err != nil {
		t.Fatalf("expected InspectIssueWorktreeWIP not to mutate worktree files: %v", err)
	}
}

func TestAuto_BoardWIPPreservationTelemetryAndModal(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var inspectCalls atomic.Int32
	var logs54 *auto.LogBuffer
	var logsMu sync.Mutex
	m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
		Config:       cfg,
		Agent:        auto.AgentSpec{Name: "codex"},
		MaxParallel:  2,
		StageTimeout: 40 * time.Millisecond,
		CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
			return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
		},
		ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
			return &auto.Snapshot{
				RefreshedAt: time.Now(),
				Items: []auto.BoardItem{
					{IssueNumber: 54, IssueTitle: "Preserve dirty WIP", Stage: auto.StageImplement, Scope: []string{"source/a"}},
					{IssueNumber: 55, IssueTitle: "Clean failure", Stage: auto.StageImplement, Scope: []string{"source/b"}},
					{IssueNumber: 56, IssueTitle: "Review failure", Stage: auto.StageReview, PRNumber: 77, Scope: []string{"source/c"}},
				},
			}, nil
		},
		ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			switch item.IssueNumber {
			case 54:
				logsMu.Lock()
				logs54 = logs
				logsMu.Unlock()
				<-ctx.Done()
				return ctx.Err()
			case 55, 56:
				return errors.New("boom")
			}
			return nil
		},
		InspectWIPFn: func(_ context.Context, _ string, issueNumber int, _ string) *auto.WorktreeWIP {
			inspectCalls.Add(1)
			switch issueNumber {
			case 54:
				return &auto.WorktreeWIP{
					Path:            "/tmp/andon-worktrees/issue-54-impl",
					Branch:          "feat/issue-54",
					DirtyFiles:      3,
					UnpushedCommits: 2,
				}
			case 55:
				return &auto.WorktreeWIP{
					Path:            "/tmp/andon-worktrees/issue-55-impl",
					Branch:          "feat/issue-55",
					DirtyFiles:      0,
					UnpushedCommits: 0,
				}
			default:
				return nil
			}
		},
	})

	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	drainCmds := func(cmd tea.Cmd) {
		queue := []tea.Cmd{cmd}
		for steps := 0; len(queue) > 0 && steps < 24; steps++ {
			cur := queue[0]
			queue = queue[1:]
			if cur == nil {
				continue
			}
			ch := make(chan tea.Msg, 1)
			go func(c tea.Cmd) { ch <- c() }(cur)
			var msg tea.Msg
			select {
			case msg = <-ch:
			case <-time.After(300 * time.Millisecond):
				continue
			}
			if msg == nil {
				continue
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				queue = append(queue, batch...)
				continue
			}
			typeName := fmt.Sprintf("%T", msg)
			if strings.Contains(typeName, "TickMsg") {
				continue
			}
			// Verify InspectWIPFn already ran in the worker goroutine before Update receives workerDoneMsg.
			beforeUpdateCalls := inspectCalls.Load()
			_, next := m.Update(msg)
			if typeName == "auto.workerDoneMsg" && inspectCalls.Load() != beforeUpdateCalls {
				t.Fatalf("InspectWIPFn must not run synchronously inside Bubble Tea Update()")
			}
			if next != nil {
				queue = append(queue, next)
			}
		}
	}

	drainCmds(m.Init())
	_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	drainCmds(startCmd)

	// StageReview (#56) must NOT trigger WIP inspection; only write stages #54 and #55 do.
	if got := inspectCalls.Load(); got != 2 {
		t.Fatalf("expected InspectWIPFn called only for write stages (#54, #55), got %d calls", got)
	}

	// Verify exact full [wip] log line in #54's LogBuffer.
	logsMu.Lock()
	gotLogs54 := strings.Join(logs54.Lines(), "\n")
	logsMu.Unlock()
	if !strings.Contains(gotLogs54, "[wip] preserved worktree /tmp/andon-worktrees/issue-54-impl (branch feat/issue-54: 3 dirty file(s), 2 unpushed commit(s))") {
		t.Fatalf("expected full [wip] log line in #54 LogBuffer, got:\n%s", gotLogs54)
	}

	// Open modal for #54 (first card in Todo column) and verify preserved WIP banner + log line.
	plainBoard := stripANSIForTest(m.View())
	if !strings.Contains(plainBoard, "blocked") {
		t.Fatalf("expected #54 card blocked pill:\n%s", plainBoard)
	}
	_, _ = m.Update(tea.MouseMsg{X: 15, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	modal54 := stripANSIForTest(m.View())
	if !strings.Contains(modal54, "WIP preserved: /tmp/andon-worktrees/issue-54-impl (feat/issue-54, 3 dirty, 2 unpushed)") {
		t.Fatalf("expected WIP banner in #54 modal:\n%s", modal54)
	}
	if !strings.Contains(modal54, "[wip] preserved worktree /tmp/andon-worktrees/issue-54-impl (branch feat/issue-54: 3 dirty") {
		t.Fatalf("expected [wip] log line in #54 modal:\n%s", modal54)
	}

	// Narrow viewport with WIP banner must not overflow horizontally or vertically.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 72, Height: 18})
	narrowModal := stripANSIForTest(m.View())
	narrowLines := strings.Split(narrowModal, "\n")
	if len(narrowLines) != 18 {
		t.Fatalf("expected narrow modal height 18, got %d:\n%s", len(narrowLines), narrowModal)
	}
	for i, ln := range narrowLines {
		if w := lipgloss.Width(ln); w > 72 {
			t.Fatalf("narrow modal line %d exceeded width 72 (%d): %q", i, w, ln)
		}
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Open modal for #55 (clean worktree): must NOT display WIP preserved banner or [wip] log line.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	_, _ = m.Update(tea.MouseMsg{X: 15, Y: 11, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	modal55 := stripANSIForTest(m.View())
	if strings.Contains(modal55, "WIP preserved:") || strings.Contains(modal55, "[wip]") {
		t.Fatalf("expected clean worktree #55 not to render WIP banner/log:\n%s", modal55)
	}
}

func pumpBoardWithRetries(t *testing.T, m *auto.BoardModel, initialCmd tea.Cmd, stepTimeout time.Duration) []string {
	t.Helper()
	var views []string
	queue := []tea.Cmd{initialCmd}
	for steps := 0; len(queue) > 0 && steps < 60; steps++ {
		cur := queue[0]
		queue = queue[1:]
		if cur == nil {
			continue
		}
		ch := make(chan tea.Msg, 1)
		go func(c tea.Cmd) { ch <- c() }(cur)
		var msg tea.Msg
		select {
		case msg = <-ch:
		case <-time.After(stepTimeout):
			continue
		}
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		typeName := fmt.Sprintf("%T", msg)
		if strings.Contains(typeName, "uiTickMsg") || strings.Contains(typeName, "refreshTickMsg") {
			continue
		}
		_, next := m.Update(msg)
		views = append(views, stripANSIForTest(m.View()))
		if next != nil {
			queue = append(queue, next)
		}
	}
	return views
}

func TestAuto_CircuitBrokenPRPreservesScopeLock(t *testing.T) {
	cfg := &shared.Config{
		RepoRoot: t.TempDir(),
		Branches: shared.BranchesConfig{Dev: "dev"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	t.Run("circuit_broken_open_pr_blocks_overlapping_implement_allows_disjoint", func(t *testing.T) {
		var mu sync.Mutex
		runs := make(map[int]int)
		var done99 atomic.Bool

		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:            cfg,
			Agent:             auto.AgentSpec{Name: "fake-agent"},
			MaxParallel:       3,
			MaxRounds:         2,
			TransientBackoffs: []time.Duration{},
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				items := []auto.BoardItem{
					{
						IssueNumber: 50,
						IssueTitle:  "Open PR whose review failed",
						PRNumber:    51,
						PRHeadOID:   "head51",
						Stage:       auto.StageReview,
						Scope:       []string{"source/auto"},
					},
					{
						IssueNumber: 52,
						IssueTitle:  "Overlapping downstream implement",
						Stage:       auto.StageImplement,
						Scope:       []string{"source/auto/board.go"},
					},
				}
				if !done99.Load() {
					items = append(items, auto.BoardItem{
						IssueNumber: 99,
						IssueTitle:  "Disjoint implement",
						Stage:       auto.StageImplement,
						Scope:       []string{"source/hook"},
					})
				}
				return &auto.Snapshot{RefreshedAt: time.Now(), Items: items}, nil
			},
			ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
				mu.Lock()
				runs[item.IssueNumber]++
				mu.Unlock()
				if item.IssueNumber == 50 {
					// Exit 0 without changing GitHub state -> trips circuit breaker (history[50].Err != "").
					logs.Append("[tool] read_file: source/auto/board.go")
					return nil
				}
				if item.IssueNumber == 99 {
					done99.Store(true)
				}
				return nil
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}

		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		pumpBoardWithRetries(t, m, startCmd, 200*time.Millisecond)

		// Trigger another refresh while #50 has history[50].Err != "" to verify #52 stays blocked.
		_, refreshCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
		pumpBoardWithRetries(t, m, refreshCmd, 200*time.Millisecond)

		mu.Lock()
		got50 := runs[50]
		got52 := runs[52]
		got99 := runs[99]
		mu.Unlock()

		if got50 != 1 {
			t.Fatalf("expected circuit-broken PR #50 to run once, got %d", got50)
		}
		if got52 != 0 {
			t.Fatalf("expected overlapping StageImplement #52 to remain blocked while PR #51 is open, got %d runs", got52)
		}
		if got99 != 1 {
			t.Fatalf("expected disjoint StageImplement #99 to dispatch normally, got %d runs", got99)
		}
	})

	t.Run("retry_backoff_also_preserves_open_pr_scope_lock", func(t *testing.T) {
		var mu sync.Mutex
		runs := make(map[int]int)
		var pr50Done atomic.Bool
		var pr99Done atomic.Bool

		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:            cfg,
			Agent:             auto.AgentSpec{Name: "fake-agent"},
			MaxParallel:       3,
			MaxRounds:         2,
			TransientBackoffs: []time.Duration{40 * time.Millisecond},
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				items := []auto.BoardItem{
					{
						IssueNumber: 50,
						IssueTitle:  "Transiently failing PR review",
						PRNumber:    51,
						PRHeadOID:   "head51",
						Stage:       auto.StageReview,
						Scope:       []string{"source/auto"},
					},
					{
						IssueNumber: 52,
						IssueTitle:  "Overlapping implement",
						Stage:       auto.StageImplement,
						Scope:       []string{"source/auto/engine.go"},
					},
				}
				if pr50Done.Load() {
					items[0].Stage = auto.StageClose
				}
				if !pr99Done.Load() {
					items = append(items, auto.BoardItem{
						IssueNumber: 99,
						IssueTitle:  "Disjoint implement",
						Stage:       auto.StageImplement,
						Scope:       []string{"source/hook"},
					})
				}
				return &auto.Snapshot{RefreshedAt: time.Now(), Items: items}, nil
			},
			ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				mu.Lock()
				runs[item.IssueNumber]++
				n := runs[item.IssueNumber]
				mu.Unlock()
				if item.IssueNumber == 50 {
					if n == 1 {
						return errors.New(`Post "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist": EOF`)
					}
					pr50Done.Store(true)
					return nil
				}
				if item.IssueNumber == 99 {
					pr99Done.Store(true)
				}
				return nil
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		pumpBoardWithRetries(t, m, startCmd, 200*time.Millisecond)

		mu.Lock()
		got50, got52, got99 := runs[50], runs[52], runs[99]
		mu.Unlock()
		if got50 != 2 {
			t.Fatalf("expected #50 to retry and succeed (2 runs), got %d", got50)
		}
		if got52 != 0 {
			t.Fatalf("expected #52 to stay locked during #50 retry backoff and until PR closes, got %d", got52)
		}
		if got99 != 1 {
			t.Fatalf("expected #99 to run concurrently, got %d", got99)
		}
	})

	t.Run("github_andon_blocked_retains_existing_semantics", func(t *testing.T) {
		var ran52 atomic.Int32
		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:      cfg,
			Agent:       auto.AgentSpec{Name: "fake-agent"},
			MaxParallel: 2,
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				if ran52.Load() > 0 {
					return &auto.Snapshot{RefreshedAt: time.Now()}, nil
				}
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 50, PRNumber: 51, Stage: auto.StageBlocked, Scope: []string{"source/auto"}},
						{IssueNumber: 52, Stage: auto.StageImplement, Scope: []string{"source/auto/board.go"}},
					},
				}, nil
			},
			ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, item auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				if item.IssueNumber == 52 {
					ran52.Add(1)
				}
				return nil
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		pumpBoardWithRetries(t, m, startCmd, 200*time.Millisecond)
		if ran52.Load() != 1 {
			t.Fatalf("expected StageBlocked #50 not to block #52, got %d runs", ran52.Load())
		}
	})
}

func TestAuto_TransientStartupFailureAutoRetryAndCap(t *testing.T) {
	cfg := &shared.Config{
		RepoRoot: t.TempDir(),
		Branches: shared.BranchesConfig{Dev: "dev"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	t.Run("succeeds_on_second_retry_and_logs_attempts", func(t *testing.T) {
		var attempts atomic.Int32
		var done atomic.Bool

		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:            cfg,
			Agent:             auto.AgentSpec{Name: "fake-agent"},
			MaxParallel:       1,
			TransientBackoffs: []time.Duration{10 * time.Millisecond, 20 * time.Millisecond},
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				if done.Load() {
					return &auto.Snapshot{RefreshedAt: time.Now()}, nil
				}
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 71, IssueTitle: "Transient EOF recovery", Stage: auto.StageImplement, Scope: []string{"source/a"}},
					},
				}, nil
			},
			ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
				n := attempts.Add(1)
				switch n {
				case 1:
					return errors.New(`Post "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist": EOF`)
				case 2:
					logs.Append("[error] eligibility check failed: 503 Service Unavailable")
					return errors.New("exit status 1")
				default:
					logs.Append("completed cleanly")
					done.Store(true)
					return nil
				}
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		views := pumpBoardWithRetries(t, m, startCmd, 250*time.Millisecond)

		if attempts.Load() != 3 || !done.Load() {
			t.Fatalf("expected 3 attempts (initial + 2 retries) and success, got attempts=%d done=%v", attempts.Load(), done.Load())
		}
		allViews := strings.Join(views, "\n")
		if strings.Contains(allViews, "ANDON: Issue #71") {
			t.Fatalf("expected transient retries not to flash permanent ANDON blocked error:\n%s", allViews)
		}
	})

	t.Run("exhausts_retry_cap_blocks_and_resets_on_off_to_on", func(t *testing.T) {
		var attempts atomic.Int32
		var succeed atomic.Bool
		var finished atomic.Bool

		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:            cfg,
			Agent:             auto.AgentSpec{Name: "fake-agent"},
			MaxParallel:       1,
			TransientBackoffs: []time.Duration{10 * time.Millisecond, 15 * time.Millisecond},
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				if finished.Load() {
					return &auto.Snapshot{RefreshedAt: time.Now()}, nil
				}
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 72, IssueTitle: "Persistent EOF", Stage: auto.StageImplement, Scope: []string{"source/b"}},
					},
				}, nil
			},
			ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				attempts.Add(1)
				if succeed.Load() {
					finished.Store(true)
					return nil
				}
				return errors.New("unexpected EOF")
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		pumpBoardWithRetries(t, m, startCmd, 250*time.Millisecond)

		if attempts.Load() != 3 {
			t.Fatalf("expected 3 total attempts (initial + 2 retries) before blocking, got %d", attempts.Load())
		}
		if !strings.Contains(stripANSIForTest(m.View()), "blocked") {
			t.Fatalf("expected #72 to show blocked after retries exhausted:\n%s", stripANSIForTest(m.View()))
		}

		// Manual refresh must NOT retry once exhausted.
		_, refreshCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
		pumpBoardWithRetries(t, m, refreshCmd, 250*time.Millisecond)
		if attempts.Load() != 3 {
			t.Fatalf("expected exhausted retry lock to persist across refresh, got %d", attempts.Load())
		}

		// Open modal to verify [retry] log lines are recorded.
		_, _ = m.Update(tea.MouseMsg{X: 15, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		modalView := stripANSIForTest(m.View())
		if !strings.Contains(modalView, "[retry] transient startup failure (attempt 1/2)") ||
			!strings.Contains(modalView, "[retry] transient startup failure (attempt 2/2)") {
			t.Fatalf("expected retry attempt log lines in modal:\n%s", modalView)
		}
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})

		// Toggle OFF -> ON resets retry counters and failure locks.
		succeed.Store(true)
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
		_, retryOnCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		pumpBoardWithRetries(t, m, retryOnCmd, 250*time.Millisecond)
		if attempts.Load() != 4 || !finished.Load() {
			t.Fatalf("expected OFF->ON to clear retry lock and run attempt 4, got attempts=%d finished=%v", attempts.Load(), finished.Load())
		}
	})

	t.Run("github_state_change_resets_retry_counter", func(t *testing.T) {
		head := "head-v1"
		var attempts atomic.Int32
		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:            cfg,
			Agent:             auto.AgentSpec{Name: "fake-agent"},
			MaxParallel:       1,
			TransientBackoffs: []time.Duration{400 * time.Millisecond, 10 * time.Millisecond},
			InspectWIPFn: func(_ context.Context, _ string, _ int, _ string) *auto.WorktreeWIP {
				return nil
			},
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items: []auto.BoardItem{
						{IssueNumber: 73, PRNumber: 173, PRHeadOID: head, Stage: auto.StageFix, Scope: []string{"source/c"}},
					},
				}, nil
			},
			ExecFn: func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				attempts.Add(1)
				return errors.New("connection reset by peer")
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}

		// Start line: attempt #1 runs and fails transiently -> enters 400ms backoff (1/2 used).
		// Use an 80ms step timeout so the 400ms retryTickCmd does not fire yet before the GitHub state change.
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		pumpBoardWithRetries(t, m, startCmd, 80*time.Millisecond)
		if attempts.Load() != 1 {
			t.Fatalf("expected 1 initial attempt before backoff expires, got %d", attempts.Load())
		}

		// GitHub state changes (new HEAD) -> refresh clears retry state & immediately runs a fresh 3-attempt cycle!
		head = "head-v2"
		_, refreshCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
		pumpBoardWithRetries(t, m, refreshCmd, 600*time.Millisecond)
		if attempts.Load() != 4 {
			t.Fatalf("expected GitHub state change to reset retry counter and allow 3 fresh attempts (total 4), got %d", attempts.Load())
		}
	})

	t.Run("deterministic_failures_do_not_retry", func(t *testing.T) {
		runOnceExpectNoRetry := func(name string, stage auto.Stage, timeout time.Duration, execFn func(context.Context, *shared.Config, auto.AgentSpec, auto.BoardItem, bool, *auto.LogBuffer) error) {
			t.Helper()
			var runs atomic.Int32
			m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
				Config:            cfg,
				Agent:             auto.AgentSpec{Name: "fake-agent"},
				MaxParallel:       1,
				AutoClose:         true,
				StageTimeout:      timeout,
				TransientBackoffs: []time.Duration{10 * time.Millisecond, 10 * time.Millisecond},
				CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
					return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
				},
				ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
					return &auto.Snapshot{
						RefreshedAt: time.Now(),
						Items: []auto.BoardItem{
							{IssueNumber: 74, PRNumber: 174, PRHeadOID: "h74", Stage: stage, Scope: []string{"source/d"}},
						},
					}, nil
				},
				ExecFn: func(ctx context.Context, c *shared.Config, a auto.AgentSpec, it auto.BoardItem, ac bool, l *auto.LogBuffer) error {
					runs.Add(1)
					return execFn(ctx, c, a, it, ac, l)
				},
			})
			_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
			if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
				_, _ = m.Update(bm[0]())
			}
			_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
			pumpBoardWithRetries(t, m, startCmd, 200*time.Millisecond)
			if runs.Load() != 1 {
				t.Fatalf("%s: expected 1 run (no auto-retry), got %d", name, runs.Load())
			}
		}

		runOnceExpectNoRetry("watchdog_timeout", auto.StageImplement, 30*time.Millisecond, func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			<-ctx.Done()
			return ctx.Err()
		})
		runOnceExpectNoRetry("tool_progress_failure", auto.StageImplement, time.Second, func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, logs *auto.LogBuffer) error {
			logs.Append("[15:04:05] [tool] run_command: go test")
			return errors.New("exit status 1")
		})
		runOnceExpectNoRetry("circuit_breaker_exit0", auto.StageReview, time.Second, func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			return nil
		})
		runOnceExpectNoRetry("stage_close_eof", auto.StageClose, time.Second, func(_ context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
			return errors.New("EOF")
		})
	})

	t.Run("manual_line_off_does_not_retry", func(t *testing.T) {
		var runs atomic.Int32
		started := make(chan struct{}, 1)
		m := auto.NewBoardModel(context.Background(), auto.BoardOptions{
			Config:            cfg,
			Agent:             auto.AgentSpec{Name: "fake-agent"},
			MaxParallel:       1,
			TransientBackoffs: []time.Duration{10 * time.Millisecond},
			CheckBranchFn: func(_ context.Context, _, _ string) auto.BranchCheck {
				return auto.BranchCheck{OnDev: true, CurrentBranch: "dev", DevBranch: "dev"}
			},
			ScanFn: func(_ context.Context, _ *shared.Config, _ int) (*auto.Snapshot, error) {
				return &auto.Snapshot{
					RefreshedAt: time.Now(),
					Items:       []auto.BoardItem{{IssueNumber: 75, Stage: auto.StageImplement, Scope: []string{"source/e"}}},
				}, nil
			},
			ExecFn: func(ctx context.Context, _ *shared.Config, _ auto.AgentSpec, _ auto.BoardItem, _ bool, _ *auto.LogBuffer) error {
				runs.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return ctx.Err()
			},
		})
		_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
		if bm, ok := m.Init()().(tea.BatchMsg); ok && len(bm) > 0 && bm[0] != nil {
			_, _ = m.Update(bm[0]())
		}
		_, startCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
		workerDoneCh := make(chan tea.Msg, 4)
		if bm, ok := startCmd().(tea.BatchMsg); ok {
			for _, c := range bm {
				if c == nil {
					continue
				}
				go func(cmd tea.Cmd) {
					if msg := cmd(); msg != nil {
						workerDoneCh <- msg
					}
				}(c)
			}
		}
		<-started
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
		var doneMsg tea.Msg
		for {
			msg := <-workerDoneCh
			if strings.Contains(fmt.Sprintf("%T", msg), "workerDoneMsg") {
				doneMsg = msg
				break
			}
		}
		_, next := m.Update(doneMsg)
		if next != nil {
			t.Fatalf("expected no retry cmd after manual OFF cancellation")
		}
		if runs.Load() != 1 {
			t.Fatalf("expected 1 run on manual OFF, got %d", runs.Load())
		}
	})

	t.Run("transient_classifier_boundaries", func(t *testing.T) {
		noTools := &auto.LogBuffer{}
		noTools.Append("─── [implement] agy ───")
		noTools.Append("Spawning coordinator (agy) in /repo/eof-502")

		withTools := &auto.LogBuffer{}
		withTools.Append("─── [implement] agy ───")
		withTools.Append("[15:04:05] $ go test ./...")

		withPriorStageTools := &auto.LogBuffer{}
		withPriorStageTools.Append("─── [implement] agy ───")
		withPriorStageTools.Append("[15:04:05] [tool] run_command: go test")
		withPriorStageTools.Append("─── [review] agy ───")
		withPriorStageTools.Append("Spawning coordinator (agy) in /repo")

		withLogMarker := &auto.LogBuffer{}
		withLogMarker.Append("─── [implement] agy ───")
		withLogMarker.Append("[error] net/http: TLS handshake timeout")

		cases := []struct {
			name    string
			stage   auto.Stage
			elapsed time.Duration
			err     error
			logs    *auto.LogBuffer
			want    bool
		}{
			{"eof_err_fast", auto.StageImplement, 2 * time.Second, errors.New("loadCodeAssist: EOF"), noTools, true},
			{"connection_reset_30s", auto.StageReview, 30 * time.Second, errors.New("read: connection reset by peer"), withTools, true},
			{"broken_pipe", auto.StageFix, 10 * time.Second, errors.New("write: broken pipe"), withTools, true},
			{"tls_handshake_in_logs", auto.StageImplement, 20 * time.Second, errors.New("exit status 1"), withLogMarker, true},
			{"io_timeout", auto.StageImplement, 5 * time.Second, errors.New("i/o timeout"), withTools, true},
			{"temporary_failure", auto.StageImplement, 5 * time.Second, errors.New("temporary failure in name resolution"), withTools, true},
			{"http_502", auto.StageImplement, 5 * time.Second, errors.New("502 Bad Gateway"), withTools, true},
			{"http_503", auto.StageImplement, 5 * time.Second, errors.New("HTTP 503"), withTools, true},
			{"http_504", auto.StageImplement, 5 * time.Second, errors.New("504 Gateway Timeout"), withTools, true},
			{"eligibility_check_failed", auto.StageImplement, 5 * time.Second, errors.New("eligibility check failed"), withTools, true},
			{"dial_tcp", auto.StageImplement, 5 * time.Second, errors.New("dial tcp 1.2.3.4:443: connect: refused"), withTools, true},
			{"http2_lost", auto.StageImplement, 5 * time.Second, errors.New("http2: client connection lost"), withTools, true},
			{"marker_past_45s", auto.StageImplement, 46 * time.Second, errors.New("unexpected EOF"), withTools, false},
			{"sub_15s_no_progress", auto.StageImplement, 10 * time.Second, errors.New("exit status 1"), noTools, true},
			{"prior_stage_tools_ignored_for_new_stage", auto.StageReview, 3 * time.Second, errors.New("exit status 1"), withPriorStageTools, true},
			{"sub_15s_with_tools_deterministic", auto.StageImplement, 3 * time.Second, errors.New("exit status 1"), withTools, false},
			{"sustained_past_15s_deterministic", auto.StageImplement, 16 * time.Second, errors.New("exit status 1"), noTools, false},
			{"hereof_not_eof", auto.StageImplement, 20 * time.Second, errors.New("terms hereof violated"), withTools, false},
			{"watchdog_timed_out", auto.StageImplement, 2 * time.Second, errors.New("stage implement timed out after 25m"), noTools, false},
			{"watchdog_stalled", auto.StageImplement, 2 * time.Second, errors.New("stage implement stalled (no activity for 5m)"), noTools, false},
			{"context_deadline_exceeded", auto.StageImplement, 2 * time.Second, context.DeadlineExceeded, noTools, false},
			{"stage_close_excluded", auto.StageClose, 1 * time.Second, errors.New("EOF"), noTools, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := auto.IsTransientStartupFailure(tc.stage, tc.elapsed, tc.err, tc.logs); got != tc.want {
					t.Fatalf("IsTransientStartupFailure(%q, %v, %v) = %v, want %v", tc.stage, tc.elapsed, tc.err, got, tc.want)
				}
			})
		}
	})
}

func TestAuto_ConflictingPRRoutesToStageFix(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)

	validIssueBody := func(scope string) string {
		return "```yaml\nscope: [" + scope + "]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\nDetails"
	}
	prBody := func(issueNum string) string {
		return "```yaml\nissue: \"#" + issueNum + "\"\ndeviations: none\nevidence: [make test]\n```\nPR body"
	}

	issuesPayload, _ := json.Marshal([]map[string]any{
		{"number": 201, "title": "Approved green but CONFLICTING", "body": validIssueBody("source/a"), "url": "https://gh/i/201", "state": "OPEN"},
		{"number": 202, "title": "Approved green with DIRTY state", "body": validIssueBody("source/b"), "url": "https://gh/i/202", "state": "OPEN"},
		{"number": 203, "title": "Approved green with UNKNOWN mergeable", "body": validIssueBody("source/c"), "url": "https://gh/i/203", "state": "OPEN"},
		{"number": 204, "title": "Pending CI but CONFLICTING", "body": validIssueBody("source/d"), "url": "https://gh/i/204", "state": "OPEN"},
		{"number": 205, "title": "Max rounds exceeded with CONFLICTING", "body": validIssueBody("source/e"), "url": "https://gh/i/205", "state": "OPEN"},
	})

	prsPayload, _ := json.Marshal([]map[string]any{
		{
			"number": 301, "title": "PR 301", "body": prBody("201"), "url": "https://gh/p/301", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "feat/201", "headRefOid": "1111aaaa",
			"reviewDecision": "APPROVED", "mergeable": "CONFLICTING", "mergeStateStatus": "DIRTY",
			"reviews":           []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "1111aaaa"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 302, "title": "PR 302", "body": prBody("202"), "url": "https://gh/p/302", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "feat/202", "headRefOid": "2222bbbb",
			"reviewDecision": "APPROVED", "mergeable": "UNKNOWN", "mergeStateStatus": "DIRTY",
			"reviews":           []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "2222bbbb"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 303, "title": "PR 303", "body": prBody("203"), "url": "https://gh/p/303", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "feat/203", "headRefOid": "3333cccc",
			"reviewDecision": "APPROVED", "mergeable": "UNKNOWN", "mergeStateStatus": "UNKNOWN",
			"reviews":           []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "3333cccc"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
		{
			"number": 304, "title": "PR 304", "body": prBody("204"), "url": "https://gh/p/304", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "feat/204", "headRefOid": "4444dddd",
			"mergeable": "CONFLICTING", "mergeStateStatus": "DIRTY",
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "IN_PROGRESS"}},
		},
		{
			"number": 305, "title": "PR 305", "body": prBody("205"), "url": "https://gh/p/305", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "feat/205", "headRefOid": "5555eeee",
			"mergeable": "CONFLICTING", "mergeStateStatus": "DIRTY",
			"reviews": []map[string]any{
				{"state": "CHANGES_REQUESTED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "55550001"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": "2026-01-02T00:00:00Z", "commit": map[string]string{"oid": "55550002"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": "2026-01-03T00:00:00Z", "commit": map[string]string{"oid": "5555eeee"}},
			},
		},
	})

	var prListJSONFields string
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			return string(issuesPayload), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--json" {
					prListJSONFields = args[i+1]
				}
			}
			return string(prsPayload), "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restore()

	snap, err := auto.Scan(context.Background(), cfg, 3)
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if !strings.Contains(prListJSONFields, "mergeable") || !strings.Contains(prListJSONFields, "mergeStateStatus") {
		t.Fatalf("expected gh pr list --json to query mergeable and mergeStateStatus, got %q", prListJSONFields)
	}

	byIssue := make(map[int]auto.BoardItem, len(snap.Items))
	for _, it := range snap.Items {
		byIssue[it.IssueNumber] = it
	}

	for _, num := range []int{201, 202, 204} {
		it := byIssue[num]
		if it.Stage != auto.StageFix {
			t.Fatalf("issue #%d stage = %q, want %q (detail=%q)", num, it.Stage, auto.StageFix, it.Detail)
		}
		if !strings.Contains(it.Detail, "merge conflict with dev") {
			t.Fatalf("issue #%d expected merge conflict detail, got %q", num, it.Detail)
		}
	}
	if byIssue[203].Stage != auto.StageClose {
		t.Fatalf("issue #203 with UNKNOWN mergeable should stay StageClose, got %q (%q)", byIssue[203].Stage, byIssue[203].Detail)
	}
	if byIssue[205].Stage != auto.StageBlocked {
		t.Fatalf("issue #205 at maxRounds with CONFLICTING should route to StageBlocked, got %q", byIssue[205].Stage)
	}

	prompt, err := auto.BuildCoordinatorPrompt(cfg, byIssue[201], true)
	if err != nil {
		t.Fatalf("BuildCoordinatorPrompt(StageFix) failed: %v", err)
	}
	if !strings.Contains(prompt, "merge conflicts against `dev`") || !strings.Contains(prompt, "origin/dev") {
		t.Fatalf("expected StageFix coordinator prompt to instruct resolving merge conflicts against dev:\n%s", prompt)
	}
}
