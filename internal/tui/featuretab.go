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

// featureTab lists the feature/* branches of the main repo and updates them
// to the current main: merge main into the branch (server side, on the
// fork), open the fork PR, wait for the CI and push the merge commit to the
// org feature branch.
type featureTab struct {
	ui *UI

	branches []housekeeping.FeatureBranch
	cursor   string // branch under the cursor ("" = first)
	loading  bool
	err      string
	updated  time.Time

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
	branch string
	sha    string
	reply  chan bool
}

// featPushRetryMsg re-sends a push confirmation that could not open yet
// because another confirmation overlay was open.
type featPushRetryMsg featPushConfirmMsg

func (t *featureTab) Name() string { return "Feature Update" }

func (t *featureTab) Help() string {
	return "j/k: branch · x: update · u: update all behind · r: refresh · o: open PR · v: log(" + onOff(t.ui.Log.open) + ")"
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

// selectedBranch returns the branch under the cursor (or the first one).
func (t *featureTab) selectedBranch() string {
	for _, b := range t.branches {
		if b.Name == t.cursor {
			return b.Name
		}
	}
	if len(t.branches) > 0 {
		return t.branches[0].Name
	}
	return ""
}

func (t *featureTab) moveCursor(delta int) {
	if len(t.branches) == 0 {
		return
	}
	idx := 0
	if cur := t.selectedBranch(); cur != "" {
		for i, b := range t.branches {
			if b.Name == cur {
				idx = i
				break
			}
		}
	}
	idx += delta
	if idx < 0 {
		idx = 0
	}
	if idx >= len(t.branches) {
		idx = len(t.branches) - 1
	}
	t.cursor = t.branches[idx].Name
}

// behindBranches returns the branches that miss commits from main.
func (t *featureTab) behindBranches() []housekeeping.FeatureBranch {
	var out []housekeeping.FeatureBranch
	for _, b := range t.branches {
		if !b.UpToDate() {
			out = append(out, b)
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
		if t.selectedBranch() == "" && len(t.branches) > 0 {
			t.cursor = t.branches[0].Name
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
		branch, sha, reply := msg.branch, msg.sha, msg.reply
		t.ui.Confirm(
			fmt.Sprintf("CI passed on %s. Push merge commit %s to %s/%s now?",
				branch, housekeeping.ShortSHA(sha), t.ui.Cfg.Org, branch),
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
			name := t.selectedBranch()
			if name == "" {
				return nil, nil
			}
			t.requestUpdate([]housekeeping.FeatureBranch{{Name: name}})
			return nil, nil
		case "u":
			t.requestUpdate(t.behindBranches())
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
		t.ui.SetStatus("no branch is behind main", false)
		return
	}

	var names []string
	for _, b := range branches {
		names = append(names, b.Name)
	}
	text := fmt.Sprintf("Merge main into %s: fork PR, wait for the CI, then ask before pushing?",
		strings.Join(names, ", "))

	t.running = true
	t.runningWhat = names[0]
	if len(names) > 1 {
		t.runningWhat = fmt.Sprintf("%d branches", len(names))
	}
	// Snapshot the verbose flag here, on the event loop: the run command
	// executes on a runtime goroutine, where the v key can flip it
	// concurrently.
	verbose := t.ui.Cfg.Verbose
	t.ui.Confirm(text, func() tea.Msg {
		return t.startUpdate(names, verbose)
	}, func() {
		t.running = false
	})
}

// startUpdate runs the engine over the branches in the background and
// streams its logs into the tab (same pump pattern as the sync tab). The
// verbose flag is snapshotted by the caller on the event loop.
func (t *featureTab) startUpdate(branches []string, verbose bool) tea.Msg {
	eng := t.ui.Eng
	logLabel := "feature update " + branches[0]
	if len(branches) > 1 {
		logLabel = fmt.Sprintf("feature update (%d branches)", len(branches))
	}
	t.ui.Send(logActionMsg{label: logLabel})

	logs := make(chan string, 256)
	go func() {
		var results []housekeeping.FeatureUpdateResult
		okCount := 0
		for _, branch := range branches {
			res, err := eng.UpdateFeatureBranch(context.Background(), branch, housekeeping.FeatureUpdateOptions{
				Verbose: verbose,
				Progress: func(format string, args ...any) {
					logs <- fmt.Sprintf(format, args...)
				},
				ConfirmPush: func(branch, sha string) bool {
					reply := make(chan bool, 1)
					t.ui.Send(featPushConfirmMsg{branch: branch, sha: sha, reply: reply})
					return <-reply
				},
			})
			if err != nil {
				results = append(results, housekeeping.FeatureUpdateResult{
					Branch:  branch,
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
	branch := t.selectedBranch()
	if branch == "" {
		return
	}
	for i := len(t.results) - 1; i >= 0; i-- {
		if t.results[i].Branch == branch && t.results[i].PRURL != "" {
			t.ui.browse(t.results[i].PRURL)
			return
		}
	}
	t.ui.SetStatus("no PR for "+branch+" yet", true)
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
			latest[r.Branch] = r
		}

		b.WriteString(styleHeaderCell.Render(" BRANCH") + "\n")
		for _, fb := range t.branches {
			marker := "  "
			if fb.Name == t.selectedBranch() {
				marker = styleCursor.Render("▸ ")
			}
			line := marker + cell(fb.Name, 30) + " " +
				styleDim.Render(cell(housekeeping.ShortSHA(fb.Head), 9)) + " "
			if fb.UpToDate() {
				line += styleOK.Render("up to date")
			} else {
				line += styleWarn.Render(fmt.Sprintf("%d behind main · %d ahead", fb.Behind, fb.Ahead))
			}
			if r, ok := latest[fb.Name]; ok {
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
			b.WriteString("  " + cell(r.Branch, 30) + " " + line + "\n")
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
