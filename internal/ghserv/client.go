// Package ghserv wraps the GitHub API access (go-github) used by the
// housekeeping tool.
package ghserv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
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

	repoMethods map[string]mergeMethods
	branchCache map[string]cachedBranches
	userLogin   string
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
	if token != "" {
		opts = append(opts, github.WithAuthToken(token))
	}
	opts = append(opts, github.WithUserAgent("openslides-housekeeping"))
	client, err := github.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("create github client: %w", err)
	}
	return &Service{
		client:      client,
		cfg:         cfg,
		token:       token,
		cache:       cache.New(cfg.CacheDir, !cfg.NoCache),
		repoMethods: map[string]mergeMethods{},
		branchCache: map[string]cachedBranches{},
	}, nil
}

// NewWithClient creates a Service around a preconfigured go-github client
// (used by tests and custom transports). The API token is unknown, so
// Authenticated reports false.
func NewWithClient(cfg *config.Config, client *github.Client) *Service {
	return &Service{
		client:      client,
		cfg:         cfg,
		cache:       cache.New(cfg.CacheDir, !cfg.NoCache),
		repoMethods: map[string]mergeMethods{},
		branchCache: map[string]cachedBranches{},
	}
}

// Cache returns the on-disk response cache of the service.
func (s *Service) Cache() *cache.Store { return s.cache }

// Authenticated reports whether a token is in use.
func (s *Service) Authenticated() bool {
	return s.token != ""
}

// UserLogin returns the login of the authenticated user (cached). Fork
// based update PRs need it to find and create the user's forks.
func (s *Service) UserLogin(ctx context.Context) (string, error) {
	if s.userLogin != "" {
		return s.userLogin, nil
	}
	key := "user:login"
	if data, ok := s.cache.Get(key, contentTTL); ok && len(data) > 0 {
		s.userLogin = string(data)
		return s.userLogin, nil
	}
	user, resp, err := s.client.Users.Get(ctx, "")
	if err != nil {
		return "", handleResponse(resp, err, "get authenticated user")
	}
	s.userLogin = user.GetLogin()
	if s.userLogin != "" {
		s.cache.Put(key, []byte(s.userLogin))
	}
	return s.userLogin, nil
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
func handleResponse(resp *github.Response, err error, action string) error {
	if err == nil {
		return nil
	}
	var errResp *github.ErrorResponse
	if errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s: %w", action, ErrNotFound)
	}
	var rateErr *github.RateLimitError
	if errors.As(err, &rateErr) {
		return fmt.Errorf("%s: %w", action, ErrRateLimited)
	}
	return fmt.Errorf("%s: %w", action, err)
}
