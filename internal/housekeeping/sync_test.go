package housekeeping

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPlanSyncCombined checks that the opt-in combined mode merges a lagging
// go and meta pin of the same repo into one go+meta item, while pins that
// are aligned stay out of the plan and single-lag repos keep separate items.
func TestPlanSyncCombined(t *testing.T) {
	// Both targets are explicit SHAs, so the report only contributes the
	// current pins.
	const (
		wantGo   = "1111111111111111111111111111111111111111"
		wantMeta = "2222222222222222222222222222222222222222"
		oldGo    = "032bf84abcfb032bf84abcfb032bf84abcfb032b"
		oldMeta  = "9999999999999999999999999999999999999999"
	)

	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case pr404(w, r):
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/branches"):
			// The service repos carry the branch.
			writeJSON(w, `[{"name": "feature/vote", "commit": {"sha": "`+oldGo+`"}}]`)
		case r.URL.Path == "/user":
			writeJSON(w, `{"login": "tester"}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls"):
			writeJSON(w, `[]`)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	report := &BranchReport{
		Branch: "feature/vote",
		GoPins: []Pin{
			{Service: "openslides-search-service", Kind: PinGo, SHA: oldGo},
			{Service: "openslides-cli", Kind: PinGo, SHA: wantGo}, // go already aligned
		},
		MetaPins: []Pin{
			{Service: "openslides-search-service", Kind: PinMeta, SHA: oldMeta},
			{Service: "openslides-cli", Kind: PinMeta, SHA: oldMeta}, // meta lags, go does not
		},
	}

	req := SyncRequest{Branch: "feature/vote", GoTarget: wantGo, MetaTarget: wantMeta, Combined: true}
	plan, err := eng.PlanSync(context.Background(), req, report)
	if err != nil {
		t.Fatalf("PlanSync: %v", err)
	}

	var combined, cliMeta *SyncItem
	for i, item := range plan.Items {
		switch {
		case item.Repo == "openslides-search-service" && item.Kind == PinGoMeta:
			combined = &plan.Items[i]
		case item.Repo == "openslides-cli" && item.Kind == PinMeta:
			cliMeta = &plan.Items[i]
		case item.Repo == "openslides-search-service":
			t.Errorf("unexpected separate item for the combined repo: %+v", item)
		}
	}
	if combined == nil {
		t.Fatalf("no combined item in plan: %+v", plan.Items)
	}
	if combined.Target != wantGo || combined.MetaTarget != wantMeta {
		t.Errorf("combined targets = %q / %q, want %q / %q", combined.Target, combined.MetaTarget, wantGo, wantMeta)
	}
	if combined.MetaCurrent != oldMeta {
		t.Errorf("combined MetaCurrent = %q, want %q", combined.MetaCurrent, oldMeta)
	}
	if combined.HeadBranch != "dep/update-go-meta-feature/vote" {
		t.Errorf("HeadBranch = %q", combined.HeadBranch)
	}
	if combined.Action != ActionCreatePR {
		t.Errorf("Action = %q, want %q", combined.Action, ActionCreatePR)
	}
	// cli lags only on meta: it must stay a separate meta item.
	if cliMeta == nil {
		t.Errorf("no separate meta item for openslides-cli: %+v", plan.Items)
	}
}

// TestPlanSyncNotCombinedByDefault verifies the default plan still opens one
// PR per diverging pin when Combined is off.
func TestPlanSyncNotCombinedByDefault(t *testing.T) {
	const (
		wantGo   = "1111111111111111111111111111111111111111"
		wantMeta = "2222222222222222222222222222222222222222"
		oldGo    = "032bf84abcfb032bf84abcfb032bf84abcfb032b"
		oldMeta  = "9999999999999999999999999999999999999999"
	)

	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case pr404(w, r):
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/branches"):
			writeJSON(w, `[{"name": "feature/vote", "commit": {"sha": "`+oldGo+`"}}]`)
		case r.URL.Path == "/user":
			writeJSON(w, `{"login": "tester"}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls"):
			writeJSON(w, `[]`)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	report := &BranchReport{
		Branch: "feature/vote",
		GoPins: []Pin{{Service: "openslides-search-service", Kind: PinGo, SHA: oldGo}},
		MetaPins: []Pin{
			{Service: "openslides-search-service", Kind: PinMeta, SHA: oldMeta},
		},
	}

	plan, err := eng.PlanSync(context.Background(),
		SyncRequest{Branch: "feature/vote", GoTarget: wantGo, MetaTarget: wantMeta}, report)
	if err != nil {
		t.Fatalf("PlanSync: %v", err)
	}
	if len(plan.Items) != 2 {
		t.Fatalf("got %d items, want 2: %+v", len(plan.Items), plan.Items)
	}
	for _, item := range plan.Items {
		if item.Kind == PinGoMeta {
			t.Errorf("combined item without Combined flag: %+v", item)
		}
	}
}

func TestUpdateMetaPinUsesMetaTargetInCombinedMode(t *testing.T) {
	const (
		goTarget   = "1111111111111111111111111111111111111111"
		metaOld    = "2222222222222222222222222222222222222222"
		metaTarget = "3333333333333333333333333333333333333333"
	)

	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README")
	run("update-index", "--add", "--cacheinfo", "160000,"+metaOld+",meta")
	run("commit", "-m", "init")

	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {})
	item := SyncItem{
		Repo:        "openslides-client",
		Kind:        PinGoMeta,
		Target:      goTarget,
		MetaCurrent: metaOld,
		MetaTarget:  metaTarget,
	}
	if err := eng.updateMetaPin(context.Background(), dir, item, SyncOptions{}); err != nil {
		t.Fatalf("updateMetaPin: %v", err)
	}

	got := run("ls-files", "-s", "meta")
	if !strings.Contains(got, metaTarget) || strings.Contains(got, goTarget) {
		t.Fatalf("meta gitlink = %q, want %s (must not write goTarget %s)", got, metaTarget, goTarget)
	}
}

func TestFindOwnUpdatePRRequiresLoginForForks(t *testing.T) {
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message": "Bad credentials"}`))
			return
		}
		t.Errorf("unexpected request %s %s (must not fall back to matching bot PRs)", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})

	if _, err := eng.findOwnUpdatePR(context.Background(), "openslides-client", "dep/update-go-main"); err == nil {
		t.Fatal("expected error when UserLogin fails with ForkPRs enabled")
	}
}
