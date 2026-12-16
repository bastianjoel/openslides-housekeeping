package housekeeping

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

const (
	featMainSHA  = "1111111111111111111111111111111111111111"
	featBranchSH = "2222222222222222222222222222222222222222"
	featMergeSHA = "3333333333333333333333333333333333333333"
)

// featHandler builds an API handler for the feature update flow. behind
// controls the compare answer of feature/vote; mergeStatus/mergeBody shape
// the POST /merges answer; checkBody the check-runs answer. Existing PRs
// and forks are configurable.
type featHandlerOpts struct {
	behind       int
	ahead        int
	forkBranch   string // SHA of the fork branch ("" = missing)
	mergeStatus  int
	mergeBody    string
	checkBody    string
	existingPR   bool
	writeTracker *[]string
}

func featHandler(t *testing.T, o featHandlerOpts) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		track := func() {
			if o.writeTracker != nil {
				*o.writeTracker = append(*o.writeTracker, r.Method+" "+r.URL.Path)
			}
		}
		switch {
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[
			  {"name": "main", "commit": {"sha": "`+featMainSHA+`"}},
			  {"name": "feature/vote", "commit": {"sha": "`+featBranchSH+`"}},
			  {"name": "feature/other", "commit": {"sha": "`+featBranchSH+`"}},
			  {"name": "stable/1", "commit": {"sha": "`+featMainSHA+`"}}
			]`)
		case strings.Contains(r.URL.Path, "/compare/"):
			behind := o.behind
			if strings.Contains(r.URL.Path, "feature/other") {
				behind = 0
			}
			writeJSON(w, `{"ahead_by": `+itoa(o.ahead)+`, "behind_by": `+itoa(behind)+`}`)
		case r.URL.Path == "/user":
			writeJSON(w, `{"login": "testuser"}`)
		case r.URL.Path == "/repos/testuser/OpenSlides" && r.Method == http.MethodGet:
			// The fork exists.
			writeJSON(w, `{"name": "OpenSlides"}`)
		case r.URL.Path == "/repos/testuser/OpenSlides/branches/feature/vote":
			if o.forkBranch == "" {
				w.WriteHeader(http.StatusNotFound)
				writeJSON(w, `{"message": "Not Found"}`)
				return
			}
			writeJSON(w, `{"commit": {"sha": "`+o.forkBranch+`"}}`)
		case r.URL.Path == "/repos/testuser/OpenSlides/git/refs" && r.Method == http.MethodPost:
			track()
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, `{"ref": "refs/heads/feature/vote"}`)
		case strings.HasPrefix(r.URL.Path, "/repos/testuser/OpenSlides/git/refs/"):
			track()
			writeJSON(w, `{"ref": "refs/heads/feature/vote"}`)
		case r.URL.Path == "/repos/testuser/OpenSlides/merges":
			track()
			status := o.mergeStatus
			if status == 0 {
				status = http.StatusCreated
			}
			w.WriteHeader(status)
			if status == http.StatusNoContent {
				return
			}
			body := o.mergeBody
			if body == "" {
				body = `{"sha": "` + featMergeSHA + `"}`
			}
			writeJSON(w, body)
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/pulls":
			if r.Method == http.MethodGet {
				if o.existingPR {
					writeJSON(w, `[
					  {"number": 7, "title": "Merge main into feature/vote",
					   "head": {"ref": "feature/vote", "sha": "`+featMergeSHA+`",
					            "user": {"login": "testuser"}},
					   "base": {"ref": "feature/vote"},
					   "user": {"login": "testuser"},
					   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/7"}
					]`)
				} else {
					writeJSON(w, `[]`)
				}
				return
			}
			track()
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, `{"number": 8, "title": "Merge main into feature/vote",
						  "head": {"ref": "feature/vote", "sha": "`+featMergeSHA+`",
			                       "user": {"login": "testuser"}},
						  "base": {"ref": "feature/vote"},
						  "user": {"login": "testuser"},
						  "html_url": "https://github.com/OpenSlides/OpenSlides/pull/8"}`)
		case strings.Contains(r.URL.Path, "/check-runs"):
			body := o.checkBody
			if body == "" {
				body = `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "success"}]}`
			}
			writeJSON(w, body)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestFeatureBranchesListsOnlyFeaturePrefix(t *testing.T) {
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{behind: 7, ahead: 3}))

	branches, err := eng.FeatureBranches(context.Background())
	if err != nil {
		t.Fatalf("FeatureBranches: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("got %d branches, want 2 (feature/other, feature/vote): %+v", len(branches), branches)
	}
	// Sorted by name: feature/other first, feature/vote second.
	other, vote := branches[0], branches[1]
	if vote.Name != "feature/vote" || vote.Behind != 7 || vote.Ahead != 3 {
		t.Errorf("vote = %+v", vote)
	}
	if vote.Head != featBranchSH {
		t.Errorf("head = %q, want %q", vote.Head, featBranchSH)
	}
	if other.Name != "feature/other" || !other.UpToDate() {
		t.Errorf("other = %+v", other)
	}
}

func TestUpdateFeatureBranchUpToDate(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{behind: 0, writeTracker: &writes}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/other", FeatureUpdateOptions{})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if !res.OK || !strings.Contains(res.Message, "already contains") {
		t.Errorf("res = %+v", res)
	}
	if len(writes) != 0 {
		t.Errorf("up-to-date branch triggered writes: %v", writes)
	}
}

func TestUpdateFeatureBranchDryRun(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{behind: 7, writeTracker: &writes}))

	var logs []string
	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{
		DryRun:   true,
		Progress: func(format string, args ...any) { logs = append(logs, format) },
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if !res.OK || res.Message != "dry run" {
		t.Errorf("res = %+v", res)
	}
	if len(writes) != 0 {
		t.Errorf("dry run triggered writes: %v", writes)
	}
	if len(logs) == 0 {
		t.Error("dry run logged nothing")
	}
}

func TestUpdateFeatureBranchConflict(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{
		behind:       7,
		forkBranch:   featBranchSH,
		mergeStatus:  http.StatusConflict,
		mergeBody:    `{"message": "Merge conflict: unable to merge cleanly"}`,
		writeTracker: &writes,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK {
		t.Errorf("conflict reported OK: %+v", res)
	}
	if res.Stage != "merge" || !strings.Contains(res.Message, "conflict") {
		t.Errorf("res = %+v", res)
	}
	// The fork branch mirror ran, the merge was attempted, nothing after.
	// The fork branch already mirrors upstream, so the only write was the
	// (conflicting) merge attempt; nothing after it ran.
	if len(writes) != 1 || !strings.HasSuffix(writes[0], "/merges") {
		t.Errorf("writes = %v, want just the merge attempt", writes)
	}
}

func TestUpdateFeatureBranchPushDeclined(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{
		behind:       7,
		forkBranch:   featBranchSH,
		writeTracker: &writes,
	}))

	confirmedSHA := ""
	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(branch, sha string) bool {
			confirmedSHA = sha
			return false
		},
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK {
		t.Errorf("declined push reported OK: %+v", res)
	}
	if res.Stage != "confirm" || res.Message != "push declined" {
		t.Errorf("res = %+v", res)
	}
	if confirmedSHA != featMergeSHA {
		t.Errorf("confirmation asked for %q, want %q", confirmedSHA, featMergeSHA)
	}
	if res.PRURL != "https://github.com/OpenSlides/OpenSlides/pull/8" {
		t.Errorf("PRURL = %q", res.PRURL)
	}
	if res.MergeSHA != "" {
		t.Errorf("MergeSHA = %q, want empty (not pushed)", res.MergeSHA)
	}
}

func TestUpdateFeatureBranchReusesOpenPR(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{
		behind:       7,
		forkBranch:   featBranchSH,
		existingPR:   true,
		writeTracker: &writes,
	}))

	asked := false
	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(branch, sha string) bool {
			asked = true
			return false
		},
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.Stage != "confirm" {
		t.Errorf("res = %+v", res)
	}
	if !asked {
		t.Error("ConfirmPush was not asked")
	}
	if res.PRURL != "https://github.com/OpenSlides/OpenSlides/pull/7" {
		t.Errorf("PRURL = %q, want the existing PR", res.PRURL)
	}
	for _, w := range writes {
		if w == "POST /repos/OpenSlides/OpenSlides/pulls" {
			t.Error("a second PR was created although one is open")
		}
	}
}

func TestUpdateFeatureBranchCIFailure(t *testing.T) {
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{
		behind:     7,
		forkBranch: featBranchSH,
		checkBody:  `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "failure"}]}`,
	}))

	asked := false
	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(branch, sha string) bool {
			asked = true
			return true
		},
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK || res.Stage != "checks" || !strings.Contains(res.Message, "CI failed") {
		t.Errorf("res = %+v", res)
	}
	if asked {
		t.Error("push confirmation asked although CI failed")
	}
}

func TestUpdateFeatureBranchCITimeout(t *testing.T) {
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{
		behind:     7,
		forkBranch: featBranchSH,
		checkBody:  `{"check_runs": [{"name": "test", "status": "in_progress"}]}`,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{
		PollEvery:   time.Millisecond,
		WaitTimeout: 20 * time.Millisecond,
		ConfirmPush: func(branch, sha string) bool { return true },
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK || res.Stage != "checks" || !strings.Contains(res.Message, "no green CI") {
		t.Errorf("res = %+v", res)
	}
}

func TestUpdateFeatureBranchAlreadyMergedMerge(t *testing.T) {
	// The fork branch contains main already (204 from /merges): the update
	// continues with the fork head and never asks for a new merge commit.
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{
		behind:      7,
		forkBranch:  featMergeSHA,
		mergeStatus: http.StatusNoContent,
		mergeBody:   ``,
		checkBody:   `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "success"}]}`,
	}))

	var askedSHA string
	res, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(branch, sha string) bool {
			askedSHA = sha
			return false
		},
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.Stage != "confirm" {
		t.Errorf("res = %+v", res)
	}
	if askedSHA != featMergeSHA {
		t.Errorf("confirmation asked for %q, want the fork head %q", askedSHA, featMergeSHA)
	}
}

func TestUpdateFeatureBranchMergeErrorPropagates(t *testing.T) {
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/user":
			writeJSON(w, `{"login": "testuser"}`)
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+featMainSHA+`"}},
			               {"name": "feature/vote", "commit": {"sha": "`+featBranchSH+`"}}]`)
		case strings.Contains(r.URL.Path, "/compare/"):
			writeJSON(w, `{"ahead_by": 0, "behind_by": 7}`)
		case r.URL.Path == "/repos/testuser/OpenSlides":
			writeJSON(w, `{"name": "OpenSlides"}`)
		case r.URL.Path == "/repos/testuser/OpenSlides/branches/feature/vote":
			// The fork branch does not exist yet.
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message": "Not Found"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/testuser/OpenSlides/git/refs":
			// The fork branch is created at the upstream head.
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, `{"ref": "refs/heads/feature/vote"}`)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/merges"):
			w.WriteHeader(http.StatusUnprocessableEntity)
			writeJSON(w, `{"message": "Validation failed"}`)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	_, err := eng.UpdateFeatureBranch(context.Background(), "feature/vote", FeatureUpdateOptions{})
	if err == nil {
		t.Fatal("expected an error from the failed merge")
	}
	if errors.Is(err, ghserv.ErrMergeConflict) {
		t.Error("422 must not be reported as a merge conflict")
	}
}
