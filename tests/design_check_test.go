package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/shared"
)

func writeDesignFixtureFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func makeValidDesignRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()

	writeDesignFixtureFile(t, repo, "src/main.go", "package main\n")
	writeDesignFixtureFile(t, repo, "src/app/app.go", "package app\n")
	writeDesignFixtureFile(t, repo, "src/app/helper.go", "package app\n")
	writeDesignFixtureFile(t, repo, "src/app/internal/util.go", "package internal\n")
	writeDesignFixtureFile(t, repo, "src/ui/tui/view.go", "package tui\n")
	writeDesignFixtureFile(t, repo, "src/core/store.go", "package core\n")
	writeDesignFixtureFile(t, repo, "src/shared/types.go", "package shared\n")

	spec := `roots:
  - src
layers:
  - id: entry
    name: Entry
    summary: Entrypoints
  - id: view
    name: View
    summary: UI views
  - id: core
    name: Core
    summary: Core logic
modules:
  - id: main
    path: src/main.go
    layer: entry
    depends_on: [app]
  - id: app
    path: src/app
    layer: entry
    depends_on: [tui, core, shared]
    key_files:
      - src/app/app.go
  - id: tui
    path: src/ui/tui
    layer: view
    depends_on: [core, shared]
  - id: core
    path: src/core
    layer: core
    depends_on: [shared]
  - id: shared
    path: src/shared
    layer: core
`
	writeDesignFixtureFile(t, repo, "design.yaml", spec)
	return repo
}

func hasViolationRule(violations []design.Violation, rule, substr string) bool {
	for _, v := range violations {
		if v.Rule != rule {
			continue
		}
		if substr == "" || strings.Contains(v.Message, substr) || strings.Contains(v.Path, substr) || v.ModuleID == substr {
			return true
		}
	}
	return false
}

func TestDesignCheck_ValidRepoExplicitRootIndependentOfCWD(t *testing.T) {
	repo := makeValidDesignRepo(t)
	unrelatedWD := t.TempDir()
	t.Chdir(unrelatedWD)

	report := design.CheckStructure(repo, "")
	if !report.OK {
		t.Fatalf("expected valid repo to pass, got loadError=%q violations=%+v", report.LoadError, report.Violations)
	}
	if report.LoadError != "" || len(report.Violations) != 0 {
		t.Fatalf("expected empty loadError and violations, got: %+v", report)
	}
	if report.Architecture == nil || len(report.Architecture.Layers) != 3 || len(report.Architecture.Modules) != 5 {
		t.Fatalf("unexpected decoded architecture: %+v", report.Architecture)
	}

	// Verify pure-data JSON round-trip and zero ANSI escapes in text output.
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("json.Marshal(CheckReport) failed: %v", err)
	}
	var decoded design.CheckReport
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(CheckReport) failed: %v", err)
	}
	if !decoded.OK || len(decoded.Violations) != 0 || decoded.Architecture == nil {
		t.Fatalf("unexpected JSON round-trip report: %+v", decoded)
	}
	text := report.FormatText()
	if strings.Contains(text, "\x1b[") || !strings.HasPrefix(text, "OK:") {
		t.Fatalf("unexpected FormatText output: %q", text)
	}
}

func TestDesignCheck_Rule1_StrictYAMLAndLoadErrors(t *testing.T) {
	cases := []struct {
		name    string
		content string
		missing bool
	}{
		{
			name:    "missing_file",
			missing: true,
		},
		{
			name:    "empty_file",
			content: "   \n# comment only\n",
		},
		{
			name:    "malformed_yaml",
			content: "roots: [src\n",
		},
		{
			name: "unknown_top_level_field",
			content: `roots: [src]
bogus_key: true
layers: [{id: core, name: Core}]
modules: [{id: a, path: src/a, layer: core}]
`,
		},
		{
			name: "unknown_module_field",
			content: `roots: [src]
layers: [{id: core, name: Core}]
modules:
  - id: a
    path: src/a
    layer: core
    extra_field: nope
`,
		},
		{
			name: "multi_document_yaml",
			content: `roots: [src]
layers: [{id: core, name: Core}]
modules: [{id: a, path: src/a, layer: core}]
---
extra: true
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			if !tc.missing {
				writeDesignFixtureFile(t, repo, "design.yaml", tc.content)
			}

			if _, err := design.LoadArchitecture(repo, ""); err == nil {
				t.Fatalf("LoadArchitecture(%s) expected error, got nil", tc.name)
			}

			report := design.CheckStructure(repo, "")
			if report.OK {
				t.Fatalf("CheckStructure(%s) expected OK=false", tc.name)
			}
			if report.LoadError == "" {
				t.Fatalf("CheckStructure(%s) expected non-empty LoadError", tc.name)
			}
			if !hasViolationRule(report.Violations, design.RuleSchema, "") {
				t.Fatalf("CheckStructure(%s) expected schema violation, got %+v", tc.name, report.Violations)
			}
		})
	}

	t.Run("empty_repo_root", func(t *testing.T) {
		report := design.CheckStructure("", "design.yaml")
		if report.OK || report.LoadError == "" {
			t.Fatalf("expected load error for empty repoRoot, got %+v", report)
		}
	})
}

func TestDesignCheck_Rule1_SchemaReferencesAndPathTraversal(t *testing.T) {
	repo := t.TempDir()
	writeDesignFixtureFile(t, repo, "src/a/a.go", "package a\n")

	spec := `roots:
  - src
  - ../escape-root
  - /abs/root
  - src
  - src/a
ignore:
  - ../escape-ignore
  - /abs/ignore
  - "[bad-glob"
layers:
  - id: core
    name: Core
  - id: core
    name: Duplicate Core
modules:
  - id: mod_a
    path: src/a
    layer: core
    depends_on: [ghost_mod]
    key_files:
      - ../secret.txt
      - /etc/passwd
      - src\a\a.go
      - C:/windows/path
  - id: mod_a
    path: ./src/a/
    layer: missing_layer
  - id: mod_escape
    path: src/../outside
    layer: core
  - id: mod_abs
    path: /tmp/abs
    layer: core
`
	writeDesignFixtureFile(t, repo, "design.yaml", spec)

	report := design.CheckStructure(repo, "")
	if report.OK {
		t.Fatalf("expected violations, got OK=true")
	}
	if report.LoadError != "" {
		t.Fatalf("expected structural violations (not LoadError), got LoadError=%q", report.LoadError)
	}

	checks := []struct {
		rule   string
		substr string
	}{
		{design.RuleSchema, "../escape-root"},
		{design.RuleSchema, "/abs/root"},
		{design.RuleSchema, "duplicate managed root"},
		{design.RuleSchema, "nested inside root"},
		{design.RuleSchema, "../escape-ignore"},
		{design.RuleSchema, "/abs/ignore"},
		{design.RuleSchema, "invalid glob syntax"},
		{design.RuleSchema, "duplicate layer id"},
		{design.RuleSchema, "duplicate module id"},
		{design.RuleSchema, "duplicate module path"},
		{design.RuleSchema, "src/../outside"},
		{design.RuleSchema, "/tmp/abs"},
		{design.RuleSchema, "../secret.txt"},
		{design.RuleSchema, "/etc/passwd"},
		{design.RuleSchema, `src\a\a.go`},
		{design.RuleSchema, "C:/windows/path"},
		{design.RuleReferences, "ghost_mod"},
		{design.RuleReferences, "missing_layer"},
	}
	for _, want := range checks {
		if !hasViolationRule(report.Violations, want.rule, want.substr) {
			t.Fatalf("missing expected violation rule=%q substr=%q; got violations:\n%+v", want.rule, want.substr, report.Violations)
		}
	}
}

func TestDesignCheck_Rule2_CycleDetectionAndLayerDirection(t *testing.T) {
	t.Run("cycles_self_two_and_three_node", func(t *testing.T) {
		repo := t.TempDir()
		for _, p := range []string{"src/self/a.go", "src/x/a.go", "src/y/a.go", "src/a/a.go", "src/b/a.go", "src/c/a.go"} {
			writeDesignFixtureFile(t, repo, p, "package p\n")
		}
		spec := `roots: [src]
layers:
  - id: core
    name: Core
modules:
  - id: self
    path: src/self
    layer: core
    depends_on: [self]
  - id: x
    path: src/x
    layer: core
    depends_on: [y]
  - id: y
    path: src/y
    layer: core
    depends_on: [x]
  - id: a
    path: src/a
    layer: core
    depends_on: [b]
  - id: b
    path: src/b
    layer: core
    depends_on: [c]
  - id: c
    path: src/c
    layer: core
    depends_on: [a]
`
		writeDesignFixtureFile(t, repo, "design.yaml", spec)

		report := design.CheckStructure(repo, "")
		if report.OK {
			t.Fatalf("expected cycle violations")
		}
		for _, want := range []string{"self -> self", "x -> y -> x", "a -> b -> c -> a"} {
			if !hasViolationRule(report.Violations, design.RuleDAG, want) {
				t.Fatalf("expected DAG violation containing %q, got: %+v", want, report.Violations)
			}
		}
		// Determinism check: running twice produces identical violations.
		report2 := design.CheckStructure(repo, "")
		b1, _ := json.Marshal(report.Violations)
		b2, _ := json.Marshal(report2.Violations)
		if !bytes.Equal(b1, b2) {
			t.Fatalf("expected deterministic cycle violations:\n1: %s\n2: %s", b1, b2)
		}
	})

	t.Run("reverse_layer_dependency_forbidden", func(t *testing.T) {
		repo := makeValidDesignRepo(t)
		spec := `roots: [src]
layers:
  - id: entry
    name: Entry
  - id: view
    name: View
  - id: core
    name: Core
modules:
  - id: main
    path: src/main.go
    layer: entry
    depends_on: [app]
  - id: app
    path: src/app
    layer: entry
    depends_on: [tui, core]
  - id: tui
    path: src/ui/tui
    layer: view
    depends_on: [app]
  - id: core
    path: src/core
    layer: core
    depends_on: [tui]
  - id: shared
    path: src/shared
    layer: core
`
		writeDesignFixtureFile(t, repo, "design.yaml", spec)

		report := design.CheckStructure(repo, "")
		if report.OK {
			t.Fatalf("expected layer-order violations")
		}
		if !hasViolationRule(report.Violations, design.RuleLayerOrder, `module "tui"`) {
			t.Fatalf("expected layer-order violation for tui -> app, got: %+v", report.Violations)
		}
		if !hasViolationRule(report.Violations, design.RuleLayerOrder, `module "core"`) {
			t.Fatalf("expected layer-order violation for core -> tui, got: %+v", report.Violations)
		}
	})
}

func TestDesignCheck_Rule3_DeclarationExistence(t *testing.T) {
	repo := t.TempDir()
	writeDesignFixtureFile(t, repo, "src/present/ok.go", "package present\n")
	writeDesignFixtureFile(t, repo, "src/present/subdir/file.go", "package subdir\n")
	writeDesignFixtureFile(t, repo, "not_a_dir.txt", "plain file\n")

	spec := `roots:
  - src
  - missing_root
  - not_a_dir.txt
layers:
  - id: core
    name: Core
modules:
  - id: present
    path: src/present
    layer: core
    key_files:
      - src/present/ok.go
      - src/present/missing.go
      - src/present/subdir
  - id: deleted_mod
    path: src/deleted
    layer: core
`
	writeDesignFixtureFile(t, repo, "design.yaml", spec)

	report := design.CheckStructure(repo, "")
	if report.OK {
		t.Fatalf("expected existence violations")
	}

	for _, want := range []string{
		`managed root "missing_root" does not exist`,
		`managed root "not_a_dir.txt" must be a directory`,
		`declared module path "src/deleted" does not exist`,
		`declared key_file "src/present/missing.go" does not exist`,
		`declared key_file "src/present/subdir" is a directory`,
	} {
		if !hasViolationRule(report.Violations, design.RuleExistence, want) {
			t.Fatalf("missing existence violation %q; got: %+v", want, report.Violations)
		}
	}
}

func TestDesignCheck_Rule4_ManagedRootCoverageAndIgnores(t *testing.T) {
	t.Run("detects_stray_dirs_and_files_including_under_intermediate_dirs", func(t *testing.T) {
		repo := makeValidDesignRepo(t)
		writeDesignFixtureFile(t, repo, "src/stray_pkg/x.go", "package stray\n")
		writeDesignFixtureFile(t, repo, "src/stray_top.go", "package src\n")
		writeDesignFixtureFile(t, repo, "src/ui/web/server.go", "package web\n")
		writeDesignFixtureFile(t, repo, "src/ui/stray_ui.go", "package ui\n")

		report := design.CheckStructure(repo, "")
		if report.OK {
			t.Fatalf("expected coverage violations")
		}
		for _, want := range []string{"src/stray_pkg", "src/stray_top.go", "src/ui/web", "src/ui/stray_ui.go"} {
			if !hasViolationRule(report.Violations, design.RuleCoverage, want) {
				t.Fatalf("expected coverage violation for %q, got: %+v", want, report.Violations)
			}
		}
	})

	t.Run("default_and_configured_ignore_rules", func(t *testing.T) {
		repo := makeValidDesignRepo(t)
		// Default-ignored entries should never trigger violations.
		writeDesignFixtureFile(t, repo, "src/.hidden_dir/x.txt", "x")
		writeDesignFixtureFile(t, repo, "src/.DS_Store", "x")
		writeDesignFixtureFile(t, repo, "src/node_modules/pkg/index.js", "x")
		writeDesignFixtureFile(t, repo, "src/vendor/mod/a.go", "x")
		writeDesignFixtureFile(t, repo, "src/__pycache__/a.pyc", "x")
		writeDesignFixtureFile(t, repo, "src/dist/bundle.js", "x")
		writeDesignFixtureFile(t, repo, "src/target/out.bin", "x")
		writeDesignFixtureFile(t, repo, "src/ui/.gitkeep", "")

		// Configured ignore patterns: relative dir, base name, and globs.
		writeDesignFixtureFile(t, repo, "src/generated/code.go", "package gen\n")
		writeDesignFixtureFile(t, repo, "src/ui/testdata/sample.json", "{}")
		writeDesignFixtureFile(t, repo, "src/auto.gen.go", "package src\n")
		writeDesignFixtureFile(t, repo, "src/README.md", "# docs\n")

		// Explicitly declared module named "build" must still work cleanly.
		writeDesignFixtureFile(t, repo, "src/build/tool.go", "package build\n")

		spec := `roots:
  - src
ignore:
  - src/generated/
  - testdata
  - "*.gen.go"
  - "src/*.md"
layers:
  - id: entry
    name: Entry
  - id: view
    name: View
  - id: core
    name: Core
modules:
  - id: main
    path: src/main.go
    layer: entry
    depends_on: [app]
  - id: app
    path: src/app
    layer: entry
    depends_on: [tui, core, shared]
  - id: tui
    path: src/ui/tui
    layer: view
    depends_on: [core, shared]
  - id: core
    path: src/core
    layer: core
    depends_on: [shared]
  - id: build
    path: src/build
    layer: core
  - id: shared
    path: src/shared
    layer: core
`
		writeDesignFixtureFile(t, repo, "design.yaml", spec)

		report := design.CheckStructure(repo, "")
		if !report.OK {
			t.Fatalf("expected default & configured ignores to pass, got violations: %+v", report.Violations)
		}
	})
}

func TestCLI_DesignCheckCommandRegistrationAndExitCodes(t *testing.T) {
	// Verify `design` command is registered under pipeline group in NewRootCommand.
	root := cli.NewRootCommand()
	designCmd, _, err := root.Find([]string{"design"})
	if err != nil || designCmd == nil {
		t.Fatalf("expected `design` command on root CLI, err=%v", err)
	}
	if designCmd.GroupID != "pipeline" {
		t.Fatalf("design command GroupID = %q, want %q", designCmd.GroupID, "pipeline")
	}

	repo := makeValidDesignRepo(t)
	restore := shared.SetCommandExecutor(func(_ context.Context, _, _, name string, args ...string) (string, string, error) {
		if name == "git" && len(args) >= 2 && args[0] == "rev-parse" {
			return repo, "", nil
		}
		return "", "", errors.New("unexpected external command: " + name)
	})
	defer restore()

	t.Run("exit_0_pass_text_and_json", func(t *testing.T) {
		out, _, err := runRootCLI([]string{"design", "check"}, "")
		if err != nil {
			t.Fatalf("expected exit 0 on valid repo, got err=%v", err)
		}
		if !strings.HasPrefix(out, "OK:") || strings.Contains(out, "\x1b[") {
			t.Fatalf("unexpected text output: %q", out)
		}

		jsonOut, _, err := runRootCLI([]string{"design", "check", "--json"}, "")
		if err != nil {
			t.Fatalf("expected exit 0 with --json, got err=%v", err)
		}
		var rep design.CheckReport
		if unmarshalErr := json.Unmarshal([]byte(jsonOut), &rep); unmarshalErr != nil {
			t.Fatalf("invalid JSON output: %v\n%s", unmarshalErr, jsonOut)
		}
		if !rep.OK || len(rep.Violations) != 0 {
			t.Fatalf("expected OK report, got: %+v", rep)
		}
	})

	t.Run("exit_1_structural_violation_with_custom_file", func(t *testing.T) {
		badSpec := filepath.Join(t.TempDir(), "broken-structure.yaml")
		content := `roots: [src]
layers:
  - id: core
    name: Core
modules:
  - id: only_shared
    path: src/shared
    layer: core
`
		if err := os.WriteFile(badSpec, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}

		jsonOut, errOut, err := runRootCLI([]string{"design", "check", "--file", badSpec, "--json"}, "")
		if err == nil {
			t.Fatalf("expected non-nil error for structural violation")
		}
		code, ok := cli.ExitCodeOf(err)
		if !ok || code != 1 {
			t.Fatalf("expected exit code 1, got code=%d ok=%v err=%v", code, ok, err)
		}
		if strings.Contains(jsonOut+errOut, "Usage:") {
			t.Fatalf("SilenceUsage must suppress Usage block on error")
		}
		var rep design.CheckReport
		if unmarshalErr := json.Unmarshal([]byte(jsonOut), &rep); unmarshalErr != nil {
			t.Fatalf("expected valid JSON report on exit 1, got %q: %v", jsonOut, unmarshalErr)
		}
		if rep.OK || rep.LoadError != "" || len(rep.Violations) == 0 {
			t.Fatalf("expected structural violations in JSON report, got: %+v", rep)
		}
	})

	t.Run("exit_2_missing_and_invalid_yaml", func(t *testing.T) {
		jsonOut, errOut, err := runRootCLI([]string{"design", "check", "--file", "does-not-exist.yaml", "--json"}, "")
		if err == nil {
			t.Fatalf("expected error for missing file")
		}
		code, ok := cli.ExitCodeOf(err)
		if !ok || code != 2 {
			t.Fatalf("expected exit code 2 for missing file, got code=%d ok=%v err=%v", code, ok, err)
		}
		if strings.Contains(jsonOut+errOut, "Usage:") {
			t.Fatalf("SilenceUsage must suppress Usage block on missing file")
		}
		var rep design.CheckReport
		if unmarshalErr := json.Unmarshal([]byte(jsonOut), &rep); unmarshalErr != nil {
			t.Fatalf("expected valid JSON report on exit 2, got %q: %v", jsonOut, unmarshalErr)
		}
		if rep.OK || rep.LoadError == "" {
			t.Fatalf("expected LoadError in JSON report on exit 2, got: %+v", rep)
		}

		invalidYAML := filepath.Join(t.TempDir(), "invalid.yaml")
		if err := os.WriteFile(invalidYAML, []byte("roots: [src]\nunknown_key: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err = runRootCLI([]string{"design", "check", "--file", invalidYAML}, "")
		code, ok = cli.ExitCodeOf(err)
		if !ok || code != 2 {
			t.Fatalf("expected exit code 2 for unknown YAML field, got code=%d ok=%v err=%v", code, ok, err)
		}
	})
}

func TestDesignCheck_LiveRepositorySelfCheck(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve test file path via runtime.Caller")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), ".."))

	report := design.CheckStructure(repoRoot, "")
	if !report.OK {
		t.Fatalf("live repository design.yaml failed CheckStructure:\n%s", report.FormatText())
	}
	if report.Architecture == nil {
		t.Fatal("expected non-nil Architecture in live self-check report")
	}

	wantLayers := []string{"entry", "view", "execution", "core"}
	if len(report.Architecture.Layers) != len(wantLayers) {
		t.Fatalf("layers = %+v, want %v", report.Architecture.Layers, wantLayers)
	}
	for i, id := range wantLayers {
		if report.Architecture.Layers[i].ID != id {
			t.Fatalf("layers[%d].ID = %q, want %q", i, report.Architecture.Layers[i].ID, id)
		}
	}

	modByPath := make(map[string]design.Module, len(report.Architecture.Modules))
	for _, m := range report.Architecture.Modules {
		modByPath[m.Path] = m
	}
	wantPaths := []string{
		"source/main.go",
		"source/cli",
		"source/ui/tui",
		"source/loop",
		"source/github",
		"source/hook",
		"source/design",
		"source/workspace",
		"source/shared",
	}
	for _, p := range wantPaths {
		if _, exists := modByPath[p]; !exists {
			t.Fatalf("root design.yaml missing expected module path %q", p)
		}
	}

	// Ensure source/loop does not pin volatile source/loop/loop.go in key_files.
	for _, kf := range modByPath["source/loop"].KeyFiles {
		if kf == "source/loop/loop.go" {
			t.Fatalf("design.yaml must not pin source/loop/loop.go in key_files")
		}
	}

	// Guard language-agnostic invariant: source/design must not import AST parsers, os/exec, or HTML/SVG libs.
	designEntries, err := os.ReadDir(filepath.Join(repoRoot, "source", "design"))
	if err != nil {
		t.Fatalf("read source/design: %v", err)
	}
	forbidden := []string{`"go/ast"`, `"go/parser"`, `"go/token"`, `"os/exec"`, `"html/template"`, `"<svg"`}
	for _, e := range designEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(repoRoot, "source", "design", e.Name()))
		if readErr != nil {
			t.Fatalf("read source/design/%s: %v", e.Name(), readErr)
		}
		content := string(raw)
		for _, tok := range forbidden {
			if strings.Contains(content, tok) {
				t.Fatalf("source/design/%s violates language-agnostic invariant: contains %s", e.Name(), tok)
			}
		}
	}
}
