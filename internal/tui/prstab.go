package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type prsTab struct {
	ui        *UI
	entries   []housekeeping.PRWithChecks
	cursor    int
	expanded  map[string]bool // repo#number -> show check details
	marked    map[string]bool // repo#number -> marked for bulk merge
	loading   bool
	busy      string // "merging"/"restarting" while a write action runs
	fromCache bool   // entries came from the on-disk snapshot, not a fresh scan
	err       string
	last      time.Time
}

func newPRsTab(ui *UI) *prsTab {
	return &prsTab{ui: ui, expanded: map[string]bool{}, marked: map[string]bool{}}
}

// prsRepoMsg carries the fresh update PRs of a single repo, applied while
// the overall scan is still running.
type prsRepoMsg struct {
	repo    string
	entries []housekeeping.PRWithChecks
	err     error
}

type prsLoadedMsg struct {
	err error
	at  time.Time
}

type mergeDoneMsg struct {
	repo   string
	number int
	sha    string
	err    error
}

// bulkMergeDoneMsg is the outcome of merging several PRs one after another.
type bulkMergeDoneMsg struct {
	merged []housekeeping.PRWithChecks // successfully merged, in list order
	failed int
	note   string
}

// restartDoneMsg is the outcome of restarting the failed pipelines of
// several PRs.
type restartDoneMsg struct {
	restarted int
	failed    int
	note      string
}

func (t *prsTab) Name() string { return "PRs" }

func (t *prsTab) Help() string {
	verbose := " · v: log(" + onOff(t.ui.Log.open) + ")"
	if len(t.marked) > 0 {
		return fmt.Sprintf("j/k: select · enter: details · space: unselect · m: merge %d selected · R: rerun failed · x: clear · o: open · r: refresh", len(t.marked)) + verbose
	}
	return "j/k: select · enter: details · space: mark · m: merge · R: rerun failed · o: open · r: refresh" + verbose
}

func (t *prsTab) InterceptsKeys() bool { return false }

func (t *prsTab) SpinnerActive() bool { return t.loading || t.busy != "" }

func (t *prsTab) Init() tea.Cmd {
	// Show the last collected list right away; the reload refreshes it in
	// the background, repo by repo.
	if entries, at := housekeeping.LoadCachedPRs(t.ui.Eng); len(entries) > 0 {
		t.entries = entries
		t.last = at
		t.fromCache = true
	}
	return t.reload()
}

// OnEnter only loads on the first visit; afterwards the list is refreshed
// manually with r.
func (t *prsTab) OnEnter() tea.Cmd {
	if len(t.entries) == 0 && !t.loading {
		return t.reload()
	}
	return nil
}

// InfoLabel shows refresh or action progress, the cursor position in the
// list, or when the list was last updated.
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
	pos := ""
	if len(t.entries) > 0 {
		pos = fmt.Sprintf("%d/%d", min(t.cursor+1, len(t.entries)), len(t.entries))
	}
	if t.last.IsZero() {
		return pos
	}
	stamp := "PRs updated " + t.last.Format("15:04:05")
	if t.fromCache {
		// Only reachable when the background refresh failed.
		stamp = "showing cached PRs of " + t.last.Format("15:04:05")
	}
	if pos != "" {
		return pos + " · " + stamp
	}
	return stamp
}

func (t *prsTab) ConsumesEsc() bool { return false }

// reload refreshes the list in the background: the currently shown entries
// stay visible while each repo's fresh result replaces its part as it
// arrives (PRs merged in the meantime disappear, new ones appear).
func (t *prsTab) reload() tea.Cmd {
	t.loading = true
	eng := t.ui.Eng
	go func() {
		label := "refresh PR list"
		t.ui.Send(logActionMsg{label: label})
		_, err := housekeeping.CollectUpdatePRsStreamed(context.Background(), eng, nil,
			func(b housekeeping.PRBatch) {
				t.ui.Send(prsRepoMsg{repo: b.Repo, entries: b.Entries, err: b.Err})
			})
		note := ""
		if err != nil {
			note = err.Error()
		}
		t.ui.Send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
		t.ui.Send(prsLoadedMsg{err: err, at: time.Now()})
	}()
	return nil
}

func (t *prsTab) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case prsRepoMsg:
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("update PRs of %s: %v", msg.repo, msg.err), true)
			return nil, nil
		}
		// Keep the selection on the same PR across the replacement.
		sel := t.selectedKey()
		t.entries = replaceRepoEntries(t.entries, msg.repo, msg.entries)
		for i, e := range t.entries {
			if sel != "" && entryKey(e.Info.Repo, e.Info.Number) == sel {
				t.cursor = i
				break
			}
		}
		t.clampCursor()
		return nil, nil

	case prsLoadedMsg:
		t.loading = false
		if msg.err != nil {
			t.err = msg.err.Error()
			t.ui.SetStatus("PR load failed: "+msg.err.Error(), true)
		} else {
			t.err = ""
			t.fromCache = false
			t.last = msg.at
		}
		t.clampCursor()
		return nil, nil

	case mergeDoneMsg:
		t.busy = ""
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("merge of %s#%d failed: %v", msg.repo, msg.number, msg.err), true)
			return nil, t.reload()
		}
		t.ui.SetStatus(fmt.Sprintf("merged %s/%s#%d (%s)", t.ui.Cfg.Org, msg.repo, msg.number, housekeeping.ShortSHA(msg.sha)), false)
		t.dropEntry(msg.repo, msg.number)
		delete(t.marked, entryKey(msg.repo, msg.number))
		t.clampCursor()
		return nil, t.reload()

	case bulkMergeDoneMsg:
		t.busy = ""
		t.removeMerged(msg.merged)
		if msg.failed > 0 {
			t.ui.SetStatus("bulk merge: "+msg.note, true)
		} else {
			t.ui.SetStatus("merged "+msg.note, false)
		}
		t.clampCursor()
		return nil, t.reload()

	case restartDoneMsg:
		t.busy = ""
		if msg.failed > 0 {
			t.ui.SetStatus(msg.note, true)
		} else {
			t.ui.SetStatus(msg.note, false)
		}
		t.clampCursor()
		// The restarted runs flip the checks to pending: show the new
		// state as soon as it is reported.
		return nil, t.reload()

	case tea.KeyPressMsg:
		switch msg.String() {
		case "j", "down":
			if t.cursor < len(t.entries)-1 {
				t.cursor++
			}
			return nil, nil
		case "k", "up":
			if t.cursor > 0 {
				t.cursor--
			}
			return nil, nil
		case "g", "home":
			t.cursor = 0
			return nil, nil
		case "G", "end":
			t.cursor = len(t.entries) - 1
			t.clampCursor()
			return nil, nil
		case "r":
			if t.loading {
				return nil, nil // a refresh is already running
			}
			return nil, t.reload()
		case "o":
			if e, ok := t.selected(); ok {
				t.ui.browse(e.Info.URL)
				t.ui.SetStatus("opened "+e.Info.URL, false)
			}
			return nil, nil
		case "enter", "l", "right":
			if e, ok := t.selected(); ok {
				k := entryKey(e.Info.Repo, e.Info.Number)
				t.expanded[k] = !t.expanded[k]
			}
			return nil, nil
		case "space":
			if e, ok := t.selected(); ok {
				t.toggleMarked(e)
			}
			return nil, nil
		case "x":
			if len(t.marked) > 0 {
				t.marked = map[string]bool{}
				t.ui.SetStatus("selection cleared", false)
			}
			return nil, nil
		case "m":
			t.requestMerge()
			return nil, nil
		case "R":
			t.requestRestart()
			return nil, nil
		}
	}
	return nil, nil
}

func entryKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func (t *prsTab) clampCursor() {
	if t.cursor >= len(t.entries) {
		t.cursor = len(t.entries) - 1
	}
	if t.cursor < 0 {
		t.cursor = 0
	}
}

// dropEntry removes a PR from the shown list (it was just merged).
func (t *prsTab) dropEntry(repo string, number int) {
	for i, e := range t.entries {
		if e.Info.Repo == repo && e.Info.Number == number {
			t.entries = append(t.entries[:i], t.entries[i+1:]...)
			break
		}
	}
}

func (t *prsTab) selected() (housekeeping.PRWithChecks, bool) {
	if t.cursor < 0 || t.cursor >= len(t.entries) {
		return housekeeping.PRWithChecks{}, false
	}
	return t.entries[t.cursor], true
}

// selectedKey identifies the PR under the cursor across list replacements.
func (t *prsTab) selectedKey() string {
	if e, ok := t.selected(); ok {
		return entryKey(e.Info.Repo, e.Info.Number)
	}
	return ""
}

// replaceRepoEntries swaps the entries of one repo for the fresh ones and
// keeps the whole list sorted by base branch group, repo and number.
func replaceRepoEntries(entries []housekeeping.PRWithChecks, repo string, fresh []housekeeping.PRWithChecks) []housekeeping.PRWithChecks {
	out := make([]housekeeping.PRWithChecks, 0, len(entries)+len(fresh))
	for _, e := range entries {
		if e.Info.Repo != repo {
			out = append(out, e)
		}
	}
	out = append(out, fresh...)
	sort.Slice(out, func(i, j int) bool {
		if ki, kj := prBaseGroupKey(out[i]), prBaseGroupKey(out[j]); ki != kj {
			return ki < kj
		}
		if out[i].Info.Repo != out[j].Info.Repo {
			return out[i].Info.Repo < out[j].Info.Repo
		}
		return out[i].Info.Number < out[j].Info.Number
	})
	return out
}

// prBaseGroupKey orders the base branch groups of the PR list like the
// branch list of the pins tab (main first).
func prBaseGroupKey(e housekeeping.PRWithChecks) string {
	return housekeeping.BranchSortKey(e.Info.BaseRef)
}

// requestMerge merges the marked PRs when there are any, otherwise the PR
// under the cursor.
func (t *prsTab) requestMerge() {
	if t.busy != "" {
		t.ui.SetStatus("already "+t.busy, true)
		return
	}
	// Bulk mode: merge every marked PR after confirming the list.
	if len(t.marked) > 0 {
		t.requestBulkMerge()
		return
	}
	e, ok := t.selected()
	if !ok {
		return
	}
	if reason, mergeable := housekeeping.MergeBlocker(e); !mergeable {
		t.ui.SetStatus(fmt.Sprintf("%s#%d cannot be merged: %s", e.Info.Repo, e.Info.Number, reason), true)
		return
	}
	eng := t.ui.Eng
	info := e.Info
	text := fmt.Sprintf("Merge %s/%s#%d — %s?", t.ui.Cfg.Org, info.Repo, info.Number, info.Title)
	label := fmt.Sprintf("merge %s#%d", info.Repo, info.Number)
	cmd := func() tea.Msg {
		t.ui.Send(logActionMsg{label: label})
		sha, err := eng.GitHub().MergePR(context.Background(), info, ghserv.MergeOptions{SHA: info.HeadSHA})
		note := ""
		if err != nil {
			note = err.Error()
		}
		t.ui.Send(logActionMsg{label: label, done: true, ok: err == nil, note: note})
		if err == nil {
			eng.CleanupMergedBranch(context.Background(), info, progressLogf(t.ui))
		}
		return mergeDoneMsg{repo: info.Repo, number: info.Number, sha: sha, err: err}
	}
	t.busy = "merging"
	t.ui.Confirm(text, cmd, func() { t.busy = "" })
}

// toggleMarked marks or unmarks a PR for the bulk merge.
func (t *prsTab) toggleMarked(e housekeeping.PRWithChecks) {
	k := entryKey(e.Info.Repo, e.Info.Number)
	if t.marked[k] {
		delete(t.marked, k)
	} else {
		t.marked[k] = true
	}
}

// markedEntries returns the marked PRs in list order.
func (t *prsTab) markedEntries() []housekeeping.PRWithChecks {
	var out []housekeeping.PRWithChecks
	for _, e := range t.entries {
		if t.marked[entryKey(e.Info.Repo, e.Info.Number)] {
			out = append(out, e)
		}
	}
	return out
}

// removeMerged drops the merged entries from the shown list, so a bulk
// merge shows its effect immediately even while the background refresh runs.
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

// requestBulkMerge confirms the marked PRs (skipping the blocked ones with
// a note) and merges the allowed ones sequentially.
func (t *prsTab) requestBulkMerge() {
	if t.busy != "" {
		t.ui.SetStatus("already "+t.busy, true)
		return
	}
	var entries []housekeeping.PRWithChecks
	var blocked []string
	for _, e := range t.markedEntries() {
		if reason, mergeable := housekeeping.MergeBlocker(e); !mergeable {
			blocked = append(blocked, fmt.Sprintf("%s#%d: %s", e.Info.Repo, e.Info.Number, reason))
			continue
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		t.ui.SetStatus("none of the marked PRs can be merged ("+strings.Join(blocked, "; ")+")", true)
		return
	}

	eng := t.ui.Eng
	org := t.ui.Cfg.Org
	prItems := make([]string, 0, len(entries))
	for _, e := range entries {
		prItems = append(prItems, fmt.Sprintf("%s/%s#%d — %s", org, e.Info.Repo, e.Info.Number, e.Info.Title))
	}
	lines := bulletLines(fmt.Sprintf("Merge %d PR%s:", len(entries), plural(len(entries))), prItems, 10)
	for _, b := range blocked {
		// Plain text: the confirmation overlay word-wraps its body, and
		// embedded styles would leak across the wrapped lines.
		lines = append(lines, "  – skipped "+b)
	}
	text := strings.Join(lines, "\n")

	cmd := func() tea.Msg {
		var merged []housekeeping.PRWithChecks
		failed := 0
		var notes []string
		for _, e := range entries {
			label := fmt.Sprintf("merge %s#%d", e.Info.Repo, e.Info.Number)
			t.ui.Send(logActionMsg{label: label})
			sha, err := eng.GitHub().MergePR(context.Background(), e.Info, ghserv.MergeOptions{SHA: e.Info.HeadSHA})
			note := ""
			if err != nil {
				note = err.Error()
				failed++
				notes = append(notes, fmt.Sprintf("%s#%d: %v", e.Info.Repo, e.Info.Number, err))
				t.ui.Send(logActionMsg{label: label, done: true, note: note})
				continue
			}
			merged = append(merged, e)
			notes = append(notes, fmt.Sprintf("%s/%s#%d (%s)", org, e.Info.Repo, e.Info.Number, housekeeping.ShortSHA(sha)))
			t.ui.Send(logActionMsg{label: label, done: true, ok: true})
			eng.CleanupMergedBranch(context.Background(), e.Info, progressLogf(t.ui))
		}
		note := strings.Join(notes, ", ")
		if failed > 0 {
			note = fmt.Sprintf("%d merged, %d failed: %s", len(merged), failed, note)
		}
		return bulkMergeDoneMsg{merged: merged, failed: failed, note: note}
	}
	t.busy = "merging"
	t.ui.Confirm(text, cmd, func() { t.busy = "" })
}

// restartTargets returns the marked PRs in list order or, when nothing is
// marked, the PR under the cursor.
func (t *prsTab) restartTargets() []housekeeping.PRWithChecks {
	if marked := t.markedEntries(); len(marked) > 0 {
		return marked
	}
	if e, ok := t.selected(); ok {
		return []housekeeping.PRWithChecks{e}
	}
	return nil
}

// requestRestart re-runs the failed jobs of the pipelines of the restart
// targets (marked PRs, or the PR under the cursor). PRs without failed runs
// are reported but not touched.
func (t *prsTab) requestRestart() {
	if t.busy != "" {
		t.ui.SetStatus("already "+t.busy, true)
		return
	}
	entries := t.restartTargets()
	if len(entries) == 0 {
		return
	}
	eng := t.ui.Eng
	org := t.ui.Cfg.Org
	prItems := make([]string, 0, len(entries))
	for _, e := range entries {
		prItems = append(prItems, fmt.Sprintf("%s/%s#%d — %s", org, e.Info.Repo, e.Info.Number, e.Info.Title))
	}
	text := strings.Join(bulletLines(
		fmt.Sprintf("Restart the failed pipelines of %d PR%s:", len(entries), plural(len(entries))),
		prItems, 10), "\n")

	cmd := func() tea.Msg {
		var notes []string
		restarted, failed, idle := 0, 0, 0
		for _, e := range entries {
			label := fmt.Sprintf("restart %s#%d", e.Info.Repo, e.Info.Number)
			t.ui.Send(logActionMsg{label: label})
			runs, err := eng.GitHub().WorkflowRunsFor(context.Background(), e.Info.Repo, e.Info.HeadSHA)
			if err != nil {
				failed++
				notes = append(notes, fmt.Sprintf("%s#%d: %v", e.Info.Repo, e.Info.Number, err))
				t.ui.Send(logActionMsg{label: label, done: true, note: err.Error()})
				continue
			}
			n, prFailed := 0, 0
			for _, run := range runs {
				if !run.Failed() {
					continue
				}
				if err := eng.GitHub().RerunFailedJobs(context.Background(), e.Info.Repo, run.ID); err != nil {
					failed++
					prFailed++
					notes = append(notes, fmt.Sprintf("%s#%d %s: %v", e.Info.Repo, e.Info.Number, run.Name, err))
					continue
				}
				restarted++
				n++
			}
			switch {
			case n == 0 && prFailed == 0:
				idle++
				t.ui.Send(logActionMsg{label: label, done: true, ok: true, note: "no failures"})
			case prFailed > 0:
				t.ui.Send(logActionMsg{label: label, done: true, note: "partly failed"})
			default:
				t.ui.Send(logActionMsg{label: label, done: true, ok: true, note: fmt.Sprintf("%d run%s", n, plural(n))})
			}
		}
		note := fmt.Sprintf("restarted %d failed pipeline%s", restarted, plural(restarted))
		if idle > 0 {
			note += fmt.Sprintf(", %d PR%s without failures", idle, plural(idle))
		}
		if failed > 0 {
			note = fmt.Sprintf("%s, %d failed: %s", note, failed, strings.Join(notes, "; "))
		} else if restarted > 0 {
			note += ": " + strings.Join(notes, ", ")
		}
		return restartDoneMsg{restarted: restarted, failed: failed, note: note}
	}
	t.busy = "restarting"
	t.ui.Confirm(text, cmd, func() { t.busy = "" })
}

func (t *prsTab) View(width, height int) string {
	if t.loading && len(t.entries) == 0 {
		return paddedMessage(width, height, "loading update PRs…")
	}
	if t.err != "" && len(t.entries) == 0 {
		return paddedMessage(width, height, "error: "+t.err)
	}
	if len(t.entries) == 0 {
		return paddedMessage(width, height, "no open update PRs — everything merged 🎉")
	}

	repoW, titleW, checksW := prsColumns(width)
	header := row(
		styleHeaderCell.Render(cell("", 4)),
		styleHeaderCell.Render(cell("REPO", repoW)),
		styleHeaderCell.Render(cell("#", 6)),
		styleHeaderCell.Render(cell("TITLE", titleW)),
		styleHeaderCell.Render(cell("CHECKS", checksW)),
	)

	// Entries per base branch, for the group headers.
	groupCount := map[string]int{}
	for _, e := range t.entries {
		groupCount[e.Info.BaseRef]++
	}

	// Build all lines (group header + entry + its check details when
	// expanded) and keep the selected entry inside the viewport.
	var lines []string
	cursorLine := 0
	lastBase := "\x00" // no entry can start with NUL
	for i, e := range t.entries {
		if e.Info.BaseRef != lastBase {
			lastBase = e.Info.BaseRef
			n := groupCount[e.Info.BaseRef]
			label := fmt.Sprintf("%s · %d %s", strings.ToUpper(e.Info.BaseRef), n, plural(n))
			lines = append(lines, styleHeaderCell.Render(cell(label, width)))
		}
		expanded := t.expanded[entryKey(e.Info.Repo, e.Info.Number)]
		marker := "  "
		if i == t.cursor {
			cursorLine = len(lines)
			if expanded {
				marker = styleCursor.Render("▾ ")
			} else {
				marker = styleCursor.Render("▸ ")
			}
		}
		flag := "  "
		if t.marked[entryKey(e.Info.Repo, e.Info.Number)] {
			flag = styleAccent.Render("● ")
		}
		// The checks label is the last column: clamp it to the column so
		// long labels never wrap the row on narrow terminals.
		checks := lipgloss.NewStyle().MaxWidth(checksW).Render(checksLabel(e.Checks))
		lines = append(lines, row(
			marker+flag,
			cell(e.Info.Repo, repoW),
			cell(fmt.Sprintf("#%d", e.Info.Number), 6),
			cell(e.Info.Title, titleW),
			checks,
		))
		if expanded {
			lines = append(lines, prDetailLines(e, width)...)
			lines = append(lines, checkDetailLines(e.Checks, width)...)
		}
	}
	// Scroll window around the cursor. The table header takes the first
	// row, and clipped rows are announced ("▾ N more") instead of vanishing
	// silently.
	above, below := 0, 0
	rowsBudget := height - 1
	if rowsBudget < 1 {
		rowsBudget = 1
	}
	if len(lines) > rowsBudget {
		start := cursorLine - rowsBudget + 1
		if start < 0 {
			start = 0
		}
		if start > len(lines)-rowsBudget {
			start = len(lines) - rowsBudget
		}
		end := min(start+rowsBudget, len(lines))
		above, below = start, len(lines)-end
		lines = lines[start:end]
	}

	// The hints take the place of the rows they announce, so the total
	// stays within the pane height.
	if above > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	if below > 0 && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}

	var b strings.Builder
	b.WriteString(header + "\n")
	if above > 0 {
		b.WriteString(styleDim.Render("  ▴ "+fmt.Sprint(above)+" more above") + "\n")
	}
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(styleDim.Render("  ▾ "+fmt.Sprint(below)+" more below") + "\n")
	}
	return fitLines(b.String(), height)
}

// prsMinTitle is the smallest title column the PR table keeps, so rows
// stay readable on narrow terminals.
const prsMinTitle = 10

// prsColumns returns the repo, title and checks column widths of the PR
// table for a terminal of the given width. On narrow terminals the repo
// and checks columns shrink (the title keeps prsMinTitle columns) so a row
// never overflows the screen.
func prsColumns(width int) (repo, title, checks int) {
	repo, checks = 26, 18
	// Fixed: marker/flag column (4), number column (6), four separators.
	avail := width - 4 - 6 - 4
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

// prDetailLines renders the commit range of an expanded PR (from the base
// branch to the head), the head commit date and the PR URL, above the
// check breakdown.
func prDetailLines(e housekeeping.PRWithChecks, width int) []string {
	var b strings.Builder
	b.WriteString("      " + styleDim.Render("from "))
	if e.Info.BaseSHA != "" {
		b.WriteString(housekeeping.ShortSHA(e.Info.BaseSHA))
		b.WriteString(styleDim.Render(" → to "))
	} else {
		b.WriteString(styleDim.Render("to "))
	}
	b.WriteString(housekeeping.ShortSHA(e.Info.HeadSHA))
	if !e.HeadAt.IsZero() {
		b.WriteString(styleDim.Render("  " + e.HeadAt.Format("2006-01-02")))
	}

	out := []string{lipgloss.NewStyle().MaxWidth(width).Render(b.String())}
	if e.Info.URL != "" {
		out = append(out, lipgloss.NewStyle().MaxWidth(width).Render("      "+styleDim.Render("↳ "+e.Info.URL)))
	}
	return out
}

func paddedMessage(width, height int, msg string) string {
	box := lipgloss.NewStyle().Foreground(colorDim).Render(msg)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
