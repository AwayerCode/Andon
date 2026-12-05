package hook

import (
	"bufio"
	"bytes"
	"encoding/json"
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
)

var (
	designTaskHeaderRe      = regexp.MustCompile(`^# Task: Design Issue #([1-9]\d*)(?:\b|$)`)
	verifyTaskHeaderRe      = regexp.MustCompile(`^# Task: (?:Verify|Review) PR #[1-9]\d*(?:\b|$)`)
	implementTaskHeaderRe   = regexp.MustCompile(`^# Task: Implement Issue #[1-9]\d*(?:\b|$)`)
	messageEnvelopePrefixRe = regexp.MustCompile(`^\[Message\](?:\s+\S+)*\s+content=`)
	verifyWorktreeSegmentRe = regexp.MustCompile(`^issue-[1-9]\d*-pr-[1-9]\d*-(?:verify|review)(?:-r[1-9]\d*)?$`)
	implWorktreeSegmentRe   = regexp.MustCompile(`^issue-[1-9]\d*-impl$`)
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
	content, truncated, ok := readInitialPrompt(transcriptPath)
	if !ok {
		return sessionInfo{}, false
	}
	// Compact transcript.jsonl may truncate the middle of long worker prompts
	// (cutting out "- Workspace Mode: ..." or the task header itself). When
	// truncated, always prefer the sibling transcript_full.jsonl before falling
	// back to the truncated content.
	if truncated && filepath.Base(transcriptPath) == "transcript.jsonl" {
		fullPath := filepath.Join(filepath.Dir(transcriptPath), "transcript_full.jsonl")
		if fullContent, _, fullOK := readInitialPrompt(fullPath); fullOK {
			return classifyUserInput(fullContent)
		}
	}
	return classifyUserInput(content)
}

type transcriptLine struct {
	StepIndex       *int     `json:"step_index"`
	Type            string   `json:"type"`
	Content         any      `json:"content"`
	Message         any      `json:"message"`
	Text            string   `json:"text"`
	TruncatedFields []string `json:"truncated_fields"`
}

func readInitialPrompt(path string) (content string, truncated bool, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, false
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	jsonIndex := 0
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if entry, parsed := parseTranscriptEntry(line); parsed {
				entryType := strings.ToUpper(strings.TrimSpace(entry.Type))
				isFirstJSON := jsonIndex == 0
				jsonIndex++

				isInitialSystem := isFirstJSON &&
					entryType == "SYSTEM_MESSAGE" &&
					(entry.StepIndex == nil || *entry.StepIndex == 0)
				if entryType == "USER_INPUT" || entryType == "USER" || isInitialSystem {
					text := extractEntryText(entry.Content)
					if text == "" {
						text = extractEntryText(entry.Message)
					}
					if text == "" {
						text = entry.Text
					}
					return text, hasTruncatedContent(entry.TruncatedFields, text), true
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

func parseTranscriptEntry(raw []byte) (transcriptLine, bool) {
	var zero transcriptLine
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return zero, false
	}

	// Support double-escaped JSON lines (a JSON string wrapping a JSON object).
	if trimmed[0] == '"' {
		var inner string
		if err := json.Unmarshal(trimmed, &inner); err != nil {
			return zero, false
		}
		trimmed = bytes.TrimSpace([]byte(inner))
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return zero, false
		}
	} else if trimmed[0] != '{' {
		return zero, false
	}

	var entry transcriptLine
	if err := json.Unmarshal(trimmed, &entry); err != nil {
		return zero, false
	}
	return entry, true
}

func extractEntryText(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []any:
		var b strings.Builder
		for _, item := range val {
			if s := extractEntryText(item); s != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(s)
			}
		}
		return b.String()
	case map[string]any:
		if s, ok := val["text"].(string); ok {
			return s
		}
		if c, ok := val["content"]; ok {
			if s := extractEntryText(c); s != "" {
				return s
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
	return strings.Contains(text, "<truncated ")
}

func classifyUserInput(content string) (sessionInfo, bool) {
	if content == "" {
		return sessionInfo{}, false
	}

	// Strictly require line-anchored task headers (allowing an optional leading
	// <USER_REQUEST> tag or [Message] ... content= envelope on the same line)
	// so coordinator conversations that quote task headers inline are never
	// misclassified as sub-workers.
	lines := strings.Split(content, "\n")
	for i, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, userRequestOpenTag) {
			line = strings.TrimSpace(strings.TrimPrefix(line, userRequestOpenTag))
		}
		if loc := messageEnvelopePrefixRe.FindStringIndex(line); loc != nil {
			line = strings.TrimSpace(line[loc[1]:])
		}
		if m := designTaskHeaderRe.FindStringSubmatch(line); m != nil {
			issueNum, _ := strconv.Atoi(m[1])
			return sessionInfo{role: RoleDesign, boundIssue: issueNum}, true
		}
		if verifyTaskHeaderRe.MatchString(line) {
			return sessionInfo{role: classifyVerifyWorkspaceMode(lines[i+1:])}, true
		}
		if implementTaskHeaderRe.MatchString(line) {
			return sessionInfo{role: RoleImplement}, true
		}
	}
	return sessionInfo{}, false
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

func classifyVerifyWorkspaceMode(lines []string) Role {
	// Least-privilege default: only explicit "isolated" or legacy "new-child"
	// before "## Authoritative Issue Snapshot" elevates to RoleVerifyIsolated;
	// "readonly", legacy "reuse-impl"/"current", or missing mode stays RoleVerifyReadonly.
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "## Authoritative Issue Snapshot" {
			break
		}
		if strings.HasPrefix(line, workspaceModePrefix) {
			if matchesModePrefix(line, workspaceModeIsolated) || matchesModePrefix(line, workspaceModeNewChild) {
				return RoleVerifyIsolated
			}
			return RoleVerifyReadonly
		}
	}
	return RoleVerifyReadonly
}

func detectRoleFromCwd(cwd string) (Role, bool) {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return "", false
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	parts := strings.Split(normalized, "/")

	// Check verify/review worktree naming first, then implement worktree naming.
	for i := len(parts) - 1; i >= 0; i-- {
		if verifyWorktreeSegmentRe.MatchString(parts[i]) {
			return RoleVerifyIsolated, true
		}
	}
	for i := len(parts) - 1; i >= 0; i-- {
		if implWorktreeSegmentRe.MatchString(parts[i]) {
			return RoleImplement, true
		}
	}
	return "", false
}
