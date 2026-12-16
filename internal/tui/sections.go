package tui

import (
	"fmt"
)

// bulletLines builds a confirmation prompt body: the header line, then one
// "  • item" line per item. Lists longer than max cap at max bullets plus
// a "… (N more)" line, so long selections cannot overflow the overlay.
func bulletLines(header string, items []string, max int) []string {
	lines := []string{header}
	for i, item := range items {
		if i == max {
			lines = append(lines, fmt.Sprintf("  • … (%d more)", len(items)-max))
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

// renderResults draws the RESULTS section: a header plus one row per item.
// Failures carry an optional stage prefix; successful items with a PR show
// its URL.
func renderResults(rows []resultRow) []string {
	if len(rows) == 0 {
		return nil
	}
	out := []string{styleHeaderCell.Render(" RESULTS")}
	for _, r := range rows {
		var line string
		switch {
		case !r.ok:
			line = styleErr.Render("✘ " + r.msg)
			if r.stage != "" {
				line = styleErr.Render("["+r.stage+"] ") + line
			}
		case r.url != "":
			line = styleOK.Render("✔ "+r.msg+" ") + styleDim.Render(r.url)
		default:
			line = styleOK.Render("✔ " + r.msg)
		}
		// Feature update results name repo and branch; sync results a
		// single repo.
		target := cell(r.target, 30)
		if r.repo != "" {
			target = styleDim.Render(cell(r.repo, 24)) + " " + cell(r.target, 26)
		}
		out = append(out, "  "+target+" "+line)
	}
	return out
}

// renderLogTail draws the LOG section: the most recent log lines that fit
// into the room left below the lines already written (used counts them).
func renderLogTail(logs []string, height, used int) []string {
	if len(logs) == 0 {
		return nil
	}
	out := []string{styleHeaderCell.Render(" LOG")}
	room := height - used - 2
	if room < 1 {
		room = 1
	}
	if room > len(logs) {
		room = len(logs)
	}
	for _, line := range logs[len(logs)-room:] {
		out = append(out, styleDim.Render("  "+line))
	}
	return out
}
