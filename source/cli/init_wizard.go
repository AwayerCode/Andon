package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/AwayerCode/Andon/source/shared"
	"github.com/AwayerCode/Andon/source/workspace"
)

type wizardLang int

const (
	langZH wizardLang = iota
	langEN
)

type wizardView int

const (
	viewLanguage wizardView = iota
	viewHub
	viewPickBranch
	viewPickReworkLimit
	viewPickTeamCounts
	viewPickRoleCount
	viewPickIgnore
	viewPickModel
	viewPickEffort
)

const (
	hubProd = iota
	hubDev
	hubReworkLimit
	hubTeamCounts
	hubIgnore
	hubDefault
	hubDesign
	hubImplement
	hubVerify
	hubConfirm
	hubCancel
	hubItemCount
)

const (
	inheritSentinel = "__inherit__"
	maxWizardCount  = 8
)

type wizardChoice struct {
	Label string
	Value string
	Hint  string
	Model *workspace.ModelOption
}

// InitWizardInput supplies pre-detected repository branches, agents, and dynamic model catalogs.
type InitWizardInput struct {
	RepoRoot      string
	Branches      workspace.BranchDetection
	Agents        []workspace.AgentInfo
	Models        map[string][]workspace.ModelOption // keyed by agent name ("agy", "codex")
	FetchModels   func(agentName string) []workspace.ModelOption
	Ignore        workspace.IgnoreMode
	NoSkills      bool
	InitialConfig *shared.Config
	Mode          string // "init" (default) or "setup"
}

type wizardModelsLoadedMsg struct {
	agent  string
	models []workspace.ModelOption
}

// InitWizardResult captures the user's selections from the interactive `andon init` / `andon setup` wizard.
type InitWizardResult struct {
	Confirmed   bool
	Cancelled   bool
	ProdBranch  string
	DevBranch   string
	ReworkLimit int
	Loops       shared.LoopsConfig
	Ignore      workspace.IgnoreMode
}

// InitWizardModel implements a bilingual, pure-selection hub wizard for `andon init` and `andon setup`.
type InitWizardModel struct {
	input InitWizardInput
	lang  wizardLang
	view  wizardView

	langCursor int
	hubCursor  int
	subCursor  int
	roleCursor int

	// Sub-view state
	editingProd  bool
	editingSlot  int // -1=default, 0=design, 1=implement, 2=verify
	agentTab     int // index into agentNames()
	pendingAgent string
	pendingModel *workspace.ModelOption

	// Current configuration values
	prodBranch  string
	devBranch   string
	reworkLimit int
	loops       shared.LoopsConfig
	ignoreMode  workspace.IgnoreMode

	// Async model loading state
	loadingAgents       map[string]bool
	failedAgents        map[string]bool
	defaultModelTouched bool

	confirmed      bool
	cancelled      bool
	terminalHeight int
}

// NewInitWizardModel constructs an initialized bilingual hub wizard ready for Bubble Tea or unit tests.
func NewInitWizardModel(input InitWizardInput) InitWizardModel {
	ignoreMode, err := workspace.ParseIgnoreMode(string(input.Ignore))
	if err != nil {
		ignoreMode = workspace.IgnoreModeGitignore
	}
	models := make(map[string][]workspace.ModelOption, len(input.Models))
	for k, v := range input.Models {
		models[k] = v
	}
	input.Models = models
	input.Branches.Branches = append([]string(nil), input.Branches.Branches...)

	loading := make(map[string]bool)
	if input.FetchModels != nil {
		for _, a := range input.Agents {
			if a.Installed && len(input.Models[a.Name]) == 0 {
				loading[a.Name] = true
			}
		}
	}

	m := InitWizardModel{
		input:         input,
		lang:          langZH,
		view:          viewLanguage,
		hubCursor:     hubConfirm,
		prodBranch:    input.Branches.DefaultProd,
		devBranch:     input.Branches.DefaultDev,
		reworkLimit:   shared.DefaultReworkLimit,
		loops:         workspace.DefaultInitLoopsConfig(),
		ignoreMode:    ignoreMode,
		loadingAgents: loading,
		failedAgents:  make(map[string]bool),
	}
	if input.InitialConfig != nil {
		cfg := input.InitialConfig
		if s := strings.TrimSpace(cfg.Branches.Prod); s != "" {
			m.prodBranch = s
		}
		if s := strings.TrimSpace(cfg.Branches.Dev); s != "" {
			m.devBranch = s
		}
		m.reworkLimit = cfg.EffectiveReworkLimit()
		m.loops = cloneLoopsConfig(cfg.Loops)
		if m.loops.Default.Agent == "" {
			for _, a := range input.Agents {
				if a.Installed {
					m.loops.Default.Agent = a.Name
					break
				}
			}
		}
		if m.loops.Default.Agent == "" {
			m.loops.Default.Agent = "agy"
		}
		m.defaultModelTouched = true
	} else {
		for _, a := range input.Agents {
			if a.Installed {
				m.loops.Default.Agent = a.Name
				break
			}
		}
		if len(input.Models[m.loops.Default.Agent]) > 0 {
			applyRecommendedDefaultModel(&m.loops.Default, input.Models[m.loops.Default.Agent])
		}
	}

	if m.prodBranch == "" {
		m.prodBranch = "main"
	}
	if m.devBranch == "" {
		m.devBranch = m.prodBranch
	}
	m.input.Branches.Branches = appendUniqueString(m.input.Branches.Branches, m.prodBranch)
	m.input.Branches.Branches = appendUniqueString(m.input.Branches.Branches, m.devBranch)
	return m
}

func appendUniqueString(items []string, val string) []string {
	if val == "" {
		return items
	}
	for _, item := range items {
		if item == val {
			return items
		}
	}
	return append(items, val)
}

func applyRecommendedDefaultModel(role *shared.LoopRoleConfig, models []workspace.ModelOption) {
	if role == nil || len(models) == 0 {
		return
	}
	rec := models[0]
	role.Model = rec.ID
	switch {
	case rec.InferredEffort != "":
		role.Effort = rec.InferredEffort
	case rec.DefaultEffort != "":
		role.Effort = rec.DefaultEffort
	case len(rec.SupportedEfforts) > 0:
		role.Effort = pickDefaultEffort(rec.SupportedEfforts)
	}
}

func pickDefaultEffort(supported []string) string {
	for _, preferred := range []string{"high", "medium"} {
		for _, s := range supported {
			if s == preferred {
				return preferred
			}
		}
	}
	return supported[0]
}

func (m InitWizardModel) isSetupMode() bool {
	return strings.EqualFold(strings.TrimSpace(m.input.Mode), "setup")
}

// Result returns the current selection snapshot from the wizard.
func (m InitWizardModel) Result() InitWizardResult {
	return InitWizardResult{
		Confirmed:   m.confirmed,
		Cancelled:   m.cancelled,
		ProdBranch:  m.prodBranch,
		DevBranch:   m.devBranch,
		ReworkLimit: m.reworkLimit,
		Loops:       cloneLoopsConfig(m.loops),
		Ignore:      m.ignoreMode,
	}
}

// StepName returns a concise identifier of the active view (useful for debugging and tests).
func (m InitWizardModel) StepName() string {
	switch m.view {
	case viewLanguage:
		return "language"
	case viewHub:
		return "hub"
	case viewPickBranch:
		if m.editingProd {
			return "pick_prod_branch"
		}
		return "pick_dev_branch"
	case viewPickReworkLimit:
		return "pick_rework_limit"
	case viewPickTeamCounts:
		return "pick_team_counts"
	case viewPickRoleCount:
		return "pick_role_count:" + m.slotKey(m.editingSlot)
	case viewPickIgnore:
		return "pick_ignore"
	case viewPickModel:
		return "pick_model:" + m.slotKey(m.editingSlot)
	case viewPickEffort:
		return "pick_effort:" + m.slotKey(m.editingSlot)
	default:
		return "unknown"
	}
}

// ActiveAgentTab returns the agent name currently selected in the model-picker tab bar.
func (m InitWizardModel) ActiveAgentTab() string {
	agents := m.agentInfos()
	if len(agents) == 0 {
		return "agy"
	}
	idx := m.agentTab
	if idx < 0 || idx >= len(agents) {
		idx = 0
	}
	return agents[idx].Name
}

func (m InitWizardModel) slotKey(slot int) string {
	switch slot {
	case -1:
		return "default"
	case 0:
		return "design"
	case 1:
		return "implement"
	default:
		return "verify"
	}
}

func (m InitWizardModel) agentInfos() []workspace.AgentInfo {
	if len(m.input.Agents) > 0 {
		return m.input.Agents
	}
	return []workspace.AgentInfo{{Name: "agy"}, {Name: "codex"}}
}

func (m InitWizardModel) agentIndex(name string) int {
	for i, a := range m.agentInfos() {
		if a.Name == name {
			return i
		}
	}
	return 0
}

func (m *InitWizardModel) slotRolePtr(slot int) *shared.LoopRoleConfig {
	switch slot {
	case -1:
		return &m.loops.Default
	case 0:
		return &m.loops.Design
	case 1:
		return &m.loops.Implement
	default:
		return &m.loops.Verify
	}
}

func (m InitWizardModel) slotRole(slot int) shared.LoopRoleConfig {
	switch slot {
	case -1:
		return m.loops.Default
	case 0:
		return m.loops.Design
	case 1:
		return m.loops.Implement
	default:
		return m.loops.Verify
	}
}

func (m InitWizardModel) Init() tea.Cmd {
	if m.input.FetchModels == nil {
		return nil
	}
	var cmds []tea.Cmd
	for _, a := range m.input.Agents {
		if m.loadingAgents[a.Name] {
			cmds = append(cmds, fetchModelsCmd(a.Name, m.input.FetchModels))
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func fetchModelsCmd(agentName string, fetch func(string) []workspace.ModelOption) tea.Cmd {
	return func() tea.Msg {
		return wizardModelsLoadedMsg{
			agent:  agentName,
			models: fetch(agentName),
		}
	}
}

func (m InitWizardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.terminalHeight = v.Height
		return m, nil
	case wizardModelsLoadedMsg:
		delete(m.loadingAgents, v.agent)
		if len(v.models) > 0 {
			m.input.Models[v.agent] = v.models
			delete(m.failedAgents, v.agent)
			if !m.defaultModelTouched && m.loops.Default.Model == "" && v.agent == m.loops.Default.Agent {
				applyRecommendedDefaultModel(&m.loops.Default, v.models)
			}
		} else {
			m.failedAgents[v.agent] = true
		}
		if m.view == viewPickModel && m.ActiveAgentTab() == v.agent {
			choices := m.modelChoices()
			if m.subCursor >= len(choices) {
				m.subCursor = 0
			}
		}
		return m, nil
	case tea.KeyMsg:
		key := v.String()
		if key == "ctrl+c" {
			m.cancelled = true
			return m, tea.Quit
		}
		switch m.view {
		case viewLanguage:
			return m.updateLanguage(key)
		case viewHub:
			return m.updateHub(key)
		case viewPickBranch:
			return m.updatePickBranch(key)
		case viewPickReworkLimit:
			return m.updatePickReworkLimit(key)
		case viewPickTeamCounts:
			return m.updatePickTeamCounts(key)
		case viewPickRoleCount:
			return m.updatePickRoleCount(key)
		case viewPickIgnore:
			return m.updatePickIgnore(key)
		case viewPickModel:
			return m.updatePickModel(key)
		case viewPickEffort:
			return m.updatePickEffort(key)
		}
	}
	return m, nil
}

func (m InitWizardModel) updateLanguage(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "q":
		m.cancelled = true
		return m, tea.Quit
	case "up", "k", "down", "j":
		m.langCursor = 1 - m.langCursor
	case "enter", " ":
		if m.langCursor == 0 {
			m.lang = langZH
		} else {
			m.lang = langEN
		}
		m.view = viewHub
	}
	return m, nil
}

func (m InitWizardModel) updateHub(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "q":
		m.cancelled = true
		return m, tea.Quit
	case "backspace":
		m.view = viewLanguage
		if m.lang == langZH {
			m.langCursor = 0
		} else {
			m.langCursor = 1
		}
	case "up", "k":
		m.hubCursor = (m.hubCursor - 1 + hubItemCount) % hubItemCount
	case "down", "j":
		m.hubCursor = (m.hubCursor + 1) % hubItemCount
	case "enter", " ":
		switch m.hubCursor {
		case hubProd:
			m.editingProd = true
			m.view = viewPickBranch
			m.subCursor = findChoiceIndex(m.branchChoices(), m.prodBranch)
		case hubDev:
			m.editingProd = false
			m.view = viewPickBranch
			m.subCursor = findChoiceIndex(m.branchChoices(), m.devBranch)
		case hubReworkLimit:
			m.view = viewPickReworkLimit
			m.subCursor = findChoiceIndex(m.reworkLimitChoices(), fmt.Sprintf("%d", m.reworkLimit))
		case hubTeamCounts:
			m.view = viewPickTeamCounts
			m.roleCursor = 0
		case hubIgnore:
			m.view = viewPickIgnore
			m.subCursor = findChoiceIndex(m.ignoreChoices(), string(m.ignoreMode))
		case hubDefault:
			m.openModelPicker(-1)
		case hubDesign:
			m.openModelPicker(0)
		case hubImplement:
			m.openModelPicker(1)
		case hubVerify:
			m.openModelPicker(2)
		case hubConfirm:
			m.confirmed = true
			return m, tea.Quit
		case hubCancel:
			m.cancelled = true
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m *InitWizardModel) openModelPicker(slot int) {
	m.editingSlot = slot
	role := m.slotRole(slot)
	agentName := role.Agent
	if agentName == "" {
		agentName = m.loops.Default.Agent
	}
	m.agentTab = m.agentIndex(agentName)
	m.view = viewPickModel
	choices := m.modelChoices()
	if role.Model != "" {
		m.subCursor = findChoiceIndex(choices, role.Model)
	} else {
		m.subCursor = 0
	}
}

func (m InitWizardModel) updatePickBranch(key string) (tea.Model, tea.Cmd) {
	choices := m.branchChoices()
	switch key {
	case "esc", "backspace", "q":
		m.view = viewHub
	case "up", "k":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor - 1 + len(choices)) % len(choices)
		}
	case "down", "j":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor + 1) % len(choices)
		}
	case "enter", " ":
		if m.subCursor >= 0 && m.subCursor < len(choices) {
			if m.editingProd {
				m.prodBranch = choices[m.subCursor].Value
			} else {
				m.devBranch = choices[m.subCursor].Value
			}
		}
		m.view = viewHub
	}
	return m, nil
}

func (m InitWizardModel) updatePickReworkLimit(key string) (tea.Model, tea.Cmd) {
	choices := m.reworkLimitChoices()
	switch key {
	case "esc", "backspace", "q":
		m.view = viewHub
	case "up", "k":
		m.subCursor = (m.subCursor - 1 + len(choices)) % len(choices)
	case "down", "j":
		m.subCursor = (m.subCursor + 1) % len(choices)
	case "enter", " ":
		if m.subCursor >= 0 && m.subCursor < len(choices) {
			if n, err := strconv.Atoi(choices[m.subCursor].Value); err == nil && n > 0 {
				m.reworkLimit = n
			} else {
				m.reworkLimit = shared.DefaultReworkLimit
			}
		}
		m.view = viewHub
	}
	return m, nil
}

func (m InitWizardModel) updatePickTeamCounts(key string) (tea.Model, tea.Cmd) {
	const itemCount = 4 // design, implement, verify, back
	switch key {
	case "esc", "backspace", "q":
		m.view = viewHub
	case "up", "k":
		m.roleCursor = (m.roleCursor - 1 + itemCount) % itemCount
	case "down", "j":
		m.roleCursor = (m.roleCursor + 1) % itemCount
	case "left", "h":
		if m.roleCursor < 3 {
			cur := m.effectiveRoleCount(m.roleCursor)
			if cur > 0 {
				m.setRoleCount(m.roleCursor, cur-1)
			}
		}
	case "right", "l":
		if m.roleCursor < 3 {
			cur := m.effectiveRoleCount(m.roleCursor)
			if cur < maxWizardCount {
				m.setRoleCount(m.roleCursor, cur+1)
			}
		}
	case "enter", " ":
		if m.roleCursor >= 3 {
			m.view = viewHub
			return m, nil
		}
		m.editingSlot = m.roleCursor
		m.view = viewPickRoleCount
		m.subCursor = findChoiceIndex(m.roleCountChoices(m.editingSlot), strconv.Itoa(m.effectiveRoleCount(m.editingSlot)))
	}
	return m, nil
}

func (m InitWizardModel) updatePickRoleCount(key string) (tea.Model, tea.Cmd) {
	choices := m.roleCountChoices(m.editingSlot)
	switch key {
	case "esc", "backspace", "q":
		m.view = viewPickTeamCounts
	case "up", "k":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor - 1 + len(choices)) % len(choices)
		}
	case "down", "j":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor + 1) % len(choices)
		}
	case "enter", " ":
		if m.subCursor >= 0 && m.subCursor < len(choices) {
			if n, err := strconv.Atoi(choices[m.subCursor].Value); err == nil && n >= 0 {
				m.setRoleCount(m.editingSlot, n)
			}
		}
		m.view = viewPickTeamCounts
	}
	return m, nil
}

func (m InitWizardModel) updatePickIgnore(key string) (tea.Model, tea.Cmd) {
	choices := m.ignoreChoices()
	switch key {
	case "esc", "backspace", "q":
		m.view = viewHub
	case "up", "k":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor - 1 + len(choices)) % len(choices)
		}
	case "down", "j":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor + 1) % len(choices)
		}
	case "enter", " ":
		if m.subCursor >= 0 && m.subCursor < len(choices) {
			if mode, err := workspace.ParseIgnoreMode(choices[m.subCursor].Value); err == nil {
				m.ignoreMode = mode
			}
		}
		m.view = viewHub
	}
	return m, nil
}

func (m InitWizardModel) updatePickModel(key string) (tea.Model, tea.Cmd) {
	agents := m.agentInfos()
	choices := m.modelChoices()
	switch key {
	case "esc", "backspace", "q":
		m.view = viewHub
	case "r":
		active := m.ActiveAgentTab()
		if m.input.FetchModels != nil && !m.loadingAgents[active] {
			m.loadingAgents[active] = true
			delete(m.failedAgents, active)
			return m, fetchModelsCmd(active, m.input.FetchModels)
		}
	case "tab", "right", "l":
		if len(agents) > 1 {
			m.agentTab = (m.agentTab + 1) % len(agents)
			m.subCursor = 0
		}
	case "shift+tab", "left", "h":
		if len(agents) > 1 {
			m.agentTab = (m.agentTab - 1 + len(agents)) % len(agents)
			m.subCursor = 0
		}
	case "up", "k":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor - 1 + len(choices)) % len(choices)
		}
	case "down", "j":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor + 1) % len(choices)
		}
	case "enter", " ":
		if m.subCursor < 0 || m.subCursor >= len(choices) {
			return m, nil
		}
		picked := choices[m.subCursor]
		activeAgent := m.ActiveAgentTab()
		role := m.slotRolePtr(m.editingSlot)

		// Role slot chose "Inherit default" -> clear agent/model/effort override and return immediately to Hub.
		if picked.Value == inheritSentinel {
			role.Agent = ""
			role.Model = ""
			role.Effort = ""
			m.view = viewHub
			return m, nil
		}

		// agy model with built-in effort suffix -> auto-fill effort and skip effort picker.
		if picked.Model != nil && picked.Model.InferredEffort != "" {
			role.Agent = activeAgent
			role.Model = picked.Value
			role.Effort = picked.Model.InferredEffort
			if m.editingSlot == -1 {
				m.defaultModelTouched = true
			}
			m.view = viewHub
			return m, nil
		}

		// Otherwise open the single effort selection screen for this model.
		m.pendingAgent = activeAgent
		m.pendingModel = picked.Model
		m.view = viewPickEffort
		effortChoices := m.effortChoices()
		m.subCursor = 0
		if role.Effort != "" && role.Agent == activeAgent && role.Model == picked.Value {
			m.subCursor = findChoiceIndex(effortChoices, role.Effort)
		} else if picked.Model != nil && picked.Model.DefaultEffort != "" {
			m.subCursor = findChoiceIndex(effortChoices, picked.Model.DefaultEffort)
		}
	}
	return m, nil
}

func (m InitWizardModel) updatePickEffort(key string) (tea.Model, tea.Cmd) {
	choices := m.effortChoices()
	switch key {
	case "esc", "backspace", "q":
		m.view = viewPickModel
		m.subCursor = 0
		if m.pendingModel != nil {
			m.subCursor = findChoiceIndex(m.modelChoices(), m.pendingModel.ID)
		}
	case "up", "k":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor - 1 + len(choices)) % len(choices)
		}
	case "down", "j":
		if len(choices) > 0 {
			m.subCursor = (m.subCursor + 1) % len(choices)
		}
	case "enter", " ":
		if m.subCursor >= 0 && m.subCursor < len(choices) {
			role := m.slotRolePtr(m.editingSlot)
			modelID := ""
			if m.pendingModel != nil {
				modelID = m.pendingModel.ID
			}
			role.Agent = m.pendingAgent
			role.Model = modelID
			role.Effort = choices[m.subCursor].Value
			if m.editingSlot == -1 {
				m.defaultModelTouched = true
			}
		}
		m.view = viewHub
	}
	return m, nil
}

func (m InitWizardModel) branchChoices() []wizardChoice {
	branches := m.input.Branches.Branches
	if len(branches) == 0 {
		branches = []string{"main", "dev"}
	}
	rec := m.input.Branches.DefaultDev
	if m.editingProd {
		rec = m.input.Branches.DefaultProd
	}
	out := make([]wizardChoice, 0, len(branches))
	for _, b := range branches {
		hint := ""
		if b == rec {
			hint = m.tr("推荐", "recommended")
		}
		out = append(out, wizardChoice{Label: b, Value: b, Hint: hint})
	}
	return out
}

func (m InitWizardModel) reworkLimitChoices() []wizardChoice {
	choices := []wizardChoice{
		{Label: "1", Value: "1"},
		{Label: "2", Value: "2"},
		{Label: "3", Value: "3", Hint: m.tr("推荐", "recommended")},
		{Label: "5", Value: "5"},
	}
	cur := fmt.Sprintf("%d", m.reworkLimit)
	found := false
	for _, c := range choices {
		if c.Value == cur {
			found = true
			break
		}
	}
	if !found && m.reworkLimit > 0 {
		choices = append(choices, wizardChoice{Label: cur, Value: cur, Hint: m.tr("当前值", "current")})
	}
	return choices
}

func cloneLoopsConfig(src shared.LoopsConfig) shared.LoopsConfig {
	dst := src
	copyCount := func(p *int) *int {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	dst.Default.Count = nil
	dst.Design.Count = copyCount(src.Design.Count)
	dst.Implement.Count = copyCount(src.Implement.Count)
	dst.Verify.Count = copyCount(src.Verify.Count)
	return dst
}

func (m InitWizardModel) effectiveRoleCount(slot int) int {
	role := m.slotRole(slot)
	if role.Count == nil || *role.Count < 0 {
		return shared.DefaultLoopCount
	}
	return *role.Count
}

func (m *InitWizardModel) setRoleCount(slot, n int) {
	if slot < 0 || n < 0 {
		return
	}
	v := n
	m.slotRolePtr(slot).Count = &v
}

func (m InitWizardModel) formatTeamCountsValue() string {
	return fmt.Sprintf("design=%d · implement=%d · verify=%d",
		m.effectiveRoleCount(0), m.effectiveRoleCount(1), m.effectiveRoleCount(2))
}

func (m InitWizardModel) roleCountChoices(slot int) []wizardChoice {
	choices := []wizardChoice{
		{Label: "0", Value: "0", Hint: m.tr("启动时不自动拉起", "disabled on auto startup")},
		{Label: "1", Value: "1", Hint: m.tr("默认", "default")},
		{Label: "2", Value: "2"},
		{Label: "3", Value: "3"},
		{Label: "4", Value: "4"},
	}
	cur := m.effectiveRoleCount(slot)
	curStr := strconv.Itoa(cur)
	found := false
	for _, c := range choices {
		if c.Value == curStr {
			found = true
			break
		}
	}
	if !found && cur >= 0 {
		choices = append(choices, wizardChoice{Label: curStr, Value: curStr, Hint: m.tr("当前值", "current")})
	}
	return choices
}

func (m InitWizardModel) ignoreChoices() []wizardChoice {
	return []wizardChoice{
		{
			Label: ".gitignore",
			Value: string(workspace.IgnoreModeGitignore),
			Hint:  m.tr("推荐，写入项目 .gitignore", "recommended, add block to .gitignore"),
		},
		{
			Label: ".git/info/exclude",
			Value: string(workspace.IgnoreModeExclude),
			Hint:  m.tr("仅本机忽略，不改 .gitignore", "local only, leaves .gitignore untouched"),
		},
		{
			Label: m.tr("不添加", "None"),
			Value: string(workspace.IgnoreModeNone),
			Hint:  m.tr("由开发者自行管理", "manage ignore rules manually"),
		},
	}
}

func (m InitWizardModel) formatIgnoreValue() string {
	switch m.ignoreMode {
	case workspace.IgnoreModeExclude:
		return ".git/info/exclude"
	case workspace.IgnoreModeNone:
		return m.tr("不添加", "none")
	default:
		return ".gitignore"
	}
}

func (m InitWizardModel) modelChoices() []wizardChoice {
	activeAgent := m.ActiveAgentTab()
	models := m.input.Models[activeAgent]
	out := make([]wizardChoice, 0, len(models)+1)

	if m.editingSlot >= 0 {
		out = append(out, wizardChoice{
			Label: m.tr("沿用默认", "Inherit default"),
			Value: inheritSentinel,
			Hint:  m.formatRoleValue(m.loops.Default, false),
		})
	} else {
		out = append(out, wizardChoice{
			Label: m.tr("Agent 默认模型 (留空)", "Agent default (empty)"),
			Value: "",
		})
	}

	for i := range models {
		mod := models[i]
		hint := mod.ID
		if mod.InferredEffort != "" {
			hint = fmt.Sprintf("%s · effort=%s", mod.ID, mod.InferredEffort)
		}
		out = append(out, wizardChoice{
			Label: mod.DisplayName,
			Value: mod.ID,
			Hint:  hint,
			Model: &mod,
		})
	}
	return out
}

func (m InitWizardModel) effortChoices() []wizardChoice {
	levels := workspace.DefaultEffortLevels
	defaultLvl := ""
	if m.pendingModel != nil && len(m.pendingModel.SupportedEfforts) > 0 {
		levels = m.pendingModel.SupportedEfforts
		defaultLvl = m.pendingModel.DefaultEffort
	}
	out := make([]wizardChoice, 0, len(levels)+1)
	out = append(out, wizardChoice{
		Label: m.tr("默认 (留空)", "Default (empty)"),
		Value: "",
	})
	for _, lvl := range levels {
		hint := ""
		if lvl == defaultLvl {
			hint = m.tr("模型默认", "model default")
		}
		out = append(out, wizardChoice{Label: lvl, Value: lvl, Hint: hint})
	}
	return out
}

func findChoiceIndex(choices []wizardChoice, value string) int {
	for i, c := range choices {
		if c.Value == value {
			return i
		}
	}
	return 0
}

func (m InitWizardModel) tr(zh, en string) string {
	if m.lang == langZH {
		return zh
	}
	return en
}

func (m InitWizardModel) formatRoleValue(role shared.LoopRoleConfig, isRoleOverride bool) string {
	if isRoleOverride && role.Agent == "" && role.Model == "" && role.Effort == "" {
		return m.tr("沿用默认", "Inherit default")
	}
	agent := role.Agent
	if agent == "" {
		agent = m.loops.Default.Agent
	}
	if agent == "" {
		agent = m.tr("自动", "auto")
	}
	model := role.Model
	if model == "" {
		model = m.tr("默认", "default")
	}
	if role.Effort != "" {
		return fmt.Sprintf("%s · %s (%s)", agent, model, role.Effort)
	}
	return fmt.Sprintf("%s · %s", agent, model)
}

func (m InitWizardModel) slotTitle(slot int) string {
	switch slot {
	case -1:
		return m.tr("默认 Loop (default)", "Default loop (default)")
	case 0:
		return m.tr("Design Loop (design)", "Design loop (design)")
	case 1:
		return m.tr("Implement Loop (implement)", "Implement loop (implement)")
	default:
		return m.tr("Verify Loop (verify)", "Verify loop (verify)")
	}
}

func (m InitWizardModel) View() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	sectionStyle := lipgloss.NewStyle().Bold(true)
	selectedStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("10"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	tabActiveStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("10")).Padding(0, 1)
	tabInactiveStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("7")).Padding(0, 1)

	var b strings.Builder

	switch m.view {
	case viewLanguage:
		langTitle := "Andon Init"
		if m.isSetupMode() {
			langTitle = "Andon Setup"
		}
		b.WriteString(titleStyle.Render(langTitle) + "\n\n")
		b.WriteString(sectionStyle.Render("选择引导语言 / Select language:") + "\n\n")
		langs := []string{"中文", "English"}
		for i, lbl := range langs {
			if i == m.langCursor {
				b.WriteString(selectedStyle.Render("▸ "+lbl) + "\n")
			} else {
				b.WriteString("  " + lbl + "\n")
			}
		}
		b.WriteString("\n" + dimStyle.Render("↑/↓ 选择/Move · Enter 确认/Select · Esc 取消/Cancel") + "\n")
		return b.String()

	case viewHub:
		hubTitle := m.tr("Andon Init · 项目配置", "Andon Init · Project Setup")
		hubSubtitle := m.tr("已自动探测当前分支与本机 Agent，点击任意项即可修改：", "Auto-detected branches & local agents. Select any item to edit:")
		if m.isSetupMode() {
			hubTitle = m.tr("Andon Setup · 重新配置", "Andon Setup · Reconfigure Project")
			hubSubtitle = m.tr("已加载现有 andon.yaml 配置，选择任意项即可修改：", "Loaded existing andon.yaml configuration. Select any item to edit:")
		}
		b.WriteString(titleStyle.Render(hubTitle) + "\n")
		b.WriteString(dimStyle.Render(hubSubtitle) + "\n\n")

		type hubRow struct {
			idx     int
			label   string
			val     string
			dimVal  bool
			divider bool
			action  bool
		}
		rows := []hubRow{
			{idx: hubProd, label: m.tr("主分支 (prod)", "Prod branch"), val: m.prodBranch},
			{idx: hubDev, label: m.tr("开发分支 (dev)", "Dev branch"), val: m.devBranch},
			{idx: hubReworkLimit, label: m.tr("返工上限 (reworkLimit)", "Rework limit"), val: fmt.Sprintf("%d", m.reworkLimit)},
			{idx: hubTeamCounts, label: m.tr("成员数量 (count)", "Agent counts (count)"), val: m.formatTeamCountsValue()},
			{idx: hubIgnore, label: m.tr("Git 忽略 (ignore)", "Git ignore"), val: m.formatIgnoreValue(), dimVal: m.ignoreMode == workspace.IgnoreModeNone},
			{idx: hubDefault, label: m.tr("默认 Loop (default)", "Default loop"), val: m.formatRoleValue(m.loops.Default, false), divider: true},
			{idx: hubDesign, label: m.tr("Design Loop", "Design loop"), val: m.formatRoleValue(m.loops.Design, true), dimVal: isEmptyRole(m.loops.Design)},
			{idx: hubImplement, label: m.tr("Implement Loop", "Implement loop"), val: m.formatRoleValue(m.loops.Implement, true), dimVal: isEmptyRole(m.loops.Implement)},
			{idx: hubVerify, label: m.tr("Verify Loop", "Verify loop"), val: m.formatRoleValue(m.loops.Verify, true), dimVal: isEmptyRole(m.loops.Verify)},
			{idx: hubConfirm, label: m.tr("确认并写入配置", "Confirm & write files"), divider: true, action: true},
			{idx: hubCancel, label: m.tr("取消", "Cancel"), action: true},
		}

		labelWidth := 24
		for _, r := range rows {
			if r.divider {
				b.WriteString("\n")
			}
			prefix := "  "
			if r.idx == m.hubCursor {
				prefix = "▸ "
			}
			if r.action {
				if r.idx == m.hubCursor {
					b.WriteString(selectedStyle.Render(prefix+r.label) + "\n")
				} else {
					b.WriteString(prefix + r.label + "\n")
				}
				continue
			}
			padded := padRightDisplay(r.label, labelWidth)
			valStr := r.val
			if r.dimVal && r.idx != m.hubCursor {
				valStr = dimStyle.Render(valStr)
			}
			if r.idx == m.hubCursor {
				b.WriteString(selectedStyle.Render(prefix+padded) + "  " + selectedStyle.Render(r.val) + "\n")
			} else {
				b.WriteString(prefix + padded + "  " + valStr + "\n")
			}
		}

		var filesNote string
		if m.isSetupMode() {
			filesNote = m.tr("将更新：andon.yaml 与忽略规则（保留 .agents/hooks.json 与项目 skills）", "Will update: andon.yaml and ignore rules (preserves .agents/hooks.json and project skills)")
		} else {
			filesNote = m.tr("将生成：andon.yaml、.agents/hooks.json、3 个角色 skills", "Will write: andon.yaml, .agents/hooks.json, 3 role skills")
			if m.input.NoSkills {
				filesNote = m.tr("将生成：andon.yaml、.agents/hooks.json（跳过 skills）", "Will write: andon.yaml, .agents/hooks.json (--no-skills)")
			}
		}
		b.WriteString("\n" + dimStyle.Render(filesNote) + "\n")
		b.WriteString(dimStyle.Render(m.tr("↑/↓ 移动 · Enter 修改/确认 · Backspace 切换语言 · Esc 取消", "↑/↓ move · Enter edit/confirm · Backspace language · Esc cancel")) + "\n")
		return b.String()

	case viewPickBranch:
		title := m.tr("选择开发分支 (branches.dev)", "Select development branch (branches.dev)")
		if m.editingProd {
			title = m.tr("选择主分支 (branches.prod)", "Select production branch (branches.prod)")
		}
		b.WriteString(titleStyle.Render(title) + "\n\n")
		renderScrollableChoices(&b, m.branchChoices(), m.subCursor, m.terminalHeight, selectedStyle, dimStyle, m.lang)
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 选择 · Enter 确认 · Esc 返回总览", "↑/↓ move · Enter select · Esc back")) + "\n")
		return b.String()

	case viewPickReworkLimit:
		b.WriteString(titleStyle.Render(m.tr("选择线上返工上限 (reworkLimit)", "Select online rework limit (reworkLimit)")) + "\n\n")
		renderScrollableChoices(&b, m.reworkLimitChoices(), m.subCursor, m.terminalHeight, selectedStyle, dimStyle, m.lang)
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 选择 · Enter 确认 · Esc 返回总览", "↑/↓ move · Enter select · Esc back")) + "\n")
		return b.String()

	case viewPickTeamCounts:
		b.WriteString(titleStyle.Render(m.tr("设置各角色默认成员数 (loops.<role>.count)", "Configure per-role agent counts (loops.<role>.count)")) + "\n\n")
		roleRows := []struct {
			idx   int
			label string
			val   string
		}{
			{0, m.tr("Design (loops.design.count)", "Design (loops.design.count)"), strconv.Itoa(m.effectiveRoleCount(0))},
			{1, m.tr("Implement (loops.implement.count)", "Implement (loops.implement.count)"), strconv.Itoa(m.effectiveRoleCount(1))},
			{2, m.tr("Verify (loops.verify.count)", "Verify (loops.verify.count)"), strconv.Itoa(m.effectiveRoleCount(2))},
			{3, m.tr("返回总览", "Back to summary"), ""},
		}
		for _, r := range roleRows {
			prefix := "  "
			if r.idx == m.roleCursor {
				prefix = "▸ "
			}
			if r.idx == 3 {
				b.WriteString("\n")
				if r.idx == m.roleCursor {
					b.WriteString(selectedStyle.Render(prefix+r.label) + "\n")
				} else {
					b.WriteString(prefix + r.label + "\n")
				}
				continue
			}
			padded := padRightDisplay(r.label, 34)
			if r.idx == m.roleCursor {
				b.WriteString(selectedStyle.Render(prefix+padded) + "  " + selectedStyle.Render(r.val) + "\n")
			} else {
				b.WriteString(prefix + padded + "  " + r.val + "\n")
			}
		}
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 切换角色 · ←/→ 调整数量 · Enter 选择具体值 · Esc 返回总览", "↑/↓ move · ←/→ adjust · Enter choose · Esc back")) + "\n")
		return b.String()

	case viewPickRoleCount:
		b.WriteString(titleStyle.Render(m.tr("选择默认成员数量：", "Select agent count: ")+m.slotTitle(m.editingSlot)) + "\n\n")
		renderScrollableChoices(&b, m.roleCountChoices(m.editingSlot), m.subCursor, m.terminalHeight, selectedStyle, dimStyle, m.lang)
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 选择 · Enter 确认 · Esc 返回", "↑/↓ move · Enter select · Esc back")) + "\n")
		return b.String()

	case viewPickIgnore:
		b.WriteString(titleStyle.Render(m.tr("选择 Git 忽略方式", "Select Git ignore behavior")) + "\n\n")
		renderScrollableChoices(&b, m.ignoreChoices(), m.subCursor, m.terminalHeight, selectedStyle, dimStyle, m.lang)
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 选择 · Enter 确认 · Esc 返回总览", "↑/↓ move · Enter select · Esc back")) + "\n")
		return b.String()

	case viewPickModel:
		b.WriteString(titleStyle.Render(m.tr("设置：", "Configure: ")+m.slotTitle(m.editingSlot)) + "\n\n")

		// Agent tab bar
		agents := m.agentInfos()
		var tabs []string
		for i, a := range agents {
			lbl := a.Name
			if !a.Installed {
				lbl += m.tr(" (未安装)", " (not found)")
			}
			if i == m.agentTab {
				tabs = append(tabs, tabActiveStyle.Render(lbl))
			} else {
				tabs = append(tabs, tabInactiveStyle.Render(lbl))
			}
		}
		tabHint := ""
		if len(agents) > 1 {
			tabHint = "  " + dimStyle.Render(m.tr("(Tab 或 ←/→ 切换 Agent)", "(Tab or ←/→ switch agent)"))
		}
		b.WriteString("Agent: " + strings.Join(tabs, " ") + tabHint + "\n\n")

		activeAgent := m.ActiveAgentTab()
		if m.loadingAgents[activeAgent] {
			b.WriteString(dimStyle.Render(m.tr(
				fmt.Sprintf("正在拉取 %s 模型列表，请稍候...", activeAgent),
				fmt.Sprintf("Fetching %s model list...", activeAgent),
			)) + "\n\n")
		} else if len(m.input.Models[activeAgent]) == 0 && m.failedAgents[activeAgent] {
			b.WriteString(dimStyle.Render(m.tr(
				fmt.Sprintf("未获取到 %s 模型列表（按 r 重试）", activeAgent),
				fmt.Sprintf("Failed to fetch %s models (press r to retry)", activeAgent),
			)) + "\n\n")
		}

		renderScrollableChoices(&b, m.modelChoices(), m.subCursor, m.terminalHeight, selectedStyle, dimStyle, m.lang)
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 选择模型 · Tab/←/→ 切换 Agent · r 刷新列表 · Enter 确认 · Esc 返回总览", "↑/↓ select model · Tab/←/→ switch agent · r reload · Enter confirm · Esc back")) + "\n")
		return b.String()

	case viewPickEffort:
		modelLabel := m.tr("默认模型", "default model")
		if m.pendingModel != nil && m.pendingModel.DisplayName != "" {
			modelLabel = m.pendingModel.DisplayName
		}
		b.WriteString(titleStyle.Render(m.tr("选择思考深度 (effort)", "Select reasoning effort")) + "\n")
		b.WriteString(dimStyle.Render(fmt.Sprintf("%s · %s · %s", m.slotTitle(m.editingSlot), m.pendingAgent, modelLabel)) + "\n\n")
		renderScrollableChoices(&b, m.effortChoices(), m.subCursor, m.terminalHeight, selectedStyle, dimStyle, m.lang)
		b.WriteString("\n" + dimStyle.Render(m.tr("↑/↓ 选择 · Enter 确认并返回总览 · Esc 返回模型列表", "↑/↓ select · Enter confirm · Esc back to models")) + "\n")
		return b.String()
	}

	return b.String()
}

func renderScrollableChoices(b *strings.Builder, choices []wizardChoice, cursor, termHeight int, selectedStyle, dimStyle lipgloss.Style, lang wizardLang) {
	maxVisible := 10
	if termHeight > 0 && termHeight-10 < maxVisible {
		maxVisible = termHeight - 10
	}
	if maxVisible < 4 {
		maxVisible = 4
	}
	start := 0
	if len(choices) > maxVisible {
		start = cursor - maxVisible/2
		if start < 0 {
			start = 0
		}
		if start+maxVisible > len(choices) {
			start = len(choices) - maxVisible
		}
	}
	end := len(choices)
	if start+maxVisible < end {
		end = start + maxVisible
	}

	if start > 0 {
		moreFmt := "  ↑ 还有 %d 项"
		if lang == langEN {
			moreFmt = "  ↑ %d more"
		}
		b.WriteString(dimStyle.Render(fmt.Sprintf(moreFmt, start)) + "\n")
	}
	for i := start; i < end; i++ {
		c := choices[i]
		hintStr := ""
		if c.Hint != "" {
			hintStr = "  " + dimStyle.Render("("+c.Hint+")")
		}
		if i == cursor {
			b.WriteString(selectedStyle.Render("▸ "+c.Label) + hintStr + "\n")
		} else {
			b.WriteString("  " + c.Label + hintStr + "\n")
		}
	}
	if end < len(choices) {
		moreFmt := "  ↓ 还有 %d 项"
		if lang == langEN {
			moreFmt = "  ↓ %d more"
		}
		b.WriteString(dimStyle.Render(fmt.Sprintf(moreFmt, len(choices)-end)) + "\n")
	}
}

func isEmptyRole(r shared.LoopRoleConfig) bool {
	return r.Agent == "" && r.Model == "" && r.Effort == ""
}

func padRightDisplay(s string, targetWidth int) string {
	w := lipgloss.Width(s)
	if w >= targetWidth {
		return s
	}
	return s + strings.Repeat(" ", targetWidth-w)
}

func runInitWizard(in io.Reader, out io.Writer, input InitWizardInput) (InitWizardResult, error) {
	model := NewInitWizardModel(input)
	p := tea.NewProgram(model, tea.WithInput(in), tea.WithOutput(out))
	finalModel, err := p.Run()
	if err != nil {
		return InitWizardResult{}, err
	}
	finalWizard, ok := finalModel.(InitWizardModel)
	if !ok {
		return InitWizardResult{}, fmt.Errorf("unexpected wizard model type %T", finalModel)
	}
	return finalWizard.Result(), nil
}
