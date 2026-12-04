package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/AwayerCode/Andon/internal/issue"
	"github.com/AwayerCode/Andon/internal/shared"
)

// Status represents the outcome of a single diagnostic check.
type Status string

const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skip"
)

// CheckItem records the result of a single diagnostic check.
type CheckItem struct {
	Name    string `json:"name"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Summary aggregates check counts by status.
type Summary struct {
	OK   int `json:"ok"`
	Warn int `json:"warn"`
	Fail int `json:"fail"`
	Skip int `json:"skip"`
}

// Report is the full read-only diagnostic report produced by `andon doctor`.
type Report struct {
	RepoRoot string      `json:"repoRoot,omitempty"`
	Summary  Summary     `json:"summary"`
	Checks   []CheckItem `json:"checks"`
}

// HasFailures reports whether any blocking check failed.
func (r *Report) HasFailures() bool {
	return r != nil && r.Summary.Fail > 0
}

// Add appends a CheckItem and updates summary counts.
func (r *Report) Add(item CheckItem) {
	r.Checks = append(r.Checks, item)
	switch item.Status {
	case StatusOK:
		r.Summary.OK++
	case StatusWarn:
		r.Summary.Warn++
	case StatusFail:
		r.Summary.Fail++
	case StatusSkip:
		r.Summary.Skip++
	}
}

// FormatText renders a concise human-readable diagnostic report.
func (r *Report) FormatText() string {
	var b strings.Builder
	b.WriteString("Andon Doctor Report\n")
	if r.RepoRoot != "" {
		fmt.Fprintf(&b, "Repo: %s\n\n", r.RepoRoot)
	} else {
		b.WriteString("Repo: (not inside a git repository)\n\n")
	}

	for _, c := range r.Checks {
		tag := strings.ToUpper(string(c.Status))
		fmt.Fprintf(&b, "  [%-4s] %-8s %s\n", tag, c.Name, c.Message)
		if c.Hint != "" {
			fmt.Fprintf(&b, "         hint: %s\n", c.Hint)
		}
	}

	fmt.Fprintf(&b, "\nSummary: %d ok, %d warn, %d fail, %d skip\n",
		r.Summary.OK, r.Summary.Warn, r.Summary.Fail, r.Summary.Skip)
	return b.String()
}

// Deps injects environment probes for deterministic, offline unit testing.
type Deps struct {
	LookPath func(file string) (string, error)
	HomeDir  func() (string, error)
	RepoRoot func() (string, error)
	Getenv   func(key string) string
}

// DefaultDeps returns the production OS/Git dependency probes.
func DefaultDeps() Deps {
	return Deps{
		LookPath: exec.LookPath,
		HomeDir:  os.UserHomeDir,
		RepoRoot: shared.RepoRoot,
		Getenv:   os.Getenv,
	}
}

func normalizeDeps(d Deps) Deps {
	def := DefaultDeps()
	if d.LookPath == nil {
		d.LookPath = def.LookPath
	}
	if d.HomeDir == nil {
		d.HomeDir = def.HomeDir
	}
	if d.RepoRoot == nil {
		d.RepoRoot = def.RepoRoot
	}
	if d.Getenv == nil {
		d.Getenv = def.Getenv
	}
	return d
}

// Run executes all read-only diagnostic checks without modifying any files on disk.
func Run(ctx context.Context, deps Deps) *Report {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = normalizeDeps(deps)

	report := &Report{}

	// 1. git availability
	gitItem := checkGit(deps)
	report.Add(gitItem)

	// Probe repository root (gracefully empty outside a Git repository)
	var repoRoot string
	if root, err := deps.RepoRoot(); err == nil && strings.TrimSpace(root) != "" {
		repoRoot = filepath.Clean(strings.TrimSpace(root))
		report.RepoRoot = repoRoot
	}

	// 2. gh availability and authentication status
	ghItem, ghOK := checkGH(ctx, deps, repoRoot)
	report.Add(ghItem)

	// 3. andon.yaml validity
	cfgItem, cfg := checkConfig(repoRoot)
	report.Add(cfgItem)

	// 4. optional GitHub Project board connectivity
	report.Add(checkBoard(ctx, repoRoot, cfg, ghOK))

	// 5. .agents/hooks.json integration
	report.Add(checkHooks(repoRoot))

	// 6. skills integrity, drift detection, and legacy global skills warning
	report.Add(checkSkills(deps, repoRoot))

	return report
}

func checkGit(deps Deps) CheckItem {
	gitPath, err := deps.LookPath("git")
	if err != nil {
		return CheckItem{
			Name:    "git",
			Status:  StatusFail,
			Message: fmt.Sprintf("git not found in PATH: %v", err),
			Hint:    "Install git and ensure it is available in PATH",
		}
	}
	return CheckItem{
		Name:    "git",
		Status:  StatusOK,
		Message: fmt.Sprintf("git available (%s)", gitPath),
	}
}

func checkGH(ctx context.Context, deps Deps, repoRoot string) (CheckItem, bool) {
	ghPath, err := deps.LookPath("gh")
	if err != nil {
		return CheckItem{
			Name:    "gh",
			Status:  StatusFail,
			Message: fmt.Sprintf("gh not found in PATH: %v", err),
			Hint:    "Install GitHub CLI (gh) and run `gh auth login`",
		}, false
	}
	if _, _, err := shared.RunCommand(ctx, repoRoot, "gh", "auth", "status"); err != nil {
		return CheckItem{
			Name:    "gh",
			Status:  StatusFail,
			Message: fmt.Sprintf("gh is installed (%s) but not authenticated: %v", ghPath, err),
			Hint:    "Run `gh auth login` to authenticate GitHub CLI",
		}, false
	}
	return CheckItem{
		Name:    "gh",
		Status:  StatusOK,
		Message: fmt.Sprintf("gh available and authenticated (%s)", ghPath),
	}, true
}

func checkConfig(repoRoot string) (CheckItem, *shared.Config) {
	if repoRoot == "" {
		return CheckItem{
			Name:    "config",
			Status:  StatusSkip,
			Message: "Not inside a Git repository; skipping andon.yaml check",
		}, nil
	}

	cfgPath := filepath.Join(repoRoot, "andon.yaml")
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		return CheckItem{
			Name:    "config",
			Status:  StatusFail,
			Message: fmt.Sprintf("Missing project config file %s", cfgPath),
			Hint:    "Run `andon init` to generate a minimal valid andon.yaml",
		}, nil
	}

	cfg, err := shared.LoadConfigFromFile(repoRoot, cfgPath)
	if err != nil {
		return CheckItem{
			Name:    "config",
			Status:  StatusFail,
			Message: fmt.Sprintf("andon.yaml validation failed: %v", err),
			Hint:    "Fix andon.yaml based on the validation error",
		}, nil
	}

	minVer := cfg.MinVersion
	if minVer == "" {
		minVer = "unset"
	}
	boardDesc := "disabled"
	if cfg.HasBoard() {
		boardDesc = fmt.Sprintf("enabled (%s#%d)", cfg.Board.Owner, cfg.Board.ProjectNumber)
	}

	return CheckItem{
		Name:    "config",
		Status:  StatusOK,
		Message: fmt.Sprintf("andon.yaml is valid (targetBranch=%s, minVersion=%s, board=%s)", cfg.PR.TargetBranch, minVer, boardDesc),
	}, cfg
}

func checkBoard(ctx context.Context, repoRoot string, cfg *shared.Config, ghOK bool) CheckItem {
	if repoRoot == "" {
		return CheckItem{
			Name:    "board",
			Status:  StatusSkip,
			Message: "Not inside a Git repository; skipping board connectivity check",
		}
	}
	if cfg == nil {
		return CheckItem{
			Name:    "board",
			Status:  StatusSkip,
			Message: "andon.yaml failed validation; skipping board connectivity check",
		}
	}
	if !cfg.HasBoard() {
		return CheckItem{
			Name:    "board",
			Status:  StatusSkip,
			Message: "andon.yaml.board is not configured (board-free mode); skipping board connectivity check",
		}
	}
	if !ghOK {
		return CheckItem{
			Name:    "board",
			Status:  StatusSkip,
			Message: "gh is unavailable or unauthenticated; skipping board connectivity check",
		}
	}

	meta, err := issue.LoadProjectMeta(ctx, cfg)
	if err != nil {
		return CheckItem{
			Name:    "board",
			Status:  StatusFail,
			Message: fmt.Sprintf("GitHub Project board unreachable (%s#%d): %v", cfg.Board.Owner, cfg.Board.ProjectNumber, err),
			Hint:    "Check board.owner / board.projectNumber / board.statusField in andon.yaml, or run `gh auth refresh -s project`",
		}
	}

	var missingOpts []string
	for _, key := range []string{"todo", "in-progress", "done"} {
		optName := cfg.Board.Statuses[key]
		if _, ok := meta.StatusOptions[optName]; !ok {
			missingOpts = append(missingOpts, fmt.Sprintf("%s=%q", key, optName))
		}
	}
	if len(missingOpts) > 0 {
		return CheckItem{
			Name:    "board",
			Status:  StatusFail,
			Message: fmt.Sprintf("Project #%d field %q is missing configured status option(s): %s", cfg.Board.ProjectNumber, cfg.Board.StatusField, strings.Join(missingOpts, ", ")),
			Hint:    "Verify andon.yaml.board.statuses matches the GitHub Project status option names",
		}
	}

	return CheckItem{
		Name:    "board",
		Status:  StatusOK,
		Message: fmt.Sprintf("GitHub Project board reachable (%s#%d, field=%s, id=%s)", cfg.Board.Owner, cfg.Board.ProjectNumber, cfg.Board.StatusField, meta.ProjectID),
	}
}

func checkHooks(repoRoot string) CheckItem {
	if repoRoot == "" {
		return CheckItem{
			Name:    "hooks",
			Status:  StatusSkip,
			Message: "Not inside a Git repository; skipping .agents/hooks.json check",
		}
	}

	hooksPath := filepath.Join(repoRoot, ".agents", "hooks.json")
	raw, err := os.ReadFile(hooksPath)
	if errors.Is(err, os.ErrNotExist) {
		return CheckItem{
			Name:    "hooks",
			Status:  StatusWarn,
			Message: fmt.Sprintf("%s not found; PreToolUse gate is not configured", hooksPath),
			Hint:    "Run `andon init` to configure .agents/hooks.json",
		}
	}
	if err != nil {
		return CheckItem{
			Name:    "hooks",
			Status:  StatusFail,
			Message: fmt.Sprintf("Failed to read %s: %v", hooksPath, err),
			Hint:    "Check permissions and path for .agents/hooks.json",
		}
	}

	rootObj, err := decodeJSONObject(raw, hooksPath)
	if err != nil {
		return CheckItem{
			Name:    "hooks",
			Status:  StatusFail,
			Message: err.Error(),
			Hint:    "Fix the JSON syntax in .agents/hooks.json and retry",
		}
	}

	matchedCmd, groupName, ok := findAndonPreToolUseHook(rootObj)
	if !ok {
		return CheckItem{
			Name:    "hooks",
			Status:  StatusWarn,
			Message: fmt.Sprintf("%s is valid JSON, but no PreToolUse hook invoking `andon hook pre-tool-use` was found", hooksPath),
			Hint:    "Run `andon init` to merge andon-workflow-gate",
		}
	}

	if groupName != "" {
		return CheckItem{
			Name:    "hooks",
			Status:  StatusOK,
			Message: fmt.Sprintf(".agents/hooks.json has PreToolUse gate wired (group=%s, command=%q)", groupName, matchedCmd),
		}
	}
	return CheckItem{
		Name:    "hooks",
		Status:  StatusOK,
		Message: fmt.Sprintf(".agents/hooks.json has PreToolUse gate wired (command=%q)", matchedCmd),
	}
}

func decodeJSONObject(raw []byte, source string) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", source, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%s has trailing content and is not valid JSON", source)
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, fmt.Errorf("%s top-level value must be a JSON object", source)
	}
	return obj, nil
}

func findAndonPreToolUseHook(root map[string]any) (command string, group string, found bool) {
	// Check top-level PreToolUse first if present.
	if pre, ok := root["PreToolUse"]; ok {
		if cmd, ok := scanPreToolUseEntries(pre); ok {
			return cmd, "", true
		}
	}
	// Deterministic key order across named hook groups (e.g. "andon-workflow-gate").
	keys := make([]string, 0, len(root))
	for k := range root {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		groupMap, ok := root[k].(map[string]any)
		if !ok {
			continue
		}
		if pre, has := groupMap["PreToolUse"]; has {
			if cmd, ok := scanPreToolUseEntries(pre); ok {
				return cmd, k, true
			}
		}
	}
	return "", "", false
}

func scanPreToolUseEntries(val any) (string, bool) {
	entries, ok := val.([]any)
	if !ok {
		return "", false
	}
	for _, entry := range entries {
		entryMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if cmd, ok := matchHookObject(entryMap); ok {
			return cmd, true
		}
		hooksArr, ok := entryMap["hooks"].([]any)
		if !ok {
			continue
		}
		for _, h := range hooksArr {
			hMap, ok := h.(map[string]any)
			if !ok {
				continue
			}
			if cmd, ok := matchHookObject(hMap); ok {
				return cmd, true
			}
		}
	}
	return "", false
}

func matchHookObject(obj map[string]any) (string, bool) {
	if typeStr, ok := obj["type"].(string); ok && strings.TrimSpace(typeStr) != "" && !strings.EqualFold(strings.TrimSpace(typeStr), "command") {
		return "", false
	}
	cmdStr, ok := obj["command"].(string)
	if !ok {
		return "", false
	}
	if IsAndonPreToolUseCommand(cmdStr) {
		return strings.TrimSpace(cmdStr), true
	}
	return "", false
}

// IsAndonPreToolUseCommand reports whether a hook command invokes `andon hook pre-tool-use`
// (case-insensitive binary name, compatible with andon.exe and Unix/Windows paths).
func IsAndonPreToolUseCommand(raw string) bool {
	tokens := splitHookCommand(raw)
	// Skip optional leading KEY=VALUE env assignments or `env` wrapper.
	i := 0
	for i < len(tokens) {
		if strings.EqualFold(tokens[i], "env") {
			i++
			continue
		}
		if isEnvAssign(tokens[i]) {
			i++
			continue
		}
		break
	}
	if len(tokens)-i < 3 {
		return false
	}
	base := strings.ToLower(crossPlatformBase(tokens[i]))
	if base != "andon" && base != "andon.exe" {
		return false
	}
	return strings.EqualFold(tokens[i+1], "hook") && strings.EqualFold(tokens[i+2], "pre-tool-use")
}

// splitHookCommand splits a command line on whitespace while respecting single/double quotes
// and preserving backslashes so Windows paths like C:\tools\andon.exe remain intact.
func splitHookCommand(s string) []string {
	var tokens []string
	var cur strings.Builder
	var quote rune
	inToken := false

	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func isEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isIdent := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !isIdent {
			return false
		}
	}
	return true
}

func crossPlatformBase(p string) string {
	trimmed := strings.TrimRight(p, `/\`)
	if trimmed == "" {
		return ""
	}
	idx := strings.LastIndexAny(trimmed, `/\`)
	if idx < 0 {
		return trimmed
	}
	return trimmed[idx+1:]
}

func checkSkills(deps Deps, repoRoot string) CheckItem {
	status := StatusOK
	var messages []string
	var hints []string

	envDir := strings.TrimSpace(deps.Getenv("ANDON_SKILL_DIR"))
	if envDir != "" {
		var envMissing []string
		for _, role := range shared.ManagedSkillRoles {
			name := "andon-" + role
			p := filepath.Join(envDir, name, "SKILL.md")
			if _, err := os.ReadFile(p); err != nil {
				envMissing = append(envMissing, name)
			}
		}
		if len(envMissing) > 0 {
			status = StatusWarn
			messages = append(messages, fmt.Sprintf("ANDON_SKILL_DIR=%s missing or unreadable: %s", envDir, strings.Join(envMissing, ", ")))
			hints = append(hints, "Populate all 5 andon-* skills under ANDON_SKILL_DIR or unset ANDON_SKILL_DIR")
		} else {
			messages = append(messages, fmt.Sprintf("ANDON_SKILL_DIR=%s complete (5/5)", envDir))
		}
	}

	var effectiveSource string
	if repoRoot != "" {
		var missing, drifted, unreadable []string
		presentCount := 0
		for _, role := range shared.ManagedSkillRoles {
			name := "andon-" + role
			p := filepath.Join(repoRoot, ".agents", "skills", name, "SKILL.md")
			raw, err := os.ReadFile(p)
			if errors.Is(err, os.ErrNotExist) {
				missing = append(missing, name)
				continue
			}
			if err != nil {
				unreadable = append(unreadable, name)
				continue
			}
			presentCount++
			embedded, embErr := shared.ReadEmbeddedRoleSkill(role)
			if embErr != nil {
				unreadable = append(unreadable, name)
				continue
			}
			if !bytes.Equal(shared.NormalizeLF(raw), shared.NormalizeLF(embedded)) {
				drifted = append(drifted, name)
			}
		}

		switch {
		case envDir != "":
			effectiveSource = "env"
		case presentCount == len(shared.ManagedSkillRoles):
			effectiveSource = "project"
		case presentCount > 0:
			effectiveSource = "project+embedded"
		default:
			effectiveSource = "embedded"
		}

		if len(missing) == 0 && len(drifted) == 0 && len(unreadable) == 0 {
			messages = append(messages, fmt.Sprintf("Project .agents/skills/andon-* complete (5/5) and matches embedded version (source=%s)", effectiveSource))
		} else {
			status = StatusWarn
			var issues []string
			if len(missing) > 0 {
				issues = append(issues, fmt.Sprintf("missing: %s", strings.Join(missing, ", ")))
			}
			if len(drifted) > 0 {
				issues = append(issues, fmt.Sprintf("drifted from embedded: %s", strings.Join(drifted, ", ")))
			}
			if len(unreadable) > 0 {
				issues = append(issues, fmt.Sprintf("unreadable: %s", strings.Join(unreadable, ", ")))
			}
			messages = append(messages, fmt.Sprintf("Project .agents/skills/andon-* issues (source=%s; %s)", effectiveSource, strings.Join(issues, "; ")))
			hints = append(hints, "Run `andon skill install --force` to sync all 5 project-level andon-* skills")
		}
	} else {
		if envDir != "" {
			effectiveSource = "env"
		} else {
			effectiveSource = "embedded"
			messages = append(messages, "Not inside a Git repository; falling back to embedded SkillsFS (5/5, source=embedded)")
		}
	}

	// Read-only scan for legacy global ~/.agents/skills/andon* remnants.
	if home, err := deps.HomeDir(); err == nil && strings.TrimSpace(home) != "" {
		globalSkillsDir := filepath.Join(filepath.Clean(strings.TrimSpace(home)), ".agents", "skills")
		sameAsProject := repoRoot != "" && filepath.Clean(filepath.Join(repoRoot, ".agents", "skills")) == globalSkillsDir

		candidates := []string{"andon"}
		if !sameAsProject {
			for _, role := range shared.ManagedSkillRoles {
				candidates = append(candidates, "andon-"+role)
			}
		}

		var legacyFound []string
		for _, name := range candidates {
			p := filepath.Join(globalSkillsDir, name)
			if _, statErr := os.Lstat(p); statErr == nil {
				legacyFound = append(legacyFound, name)
			}
		}
		if len(legacyFound) > 0 {
			status = StatusWarn
			messages = append(messages, fmt.Sprintf("Detected legacy global skill residue (%s): %s", globalSkillsDir, strings.Join(legacyFound, ", ")))
			hints = append(hints, fmt.Sprintf("Remove legacy andon* directories under %s to avoid conflicts with project-level skills", globalSkillsDir))
		}
	}

	return CheckItem{
		Name:    "skills",
		Status:  status,
		Message: strings.Join(messages, "; "),
		Hint:    strings.Join(hints, "; "),
	}
}
