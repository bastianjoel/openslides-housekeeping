// Package dockerreg reads the local dockerd registry mirror configuration
// and probes registry mirrors for Docker image availability using the
// registry v2 manifest API.
package dockerreg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// DefaultDaemonConfigPath is where dockerd stores its daemon configuration.
const DefaultDaemonConfigPath = "/etc/docker/daemon.json"

// DefaultProbeTimeout bounds a single mirror manifest request.
const DefaultProbeTimeout = 15 * time.Second

// daemonFile is the subset of /etc/docker/daemon.json this tool reads.
type daemonFile struct {
	RegistryMirrors []string `json:"registry-mirrors"`
}

// LoadMirrors returns the registry mirrors configured in a dockerd daemon
// config file, normalised to base URLs without trailing slash. A missing
// file yields no mirrors and no error; a malformed file is an error.
func LoadMirrors(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var f daemonFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	mirrors := make([]string, 0, len(f.RegistryMirrors))
	for _, m := range f.RegistryMirrors {
		if h := NormalizeMirror(m); h != "" {
			mirrors = append(mirrors, h)
		}
	}
	return mirrors, nil
}

// NormalizeMirror trims whitespace and a trailing slash from a configured
// mirror URL.
func NormalizeMirror(m string) string {
	return strings.TrimRight(strings.TrimSpace(m), "/")
}

// Availability is the outcome of probing one image on one registry mirror.
type Availability int

const (
	// Unknown covers unprobed images, probe errors and unexpected answers.
	Unknown Availability = iota
	// Available means the mirror serves the image manifest.
	Available
	// Missing means the mirror answered 404 for the manifest.
	Missing
)

func (a Availability) String() string {
	switch a {
	case Available:
		return "available"
	case Missing:
		return "missing"
	default:
		return "unknown"
	}
}

// MirrorResult is the probe outcome of one mirror for one image.
type MirrorResult struct {
	Mirror string
	Avail  Availability
	Err    error
}

// AggregateAvailability folds per-mirror results into one outcome: the image
// counts as Available when any mirror serves it, as Missing only when every
// mirror answered 404, and as Unknown otherwise.
func AggregateAvailability(results []MirrorResult) Availability {
	if len(results) == 0 {
		return Unknown
	}
	agg := Missing
	for _, r := range results {
		switch r.Avail {
		case Available:
			return Available
		case Missing:
			// keep Missing
		default:
			agg = Unknown
		}
	}
	return agg
}

// manifestAccept lists the manifest media types a mirror may serve.
const manifestAccept = "application/vnd.oci.image.index.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.docker.distribution.manifest.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json"

// RepositoryPath expands the Docker Hub shorthand to the full repository
// path used in registry API URLs: "node" becomes "library/node". Already
// qualified names (containing a "/") stay unchanged.
func RepositoryPath(image string) string {
	if image == "" {
		return ""
	}
	if !strings.Contains(image, "/") {
		return "library/" + image
	}
	return image
}

// Prober checks image availability on registry mirrors. A nil Client falls
// back to http.DefaultClient.
type Prober struct {
	Client  *http.Client
	Mirrors []string
}

// Check probes every mirror for the given Docker image and tag and returns
// one result per mirror, in mirror order. The image may use the Docker Hub
// shorthand ("node"); it is expanded to the full repository path.
func (p *Prober) Check(ctx context.Context, image, tag string) []MirrorResult {
	repository := RepositoryPath(image)
	results := make([]MirrorResult, 0, len(p.Mirrors))
	for _, mirror := range p.Mirrors {
		avail, err := p.probe(ctx, mirror, repository, tag)
		results = append(results, MirrorResult{Mirror: mirror, Avail: avail, Err: err})
	}
	return results
}

func (p *Prober) probe(ctx context.Context, mirror, repository, tag string) (Availability, error) {
	if repository == "" || tag == "" {
		return Unknown, errors.New("empty repository or tag")
	}
	client := p.Client
	if client == nil {
		client = http.DefaultClient
	}
	endpoint := fmt.Sprintf("%s/v2/%s/manifests/%s",
		strings.TrimRight(mirror, "/"),
		escapeRepositoryPath(repository),
		url.PathEscape(tag),
	)

	resp, err := p.do(ctx, client, http.MethodHead, endpoint)
	if err == nil && resp.StatusCode == http.StatusMethodNotAllowed {
		// Some mirrors reject HEAD; retry as GET.
		resp, err = p.do(ctx, client, http.MethodGet, endpoint)
	}
	if err != nil {
		return Unknown, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusOK:
		return Available, nil
	case http.StatusNotFound:
		return Missing, nil
	default:
		return Unknown, fmt.Errorf("%s answered %s", mirror, resp.Status)
	}
}

func (p *Prober) do(ctx context.Context, client *http.Client, method, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestAccept)
	return client.Do(req)
}

func escapeRepositoryPath(repository string) string {
	parts := strings.Split(repository, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
