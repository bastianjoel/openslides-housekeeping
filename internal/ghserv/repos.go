package ghserv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"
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

// freshKey marks contexts whose mutable cache reads must miss. The value
// is the sweep snapshot collecting the mutable responses fetched during
// this one explicit action.
type freshKey struct{}

// snapshot collects the mutable responses (branch lists, trees, files)
// fetched during one fresh sweep. Reports running in parallel share it —
// checking all branches needs each repo's branch list once per sweep, not
// once per branch — while a later FreshCtx starts a new snapshot and reads
// the API again, so an explicit recheck always sees the current state.
type snapshot struct {
	// mu guards the maps: a sweep fetches different keys in parallel.
	mu          sync.Mutex
	branches    map[string][]branchRef
	trees       map[string][]TreeEntry
	files       map[string][]byte
	protections map[string]protectionInfo
}

func (sn *snapshot) branch(key string) ([]branchRef, bool) {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	refs, ok := sn.branches[key]
	return refs, ok
}

func (sn *snapshot) setBranch(key string, refs []branchRef) {
	sn.mu.Lock()
	sn.branches[key] = refs
	sn.mu.Unlock()
}

func (sn *snapshot) tree(key string) ([]TreeEntry, bool) {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	entries, ok := sn.trees[key]
	return entries, ok
}

func (sn *snapshot) setTree(key string, entries []TreeEntry) {
	sn.mu.Lock()
	sn.trees[key] = entries
	sn.mu.Unlock()
}

func (sn *snapshot) file(key string) ([]byte, bool) {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	data, ok := sn.files[key]
	return data, ok
}

func (sn *snapshot) setFile(key string, data []byte) {
	sn.mu.Lock()
	sn.files[key] = data
	sn.mu.Unlock()
}

func (sn *snapshot) protection(key string) (protectionInfo, bool) {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	info, ok := sn.protections[key]
	return info, ok
}

func (sn *snapshot) setProtection(key string, info protectionInfo) {
	sn.mu.Lock()
	sn.protections[key] = info
	sn.mu.Unlock()
}

// FreshCtx returns a context that bypasses the mutable caches: branch
// lists, trees and files at branch refs, and repo settings are read from
// the API even when the disk cache holds a recent entry. Explicit user
// actions (recheck, refresh, plan) use it, so they answer with the state
// GitHub has right now instead of the state of up to one ref TTL ago.
// Content addressed by a full commit SHA is immutable and stays cached.
// FreshCtx on a context that is already fresh keeps the current sweep;
// concurrent readers of one sweep share their fetches.
func FreshCtx(ctx context.Context) context.Context {
	if _, ok := ctx.Value(freshKey{}).(*snapshot); ok {
		return ctx
	}
	return context.WithValue(ctx, freshKey{}, &snapshot{
		branches:    map[string][]branchRef{},
		trees:       map[string][]TreeEntry{},
		files:       map[string][]byte{},
		protections: map[string]protectionInfo{},
	})
}

// isFresh reports whether ctx was created with FreshCtx.
func isFresh(ctx context.Context) bool {
	_, ok := ctx.Value(freshKey{}).(*snapshot)
	return ok
}

// snapshotOf returns the sweep snapshot of a fresh context.
func snapshotOf(ctx context.Context) (*snapshot, bool) {
	snap, ok := ctx.Value(freshKey{}).(*snapshot)
	return snap, ok
}

// gate serializes the fetches of one cache key, so concurrent readers of a
// sweep fetch a branch list or tree once instead of stampeding the API.
type gate struct {
	mu sync.Mutex
}

// gate returns the gate of a cache key, creating it on first use.
func (s *Service) gate(key string) *gate {
	s.gatesMu.Lock()
	defer s.gatesMu.Unlock()
	if s.gates == nil {
		s.gates = map[string]*gate{}
	}
	g, ok := s.gates[key]
	if !ok {
		g = &gate{}
		s.gates[key] = g
	}
	return g
}

// ttlForRef returns the cache lifetime for content at the given ref.
func (s *Service) ttlForRef(ref string) time.Duration {
	if fullSHARef.MatchString(ref) {
		return contentTTL
	}
	return s.refCacheTTL()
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

// DeleteBranch deletes a branch. A branch that is already gone is not an
// error: the goal state (no branch) is reached either way.
func (s *Service) DeleteBranch(ctx context.Context, owner, repo, branch string) error {
	if branch == "" {
		return fmt.Errorf("delete branch %s/%s: empty branch name", owner, repo)
	}
	resp, err := s.client.Git.DeleteRef(ctx, owner, repo, "refs/heads/"+branch)
	if err == nil {
		return nil
	}
	var errResp *github.ErrorResponse
	if errors.As(err, &errResp) && errResp.Response != nil &&
		errResp.Response.StatusCode == http.StatusNotFound {
		return nil
	}
	return handleResponse(resp, err, fmt.Sprintf("delete branch %s/%s@%s", owner, repo, branch))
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
// first, then the on-disk cache, then the API. A FreshCtx skips both cache
// layers; within one sweep concurrent readers share a single API fetch per
// repo (gate plus snapshot). The fetched result still refreshes both cache
// layers, so background readers profit from an explicit recheck.
func (s *Service) branchRefs(ctx context.Context, repo string) ([]branchRef, error) {
	if !isFresh(ctx) {
		if refs, ok := s.cachedBranchRefs(repo); ok {
			return refs, nil
		}
		refs, err := s.fetchBranchRefs(ctx, repo)
		if err != nil {
			return nil, err
		}
		s.cacheBranches(repo, refs)
		return refs, nil
	}

	snap, _ := snapshotOf(ctx)
	key := "branches:" + s.cfg.Org + "/" + repo
	g := s.gate(key)
	g.mu.Lock()
	defer g.mu.Unlock()
	if refs, ok := snap.branch(key); ok {
		return refs, nil
	}
	refs, err := s.fetchBranchRefs(ctx, repo)
	if err != nil {
		return nil, err
	}
	snap.setBranch(key, refs)
	s.cacheBranches(repo, refs)
	return refs, nil
}

// fetchBranchRefs reads the paginated branch list from the API.
func (s *Service) fetchBranchRefs(ctx context.Context, repo string) ([]branchRef, error) {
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
	return refs, nil
}

// cachedBranchRefs returns the branch refs of a repo from the in-process or
// on-disk cache, refreshing the in-process mirror on a disk hit.
func (s *Service) cachedBranchRefs(repo string) ([]branchRef, bool) {
	ttl := s.refCacheTTL()
	s.mu.Lock()
	c, ok := s.branchCache[repo]
	s.mu.Unlock()
	if ok && time.Since(c.at) < ttl {
		return c.refs, true
	}

	key := "branches:" + s.cfg.Org + "/" + repo
	if data, ok := s.cache.Get(key, ttl); ok {
		var refs []branchRef
		if err := json.Unmarshal(data, &refs); err == nil {
			s.cacheBranches(repo, refs)
			return refs, true
		}
	}
	return nil, false
}

// cacheBranches stores branch refs in both cache layers.
func (s *Service) cacheBranches(repo string, refs []branchRef) {
	s.mu.Lock()
	s.branchCache[repo] = cachedBranches{refs: refs, at: time.Now()}
	s.mu.Unlock()
	if data, err := json.Marshal(refs); err == nil {
		s.cache.Put("branches:"+s.cfg.Org+"/"+repo, data)
	}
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
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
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
		case <-ticker.C:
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
// as a full commit SHA are immutable, so their trees are cached longer and
// a FreshCtx still serves them from the cache; trees at mutable refs are
// read from the API when the context is fresh, shared by the concurrent
// readers of one sweep.
func (s *Service) Tree(ctx context.Context, repo, ref string) ([]TreeEntry, error) {
	key := "tree:" + s.cfg.Org + "/" + repo + "@" + ref
	if !isFresh(ctx) || fullSHARef.MatchString(ref) {
		if data, ok := s.cache.Get(key, s.ttlForRef(ref)); ok {
			var payload treeCachePayload
			if err := json.Unmarshal(data, &payload); err == nil {
				if payload.Truncated {
					return nil, fmt.Errorf("tree of %s@%s is truncated; not supported", repo, short(ref))
				}
				return payload.Entries, nil
			}
		}
		return s.fetchTree(ctx, repo, ref, key)
	}

	snap, _ := snapshotOf(ctx)
	g := s.gate(key)
	g.mu.Lock()
	defer g.mu.Unlock()
	if entries, ok := snap.tree(key); ok {
		return entries, nil
	}
	entries, err := s.fetchTree(ctx, repo, ref, key)
	if err != nil {
		return nil, err
	}
	snap.setTree(key, entries)
	return entries, nil
}

// fetchTree reads the tree from the API and refreshes the disk cache.
func (s *Service) fetchTree(ctx context.Context, repo, ref, key string) ([]TreeEntry, error) {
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

// FileAt returns the content of a file at the given ref. Like Tree, a
// FreshCtx bypasses the cache for mutable refs but keeps SHA-addressed
// content, shared by the concurrent readers of one sweep.
func (s *Service) FileAt(ctx context.Context, repo, ref, path string) ([]byte, error) {
	key := "file:" + s.cfg.Org + "/" + repo + "@" + ref + ":" + path
	if !isFresh(ctx) || fullSHARef.MatchString(ref) {
		if data, ok := s.cache.Get(key, s.ttlForRef(ref)); ok {
			return data, nil
		}
		return s.fetchFile(ctx, repo, ref, path, key)
	}

	snap, _ := snapshotOf(ctx)
	g := s.gate(key)
	g.mu.Lock()
	defer g.mu.Unlock()
	if data, ok := snap.file(key); ok {
		return data, nil
	}
	data, err := s.fetchFile(ctx, repo, ref, path, key)
	if err != nil {
		return nil, err
	}
	snap.setFile(key, data)
	return data, nil
}

// fetchFile downloads the file from the API and refreshes the disk cache.
func (s *Service) fetchFile(ctx context.Context, repo, ref, path, key string) ([]byte, error) {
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
	if !isFresh(ctx) {
		s.mu.Lock()
		m, ok := s.repoMethods[repo]
		s.mu.Unlock()
		if ok {
			return m, nil
		}

		key := "repo:" + s.cfg.Org + "/" + repo
		if data, ok := s.cache.Get(key, s.refCacheTTL()); ok {
			var w wireMethods
			if err := json.Unmarshal(data, &w); err == nil {
				m := mergeMethods{merge: w.Merge, squash: w.Squash, rebase: w.Rebase}
				s.cacheRepoMethods(repo, m)
				return m, nil
			}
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
	s.cacheRepoMethods(repo, m)
	if data, err := json.Marshal(wireMethods{Squash: m.squash, Merge: m.merge, Rebase: m.rebase}); err == nil {
		s.cache.Put("repo:"+s.cfg.Org+"/"+repo, data)
	}
	return m, nil
}

// cacheRepoMethods stores the merge methods in the in-process cache.
func (s *Service) cacheRepoMethods(repo string, m mergeMethods) {
	s.mu.Lock()
	s.repoMethods[repo] = m
	s.mu.Unlock()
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
