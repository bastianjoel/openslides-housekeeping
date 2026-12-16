// Package tui implements the interactive bubbletea interface of the
// housekeeping tool.
package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/askpass"
	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// UI is the shared context handed to every tab.
type UI struct {
	Eng *housekeeping.Engine
	Cfg *config.Config

	// Log is the activity log behind the v-toggled terminal window.
	Log *activityLog

	// Send delivers a message to the program (set by Run).
	Send func(tea.Msg)
	// SetStatus updates the global status line.
	SetStatus func(msg string, isErr bool)
	// Confirm asks the user for confirmation before running the command.
	// cancel (may be nil) is invoked when the user declines.
	Confirm func(text string, run tea.Cmd, cancel func())
	// ConfirmPending reports whether a confirmation overlay is currently
	// open, so a second confirmation can wait instead of clobbering it.
	ConfirmPending func() bool
	// OpenURL opens a URL in the browser (best effort).
	OpenURL func(url string)
}

// browse opens a URL, tolerating an unwired OpenURL (test stubs).
func (u *UI) browse(url string) {
	if u.OpenURL != nil {
		u.OpenURL(url)
	}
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

// Minimum grid the layout can render sanely. Below it the UI is replaced by
// a polite resize hint instead of a cramped, overlapping layout.
const (
	minTerminalWidth  = 48
	minTerminalHeight = 8
)

type spinnerTickMsg time.Time

// statusTTL is how long an informational status stays in the footer before
// it fades out. Errors stay until the next status replaces them: they ask
// for attention.
const statusTTL = 10 * time.Second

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
	statusAt      time.Time // when the status was set (drives the fade-out)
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
	ui := &UI{Eng: eng, Cfg: eng.GitHub().Cfg(), Log: newActivityLog()}
	m := &Model{
		ui:   ui,
		st:   &rootState{},
		tabs: []Tab{newPRsTab(ui), newAlignTab(ui), newSyncTab(ui), newFeatureTab(ui)},
	}

	// Feed every GitHub API request into the activity log.
	eng.GitHub().SetRequestObserver(func(ev ghserv.RequestEvent) {
		ui.Send(logRequestMsg{ev: ev})
	})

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

	p := tea.NewProgram(m)
	ui.Send = p.Send
	ui.SetStatus = func(msg string, isErr bool) {
		m.st.status = msg
		m.st.statusIsErr = isErr
		m.st.statusAt = time.Now()
	}
	ui.Confirm = func(text string, run tea.Cmd, cancel func()) {
		m.st.confirmText = text
		m.st.confirmRun = run
		m.st.confirmCancel = cancel
	}
	ui.ConfirmPending = func() bool { return m.st.confirmText != "" }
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
	return tea.Batch(spinnerTick(), m.tabs[m.active].Init(), tea.RequestBackgroundColor)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tea.BackgroundColorMsg:
		// The terminal answered the background color query: adapt the
		// palette so dim text stays readable on light terminals.
		applyBackground(msg.IsDark())
		return m, nil

	case askpassPromptMsg:
		m.st.askpassPrompt = msg.prompt
		m.st.askpassBuf = nil
		m.st.askpassReply = msg.reply
		return m, nil

	case spinnerTickMsg:
		m.st.spinnerIdx++
		// Informational statuses fade out so an idle UI stays calm; the
		// tick is already running, so the fade needs no extra timer.
		if m.st.status != "" && !m.st.statusIsErr && time.Since(m.st.statusAt) > statusTTL {
			m.st.status = ""
		}
		return m, spinnerTick()

	case logRequestMsg:
		m.ui.Log.addRequest(msg.ev)
		return m, nil

	case logActionMsg:
		m.ui.Log.handleAction(msg)
		return m, nil

	case logInfoMsg:
		m.ui.Log.addInfo(string(msg))
		return m, nil
	}

	if key, ok := msg.(tea.KeyPressMsg); ok {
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
		case "4":
			return m.setActive(3)
		case "tab":
			return m.setActive((m.active + 1) % len(m.tabs))
		case "shift+tab":
			return m.setActive((m.active + len(m.tabs) - 1) % len(m.tabs))
		case "v":
			// The activity log is global: it shows the actions and API
			// requests in flight from any tab. Verbose sync output follows
			// the window.
			m.ui.Log.open = !m.ui.Log.open
			m.ui.Cfg.Verbose = m.ui.Log.open
			return m, nil
		}
		return m.routeKey(key)
	}

	// Everything else goes to every tab: background work of an inactive tab
	// keeps its messages (each tab only knows its own message types), so
	// loading flags clear and lists refresh even when the user switched
	// panes while an action ran.
	var cmds []tea.Cmd
	for _, tab := range m.tabs {
		updated, cmd := tab.Update(msg)
		_ = updated
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return m, nil
	}
	return m, tea.Batch(cmds...)
}

func (m Model) updateAskpass(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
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
		if key.Text != "" {
			m.st.askpassBuf = append(m.st.askpassBuf, []rune(key.Text)...)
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

func (m Model) updateConfirm(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "y", "Y", "enter":
		run := m.st.confirmRun
		m.st.confirmText = ""
		m.st.confirmRun = nil
		m.st.confirmCancel = nil
		return m, run
	case "n", "N", "esc":
		cancel := m.st.confirmCancel
		m.st.confirmText = ""
		m.st.confirmRun = nil
		m.st.confirmCancel = nil
		m.st.status = "cancelled"
		m.st.statusIsErr = false
		m.st.statusAt = time.Now()
		if cancel != nil {
			cancel()
		}
		return m, nil
	}
	return m, nil
}

func (m Model) routeKey(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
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

func (m Model) View() tea.View {
	v := tea.NewView(m.layout())
	// Alternate screen buffer: the housekeeping UI owns the whole screen
	// and restores the user's shell on exit.
	v.AltScreen = true
	return v
}

func (m Model) layout() string {
	if m.width == 0 || m.height == 0 {
		return "starting…"
	}
	if m.width < minTerminalWidth || m.height < minTerminalHeight {
		hint := fmt.Sprintf("terminal too small — need at least %d×%d (now %d×%d), resize to continue",
			minTerminalWidth, minTerminalHeight, m.width, m.height)
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, styleDim.Render(hint))
	}

	header := m.renderHeader()
	footer := m.renderFooter()

	contentHeight := m.height - lipgloss.Height(header) - lipgloss.Height(footer)
	if contentHeight < 3 {
		contentHeight = 3
	}

	var content string
	if m.ui.Log.open {
		// The activity window takes the lower part of the content area.
		paneH := m.ui.Log.paneHeight(contentHeight)
		tabH := contentHeight - paneH - 1
		if tabH < 1 {
			tabH = 1
		}
		content = lipgloss.JoinVertical(lipgloss.Left,
			m.tabs[m.active].View(m.width, tabH),
			renderLogPane(m.ui.Log, m.width, paneH-2, m.st.spinnerIdx),
		)
	} else {
		content = m.tabs[m.active].View(m.width, contentHeight)
	}

	if m.st.askpassPrompt != "" {
		masked := strings.Repeat("•", len(m.st.askpassBuf))
		content = renderOverlay(m.width, contentHeight, content,
			"SSH key passphrase",
			m.st.askpassPrompt+"\n\n"+masked+"▏\n\nenter: ok · esc: cancel (auth fails)")
	} else if m.st.confirmText != "" {
		content = renderOverlay(m.width, contentHeight, content,
			m.st.confirmText, "y: confirm   n/esc: cancel")
	} else if m.st.help {
		content = renderOverlayBody(m.width, contentHeight, content,
			"Help — "+m.tabs[m.active].Name(),
			renderHelpBody(max(20, m.width-10),
				m.tabs[m.active].Help(),
				// v is already in every tab's help with its live state.
				"1-4/tab: switch panes · ?: this help · ctrl+c: quit\n\nany key closes this help"))
	}

	return lipgloss.JoinVertical(lipgloss.Left, header, content, footer)
}

func (m Model) renderHeader() string {
	org := m.ui.Cfg.Org
	title := styleTitle.Render("OpenSlides Housekeeping") +
		styleDim.Render(" · "+org)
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

	// One line: brand flush left, tabs flush right — the stacked header
	// would cost the content area a row. Narrow terminals (or the token
	// warning) fall back to the stacked layout.
	clamp := lipgloss.NewStyle().MaxWidth(m.width)
	if w := lipgloss.Width(title) + 2 + lipgloss.Width(tabsBar); w <= m.width {
		pad := strings.Repeat(" ", m.width-lipgloss.Width(tabsBar)-lipgloss.Width(title))
		return clamp.Render(title + pad + tabsBar)
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		clamp.Render(title),
		clamp.Render(lipgloss.NewStyle().PaddingLeft(1).Render(tabsBar)),
	)
}

func (m Model) renderFooter() string {
	spinner := ""
	if m.tabs[m.active].SpinnerActive() || (m.ui.Log.open && m.ui.Log.activeCount() > 0) {
		frame := spinnerFrames[m.st.spinnerIdx%len(spinnerFrames)]
		spinner = styleAccent.Render(frame + " ")
	}

	status := m.st.status
	if status != "" {
		working := m.tabs[m.active].SpinnerActive() || (m.ui.Log.open && m.ui.Log.activeCount() > 0)
		switch {
		case m.st.statusIsErr:
			status = styleErr.Render("✘ " + status)
		case working:
			// Work in progress: the spinner next to it already signals
			// activity — a ✔ would claim the message is done.
			status = styleDim.Render(status)
		default:
			status = styleOK.Render("✔ " + status)
		}
	}

	help := m.tabs[m.active].Help()

	// Keep the footer on a single line: the left part is padded to a fixed
	// width so the key hints sit flush in the right corner, and truncated
	// first when it overflows so the hints stay visible. Without the
	// truncation, long status messages push the help text past the right
	// edge, where terminals wrap it onto a second line.
	helpWidth := min(m.width-2, lipgloss.Width(help))
	leftWidth := max(1, m.width-helpWidth-2)

	left := spinner + status
	if info := m.tabs[m.active].InfoLabel(); info != "" {
		left = styleDim.Render("⟳ "+info) + " " + left
	}
	// MaxWidth truncates (lipgloss v2.1 Width word-wraps instead, which
	// would split the status over multiple lines); pad manually so the key
	// hints stay flush in the right corner.
	leftStyled := lipgloss.NewStyle().MaxWidth(leftWidth).Render(left)
	if pad := leftWidth - lipgloss.Width(leftStyled); pad > 0 {
		leftStyled += strings.Repeat(" ", pad)
	}
	line := lipgloss.JoinHorizontal(lipgloss.Top,
		leftStyled,
		styleDim.Render(help),
	)
	line = lipgloss.NewStyle().MaxWidth(m.width).Render(line)
	return styleFooter.Render(line)
}

// wrapText greedily wraps plain text at word boundaries so each line fits
// width display columns. Overlay bodies are plain text, so no ANSI handling
// is needed. Leading indentation survives, and bullet lines ("• …") wrap
// with their continuations aligned under the text, so lists read as lists.
func wrapText(s string, width int) string {
	if width < 1 {
		return s
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		indent := para[:len(para)-len(strings.TrimLeft(para, " \t"))]
		rest := strings.TrimLeft(para, " \t")
		cont := indent
		bullet := ""
		if strings.HasPrefix(rest, "• ") {
			bullet = "• "
			cont = indent + "  "
			rest = rest[len(bullet):]
		}
		words := strings.Fields(rest)
		if len(words) == 0 {
			out = append(out, indent+bullet)
			continue
		}
		line := indent + bullet + words[0]
		for _, w := range words[1:] {
			if lipgloss.Width(line)+1+lipgloss.Width(w) <= width {
				line += " " + w
			} else {
				out = append(out, line)
				line = cont + w
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// renderOverlay draws a centered box on top of the current content. The
// body is plain text and gets word-wrapped to the box width.
func renderOverlay(width, height int, content, title, body string) string {
	return renderOverlayBody(width, height, content, title, wrapText(body, max(20, width-10)))
}

// renderOverlayBody draws the centered box with an already formatted body.
func renderOverlayBody(width, height int, content, title, body string) string {
	// Total box width = inner + padding (2+2) + border (1+1); keep the box
	// inside width-4 so the MaxWidth safety net never eats the right border.
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorPink).
		Padding(1, 2).
		MaxWidth(width - 4).
		Render(styleTitle.Render(title) + "\n\n" + body)

	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceStyle(lipgloss.NewStyle().Background(colorOverlay)),
	)
}

// renderHelpBody formats keybinding help — "key: description" pairs joined
// with " · " — as a two-column list with the keys in the accent color, so
// the bindings scan like a table instead of a wall of text. Blank lines
// separate the sections; lines without a "key: description" shape pass
// through dim.
func renderHelpBody(width int, sections ...string) string {
	type pair struct{ key, desc string }
	var pairs []pair
	var loose []string
	keyW := 0
	for _, s := range sections {
		for _, line := range strings.Split(s, "\n") {
			if strings.TrimSpace(line) == "" {
				if len(pairs)+len(loose) > 0 {
					loose = append(loose, "")
				}
				continue
			}
			for _, p := range strings.Split(line, " · ") {
				k, d, ok := strings.Cut(p, ": ")
				if !ok {
					loose = append(loose, p)
					continue
				}
				pairs = append(pairs, pair{k, d})
				if w := lipgloss.Width(k); w > keyW {
					keyW = w
				}
			}
		}
	}

	descW := width - keyW - 4
	if descW < 10 {
		descW = 10
	}
	var b strings.Builder
	for _, pr := range pairs {
		b.WriteString("  " + styleAccent.Render(cell(pr.key, keyW)) + "  " +
			lipgloss.NewStyle().MaxWidth(descW).Render(pr.desc) + "\n")
	}
	for _, l := range loose {
		if l == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString("  " + styleDim.Render(l) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
