package tui

import (
	"strings"
	"testing"

	"charm.land/bubbletea/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func TestSyncInputEditAndPaste(t *testing.T) {
	tab := newSyncTab(testDeps(t))

	// Enter edit mode on Branch input (focus 0).
	_, _ = tab.Update(keyRune('i'), false)
	if !tab.InterceptsKeys() {
		t.Fatal("Sync tab did not intercept keys in insert mode")
	}

	_, _ = tab.Update(tea.PasteMsg{Content: "feature/vote"}, false)
	if got := tab.inputs[0].Value(); got != "feature/vote" {
		t.Fatalf("Branch input after paste = %q, want feature/vote", got)
	}

	// Tab advances to Go target; Esc exits insert mode.
	_, _ = tab.Update(tea.KeyPressMsg{Code: tea.KeyTab}, false)
	if tab.focus != 1 {
		t.Fatalf("focus after Tab = %d, want 1", tab.focus)
	}
	_, _ = tab.Update(tea.KeyPressMsg{Code: tea.KeyEscape}, false)
	if tab.InterceptsKeys() {
		t.Error("Esc did not exit insert mode")
	}

	// SetBranch clears stale plan when branch changes.
	tab.plan = &housekeeping.SyncPlan{Branch: "feature/vote"}
	tab.SetBranch("main")
	if tab.inputs[0].Value() != "main" || tab.plan != nil {
		t.Errorf("SetBranch did not update/reset: val=%q plan=%v", tab.inputs[0].Value(), tab.plan)
	}
}

func TestSyncCombinedDualSHARender(t *testing.T) {
	th := NewTheme(true)
	tab := newSyncTab(testDeps(t))
	tab.plan = &housekeeping.SyncPlan{
		Branch: "main",
		Items: []housekeeping.SyncItem{
			{
				Repo:        "openslides-client",
				Kind:        housekeeping.PinGoMeta,
				Current:     "111111111111",
				Target:      "222222222222",
				MetaCurrent: "333333333333",
				MetaTarget:  "444444444444",
				HeadBranch:  "dep/update-go-meta-main",
				Action:      housekeeping.ActionCreatePR,
			},
		},
	}

	out := tab.View(th, 130, 20)
	for _, want := range []string{"1111111", "2222222", "3333333", "4444444"} {
		if !strings.Contains(out, want) {
			t.Errorf("combined plan output misses %q:\n%s", want, out)
		}
	}
}

func TestSyncPromptListsReposAndDryRunSafety(t *testing.T) {
	tab := newSyncTab(testDeps(t))
	tab.inputs[0].SetValue("main")
	tab.plan = &housekeeping.SyncPlan{Branch: "main", Items: []housekeeping.SyncItem{
		{Repo: "openslides-autoupdate", Kind: housekeeping.PinGo,
			HeadBranch: "dep/update-go-main", Action: housekeeping.ActionCreatePR},
		{Repo: "openslides-client", Kind: housekeeping.PinGoMeta,
			HeadBranch: "dep/update-go-meta-main", Action: housekeeping.ActionUpdatePR},
		{Repo: "openslides-icc", Kind: housekeeping.PinMeta,
			HeadBranch: "dep/update-meta-main", Action: housekeeping.ActionSkip,
			SkipReason: "up to date"},
	}}

	cm := evalCmd(t, tab.requestExecute(false)).(confirmRequestMsg)
	if !cm.req.Destructive {
		t.Error("live sync should mark Destructive=true")
	}
	if !strings.Contains(cm.req.Title, "2 actionable") {
		t.Errorf("title = %q, want 2 actionable", cm.req.Title)
	}
	for _, want := range []string{
		"  • openslides-autoupdate — go via dep/update-go-main",
		"  • openslides-client — go+meta via dep/update-go-meta-main",
	} {
		if !strings.Contains(cm.req.Body, want) {
			t.Errorf("body misses %q:\n%s", want, cm.req.Body)
		}
	}
	if strings.Contains(cm.req.Body, "openslides-icc") {
		t.Errorf("skipped repo listed in confirmation:\n%s", cm.req.Body)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	// Dry-run is non-destructive.
	tab.dryRun = true
	cmDry := evalCmd(t, tab.requestExecute(false)).(confirmRequestMsg)
	if cmDry.req.Destructive {
		t.Error("dry-run sync should mark Destructive=false")
	}
	_, _ = tab.Update(cmDry.req.OnCancel(), false)

	// Single actionable item keeps one-line title without bullets.
	tab.dryRun = false
	tab.plan = &housekeeping.SyncPlan{Branch: "main", Items: []housekeeping.SyncItem{
		{Repo: "openslides-autoupdate", Kind: housekeeping.PinGo,
			HeadBranch: "dep/update-go-main", Action: housekeeping.ActionCreatePR},
	}}
	cmSingle := evalCmd(t, tab.requestExecute(false)).(confirmRequestMsg)
	if strings.Contains(cmSingle.req.Body, "•") {
		t.Errorf("single item got bullet list: %q", cmSingle.req.Body)
	}
	_, _ = tab.Update(cmSingle.req.OnCancel(), false)
}

func TestSyncOrderGuidanceAndCrossTabJumps(t *testing.T) {
	th := NewTheme(true)
	tab := newSyncTab(testDeps(t))
	tab.inputs[0].SetValue("feature/vote")
	tab.wf = workflowSnapshot{
		Features: []housekeeping.FeatureBranch{
			{Repo: "openslides-go", Name: "feature/vote", Behind: 2},
		},
		FeaturesLoaded: true,
	}

	prePlan := tab.View(th, 130, 20)
	if !strings.Contains(prePlan, "Behind main in Features") || !strings.Contains(prePlan, "compute a sync plan") {
		t.Errorf("pre-plan output missing guidance or empty state:\n%s", prePlan)
	}

	tab.plan = &housekeeping.SyncPlan{
		Branch: "feature/vote",
		Items: []housekeeping.SyncItem{
			{Repo: "openslides-autoupdate-service", Kind: housekeeping.PinGo, Action: housekeeping.ActionCreatePR},
		},
	}
	cm := evalCmd(t, tab.requestExecute(false)).(confirmRequestMsg)
	if !strings.Contains(cm.req.Body, "Order warning:") || !strings.Contains(cm.req.Body, "behind main") {
		t.Errorf("live sync execute confirm missing order warning:\n%s", cm.req.Body)
	}
	_, _ = tab.Update(cm.req.OnCancel(), false)

	_, fCmd := tab.Update(keyRune('F'), false)
	if fm, ok := evalCmd(t, fCmd).(openInFeaturesMsg); !ok || fm.branch != "feature/vote" {
		t.Fatalf("F did not emit openInFeaturesMsg(feature/vote): %+v", fm)
	}
	_, pCmd := tab.Update(keyRune('P'), false)
	if pm, ok := evalCmd(t, pCmd).(openInPinsMsg); !ok || pm.branch != "feature/vote" {
		t.Fatalf("P did not emit openInPinsMsg(feature/vote): %+v", pm)
	}
}
