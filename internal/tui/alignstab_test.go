package tui

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func TestPinMarkToggleAndScope(t *testing.T) {
	tab := newAlignTab(testDeps(t))
	tab.branches = []string{"main", "feature/vote"}
	tab.cursor = "main"

	goPin := housekeeping.Pin{Service: "openslides-search", Kind: housekeeping.PinGo}
	metaPin := housekeeping.Pin{Service: "openslides-search", Kind: housekeeping.PinMeta}

	tab.togglePinMarked(goPin)
	if n := tab.markedForBranch("main"); n != 1 {
		t.Fatalf("marked on main = %d, want 1", n)
	}
	tab.togglePinMarked(goPin)
	if n := tab.markedForBranch("main"); n != 0 {
		t.Fatalf("marked after untoggle = %d, want 0", n)
	}

	tab.togglePinMarked(goPin)
	tab.togglePinMarked(metaPin)
	tab.cursor = "feature/vote"
	tab.togglePinMarked(goPin)
	if n := tab.markedForBranch("main"); n != 2 {
		t.Errorf("marked on main = %d, want 2", n)
	}
	if n := tab.markedForBranch("feature/vote"); n != 1 {
		t.Errorf("marked on feature/vote = %d, want 1", n)
	}

	tab.clearMarksForBranch("main")
	if n := tab.markedForBranch("main"); n != 0 {
		t.Errorf("marked on main after clear = %d, want 0", n)
	}
	if n := tab.markedForBranch("feature/vote"); n != 1 {
		t.Errorf("marked on feature/vote after clearing main = %d, want 1", n)
	}
}

func TestFilterPlanItemsByMarks(t *testing.T) {
	items := []housekeeping.SyncItem{
		{Repo: "openslides-search", Kind: housekeeping.PinGo},
		{Repo: "openslides-client", Kind: housekeeping.PinMeta},
		{Repo: "openslides-backend", Kind: housekeeping.PinGo},
	}

	if got := filterPlanItems(items, "main", nil); len(got) != 3 {
		t.Fatalf("nil marks kept %d items, want 3", len(got))
	}

	marks := map[string]bool{
		pinMarkKey("main", "openslides-search", housekeeping.PinGo):  true,
		pinMarkKey("main", "openslides-backend", housekeeping.PinGo): true,
	}
	got := filterPlanItems(items, "main", marks)
	if len(got) != 2 || got[0].Repo != "openslides-search" || got[1].Repo != "openslides-backend" {
		t.Errorf("wrong items kept: %+v", got)
	}

	other := map[string]bool{
		pinMarkKey("stable/4.3.x", "openslides-search", housekeeping.PinGo): true,
	}
	if got := filterPlanItems(items, "main", other); len(got) != 0 {
		t.Fatalf("other-branch marks kept %d items, want 0", len(got))
	}
}

func TestAlignReloadBranches(t *testing.T) {
	tab := newAlignTab(testDeps(t))

	_, cmd := tab.Update(keyRune('r'), false)
	if cmd == nil {
		t.Fatal("r did not dispatch a branch load")
	}
	if !tab.loading {
		t.Error("reload did not set loading flag")
	}

	_, cmd2 := tab.Update(keyRune('r'), false)
	if cmd2 != nil {
		t.Error("second reload dispatched while loading")
	}
}

func TestAlignCheckAllWhileLoading(t *testing.T) {
	tab := newAlignTab(testDeps(t))
	tab.loading = true
	tab.branches = []string{"main"}

	if _, cmd := tab.Update(keyRune('a'), false); cmd != nil {
		t.Error("check-all dispatched while branch list was loading")
	}
}

func TestAlignOpenPRAndSendToSync(t *testing.T) {
	tab := newAlignTab(testDeps(t))
	tab.branches = []string{"main"}
	tab.cursor = "main"
	tab.reports["main"] = &housekeeping.BranchReport{
		Branch: "main",
		GoPins: []housekeeping.Pin{
			{Service: "openslides-client", Kind: housekeeping.PinGo, SHA: "1111"},
		},
	}
	tab.prs["main"] = []housekeeping.OpenUpdatePR{
		{Repo: "openslides-client", Number: 6805, Kind: housekeeping.PinGo, URL: "https://github.com/OpenSlides/openslides-client/pull/6805"},
	}

	// "o" opens the in-flight PR in browser.
	_, cmd := tab.Update(keyRune('o'), false)
	msg, ok := evalCmd(t, cmd).(openURLMsg)
	if !ok || !strings.Contains(msg.url, "6805") {
		t.Fatalf("o did not emit openURLMsg for PR #6805: %+v", msg)
	}

	// "S" sends branch to Sync tab.
	_, cmd = tab.Update(keyRune('S'), false)
	syncMsg, ok := evalCmd(t, cmd).(openInSyncMsg)
	if !ok || syncMsg.branch != "main" {
		t.Fatalf("S did not emit openInSyncMsg(main): %+v", syncMsg)
	}
}

func TestAlignSingularPluralMarkedGrammar(t *testing.T) {
	tab := newAlignTab(testDeps(t))

	_, cmd := tab.Update(syncItemMsg{branch: "main", marked: 1}, false)
	sm := evalCmd(t, cmd).(statusMsg)
	if !strings.Contains(sm.text, "1 marked pin needs") {
		t.Errorf("singular grammar wrong: %q", sm.text)
	}

	_, cmd = tab.Update(syncItemMsg{branch: "main", marked: 2}, false)
	sm = evalCmd(t, cmd).(statusMsg)
	if !strings.Contains(sm.text, "2 marked pins need") {
		t.Errorf("plural grammar wrong: %q", sm.text)
	}
}

func TestAlignResponsiveNarrowAndOverflow(t *testing.T) {
	th := NewTheme(true)
	tab := newAlignTab(testDeps(t))
	for i := range 20 {
		b := fmt.Sprintf("branch-%02d", i)
		tab.branches = append(tab.branches, b)
	}
	tab.cursor = "branch-00"
	tab.reports["branch-00"] = &housekeeping.BranchReport{
		Branch: "branch-00",
		GoPins: []housekeeping.Pin{{Service: "openslides-client", Kind: housekeeping.PinGo, SHA: "abcdef123456"}},
	}

	out := tab.View(th, 90, 10)
	if !strings.Contains(out, "more below") {
		t.Errorf("clipped branch list shows no overflow hint:\n%s", out)
	}

	// Narrow < 84 collapses into single-pane drill-down.
	narrowList := tab.View(th, 64, 12)
	if strings.Contains(narrowList, "openslides-client") {
		t.Errorf("narrow list mode rendered detail pane simultaneously:\n%s", narrowList)
	}
	_, _ = tab.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, false)
	narrowDetail := tab.View(th, 64, 12)
	if !strings.Contains(narrowDetail, "openslides-client") || !strings.Contains(narrowDetail, "←") {
		t.Errorf("narrow detail mode missing breadcrumb or pin:\n%s", narrowDetail)
	}
}

func TestAlignPlanPromptBullets(t *testing.T) {
	tab := newAlignTab(testDeps(t))

	_, cmd := tab.Update(syncItemMsg{
		branch: "feature/zitadel",
		items: []housekeeping.SyncItem{
			{Repo: "openslides-client", Kind: housekeeping.PinMeta, Action: housekeeping.ActionCreatePR},
			{Repo: "openslides-go", Kind: housekeeping.PinMeta, Action: housekeeping.ActionCreatePR},
		},
	}, false)
	cm, ok := evalCmd(t, cmd).(confirmRequestMsg)
	if !ok {
		t.Fatalf("expected confirmRequestMsg, got %T", cmd)
	}
	if !strings.Contains(cm.req.Title, "create update PRs on feature/zitadel?") {
		t.Errorf("confirm title = %q", cm.req.Title)
	}
	for _, want := range []string{"  • openslides-client (meta)", "  • openslides-go (meta)"} {
		if !strings.Contains(cm.req.Body, want) {
			t.Errorf("confirm body misses %q:\n%s", want, cm.req.Body)
		}
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	_, cmd2 := tab.Update(syncItemMsg{
		branch: "feature/zitadel",
		items: []housekeeping.SyncItem{
			{Repo: "openslides-client", Branch: "feature/zitadel", Kind: housekeeping.PinMeta, Action: housekeeping.ActionCreatePR},
		},
	}, false)
	cm2 := evalCmd(t, cmd2).(confirmRequestMsg)
	if strings.Contains(cm2.req.Body, "•") {
		t.Errorf("single repo got a bullet list: %q", cm2.req.Body)
	}
	if !strings.Contains(cm2.req.Title, "feature/zitadel — openslides-client (meta)?") {
		t.Errorf("single repo title changed shape: %q", cm2.req.Title)
	}
	_, _ = tab.Update(cm2.req.OnCancel(), false)
}

func TestAlignMetaSectionFirstAndOrderWarnings(t *testing.T) {
	th := NewTheme(true)
	tab := newAlignTab(testDeps(t))
	tab.branches = []string{"feature/vote"}
	tab.cursor = "feature/vote"
	tab.detail = true
	tab.reports["feature/vote"] = &housekeeping.BranchReport{
		Branch:     "feature/vote",
		TargetMeta: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TargetGo:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		MetaPins: []housekeeping.Pin{
			{Service: "openslides-client", Kind: housekeeping.PinMeta, SHA: "111111111111"},
			{Service: "openslides-go", Kind: housekeeping.PinMeta, SHA: "999999999999"},
		},
		GoPins: []housekeeping.Pin{
			{Service: "openslides-autoupdate-service", Kind: housekeeping.PinGo, SHA: "222222222222"},
		},
	}
	tab.wf = workflowSnapshot{
		Features: []housekeeping.FeatureBranch{
			{Repo: "openslides-go", Name: "feature/vote", Behind: 3},
		},
		FeaturesLoaded: true,
	}

	out := tab.View(th, 120, 24)
	metaIdx := strings.Index(out, "openslides-meta")
	goIdx := strings.Index(out, "openslides-go (1 pins)")
	if metaIdx < 0 || goIdx < 0 || metaIdx > goIdx {
		t.Errorf("expected openslides-meta section before openslides-go section:\n%s", out)
	}
	if !strings.Contains(out, "Behind main in Features") {
		t.Errorf("missing behind-main guidance callout:\n%s", out)
	}

	// Planning a service go PR while feature is behind and openslides-go lags on meta warns and sets Destructive.
	_, cmd := tab.Update(syncItemMsg{
		branch: "feature/vote",
		items: []housekeeping.SyncItem{
			{Repo: "openslides-autoupdate-service", Kind: housekeeping.PinGo, Action: housekeeping.ActionCreatePR},
		},
	}, false)
	cm := evalCmd(t, cmd).(confirmRequestMsg)
	if !cm.req.Destructive {
		t.Error("expected out-of-order Pins confirm to set Destructive=true")
	}
	if !strings.Contains(cm.req.Body, "Order warning:") || !strings.Contains(cm.req.Body, "behind main") {
		t.Errorf("confirm body missing order warnings:\n%s", cm.req.Body)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	// "F" jumps to Features filtered to feature/vote.
	_, fCmd := tab.Update(keyRune('F'), false)
	fm, ok := evalCmd(t, fCmd).(openInFeaturesMsg)
	if !ok || fm.branch != "feature/vote" {
		t.Fatalf("F did not emit openInFeaturesMsg(feature/vote): %+v", fm)
	}
}
