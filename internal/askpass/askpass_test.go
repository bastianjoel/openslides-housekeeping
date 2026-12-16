package askpass

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServeHelperRoundTrip(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	got, err := Serve(func(prompt string) (string, error) {
		if !strings.Contains(prompt, "key") {
			t.Errorf("prompt = %q, want it to contain %q", prompt, "key")
		}
		return "s3cret", nil
	})
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	defer got()

	answer, err := Helper("Passphrase for SSH key 'id_ed25519':")
	if err != nil {
		t.Fatalf("Helper: %v", err)
	}
	if answer != "s3cret" {
		t.Errorf("answer = %q, want %q", answer, "s3cret")
	}
}

func TestHelperFailsWithoutListener(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if _, err := Helper("prompt"); err == nil {
		t.Fatal("Helper succeeded without a listener")
	}
}

func TestHandlerErrorYieldsEmptyAnswer(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	stop, err := Serve(func(prompt string) (string, error) {
		return "", errors.New("user declined")
	})
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	defer stop()

	answer, err := Helper("prompt")
	if err != nil {
		t.Fatalf("Helper: %v", err)
	}
	if answer != "" {
		t.Errorf("answer = %q, want empty on handler error", answer)
	}
}

func TestStaleSocketIsReplaced(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)

	path, err := SocketPath()
	if err != nil {
		t.Fatalf("SocketPath: %v", err)
	}
	// A leftover socket file from a crashed run must not block Serve.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	stop, err := Serve(func(prompt string) (string, error) { return "ok", nil })
	if err != nil {
		t.Fatalf("Serve with stale socket: %v", err)
	}
	defer stop()

	if answer, err := Helper("prompt"); err != nil || answer != "ok" {
		t.Fatalf("Helper after stale socket: answer=%q err=%v", answer, err)
	}
}

func TestSocketPathUnderCacheDir(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path, err := SocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, filepath.Join("openslides-housekeeping", "askpass.sock")) {
		t.Errorf("unexpected socket path: %s", path)
	}
}

func TestEnsureHelperScript(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	path, err := EnsureHelperScript()
	if err != nil {
		t.Fatalf("EnsureHelperScript: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read helper script: %v", err)
	}
	script := string(data)
	if !strings.HasPrefix(script, "#!/bin/sh\n") {
		t.Errorf("script does not start with a shebang: %q", script)
	}
	if !strings.Contains(script, "__askpass") {
		t.Errorf("script does not forward to __askpass: %q", script)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, shellQuote(exe)) {
		t.Errorf("script does not exec %q: %q", exe, script)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("helper script is not executable: %v", info.Mode())
	}
}

func TestServeSerializesPrompts(t *testing.T) {
	dir, err := os.MkdirTemp("", "osh-ap-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("XDG_CACHE_HOME", dir)

	var active atomic.Int32
	var overlap atomic.Bool
	stop, err := Serve(func(prompt string) (string, error) {
		if active.Add(1) > 1 {
			overlap.Store(true)
		}
		time.Sleep(15 * time.Millisecond)
		active.Add(-1)
		return "ans:" + prompt, nil
	})
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	defer stop()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			p := string(rune('a' + n))
			ans, err := Helper(p)
			if err != nil {
				t.Errorf("Helper(%q): %v", p, err)
				return
			}
			if ans != "ans:"+p {
				t.Errorf("Helper(%q) = %q, want ans:%s", p, ans, p)
			}
		}(i)
	}
	wg.Wait()

	if overlap.Load() {
		t.Error("concurrent prompt handlers overlapped; expected serialization")
	}

	// Idempotent concurrent stop calls must not race or panic.
	var stopWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			stop()
		}()
	}
	stopWG.Wait()
}
