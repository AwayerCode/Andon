package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// RunPreToolUse reads a PreToolUse JSON payload from in, evaluates the gate rules,
// and writes a single-line JSON Decision to out (emitting Antigravity's top-level
// decision object by default, or Claude Code's hookSpecificOutput envelope when the
// incoming payload uses Claude Code's PreToolUse schema).
// All read, parse, or unexpected runtime errors fail open and never return an error.
func RunPreToolUse(in io.Reader, out io.Writer, loadExemptLabels func() ExemptLabels) {
	decision := Allow()
	claudeFormat := false
	defer func() {
		if recover() != nil {
			decision = Allow()
		}
		writeDecision(out, decision, claudeFormat)
	}()

	if in != nil {
		raw, err := io.ReadAll(in)
		if err == nil {
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) > 0 {
				var payload Payload
				if err := json.Unmarshal(trimmed, &payload); err == nil {
					claudeFormat = payload.ClaudeFormat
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
		// In a child git worktree, `.git` is a regular file pointing at `<main>/.git/worktrees/<name>`.
		// Resolve the main repo's personal/gitignored `andon.yaml` without spawning git.
		if mainCfg := findMainWorktreeConfig(cur); mainCfg != "" {
			return LoadExemptLabelsFromFile(mainCfg)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return DefaultExemptLabels()
}

func findMainWorktreeConfig(dir string) string {
	gitEntry := filepath.Join(dir, ".git")
	info, err := os.Stat(gitEntry)
	if err != nil || info.IsDir() {
		return ""
	}
	raw, err := os.ReadFile(gitEntry)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return ""
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDir == "" {
		return ""
	}
	gitDir = filepath.FromSlash(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	// Expected layout: <mainRepo>/.git/worktrees/<name>
	worktreesDir := filepath.Dir(gitDir)
	if strings.EqualFold(filepath.Base(worktreesDir), "worktrees") {
		dotGit := filepath.Dir(worktreesDir)
		if strings.EqualFold(filepath.Base(dotGit), ".git") {
			candidate := filepath.Join(filepath.Dir(dotGit), "andon.yaml")
			if st, statErr := os.Stat(candidate); statErr == nil && !st.IsDir() {
				return candidate
			}
		}
	}
	return ""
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

type claudeHookSpecificOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
}

type claudeDecisionEnvelope struct {
	HookSpecificOutput claudeHookSpecificOutput `json:"hookSpecificOutput"`
}

func writeDecision(out io.Writer, d Decision, claudeFormat bool) {
	if out == nil {
		return
	}
	if claudeFormat {
		// In Claude Code PreToolUse hooks, returning an empty JSON object `{}` with exit 0
		// acts as a non-objection passthrough so Claude Code's own permission rules/prompts
		// still apply normally (whereas permissionDecision:"allow" would auto-approve).
		if d.Decision == "allow" || d.Decision == "" {
			_, _ = fmt.Fprintln(out, `{}`)
			return
		}
		perm := "deny"
		if d.Decision == "force_ask" {
			perm = "ask"
		}
		encoded, err := json.Marshal(claudeDecisionEnvelope{
			HookSpecificOutput: claudeHookSpecificOutput{
				HookEventName:            "PreToolUse",
				PermissionDecision:       perm,
				PermissionDecisionReason: d.Reason,
			},
		})
		if err != nil {
			_, _ = fmt.Fprintln(out, `{}`)
			return
		}
		_, _ = fmt.Fprintf(out, "%s\n", encoded)
		return
	}

	encoded, err := json.Marshal(d)
	if err != nil {
		_, _ = fmt.Fprintln(out, `{"decision":"allow"}`)
		return
	}
	_, _ = fmt.Fprintf(out, "%s\n", encoded)
}
