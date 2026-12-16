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

	openInSyncMsg struct{ branch string }

	dataMutatedMsg struct {
		refreshPRs  bool
		refreshPins bool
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

func dataMutatedCmd(refreshPRs, refreshPins bool) tea.Cmd {
	return func() tea.Msg {
		return dataMutatedMsg{refreshPRs: refreshPRs, refreshPins: refreshPins}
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

// newRootModel constructs the root application model with all four tabs.
func newRootModel(deps Deps) Model {
	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot))
	tabs := []Tab{
		newPRsTab(deps),
		newAlignTab(deps),
		newSyncTab(deps),
		newFeatureTab(deps),
	}
	return Model{
		deps:    deps,
		theme:   NewTheme(true),
		tabs:    tabs,
		log:     newActivityLog(),
		spinner: sp,
	}
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		tea.RequestBackgroundColor,
		m.tabs[m.active].Init(),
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

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.BackgroundColorMsg:
		m.theme = NewTheme(msg.IsDark())
		return m, nil

	case spinner.TickMsg:
		if !m.working() {
			m.spinnerRunning = false
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case statusMsg:
		return m, m.setStatus(msg.text, msg.isErr)

	case statusExpireMsg:
		if msg.seq == m.statusSeq && !m.statusIsErr {
			m.status = ""
		}
		return m, nil

	case confirmRequestMsg:
		m.enqueueConfirm(msg.req)
		return m, nil

	case openURLMsg:
		return m, m.withSpinner(openBrowserCmd(msg.url), m.setStatus("opened "+msg.url, false))

	case openURLErrMsg:
		return m, m.setStatus(fmt.Sprintf("open %s: %v", msg.url, msg.err), true)

	case openInSyncMsg:
		if len(m.tabs) > 2 {
			if st, ok := m.tabs[2].(*syncTab); ok {
				st.SetBranch(msg.branch)
				m.tabs[2] = st
			}
			var cmd tea.Cmd
			m, cmd = m.setActive(2)
			statusCmd := m.setStatus("branch "+msg.branch+" loaded in Sync", false)
			return m, m.withSpinner(cmd, statusCmd)
		}
		return m, nil

	case dataMutatedMsg:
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
		return m, m.withSpinner(cmds...)

	case askpassPromptMsg:
		m.askpass = newAskpassModal(msg.prompt, msg.reply)
		return m, nil

	case logRequestMsg:
		m.log.addRequest(msg.ev)
		return m, m.withSpinner()

	case logActionMsg:
		m.log.handleAction(msg)
		return m, m.withSpinner()

	case logInfoMsg:
		m.log.addInfo(string(msg))
		return m, nil

	case tea.PasteMsg:
		if m.askpass != nil {
			_, _, cmd := m.askpass.Update(msg)
			return m, cmd
		}
		if m.activeConfirm != nil || m.help != nil {
			return m, nil
		}
		return m.routeToActive(msg)

	case tea.MouseClickMsg:
		return m.handleMouseClick(msg)

	case tea.MouseWheelMsg:
		return m.handleMouseWheel(msg)

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	// Broadcast non-input async messages to all tabs so background work on
	// inactive tabs completes and updates badges smoothly.
	var cmds []tea.Cmd
	for i := range m.tabs {
		updated, cmd := m.tabs[i].Update(msg, m.log.open)
		m.tabs[i] = updated
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return m, m.withSpinner(cmds...)
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// 1. SSH passphrase prompt has highest modal priority.
	if m.askpass != nil {
		done, answer, cmd := m.askpass.Update(msg)
		if done {
			reply := m.askpass.reply
			m.askpass = nil
			if reply != nil {
				reply <- answer
			}
			return m, nil
		}
		return m, cmd
	}

	// 2. Active confirmation modal.
	if m.activeConfirm != nil {
		switch m.activeConfirm.Update(msg) {
		case confirmAccepted:
			cmd := m.activeConfirm.req.OnConfirm
			m.advanceConfirmQueue()
			return m, m.withSpinner(cmd)
		case confirmDeclined:
			cmd := m.activeConfirm.req.OnCancel
			m.advanceConfirmQueue()
			statusCmd := m.setStatus("cancelled", false)
			return m, m.withSpinner(cmd, statusCmd)
		default:
			return m, nil
		}
	}

	// 3. Help overlay.
	if m.help != nil {
		closeHelp, cmd := m.help.Update(msg)
		if closeHelp {
			m.help = nil
			return m, nil
		}
		return m, cmd
	}

	// 4. Universal Ctrl+C force quit always works.
	if key.Matches(msg, globalKeys.ForceQuit) {
		return m, tea.Quit
	}

	// 5. Focused Activity Log drawer captures navigation/filter keys.
	if m.log.open && m.log.focused {
		if key.Matches(msg, logKeys.Unfocus) {
			m.log.focused = false
			return m, nil
		}
		if key.Matches(msg, globalKeys.ToggleLog) {
			m.log.open = false
			m.log.focused = false
			return m, nil
		}
		if key.Matches(msg, globalKeys.Quit) {
			return m, tea.Quit
		}
		if key.Matches(msg, globalKeys.Help) {
			m.openHelp()
			return m, nil
		}
		var cmd tea.Cmd
		m.log, cmd = m.log.Update(msg)
		return m, cmd
	}

	// 6. Active tab text inputs / filter bars intercept typing keys first.
	if m.tabs[m.active].InterceptsKeys() {
		return m.routeToActive(msg)
	}

	// 7. Global chrome shortcuts.
	switch {
	case key.Matches(msg, globalKeys.Quit):
		return m, tea.Quit
	case key.Matches(msg, globalKeys.Help):
		m.openHelp()
		return m, nil
	case key.Matches(msg, globalKeys.Tab1):
		return m.setActive(0)
	case key.Matches(msg, globalKeys.Tab2):
		return m.setActive(1)
	case key.Matches(msg, globalKeys.Tab3):
		return m.setActive(2)
	case key.Matches(msg, globalKeys.Tab4):
		return m.setActive(3)
	case key.Matches(msg, globalKeys.NextTab):
		return m.setActive((m.active + 1) % len(m.tabs))
	case key.Matches(msg, globalKeys.PrevTab):
		return m.setActive((m.active + len(m.tabs) - 1) % len(m.tabs))
	case key.Matches(msg, globalKeys.ToggleLog):
		m.log.open = !m.log.open
		if !m.log.open {
			m.log.focused = false
		}
		return m, nil
	case key.Matches(msg, globalKeys.FocusLog):
		if !m.log.open {
			m.log.open = true
		}
		m.log.focused = !m.log.focused
		return m, nil
	}

	return m.routeToActive(msg)
}

func (m *Model) openHelp() {
	sections := append([]helpSection{}, m.tabs[m.active].HelpSections()...)
	if m.log.open {
		sections = append(sections, helpSection{
			Title:    "Activity Log",
			Bindings: []key.Binding{globalKeys.FocusLog, logKeys.CycleFilter, logKeys.Clear, logKeys.Unfocus},
		})
	}
	sections = append(sections, globalHelpSection())
	m.help = newHelpModal(m.tabs[m.active].Name(), sections)
}

func (m Model) handleMouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if m.askpass != nil || m.activeConfirm != nil || m.help != nil {
		return m, nil
	}
	mouse := msg.Mouse()
	if mouse.Button != tea.MouseLeft {
		return m, nil
	}
	if m.width < minTerminalWidth || m.height < minTerminalHeight {
		return m, nil
	}

	headerStr, hits := renderHeader(m.theme, m.deps.Cfg.Org, m.deps.Eng.GitHub().Authenticated(), m.tabs, m.active, m.width)
	headerH := lipgloss.Height(headerStr)
	for _, h := range hits {
		if mouse.Y == h.Y && mouse.X >= h.X1 && mouse.X < h.X2 {
			m.log.focused = false
			return m.setActive(h.Index)
		}
	}

	contentH := m.contentHeight(headerH)
	if m.log.open {
		paneH := m.log.paneHeight(contentH)
		tabH := max(1, contentH-paneH)
		if mouse.Y >= headerH+tabH && mouse.Y < headerH+contentH {
			m.log.focused = true
			return m, nil
		}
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
	if m.askpass != nil || m.activeConfirm != nil {
		return m, nil
	}
	if m.width < minTerminalWidth || m.height < minTerminalHeight {
		return m, nil
	}
	headerStr, _ := renderHeader(m.theme, m.deps.Cfg.Org, m.deps.Eng.GitHub().Authenticated(), m.tabs, m.active, m.width)
	headerH := lipgloss.Height(headerStr)
	contentH := m.contentHeight(headerH)
	mouse := msg.Mouse()

	if m.log.open {
		paneH := m.log.paneHeight(contentH)
		tabH := max(1, contentH-paneH)
		if m.log.focused || (mouse.Y >= headerH+tabH && mouse.Y < headerH+contentH) {
			var cmd tea.Cmd
			m.log, cmd = m.log.Update(msg)
			return m, cmd
		}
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
	if m.width < minTerminalWidth || m.height < minTerminalHeight {
		hint := fmt.Sprintf("terminal too small — need at least %d×%d (now %d×%d), resize to continue",
			minTerminalWidth, minTerminalHeight, m.width, m.height)
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.theme.Dim.Render(hint))
	}

	header, _ := renderHeader(m.theme, m.deps.Cfg.Org, m.deps.Eng.GitHub().Authenticated(), m.tabs, m.active, m.width)
	headerH := lipgloss.Height(header)
	contentH := m.contentHeight(headerH)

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
	content = fitLines(content, contentH)

	if m.askpass != nil {
		content = m.askpass.View(m.theme, m.width, contentH)
	} else if m.activeConfirm != nil {
		content = m.activeConfirm.View(m.theme, m.width, contentH)
	} else if m.help != nil {
		content = m.help.View(m.theme, m.width, contentH)
	}

	bindings := m.tabs[m.active].FooterBindings()
	if m.log.open && m.log.focused {
		bindings = []key.Binding{
			navKeys.Down,
			logKeys.CycleFilter,
			logKeys.Clear,
			logKeys.Unfocus,
			globalKeys.ToggleLog,
		}
	}
	footer := renderFooter(
		m.theme,
		m.width,
		m.working(),
		m.spinner.View(),
		m.status,
		m.statusIsErr,
		m.tabs[m.active].InfoLabel(),
		bindings,
	)

	return fitLines(lipgloss.JoinVertical(lipgloss.Left, header, content, footer), m.height)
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
