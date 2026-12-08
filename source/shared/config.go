package shared

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	DefaultIssueRequiredKeys = []string{"scope", "invariants", "non_goals", "acceptance"}
	DefaultPRRequiredKeys    = []string{"issue", "deviations", "evidence"}
	DefaultIssueExemptLabels = []string{"agent:meta", "exempt:trivial"}
	DefaultPRExemptLabels    = []string{"exempt:trivial"}
)

const (
	DefaultReworkLimit  = 3
	DefaultClaimTimeout = 30 * time.Minute
	DefaultLoopInterval = 30 * time.Second
	DefaultLoopTimeout  = 15 * time.Minute
)

type BranchesConfig struct {
	Dev  string `yaml:"dev"`
	Prod string `yaml:"prod"`
}

type AgentRoleConfig struct {
	Agent   string `yaml:"agent"`
	Model   string `yaml:"model"`
	Effort  string `yaml:"effort"`
	Timeout string `yaml:"timeout,omitempty"`
}

type AutoStagesConfig struct {
	Design    AgentRoleConfig `yaml:"design"`
	Implement AgentRoleConfig `yaml:"implement"`
	Verify    AgentRoleConfig `yaml:"verify"`
	Review    AgentRoleConfig `yaml:"review"` // Legacy backwards-compatible alias for verify
}

type AutoConfig struct {
	Parallel     int              `yaml:"parallel"`
	Interval     string           `yaml:"interval"`
	MaxRounds    int              `yaml:"maxRounds"`
	StageTimeout string           `yaml:"stageTimeout,omitempty"`
	IdleTimeout  string           `yaml:"idleTimeout,omitempty"`
	Close        *bool            `yaml:"close,omitempty"`
	Default      AgentRoleConfig  `yaml:"default"`
	Stages       AutoStagesConfig `yaml:"stages"`
}

// EffectiveStageTimeout resolves the configured wall-clock ceiling string for a stage.
// Precedence: auto.stages.<design|implement|verify|review>.timeout > auto.stageTimeout > auto.default.timeout.
// Rework fixes ("fix") share stages.implement, and "verify"/"review" resolve stages.verify > stages.review.
func (a AutoConfig) EffectiveStageTimeout(stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "design":
		if s := strings.TrimSpace(a.Stages.Design.Timeout); s != "" {
			return s
		}
	case "implement", "fix":
		if s := strings.TrimSpace(a.Stages.Implement.Timeout); s != "" {
			return s
		}
	case "verify", "review":
		if s := strings.TrimSpace(a.Stages.Verify.Timeout); s != "" {
			return s
		}
		if s := strings.TrimSpace(a.Stages.Review.Timeout); s != "" {
			return s
		}
	}
	if s := strings.TrimSpace(a.StageTimeout); s != "" {
		return s
	}
	return strings.TrimSpace(a.Default.Timeout)
}

// AutoCloseEnabled returns whether automatic PR merge/closeout is enabled (defaults to true).
func (a AutoConfig) AutoCloseEnabled() bool {
	if a.Close == nil {
		return true
	}
	return *a.Close
}

func applyAgentRoleOverride(dst *AgentRoleConfig, over AgentRoleConfig) {
	if s := strings.TrimSpace(over.Agent); s != "" {
		dst.Agent = s
	}
	if s := strings.TrimSpace(over.Model); s != "" {
		dst.Model = s
	}
	if s := strings.TrimSpace(over.Effort); s != "" {
		dst.Effort = s
	}
}

// EffectiveStageAgent merges stage-specific overrides over auto.default.
// Rework fixes ("fix") are part of the implementation stage and use stages.implement.
// Verification stages ("verify" / legacy "review") resolve stages.verify > stages.review > auto.default.
func (a AutoConfig) EffectiveStageAgent(stage string) AgentRoleConfig {
	out := a.Default
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "design":
		applyAgentRoleOverride(&out, a.Stages.Design)
	case "implement", "fix":
		applyAgentRoleOverride(&out, a.Stages.Implement)
	case "verify", "review":
		applyAgentRoleOverride(&out, a.Stages.Review)
		applyAgentRoleOverride(&out, a.Stages.Verify)
	}
	return out
}

type LoopRoleConfig struct {
	Agent    string `yaml:"agent,omitempty"`
	Model    string `yaml:"model,omitempty"`
	Effort   string `yaml:"effort,omitempty"`
	Timeout  string `yaml:"timeout,omitempty"`
	Interval string `yaml:"interval,omitempty"`
}

type LoopsConfig struct {
	Default   LoopRoleConfig `yaml:"default,omitempty"`
	Design    LoopRoleConfig `yaml:"design,omitempty"`
	Implement LoopRoleConfig `yaml:"implement,omitempty"`
	Verify    LoopRoleConfig `yaml:"verify,omitempty"`
}

func applyLoopRoleOverride(dst *LoopRoleConfig, over LoopRoleConfig) {
	if s := strings.TrimSpace(over.Agent); s != "" {
		dst.Agent = s
	}
	if s := strings.TrimSpace(over.Model); s != "" {
		dst.Model = s
	}
	if s := strings.TrimSpace(over.Effort); s != "" {
		dst.Effort = s
	}
	if s := strings.TrimSpace(over.Timeout); s != "" {
		dst.Timeout = s
	}
	if s := strings.TrimSpace(over.Interval); s != "" {
		dst.Interval = s
	}
}

// EffectiveRole merges role-specific overrides over loops.default.
func (l LoopsConfig) EffectiveRole(role string) LoopRoleConfig {
	out := l.Default
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "design":
		applyLoopRoleOverride(&out, l.Design)
	case "implement":
		applyLoopRoleOverride(&out, l.Implement)
	case "verify":
		applyLoopRoleOverride(&out, l.Verify)
	}
	return out
}

type IssueConfig struct {
	ExemptLabels []string  `yaml:"exemptLabels"`
	Contract     yaml.Node `yaml:"contract"`
	RequiredKeys []string  `yaml:"-"`
}

type PRConfig struct {
	TargetBranch string    `yaml:"targetBranch"`
	ExemptLabels []string  `yaml:"exemptLabels"`
	Contract     yaml.Node `yaml:"contract"`
	RequiredKeys []string  `yaml:"-"`
}

type WorktreeConfig struct {
	CloneDirs []string `yaml:"cloneDirs"`
}

type Config struct {
	RepoRoot     string         `yaml:"-"`
	ConfigPath   string         `yaml:"-"`
	MinVersion   string         `yaml:"minVersion,omitempty"`
	Branches     BranchesConfig `yaml:"branches,omitempty"`
	ReworkLimit  int            `yaml:"reworkLimit,omitempty"`
	ClaimTimeout string         `yaml:"claimTimeout,omitempty"`
	Loops        LoopsConfig    `yaml:"loops,omitempty"`
	Auto         AutoConfig     `yaml:"auto,omitempty"` // Temporary compat until #136
	Issue        IssueConfig    `yaml:"issue,omitempty"`
	PR           PRConfig       `yaml:"pr,omitempty"`
	Worktree     WorktreeConfig `yaml:"worktree,omitempty"`
}

// EffectiveReworkLimit returns the configured online rework limit (defaulting to DefaultReworkLimit).
func (c *Config) EffectiveReworkLimit() int {
	if c != nil {
		if c.ReworkLimit > 0 {
			return c.ReworkLimit
		}
		if c.Auto.MaxRounds > 0 {
			return c.Auto.MaxRounds
		}
	}
	return DefaultReworkLimit
}

// EffectiveClaimTimeout returns the configured stale claim timeout (defaulting to DefaultClaimTimeout).
func (c *Config) EffectiveClaimTimeout() time.Duration {
	if c != nil && strings.TrimSpace(c.ClaimTimeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(c.ClaimTimeout)); err == nil && d > 0 {
			return d
		}
	}
	return DefaultClaimTimeout
}

// EffectiveLoopRole resolves role settings from loops.<role>/loops.default, falling back to
// legacy auto.* fields when loops.* leaves a field unset (until #136 removes auto compat).
func (c *Config) EffectiveLoopRole(role string) LoopRoleConfig {
	if c == nil {
		return LoopRoleConfig{}
	}
	out := c.Loops.EffectiveRole(role)
	legacy := c.Auto.EffectiveStageAgent(role)
	if out.Agent == "" {
		out.Agent = strings.TrimSpace(legacy.Agent)
	}
	if out.Model == "" {
		out.Model = strings.TrimSpace(legacy.Model)
	}
	if out.Effort == "" {
		out.Effort = strings.TrimSpace(legacy.Effort)
	}
	if out.Timeout == "" {
		out.Timeout = strings.TrimSpace(c.Auto.EffectiveStageTimeout(role))
	}
	if out.Interval == "" {
		out.Interval = strings.TrimSpace(c.Auto.Interval)
	}
	return out
}

// IsProtectedBranch reports whether branch is protected (dev, prod, main, or master).
func (c *Config) IsProtectedBranch(branch string) bool {
	b := strings.TrimSpace(branch)
	if IsProtectedBranch(b, c.PR.TargetBranch) {
		return true
	}
	if c != nil && c.Branches.Prod != "" && b == c.Branches.Prod {
		return true
	}
	return false
}

func (c *Config) IsIssueExempt(labels []string) bool {
	return hasAnyLabel(labels, c.Issue.ExemptLabels)
}

func (c *Config) IsPRExempt(labels []string, base string) bool {
	if base != "" && base != c.PR.TargetBranch {
		return true
	}
	return hasAnyLabel(labels, c.PR.ExemptLabels)
}

func hasAnyLabel(labels, exempt []string) bool {
	for _, l := range labels {
		for _, ex := range exempt {
			if l == ex {
				return true
			}
		}
	}
	return false
}

// LoadConfig loads and validates andon.yaml from the repository root.
// Because andon.yaml is personal/gitignored, child git worktrees automatically
// fall back to reading <mainRepoRoot>/andon.yaml when absent in the child worktree.
func LoadConfig() (*Config, error) {
	root, err := RepoRoot()
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(root, "andon.yaml")
	if _, statErr := os.Stat(cfgPath); errors.Is(statErr, os.ErrNotExist) {
		if mainRoot := MainRepoRoot(context.Background(), root); mainRoot != "" && mainRoot != root {
			mainCfgPath := filepath.Join(mainRoot, "andon.yaml")
			if _, mainStatErr := os.Stat(mainCfgPath); mainStatErr == nil {
				return LoadConfigFromFile(root, mainCfgPath)
			}
		}
	}
	return LoadConfigFromFile(root, cfgPath)
}

// LoadConfigFromFile loads and validates an andon.yaml file from an explicit path.
func LoadConfigFromFile(repoRoot, configPath string) (*Config, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("[andon-config] failed to read config file %s: %w", configPath, err)
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && err != io.EOF {
		return nil, fmt.Errorf("[andon-config] failed to parse %s: %w", configPath, err)
	}
	cfg.RepoRoot = repoRoot
	cfg.ConfigPath = configPath
	if err := validateConfig(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func validateConfig(cfg *Config) error {
	cfg.MinVersion = strings.TrimSpace(cfg.MinVersion)
	if cfg.MinVersion != "" {
		if err := CheckMinVersion(Version, cfg.MinVersion); err != nil {
			return fmt.Errorf("[andon-config] %w", err)
		}
	}

	// Branches: require non-empty branches.dev and branches.prod (allowed to be equal).
	// Legacy configs that omit `branches` and only set `pr.targetBranch` default both dev and prod to pr.targetBranch.
	cfg.Branches.Dev = strings.TrimSpace(cfg.Branches.Dev)
	cfg.Branches.Prod = strings.TrimSpace(cfg.Branches.Prod)
	cfg.PR.TargetBranch = strings.TrimSpace(cfg.PR.TargetBranch)
	hasBranchesSection := cfg.Branches.Dev != "" || cfg.Branches.Prod != ""
	if hasBranchesSection {
		if cfg.Branches.Dev == "" {
			return fmt.Errorf("[andon-config] andon.yaml branches.dev cannot be empty")
		}
		if cfg.Branches.Prod == "" {
			return fmt.Errorf("[andon-config] andon.yaml branches.prod cannot be empty")
		}
		if cfg.PR.TargetBranch == "" {
			cfg.PR.TargetBranch = cfg.Branches.Dev
		}
	} else {
		if cfg.PR.TargetBranch == "" {
			return fmt.Errorf("[andon-config] andon.yaml is missing branches.dev and branches.prod")
		}
		cfg.Branches.Dev = cfg.PR.TargetBranch
		cfg.Branches.Prod = cfg.PR.TargetBranch
	}

	// Issue contract & exempt labels default to Andon's built-in standards when omitted.
	if cfg.Issue.ExemptLabels == nil {
		cfg.Issue.ExemptLabels = append([]string(nil), DefaultIssueExemptLabels...)
	} else {
		cfg.Issue.ExemptLabels = trimNonEmpty(cfg.Issue.ExemptLabels)
	}
	if cfg.Issue.Contract.Kind == 0 {
		cfg.Issue.RequiredKeys = append([]string(nil), DefaultIssueRequiredKeys...)
	} else {
		issueKeys, err := extractMapKeys(&cfg.Issue.Contract, "andon.yaml.issue.contract")
		if err != nil {
			return err
		}
		cfg.Issue.RequiredKeys = issueKeys
	}

	// PR contract & exempt labels default to Andon's built-in standards when omitted.
	if cfg.PR.ExemptLabels == nil {
		cfg.PR.ExemptLabels = append([]string(nil), DefaultPRExemptLabels...)
	} else {
		cfg.PR.ExemptLabels = trimNonEmpty(cfg.PR.ExemptLabels)
	}
	if cfg.PR.Contract.Kind == 0 {
		cfg.PR.RequiredKeys = append([]string(nil), DefaultPRRequiredKeys...)
	} else {
		prKeys, err := extractMapKeys(&cfg.PR.Contract, "andon.yaml.pr.contract")
		if err != nil {
			return err
		}
		cfg.PR.RequiredKeys = prKeys
	}

	// ReworkLimit, ClaimTimeout, and Loops validation (all optional).
	if cfg.ReworkLimit < 0 {
		return fmt.Errorf("[andon-config] andon.yaml reworkLimit must be >= 0")
	}
	if cfg.ClaimTimeout != "" {
		trimmed := strings.TrimSpace(cfg.ClaimTimeout)
		d, err := time.ParseDuration(trimmed)
		if err != nil || d <= 0 {
			return fmt.Errorf("[andon-config] andon.yaml claimTimeout must be a valid positive duration, got %q", cfg.ClaimTimeout)
		}
		cfg.ClaimTimeout = trimmed
	}
	validateLoopRole := func(scope string, r *LoopRoleConfig) error {
		r.Agent = strings.TrimSpace(r.Agent)
		r.Model = strings.TrimSpace(r.Model)
		r.Effort = strings.TrimSpace(r.Effort)
		if r.Timeout != "" {
			trimmed := strings.TrimSpace(r.Timeout)
			d, err := time.ParseDuration(trimmed)
			if err != nil || d < time.Minute {
				return fmt.Errorf("[andon-config] andon.yaml %s.timeout must be a valid duration >= 1m, got %q", scope, r.Timeout)
			}
			r.Timeout = trimmed
		}
		if r.Interval != "" {
			trimmed := strings.TrimSpace(r.Interval)
			d, err := time.ParseDuration(trimmed)
			if err != nil || d < 5*time.Second {
				return fmt.Errorf("[andon-config] andon.yaml %s.interval must be a valid duration >= 5s, got %q", scope, r.Interval)
			}
			r.Interval = trimmed
		}
		return nil
	}
	if err := validateLoopRole("loops.default", &cfg.Loops.Default); err != nil {
		return err
	}
	if err := validateLoopRole("loops.design", &cfg.Loops.Design); err != nil {
		return err
	}
	if err := validateLoopRole("loops.implement", &cfg.Loops.Implement); err != nil {
		return err
	}
	if err := validateLoopRole("loops.verify", &cfg.Loops.Verify); err != nil {
		return err
	}

	// Auto config validation (all fields optional; temporary compat until #136).
	if cfg.Auto.Parallel < 0 {
		return fmt.Errorf("[andon-config] andon.yaml auto.parallel must be >= 0")
	}
	if cfg.Auto.MaxRounds < 0 {
		return fmt.Errorf("[andon-config] andon.yaml auto.maxRounds must be >= 0")
	}
	cfg.Auto.Interval = strings.TrimSpace(cfg.Auto.Interval)
	if cfg.Auto.Interval != "" {
		d, err := time.ParseDuration(cfg.Auto.Interval)
		if err != nil || d < 5*time.Second {
			return fmt.Errorf("[andon-config] andon.yaml auto.interval must be a valid duration >= 5s, got %q", cfg.Auto.Interval)
		}
	}
	if cfg.Auto.StageTimeout != "" {
		trimmed := strings.TrimSpace(cfg.Auto.StageTimeout)
		d, err := time.ParseDuration(trimmed)
		if err != nil || d < time.Minute {
			return fmt.Errorf("[andon-config] andon.yaml auto.stageTimeout must be a valid duration >= 1m, got %q", cfg.Auto.StageTimeout)
		}
		cfg.Auto.StageTimeout = trimmed
	}
	if cfg.Auto.IdleTimeout != "" {
		trimmed := strings.TrimSpace(cfg.Auto.IdleTimeout)
		d, err := time.ParseDuration(trimmed)
		if err != nil || d < 30*time.Second {
			return fmt.Errorf("[andon-config] andon.yaml auto.idleTimeout must be a valid duration >= 30s, got %q", cfg.Auto.IdleTimeout)
		}
		cfg.Auto.IdleTimeout = trimmed
	}
	validateAgentRole := func(scope string, r *AgentRoleConfig) error {
		r.Agent = strings.TrimSpace(r.Agent)
		r.Model = strings.TrimSpace(r.Model)
		r.Effort = strings.TrimSpace(r.Effort)
		if r.Timeout != "" {
			trimmed := strings.TrimSpace(r.Timeout)
			d, err := time.ParseDuration(trimmed)
			if err != nil || d < time.Minute {
				return fmt.Errorf("[andon-config] andon.yaml %s.timeout must be a valid duration >= 1m, got %q", scope, r.Timeout)
			}
			r.Timeout = trimmed
		}
		return nil
	}
	if err := validateAgentRole("auto.default", &cfg.Auto.Default); err != nil {
		return err
	}
	if err := validateAgentRole("auto.stages.design", &cfg.Auto.Stages.Design); err != nil {
		return err
	}
	if err := validateAgentRole("auto.stages.implement", &cfg.Auto.Stages.Implement); err != nil {
		return err
	}
	if err := validateAgentRole("auto.stages.verify", &cfg.Auto.Stages.Verify); err != nil {
		return err
	}
	if err := validateAgentRole("auto.stages.review", &cfg.Auto.Stages.Review); err != nil {
		return err
	}

	cleanedDirs, err := validateCloneDirs(cfg.Worktree.CloneDirs)
	if err != nil {
		return err
	}
	cfg.Worktree.CloneDirs = cleanedDirs
	return nil
}

func validateCloneDirs(dirs []string) ([]string, error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	cleaned := make([]string, 0, len(dirs))
	seen := make(map[string]struct{}, len(dirs))
	for _, raw := range dirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs must not contain empty entries")
		}
		if strings.Contains(trimmed, "\\") {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs must not contain backslash path separators: %q", raw)
		}
		if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || hasWindowsDrivePrefix(trimmed) {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs entries must be relative paths: %q", raw)
		}
		c := filepath.ToSlash(filepath.Clean(trimmed))
		if hasWindowsDrivePrefix(c) || hasWindowsDrivePrefix(strings.TrimPrefix(c, "./")) {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs entries must be relative paths: %q", raw)
		}
		if strings.Contains(trimmed, ":") || strings.Contains(c, ":") {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs must not contain drive letters or colons: %q", raw)
		}
		if c == "." || c == ".." || strings.HasPrefix(c, "../") {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs contains invalid path %q (. and .. traversal are forbidden)", raw)
		}
		if _, dup := seen[c]; dup {
			return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs contains duplicate path: %q", c)
		}
		seen[c] = struct{}{}
		cleaned = append(cleaned, c)
	}

	sorted := append([]string(nil), cleaned...)
	sort.Strings(sorted)
	for i := 0; i < len(sorted); i++ {
		for j := i + 1; j < len(sorted); j++ {
			if strings.HasPrefix(sorted[j], sorted[i]+"/") {
				return nil, fmt.Errorf("[andon-config] andon.yaml.worktree.cloneDirs contains nested parent/child paths %q and %q", sorted[i], sorted[j])
			}
		}
	}
	return cleaned, nil
}

func hasWindowsDrivePrefix(s string) bool {
	return len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':'
}

func trimNonEmpty(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func extractMapKeys(node *yaml.Node, source string) ([]string, error) {
	if node == nil || node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return nil, fmt.Errorf("[andon-config] %s must be a non-empty mapping", source)
	}
	keys := make([]string, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := strings.TrimSpace(node.Content[i].Value)
		if k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("[andon-config] %s defines no required keys", source)
	}
	return keys, nil
}
