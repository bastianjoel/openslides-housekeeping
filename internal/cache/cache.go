// Package cache implements a small on-disk cache for GitHub API responses.
// Values are stored as raw bytes; freshness is determined by the file
// modification time compared against the TTL given at read time, so entries
// can carry per-call lifetimes without bookkeeping.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"
)

// Store is a directory based cache. When disabled (or rooted at an empty
// directory) reads always miss and writes are no-ops.
type Store struct {
	dir     string
	enabled bool
}

// New creates a store rooted at dir.
func New(dir string, enabled bool) *Store {
	if dir == "" {
		enabled = false
	}
	return &Store{dir: dir, enabled: enabled}
}

// Dir returns the cache directory.
func (s *Store) Dir() string { return s.dir }

// Enabled reports whether the cache is active.
func (s *Store) Enabled() bool { return s.enabled }

func (s *Store) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(s.dir, h[:2], h)
}

// Get returns the value stored for key if present and not older than ttl.
func (s *Store) Get(key string, ttl time.Duration) ([]byte, bool) {
	if !s.enabled {
		return nil, false
	}
	p := s.path(key)
	info, err := os.Stat(p)
	if err != nil {
		return nil, false
	}
	if time.Since(info.ModTime()) > ttl {
		return nil, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	return data, true
}

// Put stores value for key. Cache errors are ignored: the cache is strictly
// best effort.
func (s *Store) Put(key string, value []byte) {
	if !s.enabled {
		return
	}
	p := s.path(key)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, value, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

// Clear removes every cached entry.
func (s *Store) Clear() error {
	if s.dir == "" {
		return nil
	}
	return os.RemoveAll(s.dir)
}

// Stats counts entries and their total size in bytes.
func (s *Store) Stats() (entries int, bytes int64) {
	if s.dir == "" {
		return 0, 0
	}
	_ = filepath.WalkDir(s.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || d.Name() == ".tmp" {
			return nil
		}
		if info, err := d.Info(); err == nil {
			entries++
			bytes += info.Size()
		}
		return nil
	})
	return entries, bytes
}
