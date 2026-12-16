package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// logKind separates the line families of the activity log.
type logKind int

const (
	logAction  logKind = iota // a user action (check, plan, sync, merge, …)
	logRequest                // one GitHub API request
	logInfo                   // free text (sync progress output)
)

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

// activityLog collects the lines of the terminal-like activity window. It
// lives in the shared UI (mutated from Update handlers and message
// goroutines via logRequestMsg/logActionMsg/logInfoMsg) and renders itself
// as a pane below the active tab.
type activityLog struct {
	open  bool
	lines []logLine
	byID  map[uint64]int // request ID -> index in lines
}

// maxLogLines bounds the retained history; the pane shows the tail.
const maxLogLines = 500

func newActivityLog() *activityLog {
	return &activityLog{byID: map[uint64]int{}}
}

// logRequestMsg carries one request event of the GitHub API.
type logRequestMsg struct{ ev ghserv.RequestEvent }

// logActionMsg starts or finishes an activity entry. Entries without Done
// open an active line with the label; Done closes the newest active line
// with that label and records the result. They are sent from the goroutine
// that performs the action.
type logActionMsg struct {
	label string
	done  bool
	ok    bool
	note  string
}

// logInfoMsg carries a free text line (sync progress output).
type logInfoMsg string

// progressLogf returns a logf that sends every formatted line to the
// activity log as free text — for background work that reports through a
// housekeeping style progress callback.
func progressLogf(ui *UI) func(string, ...any) {
	return func(format string, args ...any) {
		ui.Send(logInfoMsg(fmt.Sprintf(format, args...)))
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
	l.append(logLine{kind: logInfo, label: text, at: time.Now()})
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

func (l *activityLog) append(line logLine) {
	l.lines = append(l.lines, line)
	if line.active && line.kind == logRequest {
		l.byID[line.id] = len(l.lines) - 1
	}
	if len(l.lines) > maxLogLines {
		// Drop the oldest lines and rebuild the request index.
		drop := len(l.lines) - maxLogLines
		l.lines = append(l.lines[:0], l.lines[drop:]...)
		l.byID = make(map[uint64]int, len(l.byID))
		for i, line := range l.lines {
			if line.active && line.kind == logRequest {
				l.byID[line.id] = i
			}
		}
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

// paneHeight returns the height of the activity pane (border included):
// enough for the recent lines, but never more than half the available
// content height and at least 3 lines.
func (l *activityLog) paneHeight(avail int) int {
	h := len(l.lines) + 2
	if h > 12 {
		h = 12
	}
	if h < 3 {
		h = 3
	}
	if half := avail / 2; h > half {
		h = half
	}
	if h < 3 {
		h = 3
	}
	return h
}

// renderLogPane draws the activity window: a terminal-like box with a title
// line and the most recent entries, in-flight ones animated with the given
// spinner frame. bodyLines counts the content lines below the title.
func renderLogPane(log *activityLog, width, bodyLines, spinnerIdx int) string {
	frame := spinnerFrames[spinnerIdx%len(spinnerFrames)]

	inner := width - 6 // border + padding
	title := "activity"
	if n := log.activeCount(); n > 0 {
		title = fmt.Sprintf("activity · %d in flight", n)
	}
	var b strings.Builder
	b.WriteString(styleDim.Render(title))
	b.WriteString("\n")

	start := len(log.lines) - bodyLines
	if start < 0 {
		start = 0
	}
	for i := start; i < len(log.lines); i++ {
		line := log.lines[i]
		text := lipgloss.NewStyle().MaxWidth(inner - 2).Render(line.label)
		// Clamp the whole row to the pane's inner width: long notes would
		// otherwise wrap inside the border and corrupt the box.
		clamp := lipgloss.NewStyle().MaxWidth(inner)
		var row string
		switch {
		case line.active:
			row = styleAccent.Render(frame) + " " + text
		case line.kind == logInfo:
			row = styleDim.Render("  " + line.label)
		default:
			mark := styleErr.Render("✘")
			if line.ok {
				mark = styleOK.Render("✔")
			}
			suffix := ""
			if line.note != "" {
				suffix = " " + line.note
			}
			if line.elapsed > 0 {
				suffix += styleDim.Render(" " + line.elapsed.Round(10*time.Millisecond).String())
			}
			row = mark + " " + text + suffix
		}
		b.WriteString(clamp.Render(row) + "\n")
	}
	if len(log.lines) == 0 {
		b.WriteString(styleDim.Render("no activity yet") + "\n")
	}

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorDim).
		Padding(0, 1).
		Width(width - 2).
		Render(strings.TrimRight(b.String(), "\n"))
	return box
}
