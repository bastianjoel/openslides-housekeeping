package ghserv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
)

// PRInfo is a normalized pull request representation.
type PRInfo struct {
	Repo           string
	Number         int
	Title          string
	HeadRef        string
	HeadOwner      string // owner/login of the head repo (fork owner for fork PRs)
	HeadSHA        string
	BaseRef        string
	BaseSHA        string // commit of the base branch the PR was opened against
	Author         string
	AuthorIsBot    bool
	URL            string
	Draft          bool
	Mergeable      bool
	MergeableState string
}

// OpenPRs returns all open pull requests of a repo.
func (s *Service) OpenPRs(ctx context.Context, repo string) ([]PRInfo, error) {
	return paginate(fmt.Sprintf("list PRs of %s/%s", s.cfg.Org, repo),
		func(page int) ([]PRInfo, *github.Response, error) {
			opts := &github.PullRequestListOptions{
				State:     "open",
				Sort:      "created",
				Direction: "desc",
				Page:      page,
				PerPage:   100,
			}
			prs, resp, err := s.client.PullRequests.List(ctx, s.cfg.Org, repo, opts)
			if err != nil {
				return nil, resp, err
			}
			batch := make([]PRInfo, 0, len(prs))
			for _, pr := range prs {
				batch = append(batch, normalizePR(repo, pr))
			}
			return batch, resp, nil
		})
}

func normalizePR(repo string, pr *github.PullRequest) PRInfo {
	headOwner := pr.GetHead().GetRepo().GetOwner().GetLogin()
	if headOwner == "" {
		// The head repo object is absent for some deleted forks; the PR
		// author is the next best guess.
		headOwner = pr.GetHead().GetUser().GetLogin()
	}
	return PRInfo{
		Repo:           repo,
		Number:         pr.GetNumber(),
		Title:          pr.GetTitle(),
		HeadRef:        pr.GetHead().GetRef(),
		HeadOwner:      headOwner,
		HeadSHA:        pr.GetHead().GetSHA(),
		BaseRef:        pr.GetBase().GetRef(),
		BaseSHA:        pr.GetBase().GetSHA(),
		Author:         pr.GetUser().GetLogin(),
		AuthorIsBot:    pr.GetUser() != nil && pr.GetUser().GetType() == "Bot",
		URL:            pr.GetHTMLURL(),
		Draft:          pr.GetDraft(),
		Mergeable:      pr.GetMergeable(),
		MergeableState: pr.GetMergeableState(),
	}
}

// FindOpenPRByHead returns the open PR whose head branch matches, optionally
// restricted to a head repo owner (e.g. the user's fork). An empty headOwner
// matches PRs from any head repo.
func (s *Service) FindOpenPRByHead(ctx context.Context, repo, headRef, headOwner string) (*PRInfo, error) {
	prs, err := s.OpenPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	for i := range prs {
		if prs[i].HeadRef != headRef || prs[i].BaseRef == "" {
			continue
		}
		if headOwner != "" && !strings.EqualFold(prs[i].HeadOwner, headOwner) {
			continue
		}
		pr := prs[i]
		return &pr, nil
	}
	return nil, nil
}

// PRByNumber returns a single pull request.
func (s *Service) PRByNumber(ctx context.Context, repo string, number int) (*PRInfo, error) {
	pr, _, err := s.client.PullRequests.Get(ctx, s.cfg.Org, repo, number)
	if err != nil {
		return nil, handleResponse(err, fmt.Sprintf("get PR %s/%s#%d", s.cfg.Org, repo, number))
	}
	info := normalizePR(repo, pr)
	return &info, nil
}

// CheckState is the aggregated state of the CI of a commit.
type CheckState string

const (
	// CheckPending means required checks are running or missing.
	CheckPending CheckState = "pending"
	// CheckSuccess means no required check failed or is missing.
	CheckSuccess CheckState = "success"
	// CheckFailure means at least one required check failed.
	CheckFailure CheckState = "failure"
	// CheckNone means there are no checks at all.
	CheckNone CheckState = "none"
)

// CheckSummary aggregates check runs and commit statuses of a commit.
type CheckSummary struct {
	State   CheckState
	Total   int
	Passed  int
	Failed  int
	Pending int
	// Required is true when the required status checks of the branch were
	// known (its branch protection was readable). Failed and Pending then
	// count every check, but the State only reflects the required ones:
	// failing or running non-required checks do not block merging.
	Required        bool
	RequiredFailed  int
	RequiredPending int
	Details         []CheckDetail
}

// CheckDetail is a single check run / status.
type CheckDetail struct {
	Name       string
	Status     string // queued, in_progress, completed, not reported
	Conclusion string // success, failure, ...
	// Required marks a check the branch protection lists as required
	// (only meaningful when the summary's Required is true).
	Required bool
}

// CheckSummaryFor aggregates the CI state of a commit SHA. The branch (the
// PR base or the update target) decides which checks are required: only
// failing, running or missing required checks block, failing or running
// non-required checks do not. When check runs exist they fully determine
// the state: the legacy combined status endpoint answers "pending" with
// zero contexts for commits that never had legacy statuses, which GitHub's
// own UI does not count as pending either.
func (s *Service) CheckSummaryFor(ctx context.Context, repo, sha, branch string) (*CheckSummary, error) {
	checks, err := s.fetchRawChecks(ctx, repo, sha)
	if err != nil {
		return nil, err
	}

	// The required contexts of the branch classify the checks. An
	// unreadable protection degrades to "every check is required", while
	// context cancellation or rate-limit errors propagate immediately.
	required, known, err := s.requiredStatusChecks(ctx, repo, branch)
	if err != nil {
		return nil, err
	}

	summary := &CheckSummary{Required: known}
	for _, c := range checks {
		recordCheckDetail(summary, c, known && slices.Contains(required, c.name))
	}
	if known {
		appendMissingRequiredChecks(summary, checks, required)
	}
	summary.State = resolveCheckState(summary)
	return summary, nil
}

func (s *Service) fetchRawChecks(ctx context.Context, repo, sha string) ([]rawCheck, error) {
	// Modern check runs (GitHub Actions).
	checks, err := paginate(fmt.Sprintf("check runs of %s/%s@%s", s.cfg.Org, repo, short(sha)),
		func(page int) ([]rawCheck, *github.Response, error) {
			opts := &github.ListCheckRunsOptions{Page: page, PerPage: 100}
			list, resp, err := s.client.Checks.ListCheckRunsForRef(ctx, s.cfg.Org, repo, sha, opts)
			if err != nil {
				return nil, resp, err
			}
			batch := make([]rawCheck, 0, len(list.GetCheckRuns()))
			for _, run := range list.GetCheckRuns() {
				batch = append(batch, rawCheck{
					name:       run.GetName(),
					status:     run.GetStatus(),
					conclusion: run.GetConclusion(),
				})
			}
			return batch, resp, nil
		})
	if err != nil || len(checks) > 0 {
		return checks, err
	}
	// Legacy combined status (commit statuses API), only meaningful when the
	// commit does not use check runs at all.
	return s.fetchLegacyStatuses(ctx, repo, sha)
}

func (s *Service) fetchLegacyStatuses(ctx context.Context, repo, sha string) ([]rawCheck, error) {
	status, _, err := s.client.Repositories.GetCombinedStatus(ctx, s.cfg.Org, repo, sha, nil)
	if err != nil {
		if isHTTPStatus(err, http.StatusNotFound) {
			return nil, nil
		}
		return nil, handleResponse(err, fmt.Sprintf("combined status of %s/%s@%s", s.cfg.Org, repo, short(sha)))
	}
	if status == nil || status.GetTotalCount() == 0 {
		return nil, nil
	}
	var checks []rawCheck
	for _, st := range status.GetStatuses() {
		checks = append(checks, rawCheck{
			name:       st.GetContext(),
			status:     "completed",
			conclusion: st.GetState(),
		})
	}
	if len(checks) == 0 {
		// Total without per-context statuses: one aggregate entry.
		checks = append(checks, rawCheck{
			name:       "combined",
			status:     "completed",
			conclusion: status.GetState(),
		})
	}
	return checks, nil
}

func recordCheckDetail(summary *CheckSummary, c rawCheck, required bool) {
	summary.Details = append(summary.Details, CheckDetail{
		Name:       c.name,
		Status:     c.status,
		Conclusion: c.conclusion,
		Required:   required,
	})
	summary.Total++
	switch {
	case c.status != "completed":
		summary.Pending++
		if required {
			summary.RequiredPending++
		}
	case c.conclusion == "success" || c.conclusion == "skipped" || c.conclusion == "neutral":
		summary.Passed++
	default:
		summary.Failed++
		if required {
			summary.RequiredFailed++
		}
	}
}

func appendMissingRequiredChecks(summary *CheckSummary, checks []rawCheck, required []string) {
	// A required check that has not reported at all is still expected to run;
	// GitHub counts it as missing and blocks the merge too.
	for _, name := range required {
		if slices.ContainsFunc(checks, func(c rawCheck) bool { return c.name == name }) {
			continue
		}
		summary.Details = append(summary.Details, CheckDetail{
			Name:     name,
			Status:   "not reported",
			Required: true,
		})
		summary.Total++
		summary.Pending++
		summary.RequiredPending++
	}
}

func resolveCheckState(summary *CheckSummary) CheckState {
	switch {
	case summary.Total == 0:
		return CheckNone
	case summary.RequiredFailed > 0:
		return CheckFailure
	case summary.RequiredPending > 0:
		return CheckPending
	case !summary.Required && summary.Failed > 0:
		return CheckFailure
	case !summary.Required && summary.Pending > 0:
		return CheckPending
	default:
		return CheckSuccess
	}
}

// requiredStatusChecks returns the required status check contexts of a
// branch and whether the answer is authoritative. GitHub only shows the
// branch protection to repository admins, so an unreadable protection
// (404 for unprotected or hidden branches, 403) reports known=false and
// callers conservatively treat every check as blocking. Results are cached
// using refCacheTTL unless ctx is FreshCtx; context cancellation and
// rate-limit errors propagate while other transient errors degrade uncached.
func (s *Service) requiredStatusChecks(ctx context.Context, repo, branch string) ([]string, bool, error) {
	if branch == "" {
		return nil, false, nil
	}
	key := "protection:" + s.cfg.Org + "/" + repo + "@" + branch
	ttl := s.refCacheTTL()

	if !isFresh(ctx) {
		s.mu.Lock()
		c, ok := s.protectionCache[key]
		s.mu.Unlock()
		if ok && time.Since(c.at) < ttl {
			return c.info.Contexts, c.info.Known, nil
		}
		if data, ok := s.cache.Get(key, ttl); ok {
			var info protectionInfo
			if err := json.Unmarshal(data, &info); err == nil {
				s.cacheProtection(key, info)
				return info.Contexts, info.Known, nil
			}
		}
		info, err := s.fetchProtection(ctx, repo, branch, key)
		return info.Contexts, info.Known, err
	}

	snap, _ := snapshotOf(ctx)
	g := s.gate(key)
	g.mu.Lock()
	defer g.mu.Unlock()
	if info, ok := snap.protection(key); ok {
		return info.Contexts, info.Known, nil
	}
	info, err := s.fetchProtection(ctx, repo, branch, key)
	if err != nil {
		return nil, false, err
	}
	snap.setProtection(key, info)
	return info.Contexts, info.Known, nil
}

func (s *Service) fetchProtection(ctx context.Context, repo, branch, key string) (protectionInfo, error) {
	prot, _, err := s.client.Repositories.GetBranchProtection(ctx, s.cfg.Org, repo, branch)
	if err != nil {
		if ctx.Err() != nil {
			return protectionInfo{}, ctx.Err()
		}
		if _, ok := errors.AsType[*github.RateLimitError](err); ok {
			return protectionInfo{}, handleResponse(err, fmt.Sprintf("get branch protection %s/%s@%s", s.cfg.Org, repo, branch))
		}
		if isHTTPStatus(err, http.StatusNotFound, http.StatusForbidden) {
			// Unprotected branch or no admin access: cache the negative
			// answer so the PR sweeps do not hammer the endpoint.
			s.cacheProtection(key, protectionInfo{})
		}
		return protectionInfo{}, nil
	}

	info := protectionInfo{
		Known:    true,
		Contexts: extractRequiredContexts(prot),
	}
	s.cacheProtection(key, info)
	return info, nil
}

func extractRequiredContexts(prot *github.Protection) []string {
	rsc := prot.GetRequiredStatusChecks()
	if rsc == nil {
		return nil
	}
	// The checks field supersedes the deprecated contexts one; only one is populated.
	if list := rsc.GetChecks(); len(list) > 0 {
		out := make([]string, 0, len(list))
		for _, ch := range list {
			if ctxName := ch.GetContext(); ctxName != "" {
				out = append(out, ctxName)
			}
		}
		return out
	}
	return append([]string(nil), rsc.GetContexts()...)
}

// cacheProtection stores one protection answer in both cache layers.
func (s *Service) cacheProtection(key string, info protectionInfo) {
	s.mu.Lock()
	s.protectionCache[key] = cachedProtection{info: info, at: time.Now()}
	s.mu.Unlock()
	if data, err := json.Marshal(info); err == nil {
		s.cache.Put(key, data)
	}
}

// protectionInfo is a cached branch protection answer: whether it was
// readable and which status check contexts it requires.
type protectionInfo struct {
	Known    bool     `json:"known"`
	Contexts []string `json:"contexts"`
}

// cachedProtection is the in-process mirror of a disk protection entry
// with its fill time.
type cachedProtection struct {
	info protectionInfo
	at   time.Time
}

// rawCheck is a normalized check run or commit status while a summary is
// being aggregated.
type rawCheck struct {
	name       string
	status     string
	conclusion string
}

// MergeOptions controls a PR merge.
type MergeOptions struct {
	Method string // squash, rebase, merge
	SHA    string // head sha the user reviewed; protects against races
}

// MergePR merges a pull request.
func (s *Service) MergePR(ctx context.Context, pr PRInfo, opts MergeOptions) (string, error) {
	method := opts.Method
	if method == "" {
		m, err := s.ResolveMergeMethod(ctx, pr.Repo, s.cfg.MergeMethod)
		if err != nil {
			return "", err
		}
		method = m
	}
	mergeOpts := &github.PullRequestOptions{MergeMethod: method}
	if opts.SHA != "" {
		mergeOpts.SHA = opts.SHA
	}
	result, _, err := s.client.PullRequests.Merge(ctx, s.cfg.Org, pr.Repo, pr.Number, "", mergeOpts)
	if err != nil {
		return "", handleResponse(err, fmt.Sprintf("merge PR %s/%s#%d", s.cfg.Org, pr.Repo, pr.Number))
	}
	if !result.GetMerged() {
		return "", fmt.Errorf("merge of PR %s/%s#%d was not performed: %s",
			s.cfg.Org, pr.Repo, pr.Number, result.GetMessage())
	}
	return result.GetSHA(), nil
}

// CreatePR opens a new pull request and assigns it to the authenticated
// user: the tool acts on their behalf, so the PR belongs in their assigned
// list. The create endpoint takes no assignees, so the assignment is a
// second request; it is best effort — a failed assignment does not fail
// the PR.
func (s *Service) CreatePR(ctx context.Context, repo, base, head, title, body string) (*PRInfo, error) {
	// Take the pointers directly: wrapping through github.String trips the
	// inline analyzer without adding anything.
	req := github.CreatePullRequest{
		Title: &title,
		Head:  head,
		Base:  base,
		Body:  &body,
	}
	pr, _, err := s.client.PullRequests.Create(ctx, s.cfg.Org, repo, req)
	if err != nil {
		return nil, handleResponse(err, fmt.Sprintf("create PR in %s/%s", s.cfg.Org, repo))
	}
	info := normalizePR(repo, pr)
	if login, err := s.UserLogin(ctx); err == nil && login != "" {
		// A PR is an issue as well: the assignees live on the issue
		// endpoint, addressed by the same number.
		_, _, _ = s.client.Issues.Update(ctx, s.cfg.Org, repo, info.Number,
			github.UpdateIssueRequest{Assignees: []string{login}})
	}
	return &info, nil
}

// AddLabels adds labels to an issue/PR.
func (s *Service) AddLabels(ctx context.Context, repo string, number int, labels []string) error {
	_, _, err := s.client.Issues.AddLabelsToIssue(ctx, s.cfg.Org, repo, number, labels)
	return handleResponse(err, fmt.Sprintf("add labels to %s/%s#%d", s.cfg.Org, repo, number))
}

// Comment adds a comment to a PR.
func (s *Service) Comment(ctx context.Context, repo string, number int, body string) error {
	_, _, err := s.client.Issues.CreateComment(ctx, s.cfg.Org, repo, number, github.IssueCommentRequest{
		Body: body,
	})
	return handleResponse(err, fmt.Sprintf("comment on %s/%s#%d", s.cfg.Org, repo, number))
}
