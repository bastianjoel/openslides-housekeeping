package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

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
}

func newAlignTab(ui *UI) *alignTab {
	return &alignTab{
		ui:         ui,
		reports:    map[string]*housekeeping.BranchReport{},
		checking:   map[string]bool{},
		lastCommit: map[string]time.Time{},
		prs:        map[string][]housekeeping.OpenUpdatePR{},
	}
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
// wants to fix.
type syncItemMsg struct {
	branch string
	repo   string
	kind   housekeeping.PinKind
	items  []housekeeping.SyncItem
	err    error
}

// syncRunDoneMsg is the outcome of executing single item or bulk plans.
type syncRunDoneMsg struct {
	branch  string
	label   string
	results []housekeeping.SyncResult
	err     error
}

func (t *alignTab) Name() string { return "Alignment" }

func (t *alignTab) Help() string {
	verbose := " · v: verbose(" + onOff(t.ui.Cfg.Verbose) + ")"
	if t.detail {
		return "j/k: pin · o: open PR · p: PRs for all repos · c: recheck · esc: back" + verbose
	}
	return "j/k: branch · enter: pin details · o: open PR · p: all-repos PRs · c: recheck · a: check all" + verbose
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
	return loadBranches(t.ui)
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
	if len(t.branches) == 0 && !t.loading {
		t.loading = true
		return loadBranches(t.ui)
	}
	return nil
}

// InfoLabel shows check progress or the time of the last report.
func (t *alignTab) InfoLabel() string {
	pending := 0
	for _, c := range t.checking {
		if c {
			pending++
		}
	}
	if pending > 0 {
		return fmt.Sprintf("checking %d branch(es)…", pending)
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
		t.checkAll()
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

	case syncItemMsg:
		t.planning = false
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("plan for %s failed: %v", msg.repo, msg.err), true)
			return nil, nil
		}
		items := msg.items
		if len(items) == 0 {
			t.ui.SetStatus(fmt.Sprintf("%s: nothing to update on %s", msg.repo, msg.branch), false)
			return nil, nil
		}
		if len(items) == 1 {
			item := items[0]
			if item.Action == housekeeping.ActionSkip {
				t.ui.SetStatus(fmt.Sprintf("%s: %s", item.Repo, item.SkipReason), true)
				return nil, nil
			}
			t.runPlan(item.Branch, fmt.Sprintf("%s (%s)", item.Repo, item.Kind),
				&housekeeping.SyncPlan{Branch: item.Branch, Items: []housekeeping.SyncItem{item}})
			return nil, nil
		}
		// Bulk mode (p key): every item of the branch plan.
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
		t.runPlan(msg.branch, strings.Join(names, ", "), plan)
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
		go t.runChecks([]string{msg.branch})
		t.fetchOpenPRs()
		return nil, nil

	case tea.KeyMsg:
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
		case "o":
			pin, ok := t.selectedPin()
			if !ok {
				t.ui.SetStatus("no pins to update on "+t.SelectedBranch(), true)
				return nil, nil
			}
			t.planning = true
			return nil, t.requestSinglePR(pin)
		case "p":
			if b := t.SelectedBranch(); b != "" {
				t.planning = true
				return nil, t.requestBranchPlan(b)
			}
			return nil, nil
		case "c":
			if b := t.SelectedBranch(); b != "" {
				return nil, t.checkBranch(b)
			}
			return nil, nil
		case "v":
			t.ui.Cfg.Verbose = !t.ui.Cfg.Verbose
			t.ui.SetStatus("verbose logging "+onOff(t.ui.Cfg.Verbose), false)
			return nil, nil
		case "a", "r":
			t.checkAll()
			t.fetchLastCommits()
			t.fetchOpenPRs()
			return nil, nil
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

// requestSinglePR plans the sync of the selected branch and returns the item
// matching the pin (repo + kind), so the user can confirm opening a PR for
// exactly this repository.
func (t *alignTab) requestSinglePR(pin housekeeping.Pin) tea.Cmd {
	branch := t.SelectedBranch()
	eng := t.ui.Eng
	return func() tea.Msg {
		plan, err := eng.PlanSync(context.Background(), housekeeping.SyncRequest{Branch: branch}, nil)
		if err != nil {
			return syncItemMsg{branch: branch, repo: pin.Service, err: err}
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

// requestBranchPlan plans the sync of the selected branch and offers every
// actionable item at once (openslides-go update PRs for all repos).
func (t *alignTab) requestBranchPlan(branch string) tea.Cmd {
	eng := t.ui.Eng
	return func() tea.Msg {
		plan, err := eng.PlanSync(context.Background(), housekeeping.SyncRequest{Branch: branch}, nil)
		if err != nil {
			return syncItemMsg{branch: branch, err: err}
		}
		return syncItemMsg{branch: branch, repo: branch, items: plan.Actionable()}
	}
}

// runPlan asks for confirmation and executes the plan.
func (t *alignTab) runPlan(branch, label string, plan *housekeeping.SyncPlan) {
	eng := t.ui.Eng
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
	text := fmt.Sprintf("%s on %s — %s?", verb, branch, label)
	run := func() tea.Msg {
		results, err := eng.ExecuteSync(context.Background(), plan, housekeeping.SyncOptions{
			Verbose: t.ui.Cfg.Verbose,
		})
		return syncRunDoneMsg{branch: branch, label: label, results: results, err: err}
	}
	t.syncing = true
	t.ui.Confirm(text, run, func() { t.syncing = false })
}

// checkAll marks every branch as checking and streams the reports.
func (t *alignTab) checkAll() {
	for _, b := range t.branches {
		t.checking[b] = true
	}
	go t.runChecks(t.branches)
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

// fetchOpenPRs loads which branches already have an open update PR, so the
// pin details can show a clock instead of the failure mark. Failures keep
// the previous index.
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

func (t *alignTab) checkBranch(branch string) tea.Cmd {
	t.checking[branch] = true
	go t.runChecks([]string{branch})
	return nil
}

// runChecks computes reports with limited concurrency and sends each result
// to the program.
func (t *alignTab) runChecks(branches []string) {
	eng := t.ui.Eng
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for _, branch := range branches {
		wg.Add(1)
		go func(branch string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			report, err := eng.Report(context.Background(), branch)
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

	// Keep the cursor row inside the viewport.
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

	for i := start; i < len(rows) && i < start+visible; i++ {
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
	for strings.Count(b.String(), "\n") < height {
		b.WriteString("\n")
	}
	return b.String()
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

	// Go section. The reference is the gitlink of lib/openslides-go; for
	// branches the main repo does not carry it is the head of the
	// openslides-go branch itself.
	goRef, goRefLabel := report.GoGitlink, "gitlink"
	if goRef == "" && report.GoBranchHead != "" {
		goRef, goRefLabel = report.GoBranchHead, "branch head"
	}
	// Equal pins that disagree with the reference are not aligned.
	goAligned := report.GoAligned
	if report.TargetGo != "" {
		for _, p := range report.GoPins {
			if !housekeeping.SHAEquals(p.SHA, report.TargetGo) {
				goAligned = false
				break
			}
		}
	}
	b.WriteString(t.renderPinSection(branch, "openslides-go", goRef, goRefLabel, report.TargetGo,
		report.GoPins, goAligned, sel, 0, width))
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

	for strings.Count(b.String(), "\n") < height {
		b.WriteString("\n")
	}
	return b.String()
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
			// in flight: show a clock with the PR number instead of ✗.
			pr = t.openPRFor(branch, pin.Service, pin.Kind)
			if pr != nil {
				mark = styleWarn.Render("◷")
				suffix = " " + styleDim.Render(fmt.Sprintf("PR #%d", pr.Number))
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
		line := fmt.Sprintf("%s%s %s %s%s",
			prefix,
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
