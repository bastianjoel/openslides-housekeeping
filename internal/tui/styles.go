package tui

import (
	"fmt"
	"image/color"
	"sort"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// Palette. Dark is the default: many terminals never answer the background
// color query, and the UI is designed for dark backgrounds. When a terminal
// reports a light background, applyBackground swaps in colors that keep
// their contrast on white — the dim gray in particular is unreadable there.
var (
	colorOK      = lipgloss.Color("70")
	colorWarn    = lipgloss.Color("214")
	colorErr     = lipgloss.Color("196")
	colorDim     = lipgloss.Color("244")
	colorAccent  = lipgloss.Color("75")
	colorPink    = lipgloss.Color("212")
	colorOverlay = lipgloss.Color("236")
)

var (
	styleTitle      = lipgloss.NewStyle().Bold(true).Foreground(colorPink)
	styleTab        = lipgloss.NewStyle().Foreground(colorDim)
	styleActiveTab  = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	styleFooter     = lipgloss.NewStyle().Foreground(colorDim)
	styleHeaderCell = lipgloss.NewStyle().Bold(true).Foreground(colorDim)
	styleDim        = lipgloss.NewStyle().Foreground(colorDim)
	styleAccent     = lipgloss.NewStyle().Foreground(colorAccent)
	styleOK         = lipgloss.NewStyle().Foreground(colorOK)
	styleWarn       = lipgloss.NewStyle().Foreground(colorWarn)
	styleErr        = lipgloss.NewStyle().Foreground(colorErr)
	styleCursor     = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
)

// applyBackground rebuilds the palette for the terminal's background color,
// as reported by tea.BackgroundColorMsg. The light variants borrow GitHub's
// light palette: same hues, but dark enough to read on white.
func applyBackground(isDark bool) {
	pick := func(light, dark string) color.Color {
		return lipgloss.LightDark(isDark)(lipgloss.Color(light), lipgloss.Color(dark))
	}

	colorOK = pick("#1a7f37", "70")
	colorWarn = pick("#9a6700", "214")
	colorErr = pick("#cf222e", "196")
	colorDim = pick("#59636e", "244")
	colorAccent = pick("#0969da", "75")
	colorPink = pick("#bf3989", "212")
	colorOverlay = pick("252", "236")

	styleTitle = lipgloss.NewStyle().Bold(true).Foreground(colorPink)
	styleTab = lipgloss.NewStyle().Foreground(colorDim)
	// The active tab is bold + accent, not a background pill: lighter on
	// the eye, and bold keeps it readable on monochrome terminals.
	styleActiveTab = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	styleFooter = lipgloss.NewStyle().Foreground(colorDim)
	styleHeaderCell = lipgloss.NewStyle().Bold(true).Foreground(colorDim)
	styleDim = lipgloss.NewStyle().Foreground(colorDim)
	styleAccent = lipgloss.NewStyle().Foreground(colorAccent)
	styleOK = lipgloss.NewStyle().Foreground(colorOK)
	styleWarn = lipgloss.NewStyle().Foreground(colorWarn)
	styleErr = lipgloss.NewStyle().Foreground(colorErr)
	styleCursor = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
}

// checksLabel returns a short, colored label for a check summary. A green
// summary with failures hints at them: they are optional, they do not
// block the merge.
func checksLabel(summary *ghserv.CheckSummary) string {
	if summary == nil {
		return styleDim.Render("– unknown")
	}
	switch summary.State {
	case ghserv.CheckSuccess:
		if n := summary.Failed + summary.Pending; n > 0 {
			return styleOK.Render(fmt.Sprintf("✔ pass (%d +%d)", summary.Passed, n))
		}
		return styleOK.Render(fmt.Sprintf("✔ pass (%d)", summary.Passed))
	case ghserv.CheckFailure:
		if summary.Required {
			return styleErr.Render(fmt.Sprintf("✘ %d required failed (%d/%d)", summary.RequiredFailed, summary.Failed, summary.Total))
		}
		return styleErr.Render(fmt.Sprintf("✘ fail (%d/%d)", summary.Failed, summary.Total))
	case ghserv.CheckPending:
		if summary.Required {
			return styleWarn.Render(fmt.Sprintf("◐ running (%d required)", summary.RequiredPending))
		}
		return styleWarn.Render(fmt.Sprintf("◐ running (%d)", summary.Pending))
	default:
		return styleDim.Render("– none")
	}
}

// pipelineLabel is the compact check label for tight rows, like the pin
// lines of the pins tab: the state icon plus the interesting count. A
// green row with "+N" still has optional checks failing or running.
func pipelineLabel(summary *ghserv.CheckSummary) string {
	if summary == nil {
		return styleDim.Render("–")
	}
	switch summary.State {
	case ghserv.CheckSuccess:
		if n := summary.Failed + summary.Pending; n > 0 {
			return styleOK.Render(fmt.Sprintf("✔ %d +%d", summary.Passed, n))
		}
		return styleOK.Render(fmt.Sprintf("✔ %d", summary.Passed))
	case ghserv.CheckFailure:
		return styleErr.Render(fmt.Sprintf("✘ %d/%d", summary.Failed, summary.Total))
	case ghserv.CheckPending:
		return styleWarn.Render(fmt.Sprintf("◐ %d", summary.Pending))
	default:
		return styleDim.Render("– none")
	}
}

// checkDetailLines renders the per check breakdown of a PR head, ordered so
// that still running and failed checks appear first. When the required
// checks are known every line carries a required/optional tag.
func checkDetailLines(summary *ghserv.CheckSummary, width int) []string {
	if summary == nil {
		return []string{styleDim.Render("      (no check data)")}
	}
	details := append([]ghserv.CheckDetail(nil), summary.Details...)
	sort.SliceStable(details, func(i, j int) bool {
		return checkRank(details[i], summary.Required) < checkRank(details[j], summary.Required)
	})

	nameWidth := width - 22
	if nameWidth < 10 {
		nameWidth = 10
	}

	var out []string
	for _, d := range details {
		icon := styleWarn.Render("◐")
		label := d.Status
		if label == "" {
			label = "queued"
		}
		if d.Status == "completed" {
			switch d.Conclusion {
			case "success", "skipped", "neutral":
				icon = styleOK.Render("✔")
			default:
				icon = styleErr.Render("✗")
			}
			label = d.Conclusion
		}
		if summary.Required {
			tag := "optional"
			if d.Required {
				tag = "required"
			}
			label += " (" + tag + ")"
		}
		name := d.Name
		if name == "" {
			name = "(unnamed)"
		}
		line := "      " + icon + " " + cell(name, nameWidth) + styleDim.Render(label)
		out = append(out, lipgloss.NewStyle().MaxWidth(width).Render(line))
	}
	if len(out) == 0 {
		out = append(out, styleDim.Render("      (no checks reported)"))
	}
	return out
}

// checkRank orders check details: running first, then failed, then passed.
// When the required set is known, non-required checks sink behind all
// required ones so their outcome cannot distract from what blocks.
func checkRank(d ghserv.CheckDetail, known bool) int {
	if d.Status != "completed" {
		return 0
	}
	var r int
	switch d.Conclusion {
	case "success", "skipped", "neutral":
		r = 2
	default:
		r = 1
	}
	if known && !d.Required {
		r += 10
	}
	return r
}

// cell pads or truncates a plain string to exactly w display columns.
func cell(s string, w int) string {
	if w <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) > w {
		if w == 1 {
			return "…"
		}
		return string(r[:w-1]) + "…"
	}
	if pad := w - utf8.RuneCountInString(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// row builds a table row from already formatted cells.
func row(cells ...string) string {
	return strings.Join(cells, " ")
}

// fitLines returns s padded or truncated to exactly height lines, so a pane
// never grows past its allotted space (which would push the footer off
// screen) and never leaves a ragged gap. Each line carries its own ANSI
// styling, so splitting on newlines is safe.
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
