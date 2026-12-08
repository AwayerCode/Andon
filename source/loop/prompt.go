package loop

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// StripANSI removes ANSI CSI and OSC escape sequences so logs and DTOs stay pure data.
func StripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	return ansiEscapeRe.ReplaceAllString(s, "")
}

// PromptContext holds all inputs used to assemble a role execution prompt.
type PromptContext struct {
	RepoRoot    string              `json:"repoRoot"`
	Role        string              `json:"role"`
	WorkerID    string              `json:"workerId"`
	WorkDir     string              `json:"workDir,omitempty"`
	Issue       github.IssueSummary `json:"issue"`
	LinkedPR    *github.PRSummary   `json:"linkedPr,omitempty"`
	ReworkRound int                 `json:"reworkRound,omitempty"`
	ReworkLimit int                 `json:"reworkLimit,omitempty"`
}

// BuildRoleEnv returns a copy of baseEnv with explicit ANDON_ROLE, ANDON_WORKER_ID, and ANDON_ISSUE set.
func BuildRoleEnv(baseEnv []string, role, workerID string, issueNum int) []string {
	overrides := map[string]string{
		"ANDON_ROLE":      strings.ToLower(strings.TrimSpace(role)),
		"ANDON_WORKER_ID": strings.TrimSpace(workerID),
		"ANDON_ISSUE":     strconv.Itoa(issueNum),
	}
	out := make([]string, 0, len(baseEnv)+len(overrides))
	for _, entry := range baseEnv {
		if k, _, ok := strings.Cut(entry, "="); ok {
			if _, drop := overrides[k]; drop {
				continue
			}
		}
		out = append(out, entry)
	}
	return append(out,
		"ANDON_ROLE="+overrides["ANDON_ROLE"],
		"ANDON_WORKER_ID="+overrides["ANDON_WORKER_ID"],
		"ANDON_ISSUE="+overrides["ANDON_ISSUE"],
	)
}

// LatestRequestChangesReviews extracts the latest REQUEST_CHANGES review entries from a PR timeline.
// When the latest REQUEST_CHANGES entry is bound to a commit OID, all REQUEST_CHANGES entries on
// that commit are returned in chronological order; otherwise only the single latest entry is returned.
func LatestRequestChangesReviews(pr github.PRSummary) []github.ReviewTimelineEntry {
	timeline := github.BuildReviewTimeline(pr.Reviews, pr.Comments)
	lastIdx := -1
	for i := len(timeline) - 1; i >= 0; i-- {
		if timeline[i].Verdict == "REQUEST_CHANGES" {
			lastIdx = i
			break
		}
	}
	if lastIdx < 0 {
		return nil
	}
	latest := timeline[lastIdx]
	targetOID := strings.TrimSpace(latest.CommitOID)
	if targetOID == "" {
		return []github.ReviewTimelineEntry{latest}
	}
	var out []github.ReviewTimelineEntry
	for _, entry := range timeline {
		if entry.Verdict == "REQUEST_CHANGES" && strings.TrimSpace(entry.CommitOID) == targetOID {
			out = append(out, entry)
		}
	}
	if len(out) == 0 {
		return []github.ReviewTimelineEntry{latest}
	}
	return out
}

// BuildTaskPrompt loads the role's SKILL.md via shared.ReadRoleSkill(repoRoot, role) and renders
// a pure-text task prompt containing role instructions, Issue details/YAML contract, and
// (when linkedPR is present for rework or verify) PR metadata, CI summary, and latest
// REQUEST_CHANGES review comments.
func BuildTaskPrompt(pctx PromptContext) (string, error) {
	role := strings.ToLower(strings.TrimSpace(pctx.Role))
	taskLabel, ok := github.TaskForRole(role)
	if !ok {
		return "", fmt.Errorf("invalid role %q (expected one of: %s)", pctx.Role, strings.Join(shared.ManagedSkillRoles, ", "))
	}

	skillContent, err := shared.ReadRoleSkill(pctx.RepoRoot, role)
	if err != nil {
		return "", fmt.Errorf("failed to load role skill andon-%s: %w", role, err)
	}

	var b strings.Builder
	b.WriteString("# Andon Task Execution\n\n")
	fmt.Fprintf(&b, "- Role: `%s` (`%s`)\n", role, taskLabel)
	if w := strings.TrimSpace(pctx.WorkerID); w != "" {
		fmt.Fprintf(&b, "- Worker ID: `%s`\n", w)
	}
	fmt.Fprintf(&b, "- Target Issue: #%d — %s\n", pctx.Issue.Number, StripANSI(strings.TrimSpace(pctx.Issue.Title)))
	if u := strings.TrimSpace(pctx.Issue.URL); u != "" {
		fmt.Fprintf(&b, "- Issue URL: %s\n", u)
	}
	if wd := strings.TrimSpace(pctx.WorkDir); wd != "" {
		fmt.Fprintf(&b, "- Working Directory: `%s`\n", wd)
	}
	if pctx.ReworkLimit > 0 && pctx.ReworkRound > 0 {
		fmt.Fprintf(&b, "- Online Rework Round: %d / %d\n", pctx.ReworkRound, pctx.ReworkLimit)
	}

	b.WriteString("\n## Role Skill (`andon-")
	b.WriteString(role)
	b.WriteString("`)\n\n")
	b.WriteString(StripANSI(strings.TrimSpace(skillContent)))
	b.WriteString("\n")

	fmt.Fprintf(&b, "\n## Target Issue (#%d)\n\n", pctx.Issue.Number)
	fmt.Fprintf(&b, "- Title: %s\n", StripANSI(strings.TrimSpace(pctx.Issue.Title)))
	if st := strings.TrimSpace(pctx.Issue.State); st != "" {
		fmt.Fprintf(&b, "- State: %s\n", st)
	}
	if labels := pctx.Issue.LabelNames(); len(labels) > 0 {
		fmt.Fprintf(&b, "- Labels: %s\n", strings.Join(labels, ", "))
	}
	if body := StripANSI(strings.TrimSpace(pctx.Issue.Body)); body != "" {
		b.WriteString("\n### Issue Body & YAML Contract\n\n")
		b.WriteString(body)
		b.WriteString("\n")
	}

	if pctx.LinkedPR != nil {
		pr := *pctx.LinkedPR
		fmt.Fprintf(&b, "\n## Linked Pull Request (#%d)\n\n", pr.Number)
		if title := strings.TrimSpace(pr.Title); title != "" {
			fmt.Fprintf(&b, "- Title: %s\n", StripANSI(title))
		}
		if u := strings.TrimSpace(pr.URL); u != "" {
			fmt.Fprintf(&b, "- URL: %s\n", u)
		}
		if base := strings.TrimSpace(pr.BaseRefName); base != "" {
			fmt.Fprintf(&b, "- Base Branch: `%s`\n", base)
		}
		if head := strings.TrimSpace(pr.HeadRefName); head != "" {
			fmt.Fprintf(&b, "- Head Branch (`headRefName`): `%s`\n", head)
		}
		if oid := strings.TrimSpace(pr.HeadRefOID); oid != "" {
			fmt.Fprintf(&b, "- Head Commit (`headRefOid`): `%s`\n", oid)
		}
		fmt.Fprintf(&b, "- Draft: %t\n", pr.IsDraft)
		if m := strings.TrimSpace(pr.Mergeable); m != "" {
			fmt.Fprintf(&b, "- Mergeable: %s\n", m)
		}
		if ms := strings.TrimSpace(pr.MergeStateStatus); ms != "" {
			fmt.Fprintf(&b, "- Merge State: %s\n", ms)
		}
		if rd := strings.TrimSpace(pr.ReviewDecision); rd != "" {
			fmt.Fprintf(&b, "- Review Decision: %s\n", rd)
		}
		fmt.Fprintf(&b, "- CI Summary: %s\n", StripANSI(github.FormatCIChecksSummary(pr.StatusCheckRollup)))

		if reqChanges := LatestRequestChangesReviews(pr); len(reqChanges) > 0 {
			b.WriteString("\n### Latest REQUEST_CHANGES Review Comments\n\n")
			for i, entry := range reqChanges {
				if entry.CommitOID != "" {
					fmt.Fprintf(&b, "#### Review %d (commit `%s`)\n\n", i+1, entry.CommitOID)
				} else {
					fmt.Fprintf(&b, "#### Review %d\n\n", i+1)
				}
				body := StripANSI(strings.TrimSpace(entry.Body))
				if body == "" {
					body = "(no comment body)"
				}
				b.WriteString(body)
				b.WriteString("\n\n")
			}
		}
	}

	b.WriteString("\n## Execution Directives\n\n")
	fmt.Fprintf(&b, "Execute the `andon-%s` skill strictly for Issue #%d.\n", role, pctx.Issue.Number)
	b.WriteString("Use live GitHub Issue/PR state and perform all deliverables and state transitions through `andon` CLI commands.\n")
	return b.String(), nil
}
