package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func TestSetup_MissingAndInvalidConfigAndOutsideGitRepo(t *testing.T) {
	// 1. Outside git repo fails cleanly
	restoreOutside := mockGitAndGH(t, "", "", "", "")
	defer restoreOutside()

	_, _, err := runRootCLI([]string{"setup"}, "")
	if err == nil || !strings.Contains(err.Error(), "Git repository") {
		t.Fatalf("expected git repo error outside repo, got: %v", err)
	}

	// 2. Inside git repo missing andon.yaml -> clear guidance to run `andon init`
	repoMissing := t.TempDir()
	restoreMissing := mockGitAndGH(t, repoMissing, "refs/remotes/origin/main", "main", "")
	defer restoreMissing()

	_, _, err = runRootCLI([]string{"setup"}, "")
	if err == nil || !strings.Contains(err.Error(), "andon init") {
		t.Fatalf("expected error guiding user to run `andon init`, got: %v", err)
	}

	// 3. Invalid andon.yaml -> strict parse error, zero modifications
	repoBad := t.TempDir()
	badCfgPath := filepath.Join(repoBad, "andon.yaml")
	badContent := "branches:\n  dev: dev\n  prod: main\nunknownField: true\n"
	if err := os.WriteFile(badCfgPath, []byte(badContent), 0o644); err != nil {
		t.Fatal(err)
	}
	restoreBad := mockGitAndGH(t, repoBad, "refs/remotes/origin/main", "main", "")
	defer restoreBad()

	if _, err := workspace.Setup(context.Background(), workspace.SetupOptions{RepoRoot: repoBad}); err == nil {
		t.Fatal("expected error for invalid andon.yaml")
	}
	if string(mustReadFile(t, badCfgPath)) != badContent {
		t.Fatal("invalid andon.yaml must remain untouched on error")
	}
}

func TestSetup_RootRegistrationDryRunJSONAndFlags(t *testing.T) {
	root := cli.NewRootCommand()
	sub, _, err := root.Find([]string{"setup"})
	if err != nil || sub == nil {
		t.Fatalf("expected `setup` command registered on root: %v", err)
	}
	if sub.GroupID != "setup" {
		t.Fatalf("expected `setup` GroupID=setup (Onboarding & Maintenance), got %q", sub.GroupID)
	}

	repo := makeHealthyRepo(t)
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	cfgPath := filepath.Join(repo, "andon.yaml")
	beforeYAML := string(mustReadFile(t, cfgPath))

	// Invalid flag values fail fast
	_, _, err = runRootCLI([]string{"setup", "--rework-limit", "0"}, "")
	if err == nil || !strings.Contains(err.Error(), "[andon-setup] --rework-limit must be >= 1") {
		t.Fatalf("expected --rework-limit validation error, got: %v", err)
	}
	_, _, err = runRootCLI([]string{"setup", "--claim-timeout", "30m"}, "")
	if err == nil || !strings.Contains(err.Error(), "unknown flag: --claim-timeout") {
		t.Fatalf("expected removed --claim-timeout flag to be rejected, got: %v", err)
	}
	_, _, err = runRootCLI([]string{"setup", "--implement-count", "-1"}, "")
	if err == nil || !strings.Contains(err.Error(), "[andon-setup] --implement-count must be >= 0") {
		t.Fatalf("expected --implement-count validation error, got: %v", err)
	}
	_, _, err = runRootCLI([]string{"setup", "--parallel", "2"}, "")
	if err == nil || !strings.Contains(err.Error(), "unknown flag: --parallel") {
		t.Fatalf("expected removed --parallel flag to be rejected, got: %v", err)
	}
	_, _, err = runRootCLI([]string{"setup", "--ignore", "bogus"}, "")
	if err == nil || !strings.Contains(err.Error(), "[andon-setup]") {
		t.Fatalf("expected --ignore validation error, got: %v", err)
	}

	// --dry-run previews updates as JSON with zero disk writes
	outDry, _, err := runRootCLI([]string{"setup", "--dry-run", "--target-branch", "staging", "--prod-branch", "release", "--rework-limit", "5", "--implement-count", "2", "--verify-count", "0", "--ignore", "exclude"}, "")
	if err != nil {
		t.Fatalf("andon setup --dry-run failed: %v", err)
	}
	var dryPlan workspace.SetupResult
	if err := json.Unmarshal([]byte(outDry), &dryPlan); err != nil {
		t.Fatalf("failed decoding setup --dry-run JSON: %v\nraw=%s", err, outDry)
	}
	if !dryPlan.DryRun || dryPlan.TargetBranch != "staging" || dryPlan.ProdBranch != "release" || dryPlan.IgnoreMode != workspace.IgnoreModeExclude {
		t.Fatalf("unexpected dry-run plan: %+v", dryPlan)
	}
	if dryPlan.Config.Status != workspace.StatusUpdated {
		t.Fatalf("expected config StatusUpdated in dry-run plan, got %+v", dryPlan.Config)
	}
	if string(mustReadFile(t, cfgPath)) != beforeYAML {
		t.Fatal("andon setup --dry-run must not modify andon.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".git", "info", "exclude")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("andon setup --dry-run must not create .git/info/exclude, got err=%v", statErr)
	}

	// Non-dry-run --json executes reconfiguration
	outJSON, _, err := runRootCLI([]string{"setup", "--json", "--target-branch", "staging", "--prod-branch", "release", "--rework-limit", "5", "--implement-count", "2", "--verify-count", "0"}, "")
	if err != nil {
		t.Fatalf("andon setup --json failed: %v", err)
	}
	var res workspace.SetupResult
	if err := json.Unmarshal([]byte(outJSON), &res); err != nil {
		t.Fatalf("failed decoding setup --json: %v\nraw=%s", err, outJSON)
	}
	if res.DryRun || res.Config.Status != workspace.StatusUpdated {
		t.Fatalf("unexpected setup --json result: %+v", res)
	}
	loaded, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatalf("LoadConfigFromFile after setup failed: %v", err)
	}
	if loaded.Branches.Dev != "staging" || loaded.Branches.Prod != "release" || loaded.ReworkLimit != 5 ||
		loaded.EffectiveLoopCount("design") != 1 || loaded.EffectiveLoopCount("implement") != 2 || loaded.EffectiveLoopCount("verify") != 0 {
		t.Fatalf("unexpected updated config: %+v", loaded)
	}
}

func TestSetup_PreservesUneditedFieldsAndLeavesHooksSkillsUntouched(t *testing.T) {
	repo := makeHealthyRepo(t)
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	// Customize .agents/hooks.json and .agents/skills/andon-* to verify byte-for-byte preservation.
	hooksPath := filepath.Join(repo, ".agents", "hooks.json")
	customHooks := append(mustReadFile(t, hooksPath), []byte("\n")...)
	if err := os.WriteFile(hooksPath, customHooks, 0o644); err != nil {
		t.Fatal(err)
	}
	designSkillPath := filepath.Join(repo, ".agents", "skills", "andon-design", "SKILL.md")
	customSkill := []byte("CUSTOM DESIGN SKILL CONTENT\r\nDO NOT TOUCH\r\n")
	if err := os.WriteFile(designSkillPath, customSkill, 0o644); err != nil {
		t.Fatal(err)
	}
	implSkillBefore := mustReadFile(t, filepath.Join(repo, ".agents", "skills", "andon-implement", "SKILL.md"))
	verifySkillBefore := mustReadFile(t, filepath.Join(repo, ".agents", "skills", "andon-verify", "SKILL.md"))

	richYAML := `minVersion: 0.7.0

branches:
  dev: dev
  prod: main

reworkLimit: 5

loops:
  default:
    agent: agy
    model: gemini-4-neon-high
    effort: high
    timeout: 9m
    interval: 45s
  design:
    agent: agy
    model: gemini-4-neon-high
    effort: high
    timeout: 12m
  implement:
    agent: agy
    model: gemini-4-neon-high
    effort: high
    timeout: 30m
    interval: 20s
  verify:
    agent: agy
    model: gemini-4-neon-high
    effort: high
    timeout: 15m

issue:
  exemptLabels: []
  contract:
    scope:
      - source/
    acceptance:
      - tests pass

pr:
  exemptLabels:
    - exempt:trivial
    - hotfix
  contract:
    issue: "#1"
    evidence:
      - make test

worktree:
  cloneDirs:
    - backend/node_modules
    - web/node_modules
`
	cfgPath := filepath.Join(repo, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(richYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	updatedLoops := shared.LoopsConfig{
		Default: shared.LoopRoleConfig{
			Agent:  "codex",
			Model:  "gpt-6.1-sol",
			Effort: "medium",
		},
		Implement: shared.LoopRoleConfig{
			Agent:  "agy",
			Model:  "gemini-pro-orchestrator-neon",
			Effort: "xhigh",
		},
		// Design and Verify intentionally empty -> resolved from Default in rendered YAML!
	}

	implCount := 2
	res, err := workspace.Setup(context.Background(), workspace.SetupOptions{
		RepoRoot:       repo,
		TargetBranch:   "develop",
		ProdBranch:     "production",
		ReworkLimit:    4,
		ImplementCount: &implCount,
		Loops:          &updatedLoops,
	})
	if err != nil {
		t.Fatalf("Setup failed: %v", err)
	}
	if res.Config.Status != workspace.StatusUpdated {
		t.Fatalf("expected config StatusUpdated, got %+v", res.Config)
	}

	// Hooks and skills MUST be byte-for-byte untouched
	if !bytes.Equal(mustReadFile(t, hooksPath), customHooks) {
		t.Fatal(".agents/hooks.json was modified by andon setup")
	}
	if !bytes.Equal(mustReadFile(t, designSkillPath), customSkill) {
		t.Fatal(".agents/skills/andon-design/SKILL.md was modified by andon setup")
	}
	if !bytes.Equal(mustReadFile(t, filepath.Join(repo, ".agents", "skills", "andon-implement", "SKILL.md")), implSkillBefore) {
		t.Fatal(".agents/skills/andon-implement/SKILL.md was modified by andon setup")
	}
	if !bytes.Equal(mustReadFile(t, filepath.Join(repo, ".agents", "skills", "andon-verify", "SKILL.md")), verifySkillBefore) {
		t.Fatal(".agents/skills/andon-verify/SKILL.md was modified by andon setup")
	}

	renderedRaw := string(mustReadFile(t, cfgPath))
	if strings.Contains(renderedRaw, `""`) {
		t.Fatalf("rendered andon.yaml must not contain empty placeholder strings:\n%s", renderedRaw)
	}

	cfg, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatalf("reloaded andon.yaml failed strict validation: %v\n%s", err, renderedRaw)
	}
	if cfg.MinVersion != "0.7.0" {
		t.Fatalf("lost minVersion: %q", cfg.MinVersion)
	}
	if cfg.Branches.Dev != "develop" || cfg.Branches.Prod != "production" {
		t.Fatalf("unexpected branches: %+v", cfg.Branches)
	}
	if cfg.ReworkLimit != 4 || cfg.EffectiveLoopCount("implement") != 2 {
		t.Fatalf("unexpected reworkLimit/implement count: reworkLimit=%d implementCount=%d", cfg.ReworkLimit, cfg.EffectiveLoopCount("implement"))
	}
	if cfg.Loops.Default != (shared.LoopRoleConfig{Agent: "codex", Model: "gpt-6.1-sol", Effort: "medium", Timeout: "9m", Interval: "45s"}) {
		t.Fatalf("unexpected default loop: %+v", cfg.Loops.Default)
	}
	if cfg.Loops.Design != (shared.LoopRoleConfig{Agent: "codex", Model: "gpt-6.1-sol", Effort: "medium", Timeout: "12m"}) {
		t.Fatalf("expected design resolved from default with timeout preserved, got %+v", cfg.Loops.Design)
	}
	if cfg.Loops.Implement.Agent != "agy" || cfg.Loops.Implement.Model != "gemini-pro-orchestrator-neon" || cfg.Loops.Implement.Effort != "xhigh" ||
		cfg.Loops.Implement.Timeout != "30m" || cfg.Loops.Implement.Interval != "20s" || cfg.Loops.Implement.Count == nil || *cfg.Loops.Implement.Count != 2 {
		t.Fatalf("unexpected implement loop: %+v", cfg.Loops.Implement)
	}
	if cfg.Loops.Verify != (shared.LoopRoleConfig{Agent: "codex", Model: "gpt-6.1-sol", Effort: "medium", Timeout: "15m"}) {
		t.Fatalf("expected verify resolved from default with timeout preserved, got %+v", cfg.Loops.Verify)
	}
	if !strings.Contains(renderedRaw, "exemptLabels: []") || len(cfg.Issue.ExemptLabels) != 0 {
		t.Fatalf("expected empty explicit issue.exemptLabels preserved, got %#v\n%s", cfg.Issue.ExemptLabels, renderedRaw)
	}
	if !reflect.DeepEqual(cfg.Issue.RequiredKeys, []string{"scope", "acceptance"}) {
		t.Fatalf("lost issue.contract keys: %+v", cfg.Issue.RequiredKeys)
	}
	if !reflect.DeepEqual(cfg.PR.ExemptLabels, []string{"exempt:trivial", "hotfix"}) {
		t.Fatalf("lost pr.exemptLabels: %+v", cfg.PR.ExemptLabels)
	}
	if !reflect.DeepEqual(cfg.PR.RequiredKeys, []string{"issue", "evidence"}) {
		t.Fatalf("lost pr.contract keys: %+v", cfg.PR.RequiredKeys)
	}
	if !reflect.DeepEqual(cfg.Worktree.CloneDirs, []string{"backend/node_modules", "web/node_modules"}) {
		t.Fatalf("lost worktree.cloneDirs: %+v", cfg.Worktree.CloneDirs)
	}
}

func TestSetup_IgnoreDetectionRefreshAndMigration(t *testing.T) {
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	if _, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{
		RepoRoot: repo,
		Ignore:   workspace.IgnoreModeGitignore,
		NoSkills: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Plant stale block + user entry in .gitignore
	gitignorePath := filepath.Join(repo, ".gitignore")
	stale := "dist/\n\n# >>> andon >>>\nandon.yaml\n# <<< andon <<<\n"
	if err := os.WriteFile(gitignorePath, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Setup without --ignore auto-detects .gitignore and refreshes the block while keeping dist/
	resRefresh, err := workspace.Setup(context.Background(), workspace.SetupOptions{RepoRoot: repo})
	if err != nil {
		t.Fatalf("Setup refresh failed: %v", err)
	}
	if resRefresh.IgnoreMode != workspace.IgnoreModeGitignore || resRefresh.Ignore == nil || resRefresh.Ignore.Status != workspace.StatusUpdated {
		t.Fatalf("expected .gitignore detected and updated, got mode=%q ignore=%+v", resRefresh.IgnoreMode, resRefresh.Ignore)
	}
	giContent := string(mustReadFile(t, gitignorePath))
	if !strings.Contains(giContent, "dist/") || !strings.Contains(giContent, ".agents/skills/andon-verify/") {
		t.Fatalf("expected refreshed block with preserved dist/, got:\n%s", giContent)
	}

	// 2. Migrate gitignore -> exclude
	resToExclude, err := workspace.Setup(context.Background(), workspace.SetupOptions{
		RepoRoot: repo,
		Ignore:   workspace.IgnoreModeExclude,
	})
	if err != nil {
		t.Fatalf("Setup migrate to exclude failed: %v", err)
	}
	if resToExclude.IgnoreMode != workspace.IgnoreModeExclude || resToExclude.Ignore == nil || resToExclude.Ignore.Status != workspace.StatusCreated {
		t.Fatalf("expected .git/info/exclude created, got %+v", resToExclude)
	}
	if len(resToExclude.RemovedIgnore) != 1 || resToExclude.RemovedIgnore[0].Status != workspace.StatusUpdated {
		t.Fatalf("expected .gitignore block cleanup reported, got %+v", resToExclude.RemovedIgnore)
	}
	giAfterMigrate := string(mustReadFile(t, gitignorePath))
	if strings.Contains(giAfterMigrate, "# >>> andon >>>") || !strings.Contains(giAfterMigrate, "dist/") {
		t.Fatalf("expected only managed block removed from .gitignore, got:\n%s", giAfterMigrate)
	}
	excludePath := filepath.Join(repo, ".git", "info", "exclude")
	if !strings.Contains(string(mustReadFile(t, excludePath)), "# >>> andon >>>") {
		t.Fatal("expected managed block written to .git/info/exclude")
	}

	// 3. Auto-detect exclude when --ignore is omitted
	if detected := workspace.DetectIgnoreMode(context.Background(), repo); detected != workspace.IgnoreModeExclude {
		t.Fatalf("expected DetectIgnoreMode=exclude, got %q", detected)
	}

	// 4. Migrate exclude -> none
	resToNone, err := workspace.Setup(context.Background(), workspace.SetupOptions{
		RepoRoot: repo,
		Ignore:   workspace.IgnoreModeNone,
	})
	if err != nil {
		t.Fatalf("Setup migrate to none failed: %v", err)
	}
	if resToNone.IgnoreMode != workspace.IgnoreModeNone || len(resToNone.RemovedIgnore) != 1 {
		t.Fatalf("expected exclude cleanup on migrate to none, got %+v", resToNone)
	}
	if strings.Contains(string(mustReadFile(t, excludePath)), "# >>> andon >>>") {
		t.Fatal("expected managed block removed from .git/info/exclude")
	}
	if detected := workspace.DetectIgnoreMode(context.Background(), repo); detected != workspace.IgnoreModeNone {
		t.Fatalf("expected DetectIgnoreMode=none, got %q", detected)
	}
}

func TestSetup_CoupledPRTargetAndStrictLegacyAutoRejection(t *testing.T) {
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	// Legacy auto: config is strictly rejected under KnownFields(true)
	legacyPath := filepath.Join(repo, "legacy-auto.yaml")
	legacyYAML := "branches:\n  dev: dev\n  prod: main\nauto:\n  parallel: 2\n"
	if err := os.WriteFile(legacyPath, []byte(legacyYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := shared.LoadConfigFromFile(repo, legacyPath); err == nil || !strings.Contains(err.Error(), "field auto not found") {
		t.Fatalf("expected legacy auto: config to fail strict YAML validation, got: %v", err)
	}

	// Coupled pr.targetBranch updates cleanly when --target-branch changes
	coupledYAML := `loops:
  default:
    agent: agy
    model: ""
    effort: ""
  verify:
    agent: codex
    model: o4-mini
    effort: high
    timeout: 12m
pr:
  targetBranch: dev
`
	cfgPath := filepath.Join(repo, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(coupledYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := workspace.Setup(context.Background(), workspace.SetupOptions{
		RepoRoot:     repo,
		TargetBranch: "develop",
	}); err != nil {
		t.Fatalf("Setup on coupled pr.targetBranch config failed: %v", err)
	}

	cfg, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatalf("updated config failed LoadConfigFromFile: %v", err)
	}
	if cfg.Branches.Dev != "develop" || cfg.PR.TargetBranch != "develop" {
		t.Fatalf("expected coupled branches.dev and pr.targetBranch updated to develop, got dev=%q pr=%q", cfg.Branches.Dev, cfg.PR.TargetBranch)
	}
	if cfg.Loops.Verify != (shared.LoopRoleConfig{Agent: "codex", Model: "o4-mini", Effort: "high", Timeout: "12m"}) {
		t.Fatalf("expected verify loop preserved with timeout, got %+v", cfg.Loops.Verify)
	}
}

func TestSetup_InteractiveWizardRoundTrip(t *testing.T) {
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	initialYAML := `minVersion: 0.7.0

branches:
  dev: dev
  prod: main

reworkLimit: 3

loops:
  default:
    agent: agy
    model: gemini-4-neon-high
    effort: high
    interval: 25s
  design:
    agent: agy
    model: gemini-4-neon-high
    effort: high
  implement:
    agent: agy
    model: gemini-4-neon-high
    effort: high
  verify:
    agent: agy
    model: gemini-4-neon-high
    effort: high

worktree:
  cloneDirs:
    - web/node_modules
`
	cfgPath := filepath.Join(repo, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(initialYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	m := cli.NewInitWizardModel(cli.InitWizardInput{
		RepoRoot: repo,
		Branches: workspace.BranchDetection{Branches: []string{"main", "dev"}, DefaultProd: "main", DefaultDev: "dev"},
		Agents: []workspace.AgentInfo{
			{Name: "agy", Installed: true},
			{Name: "codex", Installed: true},
		},
		Models: map[string][]workspace.ModelOption{
			"agy":   {{ID: "gemini-4-neon-high", DisplayName: "Gemini 4 Neon (High)", InferredEffort: "high"}},
			"codex": {{ID: "gpt-6.1-sol", DisplayName: "GPT-6.1-Sol", DefaultEffort: "low", SupportedEfforts: []string{"low", "medium", "high"}}},
		},
		Ignore:        workspace.DetectIgnoreMode(context.Background(), repo),
		InitialConfig: loaded,
		Mode:          "setup",
	})

	// Enter English hub -> change reworkLimit (3 -> 5) -> change implement count (1 -> 2) -> change implement loop to codex/gpt-6.1-sol/low -> confirm
	m = sendWizardKeys(m,
		"down", "enter", // English -> Hub (cursor on hubConfirm=9)
		"up", "up", "up", "up", "up", "up", "up", "enter", "down", "enter", // hubReworkLimit=2 -> pick 5
		"down", "enter", "down", "right", "esc", // hubTeamCounts=3 -> implement count=2 -> Hub
		"down", "down", "down", "down", "enter", // hubImplement=7 -> openModelPicker
		"tab", "down", "enter", "enter", // switch to codex -> pick gpt-6.1-sol -> default effort low -> Hub
		"down", "down", "enter", // hubConfirm=9 -> confirm
	)
	wizRes := m.Result()
	if !wizRes.Confirmed || wizRes.Cancelled {
		t.Fatalf("expected confirmed wizard result, got %+v", wizRes)
	}

	loopsCopy := wizRes.Loops
	if _, err := workspace.Setup(context.Background(), workspace.SetupOptions{
		RepoRoot:     repo,
		TargetBranch: wizRes.DevBranch,
		ProdBranch:   wizRes.ProdBranch,
		ReworkLimit:  wizRes.ReworkLimit,
		Loops:        &loopsCopy,
		Ignore:       wizRes.Ignore,
	}); err != nil {
		t.Fatalf("Setup with wizard result failed: %v", err)
	}

	reloaded, err := shared.LoadConfigFromFile(repo, cfgPath)
	if err != nil {
		t.Fatalf("reloaded andon.yaml failed validation: %v", err)
	}
	if reloaded.MinVersion != "0.7.0" || reloaded.ReworkLimit != 5 || reloaded.Loops.Default.Interval != "25s" {
		t.Fatalf("unexpected reloaded config metadata: %+v", reloaded)
	}
	if !reflect.DeepEqual(reloaded.Worktree.CloneDirs, []string{"web/node_modules"}) {
		t.Fatalf("lost worktree.cloneDirs: %+v", reloaded.Worktree.CloneDirs)
	}
	if reloaded.Loops.Implement.Agent != "codex" || reloaded.Loops.Implement.Model != "gpt-6.1-sol" || reloaded.Loops.Implement.Effort != "low" ||
		reloaded.Loops.Implement.Count == nil || *reloaded.Loops.Implement.Count != 2 {
		t.Fatalf("expected updated implement loop with count=2, got %+v", reloaded.Loops.Implement)
	}
}
