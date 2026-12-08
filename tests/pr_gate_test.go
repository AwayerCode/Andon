package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestExtractStructuredVerdict(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{"## Verdict: `APPROVE`", "APPROVE"},
		{"**Verdict:** `APPROVE`", "APPROVE"},
		{"## Verdict: **APPROVE** (all checks passed)", "APPROVE"},
		{"## Decision: `APPROVE`.", "APPROVE"},
		{"- **Decision**: REQUEST_CHANGES", "REQUEST_CHANGES"},
		{"Verdict: APPROVE", "APPROVE"},
		{"APPROVE", "APPROVE"},
		{"### `REQUEST_CHANGES`", "REQUEST_CHANGES"},
		{"General comment: please APPROVE this once you finish reviewing, thanks", ""},
		{"Verdict: not ready to APPROVE yet, please fix unit tests first", ""},
		{"- Decision: fixes pushed, ready for APPROVE", ""},
		{"Decision: do not APPROVE yet", ""},
		{"> ## Verdict: `APPROVE`", ""},
		{"```markdown\n## Verdict: `APPROVE`\n```", ""},
		{"~~~\nAPPROVE\n~~~", ""},
		{"## Verdict: `REQUEST_CHANGES`\nAfter fixes:\n## Verdict: `APPROVE`", "APPROVE"},
	}
	for _, tc := range cases {
		if got := github.ExtractStructuredVerdict(tc.body); got != tc.want {
			t.Fatalf("body %q: got %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestEvaluateReviewApproval(t *testing.T) {
	// Stale commit OID rejected even when GitHub reviewDecision is still APPROVED
	ok, reason := github.EvaluateReviewApproval("newhead1234", "APPROVED", []github.ReviewRecord{
		{
			State:       "APPROVED",
			Body:        "LGTM",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &github.ReviewCommit{OID: "oldhead5678"},
		},
	}, nil)
	if ok || !strings.Contains(reason, "stale commit") {
		t.Fatalf("expected stale APPROVED reviewDecision rejection, got (%v, %q)", ok, reason)
	}

	// Older APPROVED overridden by newer COMMENTED REQUEST_CHANGES must be rejected even if reviewDecision is APPROVED
	ok, reason = github.EvaluateReviewApproval("newhead1234", "APPROVED", []github.ReviewRecord{
		{
			State:       "APPROVED",
			Body:        "LGTM",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &github.ReviewCommit{OID: "newhead1234"},
		},
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `REQUEST_CHANGES`",
			SubmittedAt: "2026-11-29T10:05:00Z",
			Commit:      &github.ReviewCommit{OID: "newhead1234"},
		},
	}, nil)
	if ok || !strings.Contains(reason, "REQUEST_CHANGES") {
		t.Fatalf("expected newer REQUEST_CHANGES to block APPROVED, got (%v, %q)", ok, reason)
	}

	// DISMISSED and PENDING reviews must be ignored
	ok, _ = github.EvaluateReviewApproval("newhead1234", "", []github.ReviewRecord{
		{
			State:       "DISMISSED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &github.ReviewCommit{OID: "newhead1234"},
		},
		{
			State:       "PENDING",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T10:05:00Z",
			Commit:      &github.ReviewCommit{OID: "newhead1234"},
		},
	}, nil)
	if ok {
		t.Fatal("expected DISMISSED/PENDING reviews to be ignored")
	}

	// Ordinary PR comment cannot grant APPROVE (lacks commit.oid binding)
	ok, _ = github.EvaluateReviewApproval("newhead1234", "", nil, []github.ReviewRecord{
		{
			Body:      "## Verdict: `APPROVE`",
			CreatedAt: "2026-11-29T11:00:00Z",
		},
	})
	if ok {
		t.Fatal("expected ordinary PR comment APPROVE to be rejected")
	}

	// Ordinary PR comment REQUEST_CHANGES after earlier APPROVE conservatively blocks merge
	ok, reason = github.EvaluateReviewApproval("newhead1234", "", []github.ReviewRecord{
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &github.ReviewCommit{OID: "newhead1234"},
		},
	}, []github.ReviewRecord{
		{
			Body:      "## Verdict: `REQUEST_CHANGES`",
			CreatedAt: "2026-11-29T10:10:00Z",
		},
	})
	if ok || !strings.Contains(reason, "REQUEST_CHANGES") {
		t.Fatalf("expected comment REQUEST_CHANGES to conservatively block, got (%v, %q)", ok, reason)
	}

	// Review missing Commit.OID rejected when headRefOID is known
	ok, reason = github.EvaluateReviewApproval("newhead1234", "", []github.ReviewRecord{
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T11:00:00Z",
		},
	}, nil)
	if ok || !strings.Contains(reason, "commit.oid") {
		t.Fatalf("expected missing commit.oid rejection, got (%v, %q)", ok, reason)
	}

	// Matching commit OID approved
	ok, reason = github.EvaluateReviewApproval("newhead1234", "", []github.ReviewRecord{
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `REQUEST_CHANGES`",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &github.ReviewCommit{OID: "oldhead5678"},
		},
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T11:00:00Z",
			Commit:      &github.ReviewCommit{OID: "newhead1234"},
		},
	}, nil)
	if !ok {
		t.Fatalf("expected approval on matching HEAD, got reason: %q", reason)
	}
}

func TestEvaluateCIChecks(t *testing.T) {
	res := github.EvaluateCIChecks([]github.StatusCheckRecord{
		{Name: "Backend", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{Name: "Miniapp", Status: "IN_PROGRESS"},
	})
	if res.OK || len(res.Pending) != 1 || len(res.Passed) != 1 {
		t.Fatalf("unexpected pending CI evaluation: %+v", res)
	}

	okRes := github.EvaluateCIChecks([]github.StatusCheckRecord{
		{Name: "Backend", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{TypeName: "StatusContext", Context: "deploy-check", State: "SUCCESS"},
	})
	if !okRes.OK {
		t.Fatalf("expected passing CI checks, got: %+v", okRes)
	}
}

func TestPRGate_CloseLabelSyncRespectsGatesAndForce(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	prBody := "```yaml\\nissue: \\\"#55\\\"\\ndeviations: none\\nevidence:\\n  - \\\"ok\\\"\\n```"

	var (
		mu           sync.Mutex
		ghCalls      []string
		reviewsJSON  string
		checksJSON   string
		failCloseIss bool
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if name == "git" {
			if len(args) >= 2 && args[0] == "rev-parse" {
				return repoRoot, "", nil
			}
			return "", "", nil
		}
		if name == "gh" && len(args) >= 2 {
			mu.Lock()
			ghCalls = append(ghCalls, cmdStr)
			revSnap := reviewsJSON
			chkSnap := checksJSON
			failClose := failCloseIss
			mu.Unlock()
			switch args[0] + " " + args[1] {
			case "issue view":
				return `{"number":55,"url":"https://github.com/o/r/issues/55","state":"OPEN","labels":[{"name":"task::in-progress"},{"name":"stage::verify::running"}]}`, "", nil
			case "pr view":
				return `{"number":99,"url":"https://github.com/o/r/pull/99","body":"` + prBody + `","state":"OPEN","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"feat/issue-55","headRefOid":"abc1234","reviewDecision":"","reviews":` + revSnap + `,"comments":[],"statusCheckRollup":` + chkSnap + `}`, "", nil
			case "pr merge", "label create", "issue edit":
				return "", "", nil
			case "issue close":
				if failClose {
					return "", "api error", errors.New("exit 1")
				}
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	assertNoLabelMutations := func(t *testing.T, calls []string) {
		t.Helper()
		for _, c := range calls {
			if strings.HasPrefix(c, "gh label create ") || strings.HasPrefix(c, "gh issue edit ") {
				t.Fatalf("expected zero label mutations on failed gate/close, got calls: %v", calls)
			}
		}
	}

	// 1. Failing review gate blocks close and performs zero label mutations
	ghCalls = nil
	reviewsJSON = `[]`
	checksJSON = `[{"name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]`
	failCloseIss = false
	if err := github.ClosePR(context.Background(), github.ClosePROptions{
		IssueRef: "55",
		PRRef:    "99",
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "review gate failed") {
		t.Fatalf("expected review gate failure, got: %v", err)
	}
	assertNoLabelMutations(t, ghCalls)

	// 2. Failing CI gate blocks close and performs zero label mutations
	ghCalls = nil
	reviewsJSON = `[{"state":"APPROVED","body":"## Verdict: APPROVE","commit":{"oid":"abc1234"},"submittedAt":"2026-01-01T00:00:00Z"}]`
	checksJSON = `[{"name":"CI","status":"COMPLETED","conclusion":"FAILURE"}]`
	if err := github.ClosePR(context.Background(), github.ClosePROptions{
		IssueRef: "55",
		PRRef:    "99",
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "CI gate failed") {
		t.Fatalf("expected CI gate failure, got: %v", err)
	}
	assertNoLabelMutations(t, ghCalls)

	// 3. Issue close failure aborts before transitioning labels to task::done
	ghCalls = nil
	checksJSON = `[{"name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]`
	failCloseIss = true
	if err := github.ClosePR(context.Background(), github.ClosePROptions{
		IssueRef: "55",
		PRRef:    "99",
		Stdout:   &bytes.Buffer{},
		Stderr:   &bytes.Buffer{},
	}); err == nil {
		t.Fatal("expected error when gh issue close fails")
	}
	assertNoLabelMutations(t, ghCalls)

	// 4. --force bypasses gates and transitions stage::verify::running -> task::done (removing stage::*)
	ghCalls = nil
	reviewsJSON = `[]`
	checksJSON = `[{"name":"CI","status":"COMPLETED","conclusion":"FAILURE"}]`
	failCloseIss = false
	var outBuf bytes.Buffer
	if err := github.ClosePR(context.Background(), github.ClosePROptions{
		IssueRef: "55",
		PRRef:    "99",
		Force:    true,
		Stdout:   &outBuf,
		Stderr:   &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("force ClosePR failed: %v", err)
	}
	wantEdit := "gh issue edit 55 --remove-label task::in-progress --remove-label stage::verify::running --add-label task::done"
	if !slices.Contains(ghCalls, wantEdit) {
		t.Fatalf("expected force close to apply %q, got calls: %v", wantEdit, ghCalls)
	}
	if !strings.Contains(outBuf.String(), "task::done") {
		t.Fatalf("expected force close text output to report task::done, got:\n%s", outBuf.String())
	}
}

func TestCountReworkRoundsSinceRecovery(t *testing.T) {
	reviews := []github.ReviewRecord{
		{
			State:       "CHANGES_REQUESTED",
			Body:        "Fix bug 1",
			SubmittedAt: "2026-12-08T10:00:00Z",
			Commit:      &github.ReviewCommit{OID: "aaa1111"},
		},
		{
			State:       "DISMISSED",
			Body:        "## Verdict: `REQUEST_CHANGES`",
			SubmittedAt: "2026-12-08T10:05:00Z",
			Commit:      &github.ReviewCommit{OID: "aaa1111"},
		},
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `REQUEST_CHANGES`",
			SubmittedAt: "2026-12-08T10:10:00Z",
			Commit:      &github.ReviewCommit{OID: "bbb2222"},
		},
		{
			State:       "APPROVED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-12-08T10:15:00Z",
			Commit:      &github.ReviewCommit{OID: "ccc3333"},
		},
		{
			State:       "CHANGES_REQUESTED",
			Body:        "Regression found after recovery",
			SubmittedAt: "2026-12-08T11:30:00Z",
			Commit:      &github.ReviewCommit{OID: "ddd4444"},
		},
	}
	prComments := []github.ReviewRecord{
		{
			Body:      "Casual note mentioning REQUEST_CHANGES in prose only",
			CreatedAt: "2026-12-08T10:12:00Z",
		},
		{
			Body:      "## Verdict: `REQUEST_CHANGES`",
			CreatedAt: "2026-12-08T12:00:00Z",
		},
	}

	// 1. No recovery anchor -> full timeline counts all 4 effective REQUEST_CHANGES events.
	if got := github.CountReworkRoundsSinceRecovery(reviews, prComments, nil); got != 4 {
		t.Fatalf("CountReworkRoundsSinceRecovery(no recovery) = %d, want 4", got)
	}

	// 2. Quoted or fenced recovery marker must be ignored.
	fakeIssueComments := []github.ReviewRecord{
		{
			Body:      "```html\n" + github.FormatRecoveryMarker(github.LabelStatusImplement, time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)) + "\n```",
			CreatedAt: "2026-12-08T11:00:00Z",
		},
		{
			Body:      "> " + github.FormatRecoveryMarker(github.LabelStatusImplement, time.Date(2026, 12, 8, 11, 5, 0, 0, time.UTC)),
			CreatedAt: "2026-12-08T11:05:00Z",
		},
	}
	if got := github.CountReworkRoundsSinceRecovery(reviews, prComments, fakeIssueComments); got != 4 {
		t.Fatalf("fenced/quoted recovery marker must be ignored: got %d, want 4", got)
	}

	// 3. Real recovery anchor at 11:00:00Z resets earlier rounds -> only 11:30 and 12:00 count (2).
	recoveryComments := []github.ReviewRecord{
		{
			Body:      github.FormatRecoveryMarker(github.LabelStatusImplement, time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)),
			CreatedAt: "2026-12-08T11:00:00Z",
		},
	}
	if got := github.CountReworkRoundsSinceRecovery(reviews, prComments, recoveryComments); got != 2 {
		t.Fatalf("CountReworkRoundsSinceRecovery(after 11:00) = %d, want 2", got)
	}

	// 4. Multiple recovery anchors: strictly after the LATEST anchor (11:30:00Z -> 11:30 excluded, only 12:00 counts).
	recoveryComments = append(recoveryComments, github.ReviewRecord{
		Body:      github.FormatRecoveryMarker(github.LabelStatusDesign, time.Date(2026, 12, 8, 11, 30, 0, 0, time.UTC)),
		CreatedAt: "2026-12-08T11:30:00Z",
	})
	if got := github.CountReworkRoundsSinceRecovery(reviews, prComments, recoveryComments); got != 1 {
		t.Fatalf("CountReworkRoundsSinceRecovery(after latest 11:30) = %d, want 1", got)
	}
}

func TestCheckPRScope(t *testing.T) {
	// 1. Directory, exact file, glob, and normalized slash/Windows paths all stay inside scope.
	res := github.CheckPRScope(
		[]string{
			"./source/github/labels.go",
			`source\github\gate.go`,
			"source/github/sub/helper.go",
			"tests/pr_gate_test.go",
			"README.md",
		},
		[]string{
			"source/github/**",
			"tests/*_test.go",
			"./README.md",
		},
	)
	if !res.OK || len(res.OutOfScope) != 0 {
		t.Fatalf("expected all files in scope, got %+v", res)
	}

	// 2. Prefix-boundary attacks, sibling files, and path traversal are deterministically rejected.
	badRes := github.CheckPRScope(
		[]string{
			"source/github/labels.go",
			"source/github2/sneaky.go",
			"source/github/labels.go.bak",
			"../outside.go",
			"source/github/../../escape.go",
			"source/github/../../../above-root.go",
			"source/cli/root.go",
		},
		[]string{
			"source/github/labels.go",
		},
	)
	wantOut := []string{
		"../outside.go",
		"escape.go",
		"source/cli/root.go",
		"source/github/../../../above-root.go",
		"source/github/labels.go.bak",
		"source/github2/sneaky.go",
	}
	if badRes.OK || !reflect.DeepEqual(badRes.OutOfScope, wantOut) {
		t.Fatalf("CheckPRScope boundary check = %+v, want OutOfScope=%v", badRes, wantOut)
	}

	// 3. Directory scope "source/github" must NOT match sibling "source/github-extra/x.go".
	siblingRes := github.CheckPRScope(
		[]string{"source/github/gate.go", "source/github-extra/x.go"},
		[]string{"source/github/"},
	)
	if siblingRes.OK || !reflect.DeepEqual(siblingRes.OutOfScope, []string{"source/github-extra/x.go"}) {
		t.Fatalf("expected sibling directory rejection, got %+v", siblingRes)
	}

	// 4. Repo-wide wildcard "." / "**" allows valid repo-relative files but still rejects traversal.
	wideOK := github.CheckPRScope([]string{"a/b/c.go"}, []string{"**"})
	if !wideOK.OK {
		t.Fatalf("expected repo-wide wildcard to pass, got %+v", wideOK)
	}
	wideTraversal := github.CheckPRScope([]string{"../secret.txt"}, []string{"."})
	if wideTraversal.OK {
		t.Fatalf("expected traversal outside repo to fail even with '.', got %+v", wideTraversal)
	}

	// 5. Empty allowed scope rejects non-empty changes and passes empty changes.
	if emptyChanges := github.CheckPRScope(nil, nil); !emptyChanges.OK {
		t.Fatalf("expected empty changes to pass, got %+v", emptyChanges)
	}
	if emptyScope := github.CheckPRScope([]string{"source/github/gate.go"}, nil); emptyScope.OK {
		t.Fatalf("expected empty allowed scope with changed files to fail, got %+v", emptyScope)
	}
}

func TestCheckFactConsistency(t *testing.T) {
	validIssueBody := "```yaml\nscope:\n  - source/github/gate.go\ninvariants:\n  - stateless\nnon_goals:\n  - no ui\nacceptance:\n  - make test passes\n```\n\n## 1. Goal\nTest.\n"
	validPRBody := "```yaml\nissue: \"#133\"\ndeviations: none\nevidence:\n  - \"make test passed\"\n```\n"
	otherPRBody := "```yaml\nissue: \"#999\"\ndeviations: none\nevidence:\n  - \"unrelated\"\n```\n"
	invalidPRBody := "```yaml\nissue: \"#133\"\n```\n"

	makeIssue := func(state, body string, labels []string, comments []github.ReviewRecord) github.IssueSummary {
		var raw []struct {
			Name string `json:"name"`
		}
		_ = raw
		iss := github.IssueSummary{
			Number:   133,
			State:    state,
			Body:     body,
			Comments: comments,
		}
		// Populate labels via JSON unmarshal to stay decoupled from unexported label struct.
		var sb strings.Builder
		sb.WriteString(`{"labels":[`)
		for i, l := range labels {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`{"name":"` + l + `"}`)
		}
		sb.WriteString(`]}`)
		var tmp github.IssueSummary
		if err := json.Unmarshal([]byte(sb.String()), &tmp); err != nil {
			t.Fatal(err)
		}
		iss.Labels = tmp.Labels
		return iss
	}

	// 1. Valid status::design (raw issue without YAML contract yet) -> OK.
	designRes := github.CheckFactConsistency(
		makeIssue("OPEN", "Raw design draft without YAML yet", []string{github.LabelStatusDesign}, nil),
		nil,
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if !designRes.OK || designRes.Status != github.LabelStatusDesign {
		t.Fatalf("expected valid design issue, got %+v", designRes)
	}

	// 2. Valid status::verify with 1 open non-Draft PR (and unrelated PR #999 ignored) -> OK.
	verifyOK := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusVerify, github.LabelClaimVerify}, nil),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", IsDraft: false, Body: validPRBody},
			{Number: 202, State: "OPEN", IsDraft: true, Body: otherPRBody},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if !verifyOK.OK || verifyOK.OpenPRCount != 1 || verifyOK.EscalateToHuman {
		t.Fatalf("expected valid status::verify, got %+v", verifyOK)
	}

	// 3. status::verify with Draft PR -> rejected.
	verifyDraft := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusVerify}, nil),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", IsDraft: true, Body: validPRBody},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if verifyDraft.OK || !strings.Contains(verifyDraft.Reason, "Draft") {
		t.Fatalf("expected Draft PR rejection for status::verify, got %+v", verifyDraft)
	}

	// 4. status::verify with 0 open PRs -> rejected.
	verifyNoPR := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusVerify}, nil),
		nil,
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if verifyNoPR.OK || !strings.Contains(verifyNoPR.Reason, "found 0") {
		t.Fatalf("expected 0-PR rejection for status::verify, got %+v", verifyNoPR)
	}

	// 5. OpenPRCount > 1 -> rejected & EscalateToHuman=true.
	multiPR := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusImplement}, nil),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", Body: validPRBody},
			{Number: 202, State: "OPEN", Body: validPRBody},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if multiPR.OK || multiPR.OpenPRCount != 2 || !multiPR.EscalateToHuman {
		t.Fatalf("expected OpenPRCount>1 escalation, got %+v", multiPR)
	}

	// 6. Invalid PR YAML contract on linked open PR -> rejected.
	badPRContract := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusImplement}, nil),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", Body: invalidPRBody},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if badPRContract.OK || !strings.Contains(badPRContract.Reason, "PR #201 contract invalid") {
		t.Fatalf("expected invalid PR contract failure, got %+v", badPRContract)
	}

	// 7. status::done requires CLOSED Issue and 0 open PRs (MERGED PR is allowed).
	doneOK := github.CheckFactConsistency(
		makeIssue("CLOSED", validIssueBody, []string{github.LabelStatusDone}, nil),
		[]github.PRSummary{
			{Number: 201, State: "MERGED", Body: validPRBody},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if !doneOK.OK || doneOK.OpenPRCount != 0 {
		t.Fatalf("expected valid status::done, got %+v", doneOK)
	}
	doneOpenIssue := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusDone}, nil),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", Body: validPRBody},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if doneOpenIssue.OK || !strings.Contains(doneOpenIssue.Reason, "CLOSED Issue") || !strings.Contains(doneOpenIssue.Reason, "0 open PRs") {
		t.Fatalf("expected status::done violation for OPEN issue + open PR, got %+v", doneOpenIssue)
	}

	// 8. Rework limit breach (>= reworkLimit) triggers EscalateToHuman, and recovery anchor resets it.
	reworkReviews := []github.ReviewRecord{
		{State: "CHANGES_REQUESTED", SubmittedAt: "2026-12-08T10:00:00Z"},
		{State: "CHANGES_REQUESTED", SubmittedAt: "2026-12-08T10:15:00Z"},
		{State: "CHANGES_REQUESTED", SubmittedAt: "2026-12-08T10:30:00Z"},
	}
	reworkBreach := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusImplement}, nil),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", Body: validPRBody, Reviews: reworkReviews},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if reworkBreach.OK || !reworkBreach.EscalateToHuman || !reworkBreach.ReworkLimitExceeded || reworkBreach.ReworkRounds != 3 {
		t.Fatalf("expected rework limit breach escalation, got %+v", reworkBreach)
	}

	// After human recovery anchor at 10:20:00Z, only 10:30:00Z counts (1 < 3) -> OK!
	afterRecovery := github.CheckFactConsistency(
		makeIssue("OPEN", validIssueBody, []string{github.LabelStatusImplement}, []github.ReviewRecord{
			{
				Body:      github.FormatRecoveryMarker(github.LabelStatusImplement, time.Date(2026, 12, 8, 10, 20, 0, 0, time.UTC)),
				CreatedAt: "2026-12-08T10:20:00Z",
			},
		}),
		[]github.PRSummary{
			{Number: 201, State: "OPEN", Body: validPRBody, Reviews: reworkReviews},
		},
		shared.DefaultIssueRequiredKeys,
		3,
	)
	if !afterRecovery.OK || afterRecovery.EscalateToHuman || afterRecovery.ReworkRounds != 1 {
		t.Fatalf("expected recovery anchor to reset rework rounds to 1, got %+v", afterRecovery)
	}
}
