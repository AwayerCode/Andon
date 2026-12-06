package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

func runRootCLI(args []string, stdin string) (string, string, error) {
	root := cli.NewRootCommand()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return outBuf.String(), errBuf.String(), err
}

func TestCLIStatus_TextEmptyAndJSON(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	validIssueBody := func(scope string) string {
		return "```yaml\nscope: [" + scope + "]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\nDetails"
	}
	prBody := func(issueNum string) string {
		return "```yaml\nissue: \"#" + issueNum + "\"\ndeviations: none\nevidence: [make test]\n```\nPR body"
	}
	labelObjs := func(names ...string) []map[string]string {
		out := make([]map[string]string, 0, len(names))
		for _, n := range names {
			out = append(out, map[string]string{"name": n})
		}
		return out
	}

	issuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 9, "title": "Unlabeled non-pipeline issue", "body": "ignored", "url": "https://gh/i/9", "state": "OPEN", "labels": labelObjs("bug")},
		{"number": 10, "title": "Close ready issue", "body": validIssueBody("source/close"), "url": "https://gh/i/10", "state": "OPEN", "labels": labelObjs("task::in-progress", "stage::verify::pending")},
		{"number": 20, "title": "Implement feature A", "body": validIssueBody("source/featA"), "url": "https://gh/i/20", "state": "OPEN", "labels": labelObjs("task::ready", "stage::implement::pending")},
		{"number": 21, "title": "Conflicting feature", "body": validIssueBody("source/featA/sub.go"), "url": "https://gh/i/21", "state": "OPEN", "labels": labelObjs("task::ready", "stage::implement::pending")},
		{"number": 30, "title": "Drifted design task", "body": validIssueBody("source/drift"), "url": "https://gh/i/30", "state": "OPEN", "labels": labelObjs("task::ready", "stage::design::pending")},
	})
	prsJSON, _ := json.Marshal([]map[string]any{
		{
			"number": 100, "title": "PR 100", "body": prBody("10"), "url": "https://gh/p/100", "state": "OPEN",
			"isDraft": false, "baseRefName": "dev", "headRefName": "andon/issue-10", "headRefOid": "aaaa1111",
			"reviewDecision": "APPROVED",
			"reviews":        []map[string]any{{"state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "commit": map[string]string{"oid": "aaaa1111"}}},
			"statusCheckRollup": []map[string]any{{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}},
		},
	})

	t.Run("text_table_and_conflicts", func(t *testing.T) {
		restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
			if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
				return repoRoot, "", nil
			}
			if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
				return string(issuesJSON), "", nil
			}
			if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
				return string(prsJSON), "", nil
			}
			return "", "", errors.New("unexpected command (zero writes allowed): " + name + " " + strings.Join(args, " "))
		})
		defer restore()

		out, _, err := runRootCLI([]string{"status"}, "")
		if err != nil {
			t.Fatalf("andon status failed: %v", err)
		}
		wantHeader := "Andon Status · " + filepath.Base(repoRoot) + " (dev)"
		for _, want := range []string{
			wantHeader,
			"ISSUE", "STATE", "STAGE", "PR", "SCOPE", "DETAIL",
			"#10 Close ready issue", "in-progress", "verify", "#100", "APPROVE + CI green", "passed(1): ci(SUCCESS)",
			"#20 Implement feature A", "ready", "implement", "source/featA",
			"#21 Conflicting feature", "source/featA/sub.go", "ready to implement",
			"#30 Drifted design task", "design", "[-> stage::design::error]",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("status output missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "conflict:#20") {
			t.Fatalf("overlapping scopes must no longer trigger pessimistic conflict locks:\n%s", out)
		}
		if strings.Contains(out, "#9 Unlabeled") {
			t.Fatalf("unlabeled issue #9 must not appear in status output:\n%s", out)
		}
		if strings.Contains(out, "\x1b[") {
			t.Fatalf("expected non-TTY status output without ANSI escapes, got:\n%s", out)
		}
	})

	t.Run("json_output", func(t *testing.T) {
		restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
			if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
				return repoRoot, "", nil
			}
			if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
				return string(issuesJSON), "", nil
			}
			if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
				return string(prsJSON), "", nil
			}
			return "", "", errors.New("unexpected command (zero writes allowed): " + name + " " + strings.Join(args, " "))
		})
		defer restore()

		out, _, err := runRootCLI([]string{"status", "--json"}, "")
		if err != nil {
			t.Fatalf("andon status --json failed: %v", err)
		}
		var snap pipeline.Snapshot
		if err := json.Unmarshal([]byte(out), &snap); err != nil {
			t.Fatalf("failed decoding status JSON into pipeline.Snapshot: %v\n%s", err, out)
		}
		if snap.TargetBranch != "dev" || len(snap.Tasks) != 4 {
			t.Fatalf("unexpected status snapshot: %+v", snap)
		}
		if snap.Tasks[0].IssueNumber != 10 || snap.Tasks[0].State != pipeline.StateInProgress || snap.Tasks[0].Stage != pipeline.StageVerify || snap.Tasks[0].WorkKind != pipeline.WorkVerifyCloseout {
			t.Fatalf("unexpected top-priority task: %+v", snap.Tasks[0])
		}
		var foundDrift bool
		for _, task := range snap.Tasks {
			if task.IssueNumber == 30 {
				foundDrift = true
				if task.PendingAction != pipeline.PendingActionError || task.Stage != pipeline.StageDesign {
					t.Fatalf("expected #30 flagged PendingActionError without rewriting stage, got %+v", task)
				}
			}
		}
		if !foundDrift {
			t.Fatalf("missing drifted task #30 in JSON snapshot: %+v", snap.Tasks)
		}
	})

	t.Run("empty_state", func(t *testing.T) {
		restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
			if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
				return repoRoot, "", nil
			}
			if name == "gh" && len(args) >= 2 && (args[0] == "issue" || args[0] == "pr") && args[1] == "list" {
				return "[]", "", nil
			}
			return "", "", errors.New("unexpected command: " + name)
		})
		defer restore()

		out, _, err := runRootCLI([]string{"status"}, "")
		if err != nil {
			t.Fatalf("andon status empty failed: %v", err)
		}
		if !strings.Contains(out, "No open task issues.") {
			t.Fatalf("expected empty-state message, got:\n%s", out)
		}
	})

	t.Run("invalid_max_rounds", func(t *testing.T) {
		_, _, err := runRootCLI([]string{"status", "--max-rounds", "0"}, "")
		if err == nil || !strings.Contains(err.Error(), "[andon-status] --max-rounds must be >= 1") {
			t.Fatalf("expected max-rounds validation error, got: %v", err)
		}
	})
}

func TestCLI_VersionFlagsAndGroupedHelp(t *testing.T) {
	verOut, _, err := runRootCLI([]string{"version"}, "")
	if err != nil {
		t.Fatalf("andon version failed: %v", err)
	}
	longOut, _, err := runRootCLI([]string{"--version"}, "")
	if err != nil {
		t.Fatalf("andon --version failed: %v", err)
	}
	shortOut, _, err := runRootCLI([]string{"-v"}, "")
	if err != nil {
		t.Fatalf("andon -v failed: %v", err)
	}

	want := shared.BuildInfo().String() + "\n"
	if verOut != want || longOut != want || shortOut != want {
		t.Fatalf("version mismatch:\nwant=%q\nversion=%q\n--version=%q\n-v=%q", want, verOut, longOut, shortOut)
	}

	helpOut, _, err := runRootCLI([]string{"--help"}, "")
	if err != nil {
		t.Fatalf("andon --help failed: %v", err)
	}
	for _, section := range []string{
		"Examples:",
		"Pipeline Operations:",
		"Onboarding & Maintenance:",
		"Internal & Utilities:",
	} {
		if !strings.Contains(helpOut, section) {
			t.Fatalf("help output missing section %q:\n%s", section, helpOut)
		}
	}

	root := cli.NewRootCommand()
	expectedGroups := map[string][]string{
		"pipeline": {"status", "auto", "issue", "pr", "task", "worktree"},
		"setup":    {"init", "doctor", "update", "skill", "version"},
		"internal": {"guide", "hook"},
	}
	for groupID, names := range expectedGroups {
		for _, name := range names {
			sub, _, findErr := root.Find([]string{name})
			if findErr != nil || sub == nil {
				t.Fatalf("missing command %q: %v", name, findErr)
			}
			if sub.GroupID != groupID {
				t.Fatalf("command %q GroupID = %q, want %q", name, sub.GroupID, groupID)
			}
		}
	}

	guideCmd, _, err := root.Find([]string{"guide"})
	if err != nil || guideCmd == nil || guideCmd.ValidArgsFunction == nil {
		t.Fatalf("expected guide command with ValidArgsFunction, err=%v", err)
	}
	completions, directive := guideCmd.ValidArgsFunction(guideCmd, nil, "")
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Fatalf("unexpected directive: %v", directive)
	}
	if len(completions) != len(shared.ManagedSkillRoles) {
		t.Fatalf("guide completions = %v, want %v", completions, shared.ManagedSkillRoles)
	}
	for i, role := range shared.ManagedSkillRoles {
		if completions[i] != role {
			t.Fatalf("completion[%d] = %q, want %q", i, completions[i], role)
		}
	}
	if second, _ := guideCmd.ValidArgsFunction(guideCmd, []string{"verify"}, ""); len(second) != 0 {
		t.Fatalf("expected no completions for second arg, got %v", second)
	}
}

func TestCLI_AutoNonTTYGuardAndDryRunRegression(t *testing.T) {
	_, _, err := runRootCLI([]string{"auto"}, "")
	if err == nil {
		t.Fatal("expected non-TTY error from `andon auto`, got nil")
	}
	wantErr := "[andon-auto] interactive TUI requires a TTY; use 'andon status' for a read-only summary or 'andon auto --dry-run' for JSON"
	if err.Error() != wantErr {
		t.Fatalf("unexpected non-TTY error:\ngot:  %q\nwant: %q", err.Error(), wantErr)
	}

	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && (args[0] == "issue" || args[0] == "pr") && args[1] == "list" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restore()

	out, _, err := runRootCLI([]string{"auto", "--dry-run"}, "")
	if err != nil {
		t.Fatalf("andon auto --dry-run failed in non-TTY: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("failed decoding auto --dry-run JSON: %v\n%s", err, out)
	}
	if dryRun, ok := payload["dryRun"].(bool); !ok || !dryRun {
		t.Fatalf("expected dryRun=true in payload, got %+v", payload)
	}
}
