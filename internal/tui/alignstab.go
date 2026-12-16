package tui

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type pinsStatusFilter int

const (
	pinsFilterAll pinsStatusFilter = iota
	pinsFilterIssues
	pinsFilterActive
)

func (f pinsStatusFilter) String() string {
	switch f {
	case pinsFilterIssues:
		return "Issues"
	case pinsFilterActive:
		return "Active"
	default:
		return "All"
	}
}

const pinsSplitBreakpoint = 84

type alignTab struct {
	deps       Deps
	wf         workflowSnapshot
	branches   []string
	reports    map[string]*housekeeping.BranchReport
	checking   map[string]bool
	lastCommit map[string]time.Time
	prs        map[string][]housekeeping.OpenUpdatePR

	cursor    string
	detail    bool
	pinCursor int
	detailVP  viewport.Model

	filter    filterBar
	statusFlt pinsStatusFilter
	showStale bool

	updated  time.Time
	loading  bool
	planning bool
	syncing  bool
	err      string

	marked     map[string]bool
	refreshGen int
	lastWidth  int
	lastViewH  int
}

func newAlignTab(deps Deps) *alignTab {
	vp := viewport.New()
	vp.MouseWheelEnabled = true
	return &alignTab{
		deps:       deps,
		reports:    map[string]*housekeeping.BranchReport{},
		checking:   map[string]bool{},
		lastCommit: map[string]time.Time{},
		prs:        map[string][]housekeeping.OpenUpdatePR{},
		marked:     map[string]bool{},
		filter:     newFilterBar("filter branches"),
		showStale:  true,
		detailVP:   vp,
		lastWidth:  100,
		lastViewH:  20,
	}
}

func pinMarkKey(branch, service string, kind housekeeping.PinKind) string {
	return branch + "|" + service + "|" + string(kind)
}

type (
	alignBranchesMsg struct {
		branches []string
		err      error
	}

	alignReportMsg struct {
		branch string
		report *housekeeping.BranchReport
		err    error
	}

	alignLastCommitMsg struct {
		branch string
		at     time.Time
		err    error
	}

	alignPRsMsg struct {
		index map[string][]housekeeping.OpenUpdatePR
		err   error
	}

	alignStreamMsg struct {
		ch    <-chan tea.Msg
		inner tea.Msg
	}

	syncItemMsg struct {
		branch string
		repo   string
		kind   housekeeping.PinKind
		items  []housekeeping.SyncItem
		report *housekeeping.BranchReport
		marked int
		err    error
	}

	syncRunDoneMsg struct {
		branch  string
		label   string
		marked  int
		results []housekeeping.SyncResult
		err     error
	}

	alignActionCancelledMsg struct{}
	alignRefreshMsg         struct{ gen int }
)

const reportRefreshEvery = 5 * time.Minute

func alignRefreshTick(gen int) tea.Cmd {
	return tea.Tick(reportRefreshEvery, func(time.Time) tea.Msg {
		return alignRefreshMsg{gen: gen}
	})
}

func (t *alignTab) Name() string { return "Pins" }

func (t *alignTab) InterceptsKeys() bool { return t.filter.Active() }

func (t *alignTab) ConsumesEsc() bool {
	return t.filter.Active() || t.filter.HasQuery() || t.detail
}

func (t *alignTab) SpinnerActive() bool {
	if t.loading || t.planning || t.syncing {
		return true
	}
	for _, c := range t.checking {
		if c {
			return true
		}
	}
	return false
}

func (t *alignTab) FooterBindings() []key.Binding {
	if t.filter.Active() {
		return []key.Binding{
			key.NewBinding(key.WithHelp("enter", "lock filter")),
			key.NewBinding(key.WithHelp("esc", "clear filter")),
		}
	}
	if t.detail {
		n := t.markedForBranch(t.SelectedBranch())
		branchPRDesc := "branch PRs"
		if n > 0 {
			branchPRDesc = fmt.Sprintf("PRs (%d)", n)
		}
		out := []key.Binding{
			pinsKeys.FocusList,
			navKeys.Down,
			navKeys.Mark,
			pinsKeys.PlanPin,
			key.NewBinding(key.WithHelp("P", branchPRDesc)),
			navKeys.OpenBrowser,
			pinsKeys.OpenSync,
			jumpKeys.Features,
			pinsKeys.CheckBranch,
		}
		if len(t.marked) > 0 {
			out = append(out, navKeys.ClearMarks)
		}
		return out
	}
	return []key.Binding{
		navKeys.Down,
		pinsKeys.FocusDetail,
		pinsKeys.PlanBranch,
		pinsKeys.OpenSync,
		jumpKeys.Features,
		pinsKeys.CheckBranch,
		pinsKeys.CheckAll,
		navKeys.Filter,
		navKeys.CycleFilter,
		pinsKeys.ToggleStale,
		navKeys.Refresh,
	}
}

func (t *alignTab) HelpSections() []helpSection {
	return []helpSection{
		{
			Title: "Pins Navigation & Filtering",
			Bindings: []key.Binding{
				navKeys.Down,
				navKeys.Top,
				navKeys.PageDown,
				pinsKeys.FocusDetail,
				pinsKeys.FocusList,
				navKeys.Filter,
				navKeys.CycleFilter,
				pinsKeys.ToggleStale,
			},
		},
		{
			Title: "Pin Actions",
			Bindings: []key.Binding{
				navKeys.Mark,
				navKeys.ClearMarks,
				pinsKeys.PlanPin,
				pinsKeys.PlanBranch,
				navKeys.OpenBrowser,
				pinsKeys.OpenSync,
				jumpKeys.Features,
				pinsKeys.CheckBranch,
				pinsKeys.CheckAll,
				navKeys.Refresh,
			},
		},
	}
}

func (t *alignTab) Init() tea.Cmd {
	t.loading = true
	return tea.Batch(t.loadBranchesCmd(), alignRefreshTick(t.refreshGen))
}

func (t *alignTab) OnEnter() tea.Cmd {
	t.refreshGen++
	tick := alignRefreshTick(t.refreshGen)
	if len(t.branches) == 0 && !t.loading {
		t.loading = true
		return tea.Batch(t.loadBranchesCmd(), tick)
	}
	return tick
}

func (t *alignTab) refreshAfterMutation() (*alignTab, tea.Cmd) {
	if len(t.branches) == 0 {
		return t, nil
	}
	return t, tea.Batch(t.checkAllCmd(true), t.fetchOpenPRsCmd())
}

func (t *alignTab) InfoLabel() string {
	switch {
	case t.planning:
		return "planning PRs…"
	case t.syncing:
		return "syncing…"
	}
	if pending := t.pendingChecksCount(); pending > 0 {
		return fmt.Sprintf("checking %d branch%s…", pending, plural(pending))
	}
	var parts []string
	if pos := t.branchPositionLabel(); pos != "" {
		parts = append(parts, pos)
	}
	if n := t.markedForBranch(t.SelectedBranch()); n > 0 {
		parts = append(parts, fmt.Sprintf("%d marked", n))
	}
	if !t.updated.IsZero() {
		parts = append(parts, "updated "+t.updated.Format("15:04:05"))
	}
	return strings.Join(parts, " · ")
}

func (t *alignTab) pendingChecksCount() int {
	pending := 0
	for _, c := range t.checking {
		if c {
			pending++
		}
	}
	return pending
}

func (t *alignTab) branchPositionLabel() string {
	rows := t.buildRows()
	if len(rows) == 0 {
		return ""
	}
	bCount, bPos := 0, 0
	sel := t.SelectedBranch()
	for _, r := range rows {
		if r.header {
			continue
		}
		bCount++
		if r.branch == sel {
			bPos = bCount
		}
	}
	if bPos == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", bPos, bCount)
}

func (t *alignTab) SelectedBranch() string {
	rows := t.buildRows()
	if t.cursor != "" {
		for _, r := range rows {
			if !r.header && r.branch == t.cursor {
				return t.cursor
			}
		}
	}
	for _, r := range rows {
		if !r.header {
			return r.branch
		}
	}
	return ""
}

// SelectBranch selects branch in Pins (revealing stale if needed) and
// triggers a check when no report has been loaded yet.
func (t *alignTab) SelectBranch(branch string) tea.Cmd {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil
	}
	t.cursor = branch
	if t.isStale(branch) {
		t.showStale = true
	}
	t.detail = true
	t.pinCursor = 0
	if len(t.branches) > 0 {
		t.ensureValidCursor()
	}
	if t.cursor == branch && t.reports[branch] == nil && !t.checking[branch] {
		return t.checkBranchCmd(branch)
	}
	return nil
}

func (t *alignTab) loadBranchesCmd() tea.Cmd {
	if t.deps.Eng == nil {
		return nil
	}
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	return func() tea.Msg {
		branches, err := eng.Branches(ctx)
		return alignBranchesMsg{branches: branches, err: err}
	}
}

func (t *alignTab) checkAllCmd(fresh bool) tea.Cmd {
	if len(t.branches) == 0 || t.deps.Eng == nil {
		return nil
	}
	for _, b := range t.branches {
		t.checking[b] = true
	}
	return t.runChecksCmd(append([]string(nil), t.branches...), fresh)
}

func (t *alignTab) checkBranchCmd(branch string) tea.Cmd {
	if branch == "" || t.deps.Eng == nil {
		return nil
	}
	t.checking[branch] = true
	return t.runChecksCmd([]string{branch}, true)
}

func runBoundedStrings(items []string, limit int, fn func(string)) {
	sem := make(chan struct{}, max(1, limit))
	var wg sync.WaitGroup
	for _, item := range items {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			fn(item)
		})
	}
	wg.Wait()
}

func (t *alignTab) runChecksCmd(branches []string, fresh bool) tea.Cmd {
	eng := t.deps.Eng
	baseCtx := t.deps.ctx()
	send := t.deps.Send
	return func() tea.Msg {
		ch := make(chan tea.Msg, max(8, len(branches)))
		go func() {
			defer close(ch)
			ctx := baseCtx
			if fresh {
				ctx = ghserv.FreshCtx(ctx)
			}
			runBoundedStrings(branches, 6, func(branch string) {
				label := "check " + branch
				if send != nil {
					send(logActionMsg{label: label})
				}
				report, err := eng.Report(ctx, branch)
				note := ""
				if err != nil {
					note = err.Error()
				}
				if send != nil {
					send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
				}
				ch <- alignReportMsg{branch: branch, report: report, err: err}
			})
		}()
		first, ok := <-ch
		if !ok {
			return nil
		}
		return alignStreamMsg{ch: ch, inner: first}
	}
}

func (t *alignTab) fetchLastCommitsCmd() tea.Cmd {
	if len(t.branches) == 0 || t.deps.Eng == nil {
		return nil
	}
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	branches := append([]string(nil), t.branches...)
	return func() tea.Msg {
		ch := make(chan tea.Msg, max(8, len(branches)))
		go func() {
			defer close(ch)
			runBoundedStrings(branches, 3, func(b string) {
				at, _, err := eng.BranchLastCommit(ctx, b)
				ch <- alignLastCommitMsg{branch: b, at: at, err: err}
			})
		}()
		first, ok := <-ch
		if !ok {
			return nil
		}
		return alignStreamMsg{ch: ch, inner: first}
	}
}

func (t *alignTab) fetchOpenPRsCmd() tea.Cmd {
	if t.deps.Eng == nil {
		return nil
	}
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	return func() tea.Msg {
		index, err := housekeeping.OpenUpdatePRsByBranch(ctx, eng, nil)
		return alignPRsMsg{index: index, err: err}
	}
}

func (t *alignTab) Update(msg tea.Msg, verbose bool) (Tab, tea.Cmd) {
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

func (t *alignTab) handleAsyncMsg(msg tea.Msg, verbose bool) (tea.Cmd, bool) {
	if cmd, handled := t.handleStreamOrDataMsg(msg, verbose); handled {
		return cmd, true
	}
	switch msg := msg.(type) {
	case alignRefreshMsg:
		return t.handleRefreshMsg(msg), true
	case syncItemMsg:
		return t.handleSyncItemMsg(msg, verbose), true
	case syncRunDoneMsg:
		return t.handleSyncRunDoneMsg(msg), true
	case alignActionCancelledMsg:
		t.syncing = false
		return nil, true
	default:
		return nil, false
	}
}

func (t *alignTab) handleStreamOrDataMsg(msg tea.Msg, verbose bool) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case alignStreamMsg:
		nextCmd := streamChanCmd(msg.ch, func(m tea.Msg) tea.Msg {
			return alignStreamMsg{ch: msg.ch, inner: m}
		}, nil)
		_, innerCmd := t.Update(msg.inner, verbose)
		return tea.Batch(innerCmd, nextCmd), true
	case alignBranchesMsg:
		return t.handleBranchesMsg(msg), true
	case alignReportMsg:
		return t.handleReportMsg(msg), true
	case alignLastCommitMsg:
		if msg.err == nil {
			t.lastCommit[msg.branch] = msg.at
		}
		return nil, true
	case alignPRsMsg:
		if msg.err == nil && msg.index != nil {
			t.prs = msg.index
		}
		return nil, true
	default:
		return nil, false
	}
}

func (t *alignTab) handleBranchesMsg(msg alignBranchesMsg) tea.Cmd {
	t.loading = false
	if msg.err != nil {
		t.err = msg.err.Error()
		return setStatusCmd("branch load failed: "+msg.err.Error(), true)
	}
	t.err = ""
	t.branches = msg.branches
	if t.cursor == "" && len(t.branches) > 0 {
		t.cursor = t.branches[0]
	} else {
		t.ensureValidCursor()
	}
	return tea.Batch(t.checkAllCmd(true), t.fetchLastCommitsCmd(), t.fetchOpenPRsCmd())
}

func (t *alignTab) handleReportMsg(msg alignReportMsg) tea.Cmd {
	t.checking[msg.branch] = false
	if msg.err != nil {
		return setStatusCmd(fmt.Sprintf("check of %s failed: %v", msg.branch, msg.err), true)
	}
	t.reports[msg.branch] = msg.report
	t.updated = time.Now()
	t.clampPinCursor()
	return nil
}

func (t *alignTab) handleRefreshMsg(msg alignRefreshMsg) tea.Cmd {
	if msg.gen != t.refreshGen {
		return nil
	}
	var cmds []tea.Cmd
	if len(t.branches) > 0 && !t.SpinnerActive() {
		cmds = append(cmds, t.checkAllCmd(false), t.fetchLastCommitsCmd(), t.fetchOpenPRsCmd())
	}
	cmds = append(cmds, alignRefreshTick(msg.gen))
	return tea.Batch(cmds...)
}

func (t *alignTab) handleSyncItemMsg(msg syncItemMsg, verbose bool) tea.Cmd {
	t.planning = false
	if msg.err != nil {
		return setStatusCmd(fmt.Sprintf("plan for %s failed: %v", msg.repo, msg.err), true)
	}
	items := msg.items
	if len(items) == 0 {
		return t.emptySyncPlanStatus(msg)
	}
	if len(items) == 1 && items[0].Action == housekeeping.ActionSkip {
		return setStatusCmd(fmt.Sprintf("%s: %s", items[0].Repo, items[0].SkipReason), true)
	}
	var names []string
	for _, item := range items {
		if item.Action != housekeeping.ActionSkip {
			names = append(names, fmt.Sprintf("%s (%s)", item.Repo, item.Kind))
		}
	}
	if len(names) == 0 {
		return setStatusCmd(msg.branch+": every repo is already up to date", false)
	}
	report := msg.report
	if report != nil {
		t.reports[msg.branch] = report
	} else {
		report = t.reports[msg.branch]
	}
	warnings := housekeeping.PinOrderWarnings(t.deps.Cfg, msg.branch, items, report, t.prs[msg.branch], t.wf.Features)
	return t.runPlan(msg.branch, names, msg.marked, &housekeeping.SyncPlan{Branch: msg.branch, Items: items}, warnings, verbose)
}

func (t *alignTab) emptySyncPlanStatus(msg syncItemMsg) tea.Cmd {
	if msg.marked <= 0 {
		return setStatusCmd(fmt.Sprintf("%s: nothing to update on %s", msg.repo, msg.branch), false)
	}
	verb := "need"
	if msg.marked == 1 {
		verb = "needs"
	}
	return setStatusCmd(fmt.Sprintf("none of the %d marked pin%s %s an update on %s",
		msg.marked, plural(msg.marked), verb, msg.branch), false)
}

func (t *alignTab) handleSyncRunDoneMsg(msg syncRunDoneMsg) tea.Cmd {
	t.syncing = false
	if msg.err != nil {
		return setStatusCmd(fmt.Sprintf("sync of %s failed: %v", msg.label, msg.err), true)
	}
	ok, note := 0, ""
	for _, r := range msg.results {
		if !r.OK {
			note = r.Message
			continue
		}
		ok++
		if r.PRURL != "" {
			note = r.PRURL
		}
	}
	if msg.marked > 0 && ok > 0 {
		t.clearMarksForBranch(msg.branch)
	}
	cmds := []tea.Cmd{setStatusCmd(fmt.Sprintf("%s: %s", msg.label, note), ok == 0)}
	if ok > 0 {
		cmds = append(cmds, dataMutatedCmd(true, false, false))
	}
	cmds = append(cmds, t.checkBranchCmd(msg.branch), t.fetchOpenPRsCmd())
	return tea.Batch(cmds...)
}

func (t *alignTab) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if !t.filter.Active() {
		return nil
	}
	var cmd tea.Cmd
	t.filter, cmd = t.filter.Update(msg)
	t.ensureValidCursor()
	return cmd
}

func (t *alignTab) handleWheel(msg tea.MouseWheelMsg) {
	delta := 1
	if msg.Mouse().Button == tea.MouseWheelUp {
		delta = -1
	}
	t.stepActiveSelection(delta)
}

func (t *alignTab) stepActiveSelection(delta int) {
	if t.detail {
		t.movePin(delta)
		return
	}
	t.moveCursor(delta)
}

func (t *alignTab) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if t.filter.Active() {
		var cmd tea.Cmd
		t.filter, cmd = t.filter.Update(msg)
		t.ensureValidCursor()
		return cmd
	}
	if cmd, handled := t.handleNavKey(msg); handled {
		return cmd
	}
	return t.handleActionKey(msg)
}

func (t *alignTab) handleNavKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	return dispatchKey(msg, []keyAction{
		{navKeys.Back, func() tea.Cmd { t.handleBackKey(); return nil }},
		{navKeys.Filter, t.filter.Start},
		{navKeys.CycleFilter, func() tea.Cmd {
			t.statusFlt = (t.statusFlt + 1) % 3
			t.ensureValidCursor()
			return setStatusCmd("branch filter: "+t.statusFlt.String(), false)
		}},
		{pinsKeys.ToggleStale, t.toggleStale},
		{navKeys.Down, func() tea.Cmd { t.stepActiveSelection(1); return nil }},
		{navKeys.Up, func() tea.Cmd { t.stepActiveSelection(-1); return nil }},
		{navKeys.Top, func() tea.Cmd { t.jumpActiveToEdge(true); return nil }},
		{navKeys.Bottom, func() tea.Cmd { t.jumpActiveToEdge(false); return nil }},
		{navKeys.PageDown, func() tea.Cmd { t.pageActiveSelection(1); return nil }},
		{navKeys.PageUp, func() tea.Cmd { t.pageActiveSelection(-1); return nil }},
		{pinsKeys.FocusDetail, func() tea.Cmd {
			if !t.detail && t.SelectedBranch() != "" {
				t.detail = true
			}
			return nil
		}},
		{pinsKeys.FocusList, func() tea.Cmd { t.detail = false; return nil }},
	})
}

func (t *alignTab) handleBackKey() {
	if t.detail {
		t.detail = false
		return
	}
	if t.filter.HasQuery() {
		t.filter.Clear()
		t.ensureValidCursor()
	}
}

func (t *alignTab) toggleStale() tea.Cmd {
	t.showStale = !t.showStale
	t.ensureValidCursor()
	if t.showStale {
		return setStatusCmd("showing stale branches", false)
	}
	return setStatusCmd("stale branches hidden", false)
}

func (t *alignTab) jumpActiveToEdge(top bool) {
	if !t.detail {
		t.jumpCursor(top)
		return
	}
	if top {
		t.pinCursor = 0
	} else if n := len(t.selectedPins()); n > 0 {
		t.pinCursor = n - 1
	}
}

func (t *alignTab) pageActiveSelection(dir int) {
	if t.detail {
		t.movePin(dir * 5)
		return
	}
	t.moveCursor(dir * max(1, t.lastViewH/2))
}

func (t *alignTab) handleActionKey(msg tea.KeyPressMsg) tea.Cmd {
	cmd, _ := dispatchKey(msg, []keyAction{
		{navKeys.Mark, func() tea.Cmd {
			if pin, ok := t.selectedPin(); ok && t.detail {
				t.togglePinMarked(pin)
			}
			return nil
		}},
		{navKeys.ClearMarks, t.clearMarksCmd},
		{navKeys.OpenBrowser, t.openSelectedPinPR},
		{pinsKeys.OpenSync, func() tea.Cmd {
			if b := t.SelectedBranch(); b != "" {
				return openInSyncCmd(b)
			}
			return nil
		}},
		{jumpKeys.Features, func() tea.Cmd {
			return openInFeaturesCmd(t.featureJumpTarget())
		}},
		{pinsKeys.PlanPin, t.triggerPlanPin},
		{pinsKeys.PlanBranch, t.triggerPlanBranch},
		{pinsKeys.CheckBranch, t.checkSelectedBranchCmd},
		{pinsKeys.CheckAll, t.checkAllBranchesCmd},
		{navKeys.Refresh, t.reloadBranchesCmd},
	})
	return cmd
}

func (t *alignTab) featureJumpTarget() string {
	b := t.SelectedBranch()
	if b != "" && strings.HasPrefix(b, t.deps.Cfg.FeaturePrefix) {
		return b
	}
	return ""
}

func (t *alignTab) clearMarksCmd() tea.Cmd {
	if n := len(t.marked); n > 0 {
		t.marked = map[string]bool{}
		return setStatusCmd(fmt.Sprintf("cleared %d mark%s", n, plural(n)), false)
	}
	return nil
}

func (t *alignTab) checkSelectedBranchCmd() tea.Cmd {
	b := t.SelectedBranch()
	if b == "" || t.checking[b] || t.planning || t.syncing {
		return nil
	}
	return tea.Batch(setStatusCmd("checking "+b+"…", false), t.checkBranchCmd(b))
}

func (t *alignTab) checkAllBranchesCmd() tea.Cmd {
	if t.SpinnerActive() {
		return nil
	}
	return tea.Batch(
		setStatusCmd("checking all branches…", false),
		t.checkAllCmd(true),
		t.fetchLastCommitsCmd(),
		t.fetchOpenPRsCmd(),
	)
}

func (t *alignTab) reloadBranchesCmd() tea.Cmd {
	if t.loading || t.SpinnerActive() {
		return nil
	}
	t.loading = true
	return tea.Batch(setStatusCmd("reloading branches…", false), t.loadBranchesCmd())
}

func (t *alignTab) triggerPlanPin() tea.Cmd {
	if t.planning || t.syncing {
		return nil
	}
	if t.detail {
		pin, ok := t.selectedPin()
		if !ok {
			return setStatusCmd("no pins to update on "+t.SelectedBranch(), true)
		}
		t.planning = true
		return tea.Batch(setStatusCmd("planning PR for "+pin.Service+"…", false), t.requestSinglePR(pin))
	}
	return t.triggerPlanBranch()
}

func (t *alignTab) triggerPlanBranch() tea.Cmd {
	if t.planning || t.syncing {
		return nil
	}
	b := t.SelectedBranch()
	if b == "" {
		return nil
	}
	t.planning = true
	return tea.Batch(setStatusCmd("planning PRs for "+b+"…", false), t.requestBranchPlan(b))
}

func (t *alignTab) handleMouseClick(mouse tea.Mouse) {
	if mouse.Button != tea.MouseLeft || t.lastWidth < pinsSplitBreakpoint {
		return
	}
	listW := clampInt(t.lastWidth/3, 28, 36)
	if mouse.X < listW {
		t.detail = false
	} else if mouse.X > listW+1 {
		t.detail = true
	}
}

func (t *alignTab) openSelectedPinPR() tea.Cmd {
	b := t.SelectedBranch()
	if b == "" {
		return nil
	}
	if pin, ok := t.selectedPin(); ok {
		if pr := t.openPRFor(b, pin.Service, pin.Kind); pr != nil && pr.URL != "" {
			return openURLCmd(pr.URL)
		}
	}
	for _, pr := range t.prs[b] {
		if pr.URL != "" {
			return openURLCmd(pr.URL)
		}
	}
	return setStatusCmd("no open update PR for this pin", false)
}

type alignRow struct {
	branch string
	header bool
	label  string
}

func (t *alignTab) buildRows() []alignRow {
	var active, stale []string
	for _, b := range t.branches {
		if !t.matchesRowFilter(b) {
			continue
		}
		if t.isStale(b) {
			stale = append(stale, b)
		} else {
			active = append(active, b)
		}
	}
	var rows []alignRow
	for _, b := range active {
		rows = append(rows, alignRow{branch: b})
	}
	if t.showStale && len(stale) > 0 {
		rows = append(rows, alignRow{
			header: true,
			label:  "STALE · " + strings.ToUpper(staleAgeLabel(t.deps.Cfg.StaleAfter)),
		})
		for _, b := range stale {
			rows = append(rows, alignRow{branch: b})
		}
	}
	return rows
}

func (t *alignTab) matchesRowFilter(b string) bool {
	if !t.filter.Matches(b) {
		return false
	}
	switch t.statusFlt {
	case pinsFilterIssues:
		r, ok := t.reports[b]
		return ok && !r.OK()
	case pinsFilterActive:
		return !t.isStale(b)
	default:
		return true
	}
}

func (t *alignTab) isStale(branch string) bool {
	ts, ok := t.lastCommit[branch]
	return ok && time.Since(ts) > t.deps.Cfg.StaleAfter
}

func (t *alignTab) cursorRow(rows []alignRow) int {
	for i, r := range rows {
		if !r.header && r.branch == t.cursor {
			return i
		}
	}
	return -1
}

func (t *alignTab) ensureValidCursor() {
	rows := t.buildRows()
	if t.cursorRow(rows) >= 0 {
		return
	}
	for _, r := range rows {
		if !r.header {
			t.cursor = r.branch
			t.pinCursor = 0
			return
		}
	}
	t.cursor = ""
	t.pinCursor = 0
}

func (t *alignTab) jumpCursor(top bool) {
	rows := t.buildRows()
	if top {
		for _, r := range rows {
			if !r.header {
				t.cursor = r.branch
				t.pinCursor = 0
				return
			}
		}
		return
	}
	for _, r := range slices.Backward(rows) {
		if !r.header {
			t.cursor = r.branch
			t.pinCursor = 0
			return
		}
	}
}

func (t *alignTab) moveCursor(delta int) {
	rows := t.buildRows()
	if len(rows) == 0 {
		return
	}
	i := t.cursorRow(rows)
	if i < 0 {
		t.ensureValidCursor()
		return
	}
	step := 1
	if delta < 0 {
		step = -1
		delta = -delta
	}
	lastValid := i
	for moved := 0; moved < delta; {
		i += step
		if i < 0 || i >= len(rows) {
			break
		}
		if !rows[i].header {
			lastValid = i
			moved++
		}
	}
	if rows[lastValid].branch != t.cursor {
		t.cursor = rows[lastValid].branch
		t.pinCursor = 0
	}
}

func (t *alignTab) orderedMetaPins(report *housekeeping.BranchReport) []housekeeping.Pin {
	return housekeeping.SortPinsForDetail(t.deps.Cfg, report.MetaPins)
}

func (t *alignTab) selectedPins() []housekeeping.Pin {
	report, ok := t.reports[t.SelectedBranch()]
	if !ok {
		return nil
	}
	metaPins := t.orderedMetaPins(report)
	return append(metaPins, report.GoPins...)
}

func (t *alignTab) selectedPin() (housekeeping.Pin, bool) {
	pins := t.selectedPins()
	if t.pinCursor < 0 || t.pinCursor >= len(pins) {
		return housekeeping.Pin{}, false
	}
	return pins[t.pinCursor], true
}

func (t *alignTab) clampPinCursor() {
	if n := len(t.selectedPins()); t.pinCursor >= n {
		t.pinCursor = n - 1
	}
	if t.pinCursor < 0 {
		t.pinCursor = 0
	}
}

func (t *alignTab) movePin(delta int) {
	pins := t.selectedPins()
	if len(pins) == 0 {
		return
	}
	n := len(pins)
	t.pinCursor = ((t.pinCursor+delta)%n + n) % n
}

func (t *alignTab) markedForBranch(branch string) int {
	n := 0
	for k := range t.marked {
		if strings.HasPrefix(k, branch+"|") {
			n++
		}
	}
	return n
}

func (t *alignTab) clearMarksForBranch(branch string) {
	for k := range t.marked {
		if strings.HasPrefix(k, branch+"|") {
			delete(t.marked, k)
		}
	}
}

func (t *alignTab) togglePinMarked(pin housekeeping.Pin) {
	k := pinMarkKey(t.SelectedBranch(), pin.Service, pin.Kind)
	if t.marked[k] {
		delete(t.marked, k)
	} else {
		t.marked[k] = true
	}
}

func (t *alignTab) requestSinglePR(pin housekeeping.Pin) tea.Cmd {
	branch := t.SelectedBranch()
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	label := "plan PR for " + pin.Service
	return func() tea.Msg {
		if send != nil {
			send(logActionMsg{label: label})
		}
		fresh := ghserv.FreshCtx(ctx)
		report, err := eng.Report(fresh, branch)
		if err == nil {
			var plan *housekeeping.SyncPlan
			plan, err = eng.PlanSync(fresh, housekeeping.SyncRequest{Branch: branch}, report)
			if err == nil {
				if send != nil {
					send(logActionMsg{label: label, done: true, ok: true})
				}
				for _, item := range plan.Items {
					if item.Repo == pin.Service && item.Kind == pin.Kind {
						return syncItemMsg{branch: branch, repo: pin.Service, kind: pin.Kind,
							items: []housekeeping.SyncItem{item}, report: report}
					}
				}
				return syncItemMsg{branch: branch, repo: pin.Service, kind: pin.Kind, report: report}
			}
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, note: err.Error()})
		}
		return syncItemMsg{branch: branch, repo: pin.Service, err: err}
	}
}

func (t *alignTab) requestBranchPlan(branch string) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	var marks map[string]bool
	if n := t.markedForBranch(branch); n > 0 {
		marks = map[string]bool{}
		for k := range t.marked {
			if strings.HasPrefix(k, branch+"|") {
				marks[k] = true
			}
		}
	}
	markedCount := len(marks)
	label := "plan " + branch
	return func() tea.Msg {
		if send != nil {
			send(logActionMsg{label: label})
		}
		fresh := ghserv.FreshCtx(ctx)
		report, err := eng.Report(fresh, branch)
		if err == nil {
			var plan *housekeeping.SyncPlan
			plan, err = eng.PlanSync(fresh, housekeeping.SyncRequest{Branch: branch}, report)
			if err == nil {
				if send != nil {
					send(logActionMsg{label: label, done: true, ok: true})
				}
				return syncItemMsg{
					branch: branch,
					repo:   branch,
					items:  filterPlanItems(plan.Actionable(), branch, marks),
					report: report,
					marked: markedCount,
				}
			}
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, note: err.Error()})
		}
		return syncItemMsg{branch: branch, err: err}
	}
}

func filterPlanItems(items []housekeeping.SyncItem, branch string, marks map[string]bool) []housekeeping.SyncItem {
	if marks == nil {
		return items
	}
	filtered := items[:0:0]
	for _, item := range items {
		if marks[pinMarkKey(branch, item.Repo, item.Kind)] {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func (t *alignTab) runPlan(branch string, names []string, marked int, plan *housekeeping.SyncPlan, warnings []string, verbose bool) tea.Cmd {
	title, body := planConfirmCopy(branch, names, plan.Items)
	body = appendOrderWarnings(body, warnings)
	label := strings.Join(names, ", ")
	t.syncing = true
	return requestConfirmCmd(confirmRequest{
		Title:        title,
		Body:         body,
		ConfirmLabel: "Create PRs",
		Destructive:  len(warnings) > 0,
		OnConfirm:    t.executeAlignPlanCmd(branch, label, marked, plan, verbose),
		OnCancel:     func() tea.Msg { return alignActionCancelledMsg{} },
	})
}

func planConfirmCopy(branch string, names []string, items []housekeeping.SyncItem) (title, body string) {
	verb := "create update PRs"
	if !slices.ContainsFunc(items, func(it housekeeping.SyncItem) bool { return it.Action != housekeeping.ActionUpdatePR }) {
		verb = "update existing PR branches"
	}
	if len(names) == 1 {
		return fmt.Sprintf("%s on %s — %s?", verb, branch, names[0]), ""
	}
	lines := bulletLines(fmt.Sprintf("%s on %s?", verb, branch), names, 10)
	return lines[0], strings.Join(lines[1:], "\n")
}

func (t *alignTab) executeAlignPlanCmd(branch, label string, marked int, plan *housekeeping.SyncPlan, verbose bool) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	logLabel := "sync " + branch
	return func() tea.Msg {
		if send != nil {
			send(logActionMsg{label: logLabel})
		}
		results, err := eng.ExecuteSync(ctx, plan, housekeeping.SyncOptions{
			Verbose: verbose,
			Progress: func(format string, args ...any) {
				if send != nil {
					send(logInfoMsg(fmt.Sprintf(format, args...)))
				}
			},
		})
		if send != nil {
			send(logActionMsg{label: logLabel, done: true, ok: err == nil, note: alignSyncOutcomeNote(results, err)})
		}
		return syncRunDoneMsg{branch: branch, label: label, marked: marked, results: results, err: err}
	}
}

func alignSyncOutcomeNote(results []housekeeping.SyncResult, err error) string {
	if err != nil {
		return err.Error()
	}
	done := 0
	for _, r := range results {
		if r.OK {
			done++
		}
	}
	return fmt.Sprintf("%d/%d ok", done, len(results))
}

func (t *alignTab) openPRFor(branch, service string, kind housekeeping.PinKind) *housekeeping.OpenUpdatePR {
	for _, pr := range t.prs[branch] {
		if pr.Repo == service && pr.Kind == kind {
			found := pr
			return &found
		}
	}
	return nil
}

func (t *alignTab) View(th Theme, width, height int) string {
	t.lastWidth = width
	t.lastViewH = height

	if t.loading && len(t.branches) == 0 {
		return paddedMessage(th, width, height, "loading branches…")
	}
	if t.err != "" && len(t.branches) == 0 {
		return emptyState(th, width, height, th.Err.Render("✗"), "Failed to load branches: "+t.err, "press r to retry")
	}
	if len(t.branches) == 0 {
		return emptyState(th, width, height, th.Dim.Render("∅"), "No branches matched the configured patterns", "check BranchPatterns in config")
	}

	var top []string
	top = append(top, t.renderSummaryStrip(th, width))
	if flt := t.filter.View(th, width); flt != "" {
		top = append(top, flt)
	}
	bodyH := max(1, height-len(top))

	var body string
	switch {
	case width >= pinsSplitBreakpoint:
		listW := clampInt(width/3, 28, 36)
		detailW := max(24, width-listW-2)
		left := t.renderBranchList(th, listW, bodyH)
		right := t.renderDetail(th, t.SelectedBranch(), detailW, bodyH, false)
		sep := t.renderPaneDivider(th, bodyH)
		body = lipgloss.JoinHorizontal(lipgloss.Top, left, sep, right)
	case t.detail:
		body = t.renderDetail(th, t.SelectedBranch(), width, bodyH, true)
	default:
		body = t.renderBranchList(th, width, bodyH)
	}

	return fitLines(strings.Join(top, "\n")+"\n"+body, height)
}

func (t *alignTab) renderPaneDivider(th Theme, height int) string {
	ch := "│ "
	style := th.Hairline
	if t.detail {
		ch = "┃ "
		style = th.Accent
	}
	line := style.Render(ch)
	lines := make([]string, height)
	for i := range lines {
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

func (t *alignTab) renderSummaryStrip(th Theme, width int) string {
	aligned, issues, stale := 0, 0, 0
	for _, b := range t.branches {
		if t.isStale(b) {
			stale++
		}
		if r, ok := t.reports[b]; ok {
			if r.OK() {
				aligned++
			} else {
				issues++
			}
		}
	}
	left := " " + th.Summary.Render(fmt.Sprintf("%d branches", len(t.branches))) +
		th.Dim.Render(" · ") + th.OK.Render(fmt.Sprintf("%d aligned", aligned)) +
		th.Dim.Render(" · ") + th.Err.Render(fmt.Sprintf("%d issues", issues)) +
		th.Dim.Render(fmt.Sprintf(" · %d stale", stale))
	right := th.Dim.Render("Filter: ") + th.Accent.Render(t.statusFlt.String()) + th.Dim.Render(" (f) ")

	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if lw+2+rw <= width {
		return clampLine(left+strings.Repeat(" ", width-lw-rw)+right, width)
	}
	return clampLine(left, width)
}

func (t *alignTab) renderBranchList(th Theme, width, height int) string {
	header := th.HeaderCell.Render(cell(" BRANCHES", width))
	rows := t.buildRows()
	if len(rows) == 0 {
		return fitLines(header+"\n"+emptyState(th, width, max(1, height-1), th.Dim.Render("∅"), "No matching branches", "press f or esc to clear filter"), height)
	}

	budget := max(1, height-1)
	cursor := max(0, t.cursorRow(rows))
	start, end, above, below := scrollWindow(len(rows), cursor, budget)

	var out []string
	out = append(out, header)
	if above > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▴ %d more above", above)))
	}
	for i := start; i < end; i++ {
		out = append(out, t.renderBranchListRow(th, rows[i], i == cursor, width))
	}
	if below > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▾ %d more below", below)))
	}
	return fitLines(strings.Join(out, "\n"), height)
}

func (t *alignTab) renderBranchListRow(th Theme, r alignRow, isCursor bool, width int) string {
	if r.header {
		return th.GroupHeader.Render(clampLine(" "+r.label, width))
	}
	glyph := t.branchGlyph(th, r.branch)
	marker := "  "
	if isCursor {
		marker = th.Cursor.Render("▸ ")
	}
	behindTag := ""
	nameBudget := max(6, width-6)
	if len(housekeeping.FeatureBehindForBranch(t.deps.Cfg, r.branch, t.wf.Features)) > 0 {
		behindTag = " " + th.Warn.Render("↓")
		nameBudget = max(6, width-8)
	}
	line := " " + marker + glyph + " " + cell(r.branch, nameBudget) + behindTag
	if isCursor && !t.detail {
		return th.ActiveRow.Render(padRight(line, width))
	}
	return clampLine(line, width)
}

func (t *alignTab) branchGlyph(th Theme, branch string) string {
	if t.checking[branch] {
		return th.Warn.Render("◌")
	}
	report, ok := t.reports[branch]
	if !ok {
		return th.Dim.Render("·")
	}
	if report.OK() {
		return th.OK.Render("✓")
	}
	return th.Err.Render("✗")
}

func (t *alignTab) renderDetail(th Theme, branch string, width, height int, singlePane bool) string {
	if branch == "" {
		return paddedMessage(th, width, height, "no branch selected")
	}
	report, checked := t.reports[branch]
	if !checked {
		if t.checking[branch] {
			return paddedMessage(th, width, height, "checking "+branch+"…")
		}
		return paddedMessage(th, width, height, branch+": not checked yet (press c)")
	}

	var headerLines []string
	title := th.Brand.Render(" " + branch)
	if singlePane {
		title = th.Dim.Render(" ← ") + th.Brand.Render(branch) + th.Dim.Render(" (esc)")
	}
	if report.MainSHA != "" {
		headInfo := th.Dim.Render("head " + housekeeping.ShortSHA(report.MainSHA))
		if w := width - lipgloss.Width(title) - lipgloss.Width(headInfo) - 1; w >= 2 {
			title = title + strings.Repeat(" ", w) + headInfo
		}
	}
	headerLines = append(headerLines, clampLine(title, width))

	lines, selStart, selEnd := t.buildDetailLines(th, branch, report, width)

	vpH := max(1, height-len(headerLines))
	t.detailVP.SetWidth(width)
	t.detailVP.SetHeight(vpH)
	t.detailVP.SetContentLines(lines)
	t.ensurePinVisible(selStart, selEnd, vpH)

	var vpLines []string
	for ln := range strings.SplitSeq(t.detailVP.View(), "\n") {
		vpLines = append(vpLines, clampLine(ln, width))
	}
	return fitLines(strings.Join(append(headerLines, vpLines...), "\n"), height)
}

func (t *alignTab) ensurePinVisible(selStart, selEnd, vpH int) {
	if selStart < 0 || vpH <= 0 {
		return
	}
	y := t.detailVP.YOffset()
	if selStart < y {
		t.detailVP.SetYOffset(selStart)
	} else if selEnd >= y+vpH {
		t.detailVP.SetYOffset(selEnd - vpH + 1)
	}
}

func (t *alignTab) buildDetailLines(th Theme, branch string, report *housekeeping.BranchReport, width int) (lines []string, selStart, selEnd int) {
	selStart, selEnd = -1, -1
	sel := -1
	if pins := t.selectedPins(); t.pinCursor >= 0 && t.pinCursor < len(pins) {
		sel = t.pinCursor
	}

	if hint := housekeeping.BranchWorkflowHint(t.deps.Cfg, branch, report, t.prs[branch], t.wf.Features); hint.Text != "" {
		if line := renderGuidanceLine(th, hint.Kind, hint.Text, width); line != "" {
			lines = append(lines, "", line)
		}
	}

	metaPins := t.orderedMetaPins(report)
	lines, selStart, selEnd = t.appendPinSection(lines, th, branch, "openslides-meta", "", "", report.TargetMeta, metaPins, report.MetaAligned, 0, sel, width, selStart, selEnd)

	goRef, goRefLabel := report.GoBranchHead, "head"
	if goRef == "" {
		goRef, goRefLabel = report.GoGitlink, "gitlink"
	}
	lines, selStart, selEnd = t.appendPinSection(lines, th, branch, "openslides-go", goRef, goRefLabel, report.TargetGo, report.GoPins, report.GoAligned, len(metaPins), sel, width, selStart, selEnd)

	if len(report.Issues) > 0 {
		lines = appendWrappedSection(lines, th.Err.Bold(true).Render(" Issues:"), th.Err, report.Issues, width)
	} else {
		lines = append(lines, "", th.OK.Render(" ✓ all pins aligned"))
	}
	if len(report.Warnings) > 0 {
		lines = appendWrappedSection(lines, th.Warn.Bold(true).Render(" ⚠ Warnings:"), th.Warn, report.Warnings, width)
	}
	return lines, selStart, selEnd
}

func (t *alignTab) appendPinSection(lines []string, th Theme, branch, title, reference, referenceLabel, target string, pins []housekeeping.Pin, aligned bool, offset, sel, width, selStart, selEnd int) ([]string, int, int) {
	header := formatPinSectionHeader(th, title, reference, referenceLabel, target, len(pins), aligned)
	lines = append(lines, "", clampLine(header, width))
	nameWidth := clampInt(width-46, 16, 30)
	for i, pin := range pins {
		isSelected := t.detail && offset+i == sel
		if isSelected {
			selStart = len(lines)
		}
		lines = t.appendPinLine(lines, th, branch, pin, target, isSelected, nameWidth, width)
		if isSelected {
			selEnd = len(lines) - 1
		}
	}
	return lines, selStart, selEnd
}

func formatPinSectionHeader(th Theme, title, reference, referenceLabel, target string, count int, aligned bool) string {
	headerText := fmt.Sprintf("%s (%d pins)", title, count)
	var header string
	switch {
	case aligned && count > 0:
		header = th.OK.Bold(true).Render(" ✓ " + headerText)
	case count > 0:
		header = th.Err.Bold(true).Render(" ✗ " + headerText)
	default:
		header = th.Dim.Render(" – " + headerText)
	}
	if reference != "" {
		header += th.Dim.Render(" · " + referenceLabel + " " + housekeeping.ShortSHA(reference))
	}
	if target != "" && target != reference {
		header += th.Dim.Render(" · target " + housekeeping.ShortSHA(target))
	}
	return header
}

func (t *alignTab) appendPinLine(lines []string, th Theme, branch string, pin housekeeping.Pin, target string, isSelected bool, nameWidth, width int) []string {
	mark, suffix, pr := t.pinStatusMark(th, branch, pin, target)
	if !pin.Date.IsZero() {
		suffix = " " + th.Dim.Render(pin.Date.Format("2006-01-02")) + suffix
	}
	prefix := "   "
	if isSelected {
		prefix = th.Cursor.Render(" ▸ ")
	}
	flag := "  "
	if t.marked[pinMarkKey(branch, pin.Service, pin.Kind)] {
		flag = th.Accent.Render("● ")
	}
	line := prefix + flag + mark + " " + cell(pin.Service, nameWidth) + " " + housekeeping.ShortSHA(pin.SHA) + suffix
	if isSelected {
		line = th.ActiveRow.Render(padRight(line, width))
	} else {
		line = clampLine(line, width)
	}
	lines = append(lines, line)
	if pr != nil && pr.URL != "" {
		lines = append(lines, clampLine("       "+th.Dim.Render("↳ "+pr.URL), width))
	}
	return lines
}

func (t *alignTab) pinStatusMark(th Theme, branch string, pin housekeeping.Pin, target string) (string, string, *housekeeping.OpenUpdatePR) {
	if target == "" || housekeeping.SHAEquals(pin.SHA, target) {
		return th.OK.Render("✓"), "", nil
	}
	pr := t.openPRFor(branch, pin.Service, pin.Kind)
	if pr == nil {
		return th.Err.Render("✗"), "", nil
	}
	suffix := " " + th.Dim.Render(fmt.Sprintf("PR #%d", pr.Number))
	if pr.Checks != nil {
		suffix += " " + pipelineLabel(th, pr.Checks)
	}
	return th.Warn.Render("◷"), suffix, pr
}

func appendWrappedSection(lines []string, header string, style lipgloss.Style, items []string, width int) []string {
	lines = append(lines, "", header)
	wrapW := max(16, width-2)
	for _, item := range items {
		for wl := range strings.SplitSeq(wrapText("  • "+item, wrapW), "\n") {
			lines = append(lines, style.Render(wl))
		}
	}
	return lines
}
