package tui

import (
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
