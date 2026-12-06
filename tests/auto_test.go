package tests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/pipeline"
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
		{"/source/pipeline/", "source/pipeline"},
		{"*", "."},
		{"**", "."},
		{".", "."},
		{"", ""},
	}
	for _, tc := range normCases {
		if got := pipeline.NormalizeScopePath(tc.in); got != tc.want {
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
			if got := pipeline.ScopesConflict(tc.a, tc.b); got != tc.want {
				t.Fatalf("ScopesConflict(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestAuto_ResolveAgent(t *testing.T) {
	noEnv := func(string) string { return "" }
	noneFound := func(string) (string, error) { return "", errors.New("not found") }

	// 1. Explicit flag takes precedence and preserves quoted args.
	spec, err := pipeline.ResolveAgent(`my-agent --prompt "hello world"`, noEnv, noneFound)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if spec.Name != "my-agent" || len(spec.Args) != 2 || spec.Args[1] != "hello world" {
		t.Fatalf("unexpected explicit spec: %+v", spec)
	}

	// 2. ANDON_AGENT env fallback.
	spec, err = pipeline.ResolveAgent("", func(k string) string {
		if k == "ANDON_AGENT" {
			return "codex exec -"
		}
		return ""
	}, noneFound)
	if err != nil || spec.Name != "codex" || len(spec.Args) != 2 {
		t.Fatalf("unexpected env spec: %+v, err=%v", spec, err)
	}

	// 3. Auto-detect codex when agy/claude are absent.
	spec, err = pipeline.ResolveAgent("", noEnv, func(bin string) (string, error) {
		if bin == "codex" {
			return "/usr/local/bin/codex", nil
		}
		return "", errors.New("not found")
	})
	if err != nil || spec.Name != "codex" {
		t.Fatalf("expected auto-detected codex, got %+v err=%v", spec, err)
	}

	// 4. Error when nothing is installed.
	if _, err := pipeline.ResolveAgent("", noEnv, noneFound); err == nil {
		t.Fatal("expected error when no agent CLI is found")
	}
}

func TestAuto_CLIFlagsAndTimeoutValidation(t *testing.T) {
	cmd := cli.NewAutoCommand()
	if f := cmd.Flags().Lookup("idle-timeout"); f == nil || f.DefValue != pipeline.DefaultIdleTimeout.String() {
		t.Fatalf("expected --idle-timeout flag with default %s, got %+v", pipeline.DefaultIdleTimeout, f)
	}
	if f := cmd.Flags().Lookup("stage-timeout"); f == nil || f.DefValue != pipeline.DefaultStageTimeout.String() {
		t.Fatalf("expected --stage-timeout flag with default %s, got %+v", pipeline.DefaultStageTimeout, f)
	}
	if f := cmd.Flags().Lookup("menubar"); f != nil {
		t.Fatal("did not expect removed --menubar flag on andon auto")
	}
	if f := cmd.Flags().Lookup("compact"); f != nil {
		t.Fatal("did not expect removed --compact flag on andon auto")
	}

	badCases := []struct {
		args    []string
		wantErr string
	}{
		{[]string{"--parallel", "0", "--demo"}, "--parallel must be >= 1"},
		{[]string{"--interval", "4s", "--demo"}, "--interval must be >= 5s"},
		{[]string{"--max-rounds", "0", "--demo"}, "--max-rounds must be >= 1"},
		{[]string{"--idle-timeout", "29s", "--demo"}, "--idle-timeout must be >= 30s"},
		{[]string{"--stage-timeout", "59s", "--demo"}, "--stage-timeout must be >= 1m"},
	}
	for _, tc := range badCases {
		c := cli.NewAutoCommand()
		c.SetArgs(tc.args)
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("args %v: got err=%v, want substring %q", tc.args, err, tc.wantErr)
		}
	}

	// Verify stage timeout precedence across defaults, global stageTimeout, per-stage config, and explicit CLI override.
	cfgGlobal := &shared.Config{Auto: shared.AutoConfig{StageTimeout: "18m"}}
	if got := pipeline.EffectiveStageTimeout(cfgGlobal, pipeline.WorkImplementInitial, 0, false); got != 18*time.Minute {
		t.Fatalf("global stageTimeout implement=%v, want 18m", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfgGlobal, pipeline.WorkVerifyCloseout, 0, false); got != 5*time.Minute {
		t.Fatalf("closeout ceiling=%v, want 5m", got)
	}

	cfgPerStage := &shared.Config{
		Auto: shared.AutoConfig{
			StageTimeout: "18m",
			Stages: shared.AutoStagesConfig{
				Implement: shared.AgentRoleConfig{Timeout: "30m"},
				Verify:    shared.AgentRoleConfig{Timeout: "12m"},
			},
		},
	}
	if got := pipeline.EffectiveStageTimeout(cfgPerStage, pipeline.WorkImplementRework, 0, false); got != 30*time.Minute {
		t.Fatalf("per-stage rework timeout=%v, want 30m", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfgPerStage, pipeline.WorkVerifyReview, 0, false); got != 12*time.Minute {
		t.Fatalf("per-stage verify timeout=%v, want 12m", got)
	}
	if got := pipeline.EffectiveStageTimeout(cfgPerStage, pipeline.WorkImplementInitial, 7*time.Minute, true); got != 7*time.Minute {
		t.Fatalf("explicit CLI override timeout=%v, want 7m", got)
	}
}

func TestAuto_LiveConsoleStreamParsingSubagentAndLogCapacity(t *testing.T) {
	// 1. Agy tool_info.parameters, tool_info.output + duration_seconds, and result usage/duration formatting.
	cmdStart := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"go test ./tests/..."}}}}`)
	if len(cmdStart) != 1 || cmdStart[0] != "$ go test ./tests/..." {
		t.Fatalf("unexpected run_command start parse: %#v", cmdStart)
	}
	editStart := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"edit_file","tool_info":{"parameters":{"Path":"/repo/source/pipeline/stream.go"}}}}`)
	if len(editStart) != 1 || editStart[0] != "edit …/source/pipeline/stream.go" {
		t.Fatalf("unexpected edit_file parse: %#v", editStart)
	}
	readStart := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"parameters":{"Path":"/repo/source/ui/tui/model.go"}}}}`)
	if len(readStart) != 1 || readStart[0] != "read …/ui/tui/model.go" {
		t.Fatalf("unexpected read_file parse: %#v", readStart)
	}
	searchStart := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"grep_search","tool_info":{"parameters":{"Query":"LogBuffer"}}}}`)
	if len(searchStart) != 1 || searchStart[0] != `search "LogBuffer"` {
		t.Fatalf("unexpected grep_search parse: %#v", searchStart)
	}
	subStart := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"parameters":{"Role":"Codebase Researcher"}}}}`)
	if len(subStart) != 1 || subStart[0] != "[subagent] spawning Codebase Researcher..." {
		t.Fatalf("unexpected invoke_subagent parse: %#v", subStart)
	}

	cmdDone := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"run_command","duration_seconds":0.33,"tool_info":{"output":"line1\nline2\nline3\nline4\n"}}}`)
	if len(cmdDone) != 4 || cmdDone[0] != "| line2" || cmdDone[1] != "| line3" || cmdDone[2] != "| line4" || cmdDone[3] != "[ok] run_command (0.33s)" {
		t.Fatalf("unexpected run_command done parse: %#v", cmdDone)
	}

	resMeta := pipeline.FormatStreamLogLine(`{"event":"result","result":{"status":"SUCCESS","response":"All tests green","duration_seconds":6.5,"usage":{"total_tokens":15847}}}`)
	if len(resMeta) != 1 || resMeta[0] != "[done] SUCCESS (6.5s · 15.8k tok): All tests green" {
		t.Fatalf("unexpected result with meta parse: %#v", resMeta)
	}

	codexDone := pipeline.FormatStreamLogLine(`{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"FAIL\npanic: boom\n","exit_code":1}}`)
	if len(codexDone) != 3 || codexDone[0] != "| FAIL" || codexDone[1] != "| panic: boom" || codexDone[2] != "[error] exit code 1" {
		t.Fatalf("unexpected codex item.completed parse: %#v", codexDone)
	}

	// 2. LogBuffer ring capacity is 1000 lines.
	lb := &pipeline.LogBuffer{}
	for i := 1; i <= 1050; i++ {
		lb.Append(fmt.Sprintf("line-%04d", i))
	}
	gotLines := lb.Lines()
	if len(gotLines) != 1000 || gotLines[0] != "line-0051" || gotLines[999] != "line-1050" {
		t.Fatalf("expected 1000-line ring buffer [line-0051..line-1050], got len=%d first=%q last=%q", len(gotLines), gotLines[0], gotLines[len(gotLines)-1])
	}

	// 3. End-to-end ExecuteTask stream-json processing: text_delta accumulation + subagent UUID tracking.
	streamTmp := t.TempDir()
	t.Setenv("TMPDIR", streamTmp)
	t.Setenv("TMP", streamTmp)
	t.Setenv("TEMP", streamTmp)
	_, cfg := setupTestRepo(t)
	validIssueBody := "```yaml\\nscope: [source/pipeline]\\ninvariants: [keep]\\nnon_goals: [none]\\nacceptance: [pass]\\n```\\nDetails"
	validPRBody := "```yaml\\nissue: \\\"#39\\\"\\ndeviations: none\\nevidence: [ok]\\n```"
	restoreStream := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmdStr, "gh issue view 39 "):
			return `{"number":39,"title":"Live console","body":"` + validIssueBody + `","url":"https://github.com/o/r/issues/39","state":"OPEN","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 139 "):
			return `{"number":139,"title":"Live console PR","body":"` + validPRBody + `","url":"https://github.com/o/r/pull/139","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-39","headRefOid":"cafe1234","reviews":[],"comments":[],"statusCheckRollup":[]}`, "", nil
		case cmdStr == "git cat-file -e cafe1234^{commit}", cmdStr == "git worktree list --porcelain":
			return "", "", nil
		case strings.HasPrefix(cmdStr, "git worktree add --detach "):
			if len(args) >= 4 {
				_ = os.MkdirAll(args[3], 0o755)
			}
			return "", "", nil
		case name == "cp":
			return "", "", nil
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

	execLogs := &pipeline.LogBuffer{}
	err := pipeline.ExecuteTask(context.Background(), cfg, pipeline.AgentSpec{
		Name:       "sh",
		Args:       []string{"-c", streamScript},
		PromptFlag: "-s",
	}, pipeline.Task{
		IssueNumber: 39,
		PRNumber:    139,
		IssueTitle:  "Live console",
		Stage:       pipeline.StageVerify,
		WorkKind:    pipeline.WorkVerifyReview,
	}, false, execLogs)
	if err != nil {
		t.Fatalf("ExecuteTask failed: %v", err)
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
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptContent := strings.Join([]string{
		`{"type":"SYSTEM_MESSAGE","content":"ignored"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/source/pipeline/stream.go\""}},{"name":"run_command","args":{"CommandLine":"\"make test\""}},{"name":"edit_file","args":{"Path":"\"/repo/source/ui/tui/model.go\""}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(transcriptContent), 0o644); err != nil {
		t.Fatal(err)
	}
	tail := pipeline.ReadSubagentTranscriptTail(brainRoot, convID, 2)
	if len(tail) != 2 || tail[0] != "↳ $ make test" || tail[1] != "↳ edit …/ui/tui/model.go" {
		t.Fatalf("unexpected subagent transcript tail: %#v", tail)
	}
	if missing := pipeline.ReadSubagentTranscriptTail(brainRoot, "nonexistent", 5); len(missing) != 0 {
		t.Fatalf("expected nil for missing transcript, got %#v", missing)
	}
	if traversal := pipeline.ReadSubagentTranscriptTail(brainRoot, "../"+convID, 5); len(traversal) != 0 {
		t.Fatalf("expected nil for path-traversal convID, got %#v", traversal)
	}
	failedSub := pipeline.FormatStreamLogLine(`{"event":"step_update","step_update":{"state":"ERROR","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"output":"spawn failed for 11111111-2222-3333-4444-555555555555"}}}`)
	if strings.Contains(strings.Join(failedSub, "\n"), "[subagent] active") {
		t.Fatalf("expected failed invoke_subagent not to format as active, got %#v", failedSub)
	}
}

func TestAuto_WorktreePropagatesGitignoredHookConfigsAndNoTrack(t *testing.T) {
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

	logs := &pipeline.LogBuffer{}
	wtPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, 95309, logs)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	defer pipeline.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-95309")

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
	trackCmd := exec.Command("git", "config", "--get", "branch.feat/issue-95309.merge")
	trackCmd.Dir = wtPath
	if out, err := trackCmd.CombinedOutput(); err == nil && strings.TrimSpace(string(out)) != "" {
		t.Fatalf("expected --no-track on new worktree branch, got upstream merge=%q", strings.TrimSpace(string(out)))
	}
}

func TestAuto_InspectIssueWorktreeWIP(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "origin.git")
	repoDir := filepath.Join(tmp, "repo")
	wtDir := filepath.Join(tmp, "andon-worktrees", "issue-54")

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
	if got := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 54, ""); got != nil {
		t.Fatalf("expected nil WIP when no worktree exists, got %+v", got)
	}

	// 2. Clean matching worktree -> DirtyFiles=0, UnpushedCommits=0.
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "worktree", "add", "--no-track", "-b", "feat/issue-54", wtDir, "origin/dev")
	runGit(wtDir, "config", "user.name", "Test User")
	runGit(wtDir, "config", "user.email", "test@example.com")

	cleanWIP := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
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
	dirtyWIP := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
	if dirtyWIP == nil || dirtyWIP.DirtyFiles != 2 || dirtyWIP.UnpushedCommits != 0 {
		t.Fatalf("expected 2 dirty files and 0 unpushed commits, got %+v", dirtyWIP)
	}

	// 4. Local commit without upstream falls back to origin/dev..HEAD -> UnpushedCommits=1, DirtyFiles=1.
	runGit(wtDir, "add", "README.md")
	runGit(wtDir, "commit", "-m", "wip commit 1")
	unpushedNoUpstream := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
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
	unpushedUpstream := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 54, "")
	if unpushedUpstream == nil || unpushedUpstream.DirtyFiles != 1 || unpushedUpstream.UnpushedCommits != 1 {
		t.Fatalf("expected 1 dirty file and 1 unpushed commit (via @{u}), got %+v", unpushedUpstream)
	}

	// 6. Branch-name fallback matches when prBranch matches checked-out worktree branch.
	branchMatched := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 999, "feat/issue-54")
	if branchMatched == nil || branchMatched.Branch != "feat/issue-54" || branchMatched.UnpushedCommits != 1 {
		t.Fatalf("expected prBranch fallback match, got %+v", branchMatched)
	}

	// 7. Read-only invariant: dirty file still untouched on disk.
	if _, err := os.Stat(filepath.Join(wtDir, "wip.go")); err != nil {
		t.Fatalf("expected InspectIssueWorktreeWIP not to mutate worktree files: %v", err)
	}

	// 8. Detached HEAD worktree at pushed commit reports Branch="" and 0 unpushed commits when prBranch is supplied.
	runGit(wtDir, "push", "origin", "feat/issue-54")
	headSHA := runGit(wtDir, "rev-parse", "HEAD")
	runGit(wtDir, "checkout", "--force", "--detach", headSHA)
	runGit(wtDir, "clean", "-fd")
	detachedClean := pipeline.InspectIssueWorktreeWIP(ctx, repoDir, 54, "feat/issue-54")
	if detachedClean == nil || detachedClean.Branch != "" || detachedClean.DirtyFiles != 0 || detachedClean.UnpushedCommits != 0 {
		t.Fatalf("expected clean detached WIP with 0 unpushed commits, got %+v", detachedClean)
	}
}
