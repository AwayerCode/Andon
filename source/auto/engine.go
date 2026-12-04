package auto

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	BlockedLabel      = "andon:blocked"
	DefaultMaxRounds  = 3
	DefaultInterval   = 30 * time.Second
	DefaultParallel   = 2
	maxLogBufferLines = 250
)

// Stage describes the live derived engineering stage for an open Issue.
type Stage string

const (
	StageClose     Stage = "close"
	StageReview    Stage = "review"
	StageFix       Stage = "fix"
	StageImplement Stage = "implement"
	StageWaitCI    Stage = "wait-ci"
	StageDraft     Stage = "draft"
	StageBlocked   Stage = "blocked"
	StageInvalid   Stage = "invalid"
)

func stagePriority(s Stage) int {
	switch s {
	case StageClose:
		return 1
	case StageReview:
		return 2
	case StageFix:
		return 3
	case StageImplement:
		return 4
	case StageWaitCI:
		return 5
	case StageDraft:
		return 6
	case StageBlocked:
		return 7
	default:
		return 8
	}
}

// BoardItem represents a single Issue (and optional linked PR) on the live whiteboard.
type BoardItem struct {
	IssueNumber  int      `json:"issueNumber"`
	IssueTitle   string   `json:"issueTitle"`
	IssueURL     string   `json:"issueUrl"`
	Scope        []string `json:"scope,omitempty"`
	PRNumber     int      `json:"prNumber,omitempty"`
	PRTitle      string   `json:"prTitle,omitempty"`
	PRURL        string   `json:"prUrl,omitempty"`
	PRHeadRef    string   `json:"prHeadRef,omitempty"`
	PRHeadOID    string   `json:"prHeadOid,omitempty"`
	Stage        Stage    `json:"stage"`
	Detail       string   `json:"detail,omitempty"`
	CISummary    string   `json:"ciSummary,omitempty"`
	ConflictWith int      `json:"conflictWith,omitempty"`
	ReviewRounds int      `json:"reviewRounds,omitempty"`
}

// IsWriteStage reports whether executing this stage writes commits to a branch.
func (b BoardItem) IsWriteStage() bool {
	return b.Stage == StageImplement || b.Stage == StageFix
}

// Snapshot is a stateless, live point-in-time view derived from GitHub.
type Snapshot struct {
	RefreshedAt  time.Time   `json:"refreshedAt"`
	RepoRoot     string      `json:"repoRoot"`
	TargetBranch string      `json:"targetBranch"`
	Items        []BoardItem `json:"items"`
	Warnings     []string    `json:"warnings,omitempty"`
}

// Scan queries live open Issues and PRs from GitHub and derives deterministic stages and scope conflicts.
func Scan(ctx context.Context, cfg *shared.Config, maxRounds int) (*Snapshot, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config cannot be nil")
	}
	if maxRounds <= 0 {
		maxRounds = DefaultMaxRounds
	}

	var (
		issues []github.IssueSummary
		prs    []github.PRSummary
		issErr error
		prErr  error
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		issues, issErr = github.ListOpenIssues(ctx, cfg)
	}()
	go func() {
		defer wg.Done()
		prs, prErr = github.ListOpenPRs(ctx, cfg)
	}()
	wg.Wait()

	if issErr != nil {
		return nil, fmt.Errorf("failed to list open issues: %w", issErr)
	}
	if prErr != nil {
		return nil, fmt.Errorf("failed to list open PRs: %w", prErr)
	}

	// Map linked PRs by Issue number using PR top YAML `issue` field.
	prsByIssue := make(map[int][]github.PRSummary)
	for _, p := range prs {
		fields, err := shared.ValidateYAMLContract(p.Body, []string{"issue"}, "PR")
		if err != nil {
			continue
		}
		if issueNum, ok := shared.ExtractLinkedIssueNumber(fields); ok {
			prsByIssue[issueNum] = append(prsByIssue[issueNum], p)
		}
	}

	snap := &Snapshot{
		RefreshedAt:  time.Now(),
		RepoRoot:     cfg.RepoRoot,
		TargetBranch: cfg.PR.TargetBranch,
	}
	if len(issues) >= github.ListLimit {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("open issue query reached limit (%d); additional issues may be truncated", github.ListLimit))
	}
	if len(prs) >= github.ListLimit {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("open PR query reached limit (%d); additional PRs may be truncated", github.ListLimit))
	}

	// Track scopes of already-open PRs to flag conflicts with new implementation candidates.
	type scopeOwner struct {
		issueNum int
		scope    []string
	}
	var openPRScopes []scopeOwner

	for _, iss := range issues {
		labels := iss.LabelNames()
		if cfg.IsIssueExempt(labels) {
			continue
		}

		item := BoardItem{
			IssueNumber: iss.Number,
			IssueTitle:  iss.Title,
			IssueURL:    iss.URL,
		}

		if hasLabel(labels, BlockedLabel) {
			item.Stage = StageBlocked
			item.Detail = "labeled " + BlockedLabel
			snap.Items = append(snap.Items, item)
			continue
		}

		fields, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue")
		if err != nil {
			item.Stage = StageInvalid
			item.Detail = err.Error()
			snap.Items = append(snap.Items, item)
			continue
		}
		item.Scope = ExtractScope(fields)

		linkedPRs := prsByIssue[iss.Number]
		switch len(linkedPRs) {
		case 0:
			item.Stage = StageImplement
			item.Detail = "ready to implement"
		case 1:
			p := linkedPRs[0]
			item.PRNumber = p.Number
			item.PRTitle = p.Title
			item.PRURL = p.URL
			item.PRHeadRef = p.HeadRefName
			item.PRHeadOID = p.HeadRefOID
			item.CISummary = github.FormatCIChecksSummary(p.StatusCheckRollup)
			openPRScopes = append(openPRScopes, scopeOwner{issueNum: iss.Number, scope: item.Scope})

			if p.IsDraft {
				item.Stage = StageDraft
				item.Detail = fmt.Sprintf("PR #%d is Draft", p.Number)
				break
			}

			if !cfg.IsPRExempt(p.LabelNames(), p.BaseRefName) {
				if _, prContractErr := shared.ValidateYAMLContract(p.Body, cfg.PR.RequiredKeys, "PR"); prContractErr != nil {
					item.Stage = StageInvalid
					item.Detail = fmt.Sprintf("PR #%d contract invalid: %v", p.Number, prContractErr)
					break
				}
			}

			derivePRStage(&item, p, maxRounds)
		default:
			item.Stage = StageBlocked
			item.Detail = fmt.Sprintf("%d open PRs linked to Issue #%d", len(linkedPRs), iss.Number)
			snap.Warnings = append(snap.Warnings, item.Detail)
		}

		snap.Items = append(snap.Items, item)
	}

	// Sort deterministically by priority then Issue number ascending.
	sort.SliceStable(snap.Items, func(i, j int) bool {
		pi, pj := stagePriority(snap.Items[i].Stage), stagePriority(snap.Items[j].Stage)
		if pi != pj {
			return pi < pj
		}
		return snap.Items[i].IssueNumber < snap.Items[j].IssueNumber
	})

	// Mark static scope conflicts for implement candidates against open PRs and earlier implement items.
	var claimed []scopeOwner
	claimed = append(claimed, openPRScopes...)
	for i := range snap.Items {
		if snap.Items[i].Stage != StageImplement {
			continue
		}
		for _, c := range claimed {
			if c.issueNum != snap.Items[i].IssueNumber && ScopesConflict(snap.Items[i].Scope, c.scope) {
				snap.Items[i].ConflictWith = c.issueNum
				break
			}
		}
		if snap.Items[i].ConflictWith == 0 {
			claimed = append(claimed, scopeOwner{issueNum: snap.Items[i].IssueNumber, scope: snap.Items[i].Scope})
		}
	}

	return snap, nil
}

func derivePRStage(item *BoardItem, p github.PRSummary, maxRounds int) {
	timeline := github.BuildReviewTimeline(p.Reviews, p.Comments)
	rounds := 0
	latestVerdict := ""
	latestCommit := ""
	for _, entry := range timeline {
		if entry.Verdict == "REQUEST_CHANGES" {
			rounds++
		}
		latestVerdict = entry.Verdict
		latestCommit = entry.CommitOID
	}
	item.ReviewRounds = rounds

	approved, _ := github.EvaluateReviewApproval(p.HeadRefOID, p.ReviewDecision, p.Reviews, p.Comments)
	ci := github.EvaluateCIChecks(p.StatusCheckRollup)

	if approved && ci.OK {
		item.Stage = StageClose
		item.Detail = "APPROVE + CI green"
		return
	}

	requestChangesOnHead := latestVerdict == "REQUEST_CHANGES" && (latestCommit == "" || latestCommit == p.HeadRefOID)
	if requestChangesOnHead || len(ci.Failed) > 0 {
		if rounds >= maxRounds {
			item.Stage = StageBlocked
			item.Detail = fmt.Sprintf("reached max review rounds (%d/%d)", rounds, maxRounds)
			return
		}
		item.Stage = StageFix
		if requestChangesOnHead {
			item.Detail = fmt.Sprintf("REQUEST_CHANGES (round %d/%d)", rounds, maxRounds)
		} else {
			item.Detail = ci.Reason
		}
		return
	}

	if len(ci.Pending) > 0 {
		item.Stage = StageWaitCI
		item.Detail = ci.Reason
		return
	}

	item.Stage = StageReview
	if rounds > 0 {
		item.Detail = fmt.Sprintf("ready for incremental re-review (round %d)", rounds+1)
	} else {
		item.Detail = "ready for independent review"
	}
}

func hasLabel(labels []string, target string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), target) {
			return true
		}
	}
	return false
}

// PlanDispatch selects the next batch of items eligible to run right now, enforcing maxParallel
// and deterministic scope disjointness across write stages (implement / fix).
func PlanDispatch(items []BoardItem, activeIssues map[int]bool, activeWriteScopes [][]string, maxParallel int, autoClose bool) []BoardItem {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	slots := maxParallel - len(activeIssues)
	if slots <= 0 {
		return nil
	}

	fixWriteScopes := make([][]string, 0, len(activeWriteScopes))
	fixWriteScopes = append(fixWriteScopes, activeWriteScopes...)

	implementWriteScopes := make([][]string, 0, len(activeWriteScopes))
	implementWriteScopes = append(implementWriteScopes, activeWriteScopes...)

	// Include open PR scopes for items currently in-flight (not StageImplement) to prevent merge conflicts.
	for _, it := range items {
		if it.PRNumber > 0 && it.Stage != StageBlocked && it.Stage != StageInvalid {
			implementWriteScopes = append(implementWriteScopes, it.Scope)
		}
	}

	hasScopeConflict := func(scope []string, scopes [][]string) bool {
		for _, ws := range scopes {
			if ScopesConflict(scope, ws) {
				return true
			}
		}
		return false
	}

	var batch []BoardItem
	for _, it := range items {
		if len(batch) >= slots {
			break
		}
		if activeIssues[it.IssueNumber] {
			continue
		}
		switch it.Stage {
		case StageClose:
			if !autoClose {
				continue
			}
			batch = append(batch, it)
		case StageReview:
			batch = append(batch, it)
		case StageFix:
			if hasScopeConflict(it.Scope, fixWriteScopes) {
				continue
			}
			fixWriteScopes = append(fixWriteScopes, it.Scope)
			implementWriteScopes = append(implementWriteScopes, it.Scope)
			batch = append(batch, it)
		case StageImplement:
			if hasScopeConflict(it.Scope, implementWriteScopes) {
				continue
			}
			fixWriteScopes = append(fixWriteScopes, it.Scope)
			implementWriteScopes = append(implementWriteScopes, it.Scope)
			batch = append(batch, it)
		}
	}
	return batch
}

// AgentSpec describes the local headless Agent CLI command used to execute implement/review packets.
type AgentSpec struct {
	Name string
	Args []string
}

// Display returns a concise human-readable command label for the TUI header.
func (a AgentSpec) Display() string {
	if a.Name == "" {
		return "(none)"
	}
	if len(a.Args) == 0 {
		return a.Name
	}
	return a.Name + " " + strings.Join(a.Args, " ")
}

// ResolveAgent resolves the local headless agent command from --agent, ANDON_AGENT,
// or auto-detection (claude -> codex -> agy).
func ResolveAgent(explicit string, getenv func(string) string, lookPath func(string) (string, error)) (AgentSpec, error) {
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
		parts := splitCommandLine(raw)
		if len(parts) == 0 {
			return AgentSpec{}, fmt.Errorf("invalid --agent command: %q", raw)
		}
		return AgentSpec{Name: parts[0], Args: parts[1:]}, nil
	}

	candidates := []AgentSpec{
		{Name: "claude", Args: []string{"-p", "--dangerously-skip-permissions"}},
		{Name: "codex", Args: []string{"exec", "-"}},
		{Name: "agy", Args: []string{"-p"}},
	}
	for _, c := range candidates {
		if _, err := lookPath(c.Name); err == nil {
			return c, nil
		}
	}
	return AgentSpec{}, fmt.Errorf("no supported headless agent CLI found on PATH (checked: claude, codex, agy); pass --agent \"<cmd>\" or set ANDON_AGENT")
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

// LogBuffer stores a bounded, thread-safe stream of worker log lines for the TUI log viewer.
type LogBuffer struct {
	mu    sync.Mutex
	lines []string
}

// Append adds a line to the ring buffer.
func (l *LogBuffer) Append(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	trimmed := strings.TrimRight(line, "\r\n")
	if len(l.lines) >= maxLogBufferLines {
		l.lines = append(l.lines[1:], trimmed)
	} else {
		l.lines = append(l.lines, trimmed)
	}
}

// Lines returns a snapshot copy of all buffered lines.
func (l *LogBuffer) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.lines))
	copy(out, l.lines)
	return out
}

type logLineWriter struct {
	mu   sync.Mutex
	buf  []byte
	logs *LogBuffer
}

func (w *logLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		idx := bytes.IndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(string(w.buf[:idx]), "\r")
		w.logs.Append(line)
		w.buf = w.buf[idx+1:]
	}
	return len(p), nil
}

func (w *logLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.logs.Append(strings.TrimRight(string(w.buf), "\r\n"))
		w.buf = nil
	}
}

// BuildCoordinatorPrompt constructs the prompt handed to the Coordinator Agent
// so it executes the exact same `andon-manage` workflow as in manual mode.
// Its header (`# Coordinate Issue #<N>`) keeps PreToolUse role detection at `coordinator`.
func BuildCoordinatorPrompt(cfg *shared.Config, item BoardItem, autoClose bool) (string, error) {
	manageSkill, err := shared.ReadRoleSkill(cfg.RepoRoot, "manage")
	if err != nil {
		return "", fmt.Errorf("[andon-auto] %w", err)
	}

	closeInstruction := "- Stop once the PR has a HEAD-bound structured `APPROVE` review and all CI checks are green; leave final merge/closeout (`andon pr close`) for human confirmation."
	if autoClose {
		closeInstruction = "- Once the PR has a HEAD-bound structured `APPROVE` review and all CI checks are green, clean up any isolated worktree and run `andon pr close` to merge and close out."
	}

	lines := []string{
		fmt.Sprintf("# Coordinate Issue #%d", item.IssueNumber),
		"",
		fmt.Sprintf("- Target Issue: #%d (%s)", item.IssueNumber, item.IssueURL),
		fmt.Sprintf("- Issue Title: %s", item.IssueTitle),
		fmt.Sprintf("- Observed Stage: %s (%s)", item.Stage, item.Detail),
	}
	if len(item.Scope) > 0 {
		lines = append(lines, fmt.Sprintf("- Issue Scope: %s", strings.Join(item.Scope, ", ")))
	}
	if item.PRNumber > 0 {
		lines = append(lines, fmt.Sprintf("- Linked PR: #%d (%s, branch: %s, HEAD: %s)", item.PRNumber, item.PRURL, item.PRHeadRef, item.PRHeadOID))
	}
	if item.CISummary != "" {
		lines = append(lines, fmt.Sprintf("- CI Checks Snapshot: %s", item.CISummary))
	}
	lines = append(lines,
		"- Read `AGENTS.md` at the repository root and drive this Issue through the standard Andon pipeline using `andon task implement`, sub-agent isolation, `andon task review`, and `andon pr close` — identical to manual coordination.",
		closeInstruction,
		"- If a sub-agent reports a premise conflict or design blocker, stop and report clearly without forcing a merge.",
		"",
		"---",
		"",
		manageSkill,
		"",
	)
	return strings.Join(lines, "\n"), nil
}

// ExecuteItem dispatches one board item:
//   - StageClose runs `github.ClosePR` directly (deterministic, zero LLM cost).
//   - StageImplement / StageReview / StageFix launches the Coordinator Agent (`andon-manage`)
//     in the repository root so execution topology is 100% identical to manual mode.
func ExecuteItem(ctx context.Context, cfg *shared.Config, agent AgentSpec, item BoardItem, autoClose bool, logs *LogBuffer) error {
	if logs == nil {
		logs = &LogBuffer{}
	}

	switch item.Stage {
	case StageClose:
		logs.Append(fmt.Sprintf("Closing Issue #%d / PR #%d...", item.IssueNumber, item.PRNumber))
		lw := &logLineWriter{logs: logs}
		err := github.ClosePR(ctx, github.ClosePROptions{
			IssueRef: strconv.Itoa(item.IssueNumber),
			PRRef:    strconv.Itoa(item.PRNumber),
			Stdout:   lw,
			Stderr:   lw,
		})
		lw.Flush()
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		logs.Append(fmt.Sprintf("Closed Issue #%d / PR #%d successfully.", item.IssueNumber, item.PRNumber))
		return nil

	case StageImplement, StageReview, StageFix:
		if agent.Name == "" {
			return fmt.Errorf("no headless coordinator agent configured (pass --agent \"<cmd>\")")
		}
		logs.Append(fmt.Sprintf("Preparing coordinator directive for Issue #%d (stage: %s)...", item.IssueNumber, item.Stage))
		prompt, err := BuildCoordinatorPrompt(cfg, item, autoClose)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, cfg.RepoRoot, agent, prompt, logs)

	default:
		return fmt.Errorf("issue #%d in stage %q cannot be dispatched", item.IssueNumber, item.Stage)
	}
}

func runAgentProcess(ctx context.Context, dir string, agent AgentSpec, prompt string, logs *LogBuffer) error {
	logs.Append(fmt.Sprintf("Spawning coordinator (%s) in %s", agent.Display(), dir))
	cmd := exec.CommandContext(ctx, agent.Name, agent.Args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	configureAgentCmd(cmd)

	lw := &logLineWriter{logs: logs}
	cmd.Stdout = lw
	cmd.Stderr = lw

	err := cmd.Run()
	lw.Flush()
	if err != nil {
		logs.Append("EXIT ERROR: " + err.Error())
		return err
	}
	logs.Append("Coordinator exited cleanly (code 0).")
	return nil
}
