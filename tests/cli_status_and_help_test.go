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

	recentClaim := time.Now().UTC().Add(-5 * time.Minute)
	staleClaim := time.Now().UTC().Add(-2 * time.Hour)

	issuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 9, "title": "Unlabeled non-managed issue", "body": "ignored", "url": "https://gh/i/9", "state": "OPEN", "labels": labelObjs("bug")},
		{"number": 10, "title": "Close ready issue", "body": validIssueBody("source/close"), "url": "https://gh/i/10", "state": "OPEN", "labels": labelObjs("status::verify", "claim::verify"),
			"comments": []map[string]string{{"body": github.FormatClaimMarker("verify", "verify-w1", "status::verify", recentClaim), "createdAt": recentClaim.Format(time.RFC3339)}}},
		{"number": 20, "title": "Implement feature A", "body": validIssueBody("source/featA"), "url": "https://gh/i/20", "state": "OPEN", "labels": labelObjs("status::implement", "claim::implement"),
			"comments": []map[string]string{{"body": github.FormatClaimMarker("implement", "impl-stale", "status::implement", staleClaim), "createdAt": staleClaim.Format(time.RFC3339)}}},
		{"number": 30, "title": "Needs human recovery", "body": validIssueBody("source/human"), "url": "https://gh/i/30", "state": "OPEN", "labels": labelObjs("status::human")},
		{"number": 40, "title": "Inconsistent verify task", "body": validIssueBody("source/broken"), "url": "https://gh/i/40", "state": "OPEN", "labels": labelObjs("status::verify")},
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
			"ISSUE", "STATUS", "CLAIM", "PR", "REWORK", "DETAIL",
			"#30 Needs human recovery", "status::human", "andon issue recover",
			"#10 Close ready issue", "status::verify", "claim::verify", "#100", "APPROVE + CI green", "passed(1): ci(SUCCESS)",
			"#20 Implement feature A", "status::implement", "claim::implement (stale)",
			"#40 Inconsistent verify task", "requires an open non-Draft PR",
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
		var snap cli.StatusSnapshot
		if err := json.Unmarshal([]byte(out), &snap); err != nil {
			t.Fatalf("failed decoding status JSON into cli.StatusSnapshot: %v\n%s", err, out)
		}
		if snap.TargetBranch != "dev" || snap.ReworkLimit != shared.DefaultReworkLimit || len(snap.Tasks) != 4 {
			t.Fatalf("unexpected status snapshot: %+v", snap)
		}
		if snap.Tasks[0].IssueNumber != 30 || snap.Tasks[0].Status != github.LabelStatusHuman {
			t.Fatalf("expected status::human issue #30 sorted first, got %+v", snap.Tasks[0])
		}
		var foundStale, foundVerify, foundInconsistent bool
		for _, task := range snap.Tasks {
			switch task.IssueNumber {
			case 10:
				foundVerify = true
				if task.Status != github.LabelStatusVerify || task.Claim != github.LabelClaimVerify || task.ClaimWorker != "verify-w1" || task.ClaimStale || !task.Consistent || task.PRNumber != 100 {
					t.Fatalf("unexpected verify task #10: %+v", task)
				}
			case 20:
				foundStale = true
				if !task.ClaimStale || task.Claim != github.LabelClaimImplement {
					t.Fatalf("expected stale claim on #20, got %+v", task)
				}
			case 40:
				foundInconsistent = true
				if task.Consistent {
					t.Fatalf("expected inconsistent verify task #40, got %+v", task)
				}
			}
		}
		if !foundStale || !foundVerify || !foundInconsistent {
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
		if _, _, err := runRootCLI([]string{"status", "--claim-timeout", "0s"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-status] --claim-timeout must be > 0") {
			t.Fatalf("expected claim-timeout validation error, got: %v", err)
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
		"pipeline": {"status", "loop", "issue", "pr", "worktree"},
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

	// Removed commands `auto` and `task` must not be registered.
	for _, removed := range []string{"auto", "task"} {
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
	if payload["dryRun"] != true || payload["role"] != "implement" || payload["targetStatus"] != github.LabelStatusImplement {
		t.Fatalf("unexpected loop --dry-run payload: %+v", payload)
	}
}
