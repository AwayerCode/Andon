package loop

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// RuntimeSpec describes the external Agent CLI command invoked by a Loop or Team member.
type RuntimeSpec struct {
	Name       string   `json:"name"`
	Args       []string `json:"args,omitempty"`
	PromptFlag string   `json:"promptFlag,omitempty"` // optional flag taking prompt text (e.g. "-p" for agy); empty feeds stdin
}

// Display returns a concise human-readable command representation.
func (s RuntimeSpec) Display() string {
	if s.Name == "" {
		return "(none)"
	}
	parts := append([]string{s.Name}, s.Args...)
	if s.PromptFlag != "" {
		parts = append(parts, s.PromptFlag, "<prompt>")
	}
	return strings.Join(parts, " ")
}

// RuntimeRequest carries the invocation parameters passed to a RuntimeInvoker.
type RuntimeRequest struct {
	Role       string              `json:"role"`
	WorkerID   string              `json:"workerId"`
	TargetTask string              `json:"targetTask"`
	Prompt     string              `json:"prompt"`
	WorkDir    string              `json:"workDir"`
	Issue      github.IssueSummary `json:"issue"`
	LinkedPR   *github.PRSummary   `json:"linkedPr,omitempty"`
	Spec       RuntimeSpec         `json:"spec"`
	Env        []string            `json:"-"`
	Timeout    time.Duration       `json:"timeout"`
	LogSink    func(line string)   `json:"-"`
}

// RuntimeInvoker executes an external Agent Runtime for a single claimed Issue.
type RuntimeInvoker func(ctx context.Context, req RuntimeRequest) error

// Options configures a single-role Loop runner.
type Options struct {
	RepoRoot        string
	Config          *shared.Config
	Role            string
	WorkerID        string
	ExplicitAgent   string
	RoleOverride    *shared.LoopRoleConfig
	Once            bool
	DryRun          bool
	JSONOut         bool
	Interval        time.Duration
	Timeout         time.Duration
	ReworkLimit     int
	Stdout          io.Writer
	Stderr          io.Writer
	LogSink         func(line string)
	OnPrepared      func(workDir, runtime string)
	Invoker         RuntimeInvoker
	PrepareWorktree WorktreePreparer
	Now             func() time.Time
}

// RunResult reports the pure-data outcome of executing a single claimed Issue.
type RunResult struct {
	Role           string `json:"role"`
	WorkerID       string `json:"workerId"`
	TargetTask     string `json:"targetTask"`
	IssueNumber    int    `json:"issueNumber"`
	LinkedPRNumber int    `json:"linkedPrNumber,omitempty"`
	WorkDir        string `json:"workDir,omitempty"`
	Runtime        string `json:"runtime,omitempty"`
	Action         string `json:"action"` // completed | reworked | waiting | blocked | canceled
	FinalTask      string `json:"finalTask,omitempty"`
	FinalStatus    string `json:"finalStatus,omitempty"`
	ReworkRounds   int    `json:"reworkRounds,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// CycleResult reports the pure-data outcome of one single-role Loop poll/execute cycle.
type CycleResult struct {
	Role           string `json:"role"`
	WorkerID       string `json:"workerId"`
	TargetTask     string `json:"targetTask"`
	DryRun         bool   `json:"dryRun,omitempty"`
	Action         string `json:"action"` // idle | dry-run | completed | reworked | waiting | blocked | canceled
	IssueNumber    int    `json:"issueNumber,omitempty"`
	LinkedPRNumber int    `json:"linkedPrNumber,omitempty"`
	WorkDir        string `json:"workDir,omitempty"`
	Candidates     []int  `json:"candidates,omitempty"`
	Runtime        string `json:"runtime,omitempty"`
	FinalTask      string `json:"finalTask,omitempty"`
	FinalStatus    string `json:"finalStatus,omitempty"`
	ReworkRounds   int    `json:"reworkRounds,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// Runner executes a single-role Loop against orthogonal GitHub task::* x status::* rules.
type Runner struct {
	opts       Options
	repoRoot   string
	targetTask string
}

// GenerateWorkerID returns a unique, marker-safe worker ID (<role>-<host>-<pid>-<rand>).
func GenerateWorkerID(role string) string {
	normRole := strings.ToLower(strings.TrimSpace(role))
	if normRole == "" {
		normRole = "worker"
	}
	rawHost, _ := os.Hostname()
	var hb strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(rawHost)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			hb.WriteRune(r)
		}
		if hb.Len() >= 24 {
			break
		}
	}
	host := strings.Trim(hb.String(), "-_")
	if host == "" {
		host = "local"
	}
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%s-%d-%s", normRole, host, os.Getpid(), hex.EncodeToString(buf[:]))
}

// BuildRuntimeSpec turns a semantic LoopRoleConfig into a concrete external Agent CLI invocation.
func BuildRuntimeSpec(roleCfg shared.LoopRoleConfig) (RuntimeSpec, error) {
	parts := splitCommandLine(strings.TrimSpace(roleCfg.Agent))
	if len(parts) == 0 {
		return RuntimeSpec{}, fmt.Errorf("agent command cannot be empty")
	}
	if len(parts) > 1 {
		return RuntimeSpec{Name: parts[0], Args: parts[1:]}, nil
	}

	name, model, effort := parts[0], strings.TrimSpace(roleCfg.Model), strings.TrimSpace(roleCfg.Effort)
	addFlag := func(args []string, flag, val string) []string {
		if val != "" {
			return append(args, flag, val)
		}
		return args
	}
	switch strings.ToLower(name) {
	case "agy":
		args := addFlag(addFlag([]string{"--dangerously-skip-permissions", "--output-format", "stream-json"}, "--model", model), "--effort", effort)
		return RuntimeSpec{Name: name, Args: args, PromptFlag: "-p"}, nil
	case "claude":
		args := addFlag(addFlag([]string{"-p", "--dangerously-skip-permissions", "--verbose", "--output-format", "stream-json"}, "--model", model), "--effort", effort)
		return RuntimeSpec{Name: name, Args: args}, nil
	case "codex":
		args := addFlag([]string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--json"}, "--model", model)
		if effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+effort)
		}
		return RuntimeSpec{Name: name, Args: append(args, "-")}, nil
	default:
		return RuntimeSpec{Name: name}, nil
	}
}

// ResolveRuntime resolves the external Agent CLI command from explicit --agent, ANDON_AGENT,
// andon.yaml loops.<role>/loops.default, or PATH auto-detection (agy -> claude -> codex).
func ResolveRuntime(cfg *shared.Config, explicit, role string, getenv func(string) string, lookPath func(string) (string, error)) (RuntimeSpec, error) {
	return ResolveRuntimeWithOverride(cfg, explicit, role, nil, getenv, lookPath)
}

// ResolveRuntimeWithOverride resolves the external Agent CLI command, merging an optional
// per-member LoopRoleConfig override over andon.yaml loops.<role>.
func ResolveRuntimeWithOverride(cfg *shared.Config, explicit, role string, override *shared.LoopRoleConfig, getenv func(string) string, lookPath func(string) (string, error)) (RuntimeSpec, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for _, raw := range []string{strings.TrimSpace(explicit), strings.TrimSpace(getenv("ANDON_AGENT"))} {
		if raw != "" {
			return BuildRuntimeSpec(shared.LoopRoleConfig{Agent: raw})
		}
	}
	var roleCfg shared.LoopRoleConfig
	if cfg != nil {
		roleCfg = cfg.EffectiveLoopRole(role)
	}
	if override != nil {
		if s := strings.TrimSpace(override.Agent); s != "" {
			roleCfg.Agent = s
		}
		if s := strings.TrimSpace(override.Model); s != "" {
			roleCfg.Model = s
		}
		if s := strings.TrimSpace(override.Effort); s != "" {
			roleCfg.Effort = s
		}
		if s := strings.TrimSpace(override.Timeout); s != "" {
			roleCfg.Timeout = s
		}
	}
	if roleCfg.Agent == "" {
		for _, cand := range []string{"agy", "claude", "codex"} {
			if _, err := lookPath(cand); err == nil {
				roleCfg.Agent = cand
				break
			}
		}
	}
	if roleCfg.Agent == "" {
		return RuntimeSpec{}, fmt.Errorf("no supported agent CLI found on PATH (checked: agy, claude, codex); configure loops.%s.agent in andon.yaml or pass --agent", role)
	}
	return BuildRuntimeSpec(roleCfg)
}

func parseDurationOrDefault(raw string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
		return d
	}
	return fallback
}

// NewRunner validates Options and constructs a stateless single-role Loop runner.
func NewRunner(opts Options) (*Runner, error) {
	if opts.Config == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	opts.Role = strings.ToLower(strings.TrimSpace(opts.Role))
	targetTask, ok := github.TaskForRole(opts.Role)
	if !ok {
		return nil, fmt.Errorf("invalid loop role %q (expected one of: %s)", opts.Role, strings.Join(shared.ManagedSkillRoles, ", "))
	}

	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		repoRoot = strings.TrimSpace(opts.Config.RepoRoot)
	}
	if repoRoot != "" && opts.Config.RepoRoot == "" {
		cfgCopy := *opts.Config
		cfgCopy.RepoRoot = repoRoot
		opts.Config = &cfgCopy
	}

	roleCfg := opts.Config.EffectiveLoopRole(opts.Role)
	if opts.RoleOverride != nil {
		if s := strings.TrimSpace(opts.RoleOverride.Timeout); s != "" {
			roleCfg.Timeout = s
		}
		if s := strings.TrimSpace(opts.RoleOverride.Interval); s != "" {
			roleCfg.Interval = s
		}
	}
	if opts.Interval <= 0 {
		opts.Interval = parseDurationOrDefault(roleCfg.Interval, shared.DefaultLoopInterval)
	}
	if opts.Timeout <= 0 {
		opts.Timeout = parseDurationOrDefault(roleCfg.Timeout, shared.DefaultLoopTimeout)
	}
	if opts.ReworkLimit <= 0 {
		opts.ReworkLimit = opts.Config.EffectiveReworkLimit()
	}
	if opts.WorkerID = strings.TrimSpace(opts.WorkerID); opts.WorkerID == "" {
		opts.WorkerID = GenerateWorkerID(opts.Role)
	}
	opts.ExplicitAgent = strings.TrimSpace(opts.ExplicitAgent)
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.PrepareWorktree == nil {
		opts.PrepareWorktree = PrepareImplementWorktree
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Runner{opts: opts, repoRoot: repoRoot, targetTask: targetTask}, nil
}

// WorkerID returns this runner instance's unique worker identifier.
func (r *Runner) WorkerID() string { return r.opts.WorkerID }

// TargetTask returns this runner's canonical task::* label.
func (r *Runner) TargetTask() string { return r.targetTask }

// Run executes the Loop once (when --once or --dry-run) or continuously on --interval until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	for {
		res, err := r.RunOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if r.opts.Once || r.opts.DryRun {
				return err
			}
			_, _ = fmt.Fprintf(r.opts.Stderr, "[andon-loop:%s] cycle error: %v\n", r.opts.Role, err)
		} else if err := r.emitResult(res); err != nil {
			return err
		}
		if r.opts.Once || r.opts.DryRun {
			return nil
		}
		timer := time.NewTimer(r.opts.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func (r *Runner) emitResult(res CycleResult) error {
	if r.opts.JSONOut || r.opts.DryRun {
		return shared.WriteJSON(r.opts.Stdout, res)
	}
	if res.IssueNumber > 0 {
		_, err := fmt.Fprintf(r.opts.Stdout, "[andon-loop:%s] worker=%s issue=#%d action=%s task=%s status=%s %s\n",
			res.Role, res.WorkerID, res.IssueNumber, res.Action, res.FinalTask, res.FinalStatus, strings.TrimSpace(res.Reason))
		return err
	}
	_, err := fmt.Fprintf(r.opts.Stdout, "[andon-loop:%s] worker=%s action=%s (candidates=%d)\n",
		res.Role, res.WorkerID, res.Action, len(res.Candidates))
	return err
}

const cleanupTransitionTimeout = 10 * time.Second

func revertInProgressToTodo(ctx context.Context, cfg *shared.Config, issueNum int, expectedTask string) error {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTransitionTimeout)
	defer cancel()

	fresh, err := github.FetchIssue(cleanCtx, cfg, issueNum)
	if err != nil {
		// Fall back to direct TransitionTask if FetchIssue fails transiently.
		_, transErr := github.TransitionTask(cleanCtx, cfg, issueNum, expectedTask, github.LabelStatusTodo)
		return transErr
	}
	parsed := fresh.TaskStatusLabels()
	if !parsed.Managed || !parsed.Valid {
		return nil
	}
	if parsed.Task != expectedTask || parsed.Status != github.LabelStatusInProgress {
		return nil
	}
	_, err = github.TransitionTaskWithCurrent(cleanCtx, cfg, issueNum, fresh.LabelNames(), expectedTask, github.LabelStatusTodo)
	return err
}

// RunOnce executes a single stateless poll -> claim (status::in-progress) -> invoke -> verify cycle.
func (r *Runner) RunOnce(ctx context.Context) (CycleResult, error) {
	o := r.opts
	res := CycleResult{Role: o.Role, WorkerID: o.WorkerID, TargetTask: r.targetTask, DryRun: o.DryRun}

	issues, prs, err := github.ListOpenIssuesAndPRs(ctx, o.Config)
	if err != nil {
		return res, err
	}
	candidates := SelectTaskCandidates(o.Config, issues, r.targetTask)
	for _, c := range candidates {
		res.Candidates = append(res.Candidates, c.Number)
	}

	if o.DryRun {
		res.Action = "dry-run"
		if spec, err := ResolveRuntimeWithOverride(o.Config, o.ExplicitAgent, o.Role, o.RoleOverride, nil, nil); err == nil {
			res.Runtime = spec.Display()
		} else {
			res.Runtime = err.Error()
		}
		return res, nil
	}
	if len(candidates) == 0 {
		res.Action = "idle"
		return res, nil
	}

	cand := candidates[0]
	linkedPR := findLinkedOpenPR(cand.Number, prs)
	runRes, runErr := r.ExecuteIssue(ctx, cand, linkedPR, false)
	res.IssueNumber = runRes.IssueNumber
	res.LinkedPRNumber = runRes.LinkedPRNumber
	res.WorkDir = runRes.WorkDir
	res.Runtime = runRes.Runtime
	res.Action = runRes.Action
	res.FinalTask = runRes.FinalTask
	res.FinalStatus = runRes.FinalStatus
	res.ReworkRounds = runRes.ReworkRounds
	res.Reason = runRes.Reason
	return res, runErr
}

// ExecuteIssue executes a single Issue for this Runner's role:
//  1. Resolves external Agent runtime (failing fast before any GitHub write when not yet claimed).
//  2. Transitions (targetTask, status::todo) -> (targetTask, status::in-progress) unless alreadyInProgress.
//  3. Prepares isolated external worktree for implement (or repoRoot for design/verify).
//  4. Builds Skill + Issue + PR/CI/review prompt via BuildTaskPrompt and ANDON_* env vars.
//  5. Runs the external Agent CLI with per-role timeout and streaming log sink.
//  6. Handles cancellation via bounded WithoutCancel revert to status::todo (never status::block),
//     or re-reads live GitHub facts and routes post-run transitions cleanly.
func (r *Runner) ExecuteIssue(ctx context.Context, issue github.IssueSummary, linkedPR *github.PRSummary, alreadyInProgress bool) (RunResult, error) {
	o := r.opts
	res := RunResult{
		Role:       o.Role,
		WorkerID:   o.WorkerID,
		TargetTask: r.targetTask,
		WorkDir:    r.repoRoot,
	}
	if linkedPR != nil {
		res.LinkedPRNumber = linkedPR.Number
	}

	// Resolve external runtime before claiming so a missing CLI fails fast with zero GitHub writes.
	spec, specErr := ResolveRuntimeWithOverride(o.Config, o.ExplicitAgent, o.Role, o.RoleOverride, nil, nil)
	if specErr != nil && o.Invoker == nil {
		if alreadyInProgress {
			_ = revertInProgressToTodo(ctx, o.Config, issue.Number, r.targetTask)
		}
		return res, specErr
	}
	if specErr == nil {
		res.Runtime = spec.Display()
	}

	if !alreadyInProgress {
		if _, err := github.TransitionTaskWithCurrent(ctx, o.Config, issue.Number, issue.LabelNames(), r.targetTask, github.LabelStatusInProgress); err != nil {
			return res, err
		}
	}
	res.IssueNumber = issue.Number

	workDir := r.repoRoot
	if o.Role == github.RoleImplement {
		wt, err := o.PrepareWorktree(ctx, r.repoRoot, o.Config, issue.Number, linkedPR)
		if err != nil {
			_ = revertInProgressToTodo(ctx, o.Config, issue.Number, r.targetTask)
			return res, fmt.Errorf("failed to prepare implement worktree for Issue #%d: %w", issue.Number, err)
		}
		workDir = wt.Path
		if o.LogSink != nil {
			for _, w := range wt.Warnings {
				o.LogSink("[worktree warn] " + StripANSI(w))
			}
		}
	}
	res.WorkDir = workDir

	reworkRound := 0
	if linkedPR != nil {
		reworkRound = github.CountReworkRoundsSinceRecovery(linkedPR.Reviews, linkedPR.Comments, issue.Comments)
	}
	promptText, err := BuildTaskPrompt(PromptContext{
		RepoRoot:    r.repoRoot,
		Role:        o.Role,
		WorkerID:    o.WorkerID,
		WorkDir:     workDir,
		Issue:       issue,
		LinkedPR:    linkedPR,
		ReworkRound: reworkRound,
		ReworkLimit: o.ReworkLimit,
	})
	if err != nil {
		_ = revertInProgressToTodo(ctx, o.Config, issue.Number, r.targetTask)
		return res, err
	}

	if o.OnPrepared != nil {
		o.OnPrepared(workDir, res.Runtime)
	}

	req := RuntimeRequest{
		Role:       o.Role,
		WorkerID:   o.WorkerID,
		TargetTask: r.targetTask,
		Prompt:     promptText,
		WorkDir:    workDir,
		Issue:      issue,
		LinkedPR:   linkedPR,
		Spec:       spec,
		Env:        BuildRoleEnv(os.Environ(), o.Role, o.WorkerID, issue.Number),
		Timeout:    o.Timeout,
		LogSink:    o.LogSink,
	}
	invoker := o.Invoker
	if invoker == nil {
		invoker = execRuntime
	}

	runCtx, cancel := context.WithTimeout(ctx, o.Timeout)
	runtimeErr := invoker(runCtx, req)
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()

	if ctx.Err() != nil {
		_ = revertInProgressToTodo(ctx, o.Config, issue.Number, r.targetTask)
		res.Action = "canceled"
		res.FinalTask = r.targetTask
		res.FinalStatus = github.LabelStatusTodo
		res.Reason = "canceled"
		return res, ctx.Err()
	}

	return r.verifyAndFinalize(ctx, res, issue, linkedPR, runtimeErr, timedOut)
}

func (r *Runner) verifyAndFinalize(ctx context.Context, res RunResult, claimed github.IssueSummary, prePR *github.PRSummary, runtimeErr error, timedOut bool) (RunResult, error) {
	o := r.opts
	blockWith := func(taskLabel, reason string) (RunResult, error) {
		if taskLabel == "" {
			taskLabel = r.targetTask
		}
		res.Action = "blocked"
		res.FinalTask = taskLabel
		res.FinalStatus = github.LabelStatusBlock
		res.Reason = reason
		if err := github.BlockIssue(ctx, o.Config, claimed.Number, taskLabel, reason); err != nil {
			_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
			return res, err
		}
		return res, nil
	}

	freshIssue, err := github.FetchIssue(ctx, o.Config, claimed.Number)
	if err != nil {
		if ctx.Err() != nil {
			_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
			res.Action, res.FinalTask, res.FinalStatus, res.Reason = "canceled", r.targetTask, github.LabelStatusTodo, "canceled"
			return res, ctx.Err()
		}
		_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
		return res, fmt.Errorf("failed to re-read Issue #%d after %s run: %w", claimed.Number, o.Role, err)
	}
	freshPRs, err := github.ListOpenPRs(ctx, o.Config)
	if err != nil {
		if ctx.Err() != nil {
			_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
			res.Action, res.FinalTask, res.FinalStatus, res.Reason = "canceled", r.targetTask, github.LabelStatusTodo, "canceled"
			return res, ctx.Err()
		}
		_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
		return res, fmt.Errorf("failed to re-read open PRs after %s run: %w", o.Role, err)
	}

	facts := github.CheckTaskFactConsistency(freshIssue, freshPRs, o.Config.Issue.RequiredKeys, o.ReworkLimit)
	parsed := freshIssue.TaskStatusLabels()
	curTask, curStatus := parsed.Task, parsed.Status
	res.FinalTask = curTask
	res.FinalStatus = curStatus
	res.ReworkRounds = facts.ReworkRounds

	if curStatus == github.LabelStatusBlock {
		res.Action = "blocked"
		res.Reason = "issue already blocked at status::block"
		return res, nil
	}
	if curTask == github.LabelTaskVerify && curStatus == github.LabelStatusDone && facts.OK {
		res.Action = "completed"
		return res, nil
	}

	blockTask := curTask
	if blockTask == "" {
		blockTask = r.targetTask
	}

	if timedOut {
		return blockWith(blockTask, fmt.Sprintf("%s loop timed out after %s", o.Role, o.Timeout))
	}
	if runtimeErr != nil {
		return blockWith(blockTask, fmt.Sprintf("%s loop runtime failed: %v", o.Role, runtimeErr))
	}
	if facts.ShouldBlock || !facts.OK {
		return blockWith(blockTask, fmt.Sprintf("%s loop online verification failed: %s", o.Role, facts.Reason))
	}

	// Handle role-specific transitions when the agent left the Issue at (targetTask, status::in-progress).
	if curTask == r.targetTask && curStatus == github.LabelStatusInProgress {
		switch o.Role {
		case github.RoleDesign:
			return blockWith(github.LabelTaskDesign, fmt.Sprintf("design loop completed without advancing %s", github.LabelTaskDesign))

		case github.RoleImplement:
			if pr := findLinkedOpenPR(claimed.Number, freshPRs); pr != nil && implementDeliverableProduced(prePR, *pr) {
				if _, err := github.TransitionTaskWithCurrent(ctx, o.Config, claimed.Number, freshIssue.LabelNames(), github.LabelTaskVerify, github.LabelStatusTodo); err != nil {
					_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
					return res, err
				}
				res.Action = "completed"
				res.FinalTask = github.LabelTaskVerify
				res.FinalStatus = github.LabelStatusTodo
				res.LinkedPRNumber = pr.Number
				res.Reason = fmt.Sprintf("PR #%d updated and advanced to %s + %s", pr.Number, github.LabelTaskVerify, github.LabelStatusTodo)
				return res, nil
			}
			return blockWith(github.LabelTaskImplement, fmt.Sprintf("implement loop completed without advancing %s", github.LabelTaskImplement))

		case github.RoleVerify:
			if pr := findLinkedOpenPR(claimed.Number, freshPRs); pr != nil {
				res.LinkedPRNumber = pr.Number
				if shouldReworkPR(*pr) {
					if _, err := github.TransitionTaskWithCurrent(ctx, o.Config, claimed.Number, freshIssue.LabelNames(), github.LabelTaskImplement, github.LabelStatusTodo); err != nil {
						_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
						return res, err
					}
					res.Action = "reworked"
					res.FinalTask = github.LabelTaskImplement
					res.FinalStatus = github.LabelStatusTodo
					res.Reason = fmt.Sprintf("PR #%d requires rework (round %d/%d)", pr.Number, facts.ReworkRounds, o.ReworkLimit)
					return res, nil
				}
				if isApprovedAwaitingCI(*pr) {
					if _, err := github.TransitionTaskWithCurrent(ctx, o.Config, claimed.Number, freshIssue.LabelNames(), github.LabelTaskVerify, github.LabelStatusTodo); err != nil {
						_ = revertInProgressToTodo(ctx, o.Config, claimed.Number, r.targetTask)
						return res, err
					}
					res.Action = "waiting"
					res.FinalTask = github.LabelTaskVerify
					res.FinalStatus = github.LabelStatusTodo
					res.Reason = fmt.Sprintf("PR #%d approved on HEAD; waiting for pending CI", pr.Number)
					return res, nil
				}
			}
			return blockWith(github.LabelTaskVerify, fmt.Sprintf("verify loop completed without advancing %s", github.LabelTaskVerify))
		}
	}

	// Agent already applied a valid transition on GitHub.
	if pr := findLinkedOpenPR(claimed.Number, freshPRs); pr != nil {
		res.LinkedPRNumber = pr.Number
	}
	switch {
	case o.Role == github.RoleVerify && curTask == github.LabelTaskImplement && curStatus == github.LabelStatusTodo:
		res.Action = "reworked"
	case o.Role == github.RoleVerify && curTask == github.LabelTaskVerify && curStatus == github.LabelStatusTodo:
		res.Action = "waiting"
	default:
		res.Action = "completed"
	}
	return res, nil
}

// SelectTaskCandidates filters open, non-exempt GitHub Issues matching (targetTask, status::todo)
// sorted ascending by Issue number.
func SelectTaskCandidates(cfg *shared.Config, issues []github.IssueSummary, targetTask string) []github.IssueSummary {
	var out []github.IssueSummary
	for _, iss := range issues {
		if strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED") {
			continue
		}
		if cfg != nil && cfg.IsIssueExempt(iss.LabelNames()) {
			continue
		}
		ts := iss.TaskStatusLabels()
		if !ts.Managed || !ts.Valid || ts.Task != targetTask || ts.Status != github.LabelStatusTodo {
			continue
		}
		out = append(out, iss)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

func findLinkedOpenPR(issueNum int, prs []github.PRSummary) *github.PRSummary {
	for i := range prs {
		pr := prs[i]
		if st := strings.ToUpper(strings.TrimSpace(pr.State)); st != "" && st != "OPEN" {
			continue
		}
		if fields, err := shared.ValidateYAMLContract(pr.Body, []string{"issue"}, "PR"); err == nil {
			if linked, ok := shared.ExtractLinkedIssueNumber(fields); ok && linked == issueNum {
				cp := pr
				return &cp
			}
		}
	}
	return nil
}

func implementDeliverableProduced(prePR *github.PRSummary, freshPR github.PRSummary) bool {
	if freshPR.IsDraft {
		return false
	}
	if prePR == nil || prePR.IsDraft || freshPR.Number != prePR.Number {
		return true
	}
	freshHead := strings.TrimSpace(freshPR.HeadRefOID)
	return freshHead != "" && freshHead != strings.TrimSpace(prePR.HeadRefOID)
}

func shouldReworkPR(pr github.PRSummary) bool {
	if strings.EqualFold(strings.TrimSpace(pr.Mergeable), "CONFLICTING") || len(github.EvaluateCIChecks(pr.StatusCheckRollup).Failed) > 0 {
		return true
	}
	headOID := strings.TrimSpace(pr.HeadRefOID)
	if timeline := github.BuildReviewTimeline(pr.Reviews, pr.Comments); len(timeline) > 0 {
		latest := timeline[len(timeline)-1]
		if latest.Verdict != "REQUEST_CHANGES" {
			return false
		}
		return headOID == "" || latest.CommitOID == "" || latest.CommitOID == headOID
	}
	return strings.EqualFold(strings.TrimSpace(pr.ReviewDecision), "CHANGES_REQUESTED")
}

func isApprovedAwaitingCI(pr github.PRSummary) bool {
	if strings.EqualFold(strings.TrimSpace(pr.Mergeable), "CONFLICTING") {
		return false
	}
	if ok, _ := github.EvaluateReviewApproval(pr.HeadRefOID, pr.ReviewDecision, pr.Reviews, pr.Comments); !ok {
		return false
	}
	ci := github.EvaluateCIChecks(pr.StatusCheckRollup)
	return len(ci.Failed) == 0 && len(ci.Pending) > 0
}

const maxErrorTailLines = 20

func execRuntime(ctx context.Context, req RuntimeRequest) error {
	args := append([]string(nil), req.Spec.Args...)
	var stdin io.Reader
	if req.Spec.PromptFlag != "" {
		args = append(args, req.Spec.PromptFlag, req.Prompt)
	} else {
		stdin = strings.NewReader(req.Prompt)
	}

	cmd := exec.CommandContext(ctx, req.Spec.Name, args...)
	cmd.Dir = req.WorkDir
	cmd.Env = req.Env
	cmd.Stdin = stdin

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("%s stdout pipe failed: %w", req.Spec.Name, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("%s stderr pipe failed: %w", req.Spec.Name, err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s start failed: %w", req.Spec.Name, err)
	}

	var (
		tailMu sync.Mutex
		tail   []string
		wg     sync.WaitGroup
	)
	recordLine := func(raw string) {
		clean := StripANSI(strings.TrimRight(raw, "\r"))
		if req.LogSink != nil {
			req.LogSink(clean)
		}
		trimmed := strings.TrimSpace(clean)
		if trimmed == "" {
			return
		}
		tailMu.Lock()
		tail = append(tail, trimmed)
		if len(tail) > maxErrorTailLines {
			tail = tail[len(tail)-maxErrorTailLines:]
		}
		tailMu.Unlock()
	}

	scanPipe := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			recordLine(sc.Text())
		}
	}

	wg.Add(2)
	go scanPipe(stdoutPipe)
	go scanPipe(stderrPipe)
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		tailMu.Lock()
		detail := strings.Join(tail, " | ")
		tailMu.Unlock()
		if detail != "" {
			return fmt.Errorf("%s failed: %w (%s)", req.Spec.Name, err, detail)
		}
		return fmt.Errorf("%s failed: %w", req.Spec.Name, err)
	}
	return nil
}

func splitCommandLine(s string) []string {
	var out []string
	var buf strings.Builder
	var inSingle, inDouble bool
	flush := func() {
		if buf.Len() > 0 {
			out = append(out, buf.String())
			buf.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case c == '\\' && !inSingle && i+1 < len(s):
			i++
			buf.WriteByte(s[i])
		case (c == ' ' || c == '\t' || c == '\n' || c == '\r') && !inSingle && !inDouble:
			flush()
		default:
			buf.WriteByte(c)
		}
	}
	flush()
	return out
}
