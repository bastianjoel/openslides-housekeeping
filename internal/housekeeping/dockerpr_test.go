package housekeeping

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/OpenSlides/openslides-housekeeping/internal/dockerreg"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

func TestParseDockerBump(t *testing.T) {
	image, prev, tag, ok := ParseDockerBump("Bump node from 24.21-alpine to 24.24-alpine")
	if !ok || image != "node" || prev != "24.21-alpine" || tag != "24.24-alpine" {
		t.Errorf("single bump = (%q, %q, %q, %v)", image, prev, tag, ok)
	}

	image, _, _, ok = ParseDockerBump("Bump golang from 1.27.4-alpine to 1.27.5-alpine in /docker")
	if !ok || image != "golang" {
		t.Errorf("suffixed title = (%q, %v), want golang", image, ok)
	}

	if _, _, _, ok := ParseDockerBump("Bump the docker group across 1 directory with 3 updates"); ok {
		t.Error("group bump title must not parse")
	}
	if _, _, _, ok := ParseDockerBump("Update openslides-go to 1.2.3"); ok {
		t.Error("non-docker title must not parse")
	}
}

func TestIsDockerImagePR(t *testing.T) {
	if !IsDockerImagePR(ghserv.PRInfo{HeadRef: "dependabot/docker/node-24.24-alpine"}) {
		t.Error("dependabot/docker head ref must match")
	}
	if IsDockerImagePR(ghserv.PRInfo{HeadRef: "dependabot/npm_and_yarn/client/chart.js-4.6.3"}) {
		t.Error("npm head ref must not match")
	}
	if IsDockerImagePR(ghserv.PRInfo{HeadRef: "dep/update-go-main"}) {
		t.Error("dep head ref must not match")
	}
}

func TestCollectDockerPRs(t *testing.T) {
	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"tree": [{"path": "Dockerfile", "type": "blob", "sha": "t"}]}`)
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/contents/Dockerfile":
			// "FROM node:24.21-alpine AS base\n"
			writeJSON(w, `{"content": "RlJPTSBub2RlOjI0LjIxLWFscGluZSBBUyBiYXNlCg==", "encoding": "base64"}`)
		case pr404(w, r):
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/pulls":
			writeJSON(w, `[
			  {"number": 11, "title": "Bump node from 24.21-alpine to 24.24-alpine",
			   "draft": false,
			   "head": {"ref": "dependabot/docker/node-24.24-alpine", "sha": "d"},
			   "base": {"ref": "main"},
			   "user": {"login": "dependabot[bot]", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/11"},
			  {"number": 12, "title": "Bump the docker group with 2 updates",
			   "draft": false,
			   "head": {"ref": "dependabot/docker/group", "sha": "e"},
			   "base": {"ref": "main"},
			   "user": {"login": "dependabot[bot]", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/12"},
			  {"number": 13, "title": "Bump chart.js from 4.6.2 to 4.6.3",
			   "draft": false,
			   "head": {"ref": "dependabot/npm_and_yarn/client/chart.js-4.6.3", "sha": "f"},
			   "base": {"ref": "main"},
			   "user": {"login": "dependabot[bot]", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/13"},
			  {"number": 14, "title": "Bump wip from 1 to 2",
			   "draft": true,
			   "head": {"ref": "dependabot/docker/wip", "sha": "g"},
			   "base": {"ref": "main"},
			   "user": {"login": "dependabot[bot]", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/14"}
			]`)
		case strings.Contains(r.URL.Path, "/check-runs"):
			writeJSON(w, `{"check_runs": [{"name": "build", "status": "completed", "conclusion": "success"}]}`)
		case strings.Contains(r.URL.Path, "/protection"):
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message":"not found"}`)
		case strings.Contains(r.URL.Path, "/commits/"):
			writeJSON(w, `{"sha": "d", "commit": {"committer": {"name": "bot", "email": "b@x", "date": "2026-12-01T10:30:00Z"}}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	entries, err := CollectDockerPRs(context.Background(), eng, nil)
	if err != nil {
		t.Fatalf("CollectDockerPRs: %v", err)
	}
	// Draft, npm and group PRs: only the node bump and the group PR remain.
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want node bump and group PR only", entries)
	}
	if entries[0].Info.Number != 11 || entries[0].Image != "node" ||
		entries[0].PrevTag != "24.21-alpine" || entries[0].Tag != "24.24-alpine" {
		t.Errorf("node entry = %+v", entries[0])
	}
	if entries[0].MainTag != "24.21-alpine" {
		t.Errorf("node main tag = %q, want 24.21-alpine from the base Dockerfile", entries[0].MainTag)
	}
	if entries[0].Checks == nil || entries[0].Checks.State != ghserv.CheckSuccess {
		t.Errorf("node checks = %+v, want success", entries[0].Checks)
	}
	if entries[1].Info.Number != 12 || entries[1].Image != "" {
		t.Errorf("group entry = %+v, want unparsed image", entries[1])
	}
}

func TestCollectDockerPRsProbesMirrors(t *testing.T) {
	var mirrorReqs atomic.Int64
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorReqs.Add(1)
		if strings.Contains(r.URL.Path, "/v2/library/node/") {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mirror.Close()

	eng := newTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/git/trees/main":
			writeJSON(w, `{"tree": [{"path": "Dockerfile", "type": "blob", "sha": "t"}]}`)
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/contents/Dockerfile":
			// "FROM node:24.21-alpine AS base\n"
			writeJSON(w, `{"content": "RlJPTSBub2RlOjI0LjIxLWFscGluZSBBUyBiYXNlCg==", "encoding": "base64"}`)
		case pr404(w, r):
		case r.URL.Path == "/repos/OpenSlides/OpenSlides/pulls":
			writeJSON(w, `[
			  {"number": 11, "title": "Bump node from 24.21-alpine to 24.24-alpine",
			   "draft": false,
			   "head": {"ref": "dependabot/docker/node-24.24-alpine", "sha": "d"},
			   "base": {"ref": "main"},
			   "user": {"login": "dependabot[bot]", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/11"},
			  {"number": 12, "title": "Bump golang from 1.27.4-alpine to 1.27.5-alpine",
			   "draft": false,
			   "head": {"ref": "dependabot/docker/golang-1.27.5-alpine", "sha": "e"},
			   "base": {"ref": "main"},
			   "user": {"login": "dependabot[bot]", "type": "Bot"},
			   "html_url": "https://github.com/OpenSlides/OpenSlides/pull/12"}
			]`)
		case strings.Contains(r.URL.Path, "/check-runs"):
			writeJSON(w, `{"check_runs": [{"name": "build", "status": "completed", "conclusion": "success"}]}`)
		case strings.Contains(r.URL.Path, "/protection"):
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, `{"message":"not found"}`)
		case strings.Contains(r.URL.Path, "/commits/"):
			writeJSON(w, `{"sha": "d", "commit": {"committer": {"name": "bot", "email": "b@x", "date": "2026-12-01T10:30:00Z"}}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// The probe must talk to the test mirror, not the real internet.
	entries, err := CollectDockerPRs(context.Background(), eng, []string{mirror.URL})
	if err != nil {
		t.Fatalf("CollectDockerPRs: %v", err)
	}
	if mirrorReqs.Load() == 0 {
		t.Fatal("mirror was never probed")
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want 2", entries)
	}
	if entries[0].Availability != dockerreg.Available || len(entries[0].Mirrors) != 1 {
		t.Errorf("node availability = %+v, want available on the mirror", entries[0])
	}
	if entries[0].Mirrors[0].Mirror != mirror.URL {
		t.Errorf("mirror = %q, want %q", entries[0].Mirrors[0].Mirror, mirror.URL)
	}
	if entries[1].Availability != dockerreg.Missing {
		t.Errorf("golang availability = %+v, want missing", entries[1])
	}
}

func TestSummarizeDockerMirrors(t *testing.T) {
	entries := []DockerPRWithChecks{
		{Image: "node", Availability: dockerreg.Available},
		{Image: "golang", Availability: dockerreg.Missing},
		{Image: "node", Availability: dockerreg.Unknown},
		{}, // no image parsed
	}
	s := SummarizeDockerMirrors(entries)
	if s.Total != 4 || s.Available != 1 || s.Missing != 1 || s.Unknown != 2 {
		t.Errorf("summary = %+v", s)
	}
}
