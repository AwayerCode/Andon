package hook

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Role represents the inferred execution role of the current agent session.
type Role string

const (
	RoleCoordinator    Role = "coordinator"
	RoleDesign         Role = "design"
	RoleImplement      Role = "implement"
	RoleVerifyIsolated Role = "verify-isolated"
	RoleVerifyReadonly Role = "verify-readonly"
)

type sessionInfo struct {
	role       Role
	boundIssue int
}

const (
	userRequestOpenTag    = "<USER_REQUEST>"
	workspaceModePrefix   = "- Workspace Mode:"
	workspaceModeIsolated = "- Workspace Mode: isolated"
	workspaceModeNewChild = "- Workspace Mode: new-child"

	maxPreambleLines    = 64
	maxPreambleRawLines = 256
	maxPreambleBytes    = 256 * 1024

	maxHeaderLines     = 128
	maxHeaderBytes     = 128 * 1024
	maxVerifyModeLines = 32
	maxVerifyModeBytes = 8 * 1024
)

var (
	designTaskHeaderRe      = regexp.MustCompile(`^# Task: Design Issue #([1-9]\d*)(?:\b|$)`)
	verifyTaskHeaderRe      = regexp.MustCompile(`^# Task: (?:Verify|Review) PR #[1-9]\d*(?:\b|$)`)
	implementTaskHeaderRe   = regexp.MustCompile(`^# Task: Implement Issue #[1-9]\d*(?:\b|$)`)
	messageEnvelopePrefixRe = regexp.MustCompile(`^\[Message\](?:\s+\S+)*\s+content=`)
	taskWorktreeSegmentRe   = regexp.MustCompile(`^issue-[1-9]\d*$`)
)

// DetectRole infers the session role purely from PreToolUse payload metadata
// (transcriptPath initial prompt with cwd fallback), without writing any disk state.
func DetectRole(payload Payload) Role {
	return detectSession(payload).role
}

func detectSession(payload Payload) sessionInfo {
	if tp := strings.TrimSpace(payload.TranscriptPath); tp != "" {
		if info, ok := detectSessionFromTranscript(tp); ok {
			return info
		}
	}
	if role, ok := detectRoleFromCwd(payload.Cwd); ok {
		return sessionInfo{role: role}
	}
	return sessionInfo{role: RoleCoordinator}
}

func detectSessionFromTranscript(transcriptPath string) (sessionInfo, bool) {
	isCompactTranscript := filepath.Base(transcriptPath) == "transcript.jsonl"
	content, truncated, ok := readInitialPrompt(transcriptPath)
	if !ok {
		return sessionInfo{}, false
	}

	// Attempt header classification on the compact prefix first. Only fall back
	// to sibling transcript_full.jsonl when truncation leaves the role or Verify
	// workspace mode unresolved inside the header window.
	info, matched, needsFull := classifyUserInputCompact(content, truncated && isCompactTranscript)
	if needsFull {
		fullPath := filepath.Join(filepath.Dir(transcriptPath), "transcript_full.jsonl")
		if fullContent, _, fullOK := readInitialPrompt(fullPath); fullOK {
			return classifyUserInput(fullContent)
		}
	}
	return info, matched
}

type transcriptLine struct {
	StepIndex       *int            `json:"step_index"`
	Type            string          `json:"type"`
	Content         json.RawMessage `json:"content"`
	Message         json.RawMessage `json:"message"`
	Text            string          `json:"text"`
	TruncatedFields []string        `json:"truncated_fields"`
}

func readInitialPrompt(path string) (content string, truncated bool, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, false
	}
	defer f.Close()

	checkTruncated := filepath.Base(path) == "transcript.jsonl"
	reader := bufio.NewReader(f)
	jsonIndex := 0
	rawLines := 0
	bytesRead := 0
	for jsonIndex < maxPreambleLines && rawLines < maxPreambleRawLines && bytesRead < maxPreambleBytes {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			bytesRead += len(line)
			rawLines++
			if text, trunc, matched, isJSON := parseInitialPromptLine(line, jsonIndex == 0, checkTruncated); isJSON {
				jsonIndex++
				if matched {
					return text, trunc, true
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", false, false
		}
	}
	return "", false, false
}

func hasCandidateEntryType(trimmed []byte, isFirstJSON bool) bool {
	if bytes.Contains(trimmed, []byte("USER")) ||
		bytes.Contains(trimmed, []byte("user")) ||
		bytes.Contains(trimmed, []byte("User")) ||
		bytes.Contains(trimmed, []byte(`\u`)) {
		return true
	}
	if isFirstJSON {
		if bytes.Contains(trimmed, []byte("SYSTEM_MESSAGE")) ||
			bytes.Contains(trimmed, []byte("system_message")) ||
			bytes.Contains(trimmed, []byte("System_Message")) {
			return true
		}
	}
	return false
}

func parseInitialPromptLine(raw []byte, isFirstJSON, checkTruncated bool) (text string, truncated bool, matched bool, isJSON bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false, false, false
	}

	// Support double-escaped JSON lines (a JSON string wrapping a JSON object).
	if trimmed[0] == '"' {
		if len(trimmed) > 4096 && !hasCandidateEntryType(trimmed, isFirstJSON) {
			return "", false, false, true
		}
		var inner string
		if err := json.Unmarshal(trimmed, &inner); err != nil {
			return "", false, false, false
		}
		trimmed = bytes.TrimSpace([]byte(inner))
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return "", false, false, false
		}
	} else if trimmed[0] != '{' {
		return "", false, false, false
	}

	if len(trimmed) > 4096 && trimmed[len(trimmed)-1] == '}' && !hasCandidateEntryType(trimmed, isFirstJSON) {
		return "", false, false, true
	}

	var entry transcriptLine
	if err := json.Unmarshal(trimmed, &entry); err != nil {
		return "", false, false, false
	}

	entryType := strings.ToUpper(strings.TrimSpace(entry.Type))
	isInitialSystem := isFirstJSON &&
		entryType == "SYSTEM_MESSAGE" &&
		(entry.StepIndex == nil || *entry.StepIndex == 0)
	if entryType != "USER_INPUT" && entryType != "USER" && !isInitialSystem {
		return "", false, false, true
	}

	text = extractRawMessageText(entry.Content)
	if text == "" {
		text = extractRawMessageText(entry.Message)
	}
	if text == "" {
		text = entry.Text
	}
	if checkTruncated {
		truncated = hasTruncatedContent(entry.TruncatedFields, text)
	}
	return text, truncated, true, true
}

func extractRawMessageText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err == nil {
			var b strings.Builder
			for _, item := range items {
				if s := extractRawMessageText(item); s != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(s)
				}
			}
			return b.String()
		}
	case '{':
		var obj struct {
			Text    json.RawMessage `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			if len(obj.Text) > 0 {
				if txt := bytes.TrimSpace(obj.Text); len(txt) > 0 && txt[0] == '"' {
					var s string
					if err := json.Unmarshal(txt, &s); err == nil {
						return s
					}
				}
			}
			if len(obj.Content) > 0 {
				if s := extractRawMessageText(obj.Content); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func hasTruncatedContent(fields []string, text string) bool {
	for _, f := range fields {
		if f == "content" || f == "text" {
			return true
		}
	}
	if len(text) > maxHeaderBytes {
		text = text[:maxHeaderBytes]
	}
	return strings.Contains(text, "<truncated ")
}

func classifyUserInput(content string) (sessionInfo, bool) {
	info, matched, _ := classifyUserInputCompact(content, false)
	return info, matched
}

func truncBeforeTaskHeader(rawLine string) bool {
	truncIdx := strings.Index(rawLine, "<truncated ")
	if truncIdx < 0 {
		return false
	}
	taskIdx := strings.Index(rawLine, "# Task:")
	return taskIdx < 0 || truncIdx < taskIdx
}

func classifyUserInputCompact(content string, checkTruncated bool) (info sessionInfo, matched bool, needsFull bool) {
	if content == "" {
		return sessionInfo{}, false, checkTruncated
	}

	// Strictly require line-anchored task headers (allowing an optional leading
	// <USER_REQUEST> tag or [Message] ... content= envelope on the same line)
	// so coordinator conversations that quote task headers inline are never
	// misclassified as sub-workers.
	pos := 0
	lineNum := 0
	sawTruncMarker := false
	exhaustedWindow := false

	for pos < len(content) {
		if lineNum >= maxHeaderLines || pos >= maxHeaderBytes {
			exhaustedWindow = true
			break
		}

		windowLen := len(content) - pos
		if limit := maxHeaderBytes - pos; windowLen > limit {
			windowLen = limit
		}
		window := content[pos : pos+windowLen]

		var rawLine string
		if nl := strings.IndexByte(window, '\n'); nl >= 0 {
			rawLine = window[:nl]
			pos += nl + 1
		} else if pos+windowLen < len(content) {
			rawLine = window
			pos = len(content)
			exhaustedWindow = true
		} else {
			rawLine = window
			pos = len(content)
		}
		lineNum++

		line := strings.TrimSpace(rawLine)
		if line != "" {
			if strings.HasPrefix(line, userRequestOpenTag) {
				line = strings.TrimSpace(strings.TrimPrefix(line, userRequestOpenTag))
			}
			if strings.HasPrefix(line, "[Message]") {
				if loc := messageEnvelopePrefixRe.FindStringIndex(line); loc != nil {
					line = strings.TrimSpace(line[loc[1]:])
				}
			}

			if strings.HasPrefix(line, "# Task:") {
				var matchedInfo sessionInfo
				var isMatch, isVerify bool
				if m := designTaskHeaderRe.FindStringSubmatch(line); m != nil {
					issueNum, _ := strconv.Atoi(m[1])
					matchedInfo = sessionInfo{role: RoleDesign, boundIssue: issueNum}
					isMatch = true
				} else if verifyTaskHeaderRe.MatchString(line) {
					isMatch = true
					isVerify = true
				} else if implementTaskHeaderRe.MatchString(line) {
					matchedInfo = sessionInfo{role: RoleImplement}
					isMatch = true
				}

				if isMatch {
					if isVerify {
						role, modeExplicit, reachedSnapshot, truncInVerify := classifyVerifyWorkspaceModeWindow(content[pos:], checkTruncated)
						matchedInfo = sessionInfo{role: role}
						if checkTruncated && (sawTruncMarker || truncBeforeTaskHeader(rawLine) || (!modeExplicit && (!reachedSnapshot || truncInVerify))) {
							return matchedInfo, true, true
						}
						return matchedInfo, true, false
					}
					if checkTruncated && (sawTruncMarker || truncBeforeTaskHeader(rawLine)) {
						return matchedInfo, true, true
					}
					return matchedInfo, true, false
				}
			}
		}

		if checkTruncated && !sawTruncMarker && strings.Contains(rawLine, "<truncated ") {
			sawTruncMarker = true
		}
	}

	if checkTruncated && (sawTruncMarker || !exhaustedWindow) {
		return sessionInfo{}, false, true
	}
	return sessionInfo{}, false, false
}

func matchesModePrefix(line, prefix string) bool {
	if !strings.HasPrefix(line, prefix) {
		return false
	}
	rest := line[len(prefix):]
	if rest == "" {
		return true
	}
	return rest[0] == ' ' || rest[0] == '\t' || rest[0] == '('
}

func classifyVerifyWorkspaceModeWindow(rest string, checkTruncated bool) (role Role, modeExplicit bool, reachedSnapshot bool, sawTrunc bool) {
	// Least-privilege default: only explicit "isolated" or legacy "new-child"
	// before "## Authoritative Issue Snapshot" elevates to RoleVerifyIsolated;
	// "readonly", legacy "reuse-impl"/"current", or missing mode stays RoleVerifyReadonly.
	pos := 0
	lineNum := 0
	for pos < len(rest) && lineNum < maxVerifyModeLines && pos < maxVerifyModeBytes {
		windowLen := len(rest) - pos
		if limit := maxVerifyModeBytes - pos; windowLen > limit {
			windowLen = limit
		}
		window := rest[pos : pos+windowLen]

		var rawLine string
		if nl := strings.IndexByte(window, '\n'); nl >= 0 {
			rawLine = window[:nl]
			pos += nl + 1
		} else {
			rawLine = window
			pos = len(rest)
		}
		lineNum++

		line := strings.TrimSpace(rawLine)
		if line == "## Authoritative Issue Snapshot" {
			return RoleVerifyReadonly, false, true, false
		}
		if strings.HasPrefix(line, workspaceModePrefix) {
			if matchesModePrefix(line, workspaceModeIsolated) || matchesModePrefix(line, workspaceModeNewChild) {
				return RoleVerifyIsolated, true, false, false
			}
			if checkTruncated && strings.Contains(line, "<truncated ") {
				return RoleVerifyReadonly, false, false, true
			}
			return RoleVerifyReadonly, true, false, false
		}
		if checkTruncated && strings.Contains(line, "<truncated ") {
			return RoleVerifyReadonly, false, false, true
		}
	}
	return RoleVerifyReadonly, false, false, false
}

func buildSegmentRoot(normalized string, parts []string, idx int) string {
	wtRoot := strings.Join(parts[:idx+1], "/")
	if strings.HasPrefix(normalized, "/") && !strings.HasPrefix(wtRoot, "/") {
		wtRoot = "/" + wtRoot
	}
	return filepath.FromSlash(wtRoot)
}

func scanExistingGitWorktreeInSegments(normalized string, parts []string) (Role, bool) {
	// Prefer an enclosing `andon-worktrees/issue-<N>` `.git` worktree root first (outermost to innermost)
	// so nested subdirectories like `testdata/issue-1` (even with fixture `.git`) cannot override it.
	for i := 1; i < len(parts); i++ {
		if parts[i-1] == "andon-worktrees" && taskWorktreeSegmentRe.MatchString(parts[i]) {
			if role, ok := classifyExistingGitWorktree(buildSegmentRoot(normalized, parts, i)); ok {
				return role, true
			}
		}
	}
	for i := 0; i < len(parts); i++ {
		if taskWorktreeSegmentRe.MatchString(parts[i]) {
			if role, ok := classifyExistingGitWorktree(buildSegmentRoot(normalized, parts, i)); ok {
				return role, true
			}
		}
	}
	return "", false
}

func detectRoleFromCwd(cwd string) (Role, bool) {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return "", false
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	parts := strings.Split(normalized, "/")

	// 1. Resolve real `.git`-bearing `issue-<N>` worktree roots first (on raw cwd and canonicalized cwd).
	if role, ok := scanExistingGitWorktreeInSegments(normalized, parts); ok {
		return role, true
	}
	osCwd := filepath.FromSlash(normalized)
	if absCwd, err := filepath.Abs(osCwd); err == nil {
		canonNorm := filepath.ToSlash(canonicalizePath(absCwd))
		if canonNorm != "" && canonNorm != normalized {
			canonParts := strings.Split(canonNorm, "/")
			if role, ok := scanExistingGitWorktreeInSegments(canonNorm, canonParts); ok {
				return role, true
			}
		}
	}

	// 2. Synthetic `.git`-less fallback ONLY when directly under `andon-worktrees/issue-<N>`,
	// so ordinary repository subdirectories like `/repo/docs/issue-1` stay RoleCoordinator.
	for i := len(parts) - 1; i >= 1; i-- {
		if parts[i-1] == "andon-worktrees" && taskWorktreeSegmentRe.MatchString(parts[i]) {
			return RoleImplement, true
		}
	}
	return "", false
}

// classifyExistingGitWorktree inspects `<wtRoot>/.git` (regular `gitdir:` file or `.git/` directory)
// with zero subprocesses after canonicalizing `wtRoot` so symlinked CWDs + relative `gitdir:` paths
// resolve accurately. Returns (_, false) only when `<wtRoot>/.git` does not exist; once `.git` exists
// on disk, fails closed to RoleVerifyReadonly unless HEAD is positively read as `ref: <non-empty>`.
func classifyExistingGitWorktree(wtRoot string) (Role, bool) {
	if wtRoot == "" {
		return "", false
	}
	if absRoot, err := filepath.Abs(wtRoot); err == nil {
		wtRoot = absRoot
	}
	canonRoot := canonicalizePath(wtRoot)
	gitEntry := filepath.Join(canonRoot, ".git")
	if _, lstatErr := os.Lstat(gitEntry); errors.Is(lstatErr, os.ErrNotExist) {
		return "", false
	}

	info, err := os.Stat(gitEntry)
	if err != nil {
		return RoleVerifyReadonly, true
	}
	gitDir := gitEntry
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return RoleVerifyReadonly, true
		}
		raw, err := os.ReadFile(gitEntry)
		if err != nil {
			return RoleVerifyReadonly, true
		}
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "gitdir:") {
			return RoleVerifyReadonly, true
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if gitDir == "" {
			return RoleVerifyReadonly, true
		}
		gitDir = filepath.FromSlash(gitDir)
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(canonRoot, gitDir)
		}
		gitDir = canonicalizePath(gitDir)
	}
	headRaw, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return RoleVerifyReadonly, true
	}
	headLine := strings.TrimSpace(string(headRaw))
	if strings.HasPrefix(headLine, "ref:") && strings.TrimSpace(strings.TrimPrefix(headLine, "ref:")) != "" {
		return RoleImplement, true
	}
	return RoleVerifyReadonly, true
}
