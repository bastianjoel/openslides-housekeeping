package ghserv

import (
	"context"
	"path"
	"regexp"
	"strings"
)

// DockerEntry names one Docker PR whose image tag should be resolved on the
// repo's main branch.
type DockerEntry struct {
	Image   string
	BaseRef string
}

// BaseImageTags maps each entry's image to the tag pinned by the repo's
// Dockerfiles on the entry's base branch. Images without a FROM line are
// absent from the map. A repo error aborts the whole lookup.
func (s *Service) BaseImageTags(ctx context.Context, repo string, entries []DockerEntry) (map[string]string, error) {
	tags := map[string]string{}
	if len(entries) == 0 {
		return tags, nil
	}
	base := entries[0].BaseRef
	if base == "" {
		base = "main"
	}
	files, err := s.dockerfilePaths(ctx, repo, base)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		content, err := s.FileAt(ctx, repo, base, f)
		if err != nil {
			continue
		}
		for image, tag := range TagsInDockerfile(content) {
			if _, seen := tags[image]; !seen {
				tags[image] = tag
			}
		}
	}
	return tags, nil
}

// dockerfilePaths lists the Dockerfiles of a repo at ref, root first.
func (s *Service) dockerfilePaths(ctx context.Context, repo, ref string) ([]string, error) {
	entries, err := s.Tree(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	var root, nested []string
	for _, e := range entries {
		if e.Type != "blob" {
			continue
		}
		name := path.Base(e.Path)
		if name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile.") || strings.HasSuffix(name, ".dockerfile") {
			if path.Dir(e.Path) == "." {
				root = append(root, e.Path)
			} else {
				nested = append(nested, e.Path)
			}
		}
	}
	return append(root, nested...), nil
}

// fromImageRe matches the image reference and optional stage alias of a FROM
// line, e.g. "FROM node:24.21-alpine AS base" or "FROM builder AS dev".
var fromImageRe = regexp.MustCompile(`(?im)^\s*FROM\s+(?:--platform=\S+\s+)?([^\s]+)(?:\s+[Aa][Ss]\s+([^\s]+))?`)

// TagsInDockerfile maps every registry image referenced by a FROM line to its
// tag. Images without an explicit tag map to "". References to stage aliases
// defined in the same file ("FROM base AS dev", "FROM builder") are skipped.
func TagsInDockerfile(content []byte) map[string]string {
	matches := fromImageRe.FindAllStringSubmatch(string(content), -1)
	stages := map[string]bool{}
	for _, m := range matches {
		if alias := strings.TrimRight(m[2], "\\"); alias != "" {
			stages[alias] = true
		}
	}
	out := map[string]string{}
	for _, m := range matches {
		image := strings.TrimRight(m[1], "\\")
		if image == "" || stages[image] {
			continue
		}
		if _, seen := out[image]; !seen {
			img, tag := splitImageTag(image)
			if img == "" {
				continue
			}
			out[img] = tag
		}
	}
	return out
}

// splitImageTag splits "image:tag" into image and tag. A colon before the
// first slash is a registry port, not a tag separator.
func splitImageTag(ref string) (image, tag string) {
	i := strings.LastIndex(ref, ":")
	if i < 0 {
		return ref, ""
	}
	if slash := strings.Index(ref, "/"); slash >= 0 && i < slash {
		return ref, ""
	}
	return ref[:i], ref[i+1:]
}
