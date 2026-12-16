package tui

import (
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func pr(repo string, number int) housekeeping.PRWithChecks {
	return housekeeping.PRWithChecks{Info: ghserv.PRInfo{Repo: repo, Number: number}}
}

func TestReplaceRepoEntries(t *testing.T) {
	old := []housekeeping.PRWithChecks{
		pr("openslides-client", 1),
		pr("openslides-client", 2),
		pr("openslides-go", 3),
	}

	// Merged PRs of the refreshed repo disappear, fresh ones are merged in
	// sorted order, other repos are untouched.
	got := replaceRepoEntries(old, "openslides-client", []housekeeping.PRWithChecks{
		pr("openslides-client", 5),
	})
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(got), got)
	}
	if got[0].Info.Repo != "openslides-client" || got[0].Info.Number != 5 {
		t.Errorf("first entry = %s#%d, want openslides-client#5", got[0].Info.Repo, got[0].Info.Number)
	}
	if got[1].Info.Repo != "openslides-go" || got[1].Info.Number != 3 {
		t.Errorf("second entry = %s#%d, want openslides-go#3", got[1].Info.Repo, got[1].Info.Number)
	}

	// An empty refresh drops the repo's entries entirely.
	got = replaceRepoEntries(old, "openslides-go", nil)
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2", len(got))
	}
	for _, e := range got {
		if e.Info.Repo == "openslides-go" {
			t.Errorf("openslides-go entries not dropped: %+v", e.Info)
		}
	}
}

func TestOpenPRFor(t *testing.T) {
	tab := &alignTab{prs: map[string][]housekeeping.OpenUpdatePR{
		"main": {
			{Repo: "openslides-client", Number: 6805, Kind: housekeeping.PinGo},
			{Repo: "openslides-backend", Number: 12, Kind: housekeeping.PinMeta},
		},
	}}

	if pr := tab.openPRFor("main", "openslides-client", housekeeping.PinGo); pr == nil || pr.Number != 6805 {
		t.Errorf("go PR lookup = %+v, want #6805", pr)
	}
	if pr := tab.openPRFor("main", "openslides-client", housekeeping.PinMeta); pr != nil {
		t.Errorf("wrong kind matched: %+v", pr)
	}
	if pr := tab.openPRFor("stable/4.3.x", "openslides-client", housekeeping.PinGo); pr != nil {
		t.Errorf("wrong branch matched: %+v", pr)
	}
	if pr := tab.openPRFor("main", "openslides-client", ""); pr != nil {
		t.Errorf("empty kind matched: %+v", pr)
	}
}
