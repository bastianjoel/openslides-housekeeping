package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type featStatusFilter int

const (
	featFilterAll featStatusFilter = iota
	featFilterBehind
)

func (f featStatusFilter) String() string {
	if f == featFilterBehind {
		return "Behind"
	}
	return "All"
}

type featRow struct {
	fb     housekeeping.FeatureBranch
	header bool
	label  string
}

type featureTab struct {
	deps      Deps
	branches  []housekeeping.FeatureBranch
	cursor    string
	marked    map[string]bool
	showStale bool
	filter    filterBar
	statusFlt featStatusFilter

	loading bool
	err     string
	updated time.Time

	running     bool
	runningWhat string

	results   []housekeeping.FeatureUpdateResult
	logs      []string
	resultsVP viewport.Model

	lastWidth int
	lastViewH int
}

func newFeatureTab(deps Deps) *featureTab {
	vp := viewport.New()
	vp.MouseWheelEnabled = true
	return &featureTab{
		deps:      deps,
		marked:    map[string]bool{},
		filter:    newFilterBar("filter repo or feature branch"),
		resultsVP: vp,
		lastWidth: 100,
		lastViewH: 20,
	}
}

type (
	featBranchesMsg struct {
		branches []housekeeping.FeatureBranch
		err      error
	}
	featLogMsg  string
	featDoneMsg struct {
		results []housekeeping.FeatureUpdateResult
	}
	featStreamMsg struct {
		ch    <-chan tea.Msg
		inner tea.Msg
	}
	featPushConfirmMsg struct {
		repo   string
		branch string
		sha    string
		reply  chan bool
	}
	featActionCancelledMsg struct{}
)

func (t *featureTab) Name() string { return "Features" }

func (t *featureTab) InterceptsKeys() bool { return t.filter.Active() }

func (t *featureTab) ConsumesEsc() bool { return t.filter.Active() || t.filter.HasQuery() }

func (t *featureTab) SpinnerActive() bool { return t.loading || t.running }

func (t *featureTab) FooterBindings() []key.Binding {
	if t.filter.Active() {
		return []key.Binding{
			key.NewBinding(key.WithHelp("enter", "lock filter")),
			key.NewBinding(key.WithHelp("esc", "clear filter")),
		}
	}
	updateDesc := "update"
	if len(t.marked) > 0 {
		updateDesc = fmt.Sprintf("update (%d)", len(t.marked))
	}
	out := []key.Binding{
		navKeys.Down,
		navKeys.Mark,
		key.NewBinding(key.WithHelp("u", updateDesc)),
		featureKeys.UpdateAll,
		featureKeys.ToggleStale,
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

func (t *featureTab) HelpSections() []helpSection {
	return []helpSection{
		{
			Title: "Feature Branch Navigation",
			Bindings: []key.Binding{
				navKeys.Down,
				navKeys.Top,
				navKeys.PageDown,
				navKeys.Filter,
				navKeys.CycleFilter,
				featureKeys.ToggleStale,
			},
		},
		{
			Title: "Feature Update Actions",
			Bindings: []key.Binding{
				navKeys.Mark,
				navKeys.ClearMarks,
				featureKeys.Update,
				featureKeys.UpdateAll,
				navKeys.OpenBrowser,
				navKeys.Refresh,
			},
		},
	}
}

func (t *featureTab) InfoLabel() string {
	switch {
	case t.running:
		return "updating " + t.runningWhat + "…"
	case t.loading:
		return "loading…"
	}
	var parts []string
	rows := t.buildRows()
	total, pos := 0, 0
	selKey := t.selectedFB().Key()
	for _, r := range rows {
		if r.header {
			continue
		}
		total++
		if r.fb.Key() == selKey {
			pos = total
		}
	}
	if pos > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d", pos, total))
	}
	if len(t.marked) > 0 {
		parts = append(parts, fmt.Sprintf("%d marked", len(t.marked)))
	}
	if !t.updated.IsZero() {
		parts = append(parts, "updated "+t.updated.Format("15:04:05"))
	}
	return strings.Join(parts, " · ")
}

func (t *featureTab) Init() tea.Cmd {
	t.loading = true
	return t.loadFeatureBranchesCmd()
}

func (t *featureTab) OnEnter() tea.Cmd {
	if len(t.branches) == 0 && !t.loading {
		t.loading = true
		return t.loadFeatureBranchesCmd()
	}
	return nil
}

func (t *featureTab) loadFeatureBranchesCmd() tea.Cmd {
	if t.deps.Eng == nil {
		return nil
	}
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	return func() tea.Msg {
		branches, err := eng.FeatureBranches(ghserv.FreshCtx(ctx))
		return featBranchesMsg{branches: branches, err: err}
	}
}

func (t *featureTab) isStale(b housekeeping.FeatureBranch) bool {
	return !b.LastCommit.IsZero() && time.Since(b.LastCommit) > t.deps.Cfg.StaleAfter
}

func (t *featureTab) buildRows() []featRow {
	var active, stale []housekeeping.FeatureBranch
	for _, b := range t.branches {
		if t.statusFlt == featFilterBehind && b.UpToDate() {
			continue
		}
		if !t.filter.Matches(b.Repo, b.Name) {
			continue
		}
		if t.isStale(b) {
			stale = append(stale, b)
		} else {
			active = append(active, b)
		}
	}
	var rows []featRow
	rows = appendGrouped(rows, active)
	if t.showStale && len(stale) > 0 {
		rows = append(rows, featRow{
			header: true,
			label:  "STALE · NO CHANGES FOR " + strings.ToUpper(staleAgeLabel(t.deps.Cfg.StaleAfter)),
		})
		rows = appendGrouped(rows, stale)
	}
	return rows
}

func appendGrouped(rows []featRow, branches []housekeeping.FeatureBranch) []featRow {
	for i := 0; i < len(branches); {
		j := i + 1
		for j < len(branches) && branches[j].Name == branches[i].Name {
			j++
		}
		if j-i > 1 {
			rows = append(rows, featRow{
				header: true,
				label:  fmt.Sprintf("%s · %d REPOS", strings.ToUpper(branches[i].Name), j-i),
			})
		}
		for _, b := range branches[i:j] {
			rows = append(rows, featRow{fb: b})
		}
		i = j
	}
	return rows
}

func (t *featureTab) hiddenStale() int {
	if t.showStale {
		return 0
	}
	n := 0
	for _, b := range t.branches {
		if t.isStale(b) {
			n++
		}
	}
	return n
}

func (t *featureTab) selectedFB() housekeeping.FeatureBranch {
	rows := t.buildRows()
	for _, r := range rows {
		if !r.header && r.fb.Key() == t.cursor {
			return r.fb
		}
	}
	for _, r := range rows {
		if !r.header {
			return r.fb
		}
	}
	return housekeeping.FeatureBranch{}
}

func (t *featureTab) ensureValidCursor() {
	if sel := t.selectedFB(); sel.Name != "" {
		t.cursor = sel.Key()
	} else {
		t.cursor = ""
	}
}

func (t *featureTab) moveCursor(delta int) {
	rows := t.buildRows()
	if len(rows) == 0 {
		return
	}
	idx := -1
	for i, r := range rows {
		if !r.header && r.fb.Key() == t.cursor {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.ensureValidCursor()
		return
	}
	step := 1
	if delta < 0 {
		step = -1
		delta = -delta
	}
	lastValid := idx
	for moved := 0; moved < delta; {
		idx += step
		if idx < 0 || idx >= len(rows) {
			break
		}
		if !rows[idx].header {
			lastValid = idx
			moved++
		}
	}
	t.cursor = rows[lastValid].fb.Key()
}

func (t *featureTab) jumpCursor(top bool) {
	rows := t.buildRows()
	if top {
		for _, r := range rows {
			if !r.header {
				t.cursor = r.fb.Key()
				return
			}
		}
		return
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if !rows[i].header {
			t.cursor = rows[i].fb.Key()
			return
		}
	}
}

func (t *featureTab) behindBranches() []housekeeping.FeatureBranch {
	var out []housekeeping.FeatureBranch
	for _, r := range t.buildRows() {
		if !r.header && !r.fb.UpToDate() {
			out = append(out, r.fb)
		}
	}
	return out
}

func (t *featureTab) markedBranches() []housekeeping.FeatureBranch {
	var out []housekeeping.FeatureBranch
	for _, r := range t.buildRows() {
		if !r.header && t.marked[r.fb.Key()] {
			out = append(out, r.fb)
		}
	}
	return out
}

func (t *featureTab) Update(msg tea.Msg, verbose bool) (Tab, tea.Cmd) {
	switch msg := msg.(type) {
	case featStreamMsg:
		nextCmd := streamChanCmd(msg.ch, func(m tea.Msg) tea.Msg {
			return featStreamMsg{ch: msg.ch, inner: m}
		}, nil)
		_, innerCmd := t.Update(msg.inner, verbose)
		return t, tea.Batch(innerCmd, nextCmd)

	case featBranchesMsg:
		t.loading = false
		if msg.err != nil {
			t.err = msg.err.Error()
			return t, setStatusCmd("feature branch load failed: "+msg.err.Error(), true)
		}
		t.err = ""
		t.branches = msg.branches
		t.updated = time.Now()
		t.ensureValidCursor()
		return t, nil

	case featLogMsg:
		t.logs = append(t.logs, string(msg))
		t.resultsVP.GotoBottom()
		return t, nil

	case featDoneMsg:
		t.running = false
		t.results = msg.results
		t.marked = map[string]bool{}
		ok := 0
		for _, r := range msg.results {
			if r.OK {
				ok++
			}
		}
		var reloadCmd tea.Cmd
		if t.deps.Eng != nil {
			t.loading = true
			reloadCmd = t.loadFeatureBranchesCmd()
		}
		return t, tea.Batch(
			setStatusCmd(fmt.Sprintf("feature update done: %d/%d pushed", ok, len(msg.results)), ok != len(msg.results)),
			reloadCmd,
		)

	case featPushConfirmMsg:
		repo, branch, sha, reply := msg.repo, msg.branch, msg.sha, msg.reply
		return t, requestConfirmCmd(confirmRequest{
			Title: fmt.Sprintf("Push merge commit %s to %s/%s/%s?",
				housekeeping.ShortSHA(sha), t.deps.Cfg.Org, repo, branch),
			Body:         "CI checks passed on the fork PR. Confirming pushes fast-forward to the org branch.",
			ConfirmLabel: "Push",
			Destructive:  true,
			OnConfirm: func() tea.Msg {
				reply <- true
				return nil
			},
			OnCancel: func() tea.Msg {
				reply <- false
				return nil
			},
		})

	case featActionCancelledMsg:
		t.running = false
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
		if msg.Mouse().Button == tea.MouseWheelUp {
			t.moveCursor(-1)
		} else if msg.Mouse().Button == tea.MouseWheelDown {
			t.moveCursor(1)
		}
		return t, nil

	case tea.KeyPressMsg:
		if t.filter.Active() {
			var cmd tea.Cmd
			t.filter, cmd = t.filter.Update(msg)
			t.ensureValidCursor()
			return t, cmd
		}
		switch {
		case key.Matches(msg, navKeys.Back):
			if t.filter.HasQuery() {
				t.filter.Clear()
				t.ensureValidCursor()
			}
			return t, nil
		case key.Matches(msg, navKeys.Filter):
			return t, t.filter.Start()
		case key.Matches(msg, navKeys.CycleFilter):
			t.statusFlt = (t.statusFlt + 1) % 2
			t.ensureValidCursor()
			return t, setStatusCmd("feature filter: "+t.statusFlt.String(), false)
		case key.Matches(msg, navKeys.Down):
			t.moveCursor(1)
			return t, nil
		case key.Matches(msg, navKeys.Up):
			t.moveCursor(-1)
			return t, nil
		case key.Matches(msg, navKeys.Top):
			t.jumpCursor(true)
			return t, nil
		case key.Matches(msg, navKeys.Bottom):
			t.jumpCursor(false)
			return t, nil
		case key.Matches(msg, navKeys.PageDown):
			t.moveCursor(max(1, t.lastViewH/2))
			return t, nil
		case key.Matches(msg, navKeys.PageUp):
			t.moveCursor(-max(1, t.lastViewH/2))
			return t, nil
		case key.Matches(msg, navKeys.Mark):
			sel := t.selectedFB()
			if sel.Name != "" {
				k := sel.Key()
				if t.marked[k] {
					delete(t.marked, k)
				} else {
					t.marked[k] = true
				}
			}
			return t, nil
		case key.Matches(msg, navKeys.ClearMarks):
			if len(t.marked) > 0 {
				t.marked = map[string]bool{}
				return t, setStatusCmd("selection cleared", false)
			}
			return t, nil
		case key.Matches(msg, navKeys.Refresh):
			if t.loading || t.running {
				return t, nil
			}
			t.loading = true
			return t, t.loadFeatureBranchesCmd()
		case key.Matches(msg, featureKeys.Update):
			targets := t.markedBranches()
			if len(targets) == 0 {
				if sel := t.selectedFB(); sel.Name != "" {
					targets = []housekeeping.FeatureBranch{sel}
				}
			}
			return t, t.requestUpdate(targets, verbose)
		case key.Matches(msg, featureKeys.UpdateAll):
			return t, t.requestUpdate(t.behindBranches(), verbose)
		case key.Matches(msg, featureKeys.ToggleStale):
			t.showStale = !t.showStale
			t.ensureValidCursor()
			if n := t.hiddenStale(); n > 0 {
				return t, setStatusCmd(fmt.Sprintf("stale: %d hidden — s to show", n), false)
			}
			return t, setStatusCmd("showing stale branches", false)
		case key.Matches(msg, navKeys.OpenBrowser):
			return t, t.openLatestPR()
		}
	}
	return t, nil
}

func (t *featureTab) requestUpdate(branches []housekeeping.FeatureBranch, verbose bool) tea.Cmd {
	if t.running {
		return setStatusCmd("feature update already running", true)
	}
	if len(branches) == 0 {
		if n := t.hiddenStale(); n > 0 {
			return setStatusCmd(fmt.Sprintf("no branch is behind main — stale: %d hidden (s to show)", n), false)
		}
		return setStatusCmd("no branch is behind main", false)
	}

	var names []string
	for _, b := range branches {
		names = append(names, b.Key())
	}
	title := fmt.Sprintf("Merge main into %s?", strings.Join(names, ", "))
	body := "Opens a fork PR, waits for required CI checks, then asks again before pushing."
	if len(names) > 1 {
		lines := bulletLines(
			fmt.Sprintf("Merge main into %d branches?", len(names)),
			names, 8)
		title = lines[0]
		body = strings.Join(lines[1:], "\n") + "\n\n" + body
	}

	t.running = true
	t.runningWhat = names[0]
	if len(names) > 1 {
		t.runningWhat = fmt.Sprintf("%d branches", len(names))
	}
	return requestConfirmCmd(confirmRequest{
		Title:        title,
		Body:         body,
		ConfirmLabel: "Start Update",
		Destructive:  false,
		OnConfirm:    func() tea.Msg { return t.startUpdate(branches, verbose) },
		OnCancel:     func() tea.Msg { return featActionCancelledMsg{} },
	})
}

func (t *featureTab) startUpdate(branches []housekeeping.FeatureBranch, verbose bool) tea.Msg {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	logLabel := "feature update " + branches[0].Key()
	if len(branches) > 1 {
		logLabel = fmt.Sprintf("feature update (%d branches)", len(branches))
	}
	if send != nil {
		send(logActionMsg{label: logLabel})
	}

	ch := make(chan tea.Msg, 256)
	go func() {
		defer close(ch)
		var results []housekeeping.FeatureUpdateResult
		okCount := 0
		for _, b := range branches {
			res, err := eng.UpdateFeatureBranch(ctx, b.Repo, b.Name, housekeeping.FeatureUpdateOptions{
				Verbose: verbose,
				Progress: func(format string, args ...any) {
					line := fmt.Sprintf(format, args...)
					ch <- featLogMsg(line)
					if send != nil {
						send(logInfoMsg(line))
					}
				},
				ConfirmPush: func(repo, branch, sha string) bool {
					reply := make(chan bool, 1)
					if send != nil {
						send(featPushConfirmMsg{repo: repo, branch: branch, sha: sha, reply: reply})
					} else {
						return false
					}
					select {
					case ans := <-reply:
						return ans
					case <-ctx.Done():
						return false
					}
				},
			})
			if err != nil {
				results = append(results, housekeeping.FeatureUpdateResult{
					Repo:    b.Repo,
					Branch:  b.Name,
					Message: err.Error(),
					Stage:   "error",
				})
				continue
			}
			if res.OK {
				okCount++
			}
			results = append(results, res)
		}
		note := fmt.Sprintf("%d/%d pushed", okCount, len(results))
		if send != nil {
			send(logActionMsg{label: logLabel, done: true, ok: okCount == len(results), note: note})
		}
		ch <- featDoneMsg{results: results}
	}()

	first, ok := <-ch
	if !ok {
		return featDoneMsg{}
	}
	return featStreamMsg{ch: ch, inner: first}
}

func (t *featureTab) openLatestPR() tea.Cmd {
	sel := t.selectedFB()
	if sel.Name == "" {
		return nil
	}
	for i := len(t.results) - 1; i >= 0; i-- {
		if t.results[i].Repo == sel.Repo && t.results[i].Branch == sel.Name && t.results[i].PRURL != "" {
			return openURLCmd(t.results[i].PRURL)
		}
	}
	return setStatusCmd("no PR for "+sel.Key()+" yet", true)
}

func (t *featureTab) View(th Theme, width, height int) string {
	t.lastWidth = width
	t.lastViewH = height

	if t.loading && len(t.branches) == 0 {
		return paddedMessage(th, width, height, "loading feature branches…")
	}
	if t.err != "" && len(t.branches) == 0 {
		return emptyState(th, width, height, th.Err.Render("✗"), "Failed to load feature branches: "+t.err, "press r to retry")
	}
	if len(t.branches) == 0 {
		return emptyState(th, width, height, th.Dim.Render("∅"), "No "+t.deps.Cfg.FeaturePrefix+" branches found", "press r to refresh")
	}

	var top []string
	top = append(top, t.renderSummaryStrip(th, width))
	if flt := t.filter.View(th, width); flt != "" {
		top = append(top, flt)
	}

	hasLower := len(t.results) > 0 || len(t.logs) > 0
	lowerH := 0
	if hasLower && height >= 12 {
		lowerH = clampInt(height/3, 4, 10)
	}

	listTotalH := max(1, height-len(top)-lowerH)
	listBlock := t.renderBranchTable(th, width, listTotalH)

	if lowerH == 0 {
		return fitLines(strings.Join(top, "\n")+"\n"+listBlock, height)
	}

	hair := th.Hairline.Render(strings.Repeat("─", max(1, width)))
	lowerBlock := t.renderLowerPane(th, width, max(1, lowerH-1))
	return fitLines(strings.Join(top, "\n")+"\n"+listBlock+"\n"+hair+"\n"+lowerBlock, height)
}

func (t *featureTab) renderSummaryStrip(th Theme, width int) string {
	active, behind, upToDate := 0, 0, 0
	for _, b := range t.branches {
		if t.isStale(b) {
			continue
		}
		active++
		if b.UpToDate() {
			upToDate++
		} else {
			behind++
		}
	}
	left := " " + th.Summary.Render(fmt.Sprintf("%d active", active)) +
		th.Dim.Render(" · ") + th.Warn.Render(fmt.Sprintf("%d behind", behind)) +
		th.Dim.Render(" · ") + th.OK.Render(fmt.Sprintf("%d up to date", upToDate))
	if n := t.hiddenStale(); n > 0 {
		left += th.Dim.Render(fmt.Sprintf(" · %d stale hidden (s)", n))
	}
	right := th.Dim.Render("Filter: ") + th.Accent.Render(t.statusFlt.String()) + th.Dim.Render(" (f) ")

	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if lw+2+rw <= width {
		return clampLine(left+strings.Repeat(" ", width-lw-rw)+right, width)
	}
	return clampLine(left, width)
}

func (t *featureTab) renderBranchTable(th Theme, width, height int) string {
	repoW, branchW, showAge := featureColumns(width)

	headerParts := []string{
		th.HeaderCell.Render(cell("", 4)),
		th.HeaderCell.Render(cell("REPO", repoW)),
		th.HeaderCell.Render(cell("BRANCH", branchW)),
		th.HeaderCell.Render(cell("HEAD", 8)),
		th.HeaderCell.Render(cell("STATUS", 18)),
	}
	if showAge {
		headerParts = append(headerParts, th.HeaderCell.Render(cell("AGE", 7)))
	}
	header := clampLine(" "+row(headerParts...), width)

	rows := t.buildRows()
	if len(rows) == 0 {
		return fitLines(header+"\n"+emptyState(th, width, max(1, height-1), th.Dim.Render("∅"), "No matching feature branches", "press f, s, or esc to adjust filters"), height)
	}

	latest := map[string]housekeeping.FeatureUpdateResult{}
	for _, r := range t.results {
		latest[r.Repo+"/"+r.Branch] = r
	}

	selKey := t.selectedFB().Key()
	type renderedRow struct {
		text     string
		isCursor bool
	}
	var disp []renderedRow
	cursorLine := 0
	for _, r := range rows {
		if r.header {
			disp = append(disp, renderedRow{text: th.GroupHeader.Render(clampLine(" "+r.label, width))})
			continue
		}
		fb := r.fb
		isSel := fb.Key() == selKey
		if isSel {
			cursorLine = len(disp)
		}
		marker := "  "
		if isSel {
			marker = th.Cursor.Render("▸ ")
		}
		flag := "  "
		if t.marked[fb.Key()] {
			flag = th.Accent.Render("● ")
		}

		status := th.OK.Render(cell("✓ up to date", 18))
		if !fb.UpToDate() {
			status = th.Warn.Render(cell(fmt.Sprintf("↓%d ↑%d behind", fb.Behind, fb.Ahead), 18))
		}

		cells := []string{
			marker + flag,
			th.Dim.Render(cell(fb.Repo, repoW)),
			cell(fb.Name, branchW),
			th.Dim.Render(cell(housekeeping.ShortSHA(fb.Head), 8)),
			status,
		}
		if showAge {
			cells = append(cells, th.Dim.Render(cell(relativeAge(fb.LastCommit), 7)))
		}
		if resTag := resultBadge(th, latest, fb.Key()); resTag != "" {
			cells = append(cells, resTag)
		}

		line := " " + row(cells...)
		if isSel {
			line = th.ActiveRow.Render(padRight(line, width))
		} else {
			line = clampLine(line, width)
		}
		disp = append(disp, renderedRow{text: line, isCursor: isSel})
	}

	budget := max(1, height-1)
	start, end, above, below := scrollWindow(len(disp), cursorLine, budget)

	var out []string
	out = append(out, header)
	if above > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▴ %d more above", above)))
	}
	for i := start; i < end; i++ {
		out = append(out, disp[i].text)
	}
	if below > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▾ %d more below", below)))
	}
	return fitLines(strings.Join(out, "\n"), height)
}

func resultBadge(th Theme, latest map[string]housekeeping.FeatureUpdateResult, key string) string {
	res, ok := latest[key]
	if !ok {
		return ""
	}
	switch {
	case res.OK:
		return th.OK.Render("✓ pushed")
	case res.Stage == "":
		return th.Err.Render("✗ " + truncate(res.Message, 28))
	default:
		return th.Err.Render("✗ " + res.Stage + ": " + truncate(res.Message, 22))
	}
}

func featureColumns(width int) (repo, branch int, showAge bool) {
	showAge = width >= 92
	repo, branch = 24, 26
	fixed := 1 + 4 + 8 + 18 + 5 // leading + marker/flag + head + status + separators
	if showAge {
		fixed += 7 + 1
	}
	avail := width - fixed
	if avail < repo+branch {
		short := repo + branch - avail
		if d := min(short, branch-12); d > 0 {
			branch -= d
			short -= d
		}
		repo -= min(short, repo-12)
	}
	return max(12, repo), max(12, branch), showAge
}

func (t *featureTab) renderLowerPane(th Theme, width, height int) string {
	var lines []string
	if rows := featureResultRows(t.results); len(rows) > 0 {
		lines = renderResults(th, rows, width)
	} else if len(t.logs) > 0 {
		lines = append(lines, th.HeaderCell.Render(" LOG"))
		for _, ln := range t.logs {
			lines = append(lines, th.Dim.Render(clampLine("  "+ln, width)))
		}
	}
	if len(lines) == 0 {
		return fitLines("", height)
	}
	t.resultsVP.SetWidth(width)
	t.resultsVP.SetHeight(height)
	t.resultsVP.SetContentLines(lines)
	return fitLines(t.resultsVP.View(), height)
}

func featureResultRows(results []housekeeping.FeatureUpdateResult) []resultRow {
	rows := make([]resultRow, 0, len(results))
	for _, r := range results {
		rows = append(rows, resultRow{repo: r.Repo, target: r.Branch, ok: r.OK, stage: r.Stage, msg: r.Message, url: r.PRURL})
	}
	return rows
}
