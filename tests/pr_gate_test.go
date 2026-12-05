package tests

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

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
				return `{"number":55,"url":"https://github.com/o/r/issues/55","state":"OPEN","labels":[{"name":"state:in-progress"},{"name":"stage:verify"}]}`, "", nil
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

	// 3. Issue close failure aborts before transitioning labels to state:done + stage:done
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

	// 4. --force bypasses gates and transitions stage:verify -> state:done + stage:done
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
	wantEdit := "gh issue edit 55 --remove-label state:in-progress --remove-label stage:verify --add-label state:done --add-label stage:done"
	if !slices.Contains(ghCalls, wantEdit) {
		t.Fatalf("expected force close to apply %q, got calls: %v", wantEdit, ghCalls)
	}
	if !strings.Contains(outBuf.String(), "state:done, stage:done") {
		t.Fatalf("expected force close text output to report state:done/stage:done, got:\n%s", outBuf.String())
	}
}
