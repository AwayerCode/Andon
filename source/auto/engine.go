package auto

import (
	"bytes"
	"context"
	"encoding/json"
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

// AgentSpec describes the local headless Agent CLI command used to execute coordinator prompts.
type AgentSpec struct {
	Name       string
	Args       []string
	PromptFlag string // optional flag taking prompt as its value (e.g. "-p" for agy); empty passes prompt via stdin
}

// Display returns a concise human-readable command label for the TUI header and dry-run output.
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
		// agy requires `-p <prompt>` as a value flag after other flags (not a boolean stdin flag).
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
	mu          sync.Mutex
	buf         []byte
	logs        *LogBuffer
	parseStream bool
}

func (w *logLineWriter) emitLine(raw string) {
	if w.parseStream {
		for _, formatted := range FormatStreamLogLine(raw) {
			w.logs.Append(formatted)
		}
		return
	}
	w.logs.Append(raw)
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
		w.emitLine(line)
		w.buf = w.buf[idx+1:]
	}
	return len(p), nil
}

func (w *logLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.emitLine(strings.TrimRight(string(w.buf), "\r\n"))
		w.buf = nil
	}
}

// FormatStreamLogLine extracts concise human-readable progress lines from JSONL events
// emitted by `agy --output-format stream-json`, `claude --output-format stream-json`,
// and `codex exec --json`. Non-JSON lines pass through verbatim.
func FormatStreamLogLine(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if !strings.HasPrefix(trimmed, "{") {
		return []string{raw}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return []string{raw}
	}

	// Antigravity (`agy --output-format stream-json`) uses top-level `"event": "init" | "step_update" | "result"`.
	if agyEvent, ok := obj["event"].(string); ok && agyEvent != "" {
		return extractAgyStreamLines(agyEvent, obj)
	}

	evType, _ := obj["type"].(string)
	switch evType {
	case "assistant":
		return extractAssistantStreamLines(obj)
	case "tool_use", "tool_call":
		if line := formatToolCallEvent(obj); line != "" {
			return []string{line}
		}
		return nil
	case "result":
		if isErr, _ := obj["is_error"].(bool); isErr {
			if msg := firstNonEmptyString(obj, "result", "error", "message"); msg != "" {
				return []string{"[error] " + clipLogSnippet(msg, 140)}
			}
		}
		if res := firstNonEmptyString(obj, "result", "text"); res != "" {
			return []string{"[done] " + clipLogSnippet(res, 140)}
		}
		return nil
	case "item.started", "item.completed":
		return extractCodexItemLines(obj)
	case "error":
		if msg := firstNonEmptyString(obj, "message", "error"); msg != "" {
			return []string{"[error] " + clipLogSnippet(msg, 140)}
		}
		return nil
	case "system", "user", "thread.started", "turn.started", "turn.completed":
		return nil
	default:
		if text := firstNonEmptyString(obj, "text", "delta", "message"); text != "" {
			return []string{clipLogSnippet(text, 140)}
		}
		return nil
	}
}

func extractAgyStreamLines(ev string, obj map[string]any) []string {
	switch ev {
	case "init":
		if initObj, ok := obj["init"].(map[string]any); ok {
			if model := firstNonEmptyString(initObj, "model"); model != "" {
				return []string{"[session] model=" + model}
			}
		}
		return nil
	case "step_update":
		su, ok := obj["step_update"].(map[string]any)
		if !ok {
			return nil
		}
		stepType := firstNonEmptyString(su, "step_type")
		state := firstNonEmptyString(su, "state")
		if stepType == "user_input" {
			return nil
		}
		if delta := firstNonEmptyString(su, "text_delta"); delta != "" {
			return []string{"[agent] " + clipLogSnippet(delta, 140)}
		}
		if toolName := firstNonEmptyString(su, "tool_name", "name"); toolName != "" {
			if state == "" || state == "ACTIVE" || state == "RUNNING" {
				summary := firstNonEmptyString(su, "command", "CommandLine", "path", "Path", "summary")
				if summary != "" {
					return []string{fmt.Sprintf("[tool] %s: %s", toolName, clipLogSnippet(summary, 110))}
				}
				return []string{"[tool] " + toolName}
			}
			return nil
		}
		if stepType != "" && stepType != "agent_response" && (state == "ACTIVE" || state == "DONE") {
			return []string{fmt.Sprintf("[step] %s (%s)", stepType, strings.ToLower(state))}
		}
		return nil
	case "result":
		if resObj, ok := obj["result"].(map[string]any); ok {
			status := firstNonEmptyString(resObj, "status")
			resp := firstNonEmptyString(resObj, "response", "error")
			if resp != "" {
				return []string{fmt.Sprintf("[done] %s: %s", status, clipLogSnippet(resp, 120))}
			}
			if status != "" {
				return []string{"[done] " + status}
			}
		}
		return nil
	default:
		return nil
	}
}

func extractAssistantStreamLines(obj map[string]any) []string {
	msg, _ := obj["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	if len(content) == 0 {
		if text := firstNonEmptyString(obj, "text", "content"); text != "" {
			return []string{"[agent] " + clipLogSnippet(text, 140)}
		}
		return nil
	}
	var out []string
	for _, block := range content {
		m, ok := block.(map[string]any)
		if !ok {
			continue
		}
		bType, _ := m["type"].(string)
		switch bType {
		case "tool_use":
			if line := formatToolCallEvent(m); line != "" {
				out = append(out, line)
			}
		case "text":
			if text, _ := m["text"].(string); strings.TrimSpace(text) != "" {
				out = append(out, "[agent] "+clipLogSnippet(text, 140))
			}
		}
	}
	return out
}

func formatToolCallEvent(m map[string]any) string {
	name := firstNonEmptyString(m, "name", "tool_name")
	if name == "" {
		return ""
	}
	var input map[string]any
	if v, ok := m["input"].(map[string]any); ok {
		input = v
	} else if v, ok := m["args"].(map[string]any); ok {
		input = v
	}
	summary := firstNonEmptyString(input, "CommandLine", "command", "Path", "file_path", "path", "description", "Prompt", "prompt", "query")
	if summary != "" {
		return fmt.Sprintf("[tool] %s: %s", name, clipLogSnippet(summary, 110))
	}
	return "[tool] " + name
}

func extractCodexItemLines(obj map[string]any) []string {
	item, ok := obj["item"].(map[string]any)
	if !ok {
		return nil
	}
	// Antigravity (`agy --output-format stream-json`) uses top-level `"event": "init" | "step_update" | "result"`.
	if agyEvent, ok := obj["event"].(string); ok && agyEvent != "" {
		return extractAgyStreamLines(agyEvent, obj)
	}

	evType, _ := obj["type"].(string)
	iType, _ := item["type"].(string)
	switch iType {
	case "command_execution":
		if evType == "item.started" {
			if cmd := firstNonEmptyString(item, "command"); cmd != "" {
				return []string{"[cmd] " + clipLogSnippet(cmd, 120)}
			}
		}
		return nil
	case "agent_message":
		if text := firstNonEmptyString(item, "text"); text != "" {
			return []string{"[agent] " + clipLogSnippet(text, 140)}
		}
		return nil
	case "reasoning":
		if text := firstNonEmptyString(item, "text"); text != "" {
			return []string{"[think] " + clipLogSnippet(text, 120)}
		}
		return nil
	}
	return nil
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func clipLogSnippet(s string, maxChars int) string {
	clean := strings.Join(strings.Fields(s), " ")
	runes := []rune(clean)
	if len(runes) <= maxChars {
		return clean
	}
	return string(runes[:maxChars-1]) + "…"
}

// BuildCoordinatorPrompt constructs the prompt handed to the Coordinator Agent
// so it executes the exact same `andon-manage` workflow as in manual mode.
// Its header (`# Coordinate Issue #<N>`) keeps PreToolUse role detection at `coordinator`.
func BuildCoordinatorPrompt(cfg *shared.Config, item BoardItem, autoClose bool) (string, error) {
	manageSkill, err := shared.ReadRoleSkill(cfg.RepoRoot, "manage")
	if err != nil {
		return "", fmt.Errorf("[andon-auto] %w", err)
	}

	var stageInstruction string
	switch item.Stage {
	case StageImplement:
		stageInstruction = fmt.Sprintf("- Execute ONLY the `implement` stage for Issue #%d: run `andon task implement %d`, dispatch an isolated implement sub-agent in an external worktree, verify tests/builds, and open a ready (non-draft) PR targeting `%s` via `andon pr create`. Stop and exit cleanly as soon as the PR is opened — the Andon board will schedule the independent `review` stage using its configured review model.", item.IssueNumber, item.IssueNumber, cfg.PR.TargetBranch)
	case StageFix:
		stageInstruction = fmt.Sprintf("- Execute ONLY the `fix` stage for Issue #%d / PR #%d: resolve all `REQUEST_CHANGES` blockers or failing CI checks in an isolated external worktree, verify tests/builds, and push new commit(s) to branch `%s`. Stop and exit cleanly once pushed — the Andon board will schedule incremental re-review.", item.IssueNumber, item.PRNumber, item.PRHeadRef)
	case StageReview:
		stageInstruction = fmt.Sprintf("- Execute ONLY the `review` stage for Issue #%d / PR #%d: run `andon task review %d %d` and dispatch an independent review sub-agent to post a HEAD-bound structured `APPROVE` or `REQUEST_CHANGES` verdict via `gh pr review`. Do not merge the PR yourself; stop and exit cleanly once the verdict is posted.", item.IssueNumber, item.PRNumber, item.IssueNumber, item.PRNumber)
	default:
		stageInstruction = "- Drive this Issue through the standard Andon pipeline using `andon task implement`, sub-agent isolation, `andon task review`, and `andon pr close`."
	}

	closeInstruction := "- Leave final merge/closeout (`andon pr close`) for human confirmation once the PR has a HEAD-bound structured `APPROVE` review and all CI checks are green."
	if autoClose {
		closeInstruction = "- Final merge/closeout (`andon pr close`) will be executed automatically by the Andon board once the PR has a HEAD-bound structured `APPROVE` review and all CI checks are green."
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
		"- Read `AGENTS.md` at the repository root and follow the standard Andon pipeline.",
		stageInstruction,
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
		if item.PRHeadRef != "" && cfg != nil && cfg.RepoRoot != "" {
			RemoveWorktreeForBranch(ctx, cfg.RepoRoot, item.PRHeadRef)
		}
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
		effectiveAgent := agent
		if effectiveAgent.Name == "" {
			return fmt.Errorf("no headless coordinator agent configured (set auto.default.agent in andon.yaml or pass --agent)")
		}
		logs.Append(fmt.Sprintf("Preparing coordinator directive for Issue #%d (stage: %s)...", item.IssueNumber, item.Stage))
		prompt, err := BuildCoordinatorPrompt(cfg, item, autoClose)
		if err != nil {
			logs.Append("ERROR: " + err.Error())
			return err
		}
		return runAgentProcess(ctx, cfg.RepoRoot, effectiveAgent, prompt, logs)

	default:
		return fmt.Errorf("issue #%d in stage %q cannot be dispatched", item.IssueNumber, item.Stage)
	}
}

func runAgentProcess(ctx context.Context, dir string, agent AgentSpec, prompt string, logs *LogBuffer) error {
	logs.Append(fmt.Sprintf("Spawning coordinator (%s) in %s", agent.Display(), dir))
	cmdArgs := append([]string(nil), agent.Args...)
	if agent.PromptFlag != "" {
		cmdArgs = append(cmdArgs, agent.PromptFlag, prompt)
	}
	cmd := exec.CommandContext(ctx, agent.Name, cmdArgs...)
	cmd.Dir = dir
	if agent.PromptFlag == "" {
		cmd.Stdin = strings.NewReader(prompt)
	}
	configureAgentCmd(cmd)

	lw := &logLineWriter{logs: logs, parseStream: true}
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
