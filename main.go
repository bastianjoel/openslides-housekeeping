// openslides-housekeeping keeps the openslides-go and openslides-meta
// versions aligned across all submodules of the OpenSlides monorepo.
//
// It provides a CLI and an interactive TUI to
//   - check the alignment of meta/go versions across the submodules of the
//     main, feature, stable and staging branches,
//   - list and monitor the update PRs created by the automation bot
//     (including their pipeline status) and merge them once the checks
//     passed,
//   - open update PRs for services that fell behind.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/alecthomas/kong"
	"github.com/charmbracelet/x/term"

	"github.com/OpenSlides/openslides-housekeeping/internal/askpass"
	"github.com/OpenSlides/openslides-housekeeping/internal/cache"
	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
	"github.com/OpenSlides/openslides-housekeeping/internal/housekeeping"
	"github.com/OpenSlides/openslides-housekeeping/internal/tui"
)

var version = "dev"

// appCtx carries the process context so kong can inject it into Run methods
// (binding context.Context directly does not resolve in kong v1.17).
type appCtx struct{ Ctx context.Context }

func main() {
	if code := run(os.Args[1:]); code != 0 {
		os.Exit(code)
	}
}

func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cli := CLI{}
	parser, err := kong.New(&cli,
		kong.Name("openslides-housekeeping"),
		kong.Description("Housekeeping for the OpenSlides monorepo: keep openslides-go and openslides-meta versions aligned across submodules."),
		kong.Vars{"version": version},
		kong.Bind(appCtx{Ctx: ctx}),
		kong.UsageOnError(),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	pctx, err := parser.Parse(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if err := pctx.Run(); err != nil {
		if strings.Contains(err.Error(), "interrupt") {
			return 130
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

// CLI is the kong command tree.
type CLI struct {
	Org      string `help:"GitHub organization." default:"OpenSlides" env:"OSH_ORG"`
	Token    string `help:"GitHub API token (falls back to $GITHUB_TOKEN and 'gh auth token')." env:"GITHUB_TOKEN"`
	NoCache  bool   `help:"Disable the on-disk API response cache."`
	CacheDir string `help:"Directory of the on-disk API response cache (default: user cache dir)." type:"path"`
	Verbose  bool   `help:"Verbose output." short:"v"`
	NoFork   bool   `help:"Push update branches to the upstream repos instead of opening PRs from your fork."`

	TUI        tuiCmd     `cmd:"" default:"1" name:"tui" help:"Interactive TUI (default)."`
	Check      checkCmd   `cmd:"" name:"check" help:"Check meta/go alignment across submodules."`
	PRs        prsCmd     `cmd:"" name:"prs" help:"List update PRs with pipeline status."`
	Merge      mergeCmd   `cmd:"" name:"merge" help:"Merge update PRs whose checks passed."`
	Sync       syncCmd    `cmd:"" name:"sync" help:"Open update PRs for services that fell behind."`
	CacheStats cacheCmd   `cmd:"" name:"cache" help:"Show or clear the on-disk API response cache."`
	Askpass    askpassCmd `cmd:"" name:"__askpass" hidden:"" help:"(internal) ssh askpass helper for the TUI."`
}

func (c *CLI) config() *config.Config {
	cfg := config.Default()
	if c.Org != "" {
		cfg.Org = c.Org
		cfg.GoModule = "github.com/" + c.Org + "/openslides-go"
	}
	if c.Token != "" {
		cfg.Token = c.Token
	}
	if c.NoCache {
		cfg.NoCache = true
	}
	if c.CacheDir != "" {
		cfg.CacheDir = c.CacheDir
	}
	if c.NoFork {
		cfg.ForkPRs = false
	}
	cfg.Verbose = c.Verbose
	return cfg
}

func (c *CLI) engine(ctx context.Context) (*housekeeping.Engine, error) {
	cfg := c.config()
	gh, err := ghserv.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return housekeeping.NewEngine(gh, cfg), nil
}

// ---------------------------------------------------------------- tui

type tuiCmd struct{}

func (t tuiCmd) Run(ac appCtx, cli *CLI) error {
	if !term.IsTerminal(os.Stdout.Fd()) || !term.IsTerminal(os.Stdin.Fd()) {
		return fmt.Errorf("interactive TUI requires a terminal; use a CLI subcommand (check, prs, merge, sync, cache) or --help")
	}
	ctx := ac.Ctx
	eng, err := cli.engine(ctx)
	if err != nil {
		return err
	}
	return tui.Run(ctx, eng)
}

// ---------------------------------------------------------------- check

type checkCmd struct {
	Branches []string `short:"b" help:"Branches to check. Names or patterns (main, feature, stable, staging, all). Defaults to the configured patterns." sep:"none"`
}

func (c checkCmd) Run(ac appCtx, cli *CLI) error {
	// check is an explicit verification: read the mutable refs (branch
	// lists, branch-keyed trees) from the API instead of answering from
	// the disk cache, so a merge that just landed is visible immediately.
	ctx := ghserv.FreshCtx(ac.Ctx)
	eng, err := cli.engine(ctx)
	if err != nil {
		return err
	}
	cfg := eng.GitHub().Cfg()

	patterns := c.Branches
	if len(patterns) == 0 {
		patterns = cfg.BranchPatterns
	}
	cfg.BranchPatterns = patterns

	branches, err := eng.Branches(ctx)
	if err != nil {
		return err
	}
	if len(branches) == 0 {
		return fmt.Errorf("no branches matched %v", patterns)
	}

	failures := 0
	for _, branch := range branches {
		report, err := eng.Report(ctx, branch)
		if err != nil {
			fmt.Printf("%-28s ERROR: %v\n", branch, err)
			failures++
			continue
		}
		printBranchReport(report)
		if !report.OK() {
			failures++
		}
	}
	if failures > 0 {
		return fmt.Errorf("%d branch(es) have alignment issues", failures)
	}
	return nil
}

func printBranchReport(report *housekeeping.BranchReport) {
	status := "OK"
	if !report.OK() {
		status = "ISSUES"
	}
	goInfo := fmt.Sprintf("%d pins", len(report.GoPins))
	if report.GoAligned {
		goInfo = "aligned (" + goInfo + ")"
	}
	metaInfo := fmt.Sprintf("%d pins", len(report.MetaPins))
	if report.MetaAligned {
		metaInfo = "aligned (" + metaInfo + ")"
	}
	fmt.Printf("%-28s go: %-28s meta: %-24s %s\n",
		report.Branch, goInfo, metaInfo, status)
	for _, issue := range report.Issues {
		fmt.Printf("    - %s\n", issue)
	}
	for _, warning := range report.Warnings {
		fmt.Printf("    ! %s\n", warning)
	}
}

// ---------------------------------------------------------------- prs

type prsCmd struct {
	Repo  []string `short:"r" help:"Additional repos to scan (default: main repo + all submodules)." sep:"none"`
	Limit int      `help:"Maximum number of PRs to show per repo (0 = unlimited)." default:"0"`
}

func (c prsCmd) Run(ac appCtx, cli *CLI) error {
	ctx := ac.Ctx
	eng, err := cli.engine(ctx)
	if err != nil {
		return err
	}
	entries, err := housekeeping.CollectUpdatePRs(ctx, eng, c.Repo)
	printPRTable(entries)
	return err
}

// ---------------------------------------------------------------- merge

type mergeCmd struct {
	PRs          []string `arg:"" optional:"" name:"pr" placeholder:"repo#number ..." help:"PRs to merge (repo#number)."`
	All          bool     `help:"Merge all update PRs whose checks passed."`
	Method       string   `help:"Merge method: squash, rebase or merge (default: repo preference)." enum:"squash,rebase,merge," default:""`
	IgnoreChecks bool     `help:"Merge even if the checks did not pass (use with care)."`
	Yes          bool     `short:"y" help:"Skip the confirmation."`
}

func (c mergeCmd) Run(ac appCtx, cli *CLI) error {
	ctx := ac.Ctx
	eng, err := cli.engine(ctx)
	if err != nil {
		return err
	}
	targets, allOpen, err := c.collectTargets(ctx, eng)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return fmt.Errorf("no PRs selected; pass repo#number arguments or --all")
	}
	cfg := eng.GitHub().Cfg()
	mergeable := c.filterMergeable(cfg.Org, targets)
	if len(mergeable) == 0 {
		fmt.Println("nothing to merge")
		return nil
	}
	housekeeping.SortPRsByDependency(cfg, mergeable)

	fmt.Println("PRs to merge:")
	for _, t := range mergeable {
		fmt.Printf("  %s/%s#%d  %s\n", cfg.Org, t.Info.Repo, t.Info.Number, t.Info.Title)
	}
	features := collectFeatureStateForPRs(ctx, eng, mergeable)
	printOrderWarnings(housekeeping.PRMergeOrderWarnings(cfg, mergeable, allOpen, features))
	if !c.Yes && !confirmCLI("Merge these PRs? [y/N] ") {
		fmt.Println("aborted")
		return nil
	}
	mergeTargets(ctx, eng, c.Method, mergeable)
	return nil
}

func collectFeatureStateForPRs(ctx context.Context, eng *housekeeping.Engine, entries []housekeeping.PRWithChecks) []housekeeping.FeatureBranch {
	prefix := eng.GitHub().Cfg().FeaturePrefix
	seen := map[string]bool{}
	var out []housekeeping.FeatureBranch
	for _, e := range entries {
		base := e.Info.BaseRef
		if !strings.HasPrefix(base, prefix) || seen[base] {
			continue
		}
		seen[base] = true
		if fb, err := eng.FeatureBranchesForBranch(ctx, base); err == nil {
			out = append(out, fb...)
		}
	}
	return out
}

func (c mergeCmd) collectTargets(ctx context.Context, eng *housekeeping.Engine) (targets, allOpen []housekeeping.PRWithChecks, err error) {
	if c.All {
		entries, err := housekeeping.CollectUpdatePRs(ctx, eng, nil)
		if err != nil {
			return nil, nil, err
		}
		targets = append(targets, entries...)
		allOpen = entries
	}
	for _, ref := range c.PRs {
		repo, number, err := housekeeping.ParsePRRef(ref)
		if err != nil {
			return nil, nil, err
		}
		info, err := eng.GitHub().PRByNumber(ctx, repo, number)
		if err != nil {
			return nil, nil, err
		}
		summary, err := eng.GitHub().CheckSummaryFor(ctx, repo, info.HeadSHA, info.BaseRef)
		if err != nil {
			return nil, nil, err
		}
		targets = append(targets, housekeeping.PRWithChecks{Info: *info, Checks: summary})
	}
	if !c.All && len(targets) > 0 {
		allOpen, _ = housekeeping.CollectUpdatePRs(ctx, eng, nil)
	}
	return targets, allOpen, nil
}

func (c mergeCmd) filterMergeable(org string, targets []housekeeping.PRWithChecks) []housekeeping.PRWithChecks {
	var mergeable []housekeeping.PRWithChecks
	for _, t := range targets {
		reason, ok := housekeeping.MergeBlocker(t)
		switch {
		case ok:
			mergeable = append(mergeable, t)
		case c.IgnoreChecks:
			fmt.Printf("%s/%s#%d: blocked (%s), merging anyway due to --ignore-checks\n",
				org, t.Info.Repo, t.Info.Number, reason)
			mergeable = append(mergeable, t)
		default:
			fmt.Printf("%s/%s#%d: skipped: %s\n", org, t.Info.Repo, t.Info.Number, reason)
		}
	}
	return mergeable
}

func mergeTargets(ctx context.Context, eng *housekeeping.Engine, method string, mergeable []housekeeping.PRWithChecks) {
	org := eng.GitHub().Cfg().Org
	for _, t := range mergeable {
		sha, err := eng.GitHub().MergePR(ctx, t.Info, ghserv.MergeOptions{Method: method, SHA: t.Info.HeadSHA})
		if err != nil {
			fmt.Printf("  %s/%s#%d: FAILED: %v\n", org, t.Info.Repo, t.Info.Number, err)
			continue
		}
		fmt.Printf("  %s/%s#%d: merged (%s)\n", org, t.Info.Repo, t.Info.Number, shortSHA(sha))
		eng.CleanupMergedBranch(ctx, t.Info, func(format string, args ...any) {
			fmt.Printf(format+"\n", args...)
		})
	}
}

func confirmCLI(prompt string) bool {
	fmt.Print(prompt)
	var answer string
	_, _ = fmt.Scanln(&answer)
	return strings.EqualFold(strings.TrimSpace(answer), "y")
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ---------------------------------------------------------------- sync

type syncCmd struct {
	Branch     string `short:"b" required:"" help:"Branch of the main repo to sync." name:"branch"`
	GoTarget   string `help:"openslides-go target: empty = lib/openslides-go gitlink of the branch; otherwise a SHA or a branch name in openslides-go." name:"go-target"`
	MetaTarget string `help:"openslides-meta target: empty = majority pin; otherwise a SHA or a branch name in openslides-meta." name:"meta-target"`
	Combined   bool   `help:"Open one PR updating openslides-go and openslides-meta together for repos lagging on both pins."`
	DryRun     bool   `help:"Only show what would be done."`
	Yes        bool   `short:"y" help:"Skip the confirmation."`
}

func (c syncCmd) Run(ac appCtx, cli *CLI) error {
	ctx := ac.Ctx
	eng, err := cli.engine(ctx)
	if err != nil {
		return err
	}

	req := housekeeping.SyncRequest{Branch: c.Branch, GoTarget: c.GoTarget, MetaTarget: c.MetaTarget, Combined: c.Combined}
	report, err := eng.Report(ctx, c.Branch)
	if err != nil {
		return err
	}
	plan, err := eng.PlanSync(ctx, req, report)
	if err != nil {
		return err
	}

	if len(plan.Items) == 0 {
		fmt.Printf("branch %s: everything is aligned, nothing to do\n", plan.Branch)
		return nil
	}

	fmt.Printf("Sync plan for %s:\n", plan.Branch)
	printSyncPlan(plan)

	cfg := eng.GitHub().Cfg()
	openPRs, _ := housekeeping.OpenUpdatePRsByBranch(ctx, eng, nil)
	features, _ := eng.FeatureBranchesForBranch(ctx, plan.Branch)
	printOrderWarnings(housekeeping.PinOrderWarnings(cfg, plan.Branch, plan.Items, report, openPRs[plan.Branch], features))

	actionable := plan.Actionable()
	if len(actionable) == 0 {
		fmt.Println("no actionable items")
		return nil
	}
	if c.DryRun {
		return nil
	}
	if !c.Yes && !confirmCLI("\nExecute this plan? [y/N] ") {
		fmt.Println("aborted")
		return nil
	}

	results, err := eng.ExecuteSync(ctx, plan, housekeeping.SyncOptions{
		Verbose:  cli.Verbose,
		Progress: func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	})
	if err != nil {
		return err
	}
	return reportSyncResults(results)
}

func reportSyncResults(results []housekeeping.SyncResult) error {
	fmt.Println("\nResults:")
	failed := 0
	for _, r := range results {
		state := "ok"
		if !r.OK {
			state = "FAILED"
			failed++
		}
		if r.PRURL != "" {
			fmt.Printf("  %-28s %s %s\n", r.Item.Repo, state, r.PRURL)
		} else {
			fmt.Printf("  %-28s %s (%s)\n", r.Item.Repo, state, r.Message)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d item(s) failed", failed)
	}
	return nil
}

// ---------------------------------------------------------------- askpass

// askpassCmd is the SSH_ASKPASS helper. ssh invokes this binary with the
// prompt as its only argument when a passphrase is needed; the prompt is
// forwarded to the running TUI (or read from the terminal in CLI mode).
type askpassCmd struct {
	Prompt string `arg:"" optional:"" name:"prompt" placeholder:"prompt"`
}

func (c askpassCmd) Run() error {
	answer, err := askpass.Helper(c.Prompt)
	if err != nil {
		// No TUI listening: prompt on the controlling terminal.
		answer, err = askpass.FromTerminal(c.Prompt)
		if err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(os.Stdout, answer); err != nil {
		return err
	}
	return nil
}

// ---------------------------------------------------------------- cache

type cacheCmd struct {
	Clear bool `help:"Delete all cached entries."`
}

func (c cacheCmd) Run(cli *CLI) error {
	cfg := cli.config()
	store := cache.New(cfg.CacheDir, !cfg.NoCache)

	if c.Clear {
		if err := store.Clear(); err != nil {
			return err
		}
		fmt.Printf("cleared cache directory %s\n", store.Dir())
		return nil
	}

	entries, bytes := store.Stats()
	fmt.Printf("cache dir: %s\n", store.Dir())
	fmt.Printf("enabled:   %v\n", store.Enabled())
	fmt.Printf("entries:   %d\n", entries)
	fmt.Printf("size:      %s\n", humanBytes(bytes))
	return nil
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
