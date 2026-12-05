package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func mockGitAndGH(t *testing.T, repoRoot, originHead, currentBranch, repoOwner string) func() {
	t.Helper()
	return shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			if repoRoot == "" {
				return "", "fatal: not a git repository", errors.New("not a git repository")
			}
			return repoRoot, "", nil
		case cmdStr == "git symbolic-ref refs/remotes/origin/HEAD":
			if originHead == "" {
				return "", "fatal: ref refs/remotes/origin/HEAD is not a symbolic ref", errors.New("no origin HEAD")
			}
			return originHead, "", nil
		case cmdStr == "git branch --show-current":
			return currentBranch, "", nil
		case cmdStr == "gh repo view --json owner":
			if repoOwner == "" {
				return "", "not a github repo", errors.New("gh repo view failed")
			}
			return `{"owner":{"login":"` + repoOwner + `"}}`, "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
}

func TestInit_DefaultOnboardingValidationAndIdempotency(t *testing.T) {
	repo := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	restore := mockGitAndGH(t, repo, "refs/remotes/origin/develop", "feat/x", "")
	defer restore()

	// 1. Default `andon init`
	res, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{})
	if err != nil {
		t.Fatalf("initcmd.Run failed: %v", err)
	}
	if res.TargetBranch != "develop" {
		t.Fatalf("expected targetBranch=develop from origin/HEAD, got %q", res.TargetBranch)
	}
	if res.Config.Status != workspace.StatusCreated {
		t.Fatalf("expected config StatusCreated, got %+v", res.Config)
	}
	if res.Hooks.Status != workspace.StatusCreated {
		t.Fatalf("expected hooks StatusCreated, got %+v", res.Hooks)
	}
	if res.Skills == nil || len(res.Skills.Items) != 5 {
		t.Fatalf("expected 5 installed skills, got %+v", res.Skills)
	}
	for _, item := range res.Skills.Items {
		if item.Status != workspace.StatusCreated {
			t.Fatalf("expected skill StatusCreated, got %+v", item)
		}
	}

	// Generated andon.yaml MUST pass strict shared.LoadConfigFromFile with HasBoard()==false
	cfgPath := filepath.Join(repo, "andon.yaml")
	cfg, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatalf("generated andon.yaml failed LoadConfigFromFile: %v", err)
	}
	if cfg.HasBoard() {
		t.Fatal("default generated andon.yaml must have HasBoard() == false")
	}
	if cfg.PR.TargetBranch != "develop" {
		t.Fatalf("expected parsed pr.targetBranch=develop, got %q", cfg.PR.TargetBranch)
	}

	// Generated .agents/hooks.json must be valid JSON containing andon-workflow-gate
	hooksPath := filepath.Join(repo, ".agents", "hooks.json")
	hooksRaw, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatalf("failed reading hooks.json: %v", err)
	}
	var hooksMap map[string]any
	if err := json.Unmarshal(hooksRaw, &hooksMap); err != nil {
		t.Fatalf("generated hooks.json is not valid JSON: %v", err)
	}
	if _, ok := hooksMap["andon-workflow-gate"]; !ok {
		t.Fatalf("generated hooks.json missing andon-workflow-gate: %s", string(hooksRaw))
	}

	// Must NEVER write to global ~/.agents/skills/, and defaults to adding managed ignore block in .gitignore
	if _, err := os.Stat(filepath.Join(fakeHome, ".agents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("andon init must never touch global ~/.agents, got err=%v", err)
	}
	gitIgnoreRaw := string(mustReadFile(t, filepath.Join(repo, ".gitignore")))
	if !strings.Contains(gitIgnoreRaw, "# >>> andon >>>") || !strings.Contains(gitIgnoreRaw, "andon.yaml") || !strings.Contains(gitIgnoreRaw, ".agents/hooks.json") {
		t.Fatalf("expected managed andon ignore block in .gitignore, got:\n%s", gitIgnoreRaw)
	}

	// 2. Idempotent second run preserves existing andon.yaml (skipped), hooks (unchanged), skills (unchanged)
	customYAML := string(mustReadFile(t, cfgPath)) + "\n# user comment\n"
	if err := os.WriteFile(cfgPath, []byte(customYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	res2, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{})
	if err != nil {
		t.Fatalf("second initcmd.Run failed: %v", err)
	}
	if res2.Config.Status != workspace.StatusSkipped {
		t.Fatalf("expected existing andon.yaml to be skipped, got %+v", res2.Config)
	}
	if string(mustReadFile(t, cfgPath)) != customYAML {
		t.Fatal("existing andon.yaml must not be overwritten without --force")
	}
	if res2.Hooks.Status != workspace.StatusUnchanged {
		t.Fatalf("expected identical hooks.json to be unchanged, got %+v", res2.Hooks)
	}
	if res2.Ignore == nil || res2.Ignore.Status != workspace.StatusUnchanged {
		t.Fatalf("expected identical .gitignore block to be unchanged, got %+v", res2.Ignore)
	}
	for _, item := range res2.Skills.Items {
		if item.Status != workspace.StatusUnchanged {
			t.Fatalf("expected identical skill to be unchanged, got %+v", item)
		}
	}

	// 3. --force overwrites existing andon.yaml
	resForce, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{
		TargetBranch: "release/v2",
		Force:        true,
	})
	if err != nil {
		t.Fatalf("initcmd.Run --force failed: %v", err)
	}
	if resForce.Config.Status != workspace.StatusUpdated {
		t.Fatalf("expected andon.yaml StatusUpdated on --force, got %+v", resForce.Config)
	}
	cfgAfter, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatalf("overwritten andon.yaml failed LoadConfigFromFile: %v", err)
	}
	if cfgAfter.PR.TargetBranch != "release/v2" {
		t.Fatalf("expected pr.targetBranch=release/v2, got %q", cfgAfter.PR.TargetBranch)
	}
}

func TestInit_BranchFallbackWithBoardAndNoSkills(t *testing.T) {
	// Case 1: origin/HEAD absent -> falls back to current branch; --with-board uses gh owner
	repo1 := t.TempDir()
	restore1 := mockGitAndGH(t, repo1, "", "trunk", "AcmeOrg")
	defer restore1()

	res1, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{
		WithBoard: true,
		NoSkills:  true,
	})
	if err != nil {
		t.Fatalf("initcmd.Run --with-board --no-skills failed: %v", err)
	}
	if res1.TargetBranch != "trunk" || res1.BoardOwner != "AcmeOrg" {
		t.Fatalf("unexpected branch/owner detection: %+v", res1)
	}
	if res1.Skills != nil {
		t.Fatalf("expected nil skills with --no-skills, got %+v", res1.Skills)
	}
	if _, err := os.Stat(filepath.Join(repo1, ".agents", "skills")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--no-skills must not create .agents/skills, got err=%v", err)
	}
	cfg1, err := shared.LoadConfigFromFile(repo1, filepath.Join(repo1, "andon.yaml"))
	if err != nil {
		t.Fatalf("--with-board andon.yaml failed LoadConfigFromFile: %v", err)
	}
	if !cfg1.HasBoard() || cfg1.Board.Owner != "AcmeOrg" || cfg1.Board.ProjectNumber != 1 {
		t.Fatalf("unexpected parsed board config: %+v", cfg1.Board)
	}

	// Case 2: both origin/HEAD and current branch empty -> falls back to "main"; gh fails -> "your-org-or-user"
	repo2 := t.TempDir()
	restore2 := mockGitAndGH(t, repo2, "", "", "")
	defer restore2()

	res2, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{
		WithBoard: true,
		NoSkills:  true,
	})
	if err != nil {
		t.Fatalf("fallback init failed: %v", err)
	}
	if res2.TargetBranch != "main" || res2.BoardOwner != "your-org-or-user" {
		t.Fatalf("expected main / your-org-or-user fallbacks, got branch=%q owner=%q", res2.TargetBranch, res2.BoardOwner)
	}
	cfg2, err := shared.LoadConfigFromFile(repo2, filepath.Join(repo2, "andon.yaml"))
	if err != nil {
		t.Fatalf("fallback --with-board andon.yaml failed LoadConfigFromFile: %v", err)
	}
	if !cfg2.HasBoard() || cfg2.Board.Owner != "your-org-or-user" || cfg2.PR.TargetBranch != "main" {
		t.Fatalf("unexpected fallback parsed config: %+v", cfg2)
	}
}

func TestInit_HooksMergeConflictBrokenJSONAndAntiPartialWrite(t *testing.T) {
	// 1. Existing hooks.json with unrelated hook -> safe merge preserving original hooks (including &&)
	repoMerge := t.TempDir()
	restoreMerge := mockGitAndGH(t, repoMerge, "refs/remotes/origin/main", "main", "")
	defer restoreMerge()

	hooksPath := filepath.Join(repoMerge, ".agents", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
		t.Fatal(err)
	}
	existingOther := `{
  "my-custom-hook": {
    "PreToolUse": [
      {
        "matcher": "run_command",
        "hooks": [
          {
            "type": "command",
            "command": "echo hello && echo world 2>&1",
            "timeout": 5
          }
        ]
      }
    ]
  }
}
`
	if err := os.WriteFile(hooksPath, []byte(existingOther), 0o644); err != nil {
		t.Fatal(err)
	}

	resMerge, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{NoSkills: true})
	if err != nil {
		t.Fatalf("merge init failed: %v", err)
	}
	if resMerge.Hooks.Status != workspace.StatusMerged {
		t.Fatalf("expected hooks StatusMerged, got %+v", resMerge.Hooks)
	}
	mergedRaw := string(mustReadFile(t, hooksPath))
	if !strings.Contains(mergedRaw, "echo hello && echo world 2>&1") {
		t.Fatalf("merged hooks.json altered unrelated command or escaped HTML chars:\n%s", mergedRaw)
	}
	var mergedObj map[string]any
	if err := json.Unmarshal([]byte(mergedRaw), &mergedObj); err != nil {
		t.Fatalf("merged hooks.json invalid JSON: %v", err)
	}
	if _, ok := mergedObj["my-custom-hook"]; !ok {
		t.Fatal("merged hooks.json dropped my-custom-hook")
	}
	if _, ok := mergedObj["andon-workflow-gate"]; !ok {
		t.Fatal("merged hooks.json missing andon-workflow-gate")
	}

	// 2. Existing different andon-workflow-gate without --force -> reject AND prevent partial writes!
	repoConflict := t.TempDir()
	restoreConflict := mockGitAndGH(t, repoConflict, "refs/remotes/origin/main", "main", "")
	defer restoreConflict()

	conflictHooksPath := filepath.Join(repoConflict, ".agents", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(conflictHooksPath), 0o755); err != nil {
		t.Fatal(err)
	}
	conflictContent := `{
  "other-hook": {"enabled": true},
  "andon-workflow-gate": {
    "PreToolUse": [
      {
        "matcher": "run_command",
        "hooks": [{"type": "command", "command": "custom-gate", "timeout": 3}]
      }
    ]
  }
}
`
	if err := os.WriteFile(conflictHooksPath, []byte(conflictContent), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = workspace.Onboard(context.Background(), workspace.OnboardOptions{})
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected conflict error mentioning --force, got: %v", err)
	}
	// Anti-partial-write: andon.yaml and .agents/skills MUST NOT have been written
	if _, statErr := os.Stat(filepath.Join(repoConflict, "andon.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("hooks conflict must abort before writing andon.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(repoConflict, ".agents", "skills")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("hooks conflict must abort before writing .agents/skills")
	}
	if string(mustReadFile(t, conflictHooksPath)) != conflictContent {
		t.Fatal("hooks.json must remain untouched on conflict")
	}

	// With --force: updates ONLY andon-workflow-gate and preserves other-hook
	resForce, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{Force: true, NoSkills: true})
	if err != nil {
		t.Fatalf("init --force failed: %v", err)
	}
	if resForce.Hooks.Status != workspace.StatusUpdated {
		t.Fatalf("expected hooks StatusUpdated with --force, got %+v", resForce.Hooks)
	}
	var updatedObj map[string]any
	if err := json.Unmarshal(mustReadFile(t, conflictHooksPath), &updatedObj); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(updatedObj["other-hook"], map[string]any{"enabled": true}) {
		t.Fatalf("other-hook was not preserved on --force update: %+v", updatedObj["other-hook"])
	}
	updatedRaw := string(mustReadFile(t, conflictHooksPath))
	if !strings.Contains(updatedRaw, "hook pre-tool-use") || !strings.Contains(updatedRaw, "decision") {
		t.Fatalf("andon-workflow-gate was not updated on --force: %s", updatedRaw)
	}

	// 3. Modified skill conflict aborts before writing andon.yaml or hooks.json
	repoSkillConflict := t.TempDir()
	restoreSkillConflict := mockGitAndGH(t, repoSkillConflict, "refs/remotes/origin/main", "main", "")
	defer restoreSkillConflict()

	modSkill := filepath.Join(repoSkillConflict, ".agents", "skills", "andon-ci", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(modSkill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modSkill, []byte("CUSTOM_CI_SKILL"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected skill conflict error mentioning --force, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(repoSkillConflict, "andon.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("skill conflict must abort before writing andon.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(repoSkillConflict, ".agents", "hooks.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("skill conflict must abort before writing .agents/hooks.json")
	}

	// 4. Broken / non-object hooks.json returns clear error and never corrupts or writes anything
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"invalid_json", `{"broken": [}`},
		{"json_array", `[{"not": "an object"}]`},
		{"json_null", `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repoBroken := t.TempDir()
			restoreBroken := mockGitAndGH(t, repoBroken, "refs/remotes/origin/main", "main", "")
			defer restoreBroken()

			p := filepath.Join(repoBroken, ".agents", "hooks.json")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}

			if _, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{Force: true}); err == nil {
				t.Fatalf("expected error for broken hooks.json (%s)", tc.name)
			}
			if string(mustReadFile(t, p)) != tc.content {
				t.Fatalf("broken hooks.json (%s) must remain untouched", tc.name)
			}
			if _, statErr := os.Stat(filepath.Join(repoBroken, "andon.yaml")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("broken hooks.json (%s) must not write andon.yaml", tc.name)
			}
		})
	}
}

func TestInit_DryRunCLIAndOutsideGitRepo(t *testing.T) {
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	var out bytes.Buffer
	cmd := cli.NewInitCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("andon init --dry-run failed: %v", err)
	}

	var plan workspace.OnboardResult
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("failed decoding init --dry-run JSON: %v\nraw=%s", err, out.String())
	}
	if !plan.DryRun || plan.Config.Status != workspace.StatusCreated || plan.Hooks.Status != workspace.StatusCreated || plan.Skills == nil || len(plan.Skills.Items) != 5 {
		t.Fatalf("unexpected init --dry-run plan: %+v", plan)
	}

	// Zero disk writes
	entries, err := os.ReadDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("init --dry-run must not write any files, found %d entries", len(entries))
	}

	// Outside git repo fails cleanly
	restoreOutside := mockGitAndGH(t, "", "", "", "")
	defer restoreOutside()
	cmdOut := cli.NewInitCommand()
	if err := cmdOut.Execute(); err == nil || !strings.Contains(err.Error(), "Git repository") {
		t.Fatalf("expected git repo error outside repo, got: %v", err)
	}
}

func findCheck(t *testing.T, r *workspace.DoctorReport, name string) workspace.CheckItem {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found in report: %+v", name, r.Checks)
	return workspace.CheckItem{}
}

func makeHealthyRepo(t *testing.T, withBoard bool) string {
	t.Helper()
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "TestOrg")
	defer restore()
	if _, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{WithBoard: withBoard}); err != nil {
		t.Fatalf("failed preparing repo via initcmd: %v", err)
	}
	return repo
}

func TestDoctor_HealthyBoardlessAndWithBoard(t *testing.T) {
	home := t.TempDir()

	// 1. Healthy boardless repo
	repoBoardless := makeHealthyRepo(t, false)
	restore1 := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "Logged in to github.com", "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore1()

	deps1 := workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoBoardless, nil },
		Getenv:   func(string) string { return "" },
	}
	rep1 := workspace.Diagnose(context.Background(), deps1)
	if rep1.HasFailures() || rep1.Summary.Warn != 0 || rep1.Summary.OK != 5 || rep1.Summary.Skip != 1 {
		t.Fatalf("expected 5 ok, 1 skip, 0 warn, 0 fail; got summary=%+v checks=%+v", rep1.Summary, rep1.Checks)
	}
	if c := findCheck(t, rep1, "board"); c.Status != workspace.CheckSkip {
		t.Fatalf("expected board skip in boardless mode, got %+v", c)
	}

	// 2. Healthy repo WITH board connected
	repoBoard := makeHealthyRepo(t, true)
	restore2 := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "gh auth status":
			return "Logged in", "", nil
		case strings.HasPrefix(cmdStr, "gh project view "):
			return `{"id":"PVT_123"}`, "", nil
		case strings.HasPrefix(cmdStr, "gh project field-list "):
			return `{"fields":[{"id":"FLD_1","name":"Status","options":[{"id":"O1","name":"Todo"},{"id":"O2","name":"In Progress"},{"id":"O3","name":"Done"}]}]}`, "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore2()

	deps2 := workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoBoard, nil },
		Getenv:   func(string) string { return "" },
	}
	rep2 := workspace.Diagnose(context.Background(), deps2)
	if rep2.HasFailures() || rep2.Summary.Warn != 0 || rep2.Summary.OK != 6 {
		t.Fatalf("expected all 6 ok with connected board; got summary=%+v checks=%+v", rep2.Summary, rep2.Checks)
	}
	if c := findCheck(t, rep2, "board"); c.Status != workspace.CheckOK {
		t.Fatalf("expected board ok, got %+v", c)
	}
}

func TestDoctor_NonGitDirectorySkipsCleanly(t *testing.T) {
	home := t.TempDir()
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "Logged in", "", nil
		}
		return "", "", errors.New("unexpected command")
	})
	defer restore()

	rep := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return "", errors.New("not a git repository") },
		Getenv:   func(string) string { return "" },
	})
	if rep.HasFailures() || rep.Summary.Warn != 0 {
		t.Fatalf("non-git directory should not fail or warn when git/gh ok: summary=%+v checks=%+v", rep.Summary, rep.Checks)
	}
	for _, name := range []string{"config", "board", "hooks"} {
		if c := findCheck(t, rep, name); c.Status != workspace.CheckSkip {
			t.Fatalf("expected %s to be skip outside git repo, got %+v", name, c)
		}
	}
	if c := findCheck(t, rep, "skills"); c.Status != workspace.CheckOK || !strings.Contains(c.Message, "embedded") {
		t.Fatalf("expected skills ok with embedded fallback outside git repo, got %+v", c)
	}
}

func TestDoctor_BlockingFailures(t *testing.T) {
	home := t.TempDir()

	// 1. Missing git and missing gh -> both fail
	repMissingTools := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "", errors.New("not found") },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return "", errors.New("no git") },
		Getenv:   func(string) string { return "" },
	})
	if !repMissingTools.HasFailures() {
		t.Fatal("expected failures when git and gh are missing")
	}
	if c := findCheck(t, repMissingTools, "git"); c.Status != workspace.CheckFail {
		t.Fatalf("expected git fail, got %+v", c)
	}
	if c := findCheck(t, repMissingTools, "gh"); c.Status != workspace.CheckFail || !strings.Contains(c.Hint, "gh auth login") {
		t.Fatalf("expected gh fail with auth login hint, got %+v", c)
	}

	// 2. gh installed but not logged in -> fail with gh auth login hint
	restoreUnauth := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "", "not logged in", errors.New("exit status 1")
		}
		return "", "", errors.New("unexpected")
	})
	defer restoreUnauth()

	repUnauth := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return "", errors.New("no git") },
		Getenv:   func(string) string { return "" },
	})
	if c := findCheck(t, repUnauth, "gh"); c.Status != workspace.CheckFail || !strings.Contains(c.Hint, "gh auth login") {
		t.Fatalf("expected gh fail when unauthenticated, got %+v", c)
	}

	// 3. Invalid andon.yaml -> config fail
	repoBadCfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoBadCfg, "andon.yaml"), []byte("unknownKey: 123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	restoreOKAuth := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "ok", "", nil
		}
		return "", "", errors.New("unexpected")
	})
	defer restoreOKAuth()

	repBadCfg := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoBadCfg, nil },
		Getenv:   func(string) string { return "" },
	})
	if c := findCheck(t, repBadCfg, "config"); c.Status != workspace.CheckFail {
		t.Fatalf("expected config fail for invalid andon.yaml, got %+v", c)
	}

	// 4. Board connectivity failure -> board fail with projectNumber / gh auth refresh hint
	repoBoardFail := makeHealthyRepo(t, true)
	restoreBoardFail := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if cmdStr == "gh auth status" {
			return "ok", "", nil
		}
		return "", "missing scope project", errors.New("missing scope project")
	})
	defer restoreBoardFail()

	repBoardFail := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoBoardFail, nil },
		Getenv:   func(string) string { return "" },
	})
	if c := findCheck(t, repBoardFail, "board"); c.Status != workspace.CheckFail || !strings.Contains(c.Hint, "gh auth refresh -s project") {
		t.Fatalf("expected board fail with refresh hint, got %+v", c)
	}
}

func TestDoctor_HooksMatchingCrossPlatformAndBrokenJSON(t *testing.T) {
	// Direct and shell-wrapped fail-open command matching cases (macOS/Linux/Windows)
	validCmds := []string{
		"andon hook pre-tool-use",
		"andon.exe hook pre-tool-use",
		"ANDON.EXE hook pre-tool-use",
		"/usr/local/bin/andon hook pre-tool-use",
		`C:\Users\dev\bin\andon.exe hook pre-tool-use`,
		`"C:\Program Files\Andon\andon.exe" hook pre-tool-use`,
		`'/opt/my tools/andon' hook pre-tool-use`,
		`ANDON_DEBUG=1 andon hook pre-tool-use`,
		workspace.BuildPreToolUseHookCommand("darwin", "/Users/dev/.local/bin/andon"),
		workspace.BuildPreToolUseHookCommand("linux", "/opt/my's tools/andon"),
		workspace.BuildPreToolUseHookCommand("linux", ""),
		workspace.BuildPreToolUseHookCommand("windows", `C:\Users\dev\AppData\Local\Programs\andon\bin\andon.exe`),
		workspace.BuildPreToolUseHookCommand("windows", ""),
	}
	for _, cmd := range validCmds {
		if !workspace.IsAndonPreToolUseCommand(cmd) {
			t.Fatalf("expected IsAndonPreToolUseCommand(%q) == true", cmd)
		}
	}
	invalidCmds := []string{
		"",
		"andon version",
		"echo andon hook pre-tool-use",
		"other-andon hook pre-tool-use",
		"andon hook post-tool-use",
	}
	for _, cmd := range invalidCmds {
		if workspace.IsAndonPreToolUseCommand(cmd) {
			t.Fatalf("expected IsAndonPreToolUseCommand(%q) == false", cmd)
		}
	}

	home := t.TempDir()
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "ok", "", nil
		}
		return "", "", errors.New("unexpected")
	})
	defer restore()

	// Windows andon.exe path inside hooks.json -> ok
	repoWinHook := makeHealthyRepo(t, false)
	winHooksJSON := `{
  "andon-workflow-gate": {
    "PreToolUse": [
      {
        "matcher": "run_command|edit_file|write_file",
        "hooks": [
          {
            "type": "command",
            "command": "\"C:\\Program Files\\Andon\\andon.exe\" hook pre-tool-use",
            "timeout": 10
          }
        ]
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(repoWinHook, ".agents", "hooks.json"), []byte(winHooksJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	repWin := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return `C:\Tools\` + file + `.exe`, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoWinHook, nil },
		Getenv:   func(string) string { return "" },
	})
	if c := findCheck(t, repWin, "hooks"); c.Status != workspace.CheckOK {
		t.Fatalf("expected hooks ok for Windows andon.exe path, got %+v", c)
	}

	// Corrupt hooks.json -> fail (blocking)
	if err := os.WriteFile(filepath.Join(repoWinHook, ".agents", "hooks.json"), []byte(`{invalid`), 0o644); err != nil {
		t.Fatal(err)
	}
	repBroken := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoWinHook, nil },
		Getenv:   func(string) string { return "" },
	})
	if c := findCheck(t, repBroken, "hooks"); c.Status != workspace.CheckFail {
		t.Fatalf("expected hooks fail for corrupt JSON, got %+v", c)
	}

	// Missing hooks.json -> warn (non-blocking)
	if err := os.Remove(filepath.Join(repoWinHook, ".agents", "hooks.json")); err != nil {
		t.Fatal(err)
	}
	repMissing := workspace.Diagnose(context.Background(), workspace.DoctorDeps{
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		HomeDir:  func() (string, error) { return home, nil },
		RepoRoot: func() (string, error) { return repoWinHook, nil },
		Getenv:   func(string) string { return "" },
	})
	if c := findCheck(t, repMissing, "hooks"); c.Status != workspace.CheckWarn || !strings.Contains(c.Hint, "andon init") {
		t.Fatalf("expected hooks warn with andon init hint when missing, got %+v", c)
	}
	if repMissing.HasFailures() {
		t.Fatalf("missing hooks.json should warn without blocking, got summary=%+v", repMissing.Summary)
	}
}

func TestDoctor_SkillsCRLFDriftAndLegacyGlobalWarningReadOnly(t *testing.T) {
	home := t.TempDir()
	repo := makeHealthyRepo(t, false)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "ok", "", nil
		}
		return "", "", errors.New("unexpected")
	})
	defer restore()

	baseDeps := func(envDir string) workspace.DoctorDeps {
		return workspace.DoctorDeps{
			LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
			HomeDir:  func() (string, error) { return home, nil },
			RepoRoot: func() (string, error) { return repo, nil },
			Getenv: func(k string) string {
				if k == "ANDON_SKILL_DIR" {
					return envDir
				}
				return ""
			},
		}
	}

	// 1. Windows CRLF line endings must NOT report drift
	designPath := filepath.Join(repo, ".agents", "skills", "andon-design", "SKILL.md")
	embeddedDesign, err := shared.ReadEmbeddedRoleSkill("design")
	if err != nil {
		t.Fatal(err)
	}
	crlfBytes := bytes.ReplaceAll(shared.NormalizeLF(embeddedDesign), []byte("\n"), []byte("\r\n"))
	if err := os.WriteFile(designPath, crlfBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	repCRLF := workspace.Diagnose(context.Background(), baseDeps(""))
	if c := findCheck(t, repCRLF, "skills"); c.Status != workspace.CheckOK {
		t.Fatalf("CRLF-equivalent project skill must not warn as drift, got %+v", c)
	}

	// 2. Modified project skill -> warn (non-blocking) with `andon skill install --force` hint
	if err := os.WriteFile(designPath, []byte("DRIFTED CONTENT"), 0o644); err != nil {
		t.Fatal(err)
	}
	repDrift := workspace.Diagnose(context.Background(), baseDeps(""))
	if repDrift.HasFailures() {
		t.Fatalf("skill drift must warn without failing: %+v", repDrift.Summary)
	}
	if c := findCheck(t, repDrift, "skills"); c.Status != workspace.CheckWarn || !strings.Contains(c.Message, "andon-design") || !strings.Contains(c.Hint, "andon skill install --force") {
		t.Fatalf("expected skills drift warn with install --force hint, got %+v", c)
	}

	// Restore clean skill, then plant legacy global ~/.agents/skills/andon and andon-manage
	if err := os.WriteFile(designPath, embeddedDesign, 0o644); err != nil {
		t.Fatal(err)
	}
	legacyRoot := filepath.Join(home, ".agents", "skills")
	legacyMonolith := filepath.Join(legacyRoot, "andon", "SKILL.md")
	legacySplit := filepath.Join(legacyRoot, "andon-manage", "SKILL.md")
	for _, p := range []string{legacyMonolith, legacySplit} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("LEGACY"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	repLegacy := workspace.Diagnose(context.Background(), baseDeps(""))
	if repLegacy.HasFailures() {
		t.Fatalf("legacy global skills must only warn, not fail: %+v", repLegacy.Summary)
	}
	if c := findCheck(t, repLegacy, "skills"); c.Status != workspace.CheckWarn || !strings.Contains(c.Message, "andon-manage") || !strings.Contains(c.Message, "legacy global") {
		t.Fatalf("expected legacy global skills warn, got %+v", c)
	}
	// Verify doctor is strictly read-only and did NOT delete legacy global skills
	for _, p := range []string{legacyMonolith, legacySplit} {
		if string(mustReadFile(t, p)) != "LEGACY" {
			t.Fatalf("doctor must be read-only and never delete %s", p)
		}
	}

	// 3. ANDON_SKILL_DIR incomplete -> warn; complete -> source=env
	envSkillsDir := t.TempDir()
	repEnvMissing := workspace.Diagnose(context.Background(), baseDeps(envSkillsDir))
	if c := findCheck(t, repEnvMissing, "skills"); c.Status != workspace.CheckWarn || !strings.Contains(c.Message, "ANDON_SKILL_DIR") {
		t.Fatalf("expected warn for incomplete ANDON_SKILL_DIR, got %+v", c)
	}
	for _, role := range shared.ManagedSkillRoles {
		p := filepath.Join(envSkillsDir, "andon-"+role, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# custom env "+role), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Remove legacy dir in test home so we verify pure env+project ok
	if err := os.RemoveAll(legacyRoot); err != nil {
		t.Fatal(err)
	}
	repEnvOK := workspace.Diagnose(context.Background(), baseDeps(envSkillsDir))
	if c := findCheck(t, repEnvOK, "skills"); c.Status != workspace.CheckOK || !strings.Contains(c.Message, "source=env") {
		t.Fatalf("expected skills ok with source=env, got %+v", c)
	}
}

func TestDoctor_CLIJSONAndExitBehavior(t *testing.T) {
	// Use a clean temporary repo with valid andon.yaml (no board) + broken hooks.json to verify fail exit + valid JSON output
	repo := makeHealthyRepo(t, false)
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("ANDON_SKILL_DIR", "")

	// Put fake git and gh stubs on PATH so DefaultDeps().LookPath finds them offline (cross-platform)
	binDir := t.TempDir()
	for _, tool := range []string{"git", "gh"} {
		name := tool
		content := "#!/bin/sh\nexit 0\n"
		if runtime.GOOS == "windows" {
			name = tool + ".cmd"
			content = "@echo off\r\nexit /b 0\r\n"
		}
		stub := filepath.Join(binDir, name)
		if err := os.WriteFile(stub, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch cmdStr {
		case "git rev-parse --show-toplevel":
			return repo, "", nil
		case "gh auth status":
			return "Logged in", "", nil
		default:
			return "", "", errors.New("unexpected: " + cmdStr)
		}
	})
	defer restore()

	// 1. Healthy JSON output -> nil error (exit 0)
	var outOK bytes.Buffer
	cmdOK := cli.NewDoctorCommand()
	cmdOK.SetOut(&outOK)
	cmdOK.SetArgs([]string{"--json"})
	if err := cmdOK.Execute(); err != nil {
		t.Fatalf("expected andon doctor --json to succeed, got: %v\nstdout=%s", err, outOK.String())
	}
	var parsedOK workspace.DoctorReport
	if err := json.Unmarshal(outOK.Bytes(), &parsedOK); err != nil {
		t.Fatalf("invalid JSON from andon doctor --json: %v\nraw=%s", err, outOK.String())
	}
	if parsedOK.HasFailures() || parsedOK.Summary.OK != 5 || parsedOK.Summary.Skip != 1 {
		t.Fatalf("unexpected JSON report: %+v", parsedOK)
	}

	// 2. Blocking failure (corrupt hooks.json) -> still outputs valid JSON report AND returns error (non-zero exit)
	if err := os.WriteFile(filepath.Join(repo, ".agents", "hooks.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	var outFail bytes.Buffer
	cmdFail := cli.NewDoctorCommand()
	cmdFail.SetOut(&outFail)
	cmdFail.SetArgs([]string{"--json"})
	err := cmdFail.Execute()
	if err == nil {
		t.Fatalf("expected andon doctor --json to return error on blocking failure, stdout=%s", outFail.String())
	}
	var parsedFail workspace.DoctorReport
	if decErr := json.Unmarshal(outFail.Bytes(), &parsedFail); decErr != nil {
		t.Fatalf("expected valid JSON output even on failure: %v\nraw=%s", decErr, outFail.String())
	}
	if !parsedFail.HasFailures() || parsedFail.Summary.Fail != 1 {
		t.Fatalf("expected 1 fail in JSON report, got %+v", parsedFail)
	}

	// 3. Human-readable text rendering for doctor (`FormatText`) and real `andon init` summary (`printOnboardSummary`).
	var textOut bytes.Buffer
	cmdText := cli.NewDoctorCommand()
	cmdText.SetOut(&textOut)
	_ = cmdText.Execute()
	if !strings.Contains(textOut.String(), "Andon Doctor Report") || !strings.Contains(textOut.String(), "[FAIL] hooks") {
		t.Fatalf("expected formatted doctor report text, got:\n%s", textOut.String())
	}

	if err := os.Remove(filepath.Join(repo, ".agents", "hooks.json")); err != nil {
		t.Fatal(err)
	}
	var initOut bytes.Buffer
	initCmd := cli.NewInitCommand()
	initCmd.SetOut(&initOut)
	initCmd.SetArgs([]string{"--target-branch", "main"})
	if err := initCmd.Execute(); err != nil {
		t.Fatalf("expected andon init to succeed, got: %v\nout=%s", err, initOut.String())
	}
	if !strings.Contains(initOut.String(), "Andon project onboarding complete:") || !strings.Contains(initOut.String(), ".agents/hooks.json") {
		t.Fatalf("expected formatted init summary text, got:\n%s", initOut.String())
	}
}

func TestInit_FailOpenHookCommandCrossPlatform(t *testing.T) {
	unixAbs := workspace.BuildPreToolUseHookCommand("darwin", "/Users/o'neil/my bin/andon")
	if !strings.Contains(unixAbs, `'/Users/o'\''neil/my bin/andon'`) || !strings.Contains(unixAbs, `{"decision":"allow"}`) {
		t.Fatalf("unexpected Unix abs hook command: %q", unixAbs)
	}
	unixFallback := workspace.BuildPreToolUseHookCommand("linux", "")
	if !strings.Contains(unixFallback, `$HOME/.local/bin`) || !strings.Contains(unixFallback, `{"decision":"allow"}`) {
		t.Fatalf("unexpected Unix fallback hook command: %q", unixFallback)
	}
	winAbs := workspace.BuildPreToolUseHookCommand("windows", `C:\Program Files\Andon\andon.exe`)
	if !strings.Contains(winAbs, `if exist "C:\Program Files\Andon\andon.exe"`) || !strings.Contains(winAbs, `echo {"decision":"allow"}`) {
		t.Fatalf("unexpected Windows abs hook command: %q", winAbs)
	}
	winUnsafe := workspace.BuildPreToolUseHookCommand("windows", `C:\bad&path\andon.exe`)
	if strings.Contains(winUnsafe, `C:\bad&path`) || !strings.Contains(winUnsafe, `where andon.exe`) {
		t.Fatalf("unsafe Windows path must fall back to PATH lookup, got: %q", winUnsafe)
	}

	if runtime.GOOS != "windows" {
		missingBin := filepath.Join(t.TempDir(), "nonexistent", "andon")
		shCmd := exec.Command("sh", "-c", workspace.BuildPreToolUseHookCommand(runtime.GOOS, missingBin))
		shCmd.Env = []string{"PATH=/nonexistent", "HOME=" + t.TempDir()}
		shCmd.Stdin = strings.NewReader("{}")
		out, err := shCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fail-open hook command must exit 0 when andon is absent, got err=%v out=%q", err, string(out))
		}
		if strings.TrimSpace(string(out)) != `{"decision":"allow"}` {
			t.Fatalf("expected fail-open allow JSON, got %q", string(out))
		}
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed reading %s: %v", path, err)
	}
	return b
}
