package housekeeping

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/OpenSlides/openslides-housekeeping/internal/config"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// newTestEngine builds an Engine whose API client talks to handler. The
// handler sees request paths without the /api/v3 prefix the go-github
// client adds.
func newTestEngine(t *testing.T, handler http.HandlerFunc) *Engine {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v3")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.CacheDir = t.TempDir()
	client, err := github.NewClient(github.WithEnterpriseURLs(srv.URL+"/", srv.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(ghserv.NewWithClient(cfg, client), cfg)
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// pr404 makes submodule discovery fail so the scan falls back to the main
// repo only, keeping the test handlers small.
func pr404(w http.ResponseWriter, r *http.Request) bool {
	if strings.Contains(r.URL.Path, "/git/trees/") {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, `{"message":"not found"}`)
		return true
	}
	return false
}

func TestCollectPRsSnapshotRoundTrip(t *testing.T) {
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case pr404(w, r):
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/pulls":
			writeJSON(w, `[
			  {"number": 42, "title": "Update openslides-go (main)", "draft": false,
			   "head": {"ref": "dep/update-go-main", "sha": "0123456789abcdef0123456789abcdef01234567",
			            "user": {"login": "openslides-automation"}},
			   "base": {"ref": "main"},
			   "user": {"login": "openslides-automation", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/42"},
			  {"number": 43, "title": "wip", "draft": true,
			   "head": {"ref": "dep/update-go-main", "sha": "b"},
			   "base": {"ref": "main"},
			   "user": {"login": "someone"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/43"}
			]`)
		case strings.Contains(r.URL.Path, "/check-runs"):
			writeJSON(w, `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "success"}]}`)
		case strings.Contains(r.URL.Path, "/protection"):
			// 404: protection unreadable, checks stay conservatively required.
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message":"not found"}`)
		case strings.Contains(r.URL.Path, "/commits/"):
			writeJSON(w, `{"sha": "0123456789abcdef0123456789abcdef01234567",
						  "commit": {"committer": {"name": "bot", "email": "b@x", "date": "2026-12-01T10:30:00Z"}}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	entries, err := CollectUpdatePRs(context.Background(), eng, nil)
	if err != nil {
		t.Fatalf("CollectUpdatePRs: %v", err)
	}
	// The draft PR must be skipped.
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	if entries[0].Info.Number != 42 || entries[0].Info.HeadRef != "dep/update-go-main" {
		t.Errorf("unexpected entry: %+v", entries[0].Info)
	}
	if entries[0].Checks == nil || entries[0].Checks.State != ghserv.CheckSuccess {
		t.Errorf("unexpected checks: %+v", entries[0].Checks)
	}
	if entries[0].HeadAt.IsZero() || entries[0].HeadAt.Year() != 2026 {
		t.Errorf("missing head commit date: %+v", entries[0].HeadAt)
	}

	cached, at := LoadCachedPRs(eng)
	if at.IsZero() {
		t.Fatal("snapshot time is zero")
	}
	if len(cached) != 1 {
		t.Fatalf("cached %d entries, want 1", len(cached))
	}
	if cached[0].Info.Number != 42 || cached[0].Info.Title != entries[0].Info.Title {
		t.Errorf("cached entry mismatch: %+v", cached[0].Info)
	}
	if cached[0].Checks == nil || cached[0].Checks.State != ghserv.CheckSuccess {
		t.Errorf("cached checks mismatch: %+v", cached[0].Checks)
	}
	if !cached[0].HeadAt.Equal(entries[0].HeadAt) {
		t.Errorf("cached head date %v, want %v", cached[0].HeadAt, entries[0].HeadAt)
	}
}

func TestOpenUpdatePRsByBranch(t *testing.T) {
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case pr404(w, r):
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/pulls":
			writeJSON(w, `[
			  {"number": 42, "title": "Update openslides-go (main)",
			   "head": {"ref": "dep/update-go-main", "sha": "a",
			            "repo": {"name": "OpenSlides", "owner": {"login": "bastianjoel"}}},
			   "base": {"ref": "main"},
			   "user": {"login": "bastianjoel"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/42"},
			  {"number": 7, "title": "Update meta repository (stable/4.3.x)",
			   "head": {"ref": "dep/update-meta-stable/4.3.x", "sha": "b",
			            "user": {"login": "openslides-automation"}},
			   "base": {"ref": "stable/4.3.x"},
			   "user": {"login": "openslides-automation", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/7"},
			  {"number": 9, "title": "unrelated fix",
			   "head": {"ref": "feature/something", "sha": "c"},
			   "base": {"ref": "main"},
			   "user": {"login": "someone"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/9"}
			]`)
		case strings.Contains(r.URL.Path, "/check-runs"):
			writeJSON(w, `{"check_runs": [{"name": "test", "status": "completed", "conclusion": "success"}]}`)
		case strings.Contains(r.URL.Path, "/protection"):
			// 404: protection unreadable, checks stay conservatively required.
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message":"not found"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	index, err := OpenUpdatePRsByBranch(context.Background(), eng, nil)
	if err != nil {
		t.Fatalf("OpenUpdatePRsByBranch: %v", err)
	}
	if len(index) != 2 {
		t.Fatalf("got branches %v, want main and stable/4.3.x", index)
	}
	goPRs := index["main"]
	if len(goPRs) != 1 || goPRs[0].Kind != PinGo || goPRs[0].Number != 42 || goPRs[0].HeadOwner != "bastianjoel" {
		t.Errorf("unexpected go index entry: %+v", goPRs)
	}
	if goPRs[0].HeadSHA != "a" || goPRs[0].Checks == nil || goPRs[0].Checks.State != ghserv.CheckSuccess {
		t.Errorf("missing head SHA or pipeline state: %+v", goPRs[0])
	}
	metaPRs := index["stable/4.3.x"]
	if len(metaPRs) != 1 || metaPRs[0].Kind != PinMeta || metaPRs[0].Number != 7 {
		t.Errorf("unexpected meta index entry: %+v", metaPRs)
	}
}

func TestCleanupMergedBranch(t *testing.T) {
	cases := []struct {
		name      string
		info      ghserv.PRInfo
		wantDel   []string
		wantNotes []string
	}{
		{
			name: "own fork dep branch is deleted",
			info: ghserv.PRInfo{
				Repo: "openslides-client", HeadRef: "dep/update-go-main", HeadOwner: "testuser",
			},
			wantDel:   []string{"/repos/testuser/openslides-client/git/refs/heads/dep/update-go-main"},
			wantNotes: []string{"deleted branch dep/update-go-main"},
		},
		{
			name: "foreign fork branch stays",
			info: ghserv.PRInfo{
				Repo: "openslides-client", HeadRef: "dep/update-go-main", HeadOwner: "openslides-automation",
			},
		},
		{
			name: "non-dep branch stays",
			info: ghserv.PRInfo{
				Repo: "openslides-client", HeadRef: "feature/vote", HeadOwner: "testuser",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var deletes []string
			eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/user":
					writeJSON(w, `{"login": "testuser"}`)
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/git/refs/heads/"):
					deletes = append(deletes, r.URL.Path)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected path %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})

			var notes []string
			eng.CleanupMergedBranch(context.Background(), c.info, func(format string, args ...any) {
				notes = append(notes, fmt.Sprintf(format, args...))
			})

			if len(deletes) != len(c.wantDel) {
				t.Fatalf("deletes = %v, want %v", deletes, c.wantDel)
			}
			for i, want := range c.wantDel {
				if deletes[i] != want {
					t.Errorf("delete %d = %q, want %q", i, deletes[i], want)
				}
			}
			if len(notes) != len(c.wantNotes) {
				t.Fatalf("notes = %v, want %v", notes, c.wantNotes)
			}
			for i, want := range c.wantNotes {
				if !strings.Contains(notes[i], want) {
					t.Errorf("note %d = %q, want it to contain %q", i, notes[i], want)
				}
			}
		})
	}
}

func TestUpdatePRKindTitleFallback(t *testing.T) {
	if got := updatePRKind("custom/meta-bump", "Update meta repository (main)"); got != PinMeta {
		t.Errorf("meta title fallback = %q, want meta", got)
	}
	if got := updatePRKind("custom/both", "Update openslides-go and meta repository"); got != PinGoMeta {
		t.Errorf("combined title fallback = %q, want go+meta", got)
	}
	if got := updatePRKind("dep/update-go-main", "whatever"); got != PinGo {
		t.Errorf("go prefix = %q, want go", got)
	}
}

func TestCollectUpdatePRsCancelledDoesNotOverwriteSnapshot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case pr404(w, r):
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/pulls":
			cancel()
			writeJSON(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	if _, err := CollectUpdatePRs(ctx, eng, nil); err == nil {
		t.Fatal("expected cancellation error")
	}
	if cached, _ := LoadCachedPRs(eng); len(cached) != 0 {
		t.Errorf("cancelled scan wrote snapshot: %+v", cached)
	}
}
