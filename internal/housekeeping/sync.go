package housekeeping

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/OpenSlides/openslides-housekeeping/internal/askpass"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// SyncRequest describes which versions should be synced on which branch.
type SyncRequest struct {
	// Branch is the branch of the main repo to sync.
	Branch string
	// GoTarget is the desired openslides-go version: empty (auto: gitlink of
	// lib/openslides-go on the branch), a commit SHA or a branch name of the
	// openslides-go repo.
	GoTarget string
	// MetaTarget works like GoTarget for openslides-meta.
	MetaTarget string
	// Combined merges a lagging go and meta pin of the same repo into one
	// update PR (head branch dep/update-go-meta-<branch>) instead of opening
	// two separate PRs. Only used when both targets diverge.
	Combined bool
}

// SyncAction describes what will happen for a sync item.
type SyncAction string

const (
	// ActionCreatePR opens a new update PR.
	ActionCreatePR SyncAction = "create-pr"
	// ActionUpdatePR force pushes onto the existing update PR branch.
	ActionUpdatePR SyncAction = "update-pr"
	// ActionSkip does nothing.
	ActionSkip SyncAction = "skip"
)

// SyncItem is one repo that needs (or does not need) an update.
type SyncItem struct {
	Repo    string
	Branch  string // base branch inside the service repo
	Kind    PinKind
	Current string // pinned openslides-go commit
	Target  string // target openslides-go commit
	// MetaCurrent / MetaTarget carry the meta pin for Kind PinGoMeta.
	MetaCurrent string
	MetaTarget  string
	Action      SyncAction
	SkipReason  string
	HeadBranch  string // dep/update-{go,meta,go-meta}-<branch>
}

// SyncPlan is the list of items for one branch.
type SyncPlan struct {
	Branch string
	Items  []SyncItem
}

// Actionable returns the items that would be executed.
func (p *SyncPlan) Actionable() []SyncItem {
	var out []SyncItem
	for _, item := range p.Items {
		if item.Action != ActionSkip {
			out = append(out, item)
		}
	}
	return out
}

// SyncOptions controls the execution of a plan.
type SyncOptions struct {
	// DryRun only reports what would be done.
	DryRun bool
	// Verbose streams the output of every git/go command as it runs and
	// logs additional steps (fork handling, PR creation).
	Verbose bool
	// Progress receives human readable progress messages.
	Progress func(format string, args ...any)
}

func (o SyncOptions) logf(format string, args ...any) {
	if o.Progress != nil {
		o.Progress(format, args...)
	}
}

// SyncResult is the outcome for one item.
type SyncResult struct {
	Item     SyncItem
	OK       bool
	PRNumber int
	PRURL    string
	Message  string
}

// PlanSync builds the sync plan for a request. If report is nil it is
// computed first.
func (e *Engine) PlanSync(ctx context.Context, req SyncRequest, report *BranchReport) (*SyncPlan, error) {
	if report == nil {
		var err error
		report, err = e.Report(ctx, req.Branch)
		if err != nil {
			return nil, err
		}
	}

	goTarget, metaTarget, err := e.resolveSyncTargets(ctx, req, report)
	if err != nil {
		return nil, err
	}

	plan := &SyncPlan{Branch: req.Branch}
	combined := map[string]bool{}
	if req.Combined {
		combined = appendCombinedSyncItems(plan, req.Branch, report, goTarget, metaTarget)
	}
	appendSingleSyncItems(plan, req.Branch, report, combined, goTarget, metaTarget)

	forEachBounded(plan.Items, 6, func(i int, _ SyncItem) {
		e.fillSkipAndUpdate(ctx, &plan.Items[i])
	})
	SortSyncItems(e.cfg, plan.Items)
	return plan, nil
}

func (e *Engine) resolveSyncTargets(ctx context.Context, req SyncRequest, report *BranchReport) (string, string, error) {
	// An explicitly requested target that cannot be resolved is an error;
	// automatic targets are best effort.
	goTarget, goErr := e.resolveTarget(ctx, e.cfg.GoRepo, req.GoTarget, report.TargetGo)
	if req.GoTarget != "" && goErr != nil {
		return "", "", goErr
	}
	metaTarget, metaErr := e.resolveTarget(ctx, e.cfg.MetaRepo, req.MetaTarget, report.TargetMeta)
	if req.MetaTarget != "" && metaErr != nil {
		return "", "", metaErr
	}
	return goTarget, metaTarget, nil
}

func appendCombinedSyncItems(plan *SyncPlan, branch string, report *BranchReport, goTarget, metaTarget string) map[string]bool {
	combined := map[string]bool{}
	if goTarget == "" || metaTarget == "" {
		return combined
	}
	for _, goPin := range report.GoPins {
		if SHAEquals(goPin.SHA, goTarget) {
			continue
		}
		metaPin := findMetaPin(report.MetaPins, goPin.Service)
		if metaPin == nil || SHAEquals(metaPin.SHA, metaTarget) {
			continue
		}
		plan.Items = append(plan.Items, SyncItem{
			Repo:        goPin.Service,
			Branch:      branch,
			Kind:        PinGoMeta,
			Current:     goPin.SHA,
			Target:      goTarget,
			MetaCurrent: metaPin.SHA,
			MetaTarget:  metaTarget,
			HeadBranch:  headBranchFor(PinGoMeta, branch),
			Action:      ActionCreatePR,
		})
		combined[goPin.Service] = true
	}
	return combined
}

func appendSingleSyncItems(plan *SyncPlan, branch string, report *BranchReport, combined map[string]bool, goTarget, metaTarget string) {
	appendPins := func(pins []Pin, target string) {
		if target == "" {
			return
		}
		for _, pin := range pins {
			if combined[pin.Service] || SHAEquals(pin.SHA, target) {
				continue
			}
			plan.Items = append(plan.Items, SyncItem{
				Repo:       pin.Service,
				Branch:     branch,
				Kind:       pin.Kind,
				Current:    pin.SHA,
				Target:     target,
				HeadBranch: headBranchFor(pin.Kind, branch),
				Action:     ActionCreatePR,
			})
		}
	}
	appendPins(report.GoPins, goTarget)
	appendPins(report.MetaPins, metaTarget)
}

// fillSkipAndUpdate resolves the availability of the item's base branch and
// whether an update PR branch already exists, adjusting the action.
func (e *Engine) fillSkipAndUpdate(ctx context.Context, item *SyncItem) {
	hasBranch, err := e.gh.HasBranch(ctx, item.Repo, item.Branch)
	if err != nil {
		item.Action = ActionSkip
		item.SkipReason = fmt.Sprintf("branch %s not available: %v", item.Branch, err)
		return
	}
	if !hasBranch {
		item.Action = ActionSkip
		item.SkipReason = fmt.Sprintf("branch %s does not exist in %s", item.Branch, item.Repo)
		return
	}
	existing, err := e.findOwnUpdatePR(ctx, item.Repo, item.HeadBranch)
	if err != nil {
		item.Action = ActionSkip
		item.SkipReason = fmt.Sprintf("could not check existing PRs: %v", err)
		return
	}
	if existing != nil {
		item.Action = ActionUpdatePR
	}
}

// findMetaPin returns the meta pin of the service, or nil.
func findMetaPin(pins []Pin, service string) *Pin {
	for i := range pins {
		if pins[i].Service == service {
			return &pins[i]
		}
	}
	return nil
}

// findOwnUpdatePR looks up the open update PR that this tool can update:
// with fork PRs on, only a PR from the user's own fork counts (the bot's
// PRs in the upstream repo cannot be pushed to); otherwise any PR with the
// head branch matches.
func (e *Engine) findOwnUpdatePR(ctx context.Context, repo, headBranch string) (*ghserv.PRInfo, error) {
	headOwner := ""
	if e.cfg.ForkPRs {
		login, err := e.gh.UserLogin(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve fork owner: %w", err)
		}
		if login == "" {
			return nil, fmt.Errorf("fork based PRs require an authenticated user")
		}
		headOwner = login
	}
	return e.gh.FindOpenPRByHead(ctx, repo, headBranch, headOwner)
}

// resolveTarget turns a user supplied target (SHA or branch name) or the
// automatic target into a concrete commit SHA.
func (e *Engine) resolveTarget(ctx context.Context, sourceRepo, target, autoTarget string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return autoTarget, nil
	}
	if IsSHA(target) {
		return strings.ToLower(target), nil
	}
	// Treat it as a branch name of the source repo.
	sha, err := e.gh.BranchHead(ctx, sourceRepo, target)
	if err != nil {
		return "", fmt.Errorf("resolve target %q in %s/%s: %w", target, e.cfg.Org, sourceRepo, err)
	}
	return sha, nil
}

// headBranchFor returns the branch name used for update PRs, following the
// convention of the automation bot.
func headBranchFor(kind PinKind, branch string) string {
	switch kind {
	case PinGo:
		return "dep/update-go-" + branch
	case PinMeta:
		return "dep/update-meta-" + branch
	case PinGoMeta:
		return "dep/update-go-meta-" + branch
	}
	return "dep/update-" + string(kind) + "-" + branch
}

// ExecuteSync runs the plan. Every item is handled independently; a failing
// item does not stop the rest.
func (e *Engine) ExecuteSync(ctx context.Context, plan *SyncPlan, opts SyncOptions) ([]SyncResult, error) {
	var results []SyncResult
	for _, item := range plan.Actionable() {
		if opts.DryRun {
			opts.logf("[dry-run] would %s in %s (%s %s -> %s)",
				actionVerb(item.Action), item.Repo, item.Kind,
				itemLabel(item), itemTarget(item))
			results = append(results, SyncResult{Item: item, OK: true, Message: "dry run"})
			continue
		}

		opts.logf("%s %s: %s %s -> %s", actionVerb(item.Action), item.Repo, item.Kind,
			itemLabel(item), itemTarget(item))
		res, err := e.executeItem(ctx, item, opts)
		if err != nil {
			opts.logf("  error: %v", err)
			results = append(results, SyncResult{Item: item, OK: false, Message: err.Error()})
			continue
		}
		if res.PRURL != "" {
			opts.logf("  %s", res.PRURL)
		}
		results = append(results, res)
	}
	return results, nil
}

func actionVerb(action SyncAction) string {
	switch action {
	case ActionCreatePR:
		return "create PR"
	case ActionUpdatePR:
		return "update PR branch"
	default:
		return "skip"
	}
}

// itemLabel renders the pinned commit(s) of an item for log lines.
func itemLabel(item SyncItem) string {
	if item.Kind == PinGoMeta {
		return ShortSHA(item.Current) + "+meta " + ShortSHA(item.MetaCurrent)
	}
	return ShortSHA(item.Current)
}

// itemTarget renders the target commit(s) of an item for log lines.
func itemTarget(item SyncItem) string {
	if item.Kind == PinGoMeta {
		return ShortSHA(item.Target) + "+meta " + ShortSHA(item.MetaTarget)
	}
	return ShortSHA(item.Target)
}

func (e *Engine) executeItem(ctx context.Context, item SyncItem, opts SyncOptions) (SyncResult, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return SyncResult{}, fmt.Errorf("git is required for syncing: %w", err)
	}

	tmp, err := os.MkdirTemp("", "openslides-housekeeping-")
	if err != nil {
		return SyncResult{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	cloneDir := filepath.Join(tmp, item.Repo)
	url := e.cfg.CloneURL(item.Repo)
	opts.logf("  cloning %s@%s", item.Repo, item.Branch)
	if _, err := runGit(ctx, tmp, opts, "clone", "--depth", "1", "--single-branch",
		"--branch", item.Branch, url, cloneDir); err != nil {
		return SyncResult{}, err
	}

	if err := e.applyPinUpdates(ctx, cloneDir, item, opts); err != nil {
		return SyncResult{}, err
	}
	clean, err := gitClean(ctx, cloneDir)
	if err != nil {
		return SyncResult{}, err
	}
	if clean {
		opts.logf("  %s is already up to date, nothing to do", item.Repo)
		return SyncResult{Item: item, OK: true, Message: "already up to date"}, nil
	}

	if err := commitPinChanges(ctx, cloneDir, item.Kind, opts); err != nil {
		return SyncResult{}, err
	}
	forkOwner, prHead, err := e.pushSyncBranch(ctx, cloneDir, url, item, opts)
	if err != nil {
		return SyncResult{}, err
	}
	return e.publishSyncPR(ctx, item, forkOwner, prHead, opts)
}

func (e *Engine) applyPinUpdates(ctx context.Context, cloneDir string, item SyncItem, opts SyncOptions) error {
	switch item.Kind {
	case PinGo:
		return e.updateGoPin(ctx, cloneDir, item, opts)
	case PinMeta:
		return e.updateMetaPin(ctx, cloneDir, item, opts)
	case PinGoMeta:
		if err := e.updateGoPin(ctx, cloneDir, item, opts); err != nil {
			return err
		}
		return e.updateMetaPin(ctx, cloneDir, item, opts)
	default:
		return fmt.Errorf("unknown pin kind %q", item.Kind)
	}
}

func commitPinChanges(ctx context.Context, cloneDir string, kind PinKind, opts SyncOptions) error {
	commitMsg := "Update openslides-go"
	switch kind {
	case PinMeta:
		commitMsg = "Update meta repository"
	case PinGoMeta:
		commitMsg = "Update openslides-go and meta repository"
	}
	if _, err := runGit(ctx, cloneDir, opts, "add", "-A"); err != nil {
		return err
	}
	if _, err := runGit(ctx, cloneDir, opts, "commit", "-m", commitMsg); err != nil {
		return fmt.Errorf("git commit: %w (is git user.name/user.email configured?)", err)
	}
	return nil
}

func (e *Engine) pushSyncBranch(ctx context.Context, cloneDir, originURL string, item SyncItem, opts SyncOptions) (forkOwner, prHead string, err error) {
	// Push target: the user's fork by default, so the PR is opened from
	// fork:branch. Fall back to the upstream repo when fork PRs are off.
	pushRemote, pushURL, prHead := "origin", originURL, item.HeadBranch
	if e.cfg.ForkPRs {
		opts.logf("  preparing fork for %s", item.Repo)
		login, err := e.gh.EnsureFork(ctx, item.Repo, func(format string, args ...any) {
			opts.logf("  "+format, args...)
		})
		if err != nil {
			return "", "", err
		}
		forkOwner = login
		pushURL = e.cfg.RepoURL(login, item.Repo)
		pushRemote = "fork"
		prHead = login + ":" + item.HeadBranch
	}

	opts.logf("  pushing %s to %s", item.HeadBranch, pushRemote)
	if _, err := runGit(ctx, cloneDir, opts, "push", "--force", pushURL,
		fmt.Sprintf("HEAD:refs/heads/%s", item.HeadBranch)); err != nil {
		return "", "", err
	}
	return forkOwner, prHead, nil
}

func (e *Engine) publishSyncPR(ctx context.Context, item SyncItem, forkOwner, prHead string, opts SyncOptions) (SyncResult, error) {
	res := SyncResult{Item: item, OK: true}
	existing, err := e.gh.FindOpenPRByHead(ctx, item.Repo, item.HeadBranch, forkOwner)
	if err != nil {
		return res, fmt.Errorf("look up existing PR: %w", err)
	}
	if existing != nil {
		body := fmt.Sprintf("Updated by `openslides-housekeeping`: %s.", e.itemBody(item))
		if err := e.gh.Comment(ctx, item.Repo, existing.Number, body); err != nil {
			opts.logf("  warning: could not comment on PR: %v", err)
		}
		res.PRNumber = existing.Number
		res.PRURL = existing.URL
		res.Message = "existing PR updated"
		return res, nil
	}

	title := fmt.Sprintf("Update %s (%s)", kindLabel(item.Kind), item.Branch)
	body := fmt.Sprintf("Triggered by %s\n\n_Automated by openslides-housekeeping._", e.itemBody(item))
	if opts.Verbose {
		opts.logf("  creating PR %s/%s: %s -> %s", e.cfg.Org, item.Repo, prHead, item.Branch)
	}
	pr, err := e.gh.CreatePR(ctx, item.Repo, item.Branch, prHead, title, body)
	if err != nil {
		return res, fmt.Errorf("create PR: %w", err)
	}
	if err := e.gh.AddLabels(ctx, item.Repo, pr.Number, []string{"dependencies"}); err != nil {
		opts.logf("  warning: could not add label: %v", err)
	}
	res.PRNumber = pr.Number
	res.PRURL = pr.URL
	res.Message = "PR created"
	return res, nil
}

func (e *Engine) sourceRepoFor(kind PinKind) string {
	if kind == PinMeta {
		return e.cfg.MetaRepo
	}
	return e.cfg.GoRepo
}

func kindLabel(kind PinKind) string {
	switch kind {
	case PinMeta:
		return "meta repository"
	case PinGoMeta:
		return "openslides-go and meta repository"
	default:
		return "openslides-go"
	}
}

// itemBody describes the pinned commits of an item as a markdown fragment.
func (e *Engine) itemBody(item SyncItem) string {
	if item.Kind == PinGoMeta {
		return fmt.Sprintf("openslides-go pinned to [%s](%s) and meta pinned to [%s](%s)",
			ShortSHA(item.Target), e.commitURL(e.cfg.GoRepo, item.Target),
			ShortSHA(item.MetaTarget), e.commitURL(e.cfg.MetaRepo, item.MetaTarget))
	}
	return fmt.Sprintf("%s pinned to [%s](%s)",
		kindLabel(item.Kind), ShortSHA(item.Target), e.commitURL(e.sourceRepoFor(item.Kind), item.Target))
}

func (e *Engine) commitURL(repo, sha string) string {
	return fmt.Sprintf("https://github.com/%s/%s/commit/%s", e.cfg.Org, repo, sha)
}

func (e *Engine) updateGoPin(ctx context.Context, dir string, item SyncItem, opts SyncOptions) error {
	if _, err := exec.LookPath("go"); err != nil {
		return fmt.Errorf("the go toolchain is required for openslides-go updates: %w", err)
	}
	if _, err := runCmd(ctx, dir, opts, "go", "get", e.cfg.GoModule+"@"+item.Target); err != nil {
		return err
	}
	if _, err := runCmd(ctx, dir, opts, "go", "mod", "tidy"); err != nil {
		return err
	}
	// Mirror the setup-action matrix of the openslides-go automation: only
	// the autoupdate service regenerates on a go pin update. Combined
	// go+meta items regenerate once via updateMetaPin below when the repo
	// is a go generate repo.
	if slices.Contains(e.cfg.GoGenerateRepos, item.Repo) && item.Kind != PinGoMeta {
		if err := runGoGenerate(ctx, dir, opts); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) updateMetaPin(ctx context.Context, dir string, item SyncItem, opts SyncOptions) error {
	target := item.Target
	if item.Kind == PinGoMeta {
		target = item.MetaTarget
	}

	// The meta submodule is not checked out (shallow clone without
	// submodules); update the gitlink directly in the index.
	out, err := runGit(ctx, dir, opts, "ls-files", "-s", e.cfg.MetaSubmodulePath)
	if err != nil {
		return fmt.Errorf("inspect meta submodule: %w", err)
	}
	if !strings.Contains(out, "160000") {
		return fmt.Errorf("%s has no %s submodule gitlink", item.Repo, e.cfg.MetaSubmodulePath)
	}
	if _, err := runGit(ctx, dir, opts, "update-index", "--cacheinfo",
		fmt.Sprintf("160000,%s,%s", target, e.cfg.MetaSubmodulePath)); err != nil {
		return err
	}

	// In openslides-go the generators read the meta submodule working tree,
	// so check it out at the target commit and regenerate — exactly what
	// the meta automation does via its setup action. Combined go+meta
	// items in a go generate repo regenerate once as well.
	if item.Repo == e.cfg.GoRepo || (item.Kind == PinGoMeta && slices.Contains(e.cfg.GoGenerateRepos, item.Repo)) {
		opts.logf("  checking out %s submodule at %s", e.cfg.MetaSubmodulePath, ShortSHA(target))
		if _, err := runGit(ctx, dir, opts, "submodule", "update", "--init", "--depth", "1",
			e.cfg.MetaSubmodulePath); err != nil {
			return fmt.Errorf("checkout %s submodule: %w", e.cfg.MetaSubmodulePath, err)
		}
		if err := runGoGenerate(ctx, dir, opts); err != nil {
			return err
		}
	}
	return nil
}

// runGoGenerate runs go generate ./... in the given directory.
func runGoGenerate(ctx context.Context, dir string, opts SyncOptions) error {
	if _, err := exec.LookPath("go"); err != nil {
		return fmt.Errorf("the go toolchain is required for go generate: %w", err)
	}
	_, err := runCmd(ctx, dir, opts, "go", "generate", "./...")
	return err
}

// commandEnv builds the environment for git/go subprocesses. The askpass
// variables route SSH passphrase prompts to the running TUI (see
// internal/askpass); outside the TUI the helper falls back to the terminal.
func commandEnv() []string {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if script, err := askpass.EnsureHelperScript(); err == nil {
		env = append(env,
			"SSH_ASKPASS="+script,
			// force makes ssh use the askpass program even without a
			// controlling terminal (OpenSSH >= 8.4).
			"SSH_ASKPASS_REQUIRE=force",
		)
		if os.Getenv("DISPLAY") == "" {
			// Older ssh versions only use SSH_ASKPASS with a display.
			env = append(env, "DISPLAY=:0")
		}
	}
	return env
}

// lineSplitter forwards complete lines of a command's output to a log
// function, buffering the trailing partial line.
type lineSplitter struct {
	logf    func(format string, args ...any)
	partial []byte
}

func (w *lineSplitter) Write(p []byte) (int, error) {
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(w.partial[:i]), "\r")
		w.partial = w.partial[i+1:]
		if strings.TrimSpace(line) != "" {
			w.logf("  | %s", line)
		}
	}
	return len(p), nil
}

func (w *lineSplitter) flush() {
	if len(w.partial) > 0 {
		if line := strings.TrimSpace(string(w.partial)); line != "" {
			w.logf("  | %s", line)
		}
		w.partial = nil
	}
}

// runCmd runs a subprocess in dir, capturing its combined output. When
// opts.Verbose is set, the command line and its output are streamed to the
// progress log as they arrive.
func runCmd(ctx context.Context, dir string, opts SyncOptions, name string, args ...string) (string, error) {
	if opts.Verbose {
		opts.logf("  $ %s %s", name, strings.Join(args, " "))
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = commandEnv()
	var buf bytes.Buffer
	sink := &lineSplitter{logf: opts.logf}
	if opts.Verbose {
		cmd.Stdout = io.MultiWriter(&buf, sink)
		cmd.Stderr = io.MultiWriter(&buf, sink)
	} else {
		cmd.Stdout = &buf
		cmd.Stderr = &buf
	}
	err := cmd.Run()
	sink.flush()
	out := buf.String()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(out))
	}
	return out, nil
}

// gitClean reports whether the working tree and index have no changes.
func gitClean(ctx context.Context, dir string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "status", "--porcelain")
	cmd.Dir = dir
	cmd.Env = commandEnv()
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("git status: %w", err)
	}
	return len(strings.TrimSpace(string(out))) == 0, nil
}

func runGit(ctx context.Context, dir string, opts SyncOptions, args ...string) (string, error) {
	return runCmd(ctx, dir, opts, "git", args...)
}
