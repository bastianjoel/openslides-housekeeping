package main

import (
	"fmt"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
)

// printPRTable renders update PRs with their pipeline status.
func printPRTable(entries []housekeeping.PRWithChecks) {
	if len(entries) == 0 {
		fmt.Println("no open update PRs found")
		return
	}
	fmt.Printf("%-28s %6s  %-46s %-22s %-10s %s\n", "REPO", "NUMBER", "TITLE", "BASE", "CHECKS", "AUTHOR")
	for _, e := range entries {
		fmt.Printf("%-28s %6d  %-46s %-22s %-10s %s\n",
			e.Info.Repo, e.Info.Number,
			truncate(e.Info.Title, 46),
			truncate(e.Info.BaseRef, 22),
			checksLabel(e.Checks),
			e.Info.Author,
		)
	}
}

func checksLabel(summary *ghserv.CheckSummary) string {
	if summary == nil {
		return "?"
	}
	switch summary.State {
	case ghserv.CheckSuccess:
		return fmt.Sprintf("pass(%d)", summary.Passed)
	case ghserv.CheckFailure:
		return fmt.Sprintf("FAIL(%d/%d)", summary.Failed, summary.Total)
	case ghserv.CheckPending:
		return fmt.Sprintf("run(%d)", summary.Pending)
	default:
		return "none"
	}
}

// printSyncPlan renders a sync plan.
func printSyncPlan(plan *housekeeping.SyncPlan) {
	for _, item := range plan.Items {
		targetInfo := fmt.Sprintf("%s -> %s",
			housekeeping.ShortSHA(item.Current), housekeeping.ShortSHA(item.Target))
		if item.Kind == housekeeping.PinGoMeta {
			targetInfo = fmt.Sprintf("go %s -> %s, meta %s -> %s",
				housekeeping.ShortSHA(item.Current), housekeeping.ShortSHA(item.Target),
				housekeeping.ShortSHA(item.MetaCurrent), housekeeping.ShortSHA(item.MetaTarget))
		}
		line := fmt.Sprintf("  %-28s %-7s %s  [%s]",
			item.Repo, string(item.Kind), targetInfo, item.Action)
		if item.SkipReason != "" {
			line += " (" + item.SkipReason + ")"
		}
		fmt.Println(line)
	}
	actionable := plan.Actionable()
	fmt.Printf("  %d item(s) actionable, %d skipped\n", len(actionable), len(plan.Items)-len(actionable))
}

func printOrderWarnings(warnings []string) {
	if len(warnings) == 0 {
		return
	}
	fmt.Println("\nOrder warnings:")
	for _, w := range warnings {
		fmt.Printf("  ! %s\n", w)
	}
}

func truncate(s string, width int) string {
	if width <= 1 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	return string(runes[:width-1]) + "…"
}
