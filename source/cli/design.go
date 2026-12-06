package cli

import (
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
	cmd.AddCommand(newDesignCheckCmd())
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

func runDesignCheck(fileFlag string, fileChanged, designOnly bool) design.CheckReport {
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
