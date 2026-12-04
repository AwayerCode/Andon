package doctor

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

// NewCommand creates the `andon doctor` command.
func NewCommand() *cobra.Command {
	var jsonOut bool

	cmd := &cobra.Command{
		Use:          "doctor",
		Short:        "纯只读诊断开发环境与项目 Andon 接入健康度（支持 --json）",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := Run(cmd.Context(), DefaultDeps())
			if jsonOut {
				b, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return fmt.Errorf("[andon-doctor] %w", err)
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
			} else {
				fmt.Fprint(cmd.OutOrStdout(), report.FormatText())
			}

			if report.HasFailures() {
				return fmt.Errorf("[andon-doctor] 检测到 %d 项阻断问题", report.Summary.Fail)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOut, "json", false, "以结构化 JSON 格式输出诊断报告")
	return cmd
}
