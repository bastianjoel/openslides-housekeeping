// Package cache implements a small on-disk cache for GitHub API responses.
// Values are stored as raw bytes; freshness is determined by the file
// modification time compared against the TTL given at read time, so entries
// can carry per-call lifetimes without bookkeeping.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
// best effort. Writes use a unique temp file + rename so concurrent writes to
// the same key never corrupt the entry.
func (s *Store) Put(key string, value []byte) {
	if !s.enabled {
		return
	}
	p := s.path(key)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, "*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(value); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
	}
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
	_ = filepath.WalkDir(s.dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || strings.HasSuffix(d.Name(), ".tmp") {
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
