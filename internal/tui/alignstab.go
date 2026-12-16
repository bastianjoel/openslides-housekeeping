package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type alignTab struct {
	ui         *UI
	branches   []string
	reports    map[string]*housekeeping.BranchReport
	checking   map[string]bool
	lastCommit map[string]time.Time                   // committer time of the branch head
	prs        map[string][]housekeeping.OpenUpdatePR // open update PRs by base branch
	cursor     string                                 // branch under the cursor ("" = first)
	detail     bool                                   // detail mode: j/k moves between pins, esc goes back
	pinCursor  int                                    // selected pin in the detail pane (go pins first, then meta)
	updated    time.Time                              // when the last report arrived
	loading    bool
	planning   bool
	syncing    bool
	err        string

	// marked holds pins the user selected for PR creation ("branch|service|
	// kind"); p plans only those pins when the current branch has marks.
	marked map[string]bool

	// refreshGen guards the auto refresh tick against ticks left over from
	// an earlier visit of the tab (messages only reach the active tab).
	refreshGen int
}

func newAlignTab(ui *UI) *alignTab {
	return &alignTab{
		ui:         ui,
		reports:    map[string]*housekeeping.BranchReport{},
		checking:   map[string]bool{},
		lastCommit: map[string]time.Time{},
		prs:        map[string][]housekeeping.OpenUpdatePR{},
		marked:     map[string]bool{},
	}
}

// pinMarkKey identifies a pin inside the mark set.
func pinMarkKey(branch string, service string, kind housekeeping.PinKind) string {
	return branch + "|" + service + "|" + string(kind)
}

type alignBranchesMsg struct {
	branches []string
	err      error
}

type alignReportMsg struct {
	branch string
	report *housekeeping.BranchReport
	err    error
}

// alignLastCommitMsg carries the committer time of a branch head, used to
// sort untouched branches into the stale category.
type alignLastCommitMsg struct {
	branch string
	at     time.Time
	err    error
}

// alignPRsMsg carries the open update PR index (branch -> PRs), used to
// mark services whose fix is already in flight.
type alignPRsMsg struct {
	index map[string][]housekeeping.OpenUpdatePR
	err   error
}

// syncItemMsg carries the plan item(s) found for the pin(s) the user
// wants to fix. marked is the number of marked pins the plan was filtered
// to (0 = the whole branch).
type syncItemMsg struct {
	branch string
	repo   string
	kind   housekeeping.PinKind
	items  []housekeeping.SyncItem
	marked int
	err    error
}

// syncRunDoneMsg is the outcome of executing single item or bulk plans.
type syncRunDoneMsg struct {
	branch  string
	label   string
	marked  int
	results []housekeeping.SyncResult
	err     error
}

func (t *alignTab) Name() string { return "Pins" }

func (t *alignTab) Help() string {
	verbose := " · v: log(" + onOff(t.ui.Log.open) + ")"
	if t.detail {
		if n := t.markedForBranch(t.SelectedBranch()); n > 0 {
			return fmt.Sprintf("j/k: pin · space: unmark · x: clear %d marks · p: PRs for marked · o: open PR · c: recheck · r: reload branches · esc: back", n) + verbose
		}
		return "j/k: pin · space: mark · o: open PR · p: PRs for all repos · c: recheck · r: reload branches · esc: back" + verbose
	}
	if n := t.markedForBranch(t.SelectedBranch()); n > 0 {
		return fmt.Sprintf("j/k: branch · enter: pin details · o: open PR · p: PRs for %d marked · c: recheck · a: check all · r: reload branches", n) + verbose
	}
	return "j/k: branch · enter: pin details · o: open PR · p: all-repos PRs · c: recheck · a: check all · r: reload branches" + verbose
}

func (t *alignTab) InterceptsKeys() bool { return false }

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

func (t *alignTab) Init() tea.Cmd {
	return tea.Batch(loadBranches(t.ui), alignRefreshTick(t.refreshGen))
}

// reportRefreshEvery is how often the tab silently rechecks all branches
// while it is the active one, so merged update PRs show up without pressing
// c. The disk cache (15 min ref TTL) bounds the API load.
const reportRefreshEvery = 5 * time.Minute

// alignRefreshMsg rechecks the reports when it reaches the tab. The gen
// must match the current visit: ticks scheduled by an earlier visit die on
// another tab and must not resurrect a second refresh loop.
type alignRefreshMsg struct{ gen int }

func alignRefreshTick(gen int) tea.Cmd {
	return tea.Tick(reportRefreshEvery, func(time.Time) tea.Msg {
		return alignRefreshMsg{gen: gen}
	})
}

func loadBranches(ui *UI) tea.Cmd {
	eng := ui.Eng
	return func() tea.Msg {
		branches, err := eng.Branches(context.Background())
		return alignBranchesMsg{branches: branches, err: err}
	}
}

func (t *alignTab) OnEnter() tea.Cmd {
	t.detail = false
	t.refreshGen++
	tick := alignRefreshTick(t.refreshGen)
	if len(t.branches) == 0 && !t.loading {
		t.loading = true
		return tea.Batch(loadBranches(t.ui), tick)
	}
	return tick
}

// InfoLabel shows check, plan or sync progress, or the time of the last
// report.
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
	if t.updated.IsZero() {
		return ""
	}
	return "reports updated " + t.updated.Format("15:04:05")
}

// ConsumesEsc reports whether esc belongs to the tab: in detail mode it
// leaves the pin navigation instead of quitting the program.
func (t *alignTab) ConsumesEsc() bool { return t.detail }

// SelectedBranch returns the branch under the cursor (used to prefill the
// sync tab).
func (t *alignTab) SelectedBranch() string {
	if t.cursor != "" {
		return t.cursor
	}
	if len(t.branches) > 0 {
		return t.branches[0]
	}
	return ""
}

func (t *alignTab) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case alignBranchesMsg:
		t.loading = false
		if msg.err != nil {
			t.err = msg.err.Error()
			t.ui.SetStatus("branch load failed: "+msg.err.Error(), true)
			return nil, nil
		}
		t.branches = msg.branches
		if t.cursor == "" && len(t.branches) > 0 {
			t.cursor = t.branches[0]
		}
		// The first load is explicit: read the live state, not the cache.
		t.checkAll(true)
		t.fetchLastCommits()
		t.fetchOpenPRs()
		return nil, nil

	case alignReportMsg:
		t.checking[msg.branch] = false
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("check of %s failed: %v", msg.branch, msg.err), true)
			return nil, nil
		}
		t.reports[msg.branch] = msg.report
		t.updated = time.Now()
		t.clampPinCursor()
		return nil, nil

	case alignLastCommitMsg:
		if msg.err == nil {
			t.lastCommit[msg.branch] = msg.at
		}
		return nil, nil

	case alignPRsMsg:
		if msg.err == nil && msg.index != nil {
			t.prs = msg.index
		}
		return nil, nil

	case alignRefreshMsg:
		if msg.gen != t.refreshGen {
			// Tick of an earlier visit; the current loop reschedules itself.
			return nil, nil
		}
		if len(t.branches) > 0 && !t.SpinnerActive() {
			// The silent tick stays on the cache to bound the API load;
			// explicit rechecks (c, a, first load) bypass it.
			t.checkAll(false)
			t.fetchLastCommits()
			t.fetchOpenPRs()
		}
		return nil, alignRefreshTick(msg.gen)

	case syncItemMsg:
		t.planning = false
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("plan for %s failed: %v", msg.repo, msg.err), true)
			return nil, nil
		}
		items := msg.items
		if len(items) == 0 {
			if msg.marked > 0 {
				t.ui.SetStatus(fmt.Sprintf("none of the %d marked pin%s need%s an update on %s", msg.marked, plural(msg.marked), plural(msg.marked), msg.branch), false)
			} else {
				t.ui.SetStatus(fmt.Sprintf("%s: nothing to update on %s", msg.repo, msg.branch), false)
			}
			return nil, nil
		}
		if len(items) == 1 {
			item := items[0]
			if item.Action == housekeeping.ActionSkip {
				t.ui.SetStatus(fmt.Sprintf("%s: %s", item.Repo, item.SkipReason), true)
				return nil, nil
			}
			t.runPlan(item.Branch, []string{fmt.Sprintf("%s (%s)", item.Repo, item.Kind)}, msg.marked,
				&housekeeping.SyncPlan{Branch: item.Branch, Items: []housekeeping.SyncItem{item}})
			return nil, nil
		}
		// Bulk mode (p key): every marked item, or every item of the branch
		// plan when nothing is marked.
		var names []string
		for _, item := range items {
			if item.Action == housekeeping.ActionSkip {
				continue
			}
			names = append(names, fmt.Sprintf("%s (%s)", item.Repo, item.Kind))
		}
		if len(names) == 0 {
			t.ui.SetStatus(msg.branch+": every repo is already up to date", false)
			return nil, nil
		}
		plan := &housekeeping.SyncPlan{Branch: msg.branch, Items: items}
		t.runPlan(msg.branch, names, msg.marked, plan)
		return nil, nil

	case syncRunDoneMsg:
		t.syncing = false
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("sync of %s failed: %v", msg.label, msg.err), true)
			return nil, nil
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
		if ok > 0 {
			t.ui.SetStatus(fmt.Sprintf("%s: %s", msg.label, note), false)
		} else {
			t.ui.SetStatus(fmt.Sprintf("%s: %s", msg.label, note), true)
		}
		if msg.marked > 0 && ok > 0 {
			// The marked pins have their PRs in flight: the marks are spent.
			t.clearMarksForBranch(msg.branch)
		}
		go t.runChecks([]string{msg.branch}, true)
		t.fetchOpenPRs()
		return nil, nil

	case tea.KeyPressMsg:
		switch msg.String() {
		case "j", "down":
			if t.detail {
				return nil, t.movePin(1)
			}
			t.moveCursor(1)
			return nil, nil
		case "k", "up":
			if t.detail {
				return nil, t.movePin(-1)
			}
			t.moveCursor(-1)
			return nil, nil
		case "enter":
			// List mode: enter the pin details of the selected branch.
			if !t.detail && t.SelectedBranch() != "" {
				t.detail = true
			}
			return nil, nil
		case "esc":
			if t.detail {
				t.detail = false
			}
			return nil, nil
		case "space":
			// Mark the pin under the cursor for selective PR creation.
			if t.detail {
				if pin, ok := t.selectedPin(); ok {
					t.togglePinMarked(pin)
				}
			}
			return nil, nil
		case "x":
			if n := len(t.marked); n > 0 {
				t.marked = map[string]bool{}
				t.ui.SetStatus(fmt.Sprintf("cleared %d mark%s", n, plural(n)), false)
			}
			return nil, nil
		case "o":
			if t.planning || t.syncing {
				return nil, nil // already working: no second plan/run
			}
			pin, ok := t.selectedPin()
			if !ok {
				t.ui.SetStatus("no pins to update on "+t.SelectedBranch(), true)
				return nil, nil
			}
			t.planning = true
			t.ui.SetStatus("planning PR for "+pin.Service+"…", false)
			return nil, t.requestSinglePR(pin)
		case "p":
			if t.planning || t.syncing {
				return nil, nil
			}
			if b := t.SelectedBranch(); b != "" {
				t.planning = true
				t.ui.SetStatus("planning PRs for "+b+"…", false)
				return nil, t.requestBranchPlan(b)
			}
			return nil, nil
		case "c":
			b := t.SelectedBranch()
			if b == "" || t.checking[b] || t.planning || t.syncing {
				return nil, nil // a check of this branch is already running
			}
			t.ui.SetStatus("checking "+b+"…", false)
			return nil, t.checkBranch(b)
		case "a":
			if t.SpinnerActive() {
				return nil, nil // a sweep or an action is already running
			}
			t.ui.SetStatus("checking all branches…", false)
			t.checkAll(true)
			t.fetchLastCommits()
			t.fetchOpenPRs()
			return nil, nil
		case "r":
			// Reload the branch list itself: new branches only enter the
			// list here (the report refresh does not re-collect branches).
			if t.loading || t.SpinnerActive() {
				return nil, nil
			}
			t.loading = true
			t.ui.SetStatus("reloading branches…", false)
			return nil, loadBranches(t.ui)
		}
	}
	return nil, nil
}

// alignRow is one line of the branch list; header rows separate the stale
// category and are skipped by the cursor.
type alignRow struct {
	branch string
	header bool
}

// buildRows returns the branch list in display order: active branches
// first, then a header and the stale branches (no commits for StaleAfter).
func (t *alignTab) buildRows() []alignRow {
	var active, stale []string
	for _, b := range t.branches {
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
	if len(stale) > 0 {
		rows = append(rows, alignRow{header: true})
		for _, b := range stale {
			rows = append(rows, alignRow{branch: b})
		}
	}
	return rows
}

func (t *alignTab) isStale(branch string) bool {
	ts, ok := t.lastCommit[branch]
	return ok && time.Since(ts) > t.ui.Cfg.StaleAfter
}

// cursorRow returns the row index of the branch under the cursor.
func (t *alignTab) cursorRow(rows []alignRow) int {
	for i, r := range rows {
		if r.branch == t.cursor {
			return i
		}
	}
	return -1
}

// moveCursor steps the branch cursor by delta rows, skipping category
// headers, and resets the pin cursor.
func (t *alignTab) moveCursor(delta int) {
	rows := t.buildRows()
	if len(rows) == 0 {
		return
	}
	i := t.cursorRow(rows)
	if i < 0 {
		t.cursor = rows[0].branch
		t.pinCursor = 0
		return
	}
	for {
		i += delta
		if i < 0 || i >= len(rows) {
			return
		}
		if !rows[i].header {
			t.cursor = rows[i].branch
			t.pinCursor = 0
			return
		}
	}
}

// selectedPins returns all pins of the selected branch report, go pins
// first, then meta pins.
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

func (t *alignTab) movePin(delta int) tea.Cmd {
	pins := t.selectedPins()
	if len(pins) == 0 {
		return nil
	}
	n := len(pins)
	t.pinCursor = (t.pinCursor + delta + n) % n
	return nil
}

// markedForBranch counts the marks of one branch.
func (t *alignTab) markedForBranch(branch string) int {
	n := 0
	for k := range t.marked {
		if strings.HasPrefix(k, branch+"|") {
			n++
		}
	}
	return n
}

// clearMarksForBranch drops the marks of one branch (after a successful run
// the marked pins have their PRs in flight, the marks are spent).
func (t *alignTab) clearMarksForBranch(branch string) {
	for k := range t.marked {
		if strings.HasPrefix(k, branch+"|") {
			delete(t.marked, k)
		}
	}
}

// togglePinMarked marks or unmarks the pin for selective PR creation.
func (t *alignTab) togglePinMarked(pin housekeeping.Pin) {
	k := pinMarkKey(t.SelectedBranch(), pin.Service, pin.Kind)
	if t.marked[k] {
		delete(t.marked, k)
	} else {
		t.marked[k] = true
	}
}

// requestSinglePR plans the sync of the selected branch and returns the item
// matching the pin (repo + kind), so the user can confirm opening a PR for
// exactly this repository.
func (t *alignTab) requestSinglePR(pin housekeeping.Pin) tea.Cmd {
	branch := t.SelectedBranch()
	eng := t.ui.Eng
	label := "plan PR for " + pin.Service
	return func() tea.Msg {
		t.ui.Send(logActionMsg{label: label})
		// Fresh: a plan must not act on pins the cache has not caught up
		// with, or it would offer PRs for updates that already landed.
		plan, err := eng.PlanSync(ghserv.FreshCtx(context.Background()), housekeeping.SyncRequest{Branch: branch}, nil)
		if err != nil {
			t.ui.Send(logActionMsg{label: label, done: true, note: err.Error()})
			return syncItemMsg{branch: branch, repo: pin.Service, err: err}
		}
		t.ui.Send(logActionMsg{label: label, done: true, ok: true})
		for _, item := range plan.Items {
			if item.Repo == pin.Service && item.Kind == pin.Kind {
				return syncItemMsg{branch: branch, repo: pin.Service, kind: pin.Kind,
					items: []housekeeping.SyncItem{item}}
			}
		}
		return syncItemMsg{branch: branch, repo: pin.Service, kind: pin.Kind}
	}
}

// requestBranchPlan plans the sync of the selected branch and offers every
// actionable item at once (openslides-go update PRs for all repos). When the
// branch has marked pins, only those are offered.
func (t *alignTab) requestBranchPlan(branch string) tea.Cmd {
	eng := t.ui.Eng
	// Snapshot the marks: the plan runs in the background.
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
		t.ui.Send(logActionMsg{label: label})
		plan, err := eng.PlanSync(ghserv.FreshCtx(context.Background()), housekeeping.SyncRequest{Branch: branch}, nil)
		if err != nil {
			t.ui.Send(logActionMsg{label: label, done: true, note: err.Error()})
			return syncItemMsg{branch: branch, err: err}
		}
		t.ui.Send(logActionMsg{label: label, done: true, ok: true})
		return syncItemMsg{branch: branch, repo: branch,
			items:  filterPlanItems(plan.Actionable(), branch, marks),
			marked: markedCount}
	}
}

// filterPlanItems keeps only the items whose pin is marked (a nil marks map
// keeps everything).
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

// runPlan asks for confirmation and executes the plan. The names (one per
// repo, e.g. "openslides-client (meta)") list what the run touches: a
// single name stays inline, several get a bullet per line.
func (t *alignTab) runPlan(branch string, names []string, marked int, plan *housekeeping.SyncPlan) {
	eng := t.ui.Eng
	// Snapshot the flag: the event loop toggles it (v) while the run is
	// in flight, the command goroutine must not read shared state.
	verbose := t.ui.Cfg.Verbose
	verb := "create update PRs"
	allUpdate := true
	for _, item := range plan.Items {
		if item.Action != housekeeping.ActionUpdatePR {
			allUpdate = false
			break
		}
	}
	if allUpdate {
		verb = "update the existing update PR branches"
	}
	label := strings.Join(names, ", ")
	text := fmt.Sprintf("%s on %s — %s?", verb, branch, label)
	if len(names) > 1 {
		text = strings.Join(bulletLines(
			fmt.Sprintf("%s on %s?", verb, branch), names, 10), "\n")
	}
	logLabel := "sync " + branch
	run := func() tea.Msg {
		t.ui.Send(logActionMsg{label: logLabel})
		results, err := eng.ExecuteSync(context.Background(), plan, housekeeping.SyncOptions{
			Verbose: verbose,
			Progress: func(format string, args ...any) {
				t.ui.Send(logInfoMsg(fmt.Sprintf(format, args...)))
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
		t.ui.Send(logActionMsg{label: logLabel, done: true, ok: ok, note: note})
		return syncRunDoneMsg{branch: branch, label: label, marked: marked, results: results, err: err}
	}
	t.syncing = true
	t.ui.Confirm(text, run, func() { t.syncing = false })
}

// checkAll marks every branch as checking and streams the reports. A fresh
// check reads the mutable refs from the API instead of the cache.
func (t *alignTab) checkAll(fresh bool) {
	for _, b := range t.branches {
		t.checking[b] = true
	}
	go t.runChecks(t.branches, fresh)
}

// fetchLastCommits determines the head commit time of every branch so the
// stale category can be computed. Failures leave the branch unclassified.
func (t *alignTab) fetchLastCommits() {
	eng := t.ui.Eng
	branches := append([]string{}, t.branches...)
	go func() {
		sem := make(chan struct{}, 3)
		var wg sync.WaitGroup
		for _, b := range branches {
			wg.Add(1)
			go func(b string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				at, _, err := eng.BranchLastCommit(context.Background(), b)
				t.ui.Send(alignLastCommitMsg{branch: b, at: at, err: err})
			}(b)
		}
		wg.Wait()
	}()
}

// fetchOpenPRs loads which branches already have an open update PR (with
// the pipeline state of each), so the pin details can show a clock and the
// pipeline status of the fix in flight. Failures keep the previous index.
func (t *alignTab) fetchOpenPRs() {
	eng := t.ui.Eng
	go func() {
		index, err := housekeeping.OpenUpdatePRsByBranch(context.Background(), eng, nil)
		t.ui.Send(alignPRsMsg{index: index, err: err})
	}()
}

// openPRFor returns the open update PR of the given kind for a service on
// the branch, if there is one.
func (t *alignTab) openPRFor(branch, service string, kind housekeeping.PinKind) *housekeeping.OpenUpdatePR {
	for _, pr := range t.prs[branch] {
		if pr.Repo == service && pr.Kind == kind {
			found := pr
			return &found
		}
	}
	return nil
}

// checkBranch rechecks a single branch immediately. The check is fresh:
// the report must reflect the state GitHub has now, not the state of up
// to one ref TTL ago (a merge that just landed has to show up).
func (t *alignTab) checkBranch(branch string) tea.Cmd {
	t.checking[branch] = true
	go t.runChecks([]string{branch}, true)
	return nil
}

// runChecks computes reports with limited concurrency and sends each result
// to the program. A fresh run bypasses the mutable API caches; the fresh
// context is shared by all branches of the run, so concurrent reports fetch
// each branch list and tree only once per run.
func (t *alignTab) runChecks(branches []string, fresh bool) {
	eng := t.ui.Eng
	ctx := context.Background()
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
			t.ui.Send(logActionMsg{label: label})
			report, err := eng.Report(ctx, branch)
			note := ""
			if err != nil {
				note = err.Error()
			}
			t.ui.Send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
			t.ui.Send(alignReportMsg{branch: branch, report: report, err: err})
		}(branch)
	}
	wg.Wait()
}

func (t *alignTab) View(width, height int) string {
	if t.loading {
		return paddedMessage(width, height, "loading branches…")
	}
	if t.err != "" && len(t.branches) == 0 {
		return paddedMessage(width, height, "error: "+t.err)
	}
	if len(t.branches) == 0 {
		return paddedMessage(width, height, "no branches matched the configured patterns")
	}

	listWidth := 34
	detailWidth := width - listWidth - 1
	if detailWidth < 30 {
		detailWidth = 30
		listWidth = width - detailWidth - 1
	}

	left := t.renderBranchList(listWidth, height)
	right := t.renderDetail(t.SelectedBranch(), detailWidth, height)
	sep := styleDim.Render("│ ")
	if t.detail {
		sep = styleAccent.Render("┃ ")
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, left, sep, right)
}

func (t *alignTab) renderBranchList(width, height int) string {
	var b strings.Builder
	b.WriteString(styleHeaderCell.Render(cell("BRANCHES", width)) + "\n")

	rows := t.buildRows()
	if len(rows) == 0 {
		return b.String()
	}

	// Keep the cursor row inside the viewport; clipped rows are announced
	// instead of vanishing silently.
	visible := height - 1
	if visible < 1 {
		visible = 1
	}
	cursor := t.cursorRow(rows)
	if cursor < 0 {
		cursor = 0
	}
	start := 0
	if cursor >= start+visible {
		start = cursor - visible + 1
	}
	end := min(start+visible, len(rows))
	above, below := start, len(rows)-end
	if above > 0 && end > start+1 {
		end-- // the hint takes the place of the first visible row
	}
	if below > 0 && end > start+1 {
		end-- // the hint takes the place of the last visible row
	}

	if above > 0 {
		b.WriteString(styleDim.Render("  ▴ "+fmt.Sprint(above)+" more above") + "\n")
	}
	for i := start; i < end; i++ {
		row := rows[i]
		if row.header {
			label := fmt.Sprintf("STALE · no changes for %s", staleAgeLabel(t.ui.Cfg.StaleAfter))
			b.WriteString(styleDim.Render(cell(strings.ToUpper(label), width)) + "\n")
			continue
		}
		branch := row.branch
		glyph := styleDim.Render("·")
		switch {
		case t.checking[branch]:
			glyph = styleWarn.Render("◌")
		default:
			if report, ok := t.reports[branch]; ok {
				if report.OK() {
					glyph = styleOK.Render("✓")
				} else {
					glyph = styleErr.Render("✗")
				}
			}
		}
		marker := "  "
		if i == cursor {
			marker = styleCursor.Render("▸ ")
		}
		b.WriteString(marker + glyph + " " + cell(branch, width-4) + "\n")
	}
	if below > 0 {
		b.WriteString(styleDim.Render("  ▾ "+fmt.Sprint(below)+" more below") + "\n")
	}
	return fitLines(b.String(), height)
}

// staleAgeLabel renders a duration as a friendly age threshold, e.g.
// "3 months" for 90 days.
func staleAgeLabel(d time.Duration) string {
	if days := int(d.Hours() / 24); days >= 28 {
		return fmt.Sprintf("%d month%s", (days+15)/30, plural((days+15)/30))
	}
	return d.String()
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (t *alignTab) renderDetail(branch string, width, height int) string {
	if branch == "" {
		return paddedMessage(width, height, "no branch selected")
	}
	report, checked := t.reports[branch]
	if !checked {
		if t.checking[branch] {
			return paddedMessage(width, height, "checking "+branch+"…")
		}
		return paddedMessage(width, height, branch+": not checked yet (press c)")
	}

	var b strings.Builder
	b.WriteString(styleTitle.Render(" "+branch+" ") + "\n")
	if report.MainSHA != "" {
		b.WriteString(styleDim.Render(" head "+housekeeping.ShortSHA(report.MainSHA)) + "\n")
	}
	b.WriteString("\n")

	// Pin cursor indexes go pins first, then meta pins.
	sel := -1
	if pins := t.selectedPins(); t.pinCursor >= 0 && t.pinCursor < len(pins) {
		sel = t.pinCursor
	}

	// Go section. The reference is the head of the openslides-go branch
	// (the update PRs track it); the gitlink of lib/openslides-go stands
	// in when the go repo does not carry the branch. The engine already
	// folds the target into GoAligned.
	goRef, goRefLabel := report.GoBranchHead, "branch head"
	if goRef == "" {
		goRef, goRefLabel = report.GoGitlink, "gitlink"
	}
	b.WriteString(t.renderPinSection(branch, "openslides-go", goRef, goRefLabel, report.TargetGo,
		report.GoPins, report.GoAligned, sel, 0, width))
	b.WriteString("\n")
	b.WriteString(t.renderPinSection(branch, "openslides-meta", "", "", report.TargetMeta,
		report.MetaPins, report.MetaAligned, sel, len(report.GoPins), width))

	if len(report.Issues) > 0 {
		b.WriteString("\n" + styleErr.Render(" Issues:") + "\n")
		for _, issue := range report.Issues {
			b.WriteString("  " + styleErr.Render("• "+issue) + "\n")
		}
	} else {
		b.WriteString("\n" + styleOK.Render(" ✔ aligned") + "\n")
	}

	if len(report.Warnings) > 0 {
		b.WriteString("\n" + styleWarn.Render(" ⚠ Warnings:") + "\n")
		for _, warning := range report.Warnings {
			b.WriteString("  " + styleWarn.Render("• "+warning) + "\n")
		}
	}

	return fitLines(b.String(), height)
}

func (t *alignTab) renderPinSection(branch, title, reference, referenceLabel, target string, pins []housekeeping.Pin, aligned bool, sel, offset, width int) string {
	var b strings.Builder
	header := fmt.Sprintf("%s (%d pins)", title, len(pins))
	if aligned && len(pins) > 0 {
		header = styleOK.Render("✔ " + header)
	} else if len(pins) > 0 {
		header = styleErr.Render("✘ " + header)
	} else {
		header = styleDim.Render("– " + header)
	}
	b.WriteString(header + "\n")

	if reference != "" {
		b.WriteString("  " + styleDim.Render(referenceLabel+" ") + housekeeping.ShortSHA(reference) + "\n")
	}
	if target != "" && target != reference {
		b.WriteString("  " + styleDim.Render("target ") + housekeeping.ShortSHA(target) + "\n")
	}

	nameWidth := 30
	for i, pin := range pins {
		matches := true
		if target != "" {
			matches = housekeeping.SHAEquals(pin.SHA, target)
		}
		mark := styleOK.Render("✓")
		suffix := ""
		var pr *housekeeping.OpenUpdatePR
		if !matches {
			// An open update PR for this service means the fix is already
			// in flight: show a clock with the PR number and its pipeline
			// state instead of ✗.
			pr = t.openPRFor(branch, pin.Service, pin.Kind)
			if pr != nil {
				mark = styleWarn.Render("◷")
				suffix = " " + styleDim.Render(fmt.Sprintf("PR #%d", pr.Number))
				if pr.Checks != nil {
					suffix += " " + pipelineLabel(pr.Checks)
				}
			} else {
				mark = styleErr.Render("✗")
			}
		}
		if !pin.Date.IsZero() {
			suffix = " " + styleDim.Render(pin.Date.Format("2006-01-02")) + suffix
		}
		prefix := "  "
		if offset+i == sel {
			prefix = styleCursor.Render("▸ ")
		}
		// Marked pins get a flag, like the marked PRs of the PRs tab.
		flag := "  "
		if t.marked[pinMarkKey(branch, pin.Service, pin.Kind)] {
			flag = styleAccent.Render("● ")
		}
		line := fmt.Sprintf("%s%s%s %s %s%s",
			prefix,
			flag,
			mark,
			cell(pin.Service, nameWidth),
			housekeeping.ShortSHA(pin.SHA),
			suffix,
		)
		b.WriteString(lipgloss.NewStyle().MaxWidth(width-2).Render(line) + "\n")
		if pr != nil && pr.URL != "" {
			// Spell the URL out: opening a browser does not work everywhere.
			b.WriteString(lipgloss.NewStyle().MaxWidth(width-2).Render("    ↳ "+pr.URL) + "\n")
		}
	}
	return b.String()
}
