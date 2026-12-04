package cli

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/source/hook"
)

// NewHookCommand creates the `andon hook` command tree.
func NewHookCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hook",
		Short: "Editor and tool-call preflight guardrails (PreToolUse, etc.)",
	}
	cmd.AddCommand(newHookPreToolUseCmd())
	return cmd
}

func newHookPreToolUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:           "pre-tool-use",
		Short:         "Run Antigravity PreToolUse bypass prevention gate (fail-open; prints single-line JSON to stdout)",
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(_ *cobra.Command, _ []string) {
			hook.RunPreToolUse(os.Stdin, os.Stdout, nil)
		},
	}
}
