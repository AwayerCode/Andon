package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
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
			case "project view":
				return `{"id":"PVT_123"}`, "", nil
			case "project field-list":
				return `{"fields":[{"id":"PVTSSF_1","name":"Status","options":[{"id":"OPT_TODO","name":"Todo"},{"id":"OPT_PROG","name":"In Progress"},{"id":"OPT_DONE","name":"Done"}]}]}`, "", nil
			case "project item-add":
				return `{"id":"ITEM_1"}`, "", nil
			case "project item-edit":
				return `{}`, "", nil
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
	if createRes["issue"] != float64(42) || createRes["url"] != "https://github.com/o/r/issues/42" || createRes["boardSynced"] != true {
		t.Fatalf("unexpected issue create JSON: %+v", createRes)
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

func TestCLI_IssueStatusAndPRCloseMerge_JSONAndWriterIsolation(t *testing.T) {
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
			case "project view":
				return `{"id":"PVT_1"}`, "", nil
			case "project field-list":
				return `{"fields":[{"id":"PVTSSF_1","name":"Status","options":[{"id":"OPT_TODO","name":"Todo"},{"id":"OPT_PROG","name":"In Progress"},{"id":"OPT_DONE","name":"Done"}]}]}`, "", nil
			case "project item-add":
				return `{"id":"ITEM_1"}`, "", nil
			case "project item-edit":
				return `{}`, "", nil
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
		// issue status --dry-run --json
		out, _, err := runCLI(t, "", "issue", "status", "77", "in-progress", "--dry-run", "--json")
		if err != nil {
			return err
		}
		var statusDry map[string]any
		if err := json.Unmarshal([]byte(out), &statusDry); err != nil {
			return err
		}
		if statusDry["issue"] != float64(77) || statusDry["url"] != "https://github.com/o/r/issues/77" || statusDry["dryRun"] != true {
			t.Fatalf("unexpected issue status dry-run JSON: %+v", statusDry)
		}

		// issue status --json
		out, _, err = runCLI(t, "", "issue", "status", "77", "in-progress", "--json")
		if err != nil {
			return err
		}
		var statusRes map[string]any
		if err := json.Unmarshal([]byte(out), &statusRes); err != nil {
			return err
		}
		if statusRes["issue"] != float64(77) || statusRes["url"] != "https://github.com/o/r/issues/77" || statusRes["boardSynced"] != true {
			t.Fatalf("unexpected issue status JSON: %+v", statusRes)
		}

		// pr close --json
		out, _, err = runCLI(t, "", "pr", "close", "77", "88", "--json")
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

func TestCLI_IssueStatusCompletionsAndExamples(t *testing.T) {
	root := cli.NewRootCommand()

	issueCmd, _, err := root.Find([]string{"issue"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range issueCmd.Commands() {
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

	statusCmd, _, err := root.Find([]string{"issue", "status"})
	if err != nil {
		t.Fatal(err)
	}
	if statusCmd.ValidArgsFunction == nil {
		t.Fatal("expected ValidArgsFunction on `andon issue status`")
	}
	got, _ := statusCmd.ValidArgsFunction(statusCmd, []string{"42"}, "")
	want := []string{"todo", "in-progress", "done"}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected issue status completions: got %v, want %v", got, want)
	}
	gotFirst, _ := statusCmd.ValidArgsFunction(statusCmd, nil, "")
	if len(gotFirst) != 0 {
		t.Fatalf("expected no completions for first positional arg <issue#>, got %v", gotFirst)
	}
}
