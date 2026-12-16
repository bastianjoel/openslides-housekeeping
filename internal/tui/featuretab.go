package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// featureTab lists the feature/* branches of the main repo and its
// submodule repos and updates them to the current main: merge main into the
// branch locally (auto-resolving the trivial conflicts), force-push the
// merge to the fork branch, open the fork PR, wait for the CI and push the
// merge commit to the org feature branch.
// featRow is one line of the branch list. Header rows (group labels and the
// stale category) carry a label and are skipped by the cursor.
type featRow struct {
	fb     housekeeping.FeatureBranch // zero on header rows
	header bool
	label  string
}

type featureTab struct {
	ui *UI

	branches []housekeeping.FeatureBranch
	cursor   string // branch key under the cursor ("" = first visible)
	// showStale reveals the stale branches (no commits for StaleAfter),
	// which are hidden by default so "update all" skips them.
	showStale bool
	loading   bool
	err       string
	updated   time.Time

	running bool
	// runningWhat names the run for the InfoLabel (first branch or count).
	runningWhat string

	results []housekeeping.FeatureUpdateResult
	logs    []string
}

func newFeatureTab(ui *UI) *featureTab {
	return &featureTab{ui: ui}
}

type featBranchesMsg struct {
	branches []housekeeping.FeatureBranch
	err      error
}

type featLogMsg string

type featDoneMsg struct {
	results []housekeeping.FeatureUpdateResult
}

// featPushConfirmMsg asks the tab to open the second confirmation: the CI
// passed and the merge commit is ready to be pushed to the org repo. The
// engine goroutine blocks on reply until the user answers.
type featPushConfirmMsg struct {
	repo   string
	branch string
	sha    string
	reply  chan bool
}

// featPushRetryMsg re-sends a push confirmation that could not open yet
// because another confirmation overlay was open.
type featPushRetryMsg featPushConfirmMsg

func (t *featureTab) Name() string { return "Feature Update" }

func (t *featureTab) Help() string {
	return "j/k: branch · x: update · u: update all behind · r: refresh · o: open PR · s: stale(" +
		onOff(t.showStale) + ") · v: log(" + onOff(t.ui.Log.open) + ")"
}

func (t *featureTab) InterceptsKeys() bool { return false }

func (t *featureTab) ConsumesEsc() bool { return false }

func (t *featureTab) SpinnerActive() bool { return t.loading || t.running }

func (t *featureTab) Init() tea.Cmd { return loadFeatureBranches(t.ui) }

func (t *featureTab) OnEnter() tea.Cmd {
	if len(t.branches) == 0 && !t.loading {
		t.loading = true
		return loadFeatureBranches(t.ui)
	}
	return nil
}

func (t *featureTab) InfoLabel() string {
	switch {
	case t.running:
		return "updating " + t.runningWhat + "…"
	case t.loading:
		return "loading…"
	}
	if t.updated.IsZero() {
		return ""
	}
	return "branches updated " + t.updated.Format("15:04:05")
}

func loadFeatureBranches(ui *UI) tea.Cmd {
	eng := ui.Eng
	return func() tea.Msg {
		// The list drives the update decisions: read the live branch
		// state, not the cache.
		branches, err := eng.FeatureBranches(ghserv.FreshCtx(context.Background()))
		return featBranchesMsg{branches: branches, err: err}
	}
}

// isStale reports whether the branch had no commits for StaleAfter.
// Branches whose head time is unknown stay unclassified (active).
func (t *featureTab) isStale(b housekeeping.FeatureBranch) bool {
	return !b.LastCommit.IsZero() && time.Since(b.LastCommit) > t.ui.Cfg.StaleAfter
}

// buildRows returns the visible list in display order: the active branches
// grouped by branch name, then — when stale branches are shown — the stale
// category under its own header.
func (t *featureTab) buildRows() []featRow {
	var active, stale []housekeeping.FeatureBranch
	for _, b := range t.branches {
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
			label:  "STALE · no changes for " + staleAgeLabel(t.ui.Cfg.StaleAfter),
		})
		rows = appendGrouped(rows, stale)
	}
	return rows
}

// appendGrouped appends the branches as rows, grouped by branch name: a
// group spanning more than one repo gets a header line, single-repo
// branches stay plain rows.
func appendGrouped(rows []featRow, branches []housekeeping.FeatureBranch) []featRow {
	for i := 0; i < len(branches); {
		j := i + 1
		for j < len(branches) && branches[j].Name == branches[i].Name {
			j++
		}
		if j-i > 1 {
			rows = append(rows, featRow{
				header: true,
				label:  fmt.Sprintf("%s · %d repos", branches[i].Name, j-i),
			})
		}
		for _, b := range branches[i:j] {
			rows = append(rows, featRow{fb: b})
		}
		i = j
	}
	return rows
}

// hiddenStale counts the stale branches that are currently hidden.
func (t *featureTab) hiddenStale() int {
	if t.showStale {
		return 0
	}
	var n int
	for _, b := range t.branches {
		if t.isStale(b) {
			n++
		}
	}
	return n
}

// selectedFB returns the branch under the cursor, falling back to the
// first visible one (the cursor may point into a hidden category).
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
		for _, r := range rows {
			if !r.header {
				t.cursor = r.fb.Key()
				return
			}
		}
		return
	}
	for {
		idx += delta
		if idx < 0 || idx >= len(rows) {
			return
		}
		if !rows[idx].header {
			t.cursor = rows[idx].fb.Key()
			return
		}
	}
}

// behindBranches returns the visible branches that miss commits from main
// (stale branches join only once they are shown).
func (t *featureTab) behindBranches() []housekeeping.FeatureBranch {
	var out []housekeeping.FeatureBranch
	for _, r := range t.buildRows() {
		if !r.header && !r.fb.UpToDate() {
			out = append(out, r.fb)
		}
	}
	return out
}

func (t *featureTab) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case featBranchesMsg:
		t.loading = false
		if msg.err != nil {
			t.err = msg.err.Error()
			t.ui.SetStatus("feature branch load failed: "+msg.err.Error(), true)
			return nil, nil
		}
		t.err = ""
		t.branches = msg.branches
		t.updated = time.Now()
		if t.selectedFB().Name == "" && len(t.branches) > 0 {
			t.cursor = t.branches[0].Key()
		}
		return nil, nil

	case featLogMsg:
		t.logs = append(t.logs, string(msg))
		return nil, nil

	case featDoneMsg:
		t.running = false
		t.results = msg.results
		ok := 0
		for _, r := range msg.results {
			if r.OK {
				ok++
			}
		}
		t.ui.SetStatus(fmt.Sprintf("feature update done: %d/%d pushed", ok, len(msg.results)), ok == len(msg.results))
		// The branches moved: refresh the list from the API.
		t.loading = true
		return nil, loadFeatureBranches(t.ui)

	case featPushConfirmMsg:
		if t.ui.ConfirmPending != nil && t.ui.ConfirmPending() {
			// Another confirmation is open (e.g. a sync on another tab):
			// retry until the overlay is free.
			return nil, tea.Tick(time.Second, func(time.Time) tea.Msg {
				return featPushRetryMsg(msg)
			})
		}
		repo, branch, sha, reply := msg.repo, msg.branch, msg.sha, msg.reply
		t.ui.Confirm(
			fmt.Sprintf("CI passed on %s/%s. Push merge commit %s to %s/%s/%s now?",
				repo, branch, housekeeping.ShortSHA(sha), t.ui.Cfg.Org, repo, branch),
			func() tea.Msg {
				reply <- true
				return nil
			},
			func() {
				reply <- false
			},
		)
		return nil, nil

	case featPushRetryMsg:
		return t.Update(featPushConfirmMsg(msg))

	case tea.KeyPressMsg:
		switch msg.String() {
		case "j", "down":
			t.moveCursor(1)
			return nil, nil
		case "k", "up":
			t.moveCursor(-1)
			return nil, nil
		case "r":
			if t.loading || t.running {
				return nil, nil
			}
			t.loading = true
			return nil, loadFeatureBranches(t.ui)
		case "x":
			sel := t.selectedFB()
			if sel.Name == "" {
				return nil, nil
			}
			t.requestUpdate([]housekeeping.FeatureBranch{sel})
			return nil, nil
		case "u":
			t.requestUpdate(t.behindBranches())
			return nil, nil
		case "s":
			t.showStale = !t.showStale
			if n := t.hiddenStale(); n > 0 {
				t.ui.SetStatus(fmt.Sprintf("stale: %d hidden — s to show", n), false)
			} else {
				t.ui.SetStatus("showing stale branches", false)
			}
			return nil, nil
		case "o":
			t.openLatestPR()
			return nil, nil
		}
	}
	return nil, nil
}

// requestUpdate confirms and starts the update of the given branches, one
// after another. The flag goes up before the confirmation so a second run
// cannot start while the dialog is open.
func (t *featureTab) requestUpdate(branches []housekeeping.FeatureBranch) {
	if t.running {
		t.ui.SetStatus("feature update already running", true)
		return
	}
	if len(branches) == 0 {
		if n := t.hiddenStale(); n > 0 {
			t.ui.SetStatus(fmt.Sprintf("no branch is behind main — stale: %d hidden (s to show)", n), false)
		} else {
			t.ui.SetStatus("no branch is behind main", false)
		}
		return
	}

	var names []string
	for _, b := range branches {
		names = append(names, b.Key())
	}
	// A long list (update all behind) would overflow the dialog line; show
	// how many plus the first few.
	text := strings.Join(names, ", ")
	if len(names) > 6 {
		text = strings.Join(names[:6], ", ") +
			fmt.Sprintf(", … (%d branches)", len(names))
	}
	confirm := fmt.Sprintf("Merge main into %s: fork PR, wait for the CI, then ask before pushing?", text)

	t.running = true
	t.runningWhat = names[0]
	if len(names) > 1 {
		t.runningWhat = fmt.Sprintf("%d branches", len(names))
	}
	// Snapshot the verbose flag here, on the event loop: the run command
	// executes on a runtime goroutine, where the v key can flip it
	// concurrently.
	verbose := t.ui.Cfg.Verbose
	t.ui.Confirm(confirm, func() tea.Msg {
		return t.startUpdate(branches, verbose)
	}, func() {
		t.running = false
	})
}

// startUpdate runs the engine over the branches in the background and
// streams its logs into the tab (same pump pattern as the sync tab). The
// verbose flag is snapshotted by the caller on the event loop.
func (t *featureTab) startUpdate(branches []housekeeping.FeatureBranch, verbose bool) tea.Msg {
	eng := t.ui.Eng
	logLabel := "feature update " + branches[0].Key()
	if len(branches) > 1 {
		logLabel = fmt.Sprintf("feature update (%d branches)", len(branches))
	}
	t.ui.Send(logActionMsg{label: logLabel})

	logs := make(chan string, 256)
	go func() {
		var results []housekeeping.FeatureUpdateResult
		okCount := 0
		for _, b := range branches {
			res, err := eng.UpdateFeatureBranch(context.Background(), b.Repo, b.Name, housekeeping.FeatureUpdateOptions{
				Verbose: verbose,
				Progress: func(format string, args ...any) {
					logs <- fmt.Sprintf(format, args...)
				},
				ConfirmPush: func(repo, branch, sha string) bool {
					reply := make(chan bool, 1)
					t.ui.Send(featPushConfirmMsg{repo: repo, branch: branch, sha: sha, reply: reply})
					return <-reply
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
		close(logs)
		note := fmt.Sprintf("%d/%d pushed", okCount, len(results))
		t.ui.Send(logActionMsg{label: logLabel, done: true, ok: okCount == len(results), note: note})
		t.ui.Send(featDoneMsg{results: results})
	}()

	// Pump the log channel as a one-shot command stream: each read
	// schedules itself, so logs arrive incrementally without blocking.
	var pump func() tea.Msg
	pump = func() tea.Msg {
		line, ok := <-logs
		if !ok {
			return nil
		}
		t.ui.Send(featLogMsg(line))
		t.ui.Send(logInfoMsg(line))
		return pump()
	}
	return pump()
}

// openLatestPR opens the PR of the most recent result for the selected
// branch (best effort).
func (t *featureTab) openLatestPR() {
	sel := t.selectedFB()
	if sel.Name == "" {
		return
	}
	for i := len(t.results) - 1; i >= 0; i-- {
		if t.results[i].Repo == sel.Repo && t.results[i].Branch == sel.Name && t.results[i].PRURL != "" {
			t.ui.browse(t.results[i].PRURL)
			return
		}
	}
	t.ui.SetStatus("no PR for "+sel.Key()+" yet", true)
}

func (t *featureTab) View(width, height int) string {
	var b strings.Builder

	b.WriteString(styleHeaderCell.Render(" FEATURE BRANCHES") + "\n")
	b.WriteString(styleDim.Render("  merge main into feature/* via a fork PR, then push once the CI passed") + "\n\n")

	if t.loading {
		b.WriteString(styleWarn.Render(" loading branches…") + "\n")
	} else if t.err != "" {
		b.WriteString(styleErr.Render(" load error: "+t.err) + "\n\n")
	} else if len(t.branches) == 0 {
		b.WriteString(styleDim.Render("  no "+t.ui.Cfg.FeaturePrefix+" branches found") + "\n\n")
	} else {
		// Latest result per branch, as state tag behind the branch.
		latest := map[string]housekeeping.FeatureUpdateResult{}
		for _, r := range t.results {
			latest[r.Repo+"/"+r.Branch] = r
		}

		b.WriteString("  " + styleHeaderCell.Render(cell("REPO", 24)) + " " + styleHeaderCell.Render(cell("BRANCH", 26)) + "\n")
		selKey := t.selectedFB().Key()
		rows := t.buildRows()
		if len(rows) == 0 {
			b.WriteString(styleDim.Render("  no branches match") + "\n")
		}
		for _, row := range rows {
			if row.header {
				b.WriteString(styleDim.Render(strings.ToUpper(row.label)) + "\n")
				continue
			}
			fb := row.fb
			marker := "  "
			if fb.Key() == selKey {
				marker = styleCursor.Render("▸ ")
			}
			line := marker + styleDim.Render(cell(fb.Repo, 24)) + " " +
				cell(fb.Name, 26) + " " +
				styleDim.Render(cell(housekeeping.ShortSHA(fb.Head), 9)) + " "
			if fb.UpToDate() {
				line += styleOK.Render("up to date")
			} else {
				line += styleWarn.Render(fmt.Sprintf("%d behind main · %d ahead", fb.Behind, fb.Ahead))
			}
			if r, ok := latest[fb.Key()]; ok {
				switch {
				case r.OK:
					line += "  " + styleOK.Render("✔ pushed")
				case r.Stage == "":
					line += "  " + styleErr.Render("✘ "+cell(r.Message, 40))
				default:
					line += "  " + styleErr.Render("✘ "+r.Stage+": "+cell(r.Message, 32))
				}
			}
			b.WriteString(line + "\n")
		}
		if n := t.hiddenStale(); n > 0 {
			b.WriteString(styleDim.Render(fmt.Sprintf("  stale: %d hidden — s to show", n)) + "\n")
		}
		b.WriteString("\n")
	}

	// Results / logs.
	if len(t.results) > 0 {
		b.WriteString(styleHeaderCell.Render(" RESULTS") + "\n")
		for _, r := range t.results {
			var line string
			switch {
			case !r.OK:
				line = styleErr.Render("✘ " + r.Message)
				if r.Stage != "" {
					line = styleErr.Render("["+r.Stage+"] ") + line
				}
			case r.PRURL != "":
				line = styleOK.Render("✔ "+r.Message+" ") + styleDim.Render(r.PRURL)
			default:
				line = styleOK.Render("✔ " + r.Message)
			}
			b.WriteString("  " + styleDim.Render(cell(r.Repo, 24)) + " " + cell(r.Branch, 26) + " " + line + "\n")
		}
	} else if len(t.logs) > 0 {
		b.WriteString(styleHeaderCell.Render(" LOG") + "\n")
		room := height - strings.Count(b.String(), "\n") - 2
		if room < 1 {
			room = 1
		}
		if room > len(t.logs) {
			room = len(t.logs)
		}
		for _, line := range t.logs[len(t.logs)-room:] {
			b.WriteString(styleDim.Render("  "+line) + "\n")
		}
	}

	return fitLines(b.String(), height)
}
