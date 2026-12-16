package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

func TestShortAPIURL(t *testing.T) {
	got := shortAPIURL("https://api.github.com/repos/OpenSlides/openslides-client/branches/main?per_page=100")
	if got != "/repos/OpenSlides/openslides-client/branches/main" {
		t.Errorf("shortAPIURL = %q", got)
	}
	// Non-GitHub hosts stay intact (query still trimmed).
	got = shortAPIURL("https://example.com/x?a=1")
	if got != "https://example.com/x" {
		t.Errorf("shortAPIURL = %q", got)
	}
}

func TestActivityLogPairsRequests(t *testing.T) {
	log := newActivityLog()
	log.addRequest(ghserv.RequestEvent{ID: 7, Start: true, Method: "GET", URL: "https://api.github.com/user"})
	if len(log.lines) != 1 || !log.lines[0].active || log.lines[0].label != "GET /user" {
		t.Fatalf("start line = %+v", log.lines)
	}
	if log.activeCount() != 1 {
		t.Errorf("activeCount = %d, want 1", log.activeCount())
	}

	log.addRequest(ghserv.RequestEvent{ID: 7, Start: false, Status: 200, Elapsed: 150 * time.Millisecond})
	line := log.lines[0]
	if line.active || !line.ok || line.note != "200" {
		t.Errorf("done line = %+v", line)
	}
	if len(log.byID) != 0 {
		t.Errorf("request index not cleaned: %+v", log.byID)
	}

	// A 404 counts as a failed line.
	log.addRequest(ghserv.RequestEvent{ID: 8, Start: true, Method: "GET", URL: "https://api.github.com/x"})
	log.addRequest(ghserv.RequestEvent{ID: 8, Start: false, Status: 404})
	if log.lines[1].ok {
		t.Errorf("404 line marked ok: %+v", log.lines[1])
	}
	// An unknown completion is ignored.
	log.addRequest(ghserv.RequestEvent{ID: 99, Start: false, Status: 200})
	if len(log.lines) != 2 {
		t.Errorf("unknown done added a line: %+v", log.lines)
	}
}

func TestActivityLogActionFinishPicksNewest(t *testing.T) {
	log := newActivityLog()
	log.handleAction(logActionMsg{label: "sync main"})
	log.handleAction(logActionMsg{label: "sync main"})
	// elapsed = finish - start; on coarse clock ticks consecutive calls can
	// land on the same tick, so give the clock a tick to move.
	time.Sleep(2 * time.Millisecond)
	log.handleAction(logActionMsg{label: "sync main", done: true, ok: true, note: "1/1 ok"})

	if !log.lines[0].active {
		t.Error("older same-label line closed instead of the newest")
	}
	last := log.lines[1]
	if last.active || !last.ok || last.note != "1/1 ok" || last.elapsed <= 0 {
		t.Errorf("finished line = %+v", last)
	}
	// Finishing an unknown label changes nothing.
	log.finishAction("nope", true, "")
	if log.activeCount() != 1 {
		t.Errorf("activeCount = %d, want 1", log.activeCount())
	}
}

func TestActivityLogTrimsHistory(t *testing.T) {
	log := newActivityLog()
	for i := 0; i < maxLogLines+10; i++ {
		log.addInfo(fmt.Sprintf("line %d", i))
	}
	if len(log.lines) != maxLogLines {
		t.Fatalf("len = %d, want %d", len(log.lines), maxLogLines)
	}
	if log.lines[0].label != "line 10" {
		t.Errorf("oldest kept line = %q, want line 10", log.lines[0].label)
	}

	// The request index survives the trim: an in-flight request started
	// before the trim still completes on the right line.
	log.addRequest(ghserv.RequestEvent{ID: 3, Start: true, Method: "GET", URL: "https://api.github.com/user"})
	log.addRequest(ghserv.RequestEvent{ID: 3, Start: false, Status: 200})
	last := log.lines[len(log.lines)-1]
	if last.active || !last.ok {
		t.Errorf("trimmed request not completed: %+v", last)
	}
}

func TestRenderLogPaneShowsActiveAndDone(t *testing.T) {
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")
	log := newActivityLog()
	log.handleAction(logActionMsg{label: "check main"})
	log.handleAction(logActionMsg{label: "check main", done: true, ok: true})
	log.addRequest(ghserv.RequestEvent{ID: 1, Start: true, Method: "GET", URL: "https://api.github.com/user"})
	log.addInfo("  creating PR")

	pane := renderLogPane(log, 80, 10, 2)
	plain := ansi.ReplaceAllString(pane, "")
	for _, want := range []string{"activity", "1 in flight", "check main", "GET /user", "creating PR", spinnerFrames[2]} {
		if !strings.Contains(plain, want) {
			t.Errorf("pane misses %q:\n%s", want, plain)
		}
	}
	// The spinner frame of the active request line animates with the index.
	if !strings.Contains(ansi.ReplaceAllString(renderLogPane(log, 80, 10, 3), ""), spinnerFrames[3]) {
		t.Error("spinner frame does not follow the tick index")
	}
}

func TestActivityLogPaneHeight(t *testing.T) {
	log := newActivityLog()
	if got := log.paneHeight(40); got != 3 {
		t.Errorf("empty pane height = %d, want 3", got)
	}
	for i := 0; i < 50; i++ {
		log.addInfo("x")
	}
	if got := log.paneHeight(40); got != 12 {
		t.Errorf("large pane height = %d, want 12 (cap)", got)
	}
	if got := log.paneHeight(8); got != 4 {
		t.Errorf("tight pane height = %d, want 4 (half of 8)", got)
	}
}
