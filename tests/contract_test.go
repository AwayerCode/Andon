package tests

import (
	"reflect"
	"testing"

	"github.com/AwayerCode/Andon/internal/shared"
)

func TestValidateYAMLContract_IssueAndPR(t *testing.T) {
	validIssue := "\uFEFF```yaml\n" +
		"scope:\n  - backend/source/a.ts\n" +
		"invariants:\n  - \"Preserve #123 compatibility invariant\"\n" +
		"non_goals:\n  - \"No migration in this iteration\"\n" +
		"acceptance:\n  - \"All unit tests pass\"\n" +
		"```\n\n## Goal\n"

	fields, err := shared.ValidateYAMLContract(validIssue, []string{"scope", "invariants", "non_goals", "acceptance"}, "Issue")
	if err != nil {
		t.Fatalf("expected valid issue contract, got error: %v", err)
	}
	inv, ok := fields["invariants"].([]any)
	if !ok || len(inv) != 1 || inv[0] != "Preserve #123 compatibility invariant" {
		t.Fatalf("unexpected invariants value: %#v", fields["invariants"])
	}

	// Trailing spaces/tabs after closing fence must still parse cleanly
	trailingSpaceFence := "```yaml\nscope: [a.ts]\n```   \t\n\n## Goal\n"
	if _, err := shared.ValidateYAMLContract(trailingSpaceFence, []string{"scope"}, "Issue"); err != nil {
		t.Fatalf("expected trailing spaces after closing fence to be accepted, got: %v", err)
	}

	missingField := "```yml\nscope: [a.ts]\ninvariants: []\nnon_goals: [x]\nacceptance: [y]\n```\n"
	if _, err := shared.ValidateYAMLContract(missingField, []string{"scope", "invariants", "non_goals", "acceptance"}, "Issue"); err == nil {
		t.Fatal("expected error for empty invariants array")
	}

	if _, err := shared.ValidateYAMLContract("## No yaml block", []string{"scope"}, "Issue"); err == nil {
		t.Fatal("expected error when top yaml block is missing")
	}
}

func TestExtractLinkedIssueNumberAndParsers(t *testing.T) {
	for _, tc := range []struct {
		val  any
		want int
		ok   bool
	}{
		{"#123", 123, true},
		{"456", 456, true},
		{789, 789, true},
		{"#0", 0, false},
		{"abc", 0, false},
		{nil, 0, false},
	} {
		got, ok := shared.ExtractLinkedIssueNumber(map[string]any{"issue": tc.val})
		if ok != tc.ok || got != tc.want {
			t.Fatalf("input %#v: got (%d, %v), want (%d, %v)", tc.val, got, ok, tc.want, tc.ok)
		}
	}

	if n, err := shared.ParsePositiveInt("#42", "issue#"); err != nil || n != 42 {
		t.Fatalf("ParsePositiveInt(#42) = (%d, %v)", n, err)
	}
	if _, err := shared.ParsePositiveInt("0", "issue#"); err == nil {
		t.Fatal("expected error for 0")
	}
	if sha, err := shared.ParseCommitSHA("a9ce8ba2"); err != nil || sha != "a9ce8ba2" {
		t.Fatalf("ParseCommitSHA failed: %q, %v", sha, err)
	}
	if _, err := shared.ParseCommitSHA("please approve"); err == nil {
		t.Fatal("expected free-text --since to be rejected")
	}

	labels := shared.SplitLabels([]string{" P1, type:bug ", "", "exempt:trivial"})
	wantLabels := []string{"P1", "type:bug", "exempt:trivial"}
	if !reflect.DeepEqual(labels, wantLabels) {
		t.Fatalf("SplitLabels got %v, want %v", labels, wantLabels)
	}
}
