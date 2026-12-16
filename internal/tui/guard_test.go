package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// uiStub is a UI that records statuses and confirmations without running
// them, so the action guards can be tested without a live engine.
type uiStub struct {
	ui        *UI
	statuses  []string
	confirmed int
	lastText  string
	cancel    func()
}

func newUIStub() *uiStub {
	s := &uiStub{}
	s.ui = &UI{
		Cfg:  config.Default(),
		Log:  newActivityLog(),
		Send: func(tea.Msg) {},
		SetStatus: func(msg string, isErr bool) {
			s.statuses = append(s.statuses, msg)
		},
		Confirm: func(text string, run tea.Cmd, cancel func()) {
			s.confirmed++
			s.lastText = text
			s.cancel = cancel
		},
	}
	return s
}

func keyRune(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

func TestPRSBusyGuardsDoubleMerge(t *testing.T) {
	stub := newUIStub()
	tab := newPRsTab(stub.ui)
	tab.entries = []housekeeping.PRWithChecks{{
		Info:   ghserv.PRInfo{Repo: "openslides-client", Number: 5},
		Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess},
	}}

	// While a merge runs, a second merge request is refused.
	tab.busy = "merging"
	tab.requestMerge()
	if stub.confirmed != 0 {
		t.Fatal("second merge confirmation opened while merging")
	}
	if len(stub.statuses) == 0 {
		t.Error("no status reported for the refused merge")
	}
	// Restart is guarded the same way.
	tab.requestRestart()
	if stub.confirmed != 0 {
		t.Fatal("restart confirmation opened while merging")
	}

	// Idle: the confirmation opens, busy goes up immediately (so no second
	// merge can start while the dialog waits), and declining takes it down.
	tab.busy = ""
	tab.requestMerge()
	if stub.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub.confirmed)
	}
	if tab.busy != "merging" {
		t.Errorf("busy = %q while the dialog is open, want merging", tab.busy)
	}
	stub.cancel()
	if tab.busy != "" {
		t.Errorf("busy = %q after cancel, want empty", tab.busy)
	}
}

func TestPRSReloadGuard(t *testing.T) {
	stub := newUIStub()
	tab := newPRsTab(stub.ui)
	tab.loading = true

	// r while loading must not spawn a second refresh (which would run
	// against the nil stub engine).
	_, _ = tab.Update(keyRune('r'))
	if !tab.loading {
		t.Error("loading flag changed by the guarded refresh")
	}
	if len(stub.statuses) != 0 {
		t.Errorf("guarded refresh reported %v", stub.statuses)
	}
}

func TestSyncExecuteGuardsDoubleRun(t *testing.T) {
	stub := newUIStub()
	tab := newSyncTab(stub.ui)

	// Without a plan nothing runs.
	tab.requestExecute()
	if stub.confirmed != 0 {
		t.Fatal("execute without plan opened a confirmation")
	}
	if len(stub.statuses) == 0 || !strings.Contains(stub.statuses[0], "plan") {
		t.Errorf("statuses = %v, want a hint to plan first", stub.statuses)
	}

	// With a plan and a run in flight: no second confirmation.
	tab.plan = &housekeeping.SyncPlan{Branch: "main"}
	tab.running = true
	tab.requestExecute()
	if stub.confirmed != 0 {
		t.Fatal("second execute confirmation opened while running")
	}

	// Idle: the confirmation opens, running goes up immediately and the
	// cancel path takes it back down.
	tab.running = false
	tab.requestExecute()
	if stub.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub.confirmed)
	}
	if !tab.running {
		t.Error("running not set while the confirmation is open")
	}
	stub.cancel()
	if tab.running {
		t.Error("running stuck after cancel")
	}
}

func TestSyncPlanGuard(t *testing.T) {
	stub := newUIStub()
	tab := newSyncTab(stub.ui)

	// While a plan is computing, p dispatches nothing.
	tab.planLoading = true
	_, cmd := tab.Update(keyRune('p'))
	if cmd != nil {
		t.Fatal("plan dispatched while planning")
	}

	tab.planLoading = false
	_, cmd = tab.Update(keyRune('p'))
	if cmd == nil {
		t.Fatal("no plan command while idle")
	}
	// The command is not executed here (it would need a live engine).
}

func TestAlignActionGuards(t *testing.T) {
	stub := newUIStub()
	tab := newAlignTab(stub.ui)
	tab.branches = []string{"main", "dev"}
	tab.cursor = "main"
	tab.checking["main"] = true

	// While a check runs, a and c dispatch nothing (a would spawn a second
	// sweep of report goroutines against the nil stub engine).
	_, cmd := tab.Update(keyRune('a'))
	if cmd != nil {
		t.Fatal("check-all dispatched while a check was in flight")
	}
	if tab.checking["dev"] {
		t.Fatal("check-all armed the other branches while busy")
	}
	_, cmd = tab.Update(keyRune('c'))
	if cmd != nil {
		t.Fatal("recheck dispatched while the branch was already checking")
	}

	// While planning, o and p dispatch nothing.
	tab.checking = map[string]bool{}
	tab.planning = true
	_, cmd = tab.Update(keyRune('o'))
	if cmd != nil {
		t.Fatal("single-PR plan dispatched while planning")
	}
	_, cmd = tab.Update(keyRune('p'))
	if cmd != nil {
		t.Fatal("branch plan dispatched while planning")
	}

	// While syncing, a dispatches nothing either.
	tab.planning = false
	tab.syncing = true
	_, cmd = tab.Update(keyRune('a'))
	if cmd != nil {
		t.Fatal("check-all dispatched while syncing")
	}
	if tab.checking["dev"] {
		t.Error("check-all armed branches while syncing")
	}
}

func TestFeatureUpdateGuards(t *testing.T) {
	stub := newUIStub()
	tab := newFeatureTab(stub.ui)

	// With no branches, x and u report instead of confirming.
	_, _ = tab.Update(keyRune('x'))
	_, _ = tab.Update(keyRune('u'))
	if stub.confirmed != 0 {
		t.Fatal("update confirmation opened without branches")
	}
	if len(stub.statuses) == 0 {
		t.Error("no status reported for the empty branch list")
	}

	// With branches: the confirmation opens and running goes up immediately
	// (so a second run cannot start while the dialog waits). feature/gone
	// is stale (no commits for StaleAfter) and hidden by default.
	tab.branches = []housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/vote", Behind: 3},
		{Repo: "OpenSlides", Name: "feature/other"},
		{Repo: "openslides-client", Name: "feature/gone", Behind: 5,
			LastCommit: time.Now().Add(-2 * tab.ui.Cfg.StaleAfter)},
	}
	_, _ = tab.Update(keyRune('x'))
	if stub.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub.confirmed)
	}
	if !strings.Contains(stub.lastText, "feature/vote") {
		t.Errorf("confirmation text = %q, want the selected branch", stub.lastText)
	}
	if !tab.running {
		t.Error("running not set while the confirmation is open")
	}

	// While running, a second x/u is refused.
	_, _ = tab.Update(keyRune('x'))
	if stub.confirmed != 1 {
		t.Fatal("second update confirmation opened while running")
	}

	// u updates only the visible branches that are behind: feature/other is
	// up to date and feature/gone is stale (hidden), so the confirmation
	// names feature/vote alone.
	stub.cancel()
	if tab.running {
		t.Error("running stuck after cancel")
	}
	_, _ = tab.Update(keyRune('u'))
	if stub.confirmed != 2 {
		t.Fatalf("confirmations = %d, want 2", stub.confirmed)
	}
	if !strings.Contains(stub.lastText, "feature/vote") ||
		strings.Contains(stub.lastText, "feature/other") ||
		strings.Contains(stub.lastText, "feature/gone") {
		t.Errorf("confirmation text = %q, want only the visible behind branch", stub.lastText)
	}
	stub.cancel()

	// s reveals the stale branches; u then includes the stale behind branch.
	_, _ = tab.Update(keyRune('s'))
	if !tab.showStale {
		t.Fatal("s did not reveal the stale branches")
	}
	_, _ = tab.Update(keyRune('u'))
	if stub.confirmed != 3 {
		t.Fatalf("confirmations = %d, want 3", stub.confirmed)
	}
	if !strings.Contains(stub.lastText, "feature/gone") {
		t.Errorf("confirmation text = %q, want the revealed stale branch", stub.lastText)
	}
	stub.cancel()

	// Hiding again reports how many are hidden.
	_, _ = tab.Update(keyRune('s'))
	if tab.showStale {
		t.Fatal("s did not hide the stale branches again")
	}
	if len(stub.statuses) == 0 || !strings.Contains(stub.statuses[len(stub.statuses)-1], "hidden") {
		t.Errorf("statuses = %v, want the hidden-stale report", stub.statuses)
	}
}

func TestFeatureTabViewRenders(t *testing.T) {
	stub := newUIStub()
	tab := newFeatureTab(stub.ui)
	tab.branches = []housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/vote", Head: "2222222222222222222222222222222222222222", Behind: 3, Ahead: 1},
		{Repo: "openslides-client", Name: "feature/vote", Head: "2222222222222222222222222222222222222222"},
		{Repo: "openslides-backend", Name: "feature/gone", Head: "2222222222222222222222222222222222222222",
			LastCommit: time.Now().Add(-2 * tab.ui.Cfg.StaleAfter)},
	}
	tab.results = []housekeeping.FeatureUpdateResult{
		{Repo: "OpenSlides", Branch: "feature/vote", OK: true, Message: "pushed", PRURL: "https://example.test/pr/1"},
	}
	tab.logs = []string{"hello", "world"}

	out := tab.View(100, 30)
	for _, want := range []string{
		"feature/vote", "3 behind", "pushed", "FEATURE BRANCHES",
		"FEATURE/VOTE · 2 REPOS", // grouped by branch name
		"stale: 1 hidden",        // stale category hidden by default
	} {
		if !strings.Contains(out, want) {
			t.Errorf("view misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "feature/gone") {
		t.Errorf("hidden stale branch rendered:\n%s", out)
	}

	// Revealing the stale branches shows the category header and the row.
	tab.showStale = true
	out = tab.View(100, 30)
	for _, want := range []string{"STALE · NO CHANGES FOR", "feature/gone"} {
		if !strings.Contains(out, want) {
			t.Errorf("revealed view misses %q:\n%s", want, out)
		}
	}
}
