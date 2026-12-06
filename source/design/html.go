package design

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"path/filepath"
	"strings"
	"sync"
)

// makeDiagram assembles the ordered layout and its routed dependencies.
func makeDiagram(d *Architecture, r CheckReport) diagramView {
	layout := layoutDiagram(d, r)
	layout.View.Edges = routeDiagram(d, layout)
	return layout.View
}

// RenderHTML writes a deterministic, self-contained, interactive single-file HTML diagram for d and r.
func RenderHTML(w io.Writer, d *Architecture, r CheckReport) error {
	if d == nil {
		return fmt.Errorf("cannot render nil architecture")
	}
	return getPageTemplate().Execute(w, makeDiagram(d, r))
}

// PrepareRender validates the architecture YAML file and optionally runs live Go source checks.
// It returns a non-nil error if the YAML specification itself is invalid or if source checks are uncheckable.
// When withCheck is true and the YAML is valid, implementation violations are returned inside CheckReport
// with a nil error so callers can render the violation overlay.
func PrepareRender(repoRoot, filePath string, withCheck bool) (*Architecture, CheckReport, error) {
	if filePath == "" {
		filePath = DefaultArchitectureFile
	}

	if !withCheck {
		data, err := readDesignFileStandalone(filePath)
		if err != nil {
			r := newCheckReport("design-only", filepath.ToSlash(filePath), nil)
			r.markUncheckable("design.uncheckable", filePath, err.Error())
			return nil, r, err
		}
		r := newCheckReport("design-only", filepath.ToSlash(filePath), data)
		arch := parseDesignBytes(data, &r)
		if arch == nil || r.ExitCode != ExitPass {
			return nil, r, fmt.Errorf("invalid architecture design %s (%d violation(s))", r.DesignFile, len(r.Violations))
		}
		return arch, r, nil
	}

	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		r := newCheckReport("check", filepath.ToSlash(filePath), nil)
		r.markUncheckable("design.uncheckable", repoRoot, err.Error())
		return nil, r, err
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		r := newCheckReport("check", filepath.ToSlash(filePath), nil)
		r.markUncheckable("design.uncheckable", repoRoot, err.Error())
		return nil, r, err
	}
	relFile, err := resolveRelativeWithinRoot(absRoot, evalRoot, filePath)
	if err != nil {
		r := newCheckReport("check", filepath.ToSlash(filePath), nil)
		r.markUncheckable("design.uncheckable", filePath, err.Error())
		return nil, r, err
	}
	data, err := readDesignFileInRoot(evalRoot, relFile)
	if err != nil {
		r := newCheckReport("check", relFile, nil)
		r.markUncheckable("design.uncheckable", relFile, err.Error())
		return nil, r, err
	}

	r := newCheckReport("check", relFile, data)
	arch := parseDesignBytes(data, &r)
	if arch == nil || len(r.Violations) > 0 {
		return nil, r, fmt.Errorf("invalid architecture design %s (%d violation(s))", r.DesignFile, len(r.Violations))
	}

	sourceOK, err := checkRequiredPaths(evalRoot, arch, &r)
	if err != nil {
		r.markUncheckable("implementation.uncheckable", relFile, err.Error())
		return nil, r, err
	}
	if sourceOK {
		if err := (GoScanner{}).Scan(evalRoot, arch, &r); err != nil {
			r.markUncheckable("implementation.uncheckable", relFile, err.Error())
			return nil, r, err
		}
	}

	return arch, r, nil
}

func formatViolationLocation(v Violation) string {
	if v.Location != "" {
		return v.Location
	}
	if v.File != "" {
		if v.Line > 0 {
			return fmt.Sprintf("%s:%d", v.File, v.Line)
		}
		return v.File
	}
	return ""
}

//go:embed architecture.html.tmpl
var pageSource string

var (
	pageOnce sync.Once
	pageTmpl *template.Template
)

func getPageTemplate() *template.Template {
	pageOnce.Do(func() {
		pageTmpl = template.Must(template.New("architecture").Funcs(template.FuncMap{
			"add":   func(a, b int) int { return a + b },
			"lineY": func(y, i int) int { return y + 28 + i*23 },
			"join":  strings.Join,
			"locOf": formatViolationLocation,
		}).Parse(pageSource))
	})
	return pageTmpl
}
