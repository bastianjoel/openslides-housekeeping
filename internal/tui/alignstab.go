package tui

import (
	"fmt"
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
	pending := 0
	for _, c := range t.checking {
		if c {
			pending++
		}
	}
	if pending > 0 {
		return fmt.Sprintf("checking %d branch%s…", pending, plural(pending))
	}
	var parts []string
	if rows := t.buildRows(); len(rows) > 0 {
		bCount := 0
		bPos := 0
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
		if bPos > 0 {
			parts = append(parts, fmt.Sprintf("%d/%d", bPos, bCount))
		}
	}
	if n := t.markedForBranch(t.SelectedBranch()); n > 0 {
		parts = append(parts, fmt.Sprintf("%d marked", n))
	}
	if !t.updated.IsZero() {
		parts = append(parts, "updated "+t.updated.Format("15:04:05"))
	}
	return strings.Join(parts, " · ")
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
			sem := make(chan struct{}, 6)
			var wg sync.WaitGroup
			for _, branch := range branches {
				wg.Add(1)
				go func(branch string) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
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
				}(branch)
			}
			wg.Wait()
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
			sem := make(chan struct{}, 3)
			var wg sync.WaitGroup
			for _, b := range branches {
				wg.Add(1)
				go func(b string) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					at, _, err := eng.BranchLastCommit(ctx, b)
					ch <- alignLastCommitMsg{branch: b, at: at, err: err}
				}(b)
			}
			wg.Wait()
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
	switch msg := msg.(type) {
	case alignStreamMsg:
		nextCmd := streamChanCmd(msg.ch, func(m tea.Msg) tea.Msg {
			return alignStreamMsg{ch: msg.ch, inner: m}
		}, nil)
		_, innerCmd := t.Update(msg.inner, verbose)
		return t, tea.Batch(innerCmd, nextCmd)

	case alignBranchesMsg:
		t.loading = false
		if msg.err != nil {
			t.err = msg.err.Error()
			return t, setStatusCmd("branch load failed: "+msg.err.Error(), true)
		}
		t.err = ""
		t.branches = msg.branches
		if t.cursor == "" && len(t.branches) > 0 {
			t.cursor = t.branches[0]
		}
		return t, tea.Batch(
			t.checkAllCmd(true),
			t.fetchLastCommitsCmd(),
			t.fetchOpenPRsCmd(),
		)

	case alignReportMsg:
		t.checking[msg.branch] = false
		if msg.err != nil {
			return t, setStatusCmd(fmt.Sprintf("check of %s failed: %v", msg.branch, msg.err), true)
		}
		t.reports[msg.branch] = msg.report
		t.updated = time.Now()
		t.clampPinCursor()
		return t, nil

	case alignLastCommitMsg:
		if msg.err == nil {
			t.lastCommit[msg.branch] = msg.at
		}
		return t, nil

	case alignPRsMsg:
		if msg.err == nil && msg.index != nil {
			t.prs = msg.index
		}
		return t, nil

	case alignRefreshMsg:
		if msg.gen != t.refreshGen {
			return t, nil
		}
		var cmds []tea.Cmd
		if len(t.branches) > 0 && !t.SpinnerActive() {
			cmds = append(cmds, t.checkAllCmd(false), t.fetchLastCommitsCmd(), t.fetchOpenPRsCmd())
		}
		cmds = append(cmds, alignRefreshTick(msg.gen))
		return t, tea.Batch(cmds...)

	case syncItemMsg:
		t.planning = false
		if msg.err != nil {
			return t, setStatusCmd(fmt.Sprintf("plan for %s failed: %v", msg.repo, msg.err), true)
		}
		items := msg.items
		if len(items) == 0 {
			if msg.marked > 0 {
				verb := "need"
				if msg.marked == 1 {
					verb = "needs"
				}
				return t, setStatusCmd(fmt.Sprintf("none of the %d marked pin%s %s an update on %s",
					msg.marked, plural(msg.marked), verb, msg.branch), false)
			}
			return t, setStatusCmd(fmt.Sprintf("%s: nothing to update on %s", msg.repo, msg.branch), false)
		}
		if len(items) == 1 {
			item := items[0]
			if item.Action == housekeeping.ActionSkip {
				return t, setStatusCmd(fmt.Sprintf("%s: %s", item.Repo, item.SkipReason), true)
			}
			return t, t.runPlan(item.Branch, []string{fmt.Sprintf("%s (%s)", item.Repo, item.Kind)}, msg.marked,
				&housekeeping.SyncPlan{Branch: item.Branch, Items: []housekeeping.SyncItem{item}}, verbose)
		}
		var names []string
		for _, item := range items {
			if item.Action == housekeeping.ActionSkip {
				continue
			}
			names = append(names, fmt.Sprintf("%s (%s)", item.Repo, item.Kind))
		}
		if len(names) == 0 {
			return t, setStatusCmd(msg.branch+": every repo is already up to date", false)
		}
		plan := &housekeeping.SyncPlan{Branch: msg.branch, Items: items}
		return t, t.runPlan(msg.branch, names, msg.marked, plan, verbose)

	case syncRunDoneMsg:
		t.syncing = false
		if msg.err != nil {
			return t, setStatusCmd(fmt.Sprintf("sync of %s failed: %v", msg.label, msg.err), true)
		}
		ok, note := 0, ""
		for _, r := range msg.results {
			if r.OK {
				ok++
				if r.PRURL != "" {
					note = r.PRURL
				}
			} else {
				note = r.Message
			}
		}
		if msg.marked > 0 && ok > 0 {
			t.clearMarksForBranch(msg.branch)
		}
		var cmds []tea.Cmd
		cmds = append(cmds, setStatusCmd(fmt.Sprintf("%s: %s", msg.label, note), ok == 0))
		if ok > 0 {
			cmds = append(cmds, dataMutatedCmd(true, false))
		}
		cmds = append(cmds, t.checkBranchCmd(msg.branch), t.fetchOpenPRsCmd())
		return t, tea.Batch(cmds...)

	case alignActionCancelledMsg:
		t.syncing = false
		return t, nil

	case tea.PasteMsg:
		if t.filter.Active() {
			var cmd tea.Cmd
			t.filter, cmd = t.filter.Update(msg)
			t.ensureValidCursor()
			return t, cmd
		}
		return t, nil

	case tea.MouseWheelMsg:
		delta := 1
		if msg.Mouse().Button == tea.MouseWheelUp {
			delta = -1
		}
		if t.detail {
			t.movePin(delta)
		} else {
			t.moveCursor(delta)
		}
		return t, nil

	case tea.MouseClickMsg:
		return t, t.handleMouseClick(msg.Mouse())

	case tea.KeyPressMsg:
		if t.filter.Active() {
			var cmd tea.Cmd
			t.filter, cmd = t.filter.Update(msg)
			t.ensureValidCursor()
			return t, cmd
		}
		switch {
		case key.Matches(msg, navKeys.Back):
			if t.detail {
				t.detail = false
				return t, nil
			}
			if t.filter.HasQuery() {
				t.filter.Clear()
				t.ensureValidCursor()
			}
			return t, nil
		case key.Matches(msg, navKeys.Filter):
			return t, t.filter.Start()
		case key.Matches(msg, navKeys.CycleFilter):
			t.statusFlt = (t.statusFlt + 1) % 3
			t.ensureValidCursor()
			return t, setStatusCmd("branch filter: "+t.statusFlt.String(), false)
		case key.Matches(msg, pinsKeys.ToggleStale):
			t.showStale = !t.showStale
			t.ensureValidCursor()
			if t.showStale {
				return t, setStatusCmd("showing stale branches", false)
			}
			return t, setStatusCmd("stale branches hidden", false)
		case key.Matches(msg, navKeys.Down):
			if t.detail {
				t.movePin(1)
			} else {
				t.moveCursor(1)
			}
			return t, nil
		case key.Matches(msg, navKeys.Up):
			if t.detail {
				t.movePin(-1)
			} else {
				t.moveCursor(-1)
			}
			return t, nil
		case key.Matches(msg, navKeys.Top):
			if t.detail {
				t.pinCursor = 0
			} else {
				t.jumpCursor(true)
			}
			return t, nil
		case key.Matches(msg, navKeys.Bottom):
			if t.detail {
				if n := len(t.selectedPins()); n > 0 {
					t.pinCursor = n - 1
				}
			} else {
				t.jumpCursor(false)
			}
			return t, nil
		case key.Matches(msg, navKeys.PageDown):
			if t.detail {
				t.movePin(5)
			} else {
				t.moveCursor(max(1, t.lastViewH/2))
			}
			return t, nil
		case key.Matches(msg, navKeys.PageUp):
			if t.detail {
				t.movePin(-5)
			} else {
				t.moveCursor(-max(1, t.lastViewH/2))
			}
			return t, nil
		case key.Matches(msg, pinsKeys.FocusDetail):
			if !t.detail && t.SelectedBranch() != "" {
				t.detail = true
			}
			return t, nil
		case key.Matches(msg, pinsKeys.FocusList):
			if t.detail {
				t.detail = false
			}
			return t, nil
		case key.Matches(msg, navKeys.Mark):
			if t.detail {
				if pin, ok := t.selectedPin(); ok {
					t.togglePinMarked(pin)
				}
			}
			return t, nil
		case key.Matches(msg, navKeys.ClearMarks):
			if n := len(t.marked); n > 0 {
				t.marked = map[string]bool{}
				return t, setStatusCmd(fmt.Sprintf("cleared %d mark%s", n, plural(n)), false)
			}
			return t, nil
		case key.Matches(msg, navKeys.OpenBrowser):
			return t, t.openSelectedPinPR()
		case key.Matches(msg, pinsKeys.OpenSync):
			if b := t.SelectedBranch(); b != "" {
				return t, openInSyncCmd(b)
			}
			return t, nil
		case key.Matches(msg, pinsKeys.PlanPin):
			if t.planning || t.syncing {
				return t, nil
			}
			if t.detail {
				pin, ok := t.selectedPin()
				if !ok {
					return t, setStatusCmd("no pins to update on "+t.SelectedBranch(), true)
				}
				t.planning = true
				return t, tea.Batch(setStatusCmd("planning PR for "+pin.Service+"…", false), t.requestSinglePR(pin))
			}
			if b := t.SelectedBranch(); b != "" {
				t.planning = true
				return t, tea.Batch(setStatusCmd("planning PRs for "+b+"…", false), t.requestBranchPlan(b))
			}
			return t, nil
		case key.Matches(msg, pinsKeys.PlanBranch):
			if t.planning || t.syncing {
				return t, nil
			}
			if b := t.SelectedBranch(); b != "" {
				t.planning = true
				return t, tea.Batch(setStatusCmd("planning PRs for "+b+"…", false), t.requestBranchPlan(b))
			}
			return t, nil
		case key.Matches(msg, pinsKeys.CheckBranch):
			b := t.SelectedBranch()
			if b == "" || t.checking[b] || t.planning || t.syncing {
				return t, nil
			}
			return t, tea.Batch(setStatusCmd("checking "+b+"…", false), t.checkBranchCmd(b))
		case key.Matches(msg, pinsKeys.CheckAll):
			if t.SpinnerActive() {
				return t, nil
			}
			return t, tea.Batch(
				setStatusCmd("checking all branches…", false),
				t.checkAllCmd(true),
				t.fetchLastCommitsCmd(),
				t.fetchOpenPRsCmd(),
			)
		case key.Matches(msg, navKeys.Refresh):
			if t.loading || t.SpinnerActive() {
				return t, nil
			}
			t.loading = true
			return t, tea.Batch(setStatusCmd("reloading branches…", false), t.loadBranchesCmd())
		}
	}
	return t, nil
}

func (t *alignTab) handleMouseClick(mouse tea.Mouse) tea.Cmd {
	if mouse.Button != tea.MouseLeft {
		return nil
	}
	if t.lastWidth >= pinsSplitBreakpoint {
		listW := clampInt(t.lastWidth/3, 28, 36)
		if mouse.X < listW {
			t.detail = false
		} else if mouse.X > listW+1 {
			t.detail = true
		}
	}
	return nil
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
		if !t.filter.Matches(b) {
			continue
		}
		if t.statusFlt == pinsFilterIssues {
			r, ok := t.reports[b]
			if !ok || r.OK() {
				continue
			}
		} else if t.statusFlt == pinsFilterActive && t.isStale(b) {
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
	for i := len(rows) - 1; i >= 0; i-- {
		if !rows[i].header {
			t.cursor = rows[i].branch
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

func (t *alignTab) selectedPins() []housekeeping.Pin {
	report, ok := t.reports[t.SelectedBranch()]
	if !ok {
		return nil
	}
	return append(append([]housekeeping.Pin{}, report.GoPins...), report.MetaPins...)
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
		plan, err := eng.PlanSync(ghserv.FreshCtx(ctx), housekeeping.SyncRequest{Branch: branch}, nil)
		if err != nil {
			if send != nil {
				send(logActionMsg{label: label, done: true, note: err.Error()})
			}
			return syncItemMsg{branch: branch, repo: pin.Service, err: err}
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, ok: true})
		}
		for _, item := range plan.Items {
			if item.Repo == pin.Service && item.Kind == pin.Kind {
				return syncItemMsg{branch: branch, repo: pin.Service, kind: pin.Kind,
					items: []housekeeping.SyncItem{item}}
			}
		}
		return syncItemMsg{branch: branch, repo: pin.Service, kind: pin.Kind}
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
		plan, err := eng.PlanSync(ghserv.FreshCtx(ctx), housekeeping.SyncRequest{Branch: branch}, nil)
		if err != nil {
			if send != nil {
				send(logActionMsg{label: label, done: true, note: err.Error()})
			}
			return syncItemMsg{branch: branch, err: err}
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, ok: true})
		}
		return syncItemMsg{
			branch: branch,
			repo:   branch,
			items:  filterPlanItems(plan.Actionable(), branch, marks),
			marked: markedCount,
		}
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

func (t *alignTab) runPlan(branch string, names []string, marked int, plan *housekeeping.SyncPlan, verbose bool) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	verb := "create update PRs"
	allUpdate := true
	for _, item := range plan.Items {
		if item.Action != housekeeping.ActionUpdatePR {
			allUpdate = false
			break
		}
	}
	if allUpdate {
		verb = "update existing PR branches"
	}
	label := strings.Join(names, ", ")
	title := fmt.Sprintf("%s on %s?", verb, branch)
	body := ""
	if len(names) == 1 {
		title = fmt.Sprintf("%s on %s — %s?", verb, branch, label)
	} else {
		lines := bulletLines(title, names, 10)
		title = lines[0]
		body = strings.Join(lines[1:], "\n")
	}
	logLabel := "sync " + branch
	run := func() tea.Msg {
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
		note := ""
		ok := err == nil
		if err != nil {
			note = err.Error()
		} else {
			done := 0
			for _, r := range results {
				if r.OK {
					done++
				}
			}
			note = fmt.Sprintf("%d/%d ok", done, len(results))
		}
		if send != nil {
			send(logActionMsg{label: logLabel, done: true, ok: ok, note: note})
		}
		return syncRunDoneMsg{branch: branch, label: label, marked: marked, results: results, err: err}
	}
	t.syncing = true
	return requestConfirmCmd(confirmRequest{
		Title:        title,
		Body:         body,
		ConfirmLabel: "Create PRs",
		Destructive:  false,
		OnConfirm:    run,
		OnCancel:     func() tea.Msg { return alignActionCancelledMsg{} },
	})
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
	if width >= pinsSplitBreakpoint {
		listW := clampInt(width/3, 28, 36)
		detailW := max(24, width-listW-2)
		left := t.renderBranchList(th, listW, bodyH)
		right := t.renderDetail(th, t.SelectedBranch(), detailW, bodyH, false)
		sep := t.renderPaneDivider(th, bodyH)
		body = lipgloss.JoinHorizontal(lipgloss.Top, left, sep, right)
	} else if t.detail {
		body = t.renderDetail(th, t.SelectedBranch(), width, bodyH, true)
	} else {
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
	cursor := t.cursorRow(rows)
	if cursor < 0 {
		cursor = 0
	}
	start, end, above, below := scrollWindow(len(rows), cursor, budget)

	var out []string
	out = append(out, header)
	if above > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▴ %d more above", above)))
	}
	for i := start; i < end; i++ {
		r := rows[i]
		if r.header {
			out = append(out, th.GroupHeader.Render(clampLine(" "+r.label, width)))
			continue
		}
		branch := r.branch
		glyph := th.Dim.Render("·")
		switch {
		case t.checking[branch]:
			glyph = th.Warn.Render("◌")
		default:
			if report, ok := t.reports[branch]; ok {
				if report.OK() {
					glyph = th.OK.Render("✓")
				} else {
					glyph = th.Err.Render("✗")
				}
			}
		}
		isCursor := i == cursor
		marker := "  "
		if isCursor {
			marker = th.Cursor.Render("▸ ")
		}
		line := " " + marker + glyph + " " + cell(branch, max(6, width-6))
		if isCursor && !t.detail {
			line = th.ActiveRow.Render(padRight(line, width))
		} else {
			line = clampLine(line, width)
		}
		out = append(out, line)
	}
	if below > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▾ %d more below", below)))
	}
	return fitLines(strings.Join(out, "\n"), height)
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
	for _, ln := range strings.Split(t.detailVP.View(), "\n") {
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

	appendSection := func(title, reference, referenceLabel, target string, pins []housekeeping.Pin, aligned bool, offset int) {
		headerText := fmt.Sprintf("%s (%d pins)", title, len(pins))
		var header string
		switch {
		case aligned && len(pins) > 0:
			header = th.OK.Bold(true).Render(" ✓ " + headerText)
		case len(pins) > 0:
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
		lines = append(lines, "", clampLine(header, width))

		nameWidth := clampInt(width-46, 16, 30)
		for i, pin := range pins {
			matches := true
			if target != "" {
				matches = housekeeping.SHAEquals(pin.SHA, target)
			}
			mark := th.OK.Render("✓")
			suffix := ""
			var pr *housekeeping.OpenUpdatePR
			if !matches {
				pr = t.openPRFor(branch, pin.Service, pin.Kind)
				if pr != nil {
					mark = th.Warn.Render("◷")
					suffix = " " + th.Dim.Render(fmt.Sprintf("PR #%d", pr.Number))
					if pr.Checks != nil {
						suffix += " " + pipelineLabel(th, pr.Checks)
					}
				} else {
					mark = th.Err.Render("✗")
				}
			}
			if !pin.Date.IsZero() {
				suffix = " " + th.Dim.Render(pin.Date.Format("2006-01-02")) + suffix
			}

			isSelected := offset+i == sel
			prefix := "   "
			if isSelected && t.detail {
				prefix = th.Cursor.Render(" ▸ ")
			}
			flag := "  "
			if t.marked[pinMarkKey(branch, pin.Service, pin.Kind)] {
				flag = th.Accent.Render("● ")
			}
			line := prefix + flag + mark + " " + cell(pin.Service, nameWidth) + " " + housekeeping.ShortSHA(pin.SHA) + suffix
			if isSelected && t.detail {
				selStart = len(lines)
				line = th.ActiveRow.Render(padRight(line, width))
			} else {
				line = clampLine(line, width)
			}
			lines = append(lines, line)
			if pr != nil && pr.URL != "" {
				lines = append(lines, clampLine("       "+th.Dim.Render("↳ "+pr.URL), width))
			}
			if isSelected && t.detail {
				selEnd = len(lines) - 1
			}
		}
	}

	goRef, goRefLabel := report.GoBranchHead, "head"
	if goRef == "" {
		goRef, goRefLabel = report.GoGitlink, "gitlink"
	}
	appendSection("openslides-go", goRef, goRefLabel, report.TargetGo, report.GoPins, report.GoAligned, 0)
	appendSection("openslides-meta", "", "", report.TargetMeta, report.MetaPins, report.MetaAligned, len(report.GoPins))

	if len(report.Issues) > 0 {
		lines = append(lines, "", th.Err.Bold(true).Render(" Issues:"))
		for _, issue := range report.Issues {
			for _, wl := range strings.Split(wrapText("  • "+issue, max(16, width-2)), "\n") {
				lines = append(lines, th.Err.Render(wl))
			}
		}
	} else {
		lines = append(lines, "", th.OK.Render(" ✓ all pins aligned"))
	}

	if len(report.Warnings) > 0 {
		lines = append(lines, "", th.Warn.Bold(true).Render(" ⚠ Warnings:"))
		for _, w := range report.Warnings {
			for _, wl := range strings.Split(wrapText("  • "+w, max(16, width-2)), "\n") {
				lines = append(lines, th.Warn.Render(wl))
			}
		}
	}
	return lines, selStart, selEnd
}
