package pipeline

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const maxLogBufferLines = 1000

var uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// SubagentRef identifies a sub-agent conversation spawned by a worker.
type SubagentRef struct {
	ConversationID string
	Role           string
}

// LogBuffer stores a bounded, thread-safe stream of worker log lines
// along with any sub-agent conversations spawned during execution.
type LogBuffer struct {
	mu           sync.Mutex
	lines        []string
	subagents    []SubagentRef
	lastActivity atomic.Int64
}

// TouchActivity records that the worker or an active sub-agent produced activity right now.
func (l *LogBuffer) TouchActivity() {
	if l == nil {
		return
	}
	l.lastActivity.Store(time.Now().UnixNano())
}

// LastActivity returns the timestamp of the most recent recorded activity,
// or the zero time if no activity has been recorded yet.
func (l *LogBuffer) LastActivity() time.Time {
	if l == nil {
		return time.Time{}
	}
	ns := l.lastActivity.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// Append adds a line to the ring buffer, keeping at most maxLogBufferLines entries.
func (l *LogBuffer) Append(line string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	trimmed := strings.TrimRight(line, "\r\n")
	if len(l.lines) >= maxLogBufferLines {
		l.lines = append(l.lines[1:], trimmed)
	} else {
		l.lines = append(l.lines, trimmed)
	}
	l.mu.Unlock()
	l.TouchActivity()
}

// Lines returns an immutable snapshot copy of all buffered lines.
func (l *LogBuffer) Lines() []string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.lines))
	copy(out, l.lines)
	return out
}

// AddSubagent records a spawned sub-agent conversation ID and optional role.
func (l *LogBuffer) AddSubagent(convID, role string) {
	if l == nil {
		return
	}
	convID = strings.TrimSpace(convID)
	role = strings.TrimSpace(role)
	if convID == "" {
		return
	}
	l.mu.Lock()
	for i := range l.subagents {
		if l.subagents[i].ConversationID == convID {
			if role != "" {
				l.subagents[i].Role = role
			}
			l.mu.Unlock()
			l.TouchActivity()
			return
		}
	}
	l.subagents = append(l.subagents, SubagentRef{ConversationID: convID, Role: role})
	l.mu.Unlock()
	l.TouchActivity()
}

// LatestSubagent returns the most recently recorded sub-agent reference, if any.
func (l *LogBuffer) LatestSubagent() (SubagentRef, bool) {
	if l == nil {
		return SubagentRef{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.subagents) == 0 {
		return SubagentRef{}, false
	}
	return l.subagents[len(l.subagents)-1], true
}

// Subagents returns a snapshot copy of all tracked sub-agent references.
func (l *LogBuffer) Subagents() []SubagentRef {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]SubagentRef, len(l.subagents))
	copy(out, l.subagents)
	return out
}

// ClearSubagents resets tracked sub-agent references when transitioning to a new stage.
func (l *LogBuffer) ClearSubagents() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.subagents = nil
}

type logLineWriter struct {
	mu          sync.Mutex
	buf         []byte
	logs        *LogBuffer
	parseStream bool
	deltaBuf    strings.Builder
	lastSubRole string
	nowFn       func() time.Time
}

func (w *logLineWriter) timestamp() string {
	now := time.Now()
	if w.nowFn != nil {
		now = w.nowFn()
	}
	return now.Format("15:04:05")
}

func (w *logLineWriter) appendTimestamped(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	w.logs.Append(fmt.Sprintf("[%s] %s", w.timestamp(), line))
}

func (w *logLineWriter) flushDelta() {
	if w.deltaBuf.Len() == 0 {
		return
	}
	raw := w.deltaBuf.String()
	w.deltaBuf.Reset()
	for _, part := range strings.Split(raw, "\n") {
		clean := strings.TrimSpace(strings.TrimRight(part, "\r"))
		if clean != "" {
			w.appendTimestamped("[agent] " + clipLogSnippet(clean, 140))
		}
	}
}

func (w *logLineWriter) emitLine(raw string) {
	if !w.parseStream {
		w.logs.Append(raw)
		return
	}

	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}

	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			if agyEv, ok := obj["event"].(string); ok && agyEv == "step_update" {
				if su, ok := obj["step_update"].(map[string]any); ok {
					stepType := firstNonEmptyString(su, "step_type")
					state := firstNonEmptyString(su, "state")
					if stepType == "agent_response" {
						if delta, _ := su["text_delta"].(string); delta != "" {
							w.deltaBuf.WriteString(delta)
							s := w.deltaBuf.String()
							if idx := strings.LastIndexByte(s, '\n'); idx >= 0 {
								complete := s[:idx]
								rem := s[idx+1:]
								w.deltaBuf.Reset()
								w.deltaBuf.WriteString(rem)
								for _, line := range strings.Split(complete, "\n") {
									clean := strings.TrimSpace(strings.TrimRight(line, "\r"))
									if clean != "" {
										w.appendTimestamped("[agent] " + clipLogSnippet(clean, 140))
									}
								}
							}
						}
						if state == "DONE" || state == "COMPLETED" {
							w.flushDelta()
						}
						return
					}

					w.trackAgySubagent(su)
				}
			}
		}
	}

	w.flushDelta()
	for _, formatted := range FormatStreamLogLine(raw) {
		w.appendTimestamped(formatted)
	}
}

func (w *logLineWriter) trackAgySubagent(su map[string]any) {
	toolName := firstNonEmptyString(su, "tool_name", "name")
	if toolName != "invoke_subagent" {
		return
	}
	state, _ := su["state"].(string)
	if state == "ERROR" || state == "FAILED" {
		return
	}
	toolInfo, _ := su["tool_info"].(map[string]any)
	params, _ := toolInfo["parameters"].(map[string]any)
	if role := firstNonEmptyString(params, "Role", "role"); role != "" {
		w.lastSubRole = role
	}
	output := firstNonEmptyString(toolInfo, "output", "result")
	if convID := uuidPattern.FindString(output); convID != "" {
		w.logs.AddSubagent(convID, w.lastSubRole)
		w.lastSubRole = ""
	}
}

func (w *logLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) > 0 && w.logs != nil {
		// Renew liveness on any raw stdout/stderr bytes, including partial non-newline bursts.
		w.logs.TouchActivity()
	}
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
	w.flushDelta()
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
	case "user":
		return extractClaudeUserToolError(obj)
	case "system", "thread.started", "turn.started", "turn.completed":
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
			toolInfo, _ := su["tool_info"].(map[string]any)
			params, _ := toolInfo["parameters"].(map[string]any)

			if state == "" || state == "ACTIVE" || state == "RUNNING" {
				return []string{formatAgyToolStart(toolName, params, su)}
			}
			if state == "DONE" || state == "COMPLETED" || state == "ERROR" || state == "FAILED" {
				return formatAgyToolDone(toolName, state, su, toolInfo)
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
			meta := formatAgyResultMeta(resObj)
			prefix := "[done]"
			if status != "" {
				prefix += " " + status
			}
			if meta != "" {
				prefix += " " + meta
			}
			if resp != "" {
				return []string{fmt.Sprintf("%s: %s", prefix, clipLogSnippet(resp, 120))}
			}
			if status != "" || meta != "" {
				return []string{prefix}
			}
		}
		return nil
	default:
		return nil
	}
}

func formatAgyToolStart(toolName string, params, su map[string]any) string {
	switch toolName {
	case "run_command":
		if cmd := firstNonEmptyString(params, "CommandLine", "command"); cmd != "" {
			return "$ " + clipLogSnippet(cmd, 120)
		}
	case "edit_file", "write_file", "replace_file_content", "multi_replace_file_content", "write_to_file":
		if p := firstNonEmptyString(params, "Path", "TargetFile", "path", "file_path"); p != "" {
			return "edit " + shortLogPath(p)
		}
	case "read_file", "view_file":
		if p := firstNonEmptyString(params, "Path", "AbsolutePath", "path", "file_path"); p != "" {
			return "read " + shortLogPath(p)
		}
	case "grep_search", "find_by_name", "search_web":
		if q := firstNonEmptyString(params, "Query", "Pattern", "query", "pattern"); q != "" {
			return fmt.Sprintf("search %q", clipLogSnippet(q, 80))
		}
	case "invoke_subagent":
		if role := firstNonEmptyString(params, "Role", "role"); role != "" {
			return fmt.Sprintf("[subagent] spawning %s...", role)
		}
		return "[subagent] spawning..."
	}

	if summary := firstNonEmptyString(params, "CommandLine", "command", "Path", "path", "Role", "Query", "description"); summary != "" {
		return fmt.Sprintf("[tool] %s: %s", toolName, clipLogSnippet(summary, 110))
	}
	if summary := firstNonEmptyString(su, "command", "CommandLine", "path", "Path", "summary"); summary != "" {
		return fmt.Sprintf("[tool] %s: %s", toolName, clipLogSnippet(summary, 110))
	}
	return "[tool] " + toolName
}

func formatAgyToolDone(toolName, state string, su, toolInfo map[string]any) []string {
	isErr := state == "ERROR" || state == "FAILED"
	durSuffix := formatDurationSuffix(su)
	output := firstNonEmptyString(toolInfo, "output", "stderr", "error")

	if toolName == "invoke_subagent" && !isErr {
		if convID := uuidPattern.FindString(output); convID != "" {
			return []string{fmt.Sprintf("[subagent] active (%s)%s", convID[:8], durSuffix)}
		}
	}

	if toolName == "run_command" || isErr {
		var out []string
		for _, line := range trailingNonEmptyLines(output, 3) {
			out = append(out, "| "+clipLogSnippet(line, 120))
		}
		if isErr {
			out = append(out, fmt.Sprintf("[error] %s failed%s", toolName, durSuffix))
		} else if durSuffix != "" || len(out) > 0 {
			out = append(out, fmt.Sprintf("[ok] %s%s", toolName, durSuffix))
		}
		return out
	}
	return nil
}

func formatAgyResultMeta(resObj map[string]any) string {
	var parts []string
	if dur, ok := resObj["duration_seconds"].(float64); ok && dur > 0 {
		parts = append(parts, formatSecondsCompact(dur))
	}
	if usage, ok := resObj["usage"].(map[string]any); ok {
		if tok, ok := usage["total_tokens"].(float64); ok && tok > 0 {
			if tok >= 1000 {
				parts = append(parts, fmt.Sprintf("%.1fk tok", tok/1000))
			} else {
				parts = append(parts, fmt.Sprintf("%.0f tok", tok))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, " · ") + ")"
}

func formatDurationSuffix(su map[string]any) string {
	if dur, ok := su["duration_seconds"].(float64); ok && dur > 0 {
		return " (" + formatSecondsCompact(dur) + ")"
	}
	return ""
}

func formatSecondsCompact(sec float64) string {
	if sec < 1 {
		return fmt.Sprintf("%.2fs", sec)
	}
	return fmt.Sprintf("%.1fs", sec)
}

func trailingNonEmptyLines(s string, maxLines int) []string {
	if strings.TrimSpace(s) == "" || maxLines <= 0 {
		return nil
	}
	var nonEmpty []string
	for _, l := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(strings.TrimRight(l, "\r"))
		if trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) > maxLines {
		nonEmpty = nonEmpty[len(nonEmpty)-maxLines:]
	}
	return nonEmpty
}

func shortLogPath(p string) string {
	p = strings.Trim(strings.TrimSpace(p), `"`)
	if p == "" {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(p), "/")
	if len(parts) <= 3 {
		return strings.Join(parts, "/")
	}
	return "…/" + strings.Join(parts[len(parts)-3:], "/")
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

func extractClaudeUserToolError(obj map[string]any) []string {
	msg, _ := obj["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	var out []string
	for _, block := range content {
		m, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if bType, _ := m["type"].(string); bType == "tool_result" {
			if isErr, _ := m["is_error"].(bool); isErr {
				if text := firstNonEmptyString(m, "content", "text"); text != "" {
					out = append(out, "[error] "+clipLogSnippet(text, 140))
				}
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

	evType, _ := obj["type"].(string)
	iType, _ := item["type"].(string)
	switch iType {
	case "command_execution":
		if evType == "item.started" {
			if cmd := firstNonEmptyString(item, "command"); cmd != "" {
				return []string{"[cmd] " + clipLogSnippet(cmd, 120)}
			}
		}
		if evType == "item.completed" {
			var out []string
			output := firstNonEmptyString(item, "aggregated_output", "output")
			for _, line := range trailingNonEmptyLines(output, 3) {
				out = append(out, "| "+clipLogSnippet(line, 120))
			}
			if exitCode, ok := item["exit_code"].(float64); ok && int(exitCode) != 0 {
				out = append(out, fmt.Sprintf("[error] exit code %d", int(exitCode)))
			}
			return out
		}
		return nil
	case "file_change":
		if p := firstNonEmptyString(item, "path", "file_path"); p != "" {
			return []string{"edit " + shortLogPath(p)}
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
	case "error":
		if msg := firstNonEmptyString(item, "message", "error"); msg != "" {
			return []string{"[error] " + clipLogSnippet(msg, 140)}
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

func subagentTranscriptLogsDir(brainRoot, convID string) (string, bool) {
	convID = strings.TrimSpace(convID)
	if convID == "" || filepath.Base(convID) != convID {
		return "", false
	}
	if brainRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		brainRoot = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	}
	return filepath.Join(brainRoot, convID, ".system_generated", "logs"), true
}

// SubagentTranscriptActivity returns the latest modification time and combined size
// of a sub-agent's transcript files so the idle watchdog recognizes active sub-agent work.
func SubagentTranscriptActivity(brainRoot, convID string) (modTime time.Time, size int64, ok bool) {
	logsDir, valid := subagentTranscriptLogsDir(brainRoot, convID)
	if !valid {
		return time.Time{}, 0, false
	}
	for _, name := range []string{"transcript.jsonl", "transcript_full.jsonl"} {
		info, err := os.Stat(filepath.Join(logsDir, name))
		if err != nil {
			continue
		}
		ok = true
		size += info.Size()
		if info.ModTime().After(modTime) {
			modTime = info.ModTime()
		}
	}
	return modTime, size, ok
}

// ReadSubagentTranscriptTail performs a read-only tail of an Antigravity sub-agent's
// transcript.jsonl and extracts the latest PLANNER_RESPONSE tool call summaries.
// When brainRoot is empty, it defaults to ~/.gemini/antigravity-cli/brain.
func ReadSubagentTranscriptTail(brainRoot, convID string, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	logsDir, valid := subagentTranscriptLogsDir(brainRoot, convID)
	if !valid {
		return nil
	}
	path := filepath.Join(logsDir, "transcript.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	const tailWindowBytes = 64 * 1024
	if info, err := f.Stat(); err == nil && info.Size() > tailWindowBytes {
		if _, err := f.Seek(info.Size()-tailWindowBytes, io.SeekStart); err == nil {
			// Discard partial first line after seeking into the middle of the file.
			r := bufio.NewReader(f)
			_, _ = r.ReadBytes('\n')
			return parseTranscriptTailLines(r, maxLines)
		}
	}
	return parseTranscriptTailLines(f, maxLines)
}

func parseTranscriptTailLines(r io.Reader, maxLines int) []string {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var all []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		if typ, _ := obj["type"].(string); typ != "PLANNER_RESPONSE" {
			continue
		}
		toolCalls, _ := obj["tool_calls"].([]any)
		for _, tc := range toolCalls {
			m, ok := tc.(map[string]any)
			if !ok {
				continue
			}
			if formatted := formatTranscriptToolCall(m); formatted != "" {
				all = append(all, formatted)
			}
		}
	}
	if len(all) > maxLines {
		all = all[len(all)-maxLines:]
	}
	return all
}

func formatTranscriptToolCall(m map[string]any) string {
	name := firstNonEmptyString(m, "name", "tool_name")
	if name == "" {
		return ""
	}
	args, _ := m["args"].(map[string]any)
	unquote := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			var decoded string
			if err := json.Unmarshal([]byte(s), &decoded); err == nil {
				return decoded
			}
			return strings.Trim(s, `"`)
		}
		return s
	}

	switch name {
	case "run_command":
		if cmd := unquote(firstNonEmptyString(args, "CommandLine", "command")); cmd != "" {
			return "↳ $ " + clipLogSnippet(cmd, 110)
		}
	case "edit_file", "write_file", "replace_file_content", "multi_replace_file_content":
		if p := unquote(firstNonEmptyString(args, "Path", "TargetFile", "path")); p != "" {
			return "↳ edit " + shortLogPath(p)
		}
	case "read_file", "view_file":
		if p := unquote(firstNonEmptyString(args, "Path", "AbsolutePath", "path")); p != "" {
			return "↳ read " + shortLogPath(p)
		}
	case "grep_search", "find_by_name", "search_web":
		if q := unquote(firstNonEmptyString(args, "Query", "Pattern", "query")); q != "" {
			return fmt.Sprintf("↳ search %q", clipLogSnippet(q, 70))
		}
	}
	if summary := unquote(firstNonEmptyString(args, "CommandLine", "command", "Path", "path", "Role", "Query")); summary != "" {
		return fmt.Sprintf("↳ %s: %s", name, clipLogSnippet(summary, 90))
	}
	return "↳ " + name
}
