package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	andon "github.com/AwayerCode/Andon"
	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func TestBuildInfo_DefaultsAndOverrides(t *testing.T) {
	origV, origC, origD := shared.Version, shared.Commit, shared.Date
	t.Cleanup(func() {
		shared.Version, shared.Commit, shared.Date = origV, origC, origD
	})

	shared.Version, shared.Commit, shared.Date = "dev", "none", "unknown"
	info := shared.BuildInfo()
	if info.Version != "dev" || info.Commit != "none" || info.Date != "unknown" {
		t.Fatalf("unexpected default BuildInfo: %+v", info)
	}
	if info.GoVersion == "" || info.OS != runtime.GOOS || info.Arch != runtime.GOARCH {
		t.Fatalf("unexpected runtime fields in BuildInfo: %+v", info)
	}
	if !strings.Contains(info.String(), "andon dev") || !strings.Contains(info.String(), "commit: none") || !strings.Contains(info.String(), "date: unknown") {
		t.Fatalf("unexpected String() output: %q", info.String())
	}

	// Empty injected values fall back to safe defaults
	shared.Version, shared.Commit, shared.Date = "   ", "", " "
	fallback := shared.BuildInfo()
	if fallback.Version != "dev" || fallback.Commit != "none" || fallback.Date != "unknown" {
		t.Fatalf("expected fallback defaults for empty values, got: %+v", fallback)
	}

	// Custom injected values
	shared.Version = "v0.4.0"
	shared.Commit = "deadbeef"
	shared.Date = "2026-05-01T00:00:00Z"
	custom := shared.BuildInfo()
	if custom.Version != "v0.4.0" || custom.Commit != "deadbeef" || custom.Date != "2026-05-01T00:00:00Z" {
		t.Fatalf("unexpected custom BuildInfo: %+v", custom)
	}
	if !strings.Contains(custom.String(), "andon v0.4.0") || !strings.Contains(custom.String(), "deadbeef") || !strings.Contains(custom.String(), "2026-05-01T00:00:00Z") {
		t.Fatalf("unexpected custom String() output: %q", custom.String())
	}
}

func TestCLI_VersionLdflagsAndNonGitGuide(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	// 1. Default build (no ldflags) -> defaults to dev/none/unknown
	defaultBin := filepath.Join(binDir, "andon-default"+ext)
	buildCmd := exec.Command("go", "build", "-o", defaultBin, "./source")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build default failed: %v\n%s", err, out)
	}

	textOut, err := exec.Command(defaultBin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("andon version failed: %v\n%s", err, textOut)
	}
	if !strings.Contains(string(textOut), "andon dev") || !strings.Contains(string(textOut), "commit: none") || !strings.Contains(string(textOut), "date: unknown") {
		t.Fatalf("unexpected default version output: %q", string(textOut))
	}

	jsonOut, err := exec.Command(defaultBin, "version", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("andon version --json failed: %v\n%s", err, jsonOut)
	}
	var defInfo shared.VersionInfo
	if err := json.Unmarshal(jsonOut, &defInfo); err != nil {
		t.Fatalf("failed decoding default version JSON: %v\nraw=%s", err, jsonOut)
	}
	if defInfo.Version != "dev" || defInfo.Commit != "none" || defInfo.Date != "unknown" {
		t.Fatalf("unexpected default JSON version info: %+v", defInfo)
	}

	// 2. Build with -ldflags injection
	injectedBin := filepath.Join(binDir, "andon-injected"+ext)
	pkg := "github.com/AwayerCode/Andon/source/shared"
	ldflags := "-X " + pkg + ".Version=v1.2.3 -X " + pkg + ".Commit=abc1234 -X " + pkg + ".Date=2026-06-07T08:09:10Z"
	injBuild := exec.Command("go", "build", "-ldflags", ldflags, "-o", injectedBin, "./source")
	injBuild.Dir = repoRoot
	if out, err := injBuild.CombinedOutput(); err != nil {
		t.Fatalf("go build with ldflags failed: %v\n%s", err, out)
	}

	injText, err := exec.Command(injectedBin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("injected andon version failed: %v\n%s", err, injText)
	}
	if !strings.Contains(string(injText), "andon v1.2.3") || !strings.Contains(string(injText), "abc1234") || !strings.Contains(string(injText), "2026-06-07T08:09:10Z") {
		t.Fatalf("unexpected injected version text: %q", string(injText))
	}

	injJSON, err := exec.Command(injectedBin, "version", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("injected andon version --json failed: %v\n%s", err, injJSON)
	}
	var injInfo shared.VersionInfo
	if err := json.Unmarshal(injJSON, &injInfo); err != nil {
		t.Fatalf("failed decoding injected version JSON: %v\nraw=%s", err, injJSON)
	}
	if injInfo.Version != "v1.2.3" || injInfo.Commit != "abc1234" || injInfo.Date != "2026-06-07T08:09:10Z" {
		t.Fatalf("unexpected injected JSON version info: %+v", injInfo)
	}

	// 3. Running `andon guide verify` outside a git repo with empty HOME falls back to embedded SkillsFS
	nonGitDir := t.TempDir()
	guideCmd := exec.Command(defaultBin, "guide", "verify")
	guideCmd.Dir = nonGitDir
	guideCmd.Env = append(os.Environ(), "HOME=", "USERPROFILE=", "ANDON_SKILL_DIR=")
	guideOut, err := guideCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("andon guide verify outside git repo failed: %v\n%s", err, guideOut)
	}
	embeddedVerify, err := shared.ReadEmbeddedRoleSkill("verify")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(guideOut)) != strings.TrimSpace(string(embeddedVerify)) {
		t.Fatalf("andon guide verify outside git repo did not match embedded skill")
	}

	// 4. Running `andon skill install` outside a git repo fails cleanly
	installOutside := exec.Command(defaultBin, "skill", "install")
	installOutside.Dir = nonGitDir
	if out, err := installOutside.CombinedOutput(); err == nil {
		t.Fatalf("expected andon skill install outside git repo to fail, got output: %s", out)
	}
}

func TestSkillInstall_LifecycleCRLFConflictAndForce(t *testing.T) {
	// 1. Fresh install with sibling unrelated skill preserved
	repo := t.TempDir()
	siblingPath := filepath.Join(repo, ".agents", "skills", "custom-helper", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(siblingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingPath, []byte("CUSTOM_SIBLING"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dry-run on fresh repo previews 3 created items without creating andon-* dirs
	dryRes, err := workspace.InstallSkills(repo, false, true)
	if err != nil {
		t.Fatalf("dry-run install failed: %v", err)
	}
	if !dryRes.DryRun || len(dryRes.Items) != 3 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	for _, item := range dryRes.Items {
		if item.Status != workspace.StatusCreated {
			t.Fatalf("expected StatusCreated in dry-run, got %+v", item)
		}
		if _, err := os.Stat(item.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run must not write %s", item.Path)
		}
	}

	// Real install creates all 3 andon-* skills matching embedded SkillsFS
	res, err := workspace.InstallSkills(repo, false, false)
	if err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if len(res.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(res.Items))
	}
	for i, role := range shared.ManagedSkillRoles {
		if res.Items[i].Status != workspace.StatusCreated {
			t.Fatalf("expected StatusCreated for %s, got %s", role, res.Items[i].Status)
		}
		gotBytes, err := os.ReadFile(res.Items[i].Path)
		if err != nil {
			t.Fatalf("failed reading installed skill %s: %v", role, err)
		}
		wantBytes, err := shared.ReadEmbeddedRoleSkill(role)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("installed skill %s does not match embedded bytes", role)
		}
	}

	// 2. Idempotent second run skips all 3 as unchanged
	res2, err := workspace.InstallSkills(repo, false, false)
	if err != nil {
		t.Fatalf("idempotent reinstall failed: %v", err)
	}
	for _, item := range res2.Items {
		if item.Status != workspace.StatusUnchanged {
			t.Fatalf("expected StatusUnchanged on second install, got %+v", item)
		}
	}

	// 3. CRLF equivalence (simulating Windows git core.autocrlf=true) does NOT trigger conflict
	designPath := filepath.Join(repo, ".agents", "skills", "andon-design", "SKILL.md")
	embeddedDesign, err := shared.ReadEmbeddedRoleSkill("design")
	if err != nil {
		t.Fatal(err)
	}
	crlfDesign := bytes.ReplaceAll(shared.NormalizeLF(embeddedDesign), []byte("\n"), []byte("\r\n"))
	if err := os.WriteFile(designPath, crlfDesign, 0o644); err != nil {
		t.Fatal(err)
	}
	resCRLF, err := workspace.InstallSkills(repo, false, false)
	if err != nil {
		t.Fatalf("CRLF-normalized file must not trigger conflict, got error: %v", err)
	}
	for _, item := range resCRLF.Items {
		if item.Status != workspace.StatusUnchanged {
			t.Fatalf("expected StatusUnchanged for CRLF-equivalent files, got %+v", item)
		}
	}
	// Verify file was not needlessly rewritten when skipped
	afterCRLF, err := os.ReadFile(designPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterCRLF, crlfDesign) {
		t.Fatal("unchanged CRLF-equivalent file should not be rewritten")
	}

	// 4. Manual modification without --force rejects overwrite AND leaves zero partial writes on fresh repo
	partialRepo := t.TempDir()
	modifiedVerifyPath := filepath.Join(partialRepo, ".agents", "skills", "andon-verify", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(modifiedVerifyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modifiedVerifyPath, []byte("USER_CUSTOM_VERIFY"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Also plant retired legacy skill dir and unrelated sibling to verify --force cleans retired legacy dirs only
	retiredDir := filepath.Join(partialRepo, ".agents", "skills", "andon-manage")
	if err := os.MkdirAll(retiredDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retiredDir, "SKILL.md"), []byte("RETIRED"), 0o644); err != nil {
		t.Fatal(err)
	}
	keepSibling := filepath.Join(partialRepo, ".agents", "skills", "andon-custom", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(keepSibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepSibling, []byte("KEEP_SIBLING"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dry-run reports conflict without writing anything
	conflictDry, err := workspace.InstallSkills(partialRepo, false, true)
	if err != nil {
		t.Fatalf("dry-run with conflict should return preview without error, got: %v", err)
	}
	if len(conflictDry.Conflicts) != 1 || conflictDry.Conflicts[0] != modifiedVerifyPath {
		t.Fatalf("expected conflict on %s in dry-run, got: %+v", modifiedVerifyPath, conflictDry.Conflicts)
	}

	// Non-dry-run fails with --force hint and writes ZERO of the other 2 skills
	_, err = workspace.InstallSkills(partialRepo, false, false)
	if err == nil {
		t.Fatal("expected conflict error when target skill was manually modified without --force")
	}
	if !strings.Contains(err.Error(), "--force") || !strings.Contains(err.Error(), "andon-verify") {
		t.Fatalf("expected error to mention --force and andon-verify, got: %v", err)
	}
	for _, role := range []string{"design", "implement"} {
		p := filepath.Join(partialRepo, ".agents", "skills", "andon-"+role, "SKILL.md")
		if _, statErr := os.Stat(p); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("install conflict must not write partial files; found %s", p)
		}
	}
	stillCustom, err := os.ReadFile(modifiedVerifyPath)
	if err != nil || string(stillCustom) != "USER_CUSTOM_VERIFY" {
		t.Fatalf("modified file must remain untouched on conflict, got %q err=%v", string(stillCustom), err)
	}

	// 5. --force overwrites modified file, creates remaining skills, cleans retired legacy dirs, and preserves unrelated siblings
	forceRes, err := workspace.InstallSkills(partialRepo, true, false)
	if err != nil {
		t.Fatalf("install --force failed: %v", err)
	}
	for _, item := range forceRes.Items {
		if item.Name == "andon-verify" {
			if item.Status != workspace.StatusUpdated {
				t.Fatalf("expected StatusUpdated for andon-verify with --force, got %s", item.Status)
			}
		} else if item.Status != workspace.StatusCreated {
			t.Fatalf("expected StatusCreated for %s with --force, got %s", item.Name, item.Status)
		}
	}
	overwritten, err := os.ReadFile(modifiedVerifyPath)
	if err != nil {
		t.Fatal(err)
	}
	embeddedVerify, err := shared.ReadEmbeddedRoleSkill("verify")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(overwritten, embeddedVerify) {
		t.Fatal("andon-verify/SKILL.md was not overwritten with embedded content on --force")
	}
	if _, err := os.Lstat(retiredDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired legacy skill dir %s should be cleaned up on install --force, err=%v", retiredDir, err)
	}
	if keepData, err := os.ReadFile(keepSibling); err != nil || string(keepData) != "KEEP_SIBLING" {
		t.Fatalf("unrelated sibling skill %s must be preserved on install --force, got %q err=%v", keepSibling, string(keepData), err)
	}

	// Verify sibling unrelated skill in original repo is untouched
	siblingAfter, err := os.ReadFile(siblingPath)
	if err != nil || string(siblingAfter) != "CUSTOM_SIBLING" {
		t.Fatalf("sibling unrelated skill was altered: got %q err=%v", string(siblingAfter), err)
	}
}

func TestSkillUninstall_WhitelistPreservesSiblingsAndCLI(t *testing.T) {
	repo := t.TempDir()

	// Install all 3 managed role skills
	if _, err := workspace.InstallSkills(repo, false, false); err != nil {
		t.Fatalf("setup install failed: %v", err)
	}

	// Create unrelated sibling skills, including another directory prefixed with "andon-"
	skillsDir := filepath.Join(repo, ".agents", "skills")
	siblingA := filepath.Join(skillsDir, "my-custom-skill", "SKILL.md")
	siblingB := filepath.Join(skillsDir, "andon-custom", "SKILL.md")
	for _, p := range []string{siblingA, siblingB} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("KEEP_ME"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Mock git rev-parse --show-toplevel so we can test the cobra command tree directly
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" && args[1] == "--show-toplevel" {
			return repo, "", nil
		}
		return "", "", errors.New("unexpected command: " + name)
	})
	defer restore()

	// 1. CLI `andon skill uninstall --dry-run` outputs JSON and deletes nothing
	var dryOut bytes.Buffer
	cmdDry := cli.NewSkillCommand()
	cmdDry.SetOut(&dryOut)
	cmdDry.SetArgs([]string{"uninstall", "--dry-run"})
	if err := cmdDry.Execute(); err != nil {
		t.Fatalf("andon skill uninstall --dry-run failed: %v", err)
	}
	var dryUninstall workspace.SkillUninstallResult
	if err := json.Unmarshal(dryOut.Bytes(), &dryUninstall); err != nil {
		t.Fatalf("failed decoding uninstall --dry-run JSON: %v\nraw=%s", err, dryOut.String())
	}
	if !dryUninstall.DryRun || len(dryUninstall.Items) != 3 {
		t.Fatalf("unexpected uninstall --dry-run result: %+v", dryUninstall)
	}
	for _, item := range dryUninstall.Items {
		if item.Status != workspace.StatusRemoved {
			t.Fatalf("expected StatusRemoved in dry-run, got %+v", item)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatalf("uninstall --dry-run must not delete %s: %v", item.Path, err)
		}
	}

	// 2. CLI `andon skill uninstall` removes ONLY the 3 whitelisted andon-* directories
	var realOut bytes.Buffer
	cmdUninstall := cli.NewSkillCommand()
	cmdUninstall.SetOut(&realOut)
	cmdUninstall.SetArgs([]string{"uninstall"})
	if err := cmdUninstall.Execute(); err != nil {
		t.Fatalf("andon skill uninstall failed: %v", err)
	}
	for _, role := range shared.ManagedSkillRoles {
		dir := filepath.Join(skillsDir, "andon-"+role)
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be removed, got err=%v", dir, err)
		}
	}
	for _, keep := range []string{siblingA, siblingB} {
		data, err := os.ReadFile(keep)
		if err != nil || string(data) != "KEEP_ME" {
			t.Fatalf("unrelated sibling skill %s must be preserved, got %q err=%v", keep, string(data), err)
		}
	}

	// 3. Re-running uninstall is idempotent (all StatusAbsent)
	resAbsent, err := workspace.UninstallSkills(repo, false)
	if err != nil {
		t.Fatalf("idempotent uninstall failed: %v", err)
	}
	for _, item := range resAbsent.Items {
		if item.Status != workspace.StatusAbsent {
			t.Fatalf("expected StatusAbsent after uninstall, got %+v", item)
		}
	}

	// 4. CLI `andon skill install --dry-run` outputs valid JSON
	var installDryOut bytes.Buffer
	cmdInstallDry := cli.NewSkillCommand()
	cmdInstallDry.SetOut(&installDryOut)
	cmdInstallDry.SetArgs([]string{"install", "--dry-run"})
	if err := cmdInstallDry.Execute(); err != nil {
		t.Fatalf("andon skill install --dry-run failed: %v", err)
	}
	var dryInstall workspace.SkillInstallResult
	if err := json.Unmarshal(installDryOut.Bytes(), &dryInstall); err != nil {
		t.Fatalf("failed decoding install --dry-run JSON: %v\nraw=%s", err, installDryOut.String())
	}
	if !dryInstall.DryRun || len(dryInstall.Items) != 3 {
		t.Fatalf("unexpected install --dry-run JSON: %+v", dryInstall)
	}

	// 5. Uninstall also removes retired legacy skill directories if present while preserving unrelated siblings
	for _, legacyRole := range shared.LegacyRetiredSkillRoles {
		legacySkill := filepath.Join(skillsDir, "andon-"+legacyRole, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(legacySkill), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacySkill, []byte("RETIRED"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := workspace.UninstallSkills(repo, false); err != nil {
		t.Fatalf("uninstall with retired legacy skills failed: %v", err)
	}
	for _, legacyRole := range shared.LegacyRetiredSkillRoles {
		dir := filepath.Join(skillsDir, "andon-"+legacyRole)
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected retired legacy skill dir %s to be removed, got err=%v", dir, err)
		}
	}
	for _, keep := range []string{siblingA, siblingB} {
		data, err := os.ReadFile(keep)
		if err != nil || string(data) != "KEEP_ME" {
			t.Fatalf("unrelated sibling skill %s must remain preserved, got %q err=%v", keep, string(data), err)
		}
	}
}

func TestSkillEmbedded_LoopDataAlignmentAndZeroLegacyDrift(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	// Build forbidden legacy strings dynamically so repository-wide grep gates do not self-match test literals.
	forbiddenSkillPatterns := []string{
		"andon" + ":blocked",
		"andon issue " + "board",
		"--with-" + "board",
		"andon issue " + "status",
		"github projects",
		"project board",
		"board sync",
		"board-free",
		"andon.yaml.board",
		"pipe" + "line",
		"stage" + "::",
		"coordi" + "nator",
		"andon " + "task",
		"status" + "::human",
		"status" + "::design",
		"status" + "::implement",
		"status" + "::verify",
		"claim" + "::",
		"claim" + "timeout",
		"andon issue " + "recover",
	}

	requiredTokensByRole := map[string][]string{
		"design": {
			"task::design",
			"task::implement",
			"task::verify",
			"status::todo",
			"status::in-progress",
			"status::block",
			"status::done",
			"andon auto",
			"andon board",
			"andon design check",
			"design.yaml",
			"andon issue create",
			"andon issue update",
			"--keep-design",
			"andon issue unblock",
			"scope",
			"invariants",
			"non_goals",
			"acceptance",
			"vertical",
			"disjoint",
			"prerequisite",
		},
		"implement": {
			"task::implement",
			"task::verify",
			"status::todo",
			"status::in-progress",
			"status::block",
			"andon auto",
			"andon design check",
			"design.yaml",
			"andon pr create",
			"andon issue unblock",
			"scope",
			"invariants",
			"non_goals",
			"acceptance",
		},
		"verify": {
			"task::verify",
			"task::implement",
			"status::todo",
			"status::in-progress",
			"status::block",
			"status::done",
			"andon auto",
			"andon design check",
			"design.yaml",
			"REQUEST_CHANGES",
			"APPROVE",
			"gh pr diff",
			"<sha>..HEAD",
			"andon pr close",
			"andon issue unblock",
			"reworkLimit",
			"continue-on-error",
		},
	}

	// Verify retired 5-skill roles are rejected by NormalizeSkillRole and ReadEmbeddedRoleSkill.
	for _, retired := range shared.LegacyRetiredSkillRoles {
		if _, err := shared.ReadEmbeddedRoleSkill(retired); err == nil {
			t.Fatalf("expected retired role %q to be rejected by ReadEmbeddedRoleSkill", retired)
		}
	}

	for _, role := range shared.ManagedSkillRoles {
		embeddedRaw, err := shared.ReadEmbeddedRoleSkill(role)
		if err != nil {
			t.Fatalf("ReadEmbeddedRoleSkill(%q) failed: %v", role, err)
		}
		diskPath := filepath.Join(repoRoot, "skills", "andon-"+role, "SKILL.md")
		diskRaw, err := os.ReadFile(diskPath)
		if err != nil {
			t.Fatalf("ReadFile(%s) failed: %v", diskPath, err)
		}
		if !bytes.Equal(shared.NormalizeLF(embeddedRaw), shared.NormalizeLF(diskRaw)) {
			t.Fatalf("embedded skill %q diverges from disk %s", role, diskPath)
		}

		// When project-local .agents/skills/andon-<role>/SKILL.md is installed on disk, verify it stays byte-identical.
		localSkillPath := filepath.Join(repoRoot, ".agents", "skills", "andon-"+role, "SKILL.md")
		if localRaw, readErr := os.ReadFile(localSkillPath); readErr == nil {
			if !bytes.Equal(shared.NormalizeLF(localRaw), shared.NormalizeLF(diskRaw)) {
				t.Fatalf("project-local skill %s diverges from %s", localSkillPath, diskPath)
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			t.Fatalf("ReadFile(%s) failed: %v", localSkillPath, readErr)
		}

		content := string(shared.NormalizeLF(embeddedRaw))
		lower := strings.ToLower(content)
		for _, forbidden := range forbiddenSkillPatterns {
			if strings.Contains(lower, forbidden) {
				t.Errorf("skills/andon-%s/SKILL.md contains obsolete legacy reference %q", role, forbidden)
			}
		}
		for _, want := range requiredTokensByRole[role] {
			if !strings.Contains(content, want) {
				t.Errorf("skills/andon-%s/SKILL.md missing required token %q", role, want)
			}
		}
	}

	// Verify examples/andon.yaml (disk & embedded ExamplesFS) matches loops.{default, design, implement, verify} + count + reworkLimit with zero legacy claimTimeout/auto/board config.
	exampleDiskPath := filepath.Join(repoRoot, "examples", "andon.yaml")
	exampleDiskRaw, err := os.ReadFile(exampleDiskPath)
	if err != nil {
		t.Fatalf("failed reading %s: %v", exampleDiskPath, err)
	}
	exampleEmbeddedRaw, err := andon.ExamplesFS.ReadFile("examples/andon.yaml")
	if err != nil {
		t.Fatalf("failed reading embedded examples/andon.yaml: %v", err)
	}
	if !bytes.Equal(shared.NormalizeLF(exampleDiskRaw), shared.NormalizeLF(exampleEmbeddedRaw)) {
		t.Fatal("embedded examples/andon.yaml diverges from disk")
	}

	exampleLower := strings.ToLower(string(exampleDiskRaw))
	for _, forbidden := range []string{
		"\nboard:",
		"\nauto:",
		"stages:",
		"stagetimeout",
		"parallel",
		"pipe" + "line",
		"projectnumber",
		"--with-" + "board",
		"andon" + ":blocked",
		"claim" + "timeout",
		"status" + "::human",
		"claim" + "::",
	} {
		if strings.Contains(exampleLower, forbidden) {
			t.Errorf("examples/andon.yaml contains obsolete legacy token %q", forbidden)
		}
	}
	for _, want := range []string{"reworklimit:", "loops:", "default:", "design:", "implement:", "verify:", "count:"} {
		if !strings.Contains(exampleLower, want) {
			t.Errorf("examples/andon.yaml missing required key %q", want)
		}
	}

	cfg, err := shared.LoadConfigFromFile(repoRoot, exampleDiskPath)
	if err != nil {
		t.Fatalf("examples/andon.yaml failed strict LoadConfigFromFile: %v", err)
	}
	if cfg.Branches.Dev != "dev" || cfg.Branches.Prod != "main" {
		t.Fatalf("unexpected branches in examples/andon.yaml: %+v", cfg.Branches)
	}
	if cfg.ReworkLimit != 3 {
		t.Fatalf("unexpected Data rules in examples/andon.yaml: reworkLimit=%d", cfg.ReworkLimit)
	}
	for _, role := range []string{"design", "implement", "verify"} {
		eff := cfg.EffectiveLoopRole(role)
		if eff.Agent != "agy" || cfg.EffectiveLoopCount(role) != 1 {
			t.Fatalf("expected EffectiveLoopRole(%q) agent=agy count=1, got %+v count=%d", role, eff, cfg.EffectiveLoopCount(role))
		}
	}

	// Verify README.md and AGENTS.md stay aligned with orthogonal task::* x status::*, andon auto, and design.yaml with zero legacy drift.
	docForbidden := []string{
		"auto." + "stages",
		"stage" + "timeout",
		"pipe" + "line",
		"andon " + "task",
		"stage" + "::",
		"github projects",
		"5 skills",
		"5 project skills",
		"5 stage skills",
		"status" + "::human",
		"claim" + "::",
		"claim" + "timeout",
		"andon issue " + "recover",
	}
	for _, docName := range []string{"README.md", "AGENTS.md"} {
		docPath := filepath.Join(repoRoot, docName)
		docRaw, err := os.ReadFile(docPath)
		if err != nil {
			t.Fatalf("failed reading %s: %v", docPath, err)
		}
		docStr := string(shared.NormalizeLF(docRaw))
		docLower := strings.ToLower(docStr)
		for _, forbidden := range docForbidden {
			if strings.Contains(docLower, forbidden) {
				t.Errorf("%s contains obsolete legacy token %q", docName, forbidden)
			}
		}
		for _, want := range []string{"andon auto", "andon loop", "andon board", "andon design check", "andon issue unblock", "ANDON_ROLE", "task::", "status::block", "reworkLimit", "design.yaml"} {
			if !strings.Contains(docStr, want) {
				t.Errorf("%s missing expected token %q", docName, want)
			}
		}
	}
}
