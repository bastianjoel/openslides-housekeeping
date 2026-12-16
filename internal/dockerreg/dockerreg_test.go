package dockerreg

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadMirrors(t *testing.T) {
	t.Run("configured mirrors are normalized", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "daemon.json")
		writeFile(t, path, `{"registry-mirrors": ["https://mirror.example.de/", " https://other.example.de "]}`)
		got, err := LoadMirrors(path)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"https://mirror.example.de", "https://other.example.de"}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("mirrors = %q, want %q", got, want)
		}
	})

	t.Run("missing file yields no mirrors", func(t *testing.T) {
		got, err := LoadMirrors(filepath.Join(t.TempDir(), "nope.json"))
		if err != nil || len(got) != 0 {
			t.Errorf("missing file = (%q, %v), want (nil-ish, nil)", got, err)
		}
	})

	t.Run("empty mirror list", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "daemon.json")
		writeFile(t, path, `{"registry-mirrors": []}`)
		got, err := LoadMirrors(path)
		if err != nil || len(got) != 0 {
			t.Errorf("empty list = (%q, %v), want none", got, err)
		}
	})

	t.Run("unrelated config without mirrors", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "daemon.json")
		writeFile(t, path, `{"log-level": "info"}`)
		got, err := LoadMirrors(path)
		if err != nil || len(got) != 0 {
			t.Errorf("no mirrors key = (%q, %v), want none", got, err)
		}
	})

	t.Run("malformed json is an error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "daemon.json")
		writeFile(t, path, `{not json`)
		if _, err := LoadMirrors(path); err == nil {
			t.Fatal("malformed json did not fail")
		}
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryPath(t *testing.T) {
	cases := map[string]string{
		"node":               "library/node",
		"golang":             "library/golang",
		"ghcr.io/x/y":        "ghcr.io/x/y",
		"localhost:5000/foo": "localhost:5000/foo",
		"":                   "",
		"my_user/img":        "my_user/img",
	}
	for in, want := range cases {
		if got := RepositoryPath(in); got != want {
			t.Errorf("RepositoryPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProberCheck(t *testing.T) {
	var sawAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAccept = r.Header.Get("Accept")
		switch r.URL.Path {
		case "/v2/library/node/manifests/24.24-alpine":
			w.WriteHeader(http.StatusOK)
		case "/v2/library/golang/manifests/1.27.5":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	p := &Prober{Client: srv.Client(), Mirrors: []string{srv.URL}}
	results := p.Check(context.Background(), "node", "24.24-alpine")
	if len(results) != 1 || results[0].Avail != Available || results[0].Err != nil {
		t.Fatalf("available probe = %+v", results)
	}
	if !strings.Contains(sawAccept, "application/vnd.oci.image.index.v1+json") {
		t.Errorf("manifest Accept header = %q", sawAccept)
	}

	results = p.Check(context.Background(), "golang", "1.27.5")
	if len(results) != 1 || results[0].Avail != Missing {
		t.Fatalf("404 probe = %+v, want missing", results)
	}

	results = p.Check(context.Background(), "broken", "1.0")
	if len(results) != 1 || results[0].Avail != Unknown || results[0].Err == nil {
		t.Fatalf("500 probe = %+v, want unknown with error", results)
	}
}

func TestProberFallsBackToGetOnHeadNotAllowed(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p := &Prober{Client: srv.Client(), Mirrors: []string{srv.URL}}
	results := p.Check(context.Background(), "node", "24.24-alpine")
	if len(results) != 1 || results[0].Avail != Available {
		t.Fatalf("GET fallback result = %+v, want available", results)
	}
	if len(methods) != 2 || methods[0] != http.MethodHead || methods[1] != http.MethodGet {
		t.Errorf("methods = %v, want HEAD then GET", methods)
	}
}

func TestProberRejectsEmptyRef(t *testing.T) {
	p := &Prober{Mirrors: []string{"https://mirror.example"}}
	results := p.Check(context.Background(), "", "tag")
	if len(results) != 1 || results[0].Avail != Unknown || results[0].Err == nil {
		t.Fatalf("empty repository = %+v, want unknown with error", results)
	}
}

func TestAggregateAvailability(t *testing.T) {
	cases := []struct {
		name    string
		results []MirrorResult
		want    Availability
	}{
		{"none", nil, Unknown},
		{"all available", []MirrorResult{{Avail: Available}, {Avail: Available}}, Available},
		{"one available wins", []MirrorResult{{Avail: Missing}, {Avail: Available}}, Available},
		{"all missing", []MirrorResult{{Avail: Missing}, {Avail: Missing}}, Missing},
		{"mixed missing unknown", []MirrorResult{{Avail: Missing}, {Avail: Unknown}}, Unknown},
		{"all unknown", []MirrorResult{{Avail: Unknown}, {Avail: Unknown}}, Unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AggregateAvailability(c.results); got != c.want {
				t.Errorf("Aggregate = %v, want %v", got, c.want)
			}
		})
	}
}
