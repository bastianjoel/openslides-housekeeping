package ghserv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/OpenSlides/openslides-housekeeping/internal/cache"
	"github.com/OpenSlides/openslides-housekeeping/internal/config"
)

// newCachedTestService builds a Service whose API client talks to handler
// and whose on-disk cache is enabled, rooted at dir. Two services sharing
// one dir observe the persisted cache layer, like two tool runs would.
func newCachedTestService(t *testing.T, dir string, handler http.HandlerFunc) *Service {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v3")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	client, err := github.NewClient(github.WithEnterpriseURLs(srv.URL+"/", srv.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}
	return &Service{
		client:          client,
		cfg:             config.Default(),
		cache:           cache.New(dir, true),
		repoMethods:     map[string]mergeMethods{},
		branchCache:     map[string]cachedBranches{},
		protectionCache: map[string]cachedProtection{},
		gates:           map[string]*gate{},
	}
}

// TestFreshCtxBypassesBranchCache guards the stale-report regression: a
// branch that moved after the cache was filled must be seen by an explicit
// recheck (FreshCtx), while background reads stay on the cache.
func TestFreshCtxBypassesBranchCache(t *testing.T) {
	const head = "11c5c3316410aabbccddeeff0011223344556677"
	var hits atomic.Int32
	dir := t.TempDir()
	s := newCachedTestService(t, dir, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/OpenSlides/openslides-cli/branches" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name": "feature/vote", "commit": {"sha": "` + head + `"}}]`))
	})

	ctx := context.Background()
	// The first read goes to the API and fills both cache layers.
	if sha, err := s.BranchHead(ctx, "openslides-cli", "feature/vote"); err != nil || sha != head {
		t.Fatalf("BranchHead = %q, %v", sha, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("branch list fetched %d times, want 1", hits.Load())
	}

	// Normal reads are served from the cache.
	if _, err := s.BranchHead(ctx, "openslides-cli", "feature/vote"); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("cached BranchHead hit the API (%d fetches)", hits.Load())
	}

	// A fresh read bypasses the cache and refreshes it …
	if sha, err := s.BranchHead(FreshCtx(ctx), "openslides-cli", "feature/vote"); err != nil || sha != head {
		t.Fatalf("fresh BranchHead = %q, %v", sha, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("fresh BranchHead did not reach the API (%d fetches)", hits.Load())
	}

	// … so normal readers see the refreshed state without another fetch.
	if _, err := s.BranchHead(ctx, "openslides-cli", "feature/vote"); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("BranchHead after refresh hit the API (%d fetches)", hits.Load())
	}

	// A new service sharing the cache dir reads the refreshed entry from
	// disk: the fresh fetch rewrote the on-disk cache too.
	s2 := newCachedTestService(t, dir, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected API call %s; the disk cache should serve it", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
	if sha, err := s2.BranchHead(ctx, "openslides-cli", "feature/vote"); err != nil || sha != head {
		t.Fatalf("BranchHead from the shared disk cache = %q, %v", sha, err)
	}
}

// TestFreshCtxKeepsImmutableTreeCache pins the other half of the contract:
// content addressed by a full commit SHA is immutable and stays cached even
// under FreshCtx; trees at mutable branch refs are refetched.
func TestFreshCtxKeepsImmutableTreeCache(t *testing.T) {
	const sha = "11c5c3316410aabbccddeeff0011223344556677"
	var shaHits, refHits atomic.Int32
	s := newCachedTestService(t, t.TempDir(), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/OpenSlides/openslides-cli/git/trees/" + sha:
			shaHits.Add(1)
			_, _ = w.Write([]byte(`{"sha": "` + sha + `", "truncated": false, "tree": []}`))
		case "/repos/OpenSlides/openslides-cli/git/trees/feature/vote":
			refHits.Add(1)
			_, _ = w.Write([]byte(`{"sha": "` + sha + `", "truncated": false, "tree": []}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	ctx := context.Background()
	if _, err := s.Tree(ctx, "openslides-cli", sha); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tree(ctx, "openslides-cli", sha); err != nil {
		t.Fatal(err)
	}
	if shaHits.Load() != 1 {
		t.Fatalf("SHA tree fetched %d times, want 1", shaHits.Load())
	}

	// A fresh read still serves the immutable SHA tree from the cache …
	if _, err := s.Tree(FreshCtx(ctx), "openslides-cli", sha); err != nil {
		t.Fatal(err)
	}
	if shaHits.Load() != 1 {
		t.Fatalf("fresh SHA Tree refetched (%d fetches)", shaHits.Load())
	}

	// … but bypasses the cache for the mutable branch ref.
	if _, err := s.Tree(FreshCtx(ctx), "openslides-cli", "feature/vote"); err != nil {
		t.Fatal(err)
	}
	if refHits.Load() != 1 {
		t.Fatalf("branch tree fetched %d times, want 1", refHits.Load())
	}
}

// TestFreshSweepSharesConcurrentFetches pins the burst behaviour of a fresh
// sweep (check all branches): concurrent readers of one fresh context fetch
// each mutable response once, while a later fresh context starts a new
// sweep and reads the API again, so an explicit recheck stays immediate.
func TestFreshSweepSharesConcurrentFetches(t *testing.T) {
	const head = "11c5c3316410aabbccddeeff0011223344556677"
	var branchHits, treeHits atomic.Int32
	s := newCachedTestService(t, t.TempDir(), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/OpenSlides/openslides-cli/branches":
			branchHits.Add(1)
			_, _ = w.Write([]byte(`[{"name": "feature/vote", "commit": {"sha": "` + head + `"}}]`))
		case "/repos/OpenSlides/openslides-cli/git/trees/feature/vote":
			treeHits.Add(1)
			_, _ = w.Write([]byte(`{"sha": "` + head + `", "truncated": false, "tree": []}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// One sweep, eight concurrent readers: a single fetch per resource …
	sweep := FreshCtx(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if sha, err := s.BranchHead(sweep, "openslides-cli", "feature/vote"); err != nil || sha != head {
				t.Errorf("BranchHead = %q, %v", sha, err)
			}
			if _, err := s.Tree(sweep, "openslides-cli", "feature/vote"); err != nil {
				t.Errorf("Tree: %v", err)
			}
		}()
	}
	wg.Wait()
	if branchHits.Load() != 1 {
		t.Errorf("sweep fetched the branch list %d times, want 1", branchHits.Load())
	}
	if treeHits.Load() != 1 {
		t.Errorf("sweep fetched the branch tree %d times, want 1", treeHits.Load())
	}

	// … while the next sweep is immediate again.
	if _, err := s.BranchHead(FreshCtx(context.Background()), "openslides-cli", "feature/vote"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tree(FreshCtx(context.Background()), "openslides-cli", "feature/vote"); err != nil {
		t.Fatal(err)
	}
	if branchHits.Load() != 2 {
		t.Errorf("branch list fetched %d times after the new sweep, want 2", branchHits.Load())
	}
	if treeHits.Load() != 2 {
		t.Errorf("branch tree fetched %d times after the new sweep, want 2", treeHits.Load())
	}
}

func TestFreshCtxRefreshesProtectionCache(t *testing.T) {
	var protHits atomic.Int32
	s := newCachedTestService(t, t.TempDir(), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs": [{"name": "ci", "status": "completed", "conclusion": "success"}]}`))
		case strings.Contains(r.URL.Path, "/protection"):
			protHits.Add(1)
			_, _ = w.Write([]byte(`{"required_status_checks": {"contexts": ["ci"]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	ctx := context.Background()
	if _, err := s.CheckSummaryFor(ctx, "openslides-go", "sha1", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckSummaryFor(ctx, "openslides-go", "sha1", "main"); err != nil {
		t.Fatal(err)
	}
	if protHits.Load() != 1 {
		t.Fatalf("cached protection hits = %d, want 1", protHits.Load())
	}

	if _, err := s.CheckSummaryFor(FreshCtx(ctx), "openslides-go", "sha1", "main"); err != nil {
		t.Fatal(err)
	}
	if protHits.Load() != 2 {
		t.Fatalf("FreshCtx did not refresh protection (hits = %d, want 2)", protHits.Load())
	}
}
