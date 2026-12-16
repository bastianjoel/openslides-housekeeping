package ghserv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/OpenSlides/openslides-housekeeping/internal/cache"
	"github.com/OpenSlides/openslides-housekeeping/internal/config"
)

// newTestService builds a Service whose API client talks to handler. The
// handler sees request paths without the /api/v3 prefix the go-github
// client adds. The transport is observed, so tests can install a request
// observer.
func newTestService(t *testing.T, handler http.HandlerFunc) *Service {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v3")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	obs := &observedTransport{base: http.DefaultTransport}
	client, err := github.NewClient(
		github.WithAuthToken("t"),
		github.WithEnterpriseURLs(srv.URL+"/", srv.URL+"/"),
		github.WithTransport(obs),
	)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{
		client:          client,
		cfg:             config.Default(),
		cache:           cache.New("", false),
		repoMethods:     map[string]mergeMethods{},
		branchCache:     map[string]cachedBranches{},
		protectionCache: map[string]cachedProtection{},
	}
	obs.svc = s
	return s
}

func TestUserLogin(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"login": "testuser"}`))
	})

	login, err := s.UserLogin(context.Background())
	if err != nil {
		t.Fatalf("UserLogin: %v", err)
	}
	if login != "testuser" {
		t.Errorf("login = %q, want testuser", login)
	}
	// Second call is served from the in-process cache.
	if login, err = s.UserLogin(context.Background()); err != nil || login != "testuser" {
		t.Errorf("cached UserLogin = %q, %v", login, err)
	}
}

func TestEnsureForkCreatesAndWaits(t *testing.T) {
	var forks atomic.Int32
	var gets atomic.Int32
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login": "testuser"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/OpenSlides/openslides-go/forks":
			forks.Add(1)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/testuser/openslides-go":
			// The fork appears on the second poll.
			if gets.Add(1) >= 2 {
				_, _ = w.Write([]byte(`{"name": "openslides-go"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	var notes []string
	login, err := s.EnsureFork(context.Background(), "openslides-go", func(format string, args ...any) {
		notes = append(notes, format)
	})
	if err != nil {
		t.Fatalf("EnsureFork: %v", err)
	}
	if login != "testuser" {
		t.Errorf("login = %q, want testuser", login)
	}
	if got := forks.Load(); got != 1 {
		t.Errorf("CreateFork called %d times, want 1", got)
	}
	if len(notes) == 0 {
		t.Error("no progress notes reported")
	}
}

func TestEnsureForkReusesExisting(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"login": "testuser"}`))
		case "/repos/testuser/openslides-go":
			_, _ = w.Write([]byte(`{"name": "openslides-go"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	login, err := s.EnsureFork(context.Background(), "openslides-go", nil)
	if err != nil {
		t.Fatalf("EnsureFork: %v", err)
	}
	if login != "testuser" {
		t.Errorf("login = %q, want testuser", login)
	}
}

func TestFindOpenPRByHeadOwnerFilter(t *testing.T) {
	s := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/repos/OpenSlides/openslides-client/pulls" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[
			{"number": 1, "title": "bot update", "state": "open",
			 "head": {"ref": "dep/update-meta-main", "sha": "a", "repo": {"name": "openslides-client", "owner": {"login": "openslides-automation"}}},
			 "base": {"ref": "main"}, "user": {"login": "openslides-automation[bot]", "type": "Bot"}},
			{"number": 2, "title": "fork update", "state": "open",
			 "head": {"ref": "dep/update-meta-main", "sha": "b", "repo": {"name": "openslides-client", "owner": {"login": "testuser"}}},
			 "base": {"ref": "main"}, "user": {"login": "testuser"}}
		]`))
	})

	ctx := context.Background()
	pr, err := s.FindOpenPRByHead(ctx, "openslides-client", "dep/update-meta-main", "testuser")
	if err != nil {
		t.Fatalf("FindOpenPRByHead: %v", err)
	}
	if pr == nil || pr.Number != 2 {
		t.Fatalf("fork-restricted lookup = %+v, want PR 2", pr)
	}

	// Any-owner matching still finds the bot PR first.
	pr, err = s.FindOpenPRByHead(ctx, "openslides-client", "dep/update-meta-main", "")
	if err != nil {
		t.Fatalf("FindOpenPRByHead: %v", err)
	}
	if pr == nil || pr.Number != 1 || pr.HeadOwner != "openslides-automation" {
		t.Fatalf("any-owner lookup = %+v, want PR 1 from the bot", pr)
	}
}

func TestUserLoginCacheIsolatedByToken(t *testing.T) {
	dir := t.TempDir()
	serveUser := func(login string) *Service {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v3")
			if r.URL.Path != "/user" {
				t.Errorf("unexpected path %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"login": "` + login + `"}`))
		}))
		t.Cleanup(srv.Close)

		client, err := github.NewClient(github.WithEnterpriseURLs(srv.URL+"/", srv.URL+"/"))
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		return &Service{
			client:          client,
			cfg:             cfg,
			token:           "token-" + login,
			cache:           cache.New(dir, true),
			repoMethods:     map[string]mergeMethods{},
			branchCache:     map[string]cachedBranches{},
			protectionCache: map[string]cachedProtection{},
			gates:           map[string]*gate{},
		}
	}

	sAlice := serveUser("alice")
	if got, err := sAlice.UserLogin(context.Background()); err != nil || got != "alice" {
		t.Fatalf("alice UserLogin = %q, %v", got, err)
	}

	// Different token sharing the same disk cache dir must NOT get "alice".
	sBob := serveUser("bob")
	if got, err := sBob.UserLogin(context.Background()); err != nil || got != "bob" {
		t.Fatalf("bob UserLogin = %q, %v (leaked stale token cache)", got, err)
	}
}
