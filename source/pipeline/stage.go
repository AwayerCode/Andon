package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/task"
)

const (
	DefaultInterval         = 60 * time.Second
	DefaultParallel         = 2
	DefaultDesignTimeout    = 10 * time.Minute
	DefaultImplementTimeout = 25 * time.Minute
	DefaultReworkTimeout    = 15 * time.Minute
	DefaultReviewTimeout    = 10 * time.Minute
	DefaultCloseTimeout     = 5 * time.Minute
	DefaultIdleTimeout      = 5 * time.Minute
	MinIdleTimeout          = 30 * time.Second
	MinStageTimeout         = time.Minute
	DefaultStageTimeout     = DefaultImplementTimeout

	DefaultTimeoutGraceDelay = 15 * time.Second
	DefaultManualGraceDelay  = 3 * time.Second
)

var (
	errManualLineOff = errors.New("stopped by manual pipeline OFF")
	errIdleStall     = errors.New("stopped by idle stall watchdog")

	defaultTransientBackoffs = []time.Duration{5 * time.Second, 15 * time.Second}
)

type shutdownGraceKey struct{}
type manualShutdownGraceKey struct{}

// WithShutdownGrace returns a derived context overriding the graceful process shutdown
// window (time allowed after SIGTERM before SIGKILL escalation on timeout).
func WithShutdownGrace(ctx context.Context, grace time.Duration) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, shutdownGraceKey{}, grace)
}

func shutdownGraceFromContext(ctx context.Context) time.Duration {
	if ctx != nil {
		if d, ok := ctx.Value(shutdownGraceKey{}).(time.Duration); ok && d > 0 {
			return d
		}
	}
	return DefaultTimeoutGraceDelay
}

// WithManualShutdownGrace returns a derived context overriding the bounded manual shutdown
// window used on Pipeline Off / ExecuteClear / Close (defaults to DefaultManualGraceDelay = 3s).
func WithManualShutdownGrace(ctx context.Context, grace time.Duration) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, manualShutdownGraceKey{}, grace)
}

func manualShutdownGraceFromContext(ctx context.Context) time.Duration {
	if ctx != nil {
		if d, ok := ctx.Value(manualShutdownGraceKey{}).(time.Duration); ok && d > 0 {
			return d
		}
	}
	return DefaultManualGraceDelay
}

// DefaultStageTimeoutForWork returns the default per-stage wall-clock timeout ceiling:
// design: 10m, implement initial: 25m, implement rework: 15m, verify review: 10m, verify closeout: 5m.
func DefaultStageTimeoutForWork(kind WorkKind) time.Duration {
	switch kind {
	case WorkDesign:
		return DefaultDesignTimeout
	case WorkImplementInitial:
		return DefaultImplementTimeout
	case WorkImplementRework:
		return DefaultReworkTimeout
	case WorkVerifyReview:
		return DefaultReviewTimeout
	case WorkVerifyCloseout:
		return DefaultCloseTimeout
	default:
		return DefaultStageTimeout
	}
}

func configStageKeyForWork(kind WorkKind) string {
	switch kind {
	case WorkDesign:
		return "design"
	case WorkImplementInitial:
		return "implement"
	case WorkImplementRework:
		return "fix"
	case WorkVerifyReview, WorkVerifyCloseout:
		return "verify"
	default:
		return ""
	}
}

// EffectiveStageTimeout resolves the wall-clock ceiling for a work unit.
// Precedence: explicit override > andon.yaml auto.stages.<stage>.timeout > auto.stageTimeout >
// auto.default.timeout > non-explicit override > DefaultStageTimeoutForWork(kind).
// Deterministic closeout is always capped at DefaultCloseTimeout.
func EffectiveStageTimeout(cfg *shared.Config, kind WorkKind, override time.Duration, explicit bool) time.Duration {
	var timeout time.Duration
	if explicit && override > 0 {
		timeout = override
	} else if cfg != nil {
		if raw := cfg.Auto.EffectiveStageTimeout(configStageKeyForWork(kind)); raw != "" {
			if d, err := time.ParseDuration(raw); err == nil && d > 0 {
				timeout = d
			}
		}
	}
	if timeout <= 0 && override > 0 {
		timeout = override
	}
	if timeout <= 0 {
		timeout = DefaultStageTimeoutForWork(kind)
	}
	if kind == WorkVerifyCloseout && timeout > DefaultCloseTimeout {
		return DefaultCloseTimeout
	}
	return timeout
}

// EffectiveIdleTimeout resolves the idle-stall watchdog threshold.
// Precedence: explicit override > andon.yaml auto.idleTimeout > non-explicit override > DefaultIdleTimeout.
func EffectiveIdleTimeout(cfg *shared.Config, override time.Duration, explicit bool) time.Duration {
	if explicit && override > 0 {
		return override
	}
	if cfg != nil && cfg.Auto.IdleTimeout != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(cfg.Auto.IdleTimeout)); err == nil && d > 0 {
			return d
		}
	}
	if override > 0 {
		return override
	}
	return DefaultIdleTimeout
}

// ScanFunc fetches and evaluates a read-only pipeline Snapshot.
type ScanFunc func(ctx context.Context, cfg *shared.Config, opts ScanOptions) (*Snapshot, error)

// ExecFunc executes a single stage work unit for a task, streaming progress into logs.
type ExecFunc func(ctx context.Context, cfg *shared.Config, agent AgentSpec, t Task, autoClose bool, logs *LogBuffer) error

// LabelMutator applies mutually exclusive GitHub state:* / stage:* label transitions on an Issue.
// Passing an empty TaskState or Stage preserves that dimension.
type LabelMutator interface {
	SetIssueLabels(ctx context.Context, cfg *shared.Config, issueNum int, newState TaskState, newStage Stage) error
}

// LabelMutatorFunc adapts a function to the LabelMutator interface.
type LabelMutatorFunc func(ctx context.Context, cfg *shared.Config, issueNum int, newState TaskState, newStage Stage) error

// SetIssueLabels invokes f.
func (f LabelMutatorFunc) SetIssueLabels(ctx context.Context, cfg *shared.Config, issueNum int, newState TaskState, newStage Stage) error {
	return f(ctx, cfg, issueNum, newState, newStage)
}

// GitHubLabelMutator applies label transitions against live GitHub via `github.SetIssueLabels`.
type GitHubLabelMutator struct{}

// SetIssueLabels applies an atomic mutually exclusive label transition on GitHub.
func (GitHubLabelMutator) SetIssueLabels(ctx context.Context, cfg *shared.Config, issueNum int, newState TaskState, newStage Stage) error {
	_, err := github.SetIssueLabels(ctx, cfg, issueNum, newState.Label(), newStage.Label())
	return err
}

// AgentSpec describes the local headless Agent CLI command used to execute stage worker prompts.
type AgentSpec struct {
	Name       string
	Args       []string
	PromptFlag string // optional flag taking prompt as its value (e.g. "-p" for agy); empty passes prompt via stdin
}

// Display returns a concise human-readable command label for status displays and logs.
func (a AgentSpec) Display() string {
	if a.Name == "" {
		return "(none)"
	}
	parts := append([]string{a.Name}, a.Args...)
	if a.PromptFlag != "" {
		parts = append(parts, a.PromptFlag, "<prompt>")
	}
	return strings.Join(parts, " ")
}

// ShortLabel returns a compact "agent / model" label for stage dividers and metadata.
func (a AgentSpec) ShortLabel() string {
	if a.Name == "" {
		return "(none)"
	}
	for i := 0; i < len(a.Args)-1; i++ {
		if a.Args[i] == "--model" || a.Args[i] == "-m" {
			if m := strings.TrimSpace(a.Args[i+1]); m != "" {
				return a.Name + " / " + m
			}
		}
	}
	return a.Name
}

// BuildAgentSpec turns a semantic {agent, model, effort} config into the concrete headless
// CLI invocation (with stream-json logging and non-interactive approval flags) for agy, claude, or codex.
// Full command strings containing whitespace (e.g. "my-agent --flag") are preserved verbatim.
func BuildAgentSpec(roleCfg shared.AgentRoleConfig) (AgentSpec, error) {
	raw := strings.TrimSpace(roleCfg.Agent)
	if raw == "" {
		return AgentSpec{}, fmt.Errorf("agent name cannot be empty")
	}
	model := strings.TrimSpace(roleCfg.Model)
	effort := strings.TrimSpace(roleCfg.Effort)

	parts := splitCommandLine(raw)
	if len(parts) == 0 {
		return AgentSpec{}, fmt.Errorf("invalid agent command: %q", raw)
	}
	if len(parts) > 1 {
		return AgentSpec{Name: parts[0], Args: parts[1:]}, nil
	}

	name := parts[0]
	switch strings.ToLower(name) {
	case "agy":
		args := []string{"--dangerously-skip-permissions", "--output-format", "stream-json"}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		return AgentSpec{Name: name, Args: args, PromptFlag: "-p"}, nil

	case "claude":
		args := []string{"-p", "--dangerously-skip-permissions", "--verbose", "--output-format", "stream-json"}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		return AgentSpec{Name: name, Args: args}, nil

	case "codex":
		args := []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--json"}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+effort)
		}
		args = append(args, "-")
		return AgentSpec{Name: name, Args: args}, nil

	default:
		return AgentSpec{Name: name}, nil
	}
}

func autoDetectAgentName(lookPath func(string) (string, error)) (string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for _, candidate := range []string{"agy", "claude", "codex"} {
		if _, err := lookPath(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no supported headless agent CLI found on PATH (checked: agy, claude, codex); configure auto.default.agent in andon.yaml or pass --agent")
}

// ResolveAgent resolves the local headless agent command from --agent, ANDON_AGENT,
// or auto-detection (agy -> claude -> codex).
func ResolveAgent(explicit string, getenv func(string) string, lookPath func(string) (string, error)) (AgentSpec, error) {
	return ResolveStageAgent(nil, explicit, "", getenv, lookPath)
}

// ResolveStageAgent resolves the concrete headless AgentSpec for a given pipeline stage.
// Precedence: explicit CLI --agent > ANDON_AGENT env > andon.yaml auto.stages.<stage>/default > auto-detect (agy -> claude -> codex).
func ResolveStageAgent(cfg *shared.Config, explicit string, stage Stage, getenv func(string) string, lookPath func(string) (string, error)) (AgentSpec, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = strings.TrimSpace(getenv("ANDON_AGENT"))
	}
	if raw != "" {
		return BuildAgentSpec(shared.AgentRoleConfig{Agent: raw})
	}

	var roleCfg shared.AgentRoleConfig
	if cfg != nil {
		roleCfg = cfg.Auto.EffectiveStageAgent(string(stage))
	}
	if roleCfg.Agent == "" {
		detected, err := autoDetectAgentName(lookPath)
		if err != nil {
			return AgentSpec{}, err
		}
		roleCfg.Agent = detected
	}
	return BuildAgentSpec(roleCfg)
}

func splitCommandLine(s string) []string {
	var (
		out      []string
		buf      strings.Builder
		inSingle bool
		inDouble bool
	)
	flush := func() {
		if buf.Len() > 0 {
			out = append(out, buf.String())
			buf.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			} else {
				buf.WriteByte(c)
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
				i++
				buf.WriteByte(s[i])
			} else {
				buf.WriteByte(c)
			}
		default:
			switch c {
			case '\'':
				inSingle = true
			case '"':
				inDouble = true
			case ' ', '\t', '\r', '\n':
				flush()
			default:
				buf.WriteByte(c)
			}
		}
	}
	flush()
	return out
}

// BuildReworkPacket fetches live Issue/PR state and constructs a direct rework task packet
// anchored with `# Task: Implement Issue #<N>` (so PreToolUse classifies it as `RoleImplement`),
// inlining the latest `REQUEST_CHANGES` review, failing CI checks, Issue snapshot, and `andon-implement` skill.
func BuildReworkPacket(ctx context.Context, cfg *shared.Config, t Task) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("[andon-pipeline] config cannot be nil")
	}
	if t.IssueNumber <= 0 {
		return "", fmt.Errorf("[andon-pipeline] issue number must be positive, got %d", t.IssueNumber)
	}
	if t.PRNumber <= 0 {
		return "", fmt.Errorf("[andon-pipeline] PR number must be positive for rework stage, got %d", t.PRNumber)
	}

	type issueLabel struct {
		Name string `json:"name"`
	}
	type issueData struct {
		Number int          `json:"number"`
		Title  string       `json:"title"`
		Body   string       `json:"body"`
		URL    string       `json:"url"`
		State  string       `json:"state"`
		Labels []issueLabel `json:"labels"`
	}
	type prData struct {
		Number            int                        `json:"number"`
		Title             string                     `json:"title"`
		Body              string                     `json:"body"`
		URL               string                     `json:"url"`
		State             string                     `json:"state"`
		HeadRefName       string                     `json:"headRefName"`
		HeadRefOID        string                     `json:"headRefOid"`
		BaseRefName       string                     `json:"baseRefName"`
		Reviews           []github.ReviewRecord      `json:"reviews"`
		Comments          []github.ReviewRecord      `json:"comments"`
		StatusCheckRollup []github.StatusCheckRecord `json:"statusCheckRollup"`
	}

	var (
		iss    issueData
		prInfo prData
		issErr error
		prErr  error
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		iss, issErr = shared.RunJSON[issueData](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(t.IssueNumber), "--json", "number,title,body,url,state,labels")
	}()
	go func() {
		defer wg.Done()
		prInfo, prErr = shared.RunJSON[prData](ctx, cfg.RepoRoot, "gh",
			"pr", "view", strconv.Itoa(t.PRNumber), "--json",
			"number,title,body,url,state,headRefName,headRefOid,baseRefName,reviews,comments,statusCheckRollup")
	}()
	wg.Wait()

	if issErr != nil {
		return "", fmt.Errorf("[andon-pipeline] failed to view Issue #%d: %w", t.IssueNumber, issErr)
	}
	if prErr != nil {
		return "", fmt.Errorf("[andon-pipeline] failed to view PR #%d: %w", t.PRNumber, prErr)
	}
	if strings.ToUpper(strings.TrimSpace(iss.State)) != "OPEN" {
		return "", fmt.Errorf("[andon-pipeline] Issue #%d state is %q; only OPEN issues can be reworked", iss.Number, iss.State)
	}
	if prState := strings.ToUpper(strings.TrimSpace(prInfo.State)); prState != "" && prState != "OPEN" {
		return "", fmt.Errorf("[andon-pipeline] PR #%d state is %q; only OPEN PRs can be reworked", prInfo.Number, prInfo.State)
	}

	labels := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		if name := strings.TrimSpace(l.Name); name != "" {
			labels = append(labels, name)
		}
	}
	if !cfg.IsIssueExempt(labels) {
		if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return "", fmt.Errorf("[andon-pipeline] Issue #%d: %w", iss.Number, err)
		}
	}

	skillContent, err := shared.ReadRoleSkill(cfg.RepoRoot, "implement")
	if err != nil {
		return "", fmt.Errorf("[andon-pipeline] %w", err)
	}

	issueURL := strings.TrimSpace(iss.URL)
	if issueURL == "" {
		issueURL = t.IssueURL
	}
	issueTitle := strings.TrimSpace(iss.Title)
	if issueTitle == "" {
		issueTitle = t.IssueTitle
	}
	prURL := strings.TrimSpace(prInfo.URL)
	if prURL == "" {
		prURL = t.PRURL
	}
	headRef := strings.TrimSpace(prInfo.HeadRefName)
	if headRef == "" {
		headRef = strings.TrimSpace(t.PRHeadRef)
	}
	headOID := strings.TrimSpace(prInfo.HeadRefOID)
	if headOID == "" {
		headOID = strings.TrimSpace(t.PRHeadOID)
	}
	baseRef := strings.TrimSpace(prInfo.BaseRefName)
	if baseRef == "" {
		baseRef = cfg.PR.TargetBranch
	}

	ci := github.EvaluateCIChecks(prInfo.StatusCheckRollup)
	ciSummary := github.FormatCIChecksSummary(prInfo.StatusCheckRollup)
	if len(prInfo.StatusCheckRollup) == 0 && strings.TrimSpace(t.CISummary) != "" {
		ciSummary = t.CISummary
	}

	timeline := github.BuildReviewTimeline(prInfo.Reviews, prInfo.Comments)
	var latestReq *github.ReviewTimelineEntry
	if len(timeline) > 0 && timeline[len(timeline)-1].Verdict == "REQUEST_CHANGES" {
		entry := timeline[len(timeline)-1]
		latestReq = &entry
	}

	lines := []string{
		fmt.Sprintf("# Task: Implement Issue #%d", t.IssueNumber),
		"",
		fmt.Sprintf("- Mode: rework (resolve review blockers, failing CI, or merge conflicts against `%s` on PR #%d)", baseRef, t.PRNumber),
		fmt.Sprintf("- Target Issue: #%d (%s)", t.IssueNumber, issueURL),
		fmt.Sprintf("- Issue Title: %s", issueTitle),
		fmt.Sprintf("- Target PR: #%d (%s)", t.PRNumber, prURL),
		fmt.Sprintf("- PR Branch: %s -> %s", headRef, baseRef),
		fmt.Sprintf("- Current PR HEAD: %s", headOID),
		fmt.Sprintf("- CI Checks Snapshot: %s", ciSummary),
		"- Before taking any action, read `AGENTS.md` at the repository root and strictly respect the Issue `scope`, `invariants`, `non_goals`, and `acceptance` below.",
		fmt.Sprintf("- You are in the isolated external worktree with branch `%s` checked out. Resolve any merge conflicts against `origin/%s` (merge or rebase cleanly), fix every blocker and failing CI check, add a regression test for each defect, run the full test/build suite, commit, and push new commit(s) to `origin %s`. Do NOT create a new PR and do NOT self-review or merge the PR.", headRef, baseRef, headRef),
	}

	if len(ci.Failed) > 0 {
		lines = append(lines, "", "## Failing CI Checks", "")
		for _, failed := range ci.Failed {
			lines = append(lines, "- "+failed)
		}
		lines = append(lines, fmt.Sprintf("- Run `gh pr checks %d` (and `gh run view <run-id> --log-failed` if needed) to inspect exact CI failure logs.", t.PRNumber))
	}

	if latestReq != nil {
		lines = append(lines, "", "## Latest REQUEST_CHANGES Review", "")
		if latestReq.CommitOID != "" {
			lines = append(lines, fmt.Sprintf("- Reviewed Commit: %s", latestReq.CommitOID))
		}
		if latestReq.Body != "" {
			lines = append(lines, "", latestReq.Body)
		} else {
			lines = append(lines, fmt.Sprintf("- Review body was empty; run `gh pr view %d --json reviews,comments` if inline review comments exist.", t.PRNumber))
		}
	}

	lines = append(lines,
		"",
		"## Authoritative Issue Snapshot",
		"",
		strings.TrimSpace(iss.Body),
		"",
		"---",
		"",
		skillContent,
		"",
	)
	return strings.Join(lines, "\n"), nil
}

// ExecuteTask dispatches a single pipeline Task directly without an outer Coordinator LLM wrapper:
//   - WorkDesign runs `andon task design` (`RoleDesign`) read-only in `cfg.RepoRoot`.
//   - WorkImplementInitial builds the implement packet, prepares `<tmp>/andon-worktrees/issue-<N>-impl`, and runs `RoleImplement`.
//   - WorkImplementRework builds the rework packet, attaches `PRHeadRef` in `<tmp>/andon-worktrees/issue-<N>-impl`, and runs `RoleImplement`.
//   - WorkVerifyReview builds the readonly review packet (`RoleReviewReadonly`) and runs in `cfg.RepoRoot`.
//   - WorkVerifyCloseout deterministically removes any isolated worktree for `PRHeadRef` and runs `github.ClosePR` (zero LLM cost).
func ExecuteTask(ctx context.Context, cfg *shared.Config, agent AgentSpec, t Task, autoClose bool, logs *LogBuffer) error {
	if logs == nil {
		logs = &LogBuffer{}
	}

	switch t.WorkKind {
	case WorkDesign:
		if agent.Name == "" {
			return fmt.Errorf("no headless design agent configured (set auto.default.agent / auto.stages.design.agent in andon.yaml or pass --agent)")
		}
		if cfg == nil || strings.TrimSpace(cfg.RepoRoot) == "" {
			return fmt.Errorf("repository config and RepoRoot are required")
		}
		logs.Append(fmt.Sprintf("Generating design task packet for Issue #%d...", t.IssueNumber))
		prompt, err := task.BuildDesignPacket(ctx, cfg, t.IssueNumber)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, cfg.RepoRoot, t.WorkKind, agent, prompt, logs)

	case WorkImplementInitial:
		if agent.Name == "" {
			return fmt.Errorf("no headless implement agent configured (set auto.default.agent / auto.stages.implement.agent in andon.yaml or pass --agent)")
		}
		logs.Append(fmt.Sprintf("Generating implement task packet for Issue #%d...", t.IssueNumber))
		prompt, err := task.BuildImplementPacket(ctx, cfg, t.IssueNumber, true)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		worktreePath, err := PrepareImplementWorktree(ctx, cfg, t.IssueNumber, logs)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, worktreePath, t.WorkKind, agent, prompt, logs)

	case WorkImplementRework:
		if agent.Name == "" {
			return fmt.Errorf("no headless implement rework agent configured (set auto.default.agent / auto.stages.implement.agent in andon.yaml or pass --agent)")
		}
		logs.Append(fmt.Sprintf("Generating rework task packet for Issue #%d / PR #%d...", t.IssueNumber, t.PRNumber))
		prompt, err := BuildReworkPacket(ctx, cfg, t)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		worktreePath, err := PrepareReworkWorktree(ctx, cfg, t, logs)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, worktreePath, t.WorkKind, agent, prompt, logs)

	case WorkVerifyReview:
		if agent.Name == "" {
			return fmt.Errorf("no headless verify agent configured (set auto.default.agent / auto.stages.verify.agent in andon.yaml or pass --agent)")
		}
		if cfg == nil || strings.TrimSpace(cfg.RepoRoot) == "" {
			return fmt.Errorf("repository config and RepoRoot are required")
		}
		logs.Append(fmt.Sprintf("Generating verify review task packet for Issue #%d / PR #%d (readonly)...", t.IssueNumber, t.PRNumber))
		prompt, err := task.BuildReviewPacket(ctx, cfg, t.IssueNumber, t.PRNumber, "readonly")
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, cfg.RepoRoot, t.WorkKind, agent, prompt, logs)

	case WorkVerifyCloseout:
		if !autoClose {
			return fmt.Errorf("auto-close is disabled; refusing closeout for Issue #%d / PR #%d", t.IssueNumber, t.PRNumber)
		}
		logs.Append(fmt.Sprintf("Closing Issue #%d / PR #%d...", t.IssueNumber, t.PRNumber))
		if t.PRHeadRef != "" && cfg != nil && cfg.RepoRoot != "" {
			RemoveWorktreeForBranch(ctx, cfg.RepoRoot, t.PRHeadRef)
		}
		lw := &logLineWriter{logs: logs}
		err := github.ClosePR(ctx, github.ClosePROptions{
			IssueRef: strconv.Itoa(t.IssueNumber),
			PRRef:    strconv.Itoa(t.PRNumber),
			Stdout:   lw,
			Stderr:   lw,
		})
		lw.Flush()
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		logs.Append(fmt.Sprintf("Closed Issue #%d / PR #%d successfully.", t.IssueNumber, t.PRNumber))
		return nil

	default:
		return fmt.Errorf("issue #%d (stage %q, workKind %q) cannot be dispatched", t.IssueNumber, t.Stage, t.WorkKind)
	}
}

func runAgentProcess(ctx context.Context, dir string, kind WorkKind, agent AgentSpec, prompt string, logs *LogBuffer) error {
	logs.Append(fmt.Sprintf("Spawning %s worker (%s) in %s", kind, agent.Display(), dir))
	cmdArgs := append([]string(nil), agent.Args...)
	if agent.PromptFlag != "" {
		cmdArgs = append(cmdArgs, agent.PromptFlag, prompt)
	}
	cmd := exec.CommandContext(ctx, agent.Name, cmdArgs...)
	cmd.Dir = dir
	if agent.PromptFlag == "" {
		cmd.Stdin = strings.NewReader(prompt)
	}
	configureAgentCmd(cmd, shutdownGraceFromContext(ctx))

	lw := &logLineWriter{logs: logs, parseStream: true}
	cmd.Stdout = lw
	cmd.Stderr = lw

	if err := cmd.Start(); err != nil {
		lw.Flush()
		logs.Append("EXIT ERROR: " + err.Error())
		return err
	}
	stopFastShutdown := watchFastShutdown(ctx, cmd, manualShutdownGraceFromContext(ctx))
	err := cmd.Wait()
	stopFastShutdown()
	lw.Flush()
	if err != nil {
		logs.Append("EXIT ERROR: " + err.Error())
		return err
	}
	logs.Append(fmt.Sprintf("Worker (%s) exited cleanly (code 0).", kind))
	return nil
}

// PlanDispatch selects the next batch of tasks eligible to launch right now, enforcing maxParallel,
// pull-based priority order (already reflected in tasks), autoClose gating, Tier 1 open-PR locks,
// and Tier 2 concurrent write locks across implement/rework tasks.
func PlanDispatch(tasks []Task, activeIssues map[int]bool, activeWriteScopes [][]string, maxParallel int, autoClose bool) []Task {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	slots := maxParallel - len(activeIssues)
	if slots <= 0 {
		return nil
	}

	writeScopes := make([][]string, 0, len(activeWriteScopes))
	writeScopes = append(writeScopes, activeWriteScopes...)

	type openPROwner struct {
		issueNum int
		scope    []string
	}
	var openPRs []openPROwner
	for _, t := range tasks {
		if t.OpenPRCount > 0 {
			openPRs = append(openPRs, openPROwner{issueNum: t.IssueNumber, scope: t.Scope})
		}
	}

	conflictsWithAny := func(scope []string, scopes [][]string) bool {
		for _, ws := range scopes {
			if ScopesConflict(scope, ws) {
				return true
			}
		}
		return false
	}

	conflictsWithOpenPR := func(issueNum int, scope []string) bool {
		for _, o := range openPRs {
			if o.issueNum != issueNum && ScopesConflict(scope, o.scope) {
				return true
			}
		}
		return false
	}

	var batch []Task
	for _, t := range tasks {
		if len(batch) >= slots {
			break
		}
		if activeIssues[t.IssueNumber] || !t.IsDispatchable() {
			continue
		}
		switch t.WorkKind {
		case WorkVerifyCloseout:
			if !autoClose {
				continue
			}
			batch = append(batch, t)
		case WorkVerifyReview, WorkDesign:
			batch = append(batch, t)
		case WorkImplementRework:
			if conflictsWithAny(t.Scope, writeScopes) {
				continue
			}
			writeScopes = append(writeScopes, t.Scope)
			batch = append(batch, t)
		case WorkImplementInitial:
			if conflictsWithOpenPR(t.IssueNumber, t.Scope) || conflictsWithAny(t.Scope, writeScopes) {
				continue
			}
			writeScopes = append(writeScopes, t.Scope)
			batch = append(batch, t)
		}
	}
	return batch
}

// OutcomeAction describes the verified label transition to persist after a worker exits with code 0.
type OutcomeAction string

const (
	OutcomeNone               OutcomeAction = ""
	OutcomeAdvanceToImplement OutcomeAction = "advance-implement"
	OutcomeAdvanceToVerify    OutcomeAction = "advance-verify"
	OutcomeRouteToImplement   OutcomeAction = "route-implement"
	OutcomeCompleteDone       OutcomeAction = "complete-done"
	OutcomeBlock              OutcomeAction = "block"
)

// StageOutcome captures the post-exit deliverable verification verdict for a completed stage worker.
type StageOutcome struct {
	Action        OutcomeAction
	Reason        string
	RecordRework  bool
	NewHeadOID    string
	InspectWIP    bool
	ConfirmedDone bool
}

// VerifyStageOutcome enforces the core pipeline invariant that exit code 0 alone never advances a stage:
// post-exit Scan facts must prove stage-specific deliverable progress before mutating labels,
// otherwise the Issue transitions to `state:blocked` (preserving its current `stage:*`).
func VerifyStageOutcome(kind WorkKind, startTask, postTask Task, found bool, maxRounds, reworkAttempts int) StageOutcome {
	if maxRounds <= 0 {
		maxRounds = DefaultMaxRounds
	}

	switch kind {
	case WorkDesign:
		if !found {
			return StageOutcome{Action: OutcomeNone}
		}
		if postTask.State == StateBlocked {
			return StageOutcome{Action: OutcomeNone, Reason: "design explicitly marked state:blocked"}
		}
		// Deliverable already advanced (e.g. via `andon issue update` updating both body and labels).
		if postTask.Stage == StageImplement && postTask.IsConsistent() {
			return StageOutcome{Action: OutcomeNone}
		}
		// Deliverable produced valid YAML contract while Issue still carries stage:design.
		if postTask.Stage == StageDesign && postTask.OpenPRCount == 0 &&
			strings.Contains(postTask.BlockReason, "valid YAML contract") {
			return StageOutcome{
				Action: OutcomeAdvanceToImplement,
				Reason: "design converged valid YAML contract",
			}
		}
		reason := postTask.BlockReason
		if reason == "" {
			reason = "design exited 0 without producing a valid YAML contract or state:blocked"
		}
		return StageOutcome{Action: OutcomeBlock, Reason: reason}

	case WorkImplementInitial:
		if !found {
			return StageOutcome{Action: OutcomeNone}
		}
		if postTask.State == StateBlocked {
			return StageOutcome{Action: OutcomeNone}
		}
		if isValidImplementDeliverable(postTask) {
			if postTask.Stage == StageImplement {
				return StageOutcome{
					Action: OutcomeAdvanceToVerify,
					Reason: fmt.Sprintf("implement opened PR #%d", postTask.PRNumber),
				}
			}
			if postTask.Stage == StageVerify {
				return StageOutcome{Action: OutcomeNone}
			}
		}
		reason := postTask.BlockReason
		if postTask.PRIsDraft {
			reason = fmt.Sprintf("implement exited 0 with Draft PR #%d (non-Draft linked PR required)", postTask.PRNumber)
		} else if reason == "" {
			reason = "implement exited 0 without creating a non-Draft linked PR"
		}
		return StageOutcome{Action: OutcomeBlock, Reason: reason, InspectWIP: true}

	case WorkImplementRework:
		if !found {
			return StageOutcome{Action: OutcomeNone}
		}
		if postTask.State == StateBlocked {
			return StageOutcome{Action: OutcomeNone}
		}
		newHead := strings.TrimSpace(postTask.PRHeadOID)
		startHead := strings.TrimSpace(startTask.PRHeadOID)
		hasNewCommit := newHead != "" && newHead != startHead
		if hasNewCommit && isValidImplementDeliverable(postTask) {
			action := OutcomeNone
			if postTask.Stage == StageImplement {
				action = OutcomeAdvanceToVerify
			}
			return StageOutcome{
				Action:       action,
				Reason:       fmt.Sprintf("rework pushed commit %s", shortOID(newHead)),
				RecordRework: true,
				NewHeadOID:   newHead,
			}
		}
		reason := postTask.BlockReason
		switch {
		case postTask.PRIsDraft:
			reason = fmt.Sprintf("implement rework exited 0 with Draft PR #%d", postTask.PRNumber)
		case postTask.OpenPRCount == 1 && !hasNewCommit:
			reason = fmt.Sprintf("implement rework exited 0 without pushing a new commit beyond %s", shortOID(startHead))
		case reason == "":
			reason = "implement rework exited 0 without pushing a new commit to the linked PR"
		}
		return StageOutcome{Action: OutcomeBlock, Reason: reason, InspectWIP: true}

	case WorkVerifyReview:
		if !found {
			return StageOutcome{Action: OutcomeNone}
		}
		if postTask.State == StateBlocked {
			return StageOutcome{Action: OutcomeNone}
		}
		if postTask.Stage == StageDone && postTask.State == StateDone && postTask.IsConsistent() {
			return StageOutcome{Action: OutcomeCompleteDone, ConfirmedDone: true}
		}
		if postTask.Stage != StageVerify {
			return StageOutcome{Action: OutcomeNone}
		}

		// Concurrent external push during review: allow natural continuation onto the new commit.
		startHead := strings.TrimSpace(startTask.PRHeadOID)
		postHead := strings.TrimSpace(postTask.PRHeadOID)
		if startHead != "" && postHead != "" && postHead != startHead {
			return StageOutcome{
				Action: OutcomeNone,
				Reason: fmt.Sprintf("external push advanced HEAD to %s during review; continuing on new commit", shortOID(postHead)),
			}
		}

		if postTask.WorkKind == WorkVerifyCloseout {
			return StageOutcome{Action: OutcomeNone, Reason: "review posted APPROVE bound to HEAD"}
		}
		if postTask.PendingAction == PendingActionRouteToImplement {
			if postTask.ReviewRounds >= maxRounds || reworkAttempts >= maxRounds {
				return StageOutcome{
					Action: OutcomeBlock,
					Reason: formatDualReworkLimitReason(postTask.ReviewRounds, reworkAttempts, maxRounds),
				}
			}
			return StageOutcome{
				Action: OutcomeRouteToImplement,
				Reason: postTask.Detail,
			}
		}
		if postTask.PendingAction == PendingActionBlock {
			reason := postTask.BlockReason
			if reason == "" {
				reason = "verify review blocked by consistency gate"
			}
			return StageOutcome{Action: OutcomeBlock, Reason: reason}
		}
		if postTask.SchedulerStatus == SchedulerWaiting && postTask.WorkKind == WorkNone {
			return StageOutcome{Action: OutcomeNone}
		}
		return StageOutcome{
			Action: OutcomeBlock,
			Reason: fmt.Sprintf("verify review exited 0 without posting a review verdict bound to %s", shortOID(startHead)),
		}

	case WorkVerifyCloseout:
		if !found {
			return StageOutcome{
				Action:        OutcomeCompleteDone,
				Reason:        "closeout merged PR and closed Issue",
				ConfirmedDone: true,
			}
		}
		if postTask.Stage == StageDone && postTask.State == StateDone && postTask.IsConsistent() {
			return StageOutcome{
				Action:        OutcomeCompleteDone,
				Reason:        "closeout completed (state:done + stage:done)",
				ConfirmedDone: true,
			}
		}
		if postTask.State == StateBlocked {
			return StageOutcome{Action: OutcomeNone}
		}
		return StageOutcome{
			Action: OutcomeBlock,
			Reason: fmt.Sprintf("verify closeout exited 0 but Issue #%d is still open", startTask.IssueNumber),
		}

	default:
		return StageOutcome{Action: OutcomeNone}
	}
}

func isValidImplementDeliverable(postTask Task) bool {
	if postTask.OpenPRCount != 1 || postTask.PRNumber <= 0 || postTask.PRIsDraft {
		return false
	}
	if postTask.Stage != StageImplement && postTask.Stage != StageVerify {
		return false
	}
	if postTask.BlockReason == "" {
		return true
	}
	// When labels have not yet been transitioned from stage:implement -> stage:verify,
	// Scan's consistency check reports "does not require implementation work" for a healthy PR.
	if postTask.Stage == StageImplement && strings.Contains(postTask.BlockReason, "does not require implementation work") {
		return true
	}
	// A freshly pushed rework commit may still carry historical max review rounds on GitHub.
	if strings.Contains(postTask.BlockReason, "reached max review rounds") {
		return true
	}
	return false
}

func formatDualReworkLimitReason(reviewRounds, reworkAttempts, maxRounds int) string {
	if reviewRounds >= maxRounds {
		return fmt.Sprintf("reached max review rounds (%d/%d)", reviewRounds, maxRounds)
	}
	return fmt.Sprintf("reached max rework attempts (%d/%d)", reworkAttempts, maxRounds)
}

func shortOID(oid string) string {
	oid = strings.TrimSpace(oid)
	if len(oid) > 8 {
		return oid[:8]
	}
	if oid == "" {
		return "(unknown)"
	}
	return oid
}

const (
	transientNoProgressStartupWindow = 15 * time.Second
	transientMarkerWindow            = 45 * time.Second
)

var transientLogMarkers = []string{
	"unexpected eof",
	"connection reset",
	"broken pipe",
	"tls handshake",
	"i/o timeout",
	"temporary failure",
	"502 bad gateway",
	"503 service unavailable",
	"504 gateway timeout",
	"http 502",
	"http 503",
	"http 504",
	"status 502",
	"status 503",
	"status 504",
	"error 502",
	"error 503",
	"error 504",
	"eligibility check failed",
	"dial tcp",
	"http2: client connection lost",
}

// IsTransientStartupFailure reports whether a worker error looks like an immediate
// transport/startup failure eligible for bounded auto-retry rather than a deterministic failure.
func IsTransientStartupFailure(kind WorkKind, elapsed time.Duration, err error, logs *LogBuffer) bool {
	if kind == WorkVerifyCloseout || err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	errLower := strings.ToLower(err.Error())
	if strings.Contains(errLower, "timed out") ||
		strings.Contains(errLower, "stalled") ||
		strings.Contains(errLower, "deadline exceeded") {
		return false
	}

	var attemptLines []string
	if logs != nil {
		all := logs.Lines()
		startIdx := 0
		for i := len(all) - 1; i >= 0; i-- {
			if strings.HasPrefix(all[i], "─── [") {
				startIdx = i + 1
				break
			}
		}
		attemptLines = all[startIdx:]
	}

	hasTransientMarker := containsTransientMarker(errLower, true)
	if !hasTransientMarker && len(attemptLines) > 0 {
		tailStart := len(attemptLines) - 15
		if tailStart < 0 {
			tailStart = 0
		}
		for _, line := range attemptLines[tailStart:] {
			if strings.HasPrefix(line, "Spawning ") {
				continue
			}
			if containsTransientMarker(strings.ToLower(line), false) {
				hasTransientMarker = true
				break
			}
		}
	}
	if hasTransientMarker && elapsed < transientMarkerWindow {
		return true
	}

	if elapsed < transientNoProgressStartupWindow && !hasWorkerToolProgress(logs, attemptLines) {
		return true
	}
	return false
}

func containsTransientMarker(lower string, allowBareHTTPStatus bool) bool {
	if hasStandaloneToken(lower, "eof") {
		return true
	}
	if allowBareHTTPStatus {
		for _, code := range []string{"502", "503", "504"} {
			if hasStandaloneToken(lower, code) {
				return true
			}
		}
	}
	for _, marker := range transientLogMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func hasStandaloneToken(lower, tok string) bool {
	n := len(tok)
	for i := 0; i <= len(lower)-n; i++ {
		if lower[i:i+n] != tok {
			continue
		}
		prevOK := i == 0 || !isAlphaNum(lower[i-1])
		nextOK := i+n == len(lower) || !isAlphaNum(lower[i+n])
		if prevOK && nextOK {
			return true
		}
	}
	return false
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func hasWorkerToolProgress(logs *LogBuffer, attemptLines []string) bool {
	if logs != nil && len(logs.Subagents()) > 0 {
		return true
	}
	for _, line := range attemptLines {
		s := stripLogTimestamp(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(s, "[tool] "),
			strings.HasPrefix(s, "[cmd] "),
			strings.HasPrefix(s, "[subagent] "),
			strings.HasPrefix(s, "[ok] "),
			strings.HasPrefix(s, "$ "),
			strings.HasPrefix(s, "edit "),
			strings.HasPrefix(s, "read "),
			strings.HasPrefix(s, "search "):
			return true
		}
	}
	return false
}

func stripLogTimestamp(s string) string {
	if len(s) >= 11 && s[0] == '[' && s[3] == ':' && s[6] == ':' && s[9] == ']' && s[10] == ' ' {
		return s[11:]
	}
	return s
}
