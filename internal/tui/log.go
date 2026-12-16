package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// logKind separates the line families of the activity log.
type logKind int

const (
	logAction  logKind = iota // a user action (check, plan, sync, merge, …)
	logRequest                // one GitHub API request
	logInfo                   // free text (sync/feature progress output)
)

// logFilter narrows which entries appear in the activity drawer.
type logFilter int

const (
	logFilterAll logFilter = iota
	logFilterActions
	logFilterAPI
	logFilterErrors
)

func (f logFilter) String() string {
	switch f {
	case logFilterActions:
		return "actions"
	case logFilterAPI:
		return "api"
	case logFilterErrors:
		return "errors"
	default:
		return "all"
	}
}

// logLine is one line of the activity log: active (still in flight, shown
// with a spinner) or finished with its result.
type logLine struct {
	kind    logKind
	id      uint64 // request correlation (start/completion pair)
	label   string // action label, short request line, or info text
	active  bool
	ok      bool // result of a finished line
	note    string
	elapsed time.Duration
	at      time.Time
}

// activityLog collects the lines of the activity drawer and manages a
// scrollable viewport with kind filtering and focus control.
type activityLog struct {
	open       bool
	focused    bool
	filter     logFilter
	followTail bool
	lines      []logLine
	byID       map[uint64]int // request ID -> index in lines
	vp         viewport.Model
}

// maxLogLines bounds the retained history; older lines are trimmed FIFO.
const maxLogLines = 500

func newActivityLog() activityLog {
	vp := viewport.New()
	vp.MouseWheelEnabled = true
	return activityLog{
		followTail: true,
		byID:       map[uint64]int{},
		vp:         vp,
	}
}

// logRequestMsg carries one request event of the GitHub API.
type logRequestMsg struct{ ev ghserv.RequestEvent }

// logActionMsg starts or finishes an activity entry.
type logActionMsg struct {
	label string
	done  bool
	ok    bool
	note  string
}

// logInfoMsg carries a free text line (sync/feature progress output).
type logInfoMsg string

// streamChanCmd reads a single item from ch and returns onItem(item), or
// onClose() when ch closes. Callers re-arm streamChanCmd on each item for
// non-blocking incremental streaming without recursion.
func streamChanCmd[T any](ch <-chan T, onItem func(T) tea.Msg, onClose func() tea.Msg) tea.Cmd {
	return func() tea.Msg {
		item, ok := <-ch
		if !ok {
			if onClose != nil {
				return onClose()
			}
			return nil
		}
		return onItem(item)
	}
}

// addRequest records the start or completion of one API request.
func (l *activityLog) addRequest(ev ghserv.RequestEvent) {
	if ev.Start {
		l.append(logLine{
			kind:   logRequest,
			id:     ev.ID,
			label:  ev.Method + " " + shortAPIURL(ev.URL),
			active: true,
			at:     time.Now(),
		})
		return
	}
	i, ok := l.byID[ev.ID]
	if !ok {
		return
	}
	line := &l.lines[i]
	line.active = false
	line.ok = ev.Err == "" && ev.Status >= 200 && ev.Status < 400
	line.note = requestNote(ev)
	line.elapsed = ev.Elapsed
	delete(l.byID, ev.ID)
}

// addInfo records a free text line.
func (l *activityLog) addInfo(text string) {
	l.append(logLine{kind: logInfo, label: text, ok: true, at: time.Now()})
}

// startAction opens an active action line.
func (l *activityLog) startAction(label string) {
	l.append(logLine{kind: logAction, label: label, active: true, at: time.Now()})
}

// finishAction closes the newest active action line with the label and
// records its result. Unknown labels are ignored.
func (l *activityLog) finishAction(label string, ok bool, note string) {
	for i := len(l.lines) - 1; i >= 0; i-- {
		line := &l.lines[i]
		if line.kind == logAction && line.active && line.label == label {
			line.active = false
			line.ok = ok
			line.note = note
			line.elapsed = time.Since(line.at)
			return
		}
	}
}

// handleAction applies a logActionMsg.
func (l *activityLog) handleAction(msg logActionMsg) {
	if msg.done {
		l.finishAction(msg.label, msg.ok, msg.note)
		return
	}
	l.startAction(msg.label)
}

func (l *activityLog) clear() {
	l.lines = nil
	l.byID = map[uint64]int{}
	l.followTail = true
}

func (l *activityLog) cycleFilter() {
	l.filter = (l.filter + 1) % 4
	l.followTail = true
}

func (l *activityLog) append(line logLine) {
	l.lines = append(l.lines, line)
	if line.active && line.kind == logRequest {
		l.byID[line.id] = len(l.lines) - 1
	}
	if len(l.lines) > maxLogLines {
		drop := len(l.lines) - maxLogLines
		l.lines = append(l.lines[:0], l.lines[drop:]...)
		l.byID = make(map[uint64]int, len(l.byID))
		for i, ln := range l.lines {
			if ln.active && ln.kind == logRequest {
				l.byID[ln.id] = i
			}
		}
	}
}

// filteredLines returns the subset of lines matching the active filter.
func (l *activityLog) filteredLines() []logLine {
	if l.filter == logFilterAll {
		return l.lines
	}
	out := make([]logLine, 0, len(l.lines))
	for _, ln := range l.lines {
		if ln.matchesFilter(l.filter) {
			out = append(out, ln)
		}
	}
	return out
}

func (l logLine) matchesFilter(f logFilter) bool {
	switch f {
	case logFilterActions:
		return l.kind == logAction || l.kind == logInfo
	case logFilterAPI:
		return l.kind == logRequest
	case logFilterErrors:
		return !l.active && l.kind != logInfo && !l.ok
	default:
		return true
	}
}

// requestNote describes the outcome of a finished request.
func requestNote(ev ghserv.RequestEvent) string {
	if ev.Err != "" {
		return ev.Err
	}
	return fmt.Sprintf("%d", ev.Status)
}

// shortAPIURL trims the GitHub host and the query off a request URL.
func shortAPIURL(raw string) string {
	u := strings.TrimPrefix(raw, "https://api.github.com")
	if i := strings.IndexByte(u, '?'); i >= 0 {
		u = u[:i]
	}
	return u
}

// activeCount returns the number of lines still in flight.
func (l *activityLog) activeCount() int {
	n := 0
	for _, line := range l.lines {
		if line.active {
			n++
		}
	}
	return n
}

// paneHeight returns the height of the activity drawer (header included):
// enough for the recent lines, capped at half the available content height.
func (l *activityLog) paneHeight(avail int) int {
	h := clampInt(len(l.lines)+2, 4, 12)
	return max(3, min(h, avail/2))
}

// Update handles navigation, filtering, clearing, and mouse wheel events when
// the activity drawer is open.
func (l activityLog) Update(msg tea.Msg) (activityLog, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, logKeys.CycleFilter):
			l.cycleFilter()
			return l, nil
		case key.Matches(msg, logKeys.Clear):
			l.clear()
			return l, nil
		case key.Matches(msg, navKeys.Top):
			l.followTail = false
			l.vp.GotoTop()
			return l, nil
		case key.Matches(msg, navKeys.Bottom):
			l.followTail = true
			l.vp.GotoBottom()
			return l, nil
		}
		var cmd tea.Cmd
		l.vp, cmd = l.vp.Update(msg)
		l.followTail = l.vp.AtBottom()
		return l, cmd

	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		l.vp, cmd = l.vp.Update(msg)
		l.followTail = l.vp.AtBottom()
		return l, cmd
	}
	return l, nil
}

// View renders the hairline-framed activity drawer using a scrollable
// viewport for its entries.
func (l *activityLog) View(th Theme, width, height int, spinnerFrame string) string {
	if height <= 0 || width <= 0 {
		return ""
	}
	header := l.renderHeader(th, width)
	vpView := l.renderViewport(th, max(10, width-2), max(1, height-1), spinnerFrame)
	var vpLines []string
	for ln := range strings.SplitSeq(vpView, "\n") {
		vpLines = append(vpLines, clampLine(" "+ln, width))
	}
	return fitLines(header+"\n"+strings.Join(vpLines, "\n"), height)
}

func (l *activityLog) renderHeader(th Theme, width int) string {
	title := fmt.Sprintf("Activity (%d)", len(l.lines))
	if n := l.activeCount(); n > 0 {
		title = fmt.Sprintf("Activity · %d in flight", n)
	}
	if l.filter != logFilterAll {
		title += " · " + l.filter.String()
	}

	hints := th.Dim.Render("[V focus · f filter · c clear · v close]")
	hair := th.Hairline
	styledTitle := th.HeaderCell.Render(title)
	if l.focused {
		styledTitle = th.Accent.Bold(true).Render("● " + title)
		hints = th.Accent.Render("[focused: j/k scroll · f filter · c clear · esc/V exit]")
		hair = th.Accent
	}

	headerLeft := " " + styledTitle + " "
	headerW := lipglossWidth(headerLeft) + lipglossWidth(hints) + 1
	if headerW <= width {
		fill := strings.Repeat("─", max(1, width-headerW))
		return headerLeft + hair.Render(fill) + " " + hints
	}
	fill := strings.Repeat("─", max(0, width-lipglossWidth(headerLeft)))
	return clampLine(headerLeft+th.Hairline.Render(fill), width)
}

func (l *activityLog) renderViewport(th Theme, inner, bodyHeight int, spinnerFrame string) string {
	l.vp.SetWidth(inner)
	l.vp.SetHeight(bodyHeight)

	filtered := l.filteredLines()
	var rows []string
	if len(filtered) == 0 {
		msg := "no activity yet"
		if len(l.lines) > 0 {
			msg = "no entries match filter (" + l.filter.String() + ")"
		}
		rows = []string{th.Dim.Render("  " + msg)}
	} else {
		rows = make([]string, 0, len(filtered))
		for _, line := range filtered {
			rows = append(rows, formatLogLine(th, line, inner, spinnerFrame))
		}
	}

	l.vp.SetContentLines(rows)
	if l.followTail {
		l.vp.GotoBottom()
	}
	return l.vp.View()
}

func formatLogLine(th Theme, line logLine, width int, spinnerFrame string) string {
	text := truncate(line.label, max(10, width-16))
	switch {
	case line.active:
		return clampLine(th.Accent.Render(spinnerFrame)+" "+text, width)
	case line.kind == logInfo:
		return clampLine(th.Dim.Render("  "+line.label), width)
	default:
		mark := th.Err.Render("✗")
		if line.ok {
			mark = th.OK.Render("✓")
		}
		suffix := ""
		if line.note != "" {
			suffix = " " + line.note
		}
		if line.elapsed > 0 {
			suffix += th.Dim.Render(" " + line.elapsed.Round(10*time.Millisecond).String())
		}
		return clampLine(mark+" "+text+suffix, width)
	}
}
