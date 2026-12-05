package auto

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// MenubarAction identifies an operator control triggered from the macOS menu bar.
type MenubarAction string

const (
	MenubarActionOn      MenubarAction = "on"
	MenubarActionPause   MenubarAction = "pause"
	MenubarActionOff     MenubarAction = "off"
	MenubarActionRefresh MenubarAction = "refresh"
)

// MenubarWorkerState captures the live summary of one active worker for menu bar display.
type MenubarWorkerState struct {
	IssueNumber int       `json:"issueNumber"`
	IssueTitle  string    `json:"issueTitle,omitempty"`
	Stage       Stage     `json:"stage"`
	StartedAt   time.Time `json:"startedAt"`
	LastLog     string    `json:"lastLog,omitempty"`
}

// MenubarBlockedItem captures a blocked or failed issue/PR entry for menu bar alerts.
type MenubarBlockedItem struct {
	IssueNumber int    `json:"issueNumber"`
	Title       string `json:"title,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// MenubarProjectState is the serialized live status snapshot published by one `andon auto` process.
type MenubarProjectState struct {
	ProjectID    string               `json:"projectId"`
	RepoName     string               `json:"repoName"`
	RepoRoot     string               `json:"repoRoot"`
	PID          int                  `json:"pid"`
	LineState    LineState            `json:"lineState"`
	DevBranch    string               `json:"devBranch,omitempty"`
	Active       []MenubarWorkerState `json:"active,omitempty"`
	TodoCount    int                  `json:"todoCount"`
	ReviewCount  int                  `json:"reviewCount"`
	BlockedCount int                  `json:"blockedCount"`
	BlockedItems []MenubarBlockedItem `json:"blockedItems,omitempty"`
	StatusNote   string               `json:"statusNote,omitempty"`
	LastErr      string               `json:"lastErr,omitempty"`
	UpdatedAt    time.Time            `json:"updatedAt"`
}

// MenubarAggregate holds deterministically sorted project states and roll-up counters.
type MenubarAggregate struct {
	Projects     []MenubarProjectState
	TotalActive  int
	TotalTodo    int
	TotalReview  int
	TotalBlocked int
	AnyOn        bool
	AnyPause     bool
	AnyErr       bool
}

// MenubarItemKind classifies items in the platform-agnostic dropdown menu specification.
type MenubarItemKind int

const (
	MenuItemHeader MenubarItemKind = iota
	MenuItemInfo
	MenuItemAction
	MenuItemSubmenu
	MenuItemSeparator
)

// MenubarMenuItem describes one row (or submenu) in the menu bar dropdown.
type MenubarMenuItem struct {
	Kind     MenubarItemKind
	Title    string
	Enabled  bool
	Checked  bool
	TargetID string // ProjectID for per-project controls; empty for global All-* controls
	Action   MenubarAction
	Subitems []MenubarMenuItem
}

// MenubarMenuSpec is the complete rendered state for the menu bar icon title and dropdown menu.
type MenubarMenuSpec struct {
	Title string
	Items []MenubarMenuItem
}

// AggregateMenubarProjects sorts projects deterministically and computes global totals.
func AggregateMenubarProjects(projects map[string]MenubarProjectState) MenubarAggregate {
	list := make([]MenubarProjectState, 0, len(projects))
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

	agg := MenubarAggregate{Projects: list}
	for _, p := range list {
		agg.TotalActive += len(p.Active)
		agg.TotalTodo += p.TodoCount
		agg.TotalReview += p.ReviewCount
		agg.TotalBlocked += p.BlockedCount
		if p.LineState == LineOn {
			agg.AnyOn = true
		}
		if p.LineState == LinePause {
			agg.AnyPause = true
		}
		if p.LastErr != "" {
			agg.AnyErr = true
		}
	}
	return agg
}

// FormatMenubarTitle formats a notch-safe compact status string for the macOS top menu bar.
func FormatMenubarTitle(agg MenubarAggregate) string {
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
		} else if agg.TotalReview > 0 && (agg.AnyOn || agg.AnyPause) {
			parts = append(parts, fmt.Sprintf("%d◎", agg.TotalReview))
		}
		return "● " + strings.Join(parts, " ")
	}

	if agg.TotalActive > 0 {
		if agg.TotalReview > 0 {
			return fmt.Sprintf("● %d▶ %d◎", agg.TotalActive, agg.TotalReview)
		}
		return fmt.Sprintf("● %d▶", agg.TotalActive)
	}

	if (agg.AnyOn || agg.AnyPause) && agg.TotalReview > 0 {
		return fmt.Sprintf("● %d◎", agg.TotalReview)
	}

	// All idle / OFF.
	return "◎"
}

// BuildMenubarMenuSpec constructs the single- or multi-project dropdown menu layout.
func BuildMenubarMenuSpec(agg MenubarAggregate, now time.Time) MenubarMenuSpec {
	spec := MenubarMenuSpec{
		Title: FormatMenubarTitle(agg),
	}
	if len(agg.Projects) == 0 {
		spec.Items = []MenubarMenuItem{
			{Kind: MenuItemHeader, Title: "Andon (no active projects)", Enabled: false},
		}
		return spec
	}

	if len(agg.Projects) == 1 {
		p := agg.Projects[0]
		spec.Items = append(spec.Items,
			MenubarMenuItem{
				Kind:    MenuItemHeader,
				Title:   formatProjectHeaderTitle("", p, p.RepoName),
				Enabled: false,
			},
			MenubarMenuItem{Kind: MenuItemSeparator},
			MenubarMenuItem{
				Kind:     MenuItemAction,
				Title:    "Switch ON",
				Enabled:  true,
				Checked:  p.LineState == LineOn,
				TargetID: p.ProjectID,
				Action:   MenubarActionOn,
			},
			MenubarMenuItem{
				Kind:     MenuItemAction,
				Title:    "Switch PAUSE",
				Enabled:  true,
				Checked:  p.LineState == LinePause,
				TargetID: p.ProjectID,
				Action:   MenubarActionPause,
			},
			MenubarMenuItem{
				Kind:     MenuItemAction,
				Title:    "Switch OFF",
				Enabled:  true,
				Checked:  p.LineState == LineOff,
				TargetID: p.ProjectID,
				Action:   MenubarActionOff,
			},
			MenubarMenuItem{
				Kind:     MenuItemAction,
				Title:    "Refresh Now",
				Enabled:  true,
				TargetID: p.ProjectID,
				Action:   MenubarActionRefresh,
			},
			MenubarMenuItem{Kind: MenuItemSeparator},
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
		MenubarMenuItem{
			Kind:    MenuItemHeader,
			Title:   fmt.Sprintf("Andon (%d projects)", len(agg.Projects)),
			Enabled: false,
		},
		MenubarMenuItem{Kind: MenuItemSeparator},
	)

	for _, p := range agg.Projects {
		displayName := p.RepoName
		if nameCounts[p.RepoName] > 1 && p.PID > 0 {
			displayName = fmt.Sprintf("%s (pid %d)", p.RepoName, p.PID)
		}
		indicator := projectIndicator(p)
		spec.Items = append(spec.Items, MenubarMenuItem{
			Kind:    MenuItemInfo,
			Title:   formatProjectHeaderTitle(indicator, p, displayName),
			Enabled: false,
		})
		spec.Items = append(spec.Items, buildProjectStatusItems(p, "  ", now)...)
		spec.Items = append(spec.Items, MenubarMenuItem{
			Kind:    MenuItemSubmenu,
			Title:   "  Control",
			Enabled: true,
			Subitems: []MenubarMenuItem{
				{
					Kind:     MenuItemAction,
					Title:    "ON",
					Enabled:  true,
					Checked:  p.LineState == LineOn,
					TargetID: p.ProjectID,
					Action:   MenubarActionOn,
				},
				{
					Kind:     MenuItemAction,
					Title:    "PAUSE",
					Enabled:  true,
					Checked:  p.LineState == LinePause,
					TargetID: p.ProjectID,
					Action:   MenubarActionPause,
				},
				{
					Kind:     MenuItemAction,
					Title:    "OFF",
					Enabled:  true,
					Checked:  p.LineState == LineOff,
					TargetID: p.ProjectID,
					Action:   MenubarActionOff,
				},
				{Kind: MenuItemSeparator},
				{
					Kind:     MenuItemAction,
					Title:    "Refresh",
					Enabled:  true,
					TargetID: p.ProjectID,
					Action:   MenubarActionRefresh,
				},
			},
		})
		spec.Items = append(spec.Items, MenubarMenuItem{Kind: MenuItemSeparator})
	}

	spec.Items = append(spec.Items,
		MenubarMenuItem{
			Kind:    MenuItemAction,
			Title:   "All ON",
			Enabled: true,
			Action:  MenubarActionOn,
		},
		MenubarMenuItem{
			Kind:    MenuItemAction,
			Title:   "All PAUSE",
			Enabled: true,
			Action:  MenubarActionPause,
		},
		MenubarMenuItem{
			Kind:    MenuItemAction,
			Title:   "All OFF",
			Enabled: true,
			Action:  MenubarActionOff,
		},
		MenubarMenuItem{
			Kind:    MenuItemAction,
			Title:   "Refresh All",
			Enabled: true,
			Action:  MenubarActionRefresh,
		},
	)

	return spec
}

func projectIndicator(p MenubarProjectState) string {
	if p.BlockedCount > 0 || p.LastErr != "" || len(p.Active) > 0 || p.LineState == LineOn || p.LineState == LinePause {
		return "●"
	}
	return "◎"
}

func formatProjectHeaderTitle(prefix string, p MenubarProjectState, repoName string) string {
	name := repoName
	if name == "" {
		name = "Andon"
	}
	stateLabel := strings.ToUpper(string(p.LineState))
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

func buildProjectStatusItems(p MenubarProjectState, indent string, now time.Time) []MenubarMenuItem {
	var items []MenubarMenuItem
	for _, w := range p.Active {
		line := fmt.Sprintf("%s#%d %s %s", indent, w.IssueNumber, w.Stage, formatElapsedMMSS(now, w.StartedAt))
		if logLine := truncateMenuText(w.LastLog, 56); logLine != "" {
			line += " · " + logLine
		}
		items = append(items, MenubarMenuItem{
			Kind:    MenuItemInfo,
			Title:   line,
			Enabled: false,
		})
	}
	items = append(items, MenubarMenuItem{
		Kind:    MenuItemInfo,
		Title:   fmt.Sprintf("%sTodo: %d · In Review: %d · Blocked: %d", indent, p.TodoCount, p.ReviewCount, p.BlockedCount),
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
		items = append(items, MenubarMenuItem{
			Kind:    MenuItemInfo,
			Title:   desc,
			Enabled: false,
		})
	}
	if p.LastErr != "" {
		items = append(items, MenubarMenuItem{
			Kind:    MenuItemInfo,
			Title:   fmt.Sprintf("%sError: %s", indent, truncateMenuText(p.LastErr, 64)),
			Enabled: false,
		})
	} else if note := strings.TrimSpace(p.StatusNote); note != "" && strings.HasPrefix(note, "Blocked ON:") {
		items = append(items, MenubarMenuItem{
			Kind:    MenuItemInfo,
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

func menubarStateEqual(a, b MenubarProjectState) bool {
	if a.ProjectID != b.ProjectID ||
		a.RepoName != b.RepoName ||
		a.RepoRoot != b.RepoRoot ||
		a.PID != b.PID ||
		a.LineState != b.LineState ||
		a.DevBranch != b.DevBranch ||
		a.TodoCount != b.TodoCount ||
		a.ReviewCount != b.ReviewCount ||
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
			!wa.StartedAt.Equal(wb.StartedAt) ||
			wa.LastLog != wb.LastLog {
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

// MenubarActionBinding associates a menu item's monotonic tag with a target project and action.
type MenubarActionBinding struct {
	TargetID string
	Action   MenubarAction
}

// MenubarMenuController manages open/close menu rebuild deferral and monotonic action tag
// bindings so an in-flight AppKit click after menuDidClose: always resolves to its exact
// original (TargetID, Action) even when projects connect or disconnect while the menu is open.
type MenubarMenuController struct {
	nextTag         int
	curBindings     map[int]MenubarActionBinding
	prevBindings    map[int]MenubarActionBinding
	openBindings    map[int]MenubarActionBinding
	menuOpen        bool
	hasDeferred     bool
	deferredSpec    MenubarMenuSpec
	hasApplied      bool
	lastAppliedSpec MenubarMenuSpec
}

// IsMenuOpen reports whether the dropdown menu is currently open.
func (c *MenubarMenuController) IsMenuOpen() bool {
	return c.menuOpen
}

// MenuWillOpen records that the menu is open and snapshots the currently visible tag bindings.
func (c *MenubarMenuController) MenuWillOpen() {
	c.menuOpen = true
	c.openBindings = c.curBindings
}

// MenuDidClose marks the menu closed and reports whether a deferred spec is waiting to apply.
func (c *MenubarMenuController) MenuDidClose() bool {
	c.menuOpen = false
	return c.hasDeferred
}

// TakeDeferred consumes and returns any pending deferred spec if the menu is currently closed.
func (c *MenubarMenuController) TakeDeferred() (MenubarMenuSpec, bool) {
	if c.menuOpen || !c.hasDeferred {
		return MenubarMenuSpec{}, false
	}
	spec := c.deferredSpec
	c.deferredSpec = MenubarMenuSpec{}
	c.hasDeferred = false
	return spec, true
}

// ShouldRebuild records spec as deferred when the menu is open, or reports whether the menu
// items need rebuilding when the menu is closed.
func (c *MenubarMenuController) ShouldRebuild(spec MenubarMenuSpec) bool {
	if c.menuOpen {
		c.deferredSpec = spec
		c.hasDeferred = true
		return false
	}
	// Any non-deferred update while closed supersedes older deferred specs.
	c.deferredSpec = MenubarMenuSpec{}
	c.hasDeferred = false
	if c.hasApplied && menubarMenuSpecEqual(c.lastAppliedSpec, spec) {
		return false
	}
	return true
}

// BeginRebuild rotates current tag bindings into prevBindings and prepares a fresh curBindings
// map for populating spec's items.
func (c *MenubarMenuController) BeginRebuild(spec MenubarMenuSpec) {
	c.prevBindings = c.curBindings
	c.curBindings = make(map[int]MenubarActionBinding)
	c.lastAppliedSpec = spec
	c.hasApplied = true
}

// BindAction allocates a new monotonically increasing positive tag ID for (targetID, action).
func (c *MenubarMenuController) BindAction(targetID string, action MenubarAction) int {
	c.nextTag++
	if c.curBindings == nil {
		c.curBindings = make(map[int]MenubarActionBinding)
	}
	c.curBindings[c.nextTag] = MenubarActionBinding{
		TargetID: targetID,
		Action:   action,
	}
	return c.nextTag
}

// ResolveTag resolves a clicked NSMenuItem tag against current, prior-rebuild, and last-opened
// bindings.
func (c *MenubarMenuController) ResolveTag(tag int) (MenubarActionBinding, bool) {
	if tag <= 0 {
		return MenubarActionBinding{}, false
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
	return MenubarActionBinding{}, false
}

// Reset clears active menu state and bindings during driver teardown while keeping nextTag
// monotonic across restarts.
func (c *MenubarMenuController) Reset() {
	c.menuOpen = false
	c.hasDeferred = false
	c.deferredSpec = MenubarMenuSpec{}
	c.hasApplied = false
	c.lastAppliedSpec = MenubarMenuSpec{}
	c.curBindings = nil
	c.prevBindings = nil
	c.openBindings = nil
}

func menubarMenuSpecEqual(a, b MenubarMenuSpec) bool {
	if a.Title != b.Title || len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Items {
		if !menubarMenuItemEqual(a.Items[i], b.Items[i]) {
			return false
		}
	}
	return true
}

func menubarMenuItemEqual(a, b MenubarMenuItem) bool {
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
		if !menubarMenuItemEqual(a.Subitems[i], b.Subitems[i]) {
			return false
		}
	}
	return true
}
