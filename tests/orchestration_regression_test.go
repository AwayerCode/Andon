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

func TestOrchestration_DataStatusFullLifecycleAndHookInvariants(t *testing.T) {
	// Set up an isolated repo using the real embedded skills installed via `workspace.InstallSkills`
	// and an andon.yaml using single-dimension status::* / loops config.
	repoRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `branches:
  dev: dev
  prod: main
reworkLimit: 3
loops:
  default:
    agent: agy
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
	// status::design -> status::implement ⇄ status::verify -> status::done + status::human recovery lifecycle.
	var (
		mu          sync.Mutex
		issueTitle  = "feat: single-dimension data lifecycle"
		issueBody   string
		issueState  = "OPEN"
		issueLabels []string
		comments    []string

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
		case name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "comment":
			comments = append(comments, stdin)
			return "", "", nil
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

	assertTaskStatusLabels := func(wantTask, wantStatus string) {
		t.Helper()
		mu.Lock()
		cur := append([]string(nil), issueLabels...)
		mu.Unlock()
		parsed := github.ParseTaskStatusLabels(cur)
		if !parsed.Valid {
			t.Fatalf("invalid task/status labels %v: %s", cur, parsed.Error)
		}
		if parsed.Task != wantTask || parsed.Status != wantStatus {
			t.Fatalf("labels=%v -> parsed=(%s, %s), want (%s, %s)", cur, parsed.Task, parsed.Status, wantTask, wantStatus)
		}
	}

	// Stage 1: Raw Design intake via `andon issue create --design` -> task::design + status::todo
	tmpFiles := t.TempDir()
	rawIdeaPath := filepath.Join(tmpFiles, "raw-idea.md")
	if err := os.WriteFile(rawIdeaPath, []byte("Rough requirement: orthogonal task/status lifecycle.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var createOut bytes.Buffer
	createCmd := cli.NewIssueCommand()
	createCmd.SetOut(&createOut)
	createCmd.SetArgs([]string{"create", "--design", "--title", "feat: data lifecycle", "--body-file", rawIdeaPath, "--json"})
	if err := createCmd.Execute(); err != nil {
		t.Fatalf("andon issue create --design failed: %v", err)
	}
	assertTaskStatusLabels(github.LabelTaskDesign, github.LabelStatusTodo)

	// Verify explicit ANDON_ROLE hook anti-bypass & role-isolation invariants across stages.
	t.Run("hook_explicit_role_invariants", func(t *testing.T) {
		// Operator (unset ANDON_ROLE) keeps anti-bypass guardrails and --force confirmation.
		t.Setenv(hook.EnvAndonRole, "")
		t.Setenv(hook.EnvAndonIssue, "")
		if d := hook.Evaluate(makeCwdRunCmd("gh issue create --title bypass --body x", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("operator must block raw gh issue create, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 72 --add-label task::implement", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("operator must block raw gh issue edit task::* mutation, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh pr merge 101", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("operator must block raw gh pr merge, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("andon pr close 72 101 --force", repoRoot), hook.DefaultExemptLabels); d.Decision != "force_ask" {
			t.Fatalf("operator andon pr close --force must return force_ask, got %+v", d)
		}

		// Design role stays read-only on repo files and may only escalate its bound issue to status::block.
		t.Setenv(hook.EnvAndonRole, "design")
		t.Setenv(hook.EnvAndonIssue, "72")
		if d := hook.Evaluate(makeToolPayload("edit_file", map[string]any{"Path": filepath.Join(repoRoot, "andon.yaml")}, repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("design role must block repo edits, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 72 --add-label status::block --remove-label status::in-progress", repoRoot), hook.DefaultExemptLabels); d.Decision != "allow" {
			t.Fatalf("design role must allow escalating bound issue to status::block, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 72 --add-label task::implement", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("design role must block unauthorized task::implement edit, got %+v", d)
		}

		// Implement role cannot self-review or close/merge PRs.
		t.Setenv(hook.EnvAndonRole, "implement")
		if d := hook.Evaluate(makeCwdRunCmd("gh pr review 101 --approve", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("implement role must block gh pr review, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("andon pr close 72 101", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("implement role must block andon pr close, got %+v", d)
		}

		// Verify role stays read-only on repo files, allows gh pr review and gated andon pr close, blocks --force.
		t.Setenv(hook.EnvAndonRole, "verify")
		if d := hook.Evaluate(makeToolPayload("write_file", map[string]any{"Path": filepath.Join(repoRoot, "new.go")}, repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("verify role must block repo writes, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh pr review 101 --approve", repoRoot), hook.DefaultExemptLabels); d.Decision != "allow" {
			t.Fatalf("verify role must allow gh pr review, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("andon pr close 72 101", repoRoot), hook.DefaultExemptLabels); d.Decision != "allow" {
			t.Fatalf("verify role must allow gated andon pr close, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("andon pr close 72 101 --force", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("verify role must block andon pr close --force, got %+v", d)
		}
	})

	// Stage 1b: Converge Issue contract via `andon issue update --keep-design` -> task::design + status::done,
	// then promote via `andon issue update` -> task::implement + status::todo.
	mu.Lock()
	issueLabels = []string{github.LabelTaskDesign, github.LabelStatusInProgress}
	mu.Unlock()
	convergedPath := filepath.Join(tmpFiles, "converged-issue.md")
	convergedBody := "```yaml\nscope:\n  - source/loop/\n  - tests/\ninvariants:\n  - \"orthogonal task/status labels stay mutually exclusive\"\nnon_goals:\n  - \"no board\"\nacceptance:\n  - \"full lifecycle passes\"\n```\n\n## 1. Goal\nAlign lifecycle.\n"
	if err := os.WriteFile(convergedPath, []byte(convergedBody), 0o644); err != nil {
		t.Fatal(err)
	}
	var holdOut bytes.Buffer
	holdCmd := cli.NewIssueCommand()
	holdCmd.SetOut(&holdOut)
	holdCmd.SetArgs([]string{"update", "72", "--body-file", convergedPath, "--keep-design", "--json"})
	if err := holdCmd.Execute(); err != nil {
		t.Fatalf("andon issue update 72 --keep-design failed: %v", err)
	}
	assertTaskStatusLabels(github.LabelTaskDesign, github.LabelStatusDone)

	var updateOut bytes.Buffer
	updateCmd := cli.NewIssueCommand()
	updateCmd.SetOut(&updateOut)
	updateCmd.SetArgs([]string{"update", "72", "--body-file", convergedPath, "--json"})
	if err := updateCmd.Execute(); err != nil {
		t.Fatalf("andon issue update 72 failed: %v", err)
	}
	assertTaskStatusLabels(github.LabelTaskImplement, github.LabelStatusTodo)

	// Stage 2: Open non-Draft PR via `andon pr create` -> task::verify + status::todo
	mu.Lock()
	issueLabels = []string{github.LabelTaskImplement, github.LabelStatusInProgress}
	mu.Unlock()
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
	assertTaskStatusLabels(github.LabelTaskVerify, github.LabelStatusTodo)

	// Stage 3: Verify APPROVE on latest HEAD + green CI -> `andon pr close` -> task::verify + status::done
	mu.Lock()
	issueLabels = []string{github.LabelTaskVerify, github.LabelStatusInProgress}
	prHeadOID = "bbbb2222"
	prReviews = `[{"state":"CHANGES_REQUESTED","body":"## Verdict: ` + "`REQUEST_CHANGES`" + `\n- Blocker: add edge-case test","submittedAt":"2026-12-05T10:00:00Z","commit":{"oid":"aaaa1111"}},{"state":"COMMENTED","body":"## Verdict: ` + "`APPROVE`" + `\nAll blockers resolved.","submittedAt":"2026-12-05T10:05:00Z","commit":{"oid":"bbbb2222"}}]`
	mu.Unlock()

	var closeOut bytes.Buffer
	closeCmd := cli.NewPRCommand()
	closeCmd.SetOut(&closeOut)
	closeCmd.SetArgs([]string{"close", "72", "101", "--json"})
	if err := closeCmd.Execute(); err != nil {
		t.Fatalf("andon pr close 72 101 failed: %v", err)
	}
	assertTaskStatusLabels(github.LabelTaskVerify, github.LabelStatusDone)

	mu.Lock()
	if issueState != "CLOSED" || prState != "MERGED" {
		mu.Unlock()
		t.Fatalf("expected CLOSED issue and MERGED PR after closeout, got issue=%s pr=%s", issueState, prState)
	}
	if !ensuredLbls[github.LabelTaskDesign] || !ensuredLbls[github.LabelStatusTodo] {
		mu.Unlock()
		t.Fatalf("expected initial create labels (%s, %s) to be ensured via gh label create --force, got %+v", github.LabelTaskDesign, github.LabelStatusTodo, ensuredLbls)
	}
	for _, lbl := range []string{github.LabelTaskImplement, github.LabelTaskVerify, github.LabelStatusDone} {
		if ensuredLbls[lbl] {
			mu.Unlock()
			t.Fatalf("expected optimistic transition to skip gh label create --force for %q when edit succeeds", lbl)
		}
	}
	mu.Unlock()

	// Stage 4: Block & unblock via `andon issue unblock 72` preserving task::implement
	mu.Lock()
	issueState = "OPEN"
	issueLabels = []string{github.LabelTaskImplement, github.LabelStatusBlock}
	mu.Unlock()
	var unblockOut bytes.Buffer
	unblockCmd := cli.NewIssueCommand()
	unblockCmd.SetOut(&unblockOut)
	unblockCmd.SetArgs([]string{"unblock", "72", "--json"})
	if err := unblockCmd.Execute(); err != nil {
		t.Fatalf("andon issue unblock 72 failed: %v", err)
	}
	assertTaskStatusLabels(github.LabelTaskImplement, github.LabelStatusTodo)
	mu.Lock()
	gotComments := append([]string(nil), comments...)
	mu.Unlock()
	if len(gotComments) != 1 {
		t.Fatalf("expected 1 unblock anchor comment, got %d", len(gotComments))
	}
	if m, ok := github.ParseUnblockMarker(gotComments[0]); !ok || m.Task != github.LabelTaskImplement {
		t.Fatalf("expected unblock marker targeting task::implement, got (%+v, %v)", m, ok)
	}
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
