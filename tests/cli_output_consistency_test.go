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

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func TestCLI_LoopWriterIsolationAndDryRunJSON(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	issuesJSON := marshalTestJSON(t, []map[string]any{
		{
			"number": 42,
			"title":  "Test Issue",
			"body":   "```yaml\nscope: [source/cli/loop.go]\ninvariants: [stateless]\nnon_goals: [none]\nacceptance: [passes]\n```\n",
			"url":    "https://github.com/TestOwner/Repo/issues/42",
			"state":  "OPEN",
			"labels": []map[string]string{{"name": github.LabelTaskImplement}, {"name": github.LabelStatusTodo}},
		},
	})

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue list"):
			return issuesJSON, "", nil
		case strings.HasPrefix(cmdStr, "gh pr list"):
			return "[]", "", nil
		default:
			return "", "", errors.New("unexpected command: " + cmdStr)
		}
	})
	defer restore()

	var cliOut, cliErr bytes.Buffer
	cmd := cli.NewLoopCommand()
	cmd.SetOut(&cliOut)
	cmd.SetErr(&cliErr)
	cmd.SetArgs([]string{"implement", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cli loop implement --dry-run failed: %v", err)
	}
	if cliErr.Len() != 0 {
		t.Fatalf("expected empty stderr on loop --dry-run, got: %q", cliErr.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(cliOut.Bytes(), &payload); err != nil {
		t.Fatalf("expected valid JSON on cmd.OutOrStdout(), got %q: %v", cliOut.String(), err)
	}
	if payload["dryRun"] != true || payload["role"] != "implement" || payload["targetTask"] != github.LabelTaskImplement {
		t.Fatalf("unexpected loop dry-run payload: %+v", payload)
	}
	cands, _ := payload["candidates"].([]any)
	if len(cands) != 1 || int(cands[0].(float64)) != 42 {
		t.Fatalf("expected candidate #42, got %+v", payload["candidates"])
	}
}

func TestCLI_WorktreeWriterIsolationAndJSON(t *testing.T) {
	mainRoot, _ := setupTestRepo(t)
	subWT := t.TempDir()
	cfgRaw, err := os.ReadFile(filepath.Join(mainRoot, "andon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subWT, "andon.yaml"), cfgRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainRoot, "backend", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(subWT, "backend"), 0o755); err != nil {
		t.Fatal(err)
	}

	origWD, _ := os.Getwd()
	if err := os.Chdir(subWT); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return subWT, "", nil
		case cmdStr == "git worktree list --porcelain":
			return "worktree " + mainRoot + "\nHEAD 1111\n\nworktree " + subWT + "\nHEAD 2222\n", "", nil
		case name == "cp":
			return "", "reflink unsupported", errors.New("exit 1")
		default:
			return "", "", nil
		}
	})
	defer restore()

	var outBuf, errBuf bytes.Buffer
	cmd := cli.NewWorktreeCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"setup", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("worktree setup --json failed: %v", err)
	}

	var payload struct {
		DryRun      bool     `json:"dryRun"`
		SkippedMain bool     `json:"skippedMain"`
		Planned     []string `json:"planned"`
		Cloned      []string `json:"cloned"`
		Warnings    []string `json:"warnings"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &payload); err != nil {
		t.Fatalf("expected valid JSON on cmd.OutOrStdout(), got %q: %v", outBuf.String(), err)
	}
	if payload.DryRun || payload.SkippedMain {
		t.Fatalf("unexpected dryRun/skippedMain flags: %+v", payload)
	}
	if len(payload.Planned) != 1 || payload.Planned[0] != "backend/node_modules" {
		t.Fatalf("unexpected planned list: %+v", payload.Planned)
	}
	if len(payload.Warnings) != 1 || !strings.Contains(errBuf.String(), "[andon-worktree][warn]") {
		t.Fatalf("expected warning in JSON and injected stderr, payload=%+v stderr=%q", payload, errBuf.String())
	}
}

func TestCLI_InitAndSkillJSONInNormalAndDryRunModes(t *testing.T) {
	repoDir := t.TempDir()
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoDir, "", nil
		case cmdStr == "git symbolic-ref --short refs/remotes/origin/HEAD":
			return "origin/main", "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	origWD, _ := os.Getwd()
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// `andon init --json` in normal (non-dry-run) mode
	var initOut bytes.Buffer
	initCmd := cli.NewInitCommand()
	initCmd.SetOut(&initOut)
	initCmd.SetErr(&bytes.Buffer{})
	initCmd.SetArgs([]string{"--json"})
	if err := initCmd.Execute(); err != nil {
		t.Fatalf("init --json failed: %v", err)
	}
	var initRes workspace.OnboardResult
	if err := json.Unmarshal(initOut.Bytes(), &initRes); err != nil {
		t.Fatalf("expected valid JSON from init --json, got %q: %v", initOut.String(), err)
	}
	if initRes.DryRun || initRes.Config.Status != workspace.StatusCreated {
		t.Fatalf("unexpected init --json result: %+v", initRes)
	}

	// `andon skill install --json` in normal mode
	var installOut bytes.Buffer
	installCmd := cli.NewSkillCommand()
	installCmd.SetOut(&installOut)
	installCmd.SetErr(&bytes.Buffer{})
	installCmd.SetArgs([]string{"install", "--force", "--json"})
	if err := installCmd.Execute(); err != nil {
		t.Fatalf("skill install --json failed: %v", err)
	}
	var installRes workspace.SkillInstallResult
	if err := json.Unmarshal(installOut.Bytes(), &installRes); err != nil {
		t.Fatalf("expected valid JSON from skill install --json, got %q: %v", installOut.String(), err)
	}
	if installRes.DryRun || len(installRes.Items) != 3 {
		t.Fatalf("unexpected skill install --json result: %+v", installRes)
	}

	// `andon skill uninstall --json` in normal mode
	var uninstallOut bytes.Buffer
	uninstallCmd := cli.NewSkillCommand()
	uninstallCmd.SetOut(&uninstallOut)
	uninstallCmd.SetErr(&bytes.Buffer{})
	uninstallCmd.SetArgs([]string{"uninstall", "--json"})
	if err := uninstallCmd.Execute(); err != nil {
		t.Fatalf("skill uninstall --json failed: %v", err)
	}
	var uninstallRes workspace.SkillUninstallResult
	if err := json.Unmarshal(uninstallOut.Bytes(), &uninstallRes); err != nil {
		t.Fatalf("expected valid JSON from skill uninstall --json, got %q: %v", uninstallOut.String(), err)
	}
	if uninstallRes.DryRun || len(uninstallRes.Items) != 3 {
		t.Fatalf("unexpected skill uninstall --json result: %+v", uninstallRes)
	}
}

func TestCLI_SilenceUsageAndWorkspaceCompletion(t *testing.T) {
	nonRepo := t.TempDir()
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return "", "not a git repository", errors.New("exit 128")
		}
		return "", "", nil
	})
	defer restore()

	origWD, _ := os.Getwd()
	if err := os.Chdir(nonRepo); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	cases := []struct {
		name string
		cmd  *cobra.Command
		args []string
	}{
		{"loop", cli.NewLoopCommand(), []string{"implement", "--once"}},
		{"status", cli.NewStatusCommand(), []string{}},
		{"init", cli.NewInitCommand(), []string{}},
		{"skill install", cli.NewSkillCommand(), []string{"install"}},
		{"worktree setup", cli.NewWorktreeCommand(), []string{"setup"}},
		{"update", cli.NewUpdateCommand(), []string{"--cli-only", "--skills-only"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			tc.cmd.SetOut(&outBuf)
			tc.cmd.SetErr(&errBuf)
			tc.cmd.SetArgs(tc.args)
			err := tc.cmd.Execute()
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			combined := outBuf.String() + errBuf.String()
			if strings.Contains(combined, "Usage:") {
				t.Fatalf("SilenceUsage must suppress Usage block on error for %s, got: %q", tc.name, combined)
			}
		})
	}

	// Verify role completion on `andon loop`
	var compOut bytes.Buffer
	loopCmd := cli.NewLoopCommand()
	loopCmd.SetOut(&compOut)
	loopCmd.SetErr(&bytes.Buffer{})
	loopCmd.SetArgs([]string{"__complete", ""})
	if err := loopCmd.Execute(); err != nil {
		t.Fatalf("__complete failed: %v", err)
	}
	for _, role := range []string{"design", "implement", "verify"} {
		if !strings.Contains(compOut.String(), role) {
			t.Fatalf("expected %q in loop completion output, got: %q", role, compOut.String())
		}
	}
}

func TestCLI_DoctorAndUpdateNOCOLORAndSemanticColors(t *testing.T) {
	doc := &workspace.DoctorReport{
		RepoRoot: "/tmp/repo",
		Checks: []workspace.CheckItem{
			{Name: "git", Status: workspace.CheckOK, Message: "ok"},
			{Name: "hooks", Status: workspace.CheckWarn, Message: "warn"},
			{Name: "config", Status: workspace.CheckFail, Message: "fail"},
			{Name: "skills", Status: workspace.CheckSkip, Message: "skip"},
		},
		Summary: workspace.DoctorSummary{OK: 1, Warn: 1, Fail: 1, Skip: 1},
	}

	plainDoc := doc.FormatText()
	if strings.Contains(plainDoc, "\033[") {
		t.Fatalf("DoctorReport.FormatText() must not emit ANSI escapes, got: %q", plainDoc)
	}
	if doc.FormatTextWithColor(false) != plainDoc {
		t.Fatalf("FormatTextWithColor(false) must match FormatText()")
	}
	colorDoc := doc.FormatTextWithColor(true)
	if !strings.Contains(colorDoc, "\033[32m[OK  ]\033[0m") ||
		!strings.Contains(colorDoc, "\033[33m[WARN]\033[0m") ||
		!strings.Contains(colorDoc, "\033[31m[FAIL]\033[0m") {
		t.Fatalf("expected semantic ANSI status colors in DoctorReport.FormatTextWithColor(true), got: %q", colorDoc)
	}

	upd := &workspace.UpdateReport{
		DryRun:       true,
		CLIStatus:    "would-update",
		CLIDetail:    "would download v1.0.0",
		SkillsStatus: "unchanged",
		SkillsDetail: "all 3 match",
	}
	plainUpd := upd.FormatText()
	if strings.Contains(plainUpd, "\033[") {
		t.Fatalf("UpdateReport.FormatText() must not emit ANSI escapes, got: %q", plainUpd)
	}
	colorUpd := upd.FormatTextWithColor(true)
	if !strings.Contains(colorUpd, "\033[33m") || !strings.Contains(colorUpd, "\033[32m") {
		t.Fatalf("expected semantic ANSI status colors in UpdateReport.FormatTextWithColor(true), got: %q", colorUpd)
	}

	// Non-TTY buffer + NO_COLOR=1 via CLI commands must emit zero ANSI escapes
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return "", "not a git repository", errors.New("exit 128")
		}
		if name == "gh" {
			return "", "not logged in", errors.New("exit 1")
		}
		return "", "", nil
	})
	defer restore()

	t.Setenv("NO_COLOR", "1")
	var docOut bytes.Buffer
	docCmd := cli.NewDoctorCommand()
	docCmd.SetOut(&docOut)
	docCmd.SetErr(&bytes.Buffer{})
	_ = docCmd.Execute()
	if strings.Contains(docOut.String(), "\033[") {
		t.Fatalf("andon doctor with NO_COLOR/non-TTY must emit zero ANSI escapes, got: %q", docOut.String())
	}
}

func marshalTestJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
