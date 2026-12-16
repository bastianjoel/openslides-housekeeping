package housekeeping

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// mainBranch is the branch feature branches are updated from.
const mainBranch = "main"

// checkPollEvery is how often the CI of a feature update merge is polled
// while waiting for the pipelines.
const checkPollEvery = 30 * time.Second

// FeatureBranch is a feature branch (of the main repo or one of its
// submodule repos) with its state relative to main, as listed by the
// Feature Update pane.
type FeatureBranch struct {
	// Repo is the repository the branch lives in, without the org, e.g.
	// "OpenSlides" or "openslides-client".
	Repo string
	// Name is the branch name, e.g. "feature/vote".
	Name string
	// Head is the commit SHA the branch points to.
	Head string
	// LastCommit is the committer time of Head, used to classify the branch
	// as stale. Zero when it could not be resolved (then the branch is
	// treated as active).
	LastCommit time.Time
	// Ahead is the number of commits the branch has that main lacks.
	Ahead int
	// Behind is the number of commits main has that the branch lacks.
	Behind int
}

// Key identifies the branch across all repos ("repo/name"): the same branch
// name can live in several repos.
func (f FeatureBranch) Key() string { return f.Repo + "/" + f.Name }

// UpToDate reports whether the branch already contains all of main.
func (f FeatureBranch) UpToDate() bool { return f.Behind == 0 }

// FeatureUpdateResult is the outcome of updating one feature branch.
type FeatureUpdateResult struct {
	// Repo is the repository the branch was updated in, without the org.
	Repo string
	// Branch is the feature branch that was updated.
	Branch string
	// OK reports whether the branch was pushed to the org repo.
	OK bool
	// Message describes the outcome (or the reason it stopped).
	Message string
	// PRURL is the merge PR the update ran through (empty if none was
	// reached or needed).
	PRURL string
	// MergeSHA is the merge commit that was pushed to the feature branch.
	MergeSHA string
	// Conflicts lists the paths of a manual merge conflict (conflicts that
	// could not be resolved automatically); empty otherwise.
	Conflicts []string
	// Stage names where the update stopped: merge, pr, checks, confirm or
	// push (empty when it completed).
	Stage string
}

// FeatureUpdateOptions controls one feature branch update.
type FeatureUpdateOptions struct {
	// DryRun logs the steps without touching any repo.
	DryRun bool
	// Verbose streams the git command lines and their output.
	Verbose bool
	// Progress receives the human readable step logs.
	Progress func(format string, args ...any)
	// ConfirmPush is asked once the CI passed, before the final push to the
	// org repo. Returning false aborts the update before the push. It may be
	// nil (then the push happens without asking, e.g. in tests).
	ConfirmPush func(repo, branch, sha string) bool
	// WaitTimeout overrides cfg.FeatureWaitTimeout for the CI wait.
	WaitTimeout time.Duration
	// PollEvery overrides the CI poll interval (tests use a short one).
	PollEvery time.Duration
}

// FeatureBranches lists the feature branches (branches with the configured
// FeaturePrefix) of the main repo and all its submodule repos, with their
// ahead/behind state relative to main and the head commit time (the stale
// classification input). Results are ordered by branch name, then repo, so
// the same feature branch across repos stays grouped. The same branch name
// can live in several repos; every occurrence is listed with its Repo. A
// submodule repo that cannot be inspected is skipped; a failure on the main
// repo is an error.
type featureCandidate struct{ repo, name string }

// FeatureBranches returns all feature branches (matching FeaturePrefix) across
// the main repo and its submodules along with their ahead/behind counts and
// head commit timestamps.
func (e *Engine) FeatureBranches(ctx context.Context) ([]FeatureBranch, error) {
	repos, err := e.ScanRepos(ctx, mainBranch)
	if err != nil {
		// Without submodule knowledge fall back to the main repo only.
		repos = []string{e.cfg.MainRepo}
	}

	candidates, err := e.collectFeatureCandidates(ctx, repos)
	if err != nil {
		return nil, err
	}

	out, err := e.inspectFeatureBranches(ctx, candidates)
	if err != nil {
		return nil, err
	}

	// Grouped by branch name (the pane groups its rows by feature branch),
	// repos in name order within a group.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Repo < out[j].Repo
	})
	return out, nil
}

func (e *Engine) collectFeatureCandidates(ctx context.Context, repos []string) ([]featureCandidate, error) {
	var (
		mu         sync.Mutex
		mainErr    error
		candidates []featureCandidate
	)
	forEachBounded(repos, 6, func(_ int, repo string) {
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
		for _, name := range all {
			if strings.HasPrefix(name, e.cfg.FeaturePrefix) {
				candidates = append(candidates, featureCandidate{repo: repo, name: name})
			}
		}
		mu.Unlock()
	})
	if mainErr != nil {
		return nil, mainErr
	}
	return candidates, nil
}

func (e *Engine) inspectFeatureBranches(ctx context.Context, candidates []featureCandidate) ([]FeatureBranch, error) {
	var (
		mu       sync.Mutex
		firstErr error
		out      = make([]FeatureBranch, 0, len(candidates))
	)
	forEachBounded(candidates, 6, func(_ int, c featureCandidate) {
		fb, ok, err := e.inspectFeatureCandidate(ctx, c)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return
		}
		if ok {
			out = append(out, fb)
		}
	})
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (e *Engine) inspectFeatureCandidate(ctx context.Context, c featureCandidate) (FeatureBranch, bool, error) {
	ahead, behind, err := e.gh.CompareBranches(ctx, c.repo, mainBranch, c.name)
	if err != nil {
		if errors.Is(err, ghserv.ErrNotFound) {
			return FeatureBranch{}, false, nil
		}
		return FeatureBranch{}, false, fmt.Errorf("compare %s with %s in %s: %w", c.name, mainBranch, c.repo, err)
	}
	// The branch list is cached, so this is a map lookup, not an API call per branch.
	sha, err := e.gh.BranchHead(ctx, c.repo, c.name)
	if err != nil {
		if errors.Is(err, ghserv.ErrNotFound) {
			return FeatureBranch{}, false, nil
		}
		return FeatureBranch{}, false, err
	}
	var last time.Time
	if ts, err := e.gh.CommitDate(ctx, c.repo, sha); err == nil {
		last = ts
	}
	return FeatureBranch{
		Repo:       c.repo,
		Name:       c.name,
		Head:       sha,
		LastCommit: last,
		Ahead:      ahead,
		Behind:     behind,
	}, true, nil
}

// UpdateFeatureBranch brings one feature branch of the given repo (the main
// repo or one of its submodule repos) up to date with main, following the
// manual workflow:
//
//  1. merge main into the feature branch locally (git merge in a throwaway
//     clone), auto-resolving the trivial conflicts: a meta submodule gitlink
//     keeps the feature-side pin (aligning pins is the sync's job) and
//     generated files keep the feature content and are regenerated from that
//     pin in openslides-go,
//  2. force-push the merge commit to the fork branch (scratch space for the
//     PR),
//  3. open (or reuse) the PR fork:branch -> repo:branch,
//  4. wait until the CI of the merge commit passes,
//  5. push the merge commit to the repo feature branch (fast-forward only:
//     the push runs without --force, so the server rejects anything else).
//
// Any step that cannot complete safely (manual conflict, red CI, declined
// confirmation, non-fast-forward push) stops the update without writing to
// the org repo.
func (e *Engine) UpdateFeatureBranch(ctx context.Context, repo, branch string, opts FeatureUpdateOptions) (FeatureUpdateResult, error) {
	res := FeatureUpdateResult{Repo: repo, Branch: branch}
	logf := opts.Progress
	if logf == nil {
		logf = func(string, ...any) {}
	}

	mainSHA, branchSHA, behind, err := e.checkFeatureBranchDelta(ctx, repo, branch)
	if err != nil {
		return res, err
	}
	if behind == 0 {
		res.OK = true
		res.Message = "already contains " + mainBranch
		logf("%s already contains %s (%s), nothing to do", branch, mainBranch, ShortSHA(mainSHA))
		return res, nil
	}

	logf("merging %s (%s, %d commit(s) behind) into %s",
		mainBranch, ShortSHA(mainSHA), behind, branch)
	if opts.DryRun {
		logf("[dry-run] would merge %s into %s locally, push the fork branch, run the PR CI and push %s to %s/%s/%s",
			mainBranch, branch, ShortSHA(mainSHA), e.cfg.Org, repo, branch)
		res.OK = true
		res.Message = "dry run"
		return res, nil
	}

	return e.executeFeatureBranchUpdate(ctx, res, repo, branch, branchSHA, opts, logf)
}

func (e *Engine) checkFeatureBranchDelta(ctx context.Context, repo, branch string) (mainSHA, branchSHA string, behind int, err error) {
	mainSHA, err = e.gh.BranchHead(ctx, repo, mainBranch)
	if err != nil {
		return "", "", 0, fmt.Errorf("resolve %s: %w", mainBranch, err)
	}
	branchSHA, err = e.gh.BranchHead(ctx, repo, branch)
	if err != nil {
		return "", "", 0, fmt.Errorf("resolve %s: %w", branch, err)
	}
	_, behind, err = e.gh.CompareBranches(ctx, repo, mainBranch, branch)
	if err != nil {
		return "", "", 0, fmt.Errorf("compare %s with %s: %w", branch, mainBranch, err)
	}
	return mainSHA, branchSHA, behind, nil
}

func (e *Engine) executeFeatureBranchUpdate(ctx context.Context, res FeatureUpdateResult, repo, branch, branchSHA string, opts FeatureUpdateOptions, logf func(string, ...any)) (FeatureUpdateResult, error) {
	tmp, err := os.MkdirTemp("", "openslides-housekeeping-")
	if err != nil {
		return res, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	dir := filepath.Join(tmp, repo)

	mergeSHA, conflicts, err := e.mergeMainLocally(ctx, repo, branch, dir, opts, logf)
	if err != nil {
		return res, err
	}
	if len(conflicts) > 0 {
		res.Stage = "merge"
		res.Conflicts = conflicts
		res.Message = "merge conflict with " + mainBranch + " in " +
			strings.Join(conflicts, ", ") + " — resolve it on the branch manually"
		return res, nil
	}
	logf("  merge commit %s created locally", ShortSHA(mergeSHA))

	if err := e.pushFeatureForkAndCI(ctx, &res, dir, repo, branch, mergeSHA, opts, logf); err != nil {
		return res, err
	}
	if res.Stage != "" {
		return res, nil
	}
	return e.pushFeatureFastForward(ctx, res, dir, repo, branch, branchSHA, mergeSHA, opts, logf)
}

func (e *Engine) pushFeatureForkAndCI(ctx context.Context, res *FeatureUpdateResult, dir, repo, branch, mergeSHA string, opts FeatureUpdateOptions, logf func(string, ...any)) error {
	login, err := e.gh.EnsureFork(ctx, repo, func(format string, args ...any) {
		logf("  "+format, args...)
	})
	if err != nil {
		return err
	}
	sOpts := opts.syncOptions()
	forkURL := e.cfg.RepoURL(login, repo)
	logf("  pushing %s to %s/%s (fork branch)", ShortSHA(mergeSHA), login, branch)
	if _, err := runGit(ctx, dir, sOpts, "push", "--force", forkURL,
		"HEAD:refs/heads/"+branch); err != nil {
		return fmt.Errorf("push fork branch %s/%s: %w", login, branch, err)
	}

	prURL, err := e.ensureMergePR(ctx, repo, login, branch)
	if err != nil {
		res.Stage = "pr"
		return err
	}
	res.PRURL = prURL

	summary, err := e.waitForFeatureChecks(ctx, repo, branch, mergeSHA, opts, logf)
	if err != nil {
		res.Stage = "checks"
		return err
	}
	if summary.State != ghserv.CheckSuccess {
		res.Stage = "checks"
		if summary.State == ghserv.CheckFailure {
			res.Message = "CI failed on the merge commit — the branch was not pushed"
		} else {
			res.Message = fmt.Sprintf("no green CI within %s — the branch was not pushed",
				e.featureWaitTimeout(opts))
		}
		logf("  CI state %s, stopping before the push", summary.State)
		return nil
	}
	logf("  CI passed (%d check(s))", summary.Total)
	return nil
}

func (e *Engine) pushFeatureFastForward(ctx context.Context, res FeatureUpdateResult, dir, repo, branch, branchSHA, mergeSHA string, opts FeatureUpdateOptions, logf func(string, ...any)) (FeatureUpdateResult, error) {
	if opts.ConfirmPush != nil && !opts.ConfirmPush(repo, branch, mergeSHA) {
		res.Stage = "confirm"
		res.Message = "push declined"
		logf("  push declined, %s stays at %s", branch, ShortSHA(branchSHA))
		return res, nil
	}
	logf("  pushing %s to %s/%s/%s (fast-forward)", ShortSHA(mergeSHA), e.cfg.Org, repo, branch)
	if _, err := runGit(ctx, dir, opts.syncOptions(), "push", e.cfg.CloneURL(repo),
		"HEAD:refs/heads/"+branch); err != nil {
		res.Stage = "push"
		return res, fmt.Errorf("push %s to %s: %w", ShortSHA(mergeSHA), repo+"/"+branch, err)
	}

	res.OK = true
	res.MergeSHA = mergeSHA
	res.Message = "pushed to " + e.cfg.Org + "/" + repo + "/" + branch
	logf("  %s is now up to date with %s (the PR closes automatically)", branch, mainBranch)
	return res, nil
}

// syncOptions maps the update options onto the git/go helpers of the sync
// tab (the fields carry over 1:1).
func (o FeatureUpdateOptions) syncOptions() SyncOptions {
	return SyncOptions{DryRun: o.DryRun, Verbose: o.Verbose, Progress: o.Progress}
}

// mergeMainLocally clones repo from the org into dir (a blobless clone: the
// full commit graph is needed for the merge, the file contents arrive on
// demand), merges origin/main into the feature branch and returns the merge
// commit SHA.
//
// The trivial conflicts are resolved automatically:
//
//   - a submodule gitlink conflict keeps the feature-side pin — aligning the
//     pins with main is the sync's job, and the branch (together with its
//     meta feature branch) is built on that pin;
//   - a generated-file conflict ("Code generated … DO NOT EDIT" header on
//     either side) keeps the feature content; in openslides-go the meta
//     submodule is then checked out at the feature pin and the generators
//     run, so the generated files match it.
//
// Remaining (manual) conflicts abort the merge and are returned as paths:
// the clone — and with it the forks — stay untouched.
func (e *Engine) mergeMainLocally(ctx context.Context, repo, branch, dir string, opts FeatureUpdateOptions, logf func(string, ...any)) (mergeSHA string, conflicts []string, err error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", nil, fmt.Errorf("git is required for the feature merge: %w", err)
	}
	sOpts := opts.syncOptions()
	if err := e.cloneFeatureBranch(ctx, repo, branch, dir, sOpts, logf); err != nil {
		return "", nil, err
	}

	_, mergeErr := runGit(ctx, dir, sOpts, "merge", "-m",
		"Merge "+mainBranch+" into "+branch, "origin/"+mainBranch)
	if mergeErr == nil {
		sha, err := gitHeadSHA(ctx, dir, sOpts)
		return sha, nil, err
	}
	return e.resolveFeatureMergeConflicts(ctx, repo, branch, dir, sOpts, mergeErr, logf)
}

func (e *Engine) cloneFeatureBranch(ctx context.Context, repo, branch, dir string, sOpts SyncOptions, logf func(string, ...any)) error {
	logf("  cloning %s/%s to merge %s locally", e.cfg.Org, repo, mainBranch)
	if _, err := runGit(ctx, filepath.Dir(dir), sOpts, "clone",
		"--filter=blob:none", "--no-checkout", "--single-branch", "--branch", branch,
		e.cfg.CloneURL(repo), dir); err != nil {
		return err
	}
	// The single-branch clone only fetched the feature branch; main comes in
	// as an explicit refspec so the merge has both sides.
	if _, err := runGit(ctx, dir, sOpts, "fetch", "--filter=blob:none", "origin",
		"+refs/heads/"+mainBranch+":refs/remotes/origin/"+mainBranch); err != nil {
		return fmt.Errorf("fetch %s: %w", mainBranch, err)
	}
	_, err := runGit(ctx, dir, sOpts, "checkout", "-B", branch, "origin/"+branch)
	return err
}

func (e *Engine) resolveFeatureMergeConflicts(ctx context.Context, repo, branch, dir string, sOpts SyncOptions, mergeErr error, logf func(string, ...any)) (string, []string, error) {
	unmerged, err := unmergedPaths(ctx, dir, sOpts)
	if err != nil {
		return "", nil, err
	}
	if len(unmerged) == 0 {
		// Not a conflict — surface the merge failure as is.
		return "", nil, mergeErr
	}
	gitlinks, generated, manual := classifyUnmerged(ctx, dir, sOpts, unmerged)
	if len(manual) > 0 {
		logf("  %s does not merge cleanly into %s: %s", mainBranch, branch, strings.Join(manual, ", "))
		if _, err := runGit(ctx, dir, sOpts, "merge", "--abort"); err != nil {
			return "", nil, err
		}
		return "", manual, nil
	}
	if err := e.applyTrivialConflictResolutions(ctx, repo, dir, sOpts, gitlinks, generated, logf); err != nil {
		return "", nil, err
	}
	if _, err := runGit(ctx, dir, sOpts, "add", "-A"); err != nil {
		return "", nil, err
	}
	if _, err := runGit(ctx, dir, sOpts, "commit", "--no-edit"); err != nil {
		return "", nil, err
	}
	sha, err := gitHeadSHA(ctx, dir, sOpts)
	return sha, nil, err
}

func classifyUnmerged(ctx context.Context, dir string, sOpts SyncOptions, unmerged []unmergedPath) (gitlinks, generated, manual []string) {
	for _, u := range unmerged {
		switch {
		case u.gitlink:
			gitlinks = append(gitlinks, u.path)
		case isGeneratedFile(ctx, dir, sOpts, u.path):
			generated = append(generated, u.path)
		default:
			manual = append(manual, u.path)
		}
	}
	return gitlinks, generated, manual
}

func (e *Engine) applyTrivialConflictResolutions(ctx context.Context, repo, dir string, sOpts SyncOptions, gitlinks, generated []string, logf func(string, ...any)) error {
	for _, p := range gitlinks {
		logf("  %s: keeping the feature-side submodule pin", p)
		if _, err := runGit(ctx, dir, sOpts, "checkout", "HEAD", "--", p); err != nil {
			return err
		}
	}
	for _, p := range generated {
		logf("  %s: keeping the feature-side generated file", p)
		if err := checkoutOursOrRemove(ctx, dir, sOpts, p); err != nil {
			return err
		}
	}
	if repo != e.cfg.GoRepo || (len(gitlinks) == 0 && len(generated) == 0) {
		return nil
	}
	// The generators read the meta submodule working tree: check it out at the
	// feature pin and regenerate so generated files match it.
	logf("  regenerating the generated files from the feature-side %s pin", e.cfg.MetaSubmodulePath)
	if _, err := runGit(ctx, dir, sOpts, "submodule", "update", "--init", "--depth", "1",
		e.cfg.MetaSubmodulePath); err != nil {
		return fmt.Errorf("checkout %s submodule: %w", e.cfg.MetaSubmodulePath, err)
	}
	return runGoGenerate(ctx, dir, sOpts)
}

// unmergedPath is a path git could not merge after a conflicted merge.
type unmergedPath struct {
	path    string
	gitlink bool // mode 160000: a submodule pin
}

// checkoutOursOrRemove keeps the feature-side version of a conflicted path,
// or removes it if the feature branch deleted the file (modify/delete conflict).
func checkoutOursOrRemove(ctx context.Context, dir string, opts SyncOptions, path string) error {
	if _, err := runGit(ctx, dir, opts, "cat-file", "-e", ":2:"+path); err == nil {
		_, err = runGit(ctx, dir, opts, "checkout", "--ours", "--", path)
		return err
	}
	_, err := runGit(ctx, dir, opts, "rm", "-f", "--", path)
	return err
}

// unmergedPaths lists the paths of an in-progress conflicted merge, with
// whether the path is a submodule gitlink.
func unmergedPaths(ctx context.Context, dir string, opts SyncOptions) ([]unmergedPath, error) {
	out, err := runGit(ctx, dir, opts, "-c", "core.quotePath=false", "ls-files", "-u")
	if err != nil {
		return nil, err
	}
	var paths []unmergedPath
	seen := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		meta, path, ok := strings.Cut(line, "\t")
		if !ok || path == "" || seen[path] {
			continue // a path appears once per conflict stage
		}
		fields := strings.Fields(meta)
		if len(fields) == 0 {
			continue
		}
		seen[path] = true
		paths = append(paths, unmergedPath{path: path, gitlink: fields[0] == "160000"})
	}
	return paths, nil
}

// isGeneratedFile reports whether a conflicted path is generated code: the
// "Code generated … DO NOT EDIT" header of either merge side marks it (the
// generator output is reproducible, so the conflict is trivial).
func isGeneratedFile(ctx context.Context, dir string, opts SyncOptions, path string) bool {
	for _, stage := range []string{"2", "3"} {
		out, err := runGit(ctx, dir, opts, "show", ":"+stage+":"+path)
		if err != nil {
			continue // the side does not have the file (e.g. deleted here)
		}
		head := out
		if len(head) > 4096 {
			head = head[:4096] // the marker sits in the header
		}
		low := strings.ToLower(head)
		if strings.Contains(low, "code generated") || strings.Contains(low, "do not edit") {
			return true
		}
	}
	return false
}

// gitHeadSHA returns the commit SHA HEAD points to.
func gitHeadSHA(ctx context.Context, dir string, opts SyncOptions) (string, error) {
	out, err := runGit(ctx, dir, opts, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ensureMergePR opens the fork -> org PR of the feature branch (or returns
// the URL of the open one) and reports it.
func (e *Engine) ensureMergePR(ctx context.Context, repo, login, branch string) (string, error) {
	prs, err := e.gh.OpenPRs(ctx, repo)
	if err != nil {
		return "", fmt.Errorf("look up PRs of %s/%s: %w", repo, branch, err)
	}
	for i := range prs {
		pr := prs[i]
		if pr.HeadRef == branch && pr.BaseRef == branch &&
			strings.EqualFold(pr.HeadOwner, login) {
			return pr.URL, nil
		}
	}

	title := "Merge " + mainBranch + " into " + branch
	body := fmt.Sprintf(
		"Merges the current `%s` into `%s` so the branch is up to date.\n\n"+
			"_Automated by openslides-housekeeping; the merge commit is pushed to `%s` once the CI passed._",
		mainBranch, branch, branch)
	pr, err := e.gh.CreatePR(ctx, repo, branch, login+":"+branch, title, body)
	if err != nil {
		return "", fmt.Errorf("create PR for %s: %w", branch, err)
	}
	return pr.URL, nil
}

// featureWaitTimeout returns the effective CI wait timeout.
func (e *Engine) featureWaitTimeout(opts FeatureUpdateOptions) time.Duration {
	if opts.WaitTimeout > 0 {
		return opts.WaitTimeout
	}
	if e.cfg.FeatureWaitTimeout > 0 {
		return e.cfg.FeatureWaitTimeout
	}
	return time.Hour
}

// waitForFeatureChecks polls the CI of the merge commit until it succeeds,
// fails or the timeout expires. The checks of a fork PR run in the context
// of the base repo, so they are read from the repo of the branch; the
// feature branch is the PR base, so its protection decides which checks
// are required.
func (e *Engine) waitForFeatureChecks(ctx context.Context, repo, branch, mergeSHA string, opts FeatureUpdateOptions, logf func(string, ...any)) (*ghserv.CheckSummary, error) {
	poll := opts.PollEvery
	if poll <= 0 {
		poll = checkPollEvery
	}
	timeout := e.featureWaitTimeout(opts)
	deadline := time.Now().Add(timeout)

	last := ""
	for {
		summary, err := e.gh.CheckSummaryFor(ctx, repo, mergeSHA, branch)
		if err != nil {
			return nil, fmt.Errorf("check CI of %s: %w", ShortSHA(mergeSHA), err)
		}
		state := fmt.Sprintf("%s: %d/%d passed, %d pending",
			summary.State, summary.Passed, summary.Total, summary.Pending)
		if state != last {
			logf("  CI %s", state)
			last = state
		}
		if summary.State == ghserv.CheckSuccess || summary.State == ghserv.CheckFailure {
			return summary, nil
		}
		if !time.Now().Before(deadline) {
			return summary, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}
