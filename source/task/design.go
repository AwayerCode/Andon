package task

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/AwayerCode/Andon/source/shared"
)

// DesignOptions configures `andon task design`.
type DesignOptions struct {
	IssueRef string
	OutPath  string
	JSONOut  bool
	DryRun   bool
	Stdout   io.Writer
	Stderr   io.Writer
}

type designPacketResult struct {
	issueNumber int
	title       string
	url         string
	labels      []string
	prompt      string
}

// BuildDesignPacket fetches live Issue metadata and returns the headless read-only Design task packet.
func BuildDesignPacket(ctx context.Context, cfg *shared.Config, issueNum int) (string, error) {
	res, err := prepareDesignPacket(ctx, cfg, issueNum)
	if err != nil {
		return "", err
	}
	return res.prompt, nil
}

func prepareDesignPacket(ctx context.Context, cfg *shared.Config, issueNum int) (designPacketResult, error) {
	var zero designPacketResult
	if cfg == nil {
		return zero, fmt.Errorf("[andon-task] config cannot be nil")
	}
	if issueNum <= 0 {
		return zero, fmt.Errorf("[andon-task] issue# must be a positive integer")
	}

	type issueData struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		URL    string `json:"url"`
		State  string `json:"state"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}

	iss, err := shared.RunJSON[issueData](ctx, cfg.RepoRoot, "gh",
		"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state,labels")
	if err != nil {
		return zero, fmt.Errorf("[andon-task] %w", err)
	}
	if strings.ToUpper(strings.TrimSpace(iss.State)) != "OPEN" {
		return zero, fmt.Errorf("[andon-task] Issue #%d state is %q; only OPEN issues can generate task packets", iss.Number, iss.State)
	}

	labels := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		if name := strings.TrimSpace(l.Name); name != "" {
			labels = append(labels, name)
		}
	}

	skillContent, err := shared.ReadRoleSkill(cfg.RepoRoot, "design")
	if err != nil {
		return zero, fmt.Errorf("[andon-task] %w", err)
	}

	labelsLine := "(none)"
	if len(labels) > 0 {
		labelsLine = strings.Join(labels, ", ")
	}
	bodyText := strings.TrimSpace(iss.Body)
	if bodyText == "" {
		bodyText = "(empty)"
	}

	prompt := strings.Join([]string{
		fmt.Sprintf("# Task: Design Issue #%d", iss.Number),
		"",
		fmt.Sprintf("- Target Issue: #%d (%s)", iss.Number, iss.URL),
		fmt.Sprintf("- Issue Title: %s", iss.Title),
		fmt.Sprintf("- Current Labels: %s", labelsLine),
		"- Before taking any action, read `AGENTS.md` at the repository root and inspect the current Issue snapshot inlined below (no need to re-run `gh issue view` at startup).",
		"- **Read-only workspace boundary**: Stay strictly read-only on repository files and git branches — never modify or create files inside the repository, never switch branches, and never open PRs or post PR reviews. Gather factual evidence directly from source code, tests, and config files.",
		fmt.Sprintf("- **Required outcome**: Converge the Issue into a self-contained four-section specification with a valid top-level YAML contract and write it back via `andon issue update %d --body-file <tmp-path>` (write temporary body files outside the repository such as under `/tmp`, or pipe via `--body-file -`).", iss.Number),
		fmt.Sprintf("- **Ambiguity / conflict escalation**: If requirements are ambiguous, underspecified, or contradict existing code or invariants, do not guess — leave a clear comment explaining the blocker and mark the stage as error via `gh issue edit %d --add-label stage::design::error --remove-label stage::design::running` (removing any conflicting `stage::design::*` label if present, while preserving `task::*`).", iss.Number),
		"",
		"## Current Issue Snapshot",
		"",
		bodyText,
		"",
		"---",
		"",
		skillContent,
		"",
	}, "\n")

	return designPacketResult{
		issueNumber: iss.Number,
		title:       iss.Title,
		url:         iss.URL,
		labels:      labels,
		prompt:      prompt,
	}, nil
}

// RunDesign fetches live Issue context and emits the headless read-only Design task packet.
func RunDesign(ctx context.Context, opts DesignOptions) error {
	outW := opts.Stdout
	if outW == nil {
		outW = os.Stdout
	}
	errW := opts.Stderr
	if errW == nil {
		errW = os.Stderr
	}
	cfg, err := shared.LoadConfig()
	if err != nil {
		return err
	}
	issueNum, err := shared.ParsePositiveInt(opts.IssueRef, "issue#")
	if err != nil {
		return fmt.Errorf("[andon-task] %w", err)
	}

	res, err := prepareDesignPacket(ctx, cfg, issueNum)
	if err != nil {
		return err
	}

	outPath := strings.TrimSpace(opts.OutPath)
	if opts.DryRun {
		payload := map[string]any{
			"dryRun":      true,
			"issue":       res.issueNumber,
			"title":       res.title,
			"url":         res.url,
			"labels":      res.labels,
			"promptBytes": len(res.prompt),
			"prompt":      res.prompt,
		}
		if outPath != "" {
			payload["outPath"] = outPath
		}
		return shared.WriteJSON(outW, payload)
	}

	if outPath != "" {
		if err := writePromptFile(outPath, res.prompt); err != nil {
			return fmt.Errorf("[andon-task] %w", err)
		}
	}

	if opts.JSONOut {
		payload := map[string]any{
			"issue":       res.issueNumber,
			"title":       res.title,
			"url":         res.url,
			"labels":      res.labels,
			"promptBytes": len(res.prompt),
		}
		if outPath != "" {
			payload["outPath"] = outPath
		} else {
			payload["prompt"] = res.prompt
		}
		return shared.WriteJSON(outW, payload)
	}

	if outPath != "" {
		fmt.Fprintf(errW, "[andon-task] Wrote design task packet for Issue #%d to %s (%d bytes)\n", res.issueNumber, outPath, len(res.prompt))
		return nil
	}

	fmt.Fprint(outW, res.prompt)
	return nil
}
