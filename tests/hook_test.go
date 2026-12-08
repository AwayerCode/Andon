package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/hook"
)

func makeRunCommandPayload(cmdLine string) hook.Payload {
	return hook.Payload{
		ToolCall: &hook.ToolCall{
			Name: "run_command",
			Args: map[string]any{
				"CommandLine": cmdLine,
			},
		},
	}
}

func TestHookEvaluate_FastPathSkipsConfigLoad(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	loadCount := 0
	loader := func() hook.ExemptLabels {
		loadCount++
		return hook.DefaultExemptLabels()
	}

	cases := []struct {
		name    string
		payload hook.Payload
	}{
		{name: "nil toolCall", payload: hook.Payload{}},
		{name: "non run_command tool", payload: hook.Payload{
			ToolCall: &hook.ToolCall{
				Name: "read_file",
				Args: map[string]any{"CommandLine": "gh issue create --title x"},
			},
		}},
		{name: "empty commandLine", payload: makeRunCommandPayload("   ")},
		{name: "non-string commandLine", payload: hook.Payload{
			ToolCall: &hook.ToolCall{
				Name: "run_command",
				Args: map[string]any{"CommandLine": 12345},
			},
		}},
		{name: "git status", payload: makeRunCommandPayload("git status")},
		{name: "npm test", payload: makeRunCommandPayload("npm test")},
		{name: "andon issue create allowed", payload: makeRunCommandPayload("andon issue create --title foo --body-file /tmp/a.md")},
		{name: "unrelated gh read", payload: makeRunCommandPayload("gh issue view 290 --json title")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(tc.payload, loader)
			if got.Decision != "allow" || got.Reason != "" {
				t.Fatalf("got %+v, want allow", got)
			}
		})
	}

	if loadCount != 0 {
		t.Fatalf("expected Fast Path and non-create commands not to load config, got loadCount=%d", loadCount)
	}
}

func TestHookEvaluate_FourBlockedRulesAndSafeVariants(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	cases := []struct {
		name           string
		cmd            string
		wantDecision   string
		wantReasonPart string
	}{
		// 1. gh issue create
		{
			name:           "deny gh issue create",
			cmd:            "gh issue create --title 'test' --body-file /tmp/body.md",
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny absolute path gh issue create",
			cmd:            "/opt/homebrew/bin/gh issue create -t foo",
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		// 2. gh issue edit with body flags
		{
			name:           "deny gh issue edit --body",
			cmd:            "gh issue edit 290 --body 'updated'",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit -b",
			cmd:            "gh issue edit 290 -b 'updated'",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit --body-file",
			cmd:            "gh issue edit 290 --body-file /tmp/body.md",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit -F",
			cmd:            "gh issue edit 290 -F /tmp/body.md",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit --body=",
			cmd:            "gh issue edit 290 --body=hello",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit --body-file=",
			cmd:            "gh issue edit 290 --body-file=/tmp/body.md",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit -b= short form",
			cmd:            "gh issue edit 290 -b=hello",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny gh issue edit -F attached form",
			cmd:            "gh issue edit 290 -F/tmp/body.md",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:         "allow gh issue edit non-pipeline labels only",
			cmd:          "gh issue edit 290 --add-label P1 --title 'new title'",
			wantDecision: "allow",
		},
		{
			name:           "deny gh issue edit task::* label bypass",
			cmd:            "gh issue edit 290 --add-label task::implement",
			wantDecision:   "deny",
			wantReasonPart: "task::*",
		},
		{
			name:           "deny gh issue edit remove task::* label bypass",
			cmd:            "gh issue edit 290 --remove-label task::design",
			wantDecision:   "deny",
			wantReasonPart: "task::*",
		},
		{
			name:           "deny gh issue edit status::todo label bypass",
			cmd:            "gh issue edit 290 --add-label status::todo",
			wantDecision:   "deny",
			wantReasonPart: "status::*",
		},
		{
			name:           "deny gh issue edit status::in-progress label bypass",
			cmd:            "gh issue edit 290 --add-label status::in-progress",
			wantDecision:   "deny",
			wantReasonPart: "status::*",
		},
		{
			name:           "deny gh issue edit status::block label bypass",
			cmd:            "gh issue edit 290 --add-label status::block",
			wantDecision:   "deny",
			wantReasonPart: "status::*",
		},
		{
			name:           "deny gh issue edit status::done label bypass",
			cmd:            "gh issue edit 290 --add-label status::done",
			wantDecision:   "deny",
			wantReasonPart: "status::*",
		},
		{
			name:           "deny gh issue edit legacy claim::* label bypass",
			cmd:            "gh issue edit 290 --add-label claim::implement",
			wantDecision:   "deny",
			wantReasonPart: "claim::*",
		},
		{
			name:           "deny gh issue edit legacy stage::* label bypass",
			cmd:            "gh issue edit 290 --remove-label stage::verify::pending",
			wantDecision:   "deny",
			wantReasonPart: "stage::*",
		},
		// 3. gh pr create
		{
			name:           "deny gh pr create",
			cmd:            "gh pr create --title 'feat' --body-file /tmp/pr.md",
			wantDecision:   "deny",
			wantReasonPart: "andon pr create",
		},
		// 4. gh pr merge
		{
			name:           "deny gh pr merge",
			cmd:            "gh pr merge 300 --squash",
			wantDecision:   "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:         "allow gh pr review",
			cmd:          "gh pr review 300 --approve --body-file /tmp/r.md",
			wantDecision: "allow",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), hook.DefaultExemptLabels)
			if got.Decision != tc.wantDecision {
				t.Fatalf("cmd=%q: got decision=%q (reason=%q), want %q", tc.cmd, got.Decision, got.Reason, tc.wantDecision)
			}
			if tc.wantReasonPart != "" && !strings.Contains(got.Reason, tc.wantReasonPart) {
				t.Fatalf("cmd=%q: reason %q does not contain %q", tc.cmd, got.Reason, tc.wantReasonPart)
			}
			if strings.Contains(got.Reason, "--cleanup") {
				t.Fatalf("cmd=%q: reason must not mention deprecated --cleanup: %q", tc.cmd, got.Reason)
			}
			if strings.Contains(got.Reason, "syncs board") {
				t.Fatalf("cmd=%q: reason must not mention removed Projects board sync: %q", tc.cmd, got.Reason)
			}
		})
	}
}

func TestHookEvaluate_ExemptLabelsAndLazyLoading(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	loadCount := 0
	loader := func() hook.ExemptLabels {
		loadCount++
		return hook.ExemptLabels{
			Issue: []string{"agent:meta", "exempt:trivial"},
			PR:    []string{"exempt:trivial"},
		}
	}

	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{"issue exempt --label", "gh issue create --title x --label agent:meta", "allow"},
		{"issue exempt -l", "gh issue create --title x -l exempt:trivial", "allow"},
		{"issue exempt comma list", "gh issue create --title x --label=P1,exempt:trivial", "allow"},
		{"pr exempt --label", "gh pr create --title x --label exempt:trivial", "allow"},
		{"pr exempt -l comma list", "gh pr create --title x -l 'docs, exempt:trivial'", "allow"},
		{"pr does not inherit issue-only exempt label", "gh pr create --title x --label agent:meta", "deny"},
		{"double-dash stops label parsing", "gh issue create --title x -- --label exempt:trivial", "deny"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), loader)
			if got.Decision != tc.want {
				t.Fatalf("cmd=%q: got %q (%q), want %q", tc.cmd, got.Decision, got.Reason, tc.want)
			}
		})
	}

	loadCount = 0
	got := hook.Evaluate(
		makeRunCommandPayload("gh issue create -l exempt:trivial && gh pr create -l exempt:trivial"),
		loader,
	)
	if got.Decision != "allow" {
		t.Fatalf("expected allow, got %+v", got)
	}
	if loadCount != 1 {
		t.Fatalf("expected loader to be called once per Evaluate, got %d", loadCount)
	}
}

func TestHookEvaluate_HelpQueries(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{"gh help issue", "gh help issue", "allow"},
		{"gh issue create --help", "gh issue create --help", "allow"},
		{"gh issue create -h", "gh issue create -h", "allow"},
		{"gh pr merge --help", "gh pr merge --help", "allow"},
		{"title value -h is not help", "gh issue create --title -h --body-file /tmp/a.md", "deny"},
		{"short title value --help is not help", "gh issue create -t --help --body-file /tmp/a.md", "deny"},
		{"add-label value -h is not help", "gh issue edit 10 --add-label -h --body hi", "deny"},
		{"double-dash stops help scan", "gh issue create -- -h", "deny"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("cmd=%q: got %q (%q), want %q", tc.cmd, got.Decision, got.Reason, tc.want)
			}
		})
	}
}

func TestHookEvaluate_LeadingEnvAndGlobalFlags(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{"env prefix gh issue create", "GH_TOKEN=abc FOO='a b' gh issue create --title x", "deny"},
		{"gh -R before subcommand", "gh -R example/repo issue create --title x", "deny"},
		{"gh --repo and --hostname before subcommand", "gh --repo example/repo --hostname github.com pr merge 42", "deny"},
		{"gh --repo= form", "gh --repo=example/repo pr create --title x", "deny"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("cmd=%q: got %q (%q), want %q", tc.cmd, got.Decision, got.Reason, tc.want)
			}
		})
	}
}

func TestHookEvaluate_CompoundSegmentsQuotesAndEscapes(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{"and chain", "echo ok && gh pr merge 10", "deny"},
		{"or chain", "false || gh issue create --title x", "deny"},
		{"semicolon chain", "cd /tmp; gh pr create --title x", "deny"},
		{"pipe chain", "echo hi | gh issue edit 1 -F body.md", "deny"},
		{"subshell parens", "(gh pr merge 10)", "deny"},
		{"newline separated", "echo start\ngh pr merge 1", "deny"},
		{"double quoted text not executed", `echo "gh issue create && gh pr merge 1"`, "allow"},
		{"single quoted text not executed", `echo 'gh pr merge 1; gh pr create'`, "allow"},
		{"escaped spaces single token", `echo gh\ issue\ create`, "allow"},
		{"git commit message mentioning gh pr merge", `git commit -m "docs: block gh pr merge"`, "allow"},
		{"escaped quotes inside double quotes", `echo "say \"&& gh pr merge 1\""`, "allow"},
		{"single quote treats backslash literally", `echo 'foo\' && gh pr merge 1`, "deny"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("cmd=%q: got %q (%q), want %q", tc.cmd, got.Decision, got.Reason, tc.want)
			}
		})
	}
}

type failingReader struct{}

func (failingReader) Read(_ []byte) (int, error) {
	return 0, errors.New("simulated stdin read failure")
}

func decodeSingleLineDecision(t *testing.T, raw string) hook.Decision {
	t.Helper()
	trimmed := strings.TrimSuffix(raw, "\n")
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("expected single-line JSON output, got multi-line: %q", raw)
	}
	var d hook.Decision
	if err := json.Unmarshal([]byte(trimmed), &d); err != nil {
		t.Fatalf("invalid JSON output %q: %v", raw, err)
	}
	return d
}

func TestRunPreToolUse_FailOpenAndConfigLoading(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	failOpenInputs := []struct {
		name string
		in   interface{ Read([]byte) (int, error) }
	}{
		{"empty stdin", strings.NewReader("")},
		{"whitespace stdin", strings.NewReader("   \n\t  ")},
		{"malformed json", strings.NewReader("{bad json")},
		{"stdin read error", failingReader{}},
	}
	for _, tc := range failOpenInputs {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			hook.RunPreToolUse(tc.in, &out, hook.DefaultExemptLabels)
			d := decodeSingleLineDecision(t, out.String())
			if d.Decision != "allow" || d.Reason != "" {
				t.Fatalf("expected fail-open allow, got %+v", d)
			}
		})
	}

	tmpDir := t.TempDir()
	badCfgPath := filepath.Join(tmpDir, "bad-andon.yaml")
	if err := os.WriteFile(badCfgPath, []byte("board: [not-valid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingCfgPath := filepath.Join(tmpDir, "does-not-exist.yaml")

	for _, cfgPath := range []string{badCfgPath, missingCfgPath} {
		loader := func() hook.ExemptLabels {
			return hook.LoadExemptLabelsFromFile(cfgPath)
		}
		var allowOut bytes.Buffer
		hook.RunPreToolUse(
			strings.NewReader(`{"toolCall":{"name":"run_command","args":{"CommandLine":"gh issue create --title x --label exempt:trivial"}}}`),
			&allowOut,
			loader,
		)
		if d := decodeSingleLineDecision(t, allowOut.String()); d.Decision != "allow" {
			t.Fatalf("cfg=%s: expected fallback exempt label allow, got %+v", cfgPath, d)
		}

		var denyOut bytes.Buffer
		hook.RunPreToolUse(
			strings.NewReader(`{"toolCall":{"name":"run_command","args":{"CommandLine":"gh issue create --title x"}}}`),
			&denyOut,
			loader,
		)
		if d := decodeSingleLineDecision(t, denyOut.String()); d.Decision != "deny" {
			t.Fatalf("cfg=%s: expected unexempt create deny, got %+v", cfgPath, d)
		}
	}

	customCfgPath := filepath.Join(tmpDir, "custom-andon.yaml")
	customYAML := `issue:
  exemptLabels: [custom:issue-ok]
  contract: { scope: [a] }
pr:
  targetBranch: dev
  exemptLabels: [custom:pr-ok]
  contract: { issue: "#1" }
`
	if err := os.WriteFile(customCfgPath, []byte(customYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	customLoader := func() hook.ExemptLabels {
		return hook.LoadExemptLabelsFromFile(customCfgPath)
	}
	if d := hook.Evaluate(makeRunCommandPayload("gh issue create -l custom:issue-ok"), customLoader); d.Decision != "allow" {
		t.Fatalf("expected custom issue exempt label allow, got %+v", d)
	}
	if d := hook.Evaluate(makeRunCommandPayload("gh issue create -l exempt:trivial"), customLoader); d.Decision != "deny" {
		t.Fatalf("expected non-configured issue label deny, got %+v", d)
	}
	if d := hook.Evaluate(makeRunCommandPayload("gh pr create -l custom:pr-ok"), customLoader); d.Decision != "allow" {
		t.Fatalf("expected custom pr exempt label allow, got %+v", d)
	}

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	realLabels := hook.LoadExemptLabelsFromFile(filepath.Join(repoRoot, "examples", "andon.yaml"))
	if len(realLabels.Issue) == 0 || len(realLabels.PR) == 0 {
		t.Fatalf("expected non-empty exempt labels from examples/andon.yaml, got %+v", realLabels)
	}

	nestedRepo := filepath.Join(tmpDir, "nested-repo")
	nestedSubdir := filepath.Join(nestedRepo, "a", "b", "c")
	if err := os.MkdirAll(nestedSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedRepo, "andon.yaml"), []byte(customYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	upwardLabels := hook.LoadExemptLabelsFromWorkdir(nestedSubdir)
	if len(upwardLabels.Issue) != 1 || upwardLabels.Issue[0] != "custom:issue-ok" {
		t.Fatalf("expected upward lookup to find custom issue exempt labels, got %+v", upwardLabels)
	}
	var upwardAllow bytes.Buffer
	upwardPayload, err := json.Marshal(map[string]any{
		"cwd": nestedSubdir,
		"toolCall": map[string]any{
			"name": "run_command",
			"args": map[string]any{"CommandLine": "gh issue create --title x --label custom:issue-ok"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	hook.RunPreToolUse(bytes.NewReader(upwardPayload), &upwardAllow, nil)
	if d := decodeSingleLineDecision(t, upwardAllow.String()); d.Decision != "allow" {
		t.Fatalf("expected nil-loader RunPreToolUse to load andon.yaml upward from payload.cwd, got %+v", d)
	}
}

func TestHookEvaluate_AndonPrCloseForceAskAndPriority(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	loadCount := 0
	loader := func() hook.ExemptLabels {
		loadCount++
		return hook.DefaultExemptLabels()
	}

	cases := []struct {
		name           string
		cmd            string
		wantDecision   string
		wantReasonPart string
		expectLoad     bool
	}{
		{
			name:           "direct andon pr close --force",
			cmd:            "andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "relative path andon pr close --force",
			cmd:            "./bin/andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "absolute path andon pr close --force",
			cmd:            "/Users/dev/.local/bin/andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "flag before positional args",
			cmd:            "andon pr close --force 10 20",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "explicit --force=true",
			cmd:            "andon pr close 10 20 --force=true",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "explicit --force=1",
			cmd:            "andon pr close 10 20 --force=1",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "--force with --dry-run=false still asks",
			cmd:            "andon pr close 10 20 --force --dry-run=false",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "--dry-run overridden by --dry-run=false",
			cmd:            "andon pr close 10 20 --force --dry-run --dry-run=false",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "leading env var with andon",
			cmd:            "FOO=1 andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "subshell andon pr close --force",
			cmd:            "(andon pr close 10 20 --force)",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "pipe andon pr close --force",
			cmd:            "echo ok | andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "semicolon andon pr close --force",
			cmd:            "cd /tmp; andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "and-chain andon pr close --force",
			cmd:            "git status && andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "or-chain andon pr close --force",
			cmd:            "false || andon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "newline-separated andon pr close --force",
			cmd:            "echo start\nandon pr close 10 20 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:         "normal andon pr close allowed",
			cmd:          "andon pr close 10 20",
			wantDecision: "allow",
		},
		{
			name:         "andon pr close --force --dry-run allowed",
			cmd:          "andon pr close 10 20 --force --dry-run",
			wantDecision: "allow",
		},
		{
			name:         "andon pr close --force --dry-run=true allowed",
			cmd:          "andon pr close 10 20 --force --dry-run=true",
			wantDecision: "allow",
		},
		{
			name:         "andon pr close --force=false allowed",
			cmd:          "andon pr close 10 20 --force=false",
			wantDecision: "allow",
		},
		{
			name:         "andon pr close --force --force=false allowed",
			cmd:          "andon pr close 10 20 --force --force=false",
			wantDecision: "allow",
		},
		{
			name:         "andon pr close --force --help allowed",
			cmd:          "andon pr close 10 20 --force --help",
			wantDecision: "allow",
		},
		{
			name:         "andon pr close --force -h allowed",
			cmd:          "andon pr close 10 20 --force -h",
			wantDecision: "allow",
		},
		{
			name:         "andon help pr close --force allowed",
			cmd:          "andon help pr close --force",
			wantDecision: "allow",
		},
		{
			name:         "literal --force after double-dash allowed",
			cmd:          "andon pr close 10 20 -- --force",
			wantDecision: "allow",
		},
		{
			name:         "other andon subcommand with --force allowed",
			cmd:          "andon pr merge 20 --force",
			wantDecision: "allow",
		},
		{
			name:         "quoted string mentioning andon pr close --force allowed",
			cmd:          `echo "andon pr close 10 20 --force"`,
			wantDecision: "allow",
		},
		{
			name:           "deny beats force_ask when force_ask comes first (gh pr merge)",
			cmd:            "andon pr close 10 20 --force && gh pr merge 20",
			wantDecision:   "deny",
			wantReasonPart: "gh pr merge",
		},
		{
			name:           "deny beats force_ask when deny comes first (gh pr merge)",
			cmd:            "gh pr merge 20 && andon pr close 10 20 --force",
			wantDecision:   "deny",
			wantReasonPart: "gh pr merge",
		},
		{
			name:           "deny beats force_ask with gh issue create after force_ask",
			cmd:            "andon pr close 10 20 --force && gh issue create --title x",
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
			expectLoad:     true,
		},
		{
			name:           "force_ask still returned when paired with exempt gh issue create",
			cmd:            "andon pr close 10 20 --force && gh issue create --title x --label exempt:trivial",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
			expectLoad:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeLoads := loadCount
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), loader)
			if got.Decision != tc.wantDecision {
				t.Fatalf("cmd=%q: got decision=%q (reason=%q), want %q", tc.cmd, got.Decision, got.Reason, tc.wantDecision)
			}
			if tc.wantReasonPart != "" && !strings.Contains(got.Reason, tc.wantReasonPart) {
				t.Fatalf("cmd=%q: reason %q does not contain %q", tc.cmd, got.Reason, tc.wantReasonPart)
			}
			if tc.wantDecision == "allow" && got.Reason != "" {
				t.Fatalf("cmd=%q: expected empty reason for allow, got %q", tc.cmd, got.Reason)
			}
			if !tc.expectLoad && loadCount != beforeLoads {
				t.Fatalf("cmd=%q: expected zero config loads, got %d", tc.cmd, loadCount-beforeLoads)
			}
		})
	}

	var out bytes.Buffer
	hook.RunPreToolUse(
		strings.NewReader(`{"toolCall":{"name":"run_command","args":{"CommandLine":"andon pr close 10 20 --force"}}}`),
		&out,
		hook.DefaultExemptLabels,
	)
	d := decodeSingleLineDecision(t, out.String())
	if d.Decision != "force_ask" || !strings.Contains(d.Reason, "--force") {
		t.Fatalf("expected force_ask JSON decision, got %+v (raw=%q)", d, out.String())
	}
}

func runCLIExecuteWithStdio(t *testing.T, args []string, stdin string) (string, error) {
	t.Helper()
	origArgs := os.Args
	origStdin := os.Stdin
	origStdout := os.Stdout
	defer func() {
		os.Args = origArgs
		os.Stdin = origStdin
		os.Stdout = origStdout
	}()

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(inW, stdin); err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	os.Args = args
	os.Stdin = inR
	os.Stdout = outW

	execErr := cli.Execute(context.Background())
	_ = outW.Close()
	_ = inR.Close()

	outBytes, readErr := io.ReadAll(outR)
	_ = outR.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(outBytes), execErr
}

func TestCLIExecute_PreToolUseFastPathAndHelpFallback(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	// 1. Exact `andon hook pre-tool-use` takes the zero-Cobra fast path and evaluates Antigravity & Claude payloads.
	allowOut, err := runCLIExecuteWithStdio(t, []string{"andon", "hook", "pre-tool-use"},
		`{"toolCall":{"name":"read_file","args":{"Path":"README.md"}}}`)
	if err != nil {
		t.Fatalf("cli.Execute fast path allow error: %v", err)
	}
	if d := decodeSingleLineDecision(t, allowOut); d.Decision != "allow" {
		t.Fatalf("expected allow decision, got %+v", d)
	}

	denyOut, err := runCLIExecuteWithStdio(t, []string{"andon", "hook", "pre-tool-use"},
		`{"toolCall":{"name":"run_command","args":{"CommandLine":"gh pr merge 10 --squash"}}}`)
	if err != nil {
		t.Fatalf("cli.Execute fast path deny error: %v", err)
	}
	if d := decodeSingleLineDecision(t, denyOut); d.Decision != "deny" {
		t.Fatalf("expected deny decision, got %+v", d)
	}

	// Malformed stdin still fails open with exit 0 / nil error.
	malformedOut, err := runCLIExecuteWithStdio(t, []string{"andon", "hook", "pre-tool-use"}, "{not-valid-json")
	if err != nil {
		t.Fatalf("cli.Execute fast path malformed error: %v", err)
	}
	if d := decodeSingleLineDecision(t, malformedOut); d.Decision != "allow" {
		t.Fatalf("expected fail-open allow, got %+v", d)
	}

	// Claude Code format passthrough emits `{}`.
	claudeOut, err := runCLIExecuteWithStdio(t, []string{"andon", "hook", "pre-tool-use"},
		`{"hook_event_name":"PreToolUse","tool_name":"Read","tool_input":{"file_path":"README.md"}}`)
	if err != nil {
		t.Fatalf("cli.Execute fast path claude error: %v", err)
	}
	if strings.TrimSpace(claudeOut) != "{}" {
		t.Fatalf("expected `{}` passthrough for Claude Code format, got %q", claudeOut)
	}

	// 2. `--help` and `-h` fall through to Cobra and preserve help text.
	for _, helpFlag := range []string{"--help", "-h"} {
		helpOut, helpErr := runCLIExecuteWithStdio(t, []string{"andon", "hook", "pre-tool-use", helpFlag}, "")
		if helpErr != nil {
			t.Fatalf("andon hook pre-tool-use %s failed: %v", helpFlag, helpErr)
		}
		if !strings.Contains(helpOut, "PreToolUse") || !strings.Contains(helpOut, "Usage:") {
			t.Fatalf("expected Cobra help output for %s, got: %q", helpFlag, helpOut)
		}
	}
}

func BenchmarkCLI_PreToolUseFastPathVsCobra(b *testing.B) {
	payload := []byte(`{"toolCall":{"name":"read_file","args":{"Path":"README.md"}}}`)
	b.Run("fast_path_RunPreToolUse", func(b *testing.B) {
		var in bytes.Reader
		var out bytes.Buffer
		b.ReportAllocs()
		for b.Loop() {
			in.Reset(payload)
			out.Reset()
			hook.RunPreToolUse(&in, &out, hook.DefaultExemptLabels)
		}
	})
	b.Run("cobra_NewRootCommand", func(b *testing.B) {
		var in bytes.Reader
		var out bytes.Buffer
		b.ReportAllocs()
		for b.Loop() {
			in.Reset(payload)
			out.Reset()
			root := cli.NewRootCommand()
			root.SetIn(&in)
			root.SetOut(&out)
			root.SetArgs([]string{"hook", "pre-tool-use", "--help"})
			_ = root.ExecuteContext(context.Background())
		}
	})
}
