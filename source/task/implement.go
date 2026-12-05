package task

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

func writePromptFile(outPath, prompt string) error {
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create output directory %s: %w", dir, err)
		}
	}
	if err := os.WriteFile(outPath, []byte(prompt), 0o644); err != nil {
		return fmt.Errorf("failed to write task packet file %s: %w", outPath, err)
	}
	return nil
}

// ImplementOptions configures `andon task implement`.
type ImplementOptions struct {
	IssueRef string
	OutPath  string
	JSONOut  bool
	DryRun   bool
	Stdout   io.Writer
	Stderr   io.Writer
}

type implementPacketResult struct {
	issueNumber       int
	title             string
	url               string
	exempt            bool
	statusSynced      bool
	statusSyncPlanned bool
	prompt            string
}

// BuildImplementPacket validates the Issue contract, optionally syncs the board to In Progress,
// and returns the headless implementation task packet.
func BuildImplementPacket(ctx context.Context, cfg *shared.Config, issueNum int, syncBoard bool) (string, error) {
	res, err := prepareImplementPacket(ctx, cfg, issueNum, syncBoard, io.Discard)
	if err != nil {
		return "", err
	}
	return res.prompt, nil
}

func prepareImplementPacket(ctx context.Context, cfg *shared.Config, issueNum int, syncBoard bool, errW io.Writer) (implementPacketResult, error) {
	var zero implementPacketResult
	if cfg == nil {
		return zero, fmt.Errorf("[andon-task] config cannot be nil")
	}
	if issueNum <= 0 {
		return zero, fmt.Errorf("[andon-task] issue# must be a positive integer")
	}
	if errW == nil {
		errW = io.Discard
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

	hasBoard := cfg.HasBoard()
	var (
		iss     issueData
		issErr  error
		meta    *github.ProjectMeta
		metaErr error
		wg      sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		iss, issErr = shared.RunJSON[issueData](ctx, cfg.RepoRoot, "gh",
			"issue", "view", strconv.Itoa(issueNum), "--json", "number,title,body,url,state,labels")
	}()
	if syncBoard && hasBoard {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta, metaErr = github.LoadProjectMeta(ctx, cfg)
		}()
	}
	wg.Wait()
	if issErr != nil {
		return zero, fmt.Errorf("[andon-task] %w", issErr)
	}
	if strings.ToUpper(strings.TrimSpace(iss.State)) != "OPEN" {
		return zero, fmt.Errorf("[andon-task] Issue #%d state is %q; only OPEN issues can generate task packets", iss.Number, iss.State)
	}

	labels := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		labels = append(labels, l.Name)
	}
	exempt := cfg.IsIssueExempt(labels)
	if !exempt {
		if _, err := shared.ValidateYAMLContract(iss.Body, cfg.Issue.RequiredKeys, "Issue"); err != nil {
			return zero, fmt.Errorf("[andon-task] Issue #%d: %w", iss.Number, err)
		}
	}

	skillContent, err := shared.ReadRoleSkill(cfg.RepoRoot, "implement")
	if err != nil {
		return zero, fmt.Errorf("[andon-task] %w", err)
	}

	prompt := strings.Join([]string{
		fmt.Sprintf("# Task: Implement Issue #%d", iss.Number),
		"",
		fmt.Sprintf("- Target Issue: #%d (%s)", iss.Number, iss.URL),
		fmt.Sprintf("- Issue Title: %s", iss.Title),
		"- Before taking any action, read `AGENTS.md` at the repository root and implement strictly against the authoritative Issue snapshot inlined below (only re-run `gh issue view` if the coordinator notifies you of an update; no need to re-fetch at startup).",
		"- If you are in a newly created isolated git worktree without prepared dependency directories, run `andon worktree setup` first to accelerate dependency setup.",
		"",
		"## Authoritative Issue Snapshot",
		"",
		strings.TrimSpace(iss.Body),
		"",
		"---",
		"",
		skillContent,
		"",
	}, "\n")

	statusSynced := false
	if syncBoard && hasBoard && !exempt {
		if metaErr != nil {
			fmt.Fprintf(errW, "[andon-task][warn] failed to fetch board metadata (continuing to generate task packet): %v\n", metaErr)
		} else if err := github.AddAndSetStatus(ctx, cfg, iss.URL, "in-progress", meta); err != nil {
			fmt.Fprintf(errW, "[andon-task][warn] failed to set Issue #%d to In Progress (continuing to generate task packet): %v\n", iss.Number, err)
		} else {
			statusSynced = true
			fmt.Fprintf(errW, "[andon-issue] Synced Issue #%d to Project #%d (%s)\n", iss.Number, cfg.Board.ProjectNumber, cfg.Board.Statuses["in-progress"])
		}
	}

	return implementPacketResult{
		issueNumber:       iss.Number,
		title:             iss.Title,
		url:               iss.URL,
		exempt:            exempt,
		statusSynced:      statusSynced,
		statusSyncPlanned: hasBoard && !exempt,
		prompt:            prompt,
	}, nil
}

// RunImplement validates the Issue contract, optionally syncs the board to In Progress,
// and emits the headless implementation task packet.
func RunImplement(ctx context.Context, opts ImplementOptions) error {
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

	res, err := prepareImplementPacket(ctx, cfg, issueNum, !opts.DryRun, errW)
	if err != nil {
		return err
	}

	outPath := strings.TrimSpace(opts.OutPath)
	if opts.DryRun {
		payload := map[string]any{
			"dryRun":            true,
			"issue":             res.issueNumber,
			"title":             res.title,
			"url":               res.url,
			"exempt":            res.exempt,
			"statusSyncPlanned": res.statusSyncPlanned,
			"promptBytes":       len(res.prompt),
			"prompt":            res.prompt,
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
			"issue":        res.issueNumber,
			"title":        res.title,
			"url":          res.url,
			"exempt":       res.exempt,
			"statusSynced": res.statusSynced,
			"promptBytes":  len(res.prompt),
		}
		if outPath != "" {
			payload["outPath"] = outPath
		} else {
			payload["prompt"] = res.prompt
		}
		return shared.WriteJSON(outW, payload)
	}

	if outPath != "" {
		fmt.Fprintf(errW, "[andon-task] Wrote implementation task packet for Issue #%d to %s (%d bytes)\n", res.issueNumber, outPath, len(res.prompt))
		return nil
	}

	fmt.Fprint(outW, res.prompt)
	return nil
}
