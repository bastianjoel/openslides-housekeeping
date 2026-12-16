package tui

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

var (
	colorOK     = lipgloss.Color("70")
	colorWarn   = lipgloss.Color("214")
	colorErr    = lipgloss.Color("196")
	colorDim    = lipgloss.Color("244")
	colorAccent = lipgloss.Color("75")
	colorPink   = lipgloss.Color("212")
)

var (
	styleTitle      = lipgloss.NewStyle().Bold(true).Foreground(colorPink)
	styleTab        = lipgloss.NewStyle().Foreground(colorDim)
	styleActiveTab  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("230")).Background(lipgloss.Color("97"))
	styleFooter     = lipgloss.NewStyle().Foreground(colorDim)
	styleHeaderCell = lipgloss.NewStyle().Bold(true).Foreground(colorDim)
	styleDim        = lipgloss.NewStyle().Foreground(colorDim)
	styleAccent     = lipgloss.NewStyle().Foreground(colorAccent)
	styleOK         = lipgloss.NewStyle().Foreground(colorOK)
	styleWarn       = lipgloss.NewStyle().Foreground(colorWarn)
	styleErr        = lipgloss.NewStyle().Foreground(colorErr)
	styleCursor     = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
)

// checksLabel returns a short, colored label for a check summary.
func checksLabel(summary *ghserv.CheckSummary) string {
	if summary == nil {
		return styleDim.Render("– unknown")
	}
	switch summary.State {
	case ghserv.CheckSuccess:
		return styleOK.Render(fmt.Sprintf("✔ pass (%d)", summary.Passed))
	case ghserv.CheckFailure:
		return styleErr.Render(fmt.Sprintf("✘ fail (%d/%d)", summary.Failed, summary.Total))
	case ghserv.CheckPending:
		return styleWarn.Render(fmt.Sprintf("◐ running (%d)", summary.Pending))
	default:
		return styleDim.Render("– none")
	}
}

// pipelineLabel is the compact check label for tight rows, like the pin
// lines of the alignment tab: the state icon plus the interesting count.
func pipelineLabel(summary *ghserv.CheckSummary) string {
	if summary == nil {
		return styleDim.Render("–")
	}
	switch summary.State {
	case ghserv.CheckSuccess:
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
// that still running and failed checks appear first.
func checkDetailLines(summary *ghserv.CheckSummary, width int) []string {
	if summary == nil {
		return []string{styleDim.Render("      (no check data)")}
	}
	details := append([]ghserv.CheckDetail(nil), summary.Details...)
	sort.SliceStable(details, func(i, j int) bool {
		return checkRank(details[i]) < checkRank(details[j])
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
func checkRank(d ghserv.CheckDetail) int {
	if d.Status != "completed" {
		return 0
	}
	switch d.Conclusion {
	case "success", "skipped", "neutral":
		return 2
	default:
		return 1
	}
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
