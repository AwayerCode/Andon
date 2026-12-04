package shared

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type BoardConfig struct {
	Owner         string            `yaml:"owner"`
	ProjectNumber int               `yaml:"projectNumber"`
	StatusField   string            `yaml:"statusField"`
	Statuses      map[string]string `yaml:"statuses"`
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
	RepoRoot   string         `yaml:"-"`
	MinVersion string         `yaml:"minVersion,omitempty"`
	Board      *BoardConfig   `yaml:"board,omitempty"`
	Issue      IssueConfig    `yaml:"issue"`
	PR         PRConfig       `yaml:"pr"`
	Worktree   WorktreeConfig `yaml:"worktree"`
}

// HasBoard reports whether GitHub Project board synchronization is configured.
func (c *Config) HasBoard() bool {
	return c != nil && c.Board != nil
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
func LoadConfig() (*Config, error) {
	root, err := RepoRoot()
	if err != nil {
		return nil, err
	}
	return LoadConfigFromFile(root, filepath.Join(root, "andon.yaml"))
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
	if cfg.Board != nil && isEmptyBoardMapping(raw) {
		cfg.Board = nil
	}
	cfg.RepoRoot = repoRoot
	if err := validateConfig(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// isEmptyBoardMapping reports whether raw YAML sets top-level `board` to an explicit empty mapping `{}`.
func isEmptyBoardMapping(raw []byte) bool {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return false
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return false
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "board" {
			val := root.Content[i+1]
			for val.Kind == yaml.AliasNode && val.Alias != nil {
				val = val.Alias
			}
			return val.Kind == yaml.MappingNode && len(val.Content) == 0
		}
	}
	return false
}

func validateConfig(cfg *Config) error {
	cfg.MinVersion = strings.TrimSpace(cfg.MinVersion)
	if cfg.MinVersion != "" {
		if err := CheckMinVersion(Version, cfg.MinVersion); err != nil {
			return fmt.Errorf("[andon-config] %w", err)
		}
	}

	if cfg.Board != nil {
		cfg.Board.Owner = strings.TrimSpace(cfg.Board.Owner)
		cfg.Board.StatusField = strings.TrimSpace(cfg.Board.StatusField)
		if cfg.Board.Owner == "" {
			return fmt.Errorf("[andon-config] andon.yaml is missing board.owner")
		}
		if cfg.Board.ProjectNumber <= 0 {
			return fmt.Errorf("[andon-config] andon.yaml board.projectNumber must be a positive integer")
		}
		if cfg.Board.StatusField == "" {
			return fmt.Errorf("[andon-config] andon.yaml is missing board.statusField")
		}
		for k, v := range cfg.Board.Statuses {
			cfg.Board.Statuses[k] = strings.TrimSpace(v)
		}
		for _, k := range []string{"todo", "in-progress", "done"} {
			if cfg.Board.Statuses[k] == "" {
				return fmt.Errorf("[andon-config] andon.yaml is missing board.statuses.%s", k)
			}
		}
	}

	cfg.Issue.ExemptLabels = trimNonEmpty(cfg.Issue.ExemptLabels)
	issueKeys, err := extractMapKeys(&cfg.Issue.Contract, "andon.yaml.issue.contract")
	if err != nil {
		return err
	}
	cfg.Issue.RequiredKeys = issueKeys

	cfg.PR.TargetBranch = strings.TrimSpace(cfg.PR.TargetBranch)
	if cfg.PR.TargetBranch == "" {
		return fmt.Errorf("[andon-config] andon.yaml is missing pr.targetBranch")
	}
	cfg.PR.ExemptLabels = trimNonEmpty(cfg.PR.ExemptLabels)
	prKeys, err := extractMapKeys(&cfg.PR.Contract, "andon.yaml.pr.contract")
	if err != nil {
		return err
	}
	cfg.PR.RequiredKeys = prKeys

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
