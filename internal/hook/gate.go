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

// Payload represents the JSON object passed on stdin by Antigravity PreToolUse hooks.
type Payload struct {
	Cwd            string    `json:"cwd,omitempty"`
	TranscriptPath string    `json:"transcriptPath,omitempty"`
	ToolCall       *ToolCall `json:"toolCall"`
}

// UnmarshalJSON supports both camelCase ("transcriptPath") and snake_case ("transcript_path").
func (p *Payload) UnmarshalJSON(data []byte) error {
	type alias struct {
		Cwd                 string    `json:"cwd"`
		TranscriptPath      string    `json:"transcriptPath"`
		TranscriptPathSnake string    `json:"transcript_path"`
		ToolCall            *ToolCall `json:"toolCall"`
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
		"clean":       true,
		"commit":      true,
		"merge":       true,
		"rebase":      true,
		"cherry-pick": true,
		"stash":       true,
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
	if payload.ToolCall.Name == "edit_file" || payload.ToolCall.Name == "write_file" {
		if DetectRole(payload) == RoleReviewReadonly {
			return Deny("只读审查 Worker（readonly 模式）禁止调用 " + payload.ToolCall.Name + " 修改或新增工作区文件，避免污染工作区。")
		}
		return Allow()
	}
	if payload.ToolCall.Name != "" && payload.ToolCall.Name != "run_command" {
		return Allow()
	}

	commandLine, ok := payload.ToolCall.Args["CommandLine"].(string)
	if !ok || strings.TrimSpace(commandLine) == "" {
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

		// 1. 分角色拦截 andon 越权操作，以及主协调者 andon pr close --force 人工确认（deny 优先于 force_ask）
		if cmd == "andon" {
			sub1, sub2 := extractTwoSubcommands(tokens, nil)
			if sub1 == "pr" && sub2 == "close" {
				if r := getRole(); r != RoleCoordinator {
					return Deny("子 Worker（" + string(r) + "）禁止调用 andon pr close 自行合并收口，请交由主协调者执行。")
				}
				if hasForceCloseFlag(tokens) {
					if pendingForceAsk == nil {
						d := ForceAsk("检测到 --force 强行跳过验收与 CI 门禁收口，需由人工显式确认。")
						pendingForceAsk = &d
					}
				}
				continue
			}
			if sub1 == "pr" && sub2 == "merge" {
				if r := getRole(); r != RoleCoordinator {
					return Deny("子 Worker（" + string(r) + "）禁止调用 andon pr merge 自行合并 PR，请交由主协调者执行。")
				}
				continue
			}
			if sub1 == "pr" && sub2 == "create" {
				if r := getRole(); r == RoleReviewIsolated || r == RoleReviewReadonly {
					return Deny("审查 Worker（" + string(r) + "）禁止调用 andon pr create 创建 PR。")
				}
				continue
			}
			if sub1 == "task" && (sub2 == "implement" || sub2 == "review") {
				if r := getRole(); r != RoleCoordinator {
					return Deny("子 Worker（" + string(r) + "）禁止调用 andon task " + sub2 + " 递归生成子任务包，请交由主协调者执行。")
				}
				continue
			}
			if sub1 == "worktree" && sub2 == "setup" {
				if getRole() == RoleReviewReadonly {
					return Deny("只读审查 Worker（readonly 模式）禁止调用 andon worktree setup 修改工作区目录。")
				}
				continue
			}
			continue
		}

		// 2. 只读审查 Worker（readonly）禁止写 git 命令污染工作区
		if cmd == "git" {
			gitSub1, _ := extractTwoSubcommands(tokens, gitValueFlags)
			if readonlyDeniedGitSubcmds[gitSub1] {
				if getRole() == RoleReviewReadonly {
					return Deny("只读审查 Worker（readonly 模式）禁止执行 git " + gitSub1 + " 修改或切换工作区，请仅使用只读命令（git fetch / git diff / git show）。")
				}
			}
			continue
		}

		if cmd != "gh" {
			continue
		}
		ghSub1, ghSub2 := extractTwoSubcommands(tokens, ghValueFlags)

		// 3. 拦截裸调 gh issue create（豁免标签除外），强制走 andon issue create
		if ghSub1 == "issue" && ghSub2 == "create" {
			if hasExemptLabel(tokens, getExempt().Issue) {
				continue
			}
			return Deny("禁止直接调用 gh issue create；请统一使用 `andon issue create --title <title> --body-file <path>`（自动校验契约并同步纳入看板）。")
		}

		// 4. 拦截修改正文的裸调 gh issue edit，强制走 andon issue update
		if ghSub1 == "issue" && ghSub2 == "edit" {
			if hasBodyEditFlag(tokens) {
				return Deny("禁止直接通过 gh issue edit 修改正文；请统一使用 `andon issue update <issue#> --body-file <path>`（自动校验契约）。")
			}
			continue
		}

		// 5. 拦截裸调 gh pr create（豁免标签放行），强制走 andon pr create
		if ghSub1 == "pr" && ghSub2 == "create" {
			if hasExemptLabel(tokens, getExempt().PR) {
				continue
			}
			return Deny("禁止直接调用 gh pr create；请统一使用 `andon pr create --title <title> --body-file <path>`（自动校验契约并指向目标分支）。")
		}

		// 6. 拦截裸调 gh pr merge，确保收口必经 andon pr close / merge
		if ghSub1 == "pr" && ghSub2 == "merge" {
			return Deny("禁止直接调用 gh pr merge；任务收口请使用 `andon pr close <issue#> <pr#>`，无关联 Issue 的非任务合并请使用 `andon pr merge <pr#>`。")
		}

		// 7. 只读审查 Worker 禁止 gh pr checkout 切换分支污染工作区
		if ghSub1 == "pr" && ghSub2 == "checkout" {
			if getRole() == RoleReviewReadonly {
				return Deny("只读审查 Worker（readonly 模式）禁止调用 gh pr checkout 切换分支，请使用 gh pr diff / git diff / git show 只读审查。")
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

	// 跳过开头的环境变量赋值，如 FOO=1 gh issue create ...
	idx := 0
	for idx < len(tokens) && envAssignRe.MatchString(tokens[idx]) {
		idx++
	}
	// 跳过 PowerShell 调用运算符 &，如 & "C:\Program Files\GitHub CLI\gh.exe" ...
	if idx < len(tokens) && tokens[idx] == "&" {
		idx++
	}
	return tokens[idx:]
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
