package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

type prsTab struct {
	ui        *UI
	entries   []housekeeping.PRWithChecks
	cursor    int
	expanded  map[string]bool // repo#number -> show check details
	loading   bool
	fromCache bool // entries came from the on-disk snapshot, not a fresh scan
	err       string
	last      time.Time
}

func newPRsTab(ui *UI) *prsTab {
	return &prsTab{ui: ui, expanded: map[string]bool{}}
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

func (t *prsTab) Name() string { return "PRs" }

func (t *prsTab) Help() string {
	return "j/k: select · enter: check details · m: merge · o: open in browser · r: refresh"
}

func (t *prsTab) InterceptsKeys() bool { return false }

func (t *prsTab) SpinnerActive() bool { return t.loading }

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

// InfoLabel shows refresh progress or when the list was last updated.
func (t *prsTab) InfoLabel() string {
	if t.loading {
		if len(t.entries) > 0 {
			return "refreshing PRs…"
		}
		return "loading PRs…"
	}
	if t.last.IsZero() {
		return ""
	}
	if t.fromCache {
		// Only reachable when the background refresh failed.
		return "showing cached PRs of " + t.last.Format("15:04:05")
	}
	return "PRs updated " + t.last.Format("15:04:05")
}

func (t *prsTab) ConsumesEsc() bool { return false }

// reload refreshes the list in the background: the currently shown entries
// stay visible while each repo's fresh result replaces its part as it
// arrives (PRs merged in the meantime disappear, new ones appear).
func (t *prsTab) reload() tea.Cmd {
	t.loading = true
	eng := t.ui.Eng
	go func() {
		_, err := housekeeping.CollectUpdatePRsStreamed(context.Background(), eng, nil,
			func(b housekeeping.PRBatch) {
				t.ui.Send(prsRepoMsg{repo: b.Repo, entries: b.Entries, err: b.Err})
			})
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
		if msg.err != nil {
			t.ui.SetStatus(fmt.Sprintf("merge of %s#%d failed: %v", msg.repo, msg.number, msg.err), true)
			return nil, t.reload()
		}
		t.ui.SetStatus(fmt.Sprintf("merged %s/%s#%d (%s)", t.ui.Cfg.Org, msg.repo, msg.number, housekeeping.ShortSHA(msg.sha)), false)
		for i, e := range t.entries {
			if e.Info.Repo == msg.repo && e.Info.Number == msg.number {
				t.entries = append(t.entries[:i], t.entries[i+1:]...)
				break
			}
		}
		t.clampCursor()
		return nil, t.reload()

	case tea.KeyMsg:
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
			return nil, t.reload()
		case "o":
			if e, ok := t.selected(); ok {
				t.ui.OpenURL(e.Info.URL)
				t.ui.SetStatus("opened "+e.Info.URL, false)
			}
			return nil, nil
		case "enter", " ", "l", "right":
			if e, ok := t.selected(); ok {
				k := entryKey(e.Info.Repo, e.Info.Number)
				t.expanded[k] = !t.expanded[k]
			}
			return nil, nil
		case "m":
			return t.requestMerge()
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
// keeps the whole list sorted by repo and number.
func replaceRepoEntries(entries []housekeeping.PRWithChecks, repo string, fresh []housekeeping.PRWithChecks) []housekeeping.PRWithChecks {
	out := make([]housekeeping.PRWithChecks, 0, len(entries)+len(fresh))
	for _, e := range entries {
		if e.Info.Repo != repo {
			out = append(out, e)
		}
	}
	out = append(out, fresh...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Info.Repo != out[j].Info.Repo {
			return out[i].Info.Repo < out[j].Info.Repo
		}
		return out[i].Info.Number < out[j].Info.Number
	})
	return out
}

func (t *prsTab) requestMerge() (tea.Model, tea.Cmd) {
	e, ok := t.selected()
	if !ok {
		return nil, nil
	}
	if reason, mergeable := housekeeping.MergeBlocker(e); !mergeable {
		t.ui.SetStatus(fmt.Sprintf("%s#%d cannot be merged: %s", e.Info.Repo, e.Info.Number, reason), true)
		return nil, nil
	}
	eng := t.ui.Eng
	info := e.Info
	text := fmt.Sprintf("Merge %s/%s#%d — %s?", eng.GitHub().Cfg().Org, info.Repo, info.Number, info.Title)
	cmd := func() tea.Msg {
		sha, err := eng.GitHub().MergePR(context.Background(), info, ghserv.MergeOptions{SHA: info.HeadSHA})
		return mergeDoneMsg{repo: info.Repo, number: info.Number, sha: sha, err: err}
	}
	t.ui.Confirm(text, cmd, nil)
	return nil, nil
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

	tw := titleWidth(width)
	header := row(
		styleHeaderCell.Render(cell("", 2)),
		styleHeaderCell.Render(cell("REPO", 26)),
		styleHeaderCell.Render(cell("#", 6)),
		styleHeaderCell.Render(cell("TITLE", tw)),
		styleHeaderCell.Render(cell("BASE", 20)),
		styleHeaderCell.Render(cell("CHECKS", 18)),
	)

	// Build all lines (entry + its check details when expanded) and keep the
	// selected entry inside the viewport.
	var lines []string
	cursorLine := 0
	for i, e := range t.entries {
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
		lines = append(lines, row(
			marker,
			cell(e.Info.Repo, 26),
			cell(fmt.Sprintf("#%d", e.Info.Number), 6),
			cell(e.Info.Title, tw),
			styleDim.Render(cell(e.Info.BaseRef, 20)),
			checksLabel(e.Checks),
		))
		if expanded {
			lines = append(lines, prDetailLines(e, width)...)
			lines = append(lines, checkDetailLines(e.Checks, width)...)
		}
	}
	if len(lines) > height {
		start := cursorLine - height + 1
		if start < 0 {
			start = 0
		}
		if start > len(lines)-height {
			start = len(lines) - height
		}
		lines = lines[start : start+height]
	}

	var b strings.Builder
	b.WriteString(header + "\n")
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	for strings.Count(b.String(), "\n") < height {
		b.WriteString("\n")
	}
	return b.String()
}

func titleWidth(width int) int {
	w := width - 2 - 26 - 6 - 20 - 18 - 5
	if w < 10 {
		w = 10
	}
	return w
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
