package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type syncTab struct {
	ui *UI

	branchInput string
	goInput     string
	metaInput   string
	focus       int // 0: branch, 1: go target, 2: meta target
	insert      bool
	dryRun      bool
	combined    bool // one PR per repo updating go + meta together

	planLoading bool
	plan        *housekeeping.SyncPlan
	planErr     string

	running bool
	logs    []string
	results []housekeeping.SyncResult
}

func newSyncTab(ui *UI) *syncTab {
	return &syncTab{ui: ui}
}

type syncPlanMsg struct {
	plan *housekeeping.SyncPlan
	err  error
}

type syncLogMsg string

type syncDoneMsg struct {
	results []housekeeping.SyncResult
	err     error
}

func (t *syncTab) Name() string { return "Sync" }

func (t *syncTab) Help() string {
	if t.insert {
		return "type: edit · tab/enter: next field · esc: done"
	}
	return "i: edit · j/k: field · p: plan · x: execute · d: dry-run(" + onOff(t.dryRun) + ") · c: combined(" + onOff(t.combined) + ") · v: log(" + onOff(t.ui.Log.open) + ")"
}

func (t *syncTab) InterceptsKeys() bool { return t.insert }

func (t *syncTab) ConsumesEsc() bool { return false }

func (t *syncTab) InfoLabel() string {
	switch {
	case t.running:
		return "sync running…"
	case t.planLoading:
		return "planning…"
	}
	return ""
}

func (t *syncTab) SpinnerActive() bool { return t.planLoading || t.running }

func (t *syncTab) Init() tea.Cmd { return nil }

func (t *syncTab) OnEnter() tea.Cmd { return nil }

// SetBranch prefills the branch field (used when switching from Pins).
func (t *syncTab) SetBranch(branch string) {
	if branch != "" {
		t.branchInput = branch
	}
}

func (t *syncTab) request() housekeeping.SyncRequest {
	return housekeeping.SyncRequest{
		Branch:     strings.TrimSpace(t.branchInput),
		GoTarget:   strings.TrimSpace(t.goInput),
		MetaTarget: strings.TrimSpace(t.metaInput),
		Combined:   t.combined,
	}
}

func (t *syncTab) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case syncPlanMsg:
		t.planLoading = false
		if msg.err != nil {
			t.plan = nil
			t.planErr = msg.err.Error()
			t.ui.SetStatus("plan failed: "+msg.err.Error(), true)
			return nil, nil
		}
		t.plan = msg.plan
		t.planErr = ""
		t.results = nil
		t.logs = nil
		t.ui.SetStatus(fmt.Sprintf("plan for %s: %d actionable item%s of %d",
			msg.plan.Branch, len(msg.plan.Actionable()), plural(len(msg.plan.Actionable())), len(msg.plan.Items)), false)
		return nil, nil

	case syncLogMsg:
		t.logs = append(t.logs, string(msg))
		return nil, nil

	case syncDoneMsg:
		t.running = false
		if msg.err != nil {
			t.ui.SetStatus("sync failed: "+msg.err.Error(), true)
			return nil, nil
		}
		t.results = msg.results
		ok := 0
		for _, r := range msg.results {
			if r.OK {
				ok++
			}
		}
		t.ui.SetStatus(fmt.Sprintf("sync done: %d/%d ok", ok, len(msg.results)), false)
		return nil, nil

	case tea.KeyPressMsg:
		if t.insert {
			return t.updateInsert(msg)
		}
		switch msg.String() {
		case "j", "down", "tab":
			if t.focus < 2 {
				t.focus++
			}
			return nil, nil
		case "k", "up", "shift+tab":
			if t.focus > 0 {
				t.focus--
			}
			return nil, nil
		case "i", "enter":
			t.insert = true
			return nil, nil
		case "d":
			t.dryRun = !t.dryRun
			t.ui.SetStatus("dry-run "+onOff(t.dryRun), false)
			return nil, nil
		case "c":
			t.combined = !t.combined
			t.ui.SetStatus("combined go+meta PRs "+onOff(t.combined), false)
			return nil, nil
		case "p":
			if t.planLoading || t.running {
				return nil, nil // a plan or a run is already in flight
			}
			t.planLoading = true
			req := t.request()
			eng := t.ui.Eng
			label := "plan " + req.Branch
			t.ui.SetStatus("planning "+req.Branch+"…", false)
			return nil, func() tea.Msg {
				t.ui.Send(logActionMsg{label: label})
				// Fresh: the plan drives PR creation and must see the
				// current pins, not the cached ones.
				plan, err := eng.PlanSync(ghserv.FreshCtx(context.Background()), req, nil)
				note := ""
				if err != nil {
					note = err.Error()
				}
				t.ui.Send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
				return syncPlanMsg{plan: plan, err: err}
			}
		case "x":
			t.requestExecute()
			return nil, nil
		}
	}
	return nil, nil
}

func (t *syncTab) requestExecute() {
	if t.plan == nil {
		t.ui.SetStatus("create a plan first (p)", true)
		return
	}
	if t.planLoading || t.running {
		// A sync is already running: never start a second one.
		t.ui.SetStatus("sync already running", true)
		return
	}
	req := t.request()
	plan := t.plan
	eng := t.ui.Eng
	dry := t.dryRun
	// Snapshot the flag: the event loop toggles it (v) while the run is
	// in flight, the worker goroutine must not read shared state.
	verbose := t.ui.Cfg.Verbose
	actionables := plan.Actionable()
	logLabel := "sync " + req.Branch
	if dry {
		logLabel += " (dry-run)"
	}
	confirm := fmt.Sprintf("%s branch %s (%d actionable of %d items, dry-run=%s)?",
		map[bool]string{true: "Dry-run sync", false: "Execute sync"}[dry],
		req.Branch, len(actionables), len(plan.Items), onOff(dry))
	if len(actionables) > 1 {
		// Several repos are in play: list them so the confirmation
		// says what it touches, not just how much.
		items := make([]string, 0, len(actionables))
		for _, item := range actionables {
			items = append(items, fmt.Sprintf("%s — %s via %s", item.Repo, item.Kind, item.HeadBranch))
		}
		confirm = strings.Join(bulletLines(confirm, items, 10), "\n")
	}
	// The flag goes up before the confirmation: while the dialog is open no
	// second run can start, and declining takes the flag back down.
	t.running = true
	t.ui.Confirm(
		confirm,
		func() tea.Msg {
			t.ui.Send(logActionMsg{label: logLabel})
			logs := make(chan string, 256)
			go func() {
				results, err := eng.ExecuteSync(context.Background(), plan, housekeeping.SyncOptions{
					DryRun:  dry,
					Verbose: verbose,
					Progress: func(format string, args ...any) {
						logs <- fmt.Sprintf(format, args...)
					},
				})
				close(logs)
				note := ""
				ok := err == nil
				if err != nil {
					note = err.Error()
				} else {
					doneCount := 0
					for _, r := range results {
						if r.OK {
							doneCount++
						}
					}
					note = fmt.Sprintf("%d/%d ok", doneCount, len(results))
				}
				t.ui.Send(logActionMsg{label: logLabel, done: true, ok: ok, note: note})
				t.ui.Send(syncDoneMsg{results: results, err: err})
			}()
			// Pump the log channel as a one-shot command stream: each read
			// schedules itself, so logs arrive incrementally without blocking.
			var pump func() tea.Msg
			pump = func() tea.Msg {
				line, ok := <-logs
				if !ok {
					return nil
				}
				t.ui.Send(syncLogMsg(line))
				t.ui.Send(logInfoMsg(line))
				return pump()
			}
			return pump()
		},
		func() { t.running = false },
	)
}

func (t *syncTab) updateInsert(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "esc":
		t.insert = false
		return nil, nil
	case "tab", "enter":
		if t.focus < 2 {
			t.focus++
		} else {
			t.insert = false
		}
		return nil, nil
	case "backspace":
		t.mutateFocused(func(s string) string {
			r := []rune(s)
			if len(r) > 0 {
				r = r[:len(r)-1]
			}
			return string(r)
		})
		return nil, nil
	default:
		if key.Text != "" {
			ch := key.Text
			t.mutateFocused(func(s string) string { return s + ch })
		}
		return nil, nil
	}
}

func (t *syncTab) mutateFocused(fn func(string) string) {
	switch t.focus {
	case 0:
		t.branchInput = fn(t.branchInput)
	case 1:
		t.goInput = fn(t.goInput)
	case 2:
		t.metaInput = fn(t.metaInput)
	}
}

func (t *syncTab) View(width, height int) string {
	var b strings.Builder

	// Form.
	fields := []struct {
		label string
		value string
	}{
		{"branch", t.branchInput},
		{"go target", t.goInput},
		{"meta target", t.metaInput},
	}
	for i, f := range fields {
		marker := "  "
		if i == t.focus {
			marker = styleCursor.Render("▸ ")
		}
		label := styleDim.Render(cell(f.label+":", 12))
		value := cell(f.value, 44)
		if i == t.focus {
			shown := f.value
			if t.insert {
				shown += "▏"
			}
			value = styleAccent.Render(shown)
		}
		b.WriteString(marker + label + " " + value + "\n")
	}
	b.WriteString(styleDim.Render("  empty targets are resolved automatically") + "\n\n")

	// Plan.
	if t.planLoading {
		b.WriteString(styleWarn.Render(" computing plan…") + "\n")
	} else if t.planErr != "" {
		b.WriteString(styleErr.Render(" plan error: "+t.planErr) + "\n\n")
	} else if t.plan != nil {
		b.WriteString(styleHeaderCell.Render(" PLAN") + "\n")
		for _, item := range t.plan.Items {
			var icon string
			switch item.Action {
			case housekeeping.ActionCreatePR:
				icon = styleAccent.Render("→")
			case housekeeping.ActionUpdatePR:
				icon = styleAccent.Render("↻")
			default:
				icon = styleDim.Render("=")
			}
			line := fmt.Sprintf("%s %s -> %s (%s)",
				housekeeping.ShortSHA(item.Current), housekeeping.ShortSHA(item.Target),
				string(item.Kind), item.HeadBranch)
			if item.Action == housekeeping.ActionSkip {
				line = styleDim.Render(line + "  – " + item.SkipReason)
			}
			b.WriteString("  " + icon + " " + cell(item.Repo, 26) + " " + line + "\n")
		}
		b.WriteString("\n")
	}

	// Results / logs.
	if rows := syncResultRows(t.results); len(rows) > 0 {
		for _, line := range renderResults(rows) {
			b.WriteString(line + "\n")
		}
	} else {
		for _, line := range renderLogTail(t.logs, height, strings.Count(b.String(), "\n")) {
			b.WriteString(line + "\n")
		}
	}

	return fitLines(b.String(), height)
}

// syncResultRows adapts the sync results to the shared result rows.
func syncResultRows(results []housekeeping.SyncResult) []resultRow {
	rows := make([]resultRow, 0, len(results))
	for _, r := range results {
		rows = append(rows, resultRow{target: r.Item.Repo, ok: r.OK, msg: r.Message, url: r.PRURL})
	}
	return rows
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
