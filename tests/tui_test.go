package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/tui"
)

func makeIssueSummaryJSON(t *testing.T, raw map[string]any) github.IssueSummary {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal issue summary: %v", err)
	}
	var out github.IssueSummary
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal issue summary: %v", err)
	}
	return out
}

func makePRSummaryJSON(t *testing.T, raw map[string]any) github.PRSummary {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal pr summary: %v", err)
	}
	var out github.PRSummary
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal pr summary: %v", err)
	}
	return out
}

func labelMaps(names ...string) []map[string]string {
	out := make([]map[string]string, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]string{"name": n})
	}
	return out
}

func validIssueContractBody(scope string) string {
	return "```yaml\nscope: [" + scope + "]\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\n\n## 1. Goal\nShip it."
}

func validPRContractBody(issueNum string) string {
	return "```yaml\nissue: \"#" + issueNum + "\"\ndeviations: none\nevidence: [make test]\n```\n\nSummary"
}

func sendTUIKey(m tui.Model, key string) (tui.Model, tea.Cmd) {
	var msg tea.KeyMsg
	switch key {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		msg = tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		msg = tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		msg = tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		msg = tea.KeyMsg{Type: tea.KeyRight}
	case "tab":
		msg = tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		msg = tea.KeyMsg{Type: tea.KeyShiftTab}
	case "backspace":
		msg = tea.KeyMsg{Type: tea.KeyBackspace}
	case "ctrl+c":
		msg = tea.KeyMsg{Type: tea.KeyCtrlC}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	next, cmd := m.Update(msg)
	return next.(tui.Model), cmd
}

func buildFullFiveColumnSnapshot(now time.Time) *tui.Snapshot {
	return &tui.Snapshot{
		RepoName:     "Andon",
		TargetBranch: "dev",
		ReworkLimit:  3,
		ClaimTimeout: 30 * time.Minute,
		FetchedAt:    now,
		Cards: []tui.Card{
			{
				IssueNumber:  11,
				Title:        "Draft design contract for cache",
				URL:          "https://github.com/AwayerCode/Andon/issues/11",
				State:        "OPEN",
				Status:       github.LabelStatusDesign,
				ColumnStatus: github.LabelStatusDesign,
				Claim:        github.LabelClaimDesign,
				ClaimRole:    github.RoleDesign,
				ClaimWorker:  "design-w1",
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
			{
				IssueNumber:  12,
				Title:        "Second design backlog item",
				URL:          "https://github.com/AwayerCode/Andon/issues/12",
				State:        "OPEN",
				Status:       github.LabelStatusDesign,
				ColumnStatus: github.LabelStatusDesign,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
			{
				IssueNumber:  21,
				Title:        "Implement read-only TUI board",
				URL:          "https://github.com/AwayerCode/Andon/issues/21",
				State:        "OPEN",
				Status:       github.LabelStatusImplement,
				ColumnStatus: github.LabelStatusImplement,
				Claim:        github.LabelClaimImplement,
				ClaimRole:    github.RoleImplement,
				ClaimStale:   true,
				ReworkRounds: 1,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
			{
				IssueNumber:    31,
				Title:          "Verify PR gate and CI checks",
				URL:            "https://github.com/AwayerCode/Andon/issues/31",
				State:          "OPEN",
				Status:         github.LabelStatusVerify,
				ColumnStatus:   github.LabelStatusVerify,
				Claim:          github.LabelClaimVerify,
				ClaimRole:      github.RoleVerify,
				ClaimWorker:    "verify-w2",
				PRNumber:       101,
				PRTitle:        "feat(tui): read-only board",
				PRURL:          "https://github.com/AwayerCode/Andon/pull/101",
				OpenPRCount:    1,
				LinkedPRNumbers: []int{101},
				CISummary:      "passed(2): test(SUCCESS), lint(SUCCESS)",
				CIState:        "green",
				ReviewApproved: true,
				ReworkRounds:   1,
				ReworkLimit:    3,
				Scope:          []string{"source/ui/tui", "tests/tui_test.go"},
				Consistent:     true,
			},
			{
				IssueNumber:      41,
				Title:            "Escalate rework limit breach",
				URL:              "https://github.com/AwayerCode/Andon/issues/41",
				State:            "OPEN",
				Status:           github.LabelStatusHuman,
				ColumnStatus:     github.LabelStatusHuman,
				PRNumber:         109,
				PRTitle:          "fix: flaky gate",
				PRURL:            "https://github.com/AwayerCode/Andon/pull/109",
				OpenPRCount:      1,
				LinkedPRNumbers:  []int{109},
				CISummary:        "failed(1): race(FAILURE)",
				CIState:          "failed",
				CIReason:         "failed CI check(s): race(FAILURE)",
				ReviewReason:     "latest review verdict is REQUEST_CHANGES",
				ReworkRounds:     3,
				ReworkLimit:      3,
				Consistent:       false,
				EscalateToHuman:  true,
				FactReason:       "Issue #41 reached rework limit (3/3); escalate to status::human",
				EscalationReason: "Reached rework limit (3/3) due to persistent race failure",
				EscalationTime:   now.Add(-10 * time.Minute),
			},
			{
				IssueNumber:      42,
				Title:            "Second human intervention item",
				URL:              "https://github.com/AwayerCode/Andon/issues/42",
				State:            "OPEN",
				Status:           github.LabelStatusHuman,
				ColumnStatus:     github.LabelStatusHuman,
				ReworkRounds:     0,
				ReworkLimit:      3,
				Consistent:       true,
				CIState:          "none",
				EscalationReason: "Missing product requirement for billing edge case",
				EscalationTime:   now.Add(-5 * time.Minute),
			},
			{
				IssueNumber:  51,
				Title:        "Completed Data rules migration",
				URL:          "https://github.com/AwayerCode/Andon/issues/51",
				State:        "CLOSED",
				Status:       github.LabelStatusDone,
				ColumnStatus: github.LabelStatusDone,
				ReworkRounds: 0,
				ReworkLimit:  3,
				Consistent:   true,
				CIState:      "none",
			},
		},
	}
}

func TestTUI_BuildSnapshotFiveColumnsClaimsReworkAndEscalation(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cfg := &shared.Config{
		RepoRoot: "/tmp/demo-repo",
		Issue: shared.IssueConfig{
			ExemptLabels: shared.DefaultIssueExemptLabels,
			RequiredKeys: shared.DefaultIssueRequiredKeys,
		},
		PR: shared.PRConfig{
			TargetBranch: "dev",
			RequiredKeys: shared.DefaultPRRequiredKeys,
		},
		ReworkLimit:  3,
		ClaimTimeout: "30m",
	}

	freshClaimTS := now.Add(-10 * time.Minute)
	staleClaimTS := now.Add(-45 * time.Minute)
	recoveryTS := now.Add(-20 * time.Minute)
	oldEscTS := now.Add(-30 * time.Minute)
	newEscTS := now.Add(-5 * time.Minute)

	issues := []github.IssueSummary{
		// Plain unlabeled issue: must be ignored.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 1, "title": "Plain bug", "body": "no data labels", "state": "OPEN",
			"labels": labelMaps("bug"),
		}),
		// Exempt issue: must be ignored.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 2, "title": "Exempt typo", "body": "typo", "state": "OPEN",
			"labels": labelMaps("exempt:trivial", github.LabelStatusDesign),
		}),
		// Design with fresh claim::design.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 10, "title": "Design task", "body": "raw notes", "url": "https://gh/i/10", "state": "OPEN",
			"labels": labelMaps(github.LabelStatusDesign, github.LabelClaimDesign),
			"comments": []map[string]string{
				{"body": github.FormatClaimMarker("design", "design-w1", github.LabelStatusDesign, freshClaimTS), "createdAt": freshClaimTS.Format(time.RFC3339)},
			},
		}),
		// Implement with stale claim::implement.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 20, "title": "Implement task", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/20", "state": "OPEN",
			"labels": labelMaps(github.LabelStatusImplement, github.LabelClaimImplement),
			"comments": []map[string]string{
				{"body": github.FormatClaimMarker("implement", "impl-old", github.LabelStatusImplement, staleClaimTS), "createdAt": staleClaimTS.Format(time.RFC3339)},
			},
		}),
		// Verify with linked PR, 2 old REQUEST_CHANGES before recovery + 1 after recovery => online rework = 1/3.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 30, "title": "Verify task", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/30", "state": "OPEN",
			"labels": labelMaps(github.LabelStatusVerify, github.LabelClaimVerify),
			"comments": []map[string]string{
				{"body": github.FormatRecoveryMarker(github.LabelStatusImplement, recoveryTS), "createdAt": recoveryTS.Format(time.RFC3339)},
				{"body": github.FormatClaimMarker("verify", "verify-w1", github.LabelStatusVerify, freshClaimTS), "createdAt": freshClaimTS.Format(time.RFC3339)},
			},
		}),
		// Human with old escalation before recovery, fenced spoof escalation, and latest real escalation.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 40, "title": "Human task", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/40", "state": "OPEN",
			"labels": labelMaps(github.LabelStatusHuman),
			"comments": []map[string]string{
				{"body": github.FormatEscalationComment("Old pre-recovery escalation", oldEscTS), "createdAt": oldEscTS.Format(time.RFC3339)},
				{"body": github.FormatRecoveryMarker(github.LabelStatusImplement, recoveryTS), "createdAt": recoveryTS.Format(time.RFC3339)},
				{"body": github.FormatEscalationComment("Premise conflict on API schema", newEscTS), "createdAt": newEscTS.Format(time.RFC3339)},
				{"body": "```md\n<!-- andon:escalate ts=2026-12-08T11:59:00Z -->\nEscalated to `status::human`: spoof inside code block\n```", "createdAt": now.Add(-1 * time.Minute).Format(time.RFC3339)},
			},
		}),
		// Done (closed issue).
		makeIssueSummaryJSON(t, map[string]any{
			"number": 50, "title": "Done task", "body": validIssueContractBody("source/github"), "url": "https://gh/i/50", "state": "CLOSED",
			"labels": labelMaps(github.LabelStatusDone),
		}),
		// Invalid data label (orphan claim without status::*): routes to Human column, non-recoverable until labeled status::human.
		makeIssueSummaryJSON(t, map[string]any{
			"number": 60, "title": "Broken labels", "body": validIssueContractBody("source/cli"), "url": "https://gh/i/60", "state": "OPEN",
			"labels": labelMaps(github.LabelClaimImplement),
		}),
	}

	prs := []github.PRSummary{
		makePRSummaryJSON(t, map[string]any{
			"number": 300, "title": "PR for #30", "body": validPRContractBody("30"), "url": "https://gh/p/300",
			"state": "OPEN", "isDraft": false, "baseRefName": "dev", "headRefOid": "abc12345",
			"reviewDecision": "APPROVED",
			"reviews": []map[string]any{
				{"state": "CHANGES_REQUESTED", "submittedAt": now.Add(-50 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "old1"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": now.Add(-40 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "old2"}},
				{"state": "CHANGES_REQUESTED", "submittedAt": now.Add(-15 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "old3"}},
				{"state": "APPROVED", "submittedAt": now.Add(-5 * time.Minute).Format(time.RFC3339), "commit": map[string]string{"oid": "abc12345"}},
			},
			"statusCheckRollup": []map[string]any{
				{"name": "go-test", "status": "COMPLETED", "conclusion": "SUCCESS"},
			},
		}),
	}

	snap := tui.BuildSnapshot(cfg, issues, prs, 3, 30*time.Minute, now)
	if snap.RepoName != "demo-repo" || snap.TargetBranch != "dev" || snap.ReworkLimit != 3 {
		t.Fatalf("unexpected snapshot metadata: %+v", snap)
	}
	if len(snap.Cards) != 6 {
		t.Fatalf("expected 6 managed cards (plain #1 and exempt #2 filtered), got %d: %+v", len(snap.Cards), snap.Cards)
	}

	byNum := make(map[int]tui.Card, len(snap.Cards))
	for _, c := range snap.Cards {
		byNum[c.IssueNumber] = c
	}

	if c := byNum[10]; c.ColumnStatus != github.LabelStatusDesign || c.Claim != github.LabelClaimDesign || c.ClaimWorker != "design-w1" || c.ClaimStale {
		t.Fatalf("unexpected design card #10: %+v", c)
	}
	if c := byNum[20]; c.ColumnStatus != github.LabelStatusImplement || c.Claim != github.LabelClaimImplement || !c.ClaimStale {
		t.Fatalf("expected stale claim on implement card #20: %+v", c)
	}
	if c := byNum[30]; c.ColumnStatus != github.LabelStatusVerify || c.PRNumber != 300 || c.ReworkRounds != 1 || c.CIState != "green" || !c.ReviewApproved || !c.Consistent {
		t.Fatalf("unexpected verify card #30 (expected rework=1 after recovery anchor): %+v", c)
	}
	if c := byNum[40]; c.ColumnStatus != github.LabelStatusHuman || !c.CanRecover() || c.EscalationReason != "Premise conflict on API schema" {
		t.Fatalf("unexpected human card #40: %+v", c)
	}
	if c := byNum[50]; c.ColumnStatus != github.LabelStatusDone || c.CanRecover() || !c.Consistent {
		t.Fatalf("unexpected done card #50: %+v", c)
	}
	if c := byNum[60]; c.ColumnStatus != github.LabelStatusHuman || c.Consistent || c.CanRecover() {
		t.Fatalf("unexpected broken-label card #60: %+v", c)
	}
}

func TestTUI_RenderFiveColumnsClaimStaleBadgesAndPRCI(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snap := buildFullFiveColumnSnapshot(now)

	m := tui.NewModel(tui.Options{InitialSnapshot: snap})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	m = next.(tui.Model)

	plain := ansi.Strip(m.View())
	for _, want := range []string{
		"Andon Data Board · Andon (dev)",
		"Design (2)", "status::design",
		"Implement (1)", "status::implement",
		"Verify (1)", "status::verify",
		"Human (2)", "status::human",
		"Done (1)", "status::done",
		"#11", "claim::design",
		"#21", "claim::implement [STALE]",
		"#31", "PR #101", "Rework 1/3",
		"#41", "PR #109", "CI failed", "Rework 3/3",
		"#51",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("rendered board missing %q:\n%s", want, plain)
		}
	}

	// Narrow terminal must render safely without panic or negative width.
	narrowNext, _ := m.Update(tea.WindowSizeMsg{Width: 65, Height: 18})
	narrowView := ansi.Strip(narrowNext.(tui.Model).View())
	if !strings.Contains(narrowView, "Andon Data Board") {
		t.Fatalf("expected narrow board view to render header, got:\n%s", narrowView)
	}
}

func TestTUI_KeyboardNavigationFilterAndRefresh(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snap1 := buildFullFiveColumnSnapshot(now)
	snap2 := buildFullFiveColumnSnapshot(now.Add(1 * time.Minute))
	snap2.Cards = append(snap2.Cards, tui.Card{
		IssueNumber:  99,
		Title:        "Newly refreshed design card",
		Status:       github.LabelStatusDesign,
		ColumnStatus: github.LabelStatusDesign,
		ReworkLimit:  3,
		Consistent:   true,
		CIState:      "none",
	})

	var loadCount atomic.Int32
	var failNext atomic.Bool
	loader := tui.SnapshotLoaderFunc(func(_ context.Context) (*tui.Snapshot, error) {
		n := loadCount.Add(1)
		if failNext.Load() {
			return nil, errors.New("temporary GitHub 503")
		}
		if n == 1 {
			return snap2, nil
		}
		return snap1, nil
	})

	m := tui.NewModel(tui.Options{
		InitialSnapshot: snap1,
		Loader:          loader,
	})

	// Initial selection is col 0 (Design), card #11.
	if m.SelectedColumn() != 0 {
		t.Fatalf("expected initial col 0, got %d", m.SelectedColumn())
	}
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 11 {
		t.Fatalf("expected initial card #11, got %+v (ok=%v)", card, ok)
	}

	// Navigate down in Design column -> #12.
	m, _ = sendTUIKey(m, "j")
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 12 {
		t.Fatalf("expected card #12 after j, got %+v", card)
	}

	// Navigate right across Implement (1) -> Verify (2) -> Human (3) -> Done (4).
	m, _ = sendTUIKey(m, "right")
	if m.SelectedColumn() != 1 {
		t.Fatalf("expected col 1, got %d", m.SelectedColumn())
	}
	m, _ = sendTUIKey(m, "l")
	m, _ = sendTUIKey(m, "l")
	if m.SelectedColumn() != 3 {
		t.Fatalf("expected col 3 (Human), got %d", m.SelectedColumn())
	}
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 41 {
		t.Fatalf("expected human card #41, got %+v", card)
	}
	m, _ = sendTUIKey(m, "tab")
	if m.SelectedColumn() != 4 {
		t.Fatalf("expected col 4 (Done) after tab, got %d", m.SelectedColumn())
	}
	m, _ = sendTUIKey(m, "tab")
	if m.SelectedColumn() != 0 {
		t.Fatalf("expected wrap to col 0 after tab, got %d", m.SelectedColumn())
	}

	// Filter mode (`/`): filter by "stale" -> only Implement card #21 matches.
	m, _ = sendTUIKey(m, "/")
	if !m.IsFiltering() {
		t.Fatalf("expected filtering mode active after '/'")
	}
	for _, ch := range []string{"s", "t", "a", "l", "e"} {
		m, _ = sendTUIKey(m, ch)
	}
	m, _ = sendTUIKey(m, "enter")
	if m.IsFiltering() || m.FilterQuery() != "stale" {
		t.Fatalf("expected locked filter 'stale', filtering=%v query=%q", m.IsFiltering(), m.FilterQuery())
	}
	if len(m.FilteredColumnCards(0)) != 0 || len(m.FilteredColumnCards(1)) != 1 || m.FilteredColumnCards(1)[0].IssueNumber != 21 {
		t.Fatalf("unexpected filtered cards for 'stale': col0=%d col1=%+v", len(m.FilteredColumnCards(0)), m.FilteredColumnCards(1))
	}
	if !strings.Contains(ansi.Strip(m.View()), `Filter active: "stale"`) {
		t.Fatalf("expected active filter indicator in view:\n%s", ansi.Strip(m.View()))
	}

	// Esc clears active filter.
	m, _ = sendTUIKey(m, "esc")
	if m.FilterQuery() != "" || len(m.FilteredColumnCards(0)) != 2 {
		t.Fatalf("expected Esc to clear filter, query=%q col0=%d", m.FilterQuery(), len(m.FilteredColumnCards(0)))
	}

	// Manual refresh (`r`): triggers SnapshotLoader and updates snapshot.
	m, cmd := sendTUIKey(m, "r")
	if cmd == nil {
		t.Fatalf("expected refresh command from 'r'")
	}
	msg := cmd()
	next, _ := m.Update(msg)
	m = next.(tui.Model)
	if loadCount.Load() != 1 {
		t.Fatalf("expected 1 loader call, got %d", loadCount.Load())
	}
	if len(m.FilteredColumnCards(0)) != 3 {
		t.Fatalf("expected refreshed Design column to have 3 cards, got %d", len(m.FilteredColumnCards(0)))
	}

	// Transient refresh error preserves existing snapshot and renders error banner.
	failNext.Store(true)
	m, cmd = sendTUIKey(m, "r")
	if cmd == nil {
		t.Fatalf("expected refresh cmd")
	}
	next, _ = m.Update(cmd())
	m = next.(tui.Model)
	if !strings.Contains(m.LastError(), "temporary GitHub 503") {
		t.Fatalf("expected error message to record refresh failure, got %q", m.LastError())
	}
	if len(m.FilteredColumnCards(0)) != 3 {
		t.Fatalf("expected previous snapshot to remain intact after transient refresh error")
	}
	if !strings.Contains(ansi.Strip(m.View()), "temporary GitHub 503") {
		t.Fatalf("expected error banner in view:\n%s", ansi.Strip(m.View()))
	}

	// Quit (`q`) emits tea.QuitMsg.
	_, quitCmd := sendTUIKey(m, "q")
	if quitCmd == nil {
		t.Fatalf("expected quit cmd from 'q'")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg from 'q'")
	}
}

func TestTUI_DetailModalAndHumanRecoveryFlow(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snap := buildFullFiveColumnSnapshot(now)

	type recoverCall struct {
		issue  int
		target string
	}
	var calls []recoverCall
	var recoverErr error
	var refreshCount atomic.Int32

	loader := tui.SnapshotLoaderFunc(func(_ context.Context) (*tui.Snapshot, error) {
		refreshCount.Add(1)
		// Reflect completed recoveries in refreshed snapshot.
		updated := *snap
		updated.Cards = append([]tui.Card(nil), snap.Cards...)
		for i := range updated.Cards {
			for _, rc := range calls {
				if updated.Cards[i].IssueNumber == rc.issue {
					updated.Cards[i].Status = rc.target
					updated.Cards[i].ColumnStatus = rc.target
					updated.Cards[i].EscalationReason = ""
					updated.Cards[i].Consistent = true
				}
			}
		}
		return &updated, nil
	})

	recoverFn := func(_ context.Context, issueNum int, targetStatus string) error {
		if recoverErr != nil {
			return recoverErr
		}
		calls = append(calls, recoverCall{issue: issueNum, target: targetStatus})
		return nil
	}

	m := tui.NewModel(tui.Options{
		InitialSnapshot: snap,
		Loader:          loader,
		Recover:         recoverFn,
	})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m = next.(tui.Model)

	// 1. Navigate to Verify column (col 2, issue #31) and open detail modal.
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "enter")
	if !m.InDetailModal() {
		t.Fatalf("expected detail modal open for verify card #31")
	}
	detailPlain := ansi.Strip(m.View())
	for _, want := range []string{
		"Issue #31",
		"https://github.com/AwayerCode/Andon/issues/31",
		"PR #101",
		"APPROVE (HEAD verified)",
		"passed(2): test(SUCCESS), lint(SUCCESS)",
		"source/ui/tui, tests/tui_test.go",
	} {
		if !strings.Contains(detailPlain, want) {
			t.Fatalf("verify detail modal missing %q:\n%s", want, detailPlain)
		}
	}
	if strings.Contains(detailPlain, "[Recover]") {
		t.Fatalf("non-human card must NOT render [Recover] action:\n%s", detailPlain)
	}
	// Pressing R on non-human card must be a no-op.
	m, cmd := sendTUIKey(m, "R")
	if m.InRecoverModal() || cmd != nil || len(calls) != 0 {
		t.Fatalf("pressing R on non-human card must not open recovery or invoke RecoverFunc")
	}
	// Close detail modal with Esc.
	m, _ = sendTUIKey(m, "esc")
	if m.InDetailModal() {
		t.Fatalf("expected Esc to close detail modal")
	}

	// 2. Navigate to Human column (col 3, issue #41), open detail modal, verify escalation reason & [Recover].
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "enter")
	if !m.InDetailModal() {
		t.Fatalf("expected detail modal open for human card #41")
	}
	humanDetail := ansi.Strip(m.View())
	for _, want := range []string{
		"Issue #41",
		"https://github.com/AwayerCode/Andon/issues/41",
		"Latest Escalation Reason",
		"Reached rework limit (3/3) due to persistent race failure",
		"PR #109",
		"failed(1): race(FAILURE)",
		"[Recover]",
	} {
		if !strings.Contains(humanDetail, want) {
			t.Fatalf("human detail modal missing %q:\n%s", want, humanDetail)
		}
	}

	// 3. Open recovery chooser (`R`), test error handling first.
	recoverErr = errors.New("GitHub API 500")
	m, _ = sendTUIKey(m, "R")
	if !m.InRecoverModal() {
		t.Fatalf("expected recovery modal to open from human detail modal")
	}
	recoverView := ansi.Strip(m.View())
	for _, want := range []string{"Recover Issue #41 from status::human", "status::design", "status::implement"} {
		if !strings.Contains(recoverView, want) {
			t.Fatalf("recovery modal missing %q:\n%s", want, recoverView)
		}
	}

	// Confirm default choice (status::design) while recoverErr is set.
	m, cmd = sendTUIKey(m, "enter")
	if cmd == nil {
		t.Fatalf("expected async recover cmd")
	}
	next, _ = m.Update(cmd())
	m = next.(tui.Model)
	if !m.InRecoverModal() || !strings.Contains(ansi.Strip(m.View()), "GitHub API 500") {
		t.Fatalf("expected recovery failure to stay in modal and display error:\n%s", ansi.Strip(m.View()))
	}

	// 4. Clear error and confirm recovery of #41 -> status::design.
	recoverErr = nil
	m, _ = sendTUIKey(m, "1")
	if m.SelectedRecoveryTarget() != github.LabelStatusDesign {
		t.Fatalf("expected target status::design, got %q", m.SelectedRecoveryTarget())
	}
	m, cmd = sendTUIKey(m, "enter")
	if cmd == nil {
		t.Fatalf("expected recover cmd for #41 -> status::design")
	}
	next, refreshCmd := m.Update(cmd())
	m = next.(tui.Model)
	if m.InRecoverModal() || m.InDetailModal() {
		t.Fatalf("expected modals to close after successful recovery")
	}
	if len(calls) != 1 || calls[0].issue != 41 || calls[0].target != github.LabelStatusDesign {
		t.Fatalf("unexpected recover calls: %+v", calls)
	}
	if !strings.Contains(m.Notice(), "Recovered #41 -> status::design") {
		t.Fatalf("expected recovery notice, got %q", m.Notice())
	}
	if refreshCmd == nil {
		t.Fatalf("expected snapshot refresh command immediately after recovery")
	}
	next, _ = m.Update(refreshCmd())
	m = next.(tui.Model)
	if refreshCount.Load() != 1 {
		t.Fatalf("expected 1 snapshot refresh after recovery, got %d", refreshCount.Load())
	}
	// Verify #41 moved out of Human (col 3) into Design (col 0).
	if len(m.FilteredColumnCards(3)) != 1 || m.FilteredColumnCards(3)[0].IssueNumber != 42 {
		t.Fatalf("expected only #42 remaining in Human column after #41 recovery, got %+v", m.FilteredColumnCards(3))
	}

	// 5. Recover #42 directly from board using `R` -> select status::implement (`2` + `enter`).
	m, _ = sendTUIKey(m, "R")
	if !m.InRecoverModal() {
		t.Fatalf("expected direct R on human card #42 to open recovery modal")
	}
	m, _ = sendTUIKey(m, "2")
	if m.SelectedRecoveryTarget() != github.LabelStatusImplement {
		t.Fatalf("expected target status::implement, got %q", m.SelectedRecoveryTarget())
	}
	m, cmd = sendTUIKey(m, "enter")
	if cmd == nil {
		t.Fatalf("expected recover cmd for #42 -> status::implement")
	}
	next, refreshCmd = m.Update(cmd())
	m = next.(tui.Model)
	if refreshCmd == nil {
		t.Fatalf("expected refresh cmd after #42 recovery")
	}
	next, _ = m.Update(refreshCmd())
	m = next.(tui.Model)

	if len(calls) != 2 || calls[1].issue != 42 || calls[1].target != github.LabelStatusImplement {
		t.Fatalf("unexpected recover calls after #42: %+v", calls)
	}
	if len(m.FilteredColumnCards(3)) != 0 {
		t.Fatalf("expected Human column to be empty after recovering both cards, got %+v", m.FilteredColumnCards(3))
	}
}

func TestTUI_GitHubSnapshotLoaderAndRealRecoverDelegation(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	openIssuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 70, "title": "Open human issue", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/70", "state": "OPEN", "labels": labelMaps(github.LabelStatusHuman)},
	})
	closedIssuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 69, "title": "Closed done issue", "body": validIssueContractBody("source/github"), "url": "https://gh/i/69", "state": "CLOSED", "labels": labelMaps(github.LabelStatusDone)},
	})
	prsJSON := "[]"

	var (
		commentedBody string
		editArgs      []string
	)
	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 4 && args[0] == "issue" && args[1] == "list" {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--state" && args[i+1] == "closed" {
					return string(closedIssuesJSON), "", nil
				}
			}
			return string(openIssuesJSON), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return prsJSON, "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "view" && args[2] == "70" {
			return `{"labels":[{"name":"status::human"}]}`, "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "comment" && args[2] == "70" {
			commentedBody = stdin
			return "", "", nil
		}
		if name == "gh" && len(args) >= 3 && args[0] == "issue" && args[1] == "edit" && args[2] == "70" {
			editArgs = append([]string(nil), args...)
			return "", "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	cfg, err := shared.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	// Verify live GitHubSnapshotLoader merges open issues and closed status::done issues.
	m := tui.NewModel(tui.Options{Config: cfg})
	initCmd := m.Init()
	if initCmd == nil {
		t.Fatalf("expected Init() to return snapshot fetch cmd")
	}
	next, _ := m.Update(initCmd())
	m = next.(tui.Model)
	if m.LastError() != "" {
		t.Fatalf("unexpected load error: %s", m.LastError())
	}
	if len(m.FilteredColumnCards(3)) != 1 || m.FilteredColumnCards(3)[0].IssueNumber != 70 {
		t.Fatalf("expected #70 in Human column, got %+v", m.FilteredColumnCards(3))
	}
	if len(m.FilteredColumnCards(4)) != 1 || m.FilteredColumnCards(4)[0].IssueNumber != 69 {
		t.Fatalf("expected closed #69 in Done column, got %+v", m.FilteredColumnCards(4))
	}

	// Trigger default RecoverFunc (delegating to github.RecoverFromHuman) on #70 -> status::implement.
	m, _ = sendTUIKey(m, "R")
	m, _ = sendTUIKey(m, "2")
	m, recoverCmd := sendTUIKey(m, "enter")
	if recoverCmd == nil {
		t.Fatalf("expected recover command")
	}
	next, _ = m.Update(recoverCmd())
	m = next.(tui.Model)
	if m.LastError() != "" {
		t.Fatalf("real github.RecoverFromHuman delegation failed: %s", m.LastError())
	}
	if !strings.Contains(commentedBody, "<!-- andon:recovery target=status::implement") {
		t.Fatalf("expected structured recovery anchor comment, got: %q", commentedBody)
	}
	joinedEdit := strings.Join(editArgs, " ")
	if !strings.Contains(joinedEdit, "--remove-label status::human") || !strings.Contains(joinedEdit, "--add-label status::implement") {
		t.Fatalf("expected atomic label transition status::human -> status::implement, got: %q", joinedEdit)
	}
}

func TestTUI_CLIBoardAndStatusTUIFlags(t *testing.T) {
	// 1. Verify `board` command is registered in Pipeline Operations group.
	root := cli.NewRootCommand()
	boardCmd, _, err := root.Find([]string{"board"})
	if err != nil || boardCmd == nil {
		t.Fatalf("missing `andon board` command: %v", err)
	}
	if boardCmd.GroupID != "pipeline" {
		t.Fatalf("expected `board` GroupID=pipeline, got %q", boardCmd.GroupID)
	}

	// 2. Flag validations on `andon board` and `andon status --tui`.
	if _, _, err := runRootCLI([]string{"board", "--rework-limit", "0"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-board] --rework-limit must be >= 1") {
		t.Fatalf("expected rework-limit error, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"board", "--claim-timeout", "0s"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-board] --claim-timeout must be > 0") {
		t.Fatalf("expected claim-timeout error, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"board", "--refresh", "-5s"}, ""); err == nil || !strings.Contains(err.Error(), "[andon-board] --refresh must be >= 0") {
		t.Fatalf("expected refresh error, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"status", "--tui", "--json"}, ""); err == nil || !strings.Contains(err.Error(), "--tui and --json cannot be used together") {
		t.Fatalf("expected mutual exclusion error for --tui --json, got: %v", err)
	}

	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	restoreExec := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && (args[0] == "issue" || args[0] == "pr") && args[1] == "list" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restoreExec()

	// 3. Without TTY (bytes.Buffer/strings.Reader), `andon board` and `andon status --tui` return clear TTY error.
	if _, _, err := runRootCLI([]string{"board"}, ""); err == nil || !strings.Contains(err.Error(), "interactive terminal (TTY) required") {
		t.Fatalf("expected TTY error for non-interactive `andon board`, got: %v", err)
	}
	if _, _, err := runRootCLI([]string{"status", "--tui"}, ""); err == nil || !strings.Contains(err.Error(), "interactive terminal (TTY) required") {
		t.Fatalf("expected TTY error for non-interactive `andon status --tui`, got: %v", err)
	}

	// 4. With board runner hook, verify `andon board` and `andon status --tui` wire Config, Loader, Recover, and flags.
	var captured []tui.Options
	restoreRunner := cli.SetBoardRunnerForTest(func(_ context.Context, opts tui.Options) error {
		captured = append(captured, opts)
		return nil
	})
	defer restoreRunner()

	if _, _, err := runRootCLI([]string{"board", "--rework-limit", "5", "--claim-timeout", "45m", "--refresh", "15s"}, ""); err != nil {
		t.Fatalf("andon board with test runner failed: %v", err)
	}
	if _, _, err := runRootCLI([]string{"status", "--tui", "--rework-limit", "4", "--claim-timeout", "20m"}, ""); err != nil {
		t.Fatalf("andon status --tui with test runner failed: %v", err)
	}
	if len(captured) != 2 {
		t.Fatalf("expected 2 board launches, got %d", len(captured))
	}
	if captured[0].ReworkLimit != 5 || captured[0].ClaimTimeout != 45*time.Minute || captured[0].RefreshInterval != 15*time.Second || captured[0].Loader == nil || captured[0].Recover == nil {
		t.Fatalf("unexpected options for `andon board`: %+v", captured[0])
	}
	if captured[1].ReworkLimit != 4 || captured[1].ClaimTimeout != 20*time.Minute || captured[1].Loader == nil || captured[1].Recover == nil {
		t.Fatalf("unexpected options for `andon status --tui`: %+v", captured[1])
	}

	// 5. Verify non-interactive `andon status` (without --tui) does NOT invoke the TUI board runner.
	out, _, err := runRootCLI([]string{"status"}, "")
	if err != nil {
		t.Fatalf("non-interactive `andon status` failed: %v", err)
	}
	if !strings.Contains(out, "No open task issues.") {
		t.Fatalf("unexpected non-interactive status output:\n%s", out)
	}
	if len(captured) != 2 {
		t.Fatalf("non-interactive `andon status` must not launch TUI runner, launches=%d", len(captured))
	}

	// 6. Exercise tui.Run headlessly with custom input/output and AltScreen=false.
	altScreen := false
	var tuiOut bytes.Buffer
	err = tui.Run(context.Background(), tui.Options{
		InitialSnapshot: buildFullFiveColumnSnapshot(time.Now().UTC()),
		Input:           strings.NewReader("q"),
		Output:          &tuiOut,
		AltScreen:       &altScreen,
	})
	if err != nil {
		t.Fatalf("headless tui.Run failed: %v", err)
	}
	if !strings.Contains(ansi.Strip(tuiOut.String()), "Andon Data Board") {
		t.Fatalf("expected headless tui.Run output to render board, got:\n%s", ansi.Strip(tuiOut.String()))
	}
}

func TestTUI_StaleRefreshOrderAndColumnScrolling(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// Build 8 cards in Design column to verify scrolling in a short viewport.
	var manyCards []tui.Card
	for i := 1; i <= 8; i++ {
		manyCards = append(manyCards, tui.Card{
			IssueNumber:  i,
			Title:        "Design card item",
			Status:       github.LabelStatusDesign,
			ColumnStatus: github.LabelStatusDesign,
			ReworkLimit:  3,
			Consistent:   true,
			CIState:      "none",
		})
	}
	snapOld := &tui.Snapshot{RepoName: "Andon", TargetBranch: "dev", ReworkLimit: 3, FetchedAt: now, Cards: manyCards}
	snapNew := &tui.Snapshot{RepoName: "Andon", TargetBranch: "dev", ReworkLimit: 3, FetchedAt: now.Add(time.Minute), Cards: manyCards[:2]}

	var seq atomic.Int32
	loader := tui.SnapshotLoaderFunc(func(_ context.Context) (*tui.Snapshot, error) {
		if seq.Add(1) == 1 {
			return snapOld, nil
		}
		return snapNew, nil
	})

	m := tui.NewModel(tui.Options{InitialSnapshot: snapOld, Loader: loader})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 21}) // 2 cards visible per column
	m = next.(tui.Model)

	// Initial render shows "↓ 6 more" indicator.
	if view := ansi.Strip(m.View()); !strings.Contains(view, "↓ 6 more") {
		t.Fatalf("expected bottom scroll indicator in short viewport, got:\n%s", view)
	}
	// Move down 4 times -> selected #5, scroll offset advances and shows "↑" indicator.
	for i := 0; i < 4; i++ {
		m, _ = sendTUIKey(m, "down")
	}
	if card, ok := m.SelectedCard(); !ok || card.IssueNumber != 5 {
		t.Fatalf("expected card #5 selected after 4 downs, got %+v", card)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "↑") {
		t.Fatalf("expected top scroll indicator after scrolling down, got:\n%s", view)
	}

	// Trigger two refreshes in sequence and deliver the older response AFTER the newer one.
	m, cmd1 := sendTUIKey(m, "r")
	m, cmd2 := sendTUIKey(m, "r")
	msg1 := cmd1() // returns snapOld (stale seq 1)
	msg2 := cmd2() // returns snapNew (latest seq 2)

	next, _ = m.Update(msg2)
	m = next.(tui.Model)
	if len(m.FilteredColumnCards(0)) != 2 {
		t.Fatalf("expected latest refresh (2 cards), got %d", len(m.FilteredColumnCards(0)))
	}
	// Deliver stale msg1 out-of-order: must be ignored.
	next, _ = m.Update(msg1)
	m = next.(tui.Model)
	if len(m.FilteredColumnCards(0)) != 2 {
		t.Fatalf("stale out-of-order refresh overwrote newer snapshot: got %d cards", len(m.FilteredColumnCards(0)))
	}
}

func TestTUI_GitHubSnapshotLoaderConcurrentRaceFree(t *testing.T) {
	repoRoot, _ := setupTestRepo(t)
	t.Chdir(repoRoot)

	openIssuesJSON, _ := json.Marshal([]map[string]any{
		{"number": 81, "title": "Concurrent load issue", "body": validIssueContractBody("source/ui/tui"), "url": "https://gh/i/81", "state": "OPEN", "labels": labelMaps(github.LabelStatusDesign)},
	})

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "list" {
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--state" && args[i+1] == "closed" {
					return "[]", "", nil
				}
			}
			return string(openIssuesJSON), "", nil
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "list" {
			return "[]", "", nil
		}
		return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	})
	defer restore()

	cfg, err := shared.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	// Pass zero defaults (reworkLimit=0, claimTimeout=0) and invoke LoadSnapshot concurrently
	// from multiple goroutines to assert zero data races on captured loader parameters.
	loader := tui.NewGitHubSnapshotLoader(cfg, 0, 0)

	const workers = 16
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			snap, loadErr := loader.LoadSnapshot(context.Background())
			if loadErr != nil {
				errCh <- loadErr
				return
			}
			if snap.ReworkLimit != cfg.EffectiveReworkLimit() || snap.ClaimTimeout != cfg.EffectiveClaimTimeout() || len(snap.Cards) != 1 {
				errCh <- errors.New("unexpected concurrent snapshot result")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for loadErr := range errCh {
		t.Fatalf("concurrent LoadSnapshot failed: %v", loadErr)
	}
}

func TestTUI_ReconcileModalPreservedDuringInFlightRecovery(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	snapWithHuman := buildFullFiveColumnSnapshot(now)

	// Build a refreshed snapshot where issue #41 has already left status::human.
	snapAfterMove := buildFullFiveColumnSnapshot(now.Add(time.Minute))
	for i := range snapAfterMove.Cards {
		if snapAfterMove.Cards[i].IssueNumber == 41 {
			snapAfterMove.Cards[i].Status = github.LabelStatusDesign
			snapAfterMove.Cards[i].ColumnStatus = github.LabelStatusDesign
		}
	}

	loader := tui.SnapshotLoaderFunc(func(_ context.Context) (*tui.Snapshot, error) {
		return snapAfterMove, nil
	})
	recoverFn := func(_ context.Context, _ int, _ string) error {
		return nil
	}

	m := tui.NewModel(tui.Options{
		InitialSnapshot: snapWithHuman,
		Loader:          loader,
		Recover:         recoverFn,
	})

	// Navigate to Human column (col 3, card #41) and open detail modal, then start a refresh.
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "right")
	m, _ = sendTUIKey(m, "enter")
	m, refreshCmd := sendTUIKey(m, "r")
	if refreshCmd == nil {
		t.Fatalf("expected refresh cmd")
	}

	// Open recover modal and submit recovery so m.recovering == true while refresh is still in flight.
	m, _ = sendTUIKey(m, "R")
	m, recoverCmd := sendTUIKey(m, "enter")
	if !m.InRecoverModal() || recoverCmd == nil {
		t.Fatalf("expected recover modal active with in-flight recoverCmd")
	}

	// Deliver the earlier refresh snapshot before recoverResultMsg arrives:
	// modal must stay in modeRecover until recoverResultMsg settles recovery.
	next, _ := m.Update(refreshCmd())
	m = next.(tui.Model)
	if !m.InRecoverModal() {
		t.Fatalf("expected in-flight refresh to preserve recover modal while recovery is still running")
	}

	// Now deliver recoverResultMsg: modal closes cleanly and triggers post-recovery refresh.
	next, postRefreshCmd := m.Update(recoverCmd())
	m = next.(tui.Model)
	if m.InRecoverModal() || m.InDetailModal() || postRefreshCmd == nil {
		t.Fatalf("expected recoverResultMsg to close modal and schedule refresh")
	}
}

func TestTUI_ForbiddenImportsAndPureReadOnlyASTGuard(t *testing.T) {
	tuiDir := filepath.Join("..", "source", "ui", "tui")
	entries, err := os.ReadDir(tuiDir)
	if err != nil {
		t.Fatalf("failed reading %s: %v", tuiDir, err)
	}

	forbiddenImports := map[string]bool{
		"github.com/AwayerCode/Andon/source/loop":      true,
		"github.com/AwayerCode/Andon/source/hook":      true,
		"github.com/AwayerCode/Andon/source/pipeline":  true,
		"github.com/AwayerCode/Andon/source/task":      true,
		"github.com/AwayerCode/Andon/source/workspace": true,
		"os/exec":  true,
		"net/http": true,
	}
	forbiddenIdents := map[string]bool{
		"PipelineState": true,
		"Controller":    true,
		"StartPipeline": true,
		"PausePipeline": true,
		"StopPipeline":  true,
	}

	fset := token.NewFileSet()
	goFileCount := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		goFileCount++
		path := filepath.Join(tuiDir, entry.Name())
		fileAST, parseErr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if parseErr != nil {
			t.Fatalf("failed parsing %s: %v", path, parseErr)
		}

		for _, imp := range fileAST.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if forbiddenImports[importPath] {
				t.Fatalf("source/ui/tui/%s has forbidden import %q", entry.Name(), importPath)
			}
			if strings.Contains(importPath, "/source/pipeline") || strings.Contains(importPath, "/source/task") || strings.Contains(importPath, "/source/loop") || strings.Contains(importPath, "/source/hook") {
				t.Fatalf("source/ui/tui/%s has forbidden internal import %q", entry.Name(), importPath)
			}
		}

		ast.Inspect(fileAST, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && forbiddenIdents[id.Name] {
				t.Fatalf("source/ui/tui/%s contains forbidden identifier %q", entry.Name(), id.Name)
			}
			return true
		})
	}

	if goFileCount == 0 {
		t.Fatalf("expected at least one .go file in %s", tuiDir)
	}
}
