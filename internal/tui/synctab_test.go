package tui

import (
	"strings"
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func TestSyncPromptListsRepos(t *testing.T) {
	stub := newUIStub()
	tab := newSyncTab(stub.ui)
	tab.plan = &housekeeping.SyncPlan{Branch: "main", Items: []housekeeping.SyncItem{
		{Repo: "openslides-autoupdate", Kind: housekeeping.PinGo,
			HeadBranch: "dep/update-go-main", Action: housekeeping.ActionCreatePR},
		{Repo: "openslides-client", Kind: housekeeping.PinGoMeta,
			HeadBranch: "dep/update-go-meta-main", Action: housekeeping.ActionUpdatePR},
		{Repo: "openslides-icc", Kind: housekeeping.PinMeta,
			HeadBranch: "dep/update-meta-main", Action: housekeeping.ActionSkip,
			SkipReason: "up to date"},
	}}
	tab.requestExecute()
	if stub.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub.confirmed)
	}
	// Every actionable repo gets a bullet naming its kind and head branch;
	// skipped repos stay out.
	for _, want := range []string{
		"2 actionable",
		"  • openslides-autoupdate — go via dep/update-go-main",
		"  • openslides-client — go+meta via dep/update-go-meta-main",
	} {
		if !strings.Contains(stub.lastText, want) {
			t.Errorf("confirmation misses %q:\n%s", want, stub.lastText)
		}
	}
	if strings.Contains(stub.lastText, "openslides-icc") {
		t.Errorf("skipped repo listed in the confirmation:\n%s", stub.lastText)
	}

	// A single actionable item keeps the one-line form.
	stub2 := newUIStub()
	tab.ui = stub2.ui
	tab.plan = &housekeeping.SyncPlan{Branch: "main", Items: []housekeeping.SyncItem{
		{Repo: "openslides-autoupdate", Kind: housekeeping.PinGo,
			HeadBranch: "dep/update-go-main", Action: housekeeping.ActionCreatePR},
	}}
	tab.requestExecute()
	if strings.Contains(stub2.lastText, "•") {
		t.Errorf("single item got a bullet list: %q", stub2.lastText)
	}
}
