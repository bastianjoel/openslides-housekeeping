package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func keyRune(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

func evalCmd(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	return cmd()
}

func TestPRSBusyGuardsDoubleMerge(t *testing.T) {
	deps := testDeps(t)
	tab := newPRsTab(deps)
	tab.entries = []housekeeping.PRWithChecks{{
		Info:   ghserv.PRInfo{Repo: "openslides-client", Number: 5},
		Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess},
	}}

	// While a merge runs, a second merge or restart is refused.
	tab.busy = "merging"
	if msg, ok := evalCmd(t, tab.requestMerge()).(statusMsg); !ok || !msg.isErr {
		t.Fatalf("expected error statusMsg while merging, got %T", msg)
	}
	if msg, ok := evalCmd(t, tab.requestRestart()).(statusMsg); !ok || !msg.isErr {
		t.Fatalf("expected error statusMsg on restart while merging, got %T", msg)
	}

	// Idle: requestMerge emits confirmRequestMsg and sets busy immediately;
	// OnCancel clears busy via prsActionCancelledMsg.
	tab.busy = ""
	msg := evalCmd(t, tab.requestMerge())
	cm, ok := msg.(confirmRequestMsg)
	if !ok {
		t.Fatalf("expected confirmRequestMsg, got %T", msg)
	}
	if !cm.req.Destructive {
		t.Error("merge confirmation should be marked Destructive")
	}
	if tab.busy != "merging" {
		t.Errorf("busy = %q while dialog is open, want merging", tab.busy)
	}
	cancelMsg := cm.req.OnCancel()
	_, _ = tab.Update(cancelMsg, false)
	if tab.busy != "" {
		t.Errorf("busy = %q after cancel, want empty", tab.busy)
	}
}

func TestPRSReloadGuard(t *testing.T) {
	tab := newPRsTab(testDeps(t))
	tab.loading = true

	_, cmd := tab.Update(keyRune('r'), false)
	if cmd != nil {
		t.Fatal("r while loading dispatched a second reload")
	}
	if !tab.loading {
		t.Error("loading flag cleared by guarded refresh")
	}
}

func TestSyncExecuteGuardsDoubleRun(t *testing.T) {
	tab := newSyncTab(testDeps(t))

	// Without a plan, execute refuses with hint.
	msg := evalCmd(t, tab.requestExecute(false))
	sm, ok := msg.(statusMsg)
	if !ok || !strings.Contains(sm.text, "plan") {
		t.Fatalf("expected hint to plan first, got %+v", msg)
	}

	// With a plan and a run in flight, no second confirmation.
	tab.plan = &housekeeping.SyncPlan{Branch: "main", Items: []housekeeping.SyncItem{
		{Repo: "openslides-client", Action: housekeeping.ActionCreatePR},
	}}
	tab.running = true
	if msg := evalCmd(t, tab.requestExecute(false)); msg == nil {
		t.Fatal("expected status error while running")
	} else if _, isConfirm := msg.(confirmRequestMsg); isConfirm {
		t.Fatal("second execute opened confirmation while running")
	}

	// Idle: confirmation opens, running goes up, cancel clears it.
	tab.running = false
	cm, ok := evalCmd(t, tab.requestExecute(false)).(confirmRequestMsg)
	if !ok {
		t.Fatalf("expected confirmRequestMsg, got %T", msg)
	}
	if !tab.running {
		t.Error("running not set while confirmation is open")
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)
	if tab.running {
		t.Error("running stuck after cancel")
	}
}

func TestSyncPlanGuard(t *testing.T) {
	tab := newSyncTab(testDeps(t))

	tab.planLoading = true
	_, cmd := tab.Update(keyRune('p'), false)
	if cmd != nil {
		t.Fatal("plan dispatched while planning")
	}

	tab.planLoading = false
	_, cmd = tab.Update(keyRune('p'), false)
	if cmd == nil {
		t.Fatal("no plan command while idle")
	}
}

func TestAlignActionGuards(t *testing.T) {
	tab := newAlignTab(testDeps(t))
	tab.branches = []string{"main", "dev"}
	tab.cursor = "main"
	tab.checking["main"] = true

	_, cmd := tab.Update(keyRune('a'), false)
	if cmd != nil {
		t.Fatal("check-all dispatched while a check was in flight")
	}
	if tab.checking["dev"] {
		t.Fatal("check-all armed other branches while busy")
	}
	_, cmd = tab.Update(keyRune('c'), false)
	if cmd != nil {
		t.Fatal("recheck dispatched while branch was already checking")
	}

	tab.checking = map[string]bool{}
	tab.planning = true
	if _, cmd := tab.Update(keyRune('p'), false); cmd != nil {
		t.Fatal("plan dispatched while planning")
	}
	if _, cmd := tab.Update(keyRune('P'), false); cmd != nil {
		t.Fatal("branch plan dispatched while planning")
	}

	tab.planning = false
	tab.syncing = true
	if _, cmd := tab.Update(keyRune('a'), false); cmd != nil {
		t.Fatal("check-all dispatched while syncing")
	}
}

func TestFeatureUpdateGuards(t *testing.T) {
	tab := newFeatureTab(testDeps(t))

	// With no branches, u and U report status instead of confirming.
	_, cmdU := tab.Update(keyRune('u'), false)
	_, cmdAll := tab.Update(keyRune('U'), false)
	if _, ok := evalCmd(t, cmdU).(confirmRequestMsg); ok {
		t.Fatal("u opened confirm on empty list")
	}
	if _, ok := evalCmd(t, cmdAll).(confirmRequestMsg); ok {
		t.Fatal("U opened confirm on empty list")
	}

	tab.branches = []housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/vote", Behind: 3},
		{Repo: "OpenSlides", Name: "feature/other"},
		{Repo: "openslides-client", Name: "feature/gone", Behind: 5,
			LastCommit: time.Now().Add(-2 * tab.deps.Cfg.StaleAfter)},
	}

	_, cmd := tab.Update(keyRune('u'), false)
	cm, ok := evalCmd(t, cmd).(confirmRequestMsg)
	if !ok {
		t.Fatalf("expected confirmRequestMsg on u, got %T", cmd)
	}
	if !strings.Contains(cm.req.Title, "feature/vote") {
		t.Errorf("confirm title = %q, want feature/vote", cm.req.Title)
	}
	if !tab.running {
		t.Error("running not set while dialog open")
	}

	// While running, a second u/U is refused.
	_, cmd2 := tab.Update(keyRune('u'), false)
	if _, ok := evalCmd(t, cmd2).(confirmRequestMsg); ok {
		t.Fatal("second update confirmation opened while running")
	}

	// Cancel clears running; U updates only visible behind branches.
	_, _ = tab.Update(cm.req.OnCancel(), false)
	if tab.running {
		t.Error("running stuck after cancel")
	}
	_, cmd = tab.Update(keyRune('U'), false)
	cm, ok = evalCmd(t, cmd).(confirmRequestMsg)
	if !ok {
		t.Fatal("U did not open confirm")
	}
	if !strings.Contains(cm.req.Title, "feature/vote") ||
		strings.Contains(cm.req.Title, "feature/other") ||
		strings.Contains(cm.req.Title, "feature/gone") {
		t.Errorf("U title = %q, want only visible behind branch", cm.req.Title)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	// s reveals stale branches; U then includes feature/gone.
	_, _ = tab.Update(keyRune('s'), false)
	if !tab.showStale {
		t.Fatal("s did not reveal stale branches")
	}
	_, cmd = tab.Update(keyRune('U'), false)
	cm, ok = evalCmd(t, cmd).(confirmRequestMsg)
	if !ok || !strings.Contains(cm.req.Body, "feature/gone") {
		t.Errorf("U after s = %+v, want feature/gone in body", cm)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)
}
