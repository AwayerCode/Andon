package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// ToolCall represents the tool invocation payload inside Antigravity PreToolUse input.
type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// Payload represents the JSON object passed on stdin by PreToolUse hooks
// (supports both Antigravity and Claude Code wire formats).
type Payload struct {
	Cwd          string    `json:"cwd,omitempty"`
	ToolCall     *ToolCall `json:"toolCall"`
	ClaudeFormat bool      `json:"-"`
}

// UnmarshalJSON supports both Antigravity (`toolCall`) and Claude Code
// (`tool_name` + `tool_input`) PreToolUse payloads.
func (p *Payload) UnmarshalJSON(data []byte) error {
	type alias struct {
		Cwd           string         `json:"cwd"`
		HookEventName string         `json:"hook_event_name"`
		ToolCall      *ToolCall      `json:"toolCall"`
		ToolName      string         `json:"tool_name"`
		ToolInput     map[string]any `json:"tool_input"`
	}
	var aux alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	p.Cwd = aux.Cwd
	p.ToolCall = aux.ToolCall
	p.ClaudeFormat = aux.ToolCall == nil && (strings.TrimSpace(aux.ToolName) != "" || strings.TrimSpace(aux.HookEventName) != "" || aux.ToolInput != nil)
	if p.ToolCall == nil && strings.TrimSpace(aux.ToolName) != "" {
		p.ToolCall = &ToolCall{
			Name: aux.ToolName,
			Args: aux.ToolInput,
		}
	}
	return nil
}

// Decision is the single-line JSON response printed to stdout by the PreToolUse hook.
type Decision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// ExemptLabels holds the configured exempt label lists for Issue and PR creation.
type ExemptLabels struct {
	Issue []string
	PR    []string
}

var (
	// DefaultIssueExemptLabels is used as fallback if andon.yaml cannot be read.
	DefaultIssueExemptLabels = []string{"agent:meta", "exempt:trivial"}
	// DefaultPRExemptLabels is used as fallback if andon.yaml cannot be read.
	DefaultPRExemptLabels = []string{"exempt:trivial"}

	// Global value-taking flags that may appear before subcommands.
	ghValueFlags = map[string]bool{
		"-R":         true,
		"--repo":     true,
		"--hostname": true,
	}
	gitValueFlags = map[string]bool{
		"-C":             true,
		"-c":             true,
		"--git-dir":      true,
		"--work-tree":    true,
		"--namespace":    true,
		"--super-prefix": true,
		"--config-env":   true,
	}
	readonlyDeniedGitSubcmds = map[string]bool{
		"add":         true,
		"checkout":    true,
		"switch":      true,
		"reset":       true,
		"restore":     true,
		"clean":       true,
		"commit":      true,
		"merge":       true,
		"rebase":      true,
		"cherry-pick": true,
		"revert":      true,
		"stash":       true,
		"apply":       true,
		"am":          true,
		"pull":        true,
		"push":        true,
		"rm":          true,
		"mv":          true,
	}

	// Common value-taking flags whose values (e.g. "-h" / "--help") must not be mistaken for help queries.
	commonValueFlags = map[string]bool{
		"-t":                true,
		"--title":           true,
		"-b":                true,
		"--body":            true,
		"-F":                true,
		"--body-file":       true,
		"-l":                true,
		"--label":           true,
		"--add-label":       true,
		"--remove-label":    true,
		"--add-assignee":    true,
		"--remove-assignee": true,
		"--add-project":     true,
		"--remove-project":  true,
		"--milestone":       true,
		"-B":                true,
		"--base":            true,
		"-H":                true,
		"--head":            true,
		"-R":                true,
		"--repo":            true,
		"--hostname":        true,
		"--status":          true,
		"--since":           true,
		"--comment":         true,
		"--out":             true,
		"--workspace":       true,
		"--agent":           true,
		"--parallel":        true,
		"--interval":        true,
		"--claim-timeout":   true,
		"--max-rounds":      true,
		"--stage-timeout":   true,
		"--idle-timeout":    true,
		"--to":              true,
		"-m":                true,
		"--message":         true,
	}

	ghIssueEditValueFlags = map[string]bool{
		"-R":                true,
		"--repo":            true,
		"--hostname":        true,
		"-t":                true,
		"--title":           true,
		"-b":                true,
		"--body":            true,
		"-F":                true,
		"--body-file":       true,
		"-m":                true,
		"--milestone":       true,
		"--add-assignee":    true,
		"--remove-assignee": true,
		"--add-label":       true,
		"--remove-label":    true,
		"--add-project":     true,
		"--remove-project":  true,
	}

	loopValueFlags = map[string]bool{
		"--agent":         true,
		"--parallel":      true,
		"--interval":      true,
		"--claim-timeout": true,
		"--max-rounds":    true,
		"--stage-timeout": true,
		"--idle-timeout":  true,
	}

	envAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// DefaultExemptLabels returns a copy of the built-in fallback exempt labels.
func DefaultExemptLabels() ExemptLabels {
	return ExemptLabels{
		Issue: append([]string(nil), DefaultIssueExemptLabels...),
		PR:    append([]string(nil), DefaultPRExemptLabels...),
	}
}

// Allow returns an allow Decision.
func Allow() Decision {
	return Decision{Decision: "allow"}
}

// Deny returns a deny Decision with the given reason.
func Deny(reason string) Decision {
	return Decision{Decision: "deny", Reason: reason}
}

// ForceAsk returns a force_ask Decision with the given reason.
func ForceAsk(reason string) Decision {
	return Decision{Decision: "force_ask", Reason: reason}
}

// Evaluate inspects a PreToolUse payload and returns allow, force_ask, or deny.
// loadExemptLabels is invoked lazily at most once, only when a command matches
// `gh issue create` or `gh pr create`.
func Evaluate(payload Payload, loadExemptLabels func() ExemptLabels) Decision {
	if payload.ToolCall == nil {
		return Allow()
	}
	if isWriteToolName(payload.ToolCall.Name) {
		role := DetectRole(payload)
		if role == RoleDesign || role == RoleVerifyReadonly {
			if !isAllowedReadonlyWriteTarget(payload.Cwd, payload.ToolCall.Args) {
				if role == RoleDesign {
					return Deny("Design role is forbidden from calling " + payload.ToolCall.Name + " to modify or create files inside the repository; only temporary files outside the repository (e.g., under /tmp) are permitted.")
				}
				return Deny("Read-only verify role (" + string(role) + ") is forbidden from calling " + payload.ToolCall.Name + " to modify or create workspace files; only temporary files outside the repository (e.g., under /tmp) are permitted.")
			}
		}
		return Allow()
	}
	if !isShellToolName(payload.ToolCall.Name) {
		return Allow()
	}

	commandLine := extractCommandLine(payload.ToolCall.Args)
	if strings.TrimSpace(commandLine) == "" {
		return Allow()
	}

	// Fast Path: skip splitting, tokenizing, and config I/O for ordinary commands.
	lowerCmd := strings.ToLower(commandLine)
	if !strings.Contains(lowerCmd, "gh") &&
		!strings.Contains(lowerCmd, "andon") &&
		!strings.Contains(lowerCmd, "git") {
		return Allow()
	}

	var (
		exemptLoaded    bool
		exempt          ExemptLabels
		role            = DetectRole(payload)
		pendingForceAsk *Decision
	)
	getExempt := func() ExemptLabels {
		if !exemptLoaded {
			exemptLoaded = true
			if loadExemptLabels != nil {
				exempt = loadExemptLabels()
			} else {
				exempt = DefaultExemptLabels()
			}
		}
		return exempt
	}

	segments := splitCommandSegments(commandLine)
	for _, seg := range segments {
		tokens := tokenizeSegment(seg)
		if len(tokens) == 0 || isHelpQuery(tokens) {
			continue
		}

		cmd := commandBaseName(tokens[0])

		// 1. Role-based checks for andon commands and operator force-close confirmation (deny takes precedence over force_ask)
		if cmd == "andon" {
			sub1, sub2 := extractTwoSubcommands(tokens, nil)
			if sub1 == "pr" && sub2 == "close" {
				if role == RoleDesign || role == RoleImplement {
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon pr close`; PR closeout is reserved for verify (when gates pass) or operator.")
				}
				if hasForceCloseFlag(tokens) {
					if role != RoleOperator {
						return Deny("Role (" + string(role) + ") is forbidden from calling `andon pr close --force`; overriding review and CI gates is reserved for operator.")
					}
					if pendingForceAsk == nil {
						d := ForceAsk("Detected --force overriding review and CI gates; explicit human confirmation is required.")
						pendingForceAsk = &d
					}
				}
				continue
			}
			if sub1 == "pr" && sub2 == "merge" {
				if role != RoleOperator {
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon pr merge`; non-issue PR merges are reserved for operator.")
				}
				continue
			}
			if sub1 == "pr" && sub2 == "create" {
				if role == RoleDesign || role == RoleVerifyIsolated || role == RoleVerifyReadonly {
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon pr create`.")
				}
				continue
			}
			if sub1 == "issue" && (sub2 == "unblock" || sub2 == "recover") {
				if role != RoleOperator {
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon issue " + sub2 + "`; recovery from `status::block` / `status::human` is reserved for operator.")
				}
				continue
			}
			if sub1 == "loop" || sub1 == "auto" {
				if !hasDryRunFlag(tokens) && role != RoleOperator {
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon " + sub1 + "`; only operator may run loops.")
				}
				continue
			}
			if sub1 == "task" && sub2 != "" {
				if role != RoleOperator {
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon task " + sub2 + "`; reserved for operator.")
				}
				continue
			}
			if sub1 == "init" || sub1 == "setup" || sub1 == "clear" || sub1 == "update" || (sub1 == "skill" && sub2 != "") {
				if role != RoleOperator {
					adminCmd := sub1
					if sub1 == "skill" {
						adminCmd = sub1 + " " + sub2
					}
					return Deny("Role (" + string(role) + ") is forbidden from calling `andon " + adminCmd + "`; administrative commands are reserved for operator.")
				}
				continue
			}
			if sub1 == "worktree" && sub2 == "setup" {
				if role == RoleDesign || role == RoleVerifyReadonly {
					return Deny("Read-only role (" + string(role) + ") is forbidden from calling `andon worktree setup` to mutate workspace directories.")
				}
				continue
			}
			continue
		}

		// 2. Read-only roles (design / verify-readonly) cannot run mutating git subcommands
		if cmd == "git" {
			gitSub1, _ := extractTwoSubcommands(tokens, gitValueFlags)
			if readonlyDeniedGitSubcmds[gitSub1] {
				if role == RoleDesign || role == RoleVerifyReadonly {
					return Deny("Read-only role (" + string(role) + ") is forbidden from running `git " + gitSub1 + "` to mutate or switch the workspace; use read-only commands (`git fetch` / `git diff` / `git show`).")
				}
			}
			continue
		}

		if cmd != "gh" {
			continue
		}
		ghSub1, ghSub2 := extractTwoSubcommands(tokens, ghValueFlags)

		// 3. Block raw `gh issue create` (except exempt labels); enforce `andon issue create`
		if ghSub1 == "issue" && ghSub2 == "create" {
			if hasExemptLabel(tokens, getExempt().Issue) {
				continue
			}
			return Deny("Direct `gh issue create` is forbidden; use `andon issue create --title <title> --body-file <path>` (validates contract and initializes pipeline labels).")
		}

		// 4. Block body-mutating and unauthorized task::*/status::* (plus legacy claim::*/stage::*) label mutations via raw `gh issue edit`
		if ghSub1 == "issue" && ghSub2 == "edit" {
			editInfo := parseGhIssueEdit(tokens)
			if editInfo.hasBodyEdit {
				return Deny("Direct body editing via `gh issue edit` is forbidden; use `andon issue update <issue#> --body-file <path>` (validates contract).")
			}
			if editInfo.touchesPipelineLabels() {
				if reason := checkPipelineLabelEdit(editInfo, role, detectBoundIssue()); reason != "" {
					return Deny(reason)
				}
			}
			continue
		}

		// 5. Block raw `gh pr create` (except exempt labels for operator/implement); enforce `andon pr create`
		if ghSub1 == "pr" && ghSub2 == "create" {
			if role == RoleDesign || role == RoleVerifyIsolated || role == RoleVerifyReadonly {
				return Deny("Role (" + string(role) + ") is forbidden from calling `gh pr create`.")
			}
			if hasExemptLabel(tokens, getExempt().PR) {
				continue
			}
			return Deny("Direct `gh pr create` is forbidden; use `andon pr create --title <title> --body-file <path>` (validates contract and targets configured branch).")
		}

		// 6. Block raw `gh pr merge`; enforce `andon pr close` / `andon pr merge`
		if ghSub1 == "pr" && ghSub2 == "merge" {
			return Deny("Direct `gh pr merge` is forbidden; use `andon pr close <issue#> <pr#>` for task PRs, or `andon pr merge <pr#>` for non-issue PRs.")
		}

		// 7. Block `gh pr checkout` for read-only roles (design / verify-readonly)
		if ghSub1 == "pr" && ghSub2 == "checkout" {
			if role == RoleDesign || role == RoleVerifyReadonly {
				return Deny("Read-only role (" + string(role) + ") is forbidden from calling `gh pr checkout`; use `gh pr diff` / `git diff` / `git show` for read-only inspection.")
			}
		}

		// 8. Block `gh pr review` for design and implement roles
		if ghSub1 == "pr" && ghSub2 == "review" {
			if role == RoleDesign || role == RoleImplement {
				return Deny("Role (" + string(role) + ") is forbidden from calling `gh pr review`; PR review is reserved for independent verify or operator.")
			}
		}
	}

	if pendingForceAsk != nil {
		return *pendingForceAsk
	}

	return Allow()
}

func commandBaseName(token string) string {
	normalized := strings.ReplaceAll(token, "\\", "/")
	if idx := strings.LastIndex(normalized, "/"); idx >= 0 {
		normalized = normalized[idx+1:]
	}
	lower := strings.ToLower(normalized)
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		if strings.HasSuffix(lower, ext) {
			return strings.TrimSuffix(lower, ext)
		}
	}
	return lower
}

func splitCommandSegments(commandLine string) []string {
	runes := []rune(commandLine)
	var segments []string
	var current strings.Builder
	var quote rune
	escape := false

	flush := func() {
		if s := strings.TrimSpace(current.String()); s != "" {
			segments = append(segments, s)
		}
		current.Reset()
	}

	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if escape {
			current.WriteRune(ch)
			escape = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			current.WriteRune(ch)
			escape = true
			continue
		}
		if quote != 0 {
			current.WriteRune(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			current.WriteRune(ch)
			continue
		}
		var next rune
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		if (ch == '&' && next == '&') || (ch == '|' && next == '|') {
			flush()
			i++
			continue
		}
		if ch == ';' || ch == '|' || ch == '\n' || ch == '(' || ch == ')' {
			flush()
			continue
		}
		current.WriteRune(ch)
	}
	flush()
	return segments
}

func isWinPathPrefix(s string) bool {
	if s == "." || s == ".." || strings.HasPrefix(s, "\\") {
		return true
	}
	if len(s) == 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' {
		return true
	}
	return false
}

func isUnquotedEscapeTarget(r rune) bool {
	return unicode.IsSpace(r) || r == '"' || r == '\'' || r == '\\'
}

func tokenizeSegment(segment string) []string {
	runes := []rune(segment)
	var tokens []string
	var current strings.Builder
	var quote rune
	escape := false
	winPath := false

	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if escape {
			current.WriteRune(ch)
			escape = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			if quote == '"' {
				if i+1 < len(runes) {
					next := runes[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
						escape = true
						continue
					}
				}
				current.WriteRune(ch)
				continue
			}
			if !winPath && isWinPathPrefix(current.String()) {
				winPath = true
			}
			if winPath && i+1 < len(runes) && !isUnquotedEscapeTarget(runes[i+1]) {
				current.WriteRune(ch)
				continue
			}
			escape = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				current.WriteRune(ch)
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if unicode.IsSpace(ch) {
			if current.Len() > 0 {
				tokens = append(tokens, current.String())
				current.Reset()
				winPath = false
			}
			continue
		}
		current.WriteRune(ch)
	}
	if current.Len() > 0 {
		tokens = append(tokens, current.String())
	}

	// Skip leading shell wrappers: KEY=VALUE assignments, `env [...]`, `command [-p]`, and PowerShell `&`.
	idx := 0
	for idx < len(tokens) {
		tok := tokens[idx]
		if envAssignRe.MatchString(tok) {
			idx++
			continue
		}
		if tok == "&" {
			idx++
			continue
		}
		base := commandBaseName(tok)
		if base == "env" {
			idx++
			for idx < len(tokens) {
				arg := tokens[idx]
				if arg == "--" {
					idx++
					break
				}
				if arg == "-u" || arg == "-C" || arg == "-S" || arg == "--unset" || arg == "--chdir" {
					if idx+2 > len(tokens) {
						idx = len(tokens)
						break
					}
					idx += 2
					continue
				}
				if strings.HasPrefix(arg, "-") {
					idx++
					continue
				}
				if envAssignRe.MatchString(arg) {
					idx++
					continue
				}
				break
			}
			continue
		}
		if base == "command" {
			// `command -v` / `command -V` inspects PATH without executing the target command.
			next := idx + 1
			isQuery := false
			for next < len(tokens) && strings.HasPrefix(tokens[next], "-") {
				arg := tokens[next]
				if arg == "--" {
					next++
					break
				}
				if strings.ContainsAny(arg[1:], "vV") {
					isQuery = true
					break
				}
				next++
			}
			if isQuery {
				break
			}
			idx = next
			continue
		}
		break
	}
	if idx >= len(tokens) {
		return nil
	}
	return tokens[idx:]
}

func isWriteToolName(name string) bool {
	switch name {
	case "edit_file", "write_file", "Edit", "Write", "MultiEdit", "NotebookEdit":
		return true
	default:
		return false
	}
}

func isShellToolName(name string) bool {
	switch name {
	case "", "run_command", "Bash":
		return true
	default:
		return false
	}
}

func extractCommandLine(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, key := range []string{"CommandLine", "commandLine", "command"} {
		if s, ok := args[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func isHelpQuery(tokens []string) bool {
	if len(tokens) > 1 && tokens[1] == "help" {
		return true
	}
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		if tok == "--help" || tok == "-h" {
			return true
		}
		if !strings.Contains(tok, "=") && commonValueFlags[tok] {
			i++
		}
	}
	return false
}

func extractTwoSubcommands(tokens []string, valueFlags map[string]bool) (string, string) {
	var subs [2]string
	n := 0
	for i := 1; i < len(tokens) && n < 2; i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") && valueFlags[tok] {
				i++
			}
			continue
		}
		subs[n] = tok
		n++
	}
	return subs[0], subs[1]
}

func hasForceCloseFlag(tokens []string) bool {
	force := false
	dryRun := false
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		if tok == "--force" {
			force = true
		} else if strings.HasPrefix(tok, "--force=") {
			if b, err := strconv.ParseBool(strings.TrimPrefix(tok, "--force=")); err == nil {
				force = b
			}
		} else if tok == "--dry-run" {
			dryRun = true
		} else if strings.HasPrefix(tok, "--dry-run=") {
			if b, err := strconv.ParseBool(strings.TrimPrefix(tok, "--dry-run=")); err == nil {
				dryRun = b
			}
		}
	}
	return force && !dryRun
}

func hasDryRunFlag(tokens []string) bool {
	dryRun := false
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		if tok == "--dry-run" {
			dryRun = true
		} else if strings.HasPrefix(tok, "--dry-run=") {
			if b, err := strconv.ParseBool(strings.TrimPrefix(tok, "--dry-run=")); err == nil {
				dryRun = b
			}
		} else if !strings.Contains(tok, "=") && loopValueFlags[tok] {
			i++
		}
	}
	return dryRun
}

type ghIssueEditInfo struct {
	hasBodyEdit   bool
	addedLabels   []string
	removedLabels []string
	targets       []string
}

func (info ghIssueEditInfo) touchesPipelineLabels() bool {
	for _, l := range info.addedLabels {
		if isPipelineLabel(l) {
			return true
		}
	}
	for _, l := range info.removedLabels {
		if isPipelineLabel(l) {
			return true
		}
	}
	return false
}

func isTaskLabel(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "task::")
}

func isStatusLabel(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "status::")
}

func isClaimLabel(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "claim::")
}

func isStageLabel(label string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "stage::")
}

func isPipelineLabel(label string) bool {
	return isTaskLabel(label) || isStatusLabel(label) || isClaimLabel(label) || isStageLabel(label)
}

func appendSplitLabels(dst []string, raw string) []string {
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			dst = append(dst, trimmed)
		}
	}
	return dst
}

func parseGhIssueEdit(tokens []string) ghIssueEditInfo {
	var info ghIssueEditInfo

	// Advance past `gh`, optional global flags, and the two subcommands (`issue`, `edit`).
	startIdx := len(tokens)
	seenSubs := 0
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") && ghValueFlags[tok] {
				i++
			}
			continue
		}
		seenSubs++
		if seenSubs == 2 {
			startIdx = i + 1
			break
		}
	}

	for i := startIdx; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			info.targets = append(info.targets, tokens[i+1:]...)
			break
		}
		switch {
		case tok == "--body" || tok == "-b" || tok == "--body-file" || tok == "-F":
			info.hasBodyEdit = true
			i++
		case strings.HasPrefix(tok, "--body=") || strings.HasPrefix(tok, "--body-file=") ||
			(!strings.HasPrefix(tok, "--") && (strings.HasPrefix(tok, "-b") || strings.HasPrefix(tok, "-F"))):
			info.hasBodyEdit = true
		case tok == "--add-label":
			if i+1 < len(tokens) {
				info.addedLabels = appendSplitLabels(info.addedLabels, tokens[i+1])
			}
			i++
		case strings.HasPrefix(tok, "--add-label="):
			info.addedLabels = appendSplitLabels(info.addedLabels, strings.TrimPrefix(tok, "--add-label="))
		case tok == "--remove-label":
			if i+1 < len(tokens) {
				info.removedLabels = appendSplitLabels(info.removedLabels, tokens[i+1])
			}
			i++
		case strings.HasPrefix(tok, "--remove-label="):
			info.removedLabels = appendSplitLabels(info.removedLabels, strings.TrimPrefix(tok, "--remove-label="))
		case strings.HasPrefix(tok, "-"):
			if !strings.Contains(tok, "=") && ghIssueEditValueFlags[tok] {
				i++
			}
		default:
			info.targets = append(info.targets, tok)
		}
	}

	return info
}

func parseIssueRefNumber(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	s = strings.TrimPrefix(s, "#")
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n, true
	}
	if idx := strings.LastIndex(s, "/issues/"); idx >= 0 {
		rest := s[idx+len("/issues/"):]
		if cut := strings.IndexAny(rest, "/?#"); cut >= 0 {
			rest = rest[:cut]
		}
		if n, err := strconv.Atoi(rest); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func checkPipelineLabelEdit(edit ghIssueEditInfo, role Role, boundIssue int) string {
	if role != RoleDesign {
		if role == RoleOperator {
			return "Direct mutation of `task::*`, `status::*`, or legacy `claim::*`/`stage::*` labels via raw `gh issue edit` is forbidden; use `andon issue create`, `andon issue update`, `andon issue unblock`, `andon issue recover`, `andon pr create`, or `andon pr close`."
		}
		return "Role (" + string(role) + ") is forbidden from mutating `task::*`, `status::*`, or legacy `claim::*`/`stage::*` pipeline labels via raw `gh issue edit`."
	}

	// RoleDesign may only escalate its bound Issue to `status::block` (optionally removing
	// `status::in-progress` and/or `status::todo` without altering `task::*`).
	// Transitional compatibility until #154: also retain legacy `status::human` escalation
	// (optionally removing `status::design` and/or `claim::design`).
	for _, l := range edit.addedLabels {
		if isTaskLabel(l) {
			return "Design role is forbidden from mutating `task::*` labels via raw `gh issue edit`; use `andon issue update <issue#>` or escalate to `status::block`."
		}
		if isStageLabel(l) {
			return "Design role is forbidden from mutating legacy `stage::*` labels via raw `gh issue edit`; use `andon issue update <issue#>` or escalate to `status::block`."
		}
		if isClaimLabel(l) {
			return "Design role is forbidden from adding `claim::*` labels via raw `gh issue edit`."
		}
	}
	for _, l := range edit.removedLabels {
		if isTaskLabel(l) {
			return "Design role is forbidden from mutating `task::*` labels via raw `gh issue edit`."
		}
		if isStageLabel(l) {
			return "Design role is forbidden from mutating legacy `stage::*` labels via raw `gh issue edit`."
		}
	}

	addsBlock := false
	addsHuman := false
	for _, l := range edit.addedLabels {
		if !isStatusLabel(l) {
			continue
		}
		norm := strings.ToLower(strings.TrimSpace(l))
		switch norm {
		case "status::block":
			addsBlock = true
		case "status::human":
			// Transitional compatibility until #154 removes status::human.
			addsHuman = true
		default:
			return "Design role may only add `status::block` via `gh issue edit`; unauthorized `status::*` transition `" + strings.TrimSpace(l) + "` is forbidden."
		}
	}
	if addsBlock && addsHuman {
		return "Design role cannot simultaneously add `status::block` and legacy `status::human` via `gh issue edit`."
	}
	if !addsBlock && !addsHuman {
		return "Design role may only remove `status::in-progress` or `status::todo` when simultaneously adding `status::block`."
	}

	for _, l := range edit.removedLabels {
		if !isStatusLabel(l) && !isClaimLabel(l) {
			continue
		}
		norm := strings.ToLower(strings.TrimSpace(l))
		if addsBlock {
			if norm == "status::block" {
				return "Design role is forbidden from removing `status::block` via `gh issue edit`."
			}
			if norm != "status::in-progress" && norm != "status::todo" {
				return "Design role may only remove `status::in-progress` or `status::todo` when simultaneously escalating to `status::block`."
			}
			continue
		}
		// Transitional legacy `status::human` escalation branch until #154.
		if norm == "status::human" {
			return "Design role is forbidden from removing `status::human` via `gh issue edit`."
		}
		if norm != "status::design" && norm != "claim::design" {
			return "Design role may only remove `status::design` or `claim::design` when simultaneously escalating to `status::human`."
		}
	}

	if boundIssue > 0 {
		targetLabel := "`status::block`"
		if addsHuman {
			targetLabel = "`status::human`"
		}
		if len(edit.targets) != 1 {
			return "Design role may only escalate its single bound Issue #" + strconv.Itoa(boundIssue) + " to " + targetLabel + "."
		}
		targetNum, ok := parseIssueRefNumber(edit.targets[0])
		if !ok || targetNum != boundIssue {
			return "Design role may only escalate its bound Issue #" + strconv.Itoa(boundIssue) + " to " + targetLabel + "."
		}
	}
	return ""
}

func extractWriteTargetPath(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, key := range []string{"Path", "file_path", "notebook_path", "TargetFile", "path", "AbsolutePath"} {
		if s, ok := args[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func isAllowedReadonlyWriteTarget(cwd string, args map[string]any) bool {
	trimmedCwd := strings.TrimSpace(cwd)
	if trimmedCwd == "" {
		return false
	}
	rawPath := extractWriteTargetPath(args)
	if rawPath == "" || !filepath.IsAbs(rawPath) {
		return false
	}

	target := canonicalizePath(rawPath)
	for _, root := range resolveRepoRoots(trimmedCwd) {
		if isPathWithin(target, canonicalizePath(root), true) {
			return false
		}
	}
	return isTempPath(target)
}

func resolveRepoRoots(cwd string) []string {
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return []string{filepath.Clean(cwd)}
	}
	for cur := absCwd; ; {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			roots := []string{cur}
			if mainRoot := findMainWorktreeRoot(cur); mainRoot != "" && mainRoot != cur {
				roots = append(roots, mainRoot)
			}
			return roots
		}
		if info, err := os.Stat(filepath.Join(cur, "andon.yaml")); err == nil && !info.IsDir() {
			return []string{cur}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return []string{absCwd}
}

func findMainWorktreeRoot(dir string) string {
	gitEntry := filepath.Join(dir, ".git")
	info, err := os.Stat(gitEntry)
	if err != nil || info.IsDir() {
		return ""
	}
	raw, err := os.ReadFile(gitEntry)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return ""
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDir == "" {
		return ""
	}
	gitDir = filepath.FromSlash(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	worktreesDir := filepath.Dir(gitDir)
	if strings.EqualFold(filepath.Base(worktreesDir), "worktrees") {
		dotGit := filepath.Dir(worktreesDir)
		if strings.EqualFold(filepath.Base(dotGit), ".git") {
			return filepath.Dir(dotGit)
		}
	}
	return ""
}

func canonicalizePath(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func isPathWithin(target, base string, allowEqual bool) bool {
	if target == "" || base == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return allowEqual
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func isTempPath(canonicalTarget string) bool {
	if tmpDir := strings.TrimSpace(os.TempDir()); tmpDir != "" {
		if absTmp, err := filepath.Abs(tmpDir); err == nil {
			if isPathWithin(canonicalTarget, canonicalizePath(absTmp), false) {
				return true
			}
		}
	}
	if filepath.IsAbs("/tmp") {
		if isPathWithin(canonicalTarget, canonicalizePath("/tmp"), false) {
			return true
		}
	}
	return false
}

func hasExemptLabel(tokens []string, exemptLabels []string) bool {
	if len(exemptLabels) == 0 {
		return false
	}
	exemptSet := make(map[string]struct{}, len(exemptLabels))
	for _, l := range exemptLabels {
		exemptSet[l] = struct{}{}
	}
	matchesList := func(raw string) bool {
		for _, part := range strings.Split(raw, ",") {
			if _, ok := exemptSet[strings.TrimSpace(part)]; ok {
				return true
			}
		}
		return false
	}

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		if tok == "--label" || tok == "-l" {
			if i+1 < len(tokens) && matchesList(tokens[i+1]) {
				return true
			}
			i++
		} else if strings.HasPrefix(tok, "--label=") {
			if matchesList(strings.TrimPrefix(tok, "--label=")) {
				return true
			}
		}
	}
	return false
}
