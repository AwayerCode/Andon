package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/ui/menubar"
	"github.com/AwayerCode/Andon/source/workspace"
)

func TestHookEvaluate_WindowsExtensionsAndCaseInsensitivity(t *testing.T) {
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
	implTranscript := writeTranscriptJSONL(t, tmpDir, "impl.jsonl", []string{
		userInputLine(t, "# Task: Implement Issue #20\n\n- Target Issue: #20"),
	})
	readonlyTranscript := writeTranscriptJSONL(t, tmpDir, "verify-readonly.jsonl", []string{
		userInputLine(t, "# Task: Verify PR #21 for Issue #20\n- Workspace Mode: readonly"),
	})

	cases := []struct {
		name       string
		transcript string
		cmd        string
		want       string
	}{
		// Readonly review worker blocked on Windows git.exe / GIT.EXE / gh.exe / andon.exe
		{
			name:       "readonly denies git.exe checkout",
			transcript: readonlyTranscript,
			cmd:        "git.exe checkout main",
			want:       "deny",
		},
		{
			name:       "readonly denies GIT.EXE reset --hard",
			transcript: readonlyTranscript,
			cmd:        "GIT.EXE reset --hard HEAD",
			want:       "deny",
		},
		{
			name:       "readonly denies quoted Windows git.exe commit",
			transcript: readonlyTranscript,
			cmd:        `"C:\Program Files\Git\cmd\git.exe" commit -m "wip"`,
			want:       "deny",
		},
		{
			name:       "readonly denies git.cmd switch",
			transcript: readonlyTranscript,
			cmd:        `C:\Tools\git.cmd switch dev`,
			want:       "deny",
		},
		{
			name:       "readonly allows GIT.EXE diff",
			transcript: readonlyTranscript,
			cmd:        "GIT.EXE diff HEAD~1",
			want:       "allow",
		},
		{
			name:       "readonly denies GH.EXE pr checkout",
			transcript: readonlyTranscript,
			cmd:        `"C:\Program Files\GitHub CLI\GH.EXE" pr checkout 21`,
			want:       "deny",
		},
		{
			name:       "readonly denies ANDON.EXE worktree setup",
			transcript: readonlyTranscript,
			cmd:        "ANDON.EXE worktree setup",
			want:       "deny",
		},
		{
			name:       "readonly denies andon.exe pr create",
			transcript: readonlyTranscript,
			cmd:        `C:\Tools\andon.exe pr create --title x --body-file a.md`,
			want:       "deny",
		},
		// Implementer worker blocked on Windows andon.exe close / merge / task
		{
			name:       "implementer denies andon.exe pr close",
			transcript: implTranscript,
			cmd:        "andon.exe pr close 20 21",
			want:       "deny",
		},
		{
			name:       "implementer denies ANDON.EXE pr close --force",
			transcript: implTranscript,
			cmd:        `"C:\Program Files\Andon\ANDON.EXE" pr close 20 21 --force`,
			want:       "deny",
		},
		{
			name:       "implementer denies andon.bat pr merge",
			transcript: implTranscript,
			cmd:        "andon.bat pr merge 21",
			want:       "deny",
		},
		{
			name:       "implementer denies ANDON.CMD task implement",
			transcript: implTranscript,
			cmd:        "ANDON.CMD task implement 20",
			want:       "deny",
		},
		{
			name:       "implementer allows git.exe commit",
			transcript: implTranscript,
			cmd:        "git.exe commit -m 'feat: issue 20'",
			want:       "allow",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := hook.Evaluate(makeRoleRunCmd(tc.cmd, tmpDir, tc.transcript), hook.DefaultExemptLabels)
			if got.Decision != tc.want {
				t.Fatalf("cmd=%q: got %q (%q), want %q", tc.cmd, got.Decision, got.Reason, tc.want)
			}
		})
	}
}

func TestHookEvaluate_FastPathUppercaseLazyLoad(t *testing.T) {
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

func TestCrossPlatform_MenubarDisabledNoopAndSocketPath(t *testing.T) {
	wantSock := filepath.Join(os.TempDir(), fmt.Sprintf("andon-menubar-%d.sock", os.Getuid()))
	if got := menubar.DefaultSocketPath(); got != wantSock {
		t.Fatalf("DefaultSocketPath() = %q, want %q", got, wantSock)
	}

	sockPath := filepath.Join(t.TempDir(), "should-not-exist.sock")
	fgCalled := false
	err := menubar.Run(context.Background(), nil, menubar.Options{
		Enabled:    false,
		SocketPath: sockPath,
	}, func(_ context.Context) error {
		fgCalled = true
		return nil
	})
	if err != nil {
		t.Fatalf("menubar.Run(Enabled=false) returned error: %v", err)
	}
	if !fgCalled {
		t.Fatal("expected foreground callback to run when menubar is disabled")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("disabled menubar must not create socket %s, stat err=%v", sockPath, err)
	}
}
