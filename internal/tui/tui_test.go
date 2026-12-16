package tui

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func testDeps(t *testing.T) Deps {
	t.Helper()
	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	eng := housekeeping.NewEngine(ghserv.NewWithClient(cfg, nil), cfg)
	return Deps{
		Ctx: context.Background(),
		Eng: eng,
		Cfg: cfg,
	}
}

func TestLayoutTooSmall(t *testing.T) {
	m := newRootModel(testDeps(t))
	m.width, m.height = minTerminalWidth-1, minTerminalHeight
	out := m.layout()
	if !strings.Contains(out, "too small") {
		t.Errorf("narrow terminal layout = %q, want resize hint", out)
	}
	if !strings.Contains(out, "48×8") {
		t.Errorf("hint misses minimum size: %q", out)
	}

	m.width, m.height = minTerminalWidth, minTerminalHeight-1
	if out := m.layout(); !strings.Contains(out, "too small") {
		t.Errorf("short terminal layout = %q, want resize hint", out)
	}

	m.width, m.height = 0, 0
	if out := m.layout(); out != "starting…" {
		t.Errorf("zero size layout = %q, want starting placeholder", out)
	}
}

func TestStatusFadesOutViaExpireMsg(t *testing.T) {
	m := newRootModel(testDeps(t))

	updated, cmd := m.Update(statusMsg{text: "checking all branches…", isErr: false})
	m = updated.(Model)
	if m.status != "checking all branches…" {
		t.Fatalf("status = %q", m.status)
	}
	if cmd == nil {
		t.Fatal("info status did not schedule expire timer")
	}
	// Matching seq clears informational status.
	updated, _ = m.Update(statusExpireMsg{seq: m.statusSeq})
	m = updated.(Model)
	if m.status != "" {
		t.Errorf("status not cleared on matching expire: %q", m.status)
	}

	// Stale seq does not clear a newer status.
	updated, _ = m.Update(statusMsg{text: "first", isErr: false})
	m = updated.(Model)
	oldSeq := m.statusSeq
	updated, _ = m.Update(statusMsg{text: "second", isErr: false})
	m = updated.(Model)
	updated, _ = m.Update(statusExpireMsg{seq: oldSeq})
	m = updated.(Model)
	if m.status != "second" {
		t.Errorf("stale expire cleared newer status: %q", m.status)
	}

	// Errors stay and do not schedule auto-expire.
	updated, cmd = m.Update(statusMsg{text: "push failed", isErr: true})
	m = updated.(Model)
	if cmd != nil {
		t.Error("error status scheduled auto-expire")
	}
	if m.status != "push failed" || !m.statusIsErr {
		t.Errorf("error status = %q err=%v", m.status, m.statusIsErr)
	}
}

func TestHeaderSingleLineAndStacked(t *testing.T) {
	ansiRe := regexp.MustCompile("\x1b\\[[0-9;]*m")
	m := newRootModel(testDeps(t))
	m.tabs[0].(*prsTab).entries = []housekeeping.PRWithChecks{
		{
			Info:   ghserv.PRInfo{Repo: "openslides-client", Number: 1},
			Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 1},
		},
	}
	m.tabs[3].(*featureTab).branches = []housekeeping.FeatureBranch{
		{Repo: "OpenSlides", Name: "feature/vote", Behind: 3},
	}

	wide, hits := renderHeader(m.theme, m.deps.Cfg.Org, true, m.tabs, m.active, 160)
	if h := lipgloss.Height(wide); h != 2 {
		t.Errorf("wide header + hairline height = %d, want 2:\n%s", h, wide)
	}
	if len(hits) != 4 {
		t.Errorf("tab hit zones = %d, want 4", len(hits))
	}
	plain := ansiRe.ReplaceAllString(wide, "")
	if !strings.Contains(plain, "1 PRs   2 Pins   3 Sync   4 Features") {
		t.Errorf("header tabs should not show counts/badges:\n%s", plain)
	}

	narrow, _ := renderHeader(m.theme, m.deps.Cfg.Org, true, m.tabs, m.active, 60)
	if h := lipgloss.Height(narrow); h != 3 {
		t.Errorf("narrow header + hairline height = %d, want 3:\n%s", h, narrow)
	}
}

func TestConfirmModalDefaultsAndFIFOQueue(t *testing.T) {
	// Destructive defaults to Cancel (focus 0); non-destructive defaults to Confirm (focus 1).
	destr := newConfirmModal(confirmRequest{Title: "Merge?", Destructive: true})
	if destr.focus != 0 {
		t.Errorf("destructive default focus = %d, want 0 (Cancel)", destr.focus)
	}
	if res := destr.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); res != confirmDeclined {
		t.Errorf("Enter on default destructive modal = %v, want confirmDeclined", res)
	}

	safe := newConfirmModal(confirmRequest{Title: "Dry-run?", Destructive: false})
	if safe.focus != 1 {
		t.Errorf("non-destructive default focus = %d, want 1 (Confirm)", safe.focus)
	}
	if res := safe.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); res != confirmAccepted {
		t.Errorf("Enter on default non-destructive modal = %v, want confirmAccepted", res)
	}

	// Tab toggles focus to Confirm on destructive modal.
	destr.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if res := destr.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); res != confirmAccepted {
		t.Errorf("Enter after Tab = %v, want confirmAccepted", res)
	}

	// FIFO queue on root Model.
	m := newRootModel(testDeps(t))
	u1, _ := m.Update(confirmRequestMsg{req: confirmRequest{Title: "First"}})
	m = u1.(Model)
	u2, _ := m.Update(confirmRequestMsg{req: confirmRequest{Title: "Second"}})
	m = u2.(Model)
	if m.activeConfirm == nil || m.activeConfirm.req.Title != "First" {
		t.Fatalf("activeConfirm = %+v, want First", m.activeConfirm)
	}
	if len(m.confirmQueue) != 1 || m.confirmQueue[0].Title != "Second" {
		t.Fatalf("confirmQueue = %+v, want [Second]", m.confirmQueue)
	}

	// Dismissing First promotes Second.
	u3, _ := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	m = u3.(Model)
	if m.activeConfirm == nil || m.activeConfirm.req.Title != "Second" {
		t.Fatalf("promoted activeConfirm = %+v, want Second", m.activeConfirm)
	}
}

func TestAskpassModalPasteAndTyping(t *testing.T) {
	reply := make(chan string, 1)
	m := newRootModel(testDeps(t))
	u, _ := m.Update(askpassPromptMsg{prompt: "Enter passphrase", reply: reply})
	m = u.(Model)
	if m.askpass == nil {
		t.Fatal("askpass modal did not open")
	}

	u, _ = m.Update(tea.PasteMsg{Content: "s3cr3t"})
	m = u.(Model)
	u, _ = m.Update(tea.KeyPressMsg{Code: '!', Text: "!"})
	m = u.(Model)
	u, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = u.(Model)

	if m.askpass != nil {
		t.Error("askpass modal did not close on Enter")
	}
	if got := <-reply; got != "s3cr3t!" {
		t.Errorf("askpass reply = %q, want s3cr3t!", got)
	}
}

func TestOpenInSyncCrossTabHandoff(t *testing.T) {
	m := newRootModel(testDeps(t))
	if m.active != 0 {
		t.Fatalf("initial tab = %d, want 0", m.active)
	}

	u, _ := m.Update(openInSyncMsg{branch: "feature/vote"})
	m = u.(Model)
	if m.active != 2 {
		t.Fatalf("active tab = %d, want 2 (Sync)", m.active)
	}
	st := m.tabs[2].(*syncTab)
	if got := st.inputs[0].Value(); got != "feature/vote" {
		t.Errorf("Sync branch input = %q, want feature/vote", got)
	}
	// OpenInPins switches to Pins, selects the branch, and reveals stale if needed.
	u2, _ := m.Update(openInPinsMsg{branch: "feature/vote"})
	m = u2.(Model)
	if m.active != 1 {
		t.Fatalf("active tab = %d, want 1 (Pins)", m.active)
	}
	at := m.tabs[1].(*alignTab)
	if at.cursor != "feature/vote" || !at.detail {
		t.Errorf("Pins state = cursor:%q detail:%v, want feature/vote + detail", at.cursor, at.detail)
	}

	// OpenInFeatures switches to Features and locks filter to the branch.
	u3, _ := m.Update(openInFeaturesMsg{branch: "feature/vote"})
	m = u3.(Model)
	if m.active != 3 {
		t.Fatalf("active tab = %d, want 3 (Features)", m.active)
	}
	ft := m.tabs[3].(*featureTab)
	if got := ft.filter.Query(); got != "feature/vote" {
		t.Errorf("Features filter query = %q, want feature/vote", got)
	}
}

func TestWorkflowSnapshotSyncsAcrossTabs(t *testing.T) {
	m := newRootModel(testDeps(t))
	_, _ = m.Update(featBranchesMsg{
		branches: []housekeeping.FeatureBranch{
			{Repo: "openslides-go", Name: "feature/vote", Behind: 3},
		},
	})
	// Broadcast happens on non-input async messages; verify snapshot reached PRs & Pins.
	pt := m.tabs[0].(*prsTab)
	at := m.tabs[1].(*alignTab)
	st := m.tabs[2].(*syncTab)
	if !pt.wf.FeaturesLoaded || len(pt.wf.Features) != 1 {
		t.Errorf("PRs workflow snapshot not synced: %+v", pt.wf)
	}
	if !at.wf.FeaturesLoaded || len(at.wf.Features) != 1 {
		t.Errorf("Pins workflow snapshot not synced: %+v", at.wf)
	}
	if !st.wf.FeaturesLoaded || len(st.wf.Features) != 1 {
		t.Errorf("Sync workflow snapshot not synced: %+v", st.wf)
	}
}

func TestLayoutDimensionsAcrossBreakpoints(t *testing.T) {
	sizes := []struct{ w, h int }{
		{48, 8},
		{70, 24},
		{100, 30},
		{160, 45},
	}

	for _, sz := range sizes {
		m := newRootModel(testDeps(t))
		m.width, m.height = sz.w, sz.h

		// Seed realistic state in all 4 tabs.
		pt := m.tabs[0].(*prsTab)
		pt.entries = []housekeeping.PRWithChecks{
			{
				Info:   ghserv.PRInfo{Repo: "openslides-client", Number: 6805, Title: "Update openslides-go to a1b2c3d", BaseRef: "main"},
				Checks: &ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 4},
			},
		}
		at := m.tabs[1].(*alignTab)
		at.branches = []string{"main", "feature/vote"}
		at.cursor = "main"
		at.reports["main"] = &housekeeping.BranchReport{
			Branch: "main",
			GoPins: []housekeeping.Pin{{Service: "openslides-autoupdate-service", Kind: housekeeping.PinGo, SHA: "111111111111"}},
		}
		ft := m.tabs[3].(*featureTab)
		ft.branches = []housekeeping.FeatureBranch{
			{Repo: "OpenSlides", Name: "feature/vote", Head: "222222222222", Behind: 3, Ahead: 1},
		}

		for tabIdx := range m.tabs {
			m.active = tabIdx
			out := m.layout()
			if h := lipgloss.Height(out); h != sz.h {
				t.Errorf("tab %d at %dx%d: height=%d, want %d", tabIdx, sz.w, sz.h, h, sz.h)
			}
			for lineNo, ln := range strings.Split(out, "\n") {
				if w := lipgloss.Width(ln); w > sz.w {
					t.Errorf("tab %d at %dx%d line %d width=%d > %d: %q", tabIdx, sz.w, sz.h, lineNo, w, sz.w, ln)
				}
			}
		}
	}
}

func TestRenderHelpSections(t *testing.T) {
	ansiRe := regexp.MustCompile("\x1b\\[[0-9;]*m")
	th := NewTheme(true)
	out := renderHelpSections(th, 60, helpSection{
		Title: "Navigation",
		Bindings: []key.Binding{
			navKeys.Down,
			navKeys.Mark,
		},
	}, globalHelpSection(4))
	plain := ansiRe.ReplaceAllString(out, "")
	lines := strings.Split(plain, "\n")
	for _, want := range []string{"NAVIGATION", "j/k", "navigate", "space", "mark", "GLOBAL", "quit"} {
		if !strings.Contains(plain, want) {
			t.Errorf("help body misses %q:\n%s", want, plain)
		}
	}
	if strings.Index(lines[1], "navigate") != strings.Index(lines[2], "mark") {
		t.Errorf("key columns not aligned:\n%q\n%q", lines[1], lines[2])
	}
}
