package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// workflowSnapshot carries a read-only cross-tab view of feature branch state,
// pin alignment reports, and open update PRs so each tab can surface ordering
// guidance without tight coupling.
type workflowSnapshot struct {
	Features       []housekeeping.FeatureBranch
	FeaturesLoaded bool
	Reports        map[string]*housekeeping.BranchReport
	PRs            []housekeeping.PRWithChecks
	PRsLoaded      bool
}

// appendOrderWarnings appends non-blocking ordering warning bullets to a
// confirmation dialog body.
func appendOrderWarnings(body string, warnings []string) string {
	if len(warnings) == 0 {
		return body
	}
	block := strings.Join(bulletLines("⚠ Order warning:", warnings, 6), "\n")
	if strings.TrimSpace(body) == "" {
		return block
	}
	return body + "\n\n" + block
}

// renderGuidanceLine renders a single width-clamped workflow hint line.
func renderGuidanceLine(th Theme, kind housekeeping.WorkflowHintKind, text string, width int) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	switch kind {
	case housekeeping.HintUpdateFeature, housekeeping.HintGoMetaFirst:
		return clampLine(" "+th.Warn.Render("⚠ "+text), width)
	case housekeeping.HintMergePRs, housekeeping.HintCreatePRs:
		return clampLine(" "+th.Accent.Render("→ "+text), width)
	default:
		return clampLine(" "+th.Dim.Render(text), width)
	}
}

// bulletLines builds a confirmation prompt body: the header line, then one
// "  • item" line per item. Lists longer than max cap at max bullets plus
// a "… (N more)" line, so long selections cannot overflow the overlay.
func bulletLines(header string, items []string, maxItems int) []string {
	lines := []string{header}
	for i, item := range items {
		if i == maxItems {
			lines = append(lines, fmt.Sprintf("  • … (%d more)", len(items)-maxItems))
			break
		}
		lines = append(lines, "  • "+item)
	}
	return lines
}

// resultRow is one finished item of a bulk action (a sync plan or a
// feature update), rendered by the RESULTS section shared by the sync and
// feature tabs.
type resultRow struct {
	repo   string // repository of the item (feature updates cover submodules)
	target string // repo or branch the item belongs to
	ok     bool
	stage  string // stage the item stopped at (failures only, empty otherwise)
	msg    string
	url    string // PR opened by the item, if any
}

// renderResults draws the RESULTS section: a header plus one width-clamped row
// per item. Failures carry an optional stage prefix; successful items with a
// PR show its URL.
func renderResults(th Theme, rows []resultRow, width int) []string {
	if len(rows) == 0 {
		return nil
	}
	out := []string{th.HeaderCell.Render(" RESULTS")}
	for _, r := range rows {
		var line string
		switch {
		case !r.ok:
			line = th.Err.Render("✗ " + r.msg)
			if r.stage != "" {
				line = th.Err.Render("["+r.stage+"] ") + line
			}
		case r.url != "":
			line = th.OK.Render("✓ "+r.msg+" ") + th.Dim.Render(r.url)
		default:
			line = th.OK.Render("✓ " + r.msg)
		}
		target := cell(r.target, 30)
		if r.repo != "" {
			target = th.Dim.Render(cell(r.repo, 24)) + " " + cell(r.target, 26)
		}
		rowStr := "  " + target + " " + line
		if width > 0 {
			rowStr = clampLine(rowStr, width)
		}
		out = append(out, rowStr)
	}
	return out
}

// checksLabel returns a short, colored label for a check summary. A green
// summary with failures hints at them: they are optional and do not block
// the merge.
func checksLabel(th Theme, summary *ghserv.CheckSummary) string {
	if summary == nil {
		return th.Dim.Render("– unknown")
	}
	switch summary.State {
	case ghserv.CheckSuccess:
		if n := summary.Failed + summary.Pending; n > 0 {
			return th.OK.Render(fmt.Sprintf("✓ pass (%d +%d)", summary.Passed, n))
		}
		return th.OK.Render(fmt.Sprintf("✓ pass (%d)", summary.Passed))
	case ghserv.CheckFailure:
		if summary.Required {
			return th.Err.Render(fmt.Sprintf("✗ %d req failed (%d/%d)", summary.RequiredFailed, summary.Failed, summary.Total))
		}
		return th.Err.Render(fmt.Sprintf("✗ fail (%d/%d)", summary.Failed, summary.Total))
	case ghserv.CheckPending:
		if summary.Required {
			return th.Warn.Render(fmt.Sprintf("◐ running (%d req)", summary.RequiredPending))
		}
		return th.Warn.Render(fmt.Sprintf("◐ running (%d)", summary.Pending))
	default:
		return th.Dim.Render("– none")
	}
}

// pipelineLabel is the compact check label for tight rows, like the pin
// lines of the Pins tab: the state icon plus the interesting count.
func pipelineLabel(th Theme, summary *ghserv.CheckSummary) string {
	if summary == nil {
		return th.Dim.Render("–")
	}
	switch summary.State {
	case ghserv.CheckSuccess:
		if n := summary.Failed + summary.Pending; n > 0 {
			return th.OK.Render(fmt.Sprintf("✓ %d +%d", summary.Passed, n))
		}
		return th.OK.Render(fmt.Sprintf("✓ %d", summary.Passed))
	case ghserv.CheckFailure:
		return th.Err.Render(fmt.Sprintf("✗ %d/%d", summary.Failed, summary.Total))
	case ghserv.CheckPending:
		return th.Warn.Render(fmt.Sprintf("◐ %d", summary.Pending))
	default:
		return th.Dim.Render("– none")
	}
}

// checkDetailLines renders the per-check breakdown of a PR head, ordered so
// that still-running and failed checks appear first. When the required checks
// are known every line carries a required/optional tag.
func checkDetailLines(th Theme, summary *ghserv.CheckSummary, width int) []string {
	if summary == nil {
		return []string{th.Dim.Render("        (no check data)")}
	}
	details := append([]ghserv.CheckDetail(nil), summary.Details...)
	sort.SliceStable(details, func(i, j int) bool {
		return checkRank(details[i], summary.Required) < checkRank(details[j], summary.Required)
	})
	if len(details) == 0 {
		return []string{th.Dim.Render("        (no checks reported)")}
	}
	nameWidth := max(12, width-30)
	out := make([]string, 0, len(details))
	for _, d := range details {
		out = append(out, formatCheckDetailLine(th, d, summary.Required, nameWidth, width))
	}
	return out
}

func formatCheckDetailLine(th Theme, d ghserv.CheckDetail, requiredKnown bool, nameWidth, width int) string {
	icon := th.Warn.Render("◐")
	label := d.Status
	if label == "" {
		label = "queued"
	}
	if d.Status == "completed" {
		icon = th.Err.Render("✗")
		if d.Conclusion == "success" || d.Conclusion == "skipped" || d.Conclusion == "neutral" {
			icon = th.OK.Render("✓")
		}
		label = d.Conclusion
	}
	if requiredKnown {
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
	line := "        " + icon + " " + cell(name, nameWidth) + " " + th.Dim.Render(label)
	return clampLine(line, width)
}

// checkRank orders check details: running first, then failed, then passed.
// When the required set is known, non-required checks sink behind required ones.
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

// staleAgeLabel renders a duration as a friendly age threshold, e.g.
// "3 months" for 90 days.
func staleAgeLabel(d time.Duration) string {
	if days := int(d.Hours() / 24); days >= 28 {
		return fmt.Sprintf("%d month%s", (days+15)/30, plural((days+15)/30))
	}
	return d.String()
}

// relativeAge formats a past timestamp compactly (e.g. "6h ago", "2d ago").
// Returns "-" when t is zero.
func relativeAge(t time.Time) string {
	if t.IsZero() {
		return "–"
	}
	d := time.Since(t)
	if d < 0 {
		return "now"
	}
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dmo ago", int(d.Hours()/(24*30)))
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func paddedMessage(th Theme, width, height int, msg string) string {
	box := th.Dim.Render(truncate(msg, max(10, width-4)))
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

func emptyState(th Theme, width, height int, icon, title, hint string) string {
	var lines []string
	if icon != "" {
		lines = append(lines, icon+"  "+th.Accent.Render(title))
	} else {
		lines = append(lines, title)
	}
	if hint != "" {
		lines = append(lines, th.Dim.Render(hint))
	}
	block := strings.Join(lines, "\n")
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, block)
}
