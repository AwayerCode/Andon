package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func TestHookEvaluate_WindowsExtensionsAndCaseInsensitivity(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	cases := []struct {
		name           string
		cmd            string
		wantDecision   string
		wantReasonPart string
	}{
		// gh variants: suffixes, case, paths, quotes, PowerShell call operator
		{
			name:           "deny gh.exe issue create",
			cmd:            "gh.exe issue create --title x --body-file /tmp/a.md",
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny GH.EXE issue create",
			cmd:            "GH.EXE issue create --title x",
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny gh.cmd pr create",
			cmd:            "gh.cmd pr create --title x",
			wantDecision:   "deny",
			wantReasonPart: "andon pr create",
		},
		{
			name:           "deny GH.BAT pr merge",
			cmd:            "GH.BAT pr merge 42 --squash",
			wantDecision:   "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:           "deny Gh.Exe issue edit --body",
			cmd:            "Gh.Exe issue edit 20 --body 'hack'",
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny GH.EXE issue edit task::implement",
			cmd:            "GH.EXE issue edit 20 --add-label task::implement",
			wantDecision:   "deny",
			wantReasonPart: "task::*",
		},
		{
			name:           "deny gh.cmd issue edit status::block",
			cmd:            `C:\Tools\gh.cmd issue edit 20 --add-label status::block`,
			wantDecision:   "deny",
			wantReasonPart: "status::*",
		},
		{
			name:           "deny double-quoted Windows path with spaces",
			cmd:            `"C:\Program Files\GitHub CLI\gh.exe" issue create --title x`,
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny double-quoted Windows path with uppercase GH.EXE",
			cmd:            `"C:\Program Files\GitHub CLI\GH.EXE" pr merge 99`,
			wantDecision:   "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:           "deny escaped-backslash quoted Windows path",
			cmd:            `"C:\\Program Files\\GitHub CLI\\gh.exe" pr create --title x`,
			wantDecision:   "deny",
			wantReasonPart: "andon pr create",
		},
		{
			name:           "deny single-quoted Windows path with spaces",
			cmd:            `'C:\Program Files\GitHub CLI\gh.exe' issue edit 1 -F body.md`,
			wantDecision:   "deny",
			wantReasonPart: "andon issue update",
		},
		{
			name:           "deny PowerShell call operator with quoted Windows path",
			cmd:            `& "C:\Program Files\GitHub CLI\gh.exe" issue create --title x`,
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny forward-slash Windows path with spaces",
			cmd:            `"C:/Program Files/GitHub CLI/gh.exe" pr merge 10`,
			wantDecision:   "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:           "deny unquoted Windows drive path",
			cmd:            `C:\Tools\gh.exe pr merge 12`,
			wantDecision:   "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:           "deny unquoted Windows relative dot path",
			cmd:            `.\gh.exe issue create --title x`,
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny unquoted Windows relative parent path",
			cmd:            `..\bin\GH.CMD pr create --title x`,
			wantDecision:   "deny",
			wantReasonPart: "andon pr create",
		},
		{
			name:           "deny unix path with uppercase GH.EXE",
			cmd:            `/usr/bin/GH.EXE issue create --title x`,
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		{
			name:           "deny CRLF compound command with GH.EXE",
			cmd:            "echo start\r\nC:\\Tools\\GH.EXE pr merge 1",
			wantDecision:   "deny",
			wantReasonPart: "andon pr close",
		},
		{
			name:           "deny chained command with uppercase GH.EXE",
			cmd:            "echo ok && GH.EXE issue create -t foo",
			wantDecision:   "deny",
			wantReasonPart: "andon issue create",
		},
		// andon.exe / ANDON.EXE coordinator force_ask
		{
			name:           "force_ask andon.exe pr close --force",
			cmd:            "andon.exe pr close 20 21 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "force_ask ANDON.EXE pr close --force",
			cmd:            "ANDON.EXE pr close 20 21 --force",
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "force_ask quoted Windows andon.exe pr close --force",
			cmd:            `"C:\Program Files\Andon\andon.exe" pr close 20 21 --force`,
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "force_ask andon.cmd pr close --force",
			cmd:            `C:\Tools\andon.cmd pr close 20 21 --force`,
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		{
			name:           "force_ask ANDON.BAT pr close --force",
			cmd:            `.\bin\ANDON.BAT pr close 20 21 --force`,
			wantDecision:   "force_ask",
			wantReasonPart: "--force",
		},
		// Safe cases and exempt labels with Windows binary names
		{
			name:         "allow GH.EXE issue create with exempt label",
			cmd:          `GH.EXE issue create --title x --label exempt:trivial`,
			wantDecision: "allow",
		},
		{
			name:         "allow gh.exe help query",
			cmd:          `gh.exe pr merge --help`,
			wantDecision: "allow",
		},
		{
			name:         "allow unrelated binary ending with gh.exe",
			cmd:          `mygh.exe issue create --title x`,
			wantDecision: "allow",
		},
		{
			name:         "allow gh.exe.bak non-matching extension",
			cmd:          `gh.exe.bak pr merge 1`,
			wantDecision: "allow",
		},
		{
			name:         "allow quoted uppercase GH.EXE inside echo",
			cmd:          `echo "GH.EXE pr merge 1"`,
			wantDecision: "allow",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRunCommandPayload(tc.cmd), hook.DefaultExemptLabels)
			if got.Decision != tc.wantDecision {
				t.Fatalf("cmd=%q: got decision=%q (reason=%q), want %q", tc.cmd, got.Decision, got.Reason, tc.wantDecision)
			}
			if tc.wantReasonPart != "" && !strings.Contains(got.Reason, tc.wantReasonPart) {
				t.Fatalf("cmd=%q: reason %q does not contain %q", tc.cmd, got.Reason, tc.wantReasonPart)
			}
		})
	}
}

func TestHookEvaluate_WindowsRoleGuardsForGitAndAndon(t *testing.T) {
	tmpDir := t.TempDir()

	cases := []struct {
		name  string
		role  string
		issue string
		cmd   string
		want  string
	}{
		// Design role status::block escalation and anti-bypass on Windows binaries
		{
			name:  "design allows GH.EXE status::block on bound issue",
			role:  "design",
			issue: "20",
			cmd:   `"C:\Program Files\GitHub CLI\GH.EXE" issue edit 20 --add-label status::block --remove-label status::in-progress`,
			want:  "allow",
		},
		{
			name:  "design allows gh.exe status::block removing status::todo on bound issue",
			role:  "design",
			issue: "20",
			cmd:   "gh.exe issue edit 20 --add-label status::block --remove-label status::todo",
			want:  "allow",
		},
		{
			name:  "design denies GH.EXE status::block on unbound issue",
			role:  "design",
			issue: "20",
			cmd:   "GH.EXE issue edit 99 --add-label status::block",
			want:  "deny",
		},
		{
			name:  "design denies gh.exe task::implement mutation",
			role:  "design",
			issue: "20",
			cmd:   "gh.exe issue edit 20 --add-label task::implement",
			want:  "deny",
		},
		{
			name:  "design denies ANDON.EXE issue unblock",
			role:  "design",
			issue: "20",
			cmd:   "ANDON.EXE issue unblock 20",
			want:  "deny",
		},
		// Read-only verify role blocked on Windows git.exe / GIT.EXE / gh.exe / andon.exe
		{
			name: "readonly denies git.exe checkout",
			role: "verify-readonly",
			cmd:  "git.exe checkout main",
			want: "deny",
		},
		{
			name: "readonly denies GIT.EXE reset --hard",
			role: "verify",
			cmd:  "GIT.EXE reset --hard HEAD",
			want: "deny",
		},
		{
			name: "readonly denies quoted Windows git.exe commit",
			role: "verify-readonly",
			cmd:  `"C:\Program Files\Git\cmd\git.exe" commit -m "wip"`,
			want: "deny",
		},
		{
			name: "readonly denies git.cmd switch",
			role: "verify-readonly",
			cmd:  `C:\Tools\git.cmd switch dev`,
			want: "deny",
		},
		{
			name: "readonly allows GIT.EXE diff",
			role: "verify-readonly",
			cmd:  "GIT.EXE diff HEAD~1",
			want: "allow",
		},
		{
			name: "readonly denies GH.EXE pr checkout",
			role: "verify-readonly",
			cmd:  `"C:\Program Files\GitHub CLI\GH.EXE" pr checkout 21`,
			want: "deny",
		},
		{
			name: "readonly denies ANDON.EXE worktree setup",
			role: "verify-readonly",
			cmd:  "ANDON.EXE worktree setup",
			want: "deny",
		},
		{
			name: "readonly denies andon.exe pr create",
			role: "verify-readonly",
			cmd:  `C:\Tools\andon.exe pr create --title x --body-file a.md`,
			want: "deny",
		},
		{
			name: "readonly allows gated andon.exe pr close",
			role: "verify",
			cmd:  "andon.exe pr close 20 21",
			want: "allow",
		},
		{
			name: "readonly denies ANDON.EXE pr close --force",
			role: "verify",
			cmd:  `"C:\Program Files\Andon\ANDON.EXE" pr close 20 21 --force`,
			want: "deny",
		},
		// Implement role blocked on Windows andon.exe close / merge / loop / gh.exe review
		{
			name: "implement denies andon.exe pr close",
			role: "implement",
			cmd:  "andon.exe pr close 20 21",
			want: "deny",
		},
		{
			name: "implement denies ANDON.EXE pr close --force",
			role: "implement",
			cmd:  `"C:\Program Files\Andon\ANDON.EXE" pr close 20 21 --force`,
			want: "deny",
		},
		{
			name: "implement denies andon.bat pr merge",
			role: "implement",
			cmd:  "andon.bat pr merge 21",
			want: "deny",
		},
		{
			name: "implement denies ANDON.CMD loop verify",
			role: "implement",
			cmd:  "ANDON.CMD loop verify --once",
			want: "deny",
		},
		{
			name: "implement denies GH.EXE pr review",
			role: "implement",
			cmd:  `"C:\Program Files\GitHub CLI\GH.EXE" pr review 21 --approve`,
			want: "deny",
		},
		{
			name: "implement allows git.exe commit",
			role: "implement",
			cmd:  "git.exe commit -m 'feat: issue 20'",
			want: "allow",
		},
		// Unknown non-empty ANDON_ROLE fails closed to RoleVerifyReadonly on Windows binaries
		{
			name: "unknown role fails closed and denies git.exe checkout",
			role: "invalid-role",
			cmd:  "git.exe checkout main",
			want: "deny",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(hook.EnvAndonRole, tc.role)
			t.Setenv(hook.EnvAndonIssue, tc.issue)
			got := hook.Evaluate(makeCwdRunCmd(tc.cmd, tmpDir), hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("role=%q issue=%q cmd=%q: got %q (%q), want %q", tc.role, tc.issue, tc.cmd, got.Decision, got.Reason, tc.want)
			}
		})
	}
}

func TestHookEvaluate_FastPathUppercaseLazyLoad(t *testing.T) {
	t.Setenv(hook.EnvAndonRole, "")
	t.Setenv(hook.EnvAndonIssue, "")
	loadCount := 0
	loader := func() hook.ExemptLabels {
		loadCount++
		return hook.DefaultExemptLabels()
	}

	// Unrelated uppercase command should stay on Fast Path without loading config.
	if got := hook.Evaluate(makeRunCommandPayload("NPM.EXE TEST"), loader); got.Decision != "allow" {
		t.Fatalf("expected allow for unrelated uppercase command, got %+v", got)
	}
	if loadCount != 0 {
		t.Fatalf("expected Fast Path to skip config load, got loadCount=%d", loadCount)
	}

	// Uppercase GH.EXE issue create must NOT be skipped by Fast Path.
	if got := hook.Evaluate(makeRunCommandPayload("GH.EXE issue create --title x"), loader); got.Decision != "deny" {
		t.Fatalf("expected deny for uppercase GH.EXE issue create, got %+v", got)
	}
	if loadCount != 1 {
		t.Fatalf("expected config to load once for GH.EXE issue create, got loadCount=%d", loadCount)
	}
}

func TestValidateCloneDirs_RejectsWindowsDrivePrefixCrossPlatform(t *testing.T) {
	tmpDir := t.TempDir()
	const baseValid = `issue:
  contract: { scope: [a] }
pr:
  targetBranch: main
  contract: { issue: "#1" }
`

	rejected := []struct {
		name string
		dir  string
	}{
		{"uppercase drive slash", "C:/foo"},
		{"lowercase drive slash", "c:/node_modules"},
		{"drive relative uppercase", "D:bar"},
		{"drive relative lowercase", "z:backend/node_modules"},
		{"bare drive colon", "C:"},
		{"dot-slash prefixed drive", "./C:/foo"},
		{"traversal collapsing to drive", "a/../D:/foo"},
		{"nested drive segment", "foo/C:/bar"},
		{"colon in path segment", "foo/bar:baz"},
		{"dot-slash prefixed colon segment", "./foo:bar"},
		{"collapsed colon segment", "a/b:c/../d"},
		{"drive backslash", `C:\foo`},
	}

	for _, tc := range rejected {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			p := filepath.Join(tmpDir, strings.ReplaceAll(tc.name, " ", "_")+".yaml")
			content := baseValid + "worktree:\n  cloneDirs:\n    - " + `"` + strings.ReplaceAll(tc.dir, `\`, `\\`) + `"` + "\n"
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := shared.LoadConfigFromFile(tmpDir, p); err == nil {
				t.Fatalf("expected cloneDirs entry %q to be rejected", tc.dir)
			}
		})
	}

	// Valid relative dirs continue to pass.
	validPath := filepath.Join(tmpDir, "valid.yaml")
	validContent := baseValid + "worktree:\n  cloneDirs:\n    - backend/node_modules\n    - ./web/node_modules\n"
	if err := os.WriteFile(validPath, []byte(validContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := shared.LoadConfigFromFile(tmpDir, validPath)
	if err != nil {
		t.Fatalf("expected valid cloneDirs to pass, got: %v", err)
	}
	if len(cfg.Worktree.CloneDirs) != 2 || cfg.Worktree.CloneDirs[0] != "backend/node_modules" || cfg.Worktree.CloneDirs[1] != "web/node_modules" {
		t.Fatalf("unexpected cleaned cloneDirs: %+v", cfg.Worktree.CloneDirs)
	}
}

func TestWorktree_SamePathParseAndCowArgsCrossPlatform(t *testing.T) {
	sameCases := []struct {
		name string
		goos string
		a    string
		b    string
		want bool
	}{
		{"windows case-insensitive and slash-normalized", "windows", `C:/Users/Dev/Repo`, `c:\users\dev\repo`, true},
		{"windows trailing slash normalized", "windows", `C:\Users\Dev\Repo\`, `C:/Users/Dev/Repo`, true},
		{"windows dot segment normalized", "windows", `C:/Users/Dev/./Repo`, `c:\users\dev\repo`, true},
		{"windows UNC path case-insensitive", "windows", `\\Server\Share\Repo`, `//server/share/repo/`, true},
		{"windows different worktrees", "windows", `C:/Users/Dev/Repo`, `C:/Users/Dev/Repo-wt`, false},
		{"windows empty path", "windows", ``, ``, false},
		{"linux exact match", "linux", `/home/dev/repo`, `/home/dev/repo/`, true},
		{"linux case-sensitive mismatch", "linux", `/home/dev/Repo`, `/home/dev/repo`, false},
		{"darwin exact match", "darwin", `/Users/dev/repo`, `/Users/dev/repo`, true},
		{"darwin case-sensitive mismatch", "darwin", `/Users/dev/Repo`, `/Users/dev/repo`, false},
		{"linux empty path", "linux", ``, `/home/dev/repo`, false},
	}

	for _, tc := range sameCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := workspace.SamePath(tc.goos, tc.a, tc.b); got != tc.want {
				t.Fatalf("SamePath(%q, %q, %q) = %v, want %v", tc.goos, tc.a, tc.b, got, tc.want)
			}
		})
	}

	// Porcelain parser with Windows CRLF and forward-slash paths.
	crlfPorcelain := "worktree C:/Users/Dev/Repo\r\nHEAD 1111111\r\nbranch refs/heads/main\r\n\r\nworktree C:/Users/Dev/Repo-wt\r\nHEAD 2222222\r\n"
	gotMain := workspace.ParseMainWorktreeRoot(crlfPorcelain)
	if gotMain != "C:/Users/Dev/Repo" {
		t.Fatalf("ParseMainWorktreeRoot(CRLF) = %q, want %q", gotMain, "C:/Users/Dev/Repo")
	}
	if !workspace.SamePath("windows", gotMain, `c:\users\dev\repo`) {
		t.Fatalf("expected CRLF main root %q to match Windows repoRoot", gotMain)
	}

	// Windows CoW clone must return error so setup safely skips with warning.
	if args, err := workspace.CowCloneArgs("windows", "src", "tmp"); err == nil || len(args) != 0 {
		t.Fatalf("expected error on windows CoW clone, got args=%v err=%v", args, err)
	}
	if args, err := workspace.CowCloneArgs("darwin", "src", "tmp"); err != nil || strings.Join(args, " ") != "-Rc src tmp" {
		t.Fatalf("unexpected darwin CowCloneArgs: args=%v err=%v", args, err)
	}
	if args, err := workspace.CowCloneArgs("linux", "src", "tmp"); err != nil || strings.Join(args, " ") != "-a --reflink=always src tmp" {
		t.Fatalf("unexpected linux CowCloneArgs: args=%v err=%v", args, err)
	}
}

func TestSharedRepoRootNormalized(t *testing.T) {
	root, err := shared.RepoRoot()
	if err != nil {
		t.Fatalf("shared.RepoRoot() failed: %v", err)
	}
	want := filepath.Clean(filepath.FromSlash(root))
	if root != want {
		t.Fatalf("RepoRoot() = %q, expected normalized %q", root, want)
	}
}
