package cache

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, true)

	if _, ok := s.Get("missing", time.Hour); ok {
		t.Fatal("miss expected for unknown key")
	}
	s.Put("some/key", []byte("hello"))
	got, ok := s.Get("some/key", time.Hour)
	if !ok || string(got) != "hello" {
		t.Fatalf("Get = %q, %v; want hello, true", got, ok)
	}
}

func TestStoreTTL(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, true)
	s.Put("k", []byte("v"))

	if _, ok := s.Get("k", -time.Second); ok {
		t.Fatal("expired entry must not be returned")
	}
	if _, ok := s.Get("k", time.Hour); !ok {
		t.Fatal("fresh entry must be returned")
	}
}

func TestStoreDisabled(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, false)
	s.Put("k", []byte("v"))
	if _, ok := s.Get("k", time.Hour); ok {
		t.Fatal("disabled store must always miss")
	}
	if len(mustReadDir(t, dir)) != 0 {
		t.Fatal("disabled store must not write")
	}
}

func TestStoreClearAndStats(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, true)
	s.Put("a", []byte("1234"))
	s.Put("b", []byte("5678"))

	entries, bytes := s.Stats()
	if entries != 2 || bytes != 8 {
		t.Fatalf("Stats = %d entries, %d bytes; want 2, 8", entries, bytes)
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := s.Stats(); entries != 0 {
		t.Fatalf("after Clear: %d entries", entries)
	}
}

func TestStoreConcurrentPutSameKey(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, true)

	const workers = 16
	const iters = 20
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				s.Put("shared/key", []byte("0123456789abcdef"))
				if got, ok := s.Get("shared/key", time.Hour); ok && string(got) != "0123456789abcdef" {
					t.Errorf("corrupted value read: %q", got)
				}
			}
		}()
	}
	wg.Wait()
}

func TestStoreStatsIgnoresTmpFiles(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, true)
	s.Put("a", []byte("1234"))

	// Simulate an orphaned temp file created by an interrupted Put.
	p := s.path("a")
	if err := os.WriteFile(filepath.Join(filepath.Dir(p), "orphan.tmp"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, bytes := s.Stats()
	if entries != 1 || bytes != 4 {
		t.Fatalf("Stats = %d entries, %d bytes; want 1, 4 (ignoring .tmp)", entries, bytes)
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}
