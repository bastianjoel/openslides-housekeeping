package tui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"charm.land/bubbletea/v2"
	"github.com/google/go-github/v93/github"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// TestFeatureUpdateVerboseToggleNoRace verifies that passing verbose bool
// explicitly into startUpdate has zero data race even while a caller toggles
// log state concurrently under -race.
func TestFeatureUpdateVerboseToggleNoRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message": "Not Found"}`))
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	client, err := github.NewClient(github.WithEnterpriseURLs(srv.URL+"/", srv.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}

	const runs = 24
	done := make(chan struct{}, runs)
	deps := Deps{
		Ctx: context.Background(),
		Eng: housekeeping.NewEngine(ghserv.NewWithClient(cfg, client), cfg),
		Cfg: cfg,
		Send: func(msg tea.Msg) {
			_ = msg
		},
	}

	tab := newFeatureTab(deps)
	logOpen := false
	for range runs {
		logOpen = !logOpen
		verbose := logOpen
		go func() {
			msg := tab.startUpdate([]housekeeping.FeatureBranch{{Repo: "OpenSlides", Name: "feature/vote"}}, verbose)
			for sm, ok := msg.(featStreamMsg); ok; sm, ok = msg.(featStreamMsg) {
				if _, isDone := sm.inner.(featDoneMsg); isDone {
					done <- struct{}{}
					return
				}
				next, more := <-sm.ch
				if !more {
					done <- struct{}{}
					return
				}
				msg = featStreamMsg{ch: sm.ch, inner: next}
			}
			done <- struct{}{}
		}()
		time.Sleep(250 * time.Microsecond)
	}

	deadline := time.After(30 * time.Second)
	for range runs {
		select {
		case <-done:
		case <-deadline:
			t.Fatal("feature update workers did not finish in time")
		}
	}
}

func extractStatusMsg(cmd tea.Cmd) *statusMsg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	switch m := msg.(type) {
	case statusMsg:
		return &m
	case tea.BatchMsg:
		for _, c := range m {
			if c == nil {
				continue
			}
			if sm, ok := c().(statusMsg); ok {
				return &sm
			}
		}
	}
	return nil
}

func TestFeatureDoneStatusErrorFlagRegression(t *testing.T) {
	tab := newFeatureTab(testDeps(t))
	tab.deps.Eng = nil

	// Regression: all updates succeeding must emit isErr=false (not inverted).
	_, cmd := tab.Update(featDoneMsg{
		results: []housekeeping.FeatureUpdateResult{
			{Repo: "OpenSlides", Branch: "feature/vote", OK: true, Message: "pushed"},
		},
	}, false)

	gotStatus := extractStatusMsg(cmd)
	if gotStatus == nil {
		t.Fatal("no statusMsg emitted on featDoneMsg")
	}
	if gotStatus.isErr {
		t.Errorf("all-ok featDoneMsg set isErr=true (status=%q)", gotStatus.text)
	}

	// Partial failure must emit isErr=true.
	_, cmdFail := tab.Update(featDoneMsg{
		results: []housekeeping.FeatureUpdateResult{
			{Repo: "OpenSlides", Branch: "feature/vote", OK: true},
			{Repo: "openslides-client", Branch: "feature/vote", OK: false, Message: "conflict"},
		},
	}, false)
	failStatus := extractStatusMsg(cmdFail)
	if failStatus == nil || !failStatus.isErr {
		t.Errorf("partial failure featDoneMsg did not set isErr=true: %+v", failStatus)
	}
}

func TestFeatureMultiSelectAndPushConfirmFIFO(t *testing.T) {
	tab := newFeatureTab(testDeps(t))
	tab.branches = []housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/a", Behind: 2},
		{Repo: "openslides-client", Name: "feature/b", Behind: 1},
	}
	tab.cursor = tab.branches[0].Key()

	// Mark first branch, move down, mark second branch.
	_, _ = tab.Update(keyRune(' '), false)
	_, _ = tab.Update(keyRune('j'), false)
	_, _ = tab.Update(keyRune(' '), false)
	if len(tab.marked) != 2 {
		t.Fatalf("marked = %d, want 2", len(tab.marked))
	}

	// u updates both marked branches with bullet list confirmation.
	_, cmd := tab.Update(keyRune('u'), false)
	cm := evalCmd(t, cmd).(confirmRequestMsg)
	for _, want := range []string{"2 branches", "  • OpenSlides/feature/a", "  • openslides-client/feature/b"} {
		if !strings.Contains(cm.req.Title+"\n"+cm.req.Body, want) {
			t.Errorf("multi-select confirm misses %q", want)
		}
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	// Push confirm emits destructive confirmRequestMsg routed through root FIFO queue.
	reply := make(chan bool, 1)
	_, pushCmd := tab.Update(featPushConfirmMsg{repo: "OpenSlides", branch: "feature/a", sha: "abcdef123456", reply: reply}, false)
	pushCM := evalCmd(t, pushCmd).(confirmRequestMsg)
	if !pushCM.req.Destructive || pushCM.req.ConfirmLabel != "Push" {
		t.Errorf("push confirm = %+v, want Destructive Push", pushCM.req)
	}
	pushCM.req.OnConfirm()
	if !<-reply {
		t.Error("push OnConfirm did not send true")
	}
}

func TestFeatureTabViewRenders(t *testing.T) {
	th := NewTheme(true)
	tab := newFeatureTab(testDeps(t))
	tab.branches = []housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/vote", Head: "2222222222222222222222222222222222222222", Behind: 3, Ahead: 1},
		{Repo: "openslides-client", Name: "feature/vote", Head: "2222222222222222222222222222222222222222"},
		{Repo: "openslides-backend", Name: "feature/gone", Head: "2222222222222222222222222222222222222222",
			LastCommit: time.Now().Add(-2 * tab.deps.Cfg.StaleAfter)},
	}
	tab.results = []housekeeping.FeatureUpdateResult{
		{Repo: "OpenSlides", Branch: "feature/vote", OK: true, Message: "pushed", PRURL: "https://example.test/pr/1"},
	}

	out := tab.View(th, 100, 30)
	for _, want := range []string{
		"feature/vote", "↓3 ↑1 behind", "pushed", "RESULTS",
		"FEATURE/VOTE · 2 REPOS",
		"1 stale hidden (s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("view misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "feature/gone") {
		t.Errorf("hidden stale branch rendered:\n%s", out)
	}

	tab.showStale = true
	out = tab.View(th, 100, 30)
	for _, want := range []string{"STALE · NO CHANGES FOR", "feature/gone"} {
		if !strings.Contains(out, want) {
			t.Errorf("revealed view misses %q:\n%s", want, out)
		}
	}
}

func TestFeatureTabOrderWarningAndJumps(t *testing.T) {
	tab := newFeatureTab(testDeps(t))
	tab.branches = []housekeeping.FeatureBranch{
		{Repo: "openslides-go", Name: "feature/vote", Behind: 3},
		{Repo: "OpenSlides", Name: "feature/vote", Behind: 2},
	}
	tab.cursor = "OpenSlides/feature/vote"

	// Updating OpenSlides alone while openslides-go is behind warns and defaults to Cancel.
	_, cmd := tab.Update(keyRune('u'), false)
	cm := evalCmd(t, cmd).(confirmRequestMsg)
	if !cm.req.Destructive || !strings.Contains(cm.req.Body, "Order warning:") || !strings.Contains(cm.req.Body, "openslides-go") {
		t.Errorf("expected upstream order warning, got %+v", cm.req)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	// P jumps to Pins; S jumps to Sync.
	_, pCmd := tab.Update(keyRune('P'), false)
	if pm, ok := evalCmd(t, pCmd).(openInPinsMsg); !ok || pm.branch != "feature/vote" {
		t.Fatalf("P did not emit openInPinsMsg(feature/vote): %+v", pm)
	}
	_, sCmd := tab.Update(keyRune('S'), false)
	if sm, ok := evalCmd(t, sCmd).(openInSyncMsg); !ok || sm.branch != "feature/vote" {
		t.Fatalf("S did not emit openInSyncMsg(feature/vote): %+v", sm)
	}
}
