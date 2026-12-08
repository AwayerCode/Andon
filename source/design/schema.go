package design

import (
	"fmt"
	"strings"
)

// DefaultFileName is the default repository-root architecture specification file.
const DefaultFileName = "design.yaml"

// Machine-readable violation rule identifiers.
const (
	RuleSchema     = "schema"
	RuleReferences = "references"
	RuleDAG        = "dag"
	RuleLayerOrder = "layer-order"
	RuleExistence  = "existence"
	RuleCoverage   = "coverage"
)

// DefaultIgnoredNames lists directory and file names always skipped during
// managed-root coverage scans (in addition to all dot-prefixed hidden entries).
var DefaultIgnoredNames = []string{
	"node_modules",
	"vendor",
	"__pycache__",
	"dist",
	"build",
	"target",
}

// Architecture is the language-agnostic structural specification decoded from design.yaml.
type Architecture struct {
	Roots   []string `yaml:"roots" json:"roots"`
	Ignore  []string `yaml:"ignore,omitempty" json:"ignore,omitempty"`
	Layers  []Layer  `yaml:"layers" json:"layers"`
	Modules []Module `yaml:"modules" json:"modules"`
}

// Layer defines one ordered architectural layer (index 0 = highest entry layer).
type Layer struct {
	ID      string `yaml:"id" json:"id"`
	Name    string `yaml:"name" json:"name"`
	Summary string `yaml:"summary,omitempty" json:"summary,omitempty"`
}

// Module defines one declared module directory or top-level source file.
type Module struct {
	ID        string   `yaml:"id" json:"id"`
	Path      string   `yaml:"path" json:"path"`
	Layer     string   `yaml:"layer" json:"layer"`
	Summary   string   `yaml:"summary,omitempty" json:"summary,omitempty"`
	DependsOn []string `yaml:"depends_on,omitempty" json:"depends_on,omitempty"`
	KeyFiles  []string `yaml:"key_files,omitempty" json:"key_files,omitempty"`
}

// Violation describes one deterministic structural or schema violation.
type Violation struct {
	Rule     string `json:"rule"`
	ModuleID string `json:"module_id,omitempty"`
	Path     string `json:"path,omitempty"`
	Message  string `json:"message"`
}

// CheckReport is the pure-data result of running CheckStructure.
// It contains zero ANSI escape codes or terminal-specific formatting.
type CheckReport struct {
	OK           bool          `json:"ok"`
	RepoRoot     string        `json:"repo_root"`
	File         string        `json:"file"`
	LoadError    string        `json:"load_error,omitempty"`
	Architecture *Architecture `json:"architecture,omitempty"`
	Violations   []Violation   `json:"violations"`
}

// FormatText formats CheckReport as plain, human-readable text without ANSI escapes.
func (r CheckReport) FormatText() string {
	var b strings.Builder
	if r.LoadError != "" {
		fmt.Fprintf(&b, "ERROR: failed to load %s: %s\n", r.File, r.LoadError)
		return b.String()
	}
	if r.OK {
		layers := 0
		modules := 0
		if r.Architecture != nil {
			layers = len(r.Architecture.Layers)
			modules = len(r.Architecture.Modules)
		}
		fmt.Fprintf(&b, "OK: %s matches repository structure (%d layers, %d modules)\n", r.File, layers, modules)
		return b.String()
	}

	fmt.Fprintf(&b, "FAIL: %d violation(s) found in %s:\n", len(r.Violations), r.File)
	for _, v := range r.Violations {
		var loc []string
		if v.ModuleID != "" {
			loc = append(loc, "module="+v.ModuleID)
		}
		if v.Path != "" {
			loc = append(loc, "path="+v.Path)
		}
		if len(loc) > 0 {
			fmt.Fprintf(&b, "  - [%s] (%s) %s\n", v.Rule, strings.Join(loc, ", "), v.Message)
		} else {
			fmt.Fprintf(&b, "  - [%s] %s\n", v.Rule, v.Message)
		}
	}
	return b.String()
}
