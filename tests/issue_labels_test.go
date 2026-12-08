package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestTaskStatusLabels_ConstantsSpecsParsingAndJSON(t *testing.T) {
	wantTasks := []string{"task::design", "task::implement", "task::verify"}
	wantStatuses := []string{"status::todo", "status::in-progress", "status::block", "status::done"}

	if !reflect.DeepEqual(github.TaskLabels, wantTasks) {
		t.Fatalf("TaskLabels = %v, want %v", github.TaskLabels, wantTasks)
	}
	if !reflect.DeepEqual(github.TaskStatusLabels, wantStatuses) {
		t.Fatalf("TaskStatusLabels = %v, want %v", github.TaskStatusLabels, wantStatuses)
	}

	for _, l := range append(slices.Clone(wantTasks), wantStatuses...) {
		spec, ok := github.TaskStatusLabelSpec(l)
		if !ok || spec.Name != l || spec.Color == "" || spec.Description == "" {
			t.Fatalf("expected valid TaskStatusLabelSpec for %q, got (%+v, %v)", l, spec, ok)
		}
	}
	for _, invalid := range []string{"task::unknown", "status::human", "status::design", "claim::implement"} {
		if _, ok := github.TaskStatusLabelSpec(invalid); ok {
			t.Fatalf("TaskStatusLabelSpec(%q) must return false", invalid)
		}
	}

	// Role <-> Task mapping
	for _, tc := range []struct {
		role string
		task string
	}{
		{github.RoleDesign, github.LabelTaskDesign},
		{github.RoleImplement, github.LabelTaskImplement},
		{github.RoleVerify, github.LabelTaskVerify},
	} {
		if got, ok := github.TaskForRole(tc.role); !ok || got != tc.task {
			t.Fatalf("TaskForRole(%q) = (%q, %v), want (%q, true)", tc.role, got, ok, tc.task)
		}
		if got, ok := github.RoleForTask(tc.task); !ok || got != tc.role {
			t.Fatalf("RoleForTask(%q) = (%q, %v), want (%q, true)", tc.task, got, ok, tc.role)
		}
	}
	if _, ok := github.TaskForRole("unknown"); ok {
		t.Fatal("TaskForRole(unknown) must return false")
	}
	if _, ok := github.RoleForTask("task::unknown"); ok {
		t.Fatal("RoleForTask(task::unknown) must return false")
	}

	// Unmanaged issues (neither task::* nor status::*)
	unmanaged := github.ParseTaskStatusLabels([]string{"bug", "area:cli"})
	if unmanaged.Managed || unmanaged.Valid || unmanaged.Error != "" || len(unmanaged.Errors) != 0 {
		t.Fatalf("expected unmanaged state, got %+v", unmanaged)
	}
	if empty := github.ParseTaskStatusLabels(nil); empty.Managed || empty.Valid {
		t.Fatalf("expected nil labels to be unmanaged, got %+v", empty)
	}

	// All 12 valid orthogonal combinations with case normalization and JSON tags
	for _, task := range wantTasks {
		for _, st := range wantStatuses {
			parsed := github.ParseTaskStatusLabels([]string{strings.ToUpper(task), strings.ToUpper(st), "area:github"})
			if !parsed.Managed || !parsed.Valid || parsed.Task != task || parsed.Status != st || parsed.Error != "" {
				t.Fatalf("ParseTaskStatusLabels(%q, %q) = %+v", task, st, parsed)
			}
			wantRole, _ := github.RoleForTask(task)
			if parsed.Role != wantRole {
				t.Fatalf("parsed.Role = %q, want %q", parsed.Role, wantRole)
			}
		}
	}

	// Verify IssueSummary.TaskStatusLabels() and clean JSON serialization
	var summary github.IssueSummary
	if err := json.Unmarshal([]byte(`{"number":148,"labels":[{"name":"task::implement"},{"name":"status::in-progress"}]}`), &summary); err != nil {
		t.Fatal(err)
	}
	state := summary.TaskStatusLabels()
	if !state.Managed || !state.Valid || state.Task != github.LabelTaskImplement || state.Status != github.LabelStatusInProgress || state.Role != github.RoleImplement {
		t.Fatalf("IssueSummary.TaskStatusLabels() = %+v", state)
	}
	rawJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("json.Marshal(TaskStatusState) failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if decoded["managed"] != true || decoded["valid"] != true || decoded["task"] != github.LabelTaskImplement || decoded["status"] != github.LabelStatusInProgress || decoded["role"] != github.RoleImplement {
		t.Fatalf("unexpected JSON representation of TaskStatusState: %s", string(rawJSON))
	}

	// Malformed / partial / duplicate / invalid label cases
	invalidCases := []struct {
		name        string
		labels      []string
		wantErrPart string
	}{
		{"only_task", []string{"task::implement"}, "missing status::*"},
		{"only_status", []string{"status::todo"}, "missing task::*"},
		{"duplicate_tasks", []string{"task::design", "task::implement", "status::todo"}, "conflicting task::*"},
		{"duplicate_statuses", []string{"task::implement", "status::todo", "status::block"}, "conflicting status::*"},
		{"invalid_task", []string{"task::bogus", "status::todo"}, "invalid task/status label"},
		{"invalid_status", []string{"task::implement", "status::bogus"}, "invalid task/status label"},
		{"legacy_status_human", []string{"task::implement", "status::human"}, "invalid task/status label"},
		{"legacy_status_design", []string{"status::design"}, "invalid task/status label"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := github.ParseTaskStatusLabels(tc.labels)
			if !parsed.Managed || parsed.Valid {
				t.Fatalf("expected managed+invalid TaskStatusState for %v, got %+v", tc.labels, parsed)
			}
			if !strings.Contains(parsed.Error, tc.wantErrPart) {
				t.Fatalf("parsed.Error(%v) = %q, want substring %q", tc.labels, parsed.Error, tc.wantErrPart)
			}
		})
	}
}

func TestTaskStatusLabels_ValidateTransitionMatrix(t *testing.T) {
	type state struct {
		task   string
		status string
	}

	legal := map[[2]state]bool{
		// Unmanaged initial enrollment
		{{"", ""}, {github.LabelTaskDesign, github.LabelStatusTodo}}:      true,
		{{"", ""}, {github.LabelTaskImplement, github.LabelStatusTodo}}:   true,
		{{"", ""}, {github.LabelTaskDesign, github.LabelStatusBlock}}:     true,
		{{"", ""}, {github.LabelTaskImplement, github.LabelStatusBlock}}:  true,
		{{"", ""}, {github.LabelTaskVerify, github.LabelStatusBlock}}:     true,

		// Cross-task handoffs
		{{github.LabelTaskDesign, github.LabelStatusInProgress}, {github.LabelTaskImplement, github.LabelStatusTodo}}: true,
		{{github.LabelTaskDesign, github.LabelStatusDone}, {github.LabelTaskImplement, github.LabelStatusTodo}}:       true,
		{{github.LabelTaskImplement, github.LabelStatusInProgress}, {github.LabelTaskVerify, github.LabelStatusTodo}}: true,
		{{github.LabelTaskImplement, github.LabelStatusDone}, {github.LabelTaskVerify, github.LabelStatusTodo}}:       true,
		{{github.LabelTaskVerify, github.LabelStatusInProgress}, {github.LabelTaskImplement, github.LabelStatusTodo}}: true,
	}

	// Same-task legal transitions for every canonical task
	for _, task := range github.TaskLabels {
		for _, st := range github.TaskStatusLabels {
			legal[[2]state{{task, st}, {task, st}}] = true // idempotent
		}
		legal[[2]state{{task, github.LabelStatusTodo}, {task, github.LabelStatusInProgress}}] = true
		legal[[2]state{{task, github.LabelStatusTodo}, {task, github.LabelStatusBlock}}] = true
		legal[[2]state{{task, github.LabelStatusInProgress}, {task, github.LabelStatusTodo}}] = true
		legal[[2]state{{task, github.LabelStatusInProgress}, {task, github.LabelStatusBlock}}] = true
		legal[[2]state{{task, github.LabelStatusInProgress}, {task, github.LabelStatusDone}}] = true
		legal[[2]state{{task, github.LabelStatusBlock}, {task, github.LabelStatusTodo}}] = true
	}

	var allTargets []state
	for _, task := range github.TaskLabels {
		for _, st := range github.TaskStatusLabels {
			allTargets = append(allTargets, state{task, st})
		}
	}
	allSources := append([]state{{"", ""}}, allTargets...)

	for _, from := range allSources {
		for _, to := range allTargets {
			err := github.ValidateTaskStatusTransition(from.task, from.status, to.task, to.status)
			wantOK := legal[[2]state{from, to}]
			if wantOK && err != nil {
				t.Fatalf("expected legal transition (%q, %q) -> (%q, %q), got error: %v", from.task, from.status, to.task, to.status, err)
			}
			if !wantOK && err == nil {
				t.Fatalf("expected illegal transition (%q, %q) -> (%q, %q) to fail", from.task, from.status, to.task, to.status)
			}
		}
	}

	// Incomplete or invalid arguments must fail
	badInputs := [][4]string{
		{github.LabelTaskDesign, "", github.LabelTaskDesign, github.LabelStatusTodo},
		{"", github.LabelStatusTodo, github.LabelTaskDesign, github.LabelStatusTodo},
		{"task::bogus", github.LabelStatusTodo, github.LabelTaskDesign, github.LabelStatusTodo},
		{github.LabelTaskDesign, "status::bogus", github.LabelTaskDesign, github.LabelStatusTodo},
		{github.LabelTaskDesign, github.LabelStatusTodo, "task::bogus", github.LabelStatusInProgress},
		{github.LabelTaskDesign, github.LabelStatusTodo, github.LabelTaskDesign, "status::human"},
	}
	for _, tc := range badInputs {
		if err := github.ValidateTaskStatusTransition(tc[0], tc[1], tc[2], tc[3]); err == nil {
			t.Fatalf("expected ValidateTaskStatusTransition(%q, %q, %q, %q) to fail", tc[0], tc[1], tc[2], tc[3])
		}
	}
}

func TestTaskStatusLabels_UnblockMarkerRoundTripAndFencedImmunity(t *testing.T) {
	ts := time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC)
	raw := github.FormatUnblockMarker(github.LabelTaskImplement, ts)
	want := "<!-- andon:unblock task=task::implement ts=2026-12-08T15:30:00Z -->"
	if raw != want {
		t.Fatalf("FormatUnblockMarker = %q, want %q", raw, want)
	}

	parsed, ok := github.ParseUnblockMarker(raw + "\n\nUnblocked.")
	if !ok || parsed.Task != github.LabelTaskImplement || !parsed.Timestamp.Equal(ts) {
		t.Fatalf("ParseUnblockMarker failed: (%+v, %v)", parsed, ok)
	}

	// Fenced and blockquoted markers must be ignored
	fenced := "```html\n" + raw + "\n```\n~~~\n" + raw + "\n~~~\n> " + raw
	if _, ok := github.ParseUnblockMarker(fenced); ok {
		t.Fatal("fenced and blockquoted unblock markers must be ignored")
	}

	// Malformed task or timestamp must be ignored
	if _, ok := github.ParseUnblockMarker("<!-- andon:unblock task=task::bogus ts=2026-12-08T15:30:00Z -->"); ok {
		t.Fatal("invalid task in unblock marker must be rejected")
	}
	if _, ok := github.ParseUnblockMarker("<!-- andon:unblock task=task::implement ts=not-a-time -->"); ok {
		t.Fatal("invalid ts in unblock marker must be rejected")
	}
}

func TestTaskStatusLabels_TransitionBlockUnblockAndPromoteCLI(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu            sync.Mutex
		labels        = []string{"area:github"}
		comments      []string
		createdLabels []string
		missingOnce   bool
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		mu.Lock()
		defer mu.Unlock()

		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue view":
				lblObjs := make([]map[string]string, 0, len(labels))
				for _, l := range labels {
					lblObjs = append(lblObjs, map[string]string{"name": l})
				}
				raw, _ := json.Marshal(map[string]any{"number": 148, "labels": lblObjs})
				return string(raw), "", nil
			case "issue comment":
				comments = append(comments, stdin)
				return "", "", nil
			case "label create":
				if len(args) >= 3 {
					createdLabels = append(createdLabels, args[2])
				}
				return "", "", nil
			case "issue edit":
				if missingOnce {
					missingOnce = false
					return "", "could not add label: 'task::design' not found", errors.New("422 label not found")
				}
				for i := 0; i < len(args); i++ {
					if args[i] == "--remove-label" && i+1 < len(args) {
						rem := args[i+1]
						filtered := labels[:0]
						for _, cur := range labels {
							if !strings.EqualFold(cur, rem) {
								filtered = append(filtered, cur)
							}
						}
						labels = filtered
					}
					if args[i] == "--add-label" && i+1 < len(args) {
						add := args[i+1]
						if !slices.ContainsFunc(labels, func(s string) bool { return strings.EqualFold(s, add) }) {
							labels = append(labels, add)
						}
					}
				}
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	// 1. Initial enrollment to (task::design, status::todo) auto-creates missing labels and posts ZERO comments.
	missingOnce = true
	plan, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskDesign, github.LabelStatusTodo)
	if err != nil {
		t.Fatalf("TransitionTask initial design/todo failed: %v", err)
	}
	if plan.Task != github.LabelTaskDesign || plan.Status != github.LabelStatusTodo {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !slices.Contains(createdLabels, github.LabelTaskDesign) || !slices.Contains(createdLabels, github.LabelStatusTodo) {
		t.Fatalf("expected missing task::design and status::todo to be auto-created, got %v", createdLabels)
	}
	if len(comments) != 0 {
		t.Fatalf("TransitionTask must not post machine comments, got %d", len(comments))
	}
	if !slices.Contains(labels, "area:github") {
		t.Fatalf("unrelated label area:github must be preserved, got %v", labels)
	}

	// 2. Claim (todo -> in-progress) and complete design (in-progress -> done) with zero comments.
	if _, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskDesign, github.LabelStatusInProgress); err != nil {
		t.Fatalf("design todo->in-progress failed: %v", err)
	}
	// PromoteDesignTask rejects design + in-progress (must be design + done).
	if _, err := github.PromoteDesignTask(context.Background(), cfg, 148); err == nil {
		t.Fatal("expected PromoteDesignTask to reject task::design + status::in-progress")
	}
	if _, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskDesign, github.LabelStatusDone); err != nil {
		t.Fatalf("design in-progress->done failed: %v", err)
	}
	// BlockIssue on status::done must fail BEFORE posting any comment.
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskDesign, "cannot block done"); err == nil {
		t.Fatal("expected BlockIssue on status::done to fail")
	}
	if len(comments) != 0 {
		t.Fatalf("failed BlockIssue must not post comment, got %d", len(comments))
	}

	// 3. PromoteDesignTask transitions (task::design, status::done) -> (task::implement, status::todo) with zero comments.
	labels = append(labels, "claim::design") // stray legacy claim::* should be cleaned up
	promotePlan, err := github.PromoteDesignTask(context.Background(), cfg, 148)
	if err != nil {
		t.Fatalf("PromoteDesignTask failed: %v", err)
	}
	if promotePlan.Task != github.LabelTaskImplement || promotePlan.Status != github.LabelStatusTodo {
		t.Fatalf("unexpected promotePlan: %+v", promotePlan)
	}
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusTodo) ||
		slices.Contains(labels, github.LabelTaskDesign) || slices.Contains(labels, github.LabelStatusDone) ||
		slices.Contains(labels, "claim::design") {
		t.Fatalf("unexpected labels after PromoteDesignTask: %v", labels)
	}
	if len(comments) != 0 {
		t.Fatalf("PromoteDesignTask must not post comments, got %d", len(comments))
	}

	// 4. BlockIssue rejects cross-task mismatch BEFORE posting comment.
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskDesign, "wrong task"); err == nil {
		t.Fatal("expected BlockIssue with mismatched task to fail")
	}
	if len(comments) != 0 {
		t.Fatalf("mismatched BlockIssue must not post comment, got %d", len(comments))
	}

	// 5. BlockIssue preserving task::implement (also test empty currentTask auto-preserves).
	if err := github.BlockIssue(context.Background(), cfg, 148, "", "missing API spec"); err != nil {
		t.Fatalf("BlockIssue failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusTodo) {
		t.Fatalf("unexpected labels after BlockIssue: %v", labels)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "<!-- andon:block task=task::implement ") || !strings.Contains(comments[0], "missing API spec") {
		t.Fatalf("expected structured block comment, got: %v", comments)
	}

	// 6. UnblockIssue posts andon:unblock anchor and restores status::block -> status::todo preserving task::implement.
	if err := github.UnblockIssue(context.Background(), cfg, 148); err != nil {
		t.Fatalf("UnblockIssue failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusTodo) || slices.Contains(labels, github.LabelStatusBlock) {
		t.Fatalf("unexpected labels after UnblockIssue: %v", labels)
	}
	if len(comments) != 2 {
		t.Fatalf("expected 2 comments (block + unblock), got %d", len(comments))
	}
	um, ok := github.ParseUnblockMarker(comments[1])
	if !ok || um.Task != github.LabelTaskImplement {
		t.Fatalf("expected parseable andon:unblock marker for task::implement, got (%+v, %v) from %q", um, ok, comments[1])
	}

	// 7. UnblockIssue fails on non-block status without posting comment.
	if err := github.UnblockIssue(context.Background(), cfg, 148); err == nil {
		t.Fatal("expected UnblockIssue on status::todo to fail")
	}
	if len(comments) != 2 {
		t.Fatalf("failed UnblockIssue must not post comment, got %d", len(comments))
	}

	// 8. Malformed/partial labels can be repaired via BlockIssue with explicit currentTask.
	labels = []string{github.LabelStatusTodo, "area:github"}
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskVerify, "missing task label"); err != nil {
		t.Fatalf("BlockIssue on partial labels failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelTaskVerify) || !slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusTodo) {
		t.Fatalf("unexpected labels after repairing partial labels via BlockIssue: %v", labels)
	}
}

func TestTaskStatusLabels_HTTP2_LifecycleAndMissingLabelAutoCreate(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu         sync.Mutex
		repoLabels = map[string]string{
			"task::design":  "LA_task_design",
			"status::done":  "LA_status_done",
			"status::block": "LA_status_block",
		}
		issueLabels   = []string{github.LabelTaskDesign, github.LabelStatusDone, "area:github"}
		issueComments []map[string]any
		createdREST   []string
	)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels") {
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			id := "LA_created_" + body.Name
			repoLabels[strings.ToLower(body.Name)] = id
			createdREST = append(createdREST, body.Name)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"node_id": id, "name": body.Name})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			issueComments = append(issueComments, map[string]any{
				"body":      body.Body,
				"createdAt": time.Now().UTC().Format(time.RFC3339),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()

			if strings.Contains(req.Query, "addLabelsToLabelable") || strings.Contains(req.Query, "removeLabelsFromLabelable") {
				idToName := make(map[string]string, len(repoLabels))
				for name, id := range repoLabels {
					idToName[id] = name
				}
				toSlice := func(v any) []string {
					arr, _ := v.([]any)
					out := make([]string, 0, len(arr))
					for _, x := range arr {
						if s, ok := x.(string); ok {
							out = append(out, s)
						}
					}
					return out
				}
				remSet := map[string]bool{}
				for _, id := range toSlice(req.Variables["removeIds"]) {
					remSet[idToName[id]] = true
				}
				filtered := issueLabels[:0]
				for _, cur := range issueLabels {
					if !remSet[strings.ToLower(cur)] {
						filtered = append(filtered, cur)
					}
				}
				for _, id := range toSlice(req.Variables["addIds"]) {
					name := idToName[id]
					if name != "" && !slices.Contains(filtered, name) {
						filtered = append(filtered, name)
					}
				}
				issueLabels = filtered
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"addLabelsToLabelable":      map[string]any{"clientMutationId": nil},
						"removeLabelsFromLabelable": map[string]any{"clientMutationId": nil},
					},
				})
				return
			}

			lblNodes := make([]map[string]any, 0, len(issueLabels))
			for _, name := range issueLabels {
				lblNodes = append(lblNodes, map[string]any{
					"id":   repoLabels[strings.ToLower(name)],
					"name": name,
				})
			}
			repoMap := map[string]any{
				"issue": map[string]any{
					"id":     "I_148",
					"number": 148,
					"labels": map[string]any{"nodes": lblNodes},
				},
			}
			for i := 0; i < 4; i++ {
				key := "lbl" + strconv.Itoa(i)
				if name, ok := req.Variables[key].(string); ok {
					if id, exists := repoLabels[strings.ToLower(name)]; exists {
						repoMap[key] = map[string]any{"id": id, "name": name}
					} else {
						repoMap[key] = nil
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"repository": repoMap},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GH_REPO", "AwayerCode/Andon")

	// 1. PromoteDesignTask over HTTP/2 auto-creates missing task::implement and status::todo via REST, posts zero comments.
	if _, err := github.PromoteDesignTask(context.Background(), cfg, 148); err != nil {
		t.Fatalf("HTTP2 PromoteDesignTask failed: %v", err)
	}
	// 2. TransitionTask to in-progress (auto-creates status::in-progress), posts zero comments.
	if _, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskImplement, github.LabelStatusInProgress); err != nil {
		t.Fatalf("HTTP2 TransitionTask implement/in-progress failed: %v", err)
	}
	// 3. BlockIssue and UnblockIssue over HTTP/2.
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskImplement, "rework limit reached"); err != nil {
		t.Fatalf("HTTP2 BlockIssue failed: %v", err)
	}
	if err := github.UnblockIssue(context.Background(), cfg, 148); err != nil {
		t.Fatalf("HTTP2 UnblockIssue failed: %v", err)
	}

	mu.Lock()
	finalLabels := append([]string(nil), issueLabels...)
	commentCount := len(issueComments)
	created := append([]string(nil), createdREST...)
	mu.Unlock()

	if !slices.Contains(finalLabels, github.LabelTaskImplement) || !slices.Contains(finalLabels, github.LabelStatusTodo) ||
		!slices.Contains(finalLabels, "area:github") || slices.Contains(finalLabels, github.LabelStatusBlock) {
		t.Fatalf("unexpected final labels after HTTP/2 lifecycle: %v", finalLabels)
	}
	if commentCount != 2 {
		t.Fatalf("expected exactly 2 comments (block + unblock), got %d", commentCount)
	}
	for _, wantCreated := range []string{github.LabelTaskImplement, github.LabelStatusTodo, github.LabelStatusInProgress} {
		if !slices.Contains(created, wantCreated) {
			t.Fatalf("expected missing label %q to be created via REST, created=%v", wantCreated, created)
		}
	}
}
