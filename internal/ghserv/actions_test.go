package ghserv

import (
	"context"
	"net/http"
	"testing"
)

func TestWorkflowRunsForAndRerun(t *testing.T) {
	var rerunPath, rerunMethod string
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/OpenSlides/openslides-search-service/actions/runs":
			if got := r.URL.Query().Get("head_sha"); got != "abcdef0123" {
				t.Errorf("head_sha = %q, want abcdef0123", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_count": 2, "workflow_runs": [
				{"id": 11, "name": "Test", "status": "completed", "conclusion": "failure",
				 "head_sha": "abcdef0123", "html_url": "https://github.com/run/11"},
				{"id": 12, "name": "Lint", "status": "in_progress", "conclusion": "",
				 "head_sha": "abcdef0123"}
			]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/OpenSlides/openslides-search-service/actions/runs/11/rerun-failed-jobs":
			rerunPath, rerunMethod = r.URL.Path, r.Method
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	runs, err := s.WorkflowRunsFor(context.Background(), "openslides-search-service", "abcdef0123")
	if err != nil {
		t.Fatalf("WorkflowRunsFor: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	if runs[0].ID != 11 || !runs[0].Failed() {
		t.Errorf("first run = %+v, want failed run 11", runs[0])
	}
	if runs[1].Failed() {
		t.Errorf("running run reported as failed: %+v", runs[1])
	}

	if err := s.RerunFailedJobs(context.Background(), "openslides-search-service", 11); err != nil {
		t.Fatalf("RerunFailedJobs: %v", err)
	}
	if rerunMethod != http.MethodPost || rerunPath != "/repos/OpenSlides/openslides-search-service/actions/runs/11/rerun-failed-jobs" {
		t.Errorf("rerun request = %s %s", rerunMethod, rerunPath)
	}
}

func TestWorkflowRunFailed(t *testing.T) {
	failed := []WorkflowRun{
		{Status: "completed", Conclusion: "failure"},
		{Status: "completed", Conclusion: "timed_out"},
		{Status: "completed", Conclusion: "startup_failure"},
	}
	for _, r := range failed {
		if !r.Failed() {
			t.Errorf("%+v not reported as failed", r)
		}
	}
	ok := []WorkflowRun{
		{Status: "completed", Conclusion: "success"},
		{Status: "completed", Conclusion: "cancelled"},
		{Status: "in_progress", Conclusion: "failure"}, // not completed yet
		{Status: "queued", Conclusion: ""},
	}
	for _, r := range ok {
		if r.Failed() {
			t.Errorf("%+v reported as failed", r)
		}
	}
}

func TestDeleteBranch(t *testing.T) {
	var deleted []string
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete &&
			r.URL.Path == "/repos/testuser/openslides-client/git/refs/heads/dep/update-go-main":
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete &&
			r.URL.Path == "/repos/testuser/openslides-client/git/refs/heads/gone":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodDelete &&
			r.URL.Path == "/repos/other/openslides-client/git/refs/heads/dep/x":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "Resource not accessible by personal access token"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	ctx := context.Background()
	if err := s.DeleteBranch(ctx, "testuser", "openslides-client", "dep/update-go-main"); err != nil {
		t.Fatalf("DeleteBranch: %v", err)
	}
	// An already-gone branch is not an error: the goal state is reached.
	if err := s.DeleteBranch(ctx, "testuser", "openslides-client", "gone"); err != nil {
		t.Errorf("DeleteBranch of a missing branch: %v", err)
	}
	// A repo the token cannot write fails loudly.
	if err := s.DeleteBranch(ctx, "other", "openslides-client", "dep/x"); err == nil {
		t.Errorf("DeleteBranch on a forbidden repo: want an error")
	}
	if len(deleted) != 1 || deleted[0] != "/repos/testuser/openslides-client/git/refs/heads/dep/update-go-main" {
		t.Errorf("deletes = %v", deleted)
	}
}
