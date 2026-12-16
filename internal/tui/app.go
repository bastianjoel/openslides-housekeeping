package tui

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// Deps carries shared read-only runtime dependencies for tabs and commands.
type Deps struct {
	Ctx  context.Context
	Eng  *housekeeping.Engine
	Cfg  *config.Config
	Send func(tea.Msg)
	// Mirrors lists the configured dockerd registry mirrors. The Docker tab
	// only exists when at least one mirror is configured.
	Mirrors []string
}

func (d Deps) ctx() context.Context {
	if d.Ctx != nil {
		return d.Ctx
	}
	return context.Background()
}

// Tab is one top-level screen of the TUI following pure Elm update semantics.
type Tab interface {
	Name() string
	Init() tea.Cmd
	OnEnter() tea.Cmd
	Update(msg tea.Msg, verbose bool) (Tab, tea.Cmd)
	View(th Theme, width, height int) string
	SpinnerActive() bool
	InterceptsKeys() bool
	ConsumesEsc() bool
	InfoLabel() string
	FooterBindings() []key.Binding
	HelpSections() []helpSection
}

// Minimum grid the layout renders. Below this a centered resize hint appears.
const (
	minTerminalWidth  = 48
	minTerminalHeight = 8
	statusTTL         = 8 * time.Second
)

// Cross-component messages routed through the root Model.
type (
	statusMsg struct {
		text  string
		isErr bool
	}
	statusExpireMsg struct{ seq int }

	confirmRequestMsg struct{ req confirmRequest }

	openURLMsg struct{ url string }

	openURLErrMsg struct {
		url string
		err error
	}

	openInSyncMsg     struct{ branch string }
	openInPinsMsg     struct{ branch string }
	openInFeaturesMsg struct{ branch string }

	dataMutatedMsg struct {
		refreshPRs      bool
		refreshPins     bool
		refreshFeatures bool
	}

	askpassPromptMsg struct {
		prompt string
		reply  chan string
	}
)

func setStatusCmd(text string, isErr bool) tea.Cmd {
	return func() tea.Msg {
		return statusMsg{text: text, isErr: isErr}
	}
}

func requestConfirmCmd(req confirmRequest) tea.Cmd {
	return func() tea.Msg {
		return confirmRequestMsg{req: req}
	}
}

func openURLCmd(url string) tea.Cmd {
	return func() tea.Msg {
		return openURLMsg{url: url}
	}
}

func openInSyncCmd(branch string) tea.Cmd {
	return func() tea.Msg {
		return openInSyncMsg{branch: branch}
	}
}

func openInPinsCmd(branch string) tea.Cmd {
	return func() tea.Msg {
		return openInPinsMsg{branch: branch}
	}
}

func openInFeaturesCmd(branch string) tea.Cmd {
	return func() tea.Msg {
		return openInFeaturesMsg{branch: branch}
	}
}

func dataMutatedCmd(refreshPRs, refreshPins, refreshFeatures bool) tea.Cmd {
	return func() tea.Msg {
		return dataMutatedMsg{refreshPRs: refreshPRs, refreshPins: refreshPins, refreshFeatures: refreshFeatures}
	}
}

// Model is the root Bubble Tea model for the application.
type Model struct {
	deps  Deps
	theme Theme
	tabs  []Tab

	active int
	width  int
	height int

	log activityLog

	spinner        spinner.Model
	spinnerRunning bool

	status      string
	statusIsErr bool
	statusSeq   int

	confirmQueue  []confirmRequest
	activeConfirm *confirmModal
	askpass       *askpassModal
	help          *helpModal
}

// newRootModel constructs the root application model with the standard tabs
// plus the Docker tab when registry mirrors are configured.
func newRootModel(deps Deps) Model {
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	tabs := []Tab{
		newPRsTab(deps),
		newAlignTab(deps),
		newSyncTab(deps),
		newFeatureTab(deps),
	}
	if len(deps.Mirrors) > 0 {
		tabs = append(tabs, newDockerTab(deps))
	}
	return Model{
		deps:    deps,
		theme:   NewTheme(true),
		tabs:    tabs,
		log:     newActivityLog(),
		spinner: sp,
	}
}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		tea.RequestBackgroundColor,
		m.tabs[m.active].Init(),
	}
	if m.deps.Eng != nil && m.deps.Eng.GitHub().Authenticated() {
		for i := range m.tabs {
			if i != m.active {
				if cmd := m.tabs[i].Init(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
	}
	return m.withSpinner(cmds...)
}

func (m Model) working() bool {
	if m.tabs[m.active].SpinnerActive() {
		return true
	}
	for _, tab := range m.tabs {
		if tab.SpinnerActive() {
			return true
		}
	}
	return m.log.open && m.log.activeCount() > 0
}

func (m *Model) withSpinner(cmds ...tea.Cmd) tea.Cmd {
	if m.working() && !m.spinnerRunning {
		m.spinnerRunning = true
		cmds = append(cmds, m.spinner.Tick)
	}
	return tea.Batch(cmds...)
}

func (m *Model) setStatus(text string, isErr bool) tea.Cmd {
	m.status = text
	m.statusIsErr = isErr
	m.statusSeq++
	if text == "" || isErr {
		return nil
	}
	seq := m.statusSeq
	return tea.Tick(statusTTL, func(time.Time) tea.Msg {
		return statusExpireMsg{seq: seq}
	})
}

func (m *Model) enqueueConfirm(req confirmRequest) {
	if m.activeConfirm == nil {
		m.activeConfirm = newConfirmModal(req)
		return
	}
	m.confirmQueue = append(m.confirmQueue, req)
}

func (m *Model) advanceConfirmQueue() {
	if len(m.confirmQueue) == 0 {
		m.activeConfirm = nil
		return
	}
	next := m.confirmQueue[0]
	m.confirmQueue = m.confirmQueue[1:]
	m.activeConfirm = newConfirmModal(next)
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if next, cmd, handled := m.handleSystemMsg(msg); handled {
		return next, cmd
	}
	if next, cmd, handled := m.handleDomainMsg(msg); handled {
		return next, cmd
	}
	if next, cmd, handled := m.handleInputMsg(msg); handled {
		return next, cmd
	}

	// Broadcast non-input async messages to all tabs so background work on
	// inactive tabs completes smoothly.
	var cmds []tea.Cmd
	for i := range m.tabs {
		updated, cmd := m.tabs[i].Update(msg, m.log.open)
		m.tabs[i] = updated
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	m.syncWorkflowSnapshot()
	return m, m.withSpinner(cmds...)
}

func (m Model) handleSystemMsg(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil, true
	case tea.BackgroundColorMsg:
		m.theme = NewTheme(msg.IsDark())
		return m, nil, true
	case spinner.TickMsg:
		return m.handleSpinnerTick(msg)
	default:
		return m.handleStatusOrLinkMsg(msg)
	}
}

func (m Model) handleStatusOrLinkMsg(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case statusMsg:
		return m, m.setStatus(msg.text, msg.isErr), true
	case statusExpireMsg:
		if msg.seq == m.statusSeq && !m.statusIsErr {
			m.status = ""
		}
		return m, nil, true
	case confirmRequestMsg:
		m.enqueueConfirm(msg.req)
		return m, nil, true
	case openURLMsg:
		return m, m.withSpinner(openBrowserCmd(msg.url), m.setStatus("opened "+msg.url, false)), true
	case openURLErrMsg:
		return m, m.setStatus(fmt.Sprintf("open %s: %v", msg.url, msg.err), true), true
	default:
		return m, nil, false
	}
}

func (m Model) handleDomainMsg(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case openInSyncMsg:
		next, cmd := m.handleOpenInSync(msg)
		return next, cmd, true
	case openInPinsMsg:
		next, cmd := m.handleOpenInPins(msg)
		return next, cmd, true
	case openInFeaturesMsg:
		next, cmd := m.handleOpenInFeatures(msg)
		return next, cmd, true
	case dataMutatedMsg:
		m.syncWorkflowSnapshot()
		return m, m.handleDataMutated(msg), true
	case askpassPromptMsg:
		m.askpass = newAskpassModal(msg.prompt, msg.reply)
		return m, nil, true
	case logRequestMsg:
		m.log.addRequest(msg.ev)
		return m, m.withSpinner(), true
	case logActionMsg:
		m.log.handleAction(msg)
		return m, m.withSpinner(), true
	case logInfoMsg:
		m.log.addInfo(string(msg))
		return m, nil, true
	default:
		return m, nil, false
	}
}

func (m Model) handleInputMsg(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		next, cmd := m.handlePaste(msg)
		return next, cmd, true
	case tea.MouseClickMsg:
		next, cmd := m.handleMouseClick(msg)
		return next, cmd, true
	case tea.MouseWheelMsg:
		next, cmd := m.handleMouseWheel(msg)
		return next, cmd, true
	case tea.KeyPressMsg:
		next, cmd := m.handleKey(msg)
		return next, cmd, true
	default:
		return m, nil, false
	}
}

func (m Model) handleSpinnerTick(msg spinner.TickMsg) (tea.Model, tea.Cmd, bool) {
	if !m.working() {
		m.spinnerRunning = false
		return m, nil, true
	}
	var cmd tea.Cmd
	m.spinner, cmd = m.spinner.Update(msg)
	return m, cmd, true
}

func (m Model) handleOpenInSync(msg openInSyncMsg) (tea.Model, tea.Cmd) {
	if len(m.tabs) <= 2 {
		return m, nil
	}
	if st, ok := m.tabs[2].(*syncTab); ok {
		st.SetBranch(msg.branch)
		m.tabs[2] = st
	}
	m.syncWorkflowSnapshot()
	m, cmd := m.setActive(2)
	statusCmd := m.setStatus("branch "+msg.branch+" loaded in Sync", false)
	return m, m.withSpinner(cmd, statusCmd)
}

func (m Model) handleOpenInPins(msg openInPinsMsg) (tea.Model, tea.Cmd) {
	if len(m.tabs) <= 1 {
		return m, nil
	}
	var selectCmd tea.Cmd
	if at, ok := m.tabs[1].(*alignTab); ok {
		selectCmd = at.SelectBranch(msg.branch)
		m.tabs[1] = at
	}
	m.syncWorkflowSnapshot()
	m, cmd := m.setActive(1)
	label := "opened Pins"
	if msg.branch != "" {
		label = "branch " + msg.branch + " opened in Pins"
	}
	statusCmd := m.setStatus(label, false)
	return m, m.withSpinner(cmd, selectCmd, statusCmd)
}

func (m Model) handleOpenInFeatures(msg openInFeaturesMsg) (tea.Model, tea.Cmd) {
	if len(m.tabs) <= 3 {
		return m, nil
	}
	if ft, ok := m.tabs[3].(*featureTab); ok {
		ft.FilterBranch(msg.branch)
		m.tabs[3] = ft
	}
	m.syncWorkflowSnapshot()
	m, cmd := m.setActive(3)
	label := "opened Features"
	if msg.branch != "" {
		label = "Features filtered to " + msg.branch
	}
	statusCmd := m.setStatus(label, false)
	return m, m.withSpinner(cmd, statusCmd)
}

func (m Model) handleDataMutated(msg dataMutatedMsg) tea.Cmd {
	var cmds []tea.Cmd
	if msg.refreshPRs && len(m.tabs) > 0 {
		if pt, ok := m.tabs[0].(*prsTab); ok && !pt.loading {
			var c tea.Cmd
			m.tabs[0], c = pt.startReload()
			cmds = append(cmds, c)
		}
	}
	if msg.refreshPins && len(m.tabs) > 1 {
		if at, ok := m.tabs[1].(*alignTab); ok && !at.loading {
			var c tea.Cmd
			m.tabs[1], c = at.refreshAfterMutation()
			cmds = append(cmds, c)
		}
	}
	if msg.refreshFeatures && len(m.tabs) > 3 {
		if ft, ok := m.tabs[3].(*featureTab); ok && !ft.loading {
			cmds = append(cmds, ft.refreshCmd())
		}
	}
	return m.withSpinner(cmds...)
}

func (m Model) syncWorkflowSnapshot() {
	var snap workflowSnapshot
	if len(m.tabs) > 0 {
		if pt, ok := m.tabs[0].(*prsTab); ok {
			snap.PRs = pt.entries
			snap.PRsLoaded = !pt.last.IsZero() && !pt.fromCache || len(pt.entries) > 0
		}
	}
	if len(m.tabs) > 1 {
		if at, ok := m.tabs[1].(*alignTab); ok {
			snap.Reports = at.reports
		}
	}
	if len(m.tabs) > 3 {
		if ft, ok := m.tabs[3].(*featureTab); ok {
			snap.Features = ft.branches
			snap.FeaturesLoaded = !ft.updated.IsZero() || len(ft.branches) > 0
		}
	}
	for _, tab := range m.tabs {
		switch t := tab.(type) {
		case *prsTab:
			t.wf = snap
		case *alignTab:
			t.wf = snap
		case *syncTab:
			t.wf = snap
		case *featureTab:
			t.wf = snap
		}
	}
}

func (m Model) handlePaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	if m.askpass != nil {
		_, _, cmd := m.askpass.Update(msg)
		return m, cmd
	}
	if m.hasModal() {
		return m, nil
	}
	return m.routeToActive(msg)
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if next, cmd, handled := m.handleModalKey(msg); handled {
		return next, cmd
	}
	if key.Matches(msg, globalKeys.ForceQuit) {
		return m, tea.Quit
	}
	if next, cmd, handled := m.handleFocusedLogKey(msg); handled {
		return next, cmd
	}
	if m.tabs[m.active].InterceptsKeys() {
		return m.routeToActive(msg)
	}
	if next, cmd, handled := m.handleGlobalShortcut(msg); handled {
		return next, cmd
	}
	return m.routeToActive(msg)
}

func (m Model) handleModalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if m.askpass != nil {
		done, answer, cmd := m.askpass.Update(msg)
		if done {
			reply := m.askpass.reply
			m.askpass = nil
			if reply != nil {
				reply <- answer
			}
			return m, nil, true
		}
		return m, cmd, true
	}
	if m.activeConfirm != nil {
		switch m.activeConfirm.Update(msg) {
		case confirmAccepted:
			cmd := m.activeConfirm.req.OnConfirm
			m.advanceConfirmQueue()
			return m, m.withSpinner(cmd), true
		case confirmDeclined:
			cmd := m.activeConfirm.req.OnCancel
			m.advanceConfirmQueue()
			statusCmd := m.setStatus("cancelled", false)
			return m, m.withSpinner(cmd, statusCmd), true
		default:
			return m, nil, true
		}
	}
	if m.help != nil {
		closeHelp, cmd := m.help.Update(msg)
		if closeHelp {
			m.help = nil
			return m, nil, true
		}
		return m, cmd, true
	}
	return m, nil, false
}

func (m Model) handleFocusedLogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if !m.log.open || !m.log.focused {
		return m, nil, false
	}
	switch {
	case key.Matches(msg, logKeys.Unfocus):
		m.log.focused = false
		return m, nil, true
	case key.Matches(msg, globalKeys.ToggleLog):
		m.log.open = false
		m.log.focused = false
		return m, nil, true
	case key.Matches(msg, globalKeys.Quit):
		return m, tea.Quit, true
	case key.Matches(msg, globalKeys.Help):
		m.openHelp()
		return m, nil, true
	default:
		var cmd tea.Cmd
		m.log, cmd = m.log.Update(msg)
		return m, cmd, true
	}
}

func (m Model) handleGlobalShortcut(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	tabKeys := [5]key.Binding{globalKeys.Tab1, globalKeys.Tab2, globalKeys.Tab3, globalKeys.Tab4, globalKeys.Tab5}
	for i, b := range tabKeys {
		if i >= len(m.tabs) {
			break
		}
		if key.Matches(msg, b) {
			next, cmd := m.setActive(i)
			return next, cmd, true
		}
	}
	switch {
	case key.Matches(msg, globalKeys.NextTab):
		next, cmd := m.setActive((m.active + 1) % len(m.tabs))
		return next, cmd, true
	case key.Matches(msg, globalKeys.PrevTab):
		next, cmd := m.setActive((m.active + len(m.tabs) - 1) % len(m.tabs))
		return next, cmd, true
	}
	return m.handleChromeActionKey(msg)
}

func (m Model) handleChromeActionKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	switch {
	case key.Matches(msg, globalKeys.Quit):
		return m, tea.Quit, true
	case key.Matches(msg, globalKeys.Help):
		m.openHelp()
		return m, nil, true
	case key.Matches(msg, globalKeys.ToggleLog):
		m.log.open = !m.log.open
		if !m.log.open {
			m.log.focused = false
		}
		return m, nil, true
	case key.Matches(msg, globalKeys.FocusLog):
		m.log.open = true
		m.log.focused = !m.log.focused
		return m, nil, true
	default:
		return m, nil, false
	}
}

func (m *Model) openHelp() {
	sections := append([]helpSection{}, m.tabs[m.active].HelpSections()...)
	if m.log.open {
		sections = append(sections, helpSection{
			Title:    "Activity Log",
			Bindings: []key.Binding{globalKeys.FocusLog, logKeys.CycleFilter, logKeys.Clear, logKeys.Unfocus},
		})
	}
	sections = append(sections, globalHelpSection(len(m.tabs)))
	m.help = newHelpModal(m.tabs[m.active].Name(), sections)
}

func (m Model) hasModal() bool {
	return m.askpass != nil || m.activeConfirm != nil || m.help != nil
}

func (m Model) gridTooSmall() bool {
	return m.width < minTerminalWidth || m.height < minTerminalHeight
}

func (m Model) chromeMetrics() (header string, headerH, contentH int, hits []tabHitZone) {
	header, hits = renderHeader(m.theme, m.deps.Cfg.Org, m.deps.Eng.GitHub().Authenticated(), m.tabs, m.active, m.width)
	headerH = lipgloss.Height(header)
	contentH = m.contentHeight(headerH)
	return header, headerH, contentH, hits
}

func (m Model) inLogRegion(y, headerH, contentH int) bool {
	if !m.log.open {
		return false
	}
	tabH := max(1, contentH-m.log.paneHeight(contentH))
	return y >= headerH+tabH && y < headerH+contentH
}

func (m Model) tabHitAt(hits []tabHitZone, x, y int) (int, bool) {
	for _, h := range hits {
		if y == h.Y && x >= h.X1 && x < h.X2 {
			return h.Index, true
		}
	}
	return 0, false
}

func (m Model) handleMouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	mouse := msg.Mouse()
	if m.hasModal() || mouse.Button != tea.MouseLeft || m.gridTooSmall() {
		return m, nil
	}
	_, headerH, contentH, hits := m.chromeMetrics()
	if idx, ok := m.tabHitAt(hits, mouse.X, mouse.Y); ok {
		m.log.focused = false
		return m.setActive(idx)
	}
	if m.inLogRegion(mouse.Y, headerH, contentH) {
		m.log.focused = true
		return m, nil
	}
	m.log.focused = false
	if mouse.Y >= headerH && mouse.Y < headerH+contentH {
		rel := mouse
		rel.Y = mouse.Y - headerH
		return m.routeToActive(tea.MouseClickMsg(rel))
	}
	return m, nil
}

func (m Model) handleMouseWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	if m.help != nil {
		_, cmd := m.help.Update(msg)
		return m, cmd
	}
	if m.askpass != nil || m.activeConfirm != nil || m.gridTooSmall() {
		return m, nil
	}
	_, headerH, contentH, _ := m.chromeMetrics()
	mouse := msg.Mouse()
	if m.log.open && (m.log.focused || m.inLogRegion(mouse.Y, headerH, contentH)) {
		var cmd tea.Cmd
		m.log, cmd = m.log.Update(msg)
		return m, cmd
	}
	if mouse.Y >= headerH && mouse.Y < headerH+contentH {
		rel := mouse
		rel.Y = mouse.Y - headerH
		return m.routeToActive(tea.MouseWheelMsg(rel))
	}
	return m, nil
}

func (m Model) routeToActive(msg tea.Msg) (tea.Model, tea.Cmd) {
	updated, cmd := m.tabs[m.active].Update(msg, m.log.open)
	m.tabs[m.active] = updated
	return m, m.withSpinner(cmd)
}

func (m Model) setActive(idx int) (Model, tea.Cmd) {
	if idx < 0 || idx >= len(m.tabs) || idx == m.active {
		return m, nil
	}
	m.active = idx
	m.log.focused = false
	m.syncWorkflowSnapshot()
	cmd := m.tabs[idx].OnEnter()
	return m, m.withSpinner(cmd)
}

func (m Model) contentHeight(headerH int) int {
	footerH := 3 // hairline + status row + hints row
	h := m.height - headerH - footerH
	if h < 1 {
		return 1
	}
	return h
}

// View implements tea.Model.
func (m Model) View() tea.View {
	v := tea.NewView(m.layout())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.active >= 0 && m.active < len(m.tabs) {
		v.WindowTitle = "OpenSlides Housekeeping — " + m.tabs[m.active].Name()
	}
	if m.working() {
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, 0)
	}
	return v
}

func (m Model) layout() string {
	if m.width == 0 || m.height == 0 {
		return "starting…"
	}
	if m.gridTooSmall() {
		hint := fmt.Sprintf("terminal too small — need at least %d×%d (now %d×%d), resize to continue",
			minTerminalWidth, minTerminalHeight, m.width, m.height)
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.theme.Dim.Render(hint))
	}

	header, _, contentH, _ := m.chromeMetrics()
	content := m.renderContentArea(contentH)
	footer := renderFooter(
		m.theme,
		m.width,
		m.working(),
		m.spinner.View(),
		m.status,
		m.statusIsErr,
		m.tabs[m.active].InfoLabel(),
		m.activeFooterBindings(),
	)

	return fitLines(lipgloss.JoinVertical(lipgloss.Left, header, content, footer), m.height)
}

func (m Model) renderContentArea(contentH int) string {
	switch {
	case m.askpass != nil:
		return m.askpass.View(m.theme, m.width, contentH)
	case m.activeConfirm != nil:
		return m.activeConfirm.View(m.theme, m.width, contentH)
	case m.help != nil:
		return m.help.View(m.theme, m.width, contentH)
	}
	var content string
	if m.log.open {
		paneH := m.log.paneHeight(contentH)
		tabH := max(1, contentH-paneH)
		tabView := m.tabs[m.active].View(m.theme, m.width, tabH)
		logView := m.log.View(m.theme, m.width, paneH, m.spinner.View())
		content = lipgloss.JoinVertical(lipgloss.Left, tabView, logView)
	} else {
		content = m.tabs[m.active].View(m.theme, m.width, contentH)
	}
	return fitLines(content, contentH)
}

func (m Model) activeFooterBindings() []key.Binding {
	if m.log.open && m.log.focused {
		return []key.Binding{
			navKeys.Down,
			logKeys.CycleFilter,
			logKeys.Clear,
			logKeys.Unfocus,
			globalKeys.ToggleLog,
		}
	}
	return m.tabs[m.active].FooterBindings()
}

func openBrowserCmd(url string) tea.Cmd {
	return func() tea.Msg {
		var cmd *exec.Cmd
		switch runtime.GOOS {
		case "darwin":
			cmd = exec.Command("open", url)
		case "windows":
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
		default:
			cmd = exec.Command("xdg-open", url)
		}
		if err := cmd.Start(); err != nil {
			return openURLErrMsg{url: url, err: err}
		}
		return nil
	}
}
