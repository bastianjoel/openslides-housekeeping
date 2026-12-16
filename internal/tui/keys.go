package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// globalKeyMap holds bindings recognized by the root application chrome.
type globalKeyMap struct {
	Tab1      key.Binding
	Tab2      key.Binding
	Tab3      key.Binding
	Tab4      key.Binding
	Tab5      key.Binding
	NextTab   key.Binding
	PrevTab   key.Binding
	ToggleLog key.Binding
	FocusLog  key.Binding
	Help      key.Binding
	Quit      key.Binding
	ForceQuit key.Binding
}

var globalKeys = globalKeyMap{
	Tab1:      key.NewBinding(key.WithKeys("1"), key.WithHelp("1", "PRs tab")),
	Tab2:      key.NewBinding(key.WithKeys("2"), key.WithHelp("2", "Pins tab")),
	Tab3:      key.NewBinding(key.WithKeys("3"), key.WithHelp("3", "Sync tab")),
	Tab4:      key.NewBinding(key.WithKeys("4"), key.WithHelp("4", "Features tab")),
	Tab5:      key.NewBinding(key.WithKeys("5"), key.WithHelp("5", "Docker tab")),
	NextTab:   key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "next tab")),
	PrevTab:   key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "prev tab")),
	ToggleLog: key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "toggle log")),
	FocusLog:  key.NewBinding(key.WithKeys("V"), key.WithHelp("V", "focus log")),
	Help:      key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
	Quit:      key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
	ForceQuit: key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit")),
}

// navKeyMap holds standard list/table navigation and selection bindings.
type navKeyMap struct {
	Up          key.Binding
	Down        key.Binding
	Top         key.Binding
	Bottom      key.Binding
	PageUp      key.Binding
	PageDown    key.Binding
	Filter      key.Binding
	CycleFilter key.Binding
	Refresh     key.Binding
	OpenBrowser key.Binding
	Mark        key.Binding
	ClearMarks  key.Binding
	Back        key.Binding
}

var navKeys = navKeyMap{
	Up:          key.NewBinding(key.WithKeys("k", "up"), key.WithHelp("j/k", "navigate")),
	Down:        key.NewBinding(key.WithKeys("j", "down"), key.WithHelp("j/k", "navigate")),
	Top:         key.NewBinding(key.WithKeys("g", "home"), key.WithHelp("g/G", "top/bottom")),
	Bottom:      key.NewBinding(key.WithKeys("G", "end"), key.WithHelp("G", "bottom")),
	PageUp:      key.NewBinding(key.WithKeys("ctrl+u", "pgup"), key.WithHelp("ctrl+u/d", "page up/down")),
	PageDown:    key.NewBinding(key.WithKeys("ctrl+d", "pgdown"), key.WithHelp("ctrl+d", "page down")),
	Filter:      key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
	CycleFilter: key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "status filter")),
	Refresh:     key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
	OpenBrowser: key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "open PR")),
	Mark:        key.NewBinding(key.WithKeys("space"), key.WithHelp("space", "mark")),
	ClearMarks:  key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "clear marks")),
	Back:        key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back")),
}

// prKeyMap holds bindings specific to the PRs tab.
type prKeyMap struct {
	Expand    key.Binding
	Collapse  key.Binding
	MarkReady key.Binding
	Merge     key.Binding
	Rerun     key.Binding
}

var prKeys = prKeyMap{
	Expand:    key.NewBinding(key.WithKeys("enter", "l", "right"), key.WithHelp("enter", "details")),
	Collapse:  key.NewBinding(key.WithKeys("h", "left"), key.WithHelp("h/l", "collapse/expand")),
	MarkReady: key.NewBinding(key.WithKeys("A"), key.WithHelp("A", "mark ready")),
	Merge:     key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "merge")),
	Rerun:     key.NewBinding(key.WithKeys("R"), key.WithHelp("R", "rerun failed")),
}

// pinsKeyMap holds bindings specific to the Pins tab.
type pinsKeyMap struct {
	FocusDetail key.Binding
	FocusList   key.Binding
	PlanPin     key.Binding
	PlanBranch  key.Binding
	OpenSync    key.Binding
	CheckBranch key.Binding
	CheckAll    key.Binding
	ToggleStale key.Binding
}

var pinsKeys = pinsKeyMap{
	FocusDetail: key.NewBinding(key.WithKeys("enter", "l", "right"), key.WithHelp("enter/l", "pin details")),
	FocusList:   key.NewBinding(key.WithKeys("h", "left", "esc"), key.WithHelp("h/esc", "branch list")),
	PlanPin:     key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "create PR")),
	PlanBranch:  key.NewBinding(key.WithKeys("P"), key.WithHelp("P", "branch PRs")),
	OpenSync:    key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "open in Sync")),
	CheckBranch: key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "recheck")),
	CheckAll:    key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "check all")),
	ToggleStale: key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "stale")),
}

// syncKeyMap holds bindings specific to the Sync tab.
type syncKeyMap struct {
	Edit     key.Binding
	Plan     key.Binding
	Execute  key.Binding
	DryRun   key.Binding
	Combined key.Binding
}

var syncKeys = syncKeyMap{
	Edit:     key.NewBinding(key.WithKeys("i", "enter"), key.WithHelp("enter/i", "edit")),
	Plan:     key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "plan")),
	Execute:  key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "execute")),
	DryRun:   key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "dry-run")),
	Combined: key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "combined")),
}

// featureKeyMap holds bindings specific to the Feature Update tab.
type featureKeyMap struct {
	Update      key.Binding
	UpdateAll   key.Binding
	ToggleStale key.Binding
}

var featureKeys = featureKeyMap{
	Update:      key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "update")),
	UpdateAll:   key.NewBinding(key.WithKeys("U"), key.WithHelp("U", "update all behind")),
	ToggleStale: key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "stale")),
}

// jumpKeyMap holds cross-tab workflow jump bindings.
type jumpKeyMap struct {
	Features key.Binding
	Pins     key.Binding
	Sync     key.Binding
}

var jumpKeys = jumpKeyMap{
	Features: key.NewBinding(key.WithKeys("F"), key.WithHelp("F", "Features")),
	Pins:     key.NewBinding(key.WithKeys("P"), key.WithHelp("P", "Pins")),
	Sync:     key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "Sync")),
}

// logKeyMap holds bindings when the Activity Log drawer is focused.
type logKeyMap struct {
	CycleFilter key.Binding
	Clear       key.Binding
	Unfocus     key.Binding
}

var logKeys = logKeyMap{
	CycleFilter: key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "filter")),
	Clear:       key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "clear")),
	Unfocus:     key.NewBinding(key.WithKeys("esc", "V"), key.WithHelp("esc/V", "back to tab")),
}

// helpSection groups related keybindings under a heading in the ? modal.
type helpSection struct {
	Title    string
	Bindings []key.Binding
}

// globalHelpSection returns the universal keybindings section for the ?
// modal. tabCount is the number of tabs, used to render the "1-N" switch hint.
func globalHelpSection(tabCount int) helpSection {
	return helpSection{
		Title: "Global",
		Bindings: []key.Binding{
			key.NewBinding(key.WithHelp(fmt.Sprintf("1-%d / tab", max(1, tabCount)), "switch tabs")),
			globalKeys.ToggleLog,
			globalKeys.FocusLog,
			globalKeys.Help,
			globalKeys.Quit,
		},
	}
}

// renderKeyHints formats contextual keybindings as "accent(key) dim(desc)"
// separated by " · ", fitting cleanly within width while keeping "? help"
// visible at the end when possible.
func renderKeyHints(th Theme, bindings []key.Binding, width int) string {
	if width <= 0 || len(bindings) == 0 {
		return ""
	}
	sep := th.Dim.Render(" · ")
	sepW := lipgloss.Width(sep)
	helpHint := th.KeyCap.Render("?") + " " + th.KeyDesc.Render("help")
	helpW := lipgloss.Width(helpHint)

	parts, used := fitKeyHints(th, bindings, sepW, width-helpW-sepW)
	if used+helpW <= width || len(parts) == 0 {
		parts = append(parts, helpHint)
	}
	return clampLine(strings.Join(parts, sep), width)
}

func fitKeyHints(th Theme, bindings []key.Binding, sepW, budget int) ([]string, int) {
	var parts []string
	used := 0
	for _, b := range bindings {
		h := b.Help()
		if (h.Key == "" && h.Desc == "") || h.Key == "?" {
			continue
		}
		item := th.KeyCap.Render(h.Key) + " " + th.KeyDesc.Render(h.Desc)
		needed := lipgloss.Width(item)
		if len(parts) > 0 {
			needed += sepW
		}
		if used+needed > budget {
			break
		}
		parts = append(parts, item)
		used += needed
	}
	return parts, used
}

// renderHelpSections renders categorized two-column keybinding help for the
// ? overlay.
func renderHelpSections(th Theme, width int, sections ...helpSection) string {
	keyW := maxHelpKeyWidth(sections)
	descW := max(12, width-keyW-6)

	var out []string
	for _, sec := range sections {
		out = appendHelpSection(out, th, sec, keyW, descW)
	}
	return strings.Join(out, "\n")
}

func maxHelpKeyWidth(sections []helpSection) int {
	keyW := 0
	for _, sec := range sections {
		for _, b := range sec.Bindings {
			keyW = max(keyW, lipgloss.Width(b.Help().Key))
		}
	}
	return keyW
}

func appendHelpSection(out []string, th Theme, sec helpSection, keyW, descW int) []string {
	if len(sec.Bindings) == 0 {
		return out
	}
	if len(out) > 0 {
		out = append(out, "")
	}
	if sec.Title != "" {
		out = append(out, th.HeaderCell.Render(strings.ToUpper(sec.Title)))
	}
	for _, b := range sec.Bindings {
		h := b.Help()
		if h.Key == "" && h.Desc == "" {
			continue
		}
		out = append(out, "  "+th.KeyCap.Render(cell(h.Key, keyW))+"  "+clampLine(h.Desc, descW))
	}
	return out
}

type keyAction struct {
	b  key.Binding
	fn func() tea.Cmd
}

func dispatchKey(msg tea.KeyPressMsg, actions []keyAction) (tea.Cmd, bool) {
	for _, a := range actions {
		if key.Matches(msg, a.b) {
			return a.fn(), true
		}
	}
	return nil, false
}
