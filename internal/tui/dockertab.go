package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/dockerreg"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// dockerAvailFilter cycles the Docker tab's availability filter.
type dockerAvailFilter int

const (
	dockerFilterAll dockerAvailFilter = iota
	dockerFilterAvailable
	dockerFilterMissing
)

func (f dockerAvailFilter) String() string {
	switch f {
	case dockerFilterAvailable:
		return "Available"
	case dockerFilterMissing:
		return "Not available"
	default:
		return "All"
	}
}

// dockerTab lists the open dependabot Docker image PRs and shows whether the
// updated image is available on the configured registry mirrors. It only
// exists when /etc/docker/daemon.json configures at least one mirror.
type dockerTab struct {
	deps     Deps
	mirrors  []string
	entries  []housekeeping.DockerPRWithChecks
	cursor   int
	expanded map[string]bool
	filter   filterBar
	availFlt dockerAvailFilter
	loading  bool
	busy     string // "merging" while a merge runs
	err      string
	last     time.Time
	// marked maps entryKey → true for PRs queued for the bulk merge.
	marked map[string]bool

	lastWidth int
	lastViewH int
}

func newDockerTab(deps Deps) *dockerTab {
	return &dockerTab{
		deps:      deps,
		mirrors:   deps.Mirrors,
		expanded:  map[string]bool{},
		filter:    newFilterBar("filter repo, image, title"),
		marked:    map[string]bool{},
		lastWidth: 100,
		lastViewH: 20,
	}
}

type dockerLoadedMsg struct {
	entries []housekeeping.DockerPRWithChecks
	err     error
	at      time.Time
}

func (t *dockerTab) Name() string { return "Docker" }

func (t *dockerTab) InterceptsKeys() bool { return t.filter.Active() }

func (t *dockerTab) ConsumesEsc() bool { return t.filter.Active() || t.filter.HasQuery() }

func (t *dockerTab) SpinnerActive() bool { return t.loading || t.busy != "" }

func (t *dockerTab) Init() tea.Cmd {
	_, cmd := t.startReload()
	return cmd
}

func (t *dockerTab) OnEnter() tea.Cmd {
	if len(t.entries) == 0 && !t.loading {
		_, cmd := t.startReload()
		return cmd
	}
	return nil
}

func (t *dockerTab) InfoLabel() string {
	if t.loading {
		if len(t.entries) > 0 {
			return "refreshing Docker PRs…"
		}
		return "loading Docker PRs…"
	}
	visible := t.filteredEntries()
	parts := []string{}
	if len(visible) > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d", min(t.cursor+1, len(visible)), len(visible)))
	}
	if len(t.marked) > 0 {
		parts = append(parts, fmt.Sprintf("%d marked", len(t.marked)))
	}
	if !t.last.IsZero() {
		parts = append(parts, "updated "+t.last.Format("15:04:05"))
	}
	return strings.Join(parts, " · ")
}

func (t *dockerTab) FooterBindings() []key.Binding {
	if t.filter.Active() {
		return []key.Binding{
			key.NewBinding(key.WithHelp("enter", "lock filter")),
			key.NewBinding(key.WithHelp("esc", "clear filter")),
		}
	}
	mergeDesc := "merge"
	if len(t.marked) > 0 {
		mergeDesc = fmt.Sprintf("merge (%d)", len(t.marked))
	}
	out := []key.Binding{
		navKeys.Down,
		prKeys.Expand,
		navKeys.Mark,
		prKeys.MarkReady,
		key.NewBinding(key.WithHelp("m", mergeDesc)),
		navKeys.Filter,
		navKeys.CycleFilter,
		navKeys.OpenBrowser,
		navKeys.Refresh,
	}
	if len(t.marked) > 0 {
		out = append(out, navKeys.ClearMarks)
	}
	return out
}

func (t *dockerTab) HelpSections() []helpSection {
	return []helpSection{
		{
			Title: "Docker PR Navigation",
			Bindings: []key.Binding{
				navKeys.Down,
				navKeys.Top,
				navKeys.PageDown,
				prKeys.Expand,
				prKeys.Collapse,
				navKeys.Filter,
				navKeys.CycleFilter,
			},
		},
		{
			Title: "Docker PR Actions",
			Bindings: []key.Binding{
				navKeys.Mark,
				prKeys.MarkReady,
				navKeys.ClearMarks,
				navKeys.OpenBrowser,
				prKeys.Merge,
				navKeys.Refresh,
			},
		},
	}
}

func (t *dockerTab) startReload() (*dockerTab, tea.Cmd) {
	if t.loading || t.deps.Eng == nil {
		return t, nil
	}
	t.loading = true
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	mirrors := t.mirrors
	send := t.deps.Send

	cmd := func() tea.Msg {
		label := "scan Docker image PRs"
		if send != nil {
			send(logActionMsg{label: label})
		}
		entries, err := housekeeping.CollectDockerPRs(ctx, eng, mirrors)
		note := ""
		if err != nil {
			note = err.Error()
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
		}
		return dockerLoadedMsg{entries: entries, err: err, at: time.Now()}
	}
	return t, cmd
}

type dockerBulkMergeDoneMsg struct {
	merged []housekeeping.DockerPRWithChecks
	failed int
	note   string
}

type dockerMergeDoneMsg struct {
	repo   string
	number int
	sha    string
	err    error
}

func (t *dockerTab) Update(msg tea.Msg, verbose bool) (Tab, tea.Cmd) {
	switch msg := msg.(type) {
	case dockerLoadedMsg:
		return t, t.handleLoadedMsg(msg)
	case dockerMergeDoneMsg:
		return t, t.handleMergeDone(msg)
	case dockerBulkMergeDoneMsg:
		return t, t.handleBulkMergeDone(msg)
	case dockerActionCancelledMsg:
		t.busy = ""
		return t, nil
	case tea.PasteMsg:
		return t, t.handlePaste(msg)
	case tea.MouseWheelMsg:
		t.handleWheel(msg)
		return t, nil
	case tea.MouseClickMsg:
		t.handleMouseClick(msg.Mouse())
		return t, nil
	case tea.KeyPressMsg:
		return t, t.handleKey(msg)
	}
	return t, nil
}

func (t *dockerTab) handleMergeDone(msg dockerMergeDoneMsg) tea.Cmd {
	t.busy = ""
	if msg.err != nil {
		_, reloadCmd := t.startReload()
		return tea.Batch(setStatusCmd(fmt.Sprintf("merge of %s#%d failed: %v", msg.repo, msg.number, msg.err), true), reloadCmd)
	}
	t.dropEntry(msg.repo, msg.number)
	delete(t.marked, entryKey(msg.repo, msg.number))
	t.clampCursor()
	_, reloadCmd := t.startReload()
	return tea.Batch(
		setStatusCmd(fmt.Sprintf("merged %s/%s#%d (%s)", t.deps.Cfg.Org, msg.repo, msg.number, housekeeping.ShortSHA(msg.sha)), false),
		reloadCmd,
	)
}

func (t *dockerTab) handleBulkMergeDone(msg dockerBulkMergeDoneMsg) tea.Cmd {
	t.busy = ""
	t.removeMerged(msg.merged)
	t.clampCursor()
	_, reloadCmd := t.startReload()
	statusCmd := setStatusCmd("merged "+msg.note, false)
	if msg.failed > 0 {
		statusCmd = setStatusCmd("bulk merge: "+msg.note, true)
	}
	return tea.Batch(statusCmd, reloadCmd)
}

func (t *dockerTab) dropEntry(repo string, number int) {
	kept := t.entries[:0]
	for _, e := range t.entries {
		if e.Info.Repo == repo && e.Info.Number == number {
			continue
		}
		kept = append(kept, e)
	}
	t.entries = kept
}

// removeMerged drops merged entries from the list and clears their marks.
func (t *dockerTab) removeMerged(merged []housekeeping.DockerPRWithChecks) {
	drop := map[string]bool{}
	for _, e := range merged {
		k := entryKey(e.Info.Repo, e.Info.Number)
		drop[k] = true
		delete(t.marked, k)
	}
	kept := t.entries[:0]
	for _, e := range t.entries {
		if drop[entryKey(e.Info.Repo, e.Info.Number)] {
			continue
		}
		kept = append(kept, e)
	}
	t.entries = kept
}

func (t *dockerTab) handleLoadedMsg(msg dockerLoadedMsg) tea.Cmd {
	t.loading = false
	if msg.err != nil {
		t.err = msg.err.Error()
		t.clampCursor()
		return setStatusCmd("Docker PR load failed: "+msg.err.Error(), true)
	}
	t.err = ""
	t.entries = msg.entries
	t.last = msg.at
	t.pruneMarks()
	t.clampCursor()
	return nil
}

// pruneMarks drops marks whose PR is no longer in the entry list.
func (t *dockerTab) pruneMarks() {
	live := make(map[string]bool, len(t.entries))
	for _, e := range t.entries {
		live[entryKey(e.Info.Repo, e.Info.Number)] = true
	}
	for k := range t.marked {
		if !live[k] {
			delete(t.marked, k)
		}
	}
}

func (t *dockerTab) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if !t.filter.Active() {
		return nil
	}
	var cmd tea.Cmd
	t.filter, cmd = t.filter.Update(msg)
	t.clampCursor()
	return cmd
}

func (t *dockerTab) handleWheel(msg tea.MouseWheelMsg) {
	switch msg.Mouse().Button {
	case tea.MouseWheelUp:
		t.moveCursor(-1)
	case tea.MouseWheelDown:
		t.moveCursor(1)
	}
}

func (t *dockerTab) handleMouseClick(mouse tea.Mouse) {
	if mouse.Button != tea.MouseLeft {
		return
	}
	rows, _ := t.buildDisplayLines(t.lastWidth)
	// Summary strip = 1 row; optional filter bar = 1 row; header = 1 row.
	topRows := 2
	if t.filter.View(NewTheme(true), t.lastWidth) != "" {
		topRows++
	}
	if mouse.Y < topRows {
		return
	}
	entryIdx, scrolledUp := t.clickedEntry(rows, mouse.Y-topRows, max(1, t.lastViewH-topRows))
	if scrolledUp {
		t.moveCursor(-1)
		return
	}
	if entryIdx < 0 {
		return
	}
	if t.cursor == entryIdx {
		e := t.filteredEntries()[t.cursor]
		k := entryKey(e.Info.Repo, e.Info.Number)
		t.expanded[k] = !t.expanded[k]
		return
	}
	t.cursor = entryIdx
}

func (t *dockerTab) clickedEntry(rows []dockerDisplayRow, listY, budget int) (entryIdx int, scrollUp bool) {
	start, end, above, _ := scrollWindow(len(rows), t.findCursorLine(rows), budget)
	if above > 0 {
		if listY == 0 {
			return -1, true
		}
		listY--
	}
	idx := start + listY
	if idx < start || idx >= end || idx >= len(rows) {
		return -1, false
	}
	return rows[idx].entryIdx, false
}

func (t *dockerTab) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if t.filter.Active() {
		var cmd tea.Cmd
		t.filter, cmd = t.filter.Update(msg)
		t.clampCursor()
		return cmd
	}
	if cmd, handled := t.handleNavKey(msg); handled {
		return cmd
	}
	return t.handleActionKey(msg)
}

func (t *dockerTab) handleNavKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	return dispatchKey(msg, []keyAction{
		{navKeys.Back, func() tea.Cmd {
			if t.filter.HasQuery() {
				t.filter.Clear()
				t.clampCursor()
			}
			return nil
		}},
		{navKeys.Filter, t.filter.Start},
		{navKeys.CycleFilter, func() tea.Cmd {
			t.availFlt = (t.availFlt + 1) % 3
			t.cursor = 0
			return setStatusCmd("Docker filter: "+t.availFlt.String(), false)
		}},
		{navKeys.Down, func() tea.Cmd { t.moveCursor(1); return nil }},
		{navKeys.Up, func() tea.Cmd { t.moveCursor(-1); return nil }},
		{navKeys.Top, func() tea.Cmd { t.cursor = 0; t.clampCursor(); return nil }},
		{navKeys.Bottom, func() tea.Cmd {
			t.cursor = max(0, len(t.filteredEntries())-1)
			t.clampCursor()
			return nil
		}},
		{navKeys.PageDown, func() tea.Cmd { t.moveCursor(max(1, t.lastViewH/2)); return nil }},
		{navKeys.PageUp, func() tea.Cmd { t.moveCursor(-max(1, t.lastViewH/2)); return nil }},
	})
}

func (t *dockerTab) handleActionKey(msg tea.KeyPressMsg) tea.Cmd {
	cmd, _ := dispatchKey(msg, []keyAction{
		{navKeys.Refresh, t.refreshCmd},
		{navKeys.OpenBrowser, t.openBrowserCmd},
		{navKeys.Mark, func() tea.Cmd {
			if e, ok := t.selected(); ok {
				t.toggleMarked(e)
			}
			return nil
		}},
		{prKeys.MarkReady, t.toggleMarkAllReady},
		{navKeys.ClearMarks, t.clearMarksCmd},
		{prKeys.Merge, t.requestMerge},
		{prKeys.Expand, func() tea.Cmd { t.toggleSelectedExpand(); return nil }},
		{prKeys.Collapse, func() tea.Cmd { t.collapseSelected(); return nil }},
	})
	return cmd
}

func (t *dockerTab) toggleMarked(e housekeeping.DockerPRWithChecks) {
	k := entryKey(e.Info.Repo, e.Info.Number)
	if t.marked[k] {
		delete(t.marked, k)
	} else {
		t.marked[k] = true
	}
}

// toggleMarkAllReady marks or unmarks every mergeable visible PR.
func (t *dockerTab) toggleMarkAllReady() tea.Cmd {
	var ready []housekeeping.DockerPRWithChecks
	allMarked := true
	for _, e := range t.filteredEntries() {
		if _, ok := housekeeping.MergeBlocker(e.PRWithChecks); ok {
			ready = append(ready, e)
			if !t.marked[entryKey(e.Info.Repo, e.Info.Number)] {
				allMarked = false
			}
		}
	}
	if len(ready) == 0 {
		return setStatusCmd("no mergeable PRs visible", false)
	}
	if allMarked {
		for _, e := range ready {
			delete(t.marked, entryKey(e.Info.Repo, e.Info.Number))
		}
		return setStatusCmd(fmt.Sprintf("unmarked %d ready PR%s", len(ready), plural(len(ready))), false)
	}
	for _, e := range ready {
		t.marked[entryKey(e.Info.Repo, e.Info.Number)] = true
	}
	return setStatusCmd(fmt.Sprintf("marked %d ready PR%s", len(ready), plural(len(ready))), false)
}

func (t *dockerTab) clearMarksCmd() tea.Cmd {
	if len(t.marked) > 0 {
		t.marked = map[string]bool{}
	}
	return setStatusCmd("marks cleared", false)
}

func (t *dockerTab) markedEntries() []housekeeping.DockerPRWithChecks {
	var out []housekeeping.DockerPRWithChecks
	for _, e := range t.entries {
		if t.marked[entryKey(e.Info.Repo, e.Info.Number)] {
			out = append(out, e)
		}
	}
	return out
}

// requestMerge merges the marked PRs, or the selected one when nothing is
// marked, after a confirmation dialog. Both paths clean up the head branch.
func (t *dockerTab) requestMerge() tea.Cmd {
	if t.busy != "" {
		return setStatusCmd("already "+t.busy, true)
	}
	if len(t.marked) > 0 {
		return t.requestBulkMerge()
	}
	e, ok := t.selected()
	if !ok {
		return nil
	}
	if reason, mergeable := housekeeping.MergeBlocker(e.PRWithChecks); !mergeable {
		return setStatusCmd(fmt.Sprintf("%s#%d cannot be merged: %s", e.Info.Repo, e.Info.Number, reason), true)
	}
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	info := e.Info
	title := fmt.Sprintf("Merge %s/%s#%d?", t.deps.Cfg.Org, info.Repo, info.Number)
	run := func() tea.Msg {
		sha, err := mergeSinglePR(ctx, eng, send, e.PRWithChecks)
		return dockerMergeDoneMsg{repo: info.Repo, number: info.Number, sha: sha, err: err}
	}
	t.busy = "merging"
	return requestConfirmCmd(confirmRequest{
		Title:        title,
		Body:         info.Title,
		ConfirmLabel: "Merge",
		Destructive:  true,
		OnConfirm:    run,
		OnCancel:     func() tea.Msg { return dockerActionCancelledMsg{} },
	})
}

// requestBulkMerge merges every marked PR whose checks passed. Docker PRs are
// independent image bumps, so no dependency ordering applies.
func (t *dockerTab) requestBulkMerge() tea.Cmd {
	if t.busy != "" {
		return setStatusCmd("already "+t.busy, true)
	}
	entries, blocked := t.partitionMarkedMergeTargets()
	if len(entries) == 0 {
		return setStatusCmd("none of the marked PRs can be merged ("+strings.Join(blocked, "; ")+")", true)
	}
	lines := t.bulkMergeConfirmLines(entries, blocked)
	t.busy = "merging"
	return requestConfirmCmd(confirmRequest{
		Title:        lines[0],
		Body:         strings.Join(lines[1:], "\n"),
		ConfirmLabel: "Merge",
		Destructive:  true,
		OnConfirm:    t.executeBulkMergeCmd(entries),
		OnCancel:     func() tea.Msg { return dockerActionCancelledMsg{} },
	})
}

func (t *dockerTab) partitionMarkedMergeTargets() (mergeable []housekeeping.DockerPRWithChecks, blocked []string) {
	for _, e := range t.markedEntries() {
		reason, ok := housekeeping.MergeBlocker(e.PRWithChecks)
		if !ok {
			blocked = append(blocked, fmt.Sprintf("%s#%d: %s", e.Info.Repo, e.Info.Number, reason))
			continue
		}
		mergeable = append(mergeable, e)
	}
	return mergeable, blocked
}

func (t *dockerTab) bulkMergeConfirmLines(entries []housekeeping.DockerPRWithChecks, blocked []string) []string {
	org := t.deps.Cfg.Org
	prItems := make([]string, 0, len(entries))
	for _, e := range entries {
		prItems = append(prItems, fmt.Sprintf("%s/%s#%d — %s", org, e.Info.Repo, e.Info.Number, e.Info.Title))
	}
	lines := bulletLines(fmt.Sprintf("Merge %d PR%s:", len(entries), plural(len(entries))), prItems, 10)
	for _, b := range blocked {
		lines = append(lines, "  – skipped "+b)
	}
	return lines
}

func (t *dockerTab) executeBulkMergeCmd(entries []housekeeping.DockerPRWithChecks) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	org := t.deps.Cfg.Org
	return func() tea.Msg {
		var merged []housekeeping.DockerPRWithChecks
		var notes []string
		failed := 0
		for _, e := range entries {
			sha, err := mergeSinglePR(ctx, eng, send, e.PRWithChecks)
			if err != nil {
				failed++
				notes = append(notes, fmt.Sprintf("%s#%d: %v", e.Info.Repo, e.Info.Number, err))
				continue
			}
			merged = append(merged, e)
			notes = append(notes, fmt.Sprintf("%s/%s#%d (%s)", org, e.Info.Repo, e.Info.Number, housekeeping.ShortSHA(sha)))
		}
		note := strings.Join(notes, ", ")
		if failed > 0 {
			note = fmt.Sprintf("%d merged, %d failed: %s", len(merged), failed, note)
		}
		return dockerBulkMergeDoneMsg{merged: merged, failed: failed, note: note}
	}
}

type dockerActionCancelledMsg struct{}

func (t *dockerTab) refreshCmd() tea.Cmd {
	if t.loading || t.busy != "" {
		return nil
	}
	_, cmd := t.startReload()
	return cmd
}

func (t *dockerTab) openBrowserCmd() tea.Cmd {
	if e, ok := t.selected(); ok && e.Info.URL != "" {
		return openURLCmd(e.Info.URL)
	}
	return nil
}

func (t *dockerTab) toggleSelectedExpand() {
	if e, ok := t.selected(); ok {
		k := entryKey(e.Info.Repo, e.Info.Number)
		t.expanded[k] = !t.expanded[k]
	}
}

func (t *dockerTab) collapseSelected() {
	if e, ok := t.selected(); ok {
		delete(t.expanded, entryKey(e.Info.Repo, e.Info.Number))
	}
}

func (t *dockerTab) filteredEntries() []housekeeping.DockerPRWithChecks {
	var out []housekeeping.DockerPRWithChecks
	for _, e := range t.entries {
		if !t.matchesAvailFilter(e) {
			continue
		}
		if !t.filter.Matches(e.Info.Repo, e.Info.Title, e.Image, e.Tag,
			fmt.Sprintf("#%d", e.Info.Number), e.Info.HeadRef) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (t *dockerTab) matchesAvailFilter(e housekeeping.DockerPRWithChecks) bool {
	switch t.availFlt {
	case dockerFilterAvailable:
		return e.Availability == dockerreg.Available
	case dockerFilterMissing:
		return e.Availability != dockerreg.Available
	default:
		return true
	}
}

func (t *dockerTab) moveCursor(delta int) {
	visible := t.filteredEntries()
	if len(visible) == 0 {
		t.cursor = 0
		return
	}
	t.cursor += delta
	t.clampCursor()
}

func (t *dockerTab) clampCursor() {
	visible := t.filteredEntries()
	if t.cursor >= len(visible) {
		t.cursor = len(visible) - 1
	}
	if t.cursor < 0 {
		t.cursor = 0
	}
}

func (t *dockerTab) selected() (housekeeping.DockerPRWithChecks, bool) {
	visible := t.filteredEntries()
	if t.cursor < 0 || t.cursor >= len(visible) {
		return housekeeping.DockerPRWithChecks{}, false
	}
	return visible[t.cursor], true
}

type dockerDisplayRow struct {
	text     string
	entryIdx int // -1 for detail lines
	isCursor bool
}

func (t *dockerTab) buildDisplayLines(width int) ([]dockerDisplayRow, int) {
	return t.renderDisplayLines(NewTheme(true), width)
}

func (t *dockerTab) renderDisplayLines(th Theme, width int) ([]dockerDisplayRow, int) {
	visible := t.filteredEntries()
	repoW, imageW, mirrorW, checksW := dockerColumns(width)

	var rows []dockerDisplayRow
	cursorLine := 0
	for i, e := range visible {
		isSelected := i == t.cursor
		if isSelected {
			cursorLine = len(rows)
		}
		expanded := t.expanded[entryKey(e.Info.Repo, e.Info.Number)]
		marked := t.marked[entryKey(e.Info.Repo, e.Info.Number)]
		rows = append(rows, renderDockerRow(th, e, i, isSelected, expanded, marked, repoW, imageW, mirrorW, checksW, width))
		if expanded {
			rows = append(rows, dockerDetailRows(th, e, width)...)
		}
	}
	return rows, cursorLine
}

func dockerDetailRows(th Theme, e housekeeping.DockerPRWithChecks, width int) []dockerDisplayRow {
	var rows []dockerDisplayRow
	add := func(lines []string) {
		for _, dl := range lines {
			rows = append(rows, dockerDisplayRow{text: dl, entryIdx: -1})
		}
	}
	add(prDetailLines(th, e.PRWithChecks, width))
	add(mirrorDetailLines(th, e, width))
	add(checkDetailLines(th, e.Checks, width))
	return rows
}

func (t *dockerTab) findCursorLine(rows []dockerDisplayRow) int {
	for i, r := range rows {
		if r.isCursor {
			return i
		}
	}
	return 0
}

func renderDockerRow(th Theme, e housekeeping.DockerPRWithChecks, idx int, isSelected, expanded, marked bool, repoW, imageW, mirrorW, checksW, width int) dockerDisplayRow {
	marker := "  "
	if isSelected {
		marker = th.Cursor.Render("▸ ")
		if expanded {
			marker = th.Cursor.Render("▾ ")
		}
	}
	flag := "  "
	if marked {
		flag = th.Accent.Render("● ")
	}
	image := dockerMainLabel(e)
	line := " " + row(
		marker+flag,
		cell(e.Info.Repo, repoW),
		cell(fmt.Sprintf("#%d", e.Info.Number), 6),
		cell(image, imageW),
		clampLine(mirrorLabel(th, e), mirrorW),
		clampLine(checksLabel(th, e.Checks), checksW),
	)
	if isSelected {
		line = th.ActiveRow.Render(padRight(line, width))
	} else {
		line = clampLine(line, width)
	}
	return dockerDisplayRow{text: line, entryIdx: idx, isCursor: isSelected}
}

func dockerImageLabel(e housekeeping.DockerPRWithChecks) string {
	if e.Image == "" {
		return e.Info.Title
	}
	if e.Tag != "" {
		return e.Image + ":" + e.Tag
	}
	return e.Image
}

// dockerMainLabel renders the image column: the base-branch version with an
// arrow to the bumped one, e.g. "node:24.21-alpine → 24.24-alpine". Entries
// without a resolved base version keep the plain bumped reference.
func dockerMainLabel(e housekeeping.DockerPRWithChecks) string {
	if e.MainTag == "" || e.MainTag == e.Tag {
		return dockerImageLabel(e)
	}
	if e.Image == "" {
		return e.Info.Title
	}
	return e.Image + ":" + e.MainTag + " → " + e.Tag
}

// mirrorLabel summarises the probe results of one entry: the count of
// mirrors serving the image out of the mirrors probed for it.
func mirrorLabel(th Theme, e housekeeping.DockerPRWithChecks) string {
	if e.Image == "" || len(e.Mirrors) == 0 {
		return th.Dim.Render("–")
	}
	avail := 0
	for _, m := range e.Mirrors {
		if m.Avail == dockerreg.Available {
			avail++
		}
	}
	label := fmt.Sprintf("%d/%d", avail, len(e.Mirrors))
	switch e.Availability {
	case dockerreg.Available:
		return th.OK.Render("✔ " + label)
	case dockerreg.Missing:
		return th.Err.Render("✗ " + label)
	default:
		return th.Dim.Render("? " + label)
	}
}

func mirrorDetailLines(th Theme, e housekeeping.DockerPRWithChecks, width int) []string {
	if e.Image == "" {
		return []string{clampLine("        "+th.Dim.Render("(group bump — no single image in title)"), width)}
	}
	ref := e.Image
	if e.PrevTag != "" && e.Tag != "" {
		ref = fmt.Sprintf("%s:%s → %s:%s", e.Image, e.PrevTag, e.Image, e.Tag)
	} else if e.Tag != "" {
		ref = e.Image + ":" + e.Tag
	}
	lines := []string{clampLine("        "+th.Dim.Render("image "+ref), width)}
	if e.MainTag != "" {
		note := "on main"
		if e.MainTag == e.Tag {
			note = "on main (already up to date)"
		}
		lines = append(lines, clampLine("        "+th.Dim.Render(fmt.Sprintf("main pins %s:%s (%s)", e.Image, e.MainTag, note)), width))
	}
	for _, m := range e.Mirrors {
		host := dockerreg.NormalizeMirror(m.Mirror)
		host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
		switch m.Avail {
		case dockerreg.Available:
			lines = append(lines, clampLine("        "+th.OK.Render("✔ ")+" "+host+th.Dim.Render(" has the image"), width))
		case dockerreg.Missing:
			lines = append(lines, clampLine("        "+th.Err.Render("✗ ")+" "+host+th.Dim.Render(" does not have it yet"), width))
		default:
			note := "unknown"
			if m.Err != nil {
				note = m.Err.Error()
			}
			lines = append(lines, clampLine("        "+th.Warn.Render("? ")+" "+host+th.Dim.Render(" "+note), width))
		}
	}
	return lines
}

func (t *dockerTab) View(th Theme, width, height int) string {
	t.lastWidth = width
	t.lastViewH = height

	if placeholder, empty := t.emptyPlaceholder(th, width, height); empty {
		return placeholder
	}

	top := []string{t.renderSummaryStrip(th, width)}
	if fltLine := t.filter.View(th, width); fltLine != "" {
		top = append(top, fltLine)
	}
	if len(t.filteredEntries()) == 0 {
		body := emptyState(th, width, max(1, height-len(top)), th.Dim.Render("∅"),
			"No Docker PRs match "+t.availFlt.String()+" and the current filter",
			"press f to cycle the availability filter, esc to clear the search")
		return fitLines(strings.Join(top, "\n")+"\n"+body, height)
	}

	out := make([]string, 0, len(top)+1)
	out = append(out, top...)
	out = append(out, clampLine(dockerTableHeader(th, width), width))
	rows, cursorLine := t.renderDisplayLines(th, width)
	start, end, above, below := scrollWindow(len(rows), cursorLine, max(1, height-len(out)))
	if above > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▴ %d more above", above)))
	}
	for i := start; i < end; i++ {
		out = append(out, rows[i].text)
	}
	if below > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▾ %d more below", below)))
	}
	return fitLines(strings.Join(out, "\n"), height)
}

func (t *dockerTab) emptyPlaceholder(th Theme, width, height int) (string, bool) {
	switch {
	case t.loading && len(t.entries) == 0:
		return paddedMessage(th, width, height, "loading Docker image PRs…"), true
	case t.err != "" && len(t.entries) == 0:
		return emptyState(th, width, height, th.Err.Render("✗"), "Failed to load Docker PRs: "+t.err, "press r to retry"), true
	case len(t.entries) == 0:
		return emptyState(th, width, height, th.OK.Render("✓"), "No open Docker image PRs", "dependabot is up to date"), true
	default:
		return "", false
	}
}

func dockerTableHeader(th Theme, width int) string {
	repoW, imageW, mirrorW, checksW := dockerColumns(width)
	return " " + row(
		th.HeaderCell.Render(cell("", 2)),
		th.HeaderCell.Render(cell("REPO", repoW)),
		th.HeaderCell.Render(cell("#", 6)),
		th.HeaderCell.Render(cell("IMAGE", imageW)),
		th.HeaderCell.Render(cell("MIRROR", mirrorW)),
		th.HeaderCell.Render(cell("CHECKS", checksW)),
	)
}

func (t *dockerTab) renderSummaryStrip(th Theme, width int) string {
	s := housekeeping.SummarizeDockerMirrors(t.entries)
	left := " " + th.Summary.Render(fmt.Sprintf("%d docker PR%s", s.Total, plural(s.Total))) +
		th.Dim.Render(" · ") + th.OK.Render(fmt.Sprintf("%d mirrored", s.Available)) +
		th.Dim.Render(" · ") + th.Err.Render(fmt.Sprintf("%d missing", s.Missing)) +
		th.Dim.Render(" · ") + th.Warn.Render(fmt.Sprintf("%d unknown", s.Unknown))
	var rightParts []string
	if t.availFlt != dockerFilterAll {
		rightParts = append(rightParts, th.Dim.Render("Filter: ")+th.Accent.Render(t.availFlt.String())+th.Dim.Render(" (f) "))
	}
	if len(t.mirrors) > 0 {
		rightParts = append(rightParts, th.Dim.Render("Mirrors: "+dockerMirrorHosts(t.mirrors)))
	}
	right := ""
	if len(rightParts) > 0 {
		right = strings.Join(rightParts, th.Dim.Render("  ")) + " "
	}

	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if lw+2+rw <= width {
		return clampLine(left+strings.Repeat(" ", width-lw-rw)+right, width)
	}
	return clampLine(left, width)
}

func dockerMirrorHosts(mirrors []string) string {
	hosts := make([]string, 0, len(mirrors))
	for _, m := range mirrors {
		m = strings.TrimPrefix(strings.TrimPrefix(m, "https://"), "http://")
		hosts = append(hosts, m)
	}
	return strings.Join(hosts, ", ")
}

const (
	dockerMinImage = 10
	dockerMirrorW  = 8
)

func dockerColumns(width int) (repo, image, mirror, checks int) {
	repo, mirror, checks = 24, dockerMirrorW, 18
	// Leading space (1) + marker/flag (4) + # (6) + 5 separators (5) = 16.
	avail := width - 16
	if short := repo + checks + dockerMinImage - avail; short > 0 {
		if d := min(short, checks-8); d > 0 {
			checks -= d
			short -= d
		}
		repo -= min(short, repo-12)
	}
	image = avail - repo - checks - mirror
	return repo, max(image, dockerMinImage), mirror, checks
}
