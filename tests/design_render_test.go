package tests

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/AwayerCode/Andon/source/cli"
	"github.com/AwayerCode/Andon/source/design"
)

func runRenderCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cmd := cli.NewRootCommand()
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return outBuf.String(), errBuf.String(), err
}

func assertZeroExternalCDN(t *testing.T, html string) {
	t.Helper()
	for _, forbidden := range []string{
		"<script src=",
		"<script\tsrc=",
		"<link ",
		"@import",
		"https://",
	} {
		if strings.Contains(strings.ToLower(html), strings.ToLower(forbidden)) {
			t.Fatalf("rendered HTML must not contain external dependency marker %q", forbidden)
		}
	}
	// Strip the standard inline SVG XML namespace before asserting zero http:// references.
	cleaned := strings.ReplaceAll(html, `xmlns="http://www.w3.org/2000/svg"`, "")
	if strings.Contains(strings.ToLower(cleaned), "http://") {
		t.Fatalf("rendered HTML contains unexpected http:// URL outside SVG XML namespace")
	}
}

func TestDesignRender_DeterministicByteForByteAndSelfContained(t *testing.T) {
	root, archPath := makeSampleProject(t)

	arch1, rep1, err := design.PrepareRender(root, archPath, false)
	if err != nil {
		t.Fatalf("PrepareRender design-only failed: %v", err)
	}
	var buf1, buf2 bytes.Buffer
	if err := design.RenderHTML(&buf1, arch1, rep1); err != nil {
		t.Fatalf("RenderHTML 1 failed: %v", err)
	}
	if err := design.RenderHTML(&buf2, arch1, rep1); err != nil {
		t.Fatalf("RenderHTML 2 failed: %v", err)
	}
	if buf1.String() != buf2.String() {
		t.Fatal("RenderHTML output is not byte-for-byte deterministic")
	}

	html := buf1.String()
	assertZeroExternalCDN(t, html)

	for _, want := range []string{
		"<!doctype html>",
		`<svg xmlns="http://www.w3.org/2000/svg"`,
		`source_root: <code>source</code>`,
		rep1.DesignSHA256,
		`id="layer-atomic"`,
		`id="layer-engine"`,
		`id="layer-ui"`,
		`id="module-shared"`,
		`id="module-storage"`,
		`id="module-pipeline"`,
		`id="module-ui-tui"`,
		`id="module-main"`,
		`class="edge edge-layer"`,
		`class="edge edge-module edge-declared"`,
		`data-from="pipeline" data-to="storage"`,
		`id="detail-panel"`,
		`id="edge-filter"`,
		`id="trace-status"`,
		`config.go`,
		`store.go`,
		`runner.go`,
		`view.go`,
		`main.go`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered HTML missing %q", want)
		}
	}

	// Verify CLI stdout vs atomic --out produce identical bytes.
	t.Chdir(root)
	stdout1, stderr1, err := runRenderCLI(t, "design", "render")
	if err != nil {
		t.Fatalf("andon design render failed: %v\nstderr=%s", err, stderr1)
	}
	outPath := filepath.Join(t.TempDir(), "nested", "arch.html")
	stdout2, stderr2, err := runRenderCLI(t, "design", "render", "--out", outPath)
	if err != nil {
		t.Fatalf("andon design render --out failed: %v\nstderr=%s", err, stderr2)
	}
	if stdout2 != "" {
		t.Fatalf("expected empty stdout when --out is given, got %d bytes", len(stdout2))
	}
	written, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("failed reading --out file: %v", err)
	}
	if string(written) != stdout1 {
		t.Fatal("--out HTML differs from stdout HTML")
	}
}

func TestDesignRender_WithCheckDistinguishesMatchedViolationUnused(t *testing.T) {
	root, _ := makeSampleProject(t)

	// Make pipeline declare [shared, storage] while runner.go only imports shared -> storage is unused.
	// Also make shared/extra.go import storage (line 4) -> violation edge shared -> storage.
	// Also make ui-tui/bad_up.go import main (line 3) -> upward skip-layer violation ui-tui -> main.
	writeDesignFile(t, root, "source/pipeline/runner.go", "package pipeline\n\nimport _ \"example.com/sample/source/shared\"\n")
	writeDesignFile(t, root, "source/shared/extra.go", "package shared\n\n// line 3 comment\nimport _ \"example.com/sample/source/storage\"\n")

	t.Chdir(root)
	html1, stderr1, err := runRenderCLI(t, "design", "render", "--with-check")
	if err != nil {
		t.Fatalf("andon design render --with-check failed: %v\nstderr=%s", err, stderr1)
	}
	html2, stderr2, err := runRenderCLI(t, "design", "render", "--with-check")
	if err != nil {
		t.Fatalf("second andon design render --with-check failed: %v\nstderr=%s", err, stderr2)
	}
	if html1 != html2 {
		t.Fatal("--with-check rendered HTML is not byte-for-byte deterministic")
	}
	assertZeroExternalCDN(t, html1)

	for _, want := range []string{
		`Check: FAIL`,
		`class="node-link has-violation" data-module="shared"`,
		`class="edge edge-module edge-matched" data-kind="module" data-status="matched" data-from="pipeline" data-to="shared"`,
		`class="edge edge-module edge-unused" data-kind="module" data-status="unused" data-from="pipeline" data-to="storage"`,
		`class="edge edge-module edge-violation" data-kind="module" data-status="violation" data-from="shared" data-to="storage"`,
		`source/shared/extra.go:4`,
		`source/pipeline/runner.go:3`,
		`dependency.forbidden`,
		`id="violations-panel"`,
	} {
		if !strings.Contains(html1, want) {
			t.Errorf("--with-check HTML missing %q", want)
		}
	}

	// Clean project with --with-check shows Check: PASS and matched edges without violations.
	cleanRoot, _ := makeSampleProject(t)
	t.Chdir(cleanRoot)
	cleanHTML, cleanErrOut, err := runRenderCLI(t, "design", "render", "--with-check")
	if err != nil {
		t.Fatalf("clean --with-check failed: %v\nstderr=%s", err, cleanErrOut)
	}
	if !strings.Contains(cleanHTML, `Check: PASS`) {
		t.Fatalf("expected Check: PASS badge in clean HTML")
	}
	if strings.Contains(cleanHTML, `data-status="violation"`) {
		t.Fatalf("unexpected violation edge in clean project HTML")
	}
}

func TestDesignRender_InvalidYAMLRefusalPreservesOut(t *testing.T) {
	const sentinel = "EXISTING_HTML_CONTENT_DO_NOT_OVERWRITE"

	t.Run("invalid_yaml_syntax", func(t *testing.T) {
		dir := t.TempDir()
		badFile := writeDesignFile(t, dir, "design/architecture.yaml", "schema_version: [\nunclosed\n")
		outFile := writeDesignFile(t, dir, "out/arch.html", sentinel)

		stdout, _, err := runRenderCLI(t, "design", "render", "--file", badFile, "--out", outFile)
		if err == nil {
			t.Fatal("expected non-zero error for malformed YAML")
		}
		if stdout != "" {
			t.Fatalf("expected empty stdout on failure, got %q", stdout)
		}
		got, readErr := os.ReadFile(outFile)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(got) != sentinel {
			t.Fatalf("existing --out was overwritten: got %q, want %q", string(got), sentinel)
		}
		entries, _ := os.ReadDir(filepath.Dir(outFile))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".andon-design-render-") {
				t.Fatalf("leftover temp file found: %s", e.Name())
			}
		}
	})

	t.Run("schema_and_rule_violation_refused_with_and_without_check", func(t *testing.T) {
		root, _ := makeSampleProject(t)
		// Introduce a module dependency cycle in YAML.
		badYAML := `schema_version: 1
source_root: source
layers:
  - id: atomic
    responsibility: "Base"
    allowed_dependencies: []
modules:
  - id: a
    layer: atomic
    path: shared
    responsibility: "A"
    required_files: [config.go]
    allowed_dependencies: [b]
  - id: b
    layer: atomic
    path: storage
    responsibility: "B"
    required_files: [store.go]
    allowed_dependencies: [a]
`
		badFile := writeDesignFile(t, root, "design/bad.yaml", badYAML)
		outFile := writeDesignFile(t, root, "out/diagram.html", sentinel)

		for _, args := range [][]string{
			{"design", "render", "--file", badFile, "--out", outFile},
			{"design", "render", "--file", badFile, "--with-check", "--out", outFile},
		} {
			_, _, err := runRenderCLI(t, args...)
			if err == nil {
				t.Fatalf("expected failure for invalid YAML rules with args %v", args)
			}
			got, _ := os.ReadFile(outFile)
			if string(got) != sentinel {
				t.Fatalf("existing --out overwritten for args %v: got %q", args, string(got))
			}
		}
	})

	t.Run("uncheckable_with_check_preserves_out", func(t *testing.T) {
		root, archPath := makeSampleProject(t)
		if err := os.Remove(filepath.Join(root, "go.mod")); err != nil {
			t.Fatal(err)
		}
		outFile := writeDesignFile(t, root, "out/diagram.html", sentinel)

		_, _, err := runRenderCLI(t, "design", "render", "--file", archPath, "--with-check", "--out", outFile)
		if err == nil {
			t.Fatal("expected failure when go.mod is missing under --with-check")
		}
		if code, ok := cli.ExitCodeOf(err); !ok || code != design.ExitUncheckable {
			t.Fatalf("expected ExitUncheckable (%d), got ok=%v code=%d err=%v", design.ExitUncheckable, ok, code, err)
		}
		got, _ := os.ReadFile(outFile)
		if string(got) != sentinel {
			t.Fatalf("existing --out overwritten on uncheckable error: got %q", string(got))
		}
	})
}

func TestDesignRender_EscapesHTMLAndHandlesDenseSkipAndUpwardRoutes(t *testing.T) {
	arch := &design.Architecture{
		SchemaVersion: 1,
		SourceRoot:    "source",
		Layers: []design.Layer{
			{ID: "top", Responsibility: "Top <script>alert(1)</script> layer", AllowedDependencies: []string{}},
			{ID: "mid", Responsibility: "Middle layer", AllowedDependencies: []string{"top"}},
			{ID: "bot", Responsibility: "Bottom layer", AllowedDependencies: []string{"top", "mid"}},
		},
		Modules: []design.Module{
			{
				ID:             "m-top",
				Layer:          "top",
				Path:           "top",
				Responsibility: strings.Repeat("长职责描述", 20),
				RequiredFiles:  []string{"top.go"},
				Interfaces: []design.ModuleInterface{
					{Name: "Serve(ctx)", Description: "Handles <script>xss</script> safely"},
				},
			},
			{
				ID:                  "m-mid",
				Layer:               "mid",
				Path:                "mid",
				Responsibility:      "Middle",
				RequiredFiles:       []string{"mid.go"},
				AllowedDependencies: []string{"m-top"},
			},
			{
				ID:                  "m-bot",
				Layer:               "bot",
				Path:                "bot",
				Responsibility:      "Bottom",
				RequiredFiles:       []string{"bot.go"},
				AllowedDependencies: []string{"m-mid"},
			},
		},
	}

	report := design.CheckReport{
		Mode:         "check",
		DesignFile:   "design/architecture.yaml",
		DesignSHA256: strings.Repeat("a", 64),
		Status:       "violations",
		ExitCode:     design.ExitViolation,
		ObservedEdges: []design.ObservedEdge{
			{From: "m-mid", To: "m-top", File: "source/mid/mid.go", Line: 12},
			// Upward skip-layer violation from top->bot (Wait: top is row 0, bot is row 2; reverse violation bot->top goes UP across mid).
			{From: "m-top", To: "m-bot", File: "source/top/top.go", Line: 9},
			{From: "m-bot", To: "m-top", File: "source/bot/bot.go", Line: 15},
		},
		Violations: []design.Violation{
			{Rule: "dependency.forbidden", File: "source/top/top.go", Line: 9, Location: "source/top/top.go:9", Message: "undeclared cross-module import: m-top -> m-bot"},
			{Rule: "dependency.forbidden", File: "source/bot/bot.go", Line: 15, Location: "source/bot/bot.go:15", Message: "undeclared cross-module import: m-bot -> m-top"},
		},
	}

	var buf1, buf2 bytes.Buffer
	if err := design.RenderHTML(&buf1, arch, report); err != nil {
		t.Fatalf("RenderHTML failed: %v", err)
	}
	if err := design.RenderHTML(&buf2, arch, report); err != nil {
		t.Fatalf("RenderHTML 2 failed: %v", err)
	}
	if buf1.String() != buf2.String() {
		t.Fatal("RenderHTML is not deterministic")
	}

	html := buf1.String()
	if strings.Contains(html, "<script>alert(1)</script>") || strings.Contains(html, "<script>xss</script>") {
		t.Fatal("raw <script> payload was not HTML-escaped")
	}
	if !strings.Contains(html, "&lt;script&gt;alert(1)&lt;/script&gt;") || !strings.Contains(html, "&lt;script&gt;xss&lt;/script&gt;") {
		t.Fatal("expected escaped script text in rendered HTML")
	}
	// Verify skip-layer SVG path commands are valid orthogonal 7-coordinate paths.
	re := regexp.MustCompile(`data-from="m-top" data-to="m-bot"[^>]*d="([^"]+)"`)
	m := re.FindStringSubmatch(html)
	if len(m) != 2 {
		t.Fatalf("missing skip-layer edge m-top -> m-bot in HTML")
	}
	var sx, sy, y1, x, y2, tx, ty int
	if n, err := fmt.Sscanf(m[1], "M %d %d V %d H %d V %d H %d V %d", &sx, &sy, &y1, &x, &y2, &tx, &ty); err != nil || n != 7 {
		t.Fatalf("expected 7-part orthogonal skip route for m-top->m-bot, got %q (n=%d err=%v)", m[1], n, err)
	}
}

func TestDesignRender_LiveAndonArchitecture(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to resolve test file path")
	}
	repoRoot := filepath.Dir(filepath.Dir(thisFile))
	t.Chdir(repoRoot)

	outFile := filepath.Join(t.TempDir(), "andon-arch.html")
	_, stderr1, err := runRenderCLI(t, "design", "render", "--with-check", "--out", outFile)
	if err != nil {
		t.Fatalf("andon design render --with-check --out failed: %v\nstderr=%s", err, stderr1)
	}
	outBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	stdout2, stderr2, err := runRenderCLI(t, "design", "render", "--with-check")
	if err != nil {
		t.Fatalf("andon design render --with-check stdout failed: %v\nstderr=%s", err, stderr2)
	}
	if string(outBytes) != stdout2 {
		t.Fatal("live Andon architecture HTML differs between --out and stdout")
	}

	html := stdout2
	assertZeroExternalCDN(t, html)
	if !strings.Contains(html, `Check: PASS`) {
		t.Fatalf("expected Check: PASS on live Andon architecture")
	}
	for _, modID := range []string{
		"shared", "design", "github", "hook", "workspace",
		"task", "pipeline", "ui-tui", "cli", "main",
	} {
		if !strings.Contains(html, `id="module-`+modID+`"`) {
			t.Errorf("missing module %q in live Andon diagram", modID)
		}
	}
}

func makeSyntheticLargeRenderInput(numModules int) (*design.Architecture, design.CheckReport) {
	const numLayers = 5
	layers := make([]design.Layer, numLayers)
	for l := 0; l < numLayers; l++ {
		var deps []string
		for prev := 0; prev < l; prev++ {
			deps = append(deps, fmt.Sprintf("layer-%d", prev))
		}
		layers[l] = design.Layer{
			ID:                  fmt.Sprintf("layer-%d", l),
			Responsibility:      fmt.Sprintf("Layer %d responsibility", l),
			AllowedDependencies: deps,
		}
	}

	modsPerLayer := numModules / numLayers
	modules := make([]design.Module, numModules)
	var declared []design.DeclaredEdge
	var observed []design.ObservedEdge

	for m := 0; m < numModules; m++ {
		layerIdx := m / modsPerLayer
		if layerIdx >= numLayers {
			layerIdx = numLayers - 1
		}
		id := fmt.Sprintf("mod-%03d", m)
		var deps []string
		// Mix same-layer, adjacent-layer, and skip-layer edges (~900 edges for 200 modules).
		for d := 1; d <= 5 && m-d >= 0; d++ {
			target := m - d
			deps = append(deps, fmt.Sprintf("mod-%03d", target))
		}
		if layerIdx >= 2 {
			// Add a skip-layer dependency to layer-0 to exercise gutter routing.
			skipTarget := fmt.Sprintf("mod-%03d", m%modsPerLayer)
			hasSkip := false
			for _, existing := range deps {
				if existing == skipTarget {
					hasSkip = true
					break
				}
			}
			if !hasSkip {
				deps = append(deps, skipTarget)
			}
		}

		modPath := fmt.Sprintf("g%d/m%03d", layerIdx, m)
		modules[m] = design.Module{
			ID:                  id,
			Layer:               fmt.Sprintf("layer-%d", layerIdx),
			Path:                modPath,
			Responsibility:      fmt.Sprintf("Module %s responsibility", id),
			RequiredFiles:       []string{"f00.go"},
			AllowedDependencies: deps,
		}
		for _, dep := range deps {
			declared = append(declared, design.DeclaredEdge{Kind: "module", From: id, To: dep})
			observed = append(observed, design.ObservedEdge{
				From: id,
				To:   dep,
				File: fmt.Sprintf("source/%s/f00.go", modPath),
				Line: 4,
			})
		}
	}

	arch := &design.Architecture{
		SchemaVersion: 1,
		SourceRoot:    "source",
		Layers:        layers,
		Modules:       modules,
	}
	report := design.CheckReport{
		SchemaVersion: 1,
		DesignFile:    "design/architecture.yaml",
		DesignSHA256:  strings.Repeat("b", 64),
		Mode:          "check",
		Status:        "passed",
		ExitCode:      design.ExitPass,
		DeclaredEdges: declared,
		ObservedEdges: observed,
		Violations:    []design.Violation{},
	}
	return arch, report
}

func TestDesignRender_LargeGraphDeterministic(t *testing.T) {
	arch, report := makeSyntheticLargeRenderInput(60)
	var b1, b2 bytes.Buffer
	if err := design.RenderHTML(&b1, arch, report); err != nil {
		t.Fatalf("RenderHTML 1 failed: %v", err)
	}
	if err := design.RenderHTML(&b2, arch, report); err != nil {
		t.Fatalf("RenderHTML 2 failed: %v", err)
	}
	if b1.String() != b2.String() {
		t.Fatal("large graph RenderHTML output is not byte-for-byte deterministic")
	}
	assertZeroExternalCDN(t, b1.String())
}

func BenchmarkRenderHTMLLarge(b *testing.B) {
	arch, report := makeSyntheticLargeRenderInput(200)
	var buf bytes.Buffer
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		if err := design.RenderHTML(&buf, arch, report); err != nil {
			b.Fatalf("RenderHTML failed: %v", err)
		}
	}
}
