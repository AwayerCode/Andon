package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

type mockGitHubHTTPServer struct {
	mu               sync.Mutex
	graphqlCalls     int
	restCreateCalls  []string
	restPatchCalls   []string
	protos           []string
	newConns         atomic.Int32
	transientErrors  int
	rejectFirstMut422 bool
	mutRejectLabel   string
	mutationAttempts int
	repoLabels       map[string]mockRepoLabel
	issueLabels      map[int][]string
	issues           []map[string]any
	prs              []map[string]any
}

type mockRepoLabel struct {
	ID          string
	Name        string
	Color       string
	Description string
}

func newMockGitHubHTTPServer() *mockGitHubHTTPServer {
	return &mockGitHubHTTPServer{
		repoLabels: map[string]mockRepoLabel{
			"task::design":        {ID: "LA_task_design", Name: "task::design", Color: "7057FF"},
			"task::implement":     {ID: "LA_task_impl", Name: "task::implement", Color: "1D76DB"},
			"task::verify":        {ID: "LA_task_verify", Name: "task::verify", Color: "FBCA04"},
			"status::todo":        {ID: "LA_status_todo", Name: "status::todo", Color: "EDEDED"},
			"status::in-progress": {ID: "LA_status_inprog", Name: "status::in-progress", Color: "0075CA"},
			"status::block":       {ID: "LA_status_block", Name: "status::block", Color: "B60205"},
		},
		issueLabels: map[int][]string{
			42: {"task::design", "status::in-progress", "area:perf"},
		},
	}
}

func (m *mockGitHubHTTPServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.protos = append(m.protos, r.Proto)
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			m.graphqlCalls++
			if m.transientErrors > 0 {
				m.transientErrors--
				m.mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"message":"service unavailable"}`))
				return
			}
			m.mu.Unlock()
			m.handleGraphQL(w, r)
			return
		}
		m.mu.Unlock()

		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels") {
			m.handleCreateLabel(w, r)
			return
		}
		if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/labels/") {
			m.handlePatchLabel(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
}

var aliasLabelRe = regexp.MustCompile(`(lbl\d+):\s*label\(name:\s*\$(lbl\d+)\)`)

func (m *mockGitHubHTTPServer) handleGraphQL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.Contains(req.Query, "addLabelsToLabelable") || strings.Contains(req.Query, "removeLabelsFromLabelable") {
		m.mutationAttempts++
		if m.rejectFirstMut422 {
			m.rejectFirstMut422 = false
			lbl := m.mutRejectLabel
			if lbl == "" {
				lbl = "task::verify"
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": fmt.Sprintf("label %q not found", lbl),
			})
			return
		}

		var issueNum int
		for num := range m.issueLabels {
			issueNum = num
			break
		}
		cur := append([]string(nil), m.issueLabels[issueNum]...)

		toStringSlice := func(v any) []string {
			raw, ok := v.([]any)
			if !ok {
				return nil
			}
			out := make([]string, 0, len(raw))
			for _, item := range raw {
				if s, ok := item.(string); ok {
					out = append(out, s)
				}
			}
			return out
		}
		idToName := make(map[string]string, len(m.repoLabels))
		for _, lbl := range m.repoLabels {
			idToName[lbl.ID] = lbl.Name
		}

		removeSet := make(map[string]bool)
		for _, id := range toStringSlice(req.Variables["removeIds"]) {
			if name := idToName[id]; name != "" {
				removeSet[strings.ToLower(name)] = true
			}
		}
		filtered := cur[:0]
		for _, lbl := range cur {
			if !removeSet[strings.ToLower(lbl)] {
				filtered = append(filtered, lbl)
			}
		}
		for _, id := range toStringSlice(req.Variables["addIds"]) {
			if name := idToName[id]; name != "" {
				found := false
				for _, existing := range filtered {
					if strings.EqualFold(existing, name) {
						found = true
						break
					}
				}
				if !found {
					filtered = append(filtered, name)
				}
			}
		}
		m.issueLabels[issueNum] = filtered

		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"addLabelsToLabelable":      map[string]any{"clientMutationId": nil},
				"removeLabelsFromLabelable": map[string]any{"clientMutationId": nil},
			},
		})
		return
	}

	if strings.Contains(req.Query, "issue(number:") {
		num := 42
		if v, ok := req.Variables["number"].(float64); ok && v > 0 {
			num = int(v)
		}
		lblNames := m.issueLabels[num]
		lblNodes := make([]map[string]any, 0, len(lblNames))
		for _, name := range lblNames {
			id := "LA_unknown_" + name
			if rl, ok := m.repoLabels[strings.ToLower(name)]; ok {
				id = rl.ID
			}
			lblNodes = append(lblNodes, map[string]any{"id": id, "name": name})
		}

		repoMap := map[string]any{
			"issue": map[string]any{
				"id":     fmt.Sprintf("I_%d", num),
				"labels": map[string]any{"nodes": lblNodes},
			},
		}
		for _, match := range aliasLabelRe.FindAllStringSubmatch(req.Query, -1) {
			alias, varName := match[1], match[2]
			targetName, _ := req.Variables[varName].(string)
			if rl, ok := m.repoLabels[strings.ToLower(targetName)]; ok {
				repoMap[alias] = map[string]any{"id": rl.ID, "name": rl.Name}
			} else {
				repoMap[alias] = nil
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"repository": repoMap},
		})
		return
	}

	repoMap := map[string]any{}
	if strings.Contains(req.Query, "issues(") {
		repoMap["issues"] = map[string]any{"nodes": m.issues}
	}
	if strings.Contains(req.Query, "pullRequests(") {
		baseRef, _ := req.Variables["baseRef"].(string)
		filteredPRs := make([]map[string]any, 0, len(m.prs))
		for _, pr := range m.prs {
			if baseRef != "" && pr["baseRefName"] != baseRef {
				continue
			}
			filteredPRs = append(filteredPRs, pr)
		}
		repoMap["pullRequests"] = map[string]any{"nodes": filteredPRs}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"repository": repoMap},
	})
}

func (m *mockGitHubHTTPServer) handleCreateLabel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restCreateCalls = append(m.restCreateCalls, body.Name)
	key := strings.ToLower(body.Name)
	if _, exists := m.repoLabels[key]; exists {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"message": "Validation Failed",
			"errors":  []map[string]any{{"resource": "Label", "code": "already_exists", "field": "name"}},
		})
		return
	}
	id := "LA_created_" + key
	m.repoLabels[key] = mockRepoLabel{ID: id, Name: body.Name, Color: body.Color, Description: body.Description}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"node_id":     id,
		"name":        body.Name,
		"color":       body.Color,
		"description": body.Description,
	})
}

func (m *mockGitHubHTTPServer) handlePatchLabel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		NewName     string `json:"new_name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restPatchCalls = append(m.restPatchCalls, body.NewName)
	key := strings.ToLower(body.NewName)
	rl := m.repoLabels[key]
	if rl.ID == "" {
		rl.ID = "LA_patched_" + key
	}
	rl.Name = body.NewName
	rl.Color = body.Color
	rl.Description = body.Description
	m.repoLabels[key] = rl
	_ = json.NewEncoder(w).Encode(map[string]any{
		"node_id":     rl.ID,
		"name":        rl.Name,
		"color":       rl.Color,
		"description": rl.Description,
	})
}

func startHTTP2MockServer(t testing.TB, mock *mockGitHubHTTPServer) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(mock.handler())
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			mock.newConns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestGitHubClientPerf_SingleRTTCombinedScanAndHTTP2Reuse(t *testing.T) {
	_, cfg := setupTestRepo(t)
	cfg.PR.TargetBranch = "dev"

	mock := newMockGitHubHTTPServer()
	mock.issues = []map[string]any{
		{
			"number": 95,
			"title":  "perf(github): HTTP/2 client",
			"body":   "```yaml\nscope: [source/github]\n```",
			"url":    "https://github.com/AwayerCode/Andon/issues/95",
			"state":  "OPEN",
			"labels": map[string]any{"nodes": []map[string]any{{"name": "task::implement"}, {"name": "status::todo"}}},
		},
	}
	mock.prs = []map[string]any{
		{
			"number":            115,
			"title":             "perf(github): PR #115",
			"body":              "```yaml\nissue: \"#95\"\ndeviations: none\nevidence: [pass]\n```",
			"url":               "https://github.com/AwayerCode/Andon/pull/115",
			"state":             "OPEN",
			"isDraft":           false,
			"isCrossRepository": false,
			"baseRefName":       "dev",
			"headRefName":       "feat/issue-95",
			"headRefOid":        "deadbeef",
			"reviewDecision":    "APPROVED",
			"mergeable":         "MERGEABLE",
			"mergeStateStatus":  "CLEAN",
			"labels":            map[string]any{"nodes": []map[string]any{{"name": "area:perf"}}},
			"reviews":           map[string]any{"nodes": []map[string]any{{"state": "APPROVED", "body": "APPROVE", "submittedAt": "2026-12-06T00:00:00Z", "createdAt": "2026-12-06T00:00:00Z", "commit": map[string]any{"oid": "deadbeef"}}}},
			"comments":          map[string]any{"nodes": []map[string]any{{"body": "note", "createdAt": "2026-12-06T00:01:00Z"}}},
			"statusCheckRollup": map[string]any{"contexts": map[string]any{"nodes": []map[string]any{
				{"__typename": "CheckRun", "name": "Vet & Test", "status": "COMPLETED", "conclusion": "SUCCESS"},
				{"__typename": "StatusContext", "context": "ci/legacy", "state": "SUCCESS"},
			}}},
		},
		{
			"number":      116,
			"title":       "other branch PR",
			"body":        "",
			"url":         "https://github.com/AwayerCode/Andon/pull/116",
			"state":       "OPEN",
			"baseRefName": "main",
		},
	}

	srv := startHTTP2MockServer(t, mock)
	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GH_REPO", "AwayerCode/Andon")

	// 1. ListOpenIssuesAndPRs executes in exactly 1 HTTP/2 GraphQL round-trip.
	issues, prs, err := github.ListOpenIssuesAndPRs(context.Background(), cfg)
	if err != nil {
		t.Fatalf("ListOpenIssuesAndPRs failed: %v", err)
	}
	if mock.graphqlCalls != 1 {
		t.Fatalf("expected exactly 1 GraphQL HTTP request for ListOpenIssuesAndPRs, got %d", mock.graphqlCalls)
	}
	if len(issues) != 1 || issues[0].Number != 95 || !reflect.DeepEqual(issues[0].LabelNames(), []string{"task::implement", "status::todo"}) {
		t.Fatalf("unexpected decoded issues: %+v", issues)
	}
	if len(prs) != 1 || prs[0].Number != 115 || prs[0].HeadRefOID != "deadbeef" || len(prs[0].StatusCheckRollup) != 2 {
		t.Fatalf("unexpected decoded PRs (expected baseRef=dev filter): %+v", prs)
	}
	if prs[0].StatusCheckRollup[0].Name != "Vet & Test" || prs[0].StatusCheckRollup[1].Context != "ci/legacy" {
		t.Fatalf("unexpected statusCheckRollup: %+v", prs[0].StatusCheckRollup)
	}

	// 2. Subsequent sequential ListOpenIssues, ListOpenPRs, and TransitionTask reuse the exact same HTTP/2 connection.
	if _, err := github.ListOpenIssues(context.Background(), cfg); err != nil {
		t.Fatalf("ListOpenIssues failed: %v", err)
	}
	if _, err := github.ListOpenPRs(context.Background(), cfg); err != nil {
		t.Fatalf("ListOpenPRs failed: %v", err)
	}
	if _, err := github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskImplement, github.LabelStatusTodo); err != nil {
		t.Fatalf("TransitionTask failed: %v", err)
	}

	mock.mu.Lock()
	protos := append([]string(nil), mock.protos...)
	mock.mu.Unlock()
	if len(protos) < 5 {
		t.Fatalf("expected >=5 HTTP requests, got %d", len(protos))
	}
	for i, p := range protos {
		if p != "HTTP/2.0" {
			t.Fatalf("request[%d] proto = %q, want HTTP/2.0", i, p)
		}
	}
	if gotConns := mock.newConns.Load(); gotConns != 1 {
		t.Fatalf("expected all sequential requests to reuse 1 persistent HTTP/2 connection, got %d connections", gotConns)
	}

	// 3. Transient 503 errors on read-only GraphQL queries retry automatically up to 3 attempts.
	mock.mu.Lock()
	mock.transientErrors = 2
	beforeCalls := mock.graphqlCalls
	mock.mu.Unlock()
	if _, _, err := github.ListOpenIssuesAndPRs(context.Background(), cfg); err != nil {
		t.Fatalf("expected transient 503 retry to succeed, got: %v", err)
	}
	mock.mu.Lock()
	deltaCalls := mock.graphqlCalls - beforeCalls
	mock.mu.Unlock()
	if deltaCalls != 3 {
		t.Fatalf("expected 3 attempts (2 transient + 1 success), got %d", deltaCalls)
	}
}

func TestGitHubClientPerf_OptimisticLabelMutationAndMissingLabelRecovery(t *testing.T) {
	repoRoot, cfg := setupTestRepo(t)

	// Subtest A: Happy path performs 0 label-create calls; missing label auto-creates only missing label once.
	t.Run("happy_path_and_null_label_creation", func(t *testing.T) {
		mock := newMockGitHubHTTPServer()
		srv := startHTTP2MockServer(t, mock)
		restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
		defer restoreHTTP()
		t.Setenv("GH_TOKEN", "test-token")
		t.Setenv("GH_REPO", "AwayerCode/Andon")

		// Happy path: target labels already exist -> 0 POST /labels calls.
		plan, err := github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskImplement, github.LabelStatusTodo)
		if err != nil {
			t.Fatalf("optimistic TransitionTask failed: %v", err)
		}
		if plan.Task != github.LabelTaskImplement || plan.Status != github.LabelStatusTodo {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		mock.mu.Lock()
		creates := append([]string(nil), mock.restCreateCalls...)
		curLabels := append([]string(nil), mock.issueLabels[42]...)
		mock.mu.Unlock()
		if len(creates) != 0 {
			t.Fatalf("expected 0 label-create requests on happy path, got: %v", creates)
		}
		if !reflect.DeepEqual(curLabels, []string{"area:perf", "task::implement", "status::todo"}) {
			t.Fatalf("unexpected updated issue labels: %v", curLabels)
		}

		// Idempotent TransitionTaskWithCurrent noop -> 0 HTTP requests.
		mock.mu.Lock()
		beforeGQL := mock.graphqlCalls
		mock.mu.Unlock()
		noopPlan, err := github.TransitionTaskWithCurrent(context.Background(), cfg, 42, curLabels, github.LabelTaskImplement, github.LabelStatusTodo)
		if err != nil || !noopPlan.IsNoop() {
			t.Fatalf("expected noop plan, got (%+v, %v)", noopPlan, err)
		}
		mock.mu.Lock()
		if mock.graphqlCalls != beforeGQL {
			mock.mu.Unlock()
			t.Fatalf("expected 0 HTTP calls on TransitionTaskWithCurrent noop")
		}
		mock.mu.Unlock()

		// Claim -> verify -> missing status::done -> creates missing canonical label once.
		if _, err := github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskImplement, github.LabelStatusInProgress); err != nil {
			t.Fatalf("TransitionTask to implement in-progress failed: %v", err)
		}
		if _, err := github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskVerify, github.LabelStatusTodo); err != nil {
			t.Fatalf("TransitionTask to verify todo failed: %v", err)
		}
		if _, err := github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskVerify, github.LabelStatusInProgress); err != nil {
			t.Fatalf("TransitionTask to verify in-progress failed: %v", err)
		}
		plan, err = github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskVerify, github.LabelStatusDone)
		if err != nil {
			t.Fatalf("missing-label TransitionTask failed: %v", err)
		}
		mock.mu.Lock()
		creates = append([]string(nil), mock.restCreateCalls...)
		curLabels = append([]string(nil), mock.issueLabels[42]...)
		mock.mu.Unlock()
		if len(creates) != 1 || creates[0] != github.LabelStatusDone {
			t.Fatalf("expected 1 missing label created (status::done), got %v", creates)
		}
		if !reflect.DeepEqual(curLabels, []string{"area:perf", "task::verify", "status::done"}) {
			t.Fatalf("unexpected labels after missing-label recovery: %v", curLabels)
		}

		// Zero files written to disk or .git/.
		if _, err := os.Stat(filepath.Join(repoRoot, ".andon")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("must remain stateless with zero .andon artifacts on disk, stat err=%v", err)
		}
	})

	// Subtest B: GraphQL mutation fails with 422 -> auto-creates label and retries mutation exactly once.
	t.Run("mutation_422_triggers_create_and_single_retry", func(t *testing.T) {
		mock := newMockGitHubHTTPServer()
		mock.issueLabels[42] = []string{"task::implement", "status::in-progress", "area:perf"}
		mock.rejectFirstMut422 = true
		mock.mutRejectLabel = github.LabelTaskVerify
		srv := startHTTP2MockServer(t, mock)
		restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
		defer restoreHTTP()
		t.Setenv("GH_TOKEN", "test-token")
		t.Setenv("GH_REPO", "AwayerCode/Andon")

		if _, err := github.TransitionTask(context.Background(), cfg, 42, github.LabelTaskVerify, github.LabelStatusTodo); err != nil {
			t.Fatalf("422 recovery TransitionTask failed: %v", err)
		}
		mock.mu.Lock()
		mutAttempts := mock.mutationAttempts
		creates := append([]string(nil), mock.restCreateCalls...)
		patches := append([]string(nil), mock.restPatchCalls...)
		curLabels := append([]string(nil), mock.issueLabels[42]...)
		mock.mu.Unlock()
		if mutAttempts != 2 {
			t.Fatalf("expected exactly 2 mutation attempts (initial 422 + 1 retry), got %d", mutAttempts)
		}
		if len(creates) != 2 || len(patches) != 2 {
			t.Fatalf("expected 2 create+patch calls (task::verify, status::todo) on 422 retry, got creates=%v patches=%v", creates, patches)
		}
		if !reflect.DeepEqual(curLabels, []string{"area:perf", "task::verify", "status::todo"}) {
			t.Fatalf("unexpected labels after 422 retry: %v", curLabels)
		}
	})
}

func TestGitHubClientPerf_CommandExecutorFallbackAndRemoteResolution(t *testing.T) {
	if shared.HasCustomCommandExecutor() {
		t.Fatal("expected HasCustomCommandExecutor() == false by default")
	}

	// 1. Nested SetCommandExecutor and nil restore semantics.
	r1 := shared.SetCommandExecutor(func(_ context.Context, _, _, _ string, _ ...string) (string, string, error) {
		return "", "", nil
	})
	if !shared.HasCustomCommandExecutor() {
		t.Fatal("expected HasCustomCommandExecutor() == true after SetCommandExecutor")
	}
	r2 := shared.SetCommandExecutor(nil)
	if shared.HasCustomCommandExecutor() {
		t.Fatal("expected HasCustomCommandExecutor() == false after SetCommandExecutor(nil)")
	}
	r2()
	if !shared.HasCustomCommandExecutor() {
		t.Fatal("expected restore of nil override to restore custom executor state")
	}
	r1()
	if shared.HasCustomCommandExecutor() {
		t.Fatal("expected HasCustomCommandExecutor() == false after final restore")
	}

	// 2. When SetCommandExecutor is active, HTTP/2 client is bypassed even if SetHTTPClientForTest & env are configured.
	_, cfg := setupTestRepo(t)
	cfg.PR.TargetBranch = "dev"
	mock := newMockGitHubHTTPServer()
	srv := startHTTP2MockServer(t, mock)
	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GH_REPO", "AwayerCode/Andon")

	var (
		ghMu       sync.Mutex
		ghCommands []string
	)
	restoreExec := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		ghMu.Lock()
		ghCommands = append(ghCommands, cmdStr)
		ghMu.Unlock()
		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue list":
				return `[{"number":7,"title":"CLI issue","body":"","url":"u","state":"OPEN","labels":[]}]`, "", nil
			case "pr list":
				return `[{"number":8,"title":"CLI PR","body":"","url":"u","state":"OPEN","baseRefName":"dev","labels":[]}]`, "", nil
			case "issue view":
				return `{"number":7,"labels":[{"name":"task::design"},{"name":"status::in-progress"}]}`, "", nil
			case "issue edit", "label create":
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restoreExec()

	issues, prs, err := github.ListOpenIssuesAndPRs(context.Background(), cfg)
	if err != nil {
		t.Fatalf("ListOpenIssuesAndPRs CLI fallback failed: %v", err)
	}
	if len(issues) != 1 || issues[0].Number != 7 || len(prs) != 1 || prs[0].Number != 8 {
		t.Fatalf("unexpected CLI fallback scan results: issues=%+v prs=%+v", issues, prs)
	}
	if _, err := github.TransitionTask(context.Background(), cfg, 7, github.LabelTaskImplement, github.LabelStatusTodo); err != nil {
		t.Fatalf("TransitionTask CLI fallback failed: %v", err)
	}
	if err := github.EnsureTaskStatusLabels(context.Background(), cfg.RepoRoot, []string{github.LabelTaskDesign, github.LabelStatusTodo}); err != nil {
		t.Fatalf("EnsureTaskStatusLabels CLI fallback failed: %v", err)
	}
	if mock.graphqlCalls != 0 || len(mock.restCreateCalls) != 0 {
		t.Fatalf("expected 0 HTTP requests when SetCommandExecutor is active, got gql=%d rest=%v", mock.graphqlCalls, mock.restCreateCalls)
	}
	ghMu.Lock()
	gotCmdCount := len(ghCommands)
	gotCmdsCopy := append([]string(nil), ghCommands...)
	ghMu.Unlock()
	if gotCmdCount != 6 {
		t.Fatalf("expected 6 gh CLI mock calls (issue list, pr list, issue view, issue edit, 2x label create), got %d: %v", gotCmdCount, gotCmdsCopy)
	}

	// 3. Real git remote get-url origin resolution (SSH & GHES URLs) without GH_REPO.
	restoreExec()
	t.Setenv("GH_REPO", "")
	gitRepo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = gitRepo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("remote", "add", "origin", "git@ghe.internal.example:OrgName/RepoName.git")

	var capturedVars map[string]any
	var ghesHits atomic.Int32
	ghesMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghesHits.Add(1)
		var req struct {
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		capturedVars = req.Variables
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"repository": map[string]any{
					"issues":       map[string]any{"nodes": []any{}},
					"pullRequests": map[string]any{"nodes": []any{}},
				},
			},
		})
	}))
	defer ghesMock.Close()
	restoreGHES := github.SetHTTPClientForTest(ghesMock.Client(), ghesMock.URL)
	defer restoreGHES()
	t.Setenv("GH_ENTERPRISE_TOKEN", "ghes-token")

	cfgGHES := &shared.Config{RepoRoot: gitRepo}
	cfgGHES.PR.TargetBranch = "dev"
	if _, _, err := github.ListOpenIssuesAndPRs(context.Background(), cfgGHES); err != nil {
		t.Fatalf("GHES git remote resolution failed: %v", err)
	}
	if capturedVars["owner"] != "OrgName" || capturedVars["name"] != "RepoName" {
		t.Fatalf("expected owner=OrgName name=RepoName from SSH remote, got: %+v", capturedVars)
	}

	// 4. Transparent fallback to `gh` CLI when remote/token resolution fails (zero HTTP calls).
	ghesHits.Store(0)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_ENTERPRISE_TOKEN", "")
	noRemoteRepo := t.TempDir()
	cfgNoRemote := &shared.Config{RepoRoot: noRemoteRepo}
	_, err = github.ListOpenIssues(context.Background(), cfgNoRemote)
	if err == nil || !strings.Contains(err.Error(), "gh") {
		t.Fatalf("expected fallback to `gh` CLI error when remote/token cannot resolve, got: %v", err)
	}
	if ghesHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls when remote/token cannot resolve, got %d", ghesHits.Load())
	}
}

func BenchmarkGitHubClient_ListOpenIssuesAndPRs_HTTP2(b *testing.B) {
	cfg := &shared.Config{RepoRoot: b.TempDir()}
	cfg.PR.TargetBranch = "dev"
	mock := newMockGitHubHTTPServer()
	mock.issues = []map[string]any{
		{
			"number": 1, "title": "Bench Issue", "body": "body", "url": "https://github.com/o/r/issues/1", "state": "OPEN",
			"labels": map[string]any{"nodes": []map[string]any{{"name": "task::implement"}, {"name": "status::todo"}}},
		},
	}
	srv := startHTTP2MockServer(b, mock)
	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	b.Setenv("GH_TOKEN", "bench-token")
	b.Setenv("GH_REPO", "AwayerCode/Andon")

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := github.ListOpenIssuesAndPRs(ctx, cfg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGitHubClient_TransitionTask_OptimisticHTTP2(b *testing.B) {
	cfg := &shared.Config{RepoRoot: b.TempDir()}
	mock := newMockGitHubHTTPServer()
	mock.issueLabels[42] = []string{github.LabelTaskImplement, github.LabelStatusTodo, "area:perf"}
	srv := startHTTP2MockServer(b, mock)
	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	b.Setenv("GH_TOKEN", "bench-token")
	b.Setenv("GH_REPO", "AwayerCode/Andon")

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		targetStatus := github.LabelStatusInProgress
		if i%2 == 1 {
			targetStatus = github.LabelStatusTodo
		}
		if _, err := github.TransitionTask(ctx, cfg, 42, github.LabelTaskImplement, targetStatus); err != nil {
			b.Fatal(err)
		}
	}
}
