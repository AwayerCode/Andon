package tests

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

func buildTestTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildTestZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestUpdate_CLIAndSkillsFullFlowTarGzAndZip(t *testing.T) {
	tarBytes := buildTestTarGz(t, map[string][]byte{
		"andon":     []byte("new-binary-v0.9.0"),
		"README.md": []byte("readme"),
	})
	zipBytes := buildTestZip(t, map[string][]byte{
		"andon.exe": []byte("new-windows-v0.9.0"),
		"README.md": []byte("readme"),
	})

	tarName := "andon_v0.9.0_darwin_arm64.tar.gz"
	zipName := "andon_v0.9.0_windows_amd64.zip"
	sums := fmt.Sprintf("%s  %s\n%s  *%s\n", sha256Hex(tarBytes), tarName, sha256Hex(zipBytes), zipName)

	archiveDownloads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/AwayerCode/Andon/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"v0.9.0"}`))
		case "/downloads/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/downloads/" + tarName:
			archiveDownloads++
			_, _ = w.Write(tarBytes)
		case "/downloads/" + zipName:
			archiveDownloads++
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Full update (tar.gz): atomically replaces binary and delegates skill sync to the NEW binary.
	binDir := t.TempDir()
	targetBin := filepath.Join(binDir, "andon")
	if err := os.WriteFile(targetBin, []byte("old-binary-v0.8.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoRoot, _ := setupTestRepo(t)

	var invokedBin, invokedRepo string
	var invokedArgs []string
	report, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.8.0",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     targetBin,
		RepoRoot:       repoRoot,
		RepoRootSet:    true,
		APIBaseURL:     srv.URL,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
		RunNewBinary: func(_ context.Context, binaryPath, root string, args ...string) (string, error) {
			invokedBin = binaryPath
			invokedRepo = root
			invokedArgs = append([]string(nil), args...)
			return "synced 3 skills", nil
		},
	})
	if err != nil {
		t.Fatalf("RunUpdate failed: %v", err)
	}
	if report.CLIStatus != "updated" || report.SkillsStatus != "updated" || report.TargetVersion != "v0.9.0" {
		t.Fatalf("unexpected report: %+v", report)
	}
	gotBin, err := os.ReadFile(targetBin)
	if err != nil || string(gotBin) != "new-binary-v0.9.0" {
		t.Fatalf("expected replaced binary, err=%v got=%q", err, string(gotBin))
	}
	if invokedBin != targetBin || invokedRepo != repoRoot || strings.Join(invokedArgs, " ") != "skill install --force" {
		t.Fatalf("expected new binary to run skill install --force, got bin=%q repo=%q args=%v", invokedBin, invokedRepo, invokedArgs)
	}
	if txt := report.FormatText(); !strings.Contains(txt, "updated") || !strings.Contains(txt, sha256Hex(tarBytes)) {
		t.Fatalf("unexpected FormatText output:\n%s", txt)
	}

	// 2. Windows zip + --cli-only path: swaps existing .exe cleanly with no leftover .old/.tmp files.
	winDir := t.TempDir()
	winExe := filepath.Join(winDir, "andon.exe")
	if err := os.WriteFile(winExe, []byte("old-win"), 0o644); err != nil {
		t.Fatal(err)
	}
	winReport, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		Version:        "0.9.0",
		CLIOnly:        true,
		CurrentVersion: "dev",
		OS:             "windows",
		Arch:           "amd64",
		BinaryPath:     winExe,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("Windows zip RunUpdate failed: %v", err)
	}
	if winReport.CLIStatus != "updated" || winReport.SkillsStatus != "skipped" {
		t.Fatalf("unexpected windows report: %+v", winReport)
	}
	gotWin, err := os.ReadFile(winExe)
	if err != nil || string(gotWin) != "new-windows-v0.9.0" {
		t.Fatalf("expected replaced windows exe, err=%v got=%q", err, string(gotWin))
	}
	entries, _ := os.ReadDir(winDir)
	if len(entries) != 1 {
		t.Fatalf("expected zero leftover temp/.old files, got %d entries", len(entries))
	}

	// 3. Already up-to-date CLI skips archive download but still repairs drifted project skills in-process.
	prevDownloads := archiveDownloads
	driftedSkill := filepath.Join(repoRoot, ".agents", "skills", "andon-verify", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(driftedSkill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(driftedSkill, []byte("drifted content"), 0o644); err != nil {
		t.Fatal(err)
	}
	upToDateReport, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.9.0",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     targetBin,
		RepoRoot:       repoRoot,
		RepoRootSet:    true,
		APIBaseURL:     srv.URL,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("up-to-date RunUpdate failed: %v", err)
	}
	if archiveDownloads != prevDownloads {
		t.Fatalf("expected zero archive downloads when already at v0.9.0")
	}
	if upToDateReport.CLIStatus != "up-to-date" || upToDateReport.SkillsStatus != "updated" {
		t.Fatalf("expected up-to-date CLI + repaired skills, got %+v", upToDateReport)
	}
	repaired, err := os.ReadFile(driftedSkill)
	if err != nil || strings.Contains(string(repaired), "drifted content") {
		t.Fatalf("expected drifted skill to be overwritten with embedded content, got %q", string(repaired))
	}
}

func TestUpdate_ChecksumMismatchDryRunSkillsOnlyAndEdgeGuards(t *testing.T) {
	tarBytes := buildTestTarGz(t, map[string][]byte{"andon": []byte("tampered")})
	tarName := "andon_v0.9.1_linux_amd64.tar.gz"
	badSums := strings.Repeat("0", 64) + "  " + tarName + "\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downloads/SHA256SUMS":
			_, _ = w.Write([]byte(badSums))
		case "/downloads/" + tarName:
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Conflicting flags fail fast.
	if _, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{CLIOnly: true, SkillsOnly: true}); err == nil {
		t.Fatal("expected error when both --cli-only and --skills-only are set")
	}

	// 2. SHA256 mismatch aborts without modifying existing binary.
	binDir := t.TempDir()
	targetBin := filepath.Join(binDir, "andon")
	if err := os.WriteFile(targetBin, []byte("original-safe-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		Version:        "v0.9.1",
		CurrentVersion: "v0.9.0",
		OS:             "linux",
		Arch:           "amd64",
		BinaryPath:     targetBin,
		RepoRootSet:    true,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	}); err == nil || !strings.Contains(err.Error(), "SHA256 checksum mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got: %v", err)
	}
	afterMismatch, _ := os.ReadFile(targetBin)
	if string(afterMismatch) != "original-safe-binary" {
		t.Fatalf("existing binary must remain untouched on checksum mismatch, got %q", string(afterMismatch))
	}

	// 3. Dry-run reports plan without modifying binary or repo skills.
	repoRoot, _ := setupTestRepo(t)
	dryReport, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		Version:        "v0.9.1",
		CurrentVersion: "v0.9.0",
		DryRun:         true,
		OS:             "linux",
		Arch:           "amd64",
		BinaryPath:     targetBin,
		RepoRoot:       repoRoot,
		RepoRootSet:    true,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if dryReport.CLIStatus != "would-update" || dryReport.SkillsStatus != "would-update" {
		t.Fatalf("unexpected dry-run report: %+v", dryReport)
	}

	// 4. Outside Git repo skips skill sync cleanly.
	outsideReport, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		SkillsOnly:  true,
		RepoRoot:    "",
		RepoRootSet: true,
	})
	if err != nil {
		t.Fatalf("outside-repo skills-only should succeed with skipped status, got: %v", err)
	}
	if outsideReport.SkillsStatus != "skipped" {
		t.Fatalf("expected skipped outside git repo, got %+v", outsideReport)
	}

	// 5. CLI `andon update --skills-only --json` inside an onboarded repo works end-to-end without network.
	origWD, _ := os.Getwd()
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repoRoot, "", nil
		}
		return "", "", fmt.Errorf("unexpected cmd: %s %v", name, args)
	})
	defer restore()

	var out bytes.Buffer
	cmd := cli.NewUpdateCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--skills-only", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("andon update --skills-only --json failed: %v\nout=%s", err, out.String())
	}
	var parsed workspace.UpdateReport
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON from andon update: %v\nraw=%s", err, out.String())
	}
	if parsed.CLIStatus != "skipped" || parsed.SkillsStatus != "updated" {
		t.Fatalf("unexpected CLI JSON report: %+v", parsed)
	}
}

type flakyEOFTransport struct {
	failCount int
	calls     int
	base      http.RoundTripper
}

func (f *flakyEOFTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	if f.calls <= f.failCount {
		return nil, io.EOF
	}
	return f.base.RoundTrip(req)
}

func TestUpdate_RetriesTransientEOFAndGatewayErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/AwayerCode/Andon/releases/latest" {
			_, _ = w.Write([]byte(`{"tag_name":"v0.11.3"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tr := &flakyEOFTransport{failCount: 2, base: srv.Client().Transport}
	report, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.11.2",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     filepath.Join(t.TempDir(), "andon"),
		CLIOnly:        true,
		DryRun:         true,
		APIBaseURL:     srv.URL,
		HTTPClient:     &http.Client{Transport: tr},
	})
	if err != nil {
		t.Fatalf("expected RunUpdate to recover after 2 transient EOF errors, got: %v", err)
	}
	if tr.calls != 3 || report.TargetVersion != "v0.11.3" || report.CLIStatus != "would-update" {
		t.Fatalf("unexpected retry outcome calls=%d report=%+v", tr.calls, report)
	}
}

func TestUpdate_PreventsAccidentalDowngradeAndAllowsForce(t *testing.T) {
	tarBytes := buildTestTarGz(t, map[string][]byte{"andon": []byte("older-v0.12.0-binary")})
	tarName := "andon_v0.12.0_darwin_arm64.tar.gz"
	sums := sha256Hex(tarBytes) + "  " + tarName + "\n"

	archiveDownloads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/AwayerCode/Andon/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"v0.12.0"}`))
		case "/downloads/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/downloads/" + tarName:
			archiveDownloads++
			_, _ = w.Write(tarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	binDir := t.TempDir()
	targetBin := filepath.Join(binDir, "andon")
	if err := os.WriteFile(targetBin, []byte("newer-v0.13.1-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Default `andon update` when local (v0.13.1) > latest (v0.12.0) MUST NOT downgrade.
	report, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.13.1",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     targetBin,
		CLIOnly:        true,
		APIBaseURL:     srv.URL,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("expected non-downgrade update to succeed as up-to-date, got: %v", err)
	}
	if report.CLIStatus != "up-to-date" || !strings.Contains(report.CLIDetail, "already newer than latest release") {
		t.Fatalf("unexpected non-downgrade report: %+v", report)
	}
	if archiveDownloads != 0 {
		t.Fatalf("expected 0 archive downloads when local > latest, got %d", archiveDownloads)
	}
	if got, _ := os.ReadFile(targetBin); string(got) != "newer-v0.13.1-binary" {
		t.Fatalf("binary must remain untouched on downgrade guard, got %q", string(got))
	}

	// 2. Explicit `--version v0.12.0` without `--force` refuses to downgrade with a clear error.
	if _, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		Version:        "v0.12.0",
		CurrentVersion: "v0.13.1",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     targetBin,
		CLIOnly:        true,
		APIBaseURL:     srv.URL,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	}); err == nil || !strings.Contains(err.Error(), "refusing to downgrade from v0.13.1 to v0.12.0 without --force") {
		t.Fatalf("expected explicit downgrade refusal error, got: %v", err)
	}
	if archiveDownloads != 0 {
		t.Fatalf("expected 0 archive downloads on refused explicit downgrade, got %d", archiveDownloads)
	}

	// 3. Explicit `--version v0.12.0 --force` intentionally allows rollback.
	forced, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		Version:        "v0.12.0",
		Force:          true,
		CurrentVersion: "v0.13.1",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     targetBin,
		CLIOnly:        true,
		APIBaseURL:     srv.URL,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("expected forced downgrade to succeed, got: %v", err)
	}
	if forced.CLIStatus != "updated" || archiveDownloads != 1 {
		t.Fatalf("unexpected forced downgrade outcome: downloads=%d report=%+v", archiveDownloads, forced)
	}
	if got, _ := os.ReadFile(targetBin); string(got) != "older-v0.12.0-binary" {
		t.Fatalf("expected replaced binary on forced downgrade, got %q", string(got))
	}

	// 4. Local dev build ahead of latest (`v0.12.0+dev.3`) stays up-to-date against v0.12.0.
	aheadDev, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.12.0+dev.3",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     targetBin,
		CLIOnly:        true,
		APIBaseURL:     srv.URL,
		DownloadBase:   srv.URL + "/downloads",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("unexpected error for v0.12.0+dev.3 vs v0.12.0: %v", err)
	}
	if aheadDev.CLIStatus != "up-to-date" || archiveDownloads != 1 {
		t.Fatalf("expected up-to-date without download for v0.12.0+dev.3, downloads=%d report=%+v", archiveDownloads, aheadDev)
	}
}

func TestUpdate_WebRedirectPrimaryAndAuthenticatedAPIFallback(t *testing.T) {
	// 1. Primary path: web redirect resolves latest tag without touching REST API (avoids 60/h anonymous rate limits).
	var apiHits, headHits, getHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/AwayerCode/Andon/releases/latest":
			if r.Method == http.MethodHead {
				headHits++
				w.Header().Set("Location", "https://github.com/AwayerCode/Andon/releases/tag/v0.20.1")
				w.WriteHeader(http.StatusFound)
				return
			}
			getHits++
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		case "/repos/AwayerCode/Andon/releases/latest":
			apiHits++
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	binPath := filepath.Join(t.TempDir(), "andon")
	if err := os.WriteFile(binPath, []byte("cur"), 0o755); err != nil {
		t.Fatal(err)
	}
	report, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.20.1",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     binPath,
		CLIOnly:        true,
		WebBaseURL:     srv.URL,
		APIBaseURL:     srv.URL,
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("expected web redirect resolution to succeed, got error: %v", err)
	}
	if report.TargetVersion != "v0.20.1" || report.CLIStatus != "up-to-date" {
		t.Fatalf("unexpected report: %+v", report)
	}
	if headHits != 1 || getHits != 0 || apiHits != 0 {
		t.Fatalf("expected 1 HEAD redirect hit and 0 API hits, got head=%d get=%d api=%d", headHits, getHits, apiHits)
	}

	// 2. HEAD returning 405 falls back to GET no-redirect and supports relative Location paths.
	var relHead, relGet, relAPI int
	srvRel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/AwayerCode/Andon/releases/latest":
			if r.Method == http.MethodHead {
				relHead++
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			relGet++
			w.Header().Set("Location", "/AwayerCode/Andon/releases/tag/v0.20.2?foo=1")
			w.WriteHeader(http.StatusFound)
		case "/repos/AwayerCode/Andon/releases/latest":
			relAPI++
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvRel.Close()

	repRel, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.20.2",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     binPath,
		CLIOnly:        true,
		WebBaseURL:     srvRel.URL,
		APIBaseURL:     srvRel.URL,
		HTTPClient:     srvRel.Client(),
	})
	if err != nil {
		t.Fatalf("expected 405->GET relative redirect to succeed, got: %v", err)
	}
	if repRel.TargetVersion != "v0.20.2" || relHead != 1 || relGet != 1 || relAPI != 0 {
		t.Fatalf("unexpected 405 fallback result: report=%+v head=%d get=%d api=%d", repRel, relHead, relGet, relAPI)
	}

	// 3. When web redirect fails (e.g. private repo -> login redirect), falls back to API with Bearer token.
	var gotAuth string
	srvFallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/AwayerCode/Andon/releases/latest":
			w.Header().Set("Location", "https://github.com/login?return_to=%2FAwayerCode%2FAndon%2Freleases%2Flatest")
			w.WriteHeader(http.StatusFound)
		case "/repos/AwayerCode/Andon/releases/latest":
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"tag_name":"v0.20.3"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvFallback.Close()

	repFallback, err := workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.20.3",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     binPath,
		CLIOnly:        true,
		WebBaseURL:     srvFallback.URL,
		APIBaseURL:     srvFallback.URL,
		GitHubToken:    "ghp_test_token_123",
		HTTPClient:     srvFallback.Client(),
	})
	if err != nil {
		t.Fatalf("expected API fallback with token to succeed, got: %v", err)
	}
	if repFallback.TargetVersion != "v0.20.3" || gotAuth != "Bearer ghp_test_token_123" {
		t.Fatalf("unexpected fallback report=%+v auth=%q", repFallback, gotAuth)
	}

	// 4. Ambient GH_TOKEN must NOT be leaked to arbitrary non-api.github.com hosts.
	t.Setenv("GH_TOKEN", "ghp_should_not_leak")
	var leakedAuth string
	srvNoLeak := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/AwayerCode/Andon/releases/latest":
			w.WriteHeader(http.StatusNotFound)
		case "/repos/AwayerCode/Andon/releases/latest":
			leakedAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvNoLeak.Close()

	_, err = workspace.RunUpdate(context.Background(), workspace.UpdateOptions{
		CurrentVersion: "v0.20.0",
		OS:             "darwin",
		Arch:           "arm64",
		BinaryPath:     binPath,
		CLIOnly:        true,
		WebBaseURL:     srvNoLeak.URL,
		APIBaseURL:     srvNoLeak.URL,
		HTTPClient:     srvNoLeak.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), "pass --version") {
		t.Fatalf("expected actionable error when both web redirect and API fail, got: %v", err)
	}
	if leakedAuth != "" {
		t.Fatalf("ambient GH_TOKEN must never be sent to non-api.github.com host, got Authorization=%q", leakedAuth)
	}
}
