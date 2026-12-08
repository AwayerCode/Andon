package workspace

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/shared"
)

const (
	defaultReleaseRepo = "AwayerCode/Andon"
	defaultAPIBaseURL  = "https://api.github.com"
	defaultWebBaseURL  = "https://github.com"
	maxDownloadBytes   = 128 << 20 // 128 MiB safety cap
	maxChecksumsBytes  = 1 << 20   // 1 MiB safety cap
)

// UpdateOptions configures `andon update`.
type UpdateOptions struct {
	Version    string
	CLIOnly    bool
	SkillsOnly bool
	Force      bool
	DryRun     bool

	// Optional overrides for deterministic offline testing.
	Repo           string
	CurrentVersion string
	OS             string
	Arch           string
	BinaryPath     string
	RepoRoot       string
	RepoRootSet    bool
	APIBaseURL     string
	WebBaseURL     string
	DownloadBase   string
	GitHubToken    string
	HTTPClient     *http.Client
	RunNewBinary   func(ctx context.Context, binaryPath, repoRoot string, args ...string) (string, error)
}

// UpdateReport summarizes the result of `andon update`.
type UpdateReport struct {
	DryRun          bool   `json:"dryRun"`
	CurrentVersion  string `json:"currentVersion"`
	TargetVersion   string `json:"targetVersion,omitempty"`
	BinaryPath      string `json:"binaryPath,omitempty"`
	CLIStatus       string `json:"cliStatus"` // updated | up-to-date | would-update | skipped
	CLIDetail       string `json:"cliDetail,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	RepoRoot        string `json:"repoRoot,omitempty"`
	SkillsStatus    string `json:"skillsStatus"` // updated | unchanged | would-update | skipped
	SkillsDetail    string `json:"skillsDetail,omitempty"`
	SkillSyncOutput string `json:"skillSyncOutput,omitempty"`
}

// RunUpdate updates the `andon` CLI binary (from GitHub Releases with SHA256 verification)
// and synchronizes the 3 project-level `.agents/skills/andon-*` files in an onboarded repository.
func RunUpdate(ctx context.Context, opts UpdateOptions) (*UpdateReport, error) {
	if opts.CLIOnly && opts.SkillsOnly {
		return nil, fmt.Errorf("--cli-only and --skills-only cannot be used together")
	}

	curVer := strings.TrimSpace(opts.CurrentVersion)
	if curVer == "" {
		curVer = shared.BuildInfo().Version
	}
	goos := strings.TrimSpace(opts.OS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.Arch)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		if envRepo := strings.TrimSpace(os.Getenv("ANDON_REPO")); envRepo != "" {
			repo = envRepo
		} else {
			repo = defaultReleaseRepo
		}
	}

	report := &UpdateReport{
		DryRun:         opts.DryRun,
		CurrentVersion: curVer,
		CLIStatus:      "skipped",
		SkillsStatus:   "skipped",
	}

	// Step 1: Update CLI binary unless --skills-only.
	binaryUpdated := false
	targetBin := strings.TrimSpace(opts.BinaryPath)
	if !opts.SkillsOnly {
		if targetBin == "" {
			exe, err := resolveCurrentExecutable()
			if err != nil {
				return nil, fmt.Errorf("failed to resolve current andon executable: %w", err)
			}
			targetBin = exe
		}
		report.BinaryPath = targetBin

		client := opts.HTTPClient
		if client == nil {
			client = &http.Client{Timeout: 2 * time.Minute}
		}

		targetVer, explicitTarget, err := resolveTargetVersion(ctx, client, opts, repo)
		if err != nil {
			return nil, err
		}
		report.TargetVersion = targetVer

		cmp, comparable := compareSemVer(curVer, targetVer)
		switch {
		case !opts.Force && comparable && cmp == 0:
			report.CLIStatus = "up-to-date"
			report.CLIDetail = fmt.Sprintf("already at %s", targetVer)
		case !opts.Force && comparable && cmp > 0:
			if explicitTarget {
				return nil, fmt.Errorf("refusing to downgrade from %s to %s without --force", curVer, targetVer)
			}
			report.CLIStatus = "up-to-date"
			report.CLIDetail = fmt.Sprintf("already newer than latest release (%s > %s); pass --force to downgrade", curVer, targetVer)
		case opts.DryRun:
			report.CLIStatus = "would-update"
			report.CLIDetail = fmt.Sprintf("would download %s (%s/%s) and replace %s", targetVer, goos, goarch, targetBin)
		default:
			sha, err := downloadVerifyAndReplaceBinary(ctx, client, opts, repo, targetVer, goos, goarch, targetBin)
			if err != nil {
				return nil, err
			}
			binaryUpdated = true
			report.CLIStatus = "updated"
			report.SHA256 = sha
			report.CLIDetail = fmt.Sprintf("updated %s -> %s (%s/%s)", curVer, targetVer, goos, goarch)
		}
	} else {
		report.CLIDetail = "skipped (--skills-only)"
	}

	// Step 2: Sync project-level skills unless --cli-only.
	if opts.CLIOnly {
		report.SkillsDetail = "skipped (--cli-only)"
		return report, nil
	}

	repoRoot := opts.RepoRoot
	if !opts.RepoRootSet {
		if root, err := shared.RepoRoot(); err == nil {
			repoRoot = root
		}
	}
	report.RepoRoot = repoRoot
	if repoRoot == "" {
		report.SkillsDetail = "not inside a Git repository; skipped project skill sync"
		return report, nil
	}
	if !isOnboardedRepo(repoRoot) {
		report.SkillsDetail = "repository is not onboarded (missing andon.yaml and .agents/skills/andon-*); run `andon init` to onboard"
		return report, nil
	}

	// When the binary was just replaced on disk, invoke the NEW binary to install its NEW embedded skills.
	if binaryUpdated {
		runner := opts.RunNewBinary
		if runner == nil {
			runner = defaultRunNewBinary
		}
		out, err := runner(ctx, targetBin, repoRoot, "skill", "install", "--force")
		if err != nil {
			return report, fmt.Errorf("CLI updated to %s, but syncing project skills via new binary failed: %w", report.TargetVersion, err)
		}
		report.SkillsStatus = "updated"
		report.SkillsDetail = fmt.Sprintf("synced %d project skills via updated andon binary", len(shared.ManagedSkillRoles))
		report.SkillSyncOutput = strings.TrimSpace(out)
		return report, nil
	}

	// In dry-run when CLI would be upgraded, note that skills will be synced by the new binary.
	if opts.DryRun && report.CLIStatus == "would-update" {
		report.SkillsStatus = "would-update"
		report.SkillsDetail = fmt.Sprintf("would run `%s skill install --force` after updating CLI", targetBin)
		return report, nil
	}

	// Otherwise (--skills-only, CLI already up-to-date, or dry-run with up-to-date CLI), sync in-process.
	skillReport, err := InstallSkills(repoRoot, true, opts.DryRun)
	if err != nil {
		return report, fmt.Errorf("failed to sync project skills: %w", err)
	}
	changed, unchanged := 0, 0
	for _, it := range skillReport.Items {
		if it.Status == StatusUnchanged {
			unchanged++
		} else {
			changed++
		}
	}
	switch {
	case opts.DryRun && changed > 0:
		report.SkillsStatus = "would-update"
		report.SkillsDetail = fmt.Sprintf("would sync %d skill(s) (%d unchanged)", changed, unchanged)
	case changed > 0:
		report.SkillsStatus = "updated"
		report.SkillsDetail = fmt.Sprintf("synced %d skill(s) (%d unchanged)", changed, unchanged)
	default:
		report.SkillsStatus = "unchanged"
		report.SkillsDetail = fmt.Sprintf("all %d project skills already match embedded version", unchanged)
	}
	return report, nil
}

// FormatText renders UpdateReport as concise human-readable terminal output.
func (r *UpdateReport) FormatText() string {
	return r.FormatTextWithColor(false)
}

// FormatTextWithColor renders UpdateReport as concise human-readable terminal output,
// optionally applying restrained ANSI status colors.
func (r *UpdateReport) FormatTextWithColor(useColor bool) string {
	var b strings.Builder
	title := "Andon Update"
	if r.DryRun {
		title += " (dry-run)"
	}
	b.WriteString(title + "\n")
	cliStatus := fmt.Sprintf("%-12s", r.CLIStatus)
	if useColor {
		cliStatus = colorizeUpdateStatus(r.CLIStatus, cliStatus)
	}
	fmt.Fprintf(&b, "  [CLI   ] %s %s\n", cliStatus, r.CLIDetail)
	if r.SHA256 != "" {
		fmt.Fprintf(&b, "           sha256: %s\n", r.SHA256)
	}
	if r.BinaryPath != "" && (r.CLIStatus == "updated" || r.CLIStatus == "would-update") {
		fmt.Fprintf(&b, "           binary: %s\n", r.BinaryPath)
	}
	skillsStatus := fmt.Sprintf("%-12s", r.SkillsStatus)
	if useColor {
		skillsStatus = colorizeUpdateStatus(r.SkillsStatus, skillsStatus)
	}
	fmt.Fprintf(&b, "  [Skills] %s %s\n", skillsStatus, r.SkillsDetail)
	if r.RepoRoot != "" && r.SkillsStatus != "skipped" {
		fmt.Fprintf(&b, "           repo:   %s\n", r.RepoRoot)
	}
	return b.String()
}

func colorizeUpdateStatus(status, padded string) string {
	switch status {
	case "updated", "up-to-date", "unchanged":
		return "\033[32m" + padded + "\033[0m"
	case "would-update":
		return "\033[33m" + padded + "\033[0m"
	case "skipped":
		return "\033[90m" + padded + "\033[0m"
	default:
		return "\033[31m" + padded + "\033[0m"
	}
}

func resolveCurrentExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		return resolved, nil
	}
	return exe, nil
}

func isOnboardedRepo(repoRoot string) bool {
	if info, err := os.Stat(filepath.Join(repoRoot, "andon.yaml")); err == nil && !info.IsDir() {
		return true
	}
	for _, role := range shared.ManagedSkillRoles {
		p := filepath.Join(repoRoot, ".agents", "skills", "andon-"+role, "SKILL.md")
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return true
		}
	}
	for _, role := range shared.LegacyRetiredSkillRoles {
		p := filepath.Join(repoRoot, ".agents", "skills", "andon-"+role, "SKILL.md")
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func normalizeReleaseVersion(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n/\\") || strings.Contains(s, "..") {
		return "", fmt.Errorf("invalid release version %q", raw)
	}
	if !strings.HasPrefix(s, "v") {
		s = "v" + s
	}
	if _, err := shared.ParseSemVer(s); err != nil {
		return "", fmt.Errorf("invalid release version %q: %w", raw, err)
	}
	return s, nil
}

func compareSemVer(current, target string) (int, bool) {
	if strings.EqualFold(strings.TrimSpace(current), "dev") {
		return 0, false
	}
	a, errA := shared.ParseSemVer(current)
	b, errB := shared.ParseSemVer(target)
	if errA != nil || errB != nil {
		return 0, false
	}
	return shared.CompareSemVer(a, b), true
}

func resolveTargetVersion(ctx context.Context, client *http.Client, opts UpdateOptions, repo string) (string, bool, error) {
	rawVer := strings.TrimSpace(opts.Version)
	if rawVer == "" {
		rawVer = strings.TrimSpace(os.Getenv("ANDON_VERSION"))
	}
	if rawVer != "" {
		ver, err := normalizeReleaseVersion(rawVer)
		return ver, true, err
	}

	customAPIBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	customWebBase := strings.TrimRight(strings.TrimSpace(opts.WebBaseURL), "/")

	// Preserve direct API querying when an explicit custom APIBaseURL is injected without WebBaseURL (e.g., unit tests).
	if customAPIBase != "" && customWebBase == "" {
		ver, err := queryLatestReleaseAPI(ctx, client, customAPIBase, repo, strings.TrimSpace(opts.GitHubToken))
		return ver, false, err
	}

	// Primary path: resolve latest tag via GitHub web redirect (`https://github.com/<repo>/releases/latest` -> `.../releases/tag/<tag>`),
	// which consumes zero GitHub REST API rate-limit quota and avoids HTTP 403 on shared/proxy IPs.
	webBase := customWebBase
	if webBase == "" {
		webBase = defaultWebBaseURL
	}
	redirectVer, redirectErr := resolveLatestVersionFromRedirect(ctx, client, webBase, repo)
	if redirectErr == nil {
		return redirectVer, false, nil
	}

	// Fallback path: GitHub REST API with optional Bearer token (env or `gh auth token`) for private repos or non-redirecting endpoints.
	apiBase := customAPIBase
	if apiBase == "" {
		apiBase = defaultAPIBaseURL
	}
	token := strings.TrimSpace(opts.GitHubToken)
	if token == "" && shouldSendAmbientGitHubToken(apiBase) {
		token = resolveAmbientGitHubToken(ctx)
	}
	apiVer, apiErr := queryLatestReleaseAPI(ctx, client, apiBase, repo, token)
	if apiErr == nil {
		return apiVer, false, nil
	}
	return "", false, fmt.Errorf("failed to resolve latest release (web redirect: %v; API fallback: %w); pass --version <vX.Y.Z> or set GH_TOKEN", redirectErr, apiErr)
}

func resolveLatestVersionFromRedirect(ctx context.Context, client *http.Client, webBase, repo string) (string, error) {
	latestURL := fmt.Sprintf("%s/%s/releases/latest", strings.TrimRight(webBase, "/"), repo)
	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	const maxAttempts = 3
	var lastErr error
	method := http.MethodHead
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt) * 300 * time.Millisecond
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(delay):
			}
		}

		req, err := http.NewRequestWithContext(ctx, method, latestURL, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "andon-updater")
		if attempt > 0 {
			req.Close = true
		}

		resp, err := noRedirectClient.Do(req)
		if err != nil {
			lastErr = err
			if isTransientHTTPNetError(err) && attempt+1 < maxAttempts {
				continue
			}
			return "", err
		}
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusMethodNotAllowed && method == http.MethodHead {
			method = http.MethodGet
			continue
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			tag, ok := extractTagFromReleaseLocation(loc)
			if !ok {
				return "", fmt.Errorf("unexpected redirect location %q from %s", loc, latestURL)
			}
			return normalizeReleaseVersion(tag)
		}

		lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, latestURL)
		if isTransientHTTPStatus(resp.StatusCode) && attempt+1 < maxAttempts {
			continue
		}
		return "", lastErr
	}
	return "", lastErr
}

func extractTagFromReleaseLocation(loc string) (string, bool) {
	if loc == "" {
		return "", false
	}
	parsed, err := url.Parse(loc)
	if err != nil {
		return "", false
	}
	const marker = "/releases/tag/"
	idx := strings.Index(parsed.Path, marker)
	if idx < 0 {
		return "", false
	}
	rawTag := strings.Trim(parsed.Path[idx+len(marker):], "/")
	if rawTag == "" || strings.Contains(rawTag, "/") {
		return "", false
	}
	tag, err := url.PathUnescape(rawTag)
	if err != nil || strings.TrimSpace(tag) == "" {
		return "", false
	}
	return tag, true
}

func queryLatestReleaseAPI(ctx context.Context, client *http.Client, apiBase, repo, bearerToken string) (string, error) {
	apiURL := fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(apiBase, "/"), repo)
	body, err := httpGetBytesWithAuth(ctx, client, apiURL, "application/vnd.github+json", bearerToken, maxChecksumsBytes)
	if err != nil {
		return "", fmt.Errorf("failed to query latest release from %s: %w", apiURL, err)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("failed to decode release metadata from %s: %w", apiURL, err)
	}
	if strings.TrimSpace(payload.TagName) == "" {
		return "", fmt.Errorf("latest release metadata from %s is missing tag_name", apiURL)
	}
	return normalizeReleaseVersion(payload.TagName)
}

func shouldSendAmbientGitHubToken(apiBase string) bool {
	u, err := url.Parse(apiBase)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), "api.github.com")
}

func resolveAmbientGitHubToken(ctx context.Context) string {
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if tok := strings.TrimSpace(os.Getenv(key)); tok != "" {
			return tok
		}
	}
	ghCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ghCtx, "gh", "auth", "token").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func releaseAssetNames(version, goos, goarch string) (archiveName, binaryName string, err error) {
	switch goos {
	case "darwin", "linux":
		archiveName = fmt.Sprintf("andon_%s_%s_%s.tar.gz", version, goos, goarch)
		binaryName = "andon"
	case "windows":
		archiveName = fmt.Sprintf("andon_%s_%s_%s.zip", version, goos, goarch)
		binaryName = "andon.exe"
	default:
		return "", "", fmt.Errorf("unsupported operating system for release update: %s", goos)
	}
	switch goarch {
	case "amd64", "arm64":
		return archiveName, binaryName, nil
	default:
		return "", "", fmt.Errorf("unsupported architecture for release update: %s", goarch)
	}
}

func downloadVerifyAndReplaceBinary(
	ctx context.Context,
	client *http.Client,
	opts UpdateOptions,
	repo, version, goos, goarch, targetBin string,
) (string, error) {
	archiveName, binaryName, err := releaseAssetNames(version, goos, goarch)
	if err != nil {
		return "", err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(opts.DownloadBase), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("ANDON_DOWNLOAD_BASE")), "/")
	}
	if baseURL == "" {
		baseURL = fmt.Sprintf("https://github.com/%s/releases/download/%s", repo, version)
	}

	archiveURL := baseURL + "/" + archiveName
	sumsURL := baseURL + "/SHA256SUMS"

	sumsBytes, err := httpGetBytes(ctx, client, sumsURL, "", maxChecksumsBytes)
	if err != nil {
		return "", fmt.Errorf("failed to download SHA256SUMS from %s: %w", sumsURL, err)
	}
	expectedSHA, ok := parseExpectedSHA256(string(sumsBytes), archiveName)
	if !ok {
		return "", fmt.Errorf("checksum entry for %s not found in SHA256SUMS", archiveName)
	}

	archiveBytes, err := httpGetBytes(ctx, client, archiveURL, "", maxDownloadBytes)
	if err != nil {
		return "", fmt.Errorf("failed to download %s: %w", archiveURL, err)
	}
	sum := sha256.Sum256(archiveBytes)
	actualSHA := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualSHA, expectedSHA) {
		return "", fmt.Errorf("SHA256 checksum mismatch for %s (expected %s, actual %s); aborting without modifying %s", archiveName, expectedSHA, actualSHA, targetBin)
	}

	var binBytes []byte
	if strings.HasSuffix(archiveName, ".zip") {
		binBytes, err = extractBinaryFromZip(archiveBytes, binaryName)
	} else {
		binBytes, err = extractBinaryFromTarGz(archiveBytes, binaryName)
	}
	if err != nil {
		return "", fmt.Errorf("failed to extract %s from %s: %w", binaryName, archiveName, err)
	}

	if err := atomicReplaceBinary(targetBin, binBytes, goos); err != nil {
		return "", fmt.Errorf("failed to replace %s: %w", targetBin, err)
	}
	return actualSHA, nil
}

func httpGetBytes(ctx context.Context, client *http.Client, url, accept string, limit int64) ([]byte, error) {
	return httpGetBytesWithAuth(ctx, client, url, accept, "", limit)
}

func httpGetBytesWithAuth(ctx context.Context, client *http.Client, url, accept, bearerToken string, limit int64) ([]byte, error) {
	const maxAttempts = 3
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt) * 300 * time.Millisecond
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "andon-updater")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		if attempt > 0 {
			// Force a fresh TCP/TLS connection on retry to avoid reusing a half-closed pooled socket.
			req.Close = true
		}

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if isTransientHTTPNetError(err) && attempt+1 < maxAttempts {
				continue
			}
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
			if isTransientHTTPStatus(resp.StatusCode) && attempt+1 < maxAttempts {
				continue
			}
			return nil, lastErr
		}

		data, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if isTransientHTTPNetError(readErr) && attempt+1 < maxAttempts {
				continue
			}
			return nil, readErr
		}
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("response from %s exceeds size limit (%d bytes)", url, limit)
		}
		return data, nil
	}
	return nil, lastErr
}

func isTransientHTTPStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func isTransientHTTPNetError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"eof",
		"connection reset",
		"broken pipe",
		"tls handshake",
		"timeout",
		"connection refused",
		"http2: client connection lost",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func parseExpectedSHA256(sumsText, targetName string) (string, bool) {
	for _, rawLine := range strings.Split(sumsText, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if name != targetName {
			continue
		}
		if len(hash) != 64 {
			return "", false
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return "", false
		}
		return hash, true
	}
	return "", false
}

func extractBinaryFromTarGz(archive []byte, binaryName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		cleanName := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(hdr.Name)), "./")
		if cleanName == binaryName {
			return io.ReadAll(io.LimitReader(tr, maxDownloadBytes))
		}
	}
	return nil, fmt.Errorf("binary %q not found in archive", binaryName)
}

func extractBinaryFromZip(archive []byte, binaryName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleanName := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(f.Name)), "./")
		if strings.EqualFold(cleanName, binaryName) {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, maxDownloadBytes))
		}
	}
	return nil, fmt.Errorf("binary %q not found in archive", binaryName)
}

func atomicReplaceBinary(targetPath string, content []byte, goos string) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".andon-update-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if goos != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			return err
		}
		cleanupTmp = false
		return nil
	}

	// On Windows, a running executable cannot be overwritten directly,
	// but it can be renamed aside before moving the new binary into place.
	oldPath := targetPath + ".old"
	_ = os.Remove(oldPath)
	hadExisting := false
	if _, statErr := os.Stat(targetPath); statErr == nil {
		if err := os.Rename(targetPath, oldPath); err != nil {
			return err
		}
		hadExisting = true
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		if hadExisting {
			_ = os.Rename(oldPath, targetPath)
		}
		return err
	}
	cleanupTmp = false
	_ = os.Remove(oldPath)
	return nil
}

func defaultRunNewBinary(ctx context.Context, binaryPath, repoRoot string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
