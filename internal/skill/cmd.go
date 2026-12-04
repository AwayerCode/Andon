package skill

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/AwayerCode/Andon/internal/shared"
)

// NewCommand creates the `andon skill` command tree.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "管理当前项目 .agents/skills/ 下的 5 个 andon-* 阶段 Skill",
	}
	cmd.AddCommand(newInstallCmd(), newUninstallCmd())
	return cmd
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func newInstallCmd() *cobra.Command {
	var (
		force  bool
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "将内嵌的 5 个 andon-* 阶段 Skill 释放到当前仓库 .agents/skills/",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			res, err := Install(repoRoot, force, dryRun)
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			if dryRun {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			for _, item := range res.Items {
				fmt.Fprintf(cmd.OutOrStdout(), "%-9s %s (%s)\n", item.Status, item.Name, item.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "强制覆盖已被人工修改的 andon-* Skill 文件")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "以 JSON 预览安装计划且不写磁盘")
	return cmd
}

func newUninstallCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "仅移除当前仓库 .agents/skills/ 下白名单 5 个 andon-* 目录并保留无关 Skill",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			repoRoot, err := shared.RepoRoot()
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			res, err := Uninstall(repoRoot, dryRun)
			if err != nil {
				return fmt.Errorf("[andon-skill] %w", err)
			}
			if dryRun {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			for _, item := range res.Items {
				fmt.Fprintf(cmd.OutOrStdout(), "%-9s %s (%s)\n", item.Status, item.Name, item.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "以 JSON 预览卸载计划且不删磁盘文件")
	return cmd
}
