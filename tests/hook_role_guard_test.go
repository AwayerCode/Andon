package tests

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/workspace"
)

func writeTranscriptJSONL(t *testing.T, dir, filename string, lines []string) string {
	t.Helper()
	p := filepath.Join(dir, filename)
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func userInputLine(t *testing.T, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    content,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func systemMessageLine(t *testing.T, stepIndex int, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"step_index": stepIndex,
		"type":       "SYSTEM_MESSAGE",
		"content":    content,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func makeToolPayload(toolName string, args map[string]any, cwd, transcriptPath string) hook.Payload {
	return hook.Payload{
		Cwd:            cwd,
		TranscriptPath: transcriptPath,
		ToolCall: &hook.ToolCall{
			Name: toolName,
			Args: args,
		},
	}
}

func makeRoleRunCmd(cmdLine, cwd, transcriptPath string) hook.Payload {
	return makeToolPayload("run_command", map[string]any{"CommandLine": cmdLine}, cwd, transcriptPath)
}

func TestDetectRole_TranscriptPriorityAndFallbacks(t *testing.T) {
	tmpDir := t.TempDir()

	implTranscript := writeTranscriptJSONL(t, tmpDir, "impl.jsonl", []string{
		userInputLine(t, "# Task: Implement Issue #54\n\n- Target Issue: #54"),
	})
	implQuotingReview := writeTranscriptJSONL(t, tmpDir, "impl-quote.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Implement Issue #289\n\n## Authoritative Issue Snapshot\n- Matches '# Task: Review PR #' with '- Workspace Mode: readonly'"),
	})
	verifyReadonly := writeTranscriptJSONL(t, tmpDir, "verify-readonly.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Verify PR #88 for Issue #54\n- Workspace Mode: readonly (read-only static/diff review)"),
	})
	verifyIsolated := writeTranscriptJSONL(t, tmpDir, "verify-isolated.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Verify PR #88 for Issue #289\n- Workspace Mode: isolated (dedicated isolated worktree)\n## Authoritative Issue Snapshot\n- Workspace Mode: readonly"),
	})
	reviewReadonly := writeTranscriptJSONL(t, tmpDir, "review-readonly.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Review PR #88 for Issue #54\n- Workspace Mode: readonly (read-only static/diff review)"),
	})
	reviewLegacyReuseImpl := writeTranscriptJSONL(t, tmpDir, "review-reuse.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Review PR #88 for Issue #54\n- Workspace Mode: reuse-impl (reuse impl worktree read-only review)"),
	})
	reviewLegacyCurrent := writeTranscriptJSONL(t, tmpDir, "review-current.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Review PR #88 for Issue #54\n- Workspace Mode: current (read-only static/diff review)"),
	})
	reviewIsolatedQuotingReadonly := writeTranscriptJSONL(t, tmpDir, "review-isolated.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Review PR #88 for Issue #289\n- Workspace Mode: isolated (dedicated isolated worktree)\n## Authoritative Issue Snapshot\n- Workspace Mode: readonly"),
	})
	reviewLegacyNewChild := writeTranscriptJSONL(t, tmpDir, "review-new-child.jsonl", []string{
		userInputLine(t, "=== TASK ===\n# Task: Review PR #88 for Issue #289\n- Workspace Mode: new-child (dedicated isolated worktree)"),
	})
	reviewNoMode := writeTranscriptJSONL(t, tmpDir, "review-nomode.jsonl", []string{
		userInputLine(t, "# Task: Review PR #88 for Issue #54\n\nCheck everything."),
	})

	// Double-escaped JSONL line (a JSON string wrapping a JSON object).
	innerJSON := userInputLine(t, "# Task: Review PR #99 for Issue #54\n- Workspace Mode: readonly")
	doubleEscapedBytes, err := json.Marshal(innerJSON)
	if err != nil {
		t.Fatal(err)
	}
	doubleEscapedTranscript := writeTranscriptJSONL(t, tmpDir, "double-escaped.jsonl", []string{
		`{"step_index":0,"type":"PLANNER_RESPONSE","content":"ignored"}`,
		string(doubleEscapedBytes),
		userInputLine(t, "# Task: Implement Issue #54"),
	})

	// Huge (>64KB) first USER_INPUT line
	hugePadding := strings.Repeat("x", 90*1024)
	hugeTranscript := writeTranscriptJSONL(t, tmpDir, "huge.jsonl", []string{
		userInputLine(t, hugePadding+"\n# Task: Review PR #77 for Issue #54\n- Workspace Mode: readonly"),
	})

	// Compact transcript.jsonl with truncated content + sibling transcript_full.jsonl.
	truncDir := filepath.Join(tmpDir, "trunc-session")
	if err := os.MkdirAll(truncDir, 0o755); err != nil {
		t.Fatal(err)
	}
	truncCompactBytes, err := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "<USER_REQUEST>\nYou are a dispatched worker...\n<truncated 10000 bytes>\nend",
		"truncated_fields": []string{"content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	truncCompact := writeTranscriptJSONL(t, truncDir, "transcript.jsonl", []string{string(truncCompactBytes)})
	_ = writeTranscriptJSONL(t, truncDir, "transcript_full.jsonl", []string{
		userInputLine(t, "<USER_REQUEST>\n...\n=== TASK ===\n# Task: Review PR #88 for Issue #54\n- Workspace Mode: readonly"),
	})

	normalChatTranscript := writeTranscriptJSONL(t, tmpDir, "chat.jsonl", []string{
		userInputLine(t, "Please help me inspect the recently submitted PR"),
	})

	// Native subagent transcripts: step_index 0 is SYSTEM_MESSAGE with [Message] ... content= envelope.
	sysImplTranscript := writeTranscriptJSONL(t, tmpDir, "sys-impl.jsonl", []string{
		systemMessageLine(t, 0, "The following is a <SYSTEM_MESSAGE>\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T04:20:33Z sender=parent-conv priority=MESSAGE_PRIORITY_HIGH content=# Task: Implement Issue #320\n\n- Target Issue: #320"),
	})
	sysReviewReadonly := writeTranscriptJSONL(t, tmpDir, "sys-rev-ro.jsonl", []string{
		systemMessageLine(t, 0, "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T04:24:15Z sender=parent-conv priority=MESSAGE_PRIORITY_HIGH content=# Task: Review PR #324 for Issue #323\n\n- Workspace Mode: readonly (read-only static/diff review)"),
	})
	sysReviewIsolated := writeTranscriptJSONL(t, tmpDir, "sys-rev-iso.jsonl", []string{
		systemMessageLine(t, 0, "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T04:24:15Z sender=parent-conv priority=MESSAGE_PRIORITY_HIGH content=# Task: Review PR #324 for Issue #323\n\n- Workspace Mode: isolated (dedicated isolated worktree)"),
	})
	// Truncated step 0 SYSTEM_MESSAGE falls back to sibling transcript_full.jsonl.
	sysTruncDir := filepath.Join(tmpDir, "sys-trunc-session")
	if err := os.MkdirAll(sysTruncDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sysTruncCompactBytes, err := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "SYSTEM_MESSAGE",
		"content":          "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T04:24:15Z sender=parent content=<truncated 9000 bytes>",
		"truncated_fields": []string{"content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	sysTruncCompact := writeTranscriptJSONL(t, sysTruncDir, "transcript.jsonl", []string{string(sysTruncCompactBytes)})
	_ = writeTranscriptJSONL(t, sysTruncDir, "transcript_full.jsonl", []string{
		systemMessageLine(t, 0, "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T04:24:15Z sender=parent priority=MESSAGE_PRIORITY_HIGH content=# Task: Review PR #324 for Issue #323\n- Workspace Mode: readonly"),
	})
	// Coordinator receiving a later SYSTEM_MESSAGE containing a task header MUST remain RoleCoordinator.
	coordWithLaterSysMsg := writeTranscriptJSONL(t, tmpDir, "coord-later-sys.jsonl", []string{
		userInputLine(t, "Please help me dispatch Issue #320"),
		systemMessageLine(t, 1, "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-01T04:25:00Z sender=task-1 content=# Task: Implement Issue #320"),
	})
	// Non-zero step_index SYSTEM_MESSAGE at line 0 must not elevate to worker.
	nonZeroStepSysMsg := writeTranscriptJSONL(t, tmpDir, "nonzero-sys.jsonl", []string{
		systemMessageLine(t, 2, "<SYSTEM_MESSAGE>\n[Message] content=# Task: Implement Issue #320"),
	})

	// Real worktree .git fixtures for zero-subprocess HEAD inspection in detectRoleFromCwd.
	branchWTGitDir := filepath.Join(tmpDir, "main-repo", ".git", "worktrees", "issue-54")
	detachedWTGitDir := filepath.Join(tmpDir, "main-repo", ".git", "worktrees", "issue-55")
	if err := os.MkdirAll(branchWTGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(detachedWTGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(branchWTGitDir, "HEAD"), []byte("ref: refs/heads/feat/issue-54\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(detachedWTGitDir, "HEAD"), []byte("0123456789abcdef0123456789abcdef01234567\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	branchWTSub := filepath.Join(tmpDir, "andon-worktrees", "issue-54", "andon", "source")
	branchWTRoot := filepath.Join(tmpDir, "andon-worktrees", "issue-54")
	if err := os.MkdirAll(branchWTSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(branchWTRoot, ".git"), []byte("gitdir: "+branchWTGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	detachedWTSub := filepath.Join(tmpDir, "andon-worktrees", "issue-55", "andon", "source")
	detachedWTRoot := filepath.Join(tmpDir, "andon-worktrees", "issue-55")
	if err := os.MkdirAll(detachedWTSub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Exercise relative gitdir: resolution inside .git file.
	if err := os.WriteFile(filepath.Join(detachedWTRoot, ".git"), []byte("gitdir: ../../main-repo/.git/worktrees/issue-55\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	standaloneDetachedRoot := filepath.Join(tmpDir, "andon-worktrees", "issue-56")
	if err := os.MkdirAll(filepath.Join(standaloneDetachedRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(standaloneDetachedRoot, ".git", "HEAD"), []byte("fedcba9876543210fedcba9876543210fedcba98\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name           string
		cwd            string
		transcriptPath string
		want           hook.Role
	}{
		{"implement via transcript", "/repo/main", implTranscript, hook.RoleImplement},
		{"implement quoting review header stays implement", "/Users/dev/andon-worktrees/issue-289", implQuotingReview, hook.RoleImplement},
		{"verify readonly overrides issue worktree cwd", branchWTRoot, verifyReadonly, hook.RoleVerifyReadonly},
		{"verify isolated stays isolated even if issue body quotes readonly", "/Users/dev/andon-worktrees/issue-289", verifyIsolated, hook.RoleVerifyIsolated},
		{"legacy review readonly overrides issue worktree cwd", branchWTRoot, reviewReadonly, hook.RoleVerifyReadonly},
		{"review legacy reuse-impl stays readonly", branchWTRoot, reviewLegacyReuseImpl, hook.RoleVerifyReadonly},
		{"review legacy current in main repo", "/Users/dev/repo", reviewLegacyCurrent, hook.RoleVerifyReadonly},
		{"review isolated stays isolated even if issue body quotes readonly", "/Users/dev/andon-worktrees/issue-289", reviewIsolatedQuotingReadonly, hook.RoleVerifyIsolated},
		{"review legacy new-child stays isolated", "/Users/dev/andon-worktrees/issue-289", reviewLegacyNewChild, hook.RoleVerifyIsolated},
		{"review without workspace mode defaults to readonly (least privilege)", "/Users/dev/repo", reviewNoMode, hook.RoleVerifyReadonly},
		{"double-escaped USER_INPUT stops at first USER_INPUT", branchWTRoot, doubleEscapedTranscript, hook.RoleVerifyReadonly},
		{"huge >64KB USER_INPUT line", branchWTRoot, hugeTranscript, hook.RoleVerifyReadonly},
		{"truncated transcript.jsonl falls back to transcript_full.jsonl", branchWTRoot, truncCompact, hook.RoleVerifyReadonly},
		{"subagent step 0 SYSTEM_MESSAGE implement envelope", "/Users/dev/repo", sysImplTranscript, hook.RoleImplement},
		{"subagent step 0 SYSTEM_MESSAGE review readonly envelope", "/Users/dev/repo", sysReviewReadonly, hook.RoleVerifyReadonly},
		{"subagent step 0 SYSTEM_MESSAGE review isolated envelope", "/Users/dev/repo", sysReviewIsolated, hook.RoleVerifyIsolated},
		{"subagent truncated SYSTEM_MESSAGE falls back to transcript_full.jsonl", "/Users/dev/repo", sysTruncCompact, hook.RoleVerifyReadonly},
		{"coordinator with later SYSTEM_MESSAGE stays coordinator", "/Users/dev/repo", coordWithLaterSysMsg, hook.RoleCoordinator},
		{"non-zero step_index SYSTEM_MESSAGE stays coordinator", "/Users/dev/repo", nonZeroStepSysMsg, hook.RoleCoordinator},
		{"cwd fallback synthetic issue-54 without .git defaults to implement", "/Users/dev/andon-worktrees/issue-54", "", hook.RoleImplement},
		{"cwd fallback branch HEAD inside issue-54 when transcript missing", branchWTRoot, "", hook.RoleImplement},
		{"cwd fallback nested subdir inside branch HEAD issue-54", branchWTSub, filepath.Join(tmpDir, "missing.jsonl"), hook.RoleImplement},
		{"cwd fallback issue-54 when transcript has no task header", branchWTRoot, normalChatTranscript, hook.RoleImplement},
		{"cwd fallback detached HEAD issue-55 resolves to verify-readonly", detachedWTRoot, "", hook.RoleVerifyReadonly},
		{"cwd fallback nested subdir inside detached HEAD issue-55 resolves to verify-readonly", detachedWTSub, "", hook.RoleVerifyReadonly},
		{"cwd fallback detached .git directory issue-56 resolves to verify-readonly", standaloneDetachedRoot, "", hook.RoleVerifyReadonly},
		{"implement transcript overrides detached HEAD cwd", detachedWTRoot, implTranscript, hook.RoleImplement},
		{"invalid zero issue number falls back to coordinator", "/Users/dev/andon-worktrees/issue-0", "", hook.RoleCoordinator},
		{"coordinator normal chat in main workspace", "/Users/dev/repo", normalChatTranscript, hook.RoleCoordinator},
		{"empty payload defaults to coordinator", "", "", hook.RoleCoordinator},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.DetectRole(hook.Payload{
				Cwd:            tc.cwd,
				TranscriptPath: tc.transcriptPath,
			})
			if got != tc.want {
				t.Fatalf("DetectRole(cwd=%q, transcript=%q) = %q, want %q", tc.cwd, tc.transcriptPath, got, tc.want)
			}
		})
	}
}

func TestHookRoleGuard_FourRoleMatrix(t *testing.T) {
	tmpDir := t.TempDir()

	implTranscript := writeTranscriptJSONL(t, tmpDir, "impl.jsonl", []string{
		userInputLine(t, "# Task: Implement Issue #54"),
	})
	verifyReadonlyTranscript := writeTranscriptJSONL(t, tmpDir, "verify-readonly.jsonl", []string{
		userInputLine(t, "# Task: Verify PR #88 for Issue #54\n- Workspace Mode: readonly"),
	})
	verifyNoModeTranscript := writeTranscriptJSONL(t, tmpDir, "verify-nomode.jsonl", []string{
		userInputLine(t, "# Task: Verify PR #88 for Issue #54"),
	})
	verifyIsolatedTranscript := writeTranscriptJSONL(t, tmpDir, "verify-isolated.jsonl", []string{
		userInputLine(t, "# Task: Verify PR #88 for Issue #54\n- Workspace Mode: isolated"),
	})
	coordTranscript := writeTranscriptJSONL(t, tmpDir, "coord.jsonl", []string{
		userInputLine(t, "Please help me dispatch the implementation task for Issue #54"),
	})

	type checkCase struct {
		name     string
		toolName string
		cmdLine  string
		want     string
	}

	runMatrix := func(t *testing.T, label, cwd, transcript string, cases []checkCase) {
		t.Helper()
		t.Run(label, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					var p hook.Payload
					if tc.toolName == "run_command" {
						p = makeRoleRunCmd(tc.cmdLine, cwd, transcript)
					} else {
						p = makeToolPayload(tc.toolName, map[string]any{"Path": filepath.Join(cwd, "a.go")}, cwd, transcript)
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

	// 1. RoleImplement
	implementCases := []checkCase{
		{"deny andon pr close", "run_command", "andon pr close 54 88", "deny"},
		{"deny andon pr close --force (deny beats force_ask)", "run_command", "andon pr close 54 88 --force", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "deny"},
		{"deny andon task implement", "run_command", "andon task implement 55", "deny"},
		{"deny andon task verify", "run_command", "andon task verify 54 88", "deny"},
		{"allow andon pr create", "run_command", "andon pr create --title feat --body-file /tmp/pr.md", "allow"},
		{"allow andon worktree setup", "run_command", "andon worktree setup", "allow"},
		{"allow edit_file", "edit_file", "", "allow"},
		{"allow write_file", "write_file", "", "allow"},
		{"allow git commit", "run_command", "git commit -m 'feat: implement'", "allow"},
	}
	runMatrix(t, "implement_transcript", "/Users/dev/andon-worktrees/issue-54", implTranscript, implementCases)
	runMatrix(t, "implement_cwd_fallback", "/Users/dev/andon-worktrees/issue-54", "", implementCases)

	// 2. RoleVerifyReadonly (explicit readonly, undeclared mode default, AND detached-HEAD issue-<N> cwd fallback)
	detachedMatrixGitDir := filepath.Join(tmpDir, "matrix-main", ".git", "worktrees", "issue-54")
	detachedMatrixWT := filepath.Join(tmpDir, "andon-worktrees", "issue-54")
	if err := os.MkdirAll(detachedMatrixGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(detachedMatrixWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(detachedMatrixGitDir, "HEAD"), []byte("1111111111111111111111111111111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(detachedMatrixWT, ".git"), []byte("gitdir: "+detachedMatrixGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	readonlyCases := []checkCase{
		{"deny edit_file", "edit_file", "", "deny"},
		{"deny write_file", "write_file", "", "deny"},
		{"deny git checkout", "run_command", "git checkout dev", "deny"},
		{"deny git -C checkout", "run_command", "git -C /Users/dev/andon-worktrees/issue-54 checkout dev", "deny"},
		{"deny git switch", "run_command", "git switch -c probe", "deny"},
		{"deny git reset", "run_command", "git reset --hard HEAD", "deny"},
		{"deny git clean", "run_command", "git clean -fd", "deny"},
		{"deny git commit", "run_command", "git commit -m 'wip'", "deny"},
		{"deny git merge", "run_command", "git merge origin/dev", "deny"},
		{"deny git rebase", "run_command", "git rebase origin/dev", "deny"},
		{"deny git cherry-pick", "run_command", "git cherry-pick abc1234", "deny"},
		{"deny git stash", "run_command", "git stash push", "deny"},
		{"deny gh pr checkout", "run_command", "gh pr checkout 88", "deny"},
		{"deny andon worktree setup", "run_command", "andon worktree setup", "deny"},
		{"deny andon pr close", "run_command", "andon pr close 54 88", "deny"},
		{"deny andon pr close --force", "run_command", "andon pr close 54 88 --force", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "deny"},
		{"deny andon pr create", "run_command", "andon pr create --title x --body-file /tmp/a.md", "deny"},
		{"deny andon task implement", "run_command", "andon task implement 55", "deny"},
		{"deny andon task verify", "run_command", "andon task verify 54 88", "deny"},
		{"deny compound fetch then checkout", "run_command", "git fetch origin dev && git checkout dev", "deny"},
		{"allow read_file", "read_file", "", "allow"},
		{"allow git fetch", "run_command", "git fetch origin dev", "allow"},
		{"allow git diff", "run_command", "git diff origin/dev...HEAD", "allow"},
		{"allow git show", "run_command", "git show HEAD:README.md", "allow"},
		{"allow gh pr diff", "run_command", "gh pr diff 88", "allow"},
		{"allow gh pr review", "run_command", "gh pr review 88 --approve --body-file /tmp/r.md", "allow"},
		{"allow tmp node adversarial script", "run_command", "node -e 'console.log(1)'", "allow"},
	}
	runMatrix(t, "verify_readonly_explicit", "/Users/dev/repo", verifyReadonlyTranscript, readonlyCases)
	runMatrix(t, "verify_readonly_undeclared_default", "/Users/dev/repo", verifyNoModeTranscript, readonlyCases)
	runMatrix(t, "verify_readonly_detached_cwd_fallback", detachedMatrixWT, "", readonlyCases)

	// Verify write_file outside detachedMatrixWT (under temp dir for --body-file) is allowed, while writing inside main-repo or worktree is denied.
	if d := hook.Evaluate(makeToolPayload("write_file", map[string]any{"Path": filepath.Join(tmpDir, "review-body.md")}, detachedMatrixWT, ""), hook.DefaultExemptLabels); d.Decision != "allow" {
		t.Fatalf("expected temp body-file write outside worktree allowed for verify-readonly, got %+v", d)
	}
	if d := hook.Evaluate(makeToolPayload("write_file", map[string]any{"Path": filepath.Join(tmpDir, "matrix-main", "hijack.go")}, detachedMatrixWT, ""), hook.DefaultExemptLabels); d.Decision != "deny" {
		t.Fatalf("expected write inside main repo denied from detached worktree, got %+v", d)
	}

	// 3. RoleVerifyIsolated (explicit isolated transcript)
	isolatedCases := []checkCase{
		{"deny andon pr close", "run_command", "andon pr close 54 88", "deny"},
		{"deny andon pr merge", "run_command", "andon pr merge 88", "deny"},
		{"deny andon pr create", "run_command", "andon pr create --title x --body-file /tmp/a.md", "deny"},
		{"deny andon task implement", "run_command", "andon task implement 55", "deny"},
		{"deny andon task verify", "run_command", "andon task verify 54 88", "deny"},
		{"allow andon worktree setup", "run_command", "andon worktree setup", "allow"},
		{"allow gh pr checkout", "run_command", "gh pr checkout 88", "allow"},
		{"allow edit_file", "edit_file", "", "allow"},
		{"allow write_file", "write_file", "", "allow"},
		{"allow git checkout", "run_command", "git checkout -b probe", "allow"},
	}
	runMatrix(t, "verify_isolated_explicit", "/Users/dev/andon-worktrees/issue-54", verifyIsolatedTranscript, isolatedCases)

	// 4. RoleCoordinator
	coordinatorCases := []checkCase{
		{"allow edit_file", "edit_file", "", "allow"},
		{"allow write_file", "write_file", "", "allow"},
		{"allow andon task implement", "run_command", "andon task implement 54", "allow"},
		{"allow andon task verify", "run_command", "andon task verify 54 88", "allow"},
		{"allow andon worktree setup", "run_command", "andon worktree setup", "allow"},
		{"allow andon pr close", "run_command", "andon pr close 54 88", "allow"},
		{"allow andon pr merge", "run_command", "andon pr merge 88", "allow"},
		{"allow git checkout", "run_command", "git checkout dev", "allow"},
		{"force_ask andon pr close --force", "run_command", "andon pr close 54 88 --force", "force_ask"},
	}
	runMatrix(t, "coordinator", "/Users/dev/repo", coordTranscript, coordinatorCases)
}

func TestRunPreToolUse_CamelAndSnakeTranscriptPathAndHooksJSON(t *testing.T) {
	tmpDir := t.TempDir()
	reviewReadonly := writeTranscriptJSONL(t, tmpDir, "review-readonly.jsonl", []string{
		userInputLine(t, "# Task: Review PR #88 for Issue #54\n- Workspace Mode: readonly"),
	})

	camelIn, err := json.Marshal(map[string]any{
		"cwd":            "/Users/dev/andon-worktrees/issue-54",
		"transcriptPath": reviewReadonly,
		"toolCall": map[string]any{
			"name": "edit_file",
			"args": map[string]any{"Path": "/Users/dev/andon-worktrees/issue-54/README.md"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var camelOut bytes.Buffer
	hook.RunPreToolUse(bytes.NewReader(camelIn), &camelOut, hook.DefaultExemptLabels)
	if d := decodeSingleLineDecision(t, camelOut.String()); d.Decision != "deny" {
		t.Fatalf("camelCase transcriptPath: got %+v, want deny", d)
	}

	snakeIn, err := json.Marshal(map[string]any{
		"cwd":             "/Users/dev/andon-worktrees/issue-54",
		"transcript_path": reviewReadonly,
		"toolCall": map[string]any{
			"name": "write_file",
			"args": map[string]any{"Path": "/Users/dev/andon-worktrees/issue-54/new.txt"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var snakeOut bytes.Buffer
	hook.RunPreToolUse(bytes.NewReader(snakeIn), &snakeOut, hook.DefaultExemptLabels)
	if d := decodeSingleLineDecision(t, snakeOut.String()); d.Decision != "deny" {
		t.Fatalf("snake_case transcript_path: got %+v, want deny", d)
	}

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	rawHooks, err := os.ReadFile(filepath.Join(repoRoot, "examples", "hooks.json"))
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
		t.Fatalf("invalid .agents/hooks.json: %v", err)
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
}

func TestHookRoleGuard_AdversarialReviewBlockers(t *testing.T) {
	tmpDir := t.TempDir()

	// Coordinator first message quotes '# Task: Review PR #' and '- Workspace Mode: readonly' inline.
	coordQuotingReview := writeTranscriptJSONL(t, tmpDir, "coord-quote-review.jsonl", []string{
		userInputLine(t, "Please document Issue #318: when the first USER_INPUT contains '# Task: Review PR #' and '- Workspace Mode: readonly', deny edit_file"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: coordQuotingReview}); got != hook.RoleCoordinator {
		t.Fatalf("coordinator quoting review header inline: got %q, want %q", got, hook.RoleCoordinator)
	}
	for _, tc := range []struct {
		name string
		p    hook.Payload
		want string
	}{
		{"edit_file allowed", makeToolPayload("edit_file", map[string]any{"Path": "/Users/dev/repo/README.md"}, "/Users/dev/repo", coordQuotingReview), "allow"},
		{"andon task implement allowed", makeRoleRunCmd("andon task implement 318", "/Users/dev/repo", coordQuotingReview), "allow"},
		{"andon pr close allowed", makeRoleRunCmd("andon pr close 318 320", "/Users/dev/repo", coordQuotingReview), "allow"},
		{"andon pr close --force still force_ask", makeRoleRunCmd("andon pr close 318 320 --force", "/Users/dev/repo", coordQuotingReview), "force_ask"},
	} {
		t.Run("coord_quote_review/"+tc.name, func(t *testing.T) {
			if d := hook.Evaluate(tc.p, hook.DefaultExemptLabels); d.Decision != tc.want {
				t.Fatalf("got %+v, want %q", d, tc.want)
			}
		})
	}

	// Coordinator first message quotes '# Task: Implement Issue #' inline.
	coordQuotingImpl := writeTranscriptJSONL(t, tmpDir, "coord-quote-impl.jsonl", []string{
		userInputLine(t, "Help me debug why role detection for '# Task: Implement Issue #' did not trigger"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: coordQuotingImpl}); got != hook.RoleCoordinator {
		t.Fatalf("coordinator quoting implement header inline: got %q, want %q", got, hook.RoleCoordinator)
	}

	// Attached <USER_REQUEST> tag and zero ID guard
	attachedTag := writeTranscriptJSONL(t, tmpDir, "attached-tag.jsonl", []string{
		userInputLine(t, "<USER_REQUEST># Task: Verify PR #88 for Issue #54\n- Workspace Mode: readonly"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: attachedTag}); got != hook.RoleVerifyReadonly {
		t.Fatalf("attached <USER_REQUEST> verify header: got %q, want %q", got, hook.RoleVerifyReadonly)
	}
	zeroID := writeTranscriptJSONL(t, tmpDir, "zero-id.jsonl", []string{
		userInputLine(t, "# Task: Review PR #0\n- Workspace Mode: readonly"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: zeroID}); got != hook.RoleCoordinator {
		t.Fatalf("zero PR ID should not match: got %q, want %q", got, hook.RoleCoordinator)
	}

	// Compact transcript.jsonl truncates header -> falls back to transcript_full.jsonl
	truncImplDir := filepath.Join(tmpDir, "trunc-impl-header")
	if err := os.MkdirAll(truncImplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	truncImplBytes, err := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "<USER_REQUEST>\nYou are a dispatched worker...\n<truncated 10000 bytes>\n# Task: Review PR #99\n- Workspace Mode: readonly",
		"truncated_fields": []string{"content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	truncImplCompact := writeTranscriptJSONL(t, truncImplDir, "transcript.jsonl", []string{string(truncImplBytes)})
	_ = writeTranscriptJSONL(t, truncImplDir, "transcript_full.jsonl", []string{
		userInputLine(t, "<USER_REQUEST>\n=== TASK ===\n# Task: Implement Issue #289\n\n## Authoritative Issue Snapshot\n# Task: Review PR #99\n- Workspace Mode: readonly"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/andon-worktrees/issue-289", TranscriptPath: truncImplCompact}); got != hook.RoleImplement {
		t.Fatalf("truncated implement transcript.jsonl: got %q, want %q", got, hook.RoleImplement)
	}
}

func TestHookRoleGuard_CwdWorktreePrivilegeEscalationRegressions(t *testing.T) {
	tmpDir := t.TempDir()

	normalChatTranscript := writeTranscriptJSONL(t, tmpDir, "coord-chat.jsonl", []string{
		userInputLine(t, "Please help me review docs/issue-1 notes"),
	})

	// 1. Nested `issue-<N>` subdirectories inside a detached Verify worktree MUST stay RoleVerifyReadonly
	//    (both without inner `.git` and even if inner `testdata/issue-1/.git/HEAD` tries to spoof `ref:`).
	mainGitWorktreeDir := filepath.Join(tmpDir, "main-repo", ".git", "worktrees", "issue-55")
	if err := os.MkdirAll(mainGitWorktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainGitWorktreeDir, "HEAD"), []byte("0123456789abcdef0123456789abcdef01234567\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	deepDetachedWT := filepath.Join(tmpDir, "runs", "level1", "level2", "andon-worktrees", "issue-55")
	nestedPlainIssueDir := filepath.Join(deepDetachedWT, "testdata", "issue-1")
	nestedSpoofGitDir := filepath.Join(deepDetachedWT, "testdata", "issue-2", ".git")
	if err := os.MkdirAll(nestedPlainIssueDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nestedSpoofGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Relative gitdir: (5 levels deep up to tmpDir -> main-repo/.git/worktrees/issue-55).
	if err := os.WriteFile(filepath.Join(deepDetachedWT, ".git"), []byte("gitdir: ../../../../../main-repo/.git/worktrees/issue-55\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedSpoofGitDir, "HEAD"), []byte("ref: refs/heads/feat/spoof\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, nestedCwd := range []string{
		nestedPlainIssueDir,
		filepath.Dir(nestedSpoofGitDir),
	} {
		if got := hook.DetectRole(hook.Payload{Cwd: nestedCwd}); got != hook.RoleVerifyReadonly {
			t.Fatalf("nested issue-<N> dir %q inside detached worktree: got %q, want %q", nestedCwd, got, hook.RoleVerifyReadonly)
		}
		if d := hook.Evaluate(makeToolPayload("write_file", map[string]any{"Path": filepath.Join(nestedCwd, "pwn.go")}, nestedCwd, ""), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("expected write_file denied inside nested dir %q, got %+v", nestedCwd, d)
		}
		if d := hook.Evaluate(makeRoleRunCmd("git checkout -b escape", nestedCwd, ""), hook.DefaultExemptLabels); d.Decision != "deny" {
			t.Fatalf("expected git checkout denied inside nested dir %q, got %+v", nestedCwd, d)
		}
	}

	// 2. Ordinary non-worktree `/Users/dev/repo/docs/issue-1` (and existing repo subdir without `.git`
	//    and not under `andon-worktrees`) MUST stay RoleCoordinator rather than hijacking Coordinator chat.
	realCoordRepoSub := filepath.Join(tmpDir, "coord-repo", "docs", "issue-1")
	if err := os.MkdirAll(filepath.Join(tmpDir, "coord-repo", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "coord-repo", ".git", "HEAD"), []byte("ref: refs/heads/dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realCoordRepoSub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, coordCwd := range []string{
		"/Users/dev/repo/docs/issue-1",
		"/Users/dev/repo/issue-1",
		realCoordRepoSub,
	} {
		for _, tp := range []string{"", normalChatTranscript} {
			if got := hook.DetectRole(hook.Payload{Cwd: coordCwd, TranscriptPath: tp}); got != hook.RoleCoordinator {
				t.Fatalf("non-worktree issue-<N> folder cwd=%q transcript=%q: got %q, want %q", coordCwd, tp, got, hook.RoleCoordinator)
			}
		}
	}

	// 3. Symlinked `cwd` whose lexical depth differs from target + relative `gitdir:` detached worktree -> RoleVerifyReadonly.
	shallowParentLink := filepath.Join(tmpDir, "wt-link")
	directWTLink := filepath.Join(tmpDir, "direct-wt-shortcut")
	if err := os.Symlink(filepath.Dir(deepDetachedWT), shallowParentLink); err == nil {
		symlinkedWT := filepath.Join(shallowParentLink, "issue-55")
		symlinkedNested := filepath.Join(symlinkedWT, "testdata", "issue-1")
		for _, symCwd := range []string{symlinkedWT, symlinkedNested} {
			if got := hook.DetectRole(hook.Payload{Cwd: symCwd}); got != hook.RoleVerifyReadonly {
				t.Fatalf("symlinked cwd %q with relative gitdir: got %q, want %q", symCwd, got, hook.RoleVerifyReadonly)
			}
			if d := hook.Evaluate(makeToolPayload("edit_file", map[string]any{"Path": filepath.Join(symCwd, "a.go")}, symCwd, ""), hook.DefaultExemptLabels); d.Decision != "deny" {
				t.Fatalf("expected edit_file denied via symlinked cwd %q, got %+v", symCwd, d)
			}
		}
	}
	if err := os.Symlink(deepDetachedWT, directWTLink); err == nil {
		if got := hook.DetectRole(hook.Payload{Cwd: directWTLink}); got != hook.RoleVerifyReadonly {
			t.Fatalf("direct symlink shortcut %q to detached worktree: got %q, want %q", directWTLink, got, hook.RoleVerifyReadonly)
		}
	}

	// 4. Existing malformed/unreadable `.git` or missing/empty/malformed `HEAD` fails closed to RoleVerifyReadonly.
	malformedGitWT := filepath.Join(tmpDir, "andon-worktrees", "issue-60")
	emptyGitdirWT := filepath.Join(tmpDir, "andon-worktrees", "issue-61")
	missingHeadWT := filepath.Join(tmpDir, "andon-worktrees", "issue-62")
	emptyHeadWT := filepath.Join(tmpDir, "andon-worktrees", "issue-63")
	emptyRefWT := filepath.Join(tmpDir, "andon-worktrees", "issue-64")
	for _, d := range []string{malformedGitWT, emptyGitdirWT, filepath.Join(missingHeadWT, ".git"), filepath.Join(emptyHeadWT, ".git"), filepath.Join(emptyRefWT, ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(malformedGitWT, ".git"), []byte("not-a-valid-gitdir-pointer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(emptyGitdirWT, ".git"), []byte("gitdir:   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(emptyHeadWT, ".git", "HEAD"), []byte("   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(emptyRefWT, ".git", "HEAD"), []byte("ref:   \n"), 0o644); err != nil {
		t.Fatal(err)
	}

	failClosedCases := []struct {
		name string
		cwd  string
	}{
		{"malformed .git file", malformedGitWT},
		{"empty gitdir target", emptyGitdirWT},
		{"missing HEAD in .git dir", missingHeadWT},
		{"empty HEAD file", emptyHeadWT},
		{"empty symbolic ref target", emptyRefWT},
	}
	for _, tc := range failClosedCases {
		t.Run("fail_closed/"+tc.name, func(t *testing.T) {
			if got := hook.DetectRole(hook.Payload{Cwd: tc.cwd}); got != hook.RoleVerifyReadonly {
				t.Fatalf("%s (%q): got %q, want %q", tc.name, tc.cwd, got, hook.RoleVerifyReadonly)
			}
		})
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadableGitWT := filepath.Join(tmpDir, "andon-worktrees", "issue-65")
		if err := os.MkdirAll(unreadableGitWT, 0o755); err != nil {
			t.Fatal(err)
		}
		gitFile := filepath.Join(unreadableGitWT, ".git")
		if err := os.WriteFile(gitFile, []byte("gitdir: /nonexistent\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(gitFile, 0o644) })
		if got := hook.DetectRole(hook.Payload{Cwd: unreadableGitWT}); got != hook.RoleVerifyReadonly {
			t.Fatalf("unreadable .git file: got %q, want %q", got, hook.RoleVerifyReadonly)
		}
	}
}

func TestHookEvaluate_SelfReviewEnvWrappersReadonlyGitAndClaudePayload(t *testing.T) {
	tmpDir := t.TempDir()
	implTranscript := writeTranscriptJSONL(t, tmpDir, "impl-self-review.jsonl", []string{
		userInputLine(t, "<USER_REQUEST>\n# Task: Implement Issue #77\n</USER_REQUEST>"),
	})
	readonlyTranscript := writeTranscriptJSONL(t, tmpDir, "readonly-git.jsonl", []string{
		userInputLine(t, "<USER_REQUEST>\n# Task: Review PR #91\n- Workspace Mode: readonly\n</USER_REQUEST>"),
	})

	// 1. Implement worker is strictly forbidden from calling `gh pr review` (closes single-account self-approval bypass).
	for _, cmd := range []string{
		"gh pr review 91 --comment -b '## Verdict: APPROVE'",
		"gh pr review 91 --approve --body-file /tmp/r.md",
		"env GH_PAGER=cat gh pr review 91 --comment -b ok",
	} {
		d := hook.Evaluate(makeRoleRunCmd(cmd, "/Users/dev/andon-worktrees/issue-77", implTranscript), hook.DefaultExemptLabels)
		if d.Decision != "deny" || !strings.Contains(d.Reason, "gh pr review") {
			t.Fatalf("expected RoleImplement %q to be denied, got %+v", cmd, d)
		}
	}

	// 2. Leading `env` / `command` wrappers must not bypass gh or role rules; `command -v gh` and dangling `env -u` remain safe (no panic).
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
		d := hook.Evaluate(makeRoleRunCmd(tc.cmd, "/Users/dev/repo", ""), hook.DefaultExemptLabels)
		if d.Decision != tc.want {
			t.Fatalf("wrapper %q: got %+v, want %q", tc.cmd, d, tc.want)
		}
	}

	// 3. Expanded mutating git subcommands are denied for RoleVerifyReadonly.
	for _, gitCmd := range []string{
		"git restore README.md",
		"git apply /tmp/x.patch",
		"git am /tmp/x.mbox",
		"git pull origin main",
		"git rm foo.go",
		"git mv a.go b.go",
	} {
		d := hook.Evaluate(makeRoleRunCmd(gitCmd, "/Users/dev/repo", readonlyTranscript), hook.DefaultExemptLabels)
		if d.Decision != "deny" {
			t.Fatalf("readonly review %q: expected deny, got %+v", gitCmd, d)
		}
	}

	// 4. Claude Code PreToolUse end-to-end wire protocol (`RunPreToolUse` stdin -> stdout `hookSpecificOutput` JSON).
	claudeReadonlyLine, err := json.Marshal(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": "# Task: Review PR #91\n- Workspace Mode: readonly\n",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	claudeReadonlyTranscript := writeTranscriptJSONL(t, tmpDir, "claude-readonly.jsonl", []string{string(claudeReadonlyLine)})

	claudePayloads := []struct {
		name           string
		raw            string
		wantPerm       string // "" expects `{}` passthrough; otherwise expects hookSpecificOutput.permissionDecision
		wantReasonPart string
	}{
		{
			name:           "claude bash gh pr merge denied with hookSpecificOutput",
			raw:            `{"hook_event_name":"PreToolUse","cwd":"/Users/dev/repo","tool_name":"Bash","tool_input":{"command":"gh pr merge 91 --squash"}}`,
			wantPerm:       "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:           "claude coordinator force close mapped to permissionDecision ask",
			raw:            `{"hook_event_name":"PreToolUse","cwd":"/Users/dev/repo","tool_name":"Bash","tool_input":{"command":"andon pr close 77 91 --force"}}`,
			wantPerm:       "ask",
			wantReasonPart: "--force",
		},
		{
			name:           "claude readonly edit denied via transcript_path",
			raw:            `{"hook_event_name":"PreToolUse","cwd":"/Users/dev/repo","transcript_path":` + strconvQuote(claudeReadonlyTranscript) + `,"tool_name":"Edit","tool_input":{"file_path":"README.md"}}`,
			wantPerm:       "deny",
			wantReasonPart: "Edit",
		},
		{
			name:           "claude readonly git restore denied",
			raw:            `{"hook_event_name":"PreToolUse","cwd":"/Users/dev/repo","transcript_path":` + strconvQuote(claudeReadonlyTranscript) + `,"tool_name":"Bash","tool_input":{"command":"git restore README.md"}}`,
			wantPerm:       "deny",
			wantReasonPart: "git restore",
		},
		{
			name:     "claude readonly gh pr review allowed with empty JSON passthrough",
			raw:      `{"hook_event_name":"PreToolUse","cwd":"/Users/dev/repo","transcript_path":` + strconvQuote(claudeReadonlyTranscript) + `,"tool_name":"Bash","tool_input":{"command":"gh pr review 91 --comment -b ok"}}`,
			wantPerm: "",
		},
		{
			name:     "claude bash dangling env -u fails open without panic",
			raw:      `{"hook_event_name":"PreToolUse","cwd":"/Users/dev/repo","tool_name":"Bash","tool_input":{"command":"git status && env -u"}}`,
			wantPerm: "",
		},
	}
	for _, tc := range claudePayloads {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			hook.RunPreToolUse(strings.NewReader(tc.raw), &out, hook.DefaultExemptLabels)
			rawLine := strings.TrimSuffix(out.String(), "\n")
			if strings.Contains(rawLine, "\n") {
				t.Fatalf("expected single-line JSON on stdout, got: %q", out.String())
			}
			if tc.wantPerm == "" {
				if rawLine != "{}" {
					t.Fatalf("expected `{}` passthrough on Claude Code allow so native permissions are preserved, got: %s", rawLine)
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
}

func TestHookRoleGuard_DesignRoleLabelAntiBypassAndWireFormats(t *testing.T) {
	tmpDir := t.TempDir()

	// Real git-like repo root inside tmpDir to test RepoRoot containment + symlink escape + sibling temp writes.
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

	// 1. RoleDesign detection across Antigravity USER_INPUT, SYSTEM_MESSAGE, Claude Code, truncation, quoting, and zero-ID guard.
	designTranscript := writeTranscriptJSONL(t, tmpDir, "design-67.jsonl", []string{
		userInputLine(t, "# Task: Design Issue #67\n\n- Target Issue: #67\n\n## Current Issue Snapshot\n# Task: Implement Issue #54\n# Task: Review PR #88\n- Workspace Mode: isolated"),
	})
	sysDesignTranscript := writeTranscriptJSONL(t, tmpDir, "sys-design.jsonl", []string{
		systemMessageLine(t, 0, "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-05T13:00:00Z sender=parent priority=MESSAGE_PRIORITY_HIGH content=# Task: Design Issue #67\n\n- Target Issue: #67"),
	})
	attachedDesignTranscript := writeTranscriptJSONL(t, tmpDir, "attached-design.jsonl", []string{
		userInputLine(t, "<USER_REQUEST># Task: Design Issue #67\n"),
	})
	claudeDesignLine, err := json.Marshal(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": "# Task: Design Issue #67\n\n- Target Issue: #67\n",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	claudeDesignTranscript := writeTranscriptJSONL(t, tmpDir, "claude-design.jsonl", []string{string(claudeDesignLine)})

	designTruncDir := filepath.Join(tmpDir, "design-trunc")
	if err := os.MkdirAll(designTruncDir, 0o755); err != nil {
		t.Fatal(err)
	}
	designTruncBytes, err := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "<USER_REQUEST>\n<truncated 8000 bytes>\n",
		"truncated_fields": []string{"content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	designTruncCompact := writeTranscriptJSONL(t, designTruncDir, "transcript.jsonl", []string{string(designTruncBytes)})
	_ = writeTranscriptJSONL(t, designTruncDir, "transcript_full.jsonl", []string{
		userInputLine(t, "# Task: Design Issue #67\n\n- Target Issue: #67"),
	})

	zeroDesignTranscript := writeTranscriptJSONL(t, tmpDir, "design-zero.jsonl", []string{
		userInputLine(t, "# Task: Design Issue #0\n"),
	})
	coordQuotingDesign := writeTranscriptJSONL(t, tmpDir, "coord-quote-design.jsonl", []string{
		userInputLine(t, "Please add detection for '# Task: Design Issue #67' in role.go"),
	})
	implQuotingDesign := writeTranscriptJSONL(t, tmpDir, "impl-quote-design.jsonl", []string{
		userInputLine(t, "# Task: Implement Issue #67\n\n## Authoritative Issue Snapshot\n# Task: Design Issue #67"),
	})

	detectCases := []struct {
		name           string
		cwd            string
		transcriptPath string
		want           hook.Role
	}{
		{"design USER_INPUT quoting other headers", repoRoot, designTranscript, hook.RoleDesign},
		{"design overrides task worktree cwd", "/Users/dev/andon-worktrees/issue-67", designTranscript, hook.RoleDesign},
		{"design step 0 SYSTEM_MESSAGE envelope", repoRoot, sysDesignTranscript, hook.RoleDesign},
		{"design attached USER_REQUEST tag", repoRoot, attachedDesignTranscript, hook.RoleDesign},
		{"design Claude Code user transcript", repoRoot, claudeDesignTranscript, hook.RoleDesign},
		{"design truncated transcript falls back to transcript_full.jsonl", repoRoot, designTruncCompact, hook.RoleDesign},
		{"design zero issue number stays coordinator", repoRoot, zeroDesignTranscript, hook.RoleCoordinator},
		{"coordinator quoting design header inline stays coordinator", repoRoot, coordQuotingDesign, hook.RoleCoordinator},
		{"implement quoting design header stays implement", repoRoot, implQuotingDesign, hook.RoleImplement},
	}
	for _, tc := range detectCases {
		t.Run("detect/"+tc.name, func(t *testing.T) {
			got := hook.DetectRole(hook.Payload{Cwd: tc.cwd, TranscriptPath: tc.transcriptPath})
			if got != tc.want {
				t.Fatalf("DetectRole = %q, want %q", got, tc.want)
			}
		})
	}

	// 2. RoleDesign write-tool containment (blocks inside RepoRoot, relative paths, non-tmp paths, symlinks; allows temp files outside RepoRoot).
	writeCases := []struct {
		name     string
		toolName string
		cwd      string
		args     map[string]any
		want     string
	}{
		{"deny write_file inside RepoRoot", "write_file", repoRoot, map[string]any{"Path": filepath.Join(repoRoot, "README.md")}, "deny"},
		{"deny edit_file from nested subdir targeting repo root file", "edit_file", subDir, map[string]any{"Path": filepath.Join(repoRoot, "go.mod")}, "deny"},
		{"deny Claude Edit relative path", "Edit", repoRoot, map[string]any{"file_path": "source/hook/gate.go"}, "deny"},
		{"deny Claude Write inside RepoRoot", "Write", repoRoot, map[string]any{"file_path": filepath.Join(repoRoot, "new.go")}, "deny"},
		{"deny Claude MultiEdit inside RepoRoot", "MultiEdit", repoRoot, map[string]any{"file_path": filepath.Join(repoRoot, "a.go")}, "deny"},
		{"deny Claude NotebookEdit inside RepoRoot", "NotebookEdit", repoRoot, map[string]any{"notebook_path": filepath.Join(repoRoot, "n.ipynb")}, "deny"},
		{"deny write_file missing path", "write_file", repoRoot, map[string]any{}, "deny"},
		{"deny write_file empty cwd", "write_file", "", map[string]any{"Path": filepath.Join(outsideTmpDir, "draft.md")}, "deny"},
		{"deny write_file outside temp dir", "write_file", repoRoot, map[string]any{"Path": "/Users/dev/.bashrc"}, "deny"},
		{"deny symlink escape from temp dir into RepoRoot", "write_file", repoRoot, map[string]any{"Path": filepath.Join(symlinkIntoRepo, "hijack.go")}, "deny"},
		{"allow write_file temp file outside RepoRoot for body-file", "write_file", repoRoot, map[string]any{"Path": filepath.Join(outsideTmpDir, "issue-67.md")}, "allow"},
		{"allow Claude Write temp file outside RepoRoot", "Write", subDir, map[string]any{"file_path": filepath.Join(outsideTmpDir, "issue-67.md")}, "allow"},
		{"allow read_file inside RepoRoot", "read_file", repoRoot, map[string]any{"Path": filepath.Join(repoRoot, "README.md")}, "allow"},
	}
	for _, tc := range writeCases {
		t.Run("design_write/"+tc.name, func(t *testing.T) {
			p := makeToolPayload(tc.toolName, tc.args, tc.cwd, designTranscript)
			got := hook.Evaluate(p, hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("tool=%s args=%v: got %+v, want %q", tc.toolName, tc.args, got, tc.want)
			}
		})
	}

	// 3. RoleDesign shell command boundary (git, gh, andon, admin commands, and state:blocked vs unauthorized labels).
	designCmdCases := []struct {
		name string
		cmd  string
		want string
	}{
		// Blocked git mutations
		{"deny git commit", "git commit -m 'bad'", "deny"},
		{"deny git add", "git add .", "deny"},
		{"deny git push", "git push origin dev", "deny"},
		{"deny git checkout", "git checkout -b feat/x", "deny"},
		{"deny git switch", "git switch dev", "deny"},
		{"deny git reset", "git reset --hard", "deny"},
		{"deny git restore", "git restore README.md", "deny"},
		{"deny git revert", "git revert HEAD", "deny"},
		{"deny git -C commit", "git -C /repo commit -m x", "deny"},
		// Allowed read-only git
		{"allow git status", "git status", "allow"},
		{"allow git diff", "git diff HEAD~1", "allow"},
		{"allow git show", "git show HEAD:README.md", "allow"},
		{"allow git log", "git log -n 5", "allow"},
		{"allow git grep", "git grep RoleDesign", "allow"},
		{"allow git fetch", "git fetch origin dev", "allow"},
		// Blocked gh / andon commands
		{"deny gh pr checkout", "gh pr checkout 88", "deny"},
		{"deny gh pr review", "gh pr review 88 --comment -b ok", "deny"},
		{"deny gh pr create", "gh pr create --title x --body-file /tmp/p.md", "deny"},
		{"deny gh pr create even with exempt label", "gh pr create --title x --label exempt:trivial", "deny"},
		{"deny gh pr merge", "gh pr merge 88 --squash", "deny"},
		{"deny andon worktree setup", "andon worktree setup", "deny"},
		{"deny andon pr create", "andon pr create --title x --body-file /tmp/p.md", "deny"},
		{"deny andon pr close", "andon pr close 67 88", "deny"},
		{"deny andon pr close --force", "andon pr close 67 88 --force", "deny"},
		{"deny andon pr merge", "andon pr merge 88", "deny"},
		{"deny andon task design", "andon task design 67", "deny"},
		{"deny andon task implement", "andon task implement 67", "deny"},
		{"deny andon task review", "andon task review 67 88", "deny"},
		{"deny andon auto", "andon auto", "deny"},
		{"deny andon auto --dry-run=false", "andon auto --dry-run=false", "deny"},
		{"deny andon auto -- --dry-run", "andon auto -- --dry-run", "deny"},
		{"deny andon init", "andon init", "deny"},
		{"deny andon clear", "andon clear", "deny"},
		{"deny andon update", "andon update", "deny"},
		{"deny andon skill install", "andon skill install", "deny"},
		{"deny andon skill uninstall", "andon skill uninstall", "deny"},
		// Allowed andon commands
		{"allow andon issue update", "andon issue update 67 --body-file /tmp/issue-67.md", "allow"},
		{"allow andon status", "andon status --json", "allow"},
		{"allow andon doctor", "andon doctor --json", "allow"},
		{"allow andon auto --dry-run", "andon auto --dry-run", "allow"},
		{"allow andon auto --help", "andon auto --help", "allow"},
		{"allow andon task design --help", "andon task design --help", "allow"},
		{"allow andon init --help", "andon init --help", "allow"},
		// Allowed gh issue edit for bound Issue #67 state:blocked
		{"allow gh issue edit bound issue add state:blocked", "gh issue edit 67 --add-label state:blocked", "allow"},
		{"allow gh issue edit hash-prefixed bound issue add state:blocked", "gh issue edit #67 --add-label state:blocked", "allow"},
		{"allow gh issue edit URL bound issue add state:blocked", "gh issue edit https://github.com/AwayerCode/Andon/issues/67 --add-label state:blocked", "allow"},
		{"allow gh issue edit flag before issue num", "gh issue edit --add-label=state:blocked 67", "allow"},
		{"allow gh issue edit add state:blocked and remove conflicting state:*", "gh issue edit 67 --add-label state:blocked --remove-label state:in-progress", "allow"},
		{"allow gh issue edit add state:blocked and remove multiple conflicting state:*", "gh issue edit 67 --add-label state:blocked --remove-label state:ready,state:in-progress", "allow"},
		{"allow gh issue edit non-pipeline label", "gh issue edit 67 --add-label P1", "allow"},
		{"allow gh issue comment", "gh issue comment 67 --body 'ambiguous requirement'", "allow"},
		// Blocked gh issue edit pipeline label tampering for RoleDesign
		{"deny gh issue edit add stage:implement", "gh issue edit 67 --add-label stage:implement", "deny"},
		{"deny gh issue edit add stage:verify", "gh issue edit 67 --add-label=stage:verify", "deny"},
		{"deny gh issue edit remove stage:design", "gh issue edit 67 --remove-label stage:design", "deny"},
		{"deny gh issue edit add state:blocked with remove stage:design", "gh issue edit 67 --add-label state:blocked --remove-label stage:design", "deny"},
		{"deny gh issue edit add state:ready", "gh issue edit 67 --add-label state:ready", "deny"},
		{"deny gh issue edit add state:in-progress", "gh issue edit 67 --add-label state:in-progress", "deny"},
		{"deny gh issue edit add state:done", "gh issue edit 67 --add-label state:done", "deny"},
		{"deny gh issue edit case bypass State:Done", "gh issue edit 67 --add-label State:Done", "deny"},
		{"deny gh issue edit comma list sneaking stage:implement", "gh issue edit 67 --add-label state:blocked,stage:implement", "deny"},
		{"deny gh issue edit comma list sneaking state:done", "gh issue edit 67 --add-label state:blocked,state:done", "deny"},
		{"deny gh issue edit remove state:blocked", "gh issue edit 67 --remove-label state:blocked", "deny"},
		{"deny gh issue edit add and remove state:blocked", "gh issue edit 67 --add-label state:blocked --remove-label state:blocked", "deny"},
		{"deny gh issue edit remove state:in-progress without adding state:blocked", "gh issue edit 67 --remove-label state:in-progress", "deny"},
		{"deny gh issue edit state:blocked on unbound issue", "gh issue edit 99 --add-label state:blocked", "deny"},
		{"deny gh issue edit state:blocked on multiple issues", "gh issue edit 67 99 --add-label state:blocked", "deny"},
		{"deny gh issue edit state:blocked with body flag", "gh issue edit 67 --add-label state:blocked --body 'bypass'", "deny"},
		{"deny compound state:blocked then git commit", "gh issue edit 67 --add-label state:blocked && git commit -m x", "deny"},
	}
	for _, tc := range designCmdCases {
		t.Run("design_cmd/"+tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRoleRunCmd(tc.cmd, repoRoot, designTranscript), hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("cmd=%q: got %+v, want %q", tc.cmd, got, tc.want)
			}
		})
	}

	// 4. Label anti-bypass & admin/auto/task-design guard across Implement, ReviewReadonly, ReviewIsolated, and Coordinator.
	implTranscript := writeTranscriptJSONL(t, tmpDir, "impl-67.jsonl", []string{
		userInputLine(t, "# Task: Implement Issue #67"),
	})
	reviewReadonlyTranscript := writeTranscriptJSONL(t, tmpDir, "rev-ro-67.jsonl", []string{
		userInputLine(t, "# Task: Review PR #88 for Issue #67\n- Workspace Mode: readonly"),
	})
	reviewIsolatedTranscript := writeTranscriptJSONL(t, tmpDir, "rev-iso-67.jsonl", []string{
		userInputLine(t, "# Task: Review PR #88 for Issue #67\n- Workspace Mode: isolated"),
	})

	nonCoordRoles := []struct {
		name       string
		cwd        string
		transcript string
	}{
		{"implement", "/Users/dev/andon-worktrees/issue-67", implTranscript},
		{"review_readonly", repoRoot, reviewReadonlyTranscript},
		{"review_isolated", "/Users/dev/andon-worktrees/issue-67", reviewIsolatedTranscript},
	}
	nonCoordBlocked := []string{
		"gh issue edit 67 --add-label state:done",
		"gh issue edit 67 --add-label stage:verify",
		"gh issue edit 67 --add-label state:blocked",
		"gh issue edit 67 --remove-label stage:implement",
		"gh issue edit 67 --add-label=State:Ready",
		"gh -R owner/repo issue edit 67 --remove-label state:in-progress",
		"env GH_PAGER=cat gh issue edit 67 --add-label P1,stage:done",
		"andon task design 67",
		"andon auto",
		"andon init",
		"andon clear",
		"andon update",
		"andon skill install",
		"andon skill uninstall",
	}
	for _, r := range nonCoordRoles {
		for _, cmd := range nonCoordBlocked {
			t.Run(r.name+"/deny_"+cmd, func(t *testing.T) {
				got := hook.Evaluate(makeRoleRunCmd(cmd, r.cwd, r.transcript), hook.DefaultExemptLabels)
				if got.Decision != "deny" {
					t.Fatalf("role=%s cmd=%q: got %+v, want deny", r.name, cmd, got)
				}
			})
		}
		for _, allowed := range []string{
			"gh issue edit 67 --add-label P1",
			"andon auto --dry-run",
			"andon auto --help",
		} {
			t.Run(r.name+"/allow_"+allowed, func(t *testing.T) {
				got := hook.Evaluate(makeRoleRunCmd(allowed, r.cwd, r.transcript), hook.DefaultExemptLabels)
				if got.Decision != "allow" {
					t.Fatalf("role=%s cmd=%q: got %+v, want allow", r.name, allowed, got)
				}
			})
		}
	}

	// Coordinator retains permission for task design, auto, admin commands, and triage label updates.
	for _, coordCmd := range []string{
		"andon task design 67",
		"andon auto",
		"andon init",
		"andon clear",
		"andon update",
		"andon skill install",
		"gh issue edit 67 --add-label state:ready --remove-label state:blocked",
	} {
		t.Run("coordinator/allow_"+coordCmd, func(t *testing.T) {
			got := hook.Evaluate(makeRoleRunCmd(coordCmd, repoRoot, ""), hook.DefaultExemptLabels)
			if got.Decision != "allow" {
				t.Fatalf("coordinator cmd=%q: got %+v, want allow", coordCmd, got)
			}
		})
	}

	// 5. End-to-end RunPreToolUse wire protocol for both Antigravity and Claude Code formats.
	agyPayloads := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "antigravity design deny stage:implement",
			raw:  `{"cwd":` + strconvQuote(repoRoot) + `,"transcriptPath":` + strconvQuote(designTranscript) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"gh issue edit 67 --add-label stage:implement"}}}`,
			want: "deny",
		},
		{
			name: "antigravity design allow state:blocked",
			raw:  `{"cwd":` + strconvQuote(repoRoot) + `,"transcriptPath":` + strconvQuote(designTranscript) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"gh issue edit 67 --add-label state:blocked"}}}`,
			want: "allow",
		},
		{
			name: "antigravity design allow andon issue update",
			raw:  `{"cwd":` + strconvQuote(repoRoot) + `,"transcriptPath":` + strconvQuote(designTranscript) + `,"toolCall":{"name":"run_command","args":{"CommandLine":"andon issue update 67 --body-file /tmp/issue-67.md"}}}`,
			want: "allow",
		},
		{
			name: "antigravity design deny write_file inside RepoRoot",
			raw:  `{"cwd":` + strconvQuote(repoRoot) + `,"transcriptPath":` + strconvQuote(designTranscript) + `,"toolCall":{"name":"write_file","args":{"Path":` + strconvQuote(filepath.Join(repoRoot, "README.md")) + `}}}`,
			want: "deny",
		},
	}
	for _, tc := range agyPayloads {
		t.Run("wire/"+tc.name, func(t *testing.T) {
			var out bytes.Buffer
			hook.RunPreToolUse(strings.NewReader(tc.raw), &out, hook.DefaultExemptLabels)
			d := decodeSingleLineDecision(t, out.String())
			if d.Decision != tc.want {
				t.Fatalf("got %+v, want %q", d, tc.want)
			}
		})
	}

	claudeDesignPayloads := []struct {
		name     string
		raw      string
		wantPerm string // "" expects `{}` passthrough
	}{
		{
			name:     "claude design deny Edit inside RepoRoot",
			raw:      `{"hook_event_name":"PreToolUse","cwd":` + strconvQuote(repoRoot) + `,"transcript_path":` + strconvQuote(claudeDesignTranscript) + `,"tool_name":"Edit","tool_input":{"file_path":` + strconvQuote(filepath.Join(repoRoot, "source/hook/gate.go")) + `}}`,
			wantPerm: "deny",
		},
		{
			name:     "claude design allow Write in temp dir outside RepoRoot",
			raw:      `{"hook_event_name":"PreToolUse","cwd":` + strconvQuote(repoRoot) + `,"transcript_path":` + strconvQuote(claudeDesignTranscript) + `,"tool_name":"Write","tool_input":{"file_path":` + strconvQuote(filepath.Join(outsideTmpDir, "issue-67.md")) + `}}`,
			wantPerm: "",
		},
		{
			name:     "claude design deny gh issue edit stage:implement",
			raw:      `{"hook_event_name":"PreToolUse","cwd":` + strconvQuote(repoRoot) + `,"transcript_path":` + strconvQuote(claudeDesignTranscript) + `,"tool_name":"Bash","tool_input":{"command":"gh issue edit 67 --add-label stage:implement"}}`,
			wantPerm: "deny",
		},
		{
			name:     "claude design allow gh issue edit state:blocked",
			raw:      `{"hook_event_name":"PreToolUse","cwd":` + strconvQuote(repoRoot) + `,"transcript_path":` + strconvQuote(claudeDesignTranscript) + `,"tool_name":"Bash","tool_input":{"command":"gh issue edit 67 --add-label state:blocked"}}`,
			wantPerm: "",
		},
		{
			name:     "claude design deny gh pr review",
			raw:      `{"hook_event_name":"PreToolUse","cwd":` + strconvQuote(repoRoot) + `,"transcript_path":` + strconvQuote(claudeDesignTranscript) + `,"tool_name":"Bash","tool_input":{"command":"gh pr review 88 --comment -b ok"}}`,
			wantPerm: "deny",
		},
	}
	for _, tc := range claudeDesignPayloads {
		t.Run("wire/"+tc.name, func(t *testing.T) {
			var out bytes.Buffer
			hook.RunPreToolUse(strings.NewReader(tc.raw), &out, hook.DefaultExemptLabels)
			rawLine := strings.TrimSuffix(out.String(), "\n")
			if tc.wantPerm == "" {
				if rawLine != "{}" {
					t.Fatalf("expected `{}` passthrough, got %q", rawLine)
				}
				return
			}
			var env struct {
				HookSpecificOutput *struct {
					HookEventName      string `json:"hookEventName"`
					PermissionDecision string `json:"permissionDecision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(rawLine), &env); err != nil {
				t.Fatalf("invalid Claude JSON %q: %v", rawLine, err)
			}
			if env.HookSpecificOutput == nil || env.HookSpecificOutput.HookEventName != "PreToolUse" || env.HookSpecificOutput.PermissionDecision != tc.wantPerm {
				t.Fatalf("unexpected Claude response: %s", rawLine)
			}
		})
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestDetectRole_PrefixFirstTruncationAndBoundedPreamble(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Truncated Verify prompt where "- Workspace Mode: isolated" was cut out -> falls back to transcript_full.jsonl -> RoleVerifyIsolated.
	verifyCutDir := filepath.Join(tmpDir, "verify-cut-mode")
	if err := os.MkdirAll(verifyCutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	verifyCutCompactBytes, err := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "<USER_REQUEST>\n# Task: Verify PR #88 for Issue #54\n<truncated 12000 bytes>\n",
		"truncated_fields": []string{"content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifyCutCompact := writeTranscriptJSONL(t, verifyCutDir, "transcript.jsonl", []string{string(verifyCutCompactBytes)})
	_ = writeTranscriptJSONL(t, verifyCutDir, "transcript_full.jsonl", []string{
		userInputLine(t, "<USER_REQUEST>\n# Task: Verify PR #88 for Issue #54\n- Workspace Mode: isolated (dedicated isolated worktree)\n\n## Authoritative Issue Snapshot\nbody"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: verifyCutCompact}); got != hook.RoleVerifyIsolated {
		t.Fatalf("truncated verify missing mode: got %q, want %q", got, hook.RoleVerifyIsolated)
	}

	// 1b. Truncated Verify prompt where "- Workspace Mode: <truncated ...>" appears on the mode line -> falls back to transcript_full.jsonl.
	verifyInlineCutDir := filepath.Join(tmpDir, "verify-inline-cut-mode")
	if err := os.MkdirAll(verifyInlineCutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	verifyInlineCutBytes, err := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "# Task: Verify PR #88 for Issue #54\n- Workspace Mode: <truncated 500 bytes>\n",
		"truncated_fields": []string{"content"},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifyInlineCut := writeTranscriptJSONL(t, verifyInlineCutDir, "transcript.jsonl", []string{string(verifyInlineCutBytes)})
	_ = writeTranscriptJSONL(t, verifyInlineCutDir, "transcript_full.jsonl", []string{
		userInputLine(t, "# Task: Verify PR #88 for Issue #54\n- Workspace Mode: isolated"),
	})
	if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: verifyInlineCut}); got != hook.RoleVerifyIsolated {
		t.Fatalf("truncated verify inline mode cut: got %q, want %q", got, hook.RoleVerifyIsolated)
	}

	// 2. Compact prefix resolves RoleImplement, RoleDesign, explicit RoleVerifyIsolated, explicit RoleVerifyReadonly,
	//    and complete non-task Coordinator prefix -> must SKIP transcript_full.jsonl (proven by conflicting sentinel in transcript_full.jsonl).
	longNonTaskPrefix := strings.Repeat("ordinary coordinator line\n", 150) + "<truncated 500000 bytes>\n"
	skipFullCases := []struct {
		name           string
		compactContent string
		fullPoison     string
		want           hook.Role
	}{
		{
			name:           "implement resolved from compact prefix",
			compactContent: "<USER_REQUEST>\n# Task: Implement Issue #99\n\n## Authoritative Issue Snapshot\n<truncated 500000 bytes>\n",
			fullPoison:     "# Task: Verify PR #999 for Issue #99\n- Workspace Mode: readonly",
			want:           hook.RoleImplement,
		},
		{
			name:           "design resolved from compact prefix",
			compactContent: "<USER_REQUEST>\n# Task: Design Issue #99\n\n## Current Issue Snapshot\n<truncated 500000 bytes>\n",
			fullPoison:     "# Task: Verify PR #999 for Issue #99\n- Workspace Mode: readonly",
			want:           hook.RoleDesign,
		},
		{
			name:           "verify isolated resolved from compact prefix",
			compactContent: "<USER_REQUEST>\n# Task: Verify PR #100 for Issue #99\n- Workspace Mode: isolated\n\n## Authoritative Issue Snapshot\n<truncated 500000 bytes>\n",
			fullPoison:     "# Task: Verify PR #100 for Issue #99\n- Workspace Mode: readonly",
			want:           hook.RoleVerifyIsolated,
		},
		{
			name:           "verify readonly resolved from compact prefix",
			compactContent: "<USER_REQUEST>\n# Task: Verify PR #100 for Issue #99\n- Workspace Mode: readonly\n\n## Authoritative Issue Snapshot\n<truncated 500000 bytes>\n",
			fullPoison:     "# Task: Verify PR #100 for Issue #99\n- Workspace Mode: isolated",
			want:           hook.RoleVerifyReadonly,
		},
		{
			name:           "verify snapshot before truncation keeps readonly without opening full",
			compactContent: "<USER_REQUEST>\n# Task: Verify PR #100 for Issue #99\n## Authoritative Issue Snapshot\n<truncated 500000 bytes>\n",
			fullPoison:     "# Task: Verify PR #100 for Issue #99\n- Workspace Mode: isolated",
			want:           hook.RoleVerifyReadonly,
		},
		{
			name:           "coordinator complete header window skips full",
			compactContent: longNonTaskPrefix,
			fullPoison:     "# Task: Verify PR #999 for Issue #99\n- Workspace Mode: readonly",
			want:           hook.RoleCoordinator,
		},
	}

	for _, tc := range skipFullCases {
		t.Run("skip_full/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			compactBytes, err := json.Marshal(map[string]any{
				"step_index":       0,
				"type":             "USER_INPUT",
				"content":          tc.compactContent,
				"truncated_fields": []string{"content"},
			})
			if err != nil {
				t.Fatal(err)
			}
			compactPath := writeTranscriptJSONL(t, dir, "transcript.jsonl", []string{string(compactBytes)})
			_ = writeTranscriptJSONL(t, dir, "transcript_full.jsonl", []string{
				userInputLine(t, tc.fullPoison),
			})
			got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: compactPath})
			if got != tc.want {
				t.Fatalf("got %q, want %q (transcript_full.jsonl should have been skipped)", got, tc.want)
			}
		})
	}

	// 3. Bounded preamble scanning: >64 lines or >256 KiB of non-USER entries stops before trailing USER_INPUT.
	t.Run("preamble_line_bound", func(t *testing.T) {
		lines := make([]string, 0, 80)
		for i := 0; i < 75; i++ {
			b, err := json.Marshal(map[string]any{
				"step_index": i,
				"type":       "PLANNER_RESPONSE",
				"content":    "thinking...",
			})
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
		lines = append(lines, userInputLine(t, "# Task: Verify PR #88 for Issue #54\n- Workspace Mode: readonly"))
		p := writeTranscriptJSONL(t, tmpDir, "many-preamble.jsonl", lines)
		if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: p}); got != hook.RoleCoordinator {
			t.Fatalf("expected preamble line bound to stop before line 75 USER_INPUT, got %q", got)
		}
	})

	t.Run("preamble_byte_bound_10mb", func(t *testing.T) {
		p := filepath.Join(tmpDir, "10mb-non-user.jsonl")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		chunk := strings.Repeat("a", 32*1024)
		lineBytes, err := json.Marshal(map[string]any{
			"step_index": 0,
			"type":       "PLANNER_RESPONSE",
			"content":    chunk,
		})
		if err != nil {
			t.Fatal(err)
		}
		lineWithNL := append(lineBytes, '\n')
		// Write ~10 MB of non-USER_INPUT entries, followed by a late USER_INPUT.
		for i := 0; i < 320; i++ {
			if _, err := f.Write(lineWithNL); err != nil {
				t.Fatal(err)
			}
		}
		lateUser := userInputLine(t, "# Task: Verify PR #88 for Issue #54\n- Workspace Mode: readonly") + "\n"
		if _, err := f.WriteString(lateUser); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()

		if got := hook.DetectRole(hook.Payload{Cwd: "/Users/dev/repo", TranscriptPath: p}); got != hook.RoleCoordinator {
			t.Fatalf("expected 10MB preamble byte bound to stop before trailing USER_INPUT, got %q", got)
		}
	})
}

func BenchmarkDetectRole_TranscriptScaling(b *testing.B) {
	tmpDir := b.TempDir()

	// 1. Small baseline transcript.
	smallPath := filepath.Join(tmpDir, "small.jsonl")
	smallLine, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    "# Task: Implement Issue #99\n\n- Target Issue: #99",
	})
	if err := os.WriteFile(smallPath, append(smallLine, '\n'), 0o644); err != nil {
		b.Fatal(err)
	}

	// 2. 10 MB transcript with only non-USER_INPUT entries.
	tenMBPath := filepath.Join(tmpDir, "10mb-non-user.jsonl")
	f10, err := os.Create(tenMBPath)
	if err != nil {
		b.Fatal(err)
	}
	plannerLine, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "PLANNER_RESPONSE",
		"content":    strings.Repeat("output ", 4000),
	})
	plannerLine = append(plannerLine, '\n')
	for i := 0; i < 360; i++ {
		if _, err := f10.Write(plannerLine); err != nil {
			b.Fatal(err)
		}
	}
	_ = f10.Close()

	// 3. 540 KB truncated Implement prompt (resolved from compact transcript.jsonl prefix without opening transcript_full.jsonl).
	truncImplDir := filepath.Join(tmpDir, "trunc-540kb-impl")
	if err := os.MkdirAll(truncImplDir, 0o755); err != nil {
		b.Fatal(err)
	}
	body540KB := strings.Repeat("line of issue snapshot body\n", 19000)
	fullImplLine, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    "<USER_REQUEST>\n# Task: Implement Issue #99\n\n## Authoritative Issue Snapshot\n" + body540KB,
	})
	if err := os.WriteFile(filepath.Join(truncImplDir, "transcript_full.jsonl"), append(fullImplLine, '\n'), 0o644); err != nil {
		b.Fatal(err)
	}
	compactImplPath := filepath.Join(truncImplDir, "transcript.jsonl")
	compactImplLine, _ := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "<USER_REQUEST>\n# Task: Implement Issue #99\n\n## Authoritative Issue Snapshot\n<truncated 530000 bytes>\n",
		"truncated_fields": []string{"content"},
	})
	if err := os.WriteFile(compactImplPath, append(compactImplLine, '\n'), 0o644); err != nil {
		b.Fatal(err)
	}

	// 4. 540 KB truncated Verify prompt where Workspace Mode was cut out (falls back to 540 KB transcript_full.jsonl, bounded header scan).
	truncVerifyDir := filepath.Join(tmpDir, "trunc-540kb-verify")
	if err := os.MkdirAll(truncVerifyDir, 0o755); err != nil {
		b.Fatal(err)
	}
	fullVerifyLine, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    "<USER_REQUEST>\n# Task: Verify PR #100 for Issue #99\n- Workspace Mode: isolated\n\n## Authoritative Issue Snapshot\n" + body540KB,
	})
	if err := os.WriteFile(filepath.Join(truncVerifyDir, "transcript_full.jsonl"), append(fullVerifyLine, '\n'), 0o644); err != nil {
		b.Fatal(err)
	}
	compactVerifyPath := filepath.Join(truncVerifyDir, "transcript.jsonl")
	compactVerifyLine, _ := json.Marshal(map[string]any{
		"step_index":       0,
		"type":             "USER_INPUT",
		"content":          "<USER_REQUEST>\n# Task: Verify PR #100 for Issue #99\n<truncated 530000 bytes>\n",
		"truncated_fields": []string{"content"},
	})
	if err := os.WriteFile(compactVerifyPath, append(compactVerifyLine, '\n'), 0o644); err != nil {
		b.Fatal(err)
	}

	b.Run("small_transcript", func(b *testing.B) {
		p := hook.Payload{Cwd: "/repo", TranscriptPath: smallPath}
		b.ReportAllocs()
		for b.Loop() {
			if r := hook.DetectRole(p); r != hook.RoleImplement {
				b.Fatalf("got %q", r)
			}
		}
	})
	b.Run("10mb_non_user_transcript", func(b *testing.B) {
		p := hook.Payload{Cwd: "/repo", TranscriptPath: tenMBPath}
		b.ReportAllocs()
		for b.Loop() {
			if r := hook.DetectRole(p); r != hook.RoleCoordinator {
				b.Fatalf("got %q", r)
			}
		}
	})
	b.Run("540kb_truncated_implement_prefix_fastpath", func(b *testing.B) {
		p := hook.Payload{Cwd: "/repo", TranscriptPath: compactImplPath}
		b.ReportAllocs()
		for b.Loop() {
			if r := hook.DetectRole(p); r != hook.RoleImplement {
				b.Fatalf("got %q", r)
			}
		}
	})
	b.Run("540kb_truncated_verify_fallback_bounded_header", func(b *testing.B) {
		p := hook.Payload{Cwd: "/repo", TranscriptPath: compactVerifyPath}
		b.ReportAllocs()
		for b.Loop() {
			if r := hook.DetectRole(p); r != hook.RoleVerifyIsolated {
				b.Fatalf("got %q", r)
			}
		}
	})
}
