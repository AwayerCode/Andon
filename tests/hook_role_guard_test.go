package tests

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/workspace"
)

func makeToolPayload(toolName string, args map[string]any, cwd string) hook.Payload {
	return hook.Payload{
		Cwd: cwd,
		ToolCall: &hook.ToolCall{
			Name: toolName,
			Args: args,
		},
	}
}

func makeCwdRunCmd(cmdLine, cwd string) hook.Payload {
	return makeToolPayload("run_command", map[string]any{"CommandLine": cmdLine}, cwd)
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestDetectRole_ExplicitEnvAndFailClosed(t *testing.T) {
	// Even a real .git/HEAD worktree directory must NOT influence role detection.
	tmpDir := t.TempDir()
	wtDir := filepath.Join(tmpDir, "andon-worktrees", "issue-54")
	if err := os.MkdirAll(filepath.Join(wtDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git", "HEAD"), []byte("ref: refs/heads/feat/issue-54\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		envVal string
		cwd    string
		want   hook.Role
	}{
		{"unset resolves to operator", "", "/Users/dev/repo", hook.RoleOperator},
		{"whitespace resolves to operator", "   \t\n ", wtDir, hook.RoleOperator},
		{"worktree cwd with branch HEAD still resolves to operator when unset", "", wtDir, hook.RoleOperator},
		{"design lowercase", "design", wtDir, hook.RoleDesign},
		{"design uppercase with padding", "  DESIGN \t", "/Users/dev/repo", hook.RoleDesign},
		{"implement lowercase", "implement", "/Users/dev/repo", hook.RoleImplement},
		{"implement mixed case", " Implement ", "/Users/dev/repo", hook.RoleImplement},
		{"verify alias resolves to verify-readonly", "verify", wtDir, hook.RoleVerifyReadonly},
		{"verify uppercase resolves to verify-readonly", " VERIFY ", wtDir, hook.RoleVerifyReadonly},
		{"verify-readonly explicit", "verify-readonly", wtDir, hook.RoleVerifyReadonly},
		{"verify-isolated explicit", "verify-isolated", "/Users/dev/repo", hook.RoleVerifyIsolated},
		{"verify-isolated mixed case", "  Verify-Isolated ", "/Users/dev/repo", hook.RoleVerifyIsolated},
		// Unknown non-empty values must fail closed to least-privilege RoleVerifyReadonly.
		{"unknown role fails closed", "unknown-role", wtDir, hook.RoleVerifyReadonly},
		{"legacy coordinator value fails closed", "coordinator", wtDir, hook.RoleVerifyReadonly},
		{"explicit operator string fails closed", "operator", wtDir, hook.RoleVerifyReadonly},
		{"admin string fails closed", "admin", wtDir, hook.RoleVerifyReadonly},
		{"legacy review alias fails closed", "review", wtDir, hook.RoleVerifyReadonly},
		{"garbage value fails closed", "implement;rm -rf /", wtDir, hook.RoleVerifyReadonly},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hook.EnvAndonRole, tc.envVal)
			if got := hook.DetectRole(hook.Payload{Cwd: tc.cwd}); got != tc.want {
				t.Fatalf("ANDON_ROLE=%q cwd=%q: DetectRole() = %q, want %q", tc.envVal, tc.cwd, got, tc.want)
			}
			if got := hook.ParseRole(tc.envVal); got != tc.want {
				t.Fatalf("ParseRole(%q) = %q, want %q", tc.envVal, got, tc.want)
			}
		})
	}
}

func TestHookRoleGuard_RoleMatrix(t *testing.T) {
	tmpDir := t.TempDir()
	repoRoot := filepath.Join(tmpDir, "repo")
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	outsideTmp := t.TempDir()

	type checkCase struct {
		name     string
		toolName string
		cmdLine  string
		path     string
		want     string
	}

	runMatrix := func(t *testing.T, label, envRole, envIssue string, cases []checkCase) {
		t.Helper()
		t.Run(label, func(t *testing.T) {
			t.Setenv(hook.EnvAndonRole, envRole)
			t.Setenv(hook.EnvAndonIssue, envIssue)
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					var p hook.Payload
					if tc.toolName == "run_command" {
						p = makeCwdRunCmd(tc.cmdLine, repoRoot)
					} else {
						target := tc.path
						if target == "" {
							target = filepath.Join(repoRoot, "a.go")
						}
						p = makeToolPayload(tc.toolName, map[string]any{"Path": target}, repoRoot)
					}
					got := hook.Evaluate(p, hook.DefaultExemptLabels)
					if got.Decision != tc.want {
						t.Fatalf("role=%s tool=%s cmd=%q: got %q (%q), want %q", label, tc.toolName, tc.cmdLine, got.Decision, got.Reason, tc.want)
					}
					if tc.want == "allow" && got.Reason != "" {
						t.Fatalf("expected empty reason for allow, got %q", got.Reason)
					}
				})
			}
		})
	}

	// 1. RoleDesign
	designCases := []checkCase{
		{"deny edit_file inside repo", "edit_file", "", "", "deny"},
		{"deny write_file inside repo", "write_file", "", "", "deny"},
		{"allow write_file in temp dir", "write_file", "", filepath.Join(outsideTmp, "issue-67.md"), "allow"},
		{"allow read_file inside repo", "read_file", "", "", "allow"},
		{"deny git commit", "run_command", "git commit -m 'wip'", "", "deny"},
		{"deny git checkout", "run_command", "git checkout -b feat/x", "", "deny"},
		{"deny git switch", "run_command", "git switch dev", "", "deny"},
		{"deny git reset", "run_command", "git reset --hard", "", "deny"},
		{"deny git push", "run_command", "git push origin dev", "", "deny"},
		{"allow git status", "run_command", "git status", "", "allow"},
		{"allow git diff", "run_command", "git diff HEAD~1", "", "allow"},
		{"allow git fetch", "run_command", "git fetch origin dev", "", "allow"},
		{"allow andon issue update", "run_command", "andon issue update 67 --body-file /tmp/issue-67.md", "", "allow"},
		{"allow andon status", "run_command", "andon status --json", "", "allow"},
		{"allow andon doctor", "run_command", "andon doctor --json", "", "allow"},
		{"allow andon loop --dry-run", "run_command", "andon loop design --dry-run", "", "allow"},
		{"allow andon loop --help", "run_command", "andon loop design --help", "", "allow"},
		{"deny andon loop", "run_command", "andon loop implement --once", "", "deny"},
		{"deny andon loop --claim-timeout --dry-run spoof", "run_command", "andon loop implement --claim-timeout --dry-run", "", "deny"},
		{"deny andon issue unblock", "run_command", "andon issue unblock 67", "", "deny"},
		{"deny andon issue recover", "run_command", "andon issue recover 67 --to status::implement", "", "deny"},
		{"deny andon pr create", "run_command", "andon pr create --title x --body-file /tmp/p.md", "", "deny"},
		{"deny andon pr close", "run_command", "andon pr close 67 88", "", "deny"},
		{"deny andon pr close --force", "run_command", "andon pr close 67 88 --force", "", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "", "deny"},
		{"deny andon worktree setup", "run_command", "andon worktree setup", "", "deny"},
		{"deny andon init", "run_command", "andon init", "", "deny"},
		{"deny andon setup", "run_command", "andon setup", "", "deny"},
		{"deny andon clear", "run_command", "andon clear", "", "deny"},
		{"deny andon update", "run_command", "andon update", "", "deny"},
		{"deny andon skill install", "run_command", "andon skill install", "", "deny"},
		{"deny gh pr create even with exempt label", "run_command", "gh pr create --title x --label exempt:trivial", "", "deny"},
		{"deny gh pr checkout", "run_command", "gh pr checkout 88", "", "deny"},
		{"deny gh pr review", "run_command", "gh pr review 88 --comment -b ok", "", "deny"},
		{"deny gh pr merge", "run_command", "gh pr merge 88 --squash", "", "deny"},
	}
	runMatrix(t, "design", "design", "67", designCases)

	// 2. RoleImplement
	implementCases := []checkCase{
		{"allow edit_file", "edit_file", "", "", "allow"},
		{"allow write_file", "write_file", "", "", "allow"},
		{"allow git commit", "run_command", "git commit -m 'feat: implement'", "", "allow"},
		{"allow andon pr create", "run_command", "andon pr create --title feat --body-file /tmp/pr.md", "", "allow"},
		{"allow andon worktree setup", "run_command", "andon worktree setup", "", "allow"},
		{"deny gh pr review", "run_command", "gh pr review 88 --approve --body-file /tmp/r.md", "", "deny"},
		{"deny andon pr close", "run_command", "andon pr close 54 88", "", "deny"},
		{"deny andon pr close --force (deny beats force_ask)", "run_command", "andon pr close 54 88 --force", "", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "", "deny"},
		{"deny andon issue unblock", "run_command", "andon issue unblock 54", "", "deny"},
		{"deny andon issue recover", "run_command", "andon issue recover 54 --to status::implement", "", "deny"},
		{"deny andon loop", "run_command", "andon loop verify --once", "", "deny"},
		{"deny andon auto", "run_command", "andon auto", "", "deny"},
		{"deny andon task verify", "run_command", "andon task verify 54 88", "", "deny"},
		{"deny andon init", "run_command", "andon init", "", "deny"},
		{"deny andon setup", "run_command", "andon setup", "", "deny"},
		{"deny andon clear", "run_command", "andon clear", "", "deny"},
		{"deny andon update", "run_command", "andon update", "", "deny"},
		{"deny andon skill uninstall", "run_command", "andon skill uninstall", "", "deny"},
	}
	runMatrix(t, "implement", "implement", "54", implementCases)

	// 3. RoleVerifyReadonly (verify, verify-readonly, and unknown fail-closed)
	readonlyCases := []checkCase{
		{"deny edit_file inside repo", "edit_file", "", "", "deny"},
		{"deny write_file inside repo", "write_file", "", "", "deny"},
		{"allow write_file in temp dir for review body", "write_file", "", filepath.Join(outsideTmp, "review.md"), "allow"},
		{"allow read_file", "read_file", "", "", "allow"},
		{"deny git checkout", "run_command", "git checkout dev", "", "deny"},
		{"deny git -C checkout", "run_command", "git -C /tmp/wt checkout dev", "", "deny"},
		{"deny git switch", "run_command", "git switch -c probe", "", "deny"},
		{"deny git reset", "run_command", "git reset --hard HEAD", "", "deny"},
		{"deny git clean", "run_command", "git clean -fd", "", "deny"},
		{"deny git commit", "run_command", "git commit -m 'wip'", "", "deny"},
		{"deny git merge", "run_command", "git merge origin/dev", "", "deny"},
		{"deny git rebase", "run_command", "git rebase origin/dev", "", "deny"},
		{"deny git cherry-pick", "run_command", "git cherry-pick abc1234", "", "deny"},
		{"deny git stash", "run_command", "git stash push", "", "deny"},
		{"deny gh pr checkout", "run_command", "gh pr checkout 88", "", "deny"},
		{"deny andon worktree setup", "run_command", "andon worktree setup", "", "deny"},
		{"deny andon pr create", "run_command", "andon pr create --title x --body-file /tmp/a.md", "", "deny"},
		{"deny gh pr create even with exempt label", "run_command", "gh pr create --title x --label exempt:trivial", "", "deny"},
		{"deny andon pr close --force", "run_command", "andon pr close 54 88 --force", "", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "", "deny"},
		{"deny andon issue unblock", "run_command", "andon issue unblock 54", "", "deny"},
		{"deny andon issue recover", "run_command", "andon issue recover 54 --to status::implement", "", "deny"},
		{"deny andon loop", "run_command", "andon loop verify --once", "", "deny"},
		{"deny andon init", "run_command", "andon init", "", "deny"},
		{"deny compound fetch then checkout", "run_command", "git fetch origin dev && git checkout dev", "", "deny"},
		{"allow git fetch", "run_command", "git fetch origin dev", "", "allow"},
		{"allow git diff", "run_command", "git diff origin/dev...HEAD", "", "allow"},
		{"allow git show", "run_command", "git show HEAD:README.md", "", "allow"},
		{"allow gh pr diff", "run_command", "gh pr diff 88", "", "allow"},
		{"allow gh pr review", "run_command", "gh pr review 88 --approve --body-file /tmp/r.md", "", "allow"},
		{"allow gated andon pr close", "run_command", "andon pr close 54 88", "", "allow"},
		{"allow andon pr close --force --dry-run", "run_command", "andon pr close 54 88 --force --dry-run", "", "allow"},
		{"allow non-git/gh/andon fast-path script", "run_command", "go test ./tests/...", "", "allow"},
	}
	runMatrix(t, "verify_alias", "verify", "54", readonlyCases)
	runMatrix(t, "verify_readonly", "verify-readonly", "54", readonlyCases)
	runMatrix(t, "unknown_fails_closed_to_verify_readonly", "unknown-custom-role", "54", readonlyCases)

	// 4. RoleVerifyIsolated
	isolatedCases := []checkCase{
		{"allow edit_file", "edit_file", "", "", "allow"},
		{"allow write_file", "write_file", "", "", "allow"},
		{"allow git checkout", "run_command", "git checkout -b probe", "", "allow"},
		{"allow gh pr checkout", "run_command", "gh pr checkout 88", "", "allow"},
		{"allow andon worktree setup", "run_command", "andon worktree setup", "", "allow"},
		{"allow gh pr review", "run_command", "gh pr review 88 --comment -b ok", "", "allow"},
		{"allow gated andon pr close", "run_command", "andon pr close 54 88", "", "allow"},
		{"deny andon pr close --force", "run_command", "andon pr close 54 88 --force", "", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "", "deny"},
		{"deny andon pr create", "run_command", "andon pr create --title x --body-file /tmp/a.md", "", "deny"},
		{"deny gh pr create even with exempt label", "run_command", "gh pr create --title x --label exempt:trivial", "", "deny"},
		{"deny andon issue unblock", "run_command", "andon issue unblock 54", "", "deny"},
		{"deny andon issue recover", "run_command", "andon issue recover 54 --to status::implement", "", "deny"},
		{"deny andon loop", "run_command", "andon loop implement --once", "", "deny"},
		{"deny andon init", "run_command", "andon init", "", "deny"},
	}
	runMatrix(t, "verify_isolated", "verify-isolated", "54", isolatedCases)

	// 5. RoleOperator (ANDON_ROLE unset)
	operatorCases := []checkCase{
		{"allow edit_file", "edit_file", "", "", "allow"},
		{"allow write_file", "write_file", "", "", "allow"},
		{"allow git checkout", "run_command", "git checkout dev", "", "allow"},
		{"allow andon worktree setup", "run_command", "andon worktree setup", "", "allow"},
		{"allow andon pr create", "run_command", "andon pr create --title x --body-file /tmp/pr.md", "", "allow"},
		{"allow andon pr close", "run_command", "andon pr close 54 88", "", "allow"},
		{"force_ask andon pr close --force", "run_command", "andon pr close 54 88 --force", "", "force_ask"},
		{"allow andon pr merge", "run_command", "andon pr merge 88", "", "allow"},
		{"allow andon issue unblock", "run_command", "andon issue unblock 54", "", "allow"},
		{"allow andon issue recover", "run_command", "andon issue recover 54 --to status::implement", "", "allow"},
		{"allow andon loop", "run_command", "andon loop implement --once", "", "allow"},
		{"allow andon init", "run_command", "andon init", "", "allow"},
		{"allow andon setup", "run_command", "andon setup", "", "allow"},
		{"allow andon clear", "run_command", "andon clear", "", "allow"},
		{"allow andon update", "run_command", "andon update", "", "allow"},
		{"allow andon skill install", "run_command", "andon skill install", "", "allow"},
		{"allow gh pr review", "run_command", "gh pr review 88 --approve", "", "allow"},
		{"deny raw gh issue create", "run_command", "gh issue create --title x --body y", "", "deny"},
		{"deny raw gh pr create", "run_command", "gh pr create --title x --body y", "", "deny"},
		{"deny raw gh pr merge", "run_command", "gh pr merge 88 --squash", "", "deny"},
		{"deny raw gh issue edit body", "run_command", "gh issue edit 54 --body new", "", "deny"},
		{"deny raw gh issue edit task::design label", "run_command", "gh issue edit 54 --add-label task::design", "", "deny"},
		{"deny raw gh issue edit task::implement label", "run_command", "gh issue edit 54 --add-label task::implement", "", "deny"},
		{"deny raw gh issue edit task::verify label", "run_command", "gh issue edit 54 --remove-label task::verify", "", "deny"},
		{"deny raw gh issue edit status::todo label", "run_command", "gh issue edit 54 --add-label status::todo", "", "deny"},
		{"deny raw gh issue edit status::in-progress label", "run_command", "gh issue edit 54 --add-label status::in-progress", "", "deny"},
		{"deny raw gh issue edit status::block label", "run_command", "gh issue edit 54 --add-label status::block", "", "deny"},
		{"deny raw gh issue edit status::done label", "run_command", "gh issue edit 54 --add-label status::done", "", "deny"},
		{"deny raw gh issue edit legacy status label", "run_command", "gh issue edit 54 --add-label status::implement", "", "deny"},
		{"deny raw gh issue edit legacy claim label", "run_command", "gh issue edit 54 --add-label claim::implement", "", "deny"},
		{"deny raw gh issue edit legacy stage label", "run_command", "gh issue edit 54 --add-label stage::verify::pending", "", "deny"},
		{"allow raw gh issue edit ordinary label", "run_command", "gh issue edit 54 --add-label P1", "", "allow"},
	}
	runMatrix(t, "operator_unset", "", "", operatorCases)
}

func TestHookRoleGuard_ReadonlyWriteContainmentAndDesignEscalation(t *testing.T) {
	tmpDir := t.TempDir()
	repoRoot := filepath.Join(tmpDir, "repo")
	subDir := filepath.Join(repoRoot, "source", "hook")
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideTmpDir := t.TempDir()
	symlinkIntoRepo := filepath.Join(outsideTmpDir, "escape-link")
	if err := os.Symlink(repoRoot, symlinkIntoRepo); err != nil {
		t.Fatal(err)
	}

	// 1. Write-tool containment for both RoleDesign and RoleVerifyReadonly.
	writeCases := []struct {
		name     string
		toolName string
		cwd      string
		args     map[string]any
		want     string
	}{
		{"deny write_file inside RepoRoot", "write_file", repoRoot, map[string]any{"Path": filepath.Join(repoRoot, "README.md")}, "deny"},
		{"deny edit_file from nested subdir targeting repo root", "edit_file", subDir, map[string]any{"Path": filepath.Join(repoRoot, "go.mod")}, "deny"},
		{"deny Claude Edit relative path", "Edit", repoRoot, map[string]any{"file_path": "source/hook/gate.go"}, "deny"},
		{"deny Claude Write inside RepoRoot", "Write", repoRoot, map[string]any{"file_path": filepath.Join(repoRoot, "new.go")}, "deny"},
		{"deny Claude MultiEdit inside RepoRoot", "MultiEdit", repoRoot, map[string]any{"file_path": filepath.Join(repoRoot, "a.go")}, "deny"},
		{"deny Claude NotebookEdit inside RepoRoot", "NotebookEdit", repoRoot, map[string]any{"notebook_path": filepath.Join(repoRoot, "n.ipynb")}, "deny"},
		{"deny write_file missing path", "write_file", repoRoot, map[string]any{}, "deny"},
		{"deny write_file empty cwd", "write_file", "", map[string]any{"Path": filepath.Join(outsideTmpDir, "draft.md")}, "deny"},
		{"deny write_file outside temp dir", "write_file", repoRoot, map[string]any{"Path": "/Users/dev/.bashrc"}, "deny"},
		{"deny symlink escape from temp dir into RepoRoot", "write_file", repoRoot, map[string]any{"Path": filepath.Join(symlinkIntoRepo, "hijack.go")}, "deny"},
		{"allow write_file temp file outside RepoRoot", "write_file", repoRoot, map[string]any{"Path": filepath.Join(outsideTmpDir, "issue-67.md")}, "allow"},
		{"allow Claude Write temp file outside RepoRoot", "Write", subDir, map[string]any{"file_path": filepath.Join(outsideTmpDir, "issue-67.md")}, "allow"},
		{"allow read_file inside RepoRoot", "read_file", repoRoot, map[string]any{"Path": filepath.Join(repoRoot, "README.md")}, "allow"},
	}
	for _, envRole := range []string{"design", "verify", "verify-readonly"} {
		t.Run("write_containment/"+envRole, func(t *testing.T) {
			t.Setenv(hook.EnvAndonRole, envRole)
			for _, tc := range writeCases {
				t.Run(tc.name, func(t *testing.T) {
					p := makeToolPayload(tc.toolName, tc.args, tc.cwd)
					got := hook.Evaluate(p, hook.DefaultExemptLabels)
					if got.Decision != tc.want {
						t.Fatalf("role=%s tool=%s args=%v: got %+v, want %q", envRole, tc.toolName, tc.args, got, tc.want)
					}
				})
			}
		})
	}

	// 2. RoleDesign escalation to status::block (plus transitional status::human compatibility)
	// bound to ANDON_ISSUE=67 vs forbidden task::*/status::*/claim::*/stage::* label tampering.
	t.Run("design_status_escalation_bound_issue", func(t *testing.T) {
		t.Setenv(hook.EnvAndonRole, "design")
		t.Setenv(hook.EnvAndonIssue, "67")

		cases := []struct {
			name string
			cmd  string
			want string
		}{
			// Allowed escalations to status::block on bound issue #67 (orthogonal task::* x status::* model)
			{"allow add status::block", "gh issue edit 67 --add-label status::block", "allow"},
			{"allow add status::block with hash ref", "gh issue edit #67 --add-label status::block", "allow"},
			{"allow add status::block with URL ref", "gh issue edit https://github.com/AwayerCode/Andon/issues/67 --add-label status::block", "allow"},
			{"allow flag before issue ref for status::block", "gh issue edit --add-label=status::block 67", "allow"},
			{"allow case-insensitive STATUS::BLOCK removing Status::In-Progress", "gh issue edit 67 --add-label STATUS::BLOCK --remove-label Status::In-Progress", "allow"},
			{"allow add status::block removing status::in-progress", "gh issue edit 67 --add-label status::block --remove-label status::in-progress", "allow"},
			{"allow add status::block removing status::todo", "gh issue edit 67 --add-label status::block --remove-label status::todo", "allow"},
			{"allow add status::block removing status::in-progress and status::todo", "gh issue edit 67 --add-label status::block --remove-label status::in-progress,status::todo", "allow"},
			{"allow add status::block with ordinary label", "gh issue edit 67 --add-label status::block,P1 --remove-label status::in-progress", "allow"},
			// Transitional compatibility until #154: allowed escalations to legacy status::human on bound issue #67
			{"allow add status::human", "gh issue edit 67 --add-label status::human", "allow"},
			{"allow add status::human with hash ref", "gh issue edit #67 --add-label status::human", "allow"},
			{"allow add status::human with URL ref", "gh issue edit https://github.com/AwayerCode/Andon/issues/67 --add-label status::human", "allow"},
			{"allow flag before issue ref", "gh issue edit --add-label=status::human 67", "allow"},
			{"allow case-insensitive STATUS::HUMAN", "gh issue edit 67 --add-label STATUS::HUMAN --remove-label Status::Design", "allow"},
			{"allow add status::human removing status::design", "gh issue edit 67 --add-label status::human --remove-label status::design", "allow"},
			{"allow add status::human removing status::design and claim::design", "gh issue edit 67 --add-label status::human --remove-label status::design,claim::design", "allow"},
			{"allow add status::human removing claim::design", "gh issue edit 67 --add-label status::human --remove-label claim::design", "allow"},
			{"allow non-pipeline label", "gh issue edit 67 --add-label P1", "allow"},
			{"allow gh issue comment", "gh issue comment 67 --body 'ambiguous requirement'", "allow"},
			// Denied unauthorized task::* / status::* / claim::* / stage::* transitions
			{"deny add task::design", "gh issue edit 67 --add-label task::design", "deny"},
			{"deny add task::implement", "gh issue edit 67 --add-label task::implement", "deny"},
			{"deny add task::verify", "gh issue edit 67 --add-label task::verify", "deny"},
			{"deny remove task::design while adding status::block", "gh issue edit 67 --add-label status::block --remove-label task::design", "deny"},
			{"deny comma list sneaking task::implement with status::block", "gh issue edit 67 --add-label status::block,task::implement", "deny"},
			{"deny case bypass Task::Implement", "gh issue edit 67 --add-label Task::Implement", "deny"},
			{"deny add status::todo", "gh issue edit 67 --add-label status::todo", "deny"},
			{"deny add status::in-progress", "gh issue edit 67 --add-label status::in-progress", "deny"},
			{"deny add status::done", "gh issue edit 67 --add-label status::done", "deny"},
			{"deny add status::implement", "gh issue edit 67 --add-label status::implement", "deny"},
			{"deny add status::verify", "gh issue edit 67 --add-label=status::verify", "deny"},
			{"deny add status::design", "gh issue edit 67 --add-label status::design", "deny"},
			{"deny add both status::block and status::human", "gh issue edit 67 --add-label status::block,status::human", "deny"},
			{"deny add claim::design", "gh issue edit 67 --add-label claim::design", "deny"},
			{"deny remove status::in-progress without adding status::block", "gh issue edit 67 --remove-label status::in-progress", "deny"},
			{"deny remove status::todo without adding status::block", "gh issue edit 67 --remove-label status::todo", "deny"},
			{"deny remove status::block", "gh issue edit 67 --remove-label status::block", "deny"},
			{"deny add and remove status::block", "gh issue edit 67 --add-label status::block --remove-label status::block", "deny"},
			{"deny remove status::done while adding status::block", "gh issue edit 67 --add-label status::block --remove-label status::done", "deny"},
			{"deny remove status::design while adding status::block", "gh issue edit 67 --add-label status::block --remove-label status::design", "deny"},
			{"deny remove claim::design while adding status::block", "gh issue edit 67 --add-label status::block --remove-label claim::design", "deny"},
			{"deny comma list sneaking status::done with status::block", "gh issue edit 67 --add-label status::block,status::done", "deny"},
			{"deny remove status::design without adding status::human", "gh issue edit 67 --remove-label status::design", "deny"},
			{"deny remove claim::design without adding status::human", "gh issue edit 67 --remove-label claim::design", "deny"},
			{"deny remove status::human", "gh issue edit 67 --remove-label status::human", "deny"},
			{"deny add and remove status::human", "gh issue edit 67 --add-label status::human --remove-label status::human", "deny"},
			{"deny remove status::in-progress while adding status::human", "gh issue edit 67 --add-label status::human --remove-label status::in-progress", "deny"},
			{"deny remove status::implement while adding status::human", "gh issue edit 67 --add-label status::human --remove-label status::implement", "deny"},
			{"deny remove claim::implement while adding status::human", "gh issue edit 67 --add-label status::human --remove-label claim::implement", "deny"},
			{"deny comma list sneaking status::implement", "gh issue edit 67 --add-label status::human,status::implement", "deny"},
			{"deny comma list sneaking claim::design", "gh issue edit 67 --add-label status::human,claim::design", "deny"},
			{"deny legacy stage::design::error", "gh issue edit 67 --add-label stage::design::error", "deny"},
			{"deny legacy stage::implement::pending", "gh issue edit 67 --add-label stage::implement::pending", "deny"},
			{"deny legacy remove stage::design::pending with status::block", "gh issue edit 67 --add-label status::block --remove-label stage::design::pending", "deny"},
			{"deny legacy remove stage::design::pending with status::human", "gh issue edit 67 --add-label status::human --remove-label stage::design::pending", "deny"},
			{"deny unbound issue #99 for status::block", "gh issue edit 99 --add-label status::block", "deny"},
			{"deny multiple target issues for status::block", "gh issue edit 67 99 --add-label status::block", "deny"},
			{"deny body edit alongside status::block", "gh issue edit 67 --add-label status::block --body 'bypass'", "deny"},
			{"deny compound status::block then git commit", "gh issue edit 67 --add-label status::block && git commit -m x", "deny"},
			{"deny unbound issue #99 for status::human", "gh issue edit 99 --add-label status::human", "deny"},
			{"deny multiple target issues for status::human", "gh issue edit 67 99 --add-label status::human", "deny"},
			{"deny body edit alongside status::human", "gh issue edit 67 --add-label status::human --body 'bypass'", "deny"},
			{"deny compound status::human then git commit", "gh issue edit 67 --add-label status::human && git commit -m x", "deny"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := hook.Evaluate(makeCwdRunCmd(tc.cmd, repoRoot), hook.DefaultExemptLabels)
				if got.Decision != tc.want {
					t.Fatalf("cmd=%q: got %+v, want %q", tc.cmd, got, tc.want)
				}
			})
		}
	})

	// 3. RoleDesign without ANDON_ISSUE still allows status::block (and transitional status::human) escalation and blocks illegal labels.
	t.Run("design_status_escalation_unbound", func(t *testing.T) {
		t.Setenv(hook.EnvAndonRole, "design")
		t.Setenv(hook.EnvAndonIssue, "")
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 99 --add-label status::block --remove-label status::in-progress", repoRoot), hook.DefaultExemptLabels); d.Decision != "allow" {
			t.Fatalf("expected unbound design status::block escalation allow, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 99 --add-label status::human --remove-label status::design", repoRoot), hook.DefaultExemptLabels); d.Decision != "allow" {
			t.Fatalf("expected unbound design status::human escalation allow, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 99 --add-label task::implement", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("expected unbound design task::implement deny, got %+v", d)
		}
		if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 99 --add-label status::todo", repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("expected unbound design status::todo deny, got %+v", d)
		}
	})
}

func TestHookRoleGuard_PipelineLabelAntiBypassAcrossAllRoles(t *testing.T) {
	repoRoot := t.TempDir()
	blockedCmds := []string{
		"gh issue edit 67 --add-label task::design",
		"gh issue edit 67 --add-label task::implement",
		"gh issue edit 67 --add-label task::verify",
		"gh issue edit 67 --remove-label task::design",
		"gh issue edit 67 --add-label=Task::Implement",
		"gh issue edit 67 --add-label status::todo",
		"gh issue edit 67 --add-label status::in-progress",
		"gh issue edit 67 --add-label status::block",
		"gh issue edit 67 --remove-label status::block",
		"gh issue edit 67 --add-label status::done",
		"gh issue edit 67 --add-label=STATUS::BLOCK",
		"gh issue edit 67 --add-label=Status::Done",
		"gh issue edit 67 --add-label status::implement",
		"gh issue edit 67 --add-label status::verify",
		"gh issue edit 67 --add-label status::human",
		"gh issue edit 67 --remove-label status::human",
		"gh issue edit 67 --add-label claim::implement",
		"gh issue edit 67 --remove-label claim::verify",
		"gh issue edit 67 --add-label=CLAIM::DESIGN",
		"gh issue edit 67 --add-label stage::verify::pending",
		"gh issue edit 67 --remove-label stage::implement::running",
		"gh -R owner/repo issue edit 67 --remove-label task::implement",
		"env GH_PAGER=cat gh issue edit 67 --add-label P1,status::block",
		"env GH_PAGER=cat gh issue edit 67 --add-label P1,task::verify",
		"ANDON_ROLE=design gh issue edit 67 --add-label status::block",
		"ANDON_ROLE=operator gh issue edit 67 --add-label status::done",
	}

	roles := []struct {
		name   string
		envVal string
	}{
		{"operator", ""},
		{"implement", "implement"},
		{"verify", "verify"},
		{"verify_readonly", "verify-readonly"},
		{"verify_isolated", "verify-isolated"},
		{"unknown_fail_closed", "mystery-role"},
	}

	for _, r := range roles {
		t.Run(r.name, func(t *testing.T) {
			t.Setenv(hook.EnvAndonRole, r.envVal)
			t.Setenv(hook.EnvAndonIssue, "")
			for _, cmd := range blockedCmds {
				if d := hook.Evaluate(makeCwdRunCmd(cmd, repoRoot), hook.DefaultExemptLabels); d.Decision != "deny" {
					t.Fatalf("role=%s cmd=%q: got %+v, want deny", r.name, cmd, d)
				}
			}
			if d := hook.Evaluate(makeCwdRunCmd("gh issue edit 67 --add-label P1", repoRoot), hook.DefaultExemptLabels); d.Decision != "allow" {
				t.Fatalf("role=%s ordinary label edit: got %+v, want allow", r.name, d)
			}
		})
	}
}

func TestHookEvaluate_SelfReviewEnvWrappersReadonlyGitAndWireFormats(t *testing.T) {
	tmpDir := t.TempDir()
	repoRoot := filepath.Join(tmpDir, "repo")
	if err := os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	outsideTmp := t.TempDir()

	// 1. RoleImplement cannot self-review or close PRs, even with env/command/inline ANDON_ROLE spoofing.
	t.Run("implement_self_review_and_env_spoofing", func(t *testing.T) {
		t.Setenv(hook.EnvAndonRole, "implement")
		for _, cmd := range []string{
			"gh pr review 91 --comment -b '## Verdict: APPROVE'",
			"gh pr review 91 --approve --body-file /tmp/r.md",
			"env GH_PAGER=cat gh pr review 91 --comment -b ok",
			"ANDON_ROLE=verify gh pr review 91 --approve",
			"env ANDON_ROLE=operator andon pr close 77 91",
			"ANDON_ROLE=operator andon pr merge 91",
		} {
			d := hook.Evaluate(makeCwdRunCmd(cmd, repoRoot), hook.DefaultExemptLabels)
			if d.Decision != "deny" {
				t.Fatalf("expected RoleImplement %q to be denied, got %+v", cmd, d)
			}
		}
	})

	// 2. Leading `env` / `command` wrappers must not bypass gh rules; `command -v gh` and dangling `env -u` stay safe.
	t.Run("shell_wrappers_and_dangling_flags", func(t *testing.T) {
		t.Setenv(hook.EnvAndonRole, "")
		wrapperCases := []struct {
			cmd  string
			want string
		}{
			{"env GH_PAGER=cat gh pr merge 1 --squash", "deny"},
			{"env -u GH_TOKEN -C /tmp -- gh issue create --title x", "deny"},
			{"command gh pr create --title x --body-file /tmp/p.md", "deny"},
			{"command -p gh pr merge 2", "deny"},
			{"command -v gh", "allow"},
			{"command -V gh", "allow"},
			{"git status && env -u", "allow"},
			{"git status && env -C", "allow"},
			{"git status && env --unset", "allow"},
			{"git status && env", "allow"},
			{"git status && command", "allow"},
		}
		for _, tc := range wrapperCases {
			d := hook.Evaluate(makeCwdRunCmd(tc.cmd, repoRoot), hook.DefaultExemptLabels)
			if d.Decision != tc.want {
				t.Fatalf("wrapper %q: got %+v, want %q", tc.cmd, d, tc.want)
			}
		}
	})

	// 3. Expanded mutating git subcommands are denied for RoleVerifyReadonly and RoleDesign.
	for _, envRole := range []string{"verify", "verify-readonly", "design"} {
		t.Run("readonly_git/"+envRole, func(t *testing.T) {
			t.Setenv(hook.EnvAndonRole, envRole)
			for _, gitCmd := range []string{
				"git restore README.md",
				"git apply /tmp/x.patch",
				"git am /tmp/x.mbox",
				"git pull origin main",
				"git rm foo.go",
				"git mv a.go b.go",
			} {
				d := hook.Evaluate(makeCwdRunCmd(gitCmd, repoRoot), hook.DefaultExemptLabels)
				if d.Decision != "deny" {
					t.Fatalf("role=%s %q: expected deny, got %+v", envRole, gitCmd, d)
				}
			}
		})
	}

	// 4. Antigravity PreToolUse end-to-end wire protocol (ignores any legacy transcriptPath field).
	t.Run("wire_antigravity", func(t *testing.T) {
		cases := []struct {
			name     string
			envRole  string
			envIssue string
			raw      string
			want     string
		}{
			{
				name:     "design deny task::implement (ignores nonexistent transcriptPath)",
				envRole:  "design",
				envIssue: "67",
				raw:      `{"cwd":` + jsonQuote(repoRoot) + `,"transcriptPath":"/nonexistent/transcript.jsonl","toolCall":{"name":"run_command","args":{"CommandLine":"gh issue edit 67 --add-label task::implement"}}}`,
				want:     "deny",
			},
			{
				name:     "design allow status::block on bound issue",
				envRole:  "design",
				envIssue: "67",
				raw:      `{"cwd":` + jsonQuote(repoRoot) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"gh issue edit 67 --add-label status::block --remove-label status::in-progress"}}}`,
				want:     "allow",
			},
			{
				name:     "design allow transitional status::human on bound issue",
				envRole:  "design",
				envIssue: "67",
				raw:      `{"cwd":` + jsonQuote(repoRoot) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"gh issue edit 67 --add-label status::human --remove-label status::design"}}}`,
				want:     "allow",
			},
			{
				name:    "design deny write_file inside repo",
				envRole: "design",
				raw:     `{"cwd":` + jsonQuote(repoRoot) + `,"toolCall":{"name":"write_file","args":{"Path":` + jsonQuote(filepath.Join(repoRoot, "README.md")) + `}}}`,
				want:    "deny",
			},
			{
				name:    "verify allow gated andon pr close",
				envRole: "verify",
				raw:     `{"cwd":` + jsonQuote(repoRoot) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"andon pr close 67 88"}}}`,
				want:    "allow",
			},
			{
				name:    "verify deny andon pr close --force",
				envRole: "verify",
				raw:     `{"cwd":` + jsonQuote(repoRoot) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"andon pr close 67 88 --force"}}}`,
				want:    "deny",
			},
			{
				name:    "operator force_ask on andon pr close --force",
				envRole: "",
				raw:     `{"cwd":` + jsonQuote(repoRoot) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"andon pr close 67 88 --force"}}}`,
				want:    "force_ask",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(hook.EnvAndonRole, tc.envRole)
				t.Setenv(hook.EnvAndonIssue, tc.envIssue)
				var out bytes.Buffer
				hook.RunPreToolUse(strings.NewReader(tc.raw), &out, hook.DefaultExemptLabels)
				d := decodeSingleLineDecision(t, out.String())
				if d.Decision != tc.want {
					t.Fatalf("got %+v, want %q", d, tc.want)
				}
			})
		}
	})

	// 5. Claude Code PreToolUse end-to-end wire protocol (`hookSpecificOutput` envelope, ignores any transcript_path field).
	t.Run("wire_claude_code", func(t *testing.T) {
		claudeCases := []struct {
			name           string
			envRole        string
			envIssue       string
			raw            string
			wantPerm       string // "" expects `{}` passthrough
			wantReasonPart string
		}{
			{
				name:           "operator bash gh pr merge denied",
				envRole:        "",
				raw:            `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"gh pr merge 91 --squash"}}`,
				wantPerm:       "deny",
				wantReasonPart: "andon pr close",
			},
			{
				name:           "operator force close mapped to ask",
				envRole:        "",
				raw:            `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"andon pr close 77 91 --force"}}`,
				wantPerm:       "ask",
				wantReasonPart: "--force",
			},
			{
				name:           "verify Edit inside repo denied (ignores transcript_path)",
				envRole:        "verify",
				raw:            `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"transcript_path":"/nonexistent/claude.jsonl","tool_name":"Edit","tool_input":{"file_path":` + jsonQuote(filepath.Join(repoRoot, "README.md")) + `}}`,
				wantPerm:       "deny",
				wantReasonPart: "Edit",
			},
			{
				name:           "verify git restore denied",
				envRole:        "verify",
				raw:            `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"git restore README.md"}}`,
				wantPerm:       "deny",
				wantReasonPart: "git restore",
			},
			{
				name:     "verify gh pr review allowed with empty JSON passthrough",
				envRole:  "verify",
				raw:      `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"gh pr review 91 --comment -b ok"}}`,
				wantPerm: "",
			},
			{
				name:     "design Write in temp dir allowed with empty JSON passthrough",
				envRole:  "design",
				raw:      `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Write","tool_input":{"file_path":` + jsonQuote(filepath.Join(outsideTmp, "issue-67.md")) + `}}`,
				wantPerm: "",
			},
			{
				name:     "design status::block escalation on bound issue allowed with empty JSON passthrough",
				envRole:  "design",
				envIssue: "67",
				raw:      `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"gh issue edit 67 --add-label status::block --remove-label status::in-progress"}}`,
				wantPerm: "",
			},
			{
				name:           "design task::implement mutation denied",
				envRole:        "design",
				envIssue:       "67",
				raw:            `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"gh issue edit 67 --add-label task::implement"}}`,
				wantPerm:       "deny",
				wantReasonPart: "task::*",
			},
			{
				name:           "design gh pr review denied",
				envRole:        "design",
				raw:            `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"gh pr review 88 --comment -b ok"}}`,
				wantPerm:       "deny",
				wantReasonPart: "gh pr review",
			},
			{
				name:     "dangling env -u fails open with empty JSON passthrough",
				envRole:  "",
				raw:      `{"hook_event_name":"PreToolUse","cwd":` + jsonQuote(repoRoot) + `,"tool_name":"Bash","tool_input":{"command":"git status && env -u"}}`,
				wantPerm: "",
			},
		}

		for _, tc := range claudeCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(hook.EnvAndonRole, tc.envRole)
				t.Setenv(hook.EnvAndonIssue, tc.envIssue)
				var out bytes.Buffer
				hook.RunPreToolUse(strings.NewReader(tc.raw), &out, hook.DefaultExemptLabels)
				rawLine := strings.TrimSuffix(out.String(), "\n")
				if strings.Contains(rawLine, "\n") {
					t.Fatalf("expected single-line JSON on stdout, got: %q", out.String())
				}
				if tc.wantPerm == "" {
					if rawLine != "{}" {
						t.Fatalf("expected `{}` passthrough on Claude Code allow, got: %s", rawLine)
					}
					return
				}
				var env struct {
					HookSpecificOutput *struct {
						HookEventName            string `json:"hookEventName"`
						PermissionDecision       string `json:"permissionDecision"`
						PermissionDecisionReason string `json:"permissionDecisionReason"`
					} `json:"hookSpecificOutput"`
				}
				if err := json.Unmarshal([]byte(rawLine), &env); err != nil {
					t.Fatalf("invalid Claude Code JSON output %q: %v", rawLine, err)
				}
				if env.HookSpecificOutput == nil {
					t.Fatalf("missing hookSpecificOutput in Claude Code response: %s", rawLine)
				}
				if env.HookSpecificOutput.HookEventName != "PreToolUse" {
					t.Fatalf("hookEventName = %q, want PreToolUse", env.HookSpecificOutput.HookEventName)
				}
				if env.HookSpecificOutput.PermissionDecision != tc.wantPerm {
					t.Fatalf("permissionDecision = %q, want %q (raw=%s)", env.HookSpecificOutput.PermissionDecision, tc.wantPerm, rawLine)
				}
				if tc.wantReasonPart != "" && !strings.Contains(env.HookSpecificOutput.PermissionDecisionReason, tc.wantReasonPart) {
					t.Fatalf("permissionDecisionReason = %q, expected substring %q", env.HookSpecificOutput.PermissionDecisionReason, tc.wantReasonPart)
				}
			})
		}
	})

	// 6. Verify examples/hooks.json template contract remains intact.
	t.Run("examples_hooks_json", func(t *testing.T) {
		absRoot, err := filepath.Abs("..")
		if err != nil {
			t.Fatal(err)
		}
		rawHooks, err := os.ReadFile(filepath.Join(absRoot, "examples", "hooks.json"))
		if err != nil {
			t.Fatal(err)
		}
		var parsed struct {
			Gate struct {
				PreToolUse []struct {
					Matcher string `json:"matcher"`
					Hooks   []struct {
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"PreToolUse"`
			} `json:"andon-workflow-gate"`
		}
		if err := json.Unmarshal(rawHooks, &parsed); err != nil {
			t.Fatalf("invalid examples/hooks.json: %v", err)
		}
		if len(parsed.Gate.PreToolUse) == 0 || parsed.Gate.PreToolUse[0].Matcher != "run_command|edit_file|write_file" {
			t.Fatalf("unexpected hooks.json matcher: %+v", parsed.Gate.PreToolUse)
		}
		if len(parsed.Gate.PreToolUse[0].Hooks) == 0 {
			t.Fatalf("unexpected hooks.json hooks: %+v", parsed.Gate.PreToolUse)
		}
		hookCmd := parsed.Gate.PreToolUse[0].Hooks[0].Command
		if !workspace.IsAndonPreToolUseCommand(hookCmd) || !strings.Contains(hookCmd, `{"decision":"allow"}`) {
			t.Fatalf("expected fail-open andon pre-tool-use command in examples/hooks.json, got: %q", hookCmd)
		}
	})
}
