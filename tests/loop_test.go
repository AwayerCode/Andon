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
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/loop"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestLoopHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_LOOP_HELPER") != "1" {
		return
	}
	outPath := os.Getenv("LOOP_HELPER_OUT")
	if outPath != "" {
		payload := fmt.Sprintf("ANDON_ROLE=%s\nANDON_WORKER_ID=%s\nANDON_ISSUE=%s\n",
			os.Getenv("ANDON_ROLE"), os.Getenv("ANDON_WORKER_ID"), os.Getenv("ANDON_ISSUE"))
		_ = os.WriteFile(outPath, []byte(payload), 0o644)
	}
	if os.Getenv("LOOP_HELPER_STREAM") == "1" {
		fmt.Fprintln(os.Stdout, "\x1b[32mstdout-line-1\x1b[0m")
		fmt.Fprintln(os.Stderr, "\x1b[31mstderr-line-2\x1b[0m")
	}
	os.Exit(0)
}

func stubWorktreePreparer(wtRoot string) loop.WorktreePreparer {
	return func(_ context.Context, repoRoot string, _ *shared.Config, issueNum int, linkedPR *github.PRSummary) (loop.WorktreeInfo, error) {
		dir := wtRoot
		if dir == "" {
			dir = repoRoot
		}
		branch := fmt.Sprintf("feat/issue-%d", issueNum)
		if linkedPR != nil && strings.TrimSpace(linkedPR.HeadRefName) != "" {
			branch = strings.TrimSpace(linkedPR.HeadRefName)
		}
		return loop.WorktreeInfo{Path: dir, Branch: branch}, nil
	}
}

func noopWorktreePruner(_ context.Context, _ string, _ []github.IssueSummary, _ map[int]bool) ([]string, error) {
	return nil, nil
}

func TestConfig_LoopsReworkLimitAndClaimTimeout(t *testing.T) {
	tmp := t.TempDir()
	writeCfg := func(name, content string) (*shared.Config, error) {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return shared.LoadConfigFromFile(tmp, p)
	}

	validYAML := `branches:
  dev: dev
  prod: main
reworkLimit: 4
claimTimeout: 45m
loops:
  default:
    agent: agy
    model: gemini-pro
    effort: medium
    timeout: 12m
    interval: 20s
  implement:
    agent: codex
    model: gpt-5
    effort: high
    timeout: 25m
    count: 2
  verify:
    agent: claude
    interval: 15s
    count: 0
`
	cfg, err := writeCfg("valid.yaml", validYAML)
	if err != nil {
		t.Fatalf("LoadConfigFromFile valid loops config failed: %v", err)
	}
	if cfg.EffectiveReworkLimit() != 4 {
		t.Fatalf("EffectiveReworkLimit = %d, want 4", cfg.EffectiveReworkLimit())
	}
	if cfg.EffectiveLoopCount("design") != 1 || cfg.EffectiveLoopCount("implement") != 2 || cfg.EffectiveLoopCount("verify") != 0 {
		t.Fatalf("unexpected loop counts: design=%d implement=%d verify=%d",
			cfg.EffectiveLoopCount("design"), cfg.EffectiveLoopCount("implement"), cfg.EffectiveLoopCount("verify"))
	}
	designRole := cfg.EffectiveLoopRole("design")
	if designRole.Agent != "agy" || designRole.Model != "gemini-pro" || designRole.Effort != "medium" || designRole.Timeout != "12m" || designRole.Interval != "20s" {
		t.Fatalf("unexpected design role config: %+v", designRole)
	}
	implRole := cfg.EffectiveLoopRole("implement")
	if implRole.Agent != "codex" || implRole.Model != "gpt-5" || implRole.Effort != "high" || implRole.Timeout != "25m" || implRole.Interval != "20s" {
		t.Fatalf("unexpected implement role config: %+v", implRole)
	}
	verRole := cfg.EffectiveLoopRole("verify")
	if verRole.Agent != "claude" || verRole.Model != "gemini-pro" || verRole.Interval != "15s" {
		t.Fatalf("unexpected verify role config: %+v", verRole)
	}

	if _, err := writeCfg("legacy-auto.yaml", `branches:
  dev: dev
  prod: main
auto:
  maxRounds: 5
`); err == nil || !strings.Contains(err.Error(), "field auto not found") {
		t.Fatalf("expected legacy auto config to be rejected, got: %v", err)
	}
}

func TestLoop_WorkerIDRuntimeSpecAndEnv(t *testing.T) {
	w1 := loop.GenerateWorkerID("implement")
	w2 := loop.GenerateWorkerID("implement")
	if w1 == w2 || !strings.HasPrefix(w1, "implement-") || strings.ContainsAny(w1, " \t\r\n") {
		t.Fatalf("expected distinct valid worker IDs, got w1=%q w2=%q", w1, w2)
	}

	agy, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: "agy", Model: "gemini-pro", Effort: "high"})
	if err != nil || agy.Name != "agy" || agy.PromptFlag != "-p" || !slices.Contains(agy.Args, "--model") || !slices.Contains(agy.Args, "--effort") {
		t.Fatalf("unexpected agy RuntimeSpec: (%+v, %v)", agy, err)
	}
	claude, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: "claude", Model: "sonnet"})
	if err != nil || claude.Name != "claude" || claude.PromptFlag != "" || !slices.Contains(claude.Args, "sonnet") {
		t.Fatalf("unexpected claude RuntimeSpec: (%+v, %v)", claude, err)
	}
	codex, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: "codex", Effort: "high"})
	if err != nil || codex.Name != "codex" || !slices.Contains(codex.Args, "model_reasoning_effort=high") {
		t.Fatalf("unexpected codex RuntimeSpec: (%+v, %v)", codex, err)
	}
	custom, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: `my-runner --flag "hello world"`})
	if err != nil || custom.Name != "my-runner" || !reflect.DeepEqual(custom.Args, []string{"--flag", "hello world"}) {
		t.Fatalf("unexpected custom RuntimeSpec: (%+v, %v)", custom, err)
	}

	env := loop.BuildRoleEnv([]string{"PATH=/bin", "ANDON_ROLE=stale", "OTHER=1"}, "verify", "verify-1", 77)
	foundRole, foundWorker, foundIssue, roleCount := "", "", "", 0
	for _, kv := range env {
		switch {
		case strings.HasPrefix(kv, "ANDON_ROLE="):
			foundRole = strings.TrimPrefix(kv, "ANDON_ROLE=")
			roleCount++
		case strings.HasPrefix(kv, "ANDON_WORKER_ID="):
			foundWorker = strings.TrimPrefix(kv, "ANDON_WORKER_ID=")
		case strings.HasPrefix(kv, "ANDON_ISSUE="):
			foundIssue = strings.TrimPrefix(kv, "ANDON_ISSUE=")
		}
	}
	if roleCount != 1 || foundRole != "verify" || foundWorker != "verify-1" || foundIssue != "77" {
		t.Fatalf("unexpected BuildRoleEnv output: role=%q(n=%d) worker=%q issue=%q", foundRole, roleCount, foundWorker, foundIssue)
	}
}

func TestLoop_BuildTaskPromptInjectsSkillIssueAndPRReviewContext(t *testing.T) {
	repoRoot := t.TempDir()
	skillDir := filepath.Join(repoRoot, ".agents", "skills", "andon-implement")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	projectSkill := "# Custom Project Implement Skill\nFollow strict scope discipline."
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(projectSkill), 0o644); err != nil {
		t.Fatal(err)
	}

	issue := github.IssueSummary{
		Number: 150,
		Title:  "Build Team dispatcher",
		URL:    "https://github.com/AwayerCode/Andon/issues/150",
		State:  "OPEN",
		Body:   "```yaml\nscope:\n  - source/loop\ninvariants:\n  - stateless\nnon_goals:\n  - none\nacceptance:\n  - passes\n```\n\n## Goal\nImplement Team.",
	}
	pr := &github.PRSummary{
		Number:         201,
		Title:          "feat(loop): team dispatcher",
		URL:            "https://github.com/AwayerCode/Andon/pull/201",
		State:          "OPEN",
		BaseRefName:    "dev",
		HeadRefName:    "feat/issue-150",
		HeadRefOID:     "deadbeef1234",
		Mergeable:      "MERGEABLE",
		ReviewDecision: "CHANGES_REQUESTED",
		StatusCheckRollup: []github.StatusCheckRecord{
			{Name: "Vet & Test", Status: "COMPLETED", Conclusion: "FAILURE"},
			{Name: "Design Check", Status: "COMPLETED", Conclusion: "SUCCESS"},
		},
		Reviews: []github.ReviewRecord{
			{
				State:       "CHANGES_REQUESTED",
				Body:        "## Verdict: REQUEST_CHANGES\nOld stale blocker on commit 1111.",
				SubmittedAt: "2026-12-08T09:00:00Z",
				Commit:      &github.ReviewCommit{OID: "1111aaaa"},
			},
			{
				State:       "CHANGES_REQUESTED",
				Body:        "## Verdict: REQUEST_CHANGES\nBlocker: fix scope overlap edge case on latest HEAD.",
				SubmittedAt: "2026-12-08T10:00:00Z",
				Commit:      &github.ReviewCommit{OID: "deadbeef1234"},
			},
		},
	}

	prompt, err := loop.BuildTaskPrompt(loop.PromptContext{
		RepoRoot:    repoRoot,
		Role:        github.RoleImplement,
		WorkerID:    "implement-1",
		WorkDir:     "/external/.andon-worktrees/repo-issue-150",
		Issue:       issue,
		LinkedPR:    pr,
		ReworkRound: 1,
		ReworkLimit: 3,
	})
	if err != nil {
		t.Fatalf("BuildTaskPrompt failed: %v", err)
	}
	if strings.Contains(prompt, "\x1b[") {
		t.Fatalf("prompt must contain zero ANSI escape codes")
	}
	for _, want := range []string{
		projectSkill,
		"#150",
		"Build Team dispatcher",
		"scope:\n  - source/loop",
		"Linked Pull Request (#201)",
		"feat/issue-150",
		"deadbeef1234",
		"Vet & Test(FAILURE)",
		"Blocker: fix scope overlap edge case on latest HEAD.",
		"/external/.andon-worktrees/repo-issue-150",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing expected segment %q;\nprompt:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "Old stale blocker on commit 1111.") {
		t.Fatalf("expected only latest REQUEST_CHANGES commit comments, but stale commit comment leaked")
	}

	// Verify embedded skill fallback when project-local .agents/skills/andon-verify/SKILL.md is absent.
	verifyPrompt, err := loop.BuildTaskPrompt(loop.PromptContext{
		RepoRoot: repoRoot,
		Role:     github.RoleVerify,
		WorkerID: "verify-1",
		Issue:    issue,
		LinkedPR: pr,
	})
	if err != nil {
		t.Fatalf("BuildTaskPrompt embedded fallback failed: %v", err)
	}
	if !strings.Contains(verifyPrompt, "andon-verify") || !strings.Contains(verifyPrompt, "Vet & Test(FAILURE)") {
		t.Fatalf("expected embedded verify skill and CI summary in prompt")
	}
}

func initGitTestRepoWithRemote(t *testing.T) (mainRepo, bareRemote string) {
	t.Helper()
	base := t.TempDir()
	bareRemote = filepath.Join(base, "origin.git")
	mainRepo = filepath.Join(base, "sample-repo")

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=AndonTest",
			"GIT_AUTHOR_EMAIL=test@andon.local",
			"GIT_COMMITTER_NAME=AndonTest",
			"GIT_COMMITTER_EMAIL=test@andon.local",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s in %s failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.MkdirAll(bareRemote, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(bareRemote, "init", "--bare")

	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "init", "-b", "dev")
	runGit(mainRepo, "remote", "add", "origin", bareRemote)

	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte("deps/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", "README.md", ".gitignore")
	runGit(mainRepo, "commit", "-m", "init dev")
	runGit(mainRepo, "push", "-u", "origin", "dev")

	// Create gitignored dependency dir to exercise CoW cloning.
	if err := os.MkdirAll(filepath.Join(mainRepo, "deps", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "deps", "pkg", "index.txt"), []byte("cached-dep"), 0o644); err != nil {
		t.Fatal(err)
	}
	return mainRepo, bareRemote
}

func TestLoop_WorktreeLifecycleIsolationReworkReuseAndPruning(t *testing.T) {
	mainRepo, _ := initGitTestRepoWithRemote(t)
	cfg := &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
		Worktree: shared.WorktreeConfig{CloneDirs: []string{"deps/pkg"}},
	}

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=AndonTest",
			"GIT_AUTHOR_EMAIL=test@andon.local",
			"GIT_COMMITTER_NAME=AndonTest",
			"GIT_COMMITTER_EMAIL=test@andon.local",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s in %s failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	// 1. Initial implement worktree created strictly outside repoRoot at <repoParent>/.andon-worktrees/<repo>-issue-<N>.
	wt1, err := loop.PrepareImplementWorktree(context.Background(), mainRepo, cfg, 42, nil)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree initial failed: %v", err)
	}
	wantPath, err := loop.IssueWorktreePath(mainRepo, 42)
	if err != nil {
		t.Fatal(err)
	}
	if wt1.Path != wantPath || wt1.Branch != "feat/issue-42" || wt1.Reused {
		t.Fatalf("unexpected initial WorktreeInfo: %+v (want path=%s)", wt1, wantPath)
	}
	if strings.HasPrefix(wt1.Path, mainRepo+string(os.PathSeparator)) {
		t.Fatalf("worktree path %s must live strictly outside repoRoot %s", wt1.Path, mainRepo)
	}
	if status := runGit(mainRepo, "status", "--porcelain"); status != "" {
		t.Fatalf("creating external worktree polluted main repo git status: %q", status)
	}
	if err := os.MkdirAll(filepath.Join(wt1.Path, "deps"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Re-run CoW planning via PrepareImplementWorktree on existing worktree after parent dir exists.
	wt1Reuse, err := loop.PrepareImplementWorktree(context.Background(), mainRepo, cfg, 42, nil)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree reuse failed: %v", err)
	}
	if !wt1Reuse.Reused {
		t.Fatalf("expected second prepare to reuse worktree, got %+v", wt1Reuse)
	}
	// Verify CoW clone either succeeded (macOS APFS / Linux reflink) or warned cleanly without failing.
	if len(wt1Reuse.Cloned) > 0 {
		raw, err := os.ReadFile(filepath.Join(wt1Reuse.Path, "deps", "pkg", "index.txt"))
		if err != nil || string(raw) != "cached-dep" {
			t.Fatalf("expected CoW cloned dep file, got (%q, %v)", string(raw), err)
		}
	}

	// 2. Push a PR branch commit to origin and verify rework round fetches & checks out linked PR headRefName.
	runGit(wt1.Path, "checkout", "-b", "fix/custom-pr-branch")
	if err := os.WriteFile(filepath.Join(wt1.Path, "work.txt"), []byte("round-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(wt1.Path, "add", "work.txt")
	runGit(wt1.Path, "commit", "-m", "round 1")
	runGit(wt1.Path, "push", "-u", "origin", "fix/custom-pr-branch")
	prHeadSHA := runGit(wt1.Path, "rev-parse", "HEAD")

	// Move worktree onto a different commit to verify rework explicitly checks out PR headRefName from origin.
	runGit(wt1.Path, "checkout", "feat/issue-42")
	reworkPR := &github.PRSummary{Number: 99, HeadRefName: "fix/custom-pr-branch", HeadRefOID: prHeadSHA}
	wtRework, err := loop.PrepareImplementWorktree(context.Background(), mainRepo, cfg, 42, reworkPR)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree rework failed: %v", err)
	}
	if !wtRework.Reused || wtRework.Branch != "fix/custom-pr-branch" {
		t.Fatalf("expected rework to reuse worktree on fix/custom-pr-branch, got %+v", wtRework)
	}
	if gotBranch := runGit(wtRework.Path, "branch", "--show-current"); gotBranch != "fix/custom-pr-branch" {
		t.Fatalf("expected branch fix/custom-pr-branch, got %q", gotBranch)
	}
	if gotSHA := runGit(wtRework.Path, "rev-parse", "HEAD"); gotSHA != prHeadSHA {
		t.Fatalf("expected HEAD %s, got %s", prHeadSHA, gotSHA)
	}

	// 3. Create a second worktree for Issue #43 and a third for Issue #44, plus an unrelated repo dir.
	wt43, err := loop.PrepareImplementWorktree(context.Background(), mainRepo, cfg, 43, nil)
	if err != nil {
		t.Fatal(err)
	}
	wt44, err := loop.PrepareImplementWorktree(context.Background(), mainRepo, cfg, 44, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseDir, err := loop.WorktreeBaseDir(mainRepo)
	if err != nil {
		t.Fatal(err)
	}
	unrelatedDir := filepath.Join(baseDir, "other-repo-issue-42")
	if err := os.MkdirAll(unrelatedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Issue #42 is absent from openIssues (closed); Issue #43 is status::done; Issue #44 is open in-progress.
	openIssues := []github.IssueSummary{
		makeTestIssueSummary(t, 43, "OPEN", github.LabelTaskVerify, github.LabelStatusDone),
		makeTestIssueSummary(t, 44, "OPEN", github.LabelTaskImplement, github.LabelStatusTodo),
	}
	pruned, err := loop.PruneClosedWorktrees(context.Background(), mainRepo, openIssues, nil)
	if err != nil {
		t.Fatalf("PruneClosedWorktrees failed: %v", err)
	}
	if len(pruned) != 2 || !slices.Contains(pruned, wt1.Path) || !slices.Contains(pruned, wt43.Path) {
		t.Fatalf("expected issues #42 and #43 pruned, got %v", pruned)
	}
	if _, err := os.Stat(wt1.Path); !os.IsNotExist(err) {
		t.Fatalf("expected closed issue #42 worktree removed")
	}
	if _, err := os.Stat(wt43.Path); !os.IsNotExist(err) {
		t.Fatalf("expected status::done issue #43 worktree removed")
	}
	if _, err := os.Stat(wt44.Path); err != nil {
		t.Fatalf("expected open issue #44 worktree preserved, got err=%v", err)
	}
	if _, err := os.Stat(unrelatedDir); err != nil {
		t.Fatalf("expected unrelated repo worktree preserved, got err=%v", err)
	}
}

func makeTestIssueSummary(t *testing.T, num int, state string, labels ...string) github.IssueSummary {
	t.Helper()
	lbls := make([]map[string]string, 0, len(labels))
	for _, l := range labels {
		lbls = append(lbls, map[string]string{"name": l})
	}
	raw, err := json.Marshal(map[string]any{
		"number": num,
		"state":  state,
		"labels": lbls,
	})
	if err != nil {
		t.Fatal(err)
	}
	var iss github.IssueSummary
	if err := json.Unmarshal(raw, &iss); err != nil {
		t.Fatal(err)
	}
	return iss
}

type mockLoopGitHub struct {
	mu          sync.Mutex
	issues      map[int]*mockIssueRec
	prs         []github.PRSummary
	ghWrites    int
	listCalls   int
	onIssueList func(callNum int)
}

type mockIssueRec struct {
	Number   int
	Title    string
	Body     string
	URL      string
	State    string
	Labels   []string
	Comments []github.ReviewRecord
}

func (m *mockLoopGitHub) executor(repoRoot string) shared.CommandExecutor {
	return func(ctx context.Context, _, stdin, name string, args ...string) (string, string, error) {
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name != "gh" || len(args) < 2 {
			return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
		}
		switch args[0] + " " + args[1] {
		case "issue list":
			m.mu.Lock()
			m.listCalls++
			callNum := m.listCalls
			hook := m.onIssueList
			list := make([]map[string]any, 0, len(m.issues))
			for _, iss := range m.issues {
				if !strings.EqualFold(iss.State, "OPEN") {
					continue
				}
				list = append(list, m.issueToMap(iss))
			}
			m.mu.Unlock()
			raw, _ := json.Marshal(list)
			if hook != nil {
				hook(callNum)
			}
			return string(raw), "", nil
		case "pr list":
			m.mu.Lock()
			var open []github.PRSummary
			for _, pr := range m.prs {
				if pr.State == "" || strings.EqualFold(pr.State, "OPEN") {
					open = append(open, pr)
				}
			}
			m.mu.Unlock()
			raw, _ := json.Marshal(open)
			return string(raw), "", nil
		case "issue view":
			var num int
			_, _ = fmt.Sscanf(args[2], "%d", &num)
			m.mu.Lock()
			iss, ok := m.issues[num]
			var out []byte
			if ok {
				out, _ = json.Marshal(m.issueToMap(iss))
			}
			m.mu.Unlock()
			if !ok {
				return "", "not found", errors.New("not found")
			}
			return string(out), "", nil
		case "issue comment":
			var num int
			_, _ = fmt.Sscanf(args[2], "%d", &num)
			m.mu.Lock()
			m.ghWrites++
			iss := m.issues[num]
			iss.Comments = append(iss.Comments, github.ReviewRecord{
				Body:      stdin,
				CreatedAt: time.Now().UTC().Format(time.RFC3339),
			})
			m.mu.Unlock()
			return "", "", nil
		case "issue edit":
			var num int
			_, _ = fmt.Sscanf(args[2], "%d", &num)
			m.mu.Lock()
			m.ghWrites++
			iss := m.issues[num]
			for i := 0; i < len(args); i++ {
				if args[i] == "--remove-label" && i+1 < len(args) {
					rem := args[i+1]
					filtered := iss.Labels[:0]
					for _, cur := range iss.Labels {
						if !strings.EqualFold(cur, rem) {
							filtered = append(filtered, cur)
						}
					}
					iss.Labels = filtered
				}
				if args[i] == "--add-label" && i+1 < len(args) {
					add := args[i+1]
					if !slices.ContainsFunc(iss.Labels, func(s string) bool { return strings.EqualFold(s, add) }) {
						iss.Labels = append(iss.Labels, add)
					}
				}
			}
			m.mu.Unlock()
			return "", "", nil
		case "label create":
			m.mu.Lock()
			m.ghWrites++
			m.mu.Unlock()
			return "", "", nil
		}
		return "", "", errors.New("unexpected gh args: " + strings.Join(args, " "))
	}
}

func (m *mockLoopGitHub) issueToMap(iss *mockIssueRec) map[string]any {
	lbls := make([]map[string]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		lbls = append(lbls, map[string]string{"name": l})
	}
	return map[string]any{
		"number":   iss.Number,
		"title":    iss.Title,
		"body":     iss.Body,
		"url":      iss.URL,
		"state":    iss.State,
		"labels":   lbls,
		"comments": append([]github.ReviewRecord(nil), iss.Comments...),
	}
}

func (m *mockLoopGitHub) labelsFor(num int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.issues[num] == nil {
		return nil
	}
	return append([]string(nil), m.issues[num].Labels...)
}

func TestLoop_DryRunCandidateFiltering(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			10: {Number: 10, Title: "Todo impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			11: {Number: 11, Title: "InProgress impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusInProgress}},
			12: {Number: 12, Title: "Blocked impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusBlock}},
			13: {Number: 13, Title: "Design todo", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskDesign, github.LabelStatusTodo}},
			14: {Number: 14, Title: "Exempt impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo, "exempt:trivial"}},
			15: {Number: 15, Title: "Second todo impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			16: {Number: 16, Title: "Malformed missing status", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	runner, err := loop.NewRunner(loop.Options{
		RepoRoot: repoRoot,
		Config:   cfg,
		Role:     github.RoleImplement,
		DryRun:   true,
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}
	res, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce dry-run failed: %v", err)
	}
	if res.Action != "dry-run" || res.TargetTask != github.LabelTaskImplement || !reflect.DeepEqual(res.Candidates, []int{10, 15}) {
		t.Fatalf("expected dry-run targetTask=%s candidates=[10, 15], got %+v", github.LabelTaskImplement, res)
	}
	if mock.ghWrites != 0 {
		t.Fatalf("dry-run must perform zero GitHub writes, got %d", mock.ghWrites)
	}
}

func TestLoop_TaskStatusLifecycleAndRouting(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence: [make test]\n```\n"

	t.Run("design_keep_done_and_noop_block", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Design blocked dep", Body: "raw idea", State: "OPEN", Labels: []string{github.LabelTaskDesign, github.LabelStatusTodo}},
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			RepoRoot: repoRoot,
			Config:   cfg,
			Role:     github.RoleDesign,
			Once:     true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.issues[42].Body = validBody
				mock.issues[42].Labels = []string{github.LabelTaskDesign, github.LabelStatusDone}
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("design RunOnce failed: %v", err)
		}
		if res.Action != "completed" || res.FinalTask != github.LabelTaskDesign || res.FinalStatus != github.LabelStatusDone {
			t.Fatalf("expected completed task::design + status::done, got %+v", res)
		}

		// No-op design run -> blocks in place on task::design + status::block.
		mock.mu.Lock()
		mock.issues[42].Labels = []string{github.LabelTaskDesign, github.LabelStatusTodo}
		mock.mu.Unlock()
		runner2, _ := loop.NewRunner(loop.Options{
			RepoRoot: repoRoot,
			Config:   cfg,
			Role:     github.RoleDesign,
			Once:     true,
			Invoker:  func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		res2, err := runner2.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("design noop RunOnce failed: %v", err)
		}
		if res2.Action != "blocked" || res2.FinalTask != github.LabelTaskDesign || res2.FinalStatus != github.LabelStatusBlock {
			t.Fatalf("expected task::design + status::block on noop, got %+v", res2)
		}
	})

	t.Run("implement_happy_path_and_rework_routing", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Build loop", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		var gotRole, gotPrompt, gotWorkDir string
		runner, err := loop.NewRunner(loop.Options{
			RepoRoot:        repoRoot,
			Config:          cfg,
			Role:            github.RoleImplement,
			Once:            true,
			PrepareWorktree: stubWorktreePreparer("/tmp/ext-wt-42"),
			Invoker: func(_ context.Context, req loop.RuntimeRequest) error {
				for _, kv := range req.Env {
					if strings.HasPrefix(kv, "ANDON_ROLE=") {
						gotRole = strings.TrimPrefix(kv, "ANDON_ROLE=")
					}
				}
				gotPrompt = req.Prompt
				gotWorkDir = req.WorkDir

				// Verify status::in-progress is active while runtime runs.
				if !slices.Contains(mock.labelsFor(42), github.LabelStatusInProgress) {
					return errors.New("status::in-progress not set before invoking runtime")
				}
				// Simulate opening a non-Draft PR (without mutating labels directly).
				mock.mu.Lock()
				mock.prs = []github.PRSummary{{
					Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefName: "feat/issue-42", HeadRefOID: "aaa111", Body: validPRBody,
				}}
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("implement RunOnce failed: %v", err)
		}
		if gotRole != "implement" || gotWorkDir != "/tmp/ext-wt-42" || !strings.Contains(gotPrompt, "#42") {
			t.Fatalf("unexpected runtime injection: role=%q workDir=%q promptLen=%d", gotRole, gotWorkDir, len(gotPrompt))
		}
		if res.Action != "completed" || res.FinalTask != github.LabelTaskVerify || res.FinalStatus != github.LabelStatusTodo || res.LinkedPRNumber != 100 {
			t.Fatalf("expected implement completion -> task::verify + status::todo, got %+v", res)
		}

		// Rework commit advances HeadRefOID aaa111 -> bbb222 -> task::verify + status::todo.
		mock.mu.Lock()
		mock.issues[42].Labels = []string{github.LabelTaskImplement, github.LabelStatusTodo}
		mock.mu.Unlock()
		runnerRework, _ := loop.NewRunner(loop.Options{
			RepoRoot:        repoRoot,
			Config:          cfg,
			Role:            github.RoleImplement,
			Once:            true,
			PrepareWorktree: stubWorktreePreparer("/tmp/ext-wt-42"),
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.prs[0].HeadRefOID = "bbb222"
				mock.mu.Unlock()
				return nil
			},
		})
		resRework, err := runnerRework.RunOnce(context.Background())
		if err != nil || resRework.Action != "completed" || resRework.FinalTask != github.LabelTaskVerify || resRework.FinalStatus != github.LabelStatusTodo {
			t.Fatalf("expected rework push -> task::verify + status::todo, got (%+v, %v)", resRework, err)
		}

		// Unchanged HEAD on rework -> blocks in place on task::implement + status::block.
		mock.mu.Lock()
		mock.issues[42].Labels = []string{github.LabelTaskImplement, github.LabelStatusTodo}
		mock.mu.Unlock()
		runnerNoop, _ := loop.NewRunner(loop.Options{
			RepoRoot:        repoRoot,
			Config:          cfg,
			Role:            github.RoleImplement,
			Once:            true,
			PrepareWorktree: stubWorktreePreparer("/tmp/ext-wt-42"),
			Invoker:         func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		resNoop, err := runnerNoop.RunOnce(context.Background())
		if err != nil || resNoop.Action != "blocked" || resNoop.FinalTask != github.LabelTaskImplement || resNoop.FinalStatus != github.LabelStatusBlock {
			t.Fatalf("expected unchanged HEAD -> task::implement + status::block, got (%+v, %v)", resNoop, err)
		}
	})

	t.Run("verify_pending_ci_rework_rework_limit_and_stale_review", func(t *testing.T) {
		cfgLimit := *cfg
		cfgLimit.ReworkLimit = 2

		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Verify PR", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskVerify, github.LabelStatusTodo}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "aaa111", Body: validPRBody,
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "Vet & Test", Status: "IN_PROGRESS"}},
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		// 1. Approved on HEAD with pending CI -> waiting at task::verify + status::todo (NOT block).
		runnerWait, _ := loop.NewRunner(loop.Options{
			RepoRoot: repoRoot,
			Config:   &cfgLimit,
			Role:     github.RoleVerify,
			Once:     true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.prs[0].Reviews = []github.ReviewRecord{{
					State: "APPROVED", Body: "## Verdict: APPROVE", SubmittedAt: "2026-12-08T10:00:00Z", Commit: &github.ReviewCommit{OID: "aaa111"},
				}}
				mock.mu.Unlock()
				return nil
			},
		})
		resWait, err := runnerWait.RunOnce(context.Background())
		if err != nil || resWait.Action != "waiting" || resWait.FinalTask != github.LabelTaskVerify || resWait.FinalStatus != github.LabelStatusTodo {
			t.Fatalf("expected waiting at task::verify + status::todo, got (%+v, %v)", resWait, err)
		}

		// 2. REQUEST_CHANGES below reworkLimit (1/2) -> task::implement + status::todo.
		runnerRework, _ := loop.NewRunner(loop.Options{
			RepoRoot: repoRoot,
			Config:   &cfgLimit,
			Role:     github.RoleVerify,
			Once:     true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.prs[0].Reviews = append(mock.prs[0].Reviews, github.ReviewRecord{
					State: "CHANGES_REQUESTED", Body: "## Verdict: REQUEST_CHANGES", SubmittedAt: "2026-12-08T10:05:00Z", Commit: &github.ReviewCommit{OID: "aaa111"},
				})
				mock.mu.Unlock()
				return nil
			},
		})
		resRework, err := runnerRework.RunOnce(context.Background())
		if err != nil || resRework.Action != "reworked" || resRework.FinalTask != github.LabelTaskImplement || resRework.FinalStatus != github.LabelStatusTodo {
			t.Fatalf("expected rework -> task::implement + status::todo, got (%+v, %v)", resRework, err)
		}

		// 3. Stale REQUEST_CHANGES on old commit aaa111 while HEAD is bbb222 -> blocks (no ping-pong).
		mock.mu.Lock()
		mock.issues[42].Labels = []string{github.LabelTaskVerify, github.LabelStatusTodo}
		mock.prs[0].HeadRefOID = "bbb222"
		mock.prs[0].StatusCheckRollup = []github.StatusCheckRecord{{Name: "Vet & Test", Status: "COMPLETED", Conclusion: "SUCCESS"}}
		mock.mu.Unlock()
		runnerStale, _ := loop.NewRunner(loop.Options{
			RepoRoot: repoRoot,
			Config:   &cfgLimit,
			Role:     github.RoleVerify,
			Once:     true,
			Invoker:  func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		resStale, err := runnerStale.RunOnce(context.Background())
		if err != nil || resStale.Action != "blocked" || resStale.FinalTask != github.LabelTaskVerify || resStale.FinalStatus != github.LabelStatusBlock {
			t.Fatalf("expected stale review noop to block (not ping-pong), got (%+v, %v)", resStale, err)
		}

		// 4. Rework limit reached (2/2) -> task::verify + status::block.
		mock.mu.Lock()
		mock.issues[42].Labels = []string{github.LabelTaskVerify, github.LabelStatusTodo}
		mock.prs[0].Reviews = append(mock.prs[0].Reviews, github.ReviewRecord{
			State: "CHANGES_REQUESTED", Body: "## Verdict: REQUEST_CHANGES", SubmittedAt: "2026-12-08T10:10:00Z", Commit: &github.ReviewCommit{OID: "bbb222"},
		})
		mock.mu.Unlock()
		resLimit, err := runnerStale.RunOnce(context.Background())
		if err != nil || resLimit.Action != "blocked" || resLimit.FinalStatus != github.LabelStatusBlock || !strings.Contains(resLimit.Reason, "rework limit") {
			t.Fatalf("expected rework limit block (2/2), got (%+v, %v)", resLimit, err)
		}
	})

	t.Run("per_role_timeout_blocks_issue", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Slow task", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskDesign, github.LabelStatusTodo}},
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			RepoRoot: repoRoot,
			Config:   cfg,
			Role:     github.RoleDesign,
			Timeout:  25 * time.Millisecond,
			Invoker: func(ctx context.Context, _ loop.RuntimeRequest) error {
				<-ctx.Done()
				return ctx.Err()
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("timeout RunOnce returned error: %v", err)
		}
		if res.Action != "blocked" || res.FinalTask != github.LabelTaskDesign || res.FinalStatus != github.LabelStatusBlock || !strings.Contains(res.Reason, "timed out") {
			t.Fatalf("expected timeout block, got %+v", res)
		}
	})
}

func TestLoop_RealSubprocessEnvAndStreamingLogs(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	exePath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "helper-env.txt")
	t.Setenv("GO_WANT_LOOP_HELPER", "1")
	t.Setenv("LOOP_HELPER_OUT", outFile)
	t.Setenv("LOOP_HELPER_STREAM", "1")

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "Env and streaming check", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskDesign, github.LabelStatusTodo}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	var (
		logMu sync.Mutex
		lines []string
	)
	runner, err := loop.NewRunner(loop.Options{
		RepoRoot:      repoRoot,
		Config:        cfg,
		Role:          github.RoleDesign,
		WorkerID:      "design-1",
		ExplicitAgent: fmt.Sprintf("%q -test.run=^TestLoopHelperProcess$", exePath),
		Once:          true,
		Timeout:       30 * time.Second,
		LogSink: func(line string) {
			logMu.Lock()
			lines = append(lines, line)
			logMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce with real subprocess failed: %v", err)
	}

	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("helper subprocess did not write env capture file: %v", err)
	}
	got := string(raw)
	for _, want := range []string{"ANDON_ROLE=design\n", "ANDON_WORKER_ID=design-1\n", "ANDON_ISSUE=42\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("real subprocess missing %q; got:\n%s", want, got)
		}
	}

	logMu.Lock()
	captured := strings.Join(lines, "\n")
	logMu.Unlock()
	if !strings.Contains(captured, "stdout-line-1") || !strings.Contains(captured, "stderr-line-2") {
		t.Fatalf("expected streamed stdout and stderr lines, got:\n%s", captured)
	}
	if strings.Contains(captured, "\x1b[") {
		t.Fatalf("streamed log lines must strip ANSI codes, got:\n%q", captured)
	}
}

func TestLoop_ContextCancellationRevertsInProgressToTodo(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "Interruptible task", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	ctx, cancel := context.WithCancel(context.Background())
	runner, err := loop.NewRunner(loop.Options{
		RepoRoot:        repoRoot,
		Config:          cfg,
		Role:            github.RoleImplement,
		WorkerID:        "implement-1",
		Once:            true,
		PrepareWorktree: stubWorktreePreparer(repoRoot),
		Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
			cancel()
			return context.Canceled
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, runErr := runner.RunOnce(ctx)
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got (%+v, %v)", res, runErr)
	}
	labels := mock.labelsFor(42)
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusTodo) || slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusInProgress) {
		t.Fatalf("cancellation must revert status::in-progress -> status::todo (never status::block), got labels=%v", labels)
	}
}

func TestLoop_MissingAgentFailsFastBeforeClaiming(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "No agent on PATH", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANDON_AGENT", "")

	runner, err := loop.NewRunner(loop.Options{
		RepoRoot: repoRoot,
		Config:   cfg,
		Role:     github.RoleImplement,
		Once:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.RunOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no supported agent CLI found") {
		t.Fatalf("expected missing agent CLI error, got: %v", err)
	}
	if mock.ghWrites != 0 {
		t.Fatalf("missing agent CLI must fail fast with 0 GitHub writes, got %d", mock.ghWrites)
	}
}

func TestTeam_RosterInitAndPureJSONDTOs(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	c2, c0 := 2, 0
	cfg.Loops.Implement.Count = &c2
	cfg.Loops.Verify.Count = &c0

	team, err := loop.NewTeam(loop.TeamOptions{
		RepoRoot: repoRoot,
		Config:   cfg,
	})
	if err != nil {
		t.Fatalf("NewTeam failed: %v", err)
	}

	snap := team.Snapshot()
	if snap.RepoRoot != repoRoot || snap.IdleCount != 3 || len(snap.Agents) != 3 {
		t.Fatalf("unexpected initial TeamSnapshot: %+v", snap)
	}
	ids := []string{snap.Agents[0].WorkerID, snap.Agents[1].WorkerID, snap.Agents[2].WorkerID}
	wantIDs := []string{"design-1", "implement-1", "implement-2"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("roster IDs = %v, want %v", ids, wantIDs)
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal(TeamSnapshot) failed: %v", err)
	}
	if strings.Contains(string(raw), "\x1b") || !strings.Contains(string(raw), `"workerId":"implement-2"`) {
		t.Fatalf("unexpected TeamSnapshot JSON: %s", string(raw))
	}
}

func TestTeam_ScopesOverlapMatrixAndConcurrentDispatchGuard(t *testing.T) {
	cases := []struct {
		name string
		a, b []string
		want bool
	}{
		{"identical_dir", []string{"source/loop"}, []string{"source/loop/"}, true},
		{"parent_child", []string{"source/loop"}, []string{"source/loop/team.go"}, true},
		{"sibling_prefix_disjoint", []string{"source/loop"}, []string{"source/loop_extra"}, false},
		{"distinct_dirs", []string{"source/loop"}, []string{"source/cli/loop.go"}, false},
		{"root_wildcard", []string{"."}, []string{"source/cli/loop.go"}, true},
		{"glob_matching_file", []string{"source/cli/*.go"}, []string{"source/cli/loop.go"}, true},
		{"glob_matching_dir", []string{"source/cli/*.go"}, []string{"source/cli"}, true},
		{"glob_disjoint_dir", []string{"source/cli/*.go"}, []string{"source/loop/team.go"}, false},
		{"root_glob_vs_nested", []string{"*.go"}, []string{"source/loop/team.go"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := loop.ScopesOverlap(tc.a, tc.b); got != tc.want {
				t.Fatalf("ScopesOverlap(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}

	repoRoot, cfg := setupTestRepo(t)
	c0, c3 := 0, 3
	cfg.Loops.Design.Count = &c0
	cfg.Loops.Verify.Count = &c0
	cfg.Loops.Implement.Count = &c3

	makeBody := func(scope string) string {
		return fmt.Sprintf("```yaml\nscope:\n  - %s\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n", scope)
	}

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			9:  {Number: 9, Title: "In verify with open PR", Body: makeBody("source/github"), State: "OPEN", Labels: []string{github.LabelTaskVerify, github.LabelStatusTodo}},
			10: {Number: 10, Title: "Loop pkg", Body: makeBody("source/loop"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			11: {Number: 11, Title: "Overlaps #10", Body: makeBody("source/loop/team.go"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			12: {Number: 12, Title: "Disjoint cli", Body: makeBody("source/cli/loop.go"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			13: {Number: 13, Title: "Overlaps open PR #9", Body: makeBody("source/github/gate.go"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			14: {Number: 14, Title: "Rework with own open PR", Body: makeBody("source/hook"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
		},
		prs: []github.PRSummary{
			{Number: 209, State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa111", Body: "```yaml\nissue: \"#9\"\ndeviations: none\nevidence: [ok]\n```\n"},
			{Number: 214, State: "OPEN", BaseRefName: "dev", HeadRefOID: "bbb222", Body: "```yaml\nissue: \"#14\"\ndeviations: none\nevidence: [ok]\n```\n"},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	releaseWorkers := make(chan struct{})
	var startedCount atomic.Int32
	allStarted := make(chan struct{})

	team, err := loop.NewTeam(loop.TeamOptions{
		RepoRoot:        repoRoot,
		Config:          cfg,
		PrepareWorktree: stubWorktreePreparer(repoRoot),
		PruneWorktrees:  noopWorktreePruner,
		Invoker: func(ctx context.Context, req loop.RuntimeRequest) error {
			if startedCount.Add(1) == 3 {
				close(allStarted)
			}
			select {
			case <-releaseWorkers:
			case <-ctx.Done():
				return ctx.Err()
			}
			// Advance issue to task::verify + status::todo so run completes cleanly.
			mock.mu.Lock()
			mock.issues[req.Issue.Number].Labels = []string{github.LabelTaskVerify, github.LabelStatusTodo}
			mock.prs = append(mock.prs, github.PRSummary{
				Number: 300 + req.Issue.Number, State: "OPEN", BaseRefName: "dev", HeadRefOID: "ccc333",
				Body: fmt.Sprintf("```yaml\nissue: \"#%d\"\ndeviations: none\nevidence: [ok]\n```\n", req.Issue.Number),
			})
			mock.mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	report, err := team.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if !reflect.DeepEqual(report.DispatchedIssues, []int{10, 12, 14}) {
		t.Fatalf("expected dispatched [10, 12, 14], got %v", report.DispatchedIssues)
	}
	if !reflect.DeepEqual(report.DeferredScopeConflicts, []int{11, 13}) {
		t.Fatalf("expected deferred scope conflicts [11, 13], got %v", report.DeferredScopeConflicts)
	}

	select {
	case <-allStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for 3 disjoint implement workers to start")
	}

	close(releaseWorkers)
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := team.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}

func TestTeam_OrphanInProgressSelfHealing(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	c0, c1 := 0, 1
	cfg.Loops.Design.Count = &c0
	cfg.Loops.Verify.Count = &c0
	cfg.Loops.Implement.Count = &c1

	validBody := "```yaml\nscope: [source/loop]\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n"
	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			55: {Number: 55, Title: "Orphan after crash", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusInProgress}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	dispatched := make(chan int, 1)
	team, err := loop.NewTeam(loop.TeamOptions{
		RepoRoot:        repoRoot,
		Config:          cfg,
		PrepareWorktree: stubWorktreePreparer(repoRoot),
		PruneWorktrees:  noopWorktreePruner,
		Invoker: func(_ context.Context, req loop.RuntimeRequest) error {
			dispatched <- req.Issue.Number
			mock.mu.Lock()
			mock.issues[55].Labels = []string{github.LabelTaskVerify, github.LabelStatusTodo}
			mock.prs = []github.PRSummary{{
				Number: 505, State: "OPEN", BaseRefName: "dev", HeadRefOID: "eee555",
				Body: "```yaml\nissue: \"#55\"\ndeviations: none\nevidence: [ok]\n```\n",
			}}
			mock.mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	report, err := team.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if !reflect.DeepEqual(report.HealedIssues, []int{55}) {
		t.Fatalf("expected orphan issue #55 healed, got %v", report.HealedIssues)
	}
	if !reflect.DeepEqual(report.DispatchedIssues, []int{55}) {
		t.Fatalf("expected healed issue #55 dispatched immediately, got %v", report.DispatchedIssues)
	}
	select {
	case num := <-dispatched:
		if num != 55 {
			t.Fatalf("expected issue #55 dispatched, got #%d", num)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for healed issue #55 to execute")
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := team.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}

func TestTeam_PauseResumeDismissAndShutdownLifecycle(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	c0, c1 := 0, 1
	cfg.Loops.Design.Count = &c0
	cfg.Loops.Verify.Count = &c0
	cfg.Loops.Implement.Count = &c1

	makeBody := func(scope string) string {
		return fmt.Sprintf("```yaml\nscope: [%s]\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n", scope)
	}
	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			70: {Number: 70, Title: "Graceful pause target", Body: makeBody("source/a"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			71: {Number: 71, Title: "Immediate dismiss target", Body: makeBody("source/b"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	started70 := make(chan struct{})
	finish70 := make(chan struct{})
	started71 := make(chan struct{})

	team, err := loop.NewTeam(loop.TeamOptions{
		RepoRoot:        repoRoot,
		Config:          cfg,
		PrepareWorktree: stubWorktreePreparer(repoRoot),
		PruneWorktrees:  noopWorktreePruner,
		Invoker: func(ctx context.Context, req loop.RuntimeRequest) error {
			switch req.Issue.Number {
			case 70:
				close(started70)
				<-finish70
				mock.mu.Lock()
				mock.issues[70].Labels = []string{github.LabelTaskVerify, github.LabelStatusTodo}
				mock.prs = append(mock.prs, github.PRSummary{
					Number: 700, State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa700",
					Body: "```yaml\nissue: \"#70\"\ndeviations: none\nevidence: [ok]\n```\n",
				})
				mock.mu.Unlock()
				return nil
			case 71:
				close(started71)
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. AddAgent dynamically adds implement-2 with model override.
	added, err := team.AddAgent(github.RoleImplement, loop.AgentOverride{Agent: "claude", Model: "sonnet"})
	if err != nil || added.WorkerID != "implement-2" || added.Model != "sonnet" {
		t.Fatalf("unexpected AddAgent result: (%+v, %v)", added, err)
	}

	// Poll dispatches #70 to implement-1 and #71 to implement-2.
	if _, err := team.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-started70
	<-started71

	// 2. Graceful PauseAgent on working implement-1: stays working with PausePending=true until task finishes.
	if err := team.PauseAgent("implement-1"); err != nil {
		t.Fatalf("PauseAgent failed: %v", err)
	}
	snap := team.Snapshot()
	var impl1Snap loop.AgentSnapshot
	for _, a := range snap.Agents {
		if a.WorkerID == "implement-1" {
			impl1Snap = a
		}
	}
	if impl1Snap.State != loop.AgentStateWorking || !impl1Snap.PausePending {
		t.Fatalf("expected implement-1 working with PausePending=true, got %+v", impl1Snap)
	}

	// Let #70 finish; implement-1 must transition to AgentStatePaused.
	close(finish70)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, a := range team.Snapshot().Agents {
			if a.WorkerID == "implement-1" && a.State == loop.AgentStatePaused {
				goto pausedOK
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for implement-1 to settle into paused state: %+v", team.Snapshot())
pausedOK:

	// 3. Immediate DismissAgent on working implement-2: cancels subprocess, reverts #71 to status::todo (NOT block), removes from roster.
	if err := team.DismissAgent("implement-2"); err != nil {
		t.Fatalf("DismissAgent failed: %v", err)
	}
	labels71 := mock.labelsFor(71)
	if !slices.Contains(labels71, github.LabelTaskImplement) || !slices.Contains(labels71, github.LabelStatusTodo) || slices.Contains(labels71, github.LabelStatusBlock) || slices.Contains(labels71, github.LabelStatusInProgress) {
		t.Fatalf("DismissAgent must revert #71 status::in-progress -> status::todo (never status::block), got labels=%v", labels71)
	}
	for _, a := range team.Snapshot().Agents {
		if a.WorkerID == "implement-2" {
			t.Fatalf("expected implement-2 removed from roster after dismiss")
		}
	}

	// 4. ResumeAgent + PauseAll / ResumeAll.
	if err := team.ResumeAgent("implement-1"); err != nil {
		t.Fatalf("ResumeAgent failed: %v", err)
	}
	if team.Snapshot().IdleCount != 1 {
		t.Fatalf("expected implement-1 idle after resume, got %+v", team.Snapshot())
	}
	team.PauseAll()
	if !team.Snapshot().Paused || team.Snapshot().PausedCount != 1 {
		t.Fatalf("expected team paused after PauseAll, got %+v", team.Snapshot())
	}
	team.ResumeAll()
	if team.Snapshot().Paused || team.Snapshot().IdleCount != 1 {
		t.Fatalf("expected team resumed after ResumeAll, got %+v", team.Snapshot())
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := team.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
}

func TestTeam_SequencedRingBufferLogsSubscribeAndTriggerPollRace(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	c0, c1 := 0, 1
	cfg.Loops.Implement.Count = &c0
	cfg.Loops.Verify.Count = &c0
	cfg.Loops.Design.Count = &c1

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			88: {Number: 88, Title: "Log streaming task", Body: "raw", State: "OPEN", Labels: []string{github.LabelTaskDesign, github.LabelStatusTodo}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	doneLogging := make(chan struct{})
	const totalLines = 35
	const ringCap = 10

	team, err := loop.NewTeam(loop.TeamOptions{
		RepoRoot:       repoRoot,
		Config:         cfg,
		Interval:       time.Hour, // long interval to prove TriggerPoll wakes Run immediately
		LogCapacity:    ringCap,
		PruneWorktrees: noopWorktreePruner,
		Invoker: func(_ context.Context, req loop.RuntimeRequest) error {
			for i := 1; i <= totalLines; i++ {
				req.LogSink(fmt.Sprintf("\x1b[36mline-%02d\x1b[0m", i))
			}
			mock.mu.Lock()
			mock.issues[88].Body = "```yaml\nscope: [source/loop]\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n"
			mock.issues[88].Labels = []string{github.LabelTaskImplement, github.LabelStatusTodo}
			mock.mu.Unlock()
			close(doneLogging)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	evCh, unsub := team.Subscribe()
	defer unsub()

	var (
		subWG       sync.WaitGroup
		logEvents   atomic.Int32
		pollEvents  atomic.Int32
		ansiSeen    atomic.Bool
		stopReader  = make(chan struct{})
	)
	subWG.Add(1)
	go func() {
		defer subWG.Done()
		for {
			select {
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				switch ev.Kind {
				case loop.EventAgentLog:
					logEvents.Add(1)
					if ev.Log != nil && strings.Contains(ev.Log.Line, "\x1b") {
						ansiSeen.Store(true)
					}
				case loop.EventPollCompleted:
					pollEvents.Add(1)
				}
			case <-stopReader:
				return
			}
		}
	}()

	runCtx, runCancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- team.Run(runCtx)
	}()

	select {
	case <-doneLogging:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for design-1 log streaming task")
	}

	// TriggerPoll wakes the loop immediately without waiting for the 1h interval.
	beforePolls := pollEvents.Load()
	team.TriggerPoll()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && pollEvents.Load() <= beforePolls {
		time.Sleep(10 * time.Millisecond)
	}
	if pollEvents.Load() <= beforePolls {
		t.Fatalf("TriggerPoll did not wake Team.Run loop")
	}

	// Verify ring buffer retains exactly the latest `ringCap` entries with monotonic Seq and zero ANSI.
	allLogs, err := team.AgentLogs("design-1", 0)
	if err != nil {
		t.Fatalf("AgentLogs failed: %v", err)
	}
	if len(allLogs) != ringCap {
		t.Fatalf("expected %d retained logs, got %d", ringCap, len(allLogs))
	}
	if allLogs[0].Seq != uint64(totalLines-ringCap+1) || allLogs[len(allLogs)-1].Seq != uint64(totalLines) {
		t.Fatalf("unexpected ring-buffer seq range: first=%d last=%d", allLogs[0].Seq, allLogs[len(allLogs)-1].Seq)
	}
	if allLogs[len(allLogs)-1].Line != "line-35" || strings.Contains(allLogs[0].Line, "\x1b") {
		t.Fatalf("unexpected ring-buffer line content: first=%q last=%q", allLogs[0].Line, allLogs[len(allLogs)-1].Line)
	}

	// Incremental fetch with afterSeq returns strictly newer entries.
	tailLogs, err := team.AgentLogs("design-1", uint64(totalLines-3))
	if err != nil || len(tailLogs) != 3 || tailLogs[0].Seq != uint64(totalLines-2) {
		t.Fatalf("unexpected incremental AgentLogs(afterSeq=%d): (%+v, %v)", totalLines-3, tailLogs, err)
	}

	if ansiSeen.Load() {
		t.Fatalf("Subscribe received ANSI escape codes in EventAgentLog")
	}
	if logEvents.Load() == 0 {
		t.Fatalf("expected Subscribe to receive EventAgentLog events")
	}

	close(stopReader)
	unsub()
	unsub() // verify idempotent unsubscribe
	subWG.Wait()

	runCancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Team.Run returned error: %v", err)
	}
}

func TestCLI_LoopRemovesClaimTimeoutAndEmitsTargetTask(t *testing.T) {
	// --claim-timeout flag must be removed.
	cmd := cli.NewLoopCommand()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"implement", "--claim-timeout", "10m"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag: --claim-timeout") {
		t.Fatalf("expected --claim-timeout to be removed, got err=%v", err)
	}

	// --dry-run JSON must emit targetTask (task::implement) AND transitional targetStatus (status::implement).
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)
	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			99: {
				Number: 99,
				Title:  "Orthogonal task issue",
				Body:   "```yaml\nscope: [source/loop]\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n",
				State:  "OPEN",
				Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo},
			},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	var outBuf, errBuf bytes.Buffer
	dryCmd := cli.NewLoopCommand()
	dryCmd.SetOut(&outBuf)
	dryCmd.SetErr(&errBuf)
	dryCmd.SetArgs([]string{"implement", "--dry-run"})
	if err := dryCmd.Execute(); err != nil {
		t.Fatalf("andon loop implement --dry-run failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(outBuf.Bytes(), &payload); err != nil {
		t.Fatalf("failed to decode dry-run JSON: %v\n%s", err, outBuf.String())
	}
	if payload["targetTask"] != github.LabelTaskImplement || payload["targetStatus"] != github.LabelStatusImplement {
		t.Fatalf("expected targetTask=%s and transitional targetStatus=%s, got %+v", github.LabelTaskImplement, github.LabelStatusImplement, payload)
	}
	cands, _ := payload["candidates"].([]any)
	if len(cands) != 1 || int(cands[0].(float64)) != 99 {
		t.Fatalf("expected candidate [99], got %+v", payload["candidates"])
	}
}

func TestTeam_PollOnceOrphanSelfHealRaceWithConcurrentlyCompletingWorker(t *testing.T) {
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n"

	// Subtest 1: worker finishes & blocks #60 WHILE Poll 2's ListOpenIssuesAndPRs is in flight
	// (having already read the stale status::in-progress snapshot). Poll 2 must NOT heal #60
	// back to status::todo and must NOT double-dispatch it.
	t.Run("worker_blocks_issue_while_list_in_flight", func(t *testing.T) {
		repoRoot, cfg := setupTestRepo(t)
		c0, c1 := 0, 1
		cfg.Loops.Design.Count = &c0
		cfg.Loops.Verify.Count = &c0
		cfg.Loops.Implement.Count = &c1

		workerStarted := make(chan struct{})
		releaseWorker := make(chan struct{})
		poll2SnapTaken := make(chan struct{})
		releasePoll2 := make(chan struct{})
		var invokeCount atomic.Int32

		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				60: {Number: 60, Title: "Completing during poll", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			},
			onIssueList: func(callNum int) {
				if callNum == 2 {
					// Stale status::in-progress snapshot has just been serialized above;
					// pause Poll 2 until the active worker finishes and blocks #60.
					close(poll2SnapTaken)
					<-releasePoll2
				}
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		team, err := loop.NewTeam(loop.TeamOptions{
			RepoRoot:        repoRoot,
			Config:          cfg,
			PrepareWorktree: stubWorktreePreparer(repoRoot),
			PruneWorktrees:  noopWorktreePruner,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				invokeCount.Add(1)
				close(workerStarted)
				<-releaseWorker
				return errors.New("intentional runtime failure -> status::block")
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Poll 1 dispatches #60 to implement-1.
		rep1, err := team.PollOnce(context.Background())
		if err != nil || !reflect.DeepEqual(rep1.DispatchedIssues, []int{60}) {
			t.Fatalf("expected Poll 1 to dispatch [60], got (%+v, %v)", rep1, err)
		}
		<-workerStarted

		// Start Poll 2 while implement-1 is actively running #60 (so preActive captures #60).
		type pollRes struct {
			rep loop.PollReport
			err error
		}
		poll2Done := make(chan pollRes, 1)
		go func() {
			r, e := team.PollOnce(context.Background())
			poll2Done <- pollRes{rep: r, err: e}
		}()

		// Wait until Poll 2 has already read the stale status::in-progress list snapshot.
		<-poll2SnapTaken

		// Now let worker #60 fail, transition #60 -> status::block, and exit t.activeIssues.
		close(releaseWorker)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && team.Snapshot().WorkingCount > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if team.Snapshot().WorkingCount != 0 {
			t.Fatalf("timed out waiting for worker #60 to finish")
		}

		// Resume Poll 2 with its stale status::in-progress snapshot.
		close(releasePoll2)
		p2 := <-poll2Done
		if p2.err != nil {
			t.Fatalf("Poll 2 failed: %v", p2.err)
		}
		if len(p2.rep.HealedIssues) != 0 {
			t.Fatalf("Poll 2 must NOT heal #60 back to status::todo, got HealedIssues=%v", p2.rep.HealedIssues)
		}
		if len(p2.rep.DispatchedIssues) != 0 {
			t.Fatalf("Poll 2 must NOT double-dispatch #60, got DispatchedIssues=%v", p2.rep.DispatchedIssues)
		}
		labels := mock.labelsFor(60)
		if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusTodo) || slices.Contains(labels, github.LabelStatusInProgress) {
			t.Fatalf("expected #60 to remain cleanly blocked at [task::implement, status::block], got labels=%v", labels)
		}
		if got := invokeCount.Load(); got != 1 {
			t.Fatalf("expected Invoker called exactly once, got %d", got)
		}

		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := team.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown failed: %v", err)
		}
	})

	// Subtest 2: genuine orphan in list snapshot gets externally transitioned to status::block
	// before orphan healing runs. Live re-fetch must prevent overwriting status::block with status::todo.
	t.Run("external_concurrent_block_prevented_by_live_refetch", func(t *testing.T) {
		repoRoot, cfg := setupTestRepo(t)
		c0, c1 := 0, 1
		cfg.Loops.Design.Count = &c0
		cfg.Loops.Verify.Count = &c0
		cfg.Loops.Implement.Count = &c1

		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				61: {Number: 61, Title: "Externally blocked mid-poll", Body: validBody, State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusInProgress}},
			},
		}
		mock.onIssueList = func(callNum int) {
			if callNum == 1 {
				// Simulate an external actor moving #61 to status::block after list snapshot was read.
				mock.mu.Lock()
				mock.issues[61].Labels = []string{github.LabelTaskImplement, github.LabelStatusBlock}
				mock.mu.Unlock()
			}
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		team, err := loop.NewTeam(loop.TeamOptions{
			RepoRoot:        repoRoot,
			Config:          cfg,
			PrepareWorktree: stubWorktreePreparer(repoRoot),
			PruneWorktrees:  noopWorktreePruner,
			Invoker:         func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		rep, err := team.PollOnce(context.Background())
		if err != nil {
			t.Fatalf("PollOnce failed: %v", err)
		}
		if len(rep.HealedIssues) != 0 || len(rep.DispatchedIssues) != 0 {
			t.Fatalf("expected live re-fetch to skip externally blocked #61, got %+v", rep)
		}
		labels := mock.labelsFor(61)
		if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusTodo) {
			t.Fatalf("expected #61 to keep clean [task::implement, status::block], got %v", labels)
		}
	})
}

func TestTeam_ResumeAgentAfterStartPausedAndPauseAll(t *testing.T) {
	makeBody := func(scope string) string {
		return fmt.Sprintf("```yaml\nscope: [%s]\ninvariants: [ok]\nnon_goals: [none]\nacceptance: [ok]\n```\n", scope)
	}

	runCase := func(t *testing.T, startPaused bool) {
		repoRoot, cfg := setupTestRepo(t)
		c0, c1, c2 := 0, 1, 2
		cfg.Loops.Design.Count = &c1
		cfg.Loops.Implement.Count = &c2
		cfg.Loops.Verify.Count = &c0

		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				80: {Number: 80, Title: "Design task", Body: "raw", State: "OPEN", Labels: []string{github.LabelTaskDesign, github.LabelStatusTodo}},
				81: {Number: 81, Title: "Impl task 1", Body: makeBody("source/a"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
				82: {Number: 82, Title: "Impl task 2", Body: makeBody("source/b"), State: "OPEN", Labels: []string{github.LabelTaskImplement, github.LabelStatusTodo}},
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		var (
			runMu   sync.Mutex
			workers []string
			done81  = make(chan struct{})
			done82  = make(chan struct{})
		)
		team, err := loop.NewTeam(loop.TeamOptions{
			RepoRoot:        repoRoot,
			Config:          cfg,
			StartPaused:     startPaused,
			PrepareWorktree: stubWorktreePreparer(repoRoot),
			PruneWorktrees:  noopWorktreePruner,
			Invoker: func(_ context.Context, req loop.RuntimeRequest) error {
				runMu.Lock()
				workers = append(workers, fmt.Sprintf("%s:#%d", req.WorkerID, req.Issue.Number))
				runMu.Unlock()
				mock.mu.Lock()
				mock.issues[req.Issue.Number].Labels = []string{github.LabelTaskVerify, github.LabelStatusTodo}
				mock.prs = append(mock.prs, github.PRSummary{
					Number: 800 + req.Issue.Number, State: "OPEN", BaseRefName: "dev", HeadRefOID: "aaa800",
					Body: fmt.Sprintf("```yaml\nissue: \"#%d\"\ndeviations: none\nevidence: [ok]\n```\n", req.Issue.Number),
				})
				mock.mu.Unlock()
				if req.Issue.Number == 81 {
					close(done81)
				}
				if req.Issue.Number == 82 {
					close(done82)
				}
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		if !startPaused {
			team.PauseAll()
		}

		// While globally paused, PollOnce dispatches nothing.
		rep0, err := team.PollOnce(context.Background())
		if err != nil || len(rep0.DispatchedIssues) != 0 || !team.Snapshot().Paused {
			t.Fatalf("expected 0 dispatches while paused, got rep=%+v snap=%+v err=%v", rep0, team.Snapshot(), err)
		}

		// Resume ONLY implement-1: global paused latch clears while design-1 & implement-2 stay paused.
		if err := team.ResumeAgent("implement-1"); err != nil {
			t.Fatalf("ResumeAgent(implement-1) failed: %v", err)
		}
		snap := team.Snapshot()
		if snap.Paused {
			t.Fatalf("expected Team.Paused == false after ResumeAgent, got %+v", snap)
		}
		states := map[string]loop.AgentState{}
		for _, a := range snap.Agents {
			states[a.WorkerID] = a.State
		}
		if states["implement-1"] != loop.AgentStateIdle || states["design-1"] != loop.AgentStatePaused || states["implement-2"] != loop.AgentStatePaused {
			t.Fatalf("unexpected member states after ResumeAgent(implement-1): %+v", states)
		}

		// Poll 1: ONLY #81 dispatched to implement-1 (design-1 and implement-2 remain paused).
		rep1, err := team.PollOnce(context.Background())
		if err != nil || !reflect.DeepEqual(rep1.DispatchedIssues, []int{81}) {
			t.Fatalf("expected only [81] dispatched to implement-1, got (%+v, %v)", rep1, err)
		}
		select {
		case <-done81:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for implement-1 to complete #81")
		}

		// Wait for implement-1 to return to idle (NOT back to paused!).
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			s := team.Snapshot()
			if s.WorkingCount == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		snapAfter := team.Snapshot()
		for _, a := range snapAfter.Agents {
			states[a.WorkerID] = a.State
		}
		if states["implement-1"] != loop.AgentStateIdle || states["design-1"] != loop.AgentStatePaused || states["implement-2"] != loop.AgentStatePaused {
			t.Fatalf("implement-1 must stay idle after finishing while others remain paused, got %+v", states)
		}

		// Poll 2: implement-1 picks up #82 while design-1 (#80) and implement-2 remain paused.
		rep2, err := team.PollOnce(context.Background())
		if err != nil || !reflect.DeepEqual(rep2.DispatchedIssues, []int{82}) {
			t.Fatalf("expected [82] dispatched to implement-1 on second poll, got (%+v, %v)", rep2, err)
		}
		select {
		case <-done82:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for implement-1 to complete #82")
		}

		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := team.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown failed: %v", err)
		}

		runMu.Lock()
		gotWorkers := append([]string(nil), workers...)
		runMu.Unlock()
		if !reflect.DeepEqual(gotWorkers, []string{"implement-1:#81", "implement-1:#82"}) {
			t.Fatalf("expected only implement-1 to execute #81 and #82, got %v", gotWorkers)
		}
	}

	t.Run("start_paused_then_resume_single_agent", func(t *testing.T) {
		runCase(t, true)
	})
	t.Run("pause_all_then_resume_single_agent", func(t *testing.T) {
		runCase(t, false)
	})
}
