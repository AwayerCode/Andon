package tests

import (
	"bytes"
	"context"
	"encoding/json"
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

	// Legacy auto section must fail fast (KnownFields(true))
	if _, err := writeAndLoad("legacy-auto.yaml", baseValid+`auto:
  parallel: 2
  stageTimeout: 15m
  default:
    agent: agy
`); err == nil || !strings.Contains(err.Error(), "field auto not found") {
		t.Fatalf("expected legacy auto section to fail strict YAML parsing, got: %v", err)
	}

	// Valid reworkLimit, claimTimeout, and per-role loops.<default|design|implement|verify> config
	cLoop, err := writeAndLoad("good-loops.yaml", baseValid+`reworkLimit: 4
claimTimeout: " 45m "
loops:
  default:
    agent: agy
    model: gemini-2.5-pro
    effort: medium
    timeout: " 18m "
    interval: " 20s "
  design:
    timeout: " 12m "
  implement:
    agent: codex
    effort: high
    timeout: " 25m "
  verify:
    agent: claude
    timeout: 1m
    interval: 10s
`)
	if err != nil {
		t.Fatalf("expected valid loops/reworkLimit/claimTimeout config to pass, got: %v", err)
	}
	if cLoop.EffectiveReworkLimit() != 4 || cLoop.ClaimTimeout != "45m" || cLoop.EffectiveClaimTimeout() != 45*time.Minute {
		t.Fatalf("unexpected reworkLimit/claimTimeout: limit=%d raw=%q dur=%v", cLoop.EffectiveReworkLimit(), cLoop.ClaimTimeout, cLoop.EffectiveClaimTimeout())
	}
	if des := cLoop.EffectiveLoopRole("design"); des != (shared.LoopRoleConfig{Agent: "agy", Model: "gemini-2.5-pro", Effort: "medium", Timeout: "12m", Interval: "20s"}) {
		t.Fatalf("unexpected effective design loop role: %+v", des)
	}
	if impl := cLoop.EffectiveLoopRole("implement"); impl != (shared.LoopRoleConfig{Agent: "codex", Model: "gemini-2.5-pro", Effort: "high", Timeout: "25m", Interval: "20s"}) {
		t.Fatalf("unexpected effective implement loop role: %+v", impl)
	}
	if ver := cLoop.EffectiveLoopRole("verify"); ver != (shared.LoopRoleConfig{Agent: "claude", Model: "gemini-2.5-pro", Effort: "medium", Timeout: "1m", Interval: "10s"}) {
		t.Fatalf("unexpected effective verify loop role: %+v", ver)
	}

	// Invalid reworkLimit, claimTimeout, per-role loop fields, and unknown keys
	invalidLoopCases := []struct {
		name string
		yaml string
	}{
		{"negative_reworkLimit", "reworkLimit: -1\n"},
		{"claimTimeout_unparseable", "claimTimeout: not-a-duration\n"},
		{"claimTimeout_whitespace", "claimTimeout: \"   \"\n"},
		{"claimTimeout_zero", "claimTimeout: 0s\n"},
		{"claimTimeout_negative", "claimTimeout: -5m\n"},
		{"default_timeout_below_1m", "loops:\n  default:\n    timeout: 59s\n"},
		{"default_timeout_unparseable", "loops:\n  default:\n    timeout: bad\n"},
		{"default_timeout_whitespace", "loops:\n  default:\n    timeout: \"   \"\n"},
		{"default_interval_below_5s", "loops:\n  default:\n    interval: 4s\n"},
		{"design_timeout_below_1m", "loops:\n  design:\n    timeout: 59s\n"},
		{"implement_timeout_zero", "loops:\n  implement:\n    timeout: 0s\n"},
		{"implement_timeout_negative", "loops:\n  implement:\n    timeout: -2m\n"},
		{"verify_timeout_below_1m", "loops:\n  verify:\n    timeout: 30s\n"},
		{"verify_interval_below_5s", "loops:\n  verify:\n    interval: 2s\n"},
		{"unknown_loop_role_review", "loops:\n  review:\n    timeout: 15m\n"},
		{"unknown_loop_role_fix", "loops:\n  fix:\n    timeout: 15m\n"},
		{"unknown_loop_field", "loops:\n  default:\n    stageTimeout: 5m\n"},
	}
	for _, tc := range invalidLoopCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if _, err := writeAndLoad("bad-loop-"+tc.name+".yaml", baseValid+tc.yaml); err == nil {
				t.Fatalf("expected case %q to fail validation", tc.name)
			}
		})
	}
}

func TestLoopRoleCountConfigAndValidation(t *testing.T) {
	tmpDir := t.TempDir()
	writeAndLoad := func(name, content string) (*shared.Config, error) {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return shared.LoadConfigFromFile(tmpDir, p)
	}

	const baseValid = `branches:
  dev: dev
  prod: main
`

	// 1. Default count=1 when loops.<role>.count is unset, including nil receiver and unknown role.
	var nilCfg *shared.Config
	if got := nilCfg.EffectiveLoopCount("implement"); got != 1 {
		t.Fatalf("nil Config.EffectiveLoopCount = %d, want 1", got)
	}

	defaultCfg, err := writeAndLoad("default-count.yaml", baseValid+`loops:
  default:
    agent: agy
`)
	if err != nil {
		t.Fatalf("unexpected error loading default-count.yaml: %v", err)
	}
	for _, role := range []string{"design", "implement", "verify", " DESIGN ", "unknown", ""} {
		if got := defaultCfg.EffectiveLoopCount(role); got != 1 {
			t.Fatalf("EffectiveLoopCount(%q) when unset = %d, want 1", role, got)
		}
	}
	if defaultCfg.EffectiveLoopRole("implement").Count != nil {
		t.Fatalf("expected nil Count on unset EffectiveLoopRole, got %v", *defaultCfg.EffectiveLoopRole("implement").Count)
	}

	// 2. Explicit count=0 (disabled on auto startup), positive count=2, and unset role defaulting to 1.
	customCfg, err := writeAndLoad("custom-count.yaml", baseValid+`loops:
  default:
    agent: agy
  design:
    count: 0
  implement:
    agent: codex
    count: 2
  verify:
    agent: claude
`)
	if err != nil {
		t.Fatalf("expected valid per-role counts to load, got: %v", err)
	}
	if got := customCfg.EffectiveLoopCount("design"); got != 0 {
		t.Fatalf("EffectiveLoopCount(design) = %d, want 0", got)
	}
	if got := customCfg.EffectiveLoopCount("DESIGN"); got != 0 {
		t.Fatalf("EffectiveLoopCount(DESIGN) = %d, want 0", got)
	}
	if got := customCfg.EffectiveLoopCount("implement"); got != 2 {
		t.Fatalf("EffectiveLoopCount(implement) = %d, want 2", got)
	}
	if got := customCfg.EffectiveLoopCount("verify"); got != 1 {
		t.Fatalf("EffectiveLoopCount(verify) = %d, want 1 (unset default)", got)
	}
	if customCfg.Loops.Design.Count == nil || *customCfg.Loops.Design.Count != 0 {
		t.Fatalf("expected Loops.Design.Count == 0, got %v", customCfg.Loops.Design.Count)
	}
	if customCfg.Loops.Implement.Count == nil || *customCfg.Loops.Implement.Count != 2 {
		t.Fatalf("expected Loops.Implement.Count == 2, got %v", customCfg.Loops.Implement.Count)
	}
	if customCfg.Loops.Verify.Count != nil {
		t.Fatalf("expected Loops.Verify.Count == nil, got %v", *customCfg.Loops.Verify.Count)
	}

	// EffectiveLoopRole returns an independent defensive copy of Count.
	effImpl := customCfg.EffectiveLoopRole("implement")
	if effImpl.Count == nil || *effImpl.Count != 2 {
		t.Fatalf("expected EffectiveLoopRole(implement).Count == 2, got %v", effImpl.Count)
	}
	*effImpl.Count = 99
	if customCfg.EffectiveLoopCount("implement") != 2 {
		t.Fatalf("mutating EffectiveLoopRole().Count must not mutate underlying Config")
	}

	// 3. Reject negative count on any role and reject count under loops.default.
	invalidCountCases := []struct {
		name       string
		yaml       string
		wantSubstr string
	}{
		{
			name:       "design_negative_count",
			yaml:       "loops:\n  design:\n    count: -1\n",
			wantSubstr: "loops.design.count must be >= 0",
		},
		{
			name:       "implement_negative_count",
			yaml:       "loops:\n  implement:\n    count: -2\n",
			wantSubstr: "loops.implement.count must be >= 0",
		},
		{
			name:       "verify_negative_count",
			yaml:       "loops:\n  verify:\n    count: -1\n",
			wantSubstr: "loops.verify.count must be >= 0",
		},
		{
			name:       "default_positive_count",
			yaml:       "loops:\n  default:\n    count: 2\n",
			wantSubstr: "loops.default.count",
		},
		{
			name:       "default_zero_count",
			yaml:       "loops:\n  default:\n    count: 0\n",
			wantSubstr: "loops.default.count",
		},
		{
			name:       "default_negative_count",
			yaml:       "loops:\n  default:\n    count: -1\n",
			wantSubstr: "loops.default.count",
		},
		{
			name:       "non_integer_count",
			yaml:       "loops:\n  implement:\n    count: two\n",
			wantSubstr: "failed to parse",
		},
	}
	for _, tc := range invalidCountCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			_, err := writeAndLoad("bad-count-"+tc.name+".yaml", baseValid+tc.yaml)
			if err == nil {
				t.Fatalf("expected %s to fail validation", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("error %q does not contain expected substring %q", err.Error(), tc.wantSubstr)
			}
		})
	}

	// 4. Defensive behavior on unvalidated in-memory Config structs.
	neg := -3
	defCount := 4
	unvalidated := &shared.Config{
		Loops: shared.LoopsConfig{
			Default:   shared.LoopRoleConfig{Count: &defCount},
			Implement: shared.LoopRoleConfig{Count: &neg},
		},
	}
	if got := unvalidated.EffectiveLoopCount("design"); got != 1 {
		t.Fatalf("unvalidated Default.Count must not be inherited, got %d want 1", got)
	}
	if got := unvalidated.EffectiveLoopCount("implement"); got != 1 {
		t.Fatalf("unvalidated negative Count must fall back to 1, got %d", got)
	}

	// 5. JSON and YAML omitempty behavior distinguishes nil vs explicit 0 vs positive count.
	zero := 0
	two := 2
	unsetJSON, err := json.Marshal(shared.LoopRoleConfig{Agent: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetJSON), `"count"`) {
		t.Fatalf("expected nil Count to be omitted in JSON, got %s", unsetJSON)
	}
	zeroJSON, err := json.Marshal(shared.LoopRoleConfig{Agent: "agy", Count: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(zeroJSON), `"count":0`) {
		t.Fatalf("expected explicit 0 Count in JSON, got %s", zeroJSON)
	}
	twoYAML, err := yaml.Marshal(shared.LoopRoleConfig{Agent: "codex", Count: &two})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(twoYAML), "count: 2") {
		t.Fatalf("expected count: 2 in YAML, got %s", twoYAML)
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
	// 1. Minimal andon.yaml with only branches + loops works with built-in contract/exempt/reworkLimit/claimTimeout defaults.
	mainDir := t.TempDir()
	minYAML := `branches:
  dev: develop
  prod: release

loops:
  default:
    agent: agy
    model: gemini-2.5-pro
    effort: medium
  implement:
    agent: ""
    model: ""
    effort: high
  verify:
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
	if cfg.EffectiveReworkLimit() != shared.DefaultReworkLimit || cfg.EffectiveClaimTimeout() != shared.DefaultClaimTimeout {
		t.Fatalf("expected built-in reworkLimit/claimTimeout defaults, got %d / %v", cfg.EffectiveReworkLimit(), cfg.EffectiveClaimTimeout())
	}

	// branches.dev and branches.prod must both be non-empty when branches section is used, and may be equal.
	sameBranchPath := filepath.Join(mainDir, "same-branch.yaml")
	if err := os.WriteFile(sameBranchPath, []byte("branches:\n  dev: main\n  prod: main\nreworkLimit: 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sameCfg, err := shared.LoadConfigFromFile(mainDir, sameBranchPath)
	if err != nil || sameCfg.Branches.Dev != "main" || sameCfg.Branches.Prod != "main" || sameCfg.EffectiveReworkLimit() != 5 {
		t.Fatalf("expected equal dev/prod branches and explicit reworkLimit=5, cfg=%+v err=%v", sameCfg, err)
	}
	missingProdPath := filepath.Join(mainDir, "missing-prod.yaml")
	if err := os.WriteFile(missingProdPath, []byte("branches:\n  dev: dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := shared.LoadConfigFromFile(mainDir, missingProdPath); err == nil {
		t.Fatalf("expected error when branches.prod is empty")
	}
	implEff := cfg.EffectiveLoopRole("implement")
	if implEff.Agent != "agy" || implEff.Model != "gemini-2.5-pro" || implEff.Effort != "high" {
		t.Fatalf("expected implement loop to inherit default agent/model and override effort, got %+v", implEff)
	}
	verEff := cfg.EffectiveLoopRole("verify")
	if verEff.Agent != "codex" || verEff.Model != "o3" || verEff.Effort != "high" {
		t.Fatalf("expected verify loop override, got %+v", verEff)
	}
	desEff := cfg.EffectiveLoopRole("design")
	if desEff.Agent != "agy" || desEff.Model != "gemini-2.5-pro" || desEff.Effort != "medium" {
		t.Fatalf("expected design loop to inherit default, got %+v", desEff)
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
