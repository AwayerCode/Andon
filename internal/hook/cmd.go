package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/shared"
)

// NewCommand creates the `andon hook` command tree.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hook",
		Short: "Editor and tool-call preflight guardrails (PreToolUse, etc.)",
	}
	cmd.AddCommand(newPreToolUseCmd())
	return cmd
}

func newPreToolUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:           "pre-tool-use",
		Short:         "Run Antigravity PreToolUse bypass prevention gate (fail-open; prints single-line JSON to stdout)",
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(_ *cobra.Command, _ []string) {
			RunPreToolUse(os.Stdin, os.Stdout, nil)
		},
	}
}

// RunPreToolUse reads a PreToolUse JSON payload from in, evaluates the gate rules,
// and writes a single-line JSON Decision to out. All read/parse errors fail open
// with {"decision":"allow"} and never return an error.
// When loadExemptLabels is nil, exempt labels are lazily loaded by walking upward
// from payload.Cwd (or os.Getwd) to find andon.yaml without spawning git.
func RunPreToolUse(in io.Reader, out io.Writer, loadExemptLabels func() ExemptLabels) {
	decision := Allow()

	if in != nil {
		raw, err := io.ReadAll(in)
		if err == nil {
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) > 0 {
				var payload Payload
				if err := json.Unmarshal(trimmed, &payload); err == nil {
					loader := loadExemptLabels
					if loader == nil {
						loader = func() ExemptLabels {
							return LoadExemptLabelsFromWorkdir(payload.Cwd)
						}
					}
					decision = Evaluate(payload, loader)
				}
			}
		}
	}

	writeDecision(out, decision)
}

// LoadExemptLabelsFromWorkdir locates andon.yaml by walking upward from startDir
// (falling back to os.Getwd() when startDir is empty) without invoking git rev-parse.
// On any error or when no andon.yaml is found, it falls back to DefaultExemptLabels().
func LoadExemptLabelsFromWorkdir(startDir string) ExemptLabels {
	dir := strings.TrimSpace(startDir)
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return DefaultExemptLabels()
		}
		dir = wd
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return DefaultExemptLabels()
	}
	for cur := absDir; ; {
		candidate := filepath.Join(cur, "andon.yaml")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return LoadExemptLabelsFromFile(candidate)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return DefaultExemptLabels()
}

// LoadExemptLabelsFromFile loads exempt labels from an explicit andon.yaml path
// using shared.LoadConfigFromFile. On any error it falls back to DefaultExemptLabels().
func LoadExemptLabelsFromFile(configPath string) ExemptLabels {
	cfg, err := shared.LoadConfigFromFile("", configPath)
	if err != nil {
		return DefaultExemptLabels()
	}
	return ExemptLabels{
		Issue: cfg.Issue.ExemptLabels,
		PR:    cfg.PR.ExemptLabels,
	}
}

func writeDecision(out io.Writer, d Decision) {
	if out == nil {
		return
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		_, _ = fmt.Fprintln(out, `{"decision":"allow"}`)
		return
	}
	_, _ = fmt.Fprintf(out, "%s\n", encoded)
}
