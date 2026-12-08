package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

func runCLI(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := cli.NewRootCommand()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	if stdin != "" {
		cmd.SetIn(strings.NewReader(stdin))
	}
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return outBuf.String(), errBuf.String(), err
}

func TestCLI_IssueAndPR_StdinBodyFileAndValidation(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	validIssueBody := "```yaml\nscope:\n  - source/cli/issue.go\ninvariants:\n  - stateless\nnon_goals:\n  - none\nacceptance:\n  - works\n```\n\n## 1. Goal\nTest\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence:\n  - \"make test passed\"\n```\n\n## Summary\nDone\n"

	var (
		lastCmd   string
		lastArgs  []string
		lastStdin string
	)
	restore := shared.SetCommandExecutor(func(_ context.Context, _ string, stdin, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 {
			sub := args[0] + " " + args[1]
			switch sub {
			case "label create":
				return "", "", nil
			case "issue view":
				return `{"number":42,"url":"https://github.com/o/r/issues/42","labels":[]}`, "", nil
			case "issue create":
				lastCmd = sub
				lastArgs = append([]string(nil), args...)
				lastStdin = stdin
				return "https://github.com/o/r/issues/42", "", nil
			case "issue edit":
				lastCmd = sub
				lastArgs = append([]string(nil), args...)
				lastStdin = stdin
				return "", "", nil
			case "pr create":
				lastCmd = sub
				lastArgs = append([]string(nil), args...)
				lastStdin = stdin
				return "https://github.com/o/r/pull/99", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	// 1. Invalid stdin fails contract validation before calling gh.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"issue_create_bad_stdin", []string{"issue", "create", "-t", "Bad", "-F", "-"}},
		{"issue_update_bad_stdin", []string{"issue", "update", "42", "-F", "-"}},
		{"pr_create_bad_stdin", []string{"pr", "create", "-t", "Bad PR", "-F", "-"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lastCmd = ""
			_, _, err := runCLI(t, "not a yaml contract\n", tc.args...)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), "yaml") {
				t.Fatalf("expected YAML contract error, got: %v", err)
			}
			if lastCmd != "" {
				t.Fatalf("expected gh not to be called on invalid stdin, got %q", lastCmd)
			}
		})
	}

	// 2. issue create -F - dry-run preserves "--body-file", "-" in commands JSON.
	out, _, err := runCLI(t, validIssueBody, "issue", "create", "-t", "Dry Stdin", "-F", "-", "--dry-run")
	if err != nil {
		t.Fatalf("issue create -F - --dry-run failed: %v", err)
	}
	if !strings.Contains(out, `"--body-file"`) || !strings.Contains(out, `"-"`) {
		t.Fatalf("expected dry-run JSON to preserve --body-file -, got:\n%s", out)
	}

	// 3. issue create -F - --json forwards stdin cleanly and emits JSON.
	out, _, err = runCLI(t, validIssueBody, "issue", "create", "-t", "Real Stdin", "-F", "-", "--json")
	if err != nil {
		t.Fatalf("issue create -F - --json failed: %v", err)
	}
	if lastCmd != "issue create" || lastStdin != validIssueBody || !slices.Contains(lastArgs, "-") {
		t.Fatalf("expected gh issue create with stdin, got cmd=%q args=%v stdinLen=%d", lastCmd, lastArgs, len(lastStdin))
	}
	var createRes map[string]any
	if err := json.Unmarshal([]byte(out), &createRes); err != nil {
		t.Fatalf("expected valid JSON from issue create --json, got %v:\n%s", err, out)
	}
	if createRes["issue"] != float64(42) || createRes["url"] != "https://github.com/o/r/issues/42" {
		t.Fatalf("unexpected issue create JSON: %+v", createRes)
	}
	if createRes["state"] != "task::ready" || createRes["stage"] != "stage::implement::pending" {
		t.Fatalf("expected valid contract issue create to initialize task::ready + stage::implement::pending, got: %+v", createRes)
	}
	if _, hasBoardSynced := createRes["boardSynced"]; hasBoardSynced {
		t.Fatalf("issue create JSON must not include boardSynced: %+v", createRes)
	}

	// 4. issue update 42 -F - --json forwards stdin cleanly and emits JSON.
	out, _, err = runCLI(t, validIssueBody, "issue", "update", "42", "-F", "-", "--json")
	if err != nil {
		t.Fatalf("issue update -F - --json failed: %v", err)
	}
	if lastCmd != "issue edit" || lastStdin != validIssueBody || !slices.Contains(lastArgs, "-") {
		t.Fatalf("expected gh issue edit with stdin, got cmd=%q args=%v", lastCmd, lastArgs)
	}
	var updateRes map[string]any
	if err := json.Unmarshal([]byte(out), &updateRes); err != nil {
		t.Fatalf("expected valid JSON from issue update --json, got %v:\n%s", err, out)
	}
	if updateRes["issue"] != float64(42) || updateRes["url"] != "https://github.com/o/r/issues/42" {
		t.Fatalf("unexpected issue update JSON: %+v", updateRes)
	}

	// 5. pr create -F - --json forwards stdin cleanly and emits JSON.
	out, _, err = runCLI(t, validPRBody, "pr", "create", "-t", "PR Stdin", "-F", "-", "--json")
	if err != nil {
		t.Fatalf("pr create -F - --json failed: %v", err)
	}
	if lastCmd != "pr create" || lastStdin != validPRBody || !slices.Contains(lastArgs, "-") {
		t.Fatalf("expected gh pr create with stdin, got cmd=%q args=%v", lastCmd, lastArgs)
	}
	var prRes map[string]any
	if err := json.Unmarshal([]byte(out), &prRes); err != nil {
		t.Fatalf("expected valid JSON from pr create --json, got %v:\n%s", err, out)
	}
	if prRes["pr"] != float64(99) || prRes["url"] != "https://github.com/o/r/pull/99" || prRes["linkedIssue"] != float64(42) {
		t.Fatalf("unexpected pr create JSON: %+v", prRes)
	}

	// 6. Verify no temp files were left behind in repoRoot.
	entries, err := os.ReadDir(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "andon-") || strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("unexpected temporary file left in repoRoot: %s", e.Name())
		}
	}
}

func TestCLI_IssueAndPR_TemplatesRoundTripValidation(t *testing.T) {
	repoRoot := t.TempDir()
	cfgYAML := `issue:
  contract:
    scope: []
    invariants:
      - existing
    custom_section: ""
    nested_meta: {}
pr:
  targetBranch: dev
  contract:
    issue: "#1"
    deviations: none
    evidence: []
    custom_check: ""
`
	cfgPath := filepath.Join(repoRoot, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := shared.LoadConfigFromFile(repoRoot, cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	restore := shared.SetCommandExecutor(func(_ context.Context, _ string, _ string, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restore()

	// Issue template round-trip
	issueTmpl, _, err := runCLI(t, "", "issue", "template")
	if err != nil {
		t.Fatalf("andon issue template failed: %v", err)
	}
	if _, err := shared.ValidateYAMLContract(issueTmpl, cfg.Issue.RequiredKeys, "Issue"); err != nil {
		t.Fatalf("issue template failed ValidateYAMLContract: %v\ntemplate:\n%s", err, issueTmpl)
	}
	for _, heading := range []string{"Goal", "Design", "Execution Plan", "Acceptance Criteria"} {
		if !strings.Contains(issueTmpl, heading) {
			t.Fatalf("expected issue template to contain heading %q, got:\n%s", heading, issueTmpl)
		}
	}

	// Issue template --json
	issueJSONOut, _, err := runCLI(t, "", "issue", "template", "--json")
	if err != nil {
		t.Fatalf("andon issue template --json failed: %v", err)
	}
	var issueJSON map[string]any
	if err := json.Unmarshal([]byte(issueJSONOut), &issueJSON); err != nil {
		t.Fatalf("invalid JSON from issue template --json: %v", err)
	}
	if issueJSON["kind"] != "issue" || issueJSON["template"] != issueTmpl {
		t.Fatalf("unexpected issue template JSON: %+v", issueJSON)
	}

	// PR template round-trip
	prTmpl, _, err := runCLI(t, "", "pr", "template")
	if err != nil {
		t.Fatalf("andon pr template failed: %v", err)
	}
	prFields, err := shared.ValidateYAMLContract(prTmpl, cfg.PR.RequiredKeys, "PR")
	if err != nil {
		t.Fatalf("pr template failed ValidateYAMLContract: %v\ntemplate:\n%s", err, prTmpl)
	}
	if num, ok := shared.ExtractLinkedIssueNumber(prFields); !ok || num <= 0 {
		t.Fatalf("expected pr template issue field to parse as valid issue number, got %v", prFields["issue"])
	}
	for _, heading := range []string{"Summary", "Verification"} {
		if !strings.Contains(prTmpl, heading) {
			t.Fatalf("expected pr template to contain heading %q, got:\n%s", heading, prTmpl)
		}
	}

	// PR template --json
	prJSONOut, _, err := runCLI(t, "", "pr", "template", "--json")
	if err != nil {
		t.Fatalf("andon pr template --json failed: %v", err)
	}
	var prJSON map[string]any
	if err := json.Unmarshal([]byte(prJSONOut), &prJSON); err != nil {
		t.Fatalf("invalid JSON from pr template --json: %v", err)
	}
	if prJSON["kind"] != "pr" || prJSON["template"] != prTmpl {
		t.Fatalf("unexpected pr template JSON: %+v", prJSON)
	}
}

func TestCLI_PRCloseMerge_JSONAndWriterIsolation(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	prBody := "```yaml\\nissue: \\\"#77\\\"\\ndeviations: none\\nevidence:\\n  - \\\"ok\\\"\\n```"
	restore := shared.SetCommandExecutor(func(_ context.Context, _ string, _ string, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "git" && len(args) >= 1 && (args[0] == "show-ref" || args[0] == "push") {
			return "", "", nil
		}
		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue view":
				return `{"number":77,"url":"https://github.com/o/r/issues/77","state":"OPEN","labels":[]}`, "", nil
			case "issue close":
				return "", "", nil
			case "pr view":
				if len(args) >= 3 && args[2] == "88" {
					return `{"number":88,"url":"https://github.com/o/r/pull/88","body":"` + prBody + `","state":"OPEN","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"feat/77","headRefOid":"abc1234","reviewDecision":"APPROVED","reviews":[{"state":"COMMENTED","body":"## Verdict: APPROVE","commit":{"oid":"abc1234"},"submittedAt":"2026-01-01T00:00:00Z"}],"comments":[],"statusCheckRollup":[{"name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
				}
				return `{"number":89,"url":"https://github.com/o/r/pull/89","body":"exempt body","state":"OPEN","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"chore/docs","labels":[{"name":"exempt:trivial"}]}`, "", nil
			case "pr merge":
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	// Ensure nothing leaks to os.Stdout / os.Stderr
	leakedOut, leakedErr, err := captureOutputs(t, func() error {
		// pr close --json
		out, _, err := runCLI(t, "", "pr", "close", "77", "88", "--json")
		if err != nil {
			return err
		}
		var closeRes map[string]any
		if err := json.Unmarshal([]byte(out), &closeRes); err != nil {
			return err
		}
		if closeRes["pr"] != float64(88) || closeRes["url"] != "https://github.com/o/r/pull/88" || closeRes["issue"] != float64(77) {
			t.Fatalf("unexpected pr close JSON: %+v", closeRes)
		}
		if _, hasBoardSynced := closeRes["boardSynced"]; hasBoardSynced {
			t.Fatalf("pr close JSON must not include boardSynced: %+v", closeRes)
		}

		// pr merge --json
		out, _, err = runCLI(t, "", "pr", "merge", "89", "--json")
		if err != nil {
			return err
		}
		var mergeRes map[string]any
		if err := json.Unmarshal([]byte(out), &mergeRes); err != nil {
			return err
		}
		if mergeRes["pr"] != float64(89) || mergeRes["url"] != "https://github.com/o/r/pull/89" || mergeRes["strategy"] != "squash" {
			t.Fatalf("unexpected pr merge JSON: %+v", mergeRes)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if leakedOut != "" || leakedErr != "" {
		t.Fatalf("expected zero writes to os.Stdout/os.Stderr, got stdout=%q stderr=%q", leakedOut, leakedErr)
	}
}

func TestCLI_IssueAndPR_ExamplesAndNoStatusSubcommand(t *testing.T) {
	root := cli.NewRootCommand()

	issueCmd, _, err := root.Find([]string{"issue"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range issueCmd.Commands() {
		if sub.Name() == "status" {
			t.Fatal("deprecated `andon issue status` subcommand must be removed")
		}
		if strings.TrimSpace(sub.Example) == "" {
			t.Fatalf("expected non-empty Example on `andon issue %s`", sub.Name())
		}
	}

	prCmd, _, err := root.Find([]string{"pr"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range prCmd.Commands() {
		if strings.TrimSpace(sub.Example) == "" {
			t.Fatalf("expected non-empty Example on `andon pr %s`", sub.Name())
		}
	}
}

func TestCLIIssueAndPR_DualLabelLifecycleMatrix(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	rawDesignBody := "Need a clean dual-label synchronization design before coding.\n"
	validIssueBody := "```yaml\nscope:\n  - source/github/labels.go\ninvariants:\n  - mutually exclusive labels\nnon_goals:\n  - no local files\nacceptance:\n  - make test passes\n```\n\n## 1. Goal\nSync labels.\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence:\n  - \"make test passed\"\n```\n\n## Summary\nImplemented.\n"
	prBodyEscaped := "```yaml\\nissue: \\\"#42\\\"\\ndeviations: none\\nevidence:\\n  - \\\"make test passed\\\"\\n```"

	var (
		mu              sync.Mutex
		ghCalls         []string
		issueLabelsJSON string
		issueStateJSON  = "OPEN"
		prStateJSON     = "OPEN"
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if name == "git" {
			if len(args) >= 2 && args[0] == "rev-parse" {
				return repoRoot, "", nil
			}
			if len(args) >= 1 && (args[0] == "push" || args[0] == "show-ref" || args[0] == "branch") {
				return "", "", nil
			}
		}
		if name == "gh" && len(args) >= 2 {
			mu.Lock()
			ghCalls = append(ghCalls, cmdStr)
			labelsSnap := issueLabelsJSON
			issueStateSnap := issueStateJSON
			prStateSnap := prStateJSON
			mu.Unlock()
			switch args[0] + " " + args[1] {
			case "label create":
				return "", "", nil
			case "issue create":
				return "https://github.com/o/r/issues/42", "", nil
			case "issue view":
				return `{"number":42,"url":"https://github.com/o/r/issues/42","state":"` + issueStateSnap + `","labels":` + labelsSnap + `}`, "", nil
			case "issue edit", "issue close", "pr merge":
				return "", "", nil
			case "pr create":
				return "https://github.com/o/r/pull/88", "", nil
			case "pr view":
				return `{"number":88,"url":"https://github.com/o/r/pull/88","body":"` + prBodyEscaped + `","state":"` + prStateSnap + `","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"feat/issue-42","headRefOid":"abc1234","reviewDecision":"APPROVED","reviews":[{"state":"APPROVED","body":"## Verdict: APPROVE","commit":{"oid":"abc1234"},"submittedAt":"2026-01-01T00:00:00Z"}],"comments":[],"statusCheckRollup":[{"name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	// 1. Raw design issue creation (--design) -> task::ready + stage::design::pending (dry-run & real)
	t.Run("raw_design_issue_create", func(t *testing.T) {
		ghCalls = nil
		out, _, err := runCLI(t, rawDesignBody, "issue", "create", "--design", "-t", "Raw design", "-F", "-", "--dry-run")
		if err != nil {
			t.Fatalf("issue create --design --dry-run failed: %v", err)
		}
		if len(ghCalls) != 0 {
			t.Fatalf("dry-run must not invoke gh, got: %v", ghCalls)
		}
		var dry map[string]any
		if err := json.Unmarshal([]byte(out), &dry); err != nil {
			t.Fatalf("invalid dry-run JSON: %v\n%s", err, out)
		}
		if dry["state"] != "task::ready" || dry["stage"] != "stage::design::pending" {
			t.Fatalf("unexpected design dry-run labels: %+v", dry)
		}

		ghCalls = nil
		out, _, err = runCLI(t, rawDesignBody, "issue", "create", "--design", "-t", "Raw design", "-F", "-", "--json")
		if err != nil {
			t.Fatalf("issue create --design --json failed: %v", err)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid create JSON: %v\n%s", err, out)
		}
		if res["state"] != "task::ready" || res["stage"] != "stage::design::pending" {
			t.Fatalf("expected task::ready + stage::design::pending, got: %+v", res)
		}
		if len(ghCalls) != 3 ||
			!strings.Contains(ghCalls[0], "gh label create task::ready --force") ||
			!strings.Contains(ghCalls[1], "gh label create stage::design::pending --force") ||
			!strings.Contains(ghCalls[2], "--label task::ready --label stage::design::pending") {
			t.Fatalf("unexpected gh calls for --design issue create: %v", ghCalls)
		}
	})

	// 2. Valid contract issue creation -> task::ready + stage::implement::pending (strips conflicting task/stage flags)
	t.Run("valid_contract_issue_create", func(t *testing.T) {
		ghCalls = nil
		out, _, err := runCLI(t, validIssueBody, "issue", "create", "-t", "Contract task", "-F", "-", "-l", "area:github,task::in-progress,stage::design::error", "--json")
		if err != nil {
			t.Fatalf("issue create valid contract failed: %v", err)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid create JSON: %v\n%s", err, out)
		}
		if res["state"] != "task::ready" || res["stage"] != "stage::implement::pending" {
			t.Fatalf("expected task::ready + stage::implement::pending, got: %+v", res)
		}
		if len(ghCalls) != 3 ||
			!strings.Contains(ghCalls[0], "gh label create task::ready --force") ||
			!strings.Contains(ghCalls[1], "gh label create stage::implement::pending --force") ||
			!strings.Contains(ghCalls[2], "--label area:github --label task::ready --label stage::implement::pending") ||
			strings.Contains(ghCalls[2], "task::in-progress") || strings.Contains(ghCalls[2], "stage::design::error") {
			t.Fatalf("unexpected gh calls for valid contract issue create: %v", ghCalls)
		}

		// Passing --design with an already-valid YAML contract still initializes stage::implement::pending
		ghCalls = nil
		out, _, err = runCLI(t, validIssueBody, "issue", "create", "--design", "-t", "Already converged", "-F", "-", "--json")
		if err != nil {
			t.Fatalf("issue create --design with valid contract failed: %v", err)
		}
		var converged map[string]any
		if err := json.Unmarshal([]byte(out), &converged); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if converged["state"] != "task::ready" || converged["stage"] != "stage::implement::pending" {
			t.Fatalf("expected already-valid contract to initialize stage::implement::pending, got: %+v", converged)
		}
	})

	// 3. Exempt issue skips forced pipeline labels unless explicitly requested
	t.Run("exempt_issue_create_skips_pipeline_labels", func(t *testing.T) {
		ghCalls = nil
		out, _, err := runCLI(t, rawDesignBody, "issue", "create", "-t", "Meta note", "-F", "-", "-l", "agent:meta", "--json")
		if err != nil {
			t.Fatalf("exempt issue create failed: %v", err)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if res["exempt"] != true {
			t.Fatalf("expected exempt=true, got: %+v", res)
		}
		if _, hasState := res["state"]; hasState {
			t.Fatalf("exempt issue must not force task label: %+v", res)
		}
		if _, hasStage := res["stage"]; hasStage {
			t.Fatalf("exempt issue must not force stage label: %+v", res)
		}
		if len(ghCalls) != 1 || !strings.HasPrefix(ghCalls[0], "gh issue create ") ||
			strings.Contains(ghCalls[0], "task::") || strings.Contains(ghCalls[0], "stage::") {
			t.Fatalf("exempt issue must not create or attach pipeline labels: %v", ghCalls)
		}
	})

	// 4. issue update converging valid contract from stage::design::* -> task::in-progress + stage::implement::pending
	t.Run("issue_update_advances_design_to_implement", func(t *testing.T) {
		issueLabelsJSON = `[{"name":"task::ready"},{"name":"stage::design::pending"},{"name":"area:github"}]`

		// Dry-run preview includes both body edit and atomic label transition
		ghCalls = nil
		out, _, err := runCLI(t, validIssueBody, "issue", "update", "42", "-F", "-", "--dry-run")
		if err != nil {
			t.Fatalf("issue update --dry-run failed: %v", err)
		}
		var dry map[string]any
		if err := json.Unmarshal([]byte(out), &dry); err != nil {
			t.Fatalf("invalid dry-run JSON: %v\n%s", err, out)
		}
		if dry["state"] != "task::in-progress" || dry["stage"] != "stage::implement::pending" {
			t.Fatalf("expected dry-run transition to task::in-progress + stage::implement::pending, got: %+v", dry)
		}
		if len(ghCalls) != 1 || !strings.HasPrefix(ghCalls[0], "gh issue view 42 ") {
			t.Fatalf("dry-run should only view issue, got: %v", ghCalls)
		}

		// Real update applies body edit first, then runs optimistic single atomic label edit
		ghCalls = nil
		out, _, err = runCLI(t, validIssueBody, "issue", "update", "42", "-F", "-", "--json")
		if err != nil {
			t.Fatalf("issue update --json failed: %v", err)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid update JSON: %v\n%s", err, out)
		}
		if res["state"] != "task::in-progress" || res["stage"] != "stage::implement::pending" {
			t.Fatalf("expected task::in-progress + stage::implement::pending in update JSON, got: %+v", res)
		}
		if len(ghCalls) != 3 ||
			!strings.HasPrefix(ghCalls[0], "gh issue view 42 ") ||
			!strings.HasPrefix(ghCalls[1], "gh issue edit 42 --body-file -") ||
			ghCalls[2] != "gh issue edit 42 --remove-label task::ready --remove-label stage::design::pending --add-label task::in-progress --add-label stage::implement::pending" {
			t.Fatalf("unexpected gh calls for issue update design->implement: %v", ghCalls)
		}

		// Converging a stage::design::error issue with a valid contract advances to stage::implement::pending
		issueLabelsJSON = `[{"name":"task::in-progress"},{"name":"stage::design::error"}]`
		ghCalls = nil
		out, _, err = runCLI(t, validIssueBody, "issue", "update", "42", "-F", "-", "--json")
		if err != nil {
			t.Fatalf("error design issue update failed: %v", err)
		}
		var errRes map[string]any
		if err := json.Unmarshal([]byte(out), &errRes); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if errRes["state"] != "task::in-progress" || errRes["stage"] != "stage::implement::pending" {
			t.Fatalf("expected task::in-progress + stage::implement::pending, got: %+v", errRes)
		}
		if len(ghCalls) != 3 ||
			ghCalls[2] != "gh issue edit 42 --remove-label stage::design::error --add-label stage::implement::pending" {
			t.Fatalf("unexpected gh calls for error stage::design update: %v", ghCalls)
		}

		// Issue already in stage::implement::* performs zero label edits
		issueLabelsJSON = `[{"name":"task::in-progress"},{"name":"stage::implement::pending"}]`
		ghCalls = nil
		if _, _, err := runCLI(t, validIssueBody, "issue", "update", "42", "-F", "-", "--json"); err != nil {
			t.Fatalf("stage::implement issue update failed: %v", err)
		}
		if len(ghCalls) != 2 {
			t.Fatalf("expected only view + body edit when already in stage::implement, got: %v", ghCalls)
		}
	})

	// 5. pr create (non-Draft) from stage::implement::* -> task::in-progress + stage::verify::pending; Draft stays stage::implement
	t.Run("pr_create_advances_implement_to_verify_except_draft", func(t *testing.T) {
		issueLabelsJSON = `[{"name":"task::ready"},{"name":"stage::implement::pending"}]`

		// Draft PR does NOT advance to stage::verify
		ghCalls = nil
		out, _, err := runCLI(t, validPRBody, "pr", "create", "-t", "WIP PR", "-F", "-", "--draft", "--json")
		if err != nil {
			t.Fatalf("draft pr create failed: %v", err)
		}
		var draftRes map[string]any
		if err := json.Unmarshal([]byte(out), &draftRes); err != nil {
			t.Fatalf("invalid draft pr JSON: %v", err)
		}
		if _, hasStage := draftRes["stage"]; hasStage {
			t.Fatalf("draft PR must not emit stage transition: %+v", draftRes)
		}
		if len(ghCalls) != 1 || !strings.HasPrefix(ghCalls[0], "gh pr create ") || !strings.Contains(ghCalls[0], "--draft") {
			t.Fatalf("draft PR must not inspect or mutate issue labels: %v", ghCalls)
		}

		// Non-Draft PR --dry-run previews label transition
		ghCalls = nil
		out, _, err = runCLI(t, validPRBody, "pr", "create", "-t", "Ready PR", "-F", "-", "--dry-run")
		if err != nil {
			t.Fatalf("pr create --dry-run failed: %v", err)
		}
		var dry map[string]any
		if err := json.Unmarshal([]byte(out), &dry); err != nil {
			t.Fatalf("invalid dry-run JSON: %v", err)
		}
		if dry["state"] != "task::in-progress" || dry["stage"] != "stage::verify::pending" {
			t.Fatalf("expected pr create dry-run to preview task::in-progress + stage::verify::pending, got: %+v", dry)
		}

		// Non-Draft PR real execution creates PR then transitions issue labels
		ghCalls = nil
		out, _, err = runCLI(t, validPRBody, "pr", "create", "-t", "Ready PR", "-F", "-", "--json")
		if err != nil {
			t.Fatalf("pr create --json failed: %v", err)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid pr create JSON: %v\n%s", err, out)
		}
		if res["state"] != "task::in-progress" || res["stage"] != "stage::verify::pending" {
			t.Fatalf("expected task::in-progress + stage::verify::pending in pr create JSON, got: %+v", res)
		}
		if len(ghCalls) != 3 ||
			!strings.HasPrefix(ghCalls[0], "gh issue view 42 ") ||
			!strings.HasPrefix(ghCalls[1], "gh pr create ") ||
			ghCalls[2] != "gh issue edit 42 --remove-label task::ready --remove-label stage::implement::pending --add-label task::in-progress --add-label stage::verify::pending" {
			t.Fatalf("unexpected gh calls for pr create implement->verify: %v", ghCalls)
		}
	})

	// 6. pr close from stage::verify::* -> task::done (removing stage::*; idempotent & skips exempt)
	t.Run("pr_close_transitions_verify_to_done", func(t *testing.T) {
		issueLabelsJSON = `[{"name":"task::in-progress"},{"name":"stage::verify::running"},{"name":"area:github"}]`
		issueStateJSON = "OPEN"
		prStateJSON = "OPEN"

		// Dry-run previews merge, close, and label transition
		ghCalls = nil
		out, _, err := runCLI(t, "", "pr", "close", "42", "88", "--dry-run")
		if err != nil {
			t.Fatalf("pr close --dry-run failed: %v", err)
		}
		var dry map[string]any
		if err := json.Unmarshal([]byte(out), &dry); err != nil {
			t.Fatalf("invalid dry-run JSON: %v\n%s", err, out)
		}
		if dry["state"] != "task::done" || dry["stage"] != nil {
			t.Fatalf("expected pr close dry-run to preview task::done without stage, got: %+v", dry)
		}

		// Real close merges PR, closes Issue, then removes prior task/stage and applies task::done
		ghCalls = nil
		out, _, err = runCLI(t, "", "pr", "close", "42", "88", "--json")
		if err != nil {
			t.Fatalf("pr close --json failed: %v", err)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("invalid pr close JSON: %v\n%s", err, out)
		}
		if res["state"] != "task::done" || res["stage"] != nil {
			t.Fatalf("expected task::done without stage in pr close JSON, got: %+v", res)
		}
		wantEdit := "gh issue edit 42 --remove-label task::in-progress --remove-label stage::verify::running --add-label task::done"
		if !slices.Contains(ghCalls, wantEdit) {
			t.Fatalf("expected atomic done label edit %q, got calls: %v", wantEdit, ghCalls)
		}
		for _, c := range ghCalls {
			if strings.HasPrefix(c, "gh label create ") {
				t.Fatalf("expected zero gh label create calls on optimistic close happy path, calls=%v", ghCalls)
			}
		}

		// Idempotent re-run when already task::done makes zero label mutations
		issueLabelsJSON = `[{"name":"task::done"}]`
		issueStateJSON = "CLOSED"
		prStateJSON = "MERGED"
		ghCalls = nil
		if _, _, err := runCLI(t, "", "pr", "close", "42", "88", "--json"); err != nil {
			t.Fatalf("idempotent pr close failed: %v", err)
		}
		for _, c := range ghCalls {
			if strings.HasPrefix(c, "gh label create ") || strings.HasPrefix(c, "gh issue edit ") {
				t.Fatalf("expected zero label mutations when already done, got: %v", ghCalls)
			}
		}

		// Exempt issue skips pipeline label mutation even on close
		issueLabelsJSON = `[{"name":"exempt:trivial"},{"name":"stage::verify::pending"}]`
		issueStateJSON = "OPEN"
		prStateJSON = "OPEN"
		ghCalls = nil
		if _, _, err := runCLI(t, "", "pr", "close", "42", "88", "--json"); err != nil {
			t.Fatalf("exempt pr close failed: %v", err)
		}
		for _, c := range ghCalls {
			if strings.HasPrefix(c, "gh label create ") || strings.HasPrefix(c, "gh issue edit ") {
				t.Fatalf("exempt issue must not mutate pipeline labels on close, got: %v", ghCalls)
			}
		}
	})
}

func TestGitHubFetchHelpers_IssuePRTimelineAndChangedFiles(t *testing.T) {
	_, cfg := setupTestRepo(t)

	// 1. CLI fallback for FetchIssue, FetchIssueComments, FetchPRDetails, FetchPRChangedFiles.
	t.Run("cli_fallback_fetch_helpers", func(t *testing.T) {
		issueBody := "```yaml\\nscope:\\n  - source/github/labels.go\\n  - source/github/gate.go\\ninvariants:\\n  - stateless\\nnon_goals:\\n  - no pipeline edits\\nacceptance:\\n  - passes\\n```"
		prBody := "```yaml\\nissue: \\\"#133\\\"\\ndeviations: none\\nevidence:\\n  - \\\"make test passed\\\"\\n```"

		restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
			if name == "gh" && len(args) >= 2 {
				switch args[0] + " " + args[1] {
				case "issue view":
					return `{"number":133,"title":"Data rules","body":"` + issueBody + `","url":"https://github.com/o/r/issues/133","state":"OPEN","labels":[{"name":"status::verify"},{"name":"claim::verify"}],"comments":[{"body":"<!-- andon:claim role=verify worker=v1 status=status::verify ts=2026-12-08T10:00:00Z -->","createdAt":"2026-12-08T10:00:00Z"}]}`, "", nil
				case "pr view":
					if slices.Contains(args, "files") {
						return `{"files":[{"path":"source/github/labels.go"},{"path":"source/github/gate.go"}]}`, "", nil
					}
					return `{"number":200,"title":"PR #200","body":"` + prBody + `","url":"https://github.com/o/r/pull/200","state":"OPEN","isDraft":false,"baseRefName":"dev","headRefName":"feat/issue-133","headRefOid":"abc1234","reviews":[],"comments":[],"statusCheckRollup":[]}`, "", nil
				}
			}
			return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
		})
		defer restore()

		issue, err := github.FetchIssue(context.Background(), cfg, 133)
		if err != nil {
			t.Fatalf("FetchIssue failed: %v", err)
		}
		if issue.Number != 133 || issue.DataLabels().Status != github.LabelStatusVerify || len(issue.Comments) != 1 {
			t.Fatalf("unexpected FetchIssue result: %+v", issue)
		}

		comments, err := github.FetchIssueComments(context.Background(), cfg, 133)
		if err != nil || len(comments) != 1 {
			t.Fatalf("FetchIssueComments = (%+v, %v), want 1 comment", comments, err)
		}

		pr, err := github.FetchPRDetails(context.Background(), cfg, 200)
		if err != nil || pr.Number != 200 || pr.IsDraft {
			t.Fatalf("unexpected FetchPRDetails result: (%+v, %v)", pr, err)
		}

		files, err := github.FetchPRChangedFiles(context.Background(), cfg, 200)
		if err != nil || !reflect.DeepEqual(files, []string{"source/github/labels.go", "source/github/gate.go"}) {
			t.Fatalf("unexpected FetchPRChangedFiles result: (%v, %v)", files, err)
		}

		// End-to-end check: ExtractIssueScope + CheckPRScope + CheckFactConsistency.
		fields, err := shared.ValidateYAMLContract(issue.Body, shared.DefaultIssueRequiredKeys, "Issue")
		if err != nil {
			t.Fatalf("ValidateYAMLContract failed: %v", err)
		}
		scopeRes := github.CheckPRScope(files, github.ExtractIssueScope(fields))
		if !scopeRes.OK {
			t.Fatalf("expected PR files inside Issue scope, got %+v", scopeRes)
		}
		factRes := github.CheckFactConsistency(issue, []github.PRSummary{pr}, shared.DefaultIssueRequiredKeys, 3)
		if !factRes.OK {
			t.Fatalf("expected consistent facts, got %+v", factRes)
		}
	})

	// 2. HTTP/2 GraphQL path including paginated FetchPRChangedFiles and ListOpenIssues comments.
	t.Run("http2_graphql_fetch_helpers_and_pagination", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)

			if strings.Contains(req.Query, "files(first: 100") {
				after, _ := req.Variables["after"].(string)
				if after == "" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"data": map[string]any{
							"repository": map[string]any{
								"pullRequest": map[string]any{
									"files": map[string]any{
										"nodes":    []map[string]any{{"path": "source/github/labels.go"}},
										"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "cursor-1"},
									},
								},
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"files": map[string]any{
									"nodes":    []map[string]any{{"path": "source/github/gate.go"}},
									"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
								},
							},
						},
					},
				})
				return
			}

			if strings.Contains(req.Query, "issues(") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"issues": map[string]any{
								"nodes": []map[string]any{
									{
										"number": 133,
										"title":  "Data rules",
										"state":  "OPEN",
										"labels": map[string]any{"nodes": []map[string]any{{"name": "status::implement"}}},
										"comments": map[string]any{"nodes": []map[string]any{
											{"body": "<!-- andon:recovery target=status::implement ts=2026-12-08T09:00:00Z -->", "createdAt": "2026-12-08T09:00:00Z"},
										}},
									},
								},
							},
						},
					},
				})
				return
			}

			w.WriteHeader(http.StatusNotFound)
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()

		restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
		defer restoreHTTP()
		t.Setenv("GH_TOKEN", "test-token")
		t.Setenv("GH_REPO", "AwayerCode/Andon")

		files, err := github.FetchPRChangedFiles(context.Background(), cfg, 200)
		if err != nil {
			t.Fatalf("HTTP2 FetchPRChangedFiles failed: %v", err)
		}
		if !reflect.DeepEqual(files, []string{"source/github/labels.go", "source/github/gate.go"}) {
			t.Fatalf("paginated FetchPRChangedFiles = %v, want [source/github/labels.go source/github/gate.go]", files)
		}

		issues, err := github.ListOpenIssues(context.Background(), cfg)
		if err != nil {
			t.Fatalf("HTTP2 ListOpenIssues failed: %v", err)
		}
		if len(issues) != 1 || len(issues[0].Comments) != 1 || issues[0].DataLabels().Status != github.LabelStatusImplement {
			t.Fatalf("expected ListOpenIssues HTTP2 to populate Comments and DataLabels, got %+v", issues)
		}
	})
}
