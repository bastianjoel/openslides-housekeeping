package housekeeping

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	featMainSHA  = "1111111111111111111111111111111111111111"
	featBranchSH = "2222222222222222222222222222222222222222"

	featCommitDate = "2026-12-01T10:00:00Z"
)

// featHandlerOpts shapes the API mock of the branch listing and the
// early-exit update paths: behind/ahead control the compare answer of
// feature/vote, submodules lists the gitlink paths of the main tree (the
// repo scan input). writeTracker records every non-GET request.
type featHandlerOpts struct {
	behind       int
	ahead        int
	submodules   []string
	writeTracker *[]string
}

func featHandler(t *testing.T, o featHandlerOpts) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && o.writeTracker != nil {
			*o.writeTracker = append(*o.writeTracker, r.Method+" "+r.URL.Path)
		}
		switch {
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			entries := make([]string, 0, len(o.submodules))
			for _, p := range o.submodules {
				entries = append(entries, `{"path": "`+p+`", "type": "commit", "sha": "`+featBranchSH+`"}`)
			}
			writeJSON(w, `{"tree": [`+strings.Join(entries, ",")+`]}`)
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
		case strings.Contains(r.URL.Path, "/commits/"):
			// The head commit time of the feature branches.
			writeJSON(w, `{"commit": {"committer": {"date": "`+featCommitDate+`"}}}`)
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
	// The head commit time feeds the stale classification.
	want, err := time.Parse(time.RFC3339, featCommitDate)
	if err != nil {
		t.Fatal(err)
	}
	if !vote.LastCommit.Equal(want) || !other.LastCommit.Equal(want) {
		t.Errorf("last commits = %v/%v, want %v", vote.LastCommit, other.LastCommit, want)
	}
}

func TestFeatureBranchesScansSubmoduleRepos(t *testing.T) {
	// The feature branches do not all live in the main repo: feature/vote
	// also exists in openslides-client, and a submodule repo that cannot be
	// inspected must not break the list.
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"tree": [
			  {"path": "openslides-client", "type": "commit", "sha": "`+featBranchSH+`"},
			  {"path": "lib/openslides-go", "type": "commit", "sha": "`+featBranchSH+`"},
			  {"path": "openslides-gone", "type": "commit", "sha": "`+featBranchSH+`"}
			]}`)
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[
			  {"name": "main", "commit": {"sha": "`+featMainSHA+`"}},
			  {"name": "feature/vote", "commit": {"sha": "`+featBranchSH+`"}},
			  {"name": "stable/1", "commit": {"sha": "`+featMainSHA+`"}}
			]`)
		case r.URL.Path == "/repos/OpenSlides/openslides-client/branches":
			writeJSON(w, `[
			  {"name": "main", "commit": {"sha": "`+featMainSHA+`"}},
			  {"name": "feature/vote", "commit": {"sha": "`+featBranchSH+`"}},
			  {"name": "feature/sso-mapping", "commit": {"sha": "`+featBranchSH+`"}}
			]`)
		case r.URL.Path == "/repos/OpenSlides/openslides-go/branches":
			writeJSON(w, `[
			  {"name": "main", "commit": {"sha": "`+featMainSHA+`"}},
			  {"name": "feature/sso-mapping", "commit": {"sha": "`+featBranchSH+`"}}
			]`)
		case r.URL.Path == "/repos/OpenSlides/openslides-gone/branches":
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message": "Not Found"}`)
		case strings.Contains(r.URL.Path, "/compare/"):
			if strings.Contains(r.URL.Path, "sso-mapping") {
				writeJSON(w, `{"ahead_by": 0, "behind_by": 5}`)
			} else {
				writeJSON(w, `{"ahead_by": 1, "behind_by": 2}`)
			}
		case strings.Contains(r.URL.Path, "/commits/"):
			// Commit times unresolvable: the branches stay unclassified
			// (never stale) but the list must still work.
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message": "Not Found"}`)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	branches, err := eng.FeatureBranches(context.Background())
	if err != nil {
		t.Fatalf("FeatureBranches: %v", err)
	}
	// Sorted by name then repo; the unreachable repo is skipped.
	if len(branches) != 4 {
		t.Fatalf("got %d branches, want 4: %+v", len(branches), branches)
	}
	want := []FeatureBranch{
		{Repo: "openslides-client", Name: "feature/sso-mapping", Head: featBranchSH, Behind: 5},
		{Repo: "openslides-go", Name: "feature/sso-mapping", Head: featBranchSH, Behind: 5},
		{Repo: "OpenSlides", Name: "feature/vote", Head: featBranchSH, Ahead: 1, Behind: 2},
		{Repo: "openslides-client", Name: "feature/vote", Head: featBranchSH, Ahead: 1, Behind: 2},
	}
	for i, b := range branches {
		if b != want[i] {
			t.Errorf("branch %d = %+v, want %+v", i, b, want[i])
		}
	}
}

func TestUpdateFeatureBranchUpToDate(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, featHandler(t, featHandlerOpts{behind: 0, writeTracker: &writes}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/other", FeatureUpdateOptions{})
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
	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote", FeatureUpdateOptions{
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

// ---------------------------------------------------------------------------
// The update flow runs against local git fixtures: bare repos stand in for
// the org repo, the user's fork and the meta submodule, and a
// GIT_CONFIG_GLOBAL rewrites the configured ssh URLs onto them. The engine
// runs its real merge/push flow — no production code changed for
// testability.
// ---------------------------------------------------------------------------

// gitFixture is the local git world of the feature update tests.
type gitFixture struct {
	t    *testing.T
	root string
	org  string // bare repo standing in for OpenSlides/<repo>
	fork string // bare repo standing in for testuser/<repo>
	meta string // bare repo standing in for the meta submodule
}

func newGitFixture(t *testing.T, repo string) *gitFixture {
	t.Helper()
	root := t.TempDir()
	f := &gitFixture{
		t:    t,
		root: root,
		org:  filepath.Join(root, "org", repo+".git"),
		fork: filepath.Join(root, "fork", repo+".git"),
		meta: filepath.Join(root, "meta.git"),
	}
	f.initBare(f.org)
	f.initBare(f.fork)
	f.initBare(f.meta)

	// A commit identity for the fixture commits and the engine's git
	// subprocesses (they inherit the test environment), the URL rewrites
	// from the configured ssh URLs onto the bare repos, and the file
	// protocol allowance git >= 2.38 needs for local submodule clones.
	cfg := filepath.Join(root, "gitconfig")
	body := "[user]\n\tname = Fixture\n\temail = fixture@example.com\n" +
		"[protocol \"file\"]\n\tallow = always\n" +
		"[url \"" + f.org + "\"]\n\tinsteadOf = git@github.com:OpenSlides/" + repo + ".git\n" +
		"[url \"" + f.fork + "\"]\n\tinsteadOf = git@github.com:testuser/" + repo + ".git\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	return f
}

func (f *gitFixture) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.tryGit(dir, args...)
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", args, err, out)
	}
	return out
}

func (f *gitFixture) tryGit(dir string, args ...string) (string, error) {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// gitBare runs git against a bare repo (no worktree to check out).
func (f *gitFixture) gitBare(gitDir string, args ...string) string {
	return f.git(f.root, append([]string{"--git-dir", gitDir}, args...)...)
}

// bareRef returns the SHA ref points to; ok is false when it does not exist.
func (f *gitFixture) bareRef(gitDir, ref string) (sha string, ok bool) {
	out, err := f.tryGit(f.root, "--git-dir", gitDir, "rev-parse", "--verify", ref)
	if err != nil {
		return "", false
	}
	return out, true
}

func (f *gitFixture) initBare(path string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.git(f.root, "init", "--bare", "--initial-branch=main", path)
}

// clone clones url into a scratch worktree under the fixture root.
func (f *gitFixture) clone(url, name string) string {
	f.t.Helper()
	dir := filepath.Join(f.root, "work", name)
	f.git(f.root, "clone", url, dir)
	return dir
}

func (f *gitFixture) write(dir, name, content string) {
	f.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// commit stages everything in dir and commits it, returning the new head.
func (f *gitFixture) commit(dir, msg string) string {
	f.t.Helper()
	f.git(dir, "add", "-A")
	f.git(dir, "commit", "-m", msg)
	return f.git(dir, "rev-parse", "HEAD")
}

func (f *gitFixture) push(dir string, refs ...string) {
	f.t.Helper()
	f.git(dir, append([]string{"push", "origin"}, refs...)...)
}

// seedSimpleRepo builds the org fixture with a diverged main and
// feature/vote: the feature branch adds feature.txt, main adds main.txt —
// their merge is clean. It returns both branch heads.
func (f *gitFixture) seedSimpleRepo() (mainHead, featureHead string) {
	f.t.Helper()
	work := f.clone(f.org, "simple")
	f.write(work, "readme.txt", "base\n")
	f.commit(work, "base")
	f.git(work, "checkout", "-b", "feature/vote")
	f.write(work, "feature.txt", "feature side\n")
	featureHead = f.commit(work, "feature commit")
	f.git(work, "checkout", "main")
	f.write(work, "main.txt", "main side\n")
	mainHead = f.commit(work, "main commit")
	f.push(work, "main", "feature/vote")
	return mainHead, featureHead
}

// seedConflictingRepo builds the org fixture with a manual conflict: main
// and the feature branch change the same file differently.
func (f *gitFixture) seedConflictingRepo() (mainHead, featureHead string) {
	f.t.Helper()
	work := f.clone(f.org, "conflict")
	f.write(work, "readme.txt", "base\n")
	f.commit(work, "base")
	f.git(work, "checkout", "-b", "feature/vote")
	f.write(work, "readme.txt", "feature version\n")
	featureHead = f.commit(work, "feature changes readme")
	f.git(work, "checkout", "main")
	f.write(work, "readme.txt", "main version\n")
	mainHead = f.commit(work, "main changes readme")
	f.push(work, "main", "feature/vote")
	return mainHead, featureHead
}

// seedGoRepo builds the org openslides-go fixture: a go module whose
// generator writes gen.txt from the meta submodule, and a meta repo with a
// base commit plus two diverging children (the "main" and "feature" sides).
// main and feature/vote diverge by moving the meta gitlink to the
// respective child; main regenerates, the feature branch deliberately keeps
// a stale generated file — the trivial-conflict case of the feature update,
// which must keep the feature pin and regenerate from it. It returns the
// branch heads and the meta pins.
func (f *gitFixture) seedGoRepo() (mainHead, featureHead, mainPin, featurePin string) {
	f.t.Helper()

	// The meta repo: a base commit, then two diverging children.
	metaWork := f.clone(f.meta, "meta")
	f.write(metaWork, "VERSION", "0\n")
	base := f.commit(metaWork, "meta base")
	f.write(metaWork, "VERSION", "main\n")
	mainPin = f.commit(metaWork, "meta main side")
	f.git(metaWork, "checkout", "-b", "side", base)
	f.write(metaWork, "VERSION", "feature\n")
	featurePin = f.commit(metaWork, "meta feature side")
	f.push(metaWork, "main", "side")

	// The go module.
	goWork := f.clone(f.org, "go")
	f.write(goWork, "go.mod", "module fixture\n\ngo 1.24\n")
	f.write(goWork, "gen.go", "package fixture\n\n//go:generate sh -c \"{ echo '// Code generated. DO NOT EDIT.'; cat meta/VERSION; } > gen.txt\"\n")
	f.write(goWork, "gen.txt", "placeholder\n")
	f.commit(goWork, "go module")

	// The meta submodule at the base pin (submodule add checks out the
	// remote's default head, so the pin is set explicitly afterwards).
	f.git(goWork, "submodule", "add", f.meta, "meta")
	f.git(filepath.Join(goWork, "meta"), "checkout", base)
	f.git(goWork, "add", "meta")
	f.commit(goWork, "meta submodule at the base pin")

	// feature/vote: meta pin to the feature side, but the generated file
	// stays stale (its content does not match the pin) — the merge must
	// regenerate it from the pin instead of keeping the stale content.
	f.git(goWork, "checkout", "-b", "feature/vote")
	f.git(filepath.Join(goWork, "meta"), "checkout", featurePin)
	f.git(goWork, "add", "meta")
	f.write(goWork, "gen.txt", "// Code generated. DO NOT EDIT.\nSTALE\n")
	f.write(goWork, "feature.txt", "feature side\n")
	featureHead = f.commit(goWork, "feature: meta pin to the feature side")

	// main: meta pin to the main side, regenerate.
	f.git(goWork, "checkout", "main")
	f.git(filepath.Join(goWork, "meta"), "checkout", mainPin)
	f.git(goWork, "add", "meta")
	f.write(goWork, "main.txt", "main side\n")
	f.generate(goWork)
	mainHead = f.commit(goWork, "main: meta pin to the main side, regenerate")

	f.push(goWork, "main", "feature/vote")
	return mainHead, featureHead, mainPin, featurePin
}

// generate runs go generate ./... in dir (the fixture generator needs the
// go toolchain).
func (f *gitFixture) generate(dir string) {
	f.t.Helper()
	cmd := exec.Command("go", "generate", "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("go generate: %v\n%s", err, out)
	}
}

// flowHandlerOpts shapes the API mock of a full update run: the branch list
// of repo carries the fixture's real SHAs, behind drives the compare, and
// checkBody/existingPR shape the CI and PR answers.
type flowHandlerOpts struct {
	repo         string // the fixture repo, e.g. "OpenSlides" or "openslides-go"
	mainSHA      string
	branchSHA    string
	behind       int
	checkBody    string
	existingPR   bool
	writeTracker *[]string
	assignBody   *string // captures the body of the PR assignment PATCH
	// protectionBody is the branch protection answer of the feature
	// branch; empty serves a 404 (unreadable protection, every check
	// conservatively required).
	protectionBody string
}

func flowHandler(t *testing.T, o flowHandlerOpts) http.HandlerFunc {
	pulls := "/repos/OpenSlides/" + o.repo + "/pulls"
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/OpenSlides/"+o.repo+"/branches":
			writeJSON(w, `[
			  {"name": "main", "commit": {"sha": "`+o.mainSHA+`"}},
			  {"name": "feature/vote", "commit": {"sha": "`+o.branchSHA+`"}}
			]`)
		case strings.Contains(r.URL.Path, "/compare/"):
			writeJSON(w, `{"ahead_by": 1, "behind_by": `+itoa(o.behind)+`}`)
		case r.URL.Path == "/user":
			writeJSON(w, `{"login": "testuser"}`)
		case r.URL.Path == "/repos/testuser/"+o.repo && r.Method == http.MethodGet:
			// The fork exists.
			writeJSON(w, `{"name": "`+o.repo+`"}`)
		case r.URL.Path == pulls:
			if r.Method == http.MethodGet {
				if o.existingPR {
					writeJSON(w, `[
					  {"number": 7, "title": "Merge main into feature/vote",
					   "head": {"ref": "feature/vote", "sha": "`+o.branchSHA+`",
					            "user": {"login": "testuser"}},
					   "base": {"ref": "feature/vote"},
					   "user": {"login": "testuser"},
					   "html_url": "https://github.com/OpenSlides/`+o.repo+`/pull/7"}
					]`)
				} else {
					writeJSON(w, `[]`)
				}
				return
			}
			if o.writeTracker != nil {
				*o.writeTracker = append(*o.writeTracker, r.Method+" "+r.URL.Path)
			}
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, `{"number": 8, "title": "Merge main into feature/vote",
						  "head": {"ref": "feature/vote", "sha": "`+o.branchSHA+`",
			                       "user": {"login": "testuser"}},
						  "base": {"ref": "feature/vote"},
						  "user": {"login": "testuser"},
						  "html_url": "https://github.com/OpenSlides/`+o.repo+`/pull/8"}`)
		case r.URL.Path == "/repos/OpenSlides/"+o.repo+"/issues/8" && r.Method == http.MethodPatch:
			// The assignment of the freshly created PR.
			if o.assignBody != nil {
				body, _ := io.ReadAll(r.Body)
				*o.assignBody = string(body)
			}
			if o.writeTracker != nil {
				*o.writeTracker = append(*o.writeTracker, r.Method+" "+r.URL.Path)
			}
			writeJSON(w, `{"number": 8}`)
		case strings.Contains(r.URL.Path, "/check-runs"):
			body := o.checkBody
			if body == "" {
				body = `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "success"}]}`
			}
			writeJSON(w, body)
		case strings.Contains(r.URL.Path, "/protection"):
			if o.protectionBody == "" {
				w.WriteHeader(http.StatusNotFound)
				writeJSON(w, `{"message":"not found"}`)
				return
			}
			writeJSON(w, o.protectionBody)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestUpdateFeatureBranchLocalMerge(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	var writes []string
	var assignBody string
	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead,
		behind: 3, writeTracker: &writes, assignBody: &assignBody,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote",
		FeatureUpdateOptions{PollEvery: time.Millisecond})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if !res.OK {
		t.Fatalf("res = %+v", res)
	}
	if res.MergeSHA == "" || res.MergeSHA == featureHead {
		t.Errorf("MergeSHA = %q, want a new merge commit", res.MergeSHA)
	}
	// The merge commit joins both heads and carries the configured message.
	fields := strings.Fields(f.gitBare(f.org, "rev-list", "--parents", "-n", "1", res.MergeSHA))
	if len(fields) != 3 {
		t.Fatalf("merge commit has %d parent(s), want 2", len(fields)-1)
	}
	if fields[1] != featureHead || fields[2] != mainHead {
		t.Errorf("parents = %v, want [%s %s]", fields[1:], featureHead, mainHead)
	}
	if msg := f.gitBare(f.org, "log", "-1", "--format=%s", res.MergeSHA); msg != "Merge main into feature/vote" {
		t.Errorf("merge commit message = %q", msg)
	}
	// The org feature branch advanced to the merge commit ...
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != res.MergeSHA {
		t.Errorf("org feature/vote = %q (%v), want %q", sha, ok, res.MergeSHA)
	}
	// ... and so did the scratch fork branch.
	if sha, ok := f.bareRef(f.fork, "refs/heads/feature/vote"); !ok || sha != res.MergeSHA {
		t.Errorf("fork feature/vote = %q (%v), want %q", sha, ok, res.MergeSHA)
	}
	if res.PRURL != "https://github.com/OpenSlides/OpenSlides/pull/8" {
		t.Errorf("PRURL = %q", res.PRURL)
	}
	// The PR is opened and assigned to the current user — nothing else
	// is written to the API.
	if len(writes) != 2 || writes[0] != "POST /repos/OpenSlides/OpenSlides/pulls" ||
		writes[1] != "PATCH /repos/OpenSlides/OpenSlides/issues/8" {
		t.Errorf("writes = %v, want the PR creation and its assignment", writes)
	}
	if !strings.Contains(assignBody, `"assignees":["testuser"]`) {
		t.Errorf("assign body = %q, want it to assign testuser", assignBody)
	}
}

func TestUpdateFeatureBranchRequiredCheckFailureBlocks(t *testing.T) {
	// The branch protection requires "ci / test"; it fails, so the update
	// stops before the push even though the merge itself succeeded.
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	var writes []string
	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead,
		behind: 3, writeTracker: &writes,
		checkBody: `{"check_runs": [
		  {"name": "ci / test", "status": "completed", "conclusion": "failure"},
		  {"name": "lint / extra", "status": "completed", "conclusion": "success"}
		]}`,
		protectionBody: `{"required_status_checks": {"contexts": ["ci / test"]}}`,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote",
		FeatureUpdateOptions{PollEvery: time.Millisecond})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK {
		t.Fatalf("res = %+v, want the failed required check to block", res)
	}
	if res.Stage != "checks" {
		t.Errorf("stage = %q, want %q", res.Stage, "checks")
	}
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != featureHead {
		t.Errorf("org feature/vote = %q (%v), want it untouched at %q", sha, ok, featureHead)
	}
}

func TestUpdateFeatureBranchOptionalCheckFailureStillPushes(t *testing.T) {
	// The required check passes; only a non-required one fails. That must
	// not block: the org branch advances to the merge commit.
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead,
		behind: 3,
		checkBody: `{"check_runs": [
		  {"name": "ci / test", "status": "completed", "conclusion": "success"},
		  {"name": "lint / extra", "status": "completed", "conclusion": "failure"}
		]}`,
		protectionBody: `{"required_status_checks": {"contexts": ["ci / test"]}}`,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote",
		FeatureUpdateOptions{PollEvery: time.Millisecond})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if !res.OK {
		t.Fatalf("res = %+v, want an optional failure to not block", res)
	}
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != res.MergeSHA {
		t.Errorf("org feature/vote = %q (%v), want %q", sha, ok, res.MergeSHA)
	}
}

func TestUpdateFeatureBranchAutoResolvesSubmoduleAndGenerated(t *testing.T) {
	// The real conflict of openslides-go: main and the feature branch moved
	// the meta gitlink to diverging commits and both carry a gen.txt. The
	// update keeps the feature-side pin, regenerates gen.txt from it (the
	// feature-side file is stale on purpose) and pushes.
	f := newGitFixture(t, "openslides-go")
	mainHead, featureHead, _, featurePin := f.seedGoRepo()

	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "openslides-go", mainSHA: mainHead, branchSHA: featureHead, behind: 4,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "openslides-go", "feature/vote",
		FeatureUpdateOptions{PollEvery: time.Millisecond})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if !res.OK {
		t.Fatalf("res = %+v (message %q)", res, res.Message)
	}
	if len(res.Conflicts) != 0 {
		t.Errorf("Conflicts = %v, want none (all resolved)", res.Conflicts)
	}

	// The meta gitlink kept the feature-side pin (pin alignment is the
	// sync's job, not the feature update's).
	gitlink := f.gitBare(f.org, "ls-tree", res.MergeSHA, "meta")
	if !strings.Contains(gitlink, "160000 commit "+featurePin) {
		t.Errorf("meta gitlink = %q, want the feature pin %s", gitlink, featurePin)
	}
	// The generated file was regenerated from that pin: the stale feature
	// content is gone, the main-side content did not win.
	gen := f.gitBare(f.org, "show", res.MergeSHA+":gen.txt")
	if !strings.Contains(gen, "feature") || strings.Contains(gen, "STALE") || strings.Contains(gen, "main") {
		t.Errorf("gen.txt = %q, want it regenerated from the feature pin", gen)
	}
	// The org feature branch advanced to the merge commit.
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != res.MergeSHA {
		t.Errorf("org feature/vote = %q (%v), want %q", sha, ok, res.MergeSHA)
	}
}

func TestUpdateFeatureBranchManualConflict(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedConflictingRepo()

	var writes []string
	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead,
		behind: 2, writeTracker: &writes,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote", FeatureUpdateOptions{})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK || res.Stage != "merge" {
		t.Errorf("res = %+v, want a stopped merge", res)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != "readme.txt" {
		t.Errorf("Conflicts = %v, want [readme.txt]", res.Conflicts)
	}
	if !strings.Contains(res.Message, "readme.txt") {
		t.Errorf("Message = %q, want the conflicting path", res.Message)
	}
	// The merge aborted before anything was written: the org branch stays
	// put and the fork was never touched.
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != featureHead {
		t.Errorf("org feature/vote = %q (%v), want it unchanged at %q", sha, ok, featureHead)
	}
	if _, ok := f.bareRef(f.fork, "refs/heads/feature/vote"); ok {
		t.Error("the fork branch was created although the merge conflicted")
	}
	if len(writes) != 0 {
		t.Errorf("API writes = %v, want none", writes)
	}
}

func TestUpdateFeatureBranchPushDeclined(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead, behind: 3,
	}))

	confirmedSHA := ""
	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(repo, branch, sha string) bool {
			confirmedSHA = sha
			return false
		},
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK || res.Stage != "confirm" || res.Message != "push declined" {
		t.Errorf("res = %+v", res)
	}
	if confirmedSHA == "" || confirmedSHA == featureHead {
		t.Errorf("confirmation asked for %q, want the merge commit", confirmedSHA)
	}
	if res.PRURL == "" {
		t.Error("PRURL empty although the PR was opened")
	}
	// The fork holds the merge (scratch space), the org branch does not move.
	if sha, ok := f.bareRef(f.fork, "refs/heads/feature/vote"); !ok || sha != confirmedSHA {
		t.Errorf("fork feature/vote = %q (%v), want %q", sha, ok, confirmedSHA)
	}
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != featureHead {
		t.Errorf("org feature/vote = %q (%v), want it unchanged at %q", sha, ok, featureHead)
	}
}

func TestUpdateFeatureBranchReusesOpenPR(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	var writes []string
	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead,
		behind: 3, existingPR: true, writeTracker: &writes,
	}))

	asked := false
	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(repo, branch, sha string) bool {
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
		if strings.HasPrefix(w, "POST") && strings.Contains(w, "/pulls") {
			t.Error("a second PR was created although one is open")
		}
	}
}

func TestUpdateFeatureBranchCIFailure(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead, behind: 3,
		checkBody: `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "failure"}]}`,
	}))

	asked := false
	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote", FeatureUpdateOptions{
		PollEvery: time.Millisecond,
		ConfirmPush: func(repo, branch, sha string) bool {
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
	if sha, ok := f.bareRef(f.org, "refs/heads/feature/vote"); !ok || sha != featureHead {
		t.Errorf("org feature/vote = %q (%v), want it unchanged at %q", sha, ok, featureHead)
	}
}

func TestUpdateFeatureBranchCITimeout(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	mainHead, featureHead := f.seedSimpleRepo()

	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: mainHead, branchSHA: featureHead, behind: 3,
		checkBody: `{"check_runs": [{"name": "test", "status": "in_progress"}]}`,
	}))

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/vote", FeatureUpdateOptions{
		PollEvery:   time.Millisecond,
		WaitTimeout: 20 * time.Millisecond,
		ConfirmPush: func(repo, branch, sha string) bool { return true },
	})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if res.OK || res.Stage != "checks" || !strings.Contains(res.Message, "no green CI") {
		t.Errorf("res = %+v", res)
	}
}

func TestUpdateFeatureBranchSameSHAAsMainIsUpToDate(t *testing.T) {
	var writes []string
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		switch {
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/branches":
			writeJSON(w, `[
			  {"name": "main", "commit": {"sha": "`+featMainSHA+`"}},
			  {"name": "feature/fresh", "commit": {"sha": "`+featMainSHA+`"}}
			]`)
		case strings.Contains(r.URL.Path, "/compare/"):
			writeJSON(w, `{"ahead_by": 0, "behind_by": 0}`)
		default:
			t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	res, err := eng.UpdateFeatureBranch(context.Background(), "OpenSlides", "feature/fresh", FeatureUpdateOptions{})
	if err != nil {
		t.Fatalf("UpdateFeatureBranch: %v", err)
	}
	if !res.OK || !strings.Contains(res.Message, "already contains") {
		t.Errorf("res = %+v, want already contains main", res)
	}
	if len(writes) != 0 {
		t.Errorf("unexpected writes: %v", writes)
	}
}

func TestCheckoutOursOrRemoveDeletedGeneratedFile(t *testing.T) {
	f := newGitFixture(t, "OpenSlides")
	work := f.clone(f.org, "delgen")
	f.write(work, "gen.go", "// Code generated. DO NOT EDIT.\nv0\n")
	f.commit(work, "base")

	f.git(work, "checkout", "-b", "feature/del")
	f.git(work, "rm", "gen.go")
	f.commit(work, "feature deletes generated file")

	f.git(work, "checkout", "main")
	f.write(work, "gen.go", "// Code generated. DO NOT EDIT.\nv1\n")
	f.commit(work, "main updates generated file")
	f.push(work, "main", "feature/del")

	eng := newTestEngine(t, flowHandler(t, flowHandlerOpts{
		repo: "OpenSlides", mainSHA: featMainSHA, branchSHA: featBranchSH, behind: 1,
	}))
	// Verify mergeMainLocally succeeds without crashing on checkout --ours of a deleted generated file.
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "OpenSlides")
	sha, conflicts, err := eng.mergeMainLocally(context.Background(), "OpenSlides", "feature/del", dir, FeatureUpdateOptions{}, func(string, ...any) {})
	if err != nil {
		t.Fatalf("mergeMainLocally: %v", err)
	}
	if len(conflicts) != 0 || sha == "" {
		t.Fatalf("sha=%q conflicts=%v", sha, conflicts)
	}
}
