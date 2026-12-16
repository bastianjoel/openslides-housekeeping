package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

const syncSplitBreakpoint = 120

type syncTab struct {
	deps Deps
	wf   workflowSnapshot

	inputs   [3]textinput.Model // 0: branch, 1: go target, 2: meta target
	focus    int                // 0..2 inputs, 3: dryRun toggle, 4: combined toggle
	insert   bool
	dryRun   bool
	combined bool

	planLoading      bool
	plan             *housekeeping.SyncPlan
	planReport       *housekeeping.BranchReport
	onDemandFeatures []housekeeping.FeatureBranch
	planErr          string

	running bool
	logs    []string
	results []housekeeping.SyncResult
	vp      viewport.Model
}

func newSyncTab(deps Deps) *syncTab {
	makeInput := func(placeholder string) textinput.Model {
		ti := textinput.New()
		ti.Prompt = ""
		ti.Placeholder = placeholder
		ti.CharLimit = 120
		return ti
	}
	vp := viewport.New()
	vp.MouseWheelEnabled = true
	return &syncTab{
		deps: deps,
		inputs: [3]textinput.Model{
			makeInput("e.g. main, feature/…"),
			makeInput("auto: lib/openslides-go / branch head"),
			makeInput("auto: majority pin"),
		},
		vp: vp,
	}
}

type (
	syncPlanMsg struct {
		plan     *housekeeping.SyncPlan
		report   *housekeeping.BranchReport
		features []housekeeping.FeatureBranch
		err      error
	}
	syncLogMsg  string
	syncDoneMsg struct {
		results []housekeeping.SyncResult
		err     error
	}
	syncStreamMsg struct {
		ch    <-chan tea.Msg
		inner tea.Msg
	}
	syncActionCancelledMsg struct{}
)

func (t *syncTab) Name() string { return "Sync" }

func (t *syncTab) InterceptsKeys() bool { return t.insert }

func (t *syncTab) ConsumesEsc() bool { return t.insert }

func (t *syncTab) SpinnerActive() bool { return t.planLoading || t.running }

func (t *syncTab) FooterBindings() []key.Binding {
	if t.insert {
		return []key.Binding{
			key.NewBinding(key.WithHelp("type/paste", "edit")),
			key.NewBinding(key.WithHelp("tab/enter", "next field")),
			key.NewBinding(key.WithHelp("esc", "done")),
		}
	}
	return []key.Binding{
		key.NewBinding(key.WithHelp("j/k", "field")),
		syncKeys.Edit,
		syncKeys.Plan,
		syncKeys.Execute,
		key.NewBinding(key.WithHelp("d", "dry-run("+onOff(t.dryRun)+")")),
		key.NewBinding(key.WithHelp("c", "combined("+onOff(t.combined)+")")),
		jumpKeys.Pins,
		jumpKeys.Features,
		globalKeys.ToggleLog,
	}
}

func (t *syncTab) HelpSections() []helpSection {
	return []helpSection{
		{
			Title: "Sync Form",
			Bindings: []key.Binding{
				key.NewBinding(key.WithHelp("j/k / tab", "move between fields & options")),
				syncKeys.Edit,
				key.NewBinding(key.WithHelp("space", "toggle focused option")),
				key.NewBinding(key.WithHelp("esc", "finish editing field")),
			},
		},
		{
			Title: "Sync Actions",
			Bindings: []key.Binding{
				syncKeys.Plan,
				syncKeys.Execute,
				syncKeys.DryRun,
				syncKeys.Combined,
				jumpKeys.Pins,
				jumpKeys.Features,
				navKeys.PageDown,
			},
		},
	}
}

func (t *syncTab) InfoLabel() string {
	switch {
	case t.running:
		return "sync running…"
	case t.planLoading:
		return "planning…"
	case t.plan != nil:
		return fmt.Sprintf("%d/%d actionable", len(t.plan.Actionable()), len(t.plan.Items))
	}
	return ""
}

func (t *syncTab) Init() tea.Cmd { return nil }

func (t *syncTab) OnEnter() tea.Cmd { return nil }

// SetBranch prefills the branch field (e.g., when jumping from Pins).
func (t *syncTab) SetBranch(branch string) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return
	}
	if t.inputs[0].Value() != branch {
		t.inputs[0].SetValue(branch)
		t.plan = nil
		t.planReport = nil
		t.onDemandFeatures = nil
		t.planErr = ""
		t.results = nil
		t.logs = nil
	}
}

func (t *syncTab) request() housekeeping.SyncRequest {
	return housekeeping.SyncRequest{
		Branch:     strings.TrimSpace(t.inputs[0].Value()),
		GoTarget:   strings.TrimSpace(t.inputs[1].Value()),
		MetaTarget: strings.TrimSpace(t.inputs[2].Value()),
		Combined:   t.combined,
	}
}

func (t *syncTab) startEdit() tea.Cmd {
	if t.focus < 0 || t.focus > 2 {
		return nil
	}
	t.insert = true
	return t.inputs[t.focus].Focus()
}

func (t *syncTab) stopEdit() {
	t.insert = false
	for i := range t.inputs {
		t.inputs[i].Blur()
	}
}

func (t *syncTab) Update(msg tea.Msg, verbose bool) (Tab, tea.Cmd) {
	switch msg := msg.(type) {
	case syncStreamMsg:
		nextCmd := streamChanCmd(msg.ch, func(m tea.Msg) tea.Msg {
			return syncStreamMsg{ch: msg.ch, inner: m}
		}, nil)
		_, innerCmd := t.Update(msg.inner, verbose)
		return t, tea.Batch(innerCmd, nextCmd)
	case syncPlanMsg:
		return t, t.handlePlanMsg(msg)
	case syncLogMsg:
		t.logs = append(t.logs, string(msg))
		t.vp.GotoBottom()
		return t, nil
	case syncDoneMsg:
		return t, t.handleDoneMsg(msg)
	case syncActionCancelledMsg:
		t.running = false
		return t, nil
	case tea.PasteMsg:
		return t, t.handlePaste(msg)
	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		t.vp, cmd = t.vp.Update(msg)
		return t, cmd
	case tea.KeyPressMsg:
		return t.handleKey(msg, verbose)
	}
	return t, nil
}

func (t *syncTab) handlePlanMsg(msg syncPlanMsg) tea.Cmd {
	t.planLoading = false
	if msg.err != nil {
		t.plan = nil
		t.planReport = nil
		t.planErr = msg.err.Error()
		return setStatusCmd("plan failed: "+msg.err.Error(), true)
	}
	t.plan = msg.plan
	t.planReport = msg.report
	if msg.features != nil {
		t.onDemandFeatures = msg.features
	}
	t.planErr = ""
	t.results = nil
	t.logs = nil
	t.vp.GotoTop()
	return setStatusCmd(fmt.Sprintf("plan for %s: %d actionable item%s of %d",
		msg.plan.Branch, len(msg.plan.Actionable()), plural(len(msg.plan.Actionable())), len(msg.plan.Items)), false)
}

func (t *syncTab) handleDoneMsg(msg syncDoneMsg) tea.Cmd {
	t.running = false
	if msg.err != nil {
		return setStatusCmd("sync failed: "+msg.err.Error(), true)
	}
	t.results = msg.results
	ok := 0
	for _, r := range msg.results {
		if r.OK {
			ok++
		}
	}
	var mutateCmd tea.Cmd
	if !t.dryRun && ok > 0 {
		mutateCmd = dataMutatedCmd(true, true, false)
	}
	return tea.Batch(
		setStatusCmd(fmt.Sprintf("sync done: %d/%d ok", ok, len(msg.results)), ok != len(msg.results)),
		mutateCmd,
	)
}

func (t *syncTab) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if t.insert && t.focus >= 0 && t.focus <= 2 {
		var cmd tea.Cmd
		t.inputs[t.focus], cmd = t.inputs[t.focus].Update(msg)
		return cmd
	}
	return nil
}

func (t *syncTab) handleKey(msg tea.KeyPressMsg, verbose bool) (Tab, tea.Cmd) {
	if t.insert {
		return t.updateInsert(msg)
	}
	if key.Matches(msg, navKeys.Down) || msg.String() == "tab" {
		t.focus = min(4, t.focus+1)
		return t, nil
	}
	if key.Matches(msg, navKeys.Up) || msg.String() == "shift+tab" {
		t.focus = max(0, t.focus-1)
		return t, nil
	}
	if cmd, handled := dispatchKey(msg, []keyAction{
		{syncKeys.Edit, t.activateFocusedField},
		{navKeys.Mark, t.toggleFocusedCheckbox},
		{syncKeys.DryRun, t.toggleDryRun},
		{syncKeys.Combined, t.toggleCombined},
		{syncKeys.Plan, t.startPlanCmd},
		{syncKeys.Execute, func() tea.Cmd { return t.requestExecute(verbose) }},
		{jumpKeys.Pins, t.jumpToPinsCmd},
		{jumpKeys.Features, t.jumpToFeaturesCmd},
	}); handled {
		return t, cmd
	}
	if key.Matches(msg, navKeys.PageDown) || key.Matches(msg, navKeys.PageUp) {
		var cmd tea.Cmd
		t.vp, cmd = t.vp.Update(msg)
		return t, cmd
	}
	return t, nil
}

func (t *syncTab) activateFocusedField() tea.Cmd {
	switch t.focus {
	case 0, 1, 2:
		return t.startEdit()
	case 3:
		return t.toggleDryRun()
	case 4:
		return t.toggleCombined()
	}
	return nil
}

func (t *syncTab) toggleFocusedCheckbox() tea.Cmd {
	if t.focus == 3 {
		return t.toggleDryRun()
	}
	if t.focus == 4 {
		return t.toggleCombined()
	}
	return nil
}

func (t *syncTab) toggleDryRun() tea.Cmd {
	t.dryRun = !t.dryRun
	return setStatusCmd("dry-run "+onOff(t.dryRun), false)
}

func (t *syncTab) toggleCombined() tea.Cmd {
	t.combined = !t.combined
	return setStatusCmd("combined go+meta PRs "+onOff(t.combined), false)
}

func (t *syncTab) jumpToPinsCmd() tea.Cmd {
	return openInPinsCmd(strings.TrimSpace(t.inputs[0].Value()))
}

func (t *syncTab) jumpToFeaturesCmd() tea.Cmd {
	b := strings.TrimSpace(t.inputs[0].Value())
	if b != "" && !strings.HasPrefix(b, t.deps.Cfg.FeaturePrefix) {
		b = ""
	}
	return openInFeaturesCmd(b)
}

func (t *syncTab) effectiveFeatures() []housekeeping.FeatureBranch {
	if t.wf.FeaturesLoaded {
		return t.wf.Features
	}
	return t.onDemandFeatures
}

func (t *syncTab) branchOpenUpdatePRs(branch string) []housekeeping.OpenUpdatePR {
	if branch == "" || len(t.wf.PRs) == 0 {
		return nil
	}
	var out []housekeeping.OpenUpdatePR
	for _, pr := range t.wf.PRs {
		if pr.Info.BaseRef != branch {
			continue
		}
		out = append(out, housekeeping.OpenUpdatePR{
			Repo:      pr.Info.Repo,
			Number:    pr.Info.Number,
			Kind:      housekeeping.PRPinKind(pr.Info.HeadRef, pr.Info.Title),
			URL:       pr.Info.URL,
			HeadOwner: pr.Info.HeadOwner,
			HeadSHA:   pr.Info.HeadSHA,
			Checks:    pr.Checks,
		})
	}
	return out
}

func (t *syncTab) orderWarnings() []string {
	branch := strings.TrimSpace(t.inputs[0].Value())
	if t.plan != nil && t.plan.Branch != "" {
		branch = t.plan.Branch
	}
	if branch == "" {
		return nil
	}
	report := t.planReport
	if report == nil {
		report = t.wf.Reports[branch]
	}
	var items []housekeeping.SyncItem
	if t.plan != nil {
		items = t.plan.Items
	}
	return housekeeping.PinOrderWarnings(t.deps.Cfg, branch, items, report, t.branchOpenUpdatePRs(branch), t.effectiveFeatures())
}

func (t *syncTab) startPlanCmd() tea.Cmd {
	if t.planLoading || t.running {
		return nil
	}
	t.planLoading = true
	req := t.request()
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	checkFeatures := !t.wf.FeaturesLoaded && strings.HasPrefix(req.Branch, t.deps.Cfg.FeaturePrefix)
	label := "plan " + req.Branch
	cmd := func() tea.Msg {
		if send != nil {
			send(logActionMsg{label: label})
		}
		fresh := ghserv.FreshCtx(ctx)
		report, err := eng.Report(fresh, req.Branch)
		var plan *housekeeping.SyncPlan
		if err == nil {
			plan, err = eng.PlanSync(fresh, req, report)
		}
		var features []housekeeping.FeatureBranch
		if err == nil && checkFeatures {
			features, _ = eng.FeatureBranchesForBranch(fresh, req.Branch)
		}
		note := ""
		if err != nil {
			note = err.Error()
		}
		if send != nil {
			send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
		}
		return syncPlanMsg{plan: plan, report: report, features: features, err: err}
	}
	return tea.Batch(setStatusCmd("planning "+req.Branch+"…", false), cmd)
}

func (t *syncTab) updateInsert(msg tea.KeyPressMsg) (Tab, tea.Cmd) {
	switch msg.String() {
	case "esc":
		t.stopEdit()
		return t, nil
	case "tab", "enter":
		t.inputs[t.focus].Blur()
		if t.focus < 2 {
			t.focus++
			return t, t.inputs[t.focus].Focus()
		}
		t.insert = false
		return t, nil
	case "shift+tab":
		t.inputs[t.focus].Blur()
		if t.focus > 0 {
			t.focus--
			return t, t.inputs[t.focus].Focus()
		}
		t.insert = false
		return t, nil
	}
	var cmd tea.Cmd
	t.inputs[t.focus], cmd = t.inputs[t.focus].Update(msg)
	return t, cmd
}

func (t *syncTab) requestExecute(verbose bool) tea.Cmd {
	if t.plan == nil {
		return setStatusCmd("create a plan first (p)", true)
	}
	if t.planLoading || t.running {
		return setStatusCmd("sync already running", true)
	}
	actionables := t.plan.Actionable()
	if len(actionables) == 0 {
		return setStatusCmd("no actionable items in plan", false)
	}
	req := t.request()
	title, body, confirmLabel := buildSyncConfirmPrompt(req.Branch, t.dryRun, len(t.plan.Items), actionables)
	if !t.dryRun {
		body = appendOrderWarnings(body, t.orderWarnings())
	}
	t.running = true
	return requestConfirmCmd(confirmRequest{
		Title:        title,
		Body:         body,
		ConfirmLabel: confirmLabel,
		Destructive:  !t.dryRun,
		OnConfirm:    t.executeSyncCmd(t.plan, req.Branch, t.dryRun, verbose),
		OnCancel:     func() tea.Msg { return syncActionCancelledMsg{} },
	})
}

func buildSyncConfirmPrompt(branch string, dry bool, totalItems int, actionables []housekeeping.SyncItem) (title, body, confirmLabel string) {
	verb, confirmLabel := "Execute sync", "Execute"
	if dry {
		verb, confirmLabel = "Dry-run sync", "Run Dry-Run"
	}
	title = fmt.Sprintf("%s branch %s (%d actionable of %d items)?",
		verb, branch, len(actionables), totalItems)
	if len(actionables) <= 1 {
		return title, "", confirmLabel
	}
	items := make([]string, 0, len(actionables))
	for _, item := range actionables {
		items = append(items, fmt.Sprintf("%s — %s via %s", item.Repo, item.Kind, item.HeadBranch))
	}
	lines := bulletLines(title, items, 10)
	return lines[0], strings.Join(lines[1:], "\n"), confirmLabel
}

func (t *syncTab) executeSyncCmd(plan *housekeeping.SyncPlan, branch string, dry, verbose bool) tea.Cmd {
	eng := t.deps.Eng
	ctx := t.deps.ctx()
	send := t.deps.Send
	logLabel := "sync " + branch
	if dry {
		logLabel += " (dry-run)"
	}
	return func() tea.Msg {
		ch := make(chan tea.Msg, 256)
		go func() {
			defer close(ch)
			if send != nil {
				send(logActionMsg{label: logLabel})
			}
			results, err := eng.ExecuteSync(ctx, plan, housekeeping.SyncOptions{
				DryRun:  dry,
				Verbose: verbose,
				Progress: func(format string, args ...any) {
					line := fmt.Sprintf(format, args...)
					ch <- syncLogMsg(line)
					if send != nil {
						send(logInfoMsg(line))
					}
				},
			})
			if send != nil {
				send(logActionMsg{label: logLabel, done: true, ok: err == nil, note: syncOutcomeNote(results, err)})
			}
			ch <- syncDoneMsg{results: results, err: err}
		}()
		first, ok := <-ch
		if !ok {
			return syncDoneMsg{}
		}
		return syncStreamMsg{ch: ch, inner: first}
	}
}

func syncOutcomeNote(results []housekeeping.SyncResult, err error) string {
	if err != nil {
		return err.Error()
	}
	doneCount := 0
	for _, r := range results {
		if r.OK {
			doneCount++
		}
	}
	return fmt.Sprintf("%d/%d ok", doneCount, len(results))
}

func (t *syncTab) View(th Theme, width, height int) string {
	if width >= syncSplitBreakpoint {
		formW := 48
		rightW := max(30, width-formW-2)
		left := t.renderForm(th, formW, height)
		right := t.renderOutputPane(th, rightW, height)
		sepLine := th.Hairline.Render("│ ")
		sep := strings.Repeat(sepLine+"\n", max(0, height-1)) + sepLine
		return fitLines(lipgloss.JoinHorizontal(lipgloss.Top, left, sep, right), height)
	}

	form := t.renderForm(th, width, 0)
	formLines := strings.Split(form, "\n")
	hair := th.Hairline.Render(strings.Repeat("─", max(1, width)))
	used := len(formLines) + 1
	outH := max(1, height-used)
	right := t.renderOutputPane(th, width, outH)
	return fitLines(form+"\n"+hair+"\n"+right, height)
}

func (t *syncTab) renderForm(th Theme, width, maxHeight int) string {
	tiStyles := textinput.DefaultStyles(th.IsDark)
	tiStyles.Focused.Text = th.Accent
	tiStyles.Focused.Placeholder = th.Dim
	tiStyles.Blurred.Placeholder = th.Dim

	labels := [3]string{"Branch", "Go target", "Meta target"}
	inputW := clampInt(width-18, 12, 46)

	var lines []string
	lines = append(lines, th.HeaderCell.Render(" SYNC CONFIGURATION"))
	for i := range 3 {
		t.inputs[i].SetStyles(tiStyles)
		t.inputs[i].SetWidth(inputW)
		marker := "  "
		labelStyle := th.Dim
		if i == t.focus {
			marker = th.Cursor.Render("▸ ")
			labelStyle = th.Accent.Bold(true)
		}
		fieldView := t.inputs[i].View()
		line := " " + marker + labelStyle.Render(cell(labels[i], 12)) + " " + fieldView
		if i == t.focus && !t.insert {
			line = th.ActiveRow.Render(padRight(line, width))
		} else {
			line = clampLine(line, width)
		}
		lines = append(lines, line)
	}

	renderToggle := func(idx int, label, hotkey string, on bool) string {
		marker := "  "
		if t.focus == idx {
			marker = th.Cursor.Render("▸ ")
		}
		box := th.Dim.Render("[ ]")
		if on {
			box = th.OK.Bold(true).Render("[✓]")
		}
		line := " " + marker + box + " " + label + " " + th.Dim.Render("("+hotkey+")")
		if t.focus == idx {
			return th.ActiveRow.Render(padRight(line, width))
		}
		return clampLine(line, width)
	}

	lines = append(lines,
		renderToggle(3, "Dry-run (plan without pushing)", "d", t.dryRun),
		renderToggle(4, "Combined go+meta PRs", "c", t.combined),
		th.Dim.Render(clampLine("   empty targets resolve automatically · p: plan · x: execute", width)),
	)

	out := strings.Join(lines, "\n")
	if maxHeight > 0 {
		return fitLines(out, maxHeight)
	}
	return out
}

func (t *syncTab) renderOutputPane(th Theme, width, height int) string {
	var guidance string
	if t.plan != nil {
		var glines []string
		for _, w := range t.orderWarnings() {
			if gl := renderGuidanceLine(th, housekeeping.HintUpdateFeature, w, width); gl != "" {
				glines = append(glines, gl)
			}
		}
		guidance = strings.Join(glines, "\n")
	} else if branch := strings.TrimSpace(t.inputs[0].Value()); branch != "" {
		hint := housekeeping.BranchWorkflowHint(t.deps.Cfg, branch, t.wf.Reports[branch], t.branchOpenUpdatePRs(branch), t.effectiveFeatures())
		if hint.Kind == housekeeping.HintUpdateFeature || hint.Kind == housekeeping.HintGoMetaFirst {
			guidance = renderGuidanceLine(th, hint.Kind, hint.Text, width)
		}
	}

	planLines := t.renderPlanLines(th, width)
	planLines = t.appendExecutionOutput(planLines, th, width)

	if len(planLines) == 0 {
		if guidance != "" && height >= 4 {
			body := emptyState(th, width, max(1, height-2), th.Dim.Render("⇄"), "Enter a branch and press p to compute a sync plan", "or jump from Pins with S")
			return fitLines(guidance+"\n\n"+body, height)
		}
		return emptyState(th, width, height, th.Dim.Render("⇄"), "Enter a branch and press p to compute a sync plan", "or jump from Pins with S")
	}

	var lines []string
	if guidance != "" {
		lines = append(lines, strings.Split(guidance, "\n")...)
	}
	lines = append(lines, planLines...)

	t.vp.SetWidth(width)
	t.vp.SetHeight(height)
	t.vp.SetContentLines(lines)
	return fitLines(t.vp.View(), height)
}

func (t *syncTab) renderPlanLines(th Theme, width int) []string {
	switch {
	case t.planLoading:
		return []string{th.Warn.Render(" ◐ computing sync plan…")}
	case t.planErr != "":
		lines := []string{th.Err.Bold(true).Render(" ✗ Plan error")}
		for wl := range strings.SplitSeq(wrapText("   "+t.planErr, max(16, width-2)), "\n") {
			lines = append(lines, th.Err.Render(wl))
		}
		return lines
	case t.plan != nil:
		return renderSyncPlanLines(th, t.plan, width)
	default:
		return nil
	}
}

func renderSyncPlanLines(th Theme, plan *housekeeping.SyncPlan, width int) []string {
	header := fmt.Sprintf(" PLAN · %s (%d actionable of %d)", plan.Branch, len(plan.Actionable()), len(plan.Items))
	lines := []string{th.HeaderCell.Render(clampLine(header, width))}
	if len(plan.Items) == 0 {
		return append(lines, th.OK.Render("   ✓ everything is aligned, nothing to do"))
	}
	repoW := clampInt(width-48, 16, 26)
	for _, item := range plan.Items {
		lines = append(lines, formatSyncPlanItem(th, item, repoW, width))
	}
	return lines
}

func formatSyncPlanItem(th Theme, item housekeeping.SyncItem, repoW, width int) string {
	icon := th.Dim.Render("=")
	switch item.Action {
	case housekeeping.ActionCreatePR:
		icon = th.Accent.Render("→")
	case housekeeping.ActionUpdatePR:
		icon = th.Accent.Render("↻")
	}
	var detail string
	switch {
	case item.Action == housekeeping.ActionSkip:
		detail = th.Dim.Render(string(item.Kind) + " · " + item.SkipReason)
	case item.Kind == housekeeping.PinGoMeta:
		detail = fmt.Sprintf("go %s→%s · meta %s→%s (%s)",
			short7(item.Current), short7(item.Target),
			short7(item.MetaCurrent), short7(item.MetaTarget),
			item.HeadBranch)
	default:
		detail = fmt.Sprintf("%s %s → %s (%s)",
			string(item.Kind), short7(item.Current), short7(item.Target), item.HeadBranch)
	}
	return clampLine("   "+icon+" "+cell(item.Repo, repoW)+" "+detail, width)
}

func (t *syncTab) appendExecutionOutput(lines []string, th Theme, width int) []string {
	if rows := syncResultRows(t.results); len(rows) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		return append(lines, renderResults(th, rows, width)...)
	}
	if len(t.logs) == 0 {
		return lines
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	lines = append(lines, th.HeaderCell.Render(" LOG"))
	for _, ln := range t.logs {
		lines = append(lines, th.Dim.Render(clampLine("   "+ln, width)))
	}
	return lines
}

func short7(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func syncResultRows(results []housekeeping.SyncResult) []resultRow {
	rows := make([]resultRow, 0, len(results))
	for _, r := range results {
		rows = append(rows, resultRow{target: r.Item.Repo, ok: r.OK, msg: r.Message, url: r.PRURL})
	}
	return rows
}
