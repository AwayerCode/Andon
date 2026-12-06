package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/design"
)

func writeDesignFile(t testing.TB, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func hasViolation(r design.CheckReport, rule string) bool {
	for _, v := range r.Violations {
		if v.Rule == rule {
			return true
		}
	}
	return false
}

func makeSampleProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()

	archYAML := `schema_version: 1
source_root: source
layers:
  - id: atomic
    responsibility: "Stateless primitives"
    allowed_dependencies: []
  - id: engine
    responsibility: "Core orchestration"
    allowed_dependencies: [atomic]
  - id: ui
    responsibility: "User interface"
    allowed_dependencies: [atomic, engine]
modules:
  - id: shared
    layer: atomic
    path: shared
    responsibility: "Shared helpers"
    required_files: [config.go]
    allowed_dependencies: []
  - id: storage
    layer: atomic
    path: storage
    responsibility: "Persistence"
    required_files: [store.go]
    allowed_dependencies: [shared]
  - id: pipeline
    layer: engine
    path: pipeline
    responsibility: "Workflow engine"
    required_files: [runner.go]
    allowed_dependencies: [shared, storage]
  - id: ui-tui
    layer: ui
    path: ui/tui
    responsibility: "Terminal UI"
    required_files: [view.go]
    allowed_dependencies: [pipeline]
  - id: main
    layer: ui
    path: "."
    responsibility: "Binary entry point"
    required_files: [main.go]
    allowed_dependencies: [ui-tui]
`
	archPath := writeDesignFile(t, root, "design/architecture.yaml", archYAML)
	writeDesignFile(t, root, "go.mod", "module example.com/sample\n\ngo 1.25.0\n")
	writeDesignFile(t, root, "embed.go", "package sample\n\nimport _ \"embed\"\n")
	writeDesignFile(t, root, "source/shared/config.go", "package shared\n\nimport _ \"example.com/sample\"\n")
	writeDesignFile(t, root, "source/storage/store.go", "package storage\n\nimport _ \"example.com/sample/source/shared\"\n")
	writeDesignFile(t, root, "source/pipeline/runner.go", "package pipeline\n\nimport (\n\t_ \"example.com/sample/source/shared\"\n\t_ \"example.com/sample/source/storage\"\n)\n")
	writeDesignFile(t, root, "source/ui/tui/view.go", "package tui\n\nimport _ \"example.com/sample/source/pipeline\"\n")
	writeDesignFile(t, root, "source/main.go", "package main\n\nimport _ \"example.com/sample/source/ui/tui\"\n\nfunc main() {}\n")

	return root, archPath
}

func TestDesignCheck_ValidProjectAndCLIFlags(t *testing.T) {
	root, archPath := makeSampleProject(t)

	report := design.CheckImplementation(root, archPath)
	if report.ExitCode != design.ExitPass || report.Status != "passed" || len(report.Violations) != 0 {
		t.Fatalf("expected valid project to pass, got: %+v", report)
	}
	if len(report.DesignSHA256) != 64 {
		t.Fatalf("expected 64-char sha256 digest, got %q", report.DesignSHA256)
	}
	if len(report.DeclaredEdges) != 8 {
		t.Fatalf("expected 8 declared edges (3 layer + 5 module), got %d: %+v", len(report.DeclaredEdges), report.DeclaredEdges)
	}
	if len(report.ObservedEdges) != 5 {
		t.Fatalf("expected 5 observed edges, got %d: %+v", len(report.ObservedEdges), report.ObservedEdges)
	}

	// Verify CLI --json and --design-only with Chdir into temp project.
	t.Chdir(root)
	t.Setenv("NO_COLOR", "1")

	var outBuf, errBuf bytes.Buffer
	cmd := cli.NewRootCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"design", "check", "--json"})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("andon design check --json failed: %v\nstdout=%s\nstderr=%s", err, outBuf.String(), errBuf.String())
	}

	var parsed design.CheckReport
	if err := json.Unmarshal(outBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, outBuf.String())
	}
	if parsed.ExitCode != 0 || parsed.DesignSHA256 != report.DesignSHA256 || len(parsed.ObservedEdges) != 5 {
		t.Fatalf("unexpected parsed JSON report: %+v", parsed)
	}

	// Verify --design-only works even if source_root directory does not exist.
	designOnlyRoot := t.TempDir()
	rawArch, err := os.ReadFile(archPath)
	if err != nil {
		t.Fatal(err)
	}
	writeDesignFile(t, designOnlyRoot, "design/architecture.yaml", string(rawArch))
	t.Chdir(designOnlyRoot)

	outBuf.Reset()
	errBuf.Reset()
	cmd = cli.NewRootCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"design", "check", "--design-only"})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("andon design check --design-only failed: %v\n%s", err, outBuf.String())
	}
	if strings.Contains(outBuf.String(), "\033[") {
		t.Fatalf("non-TTY / NO_COLOR output must not contain ANSI escapes: %q", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "[PASS]") {
		t.Fatalf("expected [PASS] in human output, got: %q", outBuf.String())
	}
}

func TestDesignCheck_SourceViolationsWithExactFileAndLine(t *testing.T) {
	t.Run("undeclared_same_layer_import_exact_line", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		// shared (atomic) imports storage (atomic), which is not in shared.allowed_dependencies.
		writeDesignFile(t, root, "source/shared/extra.go", "package shared\n\n// comment line 3\nimport _ \"example.com/sample/source/storage\"\n")

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "dependency.forbidden") {
			t.Fatalf("expected dependency.forbidden violation, got: %+v", r)
		}
		found := false
		for _, v := range r.Violations {
			if v.Rule == "dependency.forbidden" && v.File == "source/shared/extra.go" && v.Line == 4 {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected violation at source/shared/extra.go:4, got: %+v", r.Violations)
		}
	})

	t.Run("layer_boundary_violation_in_source", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		// storage (layer atomic) imports pipeline (layer engine) -> violates both module & layer rules.
		writeDesignFile(t, root, "source/storage/bad_layer.go", "package storage\nimport _ \"example.com/sample/source/pipeline\"\n")

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "dependency.layer") || !hasViolation(r, "dependency.forbidden") {
			t.Fatalf("expected dependency.layer and dependency.forbidden, got: %+v", r)
		}
		found := false
		for _, v := range r.Violations {
			if v.Rule == "dependency.layer" && v.File == "source/storage/bad_layer.go" && v.Line == 2 {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected layer violation at source/storage/bad_layer.go:2, got: %+v", r.Violations)
		}
	})

	t.Run("test_and_build_tagged_files_checked", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "source/shared/leak_test.go", "package shared\nimport _ \"example.com/sample/source/ui/tui\"\n")
		writeDesignFile(t, root, "source/storage/gen.go", "//go:build custom\n\npackage storage\nimport _ \"example.com/sample/source/ui/tui\"\n")

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation {
			t.Fatalf("expected exit 1, got %+v", r)
		}
		var filesSeen []string
		for _, v := range r.Violations {
			if v.Rule == "dependency.forbidden" {
				filesSeen = append(filesSeen, v.Location)
			}
		}
		joined := strings.Join(filesSeen, ",")
		if !strings.Contains(joined, "source/shared/leak_test.go:2") || !strings.Contains(joined, "source/storage/gen.go:4") {
			t.Fatalf("expected both test and build-tagged violations, got: %v", filesSeen)
		}
	})

	t.Run("missing_required_file", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		if err := os.Remove(filepath.Join(root, "source/storage/store.go")); err != nil {
			t.Fatal(err)
		}

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "structure.missing") {
			t.Fatalf("expected structure.missing, got: %+v", r)
		}
	})

	t.Run("stray_files_and_unowned_dirs", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "source/rogue/stray.go", "package rogue\n")
		writeDesignFile(t, root, "source/ui/stray.go", "package ui\n")

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "structure.unowned") {
			t.Fatalf("expected structure.unowned, got: %+v", r)
		}
		locs := ""
		for _, v := range r.Violations {
			locs += v.Location + " "
		}
		if !strings.Contains(locs, "source/rogue/stray.go") || !strings.Contains(locs, "source/ui/stray.go") {
			t.Fatalf("expected stray files reported in violations, got: %+v", r.Violations)
		}
	})

	t.Run("stray_root_file_without_root_module", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		raw, err := os.ReadFile(archPath)
		if err != nil {
			t.Fatal(err)
		}
		// Remove the "." root module from architecture.yaml and source/main.go becomes stray.
		trimmed := strings.Split(string(raw), "  - id: main")[0]
		writeDesignFile(t, root, "design/architecture.yaml", trimmed)

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "structure.unowned") {
			t.Fatalf("expected structure.unowned for source/main.go without root module, got: %+v", r)
		}
	})

	t.Run("unowned_local_import_outside_source_root", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "other/helper.go", "package other\n")
		writeDesignFile(t, root, "source/shared/use_other.go", "package shared\nimport _ \"example.com/sample/other\"\n")

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "dependency.unowned") {
			t.Fatalf("expected dependency.unowned, got: %+v", r)
		}
	})

	t.Run("observed_import_cycle_in_go_source", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		// shared imports storage (which already imports shared) -> observed cycle in Go source.
		writeDesignFile(t, root, "source/shared/cycle.go", "package shared\nimport _ \"example.com/sample/source/storage\"\n")

		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation || !hasViolation(r, "dependency.cycle") {
			t.Fatalf("expected dependency.cycle, got: %+v", r)
		}
	})

	t.Run("go_mod_comments_and_parenthesized_module", func(t *testing.T) {
		for _, modDecl := range []string{
			"module example.com/sample//comment\ngo 1.25.0\n",
			"module \"example.com/sample\" // comment\ngo 1.25.0\n",
			"module (\n\texample.com/sample\n)\ngo 1.25.0\n",
		} {
			root, archPath := makeSampleProject(t)
			writeDesignFile(t, root, "go.mod", modDecl)
			writeDesignFile(t, root, "source/shared/bad.go", "package shared\nimport _ \"example.com/sample/source/storage\"\n")
			r := design.CheckImplementation(root, archPath)
			if r.ExitCode != design.ExitViolation || !hasViolation(r, "dependency.forbidden") {
				t.Fatalf("go.mod syntax %q hid forbidden import: %+v", modDecl, r)
			}
		}
	})
}

func TestDesignCheck_SchemaAndRuleRejections(t *testing.T) {
	base := `schema_version: 1
source_root: source
layers:
  - id: atomic
    responsibility: "Base"
    allowed_dependencies: []
  - id: app
    responsibility: "App"
    allowed_dependencies: [atomic]
modules:
  - id: shared
    layer: atomic
    path: shared
    responsibility: "Shared"
    required_files: [config.go]
    allowed_dependencies: []
  - id: cli
    layer: app
    path: cli
    responsibility: "CLI"
    required_files: [root.go]
    allowed_dependencies: [shared]
`

	cases := []struct {
		name string
		yaml string
		rule string
	}{
		{
			name: "unknown_root_field",
			yaml: base + "extra_field: true\n",
			rule: "schema.unknown-field",
		},
		{
			name: "unknown_module_field",
			yaml: strings.Replace(base, "path: shared", "path: shared\n    directory: shared", 1),
			rule: "schema.unknown-field",
		},
		{
			name: "duplicate_yaml_key",
			yaml: strings.Replace(base, "source_root: source", "source_root: source\nsource_root: other", 1),
			rule: "yaml.parse",
		},
		{
			name: "yaml_alias_rejected",
			yaml: strings.Replace(strings.Replace(base, "responsibility: \"Base\"", "responsibility: &r \"Base\"", 1), "responsibility: \"App\"", "responsibility: *r", 1),
			rule: "yaml.parse",
		},
		{
			name: "yaml_merge_key_rejected",
			yaml: strings.Replace(base, "responsibility: \"Base\"", "responsibility: \"Base\"\n    <<: {}", 1),
			rule: "yaml.parse",
		},
		{
			name: "multi_document_rejected",
			yaml: base + "---\nschema_version: 1\n",
			rule: "yaml.documents",
		},
		{
			name: "wrong_schema_version",
			yaml: strings.Replace(base, "schema_version: 1", "schema_version: 2", 1),
			rule: "schema.version",
		},
		{
			name: "type_mismatch_null_list",
			yaml: strings.Replace(base, "allowed_dependencies: [shared]", "allowed_dependencies: null", 1),
			rule: "schema.type",
		},
		{
			name: "invalid_slug_uppercase",
			yaml: strings.Replace(base, "id: shared", "id: SharedMod", 1),
			rule: "schema.slug",
		},
		{
			name: "invalid_slug_slash",
			yaml: strings.Replace(base, "id: cli", "id: ui/tui", 1),
			rule: "schema.slug",
		},
		{
			name: "duplicate_layer_id",
			yaml: strings.Replace(base, "id: app", "id: atomic", 1),
			rule: "id.duplicate",
		},
		{
			name: "duplicate_module_id",
			yaml: strings.Replace(base, "id: cli", "id: shared", 1),
			rule: "id.duplicate",
		},
		{
			name: "path_traversal_source_root",
			yaml: strings.Replace(base, "source_root: source", "source_root: ../escape", 1),
			rule: "path.source",
		},
		{
			name: "path_traversal_module",
			yaml: strings.Replace(base, "path: cli", "path: ../outside", 1),
			rule: "path.module",
		},
		{
			name: "overlapping_module_paths_prefix",
			yaml: strings.Replace(base, "path: cli", "path: shared/sub", 1),
			rule: "path.overlap",
		},
		{
			name: "overlapping_module_paths_case_insensitive",
			yaml: strings.Replace(base, "path: cli", "path: SHARED", 1),
			rule: "path.overlap",
		},
		{
			name: "required_file_conflict",
			yaml: strings.Replace(base, "[config.go]", "[config.go, CONFIG.GO/sub.go]", 1),
			rule: "path.file-conflict",
		},
		{
			name: "unknown_layer_ref",
			yaml: strings.Replace(base, "layer: app", "layer: missing-layer", 1),
			rule: "reference.layer",
		},
		{
			name: "unknown_module_ref",
			yaml: strings.Replace(base, "[shared]", "[missing-mod]", 1),
			rule: "reference.module",
		},
		{
			name: "declared_layer_boundary_violation",
			yaml: strings.Replace(base, "allowed_dependencies: [atomic]", "allowed_dependencies: []", 1),
			rule: "dependency.layer",
		},
		{
			name: "declared_layer_cycle",
			yaml: strings.Replace(base, "id: atomic\n    responsibility: \"Base\"\n    allowed_dependencies: []", "id: atomic\n    responsibility: \"Base\"\n    allowed_dependencies: [app]", 1),
			rule: "dependency.cycle",
		},
		{
			name: "declared_module_cycle",
			yaml: strings.Replace(base, "id: shared\n    layer: atomic\n    path: shared\n    responsibility: \"Shared\"\n    required_files: [config.go]\n    allowed_dependencies: []", "id: shared\n    layer: atomic\n    path: shared\n    responsibility: \"Shared\"\n    required_files: [config.go]\n    allowed_dependencies: [cli]", 1),
			rule: "dependency.cycle",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := writeDesignFile(t, dir, "design/architecture.yaml", tc.yaml)
			r := design.ValidateDesign(p)
			if r.ExitCode != design.ExitViolation {
				t.Fatalf("expected ExitCode=1 (violation), got %d: %+v", r.ExitCode, r)
			}
			if !hasViolation(r, tc.rule) {
				t.Fatalf("expected rule %q in violations, got: %+v", tc.rule, r.Violations)
			}
		})
	}
}

func TestDesignCheck_UncheckableAndSymlinkEscapes(t *testing.T) {
	t.Run("missing_design_file", func(t *testing.T) {
		root := t.TempDir()
		r := design.CheckImplementation(root, filepath.Join(root, "design/missing.yaml"))
		if r.ExitCode != design.ExitUncheckable || r.Status != "uncheckable" {
			t.Fatalf("expected exit 2 uncheckable, got: %+v", r)
		}
	})

	t.Run("symlink_design_file_escape", func(t *testing.T) {
		root, _ := makeSampleProject(t)
		outside := writeDesignFile(t, t.TempDir(), "evil.yaml", "schema_version: 1\n")
		archPath := filepath.Join(root, "design/architecture.yaml")
		if err := os.Remove(archPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, archPath); err != nil {
			t.Skip(err)
		}

		if r := design.ValidateDesign(archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("ValidateDesign must reject symlinked file with exit 2, got: %+v", r)
		}
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("CheckImplementation must reject symlinked file with exit 2, got: %+v", r)
		}
	})

	t.Run("symlink_parent_dir_escape", func(t *testing.T) {
		root, _ := makeSampleProject(t)
		outsideDir := t.TempDir()
		writeDesignFile(t, outsideDir, "architecture.yaml", "schema_version: 1\n")
		if err := os.RemoveAll(filepath.Join(root, "design")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(root, "design")); err != nil {
			t.Skip(err)
		}

		t.Chdir(root)
		if r := design.ValidateDesign("design/architecture.yaml"); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("ValidateDesign must reject symlinked parent dir, got: %+v", r)
		}
		if r := design.CheckImplementation(root, "design/architecture.yaml"); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("CheckImplementation must reject symlinked parent dir, got: %+v", r)
		}
	})

	t.Run("symlink_inside_source_root", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		if err := os.Symlink(t.TempDir(), filepath.Join(root, "source/shared/link")); err != nil {
			t.Skip(err)
		}
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 on symlink inside source_root, got: %+v", r)
		}
	})

	t.Run("missing_go_mod", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		if err := os.Remove(filepath.Join(root, "go.mod")); err != nil {
			t.Fatal(err)
		}
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 on missing go.mod, got: %+v", r)
		}
	})

	t.Run("replace_directive_in_go_mod", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "go.mod", "module example.com/sample\nreplace example.com/other => ./other\n")
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 on go.mod replace directive, got: %+v", r)
		}
	})

	t.Run("go_work_rejected_unless_off", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "go.work", "go 1.25.0\n")

		t.Setenv("GOWORK", "")
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 when go.work present, got: %+v", r)
		}

		t.Setenv("GOWORK", "off")
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitPass {
			t.Fatalf("expected exit 0 when GOWORK=off, got: %+v", r)
		}
	})

	t.Run("nested_go_mod_and_syntax_error", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "source/shared/go.mod", "module nested\n")
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 on nested go.mod, got: %+v", r)
		}
		if err := os.Remove(filepath.Join(root, "source/shared/go.mod")); err != nil {
			t.Fatal(err)
		}

		writeDesignFile(t, root, "source/shared/broken.go", "not valid go code\n")
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 on Go syntax error, got: %+v", r)
		}
	})

	t.Run("root_package_cannot_import_back_into_source_root", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "embed.go", "package sample\n\nimport _ \"example.com/sample/source/pipeline\"\n")
		if r := design.CheckImplementation(root, archPath); r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected exit 2 when root package imports source_root, got: %+v", r)
		}
	})
}

func TestDesignCheck_LiveAndonArchitectureAndProcessExitCodes(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to resolve test file path")
	}
	repoRoot := filepath.Dir(filepath.Dir(thisFile))
	archFile := filepath.Join(repoRoot, "design", "architecture.yaml")

	report := design.CheckImplementation(repoRoot, archFile)
	if report.ExitCode != design.ExitPass || report.Status != "passed" || len(report.Violations) != 0 {
		t.Fatalf("live Andon architecture check failed:\n%s", report.FormatText())
	}
	if len(report.ObservedEdges) == 0 || len(report.DeclaredEdges) == 0 {
		t.Fatalf("expected non-empty declared and observed edges on live Andon repo: %+v", report)
	}

	// Verify architecture.yaml required_files reflect the complete module file inventory under source/.
	liveArch, _, prepErr := design.PrepareRender(repoRoot, archFile, false)
	if prepErr != nil || liveArch == nil {
		t.Fatalf("PrepareRender on live architecture.yaml failed: %v", prepErr)
	}
	reqByModule := make(map[string]map[string]bool, len(liveArch.Modules))
	for _, m := range liveArch.Modules {
		set := make(map[string]bool, len(m.RequiredFiles))
		for _, rf := range m.RequiredFiles {
			set[rf] = true
		}
		reqByModule[m.ID] = set
	}
	sourceDir := filepath.Join(repoRoot, filepath.FromSlash(liveArch.SourceRoot))
	if walkErr := filepath.WalkDir(sourceDir, func(abs string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		relRepo, err := filepath.Rel(repoRoot, abs)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(relRepo)
		owner := liveArch.OwnerFile(relSlash)
		if owner == nil {
			t.Errorf("unowned file under source/: %s", relSlash)
			return nil
		}
		modRel := liveArch.ModuleRelPath(*owner)
		fileRelInMod := strings.TrimPrefix(relSlash, modRel+"/")
		if !reqByModule[owner.ID][fileRelInMod] {
			t.Errorf("module %q missing %q in architecture.yaml required_files (path: %s)", owner.ID, fileRelInMod, relSlash)
		}
		return nil
	}); walkErr != nil {
		t.Fatalf("walking source/ failed: %v", walkErr)
	}

	// Build real binary once in TempDir to verify deterministic OS exit codes 0 / 1 / 2.
	binName := "andon"
	if runtime.GOOS == "windows" {
		binName = "andon.exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, "./source")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to build andon binary: %v\n%s", err, string(out))
	}

	// Exit 0 on live Andon repo
	cmd0 := exec.Command(binPath, "design", "check", "--json")
	cmd0.Dir = repoRoot
	out0, err := cmd0.Output()
	if err != nil {
		t.Fatalf("expected exit 0 on live Andon repo, got %v\n%s", err, string(out0))
	}
	var liveJSON design.CheckReport
	if err := json.Unmarshal(out0, &liveJSON); err != nil {
		t.Fatalf("live --json invalid: %v\n%s", err, string(out0))
	}
	if liveJSON.ExitCode != 0 || len(liveJSON.Violations) != 0 {
		t.Fatalf("unexpected live JSON result: %+v", liveJSON)
	}

	// Exit 1 on violation project
	violRoot, _ := makeSampleProject(t)
	writeDesignFile(t, violRoot, "source/shared/bad.go", "package shared\nimport _ \"example.com/sample/source/pipeline\"\n")
	cmd1 := exec.Command(binPath, "design", "check", "--json")
	cmd1.Dir = violRoot
	var stderr1 bytes.Buffer
	cmd1.Stderr = &stderr1
	out1, err := cmd1.Output()
	var exitErr1 *exec.ExitError
	if !errors.As(err, &exitErr1) || exitErr1.ExitCode() != 1 {
		t.Fatalf("expected exit code 1, got err=%v stderr=%s stdout=%s", err, stderr1.String(), string(out1))
	}

	// Exit 2 on missing architecture file
	emptyDir := t.TempDir()
	cmd2 := exec.Command(binPath, "design", "check")
	cmd2.Dir = emptyDir
	out2, err := cmd2.CombinedOutput()
	var exitErr2 *exec.ExitError
	if !errors.As(err, &exitErr2) || exitErr2.ExitCode() != 2 {
		t.Fatalf("expected exit code 2, got err=%v output=%s", err, string(out2))
	}
}

func TestDesignCheck_DeterminismAcrossParallelWorkers(t *testing.T) {
	root := t.TempDir()

	var yamlB strings.Builder
	yamlB.WriteString(`schema_version: 1
source_root: source
layers:
  - id: atomic
    responsibility: "Base"
    allowed_dependencies: []
  - id: engine
    responsibility: "Engine"
    allowed_dependencies: [atomic]
modules:
  - id: alpha
    layer: atomic
    path: alpha
    responsibility: "Alpha"
    required_files: [f0.go]
    allowed_dependencies: []
  - id: beta
    layer: atomic
    path: beta
    responsibility: "Beta"
    required_files: [f0.go]
    allowed_dependencies: [alpha]
  - id: gamma
    layer: engine
    path: gamma
    responsibility: "Gamma"
    required_files: [f0.go]
    allowed_dependencies: [alpha, beta]
`)
	archPath := writeDesignFile(t, root, "design/architecture.yaml", yamlB.String())
	writeDesignFile(t, root, "go.mod", "module example.com/det\n\ngo 1.25.0\n")

	// Interleave stray directories/files, missing package imports (repeated), file-as-pkg import,
	// forbidden imports, layer violations, and valid imports across 45 Go files.
	writeDesignFile(t, root, "source/00-stray-dir/stray.go", "package stray\n")
	writeDesignFile(t, root, "source/mid-stray.txt", "stray\n")
	writeDesignFile(t, root, "source/zz-stray-dir/stray.go", "package stray2\n")

	for i := 0; i < 15; i++ {
		alphaBody := "package alpha\n"
		if i%3 == 0 {
			// Repeated missing local package import + forbidden same-layer import + layer violation.
			alphaBody += "import (\n\t_ \"example.com/det/source/alpha/missingpkg\"\n\t_ \"example.com/det/source/beta\"\n\t_ \"example.com/det/source/gamma\"\n)\n"
		}
		writeDesignFile(t, root, fmt.Sprintf("source/alpha/f%d.go", i), alphaBody)

		betaBody := "package beta\nimport _ \"example.com/det/source/alpha\"\n"
		if i == 5 {
			betaBody += "import _ \"example.com/det/source/alpha/f0.go\"\n"
		}
		writeDesignFile(t, root, fmt.Sprintf("source/beta/f%d.go", i), betaBody)

		gammaBody := "package gamma\nimport (\n\t_ \"example.com/det/source/alpha\"\n\t_ \"example.com/det/source/beta\"\n)\n"
		writeDesignFile(t, root, fmt.Sprintf("source/gamma/f%d.go", i), gammaBody)
	}

	var refJSON []byte
	var refText string
	for run := 0; run < 10; run++ {
		rep := design.CheckImplementation(root, archPath)
		if rep.ExitCode != design.ExitViolation {
			t.Fatalf("run %d: expected ExitViolation, got %+v", run, rep)
		}
		if !hasViolation(rep, "structure.unowned") ||
			!hasViolation(rep, "dependency.missing") ||
			!hasViolation(rep, "dependency.forbidden") ||
			!hasViolation(rep, "dependency.layer") ||
			!hasViolation(rep, "dependency.cycle") {
			t.Fatalf("run %d: missing expected violation categories: %+v", run, rep.Violations)
		}

		b, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		txt := rep.FormatText()
		if run == 0 {
			refJSON = b
			refText = txt
		} else {
			if !bytes.Equal(b, refJSON) {
				t.Fatalf("run %d: non-deterministic CheckReport JSON:\ngot:  %s\nwant: %s", run, string(b), string(refJSON))
			}
			if txt != refText {
				t.Fatalf("run %d: non-deterministic FormatText:\ngot:\n%s\nwant:\n%s", run, txt, refText)
			}
		}
	}
}

func TestDesignCheck_OverlapWithHyphenatedSiblingAndOwnerLookups(t *testing.T) {
	// Verify segment-order sorting catches overlaps even when a hyphenated sibling
	// ("mod-extra", '-'=45 < '/'=47) sits lexicographically between "mod" and "mod/sub".
	dir := t.TempDir()
	yamlText := `schema_version: 1
source_root: source
layers:
  - id: atomic
    responsibility: "Base"
    allowed_dependencies: []
modules:
  - id: mod-base
    layer: atomic
    path: mod
    responsibility: "Base mod"
    required_files: [a.go]
    allowed_dependencies: []
  - id: mod-extra
    layer: atomic
    path: mod-extra
    responsibility: "Hyphenated sibling"
    required_files: [b.go]
    allowed_dependencies: []
  - id: mod-sub
    layer: atomic
    path: mod/sub
    responsibility: "Overlapping sub"
    required_files: [c.go]
    allowed_dependencies: []
`
	p := writeDesignFile(t, dir, "design/architecture.yaml", yamlText)
	r := design.ValidateDesign(p)
	if r.ExitCode != design.ExitViolation || !hasViolation(r, "path.overlap") {
		t.Fatalf("expected path.overlap with hyphenated sibling present, got: %+v", r)
	}

	// Verify indexed OwnerFile / OwnerDir / OwnerPackage / IsModuleAncestorDir edge cases.
	arch := &design.Architecture{
		SchemaVersion: 1,
		SourceRoot:    "pkg/src",
		Layers: []design.Layer{
			{ID: "atomic", Responsibility: "Base"},
		},
		Modules: []design.Module{
			{ID: "shared", Layer: "atomic", Path: "shared"},
			{ID: "ui-tui", Layer: "atomic", Path: "ui/tui"},
			{ID: "root-mod", Layer: "atomic", Path: "."},
		},
	}

	if got := arch.OwnerFile("pkg/src/shared/a.go"); got == nil || got.ID != "shared" {
		t.Fatalf("OwnerFile shared mismatch: %+v", got)
	}
	if got := arch.OwnerFile("pkg/src/shared-extra/a.go"); got != nil {
		t.Fatalf("OwnerFile must not prefix-match hyphenated sibling: %+v", got)
	}
	if got := arch.OwnerFile("pkg/src/ui/tui/view.go"); got == nil || got.ID != "ui-tui" {
		t.Fatalf("OwnerFile ui-tui mismatch: %+v", got)
	}
	if got := arch.OwnerFile("pkg/src/ui/stray.go"); got != nil {
		t.Fatalf("OwnerFile must not assign ancestor dir file to root module: %+v", got)
	}
	if got := arch.OwnerFile("pkg/src/main.go"); got == nil || got.ID != "root-mod" {
		t.Fatalf("OwnerFile root-mod mismatch: %+v", got)
	}
	if got := arch.OwnerDir("pkg/src/ui/tui"); got == nil || got.ID != "ui-tui" {
		t.Fatalf("OwnerDir ui-tui mismatch: %+v", got)
	}
	if got := arch.OwnerDir("pkg/src/ui"); got != nil {
		t.Fatalf("OwnerDir ancestor dir must be nil: %+v", got)
	}
	if got := arch.OwnerPackage("pkg/src"); got == nil || got.ID != "root-mod" {
		t.Fatalf("OwnerPackage source_root mismatch: %+v", got)
	}
	if !arch.IsModuleAncestorDir("pkg/src/ui") || !arch.IsModuleAncestorDir("pkg/src") || !arch.IsModuleAncestorDir("pkg") {
		t.Fatal("expected IsModuleAncestorDir true for strict ancestor dirs")
	}
	if arch.IsModuleAncestorDir("pkg/src/ui/tui") || arch.IsModuleAncestorDir("pkg/src/u") || arch.IsModuleAncestorDir(".") {
		t.Fatal("expected IsModuleAncestorDir false for module dir, partial prefix, and dot")
	}
}

func TestDesignCheck_GoImportSyntaxEdgeCases(t *testing.T) {
	t.Run("tricky_valid_import_syntax_and_exact_lines", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		// Exercises block comments with newlines, semicolons, multi-line comment before import,
		// raw string literal, escaped string, non-ASCII alias, and //line fallback.
		writeDesignFile(t, root, "source/shared/tricky.go", `/* header
comment */
package shared; import _ "fmt"
import (
	/* multi-line
	   comment */
	_ /* inline */ "example.com/sample/source/storage"
	α "example.com/sample/source/pipeline"
	_ `+"`os`"+`
	_ "example.com/sample/source/\x75i/tui"
)
var _ = α.Dummy
`)
		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation {
			t.Fatalf("expected ExitViolation, got %+v", r)
		}
		wantLocs := map[string]bool{
			"source/shared/tricky.go:7":  false, // inline comment after alias on line 7
			"source/shared/tricky.go:8":  false, // non-ASCII alias fallback
			"source/shared/tricky.go:10": false, // escaped string fallback
		}
		for _, v := range r.Violations {
			if v.Rule == "dependency.forbidden" {
				if _, ok := wantLocs[v.Location]; ok {
					wantLocs[v.Location] = true
				}
			}
		}
		for loc, seen := range wantLocs {
			if !seen {
				t.Fatalf("missing expected violation at %s; got %+v", loc, r.Violations)
			}
		}
	})

	t.Run("invalid_import_syntax_still_rejected_as_uncheckable", func(t *testing.T) {
		for _, badSrc := range []string{
			"package shared import \"fmt\"\n",
			"package func\nimport \"fmt\"\n",
			"package shared\nimport (\"fmt\" \"os\")\n",
			"package shared\nimport ( type \"fmt\" )\n",
			"package shared\nimport for \"fmt\"\n",
			"package shared\nimport (\n\t_\n\t\"fmt\"\n)\n",
			"package shared\n/* unclosed comment\n",
			"package shared\nimport (;)\n",
			"package shared\nimport (; \"fmt\")\n",
			"package shared\nimport (\"fmt\";; \"os\")\n",
			"package shared\nimport (\n\"fmt\"\n; \"os\"\n)\n",
			"package shared\nimport (\"fmt\";;)\n",
			"package shared\n// hello\x00world\nimport \"fmt\"\n",
			"package shared\n/* \x00 */\nimport \"fmt\"\n",
			"package shared\n// \xff\nimport \"fmt\"\n",
			"package shared\n/* \xff */\nimport \"fmt\"\n",
			"package shared\n// \xef\xbb\xbf\nimport \"fmt\"\n",
		} {
			root, archPath := makeSampleProject(t)
			writeDesignFile(t, root, "source/shared/bad_syntax.go", badSrc)
			r := design.CheckImplementation(root, archPath)
			if r.ExitCode != design.ExitUncheckable {
				t.Fatalf("expected ExitUncheckable for %q, got %+v", badSrc, r)
			}
		}
	})

	t.Run("extra_package_semicolons_match_imports_only_parser", func(t *testing.T) {
		for _, src := range []string{
			"package shared;; import \"example.com/sample/source/storage\"\n",
			"package shared\n; import \"example.com/sample/source/storage\"\n",
		} {
			root, archPath := makeSampleProject(t)
			writeDesignFile(t, root, "source/shared/extra_semi.go", src)
			r := design.CheckImplementation(root, archPath)
			if r.ExitCode != design.ExitPass {
				t.Fatalf("expected ExitPass matching ImportsOnly for %q, got %+v", src, r)
			}
			for _, edge := range r.ObservedEdges {
				if edge.File == "source/shared/extra_semi.go" {
					t.Fatalf("expected ImportsOnly parser to stop at extra semicolon for %q, got edge %+v", src, edge)
				}
			}
		}
	})

	t.Run("valid_utf8_comments_preserve_exact_import_lines", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		writeDesignFile(t, root, "source/shared/utf8_comment.go", "package shared\n// 中文注释\n/* multi\n   中文 */\nimport _ \"example.com/sample/source/storage\"\n")
		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitViolation {
			t.Fatalf("expected ExitViolation, got %+v", r)
		}
		found := false
		for _, v := range r.Violations {
			if v.Rule == "dependency.forbidden" && v.Location == "source/shared/utf8_comment.go:5" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected dependency.forbidden at source/shared/utf8_comment.go:5, got %+v", r.Violations)
		}
	})

	t.Run("symlink_local_import_target_rejected", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		outside := t.TempDir()
		writeDesignFile(t, outside, "ext.go", "package sub\n")
		if err := os.Symlink(outside, filepath.Join(root, "source/shared/sub")); err != nil {
			t.Skip(err)
		}
		writeDesignFile(t, root, "source/storage/use_sub.go", "package storage\nimport _ \"example.com/sample/source/shared/sub\"\n")
		r := design.CheckImplementation(root, archPath)
		if r.ExitCode != design.ExitUncheckable {
			t.Fatalf("expected ExitUncheckable for symlinked local import target, got %+v", r)
		}
	})
}

func TestDesignCheck_ArchitectureReadMethodsConcurrent(t *testing.T) {
	arch := &design.Architecture{
		SchemaVersion: 1,
		SourceRoot:    "pkg/src",
		Layers:        []design.Layer{{ID: "atomic", Responsibility: "Base"}},
		Modules: []design.Module{
			{ID: "shared", Layer: "atomic", Path: "shared"},
			{ID: "ui-tui", Layer: "atomic", Path: "ui/tui"},
			{ID: "root-mod", Layer: "atomic", Path: "."},
		},
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if m := arch.OwnerFile("pkg/src/shared/a.go"); m == nil || m.ID != "shared" {
					t.Errorf("OwnerFile mismatch: %+v", m)
				}
				if m := arch.OwnerDir("pkg/src/ui/tui"); m == nil || m.ID != "ui-tui" {
					t.Errorf("OwnerDir mismatch: %+v", m)
				}
				if m := arch.OwnerPackage("pkg/src"); m == nil || m.ID != "root-mod" {
					t.Errorf("OwnerPackage mismatch: %+v", m)
				}
				if !arch.IsModuleAncestorDir("pkg/src/ui") {
					t.Errorf("IsModuleAncestorDir mismatch")
				}
			}
		}()
	}
	wg.Wait()
}

func TestDesignCheck_GoScannerRootDot(t *testing.T) {
	modRoot := t.TempDir()
	writeDesignFile(t, modRoot, "go.mod", "module example.com/rootdot\n\ngo 1.25.0\n")
	subRoot := filepath.Join(modRoot, "sub")
	writeDesignFile(t, subRoot, "shared/a.go", "package shared\n")
	writeDesignFile(t, subRoot, "app/main.go", "package main\nimport _ \"example.com/rootdot/sub/shared\"\n")

	arch := &design.Architecture{
		SchemaVersion: 1,
		SourceRoot:    ".",
		Layers:        []design.Layer{{ID: "atomic", Responsibility: "Base"}},
		Modules: []design.Module{
			{ID: "shared", Layer: "atomic", Path: "shared"},
			{ID: "app", Layer: "atomic", Path: "app", AllowedDependencies: []string{"shared"}},
		},
	}
	var report design.CheckReport
	if err := (design.GoScanner{}).Scan(subRoot, arch, &report); err != nil {
		t.Fatalf("GoScanner.Scan failed: %v", err)
	}
	if len(report.Violations) != 0 {
		t.Fatalf("expected 0 violations, got %+v", report.Violations)
	}
	if len(report.ObservedEdges) != 1 || report.ObservedEdges[0].File != "app/main.go" {
		t.Fatalf("expected clean relative file path app/main.go, got %+v", report.ObservedEdges)
	}
}

func makeSyntheticLargeRepo(tb testing.TB, numModules, filesPerModule int) (string, string) {
	tb.Helper()
	root := tb.TempDir()

	const numLayers = 5
	var yamlB strings.Builder
	yamlB.WriteString("schema_version: 1\nsource_root: source\nlayers:\n")
	for l := 0; l < numLayers; l++ {
		var deps []string
		for prev := 0; prev < l; prev++ {
			deps = append(deps, fmt.Sprintf("layer-%d", prev))
		}
		fmt.Fprintf(&yamlB, "  - id: layer-%d\n    responsibility: \"Layer %d\"\n    allowed_dependencies: [%s]\n",
			l, l, strings.Join(deps, ", "))
	}
	yamlB.WriteString("modules:\n")

	modsPerLayer := numModules / numLayers
	type modSpec struct {
		id   string
		path string
		deps []string
	}
	specs := make([]modSpec, numModules)
	for m := 0; m < numModules; m++ {
		layerIdx := m / modsPerLayer
		if layerIdx >= numLayers {
			layerIdx = numLayers - 1
		}
		id := fmt.Sprintf("mod-%03d", m)
		modPath := fmt.Sprintf("g%d/m%03d", layerIdx, m)
		var deps []string
		// Each non-first module depends on up to 5 earlier modules (yielding ~900 edges for 200 modules).
		for d := 1; d <= 5 && m-d >= 0; d++ {
			target := m - d
			// Keep dependencies valid across same or earlier layers.
			if target >= 0 {
				deps = append(deps, specs[target].id)
			}
		}
		specs[m] = modSpec{id: id, path: modPath, deps: deps}

		fmt.Fprintf(&yamlB, "  - id: %s\n    layer: layer-%d\n    path: %s\n    responsibility: \"Module %s\"\n    required_files: [f00.go]\n    allowed_dependencies: [%s]\n",
			id, layerIdx, modPath, id, strings.Join(deps, ", "))
	}

	archPath := writeDesignFile(tb, root, "design/architecture.yaml", yamlB.String())
	writeDesignFile(tb, root, "go.mod", "module example.com/large\n\ngo 1.25.0\n")

	for m, sp := range specs {
		var impB strings.Builder
		impB.WriteString("import (\n\t\"fmt\"\n")
		for _, depID := range sp.deps {
			// Map mod-XXX back to path
			var depIdx int
			fmt.Sscanf(depID, "mod-%d", &depIdx)
			impB.WriteString(fmt.Sprintf("\t_ \"example.com/large/source/%s\"\n", specs[depIdx].path))
		}
		impB.WriteString(")\n\nvar _ = fmt.Sprintf\n")
		impSection := impB.String()

		for f := 0; f < filesPerModule; f++ {
			content := fmt.Sprintf("package m%03d\n\n%s", m, impSection)
			if len(sp.deps) == 0 {
				content = fmt.Sprintf("package m%03d\n\nimport \"fmt\"\n\nvar _ = fmt.Sprintf\n", m)
			}
			writeDesignFile(tb, root, fmt.Sprintf("source/%s/f%02d.go", sp.path, f), content)
		}
	}

	return root, archPath
}

func BenchmarkCheckImplementationLarge(b *testing.B) {
	root, archPath := makeSyntheticLargeRepo(b, 200, 10)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep := design.CheckImplementation(root, archPath)
		if rep.ExitCode != design.ExitPass {
			b.Fatalf("expected ExitPass, got %+v", rep)
		}
	}
}
