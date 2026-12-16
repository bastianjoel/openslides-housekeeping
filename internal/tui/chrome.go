package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// tabHitZone records the clickable screen rectangle for one header tab.
type tabHitZone struct {
	Index int
	X1    int
	X2    int
	Y     int
}

type renderedHeaderTab struct {
	idx   int
	text  string
	width int
}

// renderHeader draws the top navigation bar: brand + org on the left, numbered
// tabs on the right, and a bottom hairline divider. Also returns clickable X/Y
// bounds for mouse tab switching.
func renderHeader(th Theme, org string, authed bool, tabs []Tab, active int, width int) (string, []tabHitZone) {
	brand := " " + th.Brand.Render("OpenSlides") + th.Dim.Render(" · "+org)
	if !authed {
		brand += "  " + th.WarnPill.Render("! read-only")
	}

	tabParts, tabsBar, totalTabsW := renderHeaderTabs(th, tabs, active)
	hair := th.Hairline.Render(strings.Repeat("─", max(1, width)))
	brandW := lipgloss.Width(brand)

	if brandW+2+totalTabsW <= width {
		x := max(brandW+2, width-totalTabsW-1)
		pad := strings.Repeat(" ", max(1, x-brandW))
		hits := headerTabHits(tabParts, brandW+len(pad), 0)
		row1 := clampLine(brand+pad+tabsBar, width)
		return row1 + "\n" + hair, hits
	}

	// Stacked header on narrow terminals.
	hits := headerTabHits(tabParts, 1, 1)
	row1 := clampLine(brand, width)
	row2 := clampLine(" "+tabsBar, width)
	return row1 + "\n" + row2 + "\n" + hair, hits
}

func renderHeaderTabs(th Theme, tabs []Tab, active int) ([]renderedHeaderTab, string, int) {
	parts := make([]renderedHeaderTab, 0, len(tabs))
	var bar strings.Builder
	totalW := 0
	for i, tab := range tabs {
		num := fmt.Sprintf("%d", i+1)
		label := th.Dim.Render(num+" ") + th.TabInactive.Render(tab.Name())
		if i == active {
			label = th.Accent.Bold(true).Render(num+" ") + th.TabActive.Render(tab.Name())
		}
		item := " " + label + " "
		w := lipgloss.Width(item)
		if i > 0 {
			bar.WriteString(" ")
			totalW++
		}
		bar.WriteString(item)
		parts = append(parts, renderedHeaderTab{idx: i, text: item, width: w})
		totalW += w
	}
	return parts, bar.String(), totalW
}

func headerTabHits(parts []renderedHeaderTab, startX, y int) []tabHitZone {
	hits := make([]tabHitZone, 0, len(parts))
	curX := startX
	for _, p := range parts {
		hits = append(hits, tabHitZone{Index: p.idx, X1: curX, X2: curX + p.width, Y: y})
		curX += p.width + 1
	}
	return hits
}

// renderFooter draws the hairline divider + dedicated 2-row footer:
// Row 1 = spinner + full status toast (left) and context/timestamp (right)
// Row 2 = width-adaptive contextual key hints.
func renderFooter(th Theme, width int, working bool, spinnerView string, status string, statusIsErr bool, info string, bindings []key.Binding) string {
	hair := th.Hairline.Render(strings.Repeat("─", max(1, width)))

	spin := ""
	if working {
		spin = th.Accent.Render(spinnerView) + " "
	}

	statusStyled := ""
	if status != "" {
		switch {
		case statusIsErr:
			statusStyled = th.Err.Render("✗ " + status)
		case working:
			statusStyled = th.Dim.Render(status)
		default:
			statusStyled = th.OK.Render("✓ " + status)
		}
	}

	left := " " + spin + statusStyled
	right := ""
	if info != "" {
		right = th.Dim.Render(info) + " "
	}

	rightW := lipgloss.Width(right)
	leftBudget := max(1, width-rightW-1)
	leftClamped := clampLine(left, leftBudget)
	gap := max(1, width-lipgloss.Width(leftClamped)-rightW)
	row1 := clampLine(leftClamped+strings.Repeat(" ", gap)+right, width)

	hints := " " + renderKeyHints(th, bindings, max(1, width-2))
	row2 := clampLine(hints, width)

	return hair + "\n" + row1 + "\n" + row2
}

// confirmRequest describes a modal confirmation queued onto the root Model.
type confirmRequest struct {
	Title        string
	Body         string
	ConfirmLabel string
	Destructive  bool
	OnConfirm    tea.Cmd
	OnCancel     tea.Cmd
}

// confirmModal presents an explicit Cancel / Confirm dialog. Destructive
// actions default focus to Cancel (focus == 0) so an accidental Enter aborts
// safely; non-destructive actions default to Confirm (focus == 1).
type confirmModal struct {
	req   confirmRequest
	focus int // 0 = Cancel, 1 = Confirm
}

func newConfirmModal(req confirmRequest) *confirmModal {
	focus := 1
	if req.Destructive {
		focus = 0
	}
	if req.ConfirmLabel == "" {
		req.ConfirmLabel = "Confirm"
	}
	return &confirmModal{req: req, focus: focus}
}

type confirmResult int

const (
	confirmNone confirmResult = iota
	confirmAccepted
	confirmDeclined
)

func (m *confirmModal) Update(keyMsg tea.KeyPressMsg) confirmResult {
	switch keyMsg.String() {
	case "y", "Y":
		return confirmAccepted
	case "n", "N", "esc":
		return confirmDeclined
	case "tab", "shift+tab", "left", "right", "h", "l":
		m.focus = 1 - m.focus
		return confirmNone
	case "enter":
		if m.focus == 1 {
			return confirmAccepted
		}
		return confirmDeclined
	}
	return confirmNone
}

func (m *confirmModal) View(th Theme, width, height int) string {
	innerW := clampInt(width-12, 24, 68)
	titleStyle := th.Accent.Bold(true)
	boxStyle := th.ModalBox
	confirmBtnStyle := th.BtnActive
	if m.req.Destructive {
		titleStyle = th.Err.Bold(true)
		boxStyle = th.ModalDangerBox
		confirmBtnStyle = th.BtnDangerActive
	}

	cancelBtn := th.BtnInactive.Render("Cancel (n)")
	if m.focus == 0 {
		cancelBtn = th.BtnActive.Render("Cancel (n)")
	}
	confirmLabel := m.req.ConfirmLabel + " (y)"
	confirmBtn := th.BtnInactive.Render(confirmLabel)
	if m.focus == 1 {
		confirmBtn = confirmBtnStyle.Render(confirmLabel)
	}

	buttons := lipgloss.JoinHorizontal(lipgloss.Center, cancelBtn, "   ", confirmBtn)
	buttons = lipgloss.PlaceHorizontal(innerW, lipgloss.Center, buttons)

	var parts []string
	parts = append(parts, titleStyle.Render(wrapText(m.req.Title, innerW)))
	if strings.TrimSpace(m.req.Body) != "" {
		parts = append(parts, "", wrapText(m.req.Body, innerW))
	}
	parts = append(parts, "", buttons, th.Dim.Render(lipgloss.PlaceHorizontal(innerW, lipgloss.Center, "tab/←/→ switch · enter select · esc cancel")))

	box := boxStyle.MaxWidth(max(28, width-4)).Render(strings.Join(parts, "\n"))
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceStyle(lipgloss.NewStyle().Background(th.ColorOverlay)),
	)
}

// askpassModal collects an SSH key passphrase via bubbles/v2 textinput in
// password mode (with full cursor & bracketed paste support).
type askpassModal struct {
	prompt string
	reply  chan string
	input  textinput.Model
}

func newAskpassModal(prompt string, reply chan string) *askpassModal {
	ti := textinput.New()
	ti.Prompt = "> "
	ti.Placeholder = "enter passphrase"
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '•'
	ti.Focus()
	return &askpassModal{prompt: prompt, reply: reply, input: ti}
}

func (m *askpassModal) Update(msg tea.Msg) (done bool, answer string, cmd tea.Cmd) {
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		switch keyMsg.String() {
		case "enter":
			return true, m.input.Value(), nil
		case "esc":
			return true, "", nil
		}
	}
	m.input, cmd = m.input.Update(msg)
	return false, "", cmd
}

func (m *askpassModal) View(th Theme, width, height int) string {
	innerW := clampInt(width-12, 24, 62)
	styles := textinput.DefaultStyles(th.IsDark)
	styles.Focused.Prompt = th.KeyCap
	styles.Focused.Placeholder = th.Dim
	m.input.SetStyles(styles)
	m.input.SetWidth(max(12, innerW-4))

	body := strings.Join([]string{
		th.Brand.Render("SSH Key Passphrase"),
		"",
		wrapText(m.prompt, innerW),
		"",
		m.input.View(),
		"",
		th.Dim.Render("enter: unlock · esc: cancel (auth fails)"),
	}, "\n")

	box := th.ModalBox.MaxWidth(max(28, width-4)).Render(body)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceStyle(lipgloss.NewStyle().Background(th.ColorOverlay)),
	)
}

// helpModal presents a scrollable, categorized keybinding reference overlay.
type helpModal struct {
	title    string
	sections []helpSection
	vp       viewport.Model
}

func newHelpModal(title string, sections []helpSection) *helpModal {
	vp := viewport.New()
	vp.MouseWheelEnabled = true
	return &helpModal{title: title, sections: sections, vp: vp}
}

func (m *helpModal) Update(msg tea.Msg) (closed bool, cmd tea.Cmd) {
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		switch keyMsg.String() {
		case "?", "esc", "q":
			return true, nil
		}
	}
	m.vp, cmd = m.vp.Update(msg)
	return false, cmd
}

func (m *helpModal) View(th Theme, width, height int) string {
	boxMaxW := clampInt(width-6, 28, 76)
	innerW := max(20, boxMaxW-6)

	rendered := renderHelpSections(th, innerW, m.sections...)
	contentLines := strings.Split(rendered, "\n")

	// Reserve room for modal border (2), padding (2), title (2), footer (2).
	maxVPHeight := max(3, height-10)
	vpHeight := min(len(contentLines), maxVPHeight)

	m.vp.SetWidth(innerW)
	m.vp.SetHeight(vpHeight)
	m.vp.SetContentLines(contentLines)

	scrollHint := "esc/?/q: close"
	if len(contentLines) > vpHeight {
		scrollHint = fmt.Sprintf("j/k/PgUp/PgDn: scroll (%d%%) · esc/?/q: close", int(m.vp.ScrollPercent()*100))
	}

	body := th.Brand.Render("Help — "+m.title) + "\n\n" + m.vp.View() + "\n\n" + th.Dim.Render(scrollHint)
	box := th.ModalBox.MaxWidth(boxMaxW).Render(body)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box,
		lipgloss.WithWhitespaceChars(" "),
		lipgloss.WithWhitespaceStyle(lipgloss.NewStyle().Background(th.ColorOverlay)),
	)
}

func lipglossWidth(s string) int {
	return lipgloss.Width(s)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
