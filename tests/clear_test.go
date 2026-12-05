package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/workspace"
)

func TestClear_FullCleanupIdempotencyAndDryRun(t *testing.T) {
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	// Seed repo via `andon init`
	if _, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{}); err != nil {
		t.Fatalf("Onboard failed: %v", err)
	}

	// 1. `--dry-run` previews removals without deleting anything
	var dryOut bytes.Buffer
	dryCmd := cli.NewClearCommand()
	dryCmd.SetOut(&dryOut)
	dryCmd.SetArgs([]string{"--dry-run"})
	if err := dryCmd.Execute(); err != nil {
		t.Fatalf("andon clear --dry-run failed: %v", err)
	}
	var dryRes workspace.ClearResult
	if err := json.Unmarshal(dryOut.Bytes(), &dryRes); err != nil {
		t.Fatalf("invalid clear --dry-run JSON: %v\nraw=%s", err, dryOut.String())
	}
	if !dryRes.DryRun || dryRes.Config.Status != workspace.StatusRemoved || dryRes.Hooks.Status != workspace.StatusRemoved {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(repo, "andon.yaml")); err != nil {
		t.Fatalf("dry-run must not delete andon.yaml, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents", "hooks.json")); err != nil {
		t.Fatalf("dry-run must not delete hooks.json, err=%v", err)
	}

	// 2. Real `andon clear` removes andon.yaml, hooks.json, all 5 skills, and empty .agents/ directory
	var runOut bytes.Buffer
	runCmd := cli.NewClearCommand()
	runCmd.SetOut(&runOut)
	if err := runCmd.Execute(); err != nil {
		t.Fatalf("andon clear failed: %v", err)
	}
	if !strings.Contains(runOut.String(), "Andon project cleanup complete:") {
		t.Fatalf("unexpected text output:\n%s", runOut.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "andon.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("andon.yaml should be removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty .agents directory should be pruned, err=%v", err)
	}

	// 3. Idempotent second run reports absent everywhere
	res2, err := workspace.Clear(workspace.ClearOptions{})
	if err != nil {
		t.Fatalf("second Clear failed: %v", err)
	}
	if res2.Config.Status != workspace.StatusAbsent || res2.Hooks.Status != workspace.StatusAbsent {
		t.Fatalf("expected absent on second clear, got %+v", res2)
	}
	for _, item := range res2.Skills.Items {
		if item.Status != workspace.StatusAbsent {
			t.Fatalf("expected skill absent on second clear, got %+v", item)
		}
	}
}

func TestClear_PreservesUnrelatedHooksSkillsAndAbortsOnBrokenJSON(t *testing.T) {
	// 1. Unrelated hooks + unrelated sibling skill MUST be preserved
	repo := t.TempDir()
	restore := mockGitAndGH(t, repo, "refs/remotes/origin/main", "main", "")
	defer restore()

	hooksPath := filepath.Join(repo, ".agents", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
		t.Fatal(err)
	}
	customHook := `{
  "my-lint-hook": {
    "PostToolUse": [
      {
        "matcher": "edit_file",
        "hooks": [{"type": "command", "command": "echo lint && true"}]
      }
    ]
  }
}`
	if err := os.WriteFile(hooksPath, []byte(customHook), 0o644); err != nil {
		t.Fatal(err)
	}
	customSkill := filepath.Join(repo, ".agents", "skills", "my-custom-skill", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(customSkill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customSkill, []byte("# Custom Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := workspace.Onboard(context.Background(), workspace.OnboardOptions{}); err != nil {
		t.Fatalf("Onboard with existing hooks/skills failed: %v", err)
	}

	var jsonOut bytes.Buffer
	cmd := cli.NewClearCommand()
	cmd.SetOut(&jsonOut)
	cmd.SetArgs([]string{"--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("andon clear --json failed: %v", err)
	}
	var res workspace.ClearResult
	if err := json.Unmarshal(jsonOut.Bytes(), &res); err != nil {
		t.Fatalf("invalid clear --json output: %v", err)
	}
	if res.Hooks.Status != workspace.StatusUpdated {
		t.Fatalf("expected hooks StatusUpdated when unrelated hooks remain, got %+v", res.Hooks)
	}

	remainingHooks := string(mustReadFile(t, hooksPath))
	if strings.Contains(remainingHooks, "andon-workflow-gate") {
		t.Fatalf("andon-workflow-gate should have been removed:\n%s", remainingHooks)
	}
	if !strings.Contains(remainingHooks, "my-lint-hook") || !strings.Contains(remainingHooks, "echo lint && true") {
		t.Fatalf("unrelated hook was not preserved:\n%s", remainingHooks)
	}
	if got := string(mustReadFile(t, customSkill)); got != "# Custom Skill\n" {
		t.Fatalf("unrelated custom skill was altered: %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, ".agents", "skills", "andon-manage")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("andon-manage skill should have been removed, err=%v", err)
	}

	// 2. Broken hooks.json aborts BEFORE deleting andon.yaml or skills
	repoBroken := t.TempDir()
	restoreBroken := mockGitAndGH(t, repoBroken, "refs/remotes/origin/main", "main", "")
	defer restoreBroken()

	if err := os.WriteFile(filepath.Join(repoBroken, "andon.yaml"), []byte("branches:\n  dev: dev\n  prod: main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	brokenHooksPath := filepath.Join(repoBroken, ".agents", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(brokenHooksPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brokenHooksPath, []byte(`{broken`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Clear(workspace.ClearOptions{}); err == nil {
		t.Fatal("expected Clear to fail on broken hooks.json")
	}
	if _, err := os.Stat(filepath.Join(repoBroken, "andon.yaml")); err != nil {
		t.Fatalf("broken hooks.json must abort before deleting andon.yaml, err=%v", err)
	}

	// 3. Outside Git repo fails cleanly
	restoreOutside := mockGitAndGH(t, "", "", "", "")
	defer restoreOutside()
	cmdOut := cli.NewClearCommand()
	if err := cmdOut.Execute(); err == nil || !strings.Contains(err.Error(), "Git repository") {
		t.Fatalf("expected git repo error outside repo, got: %v", err)
	}
}
