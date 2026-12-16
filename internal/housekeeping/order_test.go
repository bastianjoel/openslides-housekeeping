package housekeeping

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

func TestSortFeatureBranchesDependencyOrder(t *testing.T) {
	cfg := config.Default()
	branches := []FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/vote"},
		{Repo: "openslides-vote-service", Name: "feature/vote"},
		{Repo: "openslides-go", Name: "feature/vote"},
		{Repo: "openslides-client", Name: "feature/vote"},
		{Repo: "openslides-meta", Name: "feature/vote"},
	}
	SortFeatureBranches(cfg, branches)

	want := []string{
		"openslides-meta",
		"openslides-go",
		"openslides-client",
		"openslides-vote-service",
		"OpenSlides",
	}
	for i, w := range want {
		if branches[i].Repo != w {
			t.Errorf("pos %d = %s, want %s (full=%+v)", i, branches[i].Repo, w, branches)
		}
	}
}

func TestSortSyncItemsAndPRsDependencyOrder(t *testing.T) {
	cfg := config.Default()
	items := []SyncItem{
		{Repo: "OpenSlides", Kind: PinGo},
		{Repo: "openslides-autoupdate-service", Kind: PinGo},
		{Repo: "openslides-client", Kind: PinMeta},
		{Repo: "openslides-search-service", Kind: PinGoMeta},
		{Repo: "openslides-go", Kind: PinMeta},
	}
	SortSyncItems(cfg, items)

	wantRepos := []string{
		"openslides-go",
		"openslides-client",
		"openslides-search-service",
		"openslides-autoupdate-service",
		"OpenSlides",
	}
	for i, w := range wantRepos {
		if items[i].Repo != w {
			t.Errorf("sync item %d = %s, want %s", i, items[i].Repo, w)
		}
	}

	prs := []PRWithChecks{
		{Info: ghserv.PRInfo{Repo: "OpenSlides", Number: 10, BaseRef: "main", Title: "Update openslides-go"}},
		{Info: ghserv.PRInfo{Repo: "openslides-autoupdate-service", Number: 20, BaseRef: "main", HeadRef: "dep/update-go-main"}},
		{Info: ghserv.PRInfo{Repo: "openslides-client", Number: 30, BaseRef: "main", HeadRef: "dep/update-meta-main"}},
		{Info: ghserv.PRInfo{Repo: "openslides-go", Number: 40, BaseRef: "main", HeadRef: "dep/update-meta-main"}},
	}
	SortPRsByDependency(cfg, prs)
	wantPRs := []string{"openslides-go#40", "openslides-client#30", "openslides-autoupdate-service#20", "OpenSlides#10"}
	for i, w := range wantPRs {
		got := prMapKey(prs[i].Info.Repo, prs[i].Info.Number)
		if got != w {
			t.Errorf("pr %d = %s, want %s", i, got, w)
		}
	}
}

func TestUpstreamBehindForUpdate(t *testing.T) {
	cfg := config.Default()
	all := []FeatureBranch{
		{Repo: "openslides-meta", Name: "feature/vote", Behind: 2},
		{Repo: "openslides-go", Name: "feature/vote", Behind: 3},
		{Repo: "openslides-client", Name: "feature/vote", Behind: 1},
		{Repo: "OpenSlides", Name: "feature/vote", Behind: 4},
	}

	// Selecting only OpenSlides warns about meta, go, and client.
	up := UpstreamBehindForUpdate(cfg, []FeatureBranch{all[3]}, all)
	if len(up) != 3 || up[0].Repo != "openslides-meta" || up[1].Repo != "openslides-go" || up[2].Repo != "openslides-client" {
		t.Errorf("upstream for OpenSlides = %+v", up)
	}

	// Selecting all behind repos yields no missing upstream warnings.
	if upAll := UpstreamBehindForUpdate(cfg, all, all); len(upAll) != 0 {
		t.Errorf("expected no warnings when full batch selected, got %+v", upAll)
	}
}

func TestPinOrderWarnings(t *testing.T) {
	cfg := config.Default()
	features := []FeatureBranch{
		{Repo: "openslides-go", Name: "feature/vote", Behind: 3},
		{Repo: "openslides-client", Name: "feature/vote", Behind: 0},
	}
	report := &BranchReport{
		Branch:     "feature/vote",
		TargetMeta: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TargetGo:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		MetaPins: []Pin{
			{Service: "openslides-go", Kind: PinMeta, SHA: "9999999999999999999999999999999999999999"},
		},
		GoPins: []Pin{
			{Service: "openslides-autoupdate-service", Kind: PinGo, SHA: "111111111111"},
		},
	}

	// 1) Planning service go pin alongside behind feature + lagging go meta pin.
	items := []SyncItem{
		{Repo: "openslides-autoupdate-service", Kind: PinGo, Action: ActionCreatePR},
	}
	warnings := PinOrderWarnings(cfg, "feature/vote", items, report, nil, features)
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings %v, want 2", len(warnings), warnings)
	}
	if !strings.Contains(warnings[0], "behind main") || !strings.Contains(warnings[1], "meta pin") {
		t.Errorf("unexpected warnings: %v", warnings)
	}

	// 2) Planning both openslides-go meta and service go together warns about pinning pre-meta go.
	both := []SyncItem{
		{Repo: "openslides-go", Kind: PinMeta, Action: ActionCreatePR},
		{Repo: "openslides-autoupdate-service", Kind: PinGo, Action: ActionCreatePR},
	}
	warningsBoth := PinOrderWarnings(cfg, "main", both, report, nil, nil)
	if len(warningsBoth) != 1 || !strings.Contains(warningsBoth[0], "planned together") {
		t.Errorf("unexpected combined warnings: %v", warningsBoth)
	}

	// 3) Planning ONLY openslides-go meta on main has zero warnings.
	onlyGoMeta := []SyncItem{{Repo: "openslides-go", Kind: PinMeta, Action: ActionCreatePR}}
	if w := PinOrderWarnings(cfg, "main", onlyGoMeta, report, nil, nil); len(w) != 0 {
		t.Errorf("unexpected warnings for openslides-go meta only: %v", w)
	}
}

func TestPRMergeOrderWarnings(t *testing.T) {
	cfg := config.Default()
	goMeta := PRWithChecks{Info: ghserv.PRInfo{Repo: "openslides-go", Number: 10, BaseRef: "main", HeadRef: "dep/update-meta-main"}}
	svcGo := PRWithChecks{Info: ghserv.PRInfo{Repo: "openslides-autoupdate-service", Number: 20, BaseRef: "main", HeadRef: "dep/update-go-main"}}
	mainPR := PRWithChecks{Info: ghserv.PRInfo{Repo: "OpenSlides", Number: 30, BaseRef: "main", HeadRef: "dep/update-go-main"}}
	allOpen := []PRWithChecks{goMeta, svcGo, mainPR}

	// Merging svcGo while goMeta is open warns.
	w1 := PRMergeOrderWarnings(cfg, []PRWithChecks{svcGo}, allOpen, nil)
	if len(w1) != 1 || !strings.Contains(w1[0], "openslides-go#10") {
		t.Errorf("svcGo without goMeta warnings = %v", w1)
	}

	// Merging mainPR while service PRs remain open warns.
	w2 := PRMergeOrderWarnings(cfg, []PRWithChecks{mainPR}, allOpen, nil)
	if len(w2) != 1 || !strings.Contains(w2[0], "service update PRs remain open") {
		t.Errorf("mainPR warnings = %v", w2)
	}

	// Feature branch behind main warns on merge.
	featPR := PRWithChecks{Info: ghserv.PRInfo{Repo: "openslides-client", Number: 40, BaseRef: "feature/vote", HeadRef: "dep/update-meta-feature/vote"}}
	w3 := PRMergeOrderWarnings(cfg, []PRWithChecks{featPR}, []PRWithChecks{featPR}, []FeatureBranch{
		{Repo: "openslides-client", Name: "feature/vote", Behind: 5},
	})
	if len(w3) != 1 || !strings.Contains(w3[0], "still behind main") {
		t.Errorf("feature behind merge warnings = %v", w3)
	}
}

func TestBranchWorkflowHint(t *testing.T) {
	cfg := config.Default()
	features := []FeatureBranch{{Repo: "openslides-go", Name: "feature/vote", Behind: 2}}
	report := &BranchReport{
		Branch:     "feature/vote",
		TargetMeta: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TargetGo:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		MetaPins:   []Pin{{Service: "openslides-go", Kind: PinMeta, SHA: "111111111111"}},
		GoPins:     []Pin{{Service: "openslides-cli", Kind: PinGo, SHA: "222222222222"}},
	}

	// Feature behind takes top priority.
	h1 := BranchWorkflowHint(cfg, "feature/vote", report, nil, features)
	if h1.Kind != HintUpdateFeature {
		t.Errorf("hint1 = %+v, want HintUpdateFeature", h1)
	}

	// Once feature is up to date, openslides-go meta lagging comes next.
	h2 := BranchWorkflowHint(cfg, "feature/vote", report, nil, nil)
	if h2.Kind != HintGoMetaFirst {
		t.Errorf("hint2 = %+v, want HintGoMetaFirst", h2)
	}

	// When openslides-go meta PR is in flight, hint points to merging it first.
	h3 := BranchWorkflowHint(cfg, "feature/vote", report, []OpenUpdatePR{
		{Repo: "openslides-go", Number: 99, Kind: PinMeta},
	}, nil)
	if h3.Kind != HintGoMetaFirst || !strings.Contains(h3.Text, "openslides-go#99") {
		t.Errorf("hint3 = %+v, want openslides-go#99 in-flight hint", h3)
	}
}

func TestFeatureBranchesForBranch(t *testing.T) {
	eng := newTestEngine(t, submoduleFeatureHandler(t))

	// Non-feature branch returns nil without API traffic.
	if got, err := eng.FeatureBranchesForBranch(context.Background(), "main"); err != nil || len(got) != 0 {
		t.Fatalf("main FeatureBranchesForBranch = (%+v, %v), want nil", got, err)
	}

	got, err := eng.FeatureBranchesForBranch(context.Background(), "feature/sso-mapping")
	if err != nil {
		t.Fatalf("FeatureBranchesForBranch: %v", err)
	}
	if len(got) != 2 || got[0].Repo != "openslides-go" || got[1].Repo != "openslides-client" {
		t.Errorf("got = %+v, want [openslides-go, openslides-client]", got)
	}

	_ = http.MethodGet
}
