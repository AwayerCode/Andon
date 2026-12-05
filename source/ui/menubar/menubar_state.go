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

// ProjectState is the serialized live status snapshot published by one `andon auto` process.
type ProjectState struct {
	ProjectID      string                 `json:"projectId"`
	RepoName       string                 `json:"repoName"`
	RepoRoot       string                 `json:"repoRoot"`
	PID            int                    `json:"pid"`
	PipelineState  pipeline.PipelineState `json:"pipelineState"`
	DevBranch      string                 `json:"devBranch,omitempty"`
	Active         []WorkerState          `json:"active,omitempty"`
	DesignCount    int                    `json:"designCount"`
	ImplementCount int                    `json:"implementCount"`
	VerifyCount    int                    `json:"verifyCount"`
	DoneCount      int                    `json:"doneCount"`
	BlockedCount   int                    `json:"blockedCount"`
	BlockedItems   []BlockedItem          `json:"blockedItems,omitempty"`
	StatusNote     string                 `json:"statusNote,omitempty"`
	LastErr        string                 `json:"lastErr,omitempty"`
	UpdatedAt      time.Time              `json:"updatedAt"`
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

	st := ProjectState{
		ProjectID:     projectID,
		RepoName:      repoName,
		RepoRoot:      repoRoot,
		PID:           pid,
		PipelineState: pState,
		DevBranch:     devBranch,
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
			col := t.BoardColumn()
			st.Active = append(st.Active, WorkerState{
				IssueNumber: t.IssueNumber,
				IssueTitle:  t.IssueTitle,
				Stage:       col,
				WorkKind:    t.WorkKind,
				StartedAt:   started,
			})
			incrementStageCount(&st, col)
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
			st.DoneCount++
			continue
		}

		incrementStageCount(&st, t.BoardColumn())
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

func incrementStageCount(st *ProjectState, stage pipeline.StageID) {
	switch stage {
	case pipeline.StageDesign:
		st.DesignCount++
	case pipeline.StageImplement:
		st.ImplementCount++
	case pipeline.StageVerify:
		st.VerifyCount++
	case pipeline.StageDone:
		st.DoneCount++
	default:
		st.DesignCount++
	}
}

// Aggregate holds deterministically sorted project states and roll-up counters.
type Aggregate struct {
	Projects       []ProjectState
	TotalActive    int
	TotalDesign    int
	TotalImplement int
	TotalVerify    int
	TotalDone      int
	TotalBlocked   int
	AnyOn          bool
	AnyPause       bool
	AnyErr         bool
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
	for _, p := range list {
		agg.TotalActive += len(p.Active)
		agg.TotalDesign += p.DesignCount
		agg.TotalImplement += p.ImplementCount
		agg.TotalVerify += p.VerifyCount
		agg.TotalDone += p.DoneCount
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
	pendingVerify := agg.TotalVerify
	if len(agg.Projects) > 0 {
		pendingVerify = 0
		for _, p := range agg.Projects {
			activeVerify := 0
			for _, w := range p.Active {
				if w.Stage == pipeline.StageVerify {
					activeVerify++
				}
			}
			if rem := p.VerifyCount - activeVerify; rem > 0 {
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
	for _, w := range p.Active {
		stageLabel := w.Stage.Title()
		if stageLabel == "" {
			stageLabel = string(w.Stage)
		}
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
	items = append(items, MenuItem{
		Kind: ItemInfo,
		Title: fmt.Sprintf("%sDesign: %d · Implement: %d · Verify: %d · Done: %d · Blocked: %d",
			indent, p.DesignCount, p.ImplementCount, p.VerifyCount, p.DoneCount, p.BlockedCount),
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

func projectStateEqual(a, b ProjectState) bool {
	if a.ProjectID != b.ProjectID ||
		a.RepoName != b.RepoName ||
		a.RepoRoot != b.RepoRoot ||
		a.PID != b.PID ||
		a.PipelineState != b.PipelineState ||
		a.DevBranch != b.DevBranch ||
		a.DesignCount != b.DesignCount ||
		a.ImplementCount != b.ImplementCount ||
		a.VerifyCount != b.VerifyCount ||
		a.DoneCount != b.DoneCount ||
		a.BlockedCount != b.BlockedCount ||
		a.StatusNote != b.StatusNote ||
		a.LastErr != b.LastErr {
		return false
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
