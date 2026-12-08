package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/github"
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

	blockTime := time.Now().UTC().Add(-10 * time.Minute)

	issuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 9, "title": "Unlabeled non-managed issue", "body": "ignored", "url": "https://gh/i/9", "state": "OPEN", "labels": labelObjs("bug")},
		{"number": 10, "title": "Close ready issue", "body": validIssueBody("source/close"), "url": "https://gh/i/10", "state": "OPEN", "labels": labelObjs("task::verify", "status::in-progress")},
		{"number": 20, "title": "Implement feature A", "body": validIssueBody("source/featA"), "url": "https://gh/i/20", "state": "OPEN", "labels": labelObjs("task::implement", "status::todo")},
		{"number": 30, "title": "Needs human unblock", "body": validIssueBody("source/block"), "url": "https://gh/i/30", "state": "OPEN", "labels": labelObjs("task::implement", "status::block"),
			"comments": []map[string]string{{"body": github.FormatBlockComment(github.LabelTaskImplement, "reached rework limit", blockTime), "createdAt": blockTime.Format(time.RFC3339)}}},
		{"number": 40, "title": "Inconsistent verify task", "body": validIssueBody("source/broken"), "url": "https://gh/i/40", "state": "OPEN", "labels": labelObjs("task::verify", "status::todo")},
		{"number": 50, "title": "Design done waiting", "body": validIssueBody("source/design"), "url": "https://gh/i/50", "state": "OPEN", "labels": labelObjs("task::design", "status::done")},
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

	t.Run("text_table_and_data_columns", func(t *testing.T) {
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
			"ISSUE", "TASK", "STATUS", "PR", "REWORK", "DETAIL",
			"#30 Needs human unblock", "task::implement", "status::block", "reached rework limit", "andon issue unblock",
			"#10 Close ready issue", "task::verify", "status::in-progress", "#100", "APPROVE + CI green", "passed(1): ci(SUCCESS)",
			"#20 Implement feature A", "task::implement", "status::todo",
			"#40 Inconsistent verify task", "requires an open non-Draft PR",
			"#50 Design done waiting", "task::design", "status::done",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("status output missing %q:\n%s", want, out)
			}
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
		if strings.Contains(out, "claimTimeout") {
			t.Fatalf("status JSON must not include claimTimeout:\n%s", out)
		}
		var snap cli.StatusSnapshot
		if err := json.Unmarshal([]byte(out), &snap); err != nil {
			t.Fatalf("failed decoding status JSON into cli.StatusSnapshot: %v\n%s", err, out)
		}
		if snap.TargetBranch != "dev" || snap.ReworkLimit != shared.DefaultReworkLimit || len(snap.Tasks) != 5 {
			t.Fatalf("unexpected status snapshot: %+v", snap)
		}
		if snap.Tasks[0].IssueNumber != 30 && snap.Tasks[0].IssueNumber != 40 {
			t.Fatalf("expected blocked/inconsistent issues sorted first, got %+v", snap.Tasks[0])
		}
		var foundBlocked, foundVerify, foundTodo, foundInconsistent, foundDesignDone bool
		for _, task := range snap.Tasks {
			switch task.IssueNumber {
			case 10:
				foundVerify = true
				if task.Task != github.LabelTaskVerify || task.Status != github.LabelStatusInProgress || !task.Consistent || task.PRNumber != 100 {
					t.Fatalf("unexpected verify task #10: %+v", task)
				}
			case 20:
				foundTodo = true
				if task.Task != github.LabelTaskImplement || task.Status != github.LabelStatusTodo || !task.Consistent {
					t.Fatalf("unexpected implement todo task #20: %+v", task)
				}
			case 30:
				foundBlocked = true
				if task.Task != github.LabelTaskImplement || task.Status != github.LabelStatusBlock || !task.Blocked || task.BlockReason != "reached rework limit" {
					t.Fatalf("unexpected blocked task #30: %+v", task)
				}
			case 40:
				foundInconsistent = true
				if task.Consistent || !task.Blocked {
					t.Fatalf("expected inconsistent verify task #40, got %+v", task)
				}
			case 50:
				foundDesignDone = true
				if task.Task != github.LabelTaskDesign || task.Status != github.LabelStatusDone || !task.Consistent {
					t.Fatalf("unexpected design done task #50: %+v", task)
				}
			}
		}
		if !foundBlocked || !foundVerify || !foundTodo || !foundInconsistent || !foundDesignDone {
			t.Fatalf("missing expected tasks in JSON snapshot: %+v", snap.Tasks)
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

	t.Run("invalid_flags", func(t *testing.T) {
		if _, _, err := runRootCLI([]string{"status", "--rework-limit", "0"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-status] --rework-limit must be >= 1") {
			t.Fatalf("expected rework-limit validation error, got: %v", err)
		}
		if _, _, err := runRootCLI([]string{"status", "--claim-timeout", "10m"}, ""); err == nil || !strings.Contains(err.Error(), "unknown flag: --claim-timeout") {
			t.Fatalf("expected removed --claim-timeout flag to fail as unknown flag, got: %v", err)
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
		"pipeline": {"auto", "status", "board", "loop", "design", "issue", "pr", "worktree"},
		"setup":    {"init", "setup", "clear", "doctor", "update", "skill", "version"},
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

	// Removed command `task` must not be registered (`auto` is restored in pipeline group).
	for _, removed := range []string{"task"} {
		if _, _, err := runRootCLI([]string{removed}, ""); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("expected removed command %q to fail as unknown command, got: %v", removed, err)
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

func TestCLI_LoopValidationAndDryRun(t *testing.T) {
	if _, _, err := runRootCLI([]string{"loop", "bogus"}, ""); err == nil || !strings.Contains(err.Error(), "invalid role") {
		t.Fatalf("expected invalid role error from `andon loop bogus`, got: %v", err)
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

	out, _, err := runRootCLI([]string{"loop", "implement", "--dry-run"}, "")
	if err != nil {
		t.Fatalf("andon loop implement --dry-run failed: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("failed decoding loop --dry-run JSON: %v\n%s", err, out)
	}
	if payload["dryRun"] != true || payload["role"] != "implement" || payload["targetTask"] != github.LabelTaskImplement {
		t.Fatalf("unexpected loop --dry-run payload: %+v", payload)
	}
}
