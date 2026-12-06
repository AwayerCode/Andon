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

const (
	maxLogBufferLines      = 1000
	maxRetainedWriterBufCap = 64 * 1024
)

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
	lines        [maxLogBufferLines]string
	head         int
	count        int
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

// Append adds a line to the circular ring buffer in O(1), keeping at most maxLogBufferLines entries.
func (l *LogBuffer) Append(line string) {
	if l == nil {
		return
	}
	trimmed := strings.TrimRight(line, "\r\n")
	l.mu.Lock()
	if l.count < maxLogBufferLines {
		idx := (l.head + l.count) % maxLogBufferLines
		l.lines[idx] = trimmed
		l.count++
	} else {
		l.lines[l.head] = trimmed
		l.head = (l.head + 1) % maxLogBufferLines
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
	out := make([]string, l.count)
	if l.count == 0 {
		return out
	}
	first := maxLogBufferLines - l.head
	if first >= l.count {
		copy(out, l.lines[l.head:l.head+l.count])
	} else {
		copy(out, l.lines[l.head:])
		copy(out[first:], l.lines[:l.count-first])
	}
	return out
}

// LastNonEmptyLine returns the most recent non-whitespace line in O(1) amortized time
// without allocating a snapshot copy of the ring buffer.
func (l *LogBuffer) LastNonEmptyLine() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := l.count - 1; i >= 0; i-- {
		idx := (l.head + i) % maxLogBufferLines
		if s := strings.TrimSpace(l.lines[idx]); s != "" {
			return s
		}
	}
	return ""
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

// flexString decodes JSON string values and ignores non-string JSON types (mirroring .(string) assertions).
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	if len(data) >= 2 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = ""
	return nil
}

// flexBool decodes JSON booleans and ignores non-bool JSON types (mirroring .(bool) assertions).
type flexBool bool

func (f *flexBool) UnmarshalJSON(data []byte) error {
	*f = flexBool(bytes.Equal(bytes.TrimSpace(data), []byte("true")))
	return nil
}

// flexFloat decodes JSON numbers and ignores non-number JSON types (mirroring .(float64) assertions).
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	var v float64
	if err := json.Unmarshal(data, &v); err == nil {
		*f = flexFloat(v)
	} else {
		*f = 0
	}
	return nil
}

// flexOptInt decodes an optional JSON integer and ignores non-number JSON types.
type flexOptInt struct {
	Set bool
	Val int
}

func (f *flexOptInt) UnmarshalJSON(data []byte) error {
	var v float64
	if err := json.Unmarshal(data, &v); err == nil {
		f.Set = true
		f.Val = int(v)
	} else {
		f.Set = false
		f.Val = 0
	}
	return nil
}

func decodeJSONObject[T any](raw json.RawMessage) *T {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var out T
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil
	}
	return &out
}

type streamEnvelope struct {
	Event      flexString      `json:"event"`
	Type       flexString      `json:"type"`
	IsError    flexBool        `json:"is_error"`
	Text       flexString      `json:"text"`
	Delta      flexString      `json:"delta"`
	Content    flexString      `json:"content"`
	Error      flexString      `json:"error"`
	Init       json.RawMessage `json:"init"`
	StepUpdate json.RawMessage `json:"step_update"`
	Result     json.RawMessage `json:"result"`
	Message    json.RawMessage `json:"message"`
	Name       flexString      `json:"name"`
	ToolName   flexString      `json:"tool_name"`
	Input      json.RawMessage `json:"input"`
	Args       json.RawMessage `json:"args"`
	Item       json.RawMessage `json:"item"`
}

type agyInitPayload struct {
	Model flexString `json:"model"`
}

type agyStepUpdatePayload struct {
	StepType        flexString      `json:"step_type"`
	State           flexString      `json:"state"`
	TextDelta       flexString      `json:"text_delta"`
	ToolName        flexString      `json:"tool_name"`
	Name            flexString      `json:"name"`
	DurationSeconds flexFloat       `json:"duration_seconds"`
	Command         flexString      `json:"command"`
	CommandLine     flexString      `json:"CommandLine"`
	Path            flexString      `json:"path"`
	PathCap         flexString      `json:"Path"`
	Summary         flexString      `json:"summary"`
	ToolInfo        json.RawMessage `json:"tool_info"`
}

type agyToolInfoPayload struct {
	Parameters json.RawMessage `json:"parameters"`
	Output     json.RawMessage `json:"output"`
	Result     json.RawMessage `json:"result"`
	Stderr     json.RawMessage `json:"stderr"`
	Error      json.RawMessage `json:"error"`
}

type toolParamsPayload struct {
	CommandLine  flexString `json:"CommandLine"`
	Command      flexString `json:"command"`
	PathCap      flexString `json:"Path"`
	TargetFile   flexString `json:"TargetFile"`
	AbsolutePath flexString `json:"AbsolutePath"`
	Path         flexString `json:"path"`
	FilePath     flexString `json:"file_path"`
	QueryCap     flexString `json:"Query"`
	PatternCap   flexString `json:"Pattern"`
	Query        flexString `json:"query"`
	Pattern      flexString `json:"pattern"`
	RoleCap      flexString `json:"Role"`
	Role         flexString `json:"role"`
	Description  flexString `json:"description"`
	PromptCap    flexString `json:"Prompt"`
	Prompt       flexString `json:"prompt"`
}

type agyResultPayload struct {
	Status          flexString      `json:"status"`
	Response        flexString      `json:"response"`
	Error           flexString      `json:"error"`
	DurationSeconds flexFloat       `json:"duration_seconds"`
	Usage           json.RawMessage `json:"usage"`
}

type agyUsagePayload struct {
	TotalTokens flexFloat `json:"total_tokens"`
}

type claudeMessagePayload struct {
	Content json.RawMessage `json:"content"`
}

type claudeContentBlock struct {
	Type     flexString      `json:"type"`
	Name     flexString      `json:"name"`
	ToolName flexString      `json:"tool_name"`
	Input    json.RawMessage `json:"input"`
	Args     json.RawMessage `json:"args"`
	Text     flexString      `json:"text"`
	IsError  flexBool        `json:"is_error"`
	Content  json.RawMessage `json:"content"`
}

type codexItemPayload struct {
	Type             flexString      `json:"type"`
	Command          flexString      `json:"command"`
	AggregatedOutput json.RawMessage `json:"aggregated_output"`
	Output           json.RawMessage `json:"output"`
	ExitCode         flexOptInt      `json:"exit_code"`
	Path             flexString      `json:"path"`
	FilePath         flexString      `json:"file_path"`
	Text             flexString      `json:"text"`
	Message          flexString      `json:"message"`
	Error            flexString      `json:"error"`
}

func decodeRawJSONString(raw json.RawMessage) string {
	if len(raw) < 2 || raw[0] != '"' {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func firstNonEmptyFlex(vals ...flexString) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(string(v)); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstNonEmptyRawStrings(raws ...json.RawMessage) string {
	for _, raw := range raws {
		if s := decodeRawJSONString(raw); s != "" {
			return s
		}
	}
	return ""
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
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

func (w *logLineWriter) emitLineBytes(rawBytes []byte) {
	if !w.parseStream {
		w.logs.Append(string(rawBytes))
		return
	}

	trimmed := bytes.TrimSpace(rawBytes)
	if len(trimmed) == 0 {
		return
	}

	if trimmed[0] == '{' {
		var env streamEnvelope
		if err := json.Unmarshal(trimmed, &env); err == nil {
			var su *agyStepUpdatePayload
			if string(env.Event) == "step_update" {
				su = decodeJSONObject[agyStepUpdatePayload](env.StepUpdate)
				if su != nil {
					stepType := strings.TrimSpace(string(su.StepType))
					state := strings.TrimSpace(string(su.State))
					if stepType == "agent_response" {
						if delta := string(su.TextDelta); delta != "" {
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

			w.flushDelta()
			for _, formatted := range formatStreamEnvelope(&env, su) {
				w.appendTimestamped(formatted)
			}
			return
		}
	}

	w.flushDelta()
	w.appendTimestamped(string(rawBytes))
}

func (w *logLineWriter) trackAgySubagent(su *agyStepUpdatePayload) {
	toolName := firstNonEmptyFlex(su.ToolName, su.Name)
	if toolName != "invoke_subagent" {
		return
	}
	state := string(su.State)
	if state == "ERROR" || state == "FAILED" {
		return
	}
	toolInfo := decodeJSONObject[agyToolInfoPayload](su.ToolInfo)
	if toolInfo == nil {
		return
	}
	if params := decodeJSONObject[toolParamsPayload](toolInfo.Parameters); params != nil {
		if role := firstNonEmptyFlex(params.RoleCap, params.Role); role != "" {
			w.lastSubRole = role
		}
	}
	output := firstNonEmptyRawStrings(toolInfo.Output, toolInfo.Result)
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
	consumed := 0
	for {
		idx := bytes.IndexByte(w.buf[consumed:], '\n')
		if idx < 0 {
			break
		}
		lineBytes := bytes.TrimRight(w.buf[consumed:consumed+idx], "\r")
		w.emitLineBytes(lineBytes)
		consumed += idx + 1
	}
	if consumed > 0 {
		rem := len(w.buf) - consumed
		if rem == 0 {
			if cap(w.buf) > maxRetainedWriterBufCap {
				w.buf = nil
			} else {
				w.buf = w.buf[:0]
			}
		} else if cap(w.buf) > maxRetainedWriterBufCap && rem <= maxRetainedWriterBufCap {
			fresh := make([]byte, rem)
			copy(fresh, w.buf[consumed:])
			w.buf = fresh
		} else {
			copy(w.buf, w.buf[consumed:])
			w.buf = w.buf[:rem]
		}
	}
	return len(p), nil
}

func (w *logLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.emitLineBytes(bytes.TrimRight(w.buf, "\r\n"))
	}
	w.buf = nil
	w.flushDelta()
}

// StreamLogWriter wraps logLineWriter for external callers/benchmarks to stream
// JSONL or raw agent output into a LogBuffer.
type StreamLogWriter struct {
	inner logLineWriter
}

// NewStreamLogWriter creates a thread-safe streaming writer backed by logs.
func NewStreamLogWriter(logs *LogBuffer, parseStream bool) *StreamLogWriter {
	return &StreamLogWriter{inner: logLineWriter{logs: logs, parseStream: parseStream}}
}

// Write buffers and parses incoming line-delimited bytes into the underlying LogBuffer.
func (w *StreamLogWriter) Write(p []byte) (int, error) {
	return w.inner.Write(p)
}

// Flush emits any remaining buffered partial line and accumulated agent response delta.
func (w *StreamLogWriter) Flush() {
	w.inner.Flush()
}

// BufferCap returns the current internal line-buffer capacity in bytes.
func (w *StreamLogWriter) BufferCap() int {
	w.inner.mu.Lock()
	defer w.inner.mu.Unlock()
	return cap(w.inner.buf)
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
	var env streamEnvelope
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return []string{raw}
	}
	return formatStreamEnvelope(&env, nil)
}

func formatStreamEnvelope(env *streamEnvelope, predecodedSU *agyStepUpdatePayload) []string {
	// Antigravity (`agy --output-format stream-json`) uses top-level `"event": "init" | "step_update" | "result"`.
	if agyEvent := string(env.Event); agyEvent != "" {
		return extractAgyStreamLines(agyEvent, env, predecodedSU)
	}

	evType := string(env.Type)
	switch evType {
	case "assistant":
		return extractAssistantStreamLines(env)
	case "tool_use", "tool_call":
		if line := formatToolCallEvent(env.Name, env.ToolName, env.Input, env.Args); line != "" {
			return []string{line}
		}
		return nil
	case "result":
		resStr := decodeRawJSONString(env.Result)
		msgStr := decodeRawJSONString(env.Message)
		if bool(env.IsError) {
			if msg := firstNonEmptyTrimmed(resStr, string(env.Error), msgStr); msg != "" {
				return []string{"[error] " + clipLogSnippet(msg, 140)}
			}
		}
		if res := firstNonEmptyTrimmed(resStr, string(env.Text)); res != "" {
			return []string{"[done] " + clipLogSnippet(res, 140)}
		}
		return nil
	case "item.started", "item.completed":
		return extractCodexItemLines(evType, decodeJSONObject[codexItemPayload](env.Item))
	case "error":
		msgStr := decodeRawJSONString(env.Message)
		if msg := firstNonEmptyTrimmed(msgStr, string(env.Error)); msg != "" {
			return []string{"[error] " + clipLogSnippet(msg, 140)}
		}
		return nil
	case "user":
		return extractClaudeUserToolError(env.Message)
	case "system", "thread.started", "turn.started", "turn.completed":
		return nil
	default:
		msgStr := decodeRawJSONString(env.Message)
		if text := firstNonEmptyTrimmed(string(env.Text), string(env.Delta), msgStr); text != "" {
			return []string{clipLogSnippet(text, 140)}
		}
		return nil
	}
}

func extractAgyStreamLines(ev string, env *streamEnvelope, predecodedSU *agyStepUpdatePayload) []string {
	switch ev {
	case "init":
		if initObj := decodeJSONObject[agyInitPayload](env.Init); initObj != nil {
			if model := strings.TrimSpace(string(initObj.Model)); model != "" {
				return []string{"[session] model=" + model}
			}
		}
		return nil
	case "step_update":
		su := predecodedSU
		if su == nil {
			su = decodeJSONObject[agyStepUpdatePayload](env.StepUpdate)
		}
		if su == nil {
			return nil
		}
		stepType := strings.TrimSpace(string(su.StepType))
		state := strings.TrimSpace(string(su.State))
		if stepType == "user_input" {
			return nil
		}
		if delta := strings.TrimSpace(string(su.TextDelta)); delta != "" {
			return []string{"[agent] " + clipLogSnippet(delta, 140)}
		}
		if toolName := firstNonEmptyFlex(su.ToolName, su.Name); toolName != "" {
			toolInfo := decodeJSONObject[agyToolInfoPayload](su.ToolInfo)
			var params *toolParamsPayload
			if toolInfo != nil {
				params = decodeJSONObject[toolParamsPayload](toolInfo.Parameters)
			}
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
		if resObj := decodeJSONObject[agyResultPayload](env.Result); resObj != nil {
			status := strings.TrimSpace(string(resObj.Status))
			resp := firstNonEmptyFlex(resObj.Response, resObj.Error)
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

func formatAgyToolStart(toolName string, params *toolParamsPayload, su *agyStepUpdatePayload) string {
	if params != nil {
		switch toolName {
		case "run_command":
			if cmd := firstNonEmptyFlex(params.CommandLine, params.Command); cmd != "" {
				return "$ " + clipLogSnippet(cmd, 120)
			}
		case "edit_file", "write_file", "replace_file_content", "multi_replace_file_content", "write_to_file":
			if p := firstNonEmptyFlex(params.PathCap, params.TargetFile, params.Path, params.FilePath); p != "" {
				return "edit " + shortLogPath(p)
			}
		case "read_file", "view_file":
			if p := firstNonEmptyFlex(params.PathCap, params.AbsolutePath, params.Path, params.FilePath); p != "" {
				return "read " + shortLogPath(p)
			}
		case "grep_search", "find_by_name", "search_web":
			if q := firstNonEmptyFlex(params.QueryCap, params.PatternCap, params.Query, params.Pattern); q != "" {
				return fmt.Sprintf("search %q", clipLogSnippet(q, 80))
			}
		case "invoke_subagent":
			if role := firstNonEmptyFlex(params.RoleCap, params.Role); role != "" {
				return fmt.Sprintf("[subagent] spawning %s...", role)
			}
			return "[subagent] spawning..."
		}

		if summary := firstNonEmptyFlex(params.CommandLine, params.Command, params.PathCap, params.Path, params.RoleCap, params.QueryCap, params.Description); summary != "" {
			return fmt.Sprintf("[tool] %s: %s", toolName, clipLogSnippet(summary, 110))
		}
	} else if toolName == "invoke_subagent" {
		return "[subagent] spawning..."
	}

	if su != nil {
		if summary := firstNonEmptyFlex(su.Command, su.CommandLine, su.Path, su.PathCap, su.Summary); summary != "" {
			return fmt.Sprintf("[tool] %s: %s", toolName, clipLogSnippet(summary, 110))
		}
	}
	return "[tool] " + toolName
}

func formatAgyToolDone(toolName, state string, su *agyStepUpdatePayload, toolInfo *agyToolInfoPayload) []string {
	isErr := state == "ERROR" || state == "FAILED"
	durSuffix := formatDurationSuffix(su)

	if toolName == "invoke_subagent" && !isErr {
		if toolInfo != nil {
			output := firstNonEmptyRawStrings(toolInfo.Output, toolInfo.Stderr, toolInfo.Error)
			if convID := uuidPattern.FindString(output); convID != "" {
				return []string{fmt.Sprintf("[subagent] active (%s)%s", convID[:8], durSuffix)}
			}
		}
	}

	if toolName == "run_command" || isErr {
		var output string
		if toolInfo != nil {
			output = firstNonEmptyRawStrings(toolInfo.Output, toolInfo.Stderr, toolInfo.Error)
		}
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

func formatAgyResultMeta(resObj *agyResultPayload) string {
	if resObj == nil {
		return ""
	}
	var parts []string
	if resObj.DurationSeconds > 0 {
		parts = append(parts, formatSecondsCompact(float64(resObj.DurationSeconds)))
	}
	if usage := decodeJSONObject[agyUsagePayload](resObj.Usage); usage != nil && usage.TotalTokens > 0 {
		tok := float64(usage.TotalTokens)
		if tok >= 1000 {
			parts = append(parts, fmt.Sprintf("%.1fk tok", tok/1000))
		} else {
			parts = append(parts, fmt.Sprintf("%.0f tok", tok))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, " · ") + ")"
}

func formatDurationSuffix(su *agyStepUpdatePayload) string {
	if su != nil && su.DurationSeconds > 0 {
		return " (" + formatSecondsCompact(float64(su.DurationSeconds)) + ")"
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

func decodeClaudeContentBlocks(messageRaw json.RawMessage) []claudeContentBlock {
	msg := decodeJSONObject[claudeMessagePayload](messageRaw)
	if msg == nil {
		return nil
	}
	trimmed := bytes.TrimSpace(msg.Content)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var blocks []claudeContentBlock
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return nil
	}
	return blocks
}

func extractAssistantStreamLines(env *streamEnvelope) []string {
	blocks := decodeClaudeContentBlocks(env.Message)
	if len(blocks) == 0 {
		if text := firstNonEmptyFlex(env.Text, env.Content); text != "" {
			return []string{"[agent] " + clipLogSnippet(text, 140)}
		}
		return nil
	}
	var out []string
	for i := range blocks {
		b := &blocks[i]
		switch string(b.Type) {
		case "tool_use":
			if line := formatToolCallEvent(b.Name, b.ToolName, b.Input, b.Args); line != "" {
				out = append(out, line)
			}
		case "text":
			if text := string(b.Text); strings.TrimSpace(text) != "" {
				out = append(out, "[agent] "+clipLogSnippet(text, 140))
			}
		}
	}
	return out
}

func extractClaudeUserToolError(messageRaw json.RawMessage) []string {
	blocks := decodeClaudeContentBlocks(messageRaw)
	if len(blocks) == 0 {
		return nil
	}
	var out []string
	for i := range blocks {
		b := &blocks[i]
		if string(b.Type) == "tool_result" && bool(b.IsError) {
			if text := firstNonEmptyTrimmed(decodeRawJSONString(b.Content), string(b.Text)); text != "" {
				out = append(out, "[error] "+clipLogSnippet(text, 140))
			}
		}
	}
	return out
}

func formatToolCallEvent(nameFlex, toolNameFlex flexString, inputRaw, argsRaw json.RawMessage) string {
	name := firstNonEmptyFlex(nameFlex, toolNameFlex)
	if name == "" {
		return ""
	}
	params := decodeJSONObject[toolParamsPayload](inputRaw)
	if params == nil {
		params = decodeJSONObject[toolParamsPayload](argsRaw)
	}
	if params != nil {
		summary := firstNonEmptyFlex(
			params.CommandLine,
			params.Command,
			params.PathCap,
			params.FilePath,
			params.Path,
			params.Description,
			params.PromptCap,
			params.Prompt,
			params.Query,
		)
		if summary != "" {
			return fmt.Sprintf("[tool] %s: %s", name, clipLogSnippet(summary, 110))
		}
	}
	return "[tool] " + name
}

func extractCodexItemLines(evType string, item *codexItemPayload) []string {
	if item == nil {
		return nil
	}

	switch string(item.Type) {
	case "command_execution":
		if evType == "item.started" {
			if cmd := strings.TrimSpace(string(item.Command)); cmd != "" {
				return []string{"[cmd] " + clipLogSnippet(cmd, 120)}
			}
		}
		if evType == "item.completed" {
			var out []string
			output := firstNonEmptyRawStrings(item.AggregatedOutput, item.Output)
			for _, line := range trailingNonEmptyLines(output, 3) {
				out = append(out, "| "+clipLogSnippet(line, 120))
			}
			if item.ExitCode.Set && item.ExitCode.Val != 0 {
				out = append(out, fmt.Sprintf("[error] exit code %d", item.ExitCode.Val))
			}
			return out
		}
		return nil
	case "file_change":
		if p := firstNonEmptyFlex(item.Path, item.FilePath); p != "" {
			return []string{"edit " + shortLogPath(p)}
		}
		return nil
	case "agent_message":
		if text := strings.TrimSpace(string(item.Text)); text != "" {
			return []string{"[agent] " + clipLogSnippet(text, 140)}
		}
		return nil
	case "reasoning":
		if text := strings.TrimSpace(string(item.Text)); text != "" {
			return []string{"[think] " + clipLogSnippet(text, 120)}
		}
		return nil
	case "error":
		if msg := firstNonEmptyFlex(item.Message, item.Error); msg != "" {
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
	if len(clean) <= maxChars {
		return clean
	}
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
