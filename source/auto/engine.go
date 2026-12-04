package auto

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/task"
	"github.com/AwayerCode/Andon/source/workspace"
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

	writeScopes := make([][]string, 0, len(activeWriteScopes))
	writeScopes = append(writeScopes, activeWriteScopes...)

	// Include open PR scopes for items currently in-flight (not StageImplement) to prevent merge conflicts.
	for _, it := range items {
		if it.PRNumber > 0 && it.Stage != StageBlocked && it.Stage != StageInvalid {
			writeScopes = append(writeScopes, it.Scope)
		}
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
			batch = append(batch, it)
		case StageImplement:
			conflict := false
			for _, ws := range writeScopes {
				if ScopesConflict(it.Scope, ws) {
					conflict = true
					break
				}
			}
			if conflict {
				continue
			}
			writeScopes = append(writeScopes, it.Scope)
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

// LastLine returns the most recent non-empty log line.
func (l *LogBuffer) LastLine() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(l.lines[i]); s != "" {
			return s
		}
	}
	return ""
}

func worktreeDirFor(repoRoot string, issueNum int, stage Stage) string {
	parent := filepath.Dir(repoRoot)
	base := filepath.Base(repoRoot)
	return filepath.Join(parent, base+"-andon-wt", fmt.Sprintf("issue-%d-%s", issueNum, stage))
}

func removeWorktreeIfExists(ctx context.Context, repoRoot, wtPath string) {
	if wtPath == "" {
		return
	}
	if _, err := os.Stat(wtPath); err != nil {
		return
	}
	_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "remove", "--force", wtPath)
	_, _, _ = shared.RunCommand(ctx, repoRoot, "git", "worktree", "prune")
}

// ExecuteItem runs one full stage transition (close / review / fix / implement) for an item.
func ExecuteItem(ctx context.Context, cfg *shared.Config, agent AgentSpec, item BoardItem, logs *LogBuffer) error {
	if logs == nil {
		logs = &LogBuffer{}
	}

	switch item.Stage {
	case StageClose:
		logs.Append(fmt.Sprintf("Closing Issue #%d / PR #%d...", item.IssueNumber, item.PRNumber))
		removeWorktreeIfExists(ctx, cfg.RepoRoot, worktreeDirFor(cfg.RepoRoot, item.IssueNumber, StageImplement))
		removeWorktreeIfExists(ctx, cfg.RepoRoot, worktreeDirFor(cfg.RepoRoot, item.IssueNumber, StageFix))
		err := github.ClosePR(ctx, github.ClosePROptions{
			IssueRef: strconv.Itoa(item.IssueNumber),
			PRRef:    strconv.Itoa(item.PRNumber),
		})
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		logs.Append(fmt.Sprintf("Closed Issue #%d / PR #%d successfully.", item.IssueNumber, item.PRNumber))
		return nil

	case StageReview:
		if agent.Name == "" {
			return fmt.Errorf("no headless agent configured for review")
		}
		logs.Append(fmt.Sprintf("Building review packet for Issue #%d / PR #%d...", item.IssueNumber, item.PRNumber))
		prompt, err := task.BuildReviewPrompt(ctx, cfg, item.IssueNumber, item.PRNumber, "readonly")
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, cfg.RepoRoot, agent, prompt, logs)

	case StageImplement:
		if agent.Name == "" {
			return fmt.Errorf("no headless agent configured for implement")
		}
		wtPath := worktreeDirFor(cfg.RepoRoot, item.IssueNumber, StageImplement)
		if err := prepareWorktree(ctx, cfg, wtPath, fmt.Sprintf("andon/issue-%d", item.IssueNumber), cfg.PR.TargetBranch, logs); err != nil {
			return err
		}
		logs.Append(fmt.Sprintf("Building implement packet for Issue #%d...", item.IssueNumber))
		prompt, err := task.BuildImplementPrompt(ctx, cfg, item.IssueNumber, true)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		if err := runAgentProcess(ctx, wtPath, agent, prompt, logs); err != nil {
			return err
		}
		removeWorktreeIfExists(ctx, cfg.RepoRoot, wtPath)
		return nil

	case StageFix:
		if agent.Name == "" {
			return fmt.Errorf("no headless agent configured for fix")
		}
		wtPath := worktreeDirFor(cfg.RepoRoot, item.IssueNumber, StageFix)
		if err := prepareWorktree(ctx, cfg, wtPath, item.PRHeadRef, item.PRHeadRef, logs); err != nil {
			return err
		}
		logs.Append(fmt.Sprintf("Building fix packet for Issue #%d / PR #%d...", item.IssueNumber, item.PRNumber))
		prompt, err := task.BuildFixPrompt(ctx, cfg, item.IssueNumber, item.PRNumber)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		if err := runAgentProcess(ctx, wtPath, agent, prompt, logs); err != nil {
			return err
		}
		removeWorktreeIfExists(ctx, cfg.RepoRoot, wtPath)
		return nil

	default:
		return fmt.Errorf("issue #%d in stage %q cannot be dispatched", item.IssueNumber, item.Stage)
	}
}

func prepareWorktree(ctx context.Context, cfg *shared.Config, wtPath, branchName, remoteRef string, logs *LogBuffer) error {
	logs.Append(fmt.Sprintf("Fetching origin/%s...", remoteRef))
	if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "fetch", "origin", remoteRef); err != nil {
		logs.Append("ERROR: " + err.Error())
		return fmt.Errorf("git fetch origin %s failed: %w", remoteRef, err)
	}
	removeWorktreeIfExists(ctx, cfg.RepoRoot, wtPath)
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return fmt.Errorf("failed creating worktree parent dir: %w", err)
	}
	logs.Append(fmt.Sprintf("Creating worktree %s (branch %s)...", wtPath, branchName))
	if _, _, err := shared.RunCommand(ctx, cfg.RepoRoot, "git", "worktree", "add", "-B", branchName, wtPath, "origin/"+remoteRef); err != nil {
		logs.Append("ERROR: " + err.Error())
		return fmt.Errorf("git worktree add failed: %w", err)
	}
	// Run CoW setup inside the child worktree if cloneDirs are configured.
	if len(cfg.Worktree.CloneDirs) > 0 {
		logs.Append("Running CoW dependency setup...")
		_ = workspace.SetupWorktreeDir(ctx, cfg, wtPath, false)
	}
	return nil
}

func runAgentProcess(ctx context.Context, dir string, agent AgentSpec, prompt string, logs *LogBuffer) error {
	logs.Append(fmt.Sprintf("Spawning %s in %s", agent.Display(), dir))
	cmd := exec.CommandContext(ctx, agent.Name, agent.Args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		logs.Append("ERROR: " + err.Error())
		return err
	}

	var pipeWg sync.WaitGroup
	stream := func(r io.Reader) {
		defer pipeWg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			logs.Append(sc.Text())
		}
	}
	pipeWg.Add(2)
	go stream(stdout)
	go stream(stderr)
	pipeWg.Wait()

	if err := cmd.Wait(); err != nil {
		logs.Append("EXIT ERROR: " + err.Error())
		return err
	}
	logs.Append("Runner exited cleanly (code 0).")
	return nil
}
