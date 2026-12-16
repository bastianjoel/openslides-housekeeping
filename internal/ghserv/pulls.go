package ghserv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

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
	var result []PRInfo
	opts := &github.PullRequestListOptions{
		State:     "open",
		Sort:      "created",
		Direction: "desc",
		PerPage:   100,
	}
	for {
		prs, resp, err := s.client.PullRequests.List(ctx, s.cfg.Org, repo, opts)
		if err != nil {
			return nil, handleResponse(resp, err, fmt.Sprintf("list PRs of %s/%s", s.cfg.Org, repo))
		}
		for _, pr := range prs {
			result = append(result, normalizePR(repo, pr))
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return result, nil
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
	pr, resp, err := s.client.PullRequests.Get(ctx, s.cfg.Org, repo, number)
	if err != nil {
		return nil, handleResponse(resp, err, fmt.Sprintf("get PR %s/%s#%d", s.cfg.Org, repo, number))
	}
	info := normalizePR(repo, pr)
	return &info, nil
}

// CheckState is the aggregated state of the CI of a commit.
type CheckState string

const (
	// CheckPending means checks are running or missing.
	CheckPending CheckState = "pending"
	// CheckSuccess means all checks passed.
	CheckSuccess CheckState = "success"
	// CheckFailure means at least one check failed.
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
	Details []CheckDetail
}

// CheckDetail is a single check run / status.
type CheckDetail struct {
	Name       string
	Status     string // queued, in_progress, completed
	Conclusion string // success, failure, ...
}

// CheckSummaryFor aggregates the CI state of a commit SHA. When check runs
// exist they fully determine the state: the legacy combined status endpoint
// answers "pending" with zero contexts for commits that never had legacy
// statuses, which GitHub's own UI does not count as pending either.
func (s *Service) CheckSummaryFor(ctx context.Context, repo, sha string) (*CheckSummary, error) {
	summary := &CheckSummary{State: CheckNone}

	// Modern check runs (GitHub Actions).
	checkRuns := 0
	opts := &github.ListCheckRunsOptions{PerPage: 100}
	for {
		list, resp, err := s.client.Checks.ListCheckRunsForRef(ctx, s.cfg.Org, repo, sha, opts)
		if err != nil {
			return nil, handleResponse(resp, err, fmt.Sprintf("check runs of %s/%s@%s", s.cfg.Org, repo, short(sha)))
		}
		for _, run := range list.GetCheckRuns() {
			detail := CheckDetail{
				Name:       run.GetName(),
				Status:     run.GetStatus(),
				Conclusion: run.GetConclusion(),
			}
			summary.Details = append(summary.Details, detail)
			summary.Total++
			checkRuns++
			if detail.Status != "completed" {
				summary.Pending++
			} else if detail.Conclusion == "success" || detail.Conclusion == "skipped" || detail.Conclusion == "neutral" {
				summary.Passed++
			} else {
				summary.Failed++
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	// Legacy combined status (commit statuses API), only meaningful when
	// the commit does not use check runs at all.
	if checkRuns == 0 {
		status, resp, err := s.client.Repositories.GetCombinedStatus(ctx, s.cfg.Org, repo, sha, nil)
		if err != nil {
			var errResp *github.ErrorResponse
			notFound := errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusNotFound
			if !notFound {
				return nil, handleResponse(resp, err, fmt.Sprintf("combined status of %s/%s@%s", s.cfg.Org, repo, short(sha)))
			}
			// 404: no statuses reported, that's fine.
		} else if status != nil && status.GetTotalCount() > 0 {
			state := status.GetState()
			summary.Details = append(summary.Details, CheckDetail{
				Name:       "combined",
				Status:     "completed",
				Conclusion: state,
			})
			summary.Total++
			switch state {
			case "success":
				summary.Passed++
			case "pending":
				summary.Pending++
			default:
				summary.Failed++
			}
		}
	}

	if summary.Total == 0 {
		summary.State = CheckNone
	} else if summary.Failed > 0 {
		summary.State = CheckFailure
	} else if summary.Pending > 0 {
		summary.State = CheckPending
	} else {
		summary.State = CheckSuccess
	}
	return summary, nil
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
	result, resp, err := s.client.PullRequests.Merge(ctx, s.cfg.Org, pr.Repo, pr.Number, "", mergeOpts)
	if err != nil {
		return "", handleResponse(resp, err, fmt.Sprintf("merge PR %s/%s#%d", s.cfg.Org, pr.Repo, pr.Number))
	}
	if !result.GetMerged() {
		return "", fmt.Errorf("merge of PR %s/%s#%d was not performed: %s",
			s.cfg.Org, pr.Repo, pr.Number, result.GetMessage())
	}
	return result.GetSHA(), nil
}

// CreatePR opens a new pull request.
func (s *Service) CreatePR(ctx context.Context, repo, base, head, title, body string) (*PRInfo, error) {
	// Take the pointers directly: wrapping through github.String trips the
	// inline analyzer without adding anything.
	req := github.CreatePullRequest{
		Title: &title,
		Head:  head,
		Base:  base,
		Body:  &body,
	}
	pr, resp, err := s.client.PullRequests.Create(ctx, s.cfg.Org, repo, req)
	if err != nil {
		return nil, handleResponse(resp, err, fmt.Sprintf("create PR in %s/%s", s.cfg.Org, repo))
	}
	info := normalizePR(repo, pr)
	return &info, nil
}

// AddLabels adds labels to an issue/PR.
func (s *Service) AddLabels(ctx context.Context, repo string, number int, labels []string) error {
	_, resp, err := s.client.Issues.AddLabelsToIssue(ctx, s.cfg.Org, repo, number, labels)
	if err != nil {
		return handleResponse(resp, err, fmt.Sprintf("add labels to %s/%s#%d", s.cfg.Org, repo, number))
	}
	return nil
}

// Comment adds a comment to a PR.
func (s *Service) Comment(ctx context.Context, repo string, number int, body string) error {
	_, resp, err := s.client.Issues.CreateComment(ctx, s.cfg.Org, repo, number, github.IssueCommentRequest{
		Body: body,
	})
	if err != nil {
		return handleResponse(resp, err, fmt.Sprintf("comment on %s/%s#%d", s.cfg.Org, repo, number))
	}
	return nil
}
