package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func sendWizardKeys(m cli.InitWizardModel, keys ...string) cli.InitWizardModel {
	cur := m
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "up":
			msg = tea.KeyMsg{Type: tea.KeyUp}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "left":
			msg = tea.KeyMsg{Type: tea.KeyLeft}
		case "right":
			msg = tea.KeyMsg{Type: tea.KeyRight}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "backspace":
			msg = tea.KeyMsg{Type: tea.KeyBackspace}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		next, _ := cur.Update(msg)
		cur = next.(cli.InitWizardModel)
	}
	return cur
}

func TestInitDetect_BranchesAgentsAndModels(t *testing.T) {
	// 1. Branch detection: multi-branch repo with origin/HEAD=main and origin/dev
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmd := name + " " + strings.Join(args, " ")
		switch cmd {
		case "git symbolic-ref refs/remotes/origin/HEAD":
			return "refs/remotes/origin/main", "", nil
		case "git branch --show-current":
			return "feat/init-wizard", "", nil
		case "git for-each-ref --format=%(refname) refs/heads refs/remotes/origin":
			return strings.Join([]string{
				"refs/heads/main",
				"refs/heads/feat/init-wizard",
				"refs/remotes/origin/HEAD",
				"refs/remotes/origin/main",
				"refs/remotes/origin/dev",
				"refs/remotes/origin/release-v1",
			}, "\n"), "", nil
		default:
			return "", "", errors.New("unexpected: " + cmd)
		}
	})
	det := workspace.DetectBranches(context.Background(), "/tmp/repo", "")
	restore()

	if det.DefaultProd != "main" || det.DefaultDev != "dev" {
		t.Fatalf("expected prod=main dev=dev, got %+v", det)
	}
	if len(det.Branches) < 4 || det.Branches[0] != "main" || det.Branches[1] != "dev" {
		t.Fatalf("unexpected branch ordering: %+v", det.Branches)
	}

	// Single-branch repo (only master) -> both prod and dev default to master
	restoreSingle := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmd := name + " " + strings.Join(args, " ")
		switch cmd {
		case "git symbolic-ref refs/remotes/origin/HEAD":
			return "", "", errors.New("no origin")
		case "git branch --show-current":
			return "master", "", nil
		case "git for-each-ref --format=%(refname) refs/heads refs/remotes/origin":
			return "refs/heads/master\n", "", nil
		default:
			return "", "", errors.New("unexpected")
		}
	})
	detSingle := workspace.DetectBranches(context.Background(), "/tmp/repo", "")
	restoreSingle()
	if detSingle.DefaultProd != "master" || detSingle.DefaultDev != "master" {
		t.Fatalf("expected single-branch master/master, got %+v", detSingle)
	}

	// 2. Agent detection only checks agy and codex
	agents := workspace.DetectAgents(workspace.InitDetectDeps{
		LookPath: func(file string) (string, error) {
			if file == "codex" {
				return "/usr/local/bin/codex", nil
			}
			return "", errors.New("not found")
		},
	})
	if len(agents) != 2 || agents[0].Name != "agy" || agents[0].Installed || agents[1].Name != "codex" || !agents[1].Installed {
		t.Fatalf("unexpected detected agents: %+v", agents)
	}

	// 3. agy models parsing + suffix effort inference (-xhigh must not match -high)
	agyRaw := "Fetching available models...\n" +
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)\n" +
		"gemini-4-neon-high\tGemini 4 Neon (High)\n" +
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)\n" +
		"gemini-4-neon-high\tDuplicate Ignored\n"
	agyModels := workspace.ParseAgyModelsOutput(agyRaw)
	if len(agyModels) != 3 {
		t.Fatalf("expected 3 agy models, got %+v", agyModels)
	}
	if agyModels[0].ID != "gemini-4-neon-xhigh" || agyModels[0].InferredEffort != "xhigh" {
		t.Fatalf("expected xhigh inference, got %+v", agyModels[0])
	}
	if agyModels[1].ID != "gemini-4-neon-high" || agyModels[1].InferredEffort != "high" {
		t.Fatalf("expected high inference, got %+v", agyModels[1])
	}
	if agyModels[2].ID != "gemini-pro-orchestrator-neon" || agyModels[2].InferredEffort != "" {
		t.Fatalf("expected empty inference for non-suffixed model, got %+v", agyModels[2])
	}

	// 4. codex 3-tier fallback: live returns only hide models -> falls back to $CODEX_HOME/models_cache.json
	codexHome := t.TempDir()
	cacheJSON := `{"models":[
		{"slug":"hidden-model","display_name":"Hidden","visibility":"hide","priority":1},
		{"slug":"gpt-6-astra","display_name":"GPT-6-Astra","visibility":"list","priority":2,"default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]},
		{"slug":"gpt-6.1-sol","display_name":"GPT-6.1-Sol","visibility":"list","priority":1,"default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"},{"effort":"ultra"}]}
	]}`
	if err := os.WriteFile(filepath.Join(codexHome, "models_cache.json"), []byte(cacheJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	codexModels := workspace.DetectAgentModels(context.Background(), "codex", workspace.InitDetectDeps{
		Getenv: func(k string) string {
			if k == "CODEX_HOME" {
				return codexHome
			}
			return ""
		},
		RunTool: func(_ context.Context, name string, args ...string) (string, error) {
			if name == "codex" && len(args) == 2 && args[0] == "debug" && args[1] == "models" {
				return `{"models":[{"slug":"only-hidden","visibility":"hide","priority":1}]}`, nil
			}
			return "", errors.New("should not reach bundled")
		},
	})
	if len(codexModels) != 2 || codexModels[0].ID != "gpt-6.1-sol" || codexModels[1].ID != "gpt-6-astra" {
		t.Fatalf("expected priority-sorted list models from cache, got %+v", codexModels)
	}
	if codexModels[0].DefaultEffort != "low" || !reflect.DeepEqual(codexModels[0].SupportedEfforts, []string{"low", "high", "ultra"}) {
		t.Fatalf("unexpected codex effort metadata: %+v", codexModels[0])
	}

	// Fallback tier 3: bundled catalog when cache missing
	bundledModels := workspace.DetectAgentModels(context.Background(), "codex", workspace.InitDetectDeps{
		Getenv:  func(string) string { return filepath.Join(t.TempDir(), "no-cache") },
		HomeDir: func() (string, error) { return t.TempDir(), nil },
		RunTool: func(_ context.Context, name string, args ...string) (string, error) {
			if name == "codex" && len(args) == 3 && args[2] == "--bundled" {
				return `{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","priority":1,"default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"medium"},{"effort":"high"}]}]}`, nil
			}
			return "", errors.New("offline")
		},
	})
	if len(bundledModels) != 1 || bundledModels[0].ID != "gpt-6.2-sol" {
		t.Fatalf("expected bundled fallback model, got %+v", bundledModels)
	}
}

func TestInitWizard_BilingualHubTabSwitchAndYAMLValidation(t *testing.T) {
	input := cli.InitWizardInput{
		RepoRoot: "/tmp/repo",
		Branches: workspace.BranchDetection{
			Branches:    []string{"main", "dev"},
			DefaultProd: "main",
			DefaultDev:  "dev",
		},
		Agents: []workspace.AgentInfo{
			{Name: "agy", Path: "/usr/local/bin/agy", Installed: true},
			{Name: "codex", Path: "/usr/local/bin/codex", Installed: true},
		},
		Models: map[string][]workspace.ModelOption{
			"agy": {
				{ID: "gemini-4-neon-high", DisplayName: "Gemini 4 Neon (High)", InferredEffort: "high", DefaultEffort: "high", SupportedEfforts: workspace.DefaultEffortLevels},
				{ID: "gemini-pro-orchestrator-neon", DisplayName: "Orchestrator (Neon)", SupportedEfforts: workspace.DefaultEffortLevels},
			},
			"codex": {
				{ID: "gpt-6.1-sol", DisplayName: "GPT-6.1-Sol", DefaultEffort: "low", SupportedEfforts: []string{"low", "medium", "high", "ultra"}},
			},
		},
	}

	// 1. Language step first -> pick Chinese -> enters Hub directly
	// Also verify default model/effort was auto-selected from discovered agy models.
	m := cli.NewInitWizardModel(input)
	if m.StepName() != "language" {
		t.Fatalf("expected initial step=language, got %q", m.StepName())
	}
	if m.Result().Loops.Default != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-4-neon-high", Effort: "high"}) {
		t.Fatalf("expected auto-selected concrete default role, got %+v", m.Result().Loops.Default)
	}
	m = sendWizardKeys(m, "enter") // Chinese -> Hub (cursor starts at hubConfirm = 9)
	if m.StepName() != "hub" || !strings.Contains(m.View(), "项目配置") {
		t.Fatalf("expected Chinese hub view, step=%q view=%q", m.StepName(), m.View())
	}
	if strings.Contains(m.View(), "5 个") || strings.Contains(m.View(), "parallel") {
		t.Fatalf("hub view must not mention legacy 5 skills or parallel:\n%s", m.View())
	}

	// Switch to English via Backspace -> down -> enter
	m = sendWizardKeys(m, "backspace", "down", "enter")
	if m.StepName() != "hub" || !strings.Contains(m.View(), "Project Setup") || !strings.Contains(m.View(), "3 role skills") {
		t.Fatalf("expected English hub view after switching language, step=%q view=%q", m.StepName(), m.View())
	}

	// 2. Edit reworkLimit (hubConfirm=9 -> up 7 to hubReworkLimit=2) -> pick 5 (down from 3) -> back to hub
	m = sendWizardKeys(m, "up", "up", "up", "up", "up", "up", "up", "enter", "down", "enter")
	if m.StepName() != "hub" || m.Result().ReworkLimit != 5 {
		t.Fatalf("expected hub with reworkLimit=5, step=%q res=%+v", m.StepName(), m.Result())
	}

	// 2b. Edit team counts (down 1 to hubTeamCounts=3) -> implement count=2 (down, right), verify count=0 (down, left) -> back to hub
	m = sendWizardKeys(m, "down", "enter", "down", "right", "down", "left", "esc")
	if m.StepName() != "hub" || m.Result().Loops.Implement.Count == nil || *m.Result().Loops.Implement.Count != 2 || m.Result().Loops.Verify.Count == nil || *m.Result().Loops.Verify.Count != 0 {
		t.Fatalf("expected hub with implement.count=2 verify.count=0, step=%q res=%+v", m.StepName(), m.Result())
	}

	// 2c. Edit ignore mode (down 1 to hubIgnore=4) -> pick exclude (down 1 from gitignore) -> back to hub
	m = sendWizardKeys(m, "down", "enter", "down", "enter")
	if m.StepName() != "hub" || m.Result().Ignore != workspace.IgnoreModeExclude {
		t.Fatalf("expected hub with ignore=exclude, step=%q ignore=%q", m.StepName(), m.Result().Ignore)
	}

	// 3. Edit default model (down 1 to hubDefault=5) -> cursor starts on pre-selected gemini-4-neon-high; press enter -> auto-fills high and returns straight to Hub (skips effort!)
	m = sendWizardKeys(m, "down", "enter", "enter")
	if m.StepName() != "hub" {
		t.Fatalf("suffixed agy model must skip effort and return directly to hub, got %q", m.StepName())
	}
	if m.Result().Loops.Default != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-4-neon-high", Effort: "high"}) {
		t.Fatalf("unexpected default role: %+v", m.Result().Loops.Default)
	}

	// 3b. Edit design (down 1 to hubDesign=6): pick gemini-4-neon-high (down 1 from Inherit) -> auto-fills high and returns to Hub
	m = sendWizardKeys(m, "down", "enter", "down", "enter")
	if m.StepName() != "hub" {
		t.Fatalf("suffixed agy model for design must skip effort and return to hub, got %q", m.StepName())
	}
	if m.Result().Loops.Design != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-4-neon-high", Effort: "high"}) {
		t.Fatalf("unexpected design loop: %+v", m.Result().Loops.Design)
	}

	// 4. Edit implement (down 1 to hubImplement=7): Tab switches to codex -> pick gpt-6.1-sol -> enter on default effort "low" -> back to Hub
	m = sendWizardKeys(m, "down", "enter", "tab")
	if m.ActiveAgentTab() != "codex" {
		t.Fatalf("expected Tab to switch to codex tab, got %q", m.ActiveAgentTab())
	}
	m = sendWizardKeys(m, "down", "enter") // pick gpt-6.1-sol -> opens pick_effort
	if m.StepName() != "pick_effort:implement" {
		t.Fatalf("codex model should open effort picker, got %q", m.StepName())
	}
	m = sendWizardKeys(m, "enter") // cursor defaulted to model default "low" -> back to hub
	if m.StepName() != "hub" {
		t.Fatalf("expected return to hub after picking effort, got %q", m.StepName())
	}

	// 5. Move directly to verify (down 1 to hubVerify=8): pick non-suffixed agy model -> pick xhigh -> back to Hub
	m = sendWizardKeys(m, "down", "enter", "down", "down", "enter")
	if m.StepName() != "pick_effort:verify" {
		t.Fatalf("non-suffixed agy model should open effort picker, got %q", m.StepName())
	}
	m = sendWizardKeys(m, "down", "down", "down", "down", "enter") // Default, low, medium, high, xhigh -> back to hub

	// 6. Confirm from Hub (down 1 to hubConfirm=9 -> enter)
	m = sendWizardKeys(m, "down", "enter")
	res := m.Result()
	if !res.Confirmed || res.Cancelled {
		t.Fatalf("expected confirmed wizard result, got %+v", res)
	}
	if res.Loops.Design != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-4-neon-high", Effort: "high"}) {
		t.Fatalf("unexpected design loop: %+v", res.Loops.Design)
	}
	if res.Loops.Implement.Agent != "codex" || res.Loops.Implement.Model != "gpt-6.1-sol" || res.Loops.Implement.Effort != "low" || res.Loops.Implement.Count == nil || *res.Loops.Implement.Count != 2 {
		t.Fatalf("unexpected implement loop: %+v", res.Loops.Implement)
	}
	if res.Loops.Verify.Agent != "agy" || res.Loops.Verify.Model != "gemini-pro-orchestrator-neon" || res.Loops.Verify.Effort != "xhigh" || res.Loops.Verify.Count == nil || *res.Loops.Verify.Count != 0 {
		t.Fatalf("unexpected verify loop: %+v", res.Loops.Verify)
	}

	// Verify rendered YAML passes strict shared.LoadConfigFromFile
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	loopsCopy := res.Loops
	_, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{
		RepoRoot:     repo,
		TargetBranch: res.DevBranch,
		ProdBranch:   res.ProdBranch,
		ReworkLimit:  res.ReworkLimit,
		Loops:        &loopsCopy,
		NoSkills:     true,
	})
	if err != nil {
		t.Fatalf("Onboard with wizard output failed: %v", err)
	}
	cfg, err := shared.LoadConfigFromFile(repo, filepath.Join(repo, "andon.yaml"))
	if err != nil {
		t.Fatalf("generated andon.yaml failed strict validation: %v", err)
	}
	if cfg.ReworkLimit != 5 {
		t.Fatalf("unexpected reworkLimit: %+v", cfg)
	}
	if cfg.EffectiveLoopCount("design") != 1 || cfg.EffectiveLoopCount("implement") != 2 || cfg.EffectiveLoopCount("verify") != 0 {
		t.Fatalf("unexpected loop counts: design=%d implement=%d verify=%d",
			cfg.EffectiveLoopCount("design"), cfg.EffectiveLoopCount("implement"), cfg.EffectiveLoopCount("verify"))
	}
	if effDesign := cfg.EffectiveLoopRole("design"); effDesign.Agent != "agy" || effDesign.Model != "gemini-4-neon-high" || effDesign.Effort != "high" {
		t.Fatalf("unexpected effective design config: %+v", effDesign)
	}
	if effImpl := cfg.EffectiveLoopRole("implement"); effImpl.Agent != "codex" || effImpl.Model != "gpt-6.1-sol" || effImpl.Effort != "low" {
		t.Fatalf("unexpected effective implement config: %+v", effImpl)
	}
	if effVer := cfg.EffectiveLoopRole("verify"); effVer.Agent != "agy" || effVer.Model != "gemini-pro-orchestrator-neon" || effVer.Effort != "xhigh" {
		t.Fatalf("unexpected effective verify config: %+v", effVer)
	}
}

func TestInitWizard_FastConfirmAndSubViewEscBehavior(t *testing.T) {
	input := cli.InitWizardInput{
		Branches: workspace.BranchDetection{Branches: []string{"main", "dev"}, DefaultProd: "main", DefaultDev: "dev"},
		Agents:   []workspace.AgentInfo{{Name: "agy", Installed: true}, {Name: "codex", Installed: false}},
	}

	// Fast path: 2 Enters (Chinese -> Confirm on Hub)
	fast := sendWizardKeys(cli.NewInitWizardModel(input), "enter", "enter")
	if !fast.Result().Confirmed || fast.Result().Cancelled {
		t.Fatalf("expected 2-Enter fast confirm, got %+v", fast.Result())
	}

	// Esc inside a sub-picker returns to Hub without cancelling the wizard; Esc on Hub cancels
	m := sendWizardKeys(cli.NewInitWizardModel(input), "enter", "up", "enter", "esc") // hubConfirm -> hubVerify -> pick_model -> esc -> hub
	if m.StepName() != "hub" || m.Result().Cancelled {
		t.Fatalf("Esc inside sub-picker should return to hub without cancelling, step=%q res=%+v", m.StepName(), m.Result())
	}
	m = sendWizardKeys(m, "esc")
	if !m.Result().Cancelled || m.Result().Confirmed {
		t.Fatalf("Esc on hub should cancel wizard, got %+v", m.Result())
	}
}

func TestInitWizard_AsyncModelLoadAndAgyRetry(t *testing.T) {
	// 1. DetectAgentModels("agy") retries once on transient failure
	calls := 0
	models := workspace.DetectAgentModels(context.Background(), "agy", workspace.InitDetectDeps{
		RunTool: func(_ context.Context, name string, args ...string) (string, error) {
			calls++
			if calls == 1 {
				return "", errors.New("transient timeout")
			}
			return "gemini-4-neon-high\tGemini 4 Neon (High)\n", nil
		},
	})
	if calls != 2 || len(models) != 1 || models[0].ID != "gemini-4-neon-high" {
		t.Fatalf("expected agy retry on attempt 2, calls=%d models=%+v", calls, models)
	}

	// 2. Async wizard loading shows loading state, then failure + retry via `r`, then populates models live
	fetchAttempt := 0
	m := cli.NewInitWizardModel(cli.InitWizardInput{
		Branches: workspace.BranchDetection{Branches: []string{"main", "dev"}, DefaultProd: "main", DefaultDev: "dev"},
		Agents:   []workspace.AgentInfo{{Name: "agy", Installed: true}, {Name: "codex", Installed: false}},
		FetchModels: func(agent string) []workspace.ModelOption {
			fetchAttempt++
			if fetchAttempt == 1 {
				return nil
			}
			return []workspace.ModelOption{
				{ID: "gemini-4-neon-high", DisplayName: "Gemini 4 Neon (High)", InferredEffort: "high"},
			}
		},
	})

	initCmd := m.Init()
	if initCmd == nil {
		t.Fatal("expected Init() to return async fetch command for installed agy")
	}

	// Open model picker while still loading -> shows loading hint
	m = sendWizardKeys(m, "enter", "up", "up", "up", "up", "enter") // Chinese -> hubConfirm -> hubDefault -> pick_model
	if !strings.Contains(m.View(), "正在拉取 agy 模型列表") {
		t.Fatalf("expected loading hint while agy models fetch is in flight, view:\n%s", m.View())
	}

	// Deliver first (empty/failed) batch message -> shows retry hint
	batchMsg := initCmd()
	if bm, ok := batchMsg.(tea.BatchMsg); ok {
		for _, sub := range bm {
			next, _ := m.Update(sub())
			m = next.(cli.InitWizardModel)
		}
	} else {
		next, _ := m.Update(batchMsg)
		m = next.(cli.InitWizardModel)
	}
	if !strings.Contains(m.View(), "按 r 重试") {
		t.Fatalf("expected retry hint after empty fetch, view:\n%s", m.View())
	}

	// Press 'r' -> retries fetch and populates model list live!
	nextModel, retryCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = nextModel.(cli.InitWizardModel)
	if retryCmd == nil {
		t.Fatal("expected pressing 'r' to return reload command")
	}
	nextModel, _ = m.Update(retryCmd())
	m = nextModel.(cli.InitWizardModel)
	if !strings.Contains(m.View(), "Gemini 4 Neon (High)") {
		t.Fatalf("expected live-populated agy model after retry, view:\n%s", m.View())
	}
	if m.Result().Loops.Default != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-4-neon-high", Effort: "high"}) {
		t.Fatalf("expected async model discovery to auto-select concrete default, got %+v", m.Result().Loops.Default)
	}
}

func TestInitWizard_SetupPrePopulationAndPreservation(t *testing.T) {
	implCount := 2
	verifyCount := 0
	initialCfg := &shared.Config{
		Branches: shared.BranchesConfig{
			Dev:  "staging",
			Prod: "release",
		},
		ReworkLimit: 6,
		Loops: shared.LoopsConfig{
			Default: shared.LoopRoleConfig{
				Agent:    "codex",
				Model:    "gpt-6.1-sol",
				Effort:   "medium",
				Interval: "20s",
			},
			Design: shared.LoopRoleConfig{
				Agent:   "agy",
				Model:   "gemini-4-neon-high",
				Effort:  "high",
				Timeout: "12m",
			},
			Implement: shared.LoopRoleConfig{
				Count: &implCount,
			},
			Verify: shared.LoopRoleConfig{
				Agent:  "codex",
				Model:  "gpt-6.1-sol",
				Effort: "high",
				Count:  &verifyCount,
			},
		},
	}

	m := cli.NewInitWizardModel(cli.InitWizardInput{
		RepoRoot:      "/tmp/repo",
		Branches:      workspace.BranchDetection{Branches: []string{"main", "dev"}, DefaultProd: "main", DefaultDev: "dev"},
		Agents:        []workspace.AgentInfo{{Name: "agy", Installed: true}, {Name: "codex", Installed: true}},
		Ignore:        workspace.IgnoreModeExclude,
		InitialConfig: initialCfg,
		Mode:          "setup",
		FetchModels: func(agent string) []workspace.ModelOption {
			if agent == "agy" {
				return []workspace.ModelOption{{ID: "gemini-4-neon-xhigh", DisplayName: "Gemini 4 Neon (XHigh)", InferredEffort: "xhigh"}}
			}
			return []workspace.ModelOption{{ID: "gpt-6.2-sol", DisplayName: "GPT-6.2-Sol", DefaultEffort: "high"}}
		},
	})

	// Simulate async model discovery finishing -> must NOT overwrite InitialConfig's default role!
	initCmd := m.Init()
	if initCmd != nil {
		msg := initCmd()
		if bm, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range bm {
				next, _ := m.Update(sub())
				m = next.(cli.InitWizardModel)
			}
		} else {
			next, _ := m.Update(msg)
			m = next.(cli.InitWizardModel)
		}
	}

	if !strings.Contains(m.View(), "Andon Setup") {
		t.Fatalf("expected setup title on language view, got:\n%s", m.View())
	}
	m = sendWizardKeys(m, "down", "enter") // English -> Hub
	view := m.View()
	for _, want := range []string{
		"Andon Setup · Reconfigure Project",
		"release",
		"staging",
		"6",
		"design=1 · implement=2 · verify=0",
		".git/info/exclude",
		"codex · gpt-6.1-sol (medium)",
		"agy · gemini-4-neon-high (high)",
		"codex · gpt-6.1-sol (high)",
		"preserves .agents/hooks.json and project skills",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("setup hub view missing pre-populated %q:\n%s", want, view)
		}
	}

	// Confirm immediately -> verify pre-populated values and non-wizard Loop fields preserved
	m = sendWizardKeys(m, "enter")
	res := m.Result()
	if !res.Confirmed || res.Cancelled {
		t.Fatalf("expected confirmed setup wizard result, got %+v", res)
	}
	if res.ProdBranch != "release" || res.DevBranch != "staging" || res.Ignore != workspace.IgnoreModeExclude {
		t.Fatalf("unexpected branch/ignore result: %+v", res)
	}
	if res.ReworkLimit != 6 {
		t.Fatalf("unexpected reworkLimit preservation: %+v", res)
	}
	if res.Loops.Implement.Count == nil || *res.Loops.Implement.Count != 2 || res.Loops.Verify.Count == nil || *res.Loops.Verify.Count != 0 {
		t.Fatalf("expected loop counts preserved, got impl=%+v verify=%+v", res.Loops.Implement, res.Loops.Verify)
	}
	if res.Loops.Default != (shared.LoopRoleConfig{Agent: "codex", Model: "gpt-6.1-sol", Effort: "medium", Interval: "20s"}) {
		t.Fatalf("async fetch must not overwrite InitialConfig default, got %+v", res.Loops.Default)
	}
	if res.Loops.Design != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-4-neon-high", Effort: "high", Timeout: "12m"}) {
		t.Fatalf("expected design loop preserved with timeout, got %+v", res.Loops.Design)
	}
	if res.Loops.Verify.Agent != "codex" || res.Loops.Verify.Model != "gpt-6.1-sol" || res.Loops.Verify.Effort != "high" {
		t.Fatalf("expected verify loop preserved, got %+v", res.Loops.Verify)
	}
}
