package ghserv

import (
	"context"
	"net/http"
	"testing"
)

func TestTagsInDockerfile(t *testing.T) {
	content := []byte(`FROM node:24.21-alpine AS base
# comment with FROM fake:0.0
FROM mcr.microsoft.com/playwright:v1.65.2-jammy AS test
FROM  localhost:5000/dev/tool
FROM golang
FROM --platform=$BUILDPLATFORM alpine:3.20 AS builder
FROM builder AS dev
FROM dev AS runner
`)
	got := TagsInDockerfile(content)
	want := map[string]string{
		"node":                         "24.21-alpine",
		"mcr.microsoft.com/playwright": "v1.65.2-jammy",
		"localhost:5000/dev/tool":      "", // registry port, not a tag
		"golang":                       "",
		"alpine":                       "3.20",
	}
	if len(got) != len(want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	for image, tag := range want {
		if got[image] != tag {
			t.Errorf("tags[%q] = %q, want %q", image, got[image], tag)
		}
	}
	for _, stage := range []string{"base", "test", "builder", "dev", "runner"} {
		if _, ok := got[stage]; ok {
			t.Errorf("stage alias %q must not appear as an image", stage)
		}
	}
}

func TestSplitImageTag(t *testing.T) {
	cases := []struct {
		ref       string
		wantImage string
		wantTag   string
	}{
		{"node:24-alpine", "node", "24-alpine"},
		{"node", "node", ""},
		{"localhost:5000/dev/tool", "localhost:5000/dev/tool", ""},
		{"localhost:5000/dev/tool:v1", "localhost:5000/dev/tool", "v1"},
		{"mcr.microsoft.com/playwright:v1-jammy", "mcr.microsoft.com/playwright", "v1-jammy"},
	}
	for _, c := range cases {
		image, tag := splitImageTag(c.ref)
		if image != c.wantImage || tag != c.wantTag {
			t.Errorf("splitImageTag(%q) = (%q, %q), want (%q, %q)", c.ref, image, tag, c.wantImage, c.wantTag)
		}
	}
}

func TestBaseImageTags(t *testing.T) {
	svc := newTestService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/OpenSlides/openslides-client/git/trees/main":
			writeGHJSON(w, `{"tree": [
				{"path": "Dockerfile", "type": "blob", "sha": "a"},
				{"path": "client/tests/Dockerfile.test", "type": "blob", "sha": "b"},
				{"path": "README.md", "type": "blob", "sha": "c"}
			]}`)
		case "/repos/OpenSlides/openslides-client/contents/Dockerfile":
			writeGHJSON(w, `{"content": "RlJPTSBub2RlOjI0LjIxLWFscGluZSBBUyBiYXNlCg==", "encoding": "base64"}`)
		case "/repos/OpenSlides/openslides-client/contents/client/tests/Dockerfile.test":
			writeGHJSON(w, `{"content": "RlJPTSBtY3IubWljcm9zb2Z0LmNvbS9wbGF5d3JpZ2h0OnYxLjY1LjItamFtbXkK", "encoding": "base64"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	tags, err := svc.BaseImageTags(context.Background(), "openslides-client", []DockerEntry{
		{Image: "node", BaseRef: "main"},
		{Image: "playwright-miss", BaseRef: "main"},
	})
	if err != nil {
		t.Fatalf("BaseImageTags: %v", err)
	}
	if tags["node"] != "24.21-alpine" {
		t.Errorf("node tag = %q, want 24.21-alpine", tags["node"])
	}
	if tags["mcr.microsoft.com/playwright"] != "v1.65.2-jammy" {
		t.Errorf("playwright tag = %q", tags["mcr.microsoft.com/playwright"])
	}
	if _, ok := tags["playwright-miss"]; ok {
		t.Error("unknown image must be absent from the map")
	}
}

func writeGHJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}
