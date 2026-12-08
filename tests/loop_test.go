package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/loop"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestLoopHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_LOOP_HELPER") != "1" {
		return
	}
	outPath := os.Getenv("LOOP_HELPER_OUT")
	if outPath != "" {
		payload := fmt.Sprintf("ANDON_ROLE=%s\nANDON_WORKER_ID=%s\nANDON_ISSUE=%s\n",
			os.Getenv("ANDON_ROLE"), os.Getenv("ANDON_WORKER_ID"), os.Getenv("ANDON_ISSUE"))
		_ = os.WriteFile(outPath, []byte(payload), 0o644)
	}
	os.Exit(0)
}

func TestConfig_LoopsReworkLimitAndClaimTimeout(t *testing.T) {
	tmp := t.TempDir()
	writeCfg := func(name, content string) (*shared.Config, error) {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return shared.LoadConfigFromFile(tmp, p)
	}

	validYAML := `branches:
  dev: dev
  prod: main
reworkLimit: 4
claimTimeout: 45m
loops:
  default:
    agent: agy
    model: gemini-pro
    effort: medium
    timeout: 12m
    interval: 20s
  implement:
    agent: codex
    model: gpt-5
    effort: high
    timeout: 25m
  verify:
    agent: claude
    interval: 15s
`
	cfg, err := writeCfg("valid.yaml", validYAML)
	if err != nil {
		t.Fatalf("LoadConfigFromFile valid loops config failed: %v", err)
	}
	if cfg.EffectiveReworkLimit() != 4 {
		t.Fatalf("EffectiveReworkLimit = %d, want 4", cfg.EffectiveReworkLimit())
	}
	if cfg.EffectiveClaimTimeout() != 45*time.Minute {
		t.Fatalf("EffectiveClaimTimeout = %v, want 45m", cfg.EffectiveClaimTimeout())
	}
	designRole := cfg.EffectiveLoopRole("design")
	if designRole.Agent != "agy" || designRole.Model != "gemini-pro" || designRole.Effort != "medium" || designRole.Timeout != "12m" || designRole.Interval != "20s" {
		t.Fatalf("unexpected design role config: %+v", designRole)
	}
	implRole := cfg.EffectiveLoopRole("implement")
	if implRole.Agent != "codex" || implRole.Model != "gpt-5" || implRole.Effort != "high" || implRole.Timeout != "25m" || implRole.Interval != "20s" {
		t.Fatalf("unexpected implement role config: %+v", implRole)
	}
	verRole := cfg.EffectiveLoopRole("verify")
	if verRole.Agent != "claude" || verRole.Model != "gemini-pro" || verRole.Interval != "15s" {
		t.Fatalf("unexpected verify role config: %+v", verRole)
	}

	// Legacy auto fallback compatibility (until #136)
	legacyCfg, err := writeCfg("legacy.yaml", `branches:
  dev: dev
  prod: main
auto:
  maxRounds: 5
  interval: 45s
  default:
    agent: claude
    model: sonnet
`)
	if err != nil {
		t.Fatalf("legacy auto config failed: %v", err)
	}
	if legacyCfg.EffectiveReworkLimit() != 5 || legacyCfg.EffectiveClaimTimeout() != shared.DefaultClaimTimeout {
		t.Fatalf("unexpected legacy defaults: rework=%d claimTimeout=%v", legacyCfg.EffectiveReworkLimit(), legacyCfg.EffectiveClaimTimeout())
	}
	if r := legacyCfg.EffectiveLoopRole("implement"); r.Agent != "claude" || r.Model != "sonnet" || r.Interval != "45s" {
		t.Fatalf("expected EffectiveLoopRole to inherit legacy auto fields, got %+v", r)
	}

	// Invalid configs rejected
	invalidCases := []struct {
		name string
		yaml string
		want string
	}{
		{"negative_reworkLimit", "branches: {dev: dev, prod: main}\nreworkLimit: -1\n", "reworkLimit"},
		{"bad_claimTimeout", "branches: {dev: dev, prod: main}\nclaimTimeout: 0s\n", "claimTimeout"},
		{"short_loop_timeout", "branches: {dev: dev, prod: main}\nloops:\n  default:\n    timeout: 10s\n", "loops.default.timeout"},
		{"short_loop_interval", "branches: {dev: dev, prod: main}\nloops:\n  verify:\n    interval: 1s\n", "loops.verify.interval"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := writeCfg(tc.name+".yaml", tc.yaml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got: %v", tc.want, err)
			}
		})
	}
}

func TestLoop_WorkerIDRuntimeSpecAndEnv(t *testing.T) {
	w1 := loop.GenerateWorkerID("implement")
	w2 := loop.GenerateWorkerID("implement")
	if w1 == w2 || !strings.HasPrefix(w1, "implement-") || strings.ContainsAny(w1, " \t\r\n") {
		t.Fatalf("expected distinct valid worker IDs, got w1=%q w2=%q", w1, w2)
	}

	agy, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: "agy", Model: "gemini-pro", Effort: "high"})
	if err != nil || agy.Name != "agy" || agy.PromptFlag != "-p" || !slices.Contains(agy.Args, "--model") || !slices.Contains(agy.Args, "--effort") {
		t.Fatalf("unexpected agy RuntimeSpec: (%+v, %v)", agy, err)
	}
	claude, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: "claude", Model: "sonnet"})
	if err != nil || claude.Name != "claude" || claude.PromptFlag != "" || !slices.Contains(claude.Args, "sonnet") {
		t.Fatalf("unexpected claude RuntimeSpec: (%+v, %v)", claude, err)
	}
	codex, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: "codex", Effort: "high"})
	if err != nil || codex.Name != "codex" || !slices.Contains(codex.Args, "model_reasoning_effort=high") {
		t.Fatalf("unexpected codex RuntimeSpec: (%+v, %v)", codex, err)
	}
	custom, err := loop.BuildRuntimeSpec(shared.LoopRoleConfig{Agent: `my-runner --flag "hello world"`})
	if err != nil || custom.Name != "my-runner" || !reflect.DeepEqual(custom.Args, []string{"--flag", "hello world"}) {
		t.Fatalf("unexpected custom RuntimeSpec: (%+v, %v)", custom, err)
	}

	env := loop.BuildRoleEnv([]string{"PATH=/bin", "ANDON_ROLE=stale", "OTHER=1"}, "verify", "w-123", 77)
	foundRole, foundWorker, foundIssue, roleCount := "", "", "", 0
	for _, kv := range env {
		switch {
		case strings.HasPrefix(kv, "ANDON_ROLE="):
			foundRole = strings.TrimPrefix(kv, "ANDON_ROLE=")
			roleCount++
		case strings.HasPrefix(kv, "ANDON_WORKER_ID="):
			foundWorker = strings.TrimPrefix(kv, "ANDON_WORKER_ID=")
		case strings.HasPrefix(kv, "ANDON_ISSUE="):
			foundIssue = strings.TrimPrefix(kv, "ANDON_ISSUE=")
		}
	}
	if roleCount != 1 || foundRole != "verify" || foundWorker != "w-123" || foundIssue != "77" {
		t.Fatalf("unexpected BuildRoleEnv output: role=%q(n=%d) worker=%q issue=%q", foundRole, roleCount, foundWorker, foundIssue)
	}
}

type mockLoopGitHub struct {
	mu       sync.Mutex
	issues   map[int]*mockIssueRec
	prs      []github.PRSummary
	onView   func(issueNum, viewCount int)
	onClaim  func(body string)
	viewCnt  int
	ghWrites int
}

type mockIssueRec struct {
	Number   int
	Title    string
	Body     string
	URL      string
	State    string
	Labels   []string
	Comments []github.ReviewRecord
}

func (m *mockLoopGitHub) executor(repoRoot string) shared.CommandExecutor {
	return func(ctx context.Context, _, stdin, name string, args ...string) (string, string, error) {
		if ctx != nil && ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		if name != "gh" || len(args) < 2 {
			return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
		}
		switch args[0] + " " + args[1] {
		case "issue list":
			m.mu.Lock()
			list := make([]map[string]any, 0, len(m.issues))
			for _, iss := range m.issues {
				if iss.State != "OPEN" {
					continue
				}
				list = append(list, m.issueToMap(iss))
			}
			m.mu.Unlock()
			raw, _ := json.Marshal(list)
			return string(raw), "", nil
		case "pr list":
			m.mu.Lock()
			var open []github.PRSummary
			for _, pr := range m.prs {
				if pr.State == "" || pr.State == "OPEN" {
					open = append(open, pr)
				}
			}
			m.mu.Unlock()
			raw, _ := json.Marshal(open)
			return string(raw), "", nil
		case "issue view":
			var num int
			_, _ = fmt.Sscanf(args[2], "%d", &num)
			m.mu.Lock()
			m.viewCnt++
			vc := m.viewCnt
			iss, ok := m.issues[num]
			hook := m.onView
			var out []byte
			if ok {
				out, _ = json.Marshal(m.issueToMap(iss))
			}
			m.mu.Unlock()
			if hook != nil {
				hook(num, vc)
			}
			if !ok {
				return "", "not found", errors.New("not found")
			}
			return string(out), "", nil
		case "issue comment":
			var num int
			_, _ = fmt.Sscanf(args[2], "%d", &num)
			m.mu.Lock()
			m.ghWrites++
			iss := m.issues[num]
			iss.Comments = append(iss.Comments, github.ReviewRecord{
				Body:      stdin,
				CreatedAt: time.Now().UTC().Format(time.RFC3339),
			})
			hook := m.onClaim
			m.mu.Unlock()
			if hook != nil {
				hook(stdin)
			}
			return "", "", nil
		case "issue edit":
			var num int
			_, _ = fmt.Sscanf(args[2], "%d", &num)
			m.mu.Lock()
			m.ghWrites++
			iss := m.issues[num]
			for i := 0; i < len(args); i++ {
				if args[i] == "--remove-label" && i+1 < len(args) {
					rem := args[i+1]
					filtered := iss.Labels[:0]
					for _, cur := range iss.Labels {
						if !strings.EqualFold(cur, rem) {
							filtered = append(filtered, cur)
						}
					}
					iss.Labels = filtered
				}
				if args[i] == "--add-label" && i+1 < len(args) {
					add := args[i+1]
					if !slices.ContainsFunc(iss.Labels, func(s string) bool { return strings.EqualFold(s, add) }) {
						iss.Labels = append(iss.Labels, add)
					}
				}
			}
			m.mu.Unlock()
			return "", "", nil
		case "label create":
			m.mu.Lock()
			m.ghWrites++
			m.mu.Unlock()
			return "", "", nil
		}
		return "", "", errors.New("unexpected gh args: " + strings.Join(args, " "))
	}
}

func (m *mockLoopGitHub) issueToMap(iss *mockIssueRec) map[string]any {
	lbls := make([]map[string]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		lbls = append(lbls, map[string]string{"name": l})
	}
	return map[string]any{
		"number":   iss.Number,
		"title":    iss.Title,
		"body":     iss.Body,
		"url":      iss.URL,
		"state":    iss.State,
		"labels":   lbls,
		"comments": append([]github.ReviewRecord(nil), iss.Comments...),
	}
}

func TestLoop_DryRunCandidateFiltering(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			10: {Number: 10, Title: "Unclaimed impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
			11: {Number: 11, Title: "Active claimed impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
				Comments: []github.ReviewRecord{{Body: github.FormatClaimMarker("implement", "w-active", "status::implement", now.Add(-5*time.Minute)), CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339)}}},
			12: {Number: 12, Title: "Stale claimed impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
				Comments: []github.ReviewRecord{{Body: github.FormatClaimMarker("implement", "w-stale", "status::implement", now.Add(-45*time.Minute)), CreatedAt: now.Add(-45 * time.Minute).Format(time.RFC3339)}}},
			13: {Number: 13, Title: "Wrong status design", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusDesign}},
			14: {Number: 14, Title: "Exempt impl", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement, "exempt:trivial"}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	runner, err := loop.NewRunner(loop.Options{
		Config:       cfg,
		Role:         github.RoleImplement,
		DryRun:       true,
		ClaimTimeout: 30 * time.Minute,
		Now:          func() time.Time { return now },
		Stdout:       &bytes.Buffer{},
		Stderr:       &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}
	res, err := runner.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce dry-run failed: %v", err)
	}
	if res.Action != "dry-run" || !reflect.DeepEqual(res.Candidates, []int{10, 12}) {
		t.Fatalf("expected eligible candidates [10, 12] (unclaimed + stale), got %+v", res)
	}
	if mock.ghWrites != 0 {
		t.Fatalf("dry-run must perform zero GitHub writes, got %d", mock.ghWrites)
	}
}

func TestLoop_ClaimInvokeVerifyReleaseAndEscalations(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence: [make test]\n```\n"

	// 1. Implement happy path: claim -> ANDON_ROLE=implement injected -> PR opened + status::verify -> release claim.
	t.Run("implement_happy_path_injects_ANDON_ROLE_and_releases_claim", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Build loop", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		var gotRoleEnv string
		runner, err := loop.NewRunner(loop.Options{
			Config: cfg,
			Role:   github.RoleImplement,
			Once:   true,
			Invoker: func(_ context.Context, req loop.RuntimeRequest) error {
				for _, kv := range req.Env {
					if strings.HasPrefix(kv, "ANDON_ROLE=") {
						gotRoleEnv = strings.TrimPrefix(kv, "ANDON_ROLE=")
					}
				}
				// Verify claim::implement is active while runtime runs.
				mock.mu.Lock()
				hasClaim := slices.Contains(mock.issues[42].Labels, github.LabelClaimImplement)
				// Simulate `andon pr create`: open PR and advance issue to status::verify.
				mock.issues[42].Labels = []string{github.LabelStatusVerify}
				mock.prs = []github.PRSummary{{
					Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "aaa111", Body: validPRBody,
				}}
				mock.mu.Unlock()
				if !hasClaim {
					return errors.New("claim::implement was not set before invoking runtime")
				}
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("implement RunOnce failed: %v", err)
		}
		if gotRoleEnv != "implement" {
			t.Fatalf("expected ANDON_ROLE=implement in runtime env, got %q", gotRoleEnv)
		}
		if res.Action != "completed" || res.IssueNumber != 42 || res.FinalStatus != github.LabelStatusVerify {
			t.Fatalf("unexpected cycle result: %+v", res)
		}
		// Verify both claim and release markers exist on timeline.
		mock.mu.Lock()
		comments := append([]github.ReviewRecord(nil), mock.issues[42].Comments...)
		mock.mu.Unlock()
		if len(comments) != 2 {
			t.Fatalf("expected claim + release comments, got %d: %+v", len(comments), comments)
		}
		if _, ok := github.ParseReleaseMarker(comments[1].Body); !ok {
			t.Fatalf("expected release marker in comment[1], got %q", comments[1].Body)
		}
	})

	// 2. Missing outcome (runtime exits 0 without advancing status::design) -> escalate to status::human & clear claim.
	t.Run("missing_outcome_escalates_to_human", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Unfinished design", Body: "raw idea", State: "OPEN", Labels: []string{github.LabelStatusDesign}},
			},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config:  cfg,
			Role:    github.RoleDesign,
			Once:    true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("design RunOnce failed: %v", err)
		}
		if res.Action != "escalated" || res.FinalStatus != github.LabelStatusHuman {
			t.Fatalf("expected escalation on missing outcome, got %+v", res)
		}
		mock.mu.Lock()
		labels := append([]string(nil), mock.issues[42].Labels...)
		mock.mu.Unlock()
		if !slices.Contains(labels, github.LabelStatusHuman) || slices.Contains(labels, github.LabelClaimDesign) {
			t.Fatalf("expected status::human with claim cleared, got labels=%v", labels)
		}
	})

	// 3. Verify REQUEST_CHANGES below reworkLimit routes back to status::implement; at reworkLimit escalates to status::human.
	t.Run("verify_rework_routing_and_online_rework_limit_escalation", func(t *testing.T) {
		cfgLimit := *cfg
		cfgLimit.ReworkLimit = 2

		// Below limit (1/2): routes back to status::implement.
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Verify PR", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusVerify}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "aaa111", Body: validPRBody,
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config: &cfgLimit,
			Role:   github.RoleVerify,
			Once:   true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.prs[0].Reviews = append(mock.prs[0].Reviews, github.ReviewRecord{
					State: "CHANGES_REQUESTED", Body: "## Verdict: REQUEST_CHANGES", SubmittedAt: "2026-12-08T10:00:00Z", Commit: &github.ReviewCommit{OID: "aaa111"},
				})
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("verify rework RunOnce failed: %v", err)
		}
		if res.Action != "reworked" || res.FinalStatus != github.LabelStatusImplement {
			t.Fatalf("expected verify rework routing to status::implement (1/2), got %+v", res)
		}
		mock.mu.Lock()
		if !slices.Contains(mock.issues[42].Labels, github.LabelStatusImplement) || slices.Contains(mock.issues[42].Labels, github.LabelClaimVerify) {
			mock.mu.Unlock()
			t.Fatalf("expected status::implement without claim::verify, got %v", mock.issues[42].Labels)
		}

		// Now at reworkLimit (2/2): must escalate to status::human via online CountReworkRoundsSinceRecovery.
		mock.issues[42].Labels = []string{github.LabelStatusVerify}
		mock.prs[0].Reviews = append(mock.prs[0].Reviews, github.ReviewRecord{
			State: "CHANGES_REQUESTED", Body: "## Verdict: REQUEST_CHANGES", SubmittedAt: "2026-12-08T10:10:00Z", Commit: &github.ReviewCommit{OID: "bbb222"},
		})
		mock.mu.Unlock()

		res2, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("verify rework-limit RunOnce failed: %v", err)
		}
		if res2.Action != "escalated" || res2.FinalStatus != github.LabelStatusHuman || !strings.Contains(res2.Reason, "rework limit") {
			t.Fatalf("expected escalation on rework limit (2/2), got %+v", res2)
		}
	})
}

func TestLoop_ConcurrentSameRoleRacePreventsDoubleRun(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence: [make test]\n```\n"

	var (
		viewBarrier  sync.WaitGroup
		claimBarrier sync.WaitGroup
		runtimeRuns  atomic.Int32
	)
	viewBarrier.Add(2)
	claimBarrier.Add(2)

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "Contested task", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
		},
		onView: func(_ int, vc int) {
			if vc <= 2 {
				viewBarrier.Done()
				viewBarrier.Wait()
			}
		},
		onClaim: func(body string) {
			if _, ok := github.ParseClaimMarker(body); ok {
				claimBarrier.Done()
				claimBarrier.Wait()
			}
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	makeRunner := func(workerID string) *loop.Runner {
		r, err := loop.NewRunner(loop.Options{
			Config:   cfg,
			Role:     github.RoleImplement,
			WorkerID: workerID,
			Once:     true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				runtimeRuns.Add(1)
				mock.mu.Lock()
				mock.issues[42].Labels = []string{github.LabelStatusVerify}
				mock.prs = []github.PRSummary{{
					Number: 200, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "ccc333", Body: validPRBody,
				}}
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	r1 := makeRunner("impl-race-1")
	r2 := makeRunner("impl-race-2")

	var (
		res1, res2 loop.CycleResult
		err1, err2 error
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		res1, err1 = r1.RunOnce(context.Background())
	}()
	go func() {
		defer wg.Done()
		res2, err2 = r2.RunOnce(context.Background())
	}()
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("concurrent RunOnce failed: err1=%v err2=%v", err1, err2)
	}
	if runs := runtimeRuns.Load(); runs != 1 {
		t.Fatalf("expected runtime to execute exactly ONCE across two racing same-role Loops, got %d (res1=%+v res2=%+v)", runs, res1, res2)
	}
	actions := []string{res1.Action, res2.Action}
	slices.Sort(actions)
	if !reflect.DeepEqual(actions, []string{"completed", "idle"}) {
		t.Fatalf("expected one completed winner and one idle loser, got %v (res1=%+v res2=%+v)", actions, res1, res2)
	}
}

func TestLoop_RealSubprocessInjectsAndonRoleEnv(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence: [make test]\n```\n"

	exePath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "helper-env.txt")
	t.Setenv("GO_WANT_LOOP_HELPER", "1")
	t.Setenv("LOOP_HELPER_OUT", outFile)

	// Simulate an issue that already has a valid PR so after the helper subprocess exits 0
	// we can verify ANDON_ROLE was injected into the real OS child process environment.
	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "Env injection check", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
		},
		prs: []github.PRSummary{{
			Number: 101, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "ddd444", Body: validPRBody,
		}},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	runner, err := loop.NewRunner(loop.Options{
		Config:        cfg,
		Role:          github.RoleImplement,
		WorkerID:      "impl-env-test",
		ExplicitAgent: fmt.Sprintf("%q -test.run=^TestLoopHelperProcess$", exePath),
		Once:          true,
		Timeout:       30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Helper exits 0 without advancing status::implement, so Loop escalates missing outcome;
	// what matters here is verifying the REAL subprocess received ANDON_ROLE=implement.
	if _, err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce with real subprocess failed: %v", err)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("helper subprocess did not write env capture file: %v", err)
	}
	got := string(raw)
	for _, want := range []string{"ANDON_ROLE=implement\n", "ANDON_WORKER_ID=impl-env-test\n", "ANDON_ISSUE=42\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("real subprocess missing %q; got:\n%s", want, got)
		}
	}
}

func TestLoop_ContextCancellationReleasesClaimWithoutEscalating(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "Interruptible task", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	ctx, cancel := context.WithCancel(context.Background())
	runner, err := loop.NewRunner(loop.Options{
		Config:   cfg,
		Role:     github.RoleImplement,
		WorkerID: "impl-cancel-1",
		Once:     true,
		Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
			cancel()
			return context.Canceled
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, runErr := runner.RunOnce(ctx)
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled from RunOnce, got: %v", runErr)
	}

	mock.mu.Lock()
	labels := append([]string(nil), mock.issues[42].Labels...)
	comments := append([]github.ReviewRecord(nil), mock.issues[42].Comments...)
	mock.mu.Unlock()

	if !slices.Contains(labels, github.LabelStatusImplement) || slices.Contains(labels, github.LabelStatusHuman) {
		t.Fatalf("context cancellation must preserve status::implement and never escalate to status::human, got labels=%v", labels)
	}
	if slices.Contains(labels, github.LabelClaimImplement) {
		t.Fatalf("context cancellation must release claim::implement via WithoutCancel cleanup context, got labels=%v", labels)
	}
	if len(comments) != 2 {
		t.Fatalf("expected claim + canceled release markers, got %d comments: %+v", len(comments), comments)
	}
	rel, ok := github.ParseReleaseMarker(comments[1].Body)
	if !ok || rel.WorkerID != "impl-cancel-1" || rel.Reason != "canceled" {
		t.Fatalf("expected canceled release marker for impl-cancel-1, got (%+v, %v) from %q", rel, ok, comments[1].Body)
	}
}

func TestLoop_LateWakingExpiredWorkerDoesNotClobberNewerWinner(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	for _, tc := range []struct {
		name       string
		runtimeErr error
	}{
		{"late_worker_runtime_error", errors.New("stale worker crashed")},
		{"late_worker_noop_exit", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := &mockLoopGitHub{
				issues: map[int]*mockIssueRec{
					42: {Number: 42, Title: "Takeover task", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
				},
			}
			restore := shared.SetCommandExecutor(mock.executor(repoRoot))
			defer restore()

			var clockMu sync.Mutex
			nowVal := time.Now().UTC()
			nowFn := func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return nowVal
			}

			runnerA, err := loop.NewRunner(loop.Options{
				Config:       cfg,
				Role:         github.RoleImplement,
				WorkerID:     "worker-A",
				ClaimTimeout: 30 * time.Minute,
				Once:         true,
				Now:          nowFn,
				Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
					// Simulate worker-A's claim aging past claimTimeout and worker-B reclaiming Issue #42.
					expiredTS := time.Now().UTC().Add(-2 * time.Hour)
					mock.mu.Lock()
					mock.issues[42].Comments[0] = github.ReviewRecord{
						Body:      github.FormatClaimMarker(github.RoleImplement, "worker-A", github.LabelStatusImplement, expiredTS),
						CreatedAt: expiredTS.Format(time.RFC3339),
					}
					mock.mu.Unlock()

					if err := github.ClaimIssue(context.Background(), cfg, 42, github.RoleImplement, "worker-B", github.LabelStatusImplement, 30*time.Minute); err != nil {
						return fmt.Errorf("worker-B stale reclaim unexpectedly failed: %w", err)
					}
					return tc.runtimeErr
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			res, err := runnerA.RunOnce(context.Background())
			if err != nil {
				t.Fatalf("late-waking worker-A RunOnce returned unexpected error: %v", err)
			}
			if res.Action != "idle" || !strings.Contains(res.Reason, "worker-B") {
				t.Fatalf("expected worker-A to yield cleanly to worker-B, got %+v", res)
			}

			mock.mu.Lock()
			labels := append([]string(nil), mock.issues[42].Labels...)
			comments := append([]github.ReviewRecord(nil), mock.issues[42].Comments...)
			mock.mu.Unlock()

			if !slices.Contains(labels, github.LabelStatusImplement) || slices.Contains(labels, github.LabelStatusHuman) {
				t.Fatalf("late worker-A must NOT escalate worker-B's active task, got labels=%v", labels)
			}
			if !slices.Contains(labels, github.LabelClaimImplement) {
				t.Fatalf("late worker-A must NOT strip worker-B's claim::implement, got labels=%v", labels)
			}
			winner, ok := github.ArbitrateClaimWinner(comments, github.RoleImplement, time.Now().UTC(), 30*time.Minute)
			if !ok || winner.WorkerID != "worker-B" {
				t.Fatalf("expected worker-B to remain sole active claim winner, got (%+v, %v)", winner, ok)
			}
		})
	}
}

func TestLoop_ImplementReworkAdvancesExistingPRToVerify(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence: [make test]\n```\n"

	// 1. Existing open PR receives a new rework commit (HeadRefOID aaa111 -> bbb222) -> advances to status::verify.
	t.Run("rework_commit_advances_to_verify", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Rework task", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "aaa111", Body: validPRBody,
				Reviews: []github.ReviewRecord{{
					State: "CHANGES_REQUESTED", Body: "## Verdict: REQUEST_CHANGES", SubmittedAt: "2026-12-08T10:00:00Z", Commit: &github.ReviewCommit{OID: "aaa111"},
				}},
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config: cfg,
			Role:   github.RoleImplement,
			Once:   true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				// Simulate git push updating existing PR HEAD without mutating Issue labels directly.
				mock.mu.Lock()
				mock.prs[0].HeadRefOID = "bbb222"
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("implement rework RunOnce failed: %v", err)
		}
		if res.Action != "completed" || res.FinalStatus != github.LabelStatusVerify || res.LinkedPRNumber != 100 {
			t.Fatalf("expected rework push to advance Issue to status::verify, got %+v", res)
		}
		mock.mu.Lock()
		labels := append([]string(nil), mock.issues[42].Labels...)
		mock.mu.Unlock()
		if !slices.Contains(labels, github.LabelStatusVerify) || slices.Contains(labels, github.LabelClaimImplement) {
			t.Fatalf("expected status::verify without claim::implement, got %v", labels)
		}
	})

	// 2. Existing Draft PR promoted to Ready for Review -> advances to status::verify.
	t.Run("draft_pr_promoted_to_ready_advances_to_verify", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Draft ready task", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: true, BaseRefName: "dev", HeadRefOID: "aaa111", Body: validPRBody,
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config: cfg,
			Role:   github.RoleImplement,
			Once:   true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.prs[0].IsDraft = false
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("draft ready RunOnce failed: %v", err)
		}
		if res.Action != "completed" || res.FinalStatus != github.LabelStatusVerify {
			t.Fatalf("expected Draft->Ready PR to advance to status::verify, got %+v", res)
		}
	})

	// 3. No-op implement run on existing non-Draft PR (HEAD unchanged) still escalates to status::human.
	t.Run("unchanged_head_still_escalates", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Stuck rework", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "aaa111", Body: validPRBody,
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config:  cfg,
			Role:    github.RoleImplement,
			Once:    true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("no-op implement RunOnce failed: %v", err)
		}
		if res.Action != "escalated" || res.FinalStatus != github.LabelStatusHuman {
			t.Fatalf("expected unchanged HEAD on rework to escalate to status::human, got %+v", res)
		}
	})
}

func TestLoop_VerifyPendingCIWaitsAndStaleRequestChangesDoesNotLoop(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"
	validPRBody := "```yaml\nissue: \"#42\"\ndeviations: none\nevidence: [make test]\n```\n"

	// 1. Approved on current HEAD with CI still PENDING -> release claim::verify and wait at status::verify (NO escalation).
	t.Run("approved_with_pending_ci_waits_without_escalating", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Pending CI PR", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusVerify}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "bbb222", Body: validPRBody,
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "Vet & Test", Status: "IN_PROGRESS"}},
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config: cfg,
			Role:   github.RoleVerify,
			Once:   true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error {
				mock.mu.Lock()
				mock.prs[0].Reviews = append(mock.prs[0].Reviews, github.ReviewRecord{
					State: "APPROVED", Body: "## Verdict: APPROVE", SubmittedAt: "2026-12-08T10:05:00Z", Commit: &github.ReviewCommit{OID: "bbb222"},
				})
				mock.mu.Unlock()
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("verify pending CI RunOnce failed: %v", err)
		}
		if res.Action != "waiting" || res.FinalStatus != github.LabelStatusVerify {
			t.Fatalf("expected waiting at status::verify while CI pending, got %+v", res)
		}
		mock.mu.Lock()
		labels := append([]string(nil), mock.issues[42].Labels...)
		mock.mu.Unlock()
		if !slices.Contains(labels, github.LabelStatusVerify) || slices.Contains(labels, github.LabelStatusHuman) || slices.Contains(labels, github.LabelClaimVerify) {
			t.Fatalf("expected status::verify with claim::verify released (no human escalation), got labels=%v", labels)
		}
	})

	// 2. Stale REQUEST_CHANGES on older commit aaa111 while HEAD is bbb222 -> no-op Verify must NOT bounce back to status::implement.
	t.Run("stale_request_changes_on_old_commit_does_not_ping_pong", func(t *testing.T) {
		mock := &mockLoopGitHub{
			issues: map[int]*mockIssueRec{
				42: {Number: 42, Title: "Round 2 verify", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusVerify}},
			},
			prs: []github.PRSummary{{
				Number: 100, State: "OPEN", IsDraft: false, BaseRefName: "dev", HeadRefOID: "bbb222", ReviewDecision: "CHANGES_REQUESTED", Body: validPRBody,
				Reviews: []github.ReviewRecord{{
					State: "CHANGES_REQUESTED", Body: "## Verdict: REQUEST_CHANGES", SubmittedAt: "2026-12-08T10:00:00Z", Commit: &github.ReviewCommit{OID: "aaa111"},
				}},
				StatusCheckRollup: []github.StatusCheckRecord{{Name: "Vet & Test", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			}},
		}
		restore := shared.SetCommandExecutor(mock.executor(repoRoot))
		defer restore()

		runner, err := loop.NewRunner(loop.Options{
			Config:  cfg,
			Role:    github.RoleVerify,
			Once:    true,
			Invoker: func(_ context.Context, _ loop.RuntimeRequest) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("verify stale review RunOnce failed: %v", err)
		}
		if res.Action != "escalated" || res.FinalStatus != github.LabelStatusHuman {
			t.Fatalf("stale REQUEST_CHANGES on old commit must escalate missing outcome (not bounce to status::implement), got %+v", res)
		}
	})
}

func TestLoop_MissingAgentFailsFastBeforeClaiming(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)
	validBody := "```yaml\nscope: [source/loop]\ninvariants: [thin]\nnon_goals: [none]\nacceptance: [pass]\n```\n"

	mock := &mockLoopGitHub{
		issues: map[int]*mockIssueRec{
			42: {Number: 42, Title: "No agent on PATH", Body: validBody, State: "OPEN", Labels: []string{github.LabelStatusImplement}},
		},
	}
	restore := shared.SetCommandExecutor(mock.executor(repoRoot))
	defer restore()

	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANDON_AGENT", "")

	runner, err := loop.NewRunner(loop.Options{
		Config: cfg,
		Role:   github.RoleImplement,
		Once:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.RunOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no supported agent CLI found") {
		t.Fatalf("expected missing agent CLI error, got: %v", err)
	}
	if mock.ghWrites != 0 {
		t.Fatalf("missing agent CLI must fail fast before claiming (0 GitHub writes), got %d writes", mock.ghWrites)
	}
}
