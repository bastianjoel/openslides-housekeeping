package ghserv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/google/go-github/v93/github"
)

// fullSHARef matches a full 40 char commit SHA. Refs of that form are
// immutable, so their cached content may live much longer than branch
// based refs.
var fullSHARef = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// Cache lifetimes. Branch lists and repo settings are mutable and kept for
// the configured ref TTL; content keyed by a full commit SHA is immutable
// and kept much longer.
const (
	refTTL     = 15 * time.Minute
	contentTTL = 720 * time.Hour
)

// refCacheTTL returns the cache lifetime for mutable responses, honouring
// the configured TTL when set.
func (s *Service) refCacheTTL() time.Duration {
	if s.cfg.CacheTTL > 0 {
		return s.cfg.CacheTTL
	}
	return refTTL
}

// ttlForRef returns the cache lifetime for content at the given ref.
func ttlForRef(ref string) time.Duration {
	if fullSHARef.MatchString(ref) {
		return contentTTL
	}
	return refTTL
}

// Branches returns all branch names of a repo.
func (s *Service) Branches(ctx context.Context, repo string) ([]string, error) {
	refs, err := s.branchRefs(ctx, repo)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(refs))
	for _, r := range refs {
		names = append(names, r.Name)
	}
	return names, nil
}

// HasBranch reports whether the repo has the given branch.
func (s *Service) HasBranch(ctx context.Context, repo, branch string) (bool, error) {
	_, err := s.BranchHead(ctx, repo, branch)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// BranchHead returns the commit SHA a branch points to.
func (s *Service) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	refs, err := s.branchRefs(ctx, repo)
	if err != nil {
		return "", err
	}
	for _, r := range refs {
		if r.Name == branch {
			return r.SHA, nil
		}
	}
	return "", fmt.Errorf("%w: branch %s in %s/%s", ErrNotFound, branch, s.cfg.Org, repo)
}

// branchRefs returns branches with their SHAs, layered: in-process map
// first, then the on-disk cache, then the API.
func (s *Service) branchRefs(ctx context.Context, repo string) ([]branchRef, error) {
	if c, ok := s.branchCache[repo]; ok && time.Since(c.at) < refTTL {
		return c.refs, nil
	}

	key := "branches:" + s.cfg.Org + "/" + repo
	if data, ok := s.cache.Get(key, s.refCacheTTL()); ok {
		var refs []branchRef
		if err := json.Unmarshal(data, &refs); err == nil {
			s.branchCache[repo] = cachedBranches{refs: refs, at: time.Now()}
			return refs, nil
		}
	}

	var refs []branchRef
	opts := &github.BranchListOptions{PerPage: 100}
	for {
		branches, resp, err := s.client.Repositories.ListBranches(ctx, s.cfg.Org, repo, opts)
		if err != nil {
			return nil, handleResponse(resp, err, fmt.Sprintf("list branches of %s/%s", s.cfg.Org, repo))
		}
		for _, b := range branches {
			if b.GetName() != "" {
				refs = append(refs, branchRef{Name: b.GetName(), SHA: b.GetCommit().GetSHA()})
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	s.branchCache[repo] = cachedBranches{refs: refs, at: time.Now()}
	if data, err := json.Marshal(refs); err == nil {
		s.cache.Put(key, data)
	}
	return refs, nil
}

// EnsureFork makes sure the authenticated user has a fork of the given org
// repo and returns the fork owner's login. The fork is created on demand;
// GitHub prepares new forks asynchronously, so the call waits until the
// fork is reachable.
func (s *Service) EnsureFork(ctx context.Context, repo string, note func(format string, args ...any)) (string, error) {
	login, err := s.UserLogin(ctx)
	if err != nil {
		return "", fmt.Errorf("fork based PRs require an authenticated user: %w", err)
	}

	_, resp, err := s.client.Repositories.Get(ctx, login, repo)
	if err == nil {
		_ = resp
		return login, nil
	}
	var errResp *github.ErrorResponse
	if !errors.As(err, &errResp) || errResp.Response == nil || errResp.Response.StatusCode != http.StatusNotFound {
		return "", handleResponse(resp, err, fmt.Sprintf("check fork %s/%s", login, repo))
	}

	if note != nil {
		note("no fork %s/%s yet, creating it", login, repo)
	}
	_, resp, err = s.client.Repositories.CreateFork(ctx, s.cfg.Org, repo, github.CreateForkRequest{})
	// 202 Accepted (github.AcceptedError) means GitHub scheduled the fork
	// asynchronously — exactly what we expect; anything else is fatal.
	if err != nil {
		var accepted *github.AcceptedError
		if !errors.As(err, &accepted) {
			return "", handleResponse(resp, err, fmt.Sprintf("create fork %s/%s", login, repo))
		}
	}

	// GitHub forks asynchronously; wait until the fork shows up.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		_, resp, err := s.client.Repositories.Get(ctx, login, repo)
		if err == nil {
			_ = resp
			if note != nil {
				note("fork %s/%s is ready", login, repo)
			}
			return login, nil
		}
		var forkErr *github.ErrorResponse
		if !errors.As(err, &forkErr) || forkErr.Response == nil || forkErr.Response.StatusCode != http.StatusNotFound {
			return "", handleResponse(resp, err, fmt.Sprintf("check fork %s/%s", login, repo))
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("fork %s/%s was not ready within 2 minutes", login, repo)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// treeCachePayload is the persisted form of a cached tree.
type treeCachePayload struct {
	Truncated bool
	Entries   []TreeEntry
}

// TreeEntry is a normalized entry of a git tree.
type TreeEntry struct {
	Path string
	SHA  string
	Type string // "blob", "tree" or "commit" (submodule gitlink)
}

// Tree returns the (recursive) tree of a repo at the given ref. Refs given
// as a full commit SHA are immutable, so their trees are cached longer.
func (s *Service) Tree(ctx context.Context, repo, ref string) ([]TreeEntry, error) {
	key := "tree:" + s.cfg.Org + "/" + repo + "@" + ref
	if data, ok := s.cache.Get(key, ttlForRef(ref)); ok {
		var payload treeCachePayload
		if err := json.Unmarshal(data, &payload); err == nil {
			if payload.Truncated {
				return nil, fmt.Errorf("tree of %s@%s is truncated; not supported", repo, short(ref))
			}
			return payload.Entries, nil
		}
	}

	tree, resp, err := s.client.Git.GetTree(ctx, s.cfg.Org, repo, ref, true)
	if err != nil {
		return nil, handleResponse(resp, err, fmt.Sprintf("get tree %s@%s", repo, short(ref)))
	}
	entries := make([]TreeEntry, 0, len(tree.Entries))
	for _, e := range tree.Entries {
		entries = append(entries, TreeEntry{
			Path: e.GetPath(),
			SHA:  e.GetSHA(),
			Type: e.GetType(),
		})
	}
	payload := treeCachePayload{Truncated: tree.GetTruncated(), Entries: entries}
	if data, err := json.Marshal(payload); err == nil {
		s.cache.Put(key, data)
	}
	if payload.Truncated {
		return nil, fmt.Errorf("tree of %s@%s is truncated; not supported", repo, short(ref))
	}
	return entries, nil
}

// Submodules returns the submodule gitlinks of a repo at the given ref as
// path -> sha. The path of nested submodules is kept as-is, e.g.
// "lib/openslides-go".
func (s *Service) Submodules(ctx context.Context, repo, ref string) (map[string]string, error) {
	entries, err := s.Tree(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	subs := map[string]string{}
	for _, e := range entries {
		if e.Type == "commit" {
			subs[e.Path] = e.SHA
		}
	}
	return subs, nil
}

// FileAt returns the content of a file at the given ref.
func (s *Service) FileAt(ctx context.Context, repo, ref, path string) ([]byte, error) {
	key := "file:" + s.cfg.Org + "/" + repo + "@" + ref + ":" + path
	if data, ok := s.cache.Get(key, ttlForRef(ref)); ok {
		return data, nil
	}

	rc, resp, err := s.client.Repositories.DownloadContents(ctx, s.cfg.Org, repo, path, &github.RepositoryContentGetOptions{Ref: ref})
	if err != nil {
		return nil, handleResponse(resp, err, fmt.Sprintf("download %s from %s@%s", path, repo, short(ref)))
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read %s from %s@%s: %w", path, repo, short(ref), err)
	}
	s.cache.Put(key, data)
	return data, nil
}

// wireMethods is the JSON form of mergeMethods (the struct fields are
// unexported, so a wire type is needed for the disk cache).
type wireMethods struct {
	Squash bool `json:"squash"`
	Merge  bool `json:"merge"`
	Rebase bool `json:"rebase"`
}

// RepoMethods returns which merge methods the repo allows.
func (s *Service) RepoMethods(ctx context.Context, repo string) (mergeMethods, error) {
	if m, ok := s.repoMethods[repo]; ok {
		return m, nil
	}

	key := "repo:" + s.cfg.Org + "/" + repo
	if data, ok := s.cache.Get(key, s.refCacheTTL()); ok {
		var w wireMethods
		if err := json.Unmarshal(data, &w); err == nil {
			m := mergeMethods{merge: w.Merge, squash: w.Squash, rebase: w.Rebase}
			s.repoMethods[repo] = m
			return m, nil
		}
	}

	r, resp, err := s.client.Repositories.Get(ctx, s.cfg.Org, repo)
	if err != nil {
		return mergeMethods{}, handleResponse(resp, err, fmt.Sprintf("get repo %s/%s", s.cfg.Org, repo))
	}
	m := mergeMethods{
		squash: r.GetAllowSquashMerge(),
		merge:  r.GetAllowMergeCommit(),
		rebase: r.GetAllowRebaseMerge(),
	}
	s.repoMethods[repo] = m
	if data, err := json.Marshal(wireMethods{Squash: m.squash, Merge: m.merge, Rebase: m.rebase}); err == nil {
		s.cache.Put(key, data)
	}
	return m, nil
}

// ResolveMergeMethod returns the merge method to use, falling back from the
// configured preference to whatever the repo allows.
func (s *Service) ResolveMergeMethod(ctx context.Context, repo, preferred string) (string, error) {
	m, err := s.RepoMethods(ctx, repo)
	if err != nil {
		return "", err
	}
	order := []string{preferred}
	for _, method := range []string{"squash", "rebase", "merge"} {
		if method != preferred {
			order = append(order, method)
		}
	}
	for _, method := range order {
		switch method {
		case "squash":
			if m.squash {
				return "squash", nil
			}
		case "rebase":
			if m.rebase {
				return "rebase", nil
			}
		case "merge":
			if m.merge {
				return "merge", nil
			}
		}
	}
	return "", fmt.Errorf("no allowed merge method for %s/%s", s.cfg.Org, repo)
}

// CommitDate returns the committer time of a commit in the given repo.
// Commits are immutable, so the result is cached like other content.
func (s *Service) CommitDate(ctx context.Context, repo, sha string) (time.Time, error) {
	key := "commit:" + s.cfg.Org + "/" + repo + "@" + sha
	if data, ok := s.cache.Get(key, contentTTL); ok && len(data) >= 14 {
		if ts, err := time.Parse("20060102150405", string(data)); err == nil {
			return ts, nil
		}
	}

	// The commits endpoint (unlike git/commits) also resolves the short
	// revisions that appear in go pseudo versions.
	commit, resp, err := s.client.Repositories.GetCommit(ctx, s.cfg.Org, repo, sha, nil)
	if err != nil {
		return time.Time{}, handleResponse(resp, err, fmt.Sprintf("get commit %s@%s", repo, short(sha)))
	}
	ts := commit.GetCommit().GetCommitter().GetDate().UTC()
	s.cache.Put(key, []byte(ts.Format("20060102150405")))
	return ts, nil
}

// CommitTimestamp returns the committer time of a commit in the given repo
// formatted for go pseudo versions (YYYYMMDDHHMMSS in UTC).
func (s *Service) CommitTimestamp(ctx context.Context, repo, sha string) (string, error) {
	ts, err := s.CommitDate(ctx, repo, sha)
	if err != nil {
		return "", err
	}
	return ts.Format("20060102150405"), nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
