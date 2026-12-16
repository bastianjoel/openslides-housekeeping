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
	"time"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// mainBranch is the branch feature branches are updated from.
const mainBranch = "main"

// checkPollEvery is how often the CI of a feature update merge is polled
// while waiting for the pipelines.
const checkPollEvery = 30 * time.Second

// FeatureBranch is a feature branch of the main repo with its state
// relative to main, as listed by the Feature Update pane.
type FeatureBranch struct {
	// Name is the branch name, e.g. "feature/vote".
	Name string
	// Head is the commit SHA the branch points to.
	Head string
	// Ahead is the number of commits the branch has that main lacks.
	Ahead int
	// Behind is the number of commits main has that the branch lacks.
	Behind int
}

// UpToDate reports whether the branch already contains all of main.
func (f FeatureBranch) UpToDate() bool { return f.Behind == 0 }

// FeatureUpdateResult is the outcome of updating one feature branch.
type FeatureUpdateResult struct {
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
	ConfirmPush func(branch, sha string) bool
	// WaitTimeout overrides cfg.FeatureWaitTimeout for the CI wait.
	WaitTimeout time.Duration
	// PollEvery overrides the CI poll interval (tests use a short one).
	PollEvery time.Duration
}

// FeatureBranches lists the feature branches of the main repo (branches
// with the configured FeaturePrefix) with their ahead/behind state relative
// to main.
func (e *Engine) FeatureBranches(ctx context.Context) ([]FeatureBranch, error) {
	all, err := e.gh.Branches(ctx, e.cfg.MainRepo)
	if err != nil {
		return nil, err
	}

	var out []FeatureBranch
	for _, name := range all {
		if !strings.HasPrefix(name, e.cfg.FeaturePrefix) {
			continue
		}
		ahead, behind, err := e.gh.CompareBranches(ctx, e.cfg.MainRepo, mainBranch, name)
		if err != nil {
			return nil, fmt.Errorf("compare %s with %s: %w", name, mainBranch, err)
		}
		// The branch list is cached, so this is a map lookup, not an API
		// call per branch.
		sha, err := e.gh.BranchHead(ctx, e.cfg.MainRepo, name)
		if err != nil {
			return nil, err
		}
		out = append(out, FeatureBranch{
			Name:   name,
			Head:   sha,
			Ahead:  ahead,
			Behind: behind,
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// UpdateFeatureBranch brings one feature branch up to date with main,
// following the manual workflow:
//
//  1. merge main into the feature branch (server side, on the fork),
//  2. the merge lives on the fork branch,
//  3. open (or reuse) the PR fork:branch -> org:branch,
//  4. wait until the CI of the merge commit passes,
//  5. push the merge commit to the org feature branch (fast-forward only).
//
// Any step that cannot complete safely (conflict, red CI, declined
// confirmation, non-fast-forward push) stops the update without writing to
// the org repo.
func (e *Engine) UpdateFeatureBranch(ctx context.Context, branch string, opts FeatureUpdateOptions) (FeatureUpdateResult, error) {
	res := FeatureUpdateResult{Branch: branch}
	logf := opts.Progress
	if logf == nil {
		logf = func(string, ...any) {}
	}

	// 0. Is there anything to do?
	mainSHA, err := e.gh.BranchHead(ctx, e.cfg.MainRepo, mainBranch)
	if err != nil {
		return res, fmt.Errorf("resolve %s: %w", mainBranch, err)
	}
	branchSHA, err := e.gh.BranchHead(ctx, e.cfg.MainRepo, branch)
	if err != nil {
		return res, fmt.Errorf("resolve %s: %w", branch, err)
	}
	_, behind, err := e.gh.CompareBranches(ctx, e.cfg.MainRepo, mainBranch, branch)
	if err != nil {
		return res, fmt.Errorf("compare %s with %s: %w", branch, mainBranch, err)
	}
	if behind == 0 && branchSHA != mainSHA {
		res.OK = true
		res.Message = "already contains " + mainBranch
		logf("%s already contains %s (%s), nothing to do", branch, mainBranch, ShortSHA(mainSHA))
		return res, nil
	}

	logf("merging %s (%s, %d commit(s) behind) into %s",
		mainBranch, ShortSHA(mainSHA), behind, branch)
	if opts.DryRun {
		logf("[dry-run] would merge %s into %s on the fork, run the PR CI and push %s to %s/%s",
			mainBranch, branch, ShortSHA(mainSHA), e.cfg.Org, branch)
		res.OK = true
		res.Message = "dry run"
		return res, nil
	}

	// 1./2. Merge main into the fork's feature branch. Forks have no branch
	// protection and share the object store with the upstream repo, so the
	// merge runs entirely server side.
	login, err := e.gh.EnsureFork(ctx, e.cfg.MainRepo, func(format string, args ...any) {
		logf("  "+format, args...)
	})
	if err != nil {
		return res, err
	}
	if err := e.mirrorForkBranch(ctx, login, branch, branchSHA, logf); err != nil {
		return res, err
	}

	mergeSHA, already, err := e.gh.MergeBranches(ctx, login, e.cfg.MainRepo, branch, mainSHA,
		"Merge "+mainBranch+" into "+branch)
	if errors.Is(err, ghserv.ErrMergeConflict) {
		res.Stage = "merge"
		res.Message = "merge conflict with " + mainBranch + " — resolve it on the branch manually"
		logf("  %s does not merge cleanly into %s: %v", mainBranch, branch, err)
		return res, nil
	}
	if err != nil {
		return res, err
	}
	if already {
		// The fork branch already contains main (e.g. an earlier run merged
		// but the push never happened): use its current head.
		mergeSHA, err = e.gh.GetBranchSHA(ctx, login, e.cfg.MainRepo, branch)
		if err != nil {
			return res, err
		}
		logf("  fork branch already contains %s; using %s", mainBranch, ShortSHA(mergeSHA))
	} else {
		logf("  merge commit %s created on %s/%s", ShortSHA(mergeSHA), login, e.cfg.MainRepo)
	}

	// 3. The PR runs the CI on the merge result.
	prURL, err := e.ensureMergePR(ctx, login, branch, mergeSHA)
	if err != nil {
		res.Stage = "pr"
		return res, err
	}
	res.PRURL = prURL

	// 4. Wait for the pipelines of the merge commit.
	summary, err := e.waitForFeatureChecks(ctx, mergeSHA, opts, logf)
	if err != nil {
		res.Stage = "checks"
		return res, err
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
		return res, nil
	}
	logf("  CI passed (%d check(s))", summary.Total)

	// 5. Push cleanly: a fast-forward of the org branch to the merge
	// commit. Non-fast-forward pushes are rejected, so the branch history
	// is only ever extended, never rewritten.
	if opts.ConfirmPush != nil && !opts.ConfirmPush(branch, mergeSHA) {
		res.Stage = "confirm"
		res.Message = "push declined"
		logf("  push declined, %s stays at %s", branch, ShortSHA(branchSHA))
		return res, nil
	}
	if err := e.pushFeatureBranch(ctx, login, branch, mergeSHA, opts); err != nil {
		res.Stage = "push"
		return res, err
	}

	res.OK = true
	res.MergeSHA = mergeSHA
	res.Message = "pushed to " + e.cfg.Org + "/" + branch
	logf("  %s is now up to date with %s (the PR closes automatically)", branch, mainBranch)
	return res, nil
}

// mirrorForkBranch makes the fork's feature branch point at the upstream
// head: created when missing, moved when stale. The fork branch is scratch
// space for the merge PR, so a diverged head is reset (its content is
// reproducible from the upstream branches).
func (e *Engine) mirrorForkBranch(ctx context.Context, login, branch, branchSHA string, logf func(string, ...any)) error {
	forkSHA, err := e.gh.GetBranchSHA(ctx, login, e.cfg.MainRepo, branch)
	switch {
	case errors.Is(err, ghserv.ErrNotFound):
		logf("  creating %s/%s at %s", login, branch, ShortSHA(branchSHA))
		return e.gh.CreateBranchRef(ctx, login, e.cfg.MainRepo, branch, branchSHA)
	case err != nil:
		return err
	case forkSHA == branchSHA:
		return nil
	default:
		logf("  resetting fork branch %s from %s to %s", branch, ShortSHA(forkSHA), ShortSHA(branchSHA))
		return e.gh.UpdateBranchRef(ctx, login, e.cfg.MainRepo, branch, branchSHA, true)
	}
}

// ensureMergePR opens the fork -> org PR of the feature branch (or returns
// the URL of the open one) and reports it.
func (e *Engine) ensureMergePR(ctx context.Context, login, branch, mergeSHA string) (string, error) {
	prs, err := e.gh.OpenPRs(ctx, e.cfg.MainRepo)
	if err != nil {
		return "", fmt.Errorf("look up PRs of %s: %w", branch, err)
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
	pr, err := e.gh.CreatePR(ctx, e.cfg.MainRepo, branch, login+":"+branch, title, body)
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
// of the base repo, so they are read from the main repo.
func (e *Engine) waitForFeatureChecks(ctx context.Context, mergeSHA string, opts FeatureUpdateOptions, logf func(string, ...any)) (*ghserv.CheckSummary, error) {
	poll := opts.PollEvery
	if poll <= 0 {
		poll = checkPollEvery
	}
	timeout := e.featureWaitTimeout(opts)
	deadline := time.Now().Add(timeout)

	last := ""
	for {
		summary, err := e.gh.CheckSummaryFor(ctx, e.cfg.MainRepo, mergeSHA)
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

// pushFeatureBranch fast-forwards the org feature branch to the merge
// commit. The merge commit is fetched from the fork (a depth-1 clone of the
// fork branch is enough: the org repo already has all parents) and pushed
// without --force, so a non-fast-forward is rejected server side.
func (e *Engine) pushFeatureBranch(ctx context.Context, login, branch, mergeSHA string, opts FeatureUpdateOptions) error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("git is required for pushing: %w", err)
	}
	logf := opts.Progress
	if logf == nil {
		logf = func(string, ...any) {}
	}

	tmp, err := os.MkdirTemp("", "openslides-housekeeping-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	// The git helpers take the sync options; the fields carry over 1:1.
	sOpts := SyncOptions{DryRun: opts.DryRun, Verbose: opts.Verbose, Progress: opts.Progress}

	cloneDir := filepath.Join(tmp, e.cfg.MainRepo)
	forkURL := e.cfg.RepoURL(login, e.cfg.MainRepo)
	logf("  fetching fork branch %s", branch)
	if _, err := runGit(ctx, tmp, sOpts, "clone", "--depth", "1", "--single-branch",
		"--branch", branch, forkURL, cloneDir); err != nil {
		return err
	}
	got, err := runGit(ctx, cloneDir, sOpts, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if sha := strings.TrimSpace(got); sha != mergeSHA {
		return fmt.Errorf("fork branch %s moved to %s while merging; run the update again",
			branch, ShortSHA(sha))
	}

	logf("  pushing %s to %s/%s (fast-forward)", ShortSHA(mergeSHA), e.cfg.Org, branch)
	if _, err := runGit(ctx, cloneDir, sOpts, "push", e.cfg.CloneURL(e.cfg.MainRepo),
		"HEAD:refs/heads/"+branch); err != nil {
		return fmt.Errorf("push %s to %s/%s: %w", ShortSHA(mergeSHA), e.cfg.Org, branch, err)
	}
	return nil
}
