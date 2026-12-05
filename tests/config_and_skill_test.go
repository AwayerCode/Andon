package tests

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	andon "github.com/AwayerCode/Andon"
	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestLoadRepoConfigAndValidation(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(repoRoot, "examples", "andon.yaml")
	cfg, err := shared.LoadConfigFromFile(repoRoot, cfgPath)
	if err != nil {
		t.Fatalf("failed loading examples/andon.yaml: %v", err)
	}
	if cfg.PR.TargetBranch == "" || cfg.Branches.Dev == "" || cfg.Branches.Prod == "" {
		t.Fatalf("unexpected config values: %+v", cfg)
	}
	if len(cfg.Worktree.CloneDirs) != 2 {
		t.Fatalf("expected 2 cloneDirs in examples/andon.yaml, got: %+v", cfg.Worktree.CloneDirs)
	}

	tmpDir := t.TempDir()
	writeAndLoad := func(name, content string) (*shared.Config, error) {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return shared.LoadConfigFromFile(tmpDir, p)
	}

	const baseValid = `issue:
  contract: { scope: [a] }
pr:
  targetBranch: dev
  contract: { issue: "#1" }
`

	// Valid config without worktree section
	trimmedCfg, err := writeAndLoad("trimmed.yaml", baseValid)
	if err != nil {
		t.Fatalf("unexpected error loading valid yaml: %v", err)
	}
	if len(trimmedCfg.Worktree.CloneDirs) != 0 {
		t.Fatalf("expected empty cloneDirs when worktree omitted, got: %+v", trimmedCfg.Worktree.CloneDirs)
	}

	// Deprecated board section must fail fast (KnownFields(true))
	if _, err := writeAndLoad("legacy-board.yaml", baseValid+`board:
  owner: A
  projectNumber: 1
  statusField: Status
  statuses: { todo: Todo, in-progress: In Progress, done: Done }
`); err == nil || !strings.Contains(err.Error(), "field board not found") {
		t.Fatalf("expected deprecated board section to fail strict YAML parsing, got: %v", err)
	}

	// Legacy agent section must fail fast (KnownFields(true))
	if _, err := writeAndLoad("legacy-agent.yaml", baseValid+`agent:
  environment: local
  baseBranch: dev
`); err == nil {
		t.Fatal("expected legacy agent section to fail validation")
	}

	// Unknown top-level key must fail fast
	if _, err := writeAndLoad("unknown-key.yaml", baseValid+"extraField: 123\n"); err == nil {
		t.Fatal("expected unknown top-level field to fail validation")
	}

	// Valid worktree.cloneDirs
	wtCfg, err := writeAndLoad("valid-wt.yaml", baseValid+`worktree:
  cloneDirs:
    - backend/node_modules
    - ./admin/node_modules
`)
	if err != nil {
		t.Fatalf("expected valid cloneDirs to succeed, got: %v", err)
	}
	if len(wtCfg.Worktree.CloneDirs) != 2 || wtCfg.Worktree.CloneDirs[1] != "admin/node_modules" {
		t.Fatalf("expected cleaned cloneDirs, got: %+v", wtCfg.Worktree.CloneDirs)
	}

	// Invalid worktree.cloneDirs cases
	invalidCloneDirs := []struct {
		name string
		yaml string
	}{
		{"empty item", "worktree:\n  cloneDirs: [\"\"]\n"},
		{"whitespace item", "worktree:\n  cloneDirs: [\"   \"]\n"},
		{"dot", "worktree:\n  cloneDirs: [\".\"]\n"},
		{"absolute path", "worktree:\n  cloneDirs: [\"/tmp/node_modules\"]\n"},
		{"parent traversal", "worktree:\n  cloneDirs: [\"../outside\"]\n"},
		{"nested traversal", "worktree:\n  cloneDirs: [\"backend/../../outside\"]\n"},
		{"backslash separator", "worktree:\n  cloneDirs: [\"backend\\\\node_modules\"]\n"},
		{"duplicate after clean", "worktree:\n  cloneDirs: [\"backend/node_modules\", \"./backend/node_modules\"]\n"},
		{"parent-child nested", "worktree:\n  cloneDirs: [\"backend\", \"backend/node_modules\"]\n"},
		{"child-parent nested", "worktree:\n  cloneDirs: [\"backend/node_modules\", \"backend\"]\n"},
	}
	for _, tc := range invalidCloneDirs {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if _, err := writeAndLoad("bad-"+strings.ReplaceAll(tc.name, " ", "_")+".yaml", baseValid+tc.yaml); err == nil {
				t.Fatalf("expected cloneDirs case %q to fail validation", tc.name)
			}
		})
	}

	// Valid auto.stageTimeout cases
	validStageTimeouts := []struct {
		name string
		yaml string
		want string
	}{
		{"15m", "auto:\n  stageTimeout: 15m\n", "15m"},
		{"1m_trimmed", "auto:\n  stageTimeout: \" 1m \"\n", "1m"},
	}
	for _, tc := range validStageTimeouts {
		t.Run("accept_stageTimeout_"+tc.name, func(t *testing.T) {
			c, err := writeAndLoad("good-timeout-"+tc.name+".yaml", baseValid+tc.yaml)
			if err != nil {
				t.Fatalf("expected stageTimeout case %q to succeed, got: %v", tc.name, err)
			}
			if c.Auto.StageTimeout != tc.want {
				t.Fatalf("expected StageTimeout %q, got %q", tc.want, c.Auto.StageTimeout)
			}
		})
	}

	// Invalid auto.stageTimeout cases
	invalidStageTimeouts := []struct {
		name string
		yaml string
	}{
		{"unparseable", "auto:\n  stageTimeout: not-a-duration\n"},
		{"whitespace_only", "auto:\n  stageTimeout: \"   \"\n"},
		{"below_1m", "auto:\n  stageTimeout: 59s\n"},
		{"zero", "auto:\n  stageTimeout: 0s\n"},
		{"negative", "auto:\n  stageTimeout: -5m\n"},
	}
	for _, tc := range invalidStageTimeouts {
		t.Run("reject_stageTimeout_"+tc.name, func(t *testing.T) {
			if _, err := writeAndLoad("bad-timeout-"+tc.name+".yaml", baseValid+tc.yaml); err == nil {
				t.Fatalf("expected stageTimeout case %q to fail validation", tc.name)
			}
		})
	}

	// Valid auto.idleTimeout cases
	validIdleTimeouts := []struct {
		name string
		yaml string
		want string
	}{
		{"30s", "auto:\n  idleTimeout: 30s\n", "30s"},
		{"5m", "auto:\n  idleTimeout: 5m\n", "5m"},
		{"trimmed", "auto:\n  idleTimeout: \" 45s \"\n", "45s"},
	}
	for _, tc := range validIdleTimeouts {
		t.Run("accept_idleTimeout_"+tc.name, func(t *testing.T) {
			c, err := writeAndLoad("good-idle-"+tc.name+".yaml", baseValid+tc.yaml)
			if err != nil {
				t.Fatalf("expected idleTimeout case %q to succeed, got: %v", tc.name, err)
			}
			if c.Auto.IdleTimeout != tc.want {
				t.Fatalf("expected IdleTimeout %q, got %q", tc.want, c.Auto.IdleTimeout)
			}
		})
	}

	// Invalid auto.idleTimeout cases
	invalidIdleTimeouts := []struct {
		name string
		yaml string
	}{
		{"unparseable", "auto:\n  idleTimeout: not-a-duration\n"},
		{"whitespace_only", "auto:\n  idleTimeout: \"   \"\n"},
		{"below_30s", "auto:\n  idleTimeout: 29s\n"},
		{"zero", "auto:\n  idleTimeout: 0s\n"},
		{"negative", "auto:\n  idleTimeout: -1m\n"},
	}
	for _, tc := range invalidIdleTimeouts {
		t.Run("reject_idleTimeout_"+tc.name, func(t *testing.T) {
			if _, err := writeAndLoad("bad-idle-"+tc.name+".yaml", baseValid+tc.yaml); err == nil {
				t.Fatalf("expected idleTimeout case %q to fail validation", tc.name)
			}
		})
	}

	// Valid per-stage timeout cases + EffectiveStageTimeout precedence (design / implement / fix / verify / review)
	cStage, err := writeAndLoad("good-per-stage-timeout.yaml", baseValid+`auto:
  stageTimeout: 18m
  stages:
    design:
      timeout: " 12m "
    implement:
      timeout: " 25m "
    review:
      timeout: 1m
`)
	if err != nil {
		t.Fatalf("expected valid per-stage timeouts to pass, got: %v", err)
	}
	if cStage.Auto.Stages.Design.Timeout != "12m" {
		t.Fatalf("expected trimmed design timeout 12m, got %q", cStage.Auto.Stages.Design.Timeout)
	}
	if cStage.Auto.Stages.Implement.Timeout != "25m" {
		t.Fatalf("expected trimmed implement timeout 25m, got %q", cStage.Auto.Stages.Implement.Timeout)
	}
	if cStage.Auto.Stages.Review.Timeout != "1m" {
		t.Fatalf("expected review timeout 1m, got %q", cStage.Auto.Stages.Review.Timeout)
	}
	if got := cStage.Auto.EffectiveStageTimeout("design"); got != "12m" {
		t.Fatalf("expected EffectiveStageTimeout(design)=12m, got %q", got)
	}
	if got := cStage.Auto.EffectiveStageTimeout("implement"); got != "25m" {
		t.Fatalf("expected EffectiveStageTimeout(implement)=25m, got %q", got)
	}
	if got := cStage.Auto.EffectiveStageTimeout("fix"); got != "25m" {
		t.Fatalf("expected EffectiveStageTimeout(fix)=25m (shared with implement), got %q", got)
	}
	if got := cStage.Auto.EffectiveStageTimeout("review"); got != "1m" {
		t.Fatalf("expected EffectiveStageTimeout(review)=1m, got %q", got)
	}
	if got := cStage.Auto.EffectiveStageTimeout("verify"); got != "1m" {
		t.Fatalf("expected EffectiveStageTimeout(verify) fallback to legacy review=1m, got %q", got)
	}
	if got := cStage.Auto.EffectiveStageTimeout("close"); got != "18m" {
		t.Fatalf("expected EffectiveStageTimeout(close) fallback to stageTimeout=18m, got %q", got)
	}

	// Verify precedence: stages.verify.timeout > stages.review.timeout > auto.stageTimeout
	cVerifyPrec, err := writeAndLoad("verify-precedence-timeout.yaml", baseValid+`auto:
  stageTimeout: 18m
  stages:
    verify:
      timeout: " 9m "
    review:
      timeout: 5m
`)
	if err != nil {
		t.Fatalf("expected verify+review timeouts to pass, got: %v", err)
	}
	if got := cVerifyPrec.Auto.EffectiveStageTimeout("verify"); got != "9m" {
		t.Fatalf("expected EffectiveStageTimeout(verify)=9m (verify > review), got %q", got)
	}
	if got := cVerifyPrec.Auto.EffectiveStageTimeout("review"); got != "9m" {
		t.Fatalf("expected EffectiveStageTimeout(review)=9m (verify > review), got %q", got)
	}

	// Invalid per-stage timeout and unknown key cases
	invalidPerStage := []struct {
		name string
		yaml string
	}{
		{"design_below_1m", "auto:\n  stages:\n    design:\n      timeout: 59s\n"},
		{"design_unparseable", "auto:\n  stages:\n    design:\n      timeout: bad\n"},
		{"implement_below_1m", "auto:\n  stages:\n    implement:\n      timeout: 59s\n"},
		{"implement_zero", "auto:\n  stages:\n    implement:\n      timeout: 0s\n"},
		{"implement_negative", "auto:\n  stages:\n    implement:\n      timeout: -2m\n"},
		{"implement_unparseable", "auto:\n  stages:\n    implement:\n      timeout: bad\n"},
		{"implement_whitespace", "auto:\n  stages:\n    implement:\n      timeout: \"   \"\n"},
		{"verify_below_1m", "auto:\n  stages:\n    verify:\n      timeout: 30s\n"},
		{"verify_unparseable", "auto:\n  stages:\n    verify:\n      timeout: nope\n"},
		{"review_below_1m", "auto:\n  stages:\n    review:\n      timeout: 30s\n"},
		{"review_unparseable", "auto:\n  stages:\n    review:\n      timeout: nope\n"},
		{"unknown_stage_key", "auto:\n  stages:\n    fix:\n      timeout: 15m\n"},
		{"unknown_auto_key", "auto:\n  unknownTimeout: 5m\n"},
	}
	for _, tc := range invalidPerStage {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if _, err := writeAndLoad("bad-stage-"+tc.name+".yaml", baseValid+tc.yaml); err == nil {
				t.Fatalf("expected case %q to fail validation", tc.name)
			}
		})
	}
}

func TestReadRoleSkill_ThreeLevelPriority(t *testing.T) {
	tmpDir := t.TempDir()
	fakeHome := filepath.Join(tmpDir, "home")
	fakeRepo := filepath.Join(tmpDir, "repo")
	fakeEnvDir := filepath.Join(tmpDir, "env-skills")

	writeSkill := func(base, role, content string) {
		p := filepath.Join(base, "andon-"+role, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSkill(filepath.Join(fakeHome, ".agents", "skills"), "implement", "GLOBAL_IMPLEMENT_SKILL")
	writeSkill(filepath.Join(fakeHome, ".agents", "skills"), "verify", "GLOBAL_VERIFY_SKILL")
	writeSkill(filepath.Join(fakeRepo, ".agents", "skills"), "implement", "PROJECT_IMPLEMENT_SKILL")
	writeSkill(fakeEnvDir, "implement", "ENV_IMPLEMENT_SKILL")
	// Legacy nested path under ANDON_SKILL_DIR must not be resolved anymore
	legacyEnvVerify := filepath.Join(fakeEnvDir, "verify", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(legacyEnvVerify), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyEnvVerify, []byte("LEGACY_ENV_VERIFY_SKILL"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	embeddedImplementRaw, err := shared.ReadEmbeddedRoleSkill("implement")
	if err != nil {
		t.Fatalf("failed reading embedded implement skill: %v", err)
	}
	embeddedImplement := strings.TrimSpace(string(embeddedImplementRaw))

	embeddedVerifyRaw, err := shared.ReadEmbeddedRoleSkill("verify")
	if err != nil {
		t.Fatalf("failed reading embedded verify skill: %v", err)
	}
	embeddedVerify := strings.TrimSpace(string(embeddedVerifyRaw))

	// 1. ANDON_SKILL_DIR takes strict priority when set (<ANDON_SKILL_DIR>/andon-<role>/SKILL.md)
	t.Setenv("ANDON_SKILL_DIR", fakeEnvDir)
	got, err := shared.ReadRoleSkill(fakeRepo, "implement")
	if err != nil || got != "ENV_IMPLEMENT_SKILL" {
		t.Fatalf("expected ANDON_SKILL_DIR skill, got %q err=%v", got, err)
	}
	// Missing andon-<role> under ANDON_SKILL_DIR must fail strictly without falling back to legacy path, project, or embedded
	if _, err := shared.ReadRoleSkill(fakeRepo, "verify"); err == nil {
		t.Fatal("expected strict error when ANDON_SKILL_DIR is set and andon-verify/SKILL.md is missing")
	}

	// 2. Unset ANDON_SKILL_DIR -> project skill takes priority over embedded skill (and ignores global ~/.agents/skills)
	t.Setenv("ANDON_SKILL_DIR", "")
	got, err = shared.ReadRoleSkill(fakeRepo, "implement")
	if err != nil || got != "PROJECT_IMPLEMENT_SKILL" {
		t.Fatalf("expected project skill, got %q err=%v", got, err)
	}

	// 3. Project skill NotExist -> falls back to embedded SkillsFS and MUST NOT read global ~/.agents/skills/
	got, err = shared.ReadRoleSkill(fakeRepo, "verify")
	if err != nil {
		t.Fatalf("expected embedded fallback when project skill missing, got err=%v", err)
	}
	if got == "GLOBAL_VERIFY_SKILL" {
		t.Fatal("ReadRoleSkill must NOT read global ~/.agents/skills/")
	}
	if got != embeddedVerify {
		t.Fatalf("expected embedded verify skill, got %q", got)
	}

	// 4. Empty repoRoot (outside git repo) -> falls back to embedded SkillsFS and MUST NOT read global ~/.agents/skills/
	got, err = shared.ReadRoleSkill("", "implement")
	if err != nil {
		t.Fatalf("expected embedded fallback when repoRoot is empty, got err=%v", err)
	}
	if got == "GLOBAL_IMPLEMENT_SKILL" {
		t.Fatal("ReadRoleSkill must NOT read global ~/.agents/skills/ when repoRoot is empty")
	}
	if got != embeddedImplement {
		t.Fatalf("expected embedded implement skill, got %q", got)
	}

	// 5. Non-NotExist error on project skill (e.g. SKILL.md is a directory) must NOT fall back silently
	badProjectSkillDir := filepath.Join(fakeRepo, ".agents", "skills", "andon-verify", "SKILL.md")
	if err := os.MkdirAll(badProjectSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := shared.ReadRoleSkill(fakeRepo, "verify"); err == nil {
		t.Fatal("expected non-NotExist read error on project skill not to fall back silently")
	}

	// 6. Unknown and retired legacy roles fail
	for _, invalid := range []string{"unknown", "manage", "ci", "review"} {
		if _, err := shared.ReadRoleSkill(fakeRepo, invalid); err == nil {
			t.Fatalf("expected error for unsupported role %q", invalid)
		}
	}

	// 7. Shipped repository skills/ contains strictly the 3 andon-* stage directories,
	//    each matching embedded SkillsFS and readable via ANDON_SKILL_DIR with frontmatter name matching directory name
	realRepoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	skillsRoot := filepath.Join(realRepoRoot, "skills")
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		t.Fatalf("failed reading skills directory: %v", err)
	}
	var gotDirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			t.Fatalf("unexpected non-directory entry in skills/: %s", entry.Name())
		}
		gotDirs = append(gotDirs, entry.Name())
	}
	sort.Strings(gotDirs)
	wantDirs := []string{"andon-design", "andon-implement", "andon-verify"}
	if !reflect.DeepEqual(gotDirs, wantDirs) {
		t.Fatalf("skills/ top-level directories mismatch: got %v, want %v", gotDirs, wantDirs)
	}

	t.Setenv("ANDON_SKILL_DIR", skillsRoot)
	for _, role := range shared.ManagedSkillRoles {
		diskRaw, err := os.ReadFile(filepath.Join(skillsRoot, "andon-"+role, "SKILL.md"))
		if err != nil {
			t.Fatalf("failed reading disk skill %s: %v", role, err)
		}
		embeddedRaw, err := shared.ReadEmbeddedRoleSkill(role)
		if err != nil {
			t.Fatalf("failed reading embedded skill %s: %v", role, err)
		}
		if !bytes.Equal(shared.NormalizeLF(diskRaw), shared.NormalizeLF(embeddedRaw)) {
			t.Fatalf("embedded skill %s diverges from repository skills/andon-%s/SKILL.md", role, role)
		}

		text, err := shared.ReadRoleSkill(realRepoRoot, role)
		if err != nil || len(text) < 50 {
			t.Fatalf("expected skill for %s, got err=%v len=%d", role, err, len(text))
		}
		text = string(shared.NormalizeLF([]byte(text)))
		if !strings.HasPrefix(text, "---\n") {
			t.Fatalf("skill %s missing YAML frontmatter start", role)
		}
		rest := strings.TrimPrefix(text, "---\n")
		fmRaw, _, ok := strings.Cut(rest, "\n---\n")
		if !ok {
			t.Fatalf("skill %s missing YAML frontmatter closing delimiter", role)
		}
		var fm struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
			t.Fatalf("skill %s invalid YAML frontmatter: %v", role, err)
		}
		wantName := "andon-" + role
		if fm.Name != wantName {
			t.Fatalf("skill %s frontmatter name mismatch: got %q, want %q", role, fm.Name, wantName)
		}
		if strings.TrimSpace(fm.Description) == "" {
			t.Fatalf("skill %s frontmatter description must be non-empty", role)
		}
	}

	// Embedded design skill loads cleanly via ReadRoleSkill and retains contract + decomposition guardrails
	t.Setenv("ANDON_SKILL_DIR", "")
	designSkill, err := shared.ReadRoleSkill("", "design")
	if err != nil {
		t.Fatalf("failed loading embedded design skill via ReadRoleSkill: %v", err)
	}
	designLower := strings.ToLower(designSkill)
	for _, want := range []string{"scope", "invariants", "non_goals", "acceptance", "vertical", "disjoint"} {
		if !strings.Contains(designLower, want) {
			t.Fatalf("embedded design skill missing expected guidance token %q", want)
		}
	}

	// 8. Embedded ExamplesFS contains andon.yaml and hooks.json matching repository examples/
	for _, name := range []string{"andon.yaml", "hooks.json"} {
		diskRaw, err := os.ReadFile(filepath.Join(realRepoRoot, "examples", name))
		if err != nil {
			t.Fatalf("failed reading disk examples/%s: %v", name, err)
		}
		embeddedRaw, err := andon.ExamplesFS.ReadFile("examples/" + name)
		if err != nil {
			t.Fatalf("failed reading embedded examples/%s: %v", name, err)
		}
		if !bytes.Equal(shared.NormalizeLF(diskRaw), shared.NormalizeLF(embeddedRaw)) {
			t.Fatalf("embedded examples/%s diverges from disk", name)
		}
	}
}

func TestRunWithConcurrency(t *testing.T) {
	var inFlight int32
	var maxSeen int32
	items := []int{1, 2, 3, 4, 5, 6, 7, 8}
	got := shared.RunWithConcurrency(items, 3, func(v int) int {
		cur := atomic.AddInt32(&inFlight, 1)
		for {
			prev := atomic.LoadInt32(&maxSeen)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxSeen, prev, cur) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		return v * 10
	})
	if maxSeen > 3 {
		t.Fatalf("concurrency limit exceeded: maxSeen=%d", maxSeen)
	}
	for i, v := range items {
		if got[i] != v*10 {
			t.Fatalf("order mismatch at %d: got %d, want %d", i, got[i], v*10)
		}
	}
}

func TestMinimalConfigWorktreeFallbackAndGHTransientRetry(t *testing.T) {
	// 1. Minimal andon.yaml with only branches + auto works with built-in contract/exempt defaults.
	mainDir := t.TempDir()
	minYAML := `branches:
  dev: develop
  prod: release

auto:
  parallel: 3
  default:
    agent: agy
    model: gemini-2.5-pro
    effort: medium
  stages:
    implement:
      agent: ""
      model: ""
      effort: high
    review:
      agent: codex
      model: o3
      effort: high
`
	cfgPath := filepath.Join(mainDir, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(minYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := shared.LoadConfigFromFile(mainDir, cfgPath)
	if err != nil {
		t.Fatalf("minimal andon.yaml failed to load: %v", err)
	}
	if cfg.PR.TargetBranch != "develop" || cfg.Branches.Dev != "develop" || cfg.Branches.Prod != "release" {
		t.Fatalf("unexpected branches: dev=%q prod=%q target=%q", cfg.Branches.Dev, cfg.Branches.Prod, cfg.PR.TargetBranch)
	}
	if !cfg.IsProtectedBranch("develop") || !cfg.IsProtectedBranch("release") || cfg.IsProtectedBranch("feat/x") {
		t.Fatalf("unexpected IsProtectedBranch behavior for dev/prod")
	}
	if len(cfg.Issue.RequiredKeys) != 4 || len(cfg.PR.RequiredKeys) != 3 {
		t.Fatalf("expected built-in default contract keys, got issue=%v pr=%v", cfg.Issue.RequiredKeys, cfg.PR.RequiredKeys)
	}
	if !cfg.Auto.AutoCloseEnabled() {
		t.Fatalf("expected AutoCloseEnabled() to default to true when omitted")
	}

	// branches.dev and branches.prod must both be non-empty when branches section is used, and may be equal.
	sameBranchPath := filepath.Join(mainDir, "same-branch.yaml")
	if err := os.WriteFile(sameBranchPath, []byte("branches:\n  dev: main\n  prod: main\nauto:\n  close: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sameCfg, err := shared.LoadConfigFromFile(mainDir, sameBranchPath)
	if err != nil || sameCfg.Branches.Dev != "main" || sameCfg.Branches.Prod != "main" || sameCfg.Auto.AutoCloseEnabled() {
		t.Fatalf("expected equal dev/prod branches and explicit close:false, cfg=%+v err=%v", sameCfg, err)
	}
	missingProdPath := filepath.Join(mainDir, "missing-prod.yaml")
	if err := os.WriteFile(missingProdPath, []byte("branches:\n  dev: dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := shared.LoadConfigFromFile(mainDir, missingProdPath); err == nil {
		t.Fatalf("expected error when branches.prod is empty")
	}
	implEff := cfg.Auto.EffectiveStageAgent("implement")
	if implEff.Agent != "agy" || implEff.Model != "gemini-2.5-pro" || implEff.Effort != "high" {
		t.Fatalf("expected implement stage to inherit default agent/model and override effort, got %+v", implEff)
	}
	fixEff := cfg.Auto.EffectiveStageAgent("fix")
	if fixEff != implEff {
		t.Fatalf("expected fix rework to use implement stage config %+v, got %+v", implEff, fixEff)
	}
	revEff := cfg.Auto.EffectiveStageAgent("review")
	if revEff.Agent != "codex" || revEff.Model != "o3" || revEff.Effort != "high" {
		t.Fatalf("expected review stage override, got %+v", revEff)
	}
	verFallbackEff := cfg.Auto.EffectiveStageAgent("verify")
	if verFallbackEff != revEff {
		t.Fatalf("expected verify to fall back to legacy review stage %+v, got %+v", revEff, verFallbackEff)
	}

	// Verify design + verify > review precedence in EffectiveStageAgent
	stagePrecedencePath := filepath.Join(mainDir, "stage-precedence.yaml")
	stagePrecedenceYAML := `branches:
  dev: dev
  prod: main
auto:
  default:
    agent: agy
    model: gemini-2.5-pro
    effort: medium
  stages:
    design:
      agent: claude
      model: opus
      effort: max
    implement:
      effort: high
    review:
      agent: codex
      model: o3
      effort: low
    verify:
      model: o4-mini
      effort: high
`
	if err := os.WriteFile(stagePrecedencePath, []byte(stagePrecedenceYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	stagePrecCfg, err := shared.LoadConfigFromFile(mainDir, stagePrecedencePath)
	if err != nil {
		t.Fatalf("stage precedence config failed to load: %v", err)
	}
	if desEff := stagePrecCfg.Auto.EffectiveStageAgent("design"); desEff.Agent != "claude" || desEff.Model != "opus" || desEff.Effort != "max" {
		t.Fatalf("expected design stage override, got %+v", desEff)
	}
	// verify overrides model/effort over review while inheriting agent from review (> default)
	if verEff := stagePrecCfg.Auto.EffectiveStageAgent("verify"); verEff.Agent != "codex" || verEff.Model != "o4-mini" || verEff.Effort != "high" {
		t.Fatalf("expected verify > review > default precedence, got %+v", verEff)
	}
	if revAliasEff := stagePrecCfg.Auto.EffectiveStageAgent("review"); revAliasEff.Agent != "codex" || revAliasEff.Model != "o4-mini" || revAliasEff.Effort != "high" {
		t.Fatalf("expected review query to honor verify > review precedence, got %+v", revAliasEff)
	}

	// 2. Child worktree without local andon.yaml falls back to main repo andon.yaml in both shared.LoadConfig and hook.
	if err := os.MkdirAll(filepath.Join(mainDir, ".git", "worktrees", "wt-33"), 0o755); err != nil {
		t.Fatal(err)
	}
	customExemptYAML := minYAML + "issue:\n  exemptLabels: [custom:skip]\n"
	if err := os.WriteFile(cfgPath, []byte(customExemptYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	childWT := t.TempDir()
	gitPtr := "gitdir: " + filepath.Join(mainDir, ".git", "worktrees", "wt-33") + "\n"
	if err := os.WriteFile(filepath.Join(childWT, ".git"), []byte(gitPtr), 0o644); err != nil {
		t.Fatal(err)
	}
	gotHookExempt := hook.LoadExemptLabelsFromWorkdir(childWT)
	if len(gotHookExempt.Issue) != 1 || gotHookExempt.Issue[0] != "custom:skip" {
		t.Fatalf("expected hook to resolve main repo andon.yaml from child worktree, got %+v", gotHookExempt)
	}

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch cmdStr {
		case "git rev-parse --show-toplevel":
			return childWT, "", nil
		case "git rev-parse --git-common-dir":
			return filepath.Join(mainDir, ".git"), "", nil
		default:
			return "", "", errors.New("unexpected: " + cmdStr)
		}
	})
	loadedFromWT, err := shared.LoadConfig()
	restore()
	if err != nil {
		t.Fatalf("expected LoadConfig in child worktree to fall back to main repo andon.yaml, got: %v", err)
	}
	if loadedFromWT.RepoRoot != childWT || loadedFromWT.ConfigPath != cfgPath {
		t.Fatalf("unexpected fallback config roots: RepoRoot=%q ConfigPath=%q", loadedFromWT.RepoRoot, loadedFromWT.ConfigPath)
	}

	// 3. Read-only `gh` queries retry transient TLS timeout errors; mutating commands do not retry.
	readAttempts := 0
	mutAttempts := 0
	restoreRetry := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "view" {
			readAttempts++
			if readAttempts < 3 {
				return "", "", errors.New(`Post "https://api.github.com/graphql": net/http: TLS handshake timeout`)
			}
			return `{"number":34}`, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "create" {
			mutAttempts++
			return "", "", errors.New(`net/http: TLS handshake timeout`)
		}
		return "", "", errors.New("unexpected")
	})
	defer restoreRetry()

	out, _, err := shared.RunCommand(context.Background(), "", "gh", "issue", "view", "34")
	if err != nil || readAttempts != 3 || out != `{"number":34}` {
		t.Fatalf("expected gh read retry to succeed on 3rd attempt, attempts=%d err=%v out=%q", readAttempts, err, out)
	}
	if _, _, err := shared.RunCommand(context.Background(), "", "gh", "issue", "create", "--title", "x"); err == nil || mutAttempts != 1 {
		t.Fatalf("mutating gh command must not retry, attempts=%d err=%v", mutAttempts, err)
	}
}
