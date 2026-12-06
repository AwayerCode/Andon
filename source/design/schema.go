// Package design validates declarative architecture specifications and checks Go source dependencies.
package design

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// MaxDesignFileBytes caps the maximum size of architecture.yaml (1 MiB).
	MaxDesignFileBytes = 1024 * 1024

	// DefaultArchitectureFile is the default repository-relative architecture spec path.
	DefaultArchitectureFile = "design/architecture.yaml"

	// ExitPass indicates all design and implementation checks succeeded.
	ExitPass = 0
	// ExitViolation indicates design schema, rule, structure, or dependency violations.
	ExitViolation = 1
	// ExitUncheckable indicates missing/unreadable inputs, symlink escapes, or unsupported workspace/AST state.
	ExitUncheckable = 2
)

var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Layer defines a logical architectural tier and its allowed downstream layers.
type Layer struct {
	ID                  string   `yaml:"id" json:"id"`
	Responsibility      string   `yaml:"responsibility" json:"responsibility"`
	AllowedDependencies []string `yaml:"allowed_dependencies" json:"allowed_dependencies"`
}

// ModuleInterface documents an optional named interface exposed by a module.
type ModuleInterface struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
}

// Module defines an ownership boundary under source_root mapped to a layer.
type Module struct {
	ID                  string            `yaml:"id" json:"id"`
	Layer               string            `yaml:"layer" json:"layer"`
	Path                string            `yaml:"path" json:"path"`
	Responsibility      string            `yaml:"responsibility" json:"responsibility"`
	RequiredFiles       []string          `yaml:"required_files" json:"required_files"`
	AllowedDependencies []string          `yaml:"allowed_dependencies" json:"allowed_dependencies"`
	Interfaces          []ModuleInterface `yaml:"interfaces,omitempty" json:"interfaces,omitempty"`
}

// Architecture is the parsed representation of design/architecture.yaml.
type Architecture struct {
	SchemaVersion int      `yaml:"schema_version" json:"schema_version"`
	SourceRoot    string   `yaml:"source_root" json:"source_root"`
	Layers        []Layer  `yaml:"layers" json:"layers"`
	Modules       []Module `yaml:"modules" json:"modules"`
}

// DeclaredEdge represents a layer- or module-level dependency allowed by the spec.
type DeclaredEdge struct {
	Kind string `json:"kind"`
	From string `json:"from"`
	To   string `json:"to"`
}

// ObservedEdge represents a cross-module import discovered in source code.
type ObservedEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// Violation represents a single design or implementation check diagnostic.
type Violation struct {
	Rule     string `json:"rule"`
	Location string `json:"location,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

// CheckReport is the structured result emitted by ValidateDesign and CheckImplementation.
type CheckReport struct {
	SchemaVersion int            `json:"schemaVersion,omitempty"`
	DesignFile    string         `json:"designFile"`
	DesignSHA256  string         `json:"designSha256"`
	Mode          string         `json:"mode"`
	Status        string         `json:"status"`
	ExitCode      int            `json:"exitCode"`
	DeclaredEdges []DeclaredEdge `json:"declaredEdges"`
	ObservedEdges []ObservedEdge `json:"observedEdges"`
	Violations    []Violation    `json:"violations"`
	Coverage      []string       `json:"coverage"`
	Unverified    []string       `json:"unverified"`
}

func newCheckReport(mode, designFile string, data []byte) CheckReport {
	digest := ""
	if len(data) > 0 {
		h := sha256.Sum256(data)
		digest = hex.EncodeToString(h[:])
	}
	return CheckReport{
		DesignFile:    designFile,
		DesignSHA256:  digest,
		Mode:          mode,
		Status:        "passed",
		ExitCode:      ExitPass,
		DeclaredEdges: []DeclaredEdge{},
		ObservedEdges: []ObservedEdge{},
		Violations:    []Violation{},
		Coverage:      []string{},
		Unverified:    []string{"Interfaces, runtime calls, and behavioral semantics are not checked."},
	}
}

func (r *CheckReport) addViolation(rule, loc, msg string) {
	r.Violations = append(r.Violations, Violation{
		Rule:     rule,
		Location: loc,
		Message:  msg,
	})
	if r.ExitCode == ExitPass {
		r.Status = "violations"
		r.ExitCode = ExitViolation
	}
}

func (r *CheckReport) addFileViolation(rule, file string, line int, msg string) {
	loc := file
	if line > 0 {
		loc = fmt.Sprintf("%s:%d", file, line)
	}
	r.Violations = append(r.Violations, Violation{
		Rule:     rule,
		Location: loc,
		File:     file,
		Line:     line,
		Message:  msg,
	})
	if r.ExitCode == ExitPass {
		r.Status = "violations"
		r.ExitCode = ExitViolation
	}
}

func (r *CheckReport) markUncheckable(rule, loc, msg string) {
	r.Violations = append(r.Violations, Violation{
		Rule:     rule,
		Location: loc,
		Message:  msg,
	})
	r.Status = "uncheckable"
	r.ExitCode = ExitUncheckable
}

// SafePath reports whether p is a normalized relative path without traversal, drive prefixes, or control characters.
func SafePath(p string) bool {
	return p != "" &&
		p != "." &&
		p != ".." &&
		path.Clean(p) == p &&
		!strings.HasPrefix(p, "/") &&
		!strings.HasPrefix(p, "../") &&
		!strings.ContainsAny(p, "\\:\x00")
}

// IsValidSlug reports whether s matches the lowercase identifier slug format ^[a-z][a-z0-9-]*$.
func IsValidSlug(s string) bool {
	return slugPattern.MatchString(s)
}

var (
	allowedRootKeys = map[string]struct{}{
		"schema_version": {},
		"source_root":    {},
		"layers":         {},
		"modules":        {},
	}
	allowedLayerKeys = map[string]struct{}{
		"id":                   {},
		"responsibility":       {},
		"allowed_dependencies": {},
	}
	allowedModuleKeys = map[string]struct{}{
		"id":                   {},
		"layer":                {},
		"path":                 {},
		"responsibility":       {},
		"required_files":       {},
		"allowed_dependencies": {},
		"interfaces":           {},
	}
	allowedInterfaceKeys = map[string]struct{}{
		"name":        {},
		"description": {},
	}
)

// parseDesignBytes strictly parses a single YAML document into Architecture.
// It rejects oversized files, multi-document streams, aliases, merge keys, custom tags,
// duplicate keys, unknown fields, missing required fields, type mismatches, and invalid slugs/paths.
func parseDesignBytes(data []byte, report *CheckReport) *Architecture {
	if len(data) > MaxDesignFileBytes {
		report.addViolation("yaml.size", report.DesignFile, fmt.Sprintf("design file exceeds %d bytes (1 MiB)", MaxDesignFileBytes))
		return nil
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		report.addViolation("yaml.parse", report.DesignFile, err.Error())
		return nil
	}
	if err := dec.Decode(&extra); err != io.EOF {
		report.addViolation("yaml.documents", report.DesignFile, "exactly one YAML document is required")
		return nil
	}

	if err := validateYAMLStructure(&doc); err != nil {
		report.addViolation("yaml.parse", report.DesignFile, err.Error())
		return nil
	}

	rootMap := unwrapDoc(&doc)
	if rootMap == nil || rootMap.Kind != yaml.MappingNode {
		report.addViolation("schema.type", report.DesignFile, "root YAML value must be a mapping")
		return nil
	}

	if !validateSchemaNodes(rootMap, report) {
		return nil
	}

	var arch Architecture
	rawDec := yaml.NewDecoder(bytes.NewReader(data))
	rawDec.KnownFields(true)
	if err := rawDec.Decode(&arch); err != nil {
		report.addViolation("schema.decode", report.DesignFile, err.Error())
		return nil
	}

	report.SchemaVersion = arch.SchemaVersion

	if arch.SchemaVersion != 1 {
		report.addViolation("schema.version", "schema_version", fmt.Sprintf("unsupported schema_version %d (expected 1)", arch.SchemaVersion))
	}
	if !SafePath(arch.SourceRoot) {
		report.addViolation("path.source", arch.SourceRoot, "source_root must be a clean relative directory path")
	}
	if len(arch.Layers) == 0 {
		report.addViolation("schema.layers", "layers", "layers must contain at least one layer")
	}
	if len(arch.Modules) == 0 {
		report.addViolation("design.incomplete", "modules", "modules must contain at least one module")
	}

	validateFieldValues(&arch, report)
	validateRules(&arch, report)
	report.Coverage = append(report.Coverage, "Strict YAML schema, slugs, normalized paths, unique ownership, layer boundaries, declared dependency cycles")
	return &arch
}

func unwrapDoc(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		return n.Content[0]
	}
	return n
}

// validateYAMLStructure rejects aliases, merge keys, custom tags, non-string mapping keys, and duplicate keys.
func validateYAMLStructure(n *yaml.Node) error {
	if n == nil {
		return fmt.Errorf("empty YAML node")
	}
	if n.Anchor != "" {
		return fmt.Errorf("line %d: YAML anchors are not supported", n.Line)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) != 1 {
			return fmt.Errorf("expected single document node")
		}
		return validateYAMLStructure(n.Content[0])
	case yaml.AliasNode:
		return fmt.Errorf("line %d: YAML aliases are not supported", n.Line)
	case yaml.MappingNode:
		if n.Tag != "!!map" {
			return fmt.Errorf("line %d: unsupported mapping tag %q", n.Line, n.Tag)
		}
		seen := make(map[string]struct{}, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			v := n.Content[i+1]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return fmt.Errorf("line %d: mapping keys must be strings", k.Line)
			}
			if k.Value == "<<" {
				return fmt.Errorf("line %d: YAML merge keys are not supported", k.Line)
			}
			if _, dup := seen[k.Value]; dup {
				return fmt.Errorf("line %d: duplicate key %q", k.Line, k.Value)
			}
			seen[k.Value] = struct{}{}
			if err := validateYAMLStructure(v); err != nil {
				return err
			}
		}
		return nil
	case yaml.SequenceNode:
		if n.Tag != "!!seq" {
			return fmt.Errorf("line %d: unsupported sequence tag %q", n.Line, n.Tag)
		}
		for _, child := range n.Content {
			if err := validateYAMLStructure(child); err != nil {
				return err
			}
		}
		return nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str", "!!int", "!!float", "!!bool", "!!null":
			return nil
		default:
			return fmt.Errorf("line %d: unsupported YAML tag %q", n.Line, n.Tag)
		}
	default:
		return fmt.Errorf("line %d: unsupported YAML node kind", n.Line)
	}
}

func mapLookup(m *yaml.Node) map[string]*yaml.Node {
	out := make(map[string]*yaml.Node, len(m.Content)/2)
	for i := 0; i < len(m.Content); i += 2 {
		out[m.Content[i].Value] = m.Content[i+1]
	}
	return out
}

func checkMappingKeys(m *yaml.Node, ctx string, allowed map[string]struct{}, required []string, report *CheckReport) (map[string]*yaml.Node, bool) {
	if m.Kind != yaml.MappingNode {
		report.addViolation("schema.type", ctx, fmt.Sprintf("%s must be a mapping", ctx))
		return nil, false
	}
	ok := true
	fields := mapLookup(m)
	for i := 0; i < len(m.Content); i += 2 {
		k := m.Content[i].Value
		if _, known := allowed[k]; !known {
			report.addViolation("schema.unknown-field", fmt.Sprintf("%s.%s", ctx, k), fmt.Sprintf("line %d: unknown field %q", m.Content[i].Line, k))
			ok = false
		}
	}
	for _, req := range required {
		if _, present := fields[req]; !present {
			report.addViolation("schema.required", fmt.Sprintf("%s.%s", ctx, req), fmt.Sprintf("missing required field %q", req))
			ok = false
		}
	}
	return fields, ok
}

func requireTag(n *yaml.Node, loc, expectedTag, typeName string, report *CheckReport) bool {
	if n == nil {
		return false
	}
	if n.Tag != expectedTag {
		report.addViolation("schema.type", loc, fmt.Sprintf("line %d: %s must be %s", n.Line, loc, typeName))
		return false
	}
	return true
}

func requireStringSeq(n *yaml.Node, loc string, report *CheckReport) bool {
	if !requireTag(n, loc, "!!seq", "a sequence of strings", report) {
		return false
	}
	ok := true
	for i, item := range n.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			report.addViolation("schema.type", fmt.Sprintf("%s[%d]", loc, i), fmt.Sprintf("line %d: element must be a string", item.Line))
			ok = false
		}
	}
	return ok
}

func validateSchemaNodes(rootMap *yaml.Node, report *CheckReport) bool {
	fields, ok := checkMappingKeys(rootMap, "architecture", allowedRootKeys, []string{"schema_version", "source_root", "layers", "modules"}, report)
	if !ok {
		return false
	}

	valid := true
	if !requireTag(fields["schema_version"], "schema_version", "!!int", "integer 1", report) {
		valid = false
	}
	if !requireTag(fields["source_root"], "source_root", "!!str", "a string", report) {
		valid = false
	}

	if layersNode := fields["layers"]; requireTag(layersNode, "layers", "!!seq", "a sequence", report) {
		for i, ln := range layersNode.Content {
			ctx := fmt.Sprintf("layers[%d]", i)
			lf, lok := checkMappingKeys(ln, ctx, allowedLayerKeys, []string{"id", "responsibility", "allowed_dependencies"}, report)
			if !lok {
				valid = false
				continue
			}
			if !requireTag(lf["id"], ctx+".id", "!!str", "a string", report) {
				valid = false
			}
			if !requireTag(lf["responsibility"], ctx+".responsibility", "!!str", "a string", report) {
				valid = false
			}
			if !requireStringSeq(lf["allowed_dependencies"], ctx+".allowed_dependencies", report) {
				valid = false
			}
		}
	} else {
		valid = false
	}

	if modsNode := fields["modules"]; requireTag(modsNode, "modules", "!!seq", "a sequence", report) {
		for i, mn := range modsNode.Content {
			ctx := fmt.Sprintf("modules[%d]", i)
			mf, mok := checkMappingKeys(mn, ctx, allowedModuleKeys, []string{"id", "layer", "path", "responsibility", "required_files", "allowed_dependencies"}, report)
			if !mok {
				valid = false
				continue
			}
			for _, strField := range []string{"id", "layer", "path", "responsibility"} {
				if !requireTag(mf[strField], ctx+"."+strField, "!!str", "a string", report) {
					valid = false
				}
			}
			if !requireStringSeq(mf["required_files"], ctx+".required_files", report) {
				valid = false
			}
			if !requireStringSeq(mf["allowed_dependencies"], ctx+".allowed_dependencies", report) {
				valid = false
			}
			if ifaceNode, hasIface := mf["interfaces"]; hasIface {
				if !requireTag(ifaceNode, ctx+".interfaces", "!!seq", "a sequence", report) {
					valid = false
				} else {
					for j, in := range ifaceNode.Content {
						ictx := fmt.Sprintf("%s.interfaces[%d]", ctx, j)
						inf, iok := checkMappingKeys(in, ictx, allowedInterfaceKeys, []string{"name", "description"}, report)
						if !iok {
							valid = false
							continue
						}
						if !requireTag(inf["name"], ictx+".name", "!!str", "a string", report) {
							valid = false
						}
						if !requireTag(inf["description"], ictx+".description", "!!str", "a string", report) {
							valid = false
						}
					}
				}
			}
		}
	} else {
		valid = false
	}

	return valid
}

func validateFieldValues(arch *Architecture, report *CheckReport) {
	for i, l := range arch.Layers {
		loc := l.ID
		if loc == "" {
			loc = fmt.Sprintf("layers[%d]", i)
		}
		if !IsValidSlug(l.ID) {
			report.addViolation("schema.slug", loc, fmt.Sprintf("invalid layer id slug %q (expected ^[a-z][a-z0-9-]*$)", l.ID))
		}
		if strings.TrimSpace(l.Responsibility) == "" {
			report.addViolation("schema.responsibility", loc, "layer responsibility must be non-empty")
		}
		seenDeps := make(map[string]struct{}, len(l.AllowedDependencies))
		for _, dep := range l.AllowedDependencies {
			if !IsValidSlug(dep) {
				report.addViolation("schema.slug", loc, fmt.Sprintf("invalid allowed_dependencies slug %q", dep))
			}
			if _, dup := seenDeps[dep]; dup {
				report.addViolation("schema.duplicate-item", loc, fmt.Sprintf("duplicate entry %q in layer allowed_dependencies", dep))
			}
			seenDeps[dep] = struct{}{}
		}
	}

	for i, m := range arch.Modules {
		loc := m.ID
		if loc == "" {
			loc = fmt.Sprintf("modules[%d]", i)
		}
		if !IsValidSlug(m.ID) {
			report.addViolation("schema.slug", loc, fmt.Sprintf("invalid module id slug %q (expected ^[a-z][a-z0-9-]*$)", m.ID))
		}
		if !IsValidSlug(m.Layer) {
			report.addViolation("schema.slug", loc, fmt.Sprintf("invalid module layer slug %q (expected ^[a-z][a-z0-9-]*$)", m.Layer))
		}
		if m.Path != "." && !SafePath(m.Path) {
			report.addViolation("path.module", loc, fmt.Sprintf("invalid module path %q (must be \".\" or a clean relative path)", m.Path))
		}
		if strings.TrimSpace(m.Responsibility) == "" {
			report.addViolation("schema.responsibility", loc, "module responsibility must be non-empty")
		}
		seenDeps := make(map[string]struct{}, len(m.AllowedDependencies))
		for _, dep := range m.AllowedDependencies {
			if !IsValidSlug(dep) {
				report.addViolation("schema.slug", loc, fmt.Sprintf("invalid allowed_dependencies slug %q", dep))
			}
			if _, dup := seenDeps[dep]; dup {
				report.addViolation("schema.duplicate-item", loc, fmt.Sprintf("duplicate entry %q in module allowed_dependencies", dep))
			}
			seenDeps[dep] = struct{}{}
		}
		seenIfaces := make(map[string]struct{}, len(m.Interfaces))
		for _, iface := range m.Interfaces {
			if strings.TrimSpace(iface.Name) == "" {
				report.addViolation("schema.interface", loc, "interface name must be non-empty")
			}
			if strings.TrimSpace(iface.Description) == "" {
				report.addViolation("schema.interface", loc, "interface description must be non-empty")
			}
			if _, dup := seenIfaces[iface.Name]; dup {
				report.addViolation("schema.duplicate-item", loc, fmt.Sprintf("duplicate interface %q", iface.Name))
			}
			seenIfaces[iface.Name] = struct{}{}
		}
	}
}
