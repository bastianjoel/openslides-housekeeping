package tui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

func TestLayoutTooSmall(t *testing.T) {
	// Below the minimum grid the layout is replaced by a resize hint
	// instead of rendering a cramped, overlapping UI. The check happens
	// before the tabs are touched, so a bare model is enough.
	m := Model{st: &rootState{}, width: minTerminalWidth - 1, height: minTerminalHeight}
	out := m.layout()
	if !strings.Contains(out, "too small") {
		t.Errorf("narrow terminal layout = %q, want the resize hint", out)
	}
	if !strings.Contains(out, "48×8") {
		t.Errorf("hint misses the minimum size: %q", out)
	}

	m = Model{st: &rootState{}, width: minTerminalWidth, height: minTerminalHeight - 1}
	if out := m.layout(); !strings.Contains(out, "too small") {
		t.Errorf("short terminal layout = %q, want the resize hint", out)
	}

	// At the minimum the hint is gone (the layout itself needs a wired UI,
	// which the tab tests cover).
	m = Model{st: &rootState{}, width: 0, height: 0}
	if out := m.layout(); out != "starting…" {
		t.Errorf("zero size layout = %q, want the starting placeholder", out)
	}
}

func TestStatusFadesOut(t *testing.T) {
	// The spinner tick doubles as the toast clock: an informational status
	// older than the TTL disappears, so an idle UI stays calm.
	st := &rootState{status: "checking all branches…", statusAt: time.Now().Add(-2 * statusTTL)}
	m := Model{st: st}

	if _, cmd := m.Update(spinnerTickMsg(time.Now())); cmd == nil {
		t.Error("tick did not reschedule")
	}
	if st.status != "" {
		t.Errorf("stale info status kept: %q", st.status)
	}

	// Errors stay until the next status replaces them: they ask for attention.
	st.status = "push failed"
	st.statusIsErr = true
	st.statusAt = time.Now().Add(-time.Hour)
	m.Update(spinnerTickMsg(time.Now()))
	if st.status != "push failed" {
		t.Errorf("error status expired: %q", st.status)
	}

	// A fresh info status stays long enough to be read.
	st.status, st.statusIsErr = "planning PR…", false
	st.statusAt = time.Now()
	m.Update(spinnerTickMsg(time.Now()))
	if st.status != "planning PR…" {
		t.Errorf("fresh status expired: %q", st.status)
	}
}

func TestHeaderSingleLine(t *testing.T) {
	stub := newUIStub()
	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	stub.ui.Eng = housekeeping.NewEngine(ghserv.NewWithClient(cfg, nil), cfg)
	stub.ui.Cfg = cfg
	m := Model{
		ui:    stub.ui,
		st:    &rootState{},
		tabs:  []Tab{newPRsTab(stub.ui), newAlignTab(stub.ui), newSyncTab(stub.ui), newFeatureTab(stub.ui)},
		width: 160,
	}

	// Wide enough: brand and tabs share one line, buying the content area
	// a row.
	out := m.renderHeader()
	if h := lipgloss.Height(out); h != 1 {
		t.Errorf("wide header has %d lines, want 1:\n%s", h, out)
	}
	if !strings.Contains(out, "OpenSlides Housekeeping") || !strings.Contains(out, "PRs") {
		t.Errorf("single-line header misses parts:\n%s", out)
	}

	// Too narrow (or with the long token warning): back to two lines.
	m.width = 80
	if h := lipgloss.Height(m.renderHeader()); h != 2 {
		t.Errorf("narrow header has %d lines, want 2", h)
	}
}

func TestRenderHelpBody(t *testing.T) {
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")
	out := renderHelpBody(60,
		"j/k: select · space: mark",
		"1-4/tab: switch panes\n\nany key closes")
	plain := ansi.ReplaceAllString(out, "")
	lines := strings.Split(plain, "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d lines, want 5:\n%s", len(lines), plain)
	}
	// Every binding survives, keys start at the same column.
	for _, want := range []string{"j/k", "select", "space", "mark", "1-4/tab", "switch panes", "any key closes"} {
		if !strings.Contains(plain, want) {
			t.Errorf("help body misses %q:\n%s", want, plain)
		}
	}
	if strings.Index(lines[0], "select") != strings.Index(lines[1], "mark") {
		t.Errorf("key columns not aligned:\n%q\n%q", lines[0], lines[1])
	}
}

func TestWrapTextBulletIndent(t *testing.T) {
	// Bullets keep their indentation, and wrapped lines align under the
	// bullet text so a long list entry reads as one item.
	out := wrapText("  • alpha beta gamma delta", 20)
	lines := strings.Split(out, "\n")
	if len(lines) < 2 {
		t.Fatalf("no wrap: %q", out)
	}
	if !strings.HasPrefix(lines[0], "  • ") {
		t.Errorf("first line lost its bullet indent: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "    ") {
		t.Errorf("continuation not aligned under the text: %q", lines[1])
	}

	// Plain indented paragraphs keep their indent on every line.
	for _, l := range strings.Split(wrapText("    indented text here", 12), "\n") {
		if !strings.HasPrefix(l, "    ") {
			t.Errorf("indent lost: %q", l)
		}
	}
}
