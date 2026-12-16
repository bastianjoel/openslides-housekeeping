package ghserv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCreatePRAssignsCurrentUser(t *testing.T) {
	// The PR lands in the authenticated user's assigned list: the create
	// call carries no assignees, so the issue endpoint gets the PATCH.
	var assignPatch string
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/OpenSlides/openslides-client/pulls" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"number": 42, "title": "t",
				"head": {"ref": "b"}, "base": {"ref": "main"},
				"html_url": "https://github.com/OpenSlides/openslides-client/pull/42"}`))
		case r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login": "testuser"}`))
		case r.URL.Path == "/repos/OpenSlides/openslides-client/issues/42" && r.Method == http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			assignPatch = string(body)
			_, _ = w.Write([]byte(`{"number": 42}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	pr, err := s.CreatePR(context.Background(), "openslides-client", "main", "testuser:b", "t", "body")
	if err != nil {
		t.Fatalf("CreatePR: %v", err)
	}
	if pr.Number != 42 {
		t.Fatalf("number = %d, want 42", pr.Number)
	}
	if !strings.Contains(assignPatch, `"assignees":["testuser"]`) {
		t.Errorf("assign PATCH body = %q, want it to assign testuser", assignPatch)
	}
}

func TestCreatePRSurvivesFailedAssignment(t *testing.T) {
	// The assignment is best effort: when the PATCH fails the PR still
	// exists and CreatePR reports it.
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/OpenSlides/openslides-client/pulls" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"number": 42, "title": "t",
				"head": {"ref": "b"}, "base": {"ref": "main"}}`))
		case r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login": "testuser"}`))
		case r.Method == http.MethodPatch:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message": "Validation Failed"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	pr, err := s.CreatePR(context.Background(), "openslides-client", "main", "testuser:b", "t", "body")
	if err != nil {
		t.Fatalf("CreatePR: %v", err)
	}
	if pr.Number != 42 {
		t.Errorf("number = %d, want 42", pr.Number)
	}
}

// checkRunsHandler serves the check runs, combined status and branch
// protection of a CheckSummaryFor call. protection is the raw body served
// for the protection endpoint; empty means 404 (unreadable protection).
func checkRunsHandler(t *testing.T, checksBody, protection string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/check-runs"):
			if checksBody == "" {
				_, _ = w.Write([]byte(`{"check_runs": []}`))
				return
			}
			_, _ = w.Write([]byte(checksBody))
		case strings.Contains(r.URL.Path, "/protection"):
			if protection == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				return
			}
			_, _ = w.Write([]byte(protection))
		case strings.Contains(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{"state": "success", "total_count": 0}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

const requiredProtection = `{"required_status_checks": {"contexts": ["ci / test"]}}`

type checkSummaryCase struct {
	name       string
	checks     string
	protection string
	wantState  CheckState
	wantFail   int
	wantPend   int
}

func TestCheckSummaryRequiredChecks(t *testing.T) {
	cases := []checkSummaryCase{
		{
			name:       "required failure blocks",
			checks:     `{"check_runs": [{"name": "ci / test", "status": "completed", "conclusion": "failure"}, {"name": "lint / golangci", "status": "completed", "conclusion": "success"}]}`,
			protection: requiredProtection,
			wantState:  CheckFailure,
			wantFail:   1,
		},
		{
			name:       "optional failure does not block",
			checks:     `{"check_runs": [{"name": "ci / test", "status": "completed", "conclusion": "success"}, {"name": "lint / golangci", "status": "completed", "conclusion": "failure"}]}`,
			protection: requiredProtection,
			wantState:  CheckSuccess,
		},
		{
			name:       "optional pending does not block",
			checks:     `{"check_runs": [{"name": "ci / test", "status": "completed", "conclusion": "success"}, {"name": "lint / golangci", "status": "in_progress", "conclusion": ""}]}`,
			protection: requiredProtection,
			wantState:  CheckSuccess,
		},
		{
			name:       "missing required check blocks",
			checks:     `{"check_runs": [{"name": "lint / golangci", "status": "completed", "conclusion": "success"}]}`,
			protection: requiredProtection,
			wantState:  CheckPending,
			wantPend:   1,
		},
		{
			name:       "unreadable protection keeps every check blocking",
			checks:     `{"check_runs": [{"name": "ci / test", "status": "completed", "conclusion": "success"}, {"name": "lint / golangci", "status": "completed", "conclusion": "failure"}]}`,
			protection: "",
			wantState:  CheckFailure,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertCheckSummaryCase(t, c)
		})
	}
}

func assertCheckSummaryCase(t *testing.T, c checkSummaryCase) {
	t.Helper()
	s := newTestService(t, checkRunsHandler(t, c.checks, c.protection))
	summary, err := s.CheckSummaryFor(context.Background(), "openslides-go", "sha", "main")
	if err != nil {
		t.Fatalf("CheckSummaryFor: %v", err)
	}
	if summary.State != c.wantState {
		t.Errorf("state = %q, want %q (summary %+v)", summary.State, c.wantState, summary)
	}
	if c.protection == "" {
		if summary.Required {
			t.Errorf("Required = true for an unreadable protection")
		}
		return
	}
	if !summary.Required {
		t.Fatalf("Required = false, want true")
	}
	if summary.RequiredFailed != c.wantFail {
		t.Errorf("RequiredFailed = %d, want %d", summary.RequiredFailed, c.wantFail)
	}
	if summary.RequiredPending != c.wantPend {
		t.Errorf("RequiredPending = %d, want %d", summary.RequiredPending, c.wantPend)
	}
}

func TestCheckSummaryPropagatesContextCancelFromProtection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs": [{"name": "test", "status": "completed", "conclusion": "success"}]}`))
		case strings.Contains(r.URL.Path, "/protection"):
			cancel()
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	_, err := s.CheckSummaryFor(ctx, "openslides-go", "sha", "main")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckSummaryFor err = %v, want context.Canceled", err)
	}
}
