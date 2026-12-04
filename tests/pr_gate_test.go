package tests

import (
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/internal/pr"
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
		if got := pr.ExtractStructuredVerdict(tc.body); got != tc.want {
			t.Fatalf("body %q: got %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestEvaluateReviewApproval(t *testing.T) {
	// Stale commit OID rejected even when GitHub reviewDecision is still APPROVED
	ok, reason := pr.EvaluateReviewApproval("newhead1234", "APPROVED", []pr.ReviewRecord{
		{
			State:       "APPROVED",
			Body:        "LGTM",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &pr.ReviewCommit{OID: "oldhead5678"},
		},
	}, nil)
	if ok || !strings.Contains(reason, "stale commit") {
		t.Fatalf("expected stale APPROVED reviewDecision rejection, got (%v, %q)", ok, reason)
	}

	// Older APPROVED overridden by newer COMMENTED REQUEST_CHANGES must be rejected even if reviewDecision is APPROVED
	ok, reason = pr.EvaluateReviewApproval("newhead1234", "APPROVED", []pr.ReviewRecord{
		{
			State:       "APPROVED",
			Body:        "LGTM",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &pr.ReviewCommit{OID: "newhead1234"},
		},
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `REQUEST_CHANGES`",
			SubmittedAt: "2026-11-29T10:05:00Z",
			Commit:      &pr.ReviewCommit{OID: "newhead1234"},
		},
	}, nil)
	if ok || !strings.Contains(reason, "REQUEST_CHANGES") {
		t.Fatalf("expected newer REQUEST_CHANGES to block APPROVED, got (%v, %q)", ok, reason)
	}

	// DISMISSED and PENDING reviews must be ignored
	ok, _ = pr.EvaluateReviewApproval("newhead1234", "", []pr.ReviewRecord{
		{
			State:       "DISMISSED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &pr.ReviewCommit{OID: "newhead1234"},
		},
		{
			State:       "PENDING",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T10:05:00Z",
			Commit:      &pr.ReviewCommit{OID: "newhead1234"},
		},
	}, nil)
	if ok {
		t.Fatal("expected DISMISSED/PENDING reviews to be ignored")
	}

	// Ordinary PR comment cannot grant APPROVE (lacks commit.oid binding)
	ok, _ = pr.EvaluateReviewApproval("newhead1234", "", nil, []pr.ReviewRecord{
		{
			Body:      "## Verdict: `APPROVE`",
			CreatedAt: "2026-11-29T11:00:00Z",
		},
	})
	if ok {
		t.Fatal("expected ordinary PR comment APPROVE to be rejected")
	}

	// Ordinary PR comment REQUEST_CHANGES after earlier APPROVE conservatively blocks merge
	ok, reason = pr.EvaluateReviewApproval("newhead1234", "", []pr.ReviewRecord{
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &pr.ReviewCommit{OID: "newhead1234"},
		},
	}, []pr.ReviewRecord{
		{
			Body:      "## Verdict: `REQUEST_CHANGES`",
			CreatedAt: "2026-11-29T10:10:00Z",
		},
	})
	if ok || !strings.Contains(reason, "REQUEST_CHANGES") {
		t.Fatalf("expected comment REQUEST_CHANGES to conservatively block, got (%v, %q)", ok, reason)
	}

	// Review missing Commit.OID rejected when headRefOID is known
	ok, reason = pr.EvaluateReviewApproval("newhead1234", "", []pr.ReviewRecord{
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
	ok, reason = pr.EvaluateReviewApproval("newhead1234", "", []pr.ReviewRecord{
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `REQUEST_CHANGES`",
			SubmittedAt: "2026-11-29T10:00:00Z",
			Commit:      &pr.ReviewCommit{OID: "oldhead5678"},
		},
		{
			State:       "COMMENTED",
			Body:        "## Verdict: `APPROVE`",
			SubmittedAt: "2026-11-29T11:00:00Z",
			Commit:      &pr.ReviewCommit{OID: "newhead1234"},
		},
	}, nil)
	if !ok {
		t.Fatalf("expected approval on matching HEAD, got reason: %q", reason)
	}
}

func TestEvaluateCIChecks(t *testing.T) {
	res := pr.EvaluateCIChecks([]pr.StatusCheckRecord{
		{Name: "Backend", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{Name: "Miniapp", Status: "IN_PROGRESS"},
	})
	if res.OK || len(res.Pending) != 1 || len(res.Passed) != 1 {
		t.Fatalf("unexpected pending CI evaluation: %+v", res)
	}

	okRes := pr.EvaluateCIChecks([]pr.StatusCheckRecord{
		{Name: "Backend", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{TypeName: "StatusContext", Context: "deploy-check", State: "SUCCESS"},
	})
	if !okRes.OK {
		t.Fatalf("expected passing CI checks, got: %+v", okRes)
	}
}
