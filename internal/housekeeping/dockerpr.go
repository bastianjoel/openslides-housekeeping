package housekeeping

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/OpenSlides/openslides-housekeeping/internal/dockerreg"
	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

// dockerHeadPrefix marks the branches dependabot creates for Docker image
// updates.
const dockerHeadPrefix = "dependabot/docker/"

// dockerBumpTitleRe matches the single-image bump titles dependabot uses for
// Docker image PRs, e.g. "Bump node from 24.21-alpine to 24.24-alpine",
// with an optional trailing directory suffix.
var dockerBumpTitleRe = regexp.MustCompile(`^Bump (\S+) from (\S+) to (\S+)(?:\s+in\s+\S+)?$`)

// DockerPRWithChecks bundles a dependabot Docker image PR with its pipeline
// state, the parsed image reference and the registry mirror availability.
type DockerPRWithChecks struct {
	PRWithChecks
	// Image is the bumped Docker image (e.g. "node"); empty for group bumps
	// whose title does not name a single image.
	Image string
	// Tag is the new image tag, PrevTag the tag being replaced.
	Tag     string
	PrevTag string
	// MainTag is the tag of Image on the PR's base branch as found in the
	// repo's Dockerfiles. Empty when no Dockerfile pins the image or the
	// lookup failed.
	MainTag string
	// Mirrors holds the per-mirror probe results for Image:Tag, in mirror
	// order. Empty when no mirrors are configured or the image is unknown.
	Mirrors []dockerreg.MirrorResult
	// Availability aggregates Mirrors.
	Availability dockerreg.Availability
}

// IsDockerImagePR reports whether pr is a dependabot Docker image update.
func IsDockerImagePR(pr ghserv.PRInfo) bool {
	return strings.HasPrefix(pr.HeadRef, dockerHeadPrefix)
}

// ParseDockerBump extracts image, previous tag and new tag from a dependabot
// Docker bump title. ok is false for group bumps and other title shapes.
func ParseDockerBump(title string) (image, prevTag, tag string, ok bool) {
	m := dockerBumpTitleRe.FindStringSubmatch(strings.TrimSpace(title))
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// CollectDockerPRs scans all repos like CollectUpdatePRs, but keeps the open
// dependabot Docker image PRs, collects their check summaries and probes the
// configured registry mirrors for the updated image tags. Repo errors are
// collected but do not hide the other repos.
func CollectDockerPRs(ctx context.Context, eng *Engine, mirrors []string) ([]DockerPRWithChecks, error) {
	repos := scanRepos(ctx, eng, nil)
	var (
		mu   sync.Mutex
		all  []DockerPRWithChecks
		errs []error
	)
	forEachBounded(repos, 4, func(_ int, repo string) {
		entries, err := scanRepoDockerPRs(ctx, eng, repo)
		mu.Lock()
		if err != nil {
			errs = append(errs, fmt.Errorf("list %s: %w", repo, err))
		}
		all = append(all, entries...)
		mu.Unlock()
	})

	prober := dockerreg.Prober{
		Client:  &http.Client{Timeout: dockerreg.DefaultProbeTimeout},
		Mirrors: mirrors,
	}
	forEachBounded(all, 6, func(i int, e DockerPRWithChecks) {
		if e.Image == "" || e.Tag == "" || len(mirrors) == 0 {
			return
		}
		all[i].Mirrors = prober.Check(ctx, e.Image, e.Tag)
		all[i].Availability = dockerreg.AggregateAvailability(all[i].Mirrors)
	})

	// Resolve the tag currently pinned on the base branch for every parsed
	// image. Repos with Docker PRs are handled concurrently, the Dockerfile
	// lookup within a repo once for all its entries.
	forEachBounded(orderedDockerRepos(all), 4, func(_ int, repo string) {
		var entries []ghserv.DockerEntry
		for _, e := range all {
			if e.Info.Repo == repo && e.Image != "" {
				entries = append(entries, ghserv.DockerEntry{Image: e.Image, BaseRef: e.Info.BaseRef})
			}
		}
		tags, err := eng.GitHub().BaseImageTags(ctx, repo, entries)
		if err != nil {
			return
		}
		for i := range all {
			if all[i].Image != "" {
				all[i].MainTag = tags[all[i].Image]
			}
		}
	})

	slices.SortFunc(all, compareDockerPRs)
	if len(errs) > 0 {
		return all, errors.Join(errs...)
	}
	return all, nil
}

// orderedDockerRepos lists the repos of parsed Docker PR entries, first
// appearance order, skipping entries without a parsed image.
func orderedDockerRepos(entries []DockerPRWithChecks) []string {
	var repos []string
	for _, e := range entries {
		if e.Image == "" || slices.Contains(repos, e.Info.Repo) {
			continue
		}
		repos = append(repos, e.Info.Repo)
	}
	return repos
}

func scanRepoDockerPRs(ctx context.Context, eng *Engine, repo string) ([]DockerPRWithChecks, error) {
	prs, err := eng.GitHub().OpenPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	var entries []DockerPRWithChecks
	for _, pr := range prs {
		if pr.Draft || !IsDockerImagePR(pr) {
			continue
		}
		e := DockerPRWithChecks{PRWithChecks: PRWithChecks{Info: pr}}
		e.Image, e.PrevTag, e.Tag, _ = ParseDockerBump(pr.Title)
		entries = append(entries, e)
	}

	forEachBounded(entries, 6, func(i int, e DockerPRWithChecks) {
		summary, err := eng.GitHub().CheckSummaryFor(ctx, e.Info.Repo, e.Info.HeadSHA, e.Info.BaseRef)
		entries[i].Checks = summary
		entries[i].Err = err
		// The head commit date is display-only; failures stay silent.
		if at, err := eng.GitHub().CommitDate(ctx, e.Info.Repo, e.Info.HeadSHA); err == nil {
			entries[i].HeadAt = at
		}
	})
	return entries, nil
}

func compareDockerPRs(a, b DockerPRWithChecks) int {
	if c := strings.Compare(a.Info.Repo, b.Info.Repo); c != 0 {
		return c
	}
	return a.Info.Number - b.Info.Number
}

// DockerMirrorSummary counts the mirror availability states of a collected
// Docker PR list for summary strips.
type DockerMirrorSummary struct {
	Total     int
	Available int
	Missing   int
	Unknown   int
}

// SummarizeDockerMirrors counts the availability states of entries. Entries
// without a parsed image count as Unknown.
func SummarizeDockerMirrors(entries []DockerPRWithChecks) DockerMirrorSummary {
	s := DockerMirrorSummary{Total: len(entries)}
	for _, e := range entries {
		if e.Image == "" {
			s.Unknown++
			continue
		}
		switch e.Availability {
		case dockerreg.Available:
			s.Available++
		case dockerreg.Missing:
			s.Missing++
		default:
			s.Unknown++
		}
	}
	return s
}
