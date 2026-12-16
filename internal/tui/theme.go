package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Theme holds the immutable color palette and pre-built Lip Gloss styles for
// either a dark or light terminal background. Keeping Theme as a value passed
// into View avoids mutable package-level globals and makes parallel tests safe.
type Theme struct {
	IsDark bool

	ColorOK      color.Color
	ColorWarn    color.Color
	ColorErr     color.Color
	ColorDim     color.Color
	ColorAccent  color.Color
	ColorBrand   color.Color
	ColorHair    color.Color
	ColorSurface color.Color
	ColorOverlay color.Color
	ColorOnBtn   color.Color

	Brand           lipgloss.Style
	TabActive       lipgloss.Style
	TabInactive     lipgloss.Style
	Hairline        lipgloss.Style
	Summary         lipgloss.Style
	HeaderCell      lipgloss.Style
	GroupHeader     lipgloss.Style
	ActiveRow       lipgloss.Style
	Cursor          lipgloss.Style
	Dim             lipgloss.Style
	Accent          lipgloss.Style
	OK              lipgloss.Style
	Warn            lipgloss.Style
	Err             lipgloss.Style
	KeyCap          lipgloss.Style
	KeyDesc         lipgloss.Style
	ModalBox        lipgloss.Style
	ModalDangerBox  lipgloss.Style
	BtnActive       lipgloss.Style
	BtnDangerActive lipgloss.Style
	BtnInactive     lipgloss.Style
	FilterPill      lipgloss.Style
	WarnPill        lipgloss.Style
}

// NewTheme builds a clean, restrained semantic palette for dark or light
// terminal backgrounds. Monochrome/NO_COLOR/TERM=dumb terminals still preserve
// hierarchy via bold weight, reverse video, and explicit status symbols.
func NewTheme(isDark bool) Theme {
	t := newThemeColors(isDark)
	initThemeStyles(&t)
	return t
}

func newThemeColors(isDark bool) Theme {
	pick := func(light, dark string) color.Color {
		return lipgloss.LightDark(isDark)(lipgloss.Color(light), lipgloss.Color(dark))
	}
	return Theme{
		IsDark:       isDark,
		ColorOK:      pick("#1a7f37", "70"),
		ColorWarn:    pick("#9a6700", "214"),
		ColorErr:     pick("#cf222e", "196"),
		ColorDim:     pick("#59636e", "244"),
		ColorAccent:  pick("#0969da", "75"),
		ColorBrand:   pick("#bf3989", "212"),
		ColorHair:    pick("#d0d7de", "238"),
		ColorSurface: pick("#eaeef2", "236"),
		ColorOverlay: pick("#f6f8fa", "235"),
		ColorOnBtn:   pick("#ffffff", "255"),
	}
}

func initThemeStyles(t *Theme) {
	t.Brand = lipgloss.NewStyle().Bold(true).Foreground(t.ColorBrand)
	t.TabActive = lipgloss.NewStyle().Bold(true).Foreground(t.ColorAccent).Underline(true)
	t.TabInactive = lipgloss.NewStyle().Foreground(t.ColorDim)
	t.Hairline = lipgloss.NewStyle().Foreground(t.ColorHair)
	t.Summary = lipgloss.NewStyle().Foreground(t.ColorDim)
	t.HeaderCell = lipgloss.NewStyle().Bold(true).Foreground(t.ColorDim)
	t.GroupHeader = lipgloss.NewStyle().Bold(true).Foreground(t.ColorDim)
	t.ActiveRow = lipgloss.NewStyle().Background(t.ColorSurface)
	t.Cursor = lipgloss.NewStyle().Bold(true).Foreground(t.ColorAccent)
	t.Dim = lipgloss.NewStyle().Foreground(t.ColorDim)
	t.Accent = lipgloss.NewStyle().Foreground(t.ColorAccent)
	t.OK = lipgloss.NewStyle().Foreground(t.ColorOK)
	t.Warn = lipgloss.NewStyle().Foreground(t.ColorWarn)
	t.Err = lipgloss.NewStyle().Foreground(t.ColorErr)
	t.KeyCap = lipgloss.NewStyle().Bold(true).Foreground(t.ColorAccent)
	t.KeyDesc = lipgloss.NewStyle().Foreground(t.ColorDim)
	t.ModalBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(t.ColorAccent).Padding(1, 2)
	t.ModalDangerBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(t.ColorErr).Padding(1, 2)
	t.BtnActive = lipgloss.NewStyle().Bold(true).Foreground(t.ColorOnBtn).Background(t.ColorAccent).Padding(0, 2)
	t.BtnDangerActive = lipgloss.NewStyle().Bold(true).Foreground(t.ColorOnBtn).Background(t.ColorErr).Padding(0, 2)
	t.BtnInactive = lipgloss.NewStyle().Foreground(t.ColorDim).Background(t.ColorSurface).Padding(0, 2)
	t.FilterPill = lipgloss.NewStyle().Foreground(t.ColorAccent).Background(t.ColorSurface).Padding(0, 1)
	t.WarnPill = lipgloss.NewStyle().Bold(true).Foreground(t.ColorWarn)
}

// cell truncates or pads s to exactly w terminal display columns using
// grapheme-aware display-width measurement (safe for wide chars, emoji, and
// combining marks).
func cell(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		if w == 1 {
			return truncate(s, 1)
		}
		s = ansi.Truncate(s, w, "…")
	}
	if pad := w - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// truncate shortens s to at most w display columns, appending "…" if truncated.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	if w == 1 {
		return "…"
	}
	return ansi.Truncate(s, w, "…")
}

// clampLine truncates s (which may contain ANSI escapes) to at most w display
// columns without appending an ellipsis.
func clampLine(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	return ansi.Truncate(s, w, "")
}

// padRight pads s (which may contain ANSI escapes) with trailing spaces until
// its display width reaches w.
func padRight(s string, w int) string {
	s = clampLine(s, w)
	if pad := w - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// row joins pre-formatted cells with single spaces.
func row(cells ...string) string {
	return strings.Join(cells, " ")
}

// fitLines returns s padded or truncated to exactly height lines, so a pane
// never overflows its allotted height and never leaves a ragged gap.
func fitLines(s string, height int) string {
	if height <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > height {
		lines = lines[:height]
	} else {
		for len(lines) < height {
			lines = append(lines, "")
		}
	}
	return strings.Join(lines, "\n")
}

// wrapText greedily wraps plain text at word boundaries so each line fits
// within width display columns. Leading indentation survives, and bullet lines
// ("• …") wrap with continuations aligned under the bullet text.
func wrapText(s string, width int) string {
	if width < 1 {
		return s
	}
	var out []string
	for para := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		indent := para[:len(para)-len(strings.TrimLeft(para, " \t"))]
		rest := strings.TrimLeft(para, " \t")
		cont := indent
		bullet := ""
		if strings.HasPrefix(rest, "• ") {
			bullet = "• "
			cont = indent + "  "
			rest = rest[len(bullet):]
		}
		words := strings.Fields(rest)
		if len(words) == 0 {
			out = append(out, indent+bullet)
			continue
		}
		line := indent + bullet + words[0]
		for _, w := range words[1:] {
			if lipgloss.Width(line)+1+lipgloss.Width(w) <= width {
				line += " " + w
			} else {
				out = append(out, line)
				line = cont + w
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
