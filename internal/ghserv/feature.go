package ghserv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/google/go-github/v93/github"
)

// ErrMergeConflict is returned by MergeBranches when the two branches do
// not merge cleanly (the API answers 409).
var ErrMergeConflict = errors.New("merge conflict")

// CompareBranches compares two branches of an org repo and returns how many
// commits each side has that the other lacks: ahead counts the commits of
// head missing from base, behind the commits of base missing from head.
func (s *Service) CompareBranches(ctx context.Context, repo, base, head string) (ahead, behind int, err error) {
	cmp, resp, err := s.client.Repositories.CompareCommits(ctx, s.cfg.Org, repo, base, head, nil)
	if err != nil {
		return 0, 0, handleResponse(resp, err, fmt.Sprintf("compare %s..%s in %s/%s", short(base), short(head), s.cfg.Org, repo))
	}
	return cmp.GetAheadBy(), cmp.GetBehindBy(), nil
}

// GetBranchSHA returns the commit SHA a branch of an arbitrary owner (e.g.
// the user's fork) points to. Unlike BranchHead this is not cached: it is
// used right before writing to the branch.
func (s *Service) GetBranchSHA(ctx context.Context, owner, repo, branch string) (string, error) {
	b, resp, err := s.client.Repositories.GetBranch(ctx, owner, repo, branch, 0)
	if err != nil {
		return "", handleResponse(resp, err, fmt.Sprintf("get branch %s of %s/%s", branch, owner, repo))
	}
	return b.GetCommit().GetSHA(), nil
}

// CreateBranchRef creates a branch in an arbitrary owner's repo pointing at
// an existing commit (forks share the object store with the upstream repo,
// so upstream SHAs are valid targets).
func (s *Service) CreateBranchRef(ctx context.Context, owner, repo, branch, sha string) error {
	_, resp, err := s.client.Git.CreateRef(ctx, owner, repo, github.CreateRef{
		Ref: "refs/heads/" + branch,
		SHA: sha,
	})
	if err != nil {
		return handleResponse(resp, err, fmt.Sprintf("create branch %s in %s/%s", branch, owner, repo))
	}
	return nil
}

// UpdateBranchRef moves a branch of an arbitrary owner's repo to a commit.
// force=false only allows fast-forwards, mirroring a plain git push.
func (s *Service) UpdateBranchRef(ctx context.Context, owner, repo, branch, sha string, force bool) error {
	_, resp, err := s.client.Git.UpdateRef(ctx, owner, repo, "heads/"+branch, github.UpdateRef{
		SHA:   sha,
		Force: &force,
	})
	if err != nil {
		return handleResponse(resp, err, fmt.Sprintf("update branch %s in %s/%s", branch, owner, repo))
	}
	return nil
}

// MergeBranches merges head into base of a repo, server side, creating a
// merge commit on base (POST /merges). This is independent of the repo's
// pull request merge settings: it is a plain branch update, the same
// operation a local "git merge" + "git push" performs. head may be a branch
// name or a commit SHA; SHAs of the upstream repo resolve in forks too
// because forks share the object storage.
//
// Returns the SHA of the merge commit, or alreadyMerged=true when base
// contains head and no commit was created. A non-mergeable history yields
// ErrMergeConflict.
func (s *Service) MergeBranches(ctx context.Context, owner, repo, base, head, message string) (sha string, alreadyMerged bool, err error) {
	body := map[string]string{"base": base, "head": head}
	if message != "" {
		body["commit_message"] = message
	}
	url := fmt.Sprintf("repos/%s/%s/merges", owner, repo)
	req, err := s.client.NewRequest(ctx, http.MethodPost, url, body)
	if err != nil {
		return "", false, fmt.Errorf("build merge request: %w", err)
	}

	var out struct {
		SHA string `json:"sha"`
	}
	resp, doErr := s.client.Do(req, &out)
	action := fmt.Sprintf("merge %s into %s in %s/%s", short(head), base, owner, repo)

	if resp != nil && resp.StatusCode == http.StatusNoContent {
		// 204: base already contains head, nothing was merged.
		return "", true, nil
	}
	// An empty 204-style body makes the JSON decode fail with io.EOF even
	// though the request succeeded; go-github surfaces that as the error.
	if doErr != nil && !errors.Is(doErr, io.EOF) {
		var errResp *github.ErrorResponse
		if errors.As(doErr, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusConflict {
			return "", false, fmt.Errorf("%w: %s", ErrMergeConflict, action)
		}
		return "", false, handleResponse(resp, doErr, action)
	}
	if doErr != nil {
		return "", false, handleResponse(resp, doErr, action)
	}
	if out.SHA == "" {
		return "", false, fmt.Errorf("%s: API returned no merge commit", action)
	}
	return out.SHA, false, nil
}
