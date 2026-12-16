package tui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/OpenSlides/openslides-housekeeping/internal/ghserv"
)

func TestRenderResults(t *testing.T) {
	ansiRe := regexp.MustCompile("\x1b\\[[0-9;]*m")
	th := NewTheme(true)

	if got := renderResults(th, nil, 80); got != nil {
		t.Fatalf("empty rows rendered %d lines", len(got))
	}

	rows := []resultRow{
		{target: "openslides-client", ok: true, msg: "pushed", url: "https://example.test/pr/1"},
		{target: "feature/vote", ok: false, stage: "ci", msg: "pipeline failed"},
		{target: "openslides-go", ok: true, msg: "up to date"},
	}
	lines := renderResults(th, rows, 120)
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4 (header + 3 rows)", len(lines))
	}
	plain := ansiRe.ReplaceAllString(strings.Join(lines, "\n"), "")
	for _, want := range []string{"RESULTS", "openslides-client", "https://example.test/pr/1", "[ci] ✗ pipeline failed", "feature/vote", "openslides-go"} {
		if !strings.Contains(plain, want) {
			t.Errorf("results miss %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "[]") {
		t.Error("empty stage prefix rendered")
	}

	// Narrow width clamps cleanly without overflowing.
	narrow := renderResults(th, rows, 45)
	for _, ln := range narrow {
		if w := lipgloss.Width(ln); w > 45 {
			t.Errorf("narrow result row width %d > 45: %q", w, ln)
		}
	}
}

func TestBulletLines(t *testing.T) {
	got := bulletLines("Header:", []string{"a", "b", "c"}, 10)
	want := "Header:\n  • a\n  • b\n  • c"
	if strings.Join(got, "\n") != want {
		t.Errorf("got %q, want %q", got, want)
	}

	got = bulletLines("H:", []string{"1", "2", "3", "4", "5"}, 3)
	want = "H:\n  • 1\n  • 2\n  • 3\n  • … (2 more)"
	if strings.Join(got, "\n") != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPipelineLabelStates(t *testing.T) {
	ansiRe := regexp.MustCompile("\x1b\\[[0-9;]*m")
	th := NewTheme(true)
	cases := []struct {
		summary *ghserv.CheckSummary
		want    string
	}{
		{nil, "–"},
		{&ghserv.CheckSummary{State: ghserv.CheckNone}, "– none"},
		{&ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 3}, "✓ 3"},
		{&ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 3, Failed: 1, Required: true}, "✓ 3 +1"},
		{&ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 2, Pending: 1, Required: true}, "✓ 2 +1"},
		{&ghserv.CheckSummary{State: ghserv.CheckFailure, Failed: 2, Total: 7}, "✗ 2/7"},
		{&ghserv.CheckSummary{State: ghserv.CheckPending, Pending: 1}, "◐ 1"},
	}
	for _, c := range cases {
		if got := ansiRe.ReplaceAllString(pipelineLabel(th, c.summary), ""); got != c.want {
			t.Errorf("pipelineLabel(%+v) = %q, want %q", c.summary, got, c.want)
		}
	}
}

func TestChecksLabelRequiredAware(t *testing.T) {
	ansiRe := regexp.MustCompile("\x1b\\[[0-9;]*m")
	th := NewTheme(true)
	cases := []struct {
		summary *ghserv.CheckSummary
		want    string
	}{
		{
			&ghserv.CheckSummary{State: ghserv.CheckSuccess, Passed: 3, Failed: 1, Required: true},
			"✓ pass (3 +1)",
		},
		{
			&ghserv.CheckSummary{State: ghserv.CheckFailure, Required: true,
				RequiredFailed: 1, Failed: 2, Total: 7},
			"✗ 1 req failed (2/7)",
		},
		{
			&ghserv.CheckSummary{State: ghserv.CheckFailure, Failed: 2, Total: 7},
			"✗ fail (2/7)",
		},
		{
			&ghserv.CheckSummary{State: ghserv.CheckPending, Required: true, RequiredPending: 2},
			"◐ running (2 req)",
		},
	}
	for _, c := range cases {
		if got := ansiRe.ReplaceAllString(checksLabel(th, c.summary), ""); got != c.want {
			t.Errorf("checksLabel(%+v) = %q, want %q", c.summary, got, c.want)
		}
	}
}

func TestRelativeAge(t *testing.T) {
	if got := relativeAge(time.Time{}); got != "–" {
		t.Errorf("zero time = %q, want –", got)
	}
	if got := relativeAge(time.Now().Add(-3 * time.Hour)); got != "3h ago" {
		t.Errorf("3h ago = %q", got)
	}
	if got := relativeAge(time.Now().Add(-48 * time.Hour)); got != "2d ago" {
		t.Errorf("2d ago = %q", got)
	}
}
