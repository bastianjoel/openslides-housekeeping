// Package config holds the global configuration of the housekeeping tool.
package config

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config describes everything the tool needs to know about the OpenSlides
// setup: which org/repo to look at, which branches to cover, how bot PRs are
// recognized and how updates should be pushed.
type Config struct {
	// Org is the GitHub organization, e.g. OpenSlides.
	Org string
	// MainRepo is the aggregation repo containing all service submodules.
	MainRepo string
	// BranchPatterns selects the branches of the main repo to cover. A
	// pattern matches a branch if it equals the pattern or starts with
	// "<pattern>/". The special pattern "all" matches every branch.
	BranchPatterns []string
	// GoRepo is the openslides-go repository (without org).
	GoRepo string
	// MetaRepo is the openslides-meta repository (without org).
	MetaRepo string
	// GoModule is the go module path of openslides-go.
	GoModule string
	// GoSubmodulePath is the path of the openslides-go submodule inside the
	// main repo.
	GoSubmodulePath string
	// GoGenerateRepos lists the service repos whose dep/update-go PRs run
	// go generate after the pin update (the setup-action matrix of the
	// openslides-go automation). Meta update PRs run it in the go repo
	// itself, where the generators read the meta submodule.
	GoGenerateRepos []string
	// MetaSubmodulePath is the path of the openslides-meta submodule inside
	// the go services / backend / client.
	MetaSubmodulePath string
	// BotLogins lists GitHub logins whose PRs count as bot update PRs.
	BotLogins []string
	// HeadPrefixes lists head-branch prefixes of bot update PRs.
	HeadPrefixes []string
	// TitleHints lists title substrings of bot update PRs.
	TitleHints []string
	// RemoteScheme is "ssh" or "https"; decides how repos are cloned/pushed.
	RemoteScheme string
	// ForkPRs makes update PRs run from a fork of the target repo under the
	// authenticated user's account: the update branch is pushed to the fork
	// and the PR is opened as fork:branch -> org:branch. When false, the
	// branch is pushed to the upstream repo directly (requires push access).
	ForkPRs bool
	// MergeMethod is preferred: "squash", "rebase" or "merge".
	MergeMethod string
	// StaleAfter is how long a branch may live without new commits before
	// the Pins pane lists it under "stale" and the Feature Update pane
	// hides it behind the stale toggle (s).
	StaleAfter time.Duration
	// FeaturePrefix selects the feature branches the Feature Update pane
	// works on, in the main repo and its submodule repos: branches with
	// this prefix are listed (tagged with their repo) and can be updated
	// to the current main.
	FeaturePrefix string
	// FeatureWaitTimeout is how long a feature update waits for the CI of
	// its merge PR before giving up (the merge commit is then not pushed).
	FeatureWaitTimeout time.Duration
	// CacheDir is the directory of the on-disk API response cache. Empty
	// disables the cache.
	CacheDir string
	// CacheTTL is how long mutable API responses (branch lists, files at
	// branch refs, repo settings) are considered fresh. Content addressed
	// by full commit SHA is cached much longer.
	CacheTTL time.Duration
	// NoCache disables the on-disk cache completely.
	NoCache bool
	// Token is the GitHub API token. May be empty (then only unauthenticated
	// access with 60 requests/hour is possible).
	Token string
	// Verbose enables verbose output.
	Verbose bool
}

// DefaultCacheDir returns <user cache dir>/openslides-housekeeping or an
// empty string when the user cache directory cannot be determined.
func DefaultCacheDir() string {
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "openslides-housekeeping")
}

// Default returns the configuration for the OpenSlides organization.
func Default() *Config {
	return &Config{
		Org:               "OpenSlides",
		MainRepo:          "OpenSlides",
		BranchPatterns:    []string{"main", "feature", "stable", "staging"},
		GoRepo:            "openslides-go",
		MetaRepo:          "openslides-meta",
		GoModule:          "github.com/OpenSlides/openslides-go",
		GoSubmodulePath:   "lib/openslides-go",
		MetaSubmodulePath: "meta",
		// GoGenerateRepos lists the service repos whose dep/update-go PRs
		// run go generate after the pin update (the setup-action matrix of
		// the openslides-go automation). Meta update PRs run it in
		// openslides-go itself, where the generators read the meta
		// submodule.
		GoGenerateRepos:    []string{"openslides-autoupdate-service"},
		BotLogins:          []string{"openslides-automation[bot]", "openslides-automation"},
		HeadPrefixes:       []string{"dep/update-go-meta-", "dep/update-go-", "dep/update-meta-"},
		TitleHints:         []string{"Update openslides-go", "Update meta repository"},
		RemoteScheme:       "ssh",
		ForkPRs:            true,
		MergeMethod:        "squash",
		StaleAfter:         90 * 24 * time.Hour,
		FeaturePrefix:      "feature/",
		FeatureWaitTimeout: time.Hour,
		CacheDir:           DefaultCacheDir(),
		CacheTTL:           15 * time.Minute,
		Token:              os.Getenv("GITHUB_TOKEN"),
	}
}

// CloneURL builds the git URL for a repo of the org.
func (c *Config) CloneURL(repo string) string {
	return c.RepoURL(c.Org, repo)
}

// RepoURL builds the git URL for an arbitrary owner/repo.
func (c *Config) RepoURL(owner, repo string) string {
	if c.RemoteScheme == "https" {
		return "https://github.com/" + owner + "/" + repo + ".git"
	}
	return "git@github.com:" + owner + "/" + repo + ".git"
}

// IsBranchSelected reports whether the branch matches any configured pattern.
func (c *Config) IsBranchSelected(branch string) bool {
	for _, p := range c.BranchPatterns {
		switch p {
		case "all", "*":
			return true
		case branch:
			return true
		}
		if strings.HasPrefix(branch, p+"/") {
			return true
		}
	}
	return false
}

// IsUpdatePR reports whether the given PR looks like an openslides-go or
// openslides-meta update PR (created by the automation bot or manually with
// the same conventions).
func (c *Config) IsUpdatePR(login, headRef, title string) bool {
	for _, l := range c.BotLogins {
		if strings.EqualFold(login, l) {
			return true
		}
	}
	for _, p := range c.HeadPrefixes {
		if strings.HasPrefix(headRef, p) {
			return true
		}
	}
	for _, t := range c.TitleHints {
		if strings.Contains(title, t) {
			return true
		}
	}
	return false
}
