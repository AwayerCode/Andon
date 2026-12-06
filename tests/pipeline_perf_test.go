package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/pipeline"
	"github.com/AwayerCode/Andon/source/shared"
)

func referenceApplyScopeLocksPairwise(tasks []pipeline.Task, running []pipeline.RunningTask) {
	if len(tasks) == 0 {
		return
	}
	p := pipeline.DefaultPipeline()
	taskScopeByIssue := make(map[int][]string, len(tasks))
	type owner struct {
		issue int
		scope []string
	}
	var tier1 []owner
	for _, t := range tasks {
		taskScopeByIssue[t.IssueNumber] = t.Scope
		if t.OpenPRCount > 0 {
			tier1 = append(tier1, owner{t.IssueNumber, t.Scope})
		}
	}
	sort.Slice(tier1, func(i, j int) bool { return tier1[i].issue < tier1[j].issue })

	var tier2 []owner
	seen := make(map[int]bool)
	for _, r := range running {
		if r.IssueNumber <= 0 || !p.WritesCode(r.Stage) || seen[r.IssueNumber] {
			continue
		}
		seen[r.IssueNumber] = true
		sc := r.Scope
		if len(sc) == 0 {
			sc = taskScopeByIssue[r.IssueNumber]
		}
		tier2 = append(tier2, owner{r.IssueNumber, sc})
	}
	sort.Slice(tier2, func(i, j int) bool { return tier2[i].issue < tier2[j].issue })

	find := func(issue int, sc []string, owners []owner) int {
		for _, o := range owners {
			if o.issue != issue && pipeline.ScopesConflict(sc, o.scope) {
				return o.issue
			}
		}
		return 0
	}

	var tier3Idx []int
	for i := range tasks {
		t := &tasks[i]
		if !p.WritesCode(t.Stage) || t.WorkKind == pipeline.WorkNone || t.SchedulerStatus != pipeline.SchedulerIdle ||
			t.PendingAction != pipeline.PendingActionNone || t.State == pipeline.StateBlocked || t.State == pipeline.StateDone ||
			len(t.UnsatisfiedDeps) > 0 {
			continue
		}
		if t.OpenPRCount == 0 {
			if ow := find(t.IssueNumber, t.Scope, tier1); ow > 0 {
				t.ConflictWith = ow
				t.SchedulerStatus = pipeline.SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (open PR)", ow)
				t.Detail = t.WaitReason
				continue
			}
			if ow := find(t.IssueNumber, t.Scope, tier2); ow > 0 {
				t.ConflictWith = ow
				t.SchedulerStatus = pipeline.SchedulerWaiting
				t.WaitReason = fmt.Sprintf("scope conflict with #%d (running)", ow)
				t.Detail = t.WaitReason
				continue
			}
			tier3Idx = append(tier3Idx, i)
		} else if ow := find(t.IssueNumber, t.Scope, tier2); ow > 0 {
			t.ConflictWith = ow
			t.SchedulerStatus = pipeline.SchedulerWaiting
			t.WaitReason = fmt.Sprintf("scope conflict with #%d (running)", ow)
			t.Detail = t.WaitReason
		}
	}
	sort.Slice(tier3Idx, func(i, j int) bool { return tasks[tier3Idx[i]].IssueNumber < tasks[tier3Idx[j]].IssueNumber })
	var tier3 []owner
	for _, idx := range tier3Idx {
		t := &tasks[idx]
		if ow := find(t.IssueNumber, t.Scope, tier3); ow > 0 {
			t.ConflictWith = ow
			t.SchedulerStatus = pipeline.SchedulerWaiting
			t.WaitReason = fmt.Sprintf("scope conflict with #%d", ow)
			t.Detail = t.WaitReason
			continue
		}
		tier3 = append(tier3, owner{t.IssueNumber, t.Scope})
	}
}

func TestPipelinePerf_ScopeTrieEquivalenceWithPairwiseOracle(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	pool := []string{
		"source/pipeline/scan.go",
		"source/pipeline/scope.go",
		"source/pipeline",
		"./source\\pipeline/**",
		"source/github/gate.go",
		"source/github",
		"source/ui/tui/board.go",
		"source/ui",
		"docs/guide.md",
		"README.md",
		"*",
		".",
		"",
	}

	for trial := 0; trial < 25; trial++ {
		n := 60
		tasksGot := make([]pipeline.Task, n)
		tasksWant := make([]pipeline.Task, n)
		var running []pipeline.RunningTask
		perm := rng.Perm(n)
		for i := 0; i < n; i++ {
			issueNum := perm[i] + 1
			var sc []string
			k := rng.Intn(4)
			for j := 0; j < k; j++ {
				sc = append(sc, pool[rng.Intn(len(pool))])
			}
			openPR := 0
			work := pipeline.WorkImplementInitial
			stage := pipeline.StageImplement
			state := pipeline.StateReady
			if rng.Intn(5) == 0 {
				openPR = 1
				if rng.Intn(2) == 0 {
					stage = pipeline.StageVerify
					work = pipeline.WorkVerifyReview
				} else {
					work = pipeline.WorkImplementRework
				}
			} else if rng.Intn(6) == 0 {
				state = pipeline.StateBlocked
				work = pipeline.WorkNone
			}
			tk := pipeline.Task{
				IssueNumber:     issueNum,
				State:           state,
				Stage:           stage,
				Scope:           sc,
				OpenPRCount:     openPR,
				WorkKind:        work,
				SchedulerStatus: pipeline.SchedulerIdle,
			}
			tasksGot[i] = tk
			tasksWant[i] = tk
			if rng.Intn(8) == 0 {
				var rScope []string
				if rng.Intn(2) == 0 {
					rScope = []string{pool[rng.Intn(len(pool))]}
				}
				running = append(running, pipeline.RunningTask{
					IssueNumber: issueNum,
					Stage:       stage,
					Scope:       rScope,
				})
			}
		}

		pipeline.ApplyScopeLocks(tasksGot, running)
		referenceApplyScopeLocksPairwise(tasksWant, running)

		if !reflect.DeepEqual(tasksGot, tasksWant) {
			for i := range tasksGot {
				if !reflect.DeepEqual(tasksGot[i], tasksWant[i]) {
					t.Fatalf("trial %d task #%d mismatch:\n got: %+v\nwant: %+v", trial, tasksGot[i].IssueNumber, tasksGot[i], tasksWant[i])
				}
			}
		}
	}
}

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
		[]string{"state:ready", "stage:implement", "bug"},
		pipeline.StateInProgress,
		"",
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
	if len(cmds) != 1 || cmds[0] != "gh issue edit 98 --remove-label state:ready --add-label state:in-progress" {
		t.Fatalf("expected single optimistic gh issue edit call, got: %v", cmds)
	}
}

func buildScopeLockBenchFixture(n int) ([]pipeline.Task, []pipeline.RunningTask) {
	tasks := make([]pipeline.Task, n)
	var running []pipeline.RunningTask
	for i := 0; i < n; i++ {
		issueNum := i + 1
		mod := fmt.Sprintf("source/pkg%02d/sub%02d/file%03d.go", i%25, (i/25)%10, i)
		if i%50 == 0 {
			mod = fmt.Sprintf("source/pkg%02d", i%25)
		}
		openPR := 0
		work := pipeline.WorkImplementInitial
		stage := pipeline.StageImplement
		state := pipeline.StateReady
		if i%10 == 0 {
			openPR = 1
			stage = pipeline.StageVerify
			work = pipeline.WorkVerifyReview
		}
		tasks[i] = pipeline.Task{
			IssueNumber:     issueNum,
			State:           state,
			Stage:           stage,
			Scope:           []string{mod, fmt.Sprintf("tests/pkg%02d/test_%03d.go", i%25, i)},
			OpenPRCount:     openPR,
			WorkKind:        work,
			SchedulerStatus: pipeline.SchedulerIdle,
		}
		if i%20 == 1 {
			running = append(running, pipeline.RunningTask{
				IssueNumber: issueNum,
				Stage:       pipeline.StageImplement,
				Scope:       []string{mod},
			})
		}
	}
	return tasks, running
}

func BenchmarkApplyScopeLocks_1000Tasks(b *testing.B) {
	baseTasks, running := buildScopeLockBenchFixture(1000)
	work := make([]pipeline.Task, len(baseTasks))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work, baseTasks)
		pipeline.ApplyScopeLocks(work, running)
	}
}

func BenchmarkApplyScopeLocks_1000Tasks_PairwiseBaseline(b *testing.B) {
	baseTasks, running := buildScopeLockBenchFixture(1000)
	work := make([]pipeline.Task, len(baseTasks))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work, baseTasks)
		referenceApplyScopeLocksPairwise(work, running)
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
		raw, _ := json.Marshal(makeTestIssueJSON(num, fmt.Sprintf("Task %d", num), body, "OPEN", "state:ready", "stage:implement"))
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
