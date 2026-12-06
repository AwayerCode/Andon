package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestPipelinePerf_LogBufferRingWrapAndLastNonEmptyLine(t *testing.T) {
	lb := &pipeline.LogBuffer{}
	if got := lb.LastNonEmptyLine(); got != "" {
		t.Fatalf("empty buffer LastNonEmptyLine = %q, want empty", got)
	}
	lb.Append("   \t  ")
	if got := lb.LastNonEmptyLine(); got != "" {
		t.Fatalf("whitespace-only buffer LastNonEmptyLine = %q, want empty", got)
	}

	// Write 2,345 lines across multiple ring wraparounds, ending with empty lines.
	for i := 1; i <= 2345; i++ {
		lb.Append(fmt.Sprintf("  entry-%04d  \r\n", i))
	}
	lb.Append("")
	lb.Append("   ")

	if got := lb.LastNonEmptyLine(); got != "entry-2345" {
		t.Fatalf("LastNonEmptyLine after wraparound = %q, want %q", got, "entry-2345")
	}
	lines := lb.Lines()
	if len(lines) != 1000 {
		t.Fatalf("len(Lines()) = %d, want 1000", len(lines))
	}
	if lines[0] != "  entry-1348  " && !strings.Contains(lines[0], "entry-1348") {
		t.Fatalf("expected oldest retained line to be entry-1348, got %q", lines[0])
	}
	if lines[999] != "   " {
		t.Fatalf("expected newest line to be trailing whitespace line, got %q", lines[999])
	}

	// Concurrent safety under -race.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				lb.Append(fmt.Sprintf("g%d-%d", id, i))
				_ = lb.LastNonEmptyLine()
				_ = lb.Lines()
			}
		}(g)
	}
	wg.Wait()
}

func TestPipelinePerf_StreamLogWriterCompactionAndFormats(t *testing.T) {
	logs := &pipeline.LogBuffer{}
	w := pipeline.NewStreamLogWriter(logs, true)

	// 1. Send an oversized 512 KiB JSON line (e.g., huge read_file output) and verify buffer compaction.
	hugeOutput := strings.Repeat("x", 512*1024)
	hugeLine := fmt.Sprintf(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"output":%q}}}`, hugeOutput) + "\n"
	if _, err := w.Write([]byte(hugeLine)); err != nil {
		t.Fatalf("Write huge line failed: %v", err)
	}
	if capBytes := w.BufferCap(); capBytes > 64*1024 {
		t.Fatalf("expected writer buffer backing array released after draining oversized line, got cap=%d", capBytes)
	}

	// 1b. Oversized line followed by a small partial line in the same Write chunk must also release the huge backing array.
	partialTail := `{"type":"assistant","message":{"content":[{"type":"text","text":"tail-after-oversized"}]`
	if _, err := w.Write([]byte(hugeLine + partialTail)); err != nil {
		t.Fatalf("Write huge line + partial tail failed: %v", err)
	}
	if capBytes := w.BufferCap(); capBytes > 64*1024 {
		t.Fatalf("expected oversized writer buffer compacted when rem=%d <= 64KiB, got cap=%d", len(partialTail), capBytes)
	}
	if _, err := w.Write([]byte("}}\n")); err != nil {
		t.Fatalf("Write tail completion failed: %v", err)
	}

	// 2. Verify claude assistant/user/result, codex items, agy events, and polymorphic non-string JSON fields.
	inputs := []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Checking tests"},{"type":"tool_use","name":"bash","input":{"command":"make test"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"permission denied"}]}}`,
		`{"type":"result","is_error":false,"result":"All green"}`,
		`{"type":"item.started","item":{"type":"command_execution","command":"go vet ./..."}}`,
		`{"type":"item.completed","item":{"type":"file_change","path":"/repo/source/pipeline/stream.go"}}`,
		`{"type":"item.completed","item":{"type":"reasoning","text":"Analyzing trie"}}`,
		`{"type":"custom","text":{"nested":"ignored"}}`,
		`plain non-json stderr line`,
	}
	for _, in := range inputs {
		if _, err := w.Write([]byte(in + "\n")); err != nil {
			t.Fatalf("Write(%q) failed: %v", in, err)
		}
	}
	w.Flush()

	joined := strings.Join(logs.Lines(), "\n")
	for _, want := range []string{
		"[agent] tail-after-oversized",
		"[agent] Checking tests",
		"[tool] bash: make test",
		"[error] permission denied",
		"[done] All green",
		"[cmd] go vet ./...",
		"edit …/source/pipeline/stream.go",
		"[think] Analyzing trie",
		"plain non-json stderr line",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected formatted log output to contain %q, got:\n%s", want, joined)
		}
	}

	// Polymorphic non-string / non-object / non-bool JSON fields must not fail FormatStreamLogLine or fall back to raw JSON.
	if got := pipeline.FormatStreamLogLine(`{"type":"custom","text":123,"message":{"nested":true}}`); len(got) != 0 {
		t.Fatalf("expected nil for non-string polymorphic custom event, got %#v", got)
	}
	if got := pipeline.FormatStreamLogLine(`{"type":"tool_call","name":"x","args":"raw"}`); len(got) != 1 || got[0] != "[tool] x" {
		t.Fatalf("expected [tool] x for non-object args, got %#v", got)
	}
	if got := pipeline.FormatStreamLogLine(`{"type":"result","is_error":"not-a-bool","result":"Done"}`); len(got) != 1 || got[0] != "[done] Done" {
		t.Fatalf("expected [done] Done for non-bool is_error, got %#v", got)
	}
	if got := pipeline.FormatStreamLogLine(`{"event":"init","init":"not-an-object"}`); len(got) != 0 {
		t.Fatalf("expected nil for non-object init, got %#v", got)
	}
	if got := pipeline.FormatStreamLogLine(`{"type":"item.completed","item":"raw-item"}`); len(got) != 0 {
		t.Fatalf("expected nil for non-object item, got %#v", got)
	}
	if got := pipeline.FormatStreamLogLine(`{"type":"assistant","message":{"content":"plain-string"},"text":"fallback-text"}`); len(got) != 1 || got[0] != "[agent] fallback-text" {
		t.Fatalf("expected [agent] fallback-text for non-array message.content, got %#v", got)
	}
}

func TestPipelinePerf_GitHubLabelMutatorWithCurrentSkipsIssueView(t *testing.T) {
	_, cfg := setupTestRepo(t)
	var cmds []string
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmd := name + " " + strings.Join(args, " ")
		cmds = append(cmds, cmd)
		if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "view" {
			return "", "", errors.New("unexpected gh issue view round-trip")
		}
		return "", "", nil
	})
	defer restore()

	var mutator pipeline.GitHubLabelMutator
	err := mutator.SetIssueLabelsWithCurrent(
		context.Background(),
		cfg,
		98,
		[]string{"task::ready", "stage::implement::pending", "bug"},
		pipeline.StateInProgress,
		pipeline.StageImplement,
		pipeline.StageRunning,
	)
	if err != nil {
		t.Fatalf("SetIssueLabelsWithCurrent failed: %v", err)
	}
	for _, c := range cmds {
		if strings.Contains(c, "issue view") {
			t.Fatalf("expected zero gh issue view calls, saw: %v", cmds)
		}
		if strings.Contains(c, "label create") {
			t.Fatalf("expected zero gh label create calls on optimistic happy path, saw: %v", cmds)
		}
	}
	if len(cmds) != 1 || cmds[0] != "gh issue edit 98 --remove-label task::ready --remove-label stage::implement::pending --add-label task::in-progress --add-label stage::implement::running" {
		t.Fatalf("expected single optimistic gh issue edit call, got: %v", cmds)
	}
}

func BenchmarkEvaluateSnapshot_DependsOn500(b *testing.B) {
	const n = 500
	issues := make([]github.IssueSummary, n)
	for i := 0; i < n; i++ {
		num := i + 1
		deps := ""
		switch {
		case num == 1:
			deps = "[2]"
		case num == 2:
			deps = "[3]"
		case num == 3:
			deps = "[1]"
		case num <= 10:
			deps = "[1]"
		default:
			// Dense multi-edge DAG: each task depends on 3 predecessors.
			deps = fmt.Sprintf("[%d, %d, %d]", num-1, num-2, (num/2)+1)
		}
		body := fmt.Sprintf("```yaml\nscope: [source/m%03d]\ndepends_on: %s\ninvariants: [keep]\nnon_goals: [none]\nacceptance: [pass]\n```\nDetails", num, deps)
		raw, _ := json.Marshal(makeTestIssueJSON(num, fmt.Sprintf("Task %d", num), body, "OPEN", "task::ready", "stage::implement::pending"))
		_ = json.Unmarshal(raw, &issues[i])
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap := pipeline.EvaluateSnapshot(nil, issues, nil, pipeline.ScanOptions{})
		if len(snap.Tasks) != n {
			b.Fatalf("unexpected task count: %d", len(snap.Tasks))
		}
	}
}

func BenchmarkLogBuffer_Append(b *testing.B) {
	lb := &pipeline.LogBuffer{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lb.Append("2026-12-06 [agent] processing benchmark line")
	}
}

func BenchmarkLogBuffer_LastNonEmptyLine(b *testing.B) {
	lb := &pipeline.LogBuffer{}
	for i := 0; i < 1000; i++ {
		lb.Append("2026-12-06 [agent] buffered line")
	}
	lb.Append("   ")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := lb.LastNonEmptyLine(); got == "" {
			b.Fatal("expected non-empty line")
		}
	}
}

func BenchmarkStreamLogWriter_LargeToolOutput(b *testing.B) {
	payload := strings.Repeat("log line payload abcdefghijklmnopqrstuvwxyz 0123456789\n", 1024) // ~58 KiB
	lineBytes := []byte(fmt.Sprintf(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"output":%q}}}`, payload) + "\n")
	logs := &pipeline.LogBuffer{}
	w := pipeline.NewStreamLogWriter(logs, true)
	b.ReportAllocs()
	b.SetBytes(int64(len(lineBytes)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := w.Write(lineBytes); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFormatStreamLogLine_LargeToolOutput(b *testing.B) {
	payload := strings.Repeat("log line payload abcdefghijklmnopqrstuvwxyz 0123456789\n", 1024) // ~58 KiB
	line := fmt.Sprintf(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"run_command","duration_seconds":1.25,"tool_info":{"output":%q}}}`, payload)
	b.ReportAllocs()
	b.SetBytes(int64(len(line)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := pipeline.FormatStreamLogLine(line)
		if len(out) == 0 {
			b.Fatal("expected formatted lines")
		}
	}
}
