package tui

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func pr(repo string, number int) housekeeping.PRWithChecks {
	return housekeeping.PRWithChecks{Info: ghserv.PRInfo{Repo: repo, Number: number}}
}

func prOn(repo string, number int, base string) housekeeping.PRWithChecks {
	e := pr(repo, number)
	e.Info.BaseRef = base
	return e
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

func TestReplaceRepoEntriesGroupsByBase(t *testing.T) {
	old := []housekeeping.PRWithChecks{
		prOn("openslides-search", 507, "main"),
		prOn("openslides-autoupdate", 1516, "main"),
		prOn("openslides-client", 10, "feature/vote"),
	}

	// Fresh entries land in the group of their base branch; groups are
	// ordered main first, then feature branches. The refreshed repo's old
	// entries are replaced, not kept.
	got := replaceRepoEntries(old, "openslides-search", []housekeeping.PRWithChecks{
		prOn("openslides-search", 508, "main"),
		prOn("openslides-search", 9, "feature/vote"),
	})
	want := []string{
		"openslides-autoupdate#1516", // main, repo sort
		"openslides-search#508",
		"openslides-client#10", // feature/vote group
		"openslides-search#9",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := fmt.Sprintf("%s#%d", got[i].Info.Repo, got[i].Info.Number)
		if g != w {
			t.Errorf("entry %d = %s, want %s", i, g, w)
		}
	}
}

func TestRestartTargets(t *testing.T) {
	tab := &prsTab{
		entries: []housekeeping.PRWithChecks{
			pr("openslides-client", 1),
			pr("openslides-search-service", 2),
			pr("openslides-vote-service", 3),
		},
		marked: map[string]bool{},
	}

	// Without marks the PR under the cursor is the target.
	tab.cursor = 1
	targets := tab.restartTargets()
	if len(targets) != 1 || targets[0].Info.Number != 2 {
		t.Fatalf("cursor target = %+v, want search-service#2", targets)
	}

	// Marks win over the cursor, in list order.
	tab.marked[entryKey("openslides-vote-service", 3)] = true
	tab.marked[entryKey("openslides-client", 1)] = true
	targets = tab.restartTargets()
	if len(targets) != 2 || targets[0].Info.Number != 1 || targets[1].Info.Number != 3 {
		t.Fatalf("marked targets = %+v, want #1 and #3 in list order", targets)
	}

	// An empty list has no target.
	empty := &prsTab{marked: map[string]bool{}}
	if got := empty.restartTargets(); len(got) != 0 {
		t.Fatalf("empty tab targets = %+v, want none", got)
	}
}

func TestPipelineLabelStates(t *testing.T) {
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")
	cases := []struct {
		summary *ghserv.CheckSummary
		want    string
	}{
		{nil, "–"},
		{&ghserv.CheckSummary{State: ghserv.CheckNone}, "– none"},
		{&ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 3}, "✔ 3"},
		{&ghserv.CheckSummary{State: ghserv.CheckFailure, Failed: 2, Total: 7}, "✘ 2/7"},
		{&ghserv.CheckSummary{State: ghserv.CheckPending, Pending: 1}, "◐ 1"},
	}
	for _, c := range cases {
		if got := ansi.ReplaceAllString(pipelineLabel(c.summary), ""); got != c.want {
			t.Errorf("pipelineLabel(%+v) = %q, want %q", c.summary, got, c.want)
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
