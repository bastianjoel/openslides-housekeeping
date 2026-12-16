package housekeeping

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// PinKind distinguishes the two version sources that must stay aligned.
type PinKind string

const (
	// PinGo pins openslides-go via the go.mod pseudo version.
	PinGo PinKind = "go"
	// PinMeta pins openslides-meta via the meta submodule.
	PinMeta PinKind = "meta"
	// PinGoMeta updates openslides-go and openslides-meta in one PR.
	PinGoMeta PinKind = "go+meta"
)

// Pin is a single openslides-go or openslides-meta version reference found
// inside a submodule of the main repo.
type Pin struct {
	Service string // submodule repo name, e.g. openslides-cli
	Path    string // submodule path in the main repo
	Kind    PinKind
	SHA     string // full or 12 char prefixed SHA
	Version string // raw version (pseudo version for go pins)
	// Date is the committer date of the pinned commit (zero when unknown).
	Date time.Time
}

// BranchReport is the alignment state of one branch of the main repo.
type BranchReport struct {
	Branch    string
	MainSHA   string
	GoGitlink string // commit of lib/openslides-go on this branch
	// GoBranchHead is the head of the openslides-go branch itself. The
	// update PRs of the services track this head, so it is the primary go
	// alignment reference whenever the go repo carries the branch: a
	// consistent set of lagging pins is still behind it.
	GoBranchHead string
	GoPins       []Pin
	MetaPins     []Pin

	// TargetGo / TargetMeta are the recommended alignment targets.
	TargetGo   string
	TargetMeta string

	GoAligned   bool
	MetaAligned bool
	Issues      []string
	// Warnings are non blocking observations, e.g. the meta pin of
	// openslides-go itself lagging behind while all services agree, or a
	// branch missing in the main repo or one service repo (feature
	// branches only need to exist where they are touched).
	Warnings []string
}

// OK reports whether the branch is fully aligned.
func (r *BranchReport) OK() bool {
	return r.GoAligned && r.MetaAligned && len(r.Issues) == 0
}

// Engine runs checks and syncs against GitHub.
type Engine struct {
	gh  *ghserv.Service
	cfg *config.Config
}

// NewEngine creates a housekeeping engine.
func NewEngine(gh *ghserv.Service, cfg *config.Config) *Engine {
	return &Engine{gh: gh, cfg: cfg}
}

// GitHub returns the underlying API service (used by the TUI).
func (e *Engine) GitHub() *ghserv.Service { return e.gh }

// SubserviceNames returns the names of all repos that appear as submodules
// of the main repo (at the given branch), including the go library itself.
func (e *Engine) SubserviceNames(ctx context.Context, branch string) ([]string, error) {
	subs, err := e.gh.Submodules(ctx, e.cfg.MainRepo, branch)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(subs))
	for path := range subs {
		names = append(names, repoNameFromPath(path))
	}
	sort.Strings(names)
	return names, nil
}

// Branches returns the selected branches across the main repo and all its
// submodule repos, sorted with main first. Feature branches do not need to
// exist in every repo, so the union of matching branches is reported.
func (e *Engine) Branches(ctx context.Context) ([]string, error) {
	repos, err := e.ScanRepos(ctx, "main")
	if err != nil {
		// Without submodule knowledge fall back to the main repo only.
		repos = []string{e.cfg.MainRepo}
	}

	selected := map[string]bool{}
	var (
		mu      sync.Mutex
		mainErr error
		wg      sync.WaitGroup
		sem     = make(chan struct{}, 6)
	)
	for _, repo := range repos {
		wg.Add(1)
		go func(repo string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			all, err := e.gh.Branches(ctx, repo)
			if err != nil {
				if repo == e.cfg.MainRepo {
					mu.Lock()
					mainErr = err
					mu.Unlock()
				}
				return // a service repo we cannot inspect must not break the list
			}
			mu.Lock()
			for _, b := range all {
				if e.cfg.IsBranchSelected(b) {
					selected[b] = true
				}
			}
			mu.Unlock()
		}(repo)
	}
	wg.Wait()
	if mainErr != nil {
		return nil, mainErr
	}

	var names []string
	for b := range selected {
		names = append(names, b)
	}
	sort.Slice(names, func(i, j int) bool {
		return BranchSortKey(names[i]) < BranchSortKey(names[j])
	})
	return names, nil
}

// BranchLastCommit returns the committer time of the newest commit of the
// given branch. The branch does not need to exist in the main repo: the
// first repo (main repo first) that has the branch is inspected.
func (e *Engine) BranchLastCommit(ctx context.Context, branch string) (time.Time, string, error) {
	repos := []string{e.cfg.MainRepo}
	if subs, err := e.gh.Submodules(ctx, e.cfg.MainRepo, "main"); err == nil {
		subRepos := make([]string, 0, len(subs))
		for path := range subs {
			subRepos = append(subRepos, repoNameFromPath(path))
		}
		sort.Strings(subRepos)
		repos = append(repos, subRepos...)
	}
	for _, repo := range repos {
		sha, err := e.gh.BranchHead(ctx, repo, branch)
		if err != nil {
			continue
		}
		ts, err := e.gh.CommitTimestamp(ctx, repo, sha)
		if err != nil {
			return time.Time{}, "", err
		}
		t, err := time.Parse("20060102150405", ts)
		if err != nil {
			return time.Time{}, "", fmt.Errorf("parse commit time of %s@%s: %w", repo, ShortSHA(sha), err)
		}
		return t, repo, nil
	}
	return time.Time{}, "", fmt.Errorf("%w: branch %s in any repo of %s", ghserv.ErrNotFound, branch, e.cfg.Org)
}

// BranchSortKey orders branches with main first, then feature, stable and
// staging branches, everything else last.
func BranchSortKey(branch string) string {
	switch {
	case branch == "main":
		return "0"
	case strings.HasPrefix(branch, "feature/"):
		return "1" + branch
	case strings.HasPrefix(branch, "stable/"):
		return "2" + branch
	case strings.HasPrefix(branch, "staging"):
		return "3" + branch
	default:
		return "4" + branch
	}
}

// repoNameFromPath derives the repo name from a submodule path, e.g.
// "lib/openslides-go" -> "openslides-go".
func repoNameFromPath(path string) string {
	parts := strings.Split(path, "/")
	return parts[len(parts)-1]
}

// ScanRepos returns the main repo plus all submodule repos (as found on the
// given reference branch) that should be scanned for update PRs.
func (e *Engine) ScanRepos(ctx context.Context, refBranch string) ([]string, error) {
	subs, err := e.gh.Submodules(ctx, e.cfg.MainRepo, refBranch)
	if err != nil {
		return nil, err
	}
	repos := map[string]bool{e.cfg.MainRepo: true}
	for path := range subs {
		repos[repoNameFromPath(path)] = true
	}
	out := make([]string, 0, len(repos))
	for r := range repos {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

// Report checks the alignment of openslides-go and openslides-meta versions
// across all submodules of the main repo at the given branch. Every service
// repo is inspected at the head of its own branch, so pins that moved after
// the last submodule bump of the monorepo are visible; only when a service
// repo does not carry the branch does the gitlink snapshot of the main repo
// stand in for it. The branch does not need to exist in the main repo:
// feature branches may only exist in some of the service repos, in which
// case the submodule set of main tells which repos to look at.
func (e *Engine) Report(ctx context.Context, branch string) (*BranchReport, error) {
	report := &BranchReport{Branch: branch}

	// One lookup decides both whether the main repo carries the branch and
	// its head; HasBranch on top would list the branches twice.
	mainHead, err := e.gh.BranchHead(ctx, e.cfg.MainRepo, branch)
	mainHasBranch := err == nil
	if err != nil && !errors.Is(err, ghserv.ErrNotFound) {
		return nil, err
	}
	if !mainHasBranch {
		// Feature branches only need to exist in the repos they touch:
		// a missing branch in the main repo (or a service repo below)
		// is normal and only a warning.
		report.Warnings = append(report.Warnings, fmt.Sprintf(
			"branch %s does not exist in %s; comparing the feature branches of the service repos only",
			branch, e.cfg.MainRepo))
	}

	subsRef := "main"
	if mainHasBranch {
		subsRef = branch
		report.MainSHA = mainHead
	}

	subs, err := e.gh.Submodules(ctx, e.cfg.MainRepo, subsRef)
	if err != nil {
		return nil, err
	}

	// Determine the commit to inspect per submodule path: the head of the
	// service repo's own branch. Inspecting the gitlink snapshots of the
	// main repo alone would hide pins that moved in the service repos
	// after the last submodule bump; the gitlink stands in only when the
	// service repo does not carry the branch. The heads are fetched
	// concurrently — a fresh check reads every one of them from the API.
	paths := make([]string, 0, len(subs))
	for path := range subs {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	type headResult struct {
		sha string
		err error
	}
	heads := make([]headResult, len(paths))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, path := range paths {
		wg.Add(1)
		go func(i int, path string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sha, err := e.gh.BranchHead(ctx, repoNameFromPath(path), branch)
			heads[i] = headResult{sha: sha, err: err}
		}(i, path)
	}
	wg.Wait()

	type inspect struct {
		path string
		ref  string
	}
	var toInspect []inspect
	for i, path := range paths {
		repo := repoNameFromPath(path)
		if repo == e.cfg.GoRepo && heads[i].err == nil {
			report.GoBranchHead = heads[i].sha
		}
		switch {
		case heads[i].err == nil:
			toInspect = append(toInspect, inspect{path: path, ref: heads[i].sha})
		case errors.Is(heads[i].err, ghserv.ErrNotFound) && mainHasBranch:
			toInspect = append(toInspect, inspect{path: path, ref: subs[path]})
		case errors.Is(heads[i].err, ghserv.ErrNotFound):
			// No gitlink fallback without the branch in the main repo:
			// the repo simply takes part without pins, not an issue.
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s: branch %s does not exist", repo, branch))
		default:
			report.Issues = append(report.Issues, fmt.Sprintf("%s: %v", repo, heads[i].err))
		}
	}
	if report.GoBranchHead == "" {
		// The go repo carries the branch like any other service in
		// practice; fetch its head separately only when it is not among
		// the submodules. Its head is the primary go reference: the
		// update PRs of the services track it.
		if head, err := e.gh.BranchHead(ctx, e.cfg.GoRepo, branch); err == nil {
			report.GoBranchHead = head
		}
	}

	// Collect submodule commits concurrently.
	type result struct {
		path string
		pins []Pin
		err  error
	}
	results := make(chan result)

	for _, in := range toInspect {
		wg.Add(1)
		go func(in inspect) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			pins, err := e.pinsForSubmodule(ctx, in.path, in.ref)
			results <- result{path: in.path, pins: pins, err: err}
		}(in)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	for r := range results {
		if r.err != nil {
			report.Issues = append(report.Issues, fmt.Sprintf("%s: %v", r.path, r.err))
			continue
		}
		if r.path == e.cfg.GoSubmodulePath {
			// The go submodule itself defines the go version of this branch.
			for _, p := range r.pins {
				if p.Kind == PinMeta {
					report.MetaPins = append(report.MetaPins, p)
				}
			}
			continue
		}
		report.GoPins = append(report.GoPins, filterPins(r.pins, PinGo)...)
		report.MetaPins = append(report.MetaPins, filterPins(r.pins, PinMeta)...)
	}

	if mainHasBranch {
		if sha, ok := subs[e.cfg.GoSubmodulePath]; ok {
			report.GoGitlink = sha
		}
	}

	sort.Slice(report.GoPins, func(i, j int) bool { return report.GoPins[i].Service < report.GoPins[j].Service })
	sort.Slice(report.MetaPins, func(i, j int) bool { return report.MetaPins[i].Service < report.MetaPins[j].Service })

	e.fillPinDates(ctx, report)
	e.evaluateAlignment(ctx, report)
	return report, nil
}

// fillPinDates fetches the committer date of every pinned commit (display
// only, best effort). Dates are fetched once per repo+SHA and cached on
// disk, so repeated branches mostly hit the cache.
func (e *Engine) fillPinDates(ctx context.Context, report *BranchReport) {
	groups := []struct {
		pins []Pin
		repo string
	}{
		{report.GoPins, e.cfg.GoRepo},
		{report.MetaPins, e.cfg.MetaRepo},
	}

	// One fetch per distinct repo+SHA, no matter how many pins share it.
	type job struct{ repo, sha string }
	var jobs []job
	seen := map[string]bool{}
	for _, g := range groups {
		for _, p := range g.pins {
			if key := g.repo + "@" + p.SHA; !seen[key] {
				seen[key] = true
				jobs = append(jobs, job{repo: g.repo, sha: p.SHA})
			}
		}
	}

	dates := make(map[string]time.Time, len(jobs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			at, err := e.gh.CommitDate(ctx, j.repo, j.sha)
			if err != nil {
				return
			}
			mu.Lock()
			dates[j.repo+"@"+j.sha] = at
			mu.Unlock()
		}(j)
	}
	wg.Wait()

	for _, g := range groups {
		for i := range g.pins {
			if at, ok := dates[g.repo+"@"+g.pins[i].SHA]; ok {
				g.pins[i].Date = at
			}
		}
	}
}

// pinsForSubmodule inspects a submodule commit and returns the go/meta pins
// it contains.
func (e *Engine) pinsForSubmodule(ctx context.Context, path, sha string) ([]Pin, error) {
	repo := repoNameFromPath(path)
	entries, err := e.gh.Tree(ctx, repo, sha)
	if err != nil {
		return nil, err
	}

	var pins []Pin
	for _, entry := range entries {
		switch {
		case entry.Path == "go.mod" && entry.Type == "blob":
			content, err := e.gh.FileAt(ctx, repo, sha, "go.mod")
			if err != nil {
				return nil, err
			}
			if version, ok := GoVersionFromGoMod(content, e.cfg.GoModule); ok {
				if pinSHA, ok := SHAFromVersion(version); ok {
					pins = append(pins, Pin{
						Service: repo,
						Path:    path,
						Kind:    PinGo,
						SHA:     pinSHA,
						Version: version,
					})
				}
			}
		case entry.Path == e.cfg.MetaSubmodulePath && entry.Type == "commit":
			pins = append(pins, Pin{
				Service: repo,
				Path:    path,
				Kind:    PinMeta,
				SHA:     entry.SHA,
				Version: entry.SHA,
			})
		}
	}
	return pins, nil
}

func filterPins(pins []Pin, kind PinKind) []Pin {
	var out []Pin
	for _, p := range pins {
		if p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

// evaluateAlignment computes the alignment state and targets of a report.
func (e *Engine) evaluateAlignment(ctx context.Context, report *BranchReport) {
	// Go alignment: every go pin must match the alignment reference. The
	// head of openslides-go@branch is the reference the update PRs track;
	// the gitlink of lib/openslides-go on this branch stands in when the
	// go repo does not carry the branch, and the majority pin is the last
	// resort. A consistent set of lagging pins is therefore still behind.
	ref, refLabel := "", ""
	switch {
	case report.GoBranchHead != "":
		ref, refLabel = report.GoBranchHead, fmt.Sprintf("head of %s@%s", e.cfg.GoRepo, report.Branch)
	case report.GoGitlink != "":
		ref, refLabel = report.GoGitlink, fmt.Sprintf("gitlink of %s on %s@%s", e.cfg.GoRepo, e.cfg.MainRepo, report.Branch)
	case len(report.GoPins) > 0:
		ref, refLabel = majoritySHA(report.GoPins), "majority pin"
	}
	report.GoAligned = true
	if ref != "" {
		for _, group := range groupPins(report.GoPins) {
			if SHAEquals(group.sha, ref) {
				continue
			}
			report.GoAligned = false
			report.Issues = append(report.Issues, fmt.Sprintf(
				"openslides-go: %s pin %s instead of %s %s",
				strings.Join(group.services, ", "), ShortSHA(group.sha), refLabel, ShortSHA(ref)))
		}
	}
	report.TargetGo = ref

	// The monorepo gitlink lagging behind the branch head is expected
	// between submodule bumps of the main repo: warn, do not fail.
	if report.GoGitlink != "" && report.GoBranchHead != "" && !SHAEquals(report.GoGitlink, report.GoBranchHead) {
		report.Warnings = append(report.Warnings, fmt.Sprintf(
			"%s gitlink on %s@%s points to %s, head of %s@%s is %s",
			e.cfg.GoRepo, e.cfg.MainRepo, report.Branch, ShortSHA(report.GoGitlink),
			e.cfg.GoRepo, report.Branch, ShortSHA(report.GoBranchHead)))
	}

	// Meta alignment among the consumer repos. The meta pin of
	// openslides-go itself is treated separately: it is maintained
	// independently of the services, so diverging from the target is only
	// a warning.
	consumers := make([]Pin, 0, len(report.MetaPins))
	for _, p := range report.MetaPins {
		if p.Service != e.cfg.GoRepo {
			consumers = append(consumers, p)
		}
	}
	report.MetaAligned = allPinsEqual(consumers)
	if len(consumers) > 0 && !report.MetaAligned {
		for _, group := range groupPins(consumers) {
			report.Issues = append(report.Issues, fmt.Sprintf(
				"openslides-meta diverges: %s pin %s",
				strings.Join(group.services, ", "), ShortSHA(group.sha)))
		}
	}
	report.TargetMeta = e.metaTarget(ctx, report.MetaPins)
	for _, p := range report.MetaPins {
		if p.Service == e.cfg.GoRepo && report.TargetMeta != "" && !SHAEquals(p.SHA, report.TargetMeta) {
			report.Warnings = append(report.Warnings, fmt.Sprintf(
				"%s pins meta %s instead of target %s",
				p.Service, ShortSHA(p.SHA), ShortSHA(report.TargetMeta)))
		}
	}
}

// metaTarget returns the openslides-meta commit the services should align
// to. The pin of openslides-go itself does not count towards the majority:
// the go library tracks meta independently of the services. When several
// pins are equally common, the newest commit wins (commit timestamps are
// fetched from the meta repo and cached); failures fall back to the
// lexicographically smallest SHA.
func (e *Engine) metaTarget(ctx context.Context, pins []Pin) string {
	if len(pins) == 0 {
		return ""
	}
	consumers := make([]Pin, 0, len(pins))
	for _, p := range pins {
		if p.Service != e.cfg.GoRepo {
			consumers = append(consumers, p)
		}
	}
	if len(consumers) == 0 {
		return majoritySHA(pins)
	}
	groups := groupPins(consumers)
	sort.Slice(groups, func(i, j int) bool {
		if len(groups[i].services) != len(groups[j].services) {
			return len(groups[i].services) > len(groups[j].services)
		}
		return groups[i].sha < groups[j].sha
	})
	tied := 1
	for _, g := range groups[1:] {
		if len(g.services) != len(groups[0].services) {
			break
		}
		tied++
	}
	candidates := groups[:tied]
	if len(candidates) == 1 {
		return candidates[0].sha
	}

	// Tie: prefer the newest commit among the candidates.
	type candidate struct {
		sha string
		at  time.Time
	}
	dated := make([]candidate, len(candidates))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, g := range candidates {
		wg.Add(1)
		go func(i int, sha string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ts, err := e.gh.CommitTimestamp(ctx, e.cfg.MetaRepo, sha)
			if err != nil {
				return
			}
			if t, err := time.Parse("20060102150405", ts); err == nil {
				dated[i] = candidate{sha: sha, at: t}
			}
		}(i, g.sha)
	}
	wg.Wait()

	best := candidates[0].sha
	var bestAt time.Time
	for _, c := range dated {
		if c.at.IsZero() {
			continue
		}
		if bestAt.IsZero() || c.at.After(bestAt) {
			best, bestAt = c.sha, c.at
		}
	}
	return best
}

type pinGroup struct {
	sha      string
	services []string
}

func allPinsEqual(pins []Pin) bool {
	if len(pins) == 0 {
		return true
	}
	first := pins[0].SHA
	for _, p := range pins[1:] {
		if !SHAEquals(p.SHA, first) {
			return false
		}
	}
	return true
}

// groupPins groups pins by SHA (prefix aware), retaining the longest SHA
// representation seen in each group.
func groupPins(pins []Pin) []pinGroup {
	var groups []pinGroup
	for _, p := range pins {
		merged := false
		for i := range groups {
			if SHAEquals(groups[i].sha, p.SHA) {
				if len(p.SHA) > len(groups[i].sha) {
					groups[i].sha = p.SHA
				}
				groups[i].services = append(groups[i].services, p.Service)
				merged = true
				break
			}
		}
		if !merged {
			groups = append(groups, pinGroup{sha: p.SHA, services: []string{p.Service}})
		}
	}
	return groups
}

// majoritySHA returns the SHA most pins point to. Ties are broken by the
// lexicographically smallest SHA to keep the result deterministic.
func majoritySHA(pins []Pin) string {
	if len(pins) == 0 {
		return ""
	}
	groups := groupPins(pins)
	sort.Slice(groups, func(i, j int) bool {
		if len(groups[i].services) != len(groups[j].services) {
			return len(groups[i].services) > len(groups[j].services)
		}
		return groups[i].sha < groups[j].sha
	})
	return groups[0].sha
}
