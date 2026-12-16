package housekeeping

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Fixtures of the feature/vote situation: the main repo does not carry the
// branch, the services all pin the same older openslides-go commit, but the
// openslides-go branch itself has moved on (the merge of an update PR).
const (
	testMainHead = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	testGoHead   = "11c5c3316410aabbccddeeff0011223344556677"
	testVoteHead = "aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee"
	testCliHead  = "1212121212121212121212121212121212121212"
	testMetaSHA  = "9999999999999999999999999999999999999999"
	// testGoPin is the 12 char revision inside the services' pseudo version.
	testGoPin = "032bf84abcfb"
)

// newVoteFeatureEngine serves a miniature org state:
//   - OpenSlides has only main, with lib/openslides-go plus two services.
//   - feature/vote exists in openslides-go (unless goHasBranch is false),
//     openslides-vote-service and openslides-cli.
//   - both services pin openslides-go to testGoPin and meta to testMetaSHA;
//     the go library pins meta to testMetaSHA as well.
func newVoteFeatureEngine(t *testing.T, goHasBranch bool) *Engine {
	t.Helper()
	return newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testMainHead+`"}}]`)
		case path == "/repos/OpenSlides/openslides-go/branches":
			branches := `[{"name": "main", "commit": {"sha": "` + testGoHead + `"}}`
			if goHasBranch {
				branches += `,{"name": "feature/vote", "commit": {"sha": "` + testGoHead + `"}}`
			}
			writeJSON(w, branches+"]")
		case path == "/repos/OpenSlides/openslides-vote-service/branches":
			writeJSON(w, `[{"name": "feature/vote", "commit": {"sha": "`+testVoteHead+`"}}]`)
		case path == "/repos/OpenSlides/openslides-cli/branches":
			writeJSON(w, `[{"name": "feature/vote", "commit": {"sha": "`+testCliHead+`"}}]`)
		case path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"sha": "`+testMainHead+`", "truncated": false, "tree": [
				{"path": "lib/openslides-go", "type": "commit", "sha": "`+testGoHead+`"},
				{"path": "openslides-vote-service", "type": "commit", "sha": "`+testVoteHead+`"},
				{"path": "openslides-cli", "type": "commit", "sha": "`+testCliHead+`"}
			]}`)
		case path == "/repos/OpenSlides/openslides-vote-service/git/trees/"+testVoteHead,
			path == "/repos/OpenSlides/openslides-cli/git/trees/"+testCliHead,
			path == "/repos/OpenSlides/openslides-go/git/trees/"+testGoHead:
			writeJSON(w, `{"truncated": false, "tree": [
				{"path": "go.mod", "type": "blob", "sha": "deadbeefdeadbeef"},
				{"path": "meta", "type": "commit", "sha": "`+testMetaSHA+`"}
			]}`)
		case strings.Contains(path, "/contents/go.mod"):
			content := "module example\n"
			if !strings.Contains(path, "/openslides-go/") {
				content = "module example\n\nrequire github.com/OpenSlides/openslides-go v0.0.0-20261211143702-" + testGoPin + "\n"
			}
			writeJSON(w, fmt.Sprintf(`{"type": "file", "encoding": "base64", "content": %q}`,
				base64.StdEncoding.EncodeToString([]byte(content))))
		case strings.Contains(path, "/commits/"):
			writeJSON(w, `{"sha": "`+testGoHead+`", "commit": {"committer": {"name": "c", "email": "c@x", "date": "2026-12-11T14:37:02Z"}}}`)
		default:
			t.Errorf("unexpected path %s", path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// TestReportGoBranchHeadIsTarget guards the feature/vote regression: without
// a gitlink the head of the openslides-go branch is the alignment reference.
// Falling back to the majority pin would call a consistent set of lagging
// pins aligned (all services agreed on 032bf84 while the branch was at
// 11c5c33).
func TestReportGoBranchHeadIsTarget(t *testing.T) {
	eng := newVoteFeatureEngine(t, true)

	report, err := eng.Report(context.Background(), "feature/vote")
	if err != nil {
		t.Fatalf("Report: %v", err)
	}

	if report.GoGitlink != "" {
		t.Errorf("unexpected gitlink %q for a branch the main repo lacks", report.GoGitlink)
	}
	if report.GoBranchHead != testGoHead {
		t.Errorf("GoBranchHead = %q, want %q", report.GoBranchHead, testGoHead)
	}
	if report.TargetGo != testGoHead {
		t.Errorf("TargetGo = %q, want the openslides-go branch head %q", report.TargetGo, testGoHead)
	}
	if !report.GoAligned {
		t.Error("the services agree on one pin; GoAligned should be true")
	}

	found := false
	for _, issue := range report.Issues {
		if strings.Contains(issue, "services do not match head of openslides-go@feature/vote "+ShortSHA(testGoHead)) {
			found = true
		}
	}
	if !found {
		t.Errorf("missing branch head mismatch issue, got %v", report.Issues)
	}
	if report.OK() {
		t.Error("report must not be OK while the services lag behind the branch head")
	}
}

// TestReportFallsBackToMajorityWithoutBranch keeps the old behaviour for the
// case no reference exists at all: neither the main repo nor the go library
// carries the branch, so the majority pin is the only available target.
func TestReportFallsBackToMajorityWithoutBranch(t *testing.T) {
	eng := newVoteFeatureEngine(t, false)

	report, err := eng.Report(context.Background(), "feature/vote")
	if err != nil {
		t.Fatalf("Report: %v", err)
	}

	if report.GoBranchHead != "" {
		t.Errorf("GoBranchHead = %q, want empty", report.GoBranchHead)
	}
	if report.TargetGo != testGoPin {
		t.Errorf("TargetGo = %q, want the majority pin %q", report.TargetGo, testGoPin)
	}
	for _, issue := range report.Issues {
		if strings.Contains(issue, "do not match head of") {
			t.Errorf("unexpected mismatch issue %q", issue)
		}
	}
}
