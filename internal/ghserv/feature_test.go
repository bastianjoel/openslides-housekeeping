package ghserv

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

// writeTestJSON answers with a JSON body.
func writeTestJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func TestCompareBranches(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/OpenSlides/OpenSlides/compare/main...feature/vote" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		writeTestJSON(w, `{"ahead_by": 3, "behind_by": 7}`)
	})

	ahead, behind, err := s.CompareBranches(context.Background(), "OpenSlides", "main", "feature/vote")
	if err != nil {
		t.Fatalf("CompareBranches: %v", err)
	}
	if ahead != 3 || behind != 7 {
		t.Errorf("ahead/behind = %d/%d, want 3/7", ahead, behind)
	}
}

func TestGetBranchSHAEscapesBranch(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		// The branch name is URL path escaped by go-github; the server sees
		// the decoded path.
		if r.URL.Path != "/repos/testuser/OpenSlides/branches/feature/vote" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		writeTestJSON(w, `{"commit": {"sha": "0123456789abcdef0123456789abcdef01234567"}}`)
	})

	sha, err := s.GetBranchSHA(context.Background(), "testuser", "OpenSlides", "feature/vote")
	if err != nil {
		t.Fatalf("GetBranchSHA: %v", err)
	}
	if sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Errorf("sha = %q", sha)
	}
}

func TestCreateBranchRef(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/testuser/OpenSlides/git/refs" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["ref"] != "refs/heads/feature/vote" || body["sha"] != "abc123" {
			t.Errorf("body = %v", body)
		}
		w.WriteHeader(http.StatusCreated)
		writeTestJSON(w, `{"ref": "refs/heads/feature/vote"}`)
	})

	if err := s.CreateBranchRef(context.Background(), "testuser", "OpenSlides", "feature/vote", "abc123"); err != nil {
		t.Fatalf("CreateBranchRef: %v", err)
	}
}

func TestUpdateBranchRef(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/repos/testuser/OpenSlides/git/refs/heads/feature/vote" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["sha"] != "def456" || body["force"] != true {
			t.Errorf("body = %v", body)
		}
		writeTestJSON(w, `{"ref": "refs/heads/feature/vote"}`)
	})

	err := s.UpdateBranchRef(context.Background(), "testuser", "OpenSlides", "feature/vote", "def456", true)
	if err != nil {
		t.Fatalf("UpdateBranchRef: %v", err)
	}
}

func TestMergeBranchesCreated(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/testuser/OpenSlides/merges" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["base"] != "feature/vote" || body["head"] != "main" || body["commit_message"] == "" {
			t.Errorf("body = %v", body)
		}
		w.WriteHeader(http.StatusCreated)
		writeTestJSON(w, `{"sha": "0123456789abcdef0123456789abcdef01234567"}`)
	})

	sha, already, err := s.MergeBranches(context.Background(), "testuser", "OpenSlides",
		"feature/vote", "main", "Merge main into feature/vote")
	if err != nil {
		t.Fatalf("MergeBranches: %v", err)
	}
	if already {
		t.Error("alreadyMerged = true, want false")
	}
	if sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Errorf("sha = %q", sha)
	}
}

func TestMergeBranchesAlreadyMerged(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	sha, already, err := s.MergeBranches(context.Background(), "testuser", "OpenSlides",
		"feature/vote", "main", "")
	if err != nil {
		t.Fatalf("MergeBranches: %v", err)
	}
	if !already {
		t.Error("alreadyMerged = false, want true")
	}
	if sha != "" {
		t.Errorf("sha = %q, want empty", sha)
	}
}

func TestMergeBranchesConflict(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		writeTestJSON(w, `{"message": "Merge conflict: unable to merge"}`)
	})

	_, _, err := s.MergeBranches(context.Background(), "testuser", "OpenSlides",
		"feature/vote", "main", "")
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("err = %v, want ErrMergeConflict", err)
	}
}

func TestMergeBranchesNotFound(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeTestJSON(w, `{"message": "Not Found"}`)
	})

	_, _, err := s.MergeBranches(context.Background(), "testuser", "OpenSlides",
		"feature/vote", "main", "")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}
