package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/hook"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	groupPipeline = "pipeline"
	groupSetup    = "setup"
	groupInternal = "internal"
)

// NewRootCommand constructs the root `andon` Cobra command tree.
func NewRootCommand() *cobra.Command {
	var showVersion bool

	root := &cobra.Command{
		Use:   "andon",
		Short: "Andon — stateless GitHub foundation CLI and automated verification gate for AI-native engineering pipelines",
		Example: strings.Trim(`
  andon auto
  andon status
  andon board
  andon loop implement --once
  andon issue create -t "feat: ..." -F issue.md
  andon pr create -t "feat: ..." -F pr.md`, "\n"),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if showVersion {
				fmt.Fprintln(cmd.OutOrStdout(), shared.BuildInfo().String())
				return nil
			}
			return cmd.Help()
		},
	}

	root.Flags().BoolVarP(&showVersion, "version", "v", false, "Print andon build version metadata")

	root.AddGroup(
		&cobra.Group{ID: groupPipeline, Title: "Pipeline Operations:"},
		&cobra.Group{ID: groupSetup, Title: "Onboarding & Maintenance:"},
		&cobra.Group{ID: groupInternal, Title: "Internal & Utilities:"},
	)

	addGrouped := func(groupID string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = groupID
			root.AddCommand(c)
		}
	}

	addGrouped(groupPipeline,
		NewAutoCommand(),
		NewStatusCommand(),
		NewBoardCommand(),
		NewLoopCommand(),
		NewDesignCommand(),
		NewIssueCommand(),
		NewPRCommand(),
		NewWorktreeCommand(),
	)
	addGrouped(groupSetup,
		NewInitCommand(),
		NewSetupCommand(),
		NewClearCommand(),
		NewDoctorCommand(),
		NewUpdateCommand(),
		NewSkillCommand(),
		newVersionCmd(),
	)
	addGrouped(groupInternal,
		newGuideCmd(),
		NewHookCommand(),
	)

	return root
}

type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string { return e.err.Error() }
func (e *exitCodeError) Unwrap() error { return e.err }

// ExitCodeOf returns an explicit non-zero CLI exit code carried by err, if any.
func ExitCodeOf(err error) (int, bool) {
	var target *exitCodeError
	if errors.As(err, &target) {
		return target.code, true
	}
	return 0, false
}

// Execute builds and runs the root `andon` command with the given context.
func Execute(ctx context.Context) error {
	if len(os.Args) == 3 && os.Args[1] == "hook" && os.Args[2] == "pre-tool-use" {
		hook.RunPreToolUse(os.Stdin, os.Stdout, nil)
		return nil
	}
	err := NewRootCommand().ExecuteContext(ctx)
	if err != nil {
		if code, ok := ExitCodeOf(err); ok && code != 1 {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(code)
		}
	}
	return err
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func newGuideCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "guide <design|implement|verify>",
		Short: "Print a stage skill specification (checks ANDON_SKILL_DIR, then .agents/skills/andon-<role>, then embedded SkillsFS)",
		Args:  cobra.ExactArgs(1),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) != 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return shared.ManagedSkillRoles, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := shared.RepoRoot()
			if err != nil {
				root = ""
			}
			text, err := shared.ReadRoleSkill(root, args[0])
			if err != nil {
				return fmt.Errorf("[andon-guide] %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), text)
			return nil
		},
	}
}

func newVersionCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print andon build version metadata (supports --json)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := shared.BuildInfo()
			if jsonOut {
				if err := writeJSON(cmd.OutOrStdout(), info); err != nil {
					return fmt.Errorf("[andon-version] %w", err)
				}
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), info.String())
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Output version metadata as JSON")
	return cmd
}

func isCharDevice(v any) bool {
	f, ok := v.(*os.File)
	if !ok || f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func isInteractiveTerminal(in io.Reader, out io.Writer) bool {
	return isCharDevice(in) && isCharDevice(out)
}
