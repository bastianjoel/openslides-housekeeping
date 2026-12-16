// Package ghserv wraps the GitHub API access (go-github) used by the
// housekeeping tool.
package ghserv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/OpenSlides/openslides-housekeeping/internal/cache"
	"github.com/OpenSlides/openslides-housekeeping/internal/config"
)

// Service bundles the GitHub API client with the tool configuration.
type Service struct {
	client *github.Client
	cfg    *config.Config
	token  string
	cache  *cache.Store

	// mu guards the in-process caches: the TUI checks branches and PRs
	// from several goroutines at once.
	mu              sync.Mutex
	repoMethods     map[string]mergeMethods
	branchCache     map[string]cachedBranches
	protectionCache map[string]cachedProtection
	userLogin       string

	// gatesMu guards gates, which serialize the fresh fetches of one cache
	// key so concurrent reports of a sweep do not duplicate them.
	gatesMu sync.Mutex
	gates   map[string]*gate

	// obsMu guards the request observer (TUI activity log) and nextRequestID
	// numbers the observed requests.
	obsMu         sync.Mutex
	observerFn    func(RequestEvent)
	nextRequestID atomic.Uint64
}

// cachedBranches is the in-process mirror of the branch cache with its
// fill time, so repeated lookups in one run do not hit the disk either.
type cachedBranches struct {
	refs []branchRef
	at   time.Time
}

// branchRef is a branch name with the commit it points to.
type branchRef struct {
	Name string
	SHA  string
}

type mergeMethods struct {
	squash bool
	merge  bool
	rebase bool
}

// New creates a new Service. If cfg.Token is empty it tries to pick up a
// token from the gh CLI (gh auth token).
func New(ctx context.Context, cfg *config.Config) (*Service, error) {
	token := cfg.Token
	if token == "" {
		t, err := ghAuthToken(ctx)
		if err == nil {
			token = t
		}
	}

	var opts []github.ClientOptionsFunc
	// The observed transport reports every request to the service's
	// observer; svc is set once the Service exists (requests only flow
	// after that).
	obs := &observedTransport{base: http.DefaultTransport}
	opts = append(opts, github.WithTransport(obs))
	if token != "" {
		opts = append(opts, github.WithAuthToken(token))
	}
	opts = append(opts, github.WithUserAgent("openslides-housekeeping"))
	client, err := github.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("create github client: %w", err)
	}
	obs.svc = &Service{
		client:          client,
		cfg:             cfg,
		token:           token,
		cache:           cache.New(cfg.CacheDir, !cfg.NoCache),
		repoMethods:     map[string]mergeMethods{},
		branchCache:     map[string]cachedBranches{},
		protectionCache: map[string]cachedProtection{},
		gates:           map[string]*gate{},
	}
	return obs.svc, nil
}

// NewWithClient creates a Service around a preconfigured go-github client
// (used by tests and custom transports). The API token is unknown, so
// Authenticated reports false. The client's transport cannot be observed
// here, so no request events are reported.
func NewWithClient(cfg *config.Config, client *github.Client) *Service {
	return &Service{
		client:          client,
		cfg:             cfg,
		cache:           cache.New(cfg.CacheDir, !cfg.NoCache),
		repoMethods:     map[string]mergeMethods{},
		branchCache:     map[string]cachedBranches{},
		protectionCache: map[string]cachedProtection{},
		gates:           map[string]*gate{},
	}
}

// Cache returns the on-disk response cache of the service.
func (s *Service) Cache() *cache.Store { return s.cache }

// Authenticated reports whether a token is in use.
func (s *Service) Authenticated() bool {
	return s.token != ""
}

// UserLogin returns the login of the authenticated user (cached). Fork
// based update PRs need it to find and create the user's forks. Disk cache
// entries are keyed by a fingerprint of the token so switching tokens never
// serves a stale login.
func (s *Service) UserLogin(ctx context.Context) (string, error) {
	s.mu.Lock()
	cached := s.userLogin
	s.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	key := ""
	if s.token != "" {
		key = s.userCacheKey()
		if data, ok := s.cache.Get(key, contentTTL); ok && len(data) > 0 {
			login := string(data)
			s.mu.Lock()
			s.userLogin = login
			s.mu.Unlock()
			return login, nil
		}
	}
	user, _, err := s.client.Users.Get(ctx, "")
	if err != nil {
		return "", handleResponse(err, "get authenticated user")
	}
	login := user.GetLogin()
	s.mu.Lock()
	s.userLogin = login
	s.mu.Unlock()
	if login != "" && key != "" {
		s.cache.Put(key, []byte(login))
	}
	return login, nil
}

func (s *Service) userCacheKey() string {
	sum := sha256.Sum256([]byte(s.token))
	return "user:login:" + hex.EncodeToString(sum[:8])
}

// Cfg returns the configuration.
func (s *Service) Cfg() *config.Config { return s.cfg }

// Client exposes the raw go-github client for special cases.
func (s *Service) Client() *github.Client { return s.client }

func ghAuthToken(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

var (
	// ErrNotFound is returned when a resource does not exist (e.g. a branch).
	ErrNotFound = errors.New("not found")
	// ErrRateLimited is returned when the API rate limit is exhausted.
	ErrRateLimited = errors.New("rate limited")
)

// handleResponse converts GitHub errors into useful Go errors.
func handleResponse(err error, action string) error {
	if err == nil {
		return nil
	}
	if isHTTPStatus(err, http.StatusNotFound) {
		return fmt.Errorf("%s: %w", action, ErrNotFound)
	}
	if _, ok := errors.AsType[*github.RateLimitError](err); ok {
		return fmt.Errorf("%s: %w", action, ErrRateLimited)
	}
	return fmt.Errorf("%s: %w", action, err)
}

func isHTTPStatus(err error, codes ...int) bool {
	errResp, ok := errors.AsType[*github.ErrorResponse](err)
	return ok && errResp.Response != nil && slices.Contains(codes, errResp.Response.StatusCode)
}

func paginate[T any](action string, fetch func(page int) ([]T, *github.Response, error)) ([]T, error) {
	var out []T
	for page := 1; ; {
		items, resp, err := fetch(page)
		if err != nil {
			return nil, handleResponse(err, action)
		}
		out = append(out, items...)
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		page = resp.NextPage
	}
}
