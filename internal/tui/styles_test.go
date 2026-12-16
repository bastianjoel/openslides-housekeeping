package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestApplyBackgroundSwapsPalette(t *testing.T) {
	// The package starts in dark mode; a light report must swap the dim
	// gray for a light-background variant, and dark must restore it.
	dimDark := styleDim.GetForeground()

	applyBackground(false)
	if got := styleDim.GetForeground(); got == dimDark {
		t.Error("light background did not change the dim style")
	}
	// The active tab stays bold + accent (no background pill), so it must
	// survive the palette swap with a light-readable accent.
	if !styleActiveTab.GetBold() {
		t.Error("active tab lost its bold emphasis")
	}
	if got := styleActiveTab.GetForeground(); got == nil {
		t.Error("active tab lost its foreground")
	}
	lightDim := styleDim.GetForeground()

	applyBackground(true)
	if got := styleDim.GetForeground(); got != dimDark {
		t.Error("dark background did not restore the dim style")
	}
	_ = lightDim
}

func TestFitLinesPadsAndTruncates(t *testing.T) {
	if got := fitLines("a\nb", 4); got != "a\nb\n\n" {
		t.Errorf("pad: got %q", got)
	}
	if got := fitLines("a\nb\nc\nd", 2); got != "a\nb" {
		t.Errorf("truncate: got %q", got)
	}
	if got := fitLines("a", 0); got != "" {
		t.Errorf("zero height: got %q", got)
	}
	if got := lipgloss.Height(fitLines("a\nb", 3)); got != 3 {
		t.Errorf("height: got %d", got)
	}
}

func TestWrapText(t *testing.T) {
	body := "j/k: select · space: mark · m: merge"
	got := wrapText(body, 20)
	for _, line := range strings.Split(got, "\n") {
		if lipgloss.Width(line) > 20 {
			t.Errorf("line too wide (%d): %q", lipgloss.Width(line), line)
		}
	}
	if strings.Count(got, "\n") != 1 {
		t.Errorf("expected 2 lines, got %q", got)
	}

	// Paragraph breaks survive.
	if got := wrapText("a\n\nb", 10); got != "a\n\nb" {
		t.Errorf("paragraphs: got %q", got)
	}
}
