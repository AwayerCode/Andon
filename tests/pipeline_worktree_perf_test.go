package tests

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

type recordedCmd struct {
	dir  string
	name string
	args []string
}

func spyRealExecutor(t *testing.T) (*[]recordedCmd, *sync.Mutex, func()) {
	t.Helper()
	var (
		mu   sync.Mutex
		cmds []recordedCmd
	)
	restore := shared.SetCommandExecutor(func(ctx context.Context, dir, stdin, name string, args ...string) (string, string, error) {
		mu.Lock()
		cmds = append(cmds, recordedCmd{
			dir:  dir,
			name: name,
			args: append([]string(nil), args...),
		})
		mu.Unlock()

		cmd := exec.CommandContext(ctx, name, args...)
		if dir != "" {
			cmd.Dir = dir
		}
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Andon Test",
			"GIT_AUTHOR_EMAIL=andon@example.com",
			"GIT_COMMITTER_NAME=Andon Test",
			"GIT_COMMITTER_EMAIL=andon@example.com",
		)
		var stdoutBuf, stderrBuf bytes.Buffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
		err := cmd.Run()
		stdout := strings.TrimSpace(stdoutBuf.String())
		stderr := strings.TrimSpace(stderrBuf.String())
		if err != nil {
			detail := stderr
			if detail == "" {
				detail = stdout
			}
			if detail == "" {
				detail = err.Error()
			}
			return stdout, stderr, fmt.Errorf("command %s %s failed: %s", name, strings.Join(args, " "), detail)
		}
		return stdout, stderr, nil
	})
	return &cmds, &mu, restore
}

func countSubcommands(cmds []recordedCmd, name, subcmd string) int {
	n := 0
	for _, c := range cmds {
		if c.name == name && (subcmd == "" || (len(c.args) > 0 && c.args[0] == subcmd)) {
			n++
		}
	}
	return n
}

func countAndonCommands(cmds []recordedCmd) int {
	n := 0
	for _, c := range cmds {
		base := strings.ToLower(filepath.Base(c.name))
		if base == "andon" || base == "andon.exe" {
			n++
		}
	}
	return n
}

func TestPipelineWorktreePerf_InProcessCoWAndBatchedProbes(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	originDir := filepath.Join(tmp, "origin.git")
	mainRepo := filepath.Join(tmp, "repo")
	wtTmp := filepath.Join(tmp, "wt-tmp")
	if err := os.MkdirAll(wtTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wtTmp)
	t.Setenv("TMP", wtTmp)
	t.Setenv("TEMP", wtTmp)
	emptyGlobalIgnore := filepath.Join(tmp, "empty-ignore")
	if err := os.WriteFile(emptyGlobalIgnore, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", emptyGlobalIgnore)
	t.Setenv("XDG_CONFIG_HOME", tmp)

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

	if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte(".agents/hooks.json\nweb/node_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainRepo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	trackedClaude := `{"tracked":true}`
	if err := os.WriteFile(filepath.Join(mainRepo, ".claude", "settings.json"), []byte(trackedClaude), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainRepo, "web", "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "web", "placeholder.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", ".gitignore", ".claude/settings.json", "web/placeholder.txt")
	runGit(mainRepo, "commit", "-m", "initial")
	runGit(mainRepo, "push", "-u", "origin", "dev")

	// Main repo has:
	// - gitignored .agents/hooks.json
	// - git-tracked .claude/settings.json modified locally in mainRepo (must NEVER overwrite worktree's tracked copy!)
	// - non-gitignored .claude/settings.local.json (must warn and skip!)
	// - gitignored web/node_modules/pkg/dep.js for CoW cloning
	if err := os.MkdirAll(filepath.Join(mainRepo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooksJSON := `{"hooks":{"PreToolUse":[{"command":"andon hook pre-tool-use"}]}}`
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(hooksJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".claude", "settings.json"), []byte(`{"localMainEdit":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".claude", "settings.local.json"), []byte(`{"unignored":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "web", "node_modules", "pkg", "dep.js"), []byte("module.exports = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
		Worktree: shared.WorktreeConfig{CloneDirs: []string{"web/node_modules"}},
	}

	cmds, mu, restore := spyRealExecutor(t)
	defer restore()

	// 1. Fresh PrepareImplementWorktree: in-process CoW + batched git probes, 0 nested `andon`, 0 `git branch`.
	logs := &pipeline.LogBuffer{}
	wtPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, 1001, logs)
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	defer pipeline.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-1001")

	mu.Lock()
	freshCmds := append([]recordedCmd(nil), (*cmds)...)
	*cmds = nil
	mu.Unlock()

	if got := countAndonCommands(freshCmds); got != 0 {
		t.Fatalf("expected 0 nested andon invocations, got %d (%+v)", got, freshCmds)
	}
	if got := countSubcommands(freshCmds, "git", "branch"); got != 0 {
		t.Fatalf("expected 0 `git branch` calls (main branch parsed from porcelain), got %d", got)
	}
	if got := countSubcommands(freshCmds, "git", "worktree"); got != 2 {
		// 1x `git worktree list --porcelain` + 1x `git worktree add` (no duplicate list from nested setup!)
		t.Fatalf("expected exactly 2 `git worktree` calls (list + add), got %d (%+v)", got, freshCmds)
	}
	if got := countSubcommands(freshCmds, "git", "show-ref"); got != 1 {
		t.Fatalf("expected exactly 1 batched `git show-ref` call, got %d", got)
	}
	if got := countSubcommands(freshCmds, "git", "ls-files"); got != 1 {
		t.Fatalf("expected exactly 1 batched `git ls-files` call, got %d", got)
	}
	if got := countSubcommands(freshCmds, "git", "check-ignore"); got != 1 {
		t.Fatalf("expected exactly 1 batched `git check-ignore` call, got %d", got)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		var cpCmds []recordedCmd
		for _, c := range freshCmds {
			if c.name == "cp" {
				cpCmds = append(cpCmds, c)
			}
		}
		if len(cpCmds) != 1 {
			t.Fatalf("expected 1 in-process `cp` CoW call, got %d (%+v)", len(cpCmds), cpCmds)
		}
		wantFlagPrefix := "-Rc"
		if runtime.GOOS == "linux" {
			wantFlagPrefix = "-a --reflink=always"
		}
		if gotArgs := strings.Join(cpCmds[0].args, " "); !strings.HasPrefix(gotArgs, wantFlagPrefix+" ") {
			t.Fatalf("unexpected CoW cp args %q, want prefix %q", gotArgs, wantFlagPrefix)
		}
		depPath := filepath.Join(wtPath, "web", "node_modules", "pkg", "dep.js")
		if clonedData, readErr := os.ReadFile(depPath); readErr == nil {
			if string(clonedData) != "module.exports = 1;\n" {
				t.Fatalf("expected CoW cloned dep.js in worktree, got %q", string(clonedData))
			}
		} else {
			// Host filesystem (e.g., ext4/tmpfs/overlayfs on Linux CI) does not support reflink:
			// verify strict no-fallback + temp cleanup invariant, then materialize dir for warm-reuse check.
			if !os.IsNotExist(readErr) {
				t.Fatalf("unexpected error reading %s: %v", depPath, readErr)
			}
			if _, stErr := os.Lstat(filepath.Join(wtPath, "web", "node_modules")); !os.IsNotExist(stErr) {
				t.Fatalf("CoW failure must not fall back to copy or symlink, stat err=%v", stErr)
			}
			webEntries, rdErr := os.ReadDir(filepath.Join(wtPath, "web"))
			if rdErr != nil {
				t.Fatal(rdErr)
			}
			for _, e := range webEntries {
				if strings.Contains(e.Name(), ".andon-tmp.") {
					t.Fatalf("expected staging temp dir cleaned up after CoW failure, found %q", e.Name())
				}
			}
			foundCoWWarn := false
			for _, line := range logs.Lines() {
				if strings.Contains(line, "[worktree][warn] CoW clone of web/node_modules failed; skipped") {
					foundCoWWarn = true
					break
				}
			}
			if !foundCoWWarn {
				t.Fatalf("expected CoW failure warning in logs, got: %v", logs.Lines())
			}
			if err := os.MkdirAll(filepath.Join(wtPath, "web", "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Verify hook config invariants on disk.
	gotHooks, err := os.ReadFile(filepath.Join(wtPath, ".agents", "hooks.json"))
	if err != nil || string(gotHooks) != hooksJSON {
		t.Fatalf("expected gitignored .agents/hooks.json copied, got %q (err=%v)", string(gotHooks), err)
	}
	gotTracked, err := os.ReadFile(filepath.Join(wtPath, ".claude", "settings.json"))
	if err != nil || string(gotTracked) != trackedClaude {
		t.Fatalf("tracked .claude/settings.json MUST NOT be overwritten, got %q (err=%v)", string(gotTracked), err)
	}
	if _, err := os.Stat(filepath.Join(wtPath, ".claude", "settings.local.json")); !os.IsNotExist(err) {
		t.Fatalf("unignored .claude/settings.local.json MUST NOT be copied, stat err=%v", err)
	}
	if status := runGit(wtPath, "status", "--porcelain"); status != "" {
		t.Fatalf("expected clean git status in worktree, got:\n%s", status)
	}

	// 2. Warm reuse (after removing unignored file from mainRepo): 0 `ls-files`, 0 `check-ignore`, 0 `cp`, 0 `andon`!
	if err := os.Remove(filepath.Join(mainRepo, ".claude", "settings.local.json")); err != nil {
		t.Fatal(err)
	}
	// Also sync .claude/settings.json in mainRepo back to tracked content so every existing hook file is identical at dst.
	if err := os.WriteFile(filepath.Join(mainRepo, ".claude", "settings.json"), []byte(trackedClaude), 0o644); err != nil {
		t.Fatal(err)
	}

	reuseLogs := &pipeline.LogBuffer{}
	if _, err := pipeline.PrepareImplementWorktree(ctx, cfg, 1001, reuseLogs); err != nil {
		t.Fatalf("warm reuse PrepareImplementWorktree failed: %v", err)
	}

	mu.Lock()
	reuseCmds := append([]recordedCmd(nil), (*cmds)...)
	*cmds = nil
	mu.Unlock()

	if len(reuseCmds) != 1 || reuseCmds[0].name != "git" || len(reuseCmds[0].args) == 0 || reuseCmds[0].args[0] != "worktree" {
		t.Fatalf("expected warm reuse to execute ONLY 1 `git worktree list --porcelain` command, got: %+v", reuseCmds)
	}

	// 3. Rework worktree preparation: consolidated ref probes, 0 `git branch`, 0 `andon`.
	// Create a PR branch on origin to exercise PrepareReworkWorktree switch + fast-forward.
	runGit(wtPath, "config", "user.name", "Andon Test")
	runGit(wtPath, "config", "user.email", "andon@example.com")
	if err := os.WriteFile(filepath.Join(wtPath, "feature.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(wtPath, "add", "feature.txt")
	runGit(wtPath, "commit", "-m", "feat v1")
	runGit(wtPath, "push", "origin", "feat/issue-1001:fix/issue-1001-pr")

	reworkLogs := &pipeline.LogBuffer{}
	reworkWT, err := pipeline.PrepareReworkWorktree(ctx, cfg, pipeline.Task{
		IssueNumber: 1001,
		PRNumber:    2001,
		PRHeadRef:   "fix/issue-1001-pr",
	}, reworkLogs)
	if err != nil {
		t.Fatalf("PrepareReworkWorktree failed: %v", err)
	}
	if reworkWT != wtPath {
		t.Fatalf("rework path = %q, want %q", reworkWT, wtPath)
	}

	mu.Lock()
	reworkCmds := append([]recordedCmd(nil), (*cmds)...)
	*cmds = nil
	mu.Unlock()

	if got := countAndonCommands(reworkCmds); got != 0 {
		t.Fatalf("expected 0 nested andon invocations in PrepareReworkWorktree, got %d", got)
	}
	if got := countSubcommands(reworkCmds, "git", "branch"); got != 0 {
		t.Fatalf("expected 0 `git branch` calls in PrepareReworkWorktree, got %d", got)
	}
	if got := countSubcommands(reworkCmds, "git", "show-ref"); got != 1 {
		t.Fatalf("expected 1 batched `git show-ref` call in PrepareReworkWorktree, got %d", got)
	}
	if got := countSubcommands(reworkCmds, "git", "status"); got != 1 {
		t.Fatalf("expected 1 `git status` call (no duplicate after switch) in PrepareReworkWorktree, got %d", got)
	}
	if got := countSubcommands(reworkCmds, "git", "ls-files")+countSubcommands(reworkCmds, "git", "check-ignore"); got != 0 {
		t.Fatalf("expected 0 hook git probes when hook configs unchanged, got %d", got)
	}
}

func TestPipelineWorktreePerf_HookSyncTrackedShortCircuitsCheckIgnore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mainRepo := filepath.Join(tmp, "repo")
	wtTmp := filepath.Join(tmp, "wt-tmp")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wtTmp)
	t.Setenv("TMP", wtTmp)
	t.Setenv("TEMP", wtTmp)
	emptyGlobalIgnore := filepath.Join(tmp, "empty-ignore")
	if err := os.WriteFile(emptyGlobalIgnore, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", emptyGlobalIgnore)
	t.Setenv("XDG_CONFIG_HOME", tmp)

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Andon Test",
			"GIT_AUTHOR_EMAIL=andon@example.com",
			"GIT_COMMITTER_NAME=Andon Test",
			"GIT_COMMITTER_EMAIL=andon@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit(mainRepo, "init", "-b", "dev")
	if err := os.MkdirAll(filepath.Join(mainRepo, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(`{"v":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", ".agents/hooks.json")
	runGit(mainRepo, "commit", "-m", "track hooks")
	// Edit tracked file in mainRepo without committing; worktree must keep committed version.
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), []byte(`{"v":2}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
	}

	cmds, mu, restore := spyRealExecutor(t)
	defer restore()

	wtPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, 1002, &pipeline.LogBuffer{})
	if err != nil {
		t.Fatalf("PrepareImplementWorktree failed: %v", err)
	}
	defer pipeline.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-1002")

	mu.Lock()
	recorded := append([]recordedCmd(nil), (*cmds)...)
	mu.Unlock()

	if got := countSubcommands(recorded, "git", "ls-files"); got != 1 {
		t.Fatalf("expected 1 git ls-files call, got %d", got)
	}
	if got := countSubcommands(recorded, "git", "check-ignore"); got != 0 {
		t.Fatalf("expected 0 git check-ignore calls when all candidates are tracked, got %d", got)
	}
	gotWT, err := os.ReadFile(filepath.Join(wtPath, ".agents", "hooks.json"))
	if err != nil || string(gotWT) != `{"v":1}` {
		t.Fatalf("tracked hook config was overwritten, got %q (err=%v)", string(gotWT), err)
	}
}

func TestSharedCoW_AtomicCleanupAndNoFallback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mainRoot := filepath.Join(tmp, "main")
	targetRoot := filepath.Join(tmp, "wt")
	if err := os.MkdirAll(filepath.Join(mainRoot, "web", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(targetRoot, "web"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Same root (including via symlink) plans nothing.
	linkMain := filepath.Join(tmp, "main-link")
	if err := os.Symlink(mainRoot, linkMain); err == nil {
		if planned := shared.PlanCowCloneDirs(mainRoot, linkMain, []string{"web/node_modules"}); len(planned) != 0 {
			t.Fatalf("expected empty plan for symlinked same root, got %v", planned)
		}
	}

	// Valid target plans web/node_modules.
	planned := shared.PlanCowCloneDirs(mainRoot, targetRoot, []string{"web/node_modules", "missing/node_modules"})
	if len(planned) != 1 || planned[0] != "web/node_modules" {
		t.Fatalf("unexpected planned dirs: %v", planned)
	}

	// Failure during cp leaves zero temp dirs and never creates destination or symlink.
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "cp" {
			tmpStage := args[len(args)-1]
			_ = os.MkdirAll(tmpStage, 0o755)
			_ = os.WriteFile(filepath.Join(tmpStage, "partial.js"), []byte("x"), 0o644)
			return "", "reflink unsupported", errors.New("exit 1")
		}
		return "", "", nil
	})
	cloned, warnings := shared.CloneDirsAtomicCoW(ctx, mainRoot, targetRoot, planned)
	restore()

	if len(cloned) != 0 || len(warnings) != 1 {
		t.Fatalf("expected 0 cloned and 1 warning on CoW failure, got cloned=%v warnings=%v", cloned, warnings)
	}
	entries, err := os.ReadDir(filepath.Join(targetRoot, "web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected temp staging dir cleaned up with zero leftovers, got %v", entries)
	}

	if runtime.GOOS == "windows" {
		return
	}

	// Successful cp atomically renames staging dir into targetRoot/web/node_modules.
	restore = shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "cp" {
			tmpStage := args[len(args)-1]
			if err := os.MkdirAll(tmpStage, 0o755); err != nil {
				return "", "", err
			}
			if err := os.WriteFile(filepath.Join(tmpStage, "ok.js"), []byte("ok"), 0o644); err != nil {
				return "", "", err
			}
			return "", "", nil
		}
		return "", "", nil
	})
	defer restore()

	_, cloned, warnings = shared.SetupWorktreeCloneDirs(ctx, mainRoot, targetRoot, []string{"web/node_modules"})
	if len(warnings) != 0 || len(cloned) != 1 || cloned[0] != "web/node_modules" {
		t.Fatalf("expected successful SetupWorktreeCloneDirs, got cloned=%v warnings=%v", cloned, warnings)
	}
	data, err := os.ReadFile(filepath.Join(targetRoot, "web", "node_modules", "ok.js"))
	if err != nil || string(data) != "ok" {
		t.Fatalf("expected atomically renamed ok.js, got %q (err=%v)", string(data), err)
	}
}

// Regression test covering PrepareImplementWorktree's in-process CoW path on both
// non-reflink filesystems (e.g. Linux ext4/overlayfs CI runners) and CoW-capable filesystems.
func TestPipelineWorktreePerf_InProcessCoWUnsupportedFSAndSuccessPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX cp CoW executor test only applies on darwin/linux")
	}

	setupRepo := func(t *testing.T) string {
		t.Helper()
		tmp := t.TempDir()
		mainRepo := filepath.Join(tmp, "repo")
		wtTmp := filepath.Join(tmp, "wt-tmp")
		if err := os.MkdirAll(wtTmp, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", wtTmp)
		t.Setenv("TMP", wtTmp)
		t.Setenv("TEMP", wtTmp)
		emptyGlobalIgnore := filepath.Join(tmp, "empty-ignore")
		if err := os.WriteFile(emptyGlobalIgnore, []byte(""), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_CONFIG_GLOBAL", emptyGlobalIgnore)
		t.Setenv("XDG_CONFIG_HOME", tmp)

		if err := os.MkdirAll(filepath.Join(mainRepo, "web", "node_modules", "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mainRepo, "web", "placeholder.txt"), []byte("keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte("web/node_modules/\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = mainRepo
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Andon Test",
				"GIT_AUTHOR_EMAIL=andon@example.com",
				"GIT_COMMITTER_NAME=Andon Test",
				"GIT_COMMITTER_EMAIL=andon@example.com",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
			}
		}
		runGit("init", "-b", "dev")
		runGit("add", ".gitignore", "web/placeholder.txt")
		runGit("commit", "-m", "init")

		if err := os.WriteFile(filepath.Join(mainRepo, "web", "node_modules", "pkg", "dep.js"), []byte("module.exports = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return mainRepo
	}

	spyWithCPHandler := func(t *testing.T, onCP func(tmpStage string) (string, string, error)) (*[]recordedCmd, *sync.Mutex, func()) {
		t.Helper()
		var (
			mu   sync.Mutex
			cmds []recordedCmd
		)
		restore := shared.SetCommandExecutor(func(ctx context.Context, dir, stdin, name string, args ...string) (string, string, error) {
			mu.Lock()
			cmds = append(cmds, recordedCmd{dir: dir, name: name, args: append([]string(nil), args...)})
			mu.Unlock()
			if name == "cp" {
				return onCP(args[len(args)-1])
			}
			cmd := exec.CommandContext(ctx, name, args...)
			if dir != "" {
				cmd.Dir = dir
			}
			if stdin != "" {
				cmd.Stdin = strings.NewReader(stdin)
			}
			var stdoutBuf, stderrBuf bytes.Buffer
			cmd.Stdout = &stdoutBuf
			cmd.Stderr = &stderrBuf
			err := cmd.Run()
			return strings.TrimSpace(stdoutBuf.String()), strings.TrimSpace(stderrBuf.String()), err
		})
		return &cmds, &mu, restore
	}

	t.Run("unsupported_reflink_no_fallback", func(t *testing.T) {
		ctx := context.Background()
		mainRepo := setupRepo(t)
		cfg := &shared.Config{
			RepoRoot: mainRepo,
			Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
			Worktree: shared.WorktreeConfig{CloneDirs: []string{"web/node_modules"}},
		}

		cmds, mu, restore := spyWithCPHandler(t, func(tmpStage string) (string, string, error) {
			_ = os.MkdirAll(filepath.Join(tmpStage, "pkg"), 0o755)
			_ = os.WriteFile(filepath.Join(tmpStage, "pkg", "partial.js"), []byte("partial"), 0o644)
			return "", "cp: failed to clone: Operation not supported", errors.New("exit 1")
		})
		defer restore()

		logs := &pipeline.LogBuffer{}
		wtPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, 1003, logs)
		if err != nil {
			t.Fatalf("PrepareImplementWorktree failed: %v", err)
		}
		defer pipeline.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-1003")

		mu.Lock()
		recorded := append([]recordedCmd(nil), (*cmds)...)
		mu.Unlock()
		if got := countAndonCommands(recorded); got != 0 {
			t.Fatalf("expected 0 nested andon invocations, got %d", got)
		}
		if got := countSubcommands(recorded, "cp", ""); got != 1 {
			t.Fatalf("expected 1 cp invocation, got %d", got)
		}
		if _, err := os.Lstat(filepath.Join(wtPath, "web", "node_modules")); !os.IsNotExist(err) {
			t.Fatalf("expected no fallback directory or symlink on CoW failure, stat err=%v", err)
		}
		entries, err := os.ReadDir(filepath.Join(wtPath, "web"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ".andon-tmp.") {
				t.Fatalf("expected temp staging dir cleaned up, found %q", e.Name())
			}
		}
		warned := false
		for _, line := range logs.Lines() {
			if strings.Contains(line, "[worktree][warn] CoW clone of web/node_modules failed; skipped") {
				warned = true
				break
			}
		}
		if !warned {
			t.Fatalf("expected CoW failure warning in logs, got %v", logs.Lines())
		}
	})

	t.Run("simulated_cow_success_and_warm_reuse", func(t *testing.T) {
		ctx := context.Background()
		mainRepo := setupRepo(t)
		cfg := &shared.Config{
			RepoRoot: mainRepo,
			Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
			Worktree: shared.WorktreeConfig{CloneDirs: []string{"web/node_modules"}},
		}

		cmds, mu, restore := spyWithCPHandler(t, func(tmpStage string) (string, string, error) {
			if err := os.MkdirAll(filepath.Join(tmpStage, "pkg"), 0o755); err != nil {
				return "", "", err
			}
			if err := os.WriteFile(filepath.Join(tmpStage, "pkg", "dep.js"), []byte("module.exports = 1;\n"), 0o644); err != nil {
				return "", "", err
			}
			return "", "", nil
		})
		defer restore()

		logs := &pipeline.LogBuffer{}
		wtPath, err := pipeline.PrepareImplementWorktree(ctx, cfg, 1004, logs)
		if err != nil {
			t.Fatalf("PrepareImplementWorktree failed: %v", err)
		}
		defer pipeline.RemoveWorktreeForBranch(ctx, mainRepo, "feat/issue-1004")

		data, err := os.ReadFile(filepath.Join(wtPath, "web", "node_modules", "pkg", "dep.js"))
		if err != nil || string(data) != "module.exports = 1;\n" {
			t.Fatalf("expected cloned dep.js in worktree, got %q (err=%v)", string(data), err)
		}

		mu.Lock()
		*cmds = nil
		mu.Unlock()

		if _, err := pipeline.PrepareImplementWorktree(ctx, cfg, 1004, &pipeline.LogBuffer{}); err != nil {
			t.Fatalf("warm reuse PrepareImplementWorktree failed: %v", err)
		}
		mu.Lock()
		reuseCmds := append([]recordedCmd(nil), (*cmds)...)
		mu.Unlock()

		if len(reuseCmds) != 1 || reuseCmds[0].name != "git" || len(reuseCmds[0].args) == 0 || reuseCmds[0].args[0] != "worktree" {
			t.Fatalf("expected warm reuse to execute ONLY 1 git worktree list command, got %+v", reuseCmds)
		}
	})
}

func BenchmarkPrepareImplementWorktreeReuse(b *testing.B) {
	ctx := context.Background()
	tmp := b.TempDir()
	mainRepo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(mainRepo, ".agents"), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainRepo, "web", "node_modules"), 0o755); err != nil {
		b.Fatal(err)
	}
	hooks := []byte(`{"hooks":{}}`)
	if err := os.WriteFile(filepath.Join(mainRepo, ".agents", "hooks.json"), hooks, 0o644); err != nil {
		b.Fatal(err)
	}

	b.Setenv("TMPDIR", tmp)
	b.Setenv("TMP", tmp)
	b.Setenv("TEMP", tmp)

	// Point ImplWorktreePath(42) to existing directory by placing it at <tmp>/andon-worktrees/issue-42-impl.
	implWT := pipeline.ImplWorktreePath(42)
	if err := os.MkdirAll(filepath.Join(implWT, ".agents"), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(implWT, "web", "node_modules"), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(implWT, ".agents", "hooks.json"), hooks, 0o644); err != nil {
		b.Fatal(err)
	}

	porcelain := fmt.Sprintf("worktree %s\nHEAD 1111\nbranch refs/heads/dev\n\nworktree %s\nHEAD 2222\nbranch refs/heads/feat/issue-42\n", mainRepo, implWT)
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "list" {
			return porcelain, "", nil
		}
		return "", "", fmt.Errorf("unexpected command: %s %v", name, args)
	})
	defer restore()

	cfg := &shared.Config{
		RepoRoot: mainRepo,
		Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
		PR:       shared.PRConfig{TargetBranch: "dev"},
		Worktree: shared.WorktreeConfig{CloneDirs: []string{"web/node_modules"}},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := pipeline.PrepareImplementWorktree(ctx, cfg, 42, nil); err != nil {
			b.Fatalf("PrepareImplementWorktree failed: %v", err)
		}
	}
}

func BenchmarkPlanCowCloneDirs(b *testing.B) {
	tmp := b.TempDir()
	mainRoot := filepath.Join(tmp, "main")
	targetRoot := filepath.Join(tmp, "wt")
	dirs := []string{"backend/node_modules", "web/node_modules", "mobile/node_modules"}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(mainRoot, filepath.FromSlash(d)), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(targetRoot, filepath.FromSlash(d))), 0o755); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = shared.PlanCowCloneDirs(mainRoot, targetRoot, dirs)
	}
}
