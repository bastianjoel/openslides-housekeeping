package tui

import (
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

// TestFeatureUpdateVerboseToggleNoRace is the -race regression guard for
// the verbose snapshot: the event loop toggles Cfg.Verbose (the v key)
// while update runs are in flight. Workers snapshot the flag when the run
// starts and must never read the shared config from their own goroutine.
// Before the snapshot fix this raced under -race.
func TestFeatureUpdateVerboseToggleNoRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Fail fast: the flow only needs a worker goroutine that lives a
		// little past the launch loop, so every answer is a 404.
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

	stub := newUIStub()
	stub.ui.Eng = housekeeping.NewEngine(ghserv.NewWithClient(cfg, client), cfg)

	const runs = 24
	done := make(chan struct{}, runs)
	stub.ui.Send = func(msg tea.Msg) {
		if _, ok := msg.(featDoneMsg); ok {
			done <- struct{}{}
		}
	}

	tab := newFeatureTab(stub.ui)
	// Flip the flag on this ("event loop") goroutine while spawning runs:
	// every worker must see the flag snapshotted on the event loop, never
	// read the shared config from a runtime goroutine. The runs go into
	// their own goroutines because startUpdate blocks on the first log
	// pump — in the real app the runtime executes the command.
	for i := 0; i < runs; i++ {
		stub.ui.Cfg.Verbose = !stub.ui.Cfg.Verbose
		verbose := stub.ui.Cfg.Verbose
		go func() {
			_ = tab.startUpdate([]housekeeping.FeatureBranch{{Repo: "OpenSlides", Name: "feature/vote"}}, verbose)
		}()
		time.Sleep(250 * time.Microsecond)
	}

	// Wait for the workers so a late race cannot slip past the detector
	// after the test returns.
	deadline := time.After(30 * time.Second)
	for i := 0; i < runs; i++ {
		select {
		case <-done:
		case <-deadline:
			t.Fatal("feature update workers did not finish in time")
		}
	}
}

func TestFeatureUpdatePromptBullets(t *testing.T) {
	stub := newUIStub()
	tab := newFeatureTab(stub.ui)

	// A single branch keeps the one-line form.
	tab.requestUpdate([]housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/a", Behind: 2},
	})
	if stub.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub.confirmed)
	}
	if strings.Contains(stub.lastText, "•") {
		t.Errorf("single branch got a bullet list: %q", stub.lastText)
	}
	stub.cancel() // the flag goes up with the dialog; take it back down

	// Several branches list one bullet per repo/branch.
	stub2 := newUIStub()
	tab.ui = stub2.ui
	tab.requestUpdate([]housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/a", Behind: 2},
		{Repo: "openslides-client", Name: "feature/b", Behind: 1},
	})
	if stub2.confirmed != 1 {
		t.Fatalf("confirmations = %d, want 1", stub2.confirmed)
	}
	for _, want := range []string{
		"2 branches",
		"  • OpenSlides/feature/a",
		"  • openslides-client/feature/b",
	} {
		if !strings.Contains(stub2.lastText, want) {
			t.Errorf("confirmation misses %q:\n%s", want, stub2.lastText)
		}
	}
}
