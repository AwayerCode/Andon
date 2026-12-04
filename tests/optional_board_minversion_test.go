package tests

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/internal/hook"
	"github.com/AwayerCode/Andon/internal/issue"
	"github.com/AwayerCode/Andon/internal/pr"
	"github.com/AwayerCode/Andon/internal/shared"
	"github.com/AwayerCode/Andon/internal/task"
)

func TestSemVer_ParseCompareAndCheckMinVersion(t *testing.T) {
	validCases := []struct {
		raw       string
		wantMajor int
		wantMinor int
		wantPatch int
		wantPre   []string
		wantBuild string
	}{
		{"0.4.0", 0, 4, 0, nil, ""},
		{"v0.4.0", 0, 4, 0, nil, ""},
		{"0.0.0", 0, 0, 0, nil, ""},
		{"10.20.30", 10, 20, 30, nil, ""},
		{"1.2.3-alpha", 1, 2, 3, []string{"alpha"}, ""},
		{"1.2.3-alpha.1", 1, 2, 3, []string{"alpha", "1"}, ""},
		{"1.2.3-0.3.7", 1, 2, 3, []string{"0", "3", "7"}, ""},
		{"1.2.3-01a", 1, 2, 3, []string{"01a"}, ""},
		{"1.2.3-x-y-z.--", 1, 2, 3, []string{"x-y-z", "--"}, ""},
		{"1.2.3+20130313144700", 1, 2, 3, nil, "20130313144700"},
		{"v1.2.3-beta.2+exp.sha.5114f85", 1, 2, 3, []string{"beta", "2"}, "exp.sha.5114f85"},
	}
	for _, tc := range validCases {
		t.Run("parse_valid_"+tc.raw, func(t *testing.T) {
			got, err := shared.ParseSemVer(tc.raw)
			if err != nil {
				t.Fatalf("ParseSemVer(%q) unexpected error: %v", tc.raw, err)
			}
			if got.Major != tc.wantMajor || got.Minor != tc.wantMinor || got.Patch != tc.wantPatch ||
				!reflect.DeepEqual(got.PreRelease, tc.wantPre) || got.Build != tc.wantBuild {
				t.Fatalf("ParseSemVer(%q) = %+v, want major=%d minor=%d patch=%d pre=%v build=%q",
					tc.raw, got, tc.wantMajor, tc.wantMinor, tc.wantPatch, tc.wantPre, tc.wantBuild)
			}
		})
	}

	invalidCases := []string{
		"",
		"   ",
		"v",
		"vv1.0.0",
		"V1.0.0",
		"1",
		"1.2",
		"1.2.3.4",
		"01.2.3",
		"1.02.3",
		"1.2.03",
		"-1.2.3",
		"1.-2.3",
		"1.2.3-",
		"1.2.3+",
		"1.2.3-alpha..1",
		"1.2.3-01",
		"1.2.3-alpha_1",
		"1.2.3+build..1",
		"1.2.3+build!",
		"1.2.3 extra",
	}
	for _, raw := range invalidCases {
		t.Run("parse_invalid_"+raw, func(t *testing.T) {
			if got, err := shared.ParseSemVer(raw); err == nil {
				t.Fatalf("ParseSemVer(%q) expected error, got %+v", raw, got)
			}
		})
	}

	// SemVer 2.0.0 canonical precedence chain
	chain := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
		"1.0.1-alpha",
		"1.0.1",
		"1.1.0",
		"2.0.0",
	}
	for i := 0; i < len(chain); i++ {
		vi, err := shared.ParseSemVer(chain[i])
		if err != nil {
			t.Fatal(err)
		}
		if cmp := shared.CompareSemVer(vi, vi); cmp != 0 {
			t.Fatalf("CompareSemVer(%s, %s) = %d, want 0", chain[i], chain[i], cmp)
		}
		for j := i + 1; j < len(chain); j++ {
			vj, err := shared.ParseSemVer(chain[j])
			if err != nil {
				t.Fatal(err)
			}
			if cmp := shared.CompareSemVer(vi, vj); cmp != -1 {
				t.Fatalf("CompareSemVer(%s, %s) = %d, want -1", chain[i], chain[j], cmp)
			}
			if cmp := shared.CompareSemVer(vj, vi); cmp != 1 {
				t.Fatalf("CompareSemVer(%s, %s) = %d, want 1", chain[j], chain[i], cmp)
			}
		}
	}

	// Build metadata must be ignored for precedence
	va, _ := shared.ParseSemVer("1.2.3+build.1")
	vb, _ := shared.ParseSemVer("v1.2.3+build.999")
	if cmp := shared.CompareSemVer(va, vb); cmp != 0 {
		t.Fatalf("build metadata should be ignored, got cmp=%d", cmp)
	}

	// Arbitrarily large numeric prerelease identifiers compare numerically
	bigA, _ := shared.ParseSemVer("1.0.0-999999999999999999999")
	bigB, _ := shared.ParseSemVer("1.0.0-1000000000000000000000")
	if cmp := shared.CompareSemVer(bigA, bigB); cmp != -1 {
		t.Fatalf("expected large numeric prerelease comparison to return -1, got %d", cmp)
	}

	// CheckMinVersion cases
	checkCases := []struct {
		name        string
		current     string
		minRequired string
		wantErrPart string
	}{
		{"empty minRequired skips", "v0.1.0", "", ""},
		{"whitespace minRequired skips", "v0.1.0", "   ", ""},
		{"dev allowed with valid minRequired", "dev", "0.4.0", ""},
		{"DEV uppercase allowed", "DEV", "v0.4.0", ""},
		{"empty current allowed", "", "0.4.0", ""},
		{"invalid minRequired rejected even for dev", "dev", "0.4", "minVersion"},
		{"invalid minRequired rejected even for empty current", "", "not-a-ver", "minVersion"},
		{"equal version passes", "v0.4.0", "0.4.0", ""},
		{"equal with build metadata passes", "0.4.0+sha.abc", "v0.4.0", ""},
		{"higher version passes", "v0.5.0", "0.4.0", ""},
		{"release satisfies prerelease min", "v0.4.0", "0.4.0-rc.1", ""},
		{"prerelease below release rejected", "v0.4.0-rc.1", "0.4.0", "upgrade"},
		{"lower version rejected", "v0.3.9", "0.4.0", "upgrade"},
		{"invalid non-dev current rejected", "nightly", "0.4.0", "invalid"},
	}
	for _, tc := range checkCases {
		t.Run("check_"+tc.name, func(t *testing.T) {
			err := shared.CheckMinVersion(tc.current, tc.minRequired)
			if tc.wantErrPart == "" {
				if err != nil {
					t.Fatalf("CheckMinVersion(%q, %q) unexpected error: %v", tc.current, tc.minRequired, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("CheckMinVersion(%q, %q) = %v, want error containing %q", tc.current, tc.minRequired, err, tc.wantErrPart)
			}
		})
	}
}

func TestConfig_OptionalBoardAndMinVersion(t *testing.T) {
	origVersion := shared.Version
	t.Cleanup(func() {
		shared.Version = origVersion
	})
	shared.Version = "dev"

	tmpDir := t.TempDir()
	writeAndLoad := func(name, content string) (*shared.Config, error) {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return shared.LoadConfigFromFile(tmpDir, p)
	}

	const coreValid = `issue:
  exemptLabels:
    - custom:exempt
  contract:
    scope: [a]
pr:
  targetBranch: main
  exemptLabels:
    - custom:pr-exempt
  contract:
    issue: "#1"
`

	// 1. Omitted board, null board, and empty mapping board: {} all pass with HasBoard() == false
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{"omitted", coreValid},
		{"null", "board: null\n" + coreValid},
		{"empty_scalar", "board:\n" + coreValid},
		{"empty_map", "board: {}\n" + coreValid},
	} {
		t.Run("boardless_"+tc.name, func(t *testing.T) {
			cfg, err := writeAndLoad("boardless-"+tc.name+".yaml", tc.yaml)
			if err != nil {
				t.Fatalf("expected boardless config (%s) to pass, got: %v", tc.name, err)
			}
			if cfg.HasBoard() || cfg.Board != nil {
				t.Fatalf("expected HasBoard()==false and Board==nil, got: %+v", cfg.Board)
			}
		})
	}

	// nil *Config HasBoard() safety
	var nilCfg *shared.Config
	if nilCfg.HasBoard() {
		t.Fatal("nil *Config.HasBoard() must return false")
	}

	// 2. Partial board configs MUST all fail strict validation
	partialCases := []struct {
		name        string
		boardYAML   string
		wantErrPart string
	}{
		{
			name:        "only_projectNumber_zero",
			boardYAML:   "board:\n  projectNumber: 0\n",
			wantErrPart: "board.owner",
		},
		{
			name:        "only_empty_owner",
			boardYAML:   "board:\n  owner: \"\"\n",
			wantErrPart: "board.owner",
		},
		{
			name:        "only_owner",
			boardYAML:   "board:\n  owner: MyOrg\n",
			wantErrPart: "board.projectNumber",
		},
		{
			name:        "owner_and_nonpositive_projectNumber",
			boardYAML:   "board:\n  owner: MyOrg\n  projectNumber: 0\n",
			wantErrPart: "board.projectNumber",
		},
		{
			name:        "missing_statusField",
			boardYAML:   "board:\n  owner: MyOrg\n  projectNumber: 3\n",
			wantErrPart: "board.statusField",
		},
		{
			name:        "missing_statuses_done",
			boardYAML:   "board:\n  owner: MyOrg\n  projectNumber: 3\n  statusField: Status\n  statuses:\n    todo: Todo\n    in-progress: In Progress\n",
			wantErrPart: "board.statuses.done",
		},
		{
			name:        "unknown_field_inside_board",
			boardYAML:   "board:\n  unknownBoardKey: 123\n",
			wantErrPart: "unknownBoardKey",
		},
	}
	for _, tc := range partialCases {
		t.Run("partial_board_"+tc.name, func(t *testing.T) {
			if _, err := writeAndLoad("partial-"+tc.name+".yaml", tc.boardYAML+coreValid); err == nil || !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErrPart, err)
			}
		})
	}

	// 3. minVersion validation through LoadConfigFromFile
	if _, err := writeAndLoad("bad-minver.yaml", "minVersion: \"0.4\"\n"+coreValid); err == nil || !strings.Contains(err.Error(), "minVersion") {
		t.Fatalf("expected invalid minVersion to fail even on dev build, got: %v", err)
	}

	if cfg, err := writeAndLoad("ok-minver-dev.yaml", "minVersion: \"v0.4.0\"\n"+coreValid); err != nil || cfg.MinVersion != "v0.4.0" {
		t.Fatalf("expected dev build to pass valid minVersion, got cfg=%+v err=%v", cfg, err)
	}

	shared.Version = "v0.3.9"
	if _, err := writeAndLoad("low-version.yaml", "minVersion: \"0.4.0\"\n"+coreValid); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatalf("expected version below minVersion to fail with upgrade prompt, got: %v", err)
	}

	shared.Version = "v0.4.0"
	if _, err := writeAndLoad("exact-version.yaml", "minVersion: \"0.4.0\"\n"+coreValid); err != nil {
		t.Fatalf("expected exact version to satisfy minVersion, got: %v", err)
	}

	shared.Version = "v0.5.0"
	if _, err := writeAndLoad("higher-version.yaml", "minVersion: \"v0.4.0\"\n"+coreValid); err != nil {
		t.Fatalf("expected higher version to satisfy minVersion, got: %v", err)
	}
}

func setupBoardlessTestRepo(t *testing.T) (string, *shared.Config) {
	t.Helper()
	repoRoot := t.TempDir()
	cfgYAML := `issue:
  exemptLabels:
    - agent:meta
    - exempt:trivial
  contract:
    scope: [a]
    invariants: [b]
    non_goals: [c]
    acceptance: [d]
pr:
  targetBranch: dev
  exemptLabels:
    - exempt:trivial
  contract:
    issue: "#1"
    deviations: none
    evidence: [ok]
`
	cfgPath := filepath.Join(repoRoot, "andon.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"design", "implement", "ci", "review", "manage"} {
		roleDir := filepath.Join(repoRoot, ".agents", "skills", "andon-"+role)
		if err := os.MkdirAll(roleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roleDir, "SKILL.md"), []byte("# Role "+role+"\nGuide text"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := shared.LoadConfigFromFile(repoRoot, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HasBoard() {
		t.Fatal("setupBoardlessTestRepo expected HasBoard() == false")
	}
	return repoRoot, cfg
}

func TestBoardHelpers_DefensiveNilBoardGuard(t *testing.T) {
	_, cfg := setupBoardlessTestRepo(t)
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		t.Fatalf("unexpected external command when board is unconfigured: %s %v", name, args)
		return "", "", errors.New("unexpected")
	})
	defer restore()

	if _, err := issue.LoadProjectMeta(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "andon.yaml.board") {
		t.Fatalf("LoadProjectMeta expected clear board error, got: %v", err)
	}
	if err := issue.AddAndSetStatus(context.Background(), cfg, "https://github.com/o/r/issues/1", "todo", nil); err == nil || !strings.Contains(err.Error(), "andon.yaml.board") {
		t.Fatalf("AddAndSetStatus expected clear board error, got: %v", err)
	}
	if _, err := issue.LoadProjectMeta(context.Background(), nil); err == nil {
		t.Fatal("LoadProjectMeta(nil) expected error")
	}
	if err := issue.AddAndSetStatus(context.Background(), nil, "https://github.com/o/r/issues/1", "todo", nil); err == nil {
		t.Fatal("AddAndSetStatus(nil) expected error")
	}
}

func TestBoardlessMode_IssueCommands(t *testing.T) {
	repoRoot, _ := setupBoardlessTestRepo(t)
	bodyPath := filepath.Join(repoRoot, "issue.md")
	validBody := "```yaml\nscope: [a]\ninvariants: [b]\nnon_goals: [c]\nacceptance: [d]\n```\n\n## Goal\n"
	if err := os.WriteFile(bodyPath, []byte(validBody), 0o644); err != nil {
		t.Fatal(err)
	}
	badBodyPath := filepath.Join(repoRoot, "bad-issue.md")
	if err := os.WriteFile(badBodyPath, []byte("no yaml contract"), 0o644); err != nil {
		t.Fatal(err)
	}

	var ghCalls []string
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if name == "gh" {
			ghCalls = append(ghCalls, cmdStr)
		}
		if strings.HasPrefix(cmdStr, "gh project ") {
			t.Fatalf("boardless mode must never invoke gh project: %s", cmdStr)
		}
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue create"):
			return "https://github.com/TestOwner/Repo/issues/101", "", nil
		case strings.HasPrefix(cmdStr, "gh issue view"):
			return `{"number":101,"url":"https://github.com/TestOwner/Repo/issues/101","labels":[]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh issue edit"):
			return "", "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	// 1. issue create still enforces YAML contract in boardless mode
	cBad := issue.NewCommand()
	cBad.SetArgs([]string{"create", "--title", "Bad", "--body-file", badBodyPath})
	if err := cBad.Execute(); err == nil || !strings.Contains(err.Error(), "contract block") {
		t.Fatalf("expected invalid contract to fail in boardless mode, got: %v", err)
	}

	// 2. issue create --dry-run skips board, has status: null, no gh project commands
	stdout, stderr, err := captureOutputs(t, func() error {
		c := issue.NewCommand()
		c.SetArgs([]string{"create", "--title", "Boardless Dry", "--body-file", bodyPath, "--dry-run"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("issue create --dry-run failed: %v", err)
	}
	if stderr != "" {
		t.Fatalf("expected empty stderr when --status not explicitly set, got: %q", stderr)
	}
	var dryPayload struct {
		DryRun   bool       `json:"dryRun"`
		Action   string     `json:"action"`
		Exempt   bool       `json:"exempt"`
		Status   any        `json:"status"`
		Commands [][]string `json:"commands"`
	}
	if err := json.Unmarshal([]byte(stdout), &dryPayload); err != nil {
		t.Fatalf("invalid dry-run JSON %q: %v", stdout, err)
	}
	if !dryPayload.DryRun || dryPayload.Status != nil || len(dryPayload.Commands) != 1 {
		t.Fatalf("unexpected boardless dry-run payload: %+v", dryPayload)
	}
	for _, cmd := range dryPayload.Commands {
		if len(cmd) >= 2 && cmd[0] == "gh" && cmd[1] == "project" {
			t.Fatalf("dry-run commands must not include gh project: %+v", dryPayload.Commands)
		}
	}

	// 3. issue create real run skips board sync and prints clear message
	stdout, stderr, err = captureOutputs(t, func() error {
		c := issue.NewCommand()
		c.SetArgs([]string{"create", "--title", "Boardless Real", "--body-file", bodyPath})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("issue create failed: %v", err)
	}
	if !strings.Contains(stdout, "no board configured") || !strings.Contains(stdout, "issues/101") {
		t.Fatalf("unexpected stdout: %q", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}

	// 4. issue create with explicit --status warns gently on stderr without blocking
	stdout, stderr, err = captureOutputs(t, func() error {
		c := issue.NewCommand()
		c.SetArgs([]string{"create", "--title", "Boardless Explicit Status", "--body-file", bodyPath, "--status", "done"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("issue create with explicit --status should not fail in boardless mode, got: %v", err)
	}
	if !strings.Contains(stderr, "andon.yaml.board is not configured") {
		t.Fatalf("expected gentle stderr warning for explicit --status, got: %q", stderr)
	}
	if !strings.Contains(stdout, "issues/101") {
		t.Fatalf("unexpected stdout: %q", stdout)
	}

	// 5. issue create with exempt label does not panic or reference Project #0
	stdout, _, err = captureOutputs(t, func() error {
		c := issue.NewCommand()
		c.SetArgs([]string{"create", "--title", "Boardless Exempt", "--body-file", badBodyPath, "--label", "exempt:trivial"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("exempt issue create failed in boardless mode: %v", err)
	}
	if strings.Contains(stdout, "Project #") || !strings.Contains(stdout, "no board configured") {
		t.Fatalf("unexpected exempt stdout in boardless mode: %q", stdout)
	}

	// 6. issue update works cleanly in boardless mode
	stdout, _, err = captureOutputs(t, func() error {
		c := issue.NewCommand()
		c.SetArgs([]string{"update", "101", "--body-file", bodyPath})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("issue update failed in boardless mode: %v", err)
	}
	if !strings.Contains(stdout, "Updated Issue #101") {
		t.Fatalf("unexpected issue update stdout: %q", stdout)
	}

	// 7. issue status returns clear error without making any gh calls
	ghCallsBeforeStatus := len(ghCalls)
	cStatus := issue.NewCommand()
	cStatus.SetArgs([]string{"status", "101", "done"})
	err = cStatus.Execute()
	if err == nil || !strings.Contains(err.Error(), "andon.yaml.board") {
		t.Fatalf("issue status expected boardless error, got: %v", err)
	}
	if len(ghCalls) != ghCallsBeforeStatus {
		t.Fatalf("issue status must not call gh when board is unconfigured, calls=%v", ghCalls[ghCallsBeforeStatus:])
	}
}

func TestBoardlessMode_PRCloseAndTaskImplement(t *testing.T) {
	repoRoot, _ := setupBoardlessTestRepo(t)
	validIssueBody := "```yaml\\nscope: [a]\\ninvariants: [b]\\nnon_goals: [c]\\nacceptance: [d]\\n```\\n\\n## Goal"
	validPRBody := "```yaml\\nissue: \\\"#77\\\"\\ndeviations: none\\nevidence: [ok]\\n```\\n"

	prReviewJSON := `[{"state":"APPROVED","body":"## Verdict: APPROVE","submittedAt":"2026-11-29T10:00:00Z","commit":{"oid":"head1234"}}]`
	issueLabelsJSON := "[]"

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		if strings.HasPrefix(cmdStr, "gh project ") {
			t.Fatalf("boardless mode must never invoke gh project: %s", cmdStr)
		}
		switch {
		case cmdStr == "git rev-parse --show-toplevel":
			return repoRoot, "", nil
		case strings.HasPrefix(cmdStr, "gh issue view"):
			return `{"number":77,"title":"Boardless task","body":"` + validIssueBody + `","url":"https://github.com/TestOwner/Repo/issues/77","state":"OPEN","labels":` + issueLabelsJSON + `}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr view"):
			return `{"number":88,"url":"https://github.com/TestOwner/Repo/pull/88","body":"` + validPRBody + `","state":"OPEN","isDraft":false,"isCrossRepository":false,"baseRefName":"dev","headRefName":"feat/77","headRefOid":"head1234","reviewDecision":"APPROVED","reviews":` + prReviewJSON + `,"comments":[],"statusCheckRollup":[{"__typename":"CheckRun","name":"CI","status":"COMPLETED","conclusion":"SUCCESS"}]}`, "", nil
		case strings.HasPrefix(cmdStr, "gh pr merge"), strings.HasPrefix(cmdStr, "gh issue close"), strings.HasPrefix(cmdStr, "git push"), strings.HasPrefix(cmdStr, "git branch"):
			return "", "", nil
		default:
			return "", "", nil
		}
	})
	defer restore()

	// 1. pr close still enforces review approval gate in boardless mode
	prReviewJSON = "[]"
	cReject := pr.NewCommand()
	cReject.SetArgs([]string{"close", "77", "88"})
	if err := cReject.Execute(); err == nil || !strings.Contains(err.Error(), "review gate failed") {
		t.Fatalf("expected boardless pr close to enforce review gate, got: %v", err)
	}
	prReviewJSON = `[{"state":"APPROVED","body":"## Verdict: APPROVE","submittedAt":"2026-11-29T10:00:00Z","commit":{"oid":"head1234"}}]`

	// 2. pr close --dry-run skips LoadProjectMeta and contains no gh project commands
	stdout, _, err := captureOutputs(t, func() error {
		c := pr.NewCommand()
		c.SetArgs([]string{"close", "77", "88", "--dry-run"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("pr close --dry-run failed: %v", err)
	}
	var closeDry struct {
		DryRun   bool       `json:"dryRun"`
		Commands [][]string `json:"commands"`
	}
	if err := json.Unmarshal([]byte(stdout), &closeDry); err != nil {
		t.Fatalf("invalid pr close dry-run JSON %q: %v", stdout, err)
	}
	if !closeDry.DryRun || len(closeDry.Commands) == 0 {
		t.Fatalf("unexpected pr close dry-run payload: %+v", closeDry)
	}
	for _, cmd := range closeDry.Commands {
		if len(cmd) >= 2 && cmd[0] == "gh" && cmd[1] == "project" {
			t.Fatalf("pr close --dry-run must not contain gh project: %+v", closeDry.Commands)
		}
	}

	// 2. pr close real run succeeds without board sync and prints adapted message
	stdout, stderr, err := captureOutputs(t, func() error {
		c := pr.NewCommand()
		c.SetArgs([]string{"close", "77", "88"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("pr close failed: %v", err)
	}
	if strings.Contains(stdout, "Project #") || !strings.Contains(stdout, "no board configured") {
		t.Fatalf("unexpected pr close stdout: %q", stdout)
	}
	if stderr != "" {
		t.Fatalf("unexpected pr close stderr: %q", stderr)
	}

	// 3. pr close with exempt issue in boardless mode also succeeds cleanly
	issueLabelsJSON = `[{"name":"exempt:trivial"}]`
	stdout, _, err = captureOutputs(t, func() error {
		c := pr.NewCommand()
		c.SetArgs([]string{"close", "77", "88"})
		return c.Execute()
	})
	issueLabelsJSON = "[]"
	if err != nil {
		t.Fatalf("pr close exempt issue failed: %v", err)
	}
	if strings.Contains(stdout, "Project #") || !strings.Contains(stdout, "exempt Issue #77") {
		t.Fatalf("unexpected pr close exempt stdout: %q", stdout)
	}

	// 4. task implement --dry-run reports statusSyncPlanned=false
	stdout, stderr, err = captureOutputs(t, func() error {
		c := task.NewCommand()
		c.SetArgs([]string{"implement", "77", "--dry-run"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement --dry-run failed: %v", err)
	}
	if stderr != "" {
		t.Fatalf("unexpected task implement --dry-run stderr: %q", stderr)
	}
	var taskDry struct {
		DryRun            bool `json:"dryRun"`
		StatusSyncPlanned bool `json:"statusSyncPlanned"`
	}
	if err := json.Unmarshal([]byte(stdout), &taskDry); err != nil {
		t.Fatalf("invalid task dry-run JSON %q: %v", stdout, err)
	}
	if !taskDry.DryRun || taskDry.StatusSyncPlanned {
		t.Fatalf("expected statusSyncPlanned=false in boardless mode, got: %+v", taskDry)
	}

	// 5. task implement --json reports statusSynced=false and prints zero warnings on stderr
	stdout, stderr, err = captureOutputs(t, func() error {
		c := task.NewCommand()
		c.SetArgs([]string{"implement", "77", "--json"})
		return c.Execute()
	})
	if err != nil {
		t.Fatalf("task implement --json failed: %v", err)
	}
	if stderr != "" {
		t.Fatalf("boardless task implement must not print board warnings to stderr, got: %q", stderr)
	}
	var taskRes struct {
		Issue        int  `json:"issue"`
		StatusSynced bool `json:"statusSynced"`
	}
	if err := json.Unmarshal([]byte(stdout), &taskRes); err != nil {
		t.Fatalf("invalid task --json output %q: %v", stdout, err)
	}
	if taskRes.Issue != 77 || taskRes.StatusSynced {
		t.Fatalf("expected issue=77 statusSynced=false, got: %+v", taskRes)
	}
}

func TestHook_LoadExemptLabels_BoardlessAndMinVersionFailOpen(t *testing.T) {
	origVersion := shared.Version
	t.Cleanup(func() {
		shared.Version = origVersion
	})
	shared.Version = "v0.4.0"

	tmpDir := t.TempDir()

	// 1. Boardless andon.yaml loads custom exemptLabels instead of falling back to defaults
	boardlessPath := filepath.Join(tmpDir, "boardless.yaml")
	boardlessYAML := `minVersion: "0.4.0"
issue:
  exemptLabels:
    - custom:issue-exempt
  contract:
    scope: [a]
pr:
  targetBranch: main
  exemptLabels:
    - custom:pr-exempt
  contract:
    issue: "#1"
`
	if err := os.WriteFile(boardlessPath, []byte(boardlessYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	got := hook.LoadExemptLabelsFromFile(boardlessPath)
	if !reflect.DeepEqual(got.Issue, []string{"custom:issue-exempt"}) || !reflect.DeepEqual(got.PR, []string{"custom:pr-exempt"}) {
		t.Fatalf("expected custom exemptLabels from boardless andon.yaml, got: %+v", got)
	}

	// 2. minVersion not satisfied -> fail-open fallback to DefaultExemptLabels
	shared.Version = "v0.3.0"
	fallback := hook.LoadExemptLabelsFromFile(boardlessPath)
	wantDef := hook.DefaultExemptLabels()
	if !reflect.DeepEqual(fallback, wantDef) {
		t.Fatalf("expected fail-open DefaultExemptLabels when minVersion unsatisfied, got: %+v, want: %+v", fallback, wantDef)
	}

	// 3. Partial board -> fail-open fallback to DefaultExemptLabels
	shared.Version = "dev"
	partialPath := filepath.Join(tmpDir, "partial.yaml")
	partialYAML := `board:
  owner: OnlyOwner
issue:
  exemptLabels:
    - custom:issue-exempt
  contract:
    scope: [a]
pr:
  targetBranch: main
  contract:
    issue: "#1"
`
	if err := os.WriteFile(partialPath, []byte(partialYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	partialFallback := hook.LoadExemptLabelsFromFile(partialPath)
	if !reflect.DeepEqual(partialFallback, wantDef) {
		t.Fatalf("expected fail-open DefaultExemptLabels for partial board, got: %+v", partialFallback)
	}
}
