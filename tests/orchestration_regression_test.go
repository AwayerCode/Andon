package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func setupTestRepo(t *testing.T) (string, *shared.Config) {
	t.Helper()
	repoRoot := t.TempDir()
	cfgYAML := `issue:
  exemptLabels:
    - agent:meta
    - exempt:trivial
  contract:
    scope: [a]
    invariants: [b]
    non_goals: [c]
    acceptance: [d]
pr:
  targetBranch: dev
  exemptLabels:
    - exempt:trivial
  contract:
    issue: "#1"
    deviations: none
    evidence: [ok]
worktree:
  cloneDirs:
    - backend/node_modules
    - missing_pkg/node_modules
    - existing_pkg/node_modules
`
	cfgPath := filepath.Join(repoRoot, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"design", "implement", "ci", "review", "manage"} {
		roleDir := filepath.Join(repoRoot, ".agents", "skills", "andon-"+role)
		if err := os.MkdirAll(roleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roleDir, "SKILL.md"), []byte("# Role "+role+"\nGuide text"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := shared.LoadConfigFromFile(repoRoot, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	return repoRoot, cfg
}

func captureOutputs(t *testing.T, fn func() error) (stdout string, stderr string, runErr error) {
	t.Helper()
	origStdout := os.Stdout
	origStderr := os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		_ = rOut.Close()
		_ = wOut.Close()
		t.Fatal(err)
	}

	type readResult struct {
		data []byte
		err  error
	}
	outCh := make(chan readResult, 1)
	errCh := make(chan readResult, 1)
	// Drain both pipes concurrently so writes exceeding Windows' 4 KiB pipe buffer cannot deadlock.
	go func() {
		b, readErr := io.ReadAll(rOut)
		_ = rOut.Close()
		outCh <- readResult{data: b, err: readErr}
	}()
	go func() {
		b, readErr := io.ReadAll(rErr)
		_ = rErr.Close()
		errCh <- readResult{data: b, err: readErr}
	}()

	os.Stdout = wOut
	os.Stderr = wErr
	func() {
		defer func() {
			_ = wOut.Close()
			_ = wErr.Close()
			os.Stdout = origStdout
			os.Stderr = origStderr
		}()
		runErr = fn()
	}()

	outRes := <-outCh
	if outRes.err != nil {
		t.Fatal(outRes.err)
	}
	errRes := <-errCh
	if errRes.err != nil {
		t.Fatal(errRes.err)
	}
	return string(outRes.data), string(errRes.data), runErr
}

func TestPRMerge_BlocksUnexemptTargetBranchAndAllowsExempt(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)

	runMerge := func(prJSON string) error {
		restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
			cmdStr := name + " " + strings.Join(args, " ")
			switch {
			case cmdStr == "git rev-parse --show-toplevel":
				return repoRoot, "", nil
			case strings.HasPrefix(cmdStr, "gh pr view"):
				return prJSON, "", nil
			case strings.HasPrefix(cmdStr, "git branch"):
				return "", "", nil
			default:
				return "", "", nil
			}
		})
		defer restore()

		cmd := cli.NewPRCommand()
		cmd.SetArgs([]string{"merge", "99", "--dry-run"})
		return cmd.Execute()
	}

	err := runMerge(`{"number":99,"body":"no yaml block at all","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/bypass","labels":[]}`)
	if err == nil || !strings.Contains(err.Error(), "without an exempt label") || strings.Contains(err.Error(), "--cleanup") {
		t.Fatalf("expected unexempt PR targeting dev to be blocked without --cleanup hint, got: %v", err)
	}

	err = runMerge(`{"number":99,"body":"tiny typo fix","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"fix/typo","labels":[{"name":"exempt:trivial"}]}`)
	if err != nil {
		t.Fatalf("expected exempt:trivial PR to be allowed, got: %v", err)
	}

	err = runMerge(`{"number":99,"body":"release notes","state":"OPEN","isDraft":false,"baseRefName":"main","headRefName":"dev","labels":[]}`)
	if err != nil {
		t.Fatalf("expected release PR targeting main to be allowed, got: %v", err)
	}
}

func TestTaskImplement_ContractStdoutIsolationAndFlags(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	validIssueBody := "```yaml\\nscope: [a]\\ninvariants: [b]\\nnon_goals: [c]\\nacceptance: [d]\\n```\\n\\n## Goal"

	issueStateMock := "CLOSED"

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if strings.HasPrefix(cmdStr, "gh project ") {
			t.Fatalf("task implement must never invoke gh project: %s", cmdStr)
		}
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view"):
			return `{"number":55,"title":"Fix bug","body":"` + validIssueBody + `","url":"https://github.com/TestOwner/Repo/issues/55","state":"` + issueStateMock + `","labels":[]}`, "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	// 1. Rejects CLOSED issue
	cmd := cli.NewTaskCommand()
	cmd.SetArgs([]string{"implement", "55"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "CLOSED") {
		t.Fatalf("expected CLOSED issue to be rejected, got: %v", err)
	}

	// 2. Default mode: stdout is strictly pure prompt, stderr is clean
	issueStateMock = "OPEN"
	stdout, stderr, err := captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"implement", "55"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement failed: %v", err)
	}
	if !strings.HasPrefix(stdout, "# Task: Implement Issue #55\n") {
		t.Fatalf("stdout must start cleanly with task header, got: %q", stdout)
	}
	if strings.Contains(stdout, "[andon-issue]") || strings.Contains(stdout, "[andon-task]") {
		t.Fatalf("stdout must not contain log lines, got: %q", stdout)
	}
	if !strings.Contains(stdout, "andon worktree setup") || !strings.Contains(stdout, "# Role implement") {
		t.Fatalf("stdout missing worktree setup hint or implement skill: %q", stdout)
	}
	if stderr != "" {
		t.Fatalf("expected empty stderr on default task implement, got: %q", stderr)
	}

	// 3. --out writes file and keeps stdout completely empty
	outFile := filepath.Join(t.TempDir(), "nested", "impl-55.md")
	stdout, stderr, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"implement", "55", "--out", outFile})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement --out failed: %v", err)
	}
	if stdout != "" {
		t.Fatalf("expected empty stdout when --out used without --json, got: %q", stdout)
	}
	if !strings.Contains(stderr, outFile) {
		t.Fatalf("expected write confirmation on stderr, got: %q", stderr)
	}
	written, err := os.ReadFile(outFile)
	if err != nil || !strings.HasPrefix(string(written), "# Task: Implement Issue #55\n") {
		t.Fatalf("unexpected written prompt file: err=%v content=%q", err, string(written))
	}

	// 4. --json with --out returns metadata JSON on stdout without duplicating prompt
	outFile2 := filepath.Join(t.TempDir(), "impl-55-json.md")
	stdout, _, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"implement", "55", "--json", "--out", outFile2})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement --json --out failed: %v", err)
	}
	var jsonRes struct {
		Issue       int    `json:"issue"`
		Title       string `json:"title"`
		Exempt      bool   `json:"exempt"`
		PromptBytes int    `json:"promptBytes"`
		Prompt      string `json:"prompt"`
		OutPath     string `json:"outPath"`
	}
	if err := json.Unmarshal([]byte(stdout), &jsonRes); err != nil {
		t.Fatalf("invalid JSON output %q: %v", stdout, err)
	}
	written2, err := os.ReadFile(outFile2)
	if err != nil {
		t.Fatalf("expected --out file written: %v", err)
	}
	if jsonRes.Issue != 55 || jsonRes.OutPath != outFile2 || jsonRes.PromptBytes != len(written2) || jsonRes.Prompt != "" {
		t.Fatalf("expected --json --out to omit duplicate prompt and report metadata, got: %+v", jsonRes)
	}

	// 4b. Pure --json (without --out) still inlines prompt on stdout
	stdout, _, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"implement", "55", "--json"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement --json failed: %v", err)
	}
	var pureJSONRes struct {
		Issue       int    `json:"issue"`
		PromptBytes int    `json:"promptBytes"`
		Prompt      string `json:"prompt"`
		OutPath     string `json:"outPath"`
	}
	if err := json.Unmarshal([]byte(stdout), &pureJSONRes); err != nil {
		t.Fatalf("invalid pure --json output %q: %v", stdout, err)
	}
	if pureJSONRes.Issue != 55 || pureJSONRes.OutPath != "" || pureJSONRes.PromptBytes != len(pureJSONRes.Prompt) || !strings.HasPrefix(pureJSONRes.Prompt, "# Task: Implement Issue #55\n") {
		t.Fatalf("expected pure --json to inline prompt, got: %+v", pureJSONRes)
	}

	// 5. --dry-run does NOT write --out file
	dryOutFile := filepath.Join(t.TempDir(), "should-not-exist.md")
	stdout, _, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"implement", "55", "--dry-run", "--out", dryOutFile})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement --dry-run failed: %v", err)
	}
	if _, err := os.Stat(dryOutFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run must not write --out file, stat err=%v", err)
	}
	var dryRes struct {
		DryRun      bool `json:"dryRun"`
		PromptBytes int  `json:"promptBytes"`
	}
	if err := json.Unmarshal([]byte(stdout), &dryRes); err != nil {
		t.Fatalf("invalid dry-run JSON %q: %v", stdout, err)
	}
	if !dryRes.DryRun || dryRes.PromptBytes <= 0 {
		t.Fatalf("unexpected dry-run JSON: %+v", dryRes)
	}
}

func TestTaskReview_GuardsIncrementalWorkspaceModesAndFlags(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	validIssueBody := "```yaml\\nscope: [a]\\ninvariants: [b]\\nnon_goals: [c]\\nacceptance: [d]\\n```\\n\\n## Goal"
	validPRBody := "```yaml\\nissue: \\\"#55\\\"\\ndeviations: none\\nevidence: [ok]\\n```\\n"

	var (
		prState     = "OPEN"
		prDraft     = "false"
		prBase      = "dev"
		prHeadOID   = "bbbbbbb2"
		reviewsJSON = "[]"
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view"):
			return `{"number":55,"title":"Review target","body":"` + validIssueBody + `","url":"https://github.com/TestOwner/Repo/issues/55","state":"OPEN"}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view"):
			return `{"number":88,"title":"Fix","body":"` + validPRBody + `","url":"https://github.com/TestOwner/Repo/pull/88","state":"` + prState + `","isDraft":` + prDraft + `,"baseRefName":"` + prBase + `","headRefName":"feat/55","headRefOid":"` + prHeadOID + `","reviews":` + reviewsJSON + `,"comments":[],"statusCheckRollup":[{"__typename":"CheckRun","name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	// 1. Guards: invalid --workspace, Draft, MERGED, wrong baseBranch
	cmd := cli.NewTaskCommand()
	cmd.SetArgs([]string{"verify", "55", "88", "--workspace", "reuse-impl"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "readonly | isolated") {
		t.Fatalf("expected invalid --workspace error, got: %v", err)
	}

	prDraft = "true"
	cmd = cli.NewTaskCommand()
	cmd.SetArgs([]string{"verify", "55", "88"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "Draft") {
		t.Fatalf("expected Draft PR rejection, got: %v", err)
	}
	prDraft = "false"

	prState = "MERGED"
	cmd = cli.NewTaskCommand()
	cmd.SetArgs([]string{"verify", "55", "88"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "MERGED") {
		t.Fatalf("expected MERGED PR rejection, got: %v", err)
	}
	prState = "OPEN"

	prBase = "main"
	cmd = cli.NewTaskCommand()
	cmd.SetArgs([]string{"verify", "55", "88"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "targetBranch") {
		t.Fatalf("expected wrong baseRefName rejection, got: %v", err)
	}
	prBase = "dev"

	// 2. Anti-spin guard: REQUEST_CHANGES on current headRefOid without --since
	reviewsJSON = `[{"state":"CHANGES_REQUESTED","body":"## Verdict: REQUEST_CHANGES\n- Blocker A","submittedAt":"2026-11-29T10:00:00Z","commit":{"oid":"bbbbbbb2"}}]`
	cmd = cli.NewTaskCommand()
	cmd.SetArgs([]string{"verify", "55", "88"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "no new commits") {
		t.Fatalf("expected anti-spin guard error, got: %v", err)
	}

	// 3. Default full verify uses --workspace readonly with strong read_file warning and inlines andon-verify
	reviewsJSON = "[]"
	stdout, _, err := captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"verify", "55", "88"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("full verify failed: %v", err)
	}
	if !strings.HasPrefix(stdout, "# Task: Verify PR #88 for Issue #55\n") {
		t.Fatalf("unexpected verify header: %q", stdout)
	}
	if !strings.Contains(stdout, "name: andon-verify") {
		t.Fatalf("expected inlined andon-verify skill in prompt: %q", stdout)
	}
	if !strings.Contains(stdout, "- Workspace Mode: readonly") || !strings.Contains(stdout, "never rely on reading working-tree files directly to judge PR code") {
		t.Fatalf("expected readonly mode and read_file warning in prompt: %q", stdout)
	}
	if !strings.Contains(stdout, "CI(SUCCESS)") {
		t.Fatalf("expected inlined CI snapshot in prompt: %q", stdout)
	}

	// 4. Auto incremental verify after REQUEST_CHANGES on older commit inlines prior verbatim body (also exercises legacy `review` alias)
	reviewsJSON = `[{"state":"CHANGES_REQUESTED","body":"## Verdict: REQUEST_CHANGES\n- Blocker 1: fix nil check","submittedAt":"2026-11-29T10:00:00Z","commit":{"oid":"aaaaaaa1"}}]`
	stdout, _, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"review", "55", "88", "--json"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("incremental review failed: %v", err)
	}
	var incRes struct {
		ReviewRound                int    `json:"reviewRound"`
		ReviewMode                 string `json:"reviewMode"`
		WorkspaceMode              string `json:"workspaceMode"`
		SinceSHA                   string `json:"sinceSha"`
		HeadRefOID                 string `json:"headRefOid"`
		InlinedPriorRequestChanges bool   `json:"inlinedPriorRequestChanges"`
		Prompt                     string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(stdout), &incRes); err != nil {
		t.Fatalf("invalid JSON %q: %v", stdout, err)
	}
	if incRes.ReviewRound != 2 || incRes.ReviewMode != "incremental" || incRes.WorkspaceMode != "readonly" || incRes.SinceSHA != "aaaaaaa1" || !incRes.InlinedPriorRequestChanges {
		t.Fatalf("unexpected incremental review payload: %+v", incRes)
	}
	if !strings.Contains(incRes.Prompt, "## Prior REQUEST_CHANGES Review (Verbatim)") || !strings.Contains(incRes.Prompt, "Blocker 1: fix nil check") {
		t.Fatalf("expected prior REQUEST_CHANGES body inlined: %q", incRes.Prompt)
	}

	// 5. --json with --out omits duplicate prompt from stdout JSON and writes full prompt to file
	revOut := filepath.Join(t.TempDir(), "verify-88.md")
	stdout, _, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"verify", "55", "88", "--json", "--out", revOut})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("verify --json --out failed: %v", err)
	}
	var revOutRes struct {
		OutPath     string `json:"outPath"`
		PromptBytes int    `json:"promptBytes"`
		Prompt      string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(stdout), &revOutRes); err != nil {
		t.Fatalf("invalid JSON %q: %v", stdout, err)
	}
	revFileBytes, err := os.ReadFile(revOut)
	if err != nil {
		t.Fatalf("expected verify --out file written: %v", err)
	}
	if revOutRes.OutPath != revOut || revOutRes.PromptBytes != len(revFileBytes) || revOutRes.Prompt != "" {
		t.Fatalf("expected verify --json --out to omit duplicate prompt, got: %+v", revOutRes)
	}

	// 6. Explicit --since + --workspace isolated + --dry-run + --out (must not write file)
	dryOut := filepath.Join(t.TempDir(), "verify-dry.md")
	stdout, _, err = captureOutputs(t, func() error {
		c := cli.NewTaskCommand()
		c.SetArgs([]string{"verify", "55", "88", "--since", "1234567", "--workspace", "isolated", "--dry-run", "--out", dryOut})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("review --workspace isolated --dry-run failed: %v", err)
	}
	if _, err := os.Stat(dryOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run must not write --out file, stat err=%v", err)
	}
	if !strings.Contains(stdout, `"workspaceMode": "isolated"`) || !strings.Contains(stdout, "- Workspace Mode: isolated") {
		t.Fatalf("expected isolated mode in dry-run output: %q", stdout)
	}
}

func TestWorktreeSetup_MainNoopSubWorktreeAndFailureCleanup(t *testing.T) {
	baseTmp := t.TempDir()
	realMain := filepath.Join(baseTmp, "main-real")
	linkMain := filepath.Join(baseTmp, "main-link")
	subWT := filepath.Join(baseTmp, "sub-wt")

	for _, d := range []string{
		filepath.Join(realMain, "backend", "node_modules"),
		filepath.Join(realMain, "missing_pkg", "node_modules"),
		filepath.Join(realMain, "existing_pkg", "node_modules"),
		filepath.Join(subWT, "backend"),
		filepath.Join(subWT, "existing_pkg"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realMain, linkMain); err != nil {
		t.Fatal(err)
	}
	// Broken symlink at existing_pkg/node_modules must be skipped (os.Lstat sees it)
	if err := os.Symlink("/nonexistent/target", filepath.Join(subWT, "existing_pkg", "node_modules")); err != nil {
		t.Fatal(err)
	}

	cfgYAML := `issue:
  contract: { scope: [a] }
pr:
  targetBranch: dev
  contract: { issue: "#1" }
worktree:
  cloneDirs:
    - backend/node_modules
    - missing_pkg/node_modules
    - existing_pkg/node_modules
`
	for _, root := range []string{realMain, subWT} {
		if err := os.WriteFile(filepath.Join(root, "andon.yaml"), []byte(cfgYAML), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Main worktree accessed via symlink -> EvalSymlinks recognizes it as main -> idempotent no-op
	cpCalled := false
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return linkMain, "", nil
		case cmdStr == "git worktree list --porcelain":
			return "worktree " + realMain + "\nHEAD 1111\n\nworktree " + subWT + "\nHEAD 2222\n", "", nil
		case name == "cp":
			cpCalled = true
			return "", "", nil
		default:
			return "", "", nil
		}
	})

	stdout, _, err := captureOutputs(t, func() error {
		c := cli.NewWorktreeCommand()
		c.SetArgs([]string{"setup", "--dry-run"})
		return c.Execute()
	})
	if err != nil {
		restore()
		t.Fatalf("main worktree dry-run failed: %v", err)
	}
	var mainDry struct {
		SkippedMain bool     `json:"skippedMain"`
		Planned     []string `json:"planned"`
	}
	if err := json.Unmarshal([]byte(stdout), &mainDry); err != nil {
		restore()
		t.Fatalf("invalid JSON %q: %v", stdout, err)
	}
	if !mainDry.SkippedMain || len(mainDry.Planned) != 0 {
		restore()
		t.Fatalf("expected symlinked main worktree to be skipped, got: %+v", mainDry)
	}

	c := cli.NewWorktreeCommand()
	c.SetArgs([]string{"setup"})
	if err := c.Execute(); err != nil {
		restore()
		t.Fatalf("main worktree setup failed: %v", err)
	}
	if cpCalled {
		restore()
		t.Fatal("cp must not be called in main worktree")
	}
	restore()

	// 2. Sub worktree --dry-run plans ONLY backend/node_modules (skips missing_pkg parent and existing broken symlink)
	restore = shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return subWT, "", nil
		case cmdStr == "git worktree list --porcelain":
			return "worktree " + realMain + "\nHEAD 1111\n\nworktree " + subWT + "\nHEAD 2222\n", "", nil
		case name == "cp":
			// Simulate partial tmp creation followed by failure
			tmpPath := args[len(args)-1]
			_ = os.MkdirAll(tmpPath, 0o755)
			_ = os.WriteFile(filepath.Join(tmpPath, "partial"), []byte("x"), 0o644)
			return "", "reflink not supported", errors.New("exit 1")
		default:
			return "", "", nil
		}
	})

	stdout, _, err = captureOutputs(t, func() error {
		cmd := cli.NewWorktreeCommand()
		cmd.SetArgs([]string{"setup", "--dry-run"})
		return cmd.Execute()
	})
	if err != nil {
		restore()
		t.Fatalf("sub worktree dry-run failed: %v", err)
	}
	var subDry struct {
		SkippedMain bool     `json:"skippedMain"`
		Planned     []string `json:"planned"`
	}
	if err := json.Unmarshal([]byte(stdout), &subDry); err != nil {
		restore()
		t.Fatalf("invalid sub dry-run JSON %q: %v", stdout, err)
	}
	if subDry.SkippedMain || len(subDry.Planned) != 1 || subDry.Planned[0] != "backend/node_modules" {
		restore()
		t.Fatalf("expected only backend/node_modules planned, got: %+v", subDry)
	}

	// 3. Failure during cp cleans up tmp directory and leaves no destination or symlink
	_, stderr, err := captureOutputs(t, func() error {
		cmd := cli.NewWorktreeCommand()
		cmd.SetArgs([]string{"setup"})
		return cmd.Execute()
	})
	restore()
	if err != nil {
		t.Fatalf("worktree setup failure should warn and succeed, got: %v", err)
	}
	if !strings.Contains(stderr, "[andon-worktree][warn]") {
		t.Fatalf("expected warning on stderr when CoW fails, got: %q", stderr)
	}
	entries, err := os.ReadDir(filepath.Join(subWT, "backend"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected tmp dir cleaned up with zero leftovers in backend/, got: %d entries", len(entries))
	}
	if _, err := os.Stat(filepath.Join(subWT, "missing_pkg")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing_pkg parent dir must not be created, err=%v", err)
	}

	// 4. Success during cp atomically renames tmp -> backend/node_modules (on Windows, CoW is safely skipped with warning)
	restore = shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return subWT, "", nil
		case cmdStr == "git worktree list --porcelain":
			return "worktree " + realMain + "\nHEAD 1111\n\nworktree " + subWT + "\nHEAD 2222\n", "", nil
		case name == "cp":
			tmpPath := args[len(args)-1]
			if err := os.MkdirAll(tmpPath, 0o755); err != nil {
				return "", "", err
			}
			if err := os.WriteFile(filepath.Join(tmpPath, "ok.txt"), []byte("cloned"), 0o644); err != nil {
				return "", "", err
			}
			return "", "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	if runtime.GOOS == "windows" {
		_, stderr, err = captureOutputs(t, func() error {
			cmd := cli.NewWorktreeCommand()
			cmd.SetArgs([]string{"setup"})
			return cmd.Execute()
		})
		if err != nil {
			t.Fatalf("worktree setup on windows should warn and succeed, got: %v", err)
		}
		if !strings.Contains(stderr, "[andon-worktree][warn]") {
			t.Fatalf("expected warning on stderr on windows when CoW is unsupported, got: %q", stderr)
		}
		if _, err := os.Lstat(filepath.Join(subWT, "backend", "node_modules")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected backend/node_modules not to be created on windows, err=%v", err)
		}
		entries, err := os.ReadDir(filepath.Join(subWT, "backend"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected zero leftovers in backend/ on windows, got: %d entries", len(entries))
		}
		return
	}

	cmd := cli.NewWorktreeCommand()
	cmd.SetArgs([]string{"setup"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("worktree setup success path failed: %v", err)
	}
	clonedBytes, err := os.ReadFile(filepath.Join(subWT, "backend", "node_modules", "ok.txt"))
	if err != nil || string(clonedBytes) != "cloned" {
		t.Fatalf("expected atomically renamed clone in backend/node_modules, err=%v content=%q", err, string(clonedBytes))
	}
}

func TestPRCreate_ContractExemptDryRunAndWriterIsolation(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	validBody := filepath.Join(repoRoot, "valid-pr.md")
	if err := os.WriteFile(validBody, []byte("```yaml\nissue: \"#42\"\ndeviations: none\nevidence:\n  - \"make test passed\"\n```\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	invalidBody := filepath.Join(repoRoot, "invalid-pr.md")
	if err := os.WriteFile(invalidBody, []byte("no yaml contract here\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var capturedDir string
	var capturedArgs []string
	restore := shared.SetCommandExecutor(func(_ context.Context, dir, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "create" {
			capturedDir = dir
			capturedArgs = append([]string(nil), args...)
			return "https://github.com/o/r/pull/99", "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	// 1. Non-exempt PR missing YAML contract fails before invoking gh.
	if err := github.CreatePR(context.Background(), github.CreatePROptions{
		Title:    "Bad PR",
		BodyFile: invalidBody,
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "yaml") {
		t.Fatalf("expected contract validation error, got: %v", err)
	}

	// 2. Dry-run writes structured JSON into custom Stdout without calling gh.
	var dryBuf bytes.Buffer
	if err := github.CreatePR(context.Background(), github.CreatePROptions{
		Title:    "Good PR",
		BodyFile: validBody,
		Draft:    true,
		DryRun:   true,
		Stdout:   &dryBuf,
	}); err != nil {
		t.Fatalf("CreatePR dry-run failed: %v", err)
	}
	if !strings.Contains(dryBuf.String(), `"linkedIssue": 42`) || !strings.Contains(dryBuf.String(), `"base": "dev"`) || !strings.Contains(dryBuf.String(), `"--draft"`) {
		t.Fatalf("unexpected CreatePR dry-run output:\n%s", dryBuf.String())
	}

	// 3. Exempt PR bypasses YAML contract and executes `gh pr create` in caller's cwd, writing URL to custom Stdout.
	var outBuf bytes.Buffer
	if err := github.CreatePR(context.Background(), github.CreatePROptions{
		Title:    "Exempt PR",
		BodyFile: invalidBody,
		Labels:   []string{"exempt:trivial"},
		Stdout:   &outBuf,
	}); err != nil {
		t.Fatalf("exempt CreatePR failed: %v", err)
	}
	if strings.TrimSpace(outBuf.String()) != "https://github.com/o/r/pull/99" {
		t.Fatalf("expected PR URL in custom Stdout, got %q", outBuf.String())
	}
	realWD, _ := filepath.EvalSymlinks(repoRoot)
	realCaptured, _ := filepath.EvalSymlinks(capturedDir)
	if realCaptured != realWD {
		t.Fatalf("expected gh pr create in caller cwd %q, got %q", realWD, realCaptured)
	}
	if !strings.Contains(strings.Join(capturedArgs, " "), "--base dev") || !strings.Contains(strings.Join(capturedArgs, " "), "--label exempt:trivial") {
		t.Fatalf("unexpected gh pr create args: %v", capturedArgs)
	}
}

func TestTaskReview_AllowsExemptIssueWithoutContract(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view 60 "):
			return `{"number":60,"title":"Exempt chore","body":"No YAML contract block at all","url":"https://github.com/o/r/issues/60","state":"OPEN","labels":[{"name":"exempt:trivial"}]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view 61 "):
			return `{"number":61,"title":"Fix chore","body":"` + "```yaml\\nissue: \\\"#60\\\"\\ndeviations: none\\nevidence:\\n  - \\\"tested\\\"\\n```" + `","url":"https://github.com/o/r/pull/61","state":"OPEN","isDraft":false,"headRefName":"chore/60","headRefOid":"aaaa1111","baseRefName":"dev","reviews":[],"comments":[],"statusCheckRollup":[]}`, "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore()

	stdout, _, err := captureOutputs(t, func() error {
		cmd := cli.NewTaskCommand()
		cmd.SetArgs([]string{"verify", "60", "61", "--dry-run"})
		return cmd.Execute()
	})
	if err != nil {
		t.Fatalf("expected task verify to allow exempt Issue without YAML contract, got: %v", err)
	}
	if !strings.Contains(stdout, `"issue": 60`) || !strings.Contains(stdout, `"pr": 61`) {
		t.Fatalf("unexpected task verify output:\n%s", stdout)
	}
}

func TestOrchestration_DualLabelFullLifecycleAndHookInvariants(t *testing.T) {
	// Set up an isolated repo using the real embedded skills installed via `workspace.InstallSkills`
	// and an andon.yaml matching the finalized design/implement/verify config (zero board block).
	repoRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `branches:
  dev: dev
  prod: main
auto:
  parallel: 2
  default:
    agent: agy
  stages:
    design:
      agent: ""
    implement:
      agent: ""
    verify:
      agent: ""
`
	if err := os.WriteFile(filepath.Join(repoRoot, "andon.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.InstallSkills(repoRoot, false, false); err != nil {
		t.Fatalf("InstallSkills failed: %v", err)
	}

	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// Stateful in-memory GitHub Issue + PR store exercising the full
	// Design -> Implement ⇄ Verify -> Done dual-label pipeline.
	var (
		mu          sync.Mutex
		issueTitle  = "feat: dual-label pipeline"
		issueBody   string
		issueState  = "OPEN"
		issueLabels []string

		prCreated   bool
		prTitle     string
		prBody      string
		prState     = "OPEN"
		prHeadOID   = "aaaa1111"
		prReviews   = "[]"
		prCIStatus  = `[{"__typename":"CheckRun","name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]`
		ensuredLbls = map[string]bool{}
	)

	applyLabelFlags := func(args []string) {
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--remove-label":
				if i+1 < len(args) {
					rm := strings.ToLower(strings.TrimSpace(args[i+1]))
					filtered := issueLabels[:0]
					for _, cur := range issueLabels {
						if strings.ToLower(strings.TrimSpace(cur)) != rm {
							filtered = append(filtered, cur)
						}
					}
					issueLabels = filtered
					i++
				}
			case "--add-label", "--label":
				if i+1 < len(args) {
					add := strings.TrimSpace(args[i+1])
					if add != "" && !slices.Contains(issueLabels, add) {
						issueLabels = append(issueLabels, add)
					}
					i++
				}
			}
		}
	}

	encodeLabelsJSON := func(labels []string) string {
		items := make([]map[string]string, 0, len(labels))
		for _, l := range labels {
			items = append(items, map[string]string{"name": l})
		}
		b, _ := json.Marshal(items)
		return string(b)
	}

	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		cmdStr := name + " " + strings.Join(args, " ")
		if name == "gh" && len(args) > 0 && args[0] == "project" {
			t.Fatalf("pipeline must never invoke GitHub Projects commands: %s", cmdStr)
		}
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case name == "git" && len(args) >= 2 && args[0] == "push" && args[1] == "origin":
			return "", "", nil
		case name == "git" && len(args) >= 2 && args[0] == "show-ref":
			return "", "", errors.New("not found")
		case name == "gh" && len(args) >= 3 && args[0] == "label" && args[1] == "create":
			ensuredLbls[args[2]] = true
			return "", "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "create":
			for i := 0; i < len(args); i++ {
				if args[i] == "--title" && i+1 < len(args) {
					issueTitle = args[i+1]
				}
				if args[i] == "--body-file" && i+1 < len(args) {
					if args[i+1] == "-" {
						issueBody = stdin
					} else if raw, err := os.ReadFile(args[i+1]); err == nil {
						issueBody = string(raw)
					}
				}
			}
			issueLabels = nil
			applyLabelFlags(args)
			issueState = "OPEN"
			return "https://github.com/TestOwner/Repo/issues/72", "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "view":
			bodyJSON, _ := json.Marshal(issueBody)
			titleJSON, _ := json.Marshal(issueTitle)
			return `{"number":72,"title":` + string(titleJSON) + `,"body":` + string(bodyJSON) + `,"url":"https://github.com/TestOwner/Repo/issues/72","state":"` + issueState + `","labels":` + encodeLabelsJSON(issueLabels) + `}`, "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "edit":
			for i := 0; i < len(args); i++ {
				if args[i] == "--body-file" && i+1 < len(args) {
					if args[i+1] == "-" {
						issueBody = stdin
					} else if raw, err := os.ReadFile(args[i+1]); err == nil {
						issueBody = string(raw)
					}
				}
			}
			applyLabelFlags(args)
			return "", "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "close":
			issueState = "CLOSED"
			return "", "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "create":
			prCreated = true
			prState = "OPEN"
			for i := 0; i < len(args); i++ {
				if args[i] == "--title" && i+1 < len(args) {
					prTitle = args[i+1]
				}
				if args[i] == "--body-file" && i+1 < len(args) {
					if args[i+1] == "-" {
						prBody = stdin
					} else if raw, err := os.ReadFile(args[i+1]); err == nil {
						prBody = string(raw)
					}
				}
			}
			return "https://github.com/TestOwner/Repo/pull/101", "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view":
			if !prCreated {
				return "", "not found", errors.New("not found")
			}
			bodyJSON, _ := json.Marshal(prBody)
			titleJSON, _ := json.Marshal(prTitle)
			return `{"number":101,"title":` + string(titleJSON) + `,"body":` + string(bodyJSON) + `,"url":"https://github.com/TestOwner/Repo/pull/101","state":"` + prState + `","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"feat/issue-72","headRefOid":"` + prHeadOID + `","reviewDecision":"","reviews":` + prReviews + `,"comments":[],"statusCheckRollup":` + prCIStatus + `}`, "", nil
		case name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "merge":
			prState = "MERGED"
			return "", "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore()

	assertDualLabels := func(wantState, wantStage string) {
		t.Helper()
		mu.Lock()
		cur := append([]string(nil), issueLabels...)
		mu.Unlock()
		parsed := github.ParsePipelineLabels(cur)
		if !parsed.Valid() {
			t.Fatalf("invalid dual labels %v: %s", cur, parsed.ValidationError())
		}
		if parsed.State != wantState || parsed.Stage != wantStage {
			t.Fatalf("labels=%v -> parsed=(%s, %s), want (%s, %s)", cur, parsed.State, parsed.Stage, wantState, wantStage)
		}
	}

	// Stage 1: Raw Design intake via `andon issue create --design` -> (task::ready, stage::design::pending)
	tmpFiles := t.TempDir()
	rawIdeaPath := filepath.Join(tmpFiles, "raw-idea.md")
	if err := os.WriteFile(rawIdeaPath, []byte("Rough requirement: align dual-label pipeline.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var createOut bytes.Buffer
	createCmd := cli.NewIssueCommand()
	createCmd.SetOut(&createOut)
	createCmd.SetArgs([]string{"create", "--design", "--title", "feat: dual-label pipeline", "--body-file", rawIdeaPath, "--json"})
	if err := createCmd.Execute(); err != nil {
		t.Fatalf("andon issue create --design failed: %v", err)
	}
	assertDualLabels(github.LabelTaskReady, github.LabelStageDesignPending)

	// Stage 1b: Generate Design task packet and verify embedded andon-design skill + RoleDesign hook guards
	var designPkt bytes.Buffer
	designCmd := cli.NewTaskCommand()
	designCmd.SetOut(&designPkt)
	designCmd.SetArgs([]string{"design", "72"})
	if err := designCmd.Execute(); err != nil {
		t.Fatalf("andon task design 72 failed: %v", err)
	}
	designPrompt := designPkt.String()
	if !strings.HasPrefix(designPrompt, "# Task: Design Issue #72\n") || !strings.Contains(designPrompt, "stage::design::pending") || !strings.Contains(designPrompt, "stage::design::error") {
		t.Fatalf("unexpected design task packet:\n%s", designPrompt)
	}
	designTranscript := writeTranscriptJSONL(t, tmpFiles, "design.jsonl", []string{userInputLine(t, designPrompt)})
	if d := hook.Evaluate(makeRoleRunCmd("gh issue edit 72 --add-label stage::design::error --remove-label stage::design::running", repoRoot, designTranscript), hook.DefaultExemptLabels); d.Decision != "allow" {
		t.Fatalf("RoleDesign must be allowed to set stage::design::error on bound issue, got %+v", d)
	}
	if d := hook.Evaluate(makeRoleRunCmd("gh issue edit 72 --add-label stage::implement::pending", repoRoot, designTranscript), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("RoleDesign must be denied non-design stage::* edits, got %+v", d)
	}
	if d := hook.Evaluate(makeToolPayload("write_file", map[string]any{"Path": filepath.Join(repoRoot, "README.md")}, repoRoot, designTranscript), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("RoleDesign must be denied repo writes, got %+v", d)
	}

	// Stage 1c: Converge Issue contract via `andon issue update` -> (task::in-progress, stage::implement::pending)
	convergedPath := filepath.Join(tmpFiles, "converged-issue.md")
	convergedBody := "```yaml\nscope:\n  - skills/\n  - tests/\ninvariants:\n  - \"dual labels stay mutually exclusive\"\nnon_goals:\n  - \"no board\"\nacceptance:\n  - \"full lifecycle passes\"\n```\n\n## 1. Goal\nAlign pipeline.\n"
	if err := os.WriteFile(convergedPath, []byte(convergedBody), 0o644); err != nil {
		t.Fatal(err)
	}
	var updateOut bytes.Buffer
	updateCmd := cli.NewIssueCommand()
	updateCmd.SetOut(&updateOut)
	updateCmd.SetArgs([]string{"update", "72", "--body-file", convergedPath, "--json"})
	if err := updateCmd.Execute(); err != nil {
		t.Fatalf("andon issue update 72 failed: %v", err)
	}
	assertDualLabels(github.LabelTaskInProgress, github.LabelStageImplementPending)

	// Stage 2: Implement dispatch via `andon task implement` + RoleImplement hook guards
	var implPkt bytes.Buffer
	implCmd := cli.NewTaskCommand()
	implCmd.SetOut(&implPkt)
	implCmd.SetArgs([]string{"implement", "72"})
	if err := implCmd.Execute(); err != nil {
		t.Fatalf("andon task implement 72 failed: %v", err)
	}
	implPrompt := implPkt.String()
	if !strings.HasPrefix(implPrompt, "# Task: Implement Issue #72\n") || !strings.Contains(implPrompt, "stage::verify::pending") {
		t.Fatalf("unexpected implement task packet:\n%s", implPrompt)
	}
	implTranscript := writeTranscriptJSONL(t, tmpFiles, "impl.jsonl", []string{userInputLine(t, implPrompt)})
	if d := hook.Evaluate(makeRoleRunCmd("gh issue edit 72 --add-label stage::implement::error", repoRoot, implTranscript), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("RoleImplement must be denied raw pipeline label mutation, got %+v", d)
	}
	if d := hook.Evaluate(makeRoleRunCmd("andon pr close 72 101", repoRoot, implTranscript), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("RoleImplement must be denied andon pr close, got %+v", d)
	}

	// Stage 2b: Open PR via `andon pr create` -> (task::in-progress, stage::verify::pending)
	prBodyPath := filepath.Join(tmpFiles, "pr.md")
	if err := os.WriteFile(prBodyPath, []byte("```yaml\nissue: \"#72\"\ndeviations: none\nevidence:\n  - \"make test passed\"\n```\n\nImplemented.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var prCreateOut bytes.Buffer
	prCreateCmd := cli.NewPRCommand()
	prCreateCmd.SetOut(&prCreateOut)
	prCreateCmd.SetArgs([]string{"create", "--title", "feat: implement #72", "--body-file", prBodyPath, "--json"})
	if err := prCreateCmd.Execute(); err != nil {
		t.Fatalf("andon pr create failed: %v", err)
	}
	assertDualLabels(github.LabelTaskInProgress, github.LabelStageVerifyPending)

	// Stage 3: Verify loop — Round 1 full verify, REQUEST_CHANGES -> rework push -> Round 2 incremental verify
	var rev1Pkt bytes.Buffer
	rev1Cmd := cli.NewTaskCommand()
	rev1Cmd.SetOut(&rev1Pkt)
	rev1Cmd.SetArgs([]string{"verify", "72", "101"})
	if err := rev1Cmd.Execute(); err != nil {
		t.Fatalf("andon task verify round 1 failed: %v", err)
	}
	revPrompt := rev1Pkt.String()
	if !strings.HasPrefix(revPrompt, "# Task: Verify PR #101 for Issue #72\n") || !strings.Contains(revPrompt, "name: andon-verify") || !strings.Contains(revPrompt, "task::done") {
		t.Fatalf("unexpected verify task packet:\n%s", revPrompt)
	}
	revTranscript := writeTranscriptJSONL(t, tmpFiles, "verify.jsonl", []string{userInputLine(t, revPrompt)})
	if d := hook.Evaluate(makeToolPayload("edit_file", map[string]any{"Path": filepath.Join(repoRoot, "README.md")}, repoRoot, revTranscript), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("RoleVerifyReadonly must be denied repo edits, got %+v", d)
	}
	if d := hook.Evaluate(makeRoleRunCmd("andon pr close 72 101", repoRoot, revTranscript), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("RoleVerifyReadonly must be denied andon pr close, got %+v", d)
	}

	// Simulate Verify REQUEST_CHANGES on aaaa1111, followed by rework commit bbbb2222
	mu.Lock()
	prReviews = `[{"state":"CHANGES_REQUESTED","body":"## Verdict: ` + "`REQUEST_CHANGES`" + `\n- Blocker: add edge-case test","submittedAt":"2026-12-05T10:00:00Z","commit":{"oid":"aaaa1111"}}]`
	prHeadOID = "bbbb2222"
	mu.Unlock()

	var rev2Out bytes.Buffer
	rev2Cmd := cli.NewTaskCommand()
	rev2Cmd.SetOut(&rev2Out)
	rev2Cmd.SetArgs([]string{"verify", "72", "101", "--json"})
	if err := rev2Cmd.Execute(); err != nil {
		t.Fatalf("andon task verify round 2 failed: %v", err)
	}
	var rev2JSON struct {
		ReviewRound                int    `json:"reviewRound"`
		ReviewMode                 string `json:"reviewMode"`
		SinceSHA                   string `json:"sinceSha"`
		InlinedPriorRequestChanges bool   `json:"inlinedPriorRequestChanges"`
	}
	if err := json.Unmarshal(rev2Out.Bytes(), &rev2JSON); err != nil {
		t.Fatalf("invalid round 2 JSON: %v\nraw=%s", err, rev2Out.String())
	}
	if rev2JSON.ReviewRound != 2 || rev2JSON.ReviewMode != "incremental" || rev2JSON.SinceSHA != "aaaa1111" || !rev2JSON.InlinedPriorRequestChanges {
		t.Fatalf("unexpected round 2 incremental review payload: %+v", rev2JSON)
	}

	// Stage 4: Verify APPROVE on bbbb2222 + green CI -> `andon pr close` -> (task::done, no stage::*)
	mu.Lock()
	prReviews = `[{"state":"CHANGES_REQUESTED","body":"## Verdict: ` + "`REQUEST_CHANGES`" + `\n- Blocker: add edge-case test","submittedAt":"2026-12-05T10:00:00Z","commit":{"oid":"aaaa1111"}},{"state":"COMMENTED","body":"## Verdict: ` + "`APPROVE`" + `\nAll blockers resolved.","submittedAt":"2026-12-05T10:05:00Z","commit":{"oid":"bbbb2222"}}]`
	mu.Unlock()

	var closeOut bytes.Buffer
	closeCmd := cli.NewPRCommand()
	closeCmd.SetOut(&closeOut)
	closeCmd.SetArgs([]string{"close", "72", "101", "--json"})
	if err := closeCmd.Execute(); err != nil {
		t.Fatalf("andon pr close 72 101 failed: %v", err)
	}
	assertDualLabels(github.LabelTaskDone, "")

	mu.Lock()
	if issueState != "CLOSED" || prState != "MERGED" {
		mu.Unlock()
		t.Fatalf("expected CLOSED issue and MERGED PR after closeout, got issue=%s pr=%s", issueState, prState)
	}
	for _, lbl := range []string{github.LabelTaskReady, github.LabelStageDesignPending} {
		if !ensuredLbls[lbl] {
			mu.Unlock()
			t.Fatalf("expected initial create label %q to be ensured via gh label create --force", lbl)
		}
	}
	for _, lbl := range []string{github.LabelTaskInProgress, github.LabelStageImplementPending, github.LabelStageVerifyPending, github.LabelTaskDone} {
		if ensuredLbls[lbl] {
			mu.Unlock()
			t.Fatalf("expected optimistic transition to skip gh label create --force for %q when edit succeeds", lbl)
		}
	}
	mu.Unlock()

	// Design error convergence: `andon issue update` with valid contract advances stage::design::error -> (task::in-progress, stage::implement::pending).
	mu.Lock()
	issueState = "OPEN"
	issueLabels = []string{github.LabelTaskInProgress, github.LabelStageDesignError}
	mu.Unlock()
	var blockedUpdateOut bytes.Buffer
	blockedUpdateCmd := cli.NewIssueCommand()
	blockedUpdateCmd.SetOut(&blockedUpdateOut)
	blockedUpdateCmd.SetArgs([]string{"update", "72", "--body-file", convergedPath, "--json"})
	if err := blockedUpdateCmd.Execute(); err != nil {
		t.Fatalf("andon issue update on error design issue failed: %v", err)
	}
	assertDualLabels(github.LabelTaskInProgress, github.LabelStageImplementPending)
}

func TestCaptureOutputs_LargeWritesDoNotDeadlock(t *testing.T) {
	payload := strings.Repeat("0123456789abcdef", 8*1024) // 128 KiB > OS pipe buffer on Windows (4 KiB) and Unix (64 KiB)
	stdout, stderr, err := captureOutputs(t, func() error {
		if _, wErr := os.Stdout.WriteString(payload); wErr != nil {
			return wErr
		}
		if _, wErr := os.Stderr.WriteString(payload); wErr != nil {
			return wErr
		}
		return nil
	})
	if err != nil {
		t.Fatalf("captureOutputs returned error: %v", err)
	}
	if len(stdout) != len(payload) || len(stderr) != len(payload) {
		t.Fatalf("captured lengths mismatch: stdout=%d stderr=%d want=%d", len(stdout), len(stderr), len(payload))
	}
}
