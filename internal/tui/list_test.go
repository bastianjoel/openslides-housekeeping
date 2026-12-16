package tui

import (
	"testing"

	"charm.land/bubbletea/v2"
)

func TestScrollWindowKeepsCursorVisible(t *testing.T) {
	for total := 1; total <= 30; total++ {
		for height := 1; height <= 12; height++ {
			for cursor := 0; cursor < total; cursor++ {
				start, end, above, below := scrollWindow(total, cursor, height)
				if start < 0 || end > total || start >= end {
					t.Fatalf("invalid range [%d,%d) for total=%d cursor=%d height=%d",
						start, end, total, cursor, height)
				}
				if cursor < start || cursor >= end {
					t.Fatalf("cursor %d outside visible range [%d,%d) (total=%d height=%d)",
						cursor, start, end, total, height)
				}
				used := end - start
				if above > 0 {
					used++
				}
				if below > 0 {
					used++
				}
				if used > height {
					t.Fatalf("rendered %d rows > height %d (total=%d cursor=%d start=%d end=%d above=%d below=%d)",
						used, height, total, cursor, start, end, above, below)
				}
			}
		}
	}
}

func TestFilterBarEditPasteLockClear(t *testing.T) {
	fb := newFilterBar("search")
	if fb.Active() || fb.HasQuery() {
		t.Fatal("new filterBar should be inactive and empty")
	}

	fb.Start()
	if !fb.Active() {
		t.Fatal("Start did not activate filterBar")
	}

	// Paste works via tea.PasteMsg.
	fb, _ = fb.Update(tea.PasteMsg{Content: "client"})
	if got := fb.Query(); got != "client" {
		t.Fatalf("Query after paste = %q, want client", got)
	}
	if !fb.Matches("openslides-client", "title") {
		t.Error("Matches should match substring case-insensitively")
	}
	if fb.Matches("openslides-go", "title") {
		t.Error("Matches matched unrelated string")
	}

	// Enter locks query and exits active typing mode.
	fb, _ = fb.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if fb.Active() {
		t.Error("Enter should exit active typing mode")
	}
	if fb.Query() != "client" {
		t.Errorf("Query lost on lock: %q", fb.Query())
	}

	// Re-open and press Esc to clear.
	fb.Start()
	fb, _ = fb.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if fb.Active() || fb.HasQuery() {
		t.Errorf("Esc should clear and close filterBar (active=%v query=%q)", fb.Active(), fb.Query())
	}
}
