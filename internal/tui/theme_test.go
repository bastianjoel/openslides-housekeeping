package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestNewThemeSwapsPalette(t *testing.T) {
	dark := NewTheme(true)
	light := NewTheme(false)

	if dark.Dim.GetForeground() == light.Dim.GetForeground() {
		t.Error("light theme did not change Dim foreground")
	}
	if dark.ColorSurface == light.ColorSurface {
		t.Error("light theme did not change surface highlight color")
	}
	if !light.TabActive.GetBold() {
		t.Error("active tab lost bold emphasis in light mode")
	}
}

func TestCellDisplayWidthUnicode(t *testing.T) {
	cases := []struct {
		name string
		in   string
		w    int
	}{
		{"ascii_pad", "abc", 8},
		{"ascii_trunc", "abcdefghij", 6},
		{"cjk_wide", "日本語テスト", 6},
		{"cjk_odd_width", "日本語", 5},
		{"emoji", "🎉🚀✨🔥", 5},
		{"combining", "cafe\u0301 latte", 6},
		{"width_one", "hello", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cell(tc.in, tc.w)
			if w := lipgloss.Width(got); w != tc.w {
				t.Errorf("cell(%q, %d) = %q (display width %d, want %d)", tc.in, tc.w, got, w, tc.w)
			}
		})
	}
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

	if got := wrapText("a\n\nb", 10); got != "a\n\nb" {
		t.Errorf("paragraphs: got %q", got)
	}
}
