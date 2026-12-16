package tui

import (
	"context"
	"fmt"
	"slices"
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
	wf        workflowSnapshot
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
		jumpKeys.Pins,
		jumpKeys.Sync,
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
				jumpKeys.Pins,
				jumpKeys.Sync,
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

// FilterBranch locks the filter to branch (or clears it when empty) and
// reveals stale entries if every match for that branch is stale.
func (t *featureTab) FilterBranch(branch string) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		t.filter.Clear()
		t.ensureValidCursor()
		return
	}
	t.filter.SetQuery(branch)
	hasActive, hasStale := false, false
	for _, b := range t.branches {
		if b.Name == branch || strings.Contains(strings.ToLower(b.Name), strings.ToLower(branch)) {
			if t.isStale(b) {
				hasStale = true
			} else {
				hasActive = true
			}
		}
	}
	if !hasActive && hasStale {
		t.showStale = true
	}
	t.ensureValidCursor()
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
	idx := slices.IndexFunc(rows, func(r featRow) bool {
		return !r.header && r.fb.Key() == t.cursor
	})
	if idx < 0 {
		t.ensureValidCursor()
		return
	}
	t.cursor = rows[stepNonHeader(rows, idx, delta)].fb.Key()
}

func stepNonHeader(rows []featRow, idx, delta int) int {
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
	return lastValid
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
	for _, r := range slices.Backward(rows) {
		if !r.header {
			t.cursor = r.fb.Key()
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
	housekeeping.SortFeatureBranches(t.deps.Cfg, out)
	return out
}

func (t *featureTab) markedBranches() []housekeeping.FeatureBranch {
	var out []housekeeping.FeatureBranch
	for _, r := range t.buildRows() {
		if !r.header && t.marked[r.fb.Key()] {
			out = append(out, r.fb)
		}
	}
	housekeeping.SortFeatureBranches(t.deps.Cfg, out)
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
		return t, t.handleBranchesMsg(msg)
	case featLogMsg:
		t.logs = append(t.logs, string(msg))
		t.resultsVP.GotoBottom()
		return t, nil
	case featDoneMsg:
		return t, t.handleDoneMsg(msg)
	case featPushConfirmMsg:
		return t, t.confirmFeaturePushCmd(msg)
	case featActionCancelledMsg:
		t.running = false
		return t, nil
	case tea.PasteMsg:
		return t, t.handlePaste(msg)
	case tea.MouseWheelMsg:
		t.handleWheel(msg)
		return t, nil
	case tea.KeyPressMsg:
		return t.handleKey(msg, verbose)
	}
	return t, nil
}

func (t *featureTab) handleBranchesMsg(msg featBranchesMsg) tea.Cmd {
	t.loading = false
	if msg.err != nil {
		t.err = msg.err.Error()
		return setStatusCmd("feature branch load failed: "+msg.err.Error(), true)
	}
	t.err = ""
	t.branches = msg.branches
	t.updated = time.Now()
	t.ensureValidCursor()
	return nil
}

func (t *featureTab) handleDoneMsg(msg featDoneMsg) tea.Cmd {
	t.running = false
	t.results = msg.results
	t.marked = map[string]bool{}
	ok := 0
	for _, r := range msg.results {
		if r.OK {
			ok++
		}
	}
	var cmds []tea.Cmd
	cmds = append(cmds, setStatusCmd(fmt.Sprintf("feature update done: %d/%d pushed", ok, len(msg.results)), ok != len(msg.results)))
	if ok > 0 {
		cmds = append(cmds, dataMutatedCmd(true, true, false))
	}
	if t.deps.Eng != nil {
		t.loading = true
		cmds = append(cmds, t.loadFeatureBranchesCmd())
	}
	return tea.Batch(cmds...)
}

func (t *featureTab) confirmFeaturePushCmd(msg featPushConfirmMsg) tea.Cmd {
	reply := msg.reply
	return requestConfirmCmd(confirmRequest{
		Title: fmt.Sprintf("Push merge commit %s to %s/%s/%s?",
			housekeeping.ShortSHA(msg.sha), t.deps.Cfg.Org, msg.repo, msg.branch),
		Body:         "CI checks passed on the fork PR. Confirming pushes fast-forward to the org branch.",
		ConfirmLabel: "Push",
		Destructive:  true,
		OnConfirm:    func() tea.Msg { reply <- true; return nil },
		OnCancel:     func() tea.Msg { reply <- false; return nil },
	})
}

func (t *featureTab) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if !t.filter.Active() {
		return nil
	}
	var cmd tea.Cmd
	t.filter, cmd = t.filter.Update(msg)
	t.ensureValidCursor()
	return cmd
}

func (t *featureTab) handleWheel(msg tea.MouseWheelMsg) {
	switch msg.Mouse().Button {
	case tea.MouseWheelUp:
		t.moveCursor(-1)
	case tea.MouseWheelDown:
		t.moveCursor(1)
	}
}

func (t *featureTab) handleKey(msg tea.KeyPressMsg, verbose bool) (Tab, tea.Cmd) {
	if t.filter.Active() {
		var cmd tea.Cmd
		t.filter, cmd = t.filter.Update(msg)
		t.ensureValidCursor()
		return t, cmd
	}
	if cmd, handled := t.handleNavKey(msg); handled {
		return t, cmd
	}
	return t, t.handleActionKey(msg, verbose)
}

func (t *featureTab) handleNavKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	return dispatchKey(msg, []keyAction{
		{navKeys.Back, func() tea.Cmd {
			if t.filter.HasQuery() {
				t.filter.Clear()
				t.ensureValidCursor()
			}
			return nil
		}},
		{navKeys.Filter, t.filter.Start},
		{navKeys.CycleFilter, func() tea.Cmd {
			t.statusFlt = (t.statusFlt + 1) % 2
			t.ensureValidCursor()
			return setStatusCmd("feature filter: "+t.statusFlt.String(), false)
		}},
		{navKeys.Down, func() tea.Cmd { t.moveCursor(1); return nil }},
		{navKeys.Up, func() tea.Cmd { t.moveCursor(-1); return nil }},
		{navKeys.Top, func() tea.Cmd { t.jumpCursor(true); return nil }},
		{navKeys.Bottom, func() tea.Cmd { t.jumpCursor(false); return nil }},
		{navKeys.PageDown, func() tea.Cmd { t.moveCursor(max(1, t.lastViewH/2)); return nil }},
		{navKeys.PageUp, func() tea.Cmd { t.moveCursor(-max(1, t.lastViewH/2)); return nil }},
	})
}

func (t *featureTab) handleActionKey(msg tea.KeyPressMsg, verbose bool) tea.Cmd {
	cmd, _ := dispatchKey(msg, []keyAction{
		{navKeys.Mark, func() tea.Cmd { t.toggleCurrentMark(); return nil }},
		{navKeys.ClearMarks, t.clearMarksCmd},
		{navKeys.Refresh, t.refreshCmd},
		{featureKeys.Update, func() tea.Cmd { return t.requestUpdate(t.updateTargets(), verbose) }},
		{featureKeys.UpdateAll, func() tea.Cmd { return t.requestUpdate(t.behindBranches(), verbose) }},
		{jumpKeys.Pins, t.jumpToPinsCmd},
		{jumpKeys.Sync, t.jumpToSyncCmd},
		{featureKeys.ToggleStale, t.toggleStaleBranches},
		{navKeys.OpenBrowser, t.openLatestPR},
	})
	return cmd
}

func (t *featureTab) jumpToPinsCmd() tea.Cmd {
	if sel := t.selectedFB(); sel.Name != "" {
		return openInPinsCmd(sel.Name)
	}
	return openInPinsCmd("")
}

func (t *featureTab) jumpToSyncCmd() tea.Cmd {
	if sel := t.selectedFB(); sel.Name != "" {
		return openInSyncCmd(sel.Name)
	}
	return nil
}

func (t *featureTab) clearMarksCmd() tea.Cmd {
	if len(t.marked) > 0 {
		t.marked = map[string]bool{}
		return setStatusCmd("selection cleared", false)
	}
	return nil
}

func (t *featureTab) refreshCmd() tea.Cmd {
	if t.loading || t.running {
		return nil
	}
	t.loading = true
	return t.loadFeatureBranchesCmd()
}

func (t *featureTab) toggleCurrentMark() {
	sel := t.selectedFB()
	if sel.Name == "" {
		return
	}
	k := sel.Key()
	if t.marked[k] {
		delete(t.marked, k)
	} else {
		t.marked[k] = true
	}
}

func (t *featureTab) updateTargets() []housekeeping.FeatureBranch {
	targets := t.markedBranches()
	if len(targets) == 0 {
		if sel := t.selectedFB(); sel.Name != "" {
			return []housekeeping.FeatureBranch{sel}
		}
	}
	return targets
}

func (t *featureTab) toggleStaleBranches() tea.Cmd {
	t.showStale = !t.showStale
	t.ensureValidCursor()
	if n := t.hiddenStale(); n > 0 {
		return setStatusCmd(fmt.Sprintf("stale: %d hidden — s to show", n), false)
	}
	return setStatusCmd("showing stale branches", false)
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

	upstream := housekeeping.UpstreamBehindForUpdate(t.deps.Cfg, branches, t.branches)
	if len(upstream) > 0 {
		warn := fmt.Sprintf("Upstream repo%s on the same branch still behind main (%s) — recommended order is meta → go → services → OpenSlides.",
			plural(len(upstream)), housekeeping.FormatBehindRepos(upstream, 3))
		body = appendOrderWarnings(body, []string{warn})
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
		Destructive:  len(upstream) > 0,
		OnConfirm:    func() tea.Msg { return t.startUpdate(branches, verbose) },
		OnCancel:     func() tea.Msg { return featActionCancelledMsg{} },
	})
}

func (t *featureTab) startUpdate(branches []housekeeping.FeatureBranch, verbose bool) tea.Msg {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	logLabel := featureUpdateLogLabel(branches)
	if send != nil {
		send(logActionMsg{label: logLabel})
	}

	ch := make(chan tea.Msg, 256)
	go runFeatureUpdates(ctx, eng, send, branches, verbose, logLabel, ch)

	first, ok := <-ch
	if !ok {
		return featDoneMsg{}
	}
	return featStreamMsg{ch: ch, inner: first}
}

func featureUpdateLogLabel(branches []housekeeping.FeatureBranch) string {
	if len(branches) > 1 {
		return fmt.Sprintf("feature update (%d branches)", len(branches))
	}
	return "feature update " + branches[0].Key()
}

func runFeatureUpdates(ctx context.Context, eng *housekeeping.Engine, send func(tea.Msg), branches []housekeeping.FeatureBranch, verbose bool, logLabel string, ch chan<- tea.Msg) {
	defer close(ch)
	var results []housekeeping.FeatureUpdateResult
	okCount := 0
	for _, b := range branches {
		res := runSingleFeatureUpdate(ctx, eng, send, b, verbose, ch)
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
}

func runSingleFeatureUpdate(ctx context.Context, eng *housekeeping.Engine, send func(tea.Msg), b housekeeping.FeatureBranch, verbose bool, ch chan<- tea.Msg) housekeeping.FeatureUpdateResult {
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
			return askFeaturePushConfirm(ctx, send, repo, branch, sha)
		},
	})
	if err != nil {
		res.Message = err.Error()
		if res.Stage == "" {
			res.Stage = "error"
		}
	}
	return res
}

func askFeaturePushConfirm(ctx context.Context, send func(tea.Msg), repo, branch, sha string) bool {
	if send == nil {
		return false
	}
	reply := make(chan bool, 1)
	send(featPushConfirmMsg{repo: repo, branch: branch, sha: sha, reply: reply})
	select {
	case ans := <-reply:
		return ans
	case <-ctx.Done():
		return false
	}
}

func (t *featureTab) openLatestPR() tea.Cmd {
	sel := t.selectedFB()
	if sel.Name == "" {
		return nil
	}
	for _, r := range slices.Backward(t.results) {
		if r.Repo == sel.Repo && r.Branch == sel.Name && r.PRURL != "" {
			return openURLCmd(r.PRURL)
		}
	}
	return setStatusCmd("no PR for "+sel.Key()+" yet", true)
}

func (t *featureTab) View(th Theme, width, height int) string {
	t.lastWidth = width
	t.lastViewH = height

	if placeholder, empty := t.emptyPlaceholder(th, width, height); empty {
		return placeholder
	}

	var top []string
	top = append(top, t.renderSummaryStrip(th, width))
	if flt := t.filter.View(th, width); flt != "" {
		top = append(top, flt)
	}
	if height >= 12 {
		if guide := t.renderGuidanceBanner(th, width); guide != "" {
			top = append(top, guide)
		}
	}

	lowerH := 0
	if (len(t.results) > 0 || len(t.logs) > 0) && height >= 12 {
		lowerH = clampInt(height/3, 4, 10)
	}

	listBlock := t.renderBranchTable(th, width, max(1, height-len(top)-lowerH))
	if lowerH == 0 {
		return fitLines(strings.Join(top, "\n")+"\n"+listBlock, height)
	}

	hair := th.Hairline.Render(strings.Repeat("─", max(1, width)))
	lowerBlock := t.renderLowerPane(th, width, max(1, lowerH-1))
	return fitLines(strings.Join(top, "\n")+"\n"+listBlock+"\n"+hair+"\n"+lowerBlock, height)
}

func (t *featureTab) emptyPlaceholder(th Theme, width, height int) (string, bool) {
	switch {
	case t.loading && len(t.branches) == 0:
		return paddedMessage(th, width, height, "loading feature branches…"), true
	case t.err != "" && len(t.branches) == 0:
		return emptyState(th, width, height, th.Err.Render("✗"), "Failed to load feature branches: "+t.err, "press r to retry"), true
	case len(t.branches) == 0:
		return emptyState(th, width, height, th.Dim.Render("∅"), "No "+t.deps.Cfg.FeaturePrefix+" branches found", "press r to refresh"), true
	default:
		return "", false
	}
}

func (t *featureTab) renderGuidanceBanner(th Theme, width int) string {
	sel := t.selectedFB()
	if sel.Name != "" {
		if len(housekeeping.FeatureBehindForBranch(t.deps.Cfg, sel.Name, t.branches)) == 0 {
			if r := t.wf.Reports[sel.Name]; r != nil && !r.OK() {
				return renderGuidanceLine(th, housekeeping.HintCreatePRs,
					sel.Name+" is up to date with main — press P for Pins or S for Sync", width)
			}
			for _, pr := range t.wf.PRs {
				if pr.Info.BaseRef == sel.Name {
					return renderGuidanceLine(th, housekeeping.HintMergePRs,
						sel.Name+" is up to date with main — open update PRs waiting in PRs (1) / Pins (P)", width)
				}
			}
		}
		if !sel.UpToDate() {
			if up := housekeeping.UpstreamBehindForUpdate(t.deps.Cfg, []housekeeping.FeatureBranch{sel}, t.branches); len(up) > 0 {
				return renderGuidanceLine(th, housekeeping.HintUpdateFeature,
					fmt.Sprintf("Order: update %s on %s before %s", housekeeping.FormatBehindRepos(up, 2), sel.Name, sel.Repo), width)
			}
		}
	}
	for _, b := range t.branches {
		if !b.UpToDate() && !t.isStale(b) {
			return renderGuidanceLine(th, housekeeping.HintNone,
				"Order: 1. merge main (meta → go → services → OpenSlides)  2. pin in Pins (P) / Sync (S)", width)
		}
	}
	return ""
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
	header := featureTableHeader(th, width, repoW, branchW, showAge)

	rows := t.buildRows()
	if len(rows) == 0 {
		return fitLines(header+"\n"+emptyState(th, width, max(1, height-1), th.Dim.Render("∅"), "No matching feature branches", "press f, s, or esc to adjust filters"), height)
	}

	latest := make(map[string]housekeeping.FeatureUpdateResult, len(t.results))
	for _, r := range t.results {
		latest[r.Repo+"/"+r.Branch] = r
	}

	selKey := t.selectedFB().Key()
	disp := make([]string, 0, len(rows))
	cursorLine := 0
	for _, r := range rows {
		if r.header {
			disp = append(disp, th.GroupHeader.Render(clampLine(" "+r.label, width)))
			continue
		}
		isSel := r.fb.Key() == selKey
		if isSel {
			cursorLine = len(disp)
		}
		disp = append(disp, t.renderFeatureRow(th, r.fb, isSel, latest, repoW, branchW, width, showAge))
	}

	budget := max(1, height-1)
	start, end, above, below := scrollWindow(len(disp), cursorLine, budget)
	var out []string
	out = append(out, header)
	if above > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▴ %d more above", above)))
	}
	out = append(out, disp[start:end]...)
	if below > 0 {
		out = append(out, th.Dim.Render(fmt.Sprintf("  ▾ %d more below", below)))
	}
	return fitLines(strings.Join(out, "\n"), height)
}

func featureTableHeader(th Theme, width, repoW, branchW int, showAge bool) string {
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
	return clampLine(" "+row(headerParts...), width)
}

func (t *featureTab) renderFeatureRow(th Theme, fb housekeeping.FeatureBranch, isSel bool, latest map[string]housekeeping.FeatureUpdateResult, repoW, branchW, width int, showAge bool) string {
	marker, flag := "  ", "  "
	if isSel {
		marker = th.Cursor.Render("▸ ")
	}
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
	} else if width >= 110 && !fb.UpToDate() {
		if up := housekeeping.UpstreamBehindForUpdate(t.deps.Cfg, []housekeeping.FeatureBranch{fb}, t.branches); len(up) > 0 {
			cells = append(cells, th.Dim.Render("after "+up[0].Repo))
		}
	}
	line := " " + row(cells...)
	if isSel {
		return th.ActiveRow.Render(padRight(line, width))
	}
	return clampLine(line, width)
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
