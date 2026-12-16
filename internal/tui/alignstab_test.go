package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func TestPinMarkToggleAndScope(t *testing.T) {
	tab := newAlignTab(nil)
	tab.cursor = "main"

	goPin := housekeeping.Pin{Service: "openslides-search", Kind: housekeeping.PinGo}
	metaPin := housekeeping.Pin{Service: "openslides-search", Kind: housekeeping.PinMeta}

	tab.togglePinMarked(goPin)
	if n := tab.markedForBranch("main"); n != 1 {
		t.Fatalf("marked on main = %d, want 1", n)
	}
	// Toggling the same pin again removes the mark.
	tab.togglePinMarked(goPin)
	if n := tab.markedForBranch("main"); n != 0 {
		t.Fatalf("marked after untoggle = %d, want 0", n)
	}

	// Marks are per branch: another branch keeps its own set.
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

	// Clearing one branch leaves the other intact.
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

	// A nil marks map keeps every item.
	if got := filterPlanItems(items, "main", nil); len(got) != 3 {
		t.Fatalf("nil marks kept %d items, want 3", len(got))
	}

	marks := map[string]bool{
		pinMarkKey("main", "openslides-search", housekeeping.PinGo):  true,
		pinMarkKey("main", "openslides-backend", housekeeping.PinGo): true,
	}
	got := filterPlanItems(items, "main", marks)
	if len(got) != 2 {
		t.Fatalf("marked filter kept %d items, want 2", len(got))
	}
	if got[0].Repo != "openslides-search" || got[1].Repo != "openslides-backend" {
		t.Errorf("wrong items kept: %+v", got)
	}

	// Marks of another branch never match.
	other := map[string]bool{
		pinMarkKey("stable/4.3.x", "openslides-search", housekeeping.PinGo): true,
	}
	if got := filterPlanItems(items, "main", other); len(got) != 0 {
		t.Fatalf("other-branch marks kept %d items, want 0", len(got))
	}
}

func TestAlignReloadBranches(t *testing.T) {
	stub := newUIStub()
	tab := newAlignTab(stub.ui)

	// "r" re-collects the branch list: a branch added upstream only
	// enters the list through this reload (the report refresh does not
	// re-collect branches).
	_, cmd := tab.Update(keyRune('r'))
	if cmd == nil {
		t.Fatal("r did not dispatch a branch load")
	}
	if !tab.loading {
		t.Error("reload did not set the loading flag")
	}
	if len(stub.statuses) == 0 || !strings.Contains(stub.statuses[0], "reloading") {
		t.Errorf("statuses = %v, want a reloading hint", stub.statuses)
	}
	// The command itself is not executed (it needs a live engine).

	// While loading, further reloads are ignored.
	stub.statuses = nil
	if _, cmd := tab.Update(keyRune('r')); cmd != nil {
		t.Error("second reload dispatched while loading")
	}
	if len(stub.statuses) != 0 {
		t.Errorf("guarded reload reported %v", stub.statuses)
	}
}

func TestAlignCheckAllWhileLoading(t *testing.T) {
	stub := newUIStub()
	tab := newAlignTab(stub.ui)
	tab.loading = true
	tab.branches = []string{"main"}

	// "a" is a branch sweep and must not race the initial list load.
	if _, cmd := tab.Update(keyRune('a')); cmd != nil {
		t.Error("check-all dispatched while the branch list was loading")
	}
}

func TestAlignHelpCoversReload(t *testing.T) {
	stub := newUIStub()
	tab := newAlignTab(stub.ui)
	if !strings.Contains(tab.Help(), "r: reload") {
		t.Errorf("help omits reload: %q", tab.Help())
	}
	tab.detail = true
	if !strings.Contains(tab.Help(), "r: reload") {
		t.Errorf("detail help omits reload: %q", tab.Help())
	}
}

func TestAlignBranchOverflow(t *testing.T) {
	stub := newUIStub()
	tab := newAlignTab(stub.ui)
	for i := 0; i < 20; i++ {
		tab.branches = append(tab.branches, fmt.Sprintf("branch-%02d", i))
	}
	out := tab.View(90, 8)
	if !strings.Contains(out, "more below") {
		t.Errorf("clipped branch list shows no overflow hint:\n%s", out)
	}
}

func TestAlignPlanPromptBullets(t *testing.T) {
	stub := newUIStub()
	tab := newAlignTab(stub.ui)

	// Bulk plan (p): one bullet per repo and pin kind.
	_, _ = tab.Update(syncItemMsg{
		branch: "feature/zitadel",
		items: []housekeeping.SyncItem{
			{Repo: "openslides-client", Kind: housekeeping.PinMeta, Action: housekeeping.ActionCreatePR},
			{Repo: "openslides-go", Kind: housekeeping.PinMeta, Action: housekeeping.ActionCreatePR},
		},
	})
	if stub.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub.confirmed)
	}
	for _, want := range []string{
		"create update PRs on feature/zitadel?",
		"  • openslides-client (meta)",
		"  • openslides-go (meta)",
	} {
		if !strings.Contains(stub.lastText, want) {
			t.Errorf("confirmation misses %q:\n%s", want, stub.lastText)
		}
	}
	stub.cancel()

	// A single repo keeps the inline form.
	stub2 := newUIStub()
	tab.ui = stub2.ui
	_, _ = tab.Update(syncItemMsg{
		branch: "feature/zitadel",
		items: []housekeeping.SyncItem{
			{Repo: "openslides-client", Branch: "feature/zitadel", Kind: housekeeping.PinMeta, Action: housekeeping.ActionCreatePR},
		},
	})
	if strings.Contains(stub2.lastText, "•") {
		t.Errorf("single repo got a bullet list: %q", stub2.lastText)
	}
	if !strings.Contains(stub2.lastText, "feature/zitadel — openslides-client (meta)?") {
		t.Errorf("single repo prompt changed shape: %q", stub2.lastText)
	}
}
