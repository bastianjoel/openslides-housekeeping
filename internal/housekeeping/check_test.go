package housekeeping

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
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
	if report.GoAligned {
		t.Error("the services agree but lag behind the branch head; GoAligned must be false")
	}

	found := false
	for _, issue := range report.Issues {
		if strings.Contains(issue, "pin "+testGoPin+" instead of head of openslides-go@feature/vote "+ShortSHA(testGoHead)) {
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
// Missing branches are expected for feature branches: they must warn, not
// fail the branch.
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
		if strings.Contains(issue, "does not exist") {
			t.Errorf("missing branch must not be an issue, got %q", issue)
		}
	}

	warned := map[string]bool{}
	for _, warning := range report.Warnings {
		if strings.Contains(warning, "does not exist in "+eng.cfg.MainRepo+";") {
			warned["main"] = true
		}
		if strings.Contains(warning, eng.cfg.GoRepo+": branch feature/vote does not exist") {
			warned["go"] = true
		}
	}
	if !warned["main"] || !warned["go"] {
		t.Errorf("missing branches must be warnings, got %v", report.Warnings)
	}
	if !report.OK() {
		t.Errorf("aligned pins must not be marked ✗ because branches are missing, issues: %v", report.Issues)
	}
}

// Fixtures of the main branch situation: the main repo carries main, but its
// gitlink snapshot predates the newest openslides-go update. The go library
// branch has moved on; one service already pins the new commit (its update
// PR merged), the other still pins the old one (its update PR open).
const (
	testOldGoFull = "41009a1cfe1e41009a1cfe1e41009a1cfe1e4100"
	testOldGoPin  = "41009a1cfe1e"
	testNewGoFull = "de0c9d207adfde0c9d207adfde0c9d207adfde0c"
	testNewGoPin  = "de0c9d207adf"
	testMetaB     = "8888888888888888888888888888888888888888"
)

// newMainLagEngine serves the main branch lag described above: vote-service
// and cli agree on meta testMetaSHA while openslides-go itself pins
// testMetaB, and the services disagree on the go pin.
func newMainLagEngine(t *testing.T) *Engine {
	t.Helper()
	return newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testMainHead+`"}}]`)
		case path == "/repos/OpenSlides/openslides-go/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testNewGoFull+`"}}]`)
		case path == "/repos/OpenSlides/openslides-vote-service/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testVoteHead+`"}}]`)
		case path == "/repos/OpenSlides/openslides-cli/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testCliHead+`"}}]`)
		case path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"sha": "`+testMainHead+`", "truncated": false, "tree": [
				{"path": "lib/openslides-go", "type": "commit", "sha": "`+testOldGoFull+`"},
				{"path": "openslides-vote-service", "type": "commit", "sha": "`+testVoteHead+`"},
				{"path": "openslides-cli", "type": "commit", "sha": "`+testCliHead+`"}
			]}`)
		case path == "/repos/OpenSlides/openslides-vote-service/git/trees/"+testVoteHead,
			path == "/repos/OpenSlides/openslides-cli/git/trees/"+testCliHead:
			writeJSON(w, `{"truncated": false, "tree": [
				{"path": "go.mod", "type": "blob", "sha": "deadbeefdeadbeef"},
				{"path": "meta", "type": "commit", "sha": "`+testMetaSHA+`"}
			]}`)
		case path == "/repos/OpenSlides/openslides-go/git/trees/"+testNewGoFull:
			writeJSON(w, `{"truncated": false, "tree": [
				{"path": "meta", "type": "commit", "sha": "`+testMetaB+`"}
			]}`)
		case strings.Contains(path, "/contents/go.mod"):
			content := "module example\n"
			if !strings.Contains(path, "/openslides-go/") {
				pin := testOldGoPin
				if strings.Contains(path, "/openslides-cli/") {
					pin = testNewGoPin
				}
				content += "\nrequire github.com/OpenSlides/openslides-go v0.0.0-20261211143702-" + pin + "\n"
			}
			writeJSON(w, fmt.Sprintf(`{"type": "file", "encoding": "base64", "content": %q}`,
				base64.StdEncoding.EncodeToString([]byte(content))))
		case strings.Contains(path, "/commits/"):
			writeJSON(w, `{"sha": "`+testNewGoFull+`", "commit": {"committer": {"name": "c", "email": "c@x", "date": "2026-12-11T14:37:02Z"}}}`)
		default:
			t.Errorf("unexpected path %s", path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// TestReportMainInspectsServiceBranchHeads guards the main branch regression:
// the gitlink snapshots of the monorepo can be far older than the service
// branch heads the update PRs move. Inspecting them alone called a branch
// aligned while update PRs were open. The branch head of openslides-go is
// the reference; the stale monorepo gitlink is a warning.
func TestReportMainInspectsServiceBranchHeads(t *testing.T) {
	eng := newMainLagEngine(t)

	report, err := eng.Report(context.Background(), "main")
	if err != nil {
		t.Fatalf("Report: %v", err)
	}

	if report.GoGitlink != testOldGoFull {
		t.Errorf("GoGitlink = %q, want the monorepo snapshot %q", report.GoGitlink, testOldGoFull)
	}
	if report.GoBranchHead != testNewGoFull {
		t.Errorf("GoBranchHead = %q, want %q", report.GoBranchHead, testNewGoFull)
	}
	if report.TargetGo != testNewGoFull {
		t.Errorf("TargetGo = %q, want the openslides-go branch head %q", report.TargetGo, testNewGoFull)
	}
	if report.GoAligned {
		t.Error("vote-service lags behind the branch head; GoAligned must be false")
	}
	if !report.MetaAligned {
		t.Errorf("the services agree on meta; MetaAligned must be true, issues: %v", report.Issues)
	}

	found := false
	for _, issue := range report.Issues {
		if strings.Contains(issue, "openslides-vote-service pin "+testOldGoPin+
			" instead of head of openslides-go@main "+ShortSHA(testNewGoFull)) {
			found = true
		}
	}
	if !found {
		t.Errorf("missing branch head mismatch issue, got %v", report.Issues)
	}

	warned := false
	for _, warning := range report.Warnings {
		if strings.Contains(warning, "points to "+ShortSHA(testOldGoFull)) &&
			strings.Contains(warning, "is "+ShortSHA(testNewGoFull)) {
			warned = true
		}
	}
	if !warned {
		t.Errorf("missing gitlink lag warning, got %v", report.Warnings)
	}
	if report.OK() {
		t.Error("report must not be OK while an update PR is pending")
	}
}

// TestReportFreshCtxSeesMergedUpdate reproduces the stale-report bug: the
// services' update PRs merge and move their branch heads, but the branch
// cache still holds the old heads. A cached Report keeps answering with the
// old state; the fresh Report (what the c key and the CLI check use) must
// read the moved heads and call the branch aligned.
func TestReportFreshCtxSeesMergedUpdate(t *testing.T) {
	const (
		cliHeadOld  = "1212121212121212121212121212121212121212"
		cliHeadNew  = "2323232323232323232323232323232323232323"
		voteHead    = "aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee"
		voteHeadNew = "3434343434343434343434343434343434343434"
	)
	var moved bool // the update PR merged: the service branch heads moved
	var cliBranchHits int

	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		cliHead := cliHeadOld
		if moved {
			cliHead = cliHeadNew
		}
		vote := voteHead
		if moved {
			vote = voteHeadNew
		}
		switch {
		case path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testMainHead+`"}}]`)
		case path == "/repos/OpenSlides/openslides-go/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testGoHead+`"}},
				{"name": "feature/vote", "commit": {"sha": "`+testGoHead+`"}}]`)
		case path == "/repos/OpenSlides/openslides-vote-service/branches":
			writeJSON(w, `[{"name": "feature/vote", "commit": {"sha": "`+vote+`"}}]`)
		case path == "/repos/OpenSlides/openslides-cli/branches":
			cliBranchHits++
			writeJSON(w, `[{"name": "feature/vote", "commit": {"sha": "`+cliHead+`"}}]`)
		case path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"sha": "`+testMainHead+`", "truncated": false, "tree": [
				{"path": "lib/openslides-go", "type": "commit", "sha": "`+testGoHead+`"},
				{"path": "openslides-vote-service", "type": "commit", "sha": "`+voteHead+`"},
				{"path": "openslides-cli", "type": "commit", "sha": "`+cliHeadOld+`"}
			]}`)
		case path == "/repos/OpenSlides/openslides-vote-service/git/trees/"+voteHead,
			path == "/repos/OpenSlides/openslides-vote-service/git/trees/"+voteHeadNew,
			path == "/repos/OpenSlides/openslides-cli/git/trees/"+cliHeadOld,
			path == "/repos/OpenSlides/openslides-cli/git/trees/"+cliHeadNew:
			writeJSON(w, `{"truncated": false, "tree": [
				{"path": "go.mod", "type": "blob", "sha": "deadbeefdeadbeef"},
				{"path": "meta", "type": "commit", "sha": "`+testMetaSHA+`"}
			]}`)
		case path == "/repos/OpenSlides/openslides-go/git/trees/"+testGoHead:
			writeJSON(w, `{"truncated": false, "tree": [
				{"path": "meta", "type": "commit", "sha": "`+testMetaSHA+`"}
			]}`)
		case strings.Contains(path, "/contents/go.mod"):
			content := "module example\n"
			if !strings.Contains(path, "/openslides-go/") {
				// The merged state pins the go branch head; the old state
				// lags behind it.
				pin := testGoPin
				switch r.URL.Query().Get("ref") {
				case cliHeadNew, voteHeadNew:
					pin = testGoHead[:12]
				}
				content = "module example\n\nrequire github.com/OpenSlides/openslides-go v0.0.0-20261211143702-" + pin + "\n"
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

	// The services lag behind the go branch head.
	first, err := eng.Report(context.Background(), "feature/vote")
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if first.GoAligned {
		t.Fatal("the services lag behind the branch head; GoAligned must be false")
	}

	// The update PR merges: the service branch heads move to commits that
	// pin the go branch head.
	moved = true

	// The cached report keeps the old view (the branch cache is warm);
	// that is the documented TTL behaviour background refreshes live with.
	stale, err := eng.Report(context.Background(), "feature/vote")
	if err != nil {
		t.Fatalf("cached Report: %v", err)
	}
	if stale.GoAligned {
		t.Error("the cached report must still show the old state before the refresh")
	}
	if cliBranchHits != 1 {
		t.Fatalf("cli branch list fetched %d times, want the cached 1", cliBranchHits)
	}

	// The fresh report (c key, CLI check) sees the merged state.
	fresh, err := eng.Report(ghserv.FreshCtx(context.Background()), "feature/vote")
	if err != nil {
		t.Fatalf("fresh Report: %v", err)
	}
	if !fresh.GoAligned {
		t.Errorf("fresh report still flags the branch; issues: %v", fresh.Issues)
	}
	if fresh.TargetGo != testGoHead {
		t.Errorf("TargetGo = %q, want %q", fresh.TargetGo, testGoHead)
	}
	if cliBranchHits != 2 {
		t.Errorf("cli branch list fetched %d times, want 2 (fresh bypass, then cache)", cliBranchHits)
	}

	// The fresh read refreshed the cache: a normal report now agrees
	// without hitting the API again.
	after, err := eng.Report(context.Background(), "feature/vote")
	if err != nil {
		t.Fatalf("Report after refresh: %v", err)
	}
	if !after.GoAligned {
		t.Errorf("report after refresh still flags the branch; issues: %v", after.Issues)
	}
	if cliBranchHits != 2 {
		t.Errorf("cli branch list fetched %d times after refresh, want 2", cliBranchHits)
	}
}

func TestGroupPinsPrefersFullSHA(t *testing.T) {
	full := "abcdef1234567890abcdef1234567890abcdef12"
	short := full[:12]
	groups := groupPins([]Pin{
		{Service: "svc-a", SHA: short},
		{Service: "svc-b", SHA: full},
	})
	if len(groups) != 1 {
		t.Fatalf("got %d groups, want 1", len(groups))
	}
	if groups[0].sha != full {
		t.Errorf("group sha = %q, want full %q", groups[0].sha, full)
	}
}

func TestBranchLastCommitDeterministicOrder(t *testing.T) {
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"truncated": false, "tree": [
				{"path": "openslides-vote-service", "type": "commit", "sha": "`+testGoHead+`"},
				{"path": "openslides-auth-service", "type": "commit", "sha": "`+testGoHead+`"}
			]}`)
		case "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[{"name": "main", "commit": {"sha": "`+testMainHead+`"}}]`)
		case "/repos/OpenSlides/openslides-auth-service/branches":
			writeJSON(w, `[{"name": "feature/x", "commit": {"sha": "`+testGoHead+`"}}]`)
		case "/repos/OpenSlides/openslides-vote-service/branches":
			writeJSON(w, `[{"name": "feature/x", "commit": {"sha": "`+testNewGoFull+`"}}]`)
		case "/repos/OpenSlides/openslides-auth-service/commits/" + testGoHead:
			writeJSON(w, `{"sha": "`+testGoHead+`", "commit": {"committer": {"date": "2026-12-01T10:00:00Z"}}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	for i := 0; i < 10; i++ {
		_, repo, err := eng.BranchLastCommit(context.Background(), "feature/x")
		if err != nil {
			t.Fatalf("BranchLastCommit: %v", err)
		}
		if repo != "openslides-auth-service" {
			t.Fatalf("iter %d: repo = %q, want openslides-auth-service deterministically", i, repo)
		}
	}
}
