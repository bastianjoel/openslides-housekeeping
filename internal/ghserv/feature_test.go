package ghserv

import (
	"context"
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
