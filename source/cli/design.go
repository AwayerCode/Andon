package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/design"
	"github.com/AwayerCode/Andon/source/shared"
)

// NewDesignCommand creates the `andon design` command tree.
func NewDesignCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "design",
		Short: "Validate declarative architecture specs and Go package dependencies",
	}
	cmd.AddCommand(newDesignCheckCmd(), newDesignRenderCmd())
	return cmd
}

func newDesignCheckCmd() *cobra.Command {
	var (
		fileFlag   string
		designOnly bool
		jsonOut    bool
	)

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Validate design/architecture.yaml and verify Go source dependencies (exit 0=pass, 1=violation, 2=uncheckable)",
		Example: `  andon design check
  andon design check --design-only
  andon design check --file design/architecture.yaml --json`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fileChanged := cmd.Flags().Changed("file")
			report := runDesignCheck(fileFlag, fileChanged, designOnly)

			out := cmd.OutOrStdout()
			if jsonOut {
				if err := writeJSON(out, report); err != nil {
					return fmt.Errorf("[andon-design] %w", err)
				}
			} else {
				fmt.Fprint(out, report.FormatTextWithColor(shouldUseColor(out)))
			}

			if report.ExitCode != design.ExitPass {
				return &exitCodeError{
					code: report.ExitCode,
					err:  fmt.Errorf("[andon-design] %s (%d violation(s))", report.Status, len(report.Violations)),
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&fileFlag, "file", design.DefaultArchitectureFile, "Path to architecture YAML specification")
	cmd.Flags().BoolVar(&designOnly, "design-only", false, "Validate architecture YAML schema and rules without scanning source files")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output structured JSON report")
	return cmd
}

func newDesignRenderCmd() *cobra.Command {
	var (
		fileFlag  string
		outPath   string
		withCheck bool
	)

	cmd := &cobra.Command{
		Use:   "render",
		Short: "Render a deterministic, self-contained interactive HTML architecture diagram",
		Example: `  andon design render > architecture.html
  andon design render --out /tmp/andon-arch.html
  andon design render --with-check --out /tmp/andon-arch.html`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			targetFile := resolveDesignFilePath(fileFlag, cmd.Flags().Changed("file"))

			var (
				arch    *design.Architecture
				report  design.CheckReport
				prepErr error
			)
			if withCheck {
				absFile, err := filepath.Abs(targetFile)
				if err != nil {
					arch, report, prepErr = design.PrepareRender(".", targetFile, true)
				} else {
					repoRoot := resolveDesignRepoRoot(absFile)
					arch, report, prepErr = design.PrepareRender(repoRoot, absFile, true)
				}
			} else {
				arch, report, prepErr = design.PrepareRender("", targetFile, false)
			}

			if prepErr != nil {
				errOut := cmd.ErrOrStderr()
				fmt.Fprint(errOut, report.FormatTextWithColor(shouldUseColor(errOut)))
				code := report.ExitCode
				if code == design.ExitPass {
					code = design.ExitViolation
				}
				return &exitCodeError{
					code: code,
					err:  fmt.Errorf("[andon-design] %w", prepErr),
				}
			}

			var buf bytes.Buffer
			if err := design.RenderHTML(&buf, arch, report); err != nil {
				return fmt.Errorf("[andon-design] %w", err)
			}

			if outPath == "" {
				if _, err := buf.WriteTo(cmd.OutOrStdout()); err != nil {
					return fmt.Errorf("[andon-design] %w", err)
				}
				return nil
			}

			if err := writeFileAtomically(outPath, buf.Bytes()); err != nil {
				return fmt.Errorf("[andon-design] %w", err)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&fileFlag, "file", design.DefaultArchitectureFile, "Path to architecture YAML specification")
	cmd.Flags().StringVar(&outPath, "out", "", "Write rendered HTML atomically to this file path instead of stdout")
	cmd.Flags().BoolVar(&withCheck, "with-check", false, "Overlay live Go source check results onto rendered edges and module panels")
	return cmd
}

func resolveDesignFilePath(fileFlag string, fileChanged bool) string {
	targetFile := fileFlag
	if !fileChanged && !filepath.IsAbs(fileFlag) {
		if _, err := os.Lstat(fileFlag); os.IsNotExist(err) {
			if gitRoot, gitErr := shared.RepoRoot(); gitErr == nil && gitRoot != "" {
				candidate := filepath.Join(gitRoot, fileFlag)
				if _, cErr := os.Lstat(candidate); cErr == nil {
					targetFile = candidate
				}
			}
		}
	}
	return targetFile
}

func writeFileAtomically(outPath string, data []byte) error {
	if info, err := os.Stat(outPath); err == nil && info.IsDir() {
		return fmt.Errorf("output path is a directory: %s", outPath)
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".andon-design-render-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func runDesignCheck(fileFlag string, fileChanged, designOnly bool) design.CheckReport {
	targetFile := resolveDesignFilePath(fileFlag, fileChanged)

	if designOnly {
		return design.ValidateDesign(targetFile)
	}

	absFile, err := filepath.Abs(targetFile)
	if err != nil {
		return design.CheckImplementation(".", targetFile)
	}
	repoRoot := resolveDesignRepoRoot(absFile)
	return design.CheckImplementation(repoRoot, absFile)
}

func resolveDesignRepoRoot(absFile string) string {
	if cwd, err := os.Getwd(); err == nil {
		if isWithinOrSame(cwd, absFile) {
			if _, modErr := os.Lstat(filepath.Join(cwd, "go.mod")); modErr == nil {
				return cwd
			}
			if filepath.Base(filepath.Dir(absFile)) == "design" && filepath.Dir(filepath.Dir(absFile)) == cwd {
				return cwd
			}
		}
	}

	if gitRoot, err := shared.RepoRoot(); err == nil && gitRoot != "" {
		if isWithinOrSame(gitRoot, absFile) {
			return gitRoot
		}
	}

	for dir := filepath.Dir(absFile); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}

	if filepath.Base(filepath.Dir(absFile)) == "design" {
		return filepath.Dir(filepath.Dir(absFile))
	}
	return filepath.Dir(absFile)
}

func isWithinOrSame(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
