package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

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

	got := replaceRepoEntries(old, "openslides-client", []housekeeping.PRWithChecks{
		pr("openslides-client", 5),
	})
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(got), got)
	}
	if got[0].Info.Repo != "openslides-go" || got[0].Info.Number != 3 {
		t.Errorf("first entry = %s#%d, want openslides-go#3 (dependency tier 1 before service)", got[0].Info.Repo, got[0].Info.Number)
	}
	if got[1].Info.Repo != "openslides-client" || got[1].Info.Number != 5 {
		t.Errorf("second entry = %s#%d, want openslides-client#5", got[1].Info.Repo, got[1].Info.Number)
	}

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

	got := replaceRepoEntries(old, "openslides-search", []housekeeping.PRWithChecks{
		prOn("openslides-search", 508, "main"),
		prOn("openslides-search", 9, "feature/vote"),
	})
	want := []string{
		"openslides-autoupdate#1516",
		"openslides-search#508",
		"openslides-client#10",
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
	tab := newPRsTab(testDeps(t))
	tab.entries = []housekeeping.PRWithChecks{
		pr("openslides-client", 1),
		pr("openslides-search-service", 2),
		pr("openslides-vote-service", 3),
	}

	tab.cursor = 1
	targets := tab.restartTargets()
	if len(targets) != 1 || targets[0].Info.Number != 2 {
		t.Fatalf("cursor target = %+v, want search-service#2", targets)
	}

	tab.marked[entryKey("openslides-vote-service", 3)] = true
	tab.marked[entryKey("openslides-client", 1)] = true
	targets = tab.restartTargets()
	if len(targets) != 2 || targets[0].Info.Number != 1 || targets[1].Info.Number != 3 {
		t.Fatalf("marked targets = %+v, want #1 and #3 in list order", targets)
	}

	empty := newPRsTab(testDeps(t))
	if got := empty.restartTargets(); len(got) != 0 {
		t.Fatalf("empty tab targets = %+v, want none", got)
	}
}

func TestPRSColumnsFitTerminal(t *testing.T) {
	repo, title, checks := prsColumns(120)
	if repo != 26 || title != 60 || checks != 18 {
		t.Errorf("wide columns = %d/%d/%d, want 26/60/18", repo, title, checks)
	}

	for _, width := range []int{48, 56, 64, 72, 80} {
		repo, title, checks := prsColumns(width)
		total := 1 + 4 + repo + 6 + title + checks + 4
		if total > width {
			t.Errorf("columns %d/%d/%d overflow width %d (total %d)", repo, title, checks, width, total)
		}
		if title < prsMinTitle {
			t.Errorf("title column %d below floor %d at width %d", title, prsMinTitle, width)
		}
		if repo < 12 || checks < 8 {
			t.Errorf("column collapsed: repo=%d checks=%d at width %d", repo, checks, width)
		}
	}
}

func TestPRSPositionIndicator(t *testing.T) {
	now := time.Now()
	tab := newPRsTab(testDeps(t))
	tab.entries = []housekeeping.PRWithChecks{pr("a", 1), pr("a", 2), pr("b", 3)}
	tab.last = now

	if got := tab.InfoLabel(); !strings.HasPrefix(got, "1/3") {
		t.Errorf("initial position label = %q, want 1/3 prefix", got)
	}
	tab.cursor = 2
	if got := tab.InfoLabel(); !strings.HasPrefix(got, "3/3") {
		t.Errorf("cursor label = %q, want 3/3 prefix", got)
	}
	if !strings.Contains(tab.InfoLabel(), "updated") {
		t.Errorf("position label lost timestamp: %q", tab.InfoLabel())
	}
	tab.busy = "restarting"
	if got := tab.InfoLabel(); got != "restarting…" {
		t.Errorf("busy label = %q, want progress", got)
	}
	empty := newPRsTab(testDeps(t))
	empty.last = now
	if got := empty.InfoLabel(); strings.Contains(got, "/") {
		t.Errorf("empty tab shows a position: %q", got)
	}
}

func TestPRSGroupHeaderCountsFixedGrammar(t *testing.T) {
	th := NewTheme(true)
	tab := newPRsTab(testDeps(t))
	tab.entries = []housekeeping.PRWithChecks{
		prOn("a", 1, "main"),
		prOn("b", 2, "main"),
		prOn("d", 4, "main"),
		prOn("c", 3, "stable/4"),
	}
	out := tab.View(th, 120, 14)
	if !strings.Contains(out, "MAIN · 3 PRs") {
		t.Errorf("group header misses fixed plural PRs:\n%s", out)
	}
	if !strings.Contains(out, "STABLE/4 · 1 PR") {
		t.Errorf("single-entry group header wrong:\n%s", out)
	}
	if n := strings.Count(out, "MAIN ·"); n != 1 {
		t.Errorf("main group header appears %d times, want 1", n)
	}
}

func TestPRSFilterAndMarkReady(t *testing.T) {
	tab := newPRsTab(testDeps(t))
	tab.entries = []housekeeping.PRWithChecks{
		{
			Info:   ghserv.PRInfo{Repo: "openslides-client", Number: 1, Title: "Update go", BaseRef: "main"},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 3},
		},
		{
			Info:   ghserv.PRInfo{Repo: "openslides-backend", Number: 2, Title: "Update meta", BaseRef: "main"},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckFailure, Failed: 1, Total: 2},
		},
		{
			Info:   ghserv.PRInfo{Repo: "openslides-vote", Number: 3, Title: "Update go", BaseRef: "main"},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 2},
		},
	}

	// "A" marks all mergeable (ready) PRs, skipping failed ones.
	_, _ = tab.Update(keyRune('A'), false)
	if len(tab.marked) != 2 || !tab.marked["openslides-client#1"] || !tab.marked["openslides-vote#3"] {
		t.Fatalf("marked after A = %+v, want #1 and #3", tab.marked)
	}
	// Pressing "A" again unmarks them.
	_, _ = tab.Update(keyRune('A'), false)
	if len(tab.marked) != 0 {
		t.Fatalf("marked after second A = %+v, want empty", tab.marked)
	}

	// "f" cycles status filter to Ready.
	_, _ = tab.Update(keyRune('f'), false)
	if tab.statusFlt != prFilterReady {
		t.Fatalf("statusFlt = %v, want Ready", tab.statusFlt)
	}
	if got := len(tab.filteredEntries()); got != 2 {
		t.Errorf("filtered Ready len = %d, want 2", got)
	}

	// "/" live filter narrows further.
	_, _ = tab.Update(keyRune('/'), false)
	_, _ = tab.Update(tea.PasteMsg{Content: "vote"}, false)
	_, _ = tab.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, false)
	if got := tab.filteredEntries(); len(got) != 1 || got[0].Info.Repo != "openslides-vote" {
		t.Errorf("filteredEntries after /vote = %+v", got)
	}
}

func TestPRSOverflowKeepsCursorVisible(t *testing.T) {
	th := NewTheme(true)
	tab := newPRsTab(testDeps(t))
	for i := 1; i <= 30; i++ {
		tab.entries = append(tab.entries, prOn(fmt.Sprintf("repo-%02d", i), i, "main"))
	}
	tab.cursor = 20
	out := tab.View(th, 100, 10)
	if !strings.Contains(out, "more above") || !strings.Contains(out, "more below") {
		t.Errorf("clipped middle list misses overflow hints:\n%s", out)
	}
	if !strings.Contains(out, "repo-21") {
		t.Errorf("cursor row repo-21 clipped behind overflow indicator:\n%s", out)
	}
	if n := lipgloss.Height(out); n > 10 {
		t.Errorf("view is %d lines, want at most 10", n)
	}
}

func TestPRSOrderWarningsAndGroupHints(t *testing.T) {
	th := NewTheme(true)
	tab := newPRsTab(testDeps(t))
	tab.entries = []housekeeping.PRWithChecks{
		{
			Info:   ghserv.PRInfo{Repo: "openslides-go", Number: 10, BaseRef: "main", HeadRef: "dep/update-meta-main"},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 2},
		},
		{
			Info:   ghserv.PRInfo{Repo: "openslides-autoupdate-service", Number: 20, BaseRef: "main", HeadRef: "dep/update-go-main"},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 2},
		},
		{
			Info:   ghserv.PRInfo{Repo: "openslides-client", Number: 30, BaseRef: "feature/vote", HeadRef: "dep/update-meta-feature/vote"},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 2},
		},
	}
	tab.wf = workflowSnapshot{
		Features: []housekeeping.FeatureBranch{
			{Repo: "openslides-client", Name: "feature/vote", Behind: 4},
		},
		FeaturesLoaded: true,
	}

	out := tab.View(th, 120, 18)
	if !strings.Contains(out, "merge openslides-go meta first") {
		t.Errorf("MAIN group header missing go-meta hint:\n%s", out)
	}
	if !strings.Contains(out, "behind main") {
		t.Errorf("FEATURE/VOTE group header missing behind-main warning:\n%s", out)
	}

	// Selecting the service go PR and pressing m warns about openslides-go#10.
	tab.cursor = 1
	cm := evalCmd(t, tab.requestMerge()).(confirmRequestMsg)
	if !strings.Contains(cm.req.Body, "Order warning:") || !strings.Contains(cm.req.Body, "openslides-go#10") {
		t.Errorf("merge confirm missing order warning:\n%s", cm.req.Body)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	// Jumping with F on feature/vote emits openInFeaturesMsg.
	tab.cursor = 2
	_, cmd := tab.Update(keyRune('F'), false)
	fm, ok := evalCmd(t, cmd).(openInFeaturesMsg)
	if !ok || fm.branch != "feature/vote" {
		t.Fatalf("F did not emit openInFeaturesMsg(feature/vote): %+v", fm)
	}
}
