package issue

import (
	"context"
	"fmt"
	"strconv"
	"sync"

	"github.com/AwayerCode/ReedHarness/internal/shared"
)

type ProjectMeta struct {
	ProjectID     string
	StatusFieldID string
	StatusOptions map[string]string
}

// LoadProjectMeta queries live GitHub Project metadata without writing any local cache file.
func LoadProjectMeta(ctx context.Context, cfg *shared.Config) (*ProjectMeta, error) {
	if !cfg.HasBoard() {
		return nil, fmt.Errorf("当前项目未配置 reed.yaml.board，无法查询看板元数据")
	}
	type projectView struct {
		ID string `json:"id"`
	}
	type fieldOption struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	type fieldItem struct {
		ID      string        `json:"id"`
		Name    string        `json:"name"`
		Options []fieldOption `json:"options"`
	}
	type fieldListResp struct {
		Fields []fieldItem `json:"fields"`
	}

	projNum := strconv.Itoa(cfg.Board.ProjectNumber)
	var (
		proj     projectView
		fields   fieldListResp
		projErr  error
		fieldErr error
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		proj, projErr = shared.RunJSON[projectView](ctx, cfg.RepoRoot, "gh",
			"project", "view", projNum, "--owner", cfg.Board.Owner, "--format", "json")
	}()
	go func() {
		defer wg.Done()
		fields, fieldErr = shared.RunJSON[fieldListResp](ctx, cfg.RepoRoot, "gh",
			"project", "field-list", projNum, "--owner", cfg.Board.Owner, "--limit", "100", "--format", "json")
	}()
	wg.Wait()

	if projErr != nil {
		return nil, projErr
	}
	if fieldErr != nil {
		return nil, fieldErr
	}
	if proj.ID == "" {
		return nil, fmt.Errorf("Project #%d 响应缺少 project id", cfg.Board.ProjectNumber)
	}

	var statusField *fieldItem
	for i := range fields.Fields {
		if fields.Fields[i].Name == cfg.Board.StatusField {
			statusField = &fields.Fields[i]
			break
		}
	}
	if statusField == nil || len(statusField.Options) == 0 {
		return nil, fmt.Errorf("Project #%d 中找不到单选字段 %q", cfg.Board.ProjectNumber, cfg.Board.StatusField)
	}

	opts := make(map[string]string, len(statusField.Options))
	for _, o := range statusField.Options {
		opts[o.Name] = o.ID
	}
	return &ProjectMeta{
		ProjectID:     proj.ID,
		StatusFieldID: statusField.ID,
		StatusOptions: opts,
	}, nil
}

// AddAndSetStatus idempotently adds an issue URL to the configured Project and updates its status.
func AddAndSetStatus(ctx context.Context, cfg *shared.Config, issueURL, statusKey string, preloadedMeta *ProjectMeta) error {
	if !cfg.HasBoard() {
		return fmt.Errorf("当前项目未配置 reed.yaml.board，无法同步看板状态")
	}
	statusName, ok := cfg.Board.Statuses[statusKey]
	if !ok || statusName == "" {
		return fmt.Errorf("不支持的状态键: %q", statusKey)
	}
	meta := preloadedMeta
	if meta == nil {
		var err error
		meta, err = LoadProjectMeta(ctx, cfg)
		if err != nil {
			return err
		}
	}
	optionID, ok := meta.StatusOptions[statusName]
	if !ok {
		return fmt.Errorf("Project #%d 的 %q 字段缺少选项 %q", cfg.Board.ProjectNumber, cfg.Board.StatusField, statusName)
	}

	type addedItem struct {
		ID string `json:"id"`
	}
	added, err := shared.RunJSON[addedItem](ctx, cfg.RepoRoot, "gh",
		"project", "item-add", strconv.Itoa(cfg.Board.ProjectNumber),
		"--owner", cfg.Board.Owner, "--url", issueURL, "--format", "json")
	if err != nil {
		return err
	}
	if added.ID == "" {
		return fmt.Errorf("Project #%d item-add 响应缺少 item id", cfg.Board.ProjectNumber)
	}

	_, _, err = shared.RunCommand(ctx, cfg.RepoRoot, "gh",
		"project", "item-edit",
		"--project-id", meta.ProjectID,
		"--id", added.ID,
		"--field-id", meta.StatusFieldID,
		"--single-select-option-id", optionID)
	return err
}
