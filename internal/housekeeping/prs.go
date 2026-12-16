package housekeeping

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// PRWithChecks bundles an update PR with its pipeline state.
type PRWithChecks struct {
	Info   ghserv.PRInfo
	Checks *ghserv.CheckSummary
	// HeadAt is the committer date of the head commit (zero when unknown).
	HeadAt time.Time
	Err    error
}

// PRBatch is the outcome of one repo in a streamed collection.
type PRBatch struct {
	Repo    string
	Entries []PRWithChecks
	Err     error
}

// CollectUpdatePRs scans the main repo, all its submodules and the given
// extra repos for open openslides-go / openslides-meta update PRs and
// collects their check status. A fully successful result is written to the
// on-disk snapshot (see LoadCachedPRs).
func CollectUpdatePRs(ctx context.Context, eng *Engine, extraRepos []string) ([]PRWithChecks, error) {
	return collectUpdatePRs(ctx, eng, extraRepos, nil)
}

// CollectUpdatePRsStreamed works like CollectUpdatePRs, but calls emit once
// per repo after its PRs and checks have been fetched, so callers can show
// results while the scan is still running. A failing repo is emitted with
// its error and does not abort the scan; the returned error joins all repo
// errors.
func CollectUpdatePRsStreamed(ctx context.Context, eng *Engine, extraRepos []string, emit func(PRBatch)) ([]PRWithChecks, error) {
	return collectUpdatePRs(ctx, eng, extraRepos, emit)
}

func collectUpdatePRs(ctx context.Context, eng *Engine, extraRepos []string, emit func(PRBatch)) ([]PRWithChecks, error) {
	repos, err := scanRepos(ctx, eng, extraRepos)
	if err != nil {
		return nil, err
	}

	cfg := eng.GitHub().Cfg()
	var (
		mu   sync.Mutex
		all  []PRWithChecks
		errs []error
		wg   sync.WaitGroup
		sem  = make(chan struct{}, 4)
	)
	for _, repo := range repos {
		wg.Add(1)
		go func(repo string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			entries, err := scanRepoPRs(ctx, eng, cfg, repo)
			if err != nil {
				entries = nil
			}
			mu.Lock()
			if err != nil {
				errs = append(errs, fmt.Errorf("list %s: %w", repo, err))
			}
			if emit != nil {
				emit(PRBatch{Repo: repo, Entries: entries, Err: err})
			}
			all = append(all, entries...)
			mu.Unlock()
		}(repo)
	}
	wg.Wait()
	sortPRsWithChecks(all)
	if len(errs) > 0 {
		return all, errors.Join(errs...)
	}
	if ctx.Err() != nil {
		return all, ctx.Err()
	}
	savePRSnapshot(eng, all)
	return all, nil
}

// scanRepos resolves the repos to scan, falling back to just the main repo
// when submodule discovery fails.
func scanRepos(ctx context.Context, eng *Engine, extraRepos []string) ([]string, error) {
	repos, err := eng.ScanRepos(ctx, "main")
	if err != nil {
		repos = []string{eng.GitHub().Cfg().MainRepo}
	}
	for _, r := range extraRepos {
		repos = appendUnique(repos, r)
	}
	return repos, nil
}

// scanRepoPRs lists the update PRs of one repo and fetches their check
// summaries concurrently.
func scanRepoPRs(ctx context.Context, eng *Engine, cfg *config.Config, repo string) ([]PRWithChecks, error) {
	prs, err := eng.GitHub().OpenPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	var entries []PRWithChecks
	for _, pr := range prs {
		if pr.Draft {
			continue
		}
		if !cfg.IsUpdatePR(pr.Author, pr.HeadRef, pr.Title) {
			continue
		}
		entries = append(entries, PRWithChecks{Info: pr})
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	sem := make(chan struct{}, 6)
	for i := range entries {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			summary, err := eng.GitHub().CheckSummaryFor(ctx, entries[i].Info.Repo, entries[i].Info.HeadSHA, entries[i].Info.BaseRef)
			mu.Lock()
			entries[i].Checks = summary
			entries[i].Err = err
			mu.Unlock()
			// The head commit date is display-only; failures stay silent.
			if at, err := eng.GitHub().CommitDate(ctx, entries[i].Info.Repo, entries[i].Info.HeadSHA); err == nil {
				mu.Lock()
				entries[i].HeadAt = at
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	return entries, nil
}

func sortPRsWithChecks(entries []PRWithChecks) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Info.Repo != entries[j].Info.Repo {
			return entries[i].Info.Repo < entries[j].Info.Repo
		}
		return entries[i].Info.Number < entries[j].Info.Number
	})
}

// prSnapshotTTL bounds how old an instantly displayed PR list may be. The
// list is only a starting point — every load refreshes it in the background
// — so a long TTL is safe.
const prSnapshotTTL = 720 * time.Hour

// prSnapshotEntry is the serializable form of PRWithChecks; the per-entry
// error is deliberately not stored.
type prSnapshotEntry struct {
	Info   ghserv.PRInfo        `json:"info"`
	Checks *ghserv.CheckSummary `json:"checks,omitempty"`
	HeadAt time.Time            `json:"headAt,omitempty"`
}

type prSnapshot struct {
	At      time.Time         `json:"at"`
	Entries []prSnapshotEntry `json:"entries"`
}

// LoadCachedPRs returns the PR list of the last fully successful collection
// if a recent enough snapshot exists. It lets the PRs tab show the known
// PRs immediately while a fresh scan runs in the background.
func LoadCachedPRs(eng *Engine) ([]PRWithChecks, time.Time) {
	data, ok := eng.GitHub().Cache().Get("prs:snapshot", prSnapshotTTL)
	if !ok {
		return nil, time.Time{}
	}
	var snap prSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, time.Time{}
	}
	entries := make([]PRWithChecks, 0, len(snap.Entries))
	for _, se := range snap.Entries {
		entries = append(entries, PRWithChecks{Info: se.Info, Checks: se.Checks, HeadAt: se.HeadAt})
	}
	return entries, snap.At
}

// savePRSnapshot stores the collected list for the next instant display.
func savePRSnapshot(eng *Engine, entries []PRWithChecks) {
	snap := prSnapshot{At: time.Now()}
	for _, e := range entries {
		snap.Entries = append(snap.Entries, prSnapshotEntry{Info: e.Info, Checks: e.Checks, HeadAt: e.HeadAt})
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	eng.GitHub().Cache().Put("prs:snapshot", data)
}

// OpenUpdatePR is an open update PR with its pipeline state.
type OpenUpdatePR struct {
	Repo   string
	Number int
	// Kind is PinGo, PinMeta or PinGoMeta, matching the head branch prefix.
	Kind      PinKind
	URL       string
	HeadOwner string
	HeadSHA   string
	// Checks is the pipeline state of the head commit; nil when the state
	// could not be fetched.
	Checks *ghserv.CheckSummary
}

// OpenUpdatePRsByBranch scans all repos (like CollectUpdatePRs) for open
// update PRs — bot and fork PRs alike — and indexes them by the base branch
// they update, so callers can tell which branches already have a fix in
// flight. Repo errors are collected but do not hide the other repos.
func OpenUpdatePRsByBranch(ctx context.Context, eng *Engine, extraRepos []string) (map[string][]OpenUpdatePR, error) {
	repos, err := scanRepos(ctx, eng, extraRepos)
	if err != nil {
		return nil, err
	}

	cfg := eng.GitHub().Cfg()
	index := map[string][]OpenUpdatePR{}
	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
		sem  = make(chan struct{}, 4)
	)
	for _, repo := range repos {
		wg.Add(1)
		go func(repo string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			prs, err := eng.GitHub().OpenPRs(ctx, repo)
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("list %s: %w", repo, err))
				mu.Unlock()
				return
			}
			mu.Lock()
			for _, pr := range prs {
				if pr.Draft || !cfg.IsUpdatePR(pr.Author, pr.HeadRef, pr.Title) {
					continue
				}
				index[pr.BaseRef] = append(index[pr.BaseRef], OpenUpdatePR{
					Repo:      repo,
					Number:    pr.Number,
					Kind:      updatePRKind(pr.HeadRef, pr.Title),
					URL:       pr.URL,
					HeadOwner: pr.HeadOwner,
					HeadSHA:   pr.HeadSHA,
				})
			}
			mu.Unlock()
		}(repo)
	}
	wg.Wait()

	// Fetch the pipeline state of every PR in flight so callers can tell
	// whether the fix is green. Per-PR failures stay silent: the entry
	// simply keeps no check state.
	checkSem := make(chan struct{}, 6)
	for baseRef, prs := range index {
		for i := range prs {
			wg.Add(1)
			go func(pr *OpenUpdatePR, baseRef string) {
				defer wg.Done()
				checkSem <- struct{}{}
				defer func() { <-checkSem }()
				summary, err := eng.GitHub().CheckSummaryFor(ctx, pr.Repo, pr.HeadSHA, baseRef)
				if err == nil {
					pr.Checks = summary
				}
			}(&prs[i], baseRef)
		}
	}
	wg.Wait()

	if len(errs) > 0 {
		return index, errors.Join(errs...)
	}
	return index, nil
}

func updatePRKind(headRef, title string) PinKind {
	switch {
	case strings.HasPrefix(headRef, "dep/update-go-meta-"):
		return PinGoMeta
	case strings.HasPrefix(headRef, "dep/update-meta-"):
		return PinMeta
	case strings.HasPrefix(headRef, "dep/update-go-"):
		return PinGo
	}
	low := strings.ToLower(title)
	hasGo := strings.Contains(low, "openslides-go")
	hasMeta := strings.Contains(low, "meta")
	switch {
	case hasGo && hasMeta:
		return PinGoMeta
	case hasMeta:
		return PinMeta
	default:
		return PinGo
	}
}

func appendUnique(list []string, item string) []string {
	for _, l := range list {
		if l == item {
			return list
		}
	}
	return append(list, item)
}

// ParsePRRef parses a "repo#number" reference.
func ParsePRRef(ref string) (string, int, error) {
	parts := strings.Split(ref, "#")
	if len(parts) != 2 || parts[0] == "" {
		return "", 0, fmt.Errorf("invalid PR reference %q, expected repo#number", ref)
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil {
		return "", 0, fmt.Errorf("invalid PR number in %q: %w", ref, err)
	}
	return parts[0], number, nil
}

// MergeBlocker reports why a PR cannot be merged right now. The boolean is
// true if merging is allowed.
func MergeBlocker(pr PRWithChecks) (string, bool) {
	info := pr.Info
	if info.Draft {
		return "PR is a draft", false
	}
	if pr.Err != nil {
		return fmt.Sprintf("check state unknown: %v", pr.Err), false
	}
	if pr.Checks == nil {
		return "no check information", false
	}
	switch pr.Checks.State {
	case ghserv.CheckFailure:
		if pr.Checks.Required {
			return fmt.Sprintf("%d required checks failed (%d of %d in total)",
				pr.Checks.RequiredFailed, pr.Checks.Failed, pr.Checks.Total), false
		}
		return fmt.Sprintf("%d of %d checks failed", pr.Checks.Failed, pr.Checks.Total), false
	case ghserv.CheckPending:
		if pr.Checks.Required {
			return fmt.Sprintf("%d required checks still running", pr.Checks.RequiredPending), false
		}
		return fmt.Sprintf("%d checks still running", pr.Checks.Pending), false
	case ghserv.CheckNone:
		return "no checks reported yet", false
	}
	if !info.Mergeable && info.MergeableState != "" && info.MergeableState != "clean" {
		return "PR is not cleanly mergeable (" + info.MergeableState + ")", false
	}
	return "", true
}

// CleanupMergedBranch deletes the head branch of a merged update PR from
// the fork it lives on. The dep/ branches are scratch space for update PRs;
// without cleanup they pile up on the fork. Only the user's own fork can be
// cleaned up — the token cannot delete branches of other people's forks,
// like the automation bot's. The cleanup is best effort: a failed delete
// never fails the merge and only reports through logf.
func (e *Engine) CleanupMergedBranch(ctx context.Context, info ghserv.PRInfo, logf func(string, ...any)) {
	if !strings.HasPrefix(info.HeadRef, "dep/") {
		return
	}
	login, err := e.gh.UserLogin(ctx)
	if err != nil {
		return
	}
	if info.HeadOwner != login {
		return
	}
	if err := e.gh.DeleteBranch(ctx, login, info.Repo, info.HeadRef); err != nil {
		logf("  warning: could not delete branch %s: %v", info.HeadRef, err)
		return
	}
	logf("  deleted branch %s from your fork", info.HeadRef)
}
