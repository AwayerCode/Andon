package loop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

// RuntimeSpec describes the external Agent CLI command invoked by a single-role Loop.
type RuntimeSpec struct {
	Name       string
	Args       []string
	PromptFlag string // optional flag taking prompt text (e.g. "-p" for agy); empty feeds stdin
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
	Role, WorkerID, TargetStatus, Prompt, WorkDir string
	Issue                                         github.IssueSummary
	LinkedPR                                      *github.PRSummary
	Spec                                          RuntimeSpec
	Env                                           []string
	Timeout                                       time.Duration
}

// RuntimeInvoker executes an external Agent Runtime for a single claimed Issue.
type RuntimeInvoker func(ctx context.Context, req RuntimeRequest) error

// Options configures a thin single-role Loop runner.
type Options struct {
	Config                              *shared.Config
	Role, WorkerID, ExplicitAgent       string
	Once, DryRun, JSONOut               bool
	Interval, ClaimTimeout, Timeout     time.Duration
	ReworkLimit                         int
	Stdout, Stderr                      io.Writer
	Invoker                             RuntimeInvoker
	Now                                 func() time.Time
}

// CycleResult reports the observable outcome of one stateless Loop poll/execute cycle.
type CycleResult struct {
	Role           string `json:"role"`
	WorkerID       string `json:"workerId"`
	TargetStatus   string `json:"targetStatus"`
	DryRun         bool   `json:"dryRun,omitempty"`
	Action         string `json:"action"` // idle | dry-run | completed | reworked | waiting | escalated
	IssueNumber    int    `json:"issueNumber,omitempty"`
	LinkedPRNumber int    `json:"linkedPrNumber,omitempty"`
	Candidates     []int  `json:"candidates,omitempty"`
	SkippedClaims  []int  `json:"skippedClaims,omitempty"`
	Runtime        string `json:"runtime,omitempty"`
	FinalStatus    string `json:"finalStatus,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// Runner executes a stateless single-role Loop against GitHub Data rules.
type Runner struct {
	opts         Options
	targetStatus string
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
	return append(out, "ANDON_ROLE="+overrides["ANDON_ROLE"], "ANDON_WORKER_ID="+overrides["ANDON_WORKER_ID"], "ANDON_ISSUE="+overrides["ANDON_ISSUE"])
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
	targetStatus, ok := github.StatusForRole(opts.Role)
	if !ok {
		return nil, fmt.Errorf("invalid loop role %q (expected one of: %s)", opts.Role, strings.Join(github.ClaimRoles, ", "))
	}

	roleCfg := opts.Config.EffectiveLoopRole(opts.Role)
	if opts.Interval <= 0 {
		opts.Interval = parseDurationOrDefault(roleCfg.Interval, shared.DefaultLoopInterval)
	}
	if opts.ClaimTimeout <= 0 {
		opts.ClaimTimeout = opts.Config.EffectiveClaimTimeout()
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
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Runner{opts: opts, targetStatus: targetStatus}, nil
}

// WorkerID returns this runner instance's unique worker identifier.
func (r *Runner) WorkerID() string { return r.opts.WorkerID }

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
		_, err := fmt.Fprintf(r.opts.Stdout, "[andon-loop:%s] worker=%s issue=#%d action=%s status=%s %s\n",
			res.Role, res.WorkerID, res.IssueNumber, res.Action, res.FinalStatus, strings.TrimSpace(res.Reason))
		return err
	}
	_, err := fmt.Fprintf(r.opts.Stdout, "[andon-loop:%s] worker=%s action=%s (candidates=%d skipped=%d)\n",
		res.Role, res.WorkerID, res.Action, len(res.Candidates), len(res.SkippedClaims))
	return err
}

const releaseCleanupTimeout = 10 * time.Second

func releaseWithCleanup(ctx context.Context, cfg *shared.Config, issueNum int, role, workerID, reason string) error {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseCleanupTimeout)
	defer cancel()
	return github.ReleaseClaim(cleanCtx, cfg, issueNum, role, workerID, reason)
}

// RunOnce executes a single stateless poll -> claim -> invoke -> verify & release cycle.
func (r *Runner) RunOnce(ctx context.Context) (CycleResult, error) {
	o := r.opts
	res := CycleResult{Role: o.Role, WorkerID: o.WorkerID, TargetStatus: r.targetStatus, DryRun: o.DryRun}

	issues, prs, err := github.ListOpenIssuesAndPRs(ctx, o.Config)
	if err != nil {
		return res, err
	}
	candidates := selectCandidates(o.Config, issues, r.targetStatus, o.Now(), o.ClaimTimeout)
	for _, c := range candidates {
		res.Candidates = append(res.Candidates, c.Number)
	}

	if o.DryRun {
		res.Action = "dry-run"
		if spec, err := ResolveRuntime(o.Config, o.ExplicitAgent, o.Role, nil, nil); err == nil {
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

	// Resolve external runtime before claiming so a missing CLI fails fast without GitHub comment churn.
	spec, specErr := ResolveRuntime(o.Config, o.ExplicitAgent, o.Role, nil, nil)
	if specErr != nil && o.Invoker == nil {
		return res, specErr
	}
	if specErr == nil {
		res.Runtime = spec.Display()
	}

	var claimed *github.IssueSummary
	for i := range candidates {
		cand := candidates[i]
		if err := github.ClaimIssue(ctx, o.Config, cand.Number, o.Role, o.WorkerID, r.targetStatus, o.ClaimTimeout); err != nil {
			if errors.Is(err, github.ErrAlreadyClaimed) || errors.Is(err, github.ErrClaimLost) {
				res.SkippedClaims = append(res.SkippedClaims, cand.Number)
				continue
			}
			return res, err
		}
		claimed = &cand
		break
	}
	if claimed == nil {
		res.Action = "idle"
		return res, nil
	}

	res.IssueNumber = claimed.Number
	linkedPR := findLinkedOpenPR(claimed.Number, prs)
	if linkedPR != nil {
		res.LinkedPRNumber = linkedPR.Number
	}

	req := RuntimeRequest{
		Role: o.Role, WorkerID: o.WorkerID, TargetStatus: r.targetStatus,
		Prompt: buildRoleInstruction(o.Role, *claimed, linkedPR), Issue: *claimed, LinkedPR: linkedPR,
		Spec: spec, Env: BuildRoleEnv(os.Environ(), o.Role, o.WorkerID, claimed.Number),
		WorkDir: o.Config.RepoRoot, Timeout: o.Timeout,
	}
	invoker := o.Invoker
	if invoker == nil {
		invoker = execRuntime
	}
	runCtx, cancel := context.WithTimeout(ctx, o.Timeout)
	runtimeErr := invoker(runCtx, req)
	cancel()

	if ctx.Err() != nil {
		_ = releaseWithCleanup(ctx, o.Config, claimed.Number, o.Role, o.WorkerID, "canceled")
		return res, ctx.Err()
	}

	return r.verifyAndFinalize(ctx, res, *claimed, linkedPR, runtimeErr)
}

func (r *Runner) verifyAndFinalize(ctx context.Context, res CycleResult, claimed github.IssueSummary, prePR *github.PRSummary, runtimeErr error) (CycleResult, error) {
	o := r.opts
	release := func(reason string) error {
		return releaseWithCleanup(ctx, o.Config, claimed.Number, o.Role, o.WorkerID, reason)
	}
	freshIssue, err := github.FetchIssue(ctx, o.Config, claimed.Number)
	if err != nil {
		if ctx.Err() != nil {
			_ = release("canceled")
			return res, ctx.Err()
		}
		_ = release(github.ReleaseReasonError)
		return res, fmt.Errorf("failed to re-read Issue #%d after %s run: %w", claimed.Number, o.Role, err)
	}
	freshPRs, err := github.ListOpenPRs(ctx, o.Config)
	if err != nil {
		if ctx.Err() != nil {
			_ = release("canceled")
			return res, ctx.Err()
		}
		_ = release(github.ReleaseReasonError)
		return res, fmt.Errorf("failed to re-read open PRs after %s run: %w", o.Role, err)
	}

	facts := github.CheckFactConsistency(freshIssue, freshPRs, o.Config.Issue.RequiredKeys, o.ReworkLimit)
	curStatus := freshIssue.DataLabels().Status
	res.FinalStatus = curStatus

	if curStatus == github.LabelStatusHuman {
		res.Action, res.Reason = "escalated", "issue already escalated to status::human"
		if freshIssue.DataLabels().Claim != "" {
			_ = release(github.ReleaseReasonDone)
		}
		return res, nil
	}
	if curStatus == github.LabelStatusDone && facts.OK {
		if err := release(github.ReleaseReasonDone); err != nil {
			return res, err
		}
		res.Action = "completed"
		return res, nil
	}

	// Verify this worker still owns the active claim before mutating status or escalating.
	winner, hasWinner := github.ArbitrateClaimWinner(freshIssue.Comments, o.Role, o.Now(), o.ClaimTimeout)
	if !hasWinner || winner.WorkerID != o.WorkerID {
		_ = release(github.ReleaseReasonClaimLost)
		res.Action = "idle"
		if hasWinner {
			res.Reason = fmt.Sprintf("claim superseded by %s", winner.WorkerID)
		} else {
			res.Reason = "claim expired or lost before finalization"
		}
		return res, nil
	}

	escalate := func(reason string) (CycleResult, error) {
		res.Action, res.FinalStatus, res.Reason = "escalated", github.LabelStatusHuman, reason
		if err := github.EscalateToHuman(ctx, o.Config, claimed.Number, reason); err != nil {
			_ = release(github.ReleaseReasonError)
			return res, err
		}
		return res, nil
	}

	if runtimeErr != nil {
		return escalate(fmt.Sprintf("%s loop runtime failed: %v", o.Role, runtimeErr))
	}
	if facts.EscalateToHuman || !facts.OK {
		return escalate(fmt.Sprintf("%s loop online verification failed: %s", o.Role, facts.Reason))
	}

	if curStatus == r.targetStatus {
		switch o.Role {
		case github.RoleImplement:
			if pr := findLinkedOpenPR(claimed.Number, freshPRs); pr != nil && implementDeliverableProduced(prePR, *pr) {
				if _, err := github.TransitionStatus(ctx, o.Config, claimed.Number, github.LabelStatusVerify, true); err != nil {
					_ = release(github.ReleaseReasonError)
					return res, err
				}
				if err := release(github.ReleaseReasonDone); err != nil {
					return res, err
				}
				res.Action, res.FinalStatus, res.LinkedPRNumber = "completed", github.LabelStatusVerify, pr.Number
				res.Reason = fmt.Sprintf("PR #%d updated and advanced to %s", pr.Number, github.LabelStatusVerify)
				return res, nil
			}
		case github.RoleVerify:
			if pr := findLinkedOpenPR(claimed.Number, freshPRs); pr != nil {
				if shouldReworkPR(*pr) {
					if _, err := github.TransitionStatus(ctx, o.Config, claimed.Number, github.LabelStatusImplement, true); err != nil {
						_ = release(github.ReleaseReasonError)
						return res, err
					}
					if err := release(github.ReleaseReasonDone); err != nil {
						return res, err
					}
					res.Action, res.FinalStatus = "reworked", github.LabelStatusImplement
					res.Reason = fmt.Sprintf("PR #%d requires rework (round %d/%d)", pr.Number, facts.ReworkRounds, o.ReworkLimit)
					return res, nil
				}
				if isApprovedAwaitingCI(*pr) {
					if err := release(github.ReleaseReasonDone); err != nil {
						return res, err
					}
					res.Action, res.FinalStatus = "waiting", github.LabelStatusVerify
					res.Reason = fmt.Sprintf("PR #%d approved on HEAD; waiting for pending CI", pr.Number)
					return res, nil
				}
			}
		}
		return escalate(fmt.Sprintf("%s loop completed without advancing %s", o.Role, r.targetStatus))
	}

	if err := release(github.ReleaseReasonDone); err != nil {
		return res, err
	}
	res.Action = "completed"
	return res, nil
}

func selectCandidates(cfg *shared.Config, issues []github.IssueSummary, targetStatus string, now time.Time, claimTimeout time.Duration) []github.IssueSummary {
	var out []github.IssueSummary
	for _, iss := range issues {
		if strings.EqualFold(strings.TrimSpace(iss.State), "CLOSED") || cfg.IsIssueExempt(iss.LabelNames()) {
			continue
		}
		dl := github.ParseDataLabels(iss.LabelNames())
		if !dl.Valid() || dl.Status != targetStatus || (dl.Claim != "" && !github.IsClaimStale(iss.Comments, now, claimTimeout)) {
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

func buildRoleInstruction(role string, issue github.IssueSummary, pr *github.PRSummary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Execute the `andon-%s` skill for GitHub Issue #%d (%s).\n", role, issue.Number, strings.TrimSpace(issue.Title))
	if pr != nil {
		fmt.Fprintf(&b, "Linked open PR: #%d (%s).\n", pr.Number, strings.TrimSpace(pr.URL))
	}
	b.WriteString("Read live GitHub Issue/PR state and apply all deliverables through `andon` CLI commands.\n")
	return b.String()
}

func execRuntime(ctx context.Context, req RuntimeRequest) error {
	args := append([]string(nil), req.Spec.Args...)
	var stdin io.Reader
	if req.Spec.PromptFlag != "" {
		args = append(args, req.Spec.PromptFlag, req.Prompt)
	} else {
		stdin = strings.NewReader(req.Prompt)
	}
	cmd := exec.CommandContext(ctx, req.Spec.Name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = req.WorkDir, req.Env, stdin
	if out, err := cmd.CombinedOutput(); err != nil {
		if detail := strings.TrimSpace(string(out)); detail != "" {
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
