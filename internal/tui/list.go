package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbletea/v2"
)

// scrollWindow computes a safe [start, end) slice of a list of total rows so
// that cursorLine is always visible within height rows, reserving 1 row each
// for the "more above" / "more below" indicators before finalizing the range.
func scrollWindow(total, cursorLine, height int) (start, end, above, below int) {
	if total <= 0 || height <= 0 {
		return 0, 0, 0, 0
	}
	cursorLine = clampInt(cursorLine, 0, total-1)
	if total <= height {
		return 0, total, 0, 0
	}
	if height <= 2 {
		return tinyScrollWindow(total, cursorLine, height)
	}

	// Start with a small context below the cursor when room permits.
	ctx := min(2, max(0, height/4))
	start = min(cursorLine, max(0, cursorLine-height+1+ctx))
	start, end = fitScrollWindow(total, cursorLine, height, start)
	return start, end, start, total - end
}

func tinyScrollWindow(total, cursorLine, height int) (start, end, above, below int) {
	if height == 1 {
		return cursorLine, cursorLine + 1, 0, 0
	}
	if cursorLine == 0 {
		return 0, 1, 0, total - 1
	}
	return cursorLine, cursorLine + 1, cursorLine, 0
}

func fitScrollWindow(total, cursorLine, height, start int) (int, int) {
	for {
		topHint := 0
		if start > 0 {
			topHint = 1
		}
		end := min(total, start+max(1, height-topHint))
		if end < total && end-start > 1 {
			end--
		}
		if cursorLine < start {
			start = cursorLine
			continue
		}
		if cursorLine < end {
			return start, end
		}
		bottomHint := 0
		if cursorLine < total-1 {
			bottomHint = 1
		}
		start = max(0, cursorLine-max(1, height-1-bottomHint)+1)
	}
}

// filterBar provides a lightweight live substring filter input triggered by
// "/" and cleared/closed by "esc".
type filterBar struct {
	input  textinput.Model
	active bool
}

func newFilterBar(placeholder string) filterBar {
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = placeholder
	ti.CharLimit = 120
	return filterBar{input: ti}
}

func (f *filterBar) Active() bool { return f.active }

func (f *filterBar) Query() string { return strings.TrimSpace(f.input.Value()) }

func (f *filterBar) HasQuery() bool { return f.Query() != "" }

func (f *filterBar) Start() tea.Cmd {
	f.active = true
	return f.input.Focus()
}

func (f *filterBar) Stop() {
	f.active = false
	f.input.Blur()
}

func (f *filterBar) Clear() {
	f.active = false
	f.input.SetValue("")
	f.input.Blur()
}

// SetQuery applies a locked filter query programmatically (e.g. cross-tab jump).
func (f *filterBar) SetQuery(q string) {
	f.active = false
	f.input.SetValue(strings.TrimSpace(q))
	f.input.Blur()
}

// Matches reports whether all fields together match the current query
// (case-insensitive substring match). An empty query matches everything.
func (f *filterBar) Matches(fields ...string) bool {
	q := strings.ToLower(f.Query())
	if q == "" {
		return true
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	return false
}

// Update handles key presses and paste events while the filter input is open.
// Pressing Enter locks the query and closes typing mode; pressing Esc clears
// the query and closes typing mode.
func (f filterBar) Update(msg tea.Msg) (filterBar, tea.Cmd) {
	if !f.active {
		return f, nil
	}
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		switch keyMsg.String() {
		case "enter":
			f.Stop()
			return f, nil
		case "esc":
			f.Clear()
			return f, nil
		}
	}
	var cmd tea.Cmd
	f.input, cmd = f.input.Update(msg)
	return f, cmd
}

// View renders the filter input when active, or a compact query chip when a
// locked filter is applied. Returns "" when neither active nor filtered.
func (f filterBar) View(th Theme, width int) string {
	if f.active {
		styles := textinput.DefaultStyles(th.IsDark)
		styles.Focused.Prompt = th.KeyCap
		styles.Focused.Placeholder = th.Dim
		f.input.SetStyles(styles)
		f.input.SetWidth(max(10, width-18))
		hint := th.Dim.Render("  enter: lock · esc: clear")
		return clampLine(" "+f.input.View()+hint, width)
	}
	if q := f.Query(); q != "" {
		pill := th.FilterPill.Render("filter: " + truncate(q, max(8, width-28)))
		hint := th.Dim.Render("  /: edit · esc: clear")
		return clampLine(" "+pill+hint, width)
	}
	return ""
}
