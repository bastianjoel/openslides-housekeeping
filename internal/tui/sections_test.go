package tui

import (
	"regexp"
	"strings"
	"testing"
)

func TestRenderResults(t *testing.T) {
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")

	// Empty input renders no section at all.
	if got := renderResults(nil); got != nil {
		t.Fatalf("empty rows rendered %d lines", len(got))
	}

	rows := []resultRow{
		{target: "openslides-client", ok: true, msg: "pushed", url: "https://example.test/pr/1"},
		{target: "feature/vote", ok: false, stage: "ci", msg: "pipeline failed"},
		{target: "openslides-go", ok: true, msg: "up to date"},
	}
	lines := renderResults(rows)
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4 (header + 3 rows)", len(lines))
	}
	plain := ansi.ReplaceAllString(strings.Join(lines, "\n"), "")
	for _, want := range []string{"RESULTS", "openslides-client", "https://example.test/pr/1", "[ci] ✘ pipeline failed", "feature/vote", "openslides-go"} {
		if !strings.Contains(plain, want) {
			t.Errorf("results miss %q:\n%s", want, plain)
		}
	}
	// A failed row without a stage carries no stage prefix.
	if strings.Contains(plain, "[]") {
		t.Error("empty stage prefix rendered")
	}
}

func TestRenderLogTail(t *testing.T) {
	ansi := regexp.MustCompile("\x1b\\[[0-9;]*m")

	// Empty logs render no section.
	if got := renderLogTail(nil, 10, 0); got != nil {
		t.Fatalf("empty logs rendered %d lines", len(got))
	}

	logs := []string{"a", "b", "c", "d"}
	// height 6, used 2 → room = 6-2-2 = 2: the two newest lines.
	lines := renderLogTail(logs, 6, 2)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3 (header + 2)", len(lines))
	}
	plain := ansi.ReplaceAllString(strings.Join(lines, "\n"), "")
	if !strings.Contains(plain, "LOG") || !strings.Contains(plain, "c") || !strings.Contains(plain, "d") {
		t.Errorf("log tail misses content:\n%s", plain)
	}
	if strings.Contains(plain, "a\n") || strings.Contains(plain, "\nb") {
		t.Errorf("older lines leaked into the tail:\n%s", plain)
	}

	// More room than lines: everything fits, header only once.
	lines = renderLogTail(logs, 40, 0)
	if len(lines) != 5 {
		t.Fatalf("got %d lines, want 5 (header + 4)", len(lines))
	}
}

func TestBulletLines(t *testing.T) {
	got := bulletLines("Header:", []string{"a", "b", "c"}, 10)
	want := "Header:\n  • a\n  • b\n  • c"
	if strings.Join(got, "\n") != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Long lists cap at max bullets plus a remainder line.
	got = bulletLines("H:", []string{"1", "2", "3", "4", "5"}, 3)
	want = "H:\n  • 1\n  • 2\n  • 3\n  • … (2 more)"
	if strings.Join(got, "\n") != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
