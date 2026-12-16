// Package tui implements the interactive bubbletea interface of the
// housekeeping tool.
package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/OpenSlides/openslides-housekeeping/internal/askpass"
	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// UI is the shared context handed to every tab.
type UI struct {
	Eng *housekeeping.Engine
	Cfg *config.Config

	// Send delivers a message to the program (set by Run).
	Send func(tea.Msg)
	// SetStatus updates the global status line.
	SetStatus func(msg string, isErr bool)
	// Confirm asks the user for confirmation before running the command.
	// cancel (may be nil) is invoked when the user declines.
	Confirm func(text string, run tea.Cmd, cancel func())
	// OpenURL opens a URL in the browser (best effort).
	OpenURL func(url string)
}

// Tab is one pane of the TUI.
type Tab interface {
	Name() string
	Help() string
	Init() tea.Cmd
	Update(tea.Msg) (tea.Model, tea.Cmd)
	View(width, height int) string
	SpinnerActive() bool
	// InterceptsKeys reports whether the tab wants to consume key presses
	// before the global shortcuts (e.g. while typing text).
	InterceptsKeys() bool
	// ConsumesEsc reports whether esc belongs to the tab (e.g. leaving a
	// detail view) instead of quitting the program.
	ConsumesEsc() bool
	// OnEnter is called when the tab becomes active.
	OnEnter() tea.Cmd
	// InfoLabel returns a short dim label for the footer (e.g. the time of
	// the last update). Empty hides it.
	InfoLabel() string
}

type spinnerTickMsg time.Time

func spinnerTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg {
		return spinnerTickMsg(t)
	})
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Model is the root model of the TUI.
type Model struct {
	ui   *UI
	st   *rootState
	tabs []Tab

	active        int
	width, height int
}

// rootState holds state that is mutated from closures outside of Update and
// therefore lives behind a pointer shared with the program's model copy.
type rootState struct {
	status        string
	statusIsErr   bool
	help          bool
	confirmText   string
	confirmRun    tea.Cmd
	confirmCancel func()
	spinnerIdx    int

	// askpass is set while an ssh passphrase prompt is open.
	askpassPrompt string
	askpassBuf    []rune
	askpassReply  chan string
}

// askpassPromptMsg asks the root model to collect an SSH passphrase.
type askpassPromptMsg struct {
	prompt string
	reply  chan string
}

// Run starts the TUI.
func Run(_ context.Context, eng *housekeeping.Engine) error {
	ui := &UI{Eng: eng, Cfg: eng.GitHub().Cfg()}
	m := &Model{
		ui:   ui,
		st:   &rootState{},
		tabs: []Tab{newPRsTab(ui), newAlignTab(ui), newSyncTab(ui)},
	}

	// Route SSH passphrase prompts from git subprocesses into the UI.
	stopAskpass, err := askpass.Serve(func(prompt string) (string, error) {
		reply := make(chan string, 1)
		ui.Send(askpassPromptMsg{prompt: prompt, reply: reply})
		select {
		case answer := <-reply:
			return answer, nil
		case <-time.After(5 * time.Minute):
			return "", fmt.Errorf("no answer to the passphrase prompt within 5 minutes")
		}
	})
	if err != nil {
		return fmt.Errorf("start ssh passphrase prompt service: %w", err)
	}
	defer stopAskpass()

	p := tea.NewProgram(m, tea.WithAltScreen())
	ui.Send = p.Send
	ui.SetStatus = func(msg string, isErr bool) {
		m.st.status = msg
		m.st.statusIsErr = isErr
	}
	ui.Confirm = func(text string, run tea.Cmd, cancel func()) {
		m.st.confirmText = text
		m.st.confirmRun = run
		m.st.confirmCancel = cancel
	}
	ui.OpenURL = openURL

	if _, err := p.Run(); err != nil {
		return fmt.Errorf("tui: %w", err)
	}
	return nil
}

func openURL(url string) {
	go func() {
		_ = exec.Command("xdg-open", url).Start()
	}()
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(spinnerTick(), m.tabs[m.active].Init())
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case askpassPromptMsg:
		m.st.askpassPrompt = msg.prompt
		m.st.askpassBuf = nil
		m.st.askpassReply = msg.reply
		return m, nil

	case spinnerTickMsg:
		m.st.spinnerIdx++
		return m, spinnerTick()
	}

	if key, ok := msg.(tea.KeyMsg); ok {
		// An open passphrase prompt swallows everything.
		if m.st.askpassPrompt != "" {
			return m.updateAskpass(key)
		}
		// Help overlay swallows everything.
		if m.st.help {
			m.st.help = false
			return m, nil
		}
		// Confirmation overlay has priority.
		if m.st.confirmText != "" {
			return m.updateConfirm(key)
		}
		if key.String() == "ctrl+c" {
			return m, tea.Quit
		}
		// Let tabs consume keys first (e.g. text input).
		if m.tabs[m.active].InterceptsKeys() {
			return m.routeKey(key)
		}
		switch key.String() {
		case "q":
			return m, tea.Quit
		case "esc":
			if m.tabs[m.active].ConsumesEsc() {
				return m.routeKey(key)
			}
			return m, tea.Quit
		case "?":
			m.st.help = true
			return m, nil
		case "1":
			return m.setActive(0)
		case "2":
			return m.setActive(1)
		case "3":
			return m.setActive(2)
		case "tab":
			return m.setActive((m.active + 1) % len(m.tabs))
		case "shift+tab":
			return m.setActive((m.active + len(m.tabs) - 1) % len(m.tabs))
		}
		return m.routeKey(key)
	}

	// Everything else goes to the active tab.
	tab, cmd := m.tabs[m.active].Update(msg)
	_ = tab
	return m, cmd
}

func (m Model) updateAskpass(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "enter":
		return m, m.answerAskpass(string(m.st.askpassBuf))
	case "esc":
		// Cancel: an empty answer makes ssh fail the authentication.
		return m, m.answerAskpass("")
	case "backspace":
		if n := len(m.st.askpassBuf); n > 0 {
			m.st.askpassBuf = m.st.askpassBuf[:n-1]
		}
		return m, nil
	default:
		if len(key.Runes) > 0 {
			m.st.askpassBuf = append(m.st.askpassBuf, key.Runes...)
		}
		return m, nil
	}
}

func (m Model) answerAskpass(answer string) tea.Cmd {
	reply := m.st.askpassReply
	m.st.askpassPrompt = ""
	m.st.askpassBuf = nil
	m.st.askpassReply = nil
	if reply != nil {
		reply <- answer
	}
	return nil
}

func (m Model) updateConfirm(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "y", "Y", "enter":
		run := m.st.confirmRun
		cancel := m.st.confirmCancel
		m.st.confirmText = ""
		m.st.confirmRun = nil
		m.st.confirmCancel = nil
		_ = cancel
		return m, run
	case "n", "N", "esc":
		cancel := m.st.confirmCancel
		m.st.confirmText = ""
		m.st.confirmRun = nil
		m.st.confirmCancel = nil
		m.st.status = "cancelled"
		m.st.statusIsErr = false
		if cancel != nil {
			cancel()
		}
		return m, nil
	}
	return m, nil
}

func (m Model) routeKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	tab, cmd := m.tabs[m.active].Update(key)
	_ = tab
	return m, cmd
}

func (m Model) setActive(idx int) (tea.Model, tea.Cmd) {
	if idx == m.active {
		return m, nil
	}
	m.active = idx
	m.st.status = ""
	cmd := m.tabs[idx].OnEnter()
	return m, cmd
}

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return "starting…"
	}

	header := m.renderHeader()
	footer := m.renderFooter()

	contentHeight := m.height - lipgloss.Height(header) - lipgloss.Height(footer)
	if contentHeight < 3 {
		contentHeight = 3
	}
	content := m.tabs[m.active].View(m.width, contentHeight)

	if m.st.askpassPrompt != "" {
		masked := strings.Repeat("•", len(m.st.askpassBuf))
		content = renderOverlay(m.width, contentHeight, content,
			"SSH key passphrase",
			m.st.askpassPrompt+"\n\n"+masked+"▏\n\nenter: ok · esc: cancel (auth fails)")
	} else if m.st.confirmText != "" {
		content = renderOverlay(m.width, contentHeight, content,
			m.st.confirmText, "y: confirm   n/esc: cancel")
	} else if m.st.help {
		content = renderOverlay(m.width, contentHeight, content,
			"Help — "+m.tabs[m.active].Name(),
			m.tabs[m.active].Help()+"\n\nGlobal: 1/2/3 or tab: switch panes · ?: help · ctrl+c: quit\n\nany key closes this help")
	}

	return lipgloss.JoinVertical(lipgloss.Left, header, content, footer)
}

func (m Model) renderHeader() string {
	org := m.ui.Cfg.Org
	title := styleTitle.Render(" OpenSlides Housekeeping ") +
		styleDim.Render(" · "+org+" ")
	if !m.ui.Eng.GitHub().Authenticated() {
		title += styleWarn.Render(" · no GitHub token (read-only, rate limited)")
	}

	var tabsBar string
	for i, tab := range m.tabs {
		label := fmt.Sprintf("%d %s", i+1, tab.Name())
		if i == m.active {
			tabsBar += styleActiveTab.Render(" " + label + " ")
		} else {
			tabsBar += styleTab.Render(" " + label + " ")
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		title,
		lipgloss.NewStyle().PaddingLeft(1).Render(tabsBar),
	)
}

func (m Model) renderFooter() string {
	spinner := ""
	if m.tabs[m.active].SpinnerActive() {
		frame := spinnerFrames[m.st.spinnerIdx%len(spinnerFrames)]
		spinner = styleAccent.Render(frame + " ")
	}

	status := m.st.status
	if status != "" {
		if m.st.statusIsErr {
			status = styleErr.Render("✘ " + status)
		} else {
			status = styleOK.Render("✔ " + status)
		}
	}

	help := m.tabs[m.active].Help()

	left := spinner + status
	if info := m.tabs[m.active].InfoLabel(); info != "" {
		left = styleDim.Render("⟳ "+info) + " " + left
	}
	line := lipgloss.JoinHorizontal(lipgloss.Top,
		lipgloss.NewStyle().Width(max(1, m.width-lipgloss.Width(help)-2)).Render(left),
		styleDim.Render(help),
	)
	return styleFooter.Render(line)
}

// renderOverlay draws a centered box on top of the current content.
func renderOverlay(width, height int, content, title, body string) string {
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("212")).
		Padding(1, 2).
		MaxWidth(width - 4).
		Render(styleTitle.Render(title) + "\n\n" + body)

	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceForeground(lipgloss.Color("236")),
	)
}
