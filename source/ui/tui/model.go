package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

const (
	defaultBoardWidth  = 120
	defaultBoardHeight = 36
)

type viewMode int

const (
	modeBoard viewMode = iota
	modeDetail
	modeRecover
)

// Options configures the read-only Data board TUI.
type Options struct {
	Config          *shared.Config
	Loader          SnapshotLoader
	Recover         RecoverFunc
	ReworkLimit     int
	ClaimTimeout    time.Duration
	RefreshInterval time.Duration
	InitialSnapshot *Snapshot
	Context         context.Context
	Input           io.Reader
	Output          io.Writer
	AltScreen       *bool
}

type snapshotLoadedMsg struct {
	seq      int
	snapshot *Snapshot
	err      error
}

type recoverResultMsg struct {
	issueNumber  int
	targetStatus string
	err          error
}

type refreshTickMsg struct{}

// Model is the stateless Bubble Tea presentation model for the read-only Data board.
type Model struct {
	ctx             context.Context
	loader          SnapshotLoader
	recoverFn       RecoverFunc
	refreshInterval time.Duration

	snapshot   *Snapshot
	loading    bool
	loadSeq    int
	recovering bool
	errMsg     string
	notice     string

	width  int
	height int

	selectedCol  int
	selectedRow  [5]int
	scrollOffset [5]int

	mode              viewMode
	detailIssue       int
	recoverFromDetail bool
	recoverChoice     int
	recoverErr        string

	filtering   bool
	filterQuery string
}

// NewModel constructs a read-only Data board Model backed by source/github snapshots
// and explicit human recovery via github.RecoverFromHuman.
func NewModel(opts Options) Model {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}

	loader := opts.Loader
	if loader == nil && opts.Config != nil {
		loader = NewGitHubSnapshotLoader(opts.Config, opts.ReworkLimit, opts.ClaimTimeout)
	}

	recoverFn := opts.Recover
	if recoverFn == nil && opts.Config != nil {
		cfg := opts.Config
		recoverFn = func(callCtx context.Context, issueNum int, targetStatus string) error {
			return github.RecoverFromHuman(callCtx, cfg, issueNum, targetStatus)
		}
	}

	m := Model{
		ctx:             ctx,
		loader:          loader,
		recoverFn:       recoverFn,
		refreshInterval: opts.RefreshInterval,
		snapshot:        opts.InitialSnapshot,
		width:           defaultBoardWidth,
		height:          defaultBoardHeight,
	}

	if m.snapshot == nil && m.loader != nil {
		m.loading = true
		m.loadSeq = 1
	}

	if m.snapshot != nil {
		m.selectFirstNonEmptyColumn()
	}

	return m
}

// Init kicks off the initial snapshot load (when no InitialSnapshot was provided) and optional refresh timer.
func (m Model) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.snapshot == nil && m.loader != nil {
		cmds = append(cmds, m.fetchSnapshotCmd(m.loadSeq))
	}
	if m.refreshInterval > 0 && m.loader != nil {
		cmds = append(cmds, tickRefreshCmd(m.refreshInterval))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// Update handles terminal resize, async snapshot/recovery results, and keyboard input.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		m.ensureSelectionVisible()
		return m, nil

	case refreshTickMsg:
		if m.refreshInterval <= 0 || m.loader == nil {
			return m, nil
		}
		var cmds []tea.Cmd
		cmds = append(cmds, tickRefreshCmd(m.refreshInterval))
		if !m.loading && !m.recovering {
			cmds = append(cmds, m.startRefresh())
		}
		return m, tea.Batch(cmds...)

	case snapshotLoadedMsg:
		if msg.seq != m.loadSeq {
			return m, nil
		}
		m.loading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}

		prevIssue := 0
		if card, ok := m.SelectedCard(); ok {
			prevIssue = card.IssueNumber
		}
		hadSnapshot := m.snapshot != nil

		m.snapshot = msg.snapshot
		m.errMsg = ""

		if !hadSnapshot {
			m.selectFirstNonEmptyColumn()
		} else if prevIssue > 0 {
			m.restoreSelectedIssueInColumn(prevIssue)
		}
		m.clampAllSelections()
		m.reconcileModalWithSnapshot()
		return m, nil

	case recoverResultMsg:
		m.recovering = false
		if msg.err != nil {
			m.recoverErr = msg.err.Error()
			m.errMsg = fmt.Sprintf("recovery failed for #%d: %v", msg.issueNumber, msg.err)
			return m, nil
		}
		m.recoverErr = ""
		m.errMsg = ""
		m.mode = modeBoard
		m.detailIssue = 0
		m.notice = fmt.Sprintf("Recovered #%d -> %s", msg.issueNumber, msg.targetStatus)
		return m, m.startRefresh()

	case tea.KeyMsg:
		return m.handleKeyMsg(msg)
	}

	return m, nil
}

func (m Model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Type == tea.KeyCtrlC {
		return m, tea.Quit
	}

	if m.filtering {
		return m.handleFilterKey(msg)
	}

	switch m.mode {
	case modeRecover:
		return m.handleRecoverKey(msg)
	case modeDetail:
		return m.handleDetailKey(msg)
	default:
		return m.handleBoardKey(msg)
	}
}

func (m Model) handleFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.filtering = false
		m.filterQuery = ""
		m.clampAllSelections()
		return m, nil
	case tea.KeyEnter:
		m.filtering = false
		m.clampAllSelections()
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		runes := []rune(m.filterQuery)
		if len(runes) > 0 {
			m.filterQuery = string(runes[:len(runes)-1])
		}
		m.clampAllSelections()
		return m, nil
	case tea.KeySpace:
		m.filterQuery += " "
		m.clampAllSelections()
		return m, nil
	case tea.KeyRunes:
		m.filterQuery += string(msg.Runes)
		m.clampAllSelections()
		return m, nil
	}
	return m, nil
}

func (m Model) handleBoardKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "esc":
		if m.filterQuery != "" {
			m.filterQuery = ""
			m.clampAllSelections()
		} else {
			m.notice = ""
		}
		return m, nil
	case "/":
		m.filtering = true
		return m, nil
	case "r":
		m.notice = ""
		return m, m.startRefresh()
	case "left", "h":
		if m.selectedCol > 0 {
			m.selectedCol--
			m.clampColumnSelection(m.selectedCol)
		}
		return m, nil
	case "right", "l":
		if m.selectedCol < len(CanonicalColumns)-1 {
			m.selectedCol++
			m.clampColumnSelection(m.selectedCol)
		}
		return m, nil
	case "tab":
		m.selectedCol = (m.selectedCol + 1) % len(CanonicalColumns)
		m.clampColumnSelection(m.selectedCol)
		return m, nil
	case "shift+tab":
		m.selectedCol = (m.selectedCol + len(CanonicalColumns) - 1) % len(CanonicalColumns)
		m.clampColumnSelection(m.selectedCol)
		return m, nil
	case "up", "k":
		if m.selectedRow[m.selectedCol] > 0 {
			m.selectedRow[m.selectedCol]--
			m.ensureSelectionVisible()
		}
		return m, nil
	case "down", "j":
		cards := m.FilteredColumnCards(m.selectedCol)
		if m.selectedRow[m.selectedCol] < len(cards)-1 {
			m.selectedRow[m.selectedCol]++
			m.ensureSelectionVisible()
		}
		return m, nil
	case "enter":
		if card, ok := m.SelectedCard(); ok {
			m.detailIssue = card.IssueNumber
			m.mode = modeDetail
			m.recoverErr = ""
		}
		return m, nil
	case "R":
		if card, ok := m.SelectedCard(); ok && card.CanRecover() {
			m.detailIssue = card.IssueNumber
			m.recoverFromDetail = false
			m.recoverChoice = 0
			m.recoverErr = ""
			m.mode = modeRecover
		}
		return m, nil
	}
	return m, nil
}

func (m Model) handleDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "backspace":
		m.mode = modeBoard
		m.detailIssue = 0
		m.recoverErr = ""
		return m, nil
	case "r":
		return m, m.startRefresh()
	case "R", "enter":
		if card, ok := m.detailCard(); ok && card.CanRecover() {
			m.recoverFromDetail = true
			m.recoverChoice = 0
			m.recoverErr = ""
			m.mode = modeRecover
		}
		return m, nil
	}
	return m, nil
}

func (m Model) handleRecoverKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.recovering {
		return m, nil
	}
	switch msg.String() {
	case "esc", "q":
		m.recoverErr = ""
		if m.recoverFromDetail {
			m.mode = modeDetail
		} else {
			m.mode = modeBoard
			m.detailIssue = 0
		}
		return m, nil
	case "1":
		m.recoverChoice = 0
		return m, nil
	case "2":
		m.recoverChoice = 1
		return m, nil
	case "up", "k", "left", "h", "shift+tab":
		m.recoverChoice = (m.recoverChoice + len(RecoveryTargets) - 1) % len(RecoveryTargets)
		return m, nil
	case "down", "j", "right", "l", "tab":
		m.recoverChoice = (m.recoverChoice + 1) % len(RecoveryTargets)
		return m, nil
	case "enter":
		card, ok := m.detailCard()
		if !ok || !card.CanRecover() {
			m.mode = modeBoard
			m.detailIssue = 0
			return m, nil
		}
		target := RecoveryTargets[m.recoverChoice]
		m.recovering = true
		m.recoverErr = ""
		return m, m.recoverIssueCmd(card.IssueNumber, target)
	}
	return m, nil
}

func (m *Model) startRefresh() tea.Cmd {
	if m.loader == nil {
		return nil
	}
	m.loadSeq++
	m.loading = true
	return m.fetchSnapshotCmd(m.loadSeq)
}

func (m Model) fetchSnapshotCmd(seq int) tea.Cmd {
	loader := m.loader
	ctx := m.ctx
	return func() tea.Msg {
		if loader == nil {
			return snapshotLoadedMsg{seq: seq, err: fmt.Errorf("snapshot loader is not configured")}
		}
		snap, err := loader.LoadSnapshot(ctx)
		return snapshotLoadedMsg{seq: seq, snapshot: snap, err: err}
	}
}

func (m Model) recoverIssueCmd(issueNum int, targetStatus string) tea.Cmd {
	recoverFn := m.recoverFn
	ctx := m.ctx
	return func() tea.Msg {
		if recoverFn == nil {
			return recoverResultMsg{
				issueNumber:  issueNum,
				targetStatus: targetStatus,
				err:          fmt.Errorf("human recovery handler is not configured"),
			}
		}
		err := recoverFn(ctx, issueNum, targetStatus)
		return recoverResultMsg{
			issueNumber:  issueNum,
			targetStatus: targetStatus,
			err:          err,
		}
	}
}

func tickRefreshCmd(interval time.Duration) tea.Cmd {
	return tea.Tick(interval, func(time.Time) tea.Msg {
		return refreshTickMsg{}
	})
}

func (m *Model) selectFirstNonEmptyColumn() {
	for i := range CanonicalColumns {
		if len(m.FilteredColumnCards(i)) > 0 {
			m.selectedCol = i
			m.selectedRow[i] = 0
			m.scrollOffset[i] = 0
			return
		}
	}
	m.selectedCol = 0
}

func (m *Model) restoreSelectedIssueInColumn(issueNum int) {
	cards := m.FilteredColumnCards(m.selectedCol)
	for i, c := range cards {
		if c.IssueNumber == issueNum {
			m.selectedRow[m.selectedCol] = i
			m.ensureSelectionVisible()
			return
		}
	}
}

func (m *Model) clampAllSelections() {
	for i := range CanonicalColumns {
		m.clampColumnSelection(i)
	}
	m.ensureSelectionVisible()
}

func (m *Model) clampColumnSelection(colIdx int) {
	if colIdx < 0 || colIdx >= len(CanonicalColumns) {
		return
	}
	cards := m.FilteredColumnCards(colIdx)
	if len(cards) == 0 {
		m.selectedRow[colIdx] = 0
		m.scrollOffset[colIdx] = 0
		return
	}
	if m.selectedRow[colIdx] >= len(cards) {
		m.selectedRow[colIdx] = len(cards) - 1
	}
	if m.selectedRow[colIdx] < 0 {
		m.selectedRow[colIdx] = 0
	}
	m.ensureColumnSelectionVisible(colIdx)
}

func (m *Model) ensureSelectionVisible() {
	m.ensureColumnSelectionVisible(m.selectedCol)
}

func (m *Model) ensureColumnSelectionVisible(colIdx int) {
	maxVisible := m.maxVisibleCardsPerColumn()
	if maxVisible <= 0 {
		maxVisible = 1
	}
	row := m.selectedRow[colIdx]
	if row < m.scrollOffset[colIdx] {
		m.scrollOffset[colIdx] = row
	}
	if row >= m.scrollOffset[colIdx]+maxVisible {
		m.scrollOffset[colIdx] = row - maxVisible + 1
	}
	if m.scrollOffset[colIdx] < 0 {
		m.scrollOffset[colIdx] = 0
	}
}

func (m Model) maxVisibleCardsPerColumn() int {
	// Reserve vertical space for header, banner, column header, and footer.
	avail := m.height - 9
	const cardHeight = 6
	if avail < cardHeight {
		return 1
	}
	return avail / cardHeight
}

func (m *Model) reconcileModalWithSnapshot() {
	if m.mode == modeBoard || m.recovering {
		return
	}
	card, ok := m.detailCard()
	if !ok {
		m.mode = modeBoard
		m.detailIssue = 0
		return
	}
	if m.mode == modeRecover && !card.CanRecover() {
		m.mode = modeDetail
	}
}

func (m Model) detailCard() (Card, bool) {
	if m.snapshot == nil || m.detailIssue <= 0 {
		return Card{}, false
	}
	for _, c := range m.snapshot.Cards {
		if c.IssueNumber == m.detailIssue {
			return c, true
		}
	}
	return Card{}, false
}

// Snapshot returns the latest loaded Data snapshot (nil if not yet loaded).
func (m Model) Snapshot() *Snapshot {
	return m.snapshot
}

// SelectedColumn returns the currently focused column index (0..4).
func (m Model) SelectedColumn() int {
	return m.selectedCol
}

// FilteredColumnCards returns cards in colIdx matching the current filter query.
func (m Model) FilteredColumnCards(colIdx int) []Card {
	if m.snapshot == nil || colIdx < 0 || colIdx >= len(CanonicalColumns) {
		return nil
	}
	status := CanonicalColumns[colIdx].Status
	q := strings.TrimSpace(m.filterQuery)
	var out []Card
	for _, c := range m.snapshot.Cards {
		if c.ColumnStatus != status {
			continue
		}
		if q != "" && !c.MatchesFilter(q) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// SelectedCard returns the currently highlighted card in the focused column, if any.
func (m Model) SelectedCard() (Card, bool) {
	cards := m.FilteredColumnCards(m.selectedCol)
	if len(cards) == 0 {
		return Card{}, false
	}
	row := m.selectedRow[m.selectedCol]
	if row < 0 || row >= len(cards) {
		return Card{}, false
	}
	return cards[row], true
}

// FilterQuery returns the active filter text.
func (m Model) FilterQuery() string {
	return m.filterQuery
}

// IsFiltering reports whether filter input mode is currently active.
func (m Model) IsFiltering() bool {
	return m.filtering
}

// InDetailModal reports whether the card detail modal is currently open.
func (m Model) InDetailModal() bool {
	return m.mode == modeDetail
}

// InRecoverModal reports whether the human recovery modal is currently open.
func (m Model) InRecoverModal() bool {
	return m.mode == modeRecover
}

// SelectedRecoveryTarget returns the currently highlighted target status in the recovery modal.
func (m Model) SelectedRecoveryTarget() string {
	if m.recoverChoice < 0 || m.recoverChoice >= len(RecoveryTargets) {
		return RecoveryTargets[0]
	}
	return RecoveryTargets[m.recoverChoice]
}

// LastError returns the latest non-fatal error string shown on the board.
func (m Model) LastError() string {
	return m.errMsg
}

// Notice returns the latest transient status notice shown on the board.
func (m Model) Notice() string {
	return m.notice
}
