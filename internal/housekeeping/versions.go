// Package housekeeping contains the core domain logic: alignment checking
// and syncing of openslides-go / openslides-meta versions across the
// submodules of the OpenSlides monorepo.
package housekeeping

import (
	"regexp"
	"strings"
)

// hexSHA matches (parts of) commit SHAs.
var hexSHA = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// pseudoVersionSuffix matches the commit part of a go pseudo version like
// v0.0.0-20261211155739-41009a1cfe1e.
var pseudoVersionSuffix = regexp.MustCompile(`-\d{14}-([0-9a-f]{12})$`)

// GoVersionFromGoMod extracts the version of the given module from go.mod
// content. It handles require blocks as well as single line requires and
// ignores trailing // indirect comments.
func GoVersionFromGoMod(content []byte, modulePath string) (string, bool) {
	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		// Drop inline comments.
		if idx := strings.Index(trimmed, "//"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		fields := strings.Fields(trimmed)
		// Strip a leading single-line "require" keyword.
		if len(fields) >= 3 && fields[0] == "require" {
			fields = fields[1:]
		}
		if len(fields) >= 2 && fields[0] == modulePath {
			return fields[1], true
		}
	}
	return "", false
}

// SHAFromVersion extracts the commit SHA (prefix) from a go pseudo version
// or returns the version itself if it is already a SHA.
func SHAFromVersion(version string) (string, bool) {
	version = strings.TrimSpace(version)
	if m := pseudoVersionSuffix.FindStringSubmatch(version); m != nil {
		return strings.ToLower(m[1]), true
	}
	if hexSHA.MatchString(version) {
		return strings.ToLower(version), true
	}
	return "", false
}

// IsSHA reports whether the string looks like a (partial) commit SHA.
func IsSHA(s string) bool {
	return hexSHA.MatchString(strings.TrimSpace(s))
}

// SHAEquals compares two SHAs where the shorter one is treated as a prefix
// of the longer one. This allows comparing 12 char go.mod pseudo version
// prefixes with full 40 char submodule SHAs.
func SHAEquals(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return strings.HasPrefix(b, a)
}

// ShortSHA shortens a SHA for display.
func ShortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
