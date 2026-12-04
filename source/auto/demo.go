package auto

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/shared"
)

// NewDemoBoardOptions builds an offline, zero-side-effect BoardOptions with realistic
// in-memory GitHub state and simulated streaming workers so users can exercise every
// TUI interaction (a/d/c/Enter/r/q) without touching GitHub, git worktrees, or an LLM.
func NewDemoBoardOptions(maxParallel int, autoClose bool) BoardOptions {
	if maxParallel <= 0 {
		maxParallel = DefaultParallel
	}

	var mu sync.Mutex
	nextPR := 40
	items := []BoardItem{
		{
			IssueNumber: 10,
			IssueTitle:  "Align repository layout to design/source/tests",
			IssueURL:    "https://github.com/example/demo/issues/10",
			Scope:       []string{"design", "deploy"},
			PRNumber:    31,
			PRURL:       "https://github.com/example/demo/pull/31",
			PRHeadRef:   "andon/issue-10",
			PRHeadOID:   "a1b2c3d4",
			Stage:       StageClose,
			Detail:      "APPROVE + CI green",
			CISummary:   "passed(2): vet(SUCCESS), test(SUCCESS)",
		},
		{
			IssueNumber: 11,
			IssueTitle:  "Harden Windows hook path normalization",
			IssueURL:    "https://github.com/example/demo/issues/11",
			Scope:       []string{"source/hook"},
			PRNumber:    33,
			PRURL:       "https://github.com/example/demo/pull/33",
			PRHeadRef:   "andon/issue-11",
			PRHeadOID:   "b2c3d4e5",
			Stage:       StageReview,
			Detail:      "ready for independent review",
			CISummary:   "passed(2): vet(SUCCESS), test(SUCCESS)",
		},
		{
			IssueNumber: 12,
			IssueTitle:  "Fix incremental re-review SHA boundary check",
			IssueURL:    "https://github.com/example/demo/issues/12",
			Scope:       []string{"source/task"},
			PRNumber:    34,
			PRURL:       "https://github.com/example/demo/pull/34",
			PRHeadRef:   "andon/issue-12",
			PRHeadOID:   "c3d4e5f6",
			Stage:       StageFix,
			Detail:      "REQUEST_CHANGES (round 1/3)",
			ReviewRounds: 1,
			CISummary:   "passed(2): vet(SUCCESS), test(SUCCESS)",
		},
		{
			IssueNumber: 14,
			IssueTitle:  "Add interactive TUI live board command",
			IssueURL:    "https://github.com/example/demo/issues/14",
			Scope:       []string{"source/cli"},
			Stage:       StageImplement,
			Detail:      "ready to implement",
		},
		{
			IssueNumber:  15,
			IssueTitle:   "Refine CLI help text formatting",
			IssueURL:     "https://github.com/example/demo/issues/15",
			Scope:        []string{"source/cli/auto.go"},
			Stage:        StageImplement,
			Detail:       "ready to implement",
			ConflictWith: 14,
		},
		{
			IssueNumber: 16,
			IssueTitle:  "Add read-only GitHub PR listing helper",
			IssueURL:    "https://github.com/example/demo/issues/16",
			Scope:       []string{"source/github"},
			Stage:       StageImplement,
			Detail:      "ready to implement",
		},
		{
			IssueNumber: 17,
			IssueTitle:  "Optimize worktree CoW clone error messages",
			IssueURL:    "https://github.com/example/demo/issues/17",
			Scope:       []string{"source/workspace"},
			PRNumber:    35,
			PRURL:       "https://github.com/example/demo/pull/35",
			PRHeadRef:   "andon/issue-17",
			PRHeadOID:   "d4e5f6a7",
			Stage:       StageWaitCI,
			Detail:      "pending CI check(s): test(IN_PROGRESS)",
			CISummary:   "pending(1): test(IN_PROGRESS)",
		},
		{
			IssueNumber: 18,
			IssueTitle:  "Draft spike for release checksum mirror",
			IssueURL:    "https://github.com/example/demo/issues/18",
			Scope:       []string{"deploy"},
			PRNumber:    36,
			PRURL:       "https://github.com/example/demo/pull/36",
			PRHeadRef:   "andon/issue-18",
			PRHeadOID:   "e5f6a7b8",
			Stage:       StageDraft,
			Detail:      "PR #36 is Draft",
		},
		{
			IssueNumber:  19,
			IssueTitle:   "Refactor legacy YAML parser edge cases",
			IssueURL:     "https://github.com/example/demo/issues/19",
			Scope:        []string{"source/shared"},
			PRNumber:     37,
			PRURL:        "https://github.com/example/demo/pull/37",
			PRHeadRef:    "andon/issue-19",
			PRHeadOID:    "f6a7b8c9",
			Stage:        StageBlocked,
			Detail:       "reached max review rounds (3/3)",
			ReviewRounds: 3,
		},
	}

	recomputeConflicts := func() {
		var claimed []struct {
			num   int
			scope []string
		}
		for _, it := range items {
			if it.PRNumber > 0 && it.Stage != StageBlocked && it.Stage != StageInvalid {
				claimed = append(claimed, struct {
					num   int
					scope []string
				}{it.IssueNumber, it.Scope})
			}
		}
		for i := range items {
			items[i].ConflictWith = 0
			if items[i].Stage != StageImplement {
				continue
			}
			for _, c := range claimed {
				if c.num != items[i].IssueNumber && ScopesConflict(items[i].Scope, c.scope) {
					items[i].ConflictWith = c.num
					break
				}
			}
			if items[i].ConflictWith == 0 {
				claimed = append(claimed, struct {
					num   int
					scope []string
				}{items[i].IssueNumber, items[i].Scope})
			}
		}
	}

	scanFn := func(_ context.Context, cfg *shared.Config, _ int) (*Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		recomputeConflicts()
		cp := make([]BoardItem, len(items))
		copy(cp, items)
		return &Snapshot{
			RefreshedAt:  time.Now(),
			RepoRoot:     cfg.RepoRoot,
			TargetBranch: cfg.PR.TargetBranch,
			Items:        cp,
		}, nil
	}

	execFn := func(ctx context.Context, _ *shared.Config, _ AgentSpec, item BoardItem, _ bool, logs *LogBuffer) error {
		steps := []string{
			fmt.Sprintf("[demo] Dispatching coordinator (andon-manage) for Issue #%d (%s)", item.IssueNumber, item.IssueTitle),
			fmt.Sprintf("[demo] Coordinator handling stage %q (scope: %v)...", item.Stage, item.Scope),
			fmt.Sprintf("[demo] Sub-agent verification passed for Issue #%d.", item.IssueNumber),
			fmt.Sprintf("[demo] Coordinator finished %s for Issue #%d.", item.Stage, item.IssueNumber),
		}
		for _, line := range steps {
			logs.Append(line)
			select {
			case <-ctx.Done():
				logs.Append("[demo] Cancelled.")
				return ctx.Err()
			case <-time.After(900 * time.Millisecond):
			}
		}

		mu.Lock()
		defer mu.Unlock()
		for i := range items {
			if items[i].IssueNumber != item.IssueNumber {
				continue
			}
			switch item.Stage {
			case StageImplement:
				prNum := nextPR
				nextPR++
				items[i].PRNumber = prNum
				items[i].PRURL = fmt.Sprintf("https://github.com/example/demo/pull/%d", prNum)
				items[i].PRHeadRef = fmt.Sprintf("andon/issue-%d", item.IssueNumber)
				items[i].PRHeadOID = fmt.Sprintf("dead%04d", prNum)
				items[i].Stage = StageReview
				items[i].Detail = "ready for independent review"
				items[i].CISummary = "passed(2): vet(SUCCESS), test(SUCCESS)"
			case StageFix:
				items[i].Stage = StageReview
				items[i].Detail = fmt.Sprintf("ready for incremental re-review (round %d)", items[i].ReviewRounds+1)
			case StageReview:
				items[i].Stage = StageClose
				items[i].Detail = "APPROVE + CI green"
			case StageClose:
				items = append(items[:i], items[i+1:]...)
			}
			break
		}
		return nil
	}

	return BoardOptions{
		Config: &shared.Config{
			RepoRoot: "demo-repo",
			Branches: shared.BranchesConfig{Dev: "dev", Prod: "main"},
			PR:       shared.PRConfig{TargetBranch: "dev"},
		},
		Agent:       AgentSpec{Name: "demo-coordinator", Args: []string{"--simulated"}},
		MaxParallel: maxParallel,
		Interval:    10 * time.Second,
		AutoClose:   autoClose,
		MaxRounds:   DefaultMaxRounds,
		StartAuto:   false,
		ScanFn:      scanFn,
		ExecFn:      execFn,
		CheckBranchFn: func(_ context.Context, _, devBranch string) BranchCheck {
			return BranchCheck{CurrentBranch: devBranch, DevBranch: devBranch, OnDev: true}
		},
		PlanClearFn: func(_ context.Context, _ *shared.Config, _ map[string]bool) ClearPlan {
			return ClearPlan{}
		},
		ExecClearFn: func(_ context.Context, _ string, _ ClearPlan) ClearResult {
			return ClearResult{}
		},
	}
}
