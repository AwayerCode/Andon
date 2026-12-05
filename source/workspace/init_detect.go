package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/shared"
)

// SupportedInitAgents lists the headless agent CLIs supported by the interactive `andon init` wizard.
var SupportedInitAgents = []string{"agy", "codex"}

// DefaultEffortLevels lists the standard reasoning effort options when a model does not declare its own.
var DefaultEffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// BranchDetection holds discovered branches and recommended defaults for branches.prod / branches.dev.
type BranchDetection struct {
	Branches    []string
	DefaultProd string
	DefaultDev  string
}

// AgentInfo describes whether a supported headless agent CLI is installed on the current machine.
type AgentInfo struct {
	Name      string
	Path      string
	Installed bool
}

// ModelOption describes a selectable model and its supported reasoning effort metadata.
type ModelOption struct {
	ID               string
	DisplayName      string
	DefaultEffort    string
	SupportedEfforts []string
	// InferredEffort is non-empty for agy models whose ID already encodes a reasoning suffix
	// (e.g. gemini-4-neon-high -> "high"), allowing the wizard to auto-fill and skip effort selection.
	InferredEffort string
}

// InitDetectDeps injects environment probes for deterministic offline testing.
type InitDetectDeps struct {
	LookPath func(file string) (string, error)
	HomeDir  func() (string, error)
	Getenv   func(key string) string
	RunTool  func(ctx context.Context, name string, args ...string) (string, error)
}

func normalizeInitDetectDeps(d InitDetectDeps) InitDetectDeps {
	if d.LookPath == nil {
		d.LookPath = exec.LookPath
	}
	if d.HomeDir == nil {
		d.HomeDir = os.UserHomeDir
	}
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.RunTool == nil {
		d.RunTool = runDetectToolCommand
	}
	return d
}

func runDetectToolCommand(ctx context.Context, name string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := 5 * time.Second
	if strings.EqualFold(strings.TrimSpace(name), "agy") {
		// `agy models` queries remote model catalogs and commonly takes 3-6s; allow 15s.
		timeout = 15 * time.Second
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return stdout.String(), nil
}

// DetectBranches discovers local and origin/* branches and recommends defaults for prod and dev.
func DetectBranches(ctx context.Context, repoRoot, explicitDev string) BranchDetection {
	if ctx == nil {
		ctx = context.Background()
	}

	var originHead string
	if out, _, err := shared.RunCommand(ctx, repoRoot, "git", "symbolic-ref", "refs/remotes/origin/HEAD"); err == nil {
		const prefix = "refs/remotes/origin/"
		trimmed := strings.TrimSpace(out)
		if strings.HasPrefix(trimmed, prefix) {
			originHead = strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	current := strings.TrimSpace(shared.CurrentBranch(ctx, repoRoot))

	var refList []string
	if out, _, err := shared.RunCommand(ctx, repoRoot, "git", "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes/origin"); err == nil {
		refList = ParseGitBranchRefs(out)
	}

	branchSet := make(map[string]struct{}, len(refList)+4)
	addBranch := func(b string) {
		b = strings.TrimSpace(b)
		if b == "" || b == "HEAD" {
			return
		}
		branchSet[b] = struct{}{}
	}
	for _, b := range refList {
		addBranch(b)
	}
	addBranch(originHead)
	addBranch(current)
	addBranch(explicitDev)

	hasBranch := func(name string) bool {
		_, ok := branchSet[name]
		return ok
	}

	// Recommend prod branch: origin/HEAD -> main -> master -> current -> "main"
	defaultProd := ""
	switch {
	case originHead != "":
		defaultProd = originHead
	case hasBranch("main"):
		defaultProd = "main"
	case hasBranch("master"):
		defaultProd = "master"
	case current != "":
		defaultProd = current
	default:
		defaultProd = defaultTargetBranch
	}

	// Recommend dev branch: explicit --target-branch -> dev -> develop -> prod
	defaultDev := strings.TrimSpace(explicitDev)
	if defaultDev == "" {
		switch {
		case hasBranch("dev"):
			defaultDev = "dev"
		case hasBranch("develop"):
			defaultDev = "develop"
		default:
			defaultDev = defaultProd
		}
	}

	if len(branchSet) == 0 {
		addBranch("main")
		addBranch("dev")
	} else {
		addBranch(defaultProd)
		addBranch(defaultDev)
	}

	// Prioritize common and recommended branches at the top, followed by alphabetical order.
	priorityOrder := []string{defaultProd, defaultDev, "main", "master", "dev", "develop", current}
	ordered := make([]string, 0, len(branchSet))
	emitted := make(map[string]struct{}, len(branchSet))
	for _, b := range priorityOrder {
		if b == "" {
			continue
		}
		if _, ok := branchSet[b]; ok {
			if _, seen := emitted[b]; !seen {
				ordered = append(ordered, b)
				emitted[b] = struct{}{}
			}
		}
	}
	rest := make([]string, 0, len(branchSet)-len(emitted))
	for b := range branchSet {
		if _, seen := emitted[b]; !seen {
			rest = append(rest, b)
		}
	}
	sort.Strings(rest)
	ordered = append(ordered, rest...)

	return BranchDetection{
		Branches:    ordered,
		DefaultProd: defaultProd,
		DefaultDev:  defaultDev,
	}
}

// ParseGitBranchRefs extracts deduplicated branch names from `git for-each-ref --format=%(refname)` output.
func ParseGitBranchRefs(raw string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		ref := strings.TrimSpace(line)
		if ref == "" {
			continue
		}
		var name string
		switch {
		case strings.HasPrefix(ref, "refs/heads/"):
			name = strings.TrimPrefix(ref, "refs/heads/")
		case strings.HasPrefix(ref, "refs/remotes/origin/"):
			name = strings.TrimPrefix(ref, "refs/remotes/origin/")
			if name == "HEAD" || name == "" {
				continue
			}
		default:
			continue
		}
		if name == "" {
			continue
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

// DetectAgents checks PATH availability for supported init agents (`agy`, `codex`).
func DetectAgents(deps InitDetectDeps) []AgentInfo {
	deps = normalizeInitDetectDeps(deps)
	agents := make([]AgentInfo, 0, len(SupportedInitAgents))
	for _, name := range SupportedInitAgents {
		p, err := deps.LookPath(name)
		agents = append(agents, AgentInfo{
			Name:      name,
			Path:      strings.TrimSpace(p),
			Installed: err == nil && strings.TrimSpace(p) != "",
		})
	}
	return agents
}

// DetectAgentModels dynamically discovers selectable models for `agy` or `codex`.
// Returns nil on failure/offline so callers gracefully fall back to the default (empty) option.
func DetectAgentModels(ctx context.Context, agentName string, deps InitDetectDeps) []ModelOption {
	deps = normalizeInitDetectDeps(deps)
	switch strings.ToLower(strings.TrimSpace(agentName)) {
	case "agy":
		for attempt := 0; attempt < 2; attempt++ {
			out, err := deps.RunTool(ctx, "agy", "models")
			if err == nil {
				if models := ParseAgyModelsOutput(out); len(models) > 0 {
					return models
				}
			}
		}
		return nil

	case "codex":
		// 1. Live `codex debug models`
		if out, err := deps.RunTool(ctx, "codex", "debug", "models"); err == nil {
			if models, pErr := ParseCodexModelsJSON([]byte(out)); pErr == nil && len(models) > 0 {
				return models
			}
		}
		// 2. Local `$CODEX_HOME/models_cache.json` (defaulting to `~/.codex/models_cache.json`)
		if cachePath := resolveCodexModelsCachePath(deps); cachePath != "" {
			if raw, err := os.ReadFile(cachePath); err == nil {
				if models, pErr := ParseCodexModelsJSON(raw); pErr == nil && len(models) > 0 {
					return models
				}
			}
		}
		// 3. Offline bundled catalog `codex debug models --bundled`
		if out, err := deps.RunTool(ctx, "codex", "debug", "models", "--bundled"); err == nil {
			if models, pErr := ParseCodexModelsJSON([]byte(out)); pErr == nil && len(models) > 0 {
				return models
			}
		}
		return nil

	default:
		return nil
	}
}

func resolveCodexModelsCachePath(deps InitDetectDeps) string {
	if codexHome := strings.TrimSpace(deps.Getenv("CODEX_HOME")); codexHome != "" {
		return filepath.Join(filepath.Clean(codexHome), "models_cache.json")
	}
	if home, err := deps.HomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(filepath.Clean(strings.TrimSpace(home)), ".codex", "models_cache.json")
	}
	return ""
}

// InferEffortFromModelID extracts a built-in reasoning effort suffix from an agy model ID
// (e.g. "gemini-4-neon-high" -> "high", "gemini-4-neon-xhigh" -> "xhigh").
func InferEffortFromModelID(modelID string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	// Check longer suffix "-xhigh" before "-high".
	for _, level := range []string{"xhigh", "high", "medium", "low", "max"} {
		if strings.HasSuffix(lower, "-"+level) {
			return level
		}
	}
	return ""
}

// ParseAgyModelsOutput parses tab-separated `<id>\t<displayName>` lines from `agy models` stdout.
func ParseAgyModelsOutput(raw string) []ModelOption {
	seen := make(map[string]struct{})
	var out []ModelOption
	for _, rawLine := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var id, display string
		if parts := strings.SplitN(line, "\t", 2); len(parts) == 2 {
			id = strings.TrimSpace(parts[0])
			display = strings.TrimSpace(parts[1])
		} else {
			// Skip status prose lines that contain spaces rather than a single model ID.
			if strings.ContainsAny(line, " \t") {
				continue
			}
			id = line
		}
		if id == "" || strings.ContainsAny(id, " \t") {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if display == "" {
			display = id
		}
		inferred := InferEffortFromModelID(id)
		out = append(out, ModelOption{
			ID:               id,
			DisplayName:      display,
			DefaultEffort:    inferred,
			SupportedEfforts: append([]string(nil), DefaultEffortLevels...),
			InferredEffort:   inferred,
		})
	}
	return out
}

type codexModelCatalog struct {
	Models []codexCatalogModel `json:"models"`
}

type codexCatalogModel struct {
	Slug                     string `json:"slug"`
	DisplayName              string `json:"display_name"`
	Visibility               string `json:"visibility"`
	Priority                 int    `json:"priority"`
	DefaultReasoningLevel    string `json:"default_reasoning_level"`
	SupportedReasoningLevels []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
}

// ParseCodexModelsJSON parses `codex debug models` / `models_cache.json` JSON,
// keeping only models with `visibility == "list"` ordered by ascending `priority`.
func ParseCodexModelsJSON(raw []byte) ([]ModelOption, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var catalog codexModelCatalog
	if err := json.Unmarshal(trimmed, &catalog); err != nil {
		return nil, err
	}

	var visible []codexCatalogModel
	for _, m := range catalog.Models {
		if !strings.EqualFold(strings.TrimSpace(m.Visibility), "list") {
			continue
		}
		if strings.TrimSpace(m.Slug) == "" {
			continue
		}
		visible = append(visible, m)
	}
	sort.SliceStable(visible, func(i, j int) bool {
		pi, pj := visible[i].Priority, visible[j].Priority
		if pi <= 0 && pj > 0 {
			return false
		}
		if pj <= 0 && pi > 0 {
			return true
		}
		return pi < pj
	})

	seen := make(map[string]struct{}, len(visible))
	out := make([]ModelOption, 0, len(visible))
	for _, m := range visible {
		slug := strings.TrimSpace(m.Slug)
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}

		display := strings.TrimSpace(m.DisplayName)
		if display == "" {
			display = slug
		}

		efforts := make([]string, 0, len(m.SupportedReasoningLevels))
		effortSeen := make(map[string]struct{}, len(m.SupportedReasoningLevels))
		for _, lvl := range m.SupportedReasoningLevels {
			e := strings.TrimSpace(lvl.Effort)
			if e == "" {
				continue
			}
			if _, ok := effortSeen[e]; !ok {
				effortSeen[e] = struct{}{}
				efforts = append(efforts, e)
			}
		}
		if len(efforts) == 0 {
			efforts = append([]string(nil), DefaultEffortLevels...)
		}

		out = append(out, ModelOption{
			ID:               slug,
			DisplayName:      display,
			DefaultEffort:    strings.TrimSpace(m.DefaultReasoningLevel),
			SupportedEfforts: efforts,
		})
	}
	return out, nil
}
