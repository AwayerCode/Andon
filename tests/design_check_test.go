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

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/design"
)

func writeDesignFile(t *testing.T, root, rel, content string) string {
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
