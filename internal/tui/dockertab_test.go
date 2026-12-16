package tui

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/dockerreg"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

var ansiStripRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func plainText(s string) string { return ansiStripRe.ReplaceAllString(s, "") }

func dockerEntry(repo string, number int, image, tag string, avail dockerreg.Availability) housekeeping.DockerPRWithChecks {
	return housekeeping.DockerPRWithChecks{
		PRWithChecks: housekeeping.PRWithChecks{
			Info: ghserv.PRInfo{
				Repo:    repo,
				Number:  number,
				Title:   "Bump " + image + " from 1.0 to " + tag,
				BaseRef: "main",
				URL:     fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
				HeadRef: "dependabot/docker/" + image + "-" + tag,
			},
			Checks: &ghserv.CheckSummary{
				State:   ghserv.CheckSuccess,
				Passed:  2,
				Total:   2,
				Details: []ghserv.CheckDetail{{Name: "build", Status: "completed", Conclusion: "success"}},
			},
		},
		Image:        image,
		Tag:          tag,
		PrevTag:      "1.0",
		Mirrors:      []dockerreg.MirrorResult{{Mirror: "https://mirror.example", Avail: avail}},
		Availability: avail,
	}
}

func TestDockerTabRendersEntriesAndSummary(t *testing.T) {
	th := NewTheme(true)
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
		dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
	}
	tab.last = time.Now()

	out := tab.View(th, 120, 16)
	plain := plainText(out)
	for _, want := range []string{
		"2 docker PRs",
		"1 mirrored",
		"1 missing",
		"mirror.example",
		"openslides-client",
		"#6811",
		"node:24.24-alpine",
		"golang:1.27.5-alpine",
		"MIRROR",
		"CHECKS",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("view misses %q:\n%s", want, plain)
		}
	}
}

func TestDockerTabExpandShowsMirrorDetail(t *testing.T) {
	th := NewTheme(true)
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
	}
	tab.expanded[entryKey("openslides-client", 6811)] = true

	out := tab.View(th, 120, 20)
	plain := plainText(out)
	for _, want := range []string{
		"image node:1.0 → node:24.24-alpine",
		"mirror.example has the image",
		"build", // check detail line from checkDetailLines
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("expanded view misses %q:\n%s", want, plain)
		}
	}

	// Collapse via the bound key removes the detail lines again.
	updated, _ := tab.Update(tea.KeyPressMsg{Code: 'h', Text: "h"}, false)
	tab = updated.(*dockerTab)
	out = tab.View(th, 120, 20)
	if strings.Contains(plainText(out), "has the image") {
		t.Errorf("collapsed view still shows mirror detail:\n%s", out)
	}
}

func TestDockerTabFilterByImage(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
		dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
	}

	_, _ = tab.Update(keyRune('/'), false)
	_, _ = tab.Update(tea.PasteMsg{Content: "node"}, false)
	_, _ = tab.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, false)

	got := tab.filteredEntries()
	if len(got) != 1 || got[0].Image != "node" {
		t.Fatalf("filteredEntries after /node = %+v, want only the node PR", got)
	}

	// A locked filter is cleared by a second esc.
	_, _ = tab.Update(tea.KeyPressMsg{Code: tea.KeyEscape}, false)
	if len(tab.filteredEntries()) != 2 {
		t.Errorf("entries after second esc = %d, want 2", len(tab.filteredEntries()))
	}
}

func TestDockerTabLoadedMsgStoresState(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.loading = true

	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	_, _ = tab.Update(dockerLoadedMsg{
		entries: []housekeeping.DockerPRWithChecks{
			dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Unknown),
		},
		at: at,
	}, false)

	if tab.loading {
		t.Error("loading still set after dockerLoadedMsg")
	}
	if len(tab.entries) != 1 || !tab.last.Equal(at) {
		t.Errorf("state after load = %+v / %v", tab.entries, tab.last)
	}

	// Error results surface in the next render.
	_, _ = tab.Update(dockerLoadedMsg{err: errors.New("boom"), at: at}, false)
	if tab.err != "boom" {
		t.Errorf("err = %q, want boom", tab.err)
	}
	out := tab.View(NewTheme(true), 100, 10)
	if len(tab.entries) > 0 && !strings.Contains(plainText(out), "1 docker PR") {
		t.Errorf("stale entries must stay visible on load error:\n%s", out)
	}

	// With no cached entries the error takes over the whole view.
	fresh := newDockerTab(deps)
	_, _ = fresh.Update(dockerLoadedMsg{err: errors.New("boom"), at: at}, false)
	out = fresh.View(NewTheme(true), 100, 10)
	if !strings.Contains(plainText(out), "Failed to load Docker PRs") {
		t.Errorf("error state missing from view:\n%s", out)
	}
}

func TestDockerTabConditionalOnMirrors(t *testing.T) {
	deps := testDeps(t)
	m := newRootModel(deps)
	if len(m.tabs) != 4 {
		t.Fatalf("tabs without mirrors = %d, want 4", len(m.tabs))
	}
	deps.Mirrors = []string{"https://mirror.example"}
	m = newRootModel(deps)
	if len(m.tabs) != 5 {
		t.Fatalf("tabs with mirrors = %d, want 5", len(m.tabs))
	}
	if m.tabs[4].Name() != "Docker" {
		t.Errorf("fifth tab = %q, want Docker", m.tabs[4].Name())
	}
}

func TestDockerTabMouseClickTogglesExpand(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
	}
	tab.lastWidth, tab.lastViewH = 120, 16

	// Summary strip (1) + no filter bar + header (1) → rows start at y=2.
	tab.handleMouseClick(tea.Mouse{Button: tea.MouseLeft, X: 5, Y: 2})
	if !tab.expanded[entryKey("openslides-client", 6811)] {
		t.Error("first click on selected row must expand it")
	}
	tab.handleMouseClick(tea.Mouse{Button: tea.MouseLeft, X: 5, Y: 2})
	if tab.expanded[entryKey("openslides-client", 6811)] {
		t.Error("second click on selected row must collapse it")
	}
}

func TestDockerTabCyclesAvailabilityFilter(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
		dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
		dockerEntry("openslides-meta", 7, "alpine", "3.20", dockerreg.Unknown),
	}

	// f cycles All → Available → Not available → All.
	cycles := []struct {
		want     dockerAvailFilter
		wantN    int
		wantChip string
	}{
		{dockerFilterAvailable, 1, "Available"},
		{dockerFilterMissing, 2, "Not available"},
		{dockerFilterAll, 3, ""},
	}
	for _, c := range cycles {
		updated, cmd := tab.Update(keyRune('f'), false)
		tab = updated.(*dockerTab)
		msg, ok := evalCmd(t, cmd).(statusMsg)
		if !ok {
			t.Fatalf("f did not emit statusMsg")
		}
		if !strings.Contains(msg.text, "Docker filter: "+c.wantChip) {
			t.Errorf("filter status = %q, want mention of %q", msg.text, c.wantChip)
		}
		if tab.availFlt != c.want {
			t.Errorf("availFlt = %v, want %v", tab.availFlt, c.want)
		}
		if got := tab.filteredEntries(); len(got) != c.wantN {
			t.Errorf("filter %v: %d entries, want %d", c.want, len(got), c.wantN)
		}
	}

	// The summary strip shows the active filter chip.
	tab.availFlt = dockerFilterAvailable
	out := plainText(tab.View(NewTheme(true), 120, 16))
	if !strings.Contains(out, "Filter: Available") {
		t.Errorf("summary strip misses filter chip:\n%s", out)
	}
}

func TestDockerTabMergeConfirmFlow(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
	}

	// m on a mergeable entry emits a destructive confirm and sets busy.
	cm, ok := evalCmd(t, tab.requestMerge()).(confirmRequestMsg)
	if !ok || !cm.req.Destructive || !strings.Contains(cm.req.Title, "#6811") {
		t.Fatalf("requestMerge = %+v, want destructive confirm for #6811", cm)
	}
	if tab.busy != "merging" {
		t.Errorf("busy = %q, want merging", tab.busy)
	}
	// A second m while busy is refused.
	if msg, ok := evalCmd(t, tab.requestMerge()).(statusMsg); !ok || !msg.isErr {
		t.Fatalf("second merge while busy = %v, want error status", msg)
	}

	// Cancelling clears busy and keeps the entry.
	updated, _ := tab.Update(cm.req.OnCancel(), false)
	tab = updated.(*dockerTab)
	if tab.busy != "" {
		t.Errorf("busy after cancel = %q, want empty", tab.busy)
	}
	if len(tab.entries) != 1 {
		t.Fatalf("entries after cancel = %d, want 1", len(tab.entries))
	}

	// A successful mergeDoneMsg drops the entry.
	updated, _ = tab.Update(dockerMergeDoneMsg{repo: "openslides-client", number: 6811, sha: "abcdef1234567890"}, false)
	tab = updated.(*dockerTab)
	if len(tab.entries) != 0 {
		t.Errorf("entries after successful merge = %+v, want empty", tab.entries)
	}

	// A failed merge keeps the entry.
	tab.entries = append(tab.entries,
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available))
	updated, _ = tab.Update(dockerMergeDoneMsg{repo: "openslides-client", number: 6811, err: errors.New("boom")}, false)
	tab = updated.(*dockerTab)
	if len(tab.entries) != 1 {
		t.Errorf("entries after failed merge = %+v, want entry kept", tab.entries)
	}
}

func TestDockerTabMergeBlockedWithoutChecks(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	e := dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available)
	e.Checks = nil
	tab.entries = []housekeeping.DockerPRWithChecks{e}

	msg, ok := evalCmd(t, tab.requestMerge()).(statusMsg)
	if !ok || !msg.isErr {
		t.Fatalf("merge without checks = %v, want error status", msg)
	}
	if tab.busy != "" {
		t.Errorf("busy set on blocked merge = %q", tab.busy)
	}
}

func TestDockerTabShowsMainTag(t *testing.T) {
	th := NewTheme(true)
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	e := dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available)
	e.MainTag = "24.21-alpine"
	tab.entries = []housekeeping.DockerPRWithChecks{e}

	// The image column shows the main version with an arrow to the bump.
	out := plainText(tab.View(th, 120, 16))
	if !strings.Contains(out, "node:24.21-alpine → 24.24-alpine") {
		t.Errorf("image column misses main→new arrow:\n%s", out)
	}

	// Expanding adds the explicit main-pin detail line.
	tab.expanded[entryKey("openslides-client", 6811)] = true
	out = plainText(tab.View(th, 120, 20))
	if !strings.Contains(out, "main pins node:24.21-alpine") {
		t.Errorf("detail misses main pin line:\n%s", out)
	}
}

func TestDockerTabMarkingKeys(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
		dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
		dockerEntry("openslides-meta", 7, "alpine", "3.20", dockerreg.Unknown),
	}

	// space marks the selected entry; a second space unmarks it.
	updated, _ := tab.Update(keyRune(' '), false)
	tab = updated.(*dockerTab)
	if !tab.marked[entryKey("openslides-client", 6811)] {
		t.Fatal("space did not mark the selected entry")
	}
	updated, _ = tab.Update(keyRune(' '), false)
	tab = updated.(*dockerTab)
	if len(tab.marked) != 0 {
		t.Fatalf("second space did not unmark: %v", tab.marked)
	}

	// A marks all mergeable visible entries, A again unmarks them.
	updated, cmd := tab.Update(keyRune('A'), false)
	tab = updated.(*dockerTab)
	msg, ok := evalCmd(t, cmd).(statusMsg)
	if !ok || msg.text != "marked 3 ready PRs" {
		t.Fatalf("A status = %+v, want 'marked 3 ready PRs'", msg)
	}
	if len(tab.marked) != 3 {
		t.Fatalf("marked = %d, want 3", len(tab.marked))
	}
	updated, cmd = tab.Update(keyRune('A'), false)
	tab = updated.(*dockerTab)
	msg, _ = evalCmd(t, cmd).(statusMsg)
	if !ok || msg.text != "unmarked 3 ready PRs" || len(tab.marked) != 0 {
		t.Fatalf("second A: status = %+v, marked = %d", msg, len(tab.marked))
	}

	// The footer shows the marked count and the clear-marks key.
	tab.marked[entryKey("openslides-client", 6811)] = true
	found := false
	for _, b := range tab.FooterBindings() {
		if strings.Contains(b.Help().Key, "m") && strings.Contains(b.Help().Desc, "merge (1)") {
			found = true
		}
	}
	if !found {
		t.Errorf("footer misses merge (1) binding: %+v", tab.FooterBindings())
	}

	// x clears all marks.
	updated, cmd = tab.Update(keyRune('x'), false)
	tab = updated.(*dockerTab)
	msg, _ = evalCmd(t, cmd).(statusMsg)
	if !ok || msg.text != "marks cleared" || len(tab.marked) != 0 {
		t.Fatalf("x: status = %+v, marked = %d", msg, len(tab.marked))
	}
}

func TestDockerTabBulkMergeConfirm(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	blocked := dockerEntry("openslides-meta", 7, "alpine", "3.20", dockerreg.Unknown)
	blocked.Checks = nil
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
		dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
		blocked,
	}
	for _, e := range tab.entries {
		tab.marked[entryKey(e.Info.Repo, e.Info.Number)] = true
	}

	// m with marks merges the marked set, not the selected entry.
	cm, ok := evalCmd(t, tab.requestMerge()).(confirmRequestMsg)
	if !ok || !cm.req.Destructive {
		t.Fatalf("requestMerge with marks = %+v, want confirmRequestMsg", cm)
	}
	if !strings.Contains(cm.req.Title, "Merge 2 PRs") {
		t.Errorf("confirm title = %q, want merge of the 2 mergeable PRs", cm.req.Title)
	}
	for _, want := range []string{"openslides-client#6811", "OpenSlides#42", "skipped openslides-meta#7"} {
		if !strings.Contains(cm.req.Body, want) {
			t.Errorf("confirm body misses %q:\n%s", want, cm.req.Body)
		}
	}
	if tab.busy != "merging" {
		t.Errorf("busy = %q, want merging", tab.busy)
	}

	// Cancelling clears busy and keeps every marked entry.
	updated, _ := tab.Update(cm.req.OnCancel(), false)
	tab = updated.(*dockerTab)
	if tab.busy != "" || len(tab.entries) != 3 || len(tab.marked) != 3 {
		t.Errorf("after cancel: busy=%q entries=%d marked=%d", tab.busy, len(tab.entries), len(tab.marked))
	}

	// A successful bulk result drops the merged entries and their marks.
	updated, _ = tab.Update(dockerBulkMergeDoneMsg{
		merged: tab.markedEntries()[:2],
		failed: 0,
		note:   "OpenSlides/OpenSlides#6811 (abcdef123456), OpenSlides/OpenSlides#42 (fedcba654321)",
	}, false)
	tab = updated.(*dockerTab)
	if len(tab.entries) != 1 || tab.entries[0].Info.Number != 7 {
		t.Errorf("entries after bulk merge = %+v, want only #7", tab.entries)
	}
	if len(tab.marked) != 1 || !tab.marked[entryKey("openslides-meta", 7)] {
		t.Errorf("marked after bulk merge = %v, want only #7", tab.marked)
	}
	if tab.busy != "" {
		t.Errorf("busy after bulk merge = %q", tab.busy)
	}
}

func TestDockerTabBulkMergeAllBlocked(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	e := dockerEntry("openslides-meta", 7, "alpine", "3.20", dockerreg.Unknown)
	e.Checks = nil
	tab.entries = []housekeeping.DockerPRWithChecks{e}
	tab.marked[entryKey(e.Info.Repo, e.Info.Number)] = true

	msg, ok := evalCmd(t, tab.requestMerge()).(statusMsg)
	if !ok || !msg.isErr || !strings.Contains(msg.text, "none of the marked PRs can be merged") {
		t.Fatalf("requestMerge all blocked = %v, want error status", msg)
	}
	if tab.busy != "" {
		t.Errorf("busy set on fully blocked bulk merge = %q", tab.busy)
	}
}

func TestDockerTabMarkedRowRendersFlag(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
		dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
	}
	tab.marked[entryKey("OpenSlides", 42)] = true

	out := plainText(tab.View(NewTheme(true), 120, 16))
	if !strings.Contains(out, "● ") {
		t.Errorf("marked row misses flag:\n%s", out)
	}
	// The info label reports the marked count.
	if !strings.Contains(tab.InfoLabel(), "1 marked") {
		t.Errorf("info label = %q, want marked count", tab.InfoLabel())
	}
}

func TestDockerTabPruneMarksOnReload(t *testing.T) {
	deps := testDeps(t)
	deps.Mirrors = []string{"https://mirror.example"}
	tab := newDockerTab(deps)
	tab.entries = []housekeeping.DockerPRWithChecks{
		dockerEntry("openslides-client", 6811, "node", "24.24-alpine", dockerreg.Available),
	}
	tab.marked[entryKey("openslides-client", 6811)] = true
	tab.marked[entryKey("gone", 99)] = true

	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	updated, _ := tab.Update(dockerLoadedMsg{
		entries: []housekeeping.DockerPRWithChecks{
			dockerEntry("OpenSlides", 42, "golang", "1.27.5-alpine", dockerreg.Missing),
		},
		at: at,
	}, false)
	tab = updated.(*dockerTab)
	if len(tab.marked) != 0 {
		t.Errorf("marked after reload = %v, want pruned", tab.marked)
	}
}
