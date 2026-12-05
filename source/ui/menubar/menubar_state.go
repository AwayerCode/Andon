package menubar

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AwayerCode/Andon/source/pipeline"
)

// Action identifies an operator control triggered from the macOS menu bar.
type Action string

const (
	ActionOn      Action = "on"
	ActionPause   Action = "pause"
	ActionOff     Action = "off"
	ActionRefresh Action = "refresh"
)

// WorkerState captures the low-frequency summary of one active worker for menu bar display.
// High-frequency TaskLogs / worker output are intentionally excluded from IPC payloads.
type WorkerState struct {
	IssueNumber int               `json:"issueNumber"`
	IssueTitle  string            `json:"issueTitle,omitempty"`
	Stage       pipeline.StageID  `json:"stage"`
	WorkKind    pipeline.WorkKind `json:"workKind,omitempty"`
	StartedAt   time.Time         `json:"startedAt,omitempty"`
}

// BlockedItem captures a blocked or inconsistent issue entry for menu bar alerts.
type BlockedItem struct {
	IssueNumber int    `json:"issueNumber"`
	Title       string `json:"title,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// StageCount holds the ordered task count for a single pipeline column.
type StageCount struct {
	ID    pipeline.StageID `json:"id"`
	Title string           `json:"title"`
	Count int              `json:"count"`
}

// ProjectState is the serialized live status snapshot published by one `andon auto` process.
type ProjectState struct {
	ProjectID     string                 `json:"projectId"`
	RepoName      string                 `json:"repoName"`
	RepoRoot      string                 `json:"repoRoot"`
	PID           int                    `json:"pid"`
	PipelineState pipeline.PipelineState `json:"pipelineState"`
	DevBranch     string                 `json:"devBranch,omitempty"`
	Active        []WorkerState          `json:"active,omitempty"`
	StageCounts   []StageCount           `json:"stageCounts,omitempty"`
	BlockedCount  int                    `json:"blockedCount"`
	BlockedItems  []BlockedItem          `json:"blockedItems,omitempty"`
	StatusNote    string                 `json:"statusNote,omitempty"`
	LastErr       string                 `json:"lastErr,omitempty"`
	UpdatedAt     time.Time              `json:"updatedAt"`
}

// StageCount returns the projected task count for stage id, or 0 if not present.
func (p ProjectState) StageCount(id pipeline.StageID) int {
	for _, sc := range p.StageCounts {
		if sc.ID == id {
			return sc.Count
		}
	}
	return 0
}

// ProjectMeta carries process identity and low-frequency status metadata alongside
// an immutable pipeline.Snapshot when projecting ProjectState.
type ProjectMeta struct {
	ProjectID  string
	RepoName   string
	RepoRoot   string
	PID        int
	DevBranch  string
	StatusNote string
	LastErr    string
	StartedAt  map[int]time.Time
	Now        time.Time
}

// ProjectSnapshot projects an immutable pipeline.Snapshot into a serializable ProjectState
// suitable for menu bar rendering and Unix-socket IPC. It consumes Snapshot data only and
// never accesses TaskLogs or high-frequency worker output.
func ProjectSnapshot(snap pipeline.Snapshot, meta ProjectMeta) ProjectState {
	repoRoot := strings.TrimSpace(meta.RepoRoot)
	if repoRoot == "" {
		repoRoot = strings.TrimSpace(snap.RepoRoot)
	}
	if repoRoot == "" {
		repoRoot = "andon"
	}

	repoName := strings.TrimSpace(meta.RepoName)
	if repoName == "" {
		repoName = filepath.Base(repoRoot)
	}
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = "Andon"
	}

	pid := meta.PID
	if pid <= 0 {
		pid = os.Getpid()
	}

	projectID := strings.TrimSpace(meta.ProjectID)
	if projectID == "" {
		projectID = fmt.Sprintf("%s#%d", repoRoot, pid)
	}

	devBranch := strings.TrimSpace(meta.DevBranch)
	if devBranch == "" {
		devBranch = strings.TrimSpace(snap.TargetBranch)
	}

	pState := snap.Pipeline
	if !pState.Valid() {
		pState = pipeline.PipelineOff
	}

	updatedAt := meta.Now
	if updatedAt.IsZero() {
		updatedAt = snap.RefreshedAt
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now()
	}

	cols := snapshotColumns(snap)
	stageCounts := make([]StageCount, len(cols))
	stageIdx := make(map[pipeline.StageID]int, len(cols))
	for i, c := range cols {
		stageCounts[i] = StageCount{
			ID:    c.ID,
			Title: columnDisplayTitle(c),
		}
		if _, exists := stageIdx[c.ID]; !exists {
			stageIdx[c.ID] = i
		}
	}

	resolveIdx := func(stage pipeline.StageID) int {
		if idx, ok := stageIdx[stage]; ok {
			return idx
		}
		return 0
	}

	st := ProjectState{
		ProjectID:     projectID,
		RepoName:      repoName,
		RepoRoot:      repoRoot,
		PID:           pid,
		PipelineState: pState,
		DevBranch:     devBranch,
		StageCounts:   stageCounts,
		StatusNote:    meta.StatusNote,
		LastErr:       meta.LastErr,
		UpdatedAt:     updatedAt,
	}

	for _, t := range snap.Tasks {
		if t.SchedulerStatus == pipeline.SchedulerRunning {
			var started time.Time
			if meta.StartedAt != nil {
				started = meta.StartedAt[t.IssueNumber]
			}
			idx := resolveIdx(t.Stage)
			col := st.StageCounts[idx].ID
			st.Active = append(st.Active, WorkerState{
				IssueNumber: t.IssueNumber,
				IssueTitle:  t.IssueTitle,
				Stage:       col,
				WorkKind:    t.WorkKind,
				StartedAt:   started,
			})
			st.StageCounts[idx].Count++
			continue
		}

		if t.State == pipeline.StateBlocked || t.PendingAction == pipeline.PendingActionBlock || !t.IsConsistent() {
			reason := strings.TrimSpace(t.BlockReason)
			if reason == "" {
				reason = strings.TrimSpace(t.Detail)
			}
			st.BlockedItems = append(st.BlockedItems, BlockedItem{
				IssueNumber: t.IssueNumber,
				Title:       t.IssueTitle,
				Reason:      reason,
			})
			continue
		}

		if t.State == pipeline.StateDone || t.Stage == pipeline.StageDone {
			if doneIdx, ok := stageIdx[pipeline.StageDone]; ok {
				st.StageCounts[doneIdx].Count++
			} else {
				st.StageCounts[resolveIdx(t.Stage)].Count++
			}
			continue
		}

		st.StageCounts[resolveIdx(t.Stage)].Count++
	}

	sort.Slice(st.Active, func(i, j int) bool {
		return st.Active[i].IssueNumber < st.Active[j].IssueNumber
	})
	sort.Slice(st.BlockedItems, func(i, j int) bool {
		return st.BlockedItems[i].IssueNumber < st.BlockedItems[j].IssueNumber
	})
	st.BlockedCount = len(st.BlockedItems)
	return st
}

func snapshotColumns(snap pipeline.Snapshot) []pipeline.ColumnSpec {
	if len(snap.Columns) > 0 {
		return snap.Columns
	}
	return pipeline.DefaultPipeline().Columns()
}

func columnDisplayTitle(c pipeline.ColumnSpec) string {
	if title := strings.TrimSpace(c.Title); title != "" {
		return title
	}
	if title := c.ID.Title(); title != "" {
		return title
	}
	return string(c.ID)
}

func resolveSnapshotStage(cols []pipeline.ColumnSpec, stage pipeline.StageID) pipeline.StageID {
	for _, c := range cols {
		if c.ID == stage {
			return c.ID
		}
	}
	if len(cols) > 0 {
		return cols[0].ID
	}
	return stage
}

// Aggregate holds deterministically sorted project states and roll-up counters.
type Aggregate struct {
	Projects     []ProjectState
	TotalActive  int
	StageTotals  []StageCount
	TotalBlocked int
	AnyOn        bool
	AnyPause     bool
	AnyErr       bool
}

// StageTotal returns the aggregated count across all projects for stage id, or 0 if not present.
func (a Aggregate) StageTotal(id pipeline.StageID) int {
	for _, sc := range a.StageTotals {
		if sc.ID == id {
			return sc.Count
		}
	}
	return 0
}

// ItemKind classifies items in the platform-agnostic dropdown menu specification.
type ItemKind int

const (
	ItemHeader ItemKind = iota
	ItemInfo
	ItemAction
	ItemSubmenu
	ItemSeparator
)

// MenuItem describes one row (or submenu) in the menu bar dropdown.
type MenuItem struct {
	Kind     ItemKind
	Title    string
	Enabled  bool
	Checked  bool
	TargetID string // ProjectID for per-project controls; empty for global All-* controls
	Action   Action
	Subitems []MenuItem
}

// MenuSpec is the complete rendered state for the menu bar icon title and dropdown menu.
type MenuSpec struct {
	Title string
	Items []MenuItem
}

// AggregateProjects sorts projects deterministically and computes global totals.
func AggregateProjects(projects map[string]ProjectState) Aggregate {
	list := make([]ProjectState, 0, len(projects))
	for _, p := range projects {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		ni := strings.ToLower(list[i].RepoName)
		nj := strings.ToLower(list[j].RepoName)
		if ni != nj {
			return ni < nj
		}
		if list[i].RepoRoot != list[j].RepoRoot {
			return list[i].RepoRoot < list[j].RepoRoot
		}
		if list[i].PID != list[j].PID {
			return list[i].PID < list[j].PID
		}
		return list[i].ProjectID < list[j].ProjectID
	})

	agg := Aggregate{Projects: list}
	stageTotalsIdx := make(map[pipeline.StageID]int)
	for _, p := range list {
		agg.TotalActive += len(p.Active)
		for _, sc := range p.StageCounts {
			if idx, ok := stageTotalsIdx[sc.ID]; ok {
				agg.StageTotals[idx].Count += sc.Count
				if agg.StageTotals[idx].Title == "" && sc.Title != "" {
					agg.StageTotals[idx].Title = sc.Title
				}
			} else {
				title := strings.TrimSpace(sc.Title)
				if title == "" {
					title = sc.ID.Title()
				}
				if title == "" {
					title = string(sc.ID)
				}
				stageTotalsIdx[sc.ID] = len(agg.StageTotals)
				agg.StageTotals = append(agg.StageTotals, StageCount{
					ID:    sc.ID,
					Title: title,
					Count: sc.Count,
				})
			}
		}
		agg.TotalBlocked += p.BlockedCount
		if p.PipelineState == pipeline.PipelineOn {
			agg.AnyOn = true
		}
		if p.PipelineState == pipeline.PipelinePause {
			agg.AnyPause = true
		}
		if p.LastErr != "" {
			agg.AnyErr = true
		}
	}
	return agg
}

// FormatTitle formats a notch-safe compact status string for the macOS top menu bar.
func FormatTitle(agg Aggregate) string {
	pendingVerify := agg.StageTotal(pipeline.StageVerify)
	if len(agg.Projects) > 0 {
		pendingVerify = 0
		for _, p := range agg.Projects {
			activeVerify := 0
			for _, w := range p.Active {
				if w.Stage == pipeline.StageVerify {
					activeVerify++
				}
			}
			if rem := p.StageCount(pipeline.StageVerify) - activeVerify; rem > 0 {
				pendingVerify += rem
			}
		}
	}

	// Prioritize blocked/failed alert visibility across any connected project.
	if agg.TotalBlocked > 0 || agg.AnyErr {
		var parts []string
		if agg.TotalBlocked > 0 {
			parts = append(parts, fmt.Sprintf("%d!", agg.TotalBlocked))
		} else {
			parts = append(parts, "!")
		}
		if agg.TotalActive > 0 {
			parts = append(parts, fmt.Sprintf("%d▶", agg.TotalActive))
		} else if pendingVerify > 0 && (agg.AnyOn || agg.AnyPause) {
			parts = append(parts, fmt.Sprintf("%d◎", pendingVerify))
		}
		return "● " + strings.Join(parts, " ")
	}

	if agg.TotalActive > 0 {
		if pendingVerify > 0 {
			return fmt.Sprintf("● %d▶ %d◎", agg.TotalActive, pendingVerify)
		}
		return fmt.Sprintf("● %d▶", agg.TotalActive)
	}

	if (agg.AnyOn || agg.AnyPause) && pendingVerify > 0 {
		return fmt.Sprintf("● %d◎", pendingVerify)
	}

	// All idle / OFF.
	return "◎"
}

// BuildMenuSpec constructs the single- or multi-project dropdown menu layout.
func BuildMenuSpec(agg Aggregate, now time.Time) MenuSpec {
	spec := MenuSpec{
		Title: FormatTitle(agg),
	}
	if len(agg.Projects) == 0 {
		spec.Items = []MenuItem{
			{Kind: ItemHeader, Title: "Andon (no active projects)", Enabled: false},
		}
		return spec
	}

	if len(agg.Projects) == 1 {
		p := agg.Projects[0]
		spec.Items = append(spec.Items,
			MenuItem{
				Kind:    ItemHeader,
				Title:   formatProjectHeaderTitle("", p, p.RepoName),
				Enabled: false,
			},
			MenuItem{Kind: ItemSeparator},
			MenuItem{
				Kind:     ItemAction,
				Title:    "Switch ON",
				Enabled:  true,
				Checked:  p.PipelineState == pipeline.PipelineOn,
				TargetID: p.ProjectID,
				Action:   ActionOn,
			},
			MenuItem{
				Kind:     ItemAction,
				Title:    "Switch PAUSE",
				Enabled:  true,
				Checked:  p.PipelineState == pipeline.PipelinePause,
				TargetID: p.ProjectID,
				Action:   ActionPause,
			},
			MenuItem{
				Kind:     ItemAction,
				Title:    "Switch OFF",
				Enabled:  true,
				Checked:  p.PipelineState == pipeline.PipelineOff,
				TargetID: p.ProjectID,
				Action:   ActionOff,
			},
			MenuItem{
				Kind:     ItemAction,
				Title:    "Refresh Now",
				Enabled:  true,
				TargetID: p.ProjectID,
				Action:   ActionRefresh,
			},
			MenuItem{Kind: ItemSeparator},
		)
		spec.Items = append(spec.Items, buildProjectStatusItems(p, "", now)...)
		return spec
	}

	// Multi-project layout (2+ projects).
	nameCounts := make(map[string]int, len(agg.Projects))
	for _, p := range agg.Projects {
		nameCounts[p.RepoName]++
	}

	spec.Items = append(spec.Items,
		MenuItem{
			Kind:    ItemHeader,
			Title:   fmt.Sprintf("Andon (%d projects)", len(agg.Projects)),
			Enabled: false,
		},
		MenuItem{Kind: ItemSeparator},
	)

	for _, p := range agg.Projects {
		displayName := p.RepoName
		if nameCounts[p.RepoName] > 1 && p.PID > 0 {
			displayName = fmt.Sprintf("%s (pid %d)", p.RepoName, p.PID)
		}
		indicator := projectIndicator(p)
		spec.Items = append(spec.Items, MenuItem{
			Kind:    ItemInfo,
			Title:   formatProjectHeaderTitle(indicator, p, displayName),
			Enabled: false,
		})
		spec.Items = append(spec.Items, buildProjectStatusItems(p, "  ", now)...)
		spec.Items = append(spec.Items, MenuItem{
			Kind:    ItemSubmenu,
			Title:   "  Control",
			Enabled: true,
			Subitems: []MenuItem{
				{
					Kind:     ItemAction,
					Title:    "ON",
					Enabled:  true,
					Checked:  p.PipelineState == pipeline.PipelineOn,
					TargetID: p.ProjectID,
					Action:   ActionOn,
				},
				{
					Kind:     ItemAction,
					Title:    "PAUSE",
					Enabled:  true,
					Checked:  p.PipelineState == pipeline.PipelinePause,
					TargetID: p.ProjectID,
					Action:   ActionPause,
				},
				{
					Kind:     ItemAction,
					Title:    "OFF",
					Enabled:  true,
					Checked:  p.PipelineState == pipeline.PipelineOff,
					TargetID: p.ProjectID,
					Action:   ActionOff,
				},
				{Kind: ItemSeparator},
				{
					Kind:     ItemAction,
					Title:    "Refresh",
					Enabled:  true,
					TargetID: p.ProjectID,
					Action:   ActionRefresh,
				},
			},
		})
		spec.Items = append(spec.Items, MenuItem{Kind: ItemSeparator})
	}

	spec.Items = append(spec.Items,
		MenuItem{
			Kind:    ItemAction,
			Title:   "All ON",
			Enabled: true,
			Action:  ActionOn,
		},
		MenuItem{
			Kind:    ItemAction,
			Title:   "All PAUSE",
			Enabled: true,
			Action:  ActionPause,
		},
		MenuItem{
			Kind:    ItemAction,
			Title:   "All OFF",
			Enabled: true,
			Action:  ActionOff,
		},
		MenuItem{
			Kind:    ItemAction,
			Title:   "Refresh All",
			Enabled: true,
			Action:  ActionRefresh,
		},
	)

	return spec
}

func projectIndicator(p ProjectState) string {
	if p.BlockedCount > 0 || p.LastErr != "" || len(p.Active) > 0 || p.PipelineState == pipeline.PipelineOn || p.PipelineState == pipeline.PipelinePause {
		return "●"
	}
	return "◎"
}

func formatProjectHeaderTitle(prefix string, p ProjectState, repoName string) string {
	name := repoName
	if name == "" {
		name = "Andon"
	}
	stateLabel := strings.ToUpper(string(p.PipelineState))
	if stateLabel == "" {
		stateLabel = "OFF"
	}
	header := fmt.Sprintf("%s [%s]", name, stateLabel)
	if p.DevBranch != "" {
		header += " · " + p.DevBranch
	}
	if prefix != "" {
		return prefix + " " + header
	}
	return header
}

func buildProjectStatusItems(p ProjectState, indent string, now time.Time) []MenuItem {
	var items []MenuItem
	stageTitleFor := func(id pipeline.StageID) string {
		for _, sc := range p.StageCounts {
			if sc.ID == id && strings.TrimSpace(sc.Title) != "" {
				return sc.Title
			}
		}
		if title := id.Title(); title != "" {
			return title
		}
		return string(id)
	}
	for _, w := range p.Active {
		stageLabel := stageTitleFor(w.Stage)
		line := fmt.Sprintf("%s#%d %s", indent, w.IssueNumber, stageLabel)
		if !w.StartedAt.IsZero() {
			line += " " + formatElapsedMMSS(now, w.StartedAt)
		}
		if title := truncateMenuText(w.IssueTitle, 44); title != "" {
			line += " · " + title
		}
		items = append(items, MenuItem{
			Kind:    ItemInfo,
			Title:   line,
			Enabled: false,
		})
	}
	counts := p.StageCounts
	if len(counts) == 0 {
		defaultCols := pipeline.DefaultPipeline().Columns()
		counts = make([]StageCount, len(defaultCols))
		for i, c := range defaultCols {
			counts[i] = StageCount{ID: c.ID, Title: columnDisplayTitle(c)}
		}
	}
	summaryParts := make([]string, 0, len(counts)+1)
	for _, sc := range counts {
		title := strings.TrimSpace(sc.Title)
		if title == "" {
			title = sc.ID.Title()
		}
		if title == "" {
			title = string(sc.ID)
		}
		summaryParts = append(summaryParts, fmt.Sprintf("%s: %d", title, sc.Count))
	}
	summaryParts = append(summaryParts, fmt.Sprintf("Blocked: %d", p.BlockedCount))
	items = append(items, MenuItem{
		Kind:    ItemInfo,
		Title:   indent + strings.Join(summaryParts, " · "),
		Enabled: false,
	})
	for _, b := range p.BlockedItems {
		title := truncateMenuText(b.Title, 32)
		reason := truncateMenuText(b.Reason, 36)
		desc := fmt.Sprintf("%s! #%d", indent, b.IssueNumber)
		if title != "" {
			desc += " " + title
		}
		if reason != "" {
			desc += " — " + reason
		}
		items = append(items, MenuItem{
			Kind:    ItemInfo,
			Title:   desc,
			Enabled: false,
		})
	}
	if p.LastErr != "" {
		items = append(items, MenuItem{
			Kind:    ItemInfo,
			Title:   fmt.Sprintf("%sError: %s", indent, truncateMenuText(p.LastErr, 64)),
			Enabled: false,
		})
	} else if note := strings.TrimSpace(p.StatusNote); note != "" && strings.HasPrefix(note, "Blocked ON:") {
		items = append(items, MenuItem{
			Kind:    ItemInfo,
			Title:   indent + truncateMenuText(note, 68),
			Enabled: false,
		})
	}
	return items
}

func formatElapsedMMSS(now, started time.Time) string {
	if started.IsZero() || now.Before(started) {
		return "00:00"
	}
	d := int(now.Sub(started).Seconds())
	if d < 0 {
		d = 0
	}
	return fmt.Sprintf("%02d:%02d", d/60, d%60)
}

func truncateMenuText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 || s == "" {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func cloneProjectState(st ProjectState) ProjectState {
	out := st
	if len(st.Active) > 0 {
		out.Active = append([]WorkerState(nil), st.Active...)
	}
	if len(st.StageCounts) > 0 {
		out.StageCounts = append([]StageCount(nil), st.StageCounts...)
	}
	if len(st.BlockedItems) > 0 {
		out.BlockedItems = append([]BlockedItem(nil), st.BlockedItems...)
	}
	return out
}

func projectStateEqual(a, b ProjectState) bool {
	if a.ProjectID != b.ProjectID ||
		a.RepoName != b.RepoName ||
		a.RepoRoot != b.RepoRoot ||
		a.PID != b.PID ||
		a.PipelineState != b.PipelineState ||
		a.DevBranch != b.DevBranch ||
		a.BlockedCount != b.BlockedCount ||
		a.StatusNote != b.StatusNote ||
		a.LastErr != b.LastErr {
		return false
	}
	if len(a.StageCounts) != len(b.StageCounts) {
		return false
	}
	for i := range a.StageCounts {
		if a.StageCounts[i] != b.StageCounts[i] {
			return false
		}
	}
	if len(a.Active) != len(b.Active) {
		return false
	}
	for i := range a.Active {
		wa, wb := a.Active[i], b.Active[i]
		if wa.IssueNumber != wb.IssueNumber ||
			wa.IssueTitle != wb.IssueTitle ||
			wa.Stage != wb.Stage ||
			wa.WorkKind != wb.WorkKind ||
			!wa.StartedAt.Equal(wb.StartedAt) {
			return false
		}
	}
	if len(a.BlockedItems) != len(b.BlockedItems) {
		return false
	}
	for i := range a.BlockedItems {
		if a.BlockedItems[i] != b.BlockedItems[i] {
			return false
		}
	}
	return true
}

// ActionBinding associates a menu item's monotonic tag with a target project and action.
type ActionBinding struct {
	TargetID string
	Action   Action
}

// MenuController manages open/close menu rebuild deferral and monotonic action tag
// bindings so an in-flight AppKit click after menuDidClose: always resolves to its exact
// original (TargetID, Action) even when projects connect or disconnect while the menu is open.
type MenuController struct {
	nextTag         int
	curBindings     map[int]ActionBinding
	prevBindings    map[int]ActionBinding
	openBindings    map[int]ActionBinding
	menuOpen        bool
	hasDeferred     bool
	deferredSpec    MenuSpec
	hasApplied      bool
	lastAppliedSpec MenuSpec
}

// IsMenuOpen reports whether the dropdown menu is currently open.
func (c *MenuController) IsMenuOpen() bool {
	return c.menuOpen
}

// MenuWillOpen records that the menu is open and snapshots the currently visible tag bindings.
func (c *MenuController) MenuWillOpen() {
	c.menuOpen = true
	c.openBindings = c.curBindings
}

// MenuDidClose marks the menu closed and reports whether a deferred spec is waiting to apply.
func (c *MenuController) MenuDidClose() bool {
	c.menuOpen = false
	return c.hasDeferred
}

// TakeDeferred consumes and returns any pending deferred spec if the menu is currently closed.
func (c *MenuController) TakeDeferred() (MenuSpec, bool) {
	if c.menuOpen || !c.hasDeferred {
		return MenuSpec{}, false
	}
	spec := c.deferredSpec
	c.deferredSpec = MenuSpec{}
	c.hasDeferred = false
	return spec, true
}

// ShouldRebuild records spec as deferred when the menu is open, or reports whether the menu
// items need rebuilding when the menu is closed.
func (c *MenuController) ShouldRebuild(spec MenuSpec) bool {
	if c.menuOpen {
		c.deferredSpec = spec
		c.hasDeferred = true
		return false
	}
	// Any non-deferred update while closed supersedes older deferred specs.
	c.deferredSpec = MenuSpec{}
	c.hasDeferred = false
	if c.hasApplied && menuSpecEqual(c.lastAppliedSpec, spec) {
		return false
	}
	return true
}

// BeginRebuild rotates current tag bindings into prevBindings and prepares a fresh curBindings
// map for populating spec's items.
func (c *MenuController) BeginRebuild(spec MenuSpec) {
	c.prevBindings = c.curBindings
	c.curBindings = make(map[int]ActionBinding)
	c.lastAppliedSpec = spec
	c.hasApplied = true
}

// BindAction allocates a new monotonically increasing positive tag ID for (targetID, action).
func (c *MenuController) BindAction(targetID string, action Action) int {
	c.nextTag++
	if c.curBindings == nil {
		c.curBindings = make(map[int]ActionBinding)
	}
	c.curBindings[c.nextTag] = ActionBinding{
		TargetID: targetID,
		Action:   action,
	}
	return c.nextTag
}

// ResolveTag resolves a clicked NSMenuItem tag against current, prior-rebuild, and last-opened
// bindings.
func (c *MenuController) ResolveTag(tag int) (ActionBinding, bool) {
	if tag <= 0 {
		return ActionBinding{}, false
	}
	if b, ok := c.curBindings[tag]; ok {
		return b, true
	}
	if b, ok := c.prevBindings[tag]; ok {
		return b, true
	}
	if b, ok := c.openBindings[tag]; ok {
		return b, true
	}
	return ActionBinding{}, false
}

// Reset clears active menu state and bindings during driver teardown while keeping nextTag
// monotonic across restarts.
func (c *MenuController) Reset() {
	c.menuOpen = false
	c.hasDeferred = false
	c.deferredSpec = MenuSpec{}
	c.hasApplied = false
	c.lastAppliedSpec = MenuSpec{}
	c.curBindings = nil
	c.prevBindings = nil
	c.openBindings = nil
}

func menuSpecEqual(a, b MenuSpec) bool {
	if a.Title != b.Title || len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Items {
		if !menuItemEqual(a.Items[i], b.Items[i]) {
			return false
		}
	}
	return true
}

func menuItemEqual(a, b MenuItem) bool {
	if a.Kind != b.Kind ||
		a.Title != b.Title ||
		a.Enabled != b.Enabled ||
		a.Checked != b.Checked ||
		a.TargetID != b.TargetID ||
		a.Action != b.Action ||
		len(a.Subitems) != len(b.Subitems) {
		return false
	}
	for i := range a.Subitems {
		if !menuItemEqual(a.Subitems[i], b.Subitems[i]) {
			return false
		}
	}
	return true
}
