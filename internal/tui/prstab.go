package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type prStatusFilter int

const (
	prFilterAll prStatusFilter = iota
	prFilterReady
	prFilterFailed
	prFilterRunning
)

func (f prStatusFilter) String() string {
	switch f {
	case prFilterReady:
		return "Ready"
	case prFilterFailed:
		return "Failed"
	case prFilterRunning:
		return "Running"
	default:
		return "All"
	}
}

type prsTab struct {
	deps      Deps
	wf        workflowSnapshot
	entries   []housekeeping.PRWithChecks
	cursor    int
	expanded  map[string]bool // repo#number -> show details
	marked    map[string]bool // repo#number -> marked for bulk merge
	filter    filterBar
	statusFlt prStatusFilter
	loading   bool
	busy      string // "merging"/"restarting" while a write action runs
	fromCache bool   // entries came from the on-disk snapshot, not a fresh scan
	err       string
	last      time.Time
	lastWidth int
	lastViewH int
}

func newPRsTab(deps Deps) *prsTab {
	return &prsTab{
		deps:      deps,
		expanded:  map[string]bool{},
		marked:    map[string]bool{},
		filter:    newFilterBar("filter repo, title, branch, #nr"),
		lastWidth: 100,
		lastViewH: 20,
	}
}

type prsRepoMsg struct {
	repo    string
	entries []housekeeping.PRWithChecks
	err     error
}

type prsLoadedMsg struct {
	err error
	at  time.Time
}

type prsStreamMsg struct {
	ch    <-chan tea.Msg
	inner tea.Msg
}

type mergeDoneMsg struct {
	repo   string
	number int
	sha    string
	err    error
}

type bulkMergeDoneMsg struct {
	merged []housekeeping.PRWithChecks
	failed int
	note   string
}

type restartDoneMsg struct {
	restarted int
	failed    int
	note      string
}

func (t *prsTab) Name() string { return "PRs" }

func (t *prsTab) InterceptsKeys() bool { return t.filter.Active() }

func (t *prsTab) ConsumesEsc() bool { return t.filter.Active() || t.filter.HasQuery() }

func (t *prsTab) SpinnerActive() bool { return t.loading || t.busy != "" }

func (t *prsTab) FooterBindings() []key.Binding {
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
		prKeys.Rerun,
		navKeys.Filter,
		navKeys.CycleFilter,
		navKeys.OpenBrowser,
		jumpKeys.Pins,
		jumpKeys.Features,
		navKeys.Refresh,
	}
	if len(t.marked) > 0 {
		out = append(out, navKeys.ClearMarks)
	}
	return out
}

func (t *prsTab) HelpSections() []helpSection {
	return []helpSection{
		{
			Title: "PR Navigation & Filtering",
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
			Title: "PR Actions",
			Bindings: []key.Binding{
				navKeys.Mark,
				prKeys.MarkReady,
				navKeys.ClearMarks,
				prKeys.Merge,
				prKeys.Rerun,
				jumpKeys.Pins,
				jumpKeys.Sync,
				jumpKeys.Features,
				navKeys.OpenBrowser,
				navKeys.Refresh,
			},
		},
	}
}

func (t *prsTab) Init() tea.Cmd {
	if t.deps.Eng != nil {
		if entries, at := housekeeping.LoadCachedPRs(t.deps.Eng); len(entries) > 0 {
			t.entries = entries
			t.last = at
			t.fromCache = true
		}
	}
	_, cmd := t.startReload()
	return cmd
}

func (t *prsTab) OnEnter() tea.Cmd {
	if len(t.entries) == 0 && !t.loading {
		_, cmd := t.startReload()
		return cmd
	}
	return nil
}

func (t *prsTab) InfoLabel() string {
	if t.busy != "" {
		return t.busy + "…"
	}
	if t.loading {
		if len(t.entries) > 0 {
			return "refreshing PRs…"
		}
		return "loading PRs…"
	}
	visible := t.filteredEntries()
	var parts []string
	if len(visible) > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d", min(t.cursor+1, len(visible)), len(visible)))
	}
	if len(t.marked) > 0 {
		parts = append(parts, fmt.Sprintf("%d marked", len(t.marked)))
	}
	if !t.last.IsZero() {
		if t.fromCache {
			parts = append(parts, "cached "+t.last.Format("15:04:05"))
		} else {
			parts = append(parts, "updated "+t.last.Format("15:04:05"))
		}
	}
	return strings.Join(parts, " · ")
}

func (t *prsTab) startReload() (*prsTab, tea.Cmd) {
	if t.loading || t.deps.Eng == nil {
		return t, nil
	}
	t.loading = true
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send

	cmd := func() tea.Msg {
		ch := make(chan tea.Msg, 32)
		go func() {
			defer close(ch)
			label := "refresh PR list"
			if send != nil {
				send(logActionMsg{label: label})
			}
			_, err := housekeeping.CollectUpdatePRsStreamed(ctx, eng, nil, func(b housekeeping.PRBatch) {
				ch <- prsRepoMsg{repo: b.Repo, entries: b.Entries, err: b.Err}
			})
			note := ""
			if err != nil {
				note = err.Error()
			}
			if send != nil {
				send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
			}
			ch <- prsLoadedMsg{err: err, at: time.Now()}
		}()
		first, ok := <-ch
		if !ok {
			return prsLoadedMsg{at: time.Now()}
		}
		return prsStreamMsg{ch: ch, inner: first}
	}
	return t, cmd
}

func (t *prsTab) Update(msg tea.Msg, verbose bool) (Tab, tea.Cmd) {
	if cmd, handled := t.handleAsyncMsg(msg, verbose); handled {
		return t, cmd
	}
	switch msg := msg.(type) {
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

func (t *prsTab) handleAsyncMsg(msg tea.Msg, verbose bool) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case prsStreamMsg:
		nextCmd := streamChanCmd(msg.ch, func(m tea.Msg) tea.Msg {
			return prsStreamMsg{ch: msg.ch, inner: m}
		}, nil)
		_, innerCmd := t.Update(msg.inner, verbose)
		return tea.Batch(innerCmd, nextCmd), true
	case prsRepoMsg:
		return t.handleRepoMsg(msg), true
	case prsLoadedMsg:
		return t.handleLoadedMsg(msg), true
	case mergeDoneMsg:
		return t.handleMergeDone(msg), true
	case bulkMergeDoneMsg:
		return t.handleBulkMergeDone(msg), true
	case restartDoneMsg:
		t.busy = ""
		t.clampCursor()
		_, reloadCmd := t.startReload()
		return tea.Batch(setStatusCmd(msg.note, msg.failed > 0), reloadCmd), true
	case prsActionCancelledMsg:
		t.busy = ""
		return nil, true
	default:
		return nil, false
	}
}

func (t *prsTab) handleRepoMsg(msg prsRepoMsg) tea.Cmd {
	if msg.err != nil {
		return setStatusCmd(fmt.Sprintf("update PRs of %s: %v", msg.repo, msg.err), true)
	}
	sel := t.selectedKey()
	t.entries = replaceRepoEntriesWithConfig(t.deps.Cfg, t.entries, msg.repo, msg.entries)
	t.restoreCursorByKey(sel)
	return nil
}

func (t *prsTab) handleLoadedMsg(msg prsLoadedMsg) tea.Cmd {
	t.loading = false
	if msg.err != nil {
		t.err = msg.err.Error()
		t.clampCursor()
		return setStatusCmd("PR load failed: "+msg.err.Error(), true)
	}
	t.err = ""
	t.fromCache = false
	t.last = msg.at
	t.clampCursor()
	return nil
}

func (t *prsTab) handleMergeDone(msg mergeDoneMsg) tea.Cmd {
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
		dataMutatedCmd(false, true, false),
		reloadCmd,
	)
}

func (t *prsTab) handleBulkMergeDone(msg bulkMergeDoneMsg) tea.Cmd {
	t.busy = ""
	t.removeMerged(msg.merged)
	t.clampCursor()
	_, reloadCmd := t.startReload()
	statusCmd := setStatusCmd("merged "+msg.note, false)
	if msg.failed > 0 {
		statusCmd = setStatusCmd("bulk merge: "+msg.note, true)
	}
	var mutateCmd tea.Cmd
	if len(msg.merged) > 0 {
		mutateCmd = dataMutatedCmd(false, true, false)
	}
	return tea.Batch(statusCmd, mutateCmd, reloadCmd)
}

func (t *prsTab) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if !t.filter.Active() {
		return nil
	}
	var cmd tea.Cmd
	t.filter, cmd = t.filter.Update(msg)
	t.clampCursor()
	return cmd
}

func (t *prsTab) handleWheel(msg tea.MouseWheelMsg) {
	switch msg.Mouse().Button {
	case tea.MouseWheelUp:
		t.moveCursor(-1)
	case tea.MouseWheelDown:
		t.moveCursor(1)
	}
}

func (t *prsTab) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if t.filter.Active() {
		sel := t.selectedKey()
		var cmd tea.Cmd
		t.filter, cmd = t.filter.Update(msg)
		t.restoreCursorByKey(sel)
		return cmd
	}
	if cmd, handled := t.handleNavKey(msg); handled {
		return cmd
	}
	return t.handleActionKey(msg)
}

func (t *prsTab) handleNavKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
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
			sel := t.selectedKey()
			t.statusFlt = (t.statusFlt + 1) % 4
			t.restoreCursorByKey(sel)
			return setStatusCmd("PR filter: "+t.statusFlt.String(), false)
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

func (t *prsTab) handleActionKey(msg tea.KeyPressMsg) tea.Cmd {
	cmd, _ := dispatchKey(msg, []keyAction{
		{navKeys.Refresh, t.refreshCmd},
		{navKeys.OpenBrowser, t.openBrowserCmd},
		{prKeys.Expand, func() tea.Cmd { t.toggleSelectedExpand(); return nil }},
		{prKeys.Collapse, func() tea.Cmd { t.collapseSelected(); return nil }},
		{navKeys.Mark, func() tea.Cmd {
			if e, ok := t.selected(); ok {
				t.toggleMarked(e)
			}
			return nil
		}},
		{prKeys.MarkReady, t.toggleMarkAllReady},
		{navKeys.ClearMarks, t.clearMarksCmd},
		{prKeys.Merge, t.requestMerge},
		{prKeys.Rerun, t.requestRestart},
		{jumpKeys.Pins, t.jumpToPinsCmd},
		{jumpKeys.Sync, t.jumpToSyncCmd},
		{jumpKeys.Features, t.jumpToFeaturesCmd},
	})
	return cmd
}

func (t *prsTab) jumpToPinsCmd() tea.Cmd {
	if e, ok := t.selected(); ok {
		return openInPinsCmd(e.Info.BaseRef)
	}
	return openInPinsCmd("")
}

func (t *prsTab) jumpToSyncCmd() tea.Cmd {
	if e, ok := t.selected(); ok && e.Info.BaseRef != "" {
		return openInSyncCmd(e.Info.BaseRef)
	}
	return nil
}

func (t *prsTab) jumpToFeaturesCmd() tea.Cmd {
	if e, ok := t.selected(); ok && strings.HasPrefix(e.Info.BaseRef, t.deps.Cfg.FeaturePrefix) {
		return openInFeaturesCmd(e.Info.BaseRef)
	}
	return openInFeaturesCmd("")
}

func (t *prsTab) refreshCmd() tea.Cmd {
	if t.loading {
		return nil
	}
	_, cmd := t.startReload()
	return cmd
}

func (t *prsTab) openBrowserCmd() tea.Cmd {
	if e, ok := t.selected(); ok && e.Info.URL != "" {
		return openURLCmd(e.Info.URL)
	}
	return nil
}

func (t *prsTab) toggleSelectedExpand() {
	if e, ok := t.selected(); ok {
		k := entryKey(e.Info.Repo, e.Info.Number)
		t.expanded[k] = !t.expanded[k]
	}
}

func (t *prsTab) collapseSelected() {
	if e, ok := t.selected(); ok {
		delete(t.expanded, entryKey(e.Info.Repo, e.Info.Number))
	}
}

func (t *prsTab) clearMarksCmd() tea.Cmd {
	if len(t.marked) > 0 {
		t.marked = map[string]bool{}
		return setStatusCmd("selection cleared", false)
	}
	return nil
}

func (t *prsTab) handleMouseClick(mouse tea.Mouse) {
	if mouse.Button != tea.MouseLeft {
		return
	}
	rows, _ := t.buildDisplayLines(t.lastWidth)
	// Row 0 = summary strip; optional filter bar = 1 row; header = 1 row.
	topRows := 2
	if t.filter.View(NewTheme(true), t.lastWidth) != "" {
		topRows++
	}
	if mouse.Y < topRows {
		return
	}
	entryIdx, scrolledUp := t.clickedPREntry(rows, mouse.Y-topRows, max(1, t.lastViewH-topRows))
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

func (t *prsTab) clickedPREntry(rows []prDisplayRow, listY, budget int) (entryIdx int, scrollUp bool) {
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

func (t *prsTab) filteredEntries() []housekeeping.PRWithChecks {
	var out []housekeeping.PRWithChecks
	for _, e := range t.entries {
		if !t.matchesStatusFilter(e) {
			continue
		}
		if !t.filter.Matches(e.Info.Repo, e.Info.Title, e.Info.BaseRef, fmt.Sprintf("#%d", e.Info.Number), e.Info.HeadRef) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (t *prsTab) matchesStatusFilter(e housekeeping.PRWithChecks) bool {
	switch t.statusFlt {
	case prFilterReady:
		_, ok := housekeeping.MergeBlocker(e)
		return ok
	case prFilterFailed:
		return e.Checks != nil && e.Checks.State == ghserv.CheckFailure
	case prFilterRunning:
		return e.Checks != nil && e.Checks.State == ghserv.CheckPending
	default:
		return true
	}
}

func entryKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func (t *prsTab) moveCursor(delta int) {
	visible := t.filteredEntries()
	if len(visible) == 0 {
		t.cursor = 0
		return
	}
	t.cursor += delta
	t.clampCursor()
}

func (t *prsTab) clampCursor() {
	visible := t.filteredEntries()
	if t.cursor >= len(visible) {
		t.cursor = len(visible) - 1
	}
	if t.cursor < 0 {
		t.cursor = 0
	}
}

func (t *prsTab) dropEntry(repo string, number int) {
	for i, e := range t.entries {
		if e.Info.Repo == repo && e.Info.Number == number {
			t.entries = append(t.entries[:i], t.entries[i+1:]...)
			break
		}
	}
}

func (t *prsTab) selected() (housekeeping.PRWithChecks, bool) {
	visible := t.filteredEntries()
	if t.cursor < 0 || t.cursor >= len(visible) {
		return housekeeping.PRWithChecks{}, false
	}
	return visible[t.cursor], true
}

func (t *prsTab) selectedKey() string {
	if e, ok := t.selected(); ok {
		return entryKey(e.Info.Repo, e.Info.Number)
	}
	return ""
}

func (t *prsTab) restoreCursorByKey(sel string) {
	if sel != "" {
		for i, e := range t.filteredEntries() {
			if entryKey(e.Info.Repo, e.Info.Number) == sel {
				t.cursor = i
				return
			}
		}
	}
	t.clampCursor()
}

// replaceRepoEntries swaps the entries of one repo for the fresh ones and
// keeps the whole list sorted by base branch group and dependency order.
func replaceRepoEntries(entries []housekeeping.PRWithChecks, repo string, fresh []housekeeping.PRWithChecks) []housekeeping.PRWithChecks {
	return replaceRepoEntriesWithConfig(nil, entries, repo, fresh)
}

func replaceRepoEntriesWithConfig(cfg *config.Config, entries []housekeeping.PRWithChecks, repo string, fresh []housekeeping.PRWithChecks) []housekeeping.PRWithChecks {
	out := make([]housekeeping.PRWithChecks, 0, len(entries)+len(fresh))
	for _, e := range entries {
		if e.Info.Repo != repo {
			out = append(out, e)
		}
	}
	out = append(out, fresh...)
	housekeeping.SortPRsByDependency(cfg, out)
	return out
}

func (t *prsTab) toggleMarked(e housekeeping.PRWithChecks) {
	k := entryKey(e.Info.Repo, e.Info.Number)
	if t.marked[k] {
		delete(t.marked, k)
	} else {
		t.marked[k] = true
	}
}

func (t *prsTab) toggleMarkAllReady() tea.Cmd {
	var ready []housekeeping.PRWithChecks
	allMarked := true
	for _, e := range t.filteredEntries() {
		if _, ok := housekeeping.MergeBlocker(e); ok {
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

func (t *prsTab) markedEntries() []housekeeping.PRWithChecks {
	var out []housekeeping.PRWithChecks
	for _, e := range t.entries {
		if t.marked[entryKey(e.Info.Repo, e.Info.Number)] {
			out = append(out, e)
		}
	}
	return out
}

func (t *prsTab) removeMerged(merged []housekeeping.PRWithChecks) {
	if len(merged) == 0 {
		return
	}
	done := map[string]bool{}
	for _, e := range merged {
		k := entryKey(e.Info.Repo, e.Info.Number)
		done[k] = true
		delete(t.marked, k)
	}
	kept := t.entries[:0]
	for _, e := range t.entries {
		if !done[entryKey(e.Info.Repo, e.Info.Number)] {
			kept = append(kept, e)
		}
	}
	t.entries = kept
}

func (t *prsTab) requestMerge() tea.Cmd {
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
	if reason, mergeable := housekeeping.MergeBlocker(e); !mergeable {
		return setStatusCmd(fmt.Sprintf("%s#%d cannot be merged: %s", e.Info.Repo, e.Info.Number, reason), true)
	}
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	info := e.Info
	title := fmt.Sprintf("Merge %s/%s#%d?", t.deps.Cfg.Org, info.Repo, info.Number)
	body := appendOrderWarnings(info.Title, housekeeping.PRMergeOrderWarnings(t.deps.Cfg, []housekeeping.PRWithChecks{e}, t.entries, t.wf.Features))
	label := fmt.Sprintf("merge %s#%d", info.Repo, info.Number)
	run := func() tea.Msg {
		if send != nil {
			send(logActionMsg{label: label})
		}
		sha, err := eng.GitHub().MergePR(ctx, info, ghserv.MergeOptions{SHA: info.HeadSHA})
		note := ""
		if err != nil {
			note = err.Error()
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
		}
		if err == nil {
			eng.CleanupMergedBranch(ctx, info, func(format string, args ...any) {
				if send != nil {
					send(logInfoMsg(fmt.Sprintf(format, args...)))
				}
			})
		}
		return mergeDoneMsg{repo: info.Repo, number: info.Number, sha: sha, err: err}
	}
	t.busy = "merging"
	return requestConfirmCmd(confirmRequest{
		Title:        title,
		Body:         body,
		ConfirmLabel: "Merge",
		Destructive:  true,
		OnConfirm:    run,
		OnCancel:     func() tea.Msg { return prsActionCancelledMsg{} },
	})
}

type prsActionCancelledMsg struct{}

// We handle prsActionCancelledMsg via an explicit cancel cmd or helper? Wait:
// let's make sure prsTab.Update handles prsActionCancelledMsg so t.busy clears!

func (t *prsTab) requestBulkMerge() tea.Cmd {
	if t.busy != "" {
		return setStatusCmd("already "+t.busy, true)
	}
	entries, blocked := t.partitionMarkedMergeTargets()
	if len(entries) == 0 {
		return setStatusCmd("none of the marked PRs can be merged ("+strings.Join(blocked, "; ")+")", true)
	}

	lines := t.bulkMergeConfirmLines(entries, blocked)
	body := appendOrderWarnings(strings.Join(lines[1:], "\n"), housekeeping.PRMergeOrderWarnings(t.deps.Cfg, entries, t.entries, t.wf.Features))
	t.busy = "merging"
	return requestConfirmCmd(confirmRequest{
		Title:        lines[0],
		Body:         body,
		ConfirmLabel: "Merge",
		Destructive:  true,
		OnConfirm:    t.executeBulkMergeCmd(entries),
		OnCancel:     func() tea.Msg { return prsActionCancelledMsg{} },
	})
}

func (t *prsTab) partitionMarkedMergeTargets() (mergeable []housekeeping.PRWithChecks, blocked []string) {
	for _, e := range t.markedEntries() {
		if reason, ok := housekeeping.MergeBlocker(e); !ok {
			blocked = append(blocked, fmt.Sprintf("%s#%d: %s", e.Info.Repo, e.Info.Number, reason))
			continue
		}
		mergeable = append(mergeable, e)
	}
	housekeeping.SortPRsByDependency(t.deps.Cfg, mergeable)
	return mergeable, blocked
}

func (t *prsTab) bulkMergeConfirmLines(entries []housekeeping.PRWithChecks, blocked []string) []string {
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

func (t *prsTab) executeBulkMergeCmd(entries []housekeeping.PRWithChecks) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	org := t.deps.Cfg.Org
	return func() tea.Msg {
		var merged []housekeeping.PRWithChecks
		var notes []string
		failed := 0
		for _, e := range entries {
			sha, err := mergeSinglePR(ctx, eng, send, e)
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
		return bulkMergeDoneMsg{merged: merged, failed: failed, note: note}
	}
}

func mergeSinglePR(ctx context.Context, eng *housekeeping.Engine, send func(tea.Msg), e housekeeping.PRWithChecks) (string, error) {
	label := fmt.Sprintf("merge %s#%d", e.Info.Repo, e.Info.Number)
	if send != nil {
		send(logActionMsg{label: label})
	}
	sha, err := eng.GitHub().MergePR(ctx, e.Info, ghserv.MergeOptions{SHA: e.Info.HeadSHA})
	if err != nil {
		if send != nil {
			send(logActionMsg{label: label, done: true, note: err.Error()})
		}
		return "", err
	}
	if send != nil {
		send(logActionMsg{label: label, done: true, ok: true})
	}
	eng.CleanupMergedBranch(ctx, e.Info, func(format string, args ...any) {
		if send != nil {
			send(logInfoMsg(fmt.Sprintf(format, args...)))
		}
	})
	return sha, nil
}

func (t *prsTab) restartTargets() []housekeeping.PRWithChecks {
	if marked := t.markedEntries(); len(marked) > 0 {
		return marked
	}
	if e, ok := t.selected(); ok {
		return []housekeeping.PRWithChecks{e}
	}
	return nil
}

func (t *prsTab) requestRestart() tea.Cmd {
	if t.busy != "" {
		return setStatusCmd("already "+t.busy, true)
	}
	entries := t.restartTargets()
	if len(entries) == 0 {
		return nil
	}
	org := t.deps.Cfg.Org
	prItems := make([]string, 0, len(entries))
	for _, e := range entries {
		prItems = append(prItems, fmt.Sprintf("%s/%s#%d — %s", org, e.Info.Repo, e.Info.Number, e.Info.Title))
	}
	lines := bulletLines(
		fmt.Sprintf("Restart failed pipelines of %d PR%s?", len(entries), plural(len(entries))),
		prItems, 10)

	t.busy = "restarting"
	return requestConfirmCmd(confirmRequest{
		Title:        lines[0],
		Body:         strings.Join(lines[1:], "\n"),
		ConfirmLabel: "Rerun",
		Destructive:  false,
		OnConfirm:    t.executeRestartCmd(entries),
		OnCancel:     func() tea.Msg { return prsActionCancelledMsg{} },
	})
}

func (t *prsTab) executeRestartCmd(entries []housekeeping.PRWithChecks) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	return func() tea.Msg {
		var notes []string
		restarted, failed, idle := 0, 0, 0
		for _, e := range entries {
			r, f, wasIdle, prNotes := restartPRFailedRuns(ctx, eng, send, e)
			restarted += r
			failed += f
			if wasIdle {
				idle++
			}
			notes = append(notes, prNotes...)
		}
		return restartDoneMsg{restarted: restarted, failed: failed, note: formatRestartSummary(restarted, failed, idle, notes)}
	}
}

func restartPRFailedRuns(ctx context.Context, eng *housekeeping.Engine, send func(tea.Msg), e housekeeping.PRWithChecks) (restarted, failed int, idle bool, notes []string) {
	label := fmt.Sprintf("restart %s#%d", e.Info.Repo, e.Info.Number)
	if send != nil {
		send(logActionMsg{label: label})
	}
	runs, err := eng.GitHub().WorkflowRunsFor(ctx, e.Info.Repo, e.Info.HeadSHA)
	if err != nil {
		if send != nil {
			send(logActionMsg{label: label, done: true, note: err.Error()})
		}
		return 0, 1, false, []string{fmt.Sprintf("%s#%d: %v", e.Info.Repo, e.Info.Number, err)}
	}
	for _, run := range runs {
		if !run.Failed() {
			continue
		}
		if err := eng.GitHub().RerunFailedJobs(ctx, e.Info.Repo, run.ID); err != nil {
			failed++
			notes = append(notes, fmt.Sprintf("%s#%d %s: %v", e.Info.Repo, e.Info.Number, run.Name, err))
			continue
		}
		restarted++
	}
	idle = restarted == 0 && failed == 0
	logRestartAction(send, label, restarted, failed)
	return restarted, failed, idle, notes
}

func logRestartAction(send func(tea.Msg), label string, restarted, failed int) {
	if send == nil {
		return
	}
	switch {
	case restarted == 0 && failed == 0:
		send(logActionMsg{label: label, done: true, ok: true, note: "no failures"})
	case failed > 0:
		send(logActionMsg{label: label, done: true, note: "partly failed"})
	default:
		send(logActionMsg{label: label, done: true, ok: true, note: fmt.Sprintf("%d run%s", restarted, plural(restarted))})
	}
}

func formatRestartSummary(restarted, failed, idle int, notes []string) string {
	note := fmt.Sprintf("restarted %d failed pipeline%s", restarted, plural(restarted))
	if idle > 0 {
		note += fmt.Sprintf(", %d PR%s without failures", idle, plural(idle))
	}
	if failed > 0 {
		return fmt.Sprintf("%s, %d failed: %s", note, failed, strings.Join(notes, "; "))
	}
	if restarted > 0 && len(notes) > 0 {
		return note + ": " + strings.Join(notes, ", ")
	}
	return note
}

type prDisplayRow struct {
	text     string
	entryIdx int // -1 for headers and detail lines
	isCursor bool
}

func (t *prsTab) buildDisplayLines(width int) ([]prDisplayRow, int) {
	return t.renderDisplayLines(NewTheme(true), width)
}

func (t *prsTab) renderDisplayLines(th Theme, width int) ([]prDisplayRow, int) {
	visible := t.filteredEntries()
	repoW, titleW, checksW := prsColumns(max(40, width))

	groupCount := map[string]int{}
	for _, e := range visible {
		groupCount[e.Info.BaseRef]++
	}

	var rows []prDisplayRow
	cursorLine := 0
	lastBase := "\x00"
	for i, e := range visible {
		if e.Info.BaseRef != lastBase {
			lastBase = e.Info.BaseRef
			rows = t.appendPRGroupHeader(rows, th, e.Info.BaseRef, groupCount[e.Info.BaseRef], visible, width)
		}
		isSelected := i == t.cursor
		if isSelected {
			cursorLine = len(rows)
		}
		expanded := t.expanded[entryKey(e.Info.Repo, e.Info.Number)]
		marked := t.marked[entryKey(e.Info.Repo, e.Info.Number)]
		rows = append(rows, renderPRRow(th, e, i, isSelected, expanded, marked, repoW, titleW, checksW, width))
		if expanded {
			rows = t.appendPRExpandedLines(rows, th, e, width)
		}
	}
	return rows, cursorLine
}

func (t *prsTab) appendPRGroupHeader(rows []prDisplayRow, th Theme, baseRef string, count int, visible []housekeeping.PRWithChecks, width int) []prDisplayRow {
	if len(rows) > 0 {
		rows = append(rows, prDisplayRow{text: "", entryIdx: -1})
	}
	label := fmt.Sprintf(" %s · %d PR%s", strings.ToUpper(baseRef), count, plural(count))
	if tag := t.groupOrderTag(baseRef, visible); tag != "" {
		label += " · " + tag
	}
	return append(rows, prDisplayRow{text: th.GroupHeader.Render(clampLine(label, width)), entryIdx: -1})
}

func (t *prsTab) groupOrderTag(baseRef string, visible []housekeeping.PRWithChecks) string {
	if len(housekeeping.FeatureBehindForBranch(t.deps.Cfg, baseRef, t.wf.Features)) > 0 {
		return "⚠ behind main (F: Features)"
	}
	hasGoMeta, hasServiceGo := false, false
	for _, e := range visible {
		if e.Info.BaseRef != baseRef {
			continue
		}
		kind := housekeeping.PRPinKind(e.Info.HeadRef, e.Info.Title)
		if e.Info.Repo == t.deps.Cfg.GoRepo && kind == housekeeping.PinMeta {
			hasGoMeta = true
		}
		if housekeeping.RepoTier(t.deps.Cfg, e.Info.Repo) == 2 && (kind == housekeeping.PinGo || kind == housekeeping.PinGoMeta) {
			hasServiceGo = true
		}
	}
	if hasGoMeta && hasServiceGo {
		return fmt.Sprintf("merge %s meta first", t.deps.Cfg.GoRepo)
	}
	return ""
}

func renderPRRow(th Theme, e housekeeping.PRWithChecks, idx int, isSelected, expanded, marked bool, repoW, titleW, checksW, width int) prDisplayRow {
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
	line := " " + row(
		marker+flag,
		cell(e.Info.Repo, repoW),
		cell(fmt.Sprintf("#%d", e.Info.Number), 6),
		cell(e.Info.Title, titleW),
		clampLine(checksLabel(th, e.Checks), checksW),
	)
	if isSelected {
		line = th.ActiveRow.Render(padRight(line, width))
	} else {
		line = clampLine(line, width)
	}
	return prDisplayRow{text: line, entryIdx: idx, isCursor: isSelected}
}

func (t *prsTab) appendPRExpandedLines(rows []prDisplayRow, th Theme, e housekeeping.PRWithChecks, width int) []prDisplayRow {
	for _, dl := range prDetailLines(th, e, width) {
		rows = append(rows, prDisplayRow{text: dl, entryIdx: -1})
	}
	for _, w := range housekeeping.PRMergeOrderWarnings(t.deps.Cfg, []housekeeping.PRWithChecks{e}, t.entries, t.wf.Features) {
		rows = append(rows, prDisplayRow{text: clampLine("        "+th.Warn.Render("⚠ Order: "+w), width), entryIdx: -1})
	}
	for _, cl := range checkDetailLines(th, e.Checks, width) {
		rows = append(rows, prDisplayRow{text: cl, entryIdx: -1})
	}
	return rows
}

func (t *prsTab) findCursorLine(rows []prDisplayRow) int {
	for i, r := range rows {
		if r.isCursor {
			return i
		}
	}
	return 0
}

func (t *prsTab) View(th Theme, width, height int) string {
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
		body := emptyState(th, width, max(1, height-len(top)), th.Dim.Render("∅"), "No PRs match the current filter", "press f to change status filter or esc to clear search")
		return fitLines(strings.Join(top, "\n")+"\n"+body, height)
	}

	out := make([]string, 0, len(top)+1)
	out = append(out, top...)
	out = append(out, clampLine(prsTableHeader(th, width), width))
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

func (t *prsTab) emptyPlaceholder(th Theme, width, height int) (string, bool) {
	switch {
	case t.loading && len(t.entries) == 0:
		return paddedMessage(th, width, height, "loading update PRs…"), true
	case t.err != "" && len(t.entries) == 0:
		return emptyState(th, width, height, th.Err.Render("✗"), "Failed to load PRs: "+t.err, "press r to retry"), true
	case len(t.entries) == 0:
		return emptyState(th, width, height, th.OK.Render("✓"), "No open update PRs", "everything is merged and clean"), true
	default:
		return "", false
	}
}

func prsTableHeader(th Theme, width int) string {
	repoW, titleW, checksW := prsColumns(max(40, width))
	return " " + row(
		th.HeaderCell.Render(cell("", 4)),
		th.HeaderCell.Render(cell("REPO", repoW)),
		th.HeaderCell.Render(cell("#", 6)),
		th.HeaderCell.Render(cell("TITLE", titleW)),
		th.HeaderCell.Render(cell("CHECKS", checksW)),
	)
}

func (t *prsTab) renderSummaryStrip(th Theme, width int) string {
	ready, running, failed := 0, 0, 0
	for _, e := range t.entries {
		if _, ok := housekeeping.MergeBlocker(e); ok {
			ready++
		} else if e.Checks != nil && e.Checks.State == ghserv.CheckFailure {
			failed++
		} else if e.Checks != nil && e.Checks.State == ghserv.CheckPending {
			running++
		}
	}
	left := " " + th.Summary.Render(fmt.Sprintf("%d open", len(t.entries))) +
		th.Dim.Render(" · ") + th.OK.Render(fmt.Sprintf("%d ready", ready)) +
		th.Dim.Render(" · ") + th.Warn.Render(fmt.Sprintf("%d running", running)) +
		th.Dim.Render(" · ") + th.Err.Render(fmt.Sprintf("%d failed", failed))
	right := th.Dim.Render("Filter: ") + th.Accent.Render(t.statusFlt.String()) + th.Dim.Render(" (f) ")

	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if lw+2+rw <= width {
		return clampLine(left+strings.Repeat(" ", width-lw-rw)+right, width)
	}
	return clampLine(left, width)
}

const prsMinTitle = 10

func prsColumns(width int) (repo, title, checks int) {
	repo, checks = 26, 18
	// Leading space (1) + marker/flag (4) + # (6) + 4 separators (4) + trailing pad (1) = 16.
	avail := width - 16
	if short := repo + checks + prsMinTitle - avail; short > 0 {
		if d := min(short, checks-8); d > 0 {
			checks -= d
			short -= d
		}
		repo -= min(short, repo-12)
	}
	title = avail - repo - checks
	return repo, max(title, prsMinTitle), checks
}

func prDetailLines(th Theme, e housekeeping.PRWithChecks, width int) []string {
	var meta []string
	if e.Info.Author != "" {
		who := e.Info.Author
		if e.Info.AuthorIsBot {
			who += " [bot]"
		}
		meta = append(meta, "by "+who)
	}
	if e.Info.HeadRef != "" {
		head := e.Info.HeadRef
		if e.Info.HeadOwner != "" {
			head = e.Info.HeadOwner + ":" + head
		}
		meta = append(meta, head)
	}
	if e.Info.Draft {
		meta = append(meta, "DRAFT")
	}

	var shaRange string
	if e.Info.BaseSHA != "" {
		shaRange = housekeeping.ShortSHA(e.Info.BaseSHA) + " → " + housekeeping.ShortSHA(e.Info.HeadSHA)
	} else {
		shaRange = "to " + housekeeping.ShortSHA(e.Info.HeadSHA)
	}
	if !e.HeadAt.IsZero() {
		shaRange += " · " + e.HeadAt.Format("2006-01-02")
	}
	meta = append(meta, shaRange)

	out := []string{
		clampLine("        "+th.Dim.Render(strings.Join(meta, " · ")), width),
	}
	if e.Info.URL != "" {
		out = append(out, clampLine("        "+th.Dim.Render("↳ "+e.Info.URL), width))
	}
	return out
}
