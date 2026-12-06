package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/task"
)

func TestTaskDesign_PacketFlagsIsolationAndHookRoleRoundTrip(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	t.Chdir(repoRoot)

	issueState := "CLOSED"
	issueBody := "Need a headless Design task packet without an existing YAML contract yet."
	issueLabels := []map[string]string{
		{"name": "task::ready"},
		{"name": "stage::design::pending"},
	}

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if strings.HasPrefix(cmdStr, "gh project ") {
			t.Fatalf("task design must never invoke gh project: %s", cmdStr)
		}
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view"):
			return marshalTestJSON(t, map[string]any{
				"number": 67,
				"title":  "feat(task,hook): add Design task packet",
				"body":   issueBody,
				"url":    "https://github.com/TestOwner/Repo/issues/67",
				"state":  issueState,
				"labels": issueLabels,
			}), "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	// 1. Rejects CLOSED issues and invalid issue numbers
	var errOut bytes.Buffer
	cmd := cli.NewTaskCommand()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"design", "67"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "CLOSED") {
		t.Fatalf("expected CLOSED issue to be rejected, got: %v", err)
	}

	cmd = cli.NewTaskCommand()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"design", "0"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected issue #0 to be rejected")
	}

	if _, err := task.BuildDesignPacket(context.Background(), nil, 67); err == nil {
		t.Fatal("expected nil config to fail")
	}
	if _, err := task.BuildDesignPacket(context.Background(), cfg, 0); err == nil {
		t.Fatal("expected non-positive issue number to fail")
	}

	// 2. Default mode on OPEN issue without YAML contract: pure prompt on stdout, empty stderr
	issueState = "OPEN"
	var outBuf, errBuf bytes.Buffer
	cmd = cli.NewTaskCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"design", "67"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("task design failed: %v", err)
	}
	prompt := outBuf.String()
	if !strings.HasPrefix(prompt, "# Task: Design Issue #67\n") {
		t.Fatalf("expected prompt to start with '# Task: Design Issue #67', got: %q", prompt)
	}
	if errBuf.Len() != 0 {
		t.Fatalf("expected empty stderr on default task design, got: %q", errBuf.String())
	}
	for _, want := range []string{
		"- Target Issue: #67 (https://github.com/TestOwner/Repo/issues/67)",
		"- Issue Title: feat(task,hook): add Design task packet",
		"- Current Labels: task::ready, stage::design::pending",
		"andon issue update 67",
		"stage::design::error",
		"Need a headless Design task packet without an existing YAML contract yet.",
		"# Role design",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("design packet missing %q:\n%s", want, prompt)
		}
	}

	// 3. Real round-trip: generated packet classifies as hook.RoleDesign in Antigravity & Claude transcripts
	directPrompt, err := task.BuildDesignPacket(context.Background(), cfg, 67)
	if err != nil {
		t.Fatalf("BuildDesignPacket failed: %v", err)
	}
	if directPrompt != prompt {
		t.Fatalf("BuildDesignPacket output differs from CLI stdout")
	}
	tmpDir := t.TempDir()
	agyTranscript := writeTranscriptJSONL(t, tmpDir, "design-agy.jsonl", []string{
		userInputLine(t, directPrompt),
	})
	if role := hook.DetectRole(hook.Payload{Cwd: repoRoot, TranscriptPath: agyTranscript}); role != hook.RoleDesign {
		t.Fatalf("DetectRole on generated design packet = %q, want %q", role, hook.RoleDesign)
	}
	// Verify bound issue #67 is extracted and enforced end-to-end
	allowBlocked := hook.Evaluate(makeRoleRunCmd("gh issue edit 67 --add-label stage::design::error --remove-label stage::design::running", repoRoot, agyTranscript), hook.DefaultExemptLabels)
	if allowBlocked.Decision != "allow" {
		t.Fatalf("expected bound issue stage::design::error allow, got %+v", allowBlocked)
	}
	denyOther := hook.Evaluate(makeRoleRunCmd("gh issue edit 99 --add-label stage::design::error", repoRoot, agyTranscript), hook.DefaultExemptLabels)
	if denyOther.Decision != "deny" {
		t.Fatalf("expected unbound issue stage::design::error deny, got %+v", denyOther)
	}

	// 4. --dry-run previews JSON without writing --out file
	dryOutFile := filepath.Join(t.TempDir(), "should-not-exist", "design-67.md")
	outBuf.Reset()
	errBuf.Reset()
	cmd = cli.NewTaskCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"design", "67", "--dry-run", "--out", dryOutFile})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("task design --dry-run failed: %v", err)
	}
	if _, statErr := os.Stat(dryOutFile); !os.IsNotExist(statErr) {
		t.Fatalf("--dry-run must not write --out file, stat err=%v", statErr)
	}
	var dryRes struct {
		DryRun      bool     `json:"dryRun"`
		Issue       int      `json:"issue"`
		Title       string   `json:"title"`
		URL         string   `json:"url"`
		Labels      []string `json:"labels"`
		PromptBytes int      `json:"promptBytes"`
		Prompt      string   `json:"prompt"`
		OutPath     string   `json:"outPath"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &dryRes); err != nil {
		t.Fatalf("invalid --dry-run JSON %q: %v", outBuf.String(), err)
	}
	if !dryRes.DryRun || dryRes.Issue != 67 || dryRes.OutPath != dryOutFile || dryRes.PromptBytes != len(prompt) || dryRes.Prompt != prompt {
		t.Fatalf("unexpected --dry-run JSON payload: %+v", dryRes)
	}
	if len(dryRes.Labels) != 2 || dryRes.Labels[0] != "task::ready" || dryRes.Labels[1] != "stage::design::pending" {
		t.Fatalf("unexpected labels in --dry-run JSON: %+v", dryRes.Labels)
	}

	// 5. --out writes file, keeps stdout empty, logs confirmation to stderr
	outFile := filepath.Join(t.TempDir(), "nested", "design-67.md")
	outBuf.Reset()
	errBuf.Reset()
	cmd = cli.NewTaskCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"design", "67", "--out", outFile})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("task design --out failed: %v", err)
	}
	if outBuf.Len() != 0 {
		t.Fatalf("expected empty stdout when --out used without --json, got: %q", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), outFile) {
		t.Fatalf("expected stderr notice containing %q, got: %q", outFile, errBuf.String())
	}
	written, err := os.ReadFile(outFile)
	if err != nil || string(written) != prompt {
		t.Fatalf("unexpected written file: err=%v len=%d want=%d", err, len(written), len(prompt))
	}

	// 6. --json --out omits duplicate prompt; pure --json includes prompt
	outFile2 := filepath.Join(t.TempDir(), "design-67-json.md")
	outBuf.Reset()
	cmd = cli.NewTaskCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"design", "67", "--json", "--out", outFile2})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("task design --json --out failed: %v", err)
	}
	var jsonOutRes struct {
		Issue       int      `json:"issue"`
		PromptBytes int      `json:"promptBytes"`
		Prompt      string   `json:"prompt"`
		OutPath     string   `json:"outPath"`
		Labels      []string `json:"labels"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &jsonOutRes); err != nil {
		t.Fatalf("invalid --json --out JSON: %v", err)
	}
	if jsonOutRes.Issue != 67 || jsonOutRes.OutPath != outFile2 || jsonOutRes.PromptBytes != len(prompt) || jsonOutRes.Prompt != "" {
		t.Fatalf("unexpected --json --out result: %+v", jsonOutRes)
	}

	outBuf.Reset()
	cmd = cli.NewTaskCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"design", "67", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("task design --json failed: %v", err)
	}
	var pureJSONRes struct {
		Issue       int    `json:"issue"`
		PromptBytes int    `json:"promptBytes"`
		Prompt      string `json:"prompt"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &pureJSONRes); err != nil {
		t.Fatalf("invalid --json JSON: %v", err)
	}
	if pureJSONRes.Issue != 67 || pureJSONRes.PromptBytes != len(prompt) || pureJSONRes.Prompt != prompt {
		t.Fatalf("unexpected --json result: %+v", pureJSONRes)
	}

	// 7. Empty issue body and empty labels render gracefully
	issueBody = "   "
	issueLabels = nil
	outBuf.Reset()
	cmd = cli.NewTaskCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"design", "67"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("task design on empty body failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "- Current Labels: (none)") || !strings.Contains(outBuf.String(), "(empty)") {
		t.Fatalf("expected graceful empty body/labels rendering, got:\n%s", outBuf.String())
	}
}
