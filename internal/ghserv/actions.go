package ghserv

import (
	"context"
	"fmt"

	"github.com/google/go-github/v93/github"
)

// WorkflowRun is a normalized GitHub Actions workflow run.
type WorkflowRun struct {
	ID         int64
	Name       string
	Status     string // queued, in_progress, completed, ...
	Conclusion string // success, failure, timed_out, ... (only when completed)
	HTMLURL    string
}

// Failed reports whether the run completed with a failing conclusion.
func (r WorkflowRun) Failed() bool {
	switch r.Conclusion {
	case "failure", "timed_out", "startup_failure":
		return r.Status == "completed"
	}
	return false
}

// WorkflowRunsFor returns the workflow runs of a commit SHA, newest first.
// Pull request workflow runs are reported by the base repository, so repo
// is the repository the PR targets (the head SHA may live in a fork).
func (s *Service) WorkflowRunsFor(ctx context.Context, repo, sha string) ([]WorkflowRun, error) {
	var out []WorkflowRun
	opts := &github.ListWorkflowRunsOptions{HeadSHA: sha, PerPage: 100}
	for {
		runs, resp, err := s.client.Actions.ListRepositoryWorkflowRuns(ctx, s.cfg.Org, repo, opts)
		if err != nil {
			return nil, handleResponse(resp, err, fmt.Sprintf("workflow runs of %s/%s@%s", s.cfg.Org, repo, short(sha)))
		}
		for _, run := range runs.GetWorkflowRuns() {
			out = append(out, WorkflowRun{
				ID:         run.GetID(),
				Name:       run.GetName(),
				Status:     run.GetStatus(),
				Conclusion: run.GetConclusion(),
				HTMLURL:    run.GetHTMLURL(),
			})
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}

// RerunFailedJobs re-runs the failed jobs of a workflow run.
func (s *Service) RerunFailedJobs(ctx context.Context, repo string, runID int64) error {
	resp, err := s.client.Actions.RerunFailedJobsByID(ctx, s.cfg.Org, repo, runID)
	if err != nil {
		return handleResponse(resp, err, fmt.Sprintf("rerun of %s/%s run %d", s.cfg.Org, repo, runID))
	}
	return nil
}
