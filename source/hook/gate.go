package hook

import (
	"encoding/json"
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
	Cwd            string    `json:"cwd,omitempty"`
	TranscriptPath string    `json:"transcriptPath,omitempty"`
	ToolCall       *ToolCall `json:"toolCall"`
	ClaudeFormat   bool      `json:"-"`
}

// UnmarshalJSON supports both Antigravity (`toolCall` + `transcriptPath`)
// and Claude Code (`tool_name` + `tool_input` + `transcript_path`) PreToolUse payloads.
func (p *Payload) UnmarshalJSON(data []byte) error {
	type alias struct {
		Cwd                 string         `json:"cwd"`
		TranscriptPath      string         `json:"transcriptPath"`
		TranscriptPathSnake string         `json:"transcript_path"`
		HookEventName       string         `json:"hook_event_name"`
		ToolCall            *ToolCall      `json:"toolCall"`
		ToolName            string         `json:"tool_name"`
		ToolInput           map[string]any `json:"tool_input"`
	}
	var aux alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	p.Cwd = aux.Cwd
	p.TranscriptPath = aux.TranscriptPath
	if p.TranscriptPath == "" {
		p.TranscriptPath = aux.TranscriptPathSnake
	}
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
		"checkout":    true,
		"switch":      true,
		"reset":       true,
		"restore":     true,
		"clean":       true,
		"commit":      true,
		"merge":       true,
		"rebase":      true,
		"cherry-pick": true,
		"stash":       true,
		"apply":       true,
		"am":          true,
		"pull":        true,
		"rm":          true,
		"mv":          true,
	}

	// Common value-taking flags whose values (e.g. "-h" / "--help") must not be mistaken for help queries.
	commonValueFlags = map[string]bool{
		"-t":          true,
		"--title":     true,
		"-b":          true,
		"--body":      true,
		"-F":          true,
		"--body-file": true,
		"-l":          true,
		"--label":     true,
		"-B":          true,
		"--base":      true,
		"-H":          true,
		"--head":      true,
		"-R":          true,
		"--repo":      true,
		"--hostname":  true,
		"--status":    true,
		"--since":     true,
		"--comment":   true,
		"--out":       true,
		"--workspace": true,
		"-m":          true,
		"--message":   true,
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
		if DetectRole(payload) == RoleReviewReadonly {
			return Deny("Read-only review worker (readonly mode) is forbidden from calling " + payload.ToolCall.Name + " to modify or create workspace files.")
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

	// Fast Path: skip splitting, tokenizing, transcript I/O, and config I/O for ordinary commands.
	lowerCmd := strings.ToLower(commandLine)
	if !strings.Contains(lowerCmd, "gh") &&
		!strings.Contains(lowerCmd, "andon") &&
		!strings.Contains(lowerCmd, "git") {
		return Allow()
	}

	var (
		exemptLoaded    bool
		exempt          ExemptLabels
		roleLoaded      bool
		role            Role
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
	getRole := func() Role {
		if !roleLoaded {
			roleLoaded = true
			role = DetectRole(payload)
		}
		return role
	}

	segments := splitCommandSegments(commandLine)
	for _, seg := range segments {
		tokens := tokenizeSegment(seg)
		if len(tokens) == 0 || isHelpQuery(tokens) {
			continue
		}

		cmd := commandBaseName(tokens[0])

		// 1. Role-based checks for andon commands and coordinator force-close confirmation (deny takes precedence over force_ask)
		if cmd == "andon" {
			sub1, sub2 := extractTwoSubcommands(tokens, nil)
			if sub1 == "pr" && sub2 == "close" {
				if r := getRole(); r != RoleCoordinator {
					return Deny("Sub-worker (" + string(r) + ") is forbidden from calling `andon pr close`; hand off merge/closeout to the coordinator.")
				}
				if hasForceCloseFlag(tokens) {
					if pendingForceAsk == nil {
						d := ForceAsk("Detected --force overriding review and CI gates; explicit human confirmation is required.")
						pendingForceAsk = &d
					}
				}
				continue
			}
			if sub1 == "pr" && sub2 == "merge" {
				if r := getRole(); r != RoleCoordinator {
					return Deny("Sub-worker (" + string(r) + ") is forbidden from calling `andon pr merge`; hand off PR merge to the coordinator.")
				}
				continue
			}
			if sub1 == "pr" && sub2 == "create" {
				if r := getRole(); r == RoleReviewIsolated || r == RoleReviewReadonly {
					return Deny("Review worker (" + string(r) + ") is forbidden from calling `andon pr create`.")
				}
				continue
			}
			if sub1 == "task" && (sub2 == "implement" || sub2 == "review") {
				if r := getRole(); r != RoleCoordinator {
					return Deny("Sub-worker (" + string(r) + ") is forbidden from calling `andon task " + sub2 + "` to recursively spawn task packets; hand off to the coordinator.")
				}
				continue
			}
			if sub1 == "worktree" && sub2 == "setup" {
				if getRole() == RoleReviewReadonly {
					return Deny("Read-only review worker (readonly mode) is forbidden from calling `andon worktree setup` to mutate workspace directories.")
				}
				continue
			}
			continue
		}

		// 2. Read-only review worker (readonly) cannot run mutating git subcommands
		if cmd == "git" {
			gitSub1, _ := extractTwoSubcommands(tokens, gitValueFlags)
			if readonlyDeniedGitSubcmds[gitSub1] {
				if getRole() == RoleReviewReadonly {
					return Deny("Read-only review worker (readonly mode) is forbidden from running `git " + gitSub1 + "` to mutate or switch the workspace; use read-only commands (`git fetch` / `git diff` / `git show`).")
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
			return Deny("Direct `gh issue create` is forbidden; use `andon issue create --title <title> --body-file <path>` (validates contract and syncs board).")
		}

		// 4. Block body-mutating raw `gh issue edit`; enforce `andon issue update`
		if ghSub1 == "issue" && ghSub2 == "edit" {
			if hasBodyEditFlag(tokens) {
				return Deny("Direct body editing via `gh issue edit` is forbidden; use `andon issue update <issue#> --body-file <path>` (validates contract).")
			}
			continue
		}

		// 5. Block raw `gh pr create` (except exempt labels); enforce `andon pr create`
		if ghSub1 == "pr" && ghSub2 == "create" {
			if hasExemptLabel(tokens, getExempt().PR) {
				continue
			}
			return Deny("Direct `gh pr create` is forbidden; use `andon pr create --title <title> --body-file <path>` (validates contract and targets configured branch).")
		}

		// 6. Block raw `gh pr merge`; enforce `andon pr close` / `andon pr merge`
		if ghSub1 == "pr" && ghSub2 == "merge" {
			return Deny("Direct `gh pr merge` is forbidden; use `andon pr close <issue#> <pr#>` for task PRs, or `andon pr merge <pr#>` for non-issue PRs.")
		}

		// 7. Block `gh pr checkout` for read-only review workers
		if ghSub1 == "pr" && ghSub2 == "checkout" {
			if getRole() == RoleReviewReadonly {
				return Deny("Read-only review worker (readonly mode) is forbidden from calling `gh pr checkout`; use `gh pr diff` / `git diff` / `git show` for read-only inspection.")
			}
		}

		// 8. Block `gh pr review` for implement workers to prevent single-account self-approval bypass
		if ghSub1 == "pr" && ghSub2 == "review" {
			if getRole() == RoleImplement {
				return Deny("Implement worker is forbidden from calling `gh pr review` to self-review its own PR; hand off to the coordinator for independent review.")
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

func hasBodyEditFlag(tokens []string) bool {
	for _, tok := range tokens {
		if tok == "--" {
			break
		}
		if tok == "--body" ||
			tok == "-b" ||
			tok == "--body-file" ||
			tok == "-F" ||
			strings.HasPrefix(tok, "--body=") ||
			strings.HasPrefix(tok, "--body-file=") {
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
